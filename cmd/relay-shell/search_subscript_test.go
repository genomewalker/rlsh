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

func TestSearchRangeGuards(t *testing.T) {
	for _, raw := range []string{"1/0", "n++", "n=1", "2147483647+1", "$(echo bad)"} {
		if _, err := searchBounds(&expand.Config{Env: wordEnv{}}, nil, expand.Variable{}, raw, "(r)b"); err == nil {
			t.Errorf("accepted invalid endpoint %q", raw)
		}
	}
}
