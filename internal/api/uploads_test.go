package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/upload"
)

// uploadRoutes are the routes a bridge that sends music asks, each with what it
// answers a sign-in that may ask it and that names nothing there is.
var uploadRoutes = map[string]int{
	"GET /v1/uploads/capacity":                   http.StatusOK,
	"POST /v1/uploads/check":                     http.StatusBadRequest,
	"POST /v1/uploads/sessions":                  http.StatusBadRequest,
	"GET /v1/uploads/sessions":                   http.StatusOK,
	"GET /v1/uploads/sessions/{sid}":             http.StatusNotFound,
	"DELETE /v1/uploads/sessions/{sid}":          http.StatusNotFound,
	"PUT /v1/uploads/sessions/{sid}/files/{fid}": http.StatusBadRequest,
	"POST /v1/uploads/sessions/{sid}/commit":     http.StatusNotFound,
}

// askAll asks each of them with token and has see look at the answer.
func (b *receivingBridge) askAll(t *testing.T, token string, see func(t *testing.T, route string, r reply)) {
	for route := range uploadRoutes {
		t.Run(route, func(t *testing.T) {
			method, path, _ := strings.Cut(route, " ")
			see(t, route, b.ask(token, method, routeWildcard.ReplaceAllString(path, "none-such"), nil))
		})
	}
}

// sessions are the ids of the sessions a token is told of.
func (b *receivingBridge) sessions(t *testing.T, token string) []string {
	t.Helper()
	ids := []string{}
	for _, sess := range answered[[]uploadSessionDTO](t, b.ask(token, "GET", "/v1/uploads/sessions", nil), http.StatusOK) {
		ids = append(ids, sess.ID)
	}
	return ids
}

// TestOnlyItsOwnSignInOpensAnUploadRoute: whatever this bridge receives, each is
// 401 to no token, an unknown one, a paired device's and one that was taken back.
// Its own is answered, and told 404 while the bridge receives nothing. Who asked
// is not written down.
func TestOnlyItsOwnSignInOpensAnUploadRoute(t *testing.T) {
	b := newReceivingBridge(t)
	revoked, tok, err := b.signIns.Make("library-c", "Barn server")
	if err == nil {
		err = b.signIns.Revoke(tok.ID)
	}
	if err != nil {
		t.Fatal(err)
	}
	written := func() string {
		devices, err := os.ReadFile(filepath.Join(b.dir, "tokens.json"))
		signIns, serr := os.ReadFile(b.signInsFile)
		if err != nil || serr != nil {
			t.Fatal(err, serr)
		}
		return string(devices) + string(signIns)
	}
	before, receiving := written(), b.receiving.Load()
	for _, c := range []struct {
		name string
		set  func()
		own  int // 0 for what the route says itself
	}{
		{"it receives", func() {}, 0},
		{"it is a demo", func() { b.WithDemoMode(true) }, http.StatusNotFound},
		{"the setting is off", func() { b.WithDemoMode(false); b.receiving.Store(nil) }, http.StatusNotFound},
	} {
		c.set()
		for whose, token := range map[string]string{"nobody's": "", "an unknown one": strings.Repeat("0", len(b.sender)),
			"a paired device's": b.device, "one taken back": revoked} {
			t.Run(c.name+"/"+whose, func(t *testing.T) {
				b.askAll(t, token, func(t *testing.T, _ string, r reply) { r.refused(t, http.StatusUnauthorized, "unauthorized") })
			})
		}
		t.Run(c.name+"/its own", func(t *testing.T) {
			b.askAll(t, b.sender, func(t *testing.T, route string, r reply) {
				if c.own != 0 {
					r.refused(t, c.own, "not_found")
				} else if r.err != nil || r.code != uploadRoutes[route] {
					t.Errorf("the bridge answered %v, want %d", r, uploadRoutes[route])
				}
			})
		})
	}
	if written() != before {
		t.Error("a request changed what is written down of the tokens")
	}
	b.receiving.Store(receiving)
	if got := b.ask(b.sender, "GET", "/v1/uploads/capacity", nil); got.code != http.StatusOK {
		t.Errorf("once it receives again the bridge answered %v, want 200", got)
	}
}

