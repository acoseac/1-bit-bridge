package packaging

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// What the bridge finds installed and what it removes, decided on every host
// (backlog B1831). No test here reaches a real service, launcher or unit: the
// service manager is scmStandIn, and every folder is the test's own.

// launcherAt answers path, as windowsStartupShortcutPath answers the
// Startup-folder launcher's.
func launcherAt(path string) func() (string, error) {
	return func() (string, error) { return path, nil }
}

// launchersHere are the path of a Startup-folder launcher that is there and of
// one that is not.
func launchersHere(t *testing.T) (there, gone string) {
	t.Helper()
	there = filepath.Join(t.TempDir(), ServiceLabel+".cmd")
	if err := os.WriteFile(there, []byte("@echo off\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return there, filepath.Join(t.TempDir(), ServiceLabel+".cmd")
}

// wantKind fails the test where the kind found is not want, or its error does
// not match wantErr, nil for none.
func wantKind(t *testing.T, got ServiceKind, err error, want ServiceKind, wantErr error) {
	t.Helper()
	if got != want || !errors.Is(err, wantErr) {
		t.Errorf("the kind is %q, error %v; want %q, error %v", got.Description(), err, want.Description(), wantErr)
	}
}

// TestAStandardUserIsToldOfTheService is the path InstalledKind takes on
// Windows, from the rights it asks for to the kind: a standard user, whom
// Windows refuses all access to the service manager, is told of the service an
// administrator installed as the administrator is, and of the launcher where no
// service is registered.
func TestAStandardUserIsToldOfTheService(t *testing.T) {
	there, gone := launchersHere(t)
	for _, who := range []struct {
		name                         string
		managerRights, serviceRights uint32
	}{
		{"a standard user", standardUserManagerRights, standardUserServiceRights},
		{"an elevated administrator", scManagerAllAccess, serviceAllAccess},
	} {
		for _, c := range []struct {
			name       string
			registered bool
			launcher   string
			want       ServiceKind
		}{
			{"the service", true, gone, KindWindowsSCM},
			{"the service and the launcher", true, there, KindWindowsSCM},
			{"the launcher", false, there, KindWindowsStartup},
			{"neither", false, gone, KindNone},
		} {
			t.Run(who.name+"/"+c.name, func(t *testing.T) {
				scm := &scmStandIn{managerRights: who.managerRights, serviceRights: who.serviceRights,
					registered: map[string]bool{ServiceLabel: c.registered}}
				got, err := windowsInstalledKind(scm.manager(), launcherAt(c.launcher), os.Stat)
				wantKind(t, got, err, c.want, nil)
				if scm.open != 0 {
					t.Errorf("%d handles left open", scm.open)
				}
			})
		}
	}
}

// TestAServiceThatCannotBeCheckedIsNotNoService: a service manager or a service
// that refuses even the question, or fails otherwise, and a check that ran
// nothing leave the kind untold, beside a launcher too: never "not installed",
// and never the launcher's kind.
func TestAServiceThatCannotBeCheckedIsNotNoService(t *testing.T) {
	there, gone := launchersHere(t)
	errRPC := errors.New("The RPC server is unavailable.")
	registered := map[string]bool{ServiceLabel: true}
	for _, c := range []struct {
		name string
		scm  scmStandIn
		want error
	}{
		{"the connection refused", scmStandIn{registered: registered}, errAccessDeniedHere},
		{"the manager out of reach", scmStandIn{registered: registered, connectErr: errRPC}, errRPC},
		{"the service's open refused", scmStandIn{registered: registered, managerRights: scManagerAllAccess}, errAccessDeniedHere},
		{"the service's open failed", scmStandIn{registered: registered, managerRights: scManagerAllAccess,
			serviceRights: serviceAllAccess, openErr: errRPC}, errRPC},
	} {
		for beside, launcher := range map[string]string{"a launcher": there, "no launcher": gone} {
			t.Run(c.name+", "+beside, func(t *testing.T) {
				scm := c.scm
				got, err := windowsInstalledKind(scm.manager(), launcherAt(launcher), os.Stat)
				wantKind(t, got, err, KindNone, c.want)
			})
		}
	}
	for name, inst := range map[string]WindowsInstall{
		"a check that ran nothing": {}, "a check that ran nothing, a launcher": {Startup: true},
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := windowsKind(inst); got != KindNone || err == nil {
				t.Errorf("the kind is %q, error %v; want none told, and an error", got.Description(), err)
			}
		})
	}
}

