package cloudcopy

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// The routes of the library that receives (PROTOCOL.md, "Music from another
// bridge") and the bounds this bridge puts on them.
const (
	sessionsRoute = "/v1/uploads/sessions"

	connectLimit = 10 * time.Second // and as much again for TLS
	chunkLimit   = 10 * time.Minute // 4 MiB at 8 KiB a second
	routeLimit   = 15 * time.Minute // every other request, the answer's last byte included

	minChunk = 64 << 10
	maxChunk = 4 << 20

	fileBound = 8 << 10  // what an answer says of one file, a name in escapes included
	listBound = 64 << 20 // the list of every session of this token, read one at a time

	// versionHeader is on every answer of a bridge, its refusals included. One
	// without it is somebody else's, a proxy's or a cache's, whatever it says.
	versionHeader = "X-Bridge-Protocol"
)

// Kind says what ended a session early.
type Kind string

const (
	KindSignedOut     Kind = "signed-out"     // no sign-in, or not the one of the start
	KindFull          Kind = "library-full"   // no room for the files
	KindNotAvailable  Kind = "not-available"  // the library cannot just now
	KindNotSupported  Kind = "not-supported"  // the library cannot take copies
	KindNotReached    Kind = "not-reached"    // no answer, or one of something in between
	KindNotUnderstood Kind = "not-understood" // an answer that does not fit what was asked
	KindNotSaved      Kind = "not-saved"      // the caller's SaveRecord failed: Err is its error
	KindOtherRecord   Kind = "other-record"   // of another library, sign-in or batch: nothing was asked
)

// SessionError is why a session stopped before every file had its outcome and
// the library was left tidy. Its record says where the next run goes on.
type SessionError struct {
	Kind  Kind
	Wait  time.Duration // what the library asked for, within the bounds, 0 for nothing
	Cause string        // a code below or a word of this package's: never the library's text
	Err   error
}

func (e *SessionError) Error() string {
	return strings.TrimSuffix("cloudcopy: "+string(e.Kind)+": "+e.Cause, ": ")
}

func (e *SessionError) Unwrap() error { return e.Err }

// about is err where it is a SessionError, and an empty one for every other
// error and for none.
func about(err error) SessionError {
	var e *SessionError
	if errors.As(err, &e) {
		return *e
	}
	return SessionError{}
}

func notUnderstood(cause string) error {
	return &SessionError{Kind: KindNotUnderstood, Cause: cause}
}

// errGone: the library has no such session, or no such file in it.
var errGone = errors.New("cloudcopy: no such session")

// The library's codes that this bridge acts on.
const (
	wireUnauthorized = "unauthorized"
	wireNotFound     = "not_found"
	wireInvalid      = "invalid_request"
	wireBadRequest   = "bad_request"
	wireTooLarge     = "too_large"
	wireDigest       = "digest_mismatch"
	wireOffset       = "offset_mismatch"
	wireBroken       = "body_incomplete"
	wireLost         = "staging_lost"
	wireInternal     = "internal"
	wireFull         = "insufficient_storage"
	wireCommitting   = "commit_in_flight"
	wireUnfinished   = "commit_unfinished"
	wireStopping     = "shutting_down"
	wireRate         = "rate_limited"
	wireBacklog      = "backlog_full"
	wireNoRoot       = "root_not_mounted"
	wireNoTokens     = "upload_tokens_unreadable"
	wireNoProbe      = "space_unknown"
	wireReadOnly     = "library_read_only"
	wireNoStorage    = "storage_unavailable"
	wireUnreadable   = "library_unreadable"
	wireReplaces     = "no_replace_unsupported"
	wireNotDurable   = "storage_not_durable"
)

// kinds is what each code means for a session where no step takes it for its
// own. A code that is not here is a newer library's.
var kinds = map[string]Kind{
	wireUnauthorized: KindSignedOut,
	wireFull:         KindFull,
	wireBroken:       KindNotReached, // the body did not come through
	wireNotFound:     KindNotSupported,
	wireReplaces:     KindNotSupported,
	wireNotDurable:   KindNotSupported,
	wireInternal:     KindNotAvailable,
	wireCommitting:   KindNotAvailable,
	wireUnfinished:   KindNotAvailable,
	wireStopping:     KindNotAvailable,
	wireRate:         KindNotAvailable,
	wireBacklog:      KindNotAvailable, // it still stores what it has: nothing failed
	wireNoRoot:       KindNotAvailable,
	wireNoTokens:     KindNotAvailable,
	wireNoProbe:      KindNotAvailable,
	wireReadOnly:     KindNotAvailable,
	wireNoStorage:    KindNotAvailable,
	wireUnreadable:   KindNotAvailable,
	wireInvalid:      KindNotUnderstood,
	wireBadRequest:   KindNotUnderstood,
	wireTooLarge:     KindNotUnderstood,
	wireDigest:       KindNotUnderstood,
	wireOffset:       KindNotUnderstood,
	wireLost:         KindNotUnderstood,
}

