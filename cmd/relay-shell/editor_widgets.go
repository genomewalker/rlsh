package main

import (
	"fmt"
	"strconv"
	"strings"
	syncatomic "sync/atomic"
	"unicode"
	"unicode/utf8"

	"github.com/chzyer/readline"
)

type widgetKey struct{ name, function, keys string }

var scheduleWake widgetKey

type lineEdit struct {
	scheduled bool
	widgetKey
	line       []rune
	pos        int
	next       rune
	completion *widgetCompletion
	pending    string
}
type widgetBridge struct {
	input         *editorInput
	scratch       *readline.Config
	history       editorHistory
	nav           historyCursor
	noLineHistory bool
	current       string
	draft         string
	cursor        syncatomic.Int64
	initial       syncatomic.Pointer[lineEdit]
	listEmpty     syncatomic.Bool
	empty         syncatomic.Bool
	settled       syncatomic.Pointer[chan struct{}]
	editor        *readline.Instance
	requests      chan *lineEdit
	replies       chan struct{}
}

// Readline's terminal pauses after Ctrl-D until the operation explicitly
// kicks the next read. Only a translated binding carries a side record.
// A literal Ctrl-D retains its usual delete/EOF behavior. Translate the
// pause to Bell (no buffer mutation) to reach the post-key listener.
func (r *editorInput) attach(cfg *readline.Config) *widgetBridge {
	b := &widgetBridge{input: r, requests: make(chan *lineEdit), replies: make(chan struct{})}
	// Readline's width callback touches search and completion state
	// replaced by SetConfig and used by the input loop. Coalesce
	// SIGWINCH and apply it at the next prompt or before the next key.
	var resized syncatomic.Bool
	var resize func()
	cfg.FuncOnWidthChanged = func(update func()) {
		resize = update
		readline.DefaultOnWidthChanged(func() { resized.Store(true) })
	}
	var key *widgetKey
	var step int
	var pending, separate string
	cfg.FuncFilterInputRune = func(c rune) (rune, bool) {
		if resized.Swap(false) {
			resize()
		}
		// Defer an automatic space or a removable compadd suffix until
		// the next character decides whether it stays in the buffer.
		separate = ""
		if pending != "" && pending != string(c) && unicode.IsPrint(c) && !strings.ContainsRune(" ;&|", c) {
			separate = pending
		}
		if pending != "" && (c == 127 || c == 8) {
			runes := []rune(pending)
			separate = string(runes[:len(runes)-1])
			c = readline.CharBell
		}
		pending = ""
		// Readline v1.5.1 delivers the result before its final GetConfig
		// call. Wait for the associated listener before reconfiguring vi
		// mode. A key consumed by search or completion produces no result
		// and the next terminating key supersedes it. Physical EOF has
		// no listener callback.
		switch c {
		case readline.CharEnter, readline.CharCtrlJ, readline.CharInterrupt, readline.CharDelete:
			ch := make(chan struct{})
			b.settled.Store(&ch)
		case 0:
			b.settled.Store(nil)
		}
		// Let Readline own the search cursor until the next prompt.
		step = 0
		switch c {
		case readline.CharBckSearch, readline.CharFwdSearch:
			b.nav.search = true
		case readline.CharPrev, readline.CharNext:
			if !b.noLineHistory && !b.nav.search && !b.editor.Operation.IsInCompleteSelectMode() && !b.editor.Operation.IsEnableVimMode() {
				step = -1
				if c == readline.CharNext {
					step = 1
				}
				return readline.CharBell, true
			}
		}
		if c == readline.CharDelete {
			if w := r.widget.Swap(nil); w != nil {
				if w != &scheduleWake && b.editor.Operation.IsInCompleteSelectMode() {
					return 0, false
				}
				key = w
				return readline.CharBell, true
			}
			if b.listEmpty.Load() && b.empty.Load() && b.editor.Operation.IsNormalMode() {
				// The terminal paused for Ctrl-D. Tab does not resume it.
				b.editor.Terminal.KickRead()
				return readline.CharTab, true
			}
		}
		return c, true
	}
	cfg.SetListener(func(line []rune, pos int, c rune) ([]rune, int, bool) {
		// SetBuffer redraws immediately. Wait for the initial callback
		// after EnterRawMode so the tty cannot consume early edits.
		if c == 0 {
			resized.Store(false)
			resize()
			if b.draft != "" {
				b.editor.Operation.SetBuffer(b.draft)
			}
		}
		// Readline resets the line before reporting Enter. Preserve the
		// last cursor for finish widgets, including edits made by widgets.
		if c != 0 && c != readline.CharEnter && c != readline.CharCtrlJ {
			if key == nil {
				b.nav.result = ""
			}
			b.cursor.Store(int64(pos))
		}
		if c == readline.CharBell {
			if step != 0 {
				updated, ok := b.nav.move(line, step)
				if !ok {
					return nil, 0, false
				}
				b.empty.Store(len(updated) == 0)
				b.cursor.Store(int64(len(updated)))
				return updated, len(updated), true
			}
			if e := b.initial.Swap(nil); e != nil {
				b.cursor.Store(int64(e.pos))
				return e.line, e.pos, true
			}
		}
		if c != 0 {
			b.empty.Store(len(line) == 0)
			if ch := b.settled.Swap(nil); ch != nil {
				close(*ch)
			}
		}
		// Readline also calls this from the prompt goroutine with c=0.
		if c != 0 && separate != "" && pos <= len(line) {
			start := pos
			if c != readline.CharBell {
				if pos == 0 || line[pos-1] != c {
					return nil, 0, false
				}
				start--
			}
			insert := []rune(separate)
			separate = ""
			left := append(line[:start:start], insert...)
			next := pos + len(insert)
			b.cursor.Store(int64(next))
			b.empty.Store(false)
			return append(left, line[start:]...), next, true
		}
		if c != readline.CharBell || key == nil {
			return nil, 0, false
		}
		e := &lineEdit{widgetKey: *key, scheduled: key == &scheduleWake, line: line, pos: pos}
		key = nil
		b.requests <- e
		<-b.replies
		pending = e.pending
		r.resume.Store(e.next)
		b.editor.Terminal.KickRead()
		b.cursor.Store(int64(e.pos))
		b.empty.Store(len(e.line) == 0)
		return e.line, e.pos, true
	})
	return b
}

