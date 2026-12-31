//go:build linux || openbsd || dragonfly

package main

import "syscall"

func globTimes(st *syscall.Stat_t) (access, change syscall.Timespec) {
	return st.Atim, st.Ctim
}
