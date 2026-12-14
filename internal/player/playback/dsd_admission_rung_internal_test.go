package playback

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/player/dsdstate"
	"github.com/acoseac/1-bit-bridge/internal/player/engine"
	"github.com/acoseac/1-bit-bridge/internal/player/format"
	"github.com/acoseac/1-bit-bridge/internal/player/policy"
)

// An occurrence admitted after an evidence step carries the rung published
// beside its set when its admission settles (backlog B778): a refresh that
// moves only evidence keeps the set's pointer and publishes the new rung in
// the pair's view alone (publishLocked), never in the set's own plans.

// rungStep is the evidence step: native DSD64 in DSD_U32_BE played 5 s on the
// fixture DAC under its firmware, on 2026-11-06.
var rungStep = dsdstate.Evidence{Transport: dsdstate.TransportNative, Format: string(format.DSDU32BE), BitRate: dsdstate.DSD64, BCDDevice: fixtureBCD, StreamingObservedAt: fixtureT0}

// observedRung is the rung and date rungStep gives the DSD64 tuple.
var observedRung = DSDEvidence{Rung: "streaming_observed", On: "2026-11-06"}

// stepped adds rungStep to the fixture DAC's entry.
func stepped(d *dsdstate.DAC) { d.Evidence = append(d.Evidence, rungStep) }

// unstepped takes rungStep's record away from the fixture DAC's entry.
func unstepped(d *dsdstate.DAC) {
	d.Evidence = slices.DeleteFunc(d.Evidence, func(e dsdstate.Evidence) bool {
		return e.Transport == rungStep.Transport && e.BitRate == rungStep.BitRate
	})
}

// cappedAt128 caps the fixture DAC's native choice at DSD128: DSD256 leaves
// the set, a new set, and DSD64 plays as it did.
func cappedAt128(d *dsdstate.DAC) {
	d.Choice = &dsdstate.Choice{Mode: dsdstate.ModeNative, MaxBitRate: dsdstate.DSD128, Revision: 1, SetAt: fixtureT0, SetBy: dsdstate.ByApp}
}

// rungRig is a revocation rig whose content is decode's DSD64 golden, its
// DSD64 tuple's rung none before anything else: else the step moves nothing.
func rungRig(t *testing.T) *revocationRig {
	t.Helper()
	r := newRevocationRig(t)
	r.b.cfg.Resolver = readGoldenDSD(t)
	if e, ok := dsd64Rung(r.b.Policy()); !ok || e != (DSDEvidence{}) {
		t.Fatalf("before the step the DSD64 tuple's rung is %+v (found %v); want none: a premise moved", e, ok)
	}
	return r
}

// dsd64Rung is the DSD64 tuple's entry in p's read side, at its index in
// p.Tuples, false where p has none.
func dsd64Rung(p PlayerPolicy) (DSDEvidence, bool) {
	i := slices.IndexFunc(p.Tuples, func(n engine.NativePlan) bool { return n.Tuple.BitRate == dsdstate.DSD64 })
	if i < 0 || p.DSD == nil || i >= len(p.DSD.Evidence) {
		return DSDEvidence{}, false
	}
	return p.DSD.Evidence[i], true
}

// edit changes the fixture DAC's entry in the rig's state as a write does.
func (r *revocationRig) edit(f func(d *dsdstate.DAC)) error {
	key, err := dsdstate.KeyOf(fixtureUSB(), "Test DAC")
	if err != nil {
		return err
	}
	return r.b.cfg.DSD.Store.Update(func(st *dsdstate.State) error { f(st.Entry(key, fixtureStamp)); return nil })
}

// change is edit and a refresh, saying what went wrong, "" for nothing: the
// edit's failure, or a set kept where kept is false or replaced where it is
// true. A seam can call it.
func (r *revocationRig) change(f func(d *dsdstate.DAC), kept bool) string {
	before := r.b.dsd.Load()
	if err := r.edit(f); err != nil {
		return err.Error()
	}
	r.b.RefreshDSD(true)
	if (r.b.dsd.Load() == before) != kept {
		return fmt.Sprintf("the refresh kept the set: %v; the case needs %v: a premise moved", !kept, kept)
	}
	return ""
}

