//go:build linux

package directmedia

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/directmedia/directmediatest"
	"github.com/acoseac/1-bit-bridge/internal/fsutil/fsutiltest"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// The signer's transport over a real Unix socket and the kernel's peer
// credentials, against the fake signer.

// requireFailure fails the test unless err is the transport's f, and says
// no more than f.
func requireFailure(t *testing.T, err error, f Failure) {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) || e.Failure != f {
		t.Fatalf("the answer is %v, want the transport's %s", err, f)
	}
	if e.Error() != "signer: "+string(f) {
		t.Errorf("the failure says %q, more than its outcome", e.Error())
	}
}

// signerFor is a transport to the fake s, as the signer's own UID.
func signerFor(s *directmediatest.Signer) *Signer {
	return &Signer{Socket: s.Socket, UID: os.Getuid()}
}

// TestTheSignerTransportSendsOneRequestOnAConnectionOfItsOwn: a request is
// HTTP/1.1 on a connection of its own, its body and its headers byte for
// byte as the caller gave them, and the fake records them as they came.
func TestTheSignerTransportSendsOneRequestOnAConnectionOfItsOwn(t *testing.T) {
	fake := directmediatest.Start(t, directmediatest.Answer{Status: 200, Body: `{"delivery":"bridge","reason":"publication_pending"}`})
	sig := signerFor(fake)
	body := []byte(`{"path":"A/50%25 off\\live.flac","variant":null,"stat":{"size":1,"mtimeNs":2}}`)
	for i := 0; i < 2; i++ {
		a, err := sig.Do(context.Background(), http.MethodPost, "/v1/mint", body, http.Header{"X-Request-ID": {"req-1"}})
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		if a.Status != 200 || string(a.Body) != `{"delivery":"bridge","reason":"publication_pending"}` || a.Envelope != nil {
			t.Errorf("request %d: the answer is %d %q", i, a.Status, a.Body)
		}
	}
	reqs := fake.Requests()
	if len(reqs) != 2 {
		t.Fatalf("the fake saw %d requests, want 2, one a connection", len(reqs))
	}
	for _, r := range reqs {
		text := string(r)
		for _, want := range []string{"POST /v1/mint HTTP/1.1\r\n", "\r\nHost: signer\r\n", "\r\nContent-Type: application/json\r\n",
			"\r\nX-Request-ID: req-1\r\n", "\r\nConnection: close\r\n"} {
			if !strings.Contains(text, want) && !strings.HasPrefix(text, want) {
				t.Errorf("the request lacks %q:\n%s", want, text)
			}
		}
		if !bytes.HasSuffix(r, append([]byte("\r\n\r\n"), body...)) {
			t.Errorf("the request's body is not the caller's byte for byte:\n%s", text)
		}
	}
}

// TestEachSignerFailureIsItsClosedOutcome: the socket missing, refused,
// closed unread, past the exchange's bound or held by a peer of another
// UID, an answer past its bound and one that is no HTTP each answer the
// transport's own outcome, which names nothing but itself.
func TestEachSignerFailureIsItsClosedOutcome(t *testing.T) {
	t.Run("no socket configured", func(t *testing.T) {
		_, err := (&Signer{}).Do(context.Background(), http.MethodGet, "/v1/health", nil, nil)
		requireFailure(t, err, FailCannotRun)
	})
	t.Run("the socket missing", func(t *testing.T) {
		// By its basename from its directory, as the fake binds its own, so
		// a deep checkout stays inside sun_path.
		t.Chdir(t.TempDir())
		_, err := (&Signer{Socket: "none.sock", UID: os.Getuid()}).
			Do(context.Background(), http.MethodGet, "/v1/health", nil, nil)
		requireFailure(t, err, FailMissing)
	})
	t.Run("refused", func(t *testing.T) {
		fsutiltest.BindSocket(t, filepath.Join(t.TempDir(), "r.sock"))
		_, err := (&Signer{Socket: "r.sock", UID: os.Getuid()}).Do(context.Background(), http.MethodGet, "/v1/health", nil, nil)
		requireFailure(t, err, FailRefused)
	})
	t.Run("closed unread", func(t *testing.T) {
		fake := directmediatest.Start(t, directmediatest.Answer{CloseUnread: true})
		_, err := signerFor(fake).Do(context.Background(), http.MethodPost, "/v1/mint", []byte(`{}`), nil)
		requireFailure(t, err, FailClosedUnread)
		if n := len(fake.Requests()); n != 0 {
			t.Errorf("the fake read %d requests it closed unread", n)
		}
	})
	t.Run("past the exchange's bound", func(t *testing.T) {
		hold := make(chan struct{})
		t.Cleanup(func() { close(hold) })
		fake := directmediatest.Start(t, directmediatest.Answer{Status: 200, Hold: hold})
		sig := signerFor(fake)
		sig.ExchangeTimeout = 100 * time.Millisecond
		_, err := sig.Do(context.Background(), http.MethodPost, "/v1/mint", []byte(`{}`), nil)
		requireFailure(t, err, FailDeadline)
	})
	t.Run("a peer of another UID", func(t *testing.T) {
		fake := directmediatest.Start(t, directmediatest.Answer{Status: 200, Body: `{}`})
		rec := loggingtest.Record(t)
		sig := &Signer{Socket: fake.Socket, UID: os.Getuid() + 1}
		for i := 0; i < 2; i++ {
			_, err := sig.Do(context.Background(), http.MethodPost, "/v1/mint", []byte(`{}`), nil)
			requireFailure(t, err, FailPeer)
		}
		if n := len(fake.Requests()); n != 0 {
			t.Errorf("%d requests reached a peer of another UID", n)
		}
		if lines := rec.Lines("the signer's socket is held by a process of another UID than signerUID; nothing is sent to it"); len(lines) != 1 {
			t.Errorf("the refusal was said %d times, want once for the UID", len(lines))
		}
	})
	t.Run("an answer past its bound", func(t *testing.T) {
		fake := directmediatest.Start(t, directmediatest.Answer{Status: 200, Body: strings.Repeat("x", MaxAnswerBytes+1)})
		_, err := signerFor(fake).Do(context.Background(), http.MethodPost, "/v1/mint", []byte(`{}`), nil)
		requireFailure(t, err, FailTooLarge)
	})
	t.Run("an answer that is no HTTP", func(t *testing.T) {
		fake := directmediatest.Start(t, directmediatest.Answer{Raw: []byte("SIGNER/9 OK\r\n\r\n")})
		_, err := signerFor(fake).Do(context.Background(), http.MethodPost, "/v1/mint", []byte(`{}`), nil)
		requireFailure(t, err, FailMalformed)
	})
}

