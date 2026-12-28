//go:build !windows

package updater

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// TestSwapPendingFromAnInstallUntilItsRollbackLands: the launcher menu ends on
// SwapPending (backlog B1869), so it says yes in the process whose install
// swapped the binary until a rollback has put the previous one back: a rollback
// that left no binary at its path changes nothing. It says no of an updater
// that swapped nothing, and of none at all.
func TestSwapPendingFromAnInstallUntilItsRollbackLands(t *testing.T) {
	var none *Updater
	if New(Options{}).SwapPending() || none.SwapPending() {
		t.Error("a swap is pending where nothing was installed")
	}
	for _, tc := range []struct {
		name string
		// restore stands in for the put-back; nil makes it as production does.
		restore func(dst, backupExt string) error
		// fails is what the rollback answers, nil where it lands.
		fails error
	}{
		{name: "a rollback that lands"},
		{name: "a rollback that leaves no binary", restore: func(string, string) error { return ErrBinaryMissing },
			fails: ErrBinaryMissing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			livePath, upd, err := newInstallFixture(t, "0.2.0").install(t, "0.1.0")
			if err != nil {
				t.Fatalf("Install: %v", err)
			}
			if !upd.SwapPending() {
				t.Error("no swap is pending once an install swapped the binary")
			}
			err = upd.Rollback(context.Background(), InstallOptions{
				DataDir: filepath.Dir(livePath), BinaryPath: livePath, Force: true, RestoreBackup: tc.restore,
			})
			if !errors.Is(err, tc.fails) {
				t.Fatalf("Rollback: %v, want %v", err, tc.fails)
			}
			if got, want := upd.SwapPending(), tc.fails != nil; got != want {
				t.Errorf("SwapPending = %t after the rollback, want %t", got, want)
			}
		})
	}
}

// TestWaitSwapWaitsForAnInstallAndARollback: WaitSwap returns only once an
// install that has armed its marker, or a rollback about to rename, has ended,
// and SwapPending then says what became of it. It waits for nothing where none
// runs, or where there is no updater.
func TestWaitSwapWaitsForAnInstallAndARollback(t *testing.T) {
	var none *Updater
	none.WaitSwap()
	fix := newInstallFixture(t, "0.2.3")
	dir, live := installLayout(t)
	upd := installingUpdater(t, fix, "0.2.1")
	upd.WaitSwap()

	opts := InstallOptions{DataDir: dir, BinaryPath: live, Force: true, Verifier: noopVerifier}
	for _, tc := range []struct {
		name string
		run  func(hold func()) error
		// pending is what SwapPending says once it has ended.
		pending bool
	}{
		{name: "an install", pending: true, run: func(hold func()) error {
			o := opts
			o.holdBeforeSwap = hold
			_, err := upd.Install(context.Background(), o)
			return err
		}},
		{name: "a rollback", run: func(hold func()) error {
			o := opts
			o.RestoreBackup = func(dst, ext string) error { hold(); return RollbackBinary(dst, ext) }
			return upd.Rollback(context.Background(), o)
		}},
	} {
		at, release, answer := newGate(), newGate(), make(chan error, 1)
		t.Cleanup(release.open)
		go func() { answer <- tc.run(func() { at.open(); <-release.ch }) }()
		awaitGate(t, at, tc.name)
		waited := make(chan bool, 1)
		go func() { upd.WaitSwap(); waited <- upd.SwapPending() }()
		select {
		case <-waited:
			t.Errorf("WaitSwap returned with %s still under way", tc.name)
			waited <- tc.pending
		case <-time.After(100 * time.Millisecond):
		}
		release.open()
		if got := <-waited; got != tc.pending {
			t.Errorf("SwapPending = %t once WaitSwap returned after %s, want %t", got, tc.name, tc.pending)
		}
		if err := <-answer; err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
	}
}

// TestAnInstallOrARollbackStoppedAsItReachesItsSwapWritesNothing: one that
// holds the marker's lock and not yet swapMu is not waited for, so its caller
// may have gone on by the time it has both. ctx is asked again there, and the
// program, its backup and the marker stay as they were.
func TestAnInstallOrARollbackStoppedAsItReachesItsSwapWritesNothing(t *testing.T) {
	fix := newInstallFixture(t, "0.2.3")
	dir, live := installLayout(t)
	upd := installingUpdater(t, fix, "0.2.1")
	opts := InstallOptions{DataDir: dir, BinaryPath: live, Force: true, Verifier: noopVerifier}
	install := func(ctx context.Context) error { _, err := upd.Install(ctx, opts); return err }
	files := func() [3]string {
		return [3]string{readFile(t, live), readFile(t, live+".bak"), readFile(t, StatePath(dir))}
	}
	ended, end := context.WithCancel(context.Background())
	end()
	for _, tc := range []struct {
		name string
		run  func(context.Context) error
	}{
		{"an install", install},
		{"a rollback", func(ctx context.Context) error { return upd.Rollback(ctx, opts) }},
	} {
		if tc.name == "a rollback" { // of an install that lands first
			if err := install(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		before := files()
		ctx, cancel := context.WithCancel(context.Background())
		release := upd.HoldSwapForTest()
		answer := make(chan error, 1)
		go func() { answer <- tc.run(ctx) }()
		// With an ended ctx LockState answers at once: the lock, or that it is
		// held, which only the run here holds.
		for deadline := time.Now().Add(withinTheTest); ; time.Sleep(time.Millisecond) {
			lock, err := LockState(ended, dir)
			if err != nil {
				break
			}
			lock.Release()
			if time.Now().After(deadline) {
				t.Fatalf("%s never took the marker's lock", tc.name)
			}
		}
		cancel()
		release()
		if err := <-answer; !errors.Is(err, context.Canceled) {
			t.Errorf("%s = %v, want it stopped", tc.name, err)
		}
		if got := files(); got != before {
			t.Errorf("%s wrote after its caller had stopped: %q, want %q", tc.name, got, before)
		}
	}
}