// under is the set o holds, read under the session's lock.
func (r *revocationRig) under(o *occ) *dsdSet {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	return o.admitted
}

// successor opens a DSD64 successor of the rig's session on the case's
// goroutine, seam its Opened seam, and answers it, its set and its plan once
// the open has ended. A premise the seam says moved ("" for none) is said
// with t.Error and ends the case once the open has, as admitted says one.
func (r *revocationRig) successor(t *testing.T, seam func(o *occ) string) (*occ, *dsdSet, engine.NativePlan) {
	t.Helper()
	o, ctx := successorOf(t, r.s, 3)
	moved := false
	r.b.cfg.Seams.Opened = func(engine.OccurrenceID, engine.Reference) {
		if why := seam(o); why != "" {
			t.Error(why)
			moved = true
		}
	}
	r.s.openSuccessor(ctx, o)
	if moved {
		t.FailNow()
	}
	r.s.mu.Lock()
	set, plan, refused := o.admitted, o.plan, o.refused
	r.s.mu.Unlock()
	if plan == nil || refused != nil {
		t.Fatalf("the successor was refused %+v, its plan %+v: the case needs one admitted", refused, plan)
	}
	return o, set, *plan
}

// admit is admitDSD's plan for o, a DSD64 entry of the rig's session, asked
// and awaited as admitted asks it; a refusal fails the case.
func (r *revocationRig) admit(t *testing.T, o *occ) engine.NativePlan {
	t.Helper()
	type answer struct {
		plan engine.NativePlan
		err  error
	}
	answered := make(chan answer, 1)
	go func() {
		plan, err := r.b.admitDSD(o, dsd64Entry)
		answered <- answer{plan, err}
	}()
	var a answer
	select {
	case a = <-answered:
	case <-time.After(handMadeBound):
		t.Fatalf("the admission did not answer within %v", handMadeBound)
	}
	if why := r.heldAfter("the admission"); why != "" {
		t.Fatal(why)
	}
	if a.err != nil {
		t.Fatalf("the DSD64 entry was refused: %v", a.err)
	}
	return a.plan
}

// observed is the evidence the backend publishes of o observed under plan
// (observeOccurrence, then Facts).
func (r *revocationRig) observed(t *testing.T, o *occ, plan engine.NativePlan) DSDEvidence {
	t.Helper()
	r.s.observeOccurrence(o, &output{transport: nativeTransport(plan), policyID: plan.PolicyID})
	_, f := r.b.Facts()
	if f == nil {
		t.Fatal("the backend published no observation")
	}
	return f.Evidence
}

