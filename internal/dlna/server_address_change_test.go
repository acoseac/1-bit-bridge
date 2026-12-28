package dlna

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// followingServer starts a MediaServer that announces 192.168.1.20 on en0
// through sub, and reads current at each pass a test sends on the channel.
// The recorder holds the server's own lines, not the subsystem's.
func followingServer(t *testing.T, sub *SSDPSubsystem, current ...AdvertiseEndpoint) (*Server, chan<- func(), *loggingtest.Recorder) {
	t.Helper()
	s, _ := fakeServer(t, sub)
	rec, passes := loggingtest.NewRecorder(), make(chan func())
	s.log = rec.Logger()
	s.cfg.CurrentEndpoints = func() ([]AdvertiseEndpoint, error) { return current, nil }
	s.cfg.EndpointPasses = passes
	if err := s.Start(context.Background()); err != nil {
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

// TestASetHoldingARefusedURLChangesNothing pins that a pass judges each URL
// as NewServer judges the start's (B1820): one the listener would not serve
// fails the pass whole, so the good one beside it is not announced either,
// what was announced stays, and one line says so however often it is read.
func TestASetHoldingARefusedURLChangesNothing(t *testing.T) {
	n := newFakeNet()
	_, passes, rec := followingServer(t, fakeSubsystem(t, n),
		AdvertiseEndpoint{Interface: en0, ServerURL: "http://192.168.1.21:7790"},
		AdvertiseEndpoint{Interface: en1, ServerURL: "http://203.0.113.5:7790"})
	from := len(n.snapshot())
	for range 2 {
		select {
		case <-beginPass(t, passes):
		case <-time.After(10 * time.Second):
			t.Fatal("the pass did not end")
		}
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

// TestAStopDuringAPassLeavesNoRegistration pins what cmd/bridge's
// TestAStopEndsTheMediaServersPassUnderWay cannot read from outside (B1820):
// a Stop that comes while a pass withdraws the old endpoint leaves the
// subsystem it was given open and holding no device, no socket and no
// announcement of the new endpoint.
func TestAStopDuringAPassLeavesNoRegistration(t *testing.T) {
	n := newFakeNet()
	sub := fakeSubsystem(t, n)
	s, passes, _ := followingServer(t, sub, AdvertiseEndpoint{Interface: en1, ServerURL: "http://10.0.0.5:7790"})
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
	if err := s.Stop(context.Background()); err != nil {
		t.Errorf("Stop: %v", err)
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
