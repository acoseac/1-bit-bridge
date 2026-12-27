//go:build !windows

package updater

import (
	"context"
	"path/filepath"
	"testing"
)

// TestSwapPendingFromAnInstallUntilItsRollbackLands: the launcher menu ends on
// SwapPending (backlog B1869), so it says yes in the process whose install
// swapped the binary until a rollback has put the previous one back: a rollback
// that left no binary at its path changes nothing. It says no of an updater
// that swapped nothing, and of none at all.
func TestSwapPendingFromAnInstallUntilItsRollbackLands(t *testing.T) {
	var none *Updater
	if New(Options{}).SwapPending() || none.SwapPending() {
		t.Error("a swap is pending where nothing was installed")
	}
	for _, tc := range []struct {
		name string
		// restore stands in for the put-back; nil makes it as production does.
		restore func(dst, backupExt string) error
		lands   bool
	}{
		{name: "a rollback that lands", lands: true},
		{name: "a rollback that leaves no binary", restore: func(string, string) error { return ErrBinaryMissing }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			livePath, upd, err := newInstallFixture(t, "0.2.0").install(t, "0.1.0")
			if err != nil {
				t.Fatalf("Install: %v", err)
			}
			if !upd.SwapPending() {
				t.Error("no swap is pending once an install swapped the binary")
			}
			err = upd.Rollback(context.Background(), InstallOptions{
				DataDir: filepath.Dir(livePath), BinaryPath: livePath, Force: true, RestoreBackup: tc.restore,
			})
			if (err == nil) != tc.lands {
				t.Fatalf("Rollback: %v, want it to land: %t", err, tc.lands)
			}
			if got := upd.SwapPending(); got == tc.lands {
				t.Errorf("SwapPending = %t after the rollback, want %t", got, !tc.lands)
			}
		})
	}
}
