package admin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/librarycat"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

const coversMadeLine = "album covers made ahead"

// coverRig is a server whose artwork cache is a folder of the test's, and what
// was done there: each copy that was written, by its cover's name, and each
// rest of the pass, on a clock that only the test moves.
type coverRig struct {
	srv    *Server
	dir    string
	images map[int][]byte
	names  map[string]string // a cover's key -> its name

	mu         sync.Mutex
	clock      time.Time
	calls      map[string]int // how often a cover's copy was asked for
	made       []string       // the copies written, in order, whoever asked
	busy, most int            // copies under way, and the most at once
	rests      []time.Duration

	// onCopy runs inside each copy, before the real one. An error is the
	// copy's own. Set before anything runs.
	onCopy func(cover string) error
}

func newCoverRig(t *testing.T) *coverRig {
	t.Helper()
	srv, _, _ := newTestServer(t)
	r := &coverRig{
		srv: srv, dir: t.TempDir(),
		images: map[int][]byte{}, names: map[string]string{}, calls: map[string]int{},
		clock:  time.Unix(1_700_000_000, 0),
		onCopy: func(string) error { return nil },
	}
	srv.deps.ArtworkPath = func(key string, size int) string {
		return filepath.Join(r.dir, fmt.Sprintf("%s-%d.jpg", key, size))
	}
	srv.deps.ArtworkThumbPath = func(key string, size int) string {
		return filepath.Join(r.dir, manifest.ThumbsDirName, fmt.Sprintf("%s-%d.jpg", key, size))
	}
	srv.ensureThumb = r.ensureThumb
	srv.covers.now = func() time.Time {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.clock
	}
	srv.covers.rest = func(_ context.Context, d time.Duration) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.rests = append(r.rests, d)
	}
	t.Cleanup(func() { // the last one, once all that a test started has ended
		if r.most > 1 {
			t.Errorf("%d copies were under way at once, want one", r.most)
		}
	})
	return r
}

// ensureThumb is the real one, watched.
func (r *coverRig) ensureThumb(src, dst string, px int) (bool, error) {
	cover := r.names[strings.TrimSuffix(filepath.Base(dst), fmt.Sprintf("-%d.jpg", px))]
	r.mu.Lock()
	r.calls[cover]++
	r.busy++
	r.most = max(r.most, r.busy)
	r.mu.Unlock()
	wrote, err := false, r.onCopy(cover)
	if err == nil {
		wrote, err = manifest.EnsureThumb(src, dst, px)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.busy--
	if wrote {
		r.made = append(r.made, cover)
	}
	return wrote, err
}

// pass moves the clock on, as a copy that takes d does.
func (r *coverRig) pass(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.clock = r.clock.Add(d)
}

// done is the copies written so far, in order.
func (r *coverRig) done() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.made)
}

// cover files an image of px a side as a scan does, under the `-500` name
// whatever its size, and returns its key.
func (r *coverRig) cover(t *testing.T, name string, px int) string {
	t.Helper()
	if r.images[px] == nil {
		r.images[px] = encodeSquareJPEG(t, px)
	}
	key := fmt.Sprintf("local-%x", sha256.Sum256([]byte(name)))
	r.names[key] = name
	if err := os.WriteFile(r.srv.deps.ArtworkPath(key, 500), r.images[px], 0o600); err != nil {
		t.Fatal(err)
	}
	return key
}

// plantedCopy is what plant leaves: a copy that is made again no longer holds
// it.
var plantedCopy = []byte("a copy from before")

// plant files a copy for key that was made that much after its image.
func (r *coverRig) plant(t *testing.T, key string, after time.Duration) {
	t.Helper()
	src, err := os.Stat(r.srv.deps.ArtworkPath(key, 500))
	if err != nil {
		t.Fatal(err)
	}
	path := r.srv.deps.ArtworkThumbPath(key, coverAheadSize)
	at := src.ModTime().Add(after)
	if err := errors.Join(
		os.MkdirAll(filepath.Dir(path), 0o700),
		os.WriteFile(path, plantedCopy, 0o600),
		os.Chtimes(path, at, at),
	); err != nil {
		t.Fatal(err)
	}
}

// copyOf is what lies at key's 500 px copy, nil where there is none.
func (r *coverRig) copyOf(t *testing.T, key string) []byte {
	t.Helper()
	b, err := os.ReadFile(r.srv.deps.ArtworkThumbPath(key, coverAheadSize))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return b
}

