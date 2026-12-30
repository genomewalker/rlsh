package main

import (
	"slices"
	"strings"
	"testing"
)

func TestCommandTextLimits(t *testing.T) {
	f := paramFlags{opts: "z"}
	if _, err := f.apply([]string{strings.Repeat("x ", maxArraySize), "x"}); err == nil {
		t.Fatal("combined field limit ignored")
	}
	if _, err := commandText(strings.Repeat("$(", 129), true, maxArraySize); err == nil {
		t.Fatal("nesting limit ignored")
	}
	if words, err := commandText("a|b", true, 3); err != nil || !slices.Equal(words, []string{"a", "|", "b"}) {
		t.Fatal(words, err)
	}
	if _, err := commandText("a|b", true, 2); err == nil {
		t.Fatal("operator not counted")
	}
}
func TestCommandTextLines(t *testing.T) {
	words, err := commandText("a\\\nb\n'c\nd'\ne", true, 8)
	if err != nil || !slices.Equal(words, []string{"ab", ";", "'c\nd'", ";", "e"}) {
		t.Fatal(words, err)
	}
}
