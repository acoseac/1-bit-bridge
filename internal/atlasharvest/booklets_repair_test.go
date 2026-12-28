package atlasharvest

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/formatgate"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// These tests run the harvest's ticks over the REAL store, for the tag of a
// known booklet on the tracks of its release (backlog B1797). The tag is a
// copy on the track's row, so a row the scanner writes anew has none, and the
// check never asks about a release it knows. Which rows lack it, and what a
// write to them moves, only the store can show.

const (
	repairRelease = "aaaaaaaa-1797-4aaa-8aaa-aaaaaaaaaaaa"
	repairOther   = "bbbbbbbb-1797-4bbb-8bbb-bbbbbbbbbbbb"
	firstSong     = "Band/Album/01 One.flac"
	secondSong    = "Band/Album/02 Two.flac"
	otherSong     = "Band/Other/01 One.flac"

	// betweenRepairs is how long the repair waits between two attempts,
	// written out here so that a change of its constant is seen.
	betweenRepairs = 5 * time.Minute

	msgTagsRepaired = "atlasharvest.booklet_tags_repaired"
)

// repairEtags are the booklets the Atlas of these tests knows.
var repairEtags = map[string]string{repairRelease: "etag-a", repairOther: "etag-b"}

// bookletAtlas is an Atlas that names the booklets of repairEtags when it is
// asked about them, and answers 404 for every PDF.
func bookletAtlas(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if quietResults(w, r) {
			return
		}
		if r.URL.Path != "/v1/atlas/harvest/booklets/check" {
			http.NotFound(w, r)
			return
		}
		var asked bookletsCheckRequest
		if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
			http.Error(w, "not a check", http.StatusBadRequest)
			return
		}
		var known bookletsCheckResponse
		for _, release := range asked.MBIDs {
			if etag := repairEtags[release]; etag != "" {
				known.Booklets = append(known.Booklets, bookletsCheckItem{MBID: release, Etag: etag, Bytes: 1024})
			}
		}
		_ = json.NewEncoder(w).Encode(known)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// bookletStoreSink is the store as cmd/bridge hands it to the booklet legs. It
// counts the calls these tests ask about, runs what a test puts beside one
// before the store hears it, and refuses those a test names.
type bookletStoreSink struct {
	*manifest.Store
	calls  map[string]int
	beside map[string]func()
	refuse map[string]error

	noWatermark bool // answers as a store with nothing to take one from
}

func (s *bookletStoreSink) call(method string) error {
	s.calls[method]++
	if beside := s.beside[method]; beside != nil {
		beside()
	}
	return s.refuse[method]
}

func (s *bookletStoreSink) LibraryWatermark(ctx context.Context) (int64, bool, error) {
	if err := s.call("LibraryWatermark"); err != nil {
		return 0, false, err
	}
	if s.noWatermark {
		return 0, false, nil
	}
	return s.Store.LibraryWatermark(ctx)
}

func (s *bookletStoreSink) BookletTagsToRepair(ctx context.Context) ([]BookletFetchItem, error) {
	if err := s.call("BookletTagsToRepair"); err != nil {
		return nil, err
	}
	return bookletItems(s.Store.BookletTagsToRepair(ctx))
}

func (s *bookletStoreSink) MarkBookletUnavailable(ctx context.Context, release string) error {
	if err := s.call("MarkBookletUnavailable"); err != nil {
		return err
	}
	return s.Store.MarkBookletUnavailable(ctx, release)
}

func (s *bookletStoreSink) DistinctAlbumReleaseMBIDs(ctx context.Context) ([]string, error) {
	if err := s.call("DistinctAlbumReleaseMBIDs"); err != nil {
		return nil, err
	}
	return s.Store.DistinctAlbumReleaseMBIDs(ctx)
}

func (s *bookletStoreSink) SetBookletTagAndBumpIndex(ctx context.Context, release, tag string) (int64, error) {
	if err := s.call("SetBookletTagAndBumpIndex"); err != nil {
		return 0, err
	}
	return s.Store.SetBookletTagAndBumpIndex(ctx, release, tag)
}

func (s *bookletStoreSink) BookletsToFetch(ctx context.Context, limit, maxAttempts int) ([]BookletFetchItem, error) {
	return bookletItems(s.Store.BookletsToFetch(ctx, limit, maxAttempts))
}

