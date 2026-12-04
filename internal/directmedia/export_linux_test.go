//go:build linux

package directmedia

import (
	"testing"
	"time"
)

// HoldFixture is the state directory's fixture (fixture) for a test outside
// the package: the library hold it writes, and a Reader of it.
type HoldFixture struct{ f *fixture }

// NewHoldFixture is a trusted state directory with no file in it.
func NewHoldFixture(t *testing.T) *HoldFixture { return &HoldFixture{f: newFixture(t)} }

// PutHold writes the library hold at version, issued at now and valid for
// valid, as the control plane replaces it.
func (h *HoldFixture) PutHold(now time.Time, version int64, state HoldState, epoch int64, valid time.Duration, reasons ...string) {
	d := holdDoc(now, version, state, reasons, epoch)
	d["validUntil"] = ts(now.Add(valid))
	h.f.putJSON(HoldFile, d)
}

// RemoveHold takes the library hold's file away.
func (h *HoldFixture) RemoveHold() { h.f.remove(HoldFile) }

// Reader is a Reader of the state directory on clock now, each poll fired
// through polls, as serve makes one under the hosted switch alone.
func (h *HoldFixture) Reader(now func() time.Time, polls *PollSignal) *Reader {
	return New(Config{StateDir: h.f.dir, Owners: h.f.owners, Now: now, Trust: h.f.trust(), Polls: polls})
}