// TestSignInsThatCannotBeReadOpenNothing: with their file damaged every token is
// refused with 503, a good one too, and the log says which file it is and why.
func TestSignInsThatCannotBeReadOpenNothing(t *testing.T) {
	b := newReceivingBridge(t)
	if err := os.WriteFile(b.signInsFile, []byte(`{"tokens":`), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := loggingtest.Record(t)
	for whose, token := range map[string]string{"its own": b.sender, "a paired device's": b.device} {
		t.Run(whose, func(t *testing.T) {
			b.askAll(t, token, func(t *testing.T, _ string, r reply) {
				r.refused(t, http.StatusServiceUnavailable, "upload_tokens_unreadable")
			})
		})
	}
	b.ask("", "GET", "/v1/uploads/capacity", nil).refused(t, http.StatusUnauthorized, "unauthorized")
	if lines := rec.Lines("request failed"); len(lines) != 2*len(uploadRoutes) || !strings.Contains(lines[0], b.signInsFile) {
		t.Errorf("the log has %d lines, want one for each request and in each %s: %q", len(lines), b.signInsFile, lines)
	}
}

// TestHealthNamesTheReceiverOnlyWhileItReceives: not before the upload manager is
// handed over, which serve does with the setting on alone, and never in a demo.
func TestHealthNamesTheReceiverOnlyWhileItReceives(t *testing.T) {
	b := newReceivingBridge(t)
	receiving := b.receiving.Load()
	for _, c := range []struct {
		name string
		in   *UploadReceiving
		demo bool
		want bool
	}{
		{"it receives", receiving, false, true},
		{"it is a demo", receiving, true, false},
		{"the setting is off", nil, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			b.WithDemoMode(c.demo)
			b.receiving.Store(c.in)
			health := answered[HealthResponse](t, b.ask("", "GET", "/v1/health", nil), http.StatusOK)
			if got := slices.Contains(health.Features, "cloudCopyReceiverV1"); got != c.want || !slices.IsSorted(health.Features) {
				t.Errorf("health names the receiver: %t, want %t, in order: %v", got, c.want, health.Features)
			}
		})
	}
}

// TestASessionIsNotThereForAnotherToken: whatever another token asks of a session
// is answered as of one that never was, before its commit, while it runs and once
// the session has ended, and whatever else is wrong with the request. So is what
// is asked of one the console made, and each list has its own token's alone.
func TestASessionIsNotThereForAnotherToken(t *testing.T) {
	b := newReceivingBridge(t)
	one := song{"Album/01.flac", "one and only"}
	sess := b.sent(t, one)
	consoles, err := b.mgr.Create([]upload.FileDecl{{Path: "Console/01.flac", Size: int64(len(one.body))}}, upload.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := b.ask(b.stranger, "GET", "/v1/uploads/sessions", nil); got.code != http.StatusOK || strings.TrimSpace(got.body) != "[]" {
		t.Errorf("a token with no session is told of %v, want an empty list", got)
	}
	mine := b.create(b.stranger, song{"Other/01.flac", "x"})
	strangers := answered[uploadSessionDTO](t, mine, http.StatusCreated)

	long := strings.Repeat("x", 1<<16)
	asks := map[string]func(token, sid, fid string) reply{
		"its state": func(token, sid, _ string) reply { return b.status(token, sid) },
		"a chunk of it": func(token, sid, fid string) reply {
			return b.put(token, sid, fid, 0, strings.NewReader(one.body), one.body)
		},
		"a chunk from another offset": func(token, sid, fid string) reply {
			return b.put(token, sid, fid, 5, strings.NewReader("body"), "body")
		},
		"a chunk that is too long": func(token, sid, fid string) reply {
			return b.put(token, sid, fid, 0, strings.NewReader(long), long)
		},
		"a chunk of other bytes": func(token, sid, fid string) reply {
			return b.put(token, sid, fid, 0, strings.NewReader("other"), "bytes")
		},
		"its commit": func(token, sid, _ string) reply { return b.commit(token, sid) },
		"its end":    func(token, sid, _ string) reply { return b.ask(token, "DELETE", "/v1/uploads/sessions/"+sid, nil) },
	}
	// soon ends the test where no answer comes: one that waits for somebody
	// else's commit has said that the session is there.
	soon := func(t *testing.T, ask func() reply) reply {
		t.Helper()
		got := make(chan reply, 1)
		go func() { got <- ask() }()
		select {
		case r := <-got:
			return r
		case <-time.After(30 * time.Second):
			t.Fatal("no answer within 30 s")
			return reply{}
		}
	}
	isNotThere := func(t *testing.T, when, token string, sess uploadSessionDTO) {
		for what, ask := range asks {
			t.Run(when+"/"+what, func(t *testing.T) {
				got := soon(t, func() reply { return ask(token, sess.ID, sess.Files[0].ID) })
				got.refused(t, http.StatusNotFound, "not_found")
				if never := ask(token, noSession, noSession); got.String() != never.String() {
					t.Errorf("it is answered %v, and a session that never was %v", got, never)
				}
			})
		}
	}
	lists := func(t *testing.T, when string, senders ...string) {
		t.Helper()
		if got := b.sessions(t, b.sender); !slices.Equal(got, append([]string{}, senders...)) {
			t.Errorf("%s: its own token is told of %v, want %v", when, got, senders)
		}
		if got := b.sessions(t, b.stranger); !slices.Equal(got, []string{strangers.ID}) {
			t.Errorf("%s: the other is told of %v, want its own %s", when, got, strangers.ID)
		}
		if got, err := b.mgr.List(); err != nil || len(got) != 1 || got[0].ID != consoles.ID {
			t.Errorf("%s: the console is told of %+v (%v), want its own %s", when, got, err, consoles.ID)
		}
	}

	isNotThere(t, "before its commit", b.stranger, sess)
	isNotThere(t, "the console's", b.sender, uploadSessionOf(consoles))
	lists(t, "before its commit", sess.ID)

	begun, end := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(end) })
	b.hold(stepReceipt, sync.OnceFunc(func() { close(begun); <-end }))
	done := make(chan reply, 1)
	go func() { done <- b.commit(b.sender, sess.ID) }()
	t.Cleanup(release)
	select {
	case <-begun:
	case r := <-done:
		t.Fatalf("the commit is answered %v before it kept a receipt", r)
	}
	isNotThere(t, "while it commits", b.stranger, sess)
	soon(t, func() reply { return asks["its end"](b.sender, sess.ID, "") }).refused(t, http.StatusConflict, "commit_in_flight")
	lists(t, "while it commits", sess.ID)
	release()
	if got := statesOf(<-done); got != "stored" {
		t.Fatalf("the commit is answered %s, want stored", got)
	}

	isNotThere(t, "once it has ended", b.stranger, sess)
	lists(t, "once it has ended")
	for what, ask := range asks {
		if what != "its commit" {
			t.Run("its own, once it has ended/"+what, func(t *testing.T) {
				ask(b.sender, sess.ID, sess.Files[0].ID).refused(t, http.StatusNotFound, "not_found")
			})
		}
	}
	if got := statesOf(b.commit(b.sender, sess.ID)); got != "stored" {
		t.Errorf("its own token's commit, asked again, is answered %s, want stored", got)
	}
	if one, two := b.inLibrary("Other/01.flac"), b.inLibrary("Console/01.flac"); one+two != "" {
		t.Errorf("another session's files are in the library: %q, %q", one, two)
	}
}

