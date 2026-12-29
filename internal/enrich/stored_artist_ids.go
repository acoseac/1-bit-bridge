package enrich

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/ctxerr"
	"github.com/acoseac/1-bit-bridge/internal/enrichgate"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// Artist ids the old lookup stored wrong, looked up once more (backlog B1911b).
//
// Until backlog B1825 the lookup of a performer MusicBrainz did not know went on to
// the album artist, and stored that artist's id on the performer's tracks. A finished
// row is not looked up again, so the id stayed, and the app shows the album artist's
// picture and biography on the performer's page. Once per library, when the enricher
// has nothing else to do, this pass takes the rows whose id the library itself proves
// is the album artist's (librarycat.WrongArtistIDs, by the web player's own evidence),
// asks for each performer again, and stamps the row with the answer: the performer's
// own id, or none.
//
// A row is stamped after the answer and never queued before it. A crash or a switch in
// between leaves it as it was, and the closed set of functions that reset enriched_at
// stays closed. MarkEnriched moves indexed_at, so a phone gets the row with its next
// sync, where a finished row with no artist id is a valid answer. The same stamp says
// which id the row lost (Track.ArtistMBIDWithdrawn): the app keeps one id for an artist,
// and a row that only arrives without one cannot tell it that the old one was wrong.
//
// Only an answer changes a row: an id, or a list in which nobody is the performer. After a
// search that failed the row keeps its id, and the library gets no mark, so a later pass
// asks again. A name MusicBrainz refuses (HTTP 400) keeps its id too, but every search for
// it ends so, and it does not keep the library from its mark (settled). One name is asked
// for once in a pass, so three searches that fail in a row are three names.
//
// Accepted: a performer who is the album artist under a name the comparison does not
// match (a former name, initials) loses the right id where the lookup does not find it
// again. The app then shows no picture, which is better than another person's. And a
// scan that read a row before its correction and writes it after can bring the old id
// back; the web player leaves that one out all the same.

// storedArtistIDsMark is the scan_state key that says a library's wrong artist ids were
// looked up again. Its value is when, for whoever reads the table.
const storedArtistIDsMark = "stored_artist_ids_v1"

const (
	// storedIDBatch is how many rows a turn takes before it asks for new files again.
	storedIDBatch = 20
	// storedIDFailures is how many failures in a row end the pass: the upstream is
	// down.
	storedIDFailures = 3
	// storedIDRetry is how long after a pass that left the library unmarked the next
	// one begins.
	storedIDRetry = time.Hour
)

// StoredArtistID is a finished row whose stored artist id is another artist's:
// its path, the version it was listed at (indexed_at) and that id.
type StoredArtistID struct {
	Path       string
	IndexedAt  int64
	ArtistMBID string
}

// storedIDPass is the pass and what it keeps between turns. The enricher's goroutine
// alone reads and writes it.
type storedIDPass struct {
	list     func(context.Context) ([]StoredArtistID, error)
	scanning func() bool

	asked     bool      // the mark was read, once per process
	done      bool      // the library is marked
	notBefore time.Time // when the next pass may begin
	// searched is how the searches that gave no id ended, by artistCacheKey, so that one
	// name is asked for once in a pass. It outlives a list that is thrown away and a stop,
	// and goes when the pass ends.
	searched map[string]storedIDSearch
	// answered is the addresses that answered a search the pass sent (settled). It
	// outlives the pass too, and goes with the process.
	answered map[string]bool

	storedIDList
}

// storedIDSearch is how a search that gave no id ended. The zero value is no answer.
type storedIDSearch struct {
	nobody    bool   // MusicBrainz knows no such artist, or there is nothing to ask for
	refusedBy string // the address that refused the name itself, with HTTP 400
}

// storedIDList is the rows a pass works through and what came of them.
type storedIDList struct {
	rows []StoredArtistID // not reached yet

	listed, another, cleared, confirmed int

	failures  int      // in a row
	unsettled bool     // a row had no answer, had moved or was not written: no mark
	refusedBy []string // the address that refused the name, for each such row
}

