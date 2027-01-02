package main

import (
	"bytes"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// Keep the numeric value round-trippable in the variable store. Apply
// precision only to parameter expansion, declarations and the environment.
const floatPrefix = "float:"
const maxFloatDigits = 1024

func isFloatKind(kind string) bool { return strings.HasPrefix(kind, floatPrefix) }
func floatFlag(f string) bool {
	return len(f) > 1 && f[0] == '-' && strings.ContainsAny(f[len(f)-1:], "FE")
}
func (o *declOptions) floatFlags(variant, f string) (string, error) {
	j := strings.IndexAny(f, "FE")
	if j < 1 {
		return f, nil
	}
	if f[0] == '+' {
		o.clearFloat = f[j]
		o.floatMode = 0
	} else {
		o.floatMode = f[j]
		o.integer = false
	}
	end := j + 1
	for end < len(f) && f[end] >= '0' && f[end] <= '9' {
		end++
	}
	if end > j+1 {
		n, err := strconv.Atoi(f[j+1 : end])
		if err != nil || n > maxFloatDigits {
			return "", declarationOptionError{variant, "invalid float precision"}
		}
		if n == 0 {
			n = 10
		}
		o.precision = n
	}
	return f[:j] + f[end:], nil
}
func floatDigits(kind string) int {
	if !isFloatKind(kind) || len(kind) <= len(floatPrefix)+1 {
		return 0
	}
	n, err := strconv.Atoi(kind[len(floatPrefix)+1:])
	if err != nil || n < 1 || n > maxFloatDigits {
		return 0
	}
	return n
}
func floatDisplay(kind, v string) string {
	n := floatDigits(kind)
	if n == 0 {
		return v
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return v
	}
	if math.IsInf(f, 1) {
		return "Inf"
	}
	if kind[len(floatPrefix)] == 'E' {
		return strconv.FormatFloat(f, 'e', n-1, 64)
	}
	return strconv.FormatFloat(f, 'f', n, 64)
}
func rawFloat(f float64) string {
	s := strconv.FormatFloat(f, 'g', -1, 64)
	if !strings.ContainsAny(s, ".eE") && !math.IsNaN(f) && !math.IsInf(f, 0) {
		s += ".0"
	}
	return s
}
func (m *machine) floatValue(s string) (float64, error) {
	if s == "" {
		return 0, nil
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return f, nil
	}
	if n, ok, err := m.readOnlyCall(strings.Trim(s, " \t")); ok {
		return n.number(), err
	}
	return m.formatExpression(s)
}
func (m *machine) declareFloat(k string, it declItem, opts declOptions, fresh bool) error {
	if m.tiedPeer(k) != "" || k == "pipestatus" || k == "PIPESTATUS" {
		return errInteger
	}
	original, exists := m.lookupVar(k)
	n := opts.precision
	if n == 0 && !fresh {
		n = floatDigits(m.types[k])
	}
	if n == 0 {
		n = 10
	}
	if it.naked && !fresh {
		it.value = original
	}
	f, err := m.floatValue(it.value)
	if err != nil {
		return err
	}
	if fresh {
		m.saveLocal(k)
		if err := m.unsetVar(k); err != nil {
			return err
		}
	}
	kind := floatPrefix + string(opts.floatMode) + strconv.Itoa(n)
	pending := opts.export && it.naked && (fresh || !exists)
	if err := m.assignValue(k, rawFloat(f), kind, 0, m.extra.allExport && !pending); err != nil {
		return err
	}
	if pending {
		m.markPending(k)
	} else if opts.export {
		return m.exportVar(k)
	}
	return nil
}

func (m *machine) listFloats(mode byte, namesOnly bool) {
	names := m.declarationNames()
	sort.Strings(names)
	for _, k := range names {
		kind := m.types[k]
		if !isFloatKind(kind) || mode != 0 && !strings.HasPrefix(kind, floatPrefix+string(mode)) {
			continue
		}
		if namesOnly || m.hideValue[k] {
			fmt.Println(k)
			continue
		}
		v, _ := m.lookupVar(k)
		fmt.Printf("%s=%s\n", k, floatDisplay(kind, v))
	}
}

func (n formatValue) arithmeticText() string {
	if !n.real {
		return strconv.Itoa(n.i)
	}
	if math.IsInf(n.f, 1) {
		return "Inf"
	}
	s := strconv.FormatFloat(n.f, 'g', 17, 64)
	if !strings.ContainsAny(s, ".eE") && !math.IsNaN(n.f) && !math.IsInf(n.f, 0) {
		s += "."
	}
	return s
}

// Only explicit arithmetic can write. Expanded data and printf use
// the same numeric operators but never acquire a writable evaluator.
type numericEvaluator struct {
	*machine
	stage    *wordEnv
	writable bool
}

func (e numericEvaluator) lookupVar(name string) (string, bool) {
	if e.stage != nil && e.stage.pendingScalars != nil {
		if item, ok := e.stage.staged[name]; ok && !item.indexed && item.assoc == nil {
			return item.value, true
		}
	}
	return e.machine.lookupVar(name)
}

func (m *machine) floatArithmetic(expr syntax.ArithmExpr, stage *wordEnv) (formatValue, bool, error) {
	e := numericEvaluator{m, stage, true}
	if !e.needed(expr, 0) {
		return formatValue{}, false, nil
	}
	value, err := e.formatNode(expr, 0)
	return value, true, err
}

func (e numericEvaluator) numericWrite(expr syntax.ArithmExpr, depth int) (formatValue, error) {
	var zero formatValue
	var lhs, rhs syntax.ArithmExpr
	var op string
	var post bool
	switch x := expr.(type) {
	case *syntax.UnaryArithm:
		lhs, op, post = x.X, x.Op.String(), x.Post
	case *syntax.BinaryArithm:
		lhs, rhs, op = x.X, x.Y, elementOperator(x)
	}
	if p := arithmeticElement(lhs); p != nil {
		env := e.elementEnv()
		return env.updateElement(p, op, post, func(child syntax.ArithmExpr) (formatValue, error) {
			return e.formatNode(child, depth+1)
		}, rhs)
	}
	w, ok := lhs.(*syntax.Word)
	if !ok || !syntax.ValidName(w.Lit()) {
		return zero, errInteger
	}
	name := w.Lit()
	if st := e.varState(name); st.indexed || st.assoc != nil {
		return zero, errInteger
	}
	var old formatValue
	var err error
	val := formatValue{i: 1}
	if rhs != nil {
		val, err = e.formatNode(rhs, depth+1)
		if err != nil {
			return zero, err
		}
	}
	if op != "=" {
		old, err = e.formatNode(lhs, depth+1)
		if err != nil {
			return zero, err
		}
	}
	if op != "=" {
		if op == "++" {
			op = "+="
		} else if op == "--" {
			op = "-="
		}
		val, err = numericBinary(strings.TrimSuffix(op, "="), old, val)
		if err != nil {
			return zero, err
		}
	}
	return e.storeNumber(name, op, post, old, val)
}

func (e numericEvaluator) storeNumber(name, op string, post bool, old, val formatValue) (formatValue, error) {
	// Compound operators yield the arithmetic result before the
	// destination coerces it. Plain assignment yields the stored value.
	result := val
	kind := e.types[name]
	if _, exists := e.lookupVar(name); !exists && kind == "" {
		kind = arithmeticKind
		if val.real {
			kind = floatPrefix + "F10"
		}
	}
	if isIntegerKind(kind) && val.real {
		val = formatValue{i: int(val.f)}
	} else if isFloatKind(kind) {
		val = formatValue{real: true, f: val.number()}
	}
	text := val.arithmeticText()
	if isFloatKind(kind) {
		text = rawFloat(val.f)
	}
	if e.stage == nil || !e.stage.updatePending(name, text) {
		if e.stage != nil && e.stage.stageWrites != nil {
			e.rememberVariable(e.stage.stageWrites, name)
		}
		if err := e.assign(name, text, kind); err != nil {
			return formatValue{}, err
		}
	}
	if post {
		return old, nil
	}
	if op != "=" {
		return result, nil
	}
	return val, nil
}

// Resolve explicit lengths before arithmetic writes and short-circuiting.
// Leave bare names to the evaluator. Never reparse expanded text.
func arithmeticLength(cfg *expand.Config, w *syntax.Word) (*syntax.Word, error) {
	p, suffix := shortArithmeticLength(w)
	if p != nil {
		p = &syntax.ParamExp{Param: suffix, Length: true}
	} else if len(w.Parts) == 1 {
		p, _ = w.Parts[0].(*syntax.ParamExp)
	}
	if p == nil || p.Exp != nil || p.Slice != nil || p.Repl != nil || p.Excl || p.Width || p.Names != 0 {
		return w, nil
	}
	name := p.Param.Value
	if name == "#" && !p.Length && p.Index == nil {
		return mathLiteral(cfg.Env.Get("#").String()), nil
	}
	if !p.Length {
		return w, nil
	}
	if positionalName(name) && p.Index == nil {
		v := cfg.Env.Get(name)
		if !v.IsSet() && cfg.NoUnset {
			return nil, unsetParameter(name)
		}
		n := len(v.List)
		if v.Kind != expand.Indexed {
			n = padLength(v.Str, byteLocale(cfg.Env))
		}
		return mathLiteral(strconv.Itoa(n)), nil
	}
	if !syntax.ValidName(name) {
		return w, nil
	}
	local := *cfg
	if e, ok := cfg.Env.(arithmeticEnv); ok {
		local.Env = e.wordEnv
	}
	vals, _, _, err := arrayParam(&local, p, nil, false, false, nil)
	if err != nil || len(vals) == 0 {
		return w, err
	}
	n, err := integerNumber(vals[0])
	if err != nil {
		return nil, err
	}
	return mathLiteral(strconv.Itoa(n)), nil
}

// Explicit numeric parameters and nested arithmetic expand left to right
// before evaluating the outer operators. Bare names stay live. Only
// arithmetic parsed from source can run here, never stored shell text.
func (m *machine) prepareArithmetic(cfg *expand.Config, expr syntax.ArithmExpr, right uint) (syntax.ArithmExpr, error) {
	if expr == nil {
		return nil, nil
	}
	var writes, nested, params, incomplete, reorder bool
	syntax.Walk(expr, func(node syntax.Node) bool {
		writes = writes || arithmeticWrite(node)
		if _, ok := node.(*syntax.ArithmExp); ok {
			nested = true
		}
		switch x := node.(type) {
		case *syntax.BinaryArithm:
			reorder = reorder || zshInfixRank(x.Op.String()) >= 6
		case *syntax.Word:
			incomplete = incomplete || missingOperand(x)
		case *syntax.ParamExp, *syntax.CmdSubst:
			params = true
		}
		return !writes || !nested || !params || !incomplete || !reorder
	})
	ordered := func(tree syntax.ArithmExpr, err error) (syntax.ArithmExpr, error) {
		if err != nil || !reorder {
			return tree, err
		}
		return orderArithmetic(tree, -1, nil, m.extra.cPrecedences)
	}
	if !writes && !nested && !params && !incomplete {
		return ordered(expr, nil)
	}
	var excerpts groupExcerpts
	var irregular, display map[*syntax.Word]string
	// Only explicit expansions contribute fields to surrounding math.
	// Keep bare names as reads at evaluation time, including after writes.
	fields := func(w *syntax.Word, value string) *syntax.Word {
		if irregular == nil {
			irregular = make(map[*syntax.Word]string)
		}
		irregular[w] = value
		return w
	}
	var visit func(*syntax.Word) (syntax.ArithmExpr, error)
	visit = func(x *syntax.Word) (syntax.ArithmExpr, error) {
		if missingOperand(x) {
			tail := *x.Parts[0].(*syntax.Lit)
			if strings.Contains(tail.Value, "$") {
				if excerpts.parameters == nil {
					excerpts.parameters = make(map[uint]groupParameter)
				}
				excerpts.tails = append(excerpts.tails, &tail)
				return &syntax.Word{Parts: []syntax.WordPart{&tail}}, nil
			}
			return x, nil
		}
		if result, ok, err := excerpts.parameterGroup(cfg, x); ok {
			return result, err
		}
		if result, ok, err := expandCallArgs(cfg, x); ok {
			return result, err
		}
		// An operator recovered by operatorMasks belongs to the source,
		// never to the expanded value. Expand the parameter just once.
		if mathSuffix(x) != "" {
			param := &syntax.Word{Parts: x.Parts[:1]}
			if name, ok := numericName(param); ok {
				v := cfg.Env.Get(name)
				if !v.IsSet() && cfg.NoUnset {
					return nil, unsetParameter(name)
				}
				return fields(x, v.Str), nil
			}
			v, err := visit(param)
			if err != nil {
				return nil, err
			}
			if value, ok := irregular[param]; ok {
				delete(irregular, param)
				return fields(x, value), nil
			}
			if w, ok := v.(*syntax.Word); ok && w.Lit() != "" {
				return fields(x, w.Lit()), nil
			}
			return nil, errInteger
		}
		if p := arithmeticElement(x); p != nil && p.Short && p.Dollar == p.Param.ValuePos {
			// Bare element reads are deferred, but the explicit expansions
			// inside an indexed subscript still belong to this pass.
			if m.assoc[p.Param.Value] == nil {
				i, err := mapArithmeticWords(p.Index, visit)
				if err != nil {
					return nil, err
				}
				if i != p.Index {
					v := *p
					v.Index = i
					return &syntax.Word{Parts: []syntax.WordPart{&v}}, nil
				}
			}
			return x, nil
		}
		if p := arithmeticElement(x); p != nil && m.assoc[p.Param.Value] == nil && !arithmeticWrite(p.Index) {
			local := *cfg
			if e, ok := cfg.Env.(arithmeticEnv); ok {
				local.Env = e.wordEnv
			}
			vals, _, _, err := arrayParam(&local, p, nil, true, false, nil)
			if err != nil {
				return nil, err
			}
			value := strings.Join(vals, " ")
			value = strings.TrimSpace(value)
			if v := numericLiteral(value); v != nil {
				return v, nil
			}
			if value == "" || strings.ContainsAny(value, " \t\n,+-*/%@") {
				return fields(x, value), nil
			}
		}
		if v, err := arithmeticLength(cfg, x); err != nil || v != x {
			return v, err
		}
		if name, explicit := numericName(x); explicit {
			v := cfg.Env.Get(name)
			if excerpts.parameters != nil {
				excerpts.parameters[x.Pos().Offset()] = groupParameter{x.End().Offset() - x.Pos().Offset(), v.Str}
			}
			if !v.IsSet() {
				if cfg.NoUnset {
					return nil, unsetParameter(name)
				}
				return fields(x, ""), nil
			}
			if v.Kind == expand.String {
				value := v.Str
				// Keep subsequent parameter text for error excerpts. Looking
				// it up again could advance a special parameter twice.
				if irregular != nil {
					if display == nil {
						display = make(map[*syntax.Word]string)
					}
					display[x] = value
				}
				if value == "" || strings.ContainsAny(value, " \t\n,+-*/%@") {
					return fields(x, value), nil
				}
			}
		}
		if writes {
			if v := m.arithmeticParam(x); v != x {
				return v, nil
			}
		}
		return nestedArithmeticWord(cfg, arithmeticText, x)
	}
	prepared, err := mapArithmeticWords(expr, visit)
	excerpts.finish()
	if err != nil || len(irregular) == 0 && !incomplete {
		return ordered(prepared, err)
	}
	return ordered(resolveArithmeticFields(prepared, irregular, nil, display, right))
}

func (m *machine) arithmeticParam(x *syntax.Word) *syntax.Word {
	var value string
	if name, explicit := numericName(x); explicit {
		raw, ok := m.vars[name]
		if !ok {
			return x
		}
		value = m.displayScalar(name, raw)
	} else if p := arithmeticElement(x); p != nil {
		value = m.storedElement(p)
	} else {
		return x
	}
	if v := numericLiteral(value); v != nil {
		return v
	}
	return x
}

func numericLiteral(value string) *syntax.Word {
	if n, err := integerNumber(value); err == nil {
		return mathLiteral(strconv.Itoa(n))
	}
	if strings.ContainsAny(value, ".eE") {
		if _, err := strconv.ParseFloat(value, 64); err == nil {
			return mathLiteral(value)
		}
	}
	return nil
}

func arithmeticText(cfg *expand.Config, expr syntax.ArithmExpr) (string, error) {
	return arithmeticTextAt(cfg, expr, 0)
}

func arithmeticTextAt(cfg *expand.Config, expr syntax.ArithmExpr, right uint) (string, error) {
	if e, ok := cfg.Env.(arithmeticEnv); ok {
		local := *cfg
		local.Env = e.wordEnv
		cfg = &local
	}
	if env, ok := cfg.Env.(wordEnv); ok && env.machine != nil {
		var err error
		expr, err = env.machine.prepareArithmetic(cfg, expr, right)
		if err != nil {
			return "", err
		}
		if n, handled, err := env.machine.floatArithmetic(expr, &env); handled {
			return n.arithmeticText(), err
		}
	}
	n, err := expandArithmetic(cfg, expr)
	return strconv.Itoa(n), err
}

// mvdan splits a signed decimal exponent at its sign.
// Join only contiguous numeric tokens. Preserve the surrounding operator
// order by splicing a copy of the literal into the two adjacent products.
func signedExponent(x *syntax.BinaryArithm) (syntax.ArithmExpr, bool) {
	op := x.Op.String()
	if op != "+" && op != "-" {
		return nil, false
	}
	left, right := x.X, x.Y
	var sum *syntax.BinaryArithm
	if l, ok := left.(*syntax.BinaryArithm); ok && (l.Op.String() == "+" || l.Op.String() == "-") {
		sum = l
		left = l.Y
	}
	var before, after []syntax.ArithmExpr
	for len(before) < 64 {
		switch l := left.(type) {
		case *syntax.BinaryArithm:
			before = append(before, l)
			left = l.Y
		case *syntax.UnaryArithm:
			if l.Post {
				return nil, false
			}
			before = append(before, l)
			left = l.X
		default:
			goto suffix
		}
	}
	return nil, false
suffix:
	a, ok := left.(*syntax.Word)
	if !ok {
		return nil, false
	}
	s := a.Lit()
	if !strings.HasSuffix(s, "e") && !strings.HasSuffix(s, "E") {
		return nil, false
	}
	for len(after) < 64 {
		r, ok := right.(*syntax.BinaryArithm)
		if !ok {
			break
		}
		after = append(after, r)
		right = r.X
	}
	b, ok := right.(*syntax.Word)
	if !ok || a.End().Offset() != x.OpPos.Offset() || x.OpPos.Offset()+1 != b.Pos().Offset() {
		return nil, false
	}
	literal := s + op + b.Lit()
	if _, err := strconv.ParseFloat(literal, 64); err != nil {
		return nil, false
	}
	var result syntax.ArithmExpr = &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{Value: literal}}}
	for i := len(before) - 1; i >= 0; i-- {
		switch n := before[i].(type) {
		case *syntax.BinaryArithm:
			cpy := *n
			cpy.Y = result
			result = &cpy
		case *syntax.UnaryArithm:
			cpy := *n
			cpy.X = result
			result = &cpy
		}
	}
	for i := len(after) - 1; i >= 0; i-- {
		cpy := *after[i].(*syntax.BinaryArithm)
		cpy.X = result
		result = &cpy
	}
	if sum != nil {
		cpy := *sum
		cpy.Y = result
		result = &cpy
	}
	return result, true
}

