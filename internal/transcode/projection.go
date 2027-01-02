// Projection helpers for operator-driven upscale (v1.3). Two
// responsibilities:
//
//  1. ProjectedSize — pure function estimating the on-disk size of a
//     FLAC variant given the source's (rate, bits, size) and the
//     target's (rate, bits) plus a format-dependent compression
//     factor.
//  2. RequiredFreeBytes — how much has to be free for that size to be
//     written, the one sum every refusal uses; DiskHasHeadroom asks it
//     of a per-platform AvailableDiskSpace probe (see
//     projection_unix.go / projection_windows.go) so that a batch is
//     refused before the worker pool starts writing. disk_room.go asks
//     it again as each conversion starts.
//
// Both surfaces are exercised by the admin pre-flight (Phase 4) and
// by the batch coordinator's Submit path (Phase 3). PR 1 ships the
// helpers so Phase 2's `/api/library/browse-projection` endpoint can
// consume them without further plumbing.

package transcode

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// DefaultDiskSafetyMargin is the headroom fraction applied on top of
// the projected variant size before comparing against AvailableDiskSpace.
// 0.10 = refuse a batch when projected + 10% would consume the free
// space: the projection is an estimate. What stays free whatever is
// written is a number of its own (upscale.minFreeBytes), which
// RequiredFreeBytes adds.
const DefaultDiskSafetyMargin = 0.10

// Compression factors for ProjectedSize. Validated empirically against
// existing track_variants samples in the dev fixture; revisit if real-
// world ratios drift outside these bounds.
//
//   - 16-bit FLAC tends toward ~0.55× the raw PCM size on typical
//     dynamic-range material (classical / jazz). Lower with very
//     sparse signals, higher with electronic / heavily-compressed
//     masters.
//   - 24-bit FLAC carries more LSB noise that FLAC's predictor can't
//     fully model, so the ratio creeps up to ~0.65. The four
//     additional bits per sample are roughly orthogonal to the
//     predictor's residual coding, so the size delta vs 16-bit is
//     close to the bit-depth ratio.
//   - 32-bit cases are rare in this pipeline (target rarely 32);
//     same factor as 24-bit is a defensible upper-bound estimate.
//
// The factor is multiplicative on top of the raw PCM size projection
// — it is NOT the compression ratio relative to source FLAC bytes.
// ProjectedSize composes them correctly.
const (
	FLACCompressionFactor16Bit = 0.55
	FLACCompressionFactor24Bit = 0.65
)

// DefaultCompressionFactor returns the FLAC compression factor matching
// the given target bit depth. Defaults to the 24-bit factor for any
// non-16 value — the larger factor is the conservative direction for
// pre-flight space checks (over-estimates by a few percent at most;
// under-estimating risks the disk-full-mid-batch failure the helper
// exists to prevent).
func DefaultCompressionFactor(targetBits int) float64 {
	if targetBits == 16 {
		return FLACCompressionFactor16Bit
	}
	return FLACCompressionFactor24Bit
}

// ProjectedSize estimates the on-disk size of a FLAC variant produced
// at (targetRate, targetBits) from a source of (sourceSize, sourceRate,
// sourceBits).
//
// The model: rate ratio × bits ratio × compressionFactor × source size.
// Each factor is independent — sample rate scales linearly with byte
// count; bit depth scales linearly within a single PCM frame;
// compression factor captures FLAC's predictor + Rice coding
// efficiency.
//
// All arithmetic is performed in float64 to avoid wrap-around on
// gigabyte-scale sources; the result is converted back to int64 at
// the end. Negative or zero source parameters return 0 — the caller
// (typically the Coordinator's batch walk) should filter those rows
// before calling.
//
// Pure, allocation-free, suitable for hot loops over thousands of
// tracks.
func ProjectedSize(
	sourceSize int64,
	sourceRate, sourceBits int,
	targetRate, targetBits int,
	compressionFactor float64,
) int64 {
	if sourceSize <= 0 || sourceRate <= 0 || sourceBits <= 0 ||
		targetRate <= 0 || targetBits <= 0 || compressionFactor <= 0 {
		return 0
	}
	rateRatio := float64(targetRate) / float64(sourceRate)
	bitsRatio := float64(targetBits) / float64(sourceBits)
	projected := float64(sourceSize) * rateRatio * bitsRatio * compressionFactor
	// math.Round → int64 conversion guards against floating-point drift
	// on edge inputs. Result clamped at MaxInt64 in the (unrealistic)
	// case the projection overflows.
	//
	// `>=` not `>`: float64(math.MaxInt64) rounds UP to 2^63, so a
	// projected value of exactly 2^63 slips a `>` check and then
	// int64(math.Round(...)) wraps to a negative size. Matches the
	// DiskHasHeadroom guard below.
	if projected >= float64(math.MaxInt64) {
		return math.MaxInt64
	}
	return int64(math.Round(projected))
}

