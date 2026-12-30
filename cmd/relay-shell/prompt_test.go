package main

import (
	"strings"
	"testing"
	"time"
)

func TestPromptData(t *testing.T) {
	p := promptContext{Percent: true, Status: 7, Dir: "/%n/$(not-a-command)", Source: "rlsh", Term: "xterm-256color"}
	for src, want := range map[string]string{
		"%(?.ok.%(7?.%/.wrong))":      p.Dir,
		"%N:%?":                       "rlsh:7",
		"%F{42}ok%f":                  "\x1b[38;5;42mok\x1b[39m",
		"%F{#a1B2c3}ok%f":             "\x1b[38;2;161;178;195mok\x1b[39m",
		"%D{}":                        "",
		"%99999999999999999999/":      p.Dir,
		"%(":                          "",
		strings.Repeat("%(?.", 10000): "",
	} {
		if got := p.render(src); got != want {
			t.Errorf("%.40q: got %q want %q", src, got, want)
		}
	}
	p.Columns = 10
	for src, want := range map[string]string{
		"%3>+>猫猫猫":                            "猫+",
		"%4<+<猫猫猫":                            "+猫",
		"%4>+>ábcde":                         "ábc+",
		"%5<..<%F{red}abcdef%f":               ".." + "\x1b[31mdef\x1b[39m",
		"%5>..>%F{red}abcdef%f":               "\x1b[31mabc..\x1b[39m",
		"%5>..>%/":                            "/%n..",
		"%F{red}猫%(2l.t.f)%f":                 "\x1b[31m猫t\x1b[39m",
		"%5<abc%?":                            "abc%?",
		"%3>+>" + strings.Repeat("x", 100000): "xx+",
	} {
		if got := p.render(src); got != want {
			t.Errorf("%.40q: got %.80q want %q", src, got, want)
		}
	}
	p.Columns = 0
	if got := p.render("%F{red}abc%f%(2l.t.f)"); got != "\x1b[31mabc\x1b[39mf" {
		t.Fatalf("zero columns: %q", got)
	}
	tm := time.Date(2026, 12, 30, 21, 4, 8, 0, time.UTC)
	if got := promptDate(tm, 'D', "%Y-%m-%d %H:%M:%S"); got != "2026-12-30 21:04:08" {
		t.Fatal(got)
	}
}
