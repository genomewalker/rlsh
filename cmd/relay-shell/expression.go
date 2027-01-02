package main

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// Keep arithmetic writes subject to the same validation as scalar assignments.
type arithmeticEnv struct {
	wordEnv
	shell *machine
	// Track the last evaluated literal, including short-circuit branches.
	literalBase *int
}

func (e arithmeticEnv) Get(name string) expand.Variable {
	v := e.wordEnv.Get(name)
	if v.Kind == expand.String && strings.Contains(v.Str, "#") {
		if n, err := integerNumber(v.Str); err == nil {
			v.Str = strconv.Itoa(n)
		}
	}
	return v
}

func (e arithmeticEnv) Set(name string, v expand.Variable) error {
	if e.shell == nil || !syntax.ValidName(name) || v.Kind != expand.String {
		return fmt.Errorf("invalid arithmetic variable %q", name)
	}
	if kind := e.rawVariable(name).Kind; kind == expand.Indexed || kind == expand.Associative {
		return fmt.Errorf("expected a scalar arithmetic variable %q", name)
	}
	if e.updatePending(name, v.Str) {
		return nil
	}
	if e.stageWrites != nil {
		e.shell.rememberVariable(e.stageWrites, name)
	}
	kind := e.shell.types[name]
	// Zsh creates an integer on first arithmetic assignment, but does
	// not change the type of an existing scalar.
	if kind == "" && !e.Get(name).IsSet() {
		kind = arithmeticKind
	}
	if kind == arithmeticKind && e.literalBase != nil {
		return e.shell.assignBase(name, v.Str, kind, *e.literalBase)
	}
	return e.shell.assign(name, v.Str, kind)
}

func bareExpression(s *syntax.Stmt) bool {
	for !s.Negated && !s.Background && !s.Coprocess && len(s.Redirs) == 0 {
		switch x := s.Cmd.(type) {
		case *syntax.TestClause, *syntax.ArithmCmd:
			return true
		case *syntax.Block:
			if len(x.Stmts) != 1 {
				return false
			}
			s = x.Stmts[0]
		default:
			return false
		}
	}
	return false
}

func (m *machine) expression(s *syntax.Stmt, cfg *expand.Config) {
	var ok bool
	var err error
	switch x := s.Cmd.(type) {
	case *syntax.TestClause:
		ok, err = testExpression(cfg, x.X)
		if err == errTestSubscript {
			m.invalidTestSubscript()
			return
		}
		if _, unknown := err.(unknownCondition); unknown {
			m.reportCommandError("", err)
			m.interrupted = true
			m.textFailure = conditionFailure
			m.status = 2
			return
		}
		if _, unknown := err.(unknownTestOption); unknown {
			m.status = 3
			return
		}
	case *syntax.ArithmCmd:
		cfg.Env = arithmeticEnv{cfg.Env.(wordEnv), m, new(int)}
		var n formatValue
		n, err = m.arithmeticNumberAt(cfg, x.X, x.Right.Offset())
		ok = n.number() != 0
		// Arithmetic commands report math errors as status 2. Unlike
		// failed word expansion, they do not abandon the enclosing block.
		if err != nil && (err.Error() == "division by zero" || err == errBadFloatConstant || arithmeticDiagnostic(err) ||
			strings.HasPrefix(err.Error(), "bad math expression: ")) {
			m.reportCommandError("", err)
			m.status = 2
			m.checkFailure()
			return
		}
		switch err.(type) {
		case readonlyError, invalidScalarIndex, expand.UnsetParameterError:
			err, _ = expansionDiagnostic(err)
			m.reportCommandError("", err)
			m.status = 2
			return
		}
	}
	if err != nil {
		m.fail(err)
	} else if ok {
		m.status = 0
	} else {
		m.status = 1
	}
}

func testWord(cfg *expand.Config, expr syntax.TestExpr) (string, error) {
	w, ok := expr.(*syntax.Word)
	if !ok {
		return "", fmt.Errorf("expected a conditional operand")
	}
	// A math error stops further expansion, including command substitutions.
	if cfg.Env.(wordEnv).machine.interrupted {
		var raw strings.Builder
		err := syntax.NewPrinter().Print(&raw, w)
		return raw.String(), err
	}
	return arrayLiteral(cfg, w)
}

// The parser nests logical operators on the right, including under !.
// Read one term at a time so ! binds before &&, then ||. Parentheses
// start a fresh expression. Never expand a word on a skipped branch.
func testExpression(cfg *expand.Config, expr syntax.TestExpr) (bool, error) {
	var pass bool
	var err error
	eval := true
	for {
		negate := false
		for {
			u, ok := expr.(*syntax.UnaryTest)
			if !ok || u.Op != syntax.TsNot {
				break
			}
			negate = !negate
			expr = u.X
		}
		left := expr
		b, logical := expr.(*syntax.BinaryTest)
		logical = logical && (b.Op == syntax.AndTest || b.Op == syntax.OrTest)
		if logical {
			left = b.X
		}
		if eval {
			pass, err = testTerm(cfg, left)
			if err != nil {
				if _, ok := err.(unknownTestOption); !ok {
					return false, err
				}
				pass = false
			} else if negate {
				pass = !pass
			}
		}
		if !logical {
			return pass, err
		}
		if b.Op == syntax.OrTest {
			if pass {
				return true, nil
			}
			eval = true
		} else {
			eval = pass
		}
		expr = b.Y
	}
}

