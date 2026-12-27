package main

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/packaging"
	"github.com/acoseac/1-bit-bridge/internal/supervision"
	"github.com/acoseac/1-bit-bridge/internal/updater"
)

// Backlog B1869: the launcher menu undid an update installed from the console
// of a bridge it had started. The menu's process stays the old program: its
// next "Start the bridge now" ran that version over the install's marker,
// which a start takes for an install that did not reach its version, and put
// the old binary back. The menu ends now where the serve it started returns
// with an update installed, and asks that serve's updater again before it
// starts another. These tests mark the swap themselves
// (updater.SetSwapPendingForTest): no install can be made here, and no test of
// this package rolls back the program it runs as.

// menuUpdateAdvice is what the menu says as it ends over an installed update.
var menuUpdateAdvice = []string{
	"An update was installed, and this menu still runs the old version.",
	"It closes now: run bridge again to use the new version.",
}

// requireMenuEndsOverAnUpdate fails the test unless got, what a start or the
// menu returned, is want, which ends the menu, and out, all the menu said,
// gives the advice once and says it returns to the menu only for the returned
// starts before.
func requireMenuEndsOverAnUpdate(t *testing.T, got, want int, out string, returned int) {
	t.Helper()
	out = stripANSI(out)
	defer logRunOnFailure(t, out)
	if got != want {
		t.Errorf("the menu's start over an installed update returned %d, want %d", got, want)
	}
	for _, line := range menuUpdateAdvice {
		if n := strings.Count(out, line); n != 1 {
			t.Errorf("the menu says %q %d times, want once", line, n)
		}
	}
	if n := strings.Count(out, "Returning to the menu"); n != returned {
		t.Errorf("the menu says it returns to the menu %d times, want %d", n, returned)
	}
}

// startMenuServeWithUpdater starts a real serve as the menu's start does
// (startMenuServe), and returns it once its console answers, with the updater
// it built and its console's address. The start's own hook, where it has one,
// is handed the updater first, as it is without the test's. Backups are off,
// so the serve leaves no hold of a snapshot behind to wait for.
func startMenuServeWithUpdater(t *testing.T) (r *menuServeRun, upd *updater.Updater, console string) {
	t.Helper()
	fx := newMenuBackupFixture(t)
	var built atomic.Pointer[updater.Updater]
	r = fx.startMenuServe(t, "backup:\n  intervalHours: 0\n", nil, func(opts *serveOpts) {
		own := opts.updaterBuilt
		opts.updaterBuilt = func(u *updater.Updater) {
			if own != nil {
				own(u)
			}
			built.Store(u)
		}
	})
	console = adminAddrFromCfg(fx.cfgPath)
	waitForAdminReady(t, console, r.done, r.stderr)
	if upd = built.Load(); upd == nil {
		t.Fatal("serve answers and has handed its updater to nobody")
	}
	// A later test's start asks the last updater, so none is left marked.
	t.Cleanup(func() { upd.SetSwapPendingForTest(false) })
	return r, upd, console
}

// menuServeEnds are the two ways the menu's serve ends as it is asked to: ask
// asks it, and code is what serve then returns.
var menuServeEnds = []struct {
	name string
	ask  func(t *testing.T, r *menuServeRun, console string)
	code int
}{
	{"a restart asked of the console", func(t *testing.T, _ *menuServeRun, console string) {
		requestRestart(t, "http://"+console)
	}, supervision.RestartExitCode},
	{"a stop", func(_ *testing.T, r *menuServeRun, _ string) { r.stop() }, 0},
}

// TestAMenuStartEndsTheMenuOnceItsServeInstalledAnUpdate: a start whose serve
// installed an update ends the menu with serve's own code, a restart's as a
// stop's, and says to run bridge again. The swap is marked while serve runs,
// after the start was handed its updater, so an answer taken at that moment
// would miss it. On main the start returned to the menu, whose next start put
// the old version back.
func TestAMenuStartEndsTheMenuOnceItsServeInstalledAnUpdate(t *testing.T) {
	for _, tc := range menuServeEnds {
		t.Run(tc.name, func(t *testing.T) {
			r, upd, console := startMenuServeWithUpdater(t)
			upd.SetSwapPendingForTest(true)
			tc.ask(t, r, console)
			waitForExit(t, r.servedBridge, tc.code)
			requireMenuEndsOverAnUpdate(t, int(r.actionCode.Load()), tc.code, r.stdout.String(), 0)
		})
	}
}

// requireMenuGoesOn fails the test unless got, what a start returned, stays in
// the menu, and out, all it said, says so once and nothing of an update.
func requireMenuGoesOn(t *testing.T, got int, out string) {
	t.Helper()
	out = stripANSI(out)
	defer logRunOnFailure(t, out)
	if got != -1 {
		t.Errorf("the start returned %d with no update installed, want -1, which stays in the menu", got)
	}
	if strings.Contains(out, menuUpdateAdvice[0]) {
		t.Error("the start says an update was installed, and none is")
	}
	if n := strings.Count(out, "Bridge stopped. Returning to the menu."); n != 1 {
		t.Errorf("the start says it returns to the menu %d times, want once", n)
	}
}