// TestAnEntryAdmittedAfterAnEvidenceStepCarriesThePublishedRung (backlog
// B778): an entry admitted after an evidence step, the set's pointer kept,
// carries the rung published beside its set, wherever its admission settles:
// a successor admitted once the step was published; a session's first
// occurrence, whose own refresh publishes it; a successor admitted again at
// its open's end under a set a cap published, the step published beside it
// since; and a successor whose open the step meets, its set unchanged.
func TestAnEntryAdmittedAfterAnEvidenceStepCarriesThePublishedRung(t *testing.T) {
	carries := func(t *testing.T, name string, r *revocationRig, o *occ, plan engine.NativePlan) {
		t.Helper()
		want, ok := dsd64Rung(r.b.Policy())
		if !ok || want != observedRung {
			t.Fatalf("the published DSD64 tuple's rung is %+v (found %v); want %+v: a premise moved", want, ok, observedRung)
		}
		if got := r.observed(t, o, plan); got != want {
			t.Errorf("%s: the observation carries %+v; want the view's %+v", name, got, want)
		}
	}
	t.Run("successor", func(t *testing.T) {
		r := rungRig(t)
		if why := r.change(stepped, true); why != "" {
			t.Fatal(why)
		}
		o, _, plan := r.successor(t, func(*occ) string { return "" })
		carries(t, "successor", r, o, plan)
	})
	t.Run("leading", func(t *testing.T) {
		r := rungRig(t)
		set := r.b.dsd.Load()
		if err := r.edit(stepped); err != nil {
			t.Fatal(err)
		}
		o := &occ{owner: r.s, id: 9, leading: true}
		plan := r.admit(t, o)
		if r.b.dsd.Load() != set || r.under(o) != set {
			t.Fatal("the admission's refresh published a new set: the case needs the step beside the set as it was")
		}
		carries(t, "leading", r, o, plan)
	})
	t.Run("readmitted", func(t *testing.T) {
		r := rungRig(t)
		var capped *dsdSet
		o, under, plan := r.successor(t, func(*occ) string {
			if why := r.change(cappedAt128, false); why != "" {
				return why
			}
			capped = r.b.dsd.Load()
			return r.change(stepped, true)
		})
		if under != capped {
			t.Fatalf("the successor is under %p; want the capped set, %p", under, capped)
		}
		carries(t, "readmitted", r, o, plan)
	})
	t.Run("opening", func(t *testing.T) {
		r := rungRig(t)
		set := r.b.dsd.Load()
		o, under, plan := r.successor(t, func(o *occ) string {
			if r.under(o) != set {
				return "the successor was not admitted under the rig's set as its open read its first chunk: a premise moved"
			}
			return r.change(stepped, true)
		})
		if under != set {
			t.Fatalf("the successor is under %p; want the rig's set, %p", under, set)
		}
		carries(t, "opening", r, o, plan)
	})
}

// TestAnAdmissionBesideAnotherSetsPairKeepsItsSetsRung (backlog B778): a
// publication stores its set and then its pair, so an open's end can find a
// new set beside the pair published before it, where the occurrence is
// admitted under that set with that set's own rung, never the rung the older
// pair holds for its tuple. The case stands the older pair in that window
// once the cap's set is published, and puts the cap's pair back after.
func TestAnAdmissionBesideAnotherSetsPairKeepsItsSetsRung(t *testing.T) {
	r := rungRig(t)
	set := r.b.dsd.Load()
	var now *dsdPublished
	o, under, plan := r.successor(t, func(o *occ) string {
		if r.under(o) != set {
			return "the successor was not admitted under the rig's set as its open read its first chunk: a premise moved"
		}
		if why := r.change(stepped, true); why != "" {
			return why
		}
		before := r.b.dsdPub.Load()
		if e, ok := dsd64Rung(r.b.policyOf(before)); !ok || e != observedRung {
			return fmt.Sprintf("the step's pair holds %+v (found %v) for DSD64; want %+v: a premise moved", e, ok, observedRung)
		}
		if why := r.change(func(d *dsdstate.DAC) { unstepped(d); cappedAt128(d) }, false); why != "" {
			return why
		}
		now = r.b.dsdPub.Load()
		if p := now.set.set.At(dsdstate.DSD64).Plan; p.Outcome != policy.OutcomeNative || p.Evidence != "" {
			return fmt.Sprintf("the cap's set plays DSD64 %s at %q; want native with no rung: a premise moved", p.Outcome, p.Evidence)
		}
		r.b.mu.Lock()
		r.b.dsdPub.Store(before)
		r.b.mu.Unlock()
		return ""
	})
	r.b.mu.Lock()
	r.b.dsdPub.Store(now)
	r.b.mu.Unlock()
	if under != now.set {
		t.Errorf("the occurrence is under %p; want the set published, %p", under, now.set)
	}
	own := now.set.set.At(dsdstate.DSD64).Plan
	if got, want := r.observed(t, o, plan), (DSDEvidence{Rung: string(own.Evidence), On: own.EvidenceOn}); got != want {
		t.Errorf("the observation carries %+v; want its set's %+v", got, want)
	}
}
