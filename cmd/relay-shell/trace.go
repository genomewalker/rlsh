package main

import "strconv"

// Keep definition and call locations independent. A function may be copied,
// redefined or removed while a previous definition is still on the stack.
type traceFrame struct {
	Name, File     string
	Line           int
	Call, FileCall string
}

type shellTrace struct {
	FunctionDepth int `json:"functionDepth,omitempty"`
	Root          string
	Frames        []traceFrame
}

func location(file string, line int) string {
	return file + ":" + strconv.Itoa(line)
}

func (m *machine) traceCaller() (string, int, string) {
	frames := m.trace.Frames
	if len(frames) == 0 {
		return m.trace.Root, m.sourceLine, m.trace.Root
	}
	parent := frames[len(frames)-1]
	line := parent.Line + m.sourceLine
	if parent.Name == "(eval)" {
		line--
	}
	return parent.File, line, parent.Name
}

func (m *machine) pushTrace(name, file string, line int, sourced bool) func() {
	caller, absolute, relative := m.traceCaller()
	// Source records the script name even when -c supplied a different $0.
	if sourced && len(m.trace.Frames) == 0 {
		caller = m.definitionFile
		if caller == "" {
			caller = "zsh"
		}
		relative = caller
	}
	frame := traceFrame{Name: name, File: file, Line: line, Call: location(relative, m.sourceLine), FileCall: location(caller, absolute)}
	n := len(m.trace.Frames)
	m.trace.Frames = append(m.trace.Frames, frame)
	return func() { m.trace.Frames = m.trace.Frames[:n] }
}

func (m *machine) pushEvalTrace() func() {
	file, line, _ := m.traceCaller()
	return m.pushTrace("(eval)", file, line, false)
}

func (m *machine) dynamicArrayParameter(k string) bool {
	switch k {
	case "historywords":
		return !m.localParameter(k) && m.parameterEnabled(k)
	case "keymaps":
		return !m.localParameter(k) && m.lazyParams[k] != paramRemoved && !m.loadedModules.removed("zsh/zleparameter", "p:keymaps")
	case "zsh_scheduled_events":
		return !m.localParameter(k) && m.lazyParams[k] != paramRemoved && !m.loadedModules.removed("zsh/sched", "p:"+k)
	case "patchars", "dis_patchars", "reswords", "dis_reswords", "funcstack", "funcfiletrace", "funcsourcetrace", "functrace":
		return !m.localParameter(k) && m.lazyParams[k] != paramRemoved
	}
	return false
}

func (m *machine) dynamicArrayValues(k string) []string {
	m.markLazyParameter(k, paramLoaded)
	if k == "historywords" {
		return m.historyWords()
	}
	if k == "keymaps" {
		m.modules().load("zsh/zleparameter")["p:keymaps"] = true
		if m.keys == nil {
			m.initKeys()
		}
		return m.keys.namesInOrder()
	}
	if k == "zsh_scheduled_events" {
		return m.scheduledValues()
	}
	if k == "patchars" || k == "dis_patchars" {
		return m.patternNames(k == "dis_patchars")
	}
	if k == "reswords" || k == "dis_reswords" {
		return m.reservedNames(k == "dis_reswords")
	}
	out := make([]string, len(m.trace.Frames))
	for i, f := range m.trace.Frames {
		j := len(out) - 1 - i
		switch k {
		case "funcstack":
			out[j] = f.Name
		case "funcfiletrace":
			out[j] = f.FileCall
		case "funcsourcetrace":
			out[j] = location(f.File, f.Line)
		case "functrace":
			out[j] = f.Call
		}
	}
	return out
}
