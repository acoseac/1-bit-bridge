package directmedia_test

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	dm "github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/directmedia/directmediafake"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// The library hold's cut, on a transport the test holds and a clock and
// polls it drives: no sleep, each wait bounded by guardWait, a watchdog.

const guardWait = 20 * time.Second

// eligibleSnapshot is a direct_enabled tenant's snapshot at now whose
// original is eligible for an app at 2.4, the hold active at epoch.
func eligibleSnapshot(now time.Time, epoch int64) *dm.Snapshot {
	s := directmediafake.Migrated(now, directmediafake.Policy(now, 42), directmediafake.Active(now, epoch))
	s.Policy.Taken.LegacyCutoff = &dm.Cutoff{Since: now.Add(-24 * time.Hour), MinClientVersion: "2.4"}
	return s
}

// heldSnapshot is eligibleSnapshot's, the library held at epoch.
func heldSnapshot(now time.Time, epoch int64) *dm.Snapshot {
	s := eligibleSnapshot(now, epoch)
	s.Hold = directmediafake.Held(now, epoch, "fair_use")
	return s
}

// guardOver is a guard over f, its transports' deadlines Conns'.
func guardOver(f *directmediafake.Facts) (*dm.Guard, *dm.Counters) {
	c := dm.NewCounters(f.Now())
	return dm.NewGuard(dm.GuardConfig{Facts: f, Polls: f, Now: f.Now, Counters: c, LibraryRoot: testMount,
		Deadline: directmediafake.ConnDeadline}), c
}

// getFrom is a GET from an app at 2.4.
func getFrom() *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/v1/download?path=x", nil)
	r.Header.Set("X-Client-Version", "2.4")
	return r
}

// original is the request for the test's original.
var original = dm.Request{Surface: dm.SurfaceV1, Path: testFile, Size: 4 << 20, MTimeNs: 1}

// stream writes each of writes to body on a goroutine of its own, as
// http.ServeContent's copy does, end deferred as a route defers it, and
// answers the value it panicked with, nil where it returned.
func stream(body http.ResponseWriter, end func(), writes ...[]byte) <-chan any {
	out := make(chan any, 1)
	go func() {
		defer func() { out <- recover() }()
		defer end()
		for _, p := range writes {
			if _, err := body.Write(p); err != nil {
				return
			}
		}
	}()
	return out
}

func within[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(guardWait):
		t.Fatalf("%s did not come within %s", what, guardWait)
	}
	var zero T
	return zero
}

// TestAHoldPlacedMidBodyCutsItAtTheNextBoundedWrite: an eligible body,
// one write of a MiB split into pieces of MaxBoundedWrite, the library held
// while its first piece is in the transport: that piece ends, no piece
// after it begins, the bytes taken are at most one piece past the change,
// counted, and the handler is aborted after the cut is said.
func TestAHoldPlacedMidBodyCutsItAtTheNextBoundedWrite(t *testing.T) {
	rec := loggingtest.Record(t)
	f := directmediafake.NewFacts(classifyAt, eligibleSnapshot(classifyAt, 7))
	g, counters := guardOver(f)
	conn := directmediafake.NewConn(f)
	conn.Hold()
	var cuts atomic.Int32
	d, body, end := g.Admit(conn, getFrom(), original, func() { cuts.Add(1) })
	if d != (dm.Decision{Class: dm.ClassEligible, Epoch: 7}) || body == nil {
		t.Fatalf("admitted %+v", d)
	}
	done := stream(body, end, bytes.Repeat([]byte{1}, 4*dm.MaxBoundedWrite))
	within(t, conn.Entered(), "the first piece")
	f.Publish(heldSnapshot(classifyAt, 8))
	if !conn.Let(guardWait) {
		t.Fatal("the first piece was never let go")
	}
	if v := within(t, done, "end of the body"); v != http.ErrAbortHandler {
		t.Fatalf("the body ended with %v, want the handler aborted", v)
	}
	if n := conn.Writes(); n != 1 {
		t.Errorf("%d pieces began, want the one in flight at the change", n)
	}
	if n := len(conn.Body()); n != dm.MaxBoundedWrite {
		t.Errorf("the transport took %d bytes, want one piece, %d", n, dm.MaxBoundedWrite)
	}
	if got := counters.Bytes(dm.ClassEligible); got != dm.MaxBoundedWrite {
		t.Errorf("counted %d eligible bytes, want %d", got, dm.MaxBoundedWrite)
	}
	if cuts.Load() != 1 {
		t.Errorf("onCut told %d times, want once", cuts.Load())
	}
	lines := rec.Lines("direct media: the library hold cut a body it no longer admits")
	if len(lines) != 1 || !strings.Contains(lines[0], "class=eligible") || !strings.Contains(lines[0], "bytes=262144") {
		t.Errorf("the cut said %q", lines)
	}
	if got := rec.Carrying(testFile, testRel); len(got) != 0 {
		t.Errorf("a line names the path: %q", got)
	}
}

