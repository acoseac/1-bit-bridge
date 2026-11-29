package admin

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/directmedia/directmediafake"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/upnpproxy"
)

// The console's two byte routes with direct media on (backlog B1004 PR 3b),
// through the console's mux, over a stand-in for the state reader on a
// clock the test moves; no sleeps.

var playerDMAt = time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

const (
	playerDMSmall   = "Artist/Album/01.flac"
	playerDMCompact = "optimized-dsd-v2-44100-16"
)

// playerDM is the console with direct media on: one root, the media host's
// mount, holding a small original with the DSD compact tier's rendition,
// and tracks routed to an upstream server.
type playerDM struct {
	srv      *Server
	root     string
	facts    *directmediafake.Facts
	learned  *directmedia.Learned
	counters *directmedia.Counters
}

// playerDMSnapshot is a direct_enabled tenant whose policy is current, its
// cutoff in force, and its library hold active at epoch 7.
func playerDMSnapshot(now time.Time) *directmedia.Snapshot {
	p := directmediafake.Policy(now, 42)
	p.LegacyCutoff = &directmedia.Cutoff{Since: now.Add(-24 * time.Hour), MinClientVersion: "2.4"}
	return directmediafake.Migrated(now, p, directmediafake.Active(now, 7))
}

func newPlayerDM(t *testing.T, deadline func(http.ResponseWriter) directmedia.WriteDeadline) *playerDM {
	t.Helper()
	srv, cfg, _ := newTestServer(t)
	st := srv.deps.Manifest
	album := filepath.Join(cfg.LibraryRoots[0], "Artist", "Album")
	if err := os.MkdirAll(album, 0o755); err != nil {
		t.Fatal(err)
	}
	original := playerGoldenBytes(8<<10, 9)
	writePlayerGoldenFile(t, filepath.Join(album, "01.flac"), original)
	if err := st.UpsertTrack(t.Context(), &manifest.Track{Path: playerDMSmall, Title: "One", Codec: "DSF",
		Size: int64(len(original)), ModTime: playerGoldenModTime}); err != nil {
		t.Fatal(err)
	}
	sidecar := filepath.Join(cfg.Upscale.EffectiveVariantsDir(cfg.DataDir), "Artist", "Album", "01."+playerDMCompact+".flac")
	if err := os.MkdirAll(filepath.Dir(sidecar), 0o755); err != nil {
		t.Fatal(err)
	}
	writePlayerGoldenFile(t, sidecar, playerGoldenBytes(512, 3))
	if err := st.UpsertVariant(t.Context(), manifest.VariantRow{SourcePath: playerDMSmall, VariantID: playerDMCompact,
		SidecarPath: sidecar, Format: "flac", SampleRate: 44100, BitsPerSample: 16, SizeBytes: 512,
		SourceMTimeNS: playerGoldenModTime.UnixNano(), SourceSize: int64(len(original))}); err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(playerGoldenUpstream))
	t.Cleanup(upstream.Close)
	u, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ok", "refused", "nonauthoritative"} {
		p := "Upstream/" + name + ".flac"
		if err := st.UpsertTrack(t.Context(), &manifest.Track{Path: p, Title: name, Size: 14, ModTime: playerGoldenModTime}); err != nil {
			t.Fatal(err)
		}
		if err := st.UpsertUPnPRouting(t.Context(), &manifest.UPnPRouting{SourcePath: p, ServerUDN: "uuid:dm", ObjectID: name,
			ResURL: "http://stored-host:8200/MediaItems/" + name + ".flac", LastSeenAt: playerGoldenModTime}); err != nil {
			t.Fatal(err)
		}
	}
	proxy := upnpproxy.New(playerGoldenHost{host: u.Host}, nil)
	srv.deps.ProxyUPnPAudio = func(w http.ResponseWriter, r *http.Request, rt *manifest.UPnPRouting) *RoutedAudioError {
		if err := proxy.Serve(r.Context(), w, r.Method, r.Header, rt); err != nil {
			return &RoutedAudioError{Status: err.Status, Code: err.Code, Message: err.Message}
		}
		return nil
	}
	p := &playerDM{srv: srv, root: cfg.LibraryRoots[0], facts: directmediafake.NewFacts(playerDMAt, playerDMSnapshot(playerDMAt))}
	p.learned = directmedia.NewLearned(p.facts.Now)
	p.counters = directmedia.NewCounters(playerDMAt)
	if deadline == nil {
		deadline = directmediafake.AcceptDeadline
	}
	srv.deps.DirectMedia = directmedia.NewGuard(directmedia.GuardConfig{Facts: p.facts, Polls: p.facts, Now: p.facts.Now,
		Learned: p.learned, Counters: p.counters, LibraryRoot: p.root, Deadline: deadline})
	return p
}

