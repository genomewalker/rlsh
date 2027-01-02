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
	if m.testDepth == 0 && m.status != 0 && !m.interrupted {
		m.runErrorTrap()
	}
	if m.errexit && m.testDepth == 0 && m.status != 0 && !m.interrupted && !m.done {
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
	keyboardChanged := false
	option := func(name string, on bool) error {
		if value, ok := nativeMode(optionKey(name)); ok {
			if value != on {
				return errors.New("can't change option: " + name)
			}
			return nil
		}
		p, invert := opts.lookup(name)
		if p == nil {
			return errors.New("unknown option: " + name)
		}
		*p = on != invert
		keyboardChanged = keyboardChanged || p == &opts.sunKeyboardHack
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
	if keyboardChanged {
		m.setKeyboardOption(opts.sunKeyboardHack)
	}
	return nil
}

func (m *machine) childOptions(body *bytes.Buffer) error {
	return m.childOptionsWith(body, m.options())
}

func (m *machine) childOptionsWith(body *bytes.Buffer, opts optionState) error {
	if m.freezeTTY {
		body.WriteString("ttyctl -f\n")
	}
	if err := m.childPathBodies(body); err != nil {
		return err
	}
	if m.testDepth > 0 {
		opts.errexit = false
	}
	for _, name := range opts.listOptions(true, true) {
		// Replaying this option would overwrite a subsequent KEYBOARD_HACK
		// assignment. Its flag travels with the native child state instead.
		if name == "sunkeyboardhack" {
			continue
		}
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
		// An ordinary name may have been declared with a keyword disabled.
		if listed(reservedWords, name) {
			body.WriteString("function ")
		} else if name[0] == '@' {
			// An unindented @pathfunc: or similar prefix at the start
			// of a child prelude is reserved for metadata.
			body.WriteByte(' ')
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
	argv, err := m.subshellCommand(sub.Stmts, sub == m.finalSub, wordEnv{zero: m.zero, args: m.args, pipeline: m.pipe, opts: m.options()}, m.grammar.ignoreBraces)
	if err != nil {
		m.fail(err)
		return
	}
	m.status = m.spawn([]command{{internalChild: true, argv: argv, env: m.shellVarsEnv()}}, false, false, src, nil)
}

// Subshells inherit the enclosing parse. Command and process substitutions
// are parsed when expanded, using the options in effect at that point.
func (m *machine) subshellCommand(stmts []*syntax.Stmt, final bool, env wordEnv, ignoreBraces bool) ([]string, error) {
	var body bytes.Buffer
	if err := m.childOptionsWith(&body, env.opts); err != nil {
		return nil, err
	}
	start := body.Len()
	t := m.jobTable()
	job := subshellJob{Pipeline: env.pipeline, Current: t.current, Previous: t.previous, Final: final}
	if m.testDepth == 0 && !m.inErrorTrap {
		job.ErrorTrap = m.errorTrap
	}
	if len(stmts) > 0 {
		// Parse the list as a unit. The printer can split semicolon lists or
		// collapse blank lines, so carry relative positions in traversal order.
		file := &syntax.File{Stmts: stmts}
		first := m.stmtLine(stmts[0])
		job.LineOffset = max(-1, m.sourceBase+first-1)
		body.WriteString("{ ")
		if err := printChild(&body, file); err != nil {
			return nil, err
		}
		body.WriteString("\n}")
		lines := m.statementLines(file)
		if len(lines) > 1 {
			job.Lines = make([]int, 1, len(lines)+1)
			job.Lines[0] = 1 // generated block
			for _, line := range lines {
				job.Lines = append(job.Lines, 1+line-first)
			}
		}
	}
	raw, _ := json.Marshal(job)
	return m.childProgram(&body, start, env.zero, env.args, "@job:"+string(raw)+"\n", ignoreBraces), nil
}

func (m *machine) childCommand(body *bytes.Buffer, start int, zero string, args []string) []string {
	return m.childWithHeader(body, start, zero, args, "")
}

// Separate the parsed prelude from the user command. Setup commands and
// function declarations must not overwrite the incoming status.
func (m *machine) childWithHeader(body *bytes.Buffer, start int, zero string, args []string, header string) []string {
	return m.childProgram(body, start, zero, args, header, m.grammar.ignoreBraces)
}

func (m *machine) childProgram(body *bytes.Buffer, start int, zero string, args []string, header string, ignoreBraces bool) []string {
	if ignoreBraces {
		header += "@literal-braces\n"
	}
	text := body.String()
	prelude := text[:start]
	if len(m.disabledFunctions) > 0 {
		raw, _ := json.Marshal(sortedKeys(m.disabledFunctions))
		prelude = "@disabled-functions:" + string(raw) + "\n" + prelude
	}
	if len(m.disabledReserved) > 0 {
		raw, _ := json.Marshal(sortedKeys(m.disabledReserved))
		prelude = "@disabled-reserved:" + string(raw) + "\n" + prelude
	}
	if m.extra.disabledPatterns != 0 {
		raw, _ := json.Marshal(m.extra.disabledPatterns)
		prelude = "@disabled-patterns:" + string(raw) + "\n" + prelude
	}
	// An explicit empty source identifies unnamed stdin. A command
	// string has no source header and still needs numbered diagnostics.
	if m.sourceName != "" || m.stdinScript {
		raw, _ := json.Marshal(m.sourceName)
		prelude = "@source-name:" + string(raw) + "\n" + prelude
	}
	if len(m.disabledBuiltins) > 0 {
		raw, _ := json.Marshal(sortedKeys(m.disabledBuiltins))
		prelude = "@disabled:" + string(raw) + "\n" + prelude
	}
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
	if m.loadedModules != nil || len(m.aliasText)+len(m.globalAliases)+len(m.suffixAliases)+len(m.lazyParams) > 0 || m.aliasOrder.Buckets > aliasBuckets || m.suffixOrder.Buckets > suffixBuckets {
		prelude = "@aliases:" + m.childAliases() + "\n" + prelude
	}
	header = "@ppid:" + strconv.Itoa(m.parentPID) + "\n" + header
	argv := append(m.nativeCommand(), "--child", strconv.Itoa(m.shellPID), strconv.Itoa(m.status), header+prelude, "-c", text[start:], zero)
	return append(argv, args...)
}

// A subshell inherits HOME as a variable, independently of the location
// used for the parent shell's private state.
func (m *machine) nativeCommand() []string {
	return []string{m.exe, "native", "--state-home", m.stateHome}
}
