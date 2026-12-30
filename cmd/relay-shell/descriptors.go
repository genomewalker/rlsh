package main

import (
	"fmt"
	"mvdan.cc/sh/v3/syntax"
	"os"
)

// Keep extra descriptors in shell state, never overwrite the Go runtime's
// own descriptors. ProcAttr maps these handles to the requested numbers.
func (m *machine) persistFD(r redir) error {
	if r.fd < 3 || r.fd >= len(m.descriptors) {
		return fmt.Errorf("exec: use descriptors 3 through 9")
	}
	var f *os.File
	var err error
	switch r.op {
	case syntax.RdrIn:
		f, err = os.Open(r.value)
	case syntax.RdrOut, syntax.ClbOut:
		f, err = os.Create(r.value)
	case syntax.AppOut:
		f, err = os.OpenFile(r.value, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0666)
	case syntax.DplIn, syntax.DplOut:
		if r.value != "-" {
			return fmt.Errorf("exec: expected descriptor closure")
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
