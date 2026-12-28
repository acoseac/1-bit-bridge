package main

import (
	"bufio"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/packaging"
)

// Backlog B1870: the launcher menu's "Install as a background service" gave
// the unit <config folder>/data for its working directory without reading the
// config. systemd and launchd change into that directory before they start the
// bridge, so over an install whose data directory is elsewhere the menu said
// "service installed" and the bridge never came up. Off Windows the menu now
// asks for the data directory as a bridge init that keeps the config does
// (prepareServiceDataDir), and installs nothing where serve would not start. No
// test here reaches the host's service manager (standInForInitHost).

// menuInstall picks the service install the launcher menu offers in state s,
// over a config and no service, with stdin at its question, and returns what
// it said. Whatever it did, the action stays in the menu.
func menuInstall(t *testing.T, s menuState, stdin string) string {
	t.Helper()
	s.initialized, s.kind = true, packaging.KindNone
	var out, errOut strings.Builder
	if code := menuAction(t, s, '2')(context.Background(), bufio.NewReader(strings.NewReader(stdin)), &out, &errOut, s); code != -1 {
		t.Errorf("the menu's install returned %d, want -1, which stays in the menu", code)
	}
	return stripANSI("--- stdout ---\n" + out.String() + "\n--- stderr ---\n" + errOut.String())
}

// menuLogDirIsThere reports whether the folder of the service's log is there.
// It is below the home standInForInitHost gives the test, outside the config's
// folders, and nothing but an install makes it.
func menuLogDirIsThere(t *testing.T) bool {
	t.Helper()
	log, err := packaging.DefaultLogPath()
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Dir(log))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil && info.IsDir()
}

// requireMenuInstallsNothing fails the test unless the install the menu offers
// in state s over k, with stdin at its question, says each of says, installs
// and starts nothing, and leaves the disk as it was: no data directory made,
// and no folder of the service's log.
func requireMenuInstallsNothing(t *testing.T, calls *initHostCalls, k keptInstall, s menuState, stdin string, says ...string) {
	t.Helper()
	before := entriesUnder(t, k.base)
	if menuLogDirIsThere(t) {
		t.Fatal("the folder of the service's log is there before the install, so the test cannot see it made")
	}

	s.cfgPath = k.cfg
	out := menuInstall(t, s, stdin)
	defer logRunOnFailure(t, out)
	requireNoServiceWork(t, calls)
	for _, want := range says {
		if !strings.Contains(out, want) {
			t.Errorf("the menu does not say %q", want)
		}
	}
	if after := entriesUnder(t, k.base); !slices.Equal(before, after) {
		t.Errorf("the refused install changed what is there:\nbefore %q\nafter  %q", before, after)
	}
	if menuLogDirIsThere(t) {
		t.Error("the refused install made the folder of the service's log")
	}
}

