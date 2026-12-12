package directmedia_test

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	dm "github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/directmedia/directmediafake"
)

// The byte routes' decisions as they stood before the resolver's surface
// (backlog B1004 PR 3c): every request kind, client version and intent of the
// four byte routes, on both of their surfaces, in each state the classifier
// reads, its decision written out as it was captured at the commit before
// the resolver's surface came. A change to the classifier for the resolver
// that moves one of them turns a row red.

// baselineRequest is one byte request of the grid, on either surface.
type baselineRequest struct {
	kind    string
	version string
	export  bool
}

// baselineRequests is each kind of request in each client version and
// intent: 24 a surface.
func baselineRequests() []baselineRequest {
	var out []baselineRequest
	for _, kind := range []string{"routed", "rendition", "original", "outside"} {
		for _, version := range []string{"2.4", "2.0", ""} {
			for _, export := range []bool{false, true} {
				out = append(out, baselineRequest{kind, version, export})
			}
		}
	}
	return out
}

// request is r on surface.
func (r baselineRequest) request(surface dm.Surface) dm.Request {
	req := dm.Request{Surface: surface, ClientVersion: r.version, Export: r.export, Size: 10, MTimeNs: 20}
	switch r.kind {
	case "routed":
		req.Routed = true
	case "rendition":
		req.Rendition, req.Path = true, testFile
	case "original":
		req.Path = testFile
	case "outside":
		req.Path = "/srv/other/x.flac"
	}
	return req
}

// baselineCode is d written short: its refusal (R direct_media_required, P
// policy_unavailable, H library_held), or its class, with @ its epoch and ^
// the run it was admitted on.
func baselineCode(d dm.Decision) string {
	switch d.Refusal {
	case dm.RefusalDirectMediaRequired:
		return "R"
	case dm.RefusalPolicyUnavailable:
		return "P"
	case dm.RefusalLibraryHeld:
		return "H"
	case "":
	default:
		return "?" + string(d.Refusal)
	}
	code := map[dm.Class]string{dm.ClassEligible: "el", dm.ClassPreCutoff: "pc", dm.ClassPublicationPending: "pp",
		dm.ClassOperatorRollback: "or", dm.ClassNotMigrated: "nm", dm.ClassVerified: "ve", dm.ClassLocalVariant: "lv",
		dm.ClassNonR2Source: "nr", dm.ClassLapsedExport: "lx", "": "-"}[d.Class]
	if code == "" {
		code = "?" + string(d.Class)
	}
	if d.Epoch != 0 {
		code += "@" + strconv.FormatInt(d.Epoch, 10)
	}
	if d.Since != 0 {
		code += "^" + strconv.FormatUint(d.Since, 10)
	}
	return code
}

// baselineState is one state of the grid; its decisions are
// baselineDecisions'.
type baselineState struct {
	name                      string
	hosted, holdOnly, nilSnap bool
	root                      string // "" for testMount; "-" for none
	learned                   *learnedStub
	at                        time.Duration
	set                       []func(s *dm.Snapshot)
}

// baselineCutoff, baselineStale and the rest are the grid's changes to the
// base snapshot.
var (
	baselineCutoff = eligibleCutoff
	baselineStale  = func(s *dm.Snapshot) { s.Policy.Taken.ValidUntil = classifyAt }
	baselineFloor  = func(since time.Duration) func(*dm.Snapshot) {
		return func(s *dm.Snapshot) {
			s.Policy.Taken.LegacyCutoff = &dm.Cutoff{Since: classifyAt.Add(since), MinClientVersion: "next"}
		}
	}
	baselineNoPolicy = func(s *dm.Snapshot) { s.Policy = dm.PolicyReading{State: dm.PolicyNone} }
	baselineMarker   = func(m dm.MarkerReading) func(*dm.Snapshot) { return func(s *dm.Snapshot) { s.Marker = m } }
	baselineHeld     = func(reasons ...string) func(*dm.Snapshot) {
		return func(s *dm.Snapshot) { s.Hold = directmediafake.Held(classifyAt, 7, reasons...) }
	}
	baselineUnknown = func(s *dm.Snapshot) { s.Hold = dm.Hold{State: dm.HoldUnknown, Reason: dm.ReasonMissing} }
	baselineDeleted = func(s *dm.Snapshot) { s.Hold.State = dm.HoldDeleting }
)

