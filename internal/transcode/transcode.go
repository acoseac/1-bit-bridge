// Package transcode owns offline PCM-upscaling: building sox(1)
// invocations, choosing variant identifiers + sidecar paths, and
// the worker pool the CLI subcommand and (in Phase 2.5) the HTTP
// `POST /v1/upscale` handler share.
//
// **Why shell out to sox** instead of cgo + libSoXr: keeping the
// bridge build pure-Go preserves `make build-all` cross-compilation
// to darwin/linux/windows × amd64/arm64 from a single host. SoXr is
// the same engine via a different surface; perceived audio quality
// is identical at the `-v` ("very high") preset we use here. The
// cost is a runtime dependency the operator installs once
// (`apt install sox` / `brew install sox` / `choco install sox`).
//
// Bridge `serve` and the `bridge upscale` CLI both probe for `sox`
// on PATH at startup; if missing, the CLI exits with an install
// hint and `serve` logs an error then disables the feature in-
// memory (graceful degradation — the rest of the server keeps
// running).
//
// **Bit-exact mission preserved**: transcoding is offline; the
// bridge never modulates bytes in flight. The sidecar `.flac` is
// a real on-disk file the bridge then serves bit-exact via the
// same `serveFile` path that the original source uses.
package transcode

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/logging"
	"github.com/google/uuid"
)

var logger = logging.Component("transcode")

// VariantSchemaVersion is bumped when the on-disk sidecar layout
// or the SoX command shape changes in a way that makes prior
// sidecars semantically different from what a fresh run would
// produce. Today's only producer is `bridge upscale --quality
// very-high`. A future change of resampler preset (e.g. switching
// to a min-phase filter) bumps this so the iOS picker can
// distinguish "v1 upscale" from "v2 upscale" if they ever coexist
// during a transition.
//
// **v2 (this version)**: `-G` (gain-guard) added to SoxArgs. Sox
// pre-scans the input for the headroom needed to prevent clipping
// during the rate-conversion + dither pipeline and applies a
// matching attenuation. Fires only when the source has 0 dBFS
// peaks (most modern pop masters); the typical attenuation is
// well under 1 dB. The audio CONTENT shifts under guard, so the
// schema bump produces a fresh VariantID — operators run `bridge
// upscale` once after upgrade and the iOS client picks up the new
// guard-clean variants automatically. Pre-v2 sidecars stay served
// by their existing track_variants rows. This said the next
// `bridge upscale --gc` pass cleans them up; it does not — the GC
// removes files without a row and rows without a file, never a
// superseded row whose sidecar exists, and the DSD schema move
// (DSDRenditionSchemaVersion) relies on exactly that.
const VariantSchemaVersion = "v2"

// sidecarTmpSuffix terminates the atomic-rename temp file sox writes
// (SoxArgs output argument + RunSox's rename source). Kept as the visible
// trailing extension so a stale temp on disk still reads as a temp — the
// same operator-debuggability convention internal/atomicwrite documents.
const sidecarTmpSuffix = ".tmp"

// sidecarTmpTokenHexLen is the width of the per-job uniqueness token that
// sits between the sidecar path and sidecarTmpSuffix:
//
//	<sidecar>.<token>.tmp
//
// The token exists because the temp path used to be a pure function of the
// JobSpec — and two workers can legitimately hold the SAME spec at the same
// time. `DropInflight` frees a dedup key for a job that is still RUNNING (by
// design: DELETE /v1/upscale/variants calls it so a re-submit isn't coalesced
// against a worker about to write the sidecar the caller means to delete), and
// the delete also removes the `track_variants` row so `finalizeAndEnqueue`'s
// LookupVariant no longer refuses. With workers >= 2 (the default is
// min(NumCPU-1, 4)) job B then starts while job A's sox is still writing.
//
// On a shared deterministic temp path that corrupts the published variant:
// RunSox opens every job by `os.Remove`-ing its temp to clear crash debris, so
// B unlinks A's in-progress output; A's sox exits first (it started earlier)
// and A's rename therefore publishes B's still-being-written file, stats it,
// fsyncs it, and commits a track_variants row. `/v1/download?variant=` then
// serves a partially-written FLAC behind a committed row for as long as B keeps
// writing (serveVariant's freshness check compares the SOURCE's mtime/size, not
// the sidecar's), the row's SizeBytes is permanently wrong (it feeds freedBytes
// and the admin cached-bytes tile), and B is counted a failed job even though
// the variant exists. POSIX-only — on Windows both the unlink and the re-open
// fail with a sharing violation and B fails cleanly.
//
// 8 hex digits: see sidecarTmpCounter for why that is more than enough.
const sidecarTmpTokenHexLen = 8

// sidecarTmpReserve is the total number of bytes a temp basename adds over its
// final basename: "." + token + sidecarTmpSuffix. safeVariantFilename reserves
// exactly these bytes out of the 255-byte cap so the TEMP name fits too —
// **that reservation is the load-bearing part, not the literal suffix length**.
// If the temp shape ever changes again, change this with it.
const sidecarTmpReserve = 1 + sidecarTmpTokenHexLen + len(sidecarTmpSuffix)

// sidecarTmpCounter is seeded once from crypto/rand and incremented per
// nextSidecarTmpToken call. The random base makes two independently-started
// processes writing the same sidecar (the `bridge upscale` CLI alongside a
// running `bridge serve`) collide with probability ~2^-32 per pair; the
// monotonic increment makes an in-process collision impossible until 2^32
// jobs. A bare counter would be process-local and a bare random draw would
// need a call per job — this shape has neither problem.
//
// math/rand is deliberately NOT used (repo-wide convention).
var sidecarTmpCounter = newSidecarTmpCounter()

// newSidecarTmpCounter returns a counter seeded from crypto/rand. Split out of
// the package var so a test can build independent instances and assert the seed
// really is randomised — a constant seed would put two processes on identical
// temp paths for the same sidecar, which is precisely the collision the token
// exists to prevent (see sidecarTmpTokenHexLen).
//
// **The seed is unconditional on purpose — do NOT add an error branch here.**
// `crypto/rand.Read` never returns an error: since Go 1.24 it is documented to
// always fill b entirely, and it crashes the program irrecoverably rather than
// reporting a failure (go1.26's implementation is
// `if err != nil { fatal(…); panic("unreachable") }`, with `return len(b), nil`
// as its only return — and that fatal covers a replaced `rand.Reader` too).
// go.mod pins `go 1.26.4`, a hard minimum, so this holds for every build of
// this module.
//
// A fallback for that branch would therefore be unreachable code, and the
// obvious fallbacks are worse than nothing: a zero seed makes two processes
// start from the SAME counter and derive IDENTICAL temp paths — reaching the
// exact bug through a different door — while a time-based one implies the
// unreachable state is real and invites the next reader to trust it.
func newSidecarTmpCounter() *atomic.Uint64 {
	var b [8]byte
	_, _ = rand.Read(b[:])
	var c atomic.Uint64
	c.Store(binary.BigEndian.Uint64(b[:]))
	return &c
}

// nextSidecarTmpToken returns a fresh fixed-width token. Always exactly
// sidecarTmpTokenHexLen hex digits (%08x of a uint32), which is what lets
// sidecarTmpReserve be a compile-time constant.
func nextSidecarTmpToken() string {
	return fmt.Sprintf("%0*x", sidecarTmpTokenHexLen, uint32(sidecarTmpCounter.Add(1)))
}

// Variant ID prefixes. Two transcode classes coexist today:
//
//   - "upscaled-" — render a hi-res target (e.g. 192/24) FROM a
//     lower-res source, for home-DAC playback. Operator-driven
//     (POST /v1/upscale + `bridge upscale --all`).
//
//   - "optimized-" — render a CarPlay-compatible 16/44.1 or 16/48
//     target FROM a hi-res source. iOS auto-routes to these when
//     CarPlay is the active audio output; the sample-rate-family
//     selector (`TargetRateForOptimize`) keeps SoX on the integer-
//     ratio fast path.
//
// **Don't share the variant ID cache between kinds** — the
// (44100, 16) entry exists in BOTH spaces and the upscale memo
// returns `upscaled-v2-44100-16` for either kind's lookup, silently
// corrupting variant routing at the SQL persistence boundary. Two
// parallel memos (this file: `variantIDCache` + `optimizeIDCache`)
// keep the prefix semantics tight.
const (
	VariantPrefixUpscaled  = "upscaled"
	VariantPrefixOptimized = "optimized"
)

// JobKind discriminates upscale (default) from optimize jobs across
// the full pool / coordinator / handler / CLI surface. Zero-value
// `JobKindUpscale` preserves legacy behavior for every existing
// JobSpec construction site that didn't yet learn about the field.
type JobKind string

const (
	JobKindUpscale  JobKind = "upscale"
	JobKindOptimize JobKind = "optimize"
	// JobKindPCMRender is declared beside the DSD rendition helpers in
	// dsd_render.go ("pcm": the faithful DSD → PCM tier).
)

// Quality presets map to SoX `rate` flag combinations. We keep the
// mapping internal so a future `-q` knob on the CLI doesn't bake
// flag strings into the user-facing surface — operators see "very-
// high" / "high" / "medium" labels instead.
type Quality string

const (
	QualityVeryHigh Quality = "very-high" // rate -v dither -s — production default
	QualityHigh     Quality = "high"      // rate -h dither -s — for slower hosts
	QualityMedium   Quality = "medium"    // rate -m dither -s — sanity / ad-hoc
)

// OutputDirSubdir is the fixed subdirectory under `cfg.DataDir`
// where transcoded sidecar files land. Single source of truth so
// cmd/bridge (which wires the runtime pool's `OutputDir`) and the
// admin handlers (which surface "Stored at <path>" to operators)
// can't drift. Changing this value rehouses the cache; existing
// rows in `track_variants.sidecar_path` continue to point at the
// old location until they're rewritten by `bridge upscale --gc`.
const OutputDirSubdir = "transcoded"

// OutputDirFor returns the absolute on-disk directory where the
// pool writes converted sidecars given the bridge's `dataDir`.
// Mirrors the path the runtime pool is configured with at startup;
// safe to call from any goroutine (pure path arithmetic).
func OutputDirFor(dataDir string) string {
	return filepath.Join(dataDir, OutputDirSubdir)
}

