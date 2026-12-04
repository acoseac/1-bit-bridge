package directmedia

// The classes of the bytes a byte route serves and the refusals it makes
// (the plan's §5.1, §3.1, and the library hold's contract), closed sets:
// every body byte of the four byte routes is in exactly one class, which
// the metrics socket's keys name (§6.2).

// Class is a class of served bytes.
type Class string

// The classes, in the metrics document's order.
const (
	// ClassEligible is a migrated original, published, no rollback, after
	// the legacy cutoff: the one class that counts toward the ceilings, and
	// the one the library hold holds where the hosted switch is off.
	ClassEligible Class = "eligible"
	// ClassPreCutoff is such an original before the cutoff.
	ClassPreCutoff Class = "pre_cutoff"
	// ClassPublicationPending is a migrated original whose publication is
	// pending, listed in the policy or by a fact of its stat.
	ClassPublicationPending Class = "publication_pending"
	// ClassOperatorRollback is a migrated original during a rollback.
	ClassOperatorRollback Class = "operator_rollback"
	// ClassNotMigrated is an original of a tenant local or copying, or with
	// no marker in a present, trusted directory.
	ClassNotMigrated Class = "not_migrated"
	// ClassVerified is an original of a tenant verified, not yet
	// direct_enabled.
	ClassVerified Class = "verified"
	// ClassLocalVariant is a rendition: every rendition is the bridge's own
	// file.
	ClassLocalVariant Class = "local_variant"
	// ClassNonR2Source is a track proxied from an upstream server, or a file
	// outside the library root that is the media host's mount.
	ClassNonR2Source Class = "non_r2_source"
	// ClassLapsedExport is an export of a migrated original that the hosted
	// switch admits under a lapse alone (B1004 PR 3h) and no policy classes:
	// none taken, or one not current once the cutoff is in force.
	ClassLapsedExport Class = "lapsed_export"
)

// classes is every class, in the metrics document's order; a Class's index
// here is its counter's.
var classes = [...]Class{
	ClassEligible, ClassPreCutoff, ClassPublicationPending, ClassOperatorRollback,
	ClassNotMigrated, ClassVerified, ClassLocalVariant, ClassNonR2Source, ClassLapsedExport,
}

// Classes is every class, in the metrics document's order.
func Classes() []Class { return append([]Class(nil), classes[:]...) }

// index is c's place in classes, or -1 for a value that is no class.
func (c Class) index() int {
	for i, k := range classes {
		if k == c {
			return i
		}
	}
	return -1
}

// Reason is the reason a bridge answer of the resolver gives for c (the
// plan's §3.1, §5.1): its own name, verified sent as not_migrated, and ""
// for eligible and pre_cutoff, which the resolver asks the signer for and
// never answers itself, and lapsed_export, which no mint answers while held.
func (c Class) Reason() string {
	switch c {
	case ClassVerified:
		return string(ClassNotMigrated)
	case ClassEligible, ClassPreCutoff, ClassLapsedExport:
		return ""
	}
	if c.index() < 0 {
		return ""
	}
	return string(c)
}

// Refusal is a refusal of a byte request.
type Refusal string

// The refusals, in the metrics document's order.
const (
	// RefusalDirectMediaRequired is a /v1 request for a migrated original
	// after the cutoff, from an app below its version or naming none: 403.
	RefusalDirectMediaRequired Refusal = "direct_media_required"
	// RefusalPolicyUnavailable is an eligible original, or every migrated
	// original where no policy was taken, beside no current policy, an
	// unusable one or a library hold that cannot be read or is unconfirmed
	// (under the hosted switch, any request but a routed track's): 503, a
	// client asking again later.
	RefusalPolicyUnavailable Refusal = "policy_unavailable"
	// RefusalLibraryHeld is an eligible original of a library held or being
	// deleted, and under the hosted switch any request but a routed track's
	// or an export under a lapse alone: 403 with the library scope.
	RefusalLibraryHeld Refusal = "library_held"
)

// refusals is every refusal, in the metrics document's order.
var refusals = [...]Refusal{RefusalDirectMediaRequired, RefusalPolicyUnavailable, RefusalLibraryHeld}

// Refusals is every refusal, in the metrics document's order.
func Refusals() []Refusal { return append([]Refusal(nil), refusals[:]...) }

// index is r's place in refusals, or -1.
func (r Refusal) index() int {
	for i, k := range refusals {
		if k == r {
			return i
		}
	}
	return -1
}

// ScopeLibrary is X-Onebit-Error-Scope's value on a refusal of a held
// library: the whole library's route, not one track (the library hold's
// contract).
const ScopeLibrary = "library"
