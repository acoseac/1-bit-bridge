package mirror

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

var digest = strings.Repeat("a", 64)

// TestABodyIsExactlyItsMembers: each route's body takes its members, each
// of its shape, and refuses an unknown one, a repeated one, a null, a type
// of another kind, a bound passed and anything after the object.
func TestABodyIsExactlyItsMembers(t *testing.T) {
	good := `{"root":"Music","path":"A/1.flac","version":"v1","size":10,"sha256":"` + digest + `"}`
	if r, ok := DecodeUpload([]byte(good)); !ok || r.Root != "Music" || r.Size != 10 || r.ObjectID != "" {
		t.Fatalf("a good upload: %+v %v", r, ok)
	}
	if r, ok := DecodeUpload([]byte(strings.TrimSuffix(good, "}") + `,"objectId":"obj-1"}`)); !ok || r.ObjectID != "obj-1" {
		t.Fatalf("a resumed upload: %+v %v", r, ok)
	}
	if r, ok := DecodeUpload([]byte(strings.TrimSuffix(good, "}") + `,"objectId":null}`)); !ok || r.ObjectID != "" {
		t.Fatalf("an upload with a null objectId: %+v %v", r, ok)
	}
	if r, ok := DecodeUpload([]byte(strings.Replace(good, `"Music"`, `""`, 1))); !ok || r.Root != "" {
		t.Fatalf("an upload of a library of one root: %+v %v", r, ok)
	}
	for name, body := range map[string]string{
		"an unknown member (a bridge id)": strings.TrimSuffix(good, "}") + `,"bridgeId":"other"}`,
		"a repeated member":               strings.TrimSuffix(good, "}") + `,"size":11}`,
		"a null":                          strings.Replace(good, `"v1"`, `null`, 1),
		"a size as a string":              strings.Replace(good, `10`, `"10"`, 1),
		"a fraction":                      strings.Replace(good, `10`, `10.5`, 1),
		"an exponent":                     strings.Replace(good, `10`, `1e1`, 1),
		"a size past 2^53-1":              strings.Replace(good, `10`, `9007199254740992`, 1),
		"an upper-case digest":            strings.Replace(good, digest, strings.ToUpper(digest), 1),
		"a short digest":                  strings.Replace(good, digest, digest[:63], 1),
		"a version with a space":          strings.Replace(good, `"v1"`, `"v 1"`, 1),
		"an empty version":                strings.Replace(good, `"v1"`, `""`, 1),
		"an empty path":                   strings.Replace(good, `"A/1.flac"`, `""`, 1),
		"a path with a NUL":               strings.Replace(good, `"A/1.flac"`, `"A/\u00001"`, 1),
		"a bad object id":                 strings.TrimSuffix(good, "}") + `,"objectId":"a/b"}`,
		"a second value":                  good + ` {}`,
		"no object":                       `[]`,
		"a member missing":                `{"root":"Music","path":"A/1.flac","version":"v1","size":10}`,
	} {
		if _, ok := DecodeUpload([]byte(body)); ok {
			t.Errorf("an upload with %s was taken", name)
		}
	}
	commit := `{"objectId":"obj-1","root":"Music","path":"A/1.flac","version":"v1","size":10,"sha256":"` + digest + `"}`
	if r, ok := DecodeCommit([]byte(commit)); !ok || r.ObjectID != "obj-1" {
		t.Fatalf("a good commit: %+v %v", r, ok)
	}
	if _, ok := DecodeCommit([]byte(strings.Replace(commit, `"obj-1"`, `""`, 1))); ok {
		t.Error("a commit with no object id was taken")
	}
	if id, ok := DecodeAbort([]byte(`{"objectId":"obj-1"}`)); !ok || id != "obj-1" {
		t.Fatalf("a good abort: %q %v", id, ok)
	}
	if _, ok := DecodeAbort([]byte(`{"objectId":"obj-1","bridgeId":"b"}`)); ok {
		t.Error("an abort naming a bridge was taken")
	}
	media := `{"bridgeId":"home","root":"Music","path":"A/1.flac","version":"v1"}`
	if r, ok := DecodeMediaURL([]byte(media)); !ok || r.BridgeID != "home" {
		t.Fatalf("a good media-url: %+v %v", r, ok)
	}
	if _, ok := DecodeMediaURL([]byte(strings.Replace(media, `"home"`, `"a.b"`, 1))); ok {
		t.Error("a media-url naming a bridge id that is no key element was taken")
	}
	if c, ok := DecodeRedeem([]byte(`{"code":"x"}`)); !ok || c != "x" {
		t.Fatalf("a redemption: %q %v", c, ok)
	}
	if _, ok := DecodeRedeem([]byte(`{"code":1}`)); ok {
		t.Error("a redemption of a number was taken")
	}
}

