//go:build linux

package directmedia

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// The library hold (libraryhold.json) through the Reader and the real trust
// check: its decode, its rules, its generation and the writer's rule.

// requireHold fails the test unless h is in state at epoch with reasons.
func requireHold(t *testing.T, h Hold, state HoldState, epoch int64, reasons ...string) {
	t.Helper()
	if h.State != state || h.Epoch != epoch || !slices.Equal(h.Reasons, reasons) {
		t.Fatalf("the hold is %s at epoch %d with %v (reason %q), want %s at %d with %v",
			h.State, h.Epoch, h.Reasons, h.Reason, state, epoch, reasons)
	}
}

// TestAHeldLibraryIsReadAtOnePoll: a hold file that says held is read at
// one poll, the clock injected: its reasons, an unknown code kept as text,
// its epoch, since, the poll's instant as its confirmation and the first
// generation.
func TestAHeldLibraryIsReadAtOnePoll(t *testing.T) {
	f, c := newFixture(t), newClock()
	f.putJSON(MarkerFile, markerDoc(MigrationLocal))
	f.putJSON(HoldFile, holdDoc(c.Now(), 3, HoldHeld, []string{"fair_use", "x.future-code"}, 4))
	h := f.reader(c, true).Poll().Hold
	requireHold(t, h, HoldHeld, 4, "fair_use", "x.future-code")
	if want := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC); !h.Since.Equal(want) {
		t.Errorf("since = %v, want %v", h.Since, want)
	}
	if !h.CheckedAt.Equal(c.Now()) || h.Generation != 1 || h.Version != 3 || h.Reason != "" {
		t.Errorf("checked %v, generation %d, version %d, reason %q; want %v, 1, 3, none",
			h.CheckedAt, h.Generation, h.Version, h.Reason, c.Now())
	}
	if h.AdmitsAt(4, c.Now()) {
		t.Error("a held library admits a write")
	}
}

// TestTheHoldIsReadBesideALocalMarkerAndOpensNoPolicy: a copy-only tenant's
// shape, hosted and mirror-only: the hold beside a trusted local marker is
// read, and the marker's reading and the unopened policy (one the bridge's
// UID could write) are what they are with no hold file at all.
func TestTheHoldIsReadBesideALocalMarkerAndOpensNoPolicy(t *testing.T) {
	for _, hosted := range []bool{true, false} {
		t.Run(map[bool]string{true: "hosted", false: "mirror-only"}[hosted], func(t *testing.T) {
			f, c := newFixture(t), newClock()
			f.putJSON(MarkerFile, markerDoc(MigrationLocal))
			f.putJSON(PolicyFile, policyDoc(c.Now(), 1, DeliveryDirect))
			if err := os.Chmod(filepath.Join(f.dir, PolicyFile), 0o644); err != nil {
				t.Fatal(err)
			}
			without := f.reader(c, hosted).Poll()
			f.putJSON(HoldFile, holdDoc(c.Now(), 1, HoldHeld, []string{"fair_use"}, 2))
			with := f.reader(c, hosted).Poll()
			requireHold(t, with.Hold, HoldHeld, 2, "fair_use")
			if with.Marker != without.Marker || with.Marker != (MarkerReading{State: MigrationLocal, Since: with.Marker.Since}) {
				t.Errorf("the marker reads %+v beside the hold, %+v without it, want local and taken", with.Marker, without.Marker)
			}
			if with.Policy != without.Policy || with.Policy != (PolicyReading{State: PolicyNone}) {
				t.Errorf("the policy reads %+v beside the hold, %+v without it, want none and unopened", with.Policy, without.Policy)
			}
		})
	}
}

// holdCase is a hold file that is not taken: the active file changed by
// change, or raw, and the reason it is refused.
type holdCase struct {
	name   string
	change func(d map[string]any)
	raw    string
	reason string
}

