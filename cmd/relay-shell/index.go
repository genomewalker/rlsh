package main

import (
	"errors"
	"math"
	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

var errEmptyIndex = declarationError{"", "bad math expression: empty string"}
var errIndex = errors.New("invalid or oversized array index")

// Restrict every intermediate to signed 32 bits. Products and left shifts
// then fit in int64. Reads never execute code or interpret a variable as an
// expression, and writes still enforce maxArraySize before allocating.
func indexNumber(cfg *expand.Config, expr syntax.ArithmExpr, depth int) (int64, error) {
	value, err := indexValue(cfg, expr, depth)
	return int64(value.integer()), err
}

// Keep mixed arithmetic fractional until the final subscript conversion.
// Bound each node before it becomes an operand, including non-finite results.
func checkedIndex(n formatValue) (formatValue, error) {
	if v := n.number(); v >= -1<<31 && v <= 1<<31-1 {
		return n, nil
	}
	return formatValue{}, errIndex
}

// Update only a named scalar. Keep floating-point counters fractional
// until the entire subscript has been evaluated.
func updateIndexCounter(cfg *expand.Config, u *syntax.UnaryArithm) (formatValue, error) {
	w, ok := u.X.(*syntax.Word)
	env, live := cfg.Env.(wordEnv)
	if !ok || !live || env.machine == nil || !namePattern.MatchString(w.Lit()) {
		return formatValue{}, errIndex
	}
	prev, err := indexValue(cfg, w, 0)
	if err != nil {
		return formatValue{}, err
	}
	delta := 1
	if u.Op == syntax.Dec {
		delta = -1
	}
	next := prev
	if next.real {
		next.f += float64(delta)
	} else {
		next.i += delta
	}
	if _, err = checkedIndex(next); err != nil {
		return formatValue{}, err
	}
	dst := arithmeticEnv{env, env.machine, nil}
	if err = dst.Set(w.Lit(), shellString(next.arithmeticText())); err != nil {
		return formatValue{}, err
	}
	if u.Post {
		return prev, nil
	}
	return next, nil
}

func indexValue(cfg *expand.Config, expr syntax.ArithmExpr, depth int) (formatValue, error) {
	return evalIndex(cfg, expr, depth, false, restrictedIndex)
}

type indexMode uint8

const (
	restrictedIndex indexMode = iota
	elementIndex
	sliceIndex
	sliceArithmetic
	parameterIndex
	assignmentIndex
	quotedAssignmentIndex
)

func (m indexMode) assignment() bool {
	return m == assignmentIndex || m == quotedAssignmentIndex
}

func (m indexMode) restricted() bool {
	return m == restrictedIndex || m == elementIndex || m.slice()
}

func (m indexMode) slice() bool {
	return m == sliceIndex || m == sliceArithmetic
}

// A backslash ends arithmetic in a Zsh assignment bound. A comma still
// separates bounds, even after the backslash. Work from the exact source
// span, never a variable value. Only ordinary numeric writes use this path:
// associative keys retain the complete spelling, including backslashes.
var escapedBoundText = regexp.MustCompile(`^([a-zA-Z0-9_.,+*/%?:!^=~-]|\$[a-zA-Z_][a-zA-Z_0-9]*|\\[a-zA-Z0-9_.,+*/%?:!^=~<>|&);# \\-])+$`)

func escapedWriteIndex(a *syntax.Assign, src string) (syntax.ArithmExpr, error) {
	x := a.Index
	if a.Name == nil || x == nil || !a.Name.Pos().IsValid() {
		return x, nil
	}
	start, end := int(a.Name.End().Offset())+1, int(x.End().Offset())
	if start < 1 || end <= start || end >= len(src) || end-start > 4096 || int(x.Pos().Offset()) != start || src[start-1] != '[' || src[end] != ']' {
		return x, nil
	}
	raw := src[start:end]
	if !strings.Contains(raw, `\`) || !escapedBoundText.MatchString(raw) {
		return x, nil
	}
	left, right, pair := strings.Cut(raw, ",")
	if strings.Contains(right, ",") {
		return nil, errIndex
	}
	bound := func(text string) (syntax.ArithmExpr, error) {
		prefix, _, _ := strings.Cut(text, `\`)
		if prefix == "" {
			if text == "" {
				return nil, errEmptyIndex
			}
			return nil, declarationError{"", "bad math expression: operand expected at " + string(rune(96)) + mathErrorTail(text) + "'"}
		}
		// Keep updates out of the scalar counter path. The ordinary
		// read-only evaluator checks all operands and intermediate sizes.
		if strings.Contains(prefix, "++") || strings.Contains(prefix, "--") {
			return nil, errIndex
		}
		tree, err := parseZshArithmetic(prefix, false)
		if err != nil || tree == nil || int(tree.End().Offset()) != len(prefix) {
			return nil, errIndex
		}
		return tree, nil
	}
	lo, err := bound(left)
	if err != nil || !pair {
		return lo, err
	}
	hi, err := bound(right)
	if err != nil {
		return nil, err
	}
	return &syntax.BinaryArithm{Op: syntax.Comma, X: lo, Y: hi}, nil
}

func writeBound(cfg *expand.Config, expr syntax.ArithmExpr) (int64, error) {
	n, err := evalIndex(cfg, expr, 0, false, assignmentIndex)
	return int64(n.integer()), err
}

// Recognize adjacent operands as a diagnostic only. Never feed an
// array's contents or a stored expression back to the shell parser.
var adjacentIndexOperands = regexp.MustCompile(`^[ \t]*[a-zA-Z_0-9.]+[ \t]+([a-zA-Z_0-9.].*)$`)
var initialIndexName = regexp.MustCompile(`^[ \t]*([a-zA-Z_][a-zA-Z_0-9]*)[ \t]*[-+*/%]`)

func invalidIndexText(cfg *expand.Config, raw string, quoted bool) error {
	if len(raw) > 4096 {
		return errIndex
	}
	if m := adjacentIndexOperands.FindStringSubmatch(raw); m != nil {
		tail := m[1]
		if quoted {
			tail += `"`
		}
		return missingMathOperator(tail)
	}
	// An array in the leading operand is expanded before the outer
	// arithmetic operator. Report malformed operands in that value first.
	if m := initialIndexName.FindStringSubmatch(raw); m != nil {
		if env, ok := cfg.Env.(wordEnv); ok {
			if list, ok := env.arrays[m[1]]; ok {
				return arrayIndexError(list)
			}
		}
	}
	return errIndex
}

