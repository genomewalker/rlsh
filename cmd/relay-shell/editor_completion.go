package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// A completion function gathers candidates on the prompt goroutine. Never
// evaluate the command being edited to get its words, or parse a candidate
// as shell source while inserting it.
type widgetCompletion struct {
	tags         completionTags
	arguments    *argumentCompletion
	loadFailed   bool
	word         completionWord
	end, current int
	words        []string
	closed       bool
	prefix       string
	groups       []*completionGroup
	positions    map[groupKey]int
	descriptions []descriptionBatch
	count        int
	common       string
}

func completionAt(line []rune, pos int) *widgetCompletion {
	c := &widgetCompletion{}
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
	// An existing closing quote stays to the right of the cursor.
	if len(raw) >= 2 && (raw[0] == '"' || raw[0] == '\'') && raw[len(raw)-1] == raw[0] && c.word.quote == 0 && !strings.Contains(raw[1:len(raw)-1], raw[:1]) {
		c.closed = true
		c.word.quote = rune(raw[0])
		raw = raw[:len(raw)-1]
	}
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
		delete(m.hideValue, k)
		delete(m.unique, k)
		m.markReadonly(k, false)
		m.unsetVar(k)
	}
	m.setShell("PREFIX", raw)
	c.prefix = raw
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
	before, cursor := string(e.line), e.pos
	e.runCompletion(m, c, w, args)
	m.status = 1
	if before != string(e.line) || m.interrupted || m.done {
		return
	}
	if c.count == 0 {
		// If compinit cannot load a helper, let Readline try its usual
		// completion once. A valid widget returning no matches owns Tab.
		if c.loadFailed && w.Function == "_main_complete" && e.name == "expand-or-complete" && e.keys == "\t" && e.next == 0 && cursor == e.pos && state["insert"] != "" {
			e.next = '\t'
		}
		return
	}
	m.status = 0
	if strings.TrimPrefix(w.Completion, ".") == "list-choices" || m.assoc["compstate"]["insert"] == "" {
		return
	}
	value, space, pending := c.insertion(m.assoc["compstate"]["insert"])
	if q := c.word.quote; q != 0 {
		quote := string(q)
		value = quote + value
		if !c.closed && space {
			value += quote
		}
	}
	e.pending = pending
	if space {
		e.pending = " "
	}
	left := append(e.line[:c.word.start:c.word.start], []rune(value)...)
	e.pos = len(left)
	if c.closed {
		left = append(left, c.word.quote)
	}
	e.line = append(left, e.line[c.end:]...)
	e.sync(m)
}

// The editor owns the terminal while a completion function runs. Start
// with stdin closed, as ZLE does. A widget may open its own input with
// exec, but that handle must never replace the editor's input on return.
func (e *lineEdit) runCompletion(m *machine, c *widgetCompletion, w widget, args []string) {
	input, owned := os.Stdin, m.descriptors[0]
	os.Stdin, m.descriptors[0] = nil, nil
	e.completion = c
	defer func() {
		e.completion = nil
		if f := m.descriptors[0]; f != nil {
			f.Close()
		}
		os.Stdin, m.descriptors[0] = input, owned
	}()
	m.status = 0
	m.callWidget(w.Function, args)
}

type completionMatch struct {
	text, suffix, remove string
	space                bool
}

type groupKey struct {
	name     string
	unsorted bool
}

// Reserve positions independently of actual matches. Empty groups must not
// take part in insertion or single-match detection. Zsh reserves -V before
// -J for each name, keeping every position already allocated.
func (c *widgetCompletion) reserveGroups(names []string) {
	if c.positions == nil {
		c.positions = make(map[groupKey]int)
		for _, g := range c.groups {
			c.reserveGroup(g.groupKey)
		}
	}
	for _, name := range names {
		c.reserveGroup(groupKey{name, true})
		c.reserveGroup(groupKey{name, false})
	}
}

func (c *widgetCompletion) reserveGroup(key groupKey) {
	if _, ok := c.positions[key]; !ok {
		c.positions[key] = len(c.positions)
	}
}

type completionGroup struct {
	groupKey
	items []completionMatch
	seen  map[completionMatch]bool
}

