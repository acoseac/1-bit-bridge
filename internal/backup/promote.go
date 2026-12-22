package backup

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// promoteDatabase renames staged, the snapshot's database, over target, the
// database a full restore replaces, right after the beforeDatabaseCopy hook,
// under the restore's exclusive hold of the store, and no context stops it. A
// regular file at target is settled first (manifest.SettleForPromotion): an
// unfinished write its -journal holds is undone, and what its -wal holds is
// written into it; a database SQLite calls damaged is left unsettled. Then, on
// every branch, -wal, -shm and -journal are removed, one not there ignored,
// target's directory is synced where the platform can sync one, and staged is
// renamed in; a damaged database is said through warnRestore once it is
// replaced. A failure is returned, its cause kept and the damage said in it,
// nothing renamed or removed after it.
func promoteDatabase(staged, target string, opts RestoreOptions) error {
	var damaged error
	fi, err := os.Lstat(target)
	if err != nil && !fsutil.NotThere(err) {
		return fmt.Errorf("look at %s before the settle: %w", ManifestDBFileName, err)
	}
	if err == nil && fi.Mode().IsRegular() {
		if err := manifest.SettleForPromotion(target); errors.Is(err, manifest.ErrSettleDamaged) {
			damaged = err
		} else if err != nil {
			return err
		}
	}
	fail := func(err error) error {
		if damaged != nil {
			return fmt.Errorf("%w; %w", damaged, err)
		}
		return err
	}
	remove := os.Remove
	if opts.removeSidecar != nil {
		remove = opts.removeSidecar
	}
	for _, sidecar := range []string{target + "-wal", target + "-shm", target + "-journal"} {
		if err := remove(sidecar); err != nil && !fsutil.NotThere(err) {
			return fail(fmt.Errorf("%w %s: %w", manifest.ErrSidecarNotRemoved, filepath.Base(sidecar), err))
		}
	}
	if err := atomicwrite.SyncDirectory(filepath.Dir(target)); err != nil && !errors.Is(err, atomicwrite.ErrNoDirectoryBarrier) {
		return fail(&promotionStep{"the directory of the database in place could not be synced once its sidecars were removed", err})
	}
	if err := atomicwrite.RenameWithRetry(staged, target); err != nil {
		return fail(&promotionStep{"the rename over the database in place failed", err})
	}
	if damaged != nil {
		warnRestore(opts, "restore: "+damaged.Error()+"; they were removed, and the snapshot's database replaced it")
	}
	return nil
}

// promotionStep is a promotion's failure at the directory's sync or at the
// rename: what says which, and its cause, which Error reads as and Unwrap keeps.
type promotionStep struct {
	what string
	err  error
}

func (e *promotionStep) Error() string { return e.err.Error() }

// Unwrap is the step's cause.
func (e *promotionStep) Unwrap() error { return e.err }

// promotionRefusal is a restore's refusal at the database's promotion, the
// database in place left where it is: what the restore had written by then
// (restored) and not (unrestored), the install marker's record of the store
// change and the player seal's completion each only where this restore wrote
// it, and its cause, which Unwrap keeps, each step said as the one that failed.
type promotionRefusal struct {
	restored, unrestored []string
	recorded, sealed     bool
	err                  error
}

func (e *promotionRefusal) Error() string {
	done := "nothing"
	if len(e.restored) > 0 {
		done = strings.Join(e.restored, ", ")
	}
	var made []string
	if e.recorded {
		made = append(made, "the install marker's record of the store change")
	}
	if e.sealed {
		made = append(made, "the player seal's completion")
	}
	also := ""
	if len(made) > 0 {
		also = "; made before it: " + strings.Join(made, " and ")
	}
	what, stays := "the database in place could not be settled before the snapshot's replaced it", "the database in place stays where it is"
	var step *promotionStep
	if errors.As(e.err, &step) {
		what = step.what
		if errors.Is(e.err, manifest.ErrSettleDamaged) {
			stays = "the damaged database is in place, with its sidecars removed"
		}
	} else if errors.Is(e.err, manifest.ErrSidecarNotRemoved) {
		what = "a sidecar of the database in place could not be removed"
	}
	return fmt.Sprintf("restore %s: %s, so the snapshot's database was not renamed in and %s: "+
		"%v; restored before it: %s%s; not restored: %s", ManifestDBFileName, what, stays, e.err, done, also, strings.Join(e.unrestored, ", "))
}

// Unwrap is the refusal's cause.
func (e *promotionRefusal) Unwrap() error { return e.err }

// sealSyncFailed is a restore's error (err) once the player seal's completion
// was written and its directory barrier failed (sync): it says so beside err,
// with the barrier's error, and Unwrap keeps both, err first.
type sealSyncFailed struct{ err, sync error }

func (e *sealSyncFailed) Error() string {
	var why error = e.sync
	if pe := (*fs.PathError)(nil); errors.As(e.sync, &pe) {
		why = pe
	}
	return fmt.Sprintf("%v; the player seal's completion was written, and its directory barrier failed: %v", e.err, why)
}

// Unwrap is err, then the barrier's error.
func (e *sealSyncFailed) Unwrap() []error { return []error{e.err, e.sync} }
