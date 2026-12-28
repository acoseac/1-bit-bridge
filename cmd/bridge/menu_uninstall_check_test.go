package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/packaging"
)

// The menu where a service can be there that it did not see (backlog B1831).
// Each run of its uninstall row has a settings folder of the test's own and
// stand-ins for the checks of the installed service and for its removal, and
// WIPE is typed behind every answer, so that a wipe that is offered is carried
// out and shows in the folder.

// serviceCheck is what one check of the installed service answers.
type serviceCheck struct {
	kind packaging.ServiceKind
	err  error
}

// errUntold is the answer of a check that could not tell.
var errUntold = errors.New("the service manager did not answer")

// standInForServiceChecks has every check of the installed service answer what
// now holds then, for the test, whatever this host runs.
func standInForServiceChecks(t *testing.T, now *serviceCheck) {
	t.Helper()
	orig := installedKindFunc
	installedKindFunc = func() (packaging.ServiceKind, error) { return now.kind, now.err }
	t.Cleanup(func() { installedKindFunc = orig })
}

// settingsFiles are what a wipe would take from under a service: its settings,
// its certificate and key, which paired devices pin, and their tokens.
var settingsFiles = map[string]string{
	"bridge.yaml":      "libraryRoots: []\n",
	"data/server.crt":  "the test's certificate\n",
	"data/server.key":  "the test's key\n",
	"data/tokens.json": "[]\n",
}

// standInForSettings makes the platform's settings folder one in a home of the
// test's own, holding settingsFiles, with nothing answering at its console's
// address. It returns the folder.
func standInForSettings(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	for name, value := range map[string]string{"HOME": home, "USERPROFILE": home, "XDG_CONFIG_HOME": "", "LOCALAPPDATA": ""} {
		t.Setenv(name, value)
	}
	probe := adminRunningProbe
	adminRunningProbe = func(string) bool { return false }
	t.Cleanup(func() { adminRunningProbe = probe })
	dir, err := packaging.DefaultConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	for name, holds := range settingsFiles {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(holds), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// settingsLeft says what became of the folder standInForSettings made: "kept",
// each file byte for byte as it was, "wiped", or what else.
func settingsLeft(dir string) string {
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return "wiped"
	}
	for name, holds := range settingsFiles {
		if got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name))); err != nil || string(got) != holds {
			return fmt.Sprintf("%s holds %q, error %v", name, got, err)
		}
	}
	return "kept"
}

// typedLines hands over a line a Read, as a terminal does, and calls atWipe as
// it hands over the one that says WIPE.
type typedLines struct {
	lines  []string
	atWipe func()
}

func (l *typedLines) Read(p []byte) (int, error) {
	if len(l.lines) == 0 {
		return 0, io.EOF
	}
	line := l.lines[0]
	l.lines = l.lines[1:]
	if line == "WIPE" {
		l.atWipe()
	}
	return copy(p, line+"\n"), nil
}

// uninstallRun is one run of the menu's uninstall row.
type uninstallRun struct {
	painted serviceCheck  // what a check finds as the menu paints,
	fresh   serviceCheck  // after that,
	late    *serviceCheck // and once the line with WIPE is handed over, where it changes then
	answer  string        // typed at "Uninstall the …?", which is asked where painted has a service
	removal error         // what the removal answers
	admin   bool          // the terminal is an administrator's
}

// uninstallOutcome is what came of one.
type uninstallOutcome struct {
	code     int
	printed  string // on stdout and stderr
	removals int
	settings string // settingsLeft's
}

func (r uninstallRun) run(t *testing.T) uninstallOutcome {
	t.Helper()
	t.Setenv("NO_COLOR", "1")
	resetColorState(t)
	dir := standInForSettings(t)
	now := r.painted
	standInForServiceChecks(t, &now)
	var out uninstallOutcome
	orig := uninstallService
	uninstallService = func() (string, error) { out.removals++; return "the test's unit", r.removal }
	t.Cleanup(func() { uninstallService = orig })

	state := detectState()
	state.isAdmin = r.admin
	row, typed := '5', &typedLines{lines: []string{"WIPE"}, atWipe: func() {
		if r.late != nil {
			now = *r.late
		}
	}}
	if r.painted.kind != packaging.KindNone {
		row, typed.lines = '6', []string{r.answer, "WIPE"}
	}
	act := menuAction(t, state, row)
	now = r.fresh
	var printed bytes.Buffer
	out.code = act(context.Background(), bufio.NewReader(typed), &printed, &printed, state)
	out.printed, out.settings = printed.String(), settingsLeft(dir)
	return out
}

