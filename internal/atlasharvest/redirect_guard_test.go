package atlasharvest

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// authRecorder is an httptest server that records the path and the
// Authorization header of every request it serves, and answers answer.
type authRecorder struct {
	*httptest.Server
	mu   sync.Mutex
	seen []string
}

func newAuthRecorder(t *testing.T, tls bool, answer http.HandlerFunc) *authRecorder {
	t.Helper()
	r := &authRecorder{}
	h := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		r.seen = append(r.seen, req.URL.Path+" "+req.Header.Get("Authorization"))
		r.mu.Unlock()
		answer(w, req)
	})
	if tls {
		r.Server = httptest.NewTLSServer(h)
	} else {
		r.Server = httptest.NewServer(h)
	}
	t.Cleanup(r.Close)
	return r
}

// requests returns "path authorization" for every request served so far.
func (r *authRecorder) requests() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.seen...)
}

// harvestToken is the bearer token the clients of these tests hold.
const harvestToken = "test-token"

// harvestRequests are the client's six requests, each made as its leg makes
// it. A recording's is made here by itself: its leg logs a failed answer and
// goes on, so it hands no error back.
var harvestRequests = []struct {
	name, path string
	run        func(ctx context.Context, c *Client, st State) error
}{
	{"the submit", "/v1/atlas/harvest/submit", func(ctx context.Context, c *Client, st State) error {
		return c.submitAll(ctx, st)
	}},
	{"the results", "/v1/atlas/harvest/results", func(ctx context.Context, c *Client, _ State) error {
		return c.pollResults(ctx)
	}},
	{"the booklet check", "/v1/atlas/harvest/booklets/check", func(ctx context.Context, c *Client, st State) error {
		return c.checkBooklets(ctx, st)
	}},
	{"a booklet", "/v1/atlas/release/" + cancelRelease + "/booklet", func(ctx context.Context, c *Client, st State) error {
		return c.fetchBookletPDF(ctx, st, cancelRelease)
	}},
	{"a release's tracks", "/v1/atlas/release/" + cancelRelease + "/tracks", func(ctx context.Context, c *Client, st State) error {
		_, err := c.fetchReleaseTracks(ctx, st, cancelRelease)
		return err
	}},
	{"a recording", "/v1/atlas/recording/rec-1", func(ctx context.Context, c *Client, st State) error {
		var out recordingResponse
		return c.getJSONCapped(ctx, st, "/v1/atlas/recording/rec-1", &out, maxLyricsRecordingBytes, c.requestTimeout())
	}},
}

// everyLegDue returns a client over hc whose every leg has something to ask
// the Atlas at base: an artist to submit, a release to check for a booklet and
// to fetch one for, and two tracks without lyrics, one known by its release
// alone and one by its recording.
func everyLegDue(t *testing.T, base string, hc *http.Client) (*Client, *fakeBookletSink, *fakeBookletFiles) {
	t.Helper()
	state := mustOpenState(t, filepath.Join(t.TempDir(), "state.json"))
	if err := state.SetCredential(harvestToken, base, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	booklets, files := newFakeBookletSink(), newFakeBookletFiles()
	booklets.universe = []string{cancelRelease}
	booklets.toFetch = []BookletFetchItem{{ReleaseMBID: cancelRelease, Etag: "etag-1"}}
	return &Client{
		State: state, MBIDs: &fakeMBIDs{ids: []string{cancelArtistMBID}}, Sink: &fakeSink{},
		Booklets: booklets, BookletFiles: files,
		Lyrics: newFakeSink(
			LyricsCandidate{Path: "a/1.flac", Title: "One", AlbumMBID: cancelRelease, TrackNumber: 1},
			LyricsCandidate{Path: "a/2.flac", Title: "Two", TrackMBID: "rec-1"},
		),
		LyricsEnabled: func() bool { return true }, LyricsPacing: time.Nanosecond,
		HTTP: hc, RequestTimeout: 30 * time.Second, BulkTimeout: 30 * time.Second,
	}, booklets, files
}

// answerEmpty gives each request of the harvest the least its leg takes: a
// PDF's first line where a booklet is asked for, and an empty object for the
// others.
func answerEmpty(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/booklet") {
		_, _ = io.WriteString(w, "%PDF-1.4\n")
		return
	}
	_, _ = io.WriteString(w, "{}")
}

// redirectTo answers every request with a redirect to url. 307 keeps the
// method and the body, so a POST is followed as a POST.
func redirectTo(url string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, url, http.StatusTemporaryRedirect)
	}
}

