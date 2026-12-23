package backup

import (
	"cmp"
	"context"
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

// promoteDatabase renames the snapshot's database, staged beside target (its
// entry in staged), over target, the database a full restore replaces, right
// after the beforeDatabaseCopy hook, under the restore's exclusive hold of the
// store, and no context stops it. A regular file at target is settled first
// (manifest.SettleForPromotion): an unfinished write its -journal holds is
// undone, and what its -wal holds is written into it; a database SQLite calls
// damaged is left unsettled. Then, on every branch, -wal, -shm and -journal are
// removed, one not there ignored, target's directory is synced where the
// platform can sync one, and the staged copy is renamed in; a damaged database
// is said through warnRestore once it is replaced. A failure is returned, its
// cause kept and the damage said in it, nothing renamed, and nothing but the
// staged copy removed, after it.
//
// Given the data directory's identity (Targets.DataDir and DataDirID), with
// target directly in that directory, the promotion opens the directory before
// the hook, checks that it is the one (heldIs) and makes every step but the
// settle through it, so that a path that leads elsewhere meanwhile takes no step
// to another directory (backlog B1178). The settle goes by path, as SQLite opens
// a database. The path is compared with the held directory right after the hook,
// after the settle and before the rename, and one that leads to another refuses
// (fsutil.ErrDirReplaced). It may also have led elsewhere only while the settle
// ran, so a settle that answered nil is no evidence for the held directory's
// files: they are asked themselves (manifest.SettledIn) before any is removed.
// The staged copy leaves staged, whose copies the restore removes by path: until
// it is renamed in, every return removes it through the held directory. Where
// that directory cannot be opened, or is another one, nothing is removed, and the
// error names the copy. Without the identity every step goes by path.
func promoteDatabase(staged map[string]string, target string, dst Targets, opts RestoreOptions) (err error) {
	tmp, dir := staged[ManifestDBFileName], filepath.Dir(target)
	lstat, remove, syncDir, rename := os.Lstat, os.Remove, atomicwrite.SyncDirectory, atomicwrite.RenameWithRetry
	still := func() error { return nil }
	var root *os.Root // the held data directory, nil where every step goes by path
	if dst.DataDir != "" && dst.DataDirID != nil && directlyIn(target, dst.DataDir) {
		delete(staged, ManifestDBFileName)
		if root, err = fsutil.OpenRoot(dir); err == nil {
			defer func() { _ = root.Close() }()
			err = heldIs(root, dst.DataDirID)
		}
		if err != nil {
			return &promotionStep{dataDirMoved(err), fmt.Errorf("%w; the staged copy of the snapshot's database, %s, stays where it was made", err, filepath.Base(tmp))}
		}
		discard := func() { _ = root.Remove(filepath.Base(tmp)) }
		defer func() { discard() }()
		// Asked again where Windows refuses it for a moment: a look through a
		// root opens the file there, which os.Lstat does not.
		lstat = func(path string) (fi os.FileInfo, err error) {
			err = atomicwrite.ReadWithRetryCtx(context.Background(), func() error { fi, err = root.Lstat(filepath.Base(path)); return err })
			return fi, asByPath("lstat", path, err)
		}
		remove = func(path string) error { return asByPath("remove", path, root.Remove(filepath.Base(path))) }
		syncDir = func(string) error { return atomicwrite.SyncRoot(root) }
		rename = func(from, to string) error {
			if err := atomicwrite.RenameInRootCtx(context.Background(), root, filepath.Base(from), filepath.Base(to)); err != nil {
				return &os.LinkError{Op: "rename", Old: from, New: to, Err: errors.Unwrap(err)}
			}
			discard = func() {} // what has the staged copy's name from here on is another's
			atomicwrite.CommitInRoot(root, filepath.Base(to))
			return nil
		}
		still = func() error { return fsutil.DirStillIs(dir, dst.DataDirID) }
	}
	if opts.beforeDatabaseCopy != nil {
		opts.beforeDatabaseCopy()
	}
	if err := still(); err != nil {
		return &promotionStep{dataDirMoved(err), err}
	}
	if root != nil {
		if fi, err := lstat(tmp); err != nil || !fi.Mode().IsRegular() {
			return &promotionStep{"the staged copy of the snapshot's database could not be found as a regular file", cmp.Or(err, errors.New(filepath.Base(tmp)+" is not a regular file"))}
		}
	}
	// The settle's answer, and once the checks after it have passed, nil or a
	// damaged database's.
	var damaged error
	fi, err := lstat(target)
	if err != nil && !fsutil.NotThere(err) {
		return fmt.Errorf("look at %s before the settle: %w", ManifestDBFileName, err)
	}
	regular := err == nil && fi.Mode().IsRegular()
	if regular {
		damaged = manifest.SettleForPromotion(target)
	}
	// On every branch, and ahead of the settle's own answer, which may be of
	// another directory where this refuses.
	if err := still(); err != nil {
		return &promotionStep{dataDirMoved(err), err}
	}
	if regular && damaged == nil && root != nil {
		damaged = atomicwrite.ReadWithRetryCtx(context.Background(), func() error { return manifest.SettledIn(root, filepath.Base(target)) })
	}
	if damaged != nil && !errors.Is(damaged, manifest.ErrSettleDamaged) {
		return damaged
	}
	fail := func(err error) error {
		if damaged != nil {
			return fmt.Errorf("%w; %w", damaged, err)
		}
		return err
	}
	if opts.removeSidecar != nil {
		remove = opts.removeSidecar
	}
	for _, sidecar := range []string{target + "-wal", target + "-shm", target + "-journal"} {
		if err := remove(sidecar); err != nil && !fsutil.NotThere(err) {
			return fail(fmt.Errorf("%w %s: %w", manifest.ErrSidecarNotRemoved, filepath.Base(sidecar), err))
		}
	}
	if err := syncDir(dir); err != nil && !errors.Is(err, atomicwrite.ErrNoDirectoryBarrier) {
		return fail(&promotionStep{"the directory of the database in place could not be synced once its sidecars were removed", err})
	}
	if err := still(); err != nil {
		return fail(&promotionStep{"the rename over the database in place failed: " + dataDirMoved(err), err})
	}
	if err := rename(tmp, target); err != nil {
		return fail(&promotionStep{"the rename over the database in place failed", err})
	}
	if damaged != nil {
		warnRestore(opts, "restore: "+damaged.Error()+"; they were removed, and the snapshot's database replaced it")
	}
	return nil
}

// directlyIn reports whether target lies directly in dataDir, by filepath.Dir on
// both sides: it ends a share's root (\\host\share) in a separator, Clean in none.
func directlyIn(target, dataDir string) bool {
	return filepath.Dir(target) == filepath.Dir(filepath.Join(dataDir, filepath.Base(target)))
}

// heldIs answers nil where root holds the directory id is of, and
// fsutil.ErrDirReplaced where it holds another. It asks the root itself, by a
// handle opened through it: the path root was opened by may lead elsewhere
// again by now.
func heldIs(root *os.Root, id os.FileInfo) error {
	d, err := root.Open(".")
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	if held, err := d.Stat(); err != nil || !os.SameFile(held, id) {
		return cmp.Or(asByPath("stat", strings.TrimSuffix(d.Name(), "/."), err), fsutil.ErrDirReplaced) // fsutil.OpenRoot's /.
	}
	return nil
}

// asByPath gives err, just made by a step through a root, the operation and the
// path the same step by path names, so that a refusal reads as it does there.
func asByPath(op, path string, err error) error {
	if pe := (*fs.PathError)(nil); errors.As(err, &pe) {
		pe.Op, pe.Path = op, path
	}
	return err
}

// dataDirMoved words the data directory's comparison with the one the restore
// was started on that answered err: its path leads to another directory
// (fsutil.ErrDirReplaced), or could not be looked at.
func dataDirMoved(err error) string {
	if errors.Is(err, fsutil.ErrDirReplaced) {
		return "the data directory's path now leads to another directory"
	}
	return "the data directory's path could not be looked at"
}

// promotionStep is a promotion's failure over the data directory it holds or
// its path, at the staged copy's look, at the directory's sync or at the rename:
// what says which, and its cause, which Error reads as and Unwrap keeps.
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
