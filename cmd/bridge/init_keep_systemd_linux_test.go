//go:build linux

package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/adminauth"
	"github.com/acoseac/1-bit-bridge/internal/packaging"
)

// systemctlStandIn notes each call's arguments on a line of its own, and
// nothing more. It runs nothing but what sh has built in.
const systemctlStandIn = `#!/bin/sh
printf '%s\n' "$*" >>"$SYSTEMCTL_STAND_IN_CALLS"
`

// TestARunOfInitRestartsTheBridgeWhereServeStarts (backlog B1832) runs init into the
// install itself (packaging.Install), in the home standInForInitHost gives the
// test and with a stand-in for systemctl alone on PATH, so that neither this
// host's service manager nor its unit files can be reached. Over a config serve
// takes, the run enables the unit and restarts it, so that a bridge that runs
// goes on with the settings as they are now: on main it was left on the ones it
// had started with. Over one serve refuses, it answers 1 in serve's words
// having called systemctl for nothing, the preflight's question included, and
// having written no unit, so that a bridge that runs goes on running. The last
// three refusals are asked at the install alone (serviceStartRefusal): a library folder
// that is away, which only a loopback serve refuses, one folder inside another
// through a link, and the roots a public rewrite keeps. What serve asks of a
// public bridge's admin login is not among init's questions, so the public install
// that is restarted here has one.
func TestARunOfInitRestartsTheBridgeWhereServeStarts(t *testing.T) {
	const unit, running = packaging.ServiceLabel + ".service", "a bridge that runs was left running"
	restarted := []string{"--user daemon-reload", "--user enable " + unit, "--user restart " + unit}
	sameName := func(t *testing.T, k keptInstall) string {
		other := filepath.Join(k.base, "Other", filepath.Base(k.lib))
		mkdirs(t, other)
		return other
	}
	away := func(_ *testing.T, k keptInstall) string { return filepath.Join(k.base, "Away") }
	linked := func(t *testing.T, k keptInstall) string {
		link := filepath.Join(k.base, "Jazz")
		mkdirs(t, filepath.Join(k.lib, "Jazz albums"))
		if err := os.Symlink(filepath.Join(k.lib, "Jazz albums"), link); err != nil {
			t.Fatal(err)
		}
		return link
	}
	for _, tc := range []struct {
		name string
		// second lays out a second library root of the config and names it.
		second func(t *testing.T, k keptInstall) string
		public bool
		flags  []string
		code   int
		says   []string
		calls  []string
	}{
		{name: "a config serve takes", flags: []string{"--yes", "--skip-doctor"}, says: []string{"Service installed at:"},
			calls: restarted},
		{name: "two library roots with one folder name", second: sameName, flags: []string{"--yes"}, code: 1,
			says: []string{`config: duplicate library-root basename "Music"`}},
		{name: "a library folder that is away", second: away, flags: []string{"--yes", "--skip-doctor"}, code: 1,
			says: []string{"config: libraryRoots[", "Away", running}},
		{name: "a public install's library folder that is away", second: away, public: true,
			flags: []string{"--yes", "--skip-doctor"}, says: []string{"Service installed at:"}, calls: restarted},
		{name: "a library folder inside another through a link", second: linked, flags: []string{"--yes", "--skip-doctor"},
			code: 1, says: []string{"config: library root ", "through a link", running}},
		{name: "a public rewrite that keeps two library roots with one folder name", second: sameName, public: true,
			flags: []string{"--yes", "--skip-doctor", "--force", "--public", "--domain", "localhost", "--admin-tls-proxy",
				"--listen-address", "127.0.0.1:0", "--admin-address", "127.0.0.1:0"},
			code: 1, says: []string{`config: duplicate library-root basename "Music"`, running}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			standInForInitHost(t)
			initHost.install = packaging.Install
			bin, log := t.TempDir(), filepath.Join(t.TempDir(), "calls")
			syscall.ForkLock.RLock() // no child may inherit the file while it is open for writing
			err := os.WriteFile(filepath.Join(bin, "systemctl"), []byte(systemctlStandIn), 0o755)
			syscall.ForkLock.RUnlock()
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin)
			t.Setenv("SYSTEMCTL_STAND_IN_CALLS", log)

			k := newKeptInstall(t)
			roots, extra := "", ""
			if tc.second != nil {
				roots = "  - " + tc.second(t, k) + "\n"
			}
			if tc.public {
				extra = "deployment:\n  mode: public\n  adminTLSTerminatedByProxy: true\nautocert:\n  domain: localhost\n"
			}
			k.writeConfig(t, roots, extra)
			if tc.public {
				if store, err := adminauth.OpenStore(filepath.Join(k.cfgDir, filepath.FromSlash(installCredentials))); err != nil {
					t.Fatal(err)
				} else if _, err := store.MintInitial("admin"); err != nil {
					t.Fatal(err)
				}
			}

			run := k.keep
			if slices.Contains(tc.flags, "--force") {
				run = k.rewrite
			}
			code, out := run(t, "", tc.flags...)
			defer logRunOnFailure(t, out)
			if code != tc.code {
				t.Errorf("the run exited %d, want %d", code, tc.code)
			}
			for _, says := range tc.says {
				if !strings.Contains(out, says) {
					t.Errorf("the run does not say %q", says)
				}
			}
			noted, err := os.ReadFile(log)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
			calls := strings.FieldsFunc(string(noted), func(r rune) bool { return r == '\n' })
			if !slices.Equal(calls, tc.calls) {
				t.Errorf("the run called systemctl with %q, want %q", calls, tc.calls)
			}
			_, err = os.Lstat(filepath.Join(os.Getenv("HOME"), ".config", "systemd", "user", unit))
			if written := err == nil; written != (tc.code == 0) {
				t.Errorf("the unit is there after the run: %t (%v), want %t", written, err, tc.code == 0)
			}
		})
	}
}
