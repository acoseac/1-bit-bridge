package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/metrics"
	"github.com/acoseac/1-bit-bridge/internal/tsnet"
	"github.com/quic-go/quic-go/http3"
	"tailscale.com/ipn/ipnstate"
)

// serve's tailnet side runs on one goroutine: the embedded node's start (as
// long as it takes, interactive auth included), the status query and binds
// for HTTP/3, then the HTTPS listen and Serve. Until #1009 nothing joined
// it: serve's teardown closed the node while the goroutine could still be
// starting it, binding, or opening a listener, and on an error exit its
// context was still live, so nothing stopped it at all. These tests boot
// serve in tsnet mode with a fake node (serveOpts.tsnetNode) and hold that
// goroutine at each of those points across the exit.

const (
	msgAdminServer      = "admin server:"
	msgTsnetClose       = "tsnet close:"
	msgTsnetGaveUp      = "shutdown: the tsnet goroutine did not stop within grace"
	msgTsnetDrainGaveUp = "shutdown: the tailnet servers did not drain within grace"
	msgH3BindFailed     = "Failed to bind tsnet UDP socket for h3, continuing with remaining IPs"
	msgH3NoneBound      = "No tsnet HTTP/3 listeners bound on any tailnet IP, running HTTP/2 only on tailnet"
	msgH3Bound          = "tsnet HTTP/3 listeners bound"
	msgH3ServeFailed    = "h3 serve tsnet"
	errWrapperClosed    = "tsnet: ListenPacket called before Start"
	tsnetStateFileRel   = "data/tailscale/tailscaled.state"
)

// TestServeStopsItsTsnetStartOnAnErrorExit: serve exits on an error (the
// admin console cannot bind) while the node is still waiting for
// interactive auth. serve's own context is live on that path, so only a
// cancel of serve's teardown reaches the start. It must stop the start and
// wait for it before closing the node, which upstream forbids closing
// "before or concurrently with Start".
func TestServeStopsItsTsnetStartOnAnErrorExit(t *testing.T) {
	node := newFakeTsnetNode()
	node.start = waitForContext
	cfgPath := writeTsnetConfig(t, takenAddress(t), true)
	stderr := &safeBuffer{}
	// serve prints its exit reason before its teardown; holding that print
	// until the start is running puts the start in flight at the exit.
	out := &holdingWriter{buf: stderr, holds: []*printHold{holdPrint(msgAdminServer, node.startEntered)}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		done <- runServe(ctx, serveOpts{configPath: cfgPath, addrOverride: "127.0.0.1:0", tsnetNode: node},
			&safeBuffer{}, out)
	}()
	drainServeOnCleanup(t, cancel, exited, done, stderr)

	if code := waitServeExit(t, exited, done, stderr); code != 1 {
		t.Errorf("serve exit code = %d, want 1 (the admin console could not bind); stderr=%s", code, stderr.String())
	}
	if s := stderr.String(); !strings.Contains(s, msgAdminServer) {
		t.Fatalf("serve did not exit on the admin console's bind error; stderr=%s", s)
	}
	select {
	case <-node.startReturned:
	default:
		t.Error("runServe returned with its tsnet start still running: nothing cancelled it, " +
			"so the node it is bringing up would come up after serve had gone")
	}
	node.mustHaveBeenClosedOnceAfterUse(t)
}

// TestServeWaitsForItsTsnetStartBeforeClosingTheNode pins the join on the
// shutdown path. The start sees the cancel and returns only once the part
// of a real start that takes no context has run (upstream builds the node
// before it can wait on anything, and the wrapper closes a half-built one
// after), writing the state dir as it goes. runServe must neither close the
// node nor return before that.
func TestServeWaitsForItsTsnetStartBeforeClosingTheNode(t *testing.T) {
	node := newFakeTsnetNode()
	tail := newGate()
	cfgPath := writeTsnetConfig(t, "127.0.0.1:0", true)
	state := filepath.Join(filepath.Dir(cfgPath), filepath.FromSlash(tsnetStateFileRel))
	// When the start finished unwinding. Read only once startReturned is
	// closed, which the fake does after the start returns.
	var unwound time.Time
	node.start = func(ctx context.Context) error {
		<-ctx.Done()
		tail.wait()
		defer func() { unwound = time.Now() }()
		if err := os.MkdirAll(filepath.Dir(state), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(state, []byte("written as the start unwound\n"), 0o600); err != nil {
			return err
		}
		return ctx.Err()
	}
	ctx, cancel := context.WithCancel(context.Background())
	stderr := &safeBuffer{}
	done := make(chan int, 1)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		done <- runServe(ctx, serveOpts{configPath: cfgPath, addrOverride: "127.0.0.1:0", tsnetNode: node},
			&safeBuffer{}, stderr)
	}()
	drainServeOnCleanup(t, cancel, exited, done, stderr)
	// Registered after the drain, so it runs before it: a failing run lets
	// the start go first, and the drain then finds a serve that can finish.
	t.Cleanup(tail.open)

	waitForServe(t, node.startEntered, "the tsnet start", exited, done, stderr)
	cancelled := time.Now()
	cancel()
	select {
	case <-exited:
		t.Fatalf("runServe returned while its tsnet start was still running. Nothing waited "+
			"for it, so the node closed under a start that goes on writing its state dir "+
			"after serve has returned. stderr=%s", stderr.String())
	case <-time.After(time.Second):
	}
	tail.open()
	if code := waitServeExit(t, exited, done, stderr); code != 0 {
		t.Errorf("serve exit code = %d, want 0; stderr=%s", code, stderr.String())
	}
	returned := false
	select {
	case <-node.startReturned:
		returned = true
	default:
		t.Error("runServe returned before the tsnet start it was waiting for had returned")
	}
	if _, err := os.Stat(state); err != nil {
		t.Errorf("the start's write had not landed when serve returned: %v", err)
	}
	node.mustHaveBeenClosedOnceAfterUse(t)
	if !returned {
		return
	}
	// serve's grace begins at its cancel or later, so a start that finished
	// unwinding a second or more before cancel+grace did so inside it, and
	// shutdown must not say it gave up. One whose write a starved disk held
	// past that (B63) is a start serve rightly gave up on, and says nothing
	// about the join, which the checks above pin either way.
	took := unwound.Sub(cancelled)
	if took >= shutdownGrace-time.Second {
		t.Logf("the start took %v after the cancel to unwind, not inside the %v grace less a second; "+
			"not asserting on the give-up line", took, shutdownGrace)
		return
	}
	if s := stderr.String(); strings.Contains(s, msgTsnetGaveUp) {
		t.Errorf("the start returned %v after the cancel, inside the %v grace, yet shutdown reported "+
			"giving up on it; stderr=%s", took, shutdownGrace, s)
	}
}

