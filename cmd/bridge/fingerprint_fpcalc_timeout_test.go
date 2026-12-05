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
// kills it first.
func runFpcalcStandIn() int {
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
func installFpcalcStandIn(t *testing.T, pidFile, nextFile string) {
	t.Helper()
	bin := t.TempDir()
	standintest.Install(t, bin, "fpcalc")
	t.Setenv("PATH", bin)
	t.Setenv(fpcalcStandInEnv, "1")
	t.Setenv(fpcalcStandInPID, pidFile)
	t.Setenv(fpcalcStandInNext, nextFile)
	t.Setenv("GORACE", strings.TrimSpace(os.Getenv("GORACE")+" atexit_sleep_ms=0"))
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
	installFpcalcStandIn(t, pidFile, nextFile)
	// The stand-in on Windows is a copy of this binary. Its first start can
	// sit in CreateProcess while that new exe is scanned, longer than the
	// budget below, so the hang case never reaches its pid write. This start
	// pays that cost first.
	warmFpcalcStandIn(t)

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
func warmFpcalcStandIn(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "fpcalc", "warm.flac")
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("fpcalc stand-in did not start: %v", err)
	}
	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) {
		t.Fatalf("fpcalc stand-in: %v", err)
	}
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
