package backup_test

import (
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/backup"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/dsn"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/updater"
)

// TestARestoreOverAnUnfinishedWriteYieldsTheSnapshot: a full restore over a
// database left mid-write in rollback mode, and over its -journal beside no
// database, yields the snapshot's rows, whole.
func TestARestoreOverAnUnfinishedWriteYieldsTheSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name  string
		build func(*testing.T, string, string)
	}{
		{"with a database", unfinishedWrite},
		{"beside no bridge.db", func(t *testing.T, scratch, target string) {
			unfinishedWrite(t, scratch, target)
			if err := os.Remove(target); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
				t.Skip(midWriteSkip)
			}
			f := newSettleFix(t, tc.build)
			if _, err := f.restore(t, manifest.SettleHooks{}, ""); err != nil {
				t.Fatalf("the restore = %v; want the snapshot restored", err)
			}
			if r := readSettled(t, f.db, nil); !slices.Equal(r.paths, settlePaths("snap")) || r.integrity != "ok" || r.probe != "none" {
				t.Errorf("the restored database reads %+v; want the snapshot's tracks alone, integrity ok", r)
			}
		})
	}
}

// TestASettleThatFailsLeavesTheOriginalSetByteIdentical: a settle the restore
// cannot finish refuses the restore, each case through its seam, which it
// must reach, a look at the -wal after it answered for a path the platform
// cannot reach included: the database and its sidecars stay as they were,
// removed and renamed over by nothing, but for SQLite's own recovery and a
// sidecar that is not a regular file, which the settle removes first.
func TestASettleThatFailsLeavesTheOriginalSetByteIdentical(t *testing.T) {
	stop := errors.New("the settle stops here")
	walName := backup.ManifestDBFileName + "-wal"
	t.Cleanup(fsutil.SetUnreachableForTest(func(err error) bool { return errors.Is(err, errUnreachable) }))
	for _, tc := range []struct {
		name     string
		midWrite bool
		hooks    func(reached *atomic.Int32) manifest.SettleHooks
		want     error
	}{
		{"fails", false, func(n *atomic.Int32) manifest.SettleHooks {
			return manifest.SettleHooks{BeforeOpen: func(string) error { n.Add(1); return stop }}
		}, stop},
		{"skipped", true, func(n *atomic.Int32) manifest.SettleHooks {
			return manifest.SettleHooks{Skip: func() bool { n.Add(1); return true }}
		}, manifest.ErrUnfinishedWrite},
		{"postcheck -wal", false, func(n *atomic.Int32) manifest.SettleHooks {
			return manifest.SettleHooks{Skip: func() bool { n.Add(1); return true }}
		}, manifest.ErrWALNotEmpty},
		{"stat", false, func(n *atomic.Int32) manifest.SettleHooks {
			return manifest.SettleHooks{Lstat: deniedLstat(walName, n)}
		}, syscall.EACCES},
		{"postcheck stat", false, func(n *atomic.Int32) manifest.SettleHooks {
			return manifest.SettleHooks{Skip: func() bool { return true }, Stat: deniedLstat(walName, n)}
		}, syscall.EACCES},
		{"postcheck unreachable", false, func(n *atomic.Int32) manifest.SettleHooks {
			return manifest.SettleHooks{Skip: func() bool { return true }, Stat: func(p string) (fs.FileInfo, error) {
				n.Add(1)
				return nil, &fs.PathError{Op: "lstat", Path: p, Err: errUnreachable}
			}}
		}, errUnreachable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.midWrite && (runtime.GOOS == "darwin" || runtime.GOOS == "windows") {
				t.Skip(midWriteSkip)
			}
			build := walRow
			if tc.midWrite {
				build = unfinishedWrite
			}
			f := newSettleFix(t, build)
			before, renames := setState(t, f.db), countRenames(t, f.db, false)
			var reached atomic.Int32
			_, err := f.restore(t, tc.hooks(&reached), "")
			if err == nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("the restore = %v; want it refused (%v)", err, tc.want)
			}
			if reached.Load() == 0 {
				t.Error("the case's seam was never reached")
			}
			if n := renames.Load(); n != 0 {
				t.Errorf("the rename onto the database was tried %d times; want none", n)
			}
			if after := setState(t, f.db); !maps.Equal(before, after) {
				t.Errorf("the database's set changed:\nbefore %v\nafter  %v", before, after)
			}
		})
	}

	t.Run("after recovery", func(t *testing.T) {
		if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
			t.Skip(midWriteSkip)
		}
		f := newSettleFix(t, unfinishedWrite)
		renames := countRenames(t, f.db, false)
		var reached atomic.Int32
		_, err := f.restore(t, manifest.SettleHooks{Checkpoint: func() (int, int, int, error) {
			reached.Add(1)
			return 1, 0, 0, nil
		}}, "")
		if err == nil || reached.Load() == 0 || renames.Load() != 0 {
			t.Fatalf("the restore = %v, its checkpoint answered %d times and the rename onto the database was tried %d "+
				"times; want it refused once its checkpoint answered busy, nothing renamed", err, reached.Load(), renames.Load())
		}
		if r := readSettled(t, f.db, nil); r.probe != "c1,c2" || !slices.Equal(r.paths, settlePaths("old")) || r.integrity != "ok" {
			t.Errorf("the database in place reads %+v; want its committed rows (c1,c2 and the tracks under old/), integrity ok", r)
		}
	})

	t.Run("non-regular", func(t *testing.T) {
		f := newSettleFix(t, cleanTarget)
		if err := os.Mkdir(f.db+"-shm", 0o700); err != nil {
			t.Fatal(err)
		}
		var reached atomic.Int32
		if _, err := f.restore(t, manifest.SettleHooks{Lstat: countedLstat(&reached)}, ""); err != nil || reached.Load() == 0 {
			t.Fatalf("the restore = %v, the sweep's look reached %d times; want it reached and the snapshot restored", err, reached.Load())
		}
		if r := readSettled(t, f.db, nil); !slices.Equal(r.paths, settlePaths("snap")) || r.integrity != "ok" {
			t.Errorf("the restored database reads %+v; want the snapshot's tracks, integrity ok", r)
		}
	})

	t.Run("non-regular, kept", func(t *testing.T) {
		f := newSettleFix(t, cleanTarget)
		if err := os.MkdirAll(filepath.Join(f.db+"-shm", "entry"), 0o700); err != nil {
			t.Fatal(err)
		}
		before, renames := setState(t, f.db), countRenames(t, f.db, false)
		var reached atomic.Int32
		_, err := f.restore(t, manifest.SettleHooks{Lstat: countedLstat(&reached)}, "")
		var pe *fs.PathError
		if err == nil || !strings.Contains(err.Error(), "could not remove "+backup.ManifestDBFileName+"-shm: ") ||
			strings.Contains(err.Error(), "could not be settled") || !errors.As(err, &pe) || pe.Op != "remove" {
			t.Fatalf("the restore = %v; want a refusal worded as the removal of %s-shm, its error kept", err, backup.ManifestDBFileName)
		}
		if reached.Load() == 0 || renames.Load() != 0 {
			t.Errorf("the sweep's look reached %d times, the rename tried %d times; want it reached, nothing renamed", reached.Load(), renames.Load())
		}
		if after := setState(t, f.db); !maps.Equal(before, after) {
			t.Errorf("the database's set changed:\nbefore %v\nafter  %v", before, after)
		}
	})
}

