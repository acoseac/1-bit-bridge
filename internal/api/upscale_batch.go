// /v1/upscale/batch* endpoints (v1.3 operator-driven upscale).
// Companion to /v1/upscale: where the legacy endpoint enqueues a
// single track or a folder of tracks, the batch surface enrolls a
// folder / root / library into a tracked operator-initiated batch
// the admin Library Inspector + Jobs page render from
// `upscale_batches`.
//
// Auth: minted-token bearer, same as /v1/upscale. The two endpoints
// that change a batch surface a 503 `upscale_disabled` when no
// BatchCoordinator is wired or the live upscale gate is closed (the
// flag off, or no usable sox right now; see WithUpscale), and a 403
// `demo_read_only` on a demo bridge. The list refuses only when no
// coordinator is wired: it reads work already done, so it answers
// with the gate closed and on a demo bridge (backlog B108).

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Shared upscale-disabled error pair surfaced by the /v1/upscale*
// handlers that start or change work when the feature is off (the
// live gate closed: the flag off, or no usable sox), and by a handler
// whose dependency is not wired at all. Same
// payload shape as the admin package's pair, but the code uses an
// underscore (`upscale_disabled`) matching the public wire
// convention; admin uses kebab-case for the admin JSON channel.
const (
	errCodeUpscaleDisabled    = "upscale_disabled"
	errMsgUpscalingNotEnabled = "upscaling is not enabled on this bridge"
)

// BatchCoordinator is the interface POST /v1/upscale/batch and
// the sibling GET / DELETE endpoints consume. Implemented by
// `transcode.Coordinator` over in internal/transcode; this
// package can't import internal/transcode directly (mirrors the
// UpscaleEnqueuer / VariantStore decoupling pattern).
//
// `Submit` enrolls a path into a new batch; `SubmitOptimize` is the
// kind="optimize" sibling (CarPlay-optimized 16-bit family-preserving
// FLAC, target auto-derived per-track); `SubmitPCMRender` is the
// kind="pcm" sibling (the faithful DSD → PCM rendition, 24-bit at the
// family's 4× base rate — DSD sources only, the rest of a mixed folder
// is SKIPPED, not refused); `Cancel` flips an existing batch's status;
// `ListBatches` returns recent history for the admin Jobs page.
type BatchCoordinator interface {
	Submit(ctx context.Context, libraryRelPath string, targetRate, targetBits int) (BatchSubmitResult, error)
	SubmitOptimize(ctx context.Context, libraryRelPath string) (BatchSubmitResult, error)
	SubmitPCMRender(ctx context.Context, libraryRelPath string) (BatchSubmitResult, error)
	Cancel(id uuid.UUID) error
	ListBatches(limit int) ([]BatchRow, error)
	Throughput() BatchThroughput
}

// BatchSubmitResult is the JSON shape POST /v1/upscale/batch
// returns on 202 Accepted. Mirrors transcode.SubmitResult field-
// for-field but for Truncated, why a batch was cut short: these are the
// keys PROTOCOL.md gives the answer, and the console's own answer alone
// says it (admin.AdminBatchSubmitResult). The adapter in cmd/bridge
// translates between the two value types so internal/transcode stays free
// of the api package wire shape.
type BatchSubmitResult struct {
	BatchID            string `json:"batchID"`
	Path               string `json:"path"`
	TargetRate         int    `json:"targetRate"`
	TargetBits         int    `json:"targetBits"`
	TotalFiles         int    `json:"totalFiles"`
	AlreadyCovered     int    `json:"alreadyCovered"`
	ProjectedSizeBytes int64  `json:"projectedSizeBytes"`
	AvailableBytes     int64  `json:"availableBytes"`
	EnqueuedCount      int    `json:"enqueuedCount"`
}

// BatchRow is the per-row JSON shape returned by GET /v1/upscale/batches.
// Mirrors manifest.UpscaleBatchRow but stringifies the UUID for
// JSON-decode friendliness on the admin web side.
type BatchRow struct {
	ID             string `json:"id"`
	Path           string `json:"path"`
	TargetRate     int    `json:"targetRate"`
	TargetBits     int    `json:"targetBits"`
	Status         string `json:"status"`
	TotalFiles     int    `json:"totalFiles"`
	ProcessedFiles int    `json:"processedFiles"`
	FailedFiles    int    `json:"failedFiles"`
	SkippedFiles   int    `json:"skippedFiles,omitempty"`
	Error          string `json:"error,omitempty"`
	CreatedAt      int64  `json:"createdAt"`
	UpdatedAt      int64  `json:"updatedAt"`
	// Kind is the batch's job kind — "upscale", "optimize" or "pcm" —
	// as recorded at submit (migration v43). Empty on rows written
	// before the column existed; a reader wanting a kind for those can
	// derive it from the (TargetRate == 0, TargetBits == 16) optimize
	// sentinel the pre-v43 batches carry.
	Kind string `json:"kind,omitempty"`
}

