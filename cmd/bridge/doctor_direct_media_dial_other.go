//go:build !windows

package main

import (
	"errors"
	"syscall"
)

// dialLacked is what a dial of the metrics socket that failed with err
// lacked in this process or its host, as the kernel answers socket(2) and
// connect(2) on a Unix socket: file descriptors (EMFILE, ENFILE) or memory
// or buffer space (ENOMEM, ENOBUFS); "" for any other failure.
func dialLacked(err error) string {
	switch {
	case errors.Is(err, syscall.EMFILE), errors.Is(err, syscall.ENFILE):
		return "file descriptors"
	case errors.Is(err, syscall.ENOMEM), errors.Is(err, syscall.ENOBUFS):
		return "memory or buffer space"
	}
	return ""
}
