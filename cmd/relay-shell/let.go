package main

import (
	"errors"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

func maskLet(src string, stmts []*syntax.Stmt, err error, masks, groups map[int]string) bool {
	changed := false
	mark := func(at int) {
		if at >= 0 && at+3 <= len(src) && src[at:at+3] == "let" && masks[at] == "" {
			masks[at] = "let"
			groups[at] = "let"
			changed = true
		}
	}
	if e, ok := err.(syntax.ParseError); ok {
		at := int(e.Pos.Offset())
		if e.Text == "\"let\" must be followed by an expression" {
			mark(at)
		}
		if e.Text == "-- must be followed by a literal" && at <= len(src) {
			end := len(strings.TrimRight(src[:at], " \t"))
			if end >= 3 && (end == 3 || strings.ContainsRune(";|& \t\n", rune(src[end-4]))) {
				mark(end - 3)
			}
		}
	}
	for _, st := range stmts {
		syntax.Walk(st, func(n syntax.Node) bool {
			if clause, ok := n.(*syntax.LetClause); ok {
				mark(int(clause.Let.Offset()))
			}
			return true
		})
	}
	return changed
}

func (m *machine) let(args []string) error {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 {
		return errors.New("not enough arguments")
	}
	env := wordEnv{machine: m, shell: m.vars, arrays: m.arrays, assoc: m.assoc, opts: m.options()}
	for _, arg := range args {
		n, err := letNumber(m, env, strings.TrimSpace(arg))
		switch err.(type) {
		case readonlyError, invalidScalarIndex:
			m.reportCommandError("", err)
			m.status = 1
			return nil
		}
		if err != nil {
			m.fail(err)
			return nil
		}
		m.status = 0
		if n.number() == 0 {
			m.status = 1
		}
	}
	return nil
}

func letValue(m *machine, env wordEnv, s string) (int, error) {
	n, err := letNumber(m, env, s)
	return n.integer(), err
}

// Arguments have already undergone shell expansion. Do not execute shell
// substitutions embedded in data supplied by a variable or a quoted word.
func letNumber(m *machine, env wordEnv, s string) (formatValue, error) {
	if s == "" {
		return formatValue{}, nil
	}
	if len(s) > 4096 || strings.Trim(s, "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ_#.+-*/%&|^~<>() \t!=?:,[]") != "" {
		return formatValue{}, errInteger
	}
	// mvdan has ** but lacks the compound assignment operator.
	if lhs, rhs, ok := strings.Cut(s, "**="); ok {
		if name := strings.TrimSpace(lhs); syntax.ValidName(name) && !strings.Contains(rhs, ",") {
			s = name + "=" + name + "**(" + rhs + ")"
		}
	}
	expr, err := syntax.NewParser().Arithmetic(strings.NewReader(s))
	if err != nil || expr == nil || int(expr.End().Offset()) != len(s) {
		return formatValue{}, errors.New("bad math expression: operand expected at end of string")
	}
	cfg := &expand.Config{Env: arithmeticEnv{env, m, new(int)}}
	return m.arithmeticNumber(cfg, expr)
}
