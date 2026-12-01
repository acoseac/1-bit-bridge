// Package mirror is a tenant bridge's half of the copy route (backlog B1): a
// home bridge copies its library into the tenant's cloud space through the
// upload Worker, and the tenant keeps the index of what it copied (the
// manifest store's mirror_objects and mirror_files), publishes only a copy
// the verifier found whole, hands the app a read capability for a copied
// track, reports the copy, and lists for the deletion helper what no file
// points at. It asks the tenant's signer, on the transport of
// internal/directmedia, for every capability and every verification, and
// reads the library hold first on every route but the status, which shows
// it. It reads no object: no mount and no tag read.
package mirror

import (
	"bytes"
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/acoseac/1-bit-bridge/internal/auth"
)

// The bounds of a request (PROTOCOL.md's mirror section).
const (
	// MaxBodyBytes bounds every request body of the copy's routes: 64 KiB,
	// which holds every body whose members are within their bounds however
	// a JSON encoder escapes them (six bytes for one at worst: a root and a
	// path at their bounds are 30,720 bytes escaped).
	MaxBodyBytes = 64 << 10
	// MaxSize is the largest size a file declares: every JSON reader holds
	// it exactly.
	MaxSize          = 1<<53 - 1
	maxRootBytes     = 1024
	maxPathBytes     = 4096
	maxVersionBytes  = 256
	maxObjectIDBytes = 128
)

// ValidBridgeID is a home bridge's id as the copy takes one
// (auth.ValidBridgeID, which a sync token is minted for).
func ValidBridgeID(id string) bool { return auth.ValidBridgeID(id) }

// ValidObjectID reports whether id is an object's id as the signer mints
// one: 1 to 128 bytes of ASCII letters, digits, '_' and '-', the last element
// of its key.
func ValidObjectID(id string) bool {
	if id == "" || len(id) > maxObjectIDBytes {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// ValidSHA256 reports whether s is a SHA-256 as the copy writes one: 64
// lower-case hexadecimal digits.
func ValidSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// validVersion: the version token the home bridge's manifest gives a file,
// opaque text of 1 to 256 bytes of visible ASCII.
func validVersion(v string) bool {
	if v == "" || len(v) > maxVersionBytes {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] < 0x21 || v[i] > 0x7e {
			return false
		}
	}
	return true
}

// validRoot: a home bridge's root as its manifest names it, 0 to 1024 bytes
// of UTF-8 with no NUL (a library of one root may name none).
func validRoot(r string) bool {
	return len(r) <= maxRootBytes && utf8.ValidString(r) && !strings.ContainsRune(r, 0)
}

// validPath: a file's path as the home bridge's manifest names it, 1 to
// 4096 bytes of UTF-8 with no NUL, never ending in "/" (a folder). The tenant
// never resolves it: it is a key.
func validPath(p string) bool {
	return p != "" && len(p) <= maxPathBytes && utf8.ValidString(p) && !strings.ContainsRune(p, 0) && !strings.HasSuffix(p, "/")
}

// fields is one JSON object's members, raw, by name; bad records that a
// member was repeated, missing, null, unknown where unknown ones are
// refused, or not what it must be.
type fields struct {
	m   map[string]json.RawMessage
	bad bool
}

// decodeObject reads raw as one JSON object with nothing after it but white
// space: nil for anything else. A name repeated (names compared as decoded)
// marks it bad.
func decodeObject(raw []byte) *fields {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil
	}
	f := &fields{m: map[string]json.RawMessage{}}
	for dec.More() {
		tok, err := dec.Token()
		name, ok := tok.(string)
		if err != nil || !ok {
			return nil
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil
		}
		if _, seen := f.m[name]; seen {
			f.bad = true
		}
		f.m[name] = v
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return nil
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil
	}
	return f
}

// only marks f bad where it holds a member that is not one of names.
func (f *fields) only(names ...string) {
	for k := range f.m {
		known := false
		for _, n := range names {
			known = known || k == n
		}
		if !known {
			f.bad = true
		}
	}
}

// has reports whether the member name is there and is not null.
func (f *fields) has(name string) bool {
	v, ok := f.m[name]
	return ok && string(v) != "null"
}

// str is the member name as a JSON string; a member absent, null or of
// another type marks f bad.
func (f *fields) str(name string) string {
	v, ok := f.m[name]
	var s string
	if !ok || len(v) == 0 || v[0] != '"' || json.Unmarshal(v, &s) != nil || !exactString(v) {
		f.bad = true
		return ""
	}
	return s
}