func (c *widgetCompletion) group(name string, unsorted bool) *completionGroup {
	for _, g := range c.groups {
		if g.name == name && g.unsorted == unsorted {
			return g
		}
	}
	key := groupKey{name, unsorted}
	if c.positions != nil {
		c.reserveGroup(key)
	}
	g := &completionGroup{groupKey: key, seen: make(map[completionMatch]bool)}
	c.groups = append(c.groups, g)
	return g
}

// Keep the shared prefix separate from explicit suffixes. The latter
// only appear after a match has been selected.
func (c *widgetCompletion) add(g *completionGroup, item completionMatch) {
	if g.seen[item] {
		return
	}
	g.seen[item] = true
	g.items = append(g.items, item)
	if c.count == 0 {
		c.common = item.text
	} else {
		for i, r := range c.common {
			if i >= len(item.text) {
				c.common = c.common[:i]
				break
			}
			other, _ := utf8.DecodeRuneInString(item.text[i:])
			if r != other {
				c.common = c.common[:i]
				break
			}
		}
	}
	c.count++
}

func (c *widgetCompletion) insertion(mode string) (string, bool, string) {
	index, err := strconv.Atoi(mode)
	selectOne := err == nil && index >= 0 || mode == "menu" && c.count > 1
	if !selectOne && mode != "all" {
		first := c.groups[0].items[0]
		for _, g := range c.groups {
			if len(g.items) > 1 || g.items[0] != first {
				return c.common, false, ""
			}
		}
		if first.remove != "" && first.remove == first.suffix {
			return first.text, false, first.remove
		}
		return first.text + first.suffix, first.space, ""
	}
	if mode == "menu" {
		index = 1
	}
	if index == 0 {
		index = c.count
	}
	index = (index - 1) % c.count
	if c.positions != nil {
		sort.Slice(c.groups, func(i, j int) bool {
			return c.positions[c.groups[i].groupKey] < c.positions[c.groups[j].groupKey]
		})
	}
	var items []string
	var space bool
	for _, g := range c.groups {
		if !g.unsorted {
			sort.SliceStable(g.items, func(i, j int) bool { return g.items[i].text < g.items[j].text })
		}
		if selectOne {
			if index < len(g.items) {
				item := g.items[index]
				return item.text + item.suffix, false, ""
			}
			index -= len(g.items)
			continue
		}
		for _, item := range g.items {
			items = append(items, item.text+item.suffix)
			space = item.space
		}
	}
	return strings.Join(items, " "), space, ""
}

type compaddOptions struct {
	filters                                   []string
	array, keys, unmatched, literal, unsorted bool
	file, removable                           bool
	group                                     string
	args                                      map[byte]string
}

func parseCompadd(args []string) (compaddOptions, []string, error) {
	o := compaddOptions{args: map[byte]string{}}
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		flags := args[0][1:]
		args = args[1:]
		if flags == "" || flags == "-" {
			break
		}
		for flags != "" {
			opt := flags[0]
			flags = flags[1:]
			switch opt {
			case 'a':
				o.array = true
			case 'k':
				o.array, o.keys = true, true
			case 'U':
				o.unmatched = true
			case 'Q':
				o.literal = true
			case 'f':
				o.file = true
			case 'q':
				o.removable = true
			case 'o':
				// Display ordering is independent of insertion order.
				if flags != "" {
					flags = ""
				} else if len(args) > 0 && (args[0] == "nosort" || args[0] == "reverse" || args[0] == "match" || args[0] == "display") {
					args = args[1:]
				}
			case 'n', 'l', '2': // Only affect list display.
			case 'P', 'S', 'p', 's', 'i', 'I', 'J', 'V', 'X', 'd', 'W', 'D', 'A', 'O', 'M':
				v := flags
				flags = ""
				if v == "" {
					if len(args) == 0 {
						return o, nil, fmt.Errorf("compadd: missing argument: -%c", opt)
					}
					v, args = args[0], args[1:]
				}
				if opt == 'M' {
					o.args[opt] += " " + v
				}
				if opt == 'D' {
					o.filters = append(o.filters, v)
				}
				if _, set := o.args[opt]; !set {
					o.args[opt] = v
					if opt == 'J' || opt == 'V' {
						o.group, o.unsorted = v, opt == 'V'
					}
				}
			default:
				return o, nil, fmt.Errorf("compadd: unsupported option: -%c", opt)
			}
		}
	}
	return o, args, nil
}

