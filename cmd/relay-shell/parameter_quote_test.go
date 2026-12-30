package main

import "testing"

func TestQuoteModes(t *testing.T) {
	for _, raw := range []string{"bb", "bq", "qb", "q-q", "qq-", "qq+", "Qb", "Qq-"} {
		f, _ := parseFlags("(" + raw + ")x")
		if _, err := f.apply([]string{"abc"}); err == nil {
			t.Errorf("accepted incompatible flags %q", raw)
		}
	}
	if f, _ := parseFlags("(q-)x"); f.has("-") {
		t.Fatal("minimal quoting enabled signed sort")
	}
	for _, tc := range []struct {
		input string
		bytes bool
		want  string
	}{
		{"a'b c", false, "'a'\\''b c'"},
		{"a\\\t'\x01\x7f", false, "$'a\\\\\\t\\'\\C-A\\C-?'"},
		{"\x89\x8a\xad", true, "$'\\M-\\t\\M-\\n\\M--'"},
		{"日本語", false, "日本語"},
	} {
		if got := quoteMinimal(tc.input, true, tc.bytes); got != tc.want {
			t.Errorf("q+ %q = %q, want %q", tc.input, got, tc.want)
		}
	}
}
