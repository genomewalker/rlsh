//go:build !darwin

package main

import (
	"os"
	"strconv"
)

func terminalPath(f *os.File) string {
	path, _ := os.Readlink("/proc/self/fd/" + strconv.Itoa(int(f.Fd())))
	return path
}
