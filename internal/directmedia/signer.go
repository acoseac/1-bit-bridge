package directmedia

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"sync"
	"syscall"
	"time"
)

// The transport to the tenant's signer (the plan's §2.1 to §2.3, §2.7 and
// §2.8), pinned beside Facts (backlog B1004 PR 3a): HTTP/1.1 on the Unix
// socket the control plane makes for one tenant, one connection a request,
// the peer's UID checked on each connection before a byte is sent, and every
// exchange bounded. It carries no request or answer of its own but the
// signer's health: the hosted mint's DTO is PR 3c's and the copy route's
// B1's, each built on Do.

// The transport's bounds (the plan's §2.8): the dial, the whole exchange
// from the dial to the answer's last byte, and the answer's size, its head
// and its body each.
const (
	DefaultDialTimeout     = time.Second
	DefaultExchangeTimeout = 5 * time.Second
	MaxAnswerBytes         = 16 << 10
)

// The headers of the bridge's error vocabulary that an answer carries.
const (
	HeaderErrorCode  = "X-Onebit-Error-Code"
	HeaderErrorScope = "X-Onebit-Error-Scope"
)

// Signer is the transport to one tenant's signer. Its zero bounds are
// §2.8's; a test shortens them. Safe for concurrent use.
type Signer struct {
	// Socket is directMedia.signerSocket.
	Socket string
	// UID is directMedia.signerUID: an answer is taken only from a peer of
	// this UID.
	UID int
	// DialTimeout and ExchangeTimeout are zero for the defaults.
	DialTimeout     time.Duration
	ExchangeTimeout time.Duration

	said sync.Map // a peer UID whose refusal was logged
}

// Answer is what the signer answered, handed on unchanged: its status, its
// body, the vocabulary's headers as sent, and, for an error status, the
// bridge's envelope where the body decodes as one. A consumer maps it by a
// closed table of constants (the plan's §2.7) and never relays it as read.
type Answer struct {
	Status     int
	Body       []byte
	Code       string // X-Onebit-Error-Code
	Scope      string // X-Onebit-Error-Scope
	RetryAfter string // Retry-After
	// Envelope is the body's {"error","message"}, nil where the status is
	// below 400 or the body is not one.
	Envelope *Envelope
}

// Envelope is the bridge's error envelope.
type Envelope struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

// Failure is a closed outcome where no answer was taken.
type Failure string

// The transport's failures.
const (
	// FailCannotRun: no socket is configured, or the host cannot read a
	// peer's credentials (not Linux).
	FailCannotRun Failure = "cannot_run"
	// FailMissing: nothing at the socket's path.
	FailMissing Failure = "socket_missing"
	// FailRefused: a socket with no listener.
	FailRefused Failure = "refused"
	// FailClosedUnread: the connection ended before a byte of an answer, as
	// the signer ends one from a UID it does not take (§2.2).
	FailClosedUnread Failure = "closed_unread"
	// FailPeer: the socket's peer runs as another UID than Signer.UID.
	FailPeer Failure = "peer_uid"
	// FailDeadline: the dial's or the exchange's bound passed.
	FailDeadline Failure = "deadline"
	// FailTooLarge: an answer's head or body past MaxAnswerBytes.
	FailTooLarge Failure = "too_large"
	// FailMalformed: anything else that is no HTTP answer.
	FailMalformed Failure = "malformed"
	// FailUnhealthy: GET /v1/health answered, and not 200 {"status":"ok"}.
	FailUnhealthy Failure = "unhealthy"
)

// Error is a request the transport took no answer for. Its text is its
// failure alone: never the socket's path, a body or an error's words.
type Error struct {
	Failure Failure
	// Status is GET /v1/health's where it answered (FailUnhealthy).
	Status int
	cause  error
	unread bool // FailDeadline's: it passed before a byte of an answer was read
}

func (e *Error) Error() string { return "signer: " + string(e.Failure) }

