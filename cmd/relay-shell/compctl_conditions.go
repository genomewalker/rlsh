package main

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Commas separate alternatives, spaces join tests and adjacent brackets
// offer several values for the same test. Keep that structure for -L.
type ctlCondition [][]ctlTerm
type ctlTerm struct {
	Code   byte
	Values []string
}

func (cond ctlCondition) String() string {
	var groups []string
	for _, group := range cond {
		var terms []string
		for _, t := range group {
			terms = append(terms, string(t.Code)+"["+strings.Join(t.Values, "][")+"]")
		}
		text := strings.Join(terms, " ")
		if text == "" {
			text = " "
		}
		groups = append(groups, text)
	}
	return strings.Join(groups, " , ")
}

func ctlNumber(s string) int {
	s = strings.TrimSpace(s)
	i := 0
	if len(s) > 0 && (s[0] == '-' || s[0] == '+') {
		i++
	}
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	n, _ := strconv.Atoi(s[:i])
	return n
}

func ctlBracket(s string) (string, string, error) {
	depth := 1
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				return s[1:i], s[i+1:], nil
			}
		}
	}
	return "", "", fmt.Errorf("error after condition code: [")
}

func parseCtlCondition(s string) (ctlCondition, error) {
	cond := ctlCondition{nil}
	for {
		s = strings.TrimLeft(s, " \t")
		if s == "" {
			return cond, nil
		}
		code := s[0]
		s = s[1:]
		if code == ',' {
			cond = append(cond, nil)
			continue
		}
		if !strings.ContainsRune("pwnNcCsSrRmWq", rune(code)) {
			return nil, fmt.Errorf("unknown condition code: %c", code)
		}
		term := ctlTerm{Code: code}
		for strings.HasPrefix(s, "[") {
			v, rest, err := ctlBracket(s)
			if err != nil {
				return nil, err
			}
			s = rest
			a, b, pair := strings.Cut(v, ",")
			switch code {
			case 'p', 'm':
				if !pair {
					b = a
				}
				v = fmt.Sprintf("%d,%d", ctlNumber(a), ctlNumber(b))
			case 'n', 'N', 'c', 'C', 'w', 'W':
				if !pair {
					return nil, fmt.Errorf("error in condition")
				}
				v = strconv.Itoa(ctlNumber(a)) + "," + b
			}
			term.Values = append(term.Values, v)
		}
		if len(term.Values) == 0 {
			return nil, fmt.Errorf("expected condition after condition code: %c", code)
		}
		last := len(cond) - 1
		cond[last] = append(cond[last], term)
	}
}

// A successful alternative can both exclude a prefix and narrow the
// argument range for -l. End is exclusive. Failed alternatives leave
// neither change behind.
type ctlRange struct {
	skip, first, end int
}

func controlRange(c *widgetCompletion) ctlRange {
	return ctlRange{first: 1, end: len(c.words)}
}
func (cond ctlCondition) matches(c *widgetCompletion) (ctlRange, bool) {
	for _, group := range cond {
		span := controlRange(c)
		match := true
		for _, term := range group {
			match = false
			for _, v := range term.Values {
				if n, ok := term.test(c, v, &span); ok {
					span.skip = max(span.skip, n)
					match = true
					break
				}
			}
			if !match {
				break
			}
		}
		if match {
			return span, true
		}
	}
	return ctlRange{}, false
}

func (t ctlTerm) test(c *widgetCompletion, v string, span *ctlRange) (int, bool) {
	a, b, _ := strings.Cut(v, ",")
	n := ctlNumber(a)
	size := len(c.words)
	pos := c.current - 1
	word := c.word.text
	switch t.Code {
	case 'p', 'm':
		last := ctlNumber(b)
		if t.Code == 'm' {
			return 0, n <= size && size <= last
		}
		if last < 0 {
			last += size
		}
		if n < 0 {
			n += size
		}
		if n <= pos && pos <= last {
			span.first = max(0, n)
			span.end = min(size-1, last) + 1
			return 0, true
		}
		return 0, false
	case 's':
		return len(v), strings.HasPrefix(word, v)
	case 'S':
		return 0, strings.HasPrefix(word, v)
	case 'q':
		return 0, c.word.quote == '\'' && strings.HasPrefix(v, "s") || c.word.quote == '"' && strings.HasPrefix(v, "d")
	case 'c', 'C', 'w', 'W':
		if t.Code == 'c' || t.Code == 'C' {
			n += pos
		} else if n < 0 {
			n += size
		}
		if n < 0 || n >= size {
			return 0, false
		}
		if t.Code == 'C' || t.Code == 'W' {
			ok, _ := filepath.Match(b, c.words[n])
			return 0, ok
		}
		return 0, c.words[n] == b
	case 'r', 'R':
		matches := func(pattern, s string) bool {
			if t.Code == 'r' {
				return strings.HasPrefix(s, pattern)
			}
			ok, _ := filepath.Match(pattern, s)
			return ok
		}
		first := -1
		for i, w := range c.words[:pos] {
			if matches(a, w) {
				first = i + 1
			} else if b != "" && matches(b, w) {
				first = -1
			}
		}
		if first < 0 {
			return 0, false
		}
		span.first, span.end = first, size
		if b != "" {
			for i := pos + 1; i < size; i++ {
				if matches(b, c.words[i]) {
					span.end = i
					break
				}
			}
		}
		return 0, true
	case 'n', 'N':
		if b == "" || n == 0 {
			return 0, false
		}
		var ends []int
		for offset := 0; offset < len(word); {
			rest := word[offset:]
			i := strings.Index(rest, b)
			length := len(b)
			if t.Code == 'N' {
				i = strings.IndexAny(rest, b)
				if i >= 0 {
					_, length = utf8.DecodeRuneInString(rest[i:])
				}
			}
			if i < 0 {
				break
			}
			offset += i + length
			ends = append(ends, offset)
		}
		if n < 0 {
			n += len(ends) + 1
		}
		if n > 0 && n <= len(ends) {
			return ends[n-1], true
		}
	}
	return 0, false
}