// TestARefusalNamesOnlyWhatThisRestoreWrote: a restore refused at the settle
// names as made before it, of what it makes before the database, the install
// marker's record and the player seal's completion each only where this
// restore wrote it, a seal whose write landed and whose directory's sync then
// failed included.
func TestARefusalNamesOnlyWhatThisRestoreWrote(t *testing.T) {
	const record, seal = "the install marker's record of the store change", "the player seal's completion"
	stop := errors.New("the settle stops here")
	for _, tc := range []struct {
		name                   string
		marker, player, landed bool
		files                  map[string]string
		named                  string
	}{
		{"record written", true, false, false, nil, record},
		{"record not written", false, false, false, nil, ""},
		{"seal written", false, true, false, map[string]string{"player-floor-discarded.json": `{"version":1}`}, seal},
		{"seal not written", false, true, false, nil, ""},
		{"seal already complete", false, true, false, map[string]string{"player-initialized": `{"version":1,"sealed":true,"minted":true}`}, ""},
		{"seal landed", false, true, true, map[string]string{"player-floor-discarded.json": `{"version":1}`}, seal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reservationStorage(t)
			f := newSettleFix(t, cleanTarget)
			var failed atomic.Bool
			if tc.landed {
				t.Cleanup(atomicwrite.SetSyncDirForTest(func(dir string) error {
					if b, _ := os.ReadFile(filepath.Join(dir, "player-initialized")); strings.Contains(string(b), `"sealed":true`) &&
						failed.CompareAndSwap(false, true) {
						return errors.New("the sync fails once the seal is written")
					}
					return nil
				}))
			}
			if tc.marker {
				if err := updater.SaveState(f.dir, armedInstall(0)); err != nil {
					t.Fatal(err)
				}
			}
			for name, data := range tc.files {
				if err := os.WriteFile(filepath.Join(f.dir, name), []byte(data+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			player := ""
			if tc.player {
				player = filepath.Join(f.dir, config.PlayerUUIDFile)
			}
			var reached atomic.Int32
			_, err := f.restore(t, manifest.SettleHooks{BeforeOpen: func(string) error { reached.Add(1); return stop }}, player)
			if !errors.Is(err, stop) || reached.Load() == 0 {
				t.Fatalf("the restore = %v; want it refused at the settle", err)
			}
			if tc.landed && (!failed.Load() || !strings.Contains(string(readBytes(t, filepath.Join(f.dir, "player-initialized"))), `"sealed":true`)) {
				t.Errorf("the sync failed once the seal was written: %t; want it failed, and the seal on disk", failed.Load())
			}
			_, clause, _ := strings.Cut(err.Error(), "made before it: ")
			clause, _, _ = strings.Cut(clause, "; ")
			for _, made := range []string{record, seal} {
				if strings.Contains(clause, made) != (made == tc.named) {
					t.Errorf("the refusal %q names %q as made before it: %t; want %t", err, made, made != tc.named, made == tc.named)
				}
			}
		})
	}
}

// TestARefusalAfterTheSealSaysItsSyncFailed: a restore refused once it has
// completed the player seal, whose write landed and whose own directory sync
// then failed, says so beside the refusal, with that sync's error, and keeps
// both errors, refused at the settle, at the rename onto the database or at
// the DSD state; a seal whose sync answered is named as made, and no sync is
// said.
func TestARefusalAfterTheSealSaysItsSyncFailed(t *testing.T) {
	const said = "the player seal's completion was written, and its directory barrier failed: "
	barrier, stop, dsdStop := errors.New("the seal's sync fails"), errors.New("the settle stops here"), errors.New("the DSD state's rename fails")
	for _, tc := range []struct {
		name  string
		fails bool
		cause error
	}{
		{"at the settle", true, stop},
		{"at the rename", true, syscall.EIO},
		{"at the DSD state", true, dsdStop},
		{"at the settle, the seal synced", false, stop},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reservationStorage(t)
			f := newSettleFix(t, cleanTarget)
			if err := os.WriteFile(filepath.Join(f.dir, "player-floor-discarded.json"), []byte(`{"version":1}`+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			var failed atomic.Bool
			var synced atomic.Int32
			t.Cleanup(atomicwrite.SetSyncDirForTest(func(dir string) error {
				if dir != f.dir {
					return nil
				} else if failed.Load() {
					synced.Add(1)
					return nil
				}
				if b, _ := os.ReadFile(filepath.Join(dir, "player-initialized")); tc.fails && strings.Contains(string(b), `"sealed":true`) {
					failed.Store(true)
					return barrier
				}
				return nil
			}))
			var hooks manifest.SettleHooks
			atSync := int32(-1)
			switch tc.cause {
			case stop:
				hooks.BeforeOpen = func(string) error { return stop }
			case syscall.EIO:
				countRenames(t, f.db, true)
				atRename(t, f.db, func(string, string) error { atSync = synced.Load(); return nil })
			case dsdStop:
				f.dsd = filepath.Join(f.dir, backup.PlayerDSDFileName)
				if err := os.WriteFile(f.dsd, []byte("{}\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				atRename(t, f.dsd, func(string, string) error { return dsdStop })
			}
			_, err := f.restore(t, hooks, filepath.Join(f.dir, config.PlayerUUIDFile))
			if err == nil {
				t.Fatal("the restore succeeded; want it refused")
			}
			onDisk := strings.Contains(string(readBytes(t, filepath.Join(f.dir, "player-initialized"))), `"sealed":true`)
			if !tc.fails {
				if !errors.Is(err, stop) || !onDisk || !strings.Contains(err.Error(), "made before it: the player seal's completion") ||
					strings.Contains(err.Error(), "the player seal's completion was written, and") {
					t.Errorf("the restore = %v, the seal on disk: %t; want it refused at the settle, the seal named as made and no sync said", err, onDisk)
				}
				return
			}
			if !failed.Load() || !onDisk {
				t.Errorf("the seal's sync failed: %t, the seal on disk: %t; want both", failed.Load(), onDisk)
			}
			for _, cause := range []error{barrier, tc.cause} {
				if !errors.Is(err, cause) {
					t.Errorf("the restore = %v; want it to keep %v", err, cause)
				}
			}
			if want := said + "sync " + f.dir + ": " + barrier.Error(); !strings.Contains(err.Error(), want) {
				t.Errorf("the refusal %q does not say %q", err, want)
			}
			if text := strings.ToLower(strings.ReplaceAll(err.Error(), f.dir, "")); strings.Contains(text, "durable") || strings.Contains(text, "survive") {
				t.Errorf("the refusal %q speaks of what a crash keeps; want the sync's failure said as it is", err)
			}
			if tc.cause == syscall.EIO && atSync < 1 {
				t.Errorf("the directory was synced %d times between the seal and the rename onto the database; want once at least", atSync)
			}
		})
	}
}

// TestAFailedMintAfterTheSealSaysItsBarrierFailed: a restore that replaces
// the database once the player seal's completion was written and its
// directory barrier failed returns the epoch's mint's failure with the seal's
// note beside it, keeping both errors, and succeeds where the mint succeeds.
func TestAFailedMintAfterTheSealSaysItsBarrierFailed(t *testing.T) {
	barrier, mint := errors.New("the seal's barrier fails"), errors.New("the epoch's checkpoint fails")
	for _, tc := range []struct {
		name string
		mint error
	}{
		{"the mint fails", mint},
		{"the mint succeeds", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reservationStorage(t)
			f := newSettleFix(t, cleanTarget)
			if err := os.WriteFile(filepath.Join(f.dir, "player-floor-discarded.json"), []byte(`{"version":1}`+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			var failed atomic.Bool
			t.Cleanup(atomicwrite.SetSyncDirForTest(func(dir string) error {
				if b, _ := os.ReadFile(filepath.Join(dir, "player-initialized")); dir == f.dir && strings.Contains(string(b), `"sealed":true`) &&
					failed.CompareAndSwap(false, true) {
					return barrier
				}
				return nil
			}))
			if tc.mint != nil {
				t.Cleanup(manifest.SetEpochCheckpointAnswerForTest(func() (int, int, int, error) { return 0, 0, 0, tc.mint }))
			}
			_, err := f.restore(t, manifest.SettleHooks{}, filepath.Join(f.dir, config.PlayerUUIDFile))
			if !failed.Load() {
				t.Fatalf("the seal's barrier never failed; the restore = %v", err)
			}
			if tc.mint == nil {
				if err != nil {
					t.Errorf("the restore = %v; want it to succeed", err)
				}
				return
			}
			for _, cause := range []error{tc.mint, barrier} {
				if !errors.Is(err, cause) {
					t.Errorf("the restore = %v; want it to keep %v", err, cause)
				}
			}
			if !strings.Contains(fmt.Sprint(err), "the player seal's completion was written, and") {
				t.Errorf("the restore = %v; want it to say the seal's completion was written", err)
			}
		})
	}
}

// TestAFailedPromotionKeepsTheOriginalRecoverable: where the rename of the
// snapshot's database onto the target fails, no sidecar stood beside the
// target at the rename, a -shm or a -journal put there after the settle
// included, and the database in place, its main file alone, opens with every
// row it committed, one committed into its WAL alone too.
func TestAFailedPromotionKeepsTheOriginalRecoverable(t *testing.T) {
	for _, tc := range []struct {
		name           string
		midWrite       bool
		probe, planted string
		bytes          []byte
	}{
		{"WAL", false, "c1,c2,w1", "-shm", []byte("stray")},
		{"rollback", true, "c1,c2", "-journal", make([]byte, 512)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.midWrite && (runtime.GOOS == "darwin" || runtime.GOOS == "windows") {
				t.Skip(midWriteSkip)
			}
			build := walRow
			if tc.midWrite {
				build = unfinishedWrite
			}
			f := newSettleFix(t, build)
			renames := countRenames(t, f.db, true)
			var left []string
			atRename(t, f.db, func(string, string) error { left = sidecarsAt(f.db); return nil })
			plant := errors.New("the check's hook was never reached")
			hooks := manifest.SettleHooks{BeforeCheck: func(path string) { plant = plantSidecar(path+tc.planted, tc.bytes) }}
			_, err := f.restore(t, hooks, "")
			if plant != nil {
				t.Errorf("the %s was not put beside the database after the settle: %v", tc.planted, plant)
			}
			if err == nil || renames.Load() == 0 {
				t.Fatalf("the restore = %v, the rename onto the database tried %d times; want it tried, and refused", err, renames.Load())
			}
			if left != nil {
				t.Errorf("at the rename onto the database, %q stood beside it; want no sidecar there", left)
			}
			if r := readSettled(t, f.db, []string{}); r.probe != tc.probe || !slices.Equal(r.paths, settlePaths("old")) || r.integrity != "ok" {
				t.Errorf("the database in place reads %+v; want %s and the tracks under old/, integrity ok", r, tc.probe)
			}
		})
	}
}

// TestARestoreOverNoOrADamagedDatabaseRestores: a full restore over no
// database beside stray sidecars, over a file SQLite does not take for a
// database or calls damaged, and over a healthy database beside an empty or
// a zeroed -journal, restores the snapshot, warning once of the damage where
// the database in place is damaged, and of nothing otherwise.
func TestARestoreOverNoOrADamagedDatabaseRestores(t *testing.T) {
	for _, tc := range []struct {
		name    string
		build   func(*testing.T, string, string)
		damaged bool
	}{
		{"no bridge.db with stray sidecars", straySidecars, false},
		{"non-SQLite file", notSQLite, true},
		{"damaged schema page", damagedSchema, true},
		{"beside an empty -journal", journalOf(0), false},
		{"beside a zeroed -journal", journalOf(4096), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSettleFix(t, tc.build)
			warns, err := f.restore(t, manifest.SettleHooks{}, "")
			if err != nil {
				t.Fatalf("the restore = %v; want the snapshot restored", err)
			}
			if tc.damaged && (len(warns) != 1 || !strings.Contains(warns[0], "the database in place is damaged")) || !tc.damaged && len(warns) > 0 {
				t.Errorf("the restore warned %q; want one warning of the damage where the database in place is damaged, none otherwise", warns)
			}
			if r := readSettled(t, f.db, nil); !slices.Equal(r.paths, settlePaths("snap")) || r.integrity != "ok" || r.probe != "none" {
				t.Errorf("the restored database reads %+v; want the snapshot's tracks alone, integrity ok", r)
			}
		})
	}
}

// TestThePromotionSyncsTheDirectoryBeforeTheRename: the directory of the
// database in place is synced once its sidecars are removed, just before the
// snapshot's database is renamed over it, over a database and over none.
func TestThePromotionSyncsTheDirectoryBeforeTheRename(t *testing.T) {
	for _, tc := range []struct {
		name  string
		build func(*testing.T, string, string)
	}{
		{"settled", journalOf(4096)},
		{"no database", straySidecars},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSettleFix(t, tc.build)
			var steps []string
			t.Cleanup(atomicwrite.SetSyncDirForTest(func(dir string) error {
				if dir == f.dir {
					steps = append(steps, fmt.Sprintf("sync beside %v", sidecarsAt(f.db)))
				}
				return nil
			}))
			atRename(t, f.db, func(string, string) error { steps = append(steps, "rename"); return nil })
			if _, err := f.restore(t, manifest.SettleHooks{}, ""); err != nil {
				t.Fatalf("the restore = %v; want the snapshot restored", err)
			}
			if i := slices.Index(steps, "rename"); i < 1 || steps[i-1] != "sync beside []" {
				t.Errorf("the steps were %q; want the directory synced, no sidecar beside the database, just before the rename onto it", steps)
			}
		})
	}
}

// TestADirectorySyncThatFailsRenamesNothing: a sync of the database's
// directory that fails once its sidecars are removed refuses the restore,
// worded as that sync, its error kept and nothing renamed, the damage of a
// database in place said in the refusal and in no warning; where the platform
// can sync no directory, the restore goes on.
func TestADirectorySyncThatFailsRenamesNothing(t *testing.T) {
	stop := errors.New("the sync stops here")
	for _, tc := range []struct {
		name             string
		build            func(*testing.T, string, string)
		barrier, damaged bool
	}{
		{"fails", walRow, true, false},
		{"fails beside a non-SQLite file", notSQLite, true, true},
		{"no barrier", walRow, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSettleFix(t, tc.build)
			var synced atomic.Int32
			var fn func(string) error
			if tc.barrier {
				fn = func(dir string) error {
					if dir != f.dir {
						return nil
					}
					synced.Add(1)
					return stop
				}
			}
			t.Cleanup(atomicwrite.SetSyncDirForTest(fn))
			renames := countRenames(t, f.db, false)
			warns, err := f.restore(t, manifest.SettleHooks{}, "")
			if !tc.barrier {
				if r := readSettled(t, f.db, nil); err != nil || renames.Load() == 0 || !slices.Equal(r.paths, settlePaths("snap")) {
					t.Errorf("the restore = %v, the rename tried %d times, the database reads %+v; want the snapshot restored", err, renames.Load(), r)
				}
				return
			}
			if synced.Load() == 0 {
				t.Fatalf("the sync of the database's directory was never reached; the restore = %v", err)
			}
			if !errors.Is(err, stop) || renames.Load() != 0 || len(warns) > 0 || !strings.Contains(err.Error(), "could not be synced") ||
				strings.Contains(err.Error(), "the database in place is damaged") != tc.damaged {
				t.Errorf("the restore = %v, the rename tried %d times, its warnings %q; want it refused as the directory's sync, its error "+
					"kept, nothing renamed, the damage said in the refusal alone (damaged: %t)", err, renames.Load(), warns, tc.damaged)
			}
		})
	}
}

