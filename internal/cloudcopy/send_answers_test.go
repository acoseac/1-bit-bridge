package cloudcopy_test

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
)

// reach loses the answers it takes to have a run come to a request of this
// kind: a list follows a lost create, and a status a lost chunk.
func (l *line) reach(what string) {
	switch what {
	case "list":
		l.on("create", unanswered)
	case "status":
		l.on("chunk", pass, unanswered)
	}
}

// TestEachRefusalHasItsKind: what no wait of the run's own would change ends it,
// with what kind it is and the wait the library asked for, within the bounds. The
// error names the code and never quotes the library, and the next run finishes.
func TestEachRefusalHasItsKind(t *testing.T) {
	const (
		full  = cloudcopy.KindFull
		never = cloudcopy.KindNotSupported
		odd   = cloudcopy.KindNotUnderstood
	)
	for _, c := range []struct {
		at     string
		status int
		code   string
		after  string // its Retry-After
		kind   cloudcopy.Kind
		wait   time.Duration
	}{
		{"create", 507, "insufficient_storage", "", full, 0},
		{"chunk", 507, "insufficient_storage", "60", full, time.Minute},
		{"commit", 507, "insufficient_storage", "", full, 0},
		{"create", 409, "no_replace_unsupported", "", never, 0},
		{"create", 409, "storage_not_durable", "", never, 0},
		{"create", 404, "not_found", "", never, 0},
		{"list", 404, "not_found", "", never, 0},
		{"create", 400, "bad_request", "", odd, 0},
		{"create", 413, "too_large", "", odd, 0},
		{"chunk", 413, "too_large", "", odd, 0},
		{"chunk", 418, "a_new_word", "", odd, 0},
		{"create", 403, "invalid_request", "", odd, 0}, // it settles files with the status 400 alone
	} {
		t.Run(strings.Join(strings.Fields(fmt.Sprintf("%s %d %s %s", c.at, c.status, c.code, c.after)), " "), func(t *testing.T) {
			_, l, h := pair(t)
			h.write("a.flac", music("a", 2*aChunk+1))
			batch := h.batch("a.flac")
			l.reach(c.at)
			l.on(c.at, code(c.status, c.code, "Retry-After", c.after))
			why, results := h.stops(c.kind, batch)
			want := c.code
			if want == "a_new_word" || want == "invalid_request" {
				want = "an unknown code"
			}
			if why.Wait != c.wait || why.Cause != want || strings.Contains(fmt.Sprintf("%+v %v", *why, why), "in words") {
				t.Errorf("the run ended with %+v, want the cause %q and the wait %s", *why, want, c.wait)
			}
			if outcomes(results) != "unknown" {
				t.Errorf("the outcomes are %s", outcomes(results))
			}
			h.becomes("copied", batch)
		})
	}
}

