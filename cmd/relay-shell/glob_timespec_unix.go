//go:build darwin || freebsd || netbsd

package main

import "syscall"

func globTimes(st *syscall.Stat_t) (access, change syscall.Timespec) {
	return st.Atimespec, st.Ctimespec
}
