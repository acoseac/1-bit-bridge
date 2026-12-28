package dlna

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// atHome and elsewhere are two addresses of a host, each on an adapter of
// its own, announced as msOnEn0 and msOnEn1.
var (
	atHome    = AdvertiseEndpoint{Interface: en0, ServerURL: "http://192.168.1.20:7790"}
	elsewhere = AdvertiseEndpoint{Interface: en1, ServerURL: "http://10.0.0.5:7790"}
)

// followingServer starts a MediaServer on ctx that announces start through
// sub, and reads current at each pass a test sends on the channel. The
// recorder holds the server's own lines, not the subsystem's.
func followingServer(ctx context.Context, t *testing.T, sub *SSDPSubsystem, start, current []AdvertiseEndpoint) (*Server, chan<- func(), *loggingtest.Recorder) {
	t.Helper()
	s, _ := fakeServer(t, sub)
	rec, passes := loggingtest.NewRecorder(), make(chan func())
	s.log = rec.Logger()
	s.cfg.AdvertiseEndpoints = start
	s.cfg.CurrentEndpoints = func() ([]AdvertiseEndpoint, error) { return current, nil }
	s.cfg.EndpointPasses = passes
	if err := s.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = s.Stop(context.Background()) })
	return s, passes, rec
}

// beginPass asks the server for one pass and returns once it has begun; the
// channel closes when the pass is done.
func beginPass(t *testing.T, passes chan<- func()) <-chan struct{} {
	t.Helper()
	done := make(chan struct{})
	select {
	case passes <- func() { close(done) }:
	case <-time.After(10 * time.Second):
		t.Fatal("the server took no pass")
	}
	return done
}

// onePass has the server make one pass and waits until it is done.
func onePass(t *testing.T, passes chan<- func()) {
	t.Helper()
	select {
	case <-beginPass(t, passes):
	case <-time.After(10 * time.Second):
		t.Fatal("the pass did not end")
	}
}

// TestAnEndpointTheStartCouldNotOpenIsTriedAgain pins an adapter whose
// sender does not open at the start (B1820). The start says so, the readings
// that try it again do not repeat it, and the first one after the sender
// opens announces it, sending nothing on the adapter that was announced
// already.
func TestAnEndpointTheStartCouldNotOpenIsTriedAgain(t *testing.T) {
	n := newFakeNet()
	n.senderErr["en1"] = errors.New("the sender a test broke")
	both := []AdvertiseEndpoint{atHome, elsewhere}
	_, passes, rec := followingServer(t.Context(), t, fakeSubsystem(t, n), both, both)
	from := len(n.snapshot())
	onePass(t, passes)
	if sent := n.snapshot()[from:]; len(sent) != 0 {
		t.Errorf("a reading that could announce nothing new sent %d datagrams", len(sent))
	}
	n.mu.Lock()
	delete(n.senderErr, "en1")
	n.mu.Unlock()
	onePass(t, passes)
	alive := notifies(n, from, "ssdp:alive")
	if all := len(n.snapshot()) - from; len(alive) != len(NotifyTargetsFor(msUDN)) || all != len(alive) {
		t.Errorf("once the sender opened the server sent %d datagrams, %d of them alives, want one alive a target", all, len(alive))
	}
	for _, a := range alive {
		if !strings.HasPrefix(a, msOnEn1+" "+msUDN) {
			t.Errorf("it announced %q, want this device at %s", a, msOnEn1)
		}
	}
	if got := rec.Failures(); len(got) != 1 {
		t.Errorf("%d warnings, want the start's one:\n%s", len(got), strings.Join(got, "\n"))
	}
}

// TestASetHoldingARefusedURLChangesNothing pins that a pass judges each URL
// as NewServer judges the start's (B1820): one the listener would not serve
// fails the pass whole, so the good one beside it is not announced either,
// what was announced stays, and one line says so however often it is read.
func TestASetHoldingARefusedURLChangesNothing(t *testing.T) {
	n := newFakeNet()
	_, passes, rec := followingServer(t.Context(), t, fakeSubsystem(t, n), []AdvertiseEndpoint{atHome}, []AdvertiseEndpoint{
		{Interface: en0, ServerURL: "http://192.168.1.21:7790"},
		{Interface: en1, ServerURL: "http://203.0.113.5:7790"}})
	from := len(n.snapshot())
	for range 2 {
		onePass(t, passes)
	}
	if sent := n.snapshot()[from:]; len(sent) != 0 {
		t.Errorf("a set holding a refused URL sent %d datagrams, the first\n%s", len(sent), sent[0].pkt)
	}
	if l, s, _ := n.openSockets(); l != 1 || s != 1 {
		t.Errorf("%d listeners and %d senders are open, want the start's one and one", l, s)
	}
	if got := rec.Failures(); len(got) != 1 {
		t.Errorf("%d warnings, want 1:\n%s", len(got), strings.Join(got, "\n"))
	}
}

