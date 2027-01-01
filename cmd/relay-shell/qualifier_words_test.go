package main

import (
	"os"
	"strings"
	"testing"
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
