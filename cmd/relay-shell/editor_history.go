package main

import (
	"bufio"
	"os"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
)

const editorHistoryLimit = 5000

// Readline merges adjacent identical lines on SaveHistory. Keep a separate
// list for navigation, leaving file persistence and search to Readline.
type editorHistory []string

func (h *editorHistory) add(line string) bool {
	if line == "" || !utf8.ValidString(line) || strings.IndexFunc(line, unicode.IsControl) >= 0 {
		return false
	}
	if len(*h) == editorHistoryLimit {
		(*h)[0] = ""
		*h = (*h)[1:]
	}
	*h = append(*h, line)
	return true
}

// Readline has already loaded and compacted the file. Mirror its complete
// lines so Up can continue into earlier sessions.
func (h *editorHistory) load(path string) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return
	}
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		h.add(strings.TrimSpace(line))
	}
}

// Edits belong to the position, including the draft after the last event.
// They live for one prompt and never enter either saved history.
type historyCursor struct {
	lines  editorHistory
	at     int
	edits  map[int]string
	search bool
}

func (h *historyCursor) move(line []rune, delta int) ([]rune, bool) {
	if delta < -h.at || delta > len(h.lines)-h.at {
		return line, false
	}
	if h.edits == nil {
		h.edits = make(map[int]string)
	}
	h.edits[h.at] = string(line)
	h.at += delta
	if s, ok := h.edits[h.at]; ok {
		return []rune(s), true
	}
	return []rune(h.lines[h.at]), true
}

func historyAction(name string) bool {
	switch name {
	case "up-history", "down-history", "up-line-or-history", "down-line-or-history",
		"vi-up-line-or-history", "vi-down-line-or-history", "beginning-of-history",
		"end-of-history", "beginning-of-buffer-or-history", "end-of-buffer-or-history":
		return true
	}
	return false
}

func (e *lineEdit) navigate(m *machine, name string, count int) {
	b := m.editor
	h := &b.nav
	if strings.HasSuffix(name, "-line-or-history") {
		if count == 0 {
			return
		}
		if b.noLineHistory {
			m.status = 1
			return
		}
	}
	// Without vared -h, Zsh still permits explicit history widgets.
	// The current command is absent and ordinary line motion stays local.
	if b.noLineHistory && h.lines == nil {
		h.lines = editorHistory{}
		events := m.events.events
		for _, event := range events[max(0, len(events)-m.historySize()):] {
			h.lines.add(event.text)
		}
		h.at = len(h.lines)
	}
	// Out-of-range movement succeeds without changing the cursor.
	// Limit before negating so even the minimum integer is safe.
	limit := len(h.lines) + 1
	delta := max(-limit, min(count, limit))
	switch name {
	case "up-history", "up-line-or-history", "vi-up-line-or-history":
		delta = -delta
	case "beginning-of-history", "beginning-of-buffer-or-history":
		delta = -h.at
	case "end-of-history", "end-of-buffer-or-history":
		delta = len(h.lines) - h.at
	}
	if updated, ok := h.move(e.line, delta); ok {
		e.line, e.pos = updated, len(updated)
		if strings.HasPrefix(name, "vi-") {
			e.pos = 0
			for e.pos < len(updated) && updated[e.pos] == ' ' {
				e.pos++
			}
		}
	}
}
