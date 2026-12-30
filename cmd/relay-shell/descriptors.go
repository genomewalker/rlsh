package main

import (
	"fmt"
	"os"
	"strconv"

	"golang.org/x/sys/unix"
	"mvdan.cc/sh/v3/syntax"
)

// Keep extra descriptors in shell state, never overwrite the Go runtime's
// own descriptors. ProcAttr maps these handles to the requested numbers.
func (m *machine) persistFD(r redir, dir string) error {
	if r.fd < 3 || r.fd >= len(m.descriptors) {
		return fmt.Errorf("exec: use descriptors 3 through 9")
	}
	var f *os.File
	var err error
	switch r.op {
	case syntax.Hdoc, syntax.DashHdoc, syntax.WordHdoc:
		f, err = heredocInput(dir, r.value)
	case syntax.RdrInOut:
		f, err = os.OpenFile(r.value, os.O_CREATE|os.O_RDWR, 0666)
	case syntax.RdrIn:
		f, err = os.Open(r.value)
	case syntax.RdrOut, syntax.ClbOut:
		f, err = os.Create(r.value)
	case syntax.AppOut:
		f, err = os.OpenFile(r.value, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0666)
	case syntax.DplIn, syntax.DplOut:
		if r.value != "-" {
			n, e := strconv.Atoi(r.value)
			files := m.descriptors
			files[0], files[1], files[2] = os.Stdin, os.Stdout, os.Stderr
			if e != nil || n < 0 || n >= len(files) || files[n] == nil {
				return fmt.Errorf("%s: bad file descriptor", r.value)
			}
			f, err = copyDescriptor(files[n])
		}
	default:
		return fmt.Errorf("exec: unsupported redirection")
	}
	if err != nil {
		return err
	}
	if old := m.descriptors[r.fd]; old != nil {
		old.Close()
	}
	m.descriptors[r.fd] = f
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
	for _, f := range m.descriptors[3:] {
		if f != nil {
			f.Close()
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
