//go:build unix

package backup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/fsutil/fsutiltest"
)

// TestAPromotionWaitsOnNoNamedPipeInItsDirectorysPlace: the data directory's
// path led to a directory when the restore sampled it, and leads to none by the
// promotion. The promotion refuses at once, a named pipe there included, which a
// plain open waits on until something writes to it, the restore's locks held;
// and its words are the same whatever is there: the path as it was given, the
// cause, and the staged copy's name.
func TestAPromotionWaitsOnNoNamedPipeInItsDirectorysPlace(t *testing.T) {
	for _, tc := range []struct {
		name string
		put  func(t *testing.T, path string)
		why  error
	}{
		{"a named pipe", func(t *testing.T, path string) { fsutiltest.MakeFIFO(t, path) }, syscall.ENOTDIR},
		{"a link to a named pipe", func(t *testing.T, path string) {
			fsutiltest.MakeFIFO(t, path+".pipe")
			if err := os.Symlink(path+".pipe", path); err != nil {
				t.Fatal(err)
			}
		}, syscall.ENOTDIR},
		{"a file", func(t *testing.T, path string) {
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}, syscall.ENOTDIR},
		{"nothing", func(*testing.T, string) {}, syscall.ENOENT},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "data")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			id, err := fsutil.DirIdentity(dir)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(dir); err != nil {
				t.Fatal(err)
			}
			tc.put(t, dir)
			done := make(chan struct{})
			go func() {
				defer close(done)
				err = promoteDatabase(map[string]string{ManifestDBFileName: filepath.Join(dir, ".bridge-bak-1")},
					filepath.Join(dir, ManifestDBFileName), Targets{DataDir: dir, DataDirID: id}, RestoreOptions{})
			}()
			fsutiltest.AwaitPastFIFOs(t, "the promotion", 10*time.Second, done, dir)
			const what = "the data directory's path could not be looked at"
			want := fmt.Sprintf("open %s: %v; the staged copy of the snapshot's database, .bridge-bak-1, stays where it was made", dir, tc.why)
			if step := (*promotionStep)(nil); !errors.As(err, &step) || step.what != what || err.Error() != want {
				t.Errorf("the promotion = %v; want it refused, since %s, as\n%s", err, what, want)
			}
		})
	}
}