// TestARequestForFilesIsTakenAsItStandsOrRefused: one that asks for anything but
// files, each with a path and a size, is refused and begins nothing.
func TestARequestForFilesIsTakenAsItStandsOrRefused(t *testing.T) {
	b := newReceivingBridge(t)
	const file = `{"path":"Album/01.flac","size":3}`
	for name, body := range map[string]string{
		"a root":                      `{"files":[` + file + `],"root":"Elsewhere"}`,
		"a root first":                `{"root":"Elsewhere","files":[` + file + `]}`,
		"leave to replace":            `{"files":[` + file + `],"overwrite":true}`,
		"leave to replace one":        `{"files":[{"path":"Album/01.flac","size":3,"overwrite":true}]}`,
		"what one replaces":           `{"files":[{"path":"Album/01.flac","size":3,"replaces":"Album/02.flac"}]}`,
		"the console's pick":          `{"files":[` + file + `],"pick":"` + strings.Repeat("a", 64) + `"}`,
		"a member nobody knows":       `{"files":[{"path":"Album/01.flac","size":3,"colour":"red"}]}`,
		"files twice":                 `{"files":[` + file + `],"files":[` + file + `]}`,
		"something after it":          `{"files":[` + file + `]}{}`,
		"half of it":                  `{"files":[` + file,
		"nothing":                     ``,
		"null":                        `null`,
		"an empty object":             `{}`,
		"a list":                      `[` + file + `]`,
		"no files":                    `{"files":[]}`,
		"null for files":              `{"files":null}`,
		"one file that is no list":    `{"files":` + file + `}`,
		"null for a file":             `{"files":[null]}`,
		"a file with no size":         `{"files":[{"path":"Album/01.flac"}]}`,
		"null for a size":             `{"files":[{"path":"Album/01.flac","size":null}]}`,
		"a size that is text":         `{"files":[{"path":"Album/01.flac","size":"3"}]}`,
		"a size that is no whole one": `{"files":[{"path":"Album/01.flac","size":3.5}]}`,
		"a path that is a number":     `{"files":[{"path":1,"size":3}]}`,
	} {
		for _, route := range []string{"check", "sessions"} {
			t.Run(route+"/"+name, func(t *testing.T) {
				b.ask(b.sender, "POST", "/v1/uploads/"+route, strings.NewReader(body)).refused(t, http.StatusBadRequest, "bad_request")
			})
		}
	}
	if got := b.sessions(t, b.sender); len(got) != 0 {
		t.Errorf("a refused request made the sessions %v", got)
	}
}

