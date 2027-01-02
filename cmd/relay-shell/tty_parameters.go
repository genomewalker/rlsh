package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/chzyer/readline"
	"golang.org/x/sys/unix"
)

func terminalDimensions() map[string]int {
	for _, fd := range []int{0, 1, 2} {
		if size, err := unix.IoctlGetWinsize(fd, unix.TIOCGWINSZ); err == nil {
			return map[string]int{"COLUMNS": int(size.Col), "LINES": int(size.Row)}
		}
	}
	return nil
}

// Zsh prefers the terminal on standard input, then standard output.
// With only a terminal on stderr it uses the controlling device.
func initialTTY() string {
	for _, f := range []*os.File{os.Stdin, os.Stdout} {
		if readline.IsTerminal(int(f.Fd())) {
			if path := terminalPath(f); path != "" {
				return path
			}
		}
	}
	if readline.IsTerminal(2) {
		if f, err := os.OpenFile("/dev/tty", os.O_RDONLY|syscall.O_NOCTTY, 0); err == nil {
			f.Close()
			return "/dev/tty"
		}
	}
	return ""
}

// TTY is an ordinary mutable scalar. TTYIDLE keeps using the startup
// device, even after redirections or a change to the visible name.
func (m *machine) ttyIdle() string {
	path := m.ttyDevice
	if !strings.HasPrefix(path, "/dev/") || filepath.Clean(path) != path {
		return "-1"
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return "-1"
	}
	access, _ := globTimes(info.Sys().(*syscall.Stat_t))
	return strconv.FormatInt(time.Now().Unix()-int64(access.Sec), 10)
}
