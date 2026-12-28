package main

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/packaging"
	"github.com/acoseac/1-bit-bridge/internal/supervision"
	"github.com/acoseac/1-bit-bridge/internal/updater"
	"github.com/acoseac/1-bit-bridge/internal/version"
)

// Backlog B1869: the launcher menu undid an update installed from the console
// of a bridge it had started. The menu's process stays the old program: its
// next "Start the bridge now" ran that version over the install's marker,
// which a start takes for an install that did not reach its version, and put
// the old binary back. The menu ends now where the serve it started returns
// with an update installed, and asks that serve's updater again before it
// starts another. An update installed by `bridge update` in another terminal
// is one that updater knows nothing of: the marker says it. These tests mark
// the swap (updater.SetSwapPendingForTest) and write the marker themselves: no
// install can be made here, and no test of this package rolls back the program
// it runs as.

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

// startMenuServeWithUpdater starts a real serve over fx as the menu's start
// does (startMenuServe), and returns it once its console answers, with the
// updater it built and its console's address. The start's own hook, where it
// has one, is handed the updater first, as it is without the test's. Backups
// are off, so the serve leaves no hold of a snapshot behind to wait for.
func startMenuServeWithUpdater(t *testing.T, fx *menuBackupFixture) (r *menuServeRun, upd *updater.Updater, console string) {
	t.Helper()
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
			r, upd, console := startMenuServeWithUpdater(t, newMenuBackupFixture(t))
			upd.SetSwapPendingForTest(true)
			tc.ask(t, r, console)
			waitForExit(t, r.servedBridge, tc.code)
			requireMenuEndsOverAnUpdate(t, int(r.actionCode.Load()), tc.code, r.stdout.String(), 0)
		})
	}
}

// saveInstallElsewhere writes into dataDir the install marker `bridge update`
// leaves there from another terminal: anotherVersion over this one, armed
// since this process started, its swap begun, but for what but changes, nil
// for nothing.
func saveInstallElsewhere(t *testing.T, dataDir string, but func(*updater.State)) {
	t.Helper()
	for !time.Now().After(menuStarted) { // Windows' clock moves in steps of 15.6 ms
		time.Sleep(time.Millisecond)
	}
	st := anotherInstall()
	st.SwapStarted = true
	if but != nil {
		but(&st)
	}
	if err := updater.SaveState(dataDir, st); err != nil {
		t.Fatal(err)
	}
}

