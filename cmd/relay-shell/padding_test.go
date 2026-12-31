package main

import (
	"mvdan.cc/sh/v3/expand"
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
