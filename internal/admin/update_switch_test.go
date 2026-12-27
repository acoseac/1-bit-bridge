package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"
	"gopkg.in/yaml.v3"
)

// The update check's switch on the console (backlog B761): the settings GET
// and PATCH carry updateCheckEnabled, a change tells the updater once it is
// saved and published (Deps.UpdateChecksSwitched) and a save that fails tells
// it nothing; Check now and Install answer the switch's refusal as 409
// update-checks-off, a rollback never; the Settings page's Updates panel and
// the Jobs card say "update checks off" and offer neither Check now nor
// Install.

// fileUpdateCheckEnabled is update.checkEnabled as the config file at path
// writes it, and whether it writes it at all.
func fileUpdateCheckEnabled(t *testing.T, path string) (any, bool) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Update map[string]any `yaml:"update"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("bridge.yaml does not parse: %v", err)
	}
	v, ok := doc.Update["checkEnabled"]
	return v, ok
}

// TestTheSettingsCarryTheUpdateCheckSwitch drives the real settings handler:
// GET shows the switch resolved (on where the file says nothing); a PATCH
// that turns it off is live, writes false and tells the updater once, after
// the commit, with the live config already off; one that sends the value it
// holds is unchanged and tells nothing; one that turns it on is live, writes
// no key and tells it; and a PATCH that fails, at its validation or at its
// save, changes nothing and tells nothing.
func TestTheSettingsCarryTheUpdateCheckSwitch(t *testing.T) {
	srv, _, cfgPath := newTestServer(t)
	var told []bool
	srv.deps.UpdateChecksSwitched = func() {
		told = append(told, srv.deps.CfgHolder.Load().Update.EffectiveCheckEnabled())
	}
	shown := func() any {
		t.Helper()
		var got map[string]any
		if code := doJSON(t, srv.Handler(), http.MethodGet, "/api/settings", nil, &got); code != http.StatusOK {
			t.Fatalf("GET /api/settings = %d", code)
		}
		return got["updateCheckEnabled"]
	}
	patch := func(body map[string]any) (int, settingsPatchResponse) {
		t.Helper()
		var resp settingsPatchResponse
		code := doJSON(t, srv.Handler(), http.MethodPatch, "/api/settings", body, &resp)
		return code, resp
	}

	if v := shown(); v != true {
		t.Fatalf("GET /api/settings updateCheckEnabled = %v, want true where the file says nothing", v)
	}

	code, resp := patch(map[string]any{"updateCheckEnabled": false})
	if code != http.StatusOK || resp.Fields["updateCheckEnabled"].Status != applyLive {
		t.Fatalf("PATCH off = %d %+v, want 200 and live", code, resp.Fields["updateCheckEnabled"])
	}
	if len(told) != 1 || told[0] {
		t.Errorf("the updater was told %v, want once, with the live config already off", told)
	}
	if v, there := fileUpdateCheckEnabled(t, cfgPath); !there || v != false {
		t.Errorf("the file holds update.checkEnabled = %v (there %v), want false", v, there)
	}
	if v := shown(); v != false {
		t.Errorf("GET /api/settings updateCheckEnabled = %v after the PATCH, want false", v)
	}

	code, resp = patch(map[string]any{"updateCheckEnabled": false})
	if code != http.StatusOK || resp.Fields["updateCheckEnabled"].Status != applyUnchanged || len(told) != 1 {
		t.Errorf("PATCH off again = %d %+v, told %v; want unchanged, and the updater told nothing", code, resp.Fields["updateCheckEnabled"], told)
	}

	// A PATCH that fails changes nothing and tells nothing: at its
	// validation (a negative cadence beside the switch)...
	if code, _ := patch(map[string]any{"updateCheckEnabled": true, "updateCheckIntervalHours": -1}); code != http.StatusBadRequest {
		t.Errorf("PATCH with an invalid cadence = %d, want 400", code)
	}
	// ...and at its save (another writer changed the switch in the file
	// since: backlog B535 refuses a save of a setting another writer
	// changed).
	raw := mustRead(t, cfgPath)
	if n := bytes.Count(raw, []byte("checkEnabled: false")); n != 1 {
		t.Fatalf("premise: the file writes the switch off %d times, want once:\n%s", n, raw)
	}
	if err := os.WriteFile(cfgPath, bytes.Replace(raw, []byte("checkEnabled: false"), []byte("checkEnabled: true"), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _ := patch(map[string]any{"updateCheckEnabled": true}); code == http.StatusOK {
		t.Errorf("PATCH of a switch another writer changed in the file = %d, want it refused", code)
	}
	if len(told) != 1 || srv.deps.CfgHolder.Load().Update.EffectiveCheckEnabled() {
		t.Errorf("failed PATCHes told the updater %v and left checks on %v; want neither", told, srv.deps.CfgHolder.Load().Update.EffectiveCheckEnabled())
	}
}

// TestTurningUpdateChecksOnWritesNoKeyAndTellsTheUpdater: on, the save writes
// no key, the file's default, and the updater is told once.
func TestTurningUpdateChecksOnWritesNoKeyAndTellsTheUpdater(t *testing.T) {
	srv, _, cfgPath := newTestServer(t)
	off := false
	cfg := srv.deps.CfgHolder.Clone()
	cfg.Update.CheckEnabled = &off
	srv.deps.CfgHolder.Store(cfg)
	var told []bool
	srv.deps.UpdateChecksSwitched = func() {
		told = append(told, srv.deps.CfgHolder.Load().Update.EffectiveCheckEnabled())
	}
	var resp settingsPatchResponse
	if code := doJSON(t, srv.Handler(), http.MethodPatch, "/api/settings", map[string]any{"updateCheckEnabled": true}, &resp); code != http.StatusOK ||
		resp.Fields["updateCheckEnabled"].Status != applyLive {
		t.Fatalf("PATCH on = %d %+v, want 200 and live", code, resp.Fields["updateCheckEnabled"])
	}
	if len(told) != 1 || !told[0] {
		t.Errorf("the updater was told %v, want once, with the live config on", told)
	}
	if v, there := fileUpdateCheckEnabled(t, cfgPath); there {
		t.Errorf("the file holds update.checkEnabled = %v, want no key: on is the default", v)
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// switchRefusing is an update provider whose Check now and Install answer the
// switch's refusal, as the cmd/bridge adapter maps the updater's, and whose
// rollback runs.
type switchRefusing struct {
	stubUpdater
	rolledBack bool
}

func (s *switchRefusing) CheckNow(context.Context) (UpdateStatus, error) {
	return s.st, fmt.Errorf("%w: nothing was asked of GitHub", ErrUpdateChecksOff)
}

func (s *switchRefusing) Install(context.Context, bool) (UpdateStatus, error) {
	return s.st, fmt.Errorf("%w: no release is installed while they are off", ErrUpdateChecksOff)
}

func (s *switchRefusing) Rollback(context.Context, bool) error {
	s.rolledBack = true
	return nil
}

// TestTheUpdateEndpointsAnswerTheSwitchsRefusalWithItsCode: Check now and
// Install refused for the switch answer 409 update-checks-off with the
// updater's words; the rollback is not the switch's, and runs.
func TestTheUpdateEndpointsAnswerTheSwitchsRefusalWithItsCode(t *testing.T) {
	srv, _, _ := newTestServer(t)
	up := &switchRefusing{stubUpdater: stubUpdater{st: UpdateStatus{CurrentVersion: "0.2.4", Channel: "stable"}}}
	srv.deps.Updater = up
	for _, path := range []string{"/api/updates/check", "/api/updates/install"} {
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, loopbackReq(http.MethodPost, path, ""))
		var env struct{ Error, Message string }
		_ = json.Unmarshal(w.Body.Bytes(), &env)
		if w.Code != http.StatusConflict || env.Error != "update-checks-off" || !strings.Contains(env.Message, "update checks are off") {
			t.Errorf("POST %s with update checks off = %d %q %q, want 409 update-checks-off in the updater's words", path, w.Code, env.Error, env.Message)
		}
	}
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, loopbackReq(http.MethodPost, "/api/updates/rollback", ""))
	if w.Code != http.StatusNoContent || !up.rolledBack {
		t.Errorf("POST /api/updates/rollback with update checks off = %d (rolled back %v), want 204 and the rollback run", w.Code, up.rolledBack)
	}
}

// TestTheSettingsPageSaysUpdateChecksAreOff: the Updates panel's first paint,
// for a status whose checks are off, says "update checks off", keeps Check
// now on the page but hidden (the frame that turns checks on reveals it), and
// offers no Install whatever the status says; with checks on it offers both,
// as before. The switch's own input is on the page, checked as the config
// says.
func TestTheSettingsPageSaysUpdateChecksAreOff(t *testing.T) {
	statusRe := regexp.MustCompile(`(?s)<dd id="update-status">(.*?)</dd>`)
	checkRe := regexp.MustCompile(`<button [^>]*id="update-check"[^>]*>`)
	inputRe := regexp.MustCompile(`<input name="updateCheckEnabled"[^>]*>`)
	for _, tc := range []struct {
		name         string
		st           UpdateStatus
		status       string
		checkHidden  bool
		installShown bool
	}{
		{"checks off, a candidate in hand",
			UpdateStatus{CurrentVersion: "0.2.4", Channel: "stable", CanInstall: true, UpdateAvailable: true, LatestVersion: "0.2.5"},
			"update checks off", true, false},
		{"checks on, a candidate in hand",
			UpdateStatus{CurrentVersion: "0.2.4", Channel: "stable", CanInstall: true, UpdateAvailable: true, LatestVersion: "0.2.5", CheckEnabled: true},
			"update available · 0.2.5", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := renderSettingsWith(t, tc.st)
			m := statusRe.FindStringSubmatch(page)
			if m == nil || pageText(m[1]) != tc.status {
				t.Errorf("the status row reads %q, want %q", pageText(m[1]), tc.status)
			}
			button := checkRe.FindString(page)
			if button == "" {
				t.Fatal("the Updates panel has no Check now button: it must stay on the page to be revealed")
			}
			if hidden := strings.Contains(button, " hidden"); hidden != tc.checkHidden {
				t.Errorf("Check now hidden = %v, want %v (%s)", hidden, tc.checkHidden, button)
			}
			if shown := strings.Contains(page, `id="update-install"`); shown != tc.installShown {
				t.Errorf("Install offered = %v, want %v", shown, tc.installShown)
			}
			if in := inputRe.FindString(page); in == "" || !strings.Contains(in, "checked") {
				t.Errorf("the switch's input = %q, want it on the page, checked as the config says", in)
			}
		})
	}
}

// TestTheJobsCardCarriesTheUpdateCheckSwitch: /api/jobs says whether update
// checks are on, resolved from the live config, for the Jobs card.
func TestTheJobsCardCarriesTheUpdateCheckSwitch(t *testing.T) {
	srv, _, _ := newTestServer(t)
	read := func() any {
		t.Helper()
		var got struct {
			Updates map[string]any `json:"updates"`
		}
		if code := doJSON(t, srv.Handler(), http.MethodGet, "/api/jobs", nil, &got); code != http.StatusOK {
			t.Fatalf("GET /api/jobs = %d", code)
		}
		return got.Updates["checkEnabled"]
	}
	if v := read(); v != true {
		t.Errorf("updates.checkEnabled = %v, want true where the config says nothing", v)
	}
	off := false
	cfg := srv.deps.CfgHolder.Clone()
	cfg.Update.CheckEnabled = &off
	srv.deps.CfgHolder.Store(cfg)
	if v := read(); v != false {
		t.Errorf("updates.checkEnabled = %v with checks off, want false", v)
	}
}

// TestTheUpdatesPanelScriptSaysUpdateChecksAreOff pins, without node, what
// the panel's script does with a status whose checks are off: renderUpdateTile
// takes only an explicit false for off, says so in the status row, hides Check
// now and offers no Install; updateStatusLine says it on the Jobs card,
// renderJobCards hides the card's Check now, and the Settings form's save of
// the switch redraws the panel at once, from a whole status it reads.
// TestTheUpdatesPanelShowsUpdateChecksOff runs the panel under node where
// node is installed.
func TestTheUpdatesPanelScriptSaysUpdateChecksAreOff(t *testing.T) {
	src := readConsoleJS(t, "static/app.js")
	tile := stripJSComments(extractJSFunction(t, src, "renderUpdateTile"))
	for _, want := range []string{
		`const checksOff = u?.checkEnabled === false;`,
		`if (checkBtn) checkBtn.hidden = checksOff;`,
		`const should = u?.updateAvailable && u?.canInstall && !checksOff;`,
		"status.innerHTML = `<span class=\"badge idle\">update checks off</span>`;",
	} {
		if !strings.Contains(tile, want) {
			t.Errorf("renderUpdateTile has no %s", want)
		}
	}
	if line := stripJSComments(extractJSFunction(t, src, "updateStatusLine")); !strings.Contains(line, `if (r.checkEnabled === false) return "update checks off";`) {
		t.Error("updateStatusLine does not say update checks are off")
	}
	cards := stripJSComments(extractJSFunction(t, src, "renderJobCards"))
	if !strings.Contains(cards, `if (updCheck) updCheck.hidden = updChecksOff;`) {
		t.Error("renderJobCards does not hide the Jobs card's Check now while update checks are off")
	}
	// The button it hides is the card's own: the id it looks up is the one
	// jobs.html gives the card's Check now.
	m := regexp.MustCompile(`const updCheck = document\.getElementById\("([^"]+)"\);`).FindStringSubmatch(cards)
	jobs, err := os.ReadFile("templates/jobs.html")
	if err != nil {
		t.Fatal(err)
	}
	if m == nil || !regexp.MustCompile(`<button [^>]*id="`+regexp.QuoteMeta(m[1])+`"[^>]*>Check now</button>`).Match(jobs) {
		t.Errorf("renderJobCards hides %v, which is not the Jobs card's Check now in jobs.html", m)
	}
	// The Settings form's save of the switch redraws the panel from a whole
	// status, read once the save has answered live.
	settings := stripJSComments(extractJSFunction(t, src, "initSettings"))
	if !strings.Contains(settings, `if (r?.fields?.updateCheckEnabled?.status === "live") {`) ||
		!strings.Contains(settings, `void API.get("/api/updates").then(renderUpdateTile).catch(() => {});`) {
		t.Error("the Settings form's save of updateCheckEnabled does not redraw the Updates panel from a status it reads")
	}
}

