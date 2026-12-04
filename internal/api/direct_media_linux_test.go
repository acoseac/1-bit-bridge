//go:build linux

package api

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/metrics"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/quic-go/quic-go/http3"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

// The classes and counts read back from the metrics socket, never from the
// counters' fields (the plan's §5.3 and §6.3). The socket is bound by its
// basename in a directory of the test's own, which the test moves into, so
// these tests are not parallel.

// dmMetrics serves the fixture's metrics socket and answers a reader of its
// document.
func (fx *dmFixture) dmMetrics() func() directmedia.MetricsDocument {
	t := fx.t
	t.Chdir(t.TempDir())
	m := directmedia.NewMetricsServer(directmedia.MetricsConfig{Socket: "m.sock", Peer: os.Geteuid(), Facts: fx.facts,
		Learned: fx.learned, Counters: fx.counters, Resolver: "off", Now: fx.facts.Now})
	if !m.Listen() {
		t.Fatal("the metrics socket was not made")
	}
	go m.Serve()
	t.Cleanup(m.Close)
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", "m.sock")
		}}}
	return func() directmedia.MetricsDocument {
		t.Helper()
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
}

// classBytes is doc's count for c.
func classBytes(doc directmedia.MetricsDocument, c directmedia.Class) uint64 {
	b := doc.Bytes
	return map[directmedia.Class]uint64{
		directmedia.ClassEligible: b.Eligible, directmedia.ClassPreCutoff: b.PreCutoff,
		directmedia.ClassPublicationPending: b.PublicationPending, directmedia.ClassOperatorRollback: b.OperatorRollback,
		directmedia.ClassNotMigrated: b.NotMigrated, directmedia.ClassVerified: b.Verified,
		directmedia.ClassLocalVariant: b.LocalVariant, directmedia.ClassNonR2Source: b.NonR2Source,
		directmedia.ClassLapsedExport: b.LapsedExport,
	}[c]
}

// refusedCount is doc's count for r.
func refusedCount(doc directmedia.MetricsDocument, r directmedia.Refusal) uint64 {
	return map[directmedia.Refusal]uint64{
		directmedia.RefusalDirectMediaRequired: doc.Refused.DirectMediaRequired,
		directmedia.RefusalPolicyUnavailable:   doc.Refused.PolicyUnavailable,
		directmedia.RefusalLibraryHeld:         doc.Refused.LibraryHeld,
	}[r]
}

// totalBytes is every class's count.
func totalBytes(doc directmedia.MetricsDocument) uint64 {
	var n uint64
	for _, c := range directmedia.Classes() {
		n += classBytes(doc, c)
	}
	return n
}

