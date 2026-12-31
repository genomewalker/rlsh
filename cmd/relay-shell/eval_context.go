package main

import (
	"os"
	"strings"
)

const contextScalar = "ZSH_EVAL_CONTEXT"
const contextArray = "zsh_eval_context"

func contextExported() bool {
	_, ok := os.LookupEnv(contextScalar)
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

func (m *machine) substitutionEnv(frame string) []string {
	defer m.pushContext(frame)()
	return m.shellVarsEnv()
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
