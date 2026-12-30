package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/directmedia/directmediafake"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// POST /v1/media-url (backlog B1004 PR 3c) through Server.Handler(), the
// chain production runs, over the direct-media fixture, its resolver on in
// the boot config the server was built with: every case here is answered
// without the signer, or where it would be asked, with none listening at its
// socket (media_url_linux_test.go asks a fake one).

// mediaURLHost is the capability host the fixture's settings name.
const mediaURLHost = "media.example"

// resolverOn sets a fixture's boot config to direct media on with its
// resolver, its library root R2, the signer at socket and every other
// direct-media setting one that can run.
func resolverOn(socket string, uid int) func(cfg *config.Config) {
	return func(cfg *config.Config) {
		cfg.DirectMedia = config.DirectMediaConfig{Enabled: true, ResolverEnabled: true, LibraryRoot: cfg.LibraryRoots[0],
			StateDir: "/srv/state", MetricsSocket: "/run/b1004/m.sock", SignerSocket: socket, SignerUID: &uid,
			CapabilityHost: mediaURLHost}
	}
}

// newResolverFixture is the direct-media fixture with its resolver on and no
// signer listening.
func newResolverFixture(t *testing.T) *dmFixture {
	t.Helper()
	return newDMFixtureWith(t, nil, resolverOn("/run/b1004-none/signer.sock", 4242))
}

// mediaURLAnswer is a 200's answer.
type mediaURLAnswer struct {
	Delivery      string `json:"delivery"`
	Reason        string `json:"reason"`
	URL           string `json:"url"`
	ExpiresAt     string `json:"expiresAt"`
	Size          int64  `json:"size"`
	ObjectVersion string `json:"objectVersion"`
	ETag          string `json:"etag"`
}

// resolve sends POST /v1/media-url with body as the fixture's app.
func (fx *dmFixture) resolve(body string) (*http.Response, []byte) {
	fx.t.Helper()
	return fx.do(dmRequest{method: http.MethodPost, target: "/v1/media-url", body: body})
}

// wantBridge asserts a 200 bridge answer with reason.
func wantBridge(t *testing.T, resp *http.Response, body []byte, reason string) {
	t.Helper()
	var a mediaURLAnswer
	if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &a) != nil || a.Delivery != "bridge" || a.Reason != reason {
		t.Errorf("answered %d %s, want 200 bridge %s", resp.StatusCode, body, reason)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control %q, want no-store", got)
	}
}

// wantRouteError asserts an error answer of status and code, its
// X-Onebit-Error-Code the body's error.
func wantRouteError(t *testing.T, resp *http.Response, body []byte, status int, code string) {
	t.Helper()
	var e ErrorResponse
	_ = json.Unmarshal(body, &e)
	if resp.StatusCode != status || e.Error != code || resp.Header.Get(directmedia.HeaderErrorCode) != code {
		t.Errorf("answered %d %s with X-Onebit-Error-Code %q, want %d %s", resp.StatusCode, body,
			resp.Header.Get(directmedia.HeaderErrorCode), status, code)
	}
}

// healthFeatures is /v1/health's features.
func (fx *dmFixture) healthFeatures() []string {
	fx.t.Helper()
	_, body := fx.do(dmRequest{target: "/v1/health"})
	var h struct{ Features []string }
	if err := json.Unmarshal(body, &h); err != nil {
		fx.t.Fatal(err)
	}
	return h.Features
}

