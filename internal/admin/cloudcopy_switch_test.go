package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/html"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// The switch "Copy music to 1-bit Cloud" on the Settings page (backlog B2023): what a
// save of it writes, what it asks first, and what the page says beside it. Whether this
// version is on trial after an update is serve's to answer, and cmd/bridge's to test.

// askOn stands in for serve's Deps.CloudCopyOnSave beside w's off of the update checks,
// so that one list holds what both did, in order.
func (w *offSaveWatch) askOn(_ context.Context, held bool) (func(), error) {
	if !w.consolesLockFree() {
		w.note("the on asked with the console's lock held")
	}
	w.note(fmt.Sprintf("the on asked, the lock held %t", held))
	if w.refuse != nil {
		return nil, w.refuse
	}
	return func() {
		w.note(fmt.Sprintf("the on let go, the switch saved %t", w.srv.deps.CfgHolder.Load().CloudCopy.Enabled))
	}, nil
}

// filesCloudCopyKey reports whether the settings file at path names cloudCopy at all.
func filesCloudCopyKey(t *testing.T, path string) bool {
	t.Helper()
	return bytes.Contains(mustRead(t, path), []byte("cloudCopy"))
}

// TestASaveOfTheCloudCopySwitch through the real handler: on writes the key and off takes
// it out whole, each waiting for a restart. An on is asked of serve once, before the
// console's lock, and what that holds is let go once the save is published; where the same
// save turns the update checks off, both are decided under one hold. An off, a switch that
// stays as it is and a save of something else ask nothing.
func TestASaveOfTheCloudCopySwitch(t *testing.T) {
	srv, _, cfgPath := newTestServer(t)
	w := watchOffSave(srv)
	srv.deps.CloudCopyOnSave = w.askOn
	const asked = "the on asked, the lock held false, the on let go, the switch saved true"
	for n, step := range []struct {
		body       map[string]any
		status     applyStatus // of the switch in the answer, "" where it is not in it
		on         bool
		didInOrder string
	}{
		{map[string]any{"cloudCopyEnabled": false}, applyUnchanged, false, ""},
		{map[string]any{"cloudCopyEnabled": true, "libraryName": "Attic"}, applyRestart, true, asked},
		{map[string]any{"cloudCopyEnabled": true}, applyUnchanged, true, ""},
		{map[string]any{"libraryName": "Cellar"}, "", true, ""},
		{map[string]any{"cloudCopyEnabled": false}, applyRestart, false, ""},
		{map[string]any{"cloudCopyEnabled": true, "updateCheckEnabled": false}, applyRestart, true,
			"the lock taken, the on asked, the lock held true, the updater told, the on let go, the switch saved true, the lock let go"},
	} {
		var resp settingsPatchResponse
		if code := doJSON(t, srv.Handler(), http.MethodPatch, "/api/settings", step.body, &resp); code != http.StatusOK ||
			resp.Fields["cloudCopyEnabled"].Status != step.status || resp.RestartRequired != (step.status == applyRestart) {
			t.Fatalf("save %d, %v: %d %+v, want 200 and the switch %q", n+1, step.body, code, resp, step.status)
		}
		if got := filesCloudCopyKey(t, cfgPath); got != step.on {
			t.Errorf("save %d, %v: the file names cloudCopy %t, want %t", n+1, step.body, got, step.on)
		}
		var now struct{ CloudCopyEnabled *bool }
		if code := doJSON(t, srv.Handler(), http.MethodGet, "/api/settings", nil, &now); code != http.StatusOK ||
			now.CloudCopyEnabled == nil || *now.CloudCopyEnabled != step.on {
			t.Errorf("save %d, %v: the settings give the switch as %v, want %t", n+1, step.body, now.CloudCopyEnabled, step.on)
		}
		did, _ := w.seen()
		if got := strings.Join(did, ", "); got != step.didInOrder {
			t.Errorf("save %d, %v did %q, want %q", n+1, step.body, got, step.didInOrder)
		}
		w.events = nil
	}
	if got := srv.deps.CfgHolder.Load().LibraryName; got != "Cellar" {
		t.Errorf("the library is called %q after the saves, want what they saved beside the switch", got)
	}
}

