//go:build cgo && (darwin || linux)

package main

/*
#define _GNU_SOURCE
#include <utmpx.h>
#include <string.h>
static long long login_time(struct utmpx *u) { return u->ut_tv.tv_sec; }
*/
import "C"

import (
	"sync"
	"time"
	"unsafe"
)

// getutxent uses a process-wide cursor and returns borrowed, fixed-width
// fields. Copy each record, including fields without a terminating NUL.
var loginMu sync.Mutex

func currentLogins() ([]loginRecord, error) {
	loginMu.Lock()
	defer loginMu.Unlock()
	C.setutxent()
	defer C.endutxent()
	field := func(p unsafe.Pointer, n uintptr) string {
		c := (*C.char)(p)
		return C.GoStringN(c, C.int(C.strnlen(c, C.size_t(n))))
	}
	var rows []loginRecord
	for u := C.getutxent(); u != nil; u = C.getutxent() {
		if u.ut_type != C.USER_PROCESS || u.ut_user[0] == 0 {
			continue
		}
		rows = append(rows, loginRecord{
			field(unsafe.Pointer(&u.ut_user[0]), unsafe.Sizeof(u.ut_user)),
			field(unsafe.Pointer(&u.ut_line[0]), unsafe.Sizeof(u.ut_line)),
			field(unsafe.Pointer(&u.ut_host[0]), unsafe.Sizeof(u.ut_host)),
			time.Unix(int64(C.login_time(u)), 0),
		})
	}
	return rows, nil
}
