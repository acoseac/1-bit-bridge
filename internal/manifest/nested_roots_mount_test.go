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
	// scripted marks an image scriptedImage made: a refused first attach fails the case.
	scripted bool
	// command makes the hdiutil command that runs args: the host's hdiutil,
	// or a scripted stand-in.
	command func(ctx context.Context, args ...string) *exec.Cmd
	// mounted is the folder the image is attached at, "" while it is not.
	mounted string
	// device is the whole disk the image's attach named, which its detach
	// detaches, "" while it is not attached or where none was found.
	device string
	failed bool                       // the last detach did not succeed, device kept
	said   string                     // what the last detach had to say
	sleep  func(time.Duration)        // time.Sleep, or a scripted case's
	probe  func(string) (bool, error) // mountedAt, or a scripted case's
	// logf logs what the helpers say: t.Logf, or a case's that keeps it too.
	logf func(format string, args ...any)
}

// holdersBound is the most a failure waits for lsof to list the holders (boundWithin).
const holdersBound, infoBound = 10 * time.Second, 30 * time.Second // infoBound: a look's, for hdiutil info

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
		command: func(ctx context.Context, args ...string) *exec.Cmd { return exec.CommandContext(ctx, hdiutil, args...) },
		sleep:   time.Sleep,
		probe:   mountedAt,
		logf:    t.Logf,
	}
	out, err := d.command(context.Background(), "create", "-quiet", "-size", "8m", "-fs", "HFS+", "-volname", "B651", d.path).CombinedOutput()
	if err != nil {
		t.Skipf("hdiutil refused to make a disk image: %v: %s", err, out)
	}
	d.detachAtEnd(t)
	return d
}

// detachAtEnd registers newDiskImage's detach at the test's end, a scripted image's too.
func (d *diskImage) detachAtEnd(t *testing.T) {
	t.Cleanup(func() {
		if d.device == "" && d.mounted == "" {
			return
		}
		if !d.detachNow(t) {
			d.logf("the image's detach at the test's end did not succeed:\n%s", d.said)
		}
	})
}

// attach mounts the image on the folder at (attachNow): a first attach hdiutil
// refuses skips the test, saying so, and a later one, or a scripted image's, fails it.
func (d *diskImage) attach(t *testing.T, at string, first bool) {
	t.Helper()
	if why, ok := d.attachNow(t, at, first); !ok && first && !d.scripted {
		t.Skipf("hdiutil refused to attach a disk image:\n%s", why)
	} else if !ok {
		t.Fatalf("hdiutil attach did not succeed:\n%s", why)
	}
}

// attachNow is attach's runs (retryBusy), why saying each and the holders, after the first busy
// run and where its failure fails the case; one done after busy runs is logged so. A
// plist naming no whole disk is logged, and the disk is the one hdiutil info
// lists for the image's file (listed); with none, the detach names the folder.
func (d *diskImage) attachNow(t *testing.T, at string, first bool) (why string, ok bool) {
	t.Helper()
	var plist []byte
	run := func() ([]byte, error) {
		var stdout, stderr bytes.Buffer
		cmd := d.command(context.Background(), "attach", "-plist", "-nobrowse", "-noautoopen", "-noverify", "-mountpoint", at, d.path)
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		plist = stdout.Bytes()
		return append(stderr.Bytes(), stdout.Bytes()...), err
	}
	attempts, wait, early := hdiutilAttempts, backoffWithin(t.Deadline, d.sleep), ""
	if first {
		attempts = 1
	}
	tries := retryBusy(attempts, run, hdiutilBusy, func(i int) bool {
		if i == 0 { // the holders right after the first busy run, before its wait
			early = "holders after run 1: " + d.holders(t, at)
		}
		return wait(i)
	})
	if why = describeAttempts(tries, early); tries[len(tries)-1].err != nil {
		if !first || d.scripted { // lsof where the failure fails the case: a skip waits for none
			why += d.holders(t, at)
		}
		return why, false
	} else if len(tries) > 1 {
		d.logf("hdiutil attach at %s done:\n%s", at, why)
	}
	d.mounted, d.failed = at, false
	device, err := wholeDisk(plist)
	if err != nil {
		devices, _, ierr := d.listed(t)
		if i := slices.IndexFunc(devices, wholeDiskNode.MatchString); i >= 0 {
			device = devices[i]
		}
		d.logf("hdiutil attach: %v: %s\nhdiutil info lists %q for its file (%v): the detach names %q, or the folder", err, plist, devices, ierr, device)
	}
	d.device = device
	return "", true
}

// detach unmounts the image and detaches its device (detachNow), leaving the
// folder it covered, and fails the test where it does not succeed.
func (d *diskImage) detach(t *testing.T) {
	t.Helper()
	if !d.detachNow(t) {
		t.Fatalf("hdiutil detach did not succeed:\n%s", d.said)
	}
}

