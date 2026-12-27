package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	bridgefs "github.com/acoseac/1-bit-bridge/internal/fs"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// UpscaleEnqueuer is the interface POST /v1/upscale uses to hand
// off a track or folder of tracks to the long-lived transcode
// worker pool. Mirrors the api package's other "feature glue"
// interfaces (ManifestProvider, MBIDProbe, VariantStore) so the
// api package doesn't import internal/transcode directly.
//
// The cmd/bridge wiring constructs an adapter that wraps a
// transcode.Pool, on every bridge. Nil-safe: when WithUpscaleEnqueuer
// wasn't called (a test harness), the handler returns 503
// `upscale_disabled`, as it does while the live upscale gate is closed
// (the flag off, or no usable sox), which it reads first.
//
// `libraryRelativePath` is the wire-shape path the manifest
// emits and that iOS sends back. The adapter resolves it to an
// absolute on-disk path via `bridgefs.Resolver` (canonical
// resolution — handles single-root + multi-root layouts
// uniformly), stat()s the source for freshness fields, and
// hands a `transcode.JobSpec` to the Pool.
//
// Errors:
//   - `ErrUpscaleQueueFull` (typed): all queue slots taken;
//     handler returns 503 `queue_full`.
//   - `ErrUpscaleSourceMissing` (typed): the path resolves but
//     stat fails; handler counts as "rejected" with a clear
//     log line. Not a 5xx because a missing source is a
//     scanner-reconciliation issue, not a server fault.
//   - `ErrUpscaleIneligible` (typed): the source fails the
//     kind's gate (a DSD source for `upscale`, or for
//     `optimize` / `pcm` while the DSD-render caps are off; a
//     non-DSD source for `pcm`; already at/above target rate;
//     a fresh sidecar already cached). Counted as "rejected"
//     silently — the user can't take action.
//   - `ErrUpscaleNoRoom` (typed): a volume the rendition would be
//     written on has no room for it. Counted as "rejected", with one
//     Warn per request.
//   - any other error: treated as a server fault; the handler
//     logs and counts as rejected.
type UpscaleEnqueuer interface {
	EnqueueOne(libraryRelativePath string) error

	// EnqueueOptimize is the CarPlay-targeted parallel path:
	// downsamples hi-res PCM sources to 16-bit / 44.1 or 48 kHz
	// (family-preserving). Same error taxonomy as EnqueueOne —
	// ErrUpscaleQueueFull / ErrUpscaleSourceMissing /
	// ErrUpscaleIneligible — so the handler's switch arm reuses
	// without branching. Always-present on the interface so the
	// handler can route on `UpscaleRequest.Kind` without a
	// downcast / capability probe.
	EnqueueOptimize(libraryRelativePath string) error

	// EnqueuePCMRender is the faithful DSD → PCM rendition
	// (`pcm-v2-<176400|192000>-24`): a DSD source decimated once on
	// the bridge for a wired DAC that cannot take the file's DSD rate.
	// Same error taxonomy; a non-DSD source is ErrUpscaleIneligible.
	// Always-present on the interface for the same routing reason as
	// EnqueueOptimize — the kind gate (dsdRender) runs in the handler.
	EnqueuePCMRender(libraryRelativePath string) error
}

// redactWalkErr returns walkErr's message with the absolute host
// filesystem path stripped when walkErr is *os.PathError —
// PathError's default Error() formatter is "<op> <path>: <reason>",
// which would leak "/Users/.../music/..." into either log records
// or wire responses. docs/privacy.html commits that absolute paths
// are neither logged nor sent over the wire; this is the canonical
// strip used by both egress channels in the upscale walk-error
// branch (Greptile rounds 1+2 on PR #185). Falls through to the
// raw Error() when walkErr isn't a PathError.
func redactWalkErr(walkErr error) string {
	var pathErr *os.PathError
	if errors.As(walkErr, &pathErr) {
		return pathErr.Op + ": " + pathErr.Err.Error()
	}
	return walkErr.Error()
}

// ErrUpscaleSourceMissing is returned by EnqueueOne when the
// resolved source path doesn't exist on disk. Distinguished
// from ErrUpscaleQueueFull so the handler can report it
// separately in `rejected` counts and so tests can assert
// the typed branch.
var ErrUpscaleSourceMissing = errors.New("upscale source path missing on disk")

