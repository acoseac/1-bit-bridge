package directmedia_test

import (
	"testing"
	"time"

	dm "github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/directmedia/directmediafake"
)

// classifyAt is the instant every classifier case decides at.
var classifyAt = time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

const (
	testMount = "/srv/music"
	testFile  = "/srv/music/Artist/Album/01.flac"
	testRel   = "Artist/Album/01.flac"
)

// learnedStub is the facts a classifier case learned.
type learnedStub struct {
	pending  map[string]bool // rel|size|mtime
	rollback int64
}

func (l learnedStub) PublicationPending(path string, size, mtimeNs int64) bool {
	return l.pending[factKey(path, size, mtimeNs)]
}

func (l learnedStub) Rollback() (int64, bool) { return l.rollback, l.rollback > 0 }

func factKey(path string, size, mtimeNs int64) string {
	return path + "|" + time.Duration(size).String() + "|" + time.Duration(mtimeNs).String()
}

// classifyCase is one request in one state, and the decision it must get.
type classifyCase struct {
	name    string
	req     dm.Request
	snap    func(s *dm.Snapshot)
	nilSnap bool
	learned *learnedStub
	at      time.Duration // after classifyAt
	want    dm.Decision
}

// eligibleCutoff puts a cutoff in force since an hour ago, at version 2.4.
func eligibleCutoff(s *dm.Snapshot) {
	s.Policy.Taken.LegacyCutoff = &dm.Cutoff{Since: classifyAt.Add(-time.Hour), MinClientVersion: "2.4"}
}