// A bare name uses the stored value. A simple dollar expansion uses the
// formatted scalar, including the precision specified by typeset -F or -E.
func numericName(w *syntax.Word) (string, bool) {
	if len(w.Parts) == 1 {
		if p, ok := w.Parts[0].(*syntax.ParamExp); ok && p.Param != nil &&
			!p.Excl && !p.Length && !p.Width && p.Index == nil && p.Slice == nil &&
			p.Repl == nil && p.Names == 0 && p.Exp == nil && syntax.ValidName(p.Param.Value) {
			return p.Param.Value, true
		}
	}
	return w.Lit(), false
}

func (e numericEvaluator) elementEnv() arithmeticEnv {
	env := wordEnv{machine: e.machine, shell: e.vars, arrays: e.arrays, assoc: e.assoc, opts: e.options()}
	if e.stage != nil {
		env = *e.stage
	}
	return arithmeticEnv{env, e.machine, nil}
}

// Float dispatch also sees skipped branches. Inspect ordinary stored data
// only, without expanding keys, evaluating shell code or loading parameters.
func (m *machine) storedElement(p *syntax.ParamExp) string {
	name := p.Param.Value
	if pairs := m.assoc[name]; pairs != nil {
		if w, ok := p.Index.(*syntax.Word); ok && w.Lit() != "" {
			return pairs[w.Lit()]
		}
		return ""
	}
	list := m.arrays[name]
	if len(list) == 0 {
		return ""
	}
	n, err := indexNumber(&expand.Config{Env: expand.FuncEnviron(func(name string) string { return m.vars[name] })}, p.Index, 0)
	if err != nil || n == 0 {
		return ""
	}
	if n < 0 {
		n += int64(len(list)) + 1
	}
	if n < 1 || n > int64(len(list)) {
		return ""
	}
	return list[n-1]
}

