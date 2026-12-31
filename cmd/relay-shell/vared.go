package main

import (
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/chzyer/readline"
)

// Reuse the active terminal. A second reader would lose pasted input
// already buffered by the primary editor.
func (m *machine) vared(args []string) error {
	flags := map[byte]bool{}
	values := map[byte]string{}
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		word := args[0]
		args = args[1:]
		if word == "--" || word == "-" {
			break
		}
		for i := 1; i < len(word); i++ {
			c := word[i]
			switch c {
			case 'a', 'A', 'c', 'e', 'g', 'h':
				flags[c] = true
			case 'p', 'r', 'M', 'm', 'i', 'f', 't':
				if i+1 < len(word) {
					values[c] = word[i+1:]
					i = len(word)
				} else if len(args) > 0 {
					values[c], args = args[0], args[1:]
				} else {
					return fmt.Errorf("argument expected: -%c", c)
				}
			default:
				return fmt.Errorf("bad option: -%c", c)
			}
		}
	}
	if len(args) == 0 {
		return fmt.Errorf("not enough arguments")
	}
	if len(args) > 1 {
		return fmt.Errorf("too many arguments")
	}
	if flags['a'] && flags['A'] {
		return fmt.Errorf("specify only one of -a and -A")
	}
	if !flags['c'] {
		for _, opt := range []byte{'a', 'A'} {
			if flags[opt] {
				m.reportCommandError("vared", fmt.Errorf("-%c ignored", opt))
				delete(flags, opt)
			}
		}
	}
	name := args[0]
	if !namePattern.MatchString(name) {
		return fmt.Errorf("not an identifier: %c%s'", 96, name)
	}
	draft, ok := m.lookupVar(name)
	_, indexed := m.arrays[name]
	if !ok && !indexed && m.assoc[name] == nil && !flags['c'] {
		return fmt.Errorf("no such variable: %s", name)
	}
	b := m.editor
	if b == nil {
		return fmt.Errorf("can't access terminal")
	}
	if m.editing != nil {
		return fmt.Errorf("ZLE already active")
	}
	if indexed || m.assoc[name] != nil || flags['a'] || flags['A'] {
		return fmt.Errorf("array editing requires Zsh")
	}
	for k := range values {
		if k != 'p' {
			return fmt.Errorf("-%c requires Zsh", k)
		}
	}
	if err := m.checkWritable(name); err != nil {
		return err
	}
	if !utf8.ValidString(draft) || strings.IndexFunc(draft, unicode.IsControl) >= 0 {
		return fmt.Errorf("expected a single line of printable text")
	}
	b.editor.SetVimMode(b.input.configure(m.keys, m.widgets))
	b.editor.SetPrompt(m.renderEditorPrompt(values['p']))
	line, err := m.readEditor(b, draft, "vared")
	if m.done {
		return nil
	}
	switch err {
	case readline.ErrInterrupt:
		m.interrupted = true
		m.status = 130
		return nil
	case io.EOF:
		m.status = 1
		return nil
	case nil:
		return m.assign(name, line, m.types[name])
	default:
		return err
	}
}
