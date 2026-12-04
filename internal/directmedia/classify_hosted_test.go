package directmedia_test

import (
	"net/http/httptest"
	"testing"
	"time"

	dm "github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/directmedia/directmediafake"
)

// The hosted-tenant library hold (backlog B1004 PR 3h), as the classifier
// decides it: before the mount, the marker, the policy and the cutoff.

// hostedHolds are the library holds a hosted request is judged under, each
// set on a snapshot polled at classifyAt with its trail on run 3.
var hostedHolds = []struct {
	name string
	set  func(s *dm.Snapshot)
	at   time.Duration // after classifyAt
}{
	{"active", func(s *dm.Snapshot) {}, 0},
	{"active and unconfirmed", func(s *dm.Snapshot) {}, dm.ConfirmBound + time.Millisecond},
	{"active past its validUntil", func(s *dm.Snapshot) { s.Hold.ValidUntil = classifyAt.Add(time.Second) }, 2 * time.Second},
	{"a lapse alone", func(s *dm.Snapshot) { s.Hold = directmediafake.Held(classifyAt, 7, "lapsed") }, 0},
	{"a lapse alone, unconfirmed", func(s *dm.Snapshot) { s.Hold = directmediafake.Held(classifyAt, 7, "lapsed") }, dm.ConfirmBound + time.Millisecond},
	{"fair use", func(s *dm.Snapshot) { s.Hold = directmediafake.Held(classifyAt, 7, "fair_use") }, 0},
	{"fair use beside a lapse", func(s *dm.Snapshot) { s.Hold = directmediafake.Held(classifyAt, 7, "fair_use", "lapsed") }, 0},
	{"an unfamiliar code", func(s *dm.Snapshot) { s.Hold = directmediafake.Held(classifyAt, 7, "x.future-code") }, 0},
	{"being deleted", func(s *dm.Snapshot) { s.Hold.State = dm.HoldDeleting }, 0},
	{"unknown", func(s *dm.Snapshot) { s.Hold = dm.Hold{State: dm.HoldUnknown, Reason: dm.ReasonMissing} }, 0},
}

// hostedPolicies are the policies a migrated original is judged beside, the
// cutoff in force at version 2.4 wherever one is taken.
var hostedPolicies = []struct {
	name string
	set  func(s *dm.Snapshot)
}{
	{"current", eligibleCutoff},
	{"none taken", func(s *dm.Snapshot) { s.Policy = dm.PolicyReading{State: dm.PolicyNone} }},
	{"stale", func(s *dm.Snapshot) { eligibleCutoff(s); s.Policy.Taken.ValidUntil = classifyAt }},
	{"beside a metrics socket that does not serve", func(s *dm.Snapshot) {
		eligibleCutoff(s)
		s.CannotRun = []string{"directMedia.metricsSocket"}
	}},
}

// hostedSnapshot is a migrated tenant's snapshot at classifyAt, its hold
// active at epoch 7 and its trail on run 3.
func hostedSnapshot() *dm.Snapshot {
	s := directmediafake.Migrated(classifyAt, directmediafake.Policy(classifyAt, 42), directmediafake.Active(classifyAt, 7))
	s.HoldTrail = dm.HoldTrail{Seq: 5, Since: 3}
	return s
}

