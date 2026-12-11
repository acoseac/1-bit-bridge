package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/acoustid"
)

const (
	// warmCaseBound is the bound a case gives its warm-up: past any first
	// start of a fresh copy, so no case races one.
	warmCaseBound = 3 * time.Minute
	// warmCaseWatchdog is how long a holding case waits for its stand-in to
	// hold, and then for its warm-up to return once the case stops it:
	// below warmCaseBound, so the case, never the bound, ends a hold.
	warmCaseWatchdog = 2 * time.Minute
)

// errWarmCaseStopped is the cause a holding case ends its warm-up's context
// with, once its stand-in holds.
var errWarmCaseStopped = errors.New("the case ended its context once the stand-in held")

// errWarmStoppedFirst is the cause a case ends its warm-up's context with
// before the warm-up starts anything.
var errWarmStoppedFirst = errors.New("the case ended it before its start")

// errWarmEndedAfterWait is the cause a case ends its warm-up's context with
// once Wait has returned and before the verdict.
var errWarmEndedAfterWait = errors.New("the case ended its context once Wait had returned")

// warmReportRe reads a warm-up's report: the elapsed time with its start and
// its wait, the bound, the marker and the install, then what happened.
var warmReportRe = regexp.MustCompile(`(?s)^fpcalc stand-in warm-up \[elapsed (\S+) \(start (\S+), wait (\S+)\), ` +
	`bound (\S+), marker (present|absent when checked|not checked), install (\S+)\]: (.*)$`)

