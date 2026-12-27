//go:build linux

package main

import (
	"context"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// The hosted-tenant library hold (backlog B1004 PR 3h) at a real start:
// directMedia.hostedTenant alone, set as the tenant deployment sets it, over
// a state directory the trust check takes, the watcher's ticks the test's.

// hostedBridge is a serve started under the hosted switch alone, and the
// means to change its library hold and confirm it.
type hostedBridge struct {
	*consoleBridge
	r      *directmedia.Reader
	put    func(name string, v any)
	ticks  chan time.Time
	polled chan *directmedia.Snapshot
	token  string
}

// startHostedBridge starts serve with the hosted switch alone over a state
// directory holding a direct_enabled marker, no policy and hold, the
// trust seam changed by trust where it is set.
func startHostedBridge(t *testing.T, hold map[string]any, trust func(*directmedia.Trust)) *hostedBridge {
	t.Helper()
	dir, tr, put := trustedStateDir(t)
	put(directmedia.MarkerFile, map[string]any{"schema": 1, "migration": "direct_enabled", "since": "2026-11-24T11:00:00Z"})
	put(directmedia.HoldFile, hold)
	if trust != nil {
		trust(&tr)
	}
	setHostedOnly(t, dir)
	h := &hostedBridge{put: put, ticks: make(chan time.Time), polled: make(chan *directmedia.Snapshot, 1)}
	started := make(chan *directmedia.Reader, 1)
	h.consoleBridge = startConsoleBridge(t, "", fillDMTrack(t), func(o *serveOpts) {
		o.directMedia = directMediaWiring{Trust: tr, Ticks: h.ticks, OnPoll: func(s *directmedia.Snapshot) { h.polled <- s },
			Started: func(r *directmedia.Reader) { started <- r }}
	})
	if h.r = <-started; h.r == nil {
		t.Error("serve started no reader under the hosted switch")
	}
	h.token = dmToken(t, h.consoleBridge)
	return h
}

// poll has serve's watcher take a tick, after hold is written where it is
// set, and answers the snapshot it published: a confirmation a test makes
// just before a request, which a hold confirmed more than ConfirmBound
// earlier would refuse. Where serve started no reader, already reported,
// it writes hold alone and answers nil, so the test's requests still say
// what serve answers.
func (h *hostedBridge) poll(t *testing.T, hold map[string]any) *directmedia.Snapshot {
	t.Helper()
	if hold != nil {
		h.put(directmedia.HoldFile, hold)
	}
	if h.r == nil {
		return nil
	}
	select {
	case h.ticks <- time.Now():
	case <-time.After(30 * time.Second):
		t.Fatal("serve's watcher took no tick")
	}
	select {
	case s := <-h.polled:
		return s
	case <-time.After(30 * time.Second):
		t.Fatal("serve's watcher published no poll")
	}
	return nil
}

// byteRoute is one of the four byte routes, as a request of the test's.
type byteRoute struct {
	name, target string
	header       map[string]string
	console      bool
	status       int // where it serves
}

var hostedByteRoutes = []byteRoute{
	{"/v1/read", "/v1/read?path=" + dmTrack, map[string]string{"Range": "bytes=0-3"}, false, http.StatusPartialContent},
	{"/v1/download", "/v1/download?path=" + dmTrack, nil, false, http.StatusOK},
	{"/api/player/audio", "/api/player/audio?path=" + dmTrack, nil, true, http.StatusOK},
	{"/api/player/download", "/api/player/download?path=" + dmTrack, nil, true, http.StatusOK},
}

// get sends route's request, its hold confirmed just before.
func (h *hostedBridge) get(t *testing.T, route byteRoute) (*http.Response, []byte) {
	t.Helper()
	h.poll(t, nil)
	if route.console {
		return dmConsoleGet(t, h.consoleBridge, route.target)
	}
	return dmGet(t, h.consoleBridge, http.MethodGet, route.target, h.token, route.header)
}

// TestAHostedTenantWithDirectMediaOffServesWhatTheMarkerCallsMigrated: under
// the hosted switch alone, a direct_enabled marker beside no policy, or the
// state untrusted at the marker, and no metrics socket: an active library
// hold serves the track on all four byte routes, and one held for a lapse
// alone refuses the two playback routes 403 library_held with the library
// scope and serves the two download routes.
func TestAHostedTenantWithDirectMediaOffServesWhatTheMarkerCallsMigrated(t *testing.T) {
	for _, c := range []struct {
		name   string
		trust  func(*directmedia.Trust)
		marker directmedia.Migration
	}{
		{"a direct_enabled marker", nil, directmedia.MigrationDirectEnabled},
		{"the state untrusted at the marker", func(tr *directmedia.Trust) {
			tr.OwnerFor = map[string]int{directmedia.ElementMarker: 4242}
		}, directmedia.StateUntrusted},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := startHostedBridge(t, holdFileDoc(1, "active", nil, 1), c.trust)
			if h.r != nil {
				if s := h.r.Snapshot(); s.Marker.State != c.marker || s.Policy.Taken != nil {
					t.Fatalf("serve's reading: the marker %s, a policy taken %v", s.Marker.State, s.Policy.Taken != nil)
				}
			}
			for _, route := range hostedByteRoutes {
				if resp, body := h.get(t, route); resp.StatusCode != route.status || !strings.HasPrefix(string(dmTrackBytes), string(body)) || len(body) == 0 {
					t.Errorf("active: %s answered %d %q", route.name, resp.StatusCode, body)
				}
			}
			if s := h.poll(t, holdFileDoc(2, "held", []string{"lapsed"}, 2)); s != nil && !s.Hold.LapsedAlone() {
				t.Fatalf("the lapse read as %s", s.Hold.State)
			}
			for _, route := range hostedByteRoutes {
				resp, body := h.get(t, route)
				playback := !strings.Contains(route.name, "download")
				switch {
				case playback && (resp.StatusCode != http.StatusForbidden || resp.Header.Get("X-Onebit-Error-Code") != "library_held" ||
					resp.Header.Get("X-Onebit-Error-Scope") != "library"):
					t.Errorf("a lapse: %s answered %d, code %q, scope %q, want 403 library_held for the library", route.name,
						resp.StatusCode, resp.Header.Get("X-Onebit-Error-Code"), resp.Header.Get("X-Onebit-Error-Scope"))
				case !playback && (resp.StatusCode != http.StatusOK || string(body) != string(dmTrackBytes)):
					t.Errorf("a lapse: %s answered %d %q, want the track", route.name, resp.StatusCode, body)
				}
			}
		})
	}
}

