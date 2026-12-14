package main

import (
	"context"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/admin"
	"github.com/acoseac/1-bit-bridge/internal/player/engine"
)

// The console and the seek within DSD played native or as DoP (B1275): the
// state offers the seek on such a track as on PCM and not on DSD the player
// converts, its seek command is the engine's SeekAbsolute, and the handover
// stays as it was: a move to the browser hands over no position within DSD,
// and a move to the bridge seeks PCM alone.

// ctlNativeMinute is a minute of DSD64 the stand-in reports played native or
// as DoP: one bit, codec DSD, its frames bits at the one-bit rate.
var ctlNativeMinute = engine.Details{Frames: 2822400 * 60, RateHz: 2822400, Bits: 1, Channels: 2, Codec: "DSD", Lossless: true}

// lastSession is the stand-in's last session, its first occurrence and the
// events it reports through.
func (r *ctlRig) lastSession() (engine.SessionID, engine.OccurrenceID, engine.Events) {
	r.standIn.mu.Lock()
	defer r.standIn.mu.Unlock()
	req := r.standIn.starts[len(r.standIn.starts)-1]
	return req.Session, req.First.ID, req.Events
}

// lastStart is the stand-in's last StartRequest.
func (r *ctlRig) lastStart() engine.StartRequest {
	r.standIn.mu.Lock()
	defer r.standIn.mu.Unlock()
	return r.standIn.starts[len(r.standIn.starts)-1]
}

// TestSeekableTrackIsTheEnginesKinds pins seekableTrack, which the state's
// seek and the handover read: the engine's TimeSeek of the track's kind
// (engine.KindOf), content of known length and rate.
func TestSeekableTrackIsTheEnginesKinds(t *testing.T) {
	for _, c := range []struct {
		name string
		t    engine.Track
		want bool
	}{
		{"PCM", engine.Track{HasDetails: true, Details: engine.Details{Frames: 1, RateHz: 44100, Bits: 16, Codec: "FLAC"}}, true},
		{"DSD played native or as DoP", engine.Track{HasDetails: true, Details: ctlNativeMinute}, true},
		{"DSD converted to PCM", engine.Track{HasDetails: true, Details: engine.Details{Frames: 1, RateHz: 176400, Bits: 24, Codec: "DSD"}}, false},
		{"no length", engine.Track{HasDetails: true, Details: engine.Details{RateHz: 44100, Bits: 16, Codec: "FLAC"}}, false},
		{"no rate", engine.Track{HasDetails: true, Details: engine.Details{Frames: 1, Bits: 16, Codec: "FLAC"}}, false},
		{"nothing reported", engine.Track{}, false},
	} {
		if got := seekableTrack(c.t); got != c.want {
			t.Errorf("%s: seekable %v, want %v", c.name, got, c.want)
		}
	}
}