// silent reports whether the signer gave no byte of an answer: nothing at its
// socket, no listener there, a connection that ended unread, or a bound that
// passed before a byte was read. Any other failure can hide a refusal, one
// once an answer had begun among them.
func (e *Error) silent() bool {
	switch e.Failure {
	case FailMissing, FailRefused, FailClosedUnread:
		return true
	}
	return e.Failure == FailDeadline && e.unread
}

// Unwrap is the cause beneath, for errors.Is: an errno or one of a few
// sentinels (a deadline, an end of file, no peer check), never the network's
// or the parser's own error, which can name the socket or quote the signer's
// bytes; nil where neither is beneath.
func (e *Error) Unwrap() error { return e.cause }

// fail is f's Error, its cause what err holds of causeOf's.
func fail(f Failure, err error) *Error { return &Error{Failure: f, cause: causeOf(err)} }

// causeOf is the errno err holds, or the first of the sentinels it matches,
// or nil: what an Error may hand on without naming a path or quoting a byte.
func causeOf(err error) error {
	if err == nil {
		return nil
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errno
	}
	for _, s := range []error{os.ErrDeadlineExceeded, context.DeadlineExceeded, io.ErrUnexpectedEOF, io.EOF, errNoPeerCheck} {
		if errors.Is(err, s) {
			return s
		}
	}
	return nil
}

// Do sends one request to the signer on a connection of its own and reads
// its answer, the whole exchange within its bound. body, where not nil, is
// sent as JSON; header's entries are sent as written (a key keeps its case).
// An error is an *Error but where ctx ended first, when it is ctx's own
// error: the client went away, which a route answers 499.
func (s *Signer) Do(ctx context.Context, method, path string, body []byte, header http.Header) (*Answer, error) {
	if s.Socket == "" || !peerCheck {
		return nil, fail(FailCannotRun, errNoPeerCheck)
	}
	deadline := time.Now().Add(durationOr(s.ExchangeTimeout, DefaultExchangeTimeout))
	exch, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	conn, err := s.dial(exch)
	if err != nil {
		return nil, failure(ctx, exch, err, true)
	}
	defer conn.Close()
	_ = conn.SetDeadline(deadline)
	// A caller that goes away ends the exchange at once.
	defer context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, "http://signer"+path, rd)
	if err != nil {
		return nil, fail(FailMalformed, err)
	}
	for k, vs := range header {
		req.Header[k] = append([]string(nil), vs...)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Close = true
	if err := req.Write(conn); err != nil {
		// A signer that answers and closes with the request unread fails its
		// write too: a byte of that answer, still there to read, tells the two
		// apart.
		n, _ := conn.Read(make([]byte, 1))
		return nil, failure(ctx, exch, err, n == 0)
	}
	// The answer's head, to the blank line that ends it, is bounded at
	// MaxAnswerBytes: the reader lets the head's bound and one buffer more
	// through, and what the head took is what was read less what the buffer
	// still holds of the body. The body has a bound of its own, on its bytes
	// as decoded, its framing (a chunked body's sizes and line ends) read
	// under a looser one, and the exchange's deadline over all of it.
	in := &boundedReader{r: conn, left: MaxAnswerBytes + answerBuffer}
	br := bufio.NewReaderSize(in, answerBuffer)
	resp, err := http.ReadResponse(br, req)
	head := in.read - br.Buffered()
	if err != nil {
		if in.exhausted || head > MaxAnswerBytes {
			return nil, fail(FailTooLarge, nil)
		}
		return nil, failure(ctx, exch, err, in.read == 0)
	}
	defer resp.Body.Close()
	if head > MaxAnswerBytes {
		return nil, fail(FailTooLarge, nil)
	}
	in.left = maxAnswerWire
	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxAnswerBytes+1))
	switch {
	case len(raw) > MaxAnswerBytes:
		return nil, fail(FailTooLarge, nil)
	case err != nil:
		return nil, failure(ctx, exch, err, false)
	}
	a := &Answer{
		Status: resp.StatusCode, Body: raw,
		Code: resp.Header.Get(HeaderErrorCode), Scope: resp.Header.Get(HeaderErrorScope),
		RetryAfter: resp.Header.Get("Retry-After"),
	}
	if resp.StatusCode >= 400 {
		var env Envelope
		if json.Unmarshal(raw, &env) == nil && env.Error != "" {
			a.Envelope = &env
		}
	}
	return a, nil
}

