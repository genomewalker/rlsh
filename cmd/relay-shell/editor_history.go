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
// list for navigation, leaving file persistence and incremental search to Readline.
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
	lines          editorHistory
	at             int
	edits          map[int]string
	search         bool
	prefix, result string
}

func (h *historyCursor) move(line []rune, delta int) ([]rune, bool) {
	if delta < -h.at || delta > len(h.lines)-h.at {
		return line, false
	}
	if h.edits == nil {
		h.edits = make(map[int]string)
	}
	h.edits[h.at] = string(line)
	h.result = ""
	h.at += delta
	if s, ok := h.edits[h.at]; ok {
		return []rune(s), true
	}
	return []rune(h.lines[h.at]), true
}

// Only commit the move if the requested match exists. Count repeated
// entries separately, skipping copies of the line already on screen.
func (h *historyCursor) find(e *lineEdit, count int, beginning bool) bool {
	current := string(e.line)
	prefix := current
	if beginning {
		prefix = string(e.line[:e.pos])
	} else if current != "" && h.result == current {
		prefix = h.prefix
	} else if i := strings.IndexByte(current, ' '); i >= 0 {
		prefix = current[:i+1]
	}
	step := 1
	if count < 0 {
		step, count = -1, -count
	}
	for i := h.at + step; i >= 0 && i <= len(h.lines); i += step {
		candidate, edited := h.edits[i]
		if !edited {
			// The draft follows the last event and lives only in edits.
			if i == len(h.lines) {
				break
			}
			candidate = h.lines[i]
		}
		if candidate == current || !strings.HasPrefix(candidate, prefix) {
			continue
		}
		// A beginning search needs text beyond the cursor, except on the draft.
		if beginning && candidate == prefix && i < len(h.lines) {
			continue
		}
		if count--; count > 0 {
			continue
		}
		e.line, _ = h.move(e.line, i-h.at)
		if !beginning {
			h.prefix, h.result = prefix, candidate
			e.pos = len(e.line)
		}
		return true
	}
	return false
}

func historyAction(name string) bool {
	switch name {
	case "up-history", "down-history", "up-line-or-history", "down-line-or-history",
		"vi-up-line-or-history", "vi-down-line-or-history", "beginning-of-history",
		"end-of-history", "beginning-of-buffer-or-history", "end-of-buffer-or-history",
		"history-search-backward", "history-search-forward", "history-beginning-search-backward",
		"history-beginning-search-forward", "up-line-or-search", "down-line-or-search":
		return true
	}
	return false
}

func (e *lineEdit) navigate(m *machine, name string, count int) {
	b := m.editor
	h := &b.nav
	if strings.HasSuffix(name, "-line-or-history") || strings.HasSuffix(name, "-line-or-search") {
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
	case "history-search-backward", "history-search-forward", "history-beginning-search-backward",
		"history-beginning-search-forward", "up-line-or-search", "down-line-or-search":
		if strings.HasSuffix(name, "-backward") || name == "up-line-or-search" {
			delta = -delta
			if delta == 0 {
				delta = -1
			}
		}
		if !h.find(e, delta, strings.HasPrefix(name, "history-beginning-")) {
			m.status = 1
		}
		return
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