// notTheirs is for an answer that somebody else gave in the library's place:
// whether the library ever heard the request is open.
func notTheirs(wait time.Duration) error {
	return &SessionError{Kind: KindNotReached, Wait: wait, Cause: causeNotTheirs}
}

// refusal reads an answer that is not the one asked for. One without a code is
// not the library's: a proxy, a portal or a redirect answered in its place. So is
// a 401 without the library's own word for it, which would end a sign-in that is
// good. The one code that settles files, all of a create's, does so with its own
// status alone.
func refusal(status int, code string, wait time.Duration) error {
	kind, known := kinds[code]
	known = known && (code != wireInvalid || status == http.StatusBadRequest)
	switch {
	case code == "" || status < http.StatusBadRequest || (status == http.StatusUnauthorized) != (code == wireUnauthorized):
		return notTheirs(wait)
	case known:
		return &SessionError{Kind: kind, Wait: wait, Cause: code}
	case status >= http.StatusInternalServerError:
		return &SessionError{Kind: KindNotAvailable, Wait: wait, Cause: "an unknown code"}
	}
	return notUnderstood("an unknown code")
}

// wireID is what an id may be: it becomes a part of the next request's path.
var wireID = regexp.MustCompile(`^[0-9A-Za-z_-]{1,128}$`)

// wireFile is what the library says of one file, in a session, for a chunk and
// after a commit, and of a file it does not take.
type wireFile struct {
	ID          string `json:"id"`
	Path        string `json:"path"`
	Size        int64  `json:"size"`
	Offset      int64  `json:"offset"`
	Fingerprint string `json:"fingerprint"`
	State       string `json:"state"`
	SHA256      string `json:"sha256"`
	Reason      string `json:"reason"`
}

// wireSession is a session, or a commit's answer, which has the files alone.
type wireSession struct {
	ID         string     `json:"id"`
	ChunkBytes int64      `json:"chunkBytes"`
	Files      []wireFile `json:"files"`
	Rejected   []wireFile `json:"rejected"`
}

// wireDeclared is one file of a create.
type wireDeclared struct {
	Path        string `json:"path"`
	Size        int64  `json:"size"`
	Digest      string `json:"digest"`
	Fingerprint string `json:"fingerprint"`
}

// limits are the tests' own: production leaves them empty.
type limits struct {
	trust *tls.Config // the certificates to trust, nil for the system's
	// within gives a request its time, nil for context.WithTimeout.
	within func(context.Context, time.Duration) (context.Context, context.CancelFunc)
	// dial makes a connection, nil for the network's, by the system's proxy.
	dial func(ctx context.Context, network, address string) (net.Conn, error)
}

// dialing is the transport of one session. Its connections are kept between the
// requests and closed with life, whatever a request that was given up has left
// on them. A dead line is found by the pings where the library speaks HTTP/2,
// and by the request's limit where it does not.
func dialing(life context.Context, by limits) *http.Transport {
	dial, proxy := (&net.Dialer{Timeout: connectLimit}).DialContext, http.ProxyFromEnvironment
	if by.dial != nil {
		dial, proxy = by.dial, nil
	}
	return &http.Transport{
		Proxy: proxy,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := dial(ctx, network, address)
			if err == nil {
				context.AfterFunc(life, func() { _ = conn.Close() })
			}
			return conn, err
		},
		TLSClientConfig:     by.trust,
		TLSHandshakeTimeout: connectLimit,
		ForceAttemptHTTP2:   true,
		HTTP2: &http.HTTP2Config{
			SendPingTimeout: 30 * time.Second, PingTimeout: 15 * time.Second, WriteByteTimeout: time.Minute,
		},
	}
}

// lent is the session's one buffer as a request's body. The transport may read
// on after the answer has come, so once a request is over it is taken back:
// from then on the buffer is the next chunk's, and a late read gets nothing.
type lent struct {
	mu   sync.Mutex
	rest *bytes.Reader
}

func (l *lent) Read(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.rest == nil {
		return 0, http.ErrBodyReadAfterClose
	}
	return l.rest.Read(p)
}

func (l *lent) Close() error { l.takeBack(); return nil }

func (l *lent) takeBack() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rest = nil
}