// An unknown option produces status 3, even under negation. An OR
// alternative may still supply the final status.
type unknownTestOption string

func (name unknownTestOption) Error() string { return "no such option: " + string(name) }

func testOption(env wordEnv, name string) (bool, error) {
	if on, ok := env.optionValue(name); ok {
		return on, nil
	}
	err := unknownTestOption(name)
	if !env.machine.interrupted {
		env.machine.reportCommandError("", err)
	}
	return false, err
}

// Resolve a bare condition only when its branch is evaluated.
type unknownCondition string

func (op unknownCondition) Error() string { return "unknown condition: " + string(op) }

func testTerm(cfg *expand.Config, expr syntax.TestExpr) (bool, error) {
	env := cfg.Env.(wordEnv)
	switch x := expr.(type) {
	case *syntax.ParenTest:
		return testExpression(cfg, x.X)
	case *syntax.Word:
		if op := deferredTestOperator(x); op != "" {
			return false, unknownCondition(op)
		}
		if op := x.Lit(); len(op) == 2 && op[0] == '-' {
			return false, unknownCondition(op)
		}
		v, err := testWord(cfg, x)
		return v != "", err
	case *syntax.UnaryTest:
		if x.Op.String() == "-R" {
			return false, unknownCondition("-R")
		}
		v, err := testWord(cfg, x.X)
		if err != nil {
			return false, err
		}
		if x.Op == syntax.TsOptSet {
			return testOption(env, v)
		}
		if env.machine.interrupted && x.Op.String() == "-t" {
			return false, nil
		}
		p := testParser{env: env}
		pass := p.unary(x.Op.String(), v)
		if p.fatal {
			env.machine.reportCommandError("", p.err)
			env.machine.interrupted = true
			return false, nil
		}
		return pass, p.err
	case *syntax.BinaryTest:
		op := x.Op.String()
		subject := x.X
		if w, ok := subject.(*syntax.Word); ok && (op == "=" || op == "==" || op == "!=") {
			subject = literalEscapes(w)
		}
		a, err := testWord(cfg, subject)
		if err != nil {
			return false, err
		}
		if op == "=" || op == "==" || op == "!=" {
			w, ok := x.Y.(*syntax.Word)
			if !ok {
				return false, fmt.Errorf("expected a pattern")
			}
			if env.machine.interrupted {
				// With expansion interrupted, only a literal RHS can
				// match. Never evaluate substitutions or compile a glob.
				literal, ok := interruptedLiteral(w.Parts)
				return (ok && a == literal) != (op == "!="), nil
			}
			match, err := matchWord(cfg, w, a)
			if err != nil {
				return false, err
			}
			return match != (op == "!="), nil
		}
		b, err := testWord(cfg, x.Y)
		if err != nil {
			return false, err
		}
		switch op {
		case "<":
			return a < b, nil
		case ">":
			return a > b, nil
		case "=~":
			return regexTest(env, a, b)
		case "-nt", "-ot", "-ef":
			return testFiles(a, op, b), nil
		case "-eq", "-ne", "-ge", "-gt", "-le", "-lt":
			i, err := testNumber(env, a)
			if err != nil {
				return false, err
			}
			j, err := testNumber(env, b)
			if err != nil {
				return false, err
			}
			if i.real || j.real {
				return compareNumbers(i.number(), op, j.number()), nil
			}
			return compareNumbers(i.i, op, j.i), nil
		}
		return false, fmt.Errorf("unsupported comparison %s", op)
	}
	return false, fmt.Errorf("unsupported conditional")
}

func interruptedLiteral(parts []syntax.WordPart) (string, bool) {
	var b strings.Builder
	for _, part := range parts {
		switch x := part.(type) {
		case *syntax.Lit:
			if strings.ContainsAny(x.Value, "*?[") {
				return "", false
			}
			b.WriteString(x.Value)
		case *syntax.SglQuoted:
			b.WriteString(x.Value)
		case *syntax.DblQuoted:
			for _, q := range x.Parts {
				lit, ok := q.(*syntax.Lit)
				if !ok {
					return "", false
				}
				b.WriteString(lit.Value)
			}
		default:
			return "", false
		}
	}
	return b.String(), true
}

var testAssocOperand = regexp.MustCompile(`^([a-zA-Z_][a-zA-Z0-9_]*)\[([a-zA-Z0-9_]+)\]$`)