// TestTheMediaURLRouteAnswersEverySettingWithItsCode: the route's errors in
// direct media's three settings (off; on with the resolver off; the
// resolver on), each with X-Onebit-Error-Code: 401 in all three, 404
// direct_media_not_supported until the resolver is on, and the twin's 405
// with Allow: POST in all three, a HEAD's header alone; with the resolver on
// the route answers and directMediaV1 is advertised, never before.
func TestTheMediaURLRouteAnswersEverySettingWithItsCode(t *testing.T) {
	for _, c := range []struct {
		name     string
		set      func(*config.Config)
		guard    bool
		resolves bool
	}{
		{"direct media off", nil, false, false},
		{"direct media on, the resolver off", func(cfg *config.Config) {
			resolverOn("/run/b1004-none/signer.sock", 4242)(cfg)
			cfg.DirectMedia.ResolverEnabled = false
		}, true, false},
		{"the resolver on", resolverOn("/run/b1004-none/signer.sock", 4242), true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx := newDMFixtureWith(t, nil, c.set)
			if !c.guard {
				fx.srv.WithDirectMedia(nil)
			}
			resp, body := fx.do(dmRequest{method: http.MethodPost, target: "/v1/media-url", noAuth: true, body: `{"path":"R2/Artist/Album/01.flac"}`})
			wantRouteError(t, resp, body, http.StatusUnauthorized, "unauthorized")
			resp, body = fx.resolve(`{"path":"Upstream/ok.flac"}`)
			if c.resolves {
				wantBridge(t, resp, body, "non_r2_source")
			} else {
				wantRouteError(t, resp, body, http.StatusNotFound, "direct_media_not_supported")
			}
			for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
				resp, body = fx.do(dmRequest{method: method, target: "/v1/media-url"})
				wantRouteError(t, resp, body, http.StatusMethodNotAllowed, "method_not_allowed")
				if got := resp.Header.Get("Allow"); got != http.MethodPost {
					t.Errorf("%s: Allow %q, want POST", method, got)
				}
			}
			resp, body = fx.do(dmRequest{method: http.MethodHead, target: "/v1/media-url", noAuth: true})
			if resp.StatusCode != http.StatusMethodNotAllowed || len(body) != 0 ||
				resp.Header.Get(directmedia.HeaderErrorCode) != "method_not_allowed" {
				t.Errorf("HEAD answered %d with %d bytes and X-Onebit-Error-Code %q", resp.StatusCode, len(body),
					resp.Header.Get(directmedia.HeaderErrorCode))
			}
			if got := slices.Contains(fx.healthFeatures(), "directMediaV1"); got != c.resolves {
				t.Errorf("directMediaV1 advertised %v, want %v", got, c.resolves)
			}
		})
	}
}

// TestDirectMediaV1IsAdvertisedOnlyWhileTheResolverIsOn: the key follows the
// resolver as the boot config reads it: not with direct media on and the
// resolver off or set to a value that does not parse (white space alone
// included), where the route is 404 and the signer never asked; and with the
// resolver on, whether or not its signer's settings can run.
func TestDirectMediaV1IsAdvertisedOnlyWhileTheResolverIsOn(t *testing.T) {
	for _, c := range []struct {
		name, resolver string
		signer         bool
		want           bool
	}{
		{"the resolver off", "false", true, false},
		{"the resolver set to a word", "maybe", true, false},
		{"the resolver set to white space", "  ", true, false},
		{"the resolver on", "true", true, true},
		{"the resolver on beside a signer that cannot run", "true", false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "bridge.yaml")
			root := filepath.Join(dir, "Music")
			if err := os.MkdirAll(root, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("libraryRoots:\n  - "+root+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("BRIDGE_DIRECT_MEDIA_ENABLED", "true")
			t.Setenv("BRIDGE_DIRECT_MEDIA_RESOLVER_ENABLED", c.resolver)
			t.Setenv("BRIDGE_DIRECT_MEDIA_STATE_DIR", filepath.Join(dir, "state"))
			t.Setenv("BRIDGE_DIRECT_MEDIA_LIBRARY_ROOT", root)
			t.Setenv("BRIDGE_DIRECT_MEDIA_METRICS_SOCKET", "/run/b1004/m.sock")
			t.Setenv("BRIDGE_DIRECT_MEDIA_SIGNER_SOCKET", "/run/b1004-none/signer.sock")
			t.Setenv("BRIDGE_DIRECT_MEDIA_CAPABILITY_HOST", mediaURLHost)
			t.Setenv("BRIDGE_DIRECT_MEDIA_SIGNER_UID", "4242")
			if !c.signer {
				t.Setenv("BRIDGE_DIRECT_MEDIA_SIGNER_UID", " ")
			}
			cfg, err := config.Load(path)
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			f := directmediafake.NewFacts(now, dmSnapshot(now))
			srv := New(cfg, nil, nil, "AB:CD").WithDirectMedia(directmedia.NewGuard(directmedia.GuardConfig{Facts: f, Polls: f, Now: f.Now}))
			rr := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/v1/health", nil))
			var h struct{ Features []string }
			if err := json.Unmarshal(rr.Body.Bytes(), &h); err != nil {
				t.Fatal(err)
			}
			if got := slices.Contains(h.Features, "directMediaV1"); got != c.want {
				t.Errorf("directMediaV1 advertised %v, want %v", got, c.want)
			}
		})
	}
}