// TestEachRowOfTheTableIsServedAndCountedInItsClassOnEveryRoute: §5.3's
// rows, the marker's rows and the classes decided before the policy, in
// each of its three columns (the policy current, stale, none taken), on a
// ranged /v1/read, a /v1/download and a HEAD of each: what each serves or
// refuses, its code, and its class's bytes, or its refusal, read back from
// the metrics socket.
func TestEachRowOfTheTableIsServedAndCountedInItsClassOnEveryRoute(t *testing.T) {
	fx := newDMFixture(t, nil)
	metrics := fx.dmMetrics()
	old := "2.0"
	type outcome struct {
		class   directmedia.Class
		refusal directmedia.Refusal
	}
	served := func(c directmedia.Class) outcome { return outcome{class: c} }
	refused := func(r directmedia.Refusal) outcome { return outcome{refusal: r} }
	noCutoff := func(s *directmedia.Snapshot) { s.Policy.Taken.LegacyCutoff = nil }
	rows := []struct {
		name    string
		path    string
		variant bool
		version *string
		change  func(*directmedia.Snapshot)
		want    [3]outcome // current, stale, none taken
	}{
		{name: "row 1: a local marker", path: dmSmall, change: func(s *directmedia.Snapshot) {
			s.Marker = directmedia.MarkerReading{State: directmedia.MigrationLocal}
		}, want: [3]outcome{served(directmedia.ClassNotMigrated), served(directmedia.ClassNotMigrated), served(directmedia.ClassNotMigrated)}},
		{name: "row 2: a verified marker", path: dmSmall, change: func(s *directmedia.Snapshot) {
			s.Marker = directmedia.MarkerReading{State: directmedia.MigrationVerified}
		}, want: [3]outcome{served(directmedia.ClassVerified), served(directmedia.ClassVerified), served(directmedia.ClassVerified)}},
		{name: "row 3: a rollback", path: dmSmall, change: func(s *directmedia.Snapshot) {
			s.Policy.Taken.DeliveryMode = directmedia.DeliveryBridge
		}, want: [3]outcome{served(directmedia.ClassOperatorRollback), served(directmedia.ClassOperatorRollback), refused(directmedia.RefusalPolicyUnavailable)}},
		{name: "row 4: a publication listed", path: dmSmall, change: func(s *directmedia.Snapshot) {
			s.Policy.Taken.PublicationPending = []directmedia.Representation{{Path: "Artist/Album/small.flac"}}
		}, want: [3]outcome{served(directmedia.ClassPublicationPending), served(directmedia.ClassPublicationPending), refused(directmedia.RefusalPolicyUnavailable)}},
		{name: "row 5: before the cutoff", path: dmSmall, change: noCutoff,
			want: [3]outcome{served(directmedia.ClassPreCutoff), served(directmedia.ClassPreCutoff), refused(directmedia.RefusalPolicyUnavailable)}},
		{name: "row 6: eligible", path: dmSmall,
			want: [3]outcome{served(directmedia.ClassEligible), refused(directmedia.RefusalPolicyUnavailable), refused(directmedia.RefusalPolicyUnavailable)}},
		{name: "row 7: an app below the cutoff", path: dmSmall, version: &old,
			want: [3]outcome{refused(directmedia.RefusalDirectMediaRequired), refused(directmedia.RefusalDirectMediaRequired), refused(directmedia.RefusalPolicyUnavailable)}},
		{name: "a rendition", path: dmSmall, variant: true,
			want: [3]outcome{served(directmedia.ClassLocalVariant), served(directmedia.ClassLocalVariant), served(directmedia.ClassLocalVariant)}},
		{name: "a routed track", path: "Upstream/ok.flac",
			want: [3]outcome{served(directmedia.ClassNonR2Source), served(directmedia.ClassNonR2Source), served(directmedia.ClassNonR2Source)}},
		{name: "a file outside the mount", path: dmOutside,
			want: [3]outcome{served(directmedia.ClassNonR2Source), served(directmedia.ClassNonR2Source), served(directmedia.ClassNonR2Source)}},
	}
	columns := []struct {
		name   string
		change func(*directmedia.Snapshot)
	}{
		{"the policy current", nil},
		{"the policy stale", func(s *directmedia.Snapshot) {
			s.Policy.State = directmedia.PolicyStale
			s.Policy.Taken.ValidUntil = s.PolledAt
		}},
		{"no policy taken", func(s *directmedia.Snapshot) { s.Policy = directmedia.PolicyReading{State: directmedia.PolicyNone} }},
	}
	codes := map[directmedia.Refusal]struct {
		status int
		code   string
	}{
		directmedia.RefusalDirectMediaRequired: {http.StatusForbidden, "direct_media_required"},
		directmedia.RefusalPolicyUnavailable:   {http.StatusServiceUnavailable, "policy_unavailable"},
	}
	for _, row := range rows {
		for ci, col := range columns {
			for _, route := range []struct {
				method, endpoint, rng string
				status                int
			}{
				{http.MethodGet, "/v1/read", "bytes=0-99", http.StatusPartialContent},
				{http.MethodGet, "/v1/download", "", http.StatusOK},
				{http.MethodHead, "/v1/read", "bytes=0-99", http.StatusPartialContent},
				{http.MethodHead, "/v1/download", "", http.StatusOK},
			} {
				t.Run(row.name+", "+col.name+", "+route.method+" "+route.endpoint, func(t *testing.T) {
					fx.set(func(s *directmedia.Snapshot) {
						if row.change != nil {
							row.change(s)
						}
						if col.change != nil && s.Policy.Taken != nil {
							col.change(s)
						}
					})
					target := route.endpoint + "?path=" + row.path
					if row.variant {
						target += "&variant=" + dmVariant
					}
					q := dmRequest{method: route.method, target: target, version: row.version}
					if route.rng != "" {
						q.header = map[string]string{"Range": route.rng}
					}
					before := metrics()
					resp, body := fx.do(q)
					after := metrics()
					want := row.want[ci]
					if want.refusal != "" {
						c := codes[want.refusal]
						if resp.StatusCode != c.status || resp.Header.Get("X-Onebit-Error-Code") != c.code {
							t.Fatalf("answered %d, code %q; want %d %q", resp.StatusCode, resp.Header.Get("X-Onebit-Error-Code"), c.status, c.code)
						}
						if !fx.countsFinal(t) {
							return
						}
						if got := refusedCount(after, want.refusal) - refusedCount(before, want.refusal); got != 1 || totalBytes(after) != totalBytes(before) {
							t.Errorf("the refusal counted %d, and %d bytes; want 1 and none", got, totalBytes(after)-totalBytes(before))
						}
						return
					}
					if resp.StatusCode >= 300 || resp.Header.Get("X-Onebit-Error-Code") != "" {
						t.Fatalf("answered %d, code %q; want it served", resp.StatusCode, resp.Header.Get("X-Onebit-Error-Code"))
					}
					if route.method == http.MethodGet && len(body) == 0 {
						t.Error("a GET served no body")
					}
					if !fx.countsFinal(t) {
						return
					}
					got := classBytes(after, want.class) - classBytes(before, want.class)
					if got != uint64(len(body)) || totalBytes(after)-totalBytes(before) != got {
						t.Errorf("counted %d bytes as %s and %d in all, for a body of %d", got, want.class,
							totalBytes(after)-totalBytes(before), len(body))
					}
				})
			}
		}
	}
}

