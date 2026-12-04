package directmedia

import (
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/mod/semver"
)

// The classifier (the plan's §5.2 and §5.3, and the library hold's
// contract): one function decides every byte request of the four byte
// routes, per request, from the state the bridge holds when the request
// comes. It is pure: nothing carries a class from one request to another.

// Surface is where a byte request came in.
type Surface int

// The byte routes' surfaces.
const (
	// SurfaceV1 is /v1/read and /v1/download, which apply the legacy cutoff.
	SurfaceV1 Surface = iota + 1
	// SurfaceConsole is /api/player/audio and /api/player/download, the
	// bridge's own page, which the cutoff never refuses.
	SurfaceConsole
)

// String is the surface's name in a log line.
func (s Surface) String() string {
	switch s {
	case SurfaceV1:
		return "v1"
	case SurfaceConsole:
		return "console"
	}
	return "unknown"
}

// Request is one byte request as the classifier judges it.
type Request struct {
	Surface Surface
	// ClientVersion is the request's X-Client-Version as sent; Guard.Admit
	// reads it from the request.
	ClientVersion string
	// Routed is a track proxied from an upstream server, which a request
	// for a rendition never asks for; Rendition a request for a rendition.
	Routed, Rendition bool
	// Path is the absolute path of the request's one resolution (§5.8).
	Path string
	// Size and MTimeNs are the stat of the descriptor the route opened and
	// will serve, never the resolution's (§5.2).
	Size, MTimeNs int64
	Export        bool
}

// LearnedFacts is what the classifier reads of the facts the bridge learned
// from the signer (§5.4); Learned implements it.
type LearnedFacts interface {
	// PublicationPending reports whether a publication fact stands for the
	// representation at path, below the media host's mount, at that stat.
	PublicationPending(path string, size, mtimeNs int64) bool
	// Rollback is the policy version a standing rollback fact names.
	Rollback() (policyVersion int64, ok bool)
}

// State is what the classifier decides from.
type State struct {
	// Snapshot is the Reader's last snapshot, never nil from a Reader; nil
	// decides as a state nothing was read of: every request but a routed
	// track's and a rendition's refused.
	Snapshot *Snapshot
	// Learned is the facts learned from the signer; nil for none.
	Learned LearnedFacts
	// LibraryRoot is directMedia.libraryRoot as the config's path
	// resolution writes it; one the snapshot says cannot run makes every
	// root the mount, and the pending list match nothing (§4.9).
	LibraryRoot string
	// Now is the Reader's clock.
	Now                 time.Time
	Hosted, DirectMedia bool
}

// Decision is the classifier's answer: the class a byte route serves, or
// its refusal.
type Decision struct {
	Class   Class
	Refusal Refusal
	// Epoch is the library hold's epoch an eligible body is admitted at:
	// each of its writes is checked against it (Hold.AdmitsAt).
	Epoch int64
	Since uint64
}

// Refused reports whether d refuses the request.
func (d Decision) Refused() bool { return d.Refusal != "" }

// cannotRunLibraryRoot is libraryRoot's yaml path in Snapshot.CannotRun.
const cannotRunLibraryRoot = "directMedia.libraryRoot"

