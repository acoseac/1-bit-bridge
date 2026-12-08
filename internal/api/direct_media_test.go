package api

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/directmedia/directmediafake"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// The API's byte routes with direct media on (backlog B1004 PR 3b),
// through Server.Handler(), the chain production runs, over a stand-in for
// the state reader on the wall clock, which a real transport's deadline
// is set on, moved ahead of it by the test; no sleeps.

// dmFixture is a bridge with direct media on over two roots, R2 the media
// host's mount and Other outside it, a rendition of a small original, and
// tracks routed to an upstream server.
type dmFixture struct {
	t        *testing.T
	dir      string
	r2       string
	facts    *directmediafake.Facts
	learned  *directmedia.Learned
	counters *directmedia.Counters
	srv      *Server
	hs       *httptest.Server
	token    string
	ended    sync.Map     // a request's dmRequestID → its handler's end
	sent     atomic.Int64 // the requests fx.do has sent
	unseen   atomic.Int64 // the requests fx.do sent whose handler's end it did not see
}

// dmRequestID names each request fx.do sends to endsEachRequest.
const dmRequestID = "X-Dm-Test-Request"

const (
	dmBig      = "R2/Artist/Album/01.flac"
	dmSmall    = "R2/Artist/Album/small.flac"
	dmOutside  = "Other/x.flac"
	dmVariant  = "optimized-v2-44100-16"
	dmBigSize  = 4 << 20
	dmSmallLen = 8 << 10
)

// dmSnapshot is the base state: a direct_enabled tenant, its policy current
// at version 42 with a cutoff in force at app version 2.4, and its library
// hold active at epoch 7, all confirmed at now.
func dmSnapshot(now time.Time) *directmedia.Snapshot {
	p := directmediafake.Policy(now, 42)
	p.LegacyCutoff = &directmedia.Cutoff{Since: now.Add(-24 * time.Hour), MinClientVersion: "2.4"}
	return directmediafake.Migrated(now, p, directmediafake.Active(now, 7))
}

// newDMFixture is the fixture, its transports' deadlines deadline's (nil
// for the response's own, at the wall times the stand-in's clock stands
// for).
func newDMFixture(t *testing.T, deadline func(http.ResponseWriter) directmedia.WriteDeadline) *dmFixture {
	t.Helper()
	return newDMFixtureWith(t, deadline, nil)
}

// newDMFixtureWith is newDMFixture whose server is built from a config set
// changes, its library roots already in it (R2 first): serve's boot snapshot,
// which the direct-media settings are read from.
func newDMFixtureWith(t *testing.T, deadline func(http.ResponseWriter) directmedia.WriteDeadline, set func(cfg *config.Config)) *dmFixture {
	t.Helper()
	dir := t.TempDir()
	r2, other := filepath.Join(dir, "R2"), filepath.Join(dir, "Other")
	album := filepath.Join(r2, "Artist", "Album")
	for _, d := range []string{album, other} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeGoldenFile(t, filepath.Join(album, "01.flac"), goldenBytes(dmBigSize, 5))
	small := goldenBytes(dmSmallLen, 9)
	writeGoldenFile(t, filepath.Join(album, "small.flac"), small)
	writeGoldenFile(t, filepath.Join(other, "x.flac"), goldenBytes(1024, 13))
	sidecar := filepath.Join(dir, "variants", "small.flac")
	if err := os.MkdirAll(filepath.Dir(sidecar), 0o755); err != nil {
		t.Fatal(err)
	}
	writeGoldenFile(t, sidecar, goldenBytes(512, 3))
	variants := newStubVariantStore()
	variants.records[dmSmall+"|"+dmVariant] = &VariantRecord{SourcePath: dmSmall, VariantID: dmVariant, SidecarPath: sidecar,
		SourceMTimeNS: goldenModTime.UnixNano(), SourceSize: dmSmallLen, SizeBytes: 512}
	upstream := httptest.NewServer(http.HandlerFunc(goldenUpstream))
	t.Cleanup(upstream.Close)
	u, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	routing := &stubRoutingLookup{m: map[string]*manifest.UPnPRouting{}}
	for _, name := range []string{"ok", "refused", "nonauthoritative"} {
		p := "Upstream/" + name + ".flac"
		routing.m[p] = &manifest.UPnPRouting{SourcePath: p, ServerUDN: "uuid:dm", ObjectID: name,
			ResURL: "http://stored-host:8200/MediaItems/" + name + ".flac"}
	}
	store, err := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := store.Mint("dm-client")
	if err != nil {
		t.Fatal(err)
	}
	fx := &dmFixture{t: t, dir: dir, r2: r2, facts: directmediafake.NewWallFacts(dmSnapshot(time.Now())), token: token}
	fx.learned = directmedia.NewLearned(fx.facts.Now)
	fx.counters = directmedia.NewCounters(fx.facts.Now())
	cfg := &config.Config{LibraryRoots: []string{r2, other}, ListenAddress: ":7788", LibraryName: "DM"}
	if set != nil {
		set(cfg)
	}
	fx.srv = New(cfg, store, nil, "AB:CD").
		WithUpscale(func() bool { return true }, variants).
		WithUPnPRouting(routing).
		WithUPnPHostResolver(&stubHostResolver{host: u.Host, ok: true})
	fx.rewire(deadline)
	fx.hs = httptest.NewServer(fx.endsEachRequest(fx.srv.Handler()))
	t.Cleanup(fx.hs.Close)
	return fx
}