// Stored numbers can contain arithmetic fields. Leave ordinary signed
// integers on the integer path and do no evaluation during dispatch.
func storedMathFields(s string) bool {
	if s == "" {
		return false
	}
	// Keep names and other nonnumeric data on the original path.
	// In particular, stored "n++" must yield zero without touching n.
	first := strings.TrimLeft(s, " \t\n")
	if first != "" && strings.IndexByte("0123456789.+-(!", first[0]) < 0 {
		return false
	}
	if s[0] == '+' || s[0] == '-' {
		s = s[1:]
	}
	return strings.ContainsAny(s, " \t\n,+-*/%()<>!=")
}

func (m numericEvaluator) needed(expr syntax.ArithmExpr, depth int) bool {
	if depth > 64 {
		return false
	}
	switch x := expr.(type) {
	case *syntax.Word:
		s, _ := numericName(x)
		if p := arithmeticElement(x); p != nil {
			// A changing subscript can select a different value on each
			// read. Use the mixed evaluator without running the update
			// during dispatch, even if the current element is integral.
			if arithmeticWrite(p.Index) && m.assoc[p.Param.Value] == nil {
				return true
			}
			if m.numericSubscript(p) {
				s = p.Param.Value
			} else {
				s = m.storedElement(p)
			}
		}
		if syntax.ValidName(s) {
			if isFloatKind(m.types[s]) {
				return true
			}
			s, _ = m.lookupVar(s)
			if m.writable && x.Lit() != "" && (storedMathFields(s) || mathCallError(s) != nil) {
				return true
			}
		}
		if strings.ContainsAny(s, ".eE") {
			_, err := strconv.ParseFloat(s, 64)
			return err == nil
		}
	case *syntax.UnaryArithm:
		return m.needed(x.X, depth+1)
	case *syntax.BinaryArithm:
		// A negative exponent promotes even two integers to a real.
		// Let the mixed evaluator inspect the value once at runtime.
		if x.Op.String() == "**" {
			return true
		}
		if _, ok := signedExponent(x); ok {
			return true
		}
		return m.needed(x.X, depth+1) || m.needed(x.Y, depth+1)
	case *syntax.ParenArithm:
		return m.needed(x.X, depth+1)
	}
	return false
}

