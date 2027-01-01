package main

import "testing"

func TestGroupLiteralEscapes(t *testing.T) {
	for _, raw := range []string{"(\\$|x)", "(\\`x\\`|y)"} {
		if globGroup(raw, testGroup) != raw || globGroup(raw, patternGroup) != "" || globGroup(raw, argumentGroup) != "" {
			t.Errorf("wrong scope for %q", raw)
		}
	}
	for _, raw := range []string{"($var|x)", "(`cmd`|y)", "$(cmd)", "(\\\\$v|x)", "(\\`cmd`|x)", "(x;cmd|y)"} {
		if globGroup(raw, testGroup) != "" {
			t.Errorf("masked shell syntax %q", raw)
		}
	}
}

func TestMixedGroupKeepsShellSyntaxOut(t *testing.T) {
	for _, raw := range []string{"($var|$(cmd))", "($a|\x60cmd\x60)", "($a;cmd)", "($a|\"$(cmd)\")", "($a|\"unclosed)", "($a|\ncmd)"} {
		masks := map[int]string{}
		if maskMixedGroup(raw, 0, testGroup, masks, map[int]string{}) || len(masks) != 0 {
			t.Errorf("masked shell syntax %q", raw)
		}
	}
}

func TestNestedArgumentGroup(t *testing.T) {
	for _, raw := range []string{"(a(b))", "(a(b(c)))", "(Nf(u+r))"} {
		if globGroup(raw, argumentGroup) != raw {
			t.Errorf("lost nested pattern %q", raw)
		}
	}
	for _, raw := range []string{"(N)", "(a())", "(a(b)", "(a($(cmd)))", "(a(b;cmd))", "(a(b>out))", "(a(b&cmd))", "(a(`cmd`))"} {
		if globGroup(raw, argumentGroup) != "" {
			t.Errorf("accepted non-pattern %q", raw)
		}
	}
}
