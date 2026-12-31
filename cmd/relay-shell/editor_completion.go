package main

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// A completion function gathers candidates on the prompt goroutine. Never
// evaluate the command being edited to get its words, or parse a candidate
// as shell source while inserting it.
type widgetCompletion struct {
	word         completionWord
	end, current int
	words        []string
	matches      map[string]bool // true if the match takes an automatic space
}

func completionAt(line []rune, pos int) *widgetCompletion {
	c := &widgetCompletion{matches: map[string]bool{}}
	stopped := false
	token := func(w completionWord, end int, sep rune) bool {
		here := w.start <= pos && pos <= end
		if here || end > w.start {
			c.words = append(c.words, string(line[w.start:end]))
			if here {
				c.word, c.end, c.current = w, end, len(c.words)
			}
		}
		if strings.ContainsRune("|;&\n", sep) {
			if end >= pos {
				stopped = true
				return false
			}
			c.words = nil
		}
		return true
	}
	w, ok := scanCompletionTokens(line, token)
	if !ok {
		return nil
	}
	if !stopped {
		token(w, len(line), 0)
	}
	if c.current == 0 || c.word.escape {
		return nil
	}
	return c
}

func (e *lineEdit) completeWidget(m *machine, w widget, args []string) {
	m.status = 1
	if e.completion != nil {
		return
	}
	c := completionAt(e.line, e.pos)
	if c == nil {
		return
	}
	raw := c.words[c.current-1]
	state := map[string]string{"context": "command", "nmatches": "0", "insert": "automenu-unambiguous"}
	if q := c.word.quote; q != 0 {
		if !strings.HasPrefix(raw, string(q)) {
			return
		}
		raw = strings.TrimPrefix(raw, string(q))
		state["quote"] = string(q)
		state["quoting"] = "single"
		if q == '"' {
			state["quoting"] = "double"
		}
	}
	saved := map[string]savedLocal{}
	defer m.restoreLocals(saved)
	for _, k := range []string{"PREFIX", "SUFFIX", "IPREFIX", "ISUFFIX", "CURRENT", "words", "compstate"} {
		m.saveBinding(saved, k)
		delete(m.ties, k)
		delete(m.types, k)
		delete(m.justifications, k)
		delete(m.caseFlags, k)
		delete(m.unique, k)
		m.markReadonly(k, false)
		m.unsetVar(k)
	}
	m.setShell("PREFIX", raw)
	for _, k := range []string{"SUFFIX", "IPREFIX", "ISUFFIX"} {
		m.setShell(k, "")
	}
	m.types["CURRENT"] = integerKind(10)
	m.setShell("CURRENT", strconv.Itoa(c.current))
	if err := m.setArray("words", c.words); err != nil {
		m.fail(err)
		return
	}
	if err := m.setAssoc("compstate", state); err != nil {
		m.fail(err)
		return
	}
	before := string(e.line)
	e.completion = c
	m.status = 0
	m.callWidget(w.Function, args)
	e.completion = nil
	m.status = 1
	if len(c.matches) == 0 || before != string(e.line) || m.interrupted || m.done {
		return
	}
	m.status = 0
	if strings.TrimPrefix(w.Completion, ".") == "list-choices" || m.assoc["compstate"]["insert"] == "" {
		return
	}
	var common []rune
	for s := range c.matches {
		r := []rune(s)
		if common == nil {
			common = r
			continue
		}
		i := 0
		for i < len(common) && i < len(r) && common[i] == r[i] {
			i++
		}
		common = common[:i]
	}
	if len(c.matches) > 1 && len(common) <= len([]rune(c.word.text)) {
		return
	}
	q := c.word.quote
	value, ok := (completionWord{quote: q}).quoteSuffix(string(common), true)
	if !ok {
		return
	}
	if q != 0 {
		value = string(q) + value
		if len(c.matches) == 1 {
			value += string(q)
		}
	}
	e.space = len(c.matches) == 1 && c.matches[string(common)]
	left := append(e.line[:c.word.start:c.word.start], []rune(value)...)
	e.pos = len(left)
	e.line = append(left, e.line[c.end:]...)
	e.sync(m)
}

func (m *machine) compadd(args []string) error {
	if m.editing == nil || m.editing.completion == nil {
		return fmt.Errorf("compadd: can only be called from completion function")
	}
	c := m.editing.completion
	prefix, suffix := "", ""
	array, space := false, true
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		opt := args[0][1:]
		args = args[1:]
		if opt == "" || opt == "-" {
			break
		}
		switch opt[0] {
		case 'P', 'S':
			v := opt[1:]
			if v == "" {
				if len(args) == 0 {
					return fmt.Errorf("compadd: missing argument: -%s", opt)
				}
				v, args = args[0], args[1:]
			}
			if opt[0] == 'P' {
				prefix = v
			} else {
				suffix, space = v, false
			}
		default:
			if opt != "a" {
				return fmt.Errorf("compadd: unsupported option: -%s", opt)
			}
			array = true
		}
	}
	m.status = 1
	add := func(s string) {
		name := prefix + s + suffix
		if name == "" || !utf8.ValidString(name) || strings.IndexFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) != -1 {
			return
		}
		if !strings.HasPrefix(name, c.word.text) && !strings.HasPrefix(s, c.word.text) {
			return
		}
		if _, found := c.matches[name]; !found {
			c.matches[name] = space
			m.status = 0
		}
	}
	for _, arg := range args {
		if array {
			for _, s := range m.arrays[arg] {
				add(s)
			}
		} else {
			add(arg)
		}
	}
	if state := m.assoc["compstate"]; state != nil {
		state["nmatches"] = strconv.Itoa(len(c.matches))
	}
	return nil
}
