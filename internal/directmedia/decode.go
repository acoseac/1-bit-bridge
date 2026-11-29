package directmedia

import (
	"bytes"
	"encoding/json"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The three files' decoders (the plan's §4.2 and §4.3, and the library
// hold's contract). Each member is required and decoded with a check that
// it is there: a plain decode leaves an absent member at its zero value and
// reads JSON's null as none, so a file that dropped a member would read as
// one that says the least. A member the bridge does not know is ignored, and
// a file of another schema is not taken. Nothing here reads a clock: the
// checks against the bridge's now are the poll's (checkTimes).

// maxSafeInt is the largest integer every JSON reader holds exactly.
const maxSafeInt = 1<<53 - 1

// The policy's bounds (the plan's §4.3).
const (
	maxPending          = 7000
	maxPendingPathBytes = 1024
	maxVariantBytes     = 128
	maxMinClientBytes   = 32
)

// The library hold's own bounds: its reasons are short codes.
const (
	maxHoldReasons     = 16
	maxHoldReasonBytes = 64
)

var (
	// timeForm is a time as the control plane writes it: RFC 3339 in UTC,
	// with Z and at most nine fractional digits.
	timeForm = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?Z$`)
	// variantForm is a rendition's id (the plan's §3.2).
	variantForm = regexp.MustCompile(`^[a-z0-9-]{1,128}$`)
	// minClientForm is legacyCutoff.minClientVersion's alphabet.
	minClientForm = regexp.MustCompile(`^[0-9A-Za-z.+-]{1,32}$`)
	// holdReasonForm is a reason code of the library hold, known or not.
	holdReasonForm = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
)

// members is one JSON object's members, raw, by name; bad records that a
// member a check asked for was absent, null or not what it must be.
type members struct {
	m   map[string]json.RawMessage
	bad bool
}

// object decodes raw as one JSON object with nothing after it but white
// space; ok is false for anything else (not_json). A member whose name is
// repeated, names compared as decoded (an escape spells no second name),
// marks the object bad (field_invalid): a plain decode keeps the last.
func object(raw []byte) (*members, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, false
	}
	ms := &members{m: map[string]json.RawMessage{}}
	for dec.More() {
		tok, err := dec.Token()
		name, isName := tok.(string)
		if err != nil || !isName {
			return nil, false
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, false
		}
		if _, seen := ms.m[name]; seen {
			ms.bad = true
		}
		ms.m[name] = v
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	return ms, true
}

// value is the member name's raw value, or nil, marking the object bad,
// where it is absent or JSON's null.
func (ms *members) value(name string) json.RawMessage {
	v, ok := ms.m[name]
	if !ok || len(v) == 0 || string(v) == "null" {
		ms.bad = true
		return nil
	}
	return v
}

// isNull reports whether the member name is there and is JSON's null.
func (ms *members) isNull(name string) bool {
	v, ok := ms.m[name]
	return ok && string(v) == "null"
}

// integer is the member name as a JSON integer within lo and hi: a number
// token of digits alone, never a string, a fraction or an exponent.
func (ms *members) integer(name string, lo, hi int64) int64 {
	v := ms.value(name)
	if v == nil {
		return 0
	}
	if v[0] != '-' && (v[0] < '0' || v[0] > '9') {
		ms.bad = true
		return 0
	}
	n, err := strconv.ParseInt(string(v), 10, 64)
	if err != nil || n < lo || n > hi {
		ms.bad = true
		return 0
	}
	return n
}

// str is the member name as a JSON string, and its raw token's length
// between its quotes, escapes included.
func (ms *members) str(name string) (string, int) {
	v := ms.value(name)
	if v == nil {
		return "", 0
	}
	var s string
	if v[0] != '"' || json.Unmarshal(v, &s) != nil {
		ms.bad = true
		return "", 0
	}
	return s, len(v) - 2
}

// instant is the member name as a time in timeForm.
func (ms *members) instant(name string) time.Time {
	s, _ := ms.str(name)
	if ms.bad {
		return time.Time{}
	}
	if !timeForm.MatchString(s) {
		ms.bad = true
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		ms.bad = true
		return time.Time{}
	}
	return t
}

// sub is the member name as an object.
func (ms *members) sub(name string) *members {
	v := ms.value(name)
	if v == nil {
		return &members{m: map[string]json.RawMessage{}, bad: true}
	}
	if v[0] != '{' {
		ms.bad = true
		return &members{m: map[string]json.RawMessage{}, bad: true}
	}
	sub, ok := object(v)
	if !ok {
		ms.bad = true
		return &members{m: map[string]json.RawMessage{}, bad: true}
	}
	return sub
}

// array is the member name as a JSON array, each element raw.
func (ms *members) array(name string) []json.RawMessage {
	v := ms.value(name)
	if v == nil {
		return nil
	}
	var out []json.RawMessage
	if v[0] != '[' || json.Unmarshal(v, &out) != nil {
		ms.bad = true
		return nil
	}
	if out == nil {
		out = []json.RawMessage{}
	}
	return out
}

// schema is the file's schema member: field_invalid where it is absent, null
// or not an integer, schema_unknown where it is not 1, and "" for 1.
func (ms *members) schema() string {
	n := ms.integer("schema", -maxSafeInt, maxSafeInt)
	switch {
	case ms.bad:
		return ReasonFieldInvalid
	case n != 1:
		return ReasonSchemaUnknown
	}
	return ""
}

// decodeMarker is the migration marker's decode (the plan's §4.2): its
// migration and since, or the reason it is not taken.
func decodeMarker(raw []byte) (Migration, time.Time, string) {
	ms, ok := object(raw)
	if !ok {
		return "", time.Time{}, ReasonNotJSON
	}
	if r := ms.schema(); r != "" {
		return "", time.Time{}, r
	}
	m, _ := ms.str("migration")
	since := ms.instant("since")
	switch Migration(m) {
	case MigrationLocal, MigrationCopying, MigrationVerified, MigrationDirectEnabled:
	default:
		ms.bad = true
	}
	if ms.bad {
		return "", time.Time{}, ReasonFieldInvalid
	}
	return Migration(m), since, ""
}

// decodePolicy is the policy's decode (the plan's §4.3), every member at
// its bound, but issuedAt against the bridge's clock (checkTimes).
func decodePolicy(raw []byte) (*Policy, string) {
	ms, ok := object(raw)
	if !ok {
		return nil, ReasonNotJSON
	}
	if r := ms.schema(); r != "" {
		return nil, r
	}
	p := &Policy{
		Version:             ms.integer("version", 1, maxSafeInt),
		IssuedAt:            ms.instant("issuedAt"),
		ValidUntil:          ms.instant("validUntil"),
		InventoryGeneration: ms.integer("inventoryGeneration", 0, maxSafeInt),
	}
	mode, _ := ms.str("deliveryMode")
	p.DeliveryMode = DeliveryMode(mode)
	if p.DeliveryMode != DeliveryDirect && p.DeliveryMode != DeliveryBridge {
		ms.bad = true
	}
	if ms.isNull("legacyCutoff") {
		p.LegacyCutoff = nil
	} else {
		c := ms.sub("legacyCutoff")
		cut := &Cutoff{Since: c.instant("since")}
		cut.MinClientVersion, _ = c.str("minClientVersion")
		if c.bad || !minClientForm.MatchString(cut.MinClientVersion) {
			ms.bad = true
		}
		p.LegacyCutoff = cut
	}
	entries := ms.array("publicationPending")
	if len(entries) > maxPending {
		ms.bad = true
	}
	if !ms.bad {
		p.PublicationPending = make([]Representation, 0, len(entries))
		for _, raw := range entries {
			rep, ok := decodePending(raw)
			if !ok {
				ms.bad = true
				break
			}
			p.PublicationPending = append(p.PublicationPending, rep)
		}
	}
	if !ms.bad && !validity(p.IssuedAt, p.ValidUntil) {
		ms.bad = true
	}
	if ms.bad {
		return nil, ReasonFieldInvalid
	}
	return p, ""
}

// decodePending is one entry of publicationPending: its path, measured as
// its raw token, and its variant, present as null or a rendition's id.
func decodePending(raw json.RawMessage) (Representation, bool) {
	if len(raw) == 0 || raw[0] != '{' {
		return Representation{}, false
	}
	e, ok := object(raw)
	if !ok {
		return Representation{}, false
	}
	path, n := e.str("path")
	if e.bad || n > maxPendingPathBytes || !pathForm(path) {
		return Representation{}, false
	}
	rep := Representation{Path: path}
	if e.isNull("variant") {
		return rep, true
	}
	v, _ := e.str("variant") // absent marks e bad
	if e.bad || !variantForm.MatchString(v) {
		return Representation{}, false
	}
	rep.Variant = &v
	return rep, true
}

// pathForm reports whether p is a path below the media host's mount in the
// form the signer takes (the plan's §2.4): no NUL, no leading slash, and no
// empty, "." or ".." element. A backslash, a percent sign and every other
// byte are a name's own.
func pathForm(p string) bool {
	if p == "" || strings.ContainsRune(p, 0) || strings.HasPrefix(p, "/") {
		return false
	}
	for _, el := range strings.Split(p, "/") {
		if el == "" || el == "." || el == ".." {
			return false
		}
	}
	return true
}

// holdFile is the library hold's file as decoded: what the hold says, the
// file's version and its times.
type holdFile struct {
	Version    int64
	IssuedAt   time.Time
	ValidUntil time.Time
	State      HoldState
	Reasons    []string
	Epoch      int64
	Since      time.Time
}

// decodeHold is the library hold's decode, the policy's rules where its
// contract is silent: every member required and none read as its absence,
// a reason code kept as written, known or not; or the reason it is not
// taken (an unknown state is state_unknown, past every other check).
func decodeHold(raw []byte) (holdFile, string) {
	ms, ok := object(raw)
	if !ok {
		return holdFile{}, ReasonNotJSON
	}
	if r := ms.schema(); r != "" {
		return holdFile{}, r
	}
	h := holdFile{
		Version:    ms.integer("version", 1, maxSafeInt),
		IssuedAt:   ms.instant("issuedAt"),
		ValidUntil: ms.instant("validUntil"),
	}
	lh := ms.sub("libraryHold")
	state, _ := lh.str("state")
	h.State = HoldState(state)
	h.Epoch = lh.integer("epoch", 1, maxSafeInt)
	h.Since = lh.instant("since")
	reasons := lh.array("reasons")
	if len(reasons) > maxHoldReasons {
		lh.bad = true
	}
	for _, raw := range reasons {
		var code string
		if lh.bad || len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &code) != nil ||
			!holdReasonForm.MatchString(code) || slices.Contains(h.Reasons, code) {
			lh.bad = true
			break
		}
		h.Reasons = append(h.Reasons, code)
	}
	if ms.bad || lh.bad || !validity(h.IssuedAt, h.ValidUntil) {
		return holdFile{}, ReasonFieldInvalid
	}
	// A set: its order means nothing.
	slices.Sort(h.Reasons)
	switch h.State {
	case HoldActive, HoldHeld, HoldDeleting:
	default:
		return holdFile{}, ReasonStateUnknown
	}
	if (h.State == HoldHeld) != (len(h.Reasons) > 0) {
		return holdFile{}, ReasonFieldInvalid
	}
	return h, ""
}

// validity reports whether a file's validUntil is after its issuedAt and no
// more than maxValidity after it.
func validity(issued, until time.Time) bool {
	return until.After(issued) && !until.After(issued.Add(maxValidity))
}
