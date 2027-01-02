package atlasharvest

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// trustingClient returns a client that takes the certificate every httptest
// server on https presents.
func trustingClient(t *testing.T) *http.Client {
	t.Helper()
	return newAuthRecorder(t, true, answerEmpty).Client()
}

// askResults makes the results request by itself, of an Atlas at base. The
// credential's store takes no base on plain http, so a chain that begins on
// one starts here.
func askResults(hc *http.Client, base string) error {
	var out resultsResponse
	return (&Client{HTTP: hc}).getJSONCapped(context.Background(), State{Token: harvestToken, AtlasBaseURL: base},
		"/v1/atlas/harvest/results", &out, resultsDecodeMaxBytes, 30*time.Second)
}

// redirectChain starts one server for each element of onHTTPS, each answering
// with a redirect to the next and the last with an empty answer.
func redirectChain(t *testing.T, onHTTPS ...bool) []*authRecorder {
	t.Helper()
	chain := make([]*authRecorder, len(onHTTPS))
	answer := http.HandlerFunc(answerEmpty)
	for i := len(chain) - 1; i >= 0; i-- {
		chain[i] = newAuthRecorder(t, onHTTPS[i], answer)
		answer = redirectTo(chain[i].URL + "/hop/" + strconv.Itoa(i))
	}
	return chain
}

// arrivals returns how many requests each server of a chain saw.
func arrivals(chain []*authRecorder) []int {
	var n []int
	for _, srv := range chain {
		n = append(n, len(srv.requests()))
	}
	return n
}

// TestTheFirstRequestOfAChainSaysWhetherItMayLeaveHTTPS follows chains of
// servers, some on https and some on plain http. A chain that began on https
// ends before its first plain hop, however late that comes. One that began on
// plain http, which only a test does, is followed to its end, over a plain hop
// that comes after an https one too. The client that was handed in gets no
// policy written into it.
func TestTheFirstRequestOfAChainSaysWhetherItMayLeaveHTTPS(t *testing.T) {
	const tls, plain = true, false
	for _, tc := range []struct {
		name    string
		chain   []bool
		arrived []int
		want    error
	}{
		{"https to plain", []bool{tls, plain}, []int{1, 0}, errLeftHTTPS},
		{"https to https to plain", []bool{tls, tls, plain}, []int{1, 1, 0}, errLeftHTTPS},
		{"https to https to https", []bool{tls, tls, tls}, []int{1, 1, 1}, nil},
		{"plain to plain", []bool{plain, plain}, []int{1, 1}, nil},
		{"plain to https", []bool{plain, tls}, []int{1, 1}, nil},
		{"plain to https to plain", []bool{plain, tls, plain}, []int{1, 1, 1}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hc := trustingClient(t)
			servers := redirectChain(t, tc.chain...)

			if err := askResults(hc, servers[0].URL); !errors.Is(err, tc.want) {
				t.Errorf("the chain answered %v, want %v", err, tc.want)
			}
			if got := arrivals(servers); !slices.Equal(got, tc.arrived) {
				t.Errorf("the servers saw %v requests, want %v", got, tc.arrived)
			}
			if hc.CheckRedirect != nil {
				t.Error("a redirect policy was written into the client the caller handed in")
			}
		})
	}
}

