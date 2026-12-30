package main

import (
	"bytes"
	"errors"
	"strconv"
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
	allow, null, disabled := m.allowUnmatched, m.nullGlob, m.noGlob
	option := func(name string, on bool) error {
		name = strings.ReplaceAll(strings.ToLower(name), "_", "")
		if strings.HasPrefix(name, "no") && name != "nounset" && name != "nomatch" {
			name = strings.TrimPrefix(name, "no")
			on = !on
		}
		switch name {
		case "nomatch":
			allow = !on
		case "nullglob":
			null = on
		case "glob":
			disabled = !on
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
			case 'f':
				// Zsh -f disables startup files. Native mode never reads .zshrc.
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
	m.allowUnmatched, m.nullGlob, m.noGlob = allow, null, disabled
	m.errexit, m.nounset, m.pipefail = e, u, p
	return nil
}

func (m *machine) childOptions(body *bytes.Buffer) error {
	if m.allowUnmatched {
		body.WriteString("unsetopt nomatch\n")
	}
	if m.nullGlob {
		body.WriteString("setopt nullglob\n")
	}
	if m.noGlob {
		body.WriteString("unsetopt glob\n")
	}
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
	start := body.Len()
	body.WriteString("{\n")
	if err := syntax.NewPrinter().Print(&body, &syntax.File{Stmts: sub.Stmts}); err != nil {
		m.fail(err)
		return
	}
	body.WriteString("\n}")
	argv := m.childCommand(&body, start, m.zero, m.args)
	m.status = m.spawn([]command{{argv: argv, env: m.shellVarsEnv()}}, false, src, nil)
}

// Separate the parsed prelude from the user command. Setup commands and
// function declarations must not overwrite the incoming status.
func (m *machine) childCommand(body *bytes.Buffer, start int, zero string, args []string) []string {
	text := body.String()
	return append([]string{m.exe, "native", "--child", strconv.Itoa(m.shellPID), strconv.Itoa(m.status), text[:start], "-c", text[start:], zero}, args...)
}
