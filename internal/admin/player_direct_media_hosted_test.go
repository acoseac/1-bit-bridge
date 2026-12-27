package admin

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/directmedia/directmediafake"
)

// The hosted-tenant library hold on the console's two byte routes (backlog
// B1004 PR 3h), through the console's mux and a guard made as serve makes
// it under the switch, on the stand-in's clock.

// rewireHosted wires the console's guard as serve makes it under the hosted
// switch: beside direct media's leaves, or hold-only, direct media off.
func (p *playerDM) rewireHosted(holdOnly bool, deadline func(http.ResponseWriter) directmedia.WriteDeadline) {
	if deadline == nil {
		deadline = directmediafake.AcceptDeadline
	}
	cfg := directmedia.GuardConfig{Facts: p.facts, Polls: p.facts, Now: p.facts.Now, Hosted: true, HoldOnly: holdOnly, Deadline: deadline}
	if !holdOnly {
		cfg.Learned, cfg.Counters, cfg.LibraryRoot = p.learned, p.counters, p.root
	}
	p.srv.deps.DirectMedia = directmedia.NewGuard(cfg)
}

// playerHostedHeld puts the snapshot's hold trail on run 1, as the reader's
// confirmed polls leave it, the library held at epoch 8 for reasons where
// any are given.
func playerHostedHeld(reasons ...string) func(s *directmedia.Snapshot) {
	return func(s *directmedia.Snapshot) {
		s.HoldTrail = directmedia.HoldTrail{Seq: 1, Since: 1}
		if len(reasons) > 0 {
			s.Hold = directmediafake.Held(s.PolledAt, 8, reasons...)
		}
	}
}

// TestAHoldPlacedAfterTheFirstWriteCutsARenditionOnBothSurfaces: the
// console's half of internal/api's test of that name: under the hosted
// switch the DSD compact tier's rendition is held as an original is, played
// and cut at the next write once fair use is placed, downloaded whole once a
// lapse alone is placed, and cut once fair use is placed beside the lapse.
func TestAHoldPlacedAfterTheFirstWriteCutsARenditionOnBothSurfaces(t *testing.T) {
	const size = 256 << 10 // eight writes of 32 KiB
	for _, c := range []struct {
		name, route string
		reasons     []string
		cut         bool
	}{
		{"a rendition played, fair use placed", "/api/player/audio", []string{"fair_use"}, true},
		{"a rendition downloaded, a lapse placed", "/api/player/download", []string{"lapsed"}, false},
		{"a rendition downloaded, fair use placed beside a lapse", "/api/player/download", []string{"fair_use", "lapsed"}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newPlayerDM(t, directmediafake.ConnDeadline)
			cfg := p.srv.deps.CfgHolder.Load()
			sidecar := filepath.Join(cfg.Upscale.EffectiveVariantsDir(cfg.DataDir), "Artist", "Album", "01."+playerDMCompact+".flac")
			if _, err := os.Stat(sidecar); err != nil {
				t.Fatal(err)
			}
			writePlayerGoldenFile(t, sidecar, playerGoldenBytes(size, 3))
			p.rewireHosted(false, directmediafake.ConnDeadline)
			p.set(playerHostedHeld())
			conn := directmediafake.NewConn(p.facts)
			conn.Hold()
			req := httptest.NewRequest(http.MethodGet, c.route+"?path="+playerDMSmall+"&variant="+playerDMCompact, nil)
			req.RemoteAddr = "127.0.0.1:1"
			req.Host = testConsoleHost
			done := directmediafake.ServeAsync(p.srv.Handler(), conn, req)
			receiveWithin(t, conn.Entered(), "the first write")
			if !conn.Let(20 * time.Second) {
				t.Fatal("the first write was not let go")
			}
			receiveWithin(t, conn.Entered(), "the write the hold is placed under")
			p.set(playerHostedHeld(c.reasons...))
			conn.Unhold()
			if !conn.Let(20 * time.Second) {
				t.Fatal("the write under the hold was not let go")
			}
			v := receiveWithin(t, done, "the handler's end")
			switch {
			case c.cut && (v != http.ErrAbortHandler || conn.Writes() != 2 || len(conn.Body()) != 64<<10):
				t.Errorf("ended with %v after %d writes and %d bytes, want it cut at its third write", v, conn.Writes(), len(conn.Body()))
			case !c.cut && (v != nil || len(conn.Body()) != size):
				t.Errorf("ended with %v and %d bytes, want it whole", v, len(conn.Body()))
			}
		})
	}
}

