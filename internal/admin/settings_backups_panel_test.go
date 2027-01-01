package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/backup"
	"github.com/acoseac/1-bit-bridge/internal/backup/backuptest"
)

// settingsBackupsRun runs app.js's Settings page (initSettings) over its
// Backups panel alone, a step at a time: the page's load, then a press of
// Snapshot now each, its request and the read of the snapshots answered as the
// step says. After each step it prints the requests and the alerts it made, in
// their order, and what the panel shows.
const settingsBackupsRun = `
const input = JSON.parse(await (await import("node:fs/promises")).readFile(process.argv[2], "utf8"));
const presses = [];
const element = (textContent) => ({
  textContent, disabled: false, dataset: {}, isConnected: true, focus() {},
  addEventListener(type, fn) { if (type === "click") presses.push(fn); },
});
const panel = { "backup-now": element("Snapshot now") };
for (const id of ["backup-count", "backup-latest", "backup-latest-check", "backup-verified"]) panel[id] = element("…");
globalThis.document = { body: {}, activeElement: null, getElementById: (id) => panel[id] ?? null };
let step, did;
globalThis.alert = (line) => { did.push("alert: " + line); };
globalThis.fetch = async (url, init) => {
  if (url !== "/api/backups") return { ok: true, status: 200, json: async () => ({}) };
  const method = init.method ?? "GET", answer = method === "POST" ? step.create : step.list;
  did.push(method);
  if (answer.network) throw new TypeError(answer.network);
  return {
    ok: answer.status < 300, status: answer.status, statusText: answer.statusText,
    json: async () => JSON.parse(answer.body),
  };
};
// The page's other panels.
function initSettingsTabs() {}
function collapseEmptySettingsSections() {}
function wireUpdatePanel() {}
function renderSettingsPrereqs() {}
function initEnrichmentSource() {}
function refreshCertInfo() {}
function bindTailscaleRefreshButton() {}
function refreshAutocertTile() {}
function landOnRestart() {}
let autocertPollTimer = null;
function pageInterval() {}
// What the page's form alone reads, which is not there.
const RESTART_PENDING_KEY = "";
const PATCH_INPUT_NAMES = {};
const UPSCALE_CLEAR_PHRASE = "";
const BYTE_UNITS = [];
const shown = [];
for (step of input.steps) {
  did = [];
  if (step.create) await presses[0]();
  else initSettings();
  await new Promise((resolve) => setTimeout(resolve, 0));
  const button = panel["backup-now"];
  shown.push({ did, button: button.textContent + (button.disabled ? " (disabled)" : ""), count: panel["backup-count"].textContent });
}
console.log(JSON.stringify(shown));
`

// TestSnapshotNowCountsTheSnapshotsAgainHoweverItEnded runs the shipped
// Settings page's Backups panel under node, over the handlers' own answers on a
// full disk: a Snapshot now that found it may have removed older snapshots for
// one it could not write (backlog B1811), so the panel reads the snapshots
// again after a failure too, once the reason has been shown. The alert is the
// create's own, and stands alone where that read fails as well, which leaves
// the count as it was; the button is given back each time.
func TestSnapshotNowCountsTheSnapshotsAgainHoweverItEnded(t *testing.T) {
	src := readConsoleJS(t, "static/app.js")
	harness := extractJSConst(t, src, "API") + settingsBackupsRun
	script := withReachedFunctions(t, harness, src, "initSettings", "errorFromResponse", "isExpectedRestartDisconnect")
	requireCarried(t, harness, script[len(harness):], src)
	node := barNode(t)

	s, _, _ := newTestServer(t)
	dataDir, now, full := t.TempDir(), time.Now().UTC(), backuptest.DiskFull(t)
	s.deps.BackupSources = liveStore(t, dataDir)
	for i := range 7 {
		writeBundle(t, dataDir, now.Add(-time.Duration(48+i)*time.Hour), &backup.Verification{Format: 1,
			DatabaseState: backup.StateVerified, FilesState: backup.StateVerified, Level: backup.CheckQuick, CheckedAt: now})
	}
	t.Cleanup(backup.SetCaptureFaultForTest(func(step string) error {
		if step == "database" {
			return full
		}
		return nil
	}))
	t.Cleanup(func() { s.WaitForBackupJobs(); backuptest.AwaitIdle(t) }) // before the seam is put back
	ask := func(method string) *updatesPanelPOST {
		req := httptest.NewRequest(method, "/api/backups", nil)
		req.RemoteAddr, req.Host = "127.0.0.1:54321", testConsoleHost
		rw := httptest.NewRecorder()
		s.Handler().ServeHTTP(rw, req)
		return &updatesPanelPOST{Status: rw.Code, StatusText: http.StatusText(rw.Code), Body: rw.Body.String()}
	}
	seven, refused, six := ask(http.MethodGet), ask(http.MethodPost), ask(http.MethodGet)
	unread, taken := &updatesPanelPOST{Network: "Failed to fetch"}, &updatesPanelPOST{Status: http.StatusCreated, Body: "{}"}

	type step struct {
		Create *updatesPanelPOST `json:"create,omitempty"` // Snapshot now's answer; none for the page's load
		List   *updatesPanelPOST `json:"list"`             // what the read of the snapshots answers
	}
	const create, list, alert = "POST", "GET", "alert: Snapshot failed: " + errMsgSnapshotDiskFull
	cases := []struct {
		name  string
		step  step
		did   []string
		count string
	}{
		{"the page's load", step{List: seven}, []string{list}, "7"},
		{"the create fails", step{Create: refused, List: six}, []string{create, alert, list}, "6"},
		{"the create fails and so does the read", step{Create: refused, List: unread}, []string{create, alert, list}, "6"},
		{"the create succeeds", step{Create: taken, List: seven}, []string{create, list}, "7"},
	}
	var steps []step
	for _, tc := range cases {
		steps = append(steps, tc.step)
	}
	var shown []struct {
		Did           []string
		Button, Count string
	}
	raw := runScriptUnderNode(t, node, script, map[string]any{"steps": steps})
	if err := json.Unmarshal(raw, &shown); err != nil || len(shown) != len(cases) {
		t.Fatalf("node answered %s: %v", raw, err)
	}
	for i, tc := range cases {
		if got := shown[i]; !slices.Equal(got.Did, tc.did) || got.Button != "Snapshot now" || got.Count != tc.count {
			t.Errorf("%s: the page did %q, its button reads %q and its count %q; want %q, \"Snapshot now\" and %q",
				tc.name, got.Did, got.Button, got.Count, tc.did, tc.count)
		}
	}
}
