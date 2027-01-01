package main

import (
	"errors"
	"testing"
)

func TestTestOperandReadError(t *testing.T) {
	stop := errors.New("interrupted read")
	for _, first := range []string{"[[ x =", "[[ x =~ # ]] || print leaked", "[[ -n"} {
		calls := 0
		_, _, err := parseCommand(first, func() (string, error) {
			calls++
			if calls == 1 {
				return "# ignored", nil
			}
			return "", stop
		})
		if !errors.Is(err, stop) || calls != 2 {
			t.Errorf("%q: got %v after %d reads", first, err, calls)
		}
	}
}

func TestBareConditionStopsAtCloser(t *testing.T) {
	for _, first := range []string{"[[ -n ]]", "[[ -n ]] || print fallback", "[[ x = x || -n ]]", "[[ -v = -v ]]"} {
		stmts, _, err := parseCommand(first, func() (string, error) {
			t.Fatalf("%q requested another line", first)
			return "", nil
		})
		if err != nil || len(stmts) != 1 {
			t.Errorf("%q: got %d statements, %v", first, len(stmts), err)
		}
	}
}