// TestAnUnconfirmedHostedHoldRefusesEveryRequestOfTheLibrary: the console's
// half of internal/api's test of that name: an active library hold past its
// confirmation's bound, or past its file's validUntil, refuses a
// not-migrated original, a rendition and an eligible original alike on both
// routes, 503 policy_unavailable with no scope, a GET, a ranged GET and a
// HEAD.
func TestAnUnconfirmedHostedHoldRefusesEveryRequestOfTheLibrary(t *testing.T) {
	p := newPlayerDM(t, nil)
	p.rewireHosted(false, nil)
	for _, class := range []struct {
		name, query string
		change      func(s *directmedia.Snapshot)
	}{
		{"a not-migrated original", "?path=" + playerDMSmall, func(s *directmedia.Snapshot) {
			s.Marker = directmedia.MarkerReading{State: directmedia.MigrationLocal}
		}},
		{"a rendition", "?path=" + playerDMSmall + "&variant=" + playerDMCompact, nil},
		{"an eligible original", "?path=" + playerDMSmall, nil},
	} {
		for _, stale := range []struct {
			name    string
			change  func(s *directmedia.Snapshot)
			advance time.Duration
		}{
			{"past its confirmation's bound", nil, directmedia.ConfirmBound + time.Millisecond},
			{"past its file's validUntil", func(s *directmedia.Snapshot) { s.Hold.ValidUntil = s.PolledAt.Add(time.Second) }, 2 * time.Second},
		} {
			for _, route := range []string{"/api/player/audio", "/api/player/download"} {
				for _, q := range []struct {
					method string
					header map[string]string
				}{{http.MethodGet, nil}, {http.MethodGet, map[string]string{"Range": "bytes=0-9"}}, {http.MethodHead, nil}} {
					p.set(func(s *directmedia.Snapshot) {
						playerHostedHeld()(s)
						for _, f := range []func(*directmedia.Snapshot){class.change, stale.change} {
							if f != nil {
								f(s)
							}
						}
					})
					p.facts.Advance(stale.advance)
					w := p.get(q.method, route+class.query, q.header)
					if w.Code != http.StatusServiceUnavailable || w.Header().Get("X-Onebit-Error-Code") != "policy_unavailable" ||
						w.Header().Get("X-Onebit-Error-Scope") != "" {
						t.Errorf("%s, the hold %s: %s %s answered %d, code %q, scope %q", class.name, stale.name, q.method, route,
							w.Code, w.Header().Get("X-Onebit-Error-Code"), w.Header().Get("X-Onebit-Error-Scope"))
					}
				}
			}
		}
	}
}

// TestARelayedUpstreamErrorLosesTheBridgesErrorHeadersUnderTheHostedSwitch:
// the console's half of internal/api's test of that name: the hold-only
// guard strips an upstream's two error headers from its relayed answer, its
// status and body kept, and a routed track is served under a held library.
func TestARelayedUpstreamErrorLosesTheBridgesErrorHeadersUnderTheHostedSwitch(t *testing.T) {
	p := newPlayerDM(t, nil)
	p.rewireHosted(true, nil)
	p.set(playerHostedHeld("fair_use"))
	w := p.get(http.MethodGet, "/api/player/download?path=Upstream/refused.flac", nil)
	if w.Code != http.StatusForbidden || !bytes.Contains(w.Body.Bytes(), []byte("held upstream")) {
		t.Fatalf("the relay answered %d %q, want the upstream's 403 and body", w.Code, w.Body.Bytes())
	}
	if code, scope := w.Header().Get("X-Onebit-Error-Code"), w.Header().Get("X-Onebit-Error-Scope"); code != "" || scope != "" {
		t.Errorf("the relayed answer carries the bridge's headers: code %q, scope %q", code, scope)
	}
	if w := p.get(http.MethodGet, "/api/player/audio?path=Upstream/ok.flac", nil); w.Code != http.StatusOK {
		t.Errorf("a routed track under a held library answered %d, want it served", w.Code)
	}
}

// TestTheConsoleKeepsTheBaseRenditionAlphabetUnderTheHostedSwitchAlone:
// beside the direct-media fixture, whose guard takes /v1/media-url's alphabet,
// the hold-only guard keeps the console's own: an id only the wide one takes
// is 400 bad_request on both routes, before any lookup. The DSD compact tier's
// id is in both (B1845), and a held library refuses that copy as its original.
func TestTheConsoleKeepsTheBaseRenditionAlphabetUnderTheHostedSwitchAlone(t *testing.T) {
	p := newPlayerDM(t, nil)
	routes := []string{"/api/player/audio", "/api/player/download"}
	want := func(variant string, status int, code string) {
		t.Helper()
		for _, route := range routes {
			w := p.get(http.MethodGet, route+"?path="+playerDMSmall+"&variant="+variant, nil)
			if got := w.Header().Get("X-Onebit-Error-Code"); w.Code != status || got != code {
				t.Errorf("%s of the rendition %q answered %d, code %q, want %d %q", route, variant, w.Code, got, status, code)
			}
		}
	}
	const wideAlone = "optimized-dsd-dsd-v2-44100-16"
	want(wideAlone, http.StatusNotFound, "not_found")
	p.rewireHosted(true, nil)
	p.set(playerHostedHeld())
	want(wideAlone, http.StatusBadRequest, "bad_request")
	p.set(playerHostedHeld("fair_use"))
	want("", http.StatusForbidden, "library_held")
	want(playerDMCompact, http.StatusForbidden, "library_held")
}
