//go:build linux

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/doctor"
)

// Serve's byte routes beside its direct-media state (backlog B1004 PR 3b),
// each a real start with the variables set in the process's environment as
// the control plane sets them, over a state directory the trust check
// takes.

const dmTrack = "Artist/Album/01.flac"

// dmTrackBytes is the library's one track.
var dmTrackBytes = []byte("ONE-TRACK-BYTES-0123456789")

// shortSocketDir is a directory whose socket path stays inside sun_path,
// below the test's own temporary directory where that fits.
func shortSocketDir(t *testing.T) string {
	t.Helper()
	if dir := t.TempDir(); len(dir) < 90 {
		return dir
	}
	dir, err := os.MkdirTemp("/tmp", "b1004m")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// dmEligiblePolicy is a policy at version whose cutoff, in force, admits an
// app at 2.4: its originals are the eligible class.
func dmEligiblePolicy(version int64) map[string]any {
	p := policyFileDoc(version)
	p["legacyCutoff"] = map[string]any{"since": "2026-01-01T00:00:00Z", "minClientVersion": "2.4"}
	return p
}

// dmGet sends method target to the bridge's v1 API, as an app at 2.4.
func dmGet(t *testing.T, b *consoleBridge, method, target, token string, header map[string]string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, b.apiBase+target, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Client-Version", "2.4")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := b.phone.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, body
}

// dmConsoleGet sends GET target to the console.
func dmConsoleGet(t *testing.T, b *consoleBridge, target string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, b.adminBase+target, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := b.console.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, body
}

// dmToken mints a device token through the console.
func dmToken(t *testing.T, b *consoleBridge) string {
	t.Helper()
	mint := pairViaAdmin(t, t.Context(), b.console, b.adminBase+"/api/tokens", `{"name":"direct media"}`, http.StatusCreated, b.stderr)
	token := linkQueryItems(t, mint.PairURL)["token"]
	if token == "" {
		t.Fatalf("the pairing link carries no token: %s", mint.PairURL)
	}
	return token
}

// fillDMTrack puts the library's one track in place.
func fillDMTrack(t *testing.T) func(lib string) {
	return func(lib string) {
		p := filepath.Join(lib, filepath.FromSlash(dmTrack))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, dmTrackBytes, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestAMirrorOnlyStartServesEveryByteRouteAsBefore: the mirror on and
// direct media off, the library hold held or unreadable, serve's reader
// still reads the hold for the mirror, and polls; the four byte routes
// serve the track as before, an error carries no X-Onebit-Error-Code, and
// no metrics socket is made, its variable set.
func TestAMirrorOnlyStartServesEveryByteRouteAsBefore(t *testing.T) {
	for _, hold := range []string{"held", "unknown"} {
		t.Run("the hold "+hold, func(t *testing.T) {
			dir, trust, put := trustedStateDir(t)
			put(directmedia.MarkerFile, map[string]any{"schema": 1, "migration": "local", "since": "2026-11-24T11:00:00Z"})
			if hold == "held" {
				put(directmedia.HoldFile, holdFileDoc(1, "held", []string{"fair_use"}, 2))
			}
			setMirrorOnly(t, dir)
			socket := filepath.Join(shortSocketDir(t), "m.sock")
			t.Setenv("BRIDGE_DIRECT_MEDIA_METRICS_SOCKET", socket)
			ticks := make(chan time.Time)
			polled := make(chan *directmedia.Snapshot, 1)
			b := startConsoleBridge(t, "", fillDMTrack(t), func(o *serveOpts) {
				o.directMedia = directMediaWiring{Trust: trust, Ticks: ticks, OnPoll: func(s *directmedia.Snapshot) { polled <- s }}
			})
			token := dmToken(t, b)
			for _, c := range []struct {
				method, target string
				header         map[string]string
				status         int
			}{
				{http.MethodGet, "/v1/download?path=" + dmTrack, nil, http.StatusOK},
				{http.MethodGet, "/v1/read?path=" + dmTrack, map[string]string{"Range": "bytes=0-3"}, http.StatusPartialContent},
				{http.MethodHead, "/v1/download?path=" + dmTrack, nil, http.StatusOK},
			} {
				resp, body := dmGet(t, b, c.method, c.target, token, c.header)
				if resp.StatusCode != c.status || resp.Header.Get("X-Onebit-Error-Code") != "" {
					t.Errorf("%s %s answered %d with X-Onebit-Error-Code %q", c.method, c.target, resp.StatusCode, resp.Header.Get("X-Onebit-Error-Code"))
				}
				if c.status == http.StatusOK && c.method == http.MethodGet && string(body) != string(dmTrackBytes) {
					t.Errorf("%s served %q", c.target, body)
				}
			}
			if resp, _ := dmGet(t, b, http.MethodGet, "/v1/download?path=Artist/none.flac", token, nil); resp.StatusCode != http.StatusNotFound ||
				resp.Header.Get("X-Onebit-Error-Code") != "" {
				t.Errorf("a missing track answered %d with X-Onebit-Error-Code %q, want the 404 as before", resp.StatusCode, resp.Header.Get("X-Onebit-Error-Code"))
			}
			for _, route := range []string{"/api/player/audio", "/api/player/download"} {
				if resp, body := dmConsoleGet(t, b, route+"?path="+dmTrack); resp.StatusCode != http.StatusOK || string(body) != string(dmTrackBytes) {
					t.Errorf("%s answered %d", route, resp.StatusCode)
				}
			}
			if _, err := os.Lstat(socket); !os.IsNotExist(err) {
				t.Errorf("a mirror-only start made something at the metrics socket's path: %v", err)
			}
			select {
			case ticks <- time.Now():
			case <-time.After(30 * time.Second):
				t.Fatal("serve's watcher took no tick")
			}
			select {
			case <-polled:
			case <-time.After(30 * time.Second):
				t.Fatal("serve's watcher published no poll for the mirror")
			}
		})
	}
}

// startDirectMediaBridge starts serve with direct media on over a trusted
// state directory holding marker, policy and hold, the library root the
// mount and the metrics socket at socket, served to this test's UID.
func startDirectMediaBridge(t *testing.T, socket string, hold map[string]any) (*consoleBridge, *directmedia.Reader) {
	t.Helper()
	dir, trust, put := trustedStateDir(t)
	put(directmedia.MarkerFile, map[string]any{"schema": 1, "migration": "direct_enabled", "since": "2026-11-24T11:00:00Z"})
	put(directmedia.PolicyFile, dmEligiblePolicy(7))
	put(directmedia.HoldFile, hold)
	unsetDirectMediaVars(t)
	t.Setenv("BRIDGE_DIRECT_MEDIA_ENABLED", "true")
	t.Setenv("BRIDGE_DIRECT_MEDIA_STATE_DIR", dir)
	t.Setenv("BRIDGE_DIRECT_MEDIA_SIGNER_UID", strconv.Itoa(os.Geteuid()))
	t.Setenv("BRIDGE_DIRECT_MEDIA_METRICS_SOCKET", socket)
	peer := os.Geteuid()
	started := make(chan *directmedia.Reader, 1)
	b := startConsoleBridge(t, "", fillDMTrack(t), func(o *serveOpts) {
		t.Setenv("BRIDGE_DIRECT_MEDIA_LIBRARY_ROOT", filepath.Join(filepath.Dir(o.configPath), "Music"))
		o.directMedia = directMediaWiring{Trust: trust, MetricsPeer: &peer, Started: func(r *directmedia.Reader) { started <- r }}
	})
	return b, <-started
}

// readMetricsSocket is the document the metrics socket at socket answers.
func readMetricsSocket(t *testing.T, socket string) directmedia.MetricsDocument {
	t.Helper()
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		}}}
	resp, err := client.Get("http://metrics/v1/metrics")
	if err != nil {
		t.Fatalf("the metrics socket: %v", err)
	}
	defer resp.Body.Close()
	var doc directmedia.MetricsDocument
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

// TestADirectMediaStartHoldsItsLibraryAndServesItsMetrics: direct media on
// at a real start, the library held: an eligible original is refused 403
// library_held with the library scope on /v1/download, a HEAD's header
// alone, and on the console's route; the metrics socket, made before serve
// listens, answers the hold and the refusals counted; serve's return has
// joined the watcher and removed the socket.
func TestADirectMediaStartHoldsItsLibraryAndServesItsMetrics(t *testing.T) {
	socket := filepath.Join(shortSocketDir(t), "m.sock")
	b, r := startDirectMediaBridge(t, socket, holdFileDoc(1, "held", []string{"fair_use"}, 2))
	if s := r.Snapshot(); s.Hold.State != directmedia.HoldHeld || len(s.CannotRun) != 0 || !s.PolicyCurrentAt(time.Now()) {
		t.Fatalf("serve's reading: hold %s, cannot run %v, the policy %s", s.Hold.State, s.CannotRun, s.Policy.State)
	}
	token := dmToken(t, b)
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		resp, body := dmGet(t, b, method, "/v1/download?path="+dmTrack, token, nil)
		if resp.StatusCode != http.StatusForbidden || resp.Header.Get("X-Onebit-Error-Code") != "library_held" ||
			resp.Header.Get("X-Onebit-Error-Scope") != "library" || (method == http.MethodHead) != (len(body) == 0) {
			t.Errorf("%s /v1/download answered %d, code %q, scope %q, %d bytes", method, resp.StatusCode,
				resp.Header.Get("X-Onebit-Error-Code"), resp.Header.Get("X-Onebit-Error-Scope"), len(body))
		}
	}
	if resp, _ := dmConsoleGet(t, b, "/api/player/audio?path="+dmTrack); resp.StatusCode != http.StatusForbidden ||
		resp.Header.Get("X-Onebit-Error-Scope") != "library" {
		t.Errorf("the console's route answered %d, scope %q", resp.StatusCode, resp.Header.Get("X-Onebit-Error-Scope"))
	}
	doc := readMetricsSocket(t, socket)
	if doc.LibraryHold.State != "held" || doc.Refused.LibraryHeld != 3 || doc.Config.State != "valid" || doc.Policy.State != "current" {
		t.Errorf("the metrics socket answers hold %q, %d refused, config %q, policy %q", doc.LibraryHold.State,
			doc.Refused.LibraryHeld, doc.Config.State, doc.Policy.State)
	}
	recorded := filepath.Join(b.dataDir, directMediaInstanceFile)
	if raw, err := os.ReadFile(recorded); err != nil || len(doc.Instance) != 32 || strings.TrimSpace(string(raw)) != doc.Instance {
		t.Errorf("the data dir records instance %q (%v), the metrics socket answers %q", raw, err, doc.Instance)
	}
	if fi, err := os.Stat(recorded); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the instance's record is %v (%v), want 0600", fi, err)
	}
	b.stop()
	select {
	case <-b.exited:
	case <-time.After(30 * time.Second):
		t.Fatal("serve did not return after its stop")
	}
	if _, err := os.Lstat(socket); !os.IsNotExist(err) {
		t.Errorf("serve's return left the metrics socket: %v", err)
	}
}