// Health asks the signer's GET /v1/health (the plan's §2.9): nil for 200
// with {"status":"ok"}, FailUnhealthy for any other answer, and the
// transport's failure where none came.
func (s *Signer) Health(ctx context.Context) error {
	a, err := s.Do(ctx, http.MethodGet, "/v1/health", nil, nil)
	if err != nil {
		return err
	}
	var body struct {
		Status string `json:"status"`
	}
	if a.Status != http.StatusOK || json.Unmarshal(a.Body, &body) != nil || body.Status != "ok" {
		return &Error{Failure: FailUnhealthy, Status: a.Status}
	}
	return nil
}

// dial connects to the socket within the dial's bound and takes the
// connection only from a peer of the signer's UID.
func (s *Signer) dial(ctx context.Context) (*net.UnixConn, error) {
	d := net.Dialer{Timeout: durationOr(s.DialTimeout, DefaultDialTimeout)}
	c, err := d.DialContext(ctx, "unix", s.Socket)
	if err != nil {
		return nil, err
	}
	uc, ok := c.(*net.UnixConn)
	if !ok {
		_ = c.Close()
		return nil, fail(FailCannotRun, nil)
	}
	uid, err := PeerUID(uc)
	if err != nil {
		_ = c.Close()
		return nil, fail(FailCannotRun, err)
	}
	if uid != s.UID {
		_ = c.Close()
		if _, said := s.said.LoadOrStore(uid, true); !said {
			pkgLog.Warn("the signer's socket is held by a process of another UID than signerUID; nothing is sent to it",
				"uid", uid, "signerUID", s.UID)
		}
		return nil, fail(FailPeer, nil)
	}
	return uc, nil
}

// failure is the closed outcome of err: ctx's own error where the caller's
// context ended first; the deadline, with whether a byte of an answer had
// been read by then; the socket missing or refused; closed unread where the
// connection ended before a byte of an answer came; and malformed for
// anything else.
func failure(ctx, exch context.Context, err error, nothingRead bool) error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	if cerr := ctx.Err(); cerr != nil {
		return cerr
	}
	var ne net.Error
	if exch.Err() != nil || (errors.As(err, &ne) && ne.Timeout()) {
		e = fail(FailDeadline, err)
		e.unread = nothingRead
		return e
	}
	switch {
	case errors.Is(err, syscall.ENOENT):
		return fail(FailMissing, err)
	case errors.Is(err, syscall.ECONNREFUSED):
		return fail(FailRefused, err)
	case nothingRead && (errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)):
		return fail(FailClosedUnread, err)
	}
	return fail(FailMalformed, err)
}

// answerBuffer is the answer's reader's buffer; maxAnswerWire bounds the
// bytes a body's framing may take on the wire, its decoded bytes bounded at
// MaxAnswerBytes: a body of 16 KiB in chunks of one byte runs to about 96 KiB.
const (
	answerBuffer  = 4 << 10
	maxAnswerWire = 1 << 20
)

// boundedReader lets left bytes more through, then answers io.EOF and says
// so (exhausted), counting what it let through.
type boundedReader struct {
	r         io.Reader
	left      int
	read      int
	exhausted bool
}

func (b *boundedReader) Read(p []byte) (int, error) {
	if b.left <= 0 {
		b.exhausted = true
		return 0, io.EOF
	}
	if len(p) > b.left {
		p = p[:b.left]
	}
	n, err := b.r.Read(p)
	b.read += n
	b.left -= n
	return n, err
}

func durationOr(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}
