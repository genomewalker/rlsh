package main

import (
	"io"
	"os"
	"strings"
	"testing"
)

// Run a program in-process with only builtins, capturing what print writes.
func runCaseProgram(t *testing.T, src string, args ...string) (string, int, error) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	exe, _ := os.Executable()
	m := &machine{exe: exe, zero: "rlsh", args: args, jobs: map[int]*job{}}
	done := make(chan string)
	go func() { b, _ := io.ReadAll(r); done <- string(b) }()
	perr := m.program(src, false)
	os.Stdout = old
	w.Close()
	return <-done, m.status, perr
}

func TestCaseMatching(t *testing.T) {
	for _, tc := range []struct {
		name, src, out string
		status         int
	}{
		{"first match wins", "case abc in a*) print one;; *c) print two;; esac", "one\n", 0},
		{"alternatives", "case $1 in x|y|beta) print alt;; *) print other;; esac", "alt\n", 0},
		{"question and class", "case $1 in b?t[a-c]) print glob;; esac", "glob\n", 0},
		{"quoted star is literal", `case $1 in "*") print star;; *) print any;; esac`, "any\n", 0},
		{"escaped star is literal", `case '*' in \*) print star;; esac`, "star\n", 0},
		{"variable wildcard stays literal", `P='b*'; case beta in "$P") print lit;; $P) print glob;; *) print fallback;; esac`, "fallback\n", 0},
		{"literal wildcard value", `P='b*'; case 'b*' in $P) print literal;; esac`, "literal\n", 0},
		{"source wildcard after variable", `P='b*'; case beta in "$P"*) print wrong;; b*) print source;; esac`, "source\n", 0},
		{"subject is not split", `V='a b'; case $V in 'a b') print whole;; esac`, "whole\n", 0},
		{"no match is status zero", "false; case z in a) print no;; esac", "", 0},
		{"body status", "case a in a) false;; esac", "", 1},
		{"empty body", "false; case a in a) ;; esac", "", 0},
		{"lone bracket matches itself", "case '[' in [) print bracket;; esac", "bracket\n", 0},
		{"slash matched by star", "case a/b/c in a*c) print path;; esac", "path\n", 0},
		{"multiline", "case $1 in\n  beta)\n    print first\n    print second\n    ;;\nesac\nprint after", "first\nsecond\nafter\n", 0},
		{"break inside case", "for x in a b c; do case $x in b) break;; esac; print $x; done", "a\n", 0},
		{"continue inside case", "for x in a b c; do case $x in b) continue;; esac; print $x; done", "a\nc\n", 0},
		{"nested", "case a in a) case b in b) print inner;; esac;; esac", "inner\n", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, status, err := runCaseProgram(t, tc.src, "beta")
			if err != nil {
				t.Fatalf("program error: %v", err)
			}
			if out != tc.out || status != tc.status {
				t.Fatalf("got %q status %d, want %q status %d", out, status, tc.out, tc.status)
			}
		})
	}
}

func TestCaseContinuation(t *testing.T) {
	for op, want := range map[string]string{";&": "ran\nnext\n", ";|": "ran\nmatched\n"} {
		out, status, err := runCaseProgram(t, "case a in a) print ran"+op+" b) print next;; a) print matched;; esac")
		if err != nil || status != 0 || out != want {
			t.Fatalf("%s: got %q status %d err %v", op, out, status, err)
		}
	}
	out, status, err := runCaseProgram(t, "case a in a) print ran;;& b) print next;; esac")
	if err != nil || status != 1 || out != "" {
		t.Fatalf("expected rejection before execution, got %q status %d err %v", out, status, err)
	}
}

func TestCaseLazyPatterns(t *testing.T) {
	// The second pattern would fail to expand; it must never be reached.
	out, status, err := runCaseProgram(t, "case a in a) print hit;; ${UNSET_CASE_VAR?boom}) print bad;; esac")
	if err != nil || out != "hit\n" || status != 0 {
		t.Fatalf("got %q status %d err %v", out, status, err)
	}
	if strings.Contains(out, "bad") {
		t.Fatal("later pattern ran")
	}
}