// TestALibraryThatCannotJustNow is asked the same thing again, for as long as the
// caller waits: after the wait it names, within the bounds, or else after waits
// that grow. The caller is told why each time. No byte is sent twice, no file is
// read again at home, and the session and its record stay the ones they were.
func TestALibraryThatCannotJustNow(t *testing.T) {
	for _, c := range []struct {
		at     string
		status int
		code   string
		after  string // its Retry-After
		waits  string
	}{
		{"create", 429, "rate_limited", "7", "7s 7s"},
		{"list", 429, "rate_limited", "0", "5s 5s"},
		{"status", 429, "rate_limited", "86400", "5m0s 5m0s"},
		{"commit", 429, "rate_limited", "soon", "5s 7.5s"},
		{"create", 503, "storage_unavailable", "60", "1m0s 1m0s"},
		{"commit", 503, "storage_unavailable", "60", "1m0s 1m0s"},
		{"commit", 503, "storage_unavailable", "", "5s 7.5s"},
		{"chunk", 503, "storage_unavailable", "60", "1m0s 1m0s"},
		{"create", 503, "space_unknown", "", "5s 7.5s"},
		{"chunk", 503, "space_unknown", "", "5s 7.5s"},
		{"create", 409, "root_not_mounted", "", "5s 7.5s"},
		{"commit", 409, "root_not_mounted", "", "5s 7.5s"},
		{"create", 503, "library_unreadable", "", "5s 7.5s"},
		{"create", 503, "library_read_only", "", "5s 7.5s"},
		{"status", 503, "upload_tokens_unreadable", "", "5s 7.5s"},
		{"create", 500, "internal", "", "5s 7.5s"},
		{"commit", 500, "internal", "", "5s 7.5s"},
		{"create", 500, "a_new_word", "", "5s 7.5s"},
		{"create", 500, "invalid_request", "", "5s 7.5s"}, // it settles files with the status 400 alone
	} {
		t.Run(strings.Join(strings.Fields(fmt.Sprintf("%s %d %s %s", c.at, c.status, c.code, c.after)), " "), func(t *testing.T) {
			// A run with that request in it and no refusal, for what it asks and how
			// often it reads.
			run := func(tricks ...trick) (asked []string, read, saves int, h *home) {
				_, l, h := pair(t)
				h.write("a.flac", music("a", 2*aChunk+1))
				l.reach(c.at)
				l.on(c.at, tricks...)
				h.at = func(step string) {
					if step == "pause" {
						read++
					}
				}
				h.becomes("copied", h.batch("a.flac"))
				return strings.Fields(l.requests()), read, len(h.saves), h
			}
			want, readOnce, savedOnce, _ := run()
			no := code(c.status, c.code, "Retry-After", c.after)
			got, read, saves, h := run(no, no)
			if len(got) != len(want)+2 || !slices.Equal(slices.Compact(got), slices.Compact(want)) || read != readOnce || saves != savedOnce {
				t.Errorf("the bridge asked %v and stopped %d times to read, with %d saves; without the refusal %v, %d and %d",
					got, read, saves, want, readOnce, savedOnce)
			}
			cause := c.code
			if cause == "a_new_word" || cause == "invalid_request" {
				cause = "an unknown code"
			}
			if why := "not-available " + cause; spelled(h.waits) != c.waits || !slices.Equal(h.whys, []string{why, why}) {
				t.Errorf("the waits were %s for %q, want %s for %q", spelled(h.waits), h.whys, c.waits, why)
			}
		})
	}
}

// TestOnlyTheLibrarysOwnWordSignsOut: a token that the library does not take any
// more ends the run, and nothing is asked with it again. The sign-in itself is
// somebody else's to end.
func TestOnlyTheLibrarysOwnWordSignsOut(t *testing.T) {
	a, l, h := pair(t)
	h.write("a.flac", music("a", 2*aChunk+1))
	batch := h.batch("a.flac")
	l.on("chunk", pass, before(func() { should(t, a.tokens.Revoke(a.owner)) }))
	h.stops(cloudcopy.KindSignedOut, batch)
	l.asks("create a@0 a@1")
	h.stops(cloudcopy.KindSignedOut, batch)
	l.asks("status")
}

