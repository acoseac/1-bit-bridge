package api

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/mirror"
)

// The copy route (backlog B1): a tenant bridge's /v1/mirror/* routes, which
// a home bridge copies its library through and the app reads a copied
// track's capability from (PROTOCOL.md, "Mirror"). The work is
// internal/mirror's; this file decodes, gates and answers, each refusal one
// constant status and code the error-table guard reads.

// WithMirror wires the copy route: its work, the sync token store the scope
// gate takes sync tokens from, and the sync codes POST /v1/mirror/redeem
// spends. Serve wires it while mirror.enabled is on at its start; nil leaves
// every /v1/mirror route 404 mirror_not_supported and the gate taking no
// sync token.
func (s *Server) WithMirror(m *mirror.Service, tokens *auth.SyncStore, codes *auth.SyncCodes) *Server {
	s.mirror, s.syncTokens, s.syncCodes = m, tokens, codes
	return s
}

// mirrorRoute is every copy route's first answer: 404 mirror_not_supported
// while the copy route is off (before any token is asked for, so a home
// bridge's sync token is told the copy is off, never that it is not
// valid), and 503 media_unavailable while a setting it needs cannot run.
func (s *Server) mirrorRoute(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch {
		case s.mirror == nil:
			writeError(w, http.StatusNotFound, "mirror_not_supported",
				"this bridge keeps no cloud copy of a home bridge")
		case !s.mirror.CanRun():
			writeError(w, http.StatusServiceUnavailable, "media_unavailable",
				"this bridge's cloud copy cannot run with its settings; ask again later")
		default:
			next(w, r)
		}
	}
}

// readMirrorBody reads a request's body, at most mirror.MaxBodyBytes; ok is
// false, the 400 written, for one past it or one that cannot be read.
func readMirrorBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, mirror.MaxBodyBytes))
	if err != nil {
		writeErrorLog(w, r, http.StatusBadRequest, "bad_request", "the body must be one JSON object of at most 64 KiB", err)
		return nil, false
	}
	return raw, true
}

// writeBadMirrorBody is the 400 of a body that is not the route's.
func writeBadMirrorBody(w http.ResponseWriter) {
	writeError(w, http.StatusBadRequest, "bad_request",
		"the body must be one JSON object holding exactly the route's members, each of its shape")
}

// mirrorSyncLink is the link of the sync token the gate admitted: its
// bridge id, never one a body names, its id and its writer generation.
func mirrorSyncLink(w http.ResponseWriter, r *http.Request) (mirror.Link, bool) {
	tok, ok := syncTokenFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthorized", "a sync token is required")
		return mirror.Link{}, false
	}
	return mirror.Link{BridgeID: tok.BridgeID, TokenID: tok.ID, Generation: tok.Generation}, true
}

// mirrorUploadCapabilityResponse is an upload's answer where it is to upload.
type mirrorUploadCapabilityResponse struct {
	State     string    `json:"state"`
	ObjectID  string    `json:"objectId"`
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expiresAt"`
	PartSize  int64     `json:"partSize"`
}

// mirrorStateResponse is an answer that is a state alone: an upload
// deduped, a commit, an abort.
type mirrorStateResponse struct {
	State string `json:"state"`
}