// TestAHoldThatCannotBeTakenIsUnknown: each file that is not taken, each
// replacing an active hold, makes the hold unknown with its reason at once,
// never active, its confirmation gone; so does one past its validUntil.
func TestAHoldThatCannotBeTakenIsUnknown(t *testing.T) {
	type doc = map[string]any
	inner := func(d doc) doc { return d["libraryHold"].(doc) }
	cases := []holdCase{
		{name: "schema 2", change: func(d doc) { d["schema"] = 2 }, reason: ReasonSchemaUnknown},
		{name: "schema as a string", change: func(d doc) { d["schema"] = "1" }, reason: ReasonFieldInvalid},
		{name: "an unknown state", change: func(d doc) { inner(d)["state"] = "paused" }, reason: ReasonStateUnknown},
		{name: "epoch 0", change: func(d doc) { inner(d)["epoch"] = 0 }, reason: ReasonFieldInvalid},
		{name: "epoch as a string", change: func(d doc) { inner(d)["epoch"] = "5" }, reason: ReasonFieldInvalid},
		{name: "epoch 2^53", change: func(d doc) { inner(d)["epoch"] = int64(1) << 53 }, reason: ReasonFieldInvalid},
		{name: "epoch a fraction", change: func(d doc) { inner(d)["epoch"] = 5.5 }, reason: ReasonFieldInvalid},
		{name: "version 0", change: func(d doc) { d["version"] = 0 }, reason: ReasonFieldInvalid},
		{name: "held with no reason", change: func(d doc) { inner(d)["state"] = "held" }, reason: ReasonFieldInvalid},
		{name: "active with a reason", change: func(d doc) { inner(d)["reasons"] = []string{"fair_use"} }, reason: ReasonFieldInvalid},
		{name: "a reason that is no code", change: func(d doc) {
			inner(d)["state"], inner(d)["reasons"] = "held", []string{"fair use"}
		}, reason: ReasonFieldInvalid},
		{name: "a reason twice", change: func(d doc) {
			inner(d)["state"], inner(d)["reasons"] = "held", []string{"a", "a"}
		}, reason: ReasonFieldInvalid},
		{name: "issuedAt 31 s ahead", change: func(d doc) {
			now := time.Date(2026, 11, 24, 12, 0, 31, 0, time.UTC)
			d["issuedAt"], d["validUntil"] = ts(now), ts(now.Add(time.Minute))
		}, reason: ReasonFieldInvalid},
		{name: "validUntil not after issuedAt", change: func(d doc) { d["validUntil"] = d["issuedAt"] }, reason: ReasonFieldInvalid},
		{name: "validUntil past an hour", change: func(d doc) {
			d["validUntil"] = ts(time.Date(2026, 11, 24, 13, 0, 1, 0, time.UTC))
		}, reason: ReasonFieldInvalid},
		{name: "a time with an offset", change: func(d doc) { inner(d)["since"] = "2026-11-24T10:00:00+00:00" }, reason: ReasonFieldInvalid},
		{name: "not JSON", raw: "{", reason: ReasonNotJSON},
		{name: "a second value", raw: `{"schema":1} {}`, reason: ReasonNotJSON},
		{name: "past its bound", raw: `{"schema":1,"pad":"` + strings.Repeat("x", maxHoldBytes) + `"}`, reason: ReasonTooLarge},
	}
	for _, m := range []string{"schema", "version", "issuedAt", "validUntil", "libraryHold"} {
		cases = append(cases,
			holdCase{name: m + " null", change: func(d doc) { d[m] = nil }, reason: ReasonFieldInvalid},
			holdCase{name: m + " absent", change: func(d doc) { delete(d, m) }, reason: ReasonFieldInvalid})
	}
	for _, m := range []string{"state", "reasons", "epoch", "since"} {
		cases = append(cases,
			holdCase{name: m + " null", change: func(d doc) { inner(d)[m] = nil }, reason: ReasonFieldInvalid},
			holdCase{name: m + " absent", change: func(d doc) { delete(inner(d), m) }, reason: ReasonFieldInvalid})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, c := newFixture(t), newClock()
			f.putJSON(HoldFile, holdDoc(c.Now(), 1, HoldActive, nil, 1))
			r := f.reader(c, true)
			requireHold(t, r.Poll().Hold, HoldActive, 1)
			if tc.raw != "" {
				f.put(HoldFile, []byte(tc.raw))
			} else {
				d := holdDoc(c.Now(), 2, HoldActive, nil, 1)
				tc.change(d)
				f.putJSON(HoldFile, d)
			}
			h := r.Poll().Hold
			if h.State != HoldUnknown || h.Reason != tc.reason {
				t.Fatalf("the hold is %s (%q), want unknown (%q)", h.State, h.Reason, tc.reason)
			}
			if h.Epoch != 0 || h.Reasons != nil || !h.CheckedAt.IsZero() || r.HoldAdmits(1) {
				t.Errorf("an unknown hold carries epoch %d, reasons %v, checked %v, or admits a write", h.Epoch, h.Reasons, h.CheckedAt)
			}
		})
	}
	t.Run("missing", func(t *testing.T) {
		f, c := newFixture(t), newClock()
		f.putJSON(HoldFile, holdDoc(c.Now(), 1, HoldActive, nil, 1))
		r := f.reader(c, true)
		requireHold(t, r.Poll().Hold, HoldActive, 1)
		f.remove(HoldFile)
		if h := r.Poll().Hold; h.State != HoldUnknown || h.Reason != ReasonMissing {
			t.Fatalf("a missing hold file reads %s (%q), want unknown (missing)", h.State, h.Reason)
		}
		if h := f.reader(c, true).Poll().Hold; h.State != HoldUnknown || h.Reason != ReasonMissing {
			t.Fatalf("a start with no hold file reads %s (%q), want unknown (missing)", h.State, h.Reason)
		}
	})
	t.Run("past its validUntil", func(t *testing.T) {
		f, c := newFixture(t), newClock()
		f.putJSON(HoldFile, holdDoc(c.Now(), 1, HoldActive, nil, 1))
		r := f.reader(c, true)
		requireHold(t, r.Poll().Hold, HoldActive, 1)
		c.advance(10*time.Minute - time.Nanosecond)
		requireHold(t, r.Poll().Hold, HoldActive, 1)
		c.advance(time.Nanosecond)
		if h := r.Poll().Hold; h.State != HoldUnknown || h.Reason != ReasonStale {
			t.Fatalf("a hold at its validUntil reads %s (%q), want unknown (stale)", h.State, h.Reason)
		}
	})
}