// TestTheMenuInstallsItsServiceOnTheDataDirServeUses: the unit's working
// directory is the data directory serve uses on that config with the menu's
// own environment, there as the unit is installed; nothing is made but it and
// the directories on its way, and the config is as it was. On main each unit
// named <config folder>/data, there or not.
func TestTheMenuInstallsItsServiceOnTheDataDirServeUses(t *testing.T) {
	disk := func(k keptInstall) string { return filepath.Join(k.base, "disk", "bridge") }
	beside := func(k keptInstall) string { return filepath.Join(k.cfgDir, "data") }
	for _, tc := range []struct {
		name string
		// line is the config's dataDir line, nil for none, and dataDir the
		// data directory serve uses, of the install k.
		line, dataDir func(k keptInstall) string
		// there makes the data directory before the install.
		there bool
		// env sets BRIDGE_DATA_DIR to the data directory.
		env bool
	}{
		{name: "a data directory moved elsewhere", line: disk, dataDir: disk, there: true},
		{name: "one named and not made yet", line: disk, dataDir: disk},
		{name: "a relative dataDir", line: func(keptInstall) string { return "state/bridge" },
			dataDir: func(k keptInstall) string { return filepath.Join(k.cfgDir, "state", "bridge") }},
		{name: "no dataDir", dataDir: beside},
		{name: "no dataDir, its folder there", dataDir: beside, there: true},
		{name: "BRIDGE_DATA_DIR over the file's dataDir", line: disk,
			dataDir: func(k keptInstall) string { return filepath.Join(k.base, "env", "bridge") }, env: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := standInForInitHost(t)
			k := newKeptInstall(t)
			line, dataDir := "", tc.dataDir(k)
			if tc.line != nil {
				line = "dataDir: " + tc.line(k) + "\n"
			}
			k.writeConfig(t, line, "")
			if tc.there {
				mkdirs(t, dataDir)
			}
			if tc.env {
				t.Setenv("BRIDGE_DATA_DIR", dataDir)
			}
			before, toMake := entriesUnder(t, k.base), directoriesToMake(t, k.base, dataDir)
			cfgBefore := mustRead(t, k.cfg)

			out := menuInstall(t, menuState{cfgPath: k.cfg}, "")
			defer logRunOnFailure(t, out)
			requireInstalledOn(t, calls, dataDir)
			if !strings.Contains(out, "  service installed: ") {
				t.Error("the menu does not say it installed the service")
			}
			if made := newEntries(before, entriesUnder(t, k.base)); !slices.Equal(made, toMake) {
				t.Errorf("the install made %q, want the data directory and the directories on its way that were not there, %q", made, toMake)
			}
			if got := mustRead(t, k.cfg); got != cfgBefore {
				t.Errorf("the install changed the config:\n%s", got)
			}
			if !menuLogDirIsThere(t) {
				t.Error("the install made no folder for the service's log")
			}
		})
	}
}

// TestTheMenuInstallsNoServiceServeWouldRefuse: over a config serve does not
// load, one it loads and refuses (two library roots with one folder name, a
// variable of the menu's environment naming another TLS path than serve's), a
// data directory the record beside the config refuses and one serve cannot
// make, the menu says why and that the service is not installed, and installs
// and makes nothing: neither the data directory nor the folder of the
// service's log. On main each installed the service.
func TestTheMenuInstallsNoServiceServeWouldRefuse(t *testing.T) {
	for _, tc := range []struct {
		name, extra string
		// lay lays out what stands at dataDir or beside the config, and what
		// the environment holds, before the install.
		lay  func(t *testing.T, k keptInstall, dataDir string)
		says string
	}{
		{name: "a config that does not load", extra: brokenTypo,
			says: "bridge serve does not start on the config"},
		{name: "an unknown Tailscale mode, which does not load either", extra: "tailscale:\n    mode: bogus\n",
			says: "tailscale.mode"},
		{name: "two library roots with one folder name",
			lay: func(t *testing.T, k keptInstall, dataDir string) {
				other := filepath.Join(k.base, "Other", filepath.Base(k.lib))
				mkdirs(t, other)
				k.writeConfig(t, "  - "+other+"\ndataDir: "+dataDir+"\n", "")
			},
			says: `duplicate library-root basename "Music"`},
		{name: "BRIDGE_TLS_CERT_PATH naming another path than serve's",
			lay: func(t *testing.T, k keptInstall, _ string) {
				t.Setenv("BRIDGE_TLS_CERT_PATH", filepath.Join(k.base, "other.crt"))
			},
			says: "BRIDGE_TLS_CERT_PATH differs from the TLS path serve would use."},
		{name: "BRIDGE_TLS_KEY_PATH naming another path than serve's",
			lay: func(t *testing.T, k keptInstall, _ string) {
				t.Setenv("BRIDGE_TLS_KEY_PATH", filepath.Join(k.base, "other.key"))
			},
			says: "BRIDGE_TLS_KEY_PATH differs from the TLS path serve would use."},
		{name: "a library folder that is not there",
			lay: func(t *testing.T, k keptInstall, _ string) {
				k.writeConfig(t, "  - "+filepath.Join(k.base, "away")+"\n", "")
			},
			says: "away"},
		{name: "a data directory its record refuses",
			lay: func(t *testing.T, k keptInstall, dataDir string) {
				writeRecordWithIdentity(t, k.cfg, dataDir, "0123456789abcdef0123456789abcdef")
			},
			says: "held this bridge's database"},
		{name: "a data directory that cannot be made",
			lay: func(t *testing.T, _ keptInstall, dataDir string) {
				mkdirs(t, filepath.Dir(dataDir))
				writeFileOrFail(t, dataDir)
			},
			says: "is a regular file, not a directory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := standInForInitHost(t)
			k := newKeptInstall(t)
			dataDir := filepath.Join(k.base, "disk", "bridge")
			k.writeConfig(t, "dataDir: "+dataDir+"\n", tc.extra)
			if tc.lay != nil {
				tc.lay(t, k, dataDir)
			}
			requireMenuInstallsNothing(t, calls, k, menuState{}, "", tc.says, "  service not installed.")
		})
	}
}