// TestARouteThatTakesNoBodyRefusesOne: a commit asked to replace what is there
// says so, and brings nothing in.
func TestARouteThatTakesNoBodyRefusesOne(t *testing.T) {
	b := newReceivingBridge(t)
	one := song{"Album/01.flac", "one and only"}
	of := "/v1/uploads/sessions/" + b.sent(t, one).ID
	for _, c := range [][2]string{{"GET", "/v1/uploads/capacity"}, {"GET", "/v1/uploads/sessions"}, {"GET", of}, {"DELETE", of}, {"POST", of + "/commit"}} {
		t.Run(c[0]+" "+strings.ReplaceAll(c[1], of, "/v1/uploads/sessions/{sid}"), func(t *testing.T) {
			b.ask(b.sender, c[0], c[1], strings.NewReader(`{"overwrite":true}`)).refused(t, http.StatusBadRequest, "bad_request")
		})
	}
	if got := b.inLibrary(one.path); got != "" {
		t.Errorf("a refused commit brought %q into the library", got)
	}
	if got := statesOf(b.ask(b.sender, "POST", of+"/commit", nil)); got != "stored" {
		t.Errorf("the commit after it is answered %s, want stored", got)
	}
}

// TestARequestTakesAsManyFilesAsItSays: a check a thousand, of the longest paths
// in the longest way to write them, and a session as many as the manager says.
// One more, or a longer body, is refused.
func TestARequestTakesAsManyFilesAsItSays(t *testing.T) {
	b := newReceivingBridge(t)
	folders := strings.Repeat(strings.Repeat("&", 200)+"/", 5) // JSON writes each & as six bytes
	longest := make([]song, uploadsMaxAsked+1)
	for i := range longest {
		longest[i].path = fmt.Sprintf("%s%s%04d.flac", folders, strings.Repeat("&", 1024-len(folders)-len("0000.flac")), i)
	}
	got := answered[uploadCheckDTO](t, b.check(b.sender, longest[:uploadsMaxAsked]...), http.StatusOK)
	if len(got.Files) != uploadsMaxAsked {
		t.Fatalf("%d files are answered for, want %d", len(got.Files), uploadsMaxAsked)
	}
	for i, f := range got.Files {
		// Some systems take no path of that length, which is a reason of its own.
		if f.Path != longest[i].path || f.State != upload.StateAbsent && f.State != upload.StateRefused {
			t.Fatalf("file %d is answered %+v, want %s and that it is absent", i, f, longest[i].path)
		}
	}
	b.check(b.sender, longest...).refused(t, http.StatusRequestEntityTooLarge, "too_large")
	b.check(b.sender, song{path: strings.Repeat("x", uploadsMaxBodyBytes)}).refused(t, http.StatusRequestEntityTooLarge, "too_large")

	many := make([]song, uploadsMaxDeclared+1)
	for i := range many {
		many[i].path = fmt.Sprintf("%d.flac", i)
	}
	most := answered[uploadCapacityDTO](t, b.ask(b.sender, "GET", "/v1/uploads/capacity", nil), http.StatusOK).MaxSessionFiles
	for _, n := range []int{most + 1, len(many)} {
		b.create(b.sender, many[:n]...).refused(t, http.StatusRequestEntityTooLarge, "too_large")
	}
	if sess := answered[uploadSessionDTO](t, b.create(b.sender, many[:most]...), http.StatusCreated); len(sess.Files) != most {
		t.Errorf("the session has %d files, want %d", len(sess.Files), most)
	}
}

