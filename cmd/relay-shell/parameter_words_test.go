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
		if testNestedMask(nested, 0) != "" {
			t.Fatalf("masked unsafe nested separator %q", sep)
		}
	}
	for _, src := range []string{"(C)$" + "{x:-\\n}", "(C)$" + "{(pj:\\t:)x:-\\n}"} {
		if testNestedMask(src, 0) != "" {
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

func TestNestedDefaultEscapes(t *testing.T) {
	for _, raw := range []string{
		"${x:-a\\}b}", "${x:-\\$name}", "${x:-a\\;b}", "${x:-a\\\\\\}b}",
	} {
		if got := testNestedMask(raw+"[1]}", 0); got != raw {
			t.Errorf("mask %q, want %q", got, raw)
		}
	}
	for _, raw := range []string{
		"${x:-a\\}tail}", "${x:-a\\;b; id}}", "${x:-a\\|b| id}}",
		"${x:-a\\}b}$(touch BAD)}", "${x:-a\\}b}tail}",
	} {
		if got := testNestedMask(raw, 0); got != "" {
			t.Errorf("masked malformed default %q as %q", raw, got)
		}
	}
}

func TestNestedBackslashPair(t *testing.T) {
	for _, suffix := range []string{"\\}", "$(touch marker)}", "`touch marker`}", "; id}", "| id}", "\n}"} {
		if testNestedMask("${x:-\\\\"+suffix, 0) != "" {
			t.Errorf("masked unsafe nested suffix %q", suffix)
		}
	}
}

func testNestedMask(src string, at int) string {
	var in commandInput
	in.source.WriteString(src)
	return in.nestedMask(at)
}

func TestNestedCommandBoundary(t *testing.T) {
	for _, raw := range []string{
		"${$(print x)tail}", "${$(print x); id}", "${$(print x}",
		"${$(print x)$(id)}", "${(j:$(id):)v}", "${x[$(id)]}",
		"${$(print x)/a/$(id)}", "${x:-$(id)}",
	} {
		if got := testNestedMask(raw, 0); got != "" {
			t.Errorf("unexpected mask %q for %q", got, raw)
		}
	}
	var in commandInput
	in.source.WriteString("${(U)$(print '})')}[2]}")
	budget := 1
	in.commandBudget = &budget
	if got := in.nestedMask(0); got != "" || budget != 0 {
		t.Errorf("ignored probe limit, got %q with %d remaining", got, budget)
	}
	if got := testNestedMask(in.source.String(), 0); got != "${(U)$(print '})')}" {
		t.Errorf("command mask ends at wrong delimiter: %q", got)
	}
}

func TestQuotedOperandBoundary(t *testing.T) {
	for _, raw := range []string{
		`"$(touch BAD)tail"}`, `"$(touch BAD)$(touch BAD)"}`,
		`"$(touch BAD)"x}`, `"$(touch BAD)}`, `"${x}suffix"}`,
	} {
		if got := testNestedMask(raw, 0); got != "" {
			t.Errorf("masked invalid quoted operand %q as %q", raw, got)
		}
	}
}

func TestNestedDefaultBoundary(t *testing.T) {
	for _, raw := range []string{
		"${x:-$(print 'a }')}", "${x:+a$(print b)c}", "${x:-a(z|a)}", "${x:-${y:-$(print a)}}",
		"${x:=\"a } b\"}", "${x:-$((1+2))}",
	} {
		if got := testNestedMask(raw+"[1]}", 0); got != raw {
			t.Errorf("default mask %q, want %q", got, raw)
		}
	}
	for _, raw := range []string{
		"${x:-a|id}}", "${x:-a(z|id}}", "${x:-a(z|x\\)}}",
		"${x:-$(print x)}tail}", "${x:-$(print x} }", "${x:-$(print a); id}}",
		"${x:-\"$(print a)}}", "${x:-$(print x)}$(id)}",
		strings.Repeat("${x:-", 17) + "$(id)" + strings.Repeat("}", 18),
	} {
		if got := testNestedMask(raw, 0); got != "" {
			t.Errorf("masked unsafe default %q as %q", raw, got)
		}
	}
}

func TestNestedApostropheBoundary(t *testing.T) {
	for _, tt := range []struct{ prefix, suffix, want string }{
		{`print "`, `}}"`, `(U)${x:-a'b}`},
		{`print "done" `, `}}`, ""},
		{`print "$(`, `}})"`, ""},
		{`print "`, `}tail}"`, ""},
		{`print "`, `}$(touch BAD)}"`, ""},
	} {
		prefix := tt.prefix + "${"
		src := prefix + "(U)${x:-a'b" + tt.suffix
		if got := testNestedMask(src, len(prefix)); got != tt.want {
			t.Errorf("mask for %q = %q, want %q", src, got, tt.want)
		}
	}
	// A malformed suffix must never admit a command from a default.
	if got := testNestedMask(`"${(U)${x:-a'b$(touch BAD)}tail}"`, 3); got != "" {
		t.Errorf("masked malformed operand as %q", got)
	}
}