// TestAnOccupiedMetricsSocketPathRefusesTheEligibleClass: a live listener,
// or a regular file, at the metrics socket's path before serve starts is
// left as it is: the endpoint stays closed, serve's reading names the
// socket among what cannot run, an eligible original is refused 503
// policy_unavailable with no scope, and serve's return leaves the path as
// it was, the listener still reachable.
func TestAnOccupiedMetricsSocketPathRefusesTheEligibleClass(t *testing.T) {
	for _, occupant := range []string{"a live listener", "a regular file"} {
		t.Run(occupant, func(t *testing.T) {
			socket := filepath.Join(shortSocketDir(t), "m.sock")
			stillThere := occupyMetricsSocket(t, socket, occupant == "a live listener")
			b, r := startDirectMediaBridge(t, socket, holdFileDoc(1, "active", nil, 2))
			if s := r.Snapshot(); s.PolicyCurrentAt(time.Now()) || s.Policy.State != directmedia.PolicyUnvouched ||
				!slices.Contains(s.CannotRun, metricsSocketSetting) {
				t.Fatalf("beside an occupied socket path the policy reads %s, current %v, cannot run %v",
					s.Policy.State, s.PolicyCurrentAt(time.Now()), s.CannotRun)
			}
			token := dmToken(t, b)
			if resp, _ := dmGet(t, b, http.MethodGet, "/v1/download?path="+dmTrack, token, nil); resp.StatusCode != http.StatusServiceUnavailable ||
				resp.Header.Get("X-Onebit-Error-Code") != "policy_unavailable" || resp.Header.Get("X-Onebit-Error-Scope") != "" {
				t.Errorf("an eligible original answered %d, code %q, scope %q; want 503 policy_unavailable with no scope",
					resp.StatusCode, resp.Header.Get("X-Onebit-Error-Code"), resp.Header.Get("X-Onebit-Error-Scope"))
			}
			b.stop()
			select {
			case <-b.exited:
			case <-time.After(30 * time.Second):
				t.Fatal("serve did not return after its stop")
			}
			if err := stillThere(); err != nil {
				t.Fatalf("after serve's return: %v", err)
			}
		})
	}
}