// bs is a backslash, so a JSON escape is written here as JSON holds it.
const bs = "\x5c"

// TestAStringDecodingWouldReplaceIsRefused: a member whose JSON text is not
// UTF-8, or holds a surrogate's escape that is not one half of a pair, is
// refused, since decoding would put U+FFFD in its place and two files would
// be one; a pair, U+FFFD written as itself or escaped, and an escaped
// backslash before a u are taken as they are.
func TestAStringDecodingWouldReplaceIsRefused(t *testing.T) {
	body := func(path string) []byte {
		return []byte(`{"root":"Music","path":"` + path + `","version":"v1","size":10,"sha256":"` + digest + `"}`)
	}
	for name, path := range map[string]string{
		"a byte that is no UTF-8":              "A/\xff.flac",
		"a lone high surrogate":                "A/" + bs + "ud800.flac",
		"a lone low surrogate":                 "A/" + bs + "udc00.flac",
		"a high surrogate before no low one":   "A/" + bs + "ud800" + bs + "u0041.flac",
		"a high surrogate at the string's end": "A/" + bs + "ud800",
		"two high surrogates":                  "A/" + bs + "ud800" + bs + "ud800.flac",
		"a low surrogate before its high one":  "A/" + bs + "udc00" + bs + "ud800.flac",
		"a folder written with its slash":      "A/",
	} {
		if _, ok := DecodeUpload(body(path)); ok {
			t.Errorf("a path with %s was taken", name)
		}
	}
	for name, path := range map[string]string{
		"a surrogate pair":              "A/" + bs + "ud83c" + bs + "udfb5.flac",
		"U+FFFD written as itself":      "A/\xef\xbf\xbd.flac",
		"U+FFFD escaped":                "A/" + bs + "ufffd.flac",
		"an escaped backslash before u": "A/" + bs + bs + "ud800.flac",
	} {
		if _, ok := DecodeUpload(body(path)); !ok {
			t.Errorf("a path with %s was refused", name)
		}
	}
}

// TestAnEmptyFileIsAFileToCopy: a size of 0, an empty file's, is taken.
func TestAnEmptyFileIsAFileToCopy(t *testing.T) {
	if r, ok := DecodeUpload([]byte(`{"root":"Music","path":"A/empty.flac","version":"v1","size":0,"sha256":"` + digest + `"}`)); !ok || r.Size != 0 {
		t.Errorf("an upload of an empty file: %+v %v", r, ok)
	}
	if r, ok := DecodeCommit([]byte(`{"objectId":"o1","root":"Music","path":"A/empty.flac","version":"v1","size":0,"sha256":"` + digest + `"}`)); !ok || r.Size != 0 {
		t.Errorf("a commit of an empty file: %+v %v", r, ok)
	}
}

// TestABodyAtEveryMembersBoundFitsItsRoute: a body whose every member is at
// its bound, each byte of its text one encoding/json writes as six (a
// control character in the root and the path, `<` in the version), is
// within MaxBodyBytes and decodes on each route that takes it.
func TestABodyAtEveryMembersBoundFitsItsRoute(t *testing.T) {
	root, path := strings.Repeat("\x01", maxRootBytes), strings.Repeat("\x01", maxPathBytes)
	version, id := strings.Repeat("<", maxVersionBytes), strings.Repeat("o", maxObjectIDBytes)
	encode := func(v map[string]any) []byte {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) > MaxBodyBytes {
			t.Fatalf("a body at its members' bounds is %d bytes, past MaxBodyBytes (%d)", len(raw), MaxBodyBytes)
		}
		return raw
	}
	if r, ok := DecodeUpload(encode(map[string]any{"root": root, "path": path, "version": version, "size": int64(MaxSize), "sha256": digest, "objectId": id})); !ok || r.Path != path {
		t.Error("an upload at its members' bounds was refused")
	}
	if r, ok := DecodeCommit(encode(map[string]any{"objectId": id, "root": root, "path": path, "version": version, "size": int64(MaxSize), "sha256": digest})); !ok || r.Root != root {
		t.Error("a commit at its members' bounds was refused")
	}
	if r, ok := DecodeMediaURL(encode(map[string]any{"bridgeId": strings.Repeat("b", 64), "root": root, "path": path, "version": version})); !ok || r.Version != version {
		t.Error("a media-url at its members' bounds was refused")
	}
}

