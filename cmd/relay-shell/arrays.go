package main

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

const maxArraySize = 1 << 16

func arrayOffset(index string, size int) (int, error) {
	n, err := strconv.Atoi(index)
	if err != nil || n > maxArraySize || n < -maxArraySize {
		return 0, errors.New("invalid or oversized array index")
	}
	if n < 0 {
		return size + n, nil
	}
	return n - 1, nil
}

func (m *machine) setArray(name string, list []string) error {
	if err := m.checkWritable(name); err != nil {
		return err
	}
	if specialString(name) && !m.attributes[name].Plain || name == "WATCH" && m.watchParameter(name) {
		return declarationError{"", name + ": attempt to assign array value to non-array"}
	}
	if !m.canAssignArray(name) {
		return fmt.Errorf("cannot assign array to %s", name)
	}
	if t, ok := m.ties[name]; ok {
		if name == t.Scalar {
			return fmt.Errorf("cannot assign array to %s", name)
		}
		return m.storeTied(t, name, list)
	}
	if m.unique[name] {
		list = uniqueValues(list)
	}
	if name == "argv" {
		m.args = list
		return nil
	}
	if name == "watch" && m.watchParameter(name) {
		m.activateWatch()
		m.markLazyParameter(name, paramLoaded)
		if m.lazyParams["WATCH"] == paramLoaded {
			if err := m.storeScalar("WATCH", strings.Join(list, ":")); err != nil {
				return err
			}
		}
	}
	if scalar := pathScalar(name); scalar != "" {
		if err := m.storeScalar(scalar, strings.Join(list, ":")); err != nil {
			return err
		}
	}
	if _, indexed := m.arrays[name]; !indexed {
		if err := m.replacePrivateOuter(name, false); err != nil {
			return err
		}
	}
	if err := m.prepareArray(name); err != nil {
		return err
	}
	if m.arrays == nil {
		m.arrays = make(map[string][]string)
	}
	m.arrays[name] = list
	return nil
}

type badDirectIndex string

func (idx badDirectIndex) Error() string {
	return "bad subscript for direct array assignment: " + string(idx)
}

func appendEntry(elem *syntax.ArrayElem, src string) bool {
	end := int(elem.Index.End().Offset())
	return end < len(src) && strings.HasPrefix(src[end:], "]+=")
}

// Writes allow one top-level range. Neither endpoint may mutate variables.
func writeIndex(cfg *expand.Config, expr syntax.ArithmExpr) (string, error) {
	bound := func(x syntax.ArithmExpr) (string, error) {
		n, err := writeBound(cfg, x)
		return strconv.FormatInt(n, 10), err
	}
	pair, ok := expr.(*syntax.BinaryArithm)
	if !ok || pair.Op.String() != "," {
		value, err := bound(expr)
		if err == errZeroPowerIndex {
			return "0", nil
		}
		return value, err
	}
	l, err := bound(pair.X)
	if err != nil {
		return "", err
	}
	r, err := bound(pair.Y)
	return l + "," + r, err
}

// Restore only a verified assignment name. Parse arithmetic as data for
// writeIndex, preserving source offsets for search and parameter nodes.
func restoreArraySlice(a *syntax.Assign, open int, token string) bool {
	start := a.Name.Pos()
	n := open - int(start.Offset())
	if n <= 0 || n+len(token) != len(a.Name.Value) || !namePattern.MatchString(a.Name.Value[:n]) || a.Name.Value[n:] != strings.Repeat("_", len(token)) || len(token) < 3 {
		return false
	}
	raw := token[1 : len(token)-1]
	pos := func(delta int) syntax.Pos {
		return syntax.NewPos(uint(open+delta), start.Line(), start.Col()+uint(n+delta))
	}
	if raw == "*" || raw == "@" || flaggedSubscript(token, "iIrRkKew") == raw {
		a.Index = &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{ValuePos: pos(1), ValueEnd: pos(len(token) - 1), Value: raw}}}
	} else {
		expr, err := syntax.NewParser().Arithmetic(strings.NewReader(strings.Repeat(" ", open+1) + raw))
		if err != nil || expr == nil || int(expr.End().Offset()) != open+1+len(strings.TrimRight(raw, " \t")) {
			return false
		}
		a.Index = expr
	}
	a.Name.Value, a.Name.ValueEnd = a.Name.Value[:n], pos(0)
	return true
}

// Splice an inclusive subscript range. Scalar += extends the element at
// the right edge, while list += inserts the new words after that edge.
func replaceArrayRange(a *syntax.Assign, list []string, left, right string, items []string, insert bool) ([]string, error) {
	lo, err := arrayOffset(left, len(list))
	if err != nil {
		return nil, err
	}
	hi, err := arrayOffset(right, len(list))
	if err != nil {
		return nil, err
	}
	if left == "0" && right == "0" && assignmentSearch(a) == "" {
		return nil, invalidScalarIndex(a.Name.Value)
	}
	lo = max(0, lo)
	if insert {
		lo = hi + 1
		switch {
		case right == "0" && left != "0":
			lo = len(list) + 1
		case lo == 0:
			return items, nil
		case lo < 0:
			lo = max(0, len(list)+lo)
		}
		hi = lo - 1
	} else if a.Append && a.Array == nil {
		lo = max(0, hi)
		sub := assignmentSearch(a)
		if strings.HasPrefix(sub, "(i)") || strings.HasPrefix(sub, "(I)") {
			items[0] = right + items[0]
		} else if lo < len(list) && (hi >= 0 || right == "0") {
			items[0] = list[lo] + items[0]
		}
	}
	hi = min(len(list), max(lo, hi+1))
	if lo+len(items)+len(list)-hi > maxArraySize {
		return nil, errors.New("array too large")
	}
	if lo > len(list) {
		list = append(list, make([]string, lo-len(list))...)
		hi = lo
	}
	return slices.Replace(list, lo, hi, items...), nil
}

func arrayAssignment(cfg *expand.Config, a *syntax.Assign, src string) ([]string, error) {
	prev := cfg.Env.Get(a.Name.Value)
	var list []string
	if a.Append || a.Index != nil {
		if prev.Kind == expand.Indexed {
			list = append(list, prev.List...)
		} else if prev.IsSet() {
			list = []string{prev.Str}
		}
	}
	var items []string
	insert := false
	if a.Array != nil {
		if a.Name.Value == "SECONDS" || specialInteger(a.Name.Value) || a.Index != nil && prev.IsSet() && prev.Kind != expand.Indexed {
			return nil, declarationError{"", a.Name.Value + ": attempt to assign array value to non-array"}
		}
		old := list
		// A direct subscript makes the whole list positional, even
		// inside +=(). Retain the old slots but start writing at one.
		direct := false
		for _, elem := range a.Array.Elems {
			if elem.Index != nil {
				direct = true
				break
			}
		}
		if a.Index != nil {
			if direct && a.Append {
				list = slices.Clone(old)
			} else {
				list = nil
			}
			insert = a.Append && !direct
		}
		cursor := len(list)
		if direct {
			cursor = 0
		}
		for _, elem := range a.Array.Elems {
			var fields []string
			if elem.Index != nil {
				n, err := indexNumber(cfg, elem.Index, 0)
				if err != nil || n > maxArraySize {
					return nil, badDirectIndex("invalid or oversized array index")
				}
				if n < 1 {
					// Keep source spelling for arithmetic expressions without
					// evaluating the subscript twice.
					text := strconv.FormatInt(n, 10)
					i, j := int(elem.Index.Pos().Offset()), int(elem.Index.End().Offset())
					if i > 0 && j > i && j < len(src) && src[i-1] == '[' && src[j] == ']' && !strings.Contains(src[i:j], "$") {
						text = src[i:j]
					}
					return nil, badDirectIndex(text)
				}
				cursor = int(n) - 1
				value, err := assignmentLiteral(cfg, elem.Value)
				if err != nil {
					return nil, err
				}
				if cursor < len(list) && appendEntry(elem, src) {
					value = list[cursor] + value
				}
				fields = []string{value}
			} else {
				if elem.Value == nil {
					return nil, errors.New("expected array values")
				}
				words, err := arrayWords(cfg, true, elem.Value)
				if err != nil {
					return nil, err
				}
				fields, err = expandFieldWords(cfg, true, words...)
				if err != nil {
					return nil, err
				}
			}
			if len(fields) > maxArraySize-cursor {
				return nil, errors.New("array too large")
			}
			end := cursor + len(fields)
			if end > len(list) {
				list = append(list, make([]string, end-len(list))...)
			}
			copy(list[cursor:end], fields)
			cursor = end
		}
		if a.Index == nil {
			return list, nil
		}
		items, list = list, old
	} else {
		value, err := assignmentLiteral(cfg, a.Value)
		if err != nil {
			return nil, err
		}
		items = []string{value}
	}
	if a.Index == nil || wholeArrayIndex(a.Index) {
		if a.Append && (a.Array == nil || insert) {
			if len(list)+len(items) > maxArraySize {
				return nil, errors.New("array too large")
			}
			return append(list, items...), nil
		}
		return items, nil
	}
	var err error
	sub := assignmentSearch(a)
	var idx string
	if sub != "" {
		v := expand.Variable{Set: true, Kind: expand.Indexed, List: list}
		if l, r, ok := searchRange(sub); ok {
			idx, _, err = searchBounds(cfg, &syntax.ParamExp{Param: a.Name}, v, l, r)
			if err == nil && idx == "0,0" {
				return nil, invalidScalarIndex(a.Name.Value)
			}
		} else {
			f, e := parseSearch(sub, "iIrRkKew", cfg)
			if e != nil {
				return nil, e
			}
			idx, err = searchPosition(cfg, a, v, f)
			// For an index search the expanded value prepended by += is
			// the index itself, not the contents of the matching element.
			if err == nil && a.Append && a.Array == nil && len(items) == 1 && (f.mode == 'i' || f.mode == 'I') {
				copyAssign := *a
				copyAssign.Append = false
				a = &copyAssign
				items = []string{idx + items[0]}
			}
		}
	} else {
		expr, e := escapedWriteIndex(a, src)
		if e != nil {
			return nil, e
		}
		idx, err = writeIndex(cfg, expr)
	}
	if err != nil {
		return nil, err
	}
	if left, right, pair := strings.Cut(idx, ","); pair {
		return replaceArrayRange(a, list, left, right, items, insert)
	}
	return replaceArrayRange(a, list, idx, idx, items, insert)
}

