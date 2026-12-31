package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
)

// The routes' way to an account service and back is internal/cloudcopy's test,
// whose package alone can name another service than the real one: no job here
// ever asks anything.

// cloudCopyRoutes are the three, with the answers each gives on the loopback
// socket where the feature is off and where the bridge has no lock.
var cloudCopyRoutes = []struct {
	method, path      string
	off, withoutALock int
}{
	{http.MethodGet, "/api/cloud-copy/status", http.StatusNotFound, http.StatusOK},
	{http.MethodPost, "/api/cloud-copy/sign-in", http.StatusNotFound, http.StatusServiceUnavailable},
	{http.MethodPost, "/api/cloud-copy/sign-out", http.StatusNotFound, http.StatusServiceUnavailable},
}

// TestTheHomeNetworkIsOfferedNoCloudSignIn: the console asks for no password on
// its home-network socket, so whoever is on that network could sign this bridge
// in to an account of their own. All three routes are refused there, before
// anything of the state is looked at, and each answers on the loopback socket.
func TestTheHomeNetworkIsOfferedNoCloudSignIn(t *testing.T) {
	policy := testLANPolicy(t, testLANAddr, testLANNet, 7789, "")
	for _, on := range []bool{false, true} {
		srv, _, _ := newTestServer(t)
		if on {
			srv.deps.CloudCopy = cloudcopy.WithoutLock()
		}
		for _, route := range cloudCopyRoutes {
			var body string
			if route.method == http.MethodPost {
				body = "{}"
			}
			r := lanRequest(policy, route.method, "http://"+testLANHost+route.path, testLANPeer, testLANHost, strings.NewReader(body))
			// As the console's own page there asks, so that the refusal is this
			// route's and not the Origin check's.
			r.Header.Set("Origin", "http://"+testLANHost)
			r.Header.Set("Content-Type", "application/json")
			requireRefusal(t, serveTo(srv, r), http.StatusForbidden, "cloud_copy_not_here")

			r = loopbackRequest(route.method, "http://127.0.0.1:7789"+route.path, "127.0.0.1:7789", strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
			rr := serveTo(srv, r)
			switch {
			case !on:
				requireRefusal(t, rr, route.off, "cloud_copy_disabled")
			case route.withoutALock != http.StatusOK:
				requireRefusal(t, rr, route.withoutALock, "cloud_copy_unavailable")
			default:
				var st cloudcopy.Status
				if err := json.Unmarshal(rr.Body.Bytes(), &st); err != nil || rr.Code != http.StatusOK || st.State != cloudcopy.StateUnavailable {
					t.Errorf("%s on the loopback socket: %d %s (%v)", route.path, rr.Code, rr.Body, err)
				}
			}
		}
	}
}

// requireRefusal fails the test unless rr is the console's refusal with status
// and code, in words, and not to be cached.
func requireRefusal(t *testing.T, rr *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var said struct{ Error, Message string }
	if err := json.Unmarshal(rr.Body.Bytes(), &said); err != nil || rr.Code != status || said.Error != code || said.Message == "" {
		t.Errorf("answered %d %s (%v), want %d for %q in words", rr.Code, rr.Body, err, status, code)
	}
	if got := rr.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control is %q, want no-store", got)
	}
}
