package main

import (
	"bytes"
	"errors"

	"mvdan.cc/sh/v3/syntax"
)

// A condition tests the entire list, including any nested groups.
func (m *machine) testList(list []*syntax.Stmt, src string) {
	m.testDepth++
	defer func() { m.testDepth-- }()
	m.statements(list, src)
}

// Check simple commands, pipelines and subshells. A compound statement
// can return the status of an exempt test, so don't recheck it on return.
func (m *machine) checkFailure() {
	if m.errexit && m.testDepth == 0 && m.status != 0 {
		m.interrupted = true
	}
}

func (m *machine) setOptions(args []string) error {
	fail := errors.New("use set -e, set -o errexit or set -o pipefail (+ to disable)")
	if len(args) == 0 {
		return fail
	}
	e, p := m.errexit, m.pipefail
	for len(args) > 0 {
		flag := args[0]
		args = args[1:]
		if len(flag) < 2 || flag[0] != '-' && flag[0] != '+' {
			return fail
		}
		on := flag[0] == '-'
		switch flag[1:] {
		case "e":
			e = on
		case "eo", "o":
			if len(args) == 0 {
				return fail
			}
			if flag[1] == 'e' {
				e = on
			}
			switch args[0] {
			case "errexit":
				e = on
			case "pipefail":
				p = on
			default:
				return fail
			}
			args = args[1:]
		default:
			return fail
		}
	}
	m.errexit, m.pipefail = e, p
	return nil
}

// Use a fresh native process for isolated directory and environment state.
// Keep argv out of the source and keep the body inside a single compound
// command so line-level prompt shortcuts cannot reinterpret its words.
func (m *machine) subshell(sub *syntax.Subshell, src string) {
	var body bytes.Buffer
	if m.errexit && m.testDepth == 0 {
		body.WriteString("set -e\n")
	}
	if m.pipefail {
		body.WriteString("set -o pipefail\n")
	}
	body.WriteString("{\n")
	if err := syntax.NewPrinter().Print(&body, &syntax.File{Stmts: sub.Stmts}); err != nil {
		m.fail(err)
		return
	}
	body.WriteString("\n}")
	argv := append([]string{m.exe, "-c", body.String(), m.zero}, m.args...)
	m.status = m.spawn([]command{{argv: argv}}, false, src, nil)
}