// TestServeGivesUpOnAWedgedTsnetStartAfterTheGrace pins the other half of
// the join: it is BOUNDED. A start that never returns costs shutdown the
// grace and a line, never a hung exit, and the node is closed anyway (the
// wrapper stops a start that Close lands on).
func TestServeGivesUpOnAWedgedTsnetStartAfterTheGrace(t *testing.T) {
	node := newFakeTsnetNode()
	tail := newGate()
	node.start = func(ctx context.Context) error {
		<-ctx.Done()
		tail.wait()
		return ctx.Err()
	}
	cfgPath := writeTsnetConfig(t, "127.0.0.1:0", true)
	ctx, cancel := context.WithCancel(context.Background())
	stderr := &safeBuffer{}
	done := make(chan int, 1)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		done <- runServe(ctx, serveOpts{configPath: cfgPath, addrOverride: "127.0.0.1:0", tsnetNode: node},
			&safeBuffer{}, stderr)
	}()
	// Registered before the drain, so it runs after it and before the data
	// dir's removal: wait for the abandoned start, so nothing it does
	// overlaps that removal. The start returns once serve's teardown has
	// cancelled it and the tail is open, so this wait cannot come before the
	// drain: there it waited on a start only the drain's cancel reaches, and
	// every run that failed before its cancel also reported "the released
	// start did not return" (5 of 8 starved runs, B63). A start never
	// entered has nothing to wait for.
	t.Cleanup(func() {
		select {
		case <-node.startEntered:
		default:
			return
		}
		select {
		case <-node.startReturned:
		case <-time.After(5 * time.Second):
			t.Error("the released start did not return")
		}
	})
	drainServeOnCleanup(t, cancel, exited, done, stderr)
	// Runs before the drain: the start the drain's cancel reaches returns
	// only once the tail is open.
	t.Cleanup(tail.open)

	waitForServe(t, node.startEntered, "the tsnet start", exited, done, stderr)
	cancelled := time.Now()
	cancel()
	if code := waitServeExit(t, exited, done, stderr); code != 0 {
		t.Errorf("serve exit code = %d, want 0; stderr=%s", code, stderr.String())
	}
	if took := time.Since(cancelled); took < shutdownGrace {
		t.Errorf("runServe returned %v after the cancel, inside the %v grace, with the tsnet "+
			"start still running: it did not wait for it at all", took, shutdownGrace)
	}
	if s := stderr.String(); !strings.Contains(s, msgTsnetGaveUp) {
		t.Errorf("shutdown abandoned a running tsnet start without saying so; stderr=%s", s)
	}
	if n := node.closeCount(); n != 1 {
		t.Errorf("the node was closed %d time(s), want once: a wedged start must not keep it open", n)
	}
	// The node judges what the start it was left with costs (B830).
	if n, late := node.abandonCount(); n != 1 || late {
		t.Errorf("serve handed the node the start it gave up on %d time(s) (after closing it: %v), want once, "+
			"before closing it", n, late)
	}
}

// TestServeClosesATailnetListenerThatOpensAfterAnErrorExit: serve exits on
// an error while the goroutine is in ListenTLS, which takes no context, and
// the listen succeeds just after serve has closed the node. Upstream's
// Close closes the listeners registered so far and does not refuse a later
// one (CodeRabbit, #1005). serve's context is still live then: runServe's
// own cancel is its first defer, so it runs last, after the node is closed.
// The listener must be closed, never published and served.
func TestServeClosesATailnetListenerThatOpensAfterAnErrorExit(t *testing.T) {
	t.Cleanup(func() { metrics.RegisterTsnetProvider(nil) })
	node := newFakeTsnetNode()
	node.closeErr = errors.New("fakeTsnetNode: close failed")
	hold := newGate()
	node.listen = func() (net.Listener, error) {
		hold.wait()
		return net.Listen("tcp", "127.0.0.1:0")
	}
	cfgPath := writeTsnetConfig(t, takenAddress(t), false)
	stderr := &safeBuffer{}
	// serve prints its exit reason before its teardown, and, since the
	// fake's Close fails, `tsnet close:` right after closing the node.
	// Holding the first until the listen is running puts the listen in
	// flight at the exit; holding the second holds serve between closing
	// the node and returning, which is when the listen lands.
	afterClose := newGate()
	exitHold := holdPrint(msgAdminServer, node.listenEntered)
	closeHold := holdPrint(msgTsnetClose, afterClose.ch)
	out := &holdingWriter{buf: stderr, holds: []*printHold{exitHold, closeHold}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		done <- runServe(ctx, serveOpts{configPath: cfgPath, addrOverride: "127.0.0.1:0", tsnetNode: node},
			&safeBuffer{}, out)
	}()
	drainServeOnCleanup(t, cancel, exited, done, stderr)
	t.Cleanup(hold.open)
	t.Cleanup(afterClose.open)
	// Ends a Serve a failing run left on the listener.
	t.Cleanup(node.closeHandedOut)

	waitForServe(t, node.listenEntered, "the tailnet listen", exited, done, stderr)
	// Serve has closed the node now, or it is waiting for the listen.
	select {
	case <-closeHold.held:
	case <-time.After(time.Second):
	}
	hold.open()
	select {
	case <-node.listenReturned:
	case <-time.After(5 * time.Second):
		t.Fatal("the released listen did not return")
	}
	lis := node.listener()
	if lis == nil {
		t.Fatal("precondition: the held listen opened no listener")
	}
	// Whatever serve does with the listener, it does now: it closes it,
	// or it serves it.
	select {
	case <-lis.closed:
	case <-lis.accepted:
	case <-time.After(5 * time.Second):
	}
	afterClose.open()
	if code := waitServeExit(t, exited, done, stderr); code != 1 {
		t.Errorf("serve exit code = %d, want 1 (the admin console could not bind); stderr=%s", code, stderr.String())
	}
	select {
	case <-lis.closed:
	default:
		t.Error("runServe returned with the tailnet listener that opened after it closed the node still open")
	}
	if n := lis.accepts.Load(); n != 0 {
		t.Errorf("the tailnet listener that opened after serve closed the node was served (%d Accept calls)", n)
	}
	node.mustHaveBeenClosedOnceAfterUse(t)
}

