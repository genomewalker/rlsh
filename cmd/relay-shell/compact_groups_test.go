package main

import (
	"io"
	"strings"
	"testing"
)

func TestCompactGroupsRejectPartialBody(t *testing.T) {
	for _, src := range []string{
		"{ print before; print ${x:-{abc}}",
		"{ print before; print ${x:-${y:-{a,b}}}",
		"print ${x:-{a,b}; print bad",
		"{ typeset x=unclosed}; print bad",
		"{ export x=unclosed}; print bad",
		"{ typeset x=ok; print bad",
		"{print first; print second",
		"{print first\nprint second",
		"f(){print first; print second; f",
		"print first; }",
		"{print first; } }",
		"print hi | {read a; print second",
		"{print first; print \"missing}",
		"{cat <<EOF\nbad\nEOF\nprint second",
		"print first; {print second",
		"print first; print oops}",
		"{print first} extra",
		"function hi {print x}; hi",
		"function hi {print x; }; hi",
	} {
		lines := strings.Split(src, "\n")
		i := 1
		_, _, err := parseCommand(lines[0], func() (string, error) {
			if i == len(lines) {
				return "", io.EOF
			}
			i++
			return lines[i-1], nil
		})
		if err == nil {
			t.Errorf("accepted incomplete or invalid group %q", src)
		}
	}
}
