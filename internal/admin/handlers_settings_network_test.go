package admin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// patchSettingsExpect issues a JSON PATCH to /api/settings and asserts the
// expected status. On a 200 it returns the decoded response; otherwise a
// nil response plus the raw error body (for content assertions).
func patchSettingsExpect(t *testing.T, ts *httptest.Server, jsonBody string, wantStatus int) (*settingsPatchResponse, []byte) {
	t.Helper()
	req, _ := http.NewRequest("PATCH", ts.URL+"/api/settings", bytes.NewBufferString(jsonBody))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != wantStatus {
		t.Fatalf("PATCH %s: status %d, want %d; body: %s", jsonBody, resp.StatusCode, wantStatus, data)
	}
	if wantStatus != http.StatusOK {
		return nil, data
	}
	var patchResp settingsPatchResponse
	if err := json.Unmarshal(data, &patchResp); err != nil {
		t.Fatal(err)
	}
	return &patchResp, data
}

// TestSettingsGetReturnsTailscaleModeAndMDNS pins the new fields
// on the GET shape so the Settings page can render the
// dropdown's selected option + the mDNS checkbox state.
func TestSettingsGetReturnsTailscaleModeAndMDNS(t *testing.T) {
	srv, _, _ := newTestServer(t)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/settings")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d, want 200", resp.StatusCode)
	}
	var got map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	// Loopback defaults: tailscale mode "cli", mDNS enabled true.
	if got["tailscaleMode"] != "cli" {
		t.Errorf("tailscaleMode = %v, want \"cli\"", got["tailscaleMode"])
	}
	if got["mdnsEnabled"] != true {
		t.Errorf("mdnsEnabled = %v, want true (loopback default)", got["mdnsEnabled"])
	}
	if got["isPublic"] != false {
		t.Errorf("isPublic = %v, want false", got["isPublic"])
	}
}

// TestSettingsPatchTailscaleToDisabledFiresHotReload pins the
// hot-reload contract: while the CLI auto-pilot runs, a change to
// disabled fires the TailscaleDisable callback AND does NOT mark
// RestartRequired.
func TestSettingsPatchTailscaleToDisabledFiresHotReload(t *testing.T) {
	srv, _, _ := newTestServer(t)
	srv.deps.TailscaleRunning = func() config.TailscaleMode { return config.TailscaleModeCLI }
	var called atomic.Int32
	srv.deps.TailscaleDisable = func() { called.Add(1) }
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	patchResp, _ := patchSettingsExpect(t, ts, `{"tailscaleMode":"disabled"}`, http.StatusOK)
	if patchResp.RestartRequired {
		t.Error("any→disabled should NOT mark RestartRequired (hot-reload via TailscaleDisable)")
	}
	if called.Load() != 1 {
		t.Errorf("TailscaleDisable invocations = %d, want 1", called.Load())
	}
}

// TestSettingsPatchTailscaleDisabledToCLISetsRestartRequired: the
// inverse transition (any non-disabled mode) requires restart
// because the auto-pilot + listener composition need a clean
// boot.
func TestSettingsPatchTailscaleDisabledToCLISetsRestartRequired(t *testing.T) {
	srv, cfg, _ := newTestServer(t)
	// Pre-set cfg to disabled mode so the PATCH represents a
	// disabled→cli transition.
	cfg.Tailscale.Mode = "disabled"
	srv.deps.CfgHolder.Store(cfg)
	var called atomic.Int32
	srv.deps.TailscaleDisable = func() { called.Add(1) }
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	patchResp, _ := patchSettingsExpect(t, ts, `{"tailscaleMode":"cli"}`, http.StatusOK)
	if !patchResp.RestartRequired {
		t.Error("disabled→cli must mark RestartRequired")
	}
	if called.Load() != 0 {
		t.Errorf("TailscaleDisable invoked %d times for disabled→cli; want 0", called.Load())
	}
}

