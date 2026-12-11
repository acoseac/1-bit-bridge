package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/acoustid"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/proctest"
	"github.com/acoseac/1-bit-bridge/internal/standintest"
)

// fpcalcStandInEnv re-execs the test binary as fpcalc. TestMain checks it
// before the suite starts. The child inherits it through acoustid.Compute's
// environment, which is the process environment plus a pinned locale. Its
// name is the suite's own, never BRIDGE_FPCALC_STAND_IN, which a shell could
// export (backlog B1181).
const fpcalcStandInEnv = "CMDBRIDGE_TEST_FPCALC_STAND_IN"

const (
	fpcalcStandInPID  = "FPCALC_STANDIN_PID"
	fpcalcStandInNext = "FPCALC_STANDIN_NEXT"
	// fpcalcStandInHold is how long lookup-2.flac's decode takes, a
	// duration (lookupHold when unset).
	fpcalcStandInHold = "FPCALC_STANDIN_HOLD"
)

// fpcalcWarmArg is the warm-up's one argument, a path no case of the
// stand-in's answers but the warm-up's own.
const fpcalcWarmArg = "warm.flac"

const (
	// fpcalcStandInWarm selects the stand-in's answer to the warm-up, one
	// of the fpcalcWarm modes. The warm-up's command carries it in its own
	// Env, never through t.Setenv, which would hand it to the sweep's
	// hang.flac and next.flac children too, and the stand-in reads it only
	// for the warm-up's exact invocation (fpcalcWarmMode).
	fpcalcStandInWarm = "FPCALC_STANDIN_WARM"
	// fpcalcStandInMarker names the file the stand-in writes once it
	// reaches its dispatch for the warm-up, in the warm-up's Env alone.
	fpcalcStandInMarker = "FPCALC_STANDIN_WARM_MARKER"
	// fpcalcStandInReady names the file a holding mode writes once it
	// holds: a case's signal that its stand-in is past its start.
	fpcalcStandInReady = "FPCALC_STANDIN_WARM_READY"
)

// fpcalcWarmAnswer is the warm-up's own mode, the stand-in's answer, exit
// 2; the other modes are the cases TestTheFpcalcWarmUpSaysWhatTookTheTime
// tells apart.
const (
	fpcalcWarmAnswer    = "answer"
	fpcalcWarmUnreached = "unreached" // holds before the dispatch
	fpcalcWarmHeld      = "held"      // reaches the dispatch, then holds
	fpcalcWarmExit1     = "exit-1"
	fpcalcWarmExit0     = "exit-0"
	fpcalcWarmUnmarked  = "unmarked" // exits 2 without the marker
)

// fpcalcWarmCaseBroken is the stand-in's exit where a case's own fixture
// failed: a mode it does not know, a ready file it could not write, or a
// hold nothing stopped.
const fpcalcWarmCaseBroken = 4

// fpcalcWarmHoldMax is how long a holding mode holds when nothing stops it:
// past every bound a case gives its warm-up, so a case always stops it
// first, and still an end of its own once its test binary is gone.
const fpcalcWarmHoldMax = 10 * time.Minute

const (
	// fpcalcLookupSeconds is the length of the tracks `bridge fingerprint`'s
	// runs fingerprint, and of what the stand-in decodes from them.
	fpcalcLookupSeconds = 240
	// fpcalcLookupJSON is the stand-in's answer for them: 64 distinct
	// base64 characters, over the gate's entropy floor.
	fpcalcLookupJSON = `{"duration":240,"fingerprint":"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"}`
	// lookupHold is how long lookup-2.flac's decode holds a run that does
	// not stop it: past the bound a switch-off has, so a run that sent the
	// second lookup sent it after the switch was off.
	lookupHold = 8 * time.Second
)

