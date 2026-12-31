package main

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/chzyer/readline"
)

// Reuse the active terminal. A second reader would lose pasted input
// already buffered by the primary editor.
func (m *machine) vared(args []string) error {
	flags := map[byte]bool{}
	values := map[byte]string{'i': "zle-line-init", 'f': "zle-line-finish"}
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
	ref := args[0]
	name, sub, element := strings.Cut(ref, "[")
	if !namePattern.MatchString(name) {
		return fmt.Errorf("not an identifier: %c%s'", 96, ref)
	}
	st := m.declarationState(name)
	exists := st.set || st.indexed || st.assoc != nil
	if element && flags['c'] && (!exists || flags['a'] || flags['A']) {
		return fmt.Errorf("invalid parameter name: %s", ref)
	}
	if !exists && !flags['c'] {
		return fmt.Errorf("no such variable: %s", ref)
	}
	b := m.editor
	if b == nil {
		return fmt.Errorf("can't access terminal")
	}
	if m.editing != nil {
		return fmt.Errorf("ZLE already active")
	}
	for k := range values {
		if k != 'p' && k != 'i' && k != 'f' {
			return fmt.Errorf("-%c requires Zsh", k)
		}
	}
	if err := m.checkWritable(name); err != nil {
		return err
	}
	ifs, set := m.lookupVar("IFS")
	if !set {
		ifs = " \t\n\x00"
	}
	if !utf8.ValidString(ifs) || !utf8.ValidString(st.value) {
		return fmt.Errorf("expected valid UTF-8")
	}
	draft := st.value
	if element {
		var ok bool
		sub, ok = strings.CutSuffix(sub, "]")
		if !ok || sub == "" || strings.ContainsAny(sub, "[]") {
			return fmt.Errorf("invalid parameter name: %s", ref)
		}
		if st.assoc != nil {
			draft = st.assoc[sub]
		} else {
			pos, err := varedOffset(st, sub)
			if err != nil {
				return err
			}
			draft = ""
			if st.indexed {
				if pos < len(st.array) {
					draft = st.array[pos]
				}
			} else if chars := []rune(st.value); pos < len(chars) {
				draft = string(chars[pos])
			}
		}
	} else if st.indexed || st.assoc != nil {
		for _, v := range st.array {
			if !utf8.ValidString(v) {
				return fmt.Errorf("expected valid UTF-8")
			}
		}
		for k, v := range st.assoc {
			if !utf8.ValidString(k) || !utf8.ValidString(v) {
				return fmt.Errorf("expected valid UTF-8")
			}
		}
		draft = varedJoin(st, ifs)
	}
	if !utf8.ValidString(draft) || strings.IndexFunc(draft, unicode.IsControl) >= 0 {
		return fmt.Errorf("expected a single line of printable text")
	}
	// Isolate navigation, incremental search and uncommitted edits.
	// In particular, accepting a recalled line must never cause the
	// outer prompt to save the edited value as a command.
	commands, err := b.editor.Operation.SetConfig(b.scratch)
	if err != nil {
		return err
	}
	defer b.editor.Operation.SetConfig(commands)
	b.editor.ResetHistory()
	defer b.editor.ResetHistory()
	if flags['h'] {
		for _, event := range m.events.events {
			b.recall(event.text)
		}
		b.recall(b.current)
	}
	b.listEmpty.Store(!flags['e'])
	defer b.listEmpty.Store(false)
	start := &lineEdit{line: []rune(draft), pos: utf8.RuneCountInString(draft)}
	m.varedHook(start, values['i'])
	if m.done || m.interrupted {
		return nil
	}
	draft = string(start.line)
	if start.next == 0 && start.pos != len(start.line) {
		// SetBuffer always places the cursor at the end. Use the first
		// post-key callback to install the position before consuming input.
		b.initial.Store(start)
		b.input.resume.Store(readline.CharBell)
	}
	b.editor.SetVimMode(b.input.configure(m.keys, m.widgets))
	b.editor.SetPrompt(m.renderEditorPrompt(values['p']))
	line := draft
	pos := start.pos
	switch start.next {
	case readline.CharEnter:
	case readline.CharInterrupt:
		err = readline.ErrInterrupt
	default:
		line, err = m.readEditor(b, draft, "vared")
		pos = int(b.cursor.Load())
	}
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
		finish := &lineEdit{line: []rune(line), pos: pos}
		m.varedHook(finish, values['f'])
		if m.done || m.interrupted {
			return nil
		}
		line = string(finish.line)
		if element {
			return m.varedElement(name, sub, line, st)
		}
		assoc := flags['A'] || st.assoc != nil && !flags['a']
		if !assoc && !flags['a'] && !st.indexed {
			return m.assign(name, line, m.types[name])
		}
		fields := varedFields(line, ifs)
		if len(fields) > maxArraySize {
			return fmt.Errorf("array too large")
		}
		if !assoc {
			return m.setArray(name, fields)
		}
		if len(fields)%2 != 0 {
			return declarationError{"", "bad set of key/value pairs for associative array"}
		}
		pairs := make(map[string]string, len(fields)/2)
		var order assocOrder
		for i := 0; i < len(fields); i += 2 {
			k := fields[i]
			if _, found := pairs[k]; !found {
				order.insert(k)
			}
			pairs[k] = fields[i+1]
		}
		return m.setOrderedAssoc(name, pairs, order)
	default:
		return err
	}
}

