package main

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"mvdan.cc/sh/v3/syntax"
)

// Keep display data independent of the process handles owned by wait.
type jobStage struct {
	pid  int
	text string
}

type jobEntry struct {
	id, order int
	desc, dir string
	stages    []jobStage
	stopped   bool
}

// Listings and prefix searches use job numbers. Current/previous follow
// launch order even after a lower job number has been recycled.
type jobTable struct {
	entries           []jobEntry
	current, previous int
}

func (m *machine) jobTable() jobTable {
	var t jobTable
	for id, j := range m.background.active {
		t.entries = append(t.entries, jobEntry{id, j.order, j.desc, j.dir, j.stages, false})
	}
	for id, j := range m.jobs {
		t.entries = append(t.entries, jobEntry{id, id, j.desc, j.dir, j.stages, j.stopped})
	}
	slices.SortFunc(t.entries, func(a, b jobEntry) int { return a.id - b.id })
	first, second := 0, 0
	for _, j := range t.entries {
		if j.order > first {
			second, t.previous = first, t.current
			first, t.current = j.order, j.id
		} else if j.order > second {
			second, t.previous = j.order, j.id
		}
	}
	if sub := m.background.subshell; sub != nil {
		t.entries = append(t.entries, jobEntry{id: 1})
		if !sub.Final || t.current == 0 {
			t.current, t.previous = sub.Current, sub.Previous
		} else if t.previous == 0 && sub.Current != t.current {
			t.previous = sub.Current
		}
	}
	return t
}

func (t jobTable) lookup(arg string) (jobEntry, error) {
	name, percent := strings.CutPrefix(arg, "%")
	id := 0
	switch {
	case percent && (name == "" || name[0] == '%' || name[0] == '+'):
		id = t.current
		if id == 0 {
			return jobEntry{}, fmt.Errorf("no current job")
		}
	case percent && strings.HasPrefix(name, "-"):
		id = t.previous
		if id == 0 {
			return jobEntry{}, fmt.Errorf("no previous job")
		}
	case percent && name[0] >= '0' && name[0] <= '9':
		n := 1
		for n < len(name) && name[n] >= '0' && name[n] <= '9' {
			n++
		}
		id, _ = strconv.Atoi(name[:n])
	default:
		needle, contains := strings.CutPrefix(name, "?")
		for i := len(t.entries) - 1; i >= 0; i-- {
			j := t.entries[i]
			if len(j.stages) == 0 {
				continue
			}
			if (contains && strings.Contains(j.desc, needle)) || (!contains && strings.HasPrefix(j.desc, name)) {
				return j, nil
			}
		}
		return jobEntry{}, fmt.Errorf("job not found: %s", name)
	}
	for _, j := range t.entries {
		if j.id == id {
			return j, nil
		}
	}
	return jobEntry{}, fmt.Errorf("%s: no such job", arg)
}

// The '?' in a job substring selector is syntax, not a filename wildcard.
// Protect just that character, retaining expansions in the rest of the word.
func jobWords(args []*syntax.Word) []*syntax.Word {
	if len(args) < 2 {
		return args
	}
	switch args[0].Lit() {
	case "jobs", "wait", "disown", "kill", "fg", "bg":
	default:
		return args
	}
	var result []*syntax.Word
	for i, w := range args[1:] {
		if len(w.Parts) == 0 {
			continue
		}
		lit, ok := w.Parts[0].(*syntax.Lit)
		if !ok || !strings.HasPrefix(lit.Value, "%?") {
			continue
		}
		if result == nil {
			result = slices.Clone(args)
		}
		part := *lit
		part.Value = "%\\?" + lit.Value[2:]
		copyWord := *w
		copyWord.Parts = slices.Clone(w.Parts)
		copyWord.Parts[0] = &part
		result[i+1] = &copyWord
	}
	if result != nil {
		return result
	}
	return args
}

// A producer or background builtin has no access to the caller's
// process handles. Pass already expanded operands through verbatim.
func runJobStage(args []string) error {
	if len(args) < 3 || (args[2] != "trap" && args[2] != "jobs" && args[2] != "wait" && args[2] != "disown" && args[2] != "kill") {
		return fmt.Errorf("invalid job stage")
	}
	line, err := strconv.Atoi(args[1])
	if err != nil || line < 0 {
		return fmt.Errorf("invalid job stage line")
	}
	m := machine{sourceName: args[0], sourceLine: line}
	if err := m.builtin(args[2:], nil); err != nil {
		return err
	}
	if m.status != 0 {
		return exitStatus(m.status)
	}
	return nil
}

type jobOptions struct{ long, pid, running, stopped, dir bool }

