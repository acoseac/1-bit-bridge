package enrich

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/ctxerr"
	"github.com/acoseac/1-bit-bridge/internal/enrichgate"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// The portrait lookups a stamp could not make, kept on their rows and made
// once Deezer can answer (backlog B761; the store's half is manifest's
// deezer_pending.go). Every caller of a lookup, the text path, the
// fingerprint path and a turn's page of kept lookups, decides it by one rule
// (portrait), and shares one retry account per artist and name.

// defaultPortraitPageLimit is how many rows' kept lookups a turn reads.
const defaultPortraitPageLimit = 50

// portraitOutcome is what one lookup came to.
type portraitOutcome int

const (
	// portraitNone: nothing was asked (no Deezer client, no MBID, a blank
	// name, a store fault before the request); a kept lookup stays kept.
	portraitNone portraitOutcome = iota
	// portraitHeld: the artist's portrait is cached, fetched now or before.
	portraitHeld
	// portraitSettled: the name is done: Deezer answered no portrait, or its
	// account ended it. Its row keeps it for Retry missing to reopen.
	portraitSettled
	// portraitKept: the lookup waits, refused by the Deezer switch, held by
	// its backoff, or failed.
	portraitKept
	// portraitStopped: enrich.enabled refused it, or the context ended; no
	// attempt is spent and nothing is written of it.
	portraitStopped
)

var (
	// errPortraitBlank, errPortraitWaiting and errPortraitDone are
	// ensureArtistImageCached's answers for a lookup it makes no request
	// for: a blank name, a name whose backoff holds, a name done for good.
	errPortraitBlank   = errors.New("artist image: a blank name asks for nothing")
	errPortraitWaiting = errors.New("artist image: the name waits out its backoff")
	errPortraitDone    = errors.New("artist image: the name is done")
	// errPortraitLocal marks a failure of this host's cache, never Deezer's
	// answer: charged once a name is due while both switches are on, it is
	// retried with the backoff and never ends a name.
	errPortraitLocal = errors.New("the local cache")
	// errNotAnImage is writeArtworkAtomicStream's refusal of a body that is
	// no recognised image: an upstream's answer, never this host's.
	errNotAnImage = errors.New("artwork body is not a recognised image")
)

// portraitName is a name a lookup is made by, trimmed, with its key.
func portraitName(name string) manifest.PortraitName {
	return manifest.PortraitName{Name: strings.TrimSpace(name), Key: artistNameKey(name)}
}

// clock is the time a lookup's account is read and written at.
func (e *Enricher) clock() time.Time {
	if e.now != nil {
		return e.now()
	}
	return time.Now()
}

// SetClockForTest makes now the enricher's clock for its lookups' accounts.
// Call it before Run starts; production code never calls it.
func (e *Enricher) SetClockForTest(now func() time.Time) { e.now = now }

// SetOnIdleForTest makes fn hear Run begin each wait between its turns, and
// SetOnWakeForTest a wake notification end one. Call them before Run
// starts; production code never calls them.
func (e *Enricher) SetOnIdleForTest(fn func()) { e.onIdle = fn }

// SetOnWakeForTest: see SetOnIdleForTest.
func (e *Enricher) SetOnWakeForTest(fn func()) { e.onWake = fn }

// TurnForTest runs one of Run's turns on ctx. Production code never calls it.
func (e *Enricher) TurnForTest(ctx context.Context) { e.turn(ctx) }

// WithWake attaches the source of the channel whose close ends Run's wait
// between turns: serve's is the live config's Changed, so a save that turns
// a switch on starts a turn at once. Run takes the channel before it reads
// the switches, so a save between the two still wakes it. Nil waits out the
// poll alone.
func (e *Enricher) WithWake(f func() <-chan struct{}) *Enricher {
	e.wake = f
	return e
}

// idle waits d, or until the wake channel closes; false once ctx ends.
func (e *Enricher) idle(ctx context.Context, d time.Duration, wake <-chan struct{}) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
	case <-wake:
		if e.onWake != nil {
			e.onWake()
		}
	}
	return true
}

// turn is one of Run's turns: an ordinary batch, then, while both switches
// are on, one page of kept lookups, whatever the batch found. It returns how
// long Run waits after it: the batch's pause, or the short one while the
// page settled something, so the pages that follow come at once.
func (e *Enricher) turn(ctx context.Context) time.Duration {
	pause := e.runBatch(ctx)
	if ctx.Err() == nil && e.deezer != nil && e.on() && e.deezerOn() && e.runPortraits(ctx) && pause > interBatchPause {
		pause = interBatchPause
	}
	return pause
}