// TestAnotherLinkToTheDatabaseOrASidecarIsRefused: a database in place, or
// its -wal, -shm or -journal, that has another link to the same file refuses
// the restore before the settle, nothing removed or renamed, and the other
// link keeps its bytes; beside no database, a sidecar's other link is let be,
// the sidecar removed by its name before the rename.
func TestAnotherLinkToTheDatabaseOrASidecarIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name, linked string
		build        func(*testing.T, string, string)
		refused      bool
	}{
		{"its -wal", "-wal", walRow, true},
		{"the database", "", walRow, true},
		{"a stray -wal beside no database", "-wal", straySidecars, false},
		{"its -shm", "-shm", strayShm, true},
		{"its -journal", "-journal", journalOf(4096), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSettleFix(t, tc.build)
			other := filepath.Join(t.TempDir(), backup.ManifestDBFileName)
			if tc.refused && tc.linked != "" {
				copySettle(t, f.db, other, "")
			}
			if err := os.Link(f.db+tc.linked, other+tc.linked); err != nil {
				t.Fatal(err)
			}
			before, state := readBytes(t, other+tc.linked), setState(t, f.db)
			renames := countRenames(t, f.db, false)
			left := []string{"the rename was never reached"}
			atRename(t, f.db, func(string, string) error { left = sidecarsAt(f.db); return nil })
			_, err := f.restore(t, manifest.SettleHooks{}, "")
			if tc.refused && (!errors.Is(err, manifest.ErrAnotherLink) || renames.Load() != 0 || !maps.Equal(state, setState(t, f.db))) {
				t.Errorf("the restore = %v, the rename tried %d times; want it refused for the other link, the database's set unchanged "+
					"and nothing renamed", err, renames.Load())
			} else if !tc.refused && (err != nil || renames.Load() == 0 || left != nil) {
				t.Errorf("the restore = %v, the rename tried %d times, %q beside the database at it; want the snapshot restored, "+
					"no sidecar there", err, renames.Load(), left)
			}
			if after := readBytes(t, other+tc.linked); string(after) != string(before) {
				t.Errorf("the other link holds %d bytes (sha256 %x); want the %d it held (sha256 %x)",
					len(after), sha256.Sum256(after), len(before), sha256.Sum256(before))
			}
		})
	}
}