// TestServeReportsNoTailnetHTTP3BindTheShutdownCutShort: the shutdown lands
// while the goroutine is binding HTTP/3 on the node's second tailnet
// address, after the first bind succeeded. That bind then fails the way
// the wrapper answers once the node has closed. Nothing may be reported,
// the third address not bound, and nothing served on the first: a server
// serving there as the node closes under it reports `h3 serve tsnet` with
// the transport's closed error. (A real node has two addresses at most;
// the third is what shows a bind after the shutdown began.)
func TestServeReportsNoTailnetHTTP3BindTheShutdownCutShort(t *testing.T) {
	t.Cleanup(func() { metrics.RegisterTsnetProvider(nil) })
	rec := loggingtest.Record(t)
	node := newFakeTsnetNode()
	node.ips = append(twoTailnetAddrs(), netip.MustParseAddr("100.64.0.2"))
	second := make(chan struct{})
	hold := newGate()
	node.bind = func(n int) (net.PacketConn, error) {
		if n == 1 {
			return net.ListenPacket("udp", "127.0.0.1:0")
		}
		if n == 2 {
			close(second)
			hold.wait()
		}
		return nil, errors.New(errWrapperClosed)
	}
	cfgPath := writeTsnetConfig(t, "127.0.0.1:0", true)
	ctx, cancel := context.WithCancel(context.Background())
	stderr := &safeBuffer{}
	done := make(chan int, 1)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		done <- runServe(ctx, serveOpts{configPath: cfgPath, addrOverride: "127.0.0.1:0", tsnetNode: node},
			&safeBuffer{}, stderr)
	}()
	drainServeOnCleanup(t, cancel, exited, done, stderr)
	t.Cleanup(hold.open)
	t.Cleanup(node.closeHandedOut)

	waitForServe(t, second, "the second HTTP/3 bind", exited, done, stderr)
	cancel()
	select {
	case <-exited:
		t.Errorf("runServe returned while a tailnet HTTP/3 bind was still running; stderr=%s", stderr.String())
	case <-time.After(time.Second):
	}
	hold.open()
	if code := waitServeExit(t, exited, done, stderr); code != 0 {
		t.Errorf("serve exit code = %d, want 0; stderr=%s", code, stderr.String())
	}
	mustNotReportServe(t, rec, msgH3BindFailed, msgH3NoneBound, msgH3ServeFailed)
	if n := node.bindCount(); n != 2 {
		t.Errorf("the node took %d HTTP/3 bind(s), want 2: none after the shutdown began", n)
	}
	for i, c := range node.handedOutConns() {
		select {
		case <-c.closed:
		default:
			t.Errorf("HTTP/3 conn %d was still open when serve returned", i+1)
		}
	}
	node.mustHaveBeenClosedOnceAfterUse(t)
}

// TestServeStillReportsATailnetHTTP3BindThatFails is the twin: a bind that
// fails on a live context is reported once and the next address is bound
// and served, and an ordinary shutdown then stops that server without a
// word.
func TestServeStillReportsATailnetHTTP3BindThatFails(t *testing.T) {
	t.Cleanup(func() { metrics.RegisterTsnetProvider(nil) })
	rec := loggingtest.Record(t)
	node := newFakeTsnetNode()
	node.ips = twoTailnetAddrs()
	node.bind = func(n int) (net.PacketConn, error) {
		if n == 1 {
			return nil, errors.New("listen udp 100.64.0.1:0: address already in use")
		}
		return net.ListenPacket("udp", "127.0.0.1:0")
	}
	node.listen = func() (net.Listener, error) { return net.Listen("tcp", "127.0.0.1:0") }
	cfgPath := writeTsnetConfig(t, "127.0.0.1:0", true)
	ctx, cancel := context.WithCancel(context.Background())
	stderr := &safeBuffer{}
	done := make(chan int, 1)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		done <- runServe(ctx, serveOpts{configPath: cfgPath, addrOverride: "127.0.0.1:0", tsnetNode: node},
			&safeBuffer{}, stderr)
	}()
	drainServeOnCleanup(t, cancel, exited, done, stderr)
	t.Cleanup(node.closeHandedOut)

	waitForServe(t, node.listenEntered, "the tailnet listen", exited, done, stderr)
	cancel()
	if code := waitServeExit(t, exited, done, stderr); code != 0 {
		t.Errorf("serve exit code = %d, want 0; stderr=%s", code, stderr.String())
	}
	mustReportOnceServe(t, rec, msgH3BindFailed)
	mustNotReportServe(t, rec, msgH3NoneBound, msgH3ServeFailed)
	if got := rec.Lines(msgH3Bound); len(got) != 1 || !strings.Contains(got[0], "count=1") {
		t.Errorf("want one HTTP/3 listener bound and served, got:\n%s", strings.Join(got, "\n"))
	}
	if s := stderr.String(); strings.Contains(s, msgTsnetGaveUp) {
		t.Errorf("an ordinary shutdown gave up on the tailnet goroutine; stderr=%s", s)
	}
	if n, _ := node.abandonCount(); n != 0 {
		t.Errorf("an ordinary shutdown handed the node a start %d time(s), want none", n)
	}
	node.mustHaveBeenClosedOnceAfterUse(t)
}