// Keep integer comparisons exact. The bounded printf evaluator also
// handles real operands without evaluating expressions stored in variables.
func testNumber(env wordEnv, raw string) (formatValue, error) {
	m := env.machine
	if m.interrupted {
		return formatValue{}, nil
	}
	// Numeric tests can refer to an associative element without a dollar
	// sign. Only read literal keys and never evaluate the value as code.
	if len(raw) <= 4096 && strings.Contains(raw, "[") {
		if parts := testAssocOperand.FindStringSubmatch(strings.Trim(raw, " \t")); parts != nil {
			if v := env.Get(parts[1]); v.Kind == expand.Associative {
				value, set := v.Map[parts[2]]
				if !set && m.nounset {
					return formatValue{}, errInteger
				}
				value = strings.Trim(value, " \t")
				if value == "" {
					return formatValue{}, nil
				}
				if len(value) > 4096 {
					return formatValue{}, errInteger
				}
				n, err := integerNumber(value)
				return formatValue{i: n}, err
			}
		}
	}
	if n, ok, err := m.readOnlyCall(strings.Trim(raw, " \t")); ok {
		if _, unknown := err.(unknownMathFunction); unknown {
			m.reportCommandError("", err)
			m.interrupted = true
			return formatValue{}, nil
		}
		return n, err
	}
	n, _, err := integerValue(env, raw)
	if err == nil {
		return formatValue{i: n}, nil
	}
	s := strings.Trim(raw, " \t")
	if len(s) > 4096 {
		return formatValue{}, err
	}
	if err == errInteger {
		// The arithmetic parser splits the sign in a decimal exponent.
		if strings.ContainsAny(s, "eE") {
			if f, e := strconv.ParseFloat(s, 64); e == nil {
				return formatValue{f: f, real: true}, nil
			}
		}
		if f, e := m.formatExpression(s); e == nil {
			return formatValue{f: f, real: true}, nil
		}
	}
	// Zsh reports one diagnostic and stops the script, but the
	// comparison (including negation) still sets the exit status.
	// In a grouped expression, a missing operand is diagnosed at
	// the closing parenthesis. Reuse the normal interrupted-test path.
	if err == errInteger && missingGroupOperand.MatchString(s) {
		s = ")"
	}
	if strings.Contains(err.Error(), "division by zero") || simpleMathError.MatchString(s) {
		if diagnostic := testMathError(s, err); diagnostic != nil {
			m.reportCommandError("", diagnostic)
			m.interrupted = true
			return formatValue{}, nil
		}
	}
	return formatValue{}, err
}

var missingGroupOperand = regexp.MustCompile(`^\([ \t]*(?:(?:[a-zA-Z_][a-zA-Z_0-9]*|[0-9]+)[ \t]*(?:[+*/%^-]|\*\*)[ \t]*)?\)$`)

var simpleMathError = regexp.MustCompile(`^(?:[.()]|[0-9]+(?:[+*/%^-]|[a-zA-Z_][a-zA-Z_0-9]*))$`)

func arithmeticWrite(node syntax.Node) bool {
	switch x := node.(type) {
	case *syntax.UnaryArithm:
		return x.Op == syntax.Inc || x.Op == syntax.Dec
	case *syntax.BinaryArithm:
		switch x.Op {
		case syntax.Assgn, syntax.AddAssgn, syntax.SubAssgn, syntax.MulAssgn, syntax.QuoAssgn, syntax.RemAssgn, syntax.AndAssgn, syntax.OrAssgn, syntax.XorAssgn, syntax.ShlAssgn, syntax.ShrAssgn:
			return true
		}
	}
	return false
}

// Only explicit arithmetic gets a writable environment. Copy the config so
// the following words still see a wordEnv, including their parameter flags.
func expandArithmetic(cfg *expand.Config, expr syntax.ArithmExpr) (int, error) {
	local := *cfg
	if e, ok := cfg.Env.(wordEnv); ok && e.machine != nil {
		local.Env = arithmeticEnv{e, e.machine, new(int)}
	}
	return arithmetic(&local, expr)
}

// Zsh reads base markers even in skipped branches. Inspect only literal
// tokens, without expanding words, resolving names or performing writes.
func skippedBases(cfg *expand.Config, expr syntax.ArithmExpr) {
	e, ok := cfg.Env.(arithmeticEnv)
	if !ok || e.literalBase == nil {
		return
	}
	syntax.Walk(expr, func(node syntax.Node) bool {
		if w, ok := node.(*syntax.Word); ok {
			if _, base, err := numberLiteral(w.Lit(), true); base != 0 && err == nil {
				*e.literalBase = base
			}
			return false
		}
		return true
	})
}

// A scalar may supply the sign after a length expansion. Accept signed
// decimal data only, never reparse its contents as arithmetic or shell code.
func addSignedOffset(cfg *expand.Config, n int, offset *syntax.ParamExp) (int, error) {
	delta := strings.TrimSpace(cfg.Env.Get(offset.Param.Value).String())
	if delta == "" {
		return n, nil
	}
	if len(delta) < 2 || (delta[0] != '+' && delta[0] != '-') || strings.Trim(delta[1:], "0123456789") != "" {
		return 0, fmt.Errorf("bad math expression: expected signed offset")
	}
	d, err := strconv.Atoi(delta)
	if err != nil {
		return 0, err
	}
	return n + d, nil
}

