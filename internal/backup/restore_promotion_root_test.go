package backup_test

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/backup"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// rootSteps are the points of a restore a case acts at, in the order they
// come: before the first write, before the database's copy, at the settle's
// open, once the settle's last look has its answer, at the directory's sync,
// once the database is in place, and before the new epoch is written.
var rootSteps = []string{"writes", "copy", "open", "look", "sync", "copied", "epoch"}

// rootRestore is a settleFix, its snapshot moved out of it, restored by a
// caller that names the data directory, D1, by path and by the identity it
// sampled there. Where a case needs another directory, D2, path is a link to
// D1 that lead repoints, and d2Was is D2's files as they were. at is what a
// case does at a step, and ran each step as it came.
type rootRestore struct {
	*settleFix
	path, d2 string
	d2Was    map[string]string
	at       map[string]func()
	ran      []string
}

// newRootRestore has d1 put the database in place in D1 and, where it is not
// nil, d2 the one in D2.
func newRootRestore(t *testing.T, d1, d2 func(t *testing.T, scratch, target string)) *rootRestore {
	t.Helper()
	t.Setenv("BRIDGE_DATA_DIR", "")
	r := &rootRestore{settleFix: newSettleFix(t, d1), at: map[string]func(){}}
	r.path = r.dir
	backups := filepath.Join(t.TempDir(), backup.BackupsDirName)
	if err := os.Rename(filepath.Dir(r.snap), backups); err != nil {
		t.Fatal(err)
	}
	r.snap = filepath.Join(backups, filepath.Base(r.snap))
	if d2 != nil {
		r.d2, r.path = newSettleFix(t, d2).dir, filepath.Join(t.TempDir(), "data")
		r.d2Was = treeState(t, r.d2)
		r.lead(t, false)
	}
	return r
}

// lead has path lead to D2, or back to D1: a link made beside it, renamed over
// it.
func (r *rootRestore) lead(t *testing.T, toD2 bool) {
	t.Helper()
	dir := r.dir
	if toD2 {
		dir = r.d2
	}
	if err := errors.Join(os.Symlink(dir, r.path+".new"), os.Rename(r.path+".new", r.path)); err != nil {
		t.Error(err)
	}
}

// plant puts a file in D2 under the base name of the copy staged in D1.
func (r *rootRestore) plant(t *testing.T) {
	t.Helper()
	staged := stagingFiles(t, r.dir)
	if len(staged) != 1 {
		t.Errorf("D1 holds the staged copies %q; want one", staged)
		return
	}
	if err := os.WriteFile(filepath.Join(r.d2, filepath.Base(staged[0])), []byte("another's"), 0o600); err != nil {
		t.Error(err)
	}
	r.d2Was = treeState(t, r.d2)
}

// run restores the snapshot over the database in path and answers the
// restore's warnings and its error.
func (r *rootRestore) run(t *testing.T) (warns []string, err error) {
	t.Helper()
	id, err := fsutil.DirIdentity(r.path)
	if err != nil {
		t.Fatal(err)
	}
	step := func(name string) {
		if r.ran = append(r.ran, name); r.at[name] != nil {
			r.at[name]()
		}
	}
	t.Cleanup(manifest.SetSettleHooksForTest(manifest.SettleHooks{
		BeforeOpen: func(string) error { step("open"); return nil },
		Stat: func(p string) (fs.FileInfo, error) {
			fi, err := os.Lstat(p)
			step("look")
			return fi, err
		},
	}))
	t.Cleanup(manifest.SetBeforeEpochMintForTest(func(string) { step("epoch") }))
	opts := backup.RestoreOptions{Warn: func(s string) { warns = append(warns, s) }}
	opts = backup.WithBeforeWritesForTest(opts, func() { step("writes") })
	opts = backup.WithBeforeDatabaseCopyForTest(opts, func() {
		t.Cleanup(atomicwrite.SetSyncDirForTest(func(dir string) error {
			if dir == r.path {
				step("sync")
			}
			return nil
		}))
		step("copy")
	})
	opts = backup.WithAfterDatabaseCopyForTest(opts, func() { step("copied") })
	err = backup.RestoreWithOptions(r.snap, backup.Targets{DataDir: r.path, DataDirID: id,
		ManifestDB: filepath.Join(r.path, backup.ManifestDBFileName)}, opts)
	return warns, err
}

