package mirror

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/directmedia"
)

// The copy route's requests to the tenant's signer, each one exchange on
// the transport internal/directmedia pins (Signer.Do: HTTP/1.1 on the
// tenant's Unix socket, a connection a request, the peer's UID checked
// first, every exchange bounded). A request names the bridge (from the sync
// token, never from a body), an object and what the copy declares of it;
// never a tenant, a bucket, a key or a lifetime, which the signer derives
// from its listener and its own rules. Each answer is mapped by a closed
// table: what the table does not name is media_unavailable, a signer's 400
// is the bridge's own fault (internal), and nothing the signer wrote is
// relayed as read.

// The signer's paths for the copy.
const (
	signerAdmitPath  = "/v1/mirror/admit"
	signerCommitPath = "/v1/mirror/commit"
	signerAbortPath  = "/v1/mirror/abort"
	signerReadPath   = "/v1/mirror/read"
	signerUsagePath  = "/v1/mirror/usage"
	// signerOutcomePath is the signer's record of an object whose
	// reservation is gone: verified (it keeps it), verifying or mismatch, as
	// a commit answers, or 404 object_not_found.
	signerOutcomePath = "/v1/mirror/outcome"
)

// The bounds of a capability (the plan's §2.6, which a direct answer meets).
const (
	maxCapabilityURLBytes = 8 << 10
	// maxCapabilityAhead is the latest expiresAt a capability may carry:
	// ten minutes from its issuance and 30 s of skew.
	maxCapabilityAhead = 630 * time.Second
	// The part size an upload capability may name: R2's multipart bounds.
	minPartSize = 5 << 20
	maxPartSize = 5 << 30
)

// Transport is the signer's transport: *directmedia.Signer.
type Transport interface {
	Do(ctx context.Context, method, path string, body []byte, header http.Header) (*directmedia.Answer, error)
}

// Refusal is why a copy route answers with an error: a closed set, each
// one constant status and code at the API (its writeError calls).
type Refusal int

// The refusals.
const (
	// RefusalBadRequest: a body that is not the route's.
	RefusalBadRequest Refusal = iota + 1
	// RefusalLibraryHeld: the library hold says held or deleting.
	RefusalLibraryHeld
	// RefusalPolicyUnavailable: the library hold is unknown, or not
	// confirmed within directmedia.ConfirmBound; or the signer's own.
	RefusalPolicyUnavailable
	// RefusalMediaUnavailable: no answer the copy can take.
	RefusalMediaUnavailable
	// RefusalPlanFull: the signer refuses for the plan's quota.
	RefusalPlanFull
	// RefusalNotFound: no copy of the file, or the signer has no object.
	RefusalNotFound
	// RefusalObjectChanged: the copy holds another version of the file.
	RefusalObjectChanged
	// RefusalObjectCommitted: an object id that names a published object
	// where only an upload's may be named.
	RefusalObjectCommitted
	// RefusalReservationGone: no reservation is open for the object id.
	RefusalReservationGone
	// RefusalVerificationPending: the verifier has not read the object yet.
	RefusalVerificationPending
	// RefusalDigestMismatch: the verifier read other bytes than declared.
	RefusalDigestMismatch
	// RefusalRateLimited: the signer's own limit.
	RefusalRateLimited
	// RefusalInternal: the bridge's own fault.
	RefusalInternal
	// RefusalUnlinked: the bridge's link is not the request's any more.
	RefusalUnlinked
)

// Failure is a refusal and what goes with it. Err is logged, never relayed.
type Failure struct {
	Refusal Refusal
	// RetryAfter is the seconds a client waits, 0 for no header.
	RetryAfter int
	// Plan is plan_full's figures.
	Plan PlanFigures
	Err  error
	// SignerStatus and SignerCode are the signer's, logged alone.
	SignerStatus int
	SignerCode   string
}

// PlanFigures is what the signer said of the plan on a plan_full refusal,
// each nil where it did not say it as a byte count.
type PlanFigures struct {
	QuotaBytes, VerifiedBytes, ReservedBytes *int64
}

func fail(r Refusal, err error) *Failure { return &Failure{Refusal: r, Err: err} }

// errAnswerShape is an answer the copy cannot take.
var errAnswerShape = errors.New("mirror: the signer's answer is not one the copy takes")

// ask sends one request to the signer and maps the transport's outcome: an
// answer, or media_unavailable where none came. A client gone first is the
// request context's own error in Err, which the API's writeErrorLog records
// as the client's (499).
func ask(ctx context.Context, t Transport, method, path string, body any, requestID string) (*directmedia.Answer, *Failure) {
	if t == nil {
		return nil, fail(RefusalMediaUnavailable, errors.New("mirror: no signer"))
	}
	var raw []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, fail(RefusalInternal, err)
		}
		raw = b
	}
	var h http.Header
	if requestID != "" {
		h = http.Header{"X-Request-ID": {requestID}}
	}
	a, err := t.Do(ctx, method, path, raw, h)
	if err != nil {
		return nil, fail(RefusalMediaUnavailable, err)
	}
	return a, nil
}