// TestTheHostedHoldDecidesBeforeThePolicyAndTheCutoff: under the hosted
// switch, every request but a routed track's is judged by the library hold
// first, as the precedence table says, whatever the policy, the cutoff, the
// client's version, the marker or the mount: deleting, or held for any
// reasons but exactly lapsed, refuses 403; a lapse alone refuses playback
// and admits an export it confirms on the trail's run; active admits
// playback at its epoch and an export on the run, confirmed; anything else
// is 503. What it admits is then classed: a rendition local_variant, a file
// outside the mount non_r2_source, an original not migrated not_migrated,
// and a migrated original by the steps after it, an export under a lapse
// asked neither the cutoff's floor nor the client's version.
func TestTheHostedHoldDecidesBeforeThePolicyAndTheCutoff(t *testing.T) {
	kinds := []struct {
		name string
		req  dm.Request
		snap func(s *dm.Snapshot)
	}{
		{"a migrated original", dm.Request{Path: testFile, Size: 10, MTimeNs: 20}, nil},
		{"an original not migrated", dm.Request{Path: testFile, Size: 10, MTimeNs: 20}, func(s *dm.Snapshot) {
			s.Marker = dm.MarkerReading{State: dm.MigrationLocal}
		}},
		{"a rendition", dm.Request{Rendition: true, Path: testFile}, nil},
		{"a file in a second root", dm.Request{Path: "/srv/other/Artist/01.flac", Size: 10, MTimeNs: 20}, nil},
	}
	versions := []string{"2.4", "2.0", ""}
	n := 0
	for _, hold := range hostedHolds {
		for _, export := range []bool{false, true} {
			for _, kind := range kinds {
				for _, pol := range hostedPolicies {
					for _, version := range versions {
						s := hostedSnapshot()
						pol.set(s)
						if kind.snap != nil {
							kind.snap(s)
						}
						hold.set(s)
						req := kind.req
						req.Surface, req.ClientVersion, req.Export = dm.SurfaceV1, version, export
						st := dm.State{Snapshot: s, LibraryRoot: testMount, Now: classifyAt.Add(hold.at), Hosted: true, DirectMedia: true}
						want := hostedWant(hold.name, export, kind.name, pol.name, version)
						if got := dm.Classify(req, st); got != want {
							t.Errorf("%s, export %v, %s, the policy %s, version %q: %+v, want %+v",
								hold.name, export, kind.name, pol.name, version, got, want)
						}
						n++
					}
				}
			}
		}
	}
	if n != len(hostedHolds)*2*len(kinds)*len(hostedPolicies)*len(versions) {
		t.Fatalf("judged %d requests", n)
	}
	// With direct media off, what the hold admits is never classed by the
	// marker or the policy.
	for _, export := range []bool{false, true} {
		s := hostedSnapshot()
		s.Policy = dm.PolicyReading{State: dm.PolicyNone}
		st := dm.State{Snapshot: s, LibraryRoot: testMount, Now: classifyAt, Hosted: true}
		got := dm.Classify(dm.Request{Surface: dm.SurfaceV1, Path: testFile, Export: export}, st)
		want := dm.Decision{Class: dm.ClassNotMigrated, Epoch: 7}
		if export {
			want = dm.Decision{Class: dm.ClassNotMigrated, Since: 3}
		}
		if got != want {
			t.Errorf("with direct media off, export %v: %+v, want %+v", export, got, want)
		}
	}
	// Nothing read yet is refused, as an unknown hold is.
	if got := dm.Classify(dm.Request{Surface: dm.SurfaceV1, Rendition: true}, dm.State{Now: classifyAt, Hosted: true}); got != (dm.Decision{Refusal: dm.RefusalPolicyUnavailable}) {
		t.Errorf("a rendition with nothing read: %+v", got)
	}
	// No hold the reader confirms is published on a broken run, so an export
	// a snapshot would admit on none fails closed rather than go unheld.
	s := hostedSnapshot()
	s.HoldTrail.Since = 0
	st := dm.State{Snapshot: s, LibraryRoot: testMount, Now: classifyAt, Hosted: true, DirectMedia: true}
	if got := dm.Classify(dm.Request{Surface: dm.SurfaceV1, Path: testFile, Export: true}, st); got != (dm.Decision{Refusal: dm.RefusalPolicyUnavailable}) {
		t.Errorf("an export on no run: %+v", got)
	}
}

// hostedWant is the precedence table's answer, row by row, for a request
// under the hosted switch with direct media on.
func hostedWant(hold string, export bool, kind, policy, version string) dm.Decision {
	held, unavailable := dm.Decision{Refusal: dm.RefusalLibraryHeld}, dm.Decision{Refusal: dm.RefusalPolicyUnavailable}
	var d dm.Decision
	switch hold {
	case "being deleted", "fair use", "fair use beside a lapse", "an unfamiliar code":
		return held
	case "a lapse alone":
		if !export {
			return held
		}
		d.Since = 3
	case "a lapse alone, unconfirmed":
		if !export {
			return held
		}
		return unavailable
	case "active":
		if export {
			d.Since = 3
		} else {
			d.Epoch = 7
		}
	default: // unconfirmed, past its validUntil, unknown
		return unavailable
	}
	lapse := hold == "a lapse alone"
	switch {
	case kind == "a rendition":
		d.Class = dm.ClassLocalVariant
	case kind == "a file in a second root":
		d.Class = dm.ClassNonR2Source
	case kind == "an original not migrated":
		d.Class = dm.ClassNotMigrated
	case lapse && policy == "current":
		d.Class = dm.ClassEligible
	case lapse:
		d.Class = dm.ClassLapsedExport
	case policy == "none taken":
		return unavailable
	case version != "2.4":
		return dm.Decision{Refusal: dm.RefusalDirectMediaRequired}
	case policy != "current":
		return unavailable
	default:
		d.Class = dm.ClassEligible
	}
	return d
}

