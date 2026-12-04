//go:build linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/directmedia/directmediafake"
	"github.com/acoseac/1-bit-bridge/internal/doctor"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/fsutil/fsutiltest"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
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
// mount and the metrics socket at socket, served to this test's UID; each of
// with then sets what else the start takes.
func startDirectMediaBridge(t *testing.T, socket string, hold map[string]any, with ...func(*serveOpts)) (*consoleBridge, *directmedia.Reader) {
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
		for _, set := range with {
			set(o)
		}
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

// dmMetricsStart is serve's direct-media start for dataDir and the metrics
// socket at socket, over a trusted state directory whose policy is current
// and whose library is active, by a serve that holds its data dir's lock or
// does not: its reader, stopped at the test's end, its config and its trust.
func dmMetricsStart(t *testing.T, dataDir, socket string, lockHeld bool) (*directmedia.Reader, *config.Config, directmedia.Trust) {
	t.Helper()
	dir, trust, put := trustedStateDir(t)
	put(directmedia.MarkerFile, map[string]any{"schema": 1, "migration": "direct_enabled", "since": "2026-11-24T11:00:00Z"})
	put(directmedia.PolicyFile, dmEligiblePolicy(7))
	put(directmedia.HoldFile, holdFileDoc(1, "active", nil, 2))
	uid, root := os.Geteuid(), t.TempDir()
	cfg := &config.Config{DataDir: dataDir, LibraryRoots: []string{root}, DirectMedia: config.DirectMediaConfig{
		Enabled: true, StateDir: dir, SignerUID: &uid, LibraryRoot: root, MetricsSocket: socket}}
	r, _, stop := startDirectMedia(context.Background(), cfg, directMediaWiring{Trust: trust, MetricsPeer: &uid}, lockHeld)
	t.Cleanup(stop)
	return r, cfg, trust
}

// dmRecorded is the instance dataDir records.
func dmRecorded(t *testing.T, dataDir string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dataDir, directMediaInstanceFile))
	if err != nil {
		t.Fatalf("the data dir's record: %v", err)
	}
	return strings.TrimSpace(string(raw))
}

// dmNotServing requires r's reading to name the metrics socket among what
// cannot run, and no socket at socket.
func dmNotServing(t *testing.T, r *directmedia.Reader, socket string) {
	t.Helper()
	if s := r.Snapshot(); !slices.Contains(s.CannotRun, metricsSocketSetting) {
		t.Errorf("the reading names %v among what cannot run, want the metrics socket", s.CannotRun)
	}
	if _, err := os.Lstat(socket); !os.IsNotExist(err) {
		t.Errorf("a socket was made at the path (%v)", err)
	}
}