// endsEachRequest is h with the end of each request fx.do sent told to that
// request's own wait: a deferred close once ServeHTTP has returned, or
// panicked as a cut does (http.ErrAbortHandler). It orders a test's read of
// the counters after fx.do. Each write of a counted body (a GET's 200 or
// 206) adds what the transport accepted as that write returns, an error's n
// included (directmedia's countingWriter), so a reader meanwhile sees a
// partial sum, and the client can hold the whole body before the last write
// has returned and been counted; a request's final count, a refusal's
// included, stands once its handler has returned. A metrics document loads
// each counter apart, so its sum is no one instant's while a transfer runs.
func (fx *dmFixture) endsEachRequest(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if done, ok := fx.ended.LoadAndDelete(r.Header.Get(dmRequestID)); ok {
			defer close(done.(chan struct{}))
		}
		h.ServeHTTP(w, r)
	})
}

// set publishes the base state with change applied, as a poll at now.
func (fx *dmFixture) set(change func(s *directmedia.Snapshot)) {
	s := dmSnapshot(fx.facts.Now())
	if change != nil {
		change(s)
	}
	fx.facts.Publish(s)
}

// dmRequest is one request of a test: an app at 2.4 with the fixture's
// token, unless it says otherwise.
type dmRequest struct {
	method, target string
	header         map[string]string
	noAuth         bool
	version        *string
	body           string
}

// do sends q and answers its response and body once its handler has ended
// (endsEachRequest), its body closed first. A handler whose end it does not
// see within guardWait is reported and may still write: the timeout reaches
// the caller, and every later comparison of the fixture's, through
// countsFinal.
func (fx *dmFixture) do(q dmRequest) (*http.Response, []byte) {
	fx.t.Helper()
	method := q.method
	if method == "" {
		method = http.MethodGet
	}
	var body io.Reader
	if q.body != "" {
		body = strings.NewReader(q.body)
	}
	req, err := http.NewRequest(method, fx.hs.URL+q.target, body)
	if err != nil {
		fx.t.Fatal(err)
	}
	if !q.noAuth {
		req.Header.Set("Authorization", "Bearer "+fx.token)
	}
	version := "2.4"
	if q.version != nil {
		version = *q.version
	}
	if version != "" {
		req.Header.Set("X-Client-Version", version)
	}
	for k, v := range q.header {
		req.Header.Set(k, v)
	}
	id, done := strconv.FormatInt(fx.sent.Add(1), 10), make(chan struct{})
	fx.ended.Store(id, done)
	fx.unseen.Add(1)
	req.Header.Set(dmRequestID, id)
	client := &http.Client{Transport: &http.Transport{DisableCompression: true, DisableKeepAlives: true}}
	resp, err := client.Do(req)
	if err != nil {
		fx.t.Fatalf("%s %s: %v", method, q.target, err)
	}
	answer, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		fx.t.Fatalf("%s %s: read the body: %v", method, q.target, err)
	}
	select { // its body read, its counts wait for its handler's end
	case <-done:
		fx.unseen.Add(-1)
	case <-time.After(guardWait):
		fx.t.Errorf("%s %s: the handler did not end within %s", method, q.target, guardWait)
	}
	return resp, answer
}

