package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/backup"
	"github.com/acoseac/1-bit-bridge/internal/backup/backuptest"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/packaging"
)

// menuBackupFixture holds an isolated initialized bridge install on resolved
// paths for driving sequential in-process serves (through actStartNow or
// serveCmd) over one data directory and backups folder.
type menuBackupFixture struct {
	dir     string
	libDir  string
	dataDir string
	cfgPath string
	root    string

	baseHolds int64
}

// newMenuBackupFixture builds a fresh initialized install with a real SQLite
// manifest database, offline-safe settings, and enabled backup cadence.
func newMenuBackupFixture(t *testing.T) *menuBackupFixture {
	t.Helper()
	dir, err := fsutil.ResolveLinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	libDir := filepath.Join(dir, "library")
	dataDir := filepath.Join(dir, "data")
	if err := os.MkdirAll(libDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	backuptest.WriteSource(t, manifest.DefaultDBPath(dataDir))
	return &menuBackupFixture{
		dir:       dir,
		libDir:    libDir,
		dataDir:   dataDir,
		cfgPath:   filepath.Join(dir, "bridge.yaml"),
		root:      filepath.Join(dataDir, backup.BackupsDirName),
		baseHolds: backup.ActiveHoldsForTest(),
	}
}

// writeConfig writes bridge.yaml pointing at the given listeners and optional
// extra YAML block (such as backup cadence settings).
func (fx *menuBackupFixture) writeConfig(t *testing.T, listenAddr, adminAddr, extra string) {
	t.Helper()
	body := fmt.Sprintf(
		"libraryRoots:\n  - %s\ndataDir: %s\nlistenAddress: %s\nadminAddress: %s\n"+
			"disableHttp3: true\nmdns:\n  enabled: false\ntailscale:\n  mode: disabled\n"+
			"enrich:\n  enabled: false\nupdate:\n  checkEnabled: false\noutput:\n  mpd: off\n%s",
		yamlStr(fx.libDir), yamlStr(fx.dataDir), yamlStr(listenAddr), yamlStr(adminAddr), extra,
	)
	if err := os.WriteFile(fx.cfgPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// drainHolds registers cleanup that waits for every backup hold and release
// created during the test to finish and return ActiveHoldsForTest to baseline.
// Register after global seam restores and before serve launches so LIFO runs
// serve drains first, then hold drains, then seam restores.
func (fx *menuBackupFixture) drainHolds(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		awaitHoldsLetGo(t, fx.root)
		deadline := time.Now().Add(30 * time.Second)
		for backup.ActiveHoldsForTest() > fx.baseHolds || backup.ActiveReleasesForTest() > 0 {
			if time.Now().After(deadline) {
				t.Errorf("backup holds did not return to baseline: activeHolds=%d (base %d), activeReleases=%d",
					backup.ActiveHoldsForTest(), fx.baseHolds, backup.ActiveReleasesForTest())
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	})
}

// menuServeRun records one real serve lifecycle launched through actStartNow
// (via runServeForMenu) or serveCmd.
type menuServeRun struct {
	servedBridge
	serveCode  *atomic.Int64
	actionCode *atomic.Int64
}

// stopAndJoin cancels the serve, waits boundedly for exit, and returns both
// runServe's exit code and (for menu launches) actStartNow's return code.
func (r *menuServeRun) stopAndJoin(t *testing.T) (serveCode, actionCode int) {
	t.Helper()
	r.stop()
	select {
	case <-r.exited:
	case <-serveDrainGiveUp(t):
		t.Fatalf("serve did not shut down before deadline\nstdout:\n%s\nstderr:\n%s\nstacks:\n%s",
			r.stdout.String(), r.stderr.String(), serveStacks())
	}
	return int(r.serveCode.Load()), int(r.actionCode.Load())
}

// startMenuServe runs one real serve lifecycle through the start the menu
// offers (actStartNow) and runServeForMenu, preserving every option
// actStartNow supplies while injecting fresh loopback listeners and deriving a
// cancellable child of actStartNow's own signal context. Each of with may add
// to those options before serve takes them. runServeForMenu, and the updater
// the start keeps, are put back once that serve has ended.
func (fx *menuBackupFixture) startMenuServe(t *testing.T, extraYAML string, releaseAll func(), with ...func(*serveOpts)) *menuServeRun {
	t.Helper()
	lan, admin := holdLoopback(t), holdLoopback(t)
	fx.writeConfig(t, lan.addr, admin.addr, extraYAML)

	serveCode := &atomic.Int64{}
	serveCode.Store(-999)
	actionCode := &atomic.Int64{}
	actionCode.Store(-999)

	var seenCtxErr atomic.Value
	orig, last := runServeForMenu, menuUpdater
	t.Cleanup(func() { runServeForMenu, menuUpdater = orig, last })
	state := menuState{
		initialized: true,
		cfgPath:     fx.cfgPath,
		kind:        packaging.KindNone,
	}
	start := menuAction(t, state, '1')

	b := launchServe(t, func(harnessCtx context.Context, stdout, stderr io.Writer) int {
		runServeForMenu = func(menuCtx context.Context, opts serveOpts, out, errW io.Writer) int {
			if err := menuCtx.Err(); err != nil {
				seenCtxErr.Store(err)
			}
			childCtx, childCancel := context.WithCancel(menuCtx)
			defer childCancel()
			stopRelay := context.AfterFunc(harnessCtx, childCancel)
			defer stopRelay()
			opts.lanListener = lan.ln
			opts.adminListener = admin.ln
			for _, add := range with {
				add(&opts)
			}
			code := runServe(childCtx, opts, out, errW)
			serveCode.Store(int64(code))
			return code
		}
		ac := start(context.Background(), bufio.NewReader(strings.NewReader("")), stdout, stderr, state)
		actionCode.Store(int64(ac))
		return int(serveCode.Load())
	}, func(_ context.CancelFunc, _ <-chan struct{}) {
		if releaseAll != nil {
			t.Cleanup(releaseAll)
		}
	})
	if err, ok := seenCtxErr.Load().(error); ok && err != nil {
		t.Fatalf("actStartNow passed an already-cancelled ctx: %v", err)
	}
	return &menuServeRun{servedBridge: b, serveCode: serveCode, actionCode: actionCode}
}

// startCLIServe runs one real non-menu serve lifecycle through runServe (as
// serveCmd invokes it, with no launcher origin), injecting fresh loopback
// listeners.
func (fx *menuBackupFixture) startCLIServe(t *testing.T, extraYAML string, releaseAll func()) *menuServeRun {
	t.Helper()
	lan, admin := holdLoopback(t), holdLoopback(t)
	fx.writeConfig(t, lan.addr, admin.addr, extraYAML)

	serveCode := &atomic.Int64{}
	serveCode.Store(-999)
	actionCode := &atomic.Int64{}
	actionCode.Store(0)

	b := launchServe(t, func(ctx context.Context, stdout, stderr io.Writer) int {
		code := runServe(ctx, serveOpts{
			configPath:    fx.cfgPath,
			lanListener:   lan.ln,
			adminListener: admin.ln,
		}, stdout, stderr)
		serveCode.Store(int64(code))
		return code
	}, func(_ context.CancelFunc, _ <-chan struct{}) {
		if releaseAll != nil {
			t.Cleanup(releaseAll)
		}
	})
	return &menuServeRun{servedBridge: b, serveCode: serveCode, actionCode: actionCode}
}

// waitForOutput polls buf until substr appears, failing boundedly.
func waitForOutput(t *testing.T, buf *safeBuffer, substr, label string, other *safeBuffer) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !strings.Contains(buf.String(), substr) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s (%q)\nwatched:\n%s\nother:\n%s",
				label, substr, buf.String(), other.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waitChan waits boundedly for ch to close.
func waitChan(t *testing.T, ch <-chan struct{}, what string, bound time.Duration) {
	t.Helper()
	timer := time.NewTimer(bound)
	defer timer.Stop()
	select {
	case <-ch:
	case <-timer.C:
		t.Fatalf("timed out after %s waiting for %s", bound, what)
	}
}

// waitHoldsClear waits boundedly until StuckCheckHere clears and ActiveHolds
// returns to base.
func waitHoldsClear(t *testing.T, root string, base int64) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		_, held := backup.StuckCheckHere(root)
		if !held && backup.ActiveHoldsForTest() <= base && backup.ActiveReleasesForTest() == 0 {
			return
		}
		if time.Now().After(deadline) {
			s, _ := backup.StuckCheckHere(root)
			t.Fatalf("holds did not clear: stuck=%+v held=%v activeHolds=%d (base %d) activeReleases=%d",
				s, held, backup.ActiveHoldsForTest(), base, backup.ActiveReleasesForTest())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// readStatusNow reads backup.ReadStatus boundedly.
func readStatusNow(t *testing.T, root string) backup.Status {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	st, err := backup.ReadStatus(ctx, root)
	if err != nil {
		t.Fatalf("ReadStatus(%s): %v", root, err)
	}
	return st
}

// dueIn reports whether status publishes a next pass within an hour of want
// from now.
func dueIn(status *sweepStatus[struct{}], want time.Duration) bool {
	_, _, _, next, _ := status.snapshot()
	until := time.Until(next)
	return until > want-time.Hour && until <= want+time.Hour
}

// TestSingleServeCLIBackupHoldUnchanged establishes the baseline single-serve
// CLI behaviour: ordinary startup/shutdown works, and a single non-menu CLI
// serve encountering a local given-up verification keeps the standard B653
// refusal and skip rules unchanged.
func TestSingleServeCLIBackupHoldUnchanged(t *testing.T) {
	t.Run("ordinary startup and shutdown", func(t *testing.T) {
		fx := newMenuBackupFixture(t)
		fx.drainHolds(t)
		r := fx.startCLIServe(t, "", nil)
		waitForOutput(t, r.stdout, "backup (startup): verified ", "startup verified line", r.stderr)
		code, _ := r.stopAndJoin(t)
		if code != 0 {
			t.Fatalf("serve exit code = %d, want 0\nstderr:\n%s", code, r.stderr.String())
		}
		st := readStatusNow(t, fx.root)
		if len(st.Snapshots) != 1 || st.Snapshots[0].Verdict.DatabaseState != backup.StateVerified {
			t.Fatalf("snapshots = %+v, want 1 VERIFIED", st.Snapshots)
		}
	})

	t.Run("local given-up check keeps ordinary CLI refusal", func(t *testing.T) {
		fx := newMenuBackupFixture(t)
		src := backup.Sources{DataDir: fx.dataDir, ManifestDB: manifest.DefaultDBPath(fx.dataDir)}
		capSnap, err := backup.CaptureSnapshot(context.Background(), src)
		if err != nil {
			t.Fatal(err)
		}
		snapDir, err := fsutil.ResolveLinks(capSnap.Dir)
		if err != nil {
			t.Fatal(err)
		}
		snapName := filepath.Base(snapDir)

		gate := gateGivenUpSteps(t, fx.root, snapName)
		var graceAt time.Time
		graceEntered := make(chan struct{})
		var graceOnce sync.Once
		t.Cleanup(backup.SetCheckGraceForTest(func(d string) <-chan struct{} {
			if d == snapDir {
				graceOnce.Do(func() {
					graceAt = time.Now()
					close(graceEntered)
				})
			}
			return nil
		}))
		checkEntered := make(chan struct{})
		checkRelease := make(chan struct{})
		var parkOnce, relOnce sync.Once
		release := func() {
			relOnce.Do(func() {
				close(checkRelease)
				gate.FireAll()
			})
		}
		t.Cleanup(backup.SetOnCheckEntryForTest(func(d string) {
			if d == snapDir {
				parkOnce.Do(func() {
					close(checkEntered)
					<-checkRelease
				})
			}
		}))
		workerAnswered := make(chan struct{})
		workerEnded := make(chan struct{})
		var ansOnce, endOnce sync.Once
		t.Cleanup(backup.SetVerifyHandoffForTest(func(d string) {
			if filepath.Base(d) == snapName && filepath.Dir(d) == fx.root {
				ansOnce.Do(func() { close(workerAnswered) })
			}
		}, nil))
		t.Cleanup(backup.SetOnVerifyEndForTest(func(d string) {
			if filepath.Base(d) == snapName && filepath.Dir(d) == fx.root {
				endOnce.Do(func() { close(workerEnded) })
			}
		}))
		fx.drainHolds(t)

		vctx, vcancel := context.WithCancel(context.Background())
		vdone := make(chan struct{})
		drainLoopOnCleanup(t, vcancel, vdone, "cli fixture verification")
		t.Cleanup(release)

		vRes := make(chan backup.Result, 1)
		go func() {
			defer close(vdone)
			vRes <- backup.FinishCapture(vctx, capSnap, func() int { return 7 }, backup.VerifyOptions{BackupsRoot: fx.root})
		}()

		waitChan(t, checkEntered, "fixture check entry", 15*time.Second)
		vcancel()
		waitChan(t, graceEntered, "fixture grace entry", 15*time.Second)
		waitChan(t, gate.Entered(stepOfIncomplete), "fixture incomplete write entry", 15*time.Second)
		enteredAt, ok := gate.EnteredAt(stepOfIncomplete)
		if !ok {
			t.Fatal("stepOfIncomplete did not record EnteredAt")
		}
		if d := enteredAt.Sub(graceAt); d > 3*(backup.StopWriteBound/2) {
			t.Fatalf("give-up took %s from grace entry, want <= %s", d, 3*(backup.StopWriteBound/2))
		}
		waitChan(t, workerAnswered, "fixture worker answer", 15*time.Second)
		res := <-vRes
		if !errors.Is(res.VerifyErr, backup.ErrCheckGivenUp) {
			t.Fatalf("fixture verify err = %v, want ErrCheckGivenUp", res.VerifyErr)
		}
		if !res.Verify.RecordRead || res.Verify.Record.DatabaseState != backup.StateIncomplete {
			t.Fatalf("fixture record = read:%v %+v, want readable INCOMPLETE", res.Verify.RecordRead, res.Verify.Record)
		}
		if s, held := backup.StuckCheckHere(fx.root); !held || s.Snapshot != snapName || s.Step != "its check" {
			t.Fatalf("stuck = %+v held=%v, want snapshot %s step its check", s, held, snapName)
		}

		// Launch a single non-menu CLI serve while the local mark stands.
		r := fx.startCLIServe(t, "", release)
		wantRefusal := fmt.Sprintf("backup (startup): %s owes its check, which was not begun: %s (snapshot %s, given up in its check at ",
			snapDir, backup.ErrCheckStillRunning.Error(), snapName)
		waitForOutput(t, r.stderr, wantRefusal, "single-serve CLI refusal", r.stdout)

		// Release the local hold while the CLI serve is still up; CLI serve
		// must NOT manufacture a menu-only recovery pass, and snapshot stays INCOMPLETE.
		release()
		waitChan(t, workerEnded, "fixture worker end", 15*time.Second)
		waitHoldsClear(t, fx.root, fx.baseHolds)

		code, _ := r.stopAndJoin(t)
		if code != 0 {
			t.Fatalf("CLI serve exit code = %d, want 0\nstderr:\n%s", code, r.stderr.String())
		}
		st := readStatusNow(t, fx.root)
		if len(st.Snapshots) != 1 {
			t.Fatalf("snapshots = %d, want 1", len(st.Snapshots))
		}
		if st.Snapshots[0].Verdict.DatabaseState != backup.StateIncomplete {
			t.Fatalf("CLI serve changed snapshot verdict to %s, want unchanged INCOMPLETE", st.Snapshots[0].Verdict.DatabaseState)
		}
		if strings.Contains(r.stdout.String(), "verifying it in place") {
			t.Fatalf("CLI serve unexpectedly started in-place verification:\nstdout:\n%s\nstderr:\n%s", r.stdout.String(), r.stderr.String())
		}
	})
}

// TestMenuRestartRecoversBackupBootAfterEarlierHoldEnds exercises two real
// serve lifecycles in one process through actStartNow and runServeForMenu
// when the first serve's startup verification is given up in its check while
// stopped, and then finishes after the second serve starts. The second serve
// explains the wait once while parked, keeps exclusion intact (no capture or
// concurrent check), and after genuine release verifies the original
// INCOMPLETE snapshot in place exactly once with a successful read-back.
func TestMenuRestartRecoversBackupBootAfterEarlierHoldEnds(t *testing.T) {
	fx := newMenuBackupFixture(t)
	gate := gateGivenUpSteps(t, fx.root, "")

	var firstSnap atomic.Value
	var graceAt time.Time
	graceEntered := make(chan struct{})
	var graceOnce sync.Once
	t.Cleanup(backup.SetCheckGraceForTest(func(d string) <-chan struct{} {
		if filepath.Dir(d) == fx.root {
			graceOnce.Do(func() {
				graceAt = time.Now()
				close(graceEntered)
			})
		}
		return nil
	}))

	checkEntered := make(chan struct{})
	checkRelease := make(chan struct{})
	var parkOnce, relOnce, abortOnce sync.Once
	releaseCheck := func() {
		relOnce.Do(func() {
			close(checkRelease)
		})
	}
	abortAll := func() {
		abortOnce.Do(func() {
			releaseCheck()
			gate.FireAll()
		})
	}
	var checkCount atomic.Int32
	t.Cleanup(backup.SetOnCheckEntryForTest(func(d string) {
		if filepath.Dir(d) != fx.root {
			return
		}
		if checkCount.Add(1) == 1 {
			firstSnap.Store(d)
			parkOnce.Do(func() {
				close(checkEntered)
				<-checkRelease
			})
		}
	}))

	workerAnswered := make(chan struct{})
	var callerExpired atomic.Bool
	workerEnded := make(chan struct{})
	var ansOnce, endOnce sync.Once
	t.Cleanup(backup.SetVerifyHandoffForTest(func(d string) {
		if filepath.Dir(d) == fx.root {
			ansOnce.Do(func() { close(workerAnswered) })
		}
	}, func(d string) {
		if filepath.Dir(d) == fx.root {
			callerExpired.Store(true)
		}
	}))
	t.Cleanup(backup.SetOnVerifyEndForTest(func(d string) {
		if filepath.Dir(d) == fx.root {
			endOnce.Do(func() { close(workerEnded) })
		}
	}))
	fx.drainHolds(t)

	// Serve 1 via actStartNow.
	s1 := fx.startMenuServe(t, "", abortAll)
	waitChan(t, checkEntered, "serve 1 check entry", 15*time.Second)
	snap1Dir := firstSnap.Load().(string)
	snap1Name := filepath.Base(snap1Dir)

	// Stop Serve 1 while check remains parked.
	s1.stop()
	waitChan(t, graceEntered, "serve 1 grace entry", 15*time.Second)
	waitChan(t, gate.Entered(stepOfIncomplete), "serve 1 incomplete write entry", 15*time.Second)
	enteredAt, ok := gate.EnteredAt(stepOfIncomplete)
	if !ok {
		t.Fatal("stepOfIncomplete missing EnteredAt")
	}
	if giveUpDur := enteredAt.Sub(graceAt); giveUpDur > 3*(backup.StopWriteBound/2) {
		t.Fatalf("give-up duration = %s, want <= %s", giveUpDur, 3*(backup.StopWriteBound/2))
	}
	waitChan(t, workerAnswered, "serve 1 worker answer", 15*time.Second)
	if callerExpired.Load() {
		t.Fatal("serve 1 caller expired before worker answered recovery INCOMPLETE")
	}
	s1Code, a1Code := s1.stopAndJoin(t)
	if s1Code != 0 || a1Code != -1 {
		t.Fatalf("serve 1 codes = (%d, %d), want (0, -1)\nstderr:\n%s", s1Code, a1Code, s1.stderr.String())
	}
	for _, step := range []string{stepOfReadRecord, stepOfIncomplete, stepOfReadBack} {
		select {
		case <-gate.Entered(step):
		default:
			t.Fatalf("expected step gate %q to have been entered", step)
		}
	}
	select {
	case <-workerEnded:
		t.Fatal("serve 1 worker ended before check park was released")
	default:
	}
	stuck, held := backup.StuckCheckHere(fx.root)
	if !held || stuck.Snapshot != snap1Name || stuck.Step != "its check" {
		t.Fatalf("stuck = %+v held=%v, want snapshot %s step its check", stuck, held, snap1Name)
	}
	if h := backup.ActiveHoldsForTest(); h <= fx.baseHolds {
		t.Fatalf("ActiveHoldsForTest() = %d, want > %d", h, fx.baseHolds)
	}
	st1 := readStatusNow(t, fx.root)
	if len(st1.Snapshots) != 1 || st1.Snapshots[0].Verdict.DatabaseState != backup.StateIncomplete || st1.Snapshots[0].Owned {
		t.Fatalf("after serve 1 stop: status = %+v, want 1 INCOMPLETE Owned=false", st1.Snapshots)
	}

	// Start Serve 2 via actStartNow BEFORE releasing Serve 1's parked check.
	s2 := fx.startMenuServe(t, "", abortAll)
	// Serve 2 must explain the wait once while parked (not give up permanently
	// with the generic refusal).
	wantWait := fmt.Sprintf("backup (startup): waiting to reconsider the startup backup until an earlier run's verification of %s (given up in its check at ", snap1Name)
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(s2.stderr.String(), wantWait) {
		if strings.Contains(s2.stderr.String(), "owes its check, which was not begun:") {
			t.Fatalf("serve 2 gave up with the generic refusal instead of waiting to reconsider:\nstdout:\n%s\nstderr:\n%s",
				s2.stdout.String(), s2.stderr.String())
		}
		if time.Now().After(deadline) {
			t.Fatalf("serve 2 did not explain the wait (%q)\nstdout:\n%s\nstderr:\n%s",
				wantWait, s2.stdout.String(), s2.stderr.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := strings.Count(s2.stderr.String(), "waiting to reconsider the startup backup"); got != 1 {
		t.Fatalf("wait explanation count = %d, want 1\nstderr:\n%s", got, s2.stderr.String())
	}
	if got := len(snapshotDirs(t, fx.root)); got != 1 {
		t.Fatalf("snapshot count while parked = %d, want 1", got)
	}
	if got := checkCount.Load(); got != 1 {
		t.Fatalf("concurrent check count while parked = %d, want 1", got)
	}

	// Release Serve 1's check; Serve 2 must verify snap1 in place exactly once.
	releaseCheck()
	waitChan(t, workerEnded, "serve 1 worker end", 15*time.Second)
	waitForOutput(t, s2.stdout, "backup (startup): verified "+snap1Dir+": database VERIFIED, files VERIFIED", "serve 2 recovered in-place verification", s2.stderr)

	s2Code, a2Code := s2.stopAndJoin(t)
	if s2Code != 0 || a2Code != -1 {
		t.Fatalf("serve 2 codes = (%d, %d), want (0, -1)\nstderr:\n%s", s2Code, a2Code, s2.stderr.String())
	}
	waitHoldsClear(t, fx.root, fx.baseHolds)

	if !strings.Contains(s2.stdout.String(), "backup (startup): "+snap1Dir+" owes its check: verifying it in place of a new snapshot") {
		t.Fatalf("expected in-place verification line:\nstdout:\n%s", s2.stdout.String())
	}
	if got := strings.Count(s2.stdout.String(), "backup (startup): verified "+snap1Dir); got != 1 {
		t.Fatalf("verified line count = %d, want 1\nstdout:\n%s", got, s2.stdout.String())
	}
	if strings.Contains(s2.stderr.String(), "could not be read back") {
		t.Fatalf("unexpected read-back failure:\nstderr:\n%s", s2.stderr.String())
	}

	st2 := readStatusNow(t, fx.root)
	if len(st2.Snapshots) != 1 {
		t.Fatalf("final snapshot count = %d, want 1 (no extra capture)", len(st2.Snapshots))
	}
	if st2.Snapshots[0].DirName != snap1Name || st2.Snapshots[0].Verdict.DatabaseState != backup.StateVerified || st2.Snapshots[0].Verdict.FilesState != backup.StateVerified {
		t.Fatalf("final snapshot = %+v, want %s VERIFIED/VERIFIED", st2.Snapshots[0], snap1Name)
	}
	if got := checkCount.Load(); got != 2 {
		t.Fatalf("total check count = %d, want 2 (1 parked + 1 recovered)", got)
	}
}

// TestMenuRestartBackupBootOutcomes covers the remaining startup outcomes on
// launcher menu re-entry:
//   - marked PENDING at first manifest read (Outcome 2) reconsiders after release
//     and verifies the original snapshot in place;
//   - FAILED database stalled in verification's prune (Outcome 3) reconsiders
//     after release and captures a fresh verified replacement snapshot;
//   - recent VERIFIED stalled in verification's prune (Outcome 4) skips
//     immediately while the hold still stands;
//   - answered listing error reaching the capture guard preserves listing-error
//     reporting, waits for release, then reconsiders fresh status;
//   - a distinct recent VERIFIED snapshot planted during the wait makes
//     post-release reconsideration skip without verifying or capturing;
//   - markless live owner keeps ordinary queued-or-under-way skip;
//   - cancellation while parked exits cleanly without waiting on the hold;
//   - exclusion stays intact for Claim, VerifySnapshot, Prune and Restore while
//     parked, and restores / standalone prunes / unrelated local holds are never
//     deferred as earlier launcher verifications.
func TestMenuRestartBackupBootOutcomes(t *testing.T) {
	t.Run("outcome 2 marked PENDING verifies in place after release", func(t *testing.T) {
		fx := newMenuBackupFixture(t)
		gate, restoreGate := backup.SetStepGateForTest(fx.root, "", stepOfReadRecord)
		t.Cleanup(restoreGate)

		readEntered := make(chan struct{})
		readRelease := make(chan struct{})
		var parkOnce, relOnce, abortOnce sync.Once
		releaseRead := func() { relOnce.Do(func() { close(readRelease) }) }
		abortAll := func() {
			abortOnce.Do(func() {
				releaseRead()
				gate.FireAll()
			})
		}
		t.Cleanup(backup.SetOnManifestReadForTest(func(p string) {
			if filepath.Dir(filepath.Dir(p)) != fx.root {
				return
			}
			parkOnce.Do(func() {
				close(readEntered)
				<-readRelease
			})
		}))
		workerEnded := make(chan struct{})
		var endOnce sync.Once
		t.Cleanup(backup.SetOnVerifyEndForTest(func(d string) {
			if filepath.Dir(d) == fx.root {
				endOnce.Do(func() { close(workerEnded) })
			}
		}))
		fx.drainHolds(t)

		s1 := fx.startMenuServe(t, "", abortAll)
		waitChan(t, readEntered, "outcome 2 manifest read entry", 15*time.Second)
		waitChan(t, gate.Entered(stepOfReadRecord), "outcome 2 gate entry", 15*time.Second)
		s1.stop()
		gate.Fire(stepOfReadRecord)
		s1Code, a1Code := s1.stopAndJoin(t)
		if s1Code != 0 || a1Code != -1 {
			t.Fatalf("serve 1 codes = (%d, %d), want (0, -1)", s1Code, a1Code)
		}
		st1 := readStatusNow(t, fx.root)
		if len(st1.Snapshots) != 1 || st1.Snapshots[0].Verdict.DatabaseState != backup.StatePending || !st1.Snapshots[0].Owned {
			t.Fatalf("outcome 2 pre-serve2: snaps=%+v, want 1 PENDING Owned=true", st1.Snapshots)
		}
		snap1Name := st1.Snapshots[0].DirName
		snap1Dir := filepath.Join(fx.root, snap1Name)

		s2 := fx.startMenuServe(t, "", abortAll)
		wantWait := fmt.Sprintf("backup (startup): waiting to reconsider the startup backup until an earlier run's verification of %s (given up in %s at ", snap1Name, stepOfReadRecord)
		waitForOutput(t, s2.stderr, wantWait, "outcome 2 wait line", s2.stdout)
		if strings.Contains(s2.stdout.String(), "has its check queued or under way") {
			t.Fatalf("outcome 2 falsely reported queued-or-under-way:\nstdout:\n%s", s2.stdout.String())
		}

		// Isolate the fired first-invocation gate before releasing Serve 1's
		// parked manifest read so Serve 2's recovered verification sees an
		// unfired production bound.
		restoreGate()
		releaseRead()
		waitChan(t, workerEnded, "outcome 2 worker end", 15*time.Second)
		waitForOutput(t, s2.stdout, "backup (startup): verified "+snap1Dir, "outcome 2 recovered verify", s2.stderr)

		s2Code, a2Code := s2.stopAndJoin(t)
		if s2Code != 0 || a2Code != -1 {
			t.Fatalf("serve 2 codes = (%d, %d), want (0, -1)", s2Code, a2Code)
		}
		waitHoldsClear(t, fx.root, fx.baseHolds)
		st2 := readStatusNow(t, fx.root)
		if len(st2.Snapshots) != 1 || st2.Snapshots[0].DirName != snap1Name || st2.Snapshots[0].Verdict.DatabaseState != backup.StateVerified {
			t.Fatalf("outcome 2 final = %+v, want %s VERIFIED", st2.Snapshots, snap1Name)
		}
	})

	t.Run("outcome 3 FAILED database stalled in prune captures replacement after release", func(t *testing.T) {
		fx := newMenuBackupFixture(t)
		const stepOfPrune = "the prune after it"
		gate, restoreGate := backup.SetStepGateForTest(fx.root, "", stepOfReadRecord, stepOfWrite, stepOfPrune, stepOfReadBack)
		t.Cleanup(restoreGate)

		var firstSnap atomic.Value
		var corruptOnce sync.Once
		t.Cleanup(backup.SetOnCheckEntryForTest(func(d string) {
			if filepath.Dir(d) != fx.root {
				return
			}
			corruptOnce.Do(func() {
				firstSnap.Store(d)
				dbPath := filepath.Join(d, backup.ManifestDBFileName)
				b, err := os.ReadFile(dbPath)
				if err == nil && len(b) > 0 {
					b[0] ^= 0xFF
					_ = os.WriteFile(dbPath, b, 0o600)
				}
			})
		}))
		pruneEntered := make(chan struct{})
		pruneRelease := make(chan struct{})
		var pruneOnce, relOnce, abortOnce sync.Once
		releasePrune := func() { relOnce.Do(func() { close(pruneRelease) }) }
		abortAll := func() {
			abortOnce.Do(func() {
				releasePrune()
				gate.FireAll()
			})
		}
		t.Cleanup(backup.SetOnPruneForTest(func() {
			pruneOnce.Do(func() {
				close(pruneEntered)
				<-pruneRelease
			})
		}))
		workerEnded := make(chan struct{})
		var endOnce sync.Once
		t.Cleanup(backup.SetOnVerifyEndForTest(func(d string) {
			if filepath.Dir(d) == fx.root {
				endOnce.Do(func() { close(workerEnded) })
			}
		}))
		fx.drainHolds(t)

		s1 := fx.startMenuServe(t, "", abortAll)
		waitChan(t, pruneEntered, "outcome 3 prune entry", 15*time.Second)
		waitChan(t, gate.Entered(stepOfPrune), "outcome 3 prune gate entry", 15*time.Second)
		snap1Name := filepath.Base(firstSnap.Load().(string))
		s1.stop()
		gate.Fire(stepOfPrune)
		s1Code, a1Code := s1.stopAndJoin(t)
		if s1Code != 0 || a1Code != -1 {
			t.Fatalf("serve 1 codes = (%d, %d), want (0, -1)", s1Code, a1Code)
		}

		s2 := fx.startMenuServe(t, "", abortAll)
		wantWait := fmt.Sprintf("backup (startup): waiting to reconsider the startup backup until an earlier run's verification of %s (given up in %s at ", snap1Name, stepOfPrune)
		waitForOutput(t, s2.stderr, wantWait, "outcome 3 wait line", s2.stdout)
		if got := len(snapshotDirs(t, fx.root)); got != 1 {
			t.Fatalf("outcome 3 snapshots while parked = %d, want 1", got)
		}

		// Isolate the fired first-invocation gate before releasing Serve 1's prune.
		restoreGate()
		releasePrune()
		waitChan(t, workerEnded, "outcome 3 worker end", 15*time.Second)
		waitForOutput(t, s2.stdout, "backup (startup): verified ", "outcome 3 replacement verified", s2.stderr)

		s2Code, a2Code := s2.stopAndJoin(t)
		if s2Code != 0 || a2Code != -1 {
			t.Fatalf("serve 2 codes = (%d, %d), want (0, -1)", s2Code, a2Code)
		}
		waitHoldsClear(t, fx.root, fx.baseHolds)
		st2 := readStatusNow(t, fx.root)
		newest, found := st2.NewestVerified()
		if !found || newest.DirName == snap1Name {
			t.Fatalf("outcome 3 final = %+v, want a fresh VERIFIED snapshot distinct from %s", st2.Snapshots, snap1Name)
		}
	})

	t.Run("outcome 4 recent VERIFIED skips immediately while parked", func(t *testing.T) {
		fx := newMenuBackupFixture(t)
		const stepOfPrune = "the prune after it"
		gate, restoreGate := backup.SetStepGateForTest(fx.root, "", stepOfReadRecord, stepOfWrite, stepOfPrune, stepOfReadBack)
		t.Cleanup(restoreGate)

		pruneEntered := make(chan struct{})
		pruneRelease := make(chan struct{})
		var pruneOnce, relOnce, abortOnce sync.Once
		releasePrune := func() { relOnce.Do(func() { close(pruneRelease) }) }
		abortAll := func() {
			abortOnce.Do(func() {
				releasePrune()
				gate.FireAll()
			})
		}
		t.Cleanup(backup.SetOnPruneForTest(func() {
			pruneOnce.Do(func() {
				close(pruneEntered)
				<-pruneRelease
			})
		}))
		workerEnded := make(chan struct{})
		var endOnce sync.Once
		t.Cleanup(backup.SetOnVerifyEndForTest(func(d string) {
			if filepath.Dir(d) == fx.root {
				endOnce.Do(func() { close(workerEnded) })
			}
		}))
		fx.drainHolds(t)

		s1 := fx.startMenuServe(t, "", abortAll)
		waitChan(t, pruneEntered, "outcome 4 prune entry", 15*time.Second)
		waitChan(t, gate.Entered(stepOfPrune), "outcome 4 prune gate entry", 15*time.Second)
		s1.stop()
		gate.Fire(stepOfPrune)
		s1.stopAndJoin(t)

		s2 := fx.startMenuServe(t, "", abortAll)
		waitForOutput(t, s2.stdout, "backup (startup): recent verified snapshot at ", "outcome 4 immediate skip", s2.stderr)
		if strings.Contains(s2.stderr.String(), "waiting to reconsider") {
			t.Fatalf("outcome 4 unexpectedly waited:\nstderr:\n%s", s2.stderr.String())
		}
		if _, held := backup.StuckCheckHere(fx.root); !held {
			t.Fatal("expected Serve 1 hold to still stand when Serve 2 skipped")
		}

		restoreGate()
		releasePrune()
		waitChan(t, workerEnded, "outcome 4 worker end", 15*time.Second)
		s2.stopAndJoin(t)
		waitHoldsClear(t, fx.root, fx.baseHolds)
	})

	t.Run("fresh recent VERIFIED appearing during wait skips without verify or capture", func(t *testing.T) {
		fx := newMenuBackupFixture(t)
		gate := gateGivenUpSteps(t, fx.root, "")
		checkEntered := make(chan struct{})
		checkRelease := make(chan struct{})
		var parkOnce, relOnce, abortOnce sync.Once
		releaseCheck := func() { relOnce.Do(func() { close(checkRelease) }) }
		abortAll := func() {
			abortOnce.Do(func() {
				releaseCheck()
				gate.FireAll()
			})
		}
		var checkCount atomic.Int32
		t.Cleanup(backup.SetOnCheckEntryForTest(func(d string) {
			if filepath.Dir(d) != fx.root {
				return
			}
			if checkCount.Add(1) == 1 {
				parkOnce.Do(func() {
					close(checkEntered)
					<-checkRelease
				})
			}
		}))
		workerAnswered := make(chan struct{})
		workerEnded := make(chan struct{})
		var ansOnce, endOnce sync.Once
		t.Cleanup(backup.SetVerifyHandoffForTest(func(d string) {
			if filepath.Dir(d) == fx.root {
				ansOnce.Do(func() { close(workerAnswered) })
			}
		}, nil))
		t.Cleanup(backup.SetOnVerifyEndForTest(func(d string) {
			if filepath.Dir(d) == fx.root {
				endOnce.Do(func() { close(workerEnded) })
			}
		}))
		fx.drainHolds(t)

		s1 := fx.startMenuServe(t, "", abortAll)
		waitChan(t, checkEntered, "fresh-verified serve 1 check entry", 15*time.Second)
		s1.stop()
		waitChan(t, workerAnswered, "fresh-verified serve 1 answer", 15*time.Second)
		s1.stopAndJoin(t)

		s2 := fx.startMenuServe(t, "", abortAll)
		waitForOutput(t, s2.stderr, "backup (startup): waiting to reconsider the startup backup", "fresh-verified wait line", s2.stdout)

		// Make a distinct recent VERIFIED snapshot visible while Serve 2 is waiting.
		planted := writeVerifiedSnapshotDir(t, fx.root, time.Now().UTC().Add(2*time.Second))
		if planted == "" {
			t.Fatal("failed to plant verified snapshot")
		}

		// Release Serve 1's check; Serve 2 MUST reconsider fresh status and skip
		// cleanly without running Claim/Verify or taking a capture.
		releaseCheck()
		waitChan(t, workerEnded, "fresh-verified worker end", 15*time.Second)
		waitForOutput(t, s2.stdout, "backup (startup): recent verified snapshot at ", "fresh-verified skip after release", s2.stderr)

		s2.stopAndJoin(t)
		waitHoldsClear(t, fx.root, fx.baseHolds)
		if got := checkCount.Load(); got != 1 {
			t.Fatalf("checkCount = %d, want 1 (blindly retried original claim instead of fresh status)", got)
		}
		if got := len(snapshotDirs(t, fx.root)); got != 2 {
			t.Fatalf("snapshot count = %d, want 2 (original INCOMPLETE + planted VERIFIED, no capture)", got)
		}
	})

	t.Run("answered listing error preserves error line and recovers after release", func(t *testing.T) {
		fx := newMenuBackupFixture(t)
		gate := gateGivenUpSteps(t, fx.root, "")
		checkEntered := make(chan struct{})
		checkRelease := make(chan struct{})
		var parkOnce, relOnce, abortOnce sync.Once
		releaseCheck := func() { relOnce.Do(func() { close(checkRelease) }) }
		abortAll := func() {
			abortOnce.Do(func() {
				releaseCheck()
				gate.FireAll()
			})
		}
		var failReadDir atomic.Bool
		t.Cleanup(backup.SetReadDirForTest(func(name string) ([]os.DirEntry, error) {
			if name == fx.root && failReadDir.Load() {
				return nil, errors.New("injected listing outage")
			}
			return os.ReadDir(name)
		}))
		var checkCount atomic.Int32
		t.Cleanup(backup.SetOnCheckEntryForTest(func(d string) {
			if filepath.Dir(d) != fx.root {
				return
			}
			if checkCount.Add(1) == 1 {
				parkOnce.Do(func() {
					close(checkEntered)
					<-checkRelease
				})
			}
		}))
		workerAnswered := make(chan struct{})
		workerEnded := make(chan struct{})
		var ansOnce, endOnce sync.Once
		t.Cleanup(backup.SetVerifyHandoffForTest(func(d string) {
			if filepath.Dir(d) == fx.root {
				ansOnce.Do(func() { close(workerAnswered) })
			}
		}, nil))
		t.Cleanup(backup.SetOnVerifyEndForTest(func(d string) {
			if filepath.Dir(d) == fx.root {
				endOnce.Do(func() { close(workerEnded) })
			}
		}))
		fx.drainHolds(t)

		s1 := fx.startMenuServe(t, "", abortAll)
		waitChan(t, checkEntered, "listing-err serve 1 check", 15*time.Second)
		s1.stop()
		waitChan(t, workerAnswered, "listing-err serve 1 answer", 15*time.Second)
		s1.stopAndJoin(t)

		// Cause Serve 2's initial boot listing to return an answered error.
		failReadDir.Store(true)
		s2 := fx.startMenuServe(t, "", abortAll)
		waitForOutput(t, s2.stderr, "backup (startup): list existing snapshots: injected listing outage (writing anyway)", "listing error preserved", s2.stdout)
		waitForOutput(t, s2.stderr, "backup (startup): waiting to reconsider the startup backup", "listing error deferred behind prior hold", s2.stdout)

		failReadDir.Store(false)
		releaseCheck()
		waitChan(t, workerEnded, "listing-err worker end", 15*time.Second)
		waitForOutput(t, s2.stdout, "backup (startup): verified ", "listing error recovered verify", s2.stderr)

		s2.stopAndJoin(t)
		waitHoldsClear(t, fx.root, fx.baseHolds)
		if got := checkCount.Load(); got != 2 {
			t.Fatalf("checkCount = %d, want 2", got)
		}
	})

	t.Run("cancellation while parked exits cleanly and exclusion holds while parked", func(t *testing.T) {
		fx := newMenuBackupFixture(t)
		gate := gateGivenUpSteps(t, fx.root, "")
		checkEntered := make(chan struct{})
		checkRelease := make(chan struct{})
		var parkOnce, relOnce, abortOnce sync.Once
		releaseCheck := func() { relOnce.Do(func() { close(checkRelease) }) }
		abortAll := func() {
			abortOnce.Do(func() {
				releaseCheck()
				gate.FireAll()
			})
		}
		var firstSnap atomic.Value
		var checkCount atomic.Int32
		t.Cleanup(backup.SetOnCheckEntryForTest(func(d string) {
			if filepath.Dir(d) != fx.root {
				return
			}
			if checkCount.Add(1) == 1 {
				firstSnap.Store(d)
				parkOnce.Do(func() {
					close(checkEntered)
					<-checkRelease
				})
			}
		}))
		workerAnswered := make(chan struct{})
		workerEnded := make(chan struct{})
		var ansOnce, endOnce sync.Once
		t.Cleanup(backup.SetVerifyHandoffForTest(func(d string) {
			if filepath.Dir(d) == fx.root {
				ansOnce.Do(func() { close(workerAnswered) })
			}
		}, nil))
		t.Cleanup(backup.SetOnVerifyEndForTest(func(d string) {
			if filepath.Dir(d) == fx.root {
				endOnce.Do(func() { close(workerEnded) })
			}
		}))
		fx.drainHolds(t)

		s1 := fx.startMenuServe(t, "", abortAll)
		waitChan(t, checkEntered, "cancel-parked serve 1 check", 15*time.Second)
		snap1Dir := firstSnap.Load().(string)
		s1.stop()
		waitChan(t, workerAnswered, "cancel-parked serve 1 answer", 15*time.Second)
		s1.stopAndJoin(t)

		s2 := fx.startMenuServe(t, "", abortAll)
		waitForOutput(t, s2.stderr, "backup (startup): waiting to reconsider the startup backup", "cancel-parked wait line", s2.stdout)

		// While parked, Claim, VerifySnapshot, Prune and Restore all still
		// immediately refuse with ErrCheckStillRunning (exclusion preserved).
		if _, err := backup.Claim(context.Background(), snap1Dir, fx.root); !errors.Is(err, backup.ErrCheckStillRunning) {
			t.Fatalf("Claim while parked = %v, want ErrCheckStillRunning", err)
		}
		if _, err := backup.VerifySnapshot(context.Background(), snap1Dir, backup.VerifyOptions{BackupsRoot: fx.root}); !errors.Is(err, backup.ErrCheckStillRunning) {
			t.Fatalf("VerifySnapshot while parked = %v, want ErrCheckStillRunning", err)
		}
		if pr, err := backup.PruneContext(context.Background(), fx.root, 1); err != nil || !pr.Skipped || !errors.Is(pr.SkippedFor, backup.ErrCheckStillRunning) {
			t.Fatalf("PruneContext while parked = (%+v, %v), want Skipped with ErrCheckStillRunning", pr, err)
		}
		if err := backup.CheckRestoreSource(context.Background(), snap1Dir, time.Second); !errors.Is(err, backup.ErrCheckStillRunning) {
			t.Fatalf("CheckRestoreSource while parked = %v, want ErrCheckStillRunning", err)
		}

		// Stop Serve 2 WHILE Serve 1's hold is still parked: must exit promptly!
		s2Code, a2Code := s2.stopAndJoin(t)
		if s2Code != 0 || a2Code != -1 {
			t.Fatalf("serve 2 stop while parked = (%d, %d), want (0, -1)", s2Code, a2Code)
		}

		// Release Serve 1's hold after Serve 2 has stopped: no second check runs,
		// and normal admission (VerifySnapshot) works again after release.
		releaseCheck()
		waitChan(t, workerEnded, "cancel-parked worker end", 15*time.Second)
		waitHoldsClear(t, fx.root, fx.baseHolds)
		if got := checkCount.Load(); got != 1 {
			t.Fatalf("checkCount after stopped serve 2 = %d, want 1", got)
		}
		if res, err := backup.VerifySnapshot(context.Background(), snap1Dir, backup.VerifyOptions{BackupsRoot: fx.root}); err != nil || res.Record.DatabaseState != backup.StateVerified {
			t.Fatalf("normal VerifySnapshot after release = (%+v, %v), want VERIFIED", res, err)
		}
	})
}

// startEarlierHold captures one snapshot and parks its verification in its
// check under priorOrigin, giving up cleanly with INCOMPLETE on disk while
// leaving the mark standing until release is called.
func startEarlierHold(t *testing.T, priorOrigin uint64) (fx *menuBackupFixture, snapDir string, release func(), workerEnded <-chan struct{}, checkCount *atomic.Int32) {
	t.Helper()
	fx = newMenuBackupFixture(t)
	src := backup.Sources{DataDir: fx.dataDir, ManifestDB: manifest.DefaultDBPath(fx.dataDir)}
	capSnap, err := backup.CaptureSnapshot(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	snapDir, err = fsutil.ResolveLinks(capSnap.Dir)
	if err != nil {
		t.Fatal(err)
	}
	snapName := filepath.Base(snapDir)

	gate := gateGivenUpSteps(t, fx.root, snapName)
	checkEntered := make(chan struct{})
	checkRelease := make(chan struct{})
	var parkOnce, relOnce, abortOnce sync.Once
	release = func() { relOnce.Do(func() { close(checkRelease) }) }
	abort := func() {
		abortOnce.Do(func() {
			release()
			gate.FireAll()
		})
	}
	checkCount = &atomic.Int32{}
	t.Cleanup(backup.SetOnCheckEntryForTest(func(d string) {
		if filepath.Dir(d) != fx.root {
			return
		}
		if checkCount.Add(1) == 1 {
			parkOnce.Do(func() {
				close(checkEntered)
				<-checkRelease
			})
		}
	}))
	workerAnswered := make(chan struct{})
	ended := make(chan struct{})
	var ansOnce, endOnce sync.Once
	t.Cleanup(backup.SetVerifyHandoffForTest(func(d string) {
		if filepath.Dir(d) == fx.root && filepath.Base(d) == snapName {
			ansOnce.Do(func() { close(workerAnswered) })
		}
	}, nil))
	t.Cleanup(backup.SetOnVerifyEndForTest(func(d string) {
		if filepath.Dir(d) == fx.root && filepath.Base(d) == snapName {
			endOnce.Do(func() { close(ended) })
		}
	}))
	fx.drainHolds(t)

	vctx, vcancel := context.WithCancel(backup.WithHoldOrigin(context.Background(), priorOrigin))
	vdone := make(chan struct{})
	drainLoopOnCleanup(t, vcancel, vdone, "earlier hold verify")
	t.Cleanup(abort)
	go func() {
		defer close(vdone)
		_ = backup.FinishCapture(vctx, capSnap, func() int { return 7 }, backup.VerifyOptions{BackupsRoot: fx.root})
	}()

	waitChan(t, checkEntered, "earlier hold check entry", 15*time.Second)
	vcancel()
	waitChan(t, workerAnswered, "earlier hold worker answer", 15*time.Second)
	waitChan(t, vdone, "earlier hold caller return", 15*time.Second)
	return fx, snapDir, release, ended, checkCount
}

// TestMenuRestartBackupScheduleAndRearmWhileParked pins the runSweepLoopWith
// scheduling and cadence guarantees while a deferred boot reconsideration is
// parked behind an earlier launcher serve's verification hold:
//   - a scheduled tick fires on schedule while parked and reports its refusal,
//     while preserving truthful NextDueAt and later recovery on release;
//   - an unrelated or positive-interval rearm updates NextDueAt without
//     abandoning recovery;
//   - an observed disable ends the pending boot work and clears NextDueAt, and
//     a later re-enable arms the schedule without manufacturing another boot pass;
//   - release racing a disable never runs renewed boot work;
//   - ordinary no-hold menu restart verifies immediately without waiting.
//
// The loop reads the interval before it publishes when the next pass is due, so
// a case that looks at that time waits for it, never for a read alone; and an
// interval counts a read once it has loaded the cadence, so that one stored
// after a counted read is the next read's.
func TestMenuRestartBackupScheduleAndRearmWhileParked(t *testing.T) {
	t.Run("scheduled tick fires while parked and recovery runs after release", func(t *testing.T) {
		const origin uint64 = 7001
		fx, snapDir, release, workerEnded, checkCount := startEarlierHold(t, origin)
		src := backup.Sources{DataDir: fx.dataDir, ManifestDB: manifest.DefaultDBPath(fx.dataDir)}
		var cadence atomic.Int64
		cadence.Store(int64(40 * time.Millisecond))
		interval := func() time.Duration { return time.Duration(cadence.Load()) }
		var stdout, stderr safeBuffer
		status := &sweepStatus[struct{}]{}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		drainLoopOnCleanup(t, cancel, done, "scheduled-while-parked ticker")
		go func() {
			defer close(done)
			runBackupTickerWithOrigin(ctx, src, func() int { return 7 }, interval, nil, &stdout, &stderr, status, map[uint64]bool{origin: true})
		}()

		waitForOutput(t, &stderr, "backup (startup): waiting to reconsider the startup backup", "wait line", &stdout)
		waitForOutput(t, &stderr, "backup (scheduled): no snapshot taken: a check of "+filepath.Base(snapDir)+" that did not end still holds the backups folder", "scheduled refusal while parked", &stdout)
		if _, _, _, next, _ := status.snapshot(); next.IsZero() {
			t.Fatal("Jobs status NextDueAt is zero while scheduled loop is active")
		}

		// No tick is to meet the release: one that came once the hold has ended
		// would take a snapshot, and leave the boot's recovery nothing to do.
		cadence.Store(int64(24 * time.Hour))
		waitFor(t, func() bool { return dueIn(status, 24*time.Hour) }, "a NextDueAt ~24h away before the release")
		release()
		waitChan(t, workerEnded, "worker end", 15*time.Second)
		waitForOutput(t, &stdout, "backup (startup): verified "+snapDir, "recovered boot verify", &stderr)
		cancel()
		waitClosed(t, done, "scheduled-while-parked ticker")
		if got := checkCount.Load(); got < 2 {
			t.Fatalf("checkCount = %d, want >= 2", got)
		}
	})

	t.Run("unrelated and positive-interval rearms preserve recovery", func(t *testing.T) {
		const origin uint64 = 7002
		fx, snapDir, release, workerEnded, checkCount := startEarlierHold(t, origin)
		src := backup.Sources{DataDir: fx.dataDir, ManifestDB: manifest.DefaultDBPath(fx.dataDir)}

		var cadence, reads atomic.Int64
		cadence.Store(int64(24 * time.Hour))
		interval := func() time.Duration {
			d := time.Duration(cadence.Load())
			if reads.Add(1) == 1 {
				// The boot pass's read. The loop publishes a time for it too,
				// 48 h away here: one 24 h away is then its first arm's.
				return 48 * time.Hour
			}
			return d
		}
		rearm := make(chan struct{}, 1)
		var stdout, stderr safeBuffer
		status := &sweepStatus[struct{}]{}
		nextDue := func() time.Time {
			_, _, _, next, _ := status.snapshot()
			return next
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		drainLoopOnCleanup(t, cancel, done, "rearm-while-parked ticker")
		go func() {
			defer close(done)
			runBackupTickerWithOrigin(ctx, src, func() int { return 7 }, interval, rearm, &stdout, &stderr, status, map[uint64]bool{origin: true})
		}()

		waitForOutput(t, &stderr, "backup (startup): waiting to reconsider the startup backup", "wait line", &stdout)
		waitFor(t, func() bool { return dueIn(status, 24*time.Hour) }, "a NextDueAt ~24h away as the loop first arms")

		// Unrelated rearm (same positive interval, e.g. scan cadence change): a
		// later time. It is sent once the clock has passed the first: Windows'
		// can stand still for 16 ms, and the two times would then be equal.
		first := nextDue()
		waitFor(t, func() bool { return time.Now().Add(24 * time.Hour).After(first) }, "the clock to pass the first arm")
		rearm <- struct{}{}
		waitFor(t, func() bool { return nextDue().After(first) }, "a later NextDueAt after the unrelated rearm")

		// Positive interval change (24h -> 12h).
		cadence.Store(int64(12 * time.Hour))
		rearm <- struct{}{}
		waitFor(t, func() bool { return dueIn(status, 12*time.Hour) }, "a NextDueAt ~12h away after the 24h->12h rearm")

		// Recovery must still run after release!
		release()
		waitChan(t, workerEnded, "worker end", 15*time.Second)
		waitForOutput(t, &stdout, "backup (startup): verified "+snapDir, "recovered boot verify after rearms", &stderr)
		cancel()
		waitClosed(t, done, "rearm-while-parked ticker")
		if got := checkCount.Load(); got != 2 {
			t.Fatalf("checkCount = %d, want 2", got)
		}
	})

	t.Run("disable ends pending boot and re-enable arms schedule without boot pass", func(t *testing.T) {
		const origin uint64 = 7003
		fx, _, release, workerEnded, checkCount := startEarlierHold(t, origin)
		src := backup.Sources{DataDir: fx.dataDir, ManifestDB: manifest.DefaultDBPath(fx.dataDir)}

		var cadence, reads atomic.Int64
		cadence.Store(int64(24 * time.Hour))
		interval := func() time.Duration {
			d := time.Duration(cadence.Load())
			reads.Add(1)
			return d
		}
		rearm := make(chan struct{}, 1)
		var stdout, stderr safeBuffer
		status := &sweepStatus[struct{}]{}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		drainLoopOnCleanup(t, cancel, done, "disable-reenable ticker")
		go func() {
			defer close(done)
			runBackupTickerWithOrigin(ctx, src, func() int { return 7 }, interval, rearm, &stdout, &stderr, status, map[uint64]bool{origin: true})
		}()

		waitForOutput(t, &stderr, "backup (startup): waiting to reconsider the startup backup", "wait line", &stdout)
		waitFor(t, func() bool { return reads.Load() >= 2 }, "initial loop arm")

		// Disable while parked -> must clear NextDueAt and cancel pending boot.
		cadence.Store(0)
		rearm <- struct{}{}
		waitFor(t, func() bool {
			_, _, _, next, _ := status.snapshot()
			return next.IsZero()
		}, "dormant NextDueAt after disable")

		// Re-enable -> must arm schedule WITHOUT manufacturing a boot pass.
		cadence.Store(int64(24 * time.Hour))
		rearm <- struct{}{}
		waitFor(t, func() bool {
			_, _, _, next, _ := status.snapshot()
			return !next.IsZero()
		}, "re-armed NextDueAt after re-enable")

		// Release hold -> must NOT trigger a boot verification or capture.
		release()
		waitChan(t, workerEnded, "worker end", 15*time.Second)
		waitHoldsClear(t, fx.root, fx.baseHolds)
		// Send one more no-op rearm and wait for it to be processed so we know
		// the loop ran a full iteration after release without running boot work.
		afterRel := reads.Load()
		rearm <- struct{}{}
		waitFor(t, func() bool { return reads.Load() > afterRel }, "post-release loop turn")

		cancel()
		waitClosed(t, done, "disable-reenable ticker")
		if got := checkCount.Load(); got != 1 {
			t.Fatalf("checkCount = %d, want 1 (disable+re-enable manufactured a boot pass)", got)
		}
		if strings.Contains(stdout.String(), "verifying it in place") || strings.Contains(stdout.String(), "wrote ") {
			t.Fatalf("unexpected boot work after disable+re-enable:\nstdout:\n%s", stdout.String())
		}
	})

	t.Run("release racing disable runs no renewed boot work", func(t *testing.T) {
		const origin uint64 = 7004
		fx, _, release, workerEnded, checkCount := startEarlierHold(t, origin)
		src := backup.Sources{DataDir: fx.dataDir, ManifestDB: manifest.DefaultDBPath(fx.dataDir)}

		var cadence, reads atomic.Int64
		cadence.Store(int64(24 * time.Hour))
		interval := func() time.Duration {
			d := time.Duration(cadence.Load())
			reads.Add(1)
			return d
		}
		rearm := make(chan struct{}, 1)
		var stdout, stderr safeBuffer
		status := &sweepStatus[struct{}]{}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		drainLoopOnCleanup(t, cancel, done, "race-disable ticker")
		go func() {
			defer close(done)
			runBackupTickerWithOrigin(ctx, src, func() int { return 7 }, interval, rearm, &stdout, &stderr, status, map[uint64]bool{origin: true})
		}()

		waitForOutput(t, &stderr, "backup (startup): waiting to reconsider the startup backup", "wait line", &stdout)
		waitFor(t, func() bool { return reads.Load() >= 2 }, "initial loop arm")

		// Publish disabled cadence FIRST (as settings Save does before TriggerCadenceRearm),
		// then race release against rearm!
		cadence.Store(0)
		release()
		select {
		case rearm <- struct{}{}:
		default:
		}
		waitChan(t, workerEnded, "race-disable worker end", 15*time.Second)
		waitFor(t, func() bool {
			_, _, _, next, _ := status.snapshot()
			return next.IsZero()
		}, "dormant NextDueAt after disable racing release")

		cancel()
		waitClosed(t, done, "race-disable ticker")
		if got := checkCount.Load(); got != 1 {
			t.Fatalf("checkCount = %d, want 1 (renewed boot work ran despite disabled cadence)", got)
		}
		if strings.Contains(stdout.String(), "verifying it in place") || strings.Contains(stdout.String(), "wrote ") {
			t.Fatalf("unexpected boot work when release raced disable:\nstdout:\n%s", stdout.String())
		}
	})

	t.Run("ordinary no-hold menu restart verifies immediately", func(t *testing.T) {
		fx := newMenuBackupFixture(t)
		fx.drainHolds(t)
		s1 := fx.startMenuServe(t, "", nil)
		waitForOutput(t, s1.stdout, "backup (startup): verified ", "s1 verified", s1.stderr)
		s1.stopAndJoin(t)

		s2 := fx.startMenuServe(t, "", nil)
		waitForOutput(t, s2.stdout, "backup (startup): recent verified snapshot at ", "s2 ordinary verified skip", s2.stderr)
		if strings.Contains(s2.stderr.String(), "waiting to reconsider") {
			t.Fatalf("no-hold restart unexpectedly waited:\nstderr:\n%s", s2.stderr.String())
		}
		s2.stopAndJoin(t)
	})

	t.Run("release synchronized between observation and subscription", func(t *testing.T) {
		const origin uint64 = 7005
		fx, snapDir, release, workerEnded, checkCount := startEarlierHold(t, origin)
		src := backup.Sources{DataDir: fx.dataDir, ManifestDB: manifest.DefaultDBPath(fx.dataDir)}

		// Intercept stderr at the exact instant after VerificationHoldOfError
		// returned and before hold.Subscribe() runs: release the parked worker
		// and wait for its full workerEnded (mark dropped!) BEFORE returning
		// from Write so hold.Subscribe() observes an already-dropped mark.
		var releaseInWindow sync.Once
		var windowTimedOut atomic.Bool
		var rawStderr safeBuffer
		interceptStderr := &hookWriter{
			dst: &rawStderr,
			onWrite: func(p []byte) {
				if strings.Contains(string(p), "waiting to reconsider the startup backup") {
					releaseInWindow.Do(func() {
						release()
						timer := time.NewTimer(15 * time.Second)
						defer timer.Stop()
						select {
						case <-workerEnded:
						case <-timer.C:
							windowTimedOut.Store(true)
						}
					})
				}
			},
		}
		var stdout safeBuffer
		status := &sweepStatus[struct{}]{}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		drainLoopOnCleanup(t, cancel, done, "obs-sub-window ticker")
		go func() {
			defer close(done)
			runBackupTickerWithOrigin(ctx, src, func() int { return 7 }, staticInterval(24*time.Hour), nil, &stdout, interceptStderr, status, map[uint64]bool{origin: true})
		}()

		waitForOutput(t, &stdout, "backup (startup): verified "+snapDir, "recovered verify after already-dropped subscribe", &rawStderr)
		cancel()
		waitClosed(t, done, "obs-sub-window ticker")
		if windowTimedOut.Load() {
			t.Fatal("timed out waiting for workerEnded in observation-to-subscription window")
		}
		if got := checkCount.Load(); got != 2 {
			t.Fatalf("checkCount = %d, want 2", got)
		}
	})

	t.Run("markless live owner and unrelated local holds are not deferred", func(t *testing.T) {
		// 1. Markless live owner: menu restart keeps ordinary queued-or-under-way skip.
		fx1 := newMenuBackupFixture(t)
		src1 := backup.Sources{DataDir: fx1.dataDir, ManifestDB: manifest.DefaultDBPath(fx1.dataDir)}
		cap1, err := backup.CaptureSnapshot(context.Background(), src1)
		if err != nil {
			t.Fatal(err)
		}
		var rel1Once sync.Once
		rel1 := func() { rel1Once.Do(func() { cap1.Release() }) }
		t.Cleanup(rel1)
		fx1.drainHolds(t)

		var out1, err1 safeBuffer
		ctx1, cancel1 := context.WithCancel(context.Background())
		done1 := make(chan struct{})
		drainLoopOnCleanup(t, cancel1, done1, "markless-owner ticker")
		go func() {
			defer close(done1)
			runBackupTickerWithOrigin(ctx1, src1, func() int { return 7 }, staticInterval(24*time.Hour), nil, &out1, &err1, &sweepStatus[struct{}]{}, map[uint64]bool{7006: true})
		}()
		waitForOutput(t, &out1, fmt.Sprintf("backup (startup): the newest snapshot, %s, has its check queued or under way — skipping", filepath.Base(cap1.Dir)), "markless owned skip", &err1)
		if strings.Contains(err1.String(), "waiting to reconsider") {
			t.Fatalf("markless owner unexpectedly waited:\nstderr:\n%s", err1.String())
		}
		cancel1()
		waitClosed(t, done1, "markless-owner ticker")
		rel1()

		// 2. Unrelated local verification (origin 0, not in priorOrigins): keeps
		// ordinary refusal and does not defer.
		fx2, snap2Dir, rel2, end2, checks2 := startEarlierHold(t, 0)
		src2 := backup.Sources{DataDir: fx2.dataDir, ManifestDB: manifest.DefaultDBPath(fx2.dataDir)}
		var out2, err2 safeBuffer
		ctx2, cancel2 := context.WithCancel(context.Background())
		done2 := make(chan struct{})
		drainLoopOnCleanup(t, cancel2, done2, "unrelated-origin ticker")
		go func() {
			defer close(done2)
			runBackupTickerWithOrigin(ctx2, src2, func() int { return 7 }, staticInterval(24*time.Hour), nil, &out2, &err2, &sweepStatus[struct{}]{}, map[uint64]bool{7006: true})
		}()
		waitForOutput(t, &err2, fmt.Sprintf("backup (startup): %s owes its check, which was not begun:", snap2Dir), "unrelated holder ordinary refusal", &out2)
		if strings.Contains(err2.String(), "waiting to reconsider") {
			t.Fatalf("unrelated local hold unexpectedly deferred:\nstderr:\n%s", err2.String())
		}
		rel2()
		waitChan(t, end2, "unrelated holder end", 15*time.Second)
		cancel2()
		waitClosed(t, done2, "unrelated-origin ticker")
		if got := checks2.Load(); got != 1 {
			t.Fatalf("unrelated holder checkCount = %d, want 1", got)
		}
	})

	t.Run("multiple overlapping marks under one key wait until the last drops", func(t *testing.T) {
		const origin uint64 = 7007
		fx := newMenuBackupFixture(t)
		src := backup.Sources{DataDir: fx.dataDir, ManifestDB: manifest.DefaultDBPath(fx.dataDir)}
		capSnap, err := backup.CaptureSnapshot(context.Background(), src)
		if err != nil {
			t.Fatal(err)
		}
		snapDir, err := fsutil.ResolveLinks(capSnap.Dir)
		if err != nil {
			t.Fatal(err)
		}
		snapName := filepath.Base(snapDir)

		// Stage 1: park openBackupsLock so outer hold H1 gives up and marks at
		// stepLockWait. Stage 2: release openBackupsLock so verifyHeld hands off
		// to abandonPending (H2), which parks in onManifestRead behind abGate.
		// Fire abGate so BOTH H1 and H2 stand marked under fx.root!
		abGate, restoreAbGate := backup.SetStepGateForTest(fx.root, snapName, stepOfIncomplete)
		t.Cleanup(restoreAbGate)

		openEntered := make(chan struct{})
		openRelease := make(chan struct{})
		abReadEntered := make(chan struct{})
		abReadRelease := make(chan struct{})
		h1Ended := make(chan struct{})
		var openOnce, abOnce, endOnce, relOpenOnce, relAbOnce, abortOnce sync.Once
		releaseOpen := func() { relOpenOnce.Do(func() { close(openRelease) }) }
		releaseAb := func() { relAbOnce.Do(func() { close(abReadRelease) }) }
		abortAll := func() {
			abortOnce.Do(func() {
				releaseOpen()
				releaseAb()
				abGate.FireAll()
			})
		}
		t.Cleanup(backup.SetOpenBackupsLockForTest(func(dir, name string) (*os.File, error) {
			if dir == fx.root {
				openOnce.Do(func() {
					close(openEntered)
					<-openRelease
				})
			}
			return fsutil.OpenLockFile(dir, name)
		}))
		t.Cleanup(backup.SetOnManifestReadForTest(func(p string) {
			if filepath.Dir(p) == snapDir {
				abOnce.Do(func() {
					close(abReadEntered)
					<-abReadRelease
				})
			}
		}))
		t.Cleanup(backup.SetOnVerifyEndForTest(func(d string) {
			if filepath.Dir(d) == fx.root && filepath.Base(d) == snapName {
				endOnce.Do(func() { close(h1Ended) })
			}
		}))
		var checkCount atomic.Int32
		t.Cleanup(backup.SetOnCheckEntryForTest(func(d string) {
			if filepath.Dir(d) == fx.root {
				checkCount.Add(1)
			}
		}))
		fx.drainHolds(t)

		vctx, vcancel := context.WithCancel(backup.WithHoldOrigin(context.Background(), origin))
		vdone := make(chan struct{})
		drainLoopOnCleanup(t, vcancel, vdone, "multi-mark verify")
		t.Cleanup(abortAll)
		go func() {
			defer close(vdone)
			_ = backup.FinishCapture(vctx, capSnap, func() int { return 7 }, backup.VerifyOptions{BackupsRoot: fx.root})
		}()

		waitChan(t, openEntered, "H1 openBackupsLock entry", 15*time.Second)
		vcancel()
		// Wait for caller expiry (~2s) -> H1 marks at stepLockWait.
		waitChan(t, vdone, "H1 caller expiry", 15*time.Second)
		if s, held := backup.StuckCheckHere(fx.root); !held || s.Snapshot != snapName {
			t.Fatalf("after H1 expiry: stuck=%+v held=%v", s, held)
		}

		// Start the ticker while H1 stands marked so its waiter is already
		// subscribed before H2 raises the second mark under fx.root.
		var stdout, stderr safeBuffer
		status := &sweepStatus[struct{}]{}
		tctx, tcancel := context.WithCancel(context.Background())
		tdone := make(chan struct{})
		drainLoopOnCleanup(t, tcancel, tdone, "multi-mark ticker")
		go func() {
			defer close(tdone)
			runBackupTickerWithOrigin(tctx, src, func() int { return 7 }, staticInterval(24*time.Hour), nil, &stdout, &stderr, status, map[uint64]bool{origin: true})
		}()

		waitForOutput(t, &stderr, "backup (startup): waiting to reconsider the startup backup", "multi-mark wait line", &stdout)

		// Now unblock openBackupsLock -> verifyHeld enters abandonPending (H2) ->
		// H2 acquires lock and parks in onManifestRead. Fire abGate -> H2 ALSO
		// marks under fx.root while H1 is STILL marked and ticker is subscribed!
		releaseOpen()
		waitChan(t, abReadEntered, "H2 abandonPending manifest read", 15*time.Second)
		waitChan(t, abGate.Entered(stepOfIncomplete), "H2 gate entry", 15*time.Second)
		abGate.Fire(stepOfIncomplete)

		// Wait for H1 to finish and drop its mark while H2 STILL stands parked!
		waitChan(t, h1Ended, "H1 drop while H2 still stands", 15*time.Second)
		if s, held := backup.StuckCheckHere(fx.root); !held || s.Step != stepOfIncomplete {
			t.Fatalf("after H1 dropped, want H2 mark standing: got %+v held=%v", s, held)
		}
		// While H2 still stands, ticker must NOT have woken early or printed a
		// refusal/skip or begun a check.
		if strings.Contains(stderr.String(), "owes its check, which was not begun") ||
			strings.Contains(stderr.String(), "no snapshot taken") ||
			strings.Contains(stdout.String(), "has its check queued or under way") {
			t.Fatalf("ticker woke prematurely after H1 dropped while H2 still stood:\nstdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
		}
		if got := checkCount.Load(); got != 0 {
			t.Fatalf("check started while H2 still stood: checkCount=%d", got)
		}

		// Isolate the fired gate before releasing H2, then release H2 -> last
		// mark drops -> ticker wakes and verifies snap1 in place!
		restoreAbGate()
		releaseAb()
		waitForOutput(t, &stdout, "backup (startup): verified "+snapDir, "multi-mark recovered verify after last drop", &stderr)
		tcancel()
		waitClosed(t, tdone, "multi-mark ticker")
		waitHoldsClear(t, fx.root, fx.baseHolds)
		if strings.Contains(stderr.String(), "owes its check, which was not begun") ||
			strings.Contains(stdout.String(), "has its check queued or under way") {
			t.Fatalf("ticker woke prematurely before H2 dropped:\nstdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
		}
		if got := checkCount.Load(); got != 1 {
			t.Fatalf("checkCount = %d, want 1", got)
		}
	})

	t.Run("reconsideration preserves armed scheduled deadline", func(t *testing.T) {
		const (
			origin    uint64 = 7105
			intervalI        = 6 * time.Second
		)
		fx, snapDir, release, workerEnded, _ := startEarlierHold(t, origin)
		src := backup.Sources{DataDir: fx.dataDir, ManifestDB: manifest.DefaultDBPath(fx.dataDir)}

		stdout := newTimedLineBuffer()
		stderr := newTimedLineBuffer()
		status := &sweepStatus[struct{}]{}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		drainLoopOnCleanup(t, cancel, done, "finding 2 deadline ticker")
		go func() {
			defer close(done)
			runBackupTickerWithOrigin(ctx, src, func() int { return 7 }, staticInterval(intervalI), nil, stdout, stderr, status, map[uint64]bool{origin: true})
		}()

		const wantWait = "backup (startup): waiting to reconsider the startup backup"
		tWaitRaw, ok := stderr.waitLine(wantWait, time.Now().UTC().Add(15*time.Second))
		if !ok {
			t.Fatalf("timed out waiting for %q\nstdout:\n%s\nstderr:\n%s", wantWait, stdout.String(), stderr.String())
		}
		tWait := tWaitRaw.UTC().Round(0)
		deadline := tWait.Add(2*intervalI + 5*time.Second)

		if waitUntil := time.Until(tWaitRaw.Add(intervalI / 2)); waitUntil > 0 {
			timer := time.NewTimer(waitUntil)
			<-timer.C
		}
		release()
		waitChan(t, workerEnded, "finding 2 earlier worker end", 15*time.Second)

		wantStartupVerified := "backup (startup): verified " + snapDir
		if _, ok := stdout.waitLine(wantStartupVerified, deadline); !ok {
			t.Fatalf("timed out waiting before %s for %q\nstdout:\n%s\nstderr:\n%s",
				deadline.Format(time.RFC3339Nano), wantStartupVerified, stdout.String(), stderr.String())
		}
		if _, ok := stdout.waitLine("backup (scheduled): wrote ", deadline); !ok {
			t.Fatalf("timed out waiting before %s for scheduled capture\nstdout:\n%s\nstderr:\n%s",
				deadline.Format(time.RFC3339Nano), stdout.String(), stderr.String())
		}
		_, lastStartRaw, _, _, _ := status.snapshot()
		if lastStartRaw.IsZero() {
			t.Fatal("scheduled pass lastStart is zero right after backup (scheduled): wrote")
		}
		lastStart := lastStartRaw.UTC().Round(0)
		// The timer runs on the monotonic clock and both stamps are wall time,
		// which can be slewed meanwhile: Windows CI measured 5.9999903s for I.
		// A deadline armed anew at the reconsideration is I/2 late, far past
		// this allowance and past latest.
		const clockSlack = 50 * time.Millisecond
		earliest := tWait.Add(intervalI - clockSlack)
		latest := tWait.Add(5 * intervalI / 4)
		if lastStart.Before(earliest) || !lastStart.Before(latest) {
			t.Fatalf("scheduled lastStart=%s outside [tWait+I-50ms, tWait+5*I/4) = [%s, %s) (tWait=%s, delta=%s, I=%s)",
				lastStart.Format(time.RFC3339Nano), earliest.Format(time.RFC3339Nano), latest.Format(time.RFC3339Nano),
				tWait.Format(time.RFC3339Nano), lastStart.Sub(tWait), intervalI)
		}

		// Wait briefly for the scheduled snapshot's verification to finish so
		// shutdown does not race an in-flight scheduled check.
		if _, ok := stdout.waitLine("backup (scheduled): verified ", deadline); !ok {
			t.Fatalf("timed out waiting before %s for scheduled verify\nstdout:\n%s\nstderr:\n%s",
				deadline.Format(time.RFC3339Nano), stdout.String(), stderr.String())
		}
		cancel()
		waitClosed(t, done, "finding 2 deadline ticker")
		waitHoldsClear(t, fx.root, fx.baseHolds)

		if got := len(snapshotDirs(t, fx.root)); got != 2 {
			t.Fatalf("snapshot count = %d, want 2", got)
		}
		if strings.Contains(stdout.String(), "backup (startup): wrote") {
			t.Fatalf("unexpected startup capture:\nstdout:\n%s", stdout.String())
		}
	})
}

// hookWriter forwards writes to dst and invokes onWrite on each write.
type hookWriter struct {
	dst     io.Writer
	onWrite func([]byte)
}

func (w *hookWriter) Write(p []byte) (int, error) {
	n, err := w.dst.Write(p)
	if w.onWrite != nil {
		w.onWrite(p)
	}
	return n, err
}

// timedLine records one written text line with its UTC arrival timestamp.
type timedLine struct {
	at   time.Time
	text string
}

// timedLineBuffer is a concurrency-safe io.Writer recording each completed line
// with its UTC timestamp and waking waiters on every write.
type timedLineBuffer struct {
	mu      sync.Mutex
	buf     strings.Builder
	partial string
	lines   []timedLine
	notify  chan struct{}
}

func newTimedLineBuffer() *timedLineBuffer {
	return &timedLineBuffer{notify: make(chan struct{})}
}

func (b *timedLineBuffer) Write(p []byte) (int, error) {
	now := time.Now().UTC()
	b.mu.Lock()
	b.buf.Write(p)
	b.partial += string(p)
	for {
		i := strings.IndexByte(b.partial, '\n')
		if i < 0 {
			break
		}
		b.lines = append(b.lines, timedLine{at: now, text: b.partial[:i]})
		b.partial = b.partial[i+1:]
	}
	close(b.notify)
	b.notify = make(chan struct{})
	b.mu.Unlock()
	return len(p), nil
}

func (b *timedLineBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// waitLine waits until a recorded line contains substr or deadline passes,
// returning that line's UTC timestamp and true when found.
func (b *timedLineBuffer) waitLine(substr string, deadline time.Time) (time.Time, bool) {
	for {
		b.mu.Lock()
		for _, ln := range b.lines {
			if strings.Contains(ln.text, substr) {
				b.mu.Unlock()
				return ln.at, true
			}
		}
		ch := b.notify
		b.mu.Unlock()
		rem := time.Until(deadline)
		if rem <= 0 {
			return time.Time{}, false
		}
		timer := time.NewTimer(rem)
		select {
		case <-ch:
			timer.Stop()
		case <-timer.C:
			return time.Time{}, false
		}
	}
}

// rootLinkStall blocks backup.SetMetadataForTest link resolutions strictly on
// the exact cleaned root path, passing every other path through to
// fsutil.ResolveLinks, tracking every stalled entry and its return, and
// releasing idempotently so future calls pass straight through.
type rootLinkStall struct {
	target    string
	releaseCh chan struct{}
	restoreFn func()

	mu       sync.Mutex
	released bool
	entries  int
	inFlight int
	returned int
	idleCh   chan struct{}
}

func installRootLinkStall(root string) *rootLinkStall {
	s := &rootLinkStall{
		target:    filepath.Clean(root),
		releaseCh: make(chan struct{}),
	}
	s.restoreFn = backup.SetMetadataForTest(func(p string) (string, error) {
		if filepath.Clean(p) != s.target {
			return fsutil.ResolveLinks(p)
		}
		s.mu.Lock()
		if s.released {
			s.mu.Unlock()
			return fsutil.ResolveLinks(p)
		}
		s.entries++
		s.inFlight++
		s.mu.Unlock()

		<-s.releaseCh
		resolved, err := fsutil.ResolveLinks(p)

		s.mu.Lock()
		s.returned++
		s.inFlight--
		if s.inFlight == 0 && s.idleCh != nil {
			close(s.idleCh)
			s.idleCh = nil
		}
		s.mu.Unlock()
		return resolved, err
	}, nil)
	return s
}

func (s *rootLinkStall) release() {
	s.mu.Lock()
	if !s.released {
		s.released = true
		close(s.releaseCh)
	}
	s.mu.Unlock()
}

func (s *rootLinkStall) entryCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.entries
}

func (s *rootLinkStall) waitAllReturned(bound time.Duration) bool {
	s.mu.Lock()
	if s.inFlight == 0 {
		s.mu.Unlock()
		return true
	}
	if s.idleCh == nil {
		s.idleCh = make(chan struct{})
	}
	ch := s.idleCh
	s.mu.Unlock()
	timer := time.NewTimer(bound)
	defer timer.Stop()
	select {
	case <-ch:
		return true
	case <-timer.C:
		return false
	}
}

// registerPostJoinStallCleanup sequences post-join teardown after
// drainLoopOnCleanup: verifies the caller joined (if done != nil), releases
// and drains any earlier hold (worker end then hold drain), waits for every
// recorded stall entry to return, and restores the metadata seam last — leaving
// the released pass-through stall installed if any prior step failed.
func registerPostJoinStallCleanup(t *testing.T, fx *menuBackupFixture, stall *rootLinkStall, donePtr *<-chan struct{}, releaseHold func(), workerEnded <-chan struct{}) {
	t.Helper()
	t.Cleanup(func() {
		stall.release()
		if donePtr != nil && *donePtr != nil {
			select {
			case <-*donePtr:
			default:
				t.Errorf("caller did not join before metadata seam restore; leaving released stall installed")
				return
			}
		}
		if releaseHold != nil {
			releaseHold()
		}
		if workerEnded != nil {
			timer := time.NewTimer(15 * time.Second)
			select {
			case <-workerEnded:
				timer.Stop()
			case <-timer.C:
				t.Errorf("earlier verification worker did not end before metadata seam restore; leaving released stall installed")
				return
			}
		}
		if fx != nil {
			deadline := time.Now().Add(30 * time.Second)
			for {
				_, held := backup.StuckCheckHere(fx.root)
				if !held && backup.ActiveHoldsForTest() <= fx.baseHolds && backup.ActiveReleasesForTest() == 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Errorf("backup holds did not drain before metadata seam restore; leaving released stall installed")
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
		}
		if !stall.waitAllReturned(10 * time.Second) {
			t.Errorf("stalled metadata calls did not all return before restore (entries=%d); leaving released stall installed", stall.entryCount())
			return
		}
		stall.restoreFn()
	})
}

// TestMenuRestartBackupBootDoesNotResolveBackupsRoot pins B1406 round 2
// finding 1: neither the boot pass's hold lookups nor the capture guard's
// prior-origin lookup resolve the backups folder, so a stalled link resolution
// on backupsRoot does not stall sweep(true), suppress scheduled passes or
// rearms, or block captureHeldBackWith behind an earlier launcher mark.
func TestMenuRestartBackupBootDoesNotResolveBackupsRoot(t *testing.T) {
	t.Run("case_a_prior_mark", func(t *testing.T) {
		const origin uint64 = 7101
		fx, snapDir, releaseHold, workerEnded, checkCount := startEarlierHold(t, origin)
		snapName := filepath.Base(snapDir)
		src := backup.Sources{DataDir: fx.dataDir, ManifestDB: manifest.DefaultDBPath(fx.dataDir)}

		stall := installRootLinkStall(fx.root)
		var doneCh <-chan struct{}
		registerPostJoinStallCleanup(t, fx, stall, &doneCh, releaseHold, workerEnded)

		st0 := readStatusNow(t, fx.root)
		if len(st0.Snapshots) != 1 || st0.Snapshots[0].Verdict.DatabaseState != backup.StateIncomplete {
			t.Fatalf("pre-ticker status = %+v, want 1 INCOMPLETE", st0.Snapshots)
		}
		if got := stall.entryCount(); got != 0 {
			t.Fatalf("readStatusNow unexpectedly called root link stall %d time(s)", got)
		}

		var stdout, stderr safeBuffer
		status := &sweepStatus[struct{}]{}
		rearm := make(chan struct{})
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		doneCh = done
		drainLoopOnCleanup(t, cancel, done, "finding 1 case a ticker")
		t.Cleanup(stall.release)
		go func() {
			defer close(done)
			runBackupTickerWithOrigin(ctx, src, func() int { return 7 }, staticInterval(200*time.Millisecond), rearm, &stdout, &stderr, status, map[uint64]bool{origin: true})
		}()

		wantScheduled := "backup (scheduled): no snapshot taken: a check of " + snapName + " that did not end still holds the backups folder"
		deadline := time.Now().Add(10 * time.Second)
		for !strings.Contains(stderr.String(), wantScheduled) {
			if time.Now().After(deadline) {
				_, _, _, nextDue, _ := status.snapshot()
				now := time.Now().UTC()
				t.Fatalf("timed out waiting 10s for scheduled refusal (%q); stallEntries=%d nextDue=%s now=%s (nextDue-now=%s)\nstdout:\n%s\nstderr:\n%s",
					wantScheduled, stall.entryCount(), nextDue.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano), nextDue.Sub(now), stdout.String(), stderr.String())
			}
			time.Sleep(10 * time.Millisecond)
		}

		rearmTimer := time.NewTimer(5 * time.Second)
		select {
		case rearm <- struct{}{}:
			rearmTimer.Stop()
		case <-rearmTimer.C:
			t.Fatalf("rearm was not received within 5s; stallEntries=%d", stall.entryCount())
		}

		wantWait := fmt.Sprintf("backup (startup): waiting to reconsider the startup backup until an earlier run's verification of %s (given up in its check at ", snapName)
		if got := strings.Count(stderr.String(), wantWait); got != 1 {
			t.Fatalf("startup wait line count = %d, want 1\nstderr:\n%s", got, stderr.String())
		}
		if got := len(snapshotDirs(t, fx.root)); got != 1 {
			t.Fatalf("snapshot count = %d, want 1", got)
		}
		if got := checkCount.Load(); got != 1 {
			t.Fatalf("checkCount = %d, want 1", got)
		}
		if strings.Contains(stdout.String(), "wrote ") {
			t.Fatalf("unexpected wrote line:\nstdout:\n%s", stdout.String())
		}
		if got := stall.entryCount(); got != 0 {
			t.Fatalf("root link stall called %d time(s), want 0", got)
		}

		cancel()
		waitChan(t, done, "case a bounded shutdown", 2*backup.StopWriteBound)
	})

	t.Run("case_b_priors_without_mark", func(t *testing.T) {
		const origin uint64 = 7102
		fx := newMenuBackupFixture(t)
		fx.drainHolds(t)
		if planted := writeVerifiedSnapshotDir(t, fx.root, time.Now().UTC()); planted == "" {
			t.Fatal("failed to plant verified snapshot")
		}
		src := backup.Sources{DataDir: fx.dataDir, ManifestDB: manifest.DefaultDBPath(fx.dataDir)}

		stall := installRootLinkStall(fx.root)
		var doneCh <-chan struct{}
		registerPostJoinStallCleanup(t, fx, stall, &doneCh, nil, nil)

		st0 := readStatusNow(t, fx.root)
		if len(st0.Snapshots) != 1 || st0.Snapshots[0].Verdict.DatabaseState != backup.StateVerified {
			t.Fatalf("pre-ticker status = %+v, want 1 VERIFIED", st0.Snapshots)
		}
		if got := stall.entryCount(); got != 0 {
			t.Fatalf("readStatusNow unexpectedly called root link stall %d time(s)", got)
		}

		var stdout, stderr safeBuffer
		status := &sweepStatus[struct{}]{}
		rearm := make(chan struct{})
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		doneCh = done
		drainLoopOnCleanup(t, cancel, done, "finding 1 case b ticker")
		t.Cleanup(stall.release)
		go func() {
			defer close(done)
			runBackupTickerWithOrigin(ctx, src, func() int { return 7 }, staticInterval(time.Hour), rearm, &stdout, &stderr, status, map[uint64]bool{origin: true})
		}()

		const wantSkip = "backup (startup): recent verified snapshot at "
		deadline := time.Now().Add(10 * time.Second)
		for !strings.Contains(stdout.String(), wantSkip) {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting 10s for recent verified skip (%q); stallEntries=%d\nstdout:\n%s\nstderr:\n%s",
					wantSkip, stall.entryCount(), stdout.String(), stderr.String())
			}
			time.Sleep(10 * time.Millisecond)
		}

		rearmTimer := time.NewTimer(5 * time.Second)
		select {
		case rearm <- struct{}{}:
			rearmTimer.Stop()
		case <-rearmTimer.C:
			t.Fatalf("rearm was not received within 5s; stallEntries=%d", stall.entryCount())
		}

		if got := stall.entryCount(); got != 0 {
			t.Fatalf("root link stall called %d time(s), want 0", got)
		}

		cancel()
		waitChan(t, done, "case b bounded shutdown", 2*backup.StopWriteBound)
	})

	t.Run("case_c_capture_guard", func(t *testing.T) {
		const origin uint64 = 7103
		fx, snapDir, releaseHold, workerEnded, _ := startEarlierHold(t, origin)
		snapName := filepath.Base(snapDir)

		stall := installRootLinkStall(fx.root)
		var doneCh <-chan struct{}
		registerPostJoinStallCleanup(t, fx, stall, &doneCh, releaseHold, workerEnded)

		_ = readStatusNow(t, fx.root)
		if got := stall.entryCount(); got != 0 {
			t.Fatalf("readStatusNow unexpectedly called root link stall %d time(s)", got)
		}

		type guardAns struct {
			why       string
			held      bool
			priorHold backup.LocalHoldWait
			isPrior   bool
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		doneCh = done
		ansCh := make(chan guardAns, 1)
		drainLoopOnCleanup(t, cancel, done, "finding 1 case c captureHeldBackWith")
		t.Cleanup(stall.release)
		go func() {
			defer close(done)
			why, held, ph, isPrior := captureHeldBackWith(ctx, fx.root, map[uint64]bool{origin: true})
			ansCh <- guardAns{why: why, held: held, priorHold: ph, isPrior: isPrior}
		}()

		timer := time.NewTimer(5 * time.Second)
		select {
		case ans := <-ansCh:
			timer.Stop()
			waitChan(t, done, "case c call return", 5*time.Second)
			if !ans.held || !ans.isPrior || ans.priorHold.Check.Snapshot != snapName || !strings.Contains(ans.why, snapName) {
				t.Fatalf("captureHeldBackWith = (held=%v isPrior=%v snap=%q why=%q), want held=true isPrior=true snap=%q",
					ans.held, ans.isPrior, ans.priorHold.Check.Snapshot, ans.why, snapName)
			}
			if got := stall.entryCount(); got != 0 {
				t.Fatalf("root link stall called %d time(s), want 0", got)
			}
		case <-timer.C:
			entries := stall.entryCount()
			stall.release()
			waitChan(t, done, "case c join after releasing stall", 5*time.Second)
			t.Fatalf("captureHeldBackWith did not answer within 5s while root link stall was active (stallEntries=%d)", entries)
		}
	})

	t.Run("case_d_owned_snapshot", func(t *testing.T) {
		const origin uint64 = 7104
		fx := newMenuBackupFixture(t)
		src := backup.Sources{DataDir: fx.dataDir, ManifestDB: manifest.DefaultDBPath(fx.dataDir)}
		capSnap, err := backup.CaptureSnapshot(context.Background(), src)
		if err != nil {
			t.Fatal(err)
		}
		snapDir, err := fsutil.ResolveLinks(capSnap.Dir)
		if err != nil {
			t.Fatal(err)
		}
		snapName := filepath.Base(snapDir)

		gate, restoreGate := backup.SetStepGateForTest(fx.root, snapName, stepOfReadRecord)
		t.Cleanup(restoreGate)

		readEntered := make(chan struct{})
		readRelease := make(chan struct{})
		var parkOnce, relOnce, abortOnce sync.Once
		releaseRead := func() {
			relOnce.Do(func() {
				close(readRelease)
			})
		}
		abortHold := func() {
			abortOnce.Do(func() {
				releaseRead()
				gate.FireAll()
			})
		}
		t.Cleanup(backup.SetOnManifestReadForTest(func(p string) {
			if filepath.Dir(p) != snapDir {
				return
			}
			parkOnce.Do(func() {
				close(readEntered)
				<-readRelease
			})
		}))
		workerEnded := make(chan struct{})
		var endOnce sync.Once
		t.Cleanup(backup.SetOnVerifyEndForTest(func(d string) {
			if filepath.Dir(d) == fx.root && filepath.Base(d) == snapName {
				endOnce.Do(func() { close(workerEnded) })
			}
		}))
		fx.drainHolds(t)

		vctx, vcancel := context.WithCancel(backup.WithHoldOrigin(context.Background(), origin))
		vdone := make(chan struct{})
		drainLoopOnCleanup(t, vcancel, vdone, "finding 1 case d parked verify")
		t.Cleanup(abortHold)
		go func() {
			defer close(vdone)
			_ = backup.FinishCapture(vctx, capSnap, func() int { return 7 }, backup.VerifyOptions{BackupsRoot: fx.root})
		}()

		waitChan(t, readEntered, "case d manifest read entry", 15*time.Second)
		waitChan(t, gate.Entered(stepOfReadRecord), "case d read-record gate entry", 15*time.Second)
		vcancel()
		gate.Fire(stepOfReadRecord)
		waitChan(t, vdone, "case d verify caller return", 15*time.Second)

		stPre := readStatusNow(t, fx.root)
		if len(stPre.Snapshots) != 1 || stPre.Snapshots[0].Verdict.DatabaseState != backup.StatePending || !stPre.Snapshots[0].Owned {
			t.Fatalf("case d pre-stall status = %+v, want 1 PENDING Owned=true", stPre.Snapshots)
		}
		if s, held := backup.StuckCheckHere(fx.root); !held || s.Snapshot != snapName || s.Step != stepOfReadRecord {
			t.Fatalf("case d stuck = %+v held=%v, want snap=%s step=%q", s, held, snapName, stepOfReadRecord)
		}

		stall := installRootLinkStall(fx.root)
		var doneCh <-chan struct{}
		registerPostJoinStallCleanup(t, fx, stall, &doneCh, releaseRead, workerEnded)

		// Confirm ReadStatus still answers with the stall active (probeOwner resolves
		// only the PENDING snapshot subdirectory, never fx.root itself).
		stCheck := readStatusNow(t, fx.root)
		if len(stCheck.Snapshots) != 1 || !stCheck.Snapshots[0].Owned {
			t.Fatalf("case d readStatusNow under stall = %+v, want 1 Owned=true", stCheck.Snapshots)
		}
		if got := stall.entryCount(); got != 0 {
			t.Fatalf("readStatusNow unexpectedly called root link stall %d time(s)", got)
		}

		var stdout, stderr safeBuffer
		status := &sweepStatus[struct{}]{}
		rearm := make(chan struct{})
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		doneCh = done
		drainLoopOnCleanup(t, cancel, done, "finding 1 case d ticker")
		t.Cleanup(stall.release)
		go func() {
			defer close(done)
			runBackupTickerWithOrigin(ctx, src, func() int { return 7 }, staticInterval(200*time.Millisecond), rearm, &stdout, &stderr, status, map[uint64]bool{origin: true})
		}()

		wantWait := fmt.Sprintf("backup (startup): waiting to reconsider the startup backup until an earlier run's verification of %s (given up in %s at ", snapName, stepOfReadRecord)
		deadline := time.Now().Add(10 * time.Second)
		for !strings.Contains(stderr.String(), wantWait) {
			if time.Now().After(deadline) {
				_, _, _, nextDue, _ := status.snapshot()
				now := time.Now().UTC()
				t.Fatalf("timed out waiting 10s for startup wait line (%q); stallEntries=%d nextDue=%s now=%s (nextDue-now=%s)\nstdout:\n%s\nstderr:\n%s",
					wantWait, stall.entryCount(), nextDue.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano), nextDue.Sub(now), stdout.String(), stderr.String())
			}
			time.Sleep(10 * time.Millisecond)
		}

		wantScheduled := "backup (scheduled): no snapshot taken: a check of " + snapName + " that did not end still holds the backups folder"
		deadline = time.Now().Add(10 * time.Second)
		for !strings.Contains(stderr.String(), wantScheduled) {
			if time.Now().After(deadline) {
				_, _, _, nextDue, _ := status.snapshot()
				now := time.Now().UTC()
				t.Fatalf("timed out waiting 10s for scheduled refusal (%q); stallEntries=%d nextDue=%s now=%s (nextDue-now=%s)\nstdout:\n%s\nstderr:\n%s",
					wantScheduled, stall.entryCount(), nextDue.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano), nextDue.Sub(now), stdout.String(), stderr.String())
			}
			time.Sleep(10 * time.Millisecond)
		}

		rearmTimer := time.NewTimer(5 * time.Second)
		select {
		case rearm <- struct{}{}:
			rearmTimer.Stop()
		case <-rearmTimer.C:
			t.Fatalf("rearm was not received within 5s; stallEntries=%d", stall.entryCount())
		}

		if got := stall.entryCount(); got != 0 {
			t.Fatalf("root link stall called %d time(s), want 0", got)
		}

		cancel()
		waitChan(t, done, "case d bounded shutdown", 2*backup.StopWriteBound)
	})
}
