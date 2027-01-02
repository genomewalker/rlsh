package main

import (
	"errors"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestHistoryDescriptor(t *testing.T) {
	var m, child machine
	m.eventInteractive = true
	line := "private\x00\xff $(touch ignored)"
	m.events = eventHistory{last: 9, events: []shellEvent{{9, line, time.Unix(42, 3), 7, []string{"", line, "two words"}}}}
	argv := []string{"rlsh", "native", "--state-home", "home", "--child", "12", "0", "@ppid:1\n", "-c", "true"}
	var table [10]*os.File
	files, f, err := m.childHistory(argv, table[:3])
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if table[3] != nil || len(files) != 4 || files[3] != f || argv[7] != "@historyfd:3\n@ppid:1\n" || strings.Contains(strings.Join(argv, " "), "private") {
		t.Fatal("history crossed into shell descriptors or argv")
	}
	if _, err := f.WriteString("x"); err == nil {
		t.Fatal("history writable")
	}
	fd, err := unix.Dup(int(f.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	rest, err := child.readChildHistory(strconv.Itoa(fd) + "\n@ppid:1\n")
	if err != nil || rest != "@ppid:1\n" || !child.eventInteractive || !reflect.DeepEqual(child.events, m.events) {
		t.Fatalf("round trip: %v %q %#v", err, rest, child.events)
	}
	if _, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); !errors.Is(err, unix.EBADF) {
		t.Fatal("history descriptor left open")
	}
}

func TestMalformedChildHistory(t *testing.T) {
	for _, body := range []string{"", "\x02", "\x02\x00\xff", "\x02\x00\x02\x00\x00\x00\x7e", "\x02\x00\x02\x00\x00\x00\x00\x02"} {
		f, err := heredocInput("", body)
		if err != nil {
			t.Fatal(err)
		}
		fd, err := unix.Dup(int(f.Fd()))
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		var m machine
		if _, err = m.readChildHistory(strconv.Itoa(fd) + "\nx"); !errors.Is(err, errChildHistory) || m.events.last != 0 {
			t.Fatalf("accepted malformed %q: %v", body, err)
		}
	}
}

func TestImportedHistoryWords(t *testing.T) {
	words := importedHistoryWords("old " + strings.Repeat("x ", maxArraySize-1) + "new  \t")
	if len(words) != maxArraySize || words[0] != "x" || words[maxArraySize-1] != "new" {
		t.Fatal("wrong history suffix")
	}
}
