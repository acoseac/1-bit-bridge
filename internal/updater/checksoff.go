package updater

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// The console's save that turns update checks off (backlog B761's round 3).
//
// `bridge update`, another process, reads the switch from the settings file
// at its install's decision under the install marker's lock (its
// InstallOptions.RereadSwitch, in decideUnderLock) and commits right after,
// and serve's off transition (ChecksSwitched) does not reach that process: an
// off the console saved between the read and the commit was installed past
// (Codex on #1446's second round). So the console's save of an off holds the
// install marker's lock while it decides and writes (LockForChecksOff): it
// lands before an install's decision, which then reads it and refuses, or
// after the install's swap, never between the two.
//
// The order of the locks such a save takes, which every path that holds more
// than one of them keeps:
//
//  1. the install marker's lock (update-state.lock, LockState), which an
//     install holds from just before its decision to after its swap
//     (lockMarkerForUpdate), and an off-save from before its decision whether
//     the off may be saved (ChecksOffRefused) to after the updater is told.
//     A save that turns cloudCopy.enabled on holds it too, from before it
//     reads the marker to after it is published (backlog B2023,
//     cloudCopyOnSave in cmd/bridge), and one that does both holds it once;
//  2. the config holder's lock (config.RuntimeConfig's mutex, and the turn of
//     bridge.yaml's own file lock that the holder's save takes), taken inside
//     the first through RuntimeConfig.UpdateChecked, and never the other way:
//     the marker lock is never asked for inside UpdateChecked's callback,
//     which runs with the holder's lock held;
//  3. the switch's in-process gate (Updater.gateMu), which ChecksSwitched
//     takes once the save is published, and an install's commit takes with
//     the marker lock held (decideUnderLock): the same order.
//
// Nothing in-process is held while the marker lock is waited for: the console
// takes it before its own lock (admin's Server.mu), which it holds across the
// holder's save and the updater's notice, and an install takes it only after
// its download, holding none of the others. The marker lock is a kernel lock
// on an open file (flock, LockFileEx), so two takers in one process exclude
// each other as two processes do, and a path that took it once waits on
// itself if it asks again: decideUnderLock runs under the install's hold, and
// never asks for it.

// ErrChecksOffLocked is what a *ChecksOffLockError matches: the install
// marker's lock could not be held for a save that turns update checks off,
// and nothing was saved.
var ErrChecksOffLocked = errors.New("the install marker's lock cannot be held for a save that turns update checks off")

// ChecksOffLockError is LockForChecksOff's refusal: the lock's own answer
// (a *StateLockError), in words that name no path.
type ChecksOffLockError struct {
	cause error
}

func (e *ChecksOffLockError) Error() string {
	var behind *installBehindError
	if errors.As(e.cause, &behind) {
		return fmt.Sprintf("update checks were not turned off: an install of %s by another process holds the install "+
			"marker's lock and is replacing the bridge's binary, which can stop this service and this save with it, so "+
			"nothing was saved; once the bridge answers, turn the checks off again if they are on", behind.target)
	}
	if errors.Is(e.cause, ErrStateLockHeld) {
		return fmt.Sprintf("update checks were not turned off: %s (an install of another version, a start's housekeeping or a "+
			"store's migration), and the off waits for it so that an install cannot read the checks on and then install; "+
			"nothing was saved: save it again once that is done", e.cause)
	}
	return fmt.Sprintf("update checks were not turned off: %s, which keeps an install from reading the checks on "+
		"and then installing; nothing was saved", e.cause)
}

// Is makes a *ChecksOffLockError match ErrChecksOffLocked.
func (e *ChecksOffLockError) Is(target error) bool { return target == ErrChecksOffLocked }

func (e *ChecksOffLockError) Unwrap() error { return e.cause }

// ErrChecksOffBehindAnInstall is what the cause of a *ChecksOffLockError
// matches where the off was refused at once behind another process's install
// on the bridge's Windows service (ChecksOffWait, backlog B831).
var ErrChecksOffBehindAnInstall = errors.New("another process's install holds the install marker's lock, and its swap can stop this service")

// ChecksOffWait is what an off-save's wait for the install marker's lock asks
// while another open holds it, at its first answer and at every retry
// (LockForChecksOff, backlog B831): whether that hold is another process's
// install, whose swap stops the bridge's Windows service and the save with it.
// The zero value waits as every taker of the lock does.
type ChecksOffWait struct {
	// Service says this process is the bridge's Windows service, which another
	// process's swap stops through the SCM before it moves the binary
	// (swap_windows.go's stopServiceIfRunning).
	Service bool
	// Current is the running version.
	Current string
	// Updater is this process's own: an install marker it armed (Armed) is
	// never another process's install.
	Updater *Updater

	// read stands in for the marker's read without the lock in a test; nil in
	// production (markerAsSeen).
	read func(dataDir string) State
}

