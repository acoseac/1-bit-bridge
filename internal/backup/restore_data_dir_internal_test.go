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

// TestTheLockedSpellingsCheckSaysAReadErrorApartFromAMove (B1167): its cause
// kept, a move said for fsutil.ErrDirReplaced alone. Red at 88e5f933.
func TestTheLockedSpellingsCheckSaysAReadErrorApartFromAMove(t *testing.T) {
	dir := t.TempDir()
	id, err := fsutil.DirIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	prev := dirStillIs
	t.Cleanup(func() { dirStillIs = prev })
	for answer, moved := range map[error]bool{errors.New("b1167 locked spelling sentinel"): false, fsutil.ErrDirReplaced: true} {
		dirStillIs = func(p string, start os.FileInfo) error {
			if p == dir {
				return answer
			}
			return prev(p, start)
		}
		err := compareDataDir(Targets{DataDir: dir, DataDirID: id, BridgeYAML: filepath.Join(dir, "bridge.yaml")}, []byte("dataDir: "+dir+"\n"))
		if !errors.Is(err, answer) || strings.Contains(fmt.Sprint(err), "is no longer the directory") != moved {
			t.Errorf("compareDataDir = %v; want %v kept, said as a move %v", err, answer, moved)
		}
	}
}