// TestAStalledWriteStartedJustBeforeExpiryEndsAtTheDeadline: admitted on a
// confirmation at t0, no poll after it; a write that starts at t0 plus 4.9 s
// is not ended at 4.95 s and is ended at 5 s, the hold's deadline, having
// taken part of its bytes, counted; the body is then cut.
func TestAStalledWriteStartedJustBeforeExpiryEndsAtTheDeadline(t *testing.T) {
	f := directmediafake.NewFacts(classifyAt, eligibleSnapshot(classifyAt, 7))
	g, counters := guardOver(f)
	conn := directmediafake.NewConn(f)
	conn.Partial = 1000
	d, body, end := g.Admit(conn, getFrom(), original, nil)
	if d.Class != dm.ClassEligible {
		t.Fatalf("admitted %+v", d)
	}
	if set := within(t, conn.Sets(), "the admission's deadline"); !set.Equal(classifyAt.Add(dm.ConfirmBound)) {
		t.Fatalf("the admission set the deadline at %s, want the confirmation plus %s", set, dm.ConfirmBound)
	}
	f.Advance(4900 * time.Millisecond)
	conn.Hold()
	done := stream(body, end, bytes.Repeat([]byte{2}, 32<<10))
	within(t, conn.Entered(), "the write")
	f.Advance(50 * time.Millisecond)
	conn.Poke()
	if at := within(t, conn.Looks(), "a look"); !at.Equal(classifyAt.Add(4950 * time.Millisecond)) {
		t.Fatalf("the write looked at %s", at)
	}
	select {
	case v := <-done:
		t.Fatalf("the write ended before the deadline: %v", v)
	default:
	}
	f.Advance(50 * time.Millisecond)
	conn.Poke()
	if at := within(t, conn.Looks(), "a look"); !at.Equal(classifyAt.Add(dm.ConfirmBound)) {
		t.Fatalf("the write's last look was at %s, want the deadline", at)
	}
	if v := within(t, done, "end of the body"); v != http.ErrAbortHandler {
		t.Fatalf("the body ended with %v, want the handler aborted", v)
	}
	if n, got := len(conn.Body()), counters.Bytes(dm.ClassEligible); n != 1000 || got != 1000 {
		t.Errorf("the write took %d bytes and %d were counted, want 1000 each", n, got)
	}
}

