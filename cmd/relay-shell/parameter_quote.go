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

// (b) protects pattern syntax without shell-quoting the rest of the text.
func quotePattern(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if strings.IndexByte("#()*<>?[\\]^|~", s[i]) >= 0 {
			b.WriteByte('\\')
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// (q-) decides whether to quote each run between apostrophes.
// (q+) makes this choice once for the word and renders control bytes.
func quoteMinimal(s string, plus, byteMode bool) string {
	if s == "" {
		return "''"
	}
	const special = " \t\n\"#$&()*;<>?[\\]^`{|}"
	whole := false
	if plus {
		for i := 0; i < len(s); i++ {
			if s[i] < 32 || s[i] == 127 || byteMode && metaControl(s[i]) {
				return quoteControlWord(s, byteMode)
			}
		}
		whole = strings.ContainsAny(s, special+"'~=")
	}
	var b strings.Builder
	for start := 0; start < len(s); {
		if s[start] == '\'' {
			b.WriteString("\\'")
			start++
			continue
		}
		end := start + 1
		for end < len(s) && s[end] != '\'' {
			end++
		}
		part := s[start:end]
		quote := whole || start == 0 && (s[0] == '~' || s[0] == '=') || strings.ContainsAny(part, special)
		if quote {
			b.WriteByte('\'')
		}
		b.WriteString(part)
		if quote {
			b.WriteByte('\'')
		}
		start = end
	}
	return b.String()
}

// In the C locale Zsh displays C1 bytes and soft hyphen using meta escapes.
func metaControl(c byte) bool {
	return c >= 0x80 && c < 0xa0 || c == 0xad
}

func quoteControlWord(s string, byteMode bool) string {
	var b strings.Builder
	b.WriteString("$'")
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '\n':
			b.WriteString("\\n")
		case '\t':
			b.WriteString("\\t")
		case '\\', '\'':
			b.WriteByte('\\')
			b.WriteByte(c)
		default:
			if byteMode && metaControl(c) {
				b.WriteString("\\M-")
				c &= 127
				if c == 9 || c == 10 {
					if c == 9 {
						b.WriteString("\\t")
					} else {
						b.WriteString("\\n")
					}
					continue
				}
			}
			if c < 32 || c == 127 {
				b.WriteString("\\C-")
				c ^= 64
			}
			b.WriteByte(c)
		}
	}
	b.WriteByte('\'')
	return b.String()
}