// Arithmetic commands and loop conditions test the full result for zero.
// The integer evaluator retains its own radix and short-circuit handling.
func (m *machine) arithmeticNumber(cfg *expand.Config, expr syntax.ArithmExpr) (formatValue, error) {
	return m.arithmeticNumberAt(cfg, expr, 0)
}

func (m *machine) arithmeticNumberAt(cfg *expand.Config, expr syntax.ArithmExpr, right uint) (formatValue, error) {
	expr, err := m.prepareArithmetic(cfg, expr, right)
	if err != nil {
		return formatValue{}, err
	}
	var stage *wordEnv
	if env, ok := cfg.Env.(arithmeticEnv); ok {
		stage = &env.wordEnv
	}
	if n, handled, err := m.floatArithmetic(expr, stage); handled {
		return n, err
	}
	n, err := arithmetic(cfg, expr)
	return formatValue{i: n}, err
}

// An explicit parameter can supply several operands to the surrounding expression.
// For example, 2 * <12 -3> + 1 means 2*12 - 3 + 1. Recompute precedence
// using only placeholders, source operators and fixed arithmetic tokens.
// Expanded words never become source, identifiers or write operators.
type mathFields struct {
	shape     bytes.Buffer
	words     map[string]*syntax.Word
	need      bool
	then      bool
	err       error
	expected  string
	tail      strings.Builder
	end       uint
	groups    int
	unarySign bool // last expanded sign was in operand position
}