// TestTheMetricsSocketIsMadeOnlyOnceItsInstanceIsRecordedUnderBothLocks:
// serve's direct-media start records its instance in its data dir only
// while it holds the data dir's lock and the metrics socket path's, and makes
// the socket only once it has: a record that fails makes no socket, the start
// says why and goes on, its reading naming the socket among what cannot run;
// a second starter of the socket's path, and one that lost the data dir's
// lock beside a socket path of its own, leave the running start's instance
// and socket as they were and make none.
func TestTheMetricsSocketIsMadeOnlyOnceItsInstanceIsRecordedUnderBothLocks(t *testing.T) {
	t.Run("an instance that cannot be recorded", func(t *testing.T) {
		rec := loggingtest.Record(t)
		dataDir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dataDir, directMediaInstanceFile), 0o700); err != nil {
			t.Fatal(err)
		}
		socket := filepath.Join(shortSocketDir(t), "m.sock")
		r, _, _ := dmMetricsStart(t, dataDir, socket, true)
		dmNotServing(t, r, socket)
		// os.Rename answers EEXIST where a directory stands at its target.
		got := rec.Lines("direct media: this start's instance cannot be recorded, so the metrics socket is not made; the eligible class is refused")
		if len(got) != 1 || !strings.Contains(got[0], "err="+syscall.EEXIST.Error()) || strings.Contains(got[0], dataDir) {
			t.Errorf("the start said %q, want once why, by its errno and naming no path", got)
		}
	})
	t.Run("a second starter of the socket's path", func(t *testing.T) {
		dataDir := t.TempDir()
		socket := filepath.Join(shortSocketDir(t), "m.sock")
		dmMetricsStart(t, dataDir, socket, true)
		first := dmRecorded(t, dataDir)
		r, _, _ := dmMetricsStart(t, dataDir, socket, true)
		if s := r.Snapshot(); !slices.Contains(s.CannotRun, metricsSocketSetting) {
			t.Errorf("the second start's reading names %v among what cannot run, want the metrics socket", s.CannotRun)
		}
		if got := dmRecorded(t, dataDir); got != first {
			t.Errorf("the data dir records %q, the running start's %q", got, first)
		}
		if doc := readMetricsSocket(t, socket); doc.Instance != first {
			t.Errorf("the socket answers instance %q, want the running start's %q", doc.Instance, first)
		}
	})
	t.Run("a second starter of the data dir beside a socket path of its own", func(t *testing.T) {
		rec := loggingtest.Record(t)
		dataDir, sockets := t.TempDir(), shortSocketDir(t)
		release, err := lockServeDataDir(dataDir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(release)
		running := filepath.Join(sockets, "running.sock")
		dmMetricsStart(t, dataDir, running, true)
		first := dmRecorded(t, dataDir)
		_, lost := lockServeDataDir(dataDir)
		var held *serveDataDirHeldError
		if !errors.As(lost, &held) {
			t.Fatalf("a second take of the data dir's lock answered %v, want it held", lost)
		}
		second := filepath.Join(sockets, "second.sock")
		r, _, _ := dmMetricsStart(t, dataDir, second, lost == nil)
		dmNotServing(t, r, second)
		if got := dmRecorded(t, dataDir); got != first {
			t.Errorf("the data dir records %q, the running start's %q", got, first)
		}
		if doc := readMetricsSocket(t, running); doc.Instance != first {
			t.Errorf("the running socket answers instance %q, want %q", doc.Instance, first)
		}
		if got := rec.Lines("direct media: this serve does not hold its data dir's lock, so it records no instance and makes no metrics socket; the eligible class is refused"); len(got) != 1 {
			t.Errorf("the second start said %q, want once why", got)
		}
	})
}

// TestTheDoctorSaysWhatARecordedInstanceBesideASocketNotMadeIs: serve's
// start records its instance, holding both locks, and then finds the
// socket's path taken, so it makes no socket: a regular file there, which
// answers no dial, is bridge doctor's metrics socket that does not serve, a
// fail; another bridge's listener there, answering a document of its own
// instance, is a listener that is not this data dir's bridge, a warn.
func TestTheDoctorSaysWhatARecordedInstanceBesideASocketNotMadeIs(t *testing.T) {
	for _, c := range []struct {
		name   string
		occupy func(t *testing.T, socket string)
		status doctor.Status
		says   string
	}{
		{"a regular file at the path", func(t *testing.T, socket string) { occupyMetricsSocket(t, socket, false) },
			doctor.Fail, "the metrics socket does not serve, so no policy is current"},
		{"another bridge's listener at the path", func(t *testing.T, socket string) {
			serveMetricsDocument(t, socket, `{"schema":1,"instance":"fedcba9876543210fedcba9876543210"}`)
		}, doctor.Warn, "the metrics socket answers, but its listener is not this data dir's bridge"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dataDir := t.TempDir()
			socket := filepath.Join(shortSocketDir(t), "m.sock")
			c.occupy(t, socket)
			r, cfg, trust := dmMetricsStart(t, dataDir, socket, true)
			if s := r.Snapshot(); !slices.Contains(s.CannotRun, metricsSocketSetting) {
				t.Fatalf("serve's reading names %v among what cannot run, want the metrics socket", s.CannotRun)
			}
			if got := dmRecorded(t, dataDir); len(got) != 32 {
				t.Fatalf("the data dir records %q, want the start's instance", got)
			}
			prev := directMediaDoctorTrust
			directMediaDoctorTrust = trust
			t.Cleanup(func() { directMediaDoctorTrust = prev })
			checks := doctorDirectMedia(cfg)(context.Background())
			if len(checks) != 1 || checks[0].Status != c.status || !strings.Contains(checks[0].Summary, c.says) {
				t.Fatalf("the line is %+v, want %s saying %q", checks, c.status, c.says)
			}
		})
	}
}