// TestATickRedirectedOffHTTPSFailsLikeAnyOther runs whole ticks against an
// Atlas that answers everything with a redirect to plain http. Each of the six
// requests is made and ends there. Each failure is logged as its leg logs any
// failure, in the refusal's own words, and no line names either server.
// Nothing counts as done, so the next tick asks again, but for the release's
// tracks, which wait out the pause every failed answer gives them.
func TestATickRedirectedOffHTTPSFailsLikeAnyOther(t *testing.T) {
	plain := newAuthRecorder(t, false, answerEmpty)
	atlas := newAuthRecorder(t, true, redirectTo(plain.URL+"/moved"))
	c, booklets, files := everyLegDue(t, atlas.URL, atlas.Client())
	rec := loggingtest.Record(t)

	c.tick(context.Background())

	var all, again []string
	for _, r := range harvestRequests {
		asked := r.path + " Bearer " + harvestToken
		all = append(all, asked)
		if !strings.HasSuffix(r.path, "/tracks") {
			again = append(again, asked)
		}
	}
	if got := atlas.requests(); !slices.Equal(got, all) {
		t.Fatalf("the tick asked %q, want %q", got, all)
	}
	for msg, want := range map[string]int{
		msgTickError:                         3, // the submit, the results, the booklet check
		"atlasharvest.booklet_fetch_failed":  1,
		"atlaslyrics.release_skipped":        1,
		"atlaslyrics.recording_fetch_failed": 1,
	} {
		if got := rec.Lines(msg); len(got) != want {
			t.Errorf("%q was logged %d times, want %d:\n%s", msg, len(got), want, strings.Join(got, "\n"))
		}
	}
	if got := rec.Carrying(errLeftHTTPS.Error()); len(got) != len(all) {
		t.Errorf("%d lines give the refusal, want one for each of the %d requests:\n%s", len(got), len(all), strings.Join(got, "\n"))
	}
	if got := rec.Carrying(atlas.Listener.Addr().String(), plain.Listener.Addr().String()); len(got) != 0 {
		t.Errorf("a log line names a server:\n%s", strings.Join(got, "\n"))
	}

	st := c.State.Snapshot()
	if st.Token != harvestToken || !st.LastSubmitAt.IsZero() || !st.LastBookletCheckAt.IsZero() {
		t.Errorf("after the tick the state is token %q, last submit %v, last booklet check %v, want the token kept and neither stamped",
			st.Token, st.LastSubmitAt, st.LastBookletCheckAt)
	}
	if !slices.Equal(booklets.failed, []string{cancelRelease}) || len(booklets.fetched) != 0 || len(files.files) != 0 {
		t.Errorf("the booklet: failed %q, fetched %q, %d stored, want one failed fetch and nothing else",
			booklets.failed, booklets.fetched, len(files.files))
	}
	if got := c.Lyrics.(*fakeLyricsSink).order; len(got) != 0 {
		t.Errorf("the lyrics store was written: %q, want nothing for a request that got no answer", got)
	}

	c.tick(context.Background())

	if got := atlas.requests()[len(all):]; !slices.Equal(got, again) {
		t.Errorf("the next tick asked %q, want %q", got, again)
	}
	if got := plain.requests(); len(got) != 0 {
		t.Errorf("the plain server saw %q, want nothing", got)
	}
}

// TestAHarvestChainEndsWithItsTenthRequest holds the client to the limit
// net/http puts on a client without a policy, ten requests in all. A caller's
// policy that takes every hop does not lift it.
func TestAHarvestChainEndsWithItsTenthRequest(t *testing.T) {
	takeAll := func(*http.Request, []*http.Request) error { return nil }
	for _, tc := range []struct {
		name      string
		redirects int32
		policy    func(*http.Request, []*http.Request) error
		stopped   bool
	}{
		{"nine redirects", 9, nil, false},
		{"nine redirects, a policy that takes every hop", 9, takeAll, false},
		{"eleven redirects", 11, nil, true},
		{"eleven redirects, a policy that takes every hop", 11, takeAll, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var served atomic.Int32
			atlas := newAuthRecorder(t, true, func(w http.ResponseWriter, r *http.Request) {
				n := served.Add(1)
				if n > tc.redirects {
					answerEmpty(w, r)
					return
				}
				redirectTo("/hop/"+strconv.Itoa(int(n)))(w, r)
			})
			hc := atlas.Client()
			hc.CheckRedirect = tc.policy

			err := askResults(hc, atlas.URL)

			if got := len(atlas.requests()); got != 10 {
				t.Errorf("%d requests arrived, want 10", got)
			}
			var wrapped *url.Error
			stopped := errors.As(err, &wrapped) && wrapped.Err.Error() == "stopped after 10 redirects"
			if stopped != tc.stopped || (err != nil) != tc.stopped {
				t.Errorf("the chain answered %v, want it stopped = %v, by net/http's words in net/http's error", err, tc.stopped)
			}
		})
	}
}

// TestACallersRedirectPolicyIsAskedAfterTheHarvestsOwn hands the client an
// http.Client with a redirect policy. A hop the harvest takes is that policy's
// to decide, as before; one that leaves https is refused before it is asked.
// The caller's client stays as it was: asked about a plain hop itself, its
// policy gives its own answer, and the hop keeps its token.
func TestACallersRedirectPolicyIsAskedAfterTheHarvestsOwn(t *testing.T) {
	declined := errors.New("declined by the caller's policy")
	for _, tc := range []struct {
		name    string
		onHTTPS bool  // the second server's
		answer  error // the caller's
		asked   int
		arrived []int
		want    error
	}{
		{"a hop on https it takes", true, nil, 1, []int{1, 1}, nil},
		{"a hop on https it declines", true, declined, 1, []int{1, 0}, declined},
		{"a hop away from https it would take", false, nil, 0, []int{1, 0}, errLeftHTTPS},
	} {
		t.Run(tc.name, func(t *testing.T) {
			servers := redirectChain(t, true, tc.onHTTPS)
			asked := 0
			hc := trustingClient(t)
			hc.CheckRedirect = func(*http.Request, []*http.Request) error {
				asked++
				return tc.answer
			}

			if err := askResults(hc, servers[0].URL); !errors.Is(err, tc.want) {
				t.Errorf("the request answered %v, want %v", err, tc.want)
			}
			if asked != tc.asked {
				t.Errorf("the caller's policy was asked %d times, want %d", asked, tc.asked)
			}
			if got := arrivals(servers); !slices.Equal(got, tc.arrived) {
				t.Errorf("the servers saw %v requests, want %v", got, tc.arrived)
			}

			first := httptest.NewRequest(http.MethodGet, "https://atlas.example/", nil)
			hop := httptest.NewRequest(http.MethodGet, "http://atlas.example/moved", nil)
			hop.Header.Set("Authorization", "Bearer "+harvestToken)
			if err := hc.CheckRedirect(hop, []*http.Request{first}); err != tc.answer || hop.Header.Get("Authorization") == "" {
				t.Errorf("the caller's own client answers a plain hop with %v and the authorization %q, want %v and the token kept",
					err, hop.Header.Get("Authorization"), tc.answer)
			}
		})
	}
}