func (m *machine) lineHook(e *lineEdit, context, name string) {
	w, ok := m.widgets.lookup(name)
	if !ok || w.Completion != "" {
		return
	}
	e.widgetKey = widgetKey{name, w.Function, "\r"}
	m.runWidget(e, context)
}

// Run the same line hooks for commands, continuations and parameter edits.
// A canceled edit never reaches the finish widget or the parser.
func (m *machine) editLine(b *widgetBridge, draft, context, initName, finishName string) (string, error) {
	b.nav = historyCursor{lines: b.history, at: len(b.history)}
	defer func() { b.nav = historyCursor{} }()
	start := &lineEdit{line: []rune(draft), pos: utf8.RuneCountInString(draft)}
	m.lineHook(start, context, initName)
	if m.done || m.interrupted {
		return "", readline.ErrInterrupt
	}
	draft = string(start.line)
	if start.next == 0 && start.pos != len(start.line) {
		// SetBuffer always places the cursor at the end. Use the first
		// post-key callback to install the position before consuming input.
		b.initial.Store(start)
		b.input.resume.Store(readline.CharBell)
	}
	b.editor.SetVimMode(b.input.configure(m.keys, m.widgets, m.compctls.active()))
	var err error
	line := draft
	pos := start.pos
	switch start.next {
	case readline.CharEnter:
	case readline.CharInterrupt:
		err = readline.ErrInterrupt
	default:
		line, err = m.readEditor(b, draft, context)
		pos = int(b.cursor.Load())
	}
	if err != nil {
		return "", err
	}
	if m.done || m.interrupted {
		return "", readline.ErrInterrupt
	}
	if _, ok := m.widgets.lookup(finishName); !ok {
		return line, nil
	}
	finish := &lineEdit{line: []rune(line), pos: pos}
	m.lineHook(finish, context, finishName)
	if m.done || m.interrupted {
		return "", readline.ErrInterrupt
	}
	return string(finish.line), nil
}