// TestAnUntrustedHoldFileIsUnknownBesideATrustedMarker: the hold file's own
// trust, a link or one the bridge's UID could write, makes the hold unknown
// and leaves the marker as it reads.
func TestAnUntrustedHoldFileIsUnknownBesideATrustedMarker(t *testing.T) {
	for _, tc := range []struct {
		name   string
		break_ func(f *fixture)
		reason string
	}{
		{"a hold file the bridge could write", func(f *fixture) {
			if err := os.Chmod(filepath.Join(f.dir, HoldFile), 0o644); err != nil {
				f.t.Fatal(err)
			}
		}, ReasonWritable},
		{"a hold file that is a link", func(f *fixture) { f.link(HoldFile) }, ReasonLink},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, c := newFixture(t), newClock()
			f.putJSON(MarkerFile, markerDoc(MigrationLocal))
			f.putJSON(HoldFile, holdDoc(c.Now(), 1, HoldActive, nil, 1))
			tc.break_(f)
			s := f.reader(c, true).Poll()
			if s.Hold.State != HoldUnknown || s.Hold.Reason != tc.reason || s.Hold.Element != ElementHold {
				t.Errorf("the hold is %s (%q at %q), want unknown (%q at hold)", s.Hold.State, s.Hold.Reason, s.Hold.Element, tc.reason)
			}
			if s.Marker.State != MigrationLocal || s.Marker.Reason != "" {
				t.Errorf("the marker reads %+v, want local and taken", s.Marker)
			}
		})
	}
}