// TestTheByteRoutesDecideAsTheyDidBeforeTheResolversSurface: every request
// the four byte routes classify, on SurfaceV1 and SurfaceConsole, in each
// state, gets the decision captured before the resolver's surface came.
func TestTheByteRoutesDecideAsTheyDidBeforeTheResolversSurface(t *testing.T) {
	states := []baselineState{
		{name: "nothing read", nilSnap: true},
		{name: "a policy current, no cutoff"},
		{name: "a local marker", set: []func(*dm.Snapshot){baselineMarker(dm.MarkerReading{State: dm.MigrationLocal})}},
		{name: "no marker in a trusted directory", set: []func(*dm.Snapshot){
			baselineMarker(dm.MarkerReading{State: dm.MigrationLocal, Reason: dm.ReasonMissing}), baselineNoPolicy}},
		{name: "a copying marker", set: []func(*dm.Snapshot){baselineMarker(dm.MarkerReading{State: dm.MigrationCopying})}},
		{name: "a verified marker", set: []func(*dm.Snapshot){baselineMarker(dm.MarkerReading{State: dm.MigrationVerified})}},
		{name: "an untrusted state with no policy", set: []func(*dm.Snapshot){
			baselineMarker(dm.MarkerReading{State: dm.StateUntrusted, Reason: dm.ReasonWritable, Element: dm.ElementDirectory}), baselineNoPolicy}},
		{name: "a marker not taken", set: []func(*dm.Snapshot){
			baselineMarker(dm.MarkerReading{State: dm.MigrationDirectEnabled, Reason: dm.ReasonNotJSON})}},
		{name: "no policy taken", set: []func(*dm.Snapshot){baselineNoPolicy}},
		{name: "the cutoff in force", set: []func(*dm.Snapshot){baselineCutoff}},
		{name: "a cutoff not in force yet", set: []func(*dm.Snapshot){func(s *dm.Snapshot) {
			s.Policy.Taken.LegacyCutoff = &dm.Cutoff{Since: classifyAt.Add(time.Hour), MinClientVersion: "2.4"}
		}}},
		{name: "a floor in force that does not parse", set: []func(*dm.Snapshot){baselineFloor(-time.Hour)}},
		{name: "a floor not in force that does not parse", set: []func(*dm.Snapshot){baselineFloor(time.Hour)}},
		{name: "the cutoff in force, the policy stale", set: []func(*dm.Snapshot){baselineCutoff, baselineStale}},
		{name: "no cutoff, the policy stale", set: []func(*dm.Snapshot){baselineStale}},
		{name: "the cutoff in force beside a setting that cannot run", set: []func(*dm.Snapshot){baselineCutoff, func(s *dm.Snapshot) {
			s.CannotRun = []string{"directMedia.metricsSocket"}
		}}},
		{name: "a rollback by the policy", set: []func(*dm.Snapshot){baselineCutoff, func(s *dm.Snapshot) {
			s.Policy.Taken.DeliveryMode = dm.DeliveryBridge
		}}},
		{name: "a rollback fact above the policy", learned: &learnedStub{rollback: 43}, set: []func(*dm.Snapshot){baselineCutoff}},
		{name: "a rollback fact the policy reached", learned: &learnedStub{rollback: 42}, set: []func(*dm.Snapshot){baselineCutoff}},
		{name: "a publication listed", set: []func(*dm.Snapshot){baselineCutoff, func(s *dm.Snapshot) {
			s.Policy.Taken.PublicationPending = []dm.Representation{{Path: testRel}}
		}}},
		{name: "a publication listed for a rendition alone", set: []func(*dm.Snapshot){baselineCutoff, func(s *dm.Snapshot) {
			id := "optimized-v2-44100-16"
			s.Policy.Taken.PublicationPending = []dm.Representation{{Path: testRel, Variant: &id}}
		}}},
		{name: "a publication fact at the stat", learned: &learnedStub{pending: map[string]bool{factKey(testRel, 10, 20): true}},
			set: []func(*dm.Snapshot){baselineCutoff}},
		{name: "a publication fact at another stat", learned: &learnedStub{pending: map[string]bool{factKey(testRel, 10, 21): true}},
			set: []func(*dm.Snapshot){baselineCutoff}},
		{name: "the cutoff in force, held", set: []func(*dm.Snapshot){baselineCutoff, baselineHeld("fair_use")}},
		{name: "the cutoff in force, being deleted", set: []func(*dm.Snapshot){baselineCutoff, baselineDeleted}},
		{name: "the cutoff in force, a hold that cannot be read", set: []func(*dm.Snapshot){baselineCutoff, baselineUnknown}},
		{name: "the cutoff in force, the hold unconfirmed", at: dm.ConfirmBound + time.Millisecond, set: []func(*dm.Snapshot){baselineCutoff}},
		{name: "the cutoff in force, past the hold's validUntil", at: 2 * time.Second, set: []func(*dm.Snapshot){baselineCutoff, func(s *dm.Snapshot) {
			s.Hold.ValidUntil = classifyAt.Add(time.Second)
		}}},
		{name: "the cutoff in force, libraryRoot cannot run", set: []func(*dm.Snapshot){baselineCutoff, func(s *dm.Snapshot) {
			s.CannotRun = []string{"directMedia.libraryRoot"}
		}}},
		{name: "the cutoff in force, no libraryRoot", root: "-", set: []func(*dm.Snapshot){baselineCutoff}},
		{name: "no cutoff, held", set: []func(*dm.Snapshot){baselineHeld("fair_use")}},
		{name: "hosted, active, the cutoff in force", hosted: true, set: []func(*dm.Snapshot){baselineCutoff}},
		{name: "hosted, active, no cutoff", hosted: true},
		{name: "hosted, a lapse alone, the cutoff in force", hosted: true, set: []func(*dm.Snapshot){baselineCutoff, baselineHeld("lapsed")}},
		{name: "hosted, a lapse alone, the policy stale", hosted: true, set: []func(*dm.Snapshot){baselineCutoff, baselineStale, baselineHeld("lapsed")}},
		{name: "hosted, a lapse alone, no policy", hosted: true, set: []func(*dm.Snapshot){baselineNoPolicy, baselineHeld("lapsed")}},
		{name: "hosted, a lapse alone, a floor that does not parse", hosted: true, set: []func(*dm.Snapshot){baselineFloor(-time.Hour), baselineHeld("lapsed")}},
		{name: "hosted, a lapse alone on no run", hosted: true, set: []func(*dm.Snapshot){baselineCutoff, baselineHeld("lapsed"), func(s *dm.Snapshot) {
			s.HoldTrail.Since = 0
		}}},
		{name: "hosted, held", hosted: true, set: []func(*dm.Snapshot){baselineCutoff, baselineHeld("fair_use")}},
		{name: "hosted, being deleted", hosted: true, set: []func(*dm.Snapshot){baselineCutoff, baselineDeleted}},
		{name: "hosted, a hold that cannot be read", hosted: true, set: []func(*dm.Snapshot){baselineCutoff, baselineUnknown}},
		{name: "hosted, the hold unconfirmed", hosted: true, at: dm.ConfirmBound + time.Millisecond, set: []func(*dm.Snapshot){baselineCutoff}},
		{name: "hosted, a rendition's local marker", hosted: true, set: []func(*dm.Snapshot){baselineMarker(dm.MarkerReading{State: dm.MigrationLocal})}},
		{name: "hold-only, active", hosted: true, holdOnly: true, set: []func(*dm.Snapshot){baselineNoPolicy}},
		{name: "hold-only, a lapse alone", hosted: true, holdOnly: true, set: []func(*dm.Snapshot){baselineNoPolicy, baselineHeld("lapsed")}},
		{name: "hold-only, held", hosted: true, holdOnly: true, set: []func(*dm.Snapshot){baselineHeld("fair_use")}},
	}
	requests := baselineRequests()
	for _, sc := range states {
		st := dm.State{LibraryRoot: testMount, Now: classifyAt.Add(sc.at), Hosted: sc.hosted, DirectMedia: !sc.holdOnly}
		if sc.root == "-" {
			st.LibraryRoot = ""
		}
		if !sc.nilSnap {
			s := directmediafake.Migrated(classifyAt, directmediafake.Policy(classifyAt, 42), directmediafake.Active(classifyAt, 7))
			s.HoldTrail = dm.HoldTrail{Seq: 5, Since: 3}
			for _, f := range sc.set {
				f(s)
			}
			st.Snapshot = s
		}
		if sc.learned != nil {
			st.Learned = *sc.learned
		}
		want, ok := baselineDecisions[sc.name]
		if !ok {
			t.Errorf("%s: no decisions captured", sc.name)
		}
		for _, surface := range []struct {
			s    dm.Surface
			want string
		}{{dm.SurfaceV1, want[0]}, {dm.SurfaceConsole, want[1]}} {
			got := make([]string, 0, len(requests))
			for _, r := range requests {
				got = append(got, baselineCode(dm.Classify(r.request(surface.s), st)))
			}
			if g := strings.Join(got, " "); g != surface.want {
				t.Errorf("%s on %s:\n got %s\nwant %s", sc.name, surface.s, fmt.Sprintf("%q", g), fmt.Sprintf("%q", surface.want))
			}
		}
	}
}