// TestTheCountersCountTheBodyBytesEachTransportTook: a full GET adds the
// file's size; a range a-b, b-a+1; a HEAD, a 304, a 412 and a 416 nothing;
// a routed track's body its length, its upstream's error and a 203
// nothing; a rendition through either route, local_variant; a client that
// hangs up mid-body what its writer accepted, never more than the size;
// concurrent transfers sum exactly.
func TestTheCountersCountTheBodyBytesEachTransportTook(t *testing.T) {
	fx := newDMFixture(t, nil)
	metrics := fx.dmMetrics()
	fx.set(func(s *directmedia.Snapshot) { s.Marker = directmedia.MarkerReading{State: directmedia.MigrationLocal} })
	notMigrated := func() uint64 { return classBytes(metrics(), directmedia.ClassNotMigrated) }
	for _, c := range []struct {
		name  string
		q     dmRequest
		class directmedia.Class
		want  uint64
	}{
		{"a full GET", dmRequest{target: "/v1/download?path=" + dmSmall}, directmedia.ClassNotMigrated, dmSmallLen},
		{"a range", dmRequest{target: "/v1/download?path=" + dmSmall, header: map[string]string{"Range": "bytes=100-299"}}, directmedia.ClassNotMigrated, 200},
		{"a HEAD", dmRequest{method: http.MethodHead, target: "/v1/download?path=" + dmSmall}, directmedia.ClassNotMigrated, 0},
		{"a 304", dmRequest{target: "/v1/download?path=" + dmSmall, header: map[string]string{"If-Modified-Since": goldenModTime.Format(http.TimeFormat)}}, directmedia.ClassNotMigrated, 0},
		{"a 412", dmRequest{target: "/v1/download?path=" + dmSmall, header: map[string]string{"If-Unmodified-Since": goldenModTime.Add(-time.Hour).Format(http.TimeFormat)}}, directmedia.ClassNotMigrated, 0},
		{"a 416", dmRequest{target: "/v1/download?path=" + dmSmall, header: map[string]string{"Range": "bytes=90000-90001"}}, directmedia.ClassNotMigrated, 0},
		{"a routed body", dmRequest{target: "/v1/download?path=Upstream/ok.flac"}, directmedia.ClassNonR2Source, 14},
		{"a routed track's upstream error", dmRequest{target: "/v1/download?path=Upstream/refused.flac"}, directmedia.ClassNonR2Source, 0},
		{"a routed track's 203", dmRequest{target: "/v1/download?path=Upstream/nonauthoritative.flac"}, directmedia.ClassNonR2Source, 0},
		{"a rendition downloaded", dmRequest{target: "/v1/download?path=" + dmSmall + "&variant=" + dmVariant}, directmedia.ClassLocalVariant, 512},
		{"a rendition read", dmRequest{target: "/v1/read?path=" + dmSmall + "&variant=" + dmVariant, header: map[string]string{"Range": "bytes=0-9"}}, directmedia.ClassLocalVariant, 10},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := metrics()
			fx.do(c.q)
			after := metrics()
			if !fx.countsFinal(t) {
				return
			}
			if got := classBytes(after, c.class) - classBytes(before, c.class); got != c.want || totalBytes(after)-totalBytes(before) != c.want {
				t.Errorf("counted %d as %s, %d in all; want %d", got, c.class, totalBytes(after)-totalBytes(before), c.want)
			}
		})
	}
	t.Run("a client that hangs up mid-body", func(t *testing.T) {
		before := notMigrated()
		ended := make(chan struct{})
		h := fx.srv.Handler()
		var took summingWriter
		hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer close(ended)
			took.ResponseWriter = w
			h.ServeHTTP(&took, r)
		}))
		defer hs.Close()
		req, _ := http.NewRequest(http.MethodGet, hs.URL+"/v1/download?path="+dmBig, nil)
		req.Header.Set("Authorization", "Bearer "+fx.token)
		tr := &http.Transport{DisableKeepAlives: true}
		resp, err := (&http.Client{Transport: tr}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(resp.Body, make([]byte, 64<<10)); err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		tr.CloseIdleConnections()
		// The handler ends once its writes fail; its count is final then.
		within(t, ended, "the handler's end")
		got := notMigrated() - before
		if !fx.countsFinal(t) {
			return
		}
		if got == 0 || got >= dmBigSize || got != uint64(took.n) {
			t.Errorf("a body the client left counted %d, want the %d its transport took, short of %d", got, took.n, dmBigSize)
		}
	})
	t.Run("concurrent transfers", func(t *testing.T) {
		before := notMigrated()
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				fx.do(dmRequest{target: "/v1/download?path=" + dmSmall})
			}()
		}
		// Every worker has returned, so countsFinal reads every one's
		// result: a request any of them did not see end leaves the sum
		// uncompared.
		wg.Wait()
		if got := notMigrated() - before; fx.countsFinal(t) && got != 8*dmSmallLen {
			t.Errorf("eight transfers counted %d, want %d", got, 8*dmSmallLen)
		}
	})
}