// anotherInstall is the cause an off's wait for the install marker's lock in
// dataDir is refused with at a held answer, nil to wait on (backlog B831):
// an *installBehindError where this process is the bridge's Windows service
// and the marker, read without the lock, is an install armed for a version
// other than the running one that this process's updater did not arm. A
// marker that is not there, does not parse or cannot be read is no install.
func (w ChecksOffWait) anotherInstall(dataDir string) error {
	if !w.Service {
		return nil
	}
	read := w.read
	if read == nil {
		read = markerAsSeen
	}
	st := read(dataDir)
	if st.Status != "installing" || st.TargetVersion == "" || SameVersion(st.TargetVersion, w.Current) || w.Updater.Armed(st) {
		return nil
	}
	return &installBehindError{target: st.TargetVersion}
}

// installBehindError is the cause of an off's *ChecksOffLockError behind
// another process's install of target on the bridge's Windows service
// (ChecksOffWait), matching ErrChecksOffBehindAnInstall.
type installBehindError struct {
	target string
}

func (e *installBehindError) Error() string {
	return fmt.Sprintf("an install of %s by another process holds the install marker's lock", e.target)
}

// Is makes an *installBehindError match ErrChecksOffBehindAnInstall.
func (e *installBehindError) Is(target error) bool { return target == ErrChecksOffBehindAnInstall }

// LockForChecksOff takes the install marker's lock in dataDir for a save of
// the settings that turns update checks off, first of the locks it takes
// (the order above), and answers the hold, which its caller lets go once the
// save is published and the updater told. A save that turns cloudCopy.enabled
// on takes it the same way (backlog B2023) and says what refused it in words
// of its own.
//
// It waits as every taker of the lock does, LockState's wait (30 s), which an
// install's hold fits inside: its marker read, its marker writes and its
// swap, which first waits up to scmStopWait for the SCM to stop the bridge's
// Windows service where it stops one (swap_windows.go's stopServiceIfRunning;
// TestAnSCMStopFitsInsideTheMarkersLockWait holds it to half the wait), and
// then for another process's hold on its files within its schedules (backlog
// B898; TestEveryProtectedOperationFitsInsideTheMarkersLockWait). A swap
// that stops nothing (a Startup-folder install's, or one run without the
// rights to stop the service) leaves the save to take the lock once the swap
// is done. A stop of serve ends the wait as it ends every request of the
// console's, which take serve's context, and a save it ends saves nothing.
//
// On the bridge's Windows service that stop is the install's own: its swap
// stops the service through the SCM before it moves the binary, and a save
// waiting for the lock would end with serve. So there (w.Service) an off
// whose wait finds the lock held, at the first answer and at every retry,
// never once it is taken, is refused at once where the install marker, read
// without the lock (markerAsSeen), is an install armed for a version other
// than w.Current that w.Updater did not arm (ChecksOffWait.anotherInstall,
// backlog B831): a *ChecksOffLockError whose cause matches
// ErrChecksOffBehindAnInstall, in words that name the install's target and
// say to turn the checks off again once the bridge answers. A stop observed
// before that refusal is decided, or while it is, keeps ctx's error
// (lockStateWhileHeld). Whether the swap will reach the SCM cannot be told
// from here: one run without the rights to stop the service stops nothing,
// and the off it refused would have been saved after it. Every other wait,
// the zero ChecksOffWait's among them, is the one above.
//
// On a filesystem that keeps no locks it answers a hold that is not held,
// and no error: the save goes on, since no install commits on such a
// filesystem (lockMarkerForUpdate refuses it there) and no crash rollback
// acts on one either, so nothing is left to keep apart. A holder past the
// wait, every try answering ENOLCK and any other failure of the lock are a
// *ChecksOffLockError, and a stop in the wait is ctx's error: either way
// nothing may be saved. A taker whose ctx ended once the lock is taken lets
// it go and answers ctx's error.
func LockForChecksOff(ctx context.Context, dataDir string, w ChecksOffWait) (*StateLock, error) {
	lock, err := lockStateWhileHeld(ctx, dataDir, func() error { return w.anotherInstall(dataDir) })
	if err != nil {
		var refused *StateLockError
		var behind *installBehindError
		if errors.As(err, &refused) || errors.As(err, &behind) {
			return nil, &ChecksOffLockError{cause: err}
		}
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		lock.Release()
		return nil, err
	}
	return lock, nil
}

