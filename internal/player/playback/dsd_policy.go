package playback

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/alsa"
	"github.com/acoseac/1-bit-bridge/internal/alsactl"
	"github.com/acoseac/1-bit-bridge/internal/alsapcm"
	"github.com/acoseac/1-bit-bridge/internal/player/binding"
	"github.com/acoseac/1-bit-bridge/internal/player/dacprofile"
	"github.com/acoseac/1-bit-bridge/internal/player/dsdstate"
	"github.com/acoseac/1-bit-bridge/internal/player/engine"
	"github.com/acoseac/1-bit-bridge/internal/player/format"
	"github.com/acoseac/1-bit-bridge/internal/player/policy"
	"github.com/acoseac/1-bit-bridge/internal/usbid"
)

// The player's DSD in production (B728 B7, the cutover; the design's
// sections 3.1, 3.5 and 6.2): the effective policy (internal/player/policy)
// over the player's DSD state, the profile database and what the box
// establishes of the bound DAC now decides each DSD rate, and no approval
// record is read. One set, published under a generation, is what selection
// admits by and what GET /v1/outputs publishes; a change of the set is
// reconciled per occurrence (policy.Reconcile); what playback observes is
// recorded in the state. The approval's admission (Authorization) is the
// harness's alone.

// dsdTick is how often a session that holds a DSD occurrence reads the
// policy again, the gain check among it (the design's section 3.4: the 100
// ms monitor).
const dsdTick = 100 * time.Millisecond

// dsdIdle is how often the supervisor's refresh (RefreshDSD) reads the
// policy again when nothing says an input changed: a control, which no
// event announces, moves the DoP gain check's answer, and the published set
// should not lag one by more than this.
const dsdIdle = time.Second

// streamingObserved is the content an occurrence of a native or DoP tuple
// plays without a fault before the tuple's streaming_observed is recorded
// (the design's section 1.1).
const streamingObserved = 5 * time.Second

// DSDPolicy configures production's DSD admission (Config.DSD): the
// player's effective DSD policy, and where playback records what it observes
// of a DAC.
type DSDPolicy struct {
	// Store is the player's DSD state, its one writer: the policy reads its
	// state, and playback writes into it what it observed (a driver's
	// acceptance, streaming observed, first use observed). Nil is a state
	// that did not open, which refuses DSD at every rate.
	Store DSDStore
	// Profiles is the DAC profile database; nil knows no DAC.
	Profiles *dacprofile.Database
	// Kernel is the running kernel's release (uname -r), under which a
	// driver acceptance counts; "" records none.
	Kernel string
	// Bound is the DAC the binding resolves to now, from a reading of the box
	// that is fresh (the hotplug watcher's latest snapshot of the boot
	// binding, not stale, available): false while there is none, which is no
	// ground for a set.
	Bound func() (BoundDAC, bool)
	// Box reads what the policy takes of the bound card, bounded.
	Box DSDBox
	// Probes keeps the silent probe's answers; nil keeps none, and probes
	// nothing.
	Probes *alsapcm.ProbeCache
	// Now stamps what playback records; nil is time.Now.
	Now func() time.Time
	// Tick is what a session holding a DSD occurrence reads the policy again
	// on: a channel and the function that stops it; nil ticks every 100 ms.
	Tick func() (<-chan time.Time, func())
	// Log is where what the policy does is said; nil is the backend's.
	Log interface {
		Info(msg string, args ...any)
		Warn(msg string, args ...any)
	}
}

// BoundDAC is the DAC the binding resolves to now (DSDPolicy.Bound).
type BoundDAC struct {
	// Card is its card, and Device and Subdevice the bound PCM endpoint.
	Card, Device, Subdevice int
	// Identity is the unit as the reading resolved it: the policy reads the
	// card only while it is that unit at that enumeration (binding.SameUnit
	// and its DevNum), so a card renumbered since is never read for it.
	Identity alsa.USBIdentity
	// Enumeration tells this enumeration of the unit from every other, for
	// the probe's answers (alsapcm.ProbeUnit.Enumeration); in memory alone.
	Enumeration string
}

// DSDStore is the player's DSD state as the policy reads it and playback
// writes it (dsdstate.Store).
type DSDStore interface {
	State() dsdstate.State
	Update(func(*dsdstate.State) error) error
}

// DSDBox reads what the effective policy takes of a card (the design's
// section 3.1): the unit's model, the PCM device's playback altsets, and for
// the DoP gain check the kernel's table of the unit's controls and the card's
// controls. Each read is bounded and confined to its tree.
type DSDBox interface {
	UnitModel(card int) (alsa.UnitModel, error)
	// CardUnit is the card's unit as sysfs reads it now, false when the card
	// is not a readable USB unit.
	CardUnit(card int) (alsa.USBIdentity, bool)
	PlaybackAltsets(card, device int) ([]alsa.Altset, error)
	USBMixer(card int) ([]byte, error)
	// ReadControls is the card's control snapshot, read with alsactl's
	// AllowUnreadable.
	ReadControls(card int) (alsactl.Snapshot, error)
}

// HostBox is DSDBox over the box's trees.
type HostBox struct {
	Sysfs    alsa.SysfsReader
	Proc     alsa.Reader
	Controls alsactl.Reader
}

func (h HostBox) UnitModel(card int) (alsa.UnitModel, error) { return h.Sysfs.UnitModel(card) }

func (h HostBox) CardUnit(card int) (alsa.USBIdentity, bool) {
	id, ok := h.Sysfs.Card(card)
	if !ok || id.Kind != alsa.IdentityUSB || id.USB == nil {
		return alsa.USBIdentity{}, false
	}
	return *id.USB, true
}

func (h HostBox) PlaybackAltsets(card, device int) ([]alsa.Altset, error) {
	return h.Proc.PlaybackAltsets(card, device)
}

func (h HostBox) USBMixer(card int) ([]byte, error) { return h.Proc.USBMixer(card) }

func (h HostBox) ReadControls(card int) (alsactl.Snapshot, error) {
	r := h.Controls
	r.AllowUnreadable = true
	return r.Read(card)
}

// dsdSet is one effective set as the backend publishes and admits by:
// immutable once stored. computed is false while no set could be computed,
// and why says why; every rate is then refused (ReasonDACUnread). Its read
// side is published beside it (dsdPublished), never in it.
type dsdSet struct {
	gen      uint64
	set      policy.Set
	computed bool
	why      string
	// unit is where the set was computed: the bound card and endpoint, the
	// unit's enumeration, and its model's text for publication.
	card, device, subdevice int
	enumeration             string
	model                   string
	// profile is the profile that matched the unit, nil for an unknown DAC:
	// the gain check at an open reads its exemptions.
	profile *dacprofile.Profile
	// token is the token of the unit the set was computed for, minted once
	// with the reading it was made from (readBox), "" for no set: its read side
	// publishes it (dsdDAC.dacToken), and a choice's write compares it.
	token DACToken
}

// dsdPublished is what GET /v1/outputs reads of the player's DSD (B728 B8):
// the set published and its read side, swapped as one pair, so a reader never
// sees one set's tuples beside a view made for another. The set's pointer
// moves only with what plays (dsdSet.same), since every occurrence admitted
// under it is compared with the set published by that pointer (the gapless
// join, a converted join window's successor), and only a reconciliation
// repoints one; the view moves with every refresh that says another thing of
// the DAC, the pair then holding the set as it was (round 2: a view-only
// change stored a new set and stranded each occurrence admitted under the
// old one). seq is its publication (B728 B9 PR 3): one more than the pair's
// before it, New's first being 1, so within one boot a larger one was
// published later, whatever its set's generation or the choice's revision
// says (PlayerPolicy.Publication).
type dsdPublished struct {
	set  *dsdSet
	view DSDView
	seq  uint64
}

// rateWords are the rates' names in a log line.
var rateWords = map[int]string{dsdstate.DSD64: "DSD64", dsdstate.DSD128: "DSD128", dsdstate.DSD256: "DSD256"}

// planOutcome is what a rate's plan plays, for a log line: native, dop,
// converted (to PCM by the player, B728 B11) or the word of its refusal.
func planOutcome(p policy.Plan) string {
	switch p.Outcome {
	case policy.OutcomeNative, policy.OutcomeDoP, policy.OutcomeConverted:
		return string(p.Outcome)
	}
	return string(p.Reason)
}

// plays reports whether a plan plays its rate: native, DoP or converted.
func plays(p policy.Plan) bool {
	return p.Outcome == policy.OutcomeNative || p.Outcome == policy.OutcomeDoP || p.Outcome == policy.OutcomeConverted
}

