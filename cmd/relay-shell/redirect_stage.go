package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
	"mvdan.cc/sh/v3/syntax"
)

// A background open may need the very next command as its FIFO peer.
// Open in a fresh process, then exec in place so $! remains signalable.
// Never reparse expanded words as shell source. Here-documents travel
// through unlinked files, including large bodies and embedded NULs.
type redirectLaunch struct {
	argv  []string
	files []*os.File
}

// Low bits describe the inherited descriptor table. Keep stage flags
// above the entire table, including dynamically allocated descriptors.
const (
	stagePipeIn uint64 = 1 << (descriptorLimit + iota)
	stagePipeOut
	stageNoMultios
	stagePrint
	stageNoClobber
	stageExec
	stageClearEnv
	stageLookupFailed
	stageByteDiagnostic
	stageMaskLimit
)

func (m *machine) redirectStage(c command, lookupErr error, files [descriptorLimit]*os.File, in, out bool, dir string, handles *[]*os.File, copies *[]<-chan error) (*redirectLaunch, error) {
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	*handles = append(*handles, writer)
	// Each multio helper inherits a writer. An explicit wait must see its
	// final bytes, while an exiting shell need not stay alive to copy them.
	done := make(chan error, 1)
	go func() {
		defer reader.Close()
		n, e := io.Copy(io.Discard, reader)
		if e == nil && n != 0 {
			e = errors.New("background redirect copy failed")
		}
		done <- e
	}()
	*copies = append(*copies, done)
	// Reserve only slots that can actually be addressed by this command.
	completionFD := 10
	for i, f := range files {
		if f != nil {
			completionFD = max(completionFD, i+1)
		}
	}
	for _, r := range c.redirects {
		completionFD = max(completionFD, r.fd+1)
	}
	var mask uint64
	for i, f := range files[:completionFD] {
		if f != nil {
			mask |= 1 << i
		} else {
			// Reserve all target numbers before the child Go runtime starts.
			files[i] = writer
		}
	}
	if in {
		mask |= stagePipeIn
	}
	if out {
		mask |= stagePipeOut
	}
	if m.extra.noClobber {
		mask |= stageNoClobber
	}
	if m.extra.noMultios {
		mask |= stageNoMultios
	}
	if c.printBuiltin {
		mask |= stagePrint
	}
	if lookupErr != nil {
		// Pass the diagnostic as data. The child opens redirects before
		// reporting the failure and never evaluates the command name.
		mask |= stageLookupFailed
		if byteLocale(wordEnv{machine: m, shell: m.vars}) {
			mask |= stageByteDiagnostic
		}
		code, diagnostic := executionError(c.argv[0], lookupErr)
		c.argv = []string{strconv.Itoa(code), diagnostic.Error()}
		c.execOpts = nil
	}
	if c.execOpts != nil {
		mask |= stageExec
		if c.execOpts.clear {
			mask |= stageClearEnv
		}
	}
	stage := &redirectLaunch{
		argv:  []string{m.exe, "native", "--redirect-stage", strconv.FormatUint(mask, 10), m.sourceName, strconv.Itoa(m.sourceLine), strconv.Itoa(len(c.redirects))},
		files: withProcessPipes(append(files[:completionFD:completionFD], writer), m.functionPipes, c.processPipes),
	}
	stage.argv = append(stage.argv, strconv.Itoa(len(stage.files)), strconv.Itoa(completionFD))
	for _, r := range c.redirects {
		v := r.value
		switch r.op {
		case syntax.Hdoc, syntax.DashHdoc, syntax.WordHdoc:
			f, err := heredocInput(dir, v)
			if err != nil {
				return nil, err
			}
			*handles = append(*handles, f)
			v = strconv.Itoa(len(stage.files))
			stage.files = append(stage.files, f)
		}
		stage.argv = append(stage.argv, strconv.Itoa(r.fd), strconv.Itoa(int(r.op)), v)
	}
	if c.execOpts != nil {
		stage.argv = append(stage.argv, c.execName)
	}
	stage.argv = append(stage.argv, c.argv...)
	return stage, nil
}

