package packaging

import "errors"

// ErrSystemInstallNeedsRoot is returned by Stop / Restart when the
// detected install is a system-level launchd LaunchDaemon or systemd
// system unit and the current process can't drive it. The menu
// surfaces this as a friendly "Re-launch as root or convert to a
// user-context install" hint rather than calling user-domain
// commands that would silently no-op against the wrong namespace.
var ErrSystemInstallNeedsRoot = errors.New("system-level install detected; re-run as root or convert to a user-context install")

// NeedsRootFor reports whether `kind` is a system-level install this
// process must not drive from a user context.
//
// One predicate, four readers — Stop, Restart, Start and Uninstall. It
// used to be the same two-term condition spelled out in the first three
// and MISSING from the fourth, which is how Uninstall came to no-op on a
// sudo install and report success: the two POSIX uninstallers touch only
// the fixed user-level path and treat a missing file as done.
//
// Exported so the decision is drivable. `installedKindForOS` probes
// absolute system paths (/Library/LaunchDaemons, /etc/systemd/system)
// that a test cannot create without root; a test of this package can
// stand in for the whole probe instead (installedKindProbe).
func NeedsRootFor(kind ServiceKind) bool {
	return kind == KindLaunchdSystem || kind == KindSystemdSystem
}

// Stop asks the service manager to stop the running bridge service
// (launchd / systemd / SCM) but leaves the install in place. A
// follow-up Start (via the OS itself or via Restart below) brings
// it back. No-op when nothing is installed — returns nil so menu
// callers can call this without a prior IsInstalled() check. Where
// InstalledKind could not tell what is installed, its error is the
// answer, here and in Restart and Start: nil would read as done.
//
// On Windows, calling Stop without admin returns the platform's
// access-denied error wrapped — the menu surfaces this as a
// "Re-launch as Administrator" hint rather than a stack trace.
//
// On POSIX, calling Stop against a system-level install returns
// ErrSystemInstallNeedsRoot — see the comment on that sentinel.
func Stop() error {
	kind, err := InstalledKind()
	if err != nil || kind == KindNone {
		return err
	}
	if NeedsRootFor(kind) {
		return ErrSystemInstallNeedsRoot
	}
	return stopForOS(kind)
}

// Restart stops then re-starts the installed service. Implemented
// per platform because the launchd/systemd/SCM APIs differ — the
// dispatcher here just keeps the public surface tidy. Returns nil
// when nothing is installed; same system-install gate as Stop.
func Restart() error {
	kind, err := InstalledKind()
	if err != nil || kind == KindNone {
		return err
	}
	if NeedsRootFor(kind) {
		return ErrSystemInstallNeedsRoot
	}
	return restartForOS(kind)
}

// Start asks the service manager to boot the installed bridge
// service if it isn't already running. No-op when nothing is
// installed (returns nil so menu / CLI callers don't have to gate
// on `IsInstalled()` first). Same system-install + admin gates as
// Stop / Restart.
//
// Distinct from Restart in semantics: Start is idempotent
// "service should be up". Restart unconditionally bounces. The
// CLI surface added in this PR exposes both to operators.
func Start() error {
	kind, err := InstalledKind()
	if err != nil || kind == KindNone {
		return err
	}
	if NeedsRootFor(kind) {
		return ErrSystemInstallNeedsRoot
	}
	return startForOS(kind)
}