// albums stores a catalog with one album for each artwork id, which the
// Albums page shows in this order. The catalog holds them the other way round.
func (r *coverRig) albums(ids ...string) {
	cat := &librarycat.Catalog{}
	for i, id := range slices.Backward(ids) {
		cat.Albums = append(cat.Albums, librarycat.Album{
			ID: fmt.Sprintf("album-%d", i), ArtworkMBID: id, AddedAt: int64(len(ids) - i),
		})
	}
	r.srv.catalog.Store(&cachedCatalog{cat: cat, epoch: r.srv.catalogEpoch.Load(), builtAt: time.Now()})
}

// hold parks the copy of one cover, the first time it is asked for, until
// letGo.
func (r *coverRig) hold(t *testing.T, cover string) (held <-chan struct{}, letGo func()) {
	t.Helper()
	in, out := make(chan struct{}), make(chan struct{})
	first := sync.OnceFunc(func() { close(in) })
	letGo = sync.OnceFunc(func() { close(out) })
	r.onCopy = func(name string) error {
		if name == cover {
			first()
			<-out
		}
		return nil
	}
	t.Cleanup(letGo)
	return in, letGo
}

// startCovers runs the covers' worker as serve does, until stop or the test's
// end. letGo frees a copy the test holds, which the worker's end waits for.
func startCovers(t *testing.T, srv *Server, letGo func()) (stop func(), ended <-chan struct{}) {
	t.Helper()
	return runUntilStopped(t, srv.RunCoversAhead, letGo)
}

// waitUntil polls for what no channel says.
func waitUntil(t *testing.T, what string, is func() bool) {
	t.Helper()
	for deadline := time.Now().Add(bgScansWaitBound); !is(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not come within %v", what, bgScansWaitBound)
		}
	}
}

// TestAPassMakesTheMissingCopiesOnceInThePagesOrder: what is missing or older
// than its image is made, in the order of the Albums page, once for a cover
// two albums share. What is there stays as it is, and an album with no cover,
// with an id that is none or with one the cache does not hold is passed over.
// The pass says so in one line, and one that made nothing says nothing.
func TestAPassMakesTheMissingCopiesOnceInThePagesOrder(t *testing.T) {
	r := newCoverRig(t)
	logs := loggingtest.Record(t)
	newest, shared := r.cover(t, "newest", 640), r.cover(t, "shared", 640)
	there, outdated := r.cover(t, "there", 640), r.cover(t, "outdated", 640)
	oldest := r.cover(t, "oldest", 640)
	r.plant(t, there, time.Hour)
	r.plant(t, outdated, -time.Hour)
	r.albums(newest, "", shared, there, "../../"+oldest, shared, metaLocalSha, outdated, oldest)

	r.srv.makeCovers(t.Context())
	if want := []string{"newest", "shared", "outdated", "oldest"}; !slices.Equal(r.made, want) {
		t.Errorf("the pass made %q, want %q", r.made, want)
	}
	if n := r.calls["shared"]; n != 1 {
		t.Errorf("the cover two albums share was asked for %d times in one pass, want once", n)
	}
	if !bytes.Equal(r.copyOf(t, there), plantedCopy) {
		t.Error("a copy that was there was made again")
	}
	for name, key := range map[string]string{"newest": newest, "outdated": outdated, "oldest": oldest} {
		if px := longestSide(t, r.copyOf(t, key)); px != coverAheadSize {
			t.Errorf("the copy of %q is %d px, want %d", name, px, coverAheadSize)
		}
	}
	lines := logs.Lines(coversMadeLine)
	if len(lines) != 1 || !strings.Contains(lines[0], "covers=4 ") {
		t.Errorf("the pass logged %q, want one line for its 4 copies", lines)
	}

	r.srv.makeCovers(t.Context())
	if len(r.made) != 4 || len(r.rests) != 4 || len(logs.Lines(coversMadeLine)) != 1 {
		t.Errorf("a pass with nothing to make: %d copies, %d rests and %d lines in all, want the first pass's 4, 4 and 1",
			len(r.made), len(r.rests), len(logs.Lines(coversMadeLine)))
	}
}

