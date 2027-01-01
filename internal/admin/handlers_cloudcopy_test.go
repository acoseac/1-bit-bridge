package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// The routes' way to an account service and back is internal/cloudcopy's test,
// whose package alone can name another service than the real one: no job here
// ever asks anything.

// cloudCopyRoutes are the sign-in's four, the plan's four and the copy's six, with
// the answers each gives on the loopback socket where the feature is off and where
// the bridge has no lock.
var cloudCopyRoutes = []struct {
	method, path, body string
	off, withoutALock  int
}{
	{http.MethodGet, "/api/cloud-copy/status", "", http.StatusNotFound, http.StatusOK},
	{http.MethodPost, "/api/cloud-copy/stands", "{}", http.StatusNotFound, http.StatusServiceUnavailable},
	{http.MethodPost, "/api/cloud-copy/sign-in", "{}", http.StatusNotFound, http.StatusServiceUnavailable},
	{http.MethodPost, "/api/cloud-copy/sign-out", "{}", http.StatusNotFound, http.StatusServiceUnavailable},
	{http.MethodGet, "/api/cloud-copy/plan", "", http.StatusNotFound, http.StatusOK},
	{http.MethodGet, "/api/cloud-copy/plan/files?plan=any&group=to-send", "", http.StatusNotFound, http.StatusServiceUnavailable},
	{http.MethodPost, "/api/cloud-copy/plan", `{"sources": ["Music"]}`, http.StatusNotFound, http.StatusServiceUnavailable},
	{http.MethodPost, "/api/cloud-copy/plan/cancel", `{"plan": "any"}`, http.StatusNotFound, http.StatusServiceUnavailable},
	{http.MethodGet, "/api/cloud-copy/copy", "", http.StatusNotFound, http.StatusOK},
	{http.MethodGet, "/api/cloud-copy/copy/files?plan=any&outcome=copied", "", http.StatusNotFound, http.StatusServiceUnavailable},
	{http.MethodPost, "/api/cloud-copy/copy", `{"plan": "any"}`, http.StatusNotFound, http.StatusServiceUnavailable},
	{http.MethodPost, "/api/cloud-copy/copy/pause", `{"plan": "any", "startedAt": "2000-01-01T00:00:00Z"}`, http.StatusNotFound, http.StatusServiceUnavailable},
	{http.MethodPost, "/api/cloud-copy/copy/resume", `{"plan": "any", "startedAt": "2000-01-01T00:00:00Z"}`, http.StatusNotFound, http.StatusServiceUnavailable},
	{http.MethodPost, "/api/cloud-copy/copy/cancel", `{"plan": "any", "startedAt": "2000-01-01T00:00:00Z"}`, http.StatusNotFound, http.StatusServiceUnavailable},
}

// TestTheHomeNetworkIsOfferedNoCloudSignIn: the console asks for no password on
// its home-network socket, so whoever is on that network could sign this bridge
// in to an account of their own, read in a plan what music is here, or start or end
// a copy of it. Every one of the routes is refused there, before anything of the
// state is looked at, and answers on the loopback socket.
func TestTheHomeNetworkIsOfferedNoCloudSignIn(t *testing.T) {
	srv, _, _ := newTestServer(t)
	requireCloudRoutes(t, srv, "This bridge copies no music to 1-bit Cloud.")
	srv.deps.CloudCopy = cloudcopy.WithoutLock()
	requireCloudRoutes(t, srv, "")
}

