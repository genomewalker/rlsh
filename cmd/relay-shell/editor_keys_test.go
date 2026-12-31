package main

import (
	"bufio"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func TestEditorKeys(t *testing.T) {
	var m machine
	for _, a := range [][]string{
		{"-s", "^X", "short", "^Xb", "long", "^Xr", "^Xr", "^Xt", "^Xb^M"},
		{"^Xa", "beginning-of-line"}, {"-r", "^Xc"},
	} {
		if err := m.bindkey(a); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		in, out string
		ready   bool
	}{
		{"\x18b\x18a\x18c", "long\x01", true},
		{"\x18b", "shortb", false},
		{"\x18q", "shortq", true},
		{"\x18\x03", "\x03", true},
		{"\x18t", "long\r", true},
		{"\x18rOK", "\x03OK", true},
		{"é\x1b[A🙂\r", "é\x1b[A🙂\r", true},
	} {
		// Force a new underlying read for every byte, including UTF-8.
		r := &editorInput{raw: bufio.NewReader(iotest.OneByteReader(strings.NewReader(c.in))), ready: func() bool { return c.ready }}
		r.configure(m.keys, m.widgets)
		b, err := io.ReadAll(io.LimitReader(r, 128))
		if err != nil || string(b) != c.out {
			t.Errorf("%q: got %q, %v; want %q", c.in, b, err, c.out)
		}
	}
}

func TestEditorChangeBetweenLines(t *testing.T) {
	r := &editorInput{raw: bufio.NewReader(strings.NewReader("a\rx\r"))}
	var m machine
	if err := m.bindkey([]string{"-s", "x", "old"}); err != nil {
		t.Fatal(err)
	}
	r.configure(m.keys, m.widgets)
	b := make([]byte, 2)
	if _, err := io.ReadFull(r, b); err != nil || string(b) != "a\r" {
		t.Fatalf("first: %q, %v", b, err)
	}
	if err := m.bindkey([]string{"-s", "x", "new"}); err != nil {
		t.Fatal(err)
	}
	r.configure(m.keys, m.widgets)
	rest, err := io.ReadAll(r)
	if err != nil || string(rest) != "new\r" {
		t.Fatalf("second: %q, %v", rest, err)
	}
}
