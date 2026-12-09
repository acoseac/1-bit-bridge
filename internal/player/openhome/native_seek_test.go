package openhome

import (
	"fmt"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/player/engine"
)

// TestConvertedSecondsSeek803 pins the seek's refusals in DSD through the
// SOAP layer (B674, B1275): DSD the player converts to PCM, known by its
// Details (codec DSD at 24 bits), and DoP's plan with no Details reported
// beside it, playing or paused, answer both seeks 803, Seek failed
// (seek_unsupported, seek_unavailable), with no call to the backend (no
// release, no start, nothing of the authorization a start would ask again),
// and nothing a reader sees changed: the transport, the selection, the track
// heard, its position and the generation.
func TestConvertedSecondsSeek803(t *testing.T) {
	converted := engine.Details{Frames: 176400 * 60, RateHz: 176400, Bits: 24, Channels: 2, Codec: "DSD"}
	dop := engine.NativePlan{Tuple: engine.NativeTuple{Transport: "dop", Format: "S32_LE", BitRate: 2822400}, PolicyID: "dop-64"}
	for _, c := range []struct {
		name string
		d    *engine.Details
		plan *engine.NativePlan
	}{{"converted", &converted, nil}, {"a plan without details", nil, &dop}} {
		for _, paused := range []bool{false, true} {
			name := c.name + "/playing"
			if paused {
				name = c.name + "/paused"
			}
			t.Run(name, func(t *testing.T) {
				p := newTestPlayer(t)
				p.available()
				p.add("dsd", nil)
				must(t, "play", p.eng.Play(bg))
				s := p.be.session(t, 1)
				if c.plan != nil {
					s.ev.(engine.NativePlanEvents).NativePlan(s.id, s.first.ID, *c.plan)
				}
				s.hear(s.first.ID, c.d)
				p.heardNow(s.first.ID)
				s.successor(t, 1) // the end named after it: the session's hand-off settled
				s.position(s.first.ID, 5*176400, 176400)
				p.waitSnap("the position", func(sn *engine.Snapshot) bool { return sn.Position().Frames == 5*176400 })
				if paused {
					must(t, "pause", p.eng.Pause(bg))
				}
				before, calls := p.eng.Snapshot(), p.be.callCounts()
				h := p.handler("")
				for _, a := range [][2]string{{"SeekSecondAbsolute", "5"}, {"SeekSecondAbsolute", "0"}, {"SeekSecondRelative", "-1"}, {"SeekSecondRelative", "5"}} {
					if r := invoke(t, h, playlist, a[0], "Value", a[1]); r.fault != 803 || r.description != "Seek failed" {
						t.Fatalf("%s(%s) in %s: fault %d %q, want 803", a[0], a[1], c.name, r.fault, r.description)
					}
				}
				after := p.eng.Snapshot()
				bt, _ := before.Track()
				at, _ := after.Track()
				if after.Generation() != before.Generation() || after.State() != before.State() || after.Selected() != before.Selected() ||
					after.Position() != before.Position() || at.Occurrence != bt.Occurrence || after.TrackCount() != before.TrackCount() {
					t.Errorf("a refused seek changed the engine: %s at %d, position %+v", after.State(), after.Selected(), after.Position())
				}
				if got := p.be.callCounts(); fmt.Sprint(got) != fmt.Sprint(calls) {
					t.Errorf("a refused seek called the backend: %v, was %v", got, calls)
				}
			})
		}
	}
}

// TestANativeSeekWithinTheTrackIsTheEnginesSeek pins the two seconds-seeks in
// DSD played native (its one-bit Details) and as DoP (its plan beside them)
// through the SOAP layer (B1275), as TestASeekWithinTheTrackIsTheEnginesSeek
// pins PCM's: each answers success once the session at the target starts,
// which continues the occurrence heard from the target, a bit of the one-bit
// rate rounded down to a whole byte; the track, TrackCount, Id and Duration
// stay, and Time's Seconds reads the target.
func TestANativeSeekWithinTheTrackIsTheEnginesSeek(t *testing.T) {
	const rate = 2822400
	native := engine.Details{Frames: rate * 60, RateHz: rate, Bits: 1, Channels: 2, Codec: "DSD", Lossless: true}
	dop := engine.NativePlan{Tuple: engine.NativeTuple{Transport: "dop", Format: "S32_LE", BitRate: rate}, PolicyID: "dop-64"}
	for _, plan := range []*engine.NativePlan{nil, &dop} {
		t.Run(map[bool]string{true: "native", false: "dop"}[plan == nil], func(t *testing.T) {
			p := newTestPlayer(t)
			h := p.handler("")
			a := p.add(uriOf(goldenID), nil)
			p.add(uriOf(trackB), nil)
			read(t, h, playlist, "Play")
			s1 := p.be.session(t, 1)
			x := s1.first.ID
			if plan != nil {
				s1.ev.(engine.NativePlanEvents).NativePlan(s1.id, x, *plan)
			}
			s1.hear(x, &native)
			p.heardNow(x)
			// A measured position that is no whole byte.
			s1.position(x, 10*rate+13, rate)
			p.waitSnap("the position measured", func(sn *engine.Snapshot) bool { return sn.Position().Frames == 10*rate+13 })
			if tracks, duration, seconds := timeNow(t, h); tracks != "1" || duration != "60" || seconds != "10" {
				t.Fatalf("before the seek: Time %s, %s, %s; want 1, 60, 10", tracks, duration, seconds)
			}
			read(t, h, playlist, "SeekSecondRelative", "Value", "20")
			s2 := p.be.session(t, 2)
			if s2.first.ID != x || s2.first.Entry != a || s2.from != 30*rate+8 {
				t.Fatalf("a relative seek of 20 s from %d bits started occurrence %d of %d from bit %d; want %d of %d from %d",
					10*rate+13, s2.first.ID, s2.first.Entry, s2.from, x, a, 30*rate+8)
			}
			if tracks, duration, seconds := timeNow(t, h); tracks != "1" || duration != "60" || seconds != "30" || selected(t, h) != u(a) {
				t.Errorf("as the seek answers: Time %s, %s, %s, Id %s; want 1, 60, 30, %d", tracks, duration, seconds, selected(t, h), a)
			}
			s2.hear(x, &native)
			p.waitSnap("the session at the target heard", func(sn *engine.Snapshot) bool { return sn.State() == engine.Playing && !sn.Starting() })
			read(t, h, playlist, "SeekSecondAbsolute", "Value", "45")
			if s3 := p.be.session(t, 3); s3.first.ID != x || s3.from != 45*rate {
				t.Fatalf("an absolute seek to 45 s started %d from %d, want %d from %d", s3.first.ID, s3.from, x, 45*rate)
			}
			if tracks, _, seconds := timeNow(t, h); tracks != "1" || seconds != "45" {
				t.Errorf("after the absolute seek: Time %s tracks at %s s; want 1 at 45", tracks, seconds)
			}
		})
	}
}
