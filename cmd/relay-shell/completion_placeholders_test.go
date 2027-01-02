package main

import "testing"

func TestCompaddPlaceholderLimit(t *testing.T) {
	for _, opt := range []string{"-E-1", "-E65537", "-E99999999999999999999999"} {
		if _, _, err := parseCompadd([]string{opt, "-J", "g"}); err == nil {
			t.Errorf("accepted %s", opt)
		}
	}
	c := &widgetCompletion{placeholders: maxCompletionPlaceholders - 1}
	m := &machine{editing: &lineEdit{completion: c}}
	if err := m.compadd([]string{"-J", "g", "-E2", "word"}); err == nil || len(c.groups) != 0 {
		t.Fatal("over-budget additions must fail before adding any matches")
	}
}
