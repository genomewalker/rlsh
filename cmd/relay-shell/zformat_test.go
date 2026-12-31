package main

import (
	"strings"
	"testing"
)

func TestZformatBounds(t *testing.T) {
	m := &machine{vars: map[string]string{"v": "kept"}}
	for _, f := range []string{"%999999999999999a", strings.Repeat("%(a.", 66) + "x" + strings.Repeat(".y)", 66), "%(a.yes", strings.Repeat("%524288a", 33)} {
		if err := m.zformat([]string{"-F", "v", f, "a:ok"}); err == nil || m.vars["v"] != "kept" {
			t.Fatal("unbounded or partial format result")
		}
	}
	if _, err := alignZformat(strings.Repeat("x", maxFormatField), strings.Fields(strings.Repeat("a:b ", 33)), false); err == nil {
		t.Fatal("unbounded alignment")
	}
}

func TestZformatArithmeticData(t *testing.T) {
	m := &machine{vars: map[string]string{"v": "kept"}}
	if err := m.zformat([]string{"-f", "v", "%(a.y.n)", "a:$(echo 1)"}); err == nil || m.vars["v"] != "kept" {
		t.Fatal("accepted command substitution in a math spec")
	}
}