// TestWhatTheEnvironmentMadeOfTheCloudCopySwitchStaysOutOfTheFile: the form sends the
// switch as it shows it, which BRIDGE_CLOUD_COPY_ENABLED set at the start. Such a save is
// no change of the switch: it asks nothing and writes no key, and where the file writes
// one, that stays.
func TestWhatTheEnvironmentMadeOfTheCloudCopySwitchStaysOutOfTheFile(t *testing.T) {
	for _, tc := range []struct {
		variable string
		file     string
		shown    bool
	}{
		{"true", "", true},
		{"false", "cloudCopy:\n  enabled: true\n", false},
	} {
		t.Run(tc.variable, func(t *testing.T) {
			t.Setenv("BRIDGE_CLOUD_COPY_ENABLED", tc.variable)
			srv, _, cfgPath := newTestServer(t)
			writePlayerConfig(t, srv, cfgPath, tc.file)
			w := watchOffSave(srv)
			srv.deps.CloudCopyOnSave = w.askOn
			var resp settingsPatchResponse
			if code := doJSON(t, srv.Handler(), http.MethodPatch, "/api/settings",
				map[string]any{"cloudCopyEnabled": tc.shown, "libraryName": "Attic"}, &resp); code != http.StatusOK ||
				resp.Fields["cloudCopyEnabled"].Status != applyUnchanged {
				t.Fatalf("the save answered %d %+v, want 200 and the switch unchanged", code, resp)
			}
			if got := filesCloudCopyKey(t, cfgPath); got != (tc.file != "") {
				t.Errorf("the file names cloudCopy %t, want it as it was:\n%s", got, mustRead(t, cfgPath))
			}
			if did, _ := w.seen(); len(did) != 0 {
				t.Errorf("a save that leaves the switch as it is did %q", did)
			}
		})
	}
}

// TestAnOnOfTheCloudCopySwitchThatIsRefused answers the whole save with words of the
// console's own: nothing is saved, the other field of it included, and what the same save
// held for the update checks is let go. What serve said is in the log alone, where the
// console cannot say what was wrong.
func TestAnOnOfTheCloudCopySwitchThatIsRefused(t *testing.T) {
	const secret = "/srv/private/update-state.json"
	for _, tc := range []struct {
		name   string
		refuse error
		status int
		code   string
		says   string
		logged bool
	}{
		{"this version is on trial", &wordedRefusal{ErrCloudCopyOnTrial, secret}, http.StatusConflict, "cloud-copy-on-trial",
			"This bridge has just been updated. Turn this on in a few minutes, when the update has proved itself.", false},
		{"nobody knows whether it is", &wordedRefusal{ErrCloudCopyOnUnchecked, secret}, http.StatusConflict, "cloud-copy-unchecked",
			"that record could not be read", false},
		{"an update is under way", &wordedRefusal{ErrCloudCopyOnLocked, secret}, http.StatusConflict, "marker-locked",
			"Try again in a minute", false},
		{"the bridge stops", fmt.Errorf("the lock: %w", context.Canceled), http.StatusServiceUnavailable, "stopping",
			"Once the bridge answers, look at the switch again.", false},
		{"the wait is over", fmt.Errorf("the lock: %w", context.DeadlineExceeded), http.StatusServiceUnavailable, "stopping",
			"Once the bridge answers, look at the switch again.", false},
		{"anything else", errors.New("the record " + secret + " is odd"), http.StatusInternalServerError, "save-config",
			"The bridge log says why.", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := loggingtest.Record(t)
			srv, _, cfgPath := newTestServer(t)
			w := watchOffSave(srv)
			srv.deps.CloudCopyOnSave = func(ctx context.Context, held bool) (func(), error) {
				w.refuse = tc.refuse
				return w.askOn(ctx, held)
			}
			before := mustRead(t, cfgPath)
			var body struct{ Error, Message string }
			if code := doJSON(t, srv.Handler(), http.MethodPatch, "/api/settings",
				map[string]any{"libraryName": "After", "updateCheckEnabled": false, "cloudCopyEnabled": true}, &body); code != tc.status || body.Error != tc.code {
				t.Fatalf("the save answered %d %+v, want %d %s", code, body, tc.status, tc.code)
			}
			if !strings.HasPrefix(body.Message, `"Copy music to 1-bit Cloud" was not turned on, and nothing was saved. `) ||
				!strings.Contains(body.Message, tc.says) || strings.Contains(body.Message, secret) {
				t.Errorf("the answer is %q, want what was not done and %q, and no path", body.Message, tc.says)
			}
			if got := len(logs.Carrying(secret)) > 0; got != tc.logged {
				t.Errorf("what serve said is in the log: %t, want %t: %q", got, tc.logged, logs.All())
			}
			if after := mustRead(t, cfgPath); !bytes.Equal(after, before) {
				t.Errorf("the refused save changed the file:\n%s", after)
			}
			if live := srv.deps.CfgHolder.Load(); live.CloudCopy.Enabled || live.LibraryName != "Test Library" || !live.Update.EffectiveCheckEnabled() {
				t.Errorf("the refused save changed the live settings: %+v", live)
			}
			did, _ := w.seen()
			if got, want := strings.Join(did, ", "), "the lock taken, the on asked, the lock held true, the lock let go"; got != want {
				t.Errorf("the refused save did %q, want %q", got, want)
			}
		})
	}
}

