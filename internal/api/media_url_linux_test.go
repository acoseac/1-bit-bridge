//go:build linux

package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/directmedia/directmediatest"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// POST /v1/media-url asking a fake signer (directmediatest) on its Unix
// socket, as the mint asks on Linux, where the transport reads the peer's
// UID; through Server.Handler() over the direct-media fixture.

// dmBigRel is the fixture's eligible original below the mount.
const dmBigRel = "Artist/Album/01.flac"

// capability is the fake signer's capability URL, which no log line may
// carry.
const capability = "https://media.example/media?t=CAPABILITY-0123456789abcdef"

// checkFailed is the resolver's line for a direct answer a check refused.
const checkFailed = "direct media: the signer's answer failed a check, and nothing of it is relayed"

// shortLinkDir is a directory whose paths stay inside sun_path.
func shortLinkDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "b1004r")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// signerFixture is the fixture with its resolver on and a fake signer
// answering answers in turn, reached through a link inside sun_path, which
// takes this process's UID.
func signerFixture(t *testing.T, answers ...directmediatest.Answer) (*dmFixture, *directmediatest.Signer) {
	t.Helper()
	fake := directmediatest.Start(t, answers...)
	link := filepath.Join(shortLinkDir(t), "s.sock")
	if err := os.Symlink(fake.Path, link); err != nil {
		t.Fatal(err)
	}
	return newDMFixtureWith(t, nil, resolverOn(link, os.Geteuid())), fake
}

// bigStat is the fixture's eligible original's size and mtime.
func (fx *dmFixture) bigStat() (int64, int64) {
	fx.t.Helper()
	fi, err := os.Stat(filepath.Join(fx.r2, filepath.FromSlash(dmBigRel)))
	if err != nil {
		fx.t.Fatal(err)
	}
	return fi.Size(), fi.ModTime().UnixNano()
}

// answerJSON is a 200 of the fake's with members.
func answerJSON(members map[string]any) directmediatest.Answer {
	b, _ := json.Marshal(members)
	return directmediatest.Answer{Status: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: string(b)}
}

// directAnswer is a direct answer that passes every check for a file of
// size, with change applied to its members.
func directAnswer(size int64, change func(m map[string]any)) directmediatest.Answer {
	m := map[string]any{"delivery": "direct", "url": capability, "expiresAt": time.Now().Add(5 * time.Minute).UTC().Format(time.RFC3339),
		"size": size, "objectVersion": "v-17", "etag": `"etag-17"`}
	if change != nil {
		change(m)
	}
	return answerJSON(m)
}

// signerRefusal is an error answer of the fake's: status, its code in the
// header and the envelope, and headers more.
func signerRefusal(status int, code string, more ...string) directmediatest.Answer {
	h := http.Header{"X-Onebit-Error-Code": {code}}
	for i := 0; i+1 < len(more); i += 2 {
		h.Set(more[i], more[i+1])
	}
	return directmediatest.Answer{Status: status, Header: h, Body: `{"error":"` + code + `","message":"from the signer"}`}
}

