package main

import (
	"fmt"
	"golang.org/x/sys/unix"
	"os"
	"strconv"
	"strings"
)

func namedResource(name string) (resource, error) {
	if n, _ := resourceDigits(name); n != "" {
		id, err := strconv.Atoi(n)
		if err != nil {
			return resource{}, fmt.Errorf("can't read limit: invalid argument")
		}
		return resourceID(id)
	}
	var match resource
	for _, r := range resources {
		if strings.HasPrefix(r.name, name) {
			if match.name != "" {
				return resource{}, fmt.Errorf("ambiguous resource specification: %s", name)
			}
			match = r
		}
	}
	if match.name == "" {
		return resource{}, fmt.Errorf("no such resource: %s", name)
	}
	return match, nil
}

func resourceDigits(s string) (string, string) {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	return s[:i], s[i:]
}

// limit uses seconds or minutes:seconds for CPU time, and KiB by
// default for sizes, including the two resources ulimit counts in blocks.
func (r resource) parseLimit(s string) (uint64, error) {
	if s == "unlimited" {
		return unix.RLIM_INFINITY, nil
	}
	overflow := fmt.Errorf("limit exceeds hard limit")
	if strings.HasPrefix(s, "-") {
		return 0, overflow
	}
	raw, suffix := resourceDigits(strings.TrimPrefix(s, "+"))
	var value, extra uint64
	var err error
	if raw != "" {
		value, err = strconv.ParseUint(raw, 10, 64)
		if err != nil {
			return 0, overflow
		}
	}
	scale := uint64(1)
	if r.id == unix.RLIMIT_CPU {
		switch strings.ToLower(suffix) {
		case "":
		case "m":
			scale = 60
		case "h":
			scale = 3600
		default:
			if !strings.HasPrefix(suffix, ":") {
				return 0, fmt.Errorf("unknown scaling factor: %s", suffix)
			}
			scale = 60
			if seconds, _ := resourceDigits(suffix[1:]); seconds != "" {
				extra, err = strconv.ParseUint(seconds, 10, 64)
				if err != nil || extra > unix.RLIM_INFINITY {
					return 0, overflow
				}
			}
		}
	} else if r.unit > 1 {
		switch strings.ToLower(suffix) {
		case "", "k":
			scale = 1 << 10
		case "m":
			scale = 1 << 20
		case "g":
			scale = 1 << 30
		default:
			return 0, fmt.Errorf("unknown scaling factor: %s", suffix)
		}
	} else if raw == "" {
		return 0, fmt.Errorf("limit must be a number")
	}
	if value > (unix.RLIM_INFINITY-extra)/scale {
		return 0, overflow
	}
	return value*scale + extra, nil
}

func (m *machine) printLimit(r resource, hard bool) error {
	l, err := m.currentLimit(r.id)
	if err != nil {
		return err
	}
	v := l.Cur
	if hard {
		v = l.Max
	}
	fmt.Printf("%-16s", r.name)
	switch {
	case v == unix.RLIM_INFINITY:
		fmt.Println("unlimited")
	case r.id == unix.RLIMIT_CPU:
		fmt.Printf("%d:%02d:%02d\n", v/3600, v/60%60, v%60)
	case r.unit == 1:
		fmt.Println(v)
	case v >= 1<<20:
		fmt.Printf("%dMB\n", v>>20)
	default:
		fmt.Printf("%dkB\n", v>>10)
	}
	return nil
}

func (m *machine) setResource(r resource, value uint64, hard, apply, remove bool) error {
	l, err := m.currentLimit(r.id)
	if err != nil {
		return err
	}
	if hard {
		sys, err := m.systemLimit(r.id)
		if err != nil {
			return err
		}
		if value > sys.Max && os.Geteuid() != 0 {
			if remove {
				return fmt.Errorf("can't remove hard limits")
			}
			return fmt.Errorf("can't raise hard limits")
		}
		l.Max = value
		if l.Cur > value {
			l.Cur = value
		}
	} else {
		if remove {
			value = l.Max
		}
		if value > l.Max {
			return fmt.Errorf("limit exceeds hard limit")
		}
		l.Cur = value
	}
	// A named -h assignment remains staged even with -s. A bare
	// limit -s commits the pending pairs, including their ceilings.
	return m.changeLimit(r.id, l, apply && !hard)
}

func (m *machine) limit(cmd string, args []string) int {
	remove := cmd == "unlimit"
	var hard, apply bool
	failures := 0
	report := func(err error) {
		if err != nil {
			m.reportCommandError(cmd, err)
			failures++
		}
	}
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		opt := args[0]
		if n, _ := resourceDigits(opt[1:]); n != "" {
			break
		}
		args = args[1:]
		if opt == "--" || opt == "-" {
			break
		}
		for _, c := range opt[1:] {
			switch c {
			case 'h':
				hard = true
			case 's':
				apply = true
			default:
				report(fmt.Errorf("bad option: -%c", c))
				return 1
			}
		}
	}
	if len(args) == 0 {
		for _, r := range resources {
			switch {
			case remove:
				err := m.setResource(r, unix.RLIM_INFINITY, hard, apply, true)
				// Bulk unlimit counts each failure but reports the first once.
				if err != nil && failures != 0 {
					failures++
				} else {
					report(err)
				}
			case apply:
				if l, ok := m.pendingLimits[r.id]; ok {
					report(m.changeLimit(r.id, l, true))
				}
			default:
				report(m.printLimit(r, hard))
			}
		}
		return failures
	}
	for len(args) > 0 {
		r, err := namedResource(args[0])
		if err != nil {
			report(err)
			return 1
		}
		args = args[1:]
		if remove {
			report(m.setResource(r, unix.RLIM_INFINITY, hard, apply, true))
		} else if len(args) == 0 {
			if err := m.printLimit(r, hard); err != nil {
				report(err)
				return 1
			}
			return 0
		} else {
			value, err := r.parseLimit(args[0])
			if err != nil {
				report(err)
				return 1
			}
			report(m.setResource(r, value, hard, apply, false))
			args = args[1:]
		}
	}
	return failures
}
