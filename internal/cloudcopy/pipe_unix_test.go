//go:build unix

package cloudcopy

import (
	"path/filepath"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/fsutil/fsutiltest"
)

// TestAPipeInTheFilesPlaceHoldsUpNoStart: a bridge reads the file as it starts,
// and a plain open of a named pipe waits there for a writer.
func TestAPipeInTheFilesPlaceHoldsUpNoStart(t *testing.T) {
	r := NewRig(t)
	pipe := filepath.Join(r.Dir, FileName)
	fsutiltest.MakeFIFO(t, pipe)
	started := make(chan struct{})
	go func() {
		defer close(started)
		r.Start()
	}()
	if fsutiltest.AwaitPastFIFOs(t, "the job's start", fsutiltest.ServeBound, started, pipe) {
		r.off(t, reasonFileUnreadable)
	}
}