// TestARootAddedBetweenTheResolutionAndTheOpenChangesNothing: one root,
// the mount; a root named like the path's first element is added between
// the resolution and the open; the request is opened, classified and
// counted as the mount's file it resolved to, never the new root's (§5.8).
func TestARootAddedBetweenTheResolutionAndTheOpenChangesNothing(t *testing.T) {
	fx := newDMFixture(t, nil)
	metrics := fx.dmMetrics()
	fx.set(func(s *directmedia.Snapshot) { s.Policy.Taken.LegacyCutoff = nil })
	fx.srv.resolver.SetRoots([]string{fx.r2})
	inMount, other := filepath.Join(fx.r2, "B", "song.flac"), filepath.Join(fx.dir, "B", "song.flac")
	for p, seed := range map[string]byte{inMount: 31, other: 37} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		writeGoldenFile(t, p, goldenBytes(4096, seed))
	}
	fx.srv.afterResolve = func() { fx.srv.resolver.SetRoots([]string{fx.r2, filepath.Join(fx.dir, "B")}) }
	before := metrics()
	resp, body := fx.do(dmRequest{target: "/v1/download?path=B/song.flac"})
	after := metrics()
	if resp.StatusCode != http.StatusOK || string(body) != string(goldenBytes(4096, 31)) {
		t.Fatalf("answered %d with %d bytes, want the mount's file", resp.StatusCode, len(body))
	}
	if !fx.countsFinal(t) {
		return
	}
	if got := classBytes(after, directmedia.ClassPreCutoff) - classBytes(before, directmedia.ClassPreCutoff); got != 4096 ||
		classBytes(after, directmedia.ClassNonR2Source) != classBytes(before, directmedia.ClassNonR2Source) {
		t.Errorf("counted %d as pre_cutoff and %d as non_r2_source; want the mount's 4096 and none",
			got, classBytes(after, directmedia.ClassNonR2Source)-classBytes(before, directmedia.ClassNonR2Source))
	}
}

// TestAnHTTP3StreamIsCutWhereTheHoldIsPlaced: the API serves HTTP/3 through
// the same chain; an eligible download over it is admitted, its write
// deadline set through quic-go's response writer, and the hold placed
// mid-body resets the stream with the abort's error code, short of the
// file.
func TestAnHTTP3StreamIsCutWhereTheHoldIsPlaced(t *testing.T) {
	fx := newDMFixture(t, nil)
	cert, pool := selfSignedLoopback(t)
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	h3 := &http3.Server{Handler: fx.srv.Handler(),
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, NextProtos: []string{http3.NextProtoH3}}}
	go func() { _ = h3.Serve(pc) }()
	t.Cleanup(func() { _ = h3.Close(); _ = pc.Close() })
	tr := &http3.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: pool, NextProtos: []string{http3.NextProtoH3}}}
	t.Cleanup(func() { _ = tr.Close() })
	req, _ := http.NewRequest(http.MethodGet, "https://"+pc.LocalAddr().String()+"/v1/download?path="+dmBig, nil)
	req.Header.Set("Authorization", "Bearer "+fx.token)
	req.Header.Set("X-Client-Version", "2.4")
	ctx, cancel := context.WithTimeout(context.Background(), guardWait)
	defer cancel()
	resp, err := (&http.Client{Transport: tr}).Do(req.WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("an eligible download over HTTP/3 answered %d, want it admitted", resp.StatusCode)
	}
	if _, err := io.ReadFull(resp.Body, make([]byte, 64<<10)); err != nil {
		t.Fatal(err)
	}
	fx.set(heldBy("fair_use"))
	n, err := io.Copy(io.Discard, resp.Body)
	var h3Err *http3.Error
	if !errors.As(err, &h3Err) || !h3Err.Remote || h3Err.ErrorCode != http3.ErrCodeInternalError {
		t.Fatalf("the stream ended with %v (%T), want the server's reset", err, err)
	}
	if n+64<<10 >= dmBigSize {
		t.Errorf("the client read %d bytes of %d, want the stream cut short", n+64<<10, dmBigSize)
	}
}

// selfSignedLoopback is a certificate for 127.0.0.1 and the pool that
// trusts it.
func selfSignedLoopback(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "dm-test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, pool
}

// flushFailingWriter is a transport that takes a write deadline and whose
// flush answers err, as one whose client went away does.
type flushFailingWriter struct {
	*httptest.ResponseRecorder
	err     error
	flushes int
}

