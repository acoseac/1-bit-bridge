package backup_test

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/backup"
)

// dbFix is a resolved snapshot of a store and the targets of its restore over
// another beside a -wal and a -shm; with tokens, a token store beside each,
// listed before the database. set is the live database's paths and the tokens'.
type dbFix struct {
	snap string
	dst  backup.Targets
	set  []string
}

// newDBFix lays out a dbFix, edit changing the snapshot's database and manifest.
func newDBFix(t *testing.T, tokens bool, edit func(t *testing.T, db string, m *backup.Manifest)) *dbFix {
	t.Helper()
	src, live := t.TempDir(), t.TempDir()
	in := backup.Sources{DataDir: src, ManifestDB: filepath.Join(src, backup.ManifestDBFileName)}
	db := filepath.Join(live, backup.ManifestDBFileName)
	f := &dbFix{dst: backup.Targets{ManifestDB: db}, set: []string{db, db + "-wal", db + "-shm", db + "-journal", filepath.Join(live, "tokens.json")}}
	settleStore(t, in.ManifestDB, "snap")
	settleStore(t, db, "live")
	put := map[string]string{db + "-wal": "the live -wal", db + "-shm": "the live -shm"}
	if tokens {
		in.TokensJSON, f.dst.TokensJSON = filepath.Join(src, "tokens.json"), f.set[4]
		put[in.TokensJSON], put[f.dst.TokensJSON] = `[{"snapshot":true}]`, `[{"live":true}]`
	}
	for p, data := range put {
		must(t, os.WriteFile(p, []byte(data), 0o600))
	}
	snap, err := backup.Snapshot(t.Context(), in)
	must(t, err)
	f.snap = resolvedTestDir(t, snap)
	m := readManifestT(t, f.snap)
	slices.Reverse(m.Files) // Snapshot lists the database first
	if edit != nil {
		edit(t, filepath.Join(f.snap, backup.ManifestDBFileName), &m)
	}
	writeManifestT(t, f.snap, m)
	return f
}

// must fails the test on err.
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// rewrite replaces what the file at p holds with what edit makes of it.
func rewrite(t *testing.T, p string, edit func([]byte) []byte) {
	t.Helper()
	must(t, os.WriteFile(p, edit(readBytes(t, p)), 0o600))
}

// liveFiles is what each of paths holds, a path not there left out.
func liveFiles(t *testing.T, paths []string) map[string]string {
	t.Helper()
	held := map[string]string{}
	for _, p := range paths {
		if data, err := os.ReadFile(p); err == nil {
			held[p] = string(data)
		} else if !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
	}
	return held
}

// keeps reads each of paths now (liveFile) and returns kept, which fails the
// test unless each is still that file, holding those bytes.
func keeps(t *testing.T, paths ...string) (kept func()) {
	t.Helper()
	ids, held := make([]os.FileInfo, len(paths)), make([][]byte, len(paths))
	for i, p := range paths {
		var err error
		ids[i], held[i], err = liveFile(p)
		must(t, err)
	}
	return func() {
		t.Helper()
		for i, p := range paths {
			if id, data, err := liveFile(p); err != nil || !os.SameFile(id, ids[i]) || !bytes.Equal(data, held[i]) {
				t.Errorf("the restore replaced or changed the live %s (%v); want it kept as it was", filepath.Base(p), err)
			}
		}
	}
}

// restore restores f's snapshot over its targets and fails the test unless,
// with want, the restore refuses in words holding want and saying nothing was
// restored, before its first write, f.set holding what it held and no staging
// file left beside it, and without want, the restore is done.
func (f *dbFix) restore(t *testing.T, want string) error {
	t.Helper()
	before, wrote := liveFiles(t, f.set), false
	err := backup.RestoreWithOptions(f.snap, f.dst, backup.WithBeforeWritesForTest(backup.RestoreOptions{}, func() { wrote = true }))
	if want == "" {
		if err != nil {
			t.Errorf("the restore = %v; want it done", err)
		}
		return err
	}
	if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "nothing was restored") {
		t.Errorf("the restore = %v; want it refused, saying %q and that nothing was restored", err, want)
	}
	left := stagingFiles(t, filepath.Dir(f.dst.ManifestDB))
	if wrote || len(left) > 0 || !maps.Equal(liveFiles(t, f.set), before) {
		t.Errorf("the refused restore reached its first write (%v), left the staging files %q or changed the live set; want none of these", wrote, left)
	}
	return err
}