func arrayIndexError(list []string) error {
	// A diagnostic requires only the leading operands and a short tail.
	var b strings.Builder
	for i, s := range list {
		if i != 0 {
			b.WriteByte(' ')
		}
		b.WriteString(s[:min(len(s), 4096-b.Len())])
		if b.Len() >= 4096 {
			break
		}
	}
	if m := adjacentIndexOperands.FindStringSubmatch(b.String()); m != nil {
		return missingMathOperator(m[1])
	}
	return errIndex
}

// A missing explicit operand vanishes before arithmetic parsing. A bare
// name still denotes zero. Limit reconstruction to pure arithmetic and
// leave counters, conditionals and special parameters to the evaluator.
func indexFields(cfg *expand.Config, expr syntax.ArithmExpr) (syntax.ArithmExpr, error) {
	var empty, text map[*syntax.Word]string
	needed := false
	budget := 512
	var visit func(syntax.ArithmExpr, int) bool
	visit = func(n syntax.ArithmExpr, depth int) bool {
		budget--
		if depth > 64 || budget < 0 {
			return false
		}
		switch x := n.(type) {
		case *syntax.BinaryArithm:
			switch x.Op.String() {
			case "+", "-", "*", "/", "%", "**", "&", "|", "^", "<<", ">>":
				return visit(x.X, depth+1) && visit(x.Y, depth+1)
			}
		case *syntax.UnaryArithm:
			return !arithmeticWrite(x) && visit(x.X, depth+1)
		case *syntax.ParenArithm:
			return visit(x.X, depth+1)
		case *syntax.Word:
			if x.Lit() != "" {
				return true
			}
			if len(x.Parts) == 1 {
				if lit, ok := x.Parts[0].(*syntax.Lit); ok && lit.Value == "" && lit.Pos() == lit.End() {
					if empty == nil {
						empty = make(map[*syntax.Word]string)
					}
					empty[x] = ""
					needed = true
					return true
				}
			}
			name, explicit := numericName(x)
			if !explicit || name == "RANDOM" || !namePattern.MatchString(name) {
				return false
			}
			v := cfg.Env.Get(name)
			if (!v.IsSet() && cfg.NoUnset) || v.IsSet() && v.Kind != expand.String {
				return false
			}
			if text == nil {
				text = make(map[*syntax.Word]string)
			}
			text[x] = v.Str
			if v.Str == "" {
				if empty == nil {
					empty = make(map[*syntax.Word]string)
				}
				empty[x] = ""
				needed = true
			} else if v.Str == "*" || v.Str == "@" || len(v.Str) <= 4096 && adjacentIndexOperands.MatchString(v.Str) {
				needed = true
			}
			return true
		}
		return false
	}
	if !visit(expr, 0) || !needed {
		return expr, nil
	}
	tree, err := resolveArithmeticFields(expr, empty, text, nil, 0)
	if err != nil && strings.HasPrefix(err.Error(), "bad math expression: ") {
		return nil, declarationError{"", err.Error()}
	}
	return tree, err
}

// Arithmetic expansions run before the surrounding bound, including
// expansions inside unselected branches. Substitute only checked numbers
// and copy the path to each replacement so function bodies stay reusable.
type boundExpansion struct {
	cfg  *expand.Config
	mode indexMode
}

func (e *boundExpansion) number(p *syntax.ArithmExp, depth int) (string, error) {
	inner, err := orderArithmetic(p.X, depth+1, e, useCPrecedences(e.cfg))
	if err != nil {
		return "", err
	}
	v, err := evalIndex(e.cfg, inner, depth+1, false, e.mode)
	if err != nil {
		if errors.Is(err, errDivisionByZero) {
			return "", errExpansionDivision
		}
		return "", err
	}
	if v.real {
		// Keep integral-valued floats real for subsequent division.
		return strconv.FormatFloat(v.f, 'e', -1, 64), nil
	}
	return strconv.Itoa(v.i), nil
}

