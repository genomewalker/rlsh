//go:build cgo && (darwin || linux)

package main

import (
	"slices"
	"strings"
	"testing"
)

func TestSortLocaleKeys(t *testing.T) {
	prefix := strings.Repeat("x", 450)
	input := []string{prefix + "z", prefix + "A", prefix + "a"}
	f := paramFlags{opts: "o", collate: "en_US.UTF-8"}
	values := slices.Clone(input)
	f.sortValues(values)
	if slices.Equal(values, []string{input[1], input[2], input[0]}) {
		t.Skip("en_US.UTF-8 unavailable or uses byte order")
	}
	if !slices.Equal(values, []string{input[2], input[1], input[0]}) {
		t.Fatal("unexpected locale order for long strings")
	}
	for _, val := range []string{"z\x00more", "aa\x00"} {
		words := []string{"a", "A", val}
		f.sortValues(words)
		if !slices.IsSorted(words) {
			t.Fatal("mixed locale and byte keys for NUL input")
		}
	}
}
