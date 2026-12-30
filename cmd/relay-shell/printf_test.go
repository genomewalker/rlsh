package main

import "testing"

func TestFormatLimits(t *testing.T) {
	for _, s := range []string{"%999999999999999999999999s", "%600000s", "%.*s", "%*d", "%0$s", "%3$s", "%n"} {
		p := formatPass{m: &machine{}, args: []string{"600000", "value"}}
		if _, err := p.run(s, 128); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
	p := formatPass{m: &machine{}, args: []string{"42"}}
	if _, err := p.run("%100sX", 32); err == nil {
		t.Error("exceeded aggregate limit")
	}
}

func TestFormatOperandsAreData(t *testing.T) {
	m := &machine{vars: map[string]string{"n": "3", "unused": "5", "text": "$(echo unsafe)"}}
	if env := m.formatOperands([]string{"%d", "n+n", "text"}); len(env) != 1 || env[0] != "n=3" {
		t.Fatal(env)
	}
	for _, s := range []string{"$(echo unsafe)", "n++", "n=42", "text"} {
		if _, err := m.formatNumber(s, false); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
	if m.vars["n"] != "3" {
		t.Fatal("modified operand")
	}
}