// TestAHealthyBlockedWriteOutlivesTheConfirmationBoundUnderAnActiveHold: a
// write blocked for twelve seconds, more than ConfirmBound, while each poll
// two seconds apart confirms the hold, has its deadline extended at each and
// is never cut; once the reader reads again the body completes.
func TestAHealthyBlockedWriteOutlivesTheConfirmationBoundUnderAnActiveHold(t *testing.T) {
	f := directmediafake.NewFacts(classifyAt, eligibleSnapshot(classifyAt, 7))
	g, counters := guardOver(f)
	conn := directmediafake.NewConn(f)
	conn.Hold()
	_, body, end := g.Admit(conn, getFrom(), original, nil)
	within(t, conn.Sets(), "the admission's deadline")
	done := stream(body, end, bytes.Repeat([]byte{3}, 32<<10), bytes.Repeat([]byte{4}, 32<<10))
	within(t, conn.Entered(), "the write")
	for i := 1; i <= 6; i++ {
		f.Advance(2 * time.Second)
		now := f.Now()
		f.Publish(eligibleSnapshot(now, 7))
		if set := within(t, conn.Sets(), "a renewal"); !set.Equal(now.Add(dm.ConfirmBound)) {
			t.Fatalf("poll %d renewed the deadline to %s, want %s", i, set, now.Add(dm.ConfirmBound))
		}
		conn.Poke()
		within(t, conn.Looks(), "a look")
	}
	conn.Unhold()
	if !conn.Let(guardWait) {
		t.Fatal("the held write was cut before it was let go")
	}
	if v := within(t, done, "end of the body"); v != nil {
		t.Fatalf("the body ended with %v, want it whole", v)
	}
	if n := counters.Bytes(dm.ClassEligible); n != 64<<10 {
		t.Errorf("counted %d bytes, want the body's %d", n, 64<<10)
	}
	if conn.Cleared() != 1 {
		t.Errorf("the deadline was lifted %d times at the body's end, want once", conn.Cleared())
	}
}

// TestTwoBlockedTransfersRenewApartAndAFinishedOneStops: two blocked bodies
// across ConfirmBound, renewed at each poll; one finishes, its renewer is
// joined with its handler, and the other keeps renewing alone.
func TestTwoBlockedTransfersRenewApartAndAFinishedOneStops(t *testing.T) {
	f := directmediafake.NewFacts(classifyAt, eligibleSnapshot(classifyAt, 7))
	g, _ := guardOver(f)
	a, b := directmediafake.NewConn(f), directmediafake.NewConn(f)
	a.Hold()
	b.Hold()
	_, bodyA, endA := g.Admit(a, getFrom(), original, nil)
	_, bodyB, endB := g.Admit(b, getFrom(), original, nil)
	within(t, a.Sets(), "a's deadline")
	within(t, b.Sets(), "b's deadline")
	doneA := stream(bodyA, endA, []byte("a"))
	doneB := stream(bodyB, endB, []byte("b"))
	within(t, a.Entered(), "a's write")
	within(t, b.Entered(), "b's write")
	poll := func() time.Time {
		f.Advance(2 * time.Second)
		now := f.Now()
		f.Publish(eligibleSnapshot(now, 7))
		return now
	}
	for i := 0; i < 3; i++ {
		now := poll()
		for name, c := range map[string]*directmediafake.Conn{"a": a, "b": b} {
			if set := within(t, c.Sets(), name+"'s renewal"); !set.Equal(now.Add(dm.ConfirmBound)) {
				t.Fatalf("%s renewed to %s", name, set)
			}
		}
	}
	a.Unhold()
	a.Let(guardWait)
	if v := within(t, doneA, "a's end"); v != nil {
		t.Fatalf("a ended with %v", v)
	}
	for i := 0; i < 3; i++ {
		now := poll()
		if set := within(t, b.Sets(), "b's renewal"); !set.Equal(now.Add(dm.ConfirmBound)) {
			t.Fatalf("b renewed to %s", set)
		}
	}
	select {
	case set := <-a.Sets():
		t.Fatalf("a finished body's renewer still renews: %s", set)
	default:
	}
	b.Unhold()
	b.Let(guardWait)
	if v := within(t, doneB, "b's end"); v != nil {
		t.Fatalf("b ended with %v", v)
	}
}