// TestAnOnWhoseSwitchWasTurnedOffSinceItsLook: a save that found the switch on asked
// nothing, and another one turns it off while this one waits for the console's lock. What
// would be saved then is an on that nobody was asked about, so it is refused.
func TestAnOnWhoseSwitchWasTurnedOffSinceItsLook(t *testing.T) {
	srv, _, cfgPath := newTestServer(t)
	writePlayerConfig(t, srv, cfgPath, "cloudCopy:\n  enabled: true\n")
	w := watchOffSave(srv)
	srv.deps.CloudCopyOnSave = w.askOn
	waits := make(chan struct{})
	var once sync.Once
	srv.testSettingsWriteWaits = func() { once.Do(func() { close(waits) }) }

	srv.mu.Lock()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, loopbackReq(http.MethodPatch, "/api/settings", `{"cloudCopyEnabled": true, "libraryName": "After"}`))
		answered <- rr
	}()
	select {
	case <-waits:
	case <-time.After(time.Minute):
		srv.mu.Unlock()
		t.Fatal("the save never waited for the console's lock")
	}
	err := srv.deps.CfgHolder.Update(cfgPath, func(next *config.Config) error {
		next.CloudCopy.Enabled = false
		return nil
	})
	srv.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	var rr *httptest.ResponseRecorder
	select {
	case rr = <-answered:
	case <-time.After(time.Minute):
		t.Fatal("the save never answered once the console's lock was free")
	}
	var body struct{ Error, Message string }
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil || rr.Code != http.StatusConflict ||
		body.Error != "cloud-copy-changed" || !strings.Contains(body.Message, "Nothing was saved") {
		t.Errorf("the save answered %d %s (%v), want 409 cloud-copy-changed", rr.Code, rr.Body, err)
	}
	if live := srv.deps.CfgHolder.Load(); live.CloudCopy.Enabled || live.LibraryName != "Test Library" || filesCloudCopyKey(t, cfgPath) {
		t.Errorf("the refused save was saved: the switch on %t, the library %q", live.CloudCopy.Enabled, live.LibraryName)
	}
	if did, _ := w.seen(); len(did) != 0 {
		t.Errorf("the save did %q, want nothing asked", did)
	}
}

