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

// The two observations of the data dir bridge restore makes (backlog B1167),
// named by when they run: its identity sampled once it is prepared, before
// its lock, and its path asked again after the confirmation.
const (
	probeBeforeLock = "before its lock"
	probeAsked      = "after the confirmation"
)

// probeWaits bounds each observation's wait beside its context, by phase,
// 10 s where none is stored: a test stores a phase's before the command runs.
var probeWaits = map[string]*atomic.Int64{probeBeforeLock: new(atomic.Int64), probeAsked: new(atomic.Int64)}

// probeWait is phase's bound.
func probeWait(phase string) time.Duration {
	if d := probeWaits[phase].Load(); d > 0 {
		return time.Duration(d)
	}
	return 10 * time.Second
}

// restoreProbeHook, nil in production, runs on an observation's worker at
// "begin" (a non-nil answer is the read's error) and "end", and on its
// caller at "receipt", once the worker's answer is received.
var restoreProbeHook atomic.Pointer[func(phase, at string) error]

// probeStep runs restoreProbeHook's hook, if any.
func probeStep(phase, at string) error {
	if hook := restoreProbeHook.Load(); hook != nil && *hook != nil {
		return (*hook)(phase, at)
	}
	return nil
}

// restoreLockDataDir is main's pathname lock, which a test counts.
var restoreLockDataDir = lockServeDataDir

// restoreDataDirError is an observation that found the path moved
// (fsutil.ErrDirReplaced), failed or did not answer: phase says when, err,
// which it wraps, why.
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

// probeDataDir runs read, which hands back only an identity or an error, on a
// worker that closes what it opens, holds nothing of the restore and makes
// nothing; its caller waits until ctx ends or phase's wait passes (the read
// can outlive it) and asks ctx again as it receives the answer, so a stop
// that came with it refuses before the command's next step.
func probeDataDir(ctx context.Context, phase, path string, read func() (os.FileInfo, error)) (os.FileInfo, error) {
	type answer struct {
		id  os.FileInfo
		err error
	}
	out := make(chan answer, 1)
	go func() {
		defer func() { _ = probeStep(phase, "end") }()
		var a answer
		if a.err = probeStep(phase, "begin"); a.err == nil {
			a.id, a.err = read()
		}
		out <- a
	}()
	timer := time.NewTimer(probeWait(phase))
	defer timer.Stop()
	var a answer
	select {
	case a = <-out:
		_ = probeStep(phase, "receipt")
		if ctx.Err() != nil {
			a.err = fmt.Errorf("stopped as it answered: %w", context.Cause(ctx))
		}
	case <-ctx.Done():
		a.err = fmt.Errorf("stopped before it answered: %w", context.Cause(ctx))
	case <-timer.C:
		a.err = fmt.Errorf("it did not answer within %s: %w", probeWait(phase), context.DeadlineExceeded)
	}
	if a.err != nil {
		return nil, &restoreDataDirError{phase: phase, path: path, err: a.err}
	}
	return a.id, nil
}

// stillAt asks, on a bounded worker, whether dataDir still leads to the
// directory sampled as id before the lock.
func stillAt(ctx context.Context, dataDir string, id os.FileInfo) error {
	_, err := probeDataDir(ctx, probeAsked, dataDir, func() (os.FileInfo, error) {
		return id, fsutil.DirStillIs(dataDir, id)
	})
	return err
}

// holdRestoreDataDir is holdDataDirForMutation for restore with its data
// dir's identity sampled (B1167): the record's check, the preparation, the
// sample on a bounded worker, then main's pathname lock, which a retarget
// after the sample can put in another directory (backlog B1178). fallback is
// a lock that could not be taken but for contention; refused, a refusal
// written to stderr.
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
