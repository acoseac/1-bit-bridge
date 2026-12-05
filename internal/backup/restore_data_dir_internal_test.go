package backup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// TestTheLockedSpellingsCheckSaysAReadErrorApartFromAMove (backlog B1167's
// second round): the restore's check of the locked data dir's spelling keeps
// the cause it met (errors.Is) and says a move only where the path led to
// another directory (fsutil.ErrDirReplaced), a read error in words of its own.
// Red at 88e5f933, which said every failure there as a move.
func TestTheLockedSpellingsCheckSaysAReadErrorApartFromAMove(t *testing.T) {
	dir := t.TempDir()
	id, err := fsutil.DirIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	sentinel := errors.New("b1167 locked spelling sentinel")
	dst := Targets{DataDir: dir, DataDirID: id, BridgeYAML: filepath.Join(t.TempDir(), "bridge.yaml")}
	for _, c := range []struct {
		name   string
		answer error
		moved  bool
	}{
		{"a read error", sentinel, false},
		{"another directory", fsutil.ErrDirReplaced, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			prev := dirStillIs
			t.Cleanup(func() { dirStillIs = prev })
			dirStillIs = func(p string, start os.FileInfo) error {
				if p == dir {
					return c.answer
				}
				return prev(p, start)
			}
			err := compareDataDir(dst, []byte("dataDir: "+dir+"\n"))
			if !errors.Is(err, c.answer) || strings.Contains(fmt.Sprint(err), "is no longer the directory") != c.moved {
				t.Errorf("compareDataDir = %v; want %v kept, said as a move: %v", err, c.answer, c.moved)
			}
		})
	}
}