// TestNoHarvestRequestCarriesItsTokenOntoACleartextHop: an Atlas on https
// answers each of the client's requests with a redirect to plain http. The
// request ends there. Nothing arrives at the plain server, and the error is
// the client's own refusal, which names neither server.
func TestNoHarvestRequestCarriesItsTokenOntoACleartextHop(t *testing.T) {
	for _, r := range harvestRequests {
		t.Run(r.name, func(t *testing.T) {
			plain := newAuthRecorder(t, false, answerEmpty)
			atlas := newAuthRecorder(t, true, redirectTo(plain.URL+"/moved"))
			c, _, _ := everyLegDue(t, atlas.URL, atlas.Client())

			err := r.run(context.Background(), c, c.State.Snapshot())

			if got := plain.requests(); len(got) != 0 {
				t.Errorf("the plain server saw %q, want nothing", got)
			}
			if got, want := atlas.requests(), r.path+" Bearer "+harvestToken; len(got) != 1 || got[0] != want {
				t.Errorf("the Atlas saw %q, want %q alone", got, want)
			}
			if !errors.Is(err, errLeftHTTPS) {
				t.Fatalf("the request answered %v, want the client's own refusal", err)
			}
			for _, srv := range []*authRecorder{atlas, plain} {
				if host := srv.Listener.Addr().String(); strings.Contains(err.Error(), host) {
					t.Errorf("the error names %s: %v", host, err)
				}
			}
		})
	}
}

// TestAHarvestRedirectThatStaysOnHTTPSIsFollowed: an Atlas may move a request
// on, to another path of its own or to another host. Each one is followed to
// its answer, with the token on the Atlas's own host and without it on
// another, which is net/http's rule.
func TestAHarvestRedirectThatStaysOnHTTPSIsFollowed(t *testing.T) {
	for _, to := range []struct {
		name, base, token string // base is "" for the Atlas's own
	}{
		{"the same host", "", "Bearer " + harvestToken},
		// A test server's client sends example.com to that server.
		{"another host", "https://example.com", ""},
	} {
		for _, r := range harvestRequests {
			t.Run(to.name+", "+r.name, func(t *testing.T) {
				atlas := newAuthRecorder(t, true, func(w http.ResponseWriter, r *http.Request) {
					if strings.HasPrefix(r.URL.Path, "/moved/") {
						answerEmpty(w, r)
						return
					}
					redirectTo(to.base+"/moved"+r.URL.Path)(w, r)
				})
				c, _, _ := everyLegDue(t, atlas.URL, atlas.Client())

				if err := r.run(context.Background(), c, c.State.Snapshot()); err != nil {
					t.Errorf("the request failed: %v", err)
				}
				got := atlas.requests()
				if len(got) != 2 || got[0] != r.path+" Bearer "+harvestToken || got[1] != "/moved"+r.path+" "+to.token {
					t.Errorf("the servers saw %q, want the request and then its move with the authorization %q", got, to.token)
				}
			})
		}
	}
}

// TestTheDefaultHarvestClientDropsTheTokenLeavingHTTPS asks the production
// client's own redirect policy, which the tests above do not reach (it would
// not trust a test server's certificate). A hop that is not https is refused,
// and has lost its token by then; one that stays on https keeps the token; and
// a chain ends with its tenth request.
func TestTheDefaultHarvestClientDropsTheTokenLeavingHTTPS(t *testing.T) {
	check := defaultHarvestHTTPClient.CheckRedirect
	if check == nil {
		t.Fatal("the default harvest client has no redirect policy of its own")
	}
	if defaultHarvestHTTPClient.Timeout != 0 {
		t.Fatalf("the default client has a Timeout (%v); it must stay 0", defaultHarvestHTTPClient.Timeout)
	}
	request := func(url string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, url, nil)
		r.Header.Set("Authorization", "Bearer "+harvestToken)
		return r
	}
	first := request("https://atlas.example/v1/atlas/harvest/results")
	for _, tc := range []struct {
		name, hop string
		via       int
		refusal   string
		keep      bool
	}{
		{"away from https", "http://atlas.example/moved", 1, errLeftHTTPS.Error(), false},
		{"on https", "https://atlas.example/moved", 1, "", true},
		{"the tenth request", "https://atlas.example/moved", 9, "", true},
		{"the eleventh request", "https://atlas.example/moved", 10, "stopped after 10 redirects", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var via []*http.Request
			for range tc.via {
				via = append(via, first)
			}
			hop := request(tc.hop)
			refusal := ""
			if err := check(hop, via); err != nil {
				refusal = err.Error()
			}
			if refusal != tc.refusal {
				t.Errorf("the policy answered %q, want %q", refusal, tc.refusal)
			}
			if got := hop.Header.Get("Authorization") != ""; got != tc.keep {
				t.Errorf("Authorization kept = %v, want %v", got, tc.keep)
			}
		})
	}
}
