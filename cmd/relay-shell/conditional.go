package main

import (
	"errors"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

var (
	errConditionalColon  = errors.New("bad math expression: ':' expected")
	errConditionalTarget = errors.New("bad math expression: lvalue required")
)

func arithmeticDiagnostic(err error) bool {
	_, unknown := err.(unknownMathFunction)
	_, missing := err.(missingMathOperator)
	_, expansion := err.(mathExpansionError)
	return expansion || unknown || missing || err == errConditionalColon || err == errConditionalTarget
}

// mvdan requires a bare name before an assignment. Mask the operator
// with a same-width comma until its arithmetic operands can be verified.
type targetMasks map[int]syntax.ParseError

var assignmentOps = map[string]syntax.BinAritOperator{
	"=": syntax.Assgn, "+=": syntax.AddAssgn, "-=": syntax.SubAssgn,
	"*=": syntax.MulAssgn, "/=": syntax.QuoAssgn, "%=": syntax.RemAssgn,
	"&=": syntax.AndAssgn, "|=": syntax.OrAssgn, "^=": syntax.XorAssgn,
	"<<=": syntax.ShlAssgn, ">>=": syntax.ShrAssgn,
}

func (m targetMasks) mask(src string, err error, operators operatorMasks) bool {
	e, ok := err.(syntax.ParseError)
	if !ok {
		return false
	}
	op, ok := strings.CutSuffix(e.Text, " must follow a name")
	prefix := e.Text == "++ must be followed by a literal" || e.Text == "-- must be followed by a literal"
	if prefix {
		op = e.Text[:2]
	} else if !ok || assignmentOps[op] == 0 && op != "++" && op != "--" {
		return false
	}
	at := int(e.Pos.Offset())
	if _, found := m[at]; found || at >= len(src) {
		return false
	}
	// A Zsh-only compound operator was already replaced by "=  ".
	if !strings.HasPrefix(src[at:], op) && !(op == "=" && operators[at].op != "") {
		return false
	}
	if op == "++" || op == "--" {
		if prefix {
			if !strings.HasPrefix(strings.TrimLeft(src[at+2:], " \t\n"), "(") {
				return false
			}
		} else if !strings.HasSuffix(strings.TrimRight(src[:at], " \t\n"), ")") {
			return false
		}
	}
	m[at] = e
	return true
}

func (m targetMasks) apply(buf []byte) {
	for at, e := range m {
		if strings.HasPrefix(e.Text, "++ ") || strings.HasPrefix(e.Text, "-- ") {
			copy(buf[at:], "  ")
			continue
		}
		width := len(strings.TrimSuffix(e.Text, " must follow a name"))
		copy(buf[at:], ","+strings.Repeat(" ", width-1))
	}
}

var assignmentValues = map[syntax.BinAritOperator]syntax.BinAritOperator{
	syntax.Assgn: syntax.Comma, syntax.AddAssgn: syntax.Add, syntax.SubAssgn: syntax.Sub,
	syntax.MulAssgn: syntax.Mul, syntax.QuoAssgn: syntax.Quo, syntax.RemAssgn: syntax.Rem,
	syntax.AndAssgn: syntax.And, syntax.OrAssgn: syntax.Or, syntax.XorAssgn: syntax.Xor,
	syntax.ShlAssgn: syntax.Shl, syntax.ShrAssgn: syntax.Shr,
}

// A parenthesized assignment carries both the destination and the
// value of the completed write. In (v=4) += (v=5) the left operand
// is 4 even though a later read of v would give 5. Use the inner
// expression exactly once and only copy a plain destination name.
func (m operatorMasks) assignedTarget(x *syntax.BinaryArithm, inner *syntax.BinaryArithm) {
	w, ok := inner.X.(*syntax.Word)
	if !ok || !syntax.ValidName(w.Lit()) || !arithmeticWrite(inner) || m[int(inner.OpPos.Offset())].op == "^^=" {
		return
	}
	at := int(x.OpPos.Offset())
	if m[at].op == "^^=" {
		return // XOR returns a value without writing the destination.
	}
	op := assignmentValueOp(x, m[at].op)
	delete(m, at)
	result := &syntax.BinaryArithm{Op: op, OpPos: x.OpPos, X: x.X, Y: groupedArithmetic(x.Y)}
	x.Op, x.X, x.Y = syntax.Assgn, w, groupedArithmetic(result)
}

// Grouped increments need a real arithmetic group at the original
// source position. Keep the enclosing span for let and child shells.
func (m targetMasks) restoreCounters(node syntax.Node, src string) {
	var groups []*syntax.ParenArithm
	syntax.Walk(node, func(n syntax.Node) bool {
		if g, ok := n.(*syntax.ParenArithm); ok {
			groups = append(groups, g)
		}
		return true
	})
	for i := len(groups) - 1; i >= 0; i-- {
		g := groups[i]
		start, end := int(g.Lparen.Offset()), int(g.Rparen.Offset())+1
		if end > len(src) || start >= end {
			continue
		}
		post := len(src) - len(strings.TrimLeft(src[end:], " \t\n"))
		pre := len(strings.TrimRight(src[:start], " \t\n")) - 2
		for _, at := range []int{post, pre} {
			e, ok := m[at]
			if !ok || !(strings.HasPrefix(e.Text, "++ ") || strings.HasPrefix(e.Text, "-- ")) ||
				(at == post) != strings.HasSuffix(e.Text, " must follow a name") {
				continue
			}
			x := &syntax.UnaryArithm{Op: syntax.Inc, OpPos: e.Pos, Post: at == post}
			if e.Text[:2] == "--" {
				x.Op = syntax.Dec
			}
			if w := counterWord(g.X); w != nil {
				x.X = w
			} else {
				inner := *g
				x.X = &inner
			}
			g.X = x
			if x.Post {
				g.Rparen = syntax.NewPos(e.Pos.Offset()+1, e.Pos.Line(), e.Pos.Col()+1)
			} else {
				g.Lparen = e.Pos
			}
			delete(m, at)
		}
	}
}

func ungroupCounter(expr syntax.ArithmExpr) syntax.ArithmExpr {
	for {
		g, ok := expr.(*syntax.ParenArithm)
		if !ok {
			return expr
		}
		expr = g.X
	}
}

func counterWord(expr syntax.ArithmExpr) *syntax.Word {
	w, ok := ungroupCounter(expr).(*syntax.Word)
	if !ok {
		return nil
	}
	p := arithmeticElement(w)
	if syntax.ValidName(w.Lit()) || p != nil && p.Short && p.Dollar == p.Param.ValuePos {
		return w
	}
	return nil
}

func counterAssignment(x *syntax.UnaryArithm) *syntax.Word {
	if write, ok := ungroupCounter(x.X).(*syntax.BinaryArithm); ok && arithmeticWrite(write) {
		if w := counterWord(write.X); w != nil {
			return w
		}
		return assignedElement(write.X)
	}
	return nil
}

func (m targetMasks) restore(node syntax.Node, operators operatorMasks, src string) {
	m.restoreCounters(node, src)
	if len(m) == 0 {
		return
	}
	// Restore inner commas first so a chain like (a) = (b) = 1 can
	// attach its last assignment to the right of the preceding write.
	var pending []*syntax.BinaryArithm
	syntax.Walk(node, func(n syntax.Node) bool {
		if x, ok := n.(*syntax.BinaryArithm); ok && x.Op == syntax.Comma {
			if _, masked := m[int(x.OpPos.Offset())]; masked {
				pending = append(pending, x)
			}
		}
		return true
	})
	for i := len(pending) - 1; i >= 0; i-- {
		x := pending[i]
		at := int(x.OpPos.Offset())
		slot := &x.X
		for {
			b, ok := (*slot).(*syntax.BinaryArithm)
			if !ok || b.Op != syntax.Comma && !arithmeticWrite(b) {
				break
			}
			slot = &b.Y
		}
		lhs := *slot
		for {
			group, ok := lhs.(*syntax.ParenArithm)
			if !ok {
				break
			}
			lhs = group.X
		}
		op := assignmentOps[strings.TrimSuffix(m[at].Text, " must follow a name")]
		write := syntax.BinaryArithm{Op: op, OpPos: x.OpPos, X: *slot, Y: x.Y}
		// A grouped scalar or bare indexed element is still writable.
		// Never derive a destination name from expanded text.
		switch value := lhs.(type) {
		case *syntax.Word:
			p := arithmeticElement(value)
			switch {
			case syntax.ValidName(value.Lit()), p != nil && p.Short && p.Dollar == p.Param.ValuePos:
				write.X = value
			case value.Lit() == "":
				continue
			default:
				write.X = groupedArithmetic(value)
			}
		case *syntax.BinaryArithm:
			operators.assignedTarget(&write, value)
		}
		if slot == &x.X {
			*x = write
		} else {
			*slot = &write
			*x = *x.X.(*syntax.BinaryArithm)
		}
		delete(m, at)
	}
}

func assignmentValueOp(x *syntax.BinaryArithm, op string) syntax.BinAritOperator {
	switch op {
	case "&&=":
		return syntax.AndArit
	case "||=":
		return syntax.OrArit
	case "**=":
		return syntax.Pow
	}
	return assignmentValues[x.Op]
}

// A completed indexed write carries its destination through a group.
// Resolve it again only for the final store. Keep the original subscript
// in the tree once so explicit expansions run just once, even in children.
func assignedElement(expr syntax.ArithmExpr) *syntax.Word {
	for {
		x, ok := ungroupCounter(expr).(*syntax.BinaryArithm)
		if !ok || !arithmeticWrite(x) {
			return nil
		}
		if w, ok := x.X.(*syntax.Word); ok {
			if p := arithmeticElement(w); p != nil && p.Short && p.Dollar == p.Param.ValuePos {
				return w
			}
			return nil
		}
		expr = x.X
	}
}

// Lower (a[i++]=4) += n after word expansion. The addition uses 4,
// not the old value at the second index.
func lowerAssignedElement(x *syntax.BinaryArithm) *syntax.BinaryArithm {
	if _, grouped := x.X.(*syntax.ParenArithm); grouped && arithmeticWrite(x) {
		if w := assignedElement(x.X); w != nil {
			op := assignmentValueOp(x, elementOperator(x))
			value := &syntax.BinaryArithm{Op: op, OpPos: x.OpPos, X: x.X, Y: x.Y}
			return &syntax.BinaryArithm{Op: syntax.Assgn, OpPos: x.OpPos, X: w, Y: value}
		}
	}
	return x
}

func invalidWriteTarget(x *syntax.BinaryArithm) bool {
	_, word := x.X.(*syntax.Word)
	return !word && arithmeticWrite(x) && assignedElement(x.X) == nil
}

// Both operands are evaluated before Zsh diagnoses the invalid target.
func invalidArithmeticWrite[T any](x *syntax.BinaryArithm, eval func(syntax.ArithmExpr) (T, error)) error {
	if _, err := eval(x.X); err != nil {
		return err
	}
	if _, err := eval(x.Y); err != nil {
		return err
	}
	return errConditionalTarget
}

// The middle arm ends before an unparenthesized assignment or comma.
// Only completed operations ahead of that delimiter have taken effect.
func conditionalPrefix(expr syntax.ArithmExpr) (syntax.ArithmExpr, bool) {
	bad := false
	for {
		x, ok := expr.(*syntax.BinaryArithm)
		if !ok || x.Op != syntax.Comma && !arithmeticWrite(x) {
			return expr, bad
		}
		bad = true
		expr = x.X
	}
}

// Short-circuiting suppresses evaluation, but not syntax errors.
func skippedConditional(expr syntax.ArithmExpr) error {
	var err error
	syntax.Walk(expr, func(n syntax.Node) bool {
		if err != nil {
			return false
		}
		switch x := n.(type) {
		case *syntax.Word:
			err = rejectedGroup(x)
			return false
		case *syntax.UnaryArithm:
			if _, grouped := x.X.(*syntax.ParenArithm); grouped && arithmeticWrite(x) && counterAssignment(x) == nil {
				err = errConditionalTarget
			}
		case *syntax.BinaryArithm:
			if x.Op == syntax.TernColon {
				if _, bad := conditionalPrefix(x.X); bad {
					err = errConditionalColon
				}
			} else if invalidWriteTarget(x) {
				err = errConditionalTarget
			}
		}
		return err == nil
	})
	return err
}

func conditionalValue[T any](test bool, arms *syntax.BinaryArithm, eval func(syntax.ArithmExpr) (T, error), skip func(syntax.ArithmExpr) error) (T, error) {
	var zero T
	if prefix, bad := conditionalPrefix(arms.X); bad {
		if test {
			if _, bare := prefix.(*syntax.Word); !bare {
				if _, err := eval(prefix); err != nil {
					return zero, err
				}
			}
		}
		return zero, errConditionalColon
	}
	if test {
		v, err := eval(arms.X)
		if err != nil {
			return zero, err
		}
		return v, skip(arms.Y)
	}
	if err := skip(arms.X); err != nil {
		return zero, err
	}
	return eval(arms.Y)
}

// Use a same-width placeholder with the precedence of the original
// operator. Only accept it on a matching arithmetic node.
type operatorMask struct {
	original syntax.ParseError
	op       string
}
type operatorMasks map[int]operatorMask

func (m operatorMasks) mask(src string, err error) bool {
	e, ok := err.(syntax.ParseError)
	if !ok {
		return false
	}
	at := int(e.Pos.Offset())
	if _, found := m[at]; found || at >= len(src) {
		return false
	}
	// Defer trailing operators until parameter expansion. Match the
	// operand's exact end on restore, retaining the operator position
	// separately for whitespace and adjacent operator diagnostics.
	token, ok := strings.CutSuffix(e.Text, " must be followed by an expression")
	counter := at+1 < len(src) && (src[at] == '+' || src[at] == '-') && src[at] == src[at+1] &&
		e.Text == src[at:at+2]+" must follow a name"
	if counter {
		token = src[at : at+1]
	}
	if counter || ok && arithmeticSuffix(token) && strings.HasPrefix(src[at:], token) &&
		strings.HasPrefix(strings.TrimLeft(src[at+len(token):], " \t"), ")") {
		before := strings.TrimRight(src[:at], " \t")
		end := len(before)
		if end == 0 || m[end].op != "" {
			return false
		}
		// A counter can split only after an explicit parameter. For
		// other operands defer only a genuine missing right operand.
		if counter && before[end-1] != '}' && before[end-1] != ']' {
			dollar := strings.LastIndexByte(before, '$')
			if dollar < 0 || !syntax.ValidName(before[dollar+1:]) {
				return false
			}
		}
		m[end] = operatorMask{e, token}
		return true
	}
	if !ok {
		return false
	}
	switch token {
	case "^", "&&", "||", "**":
	default:
		return false
	}
	op := token + "="
	if token == "^" {
		op = "^^="
	}
	if !strings.HasPrefix(src[at:], op) {
		// ^^ shares the precedence of ||.
		if token != "^" || !strings.HasPrefix(src[at:], "^^") {
			return false
		}
		op = "^^"
	}
	m[at] = operatorMask{e, op}
	return true
}

func (m operatorMasks) apply(buf []byte) {
	for at, mask := range m {
		if arithmeticSuffix(mask.op) {
			pos := mask.original.Pos.Offset()
			for i := range mask.op {
				buf[int(pos)+i] = ' '
			}
		} else if mask.op == "^^" {
			copy(buf[at:], "||")
		} else {
			copy(buf[at:], "=  ")
		}
	}
}

func groupedArithmetic(expr syntax.ArithmExpr) *syntax.ParenArithm {
	end := expr.End()
	last := syntax.NewPos(end.Offset()-1, end.Line(), end.Col()-1)
	return &syntax.ParenArithm{Lparen: expr.Pos(), Rparen: last, X: expr}
}

// Lower a ^^ b to ((a) && 1) != ((b) && 1). Both sides run once,
// including counter updates. && uses Zsh's integer truth conversion
// for fractions. Explicit parentheses preserve grouping in child shells.
func xorOperand(expr syntax.ArithmExpr) *syntax.ParenArithm {
	inner := groupedArithmetic(expr)
	start, last, end := inner.Lparen, inner.Rparen, expr.End()
	one := &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{ValuePos: last, ValueEnd: end, Value: "1"}}}
	truth := &syntax.BinaryArithm{Op: syntax.AndArit, OpPos: last, X: inner, Y: one}
	return &syntax.ParenArithm{Lparen: start, Rparen: last, X: truth}
}