// TestAHoldPlacedWhileTheLastBytesWaitInTheTransportCutsThem: every write
// of an eligible body taken, its last bytes held in the transport at the
// route's end, the library held and the clock past the deadline no poll
// extends: the end's flush ends with the deadline, the body is cut and onCut
// told, and its deadline is not lifted.
func TestAHoldPlacedWhileTheLastBytesWaitInTheTransportCutsThem(t *testing.T) {
	f := directmediafake.NewFacts(classifyAt, eligibleSnapshot(classifyAt, 7))
	g, counters := guardOver(f)
	conn := directmediafake.NewConn(f)
	conn.HoldFlush()
	var cuts atomic.Int32
	_, body, end := g.Admit(conn, getFrom(), original, func() { cuts.Add(1) })
	within(t, conn.Sets(), "the admission's deadline")
	done := stream(body, end, bytes.Repeat([]byte{5}, 4<<10))
	within(t, conn.Flushes(), "the end's flush")
	f.Publish(heldSnapshot(classifyAt, 8))
	f.Advance(dm.ConfirmBound)
	conn.Poke()
	within(t, conn.Looks(), "the flush's look at its deadline")
	if v := within(t, done, "the end of the body"); v != http.ErrAbortHandler {
		t.Fatalf("the body ended with %v, want the handler aborted", v)
	}
	if cuts.Load() != 1 || conn.Cleared() != 0 {
		t.Errorf("onCut told %d times and the deadline lifted %d, want once and never", cuts.Load(), conn.Cleared())
	}
	if got := counters.Bytes(dm.ClassEligible); got != 4<<10 {
		t.Errorf("counted %d, want the %d bytes the writes took", got, 4<<10)
	}
}

// endOnce runs a route's end on the test's goroutine and answers the value
// it panicked with, nil where it returned.
func endOnce(end func()) (v any) {
	defer func() { v = recover() }()
	end()
	return nil
}

// TestAHoldPlacedBeforeTheBodysEndCutsItWithoutAFlush: every write taken,
// the library held before the route's end: the end cuts the body and hands
// the transport nothing more, no flush begun.
func TestAHoldPlacedBeforeTheBodysEndCutsItWithoutAFlush(t *testing.T) {
	f := directmediafake.NewFacts(classifyAt, eligibleSnapshot(classifyAt, 7))
	g, _ := guardOver(f)
	conn := directmediafake.NewConn(f)
	var cuts atomic.Int32
	_, body, end := g.Admit(conn, getFrom(), original, func() { cuts.Add(1) })
	if v := writeOnce(body, []byte("every byte")); v != nil {
		t.Fatalf("the write ended %v", v)
	}
	f.Publish(heldSnapshot(classifyAt, 8))
	if v := endOnce(end); v != http.ErrAbortHandler || cuts.Load() != 1 {
		t.Fatalf("the end answered %v, onCut told %d times; want the cut, once", v, cuts.Load())
	}
	select {
	case i := <-conn.Flushes():
		t.Errorf("flush %d began after the hold was placed", i)
	default:
	}
}

