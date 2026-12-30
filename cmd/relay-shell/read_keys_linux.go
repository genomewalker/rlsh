//go:build linux

package main

import "golang.org/x/sys/unix"

const getTTYAttrs = unix.TCGETS
const setTTYAttrs = unix.TCSETS