// TestAFailedRenameNamesWhatTheRestoreWrote: a rename of the snapshot's
// database onto the database in place that fails refuses the restore, its
// error kept, naming what the restore wrote before it (the DSD state, the
// install marker's record and the player seal's completion) and that the
// snapshot's database was not renamed in, and over a damaged database that
// it is in place with its sidecars removed, warning of nothing.
func TestAFailedRenameNamesWhatTheRestoreWrote(t *testing.T) {
	const record, seal = "the install marker's record of the store change", "the player seal's completion"
	for _, tc := range []struct {
		name  string
		build func(*testing.T, string, string)
		named []string
	}{
		{"healthy", cleanTarget, []string{"the database in place stays where it is"}},
		{"non-SQLite file", notSQLite, []string{"the database in place is damaged", "the damaged database is in place, with its sidecars removed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reservationStorage(t)
			f := newSettleFix(t, tc.build)
			f.dsd = filepath.Join(f.dir, backup.PlayerDSDFileName)
			if err := updater.SaveState(f.dir, armedInstall(0)); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(f.dir, "player-floor-discarded.json"), []byte(`{"version":1}`+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			renames := countRenames(t, f.db, true)
			warns, err := f.restore(t, manifest.SettleHooks{}, filepath.Join(f.dir, config.PlayerUUIDFile))
			var le *os.LinkError
			if err == nil || renames.Load() == 0 || !errors.Is(err, syscall.EIO) || !errors.As(err, &le) || len(warns) > 0 {
				t.Fatalf("the restore = %v, the rename onto the database tried %d times, its warnings %q; want the rename tried and "+
					"refused, its error kept, nothing warned", err, renames.Load(), warns)
			}
			for _, want := range append([]string{"restored before it: " + backup.PlayerDSDFileName, record, seal,
				"not restored: " + backup.ManifestDBFileName, "the snapshot's database was not renamed in"}, tc.named...) {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal %q does not say %q", err, want)
				}
			}
		})
	}
}

// TestAnEmptyJournalIsRemovedBeforeTheRename: an empty -journal beside a
// healthy database, which the settle leaves, is removed before the rename.
func TestAnEmptyJournalIsRemovedBeforeTheRename(t *testing.T) {
	f := newSettleFix(t, journalOf(0))
	left := []string{"the rename was never reached"}
	atRename(t, f.db, func(string, string) error { left = sidecarsAt(f.db); return nil })
	if _, err := f.restore(t, manifest.SettleHooks{}, ""); err != nil || left != nil {
		t.Errorf("the restore = %v, %q beside the database at the rename onto it; want the snapshot restored, no sidecar there", err, left)
	}
}

// TestAnUnreachablePathIsNeverAMissingFile: a not-there error that the
// platform gives for a path it cannot reach refuses the restore before the
// rename, keeping the one error the platform was asked about: at the check of
// the -journal after the settle and at the look at the database in place
// before it, no sidecar removed, nothing settled at the look; at a sidecar's
// removal, no removal tried after it, the database in place keeping its bytes.
// A plain not-there error passes at each, and the restore completes.
func TestAnUnreachablePathIsNeverAMissingFile(t *testing.T) {
	missing, absent := filepath.Join(t.TempDir(), "absent"), (*fs.PathError)(nil)
	if _, err := os.Lstat(missing); !errors.As(err, &absent) || absent.Path != missing || !fsutil.NotThere(err) {
		t.Fatalf("the look at a name not there = %v; want a path error that says the name is not there", err)
	}
	for _, tc := range []struct {
		name, op, at string // the operation, and the database's suffix, whose not-there error is unreachable
		build        func(*testing.T, string, string)
	}{
		{"the journal check", "open", "-journal", cleanTarget},
		{"a removal", "remove", "-wal", walRow},
		{"remove shm", "remove", "-shm", walRow},
		{"remove journal", "remove", "-journal", walRow},
		{"the look before the settle", absent.Op, "", straySidecars},
		{"not there beside a database", "", "", cleanTarget},
		{"not there beside none", "", "", straySidecars},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSettleFix(t, tc.build)
			var armed atomic.Bool // at the -journal, only once the settle's connection has closed
			armed.Store(tc.op != "open")
			asked, got := 0, (*fs.PathError)(nil)
			t.Cleanup(fsutil.SetUnreachableForTest(func(err error) bool {
				var pe *fs.PathError
				if errors.As(err, &pe) && armed.Load() && pe.Op == tc.op && pe.Path == f.db+tc.at {
					asked, got = asked+1, pe
					return true
				}
				return false
			}))
			renames := countRenames(t, f.db, false)
			injected := &fs.PathError{Op: "remove", Path: f.db + tc.at, Err: syscall.ENOENT}
			var removed []string
			var atRemoval *[32]byte
			f.remove = func(p string) error {
				if removed = append(removed, p); tc.op == "remove" && p == f.db+tc.at {
					sum := sha256.Sum256(readBytes(t, f.db))
					atRemoval = &sum
					return injected
				}
				return os.Remove(p)
			}
			var looked atomic.Int32
			_, err := f.restore(t, manifest.SettleHooks{Lstat: countedLstat(&looked), BeforeCheck: func(string) { armed.Store(true) }}, "")
			if tc.op == "" {
				if err != nil {
					t.Errorf("the restore = %v; want the snapshot restored", err)
				}
				return
			}
			if tc.op == "remove" && atRemoval == nil {
				t.Fatalf("the removal of %s never answered; the restore = %v", tc.at, err)
			}
			var want []string // each sidecar's removal through the one that fails, and none after it
			for i := 1; tc.op == "remove" && i <= slices.Index(settleSet, tc.at); i++ {
				want = append(want, f.db+settleSet[i])
			}
			if !slices.Equal(removed, want) {
				t.Errorf("the removals tried were %q; want %q", removed, want)
			}
			if n := renames.Load(); n != 0 {
				t.Errorf("the rename onto the database was tried %d times; want none", n)
			}
			if n := looked.Load(); tc.at == "" && n != 0 {
				t.Errorf("the settle's sweep looked %d times; want nothing settled", n)
			}
			if asked != 1 || got.Op != tc.op || got.Path != f.db+tc.at {
				t.Errorf("the platform was asked %d times about the %s error at %s; want once", asked, tc.op, f.db+tc.at)
			}
			if tc.op == "remove" && got != injected {
				t.Errorf("the platform was asked about %p; want the removal's error as it was made, %p", got, injected)
			}
			if !errors.Is(err, got) {
				t.Errorf("the restore = %v; want it refused, the %s error the platform was asked about kept", err, tc.op)
			}
			if tc.op == "remove" && *atRemoval != sha256.Sum256(readBytes(t, f.db)) {
				t.Errorf("the database in place changed after the removal; want the bytes it held there")
			}
		})
	}
}

