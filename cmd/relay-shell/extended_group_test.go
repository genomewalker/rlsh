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
