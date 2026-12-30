package main

import (
	"fmt"
	"strings"
)

// quoteParameter implements (q) through (qqqq). The :q modifier
// differs from (q) for an empty word, which it leaves empty.
func quoteParameter(s string, level int) string {
	if level == 0 && s == "" {
		return ""
	}
	if level == 2 || level <= 1 && s == "" {
		return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
	}
	var b strings.Builder
	special := " \"#$&'()*;<>?[\\]^`{|}"
	switch level {
	case 3:
		b.WriteByte('"')
		special = "\"$\\`"
	case 4:
		b.WriteString("$'")
		special = "!\\'"
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if level != 3 && (c < 32 || c == 127) {
			if level != 4 {
				b.WriteString("$'")
			}
			if c >= 7 && c <= 13 {
				b.WriteByte('\\')
				b.WriteByte("abtnvfr"[c-7])
			} else {
				fmt.Fprintf(&b, "\\%03o", c)
			}
			if level != 4 {
				b.WriteByte('\'')
			}
			continue
		}
		if strings.IndexByte(special, c) >= 0 || level <= 1 && i == 0 && (c == '~' || c == '=') {
			b.WriteByte('\\')
		}
		b.WriteByte(c)
	}
	switch level {
	case 3:
		b.WriteByte('"')
	case 4:
		b.WriteByte('\'')
	}
	return b.String()
}