// TestALowerHoldVersionIsIgnored: a file of a lower version than the one
// taken changes nothing, its generation and its confirmation included, so
// the confirmation ages and a writer stops within the bound.
func TestALowerHoldVersionIsIgnored(t *testing.T) {
	f, c := newFixture(t), newClock()
	f.putJSON(HoldFile, holdDoc(c.Now(), 5, HoldActive, nil, 2))
	r := f.reader(c, true)
	first := r.Poll().Hold
	c.advance(2 * time.Second)
	f.putJSON(HoldFile, holdDoc(c.Now(), 4, HoldHeld, []string{"fair_use"}, 3))
	h := r.Poll().Hold
	requireHold(t, h, HoldActive, 2)
	if h.Reason != ReasonVersionRegressed || h.Generation != first.Generation || !h.CheckedAt.Equal(first.CheckedAt) {
		t.Errorf("reason %q, generation %d, checked %v; want version_regressed, %d, %v",
			h.Reason, h.Generation, h.CheckedAt, first.Generation, first.CheckedAt)
	}
	c.advance(ConfirmBound - 2*time.Second)
	if !r.HoldAdmits(2) {
		t.Fatal("the last confirmation, within the bound, admits no write")
	}
	c.advance(time.Nanosecond)
	if r.HoldAdmits(2) {
		t.Error("a hold no poll confirmed for longer than the bound admits a write")
	}
}

// TestTheHoldsGenerationMovesOnEachChangeAndOnlyOnAChange: a poll that finds
// nothing new, a heartbeat at the same version and a new version that moves
// only the times leave the generation; a change of the state, the epoch or
// since moves it once.
func TestTheHoldsGenerationMovesOnEachChangeAndOnlyOnAChange(t *testing.T) {
	f, c := newFixture(t), newClock()
	r := f.reader(c, true)
	step := func(name string, want uint64, put func()) {
		t.Helper()
		c.advance(2 * time.Second)
		if put != nil {
			put()
		}
		if h := r.Poll().Hold; h.Generation != want {
			t.Errorf("%s: generation %d, want %d", name, h.Generation, want)
		}
	}
	held := func(version int64) func() {
		return func() { f.putJSON(HoldFile, holdDoc(c.Now(), version, HoldHeld, []string{"fair_use"}, 1)) }
	}
	step("held", 1, held(1))
	step("a poll that finds the same file", 1, nil)
	step("a heartbeat at the same version", 1, held(1))
	step("a new version that moves only the times", 1, held(2))
	step("active at a new epoch", 2, func() { f.putJSON(HoldFile, holdDoc(c.Now(), 3, HoldActive, nil, 2)) })
	step("a poll that finds the same file", 2, nil)
	step("since moved at the same epoch", 3, func() {
		d := holdDoc(c.Now(), 4, HoldActive, nil, 2)
		d["libraryHold"].(map[string]any)["since"] = "2026-11-24T10:30:00Z"
		f.putJSON(HoldFile, d)
	})
	step("a poll that finds the same file", 3, nil)
}

// TestAPlacementAndAReleaseBetweenTwoPollsStopAWriterAtTheOldEpoch: the hold
// placed and released between two polls reads active at the new epoch, so a
// writer admitted at the old one stops, and one admitted at the new goes on.
func TestAPlacementAndAReleaseBetweenTwoPollsStopAWriterAtTheOldEpoch(t *testing.T) {
	f, c := newFixture(t), newClock()
	f.putJSON(HoldFile, holdDoc(c.Now(), 1, HoldActive, nil, 1))
	r := f.reader(c, true)
	r.Poll()
	if !r.HoldAdmits(1) {
		t.Fatal("an active hold admits no write at its epoch")
	}
	f.putJSON(HoldFile, holdDoc(c.Now(), 2, HoldHeld, []string{"fair_use"}, 2))
	f.putJSON(HoldFile, holdDoc(c.Now(), 3, HoldActive, nil, 3))
	c.advance(2 * time.Second)
	h := r.Poll().Hold
	requireHold(t, h, HoldActive, 3)
	if r.HoldAdmits(1) || !r.HoldAdmits(3) {
		t.Errorf("after the release, epoch 1 admits %v and epoch 3 %v, want false and true", r.HoldAdmits(1), r.HoldAdmits(3))
	}
}

