//go:build unix

package backup_test

import (
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/backup"
	"github.com/acoseac/1-bit-bridge/internal/fsutil/fsutiltest"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// TestTheCheckAfterTheSettleWaitsOnNoNamedPipe: a named pipe at -journal once
// the settle's connection has closed refuses the restore as a file that is not
// a regular file, nothing renamed, the check after the settle waiting on no
// writer to open it.
func TestTheCheckAfterTheSettleWaitsOnNoNamedPipe(t *testing.T) {
	f := newSettleFix(t, cleanTarget)
	fifo := f.db + "-journal"
	renames := countRenames(t, f.db, false)
	var ran atomic.Bool
	made := make(chan error, 1)
	t.Cleanup(manifest.SetSettleHooksForTest(manifest.SettleHooks{BeforeCheck: func(string) {
		ran.Store(true)
		made <- syscall.Mkfifo(fifo, 0o600)
	}}))
	var err error
	done := make(chan struct{})
	go func() {
		defer close(done)
		err = backup.RestoreWithOptions(f.snap, backup.Targets{ManifestDB: f.db}, backup.RestoreOptions{})
	}()
	fsutiltest.AwaitPastFIFOs(t, "the restore", 10*time.Second, done, fifo)
	if !ran.Load() {
		t.Fatalf("the hook after the settle's connection closed never ran; the restore = %v", err)
	}
	if mkErr := <-made; mkErr != nil {
		t.Fatal(mkErr)
	}
	if err == nil || !strings.Contains(err.Error(), backup.ManifestDBFileName+"-journal is not a regular file") || renames.Load() != 0 {
		t.Errorf("the restore = %v, the rename tried %d times; want it refused for a -journal that is not a regular file, "+
			"nothing renamed", err, renames.Load())
	}
}