// uploadRequest builds every request of a session, and nothing else in it
// reveals the library's token: it goes to that library's address, over https
// alone, and in the header alone. The plan's own requests are client.do's.
func uploadRequest(ctx context.Context, to Library, method, path string, body []byte) (*http.Request, *lent, error) {
	if !libraryAddress(to.URL) {
		return nil, nil, errors.New("cloudcopy: not an address of a library")
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(to.URL, "/")+sessionsRoute+path, nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+to.Token.Reveal())
	buffer := &lent{rest: bytes.NewReader(body)}
	if body != nil {
		req.Body, req.ContentLength = buffer, int64(len(body))
		req.Header.Set("Content-Type", "application/json")
	}
	if method == http.MethodPut {
		digest := sha256.Sum256(body)
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("Content-Digest", "sha-256=:"+base64.StdEncoding.EncodeToString(digest[:])+":")
	}
	return req, buffer, nil
}

// patient makes a request, and again while what it ends with is of one of these
// kinds: after the wait the library asked for, or else after waits that grow. It
// ends with the caller's context alone. Waiting here is what keeps the session, its
// record and what was read of the files at home, which a new run reads again.
func (s *session) patient(ctx context.Context, request func() error, with ...Kind) error {
	for wait := minWait; ; wait = min(wait*3/2, maxWait) {
		err := request()
		why := about(err)
		if !slices.Contains(with, why.Kind) {
			return err
		}
		s.batch.Sleep(ctx, cmp.Or(why.Wait, wait), why)
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
}

// ask is askOnce for a library that cannot just now: such a refusal is its own
// word that nothing was done, so the same request is made again (patient). A
// chunk that its disk failed is counted instead (send).
func (s *session) ask(ctx context.Context, method, path string, body []byte, want int, read func(*json.Decoder) error) (err error) {
	waited := s.patient(ctx, func() error {
		if err = s.askOnce(ctx, method, path, body, want, read); method == http.MethodPut && about(err).Cause == wireInternal {
			return nil
		}
		return err
	}, KindNotAvailable)
	if waited != nil {
		return waited
	}
	return err
}

// askOnce sends one request of the session and has read take its answer, nil
// where that has no body. It asks for the library first, every time, and never
// keeps what it is told: somebody can have signed out, and in to another account,
// while a file was read or a request held, and nothing of this session may go there.
func (s *session) askOnce(ctx context.Context, method, path string, body []byte, want int, read func(*json.Decoder) error) error {
	if s.batch.Hold != nil {
		// The request that ends the session sends nothing, and comes once every file is settled:
		// it goes out all the same, so that the caller hears what became of them.
		if err := s.batch.Hold(ctx); err != nil && (method != http.MethodDelete || ctx.Err() != nil) {
			return err
		}
	}
	to, signIn, ok := s.batch.Library()
	if !ok || to.URL != s.rec.Library || signIn != s.rec.SignIn {
		return &SessionError{Kind: KindSignedOut}
	}
	limit, within := routeLimit, s.batch.limits.within
	if method == http.MethodPut {
		limit = chunkLimit
	}
	if within == nil {
		within = context.WithTimeout
	}
	ctx, cancel := within(ctx, limit)
	defer cancel()
	req, buffer, err := uploadRequest(ctx, to, method, path, body)
	if err != nil {
		return notUnderstood("the library's address")
	}
	defer buffer.takeBack()
	resp, err := s.by.RoundTrip(req) // which follows no redirect
	if err != nil {
		return &SessionError{Kind: KindNotReached, Cause: causeOf(err)}
	}
	defer resp.Body.Close()
	wait := retryAfter(resp.Header.Get("Retry-After"))
	if resp.Header.Get(versionHeader) == "" {
		return notTheirs(wait)
	}
	bound := int64(bodyLimit)
	switch {
	case resp.StatusCode != want || method == http.MethodPut:
	case method == http.MethodGet && path == "":
		bound = listBound
	default:
		bound += fileBound * int64(len(s.files))
	}
	in := json.NewDecoder(http.MaxBytesReader(nil, resp.Body, bound))
	if resp.StatusCode != want {
		var said struct {
			Error string `json:"error"`
		}
		_ = in.Decode(&said)
		if path != "" && resp.StatusCode == http.StatusNotFound && said.Error == wireNotFound {
			return errGone
		}
		return refusal(resp.StatusCode, said.Error, wait)
	}
	if read == nil {
		return nil
	}
	return unread(read(in))
}

// into reads an answer that is one value.
func into(v any) func(*json.Decoder) error {
	return func(in *json.Decoder) error { return in.Decode(v) }
}

// unread tells an answer that broke off, after which nobody knows what the
// library did, from one that came and is no answer to what was asked.
func unread(err error) error {
	var (
		long   *http.MaxBytesError
		syntax *json.SyntaxError
		form   *json.UnmarshalTypeError
	)
	switch {
	case err == nil:
		return nil
	case errors.As(err, &long):
		return notUnderstood("too long an answer")
	case errors.As(err, &form), errors.As(err, &syntax):
		return notUnderstood(causeForm)
	}
	return &SessionError{Kind: KindNotReached, Cause: causeOf(err)}
}
