//go:build linux

package directmedia

import (
	"testing"
	"time"
)

// TestEachPollPublishesTheHoldTrailWithTheHoldItJudges: the library hold's
// trail (B1004 PR 3h) through the real reader, in the snapshot each poll
// publishes beside the hold it judges: Seq moves at every poll; a file
// taken begins a run where the run was broken, where its epoch is more than
// one above the last file taken's, or where the last confirmation had
// expired before it, its own or its file's validUntil; a placement and a
// release at the next epochs, a heartbeat and a poll that finds the same
// file keep the run; a hold an export may not be written under (a stronger
// hold, one that cannot be read, deleting) breaks it; a snapshot kept as it
// was leaves it as it is.
func TestEachPollPublishesTheHoldTrailWithTheHoldItJudges(t *testing.T) {
	f, c := newFixture(t), newClock()
	r := f.reader(c, false)
	if s := r.Snapshot(); s.HoldTrail != (HoldTrail{}) {
		t.Fatalf("the reader's first snapshot carries the trail %+v", s.HoldTrail)
	}
	v := int64(0)
	put := func(state HoldState, epoch int64, reasons ...string) func() {
		return func() {
			v++
			f.putJSON(HoldFile, holdDoc(c.Now(), v, state, reasons, epoch))
		}
	}
	step := func(name string, want HoldTrail, state HoldState, epoch int64, change ...func()) {
		t.Helper()
		c.advance(2 * time.Second)
		for _, ch := range change {
			ch()
		}
		s := r.Poll()
		if s.HoldTrail != want || s.Hold.State != state || s.Hold.Epoch != epoch {
			t.Errorf("%s: the trail %+v beside a hold %s at %d, want %+v beside %s at %d",
				name, s.HoldTrail, s.Hold.State, s.Hold.Epoch, want, state, epoch)
		}
		if got := r.Snapshot(); got != s {
			t.Errorf("%s: the snapshot the poll answered is not the one it published", name)
		}
	}
	step("the first file taken begins a run", HoldTrail{1, 1}, HoldActive, 1, put(HoldActive, 1))
	step("a heartbeat keeps it", HoldTrail{2, 1}, HoldActive, 1, put(HoldActive, 1))
	step("a poll that finds the same file keeps it", HoldTrail{3, 1}, HoldActive, 1)
	step("a lapse placed at the next epoch keeps it", HoldTrail{4, 1}, HoldHeld, 2, put(HoldHeld, 2, "lapsed"))
	step("its release at the next keeps it", HoldTrail{5, 1}, HoldActive, 3, put(HoldActive, 3))
	step("a placement and a release no poll saw begin a run", HoldTrail{6, 6}, HoldActive, 5,
		put(HoldHeld, 4, "fair_use"), put(HoldActive, 5))
	step("a stronger hold breaks it", HoldTrail{7, 0}, HoldHeld, 6, put(HoldHeld, 6, "fair_use", "lapsed"))
	step("a lapse alone after it begins a run", HoldTrail{8, 8}, HoldHeld, 7, put(HoldHeld, 7, "lapsed"))
	step("a hold that cannot be read breaks it", HoldTrail{9, 0}, HoldUnknown, 0, func() { f.remove(HoldFile) })
	step("the same hold read again begins a run", HoldTrail{10, 10}, HoldHeld, 7, put(HoldHeld, 7, "lapsed"))
	lower := func() { f.putJSON(HoldFile, holdDoc(c.Now(), 1, HoldHeld, []string{"lapsed"}, 7)) }
	step("a lower version kept leaves it", HoldTrail{11, 10}, HoldHeld, 7, lower)
	step("kept again, its confirmation aging, leaves it", HoldTrail{12, 10}, HoldHeld, 7)
	step("a file taken once the kept confirmation had expired begins a run", HoldTrail{13, 13}, HoldHeld, 7,
		put(HoldHeld, 7, "lapsed"))
	step("a file valid for one second more keeps it", HoldTrail{14, 13}, HoldHeld, 7, func() {
		v++
		d := holdDoc(c.Now(), v, HoldHeld, []string{"lapsed"}, 7)
		d["validUntil"] = ts(c.Now().Add(time.Second))
		f.putJSON(HoldFile, d)
	})
	step("a heartbeat taken past the last file's validUntil begins a run", HoldTrail{15, 15}, HoldHeld, 7,
		put(HoldHeld, 7, "lapsed"))
	step("deleting breaks it", HoldTrail{16, 0}, HoldDeleting, 8, put(HoldDeleting, 8))
	step("a file that leaves deleting leaves it broken", HoldTrail{17, 0}, HoldDeleting, 8, put(HoldActive, 9))
}