// BatchThroughput carries the rolling-average derived values the
// admin dashboard renders. Mirrors transcode.ThroughputSnapshot.
type BatchThroughput struct {
	JobsPerHour float64 `json:"jobsPerHour"`
	EtaSeconds  float64 `json:"etaSeconds"`
	Samples     int     `json:"samples"`
}

// BatchInsufficientDiskSpace is the typed error returned by
// Coordinator.Submit when the pre-flight refuses. Mirrors
// transcode.InsufficientDiskSpaceError so this package doesn't
// have to import internal/transcode for the type alone. The
// adapter in cmd/bridge converts on Submit's return.
type BatchInsufficientDiskSpace struct {
	ProjectedBytes int64
	RequiredBytes  int64
	AvailableBytes int64
}

func (e *BatchInsufficientDiskSpace) Error() string {
	return "upscale batch: insufficient disk space"
}

// ErrBatchInsufficientDiskSpace is the sentinel for errors.Is checks.
var ErrBatchInsufficientDiskSpace = errors.New("upscale batch insufficient disk space")

func (e *BatchInsufficientDiskSpace) Unwrap() error { return ErrBatchInsufficientDiskSpace }

// batchListResponse is the JSON body for GET /v1/upscale/batches. A typed
// DTO (not a map[string]any) so the wire shape is committed at compile time,
// matching the DTO-by-convention discipline the rest of the package follows.
type batchListResponse struct {
	Batches     []BatchRow `json:"batches"`
	GeneratedAt time.Time  `json:"generatedAt"`
}

// insufficientDiskSpaceResponse is the 507 body for POST /v1/upscale/batch
// when the disk-space pre-flight refuses. Typed DTO (was a map[string]any).
type insufficientDiskSpaceResponse struct {
	Error          string `json:"error"`
	ProjectedBytes int64  `json:"projectedBytes"`
	RequiredBytes  int64  `json:"requiredBytes"`
	AvailableBytes int64  `json:"availableBytes"`
}

// BatchRequest is the request body shape for POST /v1/upscale/batch.
// `targetRate` / `targetBits` are optional — when omitted the
// coordinator falls back to the DB-stored admin Settings.
//
// `Kind` is one of "upscale" (default when omitted) or "optimize"
// (CarPlay-optimized; targetRate/targetBits are ignored — the
// coordinator picks family-preserving 16/44.1 or 16/48 per-track).
type BatchRequest struct {
	Path       string `json:"path"`
	Kind       string `json:"kind,omitempty"`
	TargetRate int    `json:"targetRate,omitempty"`
	TargetBits int    `json:"targetBits,omitempty"`
}

// WithBatchCoordinator attaches the coordinator. nil disables the
// new batch surface (handler returns 503 `upscale_disabled`).
// Called once during cmd/bridge wiring.
func (s *Server) WithBatchCoordinator(c BatchCoordinator) *Server {
	s.batchCoordinator = c
	return s
}

// validateUpscaleTarget checks a client-supplied (targetRate,
// targetBits) pair and returns a user-facing message when it is
// unusable, or "" when it is fine. It is a LOCKSTEP MIRROR of the
// guards at the top of `transcode.Coordinator.Submit` — change those
// and change this, or a rejected value goes back to surfacing as a 500.
//
// **Zero means "use the bridge's configured default"**: the cmd/bridge
// coordinator adapter substitutes the stored admin Settings value for
// exactly 0, and only for 0. That asymmetry is why an out-of-range
// value ever reached the coordinator — it is neither the sentinel nor
// valid.
//
// Deliberately NOT applied to `kind: "optimize"`, where PROTOCOL.md
// documents both fields as ignored (the coordinator derives a
// family-preserving target per track). Rejecting a field that is
// documented as ignored would be a behaviour change beyond this fix.
func validateUpscaleTarget(rate, bits int) string {
	if rate < 0 {
		return "targetRate must be a positive sample rate in Hz (or omitted to use the bridge default)"
	}
	switch bits {
	case 0, 16, 24, 32:
	default:
		return "targetBits must be 16, 24 or 32 (or omitted to use the bridge default)"
	}
	return ""
}