// mirrorUpload handles POST /v1/mirror/upload.
func (s *Server) mirrorUpload(w http.ResponseWriter, r *http.Request) {
	link, ok := mirrorSyncLink(w, r)
	if !ok {
		return
	}
	raw, ok := readMirrorBody(w, r)
	if !ok {
		return
	}
	req, ok := mirror.DecodeUpload(raw)
	if !ok {
		writeBadMirrorBody(w)
		return
	}
	a, f := s.mirror.Upload(r.Context(), link, req, RequestIDFromContext(r.Context()))
	if f != nil {
		writeMirrorFailure(w, r, f)
		return
	}
	if a.Deduped {
		writeJSON(w, http.StatusOK, mirrorStateResponse{State: "deduped"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	c := a.Capability
	writeJSON(w, http.StatusOK, mirrorUploadCapabilityResponse{
		State: "upload", ObjectID: c.ObjectID, URL: c.URL, ExpiresAt: c.ExpiresAt, PartSize: c.PartSize,
	})
}

// mirrorCommit handles POST /v1/mirror/commit.
func (s *Server) mirrorCommit(w http.ResponseWriter, r *http.Request) {
	link, ok := mirrorSyncLink(w, r)
	if !ok {
		return
	}
	raw, ok := readMirrorBody(w, r)
	if !ok {
		return
	}
	req, ok := mirror.DecodeCommit(raw)
	if !ok {
		writeBadMirrorBody(w)
		return
	}
	if f := s.mirror.Commit(r.Context(), link, req, RequestIDFromContext(r.Context())); f != nil {
		writeMirrorFailure(w, r, f)
		return
	}
	writeJSON(w, http.StatusOK, mirrorStateResponse{State: "committed"})
}

// mirrorAbort handles POST /v1/mirror/abort.
func (s *Server) mirrorAbort(w http.ResponseWriter, r *http.Request) {
	link, ok := mirrorSyncLink(w, r)
	if !ok {
		return
	}
	raw, ok := readMirrorBody(w, r)
	if !ok {
		return
	}
	id, ok := mirror.DecodeAbort(raw)
	if !ok {
		writeBadMirrorBody(w)
		return
	}
	if f := s.mirror.Abort(r.Context(), link, id, RequestIDFromContext(r.Context())); f != nil {
		writeMirrorFailure(w, r, f)
		return
	}
	writeJSON(w, http.StatusOK, mirrorStateResponse{State: "released"})
}

// mirrorMediaURLResponse is a read capability for a copied track.
type mirrorMediaURLResponse struct {
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expiresAt"`
	Size      int64     `json:"size"`
	SHA256    string    `json:"sha256"`
}

// mirrorMediaURL handles POST /v1/mirror/media-url, a full token's.
func (s *Server) mirrorMediaURL(w http.ResponseWriter, r *http.Request) {
	raw, ok := readMirrorBody(w, r)
	if !ok {
		return
	}
	req, ok := mirror.DecodeMediaURL(raw)
	if !ok {
		writeBadMirrorBody(w)
		return
	}
	c, f := s.mirror.MediaURL(r.Context(), req, RequestIDFromContext(r.Context()))
	if f != nil {
		writeMirrorFailure(w, r, f)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, mirrorMediaURLResponse{URL: c.URL, ExpiresAt: c.ExpiresAt, Size: c.Size, SHA256: c.SHA256})
}

// mirrorStatusResponse is GET /v1/mirror/status's answer.
type mirrorStatusResponse struct {
	LibraryHold mirrorHoldResponse     `json:"libraryHold"`
	Usage       mirrorUsageResponse    `json:"usage"`
	Bridges     []mirrorBridgeResponse `json:"bridges"`
}

// mirrorHoldResponse is the library hold as the copy's routes read it.
type mirrorHoldResponse struct {
	State   string     `json:"state"`
	Reasons []string   `json:"reasons"`
	Since   *time.Time `json:"since"`
	Epoch   *int64     `json:"epoch"`
}

// mirrorUsageResponse is the copy's verified bytes, each object once, and
// the signer's figures of the plan, null where it gave none.
type mirrorUsageResponse struct {
	VerifiedBytes int64  `json:"verifiedBytes"`
	ReservedBytes *int64 `json:"reservedBytes"`
	QuotaBytes    *int64 `json:"quotaBytes"`
}

// mirrorBridgeResponse is one bridge's copy.
type mirrorBridgeResponse struct {
	BridgeID             string               `json:"bridgeId"`
	VerifiedBytes        int64                `json:"verifiedBytes"`
	Objects              int64                `json:"objects"`
	Files                int64                `json:"files"`
	PendingDeletionBytes int64                `json:"pendingDeletionBytes"`
	Roots                []mirrorRootResponse `json:"roots"`
	LastCommitAt         *time.Time           `json:"lastCommitAt"`
}

// mirrorRootResponse is a root's count of copied files.
type mirrorRootResponse struct {
	Root  string `json:"root"`
	Files int64  `json:"files"`
}

// mirrorStatus handles GET /v1/mirror/status: a sync token sees its own
// bridge's copy, a full token every bridge's.
func (s *Server) mirrorStatus(w http.ResponseWriter, r *http.Request) {
	bridge := ""
	if tok, ok := syncTokenFromContext(r.Context()); ok {
		bridge = tok.BridgeID
	}
	a, f := s.mirror.Status(r.Context(), bridge, RequestIDFromContext(r.Context()))
	if f != nil {
		writeMirrorFailure(w, r, f)
		return
	}
	resp := mirrorStatusResponse{
		LibraryHold: mirrorHoldResponse{State: string(a.Hold.State), Reasons: a.Hold.Reasons},
		Usage:       mirrorUsageResponse{ReservedBytes: a.Signer.ReservedBytes, QuotaBytes: a.Signer.QuotaBytes},
		Bridges:     []mirrorBridgeResponse{},
	}
	if resp.LibraryHold.Reasons == nil {
		resp.LibraryHold.Reasons = []string{}
	}
	if !a.Hold.Since.IsZero() {
		since := a.Hold.Since.UTC()
		resp.LibraryHold.Since = &since
	}
	if a.Hold.Epoch != 0 {
		resp.LibraryHold.Epoch = &a.Hold.Epoch
	}
	for _, u := range a.Bridges {
		b := mirrorBridgeResponse{
			BridgeID: u.BridgeID, VerifiedBytes: u.VerifiedBytes, Objects: u.Objects, Files: u.Files,
			PendingDeletionBytes: u.PendingBytes, Roots: []mirrorRootResponse{},
		}
		for _, root := range u.Roots {
			b.Roots = append(b.Roots, mirrorRootResponse{Root: root.Root, Files: root.Files})
		}
		if u.LastCommitAt != 0 {
			at := time.Unix(0, u.LastCommitAt).UTC()
			b.LastCommitAt = &at
		}
		resp.Usage.VerifiedBytes += u.VerifiedBytes
		resp.Bridges = append(resp.Bridges, b)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, resp)
}

// mirrorRedeemResponse is a redeemed sync code's answer: the sync token,
// which has travelled nowhere before, its id and its bridge.
type mirrorRedeemResponse struct {
	Token    string `json:"token"`
	TokenID  string `json:"tokenId"`
	BridgeID string `json:"bridgeId"`
}

// mirrorRedeem handles POST /v1/mirror/redeem, the home bridge's half of
// its one-time sync code (auth.SyncCodes). Unauthenticated: the code is the
// credential, and the tenant's certificate the trust anchor. The code is
// taken (its file removed) before anything is judged, then the token it
// names is rotated while it carries the hash the code was issued for, so the
// secret a home bridge holds exists nowhere else; every refusal is the same
// 410, on the per-IP limiter POST /v1/pairing/redeem draws from. A pairing
// link's code is no sync code, and a sync code is no pairing code: each
// route takes its own store's alone.
func (s *Server) mirrorRedeem(w http.ResponseWriter, r *http.Request) {
	if s.pairingRateLimiter != nil && !s.pairingRateLimiter.allow(clientIP(r)) {
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusTooManyRequests, "rate_limited",
			"too many redemptions; try again in a few seconds")
		return
	}
	raw, ok := readMirrorBody(w, r)
	if !ok {
		return
	}
	code, ok := mirror.DecodeRedeem(raw)
	if !ok {
		writeError(w, http.StatusBadRequest, "bad_request", `the body must be {"code": "..."}`)
		return
	}
	// The library hold first: a code is spent only while the hold admits.
	if f := s.mirror.HoldRefusal(); f != nil {
		writeMirrorFailure(w, r, f)
		return
	}
	if !auth.ValidSyncCodeShape(code) {
		writeGoneSyncCode(w)
		return
	}
	taken, err := s.syncCodes.Take(code)
	switch {
	case errors.Is(err, auth.ErrSyncCodeInvalid):
		writeGoneSyncCode(w)
		return
	case err != nil:
		writeErrorLog(w, r, http.StatusInternalServerError, "internal", "the bridge could not read its sync codes", err)
		return
	}
	token, tok, err := s.syncTokens.Redeem(taken.TokenID, taken.TokenHash)
	switch {
	case errors.Is(err, auth.ErrNotFound), errors.Is(err, auth.ErrTokenChanged):
		writeGoneSyncCode(w)
		return
	case err != nil:
		writeErrorLog(w, r, http.StatusInternalServerError, "persist_failed", "failed to issue the sync token", err)
		return
	case tok.BridgeID != taken.BridgeID:
		writeGoneSyncCode(w)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, mirrorRedeemResponse{Token: token, TokenID: tok.ID, BridgeID: tok.BridgeID})
}

// writeGoneSyncCode is the one answer to a sync code that cannot be
// redeemed: unknown, spent, expired, or naming a token revoked since.
func writeGoneSyncCode(w http.ResponseWriter) {
	writeError(w, http.StatusGone, "sync_code_invalid",
		"this sync code has expired or was already used; ask for a new one")
}

// mirrorPlanFullResponse is plan_full's body: the envelope, and the signer's
// figures of the plan, each null where it gave none.
type mirrorPlanFullResponse struct {
	Error         string `json:"error"`
	Message       string `json:"message"`
	QuotaBytes    *int64 `json:"quotaBytes"`
	VerifiedBytes *int64 `json:"verifiedBytes"`
	ReservedBytes *int64 `json:"reservedBytes"`
}

// writeMirrorFailure answers a copy route's refusal: each refusal one
// status and code, a library_held with the library's scope, a wait with its
// Retry-After, and the signer's status and code logged alone, never relayed.
func writeMirrorFailure(w http.ResponseWriter, r *http.Request, f *mirror.Failure) {
	if f.SignerStatus != 0 {
		logger.Warn("mirror: the signer refused", "status", f.SignerStatus, "code", f.SignerCode)
	}
	if f.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(f.RetryAfter))
	}
	switch f.Refusal {
	case mirror.RefusalBadRequest:
		writeBadMirrorBody(w)
	case mirror.RefusalLibraryHeld:
		setLibraryScope(w)
		writeError(w, http.StatusForbidden, "library_held",
			"this library is held: its cloud copy serves nothing and takes nothing until the hold is released")
	case mirror.RefusalPolicyUnavailable:
		writeErrorLog(w, r, http.StatusServiceUnavailable, "policy_unavailable",
			"the bridge cannot read a current library hold; ask again later", f.Err)
	case mirror.RefusalPlanFull:
		w.Header().Set(directmedia.HeaderErrorCode, "plan_full")
		writeJSON(w, http.StatusForbidden, mirrorPlanFullResponse{
			Error: "plan_full", Message: "the plan has no room for this file",
			QuotaBytes: f.Plan.QuotaBytes, VerifiedBytes: f.Plan.VerifiedBytes, ReservedBytes: f.Plan.ReservedBytes,
		})
	case mirror.RefusalNotFound:
		writeError(w, http.StatusNotFound, "not_found", "this bridge holds no copy of that file")
	case mirror.RefusalObjectChanged:
		writeError(w, http.StatusPreconditionFailed, "object_changed",
			"the copy holds another version of that file")
	case mirror.RefusalObjectCommitted:
		writeError(w, http.StatusConflict, "object_committed",
			"that object id names an object already committed, which no upload or abort may take; its commit holds only while the file is at its version")
	case mirror.RefusalReservationGone:
		writeError(w, http.StatusGone, "reservation_gone",
			"no upload is open for that object id; upload the file again without it")
	case mirror.RefusalVerificationPending:
		writeError(w, http.StatusConflict, "verification_pending",
			"the upload is not verified yet; commit again after the Retry-After window")
	case mirror.RefusalDigestMismatch:
		writeError(w, http.StatusUnprocessableEntity, "digest_mismatch",
			"the uploaded object is not the file declared; nothing was published")
	case mirror.RefusalRateLimited:
		writeError(w, http.StatusTooManyRequests, "rate_limited",
			"too many requests to the signer; retry after the Retry-After window")
	case mirror.RefusalUnlinked:
		writeError(w, http.StatusGone, "copy_unlinked",
			"this home bridge's link to the copy has ended; link it again with a new sync code")
	case mirror.RefusalMediaUnavailable:
		writeErrorLog(w, r, http.StatusServiceUnavailable, "media_unavailable",
			"the cloud copy cannot be reached now; ask again later", f.Err)
	default:
		writeErrorLog(w, r, http.StatusInternalServerError, "internal", "the bridge encountered an internal error", f.Err)
	}
}
