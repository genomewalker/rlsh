package main

import (
	"mvdan.cc/sh/v3/expand"
	"strings"
	"testing"
)

func TestSearchFlagBounds(t *testing.T) {
	for _, raw := range []string{"1,(r)$(echo bad)", "(r)b,$(echo bad)", "1,(rn:foo=2:)a", "(in:$(echo bad):)a", "(ib:`echo bad`:)a", "(in:1;echo bad:)a", "(rn:foo=2:)a", "(in:1:)$(echo bad)", "(bn:1:)a", "(in:" + strings.Repeat("1", 4096) + ":)a"} {
		if got := searchSubscript("[" + raw + "]"); got != "" {
			t.Errorf("accepted unsafe or malformed search %.40q", raw)
		}
	}
	for _, raw := range []string{"(in:1/0:)a", "(ib:2147483647+1:)a", "(in:2**10000:)a"} {
		if _, err := parseSearch(raw, "iIrR", &expand.Config{}); err == nil {
			t.Errorf("accepted invalid arithmetic %q", raw)
		}
	}
}

func TestBracedSearchNameBounds(t *testing.T) {
	for _, raw := range []string{"${(q)$(echo bad)}", "${(b)x:-$(echo bad)}", "${(e)x}", "${a[1]}", "${(q)x", "${(q)" + strings.Repeat("x", 4096) + "}"} {
		if got := searchSubscript("[(I)" + raw + "]"); got != "" {
			t.Errorf("accepted unsafe or malformed search %.40q", raw)
		}
	}
}

func TestSearchRangeGuards(t *testing.T) {
	for _, raw := range []string{"1/0", "n++", "n=1", "2147483647+1", "$(echo bad)"} {
		if _, _, err := searchBounds(&expand.Config{Env: wordEnv{}}, nil, expand.Variable{}, raw, "(r)b"); err == nil {
			t.Errorf("accepted invalid endpoint %q", raw)
		}
	}
}

func TestWordSubscriptLimits(t *testing.T) {
	for _, raw := range []string{"(w)$(echo bad)", "(ws:$(echo bad):)1", "(wps:$(echo bad):)1", "(wps:${sep:-$(echo bad)}:)1", "(wps:`echo bad`:)1", "(wr)$(echo bad)", "(w)1,(w)$(echo bad)"} {
		if got := searchSubscript("[" + raw + "]"); got != "" {
			t.Errorf("accepted unsafe word subscript %q", raw)
		}
	}
	cfg := &expand.Config{Env: expand.ListEnviron("LC_ALL=C")}
	for _, f := range []searchFlags{{words: true}, {words: true, custom: true, separator: " "}, {words: true, custom: true}} {
		if _, _, err := f.spans(cfg, strings.Repeat("x ", maxArraySize+1)); err == nil {
			t.Errorf("unbounded word list for %+v", f)
		}
	}
	f := searchFlags{words: true, custom: true, separator: "\x83"}
	if _, _, err := f.spans(cfg, strings.Repeat("x\x83 ", maxArraySize)); err == nil {
		t.Error("unbounded escaped word list")
	}
	if got := spliceSearchIndex("é界ab界界bb界cd界", "X", 10, false); got != "é界abX\x95\x8c界bb界cd界" {
		t.Errorf("escaped index write got %q", got)
	}
}

func TestSearchSelectionBoundaries(t *testing.T) {
	for _, index := range []string{"$(echo bad)", "1+2", "i++", "1,$index", "1,2,3", "1;echo bad", "", "2`cmd`"} {
		if span, sel := searchSpan("[(K)$name][" + index + "]"); span != "(K)$name" || sel != "" {
			t.Errorf("accepted selection %q", index)
		}
	}
	if span, sel := searchSpan("[(I)[ab]*][-2,-1]:-none"); span != "(I)[ab]*][-2,-1" || sel != "-2,-1" {
		t.Errorf("wrong class or range %q %q", span, sel)
	}
}