// TestAChunkThatIsRefusedLeavesTheFileAsItWas: each chunk says where it begins and
// what it is. One that does not, or that is not what it says, changes nothing, and
// the session still says where to go on. A file that is never the one it was declared
// to be holds up no other.
func TestAChunkThatIsRefusedLeavesTheFileAsItWas(t *testing.T) {
	b := newReceivingBridge(t)
	one, two := song{"Album/01.flac", "one and only"}, song{"Album/02.flac", "two"}
	sess := answered[uploadSessionDTO](t, b.ask(b.sender, "POST", "/v1/uploads/sessions", strings.NewReader(fmt.Sprintf(
		`{"files":[{"path":%q,"size":%d},{"path":%q,"size":%d,"digest":%q}]}`,
		one.path, len(one.body), two.path, len(two.body), one.sum()))), http.StatusCreated)
	at := "/v1/uploads/sessions/" + sess.ID + "/files/" + sess.Files[0].ID
	offsets := func(t *testing.T, want ...int64) {
		t.Helper()
		var got []int64
		for _, f := range answered[uploadSessionDTO](t, b.status(b.sender, sess.ID), http.StatusOK).Files {
			got = append(got, f.Offset)
		}
		if !slices.Equal(got, want) {
			t.Errorf("the session goes on at %v, want %v", got, want)
		}
	}
	good := contentDigest(one.body)
	for name, c := range map[string]struct{ query, digest string }{
		"no offset":                   {"", good},
		"an empty offset":             {"?offset=", good},
		"an offset before the file":   {"?offset=-1", good},
		"an offset that is no number": {"?offset=0x0", good},
		"no digest":                   {"?offset=0", ""},
		"a digest of another kind":    {"?offset=0", "md5=:1B2M2Y8AsgTpgAmY7PhCfg==:"},
		"a digest that is no base64":  {"?offset=0", "sha-256=:not base64:"},
		"a digest that is too short":  {"?offset=0", "sha-256=:AAAA:"},
	} {
		t.Run(name, func(t *testing.T) {
			b.ask(b.sender, "PUT", at+c.query, strings.NewReader(one.body), "Content-Digest", c.digest).
				refused(t, http.StatusBadRequest, "bad_request")
			offsets(t, 0, 0)
		})
	}
	chunk := func(file, offset int, body, all string) reply {
		return b.put(b.sender, sess.ID, sess.Files[file].ID, offset, strings.NewReader(body), all)
	}
	chunk(0, 0, "other", "bytes").refused(t, http.StatusBadRequest, "digest_mismatch")
	long := one.body + "!"
	chunk(0, 0, long, long).refused(t, http.StatusRequestEntityTooLarge, "too_large")
	unmeasured := io.MultiReader(strings.NewReader(long)) // for which no Content-Length is sent
	b.put(b.sender, sess.ID, sess.Files[0].ID, 0, unmeasured, long).refused(t, http.StatusBadRequest, "digest_mismatch")
	b.put(b.sender, sess.ID, "none-such", 0, strings.NewReader(one.body), one.body).refused(t, http.StatusNotFound, "not_found")
	chunk(1, 0, two.body, two.body).refused(t, http.StatusBadRequest, "digest_mismatch") // of the file it completes
	offsets(t, 0, 0)

	half := one.body[:5]
	if got := answered[uploadChunkDTO](t, chunk(0, 0, half, half), http.StatusOK); got != (uploadChunkDTO{Offset: 5, Size: int64(len(one.body))}) {
		t.Errorf("the first chunk is answered %+v", got)
	}
	again := chunk(0, 0, half, half)
	again.refused(t, http.StatusConflict, "offset_mismatch")
	if got := answered[uploadOffsetResponse](t, again, http.StatusConflict); got.Offset != 5 {
		t.Errorf("the same chunk again is told that the bridge holds %d bytes, want 5", got.Offset)
	}
	offsets(t, 5, 0)

	answered[uploadChunkDTO](t, chunk(0, 5, one.body[5:], one.body[5:]), http.StatusOK)
	chunk(1, 0, two.body, two.body).refused(t, http.StatusBadRequest, "digest_mismatch") // as often as it is sent
	if got := statesOf(b.commit(b.sender, sess.ID)); got != "stored failed" {
		t.Errorf("a commit of the file that is whole, beside the one that never is, answers %s", got)
	}
}