// countsFinal reports whether the fixture's counts are final: every request
// fx.do has sent seen to end. Where one was not, fx.do reported it, and its
// handler may still add a write to this comparison or to any later one, so
// t is told that the counts are not compared, and none is from then on: the
// timeout is the failure, never a count it left short or long.
func (fx *dmFixture) countsFinal(t *testing.T) bool {
	t.Helper()
	if n := fx.unseen.Load(); n != 0 {
		t.Logf("the counts are not compared: %d request(s) were not seen to end, and may still write", n)
		return false
	}
	return true
}

// heldBy holds the library at epoch 8 for reasons.
func heldBy(reasons ...string) func(s *directmedia.Snapshot) {
	return func(s *directmedia.Snapshot) {
		s.Hold = directmediafake.Held(s.PolledAt, 8, reasons...)
	}
}

// TestAHeldLibraryRefusesAnEligibleOriginalOnBothRoutes: under a held or
// deleting hold an eligible original is refused 403 library_held with its
// code and the library scope, a HEAD's header alone, downloads included;
// under a hold that cannot be read, or whose confirmation or file's
// validUntil has passed, 503 policy_unavailable with no scope.
func TestAHeldLibraryRefusesAnEligibleOriginalOnBothRoutes(t *testing.T) {
	fx := newDMFixture(t, nil)
	routes := []dmRequest{
		{target: "/v1/read?path=" + dmSmall, header: map[string]string{"Range": "bytes=0-99"}},
		{method: http.MethodHead, target: "/v1/read?path=" + dmSmall, header: map[string]string{"Range": "bytes=0-99"}},
		{target: "/v1/download?path=" + dmSmall},
		{target: "/v1/download?path=" + dmSmall, header: map[string]string{"Range": "bytes=10-19"}},
		{method: http.MethodHead, target: "/v1/download?path=" + dmSmall},
	}
	states := []struct {
		name   string
		change func(*directmedia.Snapshot)
		after  time.Duration
		status int
		code   string
		scope  string
	}{
		{"held", heldBy("fair_use"), 0, http.StatusForbidden, "library_held", "library"},
		{"being deleted", func(s *directmedia.Snapshot) { s.Hold.State = directmedia.HoldDeleting }, 0, http.StatusForbidden, "library_held", "library"},
		{"unknown", func(s *directmedia.Snapshot) {
			s.Hold = directmedia.Hold{State: directmedia.HoldUnknown, Reason: directmedia.ReasonStale}
		}, 0,
			http.StatusServiceUnavailable, "policy_unavailable", ""},
		{"active, its confirmation expired", nil, directmedia.ConfirmBound + time.Second, http.StatusServiceUnavailable, "policy_unavailable", ""},
		{"active, its file's validUntil passed between polls", func(s *directmedia.Snapshot) { s.Hold.ValidUntil = s.PolledAt.Add(time.Second) },
			2 * time.Second, http.StatusServiceUnavailable, "policy_unavailable", ""},
	}
	for _, st := range states {
		for _, q := range routes {
			t.Run(st.name+": "+q.method+" "+q.target, func(t *testing.T) {
				fx.facts = directmediafake.NewWallFacts(nil)
				fx.rewire(nil)
				fx.set(st.change)
				fx.facts.Advance(st.after)
				resp, body := fx.do(q)
				if resp.StatusCode != st.status || resp.Header.Get("X-Onebit-Error-Code") != st.code ||
					resp.Header.Get("X-Onebit-Error-Scope") != st.scope {
					t.Fatalf("answered %d, code %q, scope %q; want %d %q %q", resp.StatusCode,
						resp.Header.Get("X-Onebit-Error-Code"), resp.Header.Get("X-Onebit-Error-Scope"), st.status, st.code, st.scope)
				}
				if q.method == http.MethodHead && len(body) != 0 {
					t.Errorf("a HEAD's refusal carried a body: %q", body)
				}
				if q.method != http.MethodHead && !bytes.Contains(body, []byte(`"error":"`+st.code+`"`)) {
					t.Errorf("the body %q does not carry the code", body)
				}
			})
		}
	}
}