// TestABindRefusedOnceTheInstanceIsRecordedKeepsTheRecordAndLetsThePathGo:
// serve's start takes the lock beside the metrics socket's path, records its
// instance, finds the path free, and then the bind itself is refused: the
// socket's directory grants this UID search and no write (0555), the lock
// file there before and writable, the data dir a directory of its own. What
// Listen promises there: it makes no socket and answers that it does not
// serve, saying why once, by the bind's errno and naming no path, so serve's
// start never says the socket serves; it keeps the record, taking nothing
// back of what it recorded, so bridge doctor finds this data dir's instance
// beside a path nothing listens on; and it lets go of the path's lock as it
// returns, so a later start may take the path. Serve's reading names the
// metrics socket among what cannot run, and bridge doctor fails the line:
// the socket does not serve. Root binds whatever the directory's mode, so
// the case is a non-root one.
func TestABindRefusedOnceTheInstanceIsRecordedKeepsTheRecordAndLetsThePathGo(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("a directory's mode refuses root no bind")
	}
	rec := loggingtest.Record(t)
	dataDir, sockets := t.TempDir(), filepath.Join(shortSocketDir(t), "s")
	if err := os.Mkdir(sockets, 0o755); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(sockets, "m.sock")
	if err := os.WriteFile(socket+".lock", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sockets, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(sockets, 0o755) })
	r, cfg, trust := dmMetricsStart(t, dataDir, socket, true)
	dmNotServing(t, r, socket)
	got := rec.Lines("direct media: the metrics socket cannot be made; the eligible class is refused")
	if len(got) != 1 || !strings.Contains(got[0], "err="+syscall.EACCES.Error()) || strings.Contains(got[0], sockets) {
		t.Errorf("the start said %q, want once that the bind was refused, by its errno and naming no path", got)
	}
	if got := rec.Lines("direct media: the metrics socket serves"); len(got) != 0 {
		t.Errorf("the start said %q of a socket whose bind was refused", got)
	}
	if id := dmRecorded(t, dataDir); len(id) != 32 {
		t.Errorf("the data dir records %q, want the start's instance kept", id)
	}
	lock, err := fsutil.OpenLockFile(sockets, "m.sock.lock")
	if err == nil {
		err = fsutil.TryLock(lock)
		_ = lock.Close()
	}
	if err != nil {
		t.Errorf("the lock beside the path could not be taken once the bind was refused (%v), want it let go", err)
	}
	prev := directMediaDoctorTrust
	directMediaDoctorTrust = trust
	t.Cleanup(func() { directMediaDoctorTrust = prev })
	checks := doctorDirectMedia(cfg)(context.Background())
	if len(checks) != 1 || checks[0].Status != doctor.Fail ||
		!strings.Contains(checks[0].Summary, "the metrics socket does not serve, so no policy is current") {
		t.Fatalf("the line is %+v, want a fail: the metrics socket does not serve", checks)
	}
}

// answerMetricsRaw puts a listener at path that reads each request's head
// and answers it with what answer writes, as written.
func answerMetricsRaw(t *testing.T, path string, answer func(w io.Writer)) {
	t.Helper()
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(30 * time.Second))
				if _, err := http.ReadRequest(bufio.NewReader(c)); err == nil {
					answer(c)
				}
			}()
		}
	}()
}

