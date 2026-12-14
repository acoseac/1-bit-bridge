//go:build linux

package api

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
	h3qlog "github.com/quic-go/quic-go/http3/qlog"
	quicqlog "github.com/quic-go/quic-go/qlog"
	"github.com/quic-go/quic-go/qlogwriter"
)

// What an HTTP/3 transport keeps of a response once its flush has answered
// (quic-go v0.66.0, send_stream.go): a stream's write returns once what
// remains to be sent past the credit its peer granted fits the stream's
// pending frame (canBufferStreamFrame, at most protocol.MaxPacketBufferSize,
// 1,452 bytes), and that frame leaves when credit comes, no deadline on it.
// The cases below hold the bound from both sides, so a quic-go that widens
// it turns the second red.

// h3Window is the client's stream receive window, fixed: the credit the
// response stream has, since the client reads its headers alone, under the
// quarter of the window whose reading would grant more.
const h3Window = 2048

// h3Trace is a server connection's trace (quic.Config.Tracer): the length of
// each HTTP/3 HEADERS and DATA frame it creates, its framing included, by
// stream, and each STREAM_DATA_BLOCKED frame it sends.
type h3Trace struct {
	mu      sync.Mutex
	frames  map[quic.StreamID][]int
	blocked chan quicqlog.StreamDataBlockedFrame
}

func (r *h3Trace) AddProducer() qlogwriter.Recorder { return r }

func (r *h3Trace) Close() error { return nil }

func (r *h3Trace) RecordEvent(ev qlogwriter.Event) {
	switch e := ev.(type) {
	case h3qlog.FrameCreated:
		switch e.Frame.Frame.(type) {
		case h3qlog.HeadersFrame, h3qlog.DataFrame:
			r.mu.Lock()
			r.frames[e.StreamID] = append(r.frames[e.StreamID], e.Raw.Length)
			r.mu.Unlock()
		}
	case quicqlog.PacketSent:
		for _, f := range e.Frames {
			if b, ok := f.Frame.(*quicqlog.StreamDataBlockedFrame); ok {
				select {
				case r.blocked <- *b:
				default:
				}
			}
		}
	}
}

// streamFrames is the lengths of stream's HEADERS and DATA frames so far.
func (r *h3Trace) streamFrames(stream quic.StreamID) []int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]int(nil), r.frames[stream]...)
}

// streamBytes is what stream's HEADERS and DATA frames came to.
func (r *h3Trace) streamBytes(stream quic.StreamID) (n int) {
	for _, l := range r.streamFrames(stream) {
		n += l
	}
	return n
}

// pinnedHeaders sets, as its status is written, the two response headers
// whose values change from one response to the next, the request's id and
// the date, to one value each: every response to one range then has one
// HEADERS frame of one length.
type pinnedHeaders struct{ http.ResponseWriter }

func (w pinnedHeaders) WriteHeader(code int) {
	w.Header().Set("X-Request-Id", "0123456789abcdef")
	w.Header().Set("Date", "Sun, 29 Nov 2026 12:00:00 GMT")
	w.ResponseWriter.WriteHeader(code)
}

func (w pinnedHeaders) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// holdAtFlush is a write deadline that, while armed, holds the library as a
// body's end flushes: after the guard's last admission of the body, before
// anything is handed to the transport.
type holdAtFlush struct {
	directmedia.WriteDeadline
	armed *atomic.Bool
	hold  func()
}

func (d holdAtFlush) Flush() error {
	if d.armed.Load() {
		d.hold()
	}
	return d.WriteDeadline.Flush()
}

// h3Server serves fx's API over HTTP/3 on loopback, its response headers
// pinned and each connection traced: trace waits for the n-th connection's
// trace, the connections made one at a time.
type h3Server struct {
	addr   string
	pool   *x509.CertPool
	mu     sync.Mutex
	traces []*h3Trace
	made   chan struct{}
}

