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
