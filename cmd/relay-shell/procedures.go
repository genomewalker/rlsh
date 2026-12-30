package main

import (
	"fmt"
	"mvdan.cc/sh/v3/syntax"
	"strconv"
)

type savedLocal struct {
	state varState
	kind  string
	typed bool
}

type callFrame struct {
	locals    map[string]savedLocal
	returning bool
	depth     int
}

func (m *machine) declareFunction(f *syntax.FuncDecl, s *syntax.Stmt) {
	if !syntax.ValidName(f.Name.Value) || s.Background || len(s.Redirs) != 0 {
		m.fail(fmt.Errorf("expected a foreground function definition"))
		return
	}
	if m.procedures == nil {
		m.procedures = make(map[string]*syntax.Stmt)
	}
	m.procedures[f.Name.Value] = f.Body
	m.status = 0
}

// Ordinary shell functions share the current directory and globals. Only
// positional parameters and declarations explicitly marked local unwind.
func (m *machine) callFunction(body *syntax.Stmt, argv []string, src string) {
	depth := 1
	if m.frame != nil {
		depth += m.frame.depth
	}
	if depth > 128 {
		m.fail(fmt.Errorf("function nesting limit reached"))
		return
	}
	prev, args, zero := m.frame, m.args, m.zero
	m.frame = &callFrame{locals: make(map[string]savedLocal), depth: depth}
	m.args, m.zero = argv[1:], argv[0]
	m.eval(body, src)
	for k, old := range m.frame.locals {
		m.restoreVar(k, old.state)
		if old.typed {
			m.types[k] = old.kind
		} else {
			delete(m.types, k)
		}
	}
	m.frame, m.args, m.zero = prev, args, zero
}

func (m *machine) saveLocal(k string) {
	if _, saved := m.frame.locals[k]; saved {
		return
	}
	kind, typed := m.types[k]
	m.frame.locals[k] = savedLocal{m.varState(k), kind, typed}
	delete(m.types, k)
}

func (m *machine) returnFrom(argv []string, status int) error {
	target := m.returnTarget()
	if target == nil || len(argv) > 2 {
		return fmt.Errorf("use return [status] inside a function or sourced file")
	}
	if len(argv) == 2 {
		n, err := strconv.Atoi(argv[1])
		if err != nil || n < 0 || n > 255 {
			return fmt.Errorf("invalid return status")
		}
		status = n
	}
	m.status = status
	*target = true
	return nil
}
