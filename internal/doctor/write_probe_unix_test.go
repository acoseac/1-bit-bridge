//go:build unix

package doctor

import (
	"os"
	"syscall"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/fsutil/fsutiltest"
)

// TestTheWriteProbesWaitOnNoNamedPipe is the named pipe's case of
// TestTheWriteProbesLeaveWhatStandsInTheDirectory: an open of a pipe for
// writing waits for a reader, which may never come.
func TestTheWriteProbesWaitOnNoNamedPipe(t *testing.T) {
	requireLeftAsItWas(t,
		func(t *testing.T, path, _ string) { fsutiltest.MakeFIFO(t, path) },
		// The reader such an open waits for.
		func(path string) {
			if r, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil {
				_ = r.Close()
			}
		})
}