// TestServeWaitsForATailnetHTTP3ServeReportingAFailure pins the join on the
// HTTP/3 Serve goroutines, and is the twin of the `h3 serve tsnet`
// assertions above: a server whose conn fails on a live context is still
// reported. The goroutine reporting it is held in that report across a
// shutdown, and runServe must wait for it. stop joins every Serve goroutine
// the tailnet side started, not only the goroutine that started them.
func TestServeWaitsForATailnetHTTP3ServeReportingAFailure(t *testing.T) {
	t.Cleanup(func() { metrics.RegisterTsnetProvider(nil) })
	park := loggingtest.ParkOn(t, msgH3ServeFailed)
	node := newFakeTsnetNode()
	node.ips = twoTailnetAddrs()[:1]
	node.bind = func(int) (net.PacketConn, error) { return net.ListenPacket("udp", "127.0.0.1:0") }
	node.listen = func() (net.Listener, error) { return net.Listen("tcp", "127.0.0.1:0") }
	cfgPath := writeTsnetConfig(t, "127.0.0.1:0", true)
	ctx, cancel := context.WithCancel(context.Background())
	stderr := &safeBuffer{}
	done := make(chan int, 1)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		done <- runServe(ctx, serveOpts{configPath: cfgPath, addrOverride: "127.0.0.1:0", tsnetNode: node},
			&safeBuffer{}, stderr)
	}()
	drainServeOnCleanup(t, cancel, exited, done, stderr)
	// Registered after the drain, so it runs before it.
	t.Cleanup(park.Release)
	t.Cleanup(node.closeHandedOut)

	// The HTTP/3 server has started by the time the goroutine listens for
	// HTTPS. Its conn then fails under it, as a socket error would.
	waitForServe(t, node.listenEntered, "the tailnet listen", exited, done, stderr)
	conns := node.handedOutConns()
	if len(conns) != 1 {
		t.Fatalf("precondition: the node handed out %d HTTP/3 conn(s), want 1", len(conns))
	}
	_ = conns[0].PacketConn.Close()
	park.Wait(t)
	cancel()
	select {
	case <-exited:
		t.Errorf("runServe returned while an HTTP/3 Serve goroutine its tailnet side started was "+
			"still running; stderr=%s", stderr.String())
	case <-time.After(time.Second):
	}
	park.Release()
	if code := waitServeExit(t, exited, done, stderr); code != 0 {
		t.Errorf("serve exit code = %d, want 0; stderr=%s", code, stderr.String())
	}
	mustReportOnceServe(t, &park.Recorder, msgH3ServeFailed)
	node.mustHaveBeenClosedOnceAfterUse(t)
}

// fakeTsnetNode is the embedded tailnet node for serve's boot tests
// (serveOpts.tsnetNode). A test holds its Start, its ListenTLS or one of its
// ListenPacket binds open across serve's exit. It records the calls that
// were running when Close ran and those that reached it after, and its
// Close closes every listener and conn it handed out, as upstream's does.
type fakeTsnetNode struct {
	start    func(context.Context) error         // nil: the node comes up at once
	listen   func() (net.Listener, error)        // nil: ListenTLS fails
	bind     func(n int) (net.PacketConn, error) // n counts ListenPacket calls from 1; nil: every bind fails
	ips      []netip.Addr                        // the tailnet addresses Status reports
	closeErr error                               // what Close returns
	h3TLS    *tls.Config                         // what HTTP3TLSConfig returns; nil: one with no certificate, which no handshake completes

	startEntered   chan struct{}
	startReturned  chan struct{}
	listenEntered  chan struct{}
	listenReturned chan struct{}
	startOnce      sync.Once
	returnOnce     sync.Once
	listenOnce     sync.Once
	listenDoneOnce sync.Once

	mu       sync.Mutex
	running  map[string]int // calls in flight, by method
	binds    int
	closes   int
	overlaps []string // methods running when Close ran
	late     []string // methods called after Close
	lis      *watchedListener
	conns    []*watchedConn
	abandons int  // AbandonStart calls
	lateHand bool // an AbandonStart came after a Close
}

func newFakeTsnetNode() *fakeTsnetNode {
	return &fakeTsnetNode{
		startEntered:   make(chan struct{}),
		startReturned:  make(chan struct{}),
		listenEntered:  make(chan struct{}),
		listenReturned: make(chan struct{}),
		running:        map[string]int{},
	}
}

// enter records a call to method; the returned func records its return.
func (n *fakeTsnetNode) enter(method string) func() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.closes > 0 {
		n.late = append(n.late, method)
	}
	n.running[method]++
	return func() {
		n.mu.Lock()
		defer n.mu.Unlock()
		n.running[method]--
	}
}

