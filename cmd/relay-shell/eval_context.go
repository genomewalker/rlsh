package main

import (
	"os"
	"strconv"
	"strings"
)

const contextScalar = "ZSH_EVAL_CONTEXT"
const contextArray = "zsh_eval_context"

const subshellLevel = "ZSH_SUBSHELL"

func contextExported(name string) bool {
	_, ok := os.LookupEnv(name)
	return ok
}

// Keep both views in the ordinary child snapshot. Only the interpreter
// can change the stack, including while a function has local parameters.
func (m *machine) setContext(frames []string) {
	if m.arrays == nil {
		m.arrays = map[string][]string{}
	}
	m.arrays[contextArray] = frames
	m.setShell(contextScalar, strings.Join(frames, ":"))
}

func (m *machine) pushContext(frame string) func() {
	saved := m.arrays[contextArray]
	m.setContext(append(saved, frame))
	return func() { m.setContext(saved) }
}

func (m *machine) substitutionEnv(frame string, env wordEnv) []string {
	defer m.pushContext(frame)()
	return m.stageVarsWith(true, env.staged)
}

// A failed local declaration interrupts evaluation but leaves the
// declaration's status at zero, unlike a direct assignment.
func (m *machine) contextAssignmentError(name string, scoped bool) error {
	if scoped {
		m.reportCommandError("", readonlyError(name))
		m.interrupted = true
		return nil
	}
	return readonlyError(name)
}

// Simple pipeline and background stages expand arguments before their
// process is created. Give these expansions the stage's depth.
func (m *machine) enterStage() func() {
	prev := m.vars[subshellLevel]
	m.setShell(subshellLevel, m.nextLevel())
	return func() { m.setShell(subshellLevel, prev) }
}

func (m *machine) nextLevel() string {
	n, _ := strconv.ParseUint(m.vars[subshellLevel], 10, 32)
	return strconv.FormatUint(n+1, 10)
}

// Local declarations shadow attributes and the environment entry, but
// never the interpreter's live stack or subshell counter.
type savedContext struct {
	exported, local, exportFlag bool
}

func (m *machine) localContext(name string, export bool) {
	if m.frame.contexts == nil {
		m.frame.contexts = map[string]savedContext{}
	}
	if m.contextLocals == nil {
		m.contextLocals = map[string]bool{}
	}
	if _, exists := m.frame.contexts[name]; !exists {
		flag, local := m.contextLocals[name]
		_, exported := os.LookupEnv(name)
		m.frame.contexts[name] = savedContext{exported, local, flag}
		if exported {
			_ = os.Unsetenv(name)
		}
		m.contextLocals[name] = false
	}
	if export && name != contextArray {
		m.contextLocals[name] = true
	}
}

func (m *machine) contextValue(name string) string {
	if name == "TTYIDLE" {
		return m.ttyIdle()
	}
	return m.vars[name]
}

func (m *machine) restoreContexts() {
	for name, old := range m.frame.contexts {
		if old.local {
			m.contextLocals[name] = old.exportFlag
		} else {
			delete(m.contextLocals, name)
		}
		// Zsh re-exports the live value in the returning scope.
		if old.exported || old.exportFlag {
			_ = os.Setenv(name, m.contextValue(name))
		} else {
			_ = os.Unsetenv(name)
		}
	}
}
