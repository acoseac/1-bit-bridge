//go:build darwin

package manifest

import (
	"cmp"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// scriptedImage is a diskImage whose hdiutil is this test binary run as the
// scripted hdiutil (TestHdiutilHelperProcess) over a state folder of the
// test's, and that folder, with each plan (scriptedHdiutil), this image's file
// and another's. It sleeps nothing and is detached at the end (detachAtEnd).
func scriptedImage(t *testing.T, plans map[string]string) (*diskImage, string) {
	t.Helper()
	state := t.TempDir()
	plans["b1046.dmg"], plans["other.dmg"] = "", ""
	for name, plan := range plans {
		if err := os.WriteFile(filepath.Join(state, name), []byte(plan), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	d := &diskImage{
		scripted: true,
		path:     filepath.Join(state, "b1046.dmg"),
		command: func(ctx context.Context, args ...string) *exec.Cmd {
			cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestHdiutilHelperProcess$", "-test.timeout=2m", "--"}, args...)...)
			cmd.Env = append(os.Environ(), hdiutilHelperModeEnv+"=script", hdiutilHelperStateEnv+"="+state)
			return cmd
		},
		sleep: func(time.Duration) {},
		probe: mountedAt,
	}
	d.detachAtEnd(t)
	return d, state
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
	d, state := scriptedImage(t, map[string]string{"attach": "0 16 16 0", "detach": "16 16 0 0", "info": "mine mine"})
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
	detach, info := "detach -force "+scriptedDevice, "info -plist"
	want := []string{attach, detach, info, detach, info, detach, attach, attach, attach}
	if got := scriptedCalls(t, state); !slices.Equal(got, want) {
		t.Fatalf("the scripted hdiutil answered\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestADetachThatFailsAfterABusyRunIsDoneOnlyOnceTheImageIsShownDetached: a busy
// detach is done where info, at the look before a run or after a gone device's
// failure, lists its file nowhere with nothing mounted; info's answer no
// inventory, another status or a volume at the folder is not done.
func TestADetachThatFailsAfterABusyRunIsDoneOnlyOnceTheImageIsShownDetached(t *testing.T) {
	detach, info := "detach -force "+scriptedDevice, "info -plist"
	for _, c := range []struct {
		name, detach, info string
		mounted, done      bool
		calls, said        []string
	}{
		{"a partial detach, busy and then the device already gone", "16 1", "mine gone", false, true, []string{detach, info, detach, info}, []string{"run 1: exit status 16", "run 2: exit status 1", "lists this image on []"}},
		{"a detach that completes between two runs", "16 0", "mine", false, true, []string{detach, info, detach}, []string{"run 1: exit status 16", "run 2: exit status 0"}},
		{"busy and then no such device while info still lists it", "16 1", "mine mine", false, false, []string{detach, info, detach, info}, []string{"run 1: exit status 16", "Resource busy", "run 2: exit status 1", "No such file or directory", "owning " + scriptedDevice + " true", "holders of the image file"}},
		{"no such device with no busy run before it", "1", "gone", false, false, []string{detach}, []string{"run 1: exit status 1", "No such file or directory", "holders of the image file"}},
		{"busy, and its disk another image's", "16", "other", false, true, []string{detach, info}, []string{"run 1: exit status 16", "lists this image on []"}},
		{"busy, and the image listed on another disk", "16", "elsewhere", false, false, []string{detach, info}, []string{"run 1: exit status 16", "/dev/disk8"}},
		{"busy, and info's answer empty", "16", "empty", false, false, []string{detach, info}, []string{"run 1: exit status 16", "no inventory"}},
		{"busy, and info's answer a bare plist", "16", "bare", false, false, []string{detach, info}, []string{"no inventory"}},
		{"busy, and info's answer text", "16", "text", false, false, []string{detach, info}, []string{"no inventory"}},
		{"busy, then no such device, a volume still at the folder", "16 1", "mine gone", true, false, []string{detach, info, detach, info}, []string{"a volume mounted true"}},
		{"busy, then exit status 2", "16 2", "mine gone", false, false, []string{detach, info, detach}, []string{"run 2: exit status 2"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, state := scriptedImage(t, map[string]string{"attach": "0", "detach": c.detach, "info": c.info})
			d.probe = func(string) (bool, error) { return c.mounted, nil }
			at := t.TempDir()
			d.attach(t, at, true)
			ok := d.detachNow(t)
			if ok != c.done {
				t.Fatalf("the detach succeeded %v, want %v; it said:\n%s", ok, c.done, d.said)
			}
			if ok && (d.device != "" || d.mounted != "") || !ok && (d.device != scriptedDevice || d.mounted != at) {
				t.Errorf("after the detach the image records device %q at %q", d.device, d.mounted)
			}
			for _, s := range c.said {
				if !strings.Contains(d.said, s) {
					t.Errorf("the detach does not say %q:\n%s", s, d.said)
				}
			}
			if got := scriptedCalls(t, state)[1:]; !slices.Equal(got, c.calls) {
				t.Errorf("after its attach the scripted hdiutil answered %q, want %q", got, c.calls)
			}
		})
	}
}

// TestADetachSaysEveryRunAndEveryLookInOrder: three runs, then two looks, each with the probe's answer.
func TestADetachSaysEveryRunAndEveryLookInOrder(t *testing.T) {
	d, _ := scriptedImage(t, map[string]string{"attach": "0", "detach": "16 16 0", "info": "mine mine"})
	looks := 0
	d.probe = func(string) (bool, error) { looks++; return looks == 1, nil }
	d.attach(t, t.TempDir(), true)
	ok := d.detachNow(t)
	rest := d.said
	for _, s := range []string{"run 1: exit status 16", "run 2: exit status 16", "run 3: exit status 0", "look after run 1: ", "a volume mounted true", "look after run 2: ", "a volume mounted false"} {
		i := strings.Index(rest, s)
		if !ok || i < 0 {
			t.Fatalf("the detach succeeded %v, and does not say %q after what came before it:\n%s", ok, s, d.said)
		}
		rest = rest[i+len(s):]
	}
}

// TestTheDetachAtTheTestsEndRunsNoneOnADiskAnotherImageHolds: after a detach
// that failed, the end's (detachAtEnd) reads whose the disk is first, and runs
// no detach on one info lists under another image's file, saying so.
func TestTheDetachAtTheTestsEndRunsNoneOnADiskAnotherImageHolds(t *testing.T) {
	at := t.TempDir() // the test's first: the folders are removed after the check below
	var d *diskImage
	var state string
	t.Cleanup(func() { // registered before the image's detach, so it runs after it
		if got, want := scriptedCalls(t, state)[1:], []string{"detach -force " + scriptedDevice, "info -plist"}; !slices.Equal(got, want) || d.device != "" || !strings.Contains(d.said, "no detach run on "+scriptedDevice) {
			t.Errorf("at the test's end the scripted hdiutil answered %q (want %q), leaving device %q recorded, saying:\n%s", got, want, d.device, d.said)
		}
	})
	d, state = scriptedImage(t, map[string]string{"attach": "0", "detach": "1", "info": "other"})
	d.attach(t, at, true)
	if d.detachNow(t) {
		t.Fatal("premise: the first detach succeeded")
	}
}

// TestAnAttachWhosePlistNamesNoWholeDiskTakesTheOneInfoLists: else the detach
// names the folder, once.
func TestAnAttachWhosePlistNamesNoWholeDiskTakesTheOneInfoLists(t *testing.T) {
	for _, c := range []struct{ name, info, detach, device string }{
		{"info lists its whole disk", "mine", "0", scriptedDevice},
		{"info lists none for it", "gone", "16 0", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, state := scriptedImage(t, map[string]string{"attach": "slices", "info": c.info, "detach": c.detach})
			at := t.TempDir()
			d.attach(t, at, true)
			if d.device != c.device {
				t.Fatalf("the attach recorded the whole disk %q, want %q", d.device, c.device)
			}
			if ok := d.detachNow(t); ok != (c.device != "") {
				t.Errorf("the detach succeeded %v; it said:\n%s", ok, d.said)
			}
			want := []string{"attach -plist -nobrowse -noautoopen -noverify -mountpoint " + at + " " + d.path, "info -plist", "detach -force " + cmp.Or(c.device, at)}
			if got := scriptedCalls(t, state); !slices.Equal(got, want) {
				t.Errorf("the scripted hdiutil answered %q, want %q", got, want)
			}
		})
	}
}
