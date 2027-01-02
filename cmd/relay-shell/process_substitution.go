package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"weak"

	"github.com/genomewalker/rlsh/internal/housekeeping"
	"golang.org/x/sys/unix"
	"mvdan.cc/sh/v3/syntax"
)

// Keep the same descriptor number in the expanding shell and the consuming
// stage. A redirect can open the path here, while argv is opened after exec.
type processPipe struct {
	end  *os.File
	sink <-chan error
}

// The upstream AST has only input and output pipes. Associate the
// third operator with parsed nodes, including stored function bodies.
var fileSubstitutions sync.Map

func markFileSubstitution(sub *syntax.ProcSubst) {
	key := weak.Make(sub)
	fileSubstitutions.Store(key, true)
	runtime.AddCleanup(sub, func(k weak.Pointer[syntax.ProcSubst]) { fileSubstitutions.Delete(k) }, key)
}
func isFileSubstitution(sub *syntax.ProcSubst) bool {
	_, ok := fileSubstitutions.Load(weak.Make(sub))
	return ok
}

func (m *machine) processSubstitution(sub *syntax.ProcSubst, env wordEnv, output *os.File) (*processPipe, error) {
	argv, err := m.subshellCommand(sub.Stmts, false, env, env.opts.ignoreBraces)
	if err != nil {
		return nil, err
	}
	files, history, err := m.childHistory(argv, withProcessPipes(m.descriptors[:], m.functionPipes))
	if err != nil {
		return nil, err
	}
	if history != nil {
		defer history.Close()
	}
	_, argv = m.limitStage(m.exe, argv, nil)
	child := exec.Command(m.exe, argv[1:]...)
	frame := "insubst"
	if sub.Op == syntax.CmdIn {
		frame = "outsubst"
	}
	if output != nil {
		frame = "equalsubst"
	}
	child.Env = append(append(os.Environ(), m.substitutionEnv(frame, env)...), env.assigned...)
	child.ExtraFiles = files[3:]
	child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
	if output != nil {
		// A seekable file must be complete before the consumer starts.
		// The producer's status does not belong to the outer pipeline.
		child.Stdout = output
		if err := child.Start(); err != nil {
			return nil, err
		}
		err := child.Wait()
		var status *exec.ExitError
		if errors.As(err, &status) {
			err = nil
		}
		return nil, err
	}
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
	base := namedLimit
	for i, f := range m.descriptors {
		if f != nil {
			base = max(base, i+1)
		}
	}
	n, err := unix.FcntlInt(end.Fd(), unix.F_DUPFD_CLOEXEC, base+1)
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

func fileSubstitutionToken(src string, at int, msg string) int {
	switch msg {
	case "array element values must be words":
	case `"case x" must be followed by "in"`:
		if !strings.HasPrefix(src[at:], "case") {
			return -1
		}
		at += 4
		for at < len(src) && strings.ContainsRune(" \t\n", rune(src[at])) {
			at++
		}
	case "word list can only contain words", "arrays cannot be nested", "not a valid test operator: (", "a command can only contain words and redirects; encountered (", "(( can only be used to open an arithmetic cmd":
		at--
	default:
		return -1
	}
	if at >= 0 && strings.HasPrefix(src[at:], "=(") && (at == 0 || strings.ContainsRune(" \t\n;|&(<>{=", rune(src[at-1]))) {
		return at
	}
	return -1
}

var errProcessSubstitution = errors.New("process substitution")

func (m *machine) expandFileSubstitution(sub *syntax.ProcSubst, env wordEnv, scratch *housekeeping.Scratch, c *command) (string, error) {
	prefix := env.Get("TMPPREFIX")
	if !prefix.IsSet() {
		prefix.Str = "/tmp/zsh"
	}
	f, finish, err := scratch.SubstitutionFile(prefix.Str)
	if err != nil {
		var pe *os.PathError
		if errors.As(err, &pe) {
			err = pe.Err
		}
		return "", fmt.Errorf("%w failed: %v", errProcessSubstitution, err)
	}
	if c != nil {
		c.finishFiles = append(c.finishFiles, finish)
	}
	_, err = m.processSubstitution(sub, env, f)
	return f.Name(), err
}

func unsupportedProcessSubstitution(sub *syntax.ProcSubst) (string, error) {
	var raw strings.Builder
	if err := syntax.NewPrinter().Print(&raw, sub); err != nil {
		return "", err
	}
	word := raw.String()
	if isFileSubstitution(sub) && strings.HasPrefix(word, "<(") {
		word = "=" + word[1:]
	}
	return "", fmt.Errorf("%w %s cannot be used here", errProcessSubstitution, word)
}

// A function receives paths as ordinary arguments. Its nested commands
// borrow the matching descriptors until the function returns.
func (m *machine) callWithPipes(pipes []*processPipe, body *syntax.Stmt, a []string, src string, scratch *housekeeping.Scratch) {
	saved := m.functionPipes
	m.functionPipes = append(saved, pipes...)
	defer func() { m.functionPipes = saved }()
	m.callFunction(body, a, src, scratch)
}

// Pipe endpoints are live, distinct descriptors allocated above the
// shell descriptors and the redirect helper's completion writer. Reserve
// their slots before placing any here-documents in the child.
func withProcessPipes(files []*os.File, groups ...[]*processPipe) []*os.File {
	// The input may alias the machine's persistent descriptor table.
	// A pipe inside its unused tail must not become a shell descriptor.
	for _, pipes := range groups {
		if len(pipes) != 0 {
			files = append([]*os.File(nil), files...)
			break
		}
	}
	for _, pipes := range groups {
		for _, p := range pipes {
			n := int(p.end.Fd())
			for len(files) <= n {
				files = append(files, nil)
			}
			files[n] = p.end
		}
	}
	for len(files) > 3 && files[len(files)-1] == nil {
		files = files[:len(files)-1]
	}
	return files
}

// Zsh releases a builtin's =(...) files before closing its pipeline
// output. An external program instead keeps them for the whole job.
// The parent owns the handles and paths. A private socket lets the child
// await cleanup before exit without granting it any deletion authority.
func attachFileCleanup(c *command, start int, attr *os.ProcAttr) (*os.File, error) {
	syscall.ForkLock.RLock()
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err == nil {
		unix.CloseOnExec(pair[0])
		unix.CloseOnExec(pair[1])
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, err
	}
	parent := os.NewFile(uintptr(pair[0]), "file-stage-parent")
	child := os.NewFile(uintptr(pair[1]), "file-stage-child")
	fd := max(len(attr.Files), descriptorLimit)
	files := make([]*os.File, fd+1)
	copy(files, attr.Files)
	files[fd] = child
	attr.Files = files
	c.argv = slices.Insert(c.argv, start+2, "--file-stage", strconv.Itoa(fd))
	go func(finish []func()) {
		defer parent.Close()
		var b [1]byte
		// EOF also covers launch failure and a killed producer.
		_, _ = parent.Read(b[:])
		for _, remove := range finish {
			remove()
		}
	}(c.finishFiles)
	return child, nil
}

func fileStageCleanup(raw string) (func(), error) {
	fd, err := strconv.Atoi(raw)
	if err != nil || fd < descriptorLimit {
		return nil, exitStatus(2)
	}
	if typ, e := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_TYPE); e != nil || typ != unix.SOCK_STREAM {
		return nil, exitStatus(2)
	}
	unix.CloseOnExec(fd)
	f := os.NewFile(uintptr(fd), "file-stage")
	return func() {
		defer f.Close()
		if unix.Shutdown(fd, unix.SHUT_WR) == nil {
			var b [1]byte
			_, _ = f.Read(b[:])
		}
	}, nil
}
