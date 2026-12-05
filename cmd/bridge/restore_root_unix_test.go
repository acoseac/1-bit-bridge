//go:build !windows

package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// TestRestoreReadsNoPIDFromANamedPipe: beside a holder of D1's lock, a named
// pipe at server.pid is no pid, and restore refuses at once rather than wait
// for a writer. Red at 88e5f933, whose read waited; the test's own write to
// the pipe ends that wait so the command is joined.
func TestRestoreReadsNoPIDFromANamedPipe(t *testing.T) {
	i, _, _ := rrNew(t)
	pipe := filepath.Join(i.d1, serverPIDFileName)
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Skipf("no named pipe can be made here: %v", err)
	}
	f, err := fsutil.OpenLockFile(i.d1, serveLockFileName)
	if err == nil {
		err = fsutil.TryLock(f)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fsutil.Unlock(f); _ = f.Close() })
	type answer struct {
		code        int
		out, errOut string
	}
	done := make(chan answer, 1)
	go func() {
		code, out, errOut := runRestoreAsking(t, i)
		done <- answer{code, out, errOut}
	}()
	var a answer
	select {
	case a = <-done:
	case <-time.After(10 * time.Second):
		w, err := os.OpenFile(pipe, os.O_WRONLY, 0)
		if err == nil {
			_ = w.Close()
		}
		a = <-done
		t.Fatalf("bridge restore waited on the named pipe at server.pid for 10 s\nstderr:\n%s", a.errOut)
	}
	ddRefused(t, a.code, a.out, a.errOut, "", "another bridge serve is already running")
	if strings.Contains(a.errOut, "(pid") {
		t.Errorf("a pid was read from a named pipe:\n%s", a.errOut)
	}
}

// rrOwners records, under a simulated root, each owner lookup and chown made
// for server.lock: by which root (D1's, another, or none: by path) and of which
// file, with the owner asked for.
type rrOwners struct {
	mu      sync.Mutex
	lookups []string
	given   []os.FileInfo
	asked   [][2]int
	nested  bool
}

func rrSimulate(t *testing.T, d1 string, fail func(o *rrOwners) error) *rrOwners {
	t.Helper()
	d1fi, err := os.Stat(d1)
	if err != nil {
		t.Fatal(err)
	}
	o := &rrOwners{}
	t.Cleanup(fsutil.SimulateRootInForTest(4242, 4343, func(r *os.Root, dst string) {
		if filepath.Base(dst) != serveLockFileName {
			return
		}
		where := "by path"
		if fi, err := statRoot(r); err == nil {
			where = "another root"
			if os.SameFile(fi, d1fi) {
				where = "D1's root"
			}
		}
		o.mu.Lock()
		o.lookups = append(o.lookups, where)
		o.mu.Unlock()
	}, func(f *os.File, dst string, uid, gid int) error {
		if filepath.Base(dst) != serveLockFileName {
			return nil
		}
		fi, err := f.Stat()
		o.mu.Lock()
		if err == nil {
			o.given = append(o.given, fi)
		}
		o.asked = append(o.asked, [2]int{uid, gid})
		first := !o.nested
		o.nested = true
		o.mu.Unlock()
		if first && fail != nil {
			return fail(o)
		}
		return nil
	}))
	return o
}

// statRoot is r's directory's Stat, or an error for a lookup made by path.
func statRoot(r *os.Root) (os.FileInfo, error) {
	if r == nil {
		return nil, fs.ErrInvalid
	}
	return r.Stat(".")
}

// TestRestoreMakesItsLockFileInItsRootWithTheOwnerItsRootGives: run as root
// (simulated) while the data dir's name led to D2 from before the lock
// file's open, restore looks the owner up through D1's root and gives it to
// the file it then holds there, 0600, and makes nothing in D2. Red at
// 88e5f933, whose lookup and create followed the name to D2.
func TestRestoreMakesItsLockFileInItsRootWithTheOwnerItsRootGives(t *testing.T) {
	i, link, d2 := rrNew(t)
	o := rrSimulate(t, i.d1, nil)
	rrHook(t, func(phase, at string, _ *os.Root) error {
		if phase == "lock" && at == "open" {
			rrRelink(t, link, d2)
		}
		return nil
	})
	code, out, errOut := runRestoreYes(t, i.cfg, i.snap)
	ddRefused(t, code, out, errOut, "", "is no longer the directory this restore locked")
	fi, err := os.Lstat(filepath.Join(i.d1, serveLockFileName))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("D1's server.lock: %v, mode %v; want it there, 0600", err, fi)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if strings.Join(o.lookups, ",") != "D1's root" || len(o.given) != 1 || !os.SameFile(o.given[0], fi) || o.asked[0] != [2]int{4242, 4343} {
		t.Errorf("owner looked up %v, given to D1's server.lock %v, asked %v; want once through D1's root, to that file, 4242:4343",
			o.lookups, len(o.given) == 1 && os.SameFile(o.given[0], fi), o.asked)
	}
	if _, err := os.Lstat(filepath.Join(d2, serveLockFileName)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the restore made a lock file in D2: %v", err)
	}
}

