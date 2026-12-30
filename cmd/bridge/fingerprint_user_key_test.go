package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/acoustid"
	"github.com/acoseac/1-bit-bridge/internal/admin"
	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/config"
	bridgefs "github.com/acoseac/1-bit-bridge/internal/fs"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// The AcoustID user key (backlog B1972): serve's fingerprint sweep and
// `bridge fingerprint` send it beside the application key, and `bridge doctor`
// warns while there is none, since from 1 January 2027 AcoustID refuses a
// lookup without one.

// The two keys the cases here hold, so that a key that turns up where it must
// not is known by its own words.
const (
	sentinelAppKey  = "sentinelAppKey4711"
	sentinelUserKey = "sentinelUserKey0815"
)

// noUserKeyLine is the whole of what a lookup run with no user key says.
const noUserKeyLine = "No AcoustID user key: from 1 January 2027 AcoustID refuses lookups without one. " +
	"Copy yours from https://acoustid.org/api-key and set ACOUSTID_USER_KEY or pass --user-key.\n"

// setAcoustIDVariables sets both keys' variables, "" for one the environment
// does not have.
func setAcoustIDVariables(t *testing.T, app, user string) {
	t.Helper()
	for name, v := range map[string]string{"ACOUSTID_API_KEY": app, "ACOUSTID_USER_KEY": user} {
		t.Setenv(name, v)
		if v == "" {
			os.Unsetenv(name)
		}
	}
}

// requireNeitherKey fails where text, which where names, holds either key.
func requireNeitherKey(t *testing.T, where, text string) {
	t.Helper()
	for _, key := range []string{sentinelAppKey, sentinelUserKey} {
		if strings.Contains(text, key) {
			t.Errorf("%s holds %s:\n%s", where, key, text)
		}
	}
}

// TestServesLookupsTakeBothKeysFromOneReadOfTheSettings: the settings hold
// another pair at every read, so a pair of two reads would show.
func TestServesLookupsTakeBothKeysFromOneReadOfTheSettings(t *testing.T) {
	setAcoustIDVariables(t, "", "")
	reads := 0
	keys := liveAcoustIDKeys(func() *config.Config {
		reads++
		return &config.Config{Fingerprint: config.FingerprintConfig{
			APIKey: fmt.Sprintf("app-%d", reads), UserKey: fmt.Sprintf("user-%d", reads),
		}}
	})
	for lookup := 1; lookup <= 2; lookup++ {
		want := acoustid.Keys{App: fmt.Sprintf("app-%d", lookup), User: fmt.Sprintf("user-%d", lookup)}
		if got := keys(); got != want {
			t.Errorf("lookup %d has %+v, want %+v, both of one read", lookup, got, want)
		}
	}
}

// acoustIDFrom2027 answers as AcoustID does from 1 January 2027: a match for
// the right two keys, and for any others the refusal of the first that is
// wrong or missing.
func acoustIDFrom2027(w http.ResponseWriter, r *http.Request) {
	answer := switchAcoustIDMatch
	switch user := r.Header.Get("Acoustid-User-Key"); {
	case keyOf(r) != sentinelAppKey:
		answer = refusedKeyAnswer
	case user == "":
		answer = userKeyRequiredAnswer
	case user != sentinelUserKey:
		answer = refusedUserKeyAnswer
	}
	if answer != switchAcoustIDMatch {
		w.WriteHeader(http.StatusBadRequest)
	}
	_, _ = io.WriteString(w, answer)
}

// sweptByConsole is what serve makes of the two keys: the fingerprint sweep,
// whose client reads them from the live settings, and the console that saves
// them there, starts a pass and shows what the last one came to.
type sweptByConsole struct {
	*keyedSweep
	console http.Handler
}