func (w *flushFailingWriter) SetWriteDeadline(time.Time) error { return nil }

func (w *flushFailingWriter) FlushError() error {
	w.flushes++
	return w.err
}

// TestAFlushThatFailsThroughTheChainEndsNoCompletedDownload: an eligible
// download through Server.Handler(), the library hold admitting it, its
// end's flush failing through every writer of the chain as a client gone
// away fails it: it is not cut, the bytes its writes took stay counted,
// and the request log records it with no download_complete line.
func TestAFlushThatFailsThroughTheChainEndsNoCompletedDownload(t *testing.T) {
	rec := loggingtest.Record(t)
	fx := newDMFixture(t, nil)
	metrics := fx.dmMetrics()
	w := &flushFailingWriter{ResponseRecorder: httptest.NewRecorder(), err: errors.New("the client went away")}
	req := httptest.NewRequest(http.MethodGet, "/v1/download?path="+dmBig, nil)
	req.Header.Set("Authorization", "Bearer "+fx.token)
	req.Header.Set("X-Client-Version", "2.4")
	before := metrics()
	fx.srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK || w.Body.Len() != dmBigSize || w.flushes == 0 {
		t.Fatalf("answered %d with %d bytes after %d flushes, want the whole body and its end's flush", w.Code, w.Body.Len(), w.flushes)
	}
	if got := classBytes(metrics(), directmedia.ClassEligible) - classBytes(before, directmedia.ClassEligible); got != dmBigSize {
		t.Errorf("counted %d eligible bytes, want the %d its writes took", got, dmBigSize)
	}
	if got := rec.Lines("download_complete"); len(got) != 0 {
		t.Errorf("a body whose flush failed was recorded as a completed download: %q", got)
	}
	if got := rec.Lines("http"); len(got) != 1 || strings.Contains(got[0], "cut=true") {
		t.Errorf("the access records are %q, want one, not cut", got)
	}
}

// panickingWriter is a transport that takes a write deadline and panics
// with boom once it has taken after bytes.
type panickingWriter struct {
	*httptest.ResponseRecorder
	after int
	boom  error
}

func (w *panickingWriter) SetWriteDeadline(time.Time) error { return nil }

func (w *panickingWriter) Write(p []byte) (int, error) {
	if w.Body.Len() >= w.after {
		panic(w.boom)
	}
	return w.ResponseRecorder.Write(p)
}

// throughputSamples is how many samples proto's download throughput
// histogram holds.
func throughputSamples(t *testing.T, proto string) uint64 {
	t.Helper()
	var m dto.Metric
	if err := metrics.HTTPDownloadThroughputMbps.WithLabelValues(proto).(prometheus.Metric).Write(&m); err != nil {
		t.Fatal(err)
	}
	return m.GetHistogram().GetSampleCount()
}

// TestARecoveredPanicIsNoCompletedDownload: a download of the eligible
// original through Server.Handler() whose transport panics once it has taken
// 2 MiB, with direct media on and off: the recoverer logs the panic and
// returns, and the request log records the response, its 2 MiB taken, as no
// completed download, no throughput sample observed.
func TestARecoveredPanicIsNoCompletedDownload(t *testing.T) {
	for _, on := range []bool{true, false} {
		t.Run(map[bool]string{true: "direct media on", false: "direct media off"}[on], func(t *testing.T) {
			rec := loggingtest.Record(t)
			fx := newDMFixture(t, nil)
			if !on {
				fx.srv.WithDirectMedia(nil)
			}
			w := &panickingWriter{ResponseRecorder: httptest.NewRecorder(), after: 2 << 20, boom: errors.New("boom")}
			req := httptest.NewRequest(http.MethodGet, "/v1/download?path="+dmBig, nil)
			req.Header.Set("Authorization", "Bearer "+fx.token)
			req.Header.Set("X-Client-Version", "2.4")
			samples := throughputSamples(t, "http/1.1")
			fx.srv.Handler().ServeHTTP(w, req)
			if got := rec.Lines("http"); len(got) != 1 || !strings.Contains(got[0], "status=200") || !strings.Contains(got[0], "bytes=2097152") {
				t.Errorf("the access records are %q, want one 200 with its 2 MiB taken", got)
			}
			if got := rec.Lines("panic recovered"); len(got) != 1 || !strings.Contains(got[0], "panic=boom") {
				t.Errorf("the panic was logged as %q, want once, carrying boom", got)
			}
			if got := rec.Lines("download_complete"); len(got) != 0 {
				t.Errorf("a body a panic ended was recorded as a completed download: %q", got)
			}
			if got := throughputSamples(t, "http/1.1"); got != samples {
				t.Errorf("the throughput histogram holds %d samples, %d before; want none observed", got, samples)
			}
		})
	}
}

