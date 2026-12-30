package main

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// Keep integer subexpressions integral until their first mixed operation.
// Variables are numeric data only. Never parse their contents as expressions.
type formatValue struct {
	i    int
	f    float64
	real bool
}

func (n formatValue) number() float64 {
	if n.real {
		return n.f
	}
	return float64(n.i)
}

func (m *machine) formatExpression(s string) (float64, error) {
	if len(s) > 4096 || strings.Trim(s, "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ_#+-*/%.() \t") != "" {
		return 0, errInteger
	}
	expr, err := syntax.NewParser().Arithmetic(strings.NewReader(s))
	if err != nil || expr == nil || int(expr.End().Offset()) != len(s) {
		return 0, errInteger
	}
	n, err := m.formatNode(expr, 0)
	return n.number(), err
}
func (m *machine) formatNode(expr syntax.ArithmExpr, depth int) (formatValue, error) {
	var zero formatValue
	if depth > 64 {
		return zero, errInteger
	}
	child := func(x syntax.ArithmExpr) (formatValue, error) { return m.formatNode(x, depth+1) }
	switch x := expr.(type) {
	case *syntax.Word:
		s := x.Lit()
		if namePattern.MatchString(s) {
			v, ok := m.lookupVar(s)
			if !ok {
				if m.nounset {
					return zero, errInteger
				}
				return zero, nil
			}
			s = v
		}
		if n, e := integerNumber(s); e == nil {
			return formatValue{i: n}, nil
		}
		if f, e := strconv.ParseFloat(s, 64); e == nil {
			return formatValue{f: f, real: true}, nil
		}
	case *syntax.ParenArithm:
		return child(x.X)
	case *syntax.UnaryArithm:
		n, e := child(x.X)
		if e != nil {
			return zero, e
		}
		switch x.Op.String() {
		case "+":
			return n, nil
		case "-":
			n.i, n.f = -n.i, -n.f
			return n, nil
		}
	case *syntax.BinaryArithm:
		a, e := child(x.X)
		if e != nil {
			return zero, e
		}
		b, e := child(x.Y)
		if e != nil {
			return zero, e
		}
		op := x.Op.String()
		if !a.real && !b.real {
			switch op {
			case "+":
				return formatValue{i: a.i + b.i}, nil
			case "-":
				return formatValue{i: a.i - b.i}, nil
			case "*":
				return formatValue{i: a.i * b.i}, nil
			case "/", "%":
				if b.i == 0 {
					return zero, fmt.Errorf("division by zero")
				}
				if op == "/" {
					return formatValue{i: a.i / b.i}, nil
				}
				return formatValue{i: a.i % b.i}, nil
			}
		}
		l, r := a.number(), b.number()
		var v float64
		switch op {
		case "+":
			v = l + r
		case "-":
			v = l - r
		case "*":
			v = l * r
		case "/":
			v = l / r
		case "%":
			v = math.Mod(l, r)
		case "**":
			v = math.Pow(l, r)
		default:
			return zero, errInteger
		}
		return formatValue{f: v, real: true}, nil
	}
	return zero, errInteger
}