// TestADirectAnswerIsRelayedAndItsFactCleared: an eligible original is the
// signer's: the bridge sends the path below the mount, no variant and the
// stat of its one resolution, byte for byte, with the request's id, and
// relays a direct answer that passes every check, clearing the publication
// fact of that stat; with no policy taken and with a stale one too, since
// direct delivery does not wait for the bridge's policy.
func TestADirectAnswerIsRelayedAndItsFactCleared(t *testing.T) {
	fx, fake := signerFixture(t)
	size, mtime := fx.bigStat()
	fake.Program(directAnswer(size, nil))
	for _, c := range []struct {
		name string
		set  func(*directmedia.Snapshot)
	}{
		{"a policy current", nil},
		{"no policy taken", func(s *directmedia.Snapshot) { s.Policy = directmedia.PolicyReading{State: directmedia.PolicyNone} }},
		{"a stale policy", func(s *directmedia.Snapshot) { s.Policy.Taken.ValidUntil = s.PolledAt.Add(-time.Second) }},
	} {
		fx.set(c.set)
		fx.learned.RecordPublication(dmBigRel, size, mtime)
		resp, body := fx.resolve(`{"path":"` + dmBig + `","variant":null}`)
		var a mediaURLAnswer
		if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &a) != nil || a.Delivery != "direct" || a.URL != capability ||
			a.Size != size || a.ObjectVersion != "v-17" || a.ETag != `"etag-17"` || a.ExpiresAt == "" {
			t.Errorf("%s: answered %d %s", c.name, resp.StatusCode, body)
		}
		if resp.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: Cache-Control %q", c.name, resp.Header.Get("Cache-Control"))
		}
		if fx.learned.PublicationPending(dmBigRel, size, mtime) {
			t.Errorf("%s: the direct answer left the publication fact of its stat", c.name)
		}
	}
	reqs := fake.Requests()
	if len(reqs) != 3 {
		t.Fatalf("the signer was asked %d times, want 3", len(reqs))
	}
	head, body, _ := bytes.Cut(reqs[0], []byte("\r\n\r\n"))
	want := fmt.Sprintf(`{"path":%q,"variant":null,"stat":{"size":%d,"mtimeNs":%d}}`, dmBigRel, size, mtime)
	if !bytes.HasPrefix(head, []byte("POST /v1/mint HTTP/1.1\r\n")) || string(body) != want ||
		!bytes.Contains(head, []byte("\r\nX-Request-Id: ")) || !bytes.Contains(head, []byte("\r\nContent-Type: application/json")) {
		t.Errorf("the mint was\n%s\nwant the body %s", reqs[0], want)
	}
}

// TestEachCheckOfADirectAnswerRefusesItAlone: §2.6's checks, each broken
// alone, answer 503 media_unavailable with the check named in the log and
// no fact recorded, and the edges each takes are taken.
func TestEachCheckOfADirectAnswerRefusesItAlone(t *testing.T) {
	fx, fake := signerFixture(t)
	size, mtime := fx.bigStat()
	set := func(k string, v any) func(map[string]any) { return func(m map[string]any) { m[k] = v } }
	drop := func(k string) func(map[string]any) { return func(m map[string]any) { delete(m, k) } }
	now := time.Now()
	long := "https://media.example/" + strings.Repeat("a", 8<<10-len("https://media.example/"))
	for _, c := range []struct {
		name   string
		change func(map[string]any)
		check  string // "" for an answer taken
	}{
		{"an http URL", set("url", "http://media.example/x"), "url_scheme"},
		{"another host", set("url", "https://media.example.net/x"), "url_host"},
		{"the host in upper case", set("url", "https://MEDIA.Example/x"), ""},
		{"the Kelvin sign for a k", set("url", "https://media.examplK/x"), "url_bytes"},
		{"port 443", set("url", "https://media.example:443/x"), ""},
		{"another port", set("url", "https://media.example:8443/x"), "url_port"},
		{"an empty port", set("url", "https://media.example:/x"), "url_port"},
		{"user information", set("url", "https://u:p@media.example/x"), "url_userinfo"},
		{"an empty user information", set("url", "https://@media.example/x"), "url_userinfo"},
		{"a fragment", set("url", "https://media.example/x#f"), "url_fragment"},
		{"a bare #", set("url", "https://media.example/x#"), "url_fragment"},
		{"8 KiB", set("url", long), ""},
		{"past 8 KiB", set("url", long+"a"), "url_length"},
		{"a space", set("url", "https://media.example/a b"), "url_bytes"},
		{"an escaped host", set("url", "https://media%2Eexample/x"), "url_host"},
		{"expired", set("expiresAt", now.Add(-time.Second).UTC().Format(time.RFC3339)), "expires_at"},
		{"630 s ahead", set("expiresAt", now.Add(625*time.Second).UTC().Format(time.RFC3339)), ""},
		{"past 630 s ahead", set("expiresAt", now.Add(640*time.Second).UTC().Format(time.RFC3339)), "expires_at"},
		{"a time that is no RFC 3339", set("expiresAt", "tomorrow"), "expires_at"},
		{"another size", set("size", size+1), "size"},
		{"a size as a string", set("size", fmt.Sprint(size)), "body"},
		{"an empty object version", set("objectVersion", ""), "object_version"},
		{"256 bytes of object version", set("objectVersion", strings.Repeat("v", 256)), ""},
		{"257 bytes of object version", set("objectVersion", strings.Repeat("v", 257)), "object_version"},
		{"an object version with a space", set("objectVersion", "v 1"), "object_version"},
		{"a weak entity tag", set("etag", `W/"e"`), "etag"},
		{"an entity tag unquoted", set("etag", "e"), "etag"},
		{"258 bytes of entity tag", set("etag", `"`+strings.Repeat("e", 256)+`"`), ""},
		{"259 bytes of entity tag", set("etag", `"`+strings.Repeat("e", 257)+`"`), "etag"},
		{"no URL", drop("url"), "body"},
		{"no delivery", drop("delivery"), "delivery"},
		{"another delivery", set("delivery", "elsewhere"), "delivery"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := loggingtest.Record(t)
			fake.Program(directAnswer(size, c.change))
			resp, body := fx.resolve(`{"path":"` + dmBig + `"}`)
			if c.check == "" {
				if resp.StatusCode != http.StatusOK {
					t.Errorf("answered %d %s, want the capability", resp.StatusCode, body)
				}
				return
			}
			wantRouteError(t, resp, body, http.StatusServiceUnavailable, "media_unavailable")
			if lines := rec.Lines(checkFailed); len(lines) != 1 || !strings.Contains(lines[0], "check="+c.check) {
				t.Errorf("the log names the check %q as %v", c.check, lines)
			}
			if n := fx.learned.Publications(); n != 0 || fx.learned.PublicationPending(dmBigRel, size, mtime) {
				t.Errorf("%d publication facts recorded", n)
			}
		})
	}
	for name, raw := range map[string]string{
		"a second value":    `{"delivery":"bridge","reason":"publication_pending"} {}`,
		"a repeated member": `{"delivery":"bridge","reason":"publication_pending","reason":"publication_pending"}`,
		"not JSON":          `delivery=direct`,
	} {
		fake.Program(directmediatest.Answer{Status: http.StatusOK, Body: raw})
		resp, body := fx.resolve(`{"path":"` + dmBig + `"}`)
		wantRouteError(t, resp, body, http.StatusServiceUnavailable, "media_unavailable")
		if n := fx.learned.Publications(); n != 0 {
			t.Errorf("%s: %d publication facts recorded", name, n)
		}
	}
}

