package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// The first indexed parameter is a target, not a count. Only the first
// operand can be an arithmetic expression. Never reparse operands as shell code.
func (m *machine) shift(args, pipeline []string, status int) error {
	back := false
	for len(args) > 0 && strings.HasPrefix(args[0], "-") && !startsWithDigit(args[0][1:]) {
		flag := args[0]
		args = args[1:]
		if flag == "-" || flag == "--" {
			break
		}
		for _, ch := range flag[1:] {
			if ch != 'p' {
				return fmt.Errorf("bad option: -%c", ch)
			}
			back = true
		}
	}
	env := wordEnv{machine: m, shell: m.vars, arrays: m.arrays, assoc: m.assoc, stack: m.stack, args: m.args, opts: m.options(), status: status, pipeline: pipeline}
	count := 1
	if len(args) > 0 && env.Get(args[0]).Kind != expand.Indexed {
		var err error
		count, err = m.shiftCount(env, strings.TrimSpace(args[0]))
		if err != nil {
			m.interrupted = true
			m.fail(err)
			return nil
		}
		args = args[1:]
	}
	if count < 0 {
		return errors.New("argument to shift must be non-negative")
	}
	if len(args) == 0 {
		args = []string{"argv"}
	}
	// Each target sees the result of earlier shifts. A short array does
	// not prevent the remaining targets from being shifted.
	for _, name := range args {
		env.args = m.args
		v := env.Get(name)
		if v.Kind != expand.Indexed {
			continue
		}
		if name == "@" || name == "*" {
			m.reportCommandError("", fmt.Errorf("not an identifier: %s", name))
			m.interrupted = true
			return nil
		}
		if count > len(v.List) {
			m.reportCommandError("shift", errors.New("shift count must be <= $#"))
			m.status++
			continue
		}
		if name == "pipestatus" || name == "funcstack" || name == "zsh_eval_context" {
			continue
		}
		items := v.List[count:]
		if back {
			items = v.List[:len(v.List)-count]
		}
		if err := m.setArray(name, items); err != nil {
			m.reportCommandError("", err)
			m.interrupted = true
			return nil
		}
	}
	return nil
}

func (m *machine) shiftCount(env wordEnv, expr string) (int, error) {
	// Resolve a single literal subscript without evaluating substitutions.
	if name, index, ok := strings.Cut(expr, "["); ok && strings.HasSuffix(index, "]") && syntax.ValidName(name) {
		v := env.Get(name)
		index = index[:len(index)-1]
		if v.Kind == expand.Indexed {
			switch index {
			case "*", "@":
				expr = strings.Join(v.List, " ")
				if _, tail, multiple := strings.Cut(expr, " "); multiple {
					return 0, fmt.Errorf("bad math expression: operator expected at `%s'", tail)
				}
			default:
				offset, _, err := integerValue(env, index)
				if err != nil {
					return 0, err
				}
				n, err := arrayOffset(strconv.Itoa(offset), len(v.List))
				if err != nil {
					return 0, errInteger
				}
				if n < 0 || n >= len(v.List) {
					return 0, nil
				}
				expr = v.List[n]
			}
		}
	}
	// A scalar may itself hold arithmetic. Read its value without
	// allowing assignments, command substitutions or recursive evaluation.
	if syntax.ValidName(expr) {
		if v := env.Get(expr); v.Kind == expand.String && v.Str != "" {
			if n, _, err := integerValue(env, v.Str); err == nil {
				return n, nil
			}
			if f, err := strconv.ParseFloat(v.Str, 64); err == nil && strings.Contains(v.Str, ".") {
				return int(f), nil
			}
			return 0, errInteger
		}
	}
	if strings.Contains(expr, ".") {
		if n, err := strconv.ParseFloat(expr, 64); err == nil {
			return int(n), nil
		}
	}
	return letValue(m, env, expr)
}