// TestServeReadsTheLibraryHoldOfAHostedTenantBeforeItListens: a real
// environment load with the hosted switch alone: the configuration can run,
// the start says the switch is on, serve reads the state once before its
// banner, its watcher takes the next file at its next tick, and serve's
// return has joined the watcher.
func TestServeReadsTheLibraryHoldOfAHostedTenantBeforeItListens(t *testing.T) {
	dir, trust, put := trustedStateDir(t)
	put(directmedia.MarkerFile, map[string]any{"schema": 1, "migration": "local", "since": "2026-11-24T11:00:00Z"})
	put(directmedia.HoldFile, holdFileDoc(1, "held", []string{"lapsed"}, 2))
	setHostedOnly(t, dir)
	rec := loggingtest.Record(t)
	ticks := make(chan time.Time)
	polled := make(chan *directmedia.Snapshot, 1)
	started := make(chan *directmedia.Reader, 1)
	opts := serveOpts{configPath: writeValidConfig(t), addrOverride: "127.0.0.1:0", tailscaleCLI: noTailscaleCLI(),
		directMedia: directMediaWiring{Trust: trust, Ticks: ticks, OnPoll: func(s *directmedia.Snapshot) { polled <- s },
			Started: func(r *directmedia.Reader) { started <- r }}}
	s := launchServe(t, func(ctx context.Context, stdout, stderr io.Writer) int {
		return runServe(ctx, opts, stdout, stderr)
	})
	var r *directmedia.Reader
	select {
	case r = <-started:
	default:
		t.Fatal("serve listens and never started its direct-media state")
	}
	if r == nil {
		t.Fatal("serve started no reader under the hosted switch")
	}
	if snap := r.Snapshot(); !snap.Hold.LapsedAlone() || snap.Hold.Epoch != 2 || len(snap.CannotRun) != 0 || snap.HoldTrail.Since == 0 {
		t.Errorf("before the banner the hold reads %+v, its trail %+v, cannot run %v", snap.Hold, snap.HoldTrail, snap.CannotRun)
	}
	if lines := rec.Lines("direct media: the configuration can run"); len(lines) != 1 || !strings.Contains(lines[0], "hostedTenant=true") ||
		!strings.Contains(lines[0], "directMedia=false") {
		t.Errorf("serve's start said\n%s", strings.Join(lines, "\n"))
	}
	put(directmedia.HoldFile, holdFileDoc(2, "active", nil, 3))
	select {
	case ticks <- time.Now():
	case <-time.After(30 * time.Second):
		t.Fatal("serve's watcher took no tick")
	}
	var snap *directmedia.Snapshot
	select {
	case snap = <-polled:
	case <-time.After(30 * time.Second):
		t.Fatal("serve's watcher published no poll")
	}
	if snap.Hold.State != directmedia.HoldActive || snap.Hold.Epoch != 3 || r.Snapshot() != snap {
		t.Errorf("after the tick the hold reads %+v", snap.Hold)
	}
	s.stop()
	select {
	case <-s.exited:
	case <-time.After(30 * time.Second):
		t.Fatal("serve did not return after its stop")
	}
	select {
	case ticks <- time.Now():
		t.Error("the watcher still takes ticks once serve has returned")
	default:
	}
}

