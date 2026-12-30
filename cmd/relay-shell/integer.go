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

// Assignment values can come from read, the environment or positional arguments.
// Accept only a bounded arithmetic tree. Resolve names to decimal literals once,
// without feeding their values back to the parser or enabling arithmetic writes.
func integerValue(env wordEnv, raw string) (string, error) {
	s := strings.Trim(raw, " \t")
	if s == "" {
		return "0", nil
	}
	if len(s) > 4096 {
		return "", errInteger
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return strconv.FormatInt(n, 10), nil
	}
	if strings.Trim(s, "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ_+-*/%&|^~<>() \t!=?:") != "" {
		return "", errInteger
	}
	expr, err := syntax.NewParser().Arithmetic(strings.NewReader(s))
	if err != nil || expr == nil || int(expr.End().Offset()) != len(s) {
		return "", errInteger
	}
	if !integerOperands(env, expr, 0) {
		return "", errInteger
	}
	n, err := arithmetic(&expand.Config{Env: env}, expr)
	if err != nil {
		return "", errors.Join(errInteger, err)
	}
	return strconv.Itoa(n), nil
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
		}
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return false
		}
		x.Parts = []syntax.WordPart{&syntax.Lit{Value: strconv.FormatInt(n, 10)}}
		return true
	}
	return false
}

func (m *machine) declareInteger(args []string) error {
	var flags []string
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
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
func basedNumber(raw string) (int, bool, error) {
	var base int
	switch {
	case strings.HasPrefix(raw, "0x"), strings.HasPrefix(raw, "0X"):
		base, raw = 16, raw[2:]
	case strings.HasPrefix(raw, "0b"), strings.HasPrefix(raw, "0B"):
		base, raw = 2, raw[2:]
	default:
		prefix, digits, ok := strings.Cut(raw, "#")
		if !ok {
			return 0, false, nil
		}
		base, _ = strconv.Atoi(prefix)
		if base < 2 || base > 36 {
			return 0, true, errInteger
		}
		raw = digits
	}
	n, err := strconv.ParseUint(raw, base, 64)
	if err != nil {
		return 0, true, errInteger
	}
	return int(n), true, nil
}