// TestARestoreTakesTheSnapshotsDatabaseOnlyAsItsManifestRecordsIt: a full
// restore refuses before its first write a snapshot's database whose version
// does not read for any cause but its absence, one there once that read found
// it absent or gone once it found it there, and a staged copy of it that holds
// no bytes, or another size or SHA-256 than the baseline its manifest records,
// where it records one, zero fields included. A legacy snapshot's database,
// with no baseline, replaces the live one and its sidecars, the token store it
// does not list kept as it was; one the snapshot lists and does not hold, or
// does not list, leaves the live database, its -wal and its -shm as they were
// and no -journal, while the token store listed beside it is restored.
func TestARestoreTakesTheSnapshotsDatabaseOnlyAsItsManifestRecordsIt(t *testing.T) {
	none := func([]byte) []byte { return nil }
	for _, tc := range []struct {
		name, want string // want, the refusal's words
		edit       func(t *testing.T, db string, m *backup.Manifest)
	}{
		{"no bytes", "holds no bytes", func(t *testing.T, db string, _ *backup.Manifest) { rewrite(t, db, none) }},
		{"no bytes and no baseline", "holds no bytes", func(t *testing.T, db string, m *backup.Manifest) { rewrite(t, db, none); m.Baselines = nil }},
		{"another size", "bytes, not the", func(_ *testing.T, _ string, m *backup.Manifest) { m.Baselines[0].Size++ }},
		{"another SHA-256 at its size", "SHA-256", func(t *testing.T, db string, _ *backup.Manifest) {
			rewrite(t, db, func(b []byte) []byte { b[len(b)-1] ^= 0xff; return b })
		}},
		{"a recorded size of 0", "not the 0", func(_ *testing.T, _ string, m *backup.Manifest) { m.Baselines[0].Size = 0 }},
		{"a recorded empty SHA-256", "SHA-256", func(_ *testing.T, _ string, m *backup.Manifest) { m.Baselines[0].SHA256 = "" }},
		{"a version that does not read and no baseline", "read the version", func(t *testing.T, db string, m *backup.Manifest) {
			rewrite(t, db, func([]byte) []byte { return []byte(strings.Repeat("not a database ", 300)) })
			m.Baselines = nil
		}},
		{"there once its version's read found it absent", "changed during the restore", func(t *testing.T, db string, _ *backup.Manifest) {
			must(t, os.Rename(db, db+".aside"))
			t.Cleanup(backup.SetRestoreReadHookForTest(func(step, at string) {
				if step == "version "+backup.ManifestDBFileName && at == "answered" {
					_ = os.Rename(db+".aside", db) // one that fails leaves it absent, which restores
				}
			}))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) { newDBFix(t, false, tc.edit).restore(t, tc.want) })
	}
	t.Run("gone once its version's read found it there", func(t *testing.T) {
		f := newDBFix(t, true, nil)
		db := filepath.Join(f.snap, backup.ManifestDBFileName)
		var removal atomic.Value
		t.Cleanup(backup.SetRestoreReadHookForTest(func(step, at string) {
			if step == "version "+backup.ManifestDBFileName && at == "answered" {
				removal.Store(fmt.Sprint(os.Remove(db)))
			}
		}))
		f.restore(t, "changed during the restore")
		if got, ran := removal.Load().(string); !ran || got != "<nil>" {
			t.Errorf("the snapshot's database was removed after its version's read: %v, answering %q; want it removed, answering <nil>", ran, got)
		}
	})
	unlist := func(m *backup.Manifest, name string) {
		m.Files = slices.DeleteFunc(m.Files, func(n string) bool { return n == name })
	}
	t.Run("a legacy snapshot's", func(t *testing.T) {
		f := newDBFix(t, true, func(_ *testing.T, _ string, m *backup.Manifest) {
			m.Baselines, m.Verification = nil, nil
			unlist(m, "tokens.json")
		})
		kept := keeps(t, f.set[4])
		f.restore(t, "")
		kept()
		if got := readSettled(t, f.set[0], nil).paths; !slices.Equal(got, settlePaths("snap")) {
			t.Errorf("the live database holds %q; want the snapshot's tracks", got)
		}
		if left := sidecarsAt(f.set[0]); len(left) > 0 {
			t.Errorf("the restore left the live database's %q beside the snapshot's; want none", left)
		}
	})
	for _, tc := range []struct {
		name string
		edit func(t *testing.T, db string, m *backup.Manifest)
	}{
		{"listed and not held", func(t *testing.T, db string, _ *backup.Manifest) { must(t, os.Remove(db)) }},
		{"not listed", func(_ *testing.T, _ string, m *backup.Manifest) { unlist(m, backup.ManifestDBFileName) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDBFix(t, true, tc.edit)
			kept := keeps(t, f.set[:3]...)
			f.restore(t, "")
			kept()
			if got := liveFiles(t, f.set[3:]); !maps.Equal(got, map[string]string{f.set[4]: `[{"snapshot":true}]`}) {
				t.Errorf("the restore left %q beside the live database; want the snapshot's token store and no -journal", got)
			}
		})
	}
}

