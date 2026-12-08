package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/backup"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// rrHook installs fn as restore's observation hook for the test.
func rrHook(t *testing.T, fn func(phase, at string) error) {
	restoreProbeHook.Store(&fn)
	t.Cleanup(func() { restoreProbeHook.Store(nil) })
}

// rrCalls is rrHook counting each call by "phase/at".
func rrCalls(t *testing.T, fn func(phase, at string) error) func(string) int {
	var mu sync.Mutex
	n := map[string]int{}
	rrHook(t, func(phase, at string) error {
		mu.Lock()
		n[phase+"/"+at]++
		mu.Unlock()
		return fn(phase, at)
	})
	return func(k string) int { mu.Lock(); defer mu.Unlock(); return n[k] }
}

// rrWait stores d as phase's wait, put back once every goroutine has joined
// (cleanups run last-registered-first, so register this before the command).
func rrWait(t *testing.T, phase string, d time.Duration) {
	probeWaits[phase].Store(int64(d))
	t.Cleanup(func() { probeWaits[phase].Store(0) })
}

// rrCount wraps the pathname lock and the restore's entry, counting each call.
func rrCount(t *testing.T) (locks, restores *atomic.Int32) {
	locks, restores = new(atomic.Int32), new(atomic.Int32)
	lock, restore := restoreLockDataDir, restoreWithOptions
	t.Cleanup(func() { restoreLockDataDir, restoreWithOptions = lock, restore })
	restoreLockDataDir = func(d string) (func(), error) { locks.Add(1); return lock(d) }
	restoreWithOptions = func(s string, tg backup.Targets, o backup.RestoreOptions) error {
		restores.Add(1)
		return restore(s, tg, o)
	}
	return locks, restores
}

// rrNew is ddNew's install whose configs reach d1 through link, beside d2.
func rrNew(t *testing.T) (i *ddInstall, link, d2 string) {
	i = ddNew(t, "conf/bridge.yaml")
	link, d2 = filepath.Join(i.base, "link"), filepath.Join(i.base, "d2")
	ddOther(t, d2, false)
	ddDirLink(t, i.d1, link)
	i.capture(t, i.yaml(ddDataDir(link), "captured"), true, link)
	return i, link, d2
}

// rrD1 is ddNew's install whose configs name its data dir as it is.
func rrD1(t *testing.T) *ddInstall {
	i := ddNew(t, "conf/bridge.yaml")
	i.capture(t, i.yaml(ddDataDir(i.d1), "captured"), true, i.d1)
	return i
}

// rrBusy reports whether name's lock in dir is held.
func rrBusy(t *testing.T, dir, name string) bool {
	f, err := fsutil.OpenLockFile(dir, name)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if err = fsutil.TryLock(f); err == nil {
		err = fsutil.Unlock(f)
	} else if errors.Is(err, fsutil.ErrLocked) {
		return true
	}
	if err != nil {
		t.Fatal(err)
	}
	return false
}