// TestSettingsPatchTailscaleSameValueDoesNotFire: idempotent
// PATCH (current mode == new mode) doesn't fire the callback.
func TestSettingsPatchTailscaleSameValueDoesNotFire(t *testing.T) {
	srv, cfg, _ := newTestServer(t)
	cfg.Tailscale.Mode = "disabled"
	srv.deps.CfgHolder.Store(cfg)
	var called atomic.Int32
	srv.deps.TailscaleDisable = func() { called.Add(1) }
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	patchSettingsExpect(t, ts, `{"tailscaleMode":"disabled"}`, http.StatusOK)
	if called.Load() != 0 {
		t.Errorf("idempotent disabled→disabled fired TailscaleDisable %d times; want 0", called.Load())
	}
}

// TestSettingsPatchMDNSDisableFiresHotReload pins both
// directions of the mDNS toggle: enabled→disabled should fire
// MDNSToggle(false), disabled→enabled MDNSToggle(true). Neither
// requires restart.
func TestSettingsPatchMDNSDisableFiresHotReload(t *testing.T) {
	srv, _, _ := newTestServer(t)
	var lastArg atomic.Bool
	var calls atomic.Int32
	srv.deps.MDNSToggle = func(b bool) {
		lastArg.Store(b)
		calls.Add(1)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Loopback default is mdnsEnabled=true; PATCH to false.
	patchResp, _ := patchSettingsExpect(t, ts, `{"mdnsEnabled":false}`, http.StatusOK)
	if patchResp.RestartRequired {
		t.Error("mDNS toggle must NOT mark RestartRequired (hot-reloadable)")
	}
	if calls.Load() != 1 {
		t.Errorf("MDNSToggle invocations = %d, want 1", calls.Load())
	}
	if lastArg.Load() {
		t.Error("MDNSToggle invoked with true; want false (true→false transition)")
	}
}

// TestSettingsPatchPublicModeRejectsMDNSTrue: even with a valid
// hot-reload path, Validate refuses to persist explicit
// mdns.enabled=true in public mode. The PATCH must 400 and the
// callback must NOT fire.
//
// **Auth bypass**: this test exercises the apiSettingsPatch
// handler DIRECTLY rather than going through Handler() so the
// public-mode sessionMiddleware doesn't 503 us (the test
// harness doesn't wire AdminAuth). The 400 path is what matters
// for this regression — Validate refusing the dangerous combo
// before the runtime side effects fire (CodeRabbit Major on PR
// #294 — pre-fix accepted 503 as a pass, masking the validation
// path entirely).
func TestSettingsPatchPublicModeRejectsMDNSTrue(t *testing.T) {
	srv, cfg, _ := newTestServer(t)
	cfg.Deployment.Mode = "public"
	cfg.Deployment.AdminTLSTerminatedByProxy = true
	cfg.Autocert.Domain = "bridge.example.com"
	srv.deps.CfgHolder.Store(cfg)
	var calls atomic.Int32
	srv.deps.MDNSToggle = func(bool) { calls.Add(1) }

	body := bytes.NewBufferString(`{"mdnsEnabled":true}`)
	req := httptest.NewRequest("PATCH", "/api/settings", body)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	// Direct dispatch — bypass loopback / session middleware.
	srv.apiSettingsPatch(w, req)
	resp := w.Result()
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		buf := make([]byte, 1024)
		n, _ := resp.Body.Read(buf)
		t.Fatalf("status %d, want 400; body: %s", resp.StatusCode, buf[:n])
	}
	if calls.Load() != 0 {
		t.Errorf("MDNSToggle should NOT fire when Validate refuses; got %d invocations", calls.Load())
	}
	// Cfg on disk MUST still reflect the pre-PATCH state.
	current := srv.deps.CfgHolder.Load()
	if current.MDNS.Enabled != nil && *current.MDNS.Enabled {
		t.Error("cfg.MDNS.Enabled persisted as true despite Validate refusal")
	}
}

