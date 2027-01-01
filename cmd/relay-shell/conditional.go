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

func conditionalError(err error) bool {
	return err == errConditionalColon || err == errConditionalTarget
}

// In Zsh an assignment after the false arm applies to the result of
// the conditional. mvdan rejects that target at parse time. Use a comma
// of the same width, then verify the target and restore precedence before
// executing anything. No operands are reparsed as shell input.
type conditionalMasks map[int]syntax.ParseError

func (m conditionalMasks) mask(src string, err error) bool {
	e, ok := err.(syntax.ParseError)
	if !ok {
		return false
	}
	op, ok := strings.CutSuffix(e.Text, " must follow a name")
	if !ok || !strings.HasSuffix(op, "=") {
		return false
	}
	at := int(e.Pos.Offset())
	if _, found := m[at]; found || at >= len(src) || !strings.HasPrefix(src[at:], op) || !strings.Contains(src[:at], "?") {
		return false
	}
	m[at] = e
	return true
}

func (m conditionalMasks) apply(buf []byte) {
	for at, e := range m {
		width := len(strings.TrimSuffix(e.Text, " must follow a name"))
		copy(buf[at:], ","+strings.Repeat(" ", width-1))
	}
}

func (m conditionalMasks) restore(node syntax.Node) {
	syntax.Walk(node, func(n syntax.Node) bool {
		x, ok := n.(*syntax.BinaryArithm)
		if !ok || x.Op != syntax.Comma {
			return true
		}
		at := int(x.OpPos.Offset())
		if _, ok := m[at]; !ok {
			return true
		}
		// A comma binds more loosely than the preceding assignments and is
		// left associative. Keep all those operations outside the invalid write.
		slot := &x.X
		for {
			b, ok := (*slot).(*syntax.BinaryArithm)
			if !ok {
				return true
			}
			if b.Op == syntax.TernQuest {
				break
			}
			if b.Op != syntax.Comma && !arithmeticWrite(b) {
				return true
			}
			slot = &b.Y
		}
		write := &syntax.BinaryArithm{Op: syntax.Assgn, OpPos: x.OpPos, X: *slot, Y: x.Y}
		*slot = write
		*x = *x.X.(*syntax.BinaryArithm)
		delete(m, at)
		return true
	})
}

func conditionalTarget(x *syntax.BinaryArithm) bool {
	lhs, ok := x.X.(*syntax.BinaryArithm)
	return ok && x.Op == syntax.Assgn && lhs.Op == syntax.TernQuest
}

// Both operands are evaluated before Zsh diagnoses the invalid target.
func invalidConditionalWrite[T any](x *syntax.BinaryArithm, eval func(syntax.ArithmExpr) (T, error)) error {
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
			return false
		case *syntax.BinaryArithm:
			if x.Op == syntax.TernColon {
				if _, bad := conditionalPrefix(x.X); bad {
					err = errConditionalColon
				}
			} else if conditionalTarget(x) {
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
	token, ok := strings.CutSuffix(e.Text, " must be followed by an expression")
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
		if mask.op == "^^" {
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

func (m operatorMasks) restore(node syntax.Node) {
	syntax.Walk(node, func(n syntax.Node) bool {
		x, ok := n.(*syntax.BinaryArithm)
		if !ok {
			return true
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
			if chain && op != syntax.Pow {
				// In v ||= w += n, Zsh writes v ||= w first. The
				// following += applies to v, including after a short circuit.
				w, ok := rhs.X.(*syntax.Word)
				if !ok || !namePattern.MatchString(w.Lit()) {
					return true
				}
				first, next := *x, *rhs
				first.Y = &syntax.BinaryArithm{Op: op, OpPos: x.OpPos, X: lhs, Y: w}
				next.X = lhs
				x.Op, x.X, x.Y = syntax.Comma, groupedArithmetic(&first), groupedArithmetic(&next)
			} else {
				x.Y = &syntax.BinaryArithm{Op: op, OpPos: x.OpPos, X: lhs, Y: groupedArithmetic(x.Y)}
			}
		default:
			return true
		}
		delete(m, at)
		return true
	})
}

func parseZshArithmetic(src string, assignments bool) (syntax.ArithmExpr, error) {
	expr, err := syntax.NewParser().Arithmetic(strings.NewReader(src))
	if err == nil || !strings.Contains(src, "^^") && !strings.Contains(src, "=") {
		return expr, err
	}
	masks := operatorMasks{}
	for len(masks) < 128 && masks.mask(src, err) {
		if !assignments && masks[int(err.(syntax.ParseError).Pos.Offset())].op != "^^" {
			return nil, err
		}
		buf := []byte(src)
		masks.apply(buf)
		expr, err = syntax.NewParser().Arithmetic(strings.NewReader(string(buf)))
	}
	if err == nil && expr != nil {
		masks.restore(expr)
		for _, mask := range masks {
			return nil, mask.original
		}
	}
	return expr, err
}