func wholeArrayIndex(expr syntax.ArithmExpr) bool {
	w, ok := expr.(*syntax.Word)
	return ok && (w.Lit() == "*" || w.Lit() == "@")
}

type invalidScalarIndex string

func (e invalidScalarIndex) Error() string {
	return string(e) + ": assignment to invalid subscript range"
}

// Subscripts on an existing scalar replace text. Keep the assigned
// spelling even when a case attribute changes the expanded value.
func scalarAssignment(cfg *expand.Config, a *syntax.Assign, raw string) (string, error) {
	value, err := assignmentLiteral(cfg, a.Value)
	if err != nil {
		return "", err
	}
	if wholeArrayIndex(a.Index) {
		if a.Append {
			return raw + value, nil
		}
		return value, nil
	}
	// Use the bounded numeric evaluator for each end of the range.
	// In particular, never execute a subscript obtained from a variable.
	left, right := a.Index, syntax.ArithmExpr(nil)
	indexSearch := false
	var cut *wordCut
	sub := assignmentSearch(a)
	if sub != "" {
		v := expand.Variable{Set: true, Kind: expand.String, Str: raw}
		var idx string
		var e error
		if l, r, ok := searchRange(sub); ok {
			idx, cut, e = searchBounds(cfg, &syntax.ParamExp{Param: a.Name}, v, l, r)
		} else {
			f, err := parseSearch(sub, "iIrRkKew", cfg)
			if err != nil {
				return "", err
			}
			indexSearch = f.mode == 'i' || f.mode == 'I'
			if f.words || f.mode == 'w' {
				idx, cut, e = wordIndex(cfg, &syntax.ParamExp{Param: a.Name}, v, f)
				if e == nil && (idx == "0,0" || idx == "0" && !indexSearch) {
					return "", invalidScalarIndex(a.Name.Value)
				}
			} else {
				idx, e = searchPosition(cfg, a, v, f)
			}
		}
		if e != nil {
			return "", e
		}
		if indexSearch {
			pos, err := strconv.Atoi(idx)
			if err != nil || pos < 0 {
				return "", errIndex
			}
			return spliceSearchIndex(raw, value, pos, a.Append), nil
		}
		first, last, pair := strings.Cut(idx, ",")
		left = &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{Value: first}}}
		if pair {
			right = &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{Value: last}}}
		}
	}
	if pair, ok := left.(*syntax.BinaryArithm); ok && pair.Op.String() == "," {
		left, right = pair.X, pair.Y
	}
	start, err := assignmentBound(cfg, left)
	if err != nil {
		return "", err
	}
	end := start
	if right != nil {
		end, err = assignmentBound(cfg, right)
		if err != nil {
			return "", err
		}
	}
	if start == 0 && end == 0 {
		return "", invalidScalarIndex(a.Name.Value)
	}
	bytes := byteLocale(cfg.Env)
	size := len(raw)
	if !bytes {
		size = utf8.RuneCountInString(raw)
	}
	lo, hi := int(start), int(end)
	if lo < 0 {
		lo += size
	} else if lo > 0 {
		lo--
	}
	if hi < 0 {
		hi += size + 1
	}
	if a.Append {
		lo = hi
		if end == 0 {
			lo, hi = size, size
		} else if hi == 0 && end < 0 {
			hi = 1
		}
	}
	if cut != nil {
		begin, finish := cut.bounds(lo, hi, bytes)
		if a.Append {
			begin = finish
		}
		return metaDecode(cut.source[:begin] + metaEncode(value) + cut.source[finish:]), nil
	}
	offset := func(n int) int {
		n = min(size, max(0, n))
		if bytes {
			return n
		}
		i := 0
		for ; n > 0; n-- {
			_, width := utf8.DecodeRuneInString(raw[i:])
			i += width
		}
		return i
	}
	return raw[:offset(lo)] + value + raw[offset(hi):], nil
}