// Classify decides req from st, in §5.2's order: a routed track, a
// rendition and a file outside the mount by the request alone; then the
// marker's migration; then, for a migrated original, no policy taken
// (refused), a rollback, a pending publication, the legacy cutoff
// (refused below its version on /v1, and on every surface where its version
// does not parse), and last the eligible class, served only while the
// policy is current and the library hold admits it (refused 503 for a
// policy not current, a hold that cannot be read or is unconfirmed, and 403
// library_held for a library held or being deleted). Refusals come in the
// plan's order: no policy, then the cutoff, then freshness, then the hold.
func Classify(req Request, st State) Decision {
	switch {
	case req.Routed && !req.Rendition:
		return Decision{Class: ClassNonR2Source}
	case req.Rendition:
		return Decision{Class: ClassLocalVariant}
	}
	s := st.Snapshot
	if s == nil {
		return Decision{Refusal: RefusalPolicyUnavailable}
	}
	rel, inMount := mountPath(req.Path, st.LibraryRoot, s.CannotRun)
	if !inMount {
		return Decision{Class: ClassNonR2Source}
	}
	switch {
	case s.Marker.State == MigrationVerified:
		return Decision{Class: ClassVerified}
	case !s.Marker.Migrated():
		return Decision{Class: ClassNotMigrated}
	}
	p := s.Policy.Taken
	if p == nil {
		return Decision{Refusal: RefusalPolicyUnavailable}
	}
	if p.DeliveryMode == DeliveryBridge || rollbackAbove(st.Learned, p.Version) {
		return Decision{Class: ClassOperatorRollback}
	}
	if pending(p, st.Learned, rel, req) {
		return Decision{Class: ClassPublicationPending}
	}
	c := p.LegacyCutoff
	if c == nil || st.Now.Before(c.Since) {
		return Decision{Class: ClassPreCutoff}
	}
	if UnusableCutoff(p, st.Now) {
		// A floor in force that does not parse makes the policy unusable:
		// an operator's error to fix, never the app's to update for.
		return Decision{Refusal: RefusalPolicyUnavailable}
	}
	floor, _ := versionOf(c.MinClientVersion)
	if req.Surface != SurfaceConsole {
		client, ok := versionOf(req.ClientVersion)
		if !ok || semver.Compare(client, floor) < 0 {
			return Decision{Refusal: RefusalDirectMediaRequired}
		}
	}
	if !s.PolicyCurrentAt(st.Now) {
		return Decision{Refusal: RefusalPolicyUnavailable}
	}
	switch h := s.Hold; {
	case h.State == HoldHeld, h.State == HoldDeleting:
		return Decision{Refusal: RefusalLibraryHeld}
	case h.AdmitsAt(h.Epoch, st.Now):
		return Decision{Class: ClassEligible, Epoch: h.Epoch}
	}
	return Decision{Refusal: RefusalPolicyUnavailable}
}

// UnusableCutoff reports whether p's legacy cutoff is in force at now with
// a minClientVersion that does not parse as a version, which the decode
// takes by its alphabet ("next"): the policy cannot then tell an app below
// it from one above, the eligible class and every app the cutoff would
// judge are refused 503 policy_unavailable, and the doctors say so.
func UnusableCutoff(p *Policy, now time.Time) bool {
	if p == nil || p.LegacyCutoff == nil || now.Before(p.LegacyCutoff.Since) {
		return false
	}
	_, ok := versionOf(p.LegacyCutoff.MinClientVersion)
	return !ok
}

// mountPath is abs made relative to the mount, with forward slashes, the
// form the signer and the policy's pending list name a file by (§2.4), and
// whether abs is under the mount: lexically, at or below libraryRoot as the
// config's path resolution writes them (§5.8). Where libraryRoot cannot
// run every root is the mount and no relative path is made, so the pending
// list and the facts match nothing (§4.9).
func mountPath(abs, libraryRoot string, cannotRun []string) (string, bool) {
	if libraryRoot == "" || slices.Contains(cannotRun, cannotRunLibraryRoot) {
		return "", true
	}
	root := filepath.Clean(libraryRoot)
	prefix := strings.TrimSuffix(root, string(filepath.Separator)) + string(filepath.Separator)
	p := filepath.Clean(abs)
	if p == root {
		return "", true
	}
	if !strings.HasPrefix(p, prefix) {
		return "", false
	}
	return filepath.ToSlash(p[len(prefix):]), true
}

// rollbackAbove reports whether a rollback fact stands at a version above
// the policy taken's (§5.4): a policy at or above it supersedes it.
func rollbackAbove(l LearnedFacts, taken int64) bool {
	if l == nil {
		return false
	}
	v, ok := l.Rollback()
	return ok && v > taken
}

// pending reports whether the original at rel is pending publication: its
// representation listed in the policy, byte for byte, or a publication fact
// of its path at the opened stat.
func pending(p *Policy, l LearnedFacts, rel string, req Request) bool {
	if rel == "" {
		return false
	}
	for _, r := range p.PublicationPending {
		if r.Variant == nil && r.Path == rel {
			return true
		}
	}
	return l != nil && l.PublicationPending(rel, req.Size, req.MTimeNs)
}

// versionOf is v as x/mod's semver reads it, a leading v added or made
// lower case, as the updater compares versions; false where it does not
// parse.
func versionOf(v string) (string, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return "", false
	}
	if v[0] == 'v' || v[0] == 'V' {
		v = v[1:]
	}
	v = "v" + v
	return v, semver.IsValid(v)
}