// TestTheMenuSaysServesRefusalAndNoMore (a guard, backlog B1832): over a config
// serve loads and refuses, the menu prints serve's line on stderr and that the
// service is not installed on stdout, and nothing else: none of what a bridge
// init that keeps the config adds to it. Green on main too.
func TestTheMenuSaysServesRefusalAndNoMore(t *testing.T) {
	standInForInitHost(t)
	k := newKeptInstall(t)
	other := filepath.Join(k.base, "Other", filepath.Base(k.lib))
	mkdirs(t, other)
	k.writeConfig(t, "  - "+other+"\n", "")
	cfg, path, _, _, err := loadServeConfigFile(k.cfg)
	if err != nil {
		t.Fatal(err)
	}
	refusal := serveConfigRefusal(cfg, path)
	if refusal == nil {
		t.Fatal("serve takes the config, so the menu has no refusal to say")
	}

	want := "--- stdout ---\n  service not installed.\n\n--- stderr ---\n" + refusal.printed + "\n"
	if out := menuInstall(t, menuState{cfgPath: k.cfg}, ""); out != want {
		t.Errorf("the menu says\n%s\nwant\n%s", out, want)
	}
}

// TestTheMenuPreparesNothingBeforeItsOwnRefusals: as root, its question
// answered with anything but the words it asks for, and on Windows without
// Administrator, the install ends before it asks for a data directory: none is
// made, and nothing is installed.
func TestTheMenuPreparesNothingBeforeItsOwnRefusals(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state menuState
		stdin string
		says  string
	}{
		{"as root, its question answered with something else", menuState{isRoot: true}, "yes\n", "  cancelled."},
		{"on Windows without Administrator", menuState{isWindows: true}, "", "  SCM install requires Administrator."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := standInForInitHost(t)
			k := newKeptInstall(t)
			k.writeConfig(t, "dataDir: "+filepath.Join(k.base, "disk", "bridge")+"\n", "")
			requireMenuInstallsNothing(t, calls, k, tc.state, tc.stdin, tc.says)
		})
	}
}

// TestTheMenuInstallsOnWindowsAsBefore: on Windows as Administrator the install
// asks for no data directory, since the service reads no working directory: it
// is given <config folder>/data as before, and neither that folder nor the
// config's data directory is made.
func TestTheMenuInstallsOnWindowsAsBefore(t *testing.T) {
	calls := standInForInitHost(t)
	k := newKeptInstall(t)
	k.writeConfig(t, "dataDir: "+filepath.Join(k.base, "disk", "bridge")+"\n", "")
	before := entriesUnder(t, k.base)

	out := menuInstall(t, menuState{cfgPath: k.cfg, isWindows: true, isAdmin: true}, "")
	defer logRunOnFailure(t, out)
	if n := len(calls.installs); n != 1 {
		t.Fatalf("the menu installed %d services, want 1", n)
	}
	log, err := packaging.DefaultLogPath()
	if err != nil {
		t.Fatal(err)
	}
	got := calls.installs[0].params
	want := packaging.Params{BinaryPath: got.BinaryPath, ConfigPath: k.cfg, WorkingDir: filepath.Join(k.cfgDir, "data"), LogPath: log}
	if got != want || !filepath.IsAbs(got.BinaryPath) {
		t.Errorf("the menu installed %+v, want %+v, its program by an absolute path", got, want)
	}
	if after := entriesUnder(t, k.base); !slices.Equal(before, after) {
		t.Errorf("the install changed what is there:\nbefore %q\nafter  %q", before, after)
	}
}
