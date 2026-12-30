package api

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"regexp"

	"github.com/acoseac/1-bit-bridge/internal/directmedia"
	bridgefs "github.com/acoseac/1-bit-bridge/internal/fs"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// POST /v1/media-url (backlog B1004 PR 3c, the plan's §3): where a client
// fetches one representation of a track, from the media host through a
// capability URL (direct) or from this bridge (bridge), as the one resolver
// (internal/directmedia) answers. Served while the resolver was on at
// serve's start, 404 direct_media_not_supported otherwise; its validation is
// serveFile's, in serveFile's order (§3.2), with codes of its own, by helpers
// that decide and write nothing, so every existing route answers as before;
// each refusal is a constant pair the error-table guard reads, and carries
// X-Onebit-Error-Code in every setting (errorCodes).

// The route's codes.
const (
	codeInvalidPath             = "invalid_path"
	codeInvalidVariant          = "invalid_variant"
	codeDirectMediaNotSupported = "direct_media_not_supported"
	codeMediaUnavailable        = "media_unavailable"
	codeFairUseRefused          = "fair_use_refused"
)

// maxMediaURLBody bounds the request's body (§3.1).
const maxMediaURLBody = 4 << 10

// mediaURLVariant is a rendition's id as the route takes it (§3.2).
var mediaURLVariant = regexp.MustCompile(`^[a-z0-9-]{1,128}$`)

// mediaURLDirect and mediaURLBridge are the route's two answers (§3.1).
type mediaURLDirect struct {
	Delivery      string `json:"delivery"`
	URL           string `json:"url"`
	ExpiresAt     string `json:"expiresAt"`
	Size          int64  `json:"size"`
	ObjectVersion string `json:"objectVersion"`
	ETag          string `json:"etag"`
}

type mediaURLBridge struct {
	Delivery string `json:"delivery"`
	Reason   string `json:"reason"`
}

// The body's refusals (readMediaURLBody).
const (
	mediaURLBodyRead = iota
	mediaURLBadBody
	mediaURLBadVariant
)

// mediaURLMethod is the route's twin: every method but POST, in every
// setting, 405 with Allow: POST.
func (s *Server) mediaURLMethod(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Allow", http.MethodPost)
	writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use POST")
}

// mediaURL is POST /v1/media-url: the body; a variant; for the original, the
// routing table before any stat or signer call; the path's one resolution,
// whose absolute path and stat the resolver classifies and sends (§5.8); a
// directory or what is not a file; for a rendition, the download's lookup,
// freshness and sidecar checks; then the resolver's answer.
func (s *Server) mediaURL(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.mediaResolver == nil {
		writeError(w, http.StatusNotFound, codeDirectMediaNotSupported, "this bridge does not resolve direct media")
		return
	}
	path, variant, why := readMediaURLBody(w, r)
	switch why {
	case mediaURLBadBody:
		writeError(w, http.StatusBadRequest, "bad_request",
			"the body must be one JSON object of at most 4 KiB holding a string path, an optional variant and nothing else")
		return
	case mediaURLBadVariant:
		writeError(w, http.StatusBadRequest, codeInvalidVariant, "variant must be null or a rendition id")
		return
	}
	if variant == "" && s.upnpProxyEnabled() {
		rt, err := s.upnpRouting.GetUPnPRouting(r.Context(), path)
		if err != nil {
			writeErrorLog(w, r, http.StatusInternalServerError, "internal", errMsgInternalError, err)
			return
		}
		if rt != nil {
			s.answerMediaURL(w, r, s.mediaResolver.Resolve(r.Context(), directmedia.Ask{Routed: true}))
			return
		}
	}
	abs, info, err := s.resolver.ResolveChecked(path)
	switch {
	case errors.Is(err, bridgefs.ErrBadPath), errors.Is(err, bridgefs.ErrUnknownRoot):
		writeErrorLog(w, r, http.StatusBadRequest, codeInvalidPath, "path is malformed or names no library root", err)
		return
	case errors.Is(err, bridgefs.ErrNotFound):
		writeErrorLog(w, r, http.StatusNotFound, "not_found", bridgefs.ErrNotFound.Error(), err)
		return
	case err != nil:
		writeFileErrorLog(w, r, http.StatusInternalServerError, "internal", "the bridge encountered an internal error", path, err)
		return
	}
	if s.afterResolve != nil {
		s.afterResolve()
	}
	if info.IsDir() || fsutil.NotAFile(info.Mode()) != "" {
		writeError(w, http.StatusBadRequest, codeInvalidPath, "path names a directory or something that is not a file")
		return
	}
	ask := directmedia.Ask{Path: abs, Size: info.Size(), MTimeNs: info.ModTime().UnixNano(), RequestID: RequestIDFromContext(r.Context()),
		ClientVersion: r.Header.Get("X-Client-Version")}
	if variant != "" {
		if !s.renditionServable(w, r, path, info, variant) {
			return
		}
		ask = directmedia.Ask{Rendition: true, Path: abs}
	}
	s.answerMediaURL(w, r, s.mediaResolver.Resolve(r.Context(), ask))
}

