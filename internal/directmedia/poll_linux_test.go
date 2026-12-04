//go:build linux

package directmedia

import (
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

// TestEachPollFiresItsSignalOnceItsSnapshotIsStored: a channel taken from
// the signal before a poll is closed by it, and the snapshot read after the
// close is that poll's; Poll called in place of a tick fires it too, and a
// channel taken after a poll waits for the next.
func TestEachPollFiresItsSignalOnceItsSnapshotIsStored(t *testing.T) {
	f := newFixture(t)
	c := newClock()
	f.putJSON(MarkerFile, markerDoc(MigrationDirectEnabled))
	f.putJSON(PolicyFile, policyDoc(c.Now(), 1, DeliveryDirect))
	f.putJSON(HoldFile, holdDoc(c.Now(), 1, HoldActive, nil, 3))
	sig := NewPollSignal()
	r := New(Config{StateDir: f.dir, DirectMedia: true, Owners: f.owners, Now: c.Now, Trust: f.trust(), Polls: sig})
	before := sig.Next()
	got := r.Poll()
	select {
	case <-before:
	default:
		t.Fatal("a poll left the channel taken before it open")
	}
	if r.Snapshot() != got || got.Hold.State != HoldActive || got.Hold.Epoch != 3 {
		t.Fatalf("the snapshot read after the signal is %+v", r.Snapshot().Hold)
	}
	after := sig.Next()
	select {
	case <-after:
		t.Fatal("a channel taken after the poll is closed already")
	default:
	}
	c.advance(PollInterval)
	r.Poll()
	select {
	case <-after:
	default:
		t.Fatal("the next poll left the waiting channel open")
	}
}

// TestAMetricsSocketThatDoesNotServeMakesNoPolicyCurrent: a poll that finds
// the metrics socket not serving names directMedia.metricsSocket among what
// cannot run and publishes the policy taken unvouched, never current; the
// next poll that finds it serving publishes it current again; a reader with
// no MetricsServing asks nothing.
func TestAMetricsSocketThatDoesNotServeMakesNoPolicyCurrent(t *testing.T) {
	f := newFixture(t)
	c := newClock()
	f.putJSON(MarkerFile, markerDoc(MigrationDirectEnabled))
	f.putJSON(PolicyFile, policyDoc(c.Now(), 1, DeliveryDirect))
	f.putJSON(HoldFile, holdDoc(c.Now(), 1, HoldActive, nil, 3))
	var serving atomic.Bool
	r := New(Config{StateDir: f.dir, DirectMedia: true, Owners: f.owners, Now: c.Now, Trust: f.trust(),
		MetricsServing: serving.Load})
	s := r.Poll()
	if !slices.Equal(s.CannotRun, []string{"directMedia.metricsSocket"}) || s.Policy.State != PolicyUnvouched || s.PolicyCurrentAt(c.Now()) {
		t.Fatalf("beside a socket that does not serve: cannot run %v, the policy %s, current %v",
			s.CannotRun, s.Policy.State, s.PolicyCurrentAt(c.Now()))
	}
	serving.Store(true)
	c.advance(time.Second)
	s = r.Poll()
	if len(s.CannotRun) != 0 || s.Policy.State != PolicyCurrent || !s.PolicyCurrentAt(c.Now()) {
		t.Fatalf("beside a socket that serves: cannot run %v, the policy %s", s.CannotRun, s.Policy.State)
	}
	plain := f.reader(c, true).Poll()
	if len(plain.CannotRun) != 0 || plain.Policy.State != PolicyCurrent {
		t.Fatalf("a reader that asks nothing of the socket: cannot run %v, the policy %s", plain.CannotRun, plain.Policy.State)
	}
}
