package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

// sharedStateReservedRoutes lists, as literals, every route the shared
// listening state contract (B1041) reserves on the bridge's /v1 surface,
// and the two account-side approvals it names as dependencies. The contract
// is reserved, not served: each must miss the route registry and get the
// mux's own 404, which no routed refusal sends. Literals, not the
// contract's constants, so the check ran on the base before they existed.
// The sender's read takes its cursor query or none, so it is here in both
// forms.
var sharedStateReservedRoutes = []struct{ method, path string }{
	{http.MethodGet, "/v1/state/membership"},
	{http.MethodGet, "/v1/state/inventory"},
	{http.MethodGet, "/v1/state/changes?cursor=c1"},
	{http.MethodGet, "/v1/state/history?cursor=c1"},
	{http.MethodGet, "/v1/state/favorites"},
	{http.MethodGet, "/v1/state/playlists"},
	{http.MethodGet, "/v1/state/playlists/0f8fad5b-d9cb-469f-a165-70867728950e"},
	{http.MethodGet, "/v1/state/mappings"},
	{http.MethodPost, "/v1/state/operations"},
	{http.MethodPost, "/v1/state/history/batch"},
	{http.MethodGet, "/v1/linked/membership"},
	{http.MethodGet, "/v1/linked/inventory"},
	{http.MethodGet, "/v1/linked/changes?cursor=c1"},
	{http.MethodGet, "/v1/linked/history?cursor=c1"},
	{http.MethodGet, "/v1/linked/favorites"},
	{http.MethodGet, "/v1/linked/playlists"},
	{http.MethodGet, "/v1/linked/playlists/0f8fad5b-d9cb-469f-a165-70867728950e"},
	{http.MethodGet, "/v1/linked/mappings"},
	{http.MethodPost, "/v1/linked/operations"},
	{http.MethodGet, "/v1/backup/sender"},
	{http.MethodGet, "/v1/backup/sender?cursor="},
	{http.MethodPost, "/v1/backup/sender"},
	{http.MethodPost, "/v1/history/identified-batch"},
	{http.MethodPost, "/v1/me/tenant/state-links/prepare"},
	{http.MethodPost, "/v1/me/tenant/state-links"},
}

// muxNotFoundBody is what net/http's ServeMux writes for a path no pattern
// matches. A routed handler's refusal is the JSON envelope instead.
const muxNotFoundBody = "404 page not found\n"

func readBodyString(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return string(b)
}

// TestTheLegacyHistoryUploadAndFeedKeepTheirBytes pins the ordinary history
// upload's answers and the read feed's exact bytes, paged and whole: the
// path normalised (trimmed, backslashes to slashes, one leading slash
// dropped, case kept), a zero duration accepted, the three malformed events
// dropped, UnixNano starts ending in 001 and 002 carried whole, the feed
// newest insertion first with its device attribution, and nextCursor the
// last event's id on a full page, 0 on a short one. B1041 PR 1 adds an
// optional historyEventId to the feed's events, which no event an ordinary
// upload makes carries, so these bytes are the base's before and after it.
func TestTheLegacyHistoryUploadAndFeedKeepTheirBytes(t *testing.T) {
	token, dt, srv, store := newHistoryTestServer(t)
	batchA := `{"events":[
		{"path":"  /Artist\\Album/01 Track.flac  ","startedAt":1765432100123456001,"durationUsed":31.25,"codec":"FLAC","variantId":"v24","outputTarget":{"interfaceType":"USB-DAC","deviceName":"Desk DAC","outputRate":176400,"isDoP":true}},
		{"path":"Artist/Album/02 Track.dsf","startedAt":1765432200000000001,"durationUsed":0},
		{"path":"Artist/Album/03.flac","startedAt":0,"durationUsed":1},
		{"path":"   ","startedAt":5,"durationUsed":1},
		{"path":"Artist/Album/04.flac","startedAt":7,"durationUsed":-0.5}
	]}`
	resp := doReq(t, srv, http.MethodPost, "/v1/history/batch", token, dt, batchA)
	if got := readBodyString(t, resp); resp.StatusCode != http.StatusAccepted || got != "{\"accepted\":2,\"dropped\":3}\n" {
		t.Fatalf("device A's upload = %d %q, want 202 {\"accepted\":2,\"dropped\":3}", resp.StatusCode, got)
	}
	resp = doReq(t, srv, http.MethodPost, "/v1/history/batch", token, "feedface",
		`{"events":[{"path":"Other/05.flac","startedAt":1765432300000000002,"durationUsed":12.5,"codec":"ALAC"}]}`)
	if got := readBodyString(t, resp); resp.StatusCode != http.StatusAccepted || got != "{\"accepted\":1,\"dropped\":0}\n" {
		t.Fatalf("device B's upload = %d %q, want 202 {\"accepted\":1,\"dropped\":0}", resp.StatusCode, got)
	}
	if err := store.UpsertDeviceRegistration(context.Background(), dt, "tok-1", "Desk Phone"); err != nil {
		t.Fatal(err)
	}

	const (
		ev3 = `{"path":"Other/05.flac","startedAt":1765432300000000002,"durationUsed":12.5,"codec":"ALAC","deviceId":"ffe1b1e1d2668c92"}`
		ev2 = `{"path":"Artist/Album/02 Track.dsf","startedAt":1765432200000000001,"durationUsed":0,"deviceId":"2baf1f40105d9501","deviceName":"Desk Phone"}`
		ev1 = `{"path":"Artist/Album/01 Track.flac","startedAt":1765432100123456001,"durationUsed":31.25,"codec":"FLAC","variantId":"v24",` +
			`"outputTarget":{"interfaceType":"USB-DAC","deviceName":"Desk DAC","outputRate":176400,"isDoP":true},"deviceId":"2baf1f40105d9501","deviceName":"Desk Phone"}`
	)
	for _, tc := range []struct{ query, want string }{
		{"", `{"events":[` + ev3 + `,` + ev2 + `,` + ev1 + `],"nextCursor":0}` + "\n"},
		{"?limit=2", `{"events":[` + ev3 + `,` + ev2 + `],"nextCursor":2}` + "\n"},
		{"?limit=2&after=2", `{"events":[` + ev1 + `],"nextCursor":0}` + "\n"},
		{"?after=0&limit=3", `{"events":[` + ev3 + `,` + ev2 + `,` + ev1 + `],"nextCursor":1}` + "\n"},
		{"?limit=3&after=1", `{"events":[],"nextCursor":0}` + "\n"},
	} {
		resp := doReq(t, srv, http.MethodGet, "/v1/history"+tc.query, token, "", "")
		if got := readBodyString(t, resp); resp.StatusCode != http.StatusOK || got != tc.want {
			t.Errorf("GET /v1/history%s = %d\n got: %s\nwant: %s", tc.query, resp.StatusCode, got, tc.want)
		}
	}
}

