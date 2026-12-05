package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// The probes of the data dir bridge restore holds, named by when they run.
const (
	probeBeforeLock = "before its lock"
	probeLocked     = "once its lock was taken"
	probeAsked      = "after the confirmation"
)

// dataDirProbeWait bounds each probe, beside its context (backlog B1167).
var dataDirProbeWait = 10 * time.Second

// restoreProbeHook, nil in production, runs on a probe's worker at "begin"
// (a non-nil answer is the read's error), "opened" (the first probe's root,
// before its handover) and "end"; and at "open" and "held" on the lock's.
var restoreProbeHook atomic.Pointer[func(phase, at string, r *os.Root) error]

// probeStep runs restoreProbeHook's hook, if any.
func probeStep(phase, at string, r *os.Root) error {
	if hook := restoreProbeHook.Load(); hook != nil && *hook != nil {
		return (*hook)(phase, at, r)
	}
	return nil
}

// restoreDataDir is the data dir bridge restore holds: a root kept open until
// the command returns, so no other directory takes the identity read through
// it, the lock of the server.lock opened in it, and path, the config's spelling.
type restoreDataDir struct {
	path string
	root *os.Root
	id   os.FileInfo
	lock *os.File
}

// release unlocks before it closes the lock's file, then closes the root.
func (d *restoreDataDir) release() {
	if d.lock != nil {
		_ = fsutil.Unlock(d.lock)
		_ = d.lock.Close()
	}
	_ = d.root.Close()
}

// restoreDataDirError is a probe that found the path moved (fsutil.ErrDirReplaced),
// failed or did not answer: phase says when, err, which it wraps, why.
type restoreDataDirError struct {
	phase, path string
	err         error
}

func (e *restoreDataDirError) Error() string {
	if errors.Is(e.err, fsutil.ErrDirReplaced) {
		return fmt.Sprintf("the data directory %q is no longer the directory this restore locked: it led to another one %s", e.path, e.phase)
	}
	return fmt.Sprintf("the data directory %q could not be checked %s: %v", e.path, e.phase, e.err)
}

func (e *restoreDataDirError) Unwrap() error { return e.err }

// probeDataDir runs read on a worker, waited for until ctx ends or
// dataDirProbeWait passes: an answer the caller takes is its own, and a worker
// whose caller left drops what it read (drop), never waited for again.
func probeDataDir[T any](ctx context.Context, phase string, r *os.Root, read func() (T, error), drop func(T)) (T, error) {
	type answer struct {
		v   T
		err error
	}
	out, gone := make(chan answer), make(chan struct{})
	go func() {
		defer func() { _ = probeStep(phase, "end", r) }()
		var a answer
		if a.err = probeStep(phase, "begin", r); a.err == nil {
			a.v, a.err = read()
		}
		select {
		case out <- a:
		case <-gone:
			if a.err == nil && drop != nil {
				drop(a.v)
			}
		}
	}()
	timer := time.NewTimer(dataDirProbeWait)
	defer timer.Stop()
	var zero T
	select {
	case a := <-out:
		return a.v, a.err
	case <-ctx.Done():
		close(gone)
		return zero, fmt.Errorf("stopped before it answered: %w", ctx.Err())
	case <-timer.C:
		close(gone)
		return zero, fmt.Errorf("it did not answer within %s: %w", dataDirProbeWait, context.DeadlineExceeded)
	}
}

// lockRestoreDataDir opens a root on dataDir, reads its identity, locks the
// server.lock opened in it and asks the path again: a failed probe refuses
// before any lock file is opened; contention names the pid of a regular
// server.pid in the root; a move once locked lets the lock go and refuses.
func lockRestoreDataDir(ctx context.Context, dataDir string) (*restoreDataDir, error) {
	d, err := probeDataDir(ctx, probeBeforeLock, nil, func() (*restoreDataDir, error) {
		r, err := os.OpenRoot(dataDir)
		if err != nil {
			return nil, err
		}
		d := &restoreDataDir{path: dataDir, root: r}
		f, err := r.Open(".")
		if err == nil {
			d.id, err = f.Stat()
			_ = f.Close()
		}
		if err == nil {
			err = probeStep(probeBeforeLock, "opened", r)
		}
		if err != nil {
			d.release()
			return nil, err
		}
		return d, nil
	}, (*restoreDataDir).release)
	if err != nil {
		return nil, &restoreDataDirError{phase: probeBeforeLock, path: dataDir, err: err}
	}
	err = probeStep("lock", "open", d.root)
	if err == nil {
		d.lock, err = fsutil.OpenLockFileIn(d.root, serveLockFileName)
	}
	if err == nil {
		if err = fsutil.TryLock(d.lock); err != nil {
			_ = d.lock.Close()
			d.lock = nil
		}
	}
	if errors.Is(err, fsutil.ErrLocked) {
		_ = probeStep("lock", "held", d.root)
		b, _ := fsutil.ReadRegularIn(d.root, serverPIDFileName, 64)
		pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		d.release()
		return nil, &serveDataDirHeldError{dataDir: dataDir, pid: pid}
	}
	if err != nil {
		d.release()
		return nil, &dataDirUnlockedError{lockPath: filepath.Join(dataDir, serveLockFileName), noLocks: fsutil.KeepsNoLocks(err), err: err}
	}
	if err := d.stillAt(ctx, probeLocked); err != nil {
		d.release()
		return nil, err
	}
	return d, nil
}

// stillAt asks, on a bounded worker, whether d's path still leads to d's root.
func (d *restoreDataDir) stillAt(ctx context.Context, phase string) error {
	_, err := probeDataDir(ctx, phase, d.root, func() (struct{}, error) {
		return struct{}{}, fsutil.DirStillIs(d.path, d.id)
	}, nil)
	if err != nil {
		return &restoreDataDirError{phase: phase, path: d.path, err: err}
	}
	return nil
}

// holdRestoreDataDir is holdDataDirForMutation for restore over
// lockRestoreDataDir; refused means its refusal is written to stderr.
func holdRestoreDataDir(ctx context.Context, cfgFile, dataDir string, stderr io.Writer) (*restoreDataDir, bool) {
	if refuseDataDirAway("restore", cfgFile, dataDir, stderr) {
		return nil, true
	}
	if err := prepareServeDataDir(dataDir); err != nil {
		fmt.Fprintf(stderr, "restore: %v.\nMove what stands in its way, or set dataDir in bridge.yaml to a directory, then re-run this command.\n", err)
		return nil, true
	}
	d, err := lockRestoreDataDir(ctx, dataDir)
	var held *serveDataDirHeldError
	var unlocked *dataDirUnlockedError
	switch {
	case err == nil:
		return d, false
	case errors.As(err, &held):
		fmt.Fprintf(stderr, "restore: %s.\nStop it first, then re-run this command.\n", held.Error())
	case errors.As(err, &unlocked):
		fmt.Fprintf(stderr, "restore: the data directory's exclusive lock could not be taken (%v); fix its permissions or use storage that supports locking, then restore again.\n", unlocked.err)
	default:
		fmt.Fprintf(stderr, "restore: %v. Nothing was restored. Keep the bridge stopped and run this again.\n", err)
	}
	return nil, true
}
