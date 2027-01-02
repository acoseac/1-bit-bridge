package cloudcopy

import (
	"context"
	"strings"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// pairedEvery is how often the pairing of a sign-in's phone is looked at, whatever else
// happens: another process can end one, and nobody here is told.
const pairedEvery = 30 * time.Second

// owned reports whether r is a phone's and not over, so that it ends with that phone's pairing.
func (r record) owned() bool {
	return r.byToken != "" && r.step != stepNone && r.step != stepEnding
}

// watch looks at the pairing of the phone that owns the sign-in until ctx ends: when doubt asks
// for it, and every pairedEvery, whatever the other goroutines are at. It reads one file of this
// bridge and asks nobody else.
func (j *Job) watch(ctx context.Context) {
	for ctx.Err() == nil {
		due, stop := j.clock.tick(j.seePairing(ctx))
		select {
		case <-ctx.Done():
		case <-j.doubted:
		case <-due:
		}
		stop()
	}
}

// seePairing looks once, with no lock held, and goes by what it finds unless a press came
// meanwhile. A pairing that is gone ends the sign-in as it is by then, since the service can have
// answered during the look: one that it has ended itself stays as it is. Where the file cannot be
// read nothing ends, and nothing is asked or sent for that phone until it can be (stillPaired). It
// answers how long it is until the next look.
func (j *Job) seePairing(ctx context.Context) time.Duration {
	j.mu.Lock()
	select {
	case <-j.doubted: // this look is what it asked for
	default:
	}
	rec, press, doubts := j.rec, j.press, j.doubts
	j.mu.Unlock()
	if !rec.owned() {
		return idle
	}
	name, there, err := j.paired(ctx, string(rec.byToken))
	if ctx.Err() != nil {
		return idle
	}
	turned := false
	j.settle(press, func() {
		if !j.rec.owned() {
			return // it is over or ends by now, and has no grant that is still to be taken back
		}
		turned = j.blind != (err != nil)
		j.blind, j.looked = err != nil, doubts
		switch {
		case err != nil || there:
			if there {
				j.phone = strings.TrimSpace(name)
			}
			j.heard()
		case j.rec.step == stepAsking: // the service has given nothing yet that could be taken back
			j.pressed(j.rec.none(reasonUnpaired), true)
		default:
			j.pressed(j.rec.ending(reasonUnpaired), false)
		}
	})
	switch {
	case turned && err != nil:
		logger.Warn("cloud copy: "+unreadablePairings.is, "reason", reasonPairings, "cause", fsutil.ErrorWithoutPath(err))
	case turned:
		logger.Info("cloud copy: this bridge can read its paired devices again")
	}
	return pairedEvery
}

// doubt has the pairing looked at before anything more is asked or sent for its phone, for a
// caller that holds mu.
func (j *Job) doubt() {
	if !j.rec.owned() {
		return
	}
	j.doubts++
	select {
	case j.doubted <- struct{}{}:
	default:
	}
}

// heard wakes whoever waits in stillPaired, for a caller that holds mu.
func (j *Job) heard() {
	close(j.known)
	j.known = make(chan struct{})
}

// stillPaired comes back once a look after the last doubt has found the pairing of the phone
// that owns the sign-in, at once where that is the console's or is over, or with ctx's error.
// waits, nil for nobody, hears with no lock held each time that it has to wait for that, and
// whether it does since the file cannot be read.
func (j *Job) stillPaired(ctx context.Context, waits func(blind bool)) error {
	for ctx.Err() == nil {
		j.mu.Lock()
		sure, blind, known := !j.rec.owned() || j.looked == j.doubts && !j.blind, j.blind, j.known
		j.mu.Unlock()
		if sure {
			return nil
		}
		if waits != nil {
			waits(blind)
		}
		select {
		case <-known:
		case <-ctx.Done():
		}
	}
	return ctx.Err()
}