// TestSettleBeforeOpen: a not-there error that the platform also gives for a
// path it cannot reach, at the settle's look at a sidecar, at its removal of
// one that is no regular file or at its count of the -wal's links, refuses the
// restore before the settle's open, its cause kept and nothing renamed, a
// -wal another database shares keeping its bytes and that database its rows.
// A link at -journal refuses as the sweep finds it, left as it was and looked
// at no further, and the settle's second look at each of the store's paths
// refuses a link it finds, and a look that fails otherwise than for a name not
// there, that error kept as it was made: each before a count of links or an
// open, nothing removed or renamed, the database and its -wal keeping their
// bytes and their rows. Where the sidecars are not there at the look, or gone
// by their removal, the settle opens once, is checked once after it, and the
// restore completes, and so where the -journal is a regular file, the second
// look going to each of the store's paths once, in order.
func TestSettleBeforeOpen(t *testing.T) {
	for _, tc := range []struct {
		name, site, op, at string // the step, its operation and the database's suffix whose not-there error is unreachable, once
		build              func(*testing.T, string, string)
	}{
		{"shared wal lookup", "links", "lstat", "-wal", walRow},
		{"sweep lookup", "look", "lstat", "-wal", walRow},
		{"sweep remove", "removal", "remove", "-shm", shmDir},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSettleFix(t, tc.build)
			other := filepath.Join(t.TempDir(), backup.ManifestDBFileName)
			var walA, walB []byte
			if tc.site == "links" {
				copySettle(t, f.db, other, "")
				if err := os.Link(f.db+"-wal", other+"-wal"); err != nil {
					t.Fatal(err)
				}
				if with, alone := readSettled(t, other, nil), readSettled(t, other, []string{}); with.probe != "c1,c2,w1" || alone.probe != "c1,c2" {
					t.Fatalf("the other database read %+v with the -wal it shares and %+v without it; want w1 in the -wal alone", with, alone)
				}
				walA, walB = readBytes(t, f.db+"-wal"), readBytes(t, other+"-wal")
			}
			injected := unreachableAt(t, tc.op, f.db+tc.at)
			var injections, opened atomic.Int32
			fails := func(site, p string) bool {
				return site == tc.site && p == f.db+tc.at && injections.CompareAndSwap(0, 1)
			}
			hooks := manifest.SettleHooks{
				LinkCount: func(p string) (uint64, error) {
					if fails("links", p) {
						return 0, injected
					}
					return manifest.LinkCountForTest(p)
				},
				Lstat: func(p string) (fs.FileInfo, error) {
					if fails("look", p) {
						return nil, injected
					}
					return os.Lstat(p)
				},
				Remove: func(p string) error {
					if fails("removal", p) {
						return injected
					}
					return os.Remove(p)
				},
				BeforeOpen: func(string) error { opened.Add(1); return nil },
			}
			renames := countRenames(t, f.db, false)
			_, err := f.restore(t, hooks, "")
			t.Logf("the unreachable error answered %d times, the settle opened %d times, the rename tried %d times; the restore = %v",
				injections.Load(), opened.Load(), renames.Load(), err)
			if n := injections.Load(); n != 1 {
				t.Errorf("the unreachable error was answered %d times; want once", n)
			}
			if n := opened.Load(); n != 0 {
				t.Errorf("the settle opened the database %d times; want the restore refused before its open", n)
			}
			if !errors.Is(err, injected) {
				t.Errorf("the restore = %v; want it refused, the unreachable error kept", err)
			}
			if n := renames.Load(); n != 0 {
				t.Errorf("the rename onto the database was tried %d times; want none", n)
			}
			if tc.site == "links" {
				a, b := walState(f.db+"-wal", walA), walState(other+"-wal", walB)
				t.Logf("the shared -wal reads %s at this database and %s at the other", a, b)
				if a != "unchanged" || b != "unchanged" {
					t.Errorf("the shared -wal reads %s at this database and %s at the other; want it unchanged at both", a, b)
				}
				r, rerr := observeCopy(other, t.TempDir())
				t.Logf("the copies of the other database and its -wal read %+v (%v)", r, rerr)
				if rerr != nil {
					t.Errorf("the copies of the other database and its -wal: %v", rerr)
				}
				if r.probe != "c1,c2,w1" {
					t.Errorf("the other database's copies read probe %q; want c1,c2,w1, w1 in the -wal it shares", r.probe)
				}
				if !slices.Equal(r.paths, settlePaths("old")) {
					t.Errorf("the other database's copies read tracks %q; want the old store's", r.paths)
				}
				if r.integrity != "ok" {
					t.Errorf("the other database's copies' integrity_check answers %q; want ok", r.integrity)
				}
				if s := readState(nil, injected, nil); !strings.HasPrefix(s, "unreachable (") {
					t.Errorf("the -wal's observer reads the unreachable error as %s; want unreachable, with its cause", s)
				}
				if s := walState(filepath.Join(t.TempDir(), "gone"), nil); s != "absent" {
					t.Errorf("the -wal's observer reads a name not there as %s; want absent", s)
				}
				t.Logf("other copy observation complete")
			}
		})
	}
	for _, tc := range []struct {
		name, at, fault string // the store's path by its suffix, and what stands there or answers the second look at it
		swept, seen     string // what the sweep's look and the second look find there, "" where neither looks
	}{
		{"journal symlink", "-journal", "link", "link", ""},
		{"lock symlink", "-migrate.lock", "link", "", "link"},
		{"journal symlink after sweep", "-journal", "swap", "file", "link"},
		{"journal lookup failure", "-journal", "unreachable", "file", ""},
		{"lock lookup failure", "-open.lock", "unreachable", "", ""},
		{"journal lookup denied", "-journal", "denied", "file", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSettleFix(t, walRow)
			p, base, lookup := f.db+tc.at, backup.ManifestDBFileName+tc.at, tc.fault == "unreachable" || tc.fault == "denied"
			dest, body := filepath.Join(t.TempDir(), "elsewhere"), []byte("where the link leads\n")
			if err := os.WriteFile(dest, body, 0o600); err != nil {
				t.Fatal(err)
			}
			if k := kindOf(os.Lstat(p)); tc.at == "-migrate.lock" && k != "file" {
				t.Fatalf("the store left %s at its -migrate.lock; want the regular file it made", k)
			}
			staged := filepath.Join(filepath.Dir(dest), "link") // a real link, renamed onto p where the case puts one there
			if err := os.Symlink(dest, staged); err != nil && !lookup && runtime.GOOS == "windows" {
				t.Skipf("this Windows account cannot create a symlink: %v", err)
			} else if err != nil && !lookup {
				t.Fatal(err)
			}
			link := func() error { return os.Rename(staged, p) }
			var err, injected error
			switch {
			case tc.fault == "link":
				err = link()
			case tc.at == "-journal":
				err = os.WriteFile(p, nil, 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case tc.fault == "denied":
				if injected = (&fs.PathError{Op: "lstat", Path: p, Err: syscall.EACCES}); errors.Is(injected, fs.ErrNotExist) {
					t.Fatalf("the denied look's error %v matches fs.ErrNotExist; want one that does not", injected)
				}
			case lookup || tc.swept == "link":
				injected = unreachableAt(t, "lstat", p)
			}
			dbA, walA := readBytes(t, f.db), readBytes(t, f.db+"-wal")
			before, beforeErr := fsutil.EntryIdentity(p)
			var swept, seen string
			var inspected []string
			var swapErr error
			var injections, removals, links, opened, promoted atomic.Int32
			f.remove = func(name string) error { promoted.Add(1); return os.Remove(name) }
			renames := countRenames(t, f.db, false)
			_, err = f.restore(t, manifest.SettleHooks{
				Lstat: func(name string) (fs.FileInfo, error) {
					fi, err := os.Lstat(name)
					if name == p {
						if swept = kindOf(fi, err); tc.fault == "swap" {
							swapErr = link()
						}
					}
					return fi, err
				},
				Remove: func(name string) error {
					if name == p {
						removals.Add(1)
					}
					return os.Remove(name)
				},
				Inspect: func(name string) (fs.FileInfo, error) {
					if inspected = append(inspected, name); name == p && injected != nil && injections.CompareAndSwap(0, 1) {
						return nil, injected
					}
					fi, err := os.Lstat(name)
					if name == p {
						seen = kindOf(fi, err)
					}
					return fi, err
				},
				LinkCount:  func(name string) (uint64, error) { links.Add(1); return manifest.LinkCountForTest(name) },
				BeforeOpen: func(string) error { opened.Add(1); return nil },
			}, "")
			if swapErr != nil {
				t.Errorf("the -journal's swap for a link: %v", swapErr)
			}
			ws, ww := walState(f.db, dbA), walState(f.db+"-wal", walA)
			r, rerr := observeCopy(f.db, t.TempDir())
			t.Logf("the sweep found %q and the second look %q at %s, which went to %q, its error answered %d times; %d sweep removals there, "+
				"%d link counts, %d opens, %d promotion removals, %d renames; the database reads %s, its -wal %s, and their copies %+v (%v); the restore = %v",
				swept, seen, base, inspected, injections.Load(), removals.Load(), links.Load(), opened.Load(), promoted.Load(), renames.Load(), ws, ww, r, rerr, err)
			if swept != tc.swept {
				t.Errorf("the sweep found %q at %s; want %q", swept, base, tc.swept)
			}
			if seen != tc.seen {
				t.Errorf("the second look saw %q at %s; want %q", seen, base, tc.seen)
			}
			if n := removals.Load(); n != 0 {
				t.Errorf("the sweep tried to remove %s %d times; want it left as it was", base, n)
			}
			if want := "refusing to open the store through a symlink at " + base + ";"; !lookup && !strings.Contains(fmt.Sprint(err), want) {
				t.Errorf("the restore = %v; want it refused %q", err, want)
			}
			if lookup && !errors.Is(err, injected) {
				t.Errorf("the restore = %v; want it refused, the second look's error kept as it was made", err)
			}
			if n := injections.Load(); (n == 1) != lookup {
				t.Errorf("the second look's error at %s was answered %d times; want once where that look fails, else never", base, n)
			}
			if tc.swept == "link" && len(inspected) != 0 {
				t.Errorf("the settle looked again at %q once its sweep found the link; want no second look", inspected)
			}
			if tc.swept != "link" && (len(inspected) == 0 || inspected[len(inspected)-1] != p) {
				t.Errorf("the second look went to %q; want it to end at %s", inspected, base)
			}
			if n := links.Load(); n != 0 {
				t.Errorf("the settle counted links %d times; want the restore refused before its count", n)
			}
			if n := opened.Load(); n != 0 {
				t.Errorf("the settle opened the database %d times; want the restore refused before its open", n)
			}
			if n := promoted.Load(); n != 0 {
				t.Errorf("the promotion removed %d sidecars; want none removed", n)
			}
			if n := renames.Load(); n != 0 {
				t.Errorf("the rename onto the database was tried %d times; want none", n)
			}
			if ws != "unchanged" {
				t.Errorf("the database reads %s after the restore; want its bytes unchanged", ws)
			}
			if ww != "unchanged" {
				t.Errorf("its -wal reads %s after the restore; want its bytes unchanged", ww)
			}
			if rerr != nil {
				t.Errorf("the copies of the database and its -wal after the restore: %v", rerr)
			}
			if r.probe != "c1,c2,w1" {
				t.Errorf("the copies read probe %q; want c1,c2,w1, w1 in the -wal", r.probe)
			}
			if !slices.Equal(r.paths, settlePaths("old")) {
				t.Errorf("the copies read tracks %q; want the old store's", r.paths)
			}
			if r.integrity != "ok" {
				t.Errorf("the copies' integrity_check answers %q; want ok", r.integrity)
			}
			if tc.fault != "link" {
				return
			}
			after, afterErr := fsutil.EntryIdentity(p)
			if beforeErr != nil || afterErr != nil || !os.SameFile(before, after) {
				t.Errorf("the entry at %s read %v before the restore and %v after it; want one entry, the same both times", base, beforeErr, afterErr)
			}
			if k := kindOf(os.Lstat(p)); k != "link" {
				t.Errorf("%s is %s after the restore; want the link", base, k)
			}
			if to, err := os.Readlink(p); err != nil || to != dest {
				t.Errorf("%s leads to %q (%v) after the restore; want %q", base, to, err, dest)
			}
			if b, err := os.ReadFile(dest); err != nil || string(b) != string(body) {
				t.Errorf("where %s leads holds %q (%v) after the restore; want %q", base, b, err, body)
			}
		})
	}
	for _, tc := range []struct {
		name    string
		absent  []string // the steps that find a sidecar not there, each a missing name at its path
		build   func(*testing.T, string, string)
		inOrder bool // whether the second look is held to each of the store's paths once, in order
	}{
		{"missing sidecars", []string{"look -wal", "look -shm", "look -journal"}, cleanTarget, false},
		{"gone before remove", []string{"look -wal", "removal -shm", "look -journal"}, shmDir, false},
		{"regular journal", []string{"look -wal", "look -shm"}, journalOf(0), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSettleFix(t, tc.build)
			var absent, steps, inspected []string
			found := func(step, p string, err error) { // a name the platform says is not there, at its path
				if pe := (*fs.PathError)(nil); errors.As(err, &pe) && pe.Path == p && fsutil.NotThere(err) {
					absent = append(absent, step+" "+strings.TrimPrefix(p, f.db))
				}
			}
			_, err := f.restore(t, manifest.SettleHooks{
				Lstat: func(p string) (fs.FileInfo, error) {
					fi, err := os.Lstat(p)
					if found("look", p, err); err == nil && fi.IsDir() {
						return fi, os.Remove(p) // gone before the settle's own removal of it
					}
					return fi, err
				},
				Remove:      func(p string) error { err := os.Remove(p); found("removal", p, err); return err },
				Inspect:     func(p string) (fs.FileInfo, error) { inspected = append(inspected, p); return os.Lstat(p) },
				BeforeOpen:  func(string) error { steps = append(steps, "open"); return nil },
				BeforeCheck: func(string) { steps = append(steps, "check") },
			}, "")
			t.Logf("the settle found %q not there, its second look went to %q, its steps were %q; the restore = %v", absent, inspected, steps, err)
			if !slices.Equal(absent, tc.absent) {
				t.Errorf("the settle found %q not there; want %q, each a missing name at its path", absent, tc.absent)
			}
			if want := []string{f.db, f.db + "-wal", f.db + "-shm", f.db + "-journal", f.db + "-migrate.lock", f.db + "-open.lock"}; tc.inOrder && !slices.Equal(inspected, want) {
				t.Errorf("the second look went to %q; want each of the store's paths once, in order: %q", inspected, want)
			}
			if !slices.Equal(steps, []string{"open", "check"}) {
				t.Errorf("the settle's steps were %q; want its open, then its check, once each", steps)
			}
			if err != nil {
				t.Errorf("the restore = %v; want it to complete", err)
			} else if r := readSettled(t, f.db, nil); !slices.Equal(r.paths, settlePaths("snap")) || r.integrity != "ok" || r.probe != "none" {
				t.Errorf("the restored database reads %+v; want the snapshot's tracks alone, integrity ok", r)
			}
		})
	}
}