// TestTheFpcalcWarmUpSaysWhatTookTheTime starts the stand-in as
// TestAHungFpcalcDoesNotHoldTheSweep's warm-up does, once for each way a
// start can end (backlog B1049). windows-latest failed that warm-up twice as
// "did not start: exit status 1": the warm-up read any expired context so, and
// exit 1 is what TerminateProcess leaves, whatever held the start. Each
// failure says what happened and names the elapsed time, its start and its
// wait, the bound, whether the dispatch's marker was there and how long the
// install took; the stand-in's answer passes, and the wrapper logs what a pass
// took. One copy serves every case, started once under a case's bound before
// any of them, so no case, run alone or not, is its first start. A case that
// holds its stand-in ends the warm-up's context itself, once the stand-in has
// said it holds, under a watchdog.
func TestTheFpcalcWarmUpSaysWhatTookTheTime(t *testing.T) {
	install := installFpcalcStandIn(t, "", "")
	setup := fpcalcWarmUp{bound: warmCaseBound, env: warmModeEnv(fpcalcWarmAnswer), install: install}
	if _, err := setup.run(context.Background()); err != nil {
		t.Fatalf("the stand-in's setup start: %v", err)
	}
	t.Run("the stand-in's answer passes", func(t *testing.T) {
		w := fpcalcWarmUp{bound: fpcalcWarmBound, env: warmModeEnv(fpcalcWarmAnswer), install: install}
		if _, err := w.run(context.Background()); err != nil {
			t.Fatalf("the warm-up of the stand-in's answer failed: %v", err)
		}
	})
	t.Run("a pass logs what it took", func(t *testing.T) {
		var log warmLog
		began := time.Now()
		warmFpcalcStandIn(&log, install)
		took := time.Since(began)
		if len(log.fatal) != 0 || len(log.logs) != 1 {
			t.Fatalf("the warm-up failed %q and logged %q; want it to pass and log one line", log.fatal, log.logs)
		}
		line := log.logs[0]
		m := warmReportRe.FindStringSubmatch(line)
		if m == nil {
			t.Fatalf("the pass's line carries none of the warm-up's four fields: %s", line)
		}
		if elapsed, err := time.ParseDuration(m[1]); err != nil || elapsed < 0 || elapsed > took+time.Millisecond {
			t.Errorf("its elapsed time %q is not within the %v the case measured: %s", m[1], took, line)
		}
		if got, err := time.ParseDuration(m[6]); err != nil || got < install-time.Millisecond || got > install+time.Millisecond {
			t.Errorf("its install %q is not the %v the install took: %s", m[6], install, line)
		}
		if bound, err := time.ParseDuration(m[4]); err != nil || bound != fpcalcWarmBound {
			t.Errorf("its bound %q is not the warm-up's %v: %s", m[4], fpcalcWarmBound, line)
		}
		if m[5] != warmMarkerPresent || !strings.Contains(m[7], "answered 2 with its marker") {
			t.Errorf("the pass's line says marker %q and %q; want present and the stand-in's answer: %s", m[5], m[7], line)
		}
	})
	for _, c := range []struct {
		name, mode string
		holds      bool   // the stand-in holds until the case stops it
		noPath     bool   // PATH names nothing, so the start fails
		stopped    bool   // the warm-up's context ends before its start
		says       string // what the failure says happened
		marker     string // its marker field
		rejects    string // what the failure must not say
	}{
		{name: "it reached its dispatch and held", mode: fpcalcWarmHeld, holds: true,
			says: "its dispatch marker was present", marker: "present"},
		{name: "it held before writing its marker", mode: fpcalcWarmUnreached, holds: true,
			says: "its dispatch marker was absent when checked", marker: "absent when checked"},
		{name: "it exited 1", mode: fpcalcWarmExit1, says: "exited 1", marker: "present"},
		{name: "it exited 0", mode: fpcalcWarmExit0, says: "exited 0", marker: "present", rejects: "Wait answered"},
		{name: "it exited 2 without the marker", mode: fpcalcWarmUnmarked,
			says: "exited 2 without the marker", marker: "absent when checked"},
		{name: "it did not start", mode: fpcalcWarmAnswer, noPath: true,
			says: "did not start", marker: "absent when checked"},
		{name: "it could not write its marker", mode: fpcalcWarmMarkerFails,
			says: "could not write its marker", marker: "absent when checked"},
		{name: "its context ended before its start", mode: fpcalcWarmAnswer, stopped: true,
			says: "did not start: context canceled (" + errWarmStoppedFirst.Error() + ")", marker: "absent when checked"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.noPath {
				t.Setenv("PATH", "")
			}
			w := fpcalcWarmUp{bound: warmCaseBound, env: warmModeEnv(c.mode), install: install}
			var took time.Duration
			var err error
			if c.holds {
				ready := filepath.Join(t.TempDir(), "ready")
				w.env = append(w.env, fpcalcStandInReady+"="+ready)
				took, err = runHeldWarmUp(t, w, ready)
			} else {
				parent := context.Background()
				if c.stopped {
					ctx, stop := context.WithCancelCause(parent)
					stop(errWarmStoppedFirst)
					parent = ctx
				}
				began := time.Now()
				_, err = w.run(parent)
				took = time.Since(began)
			}
			_, wait, _ := requireWarmFailure(t, err, took, w.bound, install, c.marker, c.says)
			if c.rejects != "" {
				rejectWarmClaims(t, err, c.rejects)
			}
			if c.holds && (!strings.Contains(err.Error(), errWarmCaseStopped.Error()) ||
				!strings.Contains(err.Error(), "its kill request returned nil")) {
				t.Errorf("the failure does not name its context's cause (%q) and its kill's nil: %v", errWarmCaseStopped, err)
			}
			if c.holds && wait <= 0 {
				t.Errorf("its wait %v is not above zero, where its stand-in held from its start until the case stopped it: %v", wait, err)
			}
		})
	}
	t.Run("it exited 1 and its context ended before the verdict", func(t *testing.T) {
		parent, stop := context.WithCancelCause(context.Background())
		defer stop(nil)
		w := fpcalcWarmUp{bound: warmCaseBound, env: warmModeEnv(fpcalcWarmExit1), install: install,
			afterWait: func(_ *exec.Cmd, waitErr error) error { stop(errWarmEndedAfterWait); return waitErr }}
		began := time.Now()
		_, err := w.run(parent)
		requireWarmFailure(t, err, time.Since(began), w.bound, install, warmMarkerPresent, "it exited 1")
		if !strings.Contains(err.Error(), errWarmEndedAfterWait.Error()) {
			t.Errorf("the failure does not name its context's cause (%q): %v", errWarmEndedAfterWait, err)
		}
		rejectWarmClaims(t, err, "stopped it", "bound passed", "bound had passed")
	})
	t.Run("a kill request after it exited 1", func(t *testing.T) {
		var got error
		w := fpcalcWarmUp{bound: warmCaseBound, env: warmModeEnv(fpcalcWarmExit1), install: install,
			afterWait: func(cmd *exec.Cmd, waitErr error) error { got = cmd.Cancel(); return waitErr }}
		began := time.Now()
		_, err := w.run(context.Background())
		took := time.Since(began)
		// Off Windows a Kill once Wait has returned answers os.ErrProcessDone;
		// Windows' Wait releases the handle, and its Kill answers a bare EINVAL.
		finished := errors.Is(got, os.ErrProcessDone)
		if runtime.GOOS == "windows" {
			finished = got == syscall.EINVAL
		}
		if !finished {
			t.Fatalf("the kill request after Wait answered %v", got)
		}
		requireWarmFailure(t, err, took, w.bound, install, warmMarkerPresent,
			"it exited 1, where the stand-in answers 2; its kill request found the process had already finished")
		rejectWarmClaims(t, err, "stopped", "still running", "bound passed", "bound had passed")
	})
	t.Run("its exit is read from its state where Wait answered otherwise", func(t *testing.T) {
		// exec answers this in place of an exit 0's nil only where its watcher
		// runs Cancel between the child's exit and Wait collecting it, an order
		// no seam outside os/exec can force, so the case gives the answer.
		answer := fmt.Errorf("exec: canceling Cmd: %w", syscall.EINVAL)
		w := fpcalcWarmUp{bound: warmCaseBound, env: warmModeEnv(fpcalcWarmExit0), install: install,
			afterWait: func(_ *exec.Cmd, waitErr error) error {
				if waitErr != nil {
					t.Errorf("Wait answered %v for an exit 0", waitErr)
				}
				return answer
			}}
		began := time.Now()
		_, err := w.run(context.Background())
		requireWarmFailure(t, err, time.Since(began), w.bound, install, warmMarkerPresent,
			"it exited 0, where the stand-in answers 2; Wait answered: "+answer.Error())
		rejectWarmClaims(t, err, "ended without an exit code")
	})
	t.Run("its marker check failed and the rest is said", func(t *testing.T) {
		parent, stop := context.WithCancelCause(context.Background())
		defer stop(nil)
		errCheck := errors.New("the case's check of the marker failed")
		w := fpcalcWarmUp{bound: warmCaseBound, env: warmModeEnv(fpcalcWarmExit1), install: install,
			statMarker: func(string) (os.FileInfo, error) { return nil, errCheck },
			afterWait: func(cmd *exec.Cmd, waitErr error) error {
				_ = cmd.Cancel()
				stop(errWarmEndedAfterWait)
				return waitErr
			}}
		began := time.Now()
		_, err := w.run(parent)
		requireWarmFailure(t, err, time.Since(began), w.bound, install, warmMarkerNotChecked,
			"it exited 1, where the stand-in answers 2; its kill request found the process had already finished; "+
				"its marker could not be checked: "+errCheck.Error()+", and its context had ended by the verdict ("+errWarmEndedAfterWait.Error()+")")
		rejectWarmClaims(t, err, "absent when checked", "stopped", "still running")
	})
	t.Run("it exited 2 and its marker check failed", func(t *testing.T) {
		errCheck := errors.New("the case's check of the marker failed")
		w := fpcalcWarmUp{bound: warmCaseBound, env: warmModeEnv(fpcalcWarmAnswer), install: install,
			statMarker: func(string) (os.FileInfo, error) { return nil, errCheck }}
		began := time.Now()
		_, err := w.run(context.Background())
		requireWarmFailure(t, err, time.Since(began), w.bound, install, warmMarkerNotChecked,
			"it exited 2; its marker could not be checked: "+errCheck.Error())
		rejectWarmClaims(t, err, "with its marker", "without the marker", "absent when checked", "kill request", "context had ended")
	})
	t.Run("it answered 2 and its context ended before the verdict", func(t *testing.T) {
		parent, stop := context.WithCancelCause(context.Background())
		defer stop(nil)
		w := fpcalcWarmUp{bound: warmCaseBound, env: warmModeEnv(fpcalcWarmAnswer), install: install,
			afterWait: func(_ *exec.Cmd, waitErr error) error { stop(errWarmEndedAfterWait); return waitErr }}
		began := time.Now()
		_, err := w.run(parent)
		requireWarmFailure(t, err, time.Since(began), w.bound, install, warmMarkerPresent,
			"it answered 2 with its marker, and its context had ended by the verdict ("+errWarmEndedAfterWait.Error()+")")
		rejectWarmClaims(t, err, "without the marker", "stopped", "bound passed", "bound had passed")
	})
	for _, ended := range []bool{false, true} {
		name := "it answered 2 and its kill request answered nil"
		if ended {
			name += " and its context ended"
		}
		t.Run(name, func(t *testing.T) {
			parent, stop := context.WithCancelCause(context.Background())
			defer stop(nil)
			w := fpcalcWarmUp{bound: warmCaseBound, env: warmModeEnv(fpcalcWarmAnswer), install: install,
				killProcess: func(*os.Process) error { return nil },
				afterWait: func(cmd *exec.Cmd, waitErr error) error {
					if err := cmd.Cancel(); err != nil {
						t.Errorf("the case's kill request answered %v, where its kill answers nil", err)
					}
					if ended {
						stop(errWarmEndedAfterWait)
					}
					return waitErr
				}}
			began := time.Now()
			_, err := w.run(parent)
			if !ended {
				if err != nil {
					t.Errorf("its answer with a live context failed for a kill request that answered nil: %v", err)
				}
				return
			}
			requireWarmFailure(t, err, time.Since(began), w.bound, install, warmMarkerPresent,
				"its kill request returned nil; Wait: exit status 2; its dispatch marker was present, "+
					"and its context had ended by the verdict ("+errWarmEndedAfterWait.Error()+")")
		})
	}
	t.Run("Compute's runs never answer as the warm-up", func(t *testing.T) {
		dir := t.TempDir()
		marker, ready := filepath.Join(dir, "marker"), filepath.Join(dir, "ready")
		// Inherited, as a sweep's child inherits this process's environment:
		// the warm-up hands them to its own command alone, and a start that is
		// not the warm-up's must take nothing from them. A run that took the
		// mode would exit 0 with no output, which Compute reads as no JSON.
		t.Setenv(fpcalcStandInWarm, fpcalcWarmExit0)
		t.Setenv(fpcalcStandInMarker, marker)
		t.Setenv(fpcalcStandInReady, ready)
		for _, name := range []string{fpcalcWarmArg, "next.flac", "track.flac"} {
			abs := filepath.Join(dir, name)
			if err := os.WriteFile(abs, []byte(name), 0o644); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), warmCaseBound)
			fp, err := acoustid.Compute(ctx, abs, time.Second)
			cancel()
			switch {
			case name == "next.flac":
				if err != nil || fp.Value != "AAAA" {
					t.Errorf("Compute of %s = %+v, %v; want the stand-in's next.flac fingerprint", name, fp, err)
				}
			case err == nil || !strings.Contains(err.Error(), "unexpected path"):
				t.Errorf("Compute of %s: %v; want the stand-in's refusal of a path it does not know", name, err)
			}
		}
		for _, f := range []string{marker, ready} {
			if _, err := os.Stat(f); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("a run that is not the warm-up's wrote %s: %v", filepath.Base(f), err)
			}
		}
	})
}