// JobSpec describes one source-to-sidecar conversion. Constructed
// by the CLI / handler from a (Track, target params) pair; passed
// to RunSox.
//
// `SourceAbsPath` is the absolute filesystem path to read from;
// `SourceLibraryRel` is the library-relative wire form that lands
// in the `track_variants.source_path` column (matches the manifest
// `Track.Path` field that iOS uses to construct download URLs).
// Keeping both fields here avoids a re-resolve at write time.
type JobSpec struct {
	SourceAbsPath    string
	SourceLibraryRel string
	// SourceMTimeNS / SourceSize are the version of the source the
	// rendition records (`track_variants.source_mtime_ns` / `source_size`,
	// and a DSD rendition's `dsd_peaks` row). Every writer takes them from
	// the TRACK ROW, never from a stat of the file: the auto-optimize sweep
	// and the album gain judge them against the row, and a writer on the
	// other clock is one the other side keeps re-rendering (cmd/bridge
	// rendition_stamp.go).
	SourceMTimeNS    int64
	SourceSize       int64
	SourceSampleRate int // Hz; 0 if unknown (won't be used in target-rate selection)
	// SourceBits is the source bit depth (16/24/32), 0 if unknown.
	// Display-only — feeds the live worker grid's signal-chain string
	// ("44.1/16 ➔ 176.4/24"); never used in target-rate/bits selection.
	SourceBits int

	// SourceIsDSD marks a DSF / DSDIFF source. It selects the DSD variant
	// families in VariantID() (an optimize job on a DSD source is
	// `optimized-dsd-…`, never `optimized-v2-…`) and the two-stage decode
	// chain in RunSox. For a DSD source SourceSampleRate is the NOMINAL
	// DSD rate (2 822 400 for DSD64) — what the manifest stores — not the
	// fs/8 rate the decoder emits.
	SourceIsDSD bool
	// SourceChannels is the channel count when known (DSD renders need it
	// to size scratch and validate the decoder's geometry); 0 if unknown.
	SourceChannels int
	// SourceDurationSec is the manifest's duration when known. A DSF and
	// an uncompressed DFF take their completeness reference from the
	// container header; this field is the fallback when that header is
	// not the reference (DST, and a probe of 0 on any other source), and
	// the pool's per-job timeout is derived from it. 0 if unknown.
	SourceDurationSec float64
	// SourceCompression is the manifest's compression tag ("DST" for
	// DST-compressed DSDIFF), forwarded so the pool can budget a DST
	// decode. Empty for uncompressed sources.
	SourceCompression string

	TargetSampleRate int // Hz; e.g. 176400 / 192000
	TargetBits       int // 16/24/32
	Quality          Quality
	OutputDir        string // <dataDir>/transcoded
	// TempDir is where a DSD render's Stage A scratch lives (under a
	// bridge-owned subdirectory). Empty means the OS temp dir. It is
	// deliberately NOT derived from OutputDir — on the VPS the variants
	// dir is a B2 FUSE mount and multi-GB scratch must stay on local disk.
	TempDir string

	// Kind discriminates the transcode class — upscale (default,
	// zero-value preserves legacy behavior) or optimize (CarPlay-
	// targeted downsample to 16/44.1 or 16/48). Drives the variant
	// ID prefix in `VariantID()` and the eligibility-gate branch in
	// `Coordinator.Submit`.
	Kind JobKind

	// Background marks work nobody is waiting on — today the
	// auto-optimize sweeper's speculative pre-generation. It selects
	// the Pool's LOW-priority channel while leaving `Kind` (and thus
	// `VariantID()`) untouched.
	//
	// **Load-bearing**: `optimizeJobs` is the FOREGROUND lane, sized
	// for the latency-sensitive CarPlay plug-in path. Routing a
	// library-wide speculative sweep onto it would head-of-line block
	// the very request the two-channel queue was built to protect —
	// the pre-PR-#316-era regression in a new costume. Kind alone
	// cannot express this: a swept job and an on-demand job are the
	// same KIND of work with opposite urgency.
	//
	// Zero value false = foreground, so every existing caller
	// (`POST /v1/upscale`, both CLIs, the Coordinator batch paths)
	// keeps its current lane with no edit.
	Background bool

	// BatchID groups this JobSpec into one operator-initiated batch
	// (v1.3 Coordinator). The zero-value uuid.UUID means the job was
	// submitted outside the batch path — legacy `POST /v1/upscale`
	// single-track requests and the `bridge upscale` CLI both leave
	// it zero. The Coordinator stamps it at Submit time; pool
	// callbacks (onJobComplete / onJobFailed) propagate it back so
	// the coordinator can attribute completion / failure to the
	// right `upscale_batches` row without a path-to-batch lookup.
	BatchID uuid.UUID

	// AlbumGain, when set, decides the album-level boost of a DSD render
	// (album_gain.go). Nil keeps the per-track clip guard, which is also
	// what every PCM job gets. The pool and the CLI set it when the job
	// RUNS, never at an enqueue site, so no path that builds a DSD spec can
	// leave it out.
	AlbumGain AlbumGainer

	// OutputGuard, when set, is asked first in Run whether the render may
	// make or write anything in OutputDir, and its refusal ends the job as a
	// fault of the output side, which strikes no source (output_guard.go,
	// backlog B727). The pool and the CLI set it when the job RUNS, as they
	// set AlbumGain; nil asks nothing.
	OutputGuard OutputGuard
}

// RenderScratchBytes is the Stage A scratch this job holds on the temp
// volume while it renders: int32 at the TARGET rate over the manifest's
// duration, or the size-derived one when the manifest carries none
// (dsdSizeDerivedDurationSec — stereo when the channel count is unknown).
// 0 for a PCM job, which has no intermediate and holds GuardTempBytes
// instead. The ONE derivation the coordinator's pre-flight and the
// sweeper's running budget share, beside GuardTempBytes.
func (j JobSpec) RenderScratchBytes() int64 {
	if !j.SourceIsDSD {
		return 0
	}
	d := j.SourceDurationSec
	if d <= 0 {
		d = dsdSizeDerivedDurationSec(j.SourceSize, j.SourceSampleRate, j.SourceChannels)
	}
	ch := j.SourceChannels
	if ch <= 0 {
		ch = 2
	}
	return TempBytesForRender(ch, j.TargetSampleRate, d)
}

// GuardTempBytes is the file sox -G holds while a PCM job runs: one int32
// sample per output frame (duration × target rate × channels × 4), measured
// on both the direct-file route and the ffmpeg pipe. Zero for a DSD job,
// which does not pass -G, and when the duration is unknown. A missing
// channel count is stereo, the same assumption RenderScratchBytes makes.
func (j JobSpec) GuardTempBytes() int64 {
	if j.SourceIsDSD {
		return 0
	}
	ch := j.SourceChannels
	if ch <= 0 {
		ch = 2
	}
	return TempBytesForRender(ch, j.TargetSampleRate, j.SourceDurationSec)
}

// TempVolumeBytes is what one job holds on the temp volume while it
// writes. A DSD render holds two Stage A scratches while it surveys an
// album mate: its own, which Stage C still reads, and the mate's. A PCM
// job holds one gain-guard file. A job never holds both kinds, so the
// larger is the peak and adding them would refuse a job that fits.
func (j JobSpec) TempVolumeBytes() int64 {
	if s := j.RenderScratchBytes(); s > 0 {
		return SurveyScratchBytes(s)
	}
	return j.GuardTempBytes()
}

// SurveyScratchBytes is the two Stage A files a DSD render holds at once
// while it surveys an album mate. A non-positive size stays 0. A size past
// MaxInt64/2 saturates: a wrapped product is negative, and a negative
// budget is what the disk check reads as no work.
func SurveyScratchBytes(one int64) int64 {
	if one <= 0 {
		return 0
	}
	if one > math.MaxInt64/2 {
		return math.MaxInt64
	}
	return one * 2
}

// LaneTempBytes is what one lane holds on the temp volume. scratch is one
// Stage A file (RenderScratchBytes); guard is one PCM gain-guard file.
// A lane runs one job, so the peak is two DSD scratches or the guard,
// whichever is larger.
func LaneTempBytes(scratch, guard int64) int64 {
	held := SurveyScratchBytes(scratch)
	if guard > held {
		return guard
	}
	return held
}

// BytesForLanes is a per-lane hold times the lane count, saturating at
// MaxInt64. A wrapped product is negative, and a negative budget is what
// the disk check reads as no work.
func BytesForLanes(hold int64, lanes int) int64 {
	if hold <= 0 || lanes <= 0 {
		return 0
	}
	if int64(lanes) > math.MaxInt64/hold {
		return math.MaxInt64
	}
	return hold * int64(lanes)
}

// RenditionHoldOnOneVolume is the peak a job holds when the rendition and
// the temp files share a volume. oneScratch is one Stage A file and temp
// is TempVolumeBytes (two of those files, or the PCM guard). A DSD survey
// holds the two scratches before the rendition exists; Stage C holds one
// scratch beside the rendition. A PCM job holds its guard beside the
// rendition. The peak is the larger of those, never the rendition added
// on top of both scratches.
func RenditionHoldOnOneVolume(projected, oneScratch, temp int64) int64 {
	if oneScratch <= 0 {
		return SaturatingSum(projected, temp)
	}
	stageC := SaturatingSum(oneScratch, projected)
	if stageC > temp {
		return stageC
	}
	return temp
}