// TestBridgeDoctorReadsTheMetricsSocketAndItsRecordWithinTheirBounds: bridge
// doctor takes the metrics socket for this data dir's bridge only from a 200
// whose head and whole body each fit in metricsReadCap, and from a record
// that is a regular file of that size at most, opened without following a
// link or waiting on a named pipe: a 500 carrying the matching instance, an
// endless body, a head past the cap, a body past it, the document taken a
// byte past it by white space, and a named pipe, a link and a record past
// the cap where the data dir records its instance, each leave it unverified,
// a warn saying what each run verifies, within its bound; the document taken
// to the cap itself by white space is the bridge's own.
func TestBridgeDoctorReadsTheMetricsSocketAndItsRecordWithinTheirBounds(t *testing.T) {
	const own = "0123456789abcdef0123456789abcdef"
	doc := `{"schema":1,"instance":"` + own + `"}`
	answer := func(status, head, body string) func(io.Writer) {
		return func(w io.Writer) {
			_, _ = fmt.Fprintf(w, "HTTP/1.1 %s\r\nContent-Type: application/json\r\n%sContent-Length: %d\r\n\r\n%s", status, head, len(body), body)
		}
	}
	padded := func(n int) string { return doc + strings.Repeat(" ", n-len(doc)) }
	endless := func(w io.Writer) {
		_, _ = io.WriteString(w, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n\r\n"+doc)
		spaces := []byte(strings.Repeat(" ", 4096))
		for {
			if _, err := w.Write(spaces); err != nil {
				return
			}
		}
	}
	write := func(body string) func(t *testing.T, p string) string {
		return func(t *testing.T, p string) string {
			if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			return ""
		}
	}
	const bothRuns, restart = "as the bridge's own user", "restart bridge serve"
	for _, c := range []struct {
		name   string
		answer func(io.Writer)
		record func(t *testing.T, path string) (fifo string)
		status doctor.Status
		hint   string
	}{
		{"a 500 carrying this data dir's instance", answer("500 Internal Server Error", "", doc), write(own + "\n"), doctor.Warn, bothRuns},
		{"an endless body", endless, write(own + "\n"), doctor.Warn, bothRuns},
		{"a head past its cap", answer("200 OK", "X-Pad: "+strings.Repeat("a", metricsReadCap)+"\r\n", doc), write(own + "\n"), doctor.Warn, bothRuns},
		{"a body past its cap", answer("200 OK", "", `{"schema":1,"instance":"`+own+`","pad":"`+strings.Repeat("a", metricsReadCap)+`"}`),
			write(own + "\n"), doctor.Warn, bothRuns},
		{"white space taking the document a byte past the cap", answer("200 OK", "", padded(metricsReadCap+1)), write(own + "\n"), doctor.Warn, bothRuns},
		{"white space taking the document to the cap", answer("200 OK", "", padded(metricsReadCap)), write(own + "\n"), doctor.OK, ""},
		{"a named pipe where the data dir records its instance", answer("200 OK", "", doc), func(t *testing.T, p string) string {
			fsutiltest.MakeFIFO(t, p)
			return p
		}, doctor.Warn, restart},
		{"a link where the data dir records its instance", answer("200 OK", "", doc), func(t *testing.T, p string) string {
			target := filepath.Join(t.TempDir(), "instance")
			if err := os.WriteFile(target, []byte(own+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, p); err != nil {
				t.Fatal(err)
			}
			return ""
		}, doctor.Warn, restart},
		{"a record past the cap", answer("200 OK", "", doc), write(own + "\n" + strings.Repeat(" ", metricsReadCap)), doctor.Warn, restart},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, trust, put := trustedStateDir(t)
			put(directmedia.MarkerFile, map[string]any{"schema": 1, "migration": "direct_enabled", "since": "2026-11-24T11:00:00Z"})
			put(directmedia.PolicyFile, dmEligiblePolicy(7))
			put(directmedia.HoldFile, holdFileDoc(1, "active", nil, 2))
			prev := directMediaDoctorTrust
			directMediaDoctorTrust = trust
			t.Cleanup(func() { directMediaDoctorTrust = prev })
			socket := filepath.Join(shortSocketDir(t), "m.sock")
			answerMetricsRaw(t, socket, c.answer)
			dataDir, root := t.TempDir(), t.TempDir()
			var fifos []string
			if fifo := c.record(t, filepath.Join(dataDir, directMediaInstanceFile)); fifo != "" {
				fifos = append(fifos, fifo)
			}
			uid := os.Geteuid()
			cfg := &config.Config{DataDir: dataDir, LibraryRoots: []string{root}, DirectMedia: config.DirectMediaConfig{
				Enabled: true, StateDir: dir, SignerUID: &uid, LibraryRoot: root, MetricsSocket: socket}}
			var checks []doctor.Check
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() {
				defer close(done)
				checks = doctorDirectMedia(cfg)(ctx)
			}()
			drainLoopOnCleanup(t, cancel, done, "bridge doctor's direct-media line")
			if !fsutiltest.AwaitPastFIFOs(t, "bridge doctor's direct-media line", fsutiltest.ServeBound, done, fifos...) {
				return
			}
			const unverified = "the metrics socket answers, but that it is this bridge's is not verified"
			if len(checks) != 1 || checks[0].Status != c.status || (c.status == doctor.Warn) != strings.Contains(checks[0].Summary, unverified) {
				t.Fatalf("the line is %+v, want %s, unverified %v", checks, c.status, c.status == doctor.Warn)
			}
			if c.status == doctor.OK && strings.Contains(checks[0].Summary, "metrics socket") {
				t.Errorf("the line says %q of its own bridge's socket", checks[0].Summary)
			}
			if !strings.Contains(checks[0].Hint, c.hint) {
				t.Errorf("the hint is %q, want it to say %q", checks[0].Hint, c.hint)
			}
		})
	}
}