// TestAMediaURLBodyTheRouteDoesNotTakeIsBadRequest: each body the route
// refuses before anything else is 400 bad_request with its code: not JSON,
// past 4 KiB, a second value after the object, a member it does not know
// (a tenant, a bucket, a key and a lifetime among them), a path missing or
// not a string.
func TestAMediaURLBodyTheRouteDoesNotTakeIsBadRequest(t *testing.T) {
	fx := newResolverFixture(t)
	for _, body := range []string{
		`not json`, `null`, `[]`, `"R2/x.flac"`, `{"path":"R2/Artist/Album/01.flac"`,
		`{"path":"R2/Artist/Album/01.flac","pad":"` + strings.Repeat("x", 4<<10) + `"}`,
		`{"path":"R2/Artist/Album/01.flac"} {}`, `{"path":"R2/Artist/Album/01.flac"}x`,
		`{"path":"R2/Artist/Album/01.flac","other":1}`,
		`{"path":"R2/Artist/Album/01.flac","tenant":"t"}`, `{"path":"R2/Artist/Album/01.flac","bucket":"b"}`,
		`{"path":"R2/Artist/Album/01.flac","key":"k"}`, `{"path":"R2/Artist/Album/01.flac","lifetime":600}`,
		`{}`, `{"variant":null}`, `{"path":null}`, `{"path":7}`, `{"path":["R2/x.flac"]}`,
	} {
		resp, answer := fx.resolve(body)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("body %.60q answered %d %s", body, resp.StatusCode, answer)
			continue
		}
		wantRouteError(t, resp, answer, http.StatusBadRequest, "bad_request")
	}
	resp, answer := fx.resolve(`{"path":"Upstream/ok.flac"}` + strings.Repeat(" ", 2<<10))
	wantBridge(t, resp, answer, "non_r2_source")
}

// TestAVariantTheRouteDoesNotTakeIsInvalidVariant: a variant there and not
// null that is not 1 to 128 bytes of [a-z0-9-], a value of another type
// included, is 400 invalid_variant, decided before the routing table and the
// path; a well-formed id of no rendition is the download's 404.
func TestAVariantTheRouteDoesNotTakeIsInvalidVariant(t *testing.T) {
	fx := newResolverFixture(t)
	for _, v := range []string{`1`, `true`, `{}`, `[]`, `""`, `"` + strings.Repeat("a", 129) + `"`, `"Optimized"`, `"a_b"`, `"a b"`} {
		resp, body := fx.resolve(`{"path":"Upstream/ok.flac","variant":` + v + `}`)
		wantRouteError(t, resp, body, http.StatusBadRequest, "invalid_variant")
	}
	resp, body := fx.resolve(`{"path":"Nowhere/x.flac","variant":"` + strings.Repeat("a", 128) + `"}`)
	wantRouteError(t, resp, body, http.StatusBadRequest, "invalid_path")
	resp, body = fx.resolve(`{"path":"R2/Artist/Album/small.flac","variant":"optimized-v9-1-1"}`)
	wantRouteError(t, resp, body, http.StatusNotFound, "variant_not_found")
}