// tuples are the set's native and DoP plans, by rate: what it publishes and
// what selection admits.
func (d *dsdSet) tuples() []engine.NativePlan {
	if !d.computed {
		return nil
	}
	var out []engine.NativePlan
	for _, r := range d.set.All() {
		if r.Plan.Outcome == policy.OutcomeNative || r.Plan.Outcome == policy.OutcomeDoP {
			out = append(out, enginePlan(r.Plan))
		}
	}
	return out
}

// converted are the set's rates converted to PCM (B728 B11), each with its
// plan and packing: what codecs and OpenHome's ProtocolInfo read beside the
// tuples, and what GET /v1/outputs publishes as dsdPlayback.converted (B8;
// the design's section 7.1).
func (d *dsdSet) converted() []ConvertedRate {
	if !d.computed {
		return nil
	}
	var out []ConvertedRate
	for _, r := range d.set.All() {
		if r.Plan.Outcome == policy.OutcomeConverted {
			out = append(out, ConvertedRate{BitRate: r.Plan.BitRate, Plan: convPlanOf(r.Plan.Target), Packing: r.Plan.Target.Packing})
		}
	}
	return out
}

// reason is the set's aggregate refusal as GET /v1/outputs publishes it
// (B7 within today's wire shape): "" while any rate plays, a converted one
// included since the player converts (B728 B11), and otherwise the word of
// the lowest rate's refusal.
func (d *dsdSet) reason() string {
	if !d.computed {
		return string(ReasonDACUnread)
	}
	all := d.set.All()
	for _, r := range all {
		if plays(r.Plan) {
			return ""
		}
	}
	if len(all) == 0 {
		return string(ReasonDACUnread)
	}
	return planOutcome(all[0].Plan)
}

// bcd is the firmware the set was computed for, "" for none.
func (d *dsdSet) bcd() string {
	if !d.computed {
		return ""
	}
	return d.set.BCDDevice
}

// same reports whether e publishes and admits what d does: both computed or
// neither, with the same reason; the same unit, endpoint and identity; and at
// every rate the same plan (policy.Plan.Same) or the same refusal, and the
// same candidate or none (policy.Plan.Candidate, what the DSD check may play
// there, B728 B12 PR 3 round 3). The read side is no part of it: a change of
// evidence, first use, the choice's revision or a warning alone moves neither
// the set nor its generation, and refreshDSD publishes it beside the set as it
// was (B728 B8).
func (d *dsdSet) same(e *dsdSet) bool {
	if d.computed != e.computed {
		return false
	}
	if !d.computed {
		return d.why == e.why
	}
	if d.card != e.card || d.device != e.device || d.subdevice != e.subdevice || d.model != e.model || !d.set.Identity().Same(e.set.Identity()) {
		return false
	}
	a, b := d.set.All(), e.set.All()
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		p, q := a[i].Plan, b[i].Plan
		if p.Outcome != q.Outcome || p.BitRate != q.BitRate || p.Reason != q.Reason {
			return false
		}
		if (p.Outcome == policy.OutcomeNative || p.Outcome == policy.OutcomeDoP || p.Outcome == policy.OutcomeConverted) && !p.Same(q) {
			return false
		}
		if (p.Candidate == nil) != (q.Candidate == nil) || p.Candidate != nil && !p.Candidate.Same(*q.Candidate) {
			return false
		}
	}
	return true
}

// policyID names a plan for the engine and the wire, an opaque word: its
// transport, format, rate and timing, so two occurrences share a sink only
// under one plan.
func policyID(p policy.Plan) string {
	return fmt.Sprintf("%s/%s/%d/%s/%d/%d", p.Outcome, p.Tuple.Format, p.BitRate, p.Tuple.Pause, p.Tuple.Tail.Milliseconds(), p.Tuple.Prefill.Milliseconds())
}

// enginePlan is a native or DoP plan as the engine and the sink take it:
// DoP's tuple names its transport, a native one names none; no edge, since a
// transition needs no approval in production.
func enginePlan(p policy.Plan) engine.NativePlan {
	transport := ""
	if p.Outcome == policy.OutcomeDoP {
		transport = TransportDoP
	}
	return engine.NativePlan{Tuple: engine.NativeTuple{Transport: transport, Format: string(p.Tuple.Format), BitRate: p.BitRate},
		PolicyID: policyID(p), Pause: p.Tuple.Pause, Tail: p.Tuple.Tail, Prefill: p.Tuple.Prefill}
}

// selectFor is d's plan for DSD content of f: the native or DoP plan at its
// rate; a converted rate's plan (B728 B11), with no native plan, which the
// open converts to the target's PCM; or the rate's refusal by the word the
// set names. A set that could not be computed refuses every rate
// (ReasonDACUnread).
func (d *dsdSet) selectFor(f format.NativeDSD) (engine.NativePlan, policy.Plan, error) {
	if !nativeLogicalRate(f.BitRateHz) {
		return engine.NativePlan{}, policy.Plan{}, &engine.Unplayable{Reason: ReasonRate, Detail: "DSD64, DSD128 and DSD256 only: no native, DoP or converted transport here carries this DSD rate"}
	}
	if f.Channels != 2 {
		return engine.NativePlan{}, policy.Plan{}, &engine.Unplayable{Reason: engine.ReasonRefusedContent, Detail: "the player plays stereo DSD alone"}
	}
	if !d.computed {
		return engine.NativePlan{}, policy.Plan{}, &engine.Unplayable{Reason: ReasonDACUnread, Detail: "no effective DSD set: " + d.why}
	}
	p := d.set.At(f.BitRateHz).Plan
	switch p.Outcome {
	case policy.OutcomeNative, policy.OutcomeDoP:
		return enginePlan(p), p, nil
	case policy.OutcomeConverted:
		return engine.NativePlan{}, p, nil
	}
	return engine.NativePlan{}, p, &engine.Unplayable{Reason: p.Reason, Detail: p.Detail}
}

// publishedRung is pp, a native or DoP plan of cur's, with the rung and date
// that pub, the pair published, holds for its tuple, where pub is cur's own
// pair (backlog B778): a refresh that moves only evidence keeps cur's pointer
// and publishes the new rung in the pair's view alone (publishLocked), so the
// plan cur holds can carry the rung from before it. The tuple's place is its
// rate's among cur's native and DoP plans, the order tuples and viewOf list
// them in. A converted or refused plan, a set not computed and another set's
// pair leave pp as it is.
//
// A publication stores its set and then its pair, holding b.dsdMu and b.mu,
// and an admission loads the two without b.mu. readmitDSDLocked holds s.mu
// alone, so both stores can fall between its two loads: it loads the pair
// first, which is then never newer than the set it loads after. Where the two
// differ, the set is the newer one, and its plan keeps its own rung, which is
// its first pair's, since one reading makes both. Loaded the other way round,
// an older set could meet a newer set's pair at an open's end, the occurrence
// keeping the rung from before the step with nothing to admit it again.
// admitDSD loads its set first and the pair at this call, after passing
// through b.dsdMu (dsdStale, or its refresh), which a publication holds over
// both stores: its pair is never older than its set, and where the pair is
// newer the plan keeps its set's own rung, and the open's end admits the
// occurrence again under the set published then.
func publishedRung(pub *dsdPublished, cur *dsdSet, pp policy.Plan) policy.Plan {
	if pub == nil || pub.set != cur || !cur.computed || pp.Outcome != policy.OutcomeNative && pp.Outcome != policy.OutcomeDoP {
		return pp
	}
	i := 0
	for _, r := range cur.set.All() {
		if r.Plan.Outcome != policy.OutcomeNative && r.Plan.Outcome != policy.OutcomeDoP {
			continue
		}
		if r.Plan.BitRate == pp.BitRate {
			if i < len(pub.view.Evidence) {
				e := pub.view.Evidence[i]
				pp.Evidence, pp.EvidenceOn = policy.Rung(e.Rung), e.On
			}
			return pp
		}
		i++
	}
	return pp
}

// dsdLog is where the policy says what it does.
func (b *Backend) dsdLog() interface {
	Info(msg string, args ...any)
	Warn(msg string, args ...any)
} {
	if p := b.cfg.DSD; p != nil && p.Log != nil {
		return p.Log
	}
	return b.log
}

