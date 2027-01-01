package main

import (
	"io"
	"os"
	"testing"
)

func TestAlwaysSyntax(t *testing.T) {
	for _, src := range []string{"{ print bad } always cat", "{ print bad } always { true } always { true }", "{ print bad } >out always { true }", "{ true } always { true } always { true } | cat", "{ true } alwaysy { true }"} {
		if _, _, err := parseCommand(src, func() (string, error) { return "", io.EOF }); err == nil {
			t.Errorf("accepted %q", src)
		}
	}
}

func TestAlwaysInterrupt(t *testing.T) {
	list, src, err := parseCommand("{ true } always { seen=$TRY_BLOCK_INTERRUPT:$TRY_BLOCK_ERROR; TRY_BLOCK_INTERRUPT=0 }", func() (string, error) { return "", io.EOF })
	if err != nil {
		t.Fatal(err)
	}
	signals := make(chan os.Signal, 1)
	signals <- os.Interrupt
	m := machine{signals: signals, vars: map[string]string{}, stateHome: t.TempDir()}
	m.eval(list[0], src)
	if m.vars["seen"] != "1:0" || m.interrupted || m.status != 130 {
		t.Fatalf("cleanup saw %q, interrupted %t, status %d", m.vars["seen"], m.interrupted, m.status)
	}
}
