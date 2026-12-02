//go:build linux

package directmedia_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	dm "github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/directmedia/directmediafake"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// The metrics socket, bound by its basename in the test's temporary
// directory, the test's working directory moved there so a deep checkout
// stays inside sun_path; the tests are not parallel.

const metricsName = "metrics.sock"

// metricsDir moves the test into a temporary directory of its own, where
// the socket is made by its basename.
func metricsDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Chdir(dir)
	return dir
}

// startMetrics makes and serves a metrics socket over f for peer, closed
// at the test's end; ok is Listen's answer.
func startMetrics(t *testing.T, f *directmediafake.Facts, c *dm.Counters, l *dm.Learned, peer int) (*dm.MetricsServer, bool) {
	t.Helper()
	m := dm.NewMetricsServer(dm.MetricsConfig{Socket: metricsName, Peer: peer, Facts: f, Learned: l, Counters: c,
		Resolver: "off", Now: f.Now, Instance: "0123456789abcdef0123456789abcdef"})
	ok := m.Listen()
	go m.Serve()
	t.Cleanup(m.Close)
	return m, ok
}

// metricsClient is a client that dials the socket by its basename and
// follows no redirect, so the status it answers is the first response's.
func metricsClient() *http.Client {
	return &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}, Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", metricsName)
		},
	}}
}

// getMetrics is GET /v1/metrics' answer and body.
func getMetrics(t *testing.T, method, path string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, "http://metrics"+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := metricsClient().Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, body
}

var bootIDForm = regexp.MustCompile(`"bootId": "[0-9a-f]{32}"`)