// The parser splits $#name into the positional count and a literal.
func shortArithmeticLength(w *syntax.Word) (*syntax.ParamExp, *syntax.Lit) {
	if len(w.Parts) == 2 {
		p, short := w.Parts[0].(*syntax.ParamExp)
		name, lit := w.Parts[1].(*syntax.Lit)
		if short && p.Short && p.Param.Value == "#" && lit && (namePattern.MatchString(name.Value) || decimalToken(name.Value)) {
			return p, name
		}
	}
	return nil, nil
}

func arrayLengthKind(kind expand.ValueKind) bool {
	return kind == expand.Indexed || kind == expand.Associative
}

func arithmeticElement(expr syntax.ArithmExpr) *syntax.ParamExp {
	w, ok := expr.(*syntax.Word)
	if !ok || len(w.Parts) != 1 {
		return nil
	}
	p, ok := w.Parts[0].(*syntax.ParamExp)
	if !ok || p.Index == nil || p.Length || p.Excl || p.Width || p.Exp != nil || p.Slice != nil || p.Repl != nil || p.Names != 0 || !syntax.ValidName(p.Param.Value) {
		return nil
	}
	return p
}

// The parser gives a bare a[i] the same start position for the
// parameter and its name. In $a[i] and ${a[i]} the dollar comes first.
// Only the bare form addresses the entire stored numeric scalar.
func (m *machine) numericSubscript(p *syntax.ParamExp) bool {
	return m != nil && p != nil && p.Short && p.Dollar == p.Param.ValuePos && m.numericParameter(p.Param.Value)
}

func (e arithmeticEnv) readNumericIndex(p *syntax.ParamExp) error {
	cfg := &expand.Config{Env: e.wordEnv, NoUnset: e.shell.nounset}
	return numericBounds(cfg, &syntax.Assign{Name: p.Param, Index: p.Index}, false)
}

// Resolve an updating index once. Keep the parsed tree intact for
// loops, and use the same bound for the old value and the write.
func (e arithmeticEnv) resolvedElement(p *syntax.ParamExp) (*syntax.ParamExp, error) {
	if !arithmeticWrite(p.Index) {
		return p, nil
	}
	cfg := &expand.Config{Env: e.wordEnv, NoUnset: e.shell.nounset}
	var n int64
	var err error
	if x, ok := p.Index.(*syntax.BinaryArithm); ok {
		// Permit only a scalar update written directly inside a bare math
		// reference. Keep stored subscripts and operands on the inert reader.
		if !p.Short || p.Dollar != p.Param.ValuePos {
			return nil, errIndex
		}
		n, err = e.assignIndex(cfg, x)
	} else {
		n, err = assignmentBound(cfg, p.Index)
	}
	if err != nil {
		return nil, err
	}
	resolved := *p
	resolved.Index = mathLiteral(strconv.FormatInt(n, 10))
	return &resolved, nil
}

func (e arithmeticEnv) assignIndex(cfg *expand.Config, x *syntax.BinaryArithm) (int64, error) {
	w, ok := x.X.(*syntax.Word)
	if !ok || !syntax.ValidName(w.Lit()) {
		return 0, errIndex
	}
	op, ok := assignmentValues[x.Op]
	if !ok || elementOperator(x) != x.Op.String() {
		return 0, errIndex
	}
	expr := x.Y
	if x.Op != syntax.Assgn {
		// Reuse the bounded arithmetic reader, including its shift limits.
		expr = &syntax.BinaryArithm{Op: op, X: w, Y: x.Y}
	}
	v, err := indexValue(cfg, expr, 0)
	if err != nil {
		return 0, err
	}
	if err := e.Set(w.Lit(), shellString(v.arithmeticText())); err != nil {
		return 0, err
	}
	return int64(v.integer()), nil
}

