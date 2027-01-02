package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

type execOptions struct {
	clear, login bool
	name         *string
}

var (
	errExecCommand = errors.New("exec requires a command to execute")
	errExecName    = errors.New("exec flag -a requires a parameter")
)

func parseExec(args []string) (execOptions, []string, error) {
	var opt execOptions
	hadArgs := len(args) > 0
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		if args[0] == "-" {
			break
		}
		word := args[0]
		args = args[1:]
		if word == "--" {
			break
		}
		flags := word[1:]
		for len(flags) > 0 {
			flag := flags[0]
			flags = flags[1:]
			switch flag {
			case 'c':
				opt.clear = true
			case 'l':
				opt.login = true
			case 'a':
				if flags == "" {
					if len(args) == 0 {
						return opt, nil, errExecCommand
					}
					if len(args) == 1 {
						return opt, nil, errExecName
					}
					flags, args = args[0], args[1:]
				}
				value := flags
				opt.name = &value
				flags = ""
			default:
				return opt, nil, fmt.Errorf("unknown exec flag -%c", flag)
			}
		}
	}
	if len(args) == 0 && hadArgs {
		return opt, nil, errExecCommand
	}
	for len(args) > 0 && args[0] == "-" {
		opt.login = true
		args = args[1:]
	}
	return opt, args, nil
}

func (opt execOptions) programName(name string) string {
	if opt.name != nil {
		return *opt.name
	}
	if opt.login {
		return "-" + name
	}
	return name
}

// A foreground exec consumes the current shell. Only commit after opening
// redirects, so an open failure can still be handled by the caller.
func (m *machine) finishExec() {
	m.replaced = true
	m.done = true
}

// Escape lookup failures at the output boundary. A byte-locale diagnostic
// can contain non-UTF-8 bytes that clean would replace with U+FFFD.
type executionDiagnostic struct {
	error
	byteMode bool
}

func (m *machine) execFailure(out *os.File, name string, err error) int {
	code, diagnostic := executionError(name, err)
	m.writeCommandError(out, "", executionDiagnostic{diagnostic, byteLocale(wordEnv{machine: m, shell: m.vars})})
	return code
}

func executionError(name string, err error) (int, error) {
	code := 126
	switch {
	case errors.Is(err, exec.ErrNotFound):
		code, err = 127, fmt.Errorf("command not found: %s", name)
	case errors.Is(err, os.ErrNotExist):
		code, err = 127, fmt.Errorf("no such file or directory: %s", name)
	case errors.Is(err, exec.ErrDot):
		code = 127
	case errors.Is(err, os.ErrPermission), errors.Is(err, syscall.EISDIR):
		err = fmt.Errorf("permission denied: %s", name)
	}
	return code, err
}

// Descriptors above stderr can belong to the Go runtime. Leave remapping
// those to StartProcess, which operates on the child side of fork.
func standardOnly(files [descriptorLimit]*os.File) bool {
	for _, f := range files[3:] {
		if f != nil {
			return false
		}
	}
	return true
}

// Only the final, unsupervised exec may change real standard descriptors.
// Save changed destinations before touching any of them. The originals
// serve both as sources for swaps and as rollback if exec fails.
func execWithStreams(program string, argv, env []string, files [descriptorLimit]*os.File) error {
	var saved [3]int
	for fd, f := range files[:3] {
		if f != nil && f.Fd() == uintptr(fd) {
			continue
		}
		n, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 3)
		if err != nil {
			return err
		}
		defer unix.Close(n)
		saved[fd] = n
	}
	for fd, n := range saved {
		if n == 0 {
			continue
		}
		f := files[fd]
		if f == nil {
			if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFD, unix.FD_CLOEXEC); err != nil {
				return err
			}
		} else {
			src := int(f.Fd())
			if src >= 0 && src < len(saved) && saved[src] != 0 {
				src = saved[src]
			}
			if err := unix.Dup2(src, fd); err != nil {
				return err
			}
		}
		defer unix.Dup2(n, fd)
	}
	return syscall.Exec(program, argv, env)
}

func usesScratch(c command, dir string) bool {
	for _, words := range [][]string{c.argv, c.env} {
		for _, v := range words {
			if strings.Contains(v, dir) {
				return true
			}
		}
	}
	return false
}

// A successful exec bypasses deferred cleanup in every caller. Retain
// supervision if the program needs any caller's temporary directory.
func (m *machine) canReplaceFrames(c command) bool {
	for frame := m.frame; frame != nil; frame = frame.parent {
		if frame.scratch == nil || frame.scratch.HasSubstitutions() || usesScratch(c, frame.scratch.Path) {
			return false
		}
	}
	return true
}