type redirectChild struct {
	completion *os.File
	docs       map[string]*os.File
}

func (r *redirectChild) document(key string) (*os.File, error) {
	f := r.docs[key]
	if f == nil {
		return nil, errors.New("invalid here-document descriptor")
	}
	delete(r.docs, key)
	return f, nil
}

var badStage = errors.New("invalid redirect stage")

func runRedirectStage(args []string) error {
	if len(args) < 10 {
		return badStage
	}
	mask, e1 := strconv.ParseUint(args[0], 10, 64)
	line, e2 := strconv.Atoi(args[2])
	count, e3 := strconv.Atoi(args[3])
	docBase, e4 := strconv.Atoi(args[4])
	completionFD, e5 := strconv.Atoi(args[5])
	if e5 != nil || completionFD < 10 || completionFD > descriptorLimit || (mask&(stagePipeIn-1))>>completionFD != 0 || e4 != nil || docBase <= completionFD || docBase > 1<<30 || e1 != nil || e2 != nil || e3 != nil || mask >= stageMaskLimit || count < 1 || count > (len(args)-7)/3 {
		return badStage
	}
	m := machine{sourceName: args[1], sourceLine: line}
	m.extra.noClobber = mask&stageNoClobber != 0
	m.extra.noMultios = mask&stageNoMultios != 0
	args = args[6:]
	child := &redirectChild{completion: os.NewFile(uintptr(completionFD), "completion"), docs: make(map[string]*os.File)}
	unix.CloseOnExec(completionFD)
	var c command
	for range count {
		fd, err := strconv.Atoi(args[0])
		op, e := strconv.Atoi(args[1])
		if err != nil || e != nil || fd < 0 || fd >= completionFD || op < 0 || op > 255 {
			return badStage
		}
		r := redir{fd: fd, op: syntax.RedirOperator(op), value: args[2]}
		switch r.op {
		case syntax.Hdoc, syntax.DashHdoc, syntax.WordHdoc:
			n := docBase + len(child.docs)
			if r.value != strconv.Itoa(n) {
				return badStage
			}
			unix.CloseOnExec(n)
			child.docs[r.value] = os.NewFile(uintptr(n), "here-document")
		case syntax.DplIn, syntax.DplOut, syntax.RdrInOut, syntax.RdrOut, syntax.ClbOut, syntax.RdrAll, syntax.AppOut, syntax.AppAll, syntax.RdrIn:
		default:
			return badStage
		}
		c.redirects = append(c.redirects, r)
		args = args[3:]
	}
	env := os.Environ()
	var name string
	if mask&stageExec != 0 {
		if len(args) < 2 || mask&stagePrint != 0 {
			return badStage
		}
		name, args = args[0], args[1:]
		if mask&stageClearEnv != 0 {
			env = []string{}
		}
	} else if mask&stageClearEnv != 0 {
		return badStage
	}
	failedLookup := mask&stageLookupFailed != 0
	if failedLookup {
		if mask&(stagePrint|stageExec) != 0 || len(args) != 2 || (args[0] != "126" && args[0] != "127") {
			return badStage
		}
	} else if mask&stageByteDiagnostic != 0 || !strings.ContainsRune(args[0], '/') {
		return badStage
	}
	var files [descriptorLimit]*os.File
	for i := range files {
		if mask&(1<<i) != 0 {
			if i < 3 {
				files[i] = *standardStreams()[i]
			} else {
				files[i] = os.NewFile(uintptr(i), "inherited")
			}
		}
	}
	// Even overwritten inherited descriptors must stay live until exec.
	// Their finalizers would otherwise be able to close a remapped target.
	defer runtime.KeepAlive(files)
	var handles []*os.File
	var copies []<-chan error
	if code := m.prepareRedirects(c, &files, mask&stagePipeIn != 0, mask&stagePipeOut != 0, "", &handles, &copies, child); code != 0 {
		return exitStatus(code)
	}
	if failedLookup {
		m.writeCommandError(files[2], "", executionDiagnostic{errors.New(args[1]), mask&stageByteDiagnostic != 0})
		code, _ := strconv.Atoi(args[0])
		return exitStatus(code)
	}
	// Exec of another Go process would silently replace closed standard
	// descriptors with /dev/null. Use the actual stream map for print.
	if mask&stagePrint != 0 {
		if len(args) < 4 || args[1] != "native" || !isPrintStage(args[2:]) {
			return badStage
		}
		os.Stdin, os.Stdout, os.Stderr = files[0], files[1], files[2]
		m.descriptors = files
		return m.runPrintStage(args[2:])
	}
	// Save every source above the destination range before remapping.
	// A sequence like 3>&1 1>&2 2>&3 must survive the swaps.
	defer runtime.KeepAlive(files)
	var saved [descriptorLimit]int
	for i, f := range files {
		if f == nil {
			continue
		}
		n, err := unix.FcntlInt(f.Fd(), unix.F_DUPFD_CLOEXEC, completionFD+1)
		if err != nil {
			return err
		}
		saved[i] = n
	}
	for i, n := range saved[:completionFD] {
		if n == 0 {
			unix.CloseOnExec(i)
			continue
		}
		if err := unix.Dup2(n, i); err != nil {
			return err
		}
	}
	program := args[0]
	if mask&stageExec != 0 {
		args[0] = name
	}
	if err := syscall.Exec(program, args, env); err != nil {
		fmt.Fprintln(os.Stderr, "rlsh:", clean(err.Error()))
		return exitStatus(126)
	}
	return nil
}

