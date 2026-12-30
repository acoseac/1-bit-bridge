package admin

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

const (
	// devicesLede and noDevicesRow are the Devices page's words of before there
	// was a second kind of token.
	devicesLede = "<p class=\"lede\">\n" +
		"    Each row is a live bearer token — deleting it revokes the paired device\n" +
		"    immediately. <code>Last used</code> updates within ~30s of a request.\n" +
		"  </p>"
	noDevicesRow = "<em>No devices paired yet.</em>"

	addsMusicWords       = "Can add music, nothing else"
	uploadUnreadWords    = "The tokens that can only add music cannot be read"
	uploadUnreadLine     = "admin: the upload tokens could not be read"
	uploadNotSavedLine   = "admin: the upload tokens were not saved"
	unknownUploadTokenID = "up_000000000000"
)

// uploadConsole is a console over an install with one paired device and one
// token that can only add music.
type uploadConsole struct {
	srv    *Server
	h      http.Handler
	dir    string // the data directory, which no answer names
	file   string // the upload tokens' file in it
	device auth.Token
	upload auth.UploadToken
	raw    string // the upload token itself, which no answer and no log line carries
}

func newUploadConsole(t *testing.T) uploadConsole {
	t.Helper()
	srv, cfg, _ := newTestServer(t)
	_, device, err := srv.deps.Auth.Mint("Kitchen iPhone")
	if err != nil {
		t.Fatal(err)
	}
	raw, upload, err := srv.deps.UploadTokens.Make("library-a", "Attic server")
	if err != nil {
		t.Fatal(err)
	}
	return uploadConsole{srv: srv, h: srv.Handler(), dir: cfg.DataDir,
		file: filepath.Join(cfg.DataDir, "upload-tokens.json"), device: device, upload: upload, raw: raw}
}

// devicesPage is the Devices page as h renders it now.
func devicesPage(t *testing.T, h http.Handler) string {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, loopbackReq(http.MethodGet, "/devices", ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("the Devices page answered %d: %s", rec.Code, rec.Body)
	}
	// A Windows checkout gives the template's lines CRLF, which the page keeps.
	return strings.ReplaceAll(rec.Body.String(), "\r\n", "\n")
}

// tokenList is GET /api/tokens, each row as the keys its JSON holds.
func tokenList(t *testing.T, h http.Handler) []map[string]any {
	t.Helper()
	var rows []map[string]any
	if code := doJSON(t, h, http.MethodGet, "/api/tokens", nil, &rows); code != http.StatusOK {
		t.Fatalf("GET /api/tokens answered %d", code)
	}
	if rows == nil {
		t.Fatal("GET /api/tokens answered no list")
	}
	return rows
}

// idsOf is each row's id, in the list's order.
func idsOf(rows []map[string]any) []string {
	ids := make([]string, 0, len(rows))
	for _, r := range rows {
		id, _ := r["id"].(string)
		ids = append(ids, id)
	}
	return ids
}