func (n *fakeTsnetNode) Start(ctx context.Context) error {
	defer n.returnOnce.Do(func() { close(n.startReturned) })
	defer n.enter("Start")()
	n.startOnce.Do(func() { close(n.startEntered) })
	if n.start == nil {
		return ctx.Err()
	}
	return n.start(ctx)
}

func (n *fakeTsnetNode) Close() error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.closes++
	for method, running := range n.running {
		if running > 0 {
			n.overlaps = append(n.overlaps, method)
		}
	}
	if n.lis != nil {
		_ = n.lis.Close()
	}
	for _, c := range n.conns {
		_ = c.Close()
	}
	return n.closeErr
}

// AbandonStart records that stop handed the node the start it gave up on,
// and whether it did so after closing the node.
func (n *fakeTsnetNode) AbandonStart() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.abandons++
	if n.closes > 0 {
		n.lateHand = true
	}
}

func (n *fakeTsnetNode) Status(context.Context) (*ipnstate.Status, error) {
	return &ipnstate.Status{Self: &ipnstate.PeerStatus{TailscaleIPs: n.ips}}, nil
}

func (n *fakeTsnetNode) CertDomains() []string { return nil }

func (n *fakeTsnetNode) LastStartError() error { return nil }

func (n *fakeTsnetNode) Uploads() tsnet.Uploads { return tsnet.Uploads{} }

func (n *fakeTsnetNode) LogsRequired(*ipnstate.Status) error { return nil }

func (n *fakeTsnetNode) ListenTLS(string) (net.Listener, error) {
	defer n.listenDoneOnce.Do(func() { close(n.listenReturned) })
	defer n.enter("ListenTLS")()
	n.listenOnce.Do(func() { close(n.listenEntered) })
	if n.listen == nil {
		return nil, errors.New("fakeTsnetNode: no listener")
	}
	lis, err := n.listen()
	if err != nil {
		return nil, err
	}
	w := &watchedListener{Listener: lis, closed: make(chan struct{}), accepted: make(chan struct{})}
	n.mu.Lock()
	n.lis = w
	n.mu.Unlock()
	return w, nil
}

func (n *fakeTsnetNode) ListenPacket(string, string) (net.PacketConn, error) {
	defer n.enter("ListenPacket")()
	n.mu.Lock()
	n.binds++
	call := n.binds
	n.mu.Unlock()
	if n.bind == nil {
		return nil, errors.New("fakeTsnetNode: no packet listener")
	}
	pc, err := n.bind(call)
	if err != nil {
		return nil, err
	}
	w := &watchedConn{PacketConn: pc, closed: make(chan struct{})}
	n.mu.Lock()
	n.conns = append(n.conns, w)
	n.mu.Unlock()
	return w, nil
}

func (n *fakeTsnetNode) HTTP3TLSConfig() *tls.Config {
	if n.h3TLS != nil {
		return n.h3TLS
	}
	return &tls.Config{MinVersion: tls.VersionTLS13}
}

func (n *fakeTsnetNode) MetricsState() int                        { return 0 }
func (n *fakeTsnetNode) MetricsPeersOnline() int                  { return 0 }
func (n *fakeTsnetNode) MetricsDERPLatencies() map[string]float64 { return map[string]float64{} }

func (n *fakeTsnetNode) closeCount() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.closes
}

// abandonCount is how many times stop handed the node the start it gave up
// on, and whether one came after the node was closed.
func (n *fakeTsnetNode) abandonCount() (count int, afterClose bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.abandons, n.lateHand
}

func (n *fakeTsnetNode) bindCount() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.binds
}

func (n *fakeTsnetNode) listener() *watchedListener {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.lis
}

func (n *fakeTsnetNode) handedOutConns() []*watchedConn {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]*watchedConn(nil), n.conns...)
}

// closeHandedOut closes what the node handed out, for a test's cleanup.
func (n *fakeTsnetNode) closeHandedOut() {
	if l := n.listener(); l != nil {
		_ = l.Close()
	}
	for _, c := range n.handedOutConns() {
		_ = c.Close()
	}
}

// mustHaveBeenClosedOnceAfterUse fails the test unless serve closed the
// node exactly once, with no Start, ListenTLS or ListenPacket still running
// and none arriving after.
func (n *fakeTsnetNode) mustHaveBeenClosedOnceAfterUse(t *testing.T) {
	t.Helper()
	n.mu.Lock()
	closes, overlaps, late := n.closes, n.overlaps, n.late
	n.mu.Unlock()
	if closes != 1 {
		t.Errorf("serve closed the tsnet node %d time(s), want once", closes)
	}
	if len(overlaps) > 0 {
		t.Errorf("serve closed the tsnet node while %v was still running on it", overlaps)
	}
	if len(late) > 0 {
		t.Errorf("%v reached the tsnet node after serve had closed it", late)
	}
}

// watchedListener is a listener the fake node handed out. It counts Accept
// calls, which is how a test sees that something served it.
type watchedListener struct {
	net.Listener
	accepts    atomic.Int32
	accepted   chan struct{} // closed at the first Accept
	closed     chan struct{}
	acceptOnce sync.Once
	closeOnce  sync.Once
}

func (l *watchedListener) Accept() (net.Conn, error) {
	l.accepts.Add(1)
	l.acceptOnce.Do(func() { close(l.accepted) })
	return l.Listener.Accept()
}

func (l *watchedListener) Close() error {
	l.closeOnce.Do(func() { close(l.closed) })
	return l.Listener.Close()
}

// watchedConn is a packet conn the fake node handed out.
type watchedConn struct {
	net.PacketConn
	closed chan struct{}
	once   sync.Once
}