func lowerXOR(x *syntax.BinaryArithm) {
	// A bare variable is read after the right operand, as in other
	// non-short-circuit operators. Keep the original source span.
	a, b := xorOperand(x.X), xorOperand(x.Y)
	x.Op = syntax.Neq
	if deferredLeft(x) {
		a.X, b.X = b.X, a.X
	}
	x.X, x.Y = a, b
}

// Keep indexed writes as a single operation. The upstream AST only
// has &=, |= and *=. Mark their doubled forms with an RHS group whose
// opening position coincides with the operator, impossible in source.
// The marker survives copies made during arithmetic expansion.
func elementOperator(x *syntax.BinaryArithm) string {
	op := x.Op.String()
	if g, ok := x.Y.(*syntax.ParenArithm); ok && g.Lparen == x.OpPos && x.OpPos.IsValid() {
		switch x.Op {
		case syntax.AndAssgn, syntax.OrAssgn, syntax.MulAssgn:
			return op[:1] + op
		}
	}
	return op
}

// Keep the missing operand at the end of the arithmetic input. The
// field pass rebuilds precedence before evaluation, so j=4+ fails
// before the store but j=3,4+ retains the first assignment.
func (m operatorMasks) restoreEnd(expr *syntax.ArithmExpr, close syntax.Pos, src string) {
	if *expr == nil {
		return
	}
	at := int((*expr).End().Offset())
	mask, ok := m[at]
	if !ok || !strings.HasSuffix(mask.original.Text, " must be followed by an expression") {
		return
	}
	op, ok := suffixOperators[mask.op]
	if !ok {
		return
	}
	pos := mask.original.Pos
	width := uint(len(mask.op))
	end := syntax.NewPos(pos.Offset()+width, pos.Line(), pos.Col()+width)
	// Inside a group the error begins at the closing parenthesis.
	// Keep the excerpt out of the parsed expression and retain its
	// position so later expansions can be displayed without re-reading.
	marker := &syntax.Lit{ValuePos: end, ValueEnd: end}
	if close.IsValid() {
		if int(close.Offset()) >= len(src) || src[close.Offset()] != ')' {
			return
		}
		marker.ValuePos, marker.ValueEnd = close, close
		marker.Value = src[close.Offset():]
	}
	missing := &syntax.Word{Parts: []syntax.WordPart{marker}}
	*expr = &syntax.BinaryArithm{Op: op, OpPos: pos, X: *expr, Y: missing}
	delete(m, at)
}

