package main

import (
	"fmt"
	"math"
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

// The integer evaluator owns all other expressions, including integer
// operators, subscripts and short-circuit evaluation. Only take over simple
// numeric expressions with a real result or a declared float destination.
func (m *machine) floatArithmetic(expr syntax.ArithmExpr, stage *wordEnv) (float64, bool, error) {
	var target string
	var post bool
	var op string
	rhs := expr
	switch x := expr.(type) {
	case *syntax.BinaryArithm:
		switch x.Op.String() {
		case "=", "+=", "-=", "*=", "/=", "%=":
			if w, ok := x.X.(*syntax.Word); ok {
				target = w.Lit()
			}
			op = x.Op.String()
			rhs = x.Y
		}
	case *syntax.UnaryArithm:
		if x.Op.String() == "++" || x.Op.String() == "--" {
			if w, ok := x.X.(*syntax.Word); ok {
				target = w.Lit()
			}
			op = x.Op.String()
			post = x.Post
		}
	}
	if op == "" {
		// Do not change integer-only evaluation, including exponentiation.
		if !m.usesFloat(expr, 0) {
			return 0, false, nil
		}
		val, err := m.formatNode(expr, 0)
		return val.number(), err == nil && val.real, err
	}
	if !isFloatKind(m.types[target]) {
		return 0, false, nil
	}
	old, _ := m.lookupVar(target)
	prev, err := strconv.ParseFloat(old, 64)
	if err != nil {
		return 0, true, err
	}
	f := 1.0
	if op != "++" && op != "--" {
		v, err := m.formatNode(rhs, 0)
		if err != nil {
			return 0, true, err
		}
		f = v.number()
	}
	switch op {
	case "++", "+=":
		f = prev + f
	case "--", "-=":
		f = prev - f
	case "*=":
		f = prev * f
	case "/=":
		f = prev / f
	case "%=":
		f = math.Mod(prev, f)
	}
	if stage != nil && stage.stageWrites != nil {
		m.rememberVariable(stage.stageWrites, target)
	}
	err = m.assign(target, rawFloat(f), m.types[target])
	if post {
		f = prev
	}
	return f, true, err
}
func arithmeticText(cfg *expand.Config, expr syntax.ArithmExpr) (string, error) {
	if env, ok := cfg.Env.(wordEnv); ok && env.machine != nil {
		if f, handled, err := env.machine.floatArithmetic(expr, &env); handled {
			s := fmt.Sprintf("%.17g", f)
			if !strings.ContainsAny(s, ".eE") && !math.IsNaN(f) && !math.IsInf(f, 0) {
				s += "."
			}
			return s, err
		}
	}
	n, err := expandArithmetic(cfg, expr)
	return strconv.Itoa(n), err
}

func (m *machine) usesFloat(expr syntax.ArithmExpr, depth int) bool {
	if depth > 64 {
		return false
	}
	switch x := expr.(type) {
	case *syntax.Word:
		s := x.Lit()
		if isFloatKind(m.types[s]) {
			return true
		}
		if strings.ContainsAny(s, ".eE") {
			_, err := strconv.ParseFloat(s, 64)
			return err == nil
		}
	case *syntax.UnaryArithm:
		return m.usesFloat(x.X, depth+1)
	case *syntax.BinaryArithm:
		return m.usesFloat(x.X, depth+1) || m.usesFloat(x.Y, depth+1)
	case *syntax.ParenArithm:
		return m.usesFloat(x.X, depth+1)
	}
	return false
}
