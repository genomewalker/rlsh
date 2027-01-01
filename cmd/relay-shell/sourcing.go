package main

import (
	"errors"
	"fmt"

	"os"
	"path/filepath"
	"strings"
	"syscall"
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
func readSource(command, name string) ([]byte, error) {
	if strings.ContainsRune(name, '/') || name == "" {
		return os.ReadFile(name)
	}
	path, set := os.LookupEnv("PATH")
	dirs := filepath.SplitList(path)
	if set && path == "" {
		dirs = []string{""}
	}
	if command == "source" {
		dirs = append([]string{""}, dirs...)
	}
	for _, dir := range dirs {
		candidate := name
		if dir != "" {
			candidate = dir + "/" + name
		}
		data, err := os.ReadFile(candidate)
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
	jumpFailure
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
			return fmt.Errorf("%s: expected a file", cmd)
		}
		name := args[0]
		data, err := readSource(cmd, name)
		if err != nil {
			fmt.Fprintln(os.Stderr, "rlsh:", cmd, clean(err.Error()))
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
	}
	// Preserve the incoming $? for the first command. Empty input succeeds.
	for line := range strings.SplitSeq(text, "\n") {
		if s := strings.TrimLeft(line, " \t"); s != "" && !strings.HasPrefix(s, "#") {
			// An unknown condition or invalid loop jump aborts only the innermost eval or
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