// TestAFlushHeldAcrossAConfirmingPollEndsTheBodyWhole: the route's end's
// flush held in the transport past the admission's deadline while a poll
// confirms the hold, the library then held while it still waits: the
// deadline is extended, the flush answers nil, and the body ends whole,
// never cut once its flush has answered, its deadline lifted once.
func TestAFlushHeldAcrossAConfirmingPollEndsTheBodyWhole(t *testing.T) {
	f := directmediafake.NewFacts(classifyAt, eligibleSnapshot(classifyAt, 7))
	g, _ := guardOver(f)
	conn := directmediafake.NewConn(f)
	conn.HoldFlush()
	var cuts atomic.Int32
	_, body, end := g.Admit(conn, getFrom(), original, func() { cuts.Add(1) })
	within(t, conn.Sets(), "the admission's deadline")
	done := stream(body, end, []byte("the body"))
	within(t, conn.Flushes(), "the end's flush")
	f.Advance(4 * time.Second)
	f.Publish(eligibleSnapshot(f.Now(), 7))
	if set := within(t, conn.Sets(), "the renewal"); !set.Equal(classifyAt.Add(4*time.Second + dm.ConfirmBound)) {
		t.Fatalf("the renewal set the deadline at %s", set)
	}
	f.Advance(2 * time.Second)
	conn.Poke()
	within(t, conn.Looks(), "the flush's look at its deadline")
	f.Publish(heldSnapshot(f.Now(), 8))
	if !conn.LetFlush(guardWait) {
		t.Fatal("the flush ended before it was let go")
	}
	if v := within(t, done, "the end of the body"); v != nil || cuts.Load() != 0 || conn.Cleared() != 1 {
		t.Fatalf("the body ended %v, onCut told %d times, its deadline lifted %d; want it whole, never cut, lifted once",
			v, cuts.Load(), conn.Cleared())
	}
}

// TestAFlushThatFailsWhileTheHoldAdmitsIsNoCut: the route's end's flush
// fails as a transport whose client went away does, the hold still
// admitting: the body is not cut, and the bytes the writes took stay
// counted.
func TestAFlushThatFailsWhileTheHoldAdmitsIsNoCut(t *testing.T) {
	f := directmediafake.NewFacts(classifyAt, eligibleSnapshot(classifyAt, 7))
	g, counters := guardOver(f)
	conn := directmediafake.NewConn(f)
	conn.FailFlush(errors.New("the client went away"))
	var cuts atomic.Int32
	_, body, end := g.Admit(conn, getFrom(), original, func() { cuts.Add(1) })
	done := stream(body, end, []byte("the body"))
	within(t, conn.Flushes(), "the end's flush")
	if v := within(t, done, "the end of the body"); v != nil || cuts.Load() != 0 {
		t.Fatalf("the body ended %v, onCut told %d times; want no cut", v, cuts.Load())
	}
	if got := counters.Bytes(dm.ClassEligible); got != uint64(len("the body")) {
		t.Errorf("counted %d", got)
	}
}

// TestAPanicUnderWayAtTheBodysEndKeepsItsValue: a handler that panics
// after its writes, the library held meanwhile: the route's deferred end
// joins the renewer and lets the panic go on as it was, never a cut in its
// place, and flushes nothing.
func TestAPanicUnderWayAtTheBodysEndKeepsItsValue(t *testing.T) {
	f := directmediafake.NewFacts(classifyAt, eligibleSnapshot(classifyAt, 7))
	g, _ := guardOver(f)
	conn := directmediafake.NewConn(f)
	var cuts atomic.Int32
	_, body, end := g.Admit(conn, getFrom(), original, func() { cuts.Add(1) })
	boom := errors.New("boom")
	v := func() (v any) {
		defer func() { v = recover() }()
		defer end()
		_, _ = body.Write([]byte("written"))
		f.Publish(heldSnapshot(classifyAt, 8))
		panic(boom)
	}()
	if v != boom || cuts.Load() != 0 {
		t.Fatalf("the panic came out as %v, onCut told %d times; want %v, no cut", v, cuts.Load(), boom)
	}
	select {
	case i := <-conn.Flushes():
		t.Errorf("flush %d began under the panic", i)
	default:
	}
}

// panickingFlush is a transport whose deadlines are a Conn's and whose
// flush panics with errFlushPanic.
type panickingFlush struct{ dm.WriteDeadline }

var errFlushPanic = errors.New("the flush panicked")

func (panickingFlush) Flush() error { panic(errFlushPanic) }

