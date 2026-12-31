package main

import (
	"strings"
	"testing"
)

func TestCharacterReadOnly(t *testing.T) {
	m := &machine{}
	for _, s := range []string{"$(touch marker)", "`id`", "$x", "a[1]", "1/0", "a=2", "a++", "1,++a", strings.Repeat("1", 4097)} {
		if v, err := m.parameterCharacter(s, false); err == nil {
			t.Errorf("accepted %q as %q", s, v)
		}
	}
}

// Zsh 5.9 can emit the literal opening quote and discard the rest of the
// expansion for non-final high bytes in LC_ALL=C. Preserve all bytes here.
func TestCharacterByteLocale(t *testing.T) {
	m := &machine{}
	var got strings.Builder
	for _, s := range []string{"-1", "0", "1", "127", "128", "233", "255", "256", "0x1f600"} {
		v, err := m.parameterCharacter(s, true)
		if err != nil {
			t.Fatal(err)
		}
		got.WriteString(v)
	}
	if s := got.String(); s != "\xff\x00\x01\x7f\x80\xe9\xff\x00\x00" {
		t.Errorf("character bytes: %q", s)
	}
}