// Roles the missing-directory warning uses. A caller passes the one
// that matches the directory it is grading.
const (
	ProbeRoleVariants = "variants dir"
	ProbeRoleScratch  = "scratch"
	ProbeRoleData     = "data dir"
	ProbeRoleLibrary  = "library root"
	ProbeRoleUpload   = "upload staging"
)

// AvailableDiskSpaceNearest probes the free space for `dir`, falling
// back to the closest EXISTING ancestor when `dir` itself doesn't
// exist yet. The variants dir is created lazily (sox writes the first
// sidecar's parents on demand) and a custom `upscale.variantsDir` may
// simply not be mounted — a bare statfs on either returns ENOENT and
// would fail the pre-flight for a batch that is actually fine.
// Probing the nearest ancestor reports the volume the directory WILL
// land on once created.
//
// filepath.Clean first so trailing slashes / relative segments can't
// stall the ancestor walk; termination is the filepath.Dir fixed
// point (`/` on POSIX, `C:\` on Windows). A missing configured dir is
// logged at Warn — on a host whose variants volume failed to mount,
// that line is the operator's signal that the check is now grading
// the wrong (parent) volume. It names the directory by role (variants
// dir, scratch, data dir) and says it is missing. It does not name
// the path.
func AvailableDiskSpaceNearest(dir, role string) (int64, error) {
	dir = filepath.Clean(dir)
	probe := NearestExistingDir(dir)
	if probe != dir {
		if role == "" {
			role = "directory"
		}
		logger.Warn("disk probe: directory missing; probing nearest existing ancestor",
			"role", role)
	}
	return AvailableDiskSpace(probe)
}

// NearestExistingDir is the directory AvailableDiskSpaceNearest probes for
// dir: dir itself, cleaned, or its closest existing ancestor while dir does
// not exist. It logs nothing, for a caller that probes on every request
// (the on-demand pre-flight), where a directory nothing has written yet is
// missing on every request until the first render makes it.
func NearestExistingDir(dir string) string {
	dir = filepath.Clean(dir)
	probe := dir
	for {
		_, err := os.Stat(probe)
		if err == nil {
			return probe
		}
		if !os.IsNotExist(err) {
			// Only NON-EXISTENCE walks up: any other stat failure
			// (permission flap, transient I/O) means the path may
			// well exist — walking past it would grade the wrong
			// parent volume and mask the real fault. Probe the
			// configured dir itself so the probe surfaces the
			// genuine error to the caller.
			return dir
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			// Volume root — probe it anyway and let the probe surface
			// the real error if even the root is unreadable.
			return probe
		}
		probe = parent
	}
}

// SameVolume reports whether a and b are on one volume, each judged where
// AvailableDiskSpaceNearest probes it (the directory, or its closest
// existing ancestor while it does not exist): the device on POSIX, the
// volume serial number on Windows. A pre-flight that budgets two needs (a
// DSD render's Stage A scratch and its rendition, which it holds at once)
// adds them on one volume.
func SameVolume(a, b string) (bool, error) {
	va, err := volumeID(NearestExistingDir(a))
	if err != nil {
		return false, err
	}
	vb, err := volumeID(NearestExistingDir(b))
	if err != nil {
		return false, err
	}
	return va == vb, nil
}