// TestAPassRestsForAsLongAsEachCopyTook: so it uses half of one processor at
// most, whatever a copy costs on that host.
func TestAPassRestsForAsLongAsEachCopyTook(t *testing.T) {
	r := newCoverRig(t)
	took := map[string]time.Duration{"a": 272 * time.Millisecond, "b": 15 * time.Millisecond, "c": 3 * time.Second}
	r.onCopy = func(cover string) error { r.pass(took[cover]); return nil }
	r.albums(r.cover(t, "a", 640), r.cover(t, "b", 640), r.cover(t, "c", 640))
	r.srv.makeCovers(t.Context())
	if want := []time.Duration{took["a"], took["b"], took["c"]}; !slices.Equal(r.rests, want) {
		t.Errorf("the pass rested %v, want %v", r.rests, want)
	}
}

// TestAPassCountsAndRestsOnlyForItsOwnCopies: not for an image that is small
// enough as it is, a copy that was there or one that failed, which is logged
// as at a request and not tried again in the pass.
func TestAPassCountsAndRestsOnlyForItsOwnCopies(t *testing.T) {
	const own = 340 * time.Millisecond
	for _, tc := range []struct {
		name   string
		first  func(r *coverRig) string
		failed int
	}{
		{"an image that is small enough", func(r *coverRig) string { return r.cover(t, "first", 400) }, 0},
		{"a copy that was there", func(r *coverRig) string {
			key := r.cover(t, "first", 640)
			r.plant(t, key, time.Hour)
			return key
		}, 0},
		{"a copy that failed", func(r *coverRig) string { return r.cover(t, "first", 640) }, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCoverRig(t)
			logs := loggingtest.Record(t)
			first := tc.first(r)
			r.onCopy = func(cover string) error {
				if cover == "own" {
					r.pass(own)
					return nil
				}
				r.pass(time.Minute)
				if tc.failed > 0 {
					return errors.New("no copy of this one")
				}
				return nil
			}
			r.albums(first, first, r.cover(t, "own", 640))
			r.srv.makeCovers(t.Context())

			if !slices.Equal(r.rests, []time.Duration{own}) {
				t.Errorf("the pass rested %v, want %v for its own copy alone", r.rests, own)
			}
			if lines := logs.Lines(coversMadeLine); len(lines) != 1 || !strings.Contains(lines[0], "covers=1 ") {
				t.Errorf("the pass logged %q, want one line for its one copy", lines)
			}
			if got := logs.Failures("derive artwork thumb"); len(got) != tc.failed {
				t.Errorf("the pass logged %d failures, want %d:\n%s", len(got), tc.failed, strings.Join(got, "\n"))
			}
		})
	}
}

// TestACopyARequestsFlightWroteIsNotThePasss: the pass comes to a cover a
// request is just having made, joins that flight and counts nothing for it.
func TestACopyARequestsFlightWroteIsNotThePasss(t *testing.T) {
	r := newCoverRig(t)
	logs := loggingtest.Record(t)
	key := r.cover(t, "asked", 640)
	r.albums(key)
	held, letGo := r.hold(t, "asked")
	joining := r.secondAsk(key)

	answered := r.request(t, key)
	waitClosed(t, held, "the request's copy")
	passed := make(chan struct{})
	go func() {
		defer close(passed)
		r.srv.makeCovers(context.Background())
	}()
	waitClosed(t, joining, "the pass at the cover the request has in hand")
	time.Sleep(50 * time.Millisecond) // from its last step to the flight; a pass that comes later finds the copy
	letGo()
	waitClosed(t, passed, "the end of the pass")
	if rw := answerOf(t, answered); rw.Code != http.StatusOK || longestSide(t, rw.Body.Bytes()) != 500 {
		t.Errorf("the request was answered %d with %d bytes, want a 500 px cover", rw.Code, rw.Body.Len())
	}
	if got := r.done(); !slices.Equal(got, []string{"asked"}) {
		t.Errorf("copies made: %q, want the request's one", got)
	}
	if len(r.rests) != 0 || len(logs.Lines(coversMadeLine)) != 0 {
		t.Errorf("the pass rested %v and logged %q for a copy it did not write", r.rests, logs.Lines(coversMadeLine))
	}
}

// request asks for key's cover as the Albums page does, beside whatever runs.
func (r *coverRig) request(t *testing.T, key string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- fetchArtwork(t, r.srv, "/api/library/artwork/"+key+"?size=500") }()
	return answered
}

