//go:build unix

package manifest

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/fsutil/fsutiltest"
)

// TestAJournalSwappedAfterItsLookIsRefused: the -journal of the held directory is
// looked at, and only then opened. What has its name by the open refuses, each in
// words of its own: a named pipe at once, as no regular file, where a plain open
// waits for a writer; a link to another file of the directory, a link to the file
// looked at, which has another name by then, and another file, as a change; and a
// name that is gone with the open's cause, never as a -journal not there. Every
// file here begins with a zero byte, which the check of a file's bytes passes, as
// the row that swaps nothing shows.
func TestAJournalSwappedAfterItsLookIsRefused(t *testing.T) {
	const name = "bridge.db-journal"
	const changed = name + " changed while it was checked after the settle"
	for _, tc := range []struct {
		what string
		swap func(journal, other, moved string) error
		says string
		want error // the cause kept, nil where the words are all there is
	}{
		{"as it was", func(_, _, _ string) error { return nil }, "<nil>", nil},
		{"a named pipe", func(journal, _, _ string) error {
			return errors.Join(os.Remove(journal), syscall.Mkfifo(journal, 0o600))
		}, fmt.Sprintf("%s is not a regular file after the settle: openat %[1]s: %v", name, fsutil.ErrLockFileNotAFile), fsutil.ErrLockFileNotAFile},
		{"a link to another file", func(journal, other, _ string) error {
			return errors.Join(os.Remove(journal), os.Symlink(filepath.Base(other), journal))
		}, changed, nil},
		{"a link to the file looked at", func(journal, _, moved string) error {
			return errors.Join(os.Rename(journal, moved), os.Symlink(filepath.Base(moved), journal))
		}, changed, nil},
		{"another file", func(journal, other, _ string) error { return os.Rename(other, journal) }, changed, nil},
		{"nothing", func(journal, _, _ string) error { return os.Remove(journal) },
			fmt.Sprintf("open %s after the settle: openat %[1]s: %v", name, syscall.ENOENT), fs.ErrNotExist},
	} {
		t.Run(tc.what, func(t *testing.T) {
			dir := t.TempDir()
			journal, other := filepath.Join(dir, name), filepath.Join(dir, "other")
			// Both at once, so that other's inode is not one journal's end freed.
			if err := errors.Join(os.WriteFile(journal, []byte{0}, 0o600), os.WriteFile(other, []byte{0}, 0o600)); err != nil {
				t.Fatal(err)
			}
			root, err := fsutil.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = root.Close() })
			swapped := errors.New("the swap never ran")
			within(t, "SettledIn", fsutiltest.ServeBound, []string{journal}, func() {
				err = settledIn(root, "bridge.db", func() { swapped = tc.swap(journal, other, filepath.Join(dir, "moved")) })
			})
			if swapped != nil {
				t.Fatalf("the swap: %v", swapped)
			}
			if got := fmt.Sprint(err); got != tc.says || tc.want != nil && !errors.Is(err, tc.want) {
				t.Errorf("SettledIn = %s\nwant %s\nand its cause kept: %v", got, tc.says, tc.want)
			}
		})
	}
}