// Logical assignments resolve their target before short-circuiting.
// Other operators evaluate the RHS first, which can change the index.
func (e arithmeticEnv) updateElement(p *syntax.ParamExp, op string, post bool, eval func(syntax.ArithmExpr) (formatValue, error), rhs syntax.ArithmExpr) (formatValue, error) {
	var zero, old formatValue
	name := p.Param.Value
	m := e.shell
	if m == nil {
		return zero, errInteger
	}
	var err error
	val := formatValue{i: 1}
	logical := op == "&&=" || op == "||="
	if rhs != nil && !logical {
		val, err = eval(rhs)
		if err != nil {
			return zero, err
		}
	}
	if err := m.checkWritable(name); err != nil {
		return zero, err
	}
	cfg := &expand.Config{Env: e.wordEnv, NoUnset: m.nounset}
	v := e.rawVariable(name)
	a := &syntax.Assign{Name: p.Param, Index: p.Index}
	numeric := m.numericSubscript(p) && v.Kind == expand.String
	var indexErr error
	if numeric {
		// A zero bound reports an error after the write. A division error
		// still permits plain assignment and increment, but not a compound
		// read-modify-write. Reject unsupported indices before any write.
		indexErr = checkNumericIndex(cfg, a)
		switch indexErr.(type) {
		case nil, invalidScalarIndex:
		default:
			if indexErr != errDivisionByZero || rhs != nil && op != "=" {
				return zero, indexErr
			}
		}
	} else if v.Kind == expand.Associative {
		// Do not turn data in a key into an executable expansion.
		w, ok := p.Index.(*syntax.Word)
		if !ok || w.Lit() == "" || wholeArrayIndex(w) || m.assoc[name] == nil || m.aliasParameter(name) || name == "commands" {
			return zero, errIndex
		}
	} else {
		p, err = e.resolvedElement(p)
		if err != nil {
			return zero, err
		}
		bound, err := evalIndex(cfg, p.Index, 0, false, elementIndex)
		if err != nil {
			return zero, err
		}
		idx := strconv.Itoa(bound.integer())
		if _, err = arrayOffset(idx, 0); err != nil {
			return zero, err
		}
		if idx == "0" {
			if !logical {
				return zero, invalidScalarIndex(name)
			}
			indexErr = invalidScalarIndex(name)
		}
		a.Index = mathLiteral(idx)
		// The RHS can change an ordinary index variable as well as a counter.
		resolved := *p
		resolved.Index = a.Index
		p = &resolved
	}
	if op != "=" {
		target := &syntax.Word{Parts: []syntax.WordPart{p}}
		if numeric {
			target = mathLiteral(name) // the subscript has already run
		}
		old, err = eval(target)
		if err != nil {
			return zero, err
		}
		if op == "++" {
			op = "+="
		} else if op == "--" {
			op = "-="
		}
		if logical {
			if (old.integer() != 0) == (op == "&&=") {
				val, err = eval(rhs)
			} else {
				err = skippedConditional(rhs)
				val = old
			}
			val = numericTruth(val.integer() != 0)
			if err == nil && !numeric {
				err = indexErr
			}
		} else {
			val, err = numericBinary(strings.TrimSuffix(op, "="), old, val)
		}
		if err != nil {
			return zero, err
		}
	}
	if numeric {
		result, err := (numericEvaluator{m, &e.wordEnv, true}).storeNumber(name, op, post, old, val)
		if err != nil {
			return zero, err
		}
		return result, indexErr
	}
	if e.stageWrites != nil {
		m.rememberVariable(e.stageWrites, name)
	}
	a.Value = mathLiteral(val.arithmeticText())
	switch {
	case v.Kind == expand.Associative:
		var order assocOrder
		pairs, err := assocAssignment(cfg, a, "", &order)
		if err != nil {
			return zero, err
		}
		if err = m.setOrderedAssoc(name, pairs, order); err != nil {
			return zero, err
		}
	case v.Kind == expand.String && v.IsSet():
		if isIntegerKind(m.types[name]) || isFloatKind(m.types[name]) {
			return zero, errInteger
		}
		text, err := scalarAssignment(cfg, a, e.rawVariable(name).Str)
		if err != nil {
			return zero, err
		}
		if err = m.assign(name, text, m.types[name]); err != nil {
			return zero, err
		}
	default:
		list, err := arrayAssignment(cfg, a, "")
		if err != nil {
			return zero, err
		}
		if err = m.setArray(name, list); err != nil {
			return zero, err
		}
	}
	if post {
		return old, nil
	}
	return val, nil
}

func mathLiteral(s string) *syntax.Word {
	return &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{Value: s}}}
}

// An assignment returns both its computed value and its destination.
// The following update resolves the destination again, but must never
// recompute the assignment or read the new subscript as its old value.
func (e arithmeticEnv) assignedCounter(x *syntax.UnaryArithm, eval func(syntax.ArithmExpr) (formatValue, error)) (formatValue, error) {
	old, err := eval(x.X)
	if err != nil {
		return formatValue{}, err
	}
	w := counterAssignment(x)
	if w == nil {
		return formatValue{}, errConditionalTarget
	}
	delta := 1
	if x.Op == syntax.Dec {
		delta = -1
	}
	val, err := numericBinary("+", old, formatValue{i: delta})
	if err != nil {
		return formatValue{}, err
	}
	if p := arithmeticElement(w); p != nil {
		val, err = e.updateElement(p, "=", false, eval, mathLiteral(val.arithmeticText()))
	} else {
		val, err = (numericEvaluator{e.shell, &e.wordEnv, true}).storeNumber(w.Lit(), "+=", false, old, val)
	}
	if x.Post {
		return old, err
	}
	return val, err
}

func updateIntegerElement(cfg *expand.Config, p *syntax.ParamExp, op string, post bool, rhs syntax.ArithmExpr) (int, error) {
	e, ok := cfg.Env.(arithmeticEnv)
	if !ok {
		return 0, errInteger
	}
	val, err := e.updateElement(p, op, post, func(expr syntax.ArithmExpr) (formatValue, error) {
		n, err := arithmetic(cfg, expr)
		return formatValue{i: n}, err
	}, rhs)
	return val.integer(), err
}

