//go:build !windows

package upload

import "syscall"

// fullErrnos are what a write answers where its disk, or its user's share of it, is
// full.
var fullErrnos = []error{syscall.ENOSPC, syscall.EDQUOT}
