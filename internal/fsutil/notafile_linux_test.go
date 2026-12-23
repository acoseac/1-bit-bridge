//go:build linux

package fsutil_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/fsutil/fsutiltest"
)

// leaseHeld is how long the test's lease outlives OpenAsFile's first open.
const leaseHeld = 300 * time.Millisecond

// writeLease writes a file at p, takes a write lease on it and returns what
// lets the lease go.
//
// The lease is this process's own: a lease is held by an open file, and an
// open from the same process breaks it like any other. Taking one needs the
// file to be the caller's and leases enabled (fs.leases-enable); a host that
// refuses skips.
func writeLease(t *testing.T, p string) (release func() error) {
	t.Helper()
	if err := os.WriteFile(p, []byte("fLaC"), 0o644); err != nil {
		t.Fatal(err)
	}
	holder, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Close() })
	rc, err := holder.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	setLease := func(kind int) (setErr error) {
		if err := rc.Control(func(fd uintptr) { _, setErr = unix.FcntlInt(fd, unix.F_SETLEASE, kind) }); err != nil {
			return err
		}
		return setErr
	}
	if err := setLease(unix.F_WRLCK); err != nil {
		t.Skipf("this host refuses a write lease here: %v", err)
	}
	return func() error { return setLease(unix.F_UNLCK) }
}

// TestOpenAsFileWaitsOutALeaseBreakAsAPlainOpenDoes: while another open
// holds a write lease on a file (Samba's kernel oplocks take one, an NFS
// server's delegation another), a nonblocking open of it fails with
// EWOULDBLOCK, where a plain open waits for the lease to be broken. OpenAsFile
// answers that failure with the plain open, so a file under a lease is
// served after the break, as it always was, and not refused with a 500.
func TestOpenAsFileWaitsOutALeaseBreakAsAPlainOpenDoes(t *testing.T) {
	p := filepath.Join(t.TempDir(), "01 Track.flac")
	letGo := writeLease(t, p)
	type release struct {
		at  time.Time
		err error
	}
	released := make(chan release, 1)
	go func() {
		time.Sleep(leaseHeld)
		// Releasing the lease completes the break the open started.
		at := time.Now()
		released <- release{at, letGo()}
	}()

	f, _, err := fsutil.OpenAsFile(p)
	opened := time.Now()
	// Wait for the release before anything can end the test, so the
	// goroutine never outlives it.
	rel := <-released
	if rel.err != nil {
		t.Errorf("releasing the lease: %v", rel.err)
	}
	if err != nil {
		t.Fatalf("OpenAsFile under a lease: %v; want it opened once the lease is broken", err)
	}
	_ = f.Close()
	if opened.Before(rel.at) {
		t.Errorf("opened %v before the lease was released; want it to wait for the break", rel.at.Sub(opened))
	}
}

// TestOpenAsFileInRefusesAFileUnderALease: opened through a root, a file under
// a lease is refused with the nonblocking open's EWOULDBLOCK. The plain open
// that waits the lease out, which gets the file here once the lease is let go,
// would wait for a writer where a named pipe has the name by then.
func TestOpenAsFileInRefusesAFileUnderALease(t *testing.T) {
	dir := t.TempDir()
	letGo := writeLease(t, filepath.Join(dir, "01 Track.flac"))
	root, err := fsutil.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	defer time.AfterFunc(fsutiltest.ServeBound, func() { _ = letGo() }).Stop()
	f, _, err := fsutil.OpenAsFileIn(root, "01 Track.flac")
	if f != nil {
		_ = f.Close()
	}
	if !errors.Is(err, unix.EWOULDBLOCK) {
		t.Errorf("OpenAsFileIn under a lease = %v; want its EWOULDBLOCK, with no wait", err)
	}
}