// Zsh keeps a bare reference on the arithmetic stack until the
// operator consumes it. The right operand is popped first. Computed
// left operands (including ++ and unary +) already have a value.
func deferredLeft(x *syntax.BinaryArithm) bool {
	switch x.Op.String() {
	case "&&", "||", "?", ":", ",":
		return false
	}
	left := x.X
	for {
		switch v := left.(type) {
		case *syntax.ParenArithm:
			left = v.X
		case *syntax.Word:
			if syntax.ValidName(v.Lit()) {
				return true
			}
			p := arithmeticElement(v)
			return p != nil && p.Short && p.Dollar == p.Param.ValuePos
		default:
			return false
		}
	}
}

// Preserve short-circuiting even in assignments and nested arithmetic.
// The expansion library evaluates both operands of logical operators.
func arithmetic(cfg *expand.Config, expr syntax.ArithmExpr) (int, error) {
	literal := func(n int) *syntax.Word {
		return &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{Value: strconv.Itoa(n)}}}
	}
	switch x := expr.(type) {
	case *syntax.Word:
		if err := rejectedGroup(x); err != nil {
			return 0, err
		}
		if raw := x.Lit(); raw != "" {
			if err := mathCallError(raw); err != nil {
				return 0, err
			}
			if cfg.NoUnset && syntax.ValidName(raw) && !cfg.Env.Get(raw).IsSet() {
				return 0, unsetParameter(raw)
			}
			if n, base, err := numberLiteral(raw, true); base != 0 || err != nil || decimalToken(raw) {
				if e, ok := cfg.Env.(arithmeticEnv); ok && e.literalBase != nil && base != 0 && err == nil {
					*e.literalBase = base
				}
				return n, err
			}
			// A numeric prefix cannot turn the rest of the token into
			// an implicit variable reference.
			if startsWithDigit(raw) {
				suffix := strings.TrimLeft(raw, "0123456789_")
				return 0, fmt.Errorf("bad math expression: operator expected at `%s'", suffix)
			}
		}
		if len(x.Parts) == 3 {
			count, a := x.Parts[0].(*syntax.ParamExp)
			mid, b := x.Parts[1].(*syntax.Lit)
			offset, c := x.Parts[2].(*syntax.ParamExp)
			if a && b && c && count.Short && count.Param.Value == "#" && offset.Short {
				name := strings.TrimRight(mid.Value, " \t")
				if name != mid.Value && namePattern.MatchString(name) && namePattern.MatchString(offset.Param.Value) {
					length := &syntax.Word{Parts: []syntax.WordPart{count, &syntax.Lit{Value: name}}}
					n, err := arithmetic(cfg, length)
					if err != nil {
						return 0, err
					}
					return addSignedOffset(cfg, n, offset)
				}
			}
		}
		if p, name := shortArithmeticLength(x); p != nil {
			vals, _, _, err := arrayParam(cfg, p, name, false, false, nil)
			if err != nil || len(vals) == 0 {
				return 0, err
			}
			return integerNumber(vals[0])
		}
		if len(x.Parts) == 1 {
			if p, ok := x.Parts[0].(*syntax.ParamExp); ok {
				if strings.HasPrefix(p.Param.Value, "+") {
					return presenceNumber(cfg, p)
				}
				if env, ok := cfg.Env.(arithmeticEnv); ok && env.shell.numericSubscript(arithmeticElement(x)) {
					if err := env.readNumericIndex(p); err != nil {
						return 0, err
					}
					return arithmetic(cfg, mathLiteral(p.Param.Value))
				}
				// Resolve Zsh-specific numeric reads in the selected branch only.
				// Keep the result as data, never parse it as arithmetic source.
				flags, name := parseFlags(p.Param.Value)
				if p.Index != nil || p.Length && arrayLengthKind(cfg.Env.Get(name).Kind) || flags.has("+") || (name != p.Param.Value && strings.HasPrefix(name, "#") && len(name) > 1) {
					vals, _, _, err := arrayParam(cfg, p, nil, false, false, nil)
					if err != nil || len(vals) == 0 {
						return 0, err
					}
					// A bare array element may name a scalar. Follow only
					// identifiers, never expressions or shell substitutions.
					value := vals[0]
					if p.Index != nil {
						for depth := 0; depth < 32 && syntax.ValidName(value); depth++ {
							v := cfg.Env.Get(value)
							if !v.IsSet() && !cfg.NoUnset {
								return 0, nil
							}
							if v.Kind != expand.String {
								return 0, errInteger
							}
							value = v.Str
						}
						if value == "" {
							return 0, nil
						}
					}
					if value == "." {
						return 0, errBadFloatConstant
					}
					return integerNumber(value)
				}
			}
		}
	case *syntax.ParenArithm:
		return arithmetic(cfg, x.X)
	case *syntax.UnaryArithm:
		if x.Op == syntax.Inc || x.Op == syntax.Dec {
			if _, grouped := x.X.(*syntax.ParenArithm); grouped {
				e, ok := cfg.Env.(arithmeticEnv)
				if !ok || e.shell == nil {
					return 0, errInteger
				}
				v, err := e.assignedCounter(x, func(child syntax.ArithmExpr) (formatValue, error) {
					n, err := arithmetic(cfg, child)
					return formatValue{i: n}, err
				})
				return v.integer(), err
			}
			if p := arithmeticElement(x.X); p != nil {
				return updateIntegerElement(cfg, p, x.Op.String(), x.Post, nil)
			}
			return expand.Arithm(cfg, x)
		}
		v, err := arithmetic(cfg, x.X)
		if err != nil {
			return 0, err
		}
		copy := *x
		copy.X = literal(v)
		return expand.Arithm(cfg, &copy)
	case *syntax.BinaryArithm:
		if joined, err := signedRadix(x); err != nil {
			return 0, err
		} else if joined != nil {
			return arithmetic(cfg, joined)
		}
		x = lowerAssignedElement(x)
		copy := *x
		eval := func(child syntax.ArithmExpr) (int, error) { return arithmetic(cfg, child) }
		if invalidWriteTarget(x) {
			return 0, invalidArithmeticWrite(x, eval)
		}
		if arithmeticWrite(x) {
			if p := arithmeticElement(x.X); p != nil {
				return updateIntegerElement(cfg, p, elementOperator(x), false, x.Y)
			}
		} else if deferredLeft(x) {
			b, err := arithmetic(cfg, x.Y)
			if err != nil {
				return 0, err
			}
			a, err := arithmetic(cfg, x.X)
			if err != nil {
				return 0, err
			}
			copy.X, copy.Y = literal(a), literal(b)
			return expand.Arithm(cfg, &copy)
		} else {
			a, err := arithmetic(cfg, x.X)
			if err != nil {
				return 0, err
			}
			switch x.Op.String() {
			case "&&":
				if a == 0 {
					skippedBases(cfg, x.Y)
					return 0, skippedConditional(x.Y)
				}
			case "||":
				if a != 0 {
					skippedBases(cfg, x.Y)
					return 1, skippedConditional(x.Y)
				}
			case "?":
				branches, ok := x.Y.(*syntax.BinaryArithm)
				if !ok {
					return 0, fmt.Errorf("expected conditional branches")
				}
				return conditionalValue(a != 0, branches, eval, func(expr syntax.ArithmExpr) error {
					skippedBases(cfg, expr)
					return skippedConditional(expr)
				})
			}
			copy.X = literal(a)
		}
		b, err := arithmetic(cfg, x.Y)
		if err != nil {
			return 0, err
		}
		copy.Y = literal(b)
		return expand.Arithm(cfg, &copy)
	}
	return expand.Arithm(cfg, expr)
}

