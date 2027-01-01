package cloudcopy

import (
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestEveryCodeOfTheProtocolHasItsKind holds this bridge's list of the library's
// codes to PROTOCOL.md's table of errors, both ways: a code that is missing here
// would be told as an unknown one, and one that is missing there is nobody's.
func TestEveryCodeOfTheProtocolHasItsKind(t *testing.T) {
	doc, err := os.ReadFile("../../PROTOCOL.md")
	if err != nil {
		t.Fatal(err)
	}
	named, uploads := map[string]bool{}, 0
	for _, row := range regexp.MustCompile("(?m)^\\|\\s*\\d{3} \\| `([a-z_]+)`\\s*\\|(.*)$").FindAllStringSubmatch(string(doc), -1) {
		code, when := row[1], row[2]
		named[code] = true
		if !strings.Contains(when, "/v1/uploads") && !strings.Contains(when, "upload session") {
			continue
		}
		uploads++
		if _, ok := kinds[code]; !ok {
			t.Errorf("the library can answer %q, which this bridge does not know", code)
		}
	}
	if uploads < 18 {
		t.Errorf("only %d rows of the table are about uploads: is it still read right?", uploads)
	}
	for code := range kinds {
		if !named[code] {
			t.Errorf("no row of PROTOCOL.md's table has %q", code)
		}
	}
}

// TestTheTransportOfASession: production trusts the system's certificates alone,
// keeps its connection, and finds a dead line without counting single bytes.
func TestTheTransportOfASession(t *testing.T) {
	by := dialing(t.Context(), Batch{}.limits)
	defer by.CloseIdleConnections()
	if by.TLSClientConfig != nil || by.DisableKeepAlives || !by.ForceAttemptHTTP2 || by.TLSHandshakeTimeout != 10*time.Second {
		t.Errorf("the transport is %+v", by)
	}
	if h := by.HTTP2; h == nil || h.SendPingTimeout != 30*time.Second || h.PingTimeout != 15*time.Second || h.WriteByteTimeout != time.Minute {
		t.Errorf("under HTTP/2 a dead line is looked for by %+v", h)
	}
}

// stand answers every request at once, with an answer that has no end. The
// request's own body it keeps and does not read, as a transport may.
type stand struct {
	status int
	body   io.Reader // the last request's
	read   int       // how much of the last answer
	closed bool      // that answer
}

func (s *stand) RoundTrip(r *http.Request) (*http.Response, error) {
	s.body, s.read, s.closed = r.Body, 0, false
	return &http.Response{StatusCode: s.status, Header: http.Header{versionHeader: {"1"}}, Body: s}, nil
}

func (s *stand) Read(p []byte) (int, error) {
	const start = `{"error":"a`
	for i := range p {
		p[i] = start[min(s.read, len(start)-1)]
		s.read++
	}
	return len(p), nil
}

func (s *stand) Close() error { s.closed = true; return nil }

// asking is a session of so many files whose requests go by a transport of the
// test's.
func asking(by *http.Transport, files int) *session {
	const library = "https://library.example"
	return &session{by: by, files: make([]source, files), rec: SessionRecord{Library: library}, batch: Batch{
		Library: func() (Library, string, bool) { return Library{URL: library, Token: NewSecret("token")}, "", true },
	}}
}

// standing is asking with every answer from s.
func standing(s *stand, files int) *session {
	by := &http.Transport{TLSNextProto: map[string]func(string, *tls.Conn) http.RoundTripper{}}
	by.RegisterProtocol("https", s)
	return asking(by, files)
}

// TestARequestThatIsOverReadsNothingMore: by then the session's one buffer is
// the next chunk's, and what the transport still sends would be part of that.
// It gets an error and no end, which would pass for a whole body.
func TestARequestThatIsOverReadsNothingMore(t *testing.T) {
	library := &stand{status: http.StatusOK}
	if err := standing(library, 1).ask(t.Context(), http.MethodPut, "", []byte("a chunk"), http.StatusOK, nil); err != nil {
		t.Fatal(err)
	}
	if n, err := library.body.Read(make([]byte, 7)); n != 0 || err == nil || err == io.EOF {
		t.Errorf("a late read gets %d bytes and %v", n, err)
	}
	if !library.closed {
		t.Error("the answer is still open")
	}
}

// TestEachAnswerHasItsBound: 64 KiB for a refusal and for what is said of one
// chunk, and 8 KiB more for each file where an answer is about all of them. The
// list of the sessions has a bound of its own (TestALongListIsRead).
func TestEachAnswerHasItsBound(t *testing.T) {
	const kib = 1 << 10
	for _, c := range []struct {
		method, path  string
		status, bound int
	}{
		{http.MethodPost, "", http.StatusServiceUnavailable, 64 * kib},
		{http.MethodGet, "", http.StatusServiceUnavailable, 64 * kib},
		{http.MethodPut, "/s/files/f?offset=0", http.StatusOK, 64 * kib},
		{http.MethodPost, "", http.StatusOK, 864 * kib},
		{http.MethodGet, "/s", http.StatusOK, 864 * kib},
		{http.MethodPost, "/s/commit", http.StatusOK, 864 * kib},
	} {
		library := &stand{status: c.status}
		var got struct{ Error string }
		err := standing(library, 100).ask(t.Context(), c.method, c.path, nil, http.StatusOK, into(&got))
		if err == nil || library.read != c.bound+1 || !library.closed {
			t.Errorf("of a %s %s answered %d the bridge read %d bytes, want %d and one more: %v",
				c.method, c.path, c.status, library.read, c.bound, err)
		}
	}
}

// TestEveryRequestHasItsLimit looks at each request where the transport first
// does and reads how long it may take: ten minutes for a chunk, since 4 MiB at 8
// KiB a second are 512 seconds, and fifteen for every other one, which is the
// time PROTOCOL.md gives its routes.
func TestEveryRequestHasItsLimit(t *testing.T) {
	s := asking(dialing(t.Context(), limits{}), 1)
	for method, want := range map[string]time.Duration{
		http.MethodPost: 15 * time.Minute, http.MethodGet: 15 * time.Minute, http.MethodDelete: 15 * time.Minute,
		http.MethodPut: 10 * time.Minute,
	} {
		var may time.Duration
		s.by.Proxy = func(r *http.Request) (*url.URL, error) {
			until, _ := r.Context().Deadline()
			may = time.Until(until)
			return nil, errors.New("this is as far as it goes")
		}
		if err := s.ask(t.Context(), method, "", nil, http.StatusOK, nil); about(err).Kind != KindNotReached {
			t.Errorf("a %s ended with %v", method, err)
		}
		if may > want || may < want-time.Minute {
			t.Errorf("a %s may take %s, want %s", method, may, want)
		}
	}
}