// WithStoredArtistIDs attaches the pass over the artist ids the old lookup stored
// wrong: list finds the rows, and the pass waits while scanning says that a scan is
// running. Without it there is no pass. Call it before Run starts.
func (e *Enricher) WithStoredArtistIDs(list func(context.Context) ([]StoredArtistID, error), scanning func() bool) *Enricher {
	e.storedIDs = &storedIDPass{list: list, scanning: scanning, searched: map[string]storedIDSearch{}, answered: map[string]bool{}}
	return e
}

// drop ends the list, finished or thrown away, with the pass's one line about it.
func (p *storedIDPass) drop() {
	if p == nil || p.listed == 0 {
		return
	}
	logger.Info("stored artist ids looked up again", "listed", p.listed, "another", p.another, "cleared", p.cleared,
		"confirmed", p.confirmed, "left", p.listed-p.another-p.cleared-p.confirmed)
	p.storedIDList = storedIDList{}
}

// correctStoredIDs is the pass's turn, which runBatch gives it once no ordinary row is
// waiting. It returns how long Run waits before the next.
func (e *Enricher) correctStoredIDs(ctx context.Context) time.Duration {
	p := e.storedIDs
	if p == nil || p.done || e.clock().Before(p.notBefore) {
		return e.PollInterval
	}
	if p.scanning() {
		p.drop()
		return e.PollInterval
	}
	err := e.listStoredIDs(ctx, p)
	for n := 0; err == nil && len(p.rows) > 0 && p.failures < storedIDFailures; n++ {
		if n == storedIDBatch {
			return interBatchPause
		}
		row := p.rows[0]
		p.rows = p.rows[1:]
		err = p.note(ctx, row.Path, e.correctStoredID(ctx, p, row))
	}
	if err == nil && !p.done && e.settled(p) {
		err = e.store.SetScanState(ctx, storedArtistIDsMark, e.clock().UTC().Format(time.RFC3339))
		p.done = err == nil
	}
	p.drop()
	if err != nil {
		if stopsPass(ctx, err) {
			return e.PollInterval // the next idle turn goes on, with a new list
		}
		logger.Error("correct stored artist ids", "err", ctxerr.WithoutCancellation(ctx, err))
	}
	clear(p.searched)
	p.notBefore = e.clock().Add(storedIDRetry)
	return e.PollInterval
}

// settled reports whether every row of the list is done with. A refused name is done with
// only beside an answer to the pass from the address that refused it, while that address
// is the one configured: a wrong address can refuse every name, and the address can change
// while the bridge runs.
func (e *Enricher) settled(p *storedIDPass) bool {
	return !p.unsettled && !slices.ContainsFunc(p.refusedBy, func(at string) bool {
		return !p.answered[at] || at != e.mb.resolveBase().root
	})
}

// listStoredIDs makes a list where the pass has none and the library is not marked. It
// leaves out the rows a fingerprint matched: it may have named the artist, and a lookup
// by name could lose a right id.
func (e *Enricher) listStoredIDs(ctx context.Context, p *storedIDPass) error {
	if !p.asked {
		mark, err := e.store.GetScanState(ctx, storedArtistIDsMark)
		if err != nil {
			return err
		}
		p.asked, p.done = true, mark != ""
	}
	if p.done || len(p.rows) > 0 {
		return nil
	}
	rows, err := p.list(ctx)
	if err != nil {
		return err
	}
	matched, err := e.store.AcoustIDMatchedPaths(ctx)
	if err != nil {
		return err
	}
	p.rows = slices.DeleteFunc(rows, func(r StoredArtistID) bool {
		_, ok := matched[r.Path]
		return ok
	})
	p.listed = len(p.rows)
	return nil
}

