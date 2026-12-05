package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/backup"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// rrHook installs fn as restore's probe hook for the test.
func rrHook(t *testing.T, fn func(phase, at string, r *os.Root) error) {
	t.Helper()
	restoreProbeHook.Store(&fn)
	t.Cleanup(func() { restoreProbeHook.Store(nil) })
}

// rrRelink makes link lead to target: a symlink, a junction on Windows.
// Safe on any goroutine.
func rrRelink(t *testing.T, link, target string) {
	err := os.Remove(link)
	if err == nil && runtime.GOOS == "windows" {
		var out []byte
		if out, err = exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
			err = fmt.Errorf("%v: %s", err, out)
		}
	} else if err == nil {
		err = os.Symlink(target, link)
	}
	if err != nil {
		t.Errorf("repoint %s to %s: %v", link, target, err)
	}
}

// rrNew is ddNew's install whose configs reach its data dir d1 through link,
// beside d2, another install's data dir.
func rrNew(t *testing.T) (i *ddInstall, link, d2 string) {
	t.Helper()
	i = ddNew(t, "conf/bridge.yaml")
	link, d2 = filepath.Join(i.base, "link"), filepath.Join(i.base, "d2")
	ddOther(t, d2, false)
	linkCacheDirOrSkip(t, i.d1, link)
	i.capture(t, i.yaml("dataDir: "+link+"\n", "captured"), true, link)
	return i, link, d2
}

// rrBusy reports whether name's lock in dir is held by another open, trying it
// through an open of its own.
func rrBusy(t *testing.T, dir, name string) bool {
	t.Helper()
	f, err := fsutil.OpenLockFile(dir, name)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	switch err := fsutil.TryLock(f); {
	case err == nil:
		_ = fsutil.Unlock(f)
		return false
	case errors.Is(err, fsutil.ErrLocked):
		return true
	default:
		t.Fatal(err)
		return false
	}
}

// rrCount counts the probe hook's calls by phase and step, and runs fn too.
type rrCount struct {
	mu sync.Mutex
	n  map[string]int
}

func rrCounting(t *testing.T, fn func(phase, at string, r *os.Root) error) *rrCount {
	c := &rrCount{n: map[string]int{}}
	rrHook(t, func(phase, at string, r *os.Root) error {
		c.mu.Lock()
		c.n[phase+"/"+at]++
		c.mu.Unlock()
		if fn != nil {
			return fn(phase, at, r)
		}
		return nil
	})
	return c
}

func (c *rrCount) of(key string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n[key]
}