// occupyMetricsSocket puts a live listener, or a regular file, at path,
// and answers the check that it is still there as it was.
func occupyMetricsSocket(t *testing.T, path string, listener bool) func() error {
	t.Helper()
	if !listener {
		if err := os.WriteFile(path, []byte("not a socket"), 0o644); err != nil {
			t.Fatal(err)
		}
		return func() error {
			if b, err := os.ReadFile(path); err != nil || string(b) != "not a socket" {
				return fmt.Errorf("the regular file reads %q, %v", b, err)
			}
			return nil
		}
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	return func() error {
		c, err := net.Dial("unix", path)
		if err != nil {
			return fmt.Errorf("the occupying listener is not reachable: %w", err)
		}
		return c.Close()
	}
}

// serveMetricsDocument puts a listener at path that answers every request
// with body, as a metrics socket answers its document.
func serveMetricsDocument(t *testing.T, path, body string) {
	t.Helper()
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
}

// TestBridgeDoctorTiesTheMetricsSocketToTheServeOfItsDataDir: bridge
// doctor takes the metrics socket for its bridge's only where the document
// it answers carries the instance the data dir's serve recorded: another
// data dir's bridge on the socket's path, or a document with no instance,
// is a listener that is not this data dir's bridge, a warn; a data dir no
// serve has recorded itself in, or a socket that answers this user no
// document, leaves it unverified, a warn; an instance left by a serve that
// is gone, nothing listening, is a socket that does not serve, a fail; a
// path this user may not reach is said so, never as a socket that answers;
// the bridge's own socket is ok.
func TestBridgeDoctorTiesTheMetricsSocketToTheServeOfItsDataDir(t *testing.T) {
	const own, other = "0123456789abcdef0123456789abcdef", "fedcba9876543210fedcba9876543210"
	for _, c := range []struct {
		name     string
		recorded string // the data dir's instance, "" for none
		listener string // a document, "unread", "none" or "unreachable"
		status   doctor.Status
		says     string
		never    string
	}{
		{"this data dir's bridge", own, `{"schema":1,"instance":"` + own + `"}`, doctor.OK,
			"policy version 7 current; the library hold active at epoch 2", "metrics socket"},
		{"another data dir's bridge on its path", own, `{"schema":1,"instance":"` + other + `"}`, doctor.Warn,
			"its listener is not this data dir's bridge", ""},
		{"a document with no instance", own, `{"schema":1}`, doctor.Warn, "its listener is not this data dir's bridge", ""},
		{"no serve recorded here", "", `{"schema":1,"instance":"` + own + `"}`, doctor.Warn,
			"no running bridge serve has recorded itself here", ""},
		{"a socket that answers this user no document", own, "unread", doctor.Warn, "it answered this user no document", ""},
		{"an instance left by a serve that is gone", own, "none", doctor.Fail, "the metrics socket does not serve", ""},
		{"a path this user may not reach", own, "unreachable", doctor.Warn,
			"whether the metrics socket serves is not verified: this user may not reach its path", "answers"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.listener == "unreachable" && os.Geteuid() == 0 {
				t.Skip("root reaches every path")
			}
			dir, trust, put := trustedStateDir(t)
			put(directmedia.MarkerFile, map[string]any{"schema": 1, "migration": "direct_enabled", "since": "2026-11-24T11:00:00Z"})
			put(directmedia.PolicyFile, dmEligiblePolicy(7))
			put(directmedia.HoldFile, holdFileDoc(1, "active", nil, 2))
			prev := directMediaDoctorTrust
			directMediaDoctorTrust = trust
			t.Cleanup(func() { directMediaDoctorTrust = prev })
			sockets := shortSocketDir(t)
			socket := filepath.Join(sockets, "m.sock")
			switch c.listener {
			case "unread":
				occupyMetricsSocket(t, socket, true)
			case "none":
			case "unreachable":
				if err := os.Chmod(sockets, 0); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(sockets, 0o700) })
			default:
				serveMetricsDocument(t, socket, c.listener)
			}
			dataDir, root := t.TempDir(), t.TempDir()
			if c.recorded != "" {
				if err := os.WriteFile(filepath.Join(dataDir, directMediaInstanceFile), []byte(c.recorded+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			uid := os.Geteuid()
			cfg := &config.Config{DataDir: dataDir, LibraryRoots: []string{root}, DirectMedia: config.DirectMediaConfig{
				Enabled: true, StateDir: dir, SignerUID: &uid, LibraryRoot: root, MetricsSocket: socket}}
			checks := doctorDirectMedia(cfg)(context.Background())
			if len(checks) != 1 || checks[0].Status != c.status || !strings.Contains(checks[0].Summary, c.says) {
				t.Fatalf("the line is %+v, want %s saying %q", checks, c.status, c.says)
			}
			if c.never != "" && strings.Contains(checks[0].Summary, c.never) {
				t.Errorf("the line says %q: %q", c.never, checks[0].Summary)
			}
		})
	}
}
