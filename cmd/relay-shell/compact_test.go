package main

import (
	"fmt"
	"strings"
	"testing"
)

func TestExcerpt(t *testing.T) {
	for _, limit := range []int{64, 65, 4096} {
		for _, width := range []int{1, 15, 32, 33, 500, 5000} {
			b := excerpt{limit: limit}
			s := ""
			for i := 0; i < 20; i++ {
				chunk := strings.Repeat(string(rune('a'+i)), width)
				b.Write([]byte(chunk))
				s += chunk
				want := s
				if len(s) > limit {
					want = s[:limit/2] + fmt.Sprintf("\n... [%d bytes omitted] ...\n", len(s)-limit) + s[len(s)-(limit-limit/2):]
				}
				if string(b.result()) != want {
					t.Fatalf("limit %d width %d iteration %d", limit, width, i)
				}
			}
		}
	}
}

func TestUTF8Cut(t *testing.T) {
	for _, r := range []string{"é", "€", "🎛"} {
		for n := 64; n <= 72; n++ {
			b := excerpt{limit: n}
			s := strings.Repeat(r, 40)
			for i := range []byte(s) {
				b.Write([]byte(s[i : i+1]))
			}
			h := n / 2 / len(r) * len(r)
			tail := (n - n/2) / len(r) * len(r)
			want := s[:h] + fmt.Sprintf("\n... [%d bytes omitted] ...\n", len(s)-h-tail) + s[len(s)-tail:]
			if string(b.result()) != want {
				t.Fatalf("%q %d got %q", r, n, b.result())
			}
		}
	}
}