// TestAFlushThatPanicsLetsTheRenewerGo: an eligible body whose route's end
// panics in its flush: the panic comes out as it was, and the body's renewer
// has returned by then, so no confirming poll after the end reaches the
// finished response.
func TestAFlushThatPanicsLetsTheRenewerGo(t *testing.T) {
	f := directmediafake.NewFacts(classifyAt, eligibleSnapshot(classifyAt, 7))
	g := dm.NewGuard(dm.GuardConfig{Facts: f, Polls: f, Now: f.Now, Counters: dm.NewCounters(f.Now()), LibraryRoot: testMount,
		Deadline: func(w http.ResponseWriter) dm.WriteDeadline { return panickingFlush{directmediafake.ConnDeadline(w)} }})
	_, body, end := g.Admit(directmediafake.NewConn(f), getFrom(), original, nil)
	if v := writeOnce(body, []byte("x")); v != nil {
		t.Fatalf("the write ended %v", v)
	}
	if v := endOnce(end); v != errFlushPanic {
		t.Fatalf("the end answered %v, want the flush's panic", v)
	}
	select {
	case <-dm.HoldEndedForTest(body):
	default:
		t.Fatal("the flush's panic left the body's renewer running")
	}
}

// headFrom is a HEAD from an app at 2.4.
func headFrom() *http.Request {
	r := getFrom()
	r.Method = http.MethodHead
	return r
}

// TestAResponseWithNoBodyIsNeverCut: an admitted response no body of which
// reaches the wire, the library held once its status is written: a HEAD's,
// whose writes the transport suppresses (its 416's error text, neither cut
// nor counted), a GET's of a status the transport sends no body for (204,
// 304), and a GET's 412 for which nothing was written, as http.ServeContent
// answers a failed If-Unmodified-Since: the end asks no hold and cuts
// nothing: it flushes once and lifts the deadline, and no cut is said.
func TestAResponseWithNoBodyIsNeverCut(t *testing.T) {
	for _, c := range []struct {
		name   string
		req    func() *http.Request
		status int
		write  []byte
	}{
		{"a HEAD's 200", headFrom, http.StatusOK, nil},
		{"a HEAD's 416, its error text suppressed", headFrom, http.StatusRequestedRangeNotSatisfiable, []byte("invalid range\n")},
		{"a GET's 204", getFrom, http.StatusNoContent, nil},
		{"a GET's 304", getFrom, http.StatusNotModified, nil},
		{"a GET's 412, no body written", getFrom, http.StatusPreconditionFailed, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := loggingtest.Record(t)
			f := directmediafake.NewFacts(classifyAt, eligibleSnapshot(classifyAt, 7))
			g, counters := guardOver(f)
			conn := directmediafake.NewConn(f)
			var cuts atomic.Int32
			_, body, end := g.Admit(conn, c.req(), original, func() { cuts.Add(1) })
			body.WriteHeader(c.status)
			f.Publish(heldSnapshot(classifyAt, 8))
			if c.write != nil {
				if v := writeOnce(body, c.write); v != nil {
					t.Fatalf("the suppressed write ended %v", v)
				}
			}
			if v := endOnce(end); v != nil || cuts.Load() != 0 || conn.Cleared() != 1 {
				t.Fatalf("the end answered %v, onCut told %d times, its deadline lifted %d; want no cut, lifted once",
					v, cuts.Load(), conn.Cleared())
			}
			select {
			case <-conn.Flushes():
			default:
				t.Error("the end flushed nothing")
			}
			if got := rec.Lines("direct media: the library hold cut a body it no longer admits"); len(got) != 0 {
				t.Errorf("a cut was said: %q", got)
			}
			if got := counters.Bytes(dm.ClassEligible); got != 0 {
				t.Errorf("counted %d body bytes", got)
			}
		})
	}
}

