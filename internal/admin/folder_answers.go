// The folder browser's kept answers (backlog B1997).
//
// GET /api/library/browse walks the library's index up to seven times for one
// answer, two thirds of it for the counts behind marks like "Hi-res 3/12", and
// it walked them again at every visit: on a small computer with 22,000 songs
// the first page of Folders took a second each time. The console now keeps the
// last answers, as the bytes it sent, and gives one again while nothing it was
// computed from has changed.
//
// That is asked, never assumed. An answer carries the facts it was computed
// from (folderFacts), and every request reads them afresh, three small reads in
// place of the walks, before one is given. So a write of this process shows in
// the very next answer, and no writer has to know of this file: what it owes is
// a mark a reader can see (manifest.Store.UnmarkedWrites has the rule).

package admin

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/acoseac/1-bit-bridge/internal/ctxerr"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

const (
	// folderPage is how many rows of each kind an answer carries where the
	// request names no number.
	folderPage = 500

	// folderKeepFor is how old an answer may be and still be given without
	// being computed again behind its reader. It is the net for one thing: a
	// write of another process (a `bridge` command run beside the server) that
	// leaves the library's watermark alone. This process's own writes all move
	// a fact.
	folderKeepFor = 30 * time.Second

	// foldersKept answers are kept, none of them past folderBodyMax bytes.
	foldersKept   = 16
	folderBodyMax = 1 << 20
)

// folderQuestion is all of a request that the answer hangs on, and so the key
// an answer is kept under. Whatever else of a request comes to reach the answer
// belongs in here.
type folderQuestion struct {
	path                    string
	first, folders, tracks  bool
	afterFolder, afterTrack string
	limit                   int
}

// folderRoot is what the Folders page asks first: the path alone, no number of
// rows (browsePage in static/player/api.js).
var folderRoot = folderQuestion{first: true, folders: true, tracks: true, limit: folderPage}

// folderFacts is what an answer was computed from: the marks the library's
// writers leave, the settings its counts depend on, and the state of the
// favorites its songs are marked by. The epoch, the watermark, the store's
// counter and the favorites' revision only ever go up, so two equal readings
// mean that no write of this process landed between them.
type folderFacts struct {
	epoch, writes uint64
	mark          int64
	marked        bool // false in an empty library, which has no watermark
	rate, bits    int
	opts          manifest.EligibilityOpts
	hearts        heartsAt
}

// keptFolder is one computed answer. Nothing of it changes once it is kept.
type keptFolder struct {
	question folderQuestion
	facts    folderFacts
	at       time.Time
	// decodes is what this host's decoder check said of each kind of file it
	// was asked about, by extension. It is the one thing in an answer that no
	// fact covers, since it comes from the tools installed here.
	decodes map[string]bool
	// whole is false where something that the answer can do without could not be
	// read, a count or the favorites. Such an answer goes to who asked for it
	// and is not kept.
	whole bool
	// songs is whether the answer lists any song.
	songs bool
	body  []byte
}

// standsOn reports whether k was computed from f. An answer that lists no song
// marks none as a favorite, so a heart given since leaves it as good as it was.
// The first page of Folders, the dearest of them all, is most often such a one.
func (k *keptFolder) standsOn(f folderFacts) bool {
	if !k.songs {
		f.hearts = k.facts.hearts
	}
	return k.facts == f
}

// folderAnswers is the Server's share of this file. Its zero value is ready.
type folderAnswers struct {
	flight  singleflight.Group
	mu      sync.Mutex
	kept    []*keptFolder  // the one asked for longest ago first
	running sync.WaitGroup // the refreshes behind readers
	closing bool           // shutdown waits for them: none starts any more

	// library stands in for the index in tests, which count its queries, hold
	// them and fail them. Nil in production.
	library folderLibrary
}

// folderLibrary is the queries one answer costs.
type folderLibrary interface {
	ListChildFoldersPage(ctx context.Context, parent, after string, limit int) ([]manifest.ChildFolderRollup, error)
	ListChildTracksPage(ctx context.Context, parent, after string, limit int) ([]manifest.ChildTrack, error)
	CountChildFolders(ctx context.Context, parent string) (int, error)
	CountChildTracks(ctx context.Context, parent string) (int, error)
	RollupByPrefix(ctx context.Context, prefix string) (manifest.FolderRollup, error)
	EligibleCountsForFolders(ctx context.Context, paths []string, rate, bits int, opts manifest.EligibilityOpts) (map[string]manifest.EligibleCounts, error)
	EligibleRollupByPrefix(ctx context.Context, prefix string, rate, bits int, opts manifest.EligibilityOpts) (manifest.EligibleCounts, error)
}

// browseError is a failed query that an answer cannot do without. Its text is
// the query's own, and code is what the reply names it by.
type browseError struct {
	code string
	error
}

func (e browseError) Unwrap() error { return e.error }

// folderFactsNow reads the facts. Beside an error they hold what could be read,
// and an answer computed from them is what it always was in that case: with no
// upscale target the eligible counts cover what is rendered already and no more
// (upscaleEligibleSQL in internal/manifest).
func (s *Server) folderFactsNow(ctx context.Context) (folderFacts, error) {
	f := folderFacts{epoch: s.catalogEpoch.Load(), writes: s.deps.Manifest.UnmarkedWrites(), opts: s.eligibilityOpts()}
	var noMark, noTarget error
	f.mark, f.marked, noMark = s.deps.Manifest.LibraryWatermark(ctx)
	if cfg := s.deps.CfgHolder.Load(); cfg != nil {
		f.rate, f.bits, noTarget = s.resolveUpscaleTarget(ctx, cfg)
	}
	hearts, noHearts := s.readHearts(ctx)
	if noHearts == nil {
		f.hearts = hearts.at
	}
	return f, errors.Join(noMark, noTarget, noHearts)
}

