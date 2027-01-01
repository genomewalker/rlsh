package main

import (
	"fmt"
	"strconv"
)

// A successful split moves text out of the match and keeps it in the
// inserted word. A failed split must leave both variables untouched.
func (m *machine) compset(args []string) error {
	if m.editing == nil || m.editing.completion == nil {
		return fmt.Errorf("compset: can only be called from completion function")
	}
	m.status = 1
	if len(args) < 2 || len(args) > 3 {
		return fmt.Errorf("compset: invalid arguments")
	}
	op := args[0]
	key := "PREFIX"
	switch op {
	case "-s", "-S":
		key = "SUFFIX"
	case "-p", "-P":
	default:
		return fmt.Errorf("compset: unsupported option: %s", op)
	}
	value, _ := m.lookupVar(key)
	ignored, _ := m.lookupVar("I" + key)
	word := []rune(value)
	suffix := key == "SUFFIX"
	split := func(n int) ([]rune, []rune) {
		if suffix {
			return word[len(word)-n:], word[:len(word)-n]
		}
		return word[:n], word[n:]
	}
	var size int
	if op == "-P" || op == "-S" {
		pattern, err := m.options().compilePattern(args[len(args)-1])
		if err != nil {
			return err
		}
		nth := -1
		if len(args) == 3 {
			nth, err = strconv.Atoi(args[1])
			if err != nil || nth == 0 || nth > len(word) || nth < -len(word) {
				return nil
			}
		}
		// Numbered matches start at one character. A negative index
		// counts from the longest match, the default without a number.
		start, step := 1, 1
		if nth < 0 {
			start, step, nth = len(word), -1, -nth
		}
		for n := start; n > 0 && n <= len(word); n += step {
			part, _ := split(n)
			if pattern.matches(string(part)) {
				nth--
				if nth == 0 {
					size = n
					break
				}
			}
		}
		if size == 0 {
			return nil
		}
	} else {
		if len(args) != 2 {
			return fmt.Errorf("compset: invalid arguments")
		}
		size, _ = strconv.Atoi(args[1])
		if size < 0 || size > len(word) {
			return nil
		}
	}
	part, rest := split(size)
	if suffix {
		ignored = string(part) + ignored
	} else {
		ignored += string(part)
	}
	m.setShell("I"+key, ignored)
	m.setShell(key, string(rest))
	m.status = 0
	return nil
}