// bookletItems narrows the store's rows as cmd/bridge's adapter does.
func bookletItems(rows []manifest.BookletRow, err error) ([]BookletFetchItem, error) {
	out := make([]BookletFetchItem, 0, len(rows))
	for _, row := range rows {
		out = append(out, BookletFetchItem{ReleaseMBID: row.ReleaseMBID, Etag: row.Etag})
	}
	return out, err
}

// repairRig is a library in a real store beside bookletAtlas, and the harvest
// client over the two, whose clock the test moves. Its submit was just made
// and its credential is good for an hour, so a tick runs the booklet legs
// alone.
type repairRig struct {
	*bookletStoreSink
	client *Client
	log    *loggingtest.Recorder
	now    time.Time
	notes  int // the library changes the store announced
}

func newRepairRig(t *testing.T) *repairRig {
	t.Helper()
	store, err := manifest.OpenStore(filepath.Join(t.TempDir(), "bridge.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	r := &repairRig{
		bookletStoreSink: &bookletStoreSink{
			Store: store, calls: map[string]int{}, beside: map[string]func(){}, refuse: map[string]error{},
		},
		client: bookletTestClient(t, bookletAtlas(t), newFakeBookletSink(), nil),
		log:    loggingtest.NewRecorder(),
		now:    time.Now(),
	}
	store.SetSyncHooks(manifest.SyncHooks{Library: func(int64) { r.notes++ }})
	r.client.Booklets = r.bookletStoreSink
	r.client.Log = r.log.Logger()
	r.client.Now = func() time.Time { return r.now }
	return r
}

// index writes the row a scan writes for a song of release.
func (r *repairRig) index(t *testing.T, path, release string) {
	t.Helper()
	if err := r.UpsertTrack(context.Background(), taggedTrack(path, release, "")); err != nil {
		t.Fatal(err)
	}
}

// know records the releases' booklets as an earlier run's check did, that
// check just made: what a start finds.
func (r *repairRig) know(t *testing.T, releases ...string) {
	t.Helper()
	for _, release := range releases {
		if err := r.UpsertBookletAvailability(context.Background(), release, true, repairEtags[release], 1024); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.client.State.SetLastBookletCheck(r.now); err != nil {
		t.Fatal(err)
	}
}

// tick moves the clock on and runs one tick of the harvest.
func (r *repairRig) tick(later time.Duration) {
	r.now = r.now.Add(later)
	r.client.tick(context.Background())
}

// tags is the tag every served row changed since then carries, by its path,
// and of every served row when since is nil.
func (r *repairRig) tags(t *testing.T, since *time.Time) map[string]string {
	t.Helper()
	tracks, err := r.ListServedTracks(context.Background(), since, formatgate.Set{})
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[string]string, len(tracks))
	for _, track := range tracks {
		out[track.Path] = track.BookletTag
	}
	return out
}

// requireTags fails the test unless the library is these rows with these tags.
func (r *repairRig) requireTags(t *testing.T, when string, want map[string]string) {
	t.Helper()
	requireSameTags(t, when, r.tags(t, nil), want)
}

// requireReads fails the test unless the repair has gone through the albums
// with a booklet this many times.
func (r *repairRig) requireReads(t *testing.T, when string, want int) {
	t.Helper()
	if got := r.calls["BookletTagsToRepair"]; got != want {
		t.Fatalf("%s: the library's booklets were read %d time(s), want %d", when, got, want)
	}
}

func requireSameTags(t *testing.T, when string, got, want map[string]string) {
	t.Helper()
	if !maps.Equal(got, want) {
		t.Fatalf("%s: the rows' booklet tags are %q, want %q", when, got, want)
	}
}

// watermark is what a client that has read the library whole sends as since.
func (r *repairRig) watermark(t *testing.T) time.Time {
	t.Helper()
	ns, ok, err := r.Store.LibraryWatermark(context.Background())
	if err != nil || !ok {
		t.Fatalf("reading the library's watermark: %v (found: %t)", err, ok)
	}
	return time.Unix(0, ns)
}

// TestASongAddedToAKnownAlbumGetsItsBooklet: a check finds release A's booklet
// and stamps its one song. A second song of A is indexed, whose row has no
// tag, and a tick five minutes on, hours before the next check is due, stamps
// it: a client that had read the library after the song came gets that song
// alone, with the tag. The stamp moves the library's watermark itself, so the
// next repair reads once more, writes nothing and announces nothing, and an
// unchanged library is not read again after that.
func TestASongAddedToAKnownAlbumGetsItsBooklet(t *testing.T) {
	r := newRepairRig(t)
	r.index(t, firstSong, repairRelease)
	r.tick(0)
	r.requireTags(t, "after the check", map[string]string{firstSong: "etag-a"})
	checkedAt := r.client.State.Snapshot().LastBookletCheckAt
	universes := r.calls["DistinctAlbumReleaseMBIDs"]
	if universes != 1 || checkedAt.IsZero() {
		t.Fatalf("the first tick listed the library %d time(s) and noted its check at %v, want one check", universes, checkedAt)
	}
	r.requireReads(t, "after the check", 1)

	r.index(t, secondSong, repairRelease)
	since := r.watermark(t)
	r.requireTags(t, "once the song is indexed", map[string]string{firstSong: "etag-a", secondSong: ""})

	r.tick(betweenRepairs)
	requireSameTags(t, "what changed since the song came", r.tags(t, &since), map[string]string{secondSong: "etag-a"})
	if got := r.calls["DistinctAlbumReleaseMBIDs"]; got != universes {
		t.Errorf("the library's releases were listed %d more time(s), so a check ran", got-universes)
	}
	if got := r.client.State.Snapshot().LastBookletCheckAt; !got.Equal(checkedAt) {
		t.Errorf("the check's time moved from %v to %v", checkedAt, got)
	}
	r.requireReads(t, "once the song has its tag", 2)
	if got := r.log.Lines(msgTagsRepaired); len(got) != 1 || !strings.HasSuffix(got[0], " releases=1 tracks=1") {
		t.Errorf("the repair was reported as %q, want one line for one track of one release", got)
	}

	stamps, notes := r.calls["SetBookletTagAndBumpIndex"], r.notes
	r.tick(betweenRepairs)
	r.requireReads(t, "at the attempt after the stamp", 3)
	if got := r.calls["SetBookletTagAndBumpIndex"]; got != stamps || r.notes != notes {
		t.Errorf("a repair with nothing to do made %d write(s) and announced %d change(s)", got-stamps, r.notes-notes)
	}
	r.tick(betweenRepairs)
	r.tick(betweenRepairs)
	r.requireReads(t, "while the library stays as it is", 3)
	if got := r.log.Failures(); len(got) != 0 {
		t.Errorf("the ticks reported %q", got)
	}
}

// TestAStartGivesOldRowsTheirBookletBack: the booklets are known from an
// earlier run and rows without their tag are left from it, so the first tick
// after a start stamps them, with no check due and nothing new indexed.
func TestAStartGivesOldRowsTheirBookletBack(t *testing.T) {
	r := newRepairRig(t)
	r.index(t, firstSong, repairRelease)
	r.index(t, secondSong, repairRelease)
	r.index(t, otherSong, repairOther)
	r.know(t, repairRelease, repairOther)

	r.tick(0)
	r.requireTags(t, "after the first tick",
		map[string]string{firstSong: "etag-a", secondSong: "etag-a", otherSong: "etag-b"})
	if got := r.calls["DistinctAlbumReleaseMBIDs"]; got != 0 {
		t.Errorf("the library's releases were listed %d time(s), so a check ran", got)
	}
}

// TestAFailedBookletRepairIsTriedAgain: a store that refuses the tag's write,
// or either read before it, is one Warn and no Info, leaves the check's time
// as it was and is asked nothing more for five minutes. Once it answers again
// the next attempt stamps the row, the library not having changed in between.
func TestAFailedBookletRepairIsTriedAgain(t *testing.T) {
	for _, method := range []string{"SetBookletTagAndBumpIndex", "BookletTagsToRepair", "LibraryWatermark"} {
		t.Run(method, func(t *testing.T) { testAFailedBookletRepair(t, method) })
	}
}

func testAFailedBookletRepair(t *testing.T, method string) {
	r := newRepairRig(t)
	r.index(t, firstSong, repairRelease)
	r.know(t, repairRelease)
	checkedAt := r.client.State.Snapshot().LastBookletCheckAt
	r.refuse[method] = errors.New("the disk is full")

	r.tick(0)
	if got := r.log.Failures(); len(got) != 1 || len(r.log.Carrying("the disk is full")) != 1 {
		t.Fatalf("the refusal was reported as %q, want one Warn that names it", got)
	}
	r.tick(betweenRepairs - time.Second)
	if got := r.calls[method]; got != 1 {
		t.Errorf("the store was asked %d time(s) within five minutes, want once", got)
	}
	if got := r.log.All(); len(got) != 1 {
		t.Errorf("the lines after the refusal are %q, want its Warn alone", got)
	}

	delete(r.refuse, method)
	r.tick(time.Second)
	r.requireTags(t, "at the next attempt", map[string]string{firstSong: "etag-a"})
	if got := r.client.State.Snapshot().LastBookletCheckAt; !got.Equal(checkedAt) {
		t.Errorf("the check's time moved from %v to %v", checkedAt, got)
	}
}

// TestABookletRepairKeepsItsPace: the library changes a moment after a repair,
// and the next one waits out the five minutes since the last began. It then
// reads once for its own stamp, and a library that stays as it is after that
// is not read again until something is indexed.
func TestABookletRepairKeepsItsPace(t *testing.T) {
	r := newRepairRig(t)
	r.index(t, firstSong, repairRelease)
	r.know(t, repairRelease)
	r.tick(0)
	r.requireReads(t, "at the start", 1)

	r.index(t, secondSong, repairRelease)
	r.tick(betweenRepairs - time.Second)
	r.requireReads(t, "a second before the five minutes are over", 1)
	r.requireTags(t, "before the five minutes are over", map[string]string{firstSong: "etag-a", secondSong: ""})
	r.tick(time.Second)
	r.requireReads(t, "once the five minutes are over", 2)
	r.requireTags(t, "once the five minutes are over", map[string]string{firstSong: "etag-a", secondSong: "etag-a"})

	r.tick(betweenRepairs)
	r.requireReads(t, "after its own stamp", 3)
	r.tick(4 * betweenRepairs)
	r.requireReads(t, "with nothing new in the library", 3)
	r.index(t, otherSong, repairOther)
	r.tick(0)
	r.requireReads(t, "once another song is indexed", 4)
}

// TestABookletRepairWaitsForAScan: a real scan is held as it reads a file, and
// a tick beside it asks the store nothing for the repair, whether the scan is
// of the whole library or of one folder, which Scanner.IsScanning does not
// tell. The first tick after the scan repairs, though no time has passed: a
// repair that never began to read leaves no mark.
func TestABookletRepairWaitsForAScan(t *testing.T) {
	for name, scan := range map[string]func(sc *manifest.Scanner, folder string) (int, error){
		"of the whole library": func(sc *manifest.Scanner, _ string) (int, error) { return sc.Scan(context.Background()) },
		"of one folder": func(sc *manifest.Scanner, folder string) (int, error) {
			return sc.ScanSubtree(context.Background(), folder)
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRepairRig(t)
			r.index(t, firstSong, repairRelease)
			r.know(t, repairRelease)
			folder := filepath.Join(t.TempDir(), "New")
			if err := os.MkdirAll(folder, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(folder, "01.flac"), []byte("not a song"), 0o644); err != nil {
				t.Fatal(err)
			}
			sc := manifest.NewScanner([]string{filepath.Dir(folder)}, r.Store, "")
			sc.SetDeleteThreshold(3) // serve's, so the scan keeps the row of a song this folder lacks
			r.client.ScanInProgress, r.client.ScanInFlight = sc.IsScanning, sc.ScanInFlight

			held, letGo, ended := make(chan struct{}), make(chan struct{}), make(chan struct{})
			sc.SetAfterExtractHookForTests(func(string) {
				close(held)
				<-letGo
			})
			release := sync.OnceFunc(func() { close(letGo) })
			var scanErr error
			go func() {
				defer close(ended)
				_, scanErr = scan(sc, folder)
			}()
			t.Cleanup(func() {
				release()
				<-ended
			})
			select {
			case <-held:
			case <-ended:
				t.Fatalf("the scan ended with no file read (%v), so nothing was held", scanErr)
			}

			r.tick(0)
			if n := r.calls["LibraryWatermark"] + r.calls["BookletTagsToRepair"] + r.calls["SetBookletTagAndBumpIndex"]; n != 0 {
				t.Errorf("a tick beside the scan asked the store %d thing(s) for the repair", n)
			}
			release()
			<-ended
			if scanErr != nil {
				t.Fatal(scanErr)
			}
			r.tick(0)
			if got := r.tags(t, nil)[firstSong]; got != "etag-a" {
				t.Errorf("the first tick after the scan left the tag %q, want etag-a", got)
			}
		})
	}
}

