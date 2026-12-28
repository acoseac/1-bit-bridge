package packaging

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/acoseac/1-bit-bridge/internal/logging"
)

var logger = logging.Component("packaging")

// ServiceKind identifies which service-manager artifact is installed
// for the bridge on the current host. The user/system split matters
// because the install paths differ — a user agent lives under the
// user's home dir and runs at logon, a system daemon lives under
// shared OS dirs and runs at boot under root / LocalSystem.
type ServiceKind int

const (
	// KindNone — no service-manager artifact found.
	KindNone ServiceKind = iota
	// KindLaunchdUser — ~/Library/LaunchAgents/<label>.plist.
	// The supported macOS install path; runs at logon as the user.
	KindLaunchdUser
	// KindLaunchdSystem — /Library/LaunchDaemons/<label>.plist.
	// Rare and only present from a sudo install, which the menu
	// warns against because the bridge config dir lives under
	// the user's home and won't resolve correctly under root.
	KindLaunchdSystem
	// KindSystemdUser — ~/.config/systemd/user/<label>.service.
	// The supported Linux install path.
	KindSystemdUser
	// KindSystemdSystem — /etc/systemd/system/<label>.service.
	// Rare and operator-installed; same caveat as KindLaunchdSystem.
	KindSystemdSystem
	// KindWindowsSCM — registered with Windows SCM.
	// Requires admin to install/uninstall; survives logout.
	KindWindowsSCM
	// KindWindowsStartup — Startup-folder .cmd launcher.
	// User-context install; runs at logon while user is logged in.
	KindWindowsStartup
)

// Description returns a short, human-readable label for the service
// kind, suitable for a CLI status line. Distinct strings per kind
// so a UI never collapses two install kinds into the same display.
func (k ServiceKind) Description() string {
	switch k {
	case KindLaunchdUser:
		return "auto-start (macOS LaunchAgent)"
	case KindLaunchdSystem:
		return "background service (macOS LaunchDaemon)"
	case KindSystemdUser:
		return "auto-start (Linux systemd --user)"
	case KindSystemdSystem:
		return "background service (Linux systemd system)"
	case KindWindowsSCM:
		return "background service (SCM)"
	case KindWindowsStartup:
		return "auto-start (Startup folder)"
	default:
		return "not installed"
	}
}

// InstalledKind reports which service-manager artifact (if any) is
// installed on the current host: file-existence probes on darwin/linux,
// SCM-then-Startup probe on windows. It asks nothing a standard user may
// not ask. Returns KindNone with nil error when nothing is found — a
// genuine "no service" state is not an error.
//
// KindNone with an error is "could not tell", and a service may be there:
// $HOME unresolvable, a unit file or a launcher whose stat fails for any
// reason but its absence, an SCM or a service that refuses or does not
// answer. A caller that changes or removes something reads the error
// before the kind (B1831: a refusal was read as no service, and the menu
// offered to delete the settings of one that was still registered).
//
// On Windows both artifacts can coexist on the same machine across
// reinstalls; SCM wins precedence in this report.
func InstalledKind() (ServiceKind, error) {
	return installedKindProbe()
}

// installedKindProbe is installedKindForOS, which reads this host: a seam, so
// that a test drives what Stop, Start, Restart and Uninstall do with an answer
// this host does not give. Production code MUST NOT mutate it.
var installedKindProbe = installedKindForOS

// installedUnitKind is installedKindForOS where a service manager reads unit
// files, launchd's plists or systemd's units: user where the file at userPath
// is there, else system where the one at systemPath is. Only a file that does
// not exist is not there: the first that cannot be checked is the answer, as
// an error, since it could be the install.
func installedUnitKind(stat func(string) (os.FileInfo, error), userPath func() (string, error), user ServiceKind, systemPath string, system ServiceKind) (ServiceKind, error) {
	path, err := userPath()
	if err != nil {
		return KindNone, err
	}
	for _, unit := range []struct {
		path string
		kind ServiceKind
	}{{path, user}, {systemPath, system}} {
		if _, err := stat(unit.path); err == nil {
			return unit.kind, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return KindNone, err
		}
	}
	return KindNone, nil
}

// IsInstalled is a convenience wrapper around InstalledKind. Returns
// true when any non-None kind is detected; swallows the error so
// callers that only need the boolean can stay terse. False is therefore
// "not installed, or could not tell": ask InstalledKind before changing or
// removing anything on the strength of it.
func IsInstalled() bool {
	k, _ := InstalledKind()
	return k != KindNone
}

// IsInitialized reports whether bridge.yaml exists at the platform-default
// config path. Returns the resolved config-file path either way so the
// caller can re-use it (e.g. as the --config arg for a manual launch).
func IsInitialized() (cfgPath string, ok bool) {
	dir, err := DefaultConfigDir()
	if err != nil {
		return "", false
	}
	cfgPath = filepath.Join(dir, "bridge.yaml")
	return cfgPath, configFileExists(cfgPath)
}

// configFileExists reports whether cfgPath exists. A stat error that is
// NOT "does not exist" (permission, unreadable parent dir) is logged as a
// breadcrumb and still reported as not-present: the launcher's
// (string, bool) contract is unchanged, but the operator gets a hint
// instead of the silent "looks uninitialized" the bare `err != nil` check
// used to produce — which would have the launcher offer to re-init over a
// config it simply couldn't read.
func configFileExists(cfgPath string) bool {
	if _, err := os.Stat(cfgPath); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			logger.Warn("cannot stat config file", "path", cfgPath, "err", err)
		}
		return false
	}
	return true
}
