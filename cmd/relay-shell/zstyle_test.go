package main

import (
	"slices"
	"testing"
)

func TestZstyleData(t *testing.T) {
	m := &machine{}
	if err := m.zstyle([]string{"*", "name", "$(false)", "a b", "; exit"}); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"-a", "C", "name", "bad[idx]"}, {"-g", "$(false)"}, {"-s", "C", "name", "pipestatus"}, {"-m", "C", "name"}, {"-a", "C", "name", "v", "extra"}, {"-e", "*"}, {"-g"}} {
		if m.zstyle(args) == nil {
			t.Fatal(args)
		}
	}
	m.assoc = map[string]map[string]string{"RLSH_STYLE": {"old": "kept"}}
	if m.zstyle([]string{"-a", "C", "name", "RLSH_STYLE"}) == nil || m.assoc["RLSH_STYLE"]["old"] != "kept" {
		t.Fatal("odd pair list changed destination")
	}
	if err := m.loadStyles("broken"); err == nil {
		t.Fatal("child header accepted")
	}
	v, ok, err := m.styleValues("C", "name")
	if err != nil || !ok || !slices.Equal(v, []string{"$(false)", "a b", "; exit"}) {
		t.Fatal(v, err)
	}
}
func TestZstyleEvalGuard(t *testing.T) {
	m := &machine{textDepth: 64}
	if err := m.zstyle([]string{"-e", "*", "recursive", "reply=(yes)"}); err != nil {
		t.Fatal(err)
	}
	if err := m.zstyle([]string{"-t", "C", "recursive"}); err == nil {
		t.Fatal("bypassed eval nesting limit")
	}
}
