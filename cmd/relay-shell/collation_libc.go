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
	"encoding/binary"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"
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
		if err == syscall.EINVAL && rankLocaleFields(loc, fields) {
			return
		}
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

// Darwin can reject a transform for valid text (e.g. Å in en_US.UTF-8)
// even though strcoll_l can compare it. Assign all keys by rank so ties
// survive and no transformed keys get mixed with direct comparisons.
func rankLocaleFields(loc C.locale_t, fields []sortField) bool {
	remaining := 32 << 20
	for _, f := range fields {
		remaining -= len(f.key) + 1
		if remaining < 0 || !utf8.ValidString(f.key) || strings.IndexByte(f.key, 0) >= 0 {
			return false
		}
	}
	type entry struct {
		index int
		text  *C.char
	}
	items := make([]entry, len(fields))
	for i, f := range fields {
		items[i] = entry{i, C.CString(f.key)}
	}
	defer func() {
		for _, item := range items {
			C.free(unsafe.Pointer(item.text))
		}
	}()
	compare := func(a, b entry) int { return int(C.strcoll_l(a.text, b.text, loc)) }
	slices.SortFunc(items, compare)
	var key string
	for i, item := range items {
		if i == 0 || compare(items[i-1], item) != 0 {
			key = string(binary.BigEndian.AppendUint32(nil, uint32(i)))
		}
		fields[item.index].order = key
	}
	return true
}
