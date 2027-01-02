package main

import (
	"slices"
	"testing"
	"time"
)

func TestScheduleTime(t *testing.T) {
	now := time.Date(2026, 1, 1, 13, 30, 10, 0, time.FixedZone("local", 3600))
	for spec, want := range map[string]int64{
		"123": 123, "+60": now.Unix() + 60, "+1:02:03": now.Unix() + 3723,
		"1:30:11pm": now.Unix() + 1, "13:30:10": now.Unix(), "13:30:09": now.Unix() + 86399,
	} {
		if got, ok := scheduleTime(spec, now); !ok || got != want {
			t.Errorf("%q => %d, %v, want %d", spec, got, ok, want)
		}
	}
	for _, spec := range []string{"foo", "+1.2", "12:01x", "1:2:3:4", "+9223372036854775807"} {
		if _, ok := scheduleTime(spec, now); ok {
			t.Errorf("accepted %q", spec)
		}
	}
}

func TestScheduleQueue(t *testing.T) {
	m := &machine{}
	for _, args := range [][]string{{"2", "first"}, {"2", "last"}, {"1", "earlier"}, {"-o", "2", "print", "later"}, {"-1"}} {
		if err := m.sched(args); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.sched([]string{"-4"}); err == nil {
		t.Fatal("removed past end")
	}
	if got := m.scheduledValues(); !slices.Equal(got, []string{"2:-o:print later", "2::first", "2::last"}) {
		t.Fatal(got)
	}
	if err := m.unloadModule("zsh/sched"); err != nil || len(m.scheduled) != 0 {
		t.Fatal("schedule survived unload", err)
	}
}