// common is the mapping every copy request's answer shares, for a status
// other than 200: the library hold's, the limits', the signer's state, the
// bridge's own fault, and anything else as media_unavailable.
func common(a *directmedia.Answer) *Failure {
	f := &Failure{SignerStatus: a.Status, SignerCode: a.Code}
	code := a.Code
	if a.Envelope != nil && code == "" {
		code = a.Envelope.Error
	}
	switch {
	case a.Status == http.StatusForbidden && code == "library_held":
		f.Refusal = RefusalLibraryHeld
	case a.Status == http.StatusTooManyRequests && code == "rate_limited":
		f.Refusal, f.RetryAfter = RefusalRateLimited, retryAfter(a.RetryAfter, 30)
	case a.Status == http.StatusServiceUnavailable && code == "policy_unavailable":
		f.Refusal = RefusalPolicyUnavailable
	case a.Status == http.StatusServiceUnavailable && code == "media_unavailable":
		f.Refusal, f.RetryAfter = RefusalMediaUnavailable, retryAfter(a.RetryAfter, 0)
	case a.Status == http.StatusBadRequest && code == "bad_request":
		f.Refusal = RefusalInternal
		f.Err = errors.New("mirror: the signer refused the bridge's request as one v1 does not take")
	default:
		f.Refusal = RefusalMediaUnavailable
		f.Err = errAnswerShape
	}
	return f
}

// retryAfter is a Retry-After the signer sent, in whole seconds held to 1 to
// 3600; def where it sent none that reads (0 for no header).
func retryAfter(v string, def int) int {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return def
	}
	return min(max(n, 1), 3600)
}

// UploadCapability is what an upload is handed: the object id its parts go
// to, the URL of the upload Worker that takes them, its expiry and the part
// size.
type UploadCapability struct {
	ObjectID  string
	URL       string
	ExpiresAt time.Time
	PartSize  int64
}

// admitRequest is the signer's admit request.
type admitRequest struct {
	BridgeID string  `json:"bridgeId"`
	Size     int64   `json:"size"`
	SHA256   string  `json:"sha256"`
	ObjectID *string `json:"objectId"`
}

// admit asks the signer to admit a file of size and digest sha for bridgeID
// and hand over an upload capability: for a fresh object id where objectID
// is "", else again for the reservation objectID names. The capability is
// held to its bounds at now() after the answer, its part size the file's own
// below the multipart minimum, and a fresh reservation it refuses released.
func admit(ctx context.Context, t Transport, bridgeID string, size int64, sha, objectID, uploadHost, requestID string, now func() time.Time) (UploadCapability, *Failure) {
	req := admitRequest{BridgeID: bridgeID, Size: size, SHA256: sha}
	if objectID != "" {
		req.ObjectID = &objectID
	}
	a, f := ask(ctx, t, http.MethodPost, signerAdmitPath, req, requestID)
	if f != nil {
		return UploadCapability{}, f
	}
	switch {
	case a.Status == http.StatusOK:
	case a.Status == http.StatusForbidden && answerCode(a) == "plan_full":
		return UploadCapability{}, &Failure{Refusal: RefusalPlanFull, Plan: planFigures(a.Body), SignerStatus: a.Status, SignerCode: a.Code}
	case a.Status == http.StatusNotFound && answerCode(a) == "reservation_not_found" && objectID != "":
		return UploadCapability{}, &Failure{Refusal: RefusalReservationGone, SignerStatus: a.Status, SignerCode: a.Code}
	default:
		return UploadCapability{}, common(a)
	}
	f2 := decodeObject(a.Body)
	if f2 == nil {
		return UploadCapability{}, fail(RefusalMediaUnavailable, errAnswerShape)
	}
	c := UploadCapability{ObjectID: f2.str("objectId"), URL: f2.str("url"),
		PartSize: f2.integer("partSize", min(minPartSize, max(size, 1)), maxPartSize)}
	if objectID != "" && c.ObjectID != objectID {
		return UploadCapability{}, fail(RefusalMediaUnavailable, errors.New("mirror: the signer answered for another object id"))
	}
	at, err := checkExpiry(f2.str("expiresAt"), now())
	if e := checkCapabilityURL(c.URL, uploadHost); e != nil || f2.bad || !ValidObjectID(c.ObjectID) {
		err = cmp.Or(e, errAnswerShape)
	}
	if err != nil {
		if objectID == "" && ValidObjectID(c.ObjectID) {
			_ = release(ctx, t, bridgeID, c.ObjectID, requestID)
		}
		return UploadCapability{}, fail(RefusalMediaUnavailable, err)
	}
	c.ExpiresAt = at
	return c, nil
}