func (e *boundExpansion) operand(x *syntax.Word, depth int) (syntax.ArithmExpr, error) {
	if len(x.Parts) != 1 {
		return nil, errIndex
	}
	switch p := x.Parts[0].(type) {
	case *syntax.Lit, *syntax.ParamExp:
		return x, nil
	case *syntax.ArithmExp:
		n, err := e.number(p, depth)
		if err != nil {
			return nil, err
		}
		return mathLiteral(n), nil
	}
	if e.mode == sliceArithmetic {
		return nil, errIndex
	}
	// Preserve the outer quotes and validate the resulting literal with
	// the same grammar as a plain quoted assignment subscript.
	q, ok := x.Parts[0].(*syntax.DblQuoted)
	if !ok || q.Dollar {
		return x, nil
	}
	if len(q.Parts) == 1 {
		if _, literal := q.Parts[0].(*syntax.Lit); literal {
			return x, nil
		}
	}
	var text strings.Builder
	for _, part := range q.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			if len(p.Value) > 4096-text.Len() {
				return nil, errIndex
			}
			text.WriteString(p.Value)
		case *syntax.ArithmExp:
			n, err := e.number(p, depth)
			if err != nil {
				return nil, err
			}
			text.WriteString(n)
		default:
			return nil, errIndex
		}
		if text.Len() > 4096 {
			return nil, errIndex
		}
	}
	quoted := *q
	quoted.Parts = mathLiteral(text.String()).Parts
	return &syntax.Word{Parts: []syntax.WordPart{&quoted}}, nil
}

// Floating division and remainder by zero can produce infinities
// and NaN in a read-only slice. Preserve them through comparisons.
// Never allow them in array subscripts, writes or stored index text.
func nonfiniteSlice(n formatValue) bool {
	return n.real && (math.IsInf(n.f, 0) || math.IsNaN(n.f))
}

// Zsh on arm64 saturates at integer conversion. Make the conversion
// explicit so NaN and infinity are independent of the Go target.
func sliceInteger(n formatValue) int {
	if n.real {
		switch {
		case math.IsNaN(n.f):
			return 0
		case math.IsInf(n.f, 1):
			return math.MaxInt
		case math.IsInf(n.f, -1):
			return math.MinInt
		}
	}
	return n.integer()
}

