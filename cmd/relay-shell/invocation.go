package main

import (
	"errors"
	"strings"
)

// Only explicit paths and options bypass the work command dispatcher.
// A bare filename can be selected unambiguously with -- or run.
func shellInvocation(arg string) bool {
	return strings.HasPrefix(arg, "-") || strings.HasPrefix(arg, "+") || strings.Contains(arg, "/")
}

// Decode options before looking at program text or script arguments.
// Return canonical native arguments, leaving all caller data untouched.
func (m *machine) invocation(args []string) ([]string, error) {
	if len(args) == 0 || args[0] == "--profile" || args[0] == "run" || args[0] == "-lc" {
		return args, nil
	}
	var opts []string
	var info string
	var command, stdin bool
flags:
	for len(args) > 0 && (strings.HasPrefix(args[0], "-") || strings.HasPrefix(args[0], "+")) {
		flag := args[0]
		args = args[1:]
		switch flag {
		case "--", "-", "+":
			break flags
		case "--version", "--help":
			info = flag
			break flags
		}
		if strings.HasPrefix(flag, "--") {
			name := strings.ReplaceAll(flag[2:], "-", "")
			if optionKey(name) != "norcs" {
				opts = append(opts, "-o", name)
			}
			continue
		}
		sign := flag[:1]
	letters:
		for i, ch := range flag[1:] {
			if sign == "+" && (ch == 'c' || ch == 's') {
				return nil, errors.New("unsupported shell option: " + flag)
			}
			switch ch {
			case 'c':
				command = true
			case 's':
				stdin = true
			case 'f': // Native noninteractive commands already skip startup files.
			case 'o':
				if name := flag[i+2:]; name != "" {
					opts = append(opts, sign+"o", name)
					break letters
				}
				if len(args) == 0 {
					return nil, errors.New("expected -o OPTION")
				}
				opts = append(opts, sign+"o", args[0])
				args = args[1:]
			default:
				if _, ok := optionLetters[ch]; !ok {
					return nil, errors.New("unsupported shell option: " + flag)
				}
				opts = append(opts, sign+string(ch))
			}
		}
		if command {
			break
		}
	}
	if len(opts) > 0 {
		if err := m.setOptions(opts); err != nil {
			return nil, err
		}
	}
	switch {
	case info != "":
		return []string{info}, nil
	case command && stdin:
		return nil, errors.New("use either -c or -s")
	case command:
		if len(args) == 0 {
			return nil, errors.New("expected -c PROGRAM")
		}
		return append([]string{"-c"}, args...), nil
	case stdin:
		m.args = args
		return []string{"-s"}, nil
	case len(args) > 0:
		return append([]string{"run"}, args...), nil
	default:
		return nil, nil
	}
}