// TestTheOtherFailuresOfAHarvestRequestStayAsTheyWere: only the refusal comes
// back without net/http's wrapping. A request of a loop that has been stopped
// and one that finds no server answer as they always did: the JSON requests
// with the stop itself, a booklet with net/http's error around it, and every
// request with that error around a transport's.
func TestTheOtherFailuresOfAHarvestRequestStayAsTheyWere(t *testing.T) {
	refused := &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	nowhere := &http.Client{Transport: harvestRoundTrip(func(*http.Request) (*http.Response, error) {
		return nil, refused
	})}
	for _, r := range harvestRequests {
		t.Run("stopped before "+r.name, func(t *testing.T) {
			servers := redirectChain(t, true, false)
			c, _, _ := everyLegDue(t, servers[0].URL, trustingClient(t))
			ctx, cancel := context.WithCancel(context.Background())
			cancel()

			err := r.run(ctx, c, c.State.Snapshot())

			var wrapped *url.Error
			if errors.As(err, &wrapped) {
				err = wrapped.Err
			}
			if isBooklet := strings.HasSuffix(r.path, "/booklet"); err != context.Canceled || (wrapped != nil) != isBooklet {
				t.Errorf("the request answered %v, in net/http's error = %v, want the cancellation, in it = %v", err, wrapped != nil, isBooklet)
			}
			if got := arrivals(servers); !slices.Equal(got, []int{0, 0}) {
				t.Errorf("the servers saw %v requests, want none", got)
			}
		})

		t.Run("no server for "+r.name, func(t *testing.T) {
			c, _, _ := everyLegDue(t, "https://atlas.test", nowhere)

			err := r.run(context.Background(), c, c.State.Snapshot())

			var wrapped *url.Error
			if !errors.As(err, &wrapped) || wrapped.Err != error(refused) || !strings.HasPrefix(wrapped.URL, "https://atlas.test"+r.path) {
				t.Errorf("the request answered %v, want net/http's error, which names the address that was asked", err)
			}
		})
	}
}

// TestARefusedRedirectAfterAShutdownIsTheShutdown stops the loop as the
// redirect away from https is answered. Each JSON request then ends in the
// stop, and a booklet's in silence with its attempt still handed to the store,
// as for any request a shutdown ends.
func TestARefusedRedirectAfterAShutdownIsTheShutdown(t *testing.T) {
	due := func(t *testing.T) (context.Context, *Client, *fakeBookletSink) {
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		c, booklets, _ := everyLegDue(t, "https://atlas.test", &http.Client{
			Transport: harvestRoundTrip(func(r *http.Request) (*http.Response, error) {
				if r.URL.Scheme != "https" {
					t.Errorf("a request went to %s", r.URL)
				}
				cancel()
				return &http.Response{StatusCode: http.StatusTemporaryRedirect, Request: r,
					Header: http.Header{"Location": {"http://atlas.test/moved"}}, Body: io.NopCloser(strings.NewReader(""))}, nil
			}),
		})
		return ctx, c, booklets
	}
	for _, r := range harvestRequests {
		if strings.HasSuffix(r.path, "/booklet") {
			continue
		}
		t.Run(r.name, func(t *testing.T) {
			ctx, c, _ := due(t)
			if err := r.run(ctx, c, c.State.Snapshot()); err != context.Canceled {
				t.Errorf("the request answered %v, want the stop alone", err)
			}
		})
	}
	t.Run("a booklet", func(t *testing.T) {
		ctx, c, booklets := due(t)
		rec := loggingtest.Record(t)
		landed, err := c.fetchOneBooklet(ctx, c.State.Snapshot(), cancelRelease, map[string]struct{}{})
		if landed || err != nil || !slices.Equal(booklets.failed, []string{cancelRelease}) {
			t.Errorf("the fetch answered (%v, %v) and recorded the failures %q, want (false, nil) and one", landed, err, booklets.failed)
		}
		if got := rec.All(); len(got) != 0 {
			t.Errorf("logged during a shutdown:\n%s", strings.Join(got, "\n"))
		}
	})
}