func (f *mathFields) token(s string) {
	if f.shape.Len() > 16384 {
		f.err = errInteger
		return
	}
	f.shape.WriteString(s)
	f.shape.WriteByte(' ')
}

func (f *mathFields) word(w *syntax.Word) {
	name := "v" + strconv.Itoa(len(f.words))
	f.words[name] = w
	f.token(name)
	f.need = false
}

func (f *mathFields) diagnostic(at uint, s string) {
	if f.tail.Len() > 10 {
		return
	}
	if at > f.end {
		f.tail.WriteString(strings.Repeat(" ", int(min(at-f.end, 11))))
	}
	f.tail.WriteString(s[:min(len(s), 14)])
	f.end = at + uint(len(s))
}

func (f *mathFields) operator(at uint, op string, post bool) {
	if f.expected != "" {
		f.diagnostic(at, op)
		return
	}
	prefix := op == "+" || op == "-" || op == "(" || op == "~" || op == "!" || (!post && (op == "++" || op == "--"))
	if f.need && !prefix {
		f.expected = "operand"
		f.end = at
		f.diagnostic(at, op)
		return
	}
	if f.then && op == "," {
		f.err = errConditionalColon
		return
	}
	switch op {
	case "(":
		f.groups++
	case ")":
		f.groups--
	}
	f.token(op)
	f.need = !post && op != ")"
}

// Reduce a bare scalar independently. The parser sees only placeholders
// and fixed operators. No source operands are available as write targets.
func storedNumber(value string, depth int) (formatValue, error) {
	f := mathFields{words: make(map[string]*syntax.Word), need: true}
	f.expand(value, true)
	tree, err := f.tree()
	if err != nil {
		return formatValue{}, err
	}
	return (numericEvaluator{}).formatNode(tree, depth+1)
}

