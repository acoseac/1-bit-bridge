//go:build !windows

package packaging

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// Backlog B1832: `bridge init` run again over a bridge that runs left the old
// process on the old settings, since `systemctl --user enable --now` starts a
// unit that is stopped and leaves one that runs alone. The install now enables
// the unit and then restarts it, which starts a stopped one too.

// systemctlStandIn notes each call on a line of its own, with whether the unit
// file was there as the call was made, and fails at one verb, in words of its
// own. It runs nothing but what sh has built in.
const systemctlStandIn = `#!/bin/sh
unit_file='no unit file'
[ -f "$HOME/.config/systemd/user/` + ServiceLabel + systemdUnitSuffix + `" ] && unit_file='the unit file there'
printf '%s, %s\n' "$*" "$unit_file" >>"$SYSTEMCTL_STAND_IN_CALLS"
[ "$2" = "$SYSTEMCTL_STAND_IN_FAILS_AT" ] || exit 0
echo "the stand-in refuses $2" >&2
exit 1
`

// standInForSystemctl puts that stand-in on PATH, alone there, and a home of
// the test's own in HOME, so that an install can reach neither this host's
// service manager nor its unit files. failsAt is the verb it fails at, "" for
// none. It returns the unit's path in that home, and what reads the calls made.
func standInForSystemctl(t *testing.T, failsAt string) (unitPath string, calls func() []string) {
	t.Helper()
	bin, home, log := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "calls")
	// A fork while the script is open for writing would keep it open in the
	// child, and the script's own start would fail with ETXTBSY.
	syscall.ForkLock.RLock()
	err := os.WriteFile(filepath.Join(bin, "systemctl"), []byte(systemctlStandIn), 0o755)
	syscall.ForkLock.RUnlock()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("HOME", home)
	t.Setenv("SYSTEMCTL_STAND_IN_CALLS", log)
	t.Setenv("SYSTEMCTL_STAND_IN_FAILS_AT", failsAt)
	return filepath.Join(home, ".config", "systemd", "user", ServiceLabel+systemdUnitSuffix), func() []string {
		t.Helper()
		b, err := os.ReadFile(log)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		return strings.FieldsFunc(string(b), func(r rune) bool { return r == '\n' })
	}
}

// systemdInstallCalls are the calls an install makes, in their order, each
// with the unit file there.
var systemdInstallCalls = []string{
	"--user daemon-reload, the unit file there",
	"--user enable " + ServiceLabel + systemdUnitSuffix + ", the unit file there",
	"--user restart " + ServiceLabel + systemdUnitSuffix + ", the unit file there",
}

// installSystemdForTest installs the unit of a bridge none of the tests starts.
func installSystemdForTest() (string, error) {
	return installSystemd(Params{
		BinaryPath: "/opt/bridge/bridge",
		ConfigPath: "/srv/bridge/bridge.yaml",
		WorkingDir: "/srv/bridge/data",
		LogPath:    "/srv/bridge/bridge.log",
	})
}

// TestTheSystemdInstallEnablesAndThenRestartsTheUnit: the unit file is
// written, then read in by a reload, enabled for the next start and restarted
// now, so that a bridge that runs takes the settings just saved, and one that
// does not run is started.
func TestTheSystemdInstallEnablesAndThenRestartsTheUnit(t *testing.T) {
	unitPath, calls := standInForSystemctl(t, "")
	got, err := installSystemdForTest()
	if err != nil {
		t.Fatalf("the install failed: %v", err)
	}
	if got != unitPath {
		t.Errorf("the install answers the unit at %s, want %s", got, unitPath)
	}
	if got := calls(); !slices.Equal(got, systemdInstallCalls) {
		t.Errorf("the install called systemctl with %q, want %q", got, systemdInstallCalls)
	}
}

// TestASystemctlStepThatFailsEndsTheInstall: the install ends at the first
// step that fails, so a unit that cannot be enabled is not restarted. The
// error names that step and carries systemctl's own words, and the path of the
// unit, which is written by then, is answered beside it.
func TestASystemctlStepThatFailsEndsTheInstall(t *testing.T) {
	for i, verb := range []string{"daemon-reload", "enable", "restart"} {
		t.Run(verb, func(t *testing.T) {
			unitPath, calls := standInForSystemctl(t, verb)
			got, err := installSystemdForTest()
			if err == nil {
				t.Fatalf("the install succeeded, though systemctl failed at %s", verb)
			}
			if want := "systemctl " + verb + ": "; !strings.HasPrefix(err.Error(), want) {
				t.Errorf("the error is %q, want one that begins %q", err, want)
			}
			if want := "the stand-in refuses " + verb; !strings.Contains(err.Error(), want) {
				t.Errorf("the error is %q, want systemctl's own words in it, %q", err, want)
			}
			if got != unitPath {
				t.Errorf("the install answers the unit at %q, want %s", got, unitPath)
			}
			if got, want := calls(), systemdInstallCalls[:i+1]; !slices.Equal(got, want) {
				t.Errorf("the install called systemctl with %q, want %q", got, want)
			}
		})
	}
}

// TestAnInstallWithoutSystemctlSaysThatItIsNotThere (a guard): on a host with
// no systemctl on PATH the install fails at its first step, as it always has,
// and says which program it did not find.
func TestAnInstallWithoutSystemctlSaysThatItIsNotThere(t *testing.T) {
	unitPath, _ := standInForSystemctl(t, "")
	t.Setenv("PATH", t.TempDir())
	got, err := installSystemdForTest()
	if want := `systemctl daemon-reload: exec: "systemctl": executable file not found`; err == nil || !strings.HasPrefix(err.Error(), want) {
		t.Errorf("the error is %v, want one that begins %s", err, want)
	}
	if got != unitPath {
		t.Errorf("the install answers the unit at %q, want %s", got, unitPath)
	}
}
