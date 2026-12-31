package main

import "testing"

func TestFunctionCopyRejectsUnsafeChildNames(t *testing.T) {
	for _, name := range []string{"x; echo bad", "x\ny", "$(echo bad)", "../file", "x(){}", "a b", ""} {
		out, rc, err := runCaseProgram(t, `f(){ :; }; functions -c f "$1"; print $?; functions +`, name)
		if err != nil || rc != 0 || out != "1\nf\n" {
			t.Errorf("copy to %q: output=%q status=%d err=%v", name, out, rc, err)
		}
	}
}