func (m *machine) listJobs(args []string) int {
	var o jobOptions
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		arg := args[0]
		args = args[1:]
		if arg == "--" || arg == "-" {
			break
		}
		for _, opt := range arg[1:] {
			switch opt {
			case 'l':
				o.long = true
			case 'p':
				o.pid = true
			case 'd':
				o.dir = true
			case 'r':
				o.running = true
			case 's':
				o.stopped = true
			case 'Z':
				if len(args) != 1 {
					m.reportCommandError("jobs", fmt.Errorf("-Z requires one argument"))
					return 1
				}
				m.reportCommandError("jobs", fmt.Errorf("process title changes are unsupported"))
				return 1
			default:
				m.reportCommandError("jobs", fmt.Errorf("bad option: -%c", opt))
				return 1
			}
		}
	}
	if m.tty {
		m.reap()
	} else {
		m.background.collect(false)
	}
	t := m.jobTable()
	if len(args) == 0 {
		for _, j := range t.entries {
			if o.running != o.stopped && o.stopped != j.stopped {
				continue
			}
			m.printJob(t, j, o)
		}
	} else {
		for _, arg := range args {
			j, err := t.lookup(arg)
			if err != nil {
				m.reportCommandError("jobs", err)
				return 127
			}
			m.printJob(t, j, o)
		}
	}
	return 0
}

func (m *machine) printJob(t jobTable, j jobEntry, o jobOptions) {
	marker := t.marker(j.id)
	if marker == "" {
		marker = " "
	}
	prefix := fmt.Sprintf("%-5s%s ", fmt.Sprintf("[%d]", j.id), marker)
	state := "running"
	if j.stopped {
		state = "stopped"
	}
	for i, s := range j.stages {
		pid := ""
		if o.long || o.pid {
			pid = fmt.Sprintf("%5d ", s.pid)
			if i > 0 && !o.long {
				pid = strings.Repeat(" ", len(pid))
			}
		}
		fmt.Printf("%s%s%-11s%s\n", prefix, pid, state, s.text)
		prefix = strings.Repeat(" ", len(prefix))
	}
	if len(j.stages) > 0 && o.dir {
		fmt.Printf("(pwd : %s)\n", clean(m.shortDirectory(j.dir)))
	}
}

func (t jobTable) marker(id int) string {
	switch id {
	case t.current:
		return "+"
	case t.previous:
		return "-"
	}
	return ""
}

func jobParameterName(name string) bool {
	return name == "jobdirs" || name == "jobstates" || name == "jobtexts"
}

func sortJobNumbers(keys []string) {
	slices.SortFunc(keys, func(a, b string) int {
		i, _ := strconv.Atoi(a)
		j, _ := strconv.Atoi(b)
		return i - j
	})
}

// The shell exit code loses the distinction between an exit and a
// signal. Keep wait status only while a displayed pipeline can need it.
func (j *job) recordStage(pid int, status syscall.WaitStatus) {
	if len(j.stages) == 0 || len(j.stages) == 1 && !status.Stopped() {
		return
	}
	if j.stageStatus == nil {
		j.stageStatus = make(map[int]syscall.WaitStatus)
	}
	j.stageStatus[pid] = status
}

func (j *job) stageState(pid int) string {
	status, ok := j.stageStatus[pid]
	switch {
	case !ok:
		return "running"
	case status.Stopped():
		if !j.stopped {
			return "running"
		}
		if status.StopSignal() == syscall.SIGSTOP {
			return "suspended (signal)"
		}
		return "suspended"
	case status.Signaled():
		return status.Signal().String()
	case status == 0:
		return "done"
	default:
		return "exit " + strconv.Itoa(int(status))
	}
}

func (m *machine) jobState(entry jobEntry, marker string) string {
	// The script waiter owns pending and stageStatus. Snapshot them
	// together without waiting for any live process to finish.
	j := m.jobs[entry.id]
	if a := m.background.active[entry.id]; a != nil {
		a.mu.Lock()
		defer a.mu.Unlock()
		j = a.child
	}
	var b strings.Builder
	if entry.stopped {
		b.WriteString("suspended:")
	} else {
		b.WriteString("running:")
	}
	b.WriteString(marker)
	for _, stage := range entry.stages {
		fmt.Fprintf(&b, ":%d=%s", stage.pid, j.stageState(stage.pid))
	}
	return b.String()
}

func (m *machine) jobValues(name, key string, single bool) map[string]string {
	m.background.collect(false)
	t := m.jobTable()
	values := make(map[string]string)
	entries := t.entries
	if single {
		spec := key
		if n, err := strconv.Atoi(key); err == nil {
			if n <= 0 {
				return values
			}
			spec = "%" + strconv.Itoa(n)
		}
		entry, err := t.lookup(spec)
		// Only %?text requests a substring search in a job parameter.
		if strings.HasPrefix(key, "?") {
			err = fmt.Errorf("job not found: %s", key)
		}
		if err != nil {
			// Missing numbers and current/previous slots expand quietly.
			if !strings.HasPrefix(spec, "%") || len(spec) > 1 && !strings.ContainsRune("0123456789?%+-", rune(spec[1])) {
				m.reportCommandError("", err)
			}
			return values
		}
		entries = []jobEntry{entry}
	}
	for _, entry := range entries {
		// Subshells reserve a hidden slot that has no process handles.
		if len(entry.stages) == 0 {
			continue
		}
		if !single {
			key = strconv.Itoa(entry.id)
		}
		switch name {
		case "jobdirs":
			values[key] = entry.dir
		case "jobtexts":
			var text strings.Builder
			for _, stage := range entry.stages {
				text.WriteString(stage.text)
			}
			values[key] = text.String()
		case "jobstates":
			values[key] = m.jobState(entry, t.marker(entry.id))
		}
	}
	return values
}
