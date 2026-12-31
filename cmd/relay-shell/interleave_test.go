package main

import (
	"strings"
	"testing"
)

func TestInterleaveBounds(t *testing.T) {
	many := make([]string, maxArraySize/2+1)
	one := []string{"a"}
	if _, err := interleave(many, one, true); err == nil {
		t.Fatal("cycled beyond field limit")
	}
	if got, err := interleave(many, one, false); err != nil || len(got) != 2 {
		t.Fatal("short interleave rejected")
	}
	if _, err := interleave(many[:maxArraySize/2], []string{strings.Repeat("x", 513)}, true); err == nil {
		t.Fatal("cycled beyond byte limit")
	}
}