// TestTheSignersPublicationPendingIsRecordedAndClassifiedAgain: the
// signer's publication_pending is recorded as a fact of the stat sent and
// classified again on it: 503 policy_unavailable where no policy is taken,
// as a byte route answers, and otherwise bridge publication_pending, whose
// fetch is served and counted publication_pending.
func TestTheSignersPublicationPendingIsRecordedAndClassifiedAgain(t *testing.T) {
	fx, fake := signerFixture(t, answerJSON(map[string]any{"delivery": "bridge", "reason": "publication_pending"}))
	size, mtime := fx.bigStat()
	original := `{"path":"` + dmBig + `"}`
	fx.set(func(s *directmedia.Snapshot) { s.Policy = directmedia.PolicyReading{State: directmedia.PolicyNone} })
	resp, body := fx.resolve(original)
	wantRouteError(t, resp, body, http.StatusServiceUnavailable, "policy_unavailable")
	if !fx.learned.PublicationPending(dmBigRel, size, mtime) {
		t.Error("the signer's publication_pending was not recorded")
	}
	fx.set(nil)
	resp, body = fx.resolve(original)
	wantBridge(t, resp, body, "publication_pending")
	metrics := fx.dmMetrics()
	before := metrics()
	if resp, got := fx.do(dmRequest{target: "/v1/download?path=" + dmBig}); resp.StatusCode != http.StatusOK || int64(len(got)) != size {
		t.Errorf("the fetch answered %d with %d bytes", resp.StatusCode, len(got))
	}
	if fx.countsFinal(t) && classBytes(metrics(), directmedia.ClassPublicationPending)-classBytes(before, directmedia.ClassPublicationPending) != uint64(size) {
		t.Error("the fetch was not counted publication_pending")
	}
	if n := len(fake.Requests()); n != 2 {
		t.Errorf("the signer was asked %d times, want 2", n)
	}
}

