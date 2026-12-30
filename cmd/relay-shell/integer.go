package main

import (
	"errors"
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
	if strings.Trim(s, "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ_#+-*/%&|^~<>() \t!=?:") != "" {
		return 0, 0, errInteger
	}
	expr, err := syntax.NewParser().Arithmetic(strings.NewReader(s))
	if err != nil || expr == nil || int(expr.End().Offset()) != len(s) || !integerOperands(env, expr, 0) {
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
		} else if _, base, err := basedNumber(raw); base != 0 || err != nil {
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

func (m *machine) declareInteger(args []string) error {
	var flags []string
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		if strings.HasSuffix(args[0], "i") && len(args) > 1 && decimalBaseArg(args[1]) {
			flags = append(flags, args[0]+args[1])
			args = args[2:]
			continue
		}
		flags = append(flags, args[0])
		args = args[1:]
	}
	opts, err := declFlags("integer", append(flags, "-i"))
	if err != nil {
		return err
	}
	if len(args) == 0 {
		return errors.New("use integer NAME[=value]")
	}
	var items []declItem
	for _, arg := range args {
		k, v, set := strings.Cut(arg, "=")
		if !namePattern.MatchString(k) {
			return errInteger
		}
		items = append(items, declItem{name: k, value: v, naked: !set})
	}
	return m.declare("integer", opts, items)
}

// Ordinary leading zeroes stay decimal unless an explicit base is present.
func basedNumber(raw string) (int, int, error) {
	var base int
	switch {
	case strings.HasPrefix(raw, "0x"), strings.HasPrefix(raw, "0X"):
		base, raw = 16, raw[2:]
	case strings.HasPrefix(raw, "0b"), strings.HasPrefix(raw, "0B"):
		base, raw = 2, raw[2:]
	default:
		prefix, digits, ok := strings.Cut(raw, "#")
		if !ok {
			return 0, 0, nil
		}
		base, _ = strconv.Atoi(prefix)
		if base < 2 || base > 36 {
			return 0, 0, errInteger
		}
		raw = digits
	}
	n, err := strconv.ParseUint(strings.ReplaceAll(raw, "_", ""), base, 64)
	if err != nil {
		return 0, 0, errInteger
	}
	return int(n), base, nil
}

func decimalBaseArg(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}