// Readline waits for its input goroutine. Service callbacks synchronously
// here, where command state, traps and job control live.
func (m *machine) readEditor(b *widgetBridge, draft, context string) (string, error) {
	b.empty.Store(draft == "")
	b.cursor.Store(int64(utf8.RuneCountInString(draft)))
	arm := func() {
		var next int64
		if len(m.scheduled) > 0 {
			next = max(1, m.scheduled[0].When)
		}
		b.input.deadline.Store(next)
	}
	arm()
	defer b.input.deadline.Store(0)
	var line string
	var err error
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.draft = draft
		line, err = b.editor.Readline()
		b.draft = ""
	}()
	for {
		select {
		case <-done:
			if ch := b.settled.Load(); ch != nil {
				<-*ch
			}
			return line, err
		case e := <-b.requests:
			if e.scheduled {
				// Idle timers run in shell scope, without widget locals.
				status, pipe := m.status, m.pipe
				m.idleWidget = func(args []string) error {
					if len(args) == 0 {
						return nil
					}
					w, _ := m.widgets.lookup(args[0])
					e.widgetKey = widgetKey{name: args[0], function: w.Function}
					defer m.enterWidget(e, context)()
					return e.action(m, args)
				}
				m.runScheduled(b)
				m.idleWidget = nil
				if !m.done && !m.interrupted {
					m.status, m.pipe = status, pipe
				}
			} else {
				m.runWidget(e, context)
			}
			if m.done || m.interrupted {
				e.next = readline.CharInterrupt
			}
			arm()
			b.replies <- struct{}{}
		}
	}
}

func (m *machine) runWidget(e *lineEdit, context string) {
	status, pipe := m.status, m.pipe
	defer func() {
		if !m.done && !m.interrupted {
			m.status, m.pipe = status, pipe
		}
	}()
	defer m.enterWidget(e, context)()
	if w, _ := m.widgets.lookup(e.name); w.Completion != "" {
		e.completeWidget(m, w, nil)
	} else if e.function == "" {
		if err := e.action(m, []string{e.name}); err != nil {
			m.fail(err)
		}
	} else {
		m.callWidget(e.function, nil)
	}
}

func (m *machine) enterWidget(e *lineEdit, context string) func() {
	saved := map[string]savedLocal{}
	// Shadow existing parameters, including exported and typed names.
	// The input itself never becomes shell source during dispatch.
	for k, v := range map[string]string{
		"BUFFER": "", "LBUFFER": "", "RBUFFER": "", "CURSOR": "",
		"WIDGET": e.name, "WIDGETFUNC": e.function, "KEYS": e.keys,
		"KEYMAP": "main", "CONTEXT": context, "NUMERIC": "",
	} {
		m.saveBinding(saved, k)
		delete(m.ties, k)
		delete(m.types, k)
		delete(m.justifications, k)
		delete(m.caseFlags, k)
		delete(m.hideValue, k)
		delete(m.unique, k)
		m.markReadonly(k, v != "")
		m.unsetVar(k)
		if k != "NUMERIC" {
			m.setShell(k, v)
		}
	}
	if m.types == nil {
		m.types = map[string]string{}
	}
	m.types["CURSOR"] = integerKind(10)
	m.editing = e
	e.sync(m)
	return func() {
		m.editing = nil
		m.restoreLocals(saved)
	}
}

// Use the normal function frame, including its recursion limit. Nested
// calls edit the same line and propagate the function's exit status.
func (m *machine) callWidget(name string, args []string) {
	if _, ok := m.lazy[name]; ok && m.procedures[name] == nil && !m.disabledFunctions[name] {
		if err := m.loadFunction(name); err != nil {
			m.fail(err)
			return
		}
	}
	if body := m.procedures[name]; body != nil && !m.disabledFunctions[name] {
		m.callFunction(body, append([]string{name}, args...), name, nil)
	} else {
		m.fail(fmt.Errorf("zle: no such shell function: %s", name))
	}
}

