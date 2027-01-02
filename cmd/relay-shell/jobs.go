package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/genomewalker/rlsh/internal/housekeeping"
	"golang.org/x/sys/unix"
	"mvdan.cc/sh/v3/syntax"
)

type job struct {
	dir                string
	stages             []jobStage
	stageStatus        map[int]syscall.WaitStatus
	scratch            *housekeeping.Scratch
	id, group, lastPID int
	desc               string
	pending            map[int]int
	codes              []int
	stopped, pipefail  bool
	interruptCode      int
	assignmentStatus   *int
}

func (m *machine) ttyControl(args []string) error {
	var freeze, unfreeze bool
	for i, arg := range args {
		if arg == "-" || arg == "--" {
			if i+1 != len(args) {
				return errors.New("too many arguments")
			}
			break
		}
		flags, ok := strings.CutPrefix(arg, "-")
		if !ok || startsWithDigit(flags) {
			return errors.New("too many arguments")
		}
		for _, flag := range strings.TrimPrefix(flags, "-") {
			switch flag {
			case 'f':
				freeze = true
			case 'u':
				unfreeze = true
			default:
				return fmt.Errorf("bad option: -%c", flag)
			}
		}
	}
	switch {
	case freeze || unfreeze:
		m.freezeTTY = freeze
	case m.freezeTTY:
		fmt.Println("tty is frozen")
	default:
		fmt.Println("tty is not frozen")
	}
	return nil
}

func (m *machine) terminal(group int) error {
	if !m.tty {
		return nil
	}
	return unix.IoctlSetPointerInt(0, unix.TIOCSPGRP, group)
}