// Only direct parameter expansions opt into counter updates. Assignment
// bounds, indirect names and arithmetic from stored text stay restricted.
func evalIndex(cfg *expand.Config, expr syntax.ArithmExpr, depth int, direct bool, mode indexMode) (formatValue, error) {
	var zero formatValue
	if depth > 64 {
		return zero, errIndex
	}
	if depth == 0 && !mode.restricted() {
		if _, word := expr.(*syntax.Word); !word {
			var err error
			expr, err = indexFields(cfg, expr)
			if err != nil {
				return zero, err
			}
		}
	}
	if depth == 0 && !mode.slice() {
		var err error
		var bounds *boundExpansion
		if mode == assignmentIndex {
			// Nested arithmetic is read-only, even for an assignment.
			bounds = &boundExpansion{cfg, elementIndex}
		}
		expr, err = orderArithmetic(expr, 0, bounds, useCPrecedences(cfg))
		if err != nil {
			return zero, err
		}
	}
	eval := func(child syntax.ArithmExpr) (formatValue, error) {
		return evalIndex(cfg, child, depth+1, direct, mode)
	}
	switch x := expr.(type) {
	case *syntax.Word:
		if len(x.Parts) != 1 {
			return zero, errIndex
		}
		var raw string
		var length, positional bool
		switch p := x.Parts[0].(type) {
		case *syntax.Lit:
			raw = p.Value
			// Only bound expansion emits positionless numeric tokens.
			if mode.slice() && !p.Pos().IsValid() && (raw == "+Inf" || raw == "-Inf" || raw == "NaN") {
				f, _ := strconv.ParseFloat(raw, 64)
				return formatValue{f: f, real: true}, nil
			}
			if mode.assignment() {
				if head, tail, ok := strings.Cut(raw, `\ `); ok && head != "" && strings.Trim(tail, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_") == "" {
					raw = head
				}
			}
		case *syntax.SglQuoted:
			if !mode.assignment() || p.Dollar {
				return zero, errIndex
			}
			return zero, declarationError{"", "bad math expression: operand expected at " + string(rune(96)) + mathErrorTail("'"+p.Value+"'") + "'"}
		case *syntax.DblQuoted:
			if !mode.assignment() || p.Dollar || len(p.Parts) != 1 {
				return zero, errIndex
			}
			lit, ok := p.Parts[0].(*syntax.Lit)
			if !ok || len(lit.Value) > 4096 || strings.Trim(lit.Value, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ_0123456789. +-*/%\t!=?:()<>&|^~") != "" {
				return zero, errIndex
			}
			sub, err := parseZshArithmetic(lit.Value, false)
			if err != nil || sub == nil || int(sub.End().Offset()) != len(strings.TrimRight(lit.Value, " \t")) {
				return zero, invalidIndexText(cfg, lit.Value, true)
			}
			sub, err = orderArithmetic(sub, depth+1, nil, useCPrecedences(cfg))
			if err != nil {
				return zero, err
			}
			return evalIndex(cfg, sub, depth+1, false, quotedAssignmentIndex)
		case *syntax.ParamExp:
			positional = p.Param.Value != "" && strings.Trim(p.Param.Value, "0123456789") == ""
			if p.Index != nil || p.Exp != nil || p.Repl != nil || p.Slice != nil || p.Excl || !positional && !namePattern.MatchString(p.Param.Value) {
				return zero, errIndex
			}
			raw, length = p.Param.Value, p.Length
		default:
			return zero, errIndex
		}
		if positional || namePattern.MatchString(raw) {
			// A bare name uses the stored number. An explicit $name
			// undergoes parameter expansion, including display precision.
			var v expand.Variable
			_, bare := x.Parts[0].(*syntax.Lit)
			if env, ok := cfg.Env.(interface{ rawVariable(string) expand.Variable }); bare && ok {
				v = env.rawVariable(raw)
			} else {
				v = cfg.Env.Get(raw)
			}
			if !v.IsSet() && cfg.NoUnset {
				if !mode.restricted() {
					return zero, unsetParameter(raw)
				}
				return zero, errors.New("unset array index variable")
			}
			if length {
				switch v.Kind {
				case expand.Indexed:
					return checkedIndex(formatValue{i: len(v.List)})
				case expand.Associative:
					return checkedIndex(formatValue{i: len(v.Map)})
				default:
					return checkedIndex(formatValue{i: utf8.RuneCountInString(v.Str)})
				}
			}
			if mode.assignment() && v.Kind == expand.Indexed {
				return zero, arrayIndexError(v.List)
			}
			if v.Kind == expand.Indexed || v.Kind == expand.Associative {
				return zero, errIndex
			}
			raw = v.Str
			if !mode.restricted() {
				if !bare && depth == 0 && raw == "" {
					return zero, errEmptyIndex
				}
				// Follow only plain scalar names. Stored operators and
				// substitutions never enter the shell or arithmetic parser.
				for hops := 0; len(raw) <= 4096 && namePattern.MatchString(raw); hops++ {
					if hops >= 64 {
						return zero, declarationError{"", "math recursion limit exceeded: " + v.Str}
					}
					next := cfg.Env.Get(raw)
					if !next.IsSet() && cfg.NoUnset {
						return zero, unsetParameter(raw)
					}
					if mode.assignment() && next.Kind == expand.Indexed {
						return zero, arrayIndexError(next.List)
					}
					if next.Kind == expand.Indexed || next.Kind == expand.Associative {
						return zero, errIndex
					}
					raw = next.Str
					bare = true
				}
				if len(raw) <= 4096 {
					if m := adjacentIndexOperands.FindStringSubmatch(raw); m != nil {
						return zero, missingMathOperator(m[1])
					}
				}
				if bare && raw == "@" {
					return zero, declarationError{"", "bad math expression: illegal character: @"}
				}
				if raw == "*" || raw == "@" {
					return zero, declarationError{"", "bad math expression: operand expected at `" + raw + "'"}
				}
			}
			if raw == "" {
				return zero, nil
			}
		}
		if n, err := integerNumber(raw); err == nil {
			return checkedIndex(formatValue{i: n})
		}
		if strings.ContainsAny(raw, ".eE") {
			if f, err := strconv.ParseFloat(raw, 64); err == nil {
				return checkedIndex(formatValue{f: f, real: true})
			}
		}
		if mode.assignment() {
			return zero, invalidIndexText(cfg, raw, false)
		}
		return zero, errIndex
	case *syntax.ParenArithm:
		return eval(x.X)
	case *syntax.UnaryArithm:
		if direct && arithmeticWrite(x) {
			return updateIndexCounter(cfg, x)
		}
		a, err := eval(x.X)
		if err != nil {
			return zero, err
		}
		switch x.Op.String() {
		case "+":
			return a, nil
		case "-":
			a.i, a.f = -a.i, -a.f
			if mode.slice() && nonfiniteSlice(a) {
				return a, nil
			}
			return checkedIndex(a)
		case "~":
			return checkedIndex(formatValue{i: ^sliceInteger(a)})
		case "!":
			return numericTruth(a.number() == 0), nil
		}
	case *syntax.BinaryArithm:
		// Assignment subscripts can contain equality and conditional
		// expressions without granting write access to their operands.
		op := x.Op.String()
		switch op {
		case "&&", "||", "?", "<", "<=", ">", ">=", "==", "!=":
			plain := mode == assignmentIndex && (op == "==" || op == "!=" || op == "?")
			if !direct && !mode.slice() && mode != elementIndex && mode != quotedAssignmentIndex && !plain {
				return zero, errIndex
			}
		case "+", "-", "*", "/", "%", "&", "|", "^", "<<", ">>", "**":
		default:
			return zero, errIndex
		}
		if f, ok := signedExponent(x); ok {
			return eval(f)
		}
		a, err := eval(x.X)
		if err != nil {
			return zero, err
		}
		switch op {
		case "&&":
			if sliceInteger(a) == 0 {
				return zero, skippedConditional(x.Y)
			}
		case "||":
			if sliceInteger(a) != 0 {
				return formatValue{i: 1}, skippedConditional(x.Y)
			}
		case "?":
			arms, ok := x.Y.(*syntax.BinaryArithm)
			if !ok || arms.Op != syntax.TernColon {
				return zero, errIndex
			}
			// A literal colon separates slice fields. Only inside a
			// nested arithmetic expansion can it complete the ternary.
			if mode == sliceIndex {
				if a.number() != 0 {
					if _, err := eval(arms.X); err != nil {
						return zero, err
					}
				}
				return zero, errConditionalColon
			}
			return conditionalValue(a.number() != 0, arms, eval, skippedConditional)
		}
		b, err := eval(x.Y)
		if err != nil {
			return zero, err
		}
		if (op == "<<" || op == ">>") && (b.number() < 0 || b.number() > 31) {
			return zero, errIndex
		}
		if op == "**" && b.number() >= 0 {
			if !a.real && !b.real {
				return indexPower(a.i, b.i, depth == 0 && !mode.restricted())
			}
			if b.number() > 31 {
				return zero, errIndex
			}
		}
		special := mode.slice() && (nonfiniteSlice(a) || nonfiniteSlice(b))
		if special {
			switch op {
			case "&&", "||":
				return numericTruth(sliceInteger(b) != 0), nil
			case "&", "|", "^":
				a, b = formatValue{i: sliceInteger(a)}, formatValue{i: sliceInteger(b)}
			case "<<", ">>", "**":
				return zero, errIndex
			}
		}
		n, err := numericBinary(op, a, b)
		if err != nil {
			if (op == "/" || op == "%") && !a.real && !b.real && b.i == 0 {
				if mode.assignment() || mode.slice() {
					return zero, errExpansionDivision
				}
				return zero, err
			}
			return zero, errIndex
		}
		if mode.slice() && nonfiniteSlice(n) && (special || (op == "/" || op == "%") && b.number() == 0) {
			return n, nil
		}
		return checkedIndex(n)
	}
	return zero, errIndex
}

