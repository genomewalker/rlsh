package main

import (
	"mvdan.cc/sh/v3/expand"
	"strings"
	"testing"
)

func TestPaddingBounds(t *testing.T) {
	for _, raw := range []string{"(l:$(id):)v", "(r:4::$(id):)v", "(l:5::a::`id`:)v"} {
		if flagPrefix.MatchString(raw) {
			t.Fatalf("accepted unsafe flag %q", raw)
		}
	}
	cfg := &expand.Config{Env: expand.ListEnviron("LC_ALL=C")}
	for _, raw := range []string{"(l:1048577:)v", "(r:9999999999999999:)v", "(l:w++:)v", "(l:1048576:)v"} {
		f, name := parseFlags(raw)
		if name != "v" {
			t.Fatal(raw)
		}
		size := 1
		if raw == "(l:1048576:)v" {
			size = 17
		}
		if _, err := f.pad(cfg, " ", make([]string, size)); err == nil {
			t.Fatalf("accepted invalid or oversized padding %q", raw)
		}
	}
}

func TestDisplayPaddingBounds(t *testing.T) {
	cfg := &expand.Config{Env: expand.ListEnviron("LC_ALL=en_US.UTF-8")}
	f, _ := parseFlags("(ml:1048576::a" + strings.Repeat("\u0301", 64) + ":)x")
	if _, err := f.pad(cfg, " ", []string{""}); err == nil {
		t.Fatal("unbounded combining marks in padding")
	}
	for _, tc := range []struct{ flag, value, want string }{
		{"(ml:4::界:)x", "", "界界"},
		{"(mr:5::́:)x", "a", "a"},
		{"(ml:1:)x", "a\t\nb", "b"},
		{"(mr:2:)x", "a\xffb", "a\xff"},
	} {
		f, _ := parseFlags(tc.flag)
		out, err := f.pad(cfg, " ", []string{tc.value})
		if err != nil || len(out) != 1 || out[0] != tc.want {
			t.Errorf("%s %q: got %q, %v", tc.flag, tc.value, out, err)
		}
	}
}