// TestWhichKillAnswersMeanTheProcessHadFinished pins the verdict's reading of
// a kill request's answer (warmKillFoundItFinished) on every system from any
// host: os.ErrProcessDone, and on Windows a bare EINVAL once Wait has recorded
// the process's state, which a Kill answers there once Wait has released the
// handle; never an EINVAL elsewhere, before a state, or wrapped, as a failed
// DuplicateHandle or TerminateProcess comes back.
func TestWhichKillAnswersMeanTheProcessHadFinished(t *testing.T) {
	for _, c := range []struct {
		goos             string
		answer           error
		recorded, finish bool
	}{
		{"windows", syscall.EINVAL, true, true},
		{"windows", syscall.EINVAL, false, false},
		{"linux", syscall.EINVAL, true, false},
		{"linux", os.ErrProcessDone, true, true},
		{"windows", os.ErrProcessDone, false, true},
		{"windows", errors.New("TerminateProcess: Access is denied."), true, false},
		{"windows", os.NewSyscallError("TerminateProcess", syscall.EINVAL), true, false},
	} {
		if got := warmKillFoundItFinished(c.goos, c.answer, c.recorded); got != c.finish {
			t.Errorf("%s, %q, state recorded %v: finished %v, want %v", c.goos, c.answer, c.recorded, got, c.finish)
		}
	}
}

