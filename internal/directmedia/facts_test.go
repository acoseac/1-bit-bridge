package directmedia_test

import (
	"strconv"
	"sync"
	"testing"
	"time"

	dm "github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/directmedia/directmediafake"
)

// testClock is a clock a test moves.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// TestAPublicationFactStandsForItsIdentityAndItsLifetime: a fact is of one
// path at one stat, stands FactLifetime from its recording (recorded again,
// from then), and goes with the signer's direct answer for it.
func TestAPublicationFactStandsForItsIdentityAndItsLifetime(t *testing.T) {
	clock := &testClock{now: classifyAt}
	l := dm.NewLearned(clock.Now)
	l.RecordPublication(testRel, 10, 20)
	switch {
	case !l.PublicationPending(testRel, 10, 20):
		t.Fatal("a fact just recorded does not stand")
	case l.PublicationPending(testRel, 10, 21), l.PublicationPending(testRel, 11, 20), l.PublicationPending("Artist/Album/02.flac", 10, 20):
		t.Fatal("a fact stands for another identity: a replacement changes the stat, and with it the fact")
	}
	clock.advance(dm.FactLifetime - time.Nanosecond)
	if !l.PublicationPending(testRel, 10, 20) || l.Publications() != 1 {
		t.Fatal("a fact is gone before its lifetime ended")
	}
	l.RecordPublication(testRel, 10, 20)
	clock.advance(time.Second)
	if !l.PublicationPending(testRel, 10, 20) {
		t.Fatal("a fact recorded again does not stand from then")
	}
	clock.advance(dm.FactLifetime)
	if l.PublicationPending(testRel, 10, 20) || l.Publications() != 0 {
		t.Fatal("a fact stands past its lifetime")
	}
	l.RecordPublication(testRel, 10, 20)
	l.ClearPublication(testRel, 10, 20)
	if l.PublicationPending(testRel, 10, 20) {
		t.Fatal("the signer's direct answer for an identity leaves its fact standing")
	}
}

// TestThePublicationFactsAreBoundedOldestFirst: past MaxPublicationFacts
// the oldest fact is dropped.
func TestThePublicationFactsAreBoundedOldestFirst(t *testing.T) {
	clock := &testClock{now: classifyAt}
	l := dm.NewLearned(clock.Now)
	for i := 0; i <= dm.MaxPublicationFacts; i++ {
		l.RecordPublication("f/"+strconv.Itoa(i), 1, 1)
	}
	if n := l.Publications(); n != dm.MaxPublicationFacts {
		t.Fatalf("%d facts stand, want the bound %d", n, dm.MaxPublicationFacts)
	}
	if l.PublicationPending("f/0", 1, 1) || !l.PublicationPending("f/1", 1, 1) || !l.PublicationPending("f/"+strconv.Itoa(dm.MaxPublicationFacts), 1, 1) {
		t.Fatal("the bound dropped another fact than the oldest")
	}
}

// TestTheRollbackFactStandsAtTheHighestVersionForItsLifetime: the fact
// names the highest version a rollback answer named, a lower one leaves it,
// and it ends at its lifetime; a policy at or above it supersedes it (the
// classifier's comparison, pinned in its table), a heartbeat of an earlier
// policy never.
func TestTheRollbackFactStandsAtTheHighestVersionForItsLifetime(t *testing.T) {
	clock := &testClock{now: classifyAt}
	l := dm.NewLearned(clock.Now)
	if _, ok := l.Rollback(); ok {
		t.Fatal("a rollback fact stands with none recorded")
	}
	l.RecordRollback(43)
	l.RecordRollback(41)
	if v, ok := l.Rollback(); !ok || v != 43 {
		t.Fatalf("the rollback fact is %d, %v; want 43", v, ok)
	}
	req := dm.Request{Surface: dm.SurfaceV1, ClientVersion: "2.4", Path: testFile}
	s := directmediafake.Migrated(classifyAt, directmediafake.Policy(classifyAt, 42), directmediafake.Active(classifyAt, 7))
	eligibleCutoff(s)
	st := dm.State{Snapshot: s, Learned: l, LibraryRoot: testMount, Now: classifyAt}
	if d := dm.Classify(req, st); d.Class != dm.ClassOperatorRollback {
		t.Fatalf("a heartbeat of the policy below the fact decides %+v, want operator_rollback", d)
	}
	s.Policy.Taken = directmediafake.Policy(classifyAt, 43)
	eligibleCutoff(s)
	if d := dm.Classify(req, st); d.Class != dm.ClassEligible {
		t.Fatalf("a policy at the fact's version decides %+v, want eligible", d)
	}
	clock.advance(dm.FactLifetime)
	if _, ok := l.Rollback(); ok {
		t.Fatal("the rollback fact stands past its lifetime")
	}
}