func (e *lineEdit) sync(m *machine) {
	e.pos = max(0, min(e.pos, len(e.line)))
	m.setShell("BUFFER", string(e.line))
	m.setShell("LBUFFER", string(e.line[:e.pos]))
	m.setShell("RBUFFER", string(e.line[e.pos:]))
	m.setShell("CURSOR", strconv.Itoa(e.pos))
}

func (e *lineEdit) assign(m *machine, k, v string) (bool, error) {
	switch k {
	case "CURSOR":
		n, err := strconv.Atoi(v)
		if err != nil {
			return true, err
		}
		e.pos = n
	case "BUFFER", "LBUFFER", "RBUFFER":
		for _, c := range v {
			if unicode.IsControl(c) {
				return true, fmt.Errorf("zle: control character in %s", k)
			}
		}
		switch k {
		case "BUFFER":
			e.line = []rune(v)
		case "LBUFFER":
			left := []rune(v)
			e.line, e.pos = append(left, e.line[e.pos:]...), len(left)
		case "RBUFFER":
			e.line = append(e.line[:e.pos:e.pos], []rune(v)...)
		}
	default:
		return false, nil
	}
	e.sync(m)
	return true, nil
}

func (e *lineEdit) action(m *machine, args []string) error {
	if len(args) == 0 {
		return nil
	}
	name, args := args[0], args[1:]
	w, _ := m.widgets.lookup(name)
	saved := map[string]savedLocal{}
	defer m.restoreLocals(saved)
	set := func(k, v string) {
		m.saveBinding(saved, k)
		m.setShell(k, v)
	}
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		opts := args[0][1:]
		args = args[1:]
		if opts == "" || opts == "-" {
			break
		}
		for _, c := range opts {
			switch c {
			case 'w':
				set("WIDGET", name)
				set("WIDGETFUNC", w.Function)
			case 'N':
				m.saveBinding(saved, "NUMERIC")
				if err := m.unsetVar("NUMERIC"); err != nil {
					return err
				}
			case 'K', 'n':
				if len(args) == 0 {
					return fmt.Errorf("argument required: -%c", c)
				}
				arg := args[0]
				args = args[1:]
				if c == 'K' {
					if m.keys == nil {
						m.initKeys()
					}
					if _, ok := m.keys.Names[arg]; !ok {
						return fmt.Errorf("no such keymap: %s", arg)
					}
					set("KEYMAP", arg)
				} else {
					n, _ := strconv.ParseInt(arg, 10, 32)
					set("NUMERIC", strconv.FormatInt(n, 10))
				}
			default:
				return fmt.Errorf("bad option: -%c", c)
			}
		}
	}
	if m.compctls.active() && controlWidget(w.Builtin) {
		w.Completion = w.Builtin
	}
	if w.Completion != "" {
		e.completeWidget(m, w, args)
		return nil
	}
	if w.Function != "" {
		m.callWidget(w.Function, args)
		return nil
	}
	count := 1
	if value, ok := m.lookupVar("NUMERIC"); ok {
		count, _ = strconv.Atoi(value)
	}
	if historyAction(w.Builtin) {
		e.navigate(m, w.Builtin, count)
		e.sync(m)
		return nil
	}
	// Bound character movement separately from history counts.
	count = max(-len(e.line), min(len(e.line), count))
	switch w.Builtin {
	case "accept-line":
		e.next = readline.CharEnter
	case "send-break":
		e.next = readline.CharInterrupt
	case "beginning-of-line":
		e.pos = 0
	case "end-of-line":
		e.pos = len(e.line)
	case "backward-char":
		e.pos -= count
	case "forward-char":
		e.pos += count
	case "kill-line":
		e.line = e.line[:e.pos]
	case "kill-whole-line":
		e.line = nil
	case "backward-delete-char", "vi-backward-delete-char", "delete-char":
		if w.Builtin != "delete-char" {
			count = -count
		}
		end := max(0, min(len(e.line), e.pos+count))
		lo, hi := min(e.pos, end), max(e.pos, end)
		e.line = append(e.line[:lo:lo], e.line[hi:]...)
		e.pos = lo
	default:
		return fmt.Errorf("unsupported widget: %s", name)
	}
	e.sync(m)
	return nil
}