// want fails the test where the outcome is another, or what it printed lacks a
// text of says or holds one of never.
func (o uninstallOutcome) want(t *testing.T, code, removals int, settings string, says, never []string) {
	t.Helper()
	if o.code != code || o.removals != removals || o.settings != settings {
		t.Errorf("the uninstall returned %d after %d removal(s), the settings %s; want %d after %d, the settings %s",
			o.code, o.removals, o.settings, code, removals, settings)
	}
	for _, text := range says {
		if !strings.Contains(o.printed, text) {
			t.Errorf("the uninstall did not say %q", text)
		}
	}
	for _, text := range never {
		if strings.Contains(o.printed, text) {
			t.Errorf("the uninstall said %q", text)
		}
	}
	if t.Failed() {
		t.Logf("it printed:\n%s", o.printed)
	}
}

// What the uninstall says: its offer of the wipe, why it withholds one, and that
// it removed the service. Each has a space in it, since the offer names the
// folder, and with it the test, whose name holds none.
const (
	saysOffer      = "Type WIPE to confirm: "
	saysThere      = "still installed"
	saysUnchecked  = "could not be checked"
	saysUnfinished = "the removal did not finish"
	saysElevate    = "a terminal opened as administrator"
	saysRemoved    = "service uninstalled."
)

// TestTheWipeIsWithheldWhereAServiceCanBeThere: a fresh check that finds a
// service, or cannot tell, before the offer or after the line with WIPE was
// read, and an uninstall that was declined or failed, whatever a check says,
// each keep every file, return 1 and say why, and nothing that is not known to
// be so.
func TestTheWipeIsWithheldWhereAServiceCanBeThere(t *testing.T) {
	none, untold := serviceCheck{}, serviceCheck{err: errUntold}
	service, launcher := serviceCheck{kind: packaging.KindWindowsSCM}, serviceCheck{kind: packaging.KindWindowsStartup}
	agent, daemon := serviceCheck{kind: packaging.KindLaunchdUser}, serviceCheck{kind: packaging.KindLaunchdSystem}
	errRefused := errors.New("the removal was refused")
	for _, c := range []struct {
		name        string
		run         uninstallRun
		removals    int
		says, never []string
	}{
		{"the menu saw none, the fresh check finds the service",
			uninstallRun{painted: none, fresh: service}, 0, []string{saysThere}, []string{saysOffer}},
		{"the menu saw none, the fresh check cannot tell",
			uninstallRun{painted: none, fresh: untold}, 0, []string{saysUnchecked, errUntold.Error()}, []string{saysOffer, saysThere}},
		{"neither check can tell",
			uninstallRun{painted: untold, fresh: untold}, 0, []string{saysUnchecked, errUntold.Error()}, []string{saysOffer, saysThere}},
		{"the menu could not tell, the fresh check finds the service",
			uninstallRun{painted: untold, fresh: service}, 0, []string{saysThere}, []string{saysOffer}},
		{"removed, the fresh check finds the service",
			uninstallRun{painted: service, answer: "y", fresh: service}, 1, []string{saysThere}, []string{saysOffer, saysRemoved}},
		{"removed, the fresh check cannot tell",
			uninstallRun{painted: service, answer: "y", fresh: untold}, 1,
			[]string{saysUnchecked, errUntold.Error()}, []string{saysOffer, saysRemoved, saysThere}},
		{"the user's agent removed, the system's daemon behind it",
			uninstallRun{painted: agent, answer: "y", fresh: daemon}, 1, []string{saysThere}, []string{saysOffer, saysRemoved}},
		{"the service appears between the offer and WIPE",
			uninstallRun{painted: none, fresh: none, late: &service}, 0, []string{saysOffer, saysThere}, nil},
		{"a check that cannot tell appears between the offer and WIPE",
			uninstallRun{painted: none, fresh: none, late: &untold}, 0,
			[]string{saysOffer, saysUnchecked, errUntold.Error()}, []string{saysThere}},
		{"removed, and back between the offer and WIPE",
			uninstallRun{painted: service, answer: "y", fresh: none, late: &service}, 1, []string{saysRemoved, saysOffer, saysThere}, nil},
		{"the removal fails, the fresh check finds none",
			uninstallRun{painted: service, answer: "y", removal: errRefused, fresh: none}, 1,
			[]string{errRefused.Error(), saysUnfinished}, []string{saysOffer, saysRemoved, saysThere}},
		{"the service removed, the launcher not",
			uninstallRun{painted: service, answer: "y", removal: errRefused, fresh: launcher}, 1,
			[]string{errRefused.Error(), saysUnfinished}, []string{saysOffer, saysRemoved, saysThere}},
		{"declined, the fresh check finds none",
			uninstallRun{painted: service, answer: "n", fresh: none}, 0, []string{saysThere}, []string{saysOffer, saysRemoved}},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.run.admin = true
			c.run.run(t).want(t, 1, c.removals, "kept", c.says, c.never)
		})
	}
}

