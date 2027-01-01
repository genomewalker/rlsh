package main

import (
	"os"
	"strings"
	"testing"

	"mvdan.cc/sh/v3/expand"
)

func TestGlobWordRecovery(t *testing.T) {
	for _, q := range []string{"(P[--])", "(P[one word]^P:two:)", "(nP:--:[2])", "(Nu[one word])", "(g/staff/.)"} {
		if qualifierAt("x"+q, 1, false) != q {
			t.Errorf("did not preserve %q", q)
		}
	}
	for _, body := range []string{"$(touch BAD)", "`touch BAD`", "$name", "a;b", "a|b", "a&b", "a>b", "a<b", "a\nb", "a\\b", "'a'", "\"a\""} {
		for _, q := range []string{"(P[" + body + "])", "(Nf[" + body + "])", "(Nu[" + body + "])", "(g/" + body + "/)", "(f:" + body + ":)", "(n:s/" + body + "/x/)"} {
			if qualifierAt("x"+q, 1, false) != "" || qualifierSuffix.MatchString("x"+q) {
				t.Errorf("accepted shell syntax in %q", q)
			}
		}
	}
	if _, err := parseGlobModifiers("(P[open)", globModifiers{}); err == nil {
		t.Error("accepted unterminated word")
	}
	// A word that looks like another qualifier remains one literal argument.
	mods, err := parseGlobModifiers("(P:OnN:^P[.])", globModifiers{})
	if err != nil || mods.null || len(mods.order) != 0 || strings.Join(mods.before, ",") != "OnN" || strings.Join(mods.after, ",") != "." {
		t.Fatalf("unexpected modifiers %+v: %v", mods, err)
	}
}

type globTestMode struct {
	os.FileInfo
	mode os.FileMode
}

func (f globTestMode) Mode() os.FileMode { return f.mode }

func TestGlobSpecialFiles(t *testing.T) {
	// Exercise positive socket and block-device matches without requiring
	// a listening server or any particular device nodes on the host.
	for _, tc := range []struct {
		mode    os.FileMode
		matches string
	}{
		{os.ModeSocket, "="}, {os.ModeDevice, "% %b"}, {os.ModeDevice | os.ModeCharDevice, "% %c"},
		{os.ModeNamedPipe, "p"}, {os.ModeSetuid | os.ModeSetgid | os.ModeSticky, "s S t"},
	} {
		for _, q := range strings.Fields("= % %b %c p s S t") {
			mods, err := parseGlobModifiers("("+q+")", globModifiers{})
			if err != nil {
				t.Fatal(err)
			}
			want := strings.Contains(" "+tc.matches+" ", " "+q+" ")
			if got := mods.clauses[0][0].matches("", globTestMode{mode: tc.mode}); got != want {
				t.Errorf("%v (%s) got %t, want %t", tc.mode, q, got, want)
			}
		}
	}
}

// A limit is a traversal stop, even if a recursive component could
// descend further. Count accepted files, skipping the earlier directory.
func TestGlobLimitStopsTraversal(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("a", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("b", nil, 0600); err != nil {
		t.Fatal(err)
	}
	reads := 0
	cfg := &expand.Config{ReadDir2: func(path string) ([]os.DirEntry, error) {
		reads++
		if path != "." || reads > 1 {
			t.Fatalf("unexpected directory read %q after match", path)
		}
		return os.ReadDir(path)
	}}
	mods, err := parseGlobModifiers("(.Y1)", globModifiers{})
	if err != nil {
		t.Fatal(err)
	}
	parts := []globComponent{{expr: "**"}, {expr: "*"}}
	got, err := walkGlob(cfg, parts, true, true, mods)
	if err != nil || len(got) != 1 || got[0] != "b" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestGlobSymlinkCycleIsBranchLocal(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("dir", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("dir/file", nil, 0600); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{"a": "dir", "b": "dir", "dir/up": "..", "dir/self": ".", "bad": "missing"} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	for op, want := range map[string]string{"**": "dir/file", "***": "a/file b/file dir/file"} {
		reads := 0
		cfg := &expand.Config{ReadDir2: func(path string) ([]os.DirEntry, error) {
			reads++
			if reads > 4 {
				t.Fatalf("%s revisited a directory via %q", op, path)
			}
			return os.ReadDir(path)
		}}
		got, err := walkGlob(cfg, []globComponent{{expr: op}, {expr: "file"}}, false, false, globModifiers{})
		if err != nil || strings.Join(got, " ") != want {
			t.Errorf("%s got %q, %v, want %q", op, got, err, want)
		}
	}
}