// TestAnAnswerOfSomethingInBetween: a proxy's or a portal's answer says nothing
// of the library, a 401 of theirs nothing of the sign-in, and a redirect takes
// the token nowhere. Nor does one that says what the library would, without the
// header that every answer of a bridge has. Each kind of request gets one, and
// the batch arrives all the same.
func TestAnAnswerOfSomethingInBetween(t *testing.T) {
	elsewhere := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("somebody else was asked %s %s, with %d bytes of a token", r.Method, r.URL.Path, len(r.Header.Get("Authorization")))
	}))
	t.Cleanup(elsewhere.Close)
	answers := map[string]trick{
		"401 with nothing":        said(401, ""),
		"401 of a portal's":       said(401, "<html>"),
		"401 with another word":   said(401, `{"error":"login_required"}`),
		"401 with a word alone":   said(401, `"unauthorized"`),
		"403 with the library's":  code(403, "unauthorized"),
		"404 of a proxy's":        said(404, "404 page not found"),
		"502 of a proxy's":        said(502, "<html>"),
		"202, which is never one": said(202, "{}"),
		"202 with the library's":  code(202, "rate_limited"),

		"400 without the header":              nameless(code(400, "invalid_request")),
		"401 without the header":              nameless(code(401, "unauthorized")),
		"404 without the header":              nameless(code(404, "not_found")),
		"409 without the header":              nameless(code(409, "storage_not_durable")),
		"507 without the header":              nameless(code(507, "insufficient_storage")),
		"the right status without the header": nameless(said(0, "")),
	}
	for _, status := range []int{301, 302, 303, 307, 308} {
		answers[fmt.Sprint(status)] = said(status, "", "Location", cloudcopy.Named(elsewhere.URL)+"/v1/uploads/sessions")
	}
	for name, answer := range answers {
		t.Run(name, func(t *testing.T) {
			_, l, h := pair(t)
			h.write("a.flac", music("a", aChunk+1))
			h.write("b.flac", "b")
			batch := h.batch("a.flac", "b.flac")
			// b is in the second create and never sent, so there is a DELETE.
			h.at = nth("save", 2, func() { h.write("b.flac", "another") })
			for _, what := range []string{"create", "list", "status", "chunk", "commit", "delete"} {
				l.on(what, answer)
			}
			for _, want := range []string{"unknown unknown", "unknown unknown", "copied changed"} {
				if _, results := h.stops(cloudcopy.KindNotReached, batch); outcomes(results) != want {
					t.Errorf("after %s the outcomes are %s, want %s", l.requests(), outcomes(results), want)
				}
			}
			h.becomes("copied changed", batch)
			l.asks("create list list create a@0 status status a@0 a@1 commit commit delete delete")
		})
	}
}

// TestTheLibrarysAnswerWithoutItsHeader: whoever passes the library's own answer
// on without the header is not believed either, though the library did what it was
// asked. The run asks for what became of that, and sends no byte again.
func TestTheLibrarysAnswerWithoutItsHeader(t *testing.T) {
	_, l, h := pair(t)
	h.write("a.flac", music("a", aChunk+1))
	h.write("b.flac", "b")
	batch := h.batch("a.flac", "b.flac")
	h.at = nth("save", 2, func() { h.write("b.flac", "another") }) // so that there is a DELETE
	for what := range well {
		l.on(what, nameless(pass))
	}
	for _, want := range []string{"unknown unknown", "unknown unknown", "copied changed"} {
		if _, results := h.stops(cloudcopy.KindNotReached, batch); outcomes(results) != want {
			t.Errorf("after %s the outcomes are %s, want %s", l.requests(), outcomes(results), want)
		}
	}
	h.becomes("copied changed", batch)
	l.asks("create list list a@0 status status a@1 commit commit delete delete")
}

// TestALibraryWithAnotherCertificateIsToldNothing: the connection ends before
// the first request, and the next run finds that there is nothing to take up.
func TestALibraryWithAnotherCertificateIsToldNothing(t *testing.T) {
	_, l, h := pair(t)
	h.write("a.flac", "a")
	batch := h.batch("a.flac")
	good := h.trust
	h.trust = &tls.Config{RootCAs: x509.NewCertPool()}
	if why, _ := h.stops(cloudcopy.KindNotReached, batch); why.Cause != "certificate" {
		t.Errorf("the run ended with %+v", *why)
	}
	l.asks("")
	h.trust = good
	h.becomes("copied", batch)
	l.asks("list create a@0 commit")
}

// TestTheTokenGoesOverHTTPSAlone: an address without TLS, with a number for a
// name, or with more in it than a library's has, is not even connected to.
func TestTheTokenGoesOverHTTPSAlone(t *testing.T) {
	var calls atomic.Int32
	elsewhere := httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("a %s came without TLS, with %d bytes of a token", r.Method, len(r.Header.Get("Authorization")))
	}))
	elsewhere.Config.ConnState = func(_ net.Conn, now http.ConnState) {
		if now == http.StateNew {
			calls.Add(1)
		}
	}
	elsewhere.Start()
	t.Cleanup(elsewhere.Close)
	at := elsewhere.Listener.Addr().String()
	_, l, h := pair(t)
	h.write("a.flac", "a")
	for _, address := range []string{"http://" + at, "HTTP://" + at, "//" + at, at, "https://" + at, "https://ada@" + at, "https://" + at + "?a=b", "https://" + at + "#a", ""} {
		h.library.URL, h.record = address, nil
		if why, _ := h.stops(cloudcopy.KindNotUnderstood, h.batch("a.flac")); why.Cause != "the library's address" {
			t.Errorf("a run to %q ended with %+v", address, *why)
		}
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("there were %d connections", n)
	}
	l.asks("")
}