func (m *machine) compadd(args []string) error {
	if m.editing == nil || m.editing.completion == nil {
		return fmt.Errorf("compadd: can only be called from completion function")
	}
	c := m.editing.completion
	o, args, err := parseCompadd(args)
	if err != nil {
		return err
	}
	prefix, _ := m.lookupVar("PREFIX")
	suffix, _ := m.lookupVar("SUFFIX")
	iprefix, _ := m.lookupVar("IPREFIX")
	isuffix, _ := m.lookupVar("ISUFFIX")
	if prefix == c.prefix {
		prefix = c.word.text
	}
	matcher := parseCompletionMatcher(o.args['M'])
	visible := o.args['P']
	tail, explicit := o.args['S']
	m.status = 1
	var group *completionGroup
	// Output options select candidates without inserting them. Keep indices
	// in the original argument list so -D works with parallel arrays, even
	// when the input array itself is a destination.
	_, output := o.args['O']
	_, matches := o.args['A']
	filter := output || matches || len(o.filters) > 0
	var selected []string
	var indices []int
	index := -1
	add := func(s string) {
		index++
		part := o.args['p'] + s + o.args['s']
		if !o.unmatched {
			matched := matcher.prefix(part, prefix) || matcher.prefix(visible+part, prefix)
			if !matched || !matcher.suffix(part, suffix) || len(prefix)+len(suffix) > len(visible)+len(part) {
				return
			}
		}
		if filter {
			indices = append(indices, index)
			selected = append(selected, s)
			return
		}
		if !o.literal {
			var ok bool
			part, ok = c.word.quoteSuffix(part, true)
			if !ok {
				return
			}
		}
		item := completionMatch{text: iprefix + o.args['i'] + visible + part, suffix: tail + isuffix + o.args['I'], space: !explicit}
		if o.removable && explicit {
			item.remove = tail
		}
		if o.file && !explicit && !strings.HasSuffix(s, "/") {
			item.space = false
			if !filepath.IsAbs(s) || o.args['W'] != "" {
				if info, err := os.Stat(filepath.Join(o.args['W'], s)); err == nil {
					if info.IsDir() {
						item.suffix = "/" + item.suffix
					} else {
						item.space = true
					}
				}
			}
		}
		name := item.text + item.suffix
		if name == "" || !utf8.ValidString(name) || strings.IndexFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) != -1 {
			return
		}
		// Success means a candidate matched, even if it was already added.
		m.status = 0
		if group == nil {
			group = c.group(o.group, o.unsorted)
		}
		c.add(group, item)
	}
	for _, arg := range args {
		if !o.array {
			add(arg)
			continue
		}
		if table := m.assoc[arg]; table != nil {
			flags := paramFlags{}
			if o.keys {
				flags.opts = "k"
			}
			for _, value := range flags.entries(wordEnv{machine: m, shell: m.vars}, arg, table) {
				add(value)
			}
		} else {
			for _, s := range m.arrays[arg] {
				add(s)
			}
		}
	}
	if filter {
		for _, name := range o.filters {
			original := m.arrays[name]
			var values []string
			for _, i := range indices {
				if i < len(original) {
					values = append(values, original[i])
				}
			}
			if err := m.setArray(name, values); err != nil {
				return err
			}
		}
		for _, opt := range []byte{'O', 'A'} {
			if name, ok := o.args[opt]; ok {
				if err := m.setArray(name, append([]string(nil), selected...)); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if state := m.assoc["compstate"]; state != nil {
		state["nmatches"] = strconv.Itoa(c.count)
		common := c.common
		if q := c.word.quote; q != 0 {
			common = string(q) + common
			if c.closed {
				common += string(q)
			}
		}
		state["unambiguous"] = common
		state["unambiguous_cursor"] = strconv.Itoa(1 + utf8.RuneCountInString(common))
	}
	return nil
}