// TestAScanEndsABookletRepair: a scan that begins once a repair has read its
// releases ends it at its next stamp, the first one included. What is left is
// stamped at the attempt after the next five minutes, though the scan changed
// nothing: a repair cut short leaves the library's watermark unmarked.
func TestAScanEndsABookletRepair(t *testing.T) {
	for _, tc := range []struct {
		name    string
		beside  string // the call the scan begins beside
		stamped int
	}{
		{"before its first stamp", "BookletTagsToRepair", 0},
		{"between two stamps", "SetBookletTagAndBumpIndex", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRepairRig(t)
			r.index(t, firstSong, repairRelease)
			r.index(t, otherSong, repairOther)
			r.know(t, repairRelease, repairOther)
			scanning := false
			r.client.ScanInFlight = func() bool { return scanning }
			r.beside[tc.beside] = func() { scanning = true }

			r.tick(0)
			stamped := 0
			for _, tag := range r.tags(t, nil) {
				if tag != "" {
					stamped++
				}
			}
			if got := r.calls["SetBookletTagAndBumpIndex"]; stamped != tc.stamped || got != tc.stamped {
				t.Fatalf("%d row(s) stamped by %d write(s) once a scan began, want %d", stamped, got, tc.stamped)
			}
			if got := r.log.All(); len(got) != tc.stamped {
				t.Errorf("the repair a scan ended wrote %q, want a line for what it stamped and no other", got)
			}

			scanning = false
			delete(r.beside, tc.beside)
			r.tick(betweenRepairs - time.Second)
			r.requireReads(t, "within the five minutes", 1)
			r.tick(time.Second)
			r.requireTags(t, "at the next attempt", map[string]string{firstSong: "etag-a", otherSong: "etag-b"})
		})
	}
}

