package admin

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"golang.org/x/net/html"
	"gopkg.in/yaml.v3"

	"github.com/acoseac/1-bit-bridge/internal/config"
)

// The Settings page's two AcoustID keys (backlog B1972): the application key
// names the program, the user key the person, and from 1 January 2027 AcoustID
// refuses a lookup without the second. Both are saved by one set of rules, and
// neither is ever shown again.

// acoustIDKeys are the two: the field a save sends, the one GET says it is
// there by, the key bridge.yaml holds it under, the variable that wins over the
// file, the page the key comes from, and the value these tests keep first.
var acoustIDKeys = []struct{ field, set, leaf, variable, from, stored string }{
	{"fingerprintApiKey", "fingerprintKeySet", "apiKey", "ACOUSTID_API_KEY", "https://acoustid.org/new-application", "storedAppKey4711"},
	{"fingerprintUserKey", "fingerprintUserKeySet", "userKey", "ACOUSTID_USER_KEY", "https://acoustid.org/api-key", "storedUserKey0815"},
}

// clearAcoustIDVariables takes both keys' variables out of the test's
// environment, since each wins over the file.
func clearAcoustIDVariables(t *testing.T) {
	t.Helper()
	for _, key := range acoustIDKeys {
		t.Setenv(key.variable, "")
	}
}

// storeAcoustIDKeys saves both keys through the console.
func storeAcoustIDKeys(t *testing.T, srv *Server) {
	t.Helper()
	both := map[string]any{}
	for _, key := range acoustIDKeys {
		both[key.field] = key.stored
	}
	if code, answer := saveSettings(t, srv, both); code != 200 {
		t.Fatalf("premise: a save of both keys is answered %d: %+v", code, answer)
	}
}

// askConsole sends one request to the console and returns its answer, which
// holds none of the keys, whatever its letters' case.
func askConsole(t *testing.T, srv *Server, method, path string, body any, keys ...string) (int, []byte) {
	t.Helper()
	sent, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	r := loopbackRequest(method, path, testConsoleHost, bytes.NewReader(sent))
	r.Header.Set("Content-Type", "application/json")
	rr := serveTo(srv, r)
	for _, key := range keys {
		if strings.Contains(strings.ToLower(rr.Body.String()), strings.ToLower(key)) {
			t.Errorf("%s %s answers with the key %q", method, path, key)
		}
	}
	return rr.Code, rr.Body.Bytes()
}

// saveSettings sends one save of the settings, whose answer names no key it
// was sent.
func saveSettings(t *testing.T, srv *Server, sent map[string]any) (int, settingsPatchResponse) {
	t.Helper()
	var keys []string
	for _, key := range acoustIDKeys {
		keys = append(keys, key.stored)
		if v, ok := sent[key.field].(string); ok && strings.TrimSpace(v) != "" {
			keys = append(keys, strings.TrimSpace(v))
		}
	}
	code, raw := askConsole(t, srv, "PATCH", "/api/settings", sent, keys...)
	var answer settingsPatchResponse
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatalf("the save's answer does not read: %v\n%s", err, raw)
	}
	return code, answer
}

// acoustIDKeysHeld is each key, by its name in bridge.yaml, as the file holds
// it. The running config holds the same, or the test fails.
func acoustIDKeysHeld(t *testing.T, srv *Server, cfgPath string) map[string]string {
	t.Helper()
	filed, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	running, err := yaml.Marshal(map[string]any{"fingerprint": srv.deps.CfgHolder.Load().Fingerprint})
	if err != nil {
		t.Fatal(err)
	}
	keys := func(text []byte) map[string]string {
		var doc struct {
			Fingerprint map[string]any `yaml:"fingerprint"`
		}
		if err := yaml.Unmarshal(text, &doc); err != nil {
			t.Fatalf("the config does not parse: %v", err)
		}
		held := map[string]string{}
		for _, key := range acoustIDKeys {
			held[key.leaf], _ = doc.Fingerprint[key.leaf].(string)
		}
		return held
	}
	held := keys(filed)
	for leaf, value := range keys(running) {
		if held[leaf] != value {
			t.Errorf("bridge.yaml holds fingerprint.%s %q, and the running config %q", leaf, held[leaf], value)
		}
	}
	return held
}