func (m operatorMasks) restore(node syntax.Node, src string) {
	// Only arithmetic commands and expansions own these delimiters.
	// Do not descend into subscripts or reinterpret another word.
	syntax.Walk(node, func(n syntax.Node) bool {
		var expr syntax.ArithmExpr
		var right uint
		switch x := n.(type) {
		case *syntax.ArithmExp:
			expr, right = x.X, x.Right.Offset()
		case *syntax.ArithmCmd:
			expr, right = x.X, x.Right.Offset()
		}
		if expr != nil && int(right) <= len(src) {
			syntax.Walk(expr, func(part syntax.Node) bool {
				switch x := part.(type) {
				case *syntax.Word:
					return false
				case *syntax.ParenArithm:
					m.restoreEnd(&x.X, x.Rparen, src[:right])
				}
				return len(m) > 0
			})
		}
		return len(m) > 0
	})
	syntax.Walk(node, func(n syntax.Node) bool {
		if w, ok := n.(*syntax.Word); ok && len(w.Parts) == 1 {
			if p, ok := w.Parts[0].(*syntax.ParamExp); ok && p.Param != nil && p.Dollar != p.Param.ValuePos {
				at := int(p.End().Offset())
				if mask := m[at]; arithmeticSuffix(mask.op) {
					_, scalar := numericName(w)
					if scalar || arithmeticElement(w) != nil {
						pos := mask.original.Pos
						width := uint(len(mask.op))
						end := syntax.NewPos(pos.Offset()+width, pos.Line(), pos.Col()+width)
						w.Parts = append(w.Parts, &syntax.Lit{ValuePos: pos, ValueEnd: end, Value: mask.op})
						delete(m, at)
					}
				}
			}
			return true
		}
		x, ok := n.(*syntax.BinaryArithm)
		if !ok {
			return true
		}
		// Indexed logical assignments associate to the left. Rotate
		// a[i++] ||= w += n into (a[i++] ||= w) += n. Leave an
		// explicitly grouped RHS alone. The walk restores each mask
		// at the operator's original location.
		for x.Op == syntax.Assgn {
			op := m[int(x.OpPos.Offset())].op
			if op != "&&=" && op != "||=" {
				break
			}
			rhs, ok := x.Y.(*syntax.BinaryArithm)
			if !ok || !arithmeticWrite(rhs) || assignedElement(x) == nil {
				break
			}
			first := *x
			first.Y = rhs.X
			*x = *rhs
			x.X = groupedArithmetic(&first)
		}
		at := int(x.OpPos.Offset())
		mask, masked := m[at]
		if mask.op == "^^" && x.Op == syntax.OrArit {
			lowerXOR(x)
			delete(m, at)
			return true
		}
		if !arithmeticWrite(x) {
			return true
		}
		rhs, chain := x.Y.(*syntax.BinaryArithm)
		chain = chain && arithmeticWrite(rhs)
		if !masked {
			// A nested logical assignment may become a comma expression.
			if chain {
				switch m[int(rhs.OpPos.Offset())].op {
				case "&&=", "||=":
					x.Y = groupedArithmetic(rhs)
				}
			}
			return true
		}
		if invalidWriteTarget(x) {
			// A bad destination still short-circuits logical operands. ^^=
			// never writes, so it needs no destination at all.
			switch mask.op {
			case "^^=":
				lowerXOR(x)
			case "&&=", "||=":
				op := syntax.AndArit
				if mask.op == "||=" {
					op = syntax.OrArit
				}
				start := x.X.Pos()
				zero := &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{ValuePos: start, ValueEnd: x.X.End(), Value: "0"}}}
				x.Y = &syntax.BinaryArithm{Op: op, OpPos: x.OpPos, X: x.X, Y: groupedArithmetic(x.Y)}
				x.X = groupedArithmetic(zero)
			case "**=":
			default:
				return true
			}
			delete(m, at)
			return true
		}
		if x.Op == syntax.Assgn && assignedElement(x) != nil {
			if mask.op == "^^=" {
				lowerXOR(x)
			} else {
				x.Op = assignmentOps[mask.op[1:]]
				g := groupedArithmetic(x.Y)
				g.Lparen = x.OpPos
				x.Y = g
			}
			delete(m, at)
			return true
		}
		// Never duplicate evaluation of a subscript or an expansion.
		lhs, ok := x.X.(*syntax.Word)
		if !ok || x.Op != syntax.Assgn || !namePattern.MatchString(lhs.Lit()) {
			return true
		}
		switch mask.op {
		case "^^=":
			// Zsh returns the logical XOR without writing it back.
			lowerXOR(x)
		case "&&=", "||=", "**=":
			op := syntax.Pow
			if mask.op == "&&=" {
				op = syntax.AndArit
			}
			if mask.op == "||=" {
				op = syntax.OrArit
			}
			// A logical assignment completes before the next write.
			// Carry its value forward, even if the next operand changes
			// the same variable. A fresh read of lhs would see that change.
			var left syntax.ArithmExpr = lhs
			for chain && op != syntax.Pow {
				w := counterWord(rhs.X)
				if w == nil {
					return true
				}
				first := *x
				first.Y = &syntax.BinaryArithm{Op: op, OpPos: x.OpPos, X: left, Y: w}
				left = groupedArithmetic(&first)
				delete(m, at)
				at = int(rhs.OpPos.Offset())
				*x = syntax.BinaryArithm{Op: syntax.Assgn, OpPos: rhs.OpPos, X: lhs, Y: rhs.Y}
				next := m[at].op
				if next == "^^=" {
					x.X = left
					lowerXOR(x)
					delete(m, at)
					return true
				}
				op = assignmentValueOp(rhs, next)
				rhs, chain = x.Y.(*syntax.BinaryArithm)
				chain = chain && arithmeticWrite(rhs) && (next == "||=" || next == "&&=")
			}
			x.Y = &syntax.BinaryArithm{Op: op, OpPos: x.OpPos, X: left, Y: groupedArithmetic(x.Y)}
		default:
			return true
		}
		delete(m, at)
		return true
	})
	// Give explicit fields first chance to consume a root suffix.
	if len(m) > 0 {
		syntax.Walk(node, func(n syntax.Node) bool {
			switch x := n.(type) {
			case *syntax.ArithmExp:
				m.restoreEnd(&x.X, syntax.Pos{}, "")
			case *syntax.ArithmCmd:
				m.restoreEnd(&x.X, syntax.Pos{}, "")
			}
			return len(m) > 0
		})
	}
}

func parseZshArithmetic(src string, assignments bool) (syntax.ArithmExpr, error) {
	expr, err := syntax.NewParser().Arithmetic(strings.NewReader(src))
	if err == nil || !strings.Contains(src, "^^") && !strings.Contains(src, "=") && !strings.Contains(src, "++") && !strings.Contains(src, "--") {
		return expr, err
	}
	masks := operatorMasks{}
	targets := targetMasks{}
	for len(masks)+len(targets) < 128 && (masks.mask(src, err) || assignments && targets.mask(src, err, masks)) {
		if !assignments && masks[int(err.(syntax.ParseError).Pos.Offset())].op != "^^" {
			return nil, err
		}
		buf := []byte(src)
		masks.apply(buf)
		targets.apply(buf)
		expr, err = syntax.NewParser().Arithmetic(strings.NewReader(string(buf)))
	}
	if err == nil && expr != nil {
		if len(targets) > 0 {
			targets.restore(expr, masks, src)
		}
		for _, original := range targets {
			return nil, original
		}
		if len(masks) > 0 {
			masks.restore(expr, src)
		}
		for _, mask := range masks {
			return nil, mask.original
		}
	}
	return expr, err
}
