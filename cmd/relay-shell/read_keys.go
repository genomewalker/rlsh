package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// Read just enough bytes for each character. A buffered reader could take
// part of the next command's input from a shared descriptor.
func keyRecord(in io.Reader, count int, byteMode bool) (string, int, error) {
	var data []byte
	var b [1]byte
	if count == 0 {
		return "", 1, nil
	}
	for ; count > 0; count-- {
		start := len(data)
		for {
			_, err := io.ReadFull(in, b[:])
			if err == io.EOF {
				return string(data), 1, nil
			}
			if err != nil {
				return "", 1, err
			}
			data = append(data, b[0])
			if byteMode || utf8.FullRune(data[start:]) {
				break
			}
		}
	}
	return string(data), 0, nil
}

func (m *machine) readKeys(input *os.File, o readOptions, name string, byteMode bool) error {
	var value string
	var status int
	var err error
	if o.explicitFD {
		value, status, err = keyRecord(input, o.count, byteMode)
	} else {
		value, status, err = terminalKeys(o, byteMode, m.signals)
	}
	if err != nil {
		var sig keyInterrupt
		if errors.As(err, &sig) {
			m.interrupted = true
			m.status, m.pipe = 128+int(sig), nil
			m.jump = loopJump{}
			if sig == keyInterrupt(syscall.SIGTERM) || sig == keyInterrupt(syscall.SIGHUP) {
				// Forward termination once terminalKeys has restored the tty.
				syscall.Kill(os.Getpid(), syscall.Signal(sig))
			}
			return nil
		}
		return err
	}
	m.status = status
	if o.echo {
		if _, err := fmt.Fprint(os.Stdout, value); err != nil {
			return err
		}
		if o.echoOnly {
			return nil
		}
	}
	return m.assign(name, value, m.types[name])
}

type keyInterrupt syscall.Signal

func (s keyInterrupt) Error() string { return syscall.Signal(s).String() }

type terminalInput struct {
	file                 *os.File
	signals, interactive <-chan os.Signal
}

func (in terminalInput) Read(p []byte) (int, error) {
	// Poll only while waiting for the keyboard. os.File.Read alone can
	// restart after Ctrl-C and leave the terminal stuck in noncanonical mode.
	fd := int(in.file.Fd())
	for {
		select {
		case s := <-in.interactive:
			return 0, keyInterrupt(s.(syscall.Signal))
		case s := <-in.signals:
			return 0, keyInterrupt(s.(syscall.Signal))
		default:
		}
		n, err := unix.Read(fd, p)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return 0, err
		}
		if n > 0 {
			return n, nil
		}
		// A timeout and a hangup can both return zero.
		if _, err := unix.IoctlGetInt(fd, unix.TIOCGPGRP); err != nil {
			return 0, err
		}
	}
}

func terminalKeys(o readOptions, byteMode bool, interactive <-chan os.Signal) (value string, status int, err error) {
	tty, err := os.OpenFile("/dev/tty", os.O_RDONLY|syscall.O_NOCTTY, 0)
	if err != nil {
		return "", 1, fmt.Errorf("not interactive and can't open terminal")
	}
	defer tty.Close()
	fd := int(tty.Fd())
	saved, err := unix.IoctlGetTermios(fd, getTTYAttrs)
	if err != nil {
		return "", 1, err
	}
	group, err := unix.IoctlGetInt(fd, unix.TIOCGPGRP)
	if err != nil {
		return "", 1, err
	}
	if group != syscall.Getpgrp() {
		return "", 1, fmt.Errorf("read: terminal is not in the foreground")
	}
	signals := make(chan os.Signal, 1)
	// Register each signal only once. A duplicate interrupt would cancel
	// the next command when the interactive loop checks its queue.
	signal.Notify(signals, syscall.SIGHUP, syscall.SIGTERM)
	if interactive == nil {
		signal.Notify(signals, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGTSTP)
	}
	defer signal.Stop(signals)
	mode := *saved
	mode.Lflag &^= unix.ICANON
	if o.silent {
		mode.Lflag &^= unix.ECHO | unix.ECHONL
	}
	mode.Cc[unix.VMIN], mode.Cc[unix.VTIME] = 0, 1
	if err = unix.IoctlSetTermios(fd, setTTYAttrs, &mode); err != nil {
		return "", 1, err
	}
	defer func() {
		if restore := unix.IoctlSetTermios(fd, setTTYAttrs, saved); restore != nil {
			err = fmt.Errorf("read: restore terminal: %w", restore)
		}
	}()
	return keyRecord(terminalInput{tty, signals, interactive}, o.count, byteMode)
}