// headerHook is a transport that runs then once a status is written.
type headerHook struct {
	http.ResponseWriter
	then func()
}

func (h headerHook) WriteHeader(code int) {
	h.ResponseWriter.WriteHeader(code)
	h.then()
}

func (h headerHook) Unwrap() http.ResponseWriter { return h.ResponseWriter }

// TestAHeadIsAnsweredWholeWhenTheLibraryIsHeldAfterItsHeaders: an admitted
// HEAD of an eligible original, the library held once its status is
// written: a 200, and a 416 for a range past the file, whose error text the
// transport suppresses: the client receives its status and no body, and no
// cut is recorded or said.
func TestAHeadIsAnsweredWholeWhenTheLibraryIsHeldAfterItsHeaders(t *testing.T) {
	for _, c := range []struct {
		name, rng string
		status    int
	}{
		{"a HEAD's 200", "", http.StatusOK},
		{"a HEAD of a range past the file", "bytes=99999999-", http.StatusRequestedRangeNotSatisfiable},
	} {
		t.Run(c.name, func(t *testing.T) {
			header := map[string]string{}
			if c.rng != "" {
				header["Range"] = c.rng
			}
			answeredWholeOnceHeldAfterItsHeaders(t, http.MethodHead, header, c.status)
		})
	}
}

// TestAFailedPreconditionIsAnsweredWholeWhenTheLibraryIsHeldAfterItsHeaders:
// an admitted GET of an eligible original whose If-Unmodified-Since names a
// time before the file's, the library held once http.ServeContent has
// written its 412, for which it writes nothing more: the client receives
// the 412 and no body, and no cut is recorded or said.
func TestAFailedPreconditionIsAnsweredWholeWhenTheLibraryIsHeldAfterItsHeaders(t *testing.T) {
	answeredWholeOnceHeldAfterItsHeaders(t, http.MethodGet, map[string]string{
		"If-Unmodified-Since": goldenModTime.Add(-time.Hour).Format(http.TimeFormat)}, http.StatusPreconditionFailed)
}

// answeredWholeOnceHeldAfterItsHeaders sends method for the eligible small
// original with header, a real client over HTTP/1.1, the library held once
// the response's status is written, and requires status, then, its record
// let go, a body that ends with no byte before the request's bound, one
// access record of it, not cut, and no cut said.
func answeredWholeOnceHeldAfterItsHeaders(t *testing.T, method string, header map[string]string, status int) {
	t.Helper()
	rec := loggingtest.ParkOn(t, "http")
	defer rec.Release()
	fx := newDMFixture(t, nil)
	h := fx.srv.Handler()
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(headerHook{w, func() { fx.set(heldBy("fair_use")) }}, r)
	}))
	t.Cleanup(hs.Close)
	// A cut response's record is held where it is logged, which holds the
	// cut from its transport: the request is bounded past it.
	ctx, cancel := context.WithTimeout(context.Background(), guardWait)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, method, hs.URL+"/v1/download?path="+dmSmall, nil)
	req.Header.Set("Authorization", "Bearer "+fx.token)
	req.Header.Set("X-Client-Version", "2.4")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
	if err != nil {
		t.Fatalf("the %s was not answered: %v", method, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != status {
		t.Fatalf("the %s answered %d, want %d", method, resp.StatusCode, status)
	}
	// The response's end comes after its record, which is held where it is
	// logged: the record is let go before the body is read to its end.
	rec.Wait(t)
	rec.Release()
	if body, err := io.ReadAll(resp.Body); err != nil || len(body) != 0 {
		t.Fatalf("the %s's body read %d bytes and ended %v, want none and its end", method, len(body), err)
	}
	if got := rec.Lines("http"); len(got) != 1 || strings.Contains(got[0], "cut=true") {
		t.Errorf("the access records are %q, want one, not cut", got)
	}
	if got := rec.Lines("direct media: the library hold cut a body it no longer admits"); len(got) != 0 {
		t.Errorf("a cut was said: %q", got)
	}
}

// smallWriteBuffers is a listener whose connections send through a small
// kernel buffer, so a body the client does not read blocks its writer
// mid-body.
type smallWriteBuffers struct{ net.Listener }

func (l smallWriteBuffers) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if tc, ok := c.(*net.TCPConn); ok {
		_ = tc.SetWriteBuffer(16 << 10)
	}
	return c, err
}