// TestAnExportOfAMigratedOriginalIsClassedWithoutTheCutoffOrTheLapsedPolicy:
// an export the hosted switch admits under a lapse alone is classed by the
// policy's rollback, its pending list and whether the cutoff is in force, as
// any request is, but once the cutoff is in force neither its floor nor the
// client's version is asked: eligible while the policy is current, which
// counts it toward the ceilings, and lapsed_export where none is taken or
// the one taken is not current, an unparseable floor included.
func TestAnExportOfAMigratedOriginalIsClassedWithoutTheCutoffOrTheLapsedPolicy(t *testing.T) {
	lapse := func(s *dm.Snapshot) { s.Hold = directmediafake.Held(classifyAt, 7, "lapsed") }
	floor := func(version string, since time.Duration) func(s *dm.Snapshot) {
		return func(s *dm.Snapshot) {
			s.Policy.Taken.LegacyCutoff = &dm.Cutoff{Since: classifyAt.Add(since), MinClientVersion: version}
		}
	}
	stale := func(s *dm.Snapshot) { s.Policy.Taken.ValidUntil = classifyAt }
	for _, c := range []struct {
		name    string
		version string
		set     []func(s *dm.Snapshot)
		want    dm.Class
	}{
		{"no cutoff", "", nil, dm.ClassPreCutoff},
		{"no cutoff, the policy stale", "", []func(*dm.Snapshot){stale}, dm.ClassPreCutoff},
		{"a cutoff not in force yet", "", []func(*dm.Snapshot){floor("2.4", time.Hour)}, dm.ClassPreCutoff},
		{"the cutoff in force, an app below it", "2.0", []func(*dm.Snapshot){floor("2.4", -time.Hour)}, dm.ClassEligible},
		{"the cutoff in force, no version", "", []func(*dm.Snapshot){floor("2.4", -time.Hour)}, dm.ClassEligible},
		{"an unparseable floor in force", "2.4", []func(*dm.Snapshot){floor("next", -time.Hour)}, dm.ClassEligible},
		{"an unparseable floor in force, the policy stale", "", []func(*dm.Snapshot){floor("next", -time.Hour), stale}, dm.ClassLapsedExport},
		{"the cutoff in force, the policy stale", "2.4", []func(*dm.Snapshot){floor("2.4", -time.Hour), stale}, dm.ClassLapsedExport},
		{"the cutoff in force, the metrics socket not serving", "2.4", []func(*dm.Snapshot){floor("2.4", -time.Hour), func(s *dm.Snapshot) {
			s.CannotRun = []string{"directMedia.metricsSocket"}
		}}, dm.ClassLapsedExport},
		{"no policy taken", "", []func(*dm.Snapshot){func(s *dm.Snapshot) { s.Policy = dm.PolicyReading{State: dm.PolicyNone} }}, dm.ClassLapsedExport},
		{"an untrusted state with no policy taken", "", []func(*dm.Snapshot){func(s *dm.Snapshot) {
			s.Marker = dm.MarkerReading{State: dm.StateUntrusted, Reason: dm.ReasonWritable, Element: dm.ElementMarker}
			s.Policy = dm.PolicyReading{State: dm.PolicyNone}
		}}, dm.ClassLapsedExport},
		{"a rollback, the policy stale", "", []func(*dm.Snapshot){floor("2.4", -time.Hour), stale, func(s *dm.Snapshot) {
			s.Policy.Taken.DeliveryMode = dm.DeliveryBridge
		}}, dm.ClassOperatorRollback},
		{"a publication pending", "", []func(*dm.Snapshot){floor("2.4", -time.Hour), func(s *dm.Snapshot) {
			s.Policy.Taken.PublicationPending = []dm.Representation{{Path: testRel}}
		}}, dm.ClassPublicationPending},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, surface := range []dm.Surface{dm.SurfaceV1, dm.SurfaceConsole} {
				s := hostedSnapshot()
				for _, f := range append(c.set, lapse) {
					f(s)
				}
				req := dm.Request{Surface: surface, ClientVersion: c.version, Path: testFile, Size: 10, MTimeNs: 20, Export: true}
				got := dm.Classify(req, dm.State{Snapshot: s, LibraryRoot: testMount, Now: classifyAt, Hosted: true, DirectMedia: true})
				if want := (dm.Decision{Class: c.want, Since: 3}); got != want {
					t.Errorf("%s: %+v, want %+v", surface, got, want)
				}
			}
		})
	}
}

