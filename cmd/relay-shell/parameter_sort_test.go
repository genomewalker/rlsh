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
		// Zsh sees -10-1 before -100, -100 before -10, and -10 before -10-1.
		{"-", []string{"-10-1", "-100", "-10"}, []string{"-10-1", "-100", "-10"}},
		{"-", []string{"-100", "-10-1"}, []string{"-10-1", "-100"}},
		{"-", []string{"-10", "-100"}, []string{"-100", "-10"}},
		{"-", []string{"-10-1", "-10"}, []string{"-10", "-10-1"}},
		{"-", []string{"-10-", "-100"}, []string{"-100", "-10-"}},
	} {
		f := paramFlags{opts: tc.flags}
		original := slices.Clone(tc.input)
		got, err := f.apply(tc.input)
		if err != nil || !slices.Equal(got, tc.want) || !slices.Equal(original, tc.input) {
			t.Errorf("(%s) got %q, err %v, input after sort %q, want %q from %q", tc.flags, got, err, tc.input, tc.want, original)
		}
	}
}