// newSweptByConsole runs the sweep over one song and a bridge.yaml that holds
// app and user, and returns once its first pass has ended.
func newSweptByConsole(t *testing.T, answer http.HandlerFunc, app, user string) *sweptByConsole {
	t.Helper()
	setAcoustIDVariables(t, "", "")
	cfgPath, dataDir := lockTestConfig(t, []string{libraryDir(t, "Music")},
		fmt.Sprintf("fingerprint:\n  enabled: true\n  apiKey: %q\n  userKey: %q\n", app, user))
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	holder := config.NewRuntimeConfig(cfg)
	k := newKeyedSweep(t, answer, "a.flac")
	k.sweeper.client = acoustid.NewClient(k.acoustid.srv.URL, "", "ua", k.acoustid.srv.Client(), onSwitches).
		WithLiveKeys(liveAcoustIDKeys(holder.Load))

	tokens, err := auth.OpenStore(filepath.Join(dataDir, "tokens.json"))
	if err != nil {
		t.Fatal(err)
	}
	sweepNow := make(chan struct{}, 1)
	status := &sweepStatus[admin.FingerprintSweepCounts]{}
	console, err := admin.New(admin.Deps{
		CfgHolder: holder, CfgPath: cfgPath, Auth: tokens,
		Manifest: k.store, Scanner: manifest.NewScanner(cfg.LibraryRoots, k.store, ""), Resolver: bridgefs.New(cfg.LibraryRoots),
		StartedAt: time.Now(), Restart: func() {}, UploadTokens: uploadTokensIn(dataDir),
		FingerprintState:        fingerprintStateClosure(alwaysOn, alwaysOn, nil, status),
		TriggerFingerprintSweep: nudgeTriggerClosure(sweepNow),
	})
	if err != nil {
		t.Fatal(err)
	}
	runSwitchSweeper(t, k.sweeper, alwaysOn, alwaysOn, sweepNow, status)
	sweepEnded(t, status)
	return &sweptByConsole{keyedSweep: k, console: console.Handler()}
}

