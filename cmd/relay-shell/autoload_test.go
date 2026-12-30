package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAutoloadBoundaries(t *testing.T) {
	dir := t.TempDir()
	m := &machine{arrays: map[string][]string{"fpath": {dir}}}
	for _, name := range []string{"../bad", "bad;echo", "bad\nname", "/tmp/x", "$(id)", "x()"} {
		if err := m.autoload([]string{"-Uz", name}); err == nil {
			t.Fatalf("accepted unsafe name %q", name)
		}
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
