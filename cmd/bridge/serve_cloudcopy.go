package main

import (
	"context"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
	"github.com/acoseac/1-bit-bridge/internal/config"
)

// cloudCopyStart begins the sign-in to 1-bit Cloud that the data directory dir holds, with
// its plan and its copy, as cloudcopy.Start does, which it is in production.
type cloudCopyStart func(ctx context.Context, dir string, phones *auth.Store, ended func()) *cloudcopy.Job

// startCloudCopy starts this bridge's sign-in to 1-bit Cloud, with the plan and the copy
// that go by it (backlog B2023), by the boot snapshot cfg, and answers it with what stops
// it. Where the bridge does not offer that (Config.CloudCopyOffered), there is no job, and
// the answer says why: the console goes by these two alone, and its routes answer 404. That
// is asked before anything is touched, so what an earlier run left on the disk stays there as
// it is, and no request leaves, one that would end a permission among them. The log says so
// where somebody turned the copying on all the same.
// Where serve does not hold its data directory's lock, another process may be
// using the same files: the job then reads none of them, and says why it is off.
// Where it does, the job shares the lock (dataDirHold) until nothing of it runs any
// more, past the stop's wait too: a write that outlives it would undo what the next
// serve on this directory writes. It copies nothing by itself: a copy that the last
// stop interrupted goes on once serve hands over what one reads of this bridge
// (Job.Ready).
// A sign-in that a phone began ends with its pairing. So the job gets serve's own store of
// the paired phones, phones: what the console and the pairing flow end, they end there, and
// the job hears of it at once.
func startCloudCopy(ctx context.Context, cfg *config.Config, phones *auth.Store, lockHeld bool, lock *dataDirHold, start cloudCopyStart) (job *cloudcopy.Job, shut config.CloudCopyShut, stop func()) {
	nothingToStop := func() {
		// Not offered, or with no goroutine started.
	}
	offered, why := cfg.CloudCopyOffered()
	switch {
	case !offered:
		if cfg.CloudCopyAsked() {
			logger.Warn("cloud copy: off, though cloudCopy.enabled is on: no sign-in, plan or copy of an earlier run goes on, and its files stay as they are",
				"reason", string(why))
		}
		return nil, why, nothingToStop
	case !lockHeld:
		return cloudcopy.WithoutLock(), "", nothingToStop
	}
	if start == nil {
		start = cloudcopy.Start
	}
	ctx, cancel := context.WithCancel(ctx)
	lock.acquire()
	job = start(ctx, cfg.DataDir, phones, lock.done)
	return job, "", func() {
		cancel()
		grace := time.NewTimer(shutdownGrace)
		defer grace.Stop()
		select {
		case <-job.Done():
		case <-grace.C:
			logger.Warn("cloud copy: a write did not end within the shutdown grace, and keeps the data directory's lock until it does", "grace", shutdownGrace)
		}
	}
}
