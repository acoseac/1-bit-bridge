package admin

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/auth"
)

// errCodeUnknownToken is the 404 error code for every token-lifecycle
// handler when the requested token id is absent from the store.
const errCodeUnknownToken = "unknown-token"

// decodeOptionalJSONBody decodes a JSON body into `dst` when one
// is present, treats an empty body as "no fields supplied", and
// surfaces a typed BadRequest on malformed JSON. Replaces the
// `r.ContentLength > 0` guard Gemini flagged on PR #45 — chunked
// requests and transports without a Content-Length header report
// 0 or -1 even when a body is genuinely present, so the old guard
// could silently drop intended fields.
func decodeOptionalJSONBody(w http.ResponseWriter, r *http.Request, dst any) (ok bool) {
	if r.Body == nil {
		return true
	}
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, adminMaxBodyBytes)).Decode(dst)
	if err == nil || errors.Is(err, io.EOF) {
		return true
	}
	writeError(w, http.StatusBadRequest, "bad-json", err.Error())
	return false
}

// --- POST /api/tokens/{id}/rotate ---
//
// Replaces the raw bytes of an existing token. ID, Name, CreatedAt
// stay; Hash + RotatedAt change; previous raw stops validating
// immediately. Returns the new raw token + a fresh pair URL/QR
// suitable for the device-holder to re-scan.
//
// The shape mirrors `apiTokensMint` so the admin JS can reuse the
// post-mint UI flow (display raw, render QR, wait for the user to
// confirm they pasted/scanned). Rotation is idempotent in terms of
// row identity but produces a fresh secret on every call.
func (s *Server) apiTokensRotate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if auth.IsUploadID(id) {
		s.rotateUploadToken(w, id)
		return
	}
	cfg := s.deps.CfgHolder.Load()

	// Optional body for a re-pair URL override — mirrors apiTokensMint.
	// Empty / absent body falls back to the operator-default URL the
	// listener advertises.
	var req struct {
		URL string `json:"url"`
	}
	if !decodeOptionalJSONBody(w, r, &req) {
		return
	}
	url, refusal := resolvePairingURL(cfg, req.URL)
	if refusal != "" {
		writeError(w, http.StatusBadRequest, "pairing-url", refusal)
		return
	}
	req.URL = url
	// The QR's endpoint list is read before the console's lock and the
	// rotation (pairingEndpoints): a request that ends while it waits
	// rotates nothing, and nobody reads an answer.
	eps, err := s.pairingEndpoints(r.Context(), cfg)
	if err != nil {
		return
	}

	s.lockPairingWrite()
	defer s.mu.Unlock()
	// A request whose context has ended when the lock is held rotates
	// nothing (backlog B997's second round): it may have waited here behind
	// another pairing write, or come down a path that reads no endpoint list.
	// Nobody reads an answer.
	if r.Context().Err() != nil {
		return
	}

	rawToken, tok, err := s.deps.Auth.Rotate(id)
	if err != nil {
		if errors.Is(err, auth.ErrNotFound) {
			writeError(w, http.StatusNotFound, errCodeUnknownToken, id)
			return
		}
		writeTokenStoreFault(w, "rotate", "the token was not rotated, and the secret it has still works", err)
		return
	}

	// Bake the fingerprint the device will actually capture when it dials
	// req.URL (public-domain LE cert for a public dial URL, self-signed
	// otherwise) so the iOS first-contact pin check can't reject pairing.
	fp := pairFingerprint(req.URL, s.deps.Fingerprint, s.deps.FingerprintForHost)
	// A fresh code replaces the one the token's previous QR carried
	// (pairingcode.Store keeps one live code per token), so the old QR
	// has nothing left to redeem, as its token has nothing left to use.
	alternates := ensurePrimaryFirst(req.URL, pairAlternates(req.URL, cfg, eps))
	pairURL := buildPairURL(req.URL, rawToken, s.pairingCodeFor(tok), fp, cfg.LibraryName, alternates)
	qrData, err := qrDataURL(pairURL)
	if err != nil {
		// QR render failures don't block the rotate — operator can
		// still hand the raw token over manually.
		qrData = ""
	}
	writeJSON(w, http.StatusOK, pairResult{
		RawToken:    rawToken,
		ID:          tok.ID,
		Name:        tok.Name,
		Fingerprint: fp,
		URL:         req.URL,
		PairURL:     pairURL,
		Alternates:  alternates,
		QRDataURL:   qrData,
	})
}