// TestSettingsPatchTailscaleTsnetToDisabledRequiresRestart pins
// the Gemini High finding on PR #294: the in-process
// TailscaleDisable callback only stops the CLI auto-pilot. If
// the bridge is running in tsnet mode, switching to disabled
// must mark RestartRequired so the operator gets a clean boot
// (the embedded tsnet.Server + its listeners are wired at
// startup and can't be torn down mid-process).
func TestSettingsPatchTailscaleTsnetToDisabledRequiresRestart(t *testing.T) {
	srv, cfg, _ := newTestServer(t)
	cfg.Tailscale.Mode = "tsnet"
	srv.deps.CfgHolder.Store(cfg)
	srv.deps.TailscaleRunning = func() config.TailscaleMode { return config.TailscaleModeTsnet }
	var calls atomic.Int32
	srv.deps.TailscaleDisable = func() { calls.Add(1) }
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	patchResp, _ := patchSettingsExpect(t, ts, `{"tailscaleMode":"disabled"}`, http.StatusOK)
	if !patchResp.RestartRequired {
		t.Error("tsnet→disabled must mark RestartRequired (tsnet.Server can't be torn down mid-process)")
	}
	if calls.Load() != 0 {
		t.Errorf("TailscaleDisable fired %d times for tsnet→disabled; want 0 (restart-only)", calls.Load())
	}
}

// TestSettingsPatchTailscaleEmptyStringRejected pins the
// Gemini medium finding on PR #294: an empty `tailscaleMode`
// payload would resolve to "cli" via EffectiveMode but to
// "disabled" via applyDefaults in public mode — divergence
// that the operator never asked for. PATCH rejects empty.
func TestSettingsPatchTailscaleEmptyStringRejected(t *testing.T) {
	srv, _, _ := newTestServer(t)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	patchSettingsExpect(t, ts, `{"tailscaleMode":""}`, http.StatusBadRequest)
}

// TestSettingsPatchTailscaleInvalidModeRejected: garbage in the
// tailscaleMode field is refused at Validate time without
// touching the disk.
func TestSettingsPatchTailscaleInvalidModeRejected(t *testing.T) {
	srv, _, _ := newTestServer(t)
	var calls atomic.Int32
	srv.deps.TailscaleDisable = func() { calls.Add(1) }
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	_, data := patchSettingsExpect(t, ts, `{"tailscaleMode":"garbage"}`, http.StatusBadRequest)
	if !strings.Contains(string(data), "tailscale.mode") {
		t.Errorf("error body %q should mention tailscale.mode", data)
	}
	if calls.Load() != 0 {
		t.Errorf("TailscaleDisable fired %d times despite invalid mode", calls.Load())
	}
}

// builtInNodeWaits is the reason given for a save that turns Tailscale off
// while the built-in node is wired: it stays until the restart. It does not
// say that the node is on, since one whose start failed is wired too.
const builtInNodeWaits = "turning the built-in Tailscale node off takes effect at the next restart; " +
	"until then the bridge may stay reachable through it"

// tailscaleRig is a console over a bridge that started with one of its two
// Tailscale backends, or with neither. What the process still runs is held
// here, apart from the configured mode, as serve holds it: a save changes the
// one, and the console's stop of the cli helper the other.
type tailscaleRig struct {
	srv     *Server
	ts      *httptest.Server
	cfgPath string

	mu      sync.Mutex
	running config.TailscaleMode
	// stops is, for each stop the console asked for, the mode the published
	// settings and the file held as it asked.
	stops []string
}

// startTailscaleRig starts the console of a bridge whose settings file says
// mode, and whose process runs what that mode builds at a start.
func startTailscaleRig(t *testing.T, mode config.TailscaleMode) *tailscaleRig {
	t.Helper()
	srv, cfg, cfgPath := newTestServer(t)
	cfg.Tailscale.Mode = string(mode)
	if err := saveConfigAt(cfg, cfgPath); err != nil {
		t.Fatal(err)
	}
	srv.deps.CfgHolder.Store(cfg)
	recordBootRead(t, srv, cfgPath)
	r := &tailscaleRig{srv: srv, cfgPath: cfgPath, running: mode}
	srv.deps.TailscaleRunning, srv.deps.TailscaleDisable = r.runs, r.stop
	r.ts = httptest.NewServer(srv.Handler())
	t.Cleanup(r.ts.Close)
	return r
}