func mustWrite(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// madeLongAgo gives every record of the named token files one time, 60 hours
// before now, and opens the devices' store over what it wrote. The page says how
// long ago a record was made: "2d ago" holds for another 12 hours, so two pages of
// one test say the same, where a record made now is a second older on the second.
func madeLongAgo(t *testing.T, srv *Server, files ...string) {
	t.Helper()
	dir, at := srv.deps.CfgHolder.Load().DataDir, time.Now().Add(-60*time.Hour)
	for _, file := range files {
		path := filepath.Join(dir, file)
		var rows []map[string]any
		if err := json.Unmarshal(mustRead(t, path), &rows); err != nil || len(rows) == 0 {
			t.Fatalf("%s holds %d records (%v): a premise of this test", file, len(rows), err)
		}
		for _, row := range rows {
			row["createdAt"] = at
		}
		data, err := json.Marshal(rows)
		if err != nil {
			t.Fatal(err)
		}
		mustWrite(t, path, data)
	}
	devices, err := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	if err != nil {
		t.Fatal(err)
	}
	srv.deps.Auth = devices
}

// requireNoOtherKind fails where a page speaks of a token that can only add
// music.
func requireNoOtherKind(t *testing.T, when, page string) {
	t.Helper()
	if !strings.Contains(page, devicesLede) {
		t.Errorf("%s: the page's introduction is not what it was", when)
	}
	for _, words := range []string{"add music", "data-upload-only", "cannot be read"} {
		if strings.Contains(page, words) {
			t.Errorf("%s: the page says %q", when, words)
		}
	}
}

// TestTheDevicesPageListsATokenThatCanOnlyAddMusic: its row says what it is and
// offers Revoke alone, a device's row beside it is what it was, and every other
// word of the page holds for both kinds.
func TestTheDevicesPageListsATokenThatCanOnlyAddMusic(t *testing.T) {
	c := newUploadConsole(t)
	madeLongAgo(t, c.srv, "tokens.json", "upload-tokens.json")
	mixed := devicesPage(t, c.h)

	row, ok := rowFor(mixed, c.upload.ID)
	if !ok {
		t.Fatalf("the page has no row for %s", c.upload.ID)
	}
	for _, want := range []string{"Attic server", addsMusicWords, `data-label="Last used">—</td>`, "<em>never</em>", "revoke-token"} {
		if !strings.Contains(row, want) {
			t.Errorf("the row does not say %q: %s", want, row)
		}
	}
	for _, not := range []string{"rotate-token", "set-expiry-token"} {
		if strings.Contains(row, not) {
			t.Errorf("the row offers %s, which such a token does not have", not)
		}
	}
	if strings.Contains(mixed, devicesLede) || !strings.Contains(mixed, "belongs to no device") {
		t.Error("the page's introduction still says that every row is a paired device")
	}
	for _, not := range []string{noDevicesRow, uploadUnreadWords, c.raw} {
		if strings.Contains(mixed, not) {
			t.Errorf("the page says %q", not)
		}
	}

	if err := c.srv.deps.UploadTokens.Revoke(c.upload.ID); err != nil {
		t.Fatal(err)
	}
	alone, _ := rowFor(devicesPage(t, c.h), c.device.ID)
	if !strings.Contains(alone, "2d ago") {
		t.Errorf("the device's row does not say \"2d ago\", a premise of this test: %s", alone)
	}
	if beside, _ := rowFor(mixed, c.device.ID); beside != alone {
		t.Errorf("the device's row changed beside the other kind\nbeside: %s\nalone:  %s", beside, alone)
	}
}

// TestTheDevicesPageWithoutSuchATokenIsWhatItWas compares the page before the
// first one was made with the page after the last one was revoked, which leaves
// a file that holds none.
func TestTheDevicesPageWithoutSuchATokenIsWhatItWas(t *testing.T) {
	srv, _, _ := newTestServer(t)
	h := srv.Handler()
	empty := devicesPage(t, h)
	requireNoOtherKind(t, "with no token at all", empty)
	if strings.Count(empty, noDevicesRow) != 1 {
		t.Error("the page does not say once that no device is paired")
	}

	if _, _, err := srv.deps.Auth.Mint("Kitchen iPhone"); err != nil {
		t.Fatal(err)
	}
	madeLongAgo(t, srv, "tokens.json")
	before := devicesPage(t, h)
	requireNoOtherKind(t, "with a device", before)
	if strings.Contains(before, noDevicesRow) {
		t.Error("the page says that no device is paired beside one")
	}
	if !strings.Contains(before, "2d ago") {
		t.Errorf("the device's row does not say \"2d ago\", a premise of this test: %s", before)
	}
	_, tok, err := srv.deps.UploadTokens.Make("library-a", "Attic server")
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.deps.UploadTokens.Revoke(tok.ID); err != nil {
		t.Fatal(err)
	}
	if after := devicesPage(t, h); after != before {
		t.Errorf("the page is not what it was before the first one was made\nbefore: %s\nafter: %s", before, after)
	}
}

// TestATokenThatCanOnlyAddMusicIsNoDevice: with nothing else there the page
// still says that no device is paired, and neither count takes it for one.
func TestATokenThatCanOnlyAddMusicIsNoDevice(t *testing.T) {
	srv, _, _ := newTestServer(t)
	h := srv.Handler()
	_, tok, err := srv.deps.UploadTokens.Make("library-a", "Attic server")
	if err != nil {
		t.Fatal(err)
	}
	page := devicesPage(t, h)
	if strings.Count(page, noDevicesRow) != 1 {
		t.Error("the page no longer says that no device is paired")
	}
	if _, ok := rowFor(page, tok.ID); !ok {
		t.Errorf("the page has no row for %s", tok.ID)
	}

	requireDevices := func(want int) {
		t.Helper()
		var stats struct {
			DeviceCount *int `json:"deviceCount"`
		}
		if code := doJSON(t, h, http.MethodGet, "/api/stats", nil, &stats); code != http.StatusOK || stats.DeviceCount == nil {
			t.Fatalf("GET /api/stats answered %d with no device count", code)
		}
		if *stats.DeviceCount != want {
			t.Errorf("/api/stats counts %d devices, want %d", *stats.DeviceCount, want)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, loopbackReq(http.MethodGet, "/stats", ""))
		if card := `id="device-count">` + string(rune('0'+want)) + `<`; !strings.Contains(rec.Body.String(), card) {
			t.Errorf("the dashboard (%d) does not count %d devices", rec.Code, want)
		}
	}
	requireDevices(0)
	if _, _, err := srv.deps.Auth.Mint("Kitchen iPhone"); err != nil {
		t.Fatal(err)
	}
	requireDevices(1)
}

// TestAFileOfUploadTokensThatCannotBeReadHidesNoDevice: the page says in one
// line that it leaves them out, GET /api/tokens answers the devices alone, each
// answer logs one Error, and a repair shows without a restart.
func TestAFileOfUploadTokensThatCannotBeReadHidesNoDevice(t *testing.T) {
	logs := loggingtest.Record(t)
	c := newUploadConsole(t)
	whole := mustRead(t, c.file)
	mustWrite(t, c.file, []byte("null"))

	page := devicesPage(t, c.h)
	if strings.Count(page, uploadUnreadWords) != 1 {
		t.Error("the page does not say once that these tokens cannot be read")
	}
	if _, ok := rowFor(page, c.device.ID); !ok {
		t.Error("the page lost the device")
	}
	if _, ok := rowFor(page, c.upload.ID); ok {
		t.Error("the page lists a token out of a file it cannot read")
	}
	for _, not := range []string{c.dir, noDevicesRow} {
		if strings.Contains(page, not) {
			t.Errorf("the page says %q", not)
		}
	}
	if n := len(logs.Lines(uploadUnreadLine)); n != 1 {
		t.Errorf("the page logged %d lines, want 1: %q", n, logs.All())
	}
	if got := idsOf(tokenList(t, c.h)); !slices.Equal(got, []string{c.device.ID}) {
		t.Errorf("GET /api/tokens answered %v, want the device alone", got)
	}
	if n := len(logs.Lines(uploadUnreadLine)); n != 2 {
		t.Errorf("the page and the list logged %d lines, want one each: %q", n, logs.All())
	}
	requireTheFaultLogged(t, logs, uploadUnreadLine, c.file)

	mustWrite(t, c.file, whole)
	page = devicesPage(t, c.h)
	if _, ok := rowFor(page, c.upload.ID); !ok || strings.Contains(page, uploadUnreadWords) {
		t.Error("the page does not list the token once its file is whole again")
	}
	if got := idsOf(tokenList(t, c.h)); !slices.Equal(got, []string{c.device.ID, c.upload.ID}) {
		t.Errorf("GET /api/tokens answered %v once the file is whole again", got)
	}
	if n := len(logs.Lines(uploadUnreadLine)); n != 2 {
		t.Errorf("a file that reads is logged as one that does not: %q", logs.All())
	}
	if held := logs.Carrying(c.raw); len(held) != 0 {
		t.Errorf("the log carries the token: %q", held)
	}
}

// TestTheTokenListMarksTheTokensThatCanOnlyAddMusic pins each kind's keys: a
// device's row has none that it did not have.
func TestTheTokenListMarksTheTokensThatCanOnlyAddMusic(t *testing.T) {
	c := newUploadConsole(t)
	rows := tokenList(t, c.h)
	if got := idsOf(rows); !slices.Equal(got, []string{c.device.ID, c.upload.ID}) {
		t.Fatalf("GET /api/tokens answered %v, want the device and then the other", got)
	}
	for i, want := range [][]string{{"createdAt", "id", "name"}, {"createdAt", "id", "name", "uploadOnly"}} {
		if got := slices.Sorted(maps.Keys(rows[i])); !slices.Equal(got, want) {
			t.Errorf("row %d has the keys %v, want %v", i, got, want)
		}
	}
	if rows[1]["uploadOnly"] != true || rows[1]["name"] != "Attic server" {
		t.Errorf("the row is %v", rows[1])
	}
}

// TestTheConsoleRevokesATokenThatCanOnlyAddMusic: the id says which file it is
// in, and the devices' own stays as it is to the byte.
func TestTheConsoleRevokesATokenThatCanOnlyAddMusic(t *testing.T) {
	c := newUploadConsole(t)
	devices := mustRead(t, filepath.Join(c.dir, "tokens.json"))

	if code := doJSON(t, c.h, http.MethodDelete, "/api/tokens/"+c.upload.ID, nil, nil); code != http.StatusNoContent {
		t.Fatalf("the revoke answered %d, want 204", code)
	}
	if _, err := c.srv.deps.UploadTokens.Check(c.raw); err != auth.ErrNotFound {
		t.Errorf("the token's check says %v after its revoke, want %v", err, auth.ErrNotFound)
	}
	if got := idsOf(tokenList(t, c.h)); !slices.Equal(got, []string{c.device.ID}) {
		t.Errorf("GET /api/tokens answered %v after the revoke", got)
	}
	if got := strings.TrimSpace(string(mustRead(t, c.file))); got != "[]" {
		t.Errorf("the file holds %q after its last token was revoked, want an empty list", got)
	}
	for _, id := range []string{c.upload.ID, unknownUploadTokenID} {
		var body saveRefusalBody
		code := doJSON(t, c.h, http.MethodDelete, "/api/tokens/"+id, nil, &body)
		requirePathlessAnswer(t, code, body, http.StatusNotFound, "unknown-token", []string{c.dir}, id)
	}
	if !bytes.Equal(mustRead(t, filepath.Join(c.dir, "tokens.json")), devices) {
		t.Error("the revoke changed the devices' file")
	}
}

// TestARevokeOfAnUploadTokenThatFailsSaysWhy: a failed revoke names its own
// store and no path, says that the token still works only where it does, and
// leaves the file as it was.
func TestARevokeOfAnUploadTokenThatFailsSaysWhy(t *testing.T) {
	const works = "still works"
	for _, tc := range []struct {
		name    string
		arrange func(t *testing.T, c uploadConsole) (undo func())
		works   bool
		says    string
		line    string
	}{
		{"a damaged file", func(t *testing.T, c uploadConsole) func() {
			whole := mustRead(t, c.file)
			mustWrite(t, c.file, append(slices.Clone(whole), "]"...))
			return func() { mustWrite(t, c.file, whole) }
		}, false, "cannot be read", uploadUnreadLine},
		{"a file this user may not read", func(t *testing.T, c uploadConsole) func() {
			skipWhereModesDoNotRefuse(t)
			withoutPermission(t, c.file)
			return func() { mustChmod(t, c.file, 0o600) }
		}, false, "cannot be read", uploadUnreadLine},
		{"a directory this user may not write", func(t *testing.T, c uploadConsole) func() {
			skipWhereModesDoNotRefuse(t)
			mustChmod(t, c.dir, 0o500)
			t.Cleanup(func() { _ = os.Chmod(c.dir, 0o755) })
			return func() { mustChmod(t, c.dir, 0o755) }
		}, true, "give the user the bridge runs as", uploadNotSavedLine},
		{"a lock another program holds", func(t *testing.T, c uploadConsole) func() {
			lock, err := fsutil.OpenLockFile(c.dir, ".upload-tokens.json.lock")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = lock.Close() })
			if err := fsutil.TryLock(lock); err != nil {
				t.Fatal(err)
			}
			return func() { _ = lock.Close() }
		}, true, "try again", uploadNotSavedLine},
		{"no lock to be had", func(t *testing.T, c uploadConsole) func() {
			lock := filepath.Join(c.dir, ".upload-tokens.json.lock")
			if err := os.Remove(lock); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(lock, 0o755); err != nil {
				t.Fatal(err)
			}
			return func() { _ = os.Remove(lock) }
		}, true, "could not save", uploadNotSavedLine},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := loggingtest.Record(t)
			c := newUploadConsole(t)
			whole := mustRead(t, c.file)
			undo := tc.arrange(t, c)

			var body saveRefusalBody
			code := doJSON(t, c.h, http.MethodDelete, "/api/tokens/"+c.upload.ID, nil, &body)
			requirePathlessAnswer(t, code, body, http.StatusInternalServerError, "revoke",
				[]string{c.dir, "tokens.json", c.raw}, "not revoked", "the tokens that can only add music", tc.says)
			if got := strings.Contains(body.Message, works); got != tc.works {
				t.Errorf("the message says that the token %s: %v, want %v: %q", works, got, tc.works, body.Message)
			}
			if n := len(logs.Lines(tc.line)); n != 1 {
				t.Errorf("%d lines %q, want 1: %q", n, tc.line, logs.All())
			}
			if n := len(logs.Lines(tokensNotSavedLine)); n != 0 {
				t.Errorf("the log blames the devices' tokens: %q", logs.All())
			}
			if held := logs.Carrying(c.raw); len(held) != 0 {
				t.Errorf("the log carries the token: %q", held)
			}

			undo()
			if !bytes.Equal(mustRead(t, c.file), whole) {
				t.Error("the revoke that failed changed the file")
			}
			if _, err := c.srv.deps.UploadTokens.Check(c.raw); err != nil {
				t.Errorf("the token does not work after a revoke that failed: %v", err)
			}
		})
	}
}