func (c *watchedConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.PacketConn.Close()
}

// gate holds whatever waits on it until it is opened. open is idempotent.
type gate struct {
	ch   chan struct{}
	once sync.Once
}

func newGate() *gate { return &gate{ch: make(chan struct{})} }

func (g *gate) wait() { <-g.ch }

func (g *gate) open() { g.once.Do(func() { close(g.ch) }) }

// waitForContext is a node start that waits for interactive auth, which
// only its context ends.
func waitForContext(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

// holdingWriter is serve's stderr for a test that needs serve to stop at a
// moment of its choosing: serve prints its exit reason before its teardown,
// and `tsnet close:` inside it, and each hold keeps the first print that
// contains its marker waiting until it is released. Everything is kept in
// buf.
type holdingWriter struct {
	buf   *safeBuffer
	holds []*printHold
}

func (w *holdingWriter) Write(p []byte) (int, error) {
	for _, h := range w.holds {
		if bytes.Contains(p, []byte(h.marker)) {
			h.hold()
		}
	}
	return w.buf.Write(p)
}

// printHold is one of a holdingWriter's holds: the first print containing
// marker waits until `until` is closed, and held is closed while it waits.
type printHold struct {
	marker string
	until  <-chan struct{}
	held   chan struct{}
	once   sync.Once
}

func holdPrint(marker string, until <-chan struct{}) *printHold {
	return &printHold{marker: marker, until: until, held: make(chan struct{})}
}

func (h *printHold) hold() {
	first := false
	h.once.Do(func() { first = true })
	if !first {
		return
	}
	close(h.held)
	select {
	case <-h.until:
	case <-time.After(30 * time.Second): // a run that never gets there still ends
	}
}

// waitForServe blocks until ch is closed. A serve that exits first is
// reported with its exit code, not as a timeout. A serve that never gets
// there fails the test when serve's waits give up (serveGiveUp), since a
// boot has no bound a starved disk keeps to.
func waitForServe(t *testing.T, ch <-chan struct{}, what string, exited <-chan struct{}, done <-chan int, stderr *safeBuffer) {
	t.Helper()
	select {
	case <-ch:
	case <-exited:
		t.Fatalf("serve exited with code %d before it reached %s; stderr=%s", <-done, what, stderr.String())
	case <-serveGiveUp(t):
		t.Fatalf("serve never reached %s before the test's deadline; stderr=%s\nserve's goroutines:\n%s",
			what, stderr.String(), serveStacks())
	}
}

// waitServeExit waits for runServe to return and gives its exit code. The
// wait is for the return itself, until serve's waits give up: what a test
// holds serve on (a wedged start, a held handler) it holds past a grace,
// and what follows the grace is the teardown's store close and flushes,
// disk writes a starved host took 16 s over, so a bound after the cancel
// said "did not return" about a serve that was writing (B63). A serve that
// waited on the held thing itself never returns, and fails here.
func waitServeExit(t *testing.T, exited <-chan struct{}, done <-chan int, stderr *safeBuffer) int {
	t.Helper()
	select {
	case <-exited:
	case <-serveGiveUp(t):
		t.Fatalf("runServe did not return before the test's deadline; stderr=%s\nserve's goroutines:\n%s",
			stderr.String(), serveStacks())
	}
	return <-done
}

// writeTsnetConfig drops a bridge.yaml for a serve in tsnet mode beside a
// real library root and returns its path. adminAddress is where the console
// binds; http3 false disables HTTP/3, LAN and tailnet both.
func writeTsnetConfig(t *testing.T, adminAddress string, http3 bool) string {
	t.Helper()
	dir := t.TempDir()
	lib := filepath.Join(dir, "Music")
	if err := os.MkdirAll(lib, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "libraryRoots:\n  - " + lib + "\nadminAddress: " + adminAddress + "\ntailscale:\n  mode: tsnet\n"
	if !http3 {
		body += "disableHttp3: true\n"
	}
	cfgPath := filepath.Join(dir, "bridge.yaml")
	if err := os.WriteFile(cfgPath, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return cfgPath
}

// takenAddress is a loopback address something else is already listening
// on, for the test's lifetime: an admin console told to bind it cannot.
func takenAddress(t *testing.T) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lis.Close() })
	return lis.Addr().String()
}

// twoTailnetAddrs is a dual-stack node's pair of tailnet addresses.
func twoTailnetAddrs() []netip.Addr {
	return []netip.Addr{netip.MustParseAddr("100.64.0.1"), netip.MustParseAddr("fd7a:115c:a1e0::1")}
}

// TestAServerPublishedAfterStopBeganIsRefused pins the publication gate.
// stop takes what was published in the critical section that begins it,
// so a publication after that is refused, and the caller closes what it
// would have served. The window it closes, a cancel landing between
// tsnetListen's own check and the publication, has no seam a boot test
// can hold, so the gate is driven here directly.
func TestAServerPublishedAfterStopBeganIsRefused(t *testing.T) {
	f := stoppableFront(t, newFakeTsnetNode())
	stopWithin(f, time.Second)
	if f.publishHTTPS(&http.Server{}) {
		t.Error("an HTTPS server published after stop began was accepted, with nothing left to shut it down")
	}
	if f.publishHTTP3([]tsnetH3Listener{{srv: &http3.Server{}}}) {
		t.Error("HTTP/3 servers published after stop began were accepted, with nothing left to shut them down")
	}
}