// TestRestoreLeavesEveryLockFileItCouldNotGiveAway: run as root (simulated),
// a chown refused while D1's lock file is prepared refuses the restore saying
// so, removes its private name alone, and leaves D2's lock file as it was
// and a lock file another opener published meanwhile in place and held.
// Red at 88e5f933, which made the file at its name, then unlinked it.
func TestRestoreLeavesEveryLockFileItCouldNotGiveAway(t *testing.T) {
	refused := errors.New("b1167 chown refused")
	t.Run("D2's lock file", func(t *testing.T) {
		i, link, d2 := rrNew(t)
		rrWrite(t, filepath.Join(d2, serveLockFileName), "d2's own lock")
		before, err := os.Stat(filepath.Join(d2, serveLockFileName))
		if err != nil {
			t.Fatal(err)
		}
		rrSimulate(t, i.d1, func(*rrOwners) error { return refused })
		rrHook(t, func(phase, at string, _ *os.Root) error {
			if phase == "lock" && at == "open" {
				rrRelink(t, link, d2)
			}
			return nil
		})
		code, out, errOut := runRestoreYes(t, i.cfg, i.snap)
		ddRefused(t, code, out, errOut, "", "give server.lock to uid 4242 gid 4343", refused.Error())
		after, err := os.Stat(filepath.Join(d2, serveLockFileName))
		if err != nil || !os.SameFile(before, after) || string(readFileT(t, filepath.Join(d2, serveLockFileName))) != "d2's own lock" {
			t.Errorf("D2's lock file was replaced or changed: %v", err)
		}
		rrNoPrivateNames(t, i.d1)
	})
	t.Run("a lock file another opener published", func(t *testing.T) {
		i, _, _ := rrNew(t)
		var winner *os.File
		rrSimulate(t, i.d1, func(*rrOwners) error {
			f, err := fsutil.OpenLockFile(i.d1, serveLockFileName)
			if err == nil {
				err = fsutil.TryLock(f)
			}
			if err != nil {
				t.Errorf("the other opener: %v", err)
			}
			winner = f
			return refused
		})
		code, out, errOut := runRestoreYes(t, i.cfg, i.snap)
		ddRefused(t, code, out, errOut, "", refused.Error())
		if winner == nil {
			t.Fatal("no other opener ran at the chown")
		}
		t.Cleanup(func() { _ = winner.Close() })
		held, err := winner.Stat()
		now, nerr := os.Stat(filepath.Join(i.d1, serveLockFileName))
		if err != nil || nerr != nil || !os.SameFile(held, now) {
			t.Errorf("the published lock file is not the one its opener holds: %v, %v", err, nerr)
		}
		if !rrBusy(t, i.d1, serveLockFileName) {
			t.Error("a third opener took D1's lock beside the opener holding it")
		}
		rrNoPrivateNames(t, i.d1)
	})
}

// rrNoPrivateNames fails the test for a private lock file name left in dir.
func rrNoPrivateNames(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "."+serveLockFileName+".") {
			t.Errorf("a private name was left in the data dir: %s", e.Name())
		}
	}
}

// TestRestoreSaysItCannotOpenADataDirItMayNotRead: a data dir this user may
// not open refuses before its lock file, saying the probe and the permission.
func TestRestoreSaysItCannotOpenADataDirItMayNotRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens a directory whatever its mode")
	}
	i := ddNew(t, "conf/bridge.yaml")
	i.capture(t, i.yaml("dataDir: "+i.d1+"\n", "captured"), true, i.d1)
	if err := os.Chmod(i.d1, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(i.d1, 0o700) })
	n := rrCounting(t, nil)
	code, out, errOut := runRestoreYes(t, i.cfg, i.snap)
	ddRefused(t, code, out, errOut, "", "could not be opened "+probeBeforeLock+", permission denied")
	if got := n.of("lock/open"); got != 0 {
		t.Errorf("the lock file was opened %d times past a data dir that could not be opened", got)
	}
}