// upscaleBatchSubmit handles POST /v1/upscale/batch.
func (s *Server) upscaleBatchSubmit(w http.ResponseWriter, r *http.Request) {
	if s.refuseUpscaleMutationInDemoMode(w) {
		return
	}
	// The THIRD mutation handler of this class, and the one with the largest
	// scope: a batch walks the whole library rather than one path.
	//
	// PR #781's "always construct, never stop" conversion made
	// WithBatchCoordinator unconditional so the flag could be hot, which is
	// what stopped `== nil` from being a gate. PR #852 restored the live
	// predicate on `POST /v1/upscale` and `DELETE /v1/upscale/variants` and
	// enumerated those two only — its own test file says "BOTH mutation
	// handlers" where there are three. Until this line, any bearer-token
	// holder could start a whole-library sox run on a bridge whose
	// /v1/health reports `upscaleEnabled: false`, and every finished job's
	// UpsertVariant strict-advances indexed_at, so it was also a
	// whole-library delta to every paired device.
	if s.batchCoordinator == nil || !s.upscaleActive() {
		logger.Warn("upscale batch refused: the feature is not active",
			"reason", "upscale.enabled is false or sox is unusable")
		writeError(w, http.StatusServiceUnavailable, errCodeUpscaleDisabled,
			errMsgUpscalingNotEnabled)
		return
	}
	defer r.Body.Close()
	var req BatchRequest
	// Same 64 KiB cap rationale as upscaleRequest — tiny shape, capped
	// like every other body-bearing public handler.
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, upscaleMaxBodyBytes)).Decode(&req); err != nil {
		writeErrorLog(w, r, http.StatusBadRequest, "bad_request",
			"request body must be JSON", err)
		return
	}
	// Same path-normalisation contract as POST /v1/upscale: forward-
	// slash, no traversal. Empty string is a legitimate "whole-library"
	// scope and accepted. Nothing is trimmed: a blank is part of the name
	// it stands in, and blanks alone are a folder called so (B1841).
	libraryRel := strings.ReplaceAll(req.Path, `\`, "/")
	// TrimLeft, not TrimPrefix: TrimPrefix strips exactly ONE slash, so
	// "//" survived as "/", path.Clean("/") is "/" (the `== "."` guard
	// below doesn't catch it), and the store's prefix helpers trim that
	// to "" — i.e. whole-library. Same class as the leading-slash
	// hardening in normaliseBrowsePath.
	libraryRel = strings.TrimLeft(libraryRel, "/")
	if libraryRel != "" {
		cleaned := path.Clean(libraryRel)
		// A name with a `..` after it (" /..", "foo/..") cleans to the
		// root, and is refused: it never asks for the whole library. A path
		// of single dots alone, which holds no two side by side, does.
		if cleaned == ".." || strings.HasPrefix(cleaned, "../") ||
			(cleaned == "." && strings.Contains(libraryRel, "..")) {
			writeError(w, http.StatusBadRequest, "bad_request",
				"path contains traversal segments")
			return
		}
		libraryRel = cleaned
		if libraryRel == "." {
			libraryRel = ""
		}
	}
	// Coordinator.Submit resolves the target / outputDir from
	// scan_state + dataDir; the handler doesn't need to know those
	// values. Pass zero for target so the coordinator falls back.
	//
	// Kind dispatch mirrors POST /v1/upscale's behaviour: empty or
	// "upscale" → Submit (upscale variants); "optimize" → SubmitOptimize
	// (CarPlay-optimized variants, target params auto-derived per-track).
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	var (
		res BatchSubmitResult
		err error
	)
	switch kind {
	case "", "upscale":
		// Client-supplied targets are validated HERE, before dispatch.
		// The coordinator rejects them too, but only with a plain
		// error, which this handler's single typed arm (disk space)
		// funnels into a 500 logged at Error — so any authed client
		// could drive ERROR lines into the operator's log with a
		// value it can't diagnose from the sanitized response.
		if msg := validateUpscaleTarget(req.TargetRate, req.TargetBits); msg != "" {
			writeError(w, http.StatusBadRequest, "bad_request", msg)
			return
		}
		res, err = s.batchCoordinator.Submit(r.Context(), libraryRel, req.TargetRate, req.TargetBits)
	case "optimize":
		// Mirrors POST /v1/upscale's `optimize` arm: the CarPlay kind has
		// its own flag, and optimize is a strict subset of what the master
		// check allows, so this can only ever refuse MORE. Without it the
		// per-path route answered 503 and this one answered 202 for the
		// same kind on the same bridge. The `pcm` arm directly below has
		// carried its own gate since it was added.
		if s.carPlayOptimizeEnabled == nil || !s.carPlayOptimizeEnabled() {
			logger.Warn("optimize batch refused: the CarPlay optimize kind is not active")
			writeError(w, http.StatusServiceUnavailable, errCodeUpscaleDisabled,
				errMsgUpscalingNotEnabled)
			return
		}
		res, err = s.batchCoordinator.SubmitOptimize(r.Context(), libraryRel)
	case "pcm":
		// Same gate as POST /v1/upscale's `pcm` arm: refuse BEFORE the
		// coordinator walks anything, with the kind's own 503.
		if !s.dsdRenderActive() {
			writeError(w, http.StatusServiceUnavailable, errCodeUpscaleDisabled, errMsgUpscalingNotEnabled)
			return
		}
		res, err = s.batchCoordinator.SubmitPCMRender(r.Context(), libraryRel)
	default:
		writeError(w, http.StatusBadRequest, "bad_request",
			`unknown kind: `+req.Kind+` (expected "upscale", "optimize" or "pcm")`)
		return
	}
	if err != nil {
		var dskErr *BatchInsufficientDiskSpace
		if errors.As(err, &dskErr) {
			// 507 Insufficient Storage — well-defined HTTP semantics
			// for "the request would consume more disk than is
			// available." Carries the numbers in the JSON body so
			// the admin UI can render the projection without
			// re-running it.
			writeJSON(w, http.StatusInsufficientStorage, insufficientDiskSpaceResponse{
				Error:          "insufficient_disk_space",
				ProjectedBytes: dskErr.ProjectedBytes,
				RequiredBytes:  dskErr.RequiredBytes,
				AvailableBytes: dskErr.AvailableBytes,
			})
			return
		}
		writeErrorLog(w, r, http.StatusInternalServerError, "internal",
			"submit batch failed", err)
		return
	}
	writeJSON(w, http.StatusAccepted, res)
}

// upscaleBatchList handles GET /v1/upscale/batches?limit=N. A read of
// work already done, so it takes neither the upscale gate nor the demo
// refusal the two mutations take: switching upscaling off stops new
// work and withdraws nothing (backlog B108,
// TestTheBatchListAnswersWithUpscalingOffAndOnADemoBridge).
func (s *Server) upscaleBatchList(w http.ResponseWriter, r *http.Request) {
	if s.batchCoordinator == nil {
		writeError(w, http.StatusServiceUnavailable, errCodeUpscaleDisabled,
			errMsgUpscalingNotEnabled)
		return
	}
	limit := 100
	if v := safeQuery(r).Get("limit"); v != "" {
		// Loose parse — invalid value falls back to default.
		var n int
		if _, err := fmt.Sscan(v, &n); err == nil && n > 0 && n <= 500 {
			limit = n
		}
	}
	rows, err := s.batchCoordinator.ListBatches(limit)
	if err != nil {
		writeErrorLog(w, r, http.StatusInternalServerError, "internal",
			"list batches failed", err)
		return
	}
	writeJSON(w, http.StatusOK, batchListResponse{
		Batches:     rows,
		GeneratedAt: time.Now().UTC(),
	})
}

// upscaleBatchCancel handles DELETE /v1/upscale/batches/{id}.
func (s *Server) upscaleBatchCancel(w http.ResponseWriter, r *http.Request) {
	if s.refuseUpscaleMutationInDemoMode(w) {
		return
	}
	// Same live gate as submit: a wired coordinator has not meant an active
	// feature since PR #781.
	if s.batchCoordinator == nil || !s.upscaleActive() {
		writeError(w, http.StatusServiceUnavailable, errCodeUpscaleDisabled,
			errMsgUpscalingNotEnabled)
		return
	}
	idStr := r.PathValue("id")
	id, err := uuid.Parse(idStr)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request",
			"path parameter must be a valid UUID")
		return
	}
	if err := s.batchCoordinator.Cancel(id); err != nil {
		writeErrorLog(w, r, http.StatusInternalServerError, "internal",
			"cancel batch failed", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
