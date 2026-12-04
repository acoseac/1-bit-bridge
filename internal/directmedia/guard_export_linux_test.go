//go:build linux

package directmedia_test

import (
	"bytes"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	dm "github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/directmedia/directmediafake"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// An export's continuity under the hosted switch (B1004 PR 3h), through the
// real reader of a trusted state directory and the guard it feeds, both on
// one fake clock the transports share: Poll is called in place of a tick,
// and nothing sleeps.

// exportRig is a hosted tenant's hold-only guard over a Reader the test
// polls, through facts that can park a renewer.
type exportRig struct {
	t         *testing.T
	fx        *dm.HoldFixture
	clock     *directmediafake.Facts // the clock alone, and the transports'
	r         *dm.Reader
	facts     *parkedFacts
	g         *dm.Guard
	v         int64
	transport bool                             // the write deadline is the transport's
	at        atomic.Pointer[func() time.Time] // where set, the Reader's clock, never the guard's
}

func newExportRig(t *testing.T) *exportRig { return newExportRigOn(t, true) }

// newExportRigOn is the rig, its guard's deadline seam the transport's where
// transport is set, and otherwise one that enforces none, so that the export
// rule alone ends a write.
func newExportRigOn(t *testing.T, transport bool) *exportRig {
	x := &exportRig{t: t, fx: dm.NewHoldFixture(t), clock: directmediafake.NewFacts(classifyAt, nil), transport: transport}
	polls := dm.NewPollSignal()
	x.r = x.fx.Reader(x.readerNow, polls)
	x.facts = &parkedFacts{Reader: x.r, parked: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(x.facts.letGo)
	deadline := directmediafake.AcceptDeadline
	if transport {
		deadline = directmediafake.ConnDeadline
	}
	x.g = dm.NewGuard(dm.GuardConfig{Facts: x.facts, Polls: polls, Now: x.clock.Now, Hosted: true, HoldOnly: true, Deadline: deadline})
	return x
}

// readerNow is the Reader's clock: the rig's, or the one a test armed (at).
func (x *exportRig) readerNow() time.Time {
	if at := x.at.Load(); at != nil {
		return (*at)()
	}
	return x.clock.Now()
}

// put writes the library hold at the next version, valid ten minutes.
func (x *exportRig) put(state dm.HoldState, epoch int64, reasons ...string) {
	x.v++
	x.fx.PutHold(x.clock.Now(), x.v, state, epoch, 10*time.Minute, reasons...)
}

// poll moves the clock on two seconds and polls once.
func (x *exportRig) poll() *dm.Snapshot {
	x.clock.Advance(2 * time.Second)
	return x.r.Poll()
}

// export admits an export of the test's original on a transport of its own.
func (x *exportRig) export(onCut func()) (*directmediafake.Conn, http.ResponseWriter, func()) {
	x.t.Helper()
	conn := directmediafake.NewConn(x.clock)
	r := getFrom()
	r.Header.Set("Range", "bytes=0-")
	d, body, end := x.g.Admit(conn, r, dm.Request{Surface: dm.SurfaceV1, Path: testFile, Size: 1 << 20, Export: true}, onCut)
	if d.Refused() || d.Since == 0 || d.Class != dm.ClassNotMigrated {
		x.t.Fatalf("the export was admitted as %+v", d)
	}
	if x.transport {
		within(x.t, conn.Sets(), "the admission's deadline")
	}
	return conn, body, end
}

// parkedFacts is the Reader, its next Snapshot after arm read and then held
// until letGo: a renewer parked between the poll's channel it took and the
// snapshot it judges.
type parkedFacts struct {
	*dm.Reader
	armed   atomic.Bool
	parked  chan struct{}
	release chan struct{}
	freed   atomic.Bool
}

func (p *parkedFacts) Snapshot() *dm.Snapshot {
	s := p.Reader.Snapshot()
	if p.armed.CompareAndSwap(true, false) {
		close(p.parked)
		<-p.release
	}
	return s
}

// letGo releases a parked Snapshot, once.
func (p *parkedFacts) letGo() {
	if p.freed.CompareAndSwap(false, true) {
		close(p.release)
	}
}

// pausedWriter writes each piece the test sends to body, on a goroutine of
// its own as http.ServeContent's copy does, each write's error answered on
// wrote; between two pieces the writer is paused, no write in flight. done
// is the value the body ended with, nil where end returned, once pieces is
// closed or a write ends it.
func pausedWriter(body http.ResponseWriter, end func()) (pieces chan<- []byte, wrote <-chan error, done <-chan any) {
	in, out, fin := make(chan []byte), make(chan error, 16), make(chan any, 1)
	go func() {
		defer func() { fin <- recover() }()
		defer end()
		for p := range in {
			_, err := body.Write(p)
			out <- err
		}
	}()
	return in, out, fin
}

// requireWrote fails the test unless the piece sent was written whole.
func requireWrote(t *testing.T, pieces chan<- []byte, wrote <-chan error, p []byte) {
	t.Helper()
	pieces <- p
	if err := within(t, wrote, "a piece's write"); err != nil {
		t.Fatalf("a piece the hold admits ended with %v", err)
	}
}

// requireCutAtTheNextPiece fails the test unless the next piece is never
// written: the body ends aborted, with the bytes before it alone.
func requireCutAtTheNextPiece(t *testing.T, conn *directmediafake.Conn, pieces chan<- []byte, done <-chan any, before int) {
	t.Helper()
	pieces <- bytes.Repeat([]byte{9}, 32<<10)
	if v := within(t, done, "the body's end"); v != http.ErrAbortHandler {
		t.Fatalf("the body ended with %v, want it cut", v)
	}
	if n := len(conn.Body()); n != before {
		t.Errorf("the transport took %d bytes, want the %d before the cut", n, before)
	}
}

// TestAnExportCarriesOnThroughALapsePlacedAndReleased: an export admitted
// under an active hold, one write blocked in its transport while a lapse is
// placed at the next epoch and released at the one after, each polled, has
// its deadline extended at each poll and arrives whole.
func TestAnExportCarriesOnThroughALapsePlacedAndReleased(t *testing.T) {
	x := newExportRig(t)
	x.put(dm.HoldActive, 1)
	x.poll()
	conn, body, end := x.export(nil)
	conn.Hold()
	done := stream(body, end, bytes.Repeat([]byte{1}, 32<<10), bytes.Repeat([]byte{2}, 32<<10))
	within(t, conn.Entered(), "the first write")
	for _, change := range []func(){
		func() { x.put(dm.HoldHeld, 2, "lapsed") },
		func() { x.put(dm.HoldActive, 3) },
	} {
		change()
		now := x.poll().PolledAt
		if set := within(t, conn.Sets(), "a renewal"); !set.Equal(now.Add(dm.ConfirmBound)) {
			t.Fatalf("a poll at %s renewed the deadline to %s", now, set)
		}
	}
	conn.Unhold()
	if !conn.Let(guardWait) {
		t.Fatal("the held write was ended before it was let go")
	}
	if v := within(t, done, "the body's end"); v != nil {
		t.Fatalf("the body ended with %v, want it whole", v)
	}
	if n := len(conn.Body()); n != 64<<10 {
		t.Errorf("the transport took %d bytes, want the whole body", n)
	}
}

// TestAStrongerHoldPlacedAndClearedBetweenTwoPollsCutsAnExport: an export
// admitted under a lapse alone, its writer paused, while the file is
// rewritten held for fair use beside the lapse and then for the lapse alone
// with no poll between: the next poll finds the lapse alone two epochs on,
// a run no poll saw unbroken, and the next piece is never written.
func TestAStrongerHoldPlacedAndClearedBetweenTwoPollsCutsAnExport(t *testing.T) {
	x := newExportRig(t)
	x.put(dm.HoldHeld, 1, "lapsed")
	x.poll()
	conn, body, end := x.export(nil)
	pieces, wrote, done := pausedWriter(body, end)
	requireWrote(t, pieces, wrote, bytes.Repeat([]byte{1}, 32<<10))
	x.put(dm.HoldHeld, 2, "fair_use", "lapsed")
	x.put(dm.HoldHeld, 3, "lapsed")
	if s := x.poll(); !s.Hold.LapsedAlone() || s.Hold.Epoch != 3 {
		t.Fatalf("the poll read %s at %d with %v", s.Hold.State, s.Hold.Epoch, s.Hold.Reasons)
	}
	requireCutAtTheNextPiece(t, conn, pieces, done, 32<<10)
}

// TestAFairUsePlacedMidExportCutsIt: fair use placed beside a lapse while an
// export the lapse admitted is paused is read at the next poll, and the
// export's next piece is never written: the cut is said once, naming the
// class the export was admitted in, its bytes and no path.
func TestAFairUsePlacedMidExportCutsIt(t *testing.T) {
	rec := loggingtest.Record(t)
	x := newExportRig(t)
	x.put(dm.HoldHeld, 1, "lapsed")
	x.poll()
	var cuts atomic.Int32
	conn, body, end := x.export(func() { cuts.Add(1) })
	pieces, wrote, done := pausedWriter(body, end)
	requireWrote(t, pieces, wrote, bytes.Repeat([]byte{1}, 32<<10))
	x.put(dm.HoldHeld, 2, "fair_use", "lapsed")
	x.poll()
	requireCutAtTheNextPiece(t, conn, pieces, done, 32<<10)
	if cuts.Load() != 1 {
		t.Errorf("onCut told %d times, want once", cuts.Load())
	}
	lines := rec.Lines("direct media: the library hold cut a body it no longer admits")
	if len(lines) != 1 || !strings.Contains(lines[0], "class=not_migrated") || !strings.Contains(lines[0], "bytes=32768") {
		t.Errorf("the cut said %q", lines)
	}
	if got := rec.Carrying(testFile, testRel); len(got) != 0 {
		t.Errorf("a line names the path: %q", got)
	}
}

// TestAnUnknownPollCutsAnExportThoughTheNextReadsTheSameHold: a poll that
// cannot read the library hold breaks the export's run, so the same hold
// read again at the next poll admits a new export and never the one
// admitted before the break.
func TestAnUnknownPollCutsAnExportThoughTheNextReadsTheSameHold(t *testing.T) {
	x := newExportRig(t)
	x.put(dm.HoldActive, 1)
	x.poll()
	conn, body, end := x.export(nil)
	pieces, wrote, done := pausedWriter(body, end)
	requireWrote(t, pieces, wrote, bytes.Repeat([]byte{1}, 32<<10))
	x.fx.RemoveHold()
	if s := x.poll(); s.Hold.State != dm.HoldUnknown {
		t.Fatalf("the poll read %s", s.Hold.State)
	}
	x.put(dm.HoldActive, 1)
	if s := x.poll(); !s.Hold.AdmitsAt(1, s.PolledAt) {
		t.Fatalf("the same hold read again is %s at %d", s.Hold.State, s.Hold.Epoch)
	}
	requireCutAtTheNextPiece(t, conn, pieces, done, 32<<10)
	freshConn, freshBody, freshEnd := x.export(nil)
	if v := within(t, stream(freshBody, freshEnd, bytes.Repeat([]byte{2}, 32<<10)), "a new export"); v != nil || len(freshConn.Body()) != 32<<10 {
		t.Errorf("a new export after the break ended with %v, %d bytes", v, len(freshConn.Body()))
	}
}

// TestABlockedExportWriteIsRenewedAcrossALapsePlacement: one write of an
// export blocked eight seconds, longer than ConfirmBound, across a lapse
// placed at the next epoch, has its deadline extended at each poll, looks at
// it after each and is never ended; once let go the body completes.
func TestABlockedExportWriteIsRenewedAcrossALapsePlacement(t *testing.T) {
	x := newExportRig(t)
	x.put(dm.HoldActive, 1)
	x.poll()
	conn, body, end := x.export(nil)
	conn.Hold()
	done := stream(body, end, bytes.Repeat([]byte{3}, 32<<10))
	within(t, conn.Entered(), "the write")
	for i, change := range []func(){
		func() { x.put(dm.HoldActive, 1) },
		func() { x.put(dm.HoldHeld, 2, "lapsed") },
		func() { x.put(dm.HoldHeld, 2, "lapsed") },
		func() {},
	} {
		change()
		now := x.poll().PolledAt
		if set := within(t, conn.Sets(), "a renewal"); !set.Equal(now.Add(dm.ConfirmBound)) {
			t.Fatalf("poll %d renewed the deadline to %s, want %s", i, set, now.Add(dm.ConfirmBound))
		}
		conn.Poke()
		within(t, conn.Looks(), "a look")
	}
	conn.Unhold()
	if !conn.Let(guardWait) {
		t.Fatal("the blocked write was ended before it was let go")
	}
	if v := within(t, done, "the body's end"); v != nil {
		t.Fatalf("the body ended with %v, want it whole", v)
	}
}

// TestTwoExportsRenewApartAcrossALapse: two exports blocked in their
// transports across a lapse's placement each renew at every poll, the
// renewer of one parked between the poll's channel it took and the snapshot
// it judges while the next poll publishes, so it hears that poll and never
// waits for the one after; once one has finished, its renewer is joined and
// the other goes on renewing alone.
func TestTwoExportsRenewApartAcrossALapse(t *testing.T) {
	x := newExportRig(t)
	x.put(dm.HoldActive, 1)
	x.poll()
	connA, bodyA, endA := x.export(nil)
	connB, bodyB, endB := x.export(nil)
	connA.Hold()
	connB.Hold()
	doneA := stream(bodyA, endA, bytes.Repeat([]byte{4}, 32<<10))
	doneB := stream(bodyB, endB, bytes.Repeat([]byte{5}, 32<<10))
	within(t, connA.Entered(), "export A's write")
	within(t, connB.Entered(), "export B's write")
	x.facts.armed.Store(true)
	x.put(dm.HoldHeld, 2, "lapsed")
	x.poll()
	within(t, x.facts.parked, "a renewer parked at its snapshot")
	x.put(dm.HoldHeld, 2, "lapsed")
	last := x.poll().PolledAt
	x.facts.letGo()
	// Both renew to the second poll's confirmation, the parked one too.
	for _, conn := range []*directmediafake.Conn{connA, connB} {
		deadline := time.Now().Add(guardWait)
		for !conn.Deadline().Equal(last.Add(dm.ConfirmBound)) {
			if time.Now().After(deadline) {
				t.Fatalf("a renewer's deadline is %s, want the last poll's %s", conn.Deadline(), last.Add(dm.ConfirmBound))
			}
			within(t, conn.Sets(), "a renewal")
		}
	}
	// At the first poll's deadline, and within the bound of the second's
	// confirmation, so the next poll keeps the run.
	x.clock.Advance(3 * time.Second)
	for _, conn := range []*directmediafake.Conn{connA, connB} {
		conn.Poke()
		within(t, conn.Looks(), "a look at the first poll's deadline")
	}
	connA.Unhold()
	if !connA.Let(guardWait) {
		t.Fatal("export A's write was ended before it was let go")
	}
	if v := within(t, doneA, "export A's end"); v != nil {
		t.Fatalf("export A ended with %v", v)
	}
	within(t, dm.HoldEndedForTest(bodyA), "export A's renewer joined")
	for _, conn := range []*directmediafake.Conn{connA, connB} {
		for len(conn.Sets()) > 0 {
			<-conn.Sets()
		}
	}
	x.put(dm.HoldHeld, 2, "lapsed")
	now := x.poll().PolledAt
	if set := within(t, connB.Sets(), "export B's renewal"); !set.Equal(now.Add(dm.ConfirmBound)) {
		t.Fatalf("export B renewed to %s, want %s", set, now.Add(dm.ConfirmBound))
	}
	select {
	case set := <-connA.Sets():
		t.Errorf("export A, finished, renewed to %s", set)
	default:
	}
	connB.Unhold()
	if !connB.Let(guardWait) {
		t.Fatal("export B's write was ended before it was let go")
	}
	if v := within(t, doneB, "export B's end"); v != nil {
		t.Fatalf("export B ended with %v", v)
	}
}

// TestAnExportWhoseConfirmationLapsedIsCutAndAFreshOneServed: an export
// whose writer is paused past the last confirmation, kept by polls whose
// file the rules ignore, or past its file's validUntil, is cut at its next
// piece once a poll confirms the same hold afresh, since its run broke; a
// fresh request is then admitted and served. Its transport enforces no
// deadline, so the run alone decides, whether the renewer's step for the
// fresh poll comes before the next piece or after it.
func TestAnExportWhoseConfirmationLapsedIsCutAndAFreshOneServed(t *testing.T) {
	for _, c := range []struct {
		name  string
		pause func(x *exportRig)
	}{
		{"past the confirmation's bound, the snapshot kept", func(x *exportRig) {
			x.fx.PutHold(x.clock.Now(), 1, dm.HoldHeld, 1, 10*time.Minute, "lapsed")
			for i := 0; i < 3; i++ {
				if s := x.poll(); s.Hold.Reason != dm.ReasonVersionRegressed {
					x.t.Fatalf("a kept poll read %s (%s)", s.Hold.State, s.Hold.Reason)
				}
			}
		}},
		{"past the file's validUntil", func(x *exportRig) {
			x.v++
			x.fx.PutHold(x.clock.Now(), x.v, dm.HoldHeld, 1, 3*time.Second, "lapsed")
			x.poll()
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := newExportRigOn(t, false)
			x.v = 1 // the first file is version 2, so the paused one can be lower
			x.put(dm.HoldHeld, 1, "lapsed")
			x.poll()
			conn, body, end := x.export(nil)
			pieces, wrote, done := pausedWriter(body, end)
			requireWrote(t, pieces, wrote, bytes.Repeat([]byte{1}, 32<<10))
			c.pause(x)
			x.put(dm.HoldHeld, 1, "lapsed")
			if s := x.poll(); !s.Hold.ExportAdmitsAt(s.PolledAt) {
				t.Fatalf("the hold confirmed afresh is %s", s.Hold.State)
			}
			requireCutAtTheNextPiece(t, conn, pieces, done, 32<<10)
			freshConn, freshBody, freshEnd := x.export(nil)
			if v := within(t, stream(freshBody, freshEnd, bytes.Repeat([]byte{2}, 32<<10)), "a fresh export"); v != nil || len(freshConn.Body()) != 32<<10 {
				t.Errorf("a fresh export ended with %v, %d bytes", v, len(freshConn.Body()))
			}
		})
	}
}

// TestAPollBeginsARunWhereTheLastConfirmationFailsBeforeOrAfterItReadsTheHold:
// the Reader's clock, read as a poll starts and again once it has read the
// library hold, ends the run where the last confirmation fails at either
// reading: a poll that starts within that confirmation's bound and reads the
// clock past it once the file is read (the file then rewritten as a
// heartbeat), and one whose clock ran back before that confirmation and
// reads it within the bound after. Each publishes the file it read,
// confirmed as it started; the export paused on the old run is cut at its
// next piece, and a fresh request for a range from inside the file is
// answered 206 on the new run.
func TestAPollBeginsARunWhereTheLastConfirmationFailsBeforeOrAfterItReadsTheHold(t *testing.T) {
	for _, c := range []struct {
		name        string
		start, read time.Duration // the poll's two readings, from the last confirmation
	}{
		{"past the bound once the file is read", 3 * time.Second, 6 * time.Second},
		{"the clock run back before it as the poll starts", -3 * time.Second, time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := newExportRigOn(t, false)
			x.put(dm.HoldHeld, 1, "lapsed")
			last := x.poll().PolledAt
			conn, body, end := x.export(nil)
			pieces, wrote, done := pausedWriter(body, end)
			requireWrote(t, pieces, wrote, bytes.Repeat([]byte{1}, 32<<10))
			x.clock.Advance(c.start)
			calls := 0
			at := func() time.Time {
				if calls++; calls == 2 {
					x.put(dm.HoldHeld, 1, "lapsed")
					return last.Add(c.read)
				}
				return x.clock.Now()
			}
			x.at.Store(&at)
			s := x.r.Poll()
			x.at.Store(nil)
			if s.Hold.Version != 1 || !s.Hold.CheckedAt.Equal(s.PolledAt) {
				t.Errorf("the poll published version %d confirmed at %s, want the version it read, 1, confirmed as it started, %s",
					s.Hold.Version, s.Hold.CheckedAt, s.PolledAt)
			}
			if s.HoldTrail != (dm.HoldTrail{Seq: 2, Since: 2}) {
				t.Fatalf("the poll's trail is %+v, want a run begun at it", s.HoldTrail)
			}
			requireCutAtTheNextPiece(t, conn, pieces, done, 32<<10)
			payload := bytes.Repeat([]byte("0123456789"), 10_000)
			fresh, req := directmediafake.NewConn(x.clock), getFrom()
			req.Header.Set("Range", "bytes=4096-")
			d, freshBody, freshEnd := x.g.Admit(fresh, req, dm.Request{Surface: dm.SurfaceV1, Path: testFile,
				Size: int64(len(payload)), Export: true}, nil)
			if d.Refused() || d.Since != 2 {
				t.Fatalf("the fresh request was admitted as %+v", d)
			}
			func() {
				defer freshEnd()
				http.ServeContent(freshBody, req, "01.flac", time.Time{}, bytes.NewReader(payload))
			}()
			if got := fresh.Header().Get("Content-Range"); fresh.Status() != http.StatusPartialContent ||
				got != "bytes 4096-99999/100000" || !bytes.Equal(fresh.Body(), payload[4096:]) {
				t.Errorf("the fresh request was answered %d, %q, with %d bytes", fresh.Status(), got, len(fresh.Body()))
			}
		})
	}
}