// TestALauncherThatCannotBeCheckedIsNotNoLauncher: only a launcher that does
// not exist is not there. One whose path cannot be made, or whose look fails
// otherwise, leaves the kind untold, unless the service is registered, which
// decides the kind whatever lies beside it.
func TestALauncherThatCannotBeCheckedIsNotNoLauncher(t *testing.T) {
	errNoPath, errRefused := errors.New("%APPDATA% is unset"), errors.New("the look was refused")
	errNetPath := standInForAnUnreachableShare(t)
	for _, c := range []struct {
		name     string
		launcher func() (string, error)
		stat     func(string) (os.FileInfo, error)
		want     error
	}{
		{"its path cannot be made", func() (string, error) { return "", errNoPath }, os.Stat, errNoPath},
		{"its look fails", launcherAt("launcher.cmd"), func(string) (os.FileInfo, error) { return nil, errRefused }, errRefused},
		{"its network folder cannot be reached", launcherAt("launcher.cmd"),
			func(string) (os.FileInfo, error) { return nil, errNetPath }, errNetPath},
	} {
		for _, registered := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, the service registered: %t", c.name, registered), func(t *testing.T) {
				scm := &scmStandIn{managerRights: standardUserManagerRights, serviceRights: standardUserServiceRights,
					registered: map[string]bool{ServiceLabel: registered}}
				got, err := windowsInstalledKind(scm.manager(), c.launcher, c.stat)
				if registered {
					wantKind(t, got, err, KindWindowsSCM, nil)
				} else {
					wantKind(t, got, err, KindNone, c.want)
				}
			})
		}
	}
}

// standInForAnUnreachableShare answers an error as Windows gives one for a
// network path it cannot reach: it matches fs.ErrNotExist, and is no missing
// file (fsutil.NotThere).
func standInForAnUnreachableShare(t *testing.T) error {
	t.Helper()
	netPath := errors.New("The network path was not found.")
	t.Cleanup(fsutil.SetUnreachableForTest(func(err error) bool { return errors.Is(err, netPath) }))
	return fmt.Errorf("stat: %w (%w)", os.ErrNotExist, netPath)
}

// TestALauncherOutOfReachIsNotRemoved: the removal of a launcher that is not
// there succeeds, and one whose network folder cannot be reached fails, so that
// what follows a removal does not take the launcher for gone.
func TestALauncherOutOfReachIsNotRemoved(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	if _, err := uninstallWindowsStartup(); err != nil {
		t.Errorf("no launcher: %v; want nil", err)
	}
	t.Cleanup(fsutil.SetUnreachableForTest(func(error) bool { return true }))
	if _, err := uninstallWindowsStartup(); err == nil {
		t.Error("a launcher whose folder cannot be reached counts as removed")
	}
}

// TestAUnitFileThatCannotBeCheckedIsNotNoUnit: where unit files say what is
// installed, only one that does not exist is not there. A look at the user's or
// at the system's that fails otherwise leaves the kind untold, and so does a
// home directory that is not known.
func TestAUnitFileThatCannotBeCheckedIsNotNoUnit(t *testing.T) {
	errGone := fmt.Errorf("stat: %w", os.ErrNotExist)
	errRefused, errNoHome := errors.New("the look was refused"), errors.New("$HOME is not defined")
	for _, c := range []struct {
		name               string
		home, user, system error // what finding the home and each look answer
		want               ServiceKind
		wantErr            error
	}{
		{"neither", nil, errGone, errGone, KindNone, nil},
		{"the user's", nil, nil, errGone, KindSystemdUser, nil},
		{"the system's", nil, errGone, nil, KindSystemdSystem, nil},
		{"both", nil, nil, nil, KindSystemdUser, nil},
		{"the user's cannot be checked", nil, errRefused, errGone, KindNone, errRefused},
		{"the user's cannot be checked, the system's is there", nil, errRefused, nil, KindNone, errRefused},
		{"the system's cannot be checked", nil, errGone, errRefused, KindNone, errRefused},
		{"no home directory", errNoHome, errGone, errGone, KindNone, errNoHome},
	} {
		t.Run(c.name, func(t *testing.T) {
			looks := map[string]error{"user's": c.user, "system's": c.system}
			got, err := installedUnitKind(func(path string) (os.FileInfo, error) { return nil, looks[path] },
				func() (string, error) { return "user's", c.home }, KindSystemdUser, "system's", KindSystemdSystem)
			wantKind(t, got, err, c.want, c.wantErr)
		})
	}
}

