package main

import (
	"errors"
	"fmt"
)

// Zsh uses its own option letters outside sh emulation.
var optionLetters = map[rune]string{
	'2': "nobadpattern", '3': "nonomatch", '4': "globdots", '8': "markdirs", 'C': "noclobber",
	'D': "pushdtohome", 'E': "pushdsilent", 'F': "noglob", 'G': "nullglob", 'I': "ignorebraces",
	'L': "sunkeyboardhack", 'N': "autopushd", 'P': "rcexpandparam", 'a': "allexport", 'e': "errexit", 'f': "norcs", 'l': "login", 'u': "nounset",
	'w': "chaselinks", 'y': "shwordsplit",
}

func (m *machine) optionCommand(cmd string, args []string) error {
	set := cmd == "setopt"
	opts := m.options()
	defer func() { m.applyOptions(opts) }()
	warn := func(err error) {
		m.reportCommandError(cmd, err)
		m.status = 1
	}
	change := func(name string, on bool) {
		key := optionKey(name)
		_, fixed := nativeMode(key)
		if fixed || key == "hashdirs" || key == "nohashdirs" || key == "rcs" || key == "norcs" {
			if opts.enabled(key) != on {
				warn(fmt.Errorf("can't change option: %s", name))
			}
			return
		}
		p, invert := opts.lookup(key)
		if p == nil {
			// Do not continue a script that requested an unsupported
			// execution restriction or safety setting.
			switch key {
			case "noexec", "exec", "restricted", "norestricted", "privileged", "noprivileged":
				m.interrupted = true
			}
			warn(fmt.Errorf("no such option: %s", name))
			return
		}
		*p = on != invert
		if p == &opts.sunKeyboardHack {
			m.setKeyboardOption(*p)
		}
	}
	pattern, adjusted := false, false
	for len(args) > 0 && len(args[0]) > 0 && (args[0][0] == '-' || args[0][0] == '+') {
		flag := args[0]
		args = args[1:]
		if flag == "--" || len(flag) == 1 {
			break
		}
		on := (flag[0] == '-') == set
		adjusted = true
		for i, letter := range flag[1:] {
			switch letter {
			case 'm':
				pattern = flag[0] == '-'
			case 'o':
				name := flag[i+2:]
				if name == "" {
					if len(args) == 0 {
						return errors.New("string expected after -o")
					}
					name, args = args[0], args[1:]
				}
				change(name, on)
			case 'n', 'r', 'p':
				m.interrupted = true
				return fmt.Errorf("can't change option: %c%c", flag[0], letter)
			case 'i', 's', 'Z':
				return fmt.Errorf("can't change option: %c%c", flag[0], letter)
			default:
				name, ok := optionLetters[letter]
				if !ok {
					return fmt.Errorf("bad option: %c%c", flag[0], letter)
				}
				change(name, on)
			}
			if letter == 'o' {
				break
			}
		}
	}
	if !adjusted && len(args) == 0 {
		for _, name := range opts.listOptions(set, false) {
			fmt.Println(name)
		}
	}
	for _, name := range args {
		if !pattern {
			change(name, set)
			continue
		}
		key := optionKey(name)
		matcher, err := opts.compilePattern(key)
		if err != nil {
			warn(fmt.Errorf("bad pattern: %s", name))
			continue
		}
		// Match the canonical names only, as Zsh does for -m.
		// Never silently ignore a requested execution restriction.
		for _, name := range []string{"exec", "restricted", "privileged"} {
			if matcher.matches(name) && set != (name == "exec") {
				change(name, set)
			}
		}
		for _, opt := range optionNames {
			if matcher.matches(opt) {
				change(opt, set)
			}
		}
	}
	return nil
}