// TestAStopDuringAReadingLeavesItUnused pins the look at the context between
// a reading and its Update (B1820): what a reading answers once the stop has
// come is not handed on, so no socket opens for it and nothing names it, not
// even the stop's byebye. The stop returns only once that pass has ended.
func TestAStopDuringAReadingLeavesItUnused(t *testing.T) {
	n := newFakeNet()
	ctx, endParent := context.WithCancel(context.Background())
	defer endParent()
	s, passes, _ := followingServer(ctx, t, fakeSubsystem(t, n), []AdvertiseEndpoint{atHome}, nil)
	reading, stopping := make(chan struct{}), make(chan struct{})
	s.cfg.CurrentEndpoints = func() ([]AdvertiseEndpoint, error) {
		close(reading)
		<-stopping
		// Longer than a stop that does not wait for the pass takes.
		time.Sleep(200 * time.Millisecond)
		return []AdvertiseEndpoint{elsewhere}, nil
	}
	end := s.ssdpCancel
	s.ssdpCancel = func() {
		end()
		close(stopping)
	}
	done := beginPass(t, passes)
	select {
	case <-reading:
	case <-time.After(10 * time.Second):
		t.Fatal("the pass read nothing")
	}
	if err := s.Stop(context.Background()); err != nil {
		t.Errorf("Stop: %v", err)
	}
	select {
	case <-done:
	default:
		t.Error("Stop returned before the pass had ended")
	}
	n.mu.Lock()
	listens := n.listens
	n.mu.Unlock()
	if listens != 1 {
		t.Errorf("%d SSDP listeners were opened, want the start's one", listens)
	}
	for _, w := range n.snapshot() {
		if header(w.pkt, "LOCATION") != msOnEn0 {
			t.Errorf("a datagram names what was read after the stop:\n%s", w.pkt)
		}
	}
}

// TestThePollEndsWithItsSubsystem pins a subsystem its owner closed before
// the server stopped (B1820): the next reading finds no registration to
// update, which ends the poll and is no line.
func TestThePollEndsWithItsSubsystem(t *testing.T) {
	n := newFakeNet()
	sub := fakeSubsystem(t, n)
	_, passes, rec := followingServer(t.Context(), t, sub, []AdvertiseEndpoint{atHome}, []AdvertiseEndpoint{elsewhere})
	if err := sub.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	lines := len(rec.All())
	onePass(t, passes)
	select {
	case passes <- func() {}:
		t.Error("the server still reads its host")
	case <-time.After(300 * time.Millisecond):
	}
	if got := rec.All()[lines:]; len(got) != 0 {
		t.Errorf("the end of the poll wrote\n%s", strings.Join(got, "\n"))
	}
}

// TestAStopDuringAPassLeavesNoRegistration pins what cmd/bridge's
// TestAStopEndsTheMediaServersPassUnderWay cannot read from outside (B1820):
// a Stop that comes while a pass withdraws the old endpoint leaves the
// subsystem it was given open and holding no device, no socket and no
// announcement of the new endpoint.
func TestAStopDuringAPassLeavesNoRegistration(t *testing.T) {
	n := newFakeNet()
	sub := fakeSubsystem(t, n)
	ctx, endParent := context.WithCancel(context.Background())
	defer endParent()
	s, passes, _ := followingServer(ctx, t, sub, []AdvertiseEndpoint{atHome}, []AdvertiseEndpoint{elsewhere})
	withdrawing, once := make(chan struct{}), sync.Once{}
	n.mu.Lock()
	n.blockSends["en0"] = true
	n.onSenderWrite = func(_ *fakeSender, pkt string) {
		if header(pkt, "NTS") == "ssdp:byebye" {
			once.Do(func() { close(withdrawing) })
		}
	}
	n.mu.Unlock()
	from := len(n.snapshot())
	done := beginPass(t, passes)
	select {
	case <-withdrawing:
	case <-done:
		t.Fatal("the pass ended and withdrew nothing")
	case <-time.After(10 * time.Second):
		t.Fatal("the pass came to no byebye")
	}
	// A Stop that waits for a poll nothing has ended returns with its
	// parent's context, too late, rather than never.
	defer time.AfterFunc(10*time.Second, endParent).Stop()
	began := time.Now()
	if err := s.Stop(context.Background()); err != nil {
		t.Errorf("Stop: %v", err)
	}
	if took := time.Since(began); took >= 4*time.Second {
		t.Errorf("Stop took %v, want under four seconds", took)
	}
	sub.mu.Lock()
	closed, handles := sub.closed, len(sub.handles)
	sub.mu.Unlock()
	if closed || handles != 0 {
		t.Errorf("after Stop the subsystem is closed=%v with %d registrations, want open and empty", closed, handles)
	}
	if l, s, r := n.openSockets(); l+s+r != 0 {
		t.Errorf("%d listeners, %d senders and %d answer sockets left open", l, s, r)
	}
	if got := notifies(n, from, "ssdp:alive"); len(got) != 0 {
		t.Errorf("the stop let announcements out: %q", got)
	}
}
