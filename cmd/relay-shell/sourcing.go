package main

import (
	"errors"
	"fmt"

	"os"
	"path/filepath"
	"strings"
	"syscall"

	"mvdan.cc/sh/v3/syntax"
)

// A source owns return, but shares locals with the enclosing function.
// A function called by that file still owns its own return.
type sourceFrame struct {
	caller    *callFrame
	returning bool
}

func (m *machine) returnTarget() *bool {
	if m.source != nil && m.source.caller == m.frame {
		return &m.source.returning
	}
	if m.frame != nil {
		return &m.frame.returning
	}
	return nil
}

func (m *machine) returning() bool {
	target := m.returnTarget()
	return target != nil && *target
}

// A source file need not be executable. Only source implicitly tries
// the current directory before PATH. Preserve explicit ./ and ../ paths.
func (m *machine) readSource(command, name string, compiled **zwcProgram) ([]byte, error) {
	read := func(path string) ([]byte, error) {
		// Builtin redirections switch the evaluator's file object while the
		// process keeps its original fd 0. Open the redirected descriptor
		// with the host's /dev/fd semantics, keeping the script name intact.
		if path == "/dev/stdin" || path == "/dev/fd/0" {
			if os.Stdin == nil {
				return nil, syscall.EBADF
			}
			if fd := os.Stdin.Fd(); fd != 0 {
				data, err := os.ReadFile(fmt.Sprintf("/dev/fd/%d", fd))
				if errors.Is(err, syscall.EISDIR) {
					return nil, nil
				}
				if pe, ok := err.(*os.PathError); ok {
					pe.Path = path
				}
				return data, err
			}
		}

		if path != "" && !strings.HasSuffix(path, "/") {
			info, err := os.Stat(path)
			if err == nil || errors.Is(err, os.ErrNotExist) {
				if entry := compiledEntry("", path, info); entry != nil {
					*compiled = entry
					return nil, nil
				}
			}
		}
		return os.ReadFile(path)
	}
	if strings.ContainsRune(name, '/') || name == "" {
		data, err := read(name)
		// Explicit directories open successfully and yield no commands.
		if errors.Is(err, syscall.EISDIR) {
			return nil, nil
		}
		return data, err
	}
	path, set := m.lookupVar("PATH")
	dirs := filepath.SplitList(path)
	if set && path == "" {
		dirs = []string{""}
	}
	if command == "source" {
		// This preliminary lookup is distinct from an explicit PATH entry.
		if data, err := read(name); err == nil {
			return data, nil
		} else if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, os.ErrPermission) && !errors.Is(err, syscall.EISDIR) && !errors.Is(err, syscall.ELOOP) {
			return nil, err
		}
	}
	for _, dir := range dirs {
		candidate := name
		if dir != "" {
			candidate = dir + "/" + name
		}
		data, err := read(candidate)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.EISDIR) {
			continue
		}
		// An inaccessible PATH directory says nothing about later entries.
		if errors.Is(err, os.ErrPermission) {
			if _, statErr := os.Stat(candidate); statErr != nil {
				continue
			}
		}
		return data, err
	}
	return nil, &os.PathError{Op: "open", Path: name, Err: os.ErrNotExist}
}

type textFailureKind uint8

const (
	conditionFailure textFailureKind = iota + 1
	subscriptFailure
	jumpFailure
	nestingFailure
)

func (m *machine) runBuiltinText(argv []string) error {
	frame := "file"
	if argv[0] == "eval" {
		frame = "eval"
		// The caller observes eval as a single command, even for a pipeline.
		defer func() { m.pipe = nil }()
	}
	return m.runContextText(argv, frame)
}