// A background process group must ignore SIGTTOU while taking the tty back.
// Restore the disposition before starting any more children.
func (m *machine) reclaim() {
	signal.Ignore(syscall.SIGTTOU)
	defer signal.Reset(syscall.SIGTTOU)
	if err := m.terminal(syscall.Getpgrp()); err != nil {
		m.fail(fmt.Errorf("restore foreground group: %w", err))
		m.done = true
	}
}
func (m *machine) spawn(cmds []command, bg, detached bool, src string, scratch *housekeeping.Scratch) (status int) {
	var handles []*os.File
	// Join copies after closeAll releases our pipe ends. A failed
	// destination must be visible even when the producer itself succeeded.
	var copies []<-chan error
	defer func() {
		for _, done := range copies {
			if err := <-done; err != nil {
				fmt.Fprintln(os.Stderr, "rlsh:", clean(err.Error()))
				if status == 0 {
					status = 1
				}
			}
		}
	}()
	closeAll := func() {
		for _, f := range handles {
			if f != nil {
				f.Close()
			}
		}
		handles = nil
	}
	defer closeAll()
	for _, c := range cmds {
		for _, p := range c.processPipes {
			handles = append(handles, p.end)
			if p.sink != nil {
				copies = append(copies, p.sink)
			}
		}
	}
	if scratch == nil {
		var err error
		scratch, err = newScratch(m.stateHome, "rlsh", m.goal, m.runRef)
		if err != nil {
			m.fail(err)
			return 1
		}
	}
	handed := false
	defer func() {
		if !handed {
			scratch.Finish()
		}
	}()
	j := &job{scratch: scratch, pipefail: m.pipefail, pending: map[int]int{}, desc: clean(src), codes: make([]int, len(cmds))}
	if bg || m.tty {
		j.dir, _ = os.Getwd()
	}
	var files [][descriptorLimit]*os.File
	var stages map[int]*redirectLaunch
	if bg && !m.tty {
		stages = make(map[int]*redirectLaunch)
	}
	pipeReaders := make([]*os.File, len(cmds))
	lookupErrors := make([]error, len(cmds))
	for i, c := range cmds {
		if c.inline == nil && !c.persist {
			path, e := m.findCommand(c, !bg)
			if e != nil {
				// Open redirects before reporting the failure. Other stages
				// must still run and contribute to pipestatus.
				lookupErrors[i] = e
			} else {
				// The resolved path selects the executable. Preserve the
				// spelling used by the caller as argv[0], also in redirect stages.
				if c.execOpts == nil && path != c.argv[0] {
					c.execOpts = &execOptions{}
					cmds[i].execOpts = c.execOpts
				}
				if c.execOpts != nil {
					cmds[i].execName = c.execOpts.programName(c.argv[0])
					cmds[i].argv = append([]string(nil), c.argv...)
				}
				cmds[i].argv[0] = path
				// External programs receive the executable path. Internal
				// stages inherit the previous argument in the shell snapshot.
				if path != m.exe {
					cmds[i].env = append(c.env, "_="+path)
				}
			}
		}
		fds := m.descriptors
		fds[0], fds[1], fds[2] = os.Stdin, os.Stdout, os.Stderr
		files = append(files, fds)
		if i > 0 {
			r, w, err := os.Pipe()
			if err != nil {
				m.fail(err)
				return 1
			}
			handles = append(handles, r, w)
			files[i-1][1] = w
			files[i][0] = r
			pipeReaders[i] = r
		}
	}
	for i, c := range cmds {
		if bg && !m.tty && len(c.redirects) > 0 && !c.persist && c.inline == nil {
			stage, err := m.redirectStage(c, lookupErrors[i], files[i], i > 0, i+1 < len(cmds), scratch.Path, &handles, &copies)
			if err != nil {
				m.fail(err)
				return 1
			}
			stages[i] = stage
			continue
		}
		c.bindFD = !bg && i == len(cmds)-1 && (c.bindFD || c.persist || c.inline != nil || c.printBuiltin)
		code := m.prepareRedirects(c, &files[i], i > 0, i+1 < len(cmds), scratch.Path, &handles, &copies, nil)
		if code != 0 {
			if code != redirectStageFailed {
				return code
			}
			j.codes[i] = 1
		} else if err := m.commitElements(&cmds[i]); err != nil {
			m.fail(err)
			return 1
		}
	}
	if len(cmds) == 1 && cmds[0].persist {
		if j.codes[0] != 0 {
			return j.codes[0]
		}
		if err := m.persistStreams(cmds[0].redirects, files[0]); err != nil {
			m.fail(err)
			return 1
		}
		m.streamCopies = append(m.streamCopies, copies...)
		copies = nil
		return 0
	}
	if !bg && m.tty && cmds[0].inline == nil {
		defer m.reclaim()
	}
	for i, c := range cmds {
		if err := lookupErrors[i]; err != nil && !c.replace && stages[i] == nil && j.codes[i] == 0 {
			j.codes[i] = m.execFailure(files[i][2], c.argv[0], err)
		}
		if j.codes[i] != 0 {
			if !bg || m.tty {
				continue
			}
			// A failed asynchronous stage still has a PID and a waitable
			// status. Never launch the original command after a failed open.
			c.argv = []string{m.exe, "native", "-fc", "exit " + strconv.Itoa(j.codes[i])}
		}
		if c.replace {
			if len(cmds) > 1 || len(c.redirects) > 0 {
				defer m.finishExec()
			}
			if replaceErr := lookupErrors[i]; replaceErr != nil && stages[i] == nil {
				j.codes[i] = m.execFailure(files[i][2], c.argv[0], replaceErr)
				if i == 0 {
					return j.codes[i]
				}
				break
			}
		}
		if c.inline != nil {
			// Only a foreground tail runs here. Close our copies of every
			// writer before reading, so the final reader can observe EOF.
			fds := files[i]
			for _, h := range handles {
				if h != nil && !slices.Contains(fds[:], h) && !slices.ContainsFunc(c.processPipes, func(p *processPipe) bool { return p.end == h }) {
					h.Close()
				}
			}
			if err := m.runRedirected(c, fds); err != nil {
				m.fail(err)
			}
			if i == 0 {
				return m.status
			}
			if c.bareAssignment {
				// Without redirects, a final assignment has no process slot
				// in Zsh's pipestatus. Its substitution can still set $?.
				j.codes = j.codes[:i]
				if c.hasSubstitution || m.status != 0 {
					status := m.status
					j.assignmentStatus = &status
				}
			} else {
				j.codes[i] = m.status
			}
			break
		}
		// A standalone exec replaces the process and inherits the shell's
		// environment. Do not pass an expansion-only temporary directory
		// that will disappear at replacement. Keep supervision when an
		// extra descriptor, active job or journal entry still needs the shell.
		direct := c.replace && c.execOpts != nil && !c.printBuiltin && len(cmds) == 1 &&
			!m.tty && m.runRef == "" && m.textDepth == 0 &&
			len(m.background.active) == 0 && len(m.jobs) == 0 && len(m.streamCopies) == 0 &&
			len(c.processPipes) == 0 && len(copies) == 0 && len(m.functionPipes) == 0 &&
			standardOnly(files[i]) && m.canReplaceFrames(c) &&
			!scratch.HasSubstitutions() && !usesScratch(c, scratch.Path)
		env := m.commandEnvironment(&c)
		if !direct {
			env = scratch.Env(env)
		}
		// Whole arrays shadow inherited exports without contributing
		// a string value of their own.
		for _, name := range c.unexport {
			for n, pair := range env {
				if strings.HasPrefix(pair, name+"=") {
					env = append(env[:n], env[n+1:]...)
					break
				}
			}
		}
		for _, v := range c.env {
			k, _, _ := strings.Cut(v, "=")
			for n := 0; n < len(env); n++ {
				if strings.HasPrefix(env[n], k+"=") {
					env = append(env[:n], env[n+1:]...)
					break
				}
			}
			env = append(env, v)
		}
		fds := files[i][:]
		for len(fds) > 3 && fds[len(fds)-1] == nil {
			fds = fds[:len(fds)-1]
		}
		if stage := stages[i]; stage != nil {
			c.argv, fds = stage.argv, stage.files
		} else {
			fds = withProcessPipes(fds, m.functionPipes, c.processPipes)
		}
		attr := &os.ProcAttr{Files: fds, Env: env}
		if m.tty {
			attr.Sys = &syscall.SysProcAttr{Setpgid: true, Pgid: j.group, Foreground: !bg && i == 0, Ctty: 0}
		}
		program := c.argv[0]
		if c.execOpts != nil && stages[i] == nil && j.codes[i] == 0 {
			if c.execOpts.clear {
				attr.Env = []string{}
			}
			c.argv[0] = c.execName
			if direct {
				for frame := m.frame; frame != nil; frame = frame.parent {
					frame.scratch.Finish()
				}
				scratch.Finish()
				path, argv := m.limitStage(program, c.argv, fds)
				return m.execFailure(files[i][2], program, execWithStreams(path, argv, attr.Env, files[i]))
			}
		}
		var p *os.Process
		var e error
		var history *os.File
		if c.internalChild && j.codes[i] == 0 && lookupErrors[i] == nil {
			// A redirect stage wraps the original child argv at its tail.
			childArgs := c.argv[len(c.argv)-len(cmds[i].argv):]
			attr.Files, history, e = m.childHistory(childArgs, fds)
		}
		var barrier *os.File
		if e == nil && i+1 < len(cmds) && len(c.finishFiles) > 0 && (c.internalChild || c.printBuiltin) && program == m.exe && j.codes[i] == 0 && lookupErrors[i] == nil {
			// Redirect stages run print directly, but exec other native
			// children. Install cleanup around the final native invocation.
			start := 0
			if c.internalChild {
				start = len(c.argv) - len(cmds[i].argv)
			}
			barrier, e = attachFileCleanup(&c, start, attr)
		}
		if e == nil {
			path, argv := m.limitStage(program, c.argv, attr.Files)
			p, e = os.StartProcess(path, argv, attr)
		}
		if barrier != nil {
			barrier.Close()
		}
		if history != nil {
			history.Close()
		}
		if e != nil {
			closeAll()
			for pid := range j.pending {
				syscall.Kill(pid, syscall.SIGKILL)
				syscall.Wait4(pid, nil, 0, nil)
			}
			m.fail(e)
			return 126
		}
		if i == 0 && m.tty {
			j.group = p.Pid
		}
		j.pending[p.Pid] = i
		j.lastPID = p.Pid
		if bg || m.tty {
			j.stages = append(j.stages, jobStage{p.Pid, cmds[i].jobText})
		}
		p.Release()
		// An inline tail may finish before a short print even starts.
		// Give the producer its first write before closing the reader,
		// including when the consumer failed to open a redirect. Never
		// drain the pipe: oversized writes must still get SIGPIPE.
		if c.printBuiltin && len(c.redirects) == 0 && i+1 < len(cmds) {
			next := cmds[i+1]
			failedOpen := j.codes[i+1] != 0 && len(next.redirects) > 0
			timeout := -1
			if !failedOpen {
				if next.inline == nil || len(next.redirects) != 0 || !c.printStdout {
					continue
				}
				// Do not hold up the consumer if the producer stalls.
				timeout = 100
			}
			// Close our writer first so an empty print wakes the poll at EOF.
			if reader := pipeReaders[i+1]; reader != nil {
				files[i][1].Close()
				poll := []unix.PollFd{{Fd: int32(reader.Fd()), Events: unix.POLLIN}}
				for {
					if _, err := unix.Poll(poll, timeout); err != syscall.EINTR {
						break
					}
				}
			}
		}
	}
	closeAll()
	handed = true
	if bg && (!m.tty || detached) {
		m.lastBG = j.lastPID
		m.background.start(j, copies, detached)
		copies = nil
		return 0
	}
	if bg {
		m.background.take(j.lastPID) // discard a prior use of this PID
		m.lastBG = j.lastPID
		m.keep(j)
		return 0
	}
	return m.foreground(j)
}