// TestTheSignersRollbackIsRecordedAndClassifiedAgain: the signer's
// operator_rollback is recorded at its version and classified again: at a
// version the policy taken has reached, the two disagree, 503
// media_unavailable; above it, bridge operator_rollback.
func TestTheSignersRollbackIsRecordedAndClassifiedAgain(t *testing.T) {
	fx, fake := signerFixture(t)
	for _, c := range []struct {
		version int64
		status  int
		code    string
	}{{42, http.StatusServiceUnavailable, "media_unavailable"}, {43, http.StatusOK, "operator_rollback"}} {
		fake.Program(answerJSON(map[string]any{"delivery": "bridge", "reason": "operator_rollback", "policyVersion": c.version}))
		resp, body := fx.resolve(`{"path":"` + dmBig + `"}`)
		if c.status == http.StatusOK {
			wantBridge(t, resp, body, c.code)
		} else {
			wantRouteError(t, resp, body, c.status, c.code)
		}
		if v, ok := fx.learned.Rollback(); !ok || v != c.version {
			t.Errorf("version %d: the rollback fact stands at %d (%v)", c.version, v, ok)
		}
	}
}

// TestABridgeAnswerTheBridgeCannotTakeRecordsNothing: a reason that
// contradicts the request, one it does not know, the bridge's own
// signer_unavailable among them, and a rollback whose version is missing, 0,
// 2^53 or a string, are 503 media_unavailable with no fact.
func TestABridgeAnswerTheBridgeCannotTakeRecordsNothing(t *testing.T) {
	fx, fake := signerFixture(t)
	for _, raw := range []string{
		`{"delivery":"bridge","reason":"not_migrated"}`, `{"delivery":"bridge","reason":"local_variant"}`,
		`{"delivery":"bridge","reason":"verified"}`, `{"delivery":"bridge","reason":"eligible"}`,
		`{"delivery":"bridge","reason":"later"}`, `{"delivery":"bridge"}`, `{"delivery":"bridge","reason":"signer_unavailable"}`,
		`{"delivery":"bridge","reason":"operator_rollback"}`, `{"delivery":"bridge","reason":"operator_rollback","policyVersion":0}`,
		`{"delivery":"bridge","reason":"operator_rollback","policyVersion":9007199254740992}`,
		`{"delivery":"bridge","reason":"operator_rollback","policyVersion":"43"}`,
		`{"delivery":"bridge","reason":"operator_rollback","policyVersion":43.0}`,
	} {
		fake.Program(directmediatest.Answer{Status: http.StatusOK, Body: raw})
		resp, body := fx.resolve(`{"path":"` + dmBig + `"}`)
		wantRouteError(t, resp, body, http.StatusServiceUnavailable, "media_unavailable")
		if _, ok := fx.learned.Rollback(); ok || fx.learned.Publications() != 0 {
			t.Errorf("%s recorded a fact", raw)
		}
	}
}