// TestEachRefusalHasItsAnswer: every error of the upload manager has a status and a
// code. No answer names a path of this host, and of the log's lines the one alone
// that says which library folder reads as not mounted.
func TestEachRefusalHasItsAnswer(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "Music")
	file := filepath.Join(root, "Album", "01.flac")
	const line = "request failed"
	for _, c := range []struct {
		name   string
		err    error
		status int
		code   string
		line   string // the message its line in the log has, "" for none
	}{
		{"the volume is away", &manifest.RootAwayError{Root: root}, 409, "root_not_mounted",
			"music from another bridge is refused: the library's folder reads as not mounted"},
		{"the folder is missing", fmt.Errorf("the %w", manifest.ErrRootNotMounted), 409, "root_not_mounted", ""},
		{"no library folder", upload.ErrUnknownRoot, 404, "not_found", ""},
		{"a library folder in the data folder", fmt.Errorf("%w: %s", fsutil.ErrInDataDir, root), 404, "not_found", ""},
		{"no session", upload.ErrNotFound, 404, "not_found", ""},
		{"another offset", &upload.OffsetMismatch{Actual: 7}, 409, "offset_mismatch", ""},
		{"a full library", &upload.NoSpace{FreeBytes: 1, NeedBytes: 2, ReclaimableBytes: 3}, 507, "insufficient_storage", ""},
		{"a full staging folder", &upload.NoSpace{FreeBytes: 1, NeedBytes: 2, Staging: true}, 507, "insufficient_storage", ""},
		{"room that cannot be told", fmt.Errorf("%w: %w", upload.ErrNoSpace, &fs.PathError{Op: "statfs", Path: root, Err: syscall.EIO}), 503, "space_unknown", line},
		{"too much", upload.ErrTooLarge, 413, "too_large", ""},
		{"no file it takes", upload.ErrInvalidPath, 400, "invalid_request", ""},
		{"other bytes", upload.ErrDigestMismatch, 400, "digest_mismatch", ""},
		{"a commit that runs", upload.ErrCommitRunning, 409, "commit_in_flight", ""},
		{"a staged file that is gone", upload.ErrStagedFileShort, 409, "staging_lost", ""},
		{"storage with no such rename", upload.ErrNoReplace, 409, "no_replace_unsupported", ""},
		{"storage that keeps nothing", upload.ErrNotDurable, 409, "storage_not_durable", ""},
		{"a library it may not write to", fmt.Errorf("%w: %s", upload.ErrLibraryNotWritable, root), 503, "library_read_only", line},
		{"a staging folder it may not write to", fmt.Errorf("%w: %s", upload.ErrStagingNotWritable, root), 503, "library_read_only", line},
		{"a limit it cannot read", upload.ErrStorageUnavailable, 503, "storage_unavailable", ""},
		{"a library it cannot read", upload.ErrLibraryUnreadable, 503, "library_unreadable", ""},
		{"a list it could not write", fmt.Errorf("%w: %s", upload.ErrNotEnded, file), 503, "commit_unfinished", ""},
		{"a file that fails", &fs.PathError{Op: "open", Path: file, Err: syscall.EIO}, 500, "internal", line},
		{"a rename that fails", fmt.Errorf("place: %w", &os.LinkError{Op: "rename", Old: file + ".part", New: file, Err: syscall.EXDEV}), 500, "internal", line},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec, w := loggingtest.Record(t), httptest.NewRecorder()
			writeUploadFailure(w, httptest.NewRequest("GET", "/v1/uploads/capacity", nil), c.err)
			got := reply{code: w.Code, body: w.Body.String()}
			got.refused(t, c.status, c.code)
			if strings.Contains(got.body, dir) {
				t.Errorf("the answer names a path of this host: %s", got.body)
			}
			lines := rec.All()
			if c.line == "" && len(lines) == 0 {
				return
			}
			if len(lines) != 1 || c.line == "" || len(rec.Lines(c.line)) != 1 {
				t.Errorf("the log says %q, want one line %q", lines, c.line)
			}
			if named := rec.Carrying(dir); (len(named) != 0) != (c.status == http.StatusConflict) {
				t.Errorf("the lines that name a path of this host: %q", named)
			}
			for _, which := range []error{upload.ErrLibraryNotWritable, upload.ErrStagingNotWritable} {
				if errors.Is(c.err, which) && len(rec.Carrying(which.Error())) != 1 {
					t.Errorf("no line says which folder it is: want %q", which)
				}
			}
		})
	}
}

// TestALibraryThatIsAwayIsNoAbsentFile: with the volume away, its sessions with it,
// every route says so, and none that a file or a session is not there. Back, the
// session goes on.
func TestALibraryThatIsAwayIsNoAbsentFile(t *testing.T) {
	b := newReceivingBridge(t)
	one := song{"Album/01.flac", "one and only"}
	sess := b.sent(t, one)
	of, volume := "/v1/uploads/sessions/"+sess.ID, filepath.Join(b.dir, "volume")
	asks := map[string]func() reply{
		"how much room there is": func() reply { return b.ask(b.sender, "GET", "/v1/uploads/capacity", nil) },
		"what is there":          func() reply { return b.check(b.sender, one) },
		"a new session":          func() reply { return b.create(b.sender, one) },
		"the sessions":           func() reply { return b.ask(b.sender, "GET", "/v1/uploads/sessions", nil) },
		"a session":              func() reply { return b.status(b.sender, sess.ID) },
		"a chunk":                func() reply { return b.put(b.sender, sess.ID, sess.Files[0].ID, 0, strings.NewReader("x"), "x") },
		"a commit":               func() reply { return b.commit(b.sender, sess.ID) },
		"a session's end":        func() reply { return b.ask(b.sender, "DELETE", of, nil) },
	}
	away := error(&manifest.RootAwayError{Root: b.root})
	b.away.Store(&away)
	if err := os.Rename(b.root, volume); err != nil {
		t.Fatal(err)
	}
	for what, ask := range asks {
		t.Run(what, func(t *testing.T) { ask().refused(t, http.StatusConflict, "root_not_mounted") })
	}
	b.away.Store(nil) // the folder is still missing, and nothing says that it is a volume's
	for _, what := range []string{"how much room there is", "what is there", "a new session"} {
		t.Run("no folder/"+what, func(t *testing.T) { asks[what]().refused(t, http.StatusConflict, "root_not_mounted") })
	}
	if _, err := os.Stat(b.root); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the library's folder was made: %v", err)
	}
	if err := os.Rename(volume, b.root); err != nil {
		t.Fatal(err)
	}
	if got := statesOf(b.commit(b.sender, sess.ID)); got != "stored" {
		t.Errorf("with the volume back the commit is answered %s, want stored", got)
	}
}