// baselineDecisions is each state's decisions, captured before the resolver's
// surface came: on SurfaceV1, then on SurfaceConsole, each request in
// baselineRequests' order (baselineCode's letters).
var baselineDecisions = map[string][2]string{
	"nothing read": {
		"nr nr nr nr nr nr lv lv lv lv lv lv P P P P P P P P P P P P",
		"nr nr nr nr nr nr lv lv lv lv lv lv P P P P P P P P P P P P",
	},
	"a policy current, no cutoff": {
		"nr nr nr nr nr nr lv lv lv lv lv lv pc pc pc pc pc pc nr nr nr nr nr nr",
		"nr nr nr nr nr nr lv lv lv lv lv lv pc pc pc pc pc pc nr nr nr nr nr nr",
	},
	"a local marker": {
		"nr nr nr nr nr nr lv lv lv lv lv lv nm nm nm nm nm nm nr nr nr nr nr nr",
		"nr nr nr nr nr nr lv lv lv lv lv lv nm nm nm nm nm nm nr nr nr nr nr nr",
	},
	"no marker in a trusted directory": {
		"nr nr nr nr nr nr lv lv lv lv lv lv nm nm nm nm nm nm nr nr nr nr nr nr",
		"nr nr nr nr nr nr lv lv lv lv lv lv nm nm nm nm nm nm nr nr nr nr nr nr",
	},
	"a copying marker": {
		"nr nr nr nr nr nr lv lv lv lv lv lv nm nm nm nm nm nm nr nr nr nr nr nr",
		"nr nr nr nr nr nr lv lv lv lv lv lv nm nm nm nm nm nm nr nr nr nr nr nr",
	},
	"a verified marker": {
		"nr nr nr nr nr nr lv lv lv lv lv lv ve ve ve ve ve ve nr nr nr nr nr nr",
		"nr nr nr nr nr nr lv lv lv lv lv lv ve ve ve ve ve ve nr nr nr nr nr nr",
	},
	"an untrusted state with no policy": {
		"nr nr nr nr nr nr lv lv lv lv lv lv P P P P P P nr nr nr nr nr nr",
		"nr nr nr nr nr nr lv lv lv lv lv lv P P P P P P nr nr nr nr nr nr",
	},
	"a marker not taken": {
		"nr nr nr nr nr nr lv lv lv lv lv lv pc pc pc pc pc pc nr nr nr nr nr nr",
		"nr nr nr nr nr nr lv lv lv lv lv lv pc pc pc pc pc pc nr nr nr nr nr nr",
	},
	"no policy taken": {
		"nr nr nr nr nr nr lv lv lv lv lv lv P P P P P P nr nr nr nr nr nr",
		"nr nr nr nr nr nr lv lv lv lv lv lv P P P P P P nr nr nr nr nr nr",
	},
	"the cutoff in force": {
		"nr nr nr nr nr nr lv lv lv lv lv lv el@7 el@7 R R R R nr nr nr nr nr nr",
		"nr nr nr nr nr nr lv lv lv lv lv lv el@7 el@7 el@7 el@7 el@7 el@7 nr nr nr nr nr nr",
	},
	"a cutoff not in force yet": {
		"nr nr nr nr nr nr lv lv lv lv lv lv pc pc pc pc pc pc nr nr nr nr nr nr",
		"nr nr nr nr nr nr lv lv lv lv lv lv pc pc pc pc pc pc nr nr nr nr nr nr",
	},
	"a floor in force that does not parse": {
		"nr nr nr nr nr nr lv lv lv lv lv lv P P P P P P nr nr nr nr nr nr",
		"nr nr nr nr nr nr lv lv lv lv lv lv P P P P P P nr nr nr nr nr nr",
	},
	"a floor not in force that does not parse": {
		"nr nr nr nr nr nr lv lv lv lv lv lv pc pc pc pc pc pc nr nr nr nr nr nr",
		"nr nr nr nr nr nr lv lv lv lv lv lv pc pc pc pc pc pc nr nr nr nr nr nr",
	},
	"the cutoff in force, the policy stale": {
		"nr nr nr nr nr nr lv lv lv lv lv lv P P R R R R nr nr nr nr nr nr",
		"nr nr nr nr nr nr lv lv lv lv lv lv P P P P P P nr nr nr nr nr nr",
	},
	"no cutoff, the policy stale": {
		"nr nr nr nr nr nr lv lv lv lv lv lv pc pc pc pc pc pc nr nr nr nr nr nr",
		"nr nr nr nr nr nr lv lv lv lv lv lv pc pc pc pc pc pc nr nr nr nr nr nr",
	},
	"the cutoff in force beside a setting that cannot run": {
		"nr nr nr nr nr nr lv lv lv lv lv lv P P R R R R nr nr nr nr nr nr",
		"nr nr nr nr nr nr lv lv lv lv lv lv P P P P P P nr nr nr nr nr nr",
	},
	"a rollback by the policy": {
		"nr nr nr nr nr nr lv lv lv lv lv lv or or or or or or nr nr nr nr nr nr",
		"nr nr nr nr nr nr lv lv lv lv lv lv or or or or or or nr nr nr nr nr nr",
	},
	"a rollback fact above the policy": {
		"nr nr nr nr nr nr lv lv lv lv lv lv or or or or or or nr nr nr nr nr nr",
		"nr nr nr nr nr nr lv lv lv lv lv lv or or or or or or nr nr nr nr nr nr",
	},
	"a rollback fact the policy reached": {
		"nr nr nr nr nr nr lv lv lv lv lv lv el@7 el@7 R R R R nr nr nr nr nr nr",
		"nr nr nr nr nr nr lv lv lv lv lv lv el@7 el@7 el@7 el@7 el@7 el@7 nr nr nr nr nr nr",
	},
	"a publication listed": {
		"nr nr nr nr nr nr lv lv lv lv lv lv pp pp pp pp pp pp nr nr nr nr nr nr",
		"nr nr nr nr nr nr lv lv lv lv lv lv pp pp pp pp pp pp nr nr nr nr nr nr",
	},
	"a publication listed for a rendition alone": {
		"nr nr nr nr nr nr lv lv lv lv lv lv el@7 el@7 R R R R nr nr nr nr nr nr",
		"nr nr nr nr nr nr lv lv lv lv lv lv el@7 el@7 el@7 el@7 el@7 el@7 nr nr nr nr nr nr",
	},
	"a publication fact at the stat": {
		"nr nr nr nr nr nr lv lv lv lv lv lv pp pp pp pp pp pp nr nr nr nr nr nr",
		"nr nr nr nr nr nr lv lv lv lv lv lv pp pp pp pp pp pp nr nr nr nr nr nr",
	},
	"a publication fact at another stat": {
		"nr nr nr nr nr nr lv lv lv lv lv lv el@7 el@7 R R R R nr nr nr nr nr nr",
		"nr nr nr nr nr nr lv lv lv lv lv lv el@7 el@7 el@7 el@7 el@7 el@7 nr nr nr nr nr nr",
	},
	"the cutoff in force, held": {
		"nr nr nr nr nr nr lv lv lv lv lv lv H H R R R R nr nr nr nr nr nr",
		"nr nr nr nr nr nr lv lv lv lv lv lv H H H H H H nr nr nr nr nr nr",
	},
	"the cutoff in force, being deleted": {
		"nr nr nr nr nr nr lv lv lv lv lv lv H H R R R R nr nr nr nr nr nr",
		"nr nr nr nr nr nr lv lv lv lv lv lv H H H H H H nr nr nr nr nr nr",
	},
	"the cutoff in force, a hold that cannot be read": {
		"nr nr nr nr nr nr lv lv lv lv lv lv P P R R R R nr nr nr nr nr nr",
		"nr nr nr nr nr nr lv lv lv lv lv lv P P P P P P nr nr nr nr nr nr",
	},
	"the cutoff in force, the hold unconfirmed": {
		"nr nr nr nr nr nr lv lv lv lv lv lv P P R R R R nr nr nr nr nr nr",
		"nr nr nr nr nr nr lv lv lv lv lv lv P P P P P P nr nr nr nr nr nr",
	},
	"the cutoff in force, past the hold's validUntil": {
		"nr nr nr nr nr nr lv lv lv lv lv lv P P R R R R nr nr nr nr nr nr",
		"nr nr nr nr nr nr lv lv lv lv lv lv P P P P P P nr nr nr nr nr nr",
	},
	"the cutoff in force, libraryRoot cannot run": {
		"nr nr nr nr nr nr lv lv lv lv lv lv P P R R R R P P R R R R",
		"nr nr nr nr nr nr lv lv lv lv lv lv P P P P P P P P P P P P",
	},
	"the cutoff in force, no libraryRoot": {
		"nr nr nr nr nr nr lv lv lv lv lv lv el@7 el@7 R R R R el@7 el@7 R R R R",
		"nr nr nr nr nr nr lv lv lv lv lv lv el@7 el@7 el@7 el@7 el@7 el@7 el@7 el@7 el@7 el@7 el@7 el@7",
	},
	"no cutoff, held": {
		"nr nr nr nr nr nr lv lv lv lv lv lv pc pc pc pc pc pc nr nr nr nr nr nr",
		"nr nr nr nr nr nr lv lv lv lv lv lv pc pc pc pc pc pc nr nr nr nr nr nr",
	},
	"hosted, active, the cutoff in force": {
		"nr nr nr nr nr nr lv@7 lv^3 lv@7 lv^3 lv@7 lv^3 el@7 el^3 R R R R nr@7 nr^3 nr@7 nr^3 nr@7 nr^3",
		"nr nr nr nr nr nr lv@7 lv^3 lv@7 lv^3 lv@7 lv^3 el@7 el^3 el@7 el^3 el@7 el^3 nr@7 nr^3 nr@7 nr^3 nr@7 nr^3",
	},
	"hosted, active, no cutoff": {
		"nr nr nr nr nr nr lv@7 lv^3 lv@7 lv^3 lv@7 lv^3 pc@7 pc^3 pc@7 pc^3 pc@7 pc^3 nr@7 nr^3 nr@7 nr^3 nr@7 nr^3",
		"nr nr nr nr nr nr lv@7 lv^3 lv@7 lv^3 lv@7 lv^3 pc@7 pc^3 pc@7 pc^3 pc@7 pc^3 nr@7 nr^3 nr@7 nr^3 nr@7 nr^3",
	},
	"hosted, a lapse alone, the cutoff in force": {
		"nr nr nr nr nr nr H lv^3 H lv^3 H lv^3 H el^3 H el^3 H el^3 H nr^3 H nr^3 H nr^3",
		"nr nr nr nr nr nr H lv^3 H lv^3 H lv^3 H el^3 H el^3 H el^3 H nr^3 H nr^3 H nr^3",
	},
	"hosted, a lapse alone, the policy stale": {
		"nr nr nr nr nr nr H lv^3 H lv^3 H lv^3 H lx^3 H lx^3 H lx^3 H nr^3 H nr^3 H nr^3",
		"nr nr nr nr nr nr H lv^3 H lv^3 H lv^3 H lx^3 H lx^3 H lx^3 H nr^3 H nr^3 H nr^3",
	},
	"hosted, a lapse alone, no policy": {
		"nr nr nr nr nr nr H lv^3 H lv^3 H lv^3 H lx^3 H lx^3 H lx^3 H nr^3 H nr^3 H nr^3",
		"nr nr nr nr nr nr H lv^3 H lv^3 H lv^3 H lx^3 H lx^3 H lx^3 H nr^3 H nr^3 H nr^3",
	},
	"hosted, a lapse alone, a floor that does not parse": {
		"nr nr nr nr nr nr H lv^3 H lv^3 H lv^3 H el^3 H el^3 H el^3 H nr^3 H nr^3 H nr^3",
		"nr nr nr nr nr nr H lv^3 H lv^3 H lv^3 H el^3 H el^3 H el^3 H nr^3 H nr^3 H nr^3",
	},
	"hosted, a lapse alone on no run": {
		"nr nr nr nr nr nr H P H P H P H P H P H P H P H P H P",
		"nr nr nr nr nr nr H P H P H P H P H P H P H P H P H P",
	},
	"hosted, held": {
		"nr nr nr nr nr nr H H H H H H H H H H H H H H H H H H",
		"nr nr nr nr nr nr H H H H H H H H H H H H H H H H H H",
	},
	"hosted, being deleted": {
		"nr nr nr nr nr nr H H H H H H H H H H H H H H H H H H",
		"nr nr nr nr nr nr H H H H H H H H H H H H H H H H H H",
	},
	"hosted, a hold that cannot be read": {
		"nr nr nr nr nr nr P P P P P P P P P P P P P P P P P P",
		"nr nr nr nr nr nr P P P P P P P P P P P P P P P P P P",
	},
	"hosted, the hold unconfirmed": {
		"nr nr nr nr nr nr P P P P P P P P P P P P P P P P P P",
		"nr nr nr nr nr nr P P P P P P P P P P P P P P P P P P",
	},
	"hosted, a rendition's local marker": {
		"nr nr nr nr nr nr lv@7 lv^3 lv@7 lv^3 lv@7 lv^3 nm@7 nm^3 nm@7 nm^3 nm@7 nm^3 nr@7 nr^3 nr@7 nr^3 nr@7 nr^3",
		"nr nr nr nr nr nr lv@7 lv^3 lv@7 lv^3 lv@7 lv^3 nm@7 nm^3 nm@7 nm^3 nm@7 nm^3 nr@7 nr^3 nr@7 nr^3 nr@7 nr^3",
	},
	"hold-only, active": {
		"nr nr nr nr nr nr lv@7 lv^3 lv@7 lv^3 lv@7 lv^3 nm@7 nm^3 nm@7 nm^3 nm@7 nm^3 nm@7 nm^3 nm@7 nm^3 nm@7 nm^3",
		"nr nr nr nr nr nr lv@7 lv^3 lv@7 lv^3 lv@7 lv^3 nm@7 nm^3 nm@7 nm^3 nm@7 nm^3 nm@7 nm^3 nm@7 nm^3 nm@7 nm^3",
	},
	"hold-only, a lapse alone": {
		"nr nr nr nr nr nr H lv^3 H lv^3 H lv^3 H nm^3 H nm^3 H nm^3 H nm^3 H nm^3 H nm^3",
		"nr nr nr nr nr nr H lv^3 H lv^3 H lv^3 H nm^3 H nm^3 H nm^3 H nm^3 H nm^3 H nm^3",
	},
	"hold-only, held": {
		"nr nr nr nr nr nr H H H H H H H H H H H H H H H H H H",
		"nr nr nr nr nr nr H H H H H H H H H H H H H H H H H H",
	},
}
