package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// Keep arithmetic declarations distinct from the strict data contract of bind :int.
const arithmeticKind = "zsh-integer"

var errInteger = errors.New("invalid integer expression")

// A zero base lets a later assignment select one. A pinned decimal base
// looks identical on output but must survive changes of scope and subshells.
func integerKind(base int) string {
	if base == 0 {
		return arithmeticKind
	}
	return arithmeticKind + ":" + strconv.Itoa(base)
}

func isIntegerKind(kind string) bool {
	return kind == arithmeticKind || strings.HasPrefix(kind, arithmeticKind+":")
}

func integerBase(kind string) int {
	_, s, _ := strings.Cut(kind, ":")
	base, _ := strconv.Atoi(s)
	return base
}

func formatInteger(n, base int) string {
	if base == 0 || base == 10 {
		return strconv.Itoa(n)
	}
	digits := strconv.FormatInt(int64(n), base)
	sign := ""
	if strings.HasPrefix(digits, "-") {
		sign = "-"
		digits = digits[1:]
	}
	return sign + strconv.Itoa(base) + "#" + strings.ToUpper(digits)
}

// These integer parameters retain their type across unset and local declarations.
func specialInteger(name string) bool {
	switch name {
	case "COLUMNS", "LINES", "FUNCNEST", "RANDOM":
		return true
	}
	return false
}

func dimension(name string) bool {
	return name == "COLUMNS" || name == "LINES"
}

// A plain local shadow of a special parameter has its own hide flag.
// An unset dimension retains its number only for +=.
type parameterAttributes struct {
	Hide, Plain   bool
	LastDimension int
}

func (m *machine) setAttributes(name string, a parameterAttributes) {
	if a == (parameterAttributes{}) {
		delete(m.attributes, name)
		return
	}
	if m.attributes == nil {
		m.attributes = make(map[string]parameterAttributes)
	}
	m.attributes[name] = a
}

var startupIntegers = map[string]string{"KEYTIMEOUT": "40", "LISTMAX": "100", "MAILCHECK": "60"}

func importedInteger(name, value, environment string) bool {
	_, startup := startupIntegers[name]
	return startup && value == strconv.Itoa(inheritedInteger(environment))
}

// Zsh imports integers as a signed numeric prefix, with C-style octal
// and binary and hexadecimal prefixes. Ignore any trailing expression.
// A signed overflow drops the final digit. Stop at the preceding
// prefix if another digit makes the unsigned accumulator decrease.
func inheritedInteger(raw string) int {
	s := strings.TrimLeft(raw, " \t\n\v\f\r")
	negative := strings.HasPrefix(s, "-")
	if negative || strings.HasPrefix(s, "+") {
		s = s[1:]
	}
	base := 10
	if strings.HasPrefix(s, "0") {
		base = 8
		if len(s) > 1 {
			switch s[1] {
			case 'b', 'B':
				base, s = 2, s[2:]
			case 'x', 'X':
				base, s = 16, s[2:]
			}
		}
	}
	limit := ^uint(0) >> 1
	if negative {
		limit++
	}
	var n uint
	for i := 0; i < len(s); i++ {
		c := s[i]
		var digit int
		switch {
		case c == '_':
			continue
		case c >= '0' && c <= '9':
			digit = int(c - '0')
		case c >= 'a' && c <= 'f':
			digit = int(c-'a') + 10
		case c >= 'A' && c <= 'F':
			digit = int(c-'A') + 10
		default:
			digit = base
		}
		if digit >= base {
			break
		}
		next := n*uint(base) + uint(digit)
		if next < n {
			limit = ^uint(0)
			break
		}
		n = next
	}
	if n > limit {
		n /= uint(base)
	}
	if negative {
		return -int(n)
	}
	return int(n)
}

// Only parse a number here. Never evaluate expressions stored in variables.
func integerNumber(raw string) (int, error) {
	if len(raw) > 0 && (raw[0] >= '0' && raw[0] <= '9' || raw[0] == '-' || raw[0] == '+') {
		raw = strings.ReplaceAll(raw, "_", "")
	}
	if n, err := strconv.Atoi(raw); err == nil {
		return n, nil
	}
	digits := raw
	if len(raw) > 0 && (raw[0] == '-' || raw[0] == '+') {
		digits = raw[1:]
	}
	n, base, err := basedNumber(digits)
	if base == 0 || err != nil {
		return 0, errInteger
	}
	if strings.HasPrefix(raw, "-") {
		n = -n
	}
	return n, nil
}

