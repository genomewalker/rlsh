package main

import (
	"strings"
	"testing"
)

func TestFlagSeparatorSyntax(t *testing.T) {
	for _, sep := range []string{"$(touch marker)", "\x60touch marker\x60", "\\$(touch marker)", "\\", "a\n$(touch marker)"} {
		bad := "(pj:" + sep + ":)a"
		if flagPrefix.MatchString(bad) {
			t.Fatalf("accepted unsafe separator %q", sep)
		}
		nested := "(C)$" + "{" + bad + "}"
		if nestedMask(nested, 0) != "" {
			t.Fatalf("masked unsafe nested separator %q", sep)
		}
	}
	for _, src := range []string{"(C)$" + "{x:-\\n}", "(C)$" + "{(pj:\\t:)x:-\\n}"} {
		if nestedMask(src, 0) != "" {
			t.Fatalf("allowed escape outside flag %q", src)
		}
	}
}

func TestWordCountWithoutMaterializingFields(t *testing.T) {
	s := strings.Repeat("a,", maxArraySize+1)
	sep := ","
	if got := wordCount([]string{s}, " ", &sep, false, false); got != maxArraySize+2 {
		t.Fatal(got)
	}
	if got := capitalizeWords("élÈVE_ŁÓDŹ-2FA"); got != "Élève_Łódź-2fa" {
		t.Fatal(got)
	}
}
