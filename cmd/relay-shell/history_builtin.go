package main

import (
	"fmt"
	"io"

	"golang.org/x/sys/unix"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

type shellEvent struct {
	id       int
	text     string
	at       time.Time
	duration int
	words    []string
}
type eventHistory struct {
	events           []shellEvent
	last             int
	parent           *eventHistory
	auto             *callFrame
	size, save, file varState
}

func (m *machine) addEvent(line string) {
	// Record shell syntax without evaluating expansions in recalled input.
	words, _ := scanCommandText(line, true, maxArraySize, "c")
	m.addWordEvent(line, words)
}

func (m *machine) addWordEvent(line string, words []string) {
	m.addTimedEvent(line, time.Now(), 0, words)
}

func (m *machine) addTimedEvent(line string, at time.Time, duration int, words []string) {
	h := &m.events
	if len(words) > maxArraySize {
		words = words[len(words)-maxArraySize:]
	}
	h.last++
	h.events = append(h.events, shellEvent{id: h.last, text: line, at: at, duration: duration, words: words})
	m.trimEvents()
}

func (m *machine) historySize() int {
	s, _ := m.lookupVar("HISTSIZE")
	n, _ := strconv.Atoi(s)
	return max(n, 1)
}

func (m *machine) trimEvents() {
	n := m.historySize()
	h := &m.events
	if skip := len(h.events) - n; skip > 0 {
		clear(h.events[:skip])
		h.events = h.events[skip:]
	}
}

// Enumerate newest first, from the last word of each completed event.
// Keep duplicates and empty arguments, just as print -s received them.
func (m *machine) historyWords() []string {
	var result []string
	for i := len(m.events.events) - 1; i >= 0; i-- {
		event := m.events.events[i]
		if !m.eventInteractive && event.id == m.events.last {
			continue
		}
		for j := len(event.words) - 1; j >= 0; j-- {
			result = append(result, event.words[j])
			if len(result) == maxArraySize {
				return result
			}
		}
	}
	return result
}

func (m *machine) historyMap() map[string]string {
	result := make(map[string]string)
	for _, event := range m.events.events {
		// Enumeration skips the current event. Explicit indexing still sees it.
		if m.eventInteractive || event.id != m.events.last {
			result[strconv.Itoa(event.id)] = event.text
		}
	}
	return result
}

func (m *machine) readHistory(path string) {
	if path == "" {
		return
	}
	// Open the requested path directly, even for a bare filename. Never
	// wait for a FIFO writer, read devices or evaluate imported lines.
	const limit = 16 << 20
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOCTTY, 0)
	if err != nil {
		return
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() || st.Size() > limit {
		return
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(data) > limit {
		return
	}
	for text := string(data); text != ""; {
		line, rest, _ := strings.Cut(text, "\n")
		text = rest
		if strings.HasSuffix(line, "\\") {
			var joined strings.Builder
			for strings.HasSuffix(line, "\\") && text != "" {
				joined.WriteString(strings.TrimSuffix(line, "\\"))
				joined.WriteByte('\n')
				line, text, _ = strings.Cut(text, "\n")
			}
			joined.WriteString(line)
			line = joined.String()
		}
		at, duration := time.Now(), 0
		if strings.HasPrefix(line, ": ") {
			meta, cmd, ok := strings.Cut(line[2:], ";")
			start, elapsed, sep := strings.Cut(meta, ":")
			when, e1 := strconv.ParseInt(start, 10, 64)
			seconds, e2 := strconv.Atoi(elapsed)
			if ok && sep && e1 == nil && e2 == nil {
				at, duration, line = time.Unix(when, 0), max(0, seconds), cmd
			}
		} else if strings.HasPrefix(line, "\\:") {
			line = line[1:]
		}
		// History files preserve command text but lose argument boundaries.
		m.addTimedEvent(line, at, duration, importedHistoryWords(line))
	}
}

// A single imported line can contain millions of space-separated words.
// Keep only the suffix observable in the newest-first array.
func importedHistoryWords(line string) []string {
	var words []string
	for len(words) < maxArraySize {
		line = strings.TrimRight(line, " \t\n")
		if line == "" {
			break
		}
		start := strings.LastIndexAny(line, " \t\n") + 1
		words = append(words, line[start:])
		line = line[:start]
	}
	slices.Reverse(words)
	return words
}

func (m *machine) pushHistory(args []string) error {
	size, save := 30, 0
	if len(args) > 1 {
		n, err := strconv.Atoi(args[1])
		if err != nil {
			return fmt.Errorf("HISTSIZE must be an integer")
		}
		size, save = max(1, n), max(0, n)
	}
	if len(args) > 2 {
		n, err := strconv.Atoi(args[2])
		if err != nil {
			return fmt.Errorf("SAVEHIST must be an integer")
		}
		save = max(0, n)
	}
	if len(args) > 3 {
		return fmt.Errorf("too many arguments")
	}
	prev := m.events
	m.events = eventHistory{parent: &prev, size: m.varState("HISTSIZE"), save: m.varState("SAVEHIST"), file: m.varState("HISTFILE")}
	if err := m.storeScalar("HISTSIZE", strconv.Itoa(size)); err != nil {
		m.popHistory()
		return err
	}
	if err := m.storeScalar("SAVEHIST", strconv.Itoa(save)); err != nil {
		m.popHistory()
		return err
	}
	if len(args) == 0 {
		if err := m.unsetVar("HISTFILE"); err != nil {
			m.popHistory()
			return err
		}
		return nil
	}
	if err := m.storeScalar("HISTFILE", args[0]); err != nil {
		m.popHistory()
		return err
	}
	m.readHistory(args[0])
	return nil
}

func (m *machine) popHistory() bool {
	h := m.events
	if h.parent == nil {
		return false
	}
	m.events = *h.parent
	m.restoreVar("HISTSIZE", h.size)
	m.restoreVar("SAVEHIST", h.save)
	m.restoreVar("HISTFILE", h.file)
	return true
}

type eventOptions struct {
	list, reverse, plain, duration, silent, auto bool
	action                                       byte
	editor, stamp, match                         string
}

func (o *eventOptions) parse(cmd string, args []string) ([]string, error) {
	flags := "aAdeEfIiDlLmnpPrRsWt"
	if cmd == "history" {
		flags = "adDEfiLmnpPrt"
		o.list = true
	}
	if cmd == "r" {
		flags = "lnr"
		o.silent = true
	}
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		f := args[0]
		if len(f) < 2 || (f[1] >= '0' && f[1] <= '9') {
			break
		}
		args = args[1:]
		if f == "--" {
			break
		}
		for i := 1; i < len(f); i++ {
			c := f[i]
			if !strings.ContainsRune(flags, rune(c)) {
				return nil, fmt.Errorf("bad option: -%c", c)
			}
			switch c {
			case 'a':
				o.auto = true
			case 'l':
				o.list = true
			case 'r':
				o.reverse = true
			case 'n':
				o.plain = true
			case 'D':
				o.duration = true
			case 's':
				o.silent = true
			case 'p', 'P', 'R', 'W', 'A':
				o.action = c
			case 'd':
				o.stamp = "%H:%M"
			case 'E':
				o.stamp = "%d.%m.%Y %H:%M"
			case 'i':
				o.stamp = "%Y-%m-%d %H:%M"
			case 'f':
				o.stamp = "%m/%d/%Y %H:%M"
			case 'm', 'e', 't':
				val := f[i+1:]
				i = len(f)
				if val == "" && len(args) > 0 {
					val, args = args[0], args[1:]
				} else if val == "" && c != 'm' {
					return nil, fmt.Errorf("argument expected: -%c", c)
				}
				switch c {
				case 'm':
					o.match = val
				case 'e':
					o.editor = val
				case 't':
					o.stamp = val
				}
			}
		}
	}
	return args, nil
}

func (h *eventHistory) number(s string, interactive bool) (int, error) {
	if id, err := strconv.Atoi(s); err == nil {
		if id < 0 {
			if interactive {
				return max(0, h.last+1+id), nil
			}
			return 0, nil
		}
		return id, nil
	}
	// A script can append an event while its current line is still active.
	// Zsh skips that newest event when searching by prefix.
	for i := len(h.events) - 1; i >= 0; i-- {
		e := h.events[i]
		if !interactive && e.id == h.last {
			continue
		}
		if strings.HasPrefix(e.text, s) {
			return e.id, nil
		}
	}
	return 0, fmt.Errorf("event not found: %s", s)
}

func (h *eventHistory) selectEvents(args []string, o eventOptions, interactive bool) ([]shellEvent, error) {
	if len(args) > 2 {
		return nil, fmt.Errorf("too many arguments")
	}
	first, last := max(1, h.last-16), h.last
	if !o.list {
		first = 1
		if interactive {
			first = h.last
		}
	}
	var err error
	if len(args) > 0 {
		first, err = h.number(args[0], interactive)
		if err != nil {
			return nil, err
		}
	}
	if !o.list {
		last = first
	}
	if len(args) == 2 {
		last, err = h.number(args[1], interactive)
		if err != nil {
			return nil, err
		}
	}
	lo := h.last - len(h.events) + 1
	if !o.list && !interactive && (first >= h.last || last >= h.last) {
		return nil, fmt.Errorf("current history line would recurse endlessly, aborted")
	}
	if len(args) < 2 {
		if first > h.last || h.last == 0 || (!o.list && first < lo) {
			return nil, fmt.Errorf("no such event: %d", first)
		}
		first = max(first, lo)
	} else {
		if first > last {
			first, last = last, first
			o.reverse = !o.reverse
		}
		if last < lo {
			return nil, fmt.Errorf("no such event: %d", last)
		}
		if first > h.last {
			return nil, fmt.Errorf("no events in that range")
		}
		first, last = max(first, lo), min(last, h.last)
	}
	selected := h.events[first-lo : last-lo+1]
	if o.reverse {
		result := make([]shellEvent, len(selected))
		for i, e := range selected {
			result[len(selected)-1-i] = e
		}
		return result, nil
	}
	return selected, nil
}

var eventTimeFormat = strings.NewReplacer("%Y", "2006", "%m", "01", "%d", "02", "%H", "15", "%M", "04", "%S", "05", "%%", "%")
var eventEscape = strings.NewReplacer("\n", "\\n", "\t", "\\t", "\r", "\\r")

func (m *machine) historyCommand(argv []string) error {
	var o eventOptions
	cmd := argv[0]
	args, err := o.parse(cmd, argv[1:])
	fail := func(name string, e error) error { m.reportCommandError(name, e); m.status = 1; return nil }
	if err != nil {
		return fail(cmd, err)
	}
	m.status = 0
	switch o.action {
	case 'p':
		if err := m.pushHistory(args); err != nil {
			return fail("fc", err)
		}
		if o.auto {
			m.events.auto = m.frame
		}
		return nil
	case 'P':
		if !m.popHistory() {
			m.status = 1
		}
		return nil
	case 'R':
		path, _ := m.lookupVar("HISTFILE")
		if len(args) > 0 {
			path = args[0]
		}
		m.readHistory(path)
		return nil
	case 'W', 'A':
		if m.eventInteractive {
			return fail("fc", fmt.Errorf("interactive history export unavailable"))
		}
		return nil
	}
	var subs [][2]string
	for len(args) > 0 {
		a, b, ok := strings.Cut(args[0], "=")
		if !ok {
			break
		}
		subs = append(subs, [2]string{a, b})
		args = args[1:]
	}
	m.trimEvents()
	events, err := m.events.selectEvents(args, o, m.eventInteractive)
	if err != nil {
		return fail("fc", err)
	}
	if o.match != "" {
		p, err := m.options().compilePattern(o.match)
		if err != nil {
			return fail("fc", err)
		}
		var matched []shellEvent
		for _, e := range events {
			if p.matches(e.text) {
				matched = append(matched, e)
			}
		}
		if len(matched) == 0 {
			return fail("fc", fmt.Errorf("no matching events found"))
		}
		events = matched
	}
	changed := false
	var script []string
	for _, e := range events {
		line := e.text
		for _, s := range subs {
			if s[0] != "" && strings.Contains(line, s[0]) {
				changed = true
				line = strings.ReplaceAll(line, s[0], s[1])
			}
		}
		if !o.list {
			script = append(script, line)
			continue
		}
		if !o.plain {
			fmt.Printf("%5d  ", e.id)
		}
		if o.stamp != "" {
			fmt.Printf("%s  ", e.at.Format(eventTimeFormat.Replace(o.stamp)))
		}
		if o.duration {
			fmt.Printf("%d:%02d  ", e.duration/60, e.duration%60)
		}
		fmt.Println(eventEscape.Replace(line))
	}
	if !changed && len(subs) > 0 {
		return fail("fc", fmt.Errorf("no substitutions performed"))
	}
	if o.list {
		return nil
	}
	if !o.silent && o.editor != "-" {
		return fail("fc", fmt.Errorf("external history editor unavailable"))
	}
	if m.replayingEvent {
		return fail("fc", fmt.Errorf("current history line would recurse endlessly, aborted"))
	}
	m.replayingEvent = true
	defer func() { m.replayingEvent = false }()
	text := strings.Join(script, "\n")
	fmt.Fprintln(os.Stderr, text)
	return m.runBuiltinText([]string{"eval", "--", text})
}