// answerOf waits for a request's answer, within a bound.
func answerOf(t *testing.T, answered <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	select {
	case rw := <-answered:
		return rw
	case <-time.After(bgScansWaitBound):
		t.Fatalf("the request was not answered within %v", bgScansWaitBound)
		return nil
	}
}

// secondAsk is closed as key's copy is asked for the second time, just before
// that caller joins or begins the flight for it.
func (r *coverRig) secondAsk(key string) <-chan struct{} {
	second := make(chan struct{})
	path := r.srv.deps.ArtworkThumbPath
	var mu sync.Mutex
	asks := 0
	r.srv.deps.ArtworkThumbPath = func(k string, size int) string {
		mu.Lock()
		defer mu.Unlock()
		if k == key && size == coverAheadSize {
			if asks++; asks == 2 {
				close(second)
			}
		}
		return path(k, size)
	}
	return second
}

// TestARequestForTheCoverInHandWaitsForItAndGetsIt: somebody who looks at the
// album whose cover the pass is just making is answered with that copy.
func TestARequestForTheCoverInHandWaitsForItAndGetsIt(t *testing.T) {
	r := newCoverRig(t)
	key := r.cover(t, "in hand", 640)
	r.albums(key)
	held, letGo := r.hold(t, "in hand")
	joining := r.secondAsk(key)
	startCovers(t, r.srv, letGo)
	r.srv.askCovers()
	waitClosed(t, held, "the pass's copy")

	answered := r.request(t, key)
	waitClosed(t, joining, "the request for the cover in hand")
	select {
	case rw := <-answered:
		t.Fatalf("the request was answered %d with %d bytes while the copy was still being made", rw.Code, rw.Body.Len())
	case <-time.After(50 * time.Millisecond): // one that does not wait has its answer by now
	}
	letGo()
	if rw := answerOf(t, answered); rw.Code != http.StatusOK || !bytes.Equal(rw.Body.Bytes(), r.copyOf(t, key)) {
		t.Errorf("the request was answered %d with %d bytes, want the copy the pass made", rw.Code, rw.Body.Len())
	}
	if got := r.done(); !slices.Equal(got, []string{"in hand"}) {
		t.Errorf("copies made: %q, want one for the pass and the request together", got)
	}
}

// TestAVersionTagAndItsKeyMakeOneCopyTheCleanUpKeeps: a copy is filed under
// the key a tag stands for, one that `bridge artwork --gc` has in its keep
// set. A copy under the tag itself would be made again after every clean-up.
func TestAVersionTagAndItsKeyMakeOneCopyTheCleanUpKeeps(t *testing.T) {
	const tag, unknownTag = "0123456789abcdef", "fedcba9876543210"
	r := newCoverRig(t)
	key := r.cover(t, "tagged", 640)
	store, ctx := r.srv.deps.Manifest, t.Context()
	if err := store.UpsertTrack(ctx, &manifest.Track{
		Path: albumA, Size: 1, ModTime: time.Now(), ArtworkMBID: key,
	}); err != nil {
		t.Fatal(err)
	}
	if n, err := store.SetArtworkVersionAndBumpIndex(ctx, key, tag); err != nil || n != 1 {
		t.Fatalf("stamp the tag: %d rows, %v", n, err)
	}
	r.albums(unknownTag, tag)
	r.srv.makeCovers(ctx)
	r.albums(tag, key)
	r.srv.makeCovers(ctx)
	if !slices.Equal(r.made, []string{"tagged"}) || r.calls["tagged"] != 2 {
		t.Errorf("a tag, and then the tag and its key: %q made in %d asks, want one copy and one ask a pass",
			r.made, r.calls["tagged"])
	}
	files, err := os.ReadDir(filepath.Join(r.dir, manifest.ThumbsDirName))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].Name() != key+"-500.jpg" {
		t.Errorf("the copies lie at %v, want one under the key", files)
	}
	keep, err := store.ArtworkMBIDsInUse(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(keep, key) {
		t.Errorf("the clean-up keeps %v, and not the cover the copy was made for", keep)
	}
}