// set publishes the base state with change applied.
func (p *playerDM) set(change func(*directmedia.Snapshot)) {
	s := playerDMSnapshot(p.facts.Now())
	if change != nil {
		change(s)
	}
	p.facts.Publish(s)
}

// get is the console's answer to method target from the loopback.
func (p *playerDM) get(method, target string, header map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	req.RemoteAddr = "127.0.0.1:1"
	req.Host = testConsoleHost
	for k, v := range header {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	p.srv.Handler().ServeHTTP(w, req)
	return w
}

// TestTheConsolesByteRoutesRefuseAnEligibleOriginalOfAHeldLibrary: an
// eligible original, which the cutoff never refuses here, is played and
// downloaded under an active hold, refused 403 library_held with its code
// and the library scope under a held or deleting one, a HEAD's header
// alone, and 503 policy_unavailable, no scope, under one that cannot be
// read or is unconfirmed.
func TestTheConsolesByteRoutesRefuseAnEligibleOriginalOfAHeldLibrary(t *testing.T) {
	p := newPlayerDM(t, nil)
	for _, c := range []struct {
		name   string
		change func(*directmedia.Snapshot)
		after  time.Duration
		status int
		code   string
		scope  string
	}{
		{"active", nil, 0, http.StatusOK, "", ""},
		{"held", func(s *directmedia.Snapshot) { s.Hold = directmediafake.Held(s.PolledAt, 8, "lapsed") }, 0, http.StatusForbidden, "library_held", "library"},
		{"being deleted", func(s *directmedia.Snapshot) { s.Hold.State = directmedia.HoldDeleting }, 0, http.StatusForbidden, "library_held", "library"},
		{"unknown", func(s *directmedia.Snapshot) { s.Hold = directmedia.Hold{State: directmedia.HoldUnknown} }, 0, http.StatusServiceUnavailable, "policy_unavailable", ""},
		{"unconfirmed", nil, directmedia.ConfirmBound + time.Second, http.StatusServiceUnavailable, "policy_unavailable", ""},
	} {
		for _, route := range []string{"/api/player/audio", "/api/player/download"} {
			for _, q := range []struct {
				method string
				header map[string]string
			}{{http.MethodGet, nil}, {http.MethodGet, map[string]string{"Range": "bytes=0-99"}}, {http.MethodHead, nil}} {
				method := q.method
				t.Run(c.name+" "+method+" "+route+" "+q.header["Range"], func(t *testing.T) {
					p.facts = directmediafake.NewFacts(playerDMAt, nil)
					p.srv.deps.DirectMedia = directmedia.NewGuard(directmedia.GuardConfig{Facts: p.facts, Polls: p.facts, Now: p.facts.Now,
						Learned: p.learned, Counters: p.counters, LibraryRoot: p.root, Deadline: directmediafake.AcceptDeadline})
					p.set(c.change)
					p.facts.Advance(c.after)
					w := p.get(method, route+"?path="+playerDMSmall, q.header)
					status := c.status
					if status == http.StatusOK && q.header != nil {
						status = http.StatusPartialContent
					}
					if w.Code != status || w.Header().Get("X-Onebit-Error-Code") != c.code || w.Header().Get("X-Onebit-Error-Scope") != c.scope {
						t.Fatalf("answered %d, code %q, scope %q; want %d %q %q", w.Code, w.Header().Get("X-Onebit-Error-Code"),
							w.Header().Get("X-Onebit-Error-Scope"), status, c.code, c.scope)
					}
				})
			}
		}
	}
}

// TestTheConsolesByteRoutesServeEveryOtherClassOfAHeldLibrary: under a held
// hold, a not-migrated original, the DSD compact tier's rendition, which
// the console's player prefers for a DSD track, and a routed track are
// played as before.
func TestTheConsolesByteRoutesServeEveryOtherClassOfAHeldLibrary(t *testing.T) {
	p := newPlayerDM(t, nil)
	held := func(s *directmedia.Snapshot) { s.Hold = directmediafake.Held(s.PolledAt, 8, "fair_use") }
	for _, c := range []struct {
		name, target string
		change       func(*directmedia.Snapshot)
	}{
		{"a not-migrated original", "/api/player/audio?path=" + playerDMSmall, func(s *directmedia.Snapshot) {
			held(s)
			s.Marker = directmedia.MarkerReading{State: directmedia.MigrationCopying}
		}},
		{"the compact tier's rendition", "/api/player/audio?path=" + playerDMSmall + "&variant=" + playerDMCompact, held},
		{"the compact tier's rendition, downloaded", "/api/player/download?path=" + playerDMSmall + "&variant=" + playerDMCompact, held},
		{"a routed track", "/api/player/audio?path=Upstream/ok.flac", held},
	} {
		t.Run(c.name, func(t *testing.T) {
			p.set(c.change)
			w := p.get(http.MethodGet, c.target, nil)
			if w.Code != http.StatusOK || w.Body.Len() == 0 {
				t.Fatalf("answered %d with %d bytes, want it played", w.Code, w.Body.Len())
			}
		})
	}
}

// TestTheConsolesErrorsCarryTheirCodeWhileDirectMediaIsOn: each error the
// two routes write carries X-Onebit-Error-Code; the boundary's refusal,
// which answers before any route, carries none; an upstream's own error
// headers are taken off its relayed answer.
func TestTheConsolesErrorsCarryTheirCodeWhileDirectMediaIsOn(t *testing.T) {
	p := newPlayerDM(t, nil)
	for _, c := range []struct {
		target, code string
	}{
		{"/api/player/audio?path=Artist/Album/09.flac", "not_found"},
		{"/api/player/download?path=../outside.flac", "bad_path"},
		{"/api/player/audio?path=" + playerDMSmall + "&variant=upscaled-v1-96000-24", "not_found"},
		{"/api/player/audio?path=" + playerDMSmall + "&variant=UPPER", "bad_request"},
	} {
		if w := p.get(http.MethodGet, c.target, nil); w.Header().Get("X-Onebit-Error-Code") != c.code {
			t.Errorf("%s answered %d with X-Onebit-Error-Code %q, want %q", c.target, w.Code, w.Header().Get("X-Onebit-Error-Code"), c.code)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/api/player/audio?path="+playerDMSmall, nil)
	req.RemoteAddr = "127.0.0.1:1"
	req.Host = "attacker.example:7789"
	w := httptest.NewRecorder()
	p.srv.Handler().ServeHTTP(w, req)
	if w.Code < 400 || w.Header().Get("X-Onebit-Error-Code") != "" {
		t.Errorf("the boundary answered %d with X-Onebit-Error-Code %q, want a refusal with none", w.Code, w.Header().Get("X-Onebit-Error-Code"))
	}
	w = p.get(http.MethodGet, "/api/player/audio?path=Upstream/refused.flac", nil)
	if w.Code != http.StatusForbidden || !bytes.Contains(w.Body.Bytes(), []byte("held upstream")) ||
		w.Header().Get("X-Onebit-Error-Code") != "" || w.Header().Get("X-Onebit-Error-Scope") != "" {
		t.Errorf("the relay answered %d, code %q, scope %q; want the upstream's 403 without the two headers",
			w.Code, w.Header().Get("X-Onebit-Error-Code"), w.Header().Get("X-Onebit-Error-Scope"))
	}
}

// TestTheConsolesReplacementIsJudgedAsTheFileOpened: under a held hold, a
// file replaced between the resolution and the open is classified by the
// stat of the file opened, in both directions.
func TestTheConsolesReplacementIsJudgedAsTheFileOpened(t *testing.T) {
	pendingAt := playerGoldenModTime.Add(time.Hour)
	for _, c := range []struct {
		name          string
		first, opened time.Time
		status        int
	}{
		{"the fact's stat replaced by another", pendingAt, playerGoldenModTime, http.StatusForbidden},
		{"another stat replaced by the fact's", playerGoldenModTime, pendingAt, http.StatusOK},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newPlayerDM(t, nil)
			p.set(func(s *directmedia.Snapshot) { s.Hold = directmediafake.Held(s.PolledAt, 8, "fair_use") })
			p.learned.RecordPublication(playerDMSmall, 8<<10, pendingAt.UnixNano())
			abs := filepath.Join(p.root, "Artist", "Album", "01.flac")
			if err := os.Chtimes(abs, c.first, c.first); err != nil {
				t.Fatal(err)
			}
			p.srv.testAfterResolve = func() {
				writePlayerGoldenFile(t, abs+".new", playerGoldenBytes(8<<10, 21))
				if err := os.Chtimes(abs+".new", c.opened, c.opened); err != nil {
					t.Error(err)
				}
				if err := os.Rename(abs+".new", abs); err != nil {
					t.Error(err)
				}
			}
			if w := p.get(http.MethodGet, "/api/player/audio?path="+playerDMSmall, nil); w.Code != c.status {
				t.Fatalf("answered %d %q, want %d", w.Code, w.Body.String(), c.status)
			}
		})
	}
}

// TestAConsoleBodyIsCutWhereTheHoldIsPlaced: an eligible original the
// console plays, streaming to a transport the test holds a write at a time,
// is cut at the next write once the library is held.
func TestAConsoleBodyIsCutWhereTheHoldIsPlaced(t *testing.T) {
	p := newPlayerDM(t, directmediafake.ConnDeadline)
	abs := filepath.Join(p.root, "Artist", "Album", "01.flac")
	writePlayerGoldenFile(t, abs, playerGoldenBytes(1<<20, 9))
	conn := directmediafake.NewConn(p.facts)
	conn.Hold()
	req := httptest.NewRequest(http.MethodGet, "/api/player/audio?path="+playerDMSmall, nil)
	req.RemoteAddr = "127.0.0.1:1"
	req.Host = testConsoleHost
	done := directmediafake.ServeAsync(p.srv.Handler(), conn, req)
	receiveWithin(t, conn.Entered(), "the first write")
	p.set(func(s *directmedia.Snapshot) { s.Hold = directmediafake.Held(s.PolledAt, 8, "abuse") })
	if !conn.Let(20 * time.Second) {
		t.Fatal("the first write was not let go")
	}
	if v := receiveWithin(t, done, "the handler's end"); v != http.ErrAbortHandler {
		t.Fatalf("the handler ended with %v, want it aborted", v)
	}
	if n := conn.Writes(); n != 1 || len(conn.Body()) >= 1<<20 {
		t.Errorf("%d writes took %d bytes, want the one under the hold alone", n, len(conn.Body()))
	}
	if conn.Status() != http.StatusOK || conn.Header().Get("Content-Type") != "audio/flac" {
		t.Errorf("the cut body was a %d of %q, want the original's 200", conn.Status(), conn.Header().Get("Content-Type"))
	}
}

// receiveWithin is what ch gives within 20 s, a watchdog; the test fails
// past it.
func receiveWithin[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(20 * time.Second):
		t.Fatalf("%s did not come within 20s", what)
	}
	var zero T
	return zero
}

