package main

import (
	"strings"
	"testing"
)

func TestGlobWordRecovery(t *testing.T) {
	for _, q := range []string{"(P[--])", "(P[one word]^P:two:)", "(nP:--:[2])"} {
		if qualifierAt("x"+q, 1, false) != q {
			t.Errorf("did not preserve %q", q)
		}
	}
	for _, body := range []string{"$(touch BAD)", "`touch BAD`", "$name", "a;b", "a|b", "a&b", "a>b", "a<b", "a\nb", "a\\b", "'a'", "\"a\""} {
		for _, q := range []string{"(P[" + body + "])", "(n:s/" + body + "/x/)"} {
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
	if err != nil || mods.null || mods.order != "" || strings.Join(mods.before, ",") != "OnN" || strings.Join(mods.after, ",") != "." {
		t.Fatalf("unexpected modifiers %+v: %v", mods, err)
	}
}
