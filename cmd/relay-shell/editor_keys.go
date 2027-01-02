package main

import (
	"bufio"
	"io"
	"strings"
	syncatomic "sync/atomic"
	"time"

	"github.com/chzyer/readline"
	"golang.org/x/sys/unix"
)

// Translate explicit bindings and overridden widgets. Readline retains its terminal
// protocol, editing modes and escape handling for unmodified keys.
var editorActions = map[string]string{
	"beginning-of-line": "\x01", "backward-char": "\x02", "send-break": "\x03",
	"delete-char-or-list": "\x04", "end-of-line": "\x05", "forward-char": "\x06",
	"backward-delete-char": "\x7f", "vi-backward-delete-char": "\x7f",
	"expand-or-complete": "\t", "complete-word": "\t", "kill-line": "\x0b",
	"clear-screen": "\x0c", "accept-line": "\r",
	"down-line-or-history": "\x0e", "down-history": "\x0e",
	"up-line-or-history": "\x10", "up-history": "\x10",
	"history-incremental-search-backward": "\x12", "history-incremental-search-forward": "\x13",
	"transpose-chars": "\x14", "backward-kill-line": "\x15", "kill-whole-line": "\x05\x15",
	"backward-kill-word": "\x17", "yank": "\x19",
	"backward-word": "\x1bb", "forward-word": "\x1bf", "kill-word": "\x1bd",
	"vi-cmd-mode": "\x1bh",
}

type keyNode struct {
	next     map[byte]*keyNode
	binding  keyBinding
	bound    bool
	function string
	dispatch bool
}

func (n *keyNode) add(key string, v keyBinding) *keyNode {
	for i := 0; i < len(key); i++ {
		c := key[i]
		if n.next == nil {
			n.next = make(map[byte]*keyNode)
		}
		if n.next[c] == nil {
			n.next[c] = new(keyNode)
		}
		n = n.next[c]
	}
	n.binding, n.bound = v, true
	return n
}

type editorInput struct {
	io.Closer
	raw             *bufio.Reader
	root            syncatomic.Pointer[keyNode]
	pending, output string
	expansions      int
	ready           func() bool
	widget          syncatomic.Pointer[widgetKey]
	resume          syncatomic.Int32
	deadline        syncatomic.Int64
}

func newEditorInput() *editorInput {
	in := readline.NewCancelableStdin(readline.Stdin)
	return &editorInput{Closer: in, raw: bufio.NewReader(in), ready: func() bool {
		// Disambiguate a short binding from a longer one across tty reads.
		for {
			n, err := unix.Poll([]unix.PollFd{{Fd: 0, Events: unix.POLLIN}}, 400)
			if err != unix.EINTR {
				return n > 0
			}
		}
	}}
}

// Publish an immutable snapshot between prompts. In particular, a second
// command pasted with the first must see the first command's bindings.
func (r *editorInput) configure(keys *keyMaps, widgets widgetChanges, controls bool) bool {
	dispatch := func(w widget) bool {
		return w.Function != "" || historyAction(w.Builtin) || controls && controlWidget(w.Builtin)
	}
	var root *keyNode
	var vi bool
	base := "emacs"
	var changes map[string]keyBinding
	if keys != nil {
		if t, err := keys.lookup("main"); err == nil {
			base, changes = t.Base, t.Changes
			vi = t.Base == "viins"
			if vi || len(t.Changes) > 0 {
				root = new(keyNode)
				if vi {
					// Readline disables its escape parser in vi mode. Preserve
					// arrows in insert mode and land on the previous character on Esc.
					root.add("\x1b", keyBinding{Widget: "vi-cmd-mode"})
					for suffix, action := range map[string]string{
						"A": "up-history", "B": "down-history", "C": "forward-char",
						"D": "backward-char", "H": "beginning-of-line", "F": "end-of-line",
					} {
						root.add("\x1b["+suffix, keyBinding{Widget: action})
						root.add("\x1bO"+suffix, keyBinding{Widget: action})
					}
				}
				for k, v := range t.Changes {
					if !v.Macro {
						w, _ := widgets.lookup(v.Widget)
						if !vi && dispatch(w) {
							n := root.add(keyBytes(k), v)
							n.function, n.dispatch = w.Function, true
							continue
						}
						v.Widget = w.Builtin
					}
					root.add(keyBytes(k), v)
				}
			}
		}
	}
	// Dispatch a replacement Tab widget even when the binding itself
	// is unchanged. Readline handles ordinary Tab, but lacks these
	// default Emacs history searches.
	// Keep removals, remaps and other keymaps intact.
	if base == "emacs" {
		if root == nil {
			root = new(keyNode)
		}
		for _, k := range []string{"\t", "\x1bp", "\x1bP", "\x1bn", "\x1bN", "\x1b<", "\x1b>"} {
			if _, changed := changes[keyHex(k)]; changed {
				continue
			}
			v := defaultKeys[base][k]
			w, _ := widgets.lookup(v.Widget)
			if dispatch(w) {
				n := root.add(k, v)
				n.function, n.dispatch = w.Function, true
			}
		}
	}
	r.root.Store(root)
	return vi
}

