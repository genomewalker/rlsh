//go:build cgo && (darwin || linux)

package main

/*
#define _GNU_SOURCE
#include <locale.h>
#include <stdlib.h>
#include <string.h>
#ifdef __APPLE__
#include <xlocale.h>
#endif
*/
import "C"

import (
	"strings"
	"unsafe"
)

// Precompute one key per word. Never change the process locale: multiple
// expansions may run concurrently under different shell assignments.
func collateFields(name string, fields []sortField) {
	if len(name) > 128 || strings.Trim(name, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-.@") != "" {
		return
	}
	localeName := C.CString(name)
	defer C.free(unsafe.Pointer(localeName))
	loc := C.newlocale(C.LC_COLLATE_MASK|C.LC_CTYPE_MASK, localeName, nil)
	if loc == nil {
		return
	}
	defer C.freelocale(loc)

	// Bound auxiliary storage. On an unsupported input, revert the entire
	// sort to byte order so comparisons still have a consistent ordering.
	remaining := 32 << 20
	buf := make([]byte, 256)
	for i, f := range fields {
		if strings.IndexByte(f.key, 0) >= 0 || len(f.key) > remaining {
			break
		}
		s := C.CString(f.key)
		n, err := C.strxfrm_l((*C.char)(unsafe.Pointer(&buf[0])), s, C.size_t(len(buf)), loc)
		if err == nil && n >= C.size_t(len(buf)) && n <= C.size_t(remaining) {
			buf = make([]byte, int(n)+1)
			n, err = C.strxfrm_l((*C.char)(unsafe.Pointer(&buf[0])), s, C.size_t(len(buf)), loc)
		}
		C.free(unsafe.Pointer(s))
		if err != nil || n >= C.size_t(len(buf)) || n > C.size_t(remaining) {
			break
		}
		fields[i].order = string(buf[:n])
		remaining -= int(n)
		if i == len(fields)-1 {
			return
		}
	}
	for i := range fields {
		fields[i].order = fields[i].key
	}
}