// countedConn is a connection that keeps what each of its reads returns:
// the count of each read in turn, and the bytes.
type countedConn struct {
	net.Conn
	reads []int
	got   []byte
}

func (c *countedConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.counted(p[:n])
	return n, err
}

// counted keeps one read's count and bytes.
func (c *countedConn) counted(p []byte) {
	c.reads = append(c.reads, len(p))
	c.got = append(c.got, p...)
}

// dialCounted is a dial for metricsSocketFound that answers conn, counted,
// whatever it is asked to dial, beside the count.
func dialCounted(conn net.Conn) (func(string, string, time.Duration) (net.Conn, error), *countedConn) {
	c := &countedConn{Conn: conn}
	return func(string, string, time.Duration) (net.Conn, error) { return c, nil }, c
}

// dialSocketCounted is a dial for metricsSocketFound that dials the socket it
// is asked for and answers it counted, beside the count.
func dialSocketCounted() (func(string, string, time.Duration) (net.Conn, error), *countedConn) {
	c := &countedConn{}
	return func(network, address string, timeout time.Duration) (net.Conn, error) {
		conn, err := net.DialTimeout(network, address, timeout)
		if err != nil {
			return nil, err
		}
		c.Conn = conn
		return c, nil
	}, c
}

// scriptedConn is a connection whose reads return its script in turn: each
// read as much of the segment it has reached as it asks for, never past that
// segment's end, and io.EOF once the script is done; what it is written goes
// nowhere.
type scriptedConn struct{ script []string }

func (s *scriptedConn) Read(p []byte) (int, error) {
	for len(s.script) > 0 && s.script[0] == "" {
		s.script = s.script[1:]
	}
	if len(s.script) == 0 {
		return 0, io.EOF
	}
	n := copy(p, s.script[0])
	s.script[0] = s.script[0][n:]
	return n, nil
}

func (s *scriptedConn) Write(p []byte) (int, error)      { return len(p), nil }
func (s *scriptedConn) Close() error                     { return nil }
func (s *scriptedConn) LocalAddr() net.Addr              { return &net.UnixAddr{Net: "unix"} }
func (s *scriptedConn) RemoteAddr() net.Addr             { return &net.UnixAddr{Net: "unix"} }
func (s *scriptedConn) SetDeadline(time.Time) error      { return nil }
func (s *scriptedConn) SetReadDeadline(time.Time) error  { return nil }
func (s *scriptedConn) SetWriteDeadline(time.Time) error { return nil }

// dmWireInstance is the instance the wire cases' documents and records carry.
const dmWireInstance = "0123456789abcdef0123456789abcdef"

// foundOverWire is metricsSocketFound's answer for the socket at path,
// dialled through dial, beside a data dir that records dmWireInstance: true
// where the socket is this bridge's, and the note where it is not.
func foundOverWire(t *testing.T, path string, dial func(string, string, time.Duration) (net.Conn, error)) (bool, string) {
	t.Helper()
	dataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dataDir, directMediaInstanceFile), []byte(dmWireInstance+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	serves, note, _ := metricsSocketFound(path, dataDir, dial)
	if !serves {
		t.Fatalf("a socket that answers was taken for one that does not serve")
	}
	return note == "", note
}

