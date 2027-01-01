package main

import (
	"context"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
	"github.com/acoseac/1-bit-bridge/internal/config"
)

// startCloudCopy starts this bridge's sign-in to 1-bit Cloud, with the plan and
// the copy that go by it (backlog B2023), by the boot snapshot cfg, and answers it
// with what stops it. There is none, a nil job whose routes answer 404, where
// cloudCopy.enabled is off, on a demo bridge, whose visitors are strangers, and on
// one whose control plane decides the switch (Config.CloudCopyManaged), whatever
// the file and the environment say: a library in 1-bit Cloud would be copied into
// itself. What an earlier run left on the disk stays there as it is.
// Where serve does not hold its data directory's lock, another process may be
// using the same files: the job then reads none of them, and says why it is off.
// Where it does, the job shares the lock (dataDirHold) until nothing of it runs any
// more, past the stop's wait too: a write that outlives it would undo what the next
// serve on this directory writes. It copies nothing by itself: a copy that the last
// stop interrupted goes on once serve hands over what one reads of this bridge
// (Job.Ready).
func startCloudCopy(ctx context.Context, cfg *config.Config, lockHeld bool, lock *dataDirHold) (*cloudcopy.Job, func()) {
	nothingToStop := func() {
		// Off, or with no goroutine started.
	}
	switch {
	case !cfg.CloudCopy.Enabled || cfg.Demo.Enabled:
		return nil, nothingToStop
	case cfg.CloudCopyManaged():
		logger.Warn("cloud copy: off, though cloudCopy.enabled is on: this bridge's control plane decides that setting, so no sign-in, plan or copy of an earlier run goes on, and its files stay as they are")
		return nil, nothingToStop
	case !lockHeld:
		return cloudcopy.WithoutLock(), nothingToStop
	}
	ctx, cancel := context.WithCancel(ctx)
	lock.acquire()
	job := cloudcopy.Start(ctx, cfg.DataDir, lock.done)
	return job, func() {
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