// TestTheClassifierDecidesEachRowInItsOrder: §5.2's order and §5.3's table,
// with the library hold after the eligible class's freshness; every class
// but eligible is served whatever the hold says.
func TestTheClassifierDecidesEachRowInItsOrder(t *testing.T) {
	v1 := func(version string) dm.Request {
		return dm.Request{Surface: dm.SurfaceV1, ClientVersion: version, Path: testFile, Size: 10, MTimeNs: 20}
	}
	console := dm.Request{Surface: dm.SurfaceConsole, Path: testFile, Size: 10, MTimeNs: 20}
	held := func(s *dm.Snapshot) { s.Hold = directmediafake.Held(classifyAt, 8, "fair_use") }
	stale := func(s *dm.Snapshot) { s.Policy.Taken.ValidUntil = classifyAt }
	both := func(fs ...func(*dm.Snapshot)) func(*dm.Snapshot) {
		return func(s *dm.Snapshot) {
			for _, f := range fs {
				f(s)
			}
		}
	}
	eligible := dm.Decision{Class: dm.ClassEligible, Epoch: 7}
	refused := func(r dm.Refusal) dm.Decision { return dm.Decision{Refusal: r} }
	served := func(c dm.Class) dm.Decision { return dm.Decision{Class: c} }
	cases := []classifyCase{
		{name: "a routed track before any state", req: dm.Request{Surface: dm.SurfaceV1, Routed: true}, nilSnap: true, want: served(dm.ClassNonR2Source)},
		{name: "a rendition before any state", req: dm.Request{Surface: dm.SurfaceV1, Rendition: true, Path: testFile}, nilSnap: true, want: served(dm.ClassLocalVariant)},
		{name: "an original with nothing read", req: v1("2.4"), nilSnap: true, want: refused(dm.RefusalPolicyUnavailable)},
		{name: "a file outside the mount", req: dm.Request{Surface: dm.SurfaceV1, Path: "/srv/other/x.flac"}, snap: held, want: served(dm.ClassNonR2Source)},
		{name: "a file beside the mount sharing its prefix", req: dm.Request{Surface: dm.SurfaceV1, Path: "/srv/musicology/x.flac"}, want: served(dm.ClassNonR2Source)},
		{name: "the mount itself, a file", req: dm.Request{Surface: dm.SurfaceV1, ClientVersion: "2.4", Path: testMount},
			snap: both(held, eligibleCutoff), want: refused(dm.RefusalLibraryHeld)},
		{name: "a local marker", req: v1(""), snap: both(held, func(s *dm.Snapshot) { s.Marker = dm.MarkerReading{State: dm.MigrationLocal} }), want: served(dm.ClassNotMigrated)},
		{name: "no marker in a trusted directory", req: v1(""), snap: func(s *dm.Snapshot) {
			s.Marker = dm.MarkerReading{State: dm.MigrationLocal, Reason: dm.ReasonMissing}
			s.Policy = dm.PolicyReading{State: dm.PolicyNone}
		}, want: served(dm.ClassNotMigrated)},
		{name: "a copying marker", req: v1(""), snap: func(s *dm.Snapshot) { s.Marker = dm.MarkerReading{State: dm.MigrationCopying} }, want: served(dm.ClassNotMigrated)},
		{name: "a verified marker", req: v1(""), snap: both(held, func(s *dm.Snapshot) { s.Marker = dm.MarkerReading{State: dm.MigrationVerified} }), want: served(dm.ClassVerified)},
		{name: "a migrated marker with no policy taken", req: v1("2.4"), snap: func(s *dm.Snapshot) { s.Policy = dm.PolicyReading{State: dm.PolicyNone} }, want: refused(dm.RefusalPolicyUnavailable)},
		{name: "an untrusted state with no policy taken", req: console, snap: func(s *dm.Snapshot) {
			s.Marker = dm.MarkerReading{State: dm.StateUntrusted, Reason: dm.ReasonWritable, Element: dm.ElementDirectory}
			s.Policy = dm.PolicyReading{State: dm.PolicyNone}
		}, want: refused(dm.RefusalPolicyUnavailable)},
		{name: "no policy before the hold", req: v1("2.4"), snap: both(held, func(s *dm.Snapshot) { s.Policy = dm.PolicyReading{State: dm.PolicyNone} }), want: refused(dm.RefusalPolicyUnavailable)},
		{name: "a rollback by the policy", req: v1(""), snap: both(held, eligibleCutoff, func(s *dm.Snapshot) { s.Policy.Taken.DeliveryMode = dm.DeliveryBridge }), want: served(dm.ClassOperatorRollback)},
		{name: "a rollback by the policy, stale", req: v1(""), snap: both(stale, func(s *dm.Snapshot) { s.Policy.Taken.DeliveryMode = dm.DeliveryBridge }), want: served(dm.ClassOperatorRollback)},
		{name: "a rollback by a fact above the policy", req: v1("2.4"), snap: eligibleCutoff, learned: &learnedStub{rollback: 43}, want: served(dm.ClassOperatorRollback)},
		{name: "a rollback fact the policy reached", req: v1("2.4"), snap: eligibleCutoff, learned: &learnedStub{rollback: 42}, want: eligible},
		{name: "a publication listed", req: v1(""), snap: both(held, eligibleCutoff, func(s *dm.Snapshot) {
			s.Policy.Taken.PublicationPending = []dm.Representation{{Path: testRel}}
		}), want: served(dm.ClassPublicationPending)},
		{name: "a publication listed for a rendition alone", req: v1("2.4"), snap: both(eligibleCutoff, func(s *dm.Snapshot) {
			id := "optimized-v2-44100-16"
			s.Policy.Taken.PublicationPending = []dm.Representation{{Path: testRel, Variant: &id}}
		}), want: eligible},
		{name: "a publication fact at the opened stat", req: v1(""), snap: both(held, eligibleCutoff),
			learned: &learnedStub{pending: map[string]bool{factKey(testRel, 10, 20): true}}, want: served(dm.ClassPublicationPending)},
		{name: "a publication fact at another stat", req: v1("2.4"), snap: eligibleCutoff,
			learned: &learnedStub{pending: map[string]bool{factKey(testRel, 10, 21): true}}, want: eligible},
		{name: "no cutoff", req: v1(""), snap: held, want: served(dm.ClassPreCutoff)},
		{name: "a cutoff not in force yet", req: v1(""), snap: both(held, func(s *dm.Snapshot) {
			s.Policy.Taken.LegacyCutoff = &dm.Cutoff{Since: classifyAt.Add(time.Hour), MinClientVersion: "2.4"}
		}), want: served(dm.ClassPreCutoff)},
		{name: "pre-cutoff traffic beside a stale policy", req: v1(""), snap: both(held, stale), want: served(dm.ClassPreCutoff)},
		{name: "an app at the cutoff's version", req: v1("2.4"), snap: eligibleCutoff, want: eligible},
		{name: "an app above it", req: v1("2.10.1"), snap: eligibleCutoff, want: eligible},
		{name: "an app below it", req: v1("2.3.9"), snap: both(held, eligibleCutoff), want: refused(dm.RefusalDirectMediaRequired)},
		{name: "an app naming no version", req: v1(""), snap: eligibleCutoff, want: refused(dm.RefusalDirectMediaRequired)},
		{name: "an app naming a version that does not parse", req: v1("2.5 (12)"), snap: eligibleCutoff, want: refused(dm.RefusalDirectMediaRequired)},
		{name: "the console below the cutoff", req: console, snap: eligibleCutoff, want: eligible},
		{name: "a floor in force that does not parse, a valid app", req: v1("2.4"), snap: func(s *dm.Snapshot) {
			s.Policy.Taken.LegacyCutoff = &dm.Cutoff{Since: classifyAt.Add(-time.Hour), MinClientVersion: "next"}
		}, want: refused(dm.RefusalPolicyUnavailable)},
		{name: "a floor in force that does not parse, the console", req: console, snap: func(s *dm.Snapshot) {
			s.Policy.Taken.LegacyCutoff = &dm.Cutoff{Since: classifyAt.Add(-time.Hour), MinClientVersion: "next"}
		}, want: refused(dm.RefusalPolicyUnavailable)},
		{name: "a floor not in force that does not parse", req: v1(""), snap: func(s *dm.Snapshot) {
			s.Policy.Taken.LegacyCutoff = &dm.Cutoff{Since: classifyAt.Add(time.Hour), MinClientVersion: "next"}
		}, want: served(dm.ClassPreCutoff)},
		{name: "the cutoff before freshness", req: v1("2.0"), snap: both(stale, eligibleCutoff), want: refused(dm.RefusalDirectMediaRequired)},
		{name: "an eligible original, the policy stale", req: v1("2.4"), snap: both(stale, eligibleCutoff), want: refused(dm.RefusalPolicyUnavailable)},
		{name: "an eligible original, a setting that cannot run", req: v1("2.4"), snap: both(eligibleCutoff, func(s *dm.Snapshot) {
			s.CannotRun = []string{"directMedia.metricsSocket"}
		}), want: refused(dm.RefusalPolicyUnavailable)},
		{name: "freshness before the hold", req: v1("2.4"), snap: both(stale, eligibleCutoff, held), want: refused(dm.RefusalPolicyUnavailable)},
		{name: "an eligible original of a held library", req: v1("2.4"), snap: both(eligibleCutoff, held), want: refused(dm.RefusalLibraryHeld)},
		{name: "an eligible original of a library being deleted", req: console, snap: both(eligibleCutoff, func(s *dm.Snapshot) {
			s.Hold.State = dm.HoldDeleting
		}), want: refused(dm.RefusalLibraryHeld)},
		{name: "an eligible original beside a hold that cannot be read", req: v1("2.4"), snap: both(eligibleCutoff, func(s *dm.Snapshot) {
			s.Hold = dm.Hold{State: dm.HoldUnknown, Reason: dm.ReasonMissing}
		}), want: refused(dm.RefusalPolicyUnavailable)},
		{name: "an eligible original past the hold's confirmation", req: v1("2.4"), snap: eligibleCutoff, at: dm.ConfirmBound + time.Millisecond, want: refused(dm.RefusalPolicyUnavailable)},
		{name: "an eligible original at the hold's confirmation bound", req: v1("2.4"), snap: eligibleCutoff, at: dm.ConfirmBound, want: eligible},
		{name: "an eligible original past the hold file's validUntil", req: v1("2.4"), snap: both(eligibleCutoff, func(s *dm.Snapshot) {
			s.Hold.ValidUntil = classifyAt.Add(time.Second)
		}), at: 2 * time.Second, want: refused(dm.RefusalPolicyUnavailable)},
		{name: "every root the mount where libraryRoot cannot run", req: dm.Request{Surface: dm.SurfaceV1, Path: "/srv/other/x.flac"}, snap: both(held, func(s *dm.Snapshot) {
			s.CannotRun = []string{"directMedia.libraryRoot"}
		}), want: served(dm.ClassPreCutoff)},
		{name: "the pending list matching nothing where libraryRoot cannot run", req: v1("2.4"), snap: both(eligibleCutoff, func(s *dm.Snapshot) {
			s.CannotRun = []string{"directMedia.libraryRoot"}
			s.Policy.Taken.PublicationPending = []dm.Representation{{Path: testRel}}
		}), want: refused(dm.RefusalPolicyUnavailable)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st := dm.State{LibraryRoot: testMount, Now: classifyAt.Add(c.at)}
			if !c.nilSnap {
				s := directmediafake.Migrated(classifyAt, directmediafake.Policy(classifyAt, 42), directmediafake.Active(classifyAt, 7))
				if c.snap != nil {
					c.snap(s)
				}
				st.Snapshot = s
			}
			if c.learned != nil {
				st.Learned = *c.learned
			}
			if got := dm.Classify(c.req, st); got != c.want {
				t.Errorf("Classify = %+v, want %+v", got, c.want)
			}
		})
	}
}

// TestAClassNamesItsWireReason: a class's reason in a bridge answer is its
// own name, verified sent as not_migrated, and none for eligible and
// pre_cutoff, which the resolver asks the signer for, and lapsed_export,
// which no mint answers while the library is held.
func TestAClassNamesItsWireReason(t *testing.T) {
	want := map[dm.Class]string{
		dm.ClassEligible: "", dm.ClassPreCutoff: "", dm.ClassPublicationPending: "publication_pending",
		dm.ClassOperatorRollback: "operator_rollback", dm.ClassNotMigrated: "not_migrated", dm.ClassVerified: "not_migrated",
		dm.ClassLocalVariant: "local_variant", dm.ClassNonR2Source: "non_r2_source", dm.ClassLapsedExport: "",
		dm.Class("bogus"): "",
	}
	if n := len(dm.Classes()); n != 9 {
		t.Fatalf("%d classes, want the plan's eight and the hosted lapse's export", n)
	}
	for c, r := range want {
		if got := c.Reason(); got != r {
			t.Errorf("%s's reason is %q, want %q", c, got, r)
		}
	}
	if got := dm.Refusals(); len(got) != 3 || got[2] != dm.RefusalLibraryHeld {
		t.Errorf("the refusals are %v", got)
	}
}