// TestATagTheStoreCannotResolveIsPassedOver: the pass says so as a request
// does and goes on. A stop's own cancellation is no fault and is not logged.
func TestATagTheStoreCannotResolveIsPassedOver(t *testing.T) {
	const line = "resolve artwork version"
	r := newCoverRig(t)
	logs := loggingtest.Record(t)
	r.albums("0123456789abcdef", r.cover(t, "next", 640))

	stopped, stop := context.WithCancel(t.Context())
	r.srv.deps.DBFreeBytes = func(string) (int64, error) { stop(); return math.MaxInt64, nil }
	r.srv.makeCovers(stopped) // the stop comes between the pass's look for one and the tag
	if len(r.made) != 0 || len(logs.Failures(line)) != 0 {
		t.Errorf("a stop at the tag: made %q and logged %q, want neither", r.made, logs.Failures(line))
	}

	if err := r.srv.deps.Manifest.Close(); err != nil {
		t.Fatal(err)
	}
	r.srv.makeCovers(t.Context())
	if !slices.Equal(r.made, []string{"next"}) || len(logs.Failures(line)) != 1 {
		t.Errorf("made %q and logged %q, want the next cover and one line for the tag", r.made, logs.Failures(line))
	}
}

// TestANewAlbumsCoverIsNextAfterTheOneInHand: a scan that ends during a pass
// has its album in the catalog at once, whatever the pass is doing. Its cover
// is the next one made, once the one in hand is there and never beside it, and
// the pass then goes through the rest. None is made twice.
func TestANewAlbumsCoverIsNextAfterTheOneInHand(t *testing.T) {
	r := newCoverRig(t)
	add := func(name string) {
		t.Helper()
		if err := r.srv.deps.Manifest.UpsertTrackBatch(context.Background(), []*manifest.Track{{
			Path: "Artist/" + name + "/01.flac", Size: 1, ModTime: time.Now(),
			Artist: "Artist", Album: name, Title: "Song", ArtworkMBID: r.cover(t, name, 640),
		}}); err != nil {
			t.Fatal(err)
		}
	}
	add("1 oldest")
	add("2 older")
	add("3 in hand")
	r.cover(t, "4 new", 640) // its name, before anything runs
	held, letGo := r.hold(t, "3 in hand")
	startWarming(t, r.srv, letGo)
	startCovers(t, r.srv, letGo)
	waitClosed(t, held, "the first copy of the start's pass")

	add("4 new")
	scanEnded(t, r.srv)
	waitForStoredCatalog(t, r.srv, "after a scan during a pass",
		"Artist/1 oldest/01.flac", "Artist/2 older/01.flac", "Artist/3 in hand/01.flac", "Artist/4 new/01.flac")
	waitUntil(t, "the scan's request for a pass", func() bool { return len(r.srv.covers.ask) == 1 })
	if got := r.done(); len(got) != 0 {
		t.Errorf("%q made beside the cover in hand", got)
	}
	letGo()
	waitUntil(t, "the fourth copy", func() bool { return len(r.done()) >= 4 })
	if got, want := r.done(), []string{"3 in hand", "4 new", "2 older", "1 oldest"}; !slices.Equal(got, want) {
		t.Errorf("copies made: %q, want %q", got, want)
	}
}

// TestNoCopyIsMadeAheadWhereNoneMayBe: under a size cap, whose sweeper would
// drop covers people have looked at for them; without either of the cache's
// paths; and where the disk the copies go to is low or does not say how much
// room it has. Every other one, the data folder's too, says the opposite here.
func TestNoCopyIsMadeAheadWhereNoneMayBe(t *testing.T) {
	const floor = config.DefaultAutoOptimizeMinFreeBytes
	free := func(n int64, err error) func(*coverRig) {
		return func(r *coverRig) {
			r.srv.deps.DBFreeBytes = func(dir string) (int64, error) {
				if _, err := os.Stat(dir); err != nil || !strings.HasPrefix(dir, r.dir) {
					return 2*floor - 1 - n, err // a folder that is not there has no room to tell
				}
				return n, err
			}
		}
	}
	for _, tc := range []struct {
		name    string
		arrange func(r *coverRig)
		want    []string
	}{
		{"nothing against it", func(*coverRig) {}, []string{"a", "b"}},
		{"a size cap", func(r *coverRig) {
			next := config.Clone(r.srv.deps.CfgHolder.Load())
			next.Artwork.CacheMaxBytes = 1 << 30
			r.srv.deps.CfgHolder.Store(next)
		}, nil},
		{"no path for a copy", func(r *coverRig) { r.srv.deps.ArtworkThumbPath = nil }, nil},
		{"no artwork cache", func(r *coverRig) { r.srv.deps.ArtworkPath = nil }, nil},
		{"room to the byte", free(floor, nil), []string{"a", "b"}},
		{"a byte too little room", free(floor-1, nil), nil},
		{"room that cannot be read", free(floor, errors.New("no answer")), nil},
		{"a disk that fills up during the pass", func(r *coverRig) {
			r.srv.deps.DBFreeBytes = func(string) (int64, error) { return floor - int64(len(r.done())), nil }
		}, []string{"a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCoverRig(t)
			r.albums(r.cover(t, "a", 640), r.cover(t, "b", 640))
			tc.arrange(r)
			r.srv.makeCovers(t.Context())
			if !slices.Equal(r.made, tc.want) {
				t.Errorf("the pass made %q, want %q", r.made, tc.want)
			}
		})
	}
}