// TestTheDeadlineIsExactlyTheEarlierOfTheConfirmationsBoundAndValidUntil: on
// a clock that moves on at each reading, the admission's deadline and a
// renewal's are the earlier of the confirmation plus ConfirmBound and the
// file's validUntil, exactly, never a duration added to a later reading;
// where the file's validUntil comes first, it is the deadline.
func TestTheDeadlineIsExactlyTheEarlierOfTheConfirmationsBoundAndValidUntil(t *testing.T) {
	for _, c := range []struct {
		name       string
		validUntil time.Duration
	}{{"the confirmation's bound first", 10 * time.Minute}, {"the file's validUntil first", 3 * time.Second}} {
		t.Run(c.name, func(t *testing.T) {
			at := func(now time.Time) *dm.Snapshot {
				s := eligibleSnapshot(now, 7)
				s.Hold.ValidUntil = now.Add(c.validUntil)
				return s
			}
			f := directmediafake.NewFacts(classifyAt, at(classifyAt))
			f.Step(time.Millisecond)
			g, _ := guardOver(f)
			conn := directmediafake.NewConn(f)
			conn.Hold()
			_, body, end := g.Admit(conn, getFrom(), original, nil)
			want := classifyAt.Add(min(dm.ConfirmBound, c.validUntil))
			if set := within(t, conn.Sets(), "the admission's deadline"); !set.Equal(want) {
				t.Errorf("the admission set the deadline at %s, want %s", set, want)
			}
			done := stream(body, end, []byte("x"))
			within(t, conn.Entered(), "the write")
			confirmed := f.Now()
			f.Publish(at(confirmed))
			want = confirmed.Add(min(dm.ConfirmBound, c.validUntil))
			if set := within(t, conn.Sets(), "the renewal"); !set.Equal(want) {
				t.Errorf("the renewal set the deadline at %s, want %s", set, want)
			}
			conn.Unhold()
			conn.Let(guardWait)
			within(t, done, "the end of the body")
		})
	}
}

// writeOnce writes p to body on the test's goroutine, as a handler does,
// and answers the value the write panicked with, nil where it returned.
func writeOnce(body http.ResponseWriter, p []byte) (v any) {
	defer func() { v = recover() }()
	_, _ = body.Write(p)
	return nil
}

// TestAReleaseAdmitsNewBodiesAndRevivesNoneItCut: a body admitted at epoch
// 7 is cut by a hold placed at 8; a request while held is refused
// library_held and counted; the release, active at 9, admits a new body at
// 9, and the cut one stays cut.
func TestAReleaseAdmitsNewBodiesAndRevivesNoneItCut(t *testing.T) {
	f := directmediafake.NewFacts(classifyAt, eligibleSnapshot(classifyAt, 7))
	g, counters := guardOver(f)
	conn := directmediafake.NewConn(f)
	_, body, end := g.Admit(conn, getFrom(), original, nil)
	if v := writeOnce(body, []byte("before")); v != nil {
		t.Fatalf("a write under the active hold ended %v", v)
	}
	f.Publish(heldSnapshot(classifyAt, 8))
	if v := writeOnce(body, []byte("after")); v != http.ErrAbortHandler {
		t.Fatalf("a write after the hold ended %v, want the cut", v)
	}
	end()
	if d, w, _ := g.Admit(directmediafake.NewConn(f), getFrom(), original, nil); d.Refusal != dm.RefusalLibraryHeld || w != nil {
		t.Fatalf("a request while held is %+v", d)
	}
	if counters.Refused(dm.RefusalLibraryHeld) != 1 {
		t.Errorf("the refusal counted %d", counters.Refused(dm.RefusalLibraryHeld))
	}
	f.Publish(eligibleSnapshot(classifyAt, 9))
	fresh := directmediafake.NewConn(f)
	d, w, freshEnd := g.Admit(fresh, getFrom(), original, nil)
	if d != (dm.Decision{Class: dm.ClassEligible, Epoch: 9}) || w == nil {
		t.Fatalf("a request after the release is %+v", d)
	}
	if v := writeOnce(w, []byte("fresh")); v != nil || string(fresh.Body()) != "fresh" {
		t.Fatalf("the body admitted after the release wrote %q, ended %v", fresh.Body(), v)
	}
	freshEnd()
	if v := writeOnce(body, []byte("revived?")); v != http.ErrAbortHandler || string(conn.Body()) != "before" {
		t.Fatalf("the body admitted at 7 wrote again after the release at 9: %v, %q", v, conn.Body())
	}
}

