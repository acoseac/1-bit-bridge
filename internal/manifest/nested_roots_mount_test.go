//go:build darwin

package manifest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
)

// B651's ninth round (Codex on round 8): a nested root held while its volume
// is away is watched again, once the volume is mounted over its bare folder,
// on the volume, never on the folder the mount covers. On kqueue fsnotify
// opens every entry of a folder it lists, the held root's bare folder among
// them, and its Add of the root reused that descriptor by path.
//
// A real mount, never a rename: a folder renamed over the bare one drops the
// bare folder's last link, which kqueue reports on the descriptor fsnotify
// keeps on it, and fsnotify then forgets the path, so its next Add opens a new
// descriptor and nothing shows. A mount covers the folder and reports nothing
// on it.

// diskImage is a disk image of a few megabytes, made and attached with
// hdiutil, which macOS lets any user run: the volume a test mounts on a folder
// and unmounts.
//
// Backlog B1046: the forced detach returned exit status 16, hdiutil's
// "Resource busy", on CI's macOS runner, twice, with nothing after the colon:
// its -quiet threw hdiutil's own words away, and the holder is unknown. So the
// detach and every attach but a case's first run again while hdiutil answers
// busy (retryBusy, hdiutil_retry_test.go), quiet no more, and a failure says
// every run's answer and the holders.
type diskImage struct {
	path string
	// command makes the hdiutil command that runs args: the host's hdiutil,
	// or a scripted stand-in.
	command func(args ...string) *exec.Cmd
	// mounted is the folder the image is attached at, "" while it is not.
	mounted string
	// device is the whole disk the image's attach named, which its detach
	// detaches, "" while it is not attached.
	device string
}

// holdersBound is how long a failure waits for lsof to list the holders.
const holdersBound = 10 * time.Second

// newDiskImage makes an image in a folder of its own, and detaches it, if it
// is still attached, when the test ends: after the watcher's join, which a
// test registers later, and before the temporary folders are removed, a
// detach that does not succeed logging every run's answer and the holders
// ahead of what their removal reports. A host whose hdiutil refuses to make
// one skips the test, saying so.
func newDiskImage(t *testing.T) *diskImage {
	t.Helper()
	hdiutil, err := exec.LookPath("hdiutil")
	if err != nil {
		t.Skipf("no hdiutil on this host, so no disk image to mount: %v", err)
	}
	d := &diskImage{
		path:    filepath.Join(t.TempDir(), "b651.dmg"),
		command: func(args ...string) *exec.Cmd { return exec.Command(hdiutil, args...) },
	}
	out, err := d.command("create", "-quiet", "-size", "8m", "-fs", "HFS+", "-volname", "B651", d.path).CombinedOutput()
	if err != nil {
		t.Skipf("hdiutil refused to make a disk image: %v: %s", err, out)
	}
	t.Cleanup(func() {
		if d.device == "" && d.mounted == "" {
			return
		}
		if why, ok := d.detachNow(t); !ok {
			t.Logf("the image's detach at the test's end did not succeed:\n%s", why)
		}
	})
	return d
}

// attach mounts the image on the folder at and records the whole disk its
// plist names. The first attach is tried once, and one that hdiutil refuses
// skips the test, saying so; a later one runs again while hdiutil answers busy
// (retryBusy), and one that does not succeed fails the test with every run's
// answer and the holders.
func (d *diskImage) attach(t *testing.T, at string, first bool) {
	t.Helper()
	var plist []byte
	run := func() ([]byte, error) {
		var stdout, stderr bytes.Buffer
		cmd := d.command("attach", "-plist", "-nobrowse", "-noautoopen", "-noverify", "-mountpoint", at, d.path)
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		plist = stdout.Bytes()
		return append(stderr.Bytes(), stdout.Bytes()...), err
	}
	if first {
		if out, err := run(); err != nil {
			t.Skipf("hdiutil refused to attach a disk image: %v: %s", err, out)
		}
	} else if tries := retryBusy(hdiutilAttempts, run, hdiutilBusy, backoffWithin(t.Deadline, time.Sleep)); tries[len(tries)-1].err != nil {
		t.Fatalf("hdiutil attach did not succeed:\n%s%s", describeAttempts(tries), d.holders(at))
	}
	d.mounted = at
	device, err := wholeDisk(plist)
	if err != nil {
		t.Fatalf("hdiutil attach: %v: %s", err, plist)
	}
	d.device = device
}

// detach unmounts the image and detaches its device (detachNow), leaving the
// folder it covered, and fails the test where it does not succeed.
func (d *diskImage) detach(t *testing.T) {
	t.Helper()
	if why, ok := d.detachNow(t); !ok {
		t.Fatalf("hdiutil detach did not succeed:\n%s", why)
	}
}