// TestACallerGoneIsItsOwnError: a request whose caller went away answers the
// caller's own context error, never one of the transport's, so a route
// answers 499.
func TestACallerGoneIsItsOwnError(t *testing.T) {
	fake := directmediatest.Start(t, directmediatest.Answer{Status: 200, Body: `{}`})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := signerFor(fake).Do(ctx, http.MethodPost, "/v1/mint", []byte(`{}`), nil)
	var e *Error
	if !errors.Is(err, context.Canceled) || errors.As(err, &e) {
		t.Errorf("a gone caller's request answers %v, want its context.Canceled", err)
	}
}

// TestASignerAnswerIsHandedOnUnchanged: the status, the vocabulary's
// headers and the envelope reach the caller as sent: a 403 library_held with
// its scope, a 429 with its Retry-After, and a 503 whose body is no envelope.
func TestASignerAnswerIsHandedOnUnchanged(t *testing.T) {
	held := directmediatest.Answer{
		Status: 403, Body: `{"error":"library_held","message":"This library is held."}`,
		Header: http.Header{"X-Onebit-Error-Code": {"library_held"}, "X-Onebit-Error-Scope": {"library"}},
	}
	limited := directmediatest.Answer{Status: 429, Body: `{"error":"rate_limited","message":"Slow down."}`,
		Header: http.Header{"X-Onebit-Error-Code": {"rate_limited"}, "Retry-After": {"30"}}}
	plain := directmediatest.Answer{Status: 503, Body: "upstream down"}
	fake := directmediatest.Start(t, held, limited, plain)
	sig := signerFor(fake)
	do := func() *Answer {
		t.Helper()
		a, err := sig.Do(context.Background(), http.MethodPost, "/v1/mint", []byte(`{}`), nil)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	if a := do(); a.Status != 403 || a.Code != "library_held" || a.Scope != "library" || a.Envelope == nil ||
		*a.Envelope != (Envelope{Error: "library_held", Message: "This library is held."}) {
		t.Errorf("the hold's 403 reaches the caller as %+v (%+v)", a, a.Envelope)
	}
	if a := do(); a.Status != 429 || a.Code != "rate_limited" || a.RetryAfter != "30" || a.Envelope == nil || a.Envelope.Error != "rate_limited" {
		t.Errorf("the 429 reaches the caller as %+v", a)
	}
	if a := do(); a.Status != 503 || a.Envelope != nil || string(a.Body) != "upstream down" {
		t.Errorf("the plain 503 reaches the caller as %+v", a)
	}
}

// TestTheSignersHealthDecodes: GET /v1/health answers nil for 200 with
// {"status":"ok"}, and unhealthy for any other status or body.
func TestTheSignersHealthDecodes(t *testing.T) {
	fake := directmediatest.Start(t,
		directmediatest.Answer{Status: 200, Body: `{"status":"ok","since":"x"}`},
		directmediatest.Answer{Status: 200, Body: `{"status":"draining"}`},
		directmediatest.Answer{Status: 503, Body: `{"error":"media_unavailable","message":"x"}`},
	)
	sig := signerFor(fake)
	if err := sig.Health(context.Background()); err != nil {
		t.Errorf("a healthy signer answers %v", err)
	}
	for _, status := range []int{200, 503} {
		err := sig.Health(context.Background())
		var e *Error
		if !errors.As(err, &e) || e.Failure != FailUnhealthy || e.Status != status {
			t.Errorf("an unhealthy %d answers %v", status, err)
		}
	}
	if reqs := fake.Requests(); len(reqs) != 3 || !bytes.HasPrefix(reqs[0], []byte("GET /v1/health HTTP/1.1\r\n")) {
		t.Errorf("the health requests were %q", reqs)
	}
}