// The parser uses Bash precedence. By default Zsh puts shifts and
// bitwise operators above exponentiation. Logical operators, conditional
// arms and parentheses already delimit these chains in both grammars.
func zshInfixRank(op string) int {
	switch op {
	case "<<", ">>":
		return 9
	case "&":
		return 8
	case "^":
		return 7
	case "|":
		return 6
	case "**":
		return 5
	case "*", "/", "%":
		return 4
	case "+", "-":
		return 3
	case "<", "<=", ">", ">=":
		return 2
	case "==", "!=":
		return 1
	}
	return 0
}

// Join two already ordered subtrees. Promote the weakest operator to
// the root, choosing the rightmost on ties except for right-associative
// power. Only copy changed paths, never rotate a shared function body.
func joinZshInfix(x *syntax.BinaryArithm, a, b syntax.ArithmExpr, depth int) (syntax.ArithmExpr, error) {
	if depth > 64 {
		return nil, errIndex
	}
	rank := zshInfixRank(x.Op.String())
	if rank != 0 {
		left, lok := a.(*syntax.BinaryArithm)
		right, rok := b.(*syntax.BinaryArithm)
		l, r := 0, 0
		if lok {
			l = zshInfixRank(left.Op.String())
		}
		if rok {
			r = zshInfixRank(right.Op.String())
		}
		if r > 0 && r < rank && (l == 0 || r < l || r == l && right.Op.String() != "**") {
			v, err := joinZshInfix(x, a, right.X, depth+1)
			if err != nil {
				return nil, err
			}
			y := *right
			y.X = v
			return &y, nil
		}
		if l > 0 && l < rank {
			v, err := joinZshInfix(x, left.Y, b, depth+1)
			if err != nil {
				return nil, err
			}
			y := *left
			y.Y = v
			return &y, nil
		}
	}
	if a == x.X && b == x.Y {
		return x, nil
	}
	y := *x
	y.X, y.Y = a, b
	return &y, nil
}

