package main

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// Keep integer subexpressions integral until their first mixed operation.
// The format evaluator accepts numeric data only.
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
	expr, err := parseZshArithmetic(s, false)
	if err != nil || expr == nil || int(expr.End().Offset()) != len(s) {
		return 0, errInteger
	}
	n, err := (numericEvaluator{machine: m}).formatNode(expr, 0)
	return n.number(), err
}

var errBadFloatConstant = fmt.Errorf("bad floating point constant")
var errDivisionByZero = fmt.Errorf("division by zero")

func (m numericEvaluator) formatNode(expr syntax.ArithmExpr, depth int) (formatValue, error) {
	var zero formatValue
	if depth > 64 {
		return zero, errInteger
	}
	// Writable expressions have already been ordered by prepareArithmetic.
	if depth == 0 && !m.writable {
		var err error
		expr, err = orderArithmetic(expr, 0, nil, m.extra.cPrecedences)
		if err != nil {
			return zero, errInteger
		}
	}
	child := func(x syntax.ArithmExpr) (formatValue, error) { return m.formatNode(x, depth+1) }
	if arithmeticWrite(expr) {
		if !m.writable {
			return zero, errInteger
		}
		if x, ok := expr.(*syntax.BinaryArithm); ok {
			if invalidWriteTarget(x) {
				return zero, invalidArithmeticWrite(x, child)
			}
			expr = lowerAssignedElement(x)
		}
		if x, ok := expr.(*syntax.UnaryArithm); ok {
			if _, grouped := x.X.(*syntax.ParenArithm); grouped {
				return m.elementEnv().assignedCounter(x, child)
			}
		}
		return m.numericWrite(expr, depth)
	}
	switch x := expr.(type) {
	case *syntax.Word:
		s, display := numericName(x)
		if err := rejectedGroup(x); err != nil {
			return zero, err
		}
		if err := mathCallError(s); err != nil {
			return zero, err
		}
		if p := arithmeticElement(x); p != nil {
			if !m.writable {
				return zero, errInteger
			}
			env := m.elementEnv()
			if m.numericSubscript(p) {
				if err := env.readNumericIndex(p); err != nil {
					return zero, err
				}
				return child(mathLiteral(p.Param.Value))
			}
			cfg := &expand.Config{Env: env, NoUnset: m.nounset}
			if env.Get(p.Param.Value).Kind == expand.Associative {
				if w, ok := p.Index.(*syntax.Word); !ok || w.Lit() == "" || wholeArrayIndex(w) {
					return zero, errIndex
				}
			} else {
				var err error
				p, err = env.resolvedElement(p)
				if err != nil {
					return zero, err
				}
				if _, err = indexNumber(cfg, p.Index, 0); err != nil {
					return zero, err
				}
			}
			vals, _, _, err := arrayParam(cfg, p, nil, false, false, nil)
			if err != nil || len(vals) == 0 {
				return zero, err
			}
			s = vals[0]
			if s == "." {
				return zero, errBadFloatConstant
			}
			if s == "" {
				return zero, nil
			}
		}
		if namePattern.MatchString(s) {
			v, ok := m.lookupVar(s)
			if !ok {
				if m.nounset {
					return zero, unsetParameter(s)
				}
				return zero, nil
			}
			if display {
				v = m.displayScalar(s, v)
			} else if m.writable && x.Lit() != "" {
				// Bare names are read only when consumed. Reduce numeric
				// fields as one operand, isolated from the outer operators.
				// The inner evaluator cannot write or follow variable names.
				if v == "" {
					return zero, nil
				}
				if err := mathCallError(v); err != nil {
					return zero, err
				}
				if storedMathFields(v) {
					return storedNumber(v, depth)
				}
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
		case "~":
			return formatValue{i: ^n.integer()}, nil
		case "!":
			return numericTruth(n.number() == 0), nil
		case "+":
			return n, nil
		case "-":
			n.i, n.f = -n.i, -n.f
			return n, nil
		}
	case *syntax.BinaryArithm:
		if f, ok := signedExponent(x); ok {
			return child(f)
		}
		if m.writable && deferredLeft(x) {
			b, err := child(x.Y)
			if err != nil {
				return zero, err
			}
			a, err := child(x.X)
			if err != nil {
				return zero, err
			}
			return numericBinary(x.Op.String(), a, b)
		}
		a, e := child(x.X)
		if e != nil {
			return zero, e
		}
		op := x.Op.String()
		switch op {
		case "&&":
			if int(a.number()) == 0 {
				return zero, skippedConditional(x.Y)
			}
		case "||":
			if int(a.number()) != 0 {
				return formatValue{i: 1}, skippedConditional(x.Y)
			}
		case "?":
			arms, ok := x.Y.(*syntax.BinaryArithm)
			if !ok {
				return zero, errInteger
			}
			return conditionalValue(a.number() != 0, arms, child, skippedConditional)
		case ",":
			return child(x.Y)
		}
		b, e := child(x.Y)
		if e != nil {
			return zero, e
		}
		return numericBinary(op, a, b)
	}
	return zero, errInteger
}
func numericTruth(v bool) formatValue {
	if v {
		return formatValue{i: 1}
	}
	return formatValue{}
}
func (n formatValue) integer() int {
	if n.real {
		return int(n.f)
	}
	return n.i
}

func numericBinary(op string, a, b formatValue) (formatValue, error) {
	var zero formatValue

	switch op {
	case "&":
		return formatValue{i: a.integer() & b.integer()}, nil
	case "|":
		return formatValue{i: a.integer() | b.integer()}, nil
	case "^":
		return formatValue{i: a.integer() ^ b.integer()}, nil
	case "<<":
		return formatValue{i: a.integer() << (uint(b.integer()) & 63)}, nil
	case ">>":
		return formatValue{i: a.integer() >> (uint(b.integer()) & 63)}, nil
	}
	if !a.real && !b.real {
		switch op {
		case "+":
			return formatValue{i: a.i + b.i}, nil
		case "-":
			return formatValue{i: a.i - b.i}, nil
		case "*":
			return formatValue{i: a.i * b.i}, nil
		case "**":
			if b.i >= 0 {
				result := 1
				for x, y := a.i, b.i; y > 0; x, y = x*x, y>>1 {
					if y&1 != 0 {
						result *= x
					}
				}
				return formatValue{i: result}, nil
			}
		case "/", "%":
			if b.i == 0 {
				return zero, errDivisionByZero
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
	case "&&", "||":
		return numericTruth(int(r) != 0), nil
	case "<":
		return numericTruth(l < r), nil
	case ">":
		return numericTruth(l > r), nil
	case "==":
		return numericTruth(l == r), nil
	case "!=":
		return numericTruth(l != r), nil
	case "<=":
		return numericTruth(l <= r), nil
	case ">=":
		return numericTruth(l >= r), nil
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
		v = realPower(l, r)
	default:
		return zero, errInteger
	}
	return formatValue{f: v, real: true}, nil
}
