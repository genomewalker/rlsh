package main

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
	"mvdan.cc/sh/v3/syntax"
)

// The runtime owns the real standard descriptors. Only switch the file
// objects used by the evaluator and mapped into children by ProcAttr.
func standardStreams() [3]**os.File {
	return [3]**os.File{&os.Stdin, &os.Stdout, &os.Stderr}
}

func redirectTargets(redirects []redir) (targets [10]bool) {
	for _, r := range redirects {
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
func (m *machine) persistStreams(redirects []redir, files [10]*os.File) error {
	targets := redirectTargets(redirects)
	var owned [10]*os.File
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
