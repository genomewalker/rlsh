package main

import (
	"bytes"
	"errors"
	"fmt"
	"github.com/genomewalker/rlsh/internal/housekeeping"
	"os"
	"os/exec"

	"golang.org/x/sys/unix"
	"mvdan.cc/sh/v3/syntax"
)

// Keep the same descriptor number in the expanding shell and the consuming
// stage. A redirect can open the path here, while argv is opened after exec.
type processPipe struct {
	end  *os.File
	sink <-chan error
}

func (m *machine) processSubstitution(sub *syntax.ProcSubst, env wordEnv) (*processPipe, error) {
	var body bytes.Buffer
	if err := m.childOptions(&body); err != nil {
		return nil, err
	}
	start := body.Len()
	if err := printChild(&body, &syntax.File{Stmts: sub.Stmts}); err != nil {
		return nil, err
	}
	argv := m.subshellCommand(&body, start, false, m.childOffset(sub.Stmts), env)
	child := exec.Command(m.exe, argv[1:]...)
	frame := "insubst"
	if sub.Op == syntax.CmdIn {
		frame = "outsubst"
	}
	child.Env = append(append(os.Environ(), m.substitutionEnv(frame)...), env.assigned...)
	child.ExtraFiles = withProcessPipes(m.descriptors[:], m.functionPipes)[3:]
	child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	defer w.Close()
	end := r
	if sub.Op == syntax.CmdIn {
		child.Stdout = w
	} else {
		child.Stdin = r
		end = w
	}
	n, err := unix.FcntlInt(end.Fd(), unix.F_DUPFD_CLOEXEC, completionFD+1)
	if err != nil {
		return nil, err
	}
	p := &processPipe{end: os.NewFile(uintptr(n), fmt.Sprintf("/dev/fd/%d", n))}
	if err := child.Start(); err != nil {
		p.end.Close()
		return nil, err
	}
	// A producer can be deliberately ignored (true <(sleep ...)). Reap it
	// independently. Join consumers after closing every writer. Neither
	// substitution's exit status belongs to the enclosing pipeline.
	done := make(chan error)
	if sub.Op == syntax.CmdOut {
		p.sink = done
	}
	go func() { _ = child.Wait(); close(done) }()
	return p, nil
}

func unsupportedProcessSubstitution(*syntax.ProcSubst) (string, error) {
	return "", errors.New("process substitution requires a command or redirection")
}

// A function receives paths as ordinary arguments. Its nested commands
// borrow the matching descriptors until the function returns.
func (m *machine) callWithPipes(pipes []*processPipe, body *syntax.Stmt, a []string, src string, scratch *housekeeping.Scratch) {
	saved := m.functionPipes
	m.functionPipes = append(saved, pipes...)
	defer func() { m.functionPipes = saved }()
	m.callFunction(body, a, src, scratch)
}

// Pipe endpoints are live, distinct descriptors allocated above the ten
// shell descriptors and the redirect helper's completion writer. Reserve
// their slots before placing any here-documents in the child.
func withProcessPipes(files []*os.File, groups ...[]*processPipe) []*os.File {
	for _, pipes := range groups {
		for _, p := range pipes {
			n := int(p.end.Fd())
			for len(files) <= n {
				files = append(files, nil)
			}
			files[n] = p.end
		}
	}
	return files
}
