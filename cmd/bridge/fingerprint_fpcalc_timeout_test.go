package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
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

// fpcalcWarmArg is the warm-up's one argument. The stand-in's default case
// answers 2 to it as to any path it does not know: the dispatch's marker is
// what makes an exit 2 the warm-up's answer.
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
	fpcalcWarmAnswer      = "answer"
	fpcalcWarmUnreached   = "unreached" // holds before its marker
	fpcalcWarmHeld        = "held"      // writes its marker, then holds
	fpcalcWarmExit1       = "exit-1"
	fpcalcWarmExit0       = "exit-0"
	fpcalcWarmUnmarked    = "unmarked"     // exits 2 without the marker
	fpcalcWarmMarkerFails = "marker-fails" // its marker's write fails
)

// fpcalcWarmAnswerCode is the stand-in's answer to the warm-up, an exit its
// default case gives any path it does not know too, so the warm-up takes it
// only with the dispatch's marker; fpcalcWarmMarkerUnwritten is its exit
// where it could not write that marker, its own outcome in the report.
const (
	fpcalcWarmAnswerCode      = 2
	fpcalcWarmMarkerUnwritten = 3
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
	// The stand-in on Windows is a copy of this binary, whose first start
	// there, the hang case's before this warm-up, once wrote no pid within the
	// budget below (backlog B349), for a cause not established
	// (fpcalcWarmBound). This start comes first.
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

// warmReporter is what warmFpcalcStandIn reports through: the test, or a
// recorder a case reads the report from.
type warmReporter interface {
	Helper()
	Fatalf(format string, args ...any)
	Logf(format string, args ...any)
}

// warmFpcalcStandIn starts the stand-in once and waits for it to exit, so
// whatever its first start costs is paid outside the per-file budget. The hang
// case is the second start. Exit 2, its marker written, is the stand-in's
// answer to the warm-up. It fails t with run's error, which says what the
// start came to, and logs what a start that passed took (backlog B1049): `go
// test -v` prints that line, and a run without -v, as windows-latest's is,
// does not.
func warmFpcalcStandIn(t warmReporter, install time.Duration) {
	t.Helper()
	w := fpcalcWarmUp{bound: fpcalcWarmBound, env: warmModeEnv(fpcalcWarmAnswer), install: install}
	report, err := w.run(context.Background())
	if err != nil {
		t.Fatalf("%v", err)
	} else {
		t.Logf("fpcalc stand-in warm-up %s: it answered %d with its marker", report, fpcalcWarmAnswerCode)
	}
}

// fpcalcWarmBound is how long the warm-up's start of the stand-in may take,
// to its exit: 90 s, 20 s until backlog B1049. Two windows-latest warm-ups
// ended with that 20 s passed (gate runs 46003278454 and 48635217315), in the
// later one with the copy under paths its job's Defender exclusion list named.
// What held them is not established: 90 s is a margin over that deadline, not
// a fix for a known cause. It waits on the operating system before the
// per-file budget and the sweep's 15 s bound begin, and bounds nothing the
// test asserts.
const fpcalcWarmBound = 90 * time.Second

// errWarmBoundPassed is the cause a warm-up's context ends with at its bound,
// which a failure names.
var errWarmBoundPassed = errors.New("its bound passed")

// warmMarkerPresent, warmMarkerAbsent and warmMarkerNotChecked are the
// dispatch's marker as run finds it once the stand-in has exited: there, not
// there when checked, or a check that failed. Present shows that the
// stand-in reached its dispatch, not when: a marker written after the
// warm-up's context ended reads present too.
const (
	warmMarkerPresent    = "present"
	warmMarkerAbsent     = "absent when checked"
	warmMarkerNotChecked = "not checked"
)

// fpcalcWarmUp is one start of the stand-in as `fpcalc warm.flac`, the
// warm-up's one invocation. Its caller gives the bound, the mode and the
// install's time; the argument is always fpcalcWarmArg, and run makes the
// dispatch's marker a path of its own for each start.
type fpcalcWarmUp struct {
	// bound is how long the start may take, to the stand-in's exit.
	bound time.Duration
	// env is added to the warm-up's command alone: fpcalcStandInWarm's
	// mode (warmModeEnv), and fpcalcStandInReady's file where a case holds
	// the stand-in.
	env []string
	// install is how long installFpcalcStandIn took.
	install time.Duration
	// afterWait, nil in the warm-up's real use, runs once Wait has returned
	// and before the verdict, a case's seam between the two: it is handed
	// Wait's answer, and what it returns is the answer the verdict reads.
	afterWait func(*exec.Cmd, error) error
	// statMarker, nil in real use (os.Stat), checks the dispatch's marker: a
	// case's seam for a check that fails.
	statMarker func(string) (os.FileInfo, error)
	// killProcess, nil in real use ((*os.Process).Kill), is the kill the
	// command's Cancel requests: a case's seam for one that answers nil.
	killProcess func(*os.Process) error
	// onStarted, nil in real use, runs once the start is stamped: a case's
	// seam for when the wait began.
	onStarted func()
}

// warmModeEnv is the warm-up's environment entry for mode.
func warmModeEnv(mode string) []string {
	return []string{fpcalcStandInWarm + "=" + mode}
}

// run starts the stand-in once, under its bound and parent, and waits for it
// to exit, timing the lookup and Start apart from Wait. Its command's Cancel
// records the one kill request the warm-up makes (warmKill). It passes only
// on the stand-in's answer, exit 2 as its state records it, with the
// dispatch's marker there and a context not ended by the verdict, whatever a
// kill request answered. Otherwise its error, which its caller fails on,
// says the first of these that holds:
//
//   - it did not start: no process, a context that ended before Start
//     included;
//   - its kill request returned nil, or failed: that, Wait's answer and what
//     the marker shows, or that its check failed;
//   - its own exit: it could not write its marker, it exited 0 or another
//     code, or 2 with the marker, without it or unchecked, then a kill request
//     that found it finished and a marker check that failed.
//
// Neither an ended context nor a kill request is read as proof that the
// warm-up ended the stand-in; where the context had ended by the verdict, the
// failure says so and names its cause. Each failure, and the report a pass
// answers, names the elapsed time with its start and its wait, the bound, the
// marker and the install's time.
func (w fpcalcWarmUp) run(parent context.Context) (report string, err error) {
	dir, err := os.MkdirTemp("", "fpcalc-warm-")
	if err != nil {
		report = w.report(0, 0, warmMarkerNotChecked)
		return report, fmt.Errorf("fpcalc stand-in warm-up %s: its marker's directory could not be made: %v", report, err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	// The bound starts with the elapsed time, once the marker's directory is made.
	ctx, cancel := context.WithTimeoutCause(parent, w.bound, errWarmBoundPassed)
	defer cancel()
	marker := filepath.Join(dir, "dispatched")
	var stderr strings.Builder
	var kill warmKill
	began := time.Now()
	cmd, startErr := w.start(ctx, marker, &stderr, &kill)
	started := time.Now()
	if w.onStarted != nil {
		w.onStarted()
	}
	waited := started
	var waitErr error
	if startErr == nil {
		waitErr = cmd.Wait()
		waited = time.Now()
		if w.afterWait != nil {
			waitErr = w.afterWait(cmd, waitErr)
		}
	}
	start := started.Sub(began)
	state, statErr := warmMarkerState(w.statMarker, marker)
	report = w.report(start, waited.Sub(started), state)
	requested, killErr := kill.result()
	var recorded *os.ProcessState
	if cmd != nil {
		recorded = cmd.ProcessState
	}
	code := warmExitCode(recorded, waitErr)
	var ended string
	if ctx.Err() != nil {
		ended = ", and " + warmContextEnd(ctx)
		if start >= w.bound {
			ended += "; its start alone outlasted the bound"
		}
	}
	var unchecked string
	if statErr != nil {
		unchecked = "; " + warmMarkerWords(state, statErr)
	}
	var outcome string
	switch {
	case startErr == nil && code == fpcalcWarmAnswerCode && state == warmMarkerPresent && ended == "":
		return report, nil
	case cmd == nil || cmd.Process == nil:
		outcome = "it did not start: " + startErr.Error()
		if ctx.Err() != nil {
			outcome += fmt.Sprintf(" (%v)", context.Cause(ctx))
		}
	case requested && killErr == nil:
		outcome = fmt.Sprintf("its kill request returned nil; Wait: %v; %s%s", waitErr, warmMarkerWords(state, statErr), ended)
	case requested && !warmKillFoundItFinished(runtime.GOOS, killErr, cmd.ProcessState != nil):
		outcome = fmt.Sprintf("the kill failed: %v; Wait: %v; %s%s", killErr, waitErr, warmMarkerWords(state, statErr), ended)
	case requested:
		outcome = warmExited(code, waitErr, state) + "; its kill request found the process had already finished" + unchecked + ended
	default:
		outcome = warmExited(code, waitErr, state) + unchecked + ended
	}
	if startErr == nil {
		outcome += warmStderr(stderr.String())
	}
	return report, fmt.Errorf("fpcalc stand-in warm-up %s: %s", report, outcome)
}

// start looks the stand-in up on PATH, as the sweep's own lookup does, and
// starts it as `fpcalc warm.flac`, with w's environment and the marker's path
// in the command's own Env, and kill as its Cancel.
func (w fpcalcWarmUp) start(ctx context.Context, marker string, stderr *strings.Builder, kill *warmKill) (*exec.Cmd, error) {
	path, err := exec.LookPath("fpcalc")
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, path, fpcalcWarmArg)
	cmd.Env = append(append(os.Environ(), w.env...), fpcalcStandInMarker+"="+marker)
	cmd.Stderr = stderr
	cmd.Cancel = func() error { return kill.cancel(cmd.Process, w.killProcess) }
	return cmd, cmd.Start()
}

// warmKill is the warm-up's one kill request: whether its command's Cancel
// ran, and what Kill answered. exec's watcher runs Cancel, so both are kept
// under a lock.
type warmKill struct {
	mu        sync.Mutex
	requested bool
	err       error
}

// cancel is the command's Cancel: one kill, by kill where a case gives one and
// (*os.Process).Kill otherwise, its answer kept and returned unchanged.
func (k *warmKill) cancel(p *os.Process, kill func(*os.Process) error) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if !k.requested {
		if kill == nil {
			kill = (*os.Process).Kill
		}
		k.requested, k.err = true, kill(p)
	}
	return k.err
}

// result is whether the kill was requested, and what Kill answered.
func (k *warmKill) result() (bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.requested, k.err
}

// warmKillFoundItFinished answers whether a kill request's answer means the
// process had finished: os.ErrProcessDone, or on Windows a bare EINVAL once
// Wait has recorded the process's state, which Kill answers there for the
// handle Wait released (os/exec_windows.go). A wrapped EINVAL is a
// DuplicateHandle or TerminateProcess that failed, as any other answer is.
func warmKillFoundItFinished(goos string, answer error, recorded bool) bool {
	if errors.Is(answer, os.ErrProcessDone) {
		return true
	}
	return goos == "windows" && answer == syscall.EINVAL && recorded
}

// warmContextEnd says how the warm-up's context had ended by the verdict: its
// own bound, or the context it was given, named by that context's cause.
func warmContextEnd(ctx context.Context) string {
	if cause := context.Cause(ctx); !errors.Is(cause, errWarmBoundPassed) {
		return fmt.Sprintf("its context had ended by the verdict (%v)", cause)
	}
	return "the warm-up's bound had passed by the verdict"
}

// warmMarkerWords says only what the dispatch's marker shows, or, where its
// check failed (statErr), that it could not be checked: never absent.
func warmMarkerWords(state string, statErr error) string {
	switch state {
	case warmMarkerPresent:
		return "its dispatch marker was present"
	case warmMarkerAbsent:
		return "its dispatch marker was absent when checked"
	}
	return fmt.Sprintf("its marker could not be checked: %v", statErr)
}

// report is the warm-up's four fields: the elapsed time with its start and
// its wait, the bound, the marker and the install's time.
func (w fpcalcWarmUp) report(start, wait time.Duration, marker string) string {
	return fmt.Sprintf("[elapsed %s (start %s, wait %s), bound %s, marker %s, install %s]",
		warmDur(start+wait), warmDur(start), warmDur(wait), warmDur(w.bound), marker, warmDur(w.install))
}

// warmDur is a duration as a warm-up's report writes it, to the millisecond.
func warmDur(d time.Duration) string {
	return d.Round(time.Millisecond).String()
}

// warmMarkerState checks the dispatch's marker once the stand-in has exited,
// by stat where a case gives one and os.Stat otherwise.
func warmMarkerState(stat func(string) (os.FileInfo, error), marker string) (string, error) {
	if stat == nil {
		stat = os.Stat
	}
	_, err := stat(marker)
	switch {
	case err == nil:
		return warmMarkerPresent, nil
	case errors.Is(err, os.ErrNotExist):
		return warmMarkerAbsent, nil
	}
	return warmMarkerNotChecked, err
}

// warmExitCode is the code the stand-in exited with, as the command's state
// records it (-1 for a signal), whatever Wait answered; with no state, 0 where
// Wait answered nil and -1 where it answered no exit code (its own failure).
func warmExitCode(state *os.ProcessState, waitErr error) int {
	if state != nil {
		return state.ExitCode()
	}
	if waitErr == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}

// warmExited says how the stand-in exited, by the code its state records
// (warmExitCode), where the warm-up did not pass: an exit 0 with Wait's answer
// where Wait returned an error, no exit code with Wait's answer, and an exit 2
// by what the marker shows, its answer where the marker was present.
func warmExited(code int, waitErr error, state string) string {
	switch {
	case code == 0:
		said := fmt.Sprintf("it exited 0, where the stand-in answers %d", fpcalcWarmAnswerCode)
		if waitErr != nil {
			said += fmt.Sprintf("; Wait answered: %v", waitErr)
		}
		return said
	case code < 0:
		return fmt.Sprintf("it ended without an exit code: %v", waitErr)
	case code == fpcalcWarmMarkerUnwritten:
		return "it could not write its marker"
	case code != fpcalcWarmAnswerCode:
		return fmt.Sprintf("it exited %d, where the stand-in answers %d", code, fpcalcWarmAnswerCode)
	case state == warmMarkerPresent:
		return fmt.Sprintf("it answered %d with its marker", code)
	case state == warmMarkerAbsent:
		return fmt.Sprintf("it exited %d without the marker", code)
	}
	return fmt.Sprintf("it exited %d", code)
}

// warmStderr is what the stand-in printed on its stderr, for a failure's
// words: its first 2 KiB, quoted, or nothing.
func warmStderr(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	const most = 2048
	if len(s) > most {
		s = s[:most] + "…"
	}
	return fmt.Sprintf("; its stderr: %q", s)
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

// runFpcalcWarmUp answers the warm-up by its mode. It writes the dispatch's
// marker first, where fpcalcStandInMarker names one, but in the two modes
// that hold or exit 2 before it. A write that fails is an exit of its own,
// fpcalcWarmMarkerUnwritten. Then it answers: exit 2, a hold, or another
// exit.
func runFpcalcWarmUp(mode string) int {
	switch mode {
	case fpcalcWarmUnreached:
		return holdFpcalcWarmUp()
	case fpcalcWarmUnmarked:
		return fpcalcWarmAnswerCode
	}
	if marker := os.Getenv(fpcalcStandInMarker); marker != "" {
		if mode == fpcalcWarmMarkerFails {
			// Below the marker, as if it were a directory: a write that
			// fails as a real one does.
			marker = filepath.Join(marker, "dispatched")
		}
		if err := os.WriteFile(marker, []byte("dispatched"), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "fpcalc stand-in: the warm-up's marker:", err)
			return fpcalcWarmMarkerUnwritten
		}
	}
	switch mode {
	case fpcalcWarmAnswer, fpcalcWarmMarkerFails:
		return fpcalcWarmAnswerCode
	case fpcalcWarmHeld:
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