// folderAnswer returns the answer to q: a kept one while nothing it was computed
// from has changed, else a new one. Where a fact cannot be read there is nothing
// to compare with later, so the answer is computed for this request alone.
func (s *Server) folderAnswer(ctx context.Context, q folderQuestion) (*keptFolder, error) {
	f, err := s.folderFactsNow(ctx)
	if err != nil {
		if failure := ctxerr.WithoutCancellation(ctx, err); failure != nil {
			logger.Warn("browse: the answer is not kept, a fact it is computed from cannot be read; without the upscale target the eligible counts degrade to covered-only", "err", failure)
		}
		return s.buildFolder(ctx, q, f)
	}
	k, old := s.giveFolder(q, f)
	if k == nil {
		return s.computeFolder(ctx, q, f)
	}
	if old {
		s.refreshFolder(ctx, q, f)
	}
	return k, nil
}

// giveFolder returns the answer kept for q, nil unless it was computed from f
// and this host's decoders still say what they said then, and whether it is old
// (folderKeepFor). An old one leaves the kept answers as it is given, so nobody
// gets it twice: whoever asks next waits for the refresh its reader starts, or
// computes anew if that one failed.
func (s *Server) giveFolder(q folderQuestion, f folderFacts) (k *keptFolder, old bool) {
	a := &s.folders
	a.mu.Lock()
	i := slices.IndexFunc(a.kept, func(k *keptFolder) bool { return k.question == q })
	if i >= 0 {
		k = a.kept[i]
	}
	a.mu.Unlock()
	// Outside the lock: the decoder check may look for a program on disk.
	if k == nil || !k.standsOn(f) || !s.decodesAsBefore(k) {
		return nil, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if i = slices.Index(a.kept, k); i < 0 {
		return nil, false
	}
	a.kept = slices.Delete(a.kept, i, i+1)
	if old = time.Since(k.at) > folderKeepFor; !old {
		a.kept = append(a.kept, k)
	}
	return k, old
}

// decodesAsBefore reports whether this host's decoder check says of every kind
// of file in k what it said when k was computed. A kind is asked about by its
// extension alone, which is all transcode.DecodeCheck reads of a path.
func (s *Server) decodesAsBefore(k *keptFolder) bool {
	if len(k.decodes) == 0 {
		return true
	}
	canDecode := s.soxCanDecode()
	for ext, did := range k.decodes {
		if canDecode == nil || canDecode("x"+ext) != did {
			return false
		}
	}
	return true
}

// computeFolder computes the answer to q from f and keeps it. Requests that ask
// the same from the same facts share one computation, which therefore belongs to
// none of them: it goes on when the reader who started it leaves, up to
// catalogBuildTimeout. The facts are part of the key so that a request made
// after a write never joins a computation that began before it.
func (s *Server) computeFolder(ctx context.Context, q folderQuestion, f folderFacts) (*keptFolder, error) {
	v, err, _ := s.folders.flight.Do(fmt.Sprintf("%#v %#v", q, f), func() (any, error) {
		// A caller that was late for the last computation takes its answer.
		if k, old := s.giveFolder(q, f); k != nil && !old {
			return k, nil
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), catalogBuildTimeout)
		defer cancel()
		k, err := s.buildFolder(ctx, q, f)
		if err != nil || !k.whole || len(k.body) > folderBodyMax {
			return k, err
		}
		// The second reading: a write that landed while the index was read has
		// left an answer nobody may be given again. It still goes to who asked,
		// as it always did, and takes no place among the kept ones.
		if now, err := s.folderFactsNow(ctx); err == nil && k.standsOn(now) {
			s.folders.keep(k)
		}
		return k, nil
	})
	k, _ := v.(*keptFolder)
	return k, err
}

// keep takes k in, in the place of any answer to the same question. The one
// asked for longest ago makes room.
func (a *folderAnswers) keep(k *keptFolder) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.kept = slices.DeleteFunc(a.kept, func(have *keptFolder) bool { return have.question == k.question })
	if len(a.kept) == foldersKept {
		a.kept = slices.Delete(a.kept, 0, 1)
	}
	a.kept = append(a.kept, k)
}

// refreshFolder computes the answer to q again behind a reader who was given an
// old one.
func (s *Server) refreshFolder(ctx context.Context, q folderQuestion, f folderFacts) {
	a := &s.folders
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closing {
		return
	}
	a.running.Go(func() {
		if _, err := s.computeFolder(ctx, q, f); err != nil {
			logger.Warn("browse: an old answer was not computed again; the next reader waits for a new one", "err", err)
		}
	})
}

// WaitForFolderAnswers waits for the refreshes behind readers and lets none
// start from here on, so that none reads the store after Store.Close.
func (s *Server) WaitForFolderAnswers() {
	s.folders.mu.Lock()
	s.folders.closing = true
	s.folders.mu.Unlock()
	s.folders.running.Wait()
}

// PrepareFolderRoot computes the first page of Folders before anybody asks for
// it. Serve calls it at its start, and again after each full scan, which
// leaves the answer before it out of date.
func (s *Server) PrepareFolderRoot(ctx context.Context) {
	_, err := s.folderAnswer(ctx, folderRoot)
	if err = ctxerr.WithoutCancellation(ctx, err); err != nil {
		logger.Warn("browse: the first page of Folders was not prepared; its first reader waits for it", "err", err)
	}
}
