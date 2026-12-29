package admin

import (
	"net/http"
	"strings"
	"testing"
)

// B882L: what the bug-report bundle's header and the Diagnostics page say a
// redaction drops, beside the paths and the IPs.

// TestTheBundleAndTheConsoleSayWhatTheRedactionDrops: the bundle's header,
// asked for redact=false too, and the Diagnostics page's text for the redacted
// export say that a DAC's product string is dropped from the player's lines
// that name a DAC, its USB IDs kept, and that Tailscale's sign-in links are
// replaced (B1982).
func TestTheBundleAndTheConsoleSayWhatTheRedactionDrops(t *testing.T) {
	s := logTestServer(t, "")
	fold := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	const links = " Tailscale's sign-in links are replaced too."
	const header = "a DAC's product string dropped from the player's lines that name a DAC, its USB IDs kept." + links
	for _, path := range []string{"/api/logs/bundle", "/api/logs/bundle?redact=false"} {
		if bundle := fold(doGet(t, s, path).Body.String()); !strings.Contains(bundle, header) {
			t.Errorf("%s: the bundle's header does not say %q:\n%s", path, header, bundle)
		}
	}
	rec := doGet(t, s, "/diagnostics")
	if rec.Code != http.StatusOK {
		t.Fatalf("/diagnostics: %d", rec.Code)
	}
	const hint = "drops a DAC's product string from the player's lines that name a DAC, keeping its USB IDs." + links
	if page := fold(rec.Body.String()); !strings.Contains(page, hint) {
		t.Errorf("the Diagnostics page's text for the redacted export does not say %q", hint)
	}
}