// warmLog records what warmFpcalcStandIn reports, for a case that reads its
// log.
type warmLog struct {
	logs, fatal []string
}

func (l *warmLog) Helper() {}

func (l *warmLog) Fatalf(format string, args ...any) {
	l.fatal = append(l.fatal, fmt.Sprintf(format, args...))
}

func (l *warmLog) Logf(format string, args ...any) {
	l.logs = append(l.logs, fmt.Sprintf(format, args...))
}

// runHeldWarmUp runs w on a goroutine of its own, waits until its stand-in
// holds (it writes ready) and run has stamped its start (onStarted), then 20
// ms more by a timer, which orders nothing (the comment at it says what it is
// for), and then ends the warm-up's context with errWarmCaseStopped: the case
// decides when the context ends, after the stand-in's start, so no hold races
// a first start. It answers how long the run took and its error.
func runHeldWarmUp(t *testing.T, w fpcalcWarmUp, ready string) (time.Duration, error) {
	t.Helper()
	parent, stop := context.WithCancelCause(context.Background())
	stamped := make(chan struct{})
	w.onStarted = func() { close(stamped) }
	exited := make(chan struct{})
	var took time.Duration
	var err error
	began := time.Now()
	go func() {
		defer close(exited)
		_, err = w.run(parent)
		took = time.Since(began)
	}()
	drainLoopOnCleanup(t, func() { stop(errWarmCaseStopped) }, exited, "a held warm-up")
	if !awaitWarmHold(t, ready, exited) {
		t.Fatalf("the warm-up returned before its stand-in held: %v", err)
	}
	select {
	case <-stamped:
	case <-time.After(warmCaseWatchdog):
		t.Fatalf("the warm-up did not stamp its start within %v of its stand-in holding", warmCaseWatchdog)
	}
	// The ready file and onStarted have put the stop after the stand-in's
	// start already, so this timer orders nothing. It keeps the wait the held
	// cases require above zero: the report rounds that wait to the
	// millisecond, and on Windows two readings of time.Now can be a whole step
	// of its clock apart, about 15.6 ms, or the same reading (build-ci-tests.md,
	// "Windows CI catches wall-clock assumptions"); one step and a margin keep
	// the reported wait above zero there. A clock step is no event a case can
	// wait for, so a fixed time is right here.
	<-time.NewTimer(20 * time.Millisecond).C
	stop(errWarmCaseStopped)
	select {
	case <-exited:
	case <-time.After(warmCaseWatchdog):
		t.Fatalf("the warm-up did not return within %v of the case stopping it", warmCaseWatchdog)
	}
	return took, err
}