// ask sends the console a request, which it must answer with want, and returns
// the answer, in which neither key may stand.
func (k *sweptByConsole) ask(t *testing.T, method, path, body string, want int) []byte {
	t.Helper()
	req := httptest.NewRequest(method, "http://127.0.0.1:7789"+path, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:50000"
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	k.console.ServeHTTP(rec, req)
	if rec.Code != want {
		t.Fatalf("%s %s answered %d, want %d:\n%s", method, path, rec.Code, want, rec.Body)
	}
	requireNeitherKey(t, "the answer to "+method+" "+path, rec.Body.String())
	return rec.Body.Bytes()
}

// lastPass is what the Jobs page is told of the last pass.
func (k *sweptByConsole) lastPass(t *testing.T) passResult {
	t.Helper()
	var jobs struct {
		Fingerprint struct {
			Last passResult `json:"last"`
		} `json:"fingerprint"`
	}
	if err := json.Unmarshal(k.ask(t, http.MethodGet, "/api/jobs", "", http.StatusOK), &jobs); err != nil {
		t.Fatal(err)
	}
	return jobs.Fingerprint.Last
}

// theSongWasFound is what the Jobs page is told of a pass that found the one
// song.
var theSongWasFound = passResult{Candidates: 1, Resolved: 1, Requeued: 1}

// TestTheNextPassUsesTheKeySavedInTheConsole: a pass whose keys AcoustID
// refuses, or that holds a key no header can carry, stops, keeps nothing for
// the song and says which key it was. Once that key is saved in Settings, the
// next pass of the same process finds the song. No answer and no line of the
// log holds either key.
func TestTheNextPassUsesTheKeySavedInTheConsole(t *testing.T) {
	const (
		saveAppKey  = `{"fingerprintApiKey":"` + sentinelAppKey + `"}`
		saveUserKey = `{"fingerprintUserKey":"` + sentinelUserKey + `"}`
	)
	for _, tc := range []struct {
		name       string
		app, user  string // in bridge.yaml at first
		asked      int    // the lookups of the first pass
		keyRefused string // what that pass says of itself
		reason     string // and logs
		save       string // the right key, as the Settings page sends it
	}{
		{"no user key", sentinelAppKey, "", 1,
			"user_key_required", "a user key is required (code 21)", saveUserKey},
		{"a wrong user key", sentinelAppKey, sentinelUserKey + "-wrong", 1,
			"user_key_invalid", "wrong user key (code 6)", saveUserKey},
		{"a line break in the user key", sentinelAppKey, sentinelUserKey + "\nmore", 0,
			"user_key_invalid", "the user key was not sent", saveUserKey},
		{"a line break in the application key", sentinelAppKey + "\nmore", sentinelUserKey, 0,
			"invalid", "the application key was not sent", saveAppKey},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := loggingtest.Record(t)
			k := newSweptByConsole(t, acoustIDFrom2027, tc.app, tc.user)
			if got, want := k.lastPass(t), (passResult{Candidates: 1, KeyRefused: tc.keyRefused}); got != want {
				t.Errorf("the Jobs page is told %+v of the first pass, want %+v", got, want)
			}
			if n := k.acoustid.count(); n != tc.asked {
				t.Errorf("AcoustID heard %d lookups in the first pass, want %d", n, tc.asked)
			}
			k.wantKept(t, "after the first pass", map[string]string{"a.flac": keptNothing})
			if lines := rec.Failures(); len(lines) != 1 || !strings.Contains(lines[0], keyRefusedLine) || !strings.Contains(lines[0], tc.reason) {
				t.Errorf("the first pass logged, want one line, %q with %q:\n%s", keyRefusedLine, tc.reason, strings.Join(lines, "\n"))
			}

			k.ask(t, http.MethodPatch, "/api/settings", tc.save, http.StatusOK)
			k.ask(t, http.MethodPost, "/api/fingerprint/sweep", "", http.StatusAccepted)
			eventually(t, func() bool { return k.lastPass(t) == theSongWasFound }, "the Jobs page to be told of a pass that found the song")
			k.wantKept(t, "after the next pass", map[string]string{"a.flac": keptMatch})
			if n := k.acoustid.count(); n != tc.asked+1 {
				t.Errorf("AcoustID heard %d lookups in both passes, want %d", n, tc.asked+1)
			}
			for _, page := range []string{"/api/settings", "/settings", "/jobs"} {
				k.ask(t, http.MethodGet, page, "", http.StatusOK)
			}
			if lines := rec.Carrying(sentinelAppKey, sentinelUserKey); len(lines) != 0 {
				t.Errorf("a key reached the log:\n%s", strings.Join(lines, "\n"))
			}
		})
	}
}

// TestAnApplicationKeyAloneFindsTheSongWhereAcoustIDTakesIt: whether a lookup
// needs a user key is AcoustID's to say, so until it asks for one a bridge
// without it finds its songs as before.
func TestAnApplicationKeyAloneFindsTheSongWhereAcoustIDTakesIt(t *testing.T) {
	k := newSweptByConsole(t, func(w http.ResponseWriter, r *http.Request) {
		if _, sent := r.Header["Acoustid-User-Key"]; sent || keyOf(r) != sentinelAppKey {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, refusedKeyAnswer)
			return
		}
		_, _ = io.WriteString(w, switchAcoustIDMatch)
	}, sentinelAppKey, "")
	if got := k.lastPass(t); got != theSongWasFound {
		t.Errorf("the Jobs page is told %+v of the pass, want %+v", got, theSongWasFound)
	}
	k.wantKept(t, "after the pass", map[string]string{"a.flac": keptMatch})
}

