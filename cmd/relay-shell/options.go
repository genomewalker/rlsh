package main

import (
	"bytes"
	"errors"
	"strings"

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
	fail := errors.New("use set -e, -u, -o pipefail, or -- ARG ...")
	if len(args) == 0 {
		return fail
	}
	e, u, p := m.errexit, m.nounset, m.pipefail
	option := func(name string, on bool) error {
		name = strings.ReplaceAll(strings.ToLower(name), "_", "")
		if strings.HasPrefix(name, "no") && name != "nounset" {
			name = strings.TrimPrefix(name, "no")
			on = !on
		}
		switch name {
		case "errexit":
			e = on
		case "nounset":
			u = on
		case "unset":
			u = !on
		case "pipefail":
			p = on
		default:
			return fail
		}
		return nil
	}
	for len(args) > 0 {
		flag := args[0]
		args = args[1:]
		if flag == "--" {
			m.args = args
			break
		}
		if len(flag) < 2 || flag[0] != '-' && flag[0] != '+' {
			return fail
		}
		on := flag[0] == '-'
		for i, c := range flag[1:] {
			switch c {
			case 'e':
				e = on
			case 'u':
				u = on
			case 'o':
				if i != len(flag)-2 || len(args) == 0 {
					return fail
				}
				if err := option(args[0], on); err != nil {
					return err
				}
				args = args[1:]
			default:
				return fail
			}
		}
	}
	m.errexit, m.nounset, m.pipefail = e, u, p
	return nil
}

func (m *machine) childOptions(body *bytes.Buffer) error {
	if m.errexit && m.testDepth == 0 {
		body.WriteString("set -e\n")
	}
	if m.nounset {
		body.WriteString("set -u\n")
	}
	if m.pipefail {
		body.WriteString("set -o pipefail\n")
	}
	// Only serialize parsed definitions. Values and positional parameters
	// travel separately and never become shell program text.
	for name, stmt := range m.procedures {
		body.WriteString(name + "() ")
		if err := syntax.NewPrinter().Print(body, stmt); err != nil {
			return err
		}
		body.WriteByte('\n')
	}
	return nil
}

// Use a fresh native process for isolated directory and environment state.
// Keep argv out of the source and keep the body inside a single compound
// command so line-level prompt shortcuts cannot reinterpret its words.
func (m *machine) subshell(sub *syntax.Subshell, src string) {
	var body bytes.Buffer
	if err := m.childOptions(&body); err != nil {
		m.fail(err)
		return
	}
	body.WriteString("{\n")
	if err := syntax.NewPrinter().Print(&body, &syntax.File{Stmts: sub.Stmts}); err != nil {
		m.fail(err)
		return
	}
	body.WriteString("\n}")
	argv := append([]string{m.exe, "-c", body.String(), m.zero}, m.args...)
	m.status = m.spawn([]command{{argv: argv, env: m.shellVarsEnv()}}, false, src, nil)
}
