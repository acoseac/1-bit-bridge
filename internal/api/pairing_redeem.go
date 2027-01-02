package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/pairingcode"
)

// PairingCodeTaker redeems the one-time code a pairing link carries, with
// the token ID and hash it was issued for. *pairingcode.Store satisfies it.
type PairingCodeTaker interface {
	Take(code string) (tokenID, tokenHash string, ok bool)
}

// pairingRedeemMaxBodyBytes caps the body: a 43-character code in a
// one-field JSON object.
const pairingRedeemMaxBodyBytes = 1024

// pairingRedeemRequest is the POST /v1/pairing/redeem body.
type pairingRedeemRequest struct {
	Code string `json:"code"`
}

// pairingRedeemResponse is the 200 body: the device's bearer token, which
// has never travelled in a link, and its ID.
type pairingRedeemResponse struct {
	Token   string `json:"token"`
	TokenID string `json:"tokenId"`
}

// pairingRedeem handles POST /v1/pairing/redeem, the app's half of the
// pairing link's one-time code (internal/pairingcode; the 2026-09-23
// audit's H1). Unauthenticated: the code IS the credential, and the TLS pin
// the link carries is the trust anchor, as for POST /v1/pairing/requests.
//
// The code is taken (removed) before anything else is decided, then the
// token it names is ROTATED: the device receives a fresh secret for the
// same token record (its name, ID and history), and the secret the link
// carried stops validating in the same commit. So a copy of the link is
// dead once the real device has paired, and if a copy is redeemed first,
// the real device's redemption fails where the user can see it.
//
// The rotation is RotateIfHash: it happens only while the token still
// carries the hash it had when the code was issued (B160). A rotation in
// the console drops the token's code (pairingcode.Store.Issue), but `bridge
// token rotate` is another process and cannot; without the check, its old
// QR's code rotated the token again, handing whoever held that QR a working
// secret, and the secret the CLI printed stopped validating.
//
// Every refusal of a code (unknown, used, expired, or naming a token the
// operator revoked or rotated since) is the same answer, so the endpoint
// answers nothing about which codes exist. Only refusals are limited, by an
// allowance of this route's own (refuseRedemption): the code is looked up
// whatever an address has used up, and a good one pairs.
func (s *Server) pairingRedeem(w http.ResponseWriter, r *http.Request) {
	if s.pairingCodes == nil {
		writeError(w, http.StatusNotFound, "pairing_code_not_supported",
			"this bridge does not issue pairing codes")
		return
	}
	var req pairingRedeemRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, pairingRedeemMaxBodyBytes)).Decode(&req); err != nil {
		s.refuseRedemption(w, r, http.StatusBadRequest, "bad_request", "body must be {\"code\": \"...\"}", err)
		return
	}
	if !pairingcode.ValidShape(req.Code) {
		s.refuseRedemption(w, r, http.StatusBadRequest, "bad_request", "code must be the 43-character pairing code", nil)
		return
	}
	tokenID, tokenHash, ok := s.pairingCodes.Take(req.Code)
	if !ok {
		s.refuseGoneCode(w, r)
		return
	}
	raw, tok, err := s.store.RotateIfHash(tokenID, tokenHash)
	if errors.Is(err, auth.ErrNotFound) || errors.Is(err, auth.ErrTokenChanged) {
		s.refuseGoneCode(w, r)
		return
	}
	if err != nil {
		writeErrorLog(w, r, http.StatusInternalServerError, "persist_failed", "failed to issue the device's token", err)
		return
	}
	// Rotate keeps ExpiresAt, and Validate refuses a token past it, so
	// handing over the fresh secret of an expired token would pair a
	// device that is refused on its first request. Answer as for any
	// other code that cannot be redeemed; the link's token was dead
	// already, so the rotation cost nothing.
	if tok.ExpiresAt != nil && !tok.ExpiresAt.IsZero() && time.Now().After(*tok.ExpiresAt) {
		s.refuseGoneCode(w, r)
		return
	}
	writeJSON(w, http.StatusOK, pairingRedeemResponse{Token: raw, TokenID: tok.ID})
}

// refuseGoneCode refuses a code that cannot be redeemed, whichever reason it
// has: the caller is told none.
func (s *Server) refuseGoneCode(w http.ResponseWriter, r *http.Request) {
	s.refuseRedemption(w, r, http.StatusGone, "pairing_code_invalid",
		"this pairing code has expired or was already used; make a new pairing QR in the bridge console", nil)
}

// refuseRedemption is the one way this route refuses a caller. A refusal
// takes one from the address's allowance, and with none left every refusal is
// the same 429, so a code whose token is gone is never answered otherwise
// than one that never was. Nothing else draws from that allowance: not a code
// that pairs, and not a 500, which is the bridge's own failure.
func (s *Server) refuseRedemption(w http.ResponseWriter, r *http.Request, status int, code, message string, err error) {
	if !s.redeemRateLimiter.allow(clientIP(r)) {
		writePairingRateLimited(w)
		return
	}
	writeErrorLog(w, r, status, code, message, err)
}
