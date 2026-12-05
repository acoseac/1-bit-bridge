package fsutil

import (
	"errors"
	"io/fs"
	"os"
	"testing"
)

// TestOpenLockFileInAsksAgainWhenItsCreateLosesTheRace: an injected (not
// macOS's) fs.ErrNotExist is asked again, up to lockFileOpenTries.
func TestOpenLockFileInAsksAgainWhenItsCreateLosesTheRace(t *testing.T) {
	for _, c := range []struct {
		fails, calls int
		err          error
	}{{1, 2, fs.ErrNotExist}, {1 << 30, lockFileOpenTries, fs.ErrNotExist}, {1 << 30, 1, fs.ErrPermission}} {
		r, err := os.OpenRoot(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		calls := 0
		restore := SetRootOpenFileForTest(func(r *os.Root, name string, flag int, perm os.FileMode) (*os.File, error) {
			if calls++; calls <= c.fails {
				return nil, &fs.PathError{Op: "openat", Path: name, Err: c.err}
			}
			return r.OpenFile(name, flag, perm)
		})
		f, err := OpenLockFileIn(r, "x.lock")
		restore()
		if f != nil {
			_ = f.Close()
		}
		_ = r.Close()
		if opened := c.fails < c.calls; calls != c.calls || (err == nil) != opened || (err != nil && !errors.Is(err, c.err)) {
			t.Errorf("%d opens answered %v; want %d, opened %v", calls, err, c.calls, opened)
		}
	}
}