// probeError is a free-space or volume probe that failed: the call that
// failed and the OS's answer, never the directory the probe was asked about.
// That directory is the operator's (a variants dir, a render scratch, the
// data dir), these errors reach the log through the on-demand pre-flight,
// the batch and the sweep, and the console through its free-space panels,
// and a log line names such a directory by its role (ProbeRole*), which the
// caller adds (B604; a POSIX probe said `statfs "<dir>"` until then, and
// Windows' `GetDiskFreeSpaceEx "<dir>"`). Unwrap is the error the probe got,
// so errors.Is and errors.As answer as they did when the text quoted the
// directory: an errno, or os.Stat's *fs.PathError, whose own text names the
// path and so is never this one's (fsutil.ErrorWithoutPath).
type probeError struct {
	// op is the call that failed; "" when err is an *fs.PathError, which
	// names its own.
	op  string
	err error
}

func (e *probeError) Error() string {
	cause := fsutil.ErrorWithoutPath(e.err)
	if e.op == "" {
		return cause
	}
	return e.op + ": " + cause
}

func (e *probeError) Unwrap() error { return e.err }

// errNoDevice is the POSIX volume probe's answer for a stat that carried no
// device.
var errNoDevice = errors.New("no device")

// ErrInsufficientDiskSpace is returned by DiskHasHeadroom when less is
// free than RequiredFreeBytes asks for the projected size. The error embeds
// the numbers so the coordinator can surface them in the operator-facing
// response without re-running the probe.
var ErrInsufficientDiskSpace = errors.New("insufficient disk space")

// InsufficientDiskSpaceError carries the projection details for
// rendering operator-facing messages ("needs 8.2 GB, 4.1 GB free").
// Returned alongside ErrInsufficientDiskSpace via errors.As so
// callers that don't care about the numbers can still match on the
// sentinel.
//
// Its text names the volume by Role, the role of the directory graded, and
// never by Dir: a log line names an operator's directory by its role
// (B604; it quoted Dir until then, which the on-demand pre-flight's refusal
// carried into POST /v1/upscale's Warn and a stale download's Debug). Dir
// stays for a caller that compares the directory graded.
type InsufficientDiskSpaceError struct {
	ProjectedBytes int64
	// RequiredBytes is RequiredFreeBytes of the projection: the safety
	// margin and what stays free are in it.
	RequiredBytes  int64
	AvailableBytes int64
	Dir            string
	// Role is the role of Dir (ProbeRole*), "" for one a caller did not
	// say.
	Role string
}

func (e *InsufficientDiskSpaceError) Error() string {
	role := e.Role
	if role == "" {
		role = "directory"
	}
	return fmt.Sprintf(
		"%s: needs %d bytes free on the %s's volume, what stays free there (upscale.minFreeBytes) counted in, %d available",
		ErrInsufficientDiskSpace.Error(),
		e.RequiredBytes,
		role,
		e.AvailableBytes,
	)
}

func (e *InsufficientDiskSpaceError) Unwrap() error { return ErrInsufficientDiskSpace }

// DiskHasHeadroom probes the free space on the volume containing
// `dir` and returns (ok, freeBytes, err). It refuses (`ok=false` with
// an *InsufficientDiskSpaceError) where that is less than
// RequiredFreeBytes(projectedBytes, minFree). A zero or negative
// projectedBytes is treated as "no work to do" and always returns
// ok=true.
//
// The probe routes through AvailableDiskSpaceNearest, so a `dir`
// that doesn't exist yet (lazily-created variants dir) is graded by
// its closest existing ancestor's volume. Remaining probe errors
// (Statfs failure on an existing path) surface as the returned
// `err`; callers should treat those as "can't check, refuse the
// batch" — silently proceeding risks a disk-full mid-batch.
func DiskHasHeadroom(dir string, projectedBytes, minFree int64, role string) (ok bool, freeBytes int64, err error) {
	// Probed for a projection of 0 too, so callers always get a
	// meaningful freeBytes value.
	freeBytes, err = AvailableDiskSpaceNearest(dir, role)
	if err != nil {
		return false, 0, err
	}
	if err := CheckRoom(freeBytes, projectedBytes, minFree, dir, role); err != nil {
		return false, freeBytes, err
	}
	return true, freeBytes, nil
}

