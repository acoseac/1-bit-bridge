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

// TestWhatTheEnvironmentMadeOfTheCloudCopySwitchStaysOutOfTheFile: a save can carry the
// switch as BRIDGE_CLOUD_COPY_ENABLED set it at the start, whoever sends it. That is no
// change of the switch: it asks nothing and writes no key, and where the file writes one,
// that stays.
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
			if railAttr(box, "autocomplete") != "off" {
				t.Error("a browser may put back how the switch stood before the page was loaded again, and a save would send that")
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

// switchRow is what a save of the form sent of the switch, nil for nothing, and the row
// as the end of that save left it: the box, which is held while the page doesn't know how
// the switch stands, the line on going back to an older version and its advice to take the
// key out of the file. asked is how often the page asked the bridge for the settings on
// account of the save, and says what it then says of the switch.
type switchRow struct {
	sent         any
	on, held     bool
	line, advice bool
	asked        int
	says         string
}

// What the page says of the switch once it has asked the bridge: where the bridge has what the
// save sent, where it has not, or not yet, and where the question got no answer either.
const (
	shownAsSaved = `"Copy music to 1-bit Cloud" shows what the bridge has saved.`
	shownForNow  = `"Copy music to 1-bit Cloud" shows how it stood a moment ago. Your change may still come through: load this page again to see.`
	loadAgain    = `Load this page again to see whether "Copy music to 1-bit Cloud" is on.`
)

// switchCase is the steps somebody takes on the Settings page over a file, what the row
// shows after each save, and whether the file names cloudCopy at the end.
type switchCase struct {
	name, file, variable, steps string
	refuse                      error
	want                        []switchRow
	filed                       bool
}

const cloudCopyIsOn = "cloudCopy:\n  enabled: true\n"

// run takes the steps on the shipped form, over the console's real handler. In them, "the
// switch" is its box, and "off elsewhere" another window that turns it off.
func (tc switchCase) run(t *testing.T) []settingsFormSave {
	t.Helper()
	if tc.variable != "" {
		t.Setenv("BRIDGE_CLOUD_COPY_ENABLED", tc.variable)
	}
	srv, _, cfgPath := newTestServer(t)
	writePlayerConfig(t, srv, cfgPath, tc.file)
	srv.deps.CloudCopyOnSave = func(context.Context, bool) (func(), error) {
		return func() { /* nothing is held here */ }, tc.refuse
	}
	saves, did := settingsFormSaves(t, srv, strings.NewReplacer(
		"the switch", "tick cloudCopyEnabled", "off elsewhere", `elsewhere {"cloudCopyEnabled":false}`).Replace(tc.steps))
	if len(saves) != len(tc.want) {
		t.Fatalf("the page made the saves %q, want %d", did, len(tc.want))
	}
	for n, save := range saves {
		line, advice := save.Boxes["cloud-copy-rollback"], save.Boxes["cloud-copy-filed"] // which lies in the line, where the page has it
		box := save.Ticks["cloudCopyEnabled"]
		got := switchRow{save.Sent["cloudCopyEnabled"], box.On, box.Held, !line.Hidden,
			!line.Hidden && advice.Value != "" && !advice.Hidden, save.Reads, ""}
		for _, words := range []string{shownAsSaved, shownForNow, loadAgain} {
			if strings.Contains(save.Says, words) {
				got.says += words
			}
		}
		if got != tc.want[n] {
			t.Errorf("save %d, after which the page says %q:\n got %+v\nwant %+v", n+1, save.Says, got, tc.want[n])
		}
	}
	if got := filesCloudCopyKey(t, cfgPath); got != tc.filed {
		t.Errorf("at the end the file names cloudCopy %t, want %t", got, tc.filed)
	}
	return saves
}

// TestTheCloudCopyRowFollowsASave: a save carries the switch only where its box differs from
// what the page was given or last saved. The page is not read again after a save, so the
// line on going back to an older version comes with an on and goes with an off, and the
// advice to take the key out of the file goes once a save has done that. A save that the
// bridge refuses, or that changes something else, leaves box and lines alone.
func TestTheCloudCopyRowFollowsASave(t *testing.T) {
	for _, tc := range []switchCase{
		{name: "on and off again", steps: "the switch, save, libraryName=Attic, save, the switch, save",
			want: []switchRow{{sent: true, on: true, line: true}, {on: true, line: true}, {sent: false}}},
		{name: "on, and off again before the save", steps: "the switch, the switch, save", want: []switchRow{{}}},
		{name: "turned off by another window since this one was opened", file: cloudCopyIsOn,
			steps: "off elsewhere, libraryName=Attic, save", want: []switchRow{{on: true, line: true}}},
		{name: "turned off by another window since this one turned it on",
			steps: "the switch, save, off elsewhere, libraryName=Attic, save",
			want:  []switchRow{{sent: true, on: true, line: true}, {on: true, line: true}}},
		{name: "on here as in another window by then", steps: `elsewhere {"cloudCopyEnabled":true}, the switch, save`,
			want: []switchRow{{sent: true, on: true, line: true}}, filed: true},
		{name: "refused, and off again", steps: "the switch, save, libraryName=Attic, save, the switch, save", refuse: ErrCloudCopyOnTrial,
			want: []switchRow{{sent: true, on: true}, {sent: true, on: true}, {}}},
		{name: "refused while the file holds the key", file: cloudCopyIsOn, variable: "false",
			steps: "the switch, save", refuse: ErrCloudCopyOnTrial,
			want: []switchRow{{sent: true, on: true, line: true, advice: true}}, filed: true},
		{name: "out of a file that the environment outvotes", file: cloudCopyIsOn, variable: "false",
			steps: "libraryName=Attic, save, the switch, save, the switch, save",
			want:  []switchRow{{line: true, advice: true}, {sent: true, on: true, line: true}, {sent: false}}},
	} {
		t.Run(tc.name, func(t *testing.T) { tc.run(t) })
	}
}

// TestACloudCopySwitchWhoseSaveGotNoAnswer: the bridge may have written it or not, and
// another window may have turned it off since. So the page asks the bridge, and takes its
// answer for the box and for what the next save compares it with: no later save turns the
// switch on again by itself. Where the bridge doesn't say either, the box is held, every
// save leaves the switch out, and the page says to load it again, until a later save has
// heard how it stands. Meanwhile the file may hold the key, so the line on going back to an
// older version stands, also where it was hidden before. It stays where the bridge says
// something else than what the save sent: that save may still be on its way into the file, and
// the page says no more than how the switch stood when it asked.
func TestACloudCopySwitchWhoseSaveGotNoAnswer(t *testing.T) {
	const thenTheName = ", libraryName=Attic, save"
	unknown := switchRow{on: true, held: true, line: true, asked: 1, says: loadAgain}
	on, off := switchRow{on: true, line: true}, switchRow{line: true}
	// lost is the row after a save that sent the switch and heard nothing.
	lost := func(sent bool, then switchRow) switchRow {
		then.sent, then.asked = sent, 1
		if then.says == "" {
			then.says = shownAsSaved
		}
		return then
	}
	// notYet is the row where the bridge says something else than what the save sent.
	notYet := func(row switchRow) switchRow {
		row.says = shownForNow
		return row
	}
	for _, tc := range []switchCase{
		{name: "an on that was written, and turned off by another window",
			steps: "the switch, send, lose 1, off elsewhere" + thenTheName, want: []switchRow{lost(true, on), on}},
		{name: "an on that another window turned off before this one gave up on it",
			steps: "the switch, send, off elsewhere, lose 1" + thenTheName, want: []switchRow{lost(true, notYet(off)), off}},
		{name: "an on that never reached the bridge", steps: "the switch, cut" + thenTheName,
			want: []switchRow{lost(true, notYet(off)), off}},
		{name: "an on that the bridge writes only after it was asked", steps: "the switch, cut, late 1" + thenTheName,
			want: []switchRow{lost(true, notYet(off)), off}, filed: true},
		{name: "an on that the bridge had not when it was asked, turned on again and off", steps: "the switch, cut, the switch, save, the switch, save",
			want: []switchRow{lost(true, notYet(off)), {sent: true, on: true, line: true}, {sent: false}}},
		{name: "an on that was written, and its box cleared", steps: "the switch, send, lose 1, the switch, save",
			want: []switchRow{lost(true, on), {sent: false}}},
		{name: "an off that was written", file: cloudCopyIsOn, steps: "the switch, send, lose 1" + thenTheName,
			want: []switchRow{lost(false, switchRow{line: true}), {line: true}}},
		{name: "an off that never reached the bridge", file: cloudCopyIsOn, steps: "the switch, cut" + thenTheName,
			want: []switchRow{lost(false, notYet(on)), on}, filed: true},
		{name: "an on that never reached a bridge whose file holds the key", file: cloudCopyIsOn, variable: "false",
			steps: "the switch, cut", want: []switchRow{lost(true, notYet(switchRow{line: true, advice: true}))}, filed: true},
		{name: "a failure of the bridge's own", steps: `the switch, send, answer 1 500 {"error":"save-config"}, off elsewhere` + thenTheName,
			want: []switchRow{lost(true, on), on}},
		{name: "an answer that is not the bridge's", steps: "the switch, send, answer 1 404 <html>, off elsewhere" + thenTheName,
			want: []switchRow{lost(true, on), on}},
		{name: "an on that was written, and the bridge not heard after it",
			steps: "the switch, reads fail, send, lose 1, off elsewhere" + thenTheName + ", reads work, libraryName=Cellar, save, the switch, save",
			want:  []switchRow{lost(true, unknown), unknown, {line: true, asked: 1, says: shownForNow}, {sent: true, on: true, line: true}}, filed: true},
		{name: "an on that never reached the bridge, and the bridge not heard after it",
			steps: "the switch, reads fail, cut" + thenTheName, want: []switchRow{lost(true, unknown), unknown}},
		{name: "an on that never reached a bridge whose file holds the key, and the bridge not heard after it", file: cloudCopyIsOn, variable: "false",
			steps: "the switch, reads fail, cut, reads work" + thenTheName,
			want:  []switchRow{lost(true, unknown), {line: true, advice: true, asked: 1, says: shownForNow}}, filed: true},
		{name: "an answer about the settings that leaves the switch out",
			steps: "the switch, reads odd, send, lose 1" + thenTheName, want: []switchRow{lost(true, unknown), unknown}, filed: true},
		{name: "a save of something else that got no answer", file: cloudCopyIsOn, steps: "libraryName=Attic, send, lose 1",
			want: []switchRow{on}, filed: true},
		// Two saves ask, and the later one has said something by the time the bridge is heard.
		{name: "the later of two questions is answered first", steps: "the switch, reads wait, send, lose 1, libraryName=Attic, send, answer 2, hear 2, hear 1",
			want: []switchRow{{sent: true, on: true, line: true, asked: 2, says: shownAsSaved}, {on: true, line: true, asked: 1, says: shownAsSaved}}, filed: true},
		{name: "the older of two questions is answered first", steps: "the switch, reads wait, send, lose 1, libraryName=Attic, send, answer 2, hear 1, hear 2",
			want: []switchRow{{sent: true, on: true, line: true, asked: 2}, {on: true, line: true, asked: 1, says: shownAsSaved}}, filed: true},
		{name: "an answer that is older than the save in doubt",
			steps: "the switch, reads wait, send, lose 1, reads work" + thenTheName + ", the switch, reads wait, send, lose 3, hear 1, hear 3",
			want: []switchRow{{sent: true, held: true, line: true, asked: 3}, {on: true, line: true, asked: 1, says: shownAsSaved},
				lost(false, switchRow{line: true})}},
	} {
		t.Run(tc.name, func(t *testing.T) { tc.run(t) })
	}
}

// TestTheRestartThatTheCloudCopySwitchWaitsFor: where the saved switch is not the one that the
// bridge runs with, Settings has the button that restarts it, whoever turned the switch and
// whenever: the page for the copy sends somebody there. Everywhere else the button waits for a
// save, as before, and a bridge whose restarts are its host's has none.
func TestTheRestartThatTheCloudCopySwitchWaitsFor(t *testing.T) {
	restarts := config.DeploymentConfig{ManagedControls: []string{config.ManagedControlRestart}}
	named := config.DeploymentConfig{ManagedSettings: []string{"cloudCopyEnabled"}}
	for _, tc := range []struct {
		name                       string
		saved, runs, demo, onLAN   bool
		managed                    config.DeploymentConfig
		none, shown, pageSendsHere bool
	}{
		{name: "off"},
		{name: "on since the start", saved: true, runs: true},
		{name: "turned on", saved: true, shown: true, pageSendsHere: true},
		{name: "turned on, over the home network", saved: true, onLAN: true, shown: true},
		{name: "turned off, and still running", runs: true, shown: true},
		{name: "a demo bridge, which runs none", saved: true, demo: true},
		{name: "the control plane restarts this bridge", saved: true, managed: restarts, none: true},
		{name: "the control plane decides the switch", saved: true, managed: named},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _, _ := newTestServer(t)
			cfg := srv.deps.CfgHolder.Clone()
			cfg.CloudCopy.Enabled, cfg.Demo.Enabled, cfg.Deployment = tc.saved, tc.demo, tc.managed
			srv.deps.CfgHolder.Store(cfg)
			if tc.runs {
				srv.deps.CloudCopy = cloudcopy.WithoutLock()
			}
			actions := htmlByID(parsedPage(t, srv, "/settings", tc.onLAN), "restart-actions")
			button := railFind(actions, func(n *html.Node) bool { return railAttr(n, "id") == "restart-btn" })
			if (button == nil) != tc.none {
				t.Fatalf("the page has a button for the restart: %t, want %t", button != nil, !tc.none)
			}
			if button != nil && htmlHasAttr(button, "hidden") == tc.shown {
				t.Errorf("the button for the restart is there to press: %t, want %t", !tc.shown, tc.shown)
			}
			main := railFind(parsedPage(t, srv, "/cloud", tc.onLAN), func(n *html.Node) bool { return n.Data == "main" })
			sends := railFind(main, func(n *html.Node) bool { return railAttr(n, "href") == "/settings#restart-actions" }) != nil
			if sends != tc.pageSendsHere {
				t.Errorf("the page for the copy sends somebody to it: %t, want %t", sends, tc.pageSendsHere)
			}
		})
	}
}