// A standalone power can narrow to zero in Zsh's 32-bit subscript.
// Signal that separately so a range endpoint or an intermediate can
// never wrap into a valid selection. Keep the full power within int64.
var errZeroPowerIndex = errors.New("invalid or oversized array index")

func indexPower(base, exponent int, final bool) (formatValue, error) {
	if exponent > 63 {
		return formatValue{}, errIndex
	}
	n, factor := int64(1), int64(base)
	// The base has already passed checkedIndex, so its magnitude fits.
	if factor < 0 {
		factor = -factor
	}
	for i := 0; i < exponent; i++ {
		if factor != 0 && n > math.MaxInt64/factor {
			return formatValue{}, errIndex
		}
		n *= factor
	}
	if base < 0 && exponent%2 != 0 {
		n = -n
	}
	if final && n != 0 && int32(n) == 0 {
		return formatValue{}, errZeroPowerIndex
	}
	if n < -1<<31 || n >= 1<<31 {
		return formatValue{}, errIndex
	}
	return formatValue{i: int(n)}, nil
}

func arrayIndexText(cfg *expand.Config, expr syntax.ArithmExpr) (string, error) {
	n, err := indexNumber(cfg, expr, 0)
	return strconv.FormatInt(n, 10), err
}

// Locate a literal closing bracket before permitting arithmetic side
// effects. Only decimal results and variable names enter the index parser.
func shortIndex(cfg *expand.Config, parts []syntax.WordPart) (*syntax.Lit, int, error) {
	end := -1
	for i, part := range parts {
		if i > 128 {
			break
		}
		switch x := part.(type) {
		case *syntax.Lit:
			if strings.Contains(x.Value, "]") {
				end = i
			}
		case *syntax.ParamExp:
			if !namePattern.MatchString(x.Param.Value) || x.Length || x.Width || x.Excl || x.Names != 0 || x.Index != nil || x.Exp != nil || x.Repl != nil || x.Slice != nil {
				return nil, 0, errIndex
			}
		case *syntax.ArithmExp:
		default:
			return nil, 0, errIndex
		}
		if end >= 0 {
			break
		}
	}
	if end < 0 {
		return nil, 0, errIndex
	}
	var s strings.Builder
	for _, part := range parts[:end+1] {
		if s.Len() > 4096 {
			return nil, 0, errIndex
		}
		switch x := part.(type) {
		case *syntax.Lit:
			s.WriteString(x.Value)
		case *syntax.ArithmExp:
			n, err := indexExpansion(cfg, x.X)
			if err != nil {
				return nil, 0, err
			}
			s.WriteString(n)
		case *syntax.ParamExp:
			s.WriteByte('$')
			s.WriteString(x.Param.Value)
		}
	}
	return &syntax.Lit{Value: s.String()}, end, nil
}

// Only reinsert finite decimal text into a short subscript. Inf and NaN
// would otherwise be interpreted as variable names.
func indexExpansion(cfg *expand.Config, expr syntax.ArithmExpr) (string, error) {
	s, err := arithmeticText(cfg, expr)
	if err != nil {
		return "", err
	}
	if strings.Trim(s, "0123456789+-.eE") != "" {
		return "", errIndex
	}
	return s, nil
}

func shortIndexText(cfg *expand.Config, s string) (string, error) {
	return parseShortIndex(cfg, s, false)
}

func parseShortIndex(cfg *expand.Config, s string, direct bool) (string, error) {
	allowed := "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ_$.+-*/%&|^~<>,() \t"
	if direct {
		allowed += "!=?:"
	}
	if len(s) > 4096 || strings.Trim(s, allowed) != "" {
		return "", errIndex
	}
	expr, err := parseZshArithmetic(s, false)
	if err != nil || expr == nil || int(expr.End().Offset()) != len(strings.TrimRight(s, " \t")) {
		return "", errIndex
	}
	return indexText(cfg, expr, direct)
}