// TestAHostedTenantsSecondRootIsHeldWhetherTheLibraryRootIsSetOrEmpty: a
// file in a root that is not directMedia.libraryRoot is held by a hosted
// tenant's library hold whether the root is set (where it is non_r2_source)
// or empty (where every root is the mount), and the same request keeps its
// answer across a restart from one to the other, the guard a boot's.
func TestAHostedTenantsSecondRootIsHeldWhetherTheLibraryRootIsSetOrEmpty(t *testing.T) {
	second := dm.Request{Surface: dm.SurfaceV1, Path: "/srv/other/Artist/01.flac", Size: 10, MTimeNs: 20}
	for _, root := range []string{testMount, "", testMount} {
		held := hostedSnapshot()
		held.Hold = directmediafake.Held(classifyAt, 7, "fair_use")
		f := directmediafake.NewFacts(classifyAt, held)
		g := dm.NewGuard(dm.GuardConfig{Facts: f, Polls: f, Now: f.Now, LibraryRoot: root, Hosted: true,
			Deadline: directmediafake.AcceptDeadline})
		for _, export := range []bool{false, true} {
			req := second
			req.Export = export
			if d, body, _ := g.Admit(httptest.NewRecorder(), getFrom(), req, nil); d.Refusal != dm.RefusalLibraryHeld || body != nil {
				t.Errorf("libraryRoot %q, export %v, held: %+v", root, export, d)
			}
		}
		f.Publish(hostedSnapshot())
		want := dm.Decision{Class: dm.ClassNonR2Source, Epoch: 7}
		if root == "" {
			want.Class = dm.ClassPreCutoff
		}
		d, body, end := g.Admit(httptest.NewRecorder(), getFrom(), second, nil)
		end()
		if d != want || body == nil {
			t.Errorf("libraryRoot %q, active: %+v, want %+v", root, d, want)
		}
	}
}

// TestARoutedTrackOfAHostedTenantIsNeverHeld: a routed track is the
// upstream's, never the tenant's bytes: under the hosted switch it is
// non_r2_source under every library hold, and no hold rule holds its body.
func TestARoutedTrackOfAHostedTenantIsNeverHeld(t *testing.T) {
	for _, hold := range hostedHolds {
		for _, export := range []bool{false, true} {
			s := hostedSnapshot()
			hold.set(s)
			req := dm.Request{Surface: dm.SurfaceConsole, Routed: true, Export: export}
			got := dm.Classify(req, dm.State{Snapshot: s, LibraryRoot: testMount, Now: classifyAt.Add(hold.at), Hosted: true, DirectMedia: true})
			if got != (dm.Decision{Class: dm.ClassNonR2Source}) {
				t.Errorf("%s, export %v: %+v", hold.name, export, got)
			}
		}
	}
	got := dm.Classify(dm.Request{Surface: dm.SurfaceV1, Routed: true}, dm.State{Now: classifyAt, Hosted: true})
	if got != (dm.Decision{Class: dm.ClassNonR2Source}) {
		t.Errorf("before any state: %+v", got)
	}
}

// TestTheHostedGuardSaysWhatItIs: the guard's two keys, read nil-safely by
// both surfaces: a hosted guard holds the whole library, and only direct
// media's guard, never a hold-only one nor none, is direct media's.
func TestTheHostedGuardSaysWhatItIs(t *testing.T) {
	var none *dm.Guard
	for _, c := range []struct {
		name                string
		g                   *dm.Guard
		hosted, directMedia bool
	}{
		{"none", none, false, false},
		{"direct media's", dm.NewGuard(dm.GuardConfig{}), false, true},
		{"direct media's under the hosted switch", dm.NewGuard(dm.GuardConfig{Hosted: true}), true, true},
		{"a hold-only one", dm.NewGuard(dm.GuardConfig{Hosted: true, HoldOnly: true}), true, false},
	} {
		if c.g.Hosted() != c.hosted || c.g.DirectMedia() != c.directMedia {
			t.Errorf("%s: Hosted %v, DirectMedia %v", c.name, c.g.Hosted(), c.g.DirectMedia())
		}
	}
}
