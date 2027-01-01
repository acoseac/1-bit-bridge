package directmedia_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	dm "github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/directmedia/directmediafake"
)

// missingHold is the library hold where the state directory has no file.
var missingHold = dm.Hold{State: dm.HoldUnknown, Reason: dm.ReasonMissing}

// TestAHoldNotAskedDecidesNoNewRequest: for every marker and policy beside
// which a missing library hold is said not to be asked
// (Snapshot.HoldNotAsked), the classifier answers each new request, on every
// surface, as it does with the hold active, held, being deleted or refused
// for trust, now and a year from now. A policy with a cutoff in force is the
// control: there the same requests are answered by the hold, and the hold is
// said to be asked; so it is for a cutoff still to come, for no policy
// taken, for any other reason than missing, and wherever the mirror or the
// hosted-tenant hold is on.
func TestAHoldNotAskedDecidesNoNewRequest(t *testing.T) {
	policy := func(change func(p *dm.Policy)) *dm.Policy {
		p := directmediafake.Policy(classifyAt, 42)
		if change != nil {
			change(p)
		}
		return p
	}
	cutoff := func(at time.Duration) *dm.Policy {
		return policy(func(p *dm.Policy) {
			p.LegacyCutoff = &dm.Cutoff{Since: classifyAt.Add(at), MinClientVersion: "2.4"}
		})
	}
	holds := []dm.Hold{missingHold, directmediafake.Active(classifyAt, 7), directmediafake.Held(classifyAt, 8, "fair_use"),
		directmediafake.Held(classifyAt, 8, "lapsed"), {State: dm.HoldDeleting, Epoch: 9, CheckedAt: classifyAt},
		{State: dm.HoldUnknown, Reason: dm.ReasonWritable, Element: dm.ElementHold}}
	// byTheHold is how many of the requests the hold's state changes the
	// answer of, at now, and how many were asked.
	byTheHold := func(marker dm.Migration, p *dm.Policy, now time.Time) (differ, asked int) {
		for _, surface := range []dm.Surface{dm.SurfaceV1, dm.SurfaceConsole, dm.SurfaceResolver} {
			for flags := 0; flags < 8; flags++ {
				for _, client := range []string{"", "2.3", "2.4", "9.0"} {
					req := original
					req.Surface, req.ClientVersion = surface, client
					req.Rendition, req.Export, req.SecondPass = flags&1 != 0, flags&2 != 0, flags&4 != 0
					var first dm.Decision
					for i, h := range holds {
						s := directmediafake.Migrated(classifyAt, p, h)
						s.Marker.State = marker
						d := dm.Classify(req, dm.State{Snapshot: s, Now: now, LibraryRoot: testMount, DirectMedia: true})
						if i == 0 {
							first = d
						} else if d != first {
							differ++
							break
						}
					}
					asked++
				}
			}
		}
		return differ, asked
	}
	notAsked := func(marker dm.Migration, p *dm.Policy, h dm.Hold, byCutoffAlone bool) bool {
		s := directmediafake.Migrated(classifyAt, p, h)
		s.Marker.State = marker
		return s.HoldNotAsked(byCutoffAlone)
	}
	for name, p := range map[string]*dm.Policy{
		"no cutoff":            policy(nil),
		"delivery by bridge":   policy(func(p *dm.Policy) { p.DeliveryMode = dm.DeliveryBridge }),
		"a pending original":   policy(func(p *dm.Policy) { p.PublicationPending = []dm.Representation{{Path: testRel}} }),
		"past its validUntil":  policy(func(p *dm.Policy) { p.ValidUntil = classifyAt }),
		"an earlier inventory": policy(func(p *dm.Policy) { p.InventoryGeneration = 1 }),
	} {
		for _, marker := range []dm.Migration{dm.MigrationDirectEnabled, dm.StateUntrusted} {
			t.Run(fmt.Sprintf("%s, the marker %s", name, marker), func(t *testing.T) {
				if !notAsked(marker, p, missingHold, true) {
					t.Error("the missing hold is said to be asked, want not")
				}
				if notAsked(marker, p, missingHold, false) {
					t.Error("with the mirror or the hosted-tenant hold on, the missing hold is said not to be asked")
				}
				for _, h := range holds[1:] {
					if notAsked(marker, p, h, true) {
						t.Errorf("a hold %s (%s) is said not to be asked", h.State, h.Reason)
					}
				}
				for _, now := range []time.Time{classifyAt, classifyAt.AddDate(1, 0, 0)} {
					if differ, asked := byTheHold(marker, p, now); differ != 0 || asked == 0 {
						t.Errorf("at %s the hold decides %d of %d new requests, want none", now, differ, asked)
					}
				}
			})
		}
	}
	for name, p := range map[string]*dm.Policy{"a cutoff in force": cutoff(-time.Hour), "a cutoff still to come": cutoff(time.Hour), "no policy taken": nil} {
		if notAsked(dm.MigrationDirectEnabled, p, missingHold, true) {
			t.Errorf("%s: the missing hold is said not to be asked", name)
		}
	}
	for at, asked := range map[time.Duration]time.Duration{-time.Hour: 0, time.Minute: 2 * time.Minute} {
		if differ, _ := byTheHold(dm.MigrationDirectEnabled, cutoff(at), classifyAt.Add(asked)); differ == 0 {
			t.Errorf("a cutoff from %s, asked at %s: the hold decides no request, so this test compares nothing", at, asked)
		}
	}
}

// TestACutoffDroppedLeavesAnAdmittedBodyAskingTheHold: a body admitted under
// a cutoff keeps the library hold's epoch it was admitted at, so once a
// policy drops the cutoff and the hold is missing its next write is cut,
// where a new request is served without the hold: what the doctors' line
// says is of new requests alone.
func TestACutoffDroppedLeavesAnAdmittedBodyAskingTheHold(t *testing.T) {
	f := directmediafake.NewFacts(classifyAt, eligibleSnapshot(classifyAt, 7))
	g, _ := guardOver(f)
	admitted := directmediafake.NewConn(f)
	d, body, end := g.Admit(admitted, getFrom(), original, nil)
	if d != (dm.Decision{Class: dm.ClassEligible, Epoch: 7}) || body == nil {
		t.Fatalf("under the cutoff the request is %+v", d)
	}
	if v := writeOnce(body, []byte("before")); v != nil {
		t.Fatalf("a write under the active hold ended %v", v)
	}
	dropped := directmediafake.Migrated(classifyAt, directmediafake.Policy(classifyAt, 43), missingHold)
	if !dropped.HoldNotAsked(true) {
		t.Error("with the cutoff dropped the missing hold is said to be asked by new requests")
	}
	f.Publish(dropped)
	if v := writeOnce(body, []byte("after")); v != http.ErrAbortHandler || string(admitted.Body()) != "before" {
		t.Errorf("the body admitted at epoch 7 wrote %q and ended %v, want the cut", admitted.Body(), v)
	}
	end()
	fresh := directmediafake.NewConn(f)
	d, body, end = g.Admit(fresh, getFrom(), original, nil)
	if d != (dm.Decision{Class: dm.ClassPreCutoff}) || body == nil {
		t.Fatalf("a new request is %+v, want it served before any cutoff", d)
	}
	if v := writeOnce(body, []byte("fresh")); v != nil || string(fresh.Body()) != "fresh" {
		t.Errorf("the new request's body wrote %q and ended %v", fresh.Body(), v)
	}
	end()
}
