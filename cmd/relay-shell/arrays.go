package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// Bound sparse writes before allocating holes. Index arithmetic is deliberately
// restricted to signed decimal numbers and simple scalar references.
const maxArraySize = 1 << 16

func arrayIndexText(expr syntax.ArithmExpr) (string, error) {
	sign := ""
	if u, ok := expr.(*syntax.UnaryArithm); ok {
		sign = u.Op.String()
		if u.Post || (sign != "-" && sign != "+") {
			return "", errors.New("invalid array index")
		}
		expr = u.X
	}
	if w, ok := expr.(*syntax.Word); ok && len(w.Parts) == 1 {
		switch p := w.Parts[0].(type) {
		case *syntax.Lit:
			return sign + p.Value, nil
		case *syntax.ParamExp:
			if p.Short && namePattern.MatchString(p.Param.Value) {
				return sign + p.Param.Value, nil
			}
		}
	}
	return "", errors.New("expected a simple array index")
}

func arrayOffset(env expand.Environ, index string, size int) (int, error) {
	sign := ""
	if strings.HasPrefix(index, "-") || strings.HasPrefix(index, "+") {
		sign, index = index[:1], index[1:]
	}
	if namePattern.MatchString(index) {
		index = env.Get(index).Str
	}
	n, err := strconv.Atoi(sign + index)
	if err != nil || n > maxArraySize || n < -maxArraySize {
		return 0, errors.New("invalid or oversized array index")
	}
	if n < 0 {
		return size + n, nil
	}
	return n - 1, nil
}

func (m *machine) setArray(name string, list []string) error {
	if m.types[name] != "" || name == "pipestatus" || name == "PIPESTATUS" {
		return fmt.Errorf("cannot assign array to %s", name)
	}
	if err := m.unsetVar(name); err != nil {
		return err
	}
	if m.arrays == nil {
		m.arrays = make(map[string][]string)
	}
	m.arrays[name] = list
	return nil
}

func arrayAssignment(cfg *expand.Config, a *syntax.Assign) ([]string, error) {
	prev := cfg.Env.Get(a.Name.Value)
	var list []string
	if a.Append || a.Index != nil {
		if prev.Kind == expand.Indexed {
			list = append(list, prev.List...)
		} else if prev.IsSet() {
			list = []string{prev.Str}
		}
	}
	if a.Array != nil {
		if a.Index != nil {
			return nil, errors.New("nested arrays unsupported")
		}
		for _, elem := range a.Array.Elems {
			if elem.Value == nil || elem.Index != nil {
				return nil, errors.New("expected array values")
			}
			fields, err := arrayFields(cfg, elem.Value)
			if err != nil {
				return nil, err
			}
			if len(fields) > maxArraySize-len(list) {
				return nil, errors.New("array too large")
			}
			list = append(list, fields...)
		}
		return list, nil
	}
	value, err := arrayLiteral(cfg, a.Value)
	if err != nil {
		return nil, err
	}
	if a.Index == nil {
		if len(list) >= maxArraySize {
			return nil, errors.New("array too large")
		}
		return append(list, value), nil
	}
	idx, err := arrayIndexText(a.Index)
	if err != nil {
		return nil, err
	}
	i, err := arrayOffset(cfg.Env, idx, len(list))
	if err != nil || i < 0 {
		return nil, errors.New("invalid array assignment index")
	}
	if i >= len(list) {
		list = append(list, make([]string, i+1-len(list))...)
	}
	if a.Append {
		value = list[i] + value
	}
	list[i] = value
	return list, nil
}

func positionalName(name string) bool {
	if name == "@" || name == "*" {
		return true
	}
	_, err := strconv.ParseUint(name, 10, 32)
	return err == nil
}

