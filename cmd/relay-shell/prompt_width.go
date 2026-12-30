package main

import (
	"strings"
	"unicode/utf8"

	"github.com/chzyer/readline"
)

// Keep terminal controls separate from ordinary text. Values inserted by
// prompt expansion never acquire formatting semantics from their contents.
type promptRun struct {
	text   string
	hidden bool
	glitch int
}

type promptOutput struct {
	runs           []promptRun
	column, hidden int
	bytes          bool
}

func (b *promptOutput) next(s string) (int, int) {
	if b.bytes || s[0] < utf8.RuneSelf {
		return 1, 1
	}
	r, size := utf8.DecodeRuneInString(s)
	return size, (readline.Runes{}).Width(r)
}

func (b *promptOutput) measure(col int, s string) int {
	for len(s) > 0 {
		size, w := b.next(s)
		switch s[0] {
		case '\n':
			col = 0
		case '\t':
			col += 8 - col%8
		default:
			col += w
		}
		s = s[size:]
	}
	return col
}

func (b *promptOutput) append(r promptRun) {
	if r.text == "" && r.glitch == 0 {
		return
	}
	b.runs = append(b.runs, r)
	if r.hidden {
		b.column += r.glitch
	} else {
		b.column = b.measure(b.column, r.text)
	}
}

func (b *promptOutput) write(s string) { b.append(promptRun{text: s, hidden: b.hidden > 0}) }

func (b *promptOutput) format(code byte, n int, value string) {
	switch code {
	case '{':
		b.hidden++
		if n > 0 {
			b.append(promptRun{hidden: true, glitch: n})
		}
	case '}':
		b.hidden = max(0, b.hidden-1)
	case 'G':
		b.append(promptRun{hidden: true, glitch: max(n, 1)})
	case 'F', 'K', 'f', 'k', 'B', 'b', 'U', 'u', 'S', 's', 'E':
		b.append(promptRun{text: value, hidden: true})
	default:
		b.write(value)
	}
}

type promptLimit struct {
	unfinished           bool
	start, column, width int
	left                 bool
	marker               string
}

// A limit ends at the next limit on the same conditional branch or at
// the branch boundary. Width applies only to the expansion after the marker.
func (l promptLimit) finish(b *promptOutput) {
	if l.width <= 0 {
		return
	}
	width := 0
	runs := b.runs[l.start:]
	for _, r := range runs {
		if r.hidden {
			width += r.glitch
		} else {
			width = b.measure(width, r.text)
		}
	}
	if width <= l.width {
		return
	}
	room := l.width - b.measure(0, l.marker)
	b.column = l.column
	b.runs = b.runs[:l.start]
	if room <= 0 {
		b.write(l.marker)
		return
	}
	// Make a copy before inserting the marker into the same backing array.
	runs = append([]promptRun(nil), runs...)
	if l.left {
		b.write(l.marker)
		drop := width - room
		for _, r := range runs {
			if r.hidden {
				b.append(r)
				continue
			}
			for drop > 0 && len(r.text) > 0 {
				size, w := b.next(r.text)
				r.text = r.text[size:]
				drop -= w
			}
			b.append(r)
		}
		return
	}
	marked := false
	for _, r := range runs {
		if r.hidden {
			// Zsh drops the first control sequence at the exact cut
			// position, then keeps subsequent controls after the marker.
			if room > 0 || marked {
				b.append(r)
			} else {
				b.write(l.marker)
				marked = true
			}
			continue
		}
		i := 0
		for i < len(r.text) && room > 0 {
			size, w := b.next(r.text[i:])
			i += size
			room -= w
		}
		if i > 0 {
			b.append(promptRun{text: r.text[:i]})
		}
		if i < len(r.text) && !marked {
			b.write(l.marker)
			marked = true
		}
	}
	if !marked {
		b.write(l.marker)
	}
}

func parsePromptLimit(code byte, n int, s string) (promptLimit, string) {
	end := code
	if code == '[' {
		end = ']'
		if len(s) > 0 && s[0] >= '0' && s[0] <= '9' {
			n, s = promptNumber(s)
		}
		if len(s) == 0 {
			return promptLimit{}, ""
		}
		code = s[0]
		if code != ']' {
			s = s[1:]
		} else if n == 0 {
			return promptLimit{}, ""
		}
	}
	var marker strings.Builder
	closed := false
	for len(s) > 0 {
		if s[0] == end {
			closed = true
			s = s[1:]
			break
		}
		if s[0] == '\\' && len(s) > 1 {
			s = s[1:]
		}
		marker.WriteByte(s[0])
		s = s[1:]
	}
	if !closed {
		// An unfinished delimiter contributes literal text without expansion.
		return promptLimit{width: n, marker: marker.String(), unfinished: true}, ""
	}
	if end == ']' && marker.Len() == 0 {
		marker.WriteByte('<')
	}
	return promptLimit{width: n, left: code == '<', marker: marker.String()}, s
}