func (f *mathFields) expand(value string, stored bool) {
	f.unarySign = false
	if len(value) > 4096 {
		f.err = errInteger
		return
	}
	operators := "+-*/%,"
	if stored {
		operators += "()<>!="
	}
	delimiters := " \t\n" + operators
	if !stored {
		delimiters += "@"
	}
	for value = strings.TrimLeft(value, " \t\n"); value != "" && f.err == nil; value = strings.TrimLeft(value, " \t\n") {
		if stored {
			if strings.HasPrefix(value, "++") || strings.HasPrefix(value, "--") {
				// Adjacent signs denote a counter, never two unary signs.
				tail := strings.TrimLeft(value[2:], " \t\n")
				if !f.need && tail != "" && !strings.ContainsRune("+-*/%,)<>!=", rune(tail[0])) {
					f.expected = "operator"
					f.diagnostic(0, tail)
				} else if f.need && tail == "" {
					f.err = fmt.Errorf("bad math expression: operand expected at end of string")
				} else {
					f.err = errConditionalTarget
				}
				return
			}
		}
		// In an explicit expansion @ terminates the arithmetic input.
		// A pending operator takes precedence over the invalid byte.
		if !stored && value[0] == '@' {
			switch {
			case f.need && f.shape.Len() > 0 && !bytes.HasSuffix(f.shape.Bytes(), []byte("( ")):
				f.expected = "operand"
				f.diagnostic(0, value)
			case f.then:
				f.err = errConditionalColon
			case f.groups > 0:
				f.err = fmt.Errorf("bad math expression: ')' expected")
			default:
				f.err = fmt.Errorf("bad math expression: illegal character: @")
			}
			return
		}
		if strings.IndexByte(operators, value[0]) >= 0 {
			size := 1
			if strings.HasPrefix(value, "**") || stored && len(value) >= 2 && value[1] == '=' {
				size = 2
			}
			op := value[:size]
			switch op {
			case "+", "-", "*", "/", "%", "**", ",", "(", ")", "<", ">", "!", "<=", ">=", "==", "!=":
				f.unarySign = f.need && (op == "+" || op == "-")
				f.operator(0, op, false)
			default:
				f.err = errInteger
				return
			}
			if f.expected != "" {
				f.diagnostic(uint(size), value[size:])
				return
			}
			value = value[size:]
			continue
		}
		if !f.need {
			f.expected = "operator"
			f.diagnostic(0, value)
			return
		}
		end := 0
		for end < len(value) {
			c := value[end]
			if (c == '+' || c == '-') && end > 0 && (value[end-1] == 'e' || value[end-1] == 'E') {
				end++
				continue
			}
			if strings.IndexByte(delimiters, c) >= 0 {
				break
			}
			end++
		}
		v := numericLiteral(value[:end])
		if v == nil {
			f.err = errInteger
			return
		}
		f.word(v)
		value = value[end:]
	}
}

var suffixOperators = map[string]syntax.BinAritOperator{
	"+": syntax.Add, "-": syntax.Sub, "*": syntax.Mul, "**": syntax.Pow,
	"/": syntax.Quo, "%": syntax.Rem, ",": syntax.Comma,
}

func arithmeticSuffix(op string) bool {
	_, ok := suffixOperators[op]
	return ok
}

// A zero-width literal at a source position marks a missing operand.
// Its optional diagnostic starts at the unmatched closing parenthesis.
func missingOperand(w *syntax.Word) bool {
	if len(w.Parts) != 1 {
		return false
	}
	l, ok := w.Parts[0].(*syntax.Lit)
	return ok && l.ValuePos.IsValid() && l.ValuePos == l.ValueEnd && (l.Value == "" || strings.HasPrefix(l.Value, ")"))
}

func mathSuffix(w *syntax.Word) string {
	if len(w.Parts) == 2 {
		_, param := w.Parts[0].(*syntax.ParamExp)
		op, lit := w.Parts[1].(*syntax.Lit)
		if param && lit && arithmeticSuffix(op.Value) {
			return op.Value
		}
	}
	return ""
}