// TestBridgeDoctorReadsTheMetricsSocketWithinItsWireBudget: bridge doctor
// reads one response from the metrics socket, every byte its connection's
// reads return counted: the head within metricsReadCap bytes, and then the
// body, its framing included, within metricsReadCap + 1 bytes more on the
// wire, what the reader took past the head counted among them; past either
// the listener is unverified. A fixed-length body past the cap, one-byte
// chunks and long chunk extensions far past the budget, and a body begun in
// the head's own read are each read to the head and exactly the budget; a
// head past its cap to exactly the cap; a chunked document whose end is the
// budget's last byte is this bridge's, read whole, and the same document one
// framing byte longer is unverified, read to the budget.
func TestBridgeDoctorReadsTheMetricsSocketWithinItsWireBudget(t *testing.T) {
	budget := metricsReadCap + 1
	fixed := func(body string) string {
		return fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n", len(body))
	}
	const chunked = "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nTransfer-Encoding: chunked\r\n\r\n"
	// framed is the matching document padded to 8,000 bytes in one chunk,
	// its size line's extension taking the body to wire bytes on the wire,
	// its last the final CRLF's LF; every chunk line within Go's limits.
	framed := func(wire int) string {
		data := `{"schema":1,"instance":"` + dmWireInstance + `"}`
		data += strings.Repeat(" ", 8000-len(data))
		line, end := fmt.Sprintf("%x;", len(data)), "\r\n0\r\n\r\n"
		return line + strings.Repeat("e", wire-len(line)-2-len(data)-len(end)) + "\r\n" + data + end
	}
	past := strings.Repeat(" ", budget+4096+512)
	begun := strings.Repeat(" ", 1000+budget+4096+512)
	ones := strings.Repeat("1\r\nX\r\n", 9000) + "0\r\n\r\n"
	extended := strings.Repeat("1;"+strings.Repeat("e", 4000)+"\r\nX\r\n", 20) + "0\r\n\r\n"
	longHead := "HTTP/1.1 200 OK\r\nX-Pad: " + strings.Repeat("a", metricsReadCap) + "\r\nContent-Length: 0\r\n\r\n"
	if len(framed(budget)) != budget || len(framed(budget+1)) != budget+1 {
		t.Fatalf("the framed documents are %d and %d bytes on the wire, want %d and %d", len(framed(budget)), len(framed(budget+1)), budget, budget+1)
	}
	for _, c := range []struct {
		name     string
		script   []string
		verified bool
		read     int // what the connection's reads return, in all
		first    int // the first read's count, where it is asked
	}{
		{"a fixed-length body past the cap", []string{fixed(past), past}, false, len(fixed(past)) + budget, 0},
		{"one-byte chunks past the budget", []string{chunked, ones}, false, len(chunked) + budget, 0},
		{"long chunk extensions past the budget", []string{chunked, extended}, false, len(chunked) + budget, 0},
		{"a body begun in the head's own read", []string{fixed(begun) + begun[:1000], begun[1000:]}, false,
			len(fixed(begun)) + budget, len(fixed(begun)) + 1000},
		{"a chunked document whose end is the budget's last byte", []string{chunked, framed(budget)}, true, len(chunked) + budget, 0},
		{"the same document one framing byte longer", []string{chunked, framed(budget + 1)}, false, len(chunked) + budget, 0},
		{"a head past its cap", []string{longHead}, false, metricsReadCap, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			dial, conn := dialCounted(&scriptedConn{script: slices.Clone(c.script)})
			verified, note := foundOverWire(t, "/run/dm/metrics.sock", dial)
			if verified != c.verified || (!verified && !strings.Contains(note, "it answered this user no document")) {
				t.Errorf("the socket was taken for this bridge's %v (%q), want %v", verified, note, c.verified)
			}
			if got := len(conn.got); got != c.read {
				t.Errorf("the connection's reads returned %d bytes, want exactly %d", got, c.read)
			}
			if c.first != 0 && (len(conn.reads) == 0 || conn.reads[0] != c.first) {
				t.Errorf("the reads returned %v, want the first %d bytes, the head and what follows it", conn.reads, c.first)
			}
		})
	}
}

// dmServedDocument serves the metrics socket over s, its instance
// dmWireInstance, its facts learned, and answers its path.
func dmServedDocument(t *testing.T, s *directmedia.Snapshot, learned *directmedia.Learned, resolver string) string {
	t.Helper()
	socket := filepath.Join(shortSocketDir(t), "m.sock")
	f := directmediafake.NewFacts(s.PolledAt, s)
	m := directmedia.NewMetricsServer(directmedia.MetricsConfig{Socket: socket, Peer: os.Geteuid(), Facts: f, Learned: learned,
		Counters: directmedia.NewCounters(s.PolledAt), Resolver: resolver, Instance: dmWireInstance, Now: f.Now})
	if !m.Listen() {
		t.Fatal("the metrics socket was not made")
	}
	go m.Serve()
	t.Cleanup(m.Close)
	return socket
}