// signedInJob is a bridge's sign-in to 1-bit Cloud, complete, as an earlier run left it on
// the disk. Such a one is at rest: it asks nobody anything before the next press.
func signedInJob(t *testing.T) *cloudcopy.Job {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, cloudcopy.FileName), []byte(`{"version": 1, "grantId": "g", "deviceSecret": "d",
		"step": "active", "libraryURL": "https://library.example", "libraryName": "Attic", "uploadToken": "u"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	job := cloudcopy.Start(ctx, dir, func() { /* this folder has no lock to let go */ })
	t.Cleanup(func() {
		stop()
		<-job.Done()
	})
	if got := job.Status().State; got != cloudcopy.StateSignedIn {
		t.Fatalf("the sign-in is %q, want %q", got, cloudcopy.StateSignedIn)
	}
	return job
}

// shownText is the text inside n that is on the page as it arrives, each run of white
// space one space.
func shownText(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		if n.Type == html.ElementNode && htmlHasAttr(n, "hidden") {
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return strings.Join(strings.Fields(b.String()), " ")
}

// cloudCopyField is the switch on srv's Settings page and the row around it, nil where
// the page has none.
func cloudCopyField(t *testing.T, srv *Server, onLAN bool) (box, row *html.Node) {
	t.Helper()
	inputs := settingsInputs(t, pageOn(t, srv, "/settings", onLAN))
	at := slices.IndexFunc(inputs, func(in *html.Node) bool { return railAttr(in, "name") == "cloudCopyEnabled" })
	if at < 0 {
		return nil, nil
	}
	return inputs[at], fieldOf(inputs[at])
}

// TestTheCloudCopyRowOnTheSettingsPage: what the row says beside the switch. To sign out
// first, while the bridge is signed in, and not on the home-network socket, where the
// console says nothing of the sign-in. To turn it off before going back to an older
// version, for as long as bridge.yaml holds the key, whatever the switch in effect, and
// where that file cannot be understood. And where the control plane decides the switch
// there is no row at all, on either socket.
func TestTheCloudCopyRowOnTheSettingsPage(t *testing.T) {
	const (
		on       = "cloudCopy:\n  enabled: true\n"
		signOut  = "Sign out on the 1-bit Cloud page before you turn this off. Otherwise the permission stays in your account."
		rollback = "Turn this off before you go back to a version from before 0.2.5."
		inFile   = "It is off now, but bridge.yaml still holds it: take cloudCopy out of that file."
	)
	for _, tc := range []struct {
		name, file, variable       string
		signedIn, onLAN            bool
		managed                    config.DeploymentConfig
		gone, checked              bool
		signOut, rollback, theFile bool
	}{
		{name: "off"},
		{name: "on", file: on, checked: true, rollback: true},
		{name: "on and signed in", file: on, signedIn: true, checked: true, signOut: true, rollback: true},
		{name: "on and signed in, over the home network", file: on, signedIn: true, onLAN: true, checked: true, rollback: true},
		{name: "off by the environment over a file that says on", file: on, variable: "false", rollback: true, theFile: true},
		{name: "off in the file", file: "cloudCopy:\n  enabled: false\n", rollback: true, theFile: true},
		{name: "on by the environment alone", variable: "true", checked: true},
		{name: "the control plane restarts this bridge", file: on, signedIn: true, managed: config.DeploymentConfig{ManagedControls: []string{config.ManagedControlRestart}}, gone: true},
		{name: "the same over the home network", file: on, onLAN: true, managed: config.DeploymentConfig{ManagedControls: []string{config.ManagedControlRestart}}, gone: true},
		{name: "the control plane names the switch", managed: config.DeploymentConfig{ManagedSettings: []string{"cloudCopyEnabled"}}, gone: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.variable != "" {
				t.Setenv("BRIDGE_CLOUD_COPY_ENABLED", tc.variable)
			}
			srv, _, cfgPath := newTestServer(t)
			writePlayerConfig(t, srv, cfgPath, tc.file)
			cfg := srv.deps.CfgHolder.Clone()
			cfg.Deployment = tc.managed
			srv.deps.CfgHolder.Store(cfg)
			if tc.signedIn {
				srv.deps.CloudCopy = signedInJob(t)
			}
			box, row := cloudCopyField(t, srv, tc.onLAN)
			if tc.gone {
				if box != nil {
					t.Fatalf("the page has the row: %s", shownText(row))
				}
				return
			}
			if box == nil {
				t.Fatal("the page has no such switch")
			}
			said := shownText(row)
			if got := htmlHasAttr(box, "checked"); got != tc.checked || railAttr(box, "role") != "switch" {
				t.Errorf("the switch is on %t, want %t", got, tc.checked)
			}
			for _, always := range []string{"Copy music to 1-bit Cloud restart", "Off by default", "A change takes effect after a restart.",
				"BRIDGE_CLOUD_COPY_ENABLED environment variable is set, it sets this switch at every start"} {
				if !strings.Contains(said, always) {
					t.Errorf("the row does not say %q: %s", always, said)
				}
			}
			if railFind(row, func(n *html.Node) bool { return n.Data == "a" && railAttr(n, "href") == "/cloud" }) == nil {
				t.Error("the row has no link to the page")
			}
			for sentence, want := range map[string]bool{signOut: tc.signOut, rollback: tc.rollback, inFile: tc.theFile} {
				if got := strings.Contains(said, sentence); got != want {
					t.Errorf("the row says %q: %t, want %t: %s", sentence, got, want, said)
				}
			}
		})
	}
}

// TestAFileThatCannotBeUnderstoodMayHoldTheCloudCopyKey: the page says to turn the switch
// off before going back to an older version also where nobody can tell whether the file
// holds the key, and says nothing of it where there is no file.
func TestAFileThatCannotBeUnderstoodMayHoldTheCloudCopyKey(t *testing.T) {
	srv, _, cfgPath := newTestServer(t)
	for _, tc := range []struct {
		name string
		make func() error
		want bool
	}{
		{"a file that is no YAML", func() error { return os.WriteFile(cfgPath, []byte("\tlibraryName: {\n"), 0o600) }, true},
		{"no file", func() error { return os.Remove(cfgPath) }, false},
		{"a folder in its place", func() error { return os.Mkdir(cfgPath, 0o700) }, true},
	} {
		if err := tc.make(); err != nil {
			t.Fatal(err)
		}
		if got := srv.filesCloudCopy(); got != tc.want {
			t.Errorf("%s: the file may hold the key %t, want %t", tc.name, got, tc.want)
		}
	}
}

// TestTheCloudCopyRowFollowsASave: the page is not read again after a save, so the line on
// going back to an older version comes with an on and goes with an off, and the advice to
// take the key out of the file goes once a save has done that. A save that the bridge
// refuses, or that changes something else, leaves the lines alone.
func TestTheCloudCopyRowFollowsASave(t *testing.T) {
	const rollback, inFile = "cloud-copy-rollback", "cloud-copy-filed"
	for _, tc := range []struct {
		name, file, variable, steps string
		refuse                      error
		sent                        []any
		shown                       [][2]bool // after each save: the line, and its advice on the file
	}{
		{name: "on and off again", steps: "tick cloudCopyEnabled, save, libraryName=Attic, save, tick cloudCopyEnabled, save",
			sent: []any{true, true, false}, shown: [][2]bool{{true, false}, {true, false}, {false, false}}},
		{name: "refused", steps: "tick cloudCopyEnabled, save", refuse: ErrCloudCopyOnTrial,
			sent: []any{true}, shown: [][2]bool{{false, false}}},
		{name: "out of a file that the environment outvotes", file: "cloudCopy:\n  enabled: true\n", variable: "false",
			steps: "libraryName=Attic, save, tick cloudCopyEnabled, save, tick cloudCopyEnabled, save",
			sent:  []any{false, true, false}, shown: [][2]bool{{true, true}, {true, false}, {false, false}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.variable != "" {
				t.Setenv("BRIDGE_CLOUD_COPY_ENABLED", tc.variable)
			}
			srv, _, cfgPath := newTestServer(t)
			writePlayerConfig(t, srv, cfgPath, tc.file)
			srv.deps.CloudCopyOnSave = func(context.Context, bool) (func(), error) {
				return func() { /* nothing is held here */ }, tc.refuse
			}
			saves, did := settingsFormSaves(t, srv, tc.steps)
			if len(saves) != len(tc.sent) {
				t.Fatalf("the page made the saves %q, want %d", did, len(tc.sent))
			}
			for n, save := range saves {
				if save.Sent["cloudCopyEnabled"] != tc.sent[n] {
					t.Errorf("save %d sent the switch as %v, want %v", n+1, save.Sent["cloudCopyEnabled"], tc.sent[n])
				}
				line, advice := save.Boxes[rollback], save.Boxes[inFile] // which lies in the line, where the page has it
				if got := [2]bool{!line.Hidden, !line.Hidden && advice.Value != "" && !advice.Hidden}; got != tc.shown[n] {
					t.Errorf("after save %d the page shows the line on going back, and its advice on the file, as %v, want %v", n+1, got, tc.shown[n])
				}
			}
			if last := tc.sent[len(tc.sent)-1].(bool) && tc.refuse == nil; filesCloudCopyKey(t, cfgPath) != last {
				t.Errorf("at the end the file names cloudCopy %t, want %t", !last, last)
			}
		})
	}
}
