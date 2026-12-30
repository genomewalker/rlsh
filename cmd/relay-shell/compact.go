package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"unicode/utf8"
)

// Keep both ends of a combined log in bounded memory, even for one huge line.
type excerpt struct {
	limit, next int
	total       int64
	head, tail  []byte
}

func (b *excerpt) Write(p []byte) (int, error) {
	n := len(p)
	b.total += int64(n)
	half := b.limit / 2
	if k := min(half-len(b.head), len(p)); k > 0 {
		b.head = append(b.head, p[:k]...)
		p = p[k:]
	}
	size := b.limit - half
	if len(p) >= size {
		b.tail = append(b.tail[:0], p[len(p)-size:]...)
		b.next = 0
	} else {
		if k := min(size-len(b.tail), len(p)); k > 0 {
			b.tail = append(b.tail, p[:k]...)
			p = p[k:]
		}
		if len(p) > 0 {
			k := copy(b.tail[b.next:], p)
			copy(b.tail, p[k:])
			b.next = (b.next + len(p)) % size
		}
	}
	return n, nil
}
func (b *excerpt) result() []byte {
	tail := make([]byte, 0, len(b.tail))
	tail = append(tail, b.tail[b.next:]...)
	tail = append(tail, b.tail[:b.next]...)
	head := b.head
	if b.total <= int64(b.limit) {
		return append(append([]byte(nil), head...), tail...)
	}
	// A cut inside a rune must count all its bytes as omitted.
	start := len(head) - 1
	for start > 0 && !utf8.RuneStart(head[start]) {
		start--
	}
	if !utf8.FullRune(head[start:]) {
		head = head[:start]
	}
	for len(tail) > 0 && !utf8.RuneStart(tail[0]) {
		tail = tail[1:]
	}
	out := append([]byte(nil), head...)
	out = fmt.Appendf(out, "\n... [%d bytes omitted] ...\n", b.total-int64(len(head)+len(tail)))
	return append(out, tail...)
}
func compact(a []string) error {
	b := &excerpt{limit: 4096}
	usage := errors.New("use rlsh cap [-b 64..1048576] [--] PROGRAM [ARG ...]")
	if len(a) > 1 && a[0] == "-b" {
		n, e := strconv.Atoi(a[1])
		if e != nil || n < 64 || n > 1<<20 {
			return usage
		}
		b.limit = n
		a = a[2:]
	}
	if len(a) > 0 && a[0] == "--" {
		a = a[1:]
	}
	if len(a) == 0 {
		return usage
	}
	c := exec.Command(a[0], a[1:]...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, b, b
	err := c.Run()
	_, werr := os.Stdout.Write(b.result())
	var x *exec.ExitError
	if errors.As(err, &x) {
		if s := x.Sys().(syscall.WaitStatus); s.Signaled() {
			return exitStatus(128 + int(s.Signal()))
		}
		return exitStatus(x.ExitCode())
	}
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
		fmt.Fprintln(os.Stderr, clean(err.Error()))
		return exitStatus(127)
	}
	if err != nil {
		return err
	}
	return werr
}