// TestAStartWithBothSwitchesOnHoldsARenditionAndServesAnExportUnderALapse: a
// real start with direct media and the hosted-tenant switch both on, over a
// trusted direct_enabled marker, a current policy, the library root the mount
// and a metrics socket, the library held for a lapse alone and confirmed just
// before each request: a rendition of the indexed track on /v1/read is refused
// 403 library_held with the library scope, which the hosted switch alone
// holds, and an export of the migrated original is served whole, the metrics
// socket's eligible class rising by exactly its length.
func TestAStartWithBothSwitchesOnHoldsARenditionAndServesAnExportUnderALapse(t *testing.T) {
	socket := filepath.Join(shortSocketDir(t), "m.sock")
	h := &hostedBridge{ticks: make(chan time.Time), polled: make(chan *directmedia.Snapshot, 1)}
	h.consoleBridge, h.r = startDirectMediaBridge(t, socket, holdFileDoc(1, "held", []string{"lapsed"}, 2), func(o *serveOpts) {
		t.Setenv("BRIDGE_DIRECT_MEDIA_HOSTED_TENANT", "true")
		o.directMedia.Ticks, o.directMedia.OnPoll = h.ticks, func(s *directmedia.Snapshot) { h.polled <- s }
	})
	waitForTracksIndexed(t, h.console, h.adminBase, 1, h.stderr)
	made := seedWhatARunWithTheFeaturesOnLeft(t, h.consoleBridge, dmTrack)
	h.token = dmToken(t, h.consoleBridge)
	rendition := byteRoute{target: "/v1/read?path=" + dmTrack + "&variant=" + made.variantID, header: map[string]string{"Range": "bytes=0-3"}}
	if resp, _ := h.get(t, rendition); resp.StatusCode != http.StatusForbidden ||
		resp.Header.Get("X-Onebit-Error-Code") != "library_held" || resp.Header.Get("X-Onebit-Error-Scope") != "library" {
		t.Errorf("a rendition on /v1/read answered %d, code %q, scope %q, want 403 library_held for the library",
			resp.StatusCode, resp.Header.Get("X-Onebit-Error-Code"), resp.Header.Get("X-Onebit-Error-Scope"))
	}
	before := readMetricsSocket(t, socket).Bytes.Eligible
	if resp, body := h.get(t, hostedByteRoutes[1]); resp.StatusCode != http.StatusOK || string(body) != string(dmTrackBytes) {
		t.Fatalf("an export of the migrated original answered %d %q, want the track whole", resp.StatusCode, body)
	}
	// Each write is counted as it returns, which can come after the client
	// holds the body: the count is compared once it has moved.
	got, deadline := readMetricsSocket(t, socket).Bytes.Eligible, serveGiveUpTime(t)
	for got == before && (deadline.IsZero() || time.Now().Before(deadline)) {
		time.Sleep(20 * time.Millisecond)
		got = readMetricsSocket(t, socket).Bytes.Eligible
	}
	if got-before != uint64(len(dmTrackBytes)) {
		t.Errorf("the eligible class rose by %d bytes for the export, want its %d", got-before, len(dmTrackBytes))
	}
}

