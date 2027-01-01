package main

import (
	"fmt"
	"os"
	"strconv"

	"golang.org/x/sys/unix"
	"mvdan.cc/sh/v3/syntax"
)

// The runtime owns the real standard descriptors. Only switch the file
// objects used by the evaluator and mapped into children by ProcAttr.
func standardStreams() [3]**os.File {
	return [3]**os.File{&os.Stdin, &os.Stdout, &os.Stderr}
}

func redirectTargets(redirects []redir) (targets [descriptorLimit]bool) {
	for _, r := range redirects {
		if r.name != "" && r.fd >= 10 {
			continue
		}
		if r.op == syntax.RdrAll || r.op == syntax.AppAll {
			targets[1], targets[2] = true, true
		} else {
			targets[r.fd] = true
		}
	}
	return targets
}

// Duplicate each target separately so closing one alias leaves the other
// usable. Never take ownership of the caller's or pipeline's handles.
func (m *machine) persistStreams(redirects []redir, files [descriptorLimit]*os.File) error {
	targets := redirectTargets(redirects)
	var owned [descriptorLimit]*os.File
	for fd, changed := range targets {
		if !changed {
			continue
		}
		if files[fd] != nil {
			local, err := copyDescriptor(files[fd])
			if err != nil {
				for _, f := range owned {
					if f != nil {
						f.Close()
					}
				}
				return err
			}
			owned[fd] = local
		}
	}
	std := standardStreams()
	for fd, changed := range targets {
		if !changed {
			continue
		}
		if old := m.descriptors[fd]; old != nil {
			old.Close()
		}
		m.descriptors[fd] = owned[fd]
		if fd == 1 {
			m.stdoutFailed = false
		}
		if fd < len(std) {
			*std[fd] = owned[fd]
		}
	}
	return nil
}

// Import caller-owned shell descriptors once, before running shell code.
// Go runtime and internal files are close-on-exec. Only pass shell handles
// to children explicitly through the job launcher's ProcAttr.Files.
func (m *machine) inheritDescriptors() {
	for fd := 3; fd < len(m.descriptors); fd++ {
		flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
		if err != nil || flags&unix.FD_CLOEXEC != 0 {
			continue
		}
		unix.CloseOnExec(fd)
		m.descriptors[fd] = os.NewFile(uintptr(fd), fmt.Sprintf("fd %d", fd))
	}
}

func (m *machine) closeDescriptors() {
	for _, f := range m.descriptors {
		if f != nil {
			f.Close()
		}
	}
	// Persistent multios outlive the exec statement. Drain only after
	// releasing every shell-owned pipe handle, including duplicates.
	for _, done := range m.streamCopies {
		if err := <-done; err != nil {
			fmt.Fprintln(os.Stderr, "rlsh:", clean(err.Error()))
		}
	}
}

func copyDescriptor(f *os.File) (*os.File, error) {
	n, err := unix.FcntlInt(f.Fd(), unix.F_DUPFD_CLOEXEC, 3)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(n), f.Name()), nil
}

// Reserve a disjoint range for helper channels and process substitutions.
// Zsh keeps 10 for the shell and allocates parameter descriptors from 11.
const descriptorLimit = 48

// Leave headroom for process substitution and background helpers even
// when the shell starts with a small open-file limit.
var namedLimit = func() int {
	var lim unix.Rlimit
	if unix.Getrlimit(unix.RLIMIT_NOFILE, &lim) == nil && lim.Cur < 2*descriptorLimit {
		return max(10, int(lim.Cur)/2)
	}
	return descriptorLimit
}()

func (r redir) closing() bool {
	return (r.op == syntax.DplIn || r.op == syntax.DplOut) && r.value == "-"
}

func (m *machine) planDescriptor(r *redir, earlier []redir) error {
	old, set := m.lookupVar(r.name)
	var used [descriptorLimit]bool
	for i, f := range m.descriptors {
		used[i] = f != nil
	}
	for _, prev := range earlier {
		used[prev.fd] = !prev.closing()
		if prev.name == r.name && !prev.closing() {
			old, set = strconv.Itoa(prev.fd), true
		}
	}
	n, err := strconv.Atoi(old)
	if r.closing() {
		if err != nil {
			return fmt.Errorf("parameter %s does not contain a file descriptor", r.name)
		}
		if n < 0 || n >= len(used) || n >= 3 && !used[n] {
			m.reportCommandError("", fmt.Errorf("failed to close file descriptor %d: bad file descriptor", n))
			r.fd = -1
		} else {
			r.fd = n
		}
		return nil
	}
	if m.checkWritable(r.name) != nil {
		return fmt.Errorf("can't allocate file descriptor to readonly parameter %s", r.name)
	}
	if m.extra.noClobber && set && err == nil && n >= 0 && n < len(used) && (n < 3 || used[n]) {
		return fmt.Errorf("can't clobber parameter %s containing file descriptor %d", r.name, n)
	}
	for i := 11; i < namedLimit; i++ {
		if !used[i] {
			r.fd = i
			return nil
		}
	}
	return fmt.Errorf("no free file descriptor for %s", r.name)
}

// Named redirects in the current shell outlive the command that opened
// them. Own a duplicate before releasing the redirect plan's handles.
func (m *machine) bindDescriptor(r redir, file *os.File) error {
	local, err := copyDescriptor(file)
	if err != nil {
		return err
	}
	kind := m.types[r.name]
	if _, set := m.lookupVar(r.name); !set && kind == "" && !m.localParameter(r.name) {
		kind = arithmeticKind
	}
	if err = m.assign(r.name, strconv.Itoa(r.fd), kind); err != nil {
		local.Close()
		return err
	}
	m.descriptors[r.fd] = local
	return nil
}
