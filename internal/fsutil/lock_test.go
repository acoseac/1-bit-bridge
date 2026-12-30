package fsutil

import (
	"bufio"
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"
)

// lockHolderEnv makes this test binary, run again by
// TestALockDiesWithTheProcessThatHeldIt, the process that holds the lock:
// its value is the file to lock.
const lockHolderEnv = "FSUTIL_TEST_LOCK_HOLDER"

// lockHolderReady is the line the holder prints once it holds the lock.
const lockHolderReady = "lock held"

// TestTryLockRefusesASecondOpenOfTheFile takes the lock through one open of
// a file and requires a second open in this same process to be refused
// with ErrLocked until the first unlocks. The lock is the open file's, not
// the process's: fcntl's record locks, which every open in a process
// shares, would let the second through, and `bridge serve` runs in-process
// from the launcher menu and the tests.
func TestTryLockRefusesASecondOpenOfTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	first, second := openForLock(t, path), openForLock(t, path)
	if err := TryLock(first); err != nil {
		t.Fatalf("TryLock on a free file: %v", err)
	}
	if err := TryLock(second); !errors.Is(err, ErrLocked) {
		t.Fatalf("TryLock through a second open = %v, want ErrLocked", err)
	}
	if err := Unlock(first); err != nil {
		t.Fatalf("Unlock: %v", err)
	}
	if err := TryLock(second); err != nil {
		t.Fatalf("TryLock once the first open unlocked = %v, want nil", err)
	}
}

// TestASharedTryMeetsOnlyAnExclusiveHold: a shared try through another open
// of the file is refused with ErrLocked while an exclusive hold is there, and
// taken beside another shared hold, so two shared tries asked at once never
// answer each other; an exclusive try is refused while a shared hold is
// there, and each is free again once the hold lets go (backlog B660's fourth
// round: the probe of a start's lock is the shared try, the start's hold the
// exclusive one). On every platform: flock's LOCK_SH, and LockFileEx without
// LOCKFILE_EXCLUSIVE_LOCK over the same range on Windows.
func TestASharedTryMeetsOnlyAnExclusiveHold(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	holder, a, b := openForLock(t, path), openForLock(t, path), openForLock(t, path)
	if err := TryLock(holder); err != nil {
		t.Fatalf("TryLock on a free file: %v", err)
	}
	if err := TryLockShared(a); !errors.Is(err, ErrLocked) {
		t.Errorf("a shared try beside an exclusive hold = %v, want ErrLocked", err)
	}
	if err := Unlock(holder); err != nil {
		t.Fatal(err)
	}
	if err := TryLockShared(a); err != nil {
		t.Fatalf("a shared try on a free file = %v, want nil", err)
	}
	if err := TryLockShared(b); err != nil {
		t.Errorf("a shared try beside another shared hold = %v, want nil: a question met another question", err)
	}
	if err := TryLock(holder); !errors.Is(err, ErrLocked) {
		t.Errorf("an exclusive try beside shared holds = %v, want ErrLocked", err)
	}
	for _, f := range []*os.File{a, b} {
		if err := Unlock(f); err != nil {
			t.Fatal(err)
		}
	}
	if err := TryLock(holder); err != nil {
		t.Errorf("an exclusive try once the shared holds let go = %v, want nil", err)
	}
	if err := TryLockShared(nil); !errors.Is(err, os.ErrInvalid) {
		t.Errorf("TryLockShared(nil) = %v, want os.ErrInvalid", err)
	}
}

// TestTryLockAnswersErrInvalidForNoFile requires TryLock and Unlock to
// answer a nil file with os.ErrInvalid, as os.File's own methods do, never
// with a panic: the error is wrapped with the file's name, and Name
// dereferences its receiver.
func TestTryLockAnswersErrInvalidForNoFile(t *testing.T) {
	if err := TryLock(nil); !errors.Is(err, os.ErrInvalid) {
		t.Errorf("TryLock(nil) = %v, want os.ErrInvalid", err)
	}
	if err := Unlock(nil); !errors.Is(err, os.ErrInvalid) {
		t.Errorf("Unlock(nil) = %v, want os.ErrInvalid", err)
	}
}

