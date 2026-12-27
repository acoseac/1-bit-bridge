package admin

import (
	"net/http"
	"regexp"

	"github.com/acoseac/1-bit-bridge/internal/directmedia"
)

// Direct media on the console's two byte routes (backlog B1004 PR 3b, the
// plan's §5.7): with Deps.DirectMedia set, /api/player/audio and
// /api/player/download ask the guard /v1's byte routes ask, after their
// open, mark their errors with X-Onebit-Error-Code, and, where the guard is
// direct media's and not the hosted switch's alone (PR 3h), take a rendition
// id in the alphabet /v1/media-url takes. With it nil they answer as they did.

// mediaVariantIDPattern is a rendition id's alphabet while direct media is
// on (the plan's §3.2), /v1/media-url's: wider than variantIDPattern, the
// console's own, which takes the DSD compact tier's id too since B1845.
var mediaVariantIDPattern = regexp.MustCompile(`^[a-z0-9-]{1,128}$`)

// variantIDPermitted reports whether id may name a rendition here.
func (s *Server) variantIDPermitted(id string) bool {
	if s.deps.DirectMedia.DirectMedia() {
		return mediaVariantIDPattern.MatchString(id)
	}
	return variantIDPattern.MatchString(id)
}

// markErrorCodes marks h's writer while a guard is wired, so the
// console's writeError sets X-Onebit-Error-Code on each error h writes (the
// plan's §3.3); the console's boundary, which answers before any route,
// sets none.
func (s *Server) markErrorCodes(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.deps.DirectMedia != nil {
			w = &errorCodeMark{ResponseWriter: w}
		}
		h(w, r)
	}
}

// errorCodeMark is the mark markErrorCodes puts on a writer, found through
// each writer's Unwrap.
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

// admitPlayerBytes asks the guard of req, after the route's open and
// before any header, on the console's surface: where it refuses the
// refusal is written and ok is false; where it admits, body is the writer
// the route serves through and end is deferred by the route.
func (s *Server) admitPlayerBytes(w http.ResponseWriter, r *http.Request, req directmedia.Request) (body http.ResponseWriter, end func(), ok bool) {
	g := s.deps.DirectMedia
	if g == nil {
		return w, func() {}, true
	}
	req.Surface = directmedia.SurfaceConsole
	d, body, end := g.Admit(w, r, req, nil)
	if d.Refused() {
		writePlayerRefusal(w, d, g.Hosted())
		return nil, nil, false
	}
	return body, end, true
}

// writePlayerRefusal answers a refusal of the guard in the console's
// envelope, with the codes /v1 sends: 403 library_held with the library
// scope for a held library, 503 policy_unavailable otherwise. An <audio>
// element sees only the status. Under the hosted switch the held library's
// words say none of its music is played.
func writePlayerRefusal(w http.ResponseWriter, d directmedia.Decision, hosted bool) {
	switch d.Refusal {
	case directmedia.RefusalLibraryHeld:
		w.Header().Set(directmedia.HeaderErrorScope, directmedia.ScopeLibrary)
		msg := "this library is held: the bridge plays none of its music delivered directly"
		if hosted {
			msg = "this library is held: the bridge plays none of its music"
		}
		writeError(w, http.StatusForbidden, string(directmedia.RefusalLibraryHeld), msg)
	case directmedia.RefusalDirectMediaRequired:
		writeError(w, http.StatusForbidden, string(directmedia.RefusalDirectMediaRequired),
			"this library's music is delivered directly now")
	default:
		writeError(w, http.StatusServiceUnavailable, string(directmedia.RefusalPolicyUnavailable),
			"the bridge cannot read a current delivery policy for this track; try again later")
	}
}