// answerCode is an answer's error code: the header's, else its envelope's.
func answerCode(a *directmedia.Answer) string {
	if a.Code != "" {
		return a.Code
	}
	if a.Envelope != nil {
		return a.Envelope.Error
	}
	return ""
}

// planFigures reads plan_full's figures from the signer's body: each a byte
// count, or nil.
func planFigures(body []byte) PlanFigures {
	f := decodeObject(body)
	if f == nil {
		return PlanFigures{}
	}
	get := func(name string) *int64 {
		if !f.has(name) {
			return nil
		}
		probe := &fields{m: map[string]json.RawMessage{name: f.m[name]}}
		n := probe.integer(name, 0, MaxSize)
		if probe.bad {
			return nil
		}
		return &n
	}
	return PlanFigures{QuotaBytes: get("quotaBytes"), VerifiedBytes: get("verifiedBytes"), ReservedBytes: get("reservedBytes")}
}

// Verification is the verifier's record of an object, as the signer reports
// it at a commit.
type Verification int

// The verifier's states.
const (
	// Verified: the verifier read the object whole; Size and SHA256 are
	// what it found.
	Verified Verification = iota + 1
	// Verifying: it has not read it yet.
	Verifying
	// Mismatched: it read other bytes than were declared.
	Mismatched
)

// verificationAnswer is a commit's answer from the signer.
type verificationAnswer struct {
	state      Verification
	size       int64
	sha256     string
	retryAfter int
}

// commitRequest is the signer's commit request.
type commitRequest struct {
	BridgeID string `json:"bridgeId"`
	ObjectID string `json:"objectId"`
	Size     int64  `json:"size"`
	SHA256   string `json:"sha256"`
}

// verify asks the signer at path for the verifier's record of an object:
// a commit (signerCommitPath), declaring the size and the digest the commit
// names, where a record that says verified ends the object's reservation as a
// published object; or the record of one whose reservation is gone
// (signerOutcomePath). Its 404 is reservation_gone.
func verify(ctx context.Context, t Transport, path string, body any, requestID string) (verificationAnswer, *Failure) {
	a, f := ask(ctx, t, http.MethodPost, path, body, requestID)
	if f != nil {
		return verificationAnswer{}, f
	}
	switch code := answerCode(a); {
	case a.Status == http.StatusOK:
	case a.Status == http.StatusNotFound && (code == "reservation_not_found" || code == "object_not_found"):
		return verificationAnswer{}, &Failure{Refusal: RefusalReservationGone, SignerStatus: a.Status, SignerCode: a.Code}
	default:
		return verificationAnswer{}, common(a)
	}
	b := decodeObject(a.Body)
	if b == nil {
		return verificationAnswer{}, fail(RefusalMediaUnavailable, errAnswerShape)
	}
	switch state := b.str("state"); {
	case b.bad:
	case state == "verifying":
		return verificationAnswer{state: Verifying, retryAfter: retryAfter(a.RetryAfter, 5)}, nil
	case state == "mismatch":
		return verificationAnswer{state: Mismatched}, nil
	case state == "verified":
		v := verificationAnswer{state: Verified, size: b.integer("size", 0, MaxSize), sha256: b.str("sha256")}
		if !b.bad && ValidSHA256(v.sha256) {
			return v, nil
		}
	}
	return verificationAnswer{}, fail(RefusalMediaUnavailable, errAnswerShape)
}

// objectRequest names one object of a bridge: the signer's abort and read.
type objectRequest struct {
	BridgeID string `json:"bridgeId"`
	ObjectID string `json:"objectId"`
}

// release asks the signer to release objectID's reservation.
func release(ctx context.Context, t Transport, bridgeID, objectID, requestID string) *Failure {
	a, f := ask(ctx, t, http.MethodPost, signerAbortPath, objectRequest{BridgeID: bridgeID, ObjectID: objectID}, requestID)
	switch {
	case f != nil:
		return f
	case a.Status == http.StatusOK || a.Status == http.StatusNoContent:
		return nil
	case a.Status == http.StatusNotFound && answerCode(a) == "reservation_not_found":
		return &Failure{Refusal: RefusalReservationGone, SignerStatus: a.Status, SignerCode: a.Code}
	}
	return common(a)
}

// ReadCapability is a read capability for a copied object: the media host's
// URL, its expiry, and the size and digest of what it serves.
type ReadCapability struct {
	URL       string
	ExpiresAt time.Time
	Size      int64
	SHA256    string
}