// Assignment values can come from read, the environment or positional arguments.
// Accept a bounded read-only arithmetic tree and resolve each name exactly once.
func integerValue(env wordEnv, raw string) (int, int, error) {
	return parseIntegerValue(env, raw, false)
}

// Only integer assignments coerce the final result of a real expression.
// Comparisons and printf must retain the fraction for their own evaluator.
func parseIntegerValue(env wordEnv, raw string, coerceReal bool) (int, int, error) {
	s := strings.Trim(raw, " \t")
	if s == "" {
		return 0, 0, nil
	}
	if len(s) > 4096 {
		return 0, 0, errInteger
	}
	if n, err := strconv.Atoi(s); err == nil {
		return n, 0, nil
	}
	if coerceReal && env.machine != nil {
		if n, ok, err := env.machine.readOnlyCall(s); ok {
			return n.integer(), 0, err
		}
	}
	if strings.Trim(s, "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ_#.+-*/%&|^~<>() \t!=?:") != "" {
		return 0, 0, errInteger
	}
	expr, err := parseZshArithmetic(s, false)
	if err != nil || expr == nil || int(expr.End().Offset()) != len(s) {
		return 0, 0, errInteger
	}
	if coerceReal && env.machine != nil && (numericEvaluator{machine: env.machine}).needed(expr, 0) {
		val, err := (numericEvaluator{machine: env.machine}).formatNode(expr, 0)
		return int(val.number()), 0, err
	}
	expr, err = orderArithmetic(expr, 0, nil, env.cPrecedences())
	if err != nil || !integerOperands(env, expr, 0) {
		return 0, 0, errInteger
	}
	var base int
	n, err := arithmetic(&expand.Config{Env: arithmeticEnv{env, nil, &base}}, expr)
	if err != nil {
		return 0, 0, errors.Join(errInteger, err)
	}
	return n, base, nil
}

func integerOperands(env wordEnv, expr syntax.ArithmExpr, depth int) bool {
	if depth > 64 {
		return false
	}
	check := func(child syntax.ArithmExpr) bool { return integerOperands(env, child, depth+1) }
	switch x := expr.(type) {
	case *syntax.ParenArithm:
		return check(x.X)
	case *syntax.UnaryArithm:
		return x.Op != syntax.Inc && x.Op != syntax.Dec && check(x.X)
	case *syntax.BinaryArithm:
		if joined, err := signedRadix(x); err != nil {
			return false
		} else if joined != nil {
			return check(joined)
		}
		switch x.Op.String() {
		case "+", "-", "*", "/", "%", "**", "&", "|", "^", "<<", ">>", "<", ">", "<=", ">=", "==", "!=", "&&", "||", "?", ":":
			return check(x.X) && check(x.Y)
		}
	case *syntax.Word:
		raw := x.Lit()
		if raw == "" {
			return false
		}
		if namePattern.MatchString(raw) {
			v := env.Get(raw)
			if v.Kind == expand.Indexed || v.Kind == expand.Associative || (!v.IsSet() && env.machine != nil && env.machine.nounset) {
				return false
			}
			raw = v.Str
			if raw == "" {
				raw = "0"
			}
		} else if _, base, err := numberLiteral(raw, false); base != 0 || err != nil || decimalToken(raw) {
			return err == nil
		}
		n, err := integerNumber(raw)
		if err != nil {
			return false
		}
		x.Parts = []syntax.WordPart{&syntax.Lit{Value: strconv.Itoa(n)}}
		return true
	}
	return false
}

func (m *machine) declareInteger(args []string) error { return m.declareNumeric("integer", args, nil) }