// TestARealClientSeesTheCutAsAnIncompleteResponse: over HTTP/1.1 and over
// HTTP/2, a real client reading an eligible download, the writer blocked
// mid-body on small kernel buffers while it reads nothing more, the library
// held: the client reads on and its body ends in an error, short of the
// file, past the hold no more than was on its way when the next bounded
// write was cut (under 256 KiB, where a body ended only by its deadline
// reads on for seconds), the cut said once, and the request log holds one
// record of the response, marked cut. HTTP/1.1's bound is its buffers'.
// HTTP/2's client reads the stream into a buffer of its own ahead of the
// test, so its stream window is 64 KiB: past the hold it holds at most that
// beside the one 32 KiB write under way and the kernel's buffers.
func TestARealClientSeesTheCutAsAnIncompleteResponse(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		t.Run(map[bool]string{false: "HTTP/1.1", true: "HTTP/2"}[h2], func(t *testing.T) {
			rec := loggingtest.Record(t)
			fx := newDMFixture(t, nil)
			hs := httptest.NewUnstartedServer(fx.srv.Handler())
			hs.Listener = smallWriteBuffers{hs.Listener}
			if hs.EnableHTTP2 = h2; h2 {
				hs.StartTLS()
			} else {
				hs.Start()
			}
			t.Cleanup(hs.Close)
			client := hs.Client()
			tr := client.Transport.(*http.Transport)
			tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
				c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
				if tc, ok := c.(*net.TCPConn); ok {
					_ = tc.SetReadBuffer(16 << 10)
				}
				return c, err
			}
			if h2 {
				tr.HTTP2 = &http.HTTP2Config{MaxReceiveBufferPerStream: 64 << 10}
			}
			ctx, cancel := context.WithTimeout(context.Background(), guardWait)
			defer cancel()
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, hs.URL+"/v1/download?path="+dmBig, nil)
			req.Header.Set("Authorization", "Bearer "+fx.token)
			req.Header.Set("X-Client-Version", "2.4")
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK || (resp.ProtoMajor == 2) != h2 {
				t.Fatalf("answered %d over %s, want 200 over HTTP/%d", resp.StatusCode, resp.Proto, map[bool]int{false: 1, true: 2}[h2])
			}
			if _, err := io.ReadFull(resp.Body, make([]byte, 64<<10)); err != nil {
				t.Fatal(err)
			}
			fx.set(heldBy("fair_use"))
			n, err := io.Copy(io.Discard, resp.Body)
			if err == nil || n+64<<10 >= dmBigSize {
				t.Fatalf("the client read %d of %d bytes and its body ended %v, want an error short of the file", n+64<<10, dmBigSize, err)
			}
			if n >= 256<<10 {
				t.Errorf("the client read %d bytes past the hold, want only what was on its way, under %d", n, 256<<10)
			}
			if got := rec.Lines("direct media: the library hold cut a body it no longer admits"); len(got) != 1 {
				t.Errorf("the cut was said %d times, want once", len(got))
			}
			if got := rec.Lines("http"); len(got) != 1 || !strings.Contains(got[0], "cut=true") {
				t.Errorf("the access records are %q, want one, marked cut", got)
			}
		})
	}
}

// zeroCreditRequest connects to hs as an HTTP/2 client that grants no
// flow-control credit and asks on stream 1 for the first 1,000 bytes of an
// eligible original, answering the framer; the connection ends with the
// test.
func zeroCreditRequest(t *testing.T, fx *dmFixture, hs *httptest.Server) *http2.Framer {
	t.Helper()
	conf := hs.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	conf.NextProtos = []string{"h2"}
	conn, err := tls.Dial("tcp", hs.Listener.Addr().String(), conf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(guardWait))
	if _, err := io.WriteString(conn, http2.ClientPreface); err != nil {
		t.Fatal(err)
	}
	fr := http2.NewFramer(conn, conn)
	if err := fr.WriteSettings(http2.Setting{ID: http2.SettingInitialWindowSize, Val: 0}); err != nil {
		t.Fatal(err)
	}
	var block bytes.Buffer
	enc := hpack.NewEncoder(&block)
	for _, f := range [][2]string{{":method", "GET"}, {":scheme", "https"}, {":authority", hs.Listener.Addr().String()},
		{":path", "/v1/read?path=" + dmSmall}, {"authorization", "Bearer " + fx.token}, {"x-client-version", "2.4"},
		{"range", "bytes=0-999"}} {
		_ = enc.WriteField(hpack.HeaderField{Name: f[0], Value: f[1]})
	}
	if err := fr.WriteHeaders(http2.HeadersFrameParam{StreamID: 1, BlockFragment: block.Bytes(), EndStream: true, EndHeaders: true}); err != nil {
		t.Fatal(err)
	}
	return fr
}

// statusOf is the :status a HEADERS frame carries, the first of its
// connection.
func statusOf(t *testing.T, f *http2.HeadersFrame) string {
	t.Helper()
	fields, err := hpack.NewDecoder(4096, nil).DecodeFull(f.HeaderBlockFragment())
	if err != nil {
		t.Fatal(err)
	}
	for _, hf := range fields {
		if hf.Name == ":status" {
			return hf.Value
		}
	}
	return ""
}