// dsdNow is the policy's clock.
func (b *Backend) dsdNow() time.Time {
	if p := b.cfg.DSD; p != nil && p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// dsdState is the player's DSD state as the policy reads it: a state that
// did not open refuses every rate (dsdstate.Refusing).
func (b *Backend) dsdState() dsdstate.State {
	if p := b.cfg.DSD; p != nil && p.Store != nil {
		return p.Store.State()
	}
	return dsdstate.Refusing(b.dsdNow())
}

// noSet is a set that could not be computed, for why, and its read side
// from the state st (noView).
func noSet(why string, st dsdstate.State) (*dsdSet, DSDView) { return &dsdSet{why: why}, noView(st) }

// canonicalBCD is a firmware as the state keys it, four lowercase
// hexadecimal digits, or "" for one that does not read.
func canonicalBCD(s string) string {
	if v, err := usbid.ParseHex16(s); err == nil {
		return usbid.Hex16(v)
	}
	return ""
}

// unitText is a USB string of the unit u as the set publishes it
// (PROTOCOL.md's dsdPlayback.model): every occurrence of u's own port path, in
// each of its spellings (PortForms), and of its serial replaced with
// [redacted], as the dac element's labels have them taken out. The unit's
// own, from the reading, whatever the binding names: a binding by model or by
// port names neither, and a product string may carry the serial (B7 round 2)
// or the port alone (B8 round 2).
func unitText(s string, u alsa.USBIdentity) string {
	for _, p := range PortForms(u.Port) {
		s = strings.ReplaceAll(s, p, "[redacted]")
	}
	return u.Serial.Redact(s)
}

// PortForms are the spellings of the port path p that a USB string or a
// label may hold, the longest first: p as given, which sysfs gives with the
// unit's configuration and interface after the port (usb2-1:1.0), its
// canonical form, and the port alone, as a port binding names it
// (usbid.Port.Place); a path the port grammar does not read, p alone, and
// none for "". B728 B8 round 2: a product string holding the port alone kept
// it in the model, and the dacKey was a hash of it.
func PortForms(p string) []string {
	if p == "" {
		return nil
	}
	forms := []string{p}
	if port, err := usbid.ParsePort(p); err == nil {
		for _, f := range []string{port.String(), port.Place().String()} {
			if f != "" && !slices.Contains(forms, f) {
				forms = append(forms, f)
			}
		}
	}
	slices.SortStableFunc(forms, func(a, b string) int { return len(b) - len(a) })
	return forms
}

// readMixer is what the DoP gain check reads of card, whose unit m is: its
// descriptors and configuration, the kernel's table of its controls, and the
// card's controls, each marked read only when it was.
func readMixer(box DSDBox, card int, m alsa.UnitModel) policy.Mixer {
	mx := policy.Mixer{Descriptors: m.Descriptors, Config: m.Config}
	if snap, err := box.ReadControls(card); err == nil {
		mx.Controls, mx.ControlsRead = snap, true
	}
	if b, err := box.USBMixer(card); err == nil {
		if units, err := policy.ParseUSBMixer(b); err == nil {
			mx.Units, mx.UnitsRead = units, true
		}
	}
	return mx
}

// probeUnit is what the probe's answers for key's model of stamp's maker at
// bd hold for.
func (b *Backend) probeUnit(key dacprofile.Key, stamp dsdstate.Stamp, bcd string, bd BoundDAC) alsapcm.ProbeUnit {
	return alsapcm.ProbeUnit{Model: key.Canonical(), Stamp: string(stamp), Firmware: canonicalBCD(bcd), Kernel: b.cfg.DSD.Kernel, Enumeration: bd.Enumeration}
}

// readDSD computes the effective set from what it reads now (the design's
// section 3.1), and its read side: the state, once, which the set and its
// read side are both made from, then the box (readBox), the set held to what
// a landed choice's state plays alike while there is one (setOver). What does
// not read leaves no set, and DSD refused (ReasonDACUnread), its read side the
// state's warnings of the bridge's all the same (noView).
func (b *Backend) readDSD() (*dsdSet, DSDView) {
	st := b.dsdState()
	r, why := b.readBox()
	if r == nil {
		return noSet(why, st)
	}
	return b.setOver(r, st)
}

// dsdReading is what one reading of the box establishes of the bound DAC
// (readBox): the effective policy's inputs but the state, and what a set
// made from them is computed for, the unit's model's key, its maker's stamp
// and its token among them. A refresh makes its set from it and the state; a
// choice's write checks its choice against it, on the state its write is made
// from (B728 B9), and publishes it.
type dsdReading struct {
	m     alsa.UnitModel
	key   dacprofile.Key
	stamp dsdstate.Stamp
	token DACToken
	in    policy.Inputs
	tmpl  dsdSet
}

// readBox reads the bound DAC from a fresh reading of the box: its unit's
// model read from sysfs while it is still the unit that reading resolved, and
// the stamp of its manufacturer string as that read returned it
// (dsdstate.StampOf: a string that did not read leaves no reading), its PCM
// device's playback altsets, the DoP gain check's mixer, the probe's
// answers, the profiles and the kernel; then the unit read again, so a card
// renumbered while its files were read is never taken. The reading's token
// (dacToken: its key, its stamp and its firmware as read) is minted once, here,
// and every set made from the reading carries it. It answers why not where
// nothing could be read.
func (b *Backend) readBox() (*dsdReading, string) {
	p := b.cfg.DSD
	if p.Bound == nil || p.Box == nil {
		return nil, "the player has no reading of the box"
	}
	bd, ok := p.Bound()
	if !ok {
		return nil, "the box's reading of the bound DAC is stale, or the binding names no unit now"
	}
	same := func(u alsa.USBIdentity) bool {
		return binding.SameUnit(u, bd.Identity) && u.DevNum > 0 && u.DevNum == bd.Identity.DevNum
	}
	m, err := p.Box.UnitModel(bd.Card)
	if err != nil {
		return nil, "the bound DAC's identity did not read: " + err.Error()
	}
	if !same(m.USB) {
		return nil, "the bound card is no longer the unit the box's reading resolved"
	}
	key, err := dsdstate.KeyOf(m.USB, m.Product)
	if err != nil {
		return nil, "the bound DAC's model does not key: " + err.Error()
	}
	alts, err := p.Box.PlaybackAltsets(bd.Card, bd.Device)
	if err != nil {
		return nil, "the bound PCM device's stream did not read: " + err.Error()
	}
	mixer := readMixer(p.Box, bd.Card, m)
	if u, ok := p.Box.CardUnit(bd.Card); !ok || !same(u) {
		return nil, "the bound card changed while it was read"
	}
	unit := dacprofile.Unit{Key: key, BCDDevice: m.BCDDevice}
	stamp := dsdstate.StampOf(m.Manufacturer)
	token := b.dacToken(policy.Identity{Key: key, Stamp: stamp, BCDDevice: m.BCDDevice})
	var answers []alsapcm.ProbeResult
	if p.Probes != nil {
		pu := b.probeUnit(key, stamp, m.BCDDevice, bd)
		for _, c := range alsapcm.ProbeCandidates() {
			answers = append(answers, p.Probes.Answer(pu, c))
		}
	}
	r := &dsdReading{m: m, key: key, stamp: stamp, token: token, in: policy.Inputs{Unit: unit, Stamp: stamp, Profiles: p.Profiles, Kernel: p.Kernel, Altsets: alts, Probe: answers, Mixer: mixer},
		tmpl: dsdSet{computed: true, card: bd.Card, device: bd.Device, subdevice: bd.Subdevice, enumeration: bd.Enumeration,
			model: unitText(strings.TrimSpace(strings.TrimSpace(m.Manufacturer)+" "+strings.TrimSpace(m.Product)), m.USB), token: token}}
	if p.Profiles != nil {
		if prof, ok := p.Profiles.Match(unit); ok {
			r.tmpl.profile = &prof
		}
	}
	return r, ""
}

// inputs are the effective policy's inputs of r over st.
func (r *dsdReading) inputs(st dsdstate.State) policy.Inputs { return r.in.WithState(st) }

// setFor is the set r makes with st, and its read side.
func (r *dsdReading) setFor(st dsdstate.State) (*dsdSet, DSDView) {
	d := r.tmpl
	d.set = policy.Effective(r.inputs(st))
	return &d, viewOf(&d, st, r.m.USB)
}

// setOver is the set the backend publishes from r over st, and its read side:
// r's set, held, while a choice's write that landed is not known to be durable
// (landedChoice), to what the state it left in the file plays alike
// (policy.Intersect, the rest refused as dsd_choice_uncertain), so what plays
// until the next start plays under either state that start may read (B728
// B9). Every reading holds it so, the supervisor's idle refresh among them, so
// the state as it was before the write is never published again in this run.
func (b *Backend) setOver(r *dsdReading, st dsdstate.State) (*dsdSet, DSDView) {
	d, v := r.setFor(st)
	if l := b.landedChoice.Load(); l != nil {
		ld, _ := r.setFor(*l)
		d.set = policy.Intersect(d.set, ld.set)
		v = viewOf(d, st, r.m.USB)
	}
	return d, v
}

// RefreshDSD is the supervisor's refresh (the design's section 3.5): it
// reads the policy again, and publishes and reconciles a change as every
// refresh does, when force says an input changed (a snapshot of the
// watcher's, a write of the state, a probe's answers), and otherwise once
// dsdIdle has passed since the last reading, so a control's change, which no
// event announces, reaches the published set. A backend with no policy
// configured does nothing. It runs on the caller's goroutine, and waits for
// the refreshes' lock: the supervisor asks it through RequestRefreshDSD.
func (b *Backend) RefreshDSD(force bool) {
	if b.cfg.DSD == nil {
		return
	}
	if !force {
		b.dsdMu.Lock()
		due := b.dsdNow().Sub(b.dsdRead) >= dsdIdle
		b.dsdMu.Unlock()
		if !due {
			return
		}
	}
	b.refreshDSD("the supervisor refresh")
}

// logDSDSet says what the set published plays at each rate, one Info line a
// generation: native, dop, converted, or the word of the rate's refusal,
// which GET /v1/outputs publishes as dsdPlayback.refused (B728 B8).
func (b *Backend) logDSDSet(d *dsdSet) {
	attrs := []any{"generation", d.gen}
	if !d.computed {
		b.dsdLog().Info("player: the effective DSD set is none: DSD is refused at every rate", append(attrs, "reason", string(ReasonDACUnread), "why", d.why)...)
		return
	}
	for _, r := range d.set.All() {
		attrs = append(attrs, rateWords[r.Plan.BitRate], planOutcome(r.Plan))
	}
	if d.set.Known {
		attrs = append(attrs, "profile", d.set.Profile)
	}
	attrs = append(attrs, "mode", d.set.Mode)
	b.dsdLog().Info("player: the effective DSD set changed", attrs...)
}

// admitDSD is a DSD occurrence's admission under the effective policy: the
// set published now, read afresh first for a session's first occurrence (the
// design's section 3.5: every session reads it) and whenever the set was
// read longer ago than a session's monitor reads it (dsdStale), its plan at
// the content's rate or its refusal. The occurrence keeps the set and the
// plan it was admitted under, which the check after open, its activation and
// reconciliation compare with. A converted rate answers no native plan: the
// occurrence converts (occ.converts, B728 B11). A session whose DSD was
// stopped, before the admission or while it read the policy, refuses it for
// the cause recorded (revokeDSDLocked, backlog B853), before anything the
// policy answers: a refresh whose reconciliation stopped the session while
// the admission read the set refuses it for that, never for what the set it
// published says of the rate (round 2).
// The plan it keeps carries the rung published beside that set as it is
// admitted (publishedRung, backlog B778), the pair loaded after the set.
func (b *Backend) admitDSD(o *occ, f format.NativeDSD) (engine.NativePlan, error) {
	// Mark before a refresh: refreshDSD contains failures while holding
	// dsdMu, so it must never wait for this admission to finish.
	if s := o.owner; s != nil {
		s.mu.Lock()
		if s.nativeRevoked {
			defer s.mu.Unlock()
			return engine.NativePlan{}, s.dsdRevokedLocked()
		}
		o.admitting = true
		s.mu.Unlock()
		defer func() {
			s.mu.Lock()
			o.admitting = false
			s.mu.Unlock()
		}()
	}
	b.admitting(o.id)
	cur := b.dsd.Load()
	var (
		plan engine.NativePlan
		pp   policy.Plan
		err  error
	)
	if o.leading || b.dsdStale() {
		var read error
		if cur, read = b.refreshDSD("an admission"); read != nil {
			err = &engine.Unplayable{Reason: ReasonDACUnread, Detail: read.Error()}
		}
	}
	if err == nil {
		plan, pp, err = cur.selectFor(f)
	}
	if s := o.owner; s != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.nativeRevoked {
			return engine.NativePlan{}, s.dsdRevokedLocked()
		}
	}
	if err != nil {
		return engine.NativePlan{}, err
	}
	pp = publishedRung(b.dsdPub.Load(), cur, pp)
	o.admitted, o.policyPlan = cur, pp
	return plan, nil
}

