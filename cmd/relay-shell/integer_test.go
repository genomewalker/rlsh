package main

import (
	"strings"
	"testing"
)

func TestIntegerInput(t *testing.T) {
	m := &machine{vars: map[string]string{"other": "1+2", "old": "8"}}
	for _, bad := range []string{"$(touch bad)", "old++", "old=5", "other", "a[2]", "1;echo bad", "1/0", "1+", strings.Repeat("(", 70) + "1" + strings.Repeat(")", 70), strings.Repeat("2", 4097)} {
		if err := m.assign("old", bad, arithmeticKind); err == nil || m.vars["old"] != "8" {
			t.Fatalf("accepted unsafe expression %q", bad)
		}
	}
	if err := m.assign("strict", "2+3", "int"); err == nil {
		t.Fatal("strict bind accepted arithmetic")
	}
}
