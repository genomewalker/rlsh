package main

import (
	"fmt"
	"strings"
	"testing"

	"mvdan.cc/sh/v3/expand"
)

func TestDollarQuoteBytes(t *testing.T) {
	for n := 0; n < 256; n++ {
		for _, src := range []string{fmt.Sprintf("\\%o", n), fmt.Sprintf("\\x%x", n)} {
			encoded := normalizeDollarQuote(src)
			if strings.ContainsAny(encoded, "'\x00\n") || normalizeDollarQuote(encoded) != encoded {
				t.Fatalf("unsafe or unstable encoding for %q: %q", src, encoded)
			}
			got, _, err := expand.Format(nil, encoded, nil)
			if err != nil || got != string([]byte{byte(n)}) {
				t.Fatalf("%q decoded as %q: %v", src, got, err)
			}
		}
	}
}
