package cloudcopy

import (
	"errors"

	"github.com/acoseac/1-bit-bridge/internal/auth"
)

// ErrNotYours: a phone asks for what is another's while the one place for a sign-in is taken.
// It is the one answer to all of it, given before anything else is looked at, so that nobody
// learns from a refusal whether what they named is there.
var ErrNotYours = errors.New("cloudcopy: the sign-in is another's")

// Caller is who reads or presses: this bridge's own console, or a paired phone. The zero value
// is neither, and may do nothing.
type Caller struct {
	console bool
	phone   pairing
}

// Console is the bridge's own console, which may read and press everything, but reads no code
// that a phone asked for.
func Console() Caller { return Caller{console: true} }

// Phone is the phone whose pairing is called id. Whoever let its request in has proven that:
// nothing that the phone says of itself is taken for it.
func Phone(id string) (Caller, error) {
	if !auth.IsPairingID(id) {
		return Caller{}, errors.New("cloudcopy: not the id of a pairing")
	}
	return Caller{phone: pairing(id)}, nil
}

// free reports whether the one place for a sign-in is free, for a caller that holds mu:
// nothing is left of the last one, and the disk has that. A place that is free has no owner.
func (j *Job) free() bool { return j.rec.step == stepNone && j.saved }

// may is nil where by may read and press, for a caller that holds mu: the console always, a
// phone while the place is free or taken by a sign-in of its own. A file that cannot be read
// does not say whose it is, and is nobody's.
func (j *Job) may(by Caller) error {
	switch {
	case j.broken != "":
		return ErrUnavailable
	case by.console, by.phone != "" && (j.free() || by.phone == j.rec.byToken):
		return nil
	}
	return ErrNotYours
}

// allows is may for a caller that does not hold mu. What it allowed is asked again in the turn
// of the lock in which something is read or changed.
func (j *Job) allows(by Caller) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.may(by)
}

// shows reports whether by hears of what was made under the sign-in called grant, for a caller
// that holds mu and has asked may. The plans and the copy outlive their sign-in: the console
// still reads what came of them, a phone nothing but what is of the one that runs.
func (j *Job) shows(by Caller, grant string) bool {
	lib, ok := j.library()
	return by.console || ok && lib.Grant == grant
}

// back comes once a call has waited, or has read the plan's database, and before it takes mu
// again: the sign-in can be another's by then.
func (j *Job) back() {
	j.mu.Lock()
	back := j.plans.seams.back
	j.mu.Unlock()
	back()
}
