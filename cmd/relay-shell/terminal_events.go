package main

import (
	"fmt"
	"os"
	"strings"
	syncatomic "sync/atomic"
	"unicode"
	"unicode/utf8"

	"github.com/chzyer/readline"
)

// Only the interactive reader owns events. Nested eval, source and history
// replay run inside the original command's boundaries.
type terminalEvents struct {
	running bool
	input   syncatomic.Bool
}

func configureEvents(cfg *readline.Config) *terminalEvents {
	if !readline.IsTerminal(int(os.Stdout.Fd())) || os.Getenv("TERM") == "dumb" {
		return nil
	}
	events := new(terminalEvents)
	raw := new(readline.RawMode)
	cfg.FuncMakeRaw = func() error {
		err := raw.Enter()
		// Nested variable editing belongs to the running command.
		events.input.Store(!events.running)
		return err
	}
	cfg.FuncExitRaw = raw.Exit
	cfg.Painter = events
	return events
}

// Insert B after the visible prompt on the first paint in raw mode. Putting
// OSC in SetPrompt would break width calculations and repeat it on each key.
func (e *terminalEvents) Paint(line []rune, _ int) []rune {
	if e.input.Swap(false) {
		return append([]rune("\x1b]133;B\a"), line...)
	}
	return line
}

func (e *terminalEvents) start() {
	if e != nil && !e.running {
		fmt.Print("\x1b]133;C\a")
		e.running = true
	}
}

func (e *terminalEvents) finish(status int) {
	if e != nil && e.running {
		fmt.Printf("\x1b]133;D;%d\a", status)
		e.running = false
	}
}

func directoryEvent(host, path string) string {
	if !strings.HasPrefix(path, "/") || !utf8.ValidString(path) || strings.IndexFunc(path, unicode.IsControl) >= 0 ||
		strings.IndexFunc(host, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._-", r))
		}) >= 0 {
		return ""
	}
	if host == "" {
		host = "localhost"
	}
	uri := strings.NewReplacer("%", "%25", " ", "%20", "#", "%23", "?", "%3F").Replace(path)
	return "\x1b]7;file://" + host + uri + "\a"
}
