package main

import (
	"errors"
	"fmt"
	"maps"
	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
	"slices"
	"strings"
)

var errMissingPair = errors.New("missing associative value")

// Keep keys oldest first. Zsh prepends new nodes in a bucket and
// replaces existing values in place. Rehashing visits each chain from
// head to tail and prepends again, reversing ties in the larger table.
type assocOrder struct {
	Keys    []string
	Buckets uint32
}

func (o *assocOrder) addKey(name string, initial uint32) {
	if o.Buckets == 0 {
		o.Buckets = initial
	}
	o.insert(name)
}

func (o *assocOrder) removeKey(name string) {
	if i := slices.Index(o.Keys, name); i >= 0 {
		o.Keys = slices.Delete(o.Keys, i, i+1)
	}
}

func (o *assocOrder) insert(k string) {
	if o.Buckets == 0 {
		o.Buckets = 17
	}
	o.Keys = append(o.Keys, k)
	if len(o.Keys) == 2*int(o.Buckets) {
		o.Buckets *= 4
		slices.Reverse(o.Keys)
	}
}

func (m *machine) rememberOrder(name string, o assocOrder) {
	if o.Buckets == 0 {
		return
	}
	if m.assocOrders == nil {
		m.assocOrders = make(map[string]assocOrder)
	}
	m.assocOrders[name] = o
}

func (m *machine) setAssoc(name string, pairs map[string]string) error {
	return m.setOrderedAssoc(name, pairs, assocOrder{})
}

func (m *machine) setOrderedAssoc(name string, pairs map[string]string, order assocOrder) error {
	if err := m.checkWritable(name); err != nil {
		return err
	}
	if m.ties[name].Scalar != "" || !m.canAssignArray(name) {
		return fmt.Errorf("cannot assign array to %s", name)
	}
	if err := m.prepareArray(name); err != nil {
		return err
	}
	if m.assoc == nil {
		m.assoc = make(map[string]map[string]string)
	}
	m.assoc[name] = pairs
	m.rememberOrder(name, order)
	return nil
}

// An associative key is text. In particular a bare name does not reference
// another variable, and a dollar expansion is never evaluated as arithmetic.
func assocKey(cfg *expand.Config, expr syntax.ArithmExpr) (string, error) {
	return buildAssocKey(cfg, expr, directAssocKey)
}

type assocKeyMode uint8

const (
	directAssocKey assocKeyMode = iota
	quotedAssocKey
	compoundAssocKey
)

func buildAssocKey(cfg *expand.Config, expr syntax.ArithmExpr, mode assocKeyMode) (string, error) {
	var key strings.Builder
	if err := appendAssocKey(cfg, &key, expr, 0, mode); err != nil {
		return "", err
	}
	if key.Len() > 1<<20 {
		return "", errIndex
	}
	return key.String(), nil
}

// The parser represents punctuation between words as arithmetic. Rebuild
// the key in source order without assigning variables or updating counters.
func appendAssocKey(cfg *expand.Config, key *strings.Builder, expr syntax.ArithmExpr, depth int, mode assocKeyMode) error {
	if depth > 64 || key.Len() > 1<<20 {
		return errIndex
	}
	switch x := expr.(type) {
	case *syntax.Word:
		// In arithmetic syntax a bare foo[1] is a short parameter
		// whose name starts at the same byte as its implicit dollar.
		// It is literal key text here. An explicit $foo still expands.
		if len(x.Parts) == 1 {
			if p, ok := x.Parts[0].(*syntax.ParamExp); ok && p.Short && p.Index != nil && p.Dollar == p.Param.Pos() {
				key.WriteString(p.Param.Value)
				key.WriteByte('[')
				key.WriteString(assocBlanks(cfg, p.Param.End().Offset()+1, p.Index.Pos().Offset()))
				if err := appendAssocKey(cfg, key, p.Index, depth+1, mode); err != nil {
					return err
				}
				key.WriteString(assocBlanks(cfg, assocEnd(cfg, p.Index), assocEnd(cfg, x)-1))
				key.WriteByte(']')
				return nil
			}
		}
		x, err := subscriptWord(cfg, x, mode)
		if err != nil {
			return err
		}
		s, err := arrayLiteral(cfg, x)
		if err != nil {
			return err
		}
		if key.Len()+len(s) > 1<<20 {
			return errIndex
		}
		key.WriteString(s)
	case *syntax.UnaryArithm:
		if !x.Post {
			key.WriteString(x.Op.String())
			key.WriteString(assocBlanks(cfg, x.OpPos.Offset()+uint(len(x.Op.String())), x.X.Pos().Offset()))
		}
		if err := appendAssocKey(cfg, key, x.X, depth+1, mode); err != nil {
			return err
		}
		if x.Post {
			key.WriteString(assocBlanks(cfg, assocEnd(cfg, x.X), x.OpPos.Offset()))
			key.WriteString(x.Op.String())
		}
	case *syntax.BinaryArithm:
		if err := appendAssocKey(cfg, key, x.X, depth+1, mode); err != nil {
			return err
		}
		op := x.Op.String()
		key.WriteString(assocBlanks(cfg, assocEnd(cfg, x.X), x.OpPos.Offset()))
		key.WriteString(op)
		key.WriteString(assocBlanks(cfg, x.OpPos.Offset()+uint(len(op)), x.Y.Pos().Offset()))
		return appendAssocKey(cfg, key, x.Y, depth+1, mode)
	default:
		return errors.New("use a literal or variable associative key")
	}
	return nil
}

