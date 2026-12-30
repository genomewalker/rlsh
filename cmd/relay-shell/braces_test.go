package main

import (
	"mvdan.cc/sh/v3/syntax"
	"testing"
)

func TestBraceRangeBounds(t *testing.T) {
	for _, s := range []string{"{-9223372036854775808..9223372036854775807}", "{1..999999999}"} {
		if _, err := braceWords(&syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{Value: s}}}); err == nil {
			t.Errorf("%s exceeded expansion limit without error", s)
		}
	}
	for _, s := range []string{"9223372036854775806..9223372036854775807", "-9223372036854775807..-9223372036854775808"} {
		count := 0
		ok, err := braceSequence(s, func(string) error { count++; return nil })
		if !ok || err != nil || count != 2 {
			t.Errorf("%s: count %d, err %v", s, count, err)
		}
	}
}
