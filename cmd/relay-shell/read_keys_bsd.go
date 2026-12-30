//go:build darwin || freebsd || netbsd || openbsd || dragonfly

package main

import "golang.org/x/sys/unix"

const getTTYAttrs = unix.TIOCGETA
const setTTYAttrs = unix.TIOCSETA
