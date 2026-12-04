package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/directmedia/directmediafake"
)

// The hosted-tenant library hold on /v1/read and /v1/download (backlog B1004
// PR 3h), through Handler() and a guard made as serve makes it under the
// switch, on the fixture's clock.

// rewireHosted wires the fixture's guard as serve makes it under the hosted
// switch: beside direct media's leaves, or hold-only, direct media off.
func (fx *dmFixture) rewireHosted(holdOnly bool, deadline func(http.ResponseWriter) directmedia.WriteDeadline) {
	if deadline == nil {
		deadline = fx.facts.WallDeadline
	}
	cfg := directmedia.GuardConfig{Facts: fx.facts, Polls: fx.facts, Now: fx.facts.Now, Hosted: true, HoldOnly: holdOnly, Deadline: deadline}
	if !holdOnly {
		cfg.Learned, cfg.Counters, cfg.LibraryRoot = fx.learned, fx.counters, fx.r2
	}
	fx.srv.WithDirectMedia(directmedia.NewGuard(cfg))
}

// onRun puts the snapshot's hold trail on run 1, as the reader's polls that
// confirmed its hold leave it.
func onRun(s *directmedia.Snapshot) { s.HoldTrail = directmedia.HoldTrail{Seq: 1, Since: 1} }

// hostedHeld is onRun with the library held at epoch 8 for reasons.
func hostedHeld(reasons ...string) func(s *directmedia.Snapshot) {
	return func(s *directmedia.Snapshot) {
		onRun(s)
		heldBy(reasons...)(s)
	}
}

// TestAHoldPlacedAfterTheFirstWriteCutsARenditionOnBothSurfaces: under the
// hosted switch a rendition is held as an original is. Its playback read,
// a hold placed while its second write is in the transport, is cut at the
// next write; its download goes on whole where a lapse alone is placed, and
// is cut where fair use is placed beside the lapse. The console's surface is
// internal/admin's test of the same name.
func TestAHoldPlacedAfterTheFirstWriteCutsARenditionOnBothSurfaces(t *testing.T) {
	const size = 256 << 10 // eight writes of 32 KiB
	for _, c := range []struct {
		name, target, rng string
		status            int
		reasons           []string
		cut               bool
	}{
		{"a rendition read, fair use placed", "/v1/read?path=" + dmSmall + "&variant=" + dmVariant, "bytes=0-262143",
			http.StatusPartialContent, []string{"fair_use"}, true},
		{"a rendition downloaded, a lapse placed", "/v1/download?path=" + dmSmall + "&variant=" + dmVariant, "",
			http.StatusOK, []string{"lapsed"}, false},
		{"a rendition downloaded, fair use placed beside a lapse", "/v1/download?path=" + dmSmall + "&variant=" + dmVariant, "",
			http.StatusOK, []string{"fair_use", "lapsed"}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx := newDMFixture(t, directmediafake.ConnDeadline)
			writeGoldenFile(t, filepath.Join(fx.dir, "variants", "small.flac"), goldenBytes(size, 3))
			fx.rewireHosted(false, directmediafake.ConnDeadline)
			fx.set(onRun)
			conn := directmediafake.NewConn(fx.facts)
			conn.Hold()
			req := httptest.NewRequest(http.MethodGet, c.target, nil)
			req.Header.Set("Authorization", "Bearer "+fx.token)
			req.Header.Set("X-Client-Version", "2.4")
			if c.rng != "" {
				req.Header.Set("Range", c.rng)
			}
			done := directmediafake.ServeAsync(fx.srv.Handler(), conn, req)
			within(t, conn.Entered(), "the first write")
			if !conn.Let(guardWait) {
				t.Fatal("the first write was not let go")
			}
			within(t, conn.Entered(), "the write the hold is placed under")
			fx.set(hostedHeld(c.reasons...))
			conn.Unhold()
			if !conn.Let(guardWait) {
				t.Fatal("the write under the hold was not let go")
			}
			v := within(t, done, "the handler's end")
			switch {
			case c.cut && (v != http.ErrAbortHandler || conn.Writes() != 2 || len(conn.Body()) != 64<<10):
				t.Errorf("ended with %v after %d writes and %d bytes, want it cut at its third write", v, conn.Writes(), len(conn.Body()))
			case !c.cut && (v != nil || len(conn.Body()) != size):
				t.Errorf("ended with %v and %d bytes, want it whole", v, len(conn.Body()))
			}
			if conn.Status() != c.status {
				t.Errorf("the status was %d, want %d", conn.Status(), c.status)
			}
		})
	}
}

