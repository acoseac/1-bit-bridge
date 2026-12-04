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

// consoleClassBytes is doc's count for c.
func consoleClassBytes(doc directmedia.MetricsDocument, c directmedia.Class) uint64 {
	b := doc.Bytes
	return map[directmedia.Class]uint64{
		directmedia.ClassEligible: b.Eligible, directmedia.ClassPreCutoff: b.PreCutoff,
		directmedia.ClassPublicationPending: b.PublicationPending, directmedia.ClassOperatorRollback: b.OperatorRollback,
		directmedia.ClassNotMigrated: b.NotMigrated, directmedia.ClassVerified: b.Verified,
		directmedia.ClassLocalVariant: b.LocalVariant, directmedia.ClassNonR2Source: b.NonR2Source,
		directmedia.ClassLapsedExport: b.LapsedExport,
	}[c]
}

// consoleTotalBytes is doc's count over every class.
func consoleTotalBytes(doc directmedia.MetricsDocument) uint64 {
	b := doc.Bytes
	return b.Eligible + b.PreCutoff + b.PublicationPending + b.OperatorRollback + b.NotMigrated + b.Verified +
		b.LocalVariant + b.NonR2Source + b.LapsedExport
}

// TestEachRowOfTheTableIsServedAndCountedOnTheConsolesRoutes: the API's
// table on the console's two routes, a ranged play, a download and a HEAD
// of each row in each of its three columns (the policy current, stale, none
// taken): the console never meets the cutoff, so an app below it is
// eligible there; every refusal is 503 policy_unavailable, counted and no
// byte; every body counts in its class exactly, and in no other.
func TestEachRowOfTheTableIsServedAndCountedOnTheConsolesRoutes(t *testing.T) {
	p := newPlayerDM(t, nil)
	metrics := p.metrics(t)
	served := func(c directmedia.Class) directmedia.Decision { return directmedia.Decision{Class: c} }
	refused := directmedia.Decision{Refusal: directmedia.RefusalPolicyUnavailable}
	rows := []struct {
		name    string
		target  string
		version string
		change  func(*directmedia.Snapshot)
		want    [3]directmedia.Decision // current, stale, none taken
	}{
		{"a local marker", "?path=" + playerDMSmall, "", func(s *directmedia.Snapshot) {
			s.Marker = directmedia.MarkerReading{State: directmedia.MigrationLocal}
		}, [3]directmedia.Decision{served(directmedia.ClassNotMigrated), served(directmedia.ClassNotMigrated), served(directmedia.ClassNotMigrated)}},
		{"a verified marker", "?path=" + playerDMSmall, "", func(s *directmedia.Snapshot) {
			s.Marker = directmedia.MarkerReading{State: directmedia.MigrationVerified}
		}, [3]directmedia.Decision{served(directmedia.ClassVerified), served(directmedia.ClassVerified), served(directmedia.ClassVerified)}},
		{"a rollback", "?path=" + playerDMSmall, "", func(s *directmedia.Snapshot) {
			s.Policy.Taken.DeliveryMode = directmedia.DeliveryBridge
		}, [3]directmedia.Decision{served(directmedia.ClassOperatorRollback), served(directmedia.ClassOperatorRollback), refused}},
		{"a publication listed", "?path=" + playerDMSmall, "", func(s *directmedia.Snapshot) {
			s.Policy.Taken.PublicationPending = []directmedia.Representation{{Path: playerDMSmall}}
		}, [3]directmedia.Decision{served(directmedia.ClassPublicationPending), served(directmedia.ClassPublicationPending), refused}},
		{"before the cutoff", "?path=" + playerDMSmall, "", func(s *directmedia.Snapshot) { s.Policy.Taken.LegacyCutoff = nil },
			[3]directmedia.Decision{served(directmedia.ClassPreCutoff), served(directmedia.ClassPreCutoff), refused}},
		{"eligible", "?path=" + playerDMSmall, "2.4", nil,
			[3]directmedia.Decision{served(directmedia.ClassEligible), refused, refused}},
		{"an app below the cutoff", "?path=" + playerDMSmall, "2.0", nil,
			[3]directmedia.Decision{served(directmedia.ClassEligible), refused, refused}},
		{"the compact tier's rendition", "?path=" + playerDMSmall + "&variant=" + playerDMCompact, "", nil,
			[3]directmedia.Decision{served(directmedia.ClassLocalVariant), served(directmedia.ClassLocalVariant), served(directmedia.ClassLocalVariant)}},
		{"a routed track", "?path=Upstream/ok.flac", "", nil,
			[3]directmedia.Decision{served(directmedia.ClassNonR2Source), served(directmedia.ClassNonR2Source), served(directmedia.ClassNonR2Source)}},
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
	for _, row := range rows {
		for ci, col := range columns {
			for _, route := range []struct {
				method, path, rng string
			}{
				{http.MethodGet, "/api/player/audio", "bytes=0-99"},
				{http.MethodGet, "/api/player/download", ""},
				{http.MethodHead, "/api/player/audio", ""},
			} {
				t.Run(row.name+", "+col.name+", "+route.method+" "+route.path, func(t *testing.T) {
					p.set(func(s *directmedia.Snapshot) {
						if row.change != nil {
							row.change(s)
						}
						if col.change != nil && s.Policy.Taken != nil {
							col.change(s)
						}
					})
					header := map[string]string{"X-Client-Version": row.version}
					if route.rng != "" {
						header["Range"] = route.rng
					}
					before := metrics()
					w := p.get(route.method, route.path+row.target, header)
					after := metrics()
					want := row.want[ci]
					if want.Refused() {
						if w.Code != http.StatusServiceUnavailable || w.Header().Get("X-Onebit-Error-Code") != "policy_unavailable" {
							t.Fatalf("answered %d, code %q; want 503 policy_unavailable", w.Code, w.Header().Get("X-Onebit-Error-Code"))
						}
						if got := after.Refused.PolicyUnavailable - before.Refused.PolicyUnavailable; got != 1 {
							t.Errorf("the refusal counted %d, want 1", got)
						}
						if got := consoleTotalBytes(after) - consoleTotalBytes(before); got != 0 {
							t.Errorf("the refusal counted %d body bytes", got)
						}
						return
					}
					if w.Code >= 300 || w.Header().Get("X-Onebit-Error-Code") != "" {
						t.Fatalf("answered %d, code %q; want it served", w.Code, w.Header().Get("X-Onebit-Error-Code"))
					}
					if got := consoleClassBytes(after, want.Class) - consoleClassBytes(before, want.Class); got != uint64(w.Body.Len()) ||
						consoleTotalBytes(after)-consoleTotalBytes(before) != got {
						t.Errorf("counted %d bytes as %s, %d in all, for a body of %d", got, want.Class,
							consoleTotalBytes(after)-consoleTotalBytes(before), w.Body.Len())
					}
					if route.method == http.MethodGet && w.Body.Len() == 0 {
						t.Error("a GET served no body")
					}
				})
			}
		}
	}
}