// TestWaitLockTakesALockOnceItsHolderLetsGo requires WaitLock to ask again
// while another open holds the lock, to say once that it waits, and to give up
// with ErrLocked when its wait is over; and to return any other answer of the
// lock's as it is, at the first ask.
func TestWaitLockTakesALockOnceItsHolderLetsGo(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	holder, waiter := openForLock(t, path), openForLock(t, path)
	if err := TryLock(holder); err != nil {
		t.Fatal(err)
	}
	if err := WaitLock(waiter, 3*lockRetry, TryLock, nil); !errors.Is(err, ErrLocked) {
		t.Fatalf("WaitLock while another open holds the lock = %v, want ErrLocked", err)
	}

	tries, waits := 0, 0
	try := func(f *os.File) error {
		if tries++; tries == 3 {
			if err := Unlock(holder); err != nil {
				t.Fatal(err)
			}
		}
		return TryLock(f)
	}
	if err := WaitLock(waiter, time.Minute, try, func() { waits++ }); err != nil || tries != 3 || waits != 1 {
		t.Errorf("WaitLock over a lock let go before the third ask = %v after %d asks, waiting said %d times; want nil after 3, said once",
			err, tries, waits)
	}

	refused := errors.New("no lock to give")
	tries, waits = 0, 0
	if err := WaitLock(waiter, time.Minute, func(*os.File) error { tries++; return refused }, func() { waits++ }); err != refused || tries != 1 || waits != 0 {
		t.Errorf("WaitLock over another answer = %v after %d asks, waiting said %d times; want that answer after 1, never said",
			err, tries, waits)
	}
}

// TestALockIsReleasedWhenItsFileCloses requires a lock whose file is
// closed without an Unlock to be free again. On Windows the release a
// close makes may lag (LockFileEx's documentation), so the second open is
// given a moment.
func TestALockIsReleasedWhenItsFileCloses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	first := openForLock(t, path)
	if err := TryLock(first); err != nil {
		t.Fatalf("TryLock on a free file: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	requireLockFreed(t, openForLock(t, path), "its file closed")
}

// TestALockDiesWithTheProcessThatHeldIt runs this test binary again as a
// process that takes the lock and holds it, requires the lock to be
// refused while that process lives, kills it (SIGKILL on unix,
// TerminateProcess on Windows: an exit that runs nothing of its own), and
// requires the lock to be free again. That is what keeps the lock from
// going stale after a crash, the objection to a lock FILE: a supervisor's
// restart after a kill must find the data dir free.
func TestALockDiesWithTheProcessThatHeldIt(t *testing.T) {
	if path := os.Getenv(lockHolderEnv); path != "" {
		holdLockUntilStdinCloses(t, path)
		return
	}
	path := filepath.Join(t.TempDir(), "lock")
	cmd := exec.Command(os.Args[0], "-test.run=^TestALockDiesWithTheProcessThatHeldIt$")
	cmd.Env = append(os.Environ(), lockHolderEnv+"="+path)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	// The writer is kept by cmd and closed only by Wait: the holder holds
	// until it is killed, or until this binary dies and the pipe closes.
	if _, err := cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	killed := false
	t.Cleanup(func() {
		if !killed {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	ready := false
	for sc := bufio.NewScanner(out); sc.Scan(); {
		if sc.Text() == lockHolderReady {
			ready = true
			break
		}
	}
	if !ready {
		t.Fatalf("the holder exited before it held the lock: %s", stderr.String())
	}

	ours := openForLock(t, path)
	if err := TryLock(ours); !errors.Is(err, ErrLocked) {
		t.Fatalf("TryLock while another process holds the lock = %v, want ErrLocked", err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	killed = true
	requireLockFreed(t, ours, "the process that held it was killed")
}

// holdLockUntilStdinCloses is the holder's side: it locks path, says so,
// and waits for its stdin to close.
func holdLockUntilStdinCloses(t *testing.T, path string) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := TryLock(f); err != nil {
		t.Fatal(err)
	}
	os.Stdout.WriteString(lockHolderReady + "\n")
	_, _ = bufio.NewReader(os.Stdin).ReadString(0)
}

// openForLock opens path for TryLock, creating it, and closes it when the
// test ends.
func openForLock(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

// requireLockFreed requires TryLock on f to succeed within a few seconds,
// the lag Windows may take to release a lock whose holder went.
func requireLockFreed(t *testing.T, f *os.File, after string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		err := TryLock(f)
		if err == nil {
			return
		}
		if !errors.Is(err, ErrLocked) || time.Now().After(deadline) {
			t.Fatalf("TryLock after %s = %v, want nil", after, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestOpenLockFileOpensForEveryConcurrentOpener has three openers create
// one new lock file at once, a hundred times. On macOS 27 the openat that
// loses the create race answered ENOENT, so two of every three openers got
// no file, and serve's data-dir lock and the store's migration lock went on
// without their lock (backlog B185). OpenLockFile asks again.
func TestOpenLockFileOpensForEveryConcurrentOpener(t *testing.T) {
	const rounds, openers = 100, 3
	base := t.TempDir()
	for round := range rounds {
		dir := filepath.Join(base, strconv.Itoa(round))
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		errs := make([]error, openers)
		var wg sync.WaitGroup
		for i := range openers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				f, err := OpenLockFile(dir, "x.lock")
				if err == nil {
					err = f.Close()
				}
				errs[i] = err
			}()
		}
		close(start)
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("round %d, opener %d: %v", round+1, i+1, err)
			}
		}
	}
}
