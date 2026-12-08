package playback_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/player/dsdstate"
	"github.com/acoseac/1-bit-bridge/internal/player/format"
	"github.com/acoseac/1-bit-bridge/internal/player/playback"
	"github.com/acoseac/1-bit-bridge/internal/player/playback/playbacktest"
	"github.com/acoseac/1-bit-bridge/internal/player/policy"
)

// TestADoPAdmissionAfterAnEvidenceStepCarriesThePublishedRung (backlog
// B778): a session's first occurrence admitted at DSD256 as DoP, after an
// evidence step its own refresh publishes beside the set as it was, carries
// the rung that refresh published for its tuple. The DAC takes DoP's carrier
// at DSD128 and DSD256 alone, so DSD64 is refused and the tuple's place among
// the tuples (1) is neither the first nor its place among the rates (2).
func TestADoPAdmissionAfterAnEvidenceStepCarriesThePublishedRung(t *testing.T) {
	box := playbacktest.NewBox(5)
	s32 := playbacktest.S32Altset()
	s32.Rates = []int{352800, 705600}
	box.SetAltsets(5, 0, s32, playbacktest.S24Altset(), playbacktest.NativeAltset())
	store := playbacktest.NewMemStore(playbacktest.ChoiceState(dsdstate.ModeDoP))
	b := policyBackend(t, box, store, shippedList(t))
	b.RefreshDSD(true)
	first := b.Policy()
	none := playback.DSDEvidence{}
	if rates, transports := ratesOf(first); !slices.Equal(rates, []int{playbacktest.DSD128, playbacktest.DSD256}) ||
		!slices.Equal(transports, []string{playback.TransportDoP, playback.TransportDoP}) {
		t.Fatalf("the set publishes %+v; want DoP at DSD128, then DSD256: a premise moved", first.Tuples)
	}
	v := first.DSD
	if v == nil || !slices.ContainsFunc(v.Refused, func(r playback.DSDRefusal) bool { return r.BitRate == playbacktest.DSD64 }) ||
		len(v.Evidence) != 2 || v.Evidence[0] != none || v.Evidence[1] != none {
		t.Fatalf("the read side %+v; want DSD64 refused and no rung on either tuple: a premise moved", v)
	}

	// The step, with no refresh: DoP at DSD256 played 5 s under the DAC's
	// firmware.
	next := store.State()
	for i := range next.DACs {
		if next.DACs[i].Key.Equal(playbacktest.DACKey()) {
			next.DACs[i].Evidence = append(next.DACs[i].Evidence, dsdstate.Evidence{Transport: dsdstate.TransportDoP, Format: string(format.S32LE),
				BitRate: playbacktest.DSD256, BCDDevice: playbacktest.DACBCD, StreamingObservedAt: playbacktest.T0})
		}
	}
	store.Set(next)

	_, pp, converts, err := b.AdmitDSDPlanForTest(dsdAt(playbacktest.DSD256), true)
	if err != nil || converts || pp.Outcome != policy.OutcomeDoP {
		t.Fatalf("the DSD256 entry was admitted as %s (converts %v, %v); want DoP: a premise moved", pp.Outcome, converts, err)
	}
	p := b.Policy()
	if p.Generation != first.Generation || !reflect.DeepEqual(p.Tuples, first.Tuples) {
		t.Fatalf("the admission's refresh published generation %d, %+v; want %d, %+v: the step moves no plan", p.Generation, p.Tuples, first.Generation, first.Tuples)
	}
	if p.DSD == nil || len(p.DSD.Evidence) != 2 {
		t.Fatalf("the read side %+v; want an entry for each tuple: a premise moved", p.DSD)
	}
	want := p.DSD.Evidence[1]
	if want != (playback.DSDEvidence{Rung: "streaming_observed", On: "2026-11-06"}) || p.DSD.Evidence[0] != none {
		t.Fatalf("the read side publishes %+v; want DSD128 with none, DSD256 streaming_observed on 2026-11-06: a premise moved", p.DSD.Evidence)
	}
	if got := (playback.DSDEvidence{Rung: string(pp.Evidence), On: pp.EvidenceOn}); got != want {
		t.Errorf("the admission's plan carries %+v; want the view's %+v", got, want)
	}
}
