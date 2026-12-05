package backup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// dataDirLookupStep is what restoreReadHook's hook is given for the
// restore's lookup of the data directory its snapshot's bridge.yaml selects.
const dataDirLookupStep = "look up bridge.yaml's data directory"

// DataDirMismatchError is a restore refused, nothing restored, because the
// snapshot's bridge.yaml, installed at the live config's name, would select
// Selected, another directory than Locked, the data directory its caller
// locked (backlog B1167): the next start would open, or make, a library
// there, the restored one left in Locked. Both are absolute, as the configs
// spell them. Its own Error formats them as they are; bridge restore prints
// that, never the restore's error around it, whose words name a path below
// the snapshot as the snapshot was given (spelledAsGiven).
type DataDirMismatchError struct {
	Locked, Selected string
}

func (e *DataDirMismatchError) Error() string {
	return fmt.Sprintf("the locked data directory is %q, but the snapshot config selects %q. Nothing was restored. "+
		"Keep the bridge stopped and retry with a snapshot whose config selects the locked directory.", e.Locked, e.Selected)
}

// lookUpDataDir is the restore's admission of the data directory its
// snapshot's bridge.yaml selects (backlog B1167), asked before the restore's
// last read has answered and decided on once the config's and the snapshot's
// last checks have passed, before the install marker's record: nil where
// the caller names no data directory it locked (Targets' zero value, a
// caller that restores files one by one) or the restore installs no
// bridge.yaml (present false, or no target). Otherwise compareDataDir's
// answer, on a worker that holds nothing of the restore's and writes nothing,
// waited for until ctx ends or wait and watchdogSlack have passed, then
// StopWriteBound more (awaitSourceWorker): past that, or with ctx ended, the
// restore is refused and a worker still out is left to end, its answer
// dropped.
func lookUpDataDir(ctx context.Context, wait time.Duration, snap string, dst Targets, present bool, data []byte) error {
	if dst.DataDir == "" || dst.BridgeYAML == "" || !present {
		return nil
	}
	out := make(chan error, 1)
	go func() {
		defer readStep(dataDirLookupStep, "end")
		readStep(dataDirLookupStep, "begin")
		err := compareDataDir(dst, data)
		if err == nil {
			readStep(dataDirLookupStep, "same")
		}
		out <- err
	}()
	err, answered := awaitSourceWorker(ctx, wait, out)
	switch stopped := ctx.Err(); {
	case stopped != nil:
		return readStopped(snap, "data directory lookup", "bridge.yaml", "", !answered, stopped)
	case !answered:
		return fmt.Errorf("the lookup of the data directory the snapshot's bridge.yaml selects did not answer within %s; nothing was restored",
			wait+watchdogSlack+StopWriteBound)
	}
	return err
}

// dirStillIs is fsutil.DirStillIs, which a test stands in for.
var dirStillIs = fsutil.DirStillIs

// compareDataDir is the lookup's work: the data directory data, the
// snapshot's bridge.yaml, selects at dst.BridgeYAML's name in this process's
// environment (config.DataDirIn), compared by identity with the one the
// caller sampled at the locked spelling before its lock (Targets.DataDirID):
// nil where it is that directory however it is spelled; a
// *DataDirMismatchError where it is another directory or nothing is there;
// and a refusal where the locked spelling no longer leads to the sampled
// directory, where data does not say which directory it
// selects, and where the two cannot be compared. It opens the two directories
// for their identities, and makes nothing.
func compareDataDir(dst Targets, data []byte) error {
	selected, err := config.DataDirIn(data, dst.BridgeYAML)
	if err != nil {
		return fmt.Errorf("the snapshot's bridge.yaml could not be read for the data directory it selects: %w; nothing was restored", err)
	}
	switch err := dirStillIs(dst.DataDir, dst.DataDirID); {
	case errors.Is(err, fsutil.ErrDirReplaced):
		return fmt.Errorf("the data directory %q is no longer the directory this restore found there before its lock: %w; nothing was restored", dst.DataDir, err)
	case err != nil:
		return fmt.Errorf("the data directory %q could not be checked against the one this restore found there before its lock: %w; nothing was restored", dst.DataDir, err)
	}
	switch err := fsutil.DirStillIs(selected, dst.DataDirID); {
	case err == nil:
		return nil
	case errors.Is(err, fsutil.ErrDirReplaced), errors.Is(err, fs.ErrNotExist):
		return &DataDirMismatchError{Locked: dst.DataDir, Selected: selected}
	default:
		return fmt.Errorf("the data directory the snapshot's bridge.yaml selects, %q, could not be compared with the locked one: %w; nothing was restored",
			selected, err)
	}
}
