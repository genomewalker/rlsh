package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

func signalNames() []string {
	var names []string
	for i := 1; i < 128; i++ {
		if name := killSignalName(i); name != "" {
			names = append(names, name)
		}
	}
	return names
}

func killSignalName(n int) string {
	if n <= 0 || n > 127 {
		return ""
	}
	return strings.TrimPrefix(unix.SignalName(syscall.Signal(n)), "SIG")
}

// For -l, Zsh accepts signal numbers, exit codes and raw wait statuses.
func listSignal(arg string) (string, error) {
	if name, ok := strings.CutPrefix(arg, "SIG"); ok || (len(arg) > 0 && arg[0] != '+' && arg[0] != '-' && !startsWithDigit(arg)) {
		if n := unix.SignalNum("SIG" + strings.ToUpper(name)); n != 0 {
			return strconv.Itoa(int(n)), nil
		}
		return "", fmt.Errorf("unknown signal: SIG%s", name)
	}
	digits := strings.TrimPrefix(arg, "+")
	if digits == arg {
		digits = strings.TrimPrefix(arg, "-")
	}
	if i := strings.IndexFunc(digits, func(r rune) bool { return r < '0' || r > '9' }); i >= 0 {
		return "", fmt.Errorf("unknown signal: SIG%s", digits[i:])
	}
	n, _ := strconv.ParseInt(arg, 10, 64)
	v := int(int32(n))
	switch v & 127 {
	case 0:
	case 127:
		v >>= 8
	default:
		v &= 127
	}
	if name := killSignalName(v); name != "" {
		return name, nil
	}
	return strconv.Itoa(v), nil
}

func (m *machine) kill(args []string) int {
	fail := func(format string, values ...any) int {
		m.reportCommandError("kill", fmt.Errorf(format, values...))
		return 1
	}
	failures := 0
	sig := syscall.SIGTERM
	if len(args) > 0 && strings.HasPrefix(args[0], "-") {
		opt := args[0]
		args = args[1:]
		switch opt {
		case "-l":
			if len(args) == 0 {
				fmt.Println(strings.Join(signalNames(), " "))
				return 0
			}
			for _, arg := range args {
				if name, err := listSignal(arg); err != nil {
					m.reportCommandError("kill", err)
					failures++
				} else {
					fmt.Println(name)
				}
			}
			return failures
		case "-":
			return fail("-: signal name expected")
		case "--":
		default:
			value := opt[1:]
			if opt == "-s" || opt == "-n" {
				if len(args) == 0 {
					return fail("%s: argument expected", opt)
				}
				value, args = args[0], args[1:]
			}
			if opt == "-n" || (opt != "-s" && startsWithDigit(value)) {
				n, err := strconv.ParseInt(value, 10, 32)
				if err != nil {
					if opt != "-n" {
						value = opt
					}
					return fail("invalid signal number: %s", value)
				}
				sig = syscall.Signal(n)
			} else {
				name := strings.TrimPrefix(strings.ToUpper(value), "SIG")
				sig = unix.SignalNum("SIG" + name)
				if sig == 0 && name != "0" {
					fail("unknown signal: SIG%s", name)
					return fail("type kill -l for a list of signals")
				}
			}
		}
	}
	targets := 0
	for _, arg := range args {
		if arg == "--" || arg == "-" {
			continue
		}
		targets++
		if strings.HasPrefix(arg, "%") {
			entry, err := m.jobTable().lookup(arg)
			if err == nil {
				err = m.signalJob(entry.id, sig)
			}
			if err != nil {
				m.reportCommandError("kill", err)
				failures++
			}
			continue
		}
		pid, err := killPID(arg)
		if err != nil {
			m.reportCommandError("kill", err)
			failures++
			continue
		}
		if sig == syscall.SIGTSTP && pid == os.Getpid() && m.handleTSTP() {
			continue
		}
		if err := syscall.Kill(pid, sig); err != nil {
			failures += fail("kill %s failed: %v", arg, err)
		}
	}
	if targets == 0 {
		return fail("not enough arguments")
	}
	return failures
}

// A PID outside pid_t must never wrap into a group or broadcast target.
func killPID(arg string) (int, error) {
	n, err := strconv.ParseInt(arg, 10, 32)
	if err != nil || arg[0] == '+' || n == -1<<31 {
		return 0, fmt.Errorf("illegal pid: %s", arg)
	}
	return int(n), nil
}

func (m *machine) signalJob(id int, sig syscall.Signal) error {
	if a := m.background.active[id]; a != nil {
		a.mu.Lock()
		defer a.mu.Unlock()
		// Script pipelines share the caller's group. Never signal that group
		// or use display PIDs, which can include stages already reaped.
		if len(a.child.pending) == 0 {
			return syscall.ESRCH
		}
		var first error
		for pid := range a.child.pending {
			if err := syscall.Kill(pid, sig); err != nil && first == nil {
				first = err
			}
		}
		return first
	}
	j := m.jobs[id]
	if j == nil || j.group <= 1 || len(j.pending) == 0 {
		return syscall.ESRCH
	}
	if err := syscall.Kill(-j.group, sig); err != nil {
		return err
	}
	if j.stopped && sig != 0 && sig != syscall.SIGSTOP && sig != syscall.SIGTSTP && sig != syscall.SIGTTIN && sig != syscall.SIGTTOU {
		if sig != syscall.SIGCONT && sig != syscall.SIGKILL {
			_ = syscall.Kill(-j.group, syscall.SIGCONT)
		}
		j.stopped = false
	}
	return nil
}