// dsdStale reports whether the set published was read longer ago than a
// session's monitor reads it (dsdTick), or never: a session that played PCM
// alone until now has no monitor, so its first DSD occurrence reads the
// policy afresh rather than take a set the supervisor's last refresh left.
func (b *Backend) dsdStale() bool {
	b.dsdMu.Lock()
	defer b.dsdMu.Unlock()
	return b.dsdRead.IsZero() || b.dsdNow().Sub(b.dsdRead) >= dsdTick
}

// refuseRevokedLocked refuses o, whose open is ending, for the cause its
// session recorded where its DSD stopped (revokeDSDLocked, backlog B853) when
// it was admitted as DSD, a plan or a conversion, and nothing has refused it
// yet: the condition admitDSD's first check refuses by. Each open asks it
// before the readmission (readmitDSDLocked) and the converter
// (makeConverterLocked), whose refusals are a policy's, so a set a refresh
// published while the open ran never refuses in the cause's place, and asks
// it whatever the set, the set unchanged included, where the readmission
// takes the rung published beside that set alone (publishedRung) and
// returns at once (round 2: a session's first occurrence was not asked, and a
// successor was asked after its readmission). A refusal the open made, the
// content's or the admission's own, stands. s.mu is held.
func (s *session) refuseRevokedLocked(o *occ) {
	if s.nativeRevoked && o.refused == nil && (o.plan != nil || o.converts()) {
		o.refused = s.dsdRevokedLocked()
	}
}

// readmitDSDLocked admits o again under the set published now, when it was
// admitted under an older one and its open has not finished: a successor's
// (openSuccessor, before its Prepared is reported, so nothing the engine
// holds changes) and a session's first occurrence's (start, before anything
// is located or opened; round 2). No reconciliation reaches an occurrence
// still opening, so the step that ends its open admits it again, under s.mu,
// and closes its done in that step: a refresh published before it is the one
// it is admitted under, and one published after it judges it. Its open read
// the first DSD chunk and kept its source, whatever it was admitted as, so
// it is admitted again as native, DoP or converted alike: a converted one's
// converter is made after this, in the same step (makeConverterLocked), for
// the plan it is admitted under now (B728 B11). One still under the set
// published keeps its plan, which takes the rung published beside that set
// now (publishedRung, backlog B778), the pair loaded before the set. s.mu is
// held.
func (s *session) readmitDSDLocked(o *occ) {
	pub := s.b.dsdPub.Load()
	cur := s.b.dsd.Load()
	if o.admitted == nil || o.refused != nil {
		return
	}
	if o.admitted == cur {
		o.policyPlan = publishedRung(pub, cur, o.policyPlan)
		return
	}
	plan, pp, err := cur.selectFor(o.nativeFormat)
	if err != nil {
		var u *engine.Unplayable
		if errors.As(err, &u) {
			o.refused = u
		} else {
			o.refused = &engine.Unplayable{Reason: ReasonDSD, Detail: err.Error()}
		}
		return
	}
	pp = publishedRung(pub, cur, pp)
	o.admitted, o.policyPlan = cur, pp
	if pp.Outcome == policy.OutcomeConverted {
		o.plan = nil
		return
	}
	p := plan
	o.plan = &p
	o.transport = nativeTransport(p)
	if o.transport == (alsapcm.Transport{}) {
		o.refused = &engine.Unplayable{Reason: ReasonTransport, Detail: "the plan names no transport the sink opens"}
	}
}

// startDSDMonitor starts, once, the session's monitor of the effective
// policy, the 100 ms tick of the design's sections 3.4 and 3.5, once it holds
// a DSD occurrence: each tick reads the policy again (refreshDSD), the DoP
// gain check among it, which publishes and reconciles a change. It runs
// until the session holds nothing, a retiring tail included, never on the
// audio path, and a session that plays PCM alone has none.
func (s *session) startDSDMonitor() {
	s.mu.Lock()
	if s.dsdMonitor || s.b.cfg.DSD == nil {
		s.mu.Unlock()
		return
	}
	s.dsdMonitor = true
	s.mu.Unlock()
	ticks, stop := s.b.dsdTicks()
	s.b.spawn(func() {
		defer s.b.monitorEnded(s.id)
		defer stop()
		defer func() {
			if r := recover(); r != nil {
				s.b.logPanic("the DSD policy's monitor", r)
				s.faulted("the DSD policy's monitor")
			}
		}()
		for {
			select {
			case <-s.down:
				return
			case <-ticks:
				_, _ = s.b.refreshDSD("a session's monitor")
			}
		}
	})
}

// dsdTicks is a monitor's tick of the policy: DSDPolicy.Tick's, or every
// dsdTick.
func (b *Backend) dsdTicks() (<-chan time.Time, func()) {
	if tick := b.cfg.DSD.Tick; tick != nil {
		return tick()
	}
	t := time.NewTicker(dsdTick)
	return t.C, t.Stop
}