// rewire hands the fixture's server a guard over its stand-in now, its
// transports' deadlines deadline's, nil for the response's own.
func (fx *dmFixture) rewire(deadline func(http.ResponseWriter) directmedia.WriteDeadline) {
	if deadline == nil {
		deadline = fx.facts.WallDeadline
	}
	fx.srv.WithDirectMedia(directmedia.NewGuard(directmedia.GuardConfig{Facts: fx.facts, Polls: fx.facts, Now: fx.facts.Now,
		Learned: fx.learned, Counters: fx.counters, LibraryRoot: fx.r2, Deadline: deadline}))
}

// TestAHeldLibraryServesEveryClassButTheEligibleOne: under the same held
// hold, a not-migrated original, a rendition through either route, a routed
// track and a file outside the mount are served as before.
func TestAHeldLibraryServesEveryClassButTheEligibleOne(t *testing.T) {
	fx := newDMFixture(t, nil)
	for _, c := range []struct {
		name   string
		change func(*directmedia.Snapshot)
		q      dmRequest
		status int
	}{
		{"a not-migrated original", func(s *directmedia.Snapshot) {
			heldBy("fair_use")(s)
			s.Marker = directmedia.MarkerReading{State: directmedia.MigrationLocal}
		}, dmRequest{target: "/v1/download?path=" + dmSmall}, http.StatusOK},
		{"a rendition, downloaded", heldBy("abuse"), dmRequest{target: "/v1/download?path=" + dmSmall + "&variant=" + dmVariant}, http.StatusOK},
		{"a rendition, read", heldBy("abuse"), dmRequest{target: "/v1/read?path=" + dmSmall + "&variant=" + dmVariant,
			header: map[string]string{"Range": "bytes=0-9"}}, http.StatusPartialContent},
		{"a routed track", heldBy("incident"), dmRequest{target: "/v1/download?path=Upstream/ok.flac"}, http.StatusOK},
		{"a file outside the mount", heldBy("operator"), dmRequest{target: "/v1/download?path=" + dmOutside}, http.StatusOK},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx.set(c.change)
			resp, body := fx.do(c.q)
			if resp.StatusCode != c.status || resp.Header.Get("X-Onebit-Error-Code") != "" || len(body) == 0 {
				t.Fatalf("answered %d, code %q, %d bytes; want %d with the body", resp.StatusCode,
					resp.Header.Get("X-Onebit-Error-Code"), len(body), c.status)
			}
		})
	}
}

