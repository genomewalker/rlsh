package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAutoloadBoundaries(t *testing.T) {
	dir := t.TempDir()
	m := &machine{arrays: map[string][]string{"fpath": {dir}}}
	for _, name := range []string{"10;echo", "2$(id)", "3\nprint", "4/../5", "../bad", ".", "..", "../bad.sh", "bad.sh;echo", "bad.sh$(id)", "one/../bad.sh", "bad;echo", "bad\nname", "/tmp/bad;echo", "/tmp/bad\nname", "a/../bad", "one/bad;echo", "/tmp/bad;echo/", "one/$(id)", "one/bad\nname", "/tmp/a\x00b/x", "$(id)", "x()"} {
		if err := m.autoload([]string{"-Uz", name}); err == nil {
			t.Fatalf("accepted unsafe name %q", name)
		}
	}
	for _, name := range []string{"one/10", "./one/foo", "one/_todo.sh", "one/foo", "/tmp/"} {
		if err := m.autoload([]string{"-Uz", name}); err != nil {
			t.Fatal(err)
		}
		if _, ok := m.lazy[name]; !ok || functionName.MatchString(name) {
			t.Fatalf("path %q must be an opaque lookup key", name)
		}
	}
	if err := m.autoload([]string{"-Uz", "/tmp/x"}); err != nil {
		t.Fatal(err)
	}
	if _, unsafe := m.lazy["/tmp/x"]; unsafe || m.lazy["x"].dir != "/tmp" || functionName.MatchString("/tmp/x") {
		t.Fatal("absolute operand must keep the path out of the function name")
	}
	if err := m.autoload([]string{"-Uz", "try-again"}); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "try-again")
	if err := os.WriteFile(file, []byte("print ignored\nif true; then\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.loadFunction("try-again"); err == nil || m.procedures["try-again"] != nil {
		t.Fatal("cached incomplete body")
	}
	if err := os.WriteFile(file, []byte("return 3\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.loadFunction("try-again"); err != nil {
		t.Fatal(err)
	}
}
func TestNativeOptionsAtomic(t *testing.T) {
	m := &machine{nounset: true}
	before := m.options()
	if err := m.setOptions([]string{"+u", "-o", "globdots", "-o", "unsupported"}); err == nil || m.options() != before {
		t.Fatal("unsupported option partially applied")
	}
}

func TestChildAutoloadPaths(t *testing.T) {
	var m machine
	m.restoreAutoloads(map[string]childAutoload{
		"one/foo":    {Mode: "z", Unalias: true},
		"one/bar":    {Mode: "z;echo"},
		"one/../foo": {},
		"bad;echo/":  {},
	})
	if spec := m.lazy["one/foo"]; len(m.lazy) != 1 || spec.mode != "z" || !spec.unalias {
		t.Fatalf("invalid restored paths: %v", m.lazy)
	}
	for _, raw := range []string{`{"../foo":"e30="}`, `{"one/x;echo":"e30="}`, `{"one/x":"ew=="}`, `{"foo":"e30="}`} {
		if err := m.restorePathBodies(raw); err == nil || len(m.procedures) > 0 {
			t.Fatalf("accepted malformed path body %q", raw)
		}
	}
}