// SharedVolumeHold is the peak a batch or a sweep holds when the rendition
// directory and the scratch directory are one volume. totalProjected is
// every sidecar this admission writes (a batch's sum, or this sweep
// candidate's projection). maxScratch is the largest single Stage A file
// and maxGuard the largest PCM gain-guard file. lanes is how many jobs
// run at once.
//
// The survey holds lanes of two scratches, or the guard when it is
// larger, before any rendition of this admission exists. Stage C holds
// every rendition plus one scratch or guard per lane: the second scratch
// is gone before the rendition is written. The peak is the larger of
// those. Multiplying totalProjected by the lane count would reserve a
// rendition per lane, and adding the rendition on top of both scratches
// would reserve a file the survey and Stage C never hold together. For
// one job and one lane this is RenditionHoldOnOneVolume.
func SharedVolumeHold(totalProjected, maxScratch, maxGuard int64, lanes int) int64 {
	survey := BytesForLanes(LaneTempBytes(maxScratch, maxGuard), lanes)
	beside := maxScratch
	if maxGuard > beside {
		beside = maxGuard
	}
	stageC := SaturatingSum(totalProjected, BytesForLanes(beside, lanes))
	if stageC > survey {
		return stageC
	}
	return survey
}

// SaturatingSum is a plus b, each counted as 0 where it is negative, and
// MaxInt64 where the sum passes it: a wrapped sum is negative, and a
// negative size is what the disk check reads as no work.
func SaturatingSum(a, b int64) int64 {
	if a < 0 {
		a = 0
	}
	if b <= 0 {
		return a
	}
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

// VariantID returns the opaque identifier that uniquely names this
// JobSpec's output variant. Convention:
//
//	upscaled-<schemaVersion>-<targetRate>-<targetBits>          // JobKindUpscale (default)
//	optimized-<schemaVersion>-<targetRate>-<targetBits>         // JobKindOptimize, PCM source
//	optimized-dsd-<dsdSchemaVersion>-<targetRate>-<targetBits>  // JobKindOptimize, DSD source
//	pcm-<dsdSchemaVersion>-<targetRate>-<targetBits>            // JobKindPCMRender (DSD source only)
//
// e.g. `upscaled-v2-176400-24`, `optimized-v2-44100-16`,
// `optimized-dsd-v2-44100-16` or `pcm-v2-176400-24`. iOS keys on the
// prefix to slot the variant into the share-level "prefer upscaled"
// toggle vs. the runtime CarPlay-routing path; the DSD families are
// described in dsd_render.go. Future variant kinds (e.g. PCM→DSD
// synthesis) get their own prefix.
//
// Hot path during manifest scan + every pool callback. The finite
// (rate × bits) cross-product across all real DACs makes memoization
// a clean O(1) win — two parallel caches keep the prefix discriminator
// strict at the SQL boundary (see the docblock on the prefix constants).
//
// **Don't share `variantIDCache` between kinds** — pre-seeded with
// `upscaled-v2-*` for `(44100, 16)`, returning that for an optimize
// job would silently emit the wrong variant ID into `track_variants`.
func (j JobSpec) VariantID() string {
	if j.Kind == JobKindPCMRender {
		if id, ok := lookupCachedPCMVariantID(j.TargetSampleRate, j.TargetBits); ok {
			return id
		}
		return fmt.Sprintf("%s-%s-%d-%d", VariantPrefixPCM, DSDRenditionSchemaVersion, j.TargetSampleRate, j.TargetBits)
	}
	if j.Kind == JobKindOptimize && j.SourceIsDSD {
		if id, ok := lookupCachedOptimizedDSDVariantID(j.TargetSampleRate, j.TargetBits); ok {
			return id
		}
		return fmt.Sprintf("%s-%s-%d-%d", VariantPrefixOptimizedDSD, DSDRenditionSchemaVersion, j.TargetSampleRate, j.TargetBits)
	}
	if j.Kind == JobKindOptimize {
		if id, ok := lookupCachedOptimizeVariantID(j.TargetSampleRate, j.TargetBits); ok {
			return id
		}
		return fmt.Sprintf("optimized-%s-%d-%d", VariantSchemaVersion, j.TargetSampleRate, j.TargetBits)
	}
	if id, ok := lookupCachedVariantID(j.TargetSampleRate, j.TargetBits); ok {
		return id
	}
	return fmt.Sprintf("upscaled-%s-%d-%d", VariantSchemaVersion, j.TargetSampleRate, j.TargetBits)
}

// variantIDCache memoizes the `VariantID()` output for the
// finite (rate × bits) cross-product covering every real DAC.
// Built once via sync.Once on first VariantID call (lazy
// initialization beats init()-time so test binaries that don't
// touch VariantID never pay the construction cost). Sub-mics
// O(1) lookup vs ~150 ns fmt.Sprintf + alloc per call.
//
// Out-of-set combinations fall through to the live fmt.Sprintf
// path (forward-compat with future rates / bit depths). Don't
// pre-seed every conceivable combination — keep the cache tight
// to what real hardware uses; an unknown (rate, bits) pair pays
// the unmemoized cost once and that's correct.
var (
	variantIDCacheOnce sync.Once
	variantIDCache     map[[2]int]string
)

// lookupCachedVariantID returns the memoized VariantID string for
// the given (rate, bits) pair, or `_, false` on miss. The caller
// falls through to the live fmt.Sprintf path on miss.
//
// **Lossless cache key** (CodeRabbit Major on PR #211): the prior
// uint64-pack form `(rate << 8) | (bits & 0xff)` truncated bits
// to 8 bits, so `bits=272` (256+16) silently aliased to the
// cached `bits=16` entry and returned the wrong VariantID. A
// `[2]int` key compares byte-identical to the lookup tuple with
// zero allocation (arrays are value types) and admits the full
// `int` range on both axes — out-of-set inputs miss cleanly and
// fall through to the unmemoized path.
func lookupCachedVariantID(rate, bits int) (string, bool) {
	variantIDCacheOnce.Do(initVariantIDCache)
	if rate < 0 || bits < 0 {
		return "", false
	}
	id, ok := variantIDCache[[2]int{rate, bits}]
	return id, ok
}

func initVariantIDCache() {
	rates := []int{44100, 48000, 88200, 96000, 176400, 192000}
	bitsList := []int{16, 24}
	variantIDCache = make(map[[2]int]string, len(rates)*len(bitsList))
	for _, r := range rates {
		for _, b := range bitsList {
			variantIDCache[[2]int{r, b}] =
				fmt.Sprintf("upscaled-%s-%d-%d", VariantSchemaVersion, r, b)
		}
	}
}

// optimizeIDCache memoizes the optimize-kind VariantID strings. Tiny
// space: 16-bit × {44100, 48000} — the only family-aligned targets
// `TargetRateForOptimize` ever picks. Out-of-set inputs fall through
// to the live `fmt.Sprintf` path in `VariantID()`.
//
// **Strictly disjoint from `variantIDCache`** — sharing the map
// would silently corrupt variant IDs at the SQL persistence
// boundary (the upscale memo's `(44100, 16) → "upscaled-v2-..."`
// entry would win for optimize-kind lookups too).
var (
	optimizeIDCacheOnce sync.Once
	optimizeIDCache     map[[2]int]string
)

func lookupCachedOptimizeVariantID(rate, bits int) (string, bool) {
	optimizeIDCacheOnce.Do(initOptimizeIDCache)
	if rate < 0 || bits < 0 {
		return "", false
	}
	id, ok := optimizeIDCache[[2]int{rate, bits}]
	return id, ok
}

func initOptimizeIDCache() {
	optimizeIDCache = map[[2]int]string{
		{44100, 16}: fmt.Sprintf("optimized-%s-44100-16", VariantSchemaVersion),
		{48000, 16}: fmt.Sprintf("optimized-%s-48000-16", VariantSchemaVersion),
	}
}

// SidecarPath returns the absolute filesystem path the converted
// FLAC will land at. Filename pattern (v1.4):
//
//	<OutputDir>/<libRel-dirname>/<libRel-basename>.<VariantID>.flac
//
// Example: SourceLibraryRel `Diana Krall/The Look of Love/01 Love Letters.flac`
// + VariantID `upscaled-v2-176400-24` →
//
//	<OutputDir>/Diana Krall/The Look of Love/01 Love Letters.flac.upscaled-v2-176400-24.flac
//
// **Why source-path-mirrored layout**: operators with write access to
// their library can `mv` the OutputDir contents directly into the
// library and slot variants alongside source files. The variantID
// suffix on the filename is load-bearing (multiple targets coexist:
// `01 Love Letters.flac.upscaled-v2-176400-24.flac` next to
// `01 Love Letters.flac.upscaled-v2-352800-24.flac`).
//
// **Why keep the original extension** (`.flac`) in the basename: a
// folder with `Track1.flac` AND `Track1.wav` (legit A/B testing case)
// would otherwise both write to `Track1.upscaled-…flac` — zero
// collision tolerance for that exact case is structural.
//
// **Migration**: existing hash-flat sidecars on disk stay served by
// their existing `track_variants.sidecar_path` rows (absolute paths;
// DB lookup is the only resolver — never filesystem-walked). Only
// newly-transcoded variants use the new layout. Mixed-layout state
// is fine; `bridge variants relayout` (separate CLI) opt-in
// renames legacy variants to match.
//
// **Filesystem safety**: long basenames + Windows-illegal characters
// + reserved names route through `safeVariantFilename` which:
//   - replaces `: * ? " < > |` with `_` (deterministic),
//   - appends a `~<sha8>.` disambiguation segment derived from the
//     RAW (pre-sanitization) basename bytes whenever sanitization
//     touched the name OR the total would exceed 255 bytes (ext4 /
//     NTFS / exFAT cap). The raw-bytes hash is load-bearing: two
//     source files differing only in FAT-illegal characters
//     (`Track:A.flac` + `Track*A.flac`) sanitize to identical bytes,
//     and pre-fix the hash was computed over the sanitized form so
//     it collapsed too — silently overwriting one variant with the
//     other via `os.Rename`. The current shape keeps distinct raw
//     inputs distinct on disk; DO NOT move the hash computation
//     past `sanitiseForFAT` at any new call site.
//
// The folders above the file are made safe too, each on its own
// (portableFolder). They were left as they are until 2026-12-29, because the
// source's filesystem takes them; the drive the copies go to may not (backlog
// B1829).
func (j JobSpec) SidecarPath() string {
	return VariantSidecarPath(j.OutputDir, j.SourceLibraryRel, j.VariantID())
}

// VariantSidecarPath is THE source-path-mirrored layout — the one
// answer to "where does the sidecar for (source, variant) live under
// this variants directory". Three consumers, one definition:
//
//   - the writers: JobSpec.SidecarPath above (the pool and the CLI
//     conversions land files here);
//   - `bridge variants move` (cmd/bridge computeNewSidecarPath), which
//     relocates every row's file to this path under the new directory;
//   - the integrity probes (internal/integrity.LocateSidecar and the
//     forward sweeps' known sets), which ask where a row's file SHOULD
//     be under the CURRENT directory when its recorded path is gone.
//
// The third is what makes a moved variants tree survive: after a host
// move the recorded `track_variants.sidecar_path` carries the old
// prefix, and every file is exactly here under the new one (or at
// PreviousVariantSidecarPath, for a copy written before) — so this function is
// how a reaper tells "relocated" from "deleted". It was three hand-copied
// `filepath.Join(dir, Dir(rel), basename)` bodies before, which agreed by
// luck; a layout change now cannot leave one probe looking in the wrong place.
// Pure path arithmetic — no I/O.
//
// sourceLibraryRel is the manifest path (`tracks.path`, root-basename
// prefix included in multi-root mode), exactly as `track_variants.
// source_path` stores it; variantID is the persisted id.
//
// Every folder of that path has a name any drive takes (portableFolder),
// whatever drive outputDir is on: the function can't know, and one answer for
// all of them is what lets a tree of copies move between drives.
func VariantSidecarPath(outputDir, sourceLibraryRel, variantID string) string {
	return sidecarPath(outputDir, sourceLibraryRel, variantID, portableFolder)
}

// PreviousVariantSidecarPath is where VariantSidecarPath put a copy until
// 2026-12-29 (backlog B1829): the same path, each folder under the name it has
// in the library. Nothing is written there any more. A copy that was is left
// where it is, and a tree of copies moved to another directory still has that
// shape, so the integrity checks look here too (integrity.LocateSidecar,
// integrity.KnownSidecarSet).
func PreviousVariantSidecarPath(outputDir, sourceLibraryRel, variantID string) string {
	return sidecarPath(outputDir, sourceLibraryRel, variantID, func(name string) string { return name })
}

// sidecarPath builds the path of both layouts, which differ only in what folder
// makes of the name of each folder above the source.
func sidecarPath(outputDir, sourceLibraryRel, variantID string, folder func(name string) string) string {
	parts := []string{outputDir}
	if dir := filepath.Dir(sourceLibraryRel); dir != "." {
		for _, name := range strings.Split(filepath.ToSlash(dir), "/") {
			parts = append(parts, folder(name))
		}
	}
	return filepath.Join(append(parts, safeVariantFilename(filepath.Base(sourceLibraryRel), variantID))...)
}

// VariantSidecarBasename builds the variant FLAC's basename for the
// source-path-mirrored layout — the single source of truth shared by the
// runtime writer (JobSpec.SidecarPath, above) and the `bridge variants
// move` CLI (cmd/bridge computeNewSidecarPath), so the two can't drift.
// srcBase is the source file's basename (filepath.Base of its library-
// relative path); variantID is the persisted variant ID. See
// safeVariantFilename for the FAT-sanitization + 255-byte-cap trade-offs.
func VariantSidecarBasename(srcBase, variantID string) string {
	return safeVariantFilename(srcBase, variantID)
}

// safeVariantFilename builds the variant FLAC's basename for the
// source-path-mirrored layout. Trade-offs documented in
// `SidecarPath`'s docblock.
//
// The output shape is:
//
//	<srcBase>.<variantID>.flac
//
// — with srcBase optionally middle-truncated + SHA8-suffixed when
// the full filename would exceed 255 bytes (the ext4 / NTFS /
// exFAT / encrypted-overlay basename cap).
//
// Characters illegal on FAT-family filesystems (`: * ? " < > |`)
// are replaced with `_` deterministically. The replacement is
// path-wide rather than condition-on-target-filesystem because the
// transcoder doesn't know the destination filesystem at write time
// AND the deterministic mapping is friendly to GC + admin migration
// (re-running with the same source produces the same filename,
// keeping `track_variants.sidecar_path` rows valid).
//
// Pure helper — testable in isolation; table-tested across cases.
func safeVariantFilename(srcBase, variantID string) string {
	// 255 is the ext4 / NTFS / exFAT basename limit — minus everything the
	// atomic-rename temp name adds on top of the final one (sidecarTmpReserve
	// = "." + per-job token + sidecarTmpSuffix). Without the reserve, a
	// basename at exactly 255 bytes makes the `<sidecar>.flac.<token>.tmp`
	// write target longer still and sox fails with ENAMETOOLONG — precisely
	// for the long-classical-filename inputs this sanitizer exists to handle.
	const fsBasenameCap = 255 - sidecarTmpReserve
	raw := srcBase
	sanitized := fsutil.SanitiseForFAT(srcBase)

	// Clean path: name didn't trip FAT sanitization AND fits the cap.
	// Pre-fix this branch ran even when sanitization rewrote the name,
	// which let two distinct raw inputs (`Track:A.flac` + `Track*A.flac`)
	// collapse onto the same sanitized output and silently overwrite each
	// other's variant via os.Rename. The `sanitized == raw` clause closes
	// that hole — any name that touched sanitization falls through to the
	// raw-bytes SHA8 suffix path so distinct sources stay distinct on disk.
	//
	// The `sanitized == raw` byte-compare is a cheap O(len(srcBase))
	// pre-check; it gates the more expensive `fmt.Sprintf` so names that
	// DID get rewritten (classical-music libraries with colons + question
	// marks are the common case) skip the string allocation entirely
	// (Gemini medium on PR #280).
	if sanitized == raw {
		candidate := fmt.Sprintf("%s.%s.flac", sanitized, variantID)
		if len(candidate) <= fsBasenameCap {
			return candidate
		}
	}
	// Disambiguation path. Hash the RAW (pre-sanitization) bytes — hashing
	// the sanitized form was the original bug (`Track:A.flac` and
	// `Track*A.flac` sanitize identically, so they hashed identically too).
	// Note: Unicode normalisation drift (NFC vs NFD of the same character)
	// does NOT collapse here because sanitiseForFAT only rewrites ASCII
	// target bytes and leaves multi-byte sequences alone — the raw bytes
	// of the two forms differ, so the SHA8 differs even when the visible
	// glyph matches. A future refactor that adds Unicode normalisation
	// INSIDE sanitiseForFAT would re-open the collision; a regression test
	// guards this.
	sha8 := nameHash(raw)
	// Reserved budget for: "~<sha8>." + variantID + ".flac".
	suffix := fmt.Sprintf("~%s.%s.flac", sha8, variantID)
	budget := fsBasenameCap - len(suffix)
	if budget < 8 {
		// Pathological: variantID alone consumes the budget. Fall back to
		// a fully-hash-named filename — losing the source-mirror property
		// but guaranteeing a valid, bounded name. It MUST still encode the
		// variant: the prior `v.<sha8>` + oversized suffix form both blew
		// the budget (it re-appended the too-long suffix) AND — had the
		// suffix been dropped — would have collided two variants of the
		// same source (violating the VariantID-suffix invariant). Hash the
		// variantID too. In practice variantID is ~25 chars, so this
		// branch is dead under realistic configs.
		return fmt.Sprintf("v.%s.%s.flac", sha8, nameHash(variantID))
	}
	if len(sanitized) <= budget {
		return sanitized + suffix
	}
	// Middle-truncate: keep `head + ".." + tail`, then append suffix.
	// UTF-8-safe rune-boundary clip: byte-level slicing could land in
	// the middle of a multi-byte rune ("Dvořák" mid-truncated at byte
	// 2 would corrupt the `ř`). Use `truncateUTF8AtMost` which scans
	// rune boundaries up to the byte budget.
	half := (budget - 2) / 2
	if half < 1 {
		return fsutil.TruncateUTF8AtMost(sanitized, budget) + suffix
	}
	// On an odd budget, give the leftover byte to the head so
	// `head + ".." + tail` uses the full budget instead of dropping a
	// byte of naming context (matters for long classical filenames).
	head := fsutil.TruncateUTF8AtMost(sanitized, budget-2-half)
	tail := fsutil.TruncateUTF8FromEnd(sanitized, half)
	return head + ".." + tail + suffix
}

// portableFolder is the name a copy's path gives a folder that is called name
// in the library, one every drive the copies may go to takes. On Linux a FAT32
// or exFAT drive refuses a folder with a control character or any of
// `: * ? " < > | \` in its name and stores `R.E.M.` as `R.E.M`; FAT32 refuses a
// final space as well, and Windows drops final dots and spaces itself.
//
// A name with none of that stays as it is. Any other gets `_` for each of those
// characters (fsutil.SanitiseForFAT leaves the control characters, and a file's
// name keeps them, or its copy would move), loses its final dots and spaces, is cut to
// fit 255 bytes, and ends in `~` and nameHash of the name as it was in the
// library. That hash is what keeps `A:B`, `A?B` and `A_B` three folders, on a
// drive that takes `A:B` and `a:b` for one name too; made from the changed name
// it would not. A name that already ends like that is changed as well: a real
// folder `A_B~5a33e15d` would otherwise get the copies of `A:B` beside its own.
func portableFolder(name string) string {
	const nameCap = 255 // ext4's limit in bytes; exFAT and NTFS count UTF-16 units, never more
	safe := strings.Map(func(r rune) rune {
		if r < ' ' {
			return '_'
		}
		return r
	}, fsutil.SanitiseForFAT(name))
	if safe == name && strings.TrimRight(name, ". ") == name && len(name) <= nameCap && !endsInNameHash(name) {
		return name
	}
	hash := "~" + nameHash(name)
	return strings.TrimRight(fsutil.TruncateUTF8AtMost(safe, nameCap-len(hash)), ". ") + hash
}

// endsInNameHash reports whether name ends in `~` and eight hex digits, as a
// name portableFolder changed does. Capitals count: a drive that folds case
// takes `A_B~5A33E15D` for the folder of `A:B`.
func endsInNameHash(name string) bool {
	i := len(name) - 9
	if i < 0 || name[i] != '~' {
		return false
	}
	_, err := hex.DecodeString(name[i+1:])
	return err == nil
}

// nameHash is the first eight hex digits of name's SHA-256, which tell apart the
// names this layout changes, of files and folders alike.
func nameHash(name string) string {
	sum := sha256.Sum256([]byte(name))
	return hex.EncodeToString(sum[:4])
}

// The FAT-sanitize + UTF-8-truncate primitives this file used to define
// (sanitiseForFAT / truncateUTF8AtMost / truncateUTF8FromEnd) now live in
// internal/fsutil, shared with internal/analyze's waveform sidecars.

// soxNoGlob stands among the options of every file name this package gives
// sox, to read or to write: directly before the name, or before a `-t` that
// already stood there. sox expands wildcards (`[ ]`, `?`, `*`, and also `{ }`
// and a backslash) in its file names by itself, with no shell involved: for
// a [1].flac it read the neighbour a 1.flac, and for Why?.flac that file and
// Why!.flac, one after the other (backlog B1828). The option is about the one
// name that follows it, so each name has its own. Standard input's `-` is no
// file name and never has it. Neither do the names of the four `sox --i`
// calls (soxFileDuration and soxFileSamples here, soxDuration and
// probeChannels in internal/analyze): `--i` expands nothing, and refuses the
// option.
const soxNoGlob = "--no-glob"

// directInput is the input portion of the argv where sox reads the source
// itself, for SoxArgs and Run alike.
func (j JobSpec) directInput() []string {
	return []string{soxNoGlob, j.SourceAbsPath}
}

// SoxArgs builds the argv for the sox invocation. Returns the
// exact slice exec.Command will receive (including the leading
// input/output sentinels), a JSON-friendly settings string for
// `track_variants.sox_settings` (forensic record of what produced
// this sidecar), and the two paths the run works with: the FINAL
// sidecar path and the temp path sox is told to write.
//
// **Not idempotent in its temp path**: each call mints a fresh
// per-job token (see sidecarTmpTokenHexLen). A caller that needs the
// temp path MUST use the value returned by the SAME call that produced
// the argv it runs — never re-derive it from a second call. Returning
// finalPath alongside is what lets RunSox honour that: it re-derives
// nothing, so the rename target is exactly the path sox was told to
// write, minus a token RunSox never has to know about. The two
// settings-only callers (`Pool.processJob`, `cmd/bridge` upscale) discard
// both paths.
//
// Everything except the temp token is a pure function of the JobSpec, so
// unit tests can still pin the exact command shape without invoking sox.
//
// Quality preset → `rate` flag mapping:
//
//	QualityVeryHigh → "-v"  (very high; ~95 dB stopband, 32-bit internal)
//	QualityHigh     → "-h"
//	QualityMedium   → "-m"
//
// `dither -s` is shaped TPDF dither when truncating the 32-bit
// internal float to the 24/32-bit integer FLAC output. Required
// for audible transparency at 24-bit and benign at 32-bit (the
// dither noise is below the LSB).
//
// `-G` (gain-guard, leading global option) instructs sox to pre-
// scan the input for the headroom needed to prevent clipping
// through the rate-conversion + dither pipeline and apply a
// matching attenuation. Required for upscaling 0 dBFS-mastered
// material (most modern pop / loudness-war masters): without it,
// intersample peaks the rate filter reconstructs above 0 dBFS
// would clip on the integer FLAC output. The attenuation is
// computed from the actual peak — typically well under 1 dB and
// inaudible — and only fires when the source has the headroom
// problem. Cost is one extra peak-scan pass; invisible against
// the rate-conversion CPU dominating the run.
//
// `rate … -L` pins LINEAR phase response on the resampler. This is
// already sox's default for the `rate` effect, so the pinned form is
// byte-identical to the prior unpinned `rate -v <Hz>` output — verified
// with deterministic `sox -R` runs (the signal-path md5 matches; only
// the always-present dither PRNG differs run-to-run). Pinning it is pure
// defense: a future sox release that changed the default phase could
// otherwise silently flip our cached variants to minimum/intermediate
// phase, and it lets the admin worker grid label the chain "linear
// phase" truthfully. Because the deterministic output is unchanged, NO
// VariantSchemaVersion bump / regeneration is required — existing
// sidecars stay valid.
func (j JobSpec) SoxArgs() (args []string, settings string, finalPath string, tmpPath string) {
	return j.soxArgsFrom(j.directInput(), "sox")
}

// soxArgsFrom is SoxArgs with the INPUT portion of the argv supplied by the
// caller, so the sox-direct path and the ffmpeg-pipe path share one definition
// of the effects chain. Everything downstream of the input — gain guard,
// target bits, FLAC output, rate, dither — is identical either way, which is
// what makes a piped sidecar the same transform as a direct one.
//
// `decoder` is recorded in the settings blob (the forensic record of what
// produced this sidecar). It is NOT on the wire: `track_variants.sox_settings`
// has no json tag on manifest.Variant.
func (j JobSpec) soxArgsFrom(input []string, decoder string) (args []string, settings string, finalPath string, tmpPath string) {
	rateFlag := j.rateFlag()
	// Output goes to `<sidecar>.<token>.tmp` so the rename(2) at the
	// end of `RunSox` is atomic. Sox normally picks the encoder
	// from the output filename's last extension — which here is
	// `.tmp`, not `.flac`, and sox bombs with
	//   `sox FAIL formats: no handler for file extension 'tmp'`.
	// Force the format explicitly via `-t flac` on the output
	// argument so sox ignores the filename and writes FLAC. (Bug
	// found post-merge of PR #126: enqueue worked but every sox
	// invocation failed during the worker pool's actual run.)
	//
	// Compute BOTH paths from the SINGLE SidecarPath() call and return
	// them: RunSox re-derives nothing, so it never re-hashes an over-cap /
	// FAT-sanitised filename and the rename target is GUARANTEED to match
	// the exact path sox was told to write — no independent recomputation
	// to drift (Q2). The token is what keeps two workers holding the same
	// spec off one temp path (see sidecarTmpTokenHexLen); it is also why
	// RunSox can no longer recover finalPath by trimming the suffix.
	finalPath = j.SidecarPath()
	tmpPath = finalPath + "." + nextSidecarTmpToken() + sidecarTmpSuffix
	// --temp is global and must name a directory that exists before sox
	// runs. -G keeps the post-rate signal in one int32 file (duration ×
	// target rate × channels × 4) and, with no --temp, that file is
	// tmpfile(3) in the system temp dir, which nothing budgets. The
	// directory is the render scratch the DSD chain already uses, so one
	// purge and one pre-flight cover both. It is not part of the settings
	// blob: a path there would change a rendition's identity.
	args = append([]string{"--temp", renderScratchDir(j.TempDir), "-G"}, input...)
	args = append(args,
		"-b", strconv.Itoa(j.TargetBits),
		soxNoGlob, "-t", "flac",
		tmpPath,
		"rate", rateFlag, "-L", strconv.Itoa(j.TargetSampleRate),
		"dither", "-s",
	)
	settings = fmt.Sprintf(
		`{"resampler":"sox","decoder":%q,"quality":%q,"rateFlag":%q,"phase":"linear","targetRate":%d,"targetBits":%d,"guard":true,"schemaVersion":%q}`,
		decoder, j.Quality, rateFlag, j.TargetSampleRate, j.TargetBits, VariantSchemaVersion)
	return args, settings, finalPath, tmpPath
}

// PickTargetRate decides the output sample rate from the source
// rate when the operator passed `--target-rate auto`. Picks the
// highest integer-ratio target within the 44.1/48 family that
// stays at or below 192 kHz — the sweet spot for modern DACs'
// integer-ratio oversampling filters:
//
//	44100  → 176400 (4× — two octaves above source)
//	88200  → 176400 (2× — one octave above source)
//	176400 → 0 (skip; source is already at the auto target)
//	48000  → 192000 (4×)
//	96000  → 192000 (2×)
//	192000 → 0 (skip)
//	other  → 0 (don't auto-pick a target for unfamiliar rates)
//
// Returns 0 when no auto target makes sense; callers treat 0 as
// "skip this track". Operators with DACs that prefer a higher
// rate (Chord M-Scaler at 705.6) override via explicit `--target-
// rate 705600`.
func PickTargetRate(sourceRate int) int {
	switch sourceRate {
	case 44100, 88200:
		return 176400
	case 48000, 96000:
		return 192000
	default:
		return 0
	}
}

// OptimizeEligible returns true when the source is structurally
// higher fidelity than any CarPlay route accepts. Pre-filters at
// the eligibility layer so the downstream rate-resolver isn't
// called on no-op candidates.
//
// Carries `sourcePath` AND `codec` so legacy DB rows scanned before
// the codec column was populated (codec == "") can fall back to
// the on-disk extension. Without that fallback, `bridge optimize
// --all` on a pre-upgrade library would silently skip every track
// until the operator runs a destructive full re-scan to backfill
// the codec column.
//
// Eligibility:
//   - PCM-only (DSD / lossy MP3/AAC / unknown rejected).
//     .m4a is treated as PCM-candidate because ALAC-in-M4A is the
//     common lossless case; AAC-in-M4A fails the rate/bits gate at
//     the bottom (lossy is always 44.1/16 in practice).
//   - Higher than CarPlay floor: sourceRate > 48000 OR sourceBits > 16.
//     Already-at-floor 44.1/16 and 48/16 sources return false.
func OptimizeEligible(sourcePath, codec string, sourceRate, sourceBits int) bool {
	c := strings.ToUpper(strings.TrimSpace(codec))
	isPCM := c == "FLAC" || c == "ALAC" || c == "WAV" || c == "AIFF" || c == "PCM"

	if c == "" {
		// .aifc is deliberately absent, as in the SQL mirror
		// (optimizeEligibleSQL): the extension cannot say whether an
		// AIFF-C is compressed, and the extractor names a read one by its
		// encoding (backlog B124).
		ext := strings.ToLower(filepath.Ext(sourcePath))
		isPCM = ext == ".flac" || ext == ".wav" ||
			ext == ".aif" || ext == ".aiff" || ext == ".m4a"
	}

	if !isPCM {
		return false
	}
	return sourceRate > 48000 || sourceBits > 16
}

// TargetRateForOptimize picks the CarPlay-compatible downsample
// target while preserving sample-rate-family alignment so SoX
// takes the integer-ratio fast path:
//
//	44.1k family (44100 / 88200 / 176400) → 44100  (exact /1, /2, /4)
//	48k family   (48000 / 96000 / 192000) → 48000  (exact /1, /2, /4)
//	Anything else (rare/exotic) → 48000  (broader compatibility floor)
//
// Wired CarPlay accepts up to 16-bit / 48 kHz uncompressed LPCM,
// wireless CarPlay encodes through a 16-bit / 48 kHz AAC pipeline,
// so 48 kHz is just as valid a CarPlay target as 44.1 kHz — picking
// the same family as the source avoids the fractional-resample CPU
// cost (`96000/44100 = 2.176…`) and the resampling artifacts a
// variable-rate filter has to defend against.
func TargetRateForOptimize(sourceRate int) int {
	if sourceRate%48000 == 0 {
		return 48000
	}
	if sourceRate%44100 == 0 {
		return 44100
	}
	return 48000
}

// ResolveTargetRateForOptimize is the optimize-kind analog of
// `ResolveTargetRate`. Pure pick — returns the family-preserving
// target rate unconditionally. Eligibility is the authoritative
// gate (see `OptimizeEligible`); this function does NOT
// re-evaluate "is the source already at the target".
//
// **Why no rate-only skip**: a 44.1/24 source is at the target
// rate (44.1k) but `OptimizeEligible` correctly returns true
// (bits > 16 → needs 24→16 downsample). A previous version of
// this function returned 0 when `sourceRate <= target`, which
// silently skipped legitimate bit-only optimize candidates at
// every call site that checked `if target == 0 { skip }`. The
// gate AND the resolver must agree on eligibility for the bit-
// only case to flow through. Per Gemini bot review on PR #270.
//
// **Don't reuse `ResolveTargetRate`** — its `target <= sourceRate`
// branch is correct for upscale (refuse downsampling), but wrong
// for optimize.
func ResolveTargetRateForOptimize(sourceRate int) (int, error) {
	if sourceRate <= 0 {
		return 0, fmt.Errorf("source rate must be positive, got %d", sourceRate)
	}
	return TargetRateForOptimize(sourceRate), nil
}

// ResolveTargetRate converts the user-facing `--target-rate` flag
// (string, possibly "auto") into the integer Hz value to feed
// into SoxArgs. Returns (0, nil) when the resolution is "skip
// this source" (auto + already at/above target, or a deliberate
// integer at/below the source). Returns (>0, nil) when there's a
// real target. Returns (0, err) on a malformed flag.
func ResolveTargetRate(flagValue string, sourceRate int) (int, error) {
	flagValue = strings.TrimSpace(flagValue)
	if flagValue == "" || flagValue == "auto" {
		auto := PickTargetRate(sourceRate)
		if auto <= sourceRate {
			return 0, nil
		}
		return auto, nil
	}
	target, err := strconv.Atoi(flagValue)
	if err != nil {
		return 0, fmt.Errorf("invalid target rate %q: %w", flagValue, err)
	}
	if target <= 0 {
		return 0, fmt.Errorf("target rate must be positive, got %d", target)
	}
	if target <= sourceRate {
		// Never downsample. Source already at or above target
		// is a "nothing to do" case.
		return 0, nil
	}
	return target, nil
}

// RunSox executes one JobSpec, writes the sidecar to disk, and
// returns the on-disk size on success. Atomic-rename pattern: the
// sox output goes to `<sidecar>.<token>.tmp`, then we `os.Rename` to
// the final path on success — a crash mid-conversion leaves at most a
// `.tmp` file behind (cleaned up by `bridge upscale --gc`, which reaps
// by "not a known sidecar path" and so is name-shape-agnostic).
//
// The token makes the temp path per-JOB rather than per-SPEC, which is
// what lets two workers legitimately holding the same spec (DropInflight
// + re-submit) run concurrently without unlinking or publishing each
// other's in-progress output. See sidecarTmpTokenHexLen.
//
// The `sox` binary is located via PATH. Caller is expected to have
// already probed for it via PrecheckSox; we don't repeat the probe
// here so a worker-pool body doesn't pay the LookPath cost per
// iteration.
//
// **Cancellation**: ctx is plumbed via `exec.CommandContext`. A
// SIGINT to the CLI / SIGTERM to `bridge serve` cancels the
// outer context, exec.CommandContext SIGKILLs the in-flight sox
// process, and we clean up the partial `.tmp`. Without this a
// half-converted album could hang the operator's terminal until
// the largest file finishes (Gemini bot review on PR #108).
//
// Output directory created if missing — `bridge upscale` only
// guarantees DataDir exists, not the `transcoded` subdir.
func RunSox(ctx context.Context, j JobSpec) (int64, string, error) {
	r, err := Run(ctx, j)
	return r.SizeBytes, r.Settings, err
}

// Run is RunSox's full-result form: the same job, returning RunResult so a
// DSD rendition's measured gain travels with its size and settings. RunSox
// stays as the (size, settings, error) view for the pool's runner seam.
func Run(ctx context.Context, j JobSpec) (RunResult, error) {
	// A source that changed after its row was written is not rendered: its
	// bytes are not the version the stamp records, so the serve path would
	// refuse the result (source_version.go). First, before a decoder probe,
	// a scratch file or an album-gain claim: a job can wait in a queue for
	// hours behind a library-wide batch, and every enqueuer's own check is
	// as old as the job.
	if err := j.sourceChanged("not rendered"); err != nil {
		return RunResult{}, err
	}
	// A variants directory that reads as a volume not mounted while the
	// catalog records renditions in it is written nothing, the DSD chain's
	// sidecar directory included: one rendition there would read the
	// directory as mounted to every reaper (output_guard.go).
	if err := j.checkOutput(ctx); err != nil {
		return RunResult{}, err
	}
	// Both paths come from SoxArgs's single SidecarPath() computation (Q2) —
	// no re-hash here, and the rename target below is exactly the path sox
	// wrote. tmpPath carries a per-job token, so it MUST be the value from
	// THIS call (a second SoxArgs() would mint a different one).
	// Route BEFORE building the argv: the ffmpeg path replaces the input
	// portion with a stdin descriptor, and everything downstream is shared.
	// Deciding here rather than at enqueue means a toolchain installed after
	// a job was queued is picked up by the run.
	// Only the MP4 and DSD families can route anywhere but sox-direct, and
	// ProbeSox is a fork+exec — so gate on the cheap extension check and
	// keep this function's documented "no probe per iteration" contract for
	// every source that behaves exactly as it did before the fallback
	// existed. FFmpegSnapshot is cached the same way ProbeSox is.
	route := routeSoxDirect
	// ff is the snapshot the route is decided on, kept so a source it gives
	// no route can say what this host lacks (missingDecodeTool).
	var ff FFmpegInfo
	if needsDecodeRouting(j.SourceAbsPath) {
		ff = FFmpegSnapshot()
		route = decodeRouteFor(
			SnapshotOrOpen(func() (SoxInfo, error) { return ProbeSox(ctx) }),
			ff, j.SourceAbsPath)
	}
	if route == routeFFmpegDSDPipe {
		// The DSD chain owns its own scratch, temp sidecar and publish; see
		// dsd_render_chain.go.
		return j.renderDSD(ctx)
	}
	// Fail closed the other way: a job the caller marked DSD that did NOT
	// route to the DSD chain must not run at all. The route above is
	// chosen from the EXTENSION + the decoder probe; the eligibility gates
	// admit a row on its CODEC, and the probe can say no — so this is the
	// one place the two views are reconciled. See ErrDSDDecodeUnavailable.
	if j.SourceIsDSD {
		err := fmt.Errorf("%w (route %s, source %q)",
			ErrDSDDecodeUnavailable, route, filepath.Base(j.SourceAbsPath))
		// A .dsf / .dff that did not route to the DSD chain is one this
		// host's ffmpeg cannot decode: a fact about the host, which strikes
		// no source (tool_unavailable.go). A DSD-flagged row under another
		// extension is a fact about the row, and keeps its strike.
		if class := decodeClassOf(j.SourceAbsPath); class == classDSD {
			tool, reason := missingDecodeTool(ff, class)
			return RunResult{}, markToolUnavailable(tool, reason, err)
		}
		return RunResult{}, err
	}
	input := j.directInput()
	var geo sourceGeometry
	if route == routeFFmpegPipe {
		var perr error
		if geo, perr = probeSourceGeometry(ctx, j.SourceAbsPath); perr != nil {
			return RunResult{}, perr
		}
		input = soxStdinInputArgs(geo)
	}
	args, settings, finalPath, tmpPath := j.soxArgsFrom(input, route.String())
	// sox --temp refuses a directory that is not there (exit 2, before any
	// audio), and the gain-guard file lands in it. The same mkdir the DSD
	// chain uses; a volume that will not take the directory is the host's.
	scratchDir := renderScratchDir(j.TempDir)
	if err := j.mkdirScratch(scratchDir); err != nil {
		return RunResult{}, markOutputFault(outputScratch, scratchDir, fmt.Errorf("mkdir render scratch dir: %w", err))
	}
	// v1.4 source-mirrored layout: sidecars land under
	// <OutputDir>/<libRel-dirname>/<filename>. The parent of
	// finalPath may NOT exist yet (first variant in a new album
	// folder) — MkdirAll on the parent covers both the OutputDir
	// root case AND the per-album subdir case. Pre-v1.4 only
	// needed MkdirAll(j.OutputDir); the per-file form is now
	// the load-bearing call (CodeRabbit CRITICAL on PR D1).
	//
	// fsutil.MkdirAll, so a `sudo bridge upscale` over a service install
	// leaves album directories the service can write (each takes the
	// owner of the directory it is created in).
	//
	// Every step here that writes to the variants directory marks its own
	// failure: a directory this host will not let the job write is a fact
	// about the host, which strikes no source (output_fault.go).
	//
	// The guard is asked again first: its answer at the start is as old as
	// the probes and the scratch since, and a volume can go in that time
	// (backlog B727's second round). It costs the probe alone while the
	// directory reads as mounted.
	if err := j.checkOutput(ctx); err != nil {
		return RunResult{}, err
	}
	sidecarDir := filepath.Dir(finalPath)
	if err := fsutil.MkdirAll(sidecarDir, 0o755); err != nil {
		return RunResult{}, markOutputFault(outputVariants, sidecarDir, fmt.Errorf("mkdir sidecar dir: %w", err))
	}
	// Defensive: clear any stale .tmp from a previous interrupted
	// run so SoX's open(O_CREAT) doesn't trip on prior crash debris.
	_ = os.Remove(tmpPath)

	// `cleanup := true; defer …` mirrors writeArtworkAtomicStream's
	// pattern in internal/enrich. Cleared on the success path after
	// the atomic rename; otherwise the deferred remove reaps the
	// .tmp on every error / panic exit, so a future maintainer can
	// add an early return without remembering the manual remove.
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	// Created here, before sox runs, so a directory that refuses new files
	// fails in this process's open, by type, and not in sox's message. sox,
	// not this process, writes the sidecar, so as root it was root's:
	// created with the install's owner (the replaced rendition's, or its
	// directory's), it keeps that owner, since sox opens its output with
	// O_TRUNC. Nothing on Windows, where sox creates it (createOutput).
	if err := createOutput(tmpPath, finalPath); err != nil {
		return RunResult{}, markOutputFault(outputVariants, sidecarDir, fmt.Errorf("create sidecar: %w", err))
	}

	switch route {
	case routeFFmpegPipe:
		if _, err := runFFmpegPipe(ctx, args, ffmpegDecodeArgs(j.SourceAbsPath)); err != nil {
			return RunResult{}, err
		}
	default:
		// routeNone lands here too: sox is given the source and refuses
		// it with its own diagnostic, which is a better error than one
		// this function could invent.
		cmd := exec.CommandContext(ctx, "sox", args...)
		// Capture combined stdout/stderr for the error path — sox
		// writes its diagnostics to stderr and they're invaluable when
		// debugging "this one file fails".
		out, err := cmd.CombinedOutput()
		if err != nil {
			err = fmt.Errorf("sox: %w (stderr: %s)", err, strings.TrimSpace(string(out)))
			// routeNone is the probe saying no decoder on this host reads
			// the source's format (an MP4 file when sox has no MP4 reader
			// and ffmpeg or ffprobe is missing), so sox's refusal is about
			// this host's toolchain, not the file.
			if route == routeNone {
				tool, reason := missingDecodeTool(ff, decodeClassOf(j.SourceAbsPath))
				return RunResult{}, markToolUnavailable(tool, reason, err)
			}
			return RunResult{}, err
		}
	}
	whole, err := j.verifyRendition(ctx, route, geo, tmpPath, sidecarDir)
	if err != nil {
		return RunResult{}, err
	}
	// Atomic rename on success. Same FS as DataDir so this is a
	// rename(2), not a copy. Refused for a source that changed while it
	// rendered (source_version.go).
	size, err := j.publishSidecar(ctx, tmpPath, finalPath)
	if err != nil {
		return RunResult{}, err
	}
	cleanup = false // success — keep the now-renamed final file
	logger.Debug("sox ok",
		"path", j.SourceLibraryRel,
		"variant", j.VariantID(),
		"sidecar_bytes", size)
	return RunResult{SizeBytes: size, Settings: settings, BitsPerSample: whole.info.bitsPerSample}, nil
}

// verifyRendition proves the rendition sox wrote at tmpPath whole before
// Run publishes it, and returns the stream it read so the published row
// is labelled from that file's STREAMINFO. sox exits 0 after a write it
// could not make (a variants volume that filled, or its own -G temporary
// file), so its exit status says nothing about the file: it is read, and
// published only whole, at the length and bit depth its job asked for
// (rendition_complete.go).
func (j JobSpec) verifyRendition(ctx context.Context, route decodeRoute, geo sourceGeometry, tmpPath, sidecarDir string) (flacStream, error) {
	whole, err := j.wholeRendition(tmpPath, sidecarDir)
	if err != nil {
		return flacStream{}, err
	}
	if route != routeFFmpegPipe {
		got := probeDuration(ctx, j.SourceAbsPath)
		return whole, j.guardTempShort(got, j.SourceChannels, j.renditionLengthDisagrees(got, whole))
	}
	// ffmpeg exits 0 on a truncated-but-openable source too, so the pipe's
	// reference is what the container claims: a whole stream shorter than
	// that is a partial decode. Nothing is committed on a mismatch, so the
	// candidate re-flows once the source is whole — the same self-healing
	// shape internal/analyze uses.
	produced := whole.seconds()
	if decodeLengthDisagrees(geo.Duration, produced) {
		return flacStream{}, j.guardTempShort(geo.Duration, geo.Channels, fmt.Errorf("%w: source %.3fs, produced %.3fs (%s)",
			ErrFFmpegDecodeIncomplete, geo.Duration, produced, j.SourceLibraryRel))
	}
	return whole, nil
}

// SoxInfo is the result of ProbeSox: where sox lives, its version, and —
// crucially for the bridge's pipeline — whether the build has FLAC support.
// The bridge forces `-t flac` for every conversion (see SoxArgs), so a
// FLAC-less sox passes the bare runnable check but fails EVERY job at
// runtime. FormatsKnown lets callers stay conservative: act on a confirmed
// FLAC-absence only, never on an unparseable help output.
type SoxInfo struct {
	Path         string
	Version      string   // e.g. "v14.4.2"; "" if the banner couldn't be parsed
	Formats      []string // lowercased AUDIO FILE FORMATS tokens
	FormatsKnown bool     // true iff the format block was found+parsed
	HasFLAC      bool     // Formats contains "flac"
}

// soxLookPath / soxProbeCommand are the test seams for ProbeSox —
// production points them at exec.LookPath / exec.CommandContext; tests
// inject a fake binary path + canned `sox --help` output so the full probe
// flow runs deterministically WITHOUT a real sox on the host (mirrors
// tailscale.commandContext, manifest.renameFunc). Tests MUST restore both
// via t.Cleanup; production code MUST NOT mutate them.
var (
	soxLookPath     = exec.LookPath
	soxProbeCommand = exec.CommandContext
)

// soxSectionHeaderRE matches a sox --help section header line —
// "AUDIO FILE FORMATS:", "AUDIO DEVICE DRIVERS:", "EFFECTS:", etc. Headers
// are an ALL-CAPS word group ending in a colon at column 0; the lowercase
// format tokens never match, so we terminate the format block on the NEXT
// header regardless of its name (robust to sox builds that reorder or omit
// later sections).
var soxSectionHeaderRE = regexp.MustCompile(`^[A-Z][A-Z0-9 /]*:`)

// soxAudioFileFormatsRE locates the start of the formats block. Matching the
// ORIGINAL text case-insensitively (rather than strings.ToUpper(text) +
// Index) avoids a full-output allocation per call AND is byte-accurate: a
// non-ASCII char before the header whose uppercase form differs in byte
// length would shift a ToUpper-derived index and corrupt the slice.
var soxAudioFileFormatsRE = regexp.MustCompile(`(?i)AUDIO FILE FORMATS:`)

// ProbeSox locates sox on PATH and inspects it with a SINGLE `sox --help`
// spawn — the help output carries both the version banner and the
// "AUDIO FILE FORMATS:" block, so one process call yields everything. The
// error contract matches the old PrecheckSox exactly (ErrSoxMissing when
// the binary is absent; a wrapped error on timeout / can't-start) so all
// existing callers' errors.Is checks keep working.
//
// **Bounded by a 2 s timeout** (PR #108) wrapped around the INCOMING ctx:
// a parent cancellation (CLI ^C, server shutdown) aborts the spawn early,
// while the 2 s cap still applies when called via PrecheckSox(Background())
// so a wedged PATH wrapper / hung sox can't deadlock startup.
//
// **Locale-pinned** (LC_ALL/LANG/LANGUAGE=C) so a translated help text
// can't defeat the header match; CombinedOutput because some builds print
// --help to stderr. A non-zero --help exit is NOT treated as failure (sox
// --help legitimately exits non-zero on some builds) — only an empty
// result or a timeout is.
func ProbeSox(ctx context.Context) (SoxInfo, error) {
	var info SoxInfo
	path, err := soxLookPath("sox")
	if err != nil {
		return info, fmt.Errorf("%w: %v", ErrSoxMissing, err)
	}
	info.Path = path

	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := soxProbeCommand(ctx, path, "--help")
	cmd.Env = append(os.Environ(), "LC_ALL=C", "LANG=C", "LANGUAGE=C")
	// The 2 s kills the process it started, but CombinedOutput then waits
	// for its output pipe to close, which a child of a PATH wrapper that
	// outlives it can hold open: the probe, and serve's background probe
	// with it (soxToolchainCache.refresh), waited as long as that child
	// lived. WaitDelay closes the pipe that much after the kill (backlog
	// B142, a pre-merge review).
	cmd.WaitDelay = soxProbeWaitDelay
	out, runErr := cmd.CombinedOutput()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return info, ErrSoxProbeTimeout
	}
	text := string(out)
	if strings.TrimSpace(text) == "" {
		// No output at all — couldn't actually run sox. Surface the
		// underlying error (matches the old --version failure path).
		if runErr != nil {
			return info, fmt.Errorf("sox --help failed: %w", runErr)
		}
		return info, fmt.Errorf("sox --help produced no output")
	}
	info.Version = parseSoxVersion(text)
	info.Formats, info.FormatsKnown = parseSoxFileFormats(text)
	for _, f := range info.Formats {
		if f == "flac" {
			info.HasFLAC = true
			break
		}
	}
	return info, nil
}

