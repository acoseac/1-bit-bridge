package backup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"testing/iotest"
)

// TestOnlyAWriteOfTheSnapshotsOwnSaysItsDiskIsFull: one error reads as the
// full disk of the backups where a step in the snapshot's folder met it,
// wrapped or not, and as nothing of the kind where a read of the live file met
// it as it was copied, a file on a volume of its own (one a cloud folder
// fetches as it is read, for one), nor anywhere else; and no other error of a
// step does.
func TestOnlyAWriteOfTheSnapshotsOwnSaysItsDiskIsFull(t *testing.T) {
	step := func(err error) error { return snapshotStep("copy", func() error { return err }) }
	for _, errno := range fullErrnos {
		full := &os.PathError{Op: "write", Path: "tokens.json", Err: errno}
		dst := filepath.Join(t.TempDir(), "tokens.json")
		_, _, read := writeSnapshotFile("copy", dst, iotest.ErrReader(full), 0o600)
		if _, err := os.Lstat(dst); !errors.Is(read, full) || !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%v: a copy whose live file could not be read answered %v and left %v", errno, read, err)
		}
		for _, tc := range []struct {
			name string
			err  error
			want bool
		}{
			{"a step in the snapshot's folder", step(full), true},
			{"that step, wrapped", fmt.Errorf("copy tokens.json: %w", step(full)), true},
			{"a read of the live file", read, false},
			{"anywhere else", full, false},
			{"a step that met another error", step(&os.PathError{Op: "write", Path: "tokens.json", Err: syscall.EIO}), false},
			{"no error", nil, false},
		} {
			if got := DiskFull(tc.err); got != tc.want {
				t.Errorf("%v from %s: DiskFull = %v, want %v", errno, tc.name, got, tc.want)
			}
		}
	}
}