// runFpcalcStandIn is the fpcalc a hung-file test puts on PATH. A file named
// hang.flac writes its pid and sleeps, so the parent's deadline is what ends
// it. next.flac writes a marker and prints a fingerprint the gate refuses,
// so the lookup is never reached. For `bridge fingerprint`'s runs (backlog
// B617): -version answers the probe, lookup-1.flac prints a fingerprint the
// gate takes for a track of fpcalcLookupSeconds at once, and lookup-2.flac
// prints the same after fpcalcStandInHold (lookupHold), unless the run
// kills it first. The warm-up's own invocation, and it alone, is answered
// by its mode first (runFpcalcWarmUp).
func runFpcalcStandIn() int {
	if mode, ok := fpcalcWarmMode(); ok {
		return runFpcalcWarmUp(mode)
	}
	path := ""
	if len(os.Args) > 0 {
		path = os.Args[len(os.Args)-1]
	}
	if path == "-version" {
		fmt.Println("fpcalc version 1.6.1 (stand-in)")
		return 0
	}
	switch filepath.Base(path) {
	case "lookup-1.flac":
		fmt.Println(fpcalcLookupJSON)
		return 0
	case "lookup-2.flac":
		hold, err := time.ParseDuration(os.Getenv(fpcalcStandInHold))
		if err != nil {
			hold = lookupHold
		}
		time.Sleep(hold)
		fmt.Println(fpcalcLookupJSON)
		return 0
	case "hang.flac":
		if pidPath := os.Getenv(fpcalcStandInPID); pidPath != "" {
			_ = os.WriteFile(pidPath, []byte(strconv.Itoa(os.Getpid())), 0o644)
		}
		// Sleep arms a timer before this goroutine parks. A bare select
		// with no case does not, and the runtime then aborts the process
		// when no other timer is queued.
		for {
			time.Sleep(time.Hour)
		}
	case "next.flac":
		if next := os.Getenv(fpcalcStandInNext); next != "" {
			_ = os.WriteFile(next, []byte("ran"), 0o644)
		}
		fmt.Println(`{"duration":1,"fingerprint":"AAAA"}`)
		return 0
	default:
		fmt.Fprintf(os.Stderr, "fpcalc stand-in: unexpected path %q\n", path)
		return 2
	}
}

// installFpcalcStandIn puts a copy of this test binary on PATH under the
// name fpcalc, and nothing else, so LookPath cannot find a real fpcalc.
//
// A stand-in built with -race sleeps a second as it exits (the race
// runtime's atexit_sleep_ms, 1000 by default), half the 2 s the probe gives
// `fpcalc -version`: measured on Linux, each -version start of this
// package's race binary took 1.036 s, and 0.033 s with the sleep off
// (backlog B617, round 5). The stand-in runs with it off; a race report
// still prints as the race is found.
//
// It answers how long the install took, a copy of the whole binary on
// Windows, which the warm-up's report names (backlog B1049).
func installFpcalcStandIn(t *testing.T, pidFile, nextFile string) time.Duration {
	t.Helper()
	bin := t.TempDir()
	began := time.Now()
	standintest.Install(t, bin, "fpcalc")
	install := time.Since(began)
	t.Setenv("PATH", bin)
	t.Setenv(fpcalcStandInEnv, "1")
	t.Setenv(fpcalcStandInPID, pidFile)
	t.Setenv(fpcalcStandInNext, nextFile)
	t.Setenv("GORACE", strings.TrimSpace(os.Getenv("GORACE")+" atexit_sleep_ms=0"))
	return install
}

// TestFpcalcBudgetDefaultsToTenMinutes pins the production bound. A test
// overrides decodeTimeout; a zero field is the ten minutes.
func TestFpcalcBudgetDefaultsToTenMinutes(t *testing.T) {
	s := &fingerprintSweeper{}
	if fingerprintDecodeTimeout != 10*time.Minute {
		t.Fatalf("fingerprintDecodeTimeout = %s, want 10m", fingerprintDecodeTimeout)
	}
	if got := s.fpcalcBudget(); got != fingerprintDecodeTimeout {
		t.Fatalf("budget = %s, want %s", got, fingerprintDecodeTimeout)
	}
	s.decodeTimeout = 200 * time.Millisecond
	if got := s.fpcalcBudget(); got != 200*time.Millisecond {
		t.Fatalf("override = %s, want 200ms", got)
	}
}

