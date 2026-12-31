package main

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

func assignsPrint(a []string) bool {
	if a[0] != "print" {
		return false
	}
	opt, _, _ := parsePrint(a[1:])
	return opt.dest != nil || opt.buffer || opt.history || opt.lexHistory
}

// Zsh pads each non-final column to a common width plus two spaces.
// With -a it pads incomplete rows as well. Limit padding independently
// of the requested column count so large -C arguments stay cheap.
func printColumns(args []string, opt printOptions, screen int, bytes bool) (string, error) {
	values := make([]string, 0, len(args))
	widths := make([]int, 0, len(args))
	widest := 0
	for _, s := range args {
		more := true
		if !opt.raw {
			var b strings.Builder
			more = printEscapes(&b, s, false, opt.bindkey)
			s = b.String()
		}
		if opt.prompt && opt.context != nil {
			s = opt.context.render(s)
		}
		values = append(values, s)
		w := columnWidth(s, bytes)
		widths = append(widths, w)
		widest = max(widest, w)
		if !more {
			break
		}
	}
	n := len(values)
	if n == 0 {
		return "", nil
	}
	cols := opt.cols
	if cols == 0 {
		cols = max(1, screen/(widest+2))
	}
	rows := 1 + (n-1)/cols
	width := 0
	for i, w := range widths {
		col := i / rows
		if opt.across {
			col = i % cols
		}
		if col != cols-1 {
			width = max(width, w)
		}
	}
	if opt.cols == 0 {
		width = widest
	}
	width += 2
	var out strings.Builder
	for row := 0; row < rows; row++ {
		for col := 0; col < min(cols, n); col++ {
			i := row + col*rows
			if opt.across {
				i = row*cols + col
			}
			if i >= n {
				break
			}
			spaces := 0
			if opt.across && col < cols-1 || !opt.across && i+rows < n {
				spaces = width - widths[i]
			}
			if out.Len()+len(values[i])+spaces+1 > maxFormatted {
				return "", fmt.Errorf("formatted output too large")
			}
			out.WriteString(values[i])
			if spaces > 0 {
				out.WriteString(strings.Repeat(" ", spaces))
			}
		}
		if opt.nul {
			out.WriteByte(0)
		} else {
			out.WriteByte('\n')
		}
	}
	return out.String(), nil
}

func printDiagnostic(message string, fd bool) bool {
	if fd && (strings.HasPrefix(message, "bad file number:") || strings.HasPrefix(message, "number expected after -u:")) {
		return true
	}
	for _, prefix := range []string{"argument expected: -C", "argument expected: -v", "number expected after -C:", "invalid number of columns:"} {
		if strings.HasPrefix(message, prefix) {
			return true
		}
	}
	return false
}

// Count visible cells, ignoring terminal controls and ANSI color sequences.
func columnWidth(s string, bytes bool) int {
	width := 0
	for len(s) > 0 {
		if s[0] == 27 && len(s) > 1 {
			c := s[1]
			s = s[2:]
			if c == '[' {
				for len(s) > 0 {
					b := s[0]
					s = s[1:]
					if b >= 0x40 && b <= 0x7e {
						break
					}
				}
			}
			continue
		}
		r, n := rune(s[0]), 1
		if !bytes {
			r, n = utf8.DecodeRuneInString(s)
		}
		s = s[n:]
		if unicode.IsControl(r) || unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		width++
		if unicode.In(r, unicode.Han, unicode.Hangul, unicode.Hiragana, unicode.Katakana) || r >= 0xff01 && r <= 0xff60 || r >= 0x1f300 && r <= 0x1faff {
			width++
		}
	}
	return width
}