// ErrUpscaleIneligible is returned by EnqueueOne when the
// source is DSD, already above the target rate, or otherwise
// not a candidate for upscaling. Silent rejection — the user
// has no remediation, so we don't surface it in the wire
// response beyond the rejected count.
var ErrUpscaleIneligible = errors.New("upscale source is ineligible")

// ErrUpscaleNoRoom is returned by the enqueue methods when a volume the
// rendition would be written on has no room for it: the variants volume
// for the projected rendition, or a DSD render's scratch volume for its
// Stage A intermediate. The batch and the auto-optimize sweep make the same
// check before they queue; nothing is queued. Counted as rejected, with one
// log line per request (an operator can free space; the client cannot).
var ErrUpscaleNoRoom = errors.New("not enough free space for the rendition")

// UpscaleRequest is the wire shape POST /v1/upscale accepts.
// `path` may be a track file or a folder; the handler stat()s
// to decide. Folder requests recursively enqueue every regular
// file under the folder; the enqueuer's per-track eligibility
// check filters non-PCM / already-at-target / already-cached
// candidates.
//
// `kind` discriminates upscale (default, "" or "upscale" — full
// back-compat for pre-v1.x iOS clients that omit the field) from
// optimize (CarPlay-targeted downsample, "optimize"). The handler
// routes per-candidate without changing the rest of the request
// shape — additive wire change, no ProtocolVersion bump.
type UpscaleRequest struct {
	Path string `json:"path"`
	Kind string `json:"kind,omitempty"`
}

// UpscaleResponse is the wire shape POST /v1/upscale returns
// on 202 Accepted.
//
//   - `enqueued`: number of jobs that successfully landed on the
//     worker pool's queue.
//   - `rejected`: number of candidates that were considered but
//     not queued (queue full, ineligible, source missing).
//   - `eligible`: total number of regular files the handler
//     considered (folder walk surface).
//   - `queueFull`: true when at least one rejection was due to
//     queue capacity (vs. eligibility / missing-source). iOS
//     surfaces this in the toast so the user knows to retry.
//
// When `enqueued == 0 && queueFull`, the handler returns
// 503 `queue_full` instead of 202 — every candidate that was
// eligible bounced.
type UpscaleResponse struct {
	Enqueued  int  `json:"enqueued"`
	Rejected  int  `json:"rejected,omitempty"`
	Eligible  int  `json:"eligible,omitempty"`
	QueueFull bool `json:"queueFull,omitempty"`
}

// upscaleMaxBodyBytes caps the POST /v1/upscale and POST
// /v1/upscale/batch request bodies. Both are tiny {path, kind} shapes;
// 64 KiB leaves generous headroom for any future field while keeping a
// runaway client bounded (every other body-bearing public handler is
// capped the same way).
const upscaleMaxBodyBytes = 64 << 10

// refuseUpscaleMutationInDemoMode guards the four upscale MUTATION
// endpoints (request / batch submit / batch cancel / variant delete) in
// the demo posture. Unlike the user-data features — whose stores are
// simply unwired in demo mode, yielding feature-off 404s — upscaling is
// deliberately ALLOWED to be enabled on a demo bridge (it serves
// pre-generated + auto-optimized variants and advertises the features),
// so the mutation surface needs its own refusal: every bearer on a demo
// bridge is effectively public, and an open batch endpoint would let
// anyone burn the host's CPU. The operator generates variants via the
// loopback admin console's Library Inspector, which doesn't route
// through these handlers. Returns true when the request was refused.
func (s *Server) refuseUpscaleMutationInDemoMode(w http.ResponseWriter) bool {
	if !s.demoMode {
		return false
	}
	writeError(w, http.StatusForbidden, "demo_read_only",
		"this demo bridge is read-only — upscale requests are disabled")
	return true
}