// detachNow runs hdiutil detach -force on the image's whole disk, again while
// it answers busy (retryBusy). hdiutil unmounts the volume and then detaches
// the device, either of which can answer busy, so the detach names the
// device, which a run after the unmount still finds, never the folder; and a
// run that fails otherwise after a busy one counts as done where hdiutil info
// lists the device no more and nothing is mounted at the folder
// (detachedAfterAll). ok says the image is detached, its records cleared;
// otherwise why holds every run's status and output, what that look found,
// and the holders.
func (d *diskImage) detachNow(t *testing.T) (why string, ok bool) {
	t.Helper()
	target := d.device
	if target == "" {
		// An attach whose plist named no whole disk: its folder.
		target = d.mounted
	}
	tries := retryBusy(hdiutilAttempts, func() ([]byte, error) {
		return d.command("detach", "-force", target).CombinedOutput()
	}, hdiutilBusy, backoffWithin(t.Deadline, time.Sleep))
	err := tries[len(tries)-1].err
	found := ""
	if err != nil && len(tries) > 1 && !hdiutilBusy(err) && d.device != "" {
		var gone bool
		if gone, found = d.detachedAfterAll(); gone {
			err = nil
		}
	}
	if err == nil {
		d.mounted, d.device = "", ""
		return "", true
	}
	return describeAttempts(tries) + found + d.holders(d.mounted), false
}

// detachedAfterAll answers whether a detach that failed after a busy run had
// detached the image after all: hdiutil info lists its device no more, and
// nothing is mounted at its folder. found says what it saw otherwise.
func (d *diskImage) detachedAfterAll() (gone bool, found string) {
	var stdout, stderr bytes.Buffer
	cmd := d.command("info", "-plist")
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return false, fmt.Sprintf("hdiutil info: %v, output %q\n", err, bytes.TrimSpace(append(stderr.Bytes(), stdout.Bytes()...)))
	}
	entries, err := plistDevEntries(stdout.Bytes())
	switch {
	case err != nil:
		return false, fmt.Sprintf("hdiutil info's plist: %v\n", err)
	case slices.Contains(entries, d.device):
		return false, fmt.Sprintf("hdiutil info still lists %s\n", d.device)
	}
	if mounted, err := mountedAt(d.mounted); err != nil || mounted {
		return false, fmt.Sprintf("hdiutil info lists %s no more, but a volume is mounted at %s, or that could not be read (%v)\n", d.device, d.mounted, err)
	}
	return true, ""
}

// mountedAt reports whether a volume is mounted at the folder p: whether p
// is on another device than the folder above it.
func mountedAt(p string) (bool, error) {
	var at, above syscall.Stat_t
	if err := syscall.Lstat(p, &at); err != nil {
		return false, err
	}
	if err := syscall.Lstat(filepath.Dir(p), &above); err != nil {
		return false, err
	}
	return at.Dev != above.Dev, nil
}

// holders lists, for a failure's message, who holds the volume still mounted
// at the folder at (lsof +f takes a mounted file system's name), or, where
// none is, the image file. lsof runs within holdersBound, and its own failure
// or timeout is said in its place: it never fails the case.
func (d *diskImage) holders(at string) string {
	what, args := "the image file "+d.path, []string{"-nP", "--", d.path}
	if mounted, err := mountedAt(at); err == nil && mounted {
		what, args = "the volume mounted at "+at, []string{"-nP", "+f", "--", at}
	}
	lsof, err := exec.LookPath("lsof")
	if err != nil {
		return fmt.Sprintf("holders of %s: no lsof on this host: %v\n", what, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), holdersBound)
	defer cancel()
	out, err := exec.CommandContext(ctx, lsof, args...).CombinedOutput()
	status := "exit status 0"
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		status = fmt.Sprintf("no answer within %v (%v)", holdersBound, err)
	case errors.As(err, &exit) && exit.ExitCode() == 1 && len(bytes.TrimSpace(out)) == 0:
		status = "exit status 1 with no output: no holder this unprivileged user can see"
	case err != nil:
		status = err.Error()
	}
	return fmt.Sprintf("holders of %s (lsof %s): %s, output %q\n", what, strings.Join(args, " "), status, bytes.TrimSpace(out))
}

// fileID is a file's device and inode number.
type fileID struct{ dev, ino uint64 }

func fileIDOf(t *testing.T, p string) fileID {
	t.Helper()
	var st syscall.Stat_t
	if err := syscall.Lstat(p, &st); err != nil {
		t.Fatal(err)
	}
	return fileID{uint64(st.Dev), st.Ino}
}