// readMediaURLBody decides the request's body and writes nothing: one JSON
// object of at most 4 KiB with nothing after it, holding a string path, an
// optional variant and no other member (a client never names a tenant,
// bucket, key or lifetime), else mediaURLBadBody; then a variant there and
// not null that is not 1 to 128 bytes of [a-z0-9-], a value of another type
// included, mediaURLBadVariant.
func readMediaURLBody(w http.ResponseWriter, r *http.Request) (path, variant string, why int) {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxMediaURLBody))
	var m map[string]json.RawMessage
	if dec.Decode(&m) != nil || m == nil {
		return "", "", mediaURLBadBody
	}
	if _, err := dec.Token(); err != io.EOF {
		return "", "", mediaURLBadBody
	}
	for k := range m {
		if k != "path" && k != "variant" {
			return "", "", mediaURLBadBody
		}
	}
	if raw := m["path"]; len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &path) != nil {
		return "", "", mediaURLBadBody
	}
	if raw, ok := m["variant"]; ok && string(raw) != "null" {
		if raw[0] != '"' || json.Unmarshal(raw, &variant) != nil || !mediaURLVariant.MatchString(variant) {
			return "", "", mediaURLBadVariant
		}
	}
	return path, variant, mediaURLBodyRead
}

// renditionServable is a rendition's checks as a download makes them before
// it serves one, its refusal written where it fails: the lookup and the
// freshness (freshVariant, a stale one's hook told), then its sidecar opened
// as the download opens it and closed. A sidecar gone or not a file is 410
// variant_missing_on_disk with no reap and no event: the route serves none
// of it, so it judges nothing gone (§3.2, step 5).
func (s *Server) renditionServable(w http.ResponseWriter, r *http.Request, path string, info os.FileInfo, variant string) bool {
	rec, why, err := s.freshVariant(r, path, info, variant)
	if why != variantFresh {
		writeVariantRefusal(w, r, why, err)
		return false
	}
	f, _, err := fsutil.OpenAsFile(rec.SidecarPath)
	switch {
	case err == nil:
		_ = f.Close()
		return true
	case fsutil.NotAFileKind(err) != "", errors.Is(err, fs.ErrNotExist):
		writeError(w, http.StatusGone, "variant_missing_on_disk", "sidecar file missing")
	default:
		writeErrorLog(w, r, http.StatusInternalServerError, "internal", "the bridge couldn't open the variant sidecar", err)
	}
	return false
}

// answerMediaURL writes the resolver's answer res: 200 with its delivery,
// or its refusal as a constant pair of the route's, a client gone 499.
func (s *Server) answerMediaURL(w http.ResponseWriter, r *http.Request, res directmedia.Resolution) {
	switch res.Outcome {
	case directmedia.OutcomeDirect:
		c := res.Direct
		writeJSON(w, http.StatusOK, mediaURLDirect{Delivery: "direct", URL: c.URL, ExpiresAt: c.ExpiresAt, Size: c.Size,
			ObjectVersion: c.ObjectVersion, ETag: c.ETag})
	case directmedia.OutcomeBridge:
		writeJSON(w, http.StatusOK, mediaURLBridge{Delivery: "bridge", Reason: res.Reason})
	case directmedia.OutcomeRefused:
		if res.Refusal == directmedia.RefusalLibraryHeld {
			w.Header().Set(directmedia.HeaderErrorScope, directmedia.ScopeLibrary)
			writeError(w, http.StatusForbidden, codeLibraryHeld, "this library is held: no fetch of its music is resolved")
			return
		}
		writeError(w, http.StatusServiceUnavailable, codePolicyUnavailable,
			"the delivery policy that decides this track cannot be read now; ask again later")
	case directmedia.OutcomeInvalidPath:
		writeError(w, http.StatusBadRequest, codeInvalidPath, "the media signer does not take this path as this library's music")
	case directmedia.OutcomeInvalidVariant:
		writeError(w, http.StatusBadRequest, codeInvalidVariant, "the media signer does not take this variant")
	case directmedia.OutcomeFairUse:
		writeError(w, http.StatusForbidden, codeFairUseRefused, "the media signer refuses this library's music")
	case directmedia.OutcomeRateLimited:
		w.Header().Set("Retry-After", res.RetryAfter)
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many capability requests for this library; ask again after Retry-After")
	case directmedia.OutcomeInternal:
		writeError(w, http.StatusInternalServerError, "internal", errMsgInternalError)
	default:
		if clientWentAway(r, res.Err) {
			writeErrorLog(w, r, http.StatusInternalServerError, "internal", errMsgInternalError, res.Err)
			return
		}
		if res.RetryAfter != "" {
			w.Header().Set("Retry-After", res.RetryAfter)
		}
		writeError(w, http.StatusServiceUnavailable, codeMediaUnavailable, "direct delivery cannot be resolved now; ask again later")
	}
}
