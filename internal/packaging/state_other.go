//go:build !windows

package packaging

import (
	"os"
	"path/filepath"
	"runtime"
)

// installedKindForOS probes filesystem locations under the current
// user's home for a launchd plist (darwin) or systemd unit (linux).
// User-level paths are checked first because they're the supported
// install location. The system-level path is checked only as a
// fallback for accidental sudo installs — the menu surfaces these
// kinds so the operator notices and can move the install back to
// user context. A location that cannot be checked is an error, never
// an absence (installedUnitKind).
func installedKindForOS() (ServiceKind, error) {
	switch runtime.GOOS {
	case "darwin":
		return installedUnitKind(os.Stat, launchdPlistPath, KindLaunchdUser,
			filepath.Join("/Library", "LaunchDaemons", ServiceLabel+".plist"), KindLaunchdSystem)
	case "linux":
		return installedUnitKind(os.Stat, systemdUnitPath, KindSystemdUser,
			filepath.Join("/etc", "systemd", "system", ServiceLabel+".service"), KindSystemdSystem)
	}
	return KindNone, nil
}

// IsAdmin is the Windows-only elevation probe; on POSIX it returns
// true so callers that gate UX on admin rights don't need build-tagged
// dispatch — the gate is irrelevant when the relevant install paths
// are user-context (launchd user agent, systemd --user).
func IsAdmin() bool { return true }

// IsRoot reports whether the current process is running with euid 0.
// Used to warn against `sudo bridge` on POSIX, where running as root
// resolves $HOME to /root and silently breaks the bridge config dir
// resolution at next user-context launch.
func IsRoot() bool { return os.Geteuid() == 0 }
