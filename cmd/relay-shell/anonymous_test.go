package main

import (
	"io"
	"testing"
)

func TestAnonymousRequiresCompleteBlock(t *testing.T) {
	for _, src := range []string{
		"() { print unsafe;",
		"function { print unsafe; } 'unfinished",
		"() { print unsafe; )",
		"() { print unsafe; # }",
		"() { print unsafe; if true; then print bad; }",
	} {
		if _, _, err := parseCommand(src, func() (string, error) { return "", io.EOF }); err == nil {
			t.Errorf("accepted incomplete source %q", src)
		}
	}
}
