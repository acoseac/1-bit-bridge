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
	// SurfaceResolver is POST /v1/media-url's resolver (B1004 PR 3c), which
	// serves no byte: never cut off, the policy's currency not asked, and
	// what direct delivery is for (no policy taken, the cutoff's step and
	// the eligible class) is the signer's to answer (Decision.Sign).
	SurfaceResolver
)

// String is the surface's name in a log line.
func (s Surface) String() string {
	switch s {
	case SurfaceV1:
		return "v1"
	case SurfaceConsole:
		return "console"
	case SurfaceResolver:
		return "resolver"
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
	// Export is an export download, set by the route alone (/v1/download,
	// /api/player/download), never read from a header: the hosted switch
	// admits one under a lapse alone (B1004 PR 3h).
	Export bool
	// SecondPass is the resolver's second pass, after the signer's bridge
	// answer or a second stat that moved, on the stat its fact was recorded
	// for: it reads the publication facts, which its first pass never does,
	// and refuses where no policy is taken, as a byte route does.
	SecondPass bool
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
	Now time.Time
	// Hosted is directMedia.hostedTenant (B1004 PR 3h): the library hold
	// covers every request but a routed track's (hostedHold). DirectMedia is
	// directMedia.enabled, read only under it: off, what it admits is
	// local_variant or not_migrated, the steps after it never run.
	Hosted, DirectMedia bool
}

// Decision is the classifier's answer: the class a byte route serves, or
// its refusal.
type Decision struct {
	Class   Class
	Refusal Refusal
	// Epoch is the library hold's epoch a body held by the playback rule is
	// admitted at (an eligible original's, or any playback under the hosted
	// switch): each of its writes is checked against it (Hold.AdmitsAt).
	Epoch int64
	// Since is the hold trail's run an export is admitted on under the
	// hosted switch (B1004 PR 3h): each of its writes is checked by the
	// export rule (Hold.ExportAdmitsAt) on that run alone.
	Since uint64
	// Sign is the resolver's alone: the signer answers this request (no
	// policy taken on the first pass, the cutoff's step or the eligible
	// class); on the second pass, the signer and the policy disagreeing.
	Sign bool
}

// Refused reports whether d refuses the request.
func (d Decision) Refused() bool { return d.Refusal != "" }

// as is d with c its class.
func (d Decision) as(c Class) Decision {
	d.Class = c
	return d
}

// cannotRunLibraryRoot is libraryRoot's yaml path in Snapshot.CannotRun.
const cannotRunLibraryRoot = "directMedia.libraryRoot"

// Classify decides req from st, in §5.2's order: a routed track by the
// request alone; then, under the hosted switch (B1004 PR 3h), the library
// hold over every other request (hostedHold), else a rendition by the
// request alone; then a file outside the mount; then the marker's
// migration; then, for a migrated original, no policy taken (refused), a
// rollback, a pending publication, the legacy cutoff (refused below its
// version on /v1, and on every surface where its version does not parse),
// and last the eligible class, served only while the policy is current and,
// without the switch, the library hold admits it (refused 503 for a policy
// not current, a hold that cannot be read or is unconfirmed, and 403
// library_held for a library held or being deleted). An export the switch
// admits under a lapse alone is asked neither the cutoff's floor nor the
// client's version, and is lapsed_export where the policy decides nothing:
// none taken, or one not current past the cutoff. Refusals come in the
// plan's order: no policy, then the cutoff, then freshness, then the hold.
// The resolver's surface (B1004 PR 3c, §5.2) decides every step before the
// policy's as a byte route does, and then: no policy taken is the signer's
// on its first pass and refused on its second; a pending publication is the
// policy's list alone on its first pass, a fact too on its second; and past
// a rollback and a pending publication, the signer's (Sign), its cutoff and
// its currency never asked, but where the library hold refuses the eligible
// class as it refuses a byte route's.
func Classify(req Request, st State) Decision {
	if req.Routed && !req.Rendition {
		return Decision{Class: ClassNonR2Source}
	}
	var held Decision
	if st.Hosted {
		if held = hostedHold(req, st); held.Refused() || held.Class != "" {
			return held
		}
	} else if req.Rendition {
		return Decision{Class: ClassLocalVariant}
	}
	s := st.Snapshot
	if s == nil {
		return Decision{Refusal: RefusalPolicyUnavailable}
	}
	lapsed := held.Since > 0 && s.Hold.State == HoldHeld
	rel, inMount := mountPath(req.Path, st.LibraryRoot, s.CannotRun)
	if !inMount {
		return held.as(ClassNonR2Source)
	}
	switch {
	case s.Marker.State == MigrationVerified:
		return held.as(ClassVerified)
	case !s.Marker.Migrated():
		return held.as(ClassNotMigrated)
	}
	resolver := req.Surface == SurfaceResolver
	p := s.Policy.Taken
	switch {
	case p == nil && lapsed:
		return held.as(ClassLapsedExport)
	case p == nil && resolver && !req.SecondPass:
		return Decision{Sign: true}
	case p == nil:
		return Decision{Refusal: RefusalPolicyUnavailable}
	}
	if p.DeliveryMode == DeliveryBridge || rollbackAbove(st.Learned, p.Version) {
		return held.as(ClassOperatorRollback)
	}
	if pending(p, st.Learned, rel, req) {
		return held.as(ClassPublicationPending)
	}
	c := p.LegacyCutoff
	switch {
	case c == nil || st.Now.Before(c.Since):
		d := held.as(ClassPreCutoff)
		d.Sign = resolver
		return d
	case resolver:
		return resolverEligible(s, st)
	}
	if UnusableCutoff(p, st.Now) && !lapsed {
		// A floor in force that does not parse makes the policy unusable:
		// an operator's error to fix, never the app's to update for.
		return Decision{Refusal: RefusalPolicyUnavailable}
	}
	floor, _ := versionOf(c.MinClientVersion)
	if req.Surface != SurfaceConsole && !lapsed {
		client, ok := versionOf(req.ClientVersion)
		if !ok || semver.Compare(client, floor) < 0 {
			return Decision{Refusal: RefusalDirectMediaRequired}
		}
	}
	switch {
	case !s.PolicyCurrentAt(st.Now) && lapsed:
		return held.as(ClassLapsedExport)
	case !s.PolicyCurrentAt(st.Now):
		return Decision{Refusal: RefusalPolicyUnavailable}
	case st.Hosted:
		return held.as(ClassEligible)
	}
	switch h := s.Hold; {
	case h.State == HoldHeld, h.State == HoldDeleting:
		return Decision{Refusal: RefusalLibraryHeld}
	case h.AdmitsAt(h.Epoch, st.Now):
		return Decision{Class: ClassEligible, Epoch: h.Epoch}
	}
	return Decision{Refusal: RefusalPolicyUnavailable}
}

// resolverEligible is the resolver's answer for the eligible class, the
// cutoff in force: the signer's, its cutoff and its currency never asked,
// but where the library hold refuses it, as it refuses a byte route's (under
// the hosted switch hostedHold judged it already).
func resolverEligible(s *Snapshot, st State) Decision {
	if h := s.Hold; !st.Hosted {
		switch {
		case h.State == HoldHeld, h.State == HoldDeleting:
			return Decision{Refusal: RefusalLibraryHeld}
		case !h.AdmitsAt(h.Epoch, st.Now):
			return Decision{Refusal: RefusalPolicyUnavailable}
		}
	}
	return Decision{Class: ClassEligible, Sign: true}
}

// hostedHold is the hosted switch's step (B1004 PR 3h): the library hold
// over every request it reaches, before the mount, the marker, the policy
// and the cutoff, from the snapshot at st.Now. Deleting, or held for any
// reasons but exactly lapsed, refuses 403, and so does a lapse alone to
// anything but an export, which it admits on the trail's run while
// confirmed (Hold.ExportAdmitsAt); active admits playback at its epoch and
// an export on the run, confirmed; anything else is 503. What it admits is
// local_variant for a rendition, not_migrated for any other request with
// direct media off, and otherwise the steps after it class it.
func hostedHold(req Request, st State) Decision {
	s := st.Snapshot
	if s == nil {
		return Decision{Refusal: RefusalPolicyUnavailable}
	}
	var d Decision
	switch h := s.Hold; {
	case h.State == HoldDeleting, h.State == HoldHeld && !(req.Export && h.LapsedAlone()):
		return Decision{Refusal: RefusalLibraryHeld}
	case req.Export && s.HoldTrail.Since > 0 && h.ExportAdmitsAt(st.Now):
		d.Since = s.HoldTrail.Since
	case !req.Export && h.AdmitsAt(h.Epoch, st.Now):
		d.Epoch = h.Epoch
	default:
		return Decision{Refusal: RefusalPolicyUnavailable}
	}
	switch {
	case req.Rendition:
		d.Class = ClassLocalVariant
	case !st.DirectMedia:
		d.Class = ClassNotMigrated
	}
	return d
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
	prefix := mountPrefix(libraryRoot)
	p := filepath.Clean(abs)
	if p == root {
		return "", true
	}
	if !strings.HasPrefix(p, prefix) {
		return "", false
	}
	return filepath.ToSlash(p[len(prefix):]), true
}

// mountPrefix is what every path below the mount starts with: libraryRoot
// cleaned, then one separator (the filesystem root's own kept single).
func mountPrefix(libraryRoot string) string {
	return strings.TrimSuffix(filepath.Clean(libraryRoot), string(filepath.Separator)) + string(filepath.Separator)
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
// of its path at the opened stat, which the resolver's first pass never reads
// (§5.2: a fact never keeps it from asking the signer).
func pending(p *Policy, l LearnedFacts, rel string, req Request) bool {
	if rel == "" {
		return false
	}
	for _, r := range p.PublicationPending {
		if r.Variant == nil && r.Path == rel {
			return true
		}
	}
	facts := req.Surface != SurfaceResolver || req.SecondPass
	return facts && l != nil && l.PublicationPending(rel, req.Size, req.MTimeNs)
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
