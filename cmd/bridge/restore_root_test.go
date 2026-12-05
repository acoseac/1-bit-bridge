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
	restoreProbeHook.Store(&fn)
	t.Cleanup(func() { restoreProbeHook.Store(nil) })
}

// rrCalls is rrHook counting each call by "phase/at".
func rrCalls(t *testing.T, fn func(phase, at string) error) func(string) int {
	var mu sync.Mutex
	n := map[string]int{}
	rrHook(t, func(phase, at string, _ *os.Root) error {
		mu.Lock()
		n[phase+"/"+at]++
		mu.Unlock()
		return fn(phase, at)
	})
	return func(k string) int { mu.Lock(); defer mu.Unlock(); return n[k] }
}

// rrRelink makes link lead to target (a junction on Windows); any goroutine.
func rrRelink(t *testing.T, link, target string) {
	err := os.Remove(link)
	if err == nil && runtime.GOOS == "windows" {
		_, err = exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput()
	} else if err == nil {
		err = os.Symlink(target, link)
	}
	if err != nil {
		t.Errorf("repoint %s to %s: %v", link, target, err)
	}
}

// rrNew is ddNew's install whose configs reach d1 through link, beside d2.
func rrNew(t *testing.T) (i *ddInstall, link, d2 string) {
	i = ddNew(t, "conf/bridge.yaml")
	link, d2 = filepath.Join(i.base, "link"), filepath.Join(i.base, "d2")
	ddOther(t, d2, false)
	linkCacheDirOrSkip(t, i.d1, link)
	i.capture(t, i.yaml("dataDir: "+link+"\n", "captured"), true, link)
	return i, link, d2
}

// rrD1 is ddNew's install whose configs name its data dir as it is.
func rrD1(t *testing.T) *ddInstall {
	i := ddNew(t, "conf/bridge.yaml")
	i.capture(t, i.yaml("dataDir: "+i.d1+"\n", "captured"), true, i.d1)
	return i
}

// rrBusy reports whether name's lock in dir is held, taking it to the test's end where hold.
func rrBusy(t *testing.T, dir, name string, hold bool) bool {
	f, err := fsutil.OpenLockFile(dir, name)
	if err != nil {
		t.Fatal(err)
	}
	if err = fsutil.TryLock(f); err == nil && hold {
		t.Cleanup(func() { _ = fsutil.Unlock(f); _ = f.Close() })
		return false
	} else if err == nil {
		_ = fsutil.Unlock(f)
	} else if !errors.Is(err, fsutil.ErrLocked) {
		t.Fatal(err)
	}
	_ = f.Close()
	return err != nil
}

