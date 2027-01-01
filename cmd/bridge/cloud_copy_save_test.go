package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/admin"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/updater"
	"github.com/acoseac/1-bit-bridge/internal/version"
)

// The console's on of cloudCopy.enabled through the real serve (backlog B2023).
// While the running version is on trial after its install, the bridge itself may
// put the version before it back, and one from before the key does not start with
// a file that writes it: so the on is refused until the trial is over. It is
// decided under the install marker's lock, as the off of update checks is
// (update_switch_off_test.go, whose helpers this file shares).

const (
	cloudOn   = `{"cloudCopyEnabled":true}`
	cloudOff  = `{"cloudCopyEnabled":false}`
	notSaved  = `"Copy music to 1-bit Cloud" was not turned on, and nothing was saved. `
	cloudVar  = "BRIDGE_CLOUD_COPY_ENABLED"
	refusedOn = "an on of cloudCopy.enabled was refused: "
)

// noCloudVariable takes this process's own variable for the switch away.
func noCloudVariable(t *testing.T) {
	t.Helper()
	t.Setenv(cloudVar, "")
	os.Unsetenv(cloudVar)
}

// requireCloudKey requires the settings file at path to write cloudCopy.enabled as
// true, or for want false not to name cloudCopy at all.
func requireCloudKey(t *testing.T, path string, want bool) {
	t.Helper()
	raw := readBytes(t, path)
	if on, err := config.WritesCloudCopyKey(raw); err != nil || on != want || strings.Contains(string(raw), "cloudCopy") != want {
		t.Errorf("the file writes the key %t (%v), want %t:\n%s", on, err, want, raw)
	}
}

// requireOnRefused requires a to be the refusal code of an on, in words that say
// says and name none of never, and the settings file at path to be before.
func requireOnRefused(t *testing.T, a offAnswer, code, says, path string, before []byte, never ...string) {
	t.Helper()
	if a.err != nil || a.status != http.StatusConflict || a.code != code {
		t.Fatalf("the on = %d %s %q (%v), want 409 %s", a.status, a.code, a.message, a.err, code)
	}
	if !strings.HasPrefix(a.message, notSaved) || !strings.Contains(a.message, says) {
		t.Errorf("the refusal is %q, want that nothing was saved and %q", a.message, says)
	}
	for _, n := range never {
		if strings.Contains(a.message, n) {
			t.Errorf("the refusal says %q: %q", n, a.message)
		}
	}
	if got := readBytes(t, path); string(got) != string(before) {
		t.Errorf("the refused save changed the settings:\n%s", got)
	}
}

// requireMarkersLockFree requires the install marker's lock in dataDir to be
// nobody's.
func requireMarkersLockFree(t *testing.T, dataDir string) {
	t.Helper()
	lock, err := updater.LockState(t.Context(), dataDir)
	if err != nil || !lock.Held() {
		t.Fatalf("the install marker's lock after the save = %v, want it let go", err)
	}
	lock.Release()
}

