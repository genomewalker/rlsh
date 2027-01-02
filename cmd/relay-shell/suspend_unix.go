//go:build cgo && (darwin || linux)

package main

/*
#include <errno.h>
#include <pthread.h>
#include <signal.h>

// The editor catches TSTP. Deliver to this thread before restoring the
// handler, otherwise a concurrent runtime thread may consume the signal
// after we re-arm the editor. Keep the Go thread's signal mask intact.
static int suspend_shell(void) {
 struct sigaction saved, stop = {0};
 sigset_t one, mask;
 stop.sa_handler = SIG_DFL;
 sigemptyset(&stop.sa_mask);
 sigemptyset(&one);
 sigaddset(&one, SIGTSTP);
 if (sigaction(SIGTSTP, &stop, &saved) != 0) return errno;
 int err = pthread_sigmask(SIG_UNBLOCK, &one, &mask);
 if (!err) {
  err = pthread_kill(pthread_self(), SIGTSTP);
  int restore = pthread_sigmask(SIG_SETMASK, &mask, NULL);
  if (!err) err = restore;
 }
 if (sigaction(SIGTSTP, &saved, NULL) != 0 && !err) err = errno;
 return err;
}
*/
import "C"

import "syscall"

func stopShell() error {
	if err := C.suspend_shell(); err != 0 {
		return syscall.Errno(err)
	}
	return nil
}