// rrWrite writes body at path.
func rrWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// runRestoreAsking runs bridge restore without --yes, nothing on its input.
func runRestoreAsking(t *testing.T, i *ddInstall) (int, string, string) {
	t.Helper()
	var stdout, stderr strings.Builder
	code := restoreCmd(context.Background(), []string{"--config", i.cfg, i.snap}, strings.NewReader(""), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// TestRestoreHoldsTheLockOfTheDirectoryItsRootHolds (backlog B1167's second
// round): the data dir's name led to D2 while its lock file was opened and
// back to D1 before the check that follows the lock; restore holds D1's
// server.lock and leaves D2's free. Red at 88e5f933, which opened the lock
// file by the name and held D2's while both identity samples read D1.
func TestRestoreHoldsTheLockOfTheDirectoryItsRootHolds(t *testing.T) {
	i, link, d2 := rrNew(t)
	rrHook(t, func(phase, at string, _ *os.Root) error {
		switch {
		case phase == "lock" && at == "open":
			rrRelink(t, link, d2)
		case phase == probeLocked && at == "begin":
			rrRelink(t, link, i.d1)
		}
		return nil
	})
	var d1Busy, d2Busy bool
	code, out, errOut := ddAsk(t, i, func() { d1Busy, d2Busy = rrBusy(t, i.d1, serveLockFileName), rrBusy(t, d2, serveLockFileName) })
	if !d1Busy || d2Busy {
		t.Errorf("while restore held its lock: D1's server.lock busy %v, D2's %v; want D1's alone\nexit %d\nstdout:\n%s\nstderr:\n%s", d1Busy, d2Busy, code, out, errOut)
	}
}

// TestRestoreRefusesADataDirThatMovedOnceItsLockWasTaken: the name moved to D2
// once D1's lock was taken and stayed: refused in the acquisition's own words
// before the prompt and the first store hold, which would make D2's
// bridge.db-open.lock, and D1's lock free once it returns.
func TestRestoreRefusesADataDirThatMovedOnceItsLockWasTaken(t *testing.T) {
	i, link, d2 := rrNew(t)
	rrHook(t, func(phase, at string, _ *os.Root) error {
		if phase == probeLocked && at == "begin" {
			rrRelink(t, link, d2)
		}
		return nil
	})
	code, out, errOut := runRestoreAsking(t, i)
	ddRefused(t, code, out, errOut, "", "is no longer the directory this restore locked", probeLocked)
	if strings.Contains(errOut, "Type 'yes'") {
		t.Errorf("the restore asked before it refused:\n%s", errOut)
	}
	if _, err := os.Lstat(manifest.StoreOpenLockPath(manifest.DefaultDBPath(d2))); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the restore held a store through the moved name: %v", err)
	}
	if rrBusy(t, i.d1, serveLockFileName) {
		t.Error("D1's server.lock is still held once the restore returned")
	}
}

// TestRestoreReadsTheHoldersPIDInTheDirectoryItsRootHolds: beside a holder of
// D1's lock, restore names the pid D1's server.pid holds, read in its root (a
// regular file alone: a link out gives none), with no prompt and no check
// after a lock it did not take. Red at 88e5f933, which read the pid by the
// name moved to D2, followed the link, and checked the path again.
func TestRestoreReadsTheHoldersPIDInTheDirectoryItsRootHolds(t *testing.T) {
	for _, c := range []struct {
		name, want string
		link       bool
	}{
		{"a pid file in each data dir", "(pid 111, from server.pid)", false},
		{"a pid file that is a link out of the data dir", "another bridge serve is already running", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			i, link, d2 := rrNew(t)
			rrWrite(t, filepath.Join(d2, serverPIDFileName), "222")
			pid := filepath.Join(i.d1, serverPIDFileName)
			if c.link {
				rrWrite(t, filepath.Join(i.base, "outside-pid"), "333")
				if err := os.Symlink(filepath.Join(i.base, "outside-pid"), pid); err != nil {
					t.Skipf("no file link can be made here: %v", err)
				}
			} else {
				rrWrite(t, pid, "111")
			}
			f, err := fsutil.OpenLockFile(i.d1, serveLockFileName)
			if err == nil {
				err = fsutil.TryLock(f)
			}
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = fsutil.Unlock(f); _ = f.Close() })
			n := rrCounting(t, func(phase, at string, _ *os.Root) error {
				if phase == "lock" && at == "held" && !c.link {
					rrRelink(t, link, d2)
				}
				return nil
			})
			code, out, errOut := runRestoreAsking(t, i)
			ddRefused(t, code, out, errOut, "", c.want, "is already running on the data dir")
			for _, bad := range []string{"222", "333", "Type 'yes'"} {
				if strings.Contains(errOut, bad) || (c.link && strings.Contains(errOut, "(pid")) {
					t.Errorf("the refusal says %q or a pid it should not:\n%s", bad, errOut)
				}
			}
			if got := n.of(probeLocked + "/begin"); got != 0 {
				t.Errorf("the path was checked %d times after a lock that was not taken", got)
			}
		})
	}
}

