package main

import (
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

func terminalPath(f *os.File) string {
	var path [unix.PathMax]byte
	_, _, errno := syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), unix.F_GETPATH, uintptr(unsafe.Pointer(&path[0])))
	if errno != 0 {
		return ""
	}
	return unix.ByteSliceToString(path[:])
}
