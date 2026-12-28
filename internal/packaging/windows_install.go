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

// The access mgr.Connect and Mgr.OpenService ask for, by Windows's values.
const (
	allManagerAccess uint32 = 0xF003F // SC_MANAGER_ALL_ACCESS
	allServiceAccess uint32 = 0xF01FF // SERVICE_ALL_ACCESS
)

// windowsInstalledKind is installedKindForOS on Windows, over the service
// manager, the launcher's path and the stat given.
func windowsInstalledKind(sm serviceManager, launcher func() (string, error), stat func(string) (os.FileInfo, error)) (ServiceKind, error) {
	var inst WindowsInstall
	manager, err := sm.connect(allManagerAccess)
	if err == nil {
		service, openErr := sm.open(manager, ServiceLabel, allServiceAccess)
		if openErr == nil {
			sm.release(service)
			inst.Service = ServiceRegistered
		}
		sm.release(manager)
	} else if !errors.Is(err, os.ErrPermission) {
		return KindNone, err
	}
	if path, err := launcher(); err == nil {
		_, err = stat(path)
		inst.Startup = err == nil
	}
	return windowsKind(inst)
}

// windowsKind reads inst as a kind: the service where it is registered, else
// the launcher where it is there.
func windowsKind(inst WindowsInstall) (ServiceKind, error) {
	switch {
	case inst.Service == ServiceRegistered:
		return KindWindowsSCM, nil
	case inst.Startup:
		return KindWindowsStartup, nil
	}
	return KindNone, nil
}

// uninstallWindows removes the service, then the launcher, and answers the
// launcher's path and both errors.
func uninstallWindows(_ ServiceKind, removeService func() error, removeLauncher func() (string, error)) (string, error) {
	serviceErr := removeService()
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

// removeWindowsService takes r's steps in their order.
func removeWindowsService(r serviceRemoval) error {
	if missing, err := r.open(); missing || err != nil {
		return nil
	}
	defer r.closeHandle()
	if err := r.stop(); err != nil {
		return err
	}
	return r.delete()
}
