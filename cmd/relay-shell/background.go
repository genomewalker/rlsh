package main

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Script children share the caller's process group. Never put them into
// the terminal job table, whose fg/bg operations signal a whole group.
type scriptJobs struct {
	active    map[int]*scriptJob
	completed []childStatus
}

type childStatus struct{ pid, code int }

type scriptJob struct {
	pid    int
	desc   string
	done   chan struct{}
	result childStatus // published by closing done
}

func (b *scriptJobs) start(j *job, copies []<-chan error) {
	b.collect(false)
	if b.active == nil {
		b.active = make(map[int]*scriptJob)
	}
	id := 1
	for b.active[id] != nil {
		id++
	}
	b.take(j.lastPID) // a PID may have been reused
	a := &scriptJob{pid: j.lastPID, desc: j.desc, done: make(chan struct{})}
	b.active[id] = a
	// Only the waiter owns the process handles and scratch after launch.
	// Reap while the script runs, even if it never explicitly calls wait.
	go func() {
		defer close(a.done)
		err := j.wait(true)
		code := j.codes[len(j.codes)-1]
		if err != nil {
			code = 1
		}
		for _, done := range copies {
			if e := <-done; e != nil && code == 0 {
				code = 1
			}
		}
		a.result = childStatus{j.lastPID, code}
	}()
}

func (b *scriptJobs) finish(id int) int {
	a := b.active[id]
	<-a.done
	delete(b.active, id)
	// Bare wait and job-spec waits leave a status for a later PID wait.
	b.remember(a.result)
	return a.result.code
}

// A prompt notification or job-spec wait must not consume the PID
// status. Keep the same bounded history for terminal and script jobs.
func (b *scriptJobs) remember(result childStatus) {
	if result.pid <= 0 {
		return
	}
	b.take(result.pid)
	if len(b.completed) >= 4096 {
		b.completed = b.completed[1:]
	}
	b.completed = append(b.completed, result)
}

func (b *scriptJobs) collect(block bool) {
	for id, a := range b.active {
		if !block {
			select {
			case <-a.done:
			default:
				continue
			}
		}
		b.finish(id)
	}
}

func (b *scriptJobs) take(pid int) (int, bool) {
	for i, s := range b.completed {
		if s.pid == pid {
			b.completed = slices.Delete(b.completed, i, i+1)
			return s.code, true
		}
	}
	return 0, false
}

func (b *scriptJobs) ids() []int {
	var ids []int
	for id := range b.active {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func (b *scriptJobs) list(args []string) error {
	showPID := false
	for _, arg := range args {
		switch arg {
		case "-l", "-p":
			showPID = true
		case "-r", "--":
		default:
			return fmt.Errorf("unsupported jobs argument: %s", arg)
		}
	}
	b.collect(false)
	ids := b.ids()
	for i, id := range ids {
		a := b.active[id]
		marker := " "
		switch len(ids) - i {
		case 1:
			marker = "+"
		case 2:
			marker = "-"
		}
		pid := ""
		if showPID {
			pid = strconv.Itoa(a.pid) + " "
		}
		fmt.Printf("[%d]  %s %srunning    %s\n", id, marker, pid, a.desc)
	}
	return nil
}

func (m *machine) waitFor(args []string) int {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	b := &m.background
	if len(args) == 0 {
		b.collect(true)
		for id, j := range m.jobs {
			if !j.stopped {
				if err := j.wait(true); err != nil {
					m.reportCommandError("wait", err)
					return 1
				}
				if !j.stopped {
					b.remember(childStatus{j.lastPID, j.codes[len(j.codes)-1]})
					delete(m.jobs, id)
				}
			}
		}
		return 0
	}
	code := 0
	for _, arg := range args {
		pid, err := strconv.Atoi(arg)
		spec := strings.HasPrefix(arg, "%")
		id := 0
		if spec {
			id, _ = strconv.Atoi(arg[1:])
			ids := b.ids()
			if m.tty {
				for n := range m.jobs {
					ids = append(ids, n)
				}
				slices.Sort(ids)
			}
			if len(ids) > 0 && (arg == "%" || arg == "%%" || arg == "%+") {
				id = ids[len(ids)-1]
			}
			if len(ids) > 1 && arg == "%-" {
				id = ids[len(ids)-2]
			}
		} else if err == nil && pid > 0 {
			for n, a := range b.active {
				if a.pid == pid {
					id = n
					break
				}
			}
			for n, j := range m.jobs {
				if j.lastPID == pid {
					id = n
					break
				}
			}
		}
		// After a nonzero result Zsh still consumes available PID
		// statuses, but skips a PID that would block. A subsequent
		// operand can change the result again. Job specs always wait.
		block := spec || code == 0
		if a := b.active[id]; a != nil {
			if !block {
				select {
				case <-a.done:
				default:
					continue
				}
			}
			code = b.finish(id)
			if !spec {
				b.take(pid)
			}
			continue
		}
		if j := m.jobs[id]; j != nil && !j.stopped {
			if err := j.wait(block); err != nil {
				m.reportCommandError("wait", err)
				return 1
			}
			if !block && len(j.pending) > 0 {
				continue
			}
			if !j.stopped {
				delete(m.jobs, id)
				code = j.codes[len(j.codes)-1]
				if spec {
					b.remember(childStatus{j.lastPID, code})
				}
				continue
			}
		}
		if err == nil && pid >= 0 {
			if status, ok := b.take(pid); ok {
				code = status
				continue
			}
			m.reportCommandError("wait", fmt.Errorf("pid %d is not a child of this shell", pid))
			code = 127
			continue
		} else if spec {
			m.reportCommandError("wait", fmt.Errorf("%s: no such job", arg))
		} else {
			m.reportCommandError("wait", fmt.Errorf("job not found: %s", arg))
		}
		return 127
	}
	return code
}