// runRestoreAsking runs bridge restore without --yes, nothing on its input.
func runRestoreAsking(t *testing.T, i *ddInstall) (int, string, string) {
	var stdout, stderr strings.Builder
	code := restoreCmd(context.Background(), []string{"--config", i.cfg, i.snap}, strings.NewReader(""), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// TestRestoreLocksTheDirectoryItsRootHolds (B1167): D1's lock alone through a
// D2-D1 name; left at D2 once locked, refused before any store hold.
func TestRestoreLocksTheDirectoryItsRootHolds(t *testing.T) {
	for _, back := range []bool{true, false} {
		t.Run(fmt.Sprintf("back at D1 %v", back), func(t *testing.T) {
			i, link, d2 := rrNew(t)
			rrHook(t, func(phase, at string, _ *os.Root) error {
				if phase == "lock" && at == "open" && back || phase == probeLocked && at == "begin" && !back {
					rrRelink(t, link, d2)
				} else if phase == probeLocked && at == "begin" {
					rrRelink(t, link, i.d1)
				}
				return nil
			})
			if back {
				var d1Busy, d2Busy bool
				code, out, errOut := ddAsk(t, i, func() {
					d1Busy, d2Busy = rrBusy(t, i.d1, serveLockFileName, false), rrBusy(t, d2, serveLockFileName, false)
				})
				if !d1Busy || d2Busy {
					t.Errorf("while restore held its lock: D1's server.lock busy %v, D2's %v; want D1's alone\nexit %d\n%s%s", d1Busy, d2Busy, code, out, errOut)
				}
				return
			}
			code, out, errOut := runRestoreAsking(t, i)
			ddRefused(t, code, out, errOut, "", "is no longer the directory this restore locked", probeLocked)
			if _, err := os.Lstat(manifest.StoreOpenLockPath(manifest.DefaultDBPath(d2))); !errors.Is(err, fs.ErrNotExist) || strings.Contains(errOut, "Type 'yes'") {
				t.Errorf("the restore asked or held a store through the moved name: %v\n%s", err, errOut)
			}
			if rrBusy(t, i.d1, serveLockFileName, false) {
				t.Error("D1's server.lock is still held once the restore returned")
			}
		})
	}
}

// TestRestoreReadsTheHoldersPIDInTheDirectoryItsRootHolds: beside D1's
// holder, the pid of D1's regular server.pid alone (a link out gives none),
// no prompt, no check after the lock. Red at 88e5f933 (by the name, D2's).
func TestRestoreReadsTheHoldersPIDInTheDirectoryItsRootHolds(t *testing.T) {
	for _, link := range []bool{false, true} {
		t.Run(fmt.Sprintf("server.pid a link out %v", link), func(t *testing.T) {
			i, name, d2 := rrNew(t)
			ddWrite(t, filepath.Join(d2, serverPIDFileName), "222")
			pid, want := filepath.Join(i.d1, serverPIDFileName), "(pid 111, from server.pid)"
			if ddWrite(t, pid, "111"); link {
				ddWrite(t, filepath.Join(i.base, "outside-pid"), "333")
				_ = os.Remove(pid)
				if err := os.Symlink(filepath.Join(i.base, "outside-pid"), pid); err != nil {
					t.Skipf("no file link can be made here: %v", err)
				}
				want = "another bridge serve is already running"
			}
			rrBusy(t, i.d1, serveLockFileName, true)
			n := rrCalls(t, func(phase, at string) error {
				if phase == "lock" && at == "held" && !link {
					rrRelink(t, name, d2)
				}
				return nil
			})
			code, out, errOut := runRestoreAsking(t, i)
			ddRefused(t, code, out, errOut, "", want, "is already running on the data dir")
			if strings.Contains(errOut, "222") || strings.Contains(errOut, "Type 'yes'") || (link && strings.Contains(errOut, "(pid")) {
				t.Errorf("the refusal names another pid, or asked:\n%s", errOut)
			}
			if got := n(probeLocked + "/begin"); got != 0 {
				t.Errorf("the path was checked %d times after a lock that was not taken", got)
			}
		})
	}
}

// rrParked parks phase at park and requires restore's refusal within 5 s, b
// intact and D1's locks free; its cleanup releases, joins and asks again.
func rrParked(t *testing.T, i *ddInstall, b ddBaseline, phase, park string, stop bool, want string) {
	entered, release, ended, finished := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	var in, out sync.Once
	var opened *os.Root
	rrHook(t, func(p, at string, r *os.Root) error {
		if p == phase && at == "opened" {
			opened = r
		}
		if p == phase && at == park {
			in.Do(func() { close(entered) })
			<-release
		} else if p == phase && at == "end" {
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
		for what, ch := range map[string]<-chan struct{}{"the command": finished, "the probe": ended} {
			select {
			case <-ch:
			case <-time.After(30 * time.Second):
				t.Errorf("%s did not end within 30 s of the probe's release", what)
			}
		}
		b.require(t, "once the probe was let go")
		if phase == probeBeforeLock {
			rrRequireClosed(t, opened)
		}
	})
	select {
	case <-entered:
	case code := <-done:
		t.Fatalf("bridge restore answered %d before its probe %s parked at %s\n%s", code, phase, park, stderr.String())
	case <-time.After(30 * time.Second):
		t.Fatalf("bridge restore never parked its probe %s at %s", phase, park)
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
		if rrBusy(t, i.d1, name, false) {
			t.Errorf("D1's %s is still held while the probe is parked", name)
		}
	}
}

// rrRequireClosed fails the test unless r answers as a closed root does.
func rrRequireClosed(t *testing.T, r *os.Root) {
	ref, err := os.OpenRoot(t.TempDir())
	if err != nil || r == nil {
		t.Fatalf("no root to compare: %v (the first probe's: %v)", err, r)
	}
	_ = ref.Close()
	_, refErr := ref.Stat(".")
	if _, err := r.Stat("."); err == nil || errors.Is(err, os.ErrClosed) != errors.Is(refErr, os.ErrClosed) {
		t.Errorf("the probe's root answers %v, a closed root %v", err, refErr)
	}
}

// TestRestoreAnswersWithinItsBoundWhileAProbeOfItsDataDirIsParked: each probe,
// parked, refuses at stop and bound; an abandoned first root closes itself.
func TestRestoreAnswersWithinItsBoundWhileAProbeOfItsDataDirIsParked(t *testing.T) {
	for _, phase := range []string{probeBeforeLock, probeLocked, probeAsked} {
		for _, stop := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, stopped %v", phase, stop), func(t *testing.T) {
				prev := dataDirProbeWait
				t.Cleanup(func() { dataDirProbeWait = prev })
				want, park := "stopped before it answered", "begin"
				if !stop {
					dataDirProbeWait, want = 300*time.Millisecond, "did not answer within"
					if phase == probeBeforeLock {
						park = "opened"
					}
				}
				i := rrD1(t)
				rrParked(t, i, ddArm(t, i, filepath.Join(i.base, "d2")), phase, park, stop, want)
			})
		}
	}
}