// TestInstalledKindReadsTheUsersUnit runs InstalledKind itself over a home
// directory of the test's own: a unit there is the kind, and a file in the way
// of the folder it lies in is no absence.
func TestInstalledKindReadsTheUsersUnit(t *testing.T) {
	unit, want := systemdUnitPath, KindSystemdUser
	switch runtime.GOOS {
	case "linux":
	case "darwin":
		unit, want = launchdPlistPath, KindLaunchdUser
	default:
		t.Skip("InstalledKind reads no unit file on " + runtime.GOOS)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	path, err := unit()
	if err != nil {
		t.Fatal(err)
	}
	below, err := filepath.Rel(home, path)
	if err != nil {
		t.Fatal(err)
	}
	inTheWay := filepath.Join(home, strings.Split(below, string(filepath.Separator))[0])
	if err := os.WriteFile(inTheWay, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := InstalledKind(); got != KindNone || err == nil {
		t.Errorf("with a file in the way of the unit's folder the kind is %q, error %v; want none told, and an error",
			got.Description(), err)
	}
	if err := os.Remove(inTheWay); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := InstalledKind()
	wantKind(t, got, err, want, nil)
}

// TestEachWindowsKindIsRemovedAsWhatItIs: the service is removed only where it
// is the kind found, the launcher always, since both can be there; and what
// either removal answers is what the uninstall answers.
func TestEachWindowsKindIsRemovedAsWhatItIs(t *testing.T) {
	errService, errLauncher := errors.New("the service stays"), errors.New("the launcher stays")
	for _, c := range []struct {
		name                    string
		kind                    ServiceKind
		serviceErr, launcherErr error
		removals                []string
	}{
		{"the service", KindWindowsSCM, nil, nil, []string{"service", "launcher"}},
		{"the launcher", KindWindowsStartup, nil, nil, []string{"launcher"}},
		{"nothing installed", KindNone, nil, nil, []string{"launcher"}},
		{"the service refused, the launcher removed", KindWindowsSCM, errService, nil, []string{"service", "launcher"}},
		{"the service removed, the launcher refused", KindWindowsSCM, nil, errLauncher, []string{"service", "launcher"}},
		{"both refused", KindWindowsSCM, errService, errLauncher, []string{"service", "launcher"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var removals []string
			path, err := uninstallWindows(c.kind,
				func() error { removals = append(removals, "service"); return c.serviceErr },
				func() (string, error) { removals = append(removals, "launcher"); return "launcher.cmd", c.launcherErr })
			if !slices.Equal(removals, c.removals) {
				t.Errorf("the uninstall removed %q, want %q", removals, c.removals)
			}
			if path != "launcher.cmd" {
				t.Errorf("the uninstall names %q, want the launcher", path)
			}
			for _, part := range []error{c.serviceErr, c.launcherErr} {
				if part != nil && !errors.Is(err, part) {
					t.Errorf("the uninstall answers %v, want %v in it", err, part)
				}
			}
			if c.serviceErr == nil && c.launcherErr == nil && err != nil {
				t.Errorf("the uninstall answers %v, want no error", err)
			}
		})
	}
}

// standInForThisHost has InstalledKind answer kind and err, and Uninstall ask a
// recorder for its removal, for the test. It returns the kinds the recorder was
// asked to remove.
func standInForThisHost(t *testing.T, kind ServiceKind, err error) *[]ServiceKind {
	t.Helper()
	probe, uninstall := installedKindProbe, uninstallOnHost
	t.Cleanup(func() { installedKindProbe, uninstallOnHost = probe, uninstall })
	removed := new([]ServiceKind)
	installedKindProbe = func() (ServiceKind, error) { return kind, err }
	uninstallOnHost = func(k ServiceKind) (string, error) {
		*removed = append(*removed, k)
		return "the test's unit", nil
	}
	return removed
}

// TestUninstallRemovesNothingItCouldNotTell: a kind that cannot be told is
// Uninstall's error, with no removal made; a system-wide install is refused, as
// before; and any other kind's removal is asked for once.
func TestUninstallRemovesNothingItCouldNotTell(t *testing.T) {
	errUntold := errors.New("the check did not answer")
	for _, c := range []struct {
		name      string
		kind      ServiceKind
		err, want error
		removed   []ServiceKind
	}{
		{"a kind that cannot be told", KindNone, errUntold, errUntold, nil},
		{"a system-wide install", KindSystemdSystem, nil, ErrSystemInstallNeedsRoot, nil},
		{"nothing installed", KindNone, nil, nil, []ServiceKind{KindNone}},
		{"the user's own unit", KindSystemdUser, nil, nil, []ServiceKind{KindSystemdUser}},
		{"the Windows service", KindWindowsSCM, nil, nil, []ServiceKind{KindWindowsSCM}},
	} {
		t.Run(c.name, func(t *testing.T) {
			removed := standInForThisHost(t, c.kind, c.err)
			if _, err := Uninstall(); !errors.Is(err, c.want) {
				t.Errorf("Uninstall answers %v, want %v", err, c.want)
			}
			if !slices.Equal(*removed, c.removed) {
				t.Errorf("Uninstall removed the kinds %v, want %v", *removed, c.removed)
			}
		})
	}
}

// TestALifecycleCallOverAKindItCouldNotTellIsAnError: Stop, Start and Restart
// answer the check's error, and nil only where nothing is installed.
func TestALifecycleCallOverAKindItCouldNotTellIsAnError(t *testing.T) {
	errUntold := errors.New("the check did not answer")
	for name, call := range map[string]func() error{"Stop": Stop, "Start": Start, "Restart": Restart} {
		for _, want := range []error{errUntold, nil} {
			t.Run(fmt.Sprintf("%s, %v", name, want), func(t *testing.T) {
				standInForThisHost(t, KindNone, want)
				if err := call(); !errors.Is(err, want) {
					t.Errorf("%s answers %v, want %v", name, err, want)
				}
			})
		}
	}
}

// TestTheServicesRemovalSaysWhatItDid takes removeWindowsService through each
// answer of its steps: only a service that is not there is nothing to do; any
// other failure is the answer, and ends the removal, but for a deletion asked
// for before, which is waited for as this one is; and the handle, which holds a
// deletion up, is closed once, before the wait.
func TestTheServicesRemovalSaysWhatItDid(t *testing.T) {
	errRefused, errStop := errors.New("open service (need admin?): Access is denied."), errors.New("it does not stop")
	errDelete, errMarked := errors.New("the deletion failed"), errors.New("marked for deletion")
	errStays := errors.New("still present")
	const all = "open stop delete close wait"
	for _, c := range []struct {
		name                       string
		missing                    bool
		open, stop, delete, waited error // what each step answers
		want                       error
		steps                      string
	}{
		{name: "missing", missing: true, steps: "open"},
		{name: "a refused open", open: errRefused, want: errRefused, steps: "open"},
		{name: "a stop that fails", stop: errStop, want: errStop, steps: "open stop close"},
		{name: "a deletion that fails", delete: errDelete, want: errDelete, steps: "open stop delete close"},
		{name: "deleted and gone", steps: all},
		{name: "deleted and still there", waited: errStays, want: errStays, steps: all},
		{name: "marked for deletion and gone", delete: errMarked, steps: all},
		{name: "marked for deletion and still there", delete: errMarked, waited: errStays, want: errStays, steps: all},
	} {
		t.Run(c.name, func(t *testing.T) {
			var steps []string
			step := func(name string, answer error) func() error {
				return func() error { steps = append(steps, name); return answer }
			}
			err := removeWindowsService(serviceRemoval{
				open:        func() (bool, error) { return c.missing, step("open", c.open)() },
				stop:        step("stop", c.stop),
				delete:      step("delete", c.delete),
				marked:      errMarked,
				closeHandle: func() { steps = append(steps, "close") },
				waitGone:    step("wait", c.waited),
			})
			if !errors.Is(err, c.want) {
				t.Errorf("the removal answers %v, want %v", err, c.want)
			}
			if got := strings.Join(steps, " "); got != c.steps {
				t.Errorf("the removal's steps were %q, want %q", got, c.steps)
			}
		})
	}
}
