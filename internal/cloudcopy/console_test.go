package cloudcopy_test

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

	"golang.org/x/crypto/bcrypt"

	"github.com/acoseac/1-bit-bridge/internal/admin"
	"github.com/acoseac/1-bit-bridge/internal/adminauth"
	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
	"github.com/acoseac/1-bit-bridge/internal/config"
	bridgefs "github.com/acoseac/1-bit-bridge/internal/fs"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// The console's routes for the sign-in over HTTP: the whole console before them,
// with its Origin, body and session checks, and the scripted account service
// behind. Those for the plan are in plan_console_test.go and those for the copy in
// copy_console_test.go, but for what all of them refuse alike.

const (
	bridgeName = "Kitchen bridge"
	pageOrigin = "http://127.0.0.1:7789"
)

// routes are the sign-in's four, the plan's four and the copy's six, each with a body
// that it takes.
var routes = []struct{ method, route, body string }{
	{http.MethodGet, "status", ""},
	{http.MethodPost, "stands", ""},
	{http.MethodPost, "sign-in", ""},
	{http.MethodPost, "sign-out", ""},
	{http.MethodGet, "plan", ""},
	{http.MethodGet, "plan/files?plan=any&group=to-send", ""},
	{http.MethodPost, "plan", `{"sources": ["Music"]}`},
	{http.MethodPost, "plan/cancel", `{"plan": "any"}`},
	{http.MethodGet, "copy", ""},
	{http.MethodGet, "copy/files?plan=any&outcome=copied", ""},
	{http.MethodPost, "copy", `{"plan": "any"}`},
	{http.MethodPost, "copy/pause", copyNamed("any", "2000-01-01T00:00:00Z")},
	{http.MethodPost, "copy/resume", copyNamed("any", "2000-01-01T00:00:00Z")},
	{http.MethodPost, "copy/cancel", copyNamed("any", "2000-01-01T00:00:00Z")},
}

// console is a bridge's console on a port of its own.
type console struct {
	t      *testing.T
	url    string
	origin string   // what a press says it comes from
	cookie string   // the session, "" for none
	said   []string // every answer so far, its headers and its body
}