// Bash rejects the inner bracket of table[$keys[1]]. Mask only a
// signed decimal subscript that ends the outer key.
func nestedKeyIndex(src string, at int) string {
	if at < 3 || at >= len(src) || src[at] != '[' {
		return ""
	}
	prefix := src[max(0, at-4096):at]
	start := strings.LastIndex(prefix, "[$")
	if start < 0 || !namePattern.MatchString(prefix[start+2:]) {
		return ""
	}
	end := strings.Index(src[at:min(len(src), at+4096)], "]]")
	if end < 2 {
		return ""
	}
	digits := strings.TrimPrefix(src[at+1:at+end], "-")
	if digits == "" || strings.Trim(digits, "0123456789") != "" {
		return ""
	}
	return src[at : at+end+1]
}

var jobSelectorKey = regexp.MustCompile(`^(%[?%+a-zA-Z0-9_./-]*|[?][a-zA-Z0-9_./-]*|[+-])$`)

// The Bash arithmetic parser rejects literal job selectors. Only
// mask unexpanded keys. restoreKeyIndex confirms the complete index.
func literalJobSelector(src string, at int) string {
	if at < 1 || at >= len(src) || src[at-1] != '[' || !strings.ContainsRune("%+-?", rune(src[at])) {
		return ""
	}
	end := strings.IndexByte(src[at:min(len(src), at+4097)], ']')
	if end < 1 || !jobSelectorKey.MatchString(src[at:at+end]) {
		return ""
	}
	return src[at : at+end]
}

