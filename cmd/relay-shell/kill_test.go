package main

import (
	"errors"
	"os"
	"syscall"
	"testing"
	"time"
)

func TestKillPID(t *testing.T) {
	for _, arg := range []string{"", "+1", "1.5", " 27", "42x", "2147483648", "-2147483648", "-2147483649", "4294967295", "4294967296", "999999999999999999999"} {
		if _, err := killPID(arg); err == nil {
			t.Errorf("accepted unsafe PID %q", arg)
		}
	}
	for arg, want := range map[string]int{"0": 0, "0009": 9, "-23": -23, "2147483647": 2147483647} {
		if got, err := killPID(arg); err != nil || got != want {
			t.Errorf("%s: %v, %v", arg, got, err)
		}
	}
}

func TestKillJobWait(t *testing.T) {
	// Only the two children may be targeted. The display table deliberately
	// contains a stale entry that is not owned by the waiter.
	m := machine{}
	j := &job{pending: map[int]int{}, codes: make([]int, 2), stages: []jobStage{{pid: 2147483647}}}
	for i := range j.codes {
		p, err := os.StartProcess("/bin/sleep", []string{"sleep", "3"}, &os.ProcAttr{})
		if err != nil {
			t.Fatal(err)
		}
		j.lastPID = p.Pid
		j.pending[p.Pid] = i
		p.Release()
	}
	m.background.start(j, nil, false)
	if err := m.signalJob(1, 0); err != nil {
		t.Fatal(err)
	}
	if err := m.signalJob(1, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	a := m.background.active[1]
	deadline := time.After(2 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("pipeline still running")
		case <-a.done:
			if err := m.signalJob(1, 0); !errors.Is(err, syscall.ESRCH) {
				t.Fatalf("signal on a reaped job: %v", err)
			}
			for i, code := range j.codes {
				if code != 143 {
					t.Errorf("stage %d status %d", i, code)
				}
			}
			if got := m.waitFor([]string{"%1"}); got != 143 {
				t.Fatalf("wait got %d", got)
			}
			return
		default:
			if err := m.signalJob(1, 0); err != nil && !errors.Is(err, syscall.ESRCH) {
				t.Fatal(err)
			}
			time.Sleep(100 * time.Microsecond)
		}
	}
}

func TestJobParameterStages(t *testing.T) {
	j := &job{stages: []jobStage{{11, "a"}, {12, "b"}, {13, "c"}, {14, "d"}}}
	j.recordStage(11, 0)
	j.recordStage(12, 1<<8)
	j.recordStage(13, syscall.WaitStatus(syscall.SIGTERM))
	m := machine{jobs: map[int]*job{1: j}}
	e := jobEntry{id: 1, stages: j.stages}
	if got, want := m.jobState(e, "+"), "running:+:11=done:12=exit 256:13=terminated:14=running"; got != want {
		t.Errorf("jobstates: got %q, want %q", got, want)
	}
}