// TestEveryErrorOfTheByteRoutesCarriesItsCodeWhileDirectMediaIsOn:
// authed's 401 and /v1/read's 400 range_required, answered before any
// classifier, carry X-Onebit-Error-Code through Handler()'s mark, as do a
// path the resolver refuses; a route outside the two carries none.
func TestEveryErrorOfTheByteRoutesCarriesItsCodeWhileDirectMediaIsOn(t *testing.T) {
	fx := newDMFixture(t, nil)
	for _, c := range []struct {
		q    dmRequest
		code string
	}{
		{dmRequest{target: "/v1/download?path=" + dmSmall, noAuth: true}, "unauthorized"},
		{dmRequest{target: "/v1/read?path=" + dmSmall, noAuth: true, header: map[string]string{"Range": "bytes=0-1"}}, "unauthorized"},
		{dmRequest{target: "/v1/read?path=" + dmSmall}, "range_required"},
		{dmRequest{target: "/v1/download?path=R2/nope.flac"}, "not_found"},
		{dmRequest{target: "/v1/download?path=R2/Artist"}, "bad_request"},
		{dmRequest{method: http.MethodHead, target: "/v1/download?path=R2/nope.flac"}, "not_found"},
		{dmRequest{target: "/v1/download?path=" + dmSmall + "&variant=upscaled-v1-96000-24"}, "variant_not_found"},
		{dmRequest{target: "/v1/stat?path=R2/nope.flac"}, ""},
	} {
		t.Run(c.q.method+" "+c.q.target, func(t *testing.T) {
			resp, _ := fx.do(c.q)
			if got := resp.Header.Get("X-Onebit-Error-Code"); got != c.code {
				t.Errorf("answered %d with X-Onebit-Error-Code %q, want %q", resp.StatusCode, got, c.code)
			}
		})
	}
}

// TestARelayedUpstreamErrorLosesTheBridgesErrorHeadersWhileDirectMediaIsOn:
// an upstream's 403 carrying X-Onebit-Error-Code and X-Onebit-Error-Scope is
// relayed with its status and body and without the two headers, so a client
// never reads it as this bridge's library hold.
func TestARelayedUpstreamErrorLosesTheBridgesErrorHeadersWhileDirectMediaIsOn(t *testing.T) {
	fx := newDMFixture(t, nil)
	resp, body := fx.do(dmRequest{target: "/v1/download?path=Upstream/refused.flac"})
	if resp.StatusCode != http.StatusForbidden || !bytes.Contains(body, []byte("held upstream")) {
		t.Fatalf("the relay answered %d %q, want the upstream's 403 and body", resp.StatusCode, body)
	}
	if code, scope := resp.Header.Get("X-Onebit-Error-Code"), resp.Header.Get("X-Onebit-Error-Scope"); code != "" || scope != "" {
		t.Errorf("the relayed answer carries the bridge's headers: code %q, scope %q", code, scope)
	}
}

// cutRead is the route and a range of the cut tests.
type cutRead struct {
	name, target, rng string
	status            int
}

var cutRoutes = []cutRead{
	{"a playback read", "/v1/read?path=" + dmBig, "bytes=0-4194303", http.StatusPartialContent},
	{"a download", "/v1/download?path=" + dmBig, "", http.StatusOK},
}

// TestAHoldPlacedMidBodyCutsAPlaybackReadAndADownload: an eligible body of
// more than 2 MiB streaming to a transport the test holds a write at a
// time; the library held while one write is in it: that write ends, no
// write after it begins, the body is short of its length, the handler is
// aborted, and the request log holds one access record, marked cut, and no
// download_complete line.
func TestAHoldPlacedMidBodyCutsAPlaybackReadAndADownload(t *testing.T) {
	for _, route := range cutRoutes {
		t.Run(route.name, func(t *testing.T) {
			rec := loggingtest.Record(t)
			fx := newDMFixture(t, directmediafake.ConnDeadline)
			conn := directmediafake.NewConn(fx.facts)
			conn.Hold()
			req := httptest.NewRequest(http.MethodGet, route.target, nil)
			req.Header.Set("Authorization", "Bearer "+fx.token)
			req.Header.Set("X-Client-Version", "2.4")
			if route.rng != "" {
				req.Header.Set("Range", route.rng)
			}
			done := directmediafake.ServeAsync(fx.srv.Handler(), conn, req)
			const before = 80 // 2.5 MiB of 32 KiB writes
			for i := 0; i < before; i++ {
				within(t, conn.Entered(), "a write")
				if !conn.Let(guardWait) {
					t.Fatalf("write %d was not let go", i)
				}
			}
			within(t, conn.Entered(), "the write the hold is placed under")
			fx.set(heldBy("fair_use"))
			if !conn.Let(guardWait) {
				t.Fatal("the write under the hold was not let go")
			}
			if v := within(t, done, "the handler's end"); v != http.ErrAbortHandler {
				t.Fatalf("the handler ended with %v, want it aborted", v)
			}
			if n := conn.Writes(); n != before+1 {
				t.Errorf("%d writes began, want %d: none after the one under the hold", n, before+1)
			}
			if n := len(conn.Body()); n != (before+1)*32<<10 || n >= dmBigSize {
				t.Errorf("the transport took %d bytes, want %d", n, (before+1)*32<<10)
			}
			if conn.Status() != route.status {
				t.Errorf("the status was %d, want %d", conn.Status(), route.status)
			}
			lines := rec.Lines("http")
			if len(lines) != 1 || !strings.Contains(lines[0], "cut=true") || !strings.Contains(lines[0], "bytes="+strconv.Itoa((before+1)*32<<10)) {
				t.Errorf("the access records are %q, want one, marked cut", lines)
			}
			if got := rec.Lines("download_complete"); len(got) != 0 {
				t.Errorf("a cut body was recorded as a completed download: %q", got)
			}
		})
	}
}