// folderWalkPath is where a folder request's walk starts: abs, unless the
// folder is a library root, which is walked through when it is a link to a
// directory (or a Windows junction), as the scanner walks it
// (fsutil.WalkableRoot). Walked as the link, the root was one entry that is
// not a directory, and the request's only candidate was the folder itself.
// Only a root is followed: the scanner indexes nothing behind a link to a
// directory below one, so there is nothing there to enqueue.
//
// walkableRootForTest, when a test sets it, stands in for WalkableRoot. A
// root whose walk cannot start after the resolve has stat'ed it as a
// directory (a link chain the separator does not enter, a mount that went
// away in between) has no fixture these tests can build (backlog B435).
func (s *Server) folderWalkPath(libraryRel, abs string) (string, error) {
	if _, suffix, err := s.resolver.SplitRoot(libraryRel); err != nil || suffix != "" {
		return abs, nil
	}
	if s.walkableRootForTest != nil {
		return s.walkableRootForTest(abs)
	}
	return fsutil.WalkableRoot(abs)
}

// leadsToItsRoot reports whether libraryRel names something below its library
// root and still resolved to abs, that root itself. Windows drops the blanks
// and dots a path ends in, so there a folder called by blanks alone, which it
// cannot keep, would be the whole library (B1841). No other path does it: the
// resolver refuses `..`, and a path of slashes and single dots names nothing.
func (s *Server) leadsToItsRoot(libraryRel, abs string) bool {
	root, suffix, err := s.resolver.SplitRoot(libraryRel)
	if err != nil || suffix == "" {
		return false
	}
	rootAbs, err := filepath.Abs(root)
	return err == nil && rootAbs == abs
}

