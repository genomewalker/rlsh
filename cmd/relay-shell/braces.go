package main

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"mvdan.cc/sh/v3/syntax"
)

// Only literal punctuation delimits alternatives. Keep quotes, substituted
// data and patterns separate through the subsequent glob pass.
func braceWords(w *syntax.Word) ([]*syntax.Word, error) {
	var tokens []syntax.WordPart
	for index, p := range w.Parts {
		lit, ok := p.(*syntax.Lit)
		if !ok {
			tokens = append(tokens, p)
			continue
		}
		s := lit.Value
		// References and commas in trailing file tests belong to the
		// qualifier, even when the path itself contains brace alternatives.
		var suffix string
		if index == len(w.Parts)-1 {
			suffix = qualifierSuffix.FindString(s)
			s = strings.TrimSuffix(s, suffix)
		}
		for {
			i := strings.IndexAny(s, "{},")
			if i < 0 {
				break
			}
			if i > 0 {
				tokens = append(tokens, &syntax.Lit{Value: s[:i]})
			}
			tokens = append(tokens, &syntax.Lit{Value: s[i : i+1]})
			s = s[i+1:]
		}
		s += suffix
		if s != "" {
			tokens = append(tokens, &syntax.Lit{Value: s})
		}
	}
	var out []*syntax.Word
	// Bound both the product of adjacent ranges and the space for long prefixes.
	budget := 1 << 22
	var visit func([]syntax.WordPart, int) error
	visit = func(parts []syntax.WordPart, depth int) error {
		budget -= len(parts) + 1
		if depth > 256 || budget < 0 || len(out) >= 1<<20 {
			return fmt.Errorf("brace expansion too large")
		}
		for start, p := range parts {
			if lit, ok := p.(*syntax.Lit); !ok || lit.Value != "{" {
				continue
			}
			level := 0
			var cuts []int
			end := start + 1
		scan:
			for ; end < len(parts); end++ {
				budget--
				if budget < 0 {
					return fmt.Errorf("brace expansion too large")
				}
				lit, ok := parts[end].(*syntax.Lit)
				if !ok {
					continue
				}
				switch lit.Value {
				case "{":
					level++
				case "}":
					if level == 0 {
						break scan
					}
					level--
				case ",":
					if level == 0 {
						cuts = append(cuts, end)
					}
				}
			}
			next := func(mid []syntax.WordPart) error {
				v := make([]syntax.WordPart, 0, start+len(mid)+len(parts)-end-1)
				v = append(v, parts[:start]...)
				v = append(v, mid...)
				return visit(append(v, parts[end+1:]...), depth+1)
			}
			if end < len(parts) && len(cuts) > 0 {
				left := start + 1
				for _, right := range append(cuts, end) {
					if err := next(parts[left:right]); err != nil {
						return err
					}
					left = right + 1
				}
				return nil
			}
			if end < len(parts) && end == start+2 {
				if inner, ok := parts[start+1].(*syntax.Lit); ok {
					matched, err := braceSequence(inner.Value, func(value string) error {
						return next([]syntax.WordPart{&syntax.SglQuoted{Value: value}})
					})
					if matched {
						return err
					}
				}
			}
			// Prevent expand.Fields from applying Bash rules to a literal range.
			parts[start] = &syntax.SglQuoted{Value: "{"}
		}
		if len(parts) == 0 {
			parts = []syntax.WordPart{&syntax.SglQuoted{}}
		}
		out = append(out, &syntax.Word{Parts: parts})
		return nil
	}
	err := visit(tokens, 0)
	return out, err
}

func braceSequence(s string, emit func(string) error) (bool, error) {
	fields := strings.Split(s, "..")
	if len(fields) != 2 && len(fields) != 3 {
		return false, nil
	}
	var nums = [3]int{0, 0, 1}
	width := 0
	chars := false
	for i, f := range fields {
		n, err := strconv.Atoi(f)
		if err != nil || strings.HasPrefix(f, "+") {
			if len(fields) != 2 || utf8.RuneCountInString(fields[0]) != 1 || utf8.RuneCountInString(fields[1]) != 1 {
				return false, nil
			}
			for j, t := range fields {
				r, _ := utf8.DecodeRuneInString(t)
				nums[j] = int(r)
			}
			chars = true
			break
		}
		nums[i] = n
		if width == 0 && strings.HasPrefix(strings.TrimPrefix(f, "-"), "0") {
			width = len(f)
		}
	}
	a, b, step := nums[0], nums[1], nums[2]
	if step == 0 {
		return true, emit(s)
	}
	// Zsh reverses the reachable values for negative steps. Unsigned
	// differences avoid signed overflow even when a and b straddle zero.
	delta := uint(step)
	if step < 0 {
		delta = -delta
	}
	distance := uint(max(a, b)) - uint(min(a, b))
	last := distance / delta
	if last >= 1<<20 || width > 1<<20 || uint(width)*(last+1) > 16<<20 {
		return true, fmt.Errorf("brace expansion too large")
	}
	for i := uint(0); i <= last; i++ {
		j := i
		if step < 0 {
			j = last - i
		}
		n := a + int(j*delta)
		if a > b {
			n = a - int(j*delta)
		}
		var value string
		if chars {
			value = string(rune(n))
		} else if width > 1 {
			value = fmt.Sprintf("%0*d", width, n)
		} else {
			value = strconv.Itoa(n)
		}
		if err := emit(value); err != nil {
			return true, err
		}
	}
	return true, nil
}

func hasBrace(word *syntax.Word) bool {
	for _, part := range word.Parts {
		if lit, ok := part.(*syntax.Lit); ok && strings.Contains(lit.Value, "{") {
			return true
		}
	}
	return false
}
