package main

import (
	"slices"
	"testing"
)

func TestSortKeysKeepValuesAndTies(t *testing.T) {
	for _, tc := range []struct {
		flags       string
		input, want []string
	}{
		{"oi", []string{"z", "a", "A", "b", "B"}, []string{"a", "A", "b", "B", "z"}},
		{"Oi", []string{"z", "a", "A", "b", "B"}, []string{"z", "b", "B", "a", "A"}},
		// Treat each signed digit run as one number, even where comparing
		// whole strings pairwise in system Zsh produces a cycle.
		{"-", []string{"-10-1", "-100", "-10"}, []string{"-100", "-10", "-10-1"}},
	} {
		f := paramFlags{opts: tc.flags}
		original := slices.Clone(tc.input)
		got, err := f.apply(tc.input)
		if err != nil || !slices.Equal(got, tc.want) || !slices.Equal(original, tc.input) {
			t.Errorf("(%s) got %q, err %v, input after sort %q, want %q from %q", tc.flags, got, err, tc.input, tc.want, original)
		}
	}
}
