package main

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Keep matches as data. In particular, do not evaluate the contents of
// the subject as an arithmetic expression or shell assignment.
func regexTest(env wordEnv, subject, pattern string) (matched bool, err error) {
	m := env.machine
	if m.interrupted {
		return false, nil
	}
	original := subject
	if byteLocale(env) {
		subject, pattern = matchBytes(subject), matchBytes(pattern)
	}
	rx, err := compileTestRegex(pattern, env.opts.noCaseMatch)
	if err != nil {
		m.reportCommandError("", fmt.Errorf("failed to compile regex: %v", err))
		return false, nil
	}
	bounds := rx.FindStringSubmatchIndex(subject)
	if bounds == nil {
		return false, nil
	}
	if len(original) != len(subject) {
		runeOffsets(subject, bounds)
	}
	return storeCaptures(env, original, bounds, true, env.opts.bashRematch)
}

// Glob captures use the same positions and arrays as regex matches,
// but (#m) alone controls MATCH and BASH_REMATCH only applies to =~.
func storeCaptures(env wordEnv, subject string, bounds []int, whole, bash bool) (matched bool, err error) {
	matched, err = storeCapturesAt(env, subject, bounds, whole, bash, 0)
	// Only a conditional retains its successful match status. In a
	// parameter expansion propagate the error before the command runs.
	if _, blocked := err.(readonlyError); blocked {
		env.machine.reportCommandError("", err)
		env.machine.interrupted = true
		return true, nil
	}
	return matched, err
}

// base counts characters consumed by earlier substitutions. Count only
// the newly scanned text, even when every character is a match.
func storeCapturesAt(env wordEnv, subject string, bounds []int, whole, bash bool, base int) (matched bool, err error) {
	m := env.machine
	groups := make([]string, len(bounds)/2)
	for i := range groups {
		a, b := bounds[2*i], bounds[2*i+1]
		if a >= 0 {
			groups[i] = subject[a:b]
		}
	}
	if bash {
		return true, m.setArray("BASH_REMATCH", groups)
	}
	begin, end := capturePositions(subject, bounds, byteLocale(env), base)
	if whole {
		if err := m.setVar("MATCH", groups[0]); err != nil {
			return false, err
		}
		for i, key := range []string{"MBEGIN", "MEND"} {
			kind := m.types[key]
			if !env.Get(key).IsSet() {
				kind = integerKind(10)
			}
			if err := m.assign(key, []string{begin[0], end[0]}[i], kind); err != nil {
				return false, err
			}
		}
	}
	// No parenthesized groups leaves earlier capture arrays alone.
	if len(groups) > 1 {
		if err := m.setArray("match", groups[1:]); err != nil {
			return false, err
		}
		if err := m.setArray("mbegin", begin[1:]); err != nil {
			return false, err
		}
		if err := m.setArray("mend", end[1:]); err != nil {
			return false, err
		}
	}
	return true, nil
}

// Match offsets are bytes. In multibyte locales count characters once,
// even for nested and overlapping captures. Unmatched groups have -1
// for both positions. An empty participating group ends before its start.
func capturePositions(subject string, bounds []int, bytes bool, base int) ([]string, []string) {
	if !bytes {
		runeOffsets(subject, bounds)
	}
	begin, end := make([]string, len(bounds)/2), make([]string, len(bounds)/2)
	for i := range begin {
		lo, hi := bounds[2*i], bounds[2*i+1]
		if lo >= 0 {
			lo += base + 1
			hi += base
		}
		begin[i], end[i] = strconv.Itoa(lo), strconv.Itoa(hi)
	}
	return begin, end
}

// Go regexps operate on runes. In a byte locale encode each non-ASCII
// byte as a private-use rune, preserving ASCII operators and avoiding
// Unicode case folding. Rune indices then map back to original bytes.
func matchBytes(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] < utf8.RuneSelf {
			continue
		}
		var b strings.Builder
		b.WriteString(s[:i])
		for ; i < len(s); i++ {
			if s[i] < utf8.RuneSelf {
				b.WriteByte(s[i])
			} else {
				b.WriteRune(0xe000 + rune(s[i]))
			}
		}
		return b.String()
	}
	return s
}

func runeOffsets(subject string, bounds []int) {
	offsets := append([]int(nil), bounds...)
	sort.Ints(offsets)
	positions := make(map[int]int, len(bounds))
	start, count := 0, 0
	for _, off := range offsets {
		if off < 0 {
			continue
		}
		count += utf8.RuneCountInString(subject[start:off])
		positions[off] = count
		start = off
	}
	for i, off := range bounds {
		if off >= 0 {
			bounds[i] = positions[off]
		}
	}
}

// Translate the host Zsh's extended regular expressions to Go's engine.
// Keep backslash-letter escapes literal, reject Perl group and lazy
// quantifier syntax, and leave bracket expressions out of operator checks.
var ereInterval = regexp.MustCompile(`^\{([0-9]+)(?:,([0-9]*))?\}`)

func compileTestRegex(pattern string, fold bool) (*regexp.Regexp, error) {
	var b strings.Builder
	if fold {
		b.WriteString("(?is)")
	} else {
		b.WriteString("(?s)")
	}
	const empty = "empty (sub)expression"
	const repeat = "repetition-operator operand invalid"
	branch, quantifier := true, false
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		switch c {
		case '\\':
			if i+1 == len(pattern) {
				return nil, fmt.Errorf("trailing backslash (\\)")
			}
			i++
			b.WriteString(regexp.QuoteMeta(pattern[i : i+1]))
		case '[':
			end := i + 1
			if end < len(pattern) && pattern[end] == '^' {
				end++
			}
			if end < len(pattern) && pattern[end] == ']' {
				end++
			}
			for end < len(pattern) && pattern[end] != ']' {
				if strings.HasPrefix(pattern[end:], "[:") {
					if n := strings.Index(pattern[end+2:], ":]"); n >= 0 {
						end += n + 4
						continue
					}
				}
				end++
			}
			if end == len(pattern) {
				return nil, fmt.Errorf("brackets ([ ]) not balanced")
			}
			b.WriteString(strings.ReplaceAll(pattern[i:end+1], "\\", "\\\\"))
			i = end
		case '|', '(':
			if c == '|' && branch {
				return nil, fmt.Errorf(empty)
			}
			b.WriteByte(c)
			branch, quantifier = true, false
			continue
		case ')':
			if branch && i > 0 && pattern[i-1] == '|' {
				return nil, fmt.Errorf(empty)
			}
			b.WriteByte(c)
		case '*', '+', '?':
			if branch || quantifier {
				return nil, fmt.Errorf(repeat)
			}
			b.WriteByte(c)
			quantifier = true
			continue
		case '{':
			interval := ereInterval.FindStringSubmatch(pattern[i:])
			if interval == nil {
				b.WriteByte(c)
				break
			}
			if branch || quantifier {
				return nil, fmt.Errorf(repeat)
			}
			for _, digits := range interval[1:] {
				if n, _ := strconv.Atoi(digits); n > 255 {
					return nil, fmt.Errorf("maximum repetition exceeds 255")
				}
			}
			b.WriteString(interval[0])
			i += len(interval[0]) - 1
			quantifier = true
			continue
		default:
			b.WriteByte(c)
		}
		branch, quantifier = false, false
	}
	if branch {
		return nil, fmt.Errorf(empty)
	}
	rx, err := regexp.Compile(b.String())
	if err != nil {
		return nil, err
	}
	rx.Longest()
	return rx, nil
}