// openFilesOn is how many descriptors this process holds open on the file id:
// those /dev/fd names whose device and inode are its. A descriptor closed
// between the listing and its stat is skipped.
func openFilesOn(t *testing.T, id fileID) int {
	t.Helper()
	d, err := os.Open("/dev/fd")
	if err != nil {
		t.Fatal(err)
	}
	names, err := d.Readdirnames(-1)
	_ = d.Close()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, name := range names {
		fd, err := strconv.Atoi(name)
		if err != nil {
			continue
		}
		var st syscall.Stat_t
		if syscall.Fstat(fd, &st) != nil {
			continue
		}
		if (fileID{uint64(st.Dev), st.Ino}) == id {
			n++
		}
	}
	return n
}

// eventNames records the base name of every event the watcher handled
// (afterEventForTests, on Run's goroutine).
type eventNames struct {
	mu   sync.Mutex
	seen map[string]bool
}

func (e *eventNames) note(ev fsnotify.Event) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.seen[filepath.Base(ev.Name)] = true
}

// both reports, at one moment, whether events named a and b were handled.
func (e *eventNames) both(a, b string) (bool, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.seen[a], e.seen[b]
}

// TestTheWatcherWatchesAHeldNestedRootOnTheVolumeMountedOverItsBareFolder: a
// root nested in another, music/usb/library, is a volume of its own, a disk
// image here; indexed while it was mounted, it is unmounted before the watcher
// starts, so the watcher holds it and the walk of the outer root passes over
// its bare folder, which kqueue's listing of music/usb opens all the same.
// Once the volume is mounted over that folder again, the watcher watches the
// root on the volume: it holds nothing open on the folder the volume covers,
// and a file made directly under the mounted root is seen, ahead of one made
// after it in a folder below. Watched on the covered folder, the root missed
// the first while its folders, opened through the path, saw the second, and
// the check of the roots' own watches found the root's path registered.
func TestTheWatcherWatchesAHeldNestedRootOnTheVolumeMountedOverItsBareFolder(t *testing.T) {
	dir := t.TempDir()
	outer := filepath.Join(dir, "music")
	inner := filepath.Join(outer, "usb", "library")
	writeTracks(t, filepath.Join(outer, "Artist", "Album", "01.flac"))
	if err := os.MkdirAll(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	img := newDiskImage(t)
	img.attach(t, inner, true)
	writeTracks(t, filepath.Join(inner, "Band", "Record", "01.flac"))
	store := openStoreIn(t, dir)
	scanner := NewScanner([]string{outer, inner}, store, "")
	if _, err := scanner.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	mustHoldRows(t, store, "music/usb/library/Band/Record/01.flac", "library/Band/Record/01.flac")
	img.detach(t)
	bare := fileIDOf(t, inner)
	mustReadAsNotMounted(t, scanner, inner)

	w, err := NewWatcher(scanner, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if w.fds == nil {
		t.Fatal("premise: fsnotify does not watch through kqueue on this host")
	}
	w.recheckFirst, w.recheckMax, w.rootCheckEvery = 20*time.Millisecond, 100*time.Millisecond, 20*time.Millisecond
	held, resumed := make(chan string, 8), make(chan string, 8)
	w.afterHoldForTests = func(root string) { held <- root }
	w.afterResumeForTests = func(root string) { resumed <- root }
	events := &eventNames{seen: make(map[string]bool)}
	w.afterEventForTests = events.note
	startWatcher(t, w)
	if got := waitForRoot(t, held, "the watcher never held the nested root"); got != inner {
		t.Fatalf("the watcher held %q, want %q", got, inner)
	}
	if openFilesOn(t, bare) == 0 {
		t.Fatalf("premise: the walk of %s holds nothing open on %s's bare folder", outer, inner)
	}

	img.attach(t, inner, false)
	if got := waitForRoot(t, resumed, "the watcher never watched the nested root again once its volume was mounted"); got != inner {
		t.Fatalf("the watcher watched %q again, want %q", got, inner)
	}
	if n := openFilesOn(t, bare); n != 0 {
		t.Errorf("the watcher still holds %d open file(s) on the folder the volume covers at %s", n, inner)
	}
	// Made in this order: the root's own event comes ahead of the one below
	// it, so the second without the first means the first is not coming.
	const atRoot, below = "b651-at-root.flac", "b651-below.flac"
	writeTracks(t, filepath.Join(inner, atRoot))
	writeTracks(t, filepath.Join(inner, "Band", "Record", below))
	watchWaitUntil(t, func() bool {
		sawRoot, _ := events.both(atRoot, below)
		return sawRoot
	}, func() string {
		if sawRoot, sawBelow := events.both(atRoot, below); sawBelow && !sawRoot {
			return "it saw the file made after it in a folder below, so the root's own watch is not on the mounted volume"
		}
		return ""
	}, "the watcher saw no event for a file made directly under the nested root once its volume was mounted again")
}