// TestTheConsoleSeeksNativeAndDoPAndNotConvertedDSD pins the state's seek on
// a track heard: true for DSD played native (its Details) and as DoP (its
// plan beside them), false for DSD converted to PCM; and on a native track
// the console's seek command is the engine's SeekAbsolute, whose session at
// the target starts from the target's bit, marked DSD at the one-bit rate.
func TestTheConsoleSeeksNativeAndDoPAndNotConvertedDSD(t *testing.T) {
	converted := engine.Details{Frames: 176400 * 60, RateHz: 176400, Bits: 24, Channels: 2, Codec: "DSD"}
	dop := engine.NativePlan{Tuple: engine.NativeTuple{Transport: "dop", Format: "S32_LE", BitRate: 2822400}, PolicyID: "dop-64"}
	for _, c := range []struct {
		name string
		d    engine.Details
		plan *engine.NativePlan
		seek bool
	}{{"native", ctlNativeMinute, nil, true}, {"dop", ctlNativeMinute, &dop, true}, {"converted", converted, nil, false}} {
		t.Run(c.name, func(t *testing.T) {
			d := c.d
			r := newCtlRig(t, ctlOptions{details: &d})
			wantRecord(t, "a replace that plays", r.replace(r.paths(), 0, 0, true), admin.PlayerOpDone, "", "")
			sid, oid, ev := r.lastSession()
			if c.plan != nil {
				ev.(engine.NativePlanEvents).NativePlan(sid, oid, *c.plan)
			}
			// A position after the plan: the engine handles the events in order.
			ev.Position(sid, engine.Position{Occurrence: oid, Frames: 3 * int64(d.RateHz), RateHz: d.RateHz})
			r.await("three seconds heard", func(s *engine.Snapshot) bool { return s.Position().Frames == 3*int64(d.RateHz) })
			if st := stateOf(t, r.c.Now(context.Background())); st.Seek != c.seek {
				t.Fatalf("the state's seek on %s heard: %v, want %v", c.name, st.Seek, c.seek)
			}
			if !c.seek {
				return
			}
			wantRecord(t, "the console's seek", r.command(admin.PlayerCmdSeek, func(pc *admin.PlayerCommand) { pc.Seconds = 10 }), admin.PlayerOpDone, "", "")
			if s := r.lastStart(); s.First.ID != oid || s.From != 10*2822400 || s.Seek != (engine.SeekMark{Kind: engine.KindDSD, RateHz: 2822400}) {
				t.Fatalf("the console's seek started %d from %d marked %+v; want %d from %d, DSD at its rate", s.First.ID, s.From, s.Seek, oid, 10*2822400)
			}
		})
	}
}

// TestANativeTrackHeardHandsOverNoPosition pins the handover to the browser
// as it was (B1275): a PCM track heard five seconds in hands over its
// position, and a native one, which the bridge's player now seeks, hands over
// none, the browser playing no DSD.
func TestANativeTrackHeardHandsOverNoPosition(t *testing.T) {
	for _, c := range []struct {
		name string
		d    *engine.Details
		want float64
	}{{"pcm", nil, 5}, {"native", &ctlNativeMinute, 0}} {
		t.Run(c.name, func(t *testing.T) {
			r := newCtlRig(t, ctlOptions{details: c.d})
			wantRecord(t, "a replace that plays", r.replace(r.paths(), 0, 0, true), admin.PlayerOpDone, "", "")
			sid, oid, ev := r.lastSession()
			rate := 44100
			if c.d != nil {
				rate = c.d.RateHz
			}
			ev.Position(sid, engine.Position{Occurrence: oid, Frames: 5 * int64(rate), RateHz: rate})
			r.await("five seconds heard", func(s *engine.Snapshot) bool { return s.Position().Frames == 5*int64(rate) })
			sw := wantRecord(t, "the switch-out", r.switchOut(true), admin.PlayerOpDone, "", "")
			if sw.Handover == nil || sw.Handover.Position != c.want {
				t.Fatalf("the handover of a %s track five seconds in: %+v, want position %v", c.name, sw.Handover, c.want)
			}
		})
	}
}

// TestAPCMRowOverNativeDetailsStartsFromItsStart pins the handover from the
// browser as it was (B1275): a library row that says PCM, over content the
// backend reports as native DSD, sent with a position, is not positioned there
// (engine.StartFrame's kind check, PCM alone): its record says seek_unsupported,
// and the track plays from its start.
func TestAPCMRowOverNativeDetailsStartsFromItsStart(t *testing.T) {
	r := newCtlRig(t, ctlOptions{details: &ctlNativeMinute})
	rec := wantRecord(t, "a replace with a position", r.replace(r.paths(), 0, 30, true), admin.PlayerOpDone, "", "")
	if rec.Seek != "seek_unsupported" {
		t.Errorf("a PCM row over native DSD with a position: seek %q, want seek_unsupported", rec.Seek)
	}
	if s := r.lastStart(); s.From != 0 {
		t.Errorf("the track started from %d, want its start", s.From)
	}
}