// TestTheConsolesOnOfTheCloudCopyWaitsForTheTrialsEnd: serve runs an install of its
// version over previousVersion, on trial. The on is refused, whether or not that
// version stands beside the binary, and with it the off of the update checks that
// the same save asks for; what the save held is let go. An off is saved all the
// same, and takes the key out of a file that writes it. Once the trial is over the on
// is saved.
func TestTheConsolesOnOfTheCloudCopyWaitsForTheTrialsEnd(t *testing.T) {
	noCloudVariable(t)
	t.Setenv(updateCheckVar, "")
	os.Unsetenv(updateCheckVar)
	for _, backup := range []bool{true, false} {
		t.Run(map[bool]string{true: "on trial over a backup", false: "on trial without a backup"}[backup], func(t *testing.T) {
			r := newRefusedInstall(t, "")
			r.withACurrentStore(t)
			if !backup {
				if err := os.Remove(r.bak); err != nil {
					t.Fatal(err)
				}
			}
			_, seams := newProbationWatch(longProbation)
			sb, admin := r.bootConsole(t, serveOpts{probation: seams})
			before := readBytes(t, r.cfg)
			for _, save := range []string{cloudOn, `{"updateCheckEnabled":false,"cloudCopyEnabled":true,"libraryName":"Attic"}`} {
				requireOnRefused(t, patchSettingsAt(admin, save), "cloud-copy-on-trial",
					"This bridge has just been updated. Turn this on in a few minutes, when the update has proved itself.",
					r.cfg, before, r.dir, previousVersion)
				requireMarkersLockFree(t, r.dataDir)
			}
			if !switchShown(t, admin) {
				t.Error("the update checks are off: a refused save was published")
			}
			stopServed(t, sb)
		})
	}
	t.Run("an off on trial", func(t *testing.T) {
		r := newRefusedInstall(t, "")
		r.withACurrentStore(t)
		_, seams := newProbationWatch(longProbation)
		lan, console := holdLoopback(t), holdLoopback(t)
		r.writeListeners(t, lan.addr, console.addr)
		appendToConfigFile(t, r.cfg, cloudCopyOn)
		sb := r.bootWith(t, serveOpts{probation: seams, addrOverride: lan.addr, lanListener: lan.ln, adminListener: console.ln})
		waitForAdminReady(t, console.addr, sb.done, sb.stderr)
		// The form sends the switch as it stands with every save, and that is no on.
		at := "http://" + console.addr
		if a := patchSettingsAt(at, `{"cloudCopyEnabled":true,"libraryName":"Attic"}`); a.err != nil || a.status != http.StatusOK {
			t.Fatalf("a save beside a switch that is on = %d %s %q (%v), want it saved", a.status, a.code, a.message, a.err)
		}
		requireCloudKey(t, r.cfg, true)
		if a := patchSettingsAt(at, cloudOff); a.err != nil || a.status != http.StatusOK {
			t.Fatalf("the off on trial = %d %s %q (%v), want it saved", a.status, a.code, a.message, a.err)
		}
		requireCloudKey(t, r.cfg, false)
		stopServed(t, sb)
	})
	t.Run("once the trial is over", func(t *testing.T) {
		r := newRefusedInstall(t, "")
		r.withACurrentStore(t)
		events, seams := newProbationWatch(shortProbation)
		sb, admin := r.bootConsole(t, serveOpts{probation: seams})
		events.waitFor(t, probationConfirmed)
		if a := patchSettingsAt(admin, cloudOn); a.err != nil || a.status != http.StatusOK {
			t.Fatalf("the on once the install is confirmed = %d %s %q (%v), want it saved", a.status, a.code, a.message, a.err)
		}
		requireCloudKey(t, r.cfg, true)
		requireMarkersLockFree(t, r.dataDir)
		stopServed(t, sb)
	})
}

// TestTheConsolesOnOfTheCloudCopyOverAMarkerItCannotRead: nobody knows then whether
// this version is on trial, so the on is refused, in words of its own, with one line
// in the log that says what the read answered and names no path. An off is saved.
func TestTheConsolesOnOfTheCloudCopyOverAMarkerItCannotRead(t *testing.T) {
	noCloudVariable(t)
	b, cfgPath := offBridge(t)
	logs := loggingtest.Record(t)
	before := readBytes(t, cfgPath)
	// A folder in the marker's place, which no user reads as a marker, root included.
	marker := updater.StatePath(b.dataDir)
	if err := os.Mkdir(marker, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(marker) })
	requireOnRefused(t, patchSettingsAt(b.adminBase, cloudOn), "cloud-copy-unchecked", "that record could not be read",
		cfgPath, before, b.dataDir, "update-state")
	lines := logs.Lines(refusedOn + "the install marker could not be read")
	if len(lines) != 1 || !strings.Contains(lines[0], "detail=") || len(logs.Carrying(marker)) != 0 {
		t.Errorf("the log's lines for the refusal = %q, want one with the read's error and no path:\n%s", lines, strings.Join(logs.All(), "\n"))
	}
	requireMarkersLockFree(t, b.dataDir)
	if a := patchSettingsAt(b.adminBase, cloudOff); a.err != nil || a.status != http.StatusOK {
		t.Errorf("an off over that marker = %d %s %q (%v), want it saved", a.status, a.code, a.message, a.err)
	}
	requireCloudKey(t, cfgPath, false)
}

// TestTheConsolesOnOfTheCloudCopyWaitsForTheInstallMarkersLock: an install that began
// as the bridge looked could otherwise arm this version's trial between the look and
// the save. Behind a holder the on waits, writing nothing, and lands once the lock is
// let go: on trial by then, it is refused.
func TestTheConsolesOnOfTheCloudCopyWaitsForTheInstallMarkersLock(t *testing.T) {
	noCloudVariable(t)
	onTrial := updater.State{Status: "installing", TargetVersion: version.ServerVersion, PreviousVersion: previousVersion,
		SwapStarted: true, AttemptedAt: time.Now().UTC()}
	for _, tc := range []struct {
		name string
		left *updater.State // the marker as the holder leaves it, nil for none
	}{
		{"an install that came to nothing", nil},
		{"one of this version again", &onTrial},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, cfgPath := offBridge(t)
			before := readBytes(t, cfgPath)
			install, err := updater.LockState(t.Context(), b.dataDir)
			if err != nil || !install.Held() {
				t.Fatalf("hold the install marker's lock as an install does: %+v, %v", install, err)
			}
			defer install.Release()
			waiting := make(chan struct{})
			var once sync.Once
			t.Cleanup(updater.SetStateLockWaitingForTest(func(string) { once.Do(func() { close(waiting) }) }))
			answered := make(chan offAnswer, 1)
			go func() { answered <- patchSettingsAt(b.adminBase, cloudOn) }()
			select {
			case <-waiting:
			case a := <-answered:
				t.Fatalf("the on answered %d %s %q (%v) while an install held the install marker's lock: it did not wait",
					a.status, a.code, a.message, a.err)
			case <-time.After(offWaitBound(t)):
				t.Fatal("the on never waited for the install marker's lock")
			}
			if got := readBytes(t, cfgPath); string(got) != string(before) {
				t.Errorf("the on wrote the settings while the install held the lock:\n%s", got)
			}
			if tc.left != nil {
				if err := updater.SaveState(b.dataDir, *tc.left); err != nil {
					t.Fatal(err)
				}
			}
			install.Release()
			a := offAnswerOf(t, answered)
			if tc.left != nil {
				requireOnRefused(t, a, "cloud-copy-on-trial", "has just been updated", cfgPath, before)
				return
			}
			if a.err != nil || a.status != http.StatusOK {
				t.Fatalf("the on once the lock was let go = %d %s %q (%v), want it saved", a.status, a.code, a.message, a.err)
			}
			requireCloudKey(t, cfgPath, true)
		})
	}
}