// TestAHungFpcalcDoesNotHoldTheSweep runs the real sweeper with compute left
// nil, so fingerprintOne calls acoustid.Compute. The first file's fpcalc
// never returns. The sweep must finish, a child that wrote its pid must be
// gone, the next file must have been fingerprinted, and the hung file must
// not be cached as a miss.
func TestAHungFpcalcDoesNotHoldTheSweep(t *testing.T) {
	rec := loggingtest.Record(t)
	dir := t.TempDir()
	hangAbs := filepath.Join(dir, "hang.flac")
	nextAbs := filepath.Join(dir, "next.flac")
	if err := os.WriteFile(hangAbs, []byte("hang"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nextAbs, []byte("next"), 0o644); err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(dir, "pid")
	nextFile := filepath.Join(dir, "next-ran")
	install := installFpcalcStandIn(t, pidFile, nextFile)
	// The stand-in on Windows is a copy of this binary. Its first start can
	// sit in CreateProcess while that new exe is scanned, longer than the
	// budget below, so the hang case never reaches its pid write. This start
	// pays that cost first.
	warmFpcalcStandIn(t, install)

	const rel = "Album/hang.flac"
	hangKey := acoustid.Key{Path: rel, Size: 1, MTimeNS: 1}
	// Once the executable has been started, a cold race binary of this
	// package takes about a second to reach the pid write. The budget has
	// to outlast that start and still finish inside the 15s bound below; a
	// sweep with no budget blocks until that bound.
	s := &fingerprintSweeper{
		cache:         acoustid.NewCache(8),
		workers:       1,
		length:        time.Second,
		decodeTimeout: 5 * time.Second,
	}
	ctx := context.Background()
	done := make(chan struct{})
	started := time.Now()
	go func() {
		s.fingerprintAll(ctx, []candidate{
			{path: rel, absPath: hangAbs, size: 1, mtimeNS: 1},
			{path: "Album/next.flac", absPath: nextAbs, size: 2, mtimeNS: 2},
		})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		killStandIn(pidFile)
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
		t.Fatal("one hung fpcalc held the sweep past 15s")
	}
	if ctx.Err() != nil {
		t.Fatalf("sweep context: %v", ctx.Err())
	}
	assertHungFpcalcOutcome(t, rec, s, time.Since(started), rel, hangAbs, nextFile, pidFile, hangKey)
}

// assertHungFpcalcOutcome checks the sweep that returned. The next file ran,
// a pid the stand-in wrote names a process the budget killed, and the hung
// file was not cached. The timeout line is required only once the sweep has
// used that budget: a return while the budget is still ahead is a stand-in
// that exited, and that decode is not a timeout.
func assertHungFpcalcOutcome(t *testing.T, rec *loggingtest.Recorder, s *fingerprintSweeper, elapsed time.Duration, rel, hangAbs, nextFile, pidFile string, hangKey acoustid.Key) {
	t.Helper()
	if _, err := os.Stat(nextFile); err != nil {
		t.Fatalf("the file after the hang was not fingerprinted: %v", err)
	}
	if _, err := os.Stat(pidFile); err == nil {
		pid := readStandInPID(t, pidFile)
		if gone, how := proctest.Exited(pid); !gone {
			t.Fatalf("fpcalc %d still running (%s)", pid, how)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	timedOut := rec.Failures(msgFpcalcTimedOut)
	if hungSweepReturnedEarly(elapsed, s.decodeTimeout) {
		t.Fatalf("the stand-in did not hang (sweep returned in %s, budget %s); timeout lines = %q",
			elapsed.Round(time.Millisecond), s.decodeTimeout, timedOut)
	}
	if len(timedOut) != 1 || !strings.Contains(timedOut[0], rel) {
		t.Fatalf("timeout lines = %q, want one naming %s", timedOut, rel)
	}
	if dec := rec.Failures("fingerprint: decode"); len(dec) != 0 {
		t.Fatalf("decode lines = %q, want none", dec)
	}
	for _, line := range rec.All() {
		if strings.Contains(line, hangAbs) {
			t.Fatalf("a log line names the absolute path: %s", line)
		}
	}
	if _, ok := s.cache.Get(hangKey); ok {
		t.Fatal("a timed-out file was cached as a miss")
	}
}

// warmFpcalcStandIn starts the stand-in once and waits for it to exit, so a
// copied executable's first-run scan is outside the per-file budget. The hang
// case is the second start. Exit 2 is the stand-in's answer for a path that
// is neither the hang file nor the next file.
func warmFpcalcStandIn(t *testing.T, install time.Duration) {
	t.Helper()
	w := fpcalcWarmUp{bound: fpcalcWarmBound, env: warmModeEnv(fpcalcWarmAnswer), install: install}
	if _, err := w.run(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// fpcalcWarmBound is how long the warm-up's start of the stand-in may take,
// to its exit.
const fpcalcWarmBound = 20 * time.Second

// fpcalcWarmUp is one start of the stand-in as `fpcalc warm.flac`, the
// warm-up's one invocation. Its caller gives the bound, the mode and the
// install's time; the argument is always fpcalcWarmArg.
type fpcalcWarmUp struct {
	// bound is how long the start may take, to the stand-in's exit.
	bound time.Duration
	// env is added to the warm-up's command alone: fpcalcStandInWarm's
	// mode (warmModeEnv), and fpcalcStandInReady's file where a case holds
	// the stand-in.
	env []string
	// install is how long installFpcalcStandIn took.
	install time.Duration
}

// warmModeEnv is the warm-up's environment entry for mode.
func warmModeEnv(mode string) []string {
	return []string{fpcalcStandInWarm + "=" + mode}
}

// run starts the stand-in once and waits for it to exit, under its bound and
// parent. Its error, which its caller fails on, says what went wrong; its
// report says what the start took.
func (w fpcalcWarmUp) run(parent context.Context) (report string, err error) {
	ctx, cancel := context.WithTimeout(parent, w.bound)
	defer cancel()
	cmd := exec.CommandContext(ctx, "fpcalc", fpcalcWarmArg)
	cmd.Env = append(os.Environ(), w.env...)
	err = cmd.Run()
	if ctx.Err() != nil {
		return "", fmt.Errorf("fpcalc stand-in did not start: %v", err)
	}
	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) {
		return "", fmt.Errorf("fpcalc stand-in: %v", err)
	}
	return "", nil
}

// fpcalcWarmMode answers the warm-up's mode, and whether this start is the
// warm-up's: exactly one argument, fpcalcWarmArg, with fpcalcStandInWarm
// set. acoustid.Compute passes `-json -length <n>` and the library path, and
// its child inherits the environment, so no run of the sweep or of `bridge
// fingerprint` is the warm-up's, whatever it inherits.
func fpcalcWarmMode() (string, bool) {
	if len(os.Args) != 2 || os.Args[1] != fpcalcWarmArg {
		return "", false
	}
	return os.LookupEnv(fpcalcStandInWarm)
}

// runFpcalcWarmUp answers the warm-up by its mode: the stand-in's answer, a
// hold, or another exit.
func runFpcalcWarmUp(mode string) int {
	switch mode {
	case fpcalcWarmAnswer, fpcalcWarmUnmarked:
		return 2
	case fpcalcWarmUnreached, fpcalcWarmHeld:
		return holdFpcalcWarmUp()
	case fpcalcWarmExit1:
		return 1
	case fpcalcWarmExit0:
		return 0
	}
	fmt.Fprintf(os.Stderr, "fpcalc stand-in: no warm-up mode %q\n", mode)
	return fpcalcWarmCaseBroken
}

// holdFpcalcWarmUp holds the stand-in until the warm-up stops it, once it has
// written fpcalcStandInReady's file. It sleeps, which arms a timer, as the
// hang case does, and ends by itself after fpcalcWarmHoldMax.
func holdFpcalcWarmUp() int {
	if ready := os.Getenv(fpcalcStandInReady); ready != "" {
		if err := os.WriteFile(ready, []byte("held"), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "fpcalc stand-in: the hold's ready file:", err)
			return fpcalcWarmCaseBroken
		}
	}
	time.Sleep(fpcalcWarmHoldMax)
	fmt.Fprintln(os.Stderr, "fpcalc stand-in: nothing stopped the hold")
	return fpcalcWarmCaseBroken
}

// hungSweepReturnedEarly reports a sweep that came back while the per-file
// budget was still ahead by more than a second. That return is a stand-in
// that exited, not a decode the budget ended. The second is what the
// timeout line asserts.
func hungSweepReturnedEarly(elapsed, budget time.Duration) bool {
	const slack = time.Second
	return budget > slack && elapsed+slack < budget
}

// TestHungSweepReturnedEarly pins the windows-latest duration. Gate run
// 38385471196 attempt 1 failed this package's hang test in 0.78s against
// its 5s budget, with no timeout line.
func TestHungSweepReturnedEarly(t *testing.T) {
	cases := []struct {
		elapsed, budget time.Duration
		early           bool
	}{
		{780 * time.Millisecond, 5 * time.Second, true},
		{4*time.Second - time.Millisecond, 5 * time.Second, true},
		{4 * time.Second, 5 * time.Second, false},
		{5 * time.Second, 5 * time.Second, false},
		{6 * time.Second, 5 * time.Second, false},
	}
	for _, tc := range cases {
		if got := hungSweepReturnedEarly(tc.elapsed, tc.budget); got != tc.early {
			t.Fatalf("elapsed %s budget %s: early = %v, want %v", tc.elapsed, tc.budget, got, tc.early)
		}
	}
}

func readStandInPID(t *testing.T, path string) int {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		t.Fatalf("pid file %q: %v", b, err)
	}
	return pid
}

func killStandIn(path string) {
	b, err := os.ReadFile(path)
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		return
	}
	p, err := os.FindProcess(pid)
	if err != nil || p == nil {
		return
	}
	_ = p.Kill()
}
