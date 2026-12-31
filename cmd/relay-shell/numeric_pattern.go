package main

import (
	"fmt"
	"regexp"
	"strings"
)

var numericPattern = regexp.MustCompile("^<([0-9]*)-([0-9]*)>")

// Bash's parser interprets < as redirection. Recover only literal ranges
// where the parser expects a conditional or case pattern.
func numericPatternAt(src string, at int, problem string) (int, string) {
	switch problem {
	case "= must be followed by a word", "== must be followed by a word", "!= must be followed by a word":
		op, _, _ := strings.Cut(problem, " ")
		if !strings.HasPrefix(src[at:], op) {
			return at, ""
		}
		at += len(op)
		at += len(src[at:]) - len(strings.TrimLeft(src[at:], " \t\n"))
	case "case patterns must consist of words", "case patterns must be separated with |", "expected &&, || or ]] after complex expr":
	default:
		return at, ""
	}
	return at, numericPattern.FindString(src[at:])
}

// Use non-capturing decimal branches so (#b) group numbers are stable.
// Split by significant length, then by the first unequal digit. Interior
// branches accept all suffixes without enumerating individual integers.
func numericRangeExpr(lower, upper string) (string, error) {
	open := upper == ""
	lo, hi := strings.TrimLeft(lower, "0"), strings.TrimLeft(upper, "0")
	if lo == "" {
		lo = "0"
	}
	if hi == "" {
		hi = "0"
	}
	if open && lo == "0" {
		return "[0-9]+", nil
	}
	if len(lo) > 19 || len(hi) > 19 {
		return "", fmt.Errorf("numeric glob bound too large")
	}
	if !open && (len(lo) > len(hi) || len(lo) == len(hi) && lo > hi) {
		return "[^\\s\\S]", nil
	}
	var parts []string
	last := len(hi)
	if open {
		last = len(lo)
	}
	for width := last; width >= len(lo); width-- {
		start, end := lo, hi
		if width != len(lo) {
			start = "1" + strings.Repeat("0", width-1)
		}
		if open || width != len(hi) {
			end = strings.Repeat("9", width)
		}
		parts = append(parts, decimalInterval(start, end))
	}
	if open {
		parts = append([]string{fmt.Sprintf("[1-9][0-9]{%d,}", len(lo))}, parts...)
	}
	return "(?:0*(?:" + strings.Join(parts, "|") + "))", nil
}

func decimalInterval(a, b string) string {
	if a == b {
		return a
	}
	if a[0] == b[0] {
		return a[:1] + decimalInterval(a[1:], b[1:])
	}
	n := len(a) - 1
	low, high := a[0], b[0]
	zeros, nines := strings.Repeat("0", n), strings.Repeat("9", n)
	var parts []string
	if a[1:] != zeros {
		parts = append(parts, a[:1]+decimalInterval(a[1:], nines))
		low++
	}
	if b[1:] != nines {
		parts = append(parts, b[:1]+decimalInterval(zeros, b[1:]))
		high--
	}
	if low <= high {
		digits := string(low)
		if low != high {
			digits = fmt.Sprintf("[%c-%c]", low, high)
		}
		if n > 0 {
			digits += fmt.Sprintf("[0-9]{%d}", n)
		}
		parts = append(parts, digits)
	}
	return "(?:" + strings.Join(parts, "|") + ")"
}

func hasNumericPattern(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		if s[i] == '<' && numericPattern.MatchString(s[i:]) {
			return true
		}
	}
	return false
}
