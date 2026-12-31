package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"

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
	if m.done {
		return
	}
	if m.errexit && m.testDepth == 0 && m.status != 0 && !m.interrupted {
		m.exitAfterError = true
		m.interrupted = true
	}
	if m.interrupted && m.exitAfterError {
		m.finishExitTrap()
	}
}

func (m *machine) setOptions(args []string) error {
	fail := errors.New("use set -e, -u, -o pipefail, or -- ARG ...")
	if len(args) == 0 {
		return fail
	}
	opts := m.options()
	option := func(name string, on bool) error {
		p, invert := opts.lookup(name)
		if p == nil {
			return errors.New("unknown option: " + name)
		}
		*p = on != invert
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
			case 'o':
				if i != len(flag)-2 || len(args) == 0 {
					return fail
				}
				if err := option(args[0], on); err != nil {
					return err
				}
				args = args[1:]
			default:
				name, ok := optionLetters[c]
				if !ok {
					return fail
				}
				if err := option(name, on); err != nil {
					return err
				}
			}
		}
	}
	m.applyOptions(opts)
	return nil
}

func (m *machine) childOptions(body *bytes.Buffer) error {
	if err := m.childPathBodies(body); err != nil {
		return err
	}
	opts := m.options()
	if m.testDepth > 0 {
		opts.errexit = false
	}
	for _, name := range opts.listOptions(true, true) {
		body.WriteString("setopt " + name + "\n")
	}
	for name, spec := range m.lazy {
		if m.procedures[name] == nil && functionName.MatchString(name) {
			opt := "-"
			if spec.unalias {
				opt += "U"
			}
			opt += spec.mode
			if opt == "-" {
				opt = "--"
			}
			body.WriteString("autoload " + opt + " " + name + "\n")
		}
	}
	// Only serialize parsed definitions. Values and positional parameters
	// travel separately and never become shell program text.
	for name, stmt := range m.procedures {
		if !functionName.MatchString(name) {
			continue
		}
		body.WriteString(name + "() ")
		if err := printChild(body, stmt); err != nil {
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
	body.WriteString("{ ")
	if err := printChild(&body, &syntax.File{Stmts: sub.Stmts}); err != nil {
		m.fail(err)
		return
	}
	body.WriteString("\n}")
	argv := m.subshellCommand(&body, start, sub == m.finalSub, m.subshellOffset(sub), wordEnv{zero: m.zero, args: m.args})
	m.status = m.spawn([]command{{argv: argv, env: m.shellVarsEnv()}}, false, false, src, nil)
}

func (m *machine) subshellOffset(sub *syntax.Subshell) int {
	if len(sub.Stmts) == 0 {
		return 0
	}
	return max(0, m.sourceBase+int(sub.Stmts[0].Pos().Line())-1)
}

func (m *machine) subshellCommand(body *bytes.Buffer, start int, final bool, offset int, env wordEnv) []string {
	t := m.jobTable()
	raw, _ := json.Marshal(subshellJob{Current: t.current, Previous: t.previous, Final: final, LineOffset: offset})
	return m.childWithHeader(body, start, env.zero, env.args, "@job:"+string(raw)+"\n")
}

func (m *machine) childCommand(body *bytes.Buffer, start int, zero string, args []string) []string {
	return m.childWithHeader(body, start, zero, args, "")
}

// Separate the parsed prelude from the user command. Setup commands and
// function declarations must not overwrite the incoming status.
func (m *machine) childWithHeader(body *bytes.Buffer, start int, zero string, args []string, header string) []string {
	text := body.String()
	prelude := text[:start]
	if m.lastSub[0] != "" {
		raw, _ := json.Marshal(m.lastSub)
		prelude = "@sub:" + string(raw) + "\n" + prelude
	}
	if len(m.bufferStack) > 0 {
		// Encode bytes so NULs and non-UTF-8 data survive the child boundary.
		raw, _ := json.Marshal(m.bufferStack)
		prelude = "@buffers:" + string(raw) + "\n" + prelude
	}
	if len(m.styles) > 0 {
		prelude = m.childStyles() + prelude
	}
	if len(m.aliasText)+len(m.globalAliases)+len(m.suffixAliases)+len(m.aliasParams) > 0 || m.aliasOrder.Buckets > aliasBuckets || m.suffixOrder.Buckets > suffixBuckets {
		prelude = "@aliases:" + m.childAliases() + "\n" + prelude
	}
	argv := append(m.nativeCommand(), "--child", strconv.Itoa(m.shellPID), strconv.Itoa(m.status), header+prelude, "-c", text[start:], zero)
	return append(argv, args...)
}

// A subshell inherits HOME as a variable, independently of the location
// used for the parent shell's private state.
func (m *machine) nativeCommand() []string {
	return []string{m.exe, "native", "--state-home", m.stateHome}
}