// ChecksOffWithin bounds the backup's checks an off-save's decision runs
// (ChecksOffRefused) together, with the install marker's lock held: a release
// binary answers its version and its settings check in milliseconds, and the
// bound is a third of LockState's wait, so an install that waits for the
// lock behind the decision still takes it.
const ChecksOffWithin = 10 * time.Second

// ChecksOffSave is what an off-save's decision (ChecksOffRefused) asks of the
// running bridge.
type ChecksOffSave struct {
	// DataDir holds the install marker.
	DataDir string
	// BinaryPath is the binary serve runs as, beside which the crash
	// rollback's backup stands (BinaryPath+".bak").
	BinaryPath string
	// ConfigPath is the settings file the save writes, as its name is
	// written: the backup's settings check reads it, and a copy of it with
	// the key written off beside it.
	ConfigPath string
	// Current is the running version, version.ServerVersion.
	Current string
	// Within bounds the backup's checks together; 0 is ChecksOffWithin.
	Within time.Duration

	// check and probe stand in for CheckConfig and ProbeVersionWithin in a
	// test; nil in production.
	check func(ctx context.Context, backup, configPath string) ConfigCheck
	probe func(ctx context.Context, backup string, within time.Duration) (string, error)
}

// ErrChecksOffKeepsTheBackup is what a *ChecksOffRefusal matches.
var ErrChecksOffKeepsTheBackup = errors.New("an off saved now would keep a crash rollback from putting the backup back")

// ChecksOffRefusal is ChecksOffRefused's refusal of an off: the install of
// Target is on probation, and its backup, of Previous, refuses settings that
// write update.checkEnabled.
type ChecksOffRefusal struct {
	Target, Previous string
}

func (e *ChecksOffRefusal) Error() string {
	return fmt.Sprintf("update checks were not turned off: %s is on probation since its install, and its backup, %s, "+
		"refuses settings that write update.checkEnabled, so an off saved now would keep a crash rollback from putting %s "+
		"back if %s keeps failing to start. Turn the checks off once %s is confirmed (a start of it answered as ready and "+
		"stayed up for %s), or now without writing the key: set BRIDGE_UPDATE_CHECK_ENABLED=false in the service's "+
		"environment and restart the service (%s does not read that variable, so it checks for updates again after a "+
		"rollback); nothing was saved", e.Target, e.Previous, e.Previous, e.Target, e.Target, ProbationWindow, e.Previous)
}

// Is makes a *ChecksOffRefusal match ErrChecksOffKeepsTheBackup.
func (e *ChecksOffRefusal) Is(target error) bool { return target == ErrChecksOffKeepsTheBackup }

// ErrChecksOffUnchecked is what a *ChecksOffUncheckedError matches.
var ErrChecksOffUnchecked = errors.New("whether an off saved now would keep a crash rollback from putting the backup back could not be told")

// ChecksOffUncheckedError is ChecksOffRefused's refusal, failing closed, of an
// off whose backup did not answer what the decision asks it, or could not be
// looked up (backlog B898FU's round 2): Detail says what failed, for the
// bridge's log alone, and may name the bridge's own files; Unwrap keeps a
// lookup's failure for code.
type ChecksOffUncheckedError struct {
	Target, Previous string
	Detail           string
	err              error
}

func (e *ChecksOffUncheckedError) Error() string {
	return fmt.Sprintf("update checks were not turned off: %s is on probation since its install, and its backup, %s, did not "+
		"answer whether it takes settings that write update.checkEnabled, so whether an off saved now would keep a crash "+
		"rollback from putting it back cannot be told; nothing was saved. Try again, or turn the checks off without writing "+
		"the key: set BRIDGE_UPDATE_CHECK_ENABLED=false in the service's environment and restart the service",
		e.Target, e.Previous)
}

// Is makes a *ChecksOffUncheckedError match ErrChecksOffUnchecked.
func (e *ChecksOffUncheckedError) Is(target error) bool { return target == ErrChecksOffUnchecked }

// Unwrap is the lookup's failure where the backup could not be looked up, nil
// for a check that did not answer.
func (e *ChecksOffUncheckedError) Unwrap() error { return e.err }