// TestEachPathTheRouteCannotResolveIsItsCode: serveFile's validation with
// the route's codes: a malformed path and one that names no root 400
// invalid_path, nothing there 404 not_found, a directory 400 invalid_path,
// and a resolution that fails otherwise 500 internal.
func TestEachPathTheRouteCannotResolveIsItsCode(t *testing.T) {
	fx := newResolverFixture(t)
	for path, want := range map[string][2]any{
		"R2/../../x.flac":                    {http.StatusBadRequest, "invalid_path"},
		"Nowhere/x.flac":                     {http.StatusBadRequest, "invalid_path"},
		"R2/Artist/Album/02.flac":            {http.StatusNotFound, "not_found"},
		"R2/Artist/Album":                    {http.StatusBadRequest, "invalid_path"},
		"R2/Artist/Album/a.iso/Track 01.dsf": {http.StatusNotFound, "not_found"},
	} {
		resp, body := fx.resolve(`{"path":` + strconvQuote(path) + `}`)
		wantRouteError(t, resp, body, want[0].(int), want[1].(string))
	}
}

// strconvQuote is s as a JSON string.
func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// TestARenditionIsAnsweredFromTheBridgeWithNoSigner: a rendition is the
// bridge's own file, answered bridge local_variant from the classifier, with
// no policy taken and with the library held, the signer and the routing
// table asked nothing; its
// lookup and freshness are the download's own: a stale one is 410
// variant_stale and the bridge is told so it renders it again, and one whose
// file is gone is 410 variant_missing_on_disk with its row kept and no
// event, where a download would reap it.
func TestARenditionIsAnsweredFromTheBridgeWithNoSigner(t *testing.T) {
	fx := newResolverFixture(t)
	deleter := &stubVariantDeleter{}
	fx.srv.WithVariantDeleter(deleter)
	var told []string
	fx.srv.WithStaleRendition(func(_ context.Context, path, id string, _ os.FileInfo) { told = append(told, path+"|"+id) })
	routing := &countingRouting{inner: fx.srv.upnpRouting}
	fx.srv.WithUPnPRouting(routing)
	rendition := `{"path":"` + dmSmall + `","variant":"` + dmVariant + `"}`
	for name, set := range map[string]func(*directmedia.Snapshot){
		"a policy current": nil,
		"no policy taken":  func(s *directmedia.Snapshot) { s.Policy = directmedia.PolicyReading{State: directmedia.PolicyNone} },
		"a held library":   heldBy("fair_use"),
	} {
		fx.set(set)
		resp, body := fx.resolve(rendition)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s: %d %s", name, resp.StatusCode, body)
		}
		wantBridge(t, resp, body, "local_variant")
	}
	if routing.asked != 0 {
		t.Errorf("a rendition asked the routing table %d times", routing.asked)
	}
	fx.set(nil)
	sidecar := filepath.Join(fx.dir, "variants", "small.flac")
	if err := os.Remove(sidecar); err != nil {
		t.Fatal(err)
	}
	resp, body := fx.resolve(rendition)
	wantRouteError(t, resp, body, http.StatusGone, "variant_missing_on_disk")
	if len(deleter.deletes) != 0 {
		t.Errorf("the route reaped %v", deleter.deletes)
	}
	writeGoldenFile(t, filepath.Join(fx.r2, "Artist", "Album", "small.flac"), goldenBytes(dmSmallLen+1, 9))
	resp, body = fx.resolve(rendition)
	wantRouteError(t, resp, body, http.StatusGone, "variant_stale")
	if len(told) != 1 || told[0] != dmSmall+"|"+dmVariant {
		t.Errorf("the stale rendition's hook was told %v", told)
	}
}