func mustChmod(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

// TestTheConsoleNeitherRotatesNorExpiresAnUploadToken: such a token is looked
// up before anything else is, a pairing address included, so each answer is
// about the token: it can only be revoked, there is none, or its file cannot be
// read.
func TestTheConsoleNeitherRotatesNorExpiresAnUploadToken(t *testing.T) {
	c := newUploadConsole(t)
	whole := mustRead(t, c.file)

	// The premise: a container whose name no phone can dial has no pairing
	// address, which is all that a device's rotate hears of it.
	containerProbe(t, "0123456789ab", true)
	var refused saveRefusalBody
	if code := doJSON(t, c.h, http.MethodPost, "/api/tokens/"+c.device.ID+"/rotate", nil, &refused); code != http.StatusBadRequest ||
		refused.Error != "pairing-url" {
		t.Fatalf("a device's rotate with no address answered %d %q, so this fixture asks nothing", code, refused.Error)
	}

	asks := []struct {
		name, method, path string
		body               any
	}{
		{"a rotate", http.MethodPost, "/rotate", nil},
		{"a rotate with an address", http.MethodPost, "/rotate", map[string]string{"url": pairingURLForTheTests}},
		{"an expiry", http.MethodPatch, "", map[string]any{"expiresAt": "2030-01-01T00:00:00Z"}},
		{"an expiry that is no time", http.MethodPatch, "", map[string]any{"expiresAt": "tomorrow"}},
		{"an expiry cleared", http.MethodPatch, "", map[string]any{"expiresAt": nil}},
	}
	for _, ask := range asks {
		t.Run(ask.name, func(t *testing.T) {
			var body saveRefusalBody
			code := doJSON(t, c.h, ask.method, "/api/tokens/"+c.upload.ID+ask.path, ask.body, &body)
			requirePathlessAnswer(t, code, body, http.StatusConflict, "revoke-only", []string{c.dir}, "only be revoked")

			body = saveRefusalBody{}
			code = doJSON(t, c.h, ask.method, "/api/tokens/"+unknownUploadTokenID+ask.path, ask.body, &body)
			requirePathlessAnswer(t, code, body, http.StatusNotFound, "unknown-token", []string{c.dir}, unknownUploadTokenID)

			logs := loggingtest.Record(t)
			mustWrite(t, c.file, nil)
			body = saveRefusalBody{}
			code = doJSON(t, c.h, ask.method, "/api/tokens/"+c.upload.ID+ask.path, ask.body, &body)
			mustWrite(t, c.file, whole)
			requirePathlessAnswer(t, code, body, http.StatusInternalServerError, "lookup",
				[]string{c.dir, "tokens.json"}, "the tokens that can only add music", "cannot be read")
			requireTheFaultLogged(t, logs, uploadUnreadLine, c.file)
		})
	}

	// A change of nothing answers the row, as it does for a device.
	var row map[string]any
	if code := doJSON(t, c.h, http.MethodPatch, "/api/tokens/"+c.upload.ID, map[string]any{}, &row); code != http.StatusOK {
		t.Errorf("a PATCH that changes nothing answered %d, want 200", code)
	}
	if row["id"] != c.upload.ID || row["uploadOnly"] != true {
		t.Errorf("a PATCH that changes nothing answered %v, want the token's row", row)
	}
	if !bytes.Equal(mustRead(t, c.file), whole) {
		t.Error("the file changed")
	}
	if _, err := c.srv.deps.UploadTokens.Check(c.raw); err != nil {
		t.Errorf("the token does not work any more: %v", err)
	}
}

// revokeSteps press Revoke on a device's row and on the other kind's, first
// with a no and then with a yes.
const revokeSteps = `
const gone = [];
const rowWith = (dataset, cell) => ({ dataset, querySelector: () => ({ textContent: cell }), remove: () => gone.push(dataset.id) });
const rows = [
  rowWith({ id: "5a1e", name: "Kitchen iPhone" }, "Kitchen iPhone app 2.1"),
  rowWith({ id: "up_5a1e", name: "Attic server", uploadOnly: "" }, "Attic server Can add music, nothing else"),
];
const buttons = rows.map((tr) => el({ closest: () => tr }));
document.querySelectorAll = (sel) => (sel === ".revoke-token" ? buttons : []);
devices();

agrees = false;
for (const b of buttons) b.fire("click");
await settle();
check("the questions", asked, [
  "Revoke Kitchen iPhone app 2.1? It'll disconnect immediately.",
  "Revoke Attic server? This token can add music to the library, and it stops working immediately.",
]);
check("what a no sends", sent, []);

agrees = true;
for (const b of buttons) { b.fire("click"); await answer(204, null); }
check("what a yes sends", sent, ["/api/tokens/5a1e", "/api/tokens/up_5a1e"]);
check("the rows that are gone", gone, ["5a1e", "up_5a1e"]);
`

// TestTheQuestionBeforeARevokeIsTrueOfItsToken runs the shipped Devices page's
// script under node: a token that can only add music disconnects no device.
func TestTheQuestionBeforeARevokeIsTrueOfItsToken(t *testing.T) {
	node := barNode(t)
	script := pairTokenScript(t, readConsoleJS(t, "static/app.js"))
	raw := runScriptUnderNode(t, node, script+revokeSteps+pairTokenEnd, map[string]any{
		"mint": pairResult{RawToken: "raw-of-a-pairing"}, "rotation": pairResult{RawToken: "raw-of-a-rotation"},
	})
	var wrong []string
	if err := json.Unmarshal(raw, &wrong); err != nil {
		t.Fatalf("node answered %s: %v", raw, err)
	}
	for _, line := range wrong {
		t.Error(line)
	}
}
