package main

import (
	"fmt"
	"strconv"
	syncatomic "sync/atomic"
	"unicode"

	"github.com/chzyer/readline"
)

type widgetKey struct{ name, function, keys string }
type lineEdit struct {
	widgetKey
	line []rune
	pos  int
	next rune
}
type widgetBridge struct {
	input     *editorInput
	scratch   *readline.Config
	current   string
	draft     string
	listEmpty syncatomic.Bool
	empty     syncatomic.Bool
	settled   syncatomic.Pointer[chan struct{}]
	editor    *readline.Instance
	requests  chan *lineEdit
	replies   chan struct{}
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
	cfg.FuncFilterInputRune = func(c rune) (rune, bool) {
		if resized.Swap(false) {
			resize()
		}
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
		if c == readline.CharDelete {
			if w := r.widget.Swap(nil); w != nil {
				if b.editor.Operation.IsInCompleteSelectMode() {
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
		if c != 0 {
			b.empty.Store(len(line) == 0)
			if ch := b.settled.Swap(nil); ch != nil {
				close(*ch)
			}
		}
		// Readline also calls this from the prompt goroutine with c=0.
		if c != readline.CharBell || key == nil {
			return nil, 0, false
		}
		e := &lineEdit{widgetKey: *key, line: line, pos: pos}
		key = nil
		b.requests <- e
		<-b.replies
		r.resume.Store(e.next)
		b.editor.Terminal.KickRead()
		b.empty.Store(len(e.line) == 0)
		return e.line, e.pos, true
	})
	return b
}

// Readline waits for its input goroutine. Service callbacks synchronously
// here, where command state, traps and job control live.
func (m *machine) readEditor(b *widgetBridge, draft, context string) (string, error) {
	b.empty.Store(draft == "")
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
			m.runWidget(e, context)
			if m.done || m.interrupted {
				e.next = readline.CharInterrupt
			}
			b.replies <- struct{}{}
		}
	}
}

func (m *machine) runWidget(e *lineEdit, context string) {
	status, pipe := m.status, m.pipe
	saved := map[string]savedLocal{}
	defer func() {
		m.editing = nil
		m.restoreLocals(saved)
		if !m.done && !m.interrupted {
			m.status, m.pipe = status, pipe
		}
	}()
	// Shadow existing parameters, including exported and typed names.
	// The input itself never becomes shell source during dispatch.
	for k, v := range map[string]string{
		"BUFFER": "", "LBUFFER": "", "RBUFFER": "", "CURSOR": "",
		"WIDGET": e.name, "WIDGETFUNC": e.function, "KEYS": e.keys,
		"KEYMAP": "main", "CONTEXT": context,
	} {
		m.saveBinding(saved, k)
		delete(m.ties, k)
		delete(m.types, k)
		delete(m.justifications, k)
		delete(m.caseFlags, k)
		delete(m.unique, k)
		m.markReadonly(k, v != "")
		m.unsetVar(k)
		m.setShell(k, v)
	}
	if m.types == nil {
		m.types = map[string]string{}
	}
	m.types["CURSOR"] = integerKind(10)
	m.editing = e
	e.sync(m)
	name := e.function
	if _, ok := m.lazy[name]; ok && m.procedures[name] == nil && !m.disabledFunctions[name] {
		if err := m.loadFunction(name); err != nil {
			m.fail(err)
			return
		}
	}
	if body := m.procedures[name]; body != nil && !m.disabledFunctions[name] {
		m.callFunction(body, []string{name}, name, nil)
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
	w, _ := m.widgets.lookup(args[0])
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
		e.pos--
	case "forward-char":
		e.pos++
	case "kill-line":
		e.line = e.line[:e.pos]
	case "kill-whole-line":
		e.line = nil
	case "backward-delete-char", "vi-backward-delete-char":
		if e.pos == 0 {
			m.status = 1
			return nil
		}
		e.line = append(e.line[:e.pos-1:e.pos-1], e.line[e.pos:]...)
		e.pos--
	case "delete-char":
		if e.pos == len(e.line) {
			m.status = 1
			return nil
		}
		e.line = append(e.line[:e.pos:e.pos], e.line[e.pos+1:]...)
	default:
		return fmt.Errorf("unsupported widget: %s", args[0])
	}
	if e.pos < 0 || e.pos > len(e.line) {
		m.status = 1
	}
	e.sync(m)
	return nil
}
