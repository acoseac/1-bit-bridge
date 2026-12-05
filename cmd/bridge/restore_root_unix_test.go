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

// TestRestoreReadsNoPIDFromANamedPipe: a named pipe at server.pid is no pid,
// and no wait. Red at 88e5f933; the test's own open for writing ends it.
func TestRestoreReadsNoPIDFromANamedPipe(t *testing.T) {
	i, _, _ := rrNew(t)
	pipe := filepath.Join(i.d1, serverPIDFileName)
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Skipf("no named pipe can be made here: %v", err)
	}
	rrBusy(t, i.d1, serveLockFileName, true)
	done := make(chan [3]string, 1)
	go func() {
		code, out, errOut := runRestoreAsking(t, i)
		done <- [3]string{string(rune('0' + code)), out, errOut}
	}()
	var a [3]string
	select {
	case a = <-done:
	case <-time.After(10 * time.Second):
		if w, err := os.OpenFile(pipe, os.O_WRONLY, 0); err == nil {
			_ = w.Close()
		}
		a = <-done
		t.Fatalf("bridge restore waited on the named pipe at server.pid for 10 s\n%s", a[2])
	}
	ddRefused(t, int(a[0][0]-'0'), a[1], a[2], "", "another bridge serve is already running")
	if strings.Contains(a[2], "(pid") {
		t.Errorf("a pid was read from a named pipe:\n%s", a[2])
	}
}

// rrOwners is what a simulated root saw for server.lock; fail answers its first chown.
type rrOwners struct {
	mu      sync.Mutex
	lookups []string
	given   []os.FileInfo
	asked   [][2]int
}

func rrSimulate(t *testing.T, d1 string, fail func() error) *rrOwners {
	d1fi, _ := os.Stat(d1)
	o := &rrOwners{}
	t.Cleanup(fsutil.SimulateRootInForTest(4242, 4343, func(r *os.Root, dst string) {
		where := "by path"
		if r != nil {
			where = "another root"
			if fi, err := r.Stat("."); err == nil && os.SameFile(fi, d1fi) {
				where = "D1's root"
			}
		}
		if filepath.Base(dst) == serveLockFileName {
			o.mu.Lock()
			o.lookups = append(o.lookups, where)
			o.mu.Unlock()
		}
	}, func(f *os.File, dst string, uid, gid int) error {
		if filepath.Base(dst) != serveLockFileName {
			return nil
		}
		fi, _ := f.Stat()
		o.mu.Lock()
		first := len(o.asked) == 0
		o.given, o.asked = append(o.given, fi), append(o.asked, [2]int{uid, gid})
		o.mu.Unlock()
		if first && fail != nil {
			return fail()
		}
		return nil
	}))
	return o
}

// TestRestoreMakesItsLockFileInItsRootWithTheOwnerItsRootGives: as root
// (simulated), D1's root's owner on D1's 0600 file, whatever the name says.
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
		t.Fatalf("D1's server.lock: %v, %v; want it there, 0600", err, fi)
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

// TestRestoreLeavesEveryLockFileItCouldNotGiveAway: as root (simulated), a
// refused chown removes the private name alone, never a published file.
func TestRestoreLeavesEveryLockFileItCouldNotGiveAway(t *testing.T) {
	refused := errors.New("b1167 chown refused")
	for _, published := range []bool{false, true} {
		t.Run(map[bool]string{false: "D2's lock file", true: "a lock file another opener published"}[published], func(t *testing.T) {
			i, link, d2 := rrNew(t)
			d2Lock := filepath.Join(d2, serveLockFileName)
			ddWrite(t, d2Lock, "d2's own lock")
			before, _ := os.Stat(d2Lock)
			var winner *os.File
			rrSimulate(t, i.d1, func() error {
				if published {
					var err error
					if winner, err = fsutil.OpenLockFile(i.d1, serveLockFileName); err == nil {
						err = fsutil.TryLock(winner)
					}
					if err != nil {
						t.Errorf("the other opener: %v", err)
					}
				}
				return refused
			})
			if !published {
				rrHook(t, func(phase, at string, _ *os.Root) error {
					if phase == "lock" && at == "open" {
						rrRelink(t, link, d2)
					}
					return nil
				})
			}
			code, out, errOut := runRestoreYes(t, i.cfg, i.snap)
			ddRefused(t, code, out, errOut, "", "give server.lock to uid 4242 gid 4343", refused.Error())
			if after, err := os.Stat(d2Lock); err != nil || !os.SameFile(before, after) || string(readFileT(t, d2Lock)) != "d2's own lock" {
				t.Errorf("D2's lock file was replaced or changed: %v", err)
			}
			if published {
				if winner == nil {
					t.Fatal("no other opener ran at the chown")
				}
				held, err := winner.Stat()
				defer func() { _ = winner.Close() }()
				now, nerr := os.Stat(filepath.Join(i.d1, serveLockFileName))
				if err != nil || nerr != nil || !os.SameFile(held, now) || !rrBusy(t, i.d1, serveLockFileName, false) {
					t.Errorf("the published lock file is not the held one its opener holds: %v, %v", err, nerr)
				}
			}
			if left, _ := filepath.Glob(filepath.Join(i.d1, "."+serveLockFileName+".*")); len(left) != 0 {
				t.Errorf("a private name was left in the data dir: %v", left)
			}
		})
	}
}