// exactString reports whether the JSON string token v decodes as written:
// UTF-8 throughout, and each surrogate's escape one half of a pair, since a
// decoder puts U+FFFD in place of anything else and two names would be one.
// v has decoded, so each escape is whole.
func exactString(v []byte) bool {
	hex := func(i int) uint64 { n, _ := strconv.ParseUint(string(v[i:i+4]), 16, 32); return n }
	for i := 0; i < len(v); i++ {
		if v[i] != '\\' {
			continue
		}
		if i++; v[i] != 'u' {
			continue
		}
		switch r := hex(i + 1); {
		case r >= 0xdc00 && r <= 0xdfff:
			return false
		case r >= 0xd800 && r <= 0xdbff:
			if v[i+5] != '\\' || v[i+6] != 'u' || hex(i+7) < 0xdc00 || hex(i+7) > 0xdfff {
				return false
			}
			i += 6
		}
	}
	return utf8.Valid(v)
}

// integer is the member name as a JSON integer in lo..hi: a number token of
// digits alone, never a string, a fraction or an exponent.
func (f *fields) integer(name string, lo, hi int64) int64 {
	v, ok := f.m[name]
	if !ok || len(v) == 0 || (v[0] != '-' && (v[0] < '0' || v[0] > '9')) {
		f.bad = true
		return 0
	}
	n, err := strconv.ParseInt(string(v), 10, 64)
	if err != nil || n < lo || n > hi {
		f.bad = true
		return 0
	}
	return n
}

// UploadRequest is POST /v1/mirror/upload's body: the file the home bridge
// copies and, to resume an upload, the object id its reservation holds.
type UploadRequest struct {
	Root, Path, Version string
	Size                int64
	SHA256              string
	// ObjectID is "" for a fresh upload.
	ObjectID string
}

// DecodeUpload reads an upload's body; ok is false for any body that is not
// exactly its members, each of its shape.
func DecodeUpload(raw []byte) (UploadRequest, bool) {
	f := decodeObject(raw)
	if f == nil {
		return UploadRequest{}, false
	}
	f.only("root", "path", "version", "size", "sha256", "objectId")
	r := UploadRequest{
		Root: f.str("root"), Path: f.str("path"), Version: f.str("version"),
		Size: f.integer("size", 0, MaxSize), SHA256: f.str("sha256"),
	}
	if f.has("objectId") {
		r.ObjectID = f.str("objectId")
		if !ValidObjectID(r.ObjectID) {
			f.bad = true
		}
	}
	if f.bad || !validRoot(r.Root) || !validPath(r.Path) || !validVersion(r.Version) || !ValidSHA256(r.SHA256) {
		return UploadRequest{}, false
	}
	return r, true
}

// CommitRequest is POST /v1/mirror/commit's body: the object an upload
// completed, and the file it is to serve.
type CommitRequest struct {
	ObjectID, Root, Path, Version string
	Size                          int64
	SHA256                        string
}

// DecodeCommit reads a commit's body, as DecodeUpload does.
func DecodeCommit(raw []byte) (CommitRequest, bool) {
	f := decodeObject(raw)
	if f == nil {
		return CommitRequest{}, false
	}
	f.only("objectId", "root", "path", "version", "size", "sha256")
	r := CommitRequest{
		ObjectID: f.str("objectId"), Root: f.str("root"), Path: f.str("path"), Version: f.str("version"),
		Size: f.integer("size", 0, MaxSize), SHA256: f.str("sha256"),
	}
	if f.bad || !ValidObjectID(r.ObjectID) || !validRoot(r.Root) || !validPath(r.Path) ||
		!validVersion(r.Version) || !ValidSHA256(r.SHA256) {
		return CommitRequest{}, false
	}
	return r, true
}

// DecodeAbort reads an abort's body, {"objectId": …}.
func DecodeAbort(raw []byte) (string, bool) {
	f := decodeObject(raw)
	if f == nil {
		return "", false
	}
	f.only("objectId")
	id := f.str("objectId")
	if f.bad || !ValidObjectID(id) {
		return "", false
	}
	return id, true
}

// MediaURLRequest is POST /v1/mirror/media-url's body: the app's track, as
// its row names it.
type MediaURLRequest struct {
	BridgeID, Root, Path, Version string
}

// DecodeMediaURL reads a media-url request's body.
func DecodeMediaURL(raw []byte) (MediaURLRequest, bool) {
	f := decodeObject(raw)
	if f == nil {
		return MediaURLRequest{}, false
	}
	f.only("bridgeId", "root", "path", "version")
	r := MediaURLRequest{BridgeID: f.str("bridgeId"), Root: f.str("root"), Path: f.str("path"), Version: f.str("version")}
	if f.bad || !ValidBridgeID(r.BridgeID) || !validRoot(r.Root) || !validPath(r.Path) || !validVersion(r.Version) {
		return MediaURLRequest{}, false
	}
	return r, true
}

// DecodeRedeem reads a redemption's body, {"code": …}; the code's shape is
// the code store's to judge (auth.ValidSyncCodeShape).
func DecodeRedeem(raw []byte) (string, bool) {
	f := decodeObject(raw)
	if f == nil {
		return "", false
	}
	f.only("code")
	code := f.str("code")
	if f.bad {
		return "", false
	}
	return code, true
}