// TestAnAbortThatIsNotTheHoldsKeepsTodaysRequestLog: a handler aborted for
// any other reason than the library hold's cut leaves no access record, as
// before.
func TestAnAbortThatIsNotTheHoldsKeepsTodaysRequestLog(t *testing.T) {
	rec := loggingtest.Record(t)
	h := requestLogging(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	done := directmediafake.ServeAsync(h, httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/download", nil))
	if v := within(t, done, "the handler's end"); v != http.ErrAbortHandler {
		t.Fatalf("the abort became %v", v)
	}
	if got := rec.Lines("http"); len(got) != 0 {
		t.Errorf("an abort that is not the hold's was recorded: %q", got)
	}
}

// TestAReplacementBetweenResolutionAndOpenIsJudgedAsTheFileOpened: under a
// held hold, a publication fact stands for one stat of the original; a
// file replaced between the resolution and the open is classified by the
// stat of the file opened, in both directions: replaced by another stat it
// is eligible and refused, replaced by the fact's stat it is pending and
// served.
func TestAReplacementBetweenResolutionAndOpenIsJudgedAsTheFileOpened(t *testing.T) {
	pendingAt := goldenModTime.Add(time.Hour)
	for _, c := range []struct {
		name          string
		first, opened time.Time
		status        int
	}{
		{"the fact's stat replaced by another", pendingAt, goldenModTime, http.StatusForbidden},
		{"another stat replaced by the fact's", goldenModTime, pendingAt, http.StatusOK},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx := newDMFixture(t, nil)
			fx.set(heldBy("fair_use"))
			fx.learned.RecordPublication("Artist/Album/small.flac", dmSmallLen, pendingAt.UnixNano())
			abs := filepath.Join(fx.r2, "Artist", "Album", "small.flac")
			if err := os.Chtimes(abs, c.first, c.first); err != nil {
				t.Fatal(err)
			}
			fx.srv.afterResolve = func() {
				writeGoldenFile(t, abs+".new", goldenBytes(dmSmallLen, 21))
				if err := os.Chtimes(abs+".new", c.opened, c.opened); err != nil {
					t.Error(err)
				}
				if err := os.Rename(abs+".new", abs); err != nil {
					t.Error(err)
				}
			}
			resp, body := fx.do(dmRequest{target: "/v1/download?path=" + dmSmall})
			if resp.StatusCode != c.status {
				t.Fatalf("answered %d %q, want %d", resp.StatusCode, body, c.status)
			}
			if c.status == http.StatusOK && !bytes.Equal(body, goldenBytes(dmSmallLen, 21)) {
				t.Errorf("served other bytes than the file opened")
			}
		})
	}
}

// countingRouting is a routing lookup that counts what it is asked.
type countingRouting struct {
	inner UPnPRoutingLookup
	asked int
}

func (c *countingRouting) GetUPnPRouting(ctx context.Context, p string) (*manifest.UPnPRouting, error) {
	c.asked++
	return c.inner.GetUPnPRouting(ctx, p)
}