// TestTheRestartButtonAfterASaveOfTheCloudCopySwitch: the button that the bridge has drawn stays
// through a save of something else. A save of the switch that got no answer, and that the bridge
// has all the same, is followed by a restart as one that was answered: the button comes up, and
// this tab remembers it for the next page. One that the bridge does not have changes neither.
func TestTheRestartButtonAfterASaveOfTheCloudCopySwitch(t *testing.T) {
	type due struct{ button, remembered bool }
	const rename = "libraryName=Attic, save"
	for _, tc := range []struct {
		name, file, steps string
		runs, hosted      bool
		want              []due
	}{
		{name: "nothing waits", steps: rename, want: []due{{}}},
		{name: "turned on before this page was opened", file: cloudCopyIsOn, steps: rename + ", " + rename, want: []due{{button: true}, {button: true}}},
		{name: "turned off before this page was opened", runs: true, steps: rename, want: []due{{button: true}}},
		{name: "turned on here", steps: "the switch, save, " + rename, want: []due{{true, true}, {true, true}}},
		{name: "an on that was written and got no answer", steps: "the switch, send, lose 1, " + rename, want: []due{{true, true}, {true, true}}},
		{name: "an off that was written and got no answer", file: cloudCopyIsOn, runs: true, steps: "the switch, send, lose 1", want: []due{{true, true}}},
		{name: "an on that never reached the bridge", steps: "the switch, cut, " + rename, want: []due{{}, {}}},
		{name: "an on that the bridge is heard to have only later", steps: "the switch, reads fail, send, lose 1, reads work, " + rename,
			want: []due{{}, {true, true}}},
		{name: "a save of something else that got no answer", steps: "libraryName=Attic, send, lose 1", want: []due{{}}},
		{name: "where the host restarts this bridge", hosted: true, steps: rename, want: []due{{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _, cfgPath := newTestServer(t)
			writePlayerConfig(t, srv, cfgPath, tc.file)
			if tc.runs {
				srv.deps.CloudCopy = cloudcopy.WithoutLock()
			}
			if tc.hosted {
				cfg := srv.deps.CfgHolder.Clone()
				cfg.Deployment.ManagedControls = []string{config.ManagedControlRestart}
				srv.deps.CfgHolder.Store(cfg)
			}
			saves, did := settingsFormSaves(t, srv, strings.ReplaceAll(tc.steps, "the switch", "tick cloudCopyEnabled"))
			if len(saves) != len(tc.want) {
				t.Fatalf("the page made the saves %q, want %d", did, len(tc.want))
			}
			for n, save := range saves {
				if got := (due{save.Restart, save.Due}); got != tc.want[n] {
					t.Errorf("after save %d, of which the page says %q: %+v, want %+v", n+1, save.Says, got, tc.want[n])
				}
			}
		})
	}
}
