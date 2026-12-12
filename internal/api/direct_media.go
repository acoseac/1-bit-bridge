package api

import (
	"net/http"

	"github.com/acoseac/1-bit-bridge/internal/directmedia"
)

// Direct media on the API's byte routes (backlog B1004 PR 3b): serve hands
// the guard over while directMedia.enabled or directMedia.hostedTenant (PR
// 3h) is on at its start, and only then does any of this run; with both off
// /v1/read and /v1/download answer as before, byte for byte.

// The byte routes' refusals of direct media, constant pairs the error-table
// guard reads.
const (
	codeLibraryHeld         = "library_held"
	codeDirectMediaRequired = "direct_media_required"
	codePolicyUnavailable   = "policy_unavailable"
)

// WithDirectMedia hands the byte routes the guard (internal/directmedia):
// each original, rendition and routed track is classified, counted and, for
// the eligible class (under the hosted switch every class but a routed
// track's), held to the library hold; every error /v1/read and /v1/download
// write carries X-Onebit-Error-Code. Nil leaves them as they were. Where the
// config the server was built with, serve's boot snapshot, has the resolver
// on (B1004 PR 3c), it also makes POST /v1/media-url's resolver over the same
// guard and facts, and the signer's client, once, only where every
// direct-media setting can run: signerUID is then set and valid.
func (s *Server) WithDirectMedia(g *directmedia.Guard) *Server {
	s.directMedia, s.mediaResolver = g, nil
	cfg := s.cfgHolder.Load()
	if !g.DirectMedia() || cfg.DirectMediaResolver() != "on" {
		return s
	}
	var signer *directmedia.Signer
	if len(cfg.DirectMediaCannotRun()) == 0 {
		signer = &directmedia.Signer{Socket: cfg.DirectMedia.SignerSocket, UID: *cfg.DirectMedia.SignerUID}
	}
	s.mediaResolver = directmedia.NewResolver(g, signer, cfg.DirectMedia.CapabilityHost)
	return s
}

// MediaResolver is POST /v1/media-url's resolver, nil while the resolver was
// off at serve's start: serve's console doctor asks the signer's health
// through it.
func (s *Server) MediaResolver() *directmedia.Resolver { return s.mediaResolver }

// errorCodes marks the writer of every /v1/media-url request in every
// setting, and of every /v1/read and /v1/download request while a guard is
// wired, so writeError sets X-Onebit-Error-Code on each of their errors,
// authed's 401, the twin's 405 and the recoverer's 500 included (the plan's
// §3.3). It sits outside the request log and forwards the request it was
// handed, so the log's ordering invariant holds; every other request is
// served the writer it came with.
func (s *Server) errorCodes(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		byteRoute := r.URL.Path == "/v1/read" || r.URL.Path == "/v1/download"
		if r.URL.Path == "/v1/media-url" || (byteRoute && s.directMedia != nil) {
			w = &errorCodeMark{ResponseWriter: w}
		}
		next.ServeHTTP(w, r)
	})
}

// errorCodeMark is the mark errorCodes puts on a writer; writeError finds
// it through each writer's Unwrap, as http.ResponseController finds a
// deadline.
type errorCodeMark struct{ http.ResponseWriter }

func (m *errorCodeMark) Unwrap() http.ResponseWriter { return m.ResponseWriter }

func (m *errorCodeMark) Flush() { _ = m.FlushError() }

// FlushError hands on the flush's error, which the library hold's guard reads.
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

// admitDirectMedia asks the guard of req, after the route's open and
// before any header. Where it refuses, the refusal is written and ok is
// false; where it admits, body is the writer the route serves through and
// end is deferred by the route. With no guard wired, w is served as it is.
func (s *Server) admitDirectMedia(w http.ResponseWriter, r *http.Request, req directmedia.Request) (body http.ResponseWriter, end func(), ok bool) {
	if s.directMedia == nil {
		return w, func() {}, true
	}
	req.Surface = directmedia.SurfaceV1
	d, body, end := s.directMedia.Admit(w, r, req, func() { markCut(w) })
	if d.Refused() {
		writeDirectMediaRefusal(w, d, s.directMedia.Hosted())
		return nil, nil, false
	}
	return body, end, true
}

// writeDirectMediaRefusal answers a refusal of the guard: 403 library_held
// with the library scope for a held library, 403 direct_media_required for
// an app below the cutoff, and 503 policy_unavailable for the rest, each
// carrying X-Onebit-Error-Code through the route's mark. Under the hosted
// switch the held library's words say none of its music is served.
func writeDirectMediaRefusal(w http.ResponseWriter, d directmedia.Decision, hosted bool) {
	switch d.Refusal {
	case directmedia.RefusalLibraryHeld:
		w.Header().Set(directmedia.HeaderErrorScope, directmedia.ScopeLibrary)
		msg := "this library is held: the bridge serves none of its music delivered directly"
		if hosted {
			msg = "this library is held: the bridge serves none of its music"
		}
		writeError(w, http.StatusForbidden, codeLibraryHeld, msg)
	case directmedia.RefusalDirectMediaRequired:
		writeError(w, http.StatusForbidden, codeDirectMediaRequired,
			"this library's music is delivered directly now: update the app")
	default:
		writeError(w, http.StatusServiceUnavailable, codePolicyUnavailable,
			"the bridge cannot read a current delivery policy for this track; ask again later")
	}
}

// markCut marks the request log's writer under w: the response the hold cut
// is recorded once, as cut, and never as a completed download.
func markCut(w http.ResponseWriter) {
	for {
		if sw, ok := w.(*statusWriter); ok {
			sw.cut = true
			return
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		w = u.Unwrap()
	}
}

// relayStripWriter is the writer a routed track's relay goes through while
// a guard is wired: an upstream's X-Onebit-Error-Code and
// X-Onebit-Error-Scope are taken off its relayed answer, its status and
// body kept, so a client never reads an upstream's library hold as this
// bridge's. internal/upnpproxy, which DLNA shares, relays as it always did.
type relayStripWriter struct {
	http.ResponseWriter
	wrote bool
}

func (w *relayStripWriter) WriteHeader(code int) {
	if !w.wrote {
		w.wrote = true
		h := w.Header()
		h.Del(directmedia.HeaderErrorCode)
		h.Del(directmedia.HeaderErrorScope)
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *relayStripWriter) Write(b []byte) (int, error) {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(b)
}

func (w *relayStripWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *relayStripWriter) Flush() { _ = http.NewResponseController(w.ResponseWriter).Flush() }