// errUnreachable matches fs.ErrNotExist, as the error Windows gives for a
// network path it cannot reach does.
var errUnreachable = fmt.Errorf("the network path cannot be reached: %w", fs.ErrNotExist)

// settleSet is the database's file and its three sidecars, the set a full
// restore settles and replaces.
var settleSet = []string{"", "-wal", "-shm", "-journal"}

// midWriteSkip is why a case built on a database left mid-write skips on
// macOS and Windows.
const midWriteSkip = "this case copies a database's files while a write to it is open, which its fixture does on Linux alone"

// settleFix is a case's fixture: its data dir, the database's target there,
// a snapshot of six tracks under snap/ and of a DSD state, the DSD state's
// target, which only a case that sets it restores, and what stands in for the
// removal of each sidecar at the promotion, where a case sets it.
type settleFix struct {
	dir, db, snap, dsd string
	remove             func(path string) error
}

// newSettleFix snapshots a store of six tracks under snap/ and a DSD state,
// removes the store, and has build put the database the restore replaces at
// its target, from a store of six tracks under old/ with a table probe holding
// c1 and c2 and an empty table filler, made in a directory of its own.
func newSettleFix(t *testing.T, build func(t *testing.T, scratch, target string)) *settleFix {
	t.Helper()
	f := &settleFix{dir: resolvedTestDir(t, t.TempDir())}
	f.db = filepath.Join(f.dir, backup.ManifestDBFileName)
	settleStore(t, f.db, "snap")
	dsd := filepath.Join(f.dir, backup.PlayerDSDFileName)
	if err := os.WriteFile(dsd, []byte(aDSDState), 0o600); err != nil {
		t.Fatal(err)
	}
	snap, err := backup.Snapshot(t.Context(), backup.Sources{DataDir: f.dir, ManifestDB: f.db, PlayerDSD: dsd})
	if err != nil {
		t.Fatal(err)
	}
	f.snap = snap
	for _, s := range settleSet {
		if err := os.Remove(f.db + s); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
	}
	scratch := filepath.Join(t.TempDir(), backup.ManifestDBFileName)
	settleStore(t, scratch, "old")
	execSettle(t, scratch, "_pragma=journal_mode(WAL)", `CREATE TABLE probe(id TEXT)`,
		`INSERT INTO probe(id) VALUES ('c1'), ('c2')`, `CREATE TABLE filler(b BLOB)`)
	build(t, scratch, f.db)
	return f
}

