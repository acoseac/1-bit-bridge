package packaging

import (
	"errors"
	"os"
)

// Windows can hold the bridge twice over: as a service, and as the
// Startup-folder launcher. What says which of them is there, and what removes
// them, is decided in this file, which builds on every host and is handed
// Windows's own calls, so that a test on any host runs each decision (backlog
// B1831).

// errServiceNotTold is windowsKind's error for a check that could not tell
// whether the service is registered, and gave no error of its own.
var errServiceNotTold = errors.New("the check did not say whether the bridge's Windows service is registered")

// windowsInstalledKind is installedKindForOS on Windows, over the service
// manager, the launcher's path and the stat given. It asks what the install
// check asks, with the check's rights, which a standard user holds.
func windowsInstalledKind(sm serviceManager, launcher func() (string, error), stat func(string) (os.FileInfo, error)) (ServiceKind, error) {
	return windowsKind(checkWindowsInstall(sm, launcher, stat))
}

// windowsKind reads inst as a kind: the service where it is registered,
// whatever was found of the launcher, else the launcher where it is there.
// What the check could not tell is an error, never an absence.
func windowsKind(inst WindowsInstall) (ServiceKind, error) {
	switch {
	case inst.Service == ServiceRegistered:
		return KindWindowsSCM, nil
	case inst.ServiceErr != nil:
		return KindNone, inst.ServiceErr
	case inst.Service != ServiceNotRegistered:
		return KindNone, errServiceNotTold
	case inst.Startup:
		return KindWindowsStartup, nil
	}
	return KindNone, inst.StartupErr
}

// uninstallWindows removes the service, where it is the kind found, and then
// the launcher, whatever the kind: an install of the service over a launcher
// leaves both behind. The service goes first, so that it does not start a
// program its operator is still removing. It answers the launcher's path and
// both errors, so that a launcher that went does not hide a service that
// stayed.
func uninstallWindows(kind ServiceKind, removeService func() error, removeLauncher func() (string, error)) (string, error) {
	var serviceErr error
	if kind == KindWindowsSCM {
		serviceErr = removeService()
	}
	path, launcherErr := removeLauncher()
	return path, errors.Join(serviceErr, launcherErr)
}

// serviceRemoval is the steps that remove the bridge's Windows service, as
// Windows makes them (UninstallWindowsService) or a test's stand-in does.
type serviceRemoval struct {
	// open opens the service; missing says that there is none.
	open func() (missing bool, err error)
	// stop stops it, and waits until it has stopped.
	stop func() error
	// delete asks for its deletion, which comes once it has stopped and every
	// handle to it is closed. marked is delete's error for a service whose
	// deletion was asked for before.
	delete func() error
	marked error
	// closeHandle closes the handle open opened.
	closeHandle func()
	// waitGone waits until there is no such service.
	waitGone func() error
}

// removeWindowsService takes r's steps in their order, and answers nil only
// where there was no service or there is none any longer. A step that fails is
// the answer and ends the removal, a refused open included, but for a deletion
// asked for before, which is waited for as this one is. The handle is closed
// once, before the wait: until then it holds the deletion up itself.
func removeWindowsService(r serviceRemoval) error {
	if missing, err := r.open(); missing || err != nil {
		return err
	}
	if err := r.stop(); err != nil {
		r.closeHandle()
		return err
	}
	err := r.delete()
	r.closeHandle()
	if err != nil && !errors.Is(err, r.marked) {
		return err
	}
	return r.waitGone()
}
