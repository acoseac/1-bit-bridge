package backup

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// TestTwoHoldsGivenUpUnderOneKeyEachStandsUntilItsOwnEnd: two holds given up
// whose marks share a key, as a verification's worker (which holds this
// process's slot) and the write of INCOMPLETE it starts for a stop that came
// before its lock (abandonPending, which holds the lock) do, each hold the
// folder until each is let go, in whichever order they end: the record of
// holds given up keeps every mark a key stands under, and a mark's end takes
// its own alone (backlog B653's fourth round). Red where a key held one mark:
// the later overwrote the earlier and its end erased the key while the
// earlier hold still stood, which the step test's abandonPending case, run
// twenty times under the race detector, failed on three times in twelve.
func TestTwoHoldsGivenUpUnderOneKeyEachStandsUntilItsOwnEnd(t *testing.T) {
	root := t.TempDir()
	key := spellingKey(root)
	for _, order := range []string{"the later ends first", "the earlier ends first"} {
		t.Run(order, func(t *testing.T) {
			earlier := markStuck([]string{key}, "", StuckCheck{Snapshot: "earlier"})
			later := markStuck([]string{key}, "", StuckCheck{Snapshot: "later"})
			first, second, standing := later, earlier, "earlier"
			if order == "the earlier ends first" {
				first, second, standing = earlier, later, "later"
			}
			first.drop()
			if c, held := stuckBy(root); !held || c.Snapshot != standing {
				t.Errorf("once one hold ended, the folder reads %+v, %v; want the %s hold's mark standing", c, held, standing)
			}
			second.drop()
			if c, held := stuckBy(root); held {
				t.Errorf("once both holds ended, the folder still reads %+v", c)
			}
		})
	}
}

