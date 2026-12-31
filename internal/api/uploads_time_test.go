package api

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// overEachProtocol runs test against a bridge that is asked over HTTP/1.1 and
// against one that is asked over HTTP/2, each behind a server with the time
// limits serve gives its own, and in a bubble whose clock moves only while
// everything in it waits.
func overEachProtocol(t *testing.T, test func(t *testing.T, b *receivingBridge, connections *atomic.Int32)) {
	for name, http2 := range map[string]bool{"HTTP1": false, "HTTP2": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newReceivingBridge(t)
				test(t, b, b.overHTTP(t, http2))
			})
		})
	}
}

// overHTTP has b asked through a server and connections in memory, and answers
// with the count of those made.
func (b *receivingBridge) overHTTP(t *testing.T, http2 bool) *atomic.Int32 {
	t.Helper()
	var protocols http.Protocols
	protocols.SetHTTP1(!http2)
	protocols.SetUnencryptedHTTP2(http2)
	l := &pipes{made: make(chan net.Conn), closed: make(chan struct{})}
	srv := &http.Server{Handler: b.Handler(), Protocols: &protocols,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 60 * time.Second, IdleTimeout: 120 * time.Second}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(l) }()
	client := &http.Transport{DialContext: l.dial, Protocols: &protocols}
	t.Cleanup(func() {
		client.CloseIdleConnections()
		_ = srv.Close()
		time.Sleep(time.Second) // a connection whose request was not read whole is closed after a moment
		<-served
	})
	b.do = func(r *http.Request) (*http.Response, error) {
		res, err := client.RoundTrip(r)
		if err == nil && res.ProtoAtLeast(2, 0) != http2 {
			t.Errorf("the bridge answered over %s", res.Proto)
		}
		return res, err
	}
	return &l.count
}

// pipes is a listener whose connections lie in memory.
type pipes struct {
	made   chan net.Conn
	closed chan struct{}
	once   sync.Once
	count  atomic.Int32
}