// TestAStopThatRunsOutOfGraceHandsTheNodeItsStart: stop's wait for the
// goroutine runs out (its done stays open past the grace), and stop hands the
// node the start it gave up on (tsnetNode.AbandonStart, which a real node
// judges: tsnet.Server's turns the diagnostic-log uploads off for the process
// where a start that allowed them has not returned, B830), once and before
// it closes the node, and says it gave up.
func TestAStopThatRunsOutOfGraceHandsTheNodeItsStart(t *testing.T) {
	node := newFakeTsnetNode()
	f := &tsnetFront{node: node, stderr: &safeBuffer{}, cancel: func() {}, done: make(chan struct{})}
	stopWithin(f, 50*time.Millisecond)
	if n, late := node.abandonCount(); n != 1 || late {
		t.Errorf("stop handed the node the start it gave up on %d time(s) (after closing it: %v), want once, "+
			"before closing it", n, late)
	}
	if n := node.closeCount(); n != 1 {
		t.Errorf("the node was closed %d time(s), want once", n)
	}
	if s := f.stderr.(*safeBuffer).String(); !strings.Contains(s, msgTsnetGaveUp) {
		t.Errorf("stop gave up on its goroutine without saying so; stderr=%q", s)
	}
}

// TestAStopWhoseGoroutineEndedInTimeHandsTheNodeNoStart is the twin: a
// goroutine that ended before the grace ran out leaves stop nothing to hand
// the node, and the node is closed once.
func TestAStopWhoseGoroutineEndedInTimeHandsTheNodeNoStart(t *testing.T) {
	node := newFakeTsnetNode()
	f := stoppableFront(t, node)
	stopWithin(f, time.Second)
	if n, _ := node.abandonCount(); n != 0 {
		t.Errorf("stop handed the node a start %d time(s) after its goroutine had ended, want none", n)
	}
	if n := node.closeCount(); n != 1 {
		t.Errorf("the node was closed %d time(s), want once", n)
	}
}

// TestAServerPublishedBeforeStopIsShutDownByIt is the twin: what was
// published before stop began is shut down by it.
func TestAServerPublishedBeforeStopIsShutDownByIt(t *testing.T) {
	f := stoppableFront(t, newFakeTsnetNode())
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ReadHeaderTimeout: time.Second}
	if !f.publishHTTPS(srv) {
		t.Fatal("an HTTPS server published before stop was refused")
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(lis) }()
	stopWithin(f, time.Second)
	select {
	case err := <-served:
		if !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("Serve = %v, want http.ErrServerClosed", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stop did not shut down the HTTPS server published before it")
	}
}

// TestATailnetHTTP3BindCutShortByTheShutdownServesNothing: the shutdown
// begins while the second address binds, before stop has run, and that
// bind succeeds anyway (ListenPacket takes no context). Neither server is
// published or started, both conns are closed, and nothing is reported:
// tsnetListen's rule for the HTTPS listener, on the HTTP/3 side.
func TestATailnetHTTP3BindCutShortByTheShutdownServesNothing(t *testing.T) {
	rec := loggingtest.Record(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	node := newFakeTsnetNode()
	node.ips = append(twoTailnetAddrs(), netip.MustParseAddr("100.64.0.2"))
	node.bind = func(n int) (net.PacketConn, error) {
		if n == 2 {
			cancel()
		}
		return net.ListenPacket("udp", "127.0.0.1:0")
	}
	t.Cleanup(node.closeHandedOut)
	f := stoppableFront(t, node)
	f.addr = "127.0.0.1:0"
	f.serveHTTP3(ctx)
	f.mu.Lock()
	published := len(f.h3Servers)
	f.mu.Unlock()
	if published != 0 {
		t.Errorf("%d HTTP/3 server(s) published after the shutdown began", published)
	}
	if n := node.bindCount(); n != 2 {
		t.Errorf("the node took %d HTTP/3 bind(s), want 2: none after the shutdown began", n)
	}
	for i, c := range node.handedOutConns() {
		select {
		case <-c.closed:
		default:
			t.Errorf("HTTP/3 conn %d was left open", i+1)
		}
	}
	if got := rec.Lines(msgH3Bound); len(got) != 0 {
		t.Errorf("a bind the shutdown cut short reported HTTP/3 as bound:\n%s", strings.Join(got, "\n"))
	}
	mustNotReportServe(t, rec, msgH3BindFailed, msgH3NoneBound, msgH3ServeFailed)
}

// TestStopIsBoundedByAnHTTP3HandlerThatIgnoresItsContext: quic-go runs
// ServeHTTP inside the WaitGroup of the connection's handling goroutine,
// and http3.Server.Shutdown past its deadline calls Close, which waits for
// every connection's handling to finish. A handler that ignores its
// context (a read from a hung NAS mount, say) therefore held stop, and the
// exit with it, for as long as it blocked. stop gives the drains the grace,
// and quic-go's force-close its allowance past it, says so, and closes the
// node under them (CodeRabbit, #1009).
func TestStopIsBoundedByAnHTTP3HandlerThatIgnoresItsContext(t *testing.T) {
	release := newGate()
	t.Cleanup(release.open)
	entered := make(chan struct{})
	var once sync.Once
	handler := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		once.Do(func() { close(entered) })
		release.wait() // never asks the request's context
	})
	serverTLS, clientTLS := loopbackTLSPair(t)
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	srv := &http3.Server{Handler: handler, TLSConfig: serverTLS}
	f := stoppableFront(t, newFakeTsnetNode())
	if !f.publishHTTP3([]tsnetH3Listener{{srv: srv, conn: conn}}) {
		t.Fatal("precondition: an HTTP/3 server published before stop was refused")
	}
	go func() { _ = srv.Serve(conn) }()
	client := &http3.Transport{TLSClientConfig: clientTLS}
	t.Cleanup(func() { _ = client.Close() })
	go func() {
		req, err := http.NewRequest(http.MethodGet, "https://"+conn.LocalAddr().String()+"/", nil)
		if err != nil {
			return
		}
		if resp, err := client.RoundTrip(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("precondition: the HTTP/3 request never reached the handler")
	}

	const grace = 500 * time.Millisecond
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		stopWithin(f, grace)
	}()
	drainLoopOnCleanup(t, release.open, stopped, "stop, once the handler was let go")
	select {
	case <-stopped:
	case <-time.After(10 * grace):
		t.Fatalf("stop was still draining %v after it began, past its %v grace, on an HTTP/3 "+
			"handler that ignores its context: the drain is not bounded", 10*grace, grace)
	}
	if s := f.stderr.(*safeBuffer).String(); !strings.Contains(s, msgTsnetDrainGaveUp) {
		t.Errorf("stop gave up on a drain without saying so; stderr=%q", s)
	}
	if n := f.node.(*fakeTsnetNode).closeCount(); n != 1 {
		t.Errorf("the node was closed %d time(s), want once: a drain that runs out of grace must not keep it open", n)
	}
}