// TestLocalHoldWaitTracksMultipleMarksSpellingsAndAlreadyDropped exercises the
// B1406 local-mark release notification: release between observation and
// subscription returns an already-closed channel, multiple marks under one
// key or across spelling/resolved keys keep the waiter open until the last
// drops, unrelated folder drops do not wake it, cancel unregisters cleanly,
// and non-verification or non-matching origins are rejected.
func TestLocalHoldWaitTracksMultipleMarksSpellingsAndAlreadyDropped(t *testing.T) {
	root := t.TempDir()
	other := t.TempDir()
	key := spellingKey(root)
	otherKey := spellingKey(other)
	origins := map[uint64]bool{77: true}

	t.Run("release between observation and subscription", func(t *testing.T) {
		m := markStuckAfter([]string{key}, "", StuckCheck{Snapshot: "s1", Step: stepCheck, Since: time.Now().UTC()}, nil, 77)
		wait, ok := VerificationHoldHere(root, "s1", origins)
		if !ok {
			m.drop()
			t.Fatal("expected matching verification hold")
		}
		errRefusal := stillRunningMark(m)
		waitFromErr, ok := VerificationHoldOfError(errRefusal, origins, root)
		if !ok {
			m.drop()
			t.Fatal("expected VerificationHoldOfError match")
		}
		// Drop BEFORE subscribing: both handles must return an already-closed channel.
		m.drop()
		ch1, cancel1 := wait.Subscribe()
		defer cancel1()
		select {
		case <-ch1:
		default:
			t.Fatal("Subscribe after drop did not return closed channel")
		}
		ch2, cancel2 := waitFromErr.Subscribe()
		defer cancel2()
		select {
		case <-ch2:
		default:
			t.Fatal("VerificationHoldOfError Subscribe after drop did not return closed channel")
		}
	})

	t.Run("multiple marks under one key and unrelated folder drop", func(t *testing.T) {
		m1 := markStuckAfter([]string{key}, "", StuckCheck{Snapshot: "s1", Step: stepCheck, Since: time.Now().UTC()}, nil, 77)
		m2 := markStuckAfter([]string{key}, "", StuckCheck{Snapshot: "s1", Step: stepIncomplete, Since: time.Now().UTC()}, nil, 77)
		mOther := markStuckAfter([]string{otherKey}, "", StuckCheck{Snapshot: "s2", Step: stepCheck, Since: time.Now().UTC()}, nil, 77)
		defer m1.drop()
		defer m2.drop()
		defer mOther.drop()

		wait, ok := VerificationHoldHere(root, "s1", origins)
		if !ok {
			t.Fatal("expected match")
		}
		ch, cancel := wait.Subscribe()
		defer cancel()

		// Unrelated folder drop must not wake root's waiter.
		mOther.drop()
		select {
		case <-ch:
			t.Fatal("unrelated folder drop woke waiter")
		default:
		}
		// Dropping only the first of two marks under key must keep waiter open.
		m1.drop()
		select {
		case <-ch:
			t.Fatal("dropping first of two marks woke waiter early")
		default:
		}
		// Dropping the last mark closes ch immediately.
		m2.drop()
		select {
		case <-ch:
		default:
			t.Fatal("dropping last mark did not close waiter")
		}
	})

	t.Run("matched mark carrying spelling and resolved keys waits for resolved-only sibling mark", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlink spelling check is Unix-only")
		}
		parent := t.TempDir()
		realDir := filepath.Join(parent, "real")
		if err := os.MkdirAll(realDir, 0o700); err != nil {
			t.Fatal(err)
		}
		linkDir := filepath.Join(parent, "link")
		if err := os.Symlink(realDir, linkDir); err != nil {
			t.Fatal(err)
		}
		realKey := ownerKey(realDir)
		linkKey := spellingKey(linkDir)
		// First mark carries both the spelling and resolved keys, as a hold
		// that took the lock does (hold.go); second mark stands only under
		// the resolved key. VerificationHoldHere looks up by spelling alone
		// without asking the filesystem and watches all keys of the matched mark.
		mLocked := markStuckAfter([]string{linkKey, realKey}, "", StuckCheck{Snapshot: "s1", Step: stepCheck, Since: time.Now().UTC()}, nil, 77)
		mRealOnly := markStuckAfter([]string{realKey}, "", StuckCheck{Snapshot: "s1", Step: stepIncomplete, Since: time.Now().UTC()}, nil, 77)
		defer mLocked.drop()
		defer mRealOnly.drop()

		wait, ok := VerificationHoldHere(linkDir, "s1", origins)
		if !ok {
			t.Fatal("expected VerificationHoldHere match through symlink spelling")
		}
		ch, cancel := wait.Subscribe()
		defer cancel()

		mLocked.drop()
		select {
		case <-ch:
			t.Fatal("waiter woke while resolved-key mark still stood")
		default:
		}
		mRealOnly.drop()
		select {
		case <-ch:
		default:
			t.Fatal("waiter did not close after both marks dropped")
		}
	})

	t.Run("cancel unregisters and filters reject non-matching marks", func(t *testing.T) {
		mRestore := markStuckAfter([]string{key}, "", StuckCheck{Snapshot: "s1", Step: stepReadSnapshot, Since: time.Now().UTC(), Restore: true}, nil, 77)
		mPrune := markStuckAfter([]string{key}, "", StuckCheck{Snapshot: "", Step: stepPruning, Since: time.Now().UTC()}, nil, 77)
		mOtherOrigin := markStuckAfter([]string{key}, "", StuckCheck{Snapshot: "s1", Step: stepCheck, Since: time.Now().UTC()}, nil, 88)
		mNoOrigin := markStuckAfter([]string{key}, "", StuckCheck{Snapshot: "s1", Step: stepCheck, Since: time.Now().UTC()}, nil, 0)
		defer mRestore.drop()
		defer mPrune.drop()
		defer mOtherOrigin.drop()
		defer mNoOrigin.drop()

		if _, ok := VerificationHoldHere(root, "", origins); ok {
			t.Fatal("VerificationHoldHere matched restore, prune, other origin or zero origin")
		}
		for _, m := range []*stuckMark{mRestore, mPrune, mOtherOrigin, mNoOrigin} {
			if _, ok := VerificationHoldOfError(stillRunningMark(m), origins, root); ok {
				t.Fatalf("VerificationHoldOfError matched disallowed mark %+v (origin=%d)", m.check, m.origin)
			}
		}

		// Cancel unregisters a waiter cleanly.
		mMatch := markStuckAfter([]string{key}, "", StuckCheck{Snapshot: "s1", Step: stepCheck, Since: time.Now().UTC()}, nil, 77)
		wait, ok := VerificationHoldHere(root, "s1", origins)
		if !ok {
			mMatch.drop()
			t.Fatal("expected match for verification mark with matching origin")
		}
		ch, cancel := wait.Subscribe()
		cancel()
		cancel() // idempotent
		mMatch.drop()
		mRestore.drop()
		mPrune.drop()
		mOtherOrigin.drop()
		mNoOrigin.drop()
		select {
		case <-ch:
			t.Fatal("cancelled waiter channel should not have been closed")
		default:
		}
	})

	t.Run("origin active hold tracks hold lifetime", func(t *testing.T) {
		const orig uint64 = 9001
		if OriginHasActiveHold(orig) {
			t.Fatal("unexpected active hold before newHold")
		}
		ctx := WithHoldOrigin(context.Background(), orig)
		h := newHold(ctx, "s1", root)
		if !OriginHasActiveHold(orig) {
			h.drop()
			t.Fatal("expected OriginHasActiveHold true while hold active")
		}
		h.drop()
		if OriginHasActiveHold(orig) {
			t.Fatal("expected OriginHasActiveHold false after drop")
		}
	})
}