func (m *machine) runContextText(argv []string, frame string) error {
	if m.textDepth >= 64 {
		return errors.New("source/eval nesting limit reached")
	}
	topScript := m.sourceName != "" && m.vars[contextScalar] == "toplevel"
	defer m.pushContext(frame)()
	m.textDepth++
	defer func() { m.textDepth-- }()
	cmd, args := argv[0], argv[1:]
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	// An eval string is parsed as one unit. Sourced files pick up
	// changes between complete commands.
	fixed, grammar := m.fixedGrammar, m.grammar
	defer func() { m.fixedGrammar, m.grammar = fixed, grammar }()
	m.fixedGrammar = cmd == "eval"
	var text string
	if cmd == "eval" {
		m.grammar = m.currentGrammar()
		text = strings.Join(args, " ")
		if frame == "eval" {
			defer m.pushEvalTrace()()
			// Top-level stdin keeps its unnumbered shell diagnostics
			// through nested evals. Functions and files have a named
			// source, even when called from stdin.
			if source := m.sourceName; !m.stdinScript || source != "" {
				m.sourceName = "(eval)"
				defer func() { m.sourceName = source }()
			}
			// A parse failure belongs to eval. Return its status to the
			// caller without executing a prefix or aborting the caller.
			if err := checkCommandString(text, m.grammar, evalString); err != nil {
				base, line := m.sourceBase, m.sourceLine
				m.sourceBase = 0
				err = m.commandParseError(text, err)
				m.sourceBase, m.sourceLine = base, line
				if status, ok := err.(exitStatus); ok {
					m.status = int(status)
					return nil
				}
				return fmt.Errorf("eval: %w", err)
			}
		}
	} else {
		if len(args) == 0 {
			return errors.New("not enough arguments")
		}
		name := args[0]
		var compiled *zwcProgram
		data, err := m.readSource(cmd, name, &compiled)
		if err != nil {
			var pathErr *os.PathError
			if errors.As(err, &pathErr) {
				err = pathErr.Err
				name = pathErr.Path
			}
			if err == os.ErrNotExist || strings.IndexByte(name, 0) >= 0 {
				err = syscall.ENOENT
			}
			byteMode := byteLocale(wordEnv{machine: m, shell: m.vars})
			diagnostic := executionDiagnostic{fmt.Errorf("%s: %s", err, name), byteMode}
			// At script top level Zsh has already assigned the operand to
			// $0. Nested calls still identify the enclosing file or function.
			if topScript && !m.extra.noFunctionArgZero {
				m.writeCommandErrorAt(os.Stderr, visibleParameter(args[0], byteMode), cmd, diagnostic)
			} else {
				m.reportCommandError(cmd, diagnostic)
			}
			m.status = 127
			return nil
		}
		text = string(data)
		defer m.pushTrace(name, name, 0, true)()
		source := m.sourceName
		file := m.definitionFile
		m.definitionFile = name
		defer func() { m.definitionFile = file }()
		m.sourceName = name
		defer func() { m.sourceName = source }()
		previous, zero := m.source, m.zero
		m.source = &sourceFrame{caller: m.frame}
		defer func() { m.source = previous }()
		if !m.extra.noFunctionArgZero {
			m.zero = name
			defer func() { m.zero = zero }()
		}
		if len(args) > 1 {
			saved := m.args
			m.args = args[1:]
			defer func() { m.args = saved }()
		}
		cmd = name
		if compiled != nil {
			if compiled.err != nil {
				return fmt.Errorf("%s: %w", name, compiled.err)
			}
			base := m.sourceBase
			defer func() { m.sourceBase = base }()
			m.sourceBase = 0
			m.runBody(compiled.body.Cmd.(*syntax.Block).Stmts, "")
			return nil
		}
	}
	// Preserve the incoming $? for the first command. Empty input succeeds.
	for line := range strings.SplitSeq(text, "\n") {
		if s := strings.TrimLeft(line, " \t"); s != "" && !strings.HasPrefix(s, "#") {
			// A condition, loop jump or nesting error aborts only the innermost eval or
			// source. Never clear a real interrupt at this boundary.
			defer func() {
				if m.textFailure != 0 {
					m.textFailure, m.interrupted = 0, false
					if frame != "eval" {
						m.status = 126
					}
				}
			}()
			if err := m.program(text, false); err != nil {
				return fmt.Errorf("%s: %w", cmd, err)
			}
			return nil
		}
	}
	m.status = 0
	return nil
}