// TestRestoreKeepsTheRootOfItsDataDirToItsEnd: the kept root serves every
// later check, the lookup's too, and is closed once the command returns.
func TestRestoreKeepsTheRootOfItsDataDirToItsEnd(t *testing.T) {
	i := rrD1(t)
	var mu sync.Mutex
	var kept *os.Root
	var used []string
	use := func(where string, r *os.Root, keep bool) {
		mu.Lock()
		defer mu.Unlock()
		if keep {
			kept = r
		} else if _, err := kept.Stat("."); (r != nil && r != kept) || err != nil {
			used = append(used, fmt.Sprintf("%s: another root, or %v", where, err))
		} else {
			used = append(used, where)
		}
	}
	rrHook(t, func(phase, at string, r *os.Root) error {
		if phase == probeBeforeLock && at == "opened" || (phase == probeLocked || phase == probeAsked) && at == "begin" {
			use(phase, r, at == "opened")
		}
		return nil
	})
	t.Cleanup(backup.SetRestoreReadHookForTest(func(step, at string) {
		if step == ddLookupStep && at == "begin" {
			use("the lookup", nil, false)
		}
	}))
	ddAccepted(t, i)
	if want := probeLocked + "|" + probeAsked + "|the lookup"; strings.Join(used, "|") != want {
		t.Errorf("the kept root served %q, want %q", used, want)
	}
	rrRequireClosed(t, kept)
}

// TestRestoreSaysWhichProbeOfItsDataDirFailedAndWhy: phase and cause, never a
// move; nothing past a failed probe or lock (EACCES included).
func TestRestoreSaysWhichProbeOfItsDataDirFailedAndWhy(t *testing.T) {
	sentinel := errors.New("b1167 probe sentinel")
	for _, phase := range []string{probeBeforeLock, probeLocked, probeAsked, "a lock file that cannot be opened", "permission denied"} {
		t.Run(phase, func(t *testing.T) {
			i := rrD1(t)
			if phase == "permission denied" && (os.Geteuid() <= 0 || os.Chmod(i.d1, 0) != nil) {
				t.Skip("this user opens a directory whatever its mode, or not on POSIX")
			}
			n := rrCalls(t, func(p, at string) error {
				if p == phase && at == "begin" {
					return sentinel
				}
				return nil
			})
			want := []string{phase, sentinel.Error(), "Nothing was restored"}
			if phase == "permission denied" {
				want = []string{probeBeforeLock, phase}
			} else if strings.HasPrefix(phase, "a lock") {
				blockDataDirLock(t, i.d1)
				want = []string{"exclusive lock could not be taken"}
			}
			code, out, errOut := runRestoreYes(t, i.cfg, i.snap)
			_ = os.Chmod(i.d1, 0o700)
			ddRefused(t, code, out, errOut, "", want...)
			if strings.Contains(errOut, "is no longer the directory") {
				t.Errorf("a read error was said as a move:\n%s", errOut)
			}
			if _, err := os.Lstat(filepath.Join(i.d1, serveLockFileName)); (phase == probeBeforeLock || phase == "permission denied") && (!errors.Is(err, fs.ErrNotExist) || n("lock/open") != 0) {
				t.Errorf("a failed probe before the lock went on to the lock file: %v, %d opens", err, n("lock/open"))
			}
			if got := n(probeLocked + "/begin"); strings.HasPrefix(phase, "a lock") && got != 0 {
				t.Errorf("the path was checked %d times after a lock that could not be taken", got)
			}
		})
	}
}

// TestTheRestoresProbesKeepTheirCause: the helpers answer a probe's error for
// errors.Is, a move once locked as fsutil.ErrDirReplaced.
func TestTheRestoresProbesKeepTheirCause(t *testing.T) {
	sentinel := errors.New("b1167 helper sentinel")
	dir, other, link := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "link")
	linkCacheDirOrSkip(t, dir, link)
	for _, c := range []struct {
		phase, path string
		want        error
	}{{probeBeforeLock, dir, sentinel}, {probeLocked, dir, sentinel}, {probeLocked, link, fsutil.ErrDirReplaced}, {probeAsked, dir, sentinel}} {
		rrHook(t, func(p, at string, _ *os.Root) error {
			if p == c.phase && at == "begin" && c.want == sentinel {
				return sentinel
			} else if p == c.phase && at == "begin" {
				rrRelink(t, link, other)
			}
			return nil
		})
		d, err := lockRestoreDataDir(context.Background(), c.path)
		if err == nil {
			err = d.stillAt(context.Background(), probeAsked)
			d.release()
		}
		if !errors.Is(err, c.want) {
			t.Errorf("a probe %s that met %v answered %v", c.phase, c.want, err)
		}
	}
}