// TestASecondStatThatMovedIsRecordedAndClassifiedAgain: after a 200 alone,
// direct or bridge, the file is stated again; one that moved discards the
// answer and records its new stat as not published, answered
// publication_pending; an invalid 200 is 503 with no fact though it moved;
// a second stat that fails (the file gone, a directory) is 503 with no
// fact; and a 4xx, a 5xx or an unknown status answers as it stands and
// records no fact, however the file moved, the signer's own 503
// media_unavailable included, after which the file is looked at again.
func TestASecondStatThatMovedIsRecordedAndClassifiedAgain(t *testing.T) {
	fx, fake := signerFixture(t)
	size, _ := fx.bigStat()
	path := filepath.Join(fx.r2, filepath.FromSlash(dmBigRel))
	for i, c := range []struct {
		name   string
		answer directmediatest.Answer
		move   func()
		status int
		code   string // a bridge answer's reason for 200
	}{
		{"a direct answer", directAnswer(size, nil), nil, http.StatusOK, "publication_pending"},
		{"a bridge answer", answerJSON(map[string]any{"delivery": "bridge", "reason": "publication_pending"}), nil, http.StatusOK, "publication_pending"},
		{"an invalid direct answer", directAnswer(size, func(m map[string]any) { m["url"] = "http://media.example/x" }), nil,
			http.StatusServiceUnavailable, "media_unavailable"},
		{"a 403", signerRefusal(http.StatusForbidden, "fair_use_refused"), nil, http.StatusForbidden, "fair_use_refused"},
		{"a 400", signerRefusal(http.StatusBadRequest, "invalid_path"), nil, http.StatusBadRequest, "invalid_path"},
		{"a 429", signerRefusal(http.StatusTooManyRequests, "rate_limited", "Retry-After", "30"), nil, http.StatusTooManyRequests, "rate_limited"},
		{"a 503", signerRefusal(http.StatusServiceUnavailable, "media_unavailable"), nil, http.StatusServiceUnavailable, "media_unavailable"},
		{"an unknown status", signerRefusal(http.StatusTeapot, "teapot"), nil, http.StatusServiceUnavailable, "media_unavailable"},
		{"the file gone", directAnswer(size, nil), func() { _ = os.Remove(path) }, http.StatusServiceUnavailable, "media_unavailable"},
		{"a directory there", directAnswer(size, nil), func() { _ = os.Remove(path); _ = os.Mkdir(path, 0o755) },
			http.StatusServiceUnavailable, "media_unavailable"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_ = os.RemoveAll(path)
			writeGoldenFile(t, path, goldenBytes(dmBigSize, 5))
			fake.Program(c.answer)
			// Each case moves the file to a size of its own, so a fact one
			// records is never one an earlier case recorded.
			grown := int(size) + 7 + i
			fx.srv.afterResolve = func() {
				if c.move != nil {
					c.move()
					return
				}
				writeGoldenFile(t, path, goldenBytes(grown, 5))
			}
			t.Cleanup(func() { fx.srv.afterResolve = nil })
			before := fx.learned.Publications()
			resp, body := fx.resolve(`{"path":"` + dmBig + `"}`)
			if c.status == http.StatusOK {
				wantBridge(t, resp, body, c.code)
			} else {
				wantRouteError(t, resp, body, c.status, c.code)
			}
			recorded := fx.learned.PublicationPending(dmBigRel, int64(grown), goldenModTime.UnixNano())
			if moved := c.status == http.StatusOK; moved != recorded {
				t.Errorf("the moved stat recorded %v, want %v", recorded, moved)
			}
			if c.status != http.StatusOK && fx.learned.Publications() != before {
				t.Errorf("recorded %d facts", fx.learned.Publications()-before)
			}
		})
	}
	_ = os.RemoveAll(path)
	writeGoldenFile(t, path, goldenBytes(dmBigSize, 5))
}

// TestEachSignerAnswerIsItsRoutesCode: §2.7's table, a code taken only
// where the header and the envelope name it alike: 400 invalid_path and
// invalid_variant as they are, 400 bad_request 500 internal, 403
// fair_use_refused as it is, 403 library_held with the library scope as it
// is and without it 503, 429 rate_limited and 503 policy_unavailable as they
// are, and everything else 503 media_unavailable, though /v1/read serves the
// app; but no answer at all and the signer's own 503 media_unavailable are
// bridge signer_unavailable there; none records a fact.
func TestEachSignerAnswerIsItsRoutesCode(t *testing.T) {
	fx, fake := signerFixture(t)
	for _, c := range []struct {
		name   string
		answer directmediatest.Answer
		status int
		code   string
		scope  string
	}{
		{"invalid_path", signerRefusal(400, "invalid_path"), 400, "invalid_path", ""},
		{"invalid_variant", signerRefusal(400, "invalid_variant"), 400, "invalid_variant", ""},
		{"bad_request", signerRefusal(400, "bad_request"), 500, "internal", ""},
		{"fair_use_refused", signerRefusal(403, "fair_use_refused"), 403, "fair_use_refused", ""},
		{"library_held with its scope", signerRefusal(403, "library_held", "X-Onebit-Error-Scope", "library"), 403, "library_held", "library"},
		{"library_held without its scope", signerRefusal(403, "library_held"), 503, "media_unavailable", ""},
		{"policy_unavailable", signerRefusal(503, "policy_unavailable"), 503, "policy_unavailable", ""},
		{"rate_limited", signerRefusal(429, "rate_limited", "Retry-After", "30"), 429, "rate_limited", ""},
		{"media_unavailable", signerRefusal(503, "media_unavailable", "Retry-After", "30"), 200, "signer_unavailable", ""},
		{"media_unavailable at another status", signerRefusal(500, "media_unavailable"), 503, "media_unavailable", ""},
		{"a 503 with a code it does not know", signerRefusal(503, "overloaded"), 503, "media_unavailable", ""},
		{"a 503 whose header alone says media_unavailable", directmediatest.Answer{Status: 503,
			Header: http.Header{"X-Onebit-Error-Code": {"media_unavailable"}}, Body: "down"}, 503, "media_unavailable", ""},
		{"a 503 whose envelope alone says media_unavailable", directmediatest.Answer{Status: 503,
			Body: `{"error":"media_unavailable","message":"x"}`}, 503, "media_unavailable", ""},
		{"forbidden", signerRefusal(403, "forbidden"), 503, "media_unavailable", ""},
		{"a 404 of a signer that does not speak v1", signerRefusal(404, "not_found"), 503, "media_unavailable", ""},
		{"a header and an envelope apart", directmediatest.Answer{Status: 400, Header: http.Header{"X-Onebit-Error-Code": {"invalid_path"}},
			Body: `{"error":"bad_request","message":"x"}`}, 503, "media_unavailable", ""},
		{"an envelope alone", directmediatest.Answer{Status: 403, Body: `{"error":"fair_use_refused","message":"x"}`}, 503, "media_unavailable", ""},
		{"closed unread", directmediatest.Answer{CloseUnread: true}, 200, "signer_unavailable", ""},
		{"no HTTP answer", directmediatest.Answer{Raw: []byte("garbage\r\n\r\n")}, 503, "media_unavailable", ""},
	} {
		fx.rewire(nil) // a resolver that has not met a signer giving no answer
		fake.Program(c.answer)
		resp, body := fx.resolve(`{"path":"` + dmBig + `"}`)
		if c.status == http.StatusOK {
			wantBridge(t, resp, body, c.code)
		} else {
			wantRouteError(t, resp, body, c.status, c.code)
		}
		if got := resp.Header.Get(directmedia.HeaderErrorScope); got != c.scope {
			t.Errorf("%s: X-Onebit-Error-Scope %q, want %q", c.name, got, c.scope)
		}
		if _, ok := fx.learned.Rollback(); ok || fx.learned.Publications() != 0 {
			t.Errorf("%s recorded a fact", c.name)
		}
	}
}