func (s *Server) upscaleRequest(w http.ResponseWriter, r *http.Request) {
	if s.refuseUpscaleMutationInDemoMode(w) {
		return
	}
	// TWO gates, and the second one is the load-bearing half.
	//
	// The nil check alone used to be the whole gate, because the wiring
	// only built the enqueuer when the feature was active. Since the
	// always-construct-never-stop conversion the adapter is ALWAYS
	// non-nil, so nil-ness stopped meaning anything and this mutation
	// path answered on a bridge whose /v1/health says upscaleEnabled:
	// false — enqueuing real sox jobs that write track_variants rows and
	// sidecars, with no disk floor (that guard lives only in the sweeper
	// and Coordinator.Submit). upscale.enabled defaults to FALSE, so
	// that was every stock bridge.
	//
	// upscaleActive() is the same live predicate that drives
	// /v1/health.upscaleEnabled and the manifest variant gate, which is
	// what keeps one answer across the whole surface.
	//
	// Logged at Warn rather than refused silently: an operator whose
	// deployment was relying on the ungated path gets a reason in the
	// journal instead of a bare 503.
	if s.upscaleEnqueuer == nil || !s.upscaleActive() {
		logger.Warn("upscale request refused: the feature is not active",
			"reason", "upscale.enabled is false or sox is unusable")
		writeError(w, http.StatusServiceUnavailable, errCodeUpscaleDisabled, errMsgUpscalingNotEnabled)
		return
	}
	defer r.Body.Close()
	var req UpscaleRequest
	// 64 KiB cap: the body is a tiny {path, kind} shape; every other
	// body-bearing public handler is capped, and an authed-but-
	// misbehaving client shouldn't be able to stream arbitrary bytes
	// into server memory.
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, upscaleMaxBodyBytes)).Decode(&req); err != nil {
		writeErrorLog(w, r, http.StatusBadRequest, "bad_request",
			"request body must be JSON", err)
		return
	}
	// Normalise to forward-slash form before any path math. The
	// wire protocol explicitly requires forward slashes, but a
	// Windows iOS client (none today, defensive) or a hand-
	// crafted curl from a Windows admin could submit
	// backslashes that would survive the resolver's tolerance
	// only to land at `path.Join` below in unexpected shapes.
	// Cheap defensive normalisation (Gemini medium on PR #109).
	// Nothing is trimmed: a blank is part of the name it stands in,
	// and without it `Live ` was its neighbour `Live` (B1841).
	libraryRel := strings.ReplaceAll(req.Path, `\`, "/")
	if libraryRel == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "path is required")
		return
	}
	// Route by kind BEFORE resolving the path or walking the folder.
	// Both remaining checks — the unknown-kind 400 and the optimize
	// feature gate — depend only on the decoded body, and a request that
	// is going to be refused should not first cost a full recursive
	// WalkDir over whatever directory it named. (CodeRabbit, PR #852.)
	//
	// Empty / "upscale" → legacy upscale path (back-compat with pre-v1.x
	// iOS clients that omit the field). "optimize" → CarPlay-targeted
	// downsample. Unknown strings reject with a 400, so a future kind the
	// server doesn't know about cannot silently downgrade to upscale.
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	switch kind {
	case "", "upscale":
		// ok
	case "optimize":
		// The optimize KIND has its own flag on top of the master
		// toggle. carPlayOptimizeEnabled is already AND-gated on
		// upscaleActive by the wiring layer (see its field docs), so
		// optimize is a strict subset of what the master check allows
		// and this can only ever refuse MORE, never contradict it.
		if s.carPlayOptimizeEnabled == nil || !s.carPlayOptimizeEnabled() {
			logger.Warn("optimize request refused: the CarPlay optimize kind is not active")
			writeError(w, http.StatusServiceUnavailable, errCodeUpscaleDisabled, errMsgUpscalingNotEnabled)
			return
		}
	case "pcm":
		// The faithful DSD → PCM rendition. Gated on the SAME live
		// predicate the `dsdRender` health flag reads, BEFORE path
		// resolution: a client asking for a kind this bridge does not
		// advertise gets 503, never a 404 that leaks whether the path
		// exists, and never a folder walk it is about to be refused.
		if !s.dsdRenderActive() {
			logger.Warn("pcm render request refused: DSD → PCM renditions are not active")
			writeError(w, http.StatusServiceUnavailable, errCodeUpscaleDisabled, errMsgUpscalingNotEnabled)
			return
		}
	default:
		writeError(w, http.StatusBadRequest, "bad_request",
			"unknown kind: "+req.Kind+` (expected "upscale", "optimize" or "pcm")`)
		return
	}

	abs, info, err := s.resolver.ResolveChecked(libraryRel)
	if err == nil && s.leadsToItsRoot(libraryRel, abs) {
		err = bridgefs.ErrNotFound
	}
	if err != nil {
		// Same error mapping as serveFile — keeps the 400/404
		// surface consistent across all path-validating
		// endpoints.
		switch {
		case errors.Is(err, bridgefs.ErrBadPath):
			writeError(w, http.StatusBadRequest, "bad_request", "invalid path")
		case errors.Is(err, bridgefs.ErrNotFound), errors.Is(err, bridgefs.ErrUnknownRoot):
			writeError(w, http.StatusNotFound, "not_found", "path does not exist")
		default:
			writeFileErrorLog(w, r, http.StatusInternalServerError, "internal",
				"the bridge couldn't resolve this path", libraryRel, err)
		}
		return
	}

	// Single file vs folder.
	candidates := []string{}
	if info.IsDir() {
		walkFrom, walkErr := s.folderWalkPath(libraryRel, abs)
		if walkErr != nil {
			// The root's walk could not start. The wire text is the
			// walk's redacted reason, as below; the error is logged
			// through writeFileErrorLog with the folder the client
			// named. This branch logged nothing (backlog B435).
			writeFileErrorLog(w, r, http.StatusInternalServerError, "internal",
				"walk folder: "+redactWalkErr(walkErr), libraryRel, walkErr)
			return
		}
		walkErr = fsutil.WalkConfigured(walkFrom, func(p string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				// Log the path that failed so the operator has
				// something to act on. Returning the error
				// terminates the walk; under WalkDir's
				// fs.SkipDir convention `return nil` would skip
				// this entry's children but continue siblings,
				// but a permission failure on a parent
				// directory indicates a configuration problem
				// the user should know about — surface, don't
				// silently truncate the upscale set.
				//
				// Log the library-relative form (NOT `p`, which
				// is the resolved absolute filesystem path on
				// the host). docs/privacy.html commits to
				// "absolute filesystem paths are not logged" —
				// this branch is the only call site in v0.1.2
				// that would have leaked one. Falls back to the
				// requested `libraryRel` if `Rel` errors (root
				// failure) so the operator still gets a useful
				// pointer.
				relForLog := libraryRel
				if rel, relErr := filepath.Rel(abs, p); relErr == nil && rel != "." {
					relForLog = path.Join(libraryRel, filepath.ToSlash(rel))
				}
				// Pass a redacted error STRING (not the raw error
				// value) so slog serialisation of "err" doesn't
				// re-include the absolute path that *os.PathError's
				// Error() embeds — Greptile round-2 catch on PR
				// #185, complementing the wire-response unwrap
				// below. redactWalkErr() centralises the strip
				// rule for both egress channels.
				logger.Error("upscale folder walk", "path", relForLog, "err", redactWalkErr(walkErr))
				return walkErr
			}
			if d.IsDir() {
				// Walk past what the scanner never indexes
				// (manifest.ShouldSkipDir: a recycle bin, a NAS
				// snapshot, a Synology @eaDir, a .Trashes):
				// nothing there is a track, and a snapshot directory
				// can hold the library many times over, each copy a
				// candidate the enqueuer then turns away. The folder
				// the request named is walked whatever its name.
				if p != walkFrom && manifest.ShouldSkipDir(d.Name()) {
					return filepath.SkipDir
				}
				return nil
			}
			// Compute the file's library-relative form by
			// joining `libraryRel` with the file's path
			// relative to the requested folder. Forward-
			// slash everything for wire consistency.
			rel, relErr := filepath.Rel(abs, p)
			if relErr != nil {
				return nil // skip; should never trigger under WalkDir
			}
			candidates = append(candidates, path.Join(libraryRel, filepath.ToSlash(rel)))
			return nil
		})
		if walkErr != nil {
			// Use redactWalkErr() to strip the absolute host path
			// that *os.PathError's Error() string embeds (e.g.
			// "open /Users/alice/Music/...: permission denied").
			// docs/privacy.html commits to "absolute filesystem
			// paths are not logged" AND not sent over the wire —
			// the same redactor covers both egress channels.
			// writeFileErrorLog logs the error that way, with the
			// folder the client named, beside the walk's own line
			// for the entry that failed: an error the walk returns
			// without calling the callback reaches only this one.
			writeFileErrorLog(w, r, http.StatusInternalServerError, "internal",
				"walk folder: "+redactWalkErr(walkErr), libraryRel, walkErr)
			return
		}
	} else {
		candidates = append(candidates, libraryRel)
	}

	enqueued := 0
	rejected := 0
	queueFull := false
	// noRoom is the first candidate refused for want of free space, and
	// how many were: one line for the request, not one per track of an
	// album that cannot fit.
	var noRoom error
	noRoomCount := 0
	for _, c := range candidates {
		var err error
		switch kind {
		case "optimize":
			err = s.upscaleEnqueuer.EnqueueOptimize(c)
		case "pcm":
			err = s.upscaleEnqueuer.EnqueuePCMRender(c)
		default:
			err = s.upscaleEnqueuer.EnqueueOne(c)
		}
		switch {
		case err == nil:
			enqueued++
		case errors.Is(err, ErrUpscaleQueueFull):
			rejected++
			queueFull = true
		case errors.Is(err, ErrUpscaleSourceMissing), errors.Is(err, ErrUpscaleIneligible):
			// Silent rejection — user has no remediation
			// surface for these. Counted in `rejected` so
			// the response stays honest about how many
			// candidates the handler actually moved.
			rejected++
		case errors.Is(err, ErrUpscaleNoRoom):
			rejected++
			noRoomCount++
			if noRoom == nil {
				noRoom = err
			}
		default:
			logger.Error("upscale: enqueue failed", "path", c, "err", err)
			rejected++
		}
	}

	if noRoom != nil {
		logger.Warn("upscale: not enough free space for the rendition; nothing queued for it",
			"refused", noRoomCount, "err", noRoom)
	}

	if enqueued == 0 && queueFull {
		// Every candidate that was eligible bounced —
		// surface the most useful 503 short-code instead of
		// a misleading 202 with `enqueued: 0`.
		writeError(w, http.StatusServiceUnavailable, "queue_full", "transcode worker queue is full; wait for current conversions to finish")
		return
	}

	writeJSON(w, http.StatusAccepted, UpscaleResponse{
		Enqueued:  enqueued,
		Rejected:  rejected,
		Eligible:  len(candidates),
		QueueFull: queueFull,
	})
}
