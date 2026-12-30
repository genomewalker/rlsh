package main

import (
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// Feed exactly one physical line per read. The parser requests more only
// for unfinished syntax. Keep the original text for jobs and the journal.
type commandInput struct {
	rest   string
	source strings.Builder
	next   func() (string, error)
}

func (in *commandInput) Read(p []byte) (int, error) {
	if in.rest == "" {
		line, err := in.next()
		if err != nil {
			return 0, err
		}
		in.source.WriteByte('\n')
		in.source.WriteString(line)
		in.rest = line + "\n"
	}
	n := copy(p, in.rest)
	in.rest = in.rest[n:]
	return n, nil
}

func parseCommand(first string, next func() (string, error)) ([]*syntax.Stmt, string, error) {
	in := &commandInput{rest: first + "\n", next: next}
	in.source.WriteString(first)
	parser := syntax.NewParser()
	var result []*syntax.Stmt
	err := parser.Interactive(in, func(stmts []*syntax.Stmt) bool {
		if parser.Incomplete() {
			return true
		}
		result = stmts
		return false
	})
	if err == nil && result == nil {
		err = errors.New("incomplete command")
	}
	// The parser also accepts empty conditions, which would otherwise
	// be indistinguishable from an unconditional else during execution.
	for _, st := range result {
		syntax.Walk(st, func(n syntax.Node) bool {
			switch b := n.(type) {
			case *syntax.IfClause:
				if b.ThenPos.IsValid() && len(b.Cond) == 0 {
					err = errors.New("missing if condition")
				}
			case *syntax.WhileClause:
				if len(b.Cond) == 0 || len(b.Do) == 0 {
					err = errors.New("loop requires a condition and a body")
				}
			}
			return err == nil
		})
	}
	return result, in.source.String(), err
}

// Syntax errors and foreground interrupts abort script input. An invalid or unfinished block must
// never fall through to execution of individual body lines.
func (m *machine) runLines(next func() (string, error), profile bool) error {
	for !m.done && !m.interrupted && !m.returning() && m.jump.target == 0 {
		line, err := next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if err = m.line(line, next); err != nil {
			return err
		}
		if profile && (m.done || m.status != 0) {
			return errors.New("profile command failed")
		}
	}
	return nil
}

func (m *machine) statements(list []*syntax.Stmt, src string) {
	for _, s := range list {
		if m.stopList() {
			return
		}
		m.eval(s, src)
	}
}

func (m *machine) conditional(branch *syntax.IfClause, src string) {
	for ; branch != nil; branch = branch.Else {
		m.testList(branch.Cond, src)
		if m.stopList() {
			return
		}
		if len(branch.Cond) == 0 || m.status == 0 {
			m.statements(branch.Then, src)
			return
		}
	}
	m.status, m.pipe = 0, nil
}

func (m *machine) forWords(loop *syntax.ForClause, cfg *expand.Config, src string) {
	words, ok := loop.Loop.(*syntax.WordIter)
	if !ok || loop.Select || loop.Braces {
		m.fail(errors.New("use for NAME in WORDS; do ...; done"))
		return
	}
	items := m.args
	if words.InPos.IsValid() {
		var err error
		items, err = expand.Fields(cfg, words.Items...)
		if err != nil {
			m.fail(err)
			return
		}
	}
	if len(items) == 0 {
		m.status = 0
		return
	}
	m.loopDepth++
	defer func() { m.loopDepth-- }()
	name := words.Name.Value
	for _, item := range items {
		if err := m.assign(name, item, m.types[name]); err != nil {
			m.fail(err)
			return
		}
		m.statements(loop.Do, src)
		if !m.nextIteration() {
			return
		}
	}
}

// Foreground children receive terminal signals directly. A loop made
// entirely of builtins has no child, so check the shell's signals here.
func (m *machine) stopList() bool {
	if m.returning() {
		return true
	}
	if m.done || m.interrupted {
		return true
	}
	select {
	case sig := <-m.signals:
		if sig == os.Interrupt || sig == syscall.SIGQUIT {
			m.interrupted = true
			m.status, m.pipe = 128+int(sig.(syscall.Signal)), nil
			m.jump = loopJump{}
			return true
		}
	default:
	}
	return m.jump.target != 0
}

// A jump crosses conditionals and logical lists until its target loop
// consumes it. Depth zero always means execution can proceed normally.
type loopJump struct {
	target int
	resume bool
}

func (m *machine) jumpLoop(args []string) error {
	levels := 1
	if len(args) == 2 {
		n, err := strconv.Atoi(args[1])
		if err != nil || n < 1 {
			return errors.New(args[0] + " expects a positive loop count")
		}
		levels = n
	} else if len(args) > 2 {
		return errors.New("use " + args[0] + " [count]")
	}
	if levels > m.loopDepth {
		return errors.New(args[0] + " exceeds active loop depth")
	}
	m.jump = loopJump{target: m.loopDepth - levels + 1, resume: args[0] == "continue"}
	return nil
}

func (m *machine) nextIteration() bool {
	if !m.stopList() {
		return true
	}
	if m.jump.target != m.loopDepth {
		return false
	}
	resume := m.jump.resume
	m.jump = loopJump{}
	return resume
}

func (m *machine) whileLoop(loop *syntax.WhileClause, src string) {
	m.loopDepth++
	defer func() { m.loopDepth-- }()
	// The test which terminates the loop must not replace its result.
	last := 0
	var pipe []string
	for {
		m.testList(loop.Cond, src)
		if m.stopList() {
			if m.nextIteration() {
				continue
			}
			return
		}
		if (m.status == 0) == loop.Until {
			m.status, m.pipe = last, pipe
			return
		}
		m.statements(loop.Do, src)
		if !m.nextIteration() {
			return
		}
		last, pipe = m.status, m.pipe
	}
}