// TestAHostedRenditionIsJudgedByTheLibraryHoldFirst: under the hosted
// switch a rendition is judged by the library hold before anything else, as
// playback: active, bridge local_variant; held (a lapse alone included) or
// being deleted, 403 library_held with the library scope; a hold that cannot
// be read or is unconfirmed, 503 policy_unavailable; a routed track is never
// held.
func TestAHostedRenditionIsJudgedByTheLibraryHoldFirst(t *testing.T) {
	fx := newResolverFixture(t)
	fx.srv.WithDirectMedia(directmedia.NewGuard(directmedia.GuardConfig{Facts: fx.facts, Polls: fx.facts, Now: fx.facts.Now,
		Learned: fx.learned, Counters: fx.counters, LibraryRoot: fx.r2, Deadline: fx.facts.WallDeadline, Hosted: true}))
	rendition := `{"path":"` + dmSmall + `","variant":"` + dmVariant + `"}`
	for _, c := range []struct {
		name   string
		set    func(*directmedia.Snapshot)
		status int
		code   string
	}{
		{"active", nil, http.StatusOK, ""},
		{"held", heldBy("fair_use"), http.StatusForbidden, "library_held"},
		{"held for a lapse alone", heldBy("lapsed"), http.StatusForbidden, "library_held"},
		{"being deleted", func(s *directmedia.Snapshot) { s.Hold.State = directmedia.HoldDeleting }, http.StatusForbidden, "library_held"},
		{"a hold that cannot be read", func(s *directmedia.Snapshot) {
			s.Hold = directmedia.Hold{State: directmedia.HoldUnknown, Reason: directmedia.ReasonMissing}
		}, http.StatusServiceUnavailable, "policy_unavailable"},
		{"unconfirmed", func(s *directmedia.Snapshot) { s.Hold.CheckedAt = s.Hold.CheckedAt.Add(-2 * directmedia.ConfirmBound) },
			http.StatusServiceUnavailable, "policy_unavailable"},
	} {
		fx.set(c.set)
		resp, body := fx.resolve(rendition)
		if c.status == http.StatusOK {
			wantBridge(t, resp, body, "local_variant")
		} else {
			wantRouteError(t, resp, body, c.status, c.code)
		}
		if scope := resp.Header.Get(directmedia.HeaderErrorScope); (c.code == "library_held") != (scope == directmedia.ScopeLibrary) {
			t.Errorf("%s: X-Onebit-Error-Scope %q", c.name, scope)
		}
		resp, body = fx.resolve(`{"path":"Upstream/ok.flac"}`)
		wantBridge(t, resp, body, "non_r2_source")
	}
}

// TestTheResolverAnswersTheClassifiersBridgeRowsItself: an original the
// classifier classes before the policy's eligibility is answered bridge
// with its class's reason, the signer asked nothing (none listens): a local,
// copying or verified marker not_migrated, a file outside the mount and a
// routed track non_r2_source, a rollback by the policy or by a fact above it
// operator_rollback, a publication the policy lists publication_pending;
// and the library hold refuses an eligible original first, 403 library_held
// with the scope, or 503 where it cannot be read or is unconfirmed.
func TestTheResolverAnswersTheClassifiersBridgeRowsItself(t *testing.T) {
	fx := newResolverFixture(t)
	original := `{"path":"` + dmBig + `"}`
	marker := func(m directmedia.Migration) func(*directmedia.Snapshot) {
		return func(s *directmedia.Snapshot) { s.Marker = directmedia.MarkerReading{State: m} }
	}
	for _, c := range []struct {
		name, body string
		set        func(*directmedia.Snapshot)
		reason     string
	}{
		{"a local marker", original, marker(directmedia.MigrationLocal), "not_migrated"},
		{"a copying marker", original, marker(directmedia.MigrationCopying), "not_migrated"},
		{"a verified marker", original, marker(directmedia.MigrationVerified), "not_migrated"},
		{"a file outside the mount", `{"path":"` + dmOutside + `"}`, heldBy("fair_use"), "non_r2_source"},
		{"a routed track", `{"path":"Upstream/ok.flac","variant":null}`, heldBy("fair_use"), "non_r2_source"},
		{"a rollback by the policy", original, func(s *directmedia.Snapshot) { s.Policy.Taken.DeliveryMode = directmedia.DeliveryBridge }, "operator_rollback"},
		{"a publication listed", original, func(s *directmedia.Snapshot) {
			s.Policy.Taken.PublicationPending = []directmedia.Representation{{Path: "Artist/Album/01.flac"}}
		}, "publication_pending"},
	} {
		fx.set(c.set)
		resp, body := fx.resolve(c.body)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s: %d %s", c.name, resp.StatusCode, body)
			continue
		}
		wantBridge(t, resp, body, c.reason)
	}
	for _, c := range []struct {
		name   string
		set    func(*directmedia.Snapshot)
		status int
		code   string
	}{
		{"held", heldBy("fair_use"), http.StatusForbidden, "library_held"},
		{"being deleted", func(s *directmedia.Snapshot) { s.Hold.State = directmedia.HoldDeleting }, http.StatusForbidden, "library_held"},
		{"a hold that cannot be read", func(s *directmedia.Snapshot) {
			s.Hold = directmedia.Hold{State: directmedia.HoldUnknown, Reason: directmedia.ReasonMissing}
		}, http.StatusServiceUnavailable, "policy_unavailable"},
	} {
		fx.set(c.set)
		resp, body := fx.resolve(original)
		wantRouteError(t, resp, body, c.status, c.code)
		if scope := resp.Header.Get(directmedia.HeaderErrorScope); (c.code == "library_held") != (scope == directmedia.ScopeLibrary) {
			t.Errorf("%s: X-Onebit-Error-Scope %q", c.name, scope)
		}
	}
	fx.set(heldBy("fair_use"))
	fx.learned.RecordRollback(43)
	resp, body := fx.resolve(original)
	wantBridge(t, resp, body, "operator_rollback")
	if n := fx.learned.Publications(); n != 0 {
		t.Errorf("%d publication facts recorded", n)
	}
}