// Resolve a short subscript from the adjacent literal only. Never reparse
// expanded data as shell source, or modify ASTs reused by functions and loops.
func arrayParam(cfg *expand.Config, p *syntax.ParamExp, next *syntax.Lit, quoted, ordered bool) ([]string, int, bool, error) {
	env := cfg.Env
	flags, name := parseFlags(p.Param.Value)
	flagged := name != p.Param.Value
	length := p.Length
	used := 0
	suffix := ""
	if p.Short && next != nil {
		suffix = next.Value
		if name == "#" {
			end := strings.IndexFunc(suffix, func(r rune) bool {
				return !(r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9')
			})
			if end < 0 {
				end = len(suffix)
			}
			name, suffix, used, length = suffix[:end], suffix[end:], end, true
		}
	}
	hasDefault := defaultOperator(p.Exp)
	if !namePattern.MatchString(name) && !flagged && !(hasDefault && positionalName(name)) {
		return nil, 0, false, nil
	}
	v := env.Get(name)
	mods, consumed := pathModifiers(p, suffix)
	used += consumed
	assoc := v.Kind == expand.Associative
	scalar := !assoc && v.Kind != expand.Indexed
	if scalar && !(ordered && !length && p.Exp == nil && p.Repl == nil && !p.Excl && p.Names == 0 && p.Slice == nil) && !flagged && !hasDefault && mods == "" && p.Index == nil && !strings.HasPrefix(suffix, "[") && !(length && used > 0) {
		return nil, 0, false, nil
	}
	if !v.IsSet() && !flags.has("+") && cfg.NoUnset && p.Exp == nil {
		return nil, 0, false, expand.UnsetParameterError{Node: p, Message: "unbound variable"}
	}
	idx := ""
	if p.Index != nil {
		var err error
		if assoc {
			idx, err = assocKey(cfg, p.Index)
		} else {
			idx, err = readIndex(p.Index)
		}
		if err != nil {
			return nil, 0, false, err
		}
	} else if strings.HasPrefix(suffix, "[") {
		var found bool
		idx, _, found = strings.Cut(suffix[1:], "]")
		if !found || idx == "" {
			return nil, 0, false, errors.New("invalid array subscript")
		}
		used += len(idx) + 2
		if key, ok := strings.CutPrefix(idx, "$"); ok {
			if !namePattern.MatchString(key) {
				return nil, 0, false, errors.New("invalid subscript reference")
			}
			if assoc {
				ref := env.Get(key)
				if !ref.IsSet() && cfg.NoUnset {
					return nil, 0, false, expand.UnsetParameterError{Node: p, Message: "unbound key"}
				}
				idx = ref.Str
			} else {
				idx = key
			}
		}
	}
	if p.Excl || p.Names != 0 {
		return nil, 0, false, errors.New("unsupported array expansion")
	}
	list := v.List
	if assoc {
		list = nil
	}
	count := len(list)
	single := (p.Index != nil || strings.HasPrefix(suffix, "[")) && idx != "@" && idx != "*"
	if assoc && !single {
		list = flags.entries(v.Map)
		count = len(v.Map)
	}
	set := v.IsSet()

	if scalar {
		list = []string{v.Str}
		count = utf8.RuneCountInString(v.Str)
	}
	if single && !assoc && strings.Contains(idx, ",") {
		left, right, _ := strings.Cut(idx, ",")
		start, err := arrayOffset(env, left, count)
		if err != nil {
			return nil, 0, false, err
		}
		end, err := arrayOffset(env, right, count)
		if err != nil {
			return nil, 0, false, err
		}
		// Zero at the start means the first element. Negative starts that
		// precede the array are out of range, unlike scalar substrings.
		if start < 0 && !scalar && strings.HasPrefix(left, "-") {
			end = -1
		}
		list, count = subsequence(list, scalar, count, start, end+1)
		set = set && count > 0
		single = false
	}
	if single {
		value := ""
		if assoc {
			value, set = v.Map[idx]
		} else {
			i, err := arrayOffset(env, idx, count)
			if err != nil {
				return nil, 0, false, err
			}
			set = set && i >= 0 && i < count
			if set {
				if scalar {
					value = string([]rune(v.Str)[i])
				} else {
					value = list[i]
				}
			}
		}
		if !hasDefault && !set && cfg.NoUnset && !flags.has("+") && (!scalar || idx == "0") {
			return nil, 0, false, expand.UnsetParameterError{Node: p, Message: "subscript [" + idx + "] not set"}
		}
		count = utf8.RuneCountInString(value)
		list = []string{value}
	}
	if p.Slice != nil && mods == "" {
		start, end, err := sliceBounds(env, p.Slice, count)
		if err != nil {
			return nil, 0, false, err
		}
		list, count = subsequence(list, scalar || single, count, start, end)
	}
	if p.Repl != nil || p.Exp != nil && !hasDefault {
		var err error
		list, err = transformElements(cfg, p, list)
		if err != nil {
			return nil, 0, false, err
		}
		if (single || scalar) && len(list) > 0 {
			count = utf8.RuneCountInString(list[0])
		}
	}
	preserveFields := false
	if hasDefault {
		var replaced bool
		var err error
		list, replaced, err = parameterDefault(cfg, p, name, list, set, scalar && !single && p.Index == nil && namePattern.MatchString(name))
		if err != nil {
			return nil, 0, false, err
		}
		if replaced {
			preserveFields = explicitFields(p.Exp.Word)
			count = len(list)
			if count == 1 {
				count = utf8.RuneCountInString(list[0])
			}
		}
	}
	if flags.has("+") {
		if set {
			return []string{"1"}, used, true, nil
		}
		return []string{"0"}, used, true, nil
	}
	if flagged {
		var err error
		list, err = flags.apply(list)
		if err != nil {
			return nil, 0, false, err
		}
	}
	if mods != "" {
		// Avoid changing a list shared by the shell or a function frame.
		list = append([]string(nil), list...)
		for i, s := range list {
			for _, mod := range mods {
				s = modifyPath(s, mod)
			}
			list[i] = s
		}
		if (single || scalar) && len(list) > 0 {
			count = utf8.RuneCountInString(list[0])
		}
	}
	if length {
		return []string{strconv.Itoa(count)}, used, true, nil
	}
	if quoted && !preserveFields && name != "@" && idx != "@" && !flags.has("@") && flags.split == nil {
		return []string{strings.Join(list, " ")}, used, true, nil
	}
	if !quoted || (flags.split != nil && !flags.has("@")) {
		var nonempty []string
		for _, s := range list {
			if s != "" {
				nonempty = append(nonempty, s)
			}
		}
		list = nonempty
	}
	return list, used, true, nil
}

func arrayWords(cfg *expand.Config, words ...*syntax.Word) ([]*syntax.Word, error) {
	// arrayWords runs before the ordinary scalar pass. Snapshot plain
	// references in lexical order when a later default can write a scalar.
	ordered := false
	for _, w := range words {
		syntax.Walk(w, func(n syntax.Node) bool {
			if p, ok := n.(*syntax.ParamExp); ok && p.Exp != nil && (p.Exp.Op == syntax.AssignUnsetOrNull || p.Exp.Op == syntax.AssignUnset) {
				ordered = true
			}
			return !ordered
		})
		if ordered {
			break
		}
	}
	var out []*syntax.Word
	for _, w := range words {
		start := len(out)
		changed := false
		var parts []syntax.WordPart
		flush := func() {
			if len(parts) > 0 {
				out = append(out, &syntax.Word{Parts: parts})
				parts = nil
			}
		}
		var visit func([]syntax.WordPart, bool) error
		visit = func(in []syntax.WordPart, quoted bool) error {
			for i := 0; i < len(in); i++ {
				part := in[i]
				if q, ok := part.(*syntax.DblQuoted); ok && len(q.Parts) > 0 {
					if err := visit(q.Parts, true); err != nil {
						return err
					}
					continue
				}
				if p, ok := part.(*syntax.ParamExp); ok {
					var next *syntax.Lit
					if i+1 < len(in) {
						next, _ = in[i+1].(*syntax.Lit)
					}
					// A short $a[$i] spans four parts in the Bash parser.
					skip := 0
					if p.Short && next != nil && next.Value == "[" && i+3 < len(in) {
						ref, ok := in[i+2].(*syntax.ParamExp)
						end, isLit := in[i+3].(*syntax.Lit)
						if ok && ref.Short && namePattern.MatchString(ref.Param.Value) && isLit && strings.HasPrefix(end.Value, "]") {
							next = &syntax.Lit{Value: "[$" + ref.Param.Value + end.Value}
							skip = 2
						}
					}
					values, n, handled, err := arrayParam(cfg, p, next, quoted, ordered)
					if err != nil {
						return err
					}
					if handled {
						changed = true
						for j, v := range values {
							if j > 0 {
								flush()
							}
							parts = append(parts, &syntax.SglQuoted{Value: v})
						}
						if n == 0 {
							continue
						}
						i += 1 + skip
						if n == len(next.Value) {
							continue
						}
						rest := *next
						rest.Value = rest.Value[n:]
						part = &rest
					}
				}
				if quoted {
					part = &syntax.DblQuoted{Parts: []syntax.WordPart{part}}
				}
				parts = append(parts, part)
			}
			return nil
		}
		if err := visit(w.Parts, false); err != nil {
			return nil, err
		}
		if changed {
			flush()
		} else {
			out = append(out[:start], w)
		}
	}
	return out, nil
}

func arrayFields(cfg *expand.Config, words ...*syntax.Word) ([]string, error) {
	args, err := arrayWords(cfg, words...)
	if err != nil {
		return nil, err
	}
	return nativeFields(cfg, args...)
}

func arrayLiteral(cfg *expand.Config, w *syntax.Word) (string, error) {
	if w == nil {
		return "", nil
	}
	words, err := arrayWords(cfg, w)
	if err != nil {
		return "", err
	}
	var values []string
	for _, word := range words {
		v, err := expand.Literal(cfg, word)
		if err != nil {
			return "", err
		}
		values = append(values, v)
	}
	return strings.Join(values, " "), nil
}