// readToHeaders reads fr's frames, answering its peer's settings, until
// stream 1's headers, a 206, and fails on any byte of the body.
func readToHeaders(t *testing.T, fr *http2.Framer) {
	t.Helper()
	for {
		f, err := fr.ReadFrame()
		if err != nil {
			t.Fatalf("reading the answer: %v", err)
		}
		switch f := f.(type) {
		case *http2.SettingsFrame:
			if !f.IsAck() {
				_ = fr.WriteSettingsAck()
			}
		case *http2.HeadersFrame:
			if f.StreamID == 1 {
				if s := statusOf(t, f); s != "206" {
					t.Fatalf("the range answered %s, want 206", s)
				}
				return
			}
		case *http2.DataFrame:
			if len(f.Data()) > 0 {
				t.Fatalf("%d bytes of the body were sent with no credit", len(f.Data()))
			}
		case *http2.RSTStreamFrame:
			t.Fatalf("stream %d was reset before its headers came", f.StreamID)
		}
	}
}

// TestAnHTTP2TailWaitingForFlowControlIsCutAtTheBodysEnd: a real HTTP/2
// client that grants no flow-control credit asks for an eligible range of
// 1,000 bytes, which the handler's writes leave in the HTTP/2 writer's
// buffer; the response's headers, a 206, come as the body's end flushes it,
// and the flush, blocked on the credit, ends at the write deadline, which no
// poll extends: the admitting confirmation is 3 s old, so it expires 2 s on
// and the server resets the stream, none of the body sent; the request log
// records the cut, 1,000 bytes taken, no completed download. HTTP/2 resets
// the stream at the deadline, before the handler's flush returns, so the
// record is waited for where it is logged.
func TestAnHTTP2TailWaitingForFlowControlIsCutAtTheBodysEnd(t *testing.T) {
	rec := loggingtest.ParkOn(t, "http")
	defer rec.Release()
	fx := newDMFixture(t, nil)
	hs := httptest.NewUnstartedServer(fx.srv.Handler())
	hs.EnableHTTP2 = true
	hs.StartTLS()
	t.Cleanup(hs.Close)
	fx.set(func(s *directmedia.Snapshot) { s.Hold.CheckedAt = s.Hold.CheckedAt.Add(-3 * time.Second) })
	fr := zeroCreditRequest(t, fx, hs)
	readToHeaders(t, fr)
	for reset := false; !reset; {
		f, err := fr.ReadFrame()
		if err != nil {
			t.Fatalf("waiting for the server's reset: %v", err)
		}
		switch f := f.(type) {
		case *http2.DataFrame:
			if len(f.Data()) > 0 {
				t.Fatalf("%d bytes of the body were sent with no credit", len(f.Data()))
			}
		case *http2.RSTStreamFrame:
			reset = f.StreamID == 1
		}
	}
	rec.Wait(t)
	rec.Release()
	if got := rec.Lines("http"); len(got) != 1 || !strings.Contains(got[0], "cut=true") || !strings.Contains(got[0], "bytes=1000") {
		t.Errorf("the access records are %q, want one, marked cut, 1000 bytes taken", got)
	}
	if got := rec.Lines("download_complete"); len(got) != 0 {
		t.Errorf("a cut tail was recorded as a completed download: %q", got)
	}
}

// TestAnHTTP2TailItsClientResetsIsCutWhereTheLibraryIsHeld: the same
// client, its confirmation fresh, the library held as the 206's headers
// come, then the stream reset from the client: the end's flush fails as a
// client gone fails it, and only the library hold, which no longer admits
// the body, makes that a cut: the request log records it, 1,000 bytes
// taken, no completed download. The server sends no reset on a stream its
// client reset, so the record is what is waited for.
func TestAnHTTP2TailItsClientResetsIsCutWhereTheLibraryIsHeld(t *testing.T) {
	rec := loggingtest.ParkOn(t, "http")
	defer rec.Release()
	fx := newDMFixture(t, nil)
	hs := httptest.NewUnstartedServer(fx.srv.Handler())
	hs.EnableHTTP2 = true
	hs.StartTLS()
	t.Cleanup(hs.Close)
	fr := zeroCreditRequest(t, fx, hs)
	readToHeaders(t, fr)
	fx.set(heldBy("fair_use"))
	if err := fr.WriteRSTStream(1, http2.ErrCodeCancel); err != nil {
		t.Fatal(err)
	}
	rec.Wait(t)
	rec.Release()
	if got := rec.Lines("http"); len(got) != 1 || !strings.Contains(got[0], "cut=true") || !strings.Contains(got[0], "bytes=1000") {
		t.Errorf("the access records are %q, want one, marked cut, 1000 bytes taken", got)
	}
	if got := rec.Lines("download_complete"); len(got) != 0 {
		t.Errorf("a cut tail was recorded as a completed download: %q", got)
	}
}

// summingWriter sums what its transport's writes took.
type summingWriter struct {
	http.ResponseWriter
	n int64
}

func (w *summingWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	w.n += int64(n)
	return n, err
}

func (w *summingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