// restore restores f's snapshot over its database, over the player's
// identity at player and over its DSD state at f.dsd where each is not
// empty, through hooks and f.remove.
func (f *settleFix) restore(t *testing.T, hooks manifest.SettleHooks, player string) (warns []string, err error) {
	t.Helper()
	t.Cleanup(manifest.SetSettleHooksForTest(hooks))
	err = backup.RestoreWithOptions(f.snap, backup.Targets{ManifestDB: f.db, PlayerUUID: player, PlayerDSD: f.dsd},
		backup.WithRemoveSidecarForTest(backup.RestoreOptions{Warn: func(s string) { warns = append(warns, s) }}, f.remove))
	return warns, err
}

// settleStore makes a bridge store at db holding six tracks under prefix.
func settleStore(t *testing.T, db, prefix string) {
	t.Helper()
	s, err := manifest.OpenStore(db)
	if err != nil {
		t.Fatal(err)
	}
	var tracks []*manifest.Track
	for _, p := range settlePaths(prefix) {
		tracks = append(tracks, &manifest.Track{Path: p, Size: 1000, Album: prefix})
	}
	if err := errors.Join(s.UpsertTrackBatch(t.Context(), tracks), s.Close()); err != nil {
		t.Fatal(err)
	}
}

// settlePaths is the paths of the six tracks under prefix.
func settlePaths(prefix string) []string {
	var out []string
	for i := 0; i < 6; i++ {
		out = append(out, fmt.Sprintf("%s/%02d.flac", prefix, i))
	}
	return out
}

// execSettle runs stmts on db through a connection of its own, opened with
// query, and closes it.
func execSettle(t *testing.T, db, query string, stmts ...string) {
	t.Helper()
	conn, err := sql.Open("sqlite", dsn.File(db, query))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range stmts {
		if _, err = conn.Exec(s); err != nil {
			break
		}
	}
	if err = errors.Join(err, conn.Close()); err != nil {
		t.Fatal(err)
	}
}