// consoleFlushWriter is a transport that takes a write deadline and whose
// flush answers err.
type consoleFlushWriter struct {
	*httptest.ResponseRecorder
	err error
}

func (w *consoleFlushWriter) SetWriteDeadline(time.Time) error { return nil }

func (w *consoleFlushWriter) FlushError() error { return w.err }

// TestAConsoleFlushTheDeadlineEndsCutsTheBody: an eligible original the
// console plays through its handler, the library hold admitting it, its
// end's flush ended by the write deadline through every writer of the
// console's chain: the body is cut, as a write the deadline ends is.
func TestAConsoleFlushTheDeadlineEndsCutsTheBody(t *testing.T) {
	p := newPlayerDM(t, directmedia.ResponseDeadline)
	req := httptest.NewRequest(http.MethodGet, "/api/player/audio?path="+playerDMSmall, nil)
	req.RemoteAddr = "127.0.0.1:1"
	req.Host = testConsoleHost
	w := &consoleFlushWriter{ResponseRecorder: httptest.NewRecorder(), err: os.ErrDeadlineExceeded}
	if v := receiveWithin(t, directmediafake.ServeAsync(p.srv.Handler(), w, req), "the handler's end"); v != http.ErrAbortHandler {
		t.Fatalf("the handler ended with %v after answering %d, want it aborted", v, w.Code)
	}
}