// TestEachStepOfARestoreGivenItsDirectoryRunsOnce: while the path is let be,
// each step the cases below act at comes once, in its order, the sync given
// the data directory's path.
func TestEachStepOfARestoreGivenItsDirectoryRunsOnce(t *testing.T) {
	r := newRootRestore(t, walRow, nil)
	if warns, err := r.run(t); err != nil || len(warns) > 0 {
		t.Errorf("the restore = %v, warning %q; want it to complete with no warning", err, warns)
	}
	if !slices.Equal(r.ran, rootSteps) {
		t.Errorf("the restore's steps were %q; want each once: %q", r.ran, rootSteps)
	}
}

// TestARestoreKeepsToTheDirectoryItWasStartedOn: the data directory's path is
// repointed at one step of the restore from D1, the directory it was started
// on, to D2. The restore stops at its next look at the path, or, where the
// path led to D2 during the settle alone, at its own look at D1's sidecars: D2
// keeps every file as it was, D1 what it had committed, or the snapshot's
// database once that is in place, and no staged copy is left.
func TestARestoreKeepsToTheDirectoryItWasStartedOn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the cases repoint a symbolic link, which Windows makes only with a privilege (backlog B1178)")
	}
	const moved = "the data directory's path now leads to another directory"
	for _, tc := range []struct {
		name  string
		d2    func(t *testing.T, scratch, target string)
		plant bool            // whether D2 holds a file under the staged copy's own name
		to    map[string]bool // the steps path is repointed at, to D2 or, where false, back to D1
		want  error
		says  string
		steps int       // how many of rootSteps come
		kept  bool      // whether D1's database and its sidecars keep their bytes
		reads [2]string // the probe's rows in D1's and D2's database after it, none where D2 has no database
	}{
		{"before the settle", func(t *testing.T, scratch, target string) {
			straySidecars(t, scratch, target)
			if err := os.WriteFile(target+"-journal", []byte("stray"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, false, map[string]bool{"copy": true}, fsutil.ErrDirReplaced, moved, 2, true, [2]string{"c1,c2,w1", ""}},
		{"once the settle has looked", walRow, false, map[string]bool{"look": true}, fsutil.ErrDirReplaced, moved, 4, false,
			[2]string{"c1,c2,w1", "c1,c2,w1"}},
		{"during the settle alone", cleanTarget, false, map[string]bool{"open": true, "look": false}, manifest.ErrWALNotEmpty, "", 4, true,
			[2]string{"c1,c2,w1", "c1,c2"}},
		{"at the sync", cleanTarget, true, map[string]bool{"sync": true}, fsutil.ErrDirReplaced,
			"the rename over the database in place failed: " + moved, 5, false, [2]string{"c1,c2,w1", "c1,c2"}},
		{"once the database is in place", cleanTarget, false, map[string]bool{"copied": true}, fsutil.ErrDirReplaced,
			"the snapshot's database is in place, but " + moved + ", so the new backup epoch was not written", 6, false, [2]string{"none", "c1,c2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRootRestore(t, walRow, tc.d2)
			for _, step := range rootSteps {
				toD2, leads := tc.to[step]
				r.at[step] = func() {
					if tc.plant && step == "writes" {
						r.plant(t)
					}
					if leads {
						r.lead(t, toD2)
					}
				}
			}
			d1Was := setState(t, r.db)
			_, err := r.run(t)
			if !errors.Is(err, tc.want) || !strings.Contains(err.Error(), tc.says) {
				t.Errorf("the restore = %v; want %q, saying %q", err, tc.want, tc.says)
			}
			if !slices.Equal(r.ran, rootSteps[:tc.steps]) {
				t.Errorf("the restore's steps were %q; want %q", r.ran, rootSteps[:tc.steps])
			}
			requireSameTree(t, r.d2, r.d2Was)
			if now := setState(t, r.db); tc.kept && !maps.Equal(d1Was, now) {
				t.Errorf("D1's database and its sidecars changed:\nbefore %v\nafter  %v", d1Was, now)
			}
			if left := stagingFiles(t, r.dir); len(left) > 0 {
				t.Errorf("D1 holds the staged copies %q; want none", left)
			}
			for i, dir := range []string{r.dir, r.d2} {
				if tc.reads[i] == "" {
					continue
				}
				if got := readSettled(t, filepath.Join(dir, backup.ManifestDBFileName), nil); got.probe != tc.reads[i] || got.integrity != "ok" {
					t.Errorf("D%d's database reads %+v; want the rows %q, integrity ok", i+1, got, tc.reads[i])
				}
			}
		})
	}
}
