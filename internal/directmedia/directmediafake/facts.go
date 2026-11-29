// Package directmediafake is the byte routes' test fakes (backlog B1004
// PR 3b): a stand-in for the Reader on a clock the test moves, and a
// transport for one response whose writes the test holds. Like
// net/http/httptest it is imported only by tests.
package directmediafake

import (
	"net/http"
	"sync"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/directmedia"
)

// Facts is a stand-in for the Reader in a byte route's tests: the snapshot
// the test sets, on a clock the test moves, each Publish a poll that wakes
// every waiting renewer. It implements directmedia.Facts and
// directmedia.Polls, so a Guard takes it whole; its Now is the Guard's
// clock. Safe for concurrent use.
type Facts struct {
	mu   sync.Mutex
	snap *directmedia.Snapshot
	now  time.Time
	next chan struct{}
}

// NewFacts is a stand-in at now, holding s.
func NewFacts(now time.Time, s *directmedia.Snapshot) *Facts {
	return &Facts{snap: s, now: now, next: make(chan struct{})}
}

// Snapshot is the snapshot set last.
func (f *Facts) Snapshot() *directmedia.Snapshot {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.snap
}

// HoldAdmits is the writer's rule on the stand-in's clock.
func (f *Facts) HoldAdmits(epoch int64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.snap.Hold.AdmitsAt(epoch, f.now)
}

// Now is the stand-in's clock.
func (f *Facts) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

// Next is a channel closed at the next Publish.
func (f *Facts) Next() <-chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.next
}

// Publish stores s, as a poll does, and then wakes every waiter.
func (f *Facts) Publish(s *directmedia.Snapshot) {
	f.mu.Lock()
	f.snap = s
	close(f.next)
	f.next = make(chan struct{})
	f.mu.Unlock()
}

// Advance moves the clock by d.
func (f *Facts) Advance(d time.Duration) {
	f.mu.Lock()
	f.now = f.now.Add(d)
	f.mu.Unlock()
}

// Policy is a policy taken at now, current for ten minutes: version,
// direct delivery, no cutoff and nothing pending.
func Policy(now time.Time, version int64) *directmedia.Policy {
	return &directmedia.Policy{
		Version: version, IssuedAt: now, ValidUntil: now.Add(10 * time.Minute),
		DeliveryMode: directmedia.DeliveryDirect, PublicationPending: []directmedia.Representation{},
	}
}

// Active is a library hold confirmed at now, active at epoch, its file
// valid for ten minutes.
func Active(now time.Time, epoch int64) directmedia.Hold {
	return directmedia.Hold{State: directmedia.HoldActive, Epoch: epoch, Since: now.Add(-time.Hour),
		CheckedAt: now, Version: epoch, ValidUntil: now.Add(10 * time.Minute), Generation: uint64(epoch)}
}

// Held is a library hold confirmed at now, held at epoch for reasons.
func Held(now time.Time, epoch int64, reasons ...string) directmedia.Hold {
	h := Active(now, epoch)
	h.State, h.Reasons = directmedia.HoldHeld, reasons
	return h
}

// Migrated is the snapshot of a direct_enabled tenant at now: the marker
// taken, p taken and current beside settings that all run, and hold.
func Migrated(now time.Time, p *directmedia.Policy, hold directmedia.Hold) *directmedia.Snapshot {
	return &directmedia.Snapshot{
		PolledAt: now, Owners: []int{0},
		Marker: directmedia.MarkerReading{State: directmedia.MigrationDirectEnabled, Since: now.Add(-time.Hour)},
		Policy: directmedia.PolicyReading{State: directmedia.PolicyCurrent, Taken: p},
		Hold:   hold,
	}
}

// ServeAsync runs h on a goroutine of its own, as net/http runs a handler,
// and answers the value it panicked with, nil where it returned.
func ServeAsync(h http.Handler, w http.ResponseWriter, r *http.Request) <-chan any {
	out := make(chan any, 1)
	go func() {
		defer func() { out <- recover() }()
		h.ServeHTTP(w, r)
	}()
	return out
}
