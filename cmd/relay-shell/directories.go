package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func (m *machine) workingDirectory(args []string) (string, error) {
	physical, logical := false, false
	for i, a := range args {
		if a == "--" && i == len(args)-1 {
			break
		}
		if len(a) < 2 || a[0] != '-' {
			return "", errors.New("pwd: too many arguments")
		}
		for _, opt := range a[1:] {
			switch opt {
			case 'P', 'r':
				physical = true
			case 'L':
				logical = true
			default:
				return "", fmt.Errorf("pwd: bad option: -%c", opt)
			}
		}
	}
	dir, err := os.Getwd()
	if err == nil && (physical || m.extra.chaseLinks && !logical) {
		return filepath.EvalSymlinks(dir)
	}
	return dir, err
}

type cdOptions struct{ quiet, physical, logical, noSymlink bool }

func parseCD(args []string) (cdOptions, []string) {
	var opt cdOptions
	for len(args) > 0 {
		a := args[0]
		if a == "--" {
			args = args[1:]
			break
		}
		if len(a) < 2 || a[0] != '-' || strings.Trim(a[1:], "qPLs") != "" {
			break
		}
		for _, f := range a[1:] {
			switch f {
			case 'q':
				opt.quiet = true
			case 'L':
				opt.logical = true
			case 'P':
				opt.physical = true
			case 's':
				opt.noSymlink = true
			}
		}
		args = args[1:]
	}
	return opt, args
}

// Check each discarded component before simplifying "..". A nonexistent
// directory or plain file must not disappear through lexical cleaning.
func cdDestination(old, name string, opt cdOptions, state optionState) (string, bool, error) {
	physical := opt.physical || state.chaseLinks && !opt.logical
	hasParent := strings.Contains("/"+name+"/", "/../")
	if state.chaseDots && hasParent && !opt.logical {
		physical = true
	}
	if !opt.noSymlink && (physical || !hasParent) {
		return name, physical, nil
	}
	current := old
	if filepath.IsAbs(name) {
		current = "/"
	}
	for _, part := range strings.Split(name, "/") {
		switch part {
		case "", ".":
			continue
		case "..":
			if _, err := os.Stat(current + "/."); err != nil {
				return "", false, err
			}
			current = filepath.Dir(current)
		default:
			current = filepath.Join(current, part)
			if opt.noSymlink {
				info, err := os.Lstat(current)
				if err != nil {
					return "", false, err
				}
				if !info.IsDir() {
					return "", false, fmt.Errorf("cd: not a directory: %s", current)
				}
			}
		}
	}
	if physical {
		return name, true, nil
	}
	return current, false, nil
}

func (m *machine) cdCandidates(name string) []string {
	first, _, _ := strings.Cut(name, "/")
	if first == "" || first == "." || first == ".." {
		return []string{name}
	}
	dirs, ok := m.arrays["cdpath"]
	if !ok {
		v, set := m.lookupVar("CDPATH")
		if !set || v == "" {
			return []string{name}
		}
		dirs = strings.Split(v, ":")
	}
	var candidates []string
	explicit := false
	for _, d := range dirs {
		if d == "" || d == "." {
			explicit = true
			candidates = append(candidates, name)
		} else {
			// Preserve intervening symlinks for -P.
			candidates = append(candidates, d+"/"+name)
		}
	}
	if !explicit {
		return append([]string{name}, candidates...)
	}
	return candidates
}

func (m *machine) changeDirectory(cmd string, args []string, prev int, previousPipe []string) error {
	opt, args := parseCD(args)
	old, err := os.Getwd()
	if err != nil {
		return err
	}
	if cmd == "chdir" {
		cmd = "cd"
	}
	plan, err := m.planStack(cmd, old, args)
	if err != nil {
		return err
	}
	dir := plan.destination
	display := plan.selected
	if !plan.selected {
		switch len(args) {
		case 0:
			dir, _ = m.lookupVar("HOME")
			if dir == "" {
				return errors.New("cd: HOME is unset")
			}
		case 1:
			dir = args[0]
			if dir == "-" {
				display = true
				dir, _ = m.lookupVar("OLDPWD")
				if dir == "" {
					return errors.New("OLDPWD is unset")
				}
			} else if dir == "" {
				dir = "."
			}
		case 2:
			if !strings.Contains(old, args[0]) {
				return fmt.Errorf("cd: string not in pwd: %s", args[0])
			}
			dir = strings.Replace(old, args[0], args[1], 1)
			display = true
		default:
			return fmt.Errorf("%s: too many arguments", cmd)
		}
	}
	for _, name := range []string{"PWD", "OLDPWD"} {
		if t := m.types[name]; t != "" && t != "str" {
			return fmt.Errorf("cannot overwrite typed variable %s", name)
		}
	}
	var firstErr error
	var now string
	for _, candidate := range m.cdCandidates(dir) {
		target, physical, e := cdDestination(old, candidate, opt, m.extra)
		if e == nil {
			e = os.Chdir(target)
		}
		if e != nil {
			if firstErr == nil {
				firstErr = e
			}
			continue
		}
		display = display || candidate != dir
		now, err = os.Getwd()
		if err == nil && physical {
			now, err = filepath.EvalSymlinks(now)
		} else if err == nil {
			logical := filepath.Clean(target)
			if !filepath.IsAbs(target) {
				logical = filepath.Join(old, target)
			}
			if logical != now {
				if here, e := os.Stat("."); e == nil {
					if dst, e := os.Stat(logical); e == nil && os.SameFile(here, dst) {
						now = logical
					}
				}
			}
		}
		if err != nil {
			return errors.Join(err, os.Chdir(old))
		}
		break
	}
	if now == "" {
		// Zsh consumes the top entry on pop or implicit swap even if it is stale.
		if cmd == "popd" || (cmd == "pushd" && len(args) == 0 && plan.selected) {
			m.arrays["dirstack"] = plan.entries
		}
		var pathErr *os.PathError
		if errors.As(firstErr, &pathErr) {
			return fmt.Errorf("%w: %s", pathErr.Err, dir)
		}
		return firstErr
	}
	if err = os.Setenv("OLDPWD", old); err != nil {
		return err
	}
	if err = os.Setenv("PWD", now); err != nil {
		return err
	}
	m.finishStack(plan, now)
	if m.tty && !opt.quiet {
		if cmd != "cd" {
			if !m.extra.pushdSilent {
				fmt.Println(m.stackString(now, dirsOptions{}))
			}
		} else if display {
			_, err = fmt.Println(now)
		}
	}
	if !opt.quiet {
		m.status, m.pipe = prev, previousPipe
		m.runHooks("chpwd")
		if !m.done && !m.interrupted {
			m.status, m.pipe = 0, nil
		}
	}
	return err
}
