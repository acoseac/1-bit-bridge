//go:build windows

package packaging

import (
	"os"
	"sync"

	"golang.org/x/sys/windows/svc/mgr"
)

// installedKindForOS probes the Windows install state with the install
// check's question (CheckWindowsInstall), which a standard user may ask. A
// registered service is KindWindowsSCM regardless of whether the Startup
// shortcut also exists (re-installs can leave both behind; SCM wins), and
// only where the service manager says there is none does the shortcut's
// file decide. A service manager or a service that refuses, or does not
// answer, is an error. Until B1831 the probe asked for all access, which
// only an elevated administrator is granted, and took the refusal for no
// service.
func installedKindForOS() (ServiceKind, error) {
	return windowsInstalledKind(hostServiceManager, windowsStartupShortcutPath, os.Stat)
}

// adminProbe holds the cached result of IsAdmin's filesystem probe.
// The probe opens a privileged device handle which is cheap but not
// free, and the menu redraws the launch frame several times per
// session — once-and-cache is the right tradeoff. Elevation does
// not change inside a single process lifetime.
var adminProbe struct {
	once sync.Once
	is   bool
}

// IsAdmin probes whether the current process is running with admin
// rights. Stdlib-only — no golang.org/x/sys/windows token APIs:
//
//  1. os.Open(`\\.\PHYSICALDRIVE0`) — opening a physical-drive
//     device handle requires SeBackupPrivilege which is granted
//     only to admins by default. Succeeds → admin.
//  2. Fallback to PHYSICALDRIVE1 in case drive-0 isn't present
//     (rare, e.g. some hypervisor / Windows Sandbox configurations
//     where the bare drive enumerator differs).
//  3. Final fallback: try mgr.Connect() with full read/write
//     access — same access-denied semantics as the SCM probe in
//     service_windows.go. Connect succeeds only as admin.
//
// If every probe returns "not exist", report false conservatively.
// Worst case: a real admin in a stripped environment sees the
// "(Requires Administrator)" hint anyway and the actual install
// proceeds successfully when they pick the option.
func IsAdmin() bool {
	adminProbe.once.Do(func() {
		if h, err := os.Open(`\\.\PHYSICALDRIVE0`); err == nil {
			h.Close()
			adminProbe.is = true
			return
		}
		if h, err := os.Open(`\\.\PHYSICALDRIVE1`); err == nil {
			h.Close()
			adminProbe.is = true
			return
		}
		if m, err := mgr.Connect(); err == nil {
			m.Disconnect()
			adminProbe.is = true
			return
		}
		adminProbe.is = false
	})
	return adminProbe.is
}

// IsRoot is the POSIX-only euid==0 probe; on Windows it returns
// false. The Windows analogue is IsAdmin (UAC elevation), which has
// different semantics than POSIX root — keep them as distinct
// concepts so callers don't conflate the gates.
func IsRoot() bool { return false }
