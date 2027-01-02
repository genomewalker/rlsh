package main

import (
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"
)

// Script children share the caller's process group. Never put them into
// the terminal job table, whose fg/bg operations signal a whole group.
// Parenthesized commands and command substitutions reserve a hidden
// first slot, with the caller's current and previous indices only.
type subshellJob struct {
	Pipeline          []string   // Preserve the difference between an empty and an implicit pipeline.
	ErrorTrap         *errorTrap `json:",omitempty"`
	Current, Previous int
	LineOffset        int
	Lines             []int `json:",omitempty"`
	Final             bool
}

type scriptJobs struct {
	subshell  *subshellJob
	serial    int
	active    map[int]*scriptJob
	completed []childStatus
}

type childStatus struct{ pid, code int }

type scriptJob struct {
	mu         sync.Mutex // serializes signals with reaping and removal from pending
	child      *job
	pid, order int
	stages     []jobStage
	dir        string
	desc       string
	done       chan struct{}
	result     childStatus // published by closing done
}

func (b *scriptJobs) start(j *job, copies []<-chan error, detached bool) {
	b.collect(false)
	if b.active == nil {
		b.active = make(map[int]*scriptJob)
	}
	id := 1
	if b.subshell != nil {
		id++
	}
	for b.active[id] != nil {
		id++
	}
	b.take(j.lastPID) // a PID may have been reused
	b.serial++
	a := &scriptJob{child: j, order: b.serial, stages: j.stages, dir: j.dir, pid: j.lastPID, desc: j.desc, done: make(chan struct{})}
	if detached {
		j.group = 0
	} else {
		b.active[id] = a
	}
	// Only the waiter owns the process handles and scratch after launch.
	// Reap while the script runs, even if it never explicitly calls wait.
	go func() {
		defer close(a.done)
		err := a.waitChildren()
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

// A blocking wait4 would either hold the signal lock indefinitely or
// release the PID to the kernel before we could remove it under the lock.
// Subscribe before scanning so exits during startup cannot be missed.
func (a *scriptJob) waitChildren() error {
	changed := make(chan os.Signal, 1)
	signal.Notify(changed, syscall.SIGCHLD)
	defer signal.Stop(changed)
	// The runtime may drop signals under load.
	retry := time.NewTicker(time.Second)
	defer retry.Stop()
	for {
		a.mu.Lock()
		err := a.child.pollChildren()
		done := len(a.child.pending) == 0
		if err != nil {
			clear(a.child.pending)
		}
		a.mu.Unlock()
		if err != nil || done {
			if done {
				a.child.scratch.Finish()
				a.child.scratch = nil
			}
			return err
		}
		select {
		case <-changed:
		case <-retry.C:
		}
	}
}

func (j *job) pollChildren() error {
	for pid, i := range j.pending {
		var status syscall.WaitStatus
		for {
			got, err := syscall.Wait4(pid, &status, syscall.WNOHANG, nil)
			if err == syscall.EINTR {
				continue
			}
			if err != nil {
				return err
			}
			if got > 0 {
				j.recordStage(pid, status)
				j.codes[i] = status.ExitStatus()
				if status.Signaled() {
					j.codes[i] = 128 + int(status.Signal())
				}
				delete(j.pending, pid)
			}
			break
		}
	}
	return nil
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
		spec := err != nil || pid < 0
		id := 0
		if spec {
			selected, e := m.jobTable().lookup(arg)
			if e != nil {
				m.reportCommandError("wait", e)
				return 127
			}
			id = selected.id
			if b.subshell != nil && id == 1 {
				b.subshell = nil
				code = 0
				continue
			}
		} else if pid > 0 {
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
		if !spec {
			if status, ok := b.take(pid); ok {
				code = status
				continue
			}
			m.reportCommandError("wait", fmt.Errorf("pid %d is not a child of this shell", pid))
			code = 127
			continue
		}
		m.reportCommandError("wait", fmt.Errorf("%s: no such job", arg))
		return 127
	}
	return code
}

// Drop job control and wait visibility without abandoning child reaping.
// Script jobs already have an independent waiter. A terminal job instead
// transfers ownership of its pending PIDs and scratch to a private waiter.
func (m *machine) detach(id int) {
	if m.background.subshell != nil && id == 1 {
		m.background.subshell = nil
		return
	}
	delete(m.background.active, id)
	if j := m.jobs[id]; j != nil {
		delete(m.jobs, id)
		j.group = 0 // reap exact PIDs, ignoring terminal stop notifications
		go j.wait(true)
	}
}

func (m *machine) disown(args []string) int {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	implicit := len(args) == 0
	if implicit {
		args = []string{"%"}
	}
	// Current and previous selectors stay fixed for this invocation.
	// Name searches still see removals made by earlier operands.
	initial := m.jobTable()
	for _, arg := range args {
		table := m.jobTable()
		table.current, table.previous = initial.current, initial.previous
		j, err := table.lookup(arg)
		if err != nil {
			m.reportCommandError("disown", err)
			if implicit {
				return 1
			}
			return 127
		}
		m.detach(j.id)
	}
	return 0
}
