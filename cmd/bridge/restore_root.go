package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync/atomic"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// The probes of the data dir bridge restore samples, named by when they run.
const (
	probeBeforeLock = "before its lock"
	probeAsked      = "after the confirmation"
)

// probeWaits bounds each phase's probe beside its context, 10 s where unset.
var probeWaits = map[string]*atomic.Int64{probeBeforeLock: new(atomic.Int64), probeAsked: new(atomic.Int64)}

// restoreProbeHook, nil in production, is loaded once as a probe begins, and
// the hook stored then runs on its worker at "begin" (its error the read's)
// and "end", and on its caller at "receipt".
var restoreProbeHook atomic.Pointer[func(phase, at string) error]

// probeStep runs hook, the one stored as its probe began, if any.
func probeStep(hook *func(phase, at string) error, phase, at string) error {
	if hook != nil && *hook != nil {
		return (*hook)(phase, at)
	}
	return nil
}

// restoreLockDataDir is main's pathname lock, which a test counts.
var restoreLockDataDir = lockServeDataDir

// restoreDataDirError is a probe that found the path moved (fsutil.ErrDirReplaced),
// failed or did not answer: phase says when, err, which it wraps, why.
type restoreDataDirError struct {
	phase, path string
	err         error
}

func (e *restoreDataDirError) Error() string {
	if errors.Is(e.err, fsutil.ErrDirReplaced) {
		return fmt.Sprintf("the data directory %q is no longer the directory this restore found there before its lock: it led to another one %s", e.path, e.phase)
	}
	return fmt.Sprintf("the data directory %q could not be checked %s: %v", e.path, e.phase, e.err)
}

func (e *restoreDataDirError) Unwrap() error { return e.err }

// probeDataDir runs read, an identity or an error, on a worker that holds
// nothing of the restore, waited for until ctx ends or phase's wait passes,
// and asks ctx again as the answer comes, before the command's next step.
func probeDataDir(ctx context.Context, phase, path string, read func() (os.FileInfo, error)) (os.FileInfo, error) {
	type answer struct {
		id  os.FileInfo
		err error
	}
	out := make(chan answer, 1)
	hook := restoreProbeHook.Load()
	go func() {
		defer func() { _ = probeStep(hook, phase, "end") }()
		var a answer
		if a.err = probeStep(hook, phase, "begin"); a.err == nil {
			a.id, a.err = read()
		}
		out <- a
	}()
	wait := 10 * time.Second
	if d := probeWaits[phase].Load(); d > 0 {
		wait = time.Duration(d)
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	var a answer
	select {
	case a = <-out:
		_ = probeStep(hook, phase, "receipt")
		if ctx.Err() != nil {
			a.err = fmt.Errorf("stopped as it answered: %w", context.Cause(ctx))
		}
	case <-ctx.Done():
		a.err = fmt.Errorf("stopped before it answered: %w", context.Cause(ctx))
	case <-timer.C:
		a.err = fmt.Errorf("it did not answer within %s: %w", wait, context.DeadlineExceeded)
	}
	if a.err != nil {
		return nil, &restoreDataDirError{phase: phase, path: path, err: a.err}
	}
	return a.id, nil
}

// stillAt asks, on a bounded worker, whether dataDir still leads to id's directory.
func stillAt(ctx context.Context, dataDir string, id os.FileInfo) error {
	_, err := probeDataDir(ctx, probeAsked, dataDir, func() (os.FileInfo, error) {
		return id, fsutil.DirStillIs(dataDir, id)
	})
	return err
}

// holdRestoreDataDir is holdDataDirForMutation with the data dir's identity
// sampled before the pathname lock, whose directory a retarget can change
// (backlog B1178); refused means its refusal is written to stderr.
func holdRestoreDataDir(ctx context.Context, cfgFile, dataDir string, stderr io.Writer) (id os.FileInfo, release func(), fallback, refused bool) {
	release = func() {
		// Nothing to release: no lock has been taken.
	}
	if refuseDataDirAway("restore", cfgFile, dataDir, stderr) {
		return nil, release, false, true
	}
	if err := prepareServeDataDir(dataDir); err != nil {
		fmt.Fprintf(stderr, "restore: %v.\n", err)
		fmt.Fprintln(stderr, "Move what stands in its way, or set dataDir in bridge.yaml to a directory, then re-run this command.")
		return nil, release, false, true
	}
	id, err := probeDataDir(ctx, probeBeforeLock, dataDir, func() (os.FileInfo, error) { return fsutil.DirIdentity(dataDir) })
	if err != nil {
		fmt.Fprintf(stderr, "restore: %v. Nothing was restored. Keep the bridge stopped and run this again.\n", err)
		return nil, release, false, true
	}
	release, err = restoreLockDataDir(dataDir)
	var held *serveDataDirHeldError
	if errors.As(err, &held) {
		fmt.Fprintf(stderr, "restore: %s.\n", held.Error())
		fmt.Fprintln(stderr, "Stop it first, then re-run this command.")
		return nil, release, false, true
	}
	return id, release, err != nil, false
}