// A second bracket pair or trailing identifier can make a text key
// invalid as arithmetic. Only mask complete, literal source spans, with
// no expansion, quoting, command separator or unbalanced bracket.
var bracketKey = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*(\[[a-zA-Z0-9_ \t]+\])+[a-zA-Z0-9_]*$`)

// A braced associative read can also contain several plain words.
// Keep assignment splitting and other shell syntax outside this mask.
var spacedKey = regexp.MustCompile(`^[ \t]*[a-zA-Z0-9_]+([ \t]+[a-zA-Z0-9_]+)+[ \t]*$`)

func literalBracketKey(src string, at int) (int, string) {
	start := max(0, at-4096)
	end := min(len(src), at+4096)
	for i, count := at, 0; i >= start && count < 4; i-- {
		if i >= len(src) || src[i] != '[' {
			continue
		}
		count++
		if n := assocBracketEnd(src[i:end]); n > 1 && i+n >= at {
			key := src[i+1 : i+n]
			if !bracketKey.MatchString(key) && !spacedKey.MatchString(key) {
				continue
			}
			if strings.ContainsAny(key, " \t") && (i+n+1 >= len(src) || src[i+n+1] != '}') {
				continue
			}
			return i + 1, key
		}
	}
	return 0, ""
}

// Only recover an entire plain key after an arithmetic parse failure.
// Leave valid ternaries, quoted text and substitutions to the parser.
var punctuatedKey = regexp.MustCompile(`^[a-zA-Z0-9_./-]+[:!?~][a-zA-Z0-9_./:!?~-]+$`)

// Recover only literal assignment keys when the arithmetic parser
// rejects punctuation after an escape. Exclude shell expansions.
func escapedWriteKey(key string) bool {
	return strings.Contains(key, `\`) && !strings.Contains(key, "$") && escapedBoundText.MatchString(key)
}

func literalPunctuatedKey(src string, at int) (int, string) {
	if at < len(src) && src[at] == '[' {
		at++
	}
	start := max(0, at-4096)
	open := strings.LastIndexByte(src[start:at], '[')
	if open < 0 {
		return 0, ""
	}
	start += open + 1
	n := strings.IndexByte(src[start:min(len(src), start+4097)], ']')
	if n < 1 || at > start+n {
		return 0, ""
	}
	key := src[start : start+n]
	if !punctuatedKey.MatchString(key) && !(escapedWriteKey(key) && (strings.HasPrefix(src[start+n:], "]=") || strings.HasPrefix(src[start+n:], "]+="))) {
		return 0, ""
	}
	return start, src[start : start+n]
}

var dashedKey = regexp.MustCompile(`^-?[a-zA-Z_][a-zA-Z0-9_-]*-$`)

// A trailing operator is legal key text for a map. Delay an incomplete
// arithmetic diagnostic until expansion, when the array type is known.
// Only single-line names, decimal digits and simple parameters qualify.
var trailingIndexPattern = regexp.MustCompile(`^(([0-9]+|\$?[a-zA-Z_][a-zA-Z_0-9]*|\$\{[a-zA-Z_][a-zA-Z_0-9]*\})([-+*/%]|\*\*))+$`)

func trailingIndex(src string, e syntax.ParseError) (int, string) {
	op, ok := strings.CutSuffix(e.Text, " must be followed by an expression")
	at := int(e.Pos.Offset())
	if !ok || (op != "**" && (len(op) != 1 || !strings.Contains("-+*/%", op))) || at >= len(src) || !strings.HasPrefix(src[at:], op+"]") {
		return 0, ""
	}
	end := at + len(op)
	start := max(0, end-4097)
	open := strings.LastIndexByte(src[start:at], '[')
	if open < 0 {
		return 0, ""
	}
	start += open + 1
	key := src[start:end]
	if !trailingIndexPattern.MatchString(key) || len(key) > 4096 || strings.Count(key, "$") > 64 {
		return 0, ""
	}
	return start, key
}

// Parse only the original source with a temporary final operand. Give
// that operand zero width so the map key retains its exact spelling and
// indexFields sees a missing field. Keep positions in the outer command.
func incompleteIndex(key string, start syntax.Pos) syntax.ArithmExpr {
	expr, err := syntax.NewParser().Arithmetic(strings.NewReader(key + "0"))
	if err != nil || expr == nil || int(expr.End().Offset()) != len(key)+1 {
		return nil
	}
	pos := func(p syntax.Pos) syntax.Pos {
		return syntax.NewPos(start.Offset()+p.Offset(), start.Line(), start.Col()+p.Offset())
	}
	found := false
	syntax.Walk(expr, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.BinaryArithm:
			x.OpPos = pos(x.OpPos)
		case *syntax.ParamExp:
			x.Dollar = pos(x.Dollar)
			if !x.Short {
				x.Rbrace = pos(x.Rbrace)
			}
		case *syntax.Lit:
			if int(x.ValuePos.Offset()) == len(key) && x.Value == "0" {
				x.Value, x.ValueEnd = "", x.ValuePos
				found = true
			}
			x.ValuePos, x.ValueEnd = pos(x.ValuePos), pos(x.ValueEnd)
		}
		return true
	})
	if !found {
		return nil
	}
	return expr
}

// Restore a complete literal key or the suffix of a single short
// expansion. Normal array expansion supplies the text key.
func restoreKeyIndex(expr *syntax.ArithmExpr, indexes map[int]string) {
	if len(indexes) == 0 {
		return
	}
	w, ok := (*expr).(*syntax.Word)
	if !ok || len(w.Parts) != 1 {
		return
	}
	if lit, ok := w.Parts[0].(*syntax.Lit); ok {
		at := int(lit.Pos().Offset())
		key := indexes[at]
		if key == "" || lit.Value != strings.Repeat("_", len(key)) {
			return
		}
		if len(key) <= 4096 && trailingIndexPattern.MatchString(key) {
			tree := incompleteIndex(key, lit.Pos())
			if tree == nil {
				return
			}
			*expr = tree
		} else if dashedKey.MatchString(key) || jobSelectorKey.MatchString(key) || punctuatedKey.MatchString(key) || escapedWriteKey(key) || bracketKey.MatchString(key) || spacedKey.MatchString(key) {
			lit.Value = key
		} else {
			return
		}
		delete(indexes, at)
		return
	}
	p, ok := w.Parts[0].(*syntax.ParamExp)
	if !ok || !p.Short || p.Index != nil {
		return
	}
	end := p.Param.End()
	for at, s := range indexes {
		n := at - int(p.Param.Pos().Offset())
		if n > 0 && at+len(s) == int(end.Offset()) && n+len(s) == len(p.Param.Value) && p.Param.Value[n:] == strings.Repeat("_", len(s)) {
			pos := syntax.NewPos(uint(at), end.Line(), end.Col()-uint(len(s)))
			p.Param.Value, p.Param.ValueEnd = p.Param.Value[:n], pos
			w.Parts = append(w.Parts, &syntax.Lit{ValuePos: pos, ValueEnd: end, Value: s})
			delete(indexes, at)
			return
		}
	}
}

// Only allow simple literal, positional and variable reads with an
// optional constant offset. The parser still builds the real index AST.
const simpleIndexPattern = `(-?[0-9]+|[@*]|(\$[0-9]+|\$?[a-zA-Z_][a-zA-Z_0-9]*)([-+][0-9]+)?)`

const indexDecimal = `([0-9]+(\.[0-9]*)?|\.[0-9]+)([eE][-+]?[0-9]+)?`

// Match only arithmetic operands from source. In particular, keep
// assignments, updates and command substitutions out of the replay.
const mathIndexOperand = `(` + indexDecimal + `|\$[0-9]+|\$?[a-zA-Z_][a-zA-Z_0-9]*)`

var mathIndex = regexp.MustCompile(`^([@*]|[-+]?` + mathIndexOperand + `([ \t]*[-+*/%][ \t]*` + mathIndexOperand + `)*)$`)

// Inside a group or the true arm of ?: the parser reports the opening
// delimiter instead of the unexpected '['. Parse just the operand up to
// the first unconsumed token, using any masks from previous passes.
func mathSubscriptOffset(src, replayed string, e syntax.ParseError) int {
	at := int(e.Pos.Offset())
	switch e.Text {
	case "[ must follow a name":
		return at
	case "reached [ without matching ( with )", "ternary operator missing : after ?":
		if at >= len(src) || src[at] != '(' && src[at] != '?' {
			return -1
		}
		if len(replayed) <= len(src) {
			src = replayed + src[len(replayed):]
		}
		tail := src[at+1:]
		expr, err := syntax.NewParser().Arithmetic(strings.NewReader(tail))
		if err == nil && expr != nil {
			end := int(expr.End().Offset())
			if end < len(tail) && tail[end] == '[' {
				return at + 1 + end
			}
		}
	}
	return -1
}

// The arithmetic parser accepts a[i] but rejects $a[i]. Give it a name
// with the same byte length and require the complete indexed parameter
// on the final parse. Keep ordinary index expressions in the parser.
func maskMathName(src string, at int, names, masks map[int]string, searches map[int]bool) bool {
	if at < 2 || at >= len(src) || src[at] != '[' {
		return false
	}
	pos := strings.LastIndexByte(src[max(0, at-4096):at], '$')
	if pos < 0 {
		return false
	}
	pos += max(0, at-4096)
	name := src[pos+1 : at]
	base := strings.TrimPrefix(name, "#")
	if !namePattern.MatchString(base) || names[pos] != "" || masks[pos] != "" {
		return false
	}
	if sub := searchSubscript(src[at:]); sub != "" {
		if masks[at+1] != "" {
			return false
		}
		masks[at+1] = sub
		searches[at+1] = true
	} else {
		raw, _, ok := strings.Cut(src[at+1:min(len(src), at+4097)], "]")
		if !ok {
			return false
		}
		lo, hi, span := strings.Cut(raw, ",")
		if !mathIndex.MatchString(lo) || span && !mathIndex.MatchString(hi) {
			return false
		}
	}
	names[pos] = name
	return true
}

func restoreMathName(p *syntax.ParamExp, names map[int]string) {
	start := p.Param.Pos()
	at := int(start.Offset())
	name := names[at]
	base := strings.TrimPrefix(name, "#")
	width := 1 + len(name) - len(base)
	if name != "" && p.Short && p.Index != nil && p.Param.Value == strings.Repeat("_", width)+base {
		p.Param.Value = base
		p.Param.ValuePos = syntax.NewPos(start.Offset()+uint(width), start.Line(), start.Col()+uint(width))
		// The printer treats a short indexed expression as a bare
		// a[i]. Keep the explicit expansion in child commands.
		p.Length, p.Short, p.Rbrace = base != name, false, p.Index.End()
		delete(names, at)
	}
}

// Accept only a complete, bounded source expression in ${a[i]::=word}.
// Expanded values never pass through the parser.
func forcedIndex(raw string) syntax.ArithmExpr {
	if len(raw) < 3 || len(raw) > 4098 || raw[0] != '[' || raw[len(raw)-1] != ']' {
		return nil
	}
	sub := raw[1 : len(raw)-1]
	if strings.Trim(sub, "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ_$.,!?:=+-*/%&|^~<>() \t") != "" || strings.Contains(sub, "$(") {
		return nil
	}
	expr, err := parseZshArithmetic(sub, false)
	if err != nil || expr == nil || int(expr.End().Offset()) != len(strings.TrimRight(sub, " \t")) {
		return nil
	}
	// Permit comparison operators without accepting assignment syntax.
	if strings.Contains(sub, "=") {
		write := false
		syntax.Walk(expr, func(n syntax.Node) bool {
			if b, ok := n.(*syntax.BinaryArithm); ok && arithmeticWrite(b) {
				write = true
			}
			return !write
		})
		if write {
			return nil
		}
	}
	return expr
}

// The Bash parser treats unquoted blanks and shell operators inside
// assignment subscripts as arithmetic. In Zsh they terminate the word.
// Reparse the command so normal expansion (including NO_BAD_PATTERN and
// NO_GLOB) runs before opening redirections or evaluating the RHS.
var splitAssignment = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z_0-9]*\[([a-zA-Z_0-9,+.*/%\[\]-]|\$[a-zA-Z_][a-zA-Z_0-9]*)*[ \t]([a-zA-Z_0-9,+.*/%\[\] \t-]|\$[a-zA-Z_][a-zA-Z_0-9]*)*\]\+?=`)