func (l *pipes) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	near, far := net.Pipe()
	select {
	case l.made <- far:
		l.count.Add(1)
		return near, nil
	case <-l.closed:
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (l *pipes) Accept() (net.Conn, error) {
	select {
	case c := <-l.made:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipes) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *pipes) Addr() net.Addr { return &net.UnixAddr{Name: "memory"} }

// slowBody comes piece by piece, each after a wait, and then ends or, where it
// stalls, never does. Closing it lets a read that waits go.
type slowBody struct {
	pieces []string
	wait   time.Duration
	stalls bool
	says   int64 // the length its request names, -1 for none

	rest   string
	closed chan struct{}
	once   sync.Once
}

func newSlowBody(t *testing.T, says int, wait time.Duration, stalls bool, pieces ...string) *slowBody {
	s := &slowBody{pieces: pieces, wait: wait, stalls: stalls, says: int64(says), closed: make(chan struct{})}
	t.Cleanup(func() { _ = s.Close() }) // or a sender the bridge has stopped listening to outlives its test
	return s
}

func (s *slowBody) Read(p []byte) (int, error) {
	if s.rest == "" {
		if len(s.pieces) == 0 {
			if !s.stalls {
				return 0, io.EOF
			}
			<-s.closed
			return 0, errors.New("the sender gave up")
		}
		select {
		case <-time.After(s.wait):
		case <-s.closed:
			return 0, errors.New("the sender gave up")
		}
		s.rest, s.pieces = s.pieces[0], s.pieces[1:]
	}
	n := copy(p, s.rest)
	s.rest = s.rest[n:]
	return n, nil
}

func (s *slowBody) Close() error {
	s.once.Do(func() { close(s.closed) })
	return nil
}

// piece is more than a connection's buffers hold back.
var piece = strings.Repeat("0123456789abcdef", 4<<10)

// TestABodyThatKeepsComingOutlivesTheServersReadTimeout: five minutes for one
// chunk, and for one list of files, of which none passes without a byte.
func TestABodyThatKeepsComingOutlivesTheServersReadTimeout(t *testing.T) {
	overEachProtocol(t, func(t *testing.T, b *receivingBridge, _ *atomic.Int32) {
		f := song{"Album/Long.flac", strings.Repeat(piece, 6)}
		sess := answered[uploadSessionDTO](t, b.create(b.sender, f), http.StatusCreated)
		slow := newSlowBody(t, len(f.body), 50*time.Second, false, piece, piece, piece, piece, piece, piece)
		began := time.Now()
		got := answered[uploadChunkDTO](t, b.put(b.sender, sess.ID, sess.Files[0].ID, 0, slow, f.body), http.StatusOK)
		if took := time.Since(began); took < 5*time.Minute {
			t.Errorf("the chunk took %v, so this test asks nothing of the server's time limits", took)
		}
		if !got.Complete || got.SHA256 != f.sum() {
			t.Errorf("the chunk is answered %+v, want the whole file", got)
		}
		if got := statesOf(b.commit(b.sender, sess.ID)); got != "stored" {
			t.Errorf("the commit after it answers %s", got)
		}

		pause := strings.Repeat(" ", len(piece))
		list := []string{`{"files":[` + pause, pause, pause, pause, pause, `{"path":"Album/Other.flac","size":1}]}`}
		for route, status := range map[string]int{"/v1/uploads/check": http.StatusOK, "/v1/uploads/sessions": http.StatusCreated} {
			if got := b.ask(b.sender, "POST", route, newSlowBody(t, -1, 50*time.Second, false, list...)); got.code != status {
				t.Errorf("%s answers a list of five minutes with %d %s, want %d", route, got.code, got.body, status)
			}
		}
	})
}

// TestABodyThatStopsComingIsAnsweredAsSuch: after a minute without a byte the
// sender is told so, and nothing of the chunk counts.
func TestABodyThatStopsComingIsAnsweredAsSuch(t *testing.T) {
	overEachProtocol(t, func(t *testing.T, b *receivingBridge, _ *atomic.Int32) {
		f := song{"Album/Long.flac", piece + piece}
		sess := answered[uploadSessionDTO](t, b.create(b.sender, f), http.StatusCreated)
		stalled := func(what string, ask func(body *slowBody) reply, start string) {
			t.Helper()
			body := newSlowBody(t, len(f.body), 0, true, start)
			defer func() { _ = body.Close() }()
			began := time.Now()
			ask(body).refused(t, http.StatusBadRequest, "body_incomplete")
			if took := time.Since(began); took < time.Minute || took > 2*time.Minute {
				t.Errorf("%s was answered after %v, want between one minute and two", what, took)
			}
		}
		stalled("a chunk", func(body *slowBody) reply {
			return b.put(b.sender, sess.ID, sess.Files[0].ID, 0, body, f.body)
		}, piece)
		for _, route := range []string{"/v1/uploads/check", "/v1/uploads/sessions"} {
			stalled(route, func(body *slowBody) reply { return b.ask(b.sender, "POST", route, body) },
				`{"files":[`+strings.Repeat(" ", 64<<10))
		}
		if got := answered[uploadSessionDTO](t, b.status(b.sender, sess.ID), http.StatusOK); got.Files[0].Offset != 0 {
			t.Errorf("the session says %+v, want nothing of the chunk", got.Files[0])
		}
		answered[uploadChunkDTO](t, b.put(b.sender, sess.ID, sess.Files[0].ID, 0, strings.NewReader(f.body), f.body), http.StatusOK)
	})
}

// TestALongAnswerReachesItsSenderAndKeepsTheConnection has every route take five
// minutes once its request is read, and then asks on the same connection. A read
// deadline that passes meanwhile would end the context of an HTTP/1.1 connection,
// and so of every later request on it.
func TestALongAnswerReachesItsSenderAndKeepsTheConnection(t *testing.T) {
	const sessions = "/v1/uploads/sessions"
	f := song{"Album/Song.flac", "the whole song"}
	routes := map[string]struct {
		at   string // the step that takes long
		code int
		ask  func(t *testing.T, b *receivingBridge) reply
	}{
		"capacity": {stepRoom, 200, func(_ *testing.T, b *receivingBridge) reply {
			return b.ask(b.sender, "GET", "/v1/uploads/capacity", nil)
		}},
		"check":  {stepRead, 200, func(_ *testing.T, b *receivingBridge) reply { return b.check(b.sender, f) }},
		"create": {stepLook, 201, func(_ *testing.T, b *receivingBridge) reply { return b.create(b.sender, f) }},
		"list":   {stepLook, 200, func(_ *testing.T, b *receivingBridge) reply { return b.ask(b.sender, "GET", sessions, nil) }},
		"status": {stepLook, 404, func(_ *testing.T, b *receivingBridge) reply { return b.status(b.sender, noSession) }},
		"abandon": {stepLook, 404, func(_ *testing.T, b *receivingBridge) reply {
			return b.ask(b.sender, "DELETE", sessions+"/"+noSession, nil)
		}},
		"chunk": {stepClock, 200, func(t *testing.T, b *receivingBridge) reply {
			long := song{f.path, piece + "the end"}
			sess := answered[uploadSessionDTO](t, b.create(b.sender, long), http.StatusCreated)
			b.hold(stepClock, func() { time.Sleep(5 * time.Minute) })
			// Its last bytes come in one read, and late enough for that read to
			// set the read deadline anew.
			slow := newSlowBody(t, len(long.body), 50*time.Second, false, piece, "the end")
			return b.put(b.sender, sess.ID, sess.Files[0].ID, 0, slow, long.body)
		}},
		"commit": {stepReceipt, 200, func(t *testing.T, b *receivingBridge) reply { return b.commit(b.sender, b.sent(t, f).ID) }},
	}
	for name, route := range routes {
		t.Run(name, func(t *testing.T) {
			overEachProtocol(t, func(t *testing.T, b *receivingBridge, connections *atomic.Int32) {
				if route.at != stepClock { // which a create asks for too
					b.hold(route.at, func() { time.Sleep(5 * time.Minute) })
				}
				began := time.Now()
				if got := route.ask(t, b); got.err != nil || got.code != route.code {
					t.Fatalf("after %v the answer is %v, want %d", time.Since(began), got, route.code)
				}
				if took := time.Since(began); took < 5*time.Minute {
					t.Fatalf("the answer took %v: nothing was slow", took)
				}
				b.step.Store(nil)
				if got := b.check(b.sender, f); got.code != http.StatusOK {
					t.Errorf("the next request is answered %v, want 200", got)
				}
				if n := connections.Load(); n != 1 {
					t.Errorf("%d connections were made, want one for all of it", n)
				}
			})
		})
	}
}

// TestACommitGoesOnWhenItsSenderLeaves: every file is brought in, received once and
// looked at by a scan, before the sender that lost its connection asks again. It
// is told so then, and until the commit has ended that one runs.
func TestACommitGoesOnWhenItsSenderLeaves(t *testing.T) {
	overEachProtocol(t, func(t *testing.T, b *receivingBridge, _ *atomic.Int32) {
		one, two := song{"Album/One.flac", "one"}, song{"Album/Two.flac", "two"}
		sess := b.sent(t, one, two)
		var written atomic.Int32
		b.hold(stepReceipt, func() { written.Add(1); time.Sleep(5 * time.Minute) })

		sender, leave := context.WithTimeout(t.Context(), time.Minute)
		defer leave()
		got := b.askUntil(sender, b.sender, "POST", "/v1/uploads/sessions/"+sess.ID+"/commit", nil)
		if got.err == nil {
			t.Fatalf("the sender that left was answered %v", got)
		}
		b.commit(b.sender, sess.ID).refused(t, http.StatusConflict, "commit_in_flight")

		time.Sleep(10 * time.Minute)
		if first, second := b.inLibrary(one.path), b.inLibrary(two.path); first != one.body || second != two.body || written.Load() != 2 {
			t.Errorf("with its sender gone the commit brought in %q and %q and wrote %d receipts, want both files and two", first, second, written.Load())
		}
		if got := b.scans.all(); len(got) != 1 || got[0] != "Music: Album" {
			t.Errorf("the scans asked for are %q, want one of the album", got)
		}
		if got := statesOf(b.commit(b.sender, sess.ID)); got != "stored stored" || written.Load() != 2 {
			t.Errorf("asked again the commit answers %s after %d receipts, want both files stored and no receipt more", got, written.Load())
		}
	})
}

// TestTheBridgesStopEndsACommit: at the next file, with an answer, and serve
// waits for it before it closes what the commit writes to. In no bubble, whose
// clock would stand still while DrainUploads waits for a lock.
func TestTheBridgesStopEndsACommit(t *testing.T) {
	b := newReceivingBridge(t)
	one, two := song{"Album/One.flac", "one"}, song{"Album/Two.flac", "two"}
	sess := b.sent(t, one, two)
	writing, goOn := make(chan struct{}), make(chan struct{})
	b.hold(stepReceipt, func() { close(writing); <-goOn })

	answer, drained := make(chan reply, 1), make(chan struct{})
	go func() { answer <- b.commit(b.sender, sess.ID) }()
	<-writing
	b.stop()
	go func() { b.DrainUploads(); close(drained) }()
	for b.uploadCommits.TryRLock() { // until DrainUploads waits, or has the lock
		b.uploadCommits.RUnlock()
		runtime.Gosched()
	}
	select {
	case <-drained:
		t.Error("the commits were waited for and one still writes")
	default:
	}
	close(goOn)
	(<-answer).refused(t, http.StatusServiceUnavailable, "shutting_down")
	<-drained
	b.commit(b.sender, sess.ID).refused(t, http.StatusServiceUnavailable, "shutting_down")
	if got := b.inLibrary(two.path); got != "" {
		t.Errorf("the second file is in the library as %q, though the bridge was stopping", got)
	}
}

// TestACommitOfAStoppingBridgeReceivesNothing: its stop began before the commit
// was asked for, and nothing waits for the commits yet.
func TestACommitOfAStoppingBridgeReceivesNothing(t *testing.T) {
	overEachProtocol(t, func(t *testing.T, b *receivingBridge, _ *atomic.Int32) {
		f := song{"Album/Song.flac", "the whole song"}
		sess := b.sent(t, f)
		b.stop()
		b.commit(b.sender, sess.ID).refused(t, http.StatusServiceUnavailable, "shutting_down")
		if got := b.inLibrary(f.path); got != "" {
			t.Errorf("the file is in the library as %q, though the bridge was stopping", got)
		}
	})
}