// TestEveryErrorOfTheByteRoutesCarriesItsCodeUnderTheHostedSwitchAlone:
// with direct media off and the hosted switch on, authed's 401,
// range_required, a path the resolver refuses and a HEAD's 404 on /v1/read
// and /v1/download carry X-Onebit-Error-Code through Handler()'s mark; a
// route outside the two carries none.
func TestEveryErrorOfTheByteRoutesCarriesItsCodeUnderTheHostedSwitchAlone(t *testing.T) {
	h := startHostedBridge(t, holdFileDoc(1, "active", nil, 1), nil)
	for _, c := range []struct {
		method, target string
		header         map[string]string
		noAuth         bool
		code           string
	}{
		{http.MethodGet, "/v1/download?path=" + dmTrack, nil, true, "unauthorized"},
		{http.MethodGet, "/v1/read?path=" + dmTrack, map[string]string{"Range": "bytes=0-1"}, true, "unauthorized"},
		{http.MethodGet, "/v1/read?path=" + dmTrack, nil, false, "range_required"},
		{http.MethodGet, "/v1/download?path=Artist/none.flac", nil, false, "not_found"},
		{http.MethodHead, "/v1/download?path=Artist/none.flac", nil, false, "not_found"},
		{http.MethodGet, "/v1/stat?path=Artist/none.flac", nil, false, ""},
	} {
		token := h.token
		if c.noAuth {
			token = "not-a-token"
		}
		resp, _ := dmGet(t, h.consoleBridge, c.method, c.target, token, c.header)
		if got := resp.Header.Get("X-Onebit-Error-Code"); got != c.code {
			t.Errorf("%s %s answered %d with X-Onebit-Error-Code %q, want %q", c.method, c.target, resp.StatusCode, got, c.code)
		}
	}
}

// TestTheConsolesErrorsCarryTheirCodeUnderTheHostedSwitchAlone: the
// console's two byte routes mark each error they write while the hosted
// switch alone has wired the guard.
func TestTheConsolesErrorsCarryTheirCodeUnderTheHostedSwitchAlone(t *testing.T) {
	h := startHostedBridge(t, holdFileDoc(1, "active", nil, 1), nil)
	for _, c := range []struct {
		target string
		status int
		code   string
	}{
		{"/api/player/audio?path=..%2Fx.flac", http.StatusBadRequest, "bad_path"},
		{"/api/player/audio?path=Artist/none.flac", http.StatusNotFound, "not_found"},
		{"/api/player/download?path=Artist/none.flac", http.StatusNotFound, "not_found"},
		{"/api/player/audio?path=" + dmTrack + "&variant=Bad%20Id", http.StatusBadRequest, "bad_request"},
	} {
		resp, _ := dmConsoleGet(t, h.consoleBridge, c.target)
		if resp.StatusCode != c.status || resp.Header.Get("X-Onebit-Error-Code") != c.code {
			t.Errorf("%s answered %d with X-Onebit-Error-Code %q, want %d %q", c.target, resp.StatusCode,
				resp.Header.Get("X-Onebit-Error-Code"), c.status, c.code)
		}
	}
}

