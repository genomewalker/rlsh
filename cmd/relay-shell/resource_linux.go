package main

import "golang.org/x/sys/unix"

var platformResources = []resource{
	{unix.RLIMIT_RSS, 'm', "resident", "resident set size (kbytes)", 1024},
	{unix.RLIMIT_LOCKS, 'x', "locks", "file locks", 1},
	{unix.RLIMIT_SIGPENDING, 'i', "sigpending", "pending signals", 1},
	{unix.RLIMIT_MSGQUEUE, 'q', "msgqueue", "bytes in POSIX msg queues", 1},
	{unix.RLIMIT_NICE, 'e', "nice", "max nice", 1},
	{unix.RLIMIT_RTPRIO, 'r', "rtpriority", "max rt priority", 1},
	{unix.RLIMIT_RTTIME, 'R', "rttime", "cpu time (microseconds)", 1},
}