// TestAHeartbeatAtTheSameEpochKeepsTheWriterGoing: the control plane's
// rewrites that move only the times keep a writer admitted at the epoch
// going, each poll confirming it again, the generation unchanged.
func TestAHeartbeatAtTheSameEpochKeepsTheWriterGoing(t *testing.T) {
	f, c := newFixture(t), newClock()
	f.putJSON(HoldFile, holdDoc(c.Now(), 1, HoldActive, nil, 1))
	r := f.reader(c, true)
	gen := r.Poll().Hold.Generation
	for v := int64(2); v <= 4; v++ {
		c.advance(4 * time.Second)
		f.putJSON(HoldFile, holdDoc(c.Now(), v, HoldActive, nil, 1))
		h := r.Poll().Hold
		if h.Generation != gen || !r.HoldAdmits(1) {
			t.Fatalf("heartbeat %d: generation %d (want %d), admits %v", v, h.Generation, gen, r.HoldAdmits(1))
		}
	}
}

// TestAStoppedWatcherFailsAWritersCheckWithinTheBound: once the watcher has
// stopped, no poll confirms the hold, and a writer's check fails once the
// bound has passed since the last one.
func TestAStoppedWatcherFailsAWritersCheckWithinTheBound(t *testing.T) {
	f, c := newFixture(t), newClock()
	f.putJSON(HoldFile, holdDoc(c.Now(), 1, HoldActive, nil, 1))
	w := watch(t, f, c, true)
	requireHold(t, w.tick().Hold, HoldActive, 1)
	w.stop()
	c.advance(ConfirmBound)
	if !w.r.HoldAdmits(1) {
		t.Fatal("the last confirmation, at the bound, admits no write")
	}
	c.advance(time.Nanosecond)
	if w.r.HoldAdmits(1) {
		t.Error("a stopped watcher's hold admits a write past the bound")
	}
}

// TestAHoldNeverLeavesDeleting: a later file that says otherwise is refused
// and the snapshot stays deleting, whatever its version.
func TestAHoldNeverLeavesDeleting(t *testing.T) {
	f, c := newFixture(t), newClock()
	f.putJSON(HoldFile, holdDoc(c.Now(), 1, HoldDeleting, nil, 5))
	r := f.reader(c, true)
	gen := r.Poll().Hold.Generation
	for _, next := range []map[string]any{
		holdDoc(c.Now(), 2, HoldActive, nil, 6),
		holdDoc(c.Now(), 3, HoldHeld, []string{"fair_use"}, 7),
		holdDoc(c.Now(), 1, HoldActive, nil, 5),
	} {
		f.putJSON(HoldFile, next)
		h := r.Poll().Hold
		requireHold(t, h, HoldDeleting, 5)
		if h.Reason != ReasonLeftDeleting || h.Generation != gen {
			t.Errorf("reason %q, generation %d; want left_deleting, %d", h.Reason, h.Generation, gen)
		}
	}
	f.putJSON(HoldFile, holdDoc(c.Now(), 4, HoldDeleting, nil, 5))
	if h := r.Poll().Hold; h.State != HoldDeleting || h.Reason != "" {
		t.Errorf("a deleting heartbeat reads %s (%q), want deleting and taken", h.State, h.Reason)
	}
}