// TestTheConsoleKeepsTheBaseRenditionAlphabetUnderTheHostedSwitchAlone: the
// console takes /v1/media-url's alphabet only where direct media is on, so
// under the hosted switch alone an id only that alphabet takes is refused as
// before, 400 bad_request, before any lookup. The DSD compact tier's id is in
// the console's own (B1845): it is looked up, and this track has no such copy.
func TestTheConsoleKeepsTheBaseRenditionAlphabetUnderTheHostedSwitchAlone(t *testing.T) {
	h := startHostedBridge(t, holdFileDoc(1, "active", nil, 1), nil)
	for _, c := range []struct {
		variant string
		status  int
		message string
	}{
		{"optimized-dsd-dsd-v2-44100-16", http.StatusBadRequest, "invalid variant id"},
		{"optimized-dsd-v2-44100-16", http.StatusNotFound, "no such variant"},
	} {
		for _, route := range []string{"/api/player/audio", "/api/player/download"} {
			resp, body := dmConsoleGet(t, h.consoleBridge, route+"?path="+dmTrack+"&variant="+c.variant)
			if resp.StatusCode != c.status || !strings.Contains(string(body), c.message) {
				t.Errorf("%s with the id %s answered %d %q, want %d %s", route, c.variant, resp.StatusCode, body, c.status, c.message)
			}
		}
	}
}

// TestTheHomeBridgeIsNeverHeldByTheHostedRules: with the hosted switch off,
// a library held for a lapse alone is the mirror's to read and direct
// media's to judge by PR 3b's rules: mirror-only, the four byte routes serve
// the track; direct media on, an eligible original is refused on all four,
// downloads included, as 3b refuses it under any hold.
func TestTheHomeBridgeIsNeverHeldByTheHostedRules(t *testing.T) {
	t.Run("the mirror alone", func(t *testing.T) {
		dir, trust, put := trustedStateDir(t)
		put(directmedia.MarkerFile, map[string]any{"schema": 1, "migration": "local", "since": "2026-11-24T11:00:00Z"})
		put(directmedia.HoldFile, holdFileDoc(1, "held", []string{"lapsed"}, 2))
		setMirrorOnly(t, dir)
		b := startConsoleBridge(t, "", fillDMTrack(t), func(o *serveOpts) { o.directMedia = directMediaWiring{Trust: trust} })
		token := dmToken(t, b)
		for _, route := range hostedByteRoutes {
			var resp *http.Response
			if route.console {
				resp, _ = dmConsoleGet(t, b, route.target)
			} else {
				resp, _ = dmGet(t, b, http.MethodGet, route.target, token, route.header)
			}
			if resp.StatusCode != route.status {
				t.Errorf("%s answered %d, want %d", route.name, resp.StatusCode, route.status)
			}
		}
	})
	t.Run("direct media on", func(t *testing.T) {
		b, _ := startDirectMediaBridge(t, filepath.Join(shortSocketDir(t), "m.sock"), holdFileDoc(1, "held", []string{"lapsed"}, 2))
		token := dmToken(t, b)
		for _, route := range hostedByteRoutes {
			var resp *http.Response
			if route.console {
				resp, _ = dmConsoleGet(t, b, route.target)
			} else {
				resp, _ = dmGet(t, b, http.MethodGet, route.target, token, route.header)
			}
			if resp.StatusCode != http.StatusForbidden || resp.Header.Get("X-Onebit-Error-Code") != "library_held" {
				t.Errorf("%s answered %d %q, want 403 library_held", route.name, resp.StatusCode, resp.Header.Get("X-Onebit-Error-Code"))
			}
		}
	})
}