// TestTheMetricsDocumentIsItsGolden: every key of the document is present,
// zeros and nulls included, its library hold's state, reasons, epoch and
// confirmation beside the plan's members, the boot ID 128 bits of hex; the
// golden is written where BRIDGE_WRITE_METRICS_GOLDEN is 1.
func TestTheMetricsDocumentIsItsGolden(t *testing.T) {
	path, err := filepath.Abs("testdata/metrics_document.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	metricsDir(t)
	f := directmediafake.NewFacts(classifyAt, eligibleSnapshot(classifyAt, 7))
	c := dm.NewCounters(classifyAt.Add(-time.Hour))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, ok := startMetrics(t, f, c, dm.NewLearned(f.Now), os.Geteuid()); !ok {
		t.Fatal("the socket was not made")
	}
	resp, body := getMetrics(t, http.MethodGet, "/v1/metrics")
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("GET /v1/metrics answered %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	var doc any
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	pretty, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if !bootIDForm.Match(pretty) {
		t.Fatalf("the document's boot ID is not 128 bits of hex:\n%s", pretty)
	}
	got := bootIDForm.ReplaceAll(pretty, []byte(`"bootId": "<boot-id>"`))
	if os.Getenv("BRIDGE_WRITE_METRICS_GOLDEN") == "1" {
		if err := os.WriteFile(path, append(got, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytes.TrimSpace(want), bytes.TrimSpace(got)) {
		t.Errorf("the document is\n%s\nthe golden\n%s", got, want)
	}
}

// TestTheMetricsSocketServesItsOneRouteToItsPeerAlone: the socket is its
// owner's alone (0600), GET /v1/metrics is its one route (another path 404
// as its first response, a spelling a ServeMux would clean or redirect to
// the route, `//` and a dot segment, and an escaped `/` included; another
// method, HEAD among them, 405 with Allow: GET; the path judged first, so
// POST and HEAD of /v1//metrics are 404, no Allow, no redirect), and a peer
// of another UID than the one served is closed unread.
func TestTheMetricsSocketServesItsOneRouteToItsPeerAlone(t *testing.T) {
	metricsDir(t)
	f := directmediafake.NewFacts(classifyAt, eligibleSnapshot(classifyAt, 7))
	c := dm.NewCounters(classifyAt)
	if _, ok := startMetrics(t, f, c, nil, os.Geteuid()); !ok {
		t.Fatal("the socket was not made")
	}
	fi, err := os.Lstat(metricsName)
	if err != nil || fi.Mode()&fs.ModeSocket == 0 || fi.Mode().Perm() != 0o600 {
		t.Fatalf("the socket is %v, %v; want a socket of mode 0600", fi.Mode(), err)
	}
	for _, path := range []string{"/v1/other", "/v1//metrics", "//v1/metrics", "/v1/./metrics", "/v1%2Fmetrics", "/v1/metrics/"} {
		if resp, _ := getMetrics(t, http.MethodGet, path); resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s answered %d first, want 404", path, resp.StatusCode)
		}
	}
	for _, method := range []string{http.MethodPost, http.MethodHead} {
		if resp, _ := getMetrics(t, method, "/v1/metrics"); resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != http.MethodGet {
			t.Errorf("%s answered %d, Allow %q; want 405 and GET alone", method, resp.StatusCode, resp.Header.Get("Allow"))
		}
		if resp, _ := getMetrics(t, method, "/v1//metrics"); resp.StatusCode != http.StatusNotFound || resp.Header.Get("Allow") != "" {
			t.Errorf("%s /v1//metrics answered %d first, Allow %q; want 404, the path judged before the method", method,
				resp.StatusCode, resp.Header.Get("Allow"))
		}
	}
	metricsDir(t)
	if _, ok := startMetrics(t, f, c, nil, os.Geteuid()+1); !ok {
		t.Fatal("the second socket was not made")
	}
	conn, err := net.Dial("unix", metricsName)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(conn, "GET /v1/metrics HTTP/1.1\r\nHost: m\r\n\r\n"); err == nil {
		if n, err := conn.Read(make([]byte, 64)); n != 0 || err == nil {
			t.Errorf("a peer of another UID read %d bytes of an answer", n)
		}
	}
}

// TestTwoStartersOfOneSocketPathLeaveTheWinnerServing: round after round,
// two metrics sockets started at once on one path where a stale socket
// lies: one serves and the other is refused, the refused one's close
// leaves the winner's socket answering, and the winner's close leaves the
// path empty.
func TestTwoStartersOfOneSocketPathLeaveTheWinnerServing(t *testing.T) {
	f := directmediafake.NewFacts(classifyAt, eligibleSnapshot(classifyAt, 7))
	c := dm.NewCounters(classifyAt)
	for round := 0; round < 20; round++ {
		metricsDir(t)
		ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: metricsName, Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		ln.SetUnlinkOnClose(false)
		_ = ln.Close()
		var servers [2]*dm.MetricsServer
		var served [2]bool
		start, done := make(chan struct{}), make(chan int, 2)
		for i := range servers {
			servers[i] = dm.NewMetricsServer(dm.MetricsConfig{Socket: metricsName, Peer: os.Geteuid(), Facts: f,
				Counters: c, Resolver: "off", Now: f.Now})
			go func() {
				<-start
				served[i] = servers[i].Listen()
				done <- i
			}()
		}
		close(start)
		<-done
		<-done
		if served[0] == served[1] {
			t.Fatalf("round %d: the two starters answered %v and %v, want one serving", round, served[0], served[1])
		}
		winner, loser := servers[0], servers[1]
		if served[1] {
			winner, loser = loser, winner
		}
		go winner.Serve()
		loser.Close()
		if resp, _ := getMetrics(t, http.MethodGet, "/v1/metrics"); resp.StatusCode != http.StatusOK {
			t.Fatalf("round %d: the winner's socket answered %d", round, resp.StatusCode)
		}
		winner.Close()
		if _, err := os.Lstat(metricsName); !os.IsNotExist(err) {
			t.Fatalf("round %d: after the winner's close the path holds %v", round, err)
		}
	}
}

// TestAStarterThatFindsThePathsLockHeldLeavesItAsItIs: a stale socket at
// the path, and its lock held as another starter holds it while it clears
// and binds: a start refuses and leaves the stale socket as it is; once the
// lock is let go, a start replaces it and serves.
func TestAStarterThatFindsThePathsLockHeldLeavesItAsItIs(t *testing.T) {
	f := directmediafake.NewFacts(classifyAt, eligibleSnapshot(classifyAt, 7))
	c := dm.NewCounters(classifyAt)
	metricsDir(t)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: metricsName, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	_ = ln.Close()
	stale, err := os.Lstat(metricsName)
	if err != nil {
		t.Fatal(err)
	}
	held, err := fsutil.OpenLockFile(".", metricsName+".lock")
	if err == nil {
		err = fsutil.TryLock(held)
	}
	if err != nil {
		t.Fatal(err)
	}
	if m, ok := startMetrics(t, f, c, nil, os.Geteuid()); ok || m.Serving() {
		t.Fatal("a start served while another starter held the path's lock")
	}
	if now, err := os.Lstat(metricsName); err != nil || !os.SameFile(now, stale) {
		t.Fatalf("the stale socket was not left as it was (%v)", err)
	}
	_ = held.Close()
	if m, ok := startMetrics(t, f, c, nil, os.Geteuid()); !ok || !m.Serving() {
		t.Fatal("a start once the lock was let go did not serve")
	}
	if resp, _ := getMetrics(t, http.MethodGet, "/v1/metrics"); resp.StatusCode != http.StatusOK {
		t.Fatalf("the socket answered %d", resp.StatusCode)
	}
}

// TestAStaleSocketIsReplacedAndAnythingElseIsLeft: a socket no process
// listens on is removed and the endpoint made; a regular file, and a socket
// another process listens on, are left as they are, the endpoint closed and
// the socket's state not serving, the live listener still reachable and
// still there after the teardown; the teardown of a socket it made leaves
// nothing at the path.
func TestAStaleSocketIsReplacedAndAnythingElseIsLeft(t *testing.T) {
	f := directmediafake.NewFacts(classifyAt, eligibleSnapshot(classifyAt, 7))
	c := dm.NewCounters(classifyAt)
	t.Run("a stale socket", func(t *testing.T) {
		metricsDir(t)
		ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: metricsName, Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		ln.SetUnlinkOnClose(false)
		_ = ln.Close()
		m, ok := startMetrics(t, f, c, nil, os.Geteuid())
		if !ok || !m.Serving() {
			t.Fatal("a stale socket was not replaced")
		}
		if resp, _ := getMetrics(t, http.MethodGet, "/v1/metrics"); resp.StatusCode != http.StatusOK {
			t.Fatalf("the replacement answered %d", resp.StatusCode)
		}
		m.Close()
		if _, err := os.Lstat(metricsName); !os.IsNotExist(err) || m.Serving() {
			t.Fatalf("after the teardown the path holds %v, serving %v", err, m.Serving())
		}
	})
	t.Run("a regular file", func(t *testing.T) {
		metricsDir(t)
		if err := os.WriteFile(metricsName, []byte("not a socket"), 0o644); err != nil {
			t.Fatal(err)
		}
		m, ok := startMetrics(t, f, c, nil, os.Geteuid())
		if ok || m.Serving() {
			t.Fatal("a regular file at the path was taken for the socket")
		}
		m.Close()
		if b, err := os.ReadFile(metricsName); err != nil || string(b) != "not a socket" {
			t.Fatalf("the regular file is now %q, %v", b, err)
		}
	})
	t.Run("a socket another process listens on", func(t *testing.T) {
		metricsDir(t)
		ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: metricsName, Net: "unix"})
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
		m, ok := startMetrics(t, f, c, nil, os.Geteuid())
		if ok || m.Serving() {
			t.Fatal("an occupied path was taken")
		}
		m.Close()
		conn, err := net.Dial("unix", metricsName)
		if err != nil {
			t.Fatalf("the occupying listener is no longer reachable after the teardown: %v", err)
		}
		_ = conn.Close()
	})
}

// startRecording makes and serves a metrics socket whose start records its
// instance through record, closed at the test's end; ok is Listen's answer.
func startRecording(t *testing.T, record func() error) (*dm.MetricsServer, bool) {
	t.Helper()
	f := directmediafake.NewFacts(classifyAt, eligibleSnapshot(classifyAt, 7))
	m := dm.NewMetricsServer(dm.MetricsConfig{Socket: metricsName, Peer: os.Geteuid(), Facts: f,
		Counters: dm.NewCounters(classifyAt), Resolver: "off", Now: f.Now,
		Instance: "0123456789abcdef0123456789abcdef", Record: record})
	ok := m.Listen()
	go m.Serve()
	t.Cleanup(m.Close)
	return m, ok
}

// staleMetricsSocket leaves at the path a socket no process listens on, and
// answers it as it was made.
func staleMetricsSocket(t *testing.T) os.FileInfo {
	t.Helper()
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: metricsName, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	_ = ln.Close()
	fi, err := os.Lstat(metricsName)
	if err != nil {
		t.Fatal(err)
	}
	return fi
}

// TestAStartRecordsItsInstanceHoldingThePathsLockBeforeItJudgesThePath: a
// start records its instance once it holds the lock beside the socket's path
// and before it judges what the path holds, then makes the socket: the record
// comes with the lock held and a stale socket still at the path; a record
// that fails leaves the path as it is, the stale socket included, makes no
// socket and says why by its errno, naming no path; a start that cannot take
// the lock records nothing.
func TestAStartRecordsItsInstanceHoldingThePathsLockBeforeItJudgesThePath(t *testing.T) {
	t.Run("a record that succeeds", func(t *testing.T) {
		metricsDir(t)
		stale := staleMetricsSocket(t)
		records := 0
		m, ok := startRecording(t, func() error {
			records++
			other, err := fsutil.OpenLockFile(".", metricsName+".lock")
			if err != nil {
				return err
			}
			defer other.Close()
			if err := fsutil.TryLock(other); !errors.Is(err, fsutil.ErrLocked) {
				t.Errorf("the record came with the path's lock answering %v, want it held", err)
			}
			if now, err := os.Lstat(metricsName); err != nil || !os.SameFile(now, stale) {
				t.Errorf("the record came once the path was judged (%v)", err)
			}
			return nil
		})
		if !ok || !m.Serving() || records != 1 {
			t.Fatalf("the start answered %v, serving %v, after %d records; want it serving after one", ok, m.Serving(), records)
		}
	})
	t.Run("a record that fails", func(t *testing.T) {
		rec := loggingtest.Record(t)
		metricsDir(t)
		stale := staleMetricsSocket(t)
		failed := func() error {
			return &fs.PathError{Op: "rename", Path: "/data/direct-media-instance", Err: syscall.EISDIR}
		}
		if m, ok := startRecording(t, failed); ok || m.Serving() {
			t.Fatal("a start whose record failed made the socket")
		}
		if now, err := os.Lstat(metricsName); err != nil || !os.SameFile(now, stale) {
			t.Fatalf("the path was not left as it was (%v)", err)
		}
		got := rec.Lines("direct media: this start's instance cannot be recorded, so the metrics socket is not made; the eligible class is refused")
		if len(got) != 1 || !strings.Contains(got[0], syscall.EISDIR.Error()) || strings.Contains(got[0], "/data") {
			t.Errorf("the start said %q, want once why, by its errno and naming no path", got)
		}
	})
	t.Run("the path's lock held by another starter", func(t *testing.T) {
		metricsDir(t)
		held, err := fsutil.OpenLockFile(".", metricsName+".lock")
		if err == nil {
			err = fsutil.TryLock(held)
		}
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = held.Close() })
		records := 0
		if m, ok := startRecording(t, func() error { records++; return nil }); ok || m.Serving() || records != 0 {
			t.Fatalf("a start beside a held lock answered %v, serving %v, after %d records; want neither, and none", ok, m.Serving(), records)
		}
	})
}
