//go:build linux

package admin

import (
	"net/http"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/directmedia"
)

// TestAFreshLapseRefusesPlaybackAndServesAnExportWithNoPolicyOrVersion: the
// console's half of internal/api's test of that name: a library just held
// for a lapse alone, beside a direct_enabled marker and no policy taken:
// /api/player/audio is refused 403 library_held with the library scope, and
// /api/player/download is served whole and counted in lapsed_export, both
// read back from the metrics socket.
func TestAFreshLapseRefusesPlaybackAndServesAnExportWithNoPolicyOrVersion(t *testing.T) {
	p := newPlayerDM(t, nil)
	metrics := p.metrics(t)
	p.rewireHosted(false, nil)
	p.set(func(s *directmedia.Snapshot) {
		playerHostedHeld("lapsed")(s)
		s.Policy = directmedia.PolicyReading{State: directmedia.PolicyNone}
	})
	before := metrics()
	w := p.get(http.MethodGet, "/api/player/audio?path="+playerDMSmall, map[string]string{"Range": "bytes=0-9"})
	if w.Code != http.StatusForbidden || w.Header().Get("X-Onebit-Error-Code") != "library_held" || w.Header().Get("X-Onebit-Error-Scope") != "library" {
		t.Errorf("/api/player/audio answered %d, code %q, scope %q, want 403 library_held for the library", w.Code,
			w.Header().Get("X-Onebit-Error-Code"), w.Header().Get("X-Onebit-Error-Scope"))
	}
	w = p.get(http.MethodGet, "/api/player/download?path="+playerDMSmall, nil)
	if w.Code != http.StatusOK || w.Body.Len() != 8<<10 {
		t.Fatalf("/api/player/download answered %d with %d bytes, want 200 with the track", w.Code, w.Body.Len())
	}
	after := metrics()
	if got := consoleClassBytes(after, directmedia.ClassLapsedExport) - consoleClassBytes(before, directmedia.ClassLapsedExport); got != 8<<10 {
		t.Errorf("lapsed_export counted %d bytes, want %d", got, 8<<10)
	}
	if got := consoleTotalBytes(after) - consoleTotalBytes(before); got != 8<<10 {
		t.Errorf("%d bytes counted in all, want the export's alone", got)
	}
	if got := after.Refused.LibraryHeld - before.Refused.LibraryHeld; got != 1 {
		t.Errorf("library_held counted %d refusals, want 1", got)
	}
}