// TestAMenuStartReturnsToTheMenuWithNoUpdateInstalled: a start whose serve
// installed nothing returns to the menu, after a stop and after a restart
// asked of the console, whose exit 75 says nothing of an update. So does one
// whose update was rolled back while its serve ran: the program at the path is
// this process's own again.
func TestAMenuStartReturnsToTheMenuWithNoUpdateInstalled(t *testing.T) {
	for _, rolledBack := range []bool{false, true} {
		for _, tc := range menuServeEnds {
			name := "no update, " + tc.name
			if rolledBack {
				name = "an update rolled back, " + tc.name
			}
			t.Run(name, func(t *testing.T) {
				r, upd, console := startMenuServeWithUpdater(t)
				if rolledBack {
					upd.SetSwapPendingForTest(true)
					upd.SetSwapPendingForTest(false)
				}
				tc.ask(t, r, console)
				waitForExit(t, r.servedBridge, tc.code)
				requireMenuGoesOn(t, int(r.actionCode.Load()), r.stdout.String())
			})
		}
	}
}

// TestAMenuStartWhoseServeBuildsNoUpdaterReturnsToTheMenu: a real serve that
// refuses its config ends before it builds an updater, and its start returns
// to the menu.
func TestAMenuStartWhoseServeBuildsNoUpdaterReturnsToTheMenu(t *testing.T) {
	k := newKeptInstall(t)
	k.writeConfig(t, "", brokenTypo)
	serve := runServeForMenu
	t.Cleanup(func() { runServeForMenu = serve })
	built, code := false, 0
	runServeForMenu = func(ctx context.Context, opts serveOpts, stdout, stderr io.Writer) int {
		own := opts.updaterBuilt
		opts.updaterBuilt = func(u *updater.Updater) {
			built = true
			if own != nil {
				own(u)
			}
		}
		code = serve(ctx, opts, stdout, stderr)
		return code
	}

	var stdout, stderr bytes.Buffer
	got := actStartNow(context.Background(), nil, &stdout, &stderr, menuState{cfgPath: k.cfg})
	if built || code == 0 {
		t.Fatalf("serve built its updater: %t, and returned %d; want it to end before, refusing its config\nstderr:\n%s",
			built, code, stderr.String())
	}
	requireMenuGoesOn(t, got, stdout.String())
}

// TestTheMenuStartsNoSecondServeOverAnInstalledUpdate drives the menu itself,
// asked to start the bridge twice: where the first serve installed an update,
// the menu ends as that serve returns, and never waits for an Enter; where the
// swap landed only once serve had returned, whose drain is bounded, the menu
// goes on, and its second start serves nothing and ends it. On main each
// served twice.
func TestTheMenuStartsNoSecondServeOverAnInstalledUpdate(t *testing.T) {
	for _, tc := range []struct {
		name string
		// late marks the swap as the menu paints again after the first serve,
		// rather than while that serve runs.
		late     bool
		code     int
		returned int
	}{
		{name: "installed while its serve ran", code: supervision.RestartExitCode},
		{name: "installed once its serve had returned", late: true, code: 0, returned: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upd := updater.New(updater.Options{})
			serve, state := runServeForMenu, menuStateNow
			t.Cleanup(func() {
				upd.SetSwapPendingForTest(false)
				runServeForMenu, menuStateNow = serve, state
			})
			serves, paints := 0, 0
			runServeForMenu = func(_ context.Context, opts serveOpts, _, _ io.Writer) int {
				serves++
				if opts.updaterBuilt != nil {
					opts.updaterBuilt(upd)
				}
				if tc.late {
					return 0
				}
				upd.SetSwapPendingForTest(true)
				return supervision.RestartExitCode
			}
			cfg := filepath.Join(t.TempDir(), "bridge.yaml")
			menuStateNow = func() menuState {
				if paints++; paints == 2 && tc.late {
					upd.SetSwapPendingForTest(true)
				}
				return menuState{initialized: true, cfgPath: cfg, kind: packaging.KindNone}
			}

			var stdout, stderr bytes.Buffer
			code := menuLoop(context.Background(), bufio.NewReader(strings.NewReader("1\n\n1\n\nQ\n")), &stdout, &stderr)
			requireMenuEndsOverAnUpdate(t, code, tc.code, stdout.String(), tc.returned)
			if serves != 1 {
				t.Errorf("the menu served %d times, want once", serves)
			}
			if n := strings.Count(stripANSI(stdout.String()), "Press Enter"); n != tc.returned {
				t.Errorf("the menu asked for an Enter %d times, want %d", n, tc.returned)
			}
		})
	}
}
