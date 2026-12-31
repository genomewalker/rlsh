package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"
)

func (m *machine) optionCursor(raw string) (int, int) {
	pos, _ := strconv.Atoi(raw)
	if pos < 1 {
		return 1, 0
	}
	if pos != m.optPosition {
		return pos, 0
	}
	return pos, m.optOffset
}

// OPTIND points to a group until the next call consumes its last
// option. Keep the byte offset private to the invoking function.
func (m *machine) getopts(a []string) error {
	if len(a) < 2 || !namePattern.MatchString(a[1]) {
		return fmt.Errorf("getopts: expected optstring name [arg ...]")
	}
	spec, dest := a[0], a[1]
	quiet := strings.HasPrefix(spec, ":")
	args := m.args
	if len(a) > 2 {
		args = a[2:]
	}
	raw, visible := m.lookupVar("OPTIND")
	pos, off := m.optionCursor(raw)
	if !visible && m.optPosition > 0 {
		pos, off = m.optPosition, m.optOffset
	}
	// Internal cursor updates, unlike script assignments, also apply
	// to read-only special parameters. dest still uses normal assignment.
	advance := func(i, j int) error {
		m.optPosition, m.optOffset = i, j
		if !visible {
			return nil
		}
		return m.storeScalar("OPTIND", strconv.Itoa(i))
	}
	m.status = 1
	for pos <= len(args) {
		word := args[pos-1]
		if len(word) < 2 || word[0] != '-' && word[0] != '+' {
			break
		}
		if word == "--" {
			return advance(pos+1, 0)
		}
		if off == 0 {
			off = 1
		}
		if off >= len(word) {
			pos++
			off = 0
			continue
		}
		c, n := utf8.DecodeRuneInString(word[off:])
		off += n
		key := string(c)
		value, arg := key, ""
		if word[0] == '+' {
			value = "+" + key
		}
		i := strings.IndexRune(spec, c)
		if i < 0 || c == ':' {
			if quiet {
				arg = key
			} else {
				fmt.Fprintf(os.Stderr, "getopts: bad option: %s\n", clean(word[:1]+key))
			}
			value = "?"
		} else if strings.HasPrefix(spec[i+n:], ":") {
			if off < len(word) {
				arg = word[off:]
				pos++
				off = 0
			} else if pos < len(args) {
				arg = args[pos]
				pos += 2
				off = 0
			} else if quiet {
				value, arg = ":", key
			} else {
				fmt.Fprintf(os.Stderr, "getopts: argument expected after -%s option\n", clean(key))
				value = "?"
			}
		}
		if err := advance(pos, off); err != nil {
			return err
		}
		if _, visible := m.lookupVar("OPTARG"); visible {
			if err := m.storeScalar("OPTARG", arg); err != nil {
				return err
			}
		}
		if err := m.assign(dest, value, ""); err != nil {
			return err
		}
		m.status = 0
		return nil
	}
	return advance(pos, 0)
}

func (m *machine) setArrayArgs(a []string) error {
	if len(a) < 2 || !namePattern.MatchString(a[1]) {
		return fmt.Errorf("set: expected array name")
	}
	name, vals := a[1], a[2:]
	if a[0] == "+A" && len(m.arrays[name]) > len(vals) {
		vals = append(append([]string{}, vals...), m.arrays[name][len(vals):]...)
	}
	return m.setArray(name, vals)
}