// correctStoredID looks the performer of one listed row up again and stamps the row
// with the answer. Nil is a row with its answer, or one that keeps its id because there is
// none, which it notes for the end of the list.
func (e *Enricher) correctStoredID(ctx context.Context, p *storedIDPass, row StoredArtistID) error {
	t, err := e.store.FinishedTrack(ctx, row.Path, row.IndexedAt)
	if err != nil {
		return err
	}
	if t == nil || t.ArtistMBID != row.ArtistMBID {
		return manifest.ErrTrackChanged
	}
	t.ArtistMBID = "" // on this copy alone: the row keeps its id until the answer is here
	asked, end, err := e.lookUpAgain(ctx, p, t)
	switch {
	case err != nil:
		return err
	case t.ArtistMBID == "" && end.refusedBy != "":
		// Whether that settles the row is decided at the end of the list (settled).
		p.refusedBy = append(p.refusedBy, end.refusedBy)
	case t.ArtistMBID == "" && !end.nobody:
		// No answer. The search has logged why, and its further rows count no failure.
		p.unsettled = true
		if asked {
			p.failures++
		}
		return nil
	case strings.EqualFold(t.ArtistMBID, row.ArtistMBID):
		p.confirmed++
	default:
		if err := e.stampAnswer(ctx, p, t, row.ArtistMBID); err != nil {
			return err
		}
	}
	if asked {
		p.failures = 0
	}
	return nil
}

// lookUpAgain is today's lookup of t's performer. It sets t's id, or says how the search
// ended without one. asked is whether this row's lookup sent a request: an id the enricher
// has comes from its cache, and a name the pass has searched for in vain is not asked for
// again. An error is the switch or a shutdown.
func (e *Enricher) lookUpAgain(ctx context.Context, p *storedIDPass, t *manifest.Track) (asked bool, end storedIDSearch, err error) {
	if t.Artist == "" || len(buildArtistLadder(t.Artist, t.AlbumArtist)) == 0 {
		return false, storedIDSearch{nobody: true}, nil
	}
	key := artistCacheKey(t.Artist, t.AlbumArtist)
	cached, _ := e.artistCache.Get(key)
	if was, known := p.searched[key]; known && cached == "" {
		return false, was, nil
	}
	asked = cached == ""
	at := e.mb.resolveBase().root
	err = e.lookUpArtist(ctx, t, true)
	same := at == e.mb.resolveBase().root // else the answer is not known to be that address's
	if asked && same && (err == nil || t.ArtistMBID != "") {
		p.answered[at] = true
	}
	var status *httpError
	switch {
	case enrichgate.Refused(err) != nil:
		return asked, end, err
	case err != nil && ctx.Err() != nil:
		return asked, end, ctx.Err()
	case t.ArtistMBID != "":
		return asked, end, ctx.Err() // a stop during the portrait's half is one too
	case err == nil:
		end.nobody = true
	case errors.Is(err, errNoArtistList):
		// No answer for one of the tag's names, whatever another's was.
	case errors.As(err, &status) && status.StatusCode == http.StatusBadRequest && same:
		end.refusedBy = at
	}
	p.searched[key] = end
	return asked, end, ctx.Err()
}

// stampAnswer writes t, a finished row's copy that has the answer for its artist: an id
// of the performer's own, or none where the search found nobody. withdrawn is the id the
// row was listed with, which the row names as another artist's from then on.
func (e *Enricher) stampAnswer(ctx context.Context, p *storedIDPass, t *manifest.Track, withdrawn string) error {
	counted := &p.another
	if t.ArtistMBID == "" {
		counted = &p.cleared
	}
	t.ArtistMBIDWithdrawn = withdrawn
	if !e.stampAdmitted(ctx) {
		return enrichgate.ErrOff
	}
	if err := e.store.MarkEnriched(ctx, t); err != nil {
		return err
	}
	*counted++
	return nil
}

// note takes what came of the row at path. It returns err where that ends the turn, and
// counts any other: a row that moved, or a read or a write that failed.
func (p *storedIDPass) note(ctx context.Context, path string, err error) error {
	if err == nil || stopsPass(ctx, err) {
		return err
	}
	p.unsettled = true
	if !errors.Is(err, manifest.ErrTrackChanged) {
		p.failures++
		logger.Error("correct stored artist id", "path", path, "err", ctxerr.WithoutCancellation(ctx, err))
	}
	return nil
}

// stopsPass reports whether err, never nil, is the switch or a shutdown, which ends a
// turn and is no failure.
func stopsPass(ctx context.Context, err error) bool {
	return enrichgate.Refused(err) != nil || ctxerr.WithoutCancellation(ctx, err) == nil
}