func newH3Server(t *testing.T, fx *dmFixture) *h3Server {
	t.Helper()
	cert, pool := selfSignedLoopback(t)
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &h3Server{addr: pc.LocalAddr().String(), pool: pool, made: make(chan struct{}, 16)}
	h := fx.srv.Handler()
	srv := &http3.Server{
		Handler:   http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(pinnedHeaders{w}, r) }),
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, NextProtos: []string{http3.NextProtoH3}},
		QUICConfig: &quic.Config{Tracer: func(context.Context, bool, quic.ConnectionID) qlogwriter.Trace {
			r := &h3Trace{frames: map[quic.StreamID][]int{}, blocked: make(chan quicqlog.StreamDataBlockedFrame, 64)}
			s.mu.Lock()
			s.traces = append(s.traces, r)
			s.mu.Unlock()
			s.made <- struct{}{}
			return r
		}},
	}
	go func() { _ = srv.Serve(pc) }()
	t.Cleanup(func() { _ = srv.Close(); _ = pc.Close() })
	return s
}

// connections is how many connections the server has made: the index of
// the trace of the next one, which a client's first request makes.
func (s *h3Server) connections() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.traces)
}

func (s *h3Server) trace(t *testing.T, n int) *h3Trace {
	t.Helper()
	for {
		s.mu.Lock()
		if len(s.traces) > n {
			r := s.traces[n]
			s.mu.Unlock()
			return r
		}
		s.mu.Unlock()
		select {
		case <-s.made:
		case <-time.After(guardWait):
			t.Fatalf("connection %d was not made within %s", n, guardWait)
		}
	}
}

// client is a client on a connection of its own whose stream receive
// window, where window is not zero, is window bytes, fixed.
func (s *h3Server) client(t *testing.T, window uint64) *http.Client {
	tr := &http3.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: s.pool, NextProtos: []string{http3.NextProtoH3}}}
	if window != 0 {
		tr.QUICConfig = &quic.Config{InitialStreamReceiveWindow: window, MaxStreamReceiveWindow: window}
	}
	t.Cleanup(func() { _ = tr.Close() })
	return &http.Client{Transport: tr}
}

// rangeOf asks c for the first n bytes of the eligible original, a 206.
func (s *h3Server) rangeOf(t *testing.T, c *http.Client, fx *dmFixture, n int) *http.Response {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), guardWait)
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+s.addr+"/v1/read?path="+dmSmall, nil)
	req.Header.Set("Authorization", "Bearer "+fx.token)
	req.Header.Set("X-Client-Version", "2.4")
	req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", n-1))
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusPartialContent {
		t.Fatalf("the range answered %d, want 206", resp.StatusCode)
	}
	return resp
}