// detachNow runs hdiutil detach -force on the image's whole disk, again while
// it answers busy (retryBusy) and info lists it as this image's (look, before
// each run after the first, or the first after a failed detach: a disk detached
// in the wait can be the next image's), done where a look before a run or after
// a gone device's failure after a busy run (hdiutilGone) finds the image gone.
// With no whole disk it runs once by the folder. said is every run, the holders
// after the first busy one beside it, and then every look.
func (d *diskImage) detachNow(t *testing.T) bool {
	t.Helper()
	target, attempts := d.device, hdiutilAttempts
	if target == "" {
		target, attempts = d.mounted, 1
	}
	owned, gone, looks, early := true, false, "", ""
	lookAt := func(when string) (owned, gone bool) { // every look kept, labelled with its run
		owned, gone, found := d.look(t)
		looks += "look " + when + ": " + found
		return owned, gone
	}
	if d.failed && d.device != "" {
		if owned, gone = lookAt("before run 1"); !owned {
			looks += "no detach run on " + d.device + "\n"
		}
	}
	var tries []attempt
	if owned {
		tries = retryBusy(attempts, func() ([]byte, error) {
			return d.command(context.Background(), "detach", "-force", target).CombinedOutput()
		}, hdiutilBusy, func(i int) bool {
			if i == 0 { // the holders right after the first busy run, before its wait
				early = "holders after run 1: " + d.holders(t, d.mounted)
			}
			if !backoffWithin(t.Deadline, d.sleep)(i) {
				return false
			}
			owned, gone = lookAt(fmt.Sprintf("after run %d", i+1))
			return owned
		})
	}
	done := !owned && gone
	if n := len(tries); owned && n > 0 {
		if done = tries[n-1].err == nil; n > 1 && hdiutilGone(tries[n-1]) {
			_, done = lookAt(fmt.Sprintf("after run %d", n))
		}
	}
	if d.said = describeAttempts(tries, early) + looks; !done {
		d.said += d.holders(t, d.mounted)
		d.failed = true
		return false
	} else if len(tries) != 1 || tries[0].err != nil {
		d.logf("hdiutil detach of %s done:\n%s", target, d.said)
	}
	d.mounted, d.device, d.failed = "", "", false
	return true
}

// look reads whose disk d.device is (listed): owned, this image's file's;
// gone, the file listed on no device and nothing mounted at the folder (probe).
func (d *diskImage) look(t *testing.T) (owned, gone bool, found string) {
	devices, named, err := d.listed(t)
	if err != nil {
		return false, false, err.Error() + "\n"
	}
	mounted, err := d.probe(d.mounted)
	owned, gone = slices.Contains(devices, d.device), !named && !mounted && err == nil
	return owned, gone, fmt.Sprintf("hdiutil info lists this image on %q, owning %s %v; a volume mounted %v (%v) at %s\n", devices, d.device, owned, mounted, err, d.mounted)
}

// listed is what hdiutil info -plist, run within infoBound (boundWithin),
// lists for this image's file (listedIn).
func (d *diskImage) listed(t *testing.T) (devices []string, named bool, err error) {
	b := boundWithin(t.Deadline, infoBound)
	g := min(time.Second, b/4) // Run's wait for a pipe a child of hdiutil holds open past the kill, inside b
	ctx, cancel := context.WithTimeout(context.Background(), b-g)
	defer cancel()
	var stdout, stderr bytes.Buffer
	cmd := d.command(ctx, "info", "-plist")
	cmd.Stdout, cmd.Stderr, cmd.WaitDelay = &stdout, &stderr, g
	if err := cmd.Run(); err != nil {
		return nil, false, fmt.Errorf("hdiutil info: %v, output %q", err, bytes.TrimSpace(append(stderr.Bytes(), stdout.Bytes()...)))
	}
	self, err := filepath.EvalSymlinks(d.path)
	if err != nil {
		return nil, false, err
	}
	return listedIn(stdout.Bytes(), self)
}

// mountedAt reports whether a volume is mounted at the folder p: whether p
// is on another device than the folder above it.
func mountedAt(p string) (bool, error) {
	var at, above syscall.Stat_t
	if err := syscall.Lstat(p, &at); err != nil {
		return false, err
	}
	if err := syscall.Lstat(filepath.Dir(filepath.Clean(p)), &above); err != nil {
		return false, err
	}
	return at.Dev != above.Dev, nil
}

// holders lists, for a failure's message, who holds the volume still mounted
// at the folder at (lsof +f takes a mounted file system's name), or, where
// none is, the image file. lsof runs within holdersBound, or half of what the
// test binary's deadline leaves if less, as listed runs info, and its own
// failure or timeout is said in its place: it never fails the case.
func (d *diskImage) holders(t *testing.T, at string) string {
	what, args := "the image file "+d.path, []string{"-nP", "--", d.path}
	if mounted, err := mountedAt(at); err == nil && mounted {
		what, args = "the volume mounted at "+at, []string{"-nP", "+f", "--", at}
	}
	lsof, err := exec.LookPath("lsof")
	if err != nil {
		return fmt.Sprintf("holders of %s: no lsof on this host: %v\n", what, err)
	}
	b := boundWithin(t.Deadline, holdersBound)
	g := min(time.Second, b/4) // CombinedOutput's wait for a pipe a child of lsof holds open past the kill, inside b
	ctx, cancel := context.WithTimeout(context.Background(), b-g)
	defer cancel()
	cmd := exec.CommandContext(ctx, lsof, args...)
	cmd.WaitDelay = g
	out, err := cmd.CombinedOutput()
	status := "exit status 0"
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		status = fmt.Sprintf("no answer within %v (%v)", b, err)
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