// Goroutines cannot survive exec. Only the files being joined, their pipe
// end and the completion writer belong in the copy process.
func (r *redirectChild) join(group []*os.File, reading bool, reader, writer *os.File) (*os.File, <-chan error, error) {
	local, remote := writer, reader
	if reading {
		local, remote = reader, writer
	}
	defer remote.Close()
	exe, err := os.Executable()
	if err != nil {
		local.Close()
		return nil, nil, err
	}
	files := append([]*os.File{nil, nil, nil, r.completion, remote}, group...)
	p, err := os.StartProcess(exe, []string{exe, "native", "--redirect-copy", strconv.FormatBool(reading), strconv.Itoa(len(group))}, &os.ProcAttr{Files: files})
	if err != nil {
		local.Close()
		return nil, nil, err
	}
	p.Release()
	return local, nil, nil
}

func runRedirectCopy(args []string) error {
	if len(args) != 2 {
		return badStage
	}
	reading, e := strconv.ParseBool(args[0])
	count, err := strconv.Atoi(args[1])
	if e != nil || err != nil || count < 2 || count > 65536 {
		return badStage
	}
	var files []*os.File
	for i := range count {
		files = append(files, os.NewFile(uintptr(i+5), "multio"))
	}
	pipe := os.NewFile(4, "pipe")
	if reading {
		// Darwin poll can miss EOF on a named FIFO after the last
		// writer closes. Read directly and independently watch for an
		// early consumer exit. This process owns only this transfer.
		finished := make(chan error, 1)
		go func() {
			for _, src := range files {
				_, e := io.Copy(pipe, src)
				if errors.Is(e, syscall.EPIPE) {
					break
				}
				if e != nil && !errors.Is(e, syscall.EISDIR) {
					finished <- e
					return
				}
			}
			finished <- nil
		}()
		go func() {
			poll := []unix.PollFd{{Fd: 4, Events: unix.POLLERR | unix.POLLHUP}}
			for {
				if _, e := unix.Poll(poll, -1); e != syscall.EINTR {
					finished <- e
					return
				}
			}
		}()
		err = <-finished
	} else {
		err = copyOutputs(pipe, files)
	}
	if err != nil {
		_, _ = unix.Write(3, []byte{1})
		return exitStatus(1)
	}
	return nil
}