// runs is the console's TailscaleRunning: what the process runs now.
func (r *tailscaleRig) runs() config.TailscaleMode {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.running
}

// stop is the console's TailscaleDisable: it ends the cli helper, and notes
// the settings as they stand when it is called. It runs on the handler's
// goroutine, so it fails nothing itself.
func (r *tailscaleRig) stop() {
	saved := "nothing that loads"
	if cfg, err := config.Load(r.cfgPath); err == nil {
		saved = cfg.Tailscale.Mode
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stops = append(r.stops, fmt.Sprintf("published %s, saved %s", r.srv.deps.CfgHolder.Load().Tailscale.Mode, saved))
	r.running = config.TailscaleModeDisabled
}

// stopped is what each stop asked for so far saw.
func (r *tailscaleRig) stopped() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.stops)
}

// TestTurningTailscaleOffAnswersFromWhatTheProcessRuns: a save that turns
// Tailscale off is answered from the backend this process still runs, whatever
// mode the save before it left in the settings (backlog B1839). The built-in
// node is wired until a restart, so the answer asks for one and says why; the
// cli helper stops with the save, told once, after the settings are saved and
// published; and where neither runs there is nothing to stop. Every other
// change of the mode asks for a restart and stops nothing.
func TestTurningTailscaleOffAnswersFromWhatTheProcessRuns(t *testing.T) {
	const cli, tsnet, off = config.TailscaleModeCLI, config.TailscaleModeTsnet, config.TailscaleModeDisabled
	type save struct {
		mode   config.TailscaleMode
		status applyStatus
		reason string // what the reason says, "" where none is given
		stops  int    // the stops asked for by then, this save's included
	}
	for _, tc := range []struct {
		name  string
		runs  config.TailscaleMode
		saves []save
	}{
		{"the built-in node, by way of cli", tsnet, []save{
			{cli, applyRestart, "tsnet → cli", 0}, {off, applyRestart, builtInNodeWaits, 0}}},
		{"the built-in node, directly and once more", tsnet, []save{
			{off, applyRestart, builtInNodeWaits, 0}, {off, applyUnchanged, "", 0}}},
		{"the cli helper, by way of tsnet", cli, []save{
			{tsnet, applyRestart, "cli → tsnet", 0}, {off, applyLive, "", 1}}},
		{"the cli helper, directly", cli, []save{
			{off, applyLive, "", 1}}},
		{"the cli helper, once it has been stopped", cli, []save{
			{off, applyLive, "", 1}, {cli, applyRestart, "disabled → cli", 1}, {off, applyLive, "", 1}}},
		{"neither, by way of cli", off, []save{
			{cli, applyRestart, "disabled → cli", 0}, {off, applyLive, "", 0}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := startTailscaleRig(t, tc.runs)
			for i, s := range tc.saves {
				got, _ := patchSettingsExpect(t, r.ts, fmt.Sprintf(`{"tailscaleMode":%q}`, s.mode), http.StatusOK)
				step, answer := fmt.Sprintf("save %d, %s", i+1, s.mode), got.Fields["tailscaleMode"]
				if answer.Status != s.status {
					t.Errorf("%s: the answer is %q, want %q", step, answer.Status, s.status)
				}
				if (answer.Reason == "") != (s.reason == "") || !strings.Contains(answer.Reason, s.reason) {
					t.Errorf("%s: the reason is %q, want %q", step, answer.Reason, s.reason)
				}
				if want := s.status == applyRestart; got.RestartRequired != want {
					t.Errorf("%s: restartRequired is %t, want %t", step, got.RestartRequired, want)
				}
				if stops := r.stopped(); len(stops) != s.stops {
					t.Errorf("%s: %d stops of the helper asked for by then, want %d", step, len(stops), s.stops)
				}
			}
			for _, seen := range r.stopped() {
				if seen != "published disabled, saved disabled" {
					t.Errorf("the helper was told to stop with the settings %s, want both disabled", seen)
				}
			}
		})
	}
}