// Only split plain source. Quoted and escaped operators, nested indices,
// and operators inside expansions are not shell token boundaries here.
const splitOperand = `([a-zA-Z_0-9,+.*/%!?^~:= \t-]|\$[a-zA-Z_][a-zA-Z_0-9]*)*`

var operatorAssignment = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z_0-9]*\[` + splitOperand + `(<<|>>|&&|\|\||[<>;&|])` + splitOperand + `\]\+?=`)

func maskSplitAssignments(stmts []*syntax.Stmt, src string, err error, masks, groups map[int]string, split map[int]int) bool {
	changed := false
	mask := func(start, at int) {
		if start < 0 || start >= len(src) {
			return
		}
		source := src[start:min(len(src), start+4096)]
		token := splitAssignment.FindString(source)
		if token == "" {
			token = operatorAssignment.FindString(source)
		}
		if token == "" {
			return
		}
		open := strings.IndexByte(token, '[')
		end := assocBracketEnd(token[open:])
		if end < 0 || open+end != strings.LastIndexByte(token, ']') || at >= 0 && (at < start+open || at > start+open+end) {
			return
		}
		pos := start + open
		if masks[pos] == "" {
			masks[pos], groups[pos] = "[", "["
			split[start] = pos
			changed = true
		}
	}
	if err == nil {
		for _, st := range stmts {
			syntax.Walk(st, func(n syntax.Node) bool {
				if call, ok := n.(*syntax.CallExpr); ok {
					for _, a := range call.Assigns {
						if a.Index != nil && a.Name != nil {
							start := int(a.Name.Pos().Offset())
							mask(start, -1)
							if _, found := split[start]; found {
								break
							}
						}
					}
				}
				return true
			})
		}
	} else if e, ok := err.(syntax.ParseError); ok {
		// Empty or adjacent operands may fail before an AST exists.
		// Only recover a plain command at the start of a statement.
		at := int(e.Pos.Offset())
		if at <= len(src) {
			start := strings.LastIndexAny(src[:at], ";\n") + 1
			start += len(src[start:at]) - len(strings.TrimLeft(src[start:at], " \t"))
			mask(start, at)
		}
	}
	return changed
}