// TestAnUnconfirmedHostedHoldRefusesEveryRequestOfTheLibrary: under the
// hosted switch an active library hold whose confirmation is past its bound,
// or whose file's validUntil has passed, refuses a not-migrated original, a
// rendition and an eligible original alike, 503 policy_unavailable with no
// scope, on a GET, a ranged GET and a HEAD of both routes.
func TestAnUnconfirmedHostedHoldRefusesEveryRequestOfTheLibrary(t *testing.T) {
	fx := newDMFixture(t, nil)
	fx.rewireHosted(false, nil)
	ranged := map[string]string{"Range": "bytes=0-9"}
	for _, class := range []struct {
		name, query string
		change      func(s *directmedia.Snapshot)
	}{
		{"a not-migrated original", "?path=" + dmSmall, func(s *directmedia.Snapshot) {
			s.Marker = directmedia.MarkerReading{State: directmedia.MigrationLocal}
		}},
		{"a rendition", "?path=" + dmSmall + "&variant=" + dmVariant, nil},
		{"an eligible original", "?path=" + dmSmall, nil},
	} {
		for _, stale := range []struct {
			name    string
			change  func(s *directmedia.Snapshot)
			advance time.Duration
		}{
			{"past its confirmation's bound", nil, directmedia.ConfirmBound + time.Millisecond},
			{"past its file's validUntil", func(s *directmedia.Snapshot) { s.Hold.ValidUntil = s.PolledAt.Add(time.Second) }, 2 * time.Second},
		} {
			for _, q := range []dmRequest{
				{target: "/v1/read" + class.query, header: ranged},
				{target: "/v1/download" + class.query},
				{target: "/v1/download" + class.query, header: ranged},
				{method: http.MethodHead, target: "/v1/read" + class.query, header: ranged},
				{method: http.MethodHead, target: "/v1/download" + class.query},
			} {
				fx.set(func(s *directmedia.Snapshot) {
					onRun(s)
					for _, f := range []func(*directmedia.Snapshot){class.change, stale.change} {
						if f != nil {
							f(s)
						}
					}
				})
				fx.facts.Advance(stale.advance)
				resp, _ := fx.do(q)
				if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("X-Onebit-Error-Code") != "policy_unavailable" ||
					resp.Header.Get("X-Onebit-Error-Scope") != "" {
					t.Errorf("%s, the hold %s: %s %s answered %d, code %q, scope %q", class.name, stale.name, q.method, q.target,
						resp.StatusCode, resp.Header.Get("X-Onebit-Error-Code"), resp.Header.Get("X-Onebit-Error-Scope"))
				}
			}
		}
	}
}

// TestARelayedUpstreamErrorLosesTheBridgesErrorHeadersUnderTheHostedSwitch:
// the hold-only guard of the hosted switch alone strips an upstream's two
// error headers from its relayed answer as direct media's does, its status
// and body kept: a routed track is never held, and an upstream's hold is
// never this bridge's.
func TestARelayedUpstreamErrorLosesTheBridgesErrorHeadersUnderTheHostedSwitch(t *testing.T) {
	fx := newDMFixture(t, nil)
	fx.rewireHosted(true, nil)
	fx.set(hostedHeld("fair_use"))
	resp, body := fx.do(dmRequest{target: "/v1/download?path=Upstream/refused.flac"})
	if resp.StatusCode != http.StatusForbidden || !bytes.Contains(body, []byte("held upstream")) {
		t.Fatalf("the relay answered %d %q, want the upstream's 403 and body", resp.StatusCode, body)
	}
	if code, scope := resp.Header.Get("X-Onebit-Error-Code"), resp.Header.Get("X-Onebit-Error-Scope"); code != "" || scope != "" {
		t.Errorf("the relayed answer carries the bridge's headers: code %q, scope %q", code, scope)
	}
	if resp, _ := fx.do(dmRequest{target: "/v1/download?path=Upstream/ok.flac"}); resp.StatusCode != http.StatusOK {
		t.Errorf("a routed track under a held library answered %d, want it served", resp.StatusCode)
	}
}