// PrecheckSox returns nil if `sox` is on PATH and runnable. It is a thin
// wrapper over ProbeSox (one probe implementation, no duplication); the
// FLAC-aware callers use ProbeSox directly while the boolean-only sites
// (e.g. the public /v1/upscale/stats adapter) keep this signature.
func PrecheckSox() error {
	_, err := ProbeSox(context.Background())
	return err
}

// parseSoxVersion extracts the sox version token ("v14.4.2") from the
// "sox: SoX v14.4.2" banner present in --help / --version output.
// Best-effort and cosmetic. Returns "" when absent OR when the token has no
// digit — some builds (notably Homebrew HEAD) print a bare "SoX v" with no
// number, which is not a useful version to surface.
func parseSoxVersion(text string) string {
	const marker = "SoX "
	i := strings.Index(text, marker)
	if i < 0 {
		return ""
	}
	rest := text[i+len(marker):]
	end := strings.IndexFunc(rest, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
	tok := rest
	if end >= 0 {
		tok = rest[:end]
	}
	tok = strings.TrimSpace(tok)
	if strings.IndexFunc(tok, func(r rune) bool { return r >= '0' && r <= '9' }) < 0 {
		return "" // no digit (e.g. bare "v") — not a usable version
	}
	return tok
}

// parseSoxFileFormats extracts the audio file-format tokens from sox --help.
// The block starts at "AUDIO FILE FORMATS:" and runs until the next ALL-CAPS
// section header (soxSectionHeaderRE) or EOF — so it survives single-line,
// flush-left-wrapped, and indented-wrapped layouts without depending on the
// next section's name. Returns (formats, true) when the block is found;
// (nil, false) otherwise (callers then conservatively assume FLAC present).
func parseSoxFileFormats(text string) ([]string, bool) {
	loc := soxAudioFileFormatsRE.FindStringIndex(text)
	if loc == nil {
		return nil, false
	}
	rest := text[loc[1]:] // remainder of the header line + everything after
	var formats []string
	for _, line := range strings.Split(rest, "\n") {
		line = strings.TrimRight(line, "\r")
		if soxSectionHeaderRE.MatchString(strings.TrimSpace(line)) {
			break // next section header terminates the format block
		}
		for _, tok := range strings.Fields(line) {
			formats = append(formats, strings.ToLower(tok))
		}
	}
	return formats, true
}

// ErrSoxMissing is returned by PrecheckSox when `sox` isn't on
// PATH. Test for it via errors.Is so callers can surface a
// targeted install-hint message vs the generic "something went
// wrong" path.
var ErrSoxMissing = errors.New("sox binary not found on PATH")

// soxProbeWaitDelay bounds ProbeSox's wait for the output pipe after its
// deadline killed `sox --help` (exec.Cmd.WaitDelay).
const soxProbeWaitDelay = time.Second

// ErrSoxProbeTimeout is a `sox --help` that did not answer within ProbeSox's
// 2 s: sox is on PATH, and whether it runs is not known (a host swapping, a
// PATH wrapper on a slow mount, a sox that hangs). Unlike ErrSoxMissing it
// is no verdict, and serve's shared probe keeps its last answer through one
// (soxToolchainCache, backlog B142).
var ErrSoxProbeTimeout = errors.New("sox --help timed out after 2s; broken PATH wrapper or hung process")

// CreatedAtNow returns wall-clock UTC nanoseconds — the value
// callers stamp into `track_variants.created_at` on insert.
// Centralised here so test stubs can override (today: a const,
// good enough).
func CreatedAtNow() int64 { return time.Now().UnixNano() }

// soxFormatsForExt maps a source extension to the tokens sox prints in its
// AUDIO FILE FORMATS block that would decode it — ANY match means readable.
//
// A list rather than one token because a format's handler name and its
// extension are not reliably the same word, and builds differ: WAV shows up
// as "wav" and sometimes "wavpcm", and the AIFF family's three extensions
// are covered by overlapping tokens.
//
// The MP4 entries are the point of the whole guard, and are why this must
// be a MAP MISS that fails open rather than an absent key. `.m4a` IS a
// shape the upstream gate forwards (ALAC is lossless, so nothing above
// excludes it), so leaving it unmapped would fail open and allow exactly
// the case this refuses — which is what the first draft did, and what
// TestSoxInfoCanDecode caught. Listing candidate tokens instead means
// every stock build refuses it (none carry them), while a build that grows
// MP4 support is allowed automatically with no code change here.
//
// Only shapes the pipeline can actually be handed are listed: lossy
// sources (manifest.IsLossyCodec) are excluded upstream. The DSD entries
// stay although DSD never routes to sox-direct and decodeRouteFor settles
// it before it asks CanDecode: an extension absent from this map fails OPEN
// below, so without them CanDecode itself would say that sox reads .dsf, on
// a host whose ffmpeg lacks the decoders too.
var soxFormatsForExt = map[string][]string{
	".flac": {"flac"},
	".wav":  {"wav", "wavpcm"},
	".aif":  {"aif", "aiff"},
	".aiff": {"aiff", "aif"},
	".aifc": {"aifc", "aiff"},
	".m4a":  {"mp4", "m4a"},
	".mp4":  {"mp4"},
	".m4b":  {"mp4", "m4a"},
	".m4p":  {"mp4", "m4a"},
	".dsf":  {"dsf"},
	".dff":  {"dff", "dsdiff"},
}

// CanDecodeVia is DecodeCheck for one path, from a probe: what a request for
// one track asks, which has no walk to share a check with.
func CanDecodeVia(probe func() (SoxInfo, error), sourcePath string) bool {
	return DecodeCheck(SnapshotOrOpen(probe))(sourcePath)
}

// DecodeCheck returns the question every gate asks of a source that is not DSD
// before it offers or queues a job for it: can this host decode the file at
// all, through sox or through ffmpeg (decodeRouteFor)? It is asked here and
// nowhere else.
// Five gates asked SoxInfo.CanDecode, which knows sox alone, and so refused
// the hi-res ALAC that a request for the same file took (backlog B1860).
//
// It fails OPEN where CanDecode does, the zero SoxInfo of a missing or failed
// probe included (SnapshotOrOpen): the probe exists to make refusals honest,
// never to lose real work because sox could not be inspected.
//
// It refuses every .dsf and .dff, whatever sox and ffmpeg read. Each gate
// settles a DSD source by the DSDRenderCaps before it asks this, so one that
// comes here is a row the scanner did not record as DSD, for want of a DSD rate
// in the file's header. A yes would hand it to the DSD decoder, with DSD copies
// switched off too.
//
// One check belongs to one walk, one sweep or one request, on one goroutine.
// It takes the ffmpeg snapshot at the first path whose decoder is in question
// (needsDecodeRouting) and keeps it:
//
//   - So that one listing is judged by one answer. ffmpeg can come or go while
//     a walk runs, and the snapshot reads its presence live.
//   - Because a snapshot searches PATH three times, whatever is cached. Taken
//     for every path it cost 20,881 ns and 51 allocations a FLAC, against 24 ns
//     and none for the extension alone: about a second in a walk of 50,000
//     tracks that held no such path.
//
// A path that is not in question gets the zero FFmpegInfo, which changes no
// answer: decodeRouteFor reads it only for the extensions needsDecodeRouting
// selects (TestCanDecodeViaGateChangesNoVerdict), and it grants nothing
// (FFmpegInfo.Available).
func DecodeCheck(info SoxInfo) func(path string) bool {
	ffmpeg := sync.OnceValue(FFmpegSnapshot)
	return func(path string) bool {
		if decodeClassOf(path) == classDSD {
			return false
		}
		var ff FFmpegInfo
		if needsDecodeRouting(path) {
			ff = ffmpeg()
		}
		return decodeRouteFor(info, ff, path) != routeNone
	}
}

// SnapshotOrOpen returns the probe's SoxInfo, or the ZERO value when the probe
// is nil or fails. The zero value carries FormatsKnown=false, which CanDecode
// already treats as fail-open — so the safety default stays expressed in
// exactly one place rather than being re-derived per caller.
//
// Callers that judge MANY sources should take one snapshot for the whole pass
// and reuse it. Not for speed — the cached probe measures ~35ns, so even a
// 25k-track walk pays under a millisecond — but for CONSISTENCY: the cache TTL
// is 30s, and a whole-library walk can outlive it, which would otherwise let
// one batch judge different tracks against different probe results.
func SnapshotOrOpen(probe func() (SoxInfo, error)) SoxInfo {
	if probe == nil {
		return SoxInfo{}
	}
	info, err := probe()
	if err != nil {
		return SoxInfo{}
	}
	return info
}

// CanDecode reports whether this sox build can read the given source file:
// sox's half of the question. decodeRouteFor asks it; a gate asks DecodeCheck,
// which counts ffmpeg too.
//
// It exists because the eligibility gate and the decoder disagreed. ALAC
// clears every check upstream — manifest.IsLossyCodec doesn't list it (it
// is lossless), canSetBitsPerSample allowlists it, and OptimizeEligible
// names "ALAC" outright — so an .m4a reached sox, which has no MP4
// demuxer in any stock build. The job then failed after being advertised
// to the client as eligible: on iOS the wand renders enabled, the user
// taps it, and the work fails downstream.
//
// That path only became reachable when PR #440 started extracting PCM
// geometry for M4A. Before it, SampleRate was nil and the gate refused
// early — which is the honest answer this restores.
//
// Fail-OPEN in two cases, both deliberate:
//
//   - !FormatsKnown — an unparseable `sox --help` must never disable a
//     working install. Same posture as ProbeSox's HasFLAC contract.
//   - an extension absent from soxFormatsForExt — the map covers what the
//     upstream gate lets through; anything else is a shape this guard was
//     not written to judge, and refusing it here would silently narrow
//     the pipeline as a side effect of an unrelated change. (MP4
//     extensions are therefore listed rather than omitted — see the map.)
//
// The check is against the LIVE build's format list, so it also covers
// the minimal-install case ProbeSox's HasFLAC field handles globally: an
// apt sox without libsox-fmt-all can't read FLAC either, and this refuses
// those per-source instead of only at feature-gate time.
func (i SoxInfo) CanDecode(sourcePath string) bool {
	if !i.FormatsKnown {
		return true
	}
	candidates, mapped := soxFormatsForExt[strings.ToLower(filepath.Ext(sourcePath))]
	if !mapped {
		return true
	}
	for _, want := range candidates {
		if slices.Contains(i.Formats, want) {
			return true
		}
	}
	return false
}