// TestEachAcoustIDKeyIsSavedByTheSameRules sends each key every way a save can,
// one save after the other: left out and blank keep what is stored, the stored
// key again is no change, another one is live, 128 bytes are taken and 129 are
// refused. The other key stays as it is throughout, and GET says of each that
// it is there, never what it is.
func TestEachAcoustIDKeyIsSavedByTheSameRules(t *testing.T) {
	clearAcoustIDVariables(t)
	longest := strings.Repeat("k", 128)
	for i, key := range acoustIDKeys {
		t.Run(key.field, func(t *testing.T) {
			srv, _, cfgPath := newTestServer(t)
			storeAcoustIDKeys(t, srv)
			other := acoustIDKeys[1-i]
			for _, save := range []struct {
				what, sent string
				code       int
				status     applyStatus
				held       string
			}{
				{"left out", "", 200, "", key.stored},
				{"blank", " \t ", 200, applyUnchanged, key.stored},
				{"the stored key", "  " + key.stored + "\n", 200, applyUnchanged, key.stored},
				{"another", "  anotherKey1234  ", 200, applyLive, "anotherKey1234"},
				{"128 bytes", longest, 200, applyLive, longest},
				{"129 bytes", longest + "k", 400, "", longest},
			} {
				sent := map[string]any{"libraryName": "Renamed"}
				if save.sent != "" {
					sent[key.field] = save.sent
				}
				code, answer := saveSettings(t, srv, sent)
				if code != save.code || answer.Fields[key.field].Status != save.status || answer.RestartRequired {
					t.Errorf("%s: answered %d, %+v, want %d and the status %q", save.what, code, answer, save.code, save.status)
				}
				held := acoustIDKeysHeld(t, srv, cfgPath)
				if held[key.leaf] != save.held || held[other.leaf] != other.stored {
					t.Errorf("%s: the bridge holds %v, want %q and the other key as it was", save.what, held, save.held)
				}
			}
			var got map[string]any
			_, raw := askConsole(t, srv, "GET", "/api/settings", nil, longest, other.stored)
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if got[key.set] != true || got[other.set] != true {
				t.Errorf("GET says %s %v and %s %v, want both true", key.set, got[key.set], other.set, got[other.set])
			}
		})
	}
}

// TestGETSaysAnAcoustIDKeyIsThereWhereverItComesFrom: a key in the environment
// is in use as one in the file is, and a variable of blanks is none.
func TestGETSaysAnAcoustIDKeyIsThereWhereverItComesFrom(t *testing.T) {
	for i, key := range acoustIDKeys {
		t.Run(key.field, func(t *testing.T) {
			clearAcoustIDVariables(t)
			srv, _, _ := newTestServer(t)
			for _, tc := range []struct {
				variable string
				want     bool
			}{{"", false}, {"  ", false}, {"fromTheEnvironment", true}} {
				t.Setenv(key.variable, tc.variable)
				var got map[string]any
				_, raw := askConsole(t, srv, "GET", "/api/settings", nil, "fromTheEnvironment")
				if err := json.Unmarshal(raw, &got); err != nil {
					t.Fatal(err)
				}
				if other := acoustIDKeys[1-i]; got[key.set] != tc.want || got[other.set] != false {
					t.Errorf("%s=%q: GET says %s %v and %s %v, want %v and false",
						key.variable, tc.variable, key.set, got[key.set], other.set, got[other.set], tc.want)
				}
			}
		})
	}
}

// TestASaveOfBothAcoustIDKeysIsTakenOrRefusedWhole: one save changes both; one
// of the two past its length refuses the save, and the bridge goes on with the
// pair it had, whichever key it is.
func TestASaveOfBothAcoustIDKeysIsTakenOrRefusedWhole(t *testing.T) {
	clearAcoustIDVariables(t)
	srv, _, cfgPath := newTestServer(t)
	storeAcoustIDKeys(t, srv)
	app, user := acoustIDKeys[0], acoustIDKeys[1]

	code, answer := saveSettings(t, srv, map[string]any{app.field: "newAppKey", user.field: "newUserKey"})
	if code != 200 || answer.Fields[app.field].Status != applyLive || answer.Fields[user.field].Status != applyLive {
		t.Errorf("both keys: answered %d, %+v, want 200 and both live", code, answer)
	}
	saved := acoustIDKeysHeld(t, srv, cfgPath)
	if saved[app.leaf] != "newAppKey" || saved[user.leaf] != "newUserKey" {
		t.Errorf("both keys: the bridge holds %v", saved)
	}
	for i, bad := range acoustIDKeys {
		good := acoustIDKeys[1-i]
		code, _ := saveSettings(t, srv, map[string]any{bad.field: strings.Repeat("k", 129), good.field: "aGoodKey", "libraryName": "Renamed"})
		if code != 400 {
			t.Errorf("%s past its length: answered %d, want 400", bad.field, code)
		}
		if held := acoustIDKeysHeld(t, srv, cfgPath); held[app.leaf] != saved[app.leaf] || held[user.leaf] != saved[user.leaf] {
			t.Errorf("%s past its length: the bridge holds %v, want the pair it had, %v", bad.field, held, saved)
		}
		if name := srv.deps.CfgHolder.Load().LibraryName; name == "Renamed" {
			t.Errorf("%s past its length: the refused save renamed the library", bad.field)
		}
	}
}