// rrParked parks phase's read as its worker begins, the early read held
// early first, and requires restore's refusal within 5 s, b intact and D1's
// locks free; its cleanup releases, joins and asks again.
func rrParked(t *testing.T, i *ddInstall, b ddBaseline, phase string, stop bool, early time.Duration, want string) {
	entered, release, ended, finished := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	var in, out sync.Once
	rrHook(t, func(p, at string) error {
		if p == probeBeforeLock && at == "begin" && phase != p {
			time.Sleep(early)
		} else if p == phase && at == "begin" {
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
	drainLoopOnCleanup(t, cancel, finished, "the restore whose observation was parked")
	t.Cleanup(func() {
		close(release)
		for what, ch := range map[string]<-chan struct{}{"the command": finished, "the observation": ended} {
			select {
			case <-ch:
			case <-time.After(30 * time.Second):
				t.Errorf("%s did not end within 30 s of the observation's release", what)
			}
		}
		b.require(t, "once the observation was let go")
	})
	select {
	case <-entered:
	case code := <-done:
		t.Fatalf("bridge restore answered %d before its observation %s parked\n%s", code, phase, stderr.String())
	case <-time.After(30 * time.Second):
		t.Fatalf("bridge restore never parked its observation %s", phase)
	}
	if stop {
		cancel()
	}
	var code int
	select {
	case code = <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("bridge restore did not answer within 5 s while its observation %s was parked", phase)
	}
	ddRefused(t, code, stdout.String(), stderr.String(), "", phase, want, "Nothing was restored")
	b.require(t, "with the observation parked")
	for _, name := range []string{serveLockFileName, filepath.Base(manifest.StoreOpenLockPath(manifest.DefaultDBPath(i.d1)))} {
		if rrBusy(t, i.d1, name) {
			t.Errorf("D1's %s is still held while the observation is parked", name)
		}
	}
}

// TestRestoreAnswersWithinItsBoundWhileAnObservationOfItsDataDirIsParked
// (B1167): each observation, parked, refuses at a stop and at its own wait;
// the later one's 300 ms leaves a healthy early read of 600 ms to arrive.
func TestRestoreAnswersWithinItsBoundWhileAnObservationOfItsDataDirIsParked(t *testing.T) {
	for _, phase := range []string{probeBeforeLock, probeAsked} {
		for _, stop := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, stopped %v", phase, stop), func(t *testing.T) {
				want, early := "stopped before it answered", time.Duration(0)
				if !stop {
					rrWait(t, phase, 300*time.Millisecond)
					want, early = "did not answer within 300ms", 600*time.Millisecond
				}
				i := rrD1(t)
				rrParked(t, i, ddArm(t, i, filepath.Join(i.base, "d2")), phase, stop, early, want)
			})
		}
	}
}

// TestRestoreAsksItsStopAsEachObservationAnswers (B1167): a stop that comes
// with an observation's answer refuses with its phase and cause before the
// command's next step: the pathname lock, or the restore.
func TestRestoreAsksItsStopAsEachObservationAnswers(t *testing.T) {
	for _, phase := range []string{probeBeforeLock, probeAsked} {
		t.Run(phase, func(t *testing.T) {
			i := rrD1(t)
			b := ddArm(t, i, filepath.Join(i.base, "d2"))
			locks, restores := rrCount(t)
			cause := errors.New("b1167 receipt cause")
			ctx, cancel := context.WithCancelCause(context.Background())
			t.Cleanup(func() { cancel(nil) })
			rrHook(t, func(p, at string) error {
				if p == phase && at == "receipt" {
					cancel(cause)
				}
				return nil
			})
			var stdout, stderr strings.Builder
			code := restoreCmd(ctx, []string{"--config", i.cfg, "--yes", i.snap}, strings.NewReader(""), &stdout, &stderr)
			ddRefused(t, code, stdout.String(), stderr.String(), "", phase, cause.Error(), "Nothing was restored")
			if n := map[string]int32{probeBeforeLock: locks.Load(), probeAsked: restores.Load()}[phase]; n != 0 {
				t.Errorf("the command's next step ran %d times once the stop came with the answer", n)
			}
			b.require(t, "after the refusal")
		})
	}
}

