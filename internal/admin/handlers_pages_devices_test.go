package admin

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestPageDevicesRendersRealExpiry drives the PAGE render, not the API
// handler — apiTokensList already populated ExpiresAt correctly, and that is
// precisely why the bug survived.
//
// `#tokens-body` is server-rendered once and never repainted from
// /api/tokens; the only client-side write to `.expires-cell` is the
// in-session echo of the PATCH response. So with pageDevices omitting
// ExpiresAt, setting an expiry updated the cell, and reloading /devices
// reverted it to "never" — while auth.Store went on enforcing the expiry and
// returning ErrExpired. The console asserted the opposite of what the token
// store was doing.
//
// An expiry ahead then read "just now" (backlog B1858): the cell gives its
// moment in UTC, and says "expired" of one that is past. A zero time, which
// auth.Store does not enforce, reads as no expiry does. The cell's text is the
// page's alone: /api/tokens carries none of it.
func TestPageDevicesRendersRealExpiry(t *testing.T) {
	now := time.Now().UTC()
	ahead := now.Add(30 * 24 * time.Hour)
	for _, tc := range []struct {
		name string
		at   time.Time
		want string
	}{
		{"30 days ahead", ahead, ahead.Format("2006-01-02 15:04:05") + " UTC"},
		{"72 hours past", now.Add(-72 * time.Hour), "expired 3d ago"},
		{"a zero time", time.Time{}, "<em>never</em>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _, _ := newTestServer(t)
			_, tok, err := srv.deps.Auth.Mint("iPhone")
			if err != nil {
				t.Fatalf("Mint: %v", err)
			}
			if _, err := srv.deps.Auth.SetExpiry(tok.ID, &tc.at); err != nil {
				t.Fatalf("SetExpiry: %v", err)
			}

			w := httptest.NewRecorder()
			srv.Handler().ServeHTTP(w, loopbackReq(http.MethodGet, "/devices", ""))
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d; want 200", w.Code)
			}
			cell, ok := expiresCellFor(w.Body.String(), tok.ID)
			if !ok {
				t.Fatalf("no expires-cell found for token %s in rendered page", tok.ID)
			}
			_, text, _ := strings.Cut(cell, ">")
			if got := strings.TrimSpace(text); got != tc.want {
				t.Errorf("the Expires cell reads %q, want %q", got, tc.want)
			}

			var rows []map[string]any
			if code := doJSON(t, srv.Handler(), http.MethodGet, "/api/tokens", nil, &rows); code != http.StatusOK || len(rows) != 1 {
				t.Fatalf("GET /api/tokens = %d with %d rows, want 200 with one", code, len(rows))
			}
			if got, want := slices.Sorted(maps.Keys(rows[0])), []string{"createdAt", "expiresAt", "id", "name"}; !slices.Equal(got, want) {
				t.Errorf("a row of /api/tokens carries %v, want %v", got, want)
			}
		})
	}
}

// TestAnExpiryJustSetNamesItsZone runs the shipped Devices page's Expiry…
// button under node. The cell shows the expiry it has just set in the browser's
// own time, its date and time as before, and names that zone, since the page
// loaded again shows it in UTC, where it can be another day (backlog B1858).
// Cleared, it reads never.
func TestAnExpiryJustSetNamesItsZone(t *testing.T) {
	const steps = `
process.env.TZ = "America/New_York";
const cell = el(), tr = { dataset: rotation, querySelector: () => cell };
const expiry = el({ closest: () => tr });
document.querySelectorAll = (sel) => (sel === ".set-expiry-token" ? [expiry] : []);
devices();
const at = new Date("2027-01-26T04:30:00Z");
globalThis.prompt = () => "30d"; expiry.fire("click");
await answer(200, { expiresAt: at.toISOString() });
const zone = new Intl.DateTimeFormat(undefined, { timeZoneName: "short" }).formatToParts(at).find((p) => p.type === "timeZoneName").value;
check("what " + cell.textContent + " leaves out", [...at.toLocaleString().split(/[\s,]+/), zone].filter((w) => !cell.textContent.includes(w)), []);
globalThis.prompt = () => ""; expiry.fire("click");
await answer(200, {});
check("a cleared expiry", cell.textContent, "never");
check("what the page says", said, []);
`
	script := pairTokenScript(t, readConsoleJS(t, "static/app.js")) + steps + pairTokenEnd
	input := map[string]any{"mint": pairResult{}, "rotation": pairResult{ID: "c0de", Name: "Old iPhone"}}
	if got := strings.TrimSpace(string(runScriptUnderNode(t, barNode(t), script, input))); got != "[]" {
		t.Error(got)
	}
}

