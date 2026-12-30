package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func writeCompletionFixture(t *testing.T, name string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(name, nil, mode); err != nil {
		t.Fatal(err)
	}
}

func checkCompletion(t *testing.T, m *machine, line string, offset int, want ...string) {
	t.Helper()
	chars := []rune(line)
	candidates, gotOffset := m.Do(chars, len(chars))
	var got []string
	for _, suffix := range candidates {
		got = append(got, string(suffix))
	}
	if !reflect.DeepEqual(got, want) || gotOffset != offset {
		t.Errorf("completion for %q = %q, %d; want %q, %d", line, got, gotOffset, want, offset)
	}
}

func TestCompletionCommands(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	t.Chdir(t.TempDir())
	t.Setenv("PATH", first+string(os.PathListSeparator)+second)
	for _, dir := range []string{first, second} {
		writeCompletionFixture(t, filepath.Join(dir, "test-complete"), 0700)
	}
	writeCompletionFixture(t, filepath.Join(first, "test-comment"), 0600)
	if err := os.Mkdir(filepath.Join(first, "test-company"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(first, "test-complete"), filepath.Join(second, "test-link")); err != nil {
		t.Fatal(err)
	}
	writeCompletionFixture(t, filepath.Join(first, "print"), 0700)
	m := &machine{
		aliases:   map[string][]string{"test-complete": {"print"}, "print": {"pwd"}},
		functions: map[string]function{"test-complete": {}, "print": {}},
	}
	checkCompletion(t, m, "test-com", 8, "plete")
	checkCompletion(t, m, "  test-com", 8, "plete")
	checkCompletion(t, m, "print hi|test-com", 8, "plete")
	checkCompletion(t, m, "print hi | test-l", 6, "ink")
	checkCompletion(t, m, "print '|test-com", 10)
	checkCompletion(t, m, "print hi && test-com", 8, "plete")
	checkCompletion(t, m, "prin", 4, "t", "tf")
	checkCompletion(t, m, "print hi | work  bri", 3, "ef")
	checkCompletion(t, m, "agent sta", 3, "tus")

	chars := []rune("test-com | print")
	got, offset := m.Do(chars, 8)
	if len(got) != 1 || string(got[0]) != "plete" || offset != 8 {
		t.Errorf("completion before whitespace = %q, %d", got, offset)
	}
	if got, _ := m.Do(chars, 4); len(got) != 0 {
		t.Errorf("completion inside a word = %q", got)
	}
}

func TestCompletionFiles(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, name := range []string{
		"report final.txt", ".report", "plain", "café notes",
		"payload; touch INJECTED", "quoted$(touch INJECTED)", "author's notes",
		"control\x1bname",
	} {
		writeCompletionFixture(t, name, 0600)
	}
	if err := os.Mkdir(".secret dir", 0700); err != nil {
		t.Fatal(err)
	}
	writeCompletionFixture(t, ".secret dir/local command", 0700)
	writeCompletionFixture(t, ".secret dir/local text", 0600)
	m := &machine{}
	checkCompletion(t, m, "cat rep", 3, "ort\\ final.txt")
	checkCompletion(t, m, "cat report\\ f", 9, "inal.txt")
	checkCompletion(t, m, "cat report\\", 7, " final.txt")
	checkCompletion(t, m, "cat \"report f", 9, "inal.txt\"")
	checkCompletion(t, m, "cat 'au", 3, "thor'\\''s notes'")
	checkCompletion(t, m, "cat café", 4, "\\ notes")
	checkCompletion(t, m, "cat .", 1, "report", "secret\\ dir/")
	checkCompletion(t, m, "cat .secret\\ dir/loc", 16, "al\\ command", "al\\ text")
	checkCompletion(t, m, "./.secret\\ dir/loc", 18, "al\\ command")
	checkCompletion(t, m, "cat r", 1, "eport\\ final.txt")
	checkCompletion(t, m, "cat>rep", 3, "ort\\ final.txt")
	checkCompletion(t, m, "cat pay", 3, "load\\;\\ touch\\ INJECTED")
	checkCompletion(t, m, "cat \"quo", 4, "ted\\$(touch INJECTED)\"")
	checkCompletion(t, m, "cat ctrl", 4)
	checkCompletion(t, m, "cat control", 7)
	checkCompletion(t, m, "cat $(touch INJECTED) rep", 0)
	checkCompletion(t, m, "cat plain # rep", 0)
}