// --- PATCH /api/tokens/{id} ---
//
// Updates lifecycle fields on a token without invalidating its raw
// bytes. Currently the only mutable field is `expiresAt`:
//
//	{ "expiresAt": "2026-12-31T23:59:00Z" }   // set
//	{ "expiresAt": null }                      // clear
//
// Other fields are reserved for future lifecycle work (e.g. a
// human-editable Name). A request with no recognized field is a
// no-op and returns 200 with the unchanged row — surfaces a clean
// "request acknowledged" rather than treating it as an error.
//
// Mutations go through the admin Server's mutex so a concurrent
// mint / revoke can't interleave a half-applied edit.
func (s *Server) apiTokensSetLifecycle(w http.ResponseWriter, r *http.Request) {
	s.setTokenLifecycle(w, r, s.deps.Auth.SetExpiry)
}

// setTokenLifecycle is apiTokensSetLifecycle over setExpiry, the token store's
// SetExpiry in production, so a test can hand it an answer the store does not
// give yet (B1041).
func (s *Server) setTokenLifecycle(w http.ResponseWriter, r *http.Request,
	setExpiry func(id string, exp *time.Time) (auth.Token, error)) {
	id := r.PathValue("id")
	if auth.IsUploadID(id) {
		s.patchUploadToken(w, r, id)
		return
	}

	// `*string` for expiresAt because the JSON null vs absent
	// distinction matters: null = clear; absent = no change. A
	// pointer to the parsed time would lose the absent-vs-null
	// signal post-decode.
	var req struct {
		ExpiresAt json.RawMessage `json:"expiresAt"`
	}
	if !decodeOptionalJSONBody(w, r, &req) {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if len(req.ExpiresAt) > 0 {
		var exp *time.Time
		if string(req.ExpiresAt) != "null" {
			var t time.Time
			if err := json.Unmarshal(req.ExpiresAt, &t); err != nil {
				writeError(w, http.StatusBadRequest, "bad-expires-at",
					"expiresAt must be RFC3339 timestamp or null: "+err.Error())
				return
			}
			exp = &t
		}
		tok, err := setExpiry(id, exp)
		if err != nil {
			if errors.Is(err, auth.ErrNotFound) {
				writeError(w, http.StatusNotFound, errCodeUnknownToken, id)
				return
			}
			if errors.Is(err, auth.ErrSenderQualificationRequired) {
				writeError(w, http.StatusForbidden, "sender_qualification_required",
					"token "+id+": current bearer requires sender qualification")
				return
			}
			writeTokenStoreFault(w, "set-expiry", "the token's expiry was not changed", err)
			return
		}
		writeJSON(w, http.StatusOK, tokenRow{
			ID:         tok.ID,
			Name:       tok.Name,
			CreatedAt:  tok.CreatedAt,
			LastUsedAt: zeroTime(tok.LastUsedAt),
			RotatedAt:  zeroTime(tok.RotatedAt),
			ExpiresAt:  tok.ExpiresAt,
		})
		return
	}

	// No recognized fields — no-op; return current row state.
	// `Get` is an O(N) lookup like `List`+filter, but doesn't
	// allocate the slice copy for every other token in the store.
	t, err := s.deps.Auth.Get(id)
	if err != nil {
		if errors.Is(err, auth.ErrNotFound) {
			writeError(w, http.StatusNotFound, errCodeUnknownToken, id)
			return
		}
		writeError(w, http.StatusInternalServerError, "lookup", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, tokenRow{
		ID:         t.ID,
		Name:       t.Name,
		CreatedAt:  t.CreatedAt,
		LastUsedAt: zeroTime(t.LastUsedAt),
		RotatedAt:  zeroTime(t.RotatedAt),
		ExpiresAt:  t.ExpiresAt,
	})
}