// read asks the signer for a read capability for the object o of bridgeID,
// held to the media host (capabilityHost) and to o's size.
func read(ctx context.Context, t Transport, bridgeID, objectID string, size int64, capabilityHost, requestID string, now func() time.Time) (ReadCapability, *Failure) {
	a, f := ask(ctx, t, http.MethodPost, signerReadPath, objectRequest{BridgeID: bridgeID, ObjectID: objectID}, requestID)
	if f != nil {
		return ReadCapability{}, f
	}
	switch {
	case a.Status == http.StatusOK:
	case a.Status == http.StatusNotFound && answerCode(a) == "object_not_found":
		return ReadCapability{}, &Failure{Refusal: RefusalNotFound, SignerStatus: a.Status, SignerCode: a.Code}
	default:
		return ReadCapability{}, common(a)
	}
	b := decodeObject(a.Body)
	if b == nil {
		return ReadCapability{}, fail(RefusalMediaUnavailable, errAnswerShape)
	}
	c := ReadCapability{URL: b.str("url"), Size: b.integer("size", 0, MaxSize)}
	exp := b.str("expiresAt")
	switch {
	case b.bad:
		return ReadCapability{}, fail(RefusalMediaUnavailable, errAnswerShape)
	case c.Size != size:
		return ReadCapability{}, fail(RefusalMediaUnavailable, errors.New("mirror: the read capability's size is not the object's"))
	}
	if err := checkCapabilityURL(c.URL, capabilityHost); err != nil {
		return ReadCapability{}, fail(RefusalMediaUnavailable, err)
	}
	at, err := checkExpiry(exp, now())
	if err != nil {
		return ReadCapability{}, fail(RefusalMediaUnavailable, err)
	}
	c.ExpiresAt = at
	return c, nil
}

// SignerUsage is what the signer's ledger says of the plan: nil for a figure
// it did not give.
type SignerUsage struct {
	QuotaBytes, ReservedBytes *int64
}

// usage asks the signer's ledger for the quota and the reserved bytes; an
// answer that does not read is no figure, never a failure of the status.
func usage(ctx context.Context, t Transport, requestID string) SignerUsage {
	a, f := ask(ctx, t, http.MethodGet, signerUsagePath, nil, requestID)
	if f != nil || a.Status != http.StatusOK {
		return SignerUsage{}
	}
	p := planFigures(a.Body)
	return SignerUsage{QuotaBytes: p.QuotaBytes, ReservedBytes: p.ReservedBytes}
}

// The checks of a capability's URL, by the check that failed, never the URL.
var (
	errURLTooLong  = errors.New("mirror: the capability's URL is past its bound")
	errURLParse    = errors.New("mirror: the capability's URL does not parse")
	errURLScheme   = errors.New("mirror: the capability's URL is not https")
	errURLUserInfo = errors.New("mirror: the capability's URL carries user information")
	errURLFragment = errors.New("mirror: the capability's URL carries a fragment")
	errURLPort     = errors.New("mirror: the capability's URL names a port other than 443")
	errURLHost     = errors.New("mirror: the capability's URL names another host")
	errExpiry      = errors.New("mirror: the capability's expiry is not within its bounds")
)

// checkCapabilityURL holds a capability's URL to the plan's §2.6: https, a
// host equal to host (ASCII, compared lower-case), no port or 443, no user
// information and no fragment, at most 8 KiB.
func checkCapabilityURL(raw, host string) error {
	if len(raw) > maxCapabilityURLBytes {
		return errURLTooLong
	}
	u, err := url.Parse(raw)
	switch {
	case err != nil || u.Opaque != "" || raw == "":
		return errURLParse
	case u.Scheme != "https":
		return errURLScheme
	case u.User != nil:
		return errURLUserInfo
	case u.Fragment != "" || strings.Contains(raw, "#"):
		return errURLFragment
	case u.Port() != "" && u.Port() != "443":
		return errURLPort
	case host == "" || !asciiEqualFold(u.Hostname(), host):
		return errURLHost
	}
	return nil
}

// asciiEqualFold compares a and b as ASCII, without regard to case; a byte
// outside ASCII in either never compares equal.
func asciiEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		x, y := a[i], b[i]
		if x >= 0x80 || y >= 0x80 {
			return false
		}
		if 'A' <= x && x <= 'Z' {
			x += 'a' - 'A'
		}
		if 'A' <= y && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

// checkExpiry reads an RFC 3339 expiry after now and within
// maxCapabilityAhead of it.
func checkExpiry(v string, now time.Time) (time.Time, error) {
	at, err := time.Parse(time.RFC3339Nano, v)
	if err != nil || !at.After(now) || at.Sub(now) > maxCapabilityAhead {
		return time.Time{}, errExpiry
	}
	return at.UTC(), nil
}