// TestAnHTTP3ResponseKeepsNoMoreThanItsStreamsPendingFramePastItsFlush: an
// eligible range over a real HTTP/3 transport to a client whose stream
// window is fixed, its body below HTTP/3's small-response buffer, so the
// body's end flushes all of it, the response's headers pinned and each
// stream's frames measured from the server's own trace. The body size is
// found so the response's stream data, HTTP/3's framing included, comes to
// the window and 1,452 bytes, and then 1,453. At 1,452 the flush answers,
// the handler ends uncut, the library is held once its end is seen, and the
// body still arrives whole once the client reads, its bytes counted as
// taken. At 1,453, the library held once the guard's last admission has
// passed, the flush waits on the credit, which stays fixed: the response is
// still pending once the server has sent all the credit allows, and the
// client's going away ends it cut.
func TestAnHTTP3ResponseKeepsNoMoreThanItsStreamsPendingFramePastItsFlush(t *testing.T) {
	fx := newDMFixture(t, nil)
	var armed atomic.Bool
	fx.rewire(func(w http.ResponseWriter) directmedia.WriteDeadline {
		return holdAtFlush{WriteDeadline: fx.facts.WallDeadline(w), armed: &armed, hold: func() { fx.set(heldBy("fair_use")) }}
	})
	s := newH3Server(t, fx)
	original, err := os.ReadFile(filepath.Join(fx.r2, "Artist", "Album", "small.flac"))
	if err != nil {
		t.Fatal(err)
	}
	probe := s.client(t, 0)
	asked := 0
	// streamFor is what the response stream for the first n bytes comes to,
	// asked on the probe's connection, the first, with quic-go's window.
	streamFor := func(n int) (total, headers int) {
		resp := s.rangeOf(t, probe, fx, n)
		if _, err := io.Copy(io.Discard, resp.Body); err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		stream := quic.StreamID(4 * asked)
		asked++
		frames := s.trace(t, 0).streamFrames(stream)
		if len(frames) != 2 {
			t.Fatalf("the response to %d bytes came in frames %v, want its HEADERS and one DATA", n, frames)
		}
		return frames[0] + frames[1], frames[0]
	}
	// bodyFor is the body size whose response stream comes to want bytes.
	bodyFor := func(want int) (n, headers int) {
		n = want - 200
		for range 6 {
			total, h := streamFor(n)
			if total == want {
				return n, h
			}
			n += want - total
		}
		t.Fatalf("no body size gives a response stream of %d bytes", want)
		return 0, 0
	}
	within, headers := bodyFor(h3Window + 1452)
	past, _ := bodyFor(h3Window + 1453)
	t.Logf("bodies of %d and %d bytes, HEADERS of %d, past a credit of %d", within, past, headers, h3Window)
	if 4*headers >= h3Window || past >= 4096 {
		t.Fatalf("HEADERS of %d and a body of %d: the client's read of the headers would grant credit, or the body would not wait for the end's flush",
			headers, past)
	}
	// A body of 64 bytes to 16 KiB goes in one DATA frame with 3 bytes of
	// framing, its type and a 2-byte length, so the bodies found are these.
	if within != h3Window+1452-headers-3 || past != within+1 {
		t.Fatalf("bodies of %d and %d bytes beside HEADERS of %d, want %d and %d", within, past, headers,
			h3Window+1452-headers-3, h3Window+1453-headers-3)
	}

	t.Run("1,452 bytes past its credit", func(t *testing.T) {
		rec := loggingtest.ParkOn(t, "http")
		defer rec.Release()
		before := fx.counters.Bytes(directmedia.ClassEligible)
		conn := s.connections()
		resp := s.rangeOf(t, s.client(t, h3Window), fx, within)
		defer resp.Body.Close()
		rec.Wait(t)
		fx.set(heldBy("fair_use"))
		rec.Release()
		body, err := io.ReadAll(resp.Body)
		if err != nil || !bytes.Equal(body, original[:within]) {
			t.Fatalf("the client read %d bytes and its body ended %v, want the %d it asked for, whole", len(body), err, within)
		}
		if got := rec.Lines("http"); len(got) != 1 || strings.Contains(got[0], "cut=true") {
			t.Errorf("the access records are %q, want one, not cut", got)
		}
		if got := fx.counters.Bytes(directmedia.ClassEligible) - before; got != uint64(within) {
			t.Errorf("counted %d eligible bytes, want the %d the writes took", got, within)
		}
		if got := s.trace(t, conn).streamBytes(0); got != h3Window+1452 {
			t.Errorf("the response stream came to %d bytes, want %d", got, h3Window+1452)
		}
	})

	t.Run("1,453 bytes past its credit", func(t *testing.T) {
		rec := loggingtest.ParkOn(t, "http")
		defer rec.Release()
		fx.set(nil)
		armed.Store(true)
		defer armed.Store(false)
		conn := s.connections()
		resp := s.rangeOf(t, s.client(t, h3Window), fx, past)
		trace := s.trace(t, conn)
		select {
		case b := <-trace.blocked:
			if b.StreamID != 0 || int64(b.MaximumStreamData) != h3Window {
				t.Fatalf("stream %d was blocked at %d, want stream 0 at the window, %d", b.StreamID, b.MaximumStreamData, h3Window)
			}
		case <-time.After(guardWait):
			t.Fatal("the response stream was never blocked on its credit")
		}
		if got := rec.Lines("http"); len(got) != 0 {
			t.Fatalf("the response ended while its credit stayed fixed: %q", got)
		}
		_ = resp.Body.Close()
		rec.Wait(t)
		rec.Release()
		if got := rec.Lines("http"); len(got) != 1 || !strings.Contains(got[0], "cut=true") ||
			!strings.Contains(got[0], fmt.Sprintf("bytes=%d", past)) {
			t.Errorf("the access records are %q, want one, marked cut, %d bytes taken", got, past)
		}
		if got := trace.streamBytes(0); got != h3Window+1453 {
			t.Errorf("the response stream came to %d bytes, want %d", got, h3Window+1453)
		}
	})
}