// reconcileDSD contains each session independently, so one failure cannot
// prevent the remaining sessions from receiving the published verdict. The
// DSD check is judged after them (reconcileCheck, B728 B12).
func (b *Backend) reconcileDSD(next *dsdSet) {
	b.mu.Lock()
	ss := make([]*session, 0, len(b.sessions))
	for _, s := range b.sessions {
		ss = append(ss, s)
	}
	check := b.checking
	b.mu.Unlock()
	for _, s := range ss {
		if step := s.reconcileDSD(next); step != "" {
			s.stopDSD("the effective DSD set's reconciliation ("+step+")", false)
		}
	}
	if check != nil {
		b.reconcileCheck(check, next)
	}
	b.dsdJudged = next
}

// playedOutLocked reports whether o sounds no more: its sink drained or
// closed, or its every frame played with its end in its sink. s.mu is held.
func (o *occ) playedOutLocked() bool {
	out := o.out
	return out != nil && (out.drained || out.closed || o.eof && out.position().Played >= o.start+o.written)
}

// occurrenceFactsLocked is what policy.Reconcile reads of o, each apart (the
// design's section 3.5): its plan; its own frames handed to its sink,
// written to the kernel and played, counted from its first frame there; its
// being heard; its output retiring (a released session's tail playing out);
// and the identity its sink last opened, or, with no sink, the identity a node
// passed for it (checkedLocked, B782). s.mu is held.
func (s *session) occurrenceFactsLocked(o *occ) policy.Occurrence {
	f := policy.Occurrence{Plan: o.policyPlan, Audible: o.crossed}
	if out := o.out; out != nil {
		f.Submitted = o.written
		pos := out.position()
		f.Written = min(max(pos.Written-o.start, 0), o.written)
		f.Played = min(max(pos.Played-o.start, 0), o.written)
		f.Retiring = s.releasing && !out.closed
		f.Opened = out.openedIdentity()
	} else {
		f.Opened = s.checkedLocked(o)
	}
	return f
}

// checkedLocked is the identity a node passed for o while o has no output of
// its own: an output registered for it and not closed, still opening or on
// its way to the producer, else the copy kept as one was detached (detach);
// nil where no check passed. An admission names none. s.mu is held.
func (s *session) checkedLocked(o *occ) *policy.Identity {
	for _, out := range slices.Backward(s.outs) {
		if out.occurrence == o.id && !out.closed {
			return out.openedIdentity()
		}
	}
	if c := o.checked; c != nil {
		id := *c
		return &id
	}
	return nil
}

type dsdJudgement struct {
	keep, stale bool
	revoke      string
}

func (s *session) judgeDSDLocked(o *occ, next *dsdSet, replans bool) dsdJudgement {
	if !o.opened() || o.admitted == nil || o.dropped || o.admitted == next || o.playedOutLocked() {
		return dsdJudgement{}
	}
	return s.verdictLocked(o, next, replans)
}

// settleCheckedLocked judges o as out, the output a node passed for it, is
// handed to the producer, where o's admission names another identity than
// that node's: a judgment that kept it while no check was registered (B782).
// It is reconciliation's own decision (verdictLocked), o marked stale where
// it is handed off again; the caller delivers the hand-off or the revocation
// with no lock held. s.mu is held.
func (s *session) settleCheckedLocked(o *occ, out *output) (j dsdJudgement, re engine.ReplanEvents) {
	id, a := out.openedIdentity(), o.admitted
	if id == nil || a == nil || !a.computed || o.stale || o.dropped || id.Same(a.set.Identity()) {
		return dsdJudgement{}, nil
	}
	re, replans := s.ev.(engine.ReplanEvents)
	if j = s.verdictLocked(o, a, replans); j.stale {
		o.stale = true
	}
	return j, re
}

// verdictLocked is reconciliation's decision for o under next (the design's
// section 3.5): kept, handed off again (stale), or its session's DSD revoked.
// s.mu is held.
func (s *session) verdictLocked(o *occ, next *dsdSet, replans bool) dsdJudgement {
	v := policy.Reconcile(next.set, s.occurrenceFactsLocked(o))
	switch v.Action {
	case policy.Keep:
		return dsdJudgement{keep: true}
	case policy.Replan:
		switch {
		case o.leading || s.releasing:
			return dsdJudgement{revoke: fmt.Sprintf("occurrence %d's DSD plan left the effective set before any of it played", o.id)}
		case !replans:
			return dsdJudgement{stale: true, revoke: "an occurrence's DSD plan left the effective set, and the engine hands nothing off again"}
		}
		return dsdJudgement{stale: true}
	}
	return dsdJudgement{revoke: fmt.Sprintf("occurrence %d's DSD plan left the effective set, or its DAC changed, while it played", o.id)}
}

// reconcileDSD contains a session's judgement, hand-offs and revocation.
// The backend stops a failed session immediately and continues with others.
func (s *session) reconcileDSD(next *dsdSet) (failed string) {
	step := dsdStepJudge
	defer func() {
		if r := recover(); r != nil {
			s.b.logPanic("the effective DSD set's reconciliation ("+step+")", r)
			failed = step
		}
		wake(s.wakeP)
		wake(s.wakeR)
	}()
	revoke, replan, re := s.judgeDSDStep(next)
	step = dsdStepReplan
	for _, o := range replan {
		re.Replan(s.id, o.id, "its DSD plan left the effective set")
	}
	if len(revoke) > 0 {
		step = dsdStepRevoke
		s.b.dsdLog().Warn("player: the effective DSD set no longer plays what this session holds: its DSD stops", "session", uint64(s.id), "generation", next.gen, "why", revoke[0])
		s.b.Revoke(engine.RevokeInput{Session: s.id, Reason: revoke[0]})
	}
	return ""
}

// judgeDSDStep is a reconciliation's one step under s's lock (reconcileDSD):
// each DSD occurrence judged against next, a revocation's fault recorded and
// an activating sink fenced, each re-plan held back (stale), judged closed. It
// answers the reasons to revoke the session's DSD, the occurrences to hand off
// again, and the engine's
// re-plan events. The lock is held through a lockHold, so a panic in the step
// (a sink's read or its revocation) lets it go.
func (s *session) judgeDSDStep(next *dsdSet) (revoke []string, replan []*occ, re engine.ReplanEvents) {
	l := s.hold()
	defer l.release()
	l.lock()
	re, replans := s.ev.(engine.ReplanEvents)
	js := make([]dsdJudgement, len(s.chain))
	noReplan := ""
	for i, o := range s.chain {
		j := s.judgeDSDLocked(o, next, replans)
		js[i] = j
		switch {
		case j.revoke == "":
		case j.stale:
			noReplan = j.revoke
		default:
			revoke = append(revoke, j.revoke)
		}
	}
	if noReplan != "" {
		revoke = append(revoke, noReplan)
	}
	// Record the fault before fencing: take-back can finish before Revoke.
	activating := func(o *occ, j dsdJudgement) bool {
		return (j.stale || j.revoke != "") && !s.releasing && o.claimed && o.out != nil
	}
	for i, o := range s.chain {
		if j := js[i]; j.revoke != "" && activating(o, j) && s.fault == nil {
			s.fault = &engine.Fault{Reason: "native_revoked", Detail: revoke[0]}
		}
	}
	for i, o := range s.chain {
		j := js[i]
		if j.keep {
			o.admitted = next
			continue
		}
		if j.stale {
			o.stale = true
		}
		if activating(o, j) && o.out.native != nil {
			o.out.native.Revoke()
			o.out.drained = true
			s.endUndecidedLocked(o.out) // a Play waiting on its decision goes on (B1233)
		}
		if j.stale && j.revoke == "" {
			replan = append(replan, o)
		}
	}
	close(s.judged)
	s.judged = make(chan struct{})
	l.unlock()
	return revoke, replan, re
}

var errReplanned = errors.New("player backend: the occurrence is being handed off again")

// errUnjudged is an activation refused by a set published since its read of
// the policy that no reconciliation has judged the occurrence by yet, while
// that set plays the rate (awaitsReplanLocked; B782): the producer lets the
// adopted output go unwritten and waits for the hand-off (awaitReplan). Its
// words are the activation's refusal, which that wait's bound answers.
var errUnjudged = errors.New("the effective DSD set no longer plays this occurrence's plan")

// awaitsReplanLocked reports whether o, a non-leading successor claimed for
// its activation with none of its frames written, refused by cur under
// verdict v, is one cur's reconciliation will hand off again: cur computed
// and playing o's rate, v a re-plan of o's facts, and an engine that takes
// a re-plan (B782). s.mu is held.
func (s *session) awaitsReplanLocked(o *occ, cur *dsdSet, v policy.Verdict) bool {
	_, replans := s.ev.(engine.ReplanEvents)
	return replans && v.Action == policy.Replan && cur.computed && plays(cur.set.At(o.policyPlan.BitRate).Plan) &&
		o.claimed && !o.leading && o.written == 0
}

