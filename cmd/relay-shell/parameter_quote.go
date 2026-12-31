package main

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// quoteParameter implements (q) through (qqqq). The :q modifier
// differs from (q) for an empty word, which it leaves empty.
func quoteParameter(s string, level int) string {
	return quoteParameterLocale(s, level, false)
}

func quoteParameterLocale(s string, level int, byteMode bool) string {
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
		if level != 3 {
			_, size, printable := parameterChar(s[i:], byteMode)
			if !printable {
				if level != 4 {
					b.WriteString("$'")
				}
				switch {
				case c == 0 && (i+1 == len(s) || s[i+1] < '0' || s[i+1] > '7'):
					b.WriteString("\\0")
				case c >= 7 && c <= 13:
					b.WriteByte('\\')
					b.WriteByte("abtnvfr"[c-7])
				default:
					for j := 0; j < size; j++ {
						fmt.Fprintf(&b, "\\%03o", s[i+j])
					}
				}
				if level != 4 {
					b.WriteByte('\'')
				}
				i += size - 1
				continue
			}
			if size > 1 {
				b.WriteString(s[i : i+size])
				i += size - 1
				continue
			}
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

// In the C locale Zsh treats bytes 0x80..0x9f as meta-controls.
// In multibyte mode keep invalid input bytes distinct from a literal U+FFFD.
func parameterChar(s string, byteMode bool) (rune, int, bool) {
	if byteMode || s[0] < utf8.RuneSelf {
		c := s[0]
		return rune(c), 1, c >= ' ' && c != 127 && !metaControl(c)
	}
	r, n := utf8.DecodeRuneInString(s)
	if n == 1 {
		return rune(s[0]), 1, false
	}
	return r, n, unicode.IsGraphic(r)
}

func visibleParameter(s string, byteMode bool) string {
	var b strings.Builder
	for len(s) > 0 {
		r, n, printable := parameterChar(s, byteMode)
		if printable {
			b.WriteString(s[:n])
		} else if r > 0xffff {
			fmt.Fprintf(&b, "\\U%08x", r)
		} else if r > 255 {
			fmt.Fprintf(&b, "\\u%04x", r)
		} else {
			if r >= 128 {
				b.WriteString("\\M-")
				r -= 128
			}
			switch r {
			case '\n':
				b.WriteString("\\n")
			case '\t':
				b.WriteString("\\t")
			default:
				if r < 32 || r == 127 {
					b.WriteByte('^')
					r ^= 64
				}
				b.WriteByte(byte(r))
			}
		}
		s = s[n:]
	}
	return b.String()
}
