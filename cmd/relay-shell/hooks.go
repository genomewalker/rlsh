package main

// Hooks are function names, never command lines. The direct hook can update
// the list. Once array dispatch starts, mutations affect the next event.
func (m *machine) runHooks(event string, args ...string) {
	status, pipe := m.status, m.pipe
	call := func(name string) {
		if m.done || m.interrupted || m.disabledFunctions[name] {
			return
		}
		if _, lazy := m.lazy[name]; lazy && m.procedures[name] == nil {
			if err := m.loadFunction(name); err != nil {
				m.fail(err)
			}
		}
		if body := m.procedures[name]; body != nil {
			m.callFunction(body, append([]string{name}, args...), name, nil)
		}
		if !m.done && !m.interrupted {
			m.status, m.pipe = status, pipe
		}
	}
	call(event)
	for _, name := range append([]string(nil), m.arrays[event+"_functions"]...) {
		call(name)
	}
}
