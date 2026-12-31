package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

var errStackIndex = errors.New("not enough directory stack entries.")

type dirsOptions struct {
	clear, long, lines, verbose bool
	entries                     []string
}

func parseDirs(args []string) (dirsOptions, error) {
	var o dirsOptions
	for len(args) > 0 {
		a := args[0]
		if a == "--" || a == "-" {
			args = args[1:]
			break
		}
		if !strings.HasPrefix(a, "-") || a[1] >= '0' && a[1] <= '9' {
			break
		}
		for _, f := range a[1:] {
			switch f {
			case 'c':
				o.clear = true
			case 'l':
				o.long = true
			case 'p':
				o.lines = true
			case 'v':
				o.verbose = true
			default:
				return o, fmt.Errorf("dirs: bad option: -%c", f)
			}
		}
		args = args[1:]
	}
	o.entries = append([]string{}, args...)
	return o, nil
}

func (m *machine) formatDirs(o dirsOptions) (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return m.stackString(dir, o), nil
}

func (m *machine) stackString(dir string, o dirsOptions) string {
	var out strings.Builder
	for i, s := range append([]string{dir}, m.arrays["dirstack"]...) {
		if i != 0 {
			if o.lines || o.verbose {
				out.WriteByte('\n')
			} else {
				out.WriteByte(' ')
			}
		}
		if o.verbose {
			fmt.Fprintf(&out, "%d\t", i)
		}
		if !o.long {
			s = m.shortDirectory(s)
		}
		out.WriteString(s)
	}
	return out.String()
}

// The working directory occupies position zero but is not in $dirstack.
func (m *machine) stackIndex(s string, bare bool) (int, bool) {
	fromEnd := false
	if len(s) > 0 && (s[0] == '+' || s[0] == '-') {
		fromEnd = (s[0] == '-') != m.extra.pushdMinus
		s = s[1:]
	} else if !bare {
		return 0, false
	}
	if s == "" || strings.Trim(s, "0123456789") != "" {
		return 0, false
	}
	i, err := strconv.Atoi(s)
	last := len(m.arrays["dirstack"])
	if err != nil || i > last {
		return -1, true
	}
	if fromEnd {
		i = last - i
	}
	return i, true
}

func (m *machine) stackPrefix(word string) (string, string, bool, error) {
	key, _, _ := strings.Cut(word[1:], "/")
	suffix := word[len(key)+1:]
	if key == "" {
		// An unset HOME still expands a leading ~ to the empty string.
		_, set := m.lookupVar("HOME")
		return "", suffix, !set, nil
	}
	if key == "+" || key == "-" {
		name := "PWD"
		if key == "-" {
			name = "OLDPWD"
		}
		val, ok := m.lookupVar(name)
		return val, suffix, ok, nil
	}
	i, ok := m.stackIndex(key, true)
	if !ok {
		return "", "", false, nil
	}
	if i < 0 {
		return "", "", false, errStackIndex
	}
	if i == 0 {
		dir, err := os.Getwd()
		return dir, suffix, true, err
	}
	return m.arrays["dirstack"][i-1], suffix, true, nil
}

type stackPlan struct {
	destination string
	selected    bool
	entries     []string
}

// Plan rotations separately so a failed indexed change cannot shuffle entries.
func (m *machine) planStack(cmd, old string, args []string) (stackPlan, error) {
	entries := append([]string{}, m.arrays["dirstack"]...)
	plan := stackPlan{entries: entries}
	i, indexed := 0, false
	if len(args) == 1 {
		i, indexed = m.stackIndex(args[0], false)
	}
	if i < 0 {
		return plan, fmt.Errorf("%s: no such entry in dir stack", cmd)
	}
	if cmd == "popd" {
		if len(args) > 1 {
			return plan, errors.New("popd: too many arguments")
		}
		plan.destination, plan.selected = old, true
		switch {
		case i > 0:
			plan.entries = append(entries[:i-1], entries[i:]...)
		case len(args) == 1 && !indexed: // An ordinary path does not select a stack entry.
		case len(entries) > 0:
			plan.destination, plan.entries = entries[0], entries[1:]
		case !indexed:
			return plan, errors.New("popd: directory stack empty")
		}
		return plan, nil
	}
	push := cmd == "pushd" || m.extra.autoPushd
	if cmd == "pushd" && indexed {
		all := append([]string{old}, entries...)
		plan.destination, plan.selected = all[i], true
		plan.entries = append(all[i+1:], all[:i]...)
		return plan, nil
	}
	if cmd == "pushd" && len(args) == 0 && !m.extra.pushdToHome && len(entries) > 0 {
		i, indexed = 1, true
	}
	if indexed {
		plan.destination, plan.selected = old, true
		if i > 0 {
			plan.destination = entries[i-1]
			entries = append(entries[:i-1], entries[i:]...)
		} else if push {
			return plan, nil
		} else if len(entries) > 0 {
			entries = entries[1:]
		}
	}
	if push {
		entries = append([]string{old}, entries...)
	}
	if len(entries) > maxArraySize {
		return plan, errors.New("directory stack too large")
	}
	plan.entries = entries
	return plan, nil
}

func (m *machine) finishStack(plan stackPlan, now string) {
	entries := plan.entries
	if m.extra.pushdIgnoreDups {
		for i, s := range entries {
			if s == now {
				entries = append(entries[:i], entries[i+1:]...)
				break
			}
		}
	}
	if raw, ok := m.lookupVar("DIRSTACKSIZE"); ok {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && len(entries) >= n {
			entries = entries[:max(1, n-1)]
		}
	}
	if m.arrays == nil {
		m.arrays = make(map[string][]string)
	}
	m.arrays["dirstack"] = entries
}

func (m *machine) shortDirectory(dir string) string {
	home, _ := m.lookupVar("HOME")
	if home != "" && home != "/" && (dir == home || strings.HasPrefix(dir, home+"/")) {
		return "~" + dir[len(home):]
	}
	return dir
}
