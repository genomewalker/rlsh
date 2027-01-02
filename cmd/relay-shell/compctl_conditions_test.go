package main

import "testing"

func TestControlConditionBoundaries(t *testing.T) {
	c := completionAt([]rune("fruit opt ap"), 12)
	for _, test := range []string{"r[op]", "R[aa]", "r[op,]", "w[0,word]", "c[foo,word]", "q[d]", "p[2] [3]", "s[a[b]c]", "p[2],,m[4]", "p[2]   ", "s[x", "s[[", "n[1,]", "N[-1,]", "w[-9999999999999999999999999,x]"} {
		cond, err := parseCtlCondition(test)
		if err != nil {
			continue
		}
		_ = cond.String()
		if span, ok := cond.matches(c); ok && (span.skip < 0 || span.skip > len(c.word.text)) {
			t.Errorf("%q skipped %d bytes", test, span.skip)
		}
	}
}

func TestControlDispatchCycle(t *testing.T) {
	c := completionAt([]rune("fruit ap"), 8)
	m := &machine{editing: &lineEdit{completion: c}}
	for name, next := range map[string]string{"fruit": "other", "other": "fruit"} {
		m.controls().Commands[name] = []ctlSpec{{Args: map[string]string{"l": next, "h": next}}}
	}
	if err := m.useControls(c, "TD"); err != nil || c.inControl || c.count != 0 {
		t.Fatalf("recursive lookup: %v, active=%t, count=%d", err, c.inControl, c.count)
	}
}

func TestControlHistory(t *testing.T) {
	m := &machine{}
	m.events.events = []shellEvent{
		{text: "print ctlhone"},
		{text: "print ctlhtwo"},
		{text: "print 'ctlh three' ctlhfour\\ words ctlhdir/file"},
	}
	for _, tc := range []struct {
		limit         int
		pattern, want string
	}{
		{1, "ctlh*", "[ctlh three][ctlhfour words][ctlhdir/file]"},
		{2, "ctlh?ne", ""},
		{3, "ctlh?ne", "[ctlhone]"},
		{-1, "ctlh[ot]??", "[ctlhtwo][ctlhone]"},
		{0, "", "[print][ctlh three][ctlhfour words][ctlhdir/file][print][ctlhtwo][print][ctlhone]"},
	} {
		got := ""
		m.controlHistory(tc.limit, tc.pattern, func(w string) { got += "[" + w + "]" })
		if got != tc.want {
			t.Errorf("-H %d %q: got %q want %q", tc.limit, tc.pattern, got, tc.want)
		}
	}
}