// TestRestoreSaysWhichObservationOfItsDataDirFailedAndWhy: phase and cause,
// never a move; nothing past a failed observation or lock (EACCES included).
func TestRestoreSaysWhichObservationOfItsDataDirFailedAndWhy(t *testing.T) {
	sentinel := errors.New("b1167 probe sentinel")
	for _, phase := range []string{probeBeforeLock, probeAsked, "a lock file that cannot be opened", "permission denied"} {
		t.Run(phase, func(t *testing.T) {
			i := rrD1(t)
			if phase == "permission denied" {
				if os.Geteuid() <= 0 {
					t.Skip("this user opens a directory whatever its mode, or not on POSIX")
				}
				if err := os.Chmod(i.d1, 0); err != nil {
					t.Fatal(err)
				}
			}
			locks, _ := rrCount(t)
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
			if phase == "permission denied" {
				if err := os.Chmod(i.d1, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			ddRefused(t, code, out, errOut, "", want...)
			if strings.Contains(errOut, "is no longer the directory") {
				t.Errorf("a read error was said as a move:\n%s", errOut)
			}
			if _, err := os.Lstat(filepath.Join(i.d1, serveLockFileName)); (phase == probeBeforeLock || phase == "permission denied") && (!errors.Is(err, fs.ErrNotExist) || locks.Load() != 0) {
				t.Errorf("a failed observation before the lock went on to the lock: %v, %d attempts", err, locks.Load())
			}
			if got := n(probeAsked + "/begin"); strings.HasPrefix(phase, "a lock") && got != 0 {
				t.Errorf("the path was checked %d times after a lock that could not be taken", got)
			}
		})
	}
}

// TestTheRestoresObservationsKeepTheirCause: a read's error for errors.Is,
// with its phase, and a move as fsutil.ErrDirReplaced.
func TestTheRestoresObservationsKeepTheirCause(t *testing.T) {
	sentinel := errors.New("b1167 helper sentinel")
	dir, other := t.TempDir(), t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	ddDirLink(t, dir, link)
	rrHook(t, func(p, at string) error {
		if p == probeBeforeLock && at == "begin" {
			return sentinel
		}
		return nil
	})
	var de *restoreDataDirError
	if _, err := probeDataDir(context.Background(), probeBeforeLock, link, func() (os.FileInfo, error) { return fsutil.DirIdentity(link) }); !errors.Is(err, sentinel) || !errors.As(err, &de) || de.phase != probeBeforeLock {
		t.Errorf("a read that met the sentinel answered %v", err)
	}
	id, err := fsutil.DirIdentity(link)
	if err != nil {
		t.Fatal(err)
	}
	ddDirLink(t, other, link)
	if err := stillAt(context.Background(), link, id); !errors.Is(err, fsutil.ErrDirReplaced) || !errors.As(err, &de) || de.phase != probeAsked {
		t.Errorf("a path moved since its sample answered %v", err)
	}
}

// TestARestoreProbeLeftBehindEndsOnTheHookItBeganWith (B1167): a probe its
// caller stopped, still parked once its hook is taken down and another
// stored, ends on the hook it began with, never on the later one, whose join
// its end would satisfy.
func TestARestoreProbeLeftBehindEndsOnTheHookItBeganWith(t *testing.T) {
	entered, release, endedA, endedB := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	var in, letGo, outA, outB sync.Once
	free := func() { letGo.Do(func() { close(release) }) }
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	rrHook(t, func(_, at string) error {
		if at == "begin" {
			in.Do(func() { close(entered) })
			cancel()
			<-release
		} else if at == "end" {
			outA.Do(func() { close(endedA) })
		}
		return nil
	})
	t.Cleanup(func() {
		free()
		select {
		case <-endedA:
		case <-endedB:
		case <-time.After(30 * time.Second):
			t.Errorf("the probe left behind did not end within 30 s of its release")
		}
	})
	if _, err := probeDataDir(ctx, probeBeforeLock, "d1", func() (os.FileInfo, error) { return nil, nil }); err == nil || !strings.Contains(err.Error(), "stopped before it answered") {
		t.Fatalf("the probe its hook stopped answered %v, want stopped before it answered", err)
	}
	select {
	case <-entered:
	default:
		t.Fatal("the probe answered its stop before its worker began")
	}
	restoreProbeHook.Store(nil)
	rrHook(t, func(_, at string) error {
		if at == "end" {
			outB.Do(func() { close(endedB) })
		}
		return nil
	})
	free()
	select {
	case <-endedA:
	case <-endedB:
		t.Errorf("a probe left behind ran its end on the hook stored after it")
	case <-time.After(30 * time.Second):
		t.Fatal("the probe left behind did not end within 30 s of its release")
	}
}