// TestBridgeFingerprintSendsBothKeys: each key is its flag's, else its
// variable's, trimmed; a run with no user key says so in one line and looks
// up all the same, and what AcoustID answers reaches the report with neither
// key in it.
func TestBridgeFingerprintSendsBothKeys(t *testing.T) {
	installWarmFpcalcStandIn(t)
	for _, c := range []struct {
		name            string
		appVar, userVar string
		args            []string
		user            string // the user key sent, "" for no header
	}{
		{"the variables, padded", " " + sentinelAppKey + " ", sentinelUserKey + "\n", nil, sentinelUserKey},
		{"the flags over the variables", "another-app", "another-user",
			[]string{"--key", sentinelAppKey + " ", "--user-key", " " + sentinelUserKey}, sentinelUserKey},
		{"flags of blanks alone", sentinelAppKey, sentinelUserKey,
			[]string{"--key", " ", "--user-key", " "}, sentinelUserKey},
		{"no user key", sentinelAppKey, "", nil, ""},
		{"a user key's variable of blanks alone", sentinelAppKey, " \t", nil, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			fingerprintSwitchCase{name: c.name}.setUp(t)
			setAcoustIDVariables(t, c.appVar, c.userVar)
			var got http.Header
			f := newLookupRun(t, func(_ int64, w http.ResponseWriter, r *http.Request) {
				got = r.Header.Clone()
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprintf(w, `{"status":"error","error":{"code":6,"message":"no such keys: %s, %s"}}`,
					r.Header.Get("Acoustid-App-Key"), r.Header.Get("Acoustid-User-Key"))
			})
			args := append([]string{"fingerprint"}, c.args...)
			stdout, stderr, code := runCapture(t, append(args, filepath.Join(f.dir, "lookup-1.flac"))...)
			requireTheProbePassed(t, code, stderr)
			if n := f.asked.Load(); code != 0 || n != 1 {
				t.Fatalf("exit %d after %d lookups, want exit 0 after one; stderr:\n%s", code, n, stderr)
			}
			if h := got.Get("Acoustid-App-Key"); h != sentinelAppKey {
				t.Errorf("Acoustid-App-Key = %q, want %q", h, sentinelAppKey)
			}
			if h, there := got["Acoustid-User-Key"]; there != (c.user != "") || got.Get("Acoustid-User-Key") != c.user {
				t.Errorf("Acoustid-User-Key = %q (there %v), want %q", h, there, c.user)
			}
			want := 0
			if c.user == "" {
				want = 1
			}
			if n := strings.Count(stderr, noUserKeyLine); n != want || strings.Count(stderr, "user key") != want {
				t.Errorf("stderr says %d times that there is no user key, want %d:\n%s", n, want, stderr)
			}
			if !strings.Contains(stdout, "no such keys: ") {
				t.Errorf("the report does not say what AcoustID answered:\n%s", stdout)
			}
			requireNeitherKey(t, "the report", stdout)
			requireNeitherKey(t, "stderr", stderr)
		})
	}
}

// TestBridgeFingerprintSendsNoKeyAHeaderCannotCarry: a key with a line break
// inside, which a variable can hold, is not sent, and the report says which
// key it was without repeating either.
func TestBridgeFingerprintSendsNoKeyAHeaderCannotCarry(t *testing.T) {
	installWarmFpcalcStandIn(t)
	for _, c := range []struct{ name, appVar, userVar, says string }{
		{"the application key", sentinelAppKey + "\nmore", sentinelUserKey, "the application key was not sent"},
		{"the user key", sentinelAppKey, sentinelUserKey + "\nmore", "the user key was not sent"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fingerprintSwitchCase{name: c.name}.setUp(t)
			setAcoustIDVariables(t, c.appVar, c.userVar)
			f := newLookupRun(t, func(_ int64, w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, switchAcoustIDMatch)
			})
			stdout, stderr, code := runCapture(t, "fingerprint", filepath.Join(f.dir, "lookup-1.flac"))
			requireTheProbePassed(t, code, stderr)
			if n := f.asked.Load(); n != 0 {
				t.Errorf("AcoustID heard %d lookups, want none", n)
			}
			if !strings.Contains(stdout, c.says) {
				t.Errorf("the report does not say %q:\n%s", c.says, stdout)
			}
			requireNeitherKey(t, "the report", stdout)
			requireNeitherKey(t, "stderr", stderr)
		})
	}
}