// requireCloudRoutes fails the test unless each of the routes is refused on the home-network
// socket, before anything else, and answers on the loopback socket: where the feature is not
// offered with 404 and the sentence says, and where it is, which "" stands for, as a bridge
// without its lock does.
func requireCloudRoutes(t *testing.T, srv *Server, says string) {
	t.Helper()
	policy := testLANPolicy(t, testLANAddr, testLANNet, 7789, "")
	for _, route := range cloudCopyRoutes {
		r := lanRequest(policy, route.method, "http://"+testLANHost+route.path, testLANPeer, testLANHost, strings.NewReader(route.body))
		// As the console's own page there asks, so that the refusal is this
		// route's and not the Origin check's.
		r.Header.Set("Origin", "http://"+testLANHost)
		r.Header.Set("Content-Type", "application/json")
		requireRefusal(t, serveTo(srv, r), http.StatusForbidden, "cloud_copy_not_here")

		r = loopbackRequest(route.method, "http://127.0.0.1:7789"+route.path, "127.0.0.1:7789", strings.NewReader(route.body))
		r.Header.Set("Content-Type", "application/json")
		rr := serveTo(srv, r)
		switch {
		case says != "":
			if got := requireRefusal(t, rr, route.off, "cloud_copy_disabled"); got != says {
				t.Errorf("%s %s says %q, want %q", route.method, route.path, got, says)
			}
		case route.withoutALock != http.StatusOK:
			requireRefusal(t, rr, route.withoutALock, "cloud_copy_unavailable")
		default:
			var st struct{ State string }
			if err := json.Unmarshal(rr.Body.Bytes(), &st); err != nil || rr.Code != http.StatusOK || st.State != cloudcopy.StateUnavailable {
				t.Errorf("%s on the loopback socket: %d %s (%v)", route.path, rr.Code, rr.Body, err)
			}
		}
	}
}

// TestAMixThatCannotBeReadIsNoEmptyMix to a plan of a copy, which has to refuse
// it, though a page shows it with no songs. One that reads is the same to both.
func TestAMixThatCannotBeReadIsNoEmptyMix(t *testing.T) {
	for _, broken := range []manifest.StoredSmartPlaylist{
		{Kind: "listening", ItemsJSON: []byte(`[{"position": 0, "path": "a.fl`)},
		{Kind: "listening", ItemsJSON: []byte(`{"hourly": {}}`)},
		{Kind: "listening"},
		{Kind: "christmas", ItemsJSON: []byte(`"a.flac"`)},
		{Kind: "timeOfDay", ItemsJSON: []byte(`[]`)},
		{Kind: "timeOfDay", ItemsJSON: []byte(`{"hourly": {"seven": []}}`)},
		{Kind: "timeOfDay"},
	} {
		if tracks, err := smartMixTracks(broken); err == nil || len(tracks) != 0 {
			t.Errorf("a mix of the kind %s that holds %q is read as %v (%v)", broken.Kind, broken.ItemsJSON, tracks, err)
		}
		if shown := smartMixTracksForView(broken); len(shown) != 0 {
			t.Errorf("a page shows %v of the kind %s that holds %q", shown, broken.Kind, broken.ItemsJSON)
		}
	}
	for _, good := range []struct {
		row  manifest.StoredSmartPlaylist
		want []string
	}{
		{manifest.StoredSmartPlaylist{Kind: "listening", ItemsJSON: []byte(`[]`)}, nil},
		{manifest.StoredSmartPlaylist{Kind: "listening", ItemsJSON: []byte(`[{"path": "b.flac"}, {"path": "a.flac"}]`)}, []string{"b.flac", "a.flac"}},
		{manifest.StoredSmartPlaylist{Kind: "timeOfDay", ItemsJSON: []byte(`{"hourly": {"23": [{"path": "a.flac"}, {"path": "c.flac"}], "0": [{"path": "c.flac"}]}}`)}, []string{"c.flac", "a.flac"}},
	} {
		tracks, err := smartMixTracks(good.row)
		var paths []string
		for _, track := range tracks {
			paths = append(paths, track.Path)
		}
		if err != nil || !slices.Equal(paths, good.want) || !slices.Equal(tracks, smartMixTracksForView(good.row)) {
			t.Errorf("a mix of the kind %s that holds %s is read as %v (%v), want %v", good.row.Kind, good.row.ItemsJSON, paths, err, good.want)
		}
	}
}

// requireRefusal fails the test unless rr is the console's refusal with status
// and code, in words, and not to be cached. It answers the words.
func requireRefusal(t *testing.T, rr *httptest.ResponseRecorder, status int, code string) string {
	t.Helper()
	var said struct{ Error, Message string }
	if err := json.Unmarshal(rr.Body.Bytes(), &said); err != nil || rr.Code != status || said.Error != code || said.Message == "" {
		t.Errorf("answered %d %s (%v), want %d for %q in words", rr.Code, rr.Body, err, status, code)
	}
	if got := rr.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control is %q, want no-store", got)
	}
	return said.Message
}