// TestARefusedDatabaseTakesTheCopyStagedBeforeItWithIt: the token store a
// snapshot lists before its database is staged first; a copy of the database
// of another size than its manifest records then refuses the restore, and
// neither copy is left behind.
func TestARefusedDatabaseTakesTheCopyStagedBeforeItWithIt(t *testing.T) {
	f := newDBFix(t, true, func(_ *testing.T, _ string, m *backup.Manifest) { m.Baselines[0].Size++ })
	var atCopy atomic.Value
	t.Cleanup(backup.SetRestoreReadHookForTest(func(step, at string) {
		if step == "stage "+backup.ManifestDBFileName && at == "staged" {
			beside, err := filepath.Glob(filepath.Join(filepath.Dir(f.dst.ManifestDB), ".bridge-bak-*"))
			atCopy.Store(fmt.Sprint(len(beside), err))
		}
	}))
	f.restore(t, "bytes, not the")
	if got := atCopy.Load(); got != "2 <nil>" {
		t.Errorf("the database's copy was staged beside %v staging files; want 2, the token store's staged before it", got)
	}
}

// TestAnUnreachableSnapshotDatabaseIsNotAnAbsentOne: a full restore whose stat
// of the snapshot's database answers the not-there error the platform gives a
// path it cannot reach refuses before its first write, wrapping that error.
func TestAnUnreachableSnapshotDatabaseIsNotAnAbsentOne(t *testing.T) {
	f, asked := newDBFix(t, false, nil), 0
	db := filepath.Join(f.snap, backup.ManifestDBFileName)
	pe := unreachableAt(t, "stat", db)
	var step atomic.Value
	t.Cleanup(backup.SetRestoreReadHookForTest(func(s, at string) {
		if at == "begin" {
			step.Store(s)
		}
	}))
	t.Cleanup(backup.SetStatSnapshotFileForTest(func(p string) (fs.FileInfo, error) {
		if p != db || step.Load() != "stat "+backup.ManifestDBFileName {
			return os.Stat(p)
		}
		asked++
		return nil, pe
	}))
	if err := f.restore(t, "stat snapshot file "+backup.ManifestDBFileName); asked != 1 || !errors.Is(err, pe) {
		t.Errorf("the restore = %v, its database's stat made unreachable %d times; want once, and a refusal wrapping it", err, asked)
	}
}