// newConsole is the console of a bridge whose sign-in is job, nil for one whose
// switch is off; change, where given, has the last word on its settings.
func newConsole(t *testing.T, job *cloudcopy.Job, change func(*config.Config, *admin.Deps)) *console {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{
		LibraryRoots:    []string{filepath.Join(dir, "Music")},
		ListenAddress:   "127.0.0.1:7788",
		AdminAddress:    "127.0.0.1:7789",
		DataDir:         filepath.Join(dir, "data"),
		ScanIntervalSec: 3600,
		LibraryName:     bridgeName,
	}
	for _, d := range []string{cfg.LibraryRoots[0], cfg.DataDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	tokens, err := auth.OpenStore(filepath.Join(cfg.DataDir, "tokens.json"))
	if err != nil {
		t.Fatal(err)
	}
	store := cloudcopy.OpenIndex(t, cfg.DataDir)
	deps := admin.Deps{
		CfgPath:      filepath.Join(dir, "bridge.yaml"),
		Auth:         tokens,
		UploadTokens: auth.NewUploadStore(filepath.Join(cfg.DataDir, "upload-tokens.json")),
		Manifest:     store,
		Scanner:      manifest.NewScanner(cfg.LibraryRoots, store, ""),
		Resolver:     bridgefs.New(cfg.LibraryRoots),
		StartedAt:    time.Now(),
		Restart:      func() {},
		CloudCopy:    job,
	}
	if change != nil {
		change(cfg, &deps)
	}
	deps.CfgHolder = config.NewRuntimeConfig(cfg)
	srv, err := admin.New(deps)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &console{t: t, url: ts.URL, origin: pageOrigin}
}

// send sends one request as the console's own page does, and answers the status
// and the headers and the body that came back.
func (c *console) send(method, path, contentType, body string) (int, http.Header, string) {
	c.t.Helper()
	req, err := http.NewRequest(method, c.url+path, strings.NewReader(body))
	if err != nil {
		c.t.Fatal(err)
	}
	if method != http.MethodGet {
		req.Header.Set("Origin", c.origin)
	}
	if body != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if c.cookie != "" {
		req.Header.Set("Cookie", c.cookie)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		c.t.Fatal(err)
	}
	c.said = append(c.said, fmt.Sprintf("%v %s", resp.Header, data))
	return resp.StatusCode, resp.Header, string(data)
}

// says asks for the sign-in's status with a GET, or presses with a POST, and
// requires what asks does.
func (c *console) says(route, body string, status int, word string) map[string]any {
	c.t.Helper()
	method := http.MethodPost
	if route == "status" {
		method = http.MethodGet
	}
	return c.asks(method, route, body, status, word)
}

// asks requires an answer of status that is not to be cached and names word, its
// state or its error.
func (c *console) asks(method, route, body string, status int, word string) map[string]any {
	c.t.Helper()
	code, header, data := c.send(method, "/api/cloud-copy/"+route, "application/json", body)
	var got map[string]any
	if err := json.Unmarshal([]byte(data), &got); err != nil {
		c.t.Fatalf("%s %q answered %d with no JSON object (%v): %s", route, body, code, err, data)
	}
	if code != status || got["state"] != word && got["error"] != word || got["message"] == nil {
		c.t.Fatalf("%s %q answered %d %s, want %d for %q in words", route, body, code, data, status, word)
	}
	if header.Get("Cache-Control") != "no-store" {
		c.t.Errorf("%s: Cache-Control is %q, want no-store", route, header.Get("Cache-Control"))
	}
	return got
}

// saidNothingOf fails the test where one of the console's answers so far, or a
// line of the log, holds one of marks, and where neither says what it should.
func (c *console) saidNothingOf(log *loggingtest.Recorder, marks ...string) {
	c.t.Helper()
	answers := strings.Join(c.said, "\n")
	for _, mark := range marks {
		if strings.Contains(answers, mark) {
			c.t.Errorf("an answer of the console holds %q", mark)
		}
		if lines := log.Carrying(mark); len(lines) > 0 {
			c.t.Errorf("the log holds %q: %q", mark, lines)
		}
	}
	if !strings.Contains(answers, "1-bit Cloud") || len(log.Carrying("1-bit Cloud")) == 0 {
		c.t.Errorf("the control: the search finds nothing that is meant to be there, in the answers %q or in the log %q", c.said, log.All())
	}
}

// tellsNothing is saidNothingOf for what no answer about h may name: a secret, the
// grant's id and every place on the disk, also as JSON spells it, which on Windows is
// otherwise.
func (c *console) tellsNothing(log *loggingtest.Recorder, h *cloudcopy.Home, there *cloud) {
	c.t.Helper()
	marks := []string{cloudcopy.RecordedSecret, there.token, cloudcopy.RecordedGrant, h.Music, h.Dir}
	for _, place := range marks[3:] {
		spelled, err := json.Marshal(place)
		if err != nil {
			c.t.Fatal(err)
		}
		marks = append(marks, strings.Trim(string(spelled), `"`))
	}
	c.saidNothingOf(log, marks...)
}

// TestTheConsoleSignsInAndOut the whole way, by the console's routes alone. The
// one place for a sign-in is taken from the first press on until the service
// has said that a sign-out is done, and no answer and no line of the log names
// a secret or the grant's id.
func TestTheConsoleSignsInAndOut(t *testing.T) {
	log := loggingtest.Record(t)
	r := cloudcopy.NewRig(t)
	r.Start()
	r.Rests()
	c := newConsole(t, r.Job, nil)
	c.says("status", "", http.StatusOK, cloudcopy.StateSignedOut)
	c.says("sign-out", "", http.StatusOK, cloudcopy.StateSignedOut)
	r.Asks()

	asked := r.Script.Hold(cloudcopy.PathAsk, r.Script.Recorded("ask"))
	c.says("sign-in", "", http.StatusAccepted, cloudcopy.StateAsking)
	cloudcopy.Within(t, asked.Here, "the asking")
	c.says("sign-in", "{}", http.StatusConflict, "cloud_copy_taken")
	close(asked.Go)
	r.Waits(5 * time.Second)
	if got := r.Script.Asked(); len(got) != 1 || got[0].Body["name"] != bridgeName {
		t.Errorf("the service was asked %v, want once, for %q", got, bridgeName)
	}
	r.Asks("upload-grants")

	got := c.says("status", "", http.StatusOK, cloudcopy.StateWaiting)
	if got["code"] != cloudcopy.RecordedCode || got["codeExpiresAt"] != "2000-01-01T00:10:00Z" || got["next"] == nil {
		t.Errorf("the code is not shown with its end and what to do: %v", got)
	}
	c.says("sign-in", "", http.StatusConflict, "cloud_copy_taken")

	r.Script.Answer("redeem, approved", "ack")
	r.Pass(5 * time.Second)
	r.Rests()
	r.Asks("redeem", "ack")
	got = c.says("status", "", http.StatusOK, cloudcopy.StateSignedIn)
	if got["libraryName"] != cloudcopy.RecordedLibrary || got["libraryURL"] != cloudcopy.RecordedURL || got["code"] != nil {
		t.Errorf("the library is not shown, or the code still is: %v", got)
	}
	c.says("sign-in", "", http.StatusConflict, "cloud_copy_taken")

	ended := r.Script.Hold(cloudcopy.PathRevoke, r.Script.Recorded("revoke"))
	got = c.says("sign-out", "{}", http.StatusAccepted, cloudcopy.StateEnding)
	if got["libraryURL"] != nil || got["notSaved"] != nil {
		t.Errorf("a sign-out that is on the disk, and whose library is given up: %v", got)
	}
	cloudcopy.Within(t, ended.Here, "the revoke")
	c.says("sign-in", "", http.StatusConflict, "cloud_copy_taken")
	close(ended.Go)
	r.Rests()
	r.Asks("revoke")
	if got = c.says("status", "", http.StatusOK, cloudcopy.StateSignedOut); got["reason"] != "signed-out" {
		t.Errorf("after the sign-out: %v", got)
	}
	r.Script.Answer("ask")
	c.says("sign-in", "", http.StatusAccepted, cloudcopy.StateAsking)
	r.Waits(5 * time.Second)

	c.saidNothingOf(log, cloudcopy.RecordedSecret, cloudcopy.RecordedToken, cloudcopy.RecordedGrant)
}

// TestTheConsoleForgetsASignOutNobodyConfirms: with the service out of reach a
// sign-out stays open and says so, and {"forget": true} is a press of its own
// that gives it up here, with what is left to do in the account.
func TestTheConsoleForgetsASignOutNobodyConfirms(t *testing.T) {
	log := loggingtest.Record(t)
	r := cloudcopy.NewRig(t)
	r.ToActive()
	c := newConsole(t, r.Job, nil)
	c.says("sign-out", `{"forget": true}`, http.StatusConflict, "cloud_copy_not_ending")
	if got := c.says("status", "", http.StatusOK, cloudcopy.StateSignedIn); got["mayForget"] != nil {
		t.Errorf("a sign-in that nobody ends offers to be forgotten: %v", got)
	}

	r.Script.On(cloudcopy.PathRevoke, cloudcopy.Lost)
	c.says("sign-out", `{"forget": false}`, http.StatusAccepted, cloudcopy.StateEnding)
	r.Waits(5 * time.Second)
	got := c.says("status", "", http.StatusOK, cloudcopy.StateEnding)
	if got["reason"] != "unreachable" || !strings.Contains(got["message"].(string), "may still exist in your account") ||
		!strings.Contains(got["next"].(string), "tries again by itself") || got["mayForget"] != true {
		t.Errorf("a sign-out the service has not confirmed: %v", got)
	}
	c.says("sign-in", "", http.StatusConflict, "cloud_copy_taken")

	got = c.says("sign-out", `{"forget": true}`, http.StatusOK, cloudcopy.StateSignedOut)
	if got["reason"] != "forgotten" || !strings.Contains(got["next"].(string), "Remove this bridge in your 1-bit Cloud account") || got["mayForget"] != nil {
		t.Errorf("a sign-out that was forgotten: %v", got)
	}
	r.Rests()
	if f := r.File(); f["forgotten"] != true || f["grantId"] != nil || f["deviceSecret"] != nil {
		t.Errorf("the file does not say so, or holds more: %v", f)
	}
	c.saidNothingOf(log, cloudcopy.RecordedSecret, cloudcopy.RecordedToken, cloudcopy.RecordedGrant)
}

// TestTheConsoleWithTheSwitchOff answers as for its other features that are off.
func TestTheConsoleWithTheSwitchOff(t *testing.T) {
	c := newConsole(t, nil, nil)
	for _, r := range routes {
		c.asks(r.method, r.route, "", http.StatusNotFound, "cloud_copy_disabled")
		c.asks(r.method, r.route, r.body, http.StatusNotFound, "cloud_copy_disabled")
	}
	c.says("sign-out", `{"forget": true}`, http.StatusNotFound, "cloud_copy_disabled")
}

// TestAPageElsewherePressesNothing: a press that another page sent, or one whose
// body is not declared as JSON, is refused before it reaches the sign-in, the plan
// or the copy.
func TestAPageElsewherePressesNothing(t *testing.T) {
	r := cloudcopy.NewRig(t)
	r.ToActive()
	c := newConsole(t, r.Job, nil)
	for _, press := range routes {
		if press.method == http.MethodGet {
			continue
		}
		for _, origin := range []string{"https://evil.example", "http://127.0.0.1:7790", "null"} {
			c.origin = origin
			for _, body := range []string{"", "{}", `{"sources": ["Music"]}`, press.body} {
				c.says(press.route, body, http.StatusForbidden, "cross_origin")
			}
		}
		c.origin = pageOrigin
		if code, _, _ := c.send(http.MethodPost, "/api/cloud-copy/"+press.route, "text/plain", `{"sources": ["Music"]}`); code != http.StatusUnsupportedMediaType {
			t.Errorf("%s with a body that is no JSON: %d, want 415", press.route, code)
		}
	}
	c.says("status", "", http.StatusOK, cloudcopy.StateSignedIn)
	c.asks(http.MethodGet, "plan", "", http.StatusOK, cloudcopy.PlanNone)
	c.asks(http.MethodGet, "copy", "", http.StatusOK, cloudcopy.CopyNone)
	r.Asks()
}

// TestAPressTakesNoOtherBody: none, or one JSON object of the route's own. Any
// other press does nothing, and is answered in one sentence of the console's
// own, never in the reader's words.
func TestAPressTakesNoOtherBody(t *testing.T) {
	r := cloudcopy.NewRig(t)
	r.ToActive()
	c := newConsole(t, r.Job, nil)
	name := copyNamed("any", "2000-01-01T00:00:00Z")
	sentences := map[string]bool{}
	for route, bodies := range map[string][]string{
		"stands":      {`[]`, `{"name":"x"}`, `{}{}`, `{`, ` `},
		"sign-in":     {`[]`, `"x"`, `{"name":"x"}`, `{"forget":true}`, `{}{}`, `{} x`, `{`, ` `},
		"sign-out":    {`[true]`, `true`, `{"forget":"yes"}`, `{"forget":1}`, `{"forget":true,"other":1}`, `{"forget":true}{}`, `{"forget":true`, `{"forget":true}` + strings.Repeat(" ", 1<<20)},
		"copy":        {`[]`, `"any"`, `{"plan":1}`, `{"plan":["any"]}`, `{"id":"any"}`, `{"plan":"any","sources":["Music"]}`, `{"plan":"any"}{}`, `{"plan":"any"`},
		"plan/cancel": {`[]`, `{"plan":1}`, `{"id":"any"}`, `{"plan":"any","startedAt":"2000-01-01T00:00:00Z"}`, `{"plan":"any"}{}`},
		"copy/pause":  {`[]`, `{"plan":"any","startedAt":1}`, `{"planId":"any"}`, name + `{}`},
		"copy/resume": {`{"plan":"any","startedAt":"today"}`, name + ` x`},
		"copy/cancel": {`{"plan":"any","startedAt":""}`, strings.Replace(name, "}", `,"reason":"x"}`, 1)},
	} {
		for _, body := range bodies {
			got := c.says(route, body, http.StatusBadRequest, "bad-json")
			sentences[got["message"].(string)] = true
		}
	}
	if len(sentences) != 1 {
		t.Errorf("the refusals say %v, want one sentence", sentences)
	}
	c.says("status", "", http.StatusOK, cloudcopy.StateSignedIn)
	r.Asks()
}

// TestTheConsoleWantsItsSession where it has a password: without one none of its
// routes answers anything of the sign-in, the plan or the copy, and no press does
// anything. With it the same requests are taken.
func TestTheConsoleWantsItsSession(t *testing.T) {
	const password = "a password of this test"
	adminauth.SetTestHashCost(bcrypt.MinCost)
	t.Cleanup(func() { adminauth.SetTestHashCost(0) })
	r := cloudcopy.NewRig(t)
	r.ToActive()
	c := newConsole(t, r.Job, func(cfg *config.Config, deps *admin.Deps) {
		cfg.Deployment.Mode, cfg.Deployment.AdminTLSTerminatedByProxy = "public", true
		cfg.Autocert.Domain = "bridge.example.com"
		store, err := adminauth.OpenStore(filepath.Join(t.TempDir(), "adminauth.json"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.MintInitial("admin"); err != nil {
			t.Fatal(err)
		}
		if err := store.ResetPassword("admin", password, adminauth.KeepSessions); err != nil {
			t.Fatal(err)
		}
		limiter := adminauth.NewRateLimiter()
		t.Cleanup(limiter.Stop)
		deps.AdminAuth, deps.LoginLimiter = store, limiter
	})
	c.origin = "https://bridge.example.com"
	for _, one := range routes {
		if code, _, data := c.send(one.method, "/api/cloud-copy/"+one.route, "application/json", one.body); code != http.StatusUnauthorized ||
			strings.Contains(data, cloudcopy.RecordedLibrary) || strings.Contains(data, "plan") || strings.Contains(data, "copy") {
			t.Errorf("%s %s with no session: %d %s, want 401 and nothing of the sign-in, the plan or the copy", one.method, one.route, code, data)
		}
	}
	r.Is(cloudcopy.StateSignedIn, "")

	code, header, data := c.send(http.MethodPost, "/login", "application/json", `{"username":"admin","password":"`+password+`"}`)
	if code != http.StatusOK {
		t.Fatalf("the login: %d %s", code, data)
	}
	c.cookie, _, _ = strings.Cut(header.Get("Set-Cookie"), ";")
	c.says("status", "", http.StatusOK, cloudcopy.StateSignedIn)
	c.says("sign-in", "", http.StatusConflict, "cloud_copy_taken")
	c.asks(http.MethodGet, "plan", "", http.StatusOK, cloudcopy.PlanNone)
	c.says("plan", `{"sources": ["no folder of this bridge"]}`, http.StatusNotFound, "not_found")
	c.asks(http.MethodGet, "copy", "", http.StatusOK, cloudcopy.CopyNone)
	c.says("copy", `{"plan": "any"}`, http.StatusConflict, "cloud_copy_no_plan")
	r.Script.Answer("revoke")
	if code, _, data := c.send(http.MethodPost, "/api/cloud-copy/sign-out", "", ""); code != http.StatusOK && code != http.StatusAccepted {
		t.Errorf("the sign-out with a session: %d %s", code, data)
	}
	r.Rests()
	c.says("status", "", http.StatusOK, cloudcopy.StateSignedOut)
	r.Asks("revoke")
}

// TestTheConsoleSaysWhyTheSignInIsOff: a bridge that does not hold the lock of
// its data directory tells its owner, and refuses every press.
func TestTheConsoleSaysWhyTheSignInIsOff(t *testing.T) {
	c := newConsole(t, cloudcopy.WithoutLock(), nil)
	st := c.says("status", "", http.StatusOK, cloudcopy.StateUnavailable)
	for _, r := range routes {
		if r.method == http.MethodGet && !strings.Contains(r.route, "files") {
			if got := c.asks(r.method, r.route, "", http.StatusOK, cloudcopy.StateUnavailable); got["message"] != st["message"] || got["next"] != st["next"] {
				t.Errorf("%s says %v, want what the status says: %v", r.route, got, st)
			}
			continue
		}
		got := c.asks(r.method, r.route, r.body, http.StatusServiceUnavailable, "cloud_copy_unavailable")
		if got["message"] != st["message"].(string)+" "+st["next"].(string) {
			t.Errorf("%s says %q, want what the status says: %v", r.route, got["message"], st)
		}
	}
}