func (m *machine) varedHook(e *lineEdit, name string) {
	w, ok := m.widgets.lookup(name)
	if !ok || w.Completion != "" {
		return
	}
	e.widgetKey = widgetKey{name, w.Function, "\r"}
	m.runWidget(e, "vared")
}

// Imported events can contain terminal controls or multiple lines.
func (b *widgetBridge) recall(line string) {
	if line != "" && utf8.ValidString(line) && strings.IndexFunc(line, unicode.IsControl) < 0 {
		b.editor.SaveHistory(line)
	}
}

// A subscript is data, never shell source. Accept bounded integer positions
// for indexed arrays and scalars, and literal keys for associations.
func varedOffset(st varState, sub string) (int, error) {
	size := len(st.array)
	if !st.indexed {
		size = utf8.RuneCountInString(st.value)
	}
	i, err := arrayOffset(sub, size)
	if err != nil || i < 0 {
		return 0, fmt.Errorf("invalid subscript: %s", sub)
	}
	return i, nil
}

func (m *machine) varedElement(name, sub, line string, original varState) error {
	// A user widget may have updated another element during the edit.
	st := m.declarationState(name)
	if st.indexed != original.indexed || (st.assoc != nil) != (original.assoc != nil) || st.set != original.set {
		return fmt.Errorf("parameter changed during edit: %s", name)
	}
	if st.assoc != nil {
		pairs := maps.Clone(st.assoc)
		order := st.order
		if _, ok := pairs[sub]; !ok {
			order.Keys = slices.Clone(order.Keys)
			order.insert(sub)
		}
		pairs[sub] = line
		return m.setOrderedAssoc(name, pairs, order)
	}
	i, err := varedOffset(st, sub)
	if err != nil {
		return err
	}
	if st.indexed {
		list := make([]string, max(len(st.array), i+1))
		copy(list, st.array)
		list[i] = line
		return m.setArray(name, list)
	}
	if !utf8.ValidString(st.value) {
		return fmt.Errorf("expected valid UTF-8")
	}
	chars := []rune(st.value)
	value := string(chars[:min(i, len(chars))]) + line + string(chars[min(i+1, len(chars)):])
	return m.assign(name, value, m.types[name])
}

func varedJoin(st varState, ifs string) string {
	var b strings.Builder
	_, width := utf8.DecodeRuneInString(ifs)
	first := true
	add := func(word string) {
		if !first {
			b.WriteString(ifs[:width])
		}
		first = false
		for _, r := range word {
			if r == '\\' || strings.ContainsRune(ifs, r) {
				b.WriteByte('\\')
			}
			b.WriteRune(r)
		}
	}
	if st.assoc != nil {
		keys := slices.Collect(maps.Keys(st.assoc))
		st.order.sortKeys(keys, 17)
		for _, k := range keys {
			add(k)
			add(st.assoc[k])
		}
	} else {
		for _, word := range st.array {
			add(word)
		}
	}
	return b.String()
}

// vared treats a backslash at the start of a whitespace-delimited
// field as a field marker. It can introduce an empty field. After
// a non-space separator the next field has already started.
func varedFields(line, ifs string) []string {
	skipSpace := func() {
		for line != "" {
			r, n := utf8.DecodeRuneInString(line)
			if !ifsSpace(ifs, r) {
				break
			}
			line = line[n:]
		}
	}
	var fields []string
	slashSep := strings.ContainsRune(ifs, '\\')
	skipSpace()
	afterSep := false
	for (line != "" || afterSep) && len(fields) <= maxArraySize {
		if !afterSep && strings.HasPrefix(line, "\\") {
			line = line[1:]
			skipSpace()
			if slashSep {
				fields = append(fields, "")
				afterSep = true
				continue
			}
		}
		var word strings.Builder
		for line != "" {
			r, n := utf8.DecodeRuneInString(line)
			if r == '\\' {
				// With the default IFS a trailing backslash quotes
				// the NUL terminator and contributes no data.
				if len(line) == 1 && strings.ContainsRune(ifs, 0) {
					line = ""
					break
				}
				next, size := utf8.DecodeRuneInString(line[1:])
				if size > 0 && (next == '\\' || strings.ContainsRune(ifs, next)) {
					word.WriteString(line[1 : 1+size])
					line = line[1+size:]
					continue
				}
			}
			if strings.ContainsRune(ifs, r) {
				break
			}
			word.WriteString(line[:n])
			line = line[n:]
		}
		fields = append(fields, word.String())
		// Whitespace around a non-space separator is part of it.
		skipSpace()
		r, n := utf8.DecodeRuneInString(line)
		afterSep = n > 0 && strings.ContainsRune(ifs, r)
		if afterSep {
			line = line[n:]
			skipSpace()
		}
	}
	return fields
}