// TestAnEpochBelowOrReusedIsRefusedWhateverItsVersion: a change of the state
// or the reasons at an unchanged epoch, and an epoch below the one taken, are
// refused at a higher version, the hold unknown; the same state at the same
// epoch is taken again.
func TestAnEpochBelowOrReusedIsRefusedWhateverItsVersion(t *testing.T) {
	f, c := newFixture(t), newClock()
	f.putJSON(HoldFile, holdDoc(c.Now(), 3, HoldHeld, []string{"fair_use"}, 3))
	r := f.reader(c, true)
	requireHold(t, r.Poll().Hold, HoldHeld, 3, "fair_use")
	for _, tc := range []struct {
		doc    map[string]any
		reason string
	}{
		{holdDoc(c.Now(), 4, HoldActive, nil, 3), ReasonEpochReused},
		{holdDoc(c.Now(), 5, HoldHeld, []string{"fair_use", "storage"}, 3), ReasonEpochReused},
		{holdDoc(c.Now(), 6, HoldActive, nil, 2), ReasonEpochRegressed},
	} {
		f.putJSON(HoldFile, tc.doc)
		if h := r.Poll().Hold; h.State != HoldUnknown || h.Reason != tc.reason {
			t.Errorf("the hold is %s (%q), want unknown (%q)", h.State, h.Reason, tc.reason)
		}
	}
	f.putJSON(HoldFile, holdDoc(c.Now(), 7, HoldHeld, []string{"fair_use"}, 3))
	requireHold(t, r.Poll().Hold, HoldHeld, 3, "fair_use")
	f.putJSON(HoldFile, holdDoc(c.Now(), 8, HoldActive, nil, 4))
	requireHold(t, r.Poll().Hold, HoldActive, 4)
}

// TestTheSameHoldVersionWithAnotherChangeIsReused: at the version taken, a
// change of anything but the times is version_reused, the hold unknown.
func TestTheSameHoldVersionWithAnotherChangeIsReused(t *testing.T) {
	f, c := newFixture(t), newClock()
	f.putJSON(HoldFile, holdDoc(c.Now(), 3, HoldActive, nil, 3))
	r := f.reader(c, true)
	r.Poll()
	f.putJSON(HoldFile, holdDoc(c.Now(), 3, HoldHeld, []string{"fair_use"}, 4))
	if h := r.Poll().Hold; h.State != HoldUnknown || h.Reason != ReasonVersionReused {
		t.Errorf("the hold is %s (%q), want unknown (version_reused)", h.State, h.Reason)
	}
}

// watcher is a Reader run on a goroutine of its own with ticks the test
// sends, each poll's snapshot heard.
type watcher struct {
	t      *testing.T
	r      *Reader
	ticks  chan time.Time
	polled chan *Snapshot
	cancel context.CancelFunc
	done   chan struct{}
}

// watch runs f's Reader on c with ticks of the test's; its cleanup stops it.
func watch(t *testing.T, f *fixture, c *clock, directMedia bool) *watcher {
	t.Helper()
	w := &watcher{t: t, ticks: make(chan time.Time), polled: make(chan *Snapshot, 1), done: make(chan struct{})}
	w.r = New(Config{
		StateDir: f.dir, DirectMedia: directMedia, Owners: f.owners, Now: c.Now, Trust: f.trust(),
		Ticks: w.ticks, OnPoll: func(s *Snapshot) { w.polled <- s },
	})
	ctx, cancel := context.WithCancel(context.Background())
	w.cancel = cancel
	go func() {
		defer close(w.done)
		w.r.Run(ctx)
	}()
	t.Cleanup(w.stop)
	return w
}

// tick sends one tick and returns the snapshot its poll published.
func (w *watcher) tick() *Snapshot {
	w.t.Helper()
	select {
	case w.ticks <- time.Time{}:
	case <-time.After(10 * time.Second):
		w.t.Fatal("the watcher took no tick within 10 s")
	}
	select {
	case s := <-w.polled:
		return s
	case <-time.After(10 * time.Second):
		w.t.Fatal("the watcher's poll published nothing within 10 s")
	}
	return nil
}

// stop ends the watcher and waits for its Run to return.
func (w *watcher) stop() {
	w.cancel()
	select {
	case <-w.done:
	case <-time.After(10 * time.Second):
		w.t.Fatal("the watcher's Run did not return within 10 s of its context's end")
	}
}