// TestTheWipeIsCarriedOutWhereNoServiceIsThere is what the cases above must not
// cost: with no service, or once its removal is done, WIPE wipes.
func TestTheWipeIsCarriedOutWhereNoServiceIsThere(t *testing.T) {
	wiped := []string{saysOffer, "config + data dirs removed."}
	for _, c := range []struct {
		name        string
		run         uninstallRun
		removals    int
		says, never []string
	}{
		{"no service", uninstallRun{admin: true}, 0, wiped, []string{saysRemoved}},
		{"the menu could not tell, the fresh check finds none",
			uninstallRun{painted: serviceCheck{err: errUntold}, admin: true}, 0, wiped, []string{saysRemoved}},
		{"the service removed", uninstallRun{painted: serviceCheck{kind: packaging.KindWindowsSCM}, answer: "y", admin: true},
			1, append([]string{saysRemoved}, wiped...), nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.run.run(t).want(t, -1, c.removals, "wiped", c.says, c.never)
		})
	}
}

// TestDecliningTheUninstallSaysWhatItDid: the answer n prints what it printed
// before the fresh check came.
func TestDecliningTheUninstallSaysWhatItDid(t *testing.T) {
	agent := serviceCheck{kind: packaging.KindLaunchdUser}
	got := uninstallRun{painted: agent, answer: "n", fresh: agent, admin: true}.run(t)
	got.want(t, 1, 0, "kept", nil, nil)
	const want = "\n  Uninstall the auto-start (macOS LaunchAgent)? [y/N] \n" +
		"  Skipping the config + data wipe while the service is still installed —\n" +
		"  it would delete the certs, tokens and database from under a service the\n" +
		"  system will restart. Remove the service first, then run this again.\n"
	if got.printed != want {
		t.Errorf("declining the uninstall printed\n%q, want\n%q", got.printed, want)
	}
}

// TestAWindowsServiceLeftThereAsksForAnAdministrator: where the kind found last
// is the Windows service, whichever check found it, the reason adds that its
// removal takes an administrator's terminal, unless this is one; and nowhere
// else.
func TestAWindowsServiceLeftThereAsksForAnAdministrator(t *testing.T) {
	none, untold := serviceCheck{}, serviceCheck{err: errUntold}
	service, launcher := serviceCheck{kind: packaging.KindWindowsSCM}, serviceCheck{kind: packaging.KindWindowsStartup}
	for _, c := range []struct {
		name     string
		run      uninstallRun
		removals int
		want     bool // in a terminal that is no administrator's
	}{
		{"seen by the menu, declined", uninstallRun{painted: service, answer: "n", fresh: service}, 0, true},
		{"seen by the menu, its removal refused",
			uninstallRun{painted: service, answer: "y", removal: errors.New("refused"), fresh: service}, 1, true},
		{"found by the fresh check alone", uninstallRun{painted: none, fresh: service}, 0, true},
		{"found behind the launcher it removed", uninstallRun{painted: launcher, answer: "y", fresh: service}, 1, true},
		{"found once WIPE was read", uninstallRun{painted: none, fresh: none, late: &service}, 0, true},
		{"the launcher, declined", uninstallRun{painted: launcher, answer: "n", fresh: launcher}, 0, false},
		{"a check that cannot tell", uninstallRun{painted: none, fresh: untold}, 0, false},
	} {
		for _, admin := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, an administrator's: %t", c.name, admin), func(t *testing.T) {
				c.run.admin = admin
				says, never := []string{saysElevate}, []string(nil)
				if admin || !c.want {
					says, never = never, says
				}
				c.run.run(t).want(t, 1, c.removals, "kept", says, never)
			})
		}
	}
}

// TestAnUntoldServiceIsNotShownAsNotInstalled: the status line of a menu whose
// check could not tell says so, and its rows are those of a bridge with no
// service, as before.
func TestAnUntoldServiceIsNotShownAsNotInstalled(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	resetColorState(t)
	standInForSettings(t)
	var now serviceCheck
	standInForServiceChecks(t, &now)
	rows := optionLabels(optionsFor(detectState()))
	now.err = errUntold
	untold := detectState()
	var line bytes.Buffer
	writeStatusLine(&line, untold)
	if !strings.Contains(line.String(), saysUnchecked) || strings.Contains(line.String(), "not installed") {
		t.Errorf("the status line of a check that could not tell reads:\n%s", line.String())
	}
	if got := optionLabels(optionsFor(untold)); !slices.Equal(got, rows) {
		t.Errorf("the menu offers %q where its check could not tell, want %q", got, rows)
	}
}