func (m *machine) declareNumeric(variant string, args []string, words []*syntax.Word) error {
	if len(words) != len(args) {
		words = nil
	}
	if variant == "float" && len(args) == 1 && (args[0] == "+F" || args[0] == "+E" || args[0] == "+") {
		mode := byte('E')
		if args[0] == "+F" {
			mode = 0
		}
		m.listFloats(mode, true)
		return nil
	}
	var flags []string
	for len(args) > 0 && len(args[0]) > 1 && (args[0][0] == '-' || args[0][0] == '+') {
		if args[0] == "--" {
			args = args[1:]
			break
		}
		if (strings.HasSuffix(args[0], "i") || floatFlag(args[0])) && len(args) > 1 && startsWithDigit(args[1]) {
			flags = append(flags, args[0]+args[1])
			args = args[2:]
			continue
		}
		flags = append(flags, args[0])
		args = args[1:]
	}
	if variant == "integer" && len(args) == 0 && (len(flags) == 0 || len(flags) == 1 && integerListFlag(flags[0])) {
		m.listIntegers()
		return nil
	}
	if variant == "float" {
		if len(flags) == 1 && strings.Contains(flags[0], "p") && strings.Trim(flags[0], "-pFE") == "" {
			mode := byte('E')
			if strings.Contains(flags[0], "F") {
				mode = 'F'
			}
			if m.printDeclarations(declQuery{variant: variant, names: args, floatMode: mode}) != 0 {
				return errInteger
			}
			return nil
		}
		flags = append([]string{"-E"}, flags...)
	} else {
		flags = append(flags, "-i")
	}
	opts, err := declFlags(variant, flags)
	if err != nil {
		return err
	}
	if len(args) == 0 {
		if opts.floatMode != 0 || opts.clearFloat != 0 {
			m.listFloats(opts.floatMode|opts.clearFloat, opts.clearFloat != 0)
			return nil
		}
		return errors.New("use " + variant + " NAME[=value]")
	}
	var items []declItem
	for i, arg := range args {
		k, v, set := strings.Cut(arg, "=")
		if !namePattern.MatchString(k) {
			return invalidDeclaration(variant, k)
		}
		items = append(items, declItem{name: k, value: v, naked: !set, literal: set && words != nil && declarationLiteral(words[len(words)-len(args)+i], arg)})
	}
	return m.declare(variant, opts, items)
}

// Ordinary leading zeroes stay decimal unless an explicit base is present.
func basedNumber(raw string) (int, int, error) {
	base, digits, err := splitBase(raw)
	if base == 0 || err != nil {
		return 0, 0, err
	}
	n, err := strconv.ParseUint(strings.ReplaceAll(digits, "_", ""), base, 64)
	if err != nil {
		return 0, 0, errInteger
	}
	return int(n), base, nil
}

func decimalToken(s string) bool {
	return len(s) > 0 && s[0] >= '0' && s[0] <= '9' && strings.Trim(s, "0123456789_") == ""
}

// Stored values may include the minimum integer, whose unsigned magnitude
// exceeds MaxInt. Only truncate input literals, never formatted results.
func numberLiteral(raw string, warn bool) (int, int, error) {
	if decimalToken(raw) {
		n, err := literalDigits(raw, 10, false, warn)
		return n, 0, err
	}
	base, digits, err := splitBase(raw)
	if err != nil || base == 0 {
		return 0, 0, err
	}
	// A bare base prefix sets the output base and contributes zero.
	// An adjacent +/- is a binary operator here, unlike the sign in 16#-ff.
	if strings.Trim(digits, "_") == "" {
		return 0, base, nil
	}
	negative := strings.HasPrefix(digits, "-")
	if negative || strings.HasPrefix(digits, "+") {
		digits = digits[1:]
	}
	n, err := literalDigits(digits, base, negative, warn)
	return n, base, err
}

func splitBase(raw string) (int, string, error) {
	var base int
	switch {
	case strings.HasPrefix(raw, "0x"), strings.HasPrefix(raw, "0X"):
		base, raw = 16, raw[2:]
	case strings.HasPrefix(raw, "0b"), strings.HasPrefix(raw, "0B"):
		base, raw = 2, raw[2:]
	default:
		prefix, digits, ok := strings.Cut(raw, "#")
		if !ok {
			return 0, "", nil
		}
		base, _ = strconv.Atoi(prefix)
		if base < 2 || base > 36 {
			return 0, "", errInteger
		}
		raw = digits
	}
	return base, raw, nil
}