// failingDeadline is a transport no deadline can be set on.
type failingDeadline struct{}

func (failingDeadline) Set(time.Time) error { return http.ErrNotSupported }
func (failingDeadline) Clear() error        { return http.ErrNotSupported }
func (failingDeadline) Flush() error        { return http.ErrNotSupported }

// TestAnEligibleBodyWhoseDeadlineCannotBeSetIsRefused: where no write
// deadline can be set, the eligible body is refused 503 before its first
// byte and counted; a body of another class needs none.
func TestAnEligibleBodyWhoseDeadlineCannotBeSetIsRefused(t *testing.T) {
	f := directmediafake.NewFacts(classifyAt, eligibleSnapshot(classifyAt, 7))
	c := dm.NewCounters(classifyAt)
	g := dm.NewGuard(dm.GuardConfig{Facts: f, Polls: f, Now: f.Now, Counters: c, LibraryRoot: testMount,
		Deadline: func(http.ResponseWriter) dm.WriteDeadline { return failingDeadline{} }})
	d, body, _ := g.Admit(httptest.NewRecorder(), getFrom(), original, nil)
	if d.Refusal != dm.RefusalPolicyUnavailable || body != nil || c.Refused(dm.RefusalPolicyUnavailable) != 1 {
		t.Fatalf("an eligible body with no deadline: %+v, body %v", d, body != nil)
	}
	d, body, end := g.Admit(httptest.NewRecorder(), getFrom(), dm.Request{Surface: dm.SurfaceV1, Rendition: true}, nil)
	if d.Class != dm.ClassLocalVariant || body == nil {
		t.Fatalf("a rendition with no deadline: %+v", d)
	}
	end()
}

// TestTheCountingWriterCountsOnlyAGetsSuccessfulBody: a GET's 200 and 206
// bodies count what the transport took, a short write included; a HEAD, a
// 304, a 416 and any error body count nothing.
func TestTheCountingWriterCountsOnlyAGetsSuccessfulBody(t *testing.T) {
	f := directmediafake.NewFacts(classifyAt, eligibleSnapshot(classifyAt, 7))
	for _, c := range []struct {
		name   string
		method string
		status int
		want   uint64
	}{
		{"a GET's 200", http.MethodGet, http.StatusOK, 5},
		{"a GET's 206", http.MethodGet, http.StatusPartialContent, 5},
		{"a GET's implicit 200", http.MethodGet, 0, 5},
		{"a GET's 416", http.MethodGet, http.StatusRequestedRangeNotSatisfiable, 0},
		{"a GET's 304", http.MethodGet, http.StatusNotModified, 0},
		{"a GET's 502", http.MethodGet, http.StatusBadGateway, 0},
		{"a GET's 203", http.MethodGet, http.StatusNonAuthoritativeInfo, 0},
		{"a HEAD's 200", http.MethodHead, http.StatusOK, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			g, counters := guardOver(f)
			r := httptest.NewRequest(c.method, "/v1/download?path=x", nil)
			_, body, end := g.Admit(httptest.NewRecorder(), r, dm.Request{Surface: dm.SurfaceV1, Rendition: true}, nil)
			defer end()
			if c.status != 0 {
				body.WriteHeader(c.status)
			}
			if _, err := body.Write([]byte("bytes")); err != nil && !errors.Is(err, http.ErrBodyNotAllowed) {
				t.Fatal(err)
			}
			if got := counters.Bytes(dm.ClassLocalVariant); got != c.want {
				t.Errorf("counted %d, want %d", got, c.want)
			}
		})
	}
}