// TestACapabilitysURLIsHeldToItsHost: the plan's §2.6, check by check.
func TestACapabilitysURLIsHeldToItsHost(t *testing.T) {
	ok := []string{
		"https://media.example/media?t=abc",
		"https://MEDIA.example:443/m?t=1",
		"https://media.example./x",
	}
	if err := checkCapabilityURL(ok[0], "media.example"); err != nil {
		t.Fatalf("%s: %v", ok[0], err)
	}
	if err := checkCapabilityURL(ok[1], "media.example"); err != nil {
		t.Fatalf("%s: %v", ok[1], err)
	}
	for raw, want := range map[string]error{
		"http://media.example/m":                      errURLScheme,
		"https://other.example/m":                     errURLHost,
		"https://media.example.evil/m":                errURLHost,
		"https://media.example:8443/m":                errURLPort,
		"https://user@media.example/m":                errURLUserInfo,
		"https://media.example/m#frag":                errURLFragment,
		"https://media.example/m?" + longQuery():      errURLTooLong,
		"":                                            errURLParse,
		"https://xn--mdia-dpa.example/m":              errURLHost,
		"https://media.exampleK/m":                    errURLParse,
		"https://media.example.invalid/m":             errURLHost,
		"https://media.example/" + string([]byte{0}):  errURLParse,
		"https://[2001:db8::1]/m":                     errURLHost,
		"mailto:media.example":                        errURLParse,
		"https:media.example":                         errURLParse,
		"https://media.example:443:443/m":             errURLParse,
		"https://media.example/m?t=" + "%zz":          nil,
		"https://media.example\x7f/m":                 errURLParse,
		"https://xn--media-zz.examplé/m":             errURLParse,
		"https://media.example/m?u=https://evil.host": nil,
	} {
		if got := checkCapabilityURL(raw, "media.example"); (got == nil) != (want == nil) {
			t.Errorf("%q: %v, want %v", raw, got, want)
		}
	}
	if err := checkCapabilityURL(ok[0], ""); err == nil {
		t.Error("a URL was held to no host")
	}
}

func longQuery() string { return "t=" + strings.Repeat("x", maxCapabilityURLBytes) }

// TestACapabilitysExpiryIsWithinItsBounds: after now and at most 630 s on.
func TestACapabilitysExpiryIsWithinItsBounds(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	for v, want := range map[string]bool{
		"2026-11-30T12:10:00Z":       true,
		"2026-11-30T12:10:30Z":       true,
		"2026-11-30T12:10:30.001Z":   false,
		"2026-11-30T12:00:00Z":       false,
		"2026-11-30T11:59:00Z":       false,
		"2026-11-30T13:10:00+01:00":  true,
		"tomorrow":                   false,
		"2026-11-30T12:05:00.12345Z": true,
	} {
		_, err := checkExpiry(v, now)
		if (err == nil) != want {
			t.Errorf("%s: %v, want ok %v", v, err, want)
		}
	}
}

// TestARetryAfterIsHeldToItsBounds: 1 to 3600 s; none that reads is the
// default.
func TestARetryAfterIsHeldToItsBounds(t *testing.T) {
	for v, want := range map[string]int{"0": 1, "5": 5, "86400": 3600, "": 7, "soon": 7, " 9 ": 9} {
		if got := retryAfter(v, 7); got != want {
			t.Errorf("retryAfter(%q) = %d, want %d", v, got, want)
		}
	}
}