// TestTheUpdatesPanelShowsUpdateChecksOff runs the shipped panel under node,
// where node is installed, over updates frames, on a bridge that is supervised
// and on one that is not. A release on offer brings Install into the Updates
// panel's own actions, before Check now, in the words the bridge's supervision
// gives it, and brings the Tailscale panel nothing (backlog B1847: Install went
// into the page's first actions, which are that panel's); the same offer again
// leaves one button with one click listener; and it goes with the release, and
// with the checks (the status says they are off, Check now hidden, Roll back as
// canRollback says). No frame sends a request: an install starts from the
// reader's click.
func TestTheUpdatesPanelShowsUpdateChecksOff(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; this test executes the shipped console source")
	}
	checked := time.Date(2026, 11, 4, 11, 0, 0, 0, time.UTC)
	on := UpdateStatus{CurrentVersion: "0.2.4", LatestVersion: "0.2.5", UpdateAvailable: true, Channel: "stable",
		LastCheck: &checked, CanInstall: true, CanRollback: true, CheckEnabled: true}
	none := on
	none.LatestVersion, none.UpdateAvailable = "0.2.4", false
	off := UpdateStatus{CurrentVersion: "0.2.4", Channel: "stable", LastCheck: &checked, CanInstall: true, CanRollback: true}
	frames := []struct {
		name   string
		st     UpdateStatus
		status string
	}{
		{"no release on offer", none, "up to date· latest 0.2.4"},
		{"a release on offer", on, "update available· 0.2.5"},
		{"the same offer again", on, "update available· 0.2.5"},
		{"the release gone, checks on", none, "up to date· latest 0.2.4"},
		{"on offer again", on, "update available· 0.2.5"},
		{"checks off", off, "update checks off"},
		{"checks on again", on, "update available· 0.2.5"},
	}
	steps := make([]updatesPanelStep, 0, len(frames))
	for _, f := range frames {
		steps = append(steps, updatesPanelStep{Frame: updatesFrame(t, f.st)})
	}
	for _, supervised := range []bool{true, false} {
		offered := updatesPanelActions{Updates: "update-install " + actionsWithNoRelease.Updates,
			Tailscale: actionsWithNoRelease.Tailscale, Install: "Install & restart", Supervised: "true", Clicks: 1}
		if !supervised {
			offered.Install, offered.Supervised = "Install & stop", "false"
		}
		for i, g := range runUpdatesPanel(t, node, supervised, steps) {
			f, want := frames[i], actionsWithNoRelease
			if f.st.UpdateAvailable {
				want = offered
			}
			if g.Actions != want {
				t.Errorf("supervised %v, frame %d (%s): the actions are %+v, want %+v", supervised, i, f.name, g.Actions, want)
			}
			if g.Status != f.status {
				t.Errorf("supervised %v, frame %d (%s): the status reads %q, want %q", supervised, i, f.name, g.Status, f.status)
			}
			if g.CheckHidden == f.st.CheckEnabled {
				t.Errorf("supervised %v, frame %d (%s): Check now hidden %v with checks on %v", supervised, i, f.name, g.CheckHidden, f.st.CheckEnabled)
			}
			if g.RollbackHidden {
				t.Errorf("supervised %v, frame %d (%s): Roll back hidden; the rollback is not the switch's", supervised, i, f.name)
			}
			if g.Posts != "" {
				t.Errorf("supervised %v, frame %d (%s): a frame alone sent %q", supervised, i, f.name, g.Posts)
			}
		}
	}
}