// TestARequestForARenditionNeverAsksTheRoutingTable: a request with a
// variant is a rendition before any routing (the plan's §3.5), so a routed
// track's path asked with one is never proxied and the table is never
// asked; without one it is.
func TestARequestForARenditionNeverAsksTheRoutingTable(t *testing.T) {
	fx := newDMFixture(t, nil)
	routing := &countingRouting{inner: fx.srv.upnpRouting}
	fx.srv.upnpRouting = routing
	resp, body := fx.do(dmRequest{target: "/v1/download?path=Upstream/ok.flac&variant=" + dmVariant})
	if routing.asked != 0 || resp.StatusCode == http.StatusOK || bytes.Contains(body, []byte("UPSTREAM")) {
		t.Fatalf("a rendition's request asked the routing table %d times and answered %d %q", routing.asked, resp.StatusCode, body)
	}
	if resp, _ := fx.do(dmRequest{target: "/v1/download?path=Upstream/ok.flac"}); routing.asked != 1 || resp.StatusCode != http.StatusOK {
		t.Fatalf("the routed track's own request asked %d times and answered %d", routing.asked, resp.StatusCode)
	}
}

// TestALaterByteRequestIsJudgedAsTheStateStandsWhenItComes: the facts the
// signer taught are read at each byte request (the plan's §5.4), under a
// held hold: a publication fact serves its original pending at once and no
// longer once its lifetime has passed; a rollback fact above the policy
// serves it as a rollback, and a policy at its version ends that.
func TestALaterByteRequestIsJudgedAsTheStateStandsWhenItComes(t *testing.T) {
	fx := newDMFixture(t, nil)
	held := heldBy("fair_use")
	get := func() int {
		resp, _ := fx.do(dmRequest{target: "/v1/download?path=" + dmSmall})
		return resp.StatusCode
	}
	fx.set(held)
	fx.learned.RecordPublication("Artist/Album/small.flac", dmSmallLen, goldenModTime.UnixNano())
	if got := get(); got != http.StatusOK {
		t.Fatalf("a fetch at once beside a publication fact answered %d, want it served pending", got)
	}
	fx.facts.Advance(directmedia.FactLifetime)
	fx.set(held)
	if got := get(); got != http.StatusForbidden {
		t.Fatalf("a fetch past the fact's lifetime answered %d, want the eligible original refused", got)
	}
	fx.learned.RecordRollback(43)
	if got := get(); got != http.StatusOK {
		t.Fatalf("a fetch beside a rollback fact above the policy answered %d, want it served", got)
	}
	fx.set(func(s *directmedia.Snapshot) {
		held(s)
		s.Policy.Taken.Version = 43
	})
	if got := get(); got != http.StatusForbidden {
		t.Fatalf("a fetch once a policy at the fact's version is taken answered %d, want the eligible original refused", got)
	}
}

// TestACutoffInForceWhoseVersionDoesNotParseRefusesEveryApp: a policy whose
// cutoff, in force, names a minClientVersion that does not parse is
// unusable: an app at a valid version is refused 503 policy_unavailable,
// never served nor told to update.
func TestACutoffInForceWhoseVersionDoesNotParseRefusesEveryApp(t *testing.T) {
	fx := newDMFixture(t, nil)
	fx.set(func(s *directmedia.Snapshot) { s.Policy.Taken.LegacyCutoff.MinClientVersion = "next" })
	for _, version := range []string{"2.4", "9.9.9"} {
		resp, _ := fx.do(dmRequest{target: "/v1/download?path=" + dmSmall, version: &version})
		if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("X-Onebit-Error-Code") != "policy_unavailable" {
			t.Errorf("an app at %s answered %d %q", version, resp.StatusCode, resp.Header.Get("X-Onebit-Error-Code"))
		}
	}
}

// guardWait bounds each wait of these tests: a watchdog, never a timer the
// result depends on.
const guardWait = 20 * time.Second

func within[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(guardWait):
		t.Fatalf("%s did not come within %s", what, guardWait)
	}
	var zero T
	return zero
}