// Index fields can disappear or complete a literal power operator.
// Other expanded text is used here for diagnostics only.
func resolveArithmeticFields(expr syntax.ArithmExpr, fields, indexText, display map[*syntax.Word]string, right uint) (syntax.ArithmExpr, error) {
	f := mathFields{words: make(map[string]*syntax.Word), need: true}
	// Subscripts restrict which fields can contribute operators.
	starFields := indexText
	if starFields == nil {
		starFields = fields
	}
	var comma, open int
	var pastMissing bool
	var adjacent string
	var after uint
	// Track literal signs across empty operands. A sign from data
	// may cause a diagnostic, but can never supply half a write.
	var literal string
	var next uint
	var prefix, joined, wantName bool
	emit := func(at uint, op string, post bool) {
		if wantName {
			f.err = errConditionalTarget
			return
		}
		// Only a single trailing multiply can join a source star.
		// The shape consists of space-separated fixed tokens.
		if adjacent == "*" && at == after && strings.HasPrefix(op, "*") && f.expected == "" && f.err == nil {
			f.shape.Truncate(f.shape.Len() - 2)
			f.token("**")
			adjacent = ""
			if op == "*" {
				return
			}
			at++
			op = "*"
		}
		if op == "(" && !f.need && f.expected == "" {
			f.expected, f.end = "operator", at
		}
		sign := op == "+" || op == "-"
		if sign && literal == op && next == at && f.expected == "" && f.err == nil {
			f.shape.Truncate(f.shape.Len() - 2)
			f.need = prefix
			f.operator(at-1, op+op, !prefix)
			joined, wantName = true, prefix
			literal = ""
			return
		}
		literal = ""
		if sign {
			literal, next, prefix = op, at+1, f.need
		}
		f.operator(at, op, post)
		if op == "," && f.err == nil && f.expected == "" {
			comma, open = f.shape.Len(), f.groups
		}
	}
	// Finish the field even when a leading star was consumed as part
	// of a power. Diagnostics use source offsets after expansion.
	finish := func(w *syntax.Word, value string, consumed bool) {
		end := w.Parts[0].End().Offset()
		f.end = end
		if value == "" && w.Pos().Offset() == next && !consumed {
			next = end
		} else {
			literal = ""
		}
		if strings.HasSuffix(value, "*") && bytes.HasSuffix(f.shape.Bytes(), []byte(" * ")) {
			adjacent, after = "*", end
		}
		if op := mathSuffix(w); op != "" {
			pos := w.Parts[1].Pos().Offset()
			if consumed {
				pos++
				op = op[1:]
			}
			if op != "" {
				if pos == end && (op == "+" || op == "-") && strings.HasSuffix(value, op) && f.expected == "" {
					// A lone prefix counter still needs an operand. Do not
					// reuse its source sign in a second counter.
					if f.unarySign {
						adjacent, after = op, w.End().Offset()
						f.end = after
						return
					}
					f.err = errConditionalTarget
					return
				}
				emit(pos, op, false)
			}
		} else if strings.HasSuffix(value, "+") || strings.HasSuffix(value, "-") {
			adjacent, after = value[len(value)-1:], end
		}
		f.end = w.End().Offset()
	}
	var walk func(syntax.ArithmExpr)
	walk = func(n syntax.ArithmExpr) {
		if f.err != nil || f.tail.Len() > 10 {
			return
		}
		switch x := n.(type) {
		case *syntax.BinaryArithm:
			// A signed exponent relies on the original token positions.
			// Join it before rebuilding the operator shape loses them.
			if indexText == nil && f.expected == "" {
				if number, ok := signedExponent(x); ok {
					walk(number)
					return
				}
			}
			prev := f.then
			if x.Op.String() == ":" {
				f.then = true
			}
			op, at := x.Op.String(), x.OpPos.Offset()
			left := x.X
			// A single expanded star immediately after a source star
			// completes the power token. Keep the same bounded evaluator,
			// and never parse the expansion as an expression.
			if op == "*" && f.expected == "" {
				// A following power binds more tightly than multiply.
				// When the intervening field disappears or contributes
				// a star, Zsh pairs stars from the left before reporting
				// the leftover operator.
				operand := x.Y
				pow, ok := operand.(*syntax.BinaryArithm)
				if ok && pow.Op.String() == "**" {
					operand = pow.X
				} else {
					pow = nil
				}
				if w, ok := operand.(*syntax.Word); ok && at+1 == w.Pos().Offset() {
					v, expanded := starFields[w]
					emptyPower := expanded && v == "" && pow != nil && w.End().Offset() == pow.OpPos.Offset()
					trailingStar := expanded && v == "" && strings.HasPrefix(mathSuffix(w), "*") && w.Parts[0].End() == w.Parts[1].Pos()
					if emptyPower || trailingStar || v == "*" || indexText == nil && strings.HasPrefix(v, "*") && len(v) <= 4096 {
						walk(left)
						f.then = prev
						emit(at, "**", false)
						adjacent = ""
						// Only the leading star joins the source token.
						// Keep the remainder in the numeric field parser.
						if v != "" {
							f.expand(v[1:], false)
						}
						finish(w, v, trailingStar)
						if pow != nil {
							if emptyPower {
								emit(pow.OpPos.Offset()+1, "*", false)
							} else {
								emit(pow.OpPos.Offset(), "**", false)
							}
							walk(pow.Y)
						}
						return
					}
				}
			}
			// A missing operand between adjacent stars leaves a power.
			if mul, ok := left.(*syntax.BinaryArithm); ok && (op == "*" || op == "**") && mul.Op.String() == "*" {
				if w, ok := mul.Y.(*syntax.Word); ok && mul.OpPos.Offset()+1 == w.Pos().Offset() && w.End().Offset() == at {
					if val, found := fields[w]; found && val == "" {
						if op == "**" {
							// Recovered trailing operators may be left-associated.
							// The first two stars pair and the third is an error.
							walk(mul.X)
							f.then = prev
							emit(mul.OpPos.Offset(), "**", false)
							emit(at+1, "*", false)
							walk(x.Y)
							return
						}
						left, op = mul.X, "**"
					}
				}
			}
			walk(left)
			f.then = prev
			if adjacent != "*" && adjacent == op && at == after && f.expected == "" {
				if f.unarySign {
					// Never let an expanded sign introduce a counter write.
					f.err = errConditionalTarget
					return
				}
				f.expected = "operator"
				f.end = at + 1
			} else {
				emit(at, op, false)
			}
			adjacent = ""
			walk(x.Y)
		case *syntax.UnaryArithm:
			if !x.Post {
				emit(x.OpPos.Offset(), x.Op.String(), false)
			}
			walk(x.X)
			if x.Post {
				emit(x.OpPos.Offset(), x.Op.String(), true)
			}
		case *syntax.ParenArithm:
			prev := f.then
			f.then = false
			emit(x.Lparen.Offset(), "(", false)
			walk(x.X)
			emit(x.Rparen.Offset(), ")", false)
			f.then = prev
		case *syntax.Word:
			// The closing parenthesis will be emitted by the group itself.
			// Its diagnostic marker must not repeat the rest of the input.
			// Source signs joined across an empty field may have
			// completed a postfix counter, leaving no operand gap.
			value, ok := fields[x]
			if missingOperand(x) {
				if f.expected != "" || joined && !f.need {
					return
				}
				// Subscripts represent a trailing operator with an empty
				// field. Leave it empty so the operator still needs a value.
				// Only a real diagnostic makes later fields irrelevant.
				if !ok {
					pastMissing = true
				}
			} else if pastMissing && ok {
				value, ok, x = "", false, mathLiteral("0")
			}
			wantName = false
			at := x.Pos().Offset()
			if f.expected == "" && !f.need && (!ok || value != "") {
				f.expected, f.end = "operator", at
			}
			if text, expanded := indexText[x]; expanded {
				if f.expected != "" {
					f.diagnostic(at, text)
					f.end = x.End().Offset()
					break
				}
				// An @ immediately inside a group closes an empty operand.
				if text == "@" && bytes.HasSuffix(f.shape.Bytes(), []byte("( ")) {
					f.err = fmt.Errorf("bad math expression: ')' expected")
					return
				}
				if text == "*" || text == "@" {
					f.expected = "operand"
				} else if len(text) <= 4096 {
					if m := adjacentIndexOperands.FindStringSubmatch(text); m != nil {
						f.expected = "operator"
						text = m[1]
					}
				}
				if f.expected != "" {
					f.diagnostic(0, text)
					f.end = x.End().Offset()
					break
				}
			}
			if f.expected != "" {
				if !ok {
					value = x.Lit()
					if text, found := display[x]; found {
						value = text
					}
				}
				f.diagnostic(at, value)
				if mathSuffix(x) != "" {
					finish(x, value, false)
				}
			} else if ok {
				if literal != "" && at == next && strings.HasPrefix(value, literal) {
					f.expected = "operator"
					f.diagnostic(0, value[1:])
				} else {
					f.expand(value, false)
				}
				finish(x, value, false)
			} else {
				literal = ""
				f.word(x)
			}
			f.end = x.End().Offset()
		}
	}
	walk(expr)
	// The arithmetic AST omits whitespace before the closing delimiter.
	// Keep that gap in the bounded diagnostic, never in the parser input.
	if f.expected != "" && right > f.end {
		f.diagnostic(right, "")
	}
	tree, err := f.checkedTree(joined, indexText != nil)
	// A source comma completes the preceding operations. Keep the
	// diagnostic on its right so the evaluator performs earlier writes
	// exactly once and an earlier runtime error can still win.
	if err != nil && comma > 0 && open >= 0 && indexText == nil && strings.HasPrefix(err.Error(), "bad math expression: ") {
		f.shape.Truncate(comma)
		f.expected, f.err = "", nil
		f.word(mathLiteral(err.Error()))
		for i := 0; i < open; i++ {
			f.token(")")
		}
		if prefix, parseErr := f.checkedTree(joined, indexText != nil); parseErr == nil {
			tree, err = prefix, nil
		}
	}
	return tree, err
}