// TestALowerVersionAtALowerEpochIsUnknownAtOnce: the epoch's rules come
// before the version's, so a file of a lower version at a lower epoch is
// refused (epoch_regressed) and the hold is unknown at its poll, never kept
// active until the confirmation ages.
func TestALowerVersionAtALowerEpochIsUnknownAtOnce(t *testing.T) {
	f, c := newFixture(t), newClock()
	f.putJSON(HoldFile, holdDoc(c.Now(), 10, HoldActive, nil, 5))
	r := f.reader(c, true)
	requireHold(t, r.Poll().Hold, HoldActive, 5)
	f.putJSON(HoldFile, holdDoc(c.Now(), 9, HoldActive, nil, 4))
	h := r.Poll().Hold
	if h.State != HoldUnknown || h.Reason != ReasonEpochRegressed {
		t.Fatalf("the hold is %s (%q), want unknown (epoch_regressed)", h.State, h.Reason)
	}
	if r.HoldAdmits(5) {
		t.Error("a writer at the old epoch is admitted at the poll that found the regression")
	}
}

// TestTheHoldsReasonsAreASet: the reasons are taken sorted, so the same set
// written in another order, at the same version or a later one, keeps the
// state and the generation.
func TestTheHoldsReasonsAreASet(t *testing.T) {
	f, c := newFixture(t), newClock()
	f.putJSON(HoldFile, holdDoc(c.Now(), 1, HoldHeld, []string{"storage", "fair_use"}, 1))
	r := f.reader(c, true)
	first := r.Poll().Hold
	requireHold(t, first, HoldHeld, 1, "fair_use", "storage")
	for _, v := range []int64{1, 2} {
		c.advance(2 * time.Second)
		f.putJSON(HoldFile, holdDoc(c.Now(), v, HoldHeld, []string{"fair_use", "storage"}, 1))
		h := r.Poll().Hold
		requireHold(t, h, HoldHeld, 1, "fair_use", "storage")
		if h.Generation != first.Generation {
			t.Errorf("version %d: the same reasons in another order moved the generation from %d to %d", v, first.Generation, h.Generation)
		}
	}
}

// TestAKeptUnknownHoldTakesTheNewReason: an unknown hold that a refusal keeps
// (here a lower version, version_regressed) is unknown for that refusal's
// reason, the element of the trust refusal before it cleared.
func TestAKeptUnknownHoldTakesTheNewReason(t *testing.T) {
	f, c := newFixture(t), newClock()
	f.putJSON(HoldFile, holdDoc(c.Now(), 5, HoldActive, nil, 2))
	r := f.reader(c, true)
	requireHold(t, r.Poll().Hold, HoldActive, 2)
	chmod(f, filepath.Join(f.dir, HoldFile), 0o644)
	if h := r.Poll().Hold; h.State != HoldUnknown || h.Reason != ReasonWritable || h.Element != ElementHold {
		t.Fatalf("a hold file the bridge could write reads %s (%q at %q)", h.State, h.Reason, h.Element)
	}
	f.putJSON(HoldFile, holdDoc(c.Now(), 4, HoldActive, nil, 2))
	if h := r.Poll().Hold; h.State != HoldUnknown || h.Reason != ReasonVersionRegressed || h.Element != "" {
		t.Errorf("the kept unknown hold reads %s (%q at %q), want unknown (version_regressed), no element", h.State, h.Reason, h.Element)
	}
}

// TestAWriterStopsAtTheHoldsValidUntil: a hold confirmed within the bound
// admits no write at or past the validUntil of the file it was read from,
// with no poll after that instant.
func TestAWriterStopsAtTheHoldsValidUntil(t *testing.T) {
	f, c := newFixture(t), newClock()
	d := holdDoc(c.Now(), 1, HoldActive, nil, 1)
	d["validUntil"] = ts(c.Now().Add(2 * time.Second))
	f.putJSON(HoldFile, d)
	r := f.reader(c, true)
	requireHold(t, r.Poll().Hold, HoldActive, 1)
	c.advance(2*time.Second - time.Nanosecond)
	if !r.HoldAdmits(1) {
		t.Fatal("a nanosecond before its validUntil, the hold admits no write")
	}
	c.advance(time.Nanosecond)
	if r.HoldAdmits(1) {
		t.Error("at its validUntil, the hold still admits a write")
	}
}
