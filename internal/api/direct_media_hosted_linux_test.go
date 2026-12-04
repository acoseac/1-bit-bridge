//go:build linux

package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/directmedia"
)

// TestAFreshLapseRefusesPlaybackAndServesAnExportWithNoPolicyOrVersion: the
// precedence table's question, through Handler(): a library just held for a
// lapse alone, beside a direct_enabled marker, no policy taken and no
// X-Client-Version: a ranged /v1/read is refused 403 library_held with the
// library scope, never a 503 or a 403 direct_media_required, and a ranged
// /v1/download is served 206 and counted b-a+1 in lapsed_export, both read
// back from the metrics socket.
func TestAFreshLapseRefusesPlaybackAndServesAnExportWithNoPolicyOrVersion(t *testing.T) {
	fx := newDMFixture(t, nil)
	metrics := fx.dmMetrics()
	fx.rewireHosted(false, nil)
	fx.set(func(s *directmedia.Snapshot) {
		hostedHeld("lapsed")(s)
		s.Policy = directmedia.PolicyReading{State: directmedia.PolicyNone}
	})
	none := ""
	before := metrics()
	resp, _ := fx.do(dmRequest{target: "/v1/read?path=" + dmBig, header: map[string]string{"Range": "bytes=0-9"}, version: &none})
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get("X-Onebit-Error-Code") != "library_held" ||
		resp.Header.Get("X-Onebit-Error-Scope") != "library" {
		t.Errorf("/v1/read answered %d, code %q, scope %q, want 403 library_held for the library", resp.StatusCode,
			resp.Header.Get("X-Onebit-Error-Code"), resp.Header.Get("X-Onebit-Error-Scope"))
	}
	resp, body := fx.do(dmRequest{target: "/v1/download?path=" + dmBig, header: map[string]string{"Range": "bytes=100-1123"}, version: &none})
	if resp.StatusCode != http.StatusPartialContent || len(body) != 1024 {
		t.Fatalf("/v1/download answered %d with %d bytes, want 206 with 1024", resp.StatusCode, len(body))
	}
	if !fx.countsFinal(t) {
		return
	}
	after := metrics()
	if got := classBytes(after, directmedia.ClassLapsedExport) - classBytes(before, directmedia.ClassLapsedExport); got != 1024 {
		t.Errorf("lapsed_export counted %d bytes, want 1024", got)
	}
	if got := totalBytes(after) - totalBytes(before); got != 1024 {
		t.Errorf("%d bytes counted in all, want the export's alone", got)
	}
	if got := refusedCount(after, directmedia.RefusalLibraryHeld) - refusedCount(before, directmedia.RefusalLibraryHeld); got != 1 {
		t.Errorf("library_held counted %d refusals, want 1", got)
	}
}

// TestEachHostedExportIsCountedInItsClass: an export the hosted switch
// admits under a lapse alone is counted in its own class, read back from the
// metrics socket, each case a positive delta there and nowhere else: a
// migrated original beside a current policy eligible (toward the ceilings),
// beside none or a stale one lapsed_export, before its cutoff pre_cutoff; a
// not-migrated original not_migrated; a rendition local_variant; a file
// outside the mount non_r2_source.
func TestEachHostedExportIsCountedInItsClass(t *testing.T) {
	fx := newDMFixture(t, nil)
	metrics := fx.dmMetrics()
	fx.rewireHosted(false, nil)
	for _, c := range []struct {
		name, query string
		change      func(s *directmedia.Snapshot)
		class       directmedia.Class
	}{
		{"a migrated original, the policy current", "?path=" + dmSmall, nil, directmedia.ClassEligible},
		{"a migrated original, no policy taken", "?path=" + dmSmall, func(s *directmedia.Snapshot) {
			s.Policy = directmedia.PolicyReading{State: directmedia.PolicyNone}
		}, directmedia.ClassLapsedExport},
		{"a migrated original, the policy stale", "?path=" + dmSmall, func(s *directmedia.Snapshot) {
			s.Policy.Taken.ValidUntil = s.PolledAt.Add(-time.Second)
		}, directmedia.ClassLapsedExport},
		{"a migrated original before its cutoff", "?path=" + dmSmall, func(s *directmedia.Snapshot) {
			s.Policy.Taken.LegacyCutoff = nil
		}, directmedia.ClassPreCutoff},
		{"an original not migrated", "?path=" + dmSmall, func(s *directmedia.Snapshot) {
			s.Marker = directmedia.MarkerReading{State: directmedia.MigrationCopying}
		}, directmedia.ClassNotMigrated},
		{"a rendition", "?path=" + dmSmall + "&variant=" + dmVariant, nil, directmedia.ClassLocalVariant},
		{"a file outside the mount", "?path=" + dmOutside, nil, directmedia.ClassNonR2Source},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx.set(func(s *directmedia.Snapshot) {
				hostedHeld("lapsed")(s)
				if c.change != nil {
					c.change(s)
				}
			})
			before := metrics()
			resp, body := fx.do(dmRequest{target: "/v1/download" + c.query})
			if resp.StatusCode != http.StatusOK || len(body) == 0 {
				t.Fatalf("answered %d with %d bytes", resp.StatusCode, len(body))
			}
			if !fx.countsFinal(t) {
				return
			}
			after := metrics()
			if got := classBytes(after, c.class) - classBytes(before, c.class); got != uint64(len(body)) || got == 0 {
				t.Errorf("%s counted %d bytes, want the %d served", c.class, got, len(body))
			}
			if got := totalBytes(after) - totalBytes(before); got != uint64(len(body)) {
				t.Errorf("%d bytes counted in all, want %d in %s alone", got, len(body), c.class)
			}
		})
	}
}
