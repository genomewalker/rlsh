package main

import "testing"

func TestUnsetRejectsUnsafeSubscripts(t *testing.T) {
	for _, sub := range []string{"$(print bad)", "1; print bad", "1/0", "999999999999999999999", "`print bad`", "0"} {
		out, rc, err := runCaseProgram(t, `ua=(one two); unset "$1"; print "$?:$ua"`, "ua["+sub+"]")
		if err != nil || rc != 0 || out != "1:one two\n" {
			t.Errorf("subscript %q: output=%q status=%d err=%v", sub, out, rc, err)
		}
	}
}