// TestANameThisBridgeWouldNotTakeFailsAlone: the others of its request are answered
// and taken. A song has one spelling here, so a name that is not composed is such
// a one. A session of such names alone is refused.
func TestANameThisBridgeWouldNotTakeFailsAlone(t *testing.T) {
	b := newReceivingBridge(t)
	good := song{"Am\xc3\xa9lie/01.flac", "one"}
	bad := []song{{"Ame\xcc\x81lie/01.flac", "one"}, {"../01.flac", "one"}, {"Album/setup.exe", "one"}, {"Album\\01.flac", "one"}}
	all := append([]song{good}, bad...)
	found := answered[uploadCheckDTO](t, b.check(b.sender, all...), http.StatusOK).Files
	sess := answered[uploadSessionDTO](t, b.create(b.sender, all...), http.StatusCreated)
	if len(sess.Files) != 1 || sess.Files[0].Path != good.path || len(sess.Rejected) != len(bad) {
		t.Fatalf("the session takes %+v and rejects %+v", sess.Files, sess.Rejected)
	}
	for i, f := range found {
		if f.Path != all[i].path || (f.State == upload.StateRefused) != (i > 0) || (f.Reason != "") != (i > 0) {
			t.Errorf("%q is answered %+v", all[i].path, f)
		}
		if i > 0 && sess.Rejected[i-1] != (uploadRejectedDTO{f.Path, f.Reason}) {
			t.Errorf("the session says %+v, and a check %+v", sess.Rejected[i-1], f)
		}
	}
	if now := answered[uploadSessionDTO](t, b.status(b.sender, sess.ID), http.StatusOK); now.Rejected != nil {
		t.Errorf("the session says again that it rejects %+v", now.Rejected)
	}
	b.create(b.sender, bad...).refused(t, http.StatusBadRequest, "invalid_request")
}