// TestAnIdentifiedHistoryUploadIsNotRouted: the identified history upload
// is reserved and not served, so an authenticated, device-attributed POST
// of the identified shape gets the mux's own 404 and writes no row.
func TestAnIdentifiedHistoryUploadIsNotRouted(t *testing.T) {
	token, dt, srv, store := newHistoryTestServer(t)
	body := `{"events":[{"historyEventId":"0f8fad5b-d9cb-469f-a165-70867728950e","path":"A/1.flac","startedAt":1765432100123456001,"durationUsed":1.5}]}`
	resp := doReq(t, srv, http.MethodPost, "/v1/history/identified-batch", token, dt, body)
	got := readBodyString(t, resp)
	if resp.StatusCode != http.StatusNotFound || got != muxNotFoundBody {
		t.Fatalf("identified upload = %d %q, want the mux's 404 %q", resp.StatusCode, got, muxNotFoundBody)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/plain; charset=utf-8" {
		t.Errorf("identified upload Content-Type = %q, want the mux's text/plain", ct)
	}
	n, err := store.HistoryEventCount(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("the unrouted identified upload left %d history rows, want 0", n)
	}
}

// TestHealthAdvertisesNoSharedStateKeyInEitherView: neither the
// unauthenticated nor the authenticated /v1/health advertises
// historyEventIds, rendererHistory or stateLinkV1 while nothing serves
// them, and both keep playbackHistory and playbackHistoryRead together.
func TestHealthAdvertisesNoSharedStateKeyInEitherView(t *testing.T) {
	token, _, srv, _ := newHistoryTestServer(t)
	for _, view := range []struct{ name, token string }{{"unauthenticated", ""}, {"authenticated", token}} {
		resp := doReq(t, srv, http.MethodGet, "/v1/health", view.token, "", "")
		body := readBodyString(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s health = %d", view.name, resp.StatusCode)
		}
		var hr struct {
			Features []string `json:"features"`
		}
		if err := json.Unmarshal([]byte(body), &hr); err != nil {
			t.Fatalf("%s health: %v", view.name, err)
		}
		pair := -1
		for i, f := range hr.Features {
			switch f {
			case "historyEventIds", "rendererHistory", "stateLinkV1":
				t.Errorf("%s health advertises %q, which nothing serves: %v", view.name, f, hr.Features)
			case "playbackHistory":
				pair = i
			}
		}
		if pair < 0 || pair+1 >= len(hr.Features) || hr.Features[pair+1] != "playbackHistoryRead" {
			t.Errorf("%s health lost playbackHistory, playbackHistoryRead together: %v", view.name, hr.Features)
		}
	}
}

// TestNoSharedStateRouteIsRegisteredOrServed: no pattern of the route
// registry names a path under /v1/state/, /v1/linked/, /v1/backup/ or
// /v1/me/, or the identified history upload, and the real handler answers
// every reserved route, authenticated and attributed, with the mux's 404:
// no pattern matches it under any method, or the mux would answer 405.
func TestNoSharedStateRouteIsRegisteredOrServed(t *testing.T) {
	token, dt, srv, store := newHistoryTestServer(t)
	for _, rt := range srv.routeRegistry() {
		path := rt.pattern
		if _, p, ok := strings.Cut(rt.pattern, " "); ok {
			path = p
		}
		for _, prefix := range []string{"/v1/state/", "/v1/linked/", "/v1/backup/", "/v1/me/"} {
			if strings.HasPrefix(path, prefix) {
				t.Errorf("route %q is registered under the reserved %s", rt.pattern, prefix)
			}
		}
		if path == "/v1/history/identified-batch" {
			t.Errorf("route %q is registered", rt.pattern)
		}
	}
	for _, rt := range sharedStateReservedRoutes {
		body := ""
		if rt.method == http.MethodPost {
			body = `{}`
		}
		resp := doReq(t, srv, rt.method, rt.path, token, dt, body)
		if got := readBodyString(t, resp); resp.StatusCode != http.StatusNotFound || got != muxNotFoundBody {
			t.Errorf("%s %s = %d %q, want the mux's 404", rt.method, rt.path, resp.StatusCode, got)
		}
	}
	if n, err := store.HistoryEventCount(context.Background()); err != nil || n != 0 {
		t.Errorf("the reserved routes left %d history rows (err %v), want 0", n, err)
	}
}
