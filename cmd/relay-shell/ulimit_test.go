package main

import (
	"os"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func TestResourceStageRejectsInvalidInput(t *testing.T) {
	for _, raw := range []string{
		"", "0 1 4 0 1 /bin/true", "8 1 4 0 1 /bin/true true",
		"0 0 4 0 1 /bin/true true", "0 2 4 0 1 /bin/true true",
		"0 1 -1 0 1 /bin/true true", "0 1 4 5 4 /bin/true true",
		"0 1 4 xyz 1 /bin/true true", "0 1 4 0 -1 /bin/true true",
	} {
		if err := runResourceStage(strings.Fields(raw)); err != exitStatus(126) {
			t.Errorf("%q: %v", raw, err)
		}
	}
}

func TestResourceStageArguments(t *testing.T) {
	m := &machine{exe: "/abs/rlsh"}
	argv := []string{"custom", "-c", "echo ok"}
	fds := []*os.File{nil, os.Stdout, nil}
	path, args := m.limitStage("/bin/sh", argv, fds)
	if path != "/bin/sh" || !reflect.DeepEqual(args, argv) {
		t.Fatal(path, args)
	}
	if err := m.changeLimit(unix.RLIMIT_CORE, syscall.Rlimit{Cur: 1, Max: 2}, false); err != nil {
		t.Fatal(err)
	}
	path, args = m.limitStage("/bin/sh", argv, fds)
	want := []string{m.exe, "native", "--resource-stage", "5", "1", "4", "1", "2", "/bin/sh", "custom", "-c", "echo ok"}
	if path != m.exe || !reflect.DeepEqual(args, want) {
		t.Fatal(path, args)
	}
}
