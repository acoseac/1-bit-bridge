package backup_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/backup"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/updater"
)

// newReadsBox is newRestorableBox with a DSD state in its snapshot and in the
// box, and an install armed in the box, so that a restore that wrote the
// player's state or recorded its store change in the install's marker shows.
func newReadsBox(t *testing.T) *restorableBox {
	t.Helper()
	b := newRestorableBox(t)
	dir := b.src.DataDir
	editManifest(t, b.snap, func(m map[string]any) {
		m["files"] = append(m["files"].([]any), backup.PlayerDSDFileName)
	})
	b.targets.PlayerDSD = filepath.Join(dir, backup.PlayerDSDFileName)
	for p, data := range map[string]string{filepath.Join(b.snap, backup.PlayerDSDFileName): aDSDState, b.targets.PlayerDSD: "the box's DSD state"} {
		if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := updater.SaveState(dir, armedInstall(0)); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{b.targets.PlayerDSD, filepath.Join(dir, "update-state.json")} {
		b.live[p] = readBytes(t, p)
	}
	return b
}

// stagingFiles lists the restore's staging files in dir.
func stagingFiles(t *testing.T, dir string) []string {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(dir, ".bridge-bak-*"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// within is what c gives within 30 s, the test failed for what it waits for
// past that.
func within[T any](t *testing.T, c <-chan T, what string) (v T) {
	t.Helper()
	select {
	case v = <-c:
	case <-time.After(30 * time.Second):
		t.Fatalf("waited 30 s for %s", what)
	}
	return v
}

// stalledRestore is a restore of a box run on a goroutine of its own, one of
// its reads parked (backup.SetRestoreReadHookForTest); madeLate is whether
// that read made a staging file once stopped was set.
type stalledRestore struct {
	parked, ended, release chan struct{}
	free                   func()
	done                   chan error
	answered               bool
	stopped, madeLate      atomic.Bool
}

// startStalled starts b's restore with opts, its read step parked once it is
// at at until free is called. Its cleanup frees the read, waits for the
// restore and the read's worker to end, then puts the hook back.
func startStalled(t *testing.T, b *restorableBox, opts backup.RestoreOptions, step, at string) *stalledRestore {
	t.Helper()
	s := &stalledRestore{parked: make(chan struct{}), ended: make(chan struct{}), release: make(chan struct{}), done: make(chan error, 1)}
	s.free = sync.OnceFunc(func() { close(s.release) })
	var parked, ended sync.Once
	put := backup.SetRestoreReadHookForTest(func(st, a string) {
		first := false
		switch {
		case st == step && a == at:
			parked.Do(func() { first = true; close(s.parked) })
		case st == step && a == "end":
			ended.Do(func() { close(s.ended) })
		case st == step && a == "made" && s.stopped.Load():
			s.madeLate.Store(true)
		}
		if first {
			<-s.release
		}
	})
	t.Cleanup(func() {
		s.free()
		if !s.answered {
			within(t, s.done, "the restore to return")
		}
		within(t, s.ended, "the parked read's worker to end")
		put()
	})
	go func() { s.done <- backup.RestoreWithOptions(b.snap, b.targets, opts) }()
	return s
}

// await is the restore's answer, the test failed unless it comes within a
// few StopWriteBound.
func (s *stalledRestore) await(t *testing.T) error {
	t.Helper()
	select {
	case err := <-s.done:
		s.answered = true
		return err
	case <-time.After(4 * backup.StopWriteBound):
		t.Fatal("the restore did not give up")
	}
	return nil
}

// requireLocksFree fails the test for each lock of b's restore still held:
// bridge.yaml's and the install marker's, each taken at once, the snapshot
// folder's, and the store's lifetime lock, taken by another process (this
// one's own hold could take it again).
func requireLocksFree(t *testing.T, b *restorableBox) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if l, err := updater.LockState(ctx, b.src.DataDir); err != nil || !l.Held() {
		t.Errorf("the install marker's lock after the restore returned: %v", err)
	} else {
		l.Release()
	}
	start := time.Now()
	l, err := config.LockFile(b.src.BridgeYAML)
	if err != nil || time.Since(start) > time.Second {
		t.Errorf("bridge.yaml's lock after the restore returned: %v, in %s", err, time.Since(start))
	}
	if err == nil {
		l.Unlock()
	}
	if held, err := backupsLockHeld(filepath.Dir(b.snap)); held || err != nil {
		t.Errorf("the snapshot folder's lock after the restore returned: held %v, %v", held, err)
	}
	restoreInAnotherProcess(t, b.src.ManifestDB)()
}

// TestARestoreStoppedAtAReadThatDoesNotAnswerWritesNothing: a restore whose
// read of its snapshot stops answering before its first write, each read in
// turn parked, gives that read up StopWriteBound after its stop (backlog
// B927): it answers within its bound, wrapping the stop, naming the read and,
// for a stage, the staging file it was writing, with every lock let go and
// nothing of the destination changed, the install marker's record included;
// a read let go at its answer before the give-up is refused all the same,
// unnamed as one that did not answer; and the read's late answer changes
// nothing either, and leaves no staging file, a stage whose open returns
// after the stop making none. A stage parked with the stages before it
// handed over leaves only its own.
func TestARestoreStoppedAtAReadThatDoesNotAnswerWritesNothing(t *testing.T) {
	for _, tc := range []struct{ step, at string }{
		{"version bridge.db", "begin"},
		{"stat bridge.db", "begin"},
		{"read player-dsd.json", "begin"},
		{"read player-ids.json", "begin"},
		{"stat tokens.json", "begin"},
		{"stage bridge.db", "opened"},
		{"stage bridge.db", "staged"},
		{"stage tokens.json", "staged"},
		// Let go at their answer, before the give-up: bridge.yaml's is the
		// last read, which no later read's own check follows.
		{"read bridge.yaml", "answered"},
		{"stage server.key", "answered"},
	} {
		t.Run(tc.step+" at "+tc.at, func(t *testing.T) {
			b := newReadsBox(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s := startStalled(t, b, backup.RestoreOptions{Context: ctx, Random: bytes.NewReader([]byte{0, 0, 7})}, tc.step, tc.at)
			within(t, s.parked, "the read to park")
			s.stopped.Store(true)
			cancel()
			early := tc.at == "answered"
			if early {
				s.free()
			}
			err := s.await(t)
			_, name, _ := strings.Cut(tc.step, " ")
			if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), filepath.Join(b.snap, name)) ||
				!strings.Contains(err.Error(), "nothing was restored") || strings.Contains(err.Error(), "run the restore again") {
				t.Fatalf("a restore stopped at its %s = %v, want the stop, naming the read, and nothing restored", tc.step, err)
			}
			// Both clauses are looked for past the read's own path, the give-up's
			// right after it: that path and the staging file's hold the test's
			// temp dir, whatever its name.
			_, rest, _ := strings.Cut(err.Error(), filepath.Join(b.snap, name))
			if strings.HasPrefix(rest, ", which did not answer within ") == early || strings.Contains(rest, "that read was writing ") != (tc.at == "staged") {
				t.Errorf("a restore stopped at its %s at %s = %v: want a read given up said so, and its stage named alone", tc.step, tc.at, err)
			}
			left := stagingFiles(t, b.src.DataDir)
			if tc.at == "staged" {
				if len(left) != 1 || !strings.Contains(rest, "that read was writing "+left[0]+",") {
					t.Errorf("staging files %v beside the give-up %q: want the parked stage's alone, named", left, err)
				}
			} else if len(left) != 0 {
				t.Errorf("the restore stopped at its %s left %v", tc.step, left)
			}
			b.requireUntouched(t, left...)
			requireLocksFree(t, b)
			s.free()
			within(t, s.ended, "the parked read's worker to end")
			b.requireUntouched(t)
			if s.madeLate.Load() {
				t.Errorf("the restore's %s made a staging file after the stop", tc.step)
			}
		})
	}
}

// TestARestoreStoppedOnceItsLastReadHasAnsweredRunsToItsEnd: a stop that comes
// after the restore's last read has answered, just before its first write,
// stops nothing: the restore restores everything (backlog B927).
func TestARestoreStoppedOnceItsLastReadHasAnsweredRunsToItsEnd(t *testing.T) {
	b := newReadsBox(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	opts := backup.WithBeforeWritesForTest(backup.RestoreOptions{Context: ctx, Random: bytes.NewReader([]byte{0, 0, 7})}, cancel)
	if err := backup.RestoreWithOptions(b.snap, b.targets, opts); err != nil {
		t.Fatalf("a restore stopped after its last read = %v, want it run to its end", err)
	}
	for name, target := range map[string]string{"tokens.json": b.src.TokensJSON, "server.crt": b.src.ServerCert,
		"server.key": b.src.ServerKey, "bridge.yaml": b.src.BridgeYAML} {
		if got, want := readBytes(t, target), readBytes(t, filepath.Join(b.snap, name)); !bytes.Equal(got, want) {
			t.Errorf("%s holds %q, want the snapshot's %q", name, got, want)
		}
	}
	if hasTable(t, b.src.ManifestDB, "after_snapshot") {
		t.Error("the database is still the live one")
	}
	if id, err := config.ReadPlayerUUID(b.src.DataDir); err != nil || id != snapshotPlayerUUID {
		t.Errorf("the player is %q, %v; want the snapshot's identity", id, err)
	}
	if bytes.Equal(readBytes(t, b.targets.PlayerDSD), b.live[b.targets.PlayerDSD]) {
		t.Error("the DSD state is still the box's")
	}
	if left := stagingFiles(t, b.src.DataDir); len(left) != 0 {
		t.Errorf("the restore left %v", left)
	}
}

// TestADatabaseThatCannotBeReadLeavesTheLiveOneAndItsSidecars: a snapshot
// whose database fails its read refuses the restore with nothing written, the
// live database's -wal and -shm included, which went before the copy until
// backlog B927.
func TestADatabaseThatCannotBeReadLeavesTheLiveOneAndItsSidecars(t *testing.T) {
	b := newReadsBox(t)
	db := filepath.Join(b.snap, backup.ManifestDBFileName)
	if err := os.Remove(db); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(db, 0o700); err != nil {
		t.Fatal(err)
	}
	err := backup.RestoreWithOptions(b.snap, b.targets, backup.RestoreOptions{Random: bytes.NewReader([]byte{0, 0, 7})})
	if err == nil || !strings.Contains(err.Error(), "nothing was restored") {
		t.Fatalf("a restore of a database that cannot be read = %v, want a refusal with nothing restored", err)
	}
	b.requireUntouched(t)
}

// TestARestoreStagesATargetWhoseDirectoryIsNotThereYet: a copy whose target's
// directory is not there is staged in the nearest one that is, and its
// directory made only at the file's turn (backlog B927): the restore
// succeeds, and the same restore stopped at a later read makes no directory
// and leaves no staging file.
func TestARestoreStagesATargetWhoseDirectoryIsNotThereYet(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		b := newReadsBox(t)
		tls := filepath.Join(b.src.DataDir, "tls", "new")
		b.targets.ServerCert, b.targets.ServerKey = filepath.Join(tls, "server.crt"), filepath.Join(tls, "server.key")
		if !stopped {
			if err := backup.RestoreWithOptions(b.snap, b.targets, backup.RestoreOptions{Random: bytes.NewReader([]byte{0, 0, 7})}); err != nil {
				t.Fatalf("a restore into a TLS folder not there yet: %v", err)
			}
			if got, want := readBytes(t, b.targets.ServerKey), readBytes(t, filepath.Join(b.snap, "server.key")); !bytes.Equal(got, want) {
				t.Errorf("server.key holds %q, want the snapshot's %q", got, want)
			}
		} else {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s := startStalled(t, b, backup.RestoreOptions{Context: ctx, Random: bytes.NewReader([]byte{0, 0, 7})}, "read bridge.yaml", "begin")
			within(t, s.parked, "the read to park")
			cancel()
			if err := s.await(t); !errors.Is(err, context.Canceled) {
				t.Fatalf("a restore stopped after its TLS pair's stages = %v, want the stop", err)
			}
			if pathExists(t, filepath.Dir(tls)) {
				t.Error("the stopped restore made the TLS pair's folder")
			}
			b.requireUntouched(t)
		}
		if left := append(stagingFiles(t, b.src.DataDir), stagingFiles(t, tls)...); len(left) != 0 {
			t.Errorf("the restore (stopped %v) left %v", stopped, left)
		}
	}
}

// TestAConfigChangedWhileTheDatabaseIsStagedRefusesTheRestore: the config is
// compared again once the last read has answered, so an edit made while the
// database was staged refuses the restore with nothing restored (backlog
// B927), its caller's ConfigAsRead set and the snapshot without bridge.yaml.
func TestAConfigChangedWhileTheDatabaseIsStagedRefusesTheRestore(t *testing.T) {
	b := newReadsBox(t)
	editManifest(t, b.snap, func(m map[string]any) {
		m["files"] = slices.DeleteFunc(m["files"].([]any), func(v any) bool { return v == "bridge.yaml" })
	})
	opts := backup.RestoreOptions{Random: bytes.NewReader([]byte{0, 0, 7}), ConfigAsRead: b.live[b.src.BridgeYAML]}
	s := startStalled(t, b, opts, "stage bridge.db", "staged")
	within(t, s.parked, "the database's stage to park")
	edited := edit(t, b.src.BridgeYAML)
	s.free()
	if err := s.await(t); err == nil || !strings.Contains(err.Error(), "changed") || !strings.Contains(err.Error(), "nothing was restored") {
		t.Errorf("a restore whose config changed during its database's stage = %v, want a refusal that says so, nothing restored", err)
	}
	b.requireUntouched(t, b.src.BridgeYAML)
	if got := readBytes(t, b.src.BridgeYAML); !bytes.Equal(got, edited) {
		t.Errorf("the restore wrote over the changed bridge.yaml:\n%s", got)
	}
}

// TestAFloorlessSnapshotOfThisBridgeIsRefusedBeforeTheRestoresRecord: a
// snapshot whose manifest says its writer lists the floor beside every player
// UUID, holding a UUID without it, is refused with nothing written, the
// install marker's record and the player's seal included, which were written
// before the refusal until backlog B927.
func TestAFloorlessSnapshotOfThisBridgeIsRefusedBeforeTheRestoresRecord(t *testing.T) {
	b := newReadsBox(t)
	stripSnapshotFloor(t, b.snap, false)
	if err := backup.EnsurePlayerMarker(b.src.DataDir, "player-floor-discarded.json"); err != nil {
		t.Fatal(err)
	}
	seal := filepath.Join(b.src.DataDir, "player-initialized")
	sealed := pathExists(t, seal)
	if sealed {
		b.live[seal] = readBytes(t, seal)
	}
	err := backup.RestoreWithOptions(b.snap, b.targets, backup.RestoreOptions{Random: bytes.NewReader([]byte{0, 0, 7})})
	if err == nil || !strings.Contains(err.Error(), "without player-ids.json") || !strings.Contains(err.Error(), "nothing was restored") {
		t.Fatalf("a restore of a floorless snapshot of this bridge = %v, want its refusal", err)
	}
	b.requireUntouched(t)
	if !sealed && pathExists(t, seal) {
		t.Error("the refused restore completed the player's seal")
	}
}

// TestAManifestThatListsAFileTwiceRestoresItOnce: a file a damaged manifest
// lists twice is staged once and renamed once, no staging file left (backlog
// B927: a second stage would have been left behind, its rename failing).
func TestAManifestThatListsAFileTwiceRestoresItOnce(t *testing.T) {
	b := newReadsBox(t)
	editManifest(t, b.snap, func(m map[string]any) { m["files"] = append(m["files"].([]any), "tokens.json") })
	if err := backup.RestoreWithOptions(b.snap, b.targets, backup.RestoreOptions{Random: bytes.NewReader([]byte{0, 0, 7})}); err != nil {
		t.Fatalf("a restore whose manifest lists tokens.json twice: %v", err)
	}
	if got, want := readBytes(t, b.src.TokensJSON), readBytes(t, filepath.Join(b.snap, "tokens.json")); !bytes.Equal(got, want) {
		t.Errorf("tokens.json holds %q, want the snapshot's %q", got, want)
	}
	if left := stagingFiles(t, b.src.DataDir); len(left) != 0 {
		t.Errorf("the restore left %v", left)
	}
}

// listAnAccountNotHeld lists the console account in b's snapshot, which does
// not hold it, and gives b a live one, answering where the snapshot's goes.
func listAnAccountNotHeld(t *testing.T, b *restorableBox) string {
	t.Helper()
	editManifest(t, b.snap, func(m map[string]any) { m["files"] = append(m["files"].([]any), backup.AdminAuthFileName) })
	b.targets.AdminAuth = filepath.Join(b.src.DataDir, backup.AdminAuthFileName)
	if err := os.WriteFile(b.targets.AdminAuth, []byte(`{"the box's":"account"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	b.live[b.targets.AdminAuth] = readBytes(t, b.targets.AdminAuth)
	return filepath.Join(b.snap, backup.AdminAuthFileName)
}

// appearDuringItsStat restores b with its account's stat parked, runs during
// it, and answers the restore's error.
func appearDuringItsStat(t *testing.T, b *restorableBox, during func()) error {
	t.Helper()
	s := startStalled(t, b, backup.RestoreOptions{Random: bytes.NewReader([]byte{0, 0, 7})}, "stat "+backup.AdminAuthFileName, "begin")
	within(t, s.parked, "the account's stat to park")
	during()
	s.free()
	return s.await(t)
}

// TestAnAccountThatAppearsBetweenItsReadAndItsStatRefusesBeforeAnyWrite: a
// console account the snapshot lists, not there at its read and there at its
// stat, refuses the restore before its first write (backlog B927), nothing of
// the destination changed, the install marker's record and the live account
// included, and every lock let go.
func TestAnAccountThatAppearsBetweenItsReadAndItsStatRefusesBeforeAnyWrite(t *testing.T) {
	b := newReadsBox(t)
	account := listAnAccountNotHeld(t, b)
	err := appearDuringItsStat(t, b, func() {
		if err := os.WriteFile(account, []byte("{}"), 0o600); err != nil {
			t.Error(err)
		}
	})
	if err == nil || !strings.Contains(err.Error(), "the snapshot changed during the restore") || !strings.Contains(err.Error(), "nothing was restored") {
		t.Errorf("a restore whose account appeared after its read = %v, want its refusal with nothing restored", err)
	}
	b.requireUntouched(t)
	requireLocksFree(t, b)
}

// TestAConfigChangeOutranksAnAccountThatAppeared: a config changed during
// the reads, beside an account that appeared after its read, refuses the
// restore as the config's change, which the account's refusal comes after.
func TestAConfigChangeOutranksAnAccountThatAppeared(t *testing.T) {
	b := newReadsBox(t)
	account := listAnAccountNotHeld(t, b)
	var edited []byte
	err := appearDuringItsStat(t, b, func() {
		edited = edit(t, b.src.BridgeYAML)
		if err := os.WriteFile(account, []byte("{}"), 0o600); err != nil {
			t.Error(err)
		}
	})
	if !errors.Is(err, config.ErrChangedInTurn) || strings.Contains(err.Error(), "the snapshot changed during the restore") {
		t.Errorf("a restore whose config changed and whose account appeared = %v, want the config's change", err)
	}
	b.requireUntouched(t, b.src.BridgeYAML)
	if got := readBytes(t, b.src.BridgeYAML); !bytes.Equal(got, edited) {
		t.Errorf("the restore wrote over the changed bridge.yaml:\n%s", got)
	}
}

// TestAListedAccountTheSnapshotDoesNotHoldIsSkipped: an account the snapshot
// lists and holds at neither its read nor its stat is skipped: the restore
// restores the rest, and the live account keeps its bytes.
func TestAListedAccountTheSnapshotDoesNotHoldIsSkipped(t *testing.T) {
	b := newReadsBox(t)
	listAnAccountNotHeld(t, b)
	if err := backup.RestoreWithOptions(b.snap, b.targets, backup.RestoreOptions{Random: bytes.NewReader([]byte{0, 0, 7})}); err != nil {
		t.Fatalf("a restore of a snapshot listing an account it does not hold: %v", err)
	}
	if got, want := readBytes(t, b.src.TokensJSON), readBytes(t, filepath.Join(b.snap, "tokens.json")); !bytes.Equal(got, want) {
		t.Errorf("tokens.json holds %q, want the snapshot's %q", got, want)
	}
	if got := readBytes(t, b.targets.AdminAuth); !bytes.Equal(got, b.live[b.targets.AdminAuth]) {
		t.Errorf("the live account holds %q, want its own bytes", got)
	}
}
