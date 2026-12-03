//go:build darwin

package manifest

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// scriptedImage is a diskImage whose hdiutil is this test binary run as the
// scripted hdiutil (TestHdiutilHelperProcess) over a state folder of the
// test's, and that folder. plans holds each subcommand's file there: attach's
// and detach's list the statuses their calls answer in turn, and info's says
// gone where hdiutil info lists the device no more.
func scriptedImage(t *testing.T, plans map[string]string) (*diskImage, string) {
	t.Helper()
	state := t.TempDir()
	for name, plan := range plans {
		if err := os.WriteFile(filepath.Join(state, name), []byte(plan), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return &diskImage{
		path: filepath.Join(state, "b1046.dmg"),
		command: func(args ...string) *exec.Cmd {
			cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestHdiutilHelperProcess$", "-test.timeout=2m", "--"}, args...)...)
			cmd.Env = append(os.Environ(), hdiutilHelperModeEnv+"=script", hdiutilHelperStateEnv+"="+state)
			return cmd
		},
	}, state
}

// scriptedCalls is every call the scripted hdiutil answered over state, in
// order: its arguments, one line each.
func scriptedCalls(t *testing.T, state string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(state, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

// TestTheImagesDetachAndALaterAttachRunAgainWhileHdiutilIsBusy: the detach
// and a later attach through their entry points, over a scripted hdiutil that
// answers each busy twice: each succeeds at its third run, the detach naming
// the whole disk the first attach's plist named, and the image's records
// follow.
func TestTheImagesDetachAndALaterAttachRunAgainWhileHdiutilIsBusy(t *testing.T) {
	d, state := scriptedImage(t, map[string]string{"attach": "0 16 16 0", "detach": "16 16 0"})
	at := t.TempDir()
	d.attach(t, at, true)
	if d.device != scriptedDevice || d.mounted != at {
		t.Fatalf("the first attach recorded device %q at %q, want %q at %q", d.device, d.mounted, scriptedDevice, at)
	}
	d.detach(t)
	if d.device != "" || d.mounted != "" {
		t.Fatalf("the detach left device %q at %q recorded", d.device, d.mounted)
	}
	d.attach(t, at, false)
	if d.device != scriptedDevice || d.mounted != at {
		t.Fatalf("the later attach recorded device %q at %q, want %q at %q", d.device, d.mounted, scriptedDevice, at)
	}
	attach := "attach -plist -nobrowse -noautoopen -noverify -mountpoint " + at + " " + d.path
	detach := "detach -force " + scriptedDevice
	want := []string{attach, detach, detach, detach, attach, attach, attach}
	if got := scriptedCalls(t, state); !slices.Equal(got, want) {
		t.Fatalf("the scripted hdiutil answered\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestADetachThatFailsAfterABusyRunIsDoneOnlyOnceTheImageIsShownDetached: a
// partial detach, busy and then no such device, is done where hdiutil info
// lists the device no more and nothing is mounted at its folder, and so is a
// detach that completes between two runs; the same failure while info still
// lists the device, and one with no busy run before it, are not, and say
// every run's answer and the holders.
func TestADetachThatFailsAfterABusyRunIsDoneOnlyOnceTheImageIsShownDetached(t *testing.T) {
	detach := "detach -force " + scriptedDevice
	for _, c := range []struct {
		name, detach, info string
		done               bool
		calls, said        []string
	}{
		{"a partial detach, busy and then the device already gone", "16 1", "gone", true,
			[]string{detach, detach, "info -plist"}, nil},
		{"a detach that completes between two runs", "16 0", "", true,
			[]string{detach, detach}, nil},
		{"busy and then no such device while info still lists it", "16 1", "", false,
			[]string{detach, detach, "info -plist"},
			[]string{"run 1: exit status 16", "Resource busy", "run 2: exit status 1", "No such file or directory",
				"hdiutil info still lists " + scriptedDevice, "holders of the image file"}},
		{"no such device with no busy run before it", "1", "gone", false,
			[]string{detach},
			[]string{"run 1: exit status 1", "No such file or directory", "holders of the image file"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, state := scriptedImage(t, map[string]string{"attach": "0", "detach": c.detach, "info": c.info})
			at := t.TempDir()
			d.attach(t, at, true)
			why, ok := d.detachNow(t)
			if ok != c.done {
				t.Fatalf("the detach succeeded %v, want %v; it said:\n%s", ok, c.done, why)
			}
			if ok && (d.device != "" || d.mounted != "") || !ok && (d.device != scriptedDevice || d.mounted != at) {
				t.Errorf("after the detach the image records device %q at %q", d.device, d.mounted)
			}
			for _, s := range c.said {
				if !strings.Contains(why, s) {
					t.Errorf("the failure does not say %q:\n%s", s, why)
				}
			}
			if got := scriptedCalls(t, state)[1:]; !slices.Equal(got, c.calls) {
				t.Errorf("after its attach the scripted hdiutil answered %q, want %q", got, c.calls)
			}
		})
	}
}
