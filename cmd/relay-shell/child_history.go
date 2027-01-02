package main

import (
	"encoding/binary"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
)

// Only an internal --child launch gets history. Avoid both the process
// argument list and exported environment, including for large histories.
// The private descriptor follows any redirects and process substitutions.
func (m *machine) childHistory(argv []string, files []*os.File) ([]*os.File, *os.File, error) {
	if m.events.last == 0 {
		return files, nil, nil
	}
	if len(argv) < 9 || argv[4] != "--child" || !strings.HasPrefix(argv[7], "@ppid:") {
		return nil, nil, errChildHistory
	}
	var b []byte
	budget := maxChildHistory
	number := func(v int) { b = binary.AppendVarint(b, int64(v)) }
	value := func(s string) { number(len(s)); b = append(b, s...) }
	number(m.events.last)
	if m.eventInteractive {
		number(1)
	} else {
		number(0)
	}
	for _, e := range m.events.events {
		budget -= 96 + 16*len(e.words)
		if budget < 0 {
			return nil, nil, errChildHistory
		}
		number(e.id)
		b = binary.AppendVarint(b, e.at.Unix())
		number(e.at.Nanosecond())
		number(e.duration)
		value(e.text)
		number(len(e.words))
		for _, w := range e.words {
			value(w)
		}
		if len(b) > maxChildHistory {
			return nil, nil, errChildHistory
		}
	}
	body := string(b)
	f, err := heredocInput("", body)
	if err != nil && os.TempDir() != "/tmp" {
		// A stale TMPDIR should not break every interactive substitution.
		f, err = heredocInput("/tmp", body)
	}
	if err != nil {
		return nil, nil, err
	}
	argv[7] = "@historyfd:" + strconv.Itoa(len(files)) + "\n" + argv[7]
	return append(files[:len(files):len(files)], f), f, nil
}

const maxChildHistory = 64 << 20

var errChildHistory = errors.New("invalid or oversized child history")

func (m *machine) readChildHistory(header string) (string, error) {
	raw, rest, ok := strings.Cut(header, "\n")
	fd, err := strconv.Atoi(raw)
	if !ok || err != nil || fd < 3 || fd > 1<<30 {
		return "", errChildHistory
	}
	f := os.NewFile(uintptr(fd), "child history")
	if f == nil {
		return "", errChildHistory
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > maxChildHistory {
		return "", errChildHistory
	}
	b, err := io.ReadAll(io.LimitReader(f, st.Size()))
	if err != nil || int64(len(b)) != st.Size() {
		return "", errChildHistory
	}
	var bad bool
	number := func() int {
		v, n := binary.Varint(b)
		if n <= 0 || int64(int(v)) != v {
			bad = true
			return 0
		}
		b = b[n:]
		return int(v)
	}
	value := func() string {
		n := number()
		if n < 0 || n > len(b) {
			bad = true
			return ""
		}
		s := string(b[:n])
		b = b[n:]
		return s
	}
	h := eventHistory{last: number()}
	interactive := number()
	if bad || h.last < 1 || interactive < 0 || interactive > 1 {
		return "", errChildHistory
	}
	prev := 0
	budget := maxChildHistory
	for len(b) > 0 {
		id, sec, ns, duration := number(), number(), number(), number()
		line, n := value(), number()
		if bad || id <= prev || id > h.last || ns < 0 || ns >= 1e9 || n < 0 || n > len(b) || n > maxArraySize {
			return "", errChildHistory
		}
		budget -= 96 + 16*n
		if budget < 0 {
			return "", errChildHistory
		}
		words := make([]string, n)
		for i := range words {
			words[i] = value()
			if bad {
				return "", errChildHistory
			}
		}
		h.events = append(h.events, shellEvent{id, line, time.Unix(int64(sec), int64(ns)), duration, words})
		prev = id
	}
	m.events = h
	m.eventInteractive = interactive == 1
	return rest, nil
}