// TestALibraryWithNoWatermarkIsNotRepaired: a store that has no watermark to
// give holds no track. Nothing is read, and no attempt is noted, so the first
// tick that finds one repairs, though no time has passed. The same holds after
// a repair that ended well, whose watermark is not the zero of a start.
func TestALibraryWithNoWatermarkIsNotRepaired(t *testing.T) {
	r := newRepairRig(t)
	r.index(t, firstSong, repairRelease)
	r.know(t, repairRelease)
	r.noWatermark = true
	r.tick(0)
	r.requireReads(t, "with no watermark", 0)
	r.noWatermark = false
	r.tick(0)
	r.requireTags(t, "once there is one", map[string]string{firstSong: "etag-a"})
	r.tick(bookletTagRepairInterval)
	r.requireReads(t, "after the read that follows a repair", 2)
	r.noWatermark = true
	r.tick(bookletTagRepairInterval)
	r.requireReads(t, "with no watermark again", 2)
}

// TestAWithdrawnBookletWhoseRecordWasRefused: Atlas answers 404 for a known
// booklet, and the store refuses to record that while it takes the tag away.
// The release still counts as available, so the next repair shows the tag
// again, the limit repairBookletTags accepts, and the download after it meets
// the 404 again: once the record is taken, the release is unavailable and no
// row has the tag, then or at a later tick.
func TestAWithdrawnBookletWhoseRecordWasRefused(t *testing.T) {
	r := newRepairRig(t)
	r.client.BookletFiles = newFakeBookletFiles()
	r.index(t, firstSong, repairRelease)
	r.know(t, repairRelease)
	r.refuse["MarkBookletUnavailable"] = errors.New("the disk is full")
	r.tick(0)
	r.requireTags(t, "after the 404", map[string]string{firstSong: ""})
	r.requireAvailable(t, "after a record that was refused", true)

	delete(r.refuse, "MarkBookletUnavailable")
	r.tick(betweenRepairs)
	if got := len(r.log.Lines(msgTagsRepaired)); got != 2 {
		t.Errorf("the tag was shown again by %d repair(s), want both", got)
	}
	r.requireAvailable(t, "after the next pass", false)
	r.requireTags(t, "after the next pass", map[string]string{firstSong: ""})
	r.tick(betweenRepairs)
	r.requireReads(t, "at a later tick", 3)
	r.requireTags(t, "at a later tick", map[string]string{firstSong: ""})
}

// requireAvailable fails the test unless repairRelease's record says so.
func (r *repairRig) requireAvailable(t *testing.T, when string, want bool) {
	t.Helper()
	row, err := r.GetBooklet(context.Background(), repairRelease)
	if err != nil || row == nil {
		t.Fatalf("%s: reading the booklet's record: %v (found: %t)", when, err, row != nil)
	}
	if row.Available != want {
		t.Fatalf("%s: the booklet's record says available = %t, want %t", when, row.Available, want)
	}
}