// rrParked runs bridge restore --yes over i with the probe phase parked as it
// begins, stops it where stop, and requires its refusal within 5 s while the
// probe is still parked, b intact and D1's server and store locks free; its
// cleanup lets the probe go, joins it and the command, and asks again.
func rrParked(t *testing.T, i *ddInstall, b ddBaseline, phase string, stop bool, want string) {
	t.Helper()
	entered, release, ended, finished := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	var in, out sync.Once
	rrHook(t, func(p, at string, _ *os.Root) error {
		switch {
		case p != phase:
		case at == "begin":
			in.Do(func() { close(entered) })
			<-release
		case at == "end":
			out.Do(func() { close(ended) })
		}
		return nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	var stdout, stderr safeBuffer
	done := make(chan int, 1)
	go func() {
		defer close(finished)
		done <- restoreCmd(ctx, []string{"--config", i.cfg, "--yes", i.snap}, strings.NewReader(""), &stdout, &stderr)
	}()
	drainLoopOnCleanup(t, cancel, finished, "the restore whose probe was parked")
	t.Cleanup(func() {
		close(release)
		joins := map[string]<-chan struct{}{"the command": finished}
		select {
		case <-entered:
			joins["the probe"] = ended
		default:
		}
		for what, ch := range joins {
			select {
			case <-ch:
			case <-time.After(30 * time.Second):
				t.Errorf("%s did not end within 30 s of the probe's release", what)
			}
		}
		b.require(t, "once the probe was let go")
	})
	select {
	case <-entered:
	case code := <-done:
		t.Fatalf("bridge restore answered %d before its probe %s\nstderr:\n%s", code, phase, stderr.String())
	case <-time.After(30 * time.Second):
		t.Fatalf("bridge restore never made its probe %s", phase)
	}
	if stop {
		cancel()
	}
	var code int
	select {
	case code = <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("bridge restore did not answer within 5 s while its probe %s was parked", phase)
	}
	ddRefused(t, code, stdout.String(), stderr.String(), "", phase, want, "Nothing was restored")
	b.require(t, "with the probe parked")
	for _, name := range []string{serveLockFileName, filepath.Base(manifest.StoreOpenLockPath(manifest.DefaultDBPath(i.d1)))} {
		if rrBusy(t, i.d1, name) {
			t.Errorf("D1's %s is still held while the probe is parked", name)
		}
	}
	select {
	case <-ended:
		t.Error("the probe ended before it was let go")
	default:
	}
}

// TestRestoreAnswersWithinItsBoundWhileAProbeOfItsDataDirIsParked: each probe
// of the data dir, before the lock, once it is taken and after the
// confirmation, stalled as its worker begins, refuses the restore at its
// context's stop and at its own bound, nothing written, the locks let go. Red
// at 88e5f933, whose probes ran on the command's goroutine.
func TestRestoreAnswersWithinItsBoundWhileAProbeOfItsDataDirIsParked(t *testing.T) {
	for _, phase := range []string{probeBeforeLock, probeLocked, probeAsked} {
		for _, stop := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, stopped %v", phase, stop), func(t *testing.T) {
				prev := dataDirProbeWait
				t.Cleanup(func() { dataDirProbeWait = prev })
				want := "stopped before it answered"
				if !stop {
					dataDirProbeWait, want = 300*time.Millisecond, "did not answer within"
				}
				i := ddNew(t, "conf/bridge.yaml")
				i.capture(t, i.yaml("dataDir: "+i.d1+"\n", "captured"), true, i.d1)
				rrParked(t, i, ddArm(t, i, filepath.Join(i.base, "d2")), phase, stop, want)
			})
		}
	}
}

// rrClosedErr is what a closed root answers a Stat with.
func rrClosedErr(t *testing.T) error {
	r, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Close()
	_, err = r.Stat(".")
	return err
}

// rrRequireClosed fails the test unless r answers as a closed root does.
func rrRequireClosed(t *testing.T, r *os.Root, ref error) {
	t.Helper()
	if r == nil {
		t.Fatal("the first probe never opened a root")
	}
	_, err := r.Stat(".")
	if err == nil || ref == nil || errors.Is(err, os.ErrClosed) != errors.Is(ref, os.ErrClosed) {
		t.Errorf("the probe's root answers %v, a closed root %v", err, ref)
	}
}