// TestTheActionsThatHoldCheckNowSayWhetherTheBridgeIsSupervised holds the
// Settings page to the two actions spans updatesPanelRun models, with no
// release on offer, update checks on or off: the one that holds Check now, where
// renderUpdateTile makes Install, holds Roll back after it and says whether the
// bridge is supervised; the page's first is the Tailscale panel's, holds its
// Re-mint cert alone and says nothing of it.
func TestTheActionsThatHoldCheckNowSayWhetherTheBridgeIsSupervised(t *testing.T) {
	buttons := func(actions *html.Node) string {
		var ids []string
		for _, b := range htmlElements(actions, "button") {
			ids = append(ids, railAttr(b, "id"))
		}
		return strings.Join(ids, " ")
	}
	for _, supervised := range []bool{true, false} {
		for _, checks := range []bool{true, false} {
			t.Run(fmt.Sprintf("supervised %v, checks on %v", supervised, checks), func(t *testing.T) {
				srv, _, _ := newTestServer(t)
				srv.deps.IsSupervised = supervised
				srv.deps.Updater = stubUpdater{st: UpdateStatus{CurrentVersion: "0.2.4", Channel: "stable", CanInstall: true, CheckEnabled: checks}}
				w := httptest.NewRecorder()
				srv.Handler().ServeHTTP(w, loopbackReq(http.MethodGet, "/settings", ""))
				page, err := html.Parse(w.Body)
				if w.Code != http.StatusOK || err != nil {
					t.Fatalf("GET /settings = %d: %v", w.Code, err)
				}
				first, check := railFind(page, byClass("panel-actions")), railFind(page, byID("update-check"))
				if check == nil || !railHasClass(check.Parent, "panel-actions") {
					t.Fatal("Check now is not on the page, or not in a panel's actions")
				}
				if got := (updatesPanelActions{Updates: buttons(check.Parent), Tailscale: buttons(first)}); got != actionsWithNoRelease {
					t.Errorf("the actions that hold Check now and the page's first are %+v, want %+v", got, actionsWithNoRelease)
				}
				if got := railAttr(check.Parent, "data-supervised"); got != fmt.Sprint(supervised) {
					t.Errorf("the actions that hold Check now have data-supervised=%q, want %v", got, supervised)
				}
				if htmlHasAttr(first, "data-supervised") {
					t.Error("the page's first actions have a data-supervised")
				}
			})
		}
	}
}
