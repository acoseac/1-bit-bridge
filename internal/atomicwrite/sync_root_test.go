package atomicwrite

import (
	"errors"
	"io/fs"
	"os"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// TestARootsSyncNamesTheDirectoryAsItWasGiven: both failures of the sync of a
// directory fsutil.OpenRoot opened name it as its caller spelled it, as the sync by
// path does (syncDirAt), though the root's own name is dir/. on unix: its open's,
// here of a root that is closed, and its barrier's.
func TestARootsSyncNamesTheDirectoryAsItWasGiven(t *testing.T) {
	dir, refused := t.TempDir(), errors.New("the directory would not sync")
	for _, tc := range []struct {
		op     string // the step that fails
		closed bool
		why    error
	}{
		{"open", true, os.ErrClosed},
		{"sync", false, refused},
	} {
		r, err := fsutil.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = r.Close() })
		if tc.closed {
			_ = r.Close()
		}
		err = syncRoot(r, func(*os.File) error { return refused })
		want := (&fs.PathError{Op: tc.op, Path: dir, Err: tc.why}).Error()
		if err == nil || err.Error() != want || !errors.Is(err, tc.why) || errors.Is(err, ErrBarrierFailed) == tc.closed {
			t.Errorf("syncRoot = %v, want %s, marked ErrBarrierFailed: %v", err, want, !tc.closed)
		}
	}
}