// awaitWarmHold waits until the stand-in a holding case runs has written
// ready, and answers false at once where the warm-up returns first. It fails
// the case at warmCaseWatchdog.
func awaitWarmHold(t *testing.T, ready string, exited <-chan struct{}) bool {
	t.Helper()
	watchdog := time.NewTimer(warmCaseWatchdog)
	defer watchdog.Stop()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		if _, err := os.Stat(ready); err == nil {
			return true
		}
		select {
		case <-exited:
			return false
		case <-watchdog.C:
			t.Fatalf("the stand-in did not hold within %v", warmCaseWatchdog)
		case <-tick.C:
		}
	}
}

// rejectWarmClaims fails the case for each claim err's text makes.
func rejectWarmClaims(t *testing.T, err error, claims ...string) {
	t.Helper()
	for _, claim := range claims {
		if strings.Contains(err.Error(), claim) {
			t.Errorf("the failure claims %q: %v", claim, err)
		}
	}
}

// requireWarmFailure asserts that err is a warm-up's failure that says what
// happened and carries the four fields: the elapsed time (its start and its
// wait making it up, the whole within took, what the case measured around the
// run), the bound, the marker and the install. Each is its own assertion. It
// answers the start, the wait and the elapsed time it read.
func requireWarmFailure(t *testing.T, err error, took, bound, install time.Duration, marker, says string) (start, wait, elapsed time.Duration) {
	t.Helper()
	if err == nil {
		t.Fatalf("the warm-up passed; want a failure saying %q", says)
	}
	msg := err.Error()
	if !strings.Contains(msg, says) {
		t.Errorf("the failure does not say %q: %s", says, msg)
	}
	m := warmReportRe.FindStringSubmatch(msg)
	if m == nil {
		t.Fatalf("the failure carries none of the warm-up's four fields (elapsed, bound, marker, install): %s", msg)
	}
	field := func(i int, name string) time.Duration {
		d, perr := time.ParseDuration(m[i])
		if perr != nil {
			t.Fatalf("its %s %q is no duration: %s", name, m[i], msg)
		}
		return d
	}
	// The report rounds each duration to the millisecond.
	const rounding = time.Millisecond
	elapsed, start, wait = field(1, "elapsed time"), field(2, "start"), field(3, "wait")
	if elapsed < 0 || elapsed > took+rounding {
		t.Errorf("elapsed %v is not within the %v the case measured around the run: %s", elapsed, took, msg)
	}
	if gap := start + wait - elapsed; gap < -2*rounding || gap > 2*rounding {
		t.Errorf("start %v and wait %v do not make up elapsed %v: %s", start, wait, elapsed, msg)
	}
	if got := field(4, "bound"); got != bound {
		t.Errorf("bound %v, want the %v the case gave: %s", got, bound, msg)
	}
	if m[5] != marker {
		t.Errorf("marker %q, want %q: %s", m[5], marker, msg)
	}
	if got := field(6, "install"); got < install-rounding || got > install+rounding {
		t.Errorf("install %v, want the %v the install took: %s", got, install, msg)
	}
	return start, wait, elapsed
}
