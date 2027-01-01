package main

import (
	"context"
	"errors"

	"github.com/acoseac/1-bit-bridge/internal/admin"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/updater"
	"github.com/acoseac/1-bit-bridge/internal/version"
)

// cloudCopyOnSave is serve's admin.Deps.CloudCopyOnSave (backlog B2023): for a
// console save that turns cloudCopy.enabled on, whether the running version is
// on trial after its install, by the install marker in dataDir
// (updater.AwaitsConfirmation). A version that keeps failing then is put back to
// the one before by the bridge itself, and one from before this key does not
// start with a file that writes it. So the on is refused until the trial is
// over, whatever the backup is, and where the marker cannot be read.
//
// It decides under the install marker's lock, taken as an off of update checks
// takes it (updater.LockForChecksOff: its place among the locks, and its wait as
// wait says) and let go by the release it answers, once the save is published.
// The running version's trial can begin while it runs: the console's Roll back
// puts an older program in its place, and a `bridge update` of that one installs
// this version again, over it. held says that the same save holds the lock for
// an off already; a second ask for it would wait for the first.
//
// On a filesystem that keeps no locks the on is saved without the question, as
// that off is: nothing puts a version back by itself there, and no trial ends
// there either.
func cloudCopyOnSave(dataDir string, wait updater.ChecksOffWait) func(context.Context, bool) (func(), error) {
	return func(ctx context.Context, held bool) (func(), error) {
		release := func() { /* the save's own hold, which it lets go itself */ }
		if !held {
			lock, err := updater.LockForChecksOff(ctx, dataDir, wait)
			if err != nil {
				return nil, cloudCopyOnLockError(err)
			}
			if !lock.Held() {
				return lock.Release, nil
			}
			release = lock.Release
		}
		st, err := updater.LoadState(dataDir)
		switch {
		case err != nil:
			logger.Warn("an on of cloudCopy.enabled was refused: the install marker could not be read", "detail", fsutil.ErrorWithoutPath(err))
			err = &consoleRefusal{sentinel: admin.ErrCloudCopyOnUnchecked, err: err}
		case updater.AwaitsConfirmation(st, version.ServerVersion):
			err = admin.ErrCloudCopyOnTrial
		default:
			return release, nil
		}
		release()
		return nil, err
	}
}

// cloudCopyOnLockError is err, what the install marker's lock answered an on, for
// the console: its sentinel where the lock could not be held, which the log says
// with the lock's own answer, and a stop (ctx's error) as it is.
func cloudCopyOnLockError(err error) error {
	var refused *updater.ChecksOffLockError
	if !errors.As(err, &refused) {
		return err
	}
	cause := refused.Unwrap()
	logger.Warn("an on of cloudCopy.enabled was refused: the install marker's lock could not be held", "detail", cause)
	return &consoleRefusal{sentinel: admin.ErrCloudCopyOnLocked, err: cause}
}