// copySettle copies each of a database's files, named by its suffix, to
// another database's.
func copySettle(t *testing.T, from, to string, suffixes ...string) {
	t.Helper()
	for _, s := range suffixes {
		if err := os.WriteFile(to+s, readBytes(t, from+s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// cleanTarget puts the old store at target, closed as a store closes.
func cleanTarget(t *testing.T, scratch, target string) { copySettle(t, scratch, target, "") }

// unfinishedWrite leaves target mid-write in rollback mode: a transaction on a
// one-page cache writes the database's header, rewrites the probe's rows, then
// adds 200 rows of 2 KiB to filler, which spills pages to the main file, and
// the main file and its -journal are copied while it is open. A copy of the two
// must roll back to c1 and c2, leaving no -journal, and the main file alone
// must read otherwise, or the fixture fails.
func unfinishedWrite(t *testing.T, scratch, target string) {
	t.Helper()
	conn, err := sql.Open("sqlite", dsn.File(scratch, "_pragma=journal_mode(DELETE)&_pragma=cache_size(1)"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	tx, err := conn.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, s := range []string{`PRAGMA application_id = 1`, `UPDATE probe SET id = id || '-unfinished'`} {
		if _, err := tx.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 200; i++ {
		if _, err := tx.Exec(`INSERT INTO filler(b) VALUES (zeroblob(2048))`); err != nil {
			t.Fatal(err)
		}
	}
	copySettle(t, scratch, target, "", "-journal")
	journal := readBytes(t, target+"-journal")
	with, alone := readSettled(t, target, []string{"-journal"}), readSettled(t, target, []string{})
	if len(journal) == 0 || journal[0] == 0 || with.probe != "c1,c2" || slices.Contains(with.left, "-journal") || alone.probe == "c1,c2" {
		t.Fatalf("the fixture's -journal holds %d bytes (%x first); a read with it found %+v, without it %+v: want a "+
			"-journal a read rolls back to c1,c2 and removes, and a main file that alone reads otherwise",
			len(journal), journal[:min(len(journal), 1)], with, alone)
	}
}

// walRow puts the old store at target with a row w1 committed into its -wal
// alone: the main file and the -wal are copied while the connection that
// committed it, which checkpoints nothing, is open. A copy of the two must
// read c1, c2 and w1, and the main file alone c1 and c2, or the fixture fails.
func walRow(t *testing.T, scratch, target string) {
	t.Helper()
	conn, err := sql.Open("sqlite", dsn.File(scratch, "_pragma=journal_mode(WAL)&_pragma=wal_autocheckpoint(0)"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	if _, err := conn.Exec(`INSERT INTO probe(id) VALUES ('w1')`); err != nil {
		t.Fatal(err)
	}
	copySettle(t, scratch, target, "", "-wal")
	if with, alone := readSettled(t, target, nil), readSettled(t, target, []string{}); with.probe != "c1,c2,w1" || alone.probe != "c1,c2" {
		t.Fatalf("the fixture read %+v with its -wal and %+v without it; want w1 in the -wal alone", with, alone)
	}
}

// straySidecars leaves no database at target, and beside it a -wal and a
// -shm that are no SQLite files.
func straySidecars(t *testing.T, _, target string) {
	t.Helper()
	for _, s := range []string{"-wal", "-shm"} {
		if err := os.WriteFile(target+s, []byte("stray"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// strayShm puts the old store at target beside a -shm that is no SQLite file.
func strayShm(t *testing.T, scratch, target string) {
	t.Helper()
	cleanTarget(t, scratch, target)
	if err := os.WriteFile(target+"-shm", []byte("stray"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// notSQLite puts a file that is no SQLite database at target.
func notSQLite(t *testing.T, _, target string) {
	t.Helper()
	if err := os.WriteFile(target, []byte(strings.Repeat("not a database\n", 300)), 0o600); err != nil {
		t.Fatal(err)
	}
}

// damagedSchema puts the old store at target with the b-tree type of its
// schema's page (the byte at offset 100) overwritten.
func damagedSchema(t *testing.T, scratch, target string) {
	t.Helper()
	data := readBytes(t, scratch)
	data[100] = 0xff
	if err := os.WriteFile(target, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// journalOf puts the old store at target beside a -journal of n zero bytes,
// which a settle of a copy, opened as the restore's settle opens it, must
// leave in place, or the fixture fails.
func journalOf(n int) func(*testing.T, string, string) {
	return func(t *testing.T, scratch, target string) {
		t.Helper()
		copySettle(t, scratch, target, "")
		if err := os.WriteFile(target+"-journal", make([]byte, n), 0o600); err != nil {
			t.Fatal(err)
		}
		cp := filepath.Join(t.TempDir(), backup.ManifestDBFileName)
		copySettle(t, target, cp, "", "-journal")
		execSettle(t, cp, "mode=rw&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)", `PRAGMA schema_version`,
			`PRAGMA wal_checkpoint(TRUNCATE)`)
		if _, err := os.Lstat(cp + "-journal"); err != nil {
			t.Fatalf("a settle of the fixture's copy left no -journal of %d zero bytes: %v", n, err)
		}
	}
}

// deniedLstat answers name's Lstat with EACCES, counted, and every other
// path's as it is.
func deniedLstat(name string, n *atomic.Int32) func(string) (fs.FileInfo, error) {
	return func(p string) (fs.FileInfo, error) {
		if filepath.Base(p) != name {
			return os.Lstat(p)
		}
		n.Add(1)
		return nil, &fs.PathError{Op: "lstat", Path: p, Err: syscall.EACCES}
	}
}

// countedLstat answers each Lstat as it is, counted.
func countedLstat(n *atomic.Int32) func(string) (fs.FileInfo, error) {
	return func(p string) (fs.FileInfo, error) {
		n.Add(1)
		return os.Lstat(p)
	}
}

// countRenames counts the renames onto db, each failing with EIO where fail
// is set, and passes every other rename through.
func countRenames(t *testing.T, db string, fail bool) *atomic.Int32 {
	t.Helper()
	n := new(atomic.Int32)
	atRename(t, db, func(src, dst string) error {
		if n.Add(1); fail {
			return &os.LinkError{Op: "rename", Old: src, New: dst, Err: syscall.EIO}
		}
		return nil
	})
	return n
}

// atRename runs at at each rename onto db, which fails with at's error and
// otherwise goes on as it would; every other rename passes through.
func atRename(t *testing.T, db string, at func(src, dst string) error) {
	t.Helper()
	var prev func(src, dst string) error
	prev = atomicwrite.SetRenameFuncForTest(func(src, dst string) error {
		if filepath.Clean(dst) == db {
			if err := at(src, dst); err != nil {
				return err
			}
		}
		return prev(src, dst)
	})
	t.Cleanup(func() { atomicwrite.SetRenameFuncForTest(prev) })
}

// plantSidecar makes the file at p holding data where nothing is there, and
// keeps what is there as it is.
func plantSidecar(p string, data []byte) error {
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return nil
	} else if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}

// sidecarsAt is the suffixes of the sidecars of the database at db that an
// Lstat finds.
func sidecarsAt(db string) (out []string) {
	for _, s := range settleSet[1:] {
		if _, err := os.Lstat(db + s); err == nil {
			out = append(out, s)
		}
	}
	return out
}

// setState is each file of the database's set at db: absent, a directory and
// its entries' count, or its bytes' SHA-256.
func setState(t *testing.T, db string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, s := range settleSet {
		fi, err := os.Lstat(db + s)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			out[s] = "absent"
		case err != nil:
			t.Fatal(err)
		case fi.IsDir():
			entries, err := os.ReadDir(db + s)
			if err != nil {
				t.Fatal(err)
			}
			out[s] = fmt.Sprintf("a directory of %d entries", len(entries))
		default:
			out[s] = fmt.Sprintf("%x", sha256.Sum256(readBytes(t, db+s)))
		}
	}
	return out
}

// settled is what a read of a database found: its tracks' paths, its probe
// rows (none where it has no table probe), its integrity_check answer, and
// the sidecars left once the read had closed.
type settled struct {
	paths            []string
	probe, integrity string
	left             []string
}

// readSettled reads db from a copy of it and of the sidecars named (each one
// there, where sidecars is nil), read-write in a directory of its own, so
// that SQLite does with each what the database's next open does.
func readSettled(t *testing.T, db string, sidecars []string) (r settled) {
	t.Helper()
	cp := filepath.Join(t.TempDir(), backup.ManifestDBFileName)
	if sidecars == nil {
		sidecars = sidecarsAt(db)
	}
	copySettle(t, db, cp, append([]string{""}, sidecars...)...)
	conn, err := sql.Open("sqlite", dsn.File(cp, "mode=rw"))
	if err != nil {
		t.Fatal(err)
	}
	ids, err := settleColumn(conn, `SELECT id FROM probe ORDER BY rowid`)
	if r.probe = strings.Join(ids, ","); err != nil {
		r.probe = "error: " + err.Error()
		if strings.Contains(err.Error(), "no such table: probe") {
			r.probe = "none"
		}
	}
	if r.paths, err = settleColumn(conn, `SELECT path FROM tracks ORDER BY path`); err != nil {
		r.paths = []string{"error: " + err.Error()}
	}
	checks, err := settleColumn(conn, `PRAGMA integrity_check`)
	if r.integrity = strings.Join(checks, "; "); err != nil {
		r.integrity = "error: " + err.Error()
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	r.left = sidecarsAt(cp)
	return r
}

// settleColumn is the first column of each row q answers.
func settleColumn(db *sql.DB, q string) (out []string, err error) {
	rows, err := db.Query(q)
	for s := ""; err == nil && rows.Next(); out = append(out, s) {
		err = rows.Scan(&s)
	}
	if rows != nil {
		err = errors.Join(err, rows.Err(), rows.Close())
	}
	return out, err
}

// shmDir puts the old store at target beside a directory at -shm, a sidecar
// that is no regular file.
func shmDir(t *testing.T, scratch, target string) {
	t.Helper()
	cleanTarget(t, scratch, target)
	if err := os.Mkdir(target+"-shm", 0o700); err != nil {
		t.Fatal(err)
	}
}

// unreachableAt is a not-there error at path that the platform also gives for
// a path it cannot reach: on Windows ERROR_BAD_NETPATH, which the platform
// calls unreachable itself, and elsewhere errUnreachable, which the test has
// the platform call unreachable, this error alone.
func unreachableAt(t *testing.T, op, path string) *fs.PathError {
	t.Helper()
	if runtime.GOOS == "windows" {
		return &fs.PathError{Op: op, Path: path, Err: syscall.Errno(53)} // ERROR_BAD_NETPATH
	}
	pe := &fs.PathError{Op: op, Path: path, Err: errUnreachable}
	t.Cleanup(fsutil.SetUnreachableForTest(func(err error) bool { return errors.Is(err, pe) }))
	return pe
}

// kindOf is what a look at an entry found: the error it answered, a link, a
// regular file, or the entry's mode.
func kindOf(fi fs.FileInfo, err error) string {
	switch {
	case err != nil:
		return "error: " + err.Error()
	case fi.Mode()&fs.ModeSymlink != 0:
		return "link"
	case fi.Mode().IsRegular():
		return "file"
	}
	return fi.Mode().String()
}

// observeCopy reads the database at db and its -wal, each copied into dir with
// no fatal failure: a database it cannot copy ends the read, and a -wal it
// cannot copy is said beside what the database alone reads. Every copy, open,
// query, scan, iteration and close error is in its error.
func observeCopy(db, dir string) (r settled, err error) {
	cp := filepath.Join(dir, backup.ManifestDBFileName)
	for _, s := range []string{"", "-wal"} {
		b, cerr := os.ReadFile(db + s)
		if cerr == nil {
			cerr = os.WriteFile(cp+s, b, 0o600)
		}
		if cerr != nil && s == "" {
			return r, fmt.Errorf("copy the database: %w", cerr)
		} else if cerr != nil {
			err = fmt.Errorf("the copy holds the database alone: %w", cerr)
		}
	}
	conn, oerr := sql.Open("sqlite", dsn.File(cp, "mode=rw"))
	if oerr != nil {
		return r, errors.Join(err, oerr)
	}
	ids, perr := settleColumn(conn, `SELECT id FROM probe ORDER BY rowid`)
	paths, terr := settleColumn(conn, `SELECT path FROM tracks ORDER BY path`)
	checks, ierr := settleColumn(conn, `PRAGMA integrity_check`)
	r.probe, r.paths, r.integrity = strings.Join(ids, ","), paths, strings.Join(checks, "; ")
	return r, errors.Join(err, perr, terr, ierr, conn.Close())
}

// walState is what the file at p holds against want, read with no fatal
// failure (readState).
func walState(p string, want []byte) string {
	b, err := os.ReadFile(p)
	return readState(b, err, want)
}

// readState is what a read that answered b and err found against want:
// absent where the name is not there, unreachable, with its cause, where the
// platform cannot reach it, unreadable on any other error, else unchanged,
// empty or changed.
func readState(b []byte, err error, want []byte) string {
	switch {
	case fsutil.NotThere(err):
		return "absent"
	case errors.Is(err, fs.ErrNotExist):
		return "unreachable (" + err.Error() + ")"
	case err != nil:
		return "unreadable (" + err.Error() + ")"
	case string(b) == string(want):
		return "unchanged"
	case len(b) == 0:
		return "empty"
	}
	return "changed"
}
