package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// The evaluator is synchronous. Children receive these same file objects
// via ProcAttr.Files. Restore them before reporting job completion.
func withStreams(fds [3]*os.File, run func()) {
	in, out, errOut := os.Stdin, os.Stdout, os.Stderr
	defer func() { os.Stdin, os.Stdout, os.Stderr = in, out, errOut }()
	os.Stdin, os.Stdout, os.Stderr = fds[0], fds[1], fds[2]
	run()
}

func (m *machine) readLine(cfg *expand.Config, args []string) error {
	raw := false
	if len(args) > 0 && args[0] == "-r" {
		raw = true
		args = args[1:]
	}
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 {
		args = []string{"REPLY"}
	}
	for _, name := range args {
		if !syntax.ValidName(name) {
			return fmt.Errorf("read: expected read [-r] [name ...]")
		}
	}
	// Don't buffer across a newline. Another read or external command may
	// consume the rest of this pipe.
	var line strings.Builder
	var ch [1]byte
	escaped := false
	m.status = 0
	for {
		_, err := io.ReadFull(os.Stdin, ch[:])
		if err == io.EOF {
			m.status = 1
			break
		}
		if err != nil {
			return err
		}
		if ch[0] == '\n' {
			if !escaped {
				break
			}
			escaped = false
			continue
		}
		if escaped {
			line.WriteByte('\\')
			escaped = false
		} else if !raw && ch[0] == '\\' {
			escaped = true
			continue
		}
		line.WriteByte(ch[0])
	}
	fields := expand.ReadFields(cfg, line.String(), len(args), raw)
	for i, name := range args {
		v := ""
		if i < len(fields) {
			v = fields[i]
		}
		if err := m.assign(name, v, m.types[name]); err != nil {
			return err
		}
	}
	return nil
}
