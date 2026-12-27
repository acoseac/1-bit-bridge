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
// (prepareKeptDataDir), and installs nothing where serve would not start. No
// test here reaches the host's service manager (standInForInitHost).

// menuInstall picks the service install the launcher menu offers in state s,
// over a config and no service, with stdin at its question, and returns what
// it said. Whatever it did, the action stays in the menu.
func menuInstall(t *testing.T, s menuState, stdin string) string {
	t.Helper()
	s.initialized, s.kind = true, packaging.KindNone
	for _, o := range optionsFor(s) {
		if o.key != '2' {
			continue
		}
		var out, errOut strings.Builder
		if code := o.action(context.Background(), bufio.NewReader(strings.NewReader(stdin)), &out, &errOut, s); code != -1 {
			t.Errorf("the menu's install returned %d, want -1, which stays in the menu", code)
		}
		return stripANSI("--- stdout ---\n" + out.String() + "\n--- stderr ---\n" + errOut.String())
	}
	t.Fatal("the menu offers no service install over a config with no service")
	return ""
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
// load, a data directory the record beside the config refuses and one serve
// cannot make, the menu says why and that the service is not installed, and
// installs and makes nothing: neither the data directory nor the folder of the
// service's log. On main each installed the service.
func TestTheMenuInstallsNoServiceServeWouldRefuse(t *testing.T) {
	for _, tc := range []struct {
		name, extra string
		// lay lays out what stands at dataDir, or beside the config, before
		// the install.
		lay  func(t *testing.T, k keptInstall, dataDir string)
		says string
	}{
		{name: "a config that does not load", extra: brokenTypo,
			says: "bridge serve does not start on the config"},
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
			before := entriesUnder(t, k.base)
			if menuLogDirIsThere(t) {
				t.Fatal("the folder of the service's log is there before the install, so the test cannot see it made")
			}

			out := menuInstall(t, menuState{cfgPath: k.cfg}, "")
			defer logRunOnFailure(t, out)
			requireNoServiceWork(t, calls)
			for _, want := range []string{tc.says, "  service not installed."} {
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
		})
	}
}
