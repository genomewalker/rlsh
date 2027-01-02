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
		if skip, ok := cond.matches(c); ok && (skip < 0 || skip > len(c.word.text)) {
			t.Errorf("%q skipped %d bytes", test, skip)
		}
	}
}
