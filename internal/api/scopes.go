package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/directmedia"
)

// Token scopes (backlog B1). A full token is an entry of tokens.json, a
// paired device's, and reaches every route it reached before the copy route
// existed; a sync token is a home bridge's (auth.SyncStore, synctokens.json)
// and reaches the copy's upload, commit, abort and status alone. Each route
// of the registry declares the tokens it takes (route.scopes); the gate
// (scopeGate) answers a token outside them 403 forbidden before the route's
// handler runs, so before authed's side effects (the client version it
// records, the device it binds), none of which a sync token ever gets.

// routeScopes is which tokens a route takes. The zero value is a full
// token's route: the restrictive answer is the default, so a route added
// without a choice refuses every sync token.
type routeScopes int

const (
	// scopesFull: a full token alone; a sync token is refused 403.
	scopesFull routeScopes = iota
	// scopesPublic: no token is asked for; the handler reads a bearer, if
	// it reads one, as it always did (/v1/health's two payloads, which give
	// a sync token the public one, and the unauthenticated pairing routes).
	scopesPublic
	// scopesSync: a sync token alone; a full token is refused 403.
	scopesSync
	// scopesSyncOrFull: either.
	scopesSyncOrFull
)

// The gate's refusal of a token outside a route's scopes: the 403 PROTOCOL.md
// reserved for an insufficient scope until the copy route sent it.
const msgForbiddenScope = "this token does not reach this route"

// ctxKeySyncTokenType is the context key's type.
type ctxKeySyncTokenType struct{}

// ctxKeySyncToken carries the sync token the gate admitted.
var ctxKeySyncToken ctxKeySyncTokenType

// syncTokenFromContext is the sync token the gate admitted for the request.
func syncTokenFromContext(ctx context.Context) (auth.SyncToken, bool) {
	t, ok := ctx.Value(ctxKeySyncToken).(auth.SyncToken)
	return t, ok
}

// withSyncToken carries tok in r's context, its id for the write limiter's
// bucket beside it (a bucket of its own, apart from every full token's).
func withSyncToken(r *http.Request, tok auth.SyncToken) *http.Request {
	ctx := context.WithValue(r.Context(), ctxKeySyncToken, tok)
	return r.WithContext(withTokenID(ctx, "sync:"+tok.ID))
}

// scopeGate holds a route to its scopes. While no sync token store is wired
// it changes nothing: every bearer is a full token's or none; nor, for the
// copy's routes, while the copy is off: they answer 404 themselves. With one:
//   - scopesFull: a sync token is refused 403; anything else goes on to the
//     handler's authed, as before.
//   - scopesSync: a sync token goes on, carried in the context; a full token
//     is refused 403, recording nothing; anything else is 401.
//   - scopesSyncOrFull: a sync token goes on carried; anything else goes on
//     to the handler, whose authed takes a full token.
func (s *Server) scopeGate(scopes routeScopes, next http.HandlerFunc) http.HandlerFunc {
	if scopes == scopesPublic {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if s.syncTokens == nil || (s.mirror == nil && marksErrorCodes(r)) {
			next(w, r)
			return
		}
		raw := extractBearer(r)
		tok, isSync := auth.SyncToken{}, false
		if raw != "" {
			tok, isSync = s.syncTokens.Validate(raw)
		}
		switch {
		case isSync && (scopes == scopesSync || scopes == scopesSyncOrFull):
			next(w, withSyncToken(r, tok))
		case isSync:
			writeError(w, http.StatusForbidden, "forbidden", msgForbiddenScope)
		case scopes != scopesSync:
			next(w, r)
		case raw == "":
			writeError(w, http.StatusUnauthorized, "unauthorized", "missing bearer token")
		case s.store != nil && s.store.Holds(raw):
			writeError(w, http.StatusForbidden, "forbidden", msgForbiddenScope)
		default:
			writeError(w, http.StatusUnauthorized, "unauthorized", "invalid bearer token")
		}
	}
}

// syncOrAuthed is a scopesSyncOrFull route's handler: a sync token the gate
// carried goes on as it is, anything else through authed.
func (s *Server) syncOrAuthed(next http.HandlerFunc) http.HandlerFunc {
	full := s.authed(next)
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := syncTokenFromContext(r.Context()); ok {
			next(w, r)
			return
		}
		full(w, r)
	}
}

// errorCodes marks the writer of every request to the copy's routes, in
// every setting, so writeError sets X-Onebit-Error-Code on each of their
// errors: the gate's 401 and 403, the routes' own refusals, their 404 while
// the copy is off, and the recoverer's 500 (the plan's §3.3 mechanism,
// which the hosted routes' PRs share: a request that one of them marks too
// is marked once). It sits outside the request log and forwards the request
// it was handed, so the log's ordering invariant holds.
func (s *Server) errorCodes(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if marksErrorCodes(r) {
			w = &errorCodeMark{ResponseWriter: w}
		}
		next.ServeHTTP(w, r)
	})
}

// marksErrorCodes reports whether r's errors carry X-Onebit-Error-Code: the
// copy's routes, every path below /v1/mirror/.
func marksErrorCodes(r *http.Request) bool {
	return strings.HasPrefix(r.URL.Path, "/v1/mirror/")
}

// errorCodeMark is the mark errorCodes puts on a writer; writeError finds it
// through each writer's Unwrap, as http.ResponseController finds a deadline.
type errorCodeMark struct{ http.ResponseWriter }

func (m *errorCodeMark) Unwrap() http.ResponseWriter { return m.ResponseWriter }

func (m *errorCodeMark) Flush() { _ = m.FlushError() }

// FlushError hands on the flush's error.
func (m *errorCodeMark) FlushError() error {
	return http.NewResponseController(m.ResponseWriter).Flush()
}

// markedForErrorCodes reports whether w, or a writer it wraps, carries the
// mark.
func markedForErrorCodes(w http.ResponseWriter) bool {
	for {
		if _, ok := w.(*errorCodeMark); ok {
			return true
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return false
		}
		w = u.Unwrap()
	}
}

// errorScopeLibrary is X-Onebit-Error-Scope's value on library_held: the
// refusal is the library's, for every track of it (the library hold's
// contract), never one track's.
const errorScopeLibrary = "library"

// setLibraryScope marks a library_held refusal's scope.
func setLibraryScope(w http.ResponseWriter) {
	w.Header().Set(directmedia.HeaderErrorScope, errorScopeLibrary)
}
