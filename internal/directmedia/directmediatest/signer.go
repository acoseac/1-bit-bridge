// Package directmediatest is a fake of the tenant's signer for tests (the
// plan's §7.3): an HTTP/1.1 server on a Unix listener in the test's
// temporary directory, bound by its basename from that directory so a deep
// checkout stays inside sun_path (B544), answering what the test programs,
// in turn, with a delay the test holds or a close unread, and recording
// every request's bytes as they came. Like net/http/httptest it is imported
// only by tests.
package directmediatest

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"
)

// socketName is the fake's socket's basename in its directory.
const socketName = "signer.sock"

// maxSunPath is sun_path's room for a path on Linux, its NUL aside.
const maxSunPath = 107

// Answer is one answer the fake gives a request.
type Answer struct {
	Status int
	// Header is sent as written.
	Header http.Header
	Body   string
	// Raw, where set, is written whole in place of an HTTP answer; set and
	// empty, the connection ends with no byte of one, the request read.
	Raw []byte
	// Left, where set, keeps the connection open once Raw is written, until
	// the client ends it, and is then sent whether the client had read every
	// byte of Raw. It needs room for what is sent.
	Left chan<- bool
	// CloseUnread closes the connection as it is accepted, reading nothing
	// and answering nothing but Raw: the signer's refusal of a UID it does
	// not take.
	CloseUnread bool
	// Read, where set, runs once the request is read, before the answer, on
	// a goroutine of the fake's: it never ends the test itself.
	Read func()
	// Hold, where set, keeps the answer until it is closed, the request read.
	Hold <-chan struct{}
}

// Signer is the fake. Every method is safe for concurrent use.
type Signer struct {
	// Path is the socket's absolute path; Socket is what a client in the
	// test dials: Path where it fits sun_path, else the basename, the
	// test's working directory being the socket's.
	Path, Socket string

	l        *net.UnixListener
	mu       sync.Mutex
	answers  []Answer
	next     int
	accepted int
	reqs     [][]byte
	wg       sync.WaitGroup
	stopped  chan struct{}
}

// Start serves a fake signer for the rest of t, answering with answers in
// turn, the last repeated. It changes t's working directory to the socket's
// (t.Chdir), so t must not be parallel; its cleanup stops the fake.
func Start(t *testing.T, answers ...Answer) *Signer {
	t.Helper()
	dir := t.TempDir()
	t.Chdir(dir)
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: socketName, Net: "unix"})
	if err != nil {
		t.Fatalf("the fake signer cannot listen: %v", err)
	}
	s := &Signer{Path: filepath.Join(dir, socketName), l: l, stopped: make(chan struct{})}
	s.Socket = s.Path
	if len(s.Path) > maxSunPath {
		s.Socket = socketName
	}
	s.Program(answers...)
	s.wg.Add(1)
	go s.serve()
	t.Cleanup(s.Stop)
	return s
}

// Program replaces the answers still to come.
func (s *Signer) Program(answers ...Answer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answers, s.next = append([]Answer(nil), answers...), 0
}

// Requests is every request's bytes, as the fake received them, in order.
func (s *Signer) Requests() [][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([][]byte, len(s.reqs))
	for i, r := range s.reqs {
		out[i] = append([]byte(nil), r...)
	}
	return out
}

// Accepted is how many connections the fake has taken, those among them it
// read no request from, which Requests does not hold.
func (s *Signer) Accepted() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.accepted
}

// Stop closes the listener, lets a held answer go, and waits for every
// connection's goroutine, at most ten seconds.
func (s *Signer) Stop() {
	s.mu.Lock()
	select {
	case <-s.stopped:
	default:
		close(s.stopped)
	}
	s.mu.Unlock()
	_ = s.l.Close()
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
	}
}

func (s *Signer) serve() {
	defer s.wg.Done()
	for {
		c, err := s.l.AcceptUnix()
		if err != nil {
			return
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer c.Close()
			s.answer(c, s.take())
		}()
	}
}

// take counts a connection and is its answer: the last repeats; none is a
// 500.
func (s *Signer) take() Answer {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.accepted++
	if len(s.answers) == 0 {
		return Answer{Status: http.StatusInternalServerError}
	}
	a := s.answers[min(s.next, len(s.answers)-1)]
	s.next++
	return a
}

// answer reads one request from c, recording its bytes, and gives a.
func (s *Signer) answer(c *net.UnixConn, a Answer) {
	if a.CloseUnread {
		if len(a.Raw) > 0 {
			_, _ = c.Write(a.Raw)
		}
		return
	}
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	var seen bytes.Buffer
	br := bufio.NewReader(io.TeeReader(c, &seen))
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, req.Body)
	s.mu.Lock()
	s.reqs = append(s.reqs, append([]byte(nil), seen.Bytes()...))
	s.mu.Unlock()
	if a.Read != nil {
		a.Read()
	}
	if a.Hold != nil {
		select {
		case <-a.Hold:
		case <-s.stopped:
			return
		}
	}
	if a.Raw != nil {
		_, _ = c.Write(a.Raw)
		if a.Left != nil {
			// A Unix socket closed with bytes in it unread resets its peer; one
			// closed empty ends it.
			_ = c.SetReadDeadline(time.Time{})
			_, err := c.Read(make([]byte, 1))
			a.Left <- errors.Is(err, io.EOF)
		}
		return
	}
	h := http.Header{}
	for k, vs := range a.Header {
		h[k] = vs
	}
	h.Set("Content-Length", strconv.Itoa(len(a.Body)))
	resp := &http.Response{
		StatusCode: a.Status, ProtoMajor: 1, ProtoMinor: 1, Header: h, Close: true,
		Body: io.NopCloser(bytes.NewReader([]byte(a.Body))), ContentLength: int64(len(a.Body)),
	}
	_ = resp.Write(c)
}
