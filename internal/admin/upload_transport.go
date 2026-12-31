package admin

import (
	"net/http"
	"path"
	"strings"
)

// Upload transport floor.
//
// Two things stand between a chunked upload and the admin server as it is
// configured today, and both are deliberate features that have to be amended
// rather than removed:
//
//  1. csrfGuard 415s any body-bearing mutation whose Content-Type is not
//     application/json (admin.go). It wraps the ENTIRE mux, so it is not a
//     per-route decision — see uploadOctetStreamRoutes below.
//  2. The server sets ReadTimeout: 30s, which caps reading the entire request
//     body. A 200 MB file dies at 30s on anything under ~55 Mbps — see
//     uploadhttp.NewBodyReader.

// uploadOctetStreamRoutes are the (method, path-prefix) pairs permitted to
// carry an application/octet-stream body past csrfGuard.
//
// WHY THIS IS SAFE, and why the shape matters more than it looks:
//
// csrfGuard's Content-Type check is a CORS simple-request defense. The simple
// content types are exactly application/x-www-form-urlencoded,
// multipart/form-data and text/plain — those three can be sent cross-origin
// with no preflight, so a drive-by page can forge them. application/octet-
// stream is NOT one of them, and PUT is not a simple METHOD either, so a
// request matching this allowlist is preflight-forced twice over and the
// bridge answers no preflight.
//
// The corollary is the part to not get wrong later: multipart/form-data must
// stay refused even here. Building the upload as a multipart form would hand
// back precisely the property csrfGuard exists to provide.
//
// The Origin allowlist in csrfGuard is unchanged and still applies.
var uploadOctetStreamRoutes = []struct{ method, prefix string }{
	{http.MethodPut, "/api/upload/sessions/"},
}

// allowsOctetStreamBody reports whether this exact (method, path) may carry an
// application/octet-stream body.
//
// The path must be its own clean form to match, mirroring sessionMiddleware's
// bypass check: a request for /api/upload/sessions/../../settings normalises to
// something outside the prefix, and refusing to match anything that changes
// under path.Clean means a traversal attempt can never reach the relaxed
// content-type branch.
func allowsOctetStreamBody(method, urlPath string) bool {
	if path.Clean(urlPath) != urlPath {
		return false
	}
	for _, rt := range uploadOctetStreamRoutes {
		if method == rt.method && strings.HasPrefix(urlPath, rt.prefix) {
			return true
		}
	}
	return false
}