// TestStopClosesTheNodeOnlyOnceTheForceCloseHasToldTheClient: past its
// deadline, http3.Server.Shutdown calls Close, which writes each
// connection's CONNECTION_CLOSE and only then waits for the handlers. A
// stop that closes the node the moment the grace runs out closes the conn
// those writes go to (a real node's Close takes its netstack down), so a
// client whose request is held is never told, and waits out its idle
// timeout. stop must give quic-go's force-close its allowance first.
func TestStopClosesTheNodeOnlyOnceTheForceCloseHasToldTheClient(t *testing.T) {
	route := newHeldRoute()
	serverTLS, clientTLS := loopbackTLSPair(t)
	node := newFakeTsnetNode()
	node.bind = func(int) (net.PacketConn, error) { return net.ListenPacket("udp", "127.0.0.1:0") }
	// Handed out by the node, so its Close closes the conn, as a real
	// node's does.
	conn, err := node.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(node.closeHandedOut)
	srv := &http3.Server{Handler: route.wrap(http.NotFoundHandler()), TLSConfig: serverTLS}
	f := stoppableFront(t, node)
	if !f.publishHTTP3([]tsnetH3Listener{{srv: srv, conn: conn}}) {
		t.Fatal("precondition: an HTTP/3 server published before stop was refused")
	}
	go func() { _ = srv.Serve(conn) }()
	told := newHTTP3Client(t, clientTLS).get("https://" + conn.LocalAddr().String() + heldPath)
	// Registered last, so it runs first: the held handler goes before the
	// rest is torn down.
	t.Cleanup(route.release.open)
	select {
	case <-route.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("precondition: the HTTP/3 request never reached the handler")
	}

	stopWithin(f, 500*time.Millisecond)
	if n := node.closeCount(); n != 1 {
		t.Fatalf("precondition: the node was closed %d time(s), want once", n)
	}
	mustHaveBeenToldTheServerClosed(t, told)
}

// TestASecondStopNeitherDrainsNorClosesTheNodeAgain: serve's shutdown
// branch stops the tailnet side, and the deferred stop, which every other
// exit needs, then follows it. That second call must do nothing. An HTTP/3
// server whose first drain gave up on a handler that ignores its context is
// still in Close, which holds the server's mutex while it waits for that
// handler, so a second drain waits on that mutex: a second grace and
// allowance, a second line, and a second close of the node.
func TestASecondStopNeitherDrainsNorClosesTheNodeAgain(t *testing.T) {
	route := newHeldRoute()
	serverTLS, clientTLS := loopbackTLSPair(t)
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	srv := &http3.Server{Handler: route.wrap(http.NotFoundHandler()), TLSConfig: serverTLS}
	node := newFakeTsnetNode()
	f := stoppableFront(t, node)
	if !f.publishHTTP3([]tsnetH3Listener{{srv: srv, conn: conn}}) {
		t.Fatal("precondition: an HTTP/3 server published before stop was refused")
	}
	go func() { _ = srv.Serve(conn) }()
	_ = newHTTP3Client(t, clientTLS).get("https://" + conn.LocalAddr().String() + heldPath)
	// Registered last, so it runs first: the held handler goes before the
	// rest is torn down.
	t.Cleanup(route.release.open)
	select {
	case <-route.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("precondition: the HTTP/3 request never reached the handler")
	}

	stopWithin(f, 500*time.Millisecond)
	stopWithin(f, 500*time.Millisecond)
	if n := strings.Count(f.stderr.(*safeBuffer).String(), msgTsnetDrainGaveUp); n != 1 {
		t.Errorf("stop reported giving up on the drain %d time(s), want once: the second stop drained again", n)
	}
	if n := node.closeCount(); n != 1 {
		t.Errorf("the node was closed %d time(s), want once: the second stop closed it again", n)
	}
}

// loopbackTLSPair is a server TLS config with a fresh self-signed
// certificate for 127.0.0.1, and a client config that trusts exactly it.
func loopbackTLSPair(t *testing.T) (server, client *tls.Config) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	server = &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
	}
	client = &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots, NextProtos: []string{http3.NextProtoH3}}
	return server, client
}

// stopWithin stops f with a drain context of grace, as serve's teardown
// does.
func stopWithin(f *tsnetFront, grace time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	f.stop(ctx)
}

// stoppableFront is a tsnetFront with no goroutine behind it (its done is
// closed already), so stop runs straight through to closing node.
func stoppableFront(t *testing.T, node *fakeTsnetNode) *tsnetFront {
	t.Helper()
	done := make(chan struct{})
	close(done)
	return &tsnetFront{node: node, stderr: &safeBuffer{}, cancel: func() {}, done: done}
}
