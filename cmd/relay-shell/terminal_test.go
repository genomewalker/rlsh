package main

import "testing"

func TestTerminalInputs(t *testing.T) {
	for _, name := range []string{"-V", "../xterm", "/tmp/xterm", "xterm\n", "xterm;false", ""} {
		if terminalName.MatchString(name) {
			t.Errorf("accepted %q", name)
		}
	}
	for _, name := range []string{"init", "reset", "longname", "-S", "clear-all"} {
		if _, ok := terminalNames[name]; ok {
			t.Errorf("unexpected tput command %q", name)
		}
	}
	if got := decodeCapability("\\E[1m^G\\010\\,\\\\"); got != "\033[1m\a\b,\\" {
		t.Errorf("decoded %q", got)
	}
}