// TestNothingGoesOutUnderAnotherSignIn changes who is signed in, or where to, at
// every moment at which the engine has its caller's word: while a file is read,
// between two chunks, before each request. Nothing goes out from then on, to
// anybody; the record is not acted on under the other sign-in; and under the
// old one the batch still arrives.
func TestNothingGoesOutUnderAnotherSignIn(t *testing.T) {
	elsewhere := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("another library was asked %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(elsewhere.Close)
	for name, c := range map[string]struct {
		change func(*home)    // with its lock held
		next   cloudcopy.Kind // of a run under the other sign-in, with the record
		first  int            // the first moment: one before the run began is no change
	}{
		"signed out": {func(h *home) { h.out = true }, cloudcopy.KindSignedOut, 1},
		"signed in to another account at the same address": {func(h *home) {
			h.signIn, h.library.Token = "sign-in 2", cloudcopy.NewSecret("the other account's")
		}, cloudcopy.KindOtherRecord, 2},
		"signed in to another library": {func(h *home) { h.library.URL = cloudcopy.Named(elsewhere.URL) }, cloudcopy.KindOtherRecord, 2},
	} {
		t.Run(name, func(t *testing.T) {
			a, l, h := pair(t)
			signIn, library := h.signIn, h.library
			for moment := c.first; ; moment++ {
				batch := []cloudcopy.BatchFile{}
				for _, name := range []string{"a.flac", "b.flac"} {
					name = fmt.Sprintf("%02d/%s", moment, name)
					h.write(name, music(name, aChunk+1))
					batch = append(batch, h.file(name))
				}
				asked, changed, left := "", false, moment
				h.record = nil
				h.at = func(step string) {
					if step != "ask" && step != "pause" {
						return
					}
					if left--; left == 0 {
						h.mu.Lock()
						defer h.mu.Unlock()
						asked, changed = l.requests(), true
						c.change(h)
					}
				}
				results, err := h.send(t.Context(), batch)
				if !changed {
					if err != nil || moment < 12 {
						t.Errorf("a run without a change ended with %v, after %d moments", err, moment-1)
					}
					return
				}
				var why *cloudcopy.SessionError
				if !errors.As(err, &why) || why.Kind != cloudcopy.KindSignedOut || strings.Contains(outcomes(results), "copied") {
					t.Errorf("moment %d: the run ended with %v and %s", moment, err, outcomes(results))
				}
				if got := l.requests(); got != asked {
					t.Errorf("moment %d: the bridge asked %s, and after the change %s", moment, asked, got)
				}
				if moment == 1 && h.record != nil {
					t.Error("a run that began signed out has written a record")
				}
				h.at = func(string) {}
				if h.record != nil {
					h.stops(c.next, batch)
				}
				if got := l.requests(); got != asked {
					t.Errorf("moment %d: under the other sign-in the bridge asked %s", moment, got)
				}
				h.signIn, h.library, h.out = signIn, library, false
				h.becomes("copied copied", batch)
				l.forget()
				if left := a.sessions(); len(left) != 0 {
					t.Errorf("moment %d: %d sessions are left", moment, len(left))
				}
			}
		})
	}
}

// TestAnAnswerThatDoesNotFitIsNotActedOn: every answer is held to what was asked,
// each file once and by its path and size. One that does not fit ends the run,
// nothing is called copied for it, and the next run finishes.
func TestAnAnswerThatDoesNotFitIsNotActedOn(t *testing.T) {
	of := func(key string, v any) trick { return altered(func(in map[string]any) { in[key] = v }) }
	first := func(key string, v any) trick {
		return altered(func(in map[string]any) { files(in)[0][key] = v })
	}
	list := func(change func([]any) []any) trick {
		return altered(func(in map[string]any) { in["files"] = change(in["files"].([]any)) })
	}
	swapped := func(key string) trick {
		return altered(func(in map[string]any) { f := files(in); f[0][key], f[1][key] = f[1][key], f[0][key] })
	}
	another := map[string]any{"path": "c.flac", "size": 1, "id": "c", "state": "stored"}

	// What holds for every answer that has the files, and for those that have a
	// session's.
	everyFile := map[string]trick{
		"no JSON":                      said(0, "<html>"),
		"a number for a name":          first("path", 7),
		"a file is missing":            list(func(f []any) []any { return f[1:] }),
		"a file more":                  list(func(f []any) []any { return append(f, another) }),
		"another file for one":         list(func(f []any) []any { return append(f[1:], another) }),
		"a file twice":                 list(func(f []any) []any { return append(f, f[0]) }),
		"a file twice, for another":    list(func(f []any) []any { return []any{f[0], f[0]} }),
		"two sizes swapped":            swapped("size"),
		"a file that is a byte longer": first("size", 2*aChunk+2),
	}
	aSession := map[string]trick{
		"no id":                       of("id", ""),
		"an id that is a path":        of("id", "a/commit"),
		"a file without an id":        first("id", ""),
		"a file's id that is a path":  first("id", ".."),
		"two files with one id":       altered(func(in map[string]any) { f := files(in); f[0]["id"] = f[1]["id"] }),
		"an offset beyond the size":   first("offset", 2*aChunk+2),
		"an offset below 0":           first("offset", -1),
		"an offset that is no number": first("offset", "0"),
	}
	maps.Copy(aSession, everyFile)
	answers := map[string]map[string]trick{
		"commit": {"another form": said(0, "[]"), "nothing in it": said(0, "null"), "without an end": endless(`{"files":[{"path":"`, "a")},
		"create": {
			"another form": said(0, "[]"), "nothing in it": said(0, "null"), "without an end": endless(`{"files":[{"path":"`, "a"),
			"a refusal of another file":  of("rejected", []any{another}),
			"a file taken and refused":   of("rejected", []any{map[string]any{"path": "a.flac"}}),
			"a refusal without its name": of("rejected", []any{map[string]any{}}),
		},
		"list": {
			"another form": said(0, "{}"), "nothing in it": said(0, "null"), "without an end": endless(`[{"id":"`, "a"),
			"an end of another kind": said(0, "[}"),
		},
		"status": {
			"another form": said(0, "[]"), "nothing in it": said(0, "null"), "without an end": endless(`{"files":[{"path":"`, "a"),
			"another session":           of("id", "another"),
			"two ids swapped":           swapped("id"),
			"an offset that went back":  first("offset", 0),
			"a file that is taken back": first("offset", aChunk-1),
		},
		"chunk": {
			"no JSON": said(0, "<html>"), "another form": said(0, "[]"), "nothing in it": said(0, "{}"),
			"without an end":            endless(`{"id":"`, "a"),
			"another size":              of("size", 3),
			"an offset that went back":  of("offset", 0),
			"an offset beyond the size": of("offset", 2*aChunk+2),
			"an offset below 0":         of("offset", -1),
		},
	}
	maps.Copy(answers["commit"], everyFile)
	for _, what := range []string{"create", "list", "status"} {
		maps.Copy(answers[what], aSession)
	}
	// A session that is found in the list can lack a file: the library refused it
	// in the answer that nobody heard.
	delete(answers["list"], "a file is missing")
	for what, does := range answers {
		for name, answer := range does {
			t.Run(what+", "+name, func(t *testing.T) {
				_, l, h := pair(t)
				h.write("a.flac", music("a", 2*aChunk+1))
				h.write("b.flac", "bbb")
				batch := h.batch("a.flac", "b.flac")
				l.reach(what)
				if what == "chunk" {
					l.on("chunk", pass)
				}
				l.on(what, answer)
				why, results := h.stops(cloudcopy.KindNotUnderstood, batch)
				if outcomes(results) != "unknown unknown" || why.Cause == "" || strings.ContainsAny(why.Cause, "<{") {
					t.Errorf("the run ended with %+v and %s", *why, outcomes(results))
				}
				h.becomes("copied copied", batch)
			})
		}
	}
}

// TestTwoDigestsThatChangedPlaces: a commit's answer that has each file, and
// says of each what the other one is, makes neither copied.
func TestTwoDigestsThatChangedPlaces(t *testing.T) {
	_, l, h := pair(t)
	h.write("a.flac", "a")
	h.write("b.flac", "b")
	l.on("commit", altered(func(in map[string]any) {
		f := files(in)
		f[0]["sha256"], f[1]["sha256"] = f[1]["sha256"], f[0]["sha256"]
	}))
	h.becomes("other other", h.batch("a.flac", "b.flac"))
}

// bare is an answer whose first file has lost its digest.
var bare = altered(func(in map[string]any) { delete(files(in)[0], "sha256") })

// TestStoredWithoutADigestIsNotCopied: "stored" speaks of the bytes whose digest
// it names, so one that names none speaks of no file.
func TestStoredWithoutADigestIsNotCopied(t *testing.T) {
	_, l, h := pair(t)
	h.write("a.flac", "a")
	l.on("commit", bare)
	h.becomes("other", h.batch("a.flac"))
}

// TestTheOrderOfAnAnswerIsItsOwn: the files are found by their paths, wherever
// they stand in it.
func TestTheOrderOfAnAnswerIsItsOwn(t *testing.T) {
	_, l, h := pair(t)
	h.write("a.flac", music("a", 2*aChunk+1))
	h.write("b.flac", "b")
	turned := altered(func(in map[string]any) { f := in["files"].([]any); f[0], f[1] = f[1], f[0] })
	l.reach("list")
	l.on("list", turned)
	l.reach("status")
	l.on("status", turned)
	l.on("commit", turned)
	h.becomes("copied copied", h.batch("a.flac", "b.flac"))
	l.asks("create list a@0 a@1 status a@2 b@0 commit")
}

// TestAFileThatDoesNotMove: three tries at one offset that gain nothing end that
// file, whatever they fail with, and the others go on. As long as each gains
// something, or one of three does, none ends.
func TestAFileThatDoesNotMove(t *testing.T) {
	stuck := said(200, fmt.Sprintf(`{"offset":0,"size":%d,"complete":false}`, 2*aChunk+1))
	broke := code(500, "internal")
	for name, c := range map[string]struct {
		chunks []trick
		want   string
		asks   string
	}{
		"lost on the way":  {[]trick{swallowed, swallowed, swallowed}, "failed copied", "a@0 status a@0 status a@0 status b@0 commit delete"},
		"not taken":        {[]trick{stuck, stuck, stuck}, "failed copied", "a@0 a@0 a@0 b@0 commit delete"},
		"by turns":         {[]trick{stuck, broke, swallowed}, "failed copied", "a@0 a@0 status a@0 status b@0 commit delete"},
		"damaged once":     {[]trick{spoiled, broke, swallowed}, "failed copied", "a@0 a@0 status a@0 status b@0 commit delete"},
		"at a later chunk": {[]trick{pass, broke, broke, broke}, "failed copied", "a@0 a@1 status a@1 status a@1 status b@0 commit delete"},
		"twice, again and again": {[]trick{swallowed, broke, pass, swallowed, broke, pass, broke, swallowed}, "copied copied",
			"a@0 status a@0 status a@0 a@1 status a@1 status a@1 a@2 status a@2 status a@2 b@0 commit"},
		"but its answers alone": {[]trick{unanswered, halved, unanswered, unanswered}, "copied copied", "a@0 status a@1 status a@2 status b@0 status commit"},
	} {
		t.Run(name, func(t *testing.T) {
			_, l, h := pair(t)
			h.write("a.flac", music("a", 2*aChunk+1))
			h.write("b.flac", "b")
			l.on("chunk", c.chunks...)
			results := h.becomes(c.want, h.batch("a.flac", "b.flac"))
			l.asks("create " + c.asks)
			if failed := strings.HasPrefix(c.want, "failed"); failed != strings.Contains(results[0].Reason, "three times") {
				t.Errorf("the reason is %q", results[0].Reason)
			}
			if name == "not taken" && h.moved != 2 { // the other file's, and the commit's
				t.Errorf("the caller was told %d times that something moved", h.moved)
			}
		})
	}
}

// TestALongAnswerIsRead: what the library says of many files with long names is
// far more than one answer of the account service may be, and is read whole.
func TestALongAnswerIsRead(t *testing.T) {
	_, l, h := pair(t)
	var names, want []string
	for i := range 150 {
		// JSON writes each & in six bytes.
		names = append(names, fmt.Sprintf("%[1]s/%[1]s/%03[2]d.flac", strings.Repeat("&", 200), i))
		h.write(names[i], names[i][len(names[i])-8:])
		want = append(want, "copied")
	}
	longest := 0
	measured := func(l *leg) {
		got := l.ask()
		longest = max(longest, len(got.body))
		l.give(got, -1)
	}
	l.on("create", measured)
	l.on("commit", measured)
	h.becomes(strings.Join(want, " "), h.batch(names...))
	if longest < 300<<10 {
		t.Errorf("the longest answer had %d bytes, too few to show anything", longest)
	}
}

// TestALongListIsRead: the library lists every session of this token, and this
// bridge's own can stand behind many of a copy's, more than any one session's
// answer may have.
func TestALongListIsRead(t *testing.T) {
	_, l, h := pair(t)
	h.write("a.flac", "a")
	l.reach("list")
	l.on("list", func(l *leg) {
		got := l.ask()
		file := `{"id":"f","path":"` + strings.Repeat("a", 1000) + `.flac","size":1,"offset":1,"fingerprint":"another"},`
		other := `{"id":"other","files":[` + strings.TrimSuffix(strings.Repeat(file, 500), ",") + `]},`
		got.body = append([]byte("["+strings.Repeat(other, 4)), got.body[1:]...)
		l.give(got, -1)
	})
	h.becomes("copied", h.batch("a.flac"))
	l.asks("create list a@0 commit")
}

// TestTheStepsOfARun: the caller is asked before every file that is opened to be
// read or sent, for a pause before every chunk and every part of a digest, and for
// the library before every request, and each save comes before the request that
// rests on it.
func TestTheStepsOfARun(t *testing.T) {
	_, l, h := pair(t)
	h.write("a.flac", music("a", 1<<20+1)) // a digest in two parts, and seventeen chunks
	h.write("b.flac", "b")
	batch := h.batch("a.flac", "b.flac")
	h.at = nth("save", 2, func() { h.write("b.flac", "another") }) // so that there is a DELETE
	then, steps := h.at, []string{}
	h.at = func(step string) {
		then(step)
		if step == "ask" || step == "pause" || step == "next" {
			step = fmt.Sprintf("%s:%d", step, len(strings.Fields(l.requests())))
		}
		steps = append(steps, step)
	}
	h.becomes("copied changed", batch)
	want := []string{"ask:0", "next:0", "pause:0", "pause:0", "next:0", "pause:0", "save", "saved", "ask:0", "save", "saved", "next:1"}
	for sent := 1; sent <= 17; sent++ {
		want = append(want, fmt.Sprintf("pause:%d", sent), fmt.Sprintf("ask:%d", sent))
	}
	want = append(want, "next:18", "save", "saved", "ask:18", "save", "saved", "ask:19")
	if got, want := strings.Join(steps, " "), strings.Join(want, " "); got != want {
		t.Errorf("the steps were\n  %s\nwant\n  %s", got, want)
	}
	if !strings.HasSuffix(l.requests(), "a@16 commit delete") {
		t.Errorf("the bridge asked %s", l.requests())
	}
}