// failingRouting is a routing table whose every lookup fails with err.
type failingRouting struct{ err error }

func (f failingRouting) GetUPnPRouting(context.Context, string) (*manifest.UPnPRouting, error) {
	return nil, f.err
}

// TestAMediaURLRoutingLookupThatFailsIsInternalOrAClientGone: the routing
// table asked before any stat: a lookup that fails is 500 internal, and one
// failing because the client went away is recorded 499.
func TestAMediaURLRoutingLookupThatFailsIsInternalOrAClientGone(t *testing.T) {
	fx := newResolverFixture(t)
	fx.srv.WithUPnPRouting(failingRouting{err: errors.New("the table is locked")})
	resp, body := fx.resolve(`{"path":"` + dmBig + `"}`)
	wantRouteError(t, resp, body, http.StatusInternalServerError, "internal")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	fx.srv.WithUPnPRouting(failingRouting{err: ctx.Err()})
	req := httptest.NewRequest(http.MethodPost, "/v1/media-url", strings.NewReader(`{"path":"`+dmBig+`"}`)).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+fx.token)
	rr := httptest.NewRecorder()
	fx.srv.Handler().ServeHTTP(rr, req)
	if rr.Code != statusClientClosedRequest {
		t.Errorf("a client gone answered %d, want %d", rr.Code, statusClientClosedRequest)
	}
}

// TestTheProtocolsReasonTableIsTheRoutes: PROTOCOL.md's table of the route's
// bridge answers has one row for each reason the route can give and no other:
// the reasons of the classes, and the resolver's own for a signer that gives
// no answer.
func TestTheProtocolsReasonTableIsTheRoutes(t *testing.T) {
	want := []string{"`" + directmedia.SignerUnavailable + "`"}
	for _, c := range directmedia.Classes() {
		if r := "`" + c.Reason() + "`"; c.Reason() != "" && !slices.Contains(want, r) {
			want = append(want, r)
		}
	}
	lines := specPart(t, readProtocolSpec(t), "### `POST /v1/media-url` (additive; `directMediaV1`)")
	end := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "**Errors.**") })
	if end < 0 {
		t.Fatal("the route's section has no **Errors.** paragraph after its answers")
	}
	var got []string
	for _, row := range specTable(t, specTables(t, lines[:end]), "`reason` | When | The client fetches from this bridge") {
		got = append(got, row[0])
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("PROTOCOL.md's table names the reasons\n%v, the route gives\n%v", got, want)
	}
}
