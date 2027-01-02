package main

import (
	"strings"
	"testing"
)

func TestIntegerInput(t *testing.T) {
	m := &machine{vars: map[string]string{"other": "1+2", "old": "8"}}
	for _, bad := range []string{"$(touch bad)", "old++", "old=5", "other", "a[2]", "1;echo bad", "1/0", "1+", strings.Repeat("(", 70) + "1" + strings.Repeat(")", 70), strings.Repeat("2", 4097)} {
		if err := m.assign("old", bad, arithmeticKind); err == nil || m.vars["old"] != "8" {
			t.Fatalf("accepted unsafe expression %q", bad)
		}
	}
	if err := m.assign("strict", "2+3", "int"); err == nil {
		t.Fatal("strict bind accepted arithmetic")
	}
}

func TestRejectedBackgroundArithmetic(t *testing.T) {
	m := &machine{vars: map[string]string{"n": "3"}}
	if err := m.program("print $((++n)) >out$((++n)) &", false); err != nil || m.status == 0 || m.vars["n"] != "3" {
		t.Fatalf("rejected background: status %d, n=%q, err=%v", m.status, m.vars["n"], err)
	}
}

func TestZshArithmeticPrecedence(t *testing.T) {
	const ten = "+1+1+1+1+1+1+1+1+1+1"
	for _, tc := range []struct{ src, want string }{
		{`f() { print $((1+2<<1)) $((2**2<<1)) $((2*1e+1>>2)); }; f; setopt C_PRECEDENCES; f; unsetopt cprecedences; f`, "5 16 4\n6 8 5\n5 16 4\n"},
		{`f() { setopt localoptions cprecedences; print $((1+2<<1)); }; f; print $((1+2<<1))`, "6\n5\n"},
		{"print $((1" + ten + ten + ten + ten + ten + ten + ten + "<<1))", "72\n"},
		{`print $((1+1<<1)) $(((1+1)<<1)) $((2**2<<1)) $((2*1e+1>>2))`, "3 4 16 4\n"},
		{`a=(a b c d); ((a[1+1<<1]=17)); print "$a" "${a[1+1<<1]}"`, "a b 17 d 17\n"},
		{`f() { print $((1+$1<<1)); }; f 1; f 2`, "3\n5\n"},
		{`i=0; print $((0 && (++i+1<<2))) "$i"`, "0 0\n"},
	} {
		out, status, err := runCaseProgram(t, tc.src)
		if err != nil || status != 0 || out != tc.want {
			t.Errorf("%s: got %q status %d err %v", tc.src, out, status, err)
		}
	}
}

func TestArithmeticElementBound(t *testing.T) {
	for _, expr := range []string{"1 ? key : 2", "key == 1", "1 && key", "1 ? (i=2) : 1", "1 ? i++ : 1", "1 ? 1<<32 : 1"} {
		src := "a=(4 5); i=1; key='i++'; ((a[" + expr + "]=9)); print -r -- \"$i\" \"$a[@]\""
		out, status, err := runCaseProgram(t, src)
		if err != nil || status != 0 || out != "1 4 5\n" {
			t.Errorf("%s: got %q status %d err %v", src, out, status, err)
		}
	}
}

func TestArithmeticExpansionGuards(t *testing.T) {
	m := &machine{vars: map[string]string{"n": "3"}}
	if err := m.program("print $((n=2#99)) || n=9", false); err != nil || m.status != 1 || m.vars["n"] != "3" {
		t.Fatalf("invalid base digit: status %d, n=%q, err=%v", m.status, m.vars["n"], err)
	}
	// A failed expansion aborts the list before || and preserves the dividend.
	div := &machine{vars: map[string]string{"n": "3"}}
	if err := div.program("print $((n/=0)) || n=9", false); err != nil || div.status != 1 || div.vars["n"] != "3" {
		t.Fatalf("division by zero: status %d, n=%q, err=%v", div.status, div.vars["n"], err)
	}
	for _, tc := range []struct{ src, want string }{
		{`a=(one two); print $((a++)) || print "$a"`, "one two\n"},

		{`n=3; a='n++'; print $((a)) $n`, "0 3\n"},
		{`n=3; print $((0 && ++n)) $((1 || n++)) $n`, "0 1 3\n"},
	} {
		out, status, err := runCaseProgram(t, tc.src)
		if err != nil || status != 0 || out != tc.want {
			t.Errorf("%s: got %q status %d err %v", tc.src, out, status, err)
		}
	}
}

func TestIntegerLiteralLimits(t *testing.T) {
	for _, s := range []string{"16#-gg", "16#-ff;exit", "16#-ff+n++", "16#-$(echo f)", "16#-ff/0", "0xffffffffffffffffg", "2#-2", "16#-ff++"} {
		m := &machine{vars: map[string]string{"n": "3"}}
		if err := m.assign("n", s, arithmeticKind); err == nil || m.vars["n"] != "3" {
			t.Errorf("accepted or mutated on %q", s)
		}
	}
	for _, tc := range []struct {
		raw  string
		want int
	}{
		{"0xffffffffffffffff", 0xfffffffffffffff}, {"0x10000000000000000", 0x1000000000000000},
		{"16#-8000000000000000", -1 << 63}, {"16#-8000000000000001", -0x800000000000000},
		{"9223372036854775808", 922337203685477580},
	} {
		if n, _, err := numberLiteral(tc.raw, false); err != nil || n != tc.want {
			t.Errorf("%s: got %d err %v", tc.raw, n, err)
		}
	}
}

func TestBareRadix(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"0x", "16#0"}, {"0b", "2#0"}, {"0x-10", "-16#A"}, {"0b+11", "2#1011"},
	} {
		m := &machine{vars: map[string]string{}}
		if err := m.assign("n", tc.raw, arithmeticKind); err != nil || m.vars["n"] != tc.want {
			t.Errorf("%s: got %s, err %v", tc.raw, m.vars["n"], err)
		}
		if err := m.assign("strict", tc.raw, "int"); err == nil {
			t.Errorf("bind accepted %s", tc.raw)
		}
	}
}

func TestIntegerBaseGuards(t *testing.T) {
	m := &machine{vars: map[string]string{}}
	if err := m.declareInteger([]string{"-i16", "n=255"}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"1#1", "37#1", "2#2", "0xg", "0x_zz", "0b123", "0x+n++", "0b-$(echo 1)", "16#FF;exit", "16#FF+n++", "16#$(echo x)", "2#1/0"} {
		if err := m.assign("n", bad, m.types["n"]); err == nil || m.vars["n"] != "16#FF" || integerBase(m.types["n"]) != 16 {
			t.Errorf("accepted or mutated on %q", bad)
		}
	}
	for _, base := range []string{"1", "37", "99999999999999999999"} {
		if err := m.declareInteger([]string{"-i", base, "n=2"}); err == nil || m.vars["n"] != "16#FF" {
			t.Errorf("invalid output base %s", base)
		}
	}
	if err := m.assign("strict", "0xff", "int"); err == nil {
		t.Error("bind accepted hexadecimal")
	}
}