func (env wordEnv) cPrecedences() bool {
	if env.machine != nil {
		return env.machine.extra.cPrecedences
	}
	return env.opts.cPrecedences
}

func useCPrecedences(cfg *expand.Config) bool {
	env, ok := cfg.Env.(interface{ cPrecedences() bool })
	return ok && env.cPrecedences()
}

// Order the final expression after parameter expansion has supplied any
// additional operands. Keep words opaque unless a bound needs expansion.
func orderArithmetic(expr syntax.ArithmExpr, depth int, bounds *boundExpansion, cPrecedences bool) (syntax.ArithmExpr, error) {
	if depth > 64 {
		return nil, errIndex
	}
	child := func(e syntax.ArithmExpr) (syntax.ArithmExpr, error) {
		// Ordinary integer arithmetic permits long chains. Preserve the
		// existing depth budget for indices and read-only evaluators.
		if depth < 0 {
			return orderArithmetic(e, depth, bounds, cPrecedences)
		}
		return orderArithmetic(e, depth+1, bounds, cPrecedences)
	}
	switch x := expr.(type) {
	case *syntax.Word:
		if bounds == nil {
			return expr, nil
		}
		return bounds.operand(x, depth)
	case *syntax.ParenArithm:
		v, err := child(x.X)
		if err != nil || v == x.X {
			return expr, err
		}
		y := *x
		y.X = v
		return &y, nil
	case *syntax.UnaryArithm:
		v, err := child(x.X)
		if err != nil || v == x.X {
			return expr, err
		}
		y := *x
		y.X = v
		return &y, nil
	case *syntax.BinaryArithm:
		// A decimal exponent sign is part of the operand. Reconnect it
		// before moving shifts or bitwise operators across that token.
		if joined, ok := signedExponent(x); ok {
			return orderArithmetic(joined, depth, bounds, cPrecedences)
		}
		a, err := child(x.X)
		if err != nil {
			return nil, err
		}
		b, err := child(x.Y)
		if err != nil {
			return nil, err
		}
		// The parser already uses C_PRECEDENCES order. Keep any
		// changes to operands made during expansion.
		if cPrecedences {
			if a == x.X && b == x.Y {
				return x, nil
			}
			y := *x
			y.X, y.Y = a, b
			return &y, nil
		}
		return joinZshInfix(x, a, b, max(0, depth))
	}
	return nil, errIndex
}

// Visit operands in source order. Copy changed paths so a loop can
// expand the same parsed expression afresh on each iteration.
func mapArithmeticWords(expr syntax.ArithmExpr, visit func(*syntax.Word) (syntax.ArithmExpr, error)) (syntax.ArithmExpr, error) {
	switch x := expr.(type) {
	case *syntax.BinaryArithm:
		a, err := mapArithmeticWords(x.X, visit)
		if err != nil {
			return nil, err
		}
		b, err := mapArithmeticWords(x.Y, visit)
		if err != nil {
			return nil, err
		}
		if a != x.X || b != x.Y {
			v := *x
			v.X, v.Y = a, b
			return &v, nil
		}
	case *syntax.UnaryArithm:
		a, err := mapArithmeticWords(x.X, visit)
		if err != nil {
			return nil, err
		}
		if a != x.X {
			v := *x
			v.X = a
			return &v, nil
		}
	case *syntax.ParenArithm:
		a, err := mapArithmeticWords(x.X, visit)
		if err != nil {
			return nil, err
		}
		if a != x.X {
			v := *x
			v.X = a
			return &v, nil
		}
	case *syntax.Word:
		return visit(x)
	}
	return expr, nil
}

func nestedArithmeticText(cfg *expand.Config, expandText func(*expand.Config, syntax.ArithmExpr) (string, error), expr syntax.ArithmExpr) (syntax.ArithmExpr, error) {
	return mapArithmeticWords(expr, func(x *syntax.Word) (syntax.ArithmExpr, error) {
		return nestedArithmeticWord(cfg, expandText, x)
	})
}

func nestedArithmeticWord(cfg *expand.Config, expandText func(*expand.Config, syntax.ArithmExpr) (string, error), x *syntax.Word) (syntax.ArithmExpr, error) {
	var parts []syntax.WordPart
	for i, part := range x.Parts {
		if sub, ok := part.(*syntax.ArithmExp); ok {
			n, err := expandText(cfg, sub.X)
			if err != nil {
				return nil, err
			}
			if parts == nil {
				parts = append([]syntax.WordPart(nil), x.Parts...)
			}
			parts[i] = &syntax.Lit{Value: n}
		}
	}
	if parts != nil {
		return &syntax.Word{Parts: parts}, nil
	}
	return x, nil
}

func testFiles(a, op, b string) bool {
	f, e := os.Stat(a)
	g, h := os.Stat(b)
	if e != nil || h != nil {
		return false
	}
	if op == "-ef" {
		return os.SameFile(f, g)
	}
	if op == "-nt" {
		return f.ModTime().After(g.ModTime())
	}
	return f.ModTime().Before(g.ModTime())
}