// ChecksOffMarkerError is ChecksOffRefused's refusal, failing closed, of an
// off over an install marker it could not read while a backup stands beside
// the binary, or its lookup fails (backlog B761's rounds 4 and 5): what the
// boot's crash rollback would do with that backup cannot be told from a
// marker that was not read, so its words name no version, no backup and no
// path, and give the one way to turn the checks off without writing the key.
// With no backup there the off is saved (ChecksOffRefused). Detail is the
// read's error without its path, and the lookup's where it failed, for the
// bridge's log alone (an install marker's read error names no path in a
// refusal or a log line, B613's round 5), and Unwrap keeps the errors for
// code. It matches ErrChecksOffUnchecked.
type ChecksOffMarkerError struct {
	Detail string
	err    error
}

func (e *ChecksOffMarkerError) Error() string {
	return "update checks were not turned off: the install marker could not be read, so whether an off saved now " +
		"would keep a crash rollback from putting a backup back cannot be told; nothing was saved. To turn the checks " +
		"off without writing update.checkEnabled, set BRIDGE_UPDATE_CHECK_ENABLED=false in the service's environment " +
		"and restart the service"
}

// Is makes a *ChecksOffMarkerError match ErrChecksOffUnchecked.
func (e *ChecksOffMarkerError) Is(target error) bool { return target == ErrChecksOffUnchecked }

func (e *ChecksOffMarkerError) Unwrap() error { return e.err }

// ChecksOffRefused decides whether an off of update checks may be saved now,
// under the install marker's lock its caller holds (LockForChecksOff), and
// answers nil where it may (backlog B761's round 3, the Claude review's Medium
// on #1446). The console's off writes update.checkEnabled: false, and a
// release from before the switch refuses settings that write that key (its
// loader's KnownFields decode), so the crash rollback's settings check of such
// a backup refuses, and a bridge whose new version keeps crashing would go on
// with it.
//
// It asks what the boot asks before its crash rollback acts, in its order
// (cmd/bridge's recoverCrashedInstall): the marker, read under the lock, at the
// crash rollback's own checks at their limit (CrashRollbackAtLimit: an install
// of Current armed, swapped, over another version, no migration of the store
// begun, no other version recorded over the data dir), whatever its count;
// then a regular file at BinaryPath+".bak", the backup it would put back
// (backupAt). Where either rules the crash rollback out, the save takes
// nothing from it, and is no refusal; a lookup of the backup that fails
// otherwise than finding nothing there refuses the off, failing closed
// (*ChecksOffUncheckedError; backlog B898FU's round 2: until then it read as
// no backup here). Otherwise it asks the backup as the crash rollback asks it
// (CheckConfig: its own `serve --validate-config`), first of the settings as
// the file holds them with update.checkEnabled written false
// (config.WithUpdateChecksOff, in a copy beside the settings file, so that
// relative paths read as they do there, removed after): one that takes them,
// or that predates the check (which the crash rollback refuses whatever the
// settings), takes nothing from the rollback. One that refuses them is then
// asked its version (ProbeVersionWithin) and the settings as they are: of
// PreviousVersion and taking them, so that the key the save writes is what
// it refuses, the off is refused (*ChecksOffRefusal); of another version, or
// refusing the settings already, the crash rollback refuses it whatever the
// off, and the off is saved.
//
// The checks run within s.Within together, ChecksOffWithin by default. One
// that does not answer within it, fails, or cannot be asked (the copy cannot
// be written), refuses the off, failing closed (*ChecksOffUncheckedError); a
// stop of ctx is ctx's error.
//
// The marker is read as every start reads it, through LoadState, which
// answers a marker that is not there, and one that does not parse (with its
// Warn), as no install: a zero State and no error. The boot does the same with
// both: its crash rollback (cmd/bridge's recoverCrashedInstall) finds no
// install armed in either, and its admission (AdmitBoot) records nothing over
// them, so no crash rollback acts on either, and the off is saved. Any other
// failure to read the marker (a permission, EIO, EMFILE, a directory in its
// place) refuses the off, failing closed (*ChecksOffMarkerError, backlog
// B761's round 4), where a backup stands beside BinaryPath or its lookup fails
// otherwise than finding nothing there (backupAt). A start that cannot read
// the marker either does nothing with it but remove it (recoverCrashedInstall
// leaves it to its admission, which removes it, durably), but this serve
// cannot tell whether the start that reads it next fails too: an error that
// does not last (EMFILE on a busy serve, EIO) passes, and a start run as
// another user, root among them, reads what this one may not, and its crash
// rollback may then act on an install the off kept from its backup. Where no
// backup stands there (nothing at its path, an entry that is no regular file,
// a binary path that names none, as backupAt reads one), the off is saved
// over such a marker too (round 5, the Claude review's Low): no crash rollback
// puts back a backup that is not there, and a backup appears only through a
// later install, which waits for this decision's hold of the install marker's
// lock, writes a fresh marker of its own and backs up the bridge installed
// then, a release with the switch that takes the key.
func ChecksOffRefused(ctx context.Context, s ChecksOffSave) error {
	st, err := LoadState(s.DataDir)
	if err != nil {
		there, lookErr := backupAt(s.BinaryPath)
		if !there && lookErr == nil {
			return nil
		}
		detail := fsutil.ErrorWithoutPath(err)
		if lookErr != nil {
			detail += "; the backup could not be looked up: " + fsutil.ErrorWithoutPath(lookErr)
		}
		return &ChecksOffMarkerError{Detail: detail, err: errors.Join(err, lookErr)}
	}
	if ok, _ := CrashRollbackAtLimit(st, s.Current); !ok {
		return nil
	}
	// The backup the crash rollback would put back: none there takes nothing
	// from the rollback, and a lookup that fails otherwise than finding nothing
	// there refuses the off, failing closed, as a check that did not answer
	// does (backlog B898FU's round 2): a later start's crash rollback may find
	// a backup this lookup could not.
	there, lookErr := backupAt(s.BinaryPath)
	if lookErr != nil {
		return &ChecksOffUncheckedError{Target: st.TargetVersion, Previous: st.PreviousVersion,
			Detail: "the backup could not be looked up: " + fsutil.ErrorWithoutPath(lookErr), err: lookErr}
	}
	if !there {
		return nil
	}
	within := s.Within
	if within <= 0 {
		within = ChecksOffWithin
	}
	check, probe := s.check, s.probe
	if check == nil {
		check = CheckConfig
	}
	if probe == nil {
		probe = ProbeVersionWithin
	}
	cctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	backup := s.BinaryPath + ".bak"
	unchecked := func(detail string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return &ChecksOffUncheckedError{Target: st.TargetVersion, Previous: st.PreviousVersion, Detail: detail}
	}
	withKey, cleanup, err := checksOffCopy(s.ConfigPath)
	if err != nil {
		return unchecked(err.Error())
	}
	defer cleanup()
	switch v := check(cctx, backup, withKey); v.Verdict {
	case ConfigValid, ConfigCheckUnsupported:
		return nil
	case ConfigCheckFailed:
		return unchecked("the backup's settings check of the off did not answer: " + v.Detail)
	}
	remaining := time.Until(deadlineOf(cctx))
	if remaining <= 0 {
		return unchecked("the backup's checks ran past their bound")
	}
	got, err := probe(cctx, backup, remaining)
	if err != nil {
		return unchecked("the backup did not say its version: " + err.Error())
	}
	if !SameVersion(got, st.PreviousVersion) {
		return nil
	}
	switch v := check(cctx, backup, s.ConfigPath); v.Verdict {
	case ConfigValid:
		return &ChecksOffRefusal{Target: st.TargetVersion, Previous: st.PreviousVersion}
	case ConfigRefused, ConfigCheckUnsupported:
		return nil
	default:
		return unchecked("the backup's settings check of the settings as they are did not answer: " + v.Detail)
	}
}

