package main

import (
	"strings"
	"testing"
)

func TestFlagSeparatorSyntax(t *testing.T) {
	for _, sep := range []string{"$(touch marker)", "\x60touch marker\x60", "\\$(touch marker)", "\\", "a\n$(touch marker)"} {
		bad := "(pj:" + sep + ":)a"
		if flagPrefix(bad) != "" {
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

func TestFlagArgumentDelimiters(t *testing.T) {
	for _, raw := range []string{
		"(j[abc)x", "(l(3)(x)x", "(s<a])x", "(j[a\n])x", "(j[\\])x",
		"(l[3]::)x", "(g[bad])x", "(Z<x>)x", "(I[n=1])x",
		"(j[$(touch marker)])x", "(pj|$[value++]|)x", "(pj|${value=1}|)x", "(l(3)(`id`))x",
		"(I<$((1))>)x", "(s(\\$x))x", "(r[4][ok][$(id)])x",
	} {
		if flagPrefix(raw) != "" {
			t.Errorf("masked malformed or unsafe argument %q", raw)
		}
	}
	for _, raw := range []string{"(pj|$value|)", "(j[:])", "(r(3)(-)(+)U)", "(I<2>q-)", "(Z|cn|s[,])", "(pj;\\t;)", "(l:4::.:r[6][-])"} {
		if got := flagPrefix(raw + "x"); got != raw {
			t.Errorf("prefix %q, want %q", got, raw)
		}
		if _, name := parseFlags(raw + "x"); name != "x" {
			t.Errorf("argument consumed wrong number of bytes in %q", raw)
		}
	}
}

func TestFlagJoinBound(t *testing.T) {
	sep := strings.Repeat("x", 1025)
	if _, err := (paramFlags{join: &sep}).apply(make([]string, maxArraySize)); err == nil {
		t.Fatal("accepted oversized repeated separator")
	}
}

func TestNestedBackslashPair(t *testing.T) {
	for _, suffix := range []string{"\\}", "$(touch marker)}", "`touch marker`}", "; id}", "| id}", "\n}"} {
		if nestedMask("${x:-\\\\"+suffix, 0) != "" {
			t.Errorf("masked unsafe nested suffix %q", suffix)
		}
	}
}