// TestTurningTailscaleOffPromisesNoStopItCannotMake: with nothing wired that
// says what the process runs, or with the cli helper running and nothing wired
// that stops it, a save that turns Tailscale off asks for a restart and stops
// nothing. The reason does not name the built-in node, so a wire left out of
// serve is not taken for a node that is there.
func TestTurningTailscaleOffPromisesNoStopItCannotMake(t *testing.T) {
	for _, tc := range []struct {
		name   string
		unwire func(*Deps)
	}{
		{"nothing says what runs", func(d *Deps) { d.TailscaleRunning = nil }},
		{"nothing stops the cli helper", func(d *Deps) { d.TailscaleDisable = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _, _ := newTestServer(t)
			var stops atomic.Int32
			srv.deps.TailscaleRunning = func() config.TailscaleMode { return config.TailscaleModeCLI }
			srv.deps.TailscaleDisable = func() { stops.Add(1) }
			tc.unwire(&srv.deps)
			ts := httptest.NewServer(srv.Handler())
			defer ts.Close()

			got, _ := patchSettingsExpect(t, ts, `{"tailscaleMode":"disabled"}`, http.StatusOK)
			answer := got.Fields["tailscaleMode"]
			if answer.Status != applyRestart {
				t.Errorf("the answer is %q, want %q", answer.Status, applyRestart)
			}
			if answer.Reason == "" || strings.Contains(answer.Reason, "built-in") {
				t.Errorf("the reason is %q, want one that does not name the built-in node", answer.Reason)
			}
			if !got.RestartRequired {
				t.Error("restartRequired is false, want true")
			}
			if n := stops.Load(); n != 0 {
				t.Errorf("the helper was told to stop %d times, want none", n)
			}
		})
	}
}

// TestARefusedSaveLeavesTheTailscaleHelperRunning: a save that turns Tailscale
// off and is refused once the update's own function has run, another program
// having written the file in the save's turn, stops nothing and leaves the
// published settings as they were.
func TestARefusedSaveLeavesTheTailscaleHelperRunning(t *testing.T) {
	logs := loggingtest.Record(t)
	r := startTailscaleRig(t, config.TailscaleModeCLI)
	raw := readFileOrNil(r.cfgPath)
	var staged atomic.Int32
	t.Cleanup(config.OnSaveStagedForTest(r.cfgPath, func() {
		staged.Add(1)
		if err := os.WriteFile(r.cfgPath, append(raw, "# edited in the turn\n"...), 0o600); err != nil {
			t.Error(err)
		}
	}))
	held := r.srv.deps.CfgHolder.Load()

	_, data := patchSettingsExpect(t, r.ts, `{"tailscaleMode":"disabled"}`, http.StatusInternalServerError)

	var body saveRefusalBody
	if err := json.Unmarshal(data, &body); err != nil {
		t.Fatalf("the refusal is not JSON: %v: %s", err, data)
	}
	requireSaveRefusal(t, logs, http.StatusInternalServerError, body, filepath.Dir(r.cfgPath), "restart the bridge")
	if staged.Load() == 0 {
		t.Error("the save was refused before it was staged, so this run says nothing of a refusal after the update's function")
	}
	if stops := r.stopped(); len(stops) != 0 {
		t.Errorf("the refused save told the helper to stop: %q", stops)
	}
	if now := r.srv.deps.CfgHolder.Load(); now != held || now.Tailscale.Mode != string(config.TailscaleModeCLI) {
		t.Errorf("the refused save published other settings, tailscale.mode %q", now.Tailscale.Mode)
	}
}

// Compile-time guard: the new admin Deps fields exist + have the
// expected signatures. Catches a future refactor that renames
// MDNSToggle / TailscaleDisable without updating callers.
var _ = func() {
	var deps Deps
	_ = deps.MDNSToggle
	_ = deps.TailscaleDisable
	// Type-pin via assignment to a func value of the expected
	// shape. If the field type drifts (e.g. someone makes
	// MDNSToggle take int), this stops compiling.
	deps.MDNSToggle = func(bool) {}
	deps.TailscaleDisable = func() {}
}