// TestAConsoleFlushThatFailsAsAClientGoneIsNoCut: the same play, its end's
// flush failing through the console's chain as a client gone away fails it,
// the library hold admitting the body: the handler returns, no cut is said,
// and the bytes its writes took stay counted, eligible.
func TestAConsoleFlushThatFailsAsAClientGoneIsNoCut(t *testing.T) {
	rec := loggingtest.Record(t)
	p := newPlayerDM(t, directmedia.ResponseDeadline)
	req := httptest.NewRequest(http.MethodGet, "/api/player/audio?path="+playerDMSmall, nil)
	req.RemoteAddr = "127.0.0.1:1"
	req.Host = testConsoleHost
	w := &consoleFlushWriter{ResponseRecorder: httptest.NewRecorder(), err: errors.New("the client went away")}
	if v := receiveWithin(t, directmediafake.ServeAsync(p.srv.Handler(), w, req), "the handler's end"); v != nil {
		t.Fatalf("the handler ended with %v after answering %d, want it returned", v, w.Code)
	}
	if got := rec.Lines("direct media: the library hold cut a body it no longer admits"); len(got) != 0 {
		t.Errorf("a cut was said: %q", got)
	}
	if got := p.counters.Bytes(directmedia.ClassEligible); got == 0 || got != uint64(w.Body.Len()) {
		t.Errorf("counted %d eligible bytes for a body of %d", got, w.Body.Len())
	}
}
