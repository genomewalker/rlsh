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