// portrait looks mbid's portrait up by n, by the rule every caller shares:
// the cache first, then the Deezer switch, then the name's account, and only
// then Deezer, whose answer, or failure, the account then records.
func (e *Enricher) portrait(ctx context.Context, mbid string, n manifest.PortraitName) (portraitOutcome, error) {
	if e.deezer == nil || !isValidMBID(mbid) {
		return portraitNone, nil
	}
	found, err := e.ensureArtistImageCached(ctx, mbid, n.Name)
	at := e.clock()
	switch {
	case err == nil && found:
		e.recordAnswer(ctx, mbid, n.Key, true, at)
		return portraitHeld, nil
	case errors.Is(err, errPortraitBlank):
		return portraitNone, nil
	case errors.Is(err, errDeezerOff), errors.Is(err, errPortraitWaiting):
		return portraitKept, nil
	case errors.Is(err, errPortraitDone):
		return portraitSettled, nil
	case enrichgate.Refused(err) != nil:
		return portraitStopped, enrichgate.Refused(err)
	case ctx.Err() != nil:
		return portraitStopped, ctx.Err()
	case err == nil, errors.Is(err, errNotFound):
		// The answer ends the name: in its account, or, with no store, in
		// the negative cache for the process's life.
		if e.store == nil {
			e.deezerNegCache.Set(mbid+"\x00"+n.Key, struct{}{})
		}
		e.recordAnswer(ctx, mbid, n.Key, false, at)
		return portraitSettled, nil
	}
	e.logUpstream(upstreamDeezer, "artist image", err, "mbid", mbid)
	// This host's cache is charged once a nonblank name is due while both
	// switches are on: a sibling at the same instant, or a lookup the
	// switches would not send, spends no attempt.
	local := errors.Is(err, errPortraitLocal)
	if e.store == nil || local && (n.Key == "" || !e.on() || !e.deezerOn() || e.portraitDue(ctx, mbid, n.Name) != nil) {
		return portraitKept, err
	}
	// A failure no wait changes counts toward ending the name; a transient
	// one, an answer Deezer did not complete, or this host's cache, only
	// backs it off.
	eligible := !local && !IsTransient(err) && !errors.Is(err, errDeezerIncomplete)
	a, rerr := e.store.RecordPortraitFailure(ctx, mbid, n.Key, at, eligible)
	if e.recordPortrait(ctx, rerr); rerr == nil && a.Terminal {
		return portraitSettled, err
	}
	return portraitKept, err
}

// recordAnswer records Deezer's answer in the name's account; an enricher
// built with no store keeps none.
func (e *Enricher) recordAnswer(ctx context.Context, mbid, key string, held bool, at time.Time) {
	if e.store != nil {
		e.recordPortrait(ctx, e.store.RecordPortraitAnswer(ctx, mbid, key, held, at))
	}
}

// recordPortrait logs a failed write of a lookup's account.
func (e *Enricher) recordPortrait(ctx context.Context, err error) {
	if failure := ctxerr.WithoutCancellation(ctx, err); failure != nil {
		logger.Error("record artist image lookup", "err", failure)
	}
}

// portraitDue is the gate before a lookup's first request: the name done in
// its account, or still waiting out its backoff; with no store, done in this
// process. A missing account is due.
func (e *Enricher) portraitDue(ctx context.Context, mbid, name string) error {
	key := artistNameKey(name)
	if e.store == nil {
		if e.deezerNegCache.Has(mbid + "\x00" + key) {
			return errPortraitDone
		}
		return nil
	}
	a, err := e.store.PortraitAttemptOf(ctx, mbid, key)
	switch {
	case err != nil:
		return errors.Join(errPortraitWaiting, err)
	case a.Terminal:
		return errPortraitDone
	case a.NextAt.After(e.clock()):
		return errPortraitWaiting
	}
	return nil
}

// notePortrait tells t's stamp what its lookup of mbid by n came to. A name
// its account ended stays on the row, read by no turn or probe until Retry
// missing reopens it.
func notePortrait(t *manifest.Track, mbid string, n manifest.PortraitName, o portraitOutcome) {
	switch o {
	case portraitHeld:
		t.HoldPortrait(mbid)
	case portraitSettled, portraitKept:
		t.DeferPortrait(mbid, n)
	}
}

// runPortraits takes one page of the rows that keep lookups and asks each of
// their names that is due, each artist and name once a page, then leaves a
// row whose artist's portrait is held with no claim, at the version it was
// read at; a name that ends stays on its row, which no later page reads for
// it. It moves neither enriched_at nor indexed_at, and reports whether it
// settled a row. It runs on enrich.enabled's context, and Deezer's switch
// refuses each request as an ordinary pass's.
func (e *Enricher) runPortraits(ctx context.Context) (progressed bool) {
	ctx, release := enrichgate.CancelWhenOff(ctx, e.on, e.switchEvery)
	defer release()
	limit := e.PortraitPageLimit
	if limit <= 0 {
		limit = defaultPortraitPageLimit
	}
	page, err := e.store.DeferredPortraitPage(ctx, e.clock(), limit)
	if failure := ctxerr.WithoutCancellation(ctx, err); failure != nil {
		logger.Error("list deferred artist images", "err", failure)
	}
	seen := map[string]portraitOutcome{}
	for _, d := range page {
		held := seen[d.MBID] == portraitHeld
		for _, n := range d.Names {
			o, ok := seen[d.MBID+"\x00"+n.Key]
			if !ok && !held {
				if o, _ = e.portrait(ctx, d.MBID, n); o == portraitStopped {
					return progressed
				}
				seen[d.MBID+"\x00"+n.Key] = o
			}
			if o == portraitHeld {
				held, seen[d.MBID] = true, portraitHeld
			}
		}
		if held {
			progressed = true
			e.recordPortrait(ctx, e.store.SettleDeferredPortrait(ctx, d, nil))
		}
	}
	return progressed
}