// In a direct subscript, quotes are part of the key. An element in
// a compound assignment instead follows ordinary shell quoting.
// Only expand parsed double quotes and simple names inside single
// quotes. Neither substituted values nor quote contents are reparsed.
func subscriptWord(cfg *expand.Config, w *syntax.Word, mode assocKeyMode) (*syntax.Word, error) {
	var parts []syntax.WordPart
	for i, part := range w.Parts {
		switch q := part.(type) {
		case *syntax.Lit:
			// Interpret backslashes only in literal source fragments.
			// Compound array elements have ordinary shell quoting.
			if strings.ContainsRune(q.Value, '\\') {
				var out strings.Builder
				for j := 0; j < len(q.Value); j++ {
					if q.Value[j] == '\\' && j+1 < len(q.Value) {
						next := q.Value[j+1]
						if mode == compoundAssocKey || next == '\\' || next == '$' || mode == quotedAssocKey && next == '"' {
							j++
						}
					}
					out.WriteByte(q.Value[j])
				}
				if parts == nil {
					parts = slices.Clone(w.Parts[:i])
				}
				parts = append(parts, &syntax.SglQuoted{Value: out.String()})
				continue
			}
		case *syntax.SglQuoted:
			if mode != compoundAssocKey && !q.Dollar {
				value := q.Value
				if strings.Contains(value, "$") {
					expanded, err := expandKeyText(cfg, &syntax.ParamExp{Param: &syntax.Lit{}}, value, `$\\`)
					if err != nil {
						return nil, err
					}
					value = expanded
				}
				if parts == nil {
					parts = slices.Clone(w.Parts[:i])
				}
				parts = append(parts, &syntax.SglQuoted{Value: "'" + value + "'"})
				continue
			}
		case *syntax.DblQuoted:
			if mode != compoundAssocKey && !q.Dollar {
				if parts == nil {
					parts = slices.Clone(w.Parts[:i])
				}
				quote := &syntax.SglQuoted{Value: "\""}
				parts = append(parts, quote, q, quote)
				continue
			}
		}
		if parts != nil {
			parts = append(parts, part)
		}
	}
	if parts == nil {
		return w, nil
	}
	return &syntax.Word{Parts: parts}, nil
}

// End for a short indexed name assumes the closing bracket directly
// follows its index. Account for blanks before the actual bracket.
func assocEnd(cfg *expand.Config, expr syntax.ArithmExpr) uint {
	end := expr.End().Offset()
	w, ok := expr.(*syntax.Word)
	if !ok || len(w.Parts) != 1 {
		return end
	}
	p, ok := w.Parts[0].(*syntax.ParamExp)
	if !ok || !p.Short || p.Index == nil || p.Dollar != p.Param.Pos() || end == 0 {
		return end
	}
	if env, ok := cfg.Env.(wordEnv); ok && env.machine != nil {
		src := env.machine.statementSource
		i := end - 1
		for i < uint(len(src)) && (src[i] == ' ' || src[i] == '	') {
			i++
		}
		if i < uint(len(src)) && src[i] == ']' {
			return i + 1
		}
	}
	return end
}