// With noclobber, never truncate a path, even if a concurrent rename
// replaces a device or FIFO with a regular file between Stat and Open.
func createOutput(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0666)
	if !errors.Is(err, os.ErrExist) {
		return file, err
	}
	info, statErr := os.Stat(path)
	if statErr != nil || info.Mode().IsRegular() || info.IsDir() {
		return nil, err
	}
	file, openErr := os.OpenFile(path, os.O_WRONLY, 0)
	if openErr != nil {
		return nil, openErr
	}
	if info, statErr = file.Stat(); statErr != nil || info.Mode().IsRegular() {
		file.Close()
		return nil, err
	}
	return file, nil
}

// A script can still run the other pipeline stages after a failed open.
const redirectStageFailed = -1

func (m *machine) prepareRedirects(c command, files *[descriptorLimit]*os.File, pipeIn, pipeOut bool, dir string, handles *[]*os.File, copies *[]<-chan error, child *redirectChild) int {
	failed := false
	// In scripts the implicit pipeline is the first redirect. Freeze a
	// combined stream before a duplication takes a snapshot of its fd.
	script := !m.tty
	multios := script && !m.extra.noMultios
	var inputs, outputs [descriptorLimit][]*os.File
	var closedMulti [descriptorLimit]bool
	if multios && pipeIn {
		inputs[0] = []*os.File{files[0]}
	}
	if multios && pipeOut {
		outputs[1] = []*os.File{files[1]}
	}
	input := func(fd int, f *os.File) {
		files[fd] = f
		outputs[fd] = nil
		if multios {
			inputs[fd] = append(inputs[fd], f)
		}
	}
	output := func(fd int, f *os.File) {
		files[fd] = f
		inputs[fd] = nil
		if multios {
			outputs[fd] = append(outputs[fd], f)
		}
	}
	flush := func(fd int) error {
		group := &outputs[fd]
		reading := len(inputs[fd]) > 1
		if reading {
			group = &inputs[fd]
		}
		if len(*group) < 2 {
			return nil
		}
		end, done, err := joinRedirects(*group, reading, child)
		if err != nil {
			return err
		}
		*handles = append(*handles, end)
		*group = []*os.File{end}
		files[fd] = end
		if done != nil {
			*copies = append(*copies, done)
		}
		return nil
	}
	failStage := func(err error) {
		if files[2] == os.Stderr || !pipeOut && (c.inline != nil || c.printBuiltin || c.persist || c.bindFD) {
			m.reportCommandError("", err)
		}
		failed = true
	}
	mismatch := func(fd int, reading bool) bool {
		if reading && len(outputs[fd]) != 0 || !reading && len(inputs[fd]) != 0 {
			failStage(fmt.Errorf("file mode mismatch on fd %d", fd))
			return true
		}
		return false
	}
redirects:
	for _, r := range c.redirects {
		flags := os.O_RDONLY
		switch r.op {
		case syntax.DplOut, syntax.DplIn:
			if r.closing() {
				files[r.fd] = nil
				closedMulti[r.fd] = len(inputs[r.fd]) > 1
				inputs[r.fd], outputs[r.fd] = nil, nil
				if r.name != "" && c.bindFD && r.fd >= 10 {
					// A previous duplication can still refer to the old handle.
					if old := m.descriptors[r.fd]; old != nil {
						*handles = append(*handles, old)
					}
					m.descriptors[r.fd] = nil
				}
				continue
			}
			n, e := strconv.Atoi(r.value)
			if e == nil && n >= 0 && (n >= len(files) || files[n] == nil) {
				// A failed duplication belongs to this stage. In scripts
				// other stages can still run and observe EOF or SIGPIPE.
				err := fmt.Errorf("%d: bad file descriptor", n)
				if m.tty {
					m.fail(err)
					return 1
				}
				failStage(err)
				break redirects
			}
			if e != nil || n < 0 {
				m.fail(errors.New("use 2>&1 or 1>&2"))
				return 2
			}
			if mismatch(r.fd, r.op == syntax.DplIn) {
				break redirects
			}
			if r.op == syntax.DplIn && n == r.fd && len(inputs[n]) > 0 {
				continue
			}
			if err := flush(n); err != nil {
				m.fail(err)
				return 1
			}
			if r.op == syntax.DplOut {
				output(r.fd, files[n])
			} else {
				input(r.fd, files[n])
			}
			if r.name != "" && c.bindFD {
				if err := m.bindDescriptor(r, files[r.fd]); err != nil {
					failStage(err)
					break redirects
				}
			}
			continue
		case syntax.RdrInOut:
			flags = os.O_RDWR | os.O_CREATE
		case syntax.RdrOut, syntax.ClbOut, syntax.RdrAll:
			flags = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
		case syntax.AppOut, syntax.AppAll:
			flags = os.O_WRONLY | os.O_CREATE | os.O_APPEND
		}
		var f *os.File
		var e error
		if r.op == syntax.Hdoc || r.op == syntax.DashHdoc || r.op == syntax.WordHdoc {
			if child != nil {
				f, e = child.document(r.value)
			} else {
				f, e = heredocInput(dir, r.value)
			}
		} else {
			if m.extra.noClobber && r.op != syntax.ClbOut && flags&os.O_TRUNC != 0 {
				f, e = createOutput(r.value)
			} else {
				if m.extra.noClobber && flags&os.O_APPEND != 0 {
					flags &^= os.O_CREATE
				}
				f, e = os.OpenFile(r.value, flags, 0666)
			}
		}
		if e != nil {
			var pathErr *os.PathError
			if script && errors.As(e, &pathErr) && pathErr.Op == "open" {
				failStage(fmt.Errorf("%v: %s", pathErr.Err, pathErr.Path))
				break redirects
			}
			m.fail(e)
			return 1
		}
		*handles = append(*handles, f)
		if mismatch(r.fd, flags&os.O_WRONLY == 0) {
			break redirects
		}
		switch r.op {
		case syntax.RdrOut, syntax.ClbOut, syntax.AppOut:
			output(r.fd, f)
		case syntax.RdrAll, syntax.AppAll:
			output(1, f)
			output(2, f)
		default:
			if closedMulti[r.fd] {
				failStage(fmt.Errorf("multio failed for fd %d: bad file descriptor", r.fd))
				break redirects
			}
			input(r.fd, f)
		}
		if r.name != "" && c.bindFD {
			if err := m.bindDescriptor(r, f); err != nil {
				failStage(err)
				break redirects
			}
		}
	}
	if failed {
		if script && child == nil {
			return redirectStageFailed
		}
		return 1
	}
	for fd := range files {
		if err := flush(fd); err != nil {
			m.fail(err)
			return 1
		}
	}

	return 0
}