// TestRestoreClosesEveryRootItOpensOnItsDataDir: a root the first probe opened
// after, or handed over as, its caller gave up is closed by the probe itself,
// and the root restore keeps serves every later check, the snapshot config's
// lookup included, and is closed once the command returns.
func TestRestoreClosesEveryRootItOpensOnItsDataDir(t *testing.T) {
	ref := rrClosedErr(t)
	for _, at := range []string{"begin", "opened"} {
		t.Run("given up at "+at, func(t *testing.T) {
			prev := dataDirProbeWait
			t.Cleanup(func() { dataDirProbeWait = prev })
			dataDirProbeWait = 300 * time.Millisecond
			i := ddNew(t, "conf/bridge.yaml")
			i.capture(t, i.yaml("dataDir: "+i.d1+"\n", "captured"), true, i.d1)
			var opened *os.Root
			release, ended := make(chan struct{}), make(chan struct{})
			var once sync.Once
			rrHook(t, func(phase, step string, r *os.Root) error {
				switch {
				case phase != probeBeforeLock:
				case step == at:
					if r != nil {
						opened = r
					}
					<-release
				case step == "opened":
					opened = r
				case step == "end":
					once.Do(func() { close(ended) })
				}
				return nil
			})
			type answer struct {
				code        int
				out, errOut string
			}
			done := make(chan answer, 1)
			go func() {
				code, out, errOut := runRestoreYes(t, i.cfg, i.snap)
				done <- answer{code, out, errOut}
			}()
			var a answer
			select {
			case a = <-done:
				close(release)
			case <-time.After(10 * time.Second):
				t.Error("bridge restore did not answer within 10 s while its first probe was parked")
				close(release)
				a = <-done
			}
			select {
			case <-ended:
			case <-time.After(30 * time.Second):
				t.Fatal("the probe did not end within 30 s of its release")
			}
			ddRefused(t, a.code, a.out, a.errOut, "", "did not answer within")
			rrRequireClosed(t, opened, ref)
		})
	}
	t.Run("kept to the command's end", func(t *testing.T) {
		i := ddNew(t, "conf/bridge.yaml")
		i.capture(t, i.yaml("dataDir: "+i.d1+"\n", "captured"), true, i.d1)
		var mu sync.Mutex
		var kept *os.Root
		var used []string
		use := func(where string, r *os.Root) {
			mu.Lock()
			defer mu.Unlock()
			if r == nil || r != kept {
				used = append(used, where+": another root")
			} else if _, err := r.Stat("."); err != nil {
				used = append(used, where+": "+err.Error())
			} else {
				used = append(used, where)
			}
		}
		rrHook(t, func(phase, at string, r *os.Root) error {
			switch {
			case phase == probeBeforeLock && at == "opened":
				mu.Lock()
				kept = r
				mu.Unlock()
			case (phase == probeLocked || phase == probeAsked) && at == "begin":
				use(phase, r)
			}
			return nil
		})
		t.Cleanup(backup.SetRestoreReadHookForTest(func(step, at string) {
			if step == ddLookupStep && at == "begin" {
				mu.Lock()
				r := kept
				mu.Unlock()
				use("the snapshot config's lookup", r)
			}
		}))
		ddAccepted(t, i)
		mu.Lock()
		defer mu.Unlock()
		if want := []string{probeLocked, probeAsked, "the snapshot config's lookup"}; strings.Join(used, "|") != strings.Join(want, "|") {
			t.Errorf("the kept root served %q, want %q", used, want)
		}
		rrRequireClosed(t, kept, ref)
	})
}

// TestRestoreSaysWhichProbeOfItsDataDirFailedAndWhy: a read error a probe
// meets is said with its phase and cause, never as a move, and a probe that
// failed before the lock opens no lock file; a lock that cannot be taken is
// checked no further.
func TestRestoreSaysWhichProbeOfItsDataDirFailedAndWhy(t *testing.T) {
	sentinel := errors.New("b1167 probe sentinel")
	for _, phase := range []string{probeBeforeLock, probeLocked, probeAsked} {
		t.Run(phase, func(t *testing.T) {
			i := ddNew(t, "conf/bridge.yaml")
			i.capture(t, i.yaml("dataDir: "+i.d1+"\n", "captured"), true, i.d1)
			n := rrCounting(t, func(p, at string, _ *os.Root) error {
				if p == phase && at == "begin" {
					return sentinel
				}
				return nil
			})
			code, out, errOut := runRestoreYes(t, i.cfg, i.snap)
			ddRefused(t, code, out, errOut, "", phase, sentinel.Error(), "Nothing was restored")
			if strings.Contains(errOut, "is no longer the directory") {
				t.Errorf("a read error was said as a move:\n%s", errOut)
			}
			if phase == probeBeforeLock {
				if _, err := os.Lstat(filepath.Join(i.d1, serveLockFileName)); !errors.Is(err, fs.ErrNotExist) || n.of("lock/open") != 0 {
					t.Errorf("a failed probe before the lock went on to the lock file: %v, %d opens", err, n.of("lock/open"))
				}
			}
		})
	}
	t.Run("a lock file that cannot be opened", func(t *testing.T) {
		i := ddNew(t, "conf/bridge.yaml")
		i.capture(t, i.yaml("dataDir: "+i.d1+"\n", "captured"), true, i.d1)
		blockDataDirLock(t, i.d1)
		n := rrCounting(t, nil)
		code, out, errOut := runRestoreYes(t, i.cfg, i.snap)
		ddRefused(t, code, out, errOut, "", "exclusive lock could not be taken")
		if got := n.of(probeLocked + "/begin"); got != 0 {
			t.Errorf("the path was checked %d times after a lock that could not be taken", got)
		}
	})
}
