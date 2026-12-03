package backup_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/backup"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// keepOne is a prune's retention of one snapshot.
func keepOne() int { return 1 }

// requireReturnedWithin waits for done, which the call sends on once it
// returns, and fails the test unless it came within bound of from.
func requireReturnedWithin[T any](t *testing.T, done <-chan T, from time.Time, bound time.Duration, what string) T {
	t.Helper()
	select {
	case v := <-done:
		if took := time.Since(from); took > bound {
			t.Errorf("%s returned %v after its stop; its bound is %v", what, took, bound)
		}
		return v
	case <-time.After(bound + 10*time.Second):
		t.Fatalf("%s did not return within %v of its stop", what, bound+10*time.Second)
	}
	var zero T
	return zero
}

// awaitVerificationEnd waits until the verification that owes the captured
// snapshot in dir its check has ended, failing the test past a deadline:
// every hold dropped (awaitClean), which a worker does last, once its lock,
// its slot and the capture's ownership are let go (hold.release lets the
// ownership go before the lock, backlog B849), and then the ownership taken
// and let go as its next taker would.
func awaitVerificationEnd(t *testing.T, dir string) {
	t.Helper()
	awaitClean(t)
	deadline := time.Now().Add(30 * time.Second)
	for {
		release, err := backup.TakeOwnerForTest(dir)
		if err == nil {
			release()
			return
		}
		if !errors.Is(err, backup.ErrClaimedElsewhere) {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("the verification of %s never ended", filepath.Base(dir))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestAStopWhileTheLocksOpenHangsReturnsWithinItsBoundAndTakesNoLockLate is
// backlog B653's second round's case for the lock's open: a verification
// stopped while the open of the backups folder's lock file does not answer
// (a hung mount) answers its caller within StopWriteBound, and the open that
// answers after the stop is let go at once, so no lock is held late: once
// the verification has ended, a prune runs, and the record says the check
// did not end. Not red at the round before by any real object (a local
// filesystem's open of a lock file does not hang); its control is the open
// taken back out of the verification's worker.
func TestAStopWhileTheLocksOpenHangsReturnsWithinItsBoundAndTakesNoLockLate(t *testing.T) {
	src := storeWithTracks(t, 5)
	c := captureT(t, src)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	letGo := sync.OnceFunc(func() { close(release) })
	t.Cleanup(backup.SetOpenBackupsLockForTest(func(dir, name string) (*os.File, error) {
		once.Do(func() {
			close(entered)
			<-release
		})
		return fsutil.OpenLockFile(dir, name)
	}))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	callers := joinBackupCallers(t, func() { letGo(); cancel() })
	done := make(chan backup.Result, 1)
	callers.start(func() { done <- backup.FinishCapture(ctx, c, keepOne, backup.VerifyOptions{}) })
	<-entered
	stoppedAt := time.Now()
	cancel()
	res := requireReturnedWithin(t, done, stoppedAt, backup.StopWriteBound+time.Second, "a verification stopped in its lock's open")
	if res.VerifyErr == nil {
		t.Error("a verification stopped in its lock's open answered no error")
	}
	letGo()
	awaitVerificationEnd(t, c.Dir)
	pr, err := backup.Prune(filepath.Dir(c.Dir), 7)
	if err != nil || pr.Skipped {
		t.Errorf("a prune once the stopped verification ended: %+v, %v; want it run, no lock held late", pr, err)
	}
	if v := listed(t, c.Dir); v.DatabaseState != backup.StateIncomplete {
		t.Errorf("the stopped verification's snapshot reads %s %v, want INCOMPLETE", v.DatabaseState, v.DatabaseReasons)
	}
}

// TestAVerificationPastItsDeadlineReturnsWithItsCallerStillWaiting: the
// deadline frees a check its context cannot reach (a read of a hung mount,
// here a check whose thread does not return): the verification answers its
// caller, whose own context never ends, within the sum of its steps'
// allowances from its lock (early for the read before the check, then the
// grace and the two later steps' bounds) and half a second of margin for
// timer delivery and the handoff, 4.8 s here, saying its check was given up
// (ErrCheckGivenUp, the deadline's), its record holding what its write did.
// The bound is timed from the try that took the lock to the call's return on
// its caller's goroutine (backlog B1097: timed from before the launch to the
// test's receipt, against 2.3 s, it took in the slot, the lock and the
// handoffs). The check's thread ends,
// without a check, once the test lets it go, and the test joins the
// verification's worker, which keeps this process's slot until then, before
// it puts either seam back (backlog B653's third round). The outer-expiry
// case blocks recovery and the answer independently, proves Unknown at expiry,
// then releases recovery and reads INCOMPLETE from disk (ninth round). Its
// recovery is awaited before or after the expiry under one deadline, taken late
// only beside the check's own mark, the expiry timed where the caller returns
// and the write after recovery held at its gate (backlog B1097).
func TestAVerificationPastItsDeadlineReturnsWithItsCallerStillWaiting(t *testing.T) {
	t.Run("worker answer", func(t *testing.T) {
		src := storeWithTracks(t, 5)
		dir, err := backup.Snapshot(t.Context(), src)
		if err != nil {
			t.Fatal(err)
		}
		const deadline = 300 * time.Millisecond
		t.Cleanup(backup.SetVerifyDeadlineForTest(deadline))
		// The check's thread waits until it is let go, then ends without a
		// check, touching nothing of the bundle.
		entered, hung := make(chan struct{}), make(chan struct{})
		var parked atomic.Bool
		t.Cleanup(backup.SetOnLowPriorityForTest(func() {
			if parked.CompareAndSwap(false, true) {
				close(entered)
				<-hung
				runtime.Goexit()
			}
		}))
		// The deadline counts from the lock (verifyHeld), taken as the try of
		// its file answers: the bound's start.
		var locked atomic.Pointer[time.Time]
		t.Cleanup(backup.SetTryLockBackupsForTest(func(f *os.File) error {
			err := fsutil.TryLock(f)
			if now := time.Now(); err == nil && filepath.Dir(f.Name()) == filepath.Dir(dir) {
				locked.CompareAndSwap(nil, &now)
			}
			return err
		}))
		grace := graceBegunOf(t, dir) // the check's grace entry, recorded on the worker; its timer kept
		// Registered last, so run first: the thread let go and the worker
		// joined before the seams are put back.
		letGo := sync.OnceFunc(func() { close(hung) })
		t.Cleanup(func() {
			letGo()
			awaitSlotFree(t)
		})
		callers := joinBackupCallers(t, letGo)
		done := make(chan error, 1)
		var returned time.Time
		var res backup.VerifyResult
		callers.start(func() {
			r, err := backup.VerifySnapshot(context.Background(), dir, backup.VerifyOptions{})
			res, returned = r, time.Now()
			done <- err
		})
		err = receiveWithin(t, done, time.Minute, "a verification past its deadline")
		select { // a launched check enters its grace before the answer
		case <-grace.begun:
		default:
			if locked.Load() == nil {
				t.Fatalf("the verification answered %v with its folder's lock never taken", err)
			}
			t.Fatalf("premise: the verification answered %v before any check entered its grace", err)
		}
		at := locked.Load()
		if at == nil {
			t.Fatal("the verification answered with its folder's lock never taken")
		}
		// The sum of its steps' allowances from the lock (early for the read before the check,
		// then the grace and the two later steps' bounds), plus schedulingMargin, which no
		// allowance covers; its caller's expiry is a separate watchdog.
		const schedulingMargin = 500 * time.Millisecond // timer delivery and the worker-to-caller handoff
		if took, bound := returned.Sub(*at), deadline+4*(backup.StopWriteBound/2)+schedulingMargin; took > bound {
			t.Errorf("a verification past its deadline returned %v after it took its lock; its bound is %v", took, bound)
		}
		awaitEntered(t, entered, "the park of the check")
		if !errors.Is(err, backup.ErrCheckGivenUp) || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a verification past its deadline answered %v, want its check given up at the deadline", err)
		}
		// The record as written follows its write, which may be given up before its rename.
		v := readManifestT(t, dir).Verification
		landed := v != nil && v.DatabaseState == backup.StateIncomplete && slices.Contains(v.DatabaseReasons, backup.ReasonDeadline) &&
			v.FilesState == backup.StateIncomplete && slices.Contains(v.FilesReasons, backup.ReasonDeadline)
		pending := v != nil && v.DatabaseState == backup.StatePending && v.FilesState == backup.StatePending
		if ok := map[backup.WriteOutcome]bool{backup.WriteRecorded: landed, backup.WriteNotDurable: landed, backup.WriteFailed: pending, backup.WriteUnfinished: landed || pending}; !ok[res.Write] {
			t.Errorf("its write %s left the record %+v", res.Write, v)
		}
		if landed { // a rename that landed, however its step ended, is read as written: under this snapshot's name
			requireVerdict(t, "the landed record as a reader lists it", listed(t, dir), backup.StateIncomplete, backup.ReasonDeadline, backup.StateIncomplete, backup.ReasonDeadline)
		}
		letGo()
		awaitSlotFree(t)
		if _, held := backup.StuckCheckOf(filepath.Dir(dir)); held {
			t.Error("the check reads as one still running once its thread has ended")
		}
	})
	t.Run("outer expiration before recovery", func(t *testing.T) {
		c := captureT(t, storeWithTracks(t, 5))
		const deadline = 300 * time.Millisecond
		t.Cleanup(backup.SetVerifyDeadlineForTest(deadline))
		check, recovery, answer := newParking(), newParking(), newParking()
		t.Cleanup(backup.SetOnLowPriorityForTest(check.park))
		// Block the worker before publishOf can reject its completed verdict and
		// fall back to stepIncomplete. Its answer has an independent barrier.
		t.Cleanup(backup.SetAfterCheckForTest(func(dir string) {
			if dir == c.Dir {
				recovery.park()
			}
		}))
		var expired atomic.Bool
		t.Cleanup(backup.SetVerifyHandoffForTest(func(dir string) {
			if dir == c.Dir {
				answer.park()
			}
		}, func(dir string) {
			if dir == c.Dir {
				expired.Store(true)
			}
		}))
		// The write of INCOMPLETE after recovery is held at its gate, so it ends when it answers,
		// never at its own second; the callers' release fires the gate before they are joined.
		gate, restoreGate := backup.SetStepGateForTest(filepath.Dir(c.Dir), filepath.Base(c.Dir), stepOfIncomplete)
		t.Cleanup(restoreGate)
		grace := graceBegunOf(t, c.Dir) // the check's grace entry, recorded on the worker; its timer kept
		graceBegun := func() bool {
			select {
			case <-grace.begun:
				return true
			default:
				return false
			}
		}
		callers := joinBackupCallers(t, func() { check.release(); recovery.release(); answer.release(); gate.FireAll() })
		type returned struct {
			res backup.Result
			at  time.Time // taken on the caller's goroutine as FinishCapture returns
		}
		done := make(chan returned, 1)
		start := time.Now()
		callers.start(func() {
			res := backup.FinishCapture(context.Background(), c, nil, backup.VerifyOptions{LockWait: time.Millisecond})
			done <- returned{res, time.Now()}
		})
		// The worker comes to recovery before or after its caller's expiry answers, all under one
		// deadline; its answer before recovery, or a caller's answer that is no expiry, ends the case.
		timeout, wait := time.After(30*time.Second), done
		var ret returned
		for recovered := false; !recovered; {
			select {
			case <-recovery.entered:
				recovered = true
			case ret = <-wait:
				wait = nil
				if !expired.Load() {
					t.Fatalf("the verification answered %v with no expiry of its caller", ret.res.VerifyErr)
				}
			case <-answer.entered:
				t.Fatalf("premise: the worker reached its answer before the recovery barrier, its check's grace begun %v; its caller answered %v (%v)", graceBegun(), wait == nil, ret.res.VerifyErr)
			case <-timeout:
				if graceBegun() {
					t.Fatalf("a check entered its grace but never reached the recovery barrier; its caller answered %v (%v)", wait == nil, ret.res.VerifyErr)
				}
				t.Fatalf("the worker reached neither the recovery barrier nor its answer, no check entering its grace; its caller answered %v (%v)", wait == nil, ret.res.VerifyErr)
			}
		}
		// Recovery after the caller's expiry is taken only where the check gave up first: its mark.
		if s, held := backup.StuckCheckHere(filepath.Dir(c.Dir)); !held || s.Snapshot != filepath.Base(c.Dir) || s.Step != "its check" {
			t.Fatalf("at recovery the backups folder's mark is %+v (held %v), want this snapshot's check given up", s, held)
		}
		if wait != nil {
			select {
			case ret = <-wait:
			case <-timeout:
				t.Fatal("its caller never answered")
			}
		}
		res := ret.res
		if took, bound := ret.at.Sub(start), deadline+3*backup.StopWriteBound+time.Second; took > bound {
			t.Errorf("outer expiration returned %v after its start; its bound is %v", took, bound)
		}
		if !expired.Load() || res.Verify.Write != backup.WriteUnknown || !errors.Is(res.VerifyErr, context.DeadlineExceeded) {
			t.Fatalf("want forced outer expiry with unknown write and deadline, got expired=%v, %+v", expired.Load(), res)
		}
		if res.Verify.RecordRead {
			t.Error("outer expiry invented a record read-back")
		}
		if v := listed(t, c.Dir); v.DatabaseState != backup.StatePending {
			t.Fatalf("recovery wrote before release: %+v", v)
		}
		recovery.release()
		select {
		case <-answer.entered:
		case <-time.After(30 * time.Second):
			t.Fatal("worker never reached its independent answer barrier")
		}
		requireGatesHeld(t, gate, stepOfIncomplete)
		requireVerdict(t, "recovery after outer expiry", listed(t, c.Dir), backup.StateIncomplete, backup.ReasonDeadline, backup.StateIncomplete, backup.ReasonDeadline)
		check.release()
		answer.release()
		callers.wait(t)
		awaitClean(t)
	})
}

// TestAClaimStoppedWhileItsLockOpenHangsReturnsWithinItsBound: the startup
// pass's claim of a snapshot that owes its check (Claim) runs its steps
// within the same bound as a verification: stopped while the open of the
// backups folder's lock does not answer, it answers its caller within
// StopWriteBound, and the claim that lands once the open answers lets its
// ownership go at once, so the snapshot is no one's.
func TestAClaimStoppedWhileItsLockOpenHangsReturnsWithinItsBound(t *testing.T) {
	src := storeWithTracks(t, 5)
	c := captureT(t, src)
	c.Release()
	entered, release := make(chan struct{}), make(chan struct{})
	var once, released sync.Once
	letGo := func() { released.Do(func() { close(release) }) }
	t.Cleanup(func() {
		letGo()
		awaitVerificationEnd(t, c.Dir)
	})
	t.Cleanup(backup.SetOpenBackupsLockForTest(func(dir, name string) (*os.File, error) {
		once.Do(func() {
			close(entered)
			<-release
		})
		return fsutil.OpenLockFile(dir, name)
	}))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	type answer struct {
		c   *backup.Capture
		err error
	}
	callers := joinBackupCallers(t, func() { letGo(); cancel() })
	done := make(chan answer, 1)
	callers.start(func() {
		claimed, err := backup.Claim(ctx, c.Dir, filepath.Dir(c.Dir))
		done <- answer{claimed, err}
	})
	<-entered
	stoppedAt := time.Now()
	cancel()
	a := requireReturnedWithin(t, done, stoppedAt, backup.StopWriteBound+time.Second, "a claim stopped in its lock's open")
	if a.err == nil || a.c != nil {
		t.Errorf("a claim stopped in its lock's open answered %+v, %v; want no claim and the stop", a.c, a.err)
	}
	letGo()
	awaitVerificationEnd(t, c.Dir)
}
