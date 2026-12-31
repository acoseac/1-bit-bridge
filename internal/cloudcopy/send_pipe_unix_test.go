//go:build unix

package cloudcopy_test

import (
	"os"
	"syscall"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
)

// A plain open of a pipe waits for somebody to write to it, so a run that hangs
// here opened one that way.
func init() {
	homeChanges = append(homeChanges, homeChange{name: "a pipe", want: cloudcopy.OutcomeChanged, replaces: true, do: func(at string) error {
		return firstOf(os.Remove(at), syscall.Mkfifo(at, 0o644))
	}})
}