// Zsh stops accumulating digits before a signed overflow. Keep checking
// the remaining characters so truncation cannot hide an invalid suffix.
func literalDigits(raw string, base int, negative, warn bool) (int, error) {
	limit := uint(^uint(0) >> 1)
	if negative {
		limit++
	}
	var n uint
	count, overflow := 0, false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c == '_' {
			continue
		}
		var digit uint
		switch {
		case c >= '0' && c <= '9':
			digit = uint(c - '0')
		case c >= 'a' && c <= 'z':
			digit = uint(c-'a') + 10
		case c >= 'A' && c <= 'Z':
			digit = uint(c-'A') + 10
		default:
			return 0, errInteger
		}
		if digit >= uint(base) {
			return 0, errInteger
		}
		if n > (limit-digit)/uint(base) {
			overflow = true
		}
		if !overflow {
			n = n*uint(base) + digit
		}
		count++
	}
	if count == 0 {
		return 0, errInteger
	}
	if overflow && warn {
		fmt.Fprintf(os.Stderr, "rlsh: number truncated after %d digits: %s\n", len(raw)-1, raw)
	}
	if negative {
		return -int(n), nil
	}
	return int(n), nil
}

// The parser sees the sign in 16#-ff as a binary operator. Join only
// literal digits immediately following the sign. Neither side may expand a parameter or run
// a substitution to produce digits. Keep the original loop tree intact.
func signedRadix(op *syntax.BinaryArithm) (syntax.ArithmExpr, error) {
	var invalid error
	sign := op.Op.String()
	if sign != "+" && sign != "-" {
		return nil, nil
	}
	// Preserve operator precedence on each side of the merged literal.
	// For example, 1 + 2 * 16#-ff / 3 must divide the product.
	var join func(syntax.ArithmExpr, syntax.ArithmExpr, int) syntax.ArithmExpr
	join = func(x, y syntax.ArithmExpr, depth int) syntax.ArithmExpr {
		if depth > 64 {
			return nil
		}
		left, lok := x.(*syntax.BinaryArithm)
		right, rok := y.(*syntax.BinaryArithm)
		// A sum on the left stays outside the product on the right.
		// Multiplication and division associate left, powers right.
		sum := lok && (left.Op.String() == "+" || left.Op.String() == "-")
		if rok && !sum && (right.Op.String() != "**" || !lok) {
			switch right.Op.String() {
			case "*", "/", "%", "**":
				inner := join(x, right.X, depth+1)
				if inner == nil {
					return nil
				}
				copy := *right
				copy.X = inner
				return &copy
			}
			return nil
		}
		if lok {
			inner := join(left.Y, y, depth+1)
			if inner == nil {
				return nil
			}
			copy := *left
			copy.Y = inner
			return &copy
		}
		if unary, ok := x.(*syntax.UnaryArithm); ok && !unary.Post {
			copy := *unary
			copy.X = join(unary.X, y, depth+1)
			if copy.X == nil {
				return nil
			}
			return &copy
		}
		a, ok := x.(*syntax.Word)
		if !ok || !strings.HasSuffix(a.Lit(), "#") || !decimalBaseArg(strings.TrimSuffix(a.Lit(), "#")) {
			return nil
		}
		b, ok := y.(*syntax.Word)
		if !ok || b.Pos().Offset() != op.OpPos.Offset()+1 || b.Lit() == "" {
			// A sign after a bare radix belongs to the literal. Never
			// turn an invalid suffix into an arithmetic side effect.
			invalid = errInteger
			return nil
		}
		return &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{Value: a.Lit() + sign + b.Lit()}}}
	}
	v := join(op.X, op.Y, 0)
	return v, invalid
}

