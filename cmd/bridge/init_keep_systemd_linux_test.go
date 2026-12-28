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

	"github.com/acoseac/1-bit-bridge/internal/packaging"
)

// systemctlStandIn notes each call's arguments on a line of its own, and
// nothing more. It runs nothing but what sh has built in.
const systemctlStandIn = `#!/bin/sh
printf '%s\n' "$*" >>"$SYSTEMCTL_STAND_IN_CALLS"
`

// TestAKeptConfigsRunRestartsTheBridge (backlog B1832) runs init into the
// install itself (packaging.Install), in the home standInForInitHost gives the
// test and with a stand-in for systemctl alone on PATH, so that neither this
// host's service manager nor its unit files can be reached. Over a config serve
// takes, the run enables the unit and restarts it, so that a bridge that runs
// goes on with the settings as they are now: on main it was left on the ones it
// had started with. Over one serve refuses, it answers 1 in serve's words
// having called systemctl for nothing, the preflight's question included, and
// having written no unit, so that a bridge that runs goes on running.
func TestAKeptConfigsRunRestartsTheBridge(t *testing.T) {
	const unit = packaging.ServiceLabel + ".service"
	for _, tc := range []struct {
		name string
		// twoRoots gives the config a second library root, its folder named as
		// the first one's is, which serve refuses.
		twoRoots bool
		flags    []string
		code     int
		says     string
		calls    []string
	}{
		{name: "a config serve takes", flags: []string{"--yes", "--skip-doctor"}, says: "Service installed at:",
			calls: []string{"--user daemon-reload", "--user enable " + unit, "--user restart " + unit}},
		{name: "two library roots with one folder name", twoRoots: true, flags: []string{"--yes"}, code: 1,
			says: `config: duplicate library-root basename "Music"`},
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
			roots := ""
			if tc.twoRoots {
				other := filepath.Join(k.base, "Other", filepath.Base(k.lib))
				mkdirs(t, other)
				roots = "  - " + other + "\n"
			}
			k.writeConfig(t, roots, "")

			code, out := k.keep(t, "", tc.flags...)
			defer logRunOnFailure(t, out)
			if code != tc.code {
				t.Errorf("the run exited %d, want %d", code, tc.code)
			}
			if !strings.Contains(out, tc.says) {
				t.Errorf("the run does not say %q", tc.says)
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