// checkDSDActivation is a native, DoP or converted occurrence's check as its
// sink is about to write to the DAC (the design's section 3.5: every
// activation reads the policy): the policy read afresh, which reconciles a
// change, then the occurrence, its set and its plan read here alone, judged
// against the set published now, under the session's lock,
// by reconciliation's own predicate (policy.Reconcile): under that set, or
// kept by it, when it counts under it from now on, as reconciliation would
// have it. A refresh beside the activation can publish a set between the read
// and the check and reconcile the occurrence under it, or not yet, so the set
// the read returned is no test: compared with it, a refresh that kept the plan
// refused the track, and one that took the plan away let the activation write
// to the DAC (round 4). A refresh that publishes after the check judges the
// occurrence as reconciliation judges any. Never a fallback: an occurrence
// the set published now does not keep is refused, never played another way.
// One that set plays its rate under another plan, published and not yet
// reconciled, is refused errUnjudged (B782): its reconciliation hands it off
// again, and the activation marks nothing.
func (s *session) checkDSDActivation(o *occ) error {
	if _, err := s.b.refreshDSD("an activation"); err != nil {
		return err
	}
	s.b.activating()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fault != nil && s.fault.Reason == ReasonFailed {
		return errors.New(s.fault.Detail)
	}
	cur := s.b.dsd.Load()
	switch {
	case (o.stale || o.dropped) && !o.leading:
		return errReplanned
	case o.stale || o.dropped || o.admitted == nil:
	case o.admitted == cur:
		return nil
	default:
		v := policy.Reconcile(cur.set, s.occurrenceFactsLocked(o))
		if v.Action == policy.Keep {
			o.admitted = cur
			return nil
		}
		if s.awaitsReplanLocked(o, cur, v) {
			return errUnjudged
		}
	}
	return errors.New("the effective DSD set no longer plays this occurrence's plan")
}

// checkDSDNode is the check after open of a DSD occurrence's node (the
// design's sections 3.4 and 3.5), at its open and at every reopen after a
// pause's release, admitted is the set the sink's DSD was admitted under:
// the node's unit is the DAC that set was computed for, by its model's key,
// its maker's stamp and its firmware (policy.Identity), never by its port, a
// unit whose strings do not read refused; and for DoP the
// gain check, read afresh at the node's card, passes for the plan's rate. A
// PCM sink a converted occurrence plays in (B728 B11) has no native plan and
// no gain check: its PCM changes no DoP word. It records the identity the
// sink opened.
func (out *output) checkDSDNode(n alsapcm.NodeInfo, admitted *dsdSet) error {
	id, _, err := nodeIdentity(out.s.b.cfg.DSD, n, admitted, out.plan)
	if err != nil {
		return err
	}
	out.setOpenedIdentity(id)
	return nil
}

// nodeIdentity is the check after open of a DSD node under plan (checkDSDNode's
// and the DSD check's, checkNode): the identity its unit reads as, refused
// unless it is admitted's, and for DoP the gain check read afresh, whose
// refusal is the policy's (gain).
func nodeIdentity(p *DSDPolicy, n alsapcm.NodeInfo, admitted *dsdSet, plan *engine.NativePlan) (id policy.Identity, gain bool, err error) {
	if p == nil || p.Box == nil {
		return id, false, errors.New("player backend: the effective DSD policy has no reading of the box")
	}
	m, err := p.Box.UnitModel(n.Card)
	if err != nil {
		return id, false, fmt.Errorf("player backend: the opened node's unit did not read: %w", err)
	}
	key, err := dsdstate.KeyOf(m.USB, m.Product)
	if err != nil {
		return id, false, fmt.Errorf("player backend: the opened node's unit does not key: %w", err)
	}
	id = policy.Identity{Key: key, Stamp: dsdstate.StampOf(m.Manufacturer), BCDDevice: m.BCDDevice}
	if !id.Same(admitted.set.Identity()) {
		return id, false, &alsapcm.Error{Reason: alsapcm.ReasonWrongDevice, Op: "open", Endpoint: alsapcm.Endpoint{Card: n.Card, Device: n.Device},
			Detail: "the node opened is not the DAC the effective DSD set was computed for (its model, its maker or its firmware differs)"}
	}
	if plan != nil && plan.Tuple.Transport == TransportDoP {
		alts, err := p.Box.PlaybackAltsets(n.Card, n.Device)
		if err != nil {
			return id, true, fmt.Errorf("player backend: the opened node's stream did not read for the DoP gain check: %w", err)
		}
		g := policy.CheckGain(readMixer(p.Box, n.Card, m), policy.DoPAltsets(alts, plan.Tuple.BitRate), admitted.profile, m.BCDDevice)
		if !g.Unity {
			return id, true, fmt.Errorf("player backend: DoP refused at the open, %s: %s", g.Reason, g.Detail)
		}
	}
	return id, false, nil
}

// evidenceOf is the state's entry of d for what was observed of transport in
// f at bitRate under bcd, made when there is none.
func evidenceOf(d *dsdstate.DAC, transport, f string, bitRate int, bcd string) *dsdstate.Evidence {
	for i, e := range d.Evidence {
		if e.Transport == transport && e.Format == f && e.BitRate == bitRate && e.BCDDevice == bcd {
			return &d.Evidence[i]
		}
	}
	d.Evidence = append(d.Evidence, dsdstate.Evidence{Transport: transport, Format: f, BitRate: bitRate, BCDDevice: bcd})
	return &d.Evidence[len(d.Evidence)-1]
}

// tupleTransport is a plan's transport as the state names it.
func tupleTransport(p policy.Plan) string {
	if p.Outcome == policy.OutcomeDoP {
		return dsdstate.TransportDoP
	}
	return dsdstate.TransportNative
}

// recordDSD writes into the player's DSD state what playback observed of
// key's model of stamp's maker, on a goroutine of the backend's own, never
// the audio path's, counted among its writes (DSDWrites): mutate changes that
// entry (dsdstate.State.Entry), never another maker's for the key, and
// reports whether it changed anything, and an unchanged state writes nothing.
// Its caller names the key and the stamp of the set or the probe what it
// records was observed under, as they were then, never the set published
// when the write is made. A write the store refuses changes
// nothing and is said, the landed write's fence once (dsdstate's
// ErrLandedNotHeld: an earlier write reached the file and is not known to be
// durable, and no write is made over it until the next start reads it).
func (b *Backend) recordDSD(what string, key dacprofile.Key, stamp dsdstate.Stamp, mutate func(d *dsdstate.DAC, now time.Time) bool) {
	p := b.cfg.DSD
	if p == nil || p.Store == nil {
		return
	}
	b.spawnWrite(what, func() {
		defer func() {
			if r := recover(); r != nil {
				b.logPanic("a write of the player's DSD state", r)
			}
		}()
		now := b.dsdNow()
		err := p.Store.Update(func(st *dsdstate.State) error {
			if !mutate(st.Entry(key, stamp), now) {
				return errUnchanged
			}
			return nil
		})
		switch {
		case err == nil, errors.Is(err, errUnchanged):
		case errors.Is(err, dsdstate.ErrLandedNotHeld):
			b.dsdFenceOnce.Do(func() {
				b.dsdLog().Warn("player: what playback observes of a DAC is not written to the player's DSD state in this run: an earlier write reached its file and is not known to be durable", "what", what)
			})
		default:
			b.dsdLog().Warn("player: what playback observed of a DAC was not written to the player's DSD state", "what", what, "err", err)
		}
	})
}

// errUnchanged is a record that changes nothing: no write.
var errUnchanged = errors.New("unchanged")

// noteDriverAccepted records a real open's driver_accepted (the design's
// section 1.1): the sink's HW_PARAMS committed exactly the format, rate and
// channels plan pp asked under set, as alsapcm's open requires, so the
// kernel's driver took the tuple on this box, under the running kernel; for
// DoP, its carrier alone, recorded in the entry of the model and maker set
// was computed for. Nothing is recorded with no kernel release or no
// firmware, which no rung counts. The caller reads set and pp under the
// session's lock.
func (b *Backend) noteDriverAccepted(set *dsdSet, pp policy.Plan) {
	if set == nil || !set.computed || b.cfg.DSD.Kernel == "" || canonicalBCD(set.set.BCDDevice) == "" {
		return
	}
	kernel, bcd := b.cfg.DSD.Kernel, canonicalBCD(set.set.BCDDevice)
	b.recordDSD("driver_accepted", set.set.Key, set.set.Stamp, func(d *dsdstate.DAC, now time.Time) bool {
		e := evidenceOf(d, tupleTransport(pp), string(pp.Tuple.Format), pp.BitRate, bcd)
		if !e.DriverAcceptedAt.IsZero() && e.Kernel == kernel {
			return false
		}
		e.DriverAcceptedAt, e.Kernel = now.UTC().Truncate(time.Second), kernel
		return true
	})
}