// TestTheConsolesOnOfTheCloudCopyWhereTheLockIsNotToBeHad: past the wait, where the
// lock fails, and on the bridge's Windows service behind another process's install,
// which stops that service, the on is refused with what the lock answered in the log.
// On a filesystem that keeps no locks it is saved, as an off of the update checks is.
func TestTheConsolesOnOfTheCloudCopyWhereTheLockIsNotToBeHad(t *testing.T) {
	noCloudVariable(t)
	for _, tc := range []struct {
		name  string
		with  []func(*serveOpts)
		ready func(t *testing.T, dataDir string)
		saved bool
	}{
		{name: "another process holds it past the wait", ready: func(t *testing.T, dataDir string) {
			t.Cleanup(updater.SetStateLockWaitForTest(300 * time.Millisecond))
			install, err := updater.LockState(t.Context(), dataDir)
			if err != nil || !install.Held() {
				t.Fatalf("hold the install marker's lock: %+v, %v", install, err)
			}
			t.Cleanup(install.Release)
		}},
		{name: "a lock that fails", ready: func(t *testing.T, _ string) {
			t.Cleanup(updater.SetStateTryLockForTest(func(*os.File) error { return syscall.EIO }))
		}},
		{name: "another process's install on the Windows service", with: []func(*serveOpts){asTheWindowsService},
			ready: func(t *testing.T, dataDir string) {
				markerHeld(t, dataDir, anotherInstall())
				answers := countHeldAnswers(t)
				t.Cleanup(func() {
					if n := answers.count(); n != 1 {
						t.Errorf("the on was refused after %d held answers of the lock, want 1: at once", n)
					}
				})
			}},
		{name: "a filesystem that keeps no locks", saved: true, ready: func(t *testing.T, _ string) {
			t.Cleanup(updater.SetStateTryLockForTest(func(*os.File) error { return syscall.EOPNOTSUPP }))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, cfgPath := offBridge(t, tc.with...)
			logs := loggingtest.Record(t)
			before := readBytes(t, cfgPath)
			tc.ready(t, b.dataDir)
			a := patchSettingsAt(b.adminBase, cloudOn)
			lines := logs.Lines(refusedOn + "the install marker's lock could not be held")
			if tc.saved {
				if a.err != nil || a.status != http.StatusOK || len(lines) != 0 {
					t.Fatalf("the on = %d %s %q (%v), logged %q, want it saved", a.status, a.code, a.message, a.err, lines)
				}
				requireCloudKey(t, cfgPath, true)
				return
			}
			requireOnRefused(t, a, "marker-locked", "Try again in a minute", cfgPath, before, b.dataDir)
			if len(lines) != 1 || !strings.Contains(lines[0], "detail=") || len(logs.Carrying(b.dataDir)) != 0 {
				t.Errorf("the log's lines for the refusal = %q, want one with the lock's answer and no path", lines)
			}
		})
	}
}

// TestAStoppedOnOfTheCloudCopyIsAStop: one whose request had already ended answers its
// stop, and not a refusal, and holds nothing.
func TestAStoppedOnOfTheCloudCopyIsAStop(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	install := markerHeld(t, dataDir, anotherInstall())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	release, err := cloudCopyOnSave(dataDir, updater.ChecksOffWait{Service: true, Current: version.ServerVersion,
		Updater: updater.New(updater.Options{})})(ctx, false)
	if release != nil || !errors.Is(err, context.Canceled) || errors.Is(err, admin.ErrCloudCopyOnLocked) {
		t.Fatalf("the stopped on = %v (a release %v), want the stop's own error and no refusal", err, release != nil)
	}
	install.Release()
	requireMarkersLockFree(t, dataDir)
}
