package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

type execOptions struct {
	clear, login bool
	name         *string
}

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
						return opt, nil, errors.New("exec requires a command to execute")
					}
					if len(args) == 1 {
						return opt, nil, errors.New("exec flag -a requires a parameter")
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
		return opt, nil, errors.New("exec requires a command to execute")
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

func (m *machine) execFailure(out *os.File, name string, err error) int {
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
	m.writeCommandError(out, "", err)
	return code
}

func programStreams(files [10]*os.File) bool {
	for fd, f := range files {
		if fd < 3 {
			if f == nil || f.Fd() != uintptr(fd) {
				return false
			}
		} else if f != nil {
			return false
		}
	}
	return true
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