// TestBridgeFingerprintTakesAKeyOfBlanksForNone: an application key of blanks
// alone, given by the flag or the variable, is no key, and the run ends
// before it probes anything; --no-lookup asks for neither key.
func TestBridgeFingerprintTakesAKeyOfBlanksForNone(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
	}{
		{"the variable", nil},
		{"the flag over it", []string{"--key", "  "}},
	} {
		t.Run(c.name, func(t *testing.T) {
			fingerprintSwitchCase{name: c.name}.setUp(t)
			setAcoustIDVariables(t, " \t", "")
			code, stderr := fingerprintCLI(t, append(c.args, "missing.flac")...)
			if code != 1 || !strings.Contains(stderr, "No AcoustID key. Pass --key or set ACOUSTID_API_KEY.") {
				t.Errorf("exit %d, want exit 1 for want of a key; stderr:\n%s", code, stderr)
			}
			if strings.Contains(stderr, fingerprintProbed) {
				t.Errorf("the run went on to its probe without a key:\n%s", stderr)
			}
		})
	}
	t.Run("--no-lookup", func(t *testing.T) {
		fingerprintSwitchCase{name: "no lookup"}.setUp(t)
		setAcoustIDVariables(t, "", "")
		code, stderr := fingerprintCLI(t, "--no-lookup", "missing.flac")
		if code != 1 || !strings.Contains(stderr, fingerprintProbed) {
			t.Errorf("exit %d, want the run to reach its probe; stderr:\n%s", code, stderr)
		}
		if strings.Contains(stderr, "No AcoustID") {
			t.Errorf("a run that looks nothing up asks for a key:\n%s", stderr)
		}
	})
}

// TestBridgeDoctorWarnsOfAMissingAcoustIDUserKey drives the command over a
// config, so what is tested includes where the doctor takes the key from: the
// file or ACOUSTID_USER_KEY. No answer holds either key.
func TestBridgeDoctorWarnsOfAMissingAcoustIDUserKey(t *testing.T) {
	installWarmFpcalcStandIn(t)
	const (
		on       = "fingerprint:\n  enabled: true\n"
		noFpcalc = "no fpcalc"
	)
	for _, c := range []struct {
		name            string
		file            string
		appVar, userVar string
		status          string
		says            []string
	}{
		{"fingerprinting off", "", "", "", "ok", []string{"not enabled (fpcalc not required)"}},
		{noFpcalc, on, sentinelAppKey, "", "fail", []string{"fpcalc not found"}},
		{"no application key", on, "", sentinelUserKey, "fail", []string{"no AcoustID API key"}},
		{"no user key", on, sentinelAppKey, "", "warn", []string{
			"no AcoustID user key", "1 January 2027", "https://acoustid.org/api-key", "ACOUSTID_USER_KEY", "fingerprint.userKey",
		}},
		{"a user key's variable of blanks alone", on, sentinelAppKey, " ", "warn", []string{"no AcoustID user key"}},
		{"both variables", on, sentinelAppKey, sentinelUserKey, "ok", []string{"API key configured"}},
		{"both in the file", on + "  apiKey: " + sentinelAppKey + "\n  userKey: " + sentinelUserKey + "\n", "", "", "ok", []string{"API key configured"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			setAcoustIDVariables(t, c.appVar, c.userVar)
			if c.name == noFpcalc {
				t.Setenv("PATH", t.TempDir())
			}
			dir := t.TempDir()
			lib := filepath.Join(dir, "Music")
			if err := os.MkdirAll(lib, 0o755); err != nil {
				t.Fatal(err)
			}
			cfg := writeServeConfig(t, filepath.Join(dir, "bridge.yaml"), lib, filepath.Join(dir, "data"), "127.0.0.1:0", "127.0.0.1:0")
			appendToFile(t, cfg, c.file)
			status, line := runDoctorJSON(t, cfg, "fingerprint-toolchain")
			if status != c.status {
				t.Errorf("the check's status is %q, want %q: %s", status, c.status, line)
			}
			for _, words := range c.says {
				if !strings.Contains(line, words) {
					t.Errorf("the check does not say %q: %s", words, line)
				}
			}
			stdout, stderr, _ := runCapture(t, "doctor", "--config", cfg)
			requireNeitherKey(t, "the check", line)
			requireNeitherKey(t, "the printed report", stdout+stderr)
		})
	}
}