func unsetParameter(name string) error {
	return expand.UnsetParameterError{Node: &syntax.ParamExp{Param: &syntax.Lit{Value: name}}, Message: "parameter not set"}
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
func arrayParam(cfg *expand.Config, p *syntax.ParamExp, next *syntax.Lit, quoted, ordered bool, nested *nestedResult) ([]string, int, bool, error) {
	ctx := paramContext{fields: true}
	return ctx.expand(cfg, p, next, quoted, ordered, nested)
}

type operandMode uint8

const (
	ordinaryWord operandMode = iota
	defaultOperand
	unsplitAssignment
)

type paramContext struct {
	mode   operandMode
	result wordResult
	array  bool
	rc     bool
	fields bool
	// Unquoted IFS whitespace separates adjoining text without adding
	// an empty argument. Hard separators must retain their empty fields.
	softStart, softEnd bool
}

func (c *paramContext) split(value, ifs string, byteMode bool) ([]string, error) {
	fields := ifsFields(value, ifs, true, byteMode, maxArraySize+1, false)
	if len(fields) > maxArraySize {
		return nil, errors.New("array too large")
	}
	space := func(r rune) bool { return ifsSpace(ifs, r) }
	left, right := strings.TrimLeftFunc(value, space), strings.TrimRightFunc(value, space)
	isSep := func(s string, last bool) bool {
		if byteMode {
			if last {
				return strings.IndexByte(ifs, s[len(s)-1]) >= 0
			}
			return strings.IndexByte(ifs, s[0]) >= 0
		}
		r, _ := utf8.DecodeRuneInString(s)
		if last {
			r, _ = utf8.DecodeLastRuneInString(s)
		}
		return strings.ContainsRune(ifs, r)
	}
	c.softStart = left == "" || len(left) < len(value) && !isSep(left, false)
	c.softEnd = right == "" || len(right) < len(value) && !isSep(right, true)
	return fields, nil
}

func (c *paramContext) expand(cfg *expand.Config, p *syntax.ParamExp, next *syntax.Lit, quoted, ordered bool, nested *nestedResult) ([]string, int, bool, error) {
	env := cfg.Env
	flags, name := parseFlags(p.Param.Value)
	if err := flags.prepareOccurrence(cfg); err != nil {
		return nil, 0, false, err
	}
	flagged := name != p.Param.Value
	if !c.fields {
		if flags.forceSplit || flags.noSplit {
			quoted = true
		}
		flags.forceSplit = false
	} else if e, ok := env.(wordEnv); ok && !quoted && e.opts.shWordSplit && !flags.noSplit && !flags.forceSplit {
		flags.forceSplit = true
		flagged = true
	}
	ifs := " \t\n\x00"
	if v := env.Get("IFS"); v.IsSet() {
		ifs = v.String()
	}
	sep := ifs
	if len(ifs) != 0 {
		_, size := utf8.DecodeRuneInString(ifs)
		if ifs[0] >= utf8.RuneSelf && byteLocale(env) {
			size = 1
		}
		sep = ifs[:size]
	}
	if flags.decodeJoin {
		*flags.join = flagString(*flags.join, env, sep)
	}
	if flags.decodeSplit {
		*flags.split = flagString(*flags.split, env, sep)
	}
	// Keep the extra colon on the AST name so printing a child
	// command round-trips the forced assignment.
	forceAssign := p.Exp != nil && p.Exp.Op == syntax.AssignUnsetOrNull && strings.HasSuffix(name, ":")
	if forceAssign {
		name = strings.TrimSuffix(name, ":")
		if open := strings.IndexByte(name, '['); open > 0 && namePattern.MatchString(name[:open]) {
			index := forcedIndex(name[open:])
			if index == nil || p.Index != nil {
				return nil, 0, false, errIndex
			}
			copy := *p
			copy.Index = index
			p, name = &copy, name[:open]
		}
	}
	name, filter := splitFilter(name)
	zip := strings.HasPrefix(filter, ":^")
	idx := ""
	if zip || filter == ":" && p.Repl != nil {
		if i := strings.LastIndexByte(name, '['); i > 0 {
			if idx = interleaveIndex(name[i:]); idx != "" {
				name = name[:i]
			}
		}
	}
	quotedOperand := len(name) >= 4 && strings.HasPrefix(name, "\"$") && strings.HasSuffix(name, "\"")
	if quotedOperand {
		name = name[1 : len(name)-1]
	}
	inner := strings.HasPrefix(name, "$"+"{")
	if strings.HasPrefix(name, "#$"+"{") || strings.HasPrefix(name, "#$(") || (filter != "" || flagged) && len(name) > 1 && strings.HasPrefix(name, "#") {
		inner = strings.HasPrefix(name, "#$"+"{")
		name = name[1:]
		copy := *p
		copy.Length = true
		p = &copy
	}
	command := strings.HasPrefix(name, "$(")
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

	// A selected default consumes its fields here, before the ordinary
	// argument pass can preserve positional boundaries.
	positional := c.mode != ordinaryWord && plainPositional(p, true)
	if !positional && !namePattern.MatchString(name) && !flagged && !inner && !command && !(name == "" && hasDefault) && !((p.Index != nil || p.Slice != nil || hasDefault || nested != nil || filter != "") && positionalName(name)) {
		return nil, 0, false, nil
	}
	var patterns []defaultPattern
	var v expand.Variable
	if raw, ok := env.(interface{ rawVariable(string) expand.Variable }); ok && name == "RANDOM" && flags.has("t") {
		v = raw.rawVariable(name)
	} else {
		v = env.Get(name)
	}
	if name == "" {
		v = expand.Variable{}
	}
	if command {
		sub, err := flaggedCommand(name)
		if err != nil || cfg.CmdSubst == nil {
			return nil, 0, false, errors.New("invalid command substitution")
		}
		var output strings.Builder
		if err := cfg.CmdSubst(&output, sub); err != nil {
			return nil, 0, false, err
		}
		value := strings.TrimRight(output.String(), "\n")
		v = shellString(value)
		if !quoted && !quotedOperand {
			values, _, _ := splitCommand(cfg, value)
			v = expand.Variable{Set: true, Kind: expand.Indexed, List: values}
		}
		inner = true
	} else if inner {
		var err error
		var operand nestedResult
		v, err = nestedValue(cfg, name, quoted || quotedOperand, &operand)
		if p.Index == nil && p.Slice == nil && p.Repl == nil && filter == "" && !flags.has("P") && (p.Exp == nil || hasDefault) {
			patterns = operand.patterns
		}
		if err != nil {
			return nil, 0, false, err
		}
	}
	indirectIndex := inner && flags.has("P") && p.Index != nil
	if flags.has("P") && name != "" {
		var err error
		name, p, err = indirectName(cfg, p, name, v, inner, flags)
		if err != nil {
			return nil, 0, false, err
		}
		v = expand.Variable{}
		if name != "" {
			v = env.Get(name)
			rest := p.Param.Value[len(name):]
			if v.IsSet() && !flags.has("t") && strings.HasPrefix(rest, "[") {
				index, err := indirectSubscript(rest, v.Kind == expand.Associative)
				if err != nil {
					return nil, 0, false, err
				}
				if p.Index == nil {
					p.Index = index
				} else {
					// A second index written in the source applies to the
					// selected value, not to the original array.
					source := &syntax.ParamExp{Param: &syntax.Lit{Value: name}, Index: index}
					v, err = expandNestedParam(cfg, source, false, &nestedResult{})
					if err != nil {
						return nil, 0, false, err
					}
				}
			}
		}
		inner = false
	}
	if flags.has("t") && !inner && name != "" {
		if e, ok := env.(interface {
			parameterType(string, expand.Variable) string
		}); ok {
			if t := e.parameterType(name, v); t != "" {
				v = shellString(t)
			}
		}
	}
	// In ${(P)${name}[i]}, the subscript selects from the expanded
	// values. In ${${(P)name}[key]}, the outer lookup still has a map.
	if indirectIndex && v.Kind == expand.Associative {
		if w, ok := p.Index.(*syntax.Word); !ok || (w.Lit() != "@" && w.Lit() != "*") {
			v = expand.Variable{Kind: expand.Indexed, Set: true, List: paramFlags{}.entries(env, name, v.Map)}
		}
	}
	slice, mods, modErr := bracedModifiers(p.Slice)
	if p.Short {
		var consumed int
		mods, consumed = parseModifiers(suffix, false)
		used += consumed
	}
	assoc := v.Kind == expand.Associative
	scalar := !assoc && v.Kind != expand.Indexed
	transform := p.Repl != nil || removesPattern(p.Exp)
	if scalar && name != "LINENO" && name != "RANDOM" && !transform && filter == "" && !inner && nested == nil && !(ordered && !p.Excl && p.Names == 0 && p.Slice == nil) && !flagged && !hasDefault && len(mods) == 0 && p.Index == nil && !strings.HasPrefix(suffix, "[") && !length && p.Slice == nil {
		return nil, 0, false, nil
	}
	if !v.IsSet() && !flags.has("+") && cfg.NoUnset && p.Exp == nil {
		return nil, 0, false, expand.UnsetParameterError{Node: p, Message: "unbound variable"}
	}
	var search, selection string
	var writeIndex syntax.ArithmExpr
	literalKey := false
	if w, ok := p.Index.(*syntax.Word); ok && w.Lit() != "" {
		token := "[" + w.Lit() + "]"
		if sub, pick := searchSpan(token); sub == w.Lit() {
			search = sub
			if pick != "" {
				search, selection = sub[:len(sub)-2-len(pick)], pick
			}
			if selection != "" && !assoc {
				return nil, 0, false, errIndex
			}
		}
	} else if p.Short {
		search = searchSubscript(suffix)
	}
	// A set test on a missing table has no entry to look up. Avoid
	// treating a literal key as the name of an arithmetic variable.
	missingTest := !v.IsSet() && flags.has("+")
	var cut *wordCut
	if w, ok := p.Index.(*syntax.Word); ok && len(w.Parts) == 1 && w.Lit() == "" && w.Pos() == w.End() || p.Short && strings.HasPrefix(suffix, "[]") {
		if quoted {
			return nil, 0, false, declarationError{"", "invalid subscript"}
		}
		if !assoc {
			return nil, 0, false, errEmptyIndex
		}
		literalKey = true
		if p.Short {
			used += 2
		}
	} else if search != "" {
		if p.Short {
			used += len(search) + 2
		}
		// A standalone (e) selects a single map entry even for * and @.
		// On arrays and strings its operand is still an arithmetic index.
		if l, r, pair := searchRange(search); pair && !assoc {
			var err error
			idx, cut, err = searchBounds(cfg, p, v, l, r)
			if err != nil {
				return nil, 0, false, err
			}
			search = ""
		} else if f, err := parseSearch(search, "iIrR", cfg); err == nil && (f.mode == 'w' || scalar && f.words) {
			if assoc {
				literalKey = true
				idx, err = searchPattern(cfg, p, f.pattern)
			} else {
				idx, cut, err = wordIndex(cfg, p, v, f)
				if f.mode == 'i' || f.mode == 'I' {
					v = expand.Variable{Set: true, Kind: expand.String, Str: idx}
					idx = "@"
				}
			}
			if err != nil {
				return nil, 0, false, err
			}
			search = ""
		} else if raw, ok := strings.CutPrefix(search, "(e)"); ok {
			var err error
			if assoc {
				literalKey = true
				idx, err = searchPattern(cfg, p, raw)
			} else {
				idx, err = shortIndexText(cfg, raw)
			}
			if err != nil {
				return nil, 0, false, err
			}
			search = ""
		}
	} else if p.Index != nil {
		var err error
		if assoc {
			// Only a literal [*] or [@] selects the whole table.
			literalKey = !wholeArrayIndex(p.Index)
			mode := directAssocKey
			if quoted {
				mode = quotedAssocKey
			}
			idx, err = buildAssocKey(cfg, p.Index, mode)
			if err == nil && !p.Short && p.Param.End().IsValid() && p.Index.Pos().IsValid() {
				start, end := p.Index.Pos().Offset(), assocEnd(cfg, p.Index)
				idx = assocBlanks(cfg, p.Param.End().Offset()+1, start) + idx
				if p.Exp == nil && p.Repl == nil && p.Slice == nil && p.Rbrace.IsValid() {
					idx += assocBlanks(cfg, end, p.Rbrace.Offset()-1)
				}
			}
		} else if key, ok := p.Index.(*syntax.Word); missingTest && ok && namePattern.MatchString(key.Lit()) {
			idx = "0"
		} else {
			// Resolve nested source expressions before reading the index.
			// Never parse an expanded parameter value as shell input.
			var expr syntax.ArithmExpr
			expr, err = nestedArithmeticText(cfg, indexExpansion, p.Index)
			if err == nil {
				idx, err = readIndex(cfg, expr)
				writeIndex = expr
			}
		}
		if err == errIndex && !indirectIndex && p.Exp != nil &&
			(p.Exp.Op == syntax.AssignUnset || p.Exp.Op == syntax.AssignUnsetOrNull) {
			return nil, 0, false, invalidScalarIndex(name)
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
		if assoc && strings.Contains(idx, "[") && !strings.HasPrefix(idx, "$") {
			if end := assocBracketEnd(suffix); end > 0 {
				idx = suffix[1:end]
			}
		}
		used += len(idx) + 2
		if assoc {
			if strings.ContainsAny(idx, "$\\") {
				literalKey = true
				if name, _, indexed := strings.Cut(idx[1:], "["); indexed && idx[0] == '$' {
					sub := nestedKeyIndex(suffix, len(name)+2)
					if sub == "" {
						return nil, 0, false, errIndex
					}
					inner := &syntax.ParamExp{Short: true, Param: &syntax.Lit{Value: name}}
					var err error
					idx, err = arrayLiteral(cfg, &syntax.Word{Parts: []syntax.WordPart{inner, &syntax.Lit{Value: sub}}})
					if err != nil {
						return nil, 0, false, err
					}
					used++ // outer closing bracket
				} else {
					// Expand each name once, keeping the surrounding punctuation
					// and all bytes of the substituted value as key text.
					var err error
					escapes := `$\`
					if quoted {
						escapes += `"`
					}
					idx, err = expandKeyText(cfg, p, idx, escapes)
					if err != nil {
						return nil, 0, false, err
					}
				}
			}
		} else if missingTest && namePattern.MatchString(idx) {
			idx = "0"
		} else if idx != "@" && idx != "*" {
			var err error
			idx, err = parseShortIndex(cfg, idx, true)
			if err != nil {
				return nil, 0, false, err
			}
		}
	}
	// A short parameter can take path modifiers after its subscript.
	// used also counts the name in $#name, but suffix excludes it.
	if p.Short && next != nil && strings.HasPrefix(suffix, "[") && used <= len(next.Value) {
		var consumed int
		mods, consumed = parseModifiers(next.Value[used:], false)
		used += consumed
	}
	if p.Excl || p.Names != 0 {
		return nil, 0, false, errors.New("unsupported array expansion")
	}
	list := v.List
	if assoc {
		list = nil
	}
	count := len(list)
	single := literalKey || (p.Index != nil || idx != "" || strings.HasPrefix(suffix, "[")) && idx != "@" && idx != "*"
	// A numeric subscript reads the special parameter for each bound
	// before fetching the string to slice. A zero index selects nothing.
	if single && name == "RANDOM" && v.IsSet() && !flags.has("t") && idx != "0" {
		if strings.Contains(idx, ",") {
			env.Get(name)
		}
		v = env.Get(name)
	}
	if assoc && (name == "commands" || name == "parameters" || jobParameterName(name) && single && search == "") {
		if e, ok := env.(interface {
			lookupTable(string, string, bool) (map[string]string, bool)
		}); ok {
			if table, ok := e.lookupTable(name, idx, single && search == ""); ok {
				v.Map = table
			}
		}
	}
	if assoc && nested != nil && !single && p.Index == nil && flags.opts == "P" && flags.left == nil && flags.right == nil && flags.join == nil && flags.split == nil && filter == "" && p.Exp == nil && p.Repl == nil && p.Slice == nil && !length {
		nested.assoc = &v
		return nil, used, true, nil
	}
	if assoc && !single {
		list = flags.entries(env, name, v.Map)
		count = len(v.Map)
	}
	set := v.IsSet()

	// Keep subscripts and slice bounds in the same units as scalar
	// length. In C and POSIX, even a valid UTF-8 sequence spans bytes.
	bytes := byteLocale(env)
	if scalar {
		list = []string{v.Str}
		count = padLength(v.Str, bytes)
	}
	if search != "" && assoc {
		var err error
		list, err = searchAssoc(cfg, p, v.Map, search, selection, flags)
		if err != nil {
			return nil, 0, false, err
		}
		count = len(list)
		single = false
	}
	isRange := single && !assoc && strings.Contains(idx, ",")
	if isRange {
		left, right, _ := strings.Cut(idx, ",")
		start, err := arrayOffset(left, count)
		if err != nil {
			return nil, 0, false, err
		}
		end, err := arrayOffset(right, count)
		if err != nil {
			return nil, 0, false, err
		}
		// A range of a set parameter stays set even when it returns
		// no fields. Only the explicit zero subscript pair is unset.
		set = set && idx != "0,0"
		if left == "0" {
			start = 0
		}
		if cut != nil {
			lo, hi := cut.bounds(start, end+1, bytes)
			value := metaDecode(cut.source[lo:max(lo, hi)])
			list, count = []string{value}, padLength(value, bytes)
		} else if !scalar && ((start < 0 && end >= start) || (start >= count && end > start) || (idx == "0,0" && count == 0)) {
			// A forward range starting outside the array yields one
			// empty element, visible to length, (@) and null tests.
			// A singleton past the end yields no elements. For [0,0]
			// an empty array has one empty field but still tests unset.
			list, count = []string{""}, 1
		} else {
			list, count = subsequence(list, scalar, bytes, count, start, end+1)
		}
		single = false
	}
	if single {
		value := ""
		if search != "" {
			var err error
			value, set, err = searchValue(cfg, p, v, search)
			if err != nil {
				return nil, 0, false, err
			}
		} else if assoc {
			if name == "termcap" {
				if e, ok := env.(wordEnv); ok && e.machine != nil && !e.machine.localParameter(name) && e.assoc[name] == nil {
					idx = terminalKey(idx)
				}
			}
			value, set = v.Map[idx]
			if !set && name == "options" {
				if e, ok := env.(wordEnv); ok && e.assoc[name] == nil && (e.machine == nil || !e.machine.localParameter(name)) {
					value, set = e.optionSubscript(idx)
				}
			}
			if name == "history" && !set {
				if e, ok := env.(wordEnv); ok && e.machine != nil && !e.machine.localParameter(name) {
					h := &e.machine.events
					if n := len(h.events); n > 0 && idx == strconv.Itoa(h.last) {
						value, set = h.events[n-1].text, true
					}
				}
			}
			// Zsh returns a set, empty scalar for an unknown source key,
			// without adding the key to the enumerated function table.
			if !set && (name == "functions_source" || name == "dis_functions_source") {
				if e, ok := env.(wordEnv); ok && e.machine != nil && e.machine.functionSourceParameter(name) {
					set = true
				}
			}
		} else {
			i, err := arrayOffset(idx, count)
			if err != nil {
				return nil, 0, false, err
			}
			set = set && i >= 0 && i < count
			if set {
				if scalar {
					value = scalarSlice(v.Str, i, i+1, bytes)
				} else {
					value = list[i]
				}
			}
		}
		// A nonzero scalar position beyond the end is set but empty.
		// An unset-only default must leave the scalar intact.
		if !indirectIndex && scalar && v.IsSet() && idx != "0" && search == "" {
			set = true
		}
		if assoc && set && flags.has("k") && !flags.has("v") {
			value = idx
		}
		if indirectIndex && flags.has("k") && !scalar && search == "" {
			value, set = idx, true
		}
		if !hasDefault && !set && cfg.NoUnset && !flags.has("+") && (!scalar || idx == "0") {
			if flags.has("P") && !indirectIndex {
				return nil, 0, false, expand.UnsetParameterError{Node: p, Message: "unbound variable"}
			}
			if length {
				return nil, 0, false, unsetParameter(name + "[" + idx + "]")
			}
			return nil, 0, false, expand.UnsetParameterError{Node: p, Message: "subscript [" + idx + "] not set"}
		}
		count = padLength(value, bytes)
		list = []string{value}
	}
	if slice != nil {
		var err error
		positionalArray := !scalar && !single && (name == "@" || name == "*" || name == "argv")
		list, count, err = sliceParameter(cfg, slice, list, count, scalar || single, bytes, positionalArray)
		if err != nil {
			return nil, 0, false, err
		}
	}
	if modErr != nil {
		return nil, 0, false, modErr
	}
	preserveFields := false
	// In quotes, ordinary arrays become scalar subjects before defaults
	// and substitutions. Explicit field selection keeps the array intact.
	quotedArray := quoted && !length && !single && !scalar && idx != "@" && name != "@" && !flags.has("@")
	if zip {
		ref, _ := arrayOperand(filter)
		other := env.Get(ref)
		if ref != "" && !other.IsSet() && cfg.NoUnset {
			return nil, 0, false, expand.UnsetParameterError{Node: p, Message: ref + ": parameter not set"}
		}
		if ref != "" && other.IsSet() && (set || !scalar) {
			right := other.List
			switch other.Kind {
			case expand.Associative:
				right = []string{strings.Join(paramFlags{}.entries(env, ref, other.Map), " ")}
			case expand.Indexed:
			default:
				right = []string{other.Str}
			}
			// In double quotes Zsh joins only the left input. The resulting
			// pairs remain distinct even without the @ flag.
			if quoted && !flags.has("@") && idx != "@" && !length && !scalar && !single {
				joined, err := flags.joinFields(list, sep)
				if err != nil {
					return nil, 0, false, err
				}
				list = []string{joined}
			}
			var err error
			list, err = interleave(list, right, strings.HasPrefix(filter, ":^^"))
			if err != nil {
				return nil, 0, false, err
			}
			count = len(list)
			scalar, single = false, false
			preserveFields = true
			if quoted && !length && !flags.has("@") && idx != "@" && len(list) == 0 {
				list = []string{""}
			}
		}
	} else if filter != "" && p.Repl == nil {
		if quoted && !flags.has("@") && !length && !scalar {
			list = []string{strings.Join(list, sep)}
			scalar = true
		}
		var err error
		list, err = filterElements(cfg, p, list, filter, flags.has("M"))
		if err != nil {
			return nil, 0, false, err
		}
		count = len(list)
		if scalar && count == 1 {
			count = padLength(list[0], bytes)
		}
	} else if p.Repl != nil || p.Exp != nil && !hasDefault {
		var err error
		// Quoted arrays are one subject unless fields are explicitly preserved.
		if quotedArray && !flags.forceSplit {
			joined, err := flags.joinFields(list, sep)
			if err != nil {
				return nil, 0, false, err
			}
			list = []string{joined}
			scalar = true
		}
		mode := partialMatch
		if filter == ":" {
			mode = wholeScalar
			if !single && !scalar {
				mode = wholeElements
			}
		}
		// Replacement words inherit the outer quotes. Keep the original
		// tree intact across repeated calls and capture expansion.
		if quoted && p.Repl != nil && p.Repl.With != nil {
			param, repl := *p, *p.Repl
			word := *repl.With
			word.Parts = slices.Clone(word.Parts)
			// Single quotes inside the surrounding double quotes are
			// literal. Never reinterpret their contents as program text.
			for i, part := range word.Parts {
				if q, ok := part.(*syntax.SglQuoted); ok && !q.Dollar {
					literal := *q
					literal.Value = "'" + q.Value + "'"
					word.Parts[i] = &literal
				}
			}
			repl.With = defaultWord(&word, true)
			param.Repl = &repl
			p = &param
		}
		list, err = transformElements(cfg, p, flags, list, mode)
		if err != nil {
			return nil, 0, false, err
		}
		if mode == wholeElements {
			count = len(list)
		} else if (single || scalar) && len(list) > 0 {
			count = padLength(list[0], bytes)
		}
	}
	keepEmpty := false
	if hasDefault {
		var replaced bool
		var err error
		// An array containing an empty element is nonnull. A quoted
		// array is tested as a scalar with its selected join separator.
		if quotedArray {
			joined, err := flags.joinFields(list, sep)
			if err != nil {
				return nil, 0, false, err
			}
			list = []string{joined}
		}
		arraySubject := !single && !scalar && !quotedArray
		arrayMode := strings.Count(flags.opts, "A")
		assignable := (scalar || arrayMode > 0) && !single && p.Index == nil && namePattern.MatchString(name)
		// A read can use a prefix. A write must resolve the full name.
		var element *elementWrite
		if flags.has("P") && p.Param.Value != name {
			assignable = false
			if arrayMode == 0 && !indirectIndex {
				element = &elementWrite{target: p.Param.Value, kind: v.Kind, index: idx, single: single && search == "" && cut == nil}
			}
		} else if !flags.has("P") && p.Index != nil && (single || isRange && writeIndex != nil) && search == "" && cut == nil && arrayMode == 0 && namePattern.MatchString(name) {
			element = &elementWrite{kind: v.Kind, index: idx, single: true, expr: writeIndex}
		}
		var result wordResult
		list, replaced, err = result.parameterDefault(cfg, p, name, sep, list, set && !forceAssign, arraySubject, assignable, quoted, flags.forceSplit, arrayMode, element)
		if err != nil {
			return nil, 0, false, err
		}
		if replaced {
			patterns = result.patterns
			// The operand has already joined bare arrays inside quotes.
			// Preserve the boundaries of embedded "$@" and its affixes.
			preserveFields = quoted && len(list) > 1 || explicitFields(p.Exp.Word)
			if quoted && len(list) == 0 && arrayMode == 0 {
				list = []string{""}
			}
			if result.keepEmpty {
				// Resplitting the selected fields would discard inner quotes.
				flags.forceSplit = false
			}
			if arrayMode > 0 && (p.Exp.Op == syntax.AssignUnsetOrNull || p.Exp.Op == syntax.AssignUnset) {
				list, err = flags.assignArrayDefault(cfg, name, sep, list, arrayMode > 1, bytes)
				if err != nil {
					return nil, 0, false, err
				}
				preserveFields = flags.split != nil
				quotedArray = quoted && !length && !flags.has("@") && !preserveFields
				flags.split = nil
				if !quoted {
					flags.join = nil
				}
			}
			scalar, single = !result.array && len(list) <= 1, false
			keepEmpty = result.keepEmpty
			count = len(list)
			if count == 1 && scalar && !(keepEmpty && list[0] == "") {
				count = padLength(list[0], bytes)
			}
		}
	}
	if flags.has("+") {
		if set {
			return []string{"1"}, used, true, nil
		}
		return []string{"0"}, used, true, nil
	}
	// Character conversion precedes length, case, splitting and quoting.
	// Quoted arrays are joined first unless the expansion preserves fields.
	if flags.has("#") {
		if quoted && !length && !preserveFields && !flags.has("@") && idx != "@" && name != "@" && !single && !scalar {
			joined, err := flags.joinFields(list, sep)
			if err != nil {
				return nil, 0, false, err
			}
			list = []string{joined}
		}
		e, _ := env.(wordEnv)
		chars := make([]string, len(list))
		for i, s := range list {
			v, err := e.machine.parameterCharacter(s, bytes)
			if err != nil {
				return nil, 0, false, err
			}
			chars[i] = v
		}
		list = chars
		if (single || scalar) && len(list) == 1 {
			count = 1
		}
	}
	// The last c, w or W selects how to count the modified values.
	// Joining, splitting and quoting must not transform them first.
	var countMode byte
	if i := strings.LastIndexAny(flags.opts, "cwW"); length && i >= 0 {
		countMode = flags.opts[i]
		if _, err := flags.quoteLevel(); err != nil {
			return nil, 0, false, err
		}
	}
	// Apply colon modifiers before the outer parameter flags.
	// A quoted array slice retains its joined text. Only an explicit
	// field selection (e.g. "${a[@]:1:t}") modifies each sliced element.
	if slice != nil && quotedArray && !flags.splits() {
		mods = nil
	}
	if len(mods) > 0 {
		context, _ := cfg.Env.(wordEnv)
		if err := resolveSubstitutions(mods, context.machine); err != nil {
			return nil, 0, false, err
		}
		// In quotes, apply modifiers to the joined value except when
		// the subscript or flags explicitly preserve separate fields.
		if quoted && !length && !preserveFields && name != "@" && idx != "@" && !flags.has("@") && !flags.splits() {
			list = []string{strings.Join(list, sep)}
		} else {
			// Do not modify the array shared with the caller.
			list = append([]string(nil), list...)
		}
		for i, s := range list {
			for _, mod := range mods {
				var err error
				s, err = mod.apply(s, bytes)
				if err != nil {
					return nil, 0, false, err
				}
			}
			list[i] = s
		}
		if (single || scalar) && len(list) > 0 {
			count = padLength(list[0], bytes)
		}
	}
	// Display width affects the selected scalar, never its indices or
	// the element count of an array. Measure before the outer flags.
	if length && countMode == 0 && flags.has("m") && (scalar || single) && len(list) == 1 {
		count = flags.measure(bytes).length(list[0])
	}
	if flagged && countMode == 0 {
		// Explicit s and f split a single string even outside quotes and
		// with [@]. Only the (@) flag splits the elements independently.
		// Tokenization (z) follows the usual quoted-array rules instead.
		joinBeforeSplit := flags.split != nil && !flags.has("@")
		// Associative keys and values join just like an indexed array.
		// Sorting, deduplication and quoting see the resulting scalar.
		joinQuoted := quotedArray && !preserveFields && !flags.forceSplit
		if flags.join == nil && !length && !single && !scalar && (joinBeforeSplit || joinQuoted) {
			list = []string{strings.Join(list, sep)}
		}
		var err error
		if flags.has("%") {
			env, _ := cfg.Env.(wordEnv)
			flags.prompt = env.machine.promptContext()
			flags.prompt.Status = env.status
			if strings.Count(flags.opts, "%") == 1 {
				flags.prompt.Percent, flags.prompt.Bang = true, false
			}
		}
		if strings.ContainsAny(flags.opts, "oOin-") {
			flags.collate = shellLocale(env, "LC_COLLATE")
		}
		flags.byteMode = bytes
		if flags.forceSplit && flags.split == nil && !length && (ifs != "" || len(list) == 1) {
			value, err := flags.joinFields(list, sep)
			if err != nil {
				return nil, 0, false, err
			}
			flags.join = nil
			list, err = c.split(value, ifs, bytes)
			if err != nil {
				return nil, 0, false, err
			}
		}
		var warn func(error)
		if e, ok := env.(wordEnv); ok && e.machine != nil {
			warn = func(err error) { e.machine.reportCommandError("", err) }
		}
		list, err = flags.applyWithWarnings(list, warn)
		if err != nil {
			return nil, 0, false, err
		}
	}
	if flags.has("D") && countMode == 0 {
		e, _ := env.(wordEnv)
		for i, s := range list {
			list[i] = e.machine.directoryParameter(s, bytes)
		}
		var err error
		list, err = flags.finish(list)
		if err != nil {
			return nil, 0, false, err
		}
	}
	switch countMode {
	case 'c':
		count = flags.characterCount(list, bytes)
	case 'w', 'W':
		count = wordCount(list, ifs, flags.split, countMode == 'W', bytes)
	}
	if flags.left != nil || flags.right != nil {
		if length {
			list = []string{strconv.Itoa(count)}
		}
		var err error
		list, err = flags.pad(cfg, sep, list)
		if err != nil {
			return nil, 0, false, err
		}
		if length {
			return list, used, true, nil
		}
	}
	if length {
		return []string{strconv.Itoa(count)}, used, true, nil
	}
	if c.fields && !quoted && len(patterns) > 0 && len(patterns) == len(list) && !flags.splits() && flags.join == nil && strings.Trim(flags.opts, "ULC@") == "" && len(mods) == 0 {
		for i, pat := range patterns {
			patterns[i] = pat.converted(list[i], flags)
		}
		c.result.patterns = patterns
	}
	c.result.keepEmpty = keepEmpty
	c.result.array = !scalar && !single && flags.join == nil
	// A single split field behaves like a scalar. Tokenizing an
	// unjoined array preserves its original array context.
	if flags.splits() {
		c.result.array = len(list) > 1 || flags.has("z") && c.result.array && !quotedArray
	} else if quoted && !preserveFields && !flags.has("@") && idx != "@" && name != "@" {
		c.result.array = false
	}
	if nested != nil {
		nested.array = c.result.array
		nested.patterns = c.result.patterns
		// Outer operators see only nonempty split fields unless the
		// quoted (@) expansion explicitly preserves empty elements.
		if flags.split != nil && !(quoted && flags.has("@")) {
			fields := list[:0]
			for _, field := range list {
				if field != "" {
					fields = append(fields, field)
				}
			}
			return fields, used, true, nil
		}
	}
	if quoted && (flags.has("z") && len(list) == 0 || flags.split != nil && len(list) == 1 && list[0] == "") {
		return []string{""}, used, true, nil
	}
	// Scalar assignment operands retain empty elements between separators.
	if c.mode == unsplitAssignment && !scalar && !single {
		return []string{strings.Join(list, sep)}, used, true, nil
	}
	if quoted && !preserveFields && name != "@" && idx != "@" && !flags.has("@") && !flags.splits() {
		return []string{strings.Join(list, sep)}, used, true, nil
	}
	e, _ := env.(wordEnv)
	c.rc = c.fields && (flags.rc || e.opts.rcExpandParam && !flags.noRC) &&
		(flags.splits() || !scalar && !single && flags.join == nil)
	// Keep split boundaries until adjacent word parts have been attached.
	c.array = c.fields && nested == nil && !quoted && !keepEmpty &&
		(flags.split != nil || !scalar && !single && flags.join == nil && !flags.splits())
	if c.rc || c.array {
		return list, used, true, nil
	}
	if flags.forceSplit && flags.split == nil {
		return list, used, true, nil
	}
	if nested == nil && !quoted && !keepEmpty || (flags.splits() && !flags.has("@")) {
		var nonempty []string
		// Inside quotes the first and last fields carry the surrounding
		// word, even if the split removed all of their characters.
		for i, s := range list {
			if s != "" || quoted && flags.split != nil && len(list) > 1 && (i == 0 || i == len(list)-1) {
				nonempty = append(nonempty, s)
			}
		}
		list = nonempty
	}
	return list, used, true, nil
}

func byteLocale(env expand.Environ) bool {
	value := shellLocale(env, "LC_CTYPE")
	return value == "C" || value == "POSIX"
}

func shellLocale(env expand.Environ, category string) string {
	for _, key := range []string{"LC_ALL", category, "LANG"} {
		// Looking up the case attribute of a locale variable would
		// recurse through displayScalar. Read its assigned spelling.
		var value string
		if w, ok := env.(wordEnv); ok {
			value = w.rawVariable(key).String()
		} else {
			value = env.Get(key).String()
		}
		if value != "" {
			return value
		}
	}
	return "C"
}

// Arithmetic expansion errors abort the surrounding list. A failing
// let command or an invalid index can still be handled.
type mathExpansionError struct{ error }

func (e mathExpansionError) Unwrap() error { return e.error }

var errExpansionDivision = errors.New("division by zero")

var errCharacterRange = errors.New("character not in range")

func arrayWords(cfg *expand.Config, fields bool, words ...*syntax.Word) ([]*syntax.Word, error) {
	var result wordResult
	return result.expandWords(cfg, fields, ordinaryWord, words...)
}

// A selected default can produce a single array element. Track its
// origin during expansion so skipped branches cannot affect the type.
type wordResult struct {
	patterns         []defaultPattern
	array, keepEmpty bool
}

func (result *wordResult) expandWords(cfg *expand.Config, fields bool, mode operandMode, words ...*syntax.Word) ([]*syntax.Word, error) {
	// arrayWords runs before the ordinary scalar pass. Snapshot plain
	// references in lexical order when a later default or arithmetic expansion can write a scalar.
	ordered := false
	for _, w := range words {
		syntax.Walk(w, func(n syntax.Node) bool {
			// Short unbraced subscripts are still literal tokens here.
			if lit, ok := n.(*syntax.Lit); ok && strings.HasPrefix(lit.Value, "[") && (strings.Contains(lit.Value, "++") || strings.Contains(lit.Value, "--")) {
				ordered = true
			}
			if arithmeticWrite(n) {
				ordered = true
			}
			if p, ok := n.(*syntax.ParamExp); ok && (strings.Contains(p.Param.Value, ":=") || p.Exp != nil && (p.Exp.Op == syntax.AssignUnsetOrNull || p.Exp.Op == syntax.AssignUnset)) {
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
		var prefixes [][]syntax.WordPart
		// Bound total copied word parts as well as result cardinality.
		remaining := 16 * maxArraySize
		// Distribute each RC array over the current word only. Keep the
		// suffix shared until a field boundary so side effects run once.
		flush := func() {
			if prefixes == nil {
				if len(parts) != 0 {
					out = append(out, &syntax.Word{Parts: parts})
				}
			} else {
				for _, prefix := range prefixes {
					remaining -= len(parts)
					if remaining < 0 {
						break
					}
					if len(prefix)+len(parts) != 0 {
						out = append(out, &syntax.Word{Parts: append(prefix, parts...)})
					}
				}
			}
			prefixes, parts = nil, nil
		}
		var visit func([]syntax.WordPart, bool) error
		visit = func(in []syntax.WordPart, quoted bool) error {
			for i := 0; i < len(in); i++ {
				part := in[i]
				switch part.(type) {
				case *syntax.SglQuoted, *syntax.DblQuoted:
					result.keepEmpty = true
				}
				if q, ok := part.(*syntax.SglQuoted); ok && q.Dollar && strings.Contains(q.Value, "\\U") {
					if byteLocale(cfg.Env) {
						return errCharacterRange
					}
					var value unicodeQuote
					decodeEscapes(&value, q.Value, false, false, true)
					part = &syntax.SglQuoted{Value: value.String()}
					changed = true
				}
				if ar, ok := part.(*syntax.ArithmExp); ok {
					formatted, err := arithmeticTextAt(cfg, ar.X, ar.Right.Offset())
					if err != nil {
						if err.Error() == errExpansionDivision.Error() {
							return errExpansionDivision
						}
						if !arithmeticDiagnostic(err) && strings.HasPrefix(err.Error(), "bad math expression: ") {
							return mathExpansionError{err}
						}
						return err
					}
					changed = true
					parts = append(parts, &syntax.SglQuoted{Value: formatted})
					continue
				}
				if q, ok := part.(*syntax.DblQuoted); ok && len(q.Parts) > 0 {
					inner := q.Parts
					joined := false
					// A quote inside "$a["key"]" ends one parsed quote
					// and starts another. Join adjacent reads in one pass.
					for len(inner) >= 2 && i+1 < len(in) {
						n := len(inner)
						param, _ := inner[n-2].(*syntax.ParamExp)
						open, _ := inner[n-1].(*syntax.Lit)
						tail, used := quotedAssocTail(cfg, param, open, in[i+1:], true)
						if used == 0 {
							break
						}
						if !joined {
							inner = slices.Clone(inner)
							joined = true
						}
						inner = append(inner[:n-1], tail...)
						i += used
					}
					if err := visit(inner, true); err != nil {
						return err
					}
					continue
				}
				// Capture in lexical order. The generic expansion path strips
				// embedded NULs, which Zsh retains in quoted words and scalars.
				if sub, ok := part.(*syntax.CmdSubst); ok && cfg.CmdSubst != nil {
					var output strings.Builder
					err := cfg.CmdSubst(&output, sub)
					value := strings.TrimRight(output.String(), "\n")
					if err != nil {
						return err
					}
					changed = true
					if fields && !quoted {
						result.array = true
						values, leading, trailing := splitCommand(cfg, value)
						if leading {
							flush()
						}
						for j, v := range values {
							if j > 0 {
								flush()
							}
							parts = append(parts, &syntax.SglQuoted{Value: v})
						}
						if trailing {
							flush()
						}
					} else {
						parts = append(parts, &syntax.SglQuoted{Value: value})
					}
					continue
				}
				if p, ok := part.(*syntax.ParamExp); ok {
					var next *syntax.Lit
					if i+1 < len(in) {
						next, _ = in[i+1].(*syntax.Lit)
					}
					skip := 0
					if p.Short && next != nil && strings.HasPrefix(next.Value, "[") && !strings.Contains(next.Value, "]") && namePattern.MatchString(p.Param.Value) {
						var err error
						if tail, used := quotedAssocTail(cfg, p, next, in[i+2:], false); used > 0 {
							next, skip = tail[0].(*syntax.Lit), used
						} else {
							next, skip, err = shortIndex(cfg, in[i+1:])
						}
						if err == errIndex && cfg.Env.Get(p.Param.Value).Kind == expand.Associative {
							return declarationError{"", "invalid subscript"}
						}
						if err != nil {
							return err
						}
					}
					context := paramContext{fields: fields, mode: mode}
					values, n, handled, err := context.expand(cfg, p, next, quoted, ordered, nil)
					if err != nil {
						return err
					}
					if handled {
						result.array = result.array || context.result.array
						result.keepEmpty = result.keepEmpty || context.result.keepEmpty
						changed = true
						flags, _ := parseFlags(p.Param.Value)
						if context.rc && prefixes == nil {
							prefixes = [][]syntax.WordPart{nil}
						}
						var variants [][]syntax.WordPart
						if context.rc {
							if len(values) > 0 && len(prefixes) > maxArraySize/len(values) {
								return errors.New("array too large")
							}
							variants = make([][]syntax.WordPart, 0, len(values))
						}
						base := parts
						for j, v := range values {
							if context.rc {
								parts = nil
							} else if j > 0 {
								flush()
							}
							if !quoted && v == "" && !context.rc && (context.array || j == 0 && context.softStart || j == len(values)-1 && context.softEnd) {
								continue
							}
							if !quoted && flags.has("~") {
								if env, ok := cfg.Env.(wordEnv); ok && len(parts) == 0 && !env.opts.noEquals && strings.HasPrefix(v, "=") && len(v) > 1 {
									v, err = lookupEquals(v, env)
									if err != nil {
										return err
									}
								}
								env, _ := cfg.Env.(wordEnv)
								parts = appendPatternValue(parts, v, env.opts.shGlob)
							} else if len(context.result.patterns) == len(values) && context.result.patterns[j] != nil {
								parts = append(parts, context.result.patterns[j]...)
							} else if !context.rc || quoted || v != "" {
								parts = append(parts, &syntax.SglQuoted{Value: v})
							}
							if context.rc {
								variants = append(variants, parts)
							}
						}
						if context.rc {
							nextPrefixes := make([][]syntax.WordPart, 0, len(prefixes)*len(variants))
							for _, prefix := range prefixes {
								for _, variant := range variants {
									remaining -= len(prefix) + len(base) + len(variant) + 1
									if remaining < 0 {
										return errors.New("array too large")
									}
									row := make([]syntax.WordPart, 0, len(prefix)+len(base)+len(variant))
									row = append(row, prefix...)
									row = append(row, base...)
									nextPrefixes = append(nextPrefixes, append(row, variant...))
								}
							}
							prefixes, parts = nextPrefixes, nil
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
			if remaining < 0 {
				return nil, errors.New("array too large")
			}
		} else {
			out = append(out[:start], w)
		}
	}
	return out, nil
}

func arrayFields(cfg *expand.Config, words ...*syntax.Word) ([]string, error) {
	args, err := arrayWords(cfg, true, words...)
	if err != nil {
		return nil, err
	}
	return nativeFields(cfg, args...)
}

func arrayLiteral(cfg *expand.Config, w *syntax.Word) (string, error) {
	return literalWords(cfg, w, false)
}

func assignmentLiteral(cfg *expand.Config, w *syntax.Word) (string, error) {
	return literalWords(cfg, w, true)
}

func literalWords(cfg *expand.Config, w *syntax.Word, assignment bool) (string, error) {
	if w == nil {
		return "", nil
	}
	words, err := arrayWords(cfg, false, w)
	if err != nil {
		return "", err
	}
	var values []string
	for _, word := range words {
		word, err := directoryWord(cfg, word, assignment)
		if err != nil {
			return "", err
		}
		literal := expand.Literal
		if assignment {
			literal = assignmentValue
		}
		v, err := literal(cfg, word)
		if err != nil {
			return "", err
		}
		values = append(values, v)
	}
	return strings.Join(values, " "), nil
}

// Declaration arguments expand together, but each subscript modifies the
// parameter as it exists when the builtin reaches that item. Save expanded
// words as quoted data so neither substitutions nor globbing run twice.
type elementDecl struct {
	cfg    expand.Config
	assign syntax.Assign
	value  string
	key    string
}

func elementName(a *syntax.Assign, src string) (string, error) {
	k := a.Name.Value
	if !namePattern.MatchString(k) {
		return "", invalidDeclaration("", k)
	}
	if !a.Name.Pos().IsValid() {
		if w, ok := a.Index.(*syntax.Word); ok && w.Lit() != "" {
			return k + "[" + w.Lit() + "]", nil
		}
	}
	i, j := int(a.Name.End().Offset()), int(a.Index.End().Offset())
	if i >= 0 && j > i && j < len(src) && src[i] == '[' && src[j] == ']' {
		return k + src[i:j+1], nil
	}
	return "", errIndex
}

func prepareElement(cfg *expand.Config, a *syntax.Assign, src, expanded string) (declItem, error) {
	key, err := elementName(a, src)
	if err != nil {
		return declItem{}, err
	}
	// A simple parameter in the subscript expands with the arguments.
	if word, ok := a.Index.(*syntax.Word); ok && len(word.Parts) == 1 {
		if par, ok := word.Parts[0].(*syntax.ParamExp); ok && par.Short && namePattern.MatchString(par.Param.Value) && par.Index == nil && par.Exp == nil && !par.Length && !par.Excl {
			key = a.Name.Value + "[" + cfg.Env.Get(par.Param.Value).String() + "]"
		}
	}
	if a.Append {
		key += "+"
	}
	e := &elementDecl{cfg: *cfg, assign: *a, key: key}
	if a.Array != nil {
		rhs := *a
		rhs.Index = nil
		rhs.Append = false
		items, err := arrayAssignment(cfg, &rhs, src)
		if err != nil {
			return declItem{}, err
		}
		e.setArrayValues(items)
	} else {
		if a.Value != nil {
			expanded, err = assignmentLiteral(cfg, a.Value)
			if err != nil {
				return declItem{}, err
			}
		}
		e.setValue(expanded)
	}
	return declItem{name: a.Name.Value, element: e}, nil
}

// These values are already data, whether expanded by a declaration
// or read from a descriptor. Never parse them as shell source.
func quotedValue(value string) *syntax.Word {
	return &syntax.Word{Parts: []syntax.WordPart{&syntax.SglQuoted{Value: value}}}
}

func (e *elementDecl) setValue(value string) {
	e.assign.Naked = false
	e.value = value
	e.assign.Value = quotedValue(value)
}

func (e *elementDecl) setArrayValues(items []string) {
	e.assign.Naked = false
	e.assign.Array = &syntax.ArrayExpr{}
	for _, v := range items {
		e.assign.Array.Elems = append(e.assign.Array.Elems, &syntax.ArrayElem{Value: quotedValue(v)})
	}
}

func (m *machine) declareElement(variant string, opts declOptions, scoped bool, e *elementDecl) error {
	a := &e.assign
	k := a.Name.Value
	_, local := m.frameLocal(k)
	switch {
	case (opts.indexed || opts.associative) && a.Array == nil || opts.integer && a.Array != nil:
		return declarationError{variant, e.key + ": inconsistent type for assignment"}
	case opts.readonly > 0:
		return declarationError{variant, e.key + ": can't create readonly array elements"}
	case scoped && !local:
		return declarationError{variant, e.key + ": can't create local array elements"}
	case opts.integer || opts.floatMode != 0 || opts.associative:
		return declarationError{variant, e.key + ": inconsistent array element or slice assignment"}
	case a.Append:
		return declarationError{"", "not an identifier: " + e.key}
	}
	if err := m.checkWritable(k); err != nil {
		return err
	}
	env, ok := e.cfg.Env.(wordEnv)
	if !ok {
		return errIndex
	}
	env.shell, env.arrays, env.assoc, env.args = m.vars, m.arrays, m.assoc, m.args
	e.cfg.Env = env
	if a.Array == nil && m.numericParameter(k) {
		if err := checkNumericIndex(&e.cfg, a); err != nil {
			return err
		}
		return m.assign(k, e.value, m.types[k])
	}
	if old := env.rawVariable(k); old.Kind == expand.String && old.IsSet() && a.Array == nil {
		v, err := scalarAssignment(&e.cfg, a, old.Str)
		if err != nil {
			return err
		}
		return m.assign(k, v, m.types[k])
	}
	w, err := m.prepareArrayWrite(&e.cfg, a, "")
	if err != nil {
		return err
	}
	return m.commitArray(w)
}

func (m *machine) numericParameter(k string) bool {
	return isIntegerKind(m.types[k]) || isFloatKind(m.types[k])
}

// A numeric slice cannot be appended to, even when it spans all
// digits. The explicit whole-parameter forms [*] and [@] can.
func checkNumericIndex(cfg *expand.Config, a *syntax.Assign) error {
	return numericBounds(cfg, a, true)
}

func numericBounds(cfg *expand.Config, a *syntax.Assign, writing bool) error {
	if wholeArrayIndex(a.Index) {
		return nil
	}
	left, right := a.Index, syntax.ArithmExpr(nil)
	if pair, ok := left.(*syntax.BinaryArithm); ok && pair.Op.String() == "," {
		left, right = pair.X, pair.Y
	}
	lo, err := assignmentBound(cfg, left)
	if err != nil {
		return err
	}
	hi := lo
	if right != nil {
		hi, err = assignmentBound(cfg, right)
		if err != nil {
			return err
		}
	}
	if a.Append {
		return errors.New("attempt to add to slice of a numeric variable")
	}
	if writing && lo == 0 && hi == 0 {
		return invalidScalarIndex(a.Name.Value)
	}
	return nil
}

// Allow only a direct increment or decrement of a named scalar here.
// Never reinterpret stored text as a writable arithmetic expression.
func assignmentBound(cfg *expand.Config, expr syntax.ArithmExpr) (int64, error) {
	u, ok := expr.(*syntax.UnaryArithm)
	if !ok || (u.Op != syntax.Inc && u.Op != syntax.Dec) {
		return writeBound(cfg, expr)
	}
	n, err := updateIndexCounter(cfg, u)
	return int64(n.integer()), err
}

// Zsh evaluates a direct arithmetic index once for lookup and again
// after expanding a selected assignment word. Indirect names remain
// restricted to inert subscripts, including when the target is unset.
type elementWrite struct {
	expr          syntax.ArithmExpr
	target, index string
	kind          expand.ValueKind
	single        bool
}

func (w *elementWrite) assign(cfg *expand.Config, name, value string) error {
	env, ok := cfg.Env.(wordEnv)
	if !ok || env.machine == nil || env.assignDefault == nil {
		return errors.New("read-only environment")
	}
	rest := strings.TrimPrefix(w.target, name)
	if !namePattern.MatchString(name) || w.target != "" && (!strings.HasPrefix(w.target, name+"[") || strings.IndexByte(rest, ']') != len(rest)-1) {
		return declarationError{"", "not an identifier: " + w.target}
	}
	v := env.Get(name)
	if v.Kind != w.kind {
		return invalidScalarIndex(name)
	}
	idx := w.index
	if !v.IsSet() && w.target != "" {
		expr, err := indirectSubscript(rest, false)
		if err != nil {
			return err
		}
		idx, err = arrayIndexText(cfg, expr)
		if err != nil {
			return invalidScalarIndex(name)
		}
	} else if !w.single {
		return invalidScalarIndex(name)
	} else if w.expr != nil {
		var err error
		idx, err = readIndex(cfg, w.expr)
		if err != nil {
			return invalidScalarIndex(name)
		}
	}
	m := env.machine
	if v.Kind == expand.Associative {
		if m.assoc[name] == nil {
			return invalidScalarIndex(name)
		}
		pairs := maps.Clone(v.Map)
		order := m.assocOrders[name]
		if _, found := pairs[idx]; !found {
			if len(pairs) >= maxArraySize {
				return errIndex
			}
			order.Keys = slices.Clone(order.Keys)
			order.insert(idx)
		}
		pairs[idx] = value
		return m.setOrderedAssoc(name, pairs, order)
	}
	left, right, pair := strings.Cut(idx, ",")
	if !pair {
		right = left
	} else if w.expr == nil || w.target != "" {
		return invalidScalarIndex(name)
	}
	a := &syntax.Assign{Name: &syntax.Lit{Value: name}}
	if !v.IsSet() || v.Kind == expand.Indexed {
		items, err := replaceArrayRange(a, slices.Clone(v.List), left, right, []string{value}, false)
		if err != nil {
			return err
		}
		return m.setArray(name, items)
	}
	bound := func(s string) syntax.ArithmExpr {
		return &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{Value: s}}}
	}
	a.Index = bound(left)
	if pair {
		a.Index = &syntax.BinaryArithm{Op: syntax.Comma, X: a.Index, Y: bound(right)}
	}
	a.Value = &syntax.Word{Parts: []syntax.WordPart{&syntax.SglQuoted{Value: value}}}
	next, err := scalarAssignment(cfg, a, v.Str)
	if err != nil {
		return err
	}
	return env.assignDefault(name, next)
}
