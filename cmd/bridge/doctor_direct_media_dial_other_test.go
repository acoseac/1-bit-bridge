//go:build !windows

package main

import "syscall"

// dialResourceFailures are the failures a dial of the metrics socket meets
// for want of a resource of this process or its host off Windows, as the
// kernel answers socket(2) and connect(2) on a Unix socket, each with what
// the doctor's note says the dial lacked.
var dialResourceFailures = []dialFailure{
	{"too many open files in the process", "socket", syscall.EMFILE, "file descriptors"},
	{"too many open files in the system", "socket", syscall.ENFILE, "file descriptors"},
	{"no buffer space", "socket", syscall.ENOBUFS, "memory or buffer space"},
	{"no memory for the socket", "socket", syscall.ENOMEM, "memory or buffer space"},
	{"no memory for the peer's socket", "connect", syscall.ENOMEM, "memory or buffer space"},
}