// deadlineOf is ctx's deadline, which ChecksOffRefused gave it.
func deadlineOf(ctx context.Context) time.Time {
	d, _ := ctx.Deadline()
	return d
}

// checksOffCopy writes, beside the settings file at configPath, a copy of it
// with update.checkEnabled written false (config.WithUpdateChecksOff), for the
// backup's settings check to read: beside it, so that its relative paths read
// against the directory they read against there. cleanup removes it.
func checksOffCopy(configPath string) (path string, cleanup func(), err error) {
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return "", nil, fmt.Errorf("the settings could not be read: %w", err)
	}
	withKey, err := config.WithUpdateChecksOff(raw)
	if err != nil {
		return "", nil, fmt.Errorf("the settings could not be written with the key: %w", err)
	}
	f, err := os.CreateTemp(filepath.Dir(configPath), "."+filepath.Base(configPath)+".checks-off-*")
	if err != nil {
		return "", nil, fmt.Errorf("the copy of the settings could not be made: %w", err)
	}
	cleanup = func() { _ = os.Remove(f.Name()) }
	if _, err := f.Write(withKey); err != nil {
		_ = f.Close()
		cleanup()
		return "", nil, fmt.Errorf("the copy of the settings could not be written: %w", err)
	}
	if err := f.Close(); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("the copy of the settings could not be written: %w", err)
	}
	return f.Name(), cleanup, nil
}
