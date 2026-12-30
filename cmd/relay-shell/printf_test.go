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

func TestFormatMixedMath(t *testing.T) {
	m := &machine{vars: map[string]string{"value": "1.75", "code": "1+2", "cmd": "$(echo unsafe)"}}
	for s, want := range map[string]float64{"value+1": 2.75, "(5/2)*1.5": 3, "3./2": 1.5, "1.5%1": 0.5} {
		got, e := m.formatNumber(s, true)
		if e != nil || got != want {
			t.Errorf("%s: got %v, %v, want %v", s, got, e, want)
		}
	}
	for _, s := range []string{"value++", "1.5+cmd", "code+1.5", "value=0.1", "1.5+$(echo unsafe)", "1.5+arr[1]", "1.5+(1/0)"} {
		if _, e := m.formatNumber(s, true); e == nil {
			t.Errorf("accepted %q", s)
		}
	}
}
