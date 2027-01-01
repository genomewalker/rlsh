package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// Each native sort callback must use the comparator for its own expansion.
func TestConcurrentGlobOrdering(t *testing.T) {
	for offset := 0; offset < 8; offset++ {
		t.Run(fmt.Sprint(offset), func(t *testing.T) {
			t.Parallel()
			input := []string{"c", "e", "d", "f", "b", "a", "h", "g", "k", "i", "j"}
			cmp := func(a, b string) int {
				rank := func(s string) int { return (int(s[0]-'a') + offset) % len(input) }
				return rank(a) - rank(b)
			}
			sortTiedGlobs(input, cmp)
			if !slices.IsSortedFunc(input, cmp) {
				t.Fatalf("offset %d: %v", offset, input)
			}
			slices.Sort(input)
			if strings.Join(input, "") != "abcdefghijk" {
				t.Fatalf("entries changed: %v", input)
			}
		})
	}
}