// noteStreamingObserved records the streaming_observed of plan pp under set,
// and its transport's first use observed (the design's sections 1.1 and
// 6.2): an occurrence of the tuple played streamingObserved of content, the
// kernel establishing it, with no fault, recorded in the entry of the model
// and maker set was computed for. Each is set once. The caller reads set and
// pp under the session's lock.
func (b *Backend) noteStreamingObserved(set *dsdSet, pp policy.Plan) {
	if set == nil || !set.computed || canonicalBCD(set.set.BCDDevice) == "" {
		return
	}
	bcd := canonicalBCD(set.set.BCDDevice)
	transport := tupleTransport(pp)
	b.recordDSD("streaming_observed", set.set.Key, set.set.Stamp, func(d *dsdstate.DAC, now time.Time) bool {
		changed := false
		at := now.UTC().Truncate(time.Second)
		if e := evidenceOf(d, transport, string(pp.Tuple.Format), pp.BitRate, bcd); e.StreamingObservedAt.IsZero() {
			e.StreamingObservedAt, changed = at, true
		}
		for i := range d.FirstUse {
			f := &d.FirstUse[i]
			if f.Transport == transport && f.BCDDevice == bcd && f.Covers(pp.BitRate) && f.ObservedAt.IsZero() {
				f.ObservedAt, changed = at, true
			}
		}
		return changed
	})
}

// observedFrames is how many of a plan's frames, logical bits a channel,
// make streamingObserved.
func observedFrames(p *engine.NativePlan) int64 {
	return int64(p.Tuple.BitRate) * int64(streamingObserved/time.Second)
}

// probeSlotSkips are the probe's refusals by the device slot (Probe's
// reserveProbe), a choice's write's configuration lease (B728 B9 PR 2), the
// console's test tone (B601) and the DSD check (B728 B12) among them: a probe
// due then stays due, and
// the supervisor asks it again once the slot is free (ProbeDSD). A refusal
// left out of it is published as a probe made (publishProbe), and the unit
// is never probed again until a replug, a migration's part or a choice.
var probeSlotSkips = []ProbeSkip{ProbeSessionHolds, ProbeSessionPaused, ProbeReleasePending, ProbeReleaseUnconfirmed, ProbeRunning, ProbeChoiceWrite, ProbeToneHolds, ProbeCheckHolds}

// dsdProbe is the probe's bookkeeping: the unit last probed; a probe asked
// for anew (forced: a migration's part, ForgetDSDProbe, or a choice written,
// oweProbe) and the count of those asks (asked), which a run's end checks
// before it clears what is owed (settled, publishProbe); the generation,
// which the migration's part alone moves, in the step that drops the answers,
// and a probe's answers are checked against (publishProbe); a probe owed that
// only the supervisor's next ask makes (ProbeDSDPending); and the goroutine
// its asks run on (RequestProbeDSD, B762).
type dsdProbe struct {
	mu      sync.Mutex
	probed  alsapcm.ProbeUnit
	done    bool
	forced  bool
	asked   uint64
	gen     uint64
	pending bool
	run     coalesced
}

// settled says a run of the probe owes nothing, unless a probe was asked
// anew since it began (asked moved: a migration's part, or a choice written
// for the DAC), which is still owed.
func (ps *dsdProbe) settled(asked uint64) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if ps.asked == asked {
		ps.pending = false
	}
}

// owe says a probe is owed.
func (ps *dsdProbe) owe() {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	ps.pending = true
}

// ProbeDSD runs the silent probe of the bound DAC when one is due (the
// design's section 5), on the caller's goroutine, and answers whether one is
// still owed (ProbeDSDPending): at the player's start once the output is
// available, when the unit's model, firmware, kernel or enumeration changes
// (a replug, a reset, a firmware update), after a migration's part for it
// (ForgetDSDProbe) and after a choice was written for it (oweProbe), never on
// a timer. A probe the device slot refuses, a session holding the device
// (playing, opening it, paused, releasing), a Start waiting for it, a release
// unconfirmed, or a choice's write holding the configuration lease, stays
// due, opens nothing and waits for nothing: it answers owed, and the
// supervisor asks again at its next tick, so the probe runs once the slot is
// free, B4's preconditions unchanged. One that ran, or met a busy node (MPD's), or found no unit, is
// done for that unit. Its answers are kept (alsapcm.ProbeCache), each
// accepted native format and DoP carrier recorded as the tuple's
// driver_accepted under the kernel, and the policy read again, all under the
// unit it captured before the probe, which the node it opens must be
// (probedUnit): another unit there is asked nothing. They are taken only
// while still current (publishProbe, B762); a probe whose answers are
// dropped keeps nothing of them and is owed again. cond is the watcher's
// view of the bound DAC. The supervisor asks it through RequestProbeDSD.
func (b *Backend) ProbeDSD(ctx context.Context, cond ProbeConditions) (pending bool) {
	pending, refresh := b.probeDSD(ctx, cond)
	if refresh {
		b.refreshDSD("the supervisor refresh")
	}
	return pending
}

// probeDSD is one run of the probe (ProbeDSD) but for the policy's reading
// that its answers call for, which it reports (refresh) for its caller to
// make: on its own goroutine, ProbeDSD; on the probe's, RequestProbeDSD, which
// asks it of the refresh's goroutine (RequestRefreshDSD).
func (b *Backend) probeDSD(ctx context.Context, cond ProbeConditions) (pending, refresh bool) {
	p := b.cfg.DSD
	if p == nil || p.Probes == nil || p.Bound == nil || p.Box == nil {
		return false, false
	}
	ps := &b.probeState
	// What its answers are checked against before they change anything
	// (publishProbe), read before anything else: the probe's generation,
	// which a migration's part for the DAC moves, and the Starts that took the
	// device slot; and the asks for a probe anew so far, which a choice
	// written moves too, so a run that ends owing nothing, or publishes after
	// the write, clears no ask made after it began (settled, publishProbe).
	ps.mu.Lock()
	gen, asked := ps.gen, ps.asked
	ps.mu.Unlock()
	starts := b.starts.Load()
	settled := func() (bool, bool) {
		ps.settled(asked)
		return false, false
	}
	bd, ok := p.Bound()
	if !ok || !cond.Available || !cond.Fresh {
		return settled()
	}
	m, err := p.Box.UnitModel(bd.Card)
	// A device number that did not read (0) tells no enumeration from another,
	// so its unit is not probed: its answers would be kept under an
	// enumeration nothing can tell from the next (round 3).
	if err != nil || !binding.SameUnit(m.USB, bd.Identity) || m.USB.DevNum <= 0 || m.USB.DevNum != bd.Identity.DevNum {
		return settled()
	}
	key, err := dsdstate.KeyOf(m.USB, m.Product)
	if err != nil {
		return settled()
	}
	stamp := dsdstate.StampOf(m.Manufacturer)
	unit := b.probeUnit(key, stamp, m.BCDDevice, bd)
	ps.mu.Lock()
	due := !ps.done || ps.probed != unit || ps.forced
	ps.mu.Unlock()
	if !due {
		return settled()
	}
	if ctx.Err() != nil {
		// Its supervisor has gone: the DAC is not asked.
		return false, false
	}
	epoch := p.Probes.Begin(unit)
	rep, err := b.Probe(ctx, ProbeRequest{Conditions: cond, Candidates: alsapcm.ProbeCandidates(), Check: probedUnit(p.Box, m, key)})
	var skipped *ProbeSkipped
	if errors.As(err, &skipped) && slices.Contains(probeSlotSkips, skipped.Reason) {
		ps.owe()
		return true, false
	}
	b.probed()
	if ctx.Err() != nil {
		return false, false
	}
	if why := b.publishProbe(ctx, gen, asked, starts, bd, unit, epoch, rep); why != "" {
		b.dsdLog().Info("player: the silent probe's answers are dropped, and a probe is owed", "why", why)
		return true, false
	}
	// Kept means decided before any Start counted (publishProbe's step). What
	// the probe accepted is written into the player's DSD state after that
	// decision and outside every lock, through spawnWrite, which takes gmu: so
	// the write may run beside a Start that took the slot after the decision,
	// a write of the state and never a call to the device, recording answers
	// the probe got while it alone held the device.
	if rep.Opened {
		b.noteProbed(key, stamp, m.BCDDevice, rep)
	}
	b.dsdLog().Info("player: the silent probe asked the bound DAC", "opened", rep.Opened, "err", errorText(err))
	return false, true
}

