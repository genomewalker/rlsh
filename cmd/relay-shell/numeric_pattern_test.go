package main

import (
	"fmt"
	"testing"
)

func TestNumericGlobIntervals(t *testing.T) {
	for _, bounds := range [][2]int{{0, 0}, {1, 9}, {99, 100}, {78, 1098}, {102, 199}, {515, 513}, {120, 3837}, {999, 1000}, {0, 5000}, {701, -1}} {
		lo, hi := bounds[0], bounds[1]
		pat := fmt.Sprintf("<%d-%d>", lo, hi)
		if hi < 0 {
			pat = fmt.Sprintf("<%d->", lo)
		}
		m, err := compileZPattern(pat, false)
		if err != nil {
			t.Fatal(err)
		}
		for n := 0; n < 5010; n++ {
			s := fmt.Sprintf("%06d", n)
			if m.matches(s) != (lo <= n && (hi < 0 || n <= hi)) {
				t.Fatalf("%s on %s", pat, s)
			}
		}
	}
}
