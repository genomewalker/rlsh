package main

import (
	"mvdan.cc/sh/v3/expand"
	"strings"
	"testing"
)

func TestOccurrenceArithmetic(t *testing.T) {
	for _, raw := range []string{"(I:$(touch marker):)x", "(I:`id`:)x", "(I:n=2:)x", "(I:a[1]:)x",
		"(I:${n=2}:)x", "(l:${n:-4}:)x", "(l:($((2))):)x", "(l:(3:)x", "(r:1)2:)x",
		"(I:" + strings.Repeat("(", 65) + "1" + strings.Repeat(")", 65) + ":)x"} {
		if flagPrefix(raw) != "" {
			t.Fatalf("accepted unsafe flag %q", raw)
		}
	}
	cfg := &expand.Config{Env: expand.ListEnviron("n=3", "payload=$(touch marker)", "expr=1+1")}
	for _, raw := range []string{"(I:payload:)x", "(I:expr:)x", "(I:n++:)x", "(I:1/0:I:2:)x", "(I:2**40:)x"} {
		f, name := parseFlags(raw)
		if name != "x" || f.prepareOccurrence(cfg) == nil {
			t.Fatalf("expected rejected expression %q", raw)
		}
	}
	for _, raw := range []string{"(I:n-1:)x", "(I:-2:)x", "(I:1:I:$n-1:)x"} {
		f, name := parseFlags(raw)
		if name != "x" || f.prepareOccurrence(cfg) != nil || f.occurrence != 2 {
			t.Fatalf("expected second match %q", raw)
		}
	}
}