func (f *mathFields) checkedTree(joined, index bool) (syntax.ArithmExpr, error) {
	tree, err := f.tree()
	// Joining source signs across an empty field must not create
	// a writable counter in a subscript.
	if joined && index && err == nil {
		return nil, errConditionalTarget
	}
	if joined && err == nil {
		tree = checkJoinedCounters(tree)
	}
	return tree, err
}

// The shape parser sees placeholders, even for numeric literals. Check
// the restored operands and leave an invalid target at its own position
// so earlier writes and failures still happen in order. Only the freshly
// parsed operators are mutable. Source words and subscripts stay intact.
func checkJoinedCounters(expr syntax.ArithmExpr) syntax.ArithmExpr {
	switch x := expr.(type) {
	case *syntax.BinaryArithm:
		x.X = checkJoinedCounters(x.X)
		x.Y = checkJoinedCounters(x.Y)
	case *syntax.ParenArithm:
		x.X = checkJoinedCounters(x.X)
	case *syntax.UnaryArithm:
		if arithmeticWrite(x) {
			w := counterWord(x.X)
			if w == nil {
				return mathLiteral(errConditionalTarget.Error())
			}
			x.X = w
		} else {
			x.X = checkJoinedCounters(x.X)
		}
	}
	return expr
}

func (f *mathFields) tree() (syntax.ArithmExpr, error) {
	if f.err != nil {
		return nil, f.err
	}
	if f.expected != "" {
		return nil, fmt.Errorf("bad math expression: %s expected at %c%s'", f.expected, 96, mathErrorTail(strings.TrimLeft(f.tail.String(), " ")))
	}
	if f.shape.Len() == 0 {
		return mathLiteral("0"), nil
	}
	if f.need {
		return nil, fmt.Errorf("bad math expression: operand expected at end of string")
	}
	tree, err := syntax.NewParser().Arithmetic(strings.NewReader(f.shape.String()))
	if err != nil || tree == nil {
		return nil, errInteger
	}
	return mapArithmeticWords(tree, func(w *syntax.Word) (syntax.ArithmExpr, error) {
		v := f.words[w.Lit()]
		if v == nil {
			return nil, errInteger
		}
		return v, nil
	})
}