// TestRetryAfterIsHeldToItsBounds: the 503's Retry-After held to 1 to 60 s
// and left out where it is no base-10 integer; the 429's held to 1 to 3600
// s, and a 429 with none, or one that is no base-10 integer, is §2.7's last
// row, 503 media_unavailable with no Retry-After. The app is one below the
// cutoff's version, which /v1/read refuses, so the signer's 503 stands.
func TestRetryAfterIsHeldToItsBounds(t *testing.T) {
	fx, fake := signerFixture(t)
	for _, c := range []struct {
		status          int
		sent, want, got string // got: the route's code
	}{
		{503, "0", "1", "media_unavailable"}, {503, "-5", "1", "media_unavailable"}, {503, "30", "30", "media_unavailable"},
		{503, "60", "60", "media_unavailable"}, {503, "61", "60", "media_unavailable"},
		{503, "99999999999999999999999", "60", "media_unavailable"}, {503, "", "", "media_unavailable"},
		{503, "Wed, 21 Oct 2015 07:28:00 GMT", "", "media_unavailable"}, {503, "1.5", "", "media_unavailable"},
		{503, "+5", "", "media_unavailable"}, {503, "5s", "", "media_unavailable"},
		{429, "0", "1", "rate_limited"}, {429, "-1", "1", "rate_limited"}, {429, "3600", "3600", "rate_limited"},
		{429, "3601", "3600", "rate_limited"}, {429, "99999999999999999999999", "3600", "rate_limited"},
		{429, "", "", "media_unavailable"}, {429, "soon", "", "media_unavailable"},
		{429, "Wed, 21 Oct 2015 07:28:00 GMT", "", "media_unavailable"},
	} {
		code := map[int]string{503: "media_unavailable", 429: "rate_limited"}[c.status]
		a := signerRefusal(c.status, code)
		if c.sent != "" {
			a.Header.Set("Retry-After", c.sent)
		}
		fake.Program(a)
		resp, body := fx.resolveAs("2.3")
		status := map[string]int{"media_unavailable": 503, "rate_limited": 429}[c.got]
		wantRouteError(t, resp, body, status, c.got)
		if got := resp.Header.Get("Retry-After"); got != c.want || (c.want == "") != (len(resp.Header.Values("Retry-After")) == 0) {
			t.Errorf("a %d with Retry-After %q answered Retry-After %q, want %q", c.status, c.sent, got, c.want)
		}
	}
	if fx.learned.Publications() != 0 {
		t.Error("a refusal recorded a fact")
	}
}

