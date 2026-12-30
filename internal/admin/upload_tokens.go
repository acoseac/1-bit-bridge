package admin

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"

	"github.com/acoseac/1-bit-bridge/internal/auth"
)

// The console's side of the tokens that can only add music (auth.UploadStore).
// They stand beside the paired devices and are revoked like one, and nothing
// else of a device's is true of them: no expiry, no last use, no pairing code
// to make anew. An id says which file its token is in, so every route that
// takes one asks auth.IsUploadID before it looks anywhere.

// errCodeRevokeOnly refuses a rotate and an expiry of such a token.
const errCodeRevokeOnly = "revoke-only"

// What the console answers about these tokens. A path is in the log's line
// alone, and no sentence names tokens.json, the devices' file.
const (
	errMsgRevokeOnly = "this token can add music to the library and nothing else, and it can only be revoked: " +
		"it has no expiry and no pairing code to make anew"
	errMsgUploadTokensUnreadable = "the tokens that can only add music cannot be read, so the bridge takes none of them " +
		"until their file is whole again, and the bridge's log says why"
	errMsgUploadTokensBusy   = "another program is writing the tokens that can only add music, so try again in a moment"
	errMsgUploadTokensNoLock = "the storage gave no lock for the tokens that can only add music, and they are never " +
		"written without one"
	errMsgUploadTokensNotPermitted = "the bridge is not allowed to write the tokens that can only add music: give the user " +
		"the bridge runs as write access to its data directory, then try again"
	errMsgUploadTokensNotSaved = "the bridge could not save the tokens that can only add music, and the bridge's log says why"
)

// tokenRows is every token the console shows: the paired devices, then the
// tokens that can only add music. devices is how many of the rows are devices.
// An unread error says that the other tokens' file cannot be read, so their
// rows are missing: it is logged here, once an answer, and hides no device.
//
// The Devices page and GET /api/tokens both answer it, so that the two cannot
// drift apart. ExpiresText is as load-bearing as the rest: the template renders
// "never" for an empty one, and `#tokens-body` is never repainted from
// /api/tokens (the only client-side write to `.expires-cell` is the in-session
// echo of the PATCH response). While the page built rows of its own and left
// ExpiresAt out, until 2026-08-06, an expiry set in one session read "never" on
// the next page load, while auth.Store went on enforcing it and the device
// stopped working.
func (s *Server) tokenRows() (rows []tokenRow, devices int, unread error) {
	tokens := s.deps.Auth.List()
	rows = make([]tokenRow, 0, len(tokens))
	for _, t := range tokens {
		rows = append(rows, tokenRow{
			ID: t.ID, Name: t.Name,
			CreatedAt: t.CreatedAt, LastUsedAt: zeroTime(t.LastUsedAt),
			RotatedAt: zeroTime(t.RotatedAt), ExpiresAt: t.ExpiresAt,
			ExpiresText: expiresText(t.ExpiresAt), ClientVersion: t.LastClientVersion,
		})
	}
	uploads, err := s.deps.UploadTokens.List()
	if err != nil {
		logUploadTokensUnread(err)
		return rows, len(tokens), err
	}
	for _, t := range uploads {
		rows = append(rows, uploadTokenRow(t))
	}
	return rows, len(tokens), nil
}

func uploadTokenRow(t auth.UploadToken) tokenRow {
	return tokenRow{ID: t.ID, Name: t.Name, CreatedAt: t.CreatedAt, UploadOnly: true}
}

func logUploadTokensUnread(err error) {
	logger.Error("admin: the upload tokens could not be read", "err", err)
}

// revokeUploadToken is DELETE /api/tokens/{id} for such a token. It takes no
// lock of the console's: the file's own orders every writer, the command
// line's too, and a wait for that one under s.mu would hold up every other
// change made here.
func (s *Server) revokeUploadToken(w http.ResponseWriter, id string) {
	err := s.deps.UploadTokens.Revoke(id)
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, auth.ErrNotFound):
		writeError(w, http.StatusNotFound, errCodeUnknownToken, id)
	default:
		// Asked rather than assumed: out of a file that cannot be read no
		// token works, this one included.
		outcome := "the token was not revoked"
		if _, gone := s.deps.UploadTokens.Get(id); gone == nil {
			outcome += ", and it still works"
		}
		writeUploadTokenFault(w, "revoke", outcome, err)
	}
}

// rotateUploadToken is POST /api/tokens/{id}/rotate for such a token.
func (s *Server) rotateUploadToken(w http.ResponseWriter, id string) {
	if _, ok := s.uploadTokenByID(w, id); ok {
		writeError(w, http.StatusConflict, errCodeRevokeOnly, errMsgRevokeOnly)
	}
}

// patchUploadToken is PATCH /api/tokens/{id} for such a token: an expiry is
// refused, a null that would clear one too, and a change of nothing answers the
// row, as it does for a device.
func (s *Server) patchUploadToken(w http.ResponseWriter, r *http.Request, id string) {
	tok, ok := s.uploadTokenByID(w, id)
	if !ok {
		return
	}
	var req struct {
		ExpiresAt json.RawMessage `json:"expiresAt"`
	}
	if !decodeOptionalJSONBody(w, r, &req) {
		return
	}
	if len(req.ExpiresAt) > 0 {
		writeError(w, http.StatusConflict, errCodeRevokeOnly, errMsgRevokeOnly)
		return
	}
	writeJSON(w, http.StatusOK, uploadTokenRow(tok))
}

// uploadTokenByID is the token id names. Where there is none, or where the file
// cannot be read, it has answered w and says false.
func (s *Server) uploadTokenByID(w http.ResponseWriter, id string) (auth.UploadToken, bool) {
	tok, err := s.deps.UploadTokens.Get(id)
	switch {
	case err == nil:
		return tok, true
	case errors.Is(err, auth.ErrNotFound):
		writeError(w, http.StatusNotFound, errCodeUnknownToken, id)
	default:
		writeUploadTokenFault(w, "lookup", "nothing was changed", err)
	}
	return auth.UploadToken{}, false
}

// writeUploadTokenFault answers a read or a write of these tokens that failed:
// 500 code, saying outcome (what did not happen) and why, with the error itself
// in the log. A file that cannot be read is asked first, since the error of its
// read can be a permission's too.
func writeUploadTokenFault(w http.ResponseWriter, code, outcome string, err error) {
	msg := errMsgUploadTokensNotSaved
	switch {
	case errors.Is(err, auth.ErrUploadTokensUnreadable):
		logUploadTokensUnread(err)
		writeError(w, http.StatusInternalServerError, code, outcome+": "+errMsgUploadTokensUnreadable)
		return
	case errors.Is(err, auth.ErrUploadTokensBusy):
		msg = errMsgUploadTokensBusy
	case errors.Is(err, auth.ErrUploadTokensNoLock):
		msg = errMsgUploadTokensNoLock
	case errors.Is(err, fs.ErrPermission):
		msg = errMsgUploadTokensNotPermitted
	}
	logger.Error("admin: the upload tokens were not saved", "err", err)
	writeError(w, http.StatusInternalServerError, code, outcome+": "+msg)
}
