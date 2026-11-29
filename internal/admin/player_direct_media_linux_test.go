//go:build linux

package admin

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/directmedia/directmediafake"
)

// The console's counts read back from the metrics socket, bound by its
// basename in a directory the test moves into; not parallel.

// metrics serves p's metrics socket and answers a reader of its document.
func (p *playerDM) metrics(t *testing.T) func() directmedia.MetricsDocument {
	t.Helper()
	t.Chdir(t.TempDir())
	m := directmedia.NewMetricsServer(directmedia.MetricsConfig{Socket: "m.sock", Peer: os.Geteuid(), Facts: p.facts,
		Learned: p.learned, Counters: p.counters, Resolver: "off", Now: p.facts.Now})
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
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var doc directmedia.MetricsDocument
		if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
			t.Fatal(err)
		}
		return doc
	}
}

// TestTheConsolesBytesAreCountedInTheirClass: an eligible original the
// console plays counts as eligible, whatever app version a request names;
// its rendition as local_variant; a routed track's 200 as non_r2_source,
// and its upstream's 203 and its refusal nothing; a refusal of a held
// library one library_held and no byte.
func TestTheConsolesBytesAreCountedInTheirClass(t *testing.T) {
	p := newPlayerDM(t, nil)
	metrics := p.metrics(t)
	for _, c := range []struct {
		name, target string
		change       func(*directmedia.Snapshot)
		read         func(directmedia.MetricsDocument) uint64
		want         uint64
	}{
		{"an eligible original", "/api/player/audio?path=" + playerDMSmall, nil,
			func(d directmedia.MetricsDocument) uint64 { return d.Bytes.Eligible }, 8 << 10},
		{"its rendition", "/api/player/download?path=" + playerDMSmall + "&variant=" + playerDMCompact, nil,
			func(d directmedia.MetricsDocument) uint64 { return d.Bytes.LocalVariant }, 512},
		{"a routed track's 200", "/api/player/audio?path=Upstream/ok.flac", nil,
			func(d directmedia.MetricsDocument) uint64 { return d.Bytes.NonR2Source }, 14},
		{"a routed track's 203", "/api/player/audio?path=Upstream/nonauthoritative.flac", nil,
			func(d directmedia.MetricsDocument) uint64 { return d.Bytes.NonR2Source }, 0},
		{"a routed track's upstream refusal", "/api/player/audio?path=Upstream/refused.flac", nil,
			func(d directmedia.MetricsDocument) uint64 { return d.Bytes.NonR2Source }, 0},
		{"a held library's refusal", "/api/player/audio?path=" + playerDMSmall,
			func(s *directmedia.Snapshot) { s.Hold = directmediafake.Held(s.PolledAt, 8, "incident") },
			func(d directmedia.MetricsDocument) uint64 { return d.Refused.LibraryHeld }, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			p.set(c.change)
			before := metrics()
			p.get(http.MethodGet, c.target, map[string]string{"X-Client-Version": "1.0"})
			if got := c.read(metrics()) - c.read(before); got != c.want {
				t.Errorf("counted %d, want %d", got, c.want)
			}
		})
	}
}
