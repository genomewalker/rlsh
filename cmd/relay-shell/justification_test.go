package main

import "testing"

func TestJustificationWidthBounds(t *testing.T) {
	for _, arg := range []string{"-Z1048577", "-L9999999999999999999999999", "-R3x"} {
		if _, err := declFlags("typeset", []string{arg}); err == nil {
			t.Errorf("accepted bad width %s", arg)
		}
	}
	for _, n := range []int{-1, maxJustifyWidth + 1} {
		if got := (justification{Mode: justifyRight, Width: n}).format("v", false); got != "v" {
			t.Errorf("invalid stored width %d changed value", n)
		}
	}
}