// Only recover whitespace the arithmetic parser discarded. Never take
// tokens or substitutions from the surrounding command or a synthetic AST.
func assocBlanks(cfg *expand.Config, start, end uint) string {
	if end <= start || end-start > 1<<20 {
		return ""
	}
	if env, ok := cfg.Env.(wordEnv); ok && env.machine != nil {
		src := env.machine.statementSource
		if end <= uint(len(src)) && strings.Trim(src[start:end], " \t") == "" {
			return src[start:end]
		}
	}
	return ""
}

// Find the closing bracket in a short associative read before expanding
// variables. A bracket in a variable value cannot close the subscript.
func assocBracketEnd(s string) int {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func joinedAssocIndex(expr syntax.ArithmExpr, depth int) bool {
	if depth > 64 {
		return false
	}
	switch x := expr.(type) {
	case *syntax.BinaryArithm:
		op := x.Op.String()
		if strings.ContainsAny(op, "&|<>") {
			return false
		}
		return x.X.End().Offset() == x.OpPos.Offset() && x.OpPos.Offset()+uint(len(op)) == x.Y.Pos().Offset() &&
			joinedAssocIndex(x.X, depth+1) && joinedAssocIndex(x.Y, depth+1)
	case *syntax.UnaryArithm:
		return joinedAssocIndex(x.X, depth+1)
	}
	return true
}

// Build a new map so failed updates never change the previous binding.
func assocAssignment(cfg *expand.Config, a *syntax.Assign, src string, order *assocOrder) (map[string]string, error) {
	pairs := map[string]string{}
	if a.Append || a.Index != nil {
		maps.Copy(pairs, cfg.Env.Get(a.Name.Value).Map)
		if env, ok := cfg.Env.(wordEnv); ok && order != nil && env.machine != nil {
			*order = env.machine.assocOrders[a.Name.Value]
			if prev, ok := env.staged[a.Name.Value]; ok {
				*order = prev.order
			}
			order.Keys = slices.Clone(order.Keys)
			if len(order.Keys) != len(pairs) {
				// A synthetic table has no insertion history.
				*order = assocOrder{}
				order = nil
			}
		}
	}
	put := func(key, value string) {
		if _, exists := pairs[key]; !exists && order != nil {
			order.insert(key)
		}
		pairs[key] = value
	}
	if a.Naked {
		return pairs, nil
	}
	if a.Index != nil && a.Array != nil {
		return nil, declarationError{"", a.Name.Value + ": attempt to set slice of associative array"}
	}
	if a.Index != nil && a.Array == nil {
		v, err := arrayLiteral(cfg, a.Value)
		if err != nil {
			return nil, err
		}
		// Unquoted shell separators and blanks break a Zsh assignment.
		// Do not silently write a different (whitespace-stripped) key.
		if !joinedAssocIndex(a.Index, 0) {
			return nil, errors.New("invalid associative assignment subscript")
		}
		key, err := assocWriteKey(cfg, a)
		if err != nil {
			return nil, err
		}
		if a.Append {
			v = pairs[key] + v
		}
		put(key, v)
	} else if a.Array != nil && a.Index == nil {
		var key string
		pending := false
		for _, e := range a.Array.Elems {
			if e.Index != nil {
				if pending {
					return nil, errMissingPair
				}
				k, err := buildAssocKey(cfg, e.Index, compoundAssocKey)
				if err != nil {
					return nil, err
				}
				v, err := arrayLiteral(cfg, e.Value)
				if err != nil {
					return nil, err
				}
				if appendEntry(e, src) {
					v = pairs[k] + v
				}
				put(k, v)
			} else {
				if e.Value == nil {
					return nil, errors.New("missing associative element")
				}
				fields, err := arrayFields(cfg, e.Value)
				if err != nil {
					return nil, err
				}
				for _, v := range fields {
					if pending {
						put(key, v)
					} else {
						key = v
					}
					pending = !pending
				}
			}
			if len(pairs) > maxArraySize {
				return nil, errors.New("array too large")
			}
		}
		if pending {
			return nil, errMissingPair
		}
	} else {
		return nil, errors.New("use associative key/value pairs")
	}
	if len(pairs) > maxArraySize {
		return nil, errors.New("array too large")
	}
	return pairs, nil
}

// Keep indexed writes separate from a replacement. Copying all entries
// back would turn unrelated literal profile aliases into parsed shell text.
func aliasAssignment(cfg *expand.Config, a *syntax.Assign, src string, order *assocOrder) (map[string]string, error) {
	if a.Index == nil || a.Array != nil {
		pairs, err := assocAssignment(cfg, a, src, order)
		if err == errMissingPair {
			return nil, declarationError{"", "bad set of key/value pairs for associative array"}
		}
		return pairs, err
	}
	value, err := arrayLiteral(cfg, a.Value)
	if err != nil {
		return nil, err
	}
	// Unquoted shell separators and blanks break a Zsh assignment.
	// Do not silently write a different (whitespace-stripped) key.
	if !joinedAssocIndex(a.Index, 0) {
		return nil, errors.New("invalid associative assignment subscript")
	}
	key, err := assocWriteKey(cfg, a)
	if err != nil {
		return nil, err
	}
	if a.Append {
		value = cfg.Env.Get(a.Name.Value).Map[key] + value
	}
	return map[string]string{key: value}, nil
}

// A child may receive malformed shell state. Only use an order that is
// a permutation of this table with a reachable bucket count.
func (o assocOrder) valid(a map[string]string) bool {
	return o.validFor(a, 17)
}

func (o assocOrder) validFor(a map[string]string, initial uint32) bool {
	if len(o.Keys) != len(a) || len(a) >= int(o.Buckets)*2 {
		return false
	}
	for n := initial; n <= maxArraySize*2; n *= 4 {
		if n != o.Buckets {
			continue
		}
		seen := make(map[string]bool, len(a))
		for _, k := range o.Keys {
			if _, ok := a[k]; !ok || seen[k] {
				return false
			}
			seen[k] = true
		}
		return true
	}
	return false
}

// Rejoin only an exact source span containing simple quoted text and
// parameter names. Keep the closing literal's suffix in the original
// quoting context. searchPattern expands names once after locating ].
func quotedAssocTail(cfg *expand.Config, p *syntax.ParamExp, open *syntax.Lit, rest []syntax.WordPart, outer bool) ([]syntax.WordPart, int) {
	if p == nil || !p.Short || open == nil || !strings.HasPrefix(open.Value, "[") || strings.Contains(open.Value, "]") || !open.Pos().IsValid() || p.Param.End() != open.Pos() {
		return nil, 0
	}
	env, ok := cfg.Env.(wordEnv)
	if !ok || env.machine == nil {
		return nil, 0
	}
	src := env.machine.statementSource
	start := int(open.Pos().Offset())
	if start >= len(src) || !strings.HasPrefix(src[start:], open.Value) {
		return nil, 0
	}
	for i, part := range rest {
		if i >= 128 {
			break
		}
		parts := []syntax.WordPart{part}
		if outer {
			q, ok := part.(*syntax.DblQuoted)
			if !ok || len(q.Parts) == 0 {
				continue
			}
			parts = q.Parts
		}
		lit, ok := parts[0].(*syntax.Lit)
		if !ok {
			continue
		}
		close := strings.IndexByte(lit.Value, ']')
		if close < 0 {
			continue
		}
		at := int(lit.Pos().Offset())
		if at <= start || at+close-start > 4096 || at >= len(src) || !strings.HasPrefix(src[at:], lit.Value) {
			break
		}
		raw := src[start+1 : at+close]
		const keyChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_ .-'\"${}\\"
		if !strings.ContainsAny(raw, "'\"") || strings.Trim(raw, keyChars) != "" || cfg.Env.Get(p.Param.Value).Kind != expand.Associative {
			break
		}
		joined := &syntax.Lit{Value: src[start:at] + lit.Value}
		return append([]syntax.WordPart{joined}, parts[1:]...), i + 1
	}
	return nil, 0
}