// CheckRoom answers whether free bytes, read of dir's volume, take a write
// of projected bytes that leaves minFree there: nil, or the
// *InsufficientDiskSpaceError with the numbers.
func CheckRoom(free, projected, minFree int64, dir, role string) error {
	required := RequiredFreeBytes(projected, minFree)
	if RoomFor(required, free) {
		return nil
	}
	return &InsufficientDiskSpaceError{
		ProjectedBytes: projected,
		RequiredBytes:  required,
		AvailableBytes: free,
		Dir:            dir,
		Role:           role,
	}
}

// RequiredFreeBytes is how much has to be free on a volume for
// projectedBytes to be written to it: the projection with
// DefaultDiskSafetyMargin on top, and minFree, which stays free whatever is
// written (upscale.minFreeBytes; a negative one counts as 0). A projection
// of 0 or less needs nothing, minFree included: there is nothing to write.
// A sum past MaxInt64 stays there, and RoomFor finds room for it nowhere.
//
// This is THE definition of what a conversion needs: the batch's
// pre-flight, the single conversion's, the console's projection, which has
// to predict exactly what Submit will refuse, and the look each conversion
// takes as it starts (DiskRoom) all ask it. Any surface that renders a
// "needs X, have Y" verdict MUST route through here rather than restating
// the arithmetic: a second copy drifts silently, and the operator gets a
// green panel followed by a 507.
func RequiredFreeBytes(projectedBytes, minFree int64) int64 {
	if projectedBytes <= 0 {
		return 0
	}
	return SaturatingSum(RequiredBytesWithMargin(projectedBytes, DefaultDiskSafetyMargin), minFree)
}

// RoomFor reports whether free bytes cover required ones, as
// RequiredFreeBytes counts them: 0 always. A required figure at MaxInt64 is
// a sum that passed it, or a floor nothing can leave, and is never covered,
// not even by a volume that reports as much.
func RoomFor(required, free int64) bool {
	return required <= 0 || (required < math.MaxInt64 && required <= free)
}

// RequiredBytesWithMargin returns projectedBytes after applying
// safetyMargin — i.e. ceil(projected × (1 + margin)): the margin's half of
// RequiredFreeBytes, which is what a verdict asks.
//
// A negative or NaN margin is clamped to 0; a non-positive projection
// yields 0.
//
// The float-to-int64 conversion needs an overflow guard. The
// multiplication can produce +Inf / NaN / values past MaxInt64 for
// adversarial inputs (giant projectedBytes near MaxInt64, the margin
// pushing it over the float-exponent ceiling). A direct `int64(...)`
// wraps to a NEGATIVE value on overflow, which then passes a
// `required > free` check silently — exactly the disk-full-mid-write
// hazard this exists to prevent, so overflow saturates to MaxInt64
// (refuse) rather than wrapping. Gemini high on PR #199.
//
// (int64 → float64 is exact below 2^53 ≈ 9 PB; projections are many
// orders of magnitude under that, and anything approaching it
// saturates to a refusal anyway.)
func RequiredBytesWithMargin(projectedBytes int64, safetyMargin float64) int64 {
	if projectedBytes <= 0 {
		return 0
	}
	if safetyMargin < 0 || math.IsNaN(safetyMargin) {
		safetyMargin = 0
	}
	requiredF := math.Ceil(float64(projectedBytes) * (1 + safetyMargin))
	switch {
	case math.IsNaN(requiredF) || math.IsInf(requiredF, 1) || requiredF >= float64(math.MaxInt64):
		return math.MaxInt64
	case requiredF < 0:
		return 0
	default:
		return int64(requiredF)
	}
}