func decimalBaseArg(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

func startsWithDigit(s string) bool { return len(s) > 0 && s[0] >= '0' && s[0] <= '9' }

func integerBaseFlag(f string) bool {
	return strings.HasPrefix(f, "-") && strings.Contains(f, "i") && strings.Trim(f[1:], "ixglu") == ""
}

func integerListFlag(f string) bool {
	return f == "-i" || strings.HasPrefix(f, "-i") && startsWithDigit(f[2:])
}

// As with typeset -p, list the parameters held by the native shell.
func (m *machine) listIntegers() {
	for _, k := range m.declarationNames() {
		if isIntegerKind(m.declarationKind(k)) {
			if m.hideValue[k] {
				fmt.Println(k)
				continue
			}
			if n, err := integerNumber(m.declarationState(k).value); err == nil {
				fmt.Printf("%s=%d\n", k, n)
			}
		}
	}
}

// A declaration may contain explicit arithmetic writes. Expanded arguments
// and values inherited from earlier assignments remain read-only data.
func declarationLiteral(w *syntax.Word, value string) bool {
	if w == nil {
		return false
	}
	if w.Lit() == value {
		return true
	}
	s, ok := interruptedLiteral(w.Parts)
	return ok && s == value
}

func (m *machine) initializerEnv() wordEnv {
	return wordEnv{machine: m, shell: m.vars, arrays: m.arrays, assoc: m.assoc, opts: m.options()}
}

// Only reached for literal input accepted by parseLet's character filter.
// Preserve trailing whitespace in the diagnostic and use let's ordering
// for completed operations before the rejected token.
func (m *machine) initializerSyntaxError(value string, original error) error {
	s := strings.TrimLeft(value, " \t\n")
	if len(s) > 4096 {
		return original
	}
	at := letBoundary(s)
	questions := []int{0}
	unmatchedColon := false
	for i := 0; i < len(s) && i <= at; i++ {
		switch s[i] {
		case '(':
			questions = append(questions, 0)
		case '?':
			questions[len(questions)-1]++
		case ':':
			if questions[len(questions)-1] == 0 {
				unmatchedColon = true
			} else {
				questions[len(questions)-1]--
			}
		case ')':
			prefix := strings.TrimSpace(s[:i])
			if prefix == "" || strings.ContainsAny(prefix[len(prefix)-1:], "(+-*/%&|^~<>=!?:,") && !postfixOperator(prefix) {
				// A synthetic last operand exposes completed operations only.
				if err := m.initializerPrefix(prefix+"0", len(prefix)); err != nil {
					return err
				}
				return fmt.Errorf("bad math expression: operand expected at %c%s'", 96, mathErrorTail(s[i:]))
			}
			if len(questions) > 1 {
				questions = questions[:len(questions)-1]
			}
		}
	}
	if unmatchedColon {
		return errors.New("bad math expression: ':' without '?'")
	}
	if at < len(s) {
		if _, err := m.letArgument(m.initializerEnv(), s); err != nil {
			return err
		}
	} else if len(questions) > 1 {
		// Finish the innermost open group, leaving outer operators pending.
		if err := m.initializerPrefix(s, len(s)+1); err != nil {
			return err
		}
	}
	return original
}

func (m *machine) initializerPrefix(s string, end int) error {
	closed := closeLetPrefix(s)
	expr, err := parseLet(closed)
	if err != nil {
		return nil
	}
	cfg := &expand.Config{Env: arithmeticEnv{m.initializerEnv(), m, new(int)}}
	if err := m.letPrefix(cfg, expr, end); err != nil {
		return err
	}
	if end > len(s) && strings.HasPrefix(closed[len(s):], ")") {
		return errors.New("bad math expression: ')' expected")
	}
	return nil
}

func (m *machine) numericInitializer(expr syntax.ArithmExpr) (formatValue, int, error) {
	env := m.initializerEnv()
	var base int
	n, err := m.arithmeticNumber(&expand.Config{Env: arithmeticEnv{env, m, &base}}, expr)
	return n, base, err
}

// A scalar already declared numeric may be reassigned with an explicit
// arithmetic update. Leave ordinary numbers and all expanded data on the
// read-only path, including values which happen to spell an update.
func assignmentUpdate(w *syntax.Word, value string) syntax.ArithmExpr {
	if !strings.Contains(value, "++") && !strings.Contains(value, "--") && !strings.Contains(value, "=") {
		return nil
	}
	if !declarationLiteral(literalEscapes(w), value) {
		return nil
	}
	expr, err := parseLet(strings.TrimSpace(value))
	if err != nil {
		return nil
	}
	writes := false
	syntax.Walk(expr, func(node syntax.Node) bool {
		writes = writes || arithmeticWrite(node)
		return !writes
	})
	if !writes {
		return nil
	}
	return expr
}

func (m *machine) assignmentNumber(env wordEnv, expr syntax.ArithmExpr) (formatValue, int, error) {
	var base int
	cfg := &expand.Config{Env: arithmeticEnv{env, m, &base}, NoUnset: m.nounset}
	n, err := m.arithmeticNumber(cfg, expr)
	return n, base, err
}

// A write to an earlier scalar in this list belongs to that pending
// assignment. Make it visible immediately, without changing the parent
// value of a command prefix.
func (e wordEnv) updatePending(name, value string) bool {
	if item, ok := e.staged[name]; ok && !item.indexed && item.assoc == nil {
		for i := len(e.pendingScalars) - 1; i >= 0; i-- {
			if strings.HasPrefix(e.pendingScalars[i], name+"=") {
				item.value = value
				e.staged[name] = item
				e.pendingScalars[i] = name + "=" + value
				return true
			}
		}
	}
	return false
}