// manageSetting gives one settings field to the control plane.
func manageSetting(t *testing.T, srv *Server, field string) {
	t.Helper()
	if err := srv.deps.CfgHolder.Update(srv.deps.CfgPath, func(c *config.Config) error {
		c.Deployment.ManagedSettings = []string{field}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestOneAcoustIDKeyIsManagedWithoutTheOther: a control plane can own either
// key alone. A save that sends that one is refused whole, and the other is
// still the console's.
func TestOneAcoustIDKeyIsManagedWithoutTheOther(t *testing.T) {
	clearAcoustIDVariables(t)
	for i, managed := range acoustIDKeys {
		t.Run(managed.field, func(t *testing.T) {
			srv, _, cfgPath := newTestServer(t)
			storeAcoustIDKeys(t, srv)
			manageSetting(t, srv, managed.field)
			free := acoustIDKeys[1-i]

			if code, _ := saveSettings(t, srv, map[string]any{managed.field: "sentKey", free.field: "ownKey"}); code != 403 {
				t.Errorf("a save of the managed key is answered %d, want 403", code)
			}
			if held := acoustIDKeysHeld(t, srv, cfgPath); held[managed.leaf] != managed.stored || held[free.leaf] != free.stored {
				t.Errorf("the refused save left %v, want the pair as it was", held)
			}
			code, answer := saveSettings(t, srv, map[string]any{free.field: "ownKey"})
			if code != 200 || answer.Fields[free.field].Status != applyLive {
				t.Errorf("a save of the other key: answered %d, %+v, want 200 and live", code, answer)
			}
			if held := acoustIDKeysHeld(t, srv, cfgPath); held[managed.leaf] != managed.stored || held[free.leaf] != "ownKey" {
				t.Errorf("the save of the other key left %v", held)
			}
		})
	}
}

// TestTheConsoleNeverShowsAnAcoustIDKey looks for both stored keys in what the
// console answers about the settings. The doctor's report and the fingerprint
// card are the bridge's own, which this server has not got.
func TestTheConsoleNeverShowsAnAcoustIDKey(t *testing.T) {
	clearAcoustIDVariables(t)
	srv, _, cfgPath := newTestServer(t)
	storeAcoustIDKeys(t, srv)
	held := acoustIDKeysHeld(t, srv, cfgPath)
	for _, key := range acoustIDKeys {
		if held[key.leaf] != key.stored {
			t.Errorf("premise: the bridge holds fingerprint.%s %q, want %q", key.leaf, held[key.leaf], key.stored)
		}
	}
	for _, path := range []string{"/api/settings", "/settings"} {
		if code, _ := askConsole(t, srv, "GET", path, nil, acoustIDKeys[0].stored, acoustIDKeys[1].stored); code != 200 {
			t.Errorf("GET %s: %d", path, code)
		}
	}
}

// keyOnFile is what a key's box says once the bridge holds one.
const keyOnFile = "key on file — leave blank to keep it"

// TestTheSettingsPageAsksForEachAcoustIDKey: each key has a password box of its
// own in a .field of its own, the user key's right under the application key's,
// so that a control plane that owns one hides that one alone. A box holds no
// value, says whether a key is stored, and says where the key comes from and
// which variable wins over it. The form posts: a browser that sends it before
// the page's script runs would otherwise put both keys in the address.
func TestTheSettingsPageAsksForEachAcoustIDKey(t *testing.T) {
	clearAcoustIDVariables(t)
	labels := map[string]string{"fingerprintApiKey": "AcoustID application key", "fingerprintUserKey": "AcoustID user key"}
	srv, _, _ := newTestServer(t)
	for _, stored := range []bool{false, true} {
		if stored {
			storeAcoustIDKeys(t, srv)
		}
		page := pageOn(t, srv, "/settings", false)
		root, err := html.Parse(strings.NewReader(page))
		if err != nil {
			t.Fatal(err)
		}
		form := railFind(root, func(n *html.Node) bool { return railAttr(n, "id") == "settings-form" })
		if form == nil || !strings.EqualFold(railAttr(form, "method"), "post") {
			t.Error("the settings form is not sent by POST")
		}
		var fields []*html.Node
		for _, in := range settingsInputs(t, page) {
			for _, key := range acoustIDKeys {
				if railAttr(in, "name") != key.field {
					continue
				}
				field := fieldOf(in)
				if field == nil || len(railFindAll(field, func(n *html.Node) bool { return railAttr(n, "name") != "" })) != 1 {
					t.Fatalf("%s has no .field of its own", key.field)
				}
				fields = append(fields, field)
				if railAttr(in, "type") != "password" || railAttr(in, "autocomplete") != "off" || htmlHasAttr(in, "value") {
					t.Errorf("%s is no empty password box: %+v", key.field, in.Attr)
				}
				if got := railAttr(in, "placeholder"); (got == keyOnFile) != stored || got == "" {
					t.Errorf("stored %v: %s says %q", stored, key.field, got)
				}
				says := strings.Join(strings.Fields(htmlText(field)), " ")
				if want := "Stored in bridge.yaml; the " + key.variable + " environment variable, when set, wins over the stored value. " +
					"Leaving the field blank keeps the current key."; !strings.HasPrefix(says, labels[key.field]) || !strings.Contains(says, want) {
					t.Errorf("the box of %s says %q", key.field, says)
				}
				if link := railFind(field, func(n *html.Node) bool { return n.Data == "a" }); link == nil || railAttr(link, "href") != key.from {
					t.Errorf("%s does not say where the key comes from, %s", key.field, key.from)
				}
			}
		}
		if len(fields) != 2 {
			t.Fatalf("stored %v: the form asks for %d of the two keys", stored, len(fields))
		}
		next := fields[0].NextSibling
		for next != nil && next.Type != html.ElementNode {
			next = next.NextSibling
		}
		if next != fields[1] {
			t.Error("the user key's box does not come right under the application key's")
		}
	}
}

// acoustIDBoxes is what a save of the form sent of the two keys, and the boxes
// as its end left them.
type acoustIDBoxes struct {
	app, user         any
	appSays, userSays settingsFormBox
	how               string
}

// acoustIDSaves takes the steps on the real form and returns each save's keys.
func acoustIDSaves(t *testing.T, srv *Server, steps string) []acoustIDBoxes {
	t.Helper()
	page := pageOn(t, srv, "/settings", false)
	if !strings.Contains(page, `name="fingerprintUserKey"`) {
		t.Fatal("the form has no box for the user key")
	}
	saves, _ := settingsFormSaves(t, srv, steps)
	var did []acoustIDBoxes
	for _, save := range saves {
		did = append(did, acoustIDBoxes{save.Sent["fingerprintApiKey"], save.Sent["fingerprintUserKey"],
			save.Boxes["fingerprintApiKey"], save.Boxes["fingerprintUserKey"], save.How})
	}
	return did
}

// TestTheSettingsFormSendsEachAcoustIDKeyOnce runs the shipped form: a save
// sends the keys typed, and once the bridge has them both boxes are empty and
// say that a key is on file, so that the next save sends neither. A save the
// bridge refuses leaves both boxes as they were typed. A key typed alone is
// sent alone, and the other box goes on saying that nothing is stored. A key
// corrected while a save is out stays in its box, and the next save sends it.
func TestTheSettingsFormSendsEachAcoustIDKeyOnce(t *testing.T) {
	clearAcoustIDVariables(t)
	const (
		noApp  = "paste a key from acoustid.org/new-application"
		noUser = "paste your key from acoustid.org/api-key"
	)
	stored := settingsFormBox{Placeholder: keyOnFile}
	tooLong := strings.Repeat("k", 129)
	for _, tc := range []struct {
		name, steps string
		want        []acoustIDBoxes
		held        map[string]string
	}{
		{"both, and a save of another setting", "fingerprintApiKey=appKey, fingerprintUserKey= userKey , save, libraryName=Renamed, save",
			[]acoustIDBoxes{{"appKey", "userKey", stored, stored, "saved"}, {nil, nil, stored, stored, "saved"}},
			map[string]string{"apiKey": "appKey", "userKey": "userKey"}},
		{"a refused save, and the key corrected", "fingerprintApiKey=appKey, fingerprintUserKey=" + tooLong + ", save, fingerprintUserKey=userKey, save",
			[]acoustIDBoxes{
				{"appKey", tooLong, settingsFormBox{"appKey", noApp, false}, settingsFormBox{tooLong, noUser, false}, "failed"},
				{"appKey", "userKey", stored, stored, "saved"}},
			map[string]string{"apiKey": "appKey", "userKey": "userKey"}},
		{"a key corrected while a save is out", "fingerprintUserKey=mistyped, send, fingerprintUserKey=userKey, answer 1, save",
			[]acoustIDBoxes{
				{nil, "mistyped", settingsFormBox{Placeholder: noApp}, settingsFormBox{"userKey", keyOnFile, false}, "saved"},
				{nil, "userKey", settingsFormBox{Placeholder: noApp}, stored, "saved"}},
			map[string]string{"apiKey": "", "userKey": "userKey"}},
		{"the user key alone", "fingerprintUserKey=userKey, save",
			[]acoustIDBoxes{{nil, "userKey", settingsFormBox{Placeholder: noApp}, stored, "saved"}},
			map[string]string{"apiKey": "", "userKey": "userKey"}},
		{"the application key alone", "fingerprintApiKey=appKey, save",
			[]acoustIDBoxes{{"appKey", nil, stored, settingsFormBox{Placeholder: noUser}, "saved"}},
			map[string]string{"apiKey": "appKey", "userKey": ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _, cfgPath := newTestServer(t)
			did := acoustIDSaves(t, srv, tc.steps)
			if len(did) != len(tc.want) {
				t.Fatalf("the form made %d saves, want %d", len(did), len(tc.want))
			}
			for i, want := range tc.want {
				if did[i] != want {
					t.Errorf("save %d:\n%+v, want\n%+v", i+1, did[i], want)
				}
			}
			if held := acoustIDKeysHeld(t, srv, cfgPath); held["apiKey"] != tc.held["apiKey"] || held["userKey"] != tc.held["userKey"] {
				t.Errorf("the bridge holds %v, want %v", held, tc.held)
			}
		})
	}
}

// TestTheSettingsFormLeavesOutTheAcoustIDKeyTheControlPlaneOwns runs the
// shipped form over a bridge that has given one key to its control plane: the
// page hides that key's box alone and sends nothing of it, so that the save of
// the other is taken. The page here is the run's own stand-in for a browser's.
func TestTheSettingsFormLeavesOutTheAcoustIDKeyTheControlPlaneOwns(t *testing.T) {
	clearAcoustIDVariables(t)
	for i, managed := range acoustIDKeys {
		t.Run(managed.field, func(t *testing.T) {
			srv, _, cfgPath := newTestServer(t)
			storeAcoustIDKeys(t, srv)
			manageSetting(t, srv, managed.field)
			free := acoustIDKeys[1-i]
			did := acoustIDSaves(t, srv, "fingerprintApiKey=typedKey, fingerprintUserKey=typedKey, save")
			sent := map[string]any{"fingerprintApiKey": did[0].app, "fingerprintUserKey": did[0].user}
			hidden := map[string]bool{"fingerprintApiKey": did[0].appSays.Hidden, "fingerprintUserKey": did[0].userSays.Hidden}
			if sent[managed.field] != nil || sent[free.field] != "typedKey" || did[0].how != "saved" {
				t.Errorf("the save sent %v and %s, want the other key alone, and saved", sent, did[0].how)
			}
			if !hidden[managed.field] || hidden[free.field] {
				t.Errorf("the page hides %v, want %s alone", hidden, managed.field)
			}
			if held := acoustIDKeysHeld(t, srv, cfgPath); held[managed.leaf] != managed.stored || held[free.leaf] != "typedKey" {
				t.Errorf("the bridge holds %v", held)
			}
		})
	}
}