// TestTheLibraryHoldRefusesBeforeTheSigner: an eligible original of a held
// library, and under the hosted switch any track but a routed one, is
// refused 403 library_held with the library scope, the signer asked nothing
// and no fact recorded; a routed track is answered non_r2_source.
func TestTheLibraryHoldRefusesBeforeTheSigner(t *testing.T) {
	fx, fake := signerFixture(t, directAnswer(dmBigSize, nil))
	for _, hosted := range []bool{false, true} {
		fx.srv.WithDirectMedia(directmedia.NewGuard(directmedia.GuardConfig{Facts: fx.facts, Polls: fx.facts, Now: fx.facts.Now,
			Learned: fx.learned, Counters: fx.counters, LibraryRoot: fx.r2, Deadline: fx.facts.WallDeadline, Hosted: hosted}))
		for _, hold := range []string{"fair_use", "lapsed"} {
			fx.set(heldBy(hold))
			paths := []string{dmBig}
			if hosted {
				paths = append(paths, dmOutside)
			}
			for _, p := range paths {
				resp, body := fx.resolve(`{"path":"` + p + `"}`)
				wantRouteError(t, resp, body, http.StatusForbidden, "library_held")
				if resp.Header.Get(directmedia.HeaderErrorScope) != directmedia.ScopeLibrary {
					t.Errorf("hosted %v, %s, %s: no library scope", hosted, hold, p)
				}
			}
			resp, body := fx.resolve(`{"path":"Upstream/ok.flac"}`)
			wantBridge(t, resp, body, "non_r2_source")
		}
	}
	if n := len(fake.Requests()); n != 0 || fx.learned.Publications() != 0 {
		t.Errorf("the signer was asked %d times; %d facts", n, fx.learned.Publications())
	}
}