// publishProbe takes a probe's answers as current, in one step under the
// probe's lock, which ForgetDSDProbe and oweProbe take too: its report kept
// in the probe's cache, its unit done, and a probe asked anew satisfied only
// where none was asked since it began (asked): a choice written meanwhile
// owes a probe of its own, which this one, begun before the write, never
// settles, even where the write took the configuration lease in the window
// between this probe's end of the device slot (endProbe) and this step (B728
// B9 PR 2); its answers, the kernel's and the descriptors', which a choice
// does not change, are kept all the same. It answers "" once it has taken
// them, and otherwise why they are dropped, nothing of them kept and a probe
// owed: its context ended (its supervisor has gone); a migration's part for
// the DAC was made since it began (gen, ForgetDSDProbe), whose probe is owed;
// or, decided in one step under the backend's lock (takeProbe),
// a Start took the device slot since (starts), which a session holds or held,
// the binding no longer resolves to the unit it probed (bd: a replug, a
// reset, the DAC gone, a reading gone stale), or the cache refused the
// report, its model's epoch moved. Nothing reads the box here: the binding's
// resolution is the watcher's latest, in memory (DSDPolicy.Bound), read before
// the backend's lock: in serve it reads the hotplug feed's latest snapshot
// under the feed's own lock, which is held for in-memory work alone and never
// for I/O, but which is another package's, so it stays out of that step.
//
// The locks, in the one order they are taken in: the probe's (ps.mu), then
// the backend's (b.mu), then the probe cache's own. Nothing takes ps.mu, a
// session's lock or gmu under b.mu, and nothing takes b.mu under the cache's
// lock (the cache calls nothing back); nothing under any of them blocks: they
// compare what is in memory, and Record writes the cache's map.
func (b *Backend) publishProbe(ctx context.Context, gen, asked, starts uint64, bd BoundDAC, unit alsapcm.ProbeUnit, epoch alsapcm.ProbeEpoch, rep alsapcm.ProbeReport) string {
	p := b.cfg.DSD
	ps := &b.probeState
	ps.mu.Lock()
	defer ps.mu.Unlock()
	why := ""
	now, ok := p.Bound()
	switch {
	case ctx.Err() != nil:
		why = "its supervisor has gone"
	case ps.gen != gen:
		why = "a migration's part for the DAC was made while it ran"
	default:
		why = b.takeProbe(starts, bd, now, ok, epoch, rep)
	}
	if why != "" {
		ps.pending = true
		return why
	}
	ps.probed, ps.done = unit, true
	if ps.asked == asked {
		ps.forced, ps.pending = false, false
	}
	return ""
}

// takeProbe is publishProbe's decision on the Starts, the binding and the
// cache, in one step under the backend's lock, the lock hold counts a Start
// under in the step that takes the device slot (b.holder, b.starts) and
// reserveProbe reads the slot under (B762 round 3). A Start that has taken
// the slot by then voids the answers, the cache recording nothing; one that
// takes it after finds them recorded, and opens the DAC after the decision.
// Round 2 compared the Starts apart from the Record, so a Start could take
// the slot between the two and open the DAC beside answers kept. The device
// slot itself stays the probe's alone until its node is closed (endProbe):
// this step holds the backend's lock, never the slot. ProbeDeciding runs just
// before the step and ProbeDecided just after it, the backend's lock let go.
func (b *Backend) takeProbe(starts uint64, bd, now BoundDAC, bound bool, epoch alsapcm.ProbeEpoch, rep alsapcm.ProbeReport) string {
	b.probeDeciding()
	defer b.probeDecided()
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case b.starts.Load() != starts:
		return "a session took the device while it ran"
	case !bound || now.Card != bd.Card || now.Enumeration != bd.Enumeration || !binding.SameUnit(now.Identity, bd.Identity) || now.Identity.DevNum != bd.Identity.DevNum:
		return "the binding no longer resolves to the unit it probed"
	case rep.Opened && !b.cfg.DSD.Probes.Record(epoch, rep):
		return "its model's answers moved on while it ran"
	}
	return ""
}

// probedUnit is the probe's check of the node it opened (ProbeRequest.Check):
// the node's card is the unit the probe was begun for, as m read it with key,
// its model's: the same unit at the same place and enumeration
// (binding.SameUnit and its DevNum, read: 0 is a device number that did not
// read, which tells no enumeration from another, so two of them are no
// enumeration in common; round 3), of the same model, maker (the stamp of its
// manufacturer string as each read returned it) and firmware, a unit whose
// strings do not read refused. Its
// answers are recorded under that unit alone (alsapcm.ProbeUnit, and the
// model's driver_accepted), so a unit swapped into the bound place between the
// capture and the open, which the binding's own check passes, is asked nothing
// (round 2).
func probedUnit(box DSDBox, m alsa.UnitModel, key dacprofile.Key) func(alsapcm.NodeInfo) error {
	return func(n alsapcm.NodeInfo) error {
		now, err := box.UnitModel(n.Card)
		if err != nil {
			return fmt.Errorf("player backend: the probed node's unit did not read: %w", err)
		}
		k, err := dsdstate.KeyOf(now.USB, now.Product)
		if err != nil || !k.Equal(key) || dsdstate.StampOf(now.Manufacturer) != dsdstate.StampOf(m.Manufacturer) || !binding.SameUnit(now.USB, m.USB) ||
			now.USB.DevNum <= 0 || now.USB.DevNum != m.USB.DevNum || canonicalBCD(now.BCDDevice) != canonicalBCD(m.BCDDevice) {
			return &alsapcm.Error{Reason: alsapcm.ReasonWrongDevice, Op: "probe", Endpoint: alsapcm.Endpoint{Card: n.Card, Device: n.Device},
				Detail: "the node opened is not the unit the probe was begun for (its place, enumeration, model, maker or firmware differs)"}
		}
		return nil
	}
}

// noteProbed records what a probe accepted as driver_accepted (the design's
// section 5): each native format at its rate, and each DoP carrier whose
// refined significant bits are 24 to 32 (alsapcm.ProbeResult.DoPCarrier), as
// its DoP tuple's, in the entry of key's model of stamp's maker, the unit the
// probe was begun for. Nothing with no kernel release or firmware.
func (b *Backend) noteProbed(key dacprofile.Key, stamp dsdstate.Stamp, bcd string, rep alsapcm.ProbeReport) {
	kernel, fw := b.cfg.DSD.Kernel, canonicalBCD(bcd)
	if kernel == "" || fw == "" {
		return
	}
	type tuple struct {
		transport, format string
		bitRate           int
	}
	var accepted []tuple
	for _, r := range rep.Results {
		if r.Answer != alsapcm.ProbeAccepted {
			continue
		}
		if w := format.DSDWordBytes(r.Candidate.Format); w > 0 {
			accepted = append(accepted, tuple{dsdstate.TransportNative, string(r.Candidate.Format), r.Candidate.RateHz * 8 * w})
		} else if r.Candidate.Format == format.S32LE && r.DoPCarrier() && nativeLogicalRate(r.Candidate.RateHz*16) {
			accepted = append(accepted, tuple{dsdstate.TransportDoP, string(format.S32LE), r.Candidate.RateHz * 16})
		}
	}
	if len(accepted) == 0 {
		return
	}
	b.recordDSD("driver_accepted (probe)", key, stamp, func(d *dsdstate.DAC, now time.Time) bool {
		changed := false
		for _, a := range accepted {
			if !nativeLogicalRate(a.bitRate) {
				continue
			}
			e := evidenceOf(d, a.transport, a.format, a.bitRate, fw)
			if e.DriverAcceptedAt.IsZero() || e.Kernel != kernel {
				e.DriverAcceptedAt, e.Kernel, changed = now.UTC().Truncate(time.Second), kernel, true
			}
		}
		return changed
	})
}

// ForgetDSDProbe drops the probe's answers for key's model of stamp's maker
// and makes a probe due: the migration's part for a DAC (the design's section
// 5). The probe is
// owed (ProbeDSDPending), which the supervisor asks at its next tick, since
// no snapshot comes of an unchanged DAC, and asked anew (asked), so a run
// begun before it leaves it owed; and the probe's generation moves, in the
// step the answers are dropped, so a probe under way keeps nothing of what it
// asked before the part was made (publishProbe). A choice written for the DAC
// (B9) makes a probe due and owed too, and drops nothing (oweProbe).
func (b *Backend) ForgetDSDProbe(key dacprofile.Key, stamp dsdstate.Stamp) {
	ps := &b.probeState
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if p := b.cfg.DSD; p != nil && p.Probes != nil {
		p.Probes.Forget(key.Canonical(), string(stamp))
	}
	ps.gen++
	ps.asked++
	ps.forced, ps.pending = true, true
}

// unjudgedLocked reports that a newer published set has not judged o yet.
// The caller holds s.mu; reconciliation closes s.judged after its decision.
func (s *session) unjudgedLocked(o *occ) bool { return unjudgedAt(o, s.b.dsd.Load()) }

func unjudgedAt(o *occ, cur *dsdSet) bool {
	return o.opened() && o.admitted != nil && o.admitted != cur && !o.stale && !o.dropped
}
