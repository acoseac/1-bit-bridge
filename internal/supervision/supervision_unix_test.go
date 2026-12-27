//go:build !windows

package supervision

import (
	"os"
	"strconv"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/packaging"
)

// TestStartedByServiceManager pins the contract the admin UI relies on: a
// service manager's variables count only where that manager started this very
// process. A child inherits them, and the console must not offer it "Restart
// now"; the bridge that `bridge init` installs must stay recognised. Each case
// hands the rule its environment and both PIDs, so the runner's own cannot
// change an answer.
func TestStartedByServiceManager(t *testing.T) {
	const (
		selfPID    = 4242
		ordinary   = 4000 // a parent that is not launchd: a shell, a user manager
		invocation = "abc123def456"
		appLabel   = "application.com.example.app.314812687.314812694"
	)
	self, foreign := strconv.Itoa(selfPID), strconv.Itoa(ordinary)
	type env map[string]string
	cases := []struct {
		name string
		env  env
		ppid int
		want bool
	}{
		// PID 1 is also the parent of what lost its own, so alone it says
		// nothing.
		{"all unset", nil, 1, false},

		// launchd. The parent is PID 1 in every case but the two that are
		// about the parent, so that it cannot hide a broken label test.
		{"launchd only", env{"XPC_SERVICE_NAME": "com.acoseac.onebit.bridge"}, 1, true},
		{"both set", env{"XPC_SERVICE_NAME": "com.acoseac.onebit.bridge", "INVOCATION_ID": invocation}, 1, true},
		{"launchd, the label init installs", env{"XPC_SERVICE_NAME": packaging.ServiceLabel}, 1, true},
		{"launchd, a child of the installed job", env{"XPC_SERVICE_NAME": packaging.ServiceLabel}, ordinary, false},
		// "0" is no job's label: a bridge started with nohup from zsh
		// inherited it, and the console promised a relaunch that was not
		// going to happen (found on a Mac after PR #124). Nor is white
		// space a label, alone or around a "0".
		{"launchd zero sentinel", env{"XPC_SERVICE_NAME": "0"}, 1, false},
		{"launchd whitespace only", env{"XPC_SERVICE_NAME": " "}, 1, false},
		{"launchd whitespace plus zero", env{"XPC_SERVICE_NAME": "  0  "}, 1, false},
		// A shell inside a desktop app inherits the app's own label, and
		// what a closed window leaves running has PID 1 as its parent.
		{"launchd, a desktop app's label", env{"XPC_SERVICE_NAME": appLabel}, ordinary, false},
		{"launchd, a desktop app's label, parent gone", env{"XPC_SERVICE_NAME": appLabel}, 1, false},
		{"launchd, a desktop app's label in white space", env{"XPC_SERVICE_NAME": " " + appLabel + " "}, 1, false},

		// systemd. The parent is a user manager, which is not PID 1.
		// SYSTEMD_EXEC_PID is not there before systemd 248, and one that
		// is there must be ours. INVOCATION_ID has no sentinel to filter.
		{"systemd only", env{"INVOCATION_ID": invocation}, ordinary, true},
		{"systemd literal zero (still set)", env{"INVOCATION_ID": "0"}, ordinary, true},
		{"SYSTEMD_EXEC_PID ours", env{"INVOCATION_ID": invocation, "SYSTEMD_EXEC_PID": self}, ordinary, true},
		{"SYSTEMD_EXEC_PID our parent's", env{"INVOCATION_ID": invocation, "SYSTEMD_EXEC_PID": foreign}, ordinary, false},
		{"SYSTEMD_EXEC_PID malformed", env{"INVOCATION_ID": invocation, "SYSTEMD_EXEC_PID": "garbage"}, ordinary, false},
		{"SYSTEMD_EXEC_PID empty", env{"INVOCATION_ID": invocation, "SYSTEMD_EXEC_PID": ""}, ordinary, false},
		{"SYSTEMD_EXEC_PID ours, INVOCATION_ID unset", env{"SYSTEMD_EXEC_PID": self}, ordinary, false},

		// systemd socket activation, sd_listen_fds(3): LISTEN_FDS counts
		// the descriptors passed, 0 being none, and LISTEN_PID names the
		// process they were passed to. A child inherits both.
		{"systemd socket activation (LISTEN_FDS + matching PID)", env{"LISTEN_FDS": "3", "LISTEN_PID": self}, ordinary, true},
		{"socket activation, SYSTEMD_EXEC_PID our parent's", env{"INVOCATION_ID": invocation, "SYSTEMD_EXEC_PID": foreign, "LISTEN_FDS": "3", "LISTEN_PID": self}, ordinary, true},
		{"LISTEN_FDS set but LISTEN_PID is parent", env{"LISTEN_FDS": "3", "LISTEN_PID": foreign}, ordinary, false},
		{"LISTEN_FDS zero sentinel (matching PID)", env{"LISTEN_FDS": "0", "LISTEN_PID": self}, ordinary, false},
		{"LISTEN_FDS non-numeric (matching PID)", env{"LISTEN_FDS": "garbage", "LISTEN_PID": self}, ordinary, false},
		{"LISTEN_FDS set, LISTEN_PID unset", env{"LISTEN_FDS": "3"}, ordinary, false},
		{"LISTEN_FDS unset, LISTEN_PID matches", env{"LISTEN_PID": self}, ordinary, false},
		{"LISTEN_FDS empty, LISTEN_PID matches", env{"LISTEN_FDS": "", "LISTEN_PID": self}, ordinary, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lookup := func(name string) (string, bool) { v, ok := tc.env[name]; return v, ok }
			if got := startedByServiceManager(lookup, selfPID, tc.ppid); got != tc.want {
				t.Fatalf("startedByServiceManager(%q, pid %d, parent %d) = %v, want %v",
					tc.env, selfPID, tc.ppid, got, tc.want)
			}
		})
	}
}

// TestIsSupervisedAsksAboutThisProcess covers what the cases above cannot:
// that IsSupervised hands the rule the real environment and this process's own
// PID. Of the parent's PID the last case shows only that it is not taken for 1:
// any other number would pass there too.
func TestIsSupervisedAsksAboutThisProcess(t *testing.T) {
	// Empty counts as not set for these, and t.Setenv puts back what was there.
	for _, name := range []string{"XPC_SERVICE_NAME", "LISTEN_FDS", "LISTEN_PID"} {
		t.Setenv(name, "")
	}
	t.Setenv("INVOCATION_ID", "abc123def456")
	t.Setenv("SYSTEMD_EXEC_PID", strconv.Itoa(os.Getppid()))
	if IsSupervised() {
		t.Error("SYSTEMD_EXEC_PID names our parent: IsSupervised() = true, want false")
	}
	t.Setenv("SYSTEMD_EXEC_PID", strconv.Itoa(os.Getpid()))
	if !IsSupervised() {
		t.Error("SYSTEMD_EXEC_PID names this process: IsSupervised() = false, want true")
	}
	if err := os.Unsetenv("SYSTEMD_EXEC_PID"); err != nil {
		t.Fatal(err)
	}
	if !IsSupervised() {
		t.Error("no SYSTEMD_EXEC_PID, as before systemd 248: IsSupervised() = false, want true")
	}

	t.Setenv("INVOCATION_ID", "")
	t.Setenv("XPC_SERVICE_NAME", packaging.ServiceLabel)
	if got, want := IsSupervised(), os.Getppid() == 1; got != want {
		t.Errorf("the installed label under parent %d: IsSupervised() = %v, want %v", os.Getppid(), got, want)
	}
}
