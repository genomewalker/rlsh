package main

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// In the C and POSIX locales each byte is a character. Preserve high
// bytes verbatim, including ill-formed sequences that strings.Map replaces.
func byteCase(s string, mode byte) string {
	b := []byte(s)
	initial := true
	for i, c := range b {
		upper := mode == 'U' || (mode == 'C' && initial)
		switch {
		case c >= 'A' && c <= 'Z':
			if !upper {
				b[i] += 'a' - 'A'
			}
		case c >= 'a' && c <= 'z':
			if upper {
				b[i] -= 'a' - 'A'
			}
		case c < '0' || c > '9':
			initial = true
			continue
		}
		initial = false
	}
	return string(b)
}

func parameterCase(s string, mode byte, bytes bool) string {
	if bytes {
		return byteCase(s, mode)
	}
	// A malformed byte separates words. Preserve it verbatim while
	// applying Unicode case conversion to each valid span.
	if !utf8.ValidString(s) {
		var out strings.Builder
		start := 0
		for i, r := range s {
			if r == utf8.RuneError {
				if _, size := utf8.DecodeRuneInString(s[i:]); size == 1 {
					out.WriteString(unicodeCase(s[start:i], mode))
					out.WriteByte(s[i])
					start = i + 1
				}
			}
		}
		out.WriteString(unicodeCase(s[start:], mode))
		return out.String()
	}
	return unicodeCase(s, mode)
}

func unicodeCase(s string, mode byte) string {
	switch mode {
	case 'U':
		return strings.ToUpper(s)
	case 'L':
		return strings.ToLower(s)
	}
	return capitalizeWords(s)
}

// Digits continue a word, while punctuation (including _) starts another.
func capitalizeWords(s string) string {
	initial := true
	return strings.Map(func(r rune) rune {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			initial = true
			return r
		}
		if initial {
			initial = false
			return unicode.ToUpper(r)
		}
		return unicode.ToLower(r)
	}, s)
}

// Character counts use one separator per gap even when IFS is empty.
// An explicit join string contributes characters, not display cells.
// Account for it without allocating the joined string.
func (f paramFlags) characterCount(values []string, bytes bool) int {
	m := f.measure(bytes)
	n := 0
	if len(values) > 1 {
		gap := 1
		if f.join != nil {
			gap = padLength(*f.join, bytes)
		}
		n = (len(values) - 1) * gap
	}
	for _, s := range values {
		n += m.length(s)
	}
	return n
}

func wordCount(values []string, ifs string, sep *string, keepEmpty, bytes bool) int {
	n := 0
	if sep != nil {
		// With an explicit separator Zsh counts the final field even
		// when empty, but (w) skips empty fields before separators.
		for _, s := range values {
			if *sep == "" {
				n += max(1, padLength(s, bytes))
				continue
			}
			n++
			for {
				head, tail, ok := strings.Cut(s, *sep)
				if !ok {
					break
				}
				if keepEmpty || head != "" {
					n++
				}
				s = tail
			}
		}
		return n
	}
	// A doubled IFS whitespace character becomes a hard separator.
	soft := map[rune]bool{}
	for _, r := range ifs {
		soft[r] = false
	}
	if !keepEmpty {
		for _, r := range " \t\n" {
			if _, ok := soft[r]; ok {
				soft[r] = !strings.Contains(ifs, string(r)+string(r))
			}
		}
	}
	for _, s := range values {
		if s == "" {
			continue
		}
		// Each hard separator starts another field, even at the edges.
		// Whitespace only separates words inside one such field.
		started, inWord, gap := false, false, false
		for _, r := range s {
			space, separator := soft[r]
			if space {
				gap = inWord
				continue
			}
			if !started {
				n++
				started = true
			}
			if separator || gap {
				n++
			}
			inWord, gap = !separator, false
		}
	}
	return n
}