// TestAnAlbumArrives sends one, a cover and an empty file with it, to a bridge with
// its real index and its real look at the library: asked for before, sent in
// chunks, brought in, and known afterwards, to another sign-in and after a restart
// too. What was there first is never replaced.
func TestAnAlbumArrives(t *testing.T) {
	store, err := manifest.OpenStore(filepath.Join(t.TempDir(), "bridge.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	var b *receivingBridge
	real := []upload.Option{upload.WithReceipts(store), upload.WithRootGuard(func(paths []string) error {
		return manifest.NewScanner([]string{b.root}, store, filepath.Join(b.dir, "art")).WriteGuard(t.Context())(paths)
	})}
	b = newReceivingBridge(t, real...)

	album := []song{{"K\xc3\xbcnstler/Album/01 Song.flac", strings.Repeat("one and only ", 1000)},
		{"K\xc3\xbcnstler/Album/cover.jpg", "a picture"}, {"K\xc3\xbcnstler/Album/01 Song.lrc", ""}}
	if got := statesOf(b.check(b.sender, album...)); got != "absent absent absent" {
		t.Fatalf("a check before anything is sent says %s", got)
	}
	if got := answered[uploadCapacityDTO](t, b.ask(b.sender, "GET", "/v1/uploads/capacity", nil), http.StatusOK); got.AvailableBytes == nil ||
		*got.AvailableBytes <= 0 || got.ChunkBytes != 4<<20 || got.MaxFileBytes != 8<<30 || got.MaxSessionFiles != 2000 {
		t.Errorf("the bridge can take %+v", got)
	}

	fingerprint := strings.Repeat("0f", 64)
	sess := answered[uploadSessionDTO](t, b.ask(b.sender, "POST", "/v1/uploads/sessions", strings.NewReader(fmt.Sprintf(
		`{"files":[{"path":%q,"size":%d,"digest":%q,"modified":1767225600000,"fingerprint":%q},{"path":%q,"size":%d},{"path":%q,"size":0}]}`,
		album[0].path, len(album[0].body), album[0].sum(), fingerprint, album[1].path, len(album[1].body), album[2].path))), http.StatusCreated)
	want := uploadFileDTO{ID: sess.Files[0].ID, Path: album[0].path, Size: int64(len(album[0].body)), Digest: album[0].sum(),
		Modified: 1767225600000, Fingerprint: fingerprint}
	if sess.Files[0] != want || len(sess.Files) != 3 || sess.Files[2].Complete || sess.Rejected != nil {
		t.Fatalf("the session is %+v", sess)
	}
	for i, f := range album[:2] {
		for from := 0; from < len(f.body); from += 5000 {
			chunk := f.body[from:min(from+5000, len(f.body))]
			got := answered[uploadChunkDTO](t, b.put(b.sender, sess.ID, sess.Files[i].ID, from, strings.NewReader(chunk), chunk), http.StatusOK)
			now := answered[uploadSessionDTO](t, b.status(b.sender, sess.ID), http.StatusOK).Files[i]
			if whole := from+len(chunk) == len(f.body); got.Offset != int64(from+len(chunk)) || got.Complete != whole ||
				got != (uploadChunkDTO{now.Offset, now.Size, now.Complete, now.SHA256}) || whole && got.SHA256 != f.sum() {
				t.Fatalf("the chunk of %s from %d is answered %+v, and its session says %+v", f.path, from, got, now)
			}
		}
	}

	committed := b.commit(b.sender, sess.ID)
	said := answered[uploadCommitDTO](t, committed, http.StatusOK).Files
	for i, f := range album {
		if want := (uploadCommittedDTO{uploadAnswerDTO{f.path, upload.StateStored, f.sum(), ""}, int64(len(f.body))}); i >= len(said) || said[i] != want {
			t.Errorf("the commit says %+v, want %+v at %d", said, want, i)
		}
		if info, err := os.Lstat(filepath.Join(b.root, filepath.FromSlash(f.path))); err != nil || !info.Mode().IsRegular() || b.inLibrary(f.path) != f.body {
			t.Errorf("%s is not in the library as it was sent (%v)", f.path, err)
		}
	}
	if got := b.scans.all(); !slices.Equal(got, []string{"Music: K\xc3\xbcnstler/Album"}) {
		t.Errorf("the folders looked at again are %q", got)
	}

	// As after a restart, with nothing kept but the files and the index.
	b.mgr = upload.NewManager(upload.Config{}, func() []string { return []string{b.root} }, real...)
	b.ReceiveUploads(UploadReceiving{Manager: b.mgr, Stopping: t.Context(), Scan: b.scans.ask})
	if got := b.commit(b.sender, sess.ID); got.String() != committed.String() {
		t.Errorf("asked again the commit is answered %v, want %v", got, committed)
	}
	for whose, token := range map[string]string{"it": b.sender, "another": b.stranger} {
		found := answered[uploadCheckDTO](t, b.check(token, album...), http.StatusOK).Files
		for i, f := range album {
			if i >= len(found) || found[i] != (uploadAnswerDTO{f.path, upload.StateStored, f.sum(), ""}) {
				t.Errorf("%s is told %+v, want %s stored", whose, found, f.path)
			}
		}
	}

	other := song{album[1].path, "a painting"}
	if got := statesOf(b.commit(b.sender, b.sent(t, other).ID)); got != upload.StateExists || b.inLibrary(other.path) != album[1].body {
		t.Errorf("another cover at the same path is answered %s, and the library holds %q", got, b.inLibrary(other.path))
	}
}

// TestTheProtocolSaysWhatTheUploadRoutesAnswer holds PROTOCOL.md's section to the
// code: it has every state and every member the routes send or take, and each of
// its examples is a body they do.
func TestTheProtocolSaysWhatTheUploadRoutesAnswer(t *testing.T) {
	raw, err := os.ReadFile("../../PROTOCOL.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, found := strings.Cut(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n### Music from another bridge (additive; `cloudCopyReceiverV1`)\n")
	section, _, ended := strings.Cut(section, "\n### ")
	if !found || !ended {
		t.Fatal("PROTOCOL.md has no such section")
	}
	for _, state := range []string{upload.StateStored, upload.StateReceived, upload.StatePresent, upload.StateAbsent,
		upload.StateConflict, upload.StateRefused, upload.StateExists, upload.StateFailed} {
		if !strings.Contains(section, "\n| `"+state+"`") {
			t.Errorf("the table has no state %s", state)
		}
	}
	type asked[T any] struct {
		Files []T `json:"files"`
	}
	bodies := []any{&uploadCapacityDTO{}, &asked[uploadAskedFile]{}, &uploadCheckDTO{}, &uploadSessionDTO{}, &uploadChunkDTO{}, &uploadCommitDTO{}}
	examples := regexp.MustCompile("(?s)```json\n(.*?)```").FindAllStringSubmatch(section, -1)
	if len(examples) != len(bodies) {
		t.Fatalf("the section has %d examples, want %d", len(examples), len(bodies))
	}
	for i, body := range bodies {
		dec := json.NewDecoder(strings.NewReader(examples[i][1]))
		dec.DisallowUnknownFields()
		if err := dec.Decode(body); err != nil {
			t.Errorf("example %d is no %T: %v", i+1, body, err)
		}
	}
	for _, body := range append(bodies, &uploadDeclaredFile{}) {
		for _, name := range membersOf(reflect.TypeOf(body)) {
			if !strings.Contains(section, `"`+name+`"`) && !strings.Contains(section, "`"+name+"`") {
				t.Errorf("the section does not name %s of %T", name, body)
			}
		}
	}
}

// membersOf are the names JSON gives what is in a type, however deep.
func membersOf(typ reflect.Type) (names []string) {
	switch typ.Kind() {
	case reflect.Pointer, reflect.Slice:
		return membersOf(typ.Elem())
	case reflect.Struct:
		for i := range typ.NumField() {
			if f := typ.Field(i); f.IsExported() || f.Anonymous {
				if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name != "" {
					names = append(names, name)
				}
				names = append(names, membersOf(f.Type)...)
			}
		}
	}
	return names
}