func (r *editorInput) take() (byte, error) {
	if r.pending != "" {
		b := r.pending[0]
		r.pending = r.pending[1:]
		return b, nil
	}
	r.expansions = 0
	return r.raw.ReadByte()
}

func (r *editorInput) translate(root *keyNode, c byte) string {
	if root == nil || root.next[c] == nil || c == 3 {
		return string([]byte{c})
	}
	seq := []byte{c}
	used := 0
	var binding keyBinding
	var matched *keyNode
	for n := root.next[c]; n != nil; n = n.next[c] {
		if n.bound {
			binding, used, matched = n.binding, len(seq), n
		}
		if len(n.next) == 0 || r.pending == "" && r.raw.Buffered() == 0 && !r.ready() {
			break
		}
		next, err := r.take()
		if err != nil {
			break
		}
		if next == 3 {
			return "\x03"
		}
		c = next
		seq = append(seq, c)
	}
	if used == 0 {
		r.pending = string(seq[1:]) + r.pending
		return string(seq[:1])
	}
	r.pending = string(seq[used:]) + r.pending
	if matched.dispatch {
		r.widget.Store(&widgetKey{binding.Widget, matched.function, string(seq[:used])})
		return "\x04"
	}
	if binding.Macro {
		// Macros are input, so they can invoke other bindings. Stop cycles
		// and amplification without discarding unrelated buffered tty input.
		r.expansions++
		if r.expansions > 64 || len(binding.Widget)/2+len(r.pending) > 1<<20 {
			r.pending = ""
			return "\x03"
		}
		r.pending = keyBytes(binding.Widget) + r.pending
		return ""
	}
	widget := strings.TrimPrefix(binding.Widget, ".")
	if widget == "self-insert" && seq[used-1] >= 32 && seq[used-1] != 127 {
		return string(seq[used-1 : used])
	}
	return editorActions[widget]
}

func (r *editorInput) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	// Discard a marker consumed inside a terminal escape sequence.
	if len(r.output) == 0 {
		r.widget.Store(nil)
		if c := r.resume.Swap(0); c != 0 {
			p[0] = byte(c)
			return 1, nil
		}
	}
	for len(r.output) == 0 {
		// Only wake between keys. Like a bound widget, the synthetic key
		// pauses the terminal reader until the shell has handled the event.
		if when := r.deadline.Load(); when != 0 && r.pending == "" && r.raw.Buffered() == 0 {
			wait := time.Until(time.Unix(when, 0))
			if wait <= 0 {
				r.widget.Store(&scheduleWake)
				p[0] = readline.CharDelete
				return 1, nil
			}
			n, err := unix.Poll([]unix.PollFd{{Fd: 0, Events: unix.POLLIN}}, int(min(wait/time.Millisecond+1, 60000)))
			if err == unix.EINTR || err == nil && n == 0 {
				continue
			}
			if err != nil {
				return 0, err
			}
		}
		c, err := r.take()
		if err != nil {
			return 0, err
		}
		r.output = r.translate(r.root.Load(), c)
	}
	n := copy(p, r.output)
	r.output = r.output[n:]
	return n, nil
}