// TestTheBridgesOwnMetricsDocumentIsReadWholeWithinTheBudget: the metrics
// socket's own answer, in an ordinary state (a migrated library, its policy
// current, its library hold active, nothing counted), sent with its length,
// and for a synthetic held-state document built for the measurement
// (sixteen reasons of 64 bytes, every version, generation and epoch at
// 2^53 - 1, every setting named as unable to run, two owners, the
// publication facts at their bound and a rollback fact at the widest an
// int64 is, the longest reasons and elements, the times to the nanosecond,
// every counter at zero), sent chunked, is read whole by bridge doctor and
// taken for this bridge's: its connection's reads return exactly that one
// response, which fits the budget with room; each body's length and framing
// is logged as an observation of its document, which bounds nothing a serve
// may answer (the counters alone, eleven of them at 2^64 - 1, would add 209
// bytes). Serve never answers the synthetic document whole: it names the
// metrics socket among what cannot run, where serve makes no socket, and the
// state directory, where serve reads the library hold unknown.
func TestTheBridgesOwnMetricsDocumentIsReadWholeWithinTheBudget(t *testing.T) {
	at := time.Date(2026, 11, 30, 12, 34, 56, 123456789, time.UTC)
	synthetic := func() (*directmedia.Snapshot, *directmedia.Learned) {
		const big = 1<<53 - 1
		p := directmediafake.Policy(at, big)
		p.InventoryGeneration = big
		reasons := make([]string, 16)
		for i := range reasons {
			reasons[i] = fmt.Sprintf("r%02d-", i) + strings.Repeat("x", 60)
		}
		s := directmediafake.Migrated(at, p, directmediafake.Held(at, big, reasons...))
		s.CannotRun = []string{"directMedia.capabilityHost", "directMedia.enabled", "directMedia.libraryRoot",
			"directMedia.metricsSocket", "directMedia.resolverEnabled", "directMedia.signerSocket", "directMedia.signerUID",
			"directMedia.stateDir", "mirror.enabled"}
		// The widest owner an int holds on every target, as many digits as
		// the widest UID, 4294967294, has.
		s.Owners = []int{0, math.MaxInt32}
		s.Marker = directmedia.MarkerReading{State: directmedia.MigrationDirectEnabled, Reason: directmedia.ReasonSchemaUnknown,
			Element: directmedia.ElementDirectory, Since: at}
		s.Policy.State, s.Policy.Reason, s.Policy.Element = directmedia.PolicyInvalid, directmedia.ReasonVersionRegressed,
			directmedia.ElementDirectory
		l := directmedia.NewLearned(func() time.Time { return at })
		for i := range directmedia.MaxPublicationFacts {
			l.RecordPublication(fmt.Sprintf("Artist/Album/%05d.flac", i), 1, 1)
		}
		l.RecordRollback(math.MaxInt64)
		return s, l
	}
	for _, c := range []struct {
		name    string
		state   func() (*directmedia.Snapshot, *directmedia.Learned)
		chunked bool
	}{
		{"an ordinary state", func() (*directmedia.Snapshot, *directmedia.Learned) {
			return directmediafake.Migrated(at, directmediafake.Policy(at, 7), directmediafake.Active(at, 2)), nil
		}, false},
		{"a synthetic held-state document", synthetic, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, learned := c.state()
			socket := dmServedDocument(t, s, learned, map[bool]string{false: "off", true: "invalid"}[c.chunked])
			dial, conn := dialSocketCounted()
			if verified, note := foundOverWire(t, socket, dial); !verified {
				t.Fatalf("the bridge's own document was not taken for this bridge's: %q", note)
			}
			raw := bytes.NewReader(conn.got)
			r := bufio.NewReader(raw)
			resp, err := http.ReadResponse(r, nil)
			if err != nil {
				t.Fatalf("what the connection's reads returned is no response: %v", err)
			}
			body, err := io.ReadAll(resp.Body)
			if left := r.Buffered() + raw.Len(); err != nil || left != 0 {
				t.Fatalf("the response's body read %v, %d bytes past it, want it whole and nothing after it", err, left)
			}
			headLen := bytes.Index(conn.got, []byte("\r\n\r\n")) + 4
			wire := len(conn.got) - headLen
			if (resp.ContentLength < 0) != c.chunked || slices.Equal(resp.TransferEncoding, []string{"chunked"}) != c.chunked {
				t.Errorf("the body was sent with length %d and transfer encoding %v, want chunked %v", resp.ContentLength, resp.TransferEncoding, c.chunked)
			}
			if headLen > metricsReadCap/4 || wire > (metricsReadCap+1)/2 {
				t.Errorf("a head of %d bytes and a body of %d on the wire, want each well within its budget", headLen, wire)
			}
			t.Logf("%s: a head of %d bytes, a body of %d bytes (%d on the wire, %s)", c.name, headLen, len(body), wire,
				map[bool]string{false: "with its length", true: "chunked"}[c.chunked])
		})
	}
}