// TestAMenuStartEndsTheMenuOverAnUpdateInstalledElsewhere: `bridge update` in
// another terminal, run while the menu's serve runs, asks its operator to
// restart the bridge from the console. The start ends the menu then as it does
// over an install of its serve's own, with serve's own code, a restart's as a
// stop's: the marker in the config's data directory, moved here, says what the
// serve's updater cannot. On main the start returned to the menu, whose next
// start put the old version back.
func TestAMenuStartEndsTheMenuOverAnUpdateInstalledElsewhere(t *testing.T) {
	for _, tc := range menuServeEnds {
		t.Run(tc.name, func(t *testing.T) {
			fx := newMenuBackupFixture(t)
			fx.dataDir = filepath.Join(fx.dir, "disk", "bridge")
			r, upd, console := startMenuServeWithUpdater(t, fx)
			saveInstallElsewhere(t, fx.dataDir, nil)
			tc.ask(t, r, console)
			waitForExit(t, r.servedBridge, tc.code)
			if upd.SwapPending() {
				t.Fatal("the serve's own updater says it swapped the program, so the marker decided nothing here")
			}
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
				r, upd, console := startMenuServeWithUpdater(t, newMenuBackupFixture(t))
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
	serve, last := runServeForMenu, menuUpdater
	t.Cleanup(func() { runServeForMenu, menuUpdater = serve, last })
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

// standInForMenuServe has serve run in the place of the menu's own for the
// rest of the test, over a menu that has started none yet, which finds the
// config cfg and no service: the real lookup could find one this host runs.
func standInForMenuServe(t *testing.T, cfg string, serve func(context.Context, serveOpts, io.Writer, io.Writer) int) {
	t.Helper()
	orig, state, last := runServeForMenu, menuStateNow, menuUpdater
	t.Cleanup(func() { runServeForMenu, menuStateNow, menuUpdater = orig, state, last })
	runServeForMenu, menuUpdater = serve, nil
	menuStateNow = func() menuState {
		return menuState{initialized: true, cfgPath: cfg, kind: packaging.KindNone}
	}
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
			serves, paints := 0, 0
			standInForMenuServe(t, filepath.Join(t.TempDir(), "bridge.yaml"), func(_ context.Context, opts serveOpts, _, _ io.Writer) int {
				serves++
				if opts.updaterBuilt != nil {
					opts.updaterBuilt(upd)
				}
				if tc.late {
					return 0
				}
				upd.SetSwapPendingForTest(true)
				return supervision.RestartExitCode
			})
			state := menuStateNow
			menuStateNow = func() menuState {
				if paints++; paints == 2 && tc.late {
					upd.SetSwapPendingForTest(true)
				}
				return state()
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

// TestTheMenuServesNothingOverAnUpdateInstalledElsewhere drives the menu left
// open while `bridge update` ran in another terminal, over a config whose data
// directory is elsewhere: its first start serves nothing and ends it. The menu
// has started no serve, so no updater tells it of a swap: the marker there
// does, armed since this process started. On main each start served, whose
// first act on that marker is to put the old version back.
func TestTheMenuServesNothingOverAnUpdateInstalledElsewhere(t *testing.T) {
	k := newKeptInstall(t)
	dataDir := filepath.Join(k.base, "disk", "bridge")
	k.writeConfig(t, "dataDir: "+dataDir+"\n", "")
	saveInstallElsewhere(t, dataDir, nil)
	serves := 0
	standInForMenuServe(t, k.cfg, func(context.Context, serveOpts, io.Writer, io.Writer) int { serves++; return 0 })

	var stdout, stderr bytes.Buffer
	code := menuLoop(context.Background(), bufio.NewReader(strings.NewReader("1\n\n1\n\nQ\n")), &stdout, &stderr)
	requireMenuEndsOverAnUpdate(t, code, 0, stdout.String(), 0)
	if serves != 0 {
		t.Errorf("the menu served %d times over an installed update, want never", serves)
	}
}

// TestAMenuStartWaitsForItsOwnInstall: serve's drain is bounded, so an install
// of its own can be between its two renames as serve returns, or as the next
// start is picked: no program in its place yet, and a marker that says its swap
// has begun, as it says of one installed elsewhere. The start waits for that
// install's end. Where the new program was refused its place, the old one is
// back, and the start goes on; where it landed, the menu ends. An answer before
// that end would leave no program, or put the old one back over the new.
func TestAMenuStartWaitsForItsOwnInstall(t *testing.T) {
	for _, when := range []string{"as serve returns", "as the next start is picked"} {
		for _, ends := range []string{"landed", "refused its place", "refused its place, its marker left"} {
			lands := ends == "landed"
			t.Run(when+", "+ends, func(t *testing.T) {
				k := newKeptInstall(t)
				dataDir := filepath.Join(k.base, "disk", "bridge")
				k.writeConfig(t, "dataDir: "+dataDir+"\n", "")
				upd := updater.New(updater.Options{})
				ended := make(chan struct{})
				install := func() {
					release := upd.HoldSwapForTest()
					saveInstallElsewhere(t, dataDir, nil)
					st, err := updater.LoadState(dataDir)
					if err != nil {
						t.Fatal(err)
					}
					upd.NoteArmedForTest(st)
					go func() {
						defer close(ended)
						defer release()
						time.Sleep(100 * time.Millisecond) // a start that does not wait has answered
						upd.SetSwapPendingForTest(lands)
						if ends == "refused its place" {
							if err := updater.SaveState(dataDir, updater.State{}); err != nil {
								t.Error(err)
							}
						}
					}()
					// It ends by itself, so there is nothing to cancel.
					drainLoopOnCleanup(t, func() {}, ended, "the install's end")
				}
				serves := 0
				standInForMenuServe(t, k.cfg, func(_ context.Context, opts serveOpts, _, _ io.Writer) int {
					serves++
					opts.updaterBuilt(upd)
					if when == "as serve returns" {
						install()
					}
					return 0
				})
				start := func() (int, string) {
					var stdout, stderr bytes.Buffer
					code := actStartNow(context.Background(), nil, &stdout, &stderr, menuState{cfgPath: k.cfg})
					return code, stdout.String()
				}

				want := 1
				if when == "as the next start is picked" {
					code, out := start()
					requireMenuGoesOn(t, code, out)
					install()
					if !lands {
						want = 2
					}
				}
				code, out := start()
				<-ended
				if lands {
					requireMenuEndsOverAnUpdate(t, code, 0, out, 0)
				} else {
					requireMenuGoesOn(t, code, out)
				}
				if serves != want {
					t.Errorf("the menu served %d times, want %d", serves, want)
				}
			})
		}
	}
}

// TestAMenuStartServesWhereNoInstallSinceItsStartReplacedIt: over the install
// that ends the menu (saveInstallElsewhere), but for one thing, the menu's
// start serves and returns to the menu, and asking has changed nothing on the
// disk. An install armed before the menu started is serve's to judge, whose
// housekeeping puts back a program that really failed: a menu that ended over
// it too would end at every start for six hours. What serve refuses, serve
// says.
func TestAMenuStartServesWhereNoInstallSinceItsStartReplacedIt(t *testing.T) {
	remove := func(t *testing.T, path string) {
		t.Helper()
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name string
		// marker changes the install's marker, or when this menu started.
		marker func(st *updater.State)
		// lay changes what stands at dataDir, that marker in it, or beside the
		// config.
		lay func(t *testing.T, k keptInstall, dataDir string)
		// says is what the real serve then says; where it is empty, one that
		// returns 0 stands in for it.
		says string
	}{
		{name: "armed before the menu started",
			marker: func(st *updater.State) { menuStarted = st.AttemptedAt.Add(time.Second) }},
		{name: "its swap not begun",
			marker: func(st *updater.State) { st.SwapStarted = false }},
		{name: "of the version the menu runs",
			marker: func(st *updater.State) {
				st.TargetVersion, st.PreviousVersion = version.ServerVersion, previousVersion
			}},
		{name: "older than six hours, the menu older still",
			marker: func(st *updater.State) {
				st.AttemptedAt = st.AttemptedAt.Add(-updater.RecencyWindow() - time.Hour)
				menuStarted = st.AttemptedAt.Add(-time.Hour)
			}},
		{name: "a marker that is not JSON",
			lay: func(t *testing.T, _ keptInstall, dataDir string) { writeFileOrFail(t, updater.StatePath(dataDir)) }},
		{name: "a marker that cannot be read, a directory in its place",
			lay: func(t *testing.T, _ keptInstall, dataDir string) {
				remove(t, updater.StatePath(dataDir))
				mkdirs(t, updater.StatePath(dataDir))
			}},
		{name: "no marker",
			lay: func(t *testing.T, _ keptInstall, dataDir string) { remove(t, updater.StatePath(dataDir)) }},
		{name: "no data directory yet",
			lay: func(t *testing.T, _ keptInstall, dataDir string) { remove(t, filepath.Dir(dataDir)) }},
		{name: "a config that does not load, the marker where its default data directory goes too",
			lay: func(t *testing.T, k keptInstall, dataDir string) {
				saveInstallElsewhere(t, filepath.Join(k.cfgDir, "data"), nil)
				k.writeConfig(t, "dataDir: "+dataDir+"\n", brokenTypo)
			},
			says: "config load failed: "},
		{name: "a data directory its record refuses",
			lay: func(t *testing.T, k keptInstall, dataDir string) {
				writeRecordWithIdentity(t, k.cfg, dataDir, "0123456789abcdef0123456789abcdef")
				writeIdentity(t, dataDir, "fedcba9876543210fedcba9876543210")
				if dataDirAway(k.cfg, dataDir) == nil {
					t.Fatal("the record takes the data directory, so the case shows nothing")
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := newKeptInstall(t)
			dataDir := filepath.Join(k.base, "disk", "bridge")
			k.writeConfig(t, "dataDir: "+dataDir+"\n", "")
			started := menuStarted
			t.Cleanup(func() { menuStarted = started })
			saveInstallElsewhere(t, dataDir, tc.marker)
			if tc.lay != nil {
				tc.lay(t, k, dataDir)
			}
			before := entriesUnder(t, k.base)
			requireUnchanged := func(when string) {
				t.Helper()
				if now := entriesUnder(t, k.base); !slices.Equal(before, now) {
					t.Errorf("%s, what is there has changed:\nbefore %q\nnow    %q", when, before, now)
				}
			}
			serve, serves := runServeForMenu, 0
			standInForMenuServe(t, k.cfg, func(ctx context.Context, opts serveOpts, stdout, stderr io.Writer) int {
				serves++
				requireUnchanged("as the menu serves")
				if tc.says == "" {
					return 0
				}
				return serve(ctx, opts, stdout, stderr)
			})

			var stdout, stderr bytes.Buffer
			state := menuStateNow()
			got := menuAction(t, state, '1')(context.Background(), nil, &stdout, &stderr, state)
			requireMenuGoesOn(t, got, stdout.String())
			if serves != 1 {
				t.Errorf("the start served %d times, want once", serves)
			}
			if !strings.Contains(stderr.String(), tc.says) {
				t.Errorf("serve does not say %q:\n%s", tc.says, stderr.String())
			}
			requireUnchanged("once the start has returned")
		})
	}
}
