//go:build !cgo || (!darwin && !linux)

package main

import (
	"os"
	"syscall"
)

// Without a thread-directed raise and a synchronous signal disposition
// change, SIGTSTP can be consumed by the editor's Go signal handler.
func stopShell() error {
	return syscall.Kill(os.Getpid(), syscall.SIGSTOP)
}