// TestPageDevicesStillRendersNeverWhenNoExpiry is the other half: the
// never-expiring case must keep saying so.
func TestPageDevicesStillRendersNeverWhenNoExpiry(t *testing.T) {
	srv, _, _ := newTestServer(t)
	_, tok, err := srv.deps.Auth.Mint("iPad")
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/devices", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Host = testConsoleHost
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)

	row, ok := expiresCellFor(w.Body.String(), tok.ID)
	if !ok {
		t.Fatalf("no expires-cell found for token %s", tok.ID)
	}
	if !strings.Contains(row, "never") {
		t.Errorf("expiry cell renders %q; want never for a token with no expiry",
			strings.TrimSpace(row))
	}
}

// TestPageDevicesRendersClientVersion pins the "app <version>" detail on
// the paired-device rows (feature review P2-32, 2026-08-14).
// auth.Token.LastClientVersion was persisted by RecordClientVersion but
// no admin surface displayed it — the operator couldn't tell which iOS
// build each device runs (the updater's MinClientVersion compat gate
// reads it machine-side, but nothing showed the human). A device that
// never presented X-Client-Version must render nothing rather than an
// empty "app " fragment.
func TestPageDevicesRendersClientVersion(t *testing.T) {
	srv, _, _ := newTestServer(t)

	_, tok, err := srv.deps.Auth.Mint("iPhone")
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	srv.deps.Auth.RecordClientVersion(tok.ID, "1.8.2")
	_, bare, err := srv.deps.Auth.Mint("iPad (never connected)")
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/devices", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Host = testConsoleHost
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d; want 200", w.Code)
	}

	body := w.Body.String()
	row, ok := rowFor(body, tok.ID)
	if !ok {
		t.Fatalf("no row found for token %s in rendered page", tok.ID)
	}
	if !strings.Contains(row, "app 1.8.2") {
		t.Errorf("row for versioned device renders %q — missing the \"app 1.8.2\" detail",
			strings.TrimSpace(row))
	}
	bareRow, ok := rowFor(body, bare.ID)
	if !ok {
		t.Fatalf("no row found for token %s", bare.ID)
	}
	if strings.Contains(bareRow, "app ") {
		t.Errorf("row for version-less device renders %q; want no app-version fragment",
			strings.TrimSpace(bareRow))
	}
}

// rowFor pulls the whole rendered <tr> for the given token id.
func rowFor(body, id string) (string, bool) {
	rowStart := strings.Index(body, `data-id="`+id+`"`)
	if rowStart < 0 {
		return "", false
	}
	rest := body[rowStart:]
	end := strings.Index(rest, "</tr>")
	if end < 0 {
		return "", false
	}
	return rest[:end], true
}

// expiresCellFor pulls the `.expires-cell` contents out of the rendered
// token row for the given id.
func expiresCellFor(body, id string) (string, bool) {
	rowStart := strings.Index(body, `data-id="`+id+`"`)
	if rowStart < 0 {
		return "", false
	}
	rest := body[rowStart:]
	end := strings.Index(rest, "</tr>")
	if end < 0 {
		return "", false
	}
	row := rest[:end]
	cellStart := strings.Index(row, `class="expires-cell"`)
	if cellStart < 0 {
		return "", false
	}
	cell := row[cellStart:]
	cellEnd := strings.Index(cell, "</td>")
	if cellEnd < 0 {
		return "", false
	}
	return cell[:cellEnd], true
}