// Each copier owns independent handles. The parent's originals must close
// before the foreground job waits for EOF, even for an inline reader.
func joinRedirects(group []*os.File, reading bool, child *redirectChild) (*os.File, <-chan error, error) {
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	if child != nil {
		return child.join(group, reading, reader, writer)
	}
	var files []*os.File
	for _, f := range group {
		local, err := copyDescriptor(f)
		if err != nil {
			reader.Close()
			writer.Close()
			for _, owned := range files {
				owned.Close()
			}
			return nil, nil, err
		}
		files = append(files, local)
	}
	done := make(chan error, 1)
	if reading {
		go func() { done <- copyInputs(files, writer) }()
		return reader, done, nil
	}
	go func() { done <- copyOutputs(reader, files) }()
	return writer, done, nil
}

func copyInputs(inputs []*os.File, dst *os.File) error {
	defer dst.Close()
	defer func() {
		for _, f := range inputs {
			f.Close()
		}
	}()
	buf := make([]byte, 32*1024)
	for _, src := range inputs {
		// Watch both ends: a reader may exit without reading while the
		// producer is idle. No need to wait for its next write to stop.
		poll := []unix.PollFd{{Fd: int32(src.Fd()), Events: unix.POLLIN}, {Fd: int32(dst.Fd()), Events: unix.POLLERR | unix.POLLHUP}}
		for {
			if _, err := unix.Poll(poll, -1); err == syscall.EINTR {
				continue
			} else if err != nil {
				return err
			}
			if poll[1].Revents&(unix.POLLERR|unix.POLLHUP) != 0 {
				return nil
			}
			n, err := src.Read(buf)
			if n > 0 {
				if _, e := dst.Write(buf[:n]); errors.Is(e, syscall.EPIPE) {
					return nil
				} else if e != nil {
					return e
				}
			}
			if err == io.EOF || errors.Is(err, syscall.EISDIR) {
				break
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// Keep draining after file errors so the other files receive all bytes.
// A pipeline consumer exiting early is different: close the input to
// propagate SIGPIPE upstream, even for an unbounded producer.
func copyOutputs(src *os.File, outputs []*os.File) (first error) {
	defer src.Close()
	buf := make([]byte, 32*1024)
drain:
	for {
		n, readErr := src.Read(buf)
		for i, out := range outputs {
			if out == nil || n == 0 {
				continue
			}
			if _, err := out.Write(buf[:n]); err != nil {
				if errors.Is(err, syscall.EPIPE) {
					break drain
				}
				if first == nil {
					first = err
				}
				out.Close()
				outputs[i] = nil
			}
		}
		if readErr != nil {
			if first == nil && readErr != io.EOF {
				first = readErr
			}
			break
		}
	}
	for _, out := range outputs {
		if out != nil {
			if err := out.Close(); first == nil {
				first = err
			}
		}
	}
	return first
}

func (m *machine) keep(j *job) {
	if j.id == 0 {
		m.next++
		j.id = m.next
		m.jobs[j.id] = j
	}
	j.print()
}
func (j *job) print() {
	state := "running"
	if j.stopped {
		state = "stopped"
	}
	if len(j.pending) == 0 {
		state = "done"
	}
	fmt.Fprintf(os.Stderr, "[%d] %s %s\n", j.id, state, j.desc)
}
func (j *job) wait(block bool) error {
	for len(j.pending) > 0 {
		target, opts := -j.group, syscall.WUNTRACED
		if !block {
			opts |= syscall.WNOHANG
		}
		if j.group == 0 {
			for pid := range j.pending {
				target = pid
				break
			}
			opts = 0
		}
		var status syscall.WaitStatus
		pid, e := syscall.Wait4(target, &status, opts, nil)
		if e == syscall.EINTR {
			continue
		}
		if e != nil {
			return e
		}
		if pid == 0 {
			return nil
		}
		j.recordStage(pid, status)
		if status.Stopped() {
			j.stopped = true
			return nil
		}
		code := status.ExitStatus()
		if status.Signaled() {
			code = 128 + int(status.Signal())
			if status.Signal() == syscall.SIGINT || status.Signal() == syscall.SIGQUIT {
				j.interruptCode = code
			}
		}
		j.codes[j.pending[pid]] = code
		delete(j.pending, pid)
	}
	j.scratch.Finish()
	j.scratch = nil
	return nil
}
func (m *machine) foreground(j *job) int {
	if err := j.wait(true); err != nil {
		m.fail(err)
		return 1
	}
	m.interrupted = m.interrupted || j.stopped || j.interruptCode != 0
	if j.stopped {
		m.keep(j)
		return 128 + int(syscall.SIGTSTP)
	}
	delete(m.jobs, j.id)
	m.pipe = nil
	for _, c := range j.codes {
		m.pipe = append(m.pipe, strconv.Itoa(c))
	}
	// An interrupted pipeline aborts the enclosing command list even
	// when its last stage exited normally. Retain every stage in PIPESTATUS.
	if j.interruptCode != 0 {
		return j.interruptCode
	}
	if j.pipefail {
		for i := len(j.codes) - 1; i >= 0; i-- {
			if j.codes[i] != 0 {
				return j.codes[i]
			}
		}
	} else if j.assignmentStatus != nil {
		return *j.assignmentStatus
	}
	return j.codes[len(j.codes)-1]
}
func (m *machine) reap() {
	for id, j := range m.jobs {
		if err := j.wait(false); err != nil {
			m.fail(err)
			continue
		}
		if len(j.pending) == 0 {
			j.print()
			m.background.remember(childStatus{j.lastPID, j.codes[len(j.codes)-1]})
			delete(m.jobs, id)
		}
	}
}
func (m *machine) jobControl(a []string) error {
	m.reap()
	if len(a) > 2 {
		return errors.New("no such job")
	}
	arg := "%"
	if len(a) == 2 {
		arg = a[1]
		if n, e := strconv.Atoi(arg); e == nil {
			if n <= 0 || arg[0] == '+' {
				return errors.New("no such job")
			}
			arg = "%" + arg
		}
	}
	entry, err := m.jobTable().lookup(arg)
	if err != nil {
		return err
	}
	j := m.jobs[entry.id]
	if j == nil || j.group <= 0 {
		return errors.New("no such job")
	}
	if a[0] == "fg" {
		if err := m.terminal(j.group); err != nil {
			return err
		}
		defer m.reclaim()
	}
	if err := syscall.Kill(-j.group, syscall.SIGCONT); err != nil {
		return err
	}
	j.stopped = false
	for pid, status := range j.stageStatus {
		if status.Stopped() {
			delete(j.stageStatus, pid)
		}
	}
	if a[0] == "fg" {
		m.status = m.foreground(j)
	}
	return nil
}

// A shell-local PATH controls lookup even when it is not exported.
func (m *machine) commandSearchPath() string {
	if m == nil {
		return os.Getenv("PATH")
	}
	path, _ := m.lookupVar("PATH")
	return path
}

// Prefix assignments apply to lookup as well as the child's environment.
// Do not change the process PATH or implicitly trust a relative PATH entry.
func (m *machine) commandPath(c command) (string, error) {
	name := c.argv[0]
	if strings.ContainsRune(name, '/') || name == "" {
		return exec.LookPath(name)
	}
	// Only change lookup. The program still inherits the caller's PATH.
	path := m.commandSearchPath()
	if c.defaultPath {
		path = standardCommandPath
	} else {
		for i := len(c.env) - 1; i >= 0; i-- {
			if value, ok := strings.CutPrefix(c.env[i], "PATH="); ok {
				path = value
				break
			}
		}
	}
	failure := exec.ErrNotFound
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			dir = "."
		}
		candidate := dir + "/" + name
		if _, err := exec.LookPath(candidate); err != nil {
			// A later executable wins over an earlier denied candidate.
			if errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EISDIR) {
				// An unsearchable PATH directory can also return EACCES
				// for a missing name. Only count an actual directory entry.
				if _, statErr := os.Stat(candidate); statErr == nil {
					failure = os.ErrPermission
				}
			}
			continue
		}
		if !filepath.IsAbs(candidate) {
			return "", &exec.Error{Name: name, Err: exec.ErrDot}
		}
		return candidate, nil
	}
	return "", &exec.Error{Name: name, Err: failure}
}

func (m *machine) runRedirected(c command, fds [descriptorLimit]*os.File) error {
	if c.readFiles != nil {
		*c.readFiles = fds
	} else {
		// A nested exec may close or replace a temporary descriptor.
		// Keep the caller's handles and sibling duplicates independent.
		var scoped [descriptorLimit]bool
		for _, r := range c.redirects {
			fd := r.fd
			if r.name != "" && fd >= 10 || fd < 3 || scoped[fd] {
				continue
			}
			scoped[fd] = true
			var local *os.File
			if f := fds[fd]; f != nil {
				var err error
				local, err = copyDescriptor(f)
				if err != nil {
					return err
				}
			}
			previous := m.descriptors[fd]
			m.descriptors[fd] = local
			defer func() {
				if f := m.descriptors[fd]; f != nil {
					f.Close()
				}
				m.descriptors[fd] = previous
			}()
		}
	}
	// Only restore streams overridden by this command. A function
	// can persist an unrelated stream across its return.
	targets := redirectTargets(c.redirects)
	for fd, slot := range standardStreams() {
		if !targets[fd] && *slot == fds[fd] {
			continue
		}
		if fd == 1 {
			failed := m.stdoutFailed
			m.stdoutFailed = false
			defer func() { m.stdoutFailed = failed }()
		}
		previous, owned := *slot, m.descriptors[fd]
		*slot, m.descriptors[fd] = fds[fd], nil
		defer func() {
			if f := m.descriptors[fd]; f != nil {
				f.Close()
			}
			*slot, m.descriptors[fd] = previous, owned
		}()
	}
	c.inline()
	return nil
}

// A private export remains in the process environment even when a
// called function sees a different shell parameter. Native stages
// receive the visible parameter state separately.
func (m *machine) commandEnvironment(c *command) []string {
	env := os.Environ()
	if m.frame == nil || slices.ContainsFunc(c.env, func(pair string) bool { return strings.HasPrefix(pair, shellVarsKey+"=") }) {
		return env
	}
	apply := func(f *callFrame) {
		for k, inner := range f.hidden {
			if m.hiddenPrivate(k) != f {
				continue
			}
			outer := f.locals[k].state
			if outer.exported {
				if v, ok := os.LookupEnv(k); !ok || v != outer.environment {
					continue
				}
				env = slices.DeleteFunc(env, func(pair string) bool { return strings.HasPrefix(pair, k+"=") })
			}
			if inner.state.exported {
				env = append(env, k+"="+inner.state.environment)
			}
		}
	}
	for f := m.frame.parent; f != nil; f = f.parent {
		apply(f)
	}
	if f := m.inheritedPrivate; f != nil {
		apply(f)
	}
	return env
}

// suspend stops only the invoking shell. A script can share its process
// group with an unrelated caller, so never signal the process group.
func (m *machine) suspend(args []string) error {
	force := false
	for i, arg := range args {
		if arg == "-" || arg == "--" {
			if i+1 != len(args) {
				return errors.New("too many arguments")
			}
			break
		}
		flags, ok := strings.CutPrefix(arg, "-")
		if !ok || startsWithDigit(flags) {
			return errors.New("too many arguments")
		}
		for _, flag := range strings.TrimPrefix(flags, "-") {
			if flag != 'f' {
				return fmt.Errorf("bad option: -%c", flag)
			}
			force = true
		}
	}
	if m.extra.login && !force {
		return errors.New("can't suspend login shell")
	}
	if m.handleTSTP() {
		return nil
	}
	return stopShell()
}