// TestOneResolutionIsClassifiedAndSentAsTheFileItResolvedTo: a root named
// like the path's first element, added between the resolution and the
// classification, changes nothing: the request is classified and sent to
// the signer as the file it resolved to, by its path below the mount and its
// stat.
func TestOneResolutionIsClassifiedAndSentAsTheFileItResolvedTo(t *testing.T) {
	fx, fake := signerFixture(t)
	fx.set(func(s *directmedia.Snapshot) { s.Policy.Taken.LegacyCutoff = nil })
	fx.srv.resolver.SetRoots([]string{fx.r2})
	inMount, other := filepath.Join(fx.r2, "B", "song.flac"), filepath.Join(fx.dir, "B", "song.flac")
	for p, n := range map[string]int{inMount: 4096, other: 2048} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		writeGoldenFile(t, p, goldenBytes(n, 31))
	}
	fake.Program(directAnswer(4096, nil))
	fx.srv.afterResolve = func() { fx.srv.resolver.SetRoots([]string{fx.r2, filepath.Join(fx.dir, "B")}) }
	resp, body := fx.resolve(`{"path":"B/song.flac"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("answered %d %s, want the mount's file's capability", resp.StatusCode, body)
	}
	reqs := fake.Requests()
	if len(reqs) != 1 || !bytes.Contains(reqs[0], []byte(`{"path":"B/song.flac","variant":null,"stat":{"size":4096,`)) {
		t.Errorf("the signer was asked %q", reqs)
	}
}

// TestNoCapabilityURLReachesALogLine: a resolve relayed, and a direct
// answer refused by each of the URL's checks, write the lines they write,
// and none carries the capability URL or its token.
func TestNoCapabilityURLReachesALogLine(t *testing.T) {
	rec := loggingtest.Record(t)
	fx, fake := signerFixture(t)
	size, _ := fx.bigStat()
	fake.Program(directAnswer(size, nil), directAnswer(size, func(m map[string]any) { m["url"] = capability + "#f" }),
		directAnswer(size, func(m map[string]any) { m["size"] = size + 1 }))
	for range 3 {
		fx.resolve(`{"path":"` + dmBig + `"}`)
	}
	if lines := rec.Carrying("CAPABILITY-0123456789abcdef", capability); len(lines) != 0 {
		t.Errorf("a log line carries the capability: %v", lines)
	}
	lines := strings.Join(rec.Lines(checkFailed), "\n")
	if !strings.Contains(lines, "check=url_fragment") || !strings.Contains(lines, "check=size") {
		t.Errorf("the refusals' lines are not there: %v", rec.All())
	}
}

// TestTheSignerGateAsksNothing: with the resolver on and a setting that
// cannot run (here signerUID unset), the route is served and advertised,
// what the classifier answers stands (a file outside the mount and a routed
// track non_r2_source), and a resolve the signer would
// answer is 503 media_unavailable with nothing sent and no fact; a signer
// of another UID than signerUID is never sent a byte either.
func TestTheSignerGateAsksNothing(t *testing.T) {
	fake := directmediatest.Start(t, directAnswer(dmBigSize, nil))
	link := filepath.Join(shortLinkDir(t), "s.sock")
	if err := os.Symlink(fake.Path, link); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		set  func(cfg *config.Config)
	}{
		{"signerUID unset", func(cfg *config.Config) { resolverOn(link, 0)(cfg); cfg.DirectMedia.SignerUID = nil }},
		{"another UID", resolverOn(link, os.Geteuid()+1)},
	} {
		fx := newDMFixtureWith(t, nil, c.set)
		resp, body := fx.resolve(`{"path":"` + dmBig + `"}`)
		wantRouteError(t, resp, body, http.StatusServiceUnavailable, "media_unavailable")
		for _, p := range []string{dmOutside, "Upstream/ok.flac"} {
			resp, body = fx.resolve(`{"path":"` + p + `"}`)
			wantBridge(t, resp, body, "non_r2_source")
		}
		if fx.learned.Publications() != 0 {
			t.Errorf("%s: a fact recorded", c.name)
		}
	}
	if n := len(fake.Requests()); n != 0 {
		t.Errorf("the signer was sent %d requests", n)
	}
}

// TestAPathThatIsNotAFileIsInvalidPath: a named pipe where a track goes is
// refused on the resolver's stat, 400 invalid_path, and never opened.
func TestAPathThatIsNotAFileIsInvalidPath(t *testing.T) {
	fx := newResolverFixture(t)
	if err := syscall.Mkfifo(filepath.Join(fx.r2, "Artist", "Album", "pipe.flac"), 0o644); err != nil {
		t.Fatal(err)
	}
	resp, body := fx.resolve(`{"path":"R2/Artist/Album/pipe.flac"}`)
	wantRouteError(t, resp, body, http.StatusBadRequest, "invalid_path")
}

// The answers of a resolve the signer is asked for, for the app's fixtures
// (TestExportIOSMediaURLFixtures), to an app that names no version: the
// direct answer, and the signer's 429, 403 and 503; and to one /v1/read
// serves, the bridge's own where the signer gives none.
func init() {
	renderSignerAnswers = func(t *testing.T) map[string]*httptest.ResponseRecorder {
		fx, fake := signerFixture(t)
		size, _ := fx.bigStat()
		out := map[string]*httptest.ResponseRecorder{}
		for name, a := range map[string]directmediatest.Answer{
			"direct":                    directAnswer(size, func(m map[string]any) { m["url"] = "https://media.example/media?t=<opaque-capability>" }),
			"429 rate_limited":          signerRefusal(http.StatusTooManyRequests, "rate_limited", "Retry-After", "30"),
			"403 fair_use_refused":      signerRefusal(http.StatusForbidden, "fair_use_refused"),
			"503 media_unavailable":     signerRefusal(http.StatusServiceUnavailable, "media_unavailable", "Retry-After", "20"),
			"bridge signer_unavailable": {CloseUnread: true},
		} {
			fx.rewire(nil) // a resolver that has not met a signer giving no answer
			fake.Program(a)
			req := httptest.NewRequest(http.MethodPost, "/v1/media-url", strings.NewReader(`{"path":"`+dmBig+`"}`))
			req.Header.Set("Authorization", "Bearer "+fx.token)
			if strings.HasPrefix(name, "bridge ") {
				req.Header.Set("X-Client-Version", "2.4")
			}
			rr := httptest.NewRecorder()
			fx.srv.Handler().ServeHTTP(rr, req)
			out[name] = rr
		}
		return out
	}
}
