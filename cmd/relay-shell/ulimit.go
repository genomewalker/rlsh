package main

import (
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

type resource struct {
	id          int
	flag        byte
	name, label string
	unit        uint64
}

var resources = func() []resource {
	r := []resource{
		{unix.RLIMIT_CPU, 't', "cputime", "cpu time (seconds)", 1},
		{unix.RLIMIT_FSIZE, 'f', "filesize", "file size (blocks)", 512},
		{unix.RLIMIT_DATA, 'd', "datasize", "data seg size (kbytes)", 1024},
		{unix.RLIMIT_STACK, 's', "stacksize", "stack size (kbytes)", 1024},
		{unix.RLIMIT_CORE, 'c', "coredumpsize", "core file size (blocks)", 512},
		{unix.RLIMIT_AS, 'v', "addressspace", "address space (kbytes)", 1024},
		{unix.RLIMIT_MEMLOCK, 'l', "memorylocked", "locked-in-memory size (kbytes)", 1024},
		{unix.RLIMIT_NPROC, 'u', "maxproc", "processes", 1},
		{unix.RLIMIT_NOFILE, 'n', "descriptors", "file descriptors", 1},
	}
	r = append(r, platformResources...)
	sort.Slice(r, func(i, j int) bool { return r[i].id < r[j].id })
	return r
}()

func resourceID(id int) (resource, error) {
	for _, r := range resources {
		if r.id == id {
			return r, nil
		}
	}
	return resource{}, fmt.Errorf("can't read limit: invalid argument")
}

func (m *machine) systemLimit(id int) (syscall.Rlimit, error) {
	var lim syscall.Rlimit
	if err := syscall.Getrlimit(id, &lim); err != nil {
		return lim, fmt.Errorf("can't read limit: %w", err)
	}
	if id == unix.RLIMIT_NOFILE && !m.explicitNofile && lim.Cur < lim.Max {
		// Go raises its own descriptor ceiling during init and restores the
		// inherited value only in children. Query that value without a shell.
		c := exec.Command("/usr/bin/getconf", "OPEN_MAX")
		c.Env = []string{}
		out, err := c.Output()
		if err != nil {
			return lim, fmt.Errorf("can't read inherited descriptor limit: %w", err)
		}
		n, err := strconv.ParseUint(strings.TrimSpace(string(out)), 10, 64)
		if err != nil || n > lim.Max {
			return lim, fmt.Errorf("invalid inherited descriptor limit")
		}
		lim.Cur = n
	}
	return lim, nil
}

func (m *machine) currentLimit(id int) (syscall.Rlimit, error) {
	if lim, ok := m.pendingLimits[id]; ok {
		return lim, nil
	}
	return m.systemLimit(id)
}

// Hard-only changes are staged for children. A soft assignment also
// applies the pair to the shell, so the kernel ceiling then becomes final.
func (m *machine) changeLimit(id int, lim syscall.Rlimit, apply bool) error {
	if apply {
		// Go drops the inherited NOFILE even on a failed Setrlimit.
		// Keep it for recovery. After a successful call Getrlimit is exact,
		// including when the new ceiling makes creating a pipe impossible.
		var old syscall.Rlimit
		if id == unix.RLIMIT_NOFILE && !m.explicitNofile {
			var err error
			old, err = m.systemLimit(id)
			if err != nil {
				return err
			}
		}
		if err := syscall.Setrlimit(id, &lim); err != nil {
			if id == unix.RLIMIT_NOFILE && !m.explicitNofile {
				if restore := syscall.Setrlimit(id, &old); restore != nil {
					return fmt.Errorf("setrlimit failed: %w (restoring inherited limit: %v)", err, restore)
				}
				m.explicitNofile = true
			}
			return fmt.Errorf("setrlimit failed: %w", err)
		}
		if id == unix.RLIMIT_NOFILE {
			m.explicitNofile = true
		}
		delete(m.pendingLimits, id)
	} else {
		if m.pendingLimits == nil {
			m.pendingLimits = make(map[int]syscall.Rlimit)
		}
		m.pendingLimits[id] = lim
	}
	return nil
}

// StartProcess has no pre-exec rlimit hook. Only pending limits require
// an exec stage. Preserve argv[0], the process group and closed stdio.
func (m *machine) limitStage(program string, argv []string, fds []*os.File) (string, []string) {
	if len(m.pendingLimits) == 0 {
		return program, argv
	}
	closed := 0
	for i := 0; i < 3 && i < len(fds); i++ {
		if fds[i] == nil {
			closed |= 1 << i
		}
	}
	args := []string{m.exe, "native", "--resource-stage", strconv.Itoa(closed), strconv.Itoa(len(m.pendingLimits))}
	for _, r := range resources {
		if l, ok := m.pendingLimits[r.id]; ok {
			args = append(args, strconv.Itoa(r.id), strconv.FormatUint(l.Cur, 10), strconv.FormatUint(l.Max, 10))
		}
	}
	args = append(args, program)
	return m.exe, append(args, argv...)
}

func runResourceStage(args []string) error {
	const bad = exitStatus(126)
	if len(args) < 7 {
		return bad
	}
	closed, e := strconv.Atoi(args[0])
	n, err := strconv.Atoi(args[1])
	if e != nil || closed < 0 || closed > 7 || err != nil || n < 1 || n > len(resources) || len(args) < 4+3*n {
		return bad
	}
	args = args[2:]
	for ; n > 0; n-- {
		id, e := strconv.Atoi(args[0])
		_, unknown := resourceID(id)
		soft, e1 := strconv.ParseUint(args[1], 10, 64)
		hard, e2 := strconv.ParseUint(args[2], 10, 64)
		if e != nil || unknown != nil || e1 != nil || e2 != nil || soft > hard || hard > unix.RLIM_INFINITY {
			return bad
		}
		if err := syscall.Setrlimit(id, &syscall.Rlimit{Cur: soft, Max: hard}); err != nil {
			fmt.Fprintln(os.Stderr, "rlsh: setrlimit:", err)
			return bad
		}
		args = args[3:]
	}
	if !strings.ContainsRune(args[0], '/') {
		return bad
	}
	for fd := 0; fd < 3; fd++ {
		if closed&(1<<fd) != 0 {
			syscall.CloseOnExec(fd)
		}
	}
	if err := syscall.Exec(args[0], args[1:], os.Environ()); err != nil {
		fmt.Fprintln(os.Stderr, "rlsh:", clean(err.Error()))
		if err == syscall.ENOENT {
			return exitStatus(127)
		}
		return bad
	}
	return nil
}

func (m *machine) setUlimit(r resource, value string, hard, soft bool) error {
	sys, err := m.systemLimit(r.id)
	if err != nil {
		return err
	}
	l := sys
	if p, ok := m.pendingLimits[r.id]; ok {
		l = p
	}
	var v uint64
	switch value {
	case "hard":
		v = sys.Max
	case "unlimited":
		v = l.Max
		if hard {
			if sys.Max != unix.RLIM_INFINITY && os.Geteuid() != 0 {
				return fmt.Errorf("can't remove hard limits")
			}
			v = unix.RLIM_INFINITY
		}
	default:
		n, e := strconv.ParseUint(strings.TrimPrefix(value, "+"), 10, 64)
		if e != nil {
			return fmt.Errorf("invalid number: %s", value)
		}
		if n > unix.RLIM_INFINITY/r.unit {
			return fmt.Errorf("value exceeds hard limit")
		}
		v = n * r.unit
	}
	if v > sys.Max && os.Geteuid() != 0 {
		if hard {
			return fmt.Errorf("can't raise hard limits")
		}
		return fmt.Errorf("value exceeds hard limit")
	}
	if hard || v > l.Max {
		l.Max = v
	}
	if !hard || soft || l.Cur > v {
		l.Cur = v
	}
	return m.changeLimit(r.id, l, !hard || soft)
}

func (m *machine) ulimit(args []string) error {
	var all, hard, soft bool
	show := map[int]bool{}
	count := 0
	selectLimit := func(r resource) { show[r.id] = true; count++ }
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	for {
		r, _ := resourceID(unix.RLIMIT_FSIZE)
		explicit := false
		if len(args) > 0 && strings.HasPrefix(args[0], "-") {
			flags := args[0][1:]
			args = args[1:]
			if flags == "" {
				return fmt.Errorf("missing option letter")
			}
			for len(flags) > 0 {
				flag := flags[0]
				flags = flags[1:]
				switch flag {
				case 'H':
					hard = true
					continue
				case 'S':
					soft = true
					continue
				case 'a':
					if explicit || count > 0 {
						return fmt.Errorf("no limits allowed with -a")
					}
					all = true
					continue
				}
				if all {
					return fmt.Errorf("no limits allowed with -a")
				}
				if explicit {
					selectLimit(r)
				}
				if flag == 'N' {
					raw := flags
					flags = ""
					if raw == "" {
						if len(args) == 0 {
							return fmt.Errorf("number required after -N")
						}
						raw, args = args[0], args[1:]
					}
					id, e := strconv.Atoi(raw)
					if e != nil {
						return fmt.Errorf("invalid number: %s", raw)
					}
					if id == -1 {
						id = unix.RLIMIT_FSIZE
					}
					r, e = resourceID(id)
					if e != nil {
						return e
					}
				} else {
					found := false
					for _, candidate := range resources {
						if candidate.flag == flag {
							r = candidate
							found = true
							break
						}
					}
					if !found {
						return fmt.Errorf("bad option: -%c", flag)
					}
				}
				explicit = true
			}
		}
		if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
			if all {
				return fmt.Errorf("no arguments allowed after -a")
			}
			if err := m.setUlimit(r, args[0], hard, soft); err != nil {
				return err
			}
			args = args[1:]
		} else if explicit || (!all && count == 0 && len(args) == 0) {
			selectLimit(r)
		}
		if len(args) == 0 {
			break
		}
	}
	for _, r := range resources {
		if !all && !show[r.id] {
			continue
		}
		l, err := m.currentLimit(r.id)
		if err != nil {
			return err
		}
		v := l.Cur
		if hard {
			v = l.Max
		}
		if all || count > 1 {
			fmt.Printf("-%c: %-32s", r.flag, r.label)
		}
		if v == unix.RLIM_INFINITY {
			fmt.Println("unlimited")
		} else {
			fmt.Println(v / r.unit)
		}
	}
	return nil
}