// TestAStopEndsThePassBetweenTwoCovers: the copy in hand is finished, and the
// worker's end, which serve waits for before the store closes, comes only
// then. No other is begun.
func TestAStopEndsThePassBetweenTwoCovers(t *testing.T) {
	r := newCoverRig(t)
	r.albums(r.cover(t, "in hand", 640), r.cover(t, "next", 640))
	held, letGo := r.hold(t, "in hand")
	stop, ended := startCovers(t, r.srv, letGo)
	r.srv.askCovers()
	waitClosed(t, held, "the first copy")
	stop()
	select {
	case <-ended:
		t.Error("the worker ended with a copy still being made")
	case <-time.After(50 * time.Millisecond): // one that does not wait has ended by now
	}
	letGo()
	waitClosed(t, ended, "the worker's end")
	if got := r.done(); !slices.Equal(got, []string{"in hand"}) {
		t.Errorf("copies made: %q, want the one that was in hand at the stop", got)
	}
}

// TestAStopDuringTheLookAtTheDiskMakesNoCopy: that look can take long on a
// disk that sleeps, and no copy is begun after a stop that came during it.
func TestAStopDuringTheLookAtTheDiskMakesNoCopy(t *testing.T) {
	r := newCoverRig(t)
	r.albums(r.cover(t, "next", 640))
	ctx, stop := context.WithCancel(t.Context())
	r.srv.deps.DBFreeBytes = func(string) (int64, error) { stop(); return math.MaxInt64, nil }
	r.srv.makeCovers(ctx)
	if got := r.done(); len(got) != 0 {
		t.Errorf("copies made after the stop: %q, want none", got)
	}
}

// TestAStopEndsTheRest: after a copy that took an hour the pass rests for an
// hour, and a stop does not wait for that.
func TestAStopEndsTheRest(t *testing.T) {
	r := newCoverRig(t)
	r.onCopy = func(string) error { r.pass(time.Hour); return nil }
	r.albums(r.cover(t, "slow", 640), r.cover(t, "next", 640))
	resting := make(chan struct{})
	first := sync.OnceFunc(func() { close(resting) })
	r.srv.covers.rest = func(ctx context.Context, d time.Duration) {
		first()
		restFor(ctx, d)
	}
	stop, ended := startCovers(t, r.srv, func() {})
	r.srv.askCovers()
	waitClosed(t, resting, "the rest")
	stop()
	waitClosed(t, ended, "the worker's end")
	if got := r.done(); !slices.Equal(got, []string{"slow"}) {
		t.Errorf("copies made: %q, want the one before the stop", got)
	}
}

// TestCoversAreMadeInTheSizeTheAlbumsPageAsksFor holds coverAheadSize to the
// page's own script: another size there, and every copy made ahead is one that
// nobody asks for.
func TestCoversAreMadeInTheSizeTheAlbumsPageAsksFor(t *testing.T) {
	for file, asks := range map[string]string{
		"static/player/api.js":   `export function coverURL\(album, size = (\d+)\)`,
		"static/player/views.js": `cover\(coverURL\(a, (\d+)\), a\.title\)`,
	} {
		src, err := staticFS.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		found := regexp.MustCompile(asks).FindAllSubmatch(src, -1)
		if len(found) != 1 {
			t.Errorf("%s asks for an album's cover in %d places like %s, want one", file, len(found), asks)
			continue
		}
		if got := string(found[0][1]); got != strconv.Itoa(coverAheadSize) {
			t.Errorf("%s asks for covers of %s px, and they are made ahead in %d", file, got, coverAheadSize)
		}
	}
}
