package enrich_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/dsn"
	"github.com/acoseac/1-bit-bridge/internal/enrich"
	"github.com/acoseac/1-bit-bridge/internal/enrichgate"
	"github.com/acoseac/1-bit-bridge/internal/librarycat"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// The pass that looks stored artist ids up once more (backlog B1911b), over the
// web player's own evidence, a real store and a MusicBrainz that keeps what it is
// asked. It is an external test package because internal/librarycat imports
// internal/enrich.

const (
	karajanID = "aaaaaaaa-1111-4111-8111-111111111111"
	sopranoID = "bbbbbbbb-2222-4222-8222-222222222222"
	secondID  = "cccccccc-3333-4333-8333-333333333333"
	releaseID = "dddddddd-4444-4444-8444-444444444444"

	soprano = "Obscure Soprano"
	tenor   = "Unheard Tenor"

	aria1     = "K/Arias/1.flac"
	aria2     = "K/Arias/2.flac"
	tenorAria = "K/Arias/3.flac"
	overture  = "K/Overtures/1.flac"

	// The mark's key and the pass's one line, written out here: under another
	// key every library would be looked up once more.
	storedIDsMark = "stored_artist_ids_v1"
	storedIDsLine = "stored artist ids looked up again"
)

// fakeMusicBrainz is MusicBrainz's artist search over the artists it is given.
// It finds no album, and it is a Cover Art Archive with no cover.
type fakeMusicBrainz struct {
	mu       sync.Mutex
	ids      map[string]string // the artists it knows, by name
	status   int               // its answer to every artist search, while not 0
	onSearch func()            // run before an artist search is answered
	searched []string          // the names searched for, in order
	others   []string          // every other request
}

func (m *fakeMusicBrainz) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query().Get("query")
	if !strings.HasPrefix(r.URL.Path, "/artist") {
		m.set(func() { m.others = append(m.others, r.URL.RequestURI()) })
		if query == "" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"releases":[]}`)
		return
	}
	name := strings.TrimSuffix(strings.TrimPrefix(query, `artist:"`), `"`)
	var hook func()
	m.set(func() { m.searched, hook = append(m.searched, name), m.onSearch })
	if hook != nil {
		hook()
	}
	var id string
	var status int
	m.set(func() { id, status = m.ids[name], m.status })
	switch {
	case r.Context().Err() != nil:
		panic(http.ErrAbortHandler)
	case status != 0:
		w.WriteHeader(status)
	case id == "":
		_, _ = io.WriteString(w, `{"artists":[]}`)
	default:
		fmt.Fprintf(w, `{"artists":[{"id":%q,"name":%q,"score":100}]}`, id, name)
	}
}

// set runs change while no request reads what it changes.
func (m *fakeMusicBrainz) set(change func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	change()
}

// asked is the artists searched for so far, and every other request.
func (m *fakeMusicBrainz) asked() (searched, others []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.searched), slices.Clone(m.others)
}

// storedIDs is a library, MusicBrainz, and an enricher over both that is wired
// to the pass as serve wires it.
type storedIDs struct {
	t     *testing.T
	store *manifest.Store
	db    *sql.DB // the same database, for what no reader of the store says
	mb    *fakeMusicBrainz
	url   string
	log   *loggingtest.Recorder
	e     *enrich.Enricher

	on, scanning atomic.Bool
	now          atomic.Int64 // the enricher's clock, in nanoseconds
	lists        atomic.Int64 // how many lists were made
	onList       func()       // run once a list is made, before the pass has it
	listErr      error        // what a list answers, while not nil
}

func newStoredIDs(t *testing.T) *storedIDs {
	t.Helper()
	file := filepath.Join(t.TempDir(), "bridge.db")
	store, err := manifest.OpenStore(file)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	db, err := sql.Open("sqlite", dsn.File(file, "_pragma=busy_timeout(5000)"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	r := &storedIDs{t: t, store: store, db: db, mb: &fakeMusicBrainz{ids: map[string]string{}}, log: loggingtest.Record(t)}
	srv := httptest.NewServer(r.mb)
	t.Cleanup(srv.Close)
	r.url = srv.URL
	r.on.Store(true)
	r.now.Store(time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC).UnixNano())
	r.e = r.enricher()
	return r
}

// enricher is a new process's enricher over the same store.
func (r *storedIDs) enricher() *enrich.Enricher {
	sw := enrichgate.Enrichment(r.on.Load)
	e := enrich.NewEnricher(r.store, enrich.NewMusicBrainzClient(r.url, "t", nil, sw),
		enrich.NewCoverArtClient(r.url, "t", nil, sw), nil, r.t.TempDir())
	e.MBMinInterval, e.CAAMinInterval = 0, 0
	e.SetClockForTest(func() time.Time { return time.Unix(0, r.now.Load()) })
	return e.WithEnabled(r.on.Load).WithStoredArtistIDs(r.list, r.scanning.Load)
}

// list is the real evidence over the store's served rows.
func (r *storedIDs) list(ctx context.Context) ([]enrich.StoredArtistID, error) {
	r.lists.Add(1)
	if r.listErr != nil {
		return nil, r.listErr
	}
	wrong := librarycat.NewWrongArtistIDs()
	err := r.store.StreamCatalogRefs(ctx, func(ref manifest.CatalogRef) error {
		wrong.Add(librarycat.Row{Path: ref.Path, Artist: ref.Artist, AlbumArtist: ref.AlbumArtist,
			Album: ref.Album, ArtistMBID: ref.ArtistMBID, IndexedAt: ref.IndexedAt})
		return nil
	})
	if r.onList != nil {
		r.onList()
	}
	return wrong.Rows(), err
}

func (r *storedIDs) turn() { r.e.TurnForTest(context.Background()) }

// after moves the enricher's clock on by d.
func (r *storedIDs) after(d time.Duration) { r.now.Add(int64(d)) }

// song is a track on an album of Karajan's, the album named by its folder.
func song(file, artist string) *manifest.Track {
	year := 1960
	return &manifest.Track{Path: file, Size: 1, ModTime: time.Unix(1_700_000_000, 0), Title: "Song " + path.Base(file),
		Artist: artist, AlbumArtist: "Karajan", Album: path.Base(path.Dir(file)), Year: &year}
}

// choir is n performers, each on a track of their own. Paths and names sort alike.
func choir(n int) (names []string, tracks []*manifest.Track) {
	for i := range n {
		names = append(names, fmt.Sprintf("Soprano %c", 'A'+i))
		tracks = append(tracks, song(fmt.Sprintf("K/Choir/%02d.flac", i+1), names[i]))
	}
	return names, tracks
}

// finished stores tracks as the enricher leaves them, with id as their artist's.
func (r *storedIDs) finished(id string, tracks ...*manifest.Track) {
	r.t.Helper()
	if err := r.store.UpsertTrackBatch(context.Background(), tracks); err != nil {
		r.t.Fatal(err)
	}
	for _, track := range tracks {
		r.stamp(track.Path, func(t *manifest.Track) { t.ArtistMBID = id })
	}
}

// stamp writes the row at file back as finished, with change made to it.
func (r *storedIDs) stamp(file string, change func(*manifest.Track)) {
	r.t.Helper()
	t, err := r.store.GetTrack(context.Background(), file)
	if err != nil || t == nil {
		r.t.Fatalf("GetTrack(%s) = %v, %v", file, t, err)
	}
	change(t)
	if err := r.store.MarkEnriched(context.Background(), t); err != nil {
		r.t.Fatal(err)
	}
}

// storedRow is a row as the database holds it.
type storedRow struct {
	tags     map[string]any
	at       int64 // indexed_at
	finished bool
	claim    bool // a portrait lookup is kept for its artist
}

// rows is every row of the store, by path.
func (r *storedIDs) rows() map[string]storedRow {
	r.t.Helper()
	res, err := r.db.Query(`SELECT path, tags_json, indexed_at, enriched_at != 0, deezer_pending_query IS NOT NULL FROM tracks`)
	if err != nil {
		r.t.Fatal(err)
	}
	defer res.Close()
	rows := map[string]storedRow{}
	for res.Next() {
		var file string
		var tags []byte
		var row storedRow
		if err := res.Scan(&file, &tags, &row.at, &row.finished, &row.claim); err != nil {
			r.t.Fatal(err)
		}
		if err := json.Unmarshal(tags, &row.tags); err != nil {
			r.t.Fatal(err)
		}
		rows[file] = row
	}
	if err := res.Err(); err != nil {
		r.t.Fatal(err)
	}
	return rows
}

// wantIDs compares the artist id of every row, "" for none, and "queued" before
// it where the row waits for its ordinary lookup.
func (r *storedIDs) wantIDs(want map[string]string) {
	r.t.Helper()
	got := map[string]string{}
	for file, row := range r.rows() {
		id, _ := row.tags["artistMBID"].(string)
		if !row.finished {
			id = "queued " + id
		}
		got[file] = id
	}
	if !maps.Equal(got, want) {
		r.t.Errorf("artist ids = %v, want %v", got, want)
	}
}

// wantUnmoved fails where a row is no longer what it was in before.
func (r *storedIDs) wantUnmoved(before map[string]storedRow, files ...string) {
	r.t.Helper()
	now := r.rows()
	for _, file := range files {
		if !reflect.DeepEqual(now[file], before[file]) {
			r.t.Errorf("%s is %+v, want it as it was, %+v", file, now[file], before[file])
		}
	}
}

func (r *storedIDs) wantSearched(names ...string) {
	r.t.Helper()
	if got, _ := r.mb.asked(); !slices.Equal(got, names) {
		r.t.Errorf("MusicBrainz was asked for the artists %q, want %q", got, names)
	}
}

// wantPass compares how many lists were made so far, and whether the library is
// marked as looked up.
func (r *storedIDs) wantPass(lists int64, marked bool) {
	r.t.Helper()
	mark, err := r.store.GetScanState(context.Background(), storedIDsMark)
	if err != nil {
		r.t.Fatal(err)
	}
	if got := r.lists.Load(); got != lists || (mark != "") != marked {
		r.t.Errorf("%d list(s) made and the mark is %q, want %d, and a mark: %t", got, mark, lists, marked)
	}
}

// wantLines compares the counts of the pass's lines so far, all at Info.
func (r *storedIDs) wantLines(counts ...string) {
	r.t.Helper()
	got := r.log.Lines(storedIDsLine)
	if !slices.EqualFunc(got, counts, func(line, want string) bool {
		return strings.HasPrefix(line, "INFO ") && strings.HasSuffix(line, " "+want)
	}) {
		r.t.Errorf("the pass wrote %q, want lines that end in %q", got, counts)
	}
}

func (r *storedIDs) wantNoFailure() {
	r.t.Helper()
	if got := r.log.Failures(); len(got) != 0 {
		r.t.Errorf("logged %q, want no failure", got)
	}
}

// TestAStoredIDOfTheAlbumArtistsIsTakenOff: two finished tracks of a soprano on an
// album of Karajan's hold his id, as his own track does, and MusicBrainz knows no
// such soprano. Her tracks lose the id and with it the portrait lookup kept for
// him, stay finished, move for the next sync, and keep everything else; his does
// not move. She is asked for once.
func TestAStoredIDOfTheAlbumArtistsIsTakenOff(t *testing.T) {
	r := newStoredIDs(t)
	r.finished(karajanID, song(aria1, soprano), song(aria2, soprano), song(overture, "Karajan"))
	if _, err := r.db.Exec(`UPDATE tracks SET tags_json = json_set(tags_json, '$.taggedYear', json('{"year":1950}'))`); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{aria1, aria2} {
		r.stamp(file, func(tr *manifest.Track) {
			tr.MusicBrainzAlbumID, tr.ArtworkMBID = releaseID, releaseID
			tr.DeferPortrait(karajanID, manifest.PortraitName{Name: "Herbert von Karajan", Key: "herbert von karajan"})
		})
	}
	before := r.rows()

	r.turn()

	r.wantIDs(map[string]string{aria1: "", aria2: "", overture: karajanID})
	r.wantUnmoved(before, overture)
	after := r.rows()
	for _, file := range []string{aria1, aria2} {
		was, is := before[file], after[file]
		if was.tags["taggedYear"] == nil || !was.claim {
			t.Fatalf("%s was stored without its hidden year or its kept lookup: %+v", file, was)
		}
		delete(was.tags, "artistMBID")
		if !reflect.DeepEqual(is.tags, was.tags) {
			t.Errorf("%s holds %v, want %v", file, is.tags, was.tags)
		}
		if is.at <= was.at || is.claim {
			t.Errorf("%s is at %d (it was at %d), and the lookup kept for Karajan: %t", file, is.at, was.at, is.claim)
		}
	}
	r.wantSearched(soprano)
	if _, others := r.mb.asked(); len(others) != 0 || r.e.Done() != 0 || len(r.e.SkipReasons()) != 0 {
		t.Errorf("also asked for %q; %d done, skipped %v: want none", others, r.e.Done(), r.e.SkipReasons())
	}
	r.wantPass(1, true)
	r.wantLines("listed=2 another=0 cleared=2 confirmed=0 left=0")
	if lines := append(r.log.Failures(), r.log.Carrying("Karajan", soprano, "K/Arias")...); len(lines) != 0 {
		t.Errorf("logged %q, want no failure, no name and no path", lines)
	}
}

// TestAStoredIDIsReplacedByTheAnswer: what MusicBrainz answers for the performer
// is what her tracks have, asked for once. The id they have already is written
// nowhere, whatever its letter case, and an answer whose id is no id is none.
func TestAStoredIDIsReplacedByTheAnswer(t *testing.T) {
	for _, tc := range []struct{ name, answer, want, counts string }{
		{"her own id", sopranoID, sopranoID, "listed=2 another=2 cleared=0 confirmed=0 left=0"},
		{"the stored id", karajanID, karajanID, "listed=2 another=0 cleared=0 confirmed=2 left=0"},
		{"the stored id in capitals", strings.ToUpper(karajanID), karajanID, "listed=2 another=0 cleared=0 confirmed=2 left=0"},
		{"no valid id", "nobody", "", "listed=2 another=0 cleared=2 confirmed=0 left=0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStoredIDs(t)
			r.finished(karajanID, song(aria1, soprano), song(aria2, soprano), song(overture, "Karajan"))
			before := r.rows()
			r.mb.set(func() { r.mb.ids[soprano] = tc.answer })
			r.turn()
			r.wantIDs(map[string]string{aria1: tc.want, aria2: tc.want, overture: karajanID})
			r.wantUnmoved(before, overture)
			if tc.want == karajanID {
				r.wantUnmoved(before, aria1, aria2)
			}
			r.wantSearched(soprano)
			r.wantPass(1, true)
			r.wantLines(tc.counts)
		})
	}
}

// TestATagThatCannotBeAskedForLosesTheID: where the tags name nobody MusicBrainz
// can be asked about, nobody is found. The web player's evidence lists no such
// row, so this list is the test's own.
func TestATagThatCannotBeAskedForLosesTheID(t *testing.T) {
	r := newStoredIDs(t)
	unnamed := song(aria1, "CD 01")
	unnamed.AlbumArtist = ""
	r.finished(karajanID, unnamed)
	at := r.rows()[aria1].at
	r.e.WithStoredArtistIDs(func(context.Context) ([]enrich.StoredArtistID, error) {
		return []enrich.StoredArtistID{{Path: aria1, IndexedAt: at, ArtistMBID: karajanID}}, nil
	}, r.scanning.Load)
	r.turn()
	r.wantIDs(map[string]string{aria1: ""})
	r.wantSearched()
	r.wantPass(0, true)
}

// TestNoAnswerKeepsTheIDForAnotherPass: MusicBrainz is busy, so the rows keep what
// they have and no mark is set. The next pass is an hour away, with a list of its
// own. Once it has corrected them, neither this process nor the next makes another
// list, and the next reads the mark once.
func TestNoAnswerKeepsTheIDForAnotherPass(t *testing.T) {
	r := newStoredIDs(t)
	r.finished(karajanID, song(aria1, soprano), song(aria2, soprano), song(overture, "Karajan"))
	before := r.rows()
	r.mb.set(func() { r.mb.status = http.StatusServiceUnavailable })
	r.turn()
	r.wantUnmoved(before, aria1, aria2, overture)
	r.wantSearched(soprano, soprano)
	r.wantPass(1, false)

	r.mb.set(func() { r.mb.status = 0 })
	r.after(59 * time.Minute)
	r.turn()
	r.wantUnmoved(before, aria1, aria2, overture)
	r.wantPass(1, false)
	r.after(time.Minute)
	r.turn()
	corrected := map[string]string{aria1: "", aria2: "", overture: karajanID}
	r.wantIDs(corrected)
	r.wantPass(2, true)
	r.wantLines("listed=2 another=0 cleared=0 confirmed=0 left=2", "listed=2 another=0 cleared=2 confirmed=0 left=0")

	asked, _ := r.mb.asked()
	r.finished(karajanID, song(tenorAria, tenor)) // a row for a further list, if one were made
	r.after(48 * time.Hour)
	r.turn()
	r.e = r.enricher()
	r.turn()
	if err := r.store.SetScanState(context.Background(), storedIDsMark, ""); err != nil {
		t.Fatal(err)
	}
	r.turn()
	r.wantSearched(asked...)
	r.wantPass(2, false)
}

// TestThreeFailuresInARowEndThePass: with MusicBrainz down, or with a database
// that takes no write, the pass gives up after three performers and comes back
// after the hour.
func TestThreeFailuresInARowEndThePass(t *testing.T) {
	for _, tc := range []struct {
		name          string
		breaks, mends func(*storedIDs)
	}{
		{
			"MusicBrainz is busy",
			func(r *storedIDs) { r.mb.set(func() { r.mb.status = http.StatusServiceUnavailable }) },
			func(r *storedIDs) { r.mb.set(func() { r.mb.status = 0 }) },
		},
		{
			"no row can be written",
			func(r *storedIDs) {
				r.exec(`CREATE TRIGGER no_write BEFORE UPDATE ON tracks BEGIN SELECT RAISE(ABORT, 'no write'); END`)
			},
			func(r *storedIDs) { r.exec(`DROP TRIGGER no_write`) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStoredIDs(t)
			names, tracks := choir(5)
			r.finished(karajanID, append(tracks, song(overture, "Karajan"))...)
			before := r.rows()
			tc.breaks(r)
			r.turn()
			r.wantUnmoved(before, slices.Collect(maps.Keys(before))...)
			r.wantSearched(names[:3]...)
			r.wantPass(1, false)
			r.wantLines("listed=5 another=0 cleared=0 confirmed=0 left=5")

			tc.mends(r)
			r.turn()
			r.wantPass(1, false)
			r.after(time.Hour)
			r.turn()
			r.wantSearched(append(names[:3:3], names...)...)
			r.wantPass(2, true)
		})
	}
}

func (r *storedIDs) exec(statement string) {
	r.t.Helper()
	if _, err := r.db.Exec(statement); err != nil {
		r.t.Fatal(err)
	}
}

// TestFailuresApartEndNoPass: two failures, an answer and two failures more are no
// sign that MusicBrainz is down, so every performer is asked for.
func TestFailuresApartEndNoPass(t *testing.T) {
	r := newStoredIDs(t)
	names, tracks := choir(5)
	r.finished(karajanID, append(tracks, song(overture, "Karajan"))...)
	r.mb.set(func() {
		r.mb.onSearch = func() {
			r.mb.set(func() {
				r.mb.status = http.StatusServiceUnavailable
				if len(r.mb.searched) == 3 {
					r.mb.status = 0
				}
			})
		}
	})
	r.turn()
	r.wantSearched(names...)
	r.wantPass(1, false)
	r.wantLines("listed=5 another=0 cleared=1 confirmed=0 left=4")
}

// TestAListThatFailsIsMadeAgainAfterAnHour: a list that cannot be made says
// nothing about the library, so it sets no mark.
func TestAListThatFailsIsMadeAgainAfterAnHour(t *testing.T) {
	r := newStoredIDs(t)
	r.finished(karajanID, song(aria1, soprano), song(overture, "Karajan"))
	r.listErr = errors.New("the list failed")
	r.turn()
	r.wantPass(1, false)
	if got := r.log.Failures(); len(got) != 1 || !strings.Contains(got[0], r.listErr.Error()) {
		t.Errorf("logged %q, want the list's failure once", got)
	}
	r.listErr = nil
	r.turn()
	r.wantPass(1, false)
	r.after(time.Hour)
	r.turn()
	r.wantIDs(map[string]string{aria1: "", overture: karajanID})
	r.wantPass(2, true)
}

// TestAFailureThatWillRepeatSettlesTheRow: MusicBrainz refuses the query itself,
// as it will every time, so the rows keep their id and the pass ends all the same.
// The second row asks nothing.
func TestAFailureThatWillRepeatSettlesTheRow(t *testing.T) {
	r := newStoredIDs(t)
	r.finished(karajanID, song(aria1, soprano), song(aria2, soprano), song(overture, "Karajan"))
	before := r.rows()
	r.mb.set(func() { r.mb.status = http.StatusBadRequest })
	r.turn()
	r.wantUnmoved(before, aria1, aria2, overture)
	r.wantSearched(soprano)
	r.wantPass(1, true)
	r.wantLines("listed=2 another=0 cleared=0 confirmed=0 left=2")
}

// TestARowAFingerprintMatchedIsNotLookedUpAgain: a fingerprint may have named the
// tenor, and a lookup by name could lose the right id, so that row is left out. A
// matched row still says whose an id is: Karajan's own is one.
func TestARowAFingerprintMatchedIsNotLookedUpAgain(t *testing.T) {
	r := newStoredIDs(t)
	r.finished(karajanID, song(aria1, soprano), song(tenorAria, tenor), song(overture, "Karajan"))
	const acoustID = "9ff43b6a-4f16-427c-93c2-92307ca505e0"
	if n, err := r.store.ResetEnrichedByPaths(context.Background(), []manifest.AcoustIDMatch{
		{Path: tenorAria, AcoustID: acoustID}, {Path: overture, AcoustID: acoustID}}); n != 2 || err != nil {
		t.Fatalf("queued %d rows again (%v), want 2", n, err)
	}
	for _, file := range []string{tenorAria, overture} {
		r.stamp(file, func(tr *manifest.Track) { tr.ArtistMBID = karajanID })
	}
	before := r.rows()
	r.turn()
	r.wantIDs(map[string]string{aria1: "", tenorAria: karajanID, overture: karajanID})
	r.wantUnmoved(before, tenorAria, overture)
	r.wantSearched(soprano)
	r.wantPass(1, true)
	r.wantLines("listed=1 another=0 cleared=1 confirmed=0 left=0")
}

// TestAStopLeavesTheRowsAndThePassGoesOnAfterIt: the switch turned off, or a
// shutdown, ends the turn where it stands. No further performer is asked for, no
// row is written, nothing is marked or logged as a failure, and the next turn goes
// on with a new list at once, not after the hour.
func TestAStopLeavesTheRowsAndThePassGoesOnAfterIt(t *testing.T) {
	for _, how := range []string{"the switch", "a shutdown"} {
		for _, tc := range []struct {
			when     string
			arrange  func(r *storedIDs, stop func())
			searched []string
			ids      map[string]string
		}{
			{
				"while the list is made",
				func(r *storedIDs, stop func()) { r.onList = stop },
				nil,
				map[string]string{aria1: karajanID, aria2: karajanID, tenorAria: karajanID, overture: karajanID},
			},
			{
				"during the first search",
				func(r *storedIDs, stop func()) { r.mb.set(func() { r.mb.onSearch = stop }) },
				[]string{soprano},
				map[string]string{aria1: karajanID, aria2: karajanID, tenorAria: karajanID, overture: karajanID},
			},
			{
				// The second row's answer is known, so only its write can hear of
				// the stop.
				"once the first row is written",
				func(r *storedIDs, stop func()) {
					r.store.SetSyncHooks(manifest.SyncHooks{Library: func(int64) { stop() }})
				},
				[]string{soprano},
				map[string]string{aria1: sopranoID, aria2: karajanID, tenorAria: karajanID, overture: karajanID},
			},
		} {
			t.Run(how+" "+tc.when, func(t *testing.T) {
				r := newStoredIDs(t)
				r.finished(karajanID, song(aria1, soprano), song(aria2, soprano), song(tenorAria, tenor), song(overture, "Karajan"))
				r.mb.set(func() { r.mb.ids[soprano] = sopranoID })
				before := r.rows()
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				stop := cancel
				if how == "the switch" {
					stop = func() { r.on.Store(false) }
				}
				tc.arrange(r, stop)
				r.e.TurnForTest(ctx)
				r.wantIDs(tc.ids)
				r.wantUnmoved(before, aria2, tenorAria, overture)
				r.wantSearched(tc.searched...)
				r.wantPass(1, false)
				r.wantNoFailure()

				r.onList = nil
				r.mb.set(func() { r.mb.onSearch = nil })
				r.store.SetSyncHooks(manifest.SyncHooks{})
				r.on.Store(true)
				r.turn()
				r.wantIDs(map[string]string{aria1: sopranoID, aria2: sopranoID, tenorAria: "", overture: karajanID})
				r.wantPass(2, true)
			})
		}
	}
}

// TestARowRewrittenDuringItsSearchIsNotStamped: a scan writes the soprano's track
// anew, with another title, while she is searched for. The new title stays, with
// the old id, and nothing is marked. The row then waits for its ordinary lookup,
// which keeps the id, and the pass after that takes it off.
func TestARowRewrittenDuringItsSearchIsNotStamped(t *testing.T) {
	r := newStoredIDs(t)
	r.finished(karajanID, song(aria1, soprano), song(overture, "Karajan"))
	rewrite := func() {
		retagged := song(aria1, soprano)
		retagged.Title, retagged.ArtistMBID = "Retagged", karajanID
		if err := r.store.UpsertTrackBatch(context.Background(), []*manifest.Track{retagged}); err != nil {
			t.Error(err)
		}
	}
	r.mb.set(func() { r.mb.onSearch = rewrite })
	r.turn()
	r.wantIDs(map[string]string{aria1: "queued " + karajanID, overture: karajanID})
	r.wantSearched(soprano)
	r.wantPass(1, false)
	r.wantNoFailure()

	r.mb.set(func() { r.mb.onSearch = nil })
	r.after(time.Hour)
	r.turn()
	r.wantIDs(map[string]string{aria1: karajanID, overture: karajanID})
	r.wantPass(1, false)
	r.turn()
	r.wantIDs(map[string]string{aria1: "", overture: karajanID})
	r.wantPass(2, true)
	if got := r.rows()[aria1].tags["title"]; got != "Retagged" {
		t.Errorf("the title is %v, want Retagged", got)
	}
}

// TestARowThatMovedSinceTheListIsNotLookedUp: a row written anew and finished once
// more between the list and its turn is not the row that was listed, whichever id
// it has now. The list made an hour later judges it as it is then.
func TestARowThatMovedSinceTheListIsNotLookedUp(t *testing.T) {
	for _, tc := range []struct {
		name, id, later string
		searched        []string
	}{
		{"with the listed id", karajanID, "", []string{soprano}},
		{"with another id", sopranoID, sopranoID, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStoredIDs(t)
			r.finished(karajanID, song(aria1, soprano), song(overture, "Karajan"))
			var moved map[string]storedRow
			r.onList = func() {
				r.finished(tc.id, song(aria1, soprano))
				moved = r.rows()
			}
			r.turn()
			if moved == nil {
				t.Fatal("no list was made")
			}
			r.wantUnmoved(moved, aria1, overture)
			r.wantSearched()
			r.wantPass(1, false)
			r.wantNoFailure()

			r.onList = nil
			r.after(time.Hour)
			r.turn()
			r.wantIDs(map[string]string{aria1: tc.later, overture: karajanID})
			r.wantSearched(tc.searched...)
			r.wantPass(2, true)
		})
	}
}

// TestARowQueuedAgainDuringItsSearchStaysQueued: the owner's Retry missing, or a
// fingerprint, asks for the row again while its performer is searched for. That
// leaves the row's version as it is, and the pass's answer must not settle it.
func TestARowQueuedAgainDuringItsSearchStaysQueued(t *testing.T) {
	for _, tc := range []struct {
		name  string
		queue func(*manifest.Store) (int64, error)
	}{
		{"by its artist id", func(s *manifest.Store) (int64, error) {
			return s.ResetEnrichedByArtistMBIDs(context.Background(), []string{karajanID})
		}},
		{"by its path", func(s *manifest.Store) (int64, error) {
			return s.ResetEnrichedByPaths(context.Background(), []manifest.AcoustIDMatch{
				{Path: aria1, AcoustID: "9ff43b6a-4f16-427c-93c2-92307ca505e0"}, {Path: overture}})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStoredIDs(t)
			r.finished(karajanID, song(aria1, soprano), song(overture, "Karajan"))
			before := r.rows()
			queue := func() {
				if n, err := tc.queue(r.store); n != 2 || err != nil {
					t.Errorf("queued %d rows again (%v), want 2", n, err)
				}
			}
			r.mb.set(func() { r.mb.onSearch = queue })
			r.turn()
			r.wantIDs(map[string]string{aria1: "queued " + karajanID, overture: "queued " + karajanID})
			if at := r.rows()[aria1].at; at != before[aria1].at {
				t.Errorf("the row moved from %d to %d", before[aria1].at, at)
			}
			r.wantSearched(soprano)
			r.wantPass(1, false)
			r.wantNoFailure()
		})
	}
}

// TestThePassWaitsForAScanAndForNewFiles: no list is made while a scan runs, or in
// a turn that found a file to enrich.
func TestThePassWaitsForAScanAndForNewFiles(t *testing.T) {
	t.Run("a scan", func(t *testing.T) {
		r := newStoredIDs(t)
		r.finished(karajanID, song(aria1, soprano), song(overture, "Karajan"))
		r.scanning.Store(true)
		r.turn()
		r.wantSearched()
		r.wantPass(0, false)
		r.scanning.Store(false)
		r.turn()
		r.wantIDs(map[string]string{aria1: "", overture: karajanID})
		r.wantPass(1, true)
	})
	t.Run("a new file", func(t *testing.T) {
		r := newStoredIDs(t)
		r.finished(karajanID, song(aria1, soprano), song(overture, "Karajan"))
		if err := r.store.UpsertTrackBatch(context.Background(), []*manifest.Track{song(tenorAria, tenor)}); err != nil {
			t.Fatal(err)
		}
		r.turn()
		r.wantIDs(map[string]string{aria1: karajanID, tenorAria: "", overture: karajanID})
		r.wantSearched(tenor)
		r.wantPass(0, false)
		r.turn()
		r.wantIDs(map[string]string{aria1: "", tenorAria: "", overture: karajanID})
		r.wantPass(1, true)
	})
}

// TestAScanThrowsTheListAway: a turn takes twenty rows. A scan that has begun by
// the next one stops the pass, which goes on after the scan, at once and with a
// new list. So does a look for new files that failed: Run then waits long enough
// for a scan to come and go.
func TestAScanThrowsTheListAway(t *testing.T) {
	for _, tc := range []struct {
		name         string
		begins, ends func(*storedIDs)
	}{
		{"a scan", func(r *storedIDs) { r.scanning.Store(true) }, func(r *storedIDs) { r.scanning.Store(false) }},
		{
			"a failed look for new files",
			func(r *storedIDs) { r.exec(`ALTER TABLE tracks RENAME TO away`) },
			func(r *storedIDs) { r.exec(`ALTER TABLE away RENAME TO tracks`) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStoredIDs(t)
			names, tracks := choir(25)
			r.finished(karajanID, append(tracks, song(overture, "Karajan"))...)
			r.turn()
			r.wantSearched(names[:20]...)
			r.wantPass(1, false)
			tc.begins(r)
			r.turn()
			r.wantSearched(names[:20]...)
			r.wantPass(1, false)
			tc.ends(r)
			r.turn()
			r.wantSearched(names...)
			r.wantPass(2, true)
			r.wantLines("listed=25 another=0 cleared=20 confirmed=0 left=5", "listed=5 another=0 cleared=5 confirmed=0 left=0")
		})
	}
}

// TestAnOrdinaryRowThrowsTheListAway: a new track of Karajan's own arrives once
// twenty of 25 rows are done. It is enriched before the other five, and it gives
// him a second id, so nothing proves whose the id on the five is: they keep it and
// nobody asks for them.
func TestAnOrdinaryRowThrowsTheListAway(t *testing.T) {
	r := newStoredIDs(t)
	names, tracks := choir(25)
	r.finished(karajanID, append(tracks, song(overture, "Karajan"))...)
	before := r.rows()
	r.mb.set(func() { r.mb.ids["Karajan"] = secondID })
	r.turn()
	r.wantSearched(names[:20]...)

	const fifth = "K/Fifth/1.flac"
	if err := r.store.UpsertTrackBatch(context.Background(), []*manifest.Track{song(fifth, "Karajan")}); err != nil {
		t.Fatal(err)
	}
	r.turn()
	r.wantSearched(append(names[:20:20], "Karajan")...)
	r.wantPass(1, false)
	r.turn()
	r.wantSearched(append(names[:20:20], "Karajan")...)
	if got := r.rows()[fifth]; got.tags["artistMBID"] != secondID || !got.finished {
		t.Errorf("Karajan's new track is %+v, want it finished, with %s", got, secondID)
	}
	for _, track := range tracks[20:] {
		r.wantUnmoved(before, track.Path)
	}
	r.wantPass(2, true)
	r.wantLines("listed=25 another=0 cleared=20 confirmed=0 left=5")
}

// TestAListIsThrownAwayWhileLookupsAreOff: with the switch off between two turns
// Run asks for no batch, so it throws the list away itself. Here Karajan has a
// second id once the switch is on again.
func TestAListIsThrownAwayWhileLookupsAreOff(t *testing.T) {
	r := newStoredIDs(t)
	names, tracks := choir(25)
	r.finished(karajanID, append(tracks, song(overture, "Karajan"))...)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	r.e.PollInterval = time.Millisecond
	turns := 0
	r.e.SetOnIdleForTest(func() {
		switch turns++; turns {
		case 1:
			r.on.Store(false)
		case 2:
			r.finished(secondID, song("K/Fifth/1.flac", "Karajan"))
			r.on.Store(true)
		case 3:
			stop()
		}
	})
	r.e.Run(ctx)
	r.wantSearched(names[:20]...)
	r.wantPass(2, true)
	r.wantLines("listed=25 another=0 cleared=20 confirmed=0 left=5")
}

// TestAShutdownBetweenTurnsSaysWhatWasDone: Run ends with five rows of a list
// left, and its line is written all the same.
func TestAShutdownBetweenTurnsSaysWhatWasDone(t *testing.T) {
	r := newStoredIDs(t)
	names, tracks := choir(25)
	r.finished(karajanID, append(tracks, song(overture, "Karajan"))...)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	r.e.SetOnIdleForTest(stop)
	r.e.Run(ctx)
	r.wantSearched(names[:20]...)
	r.wantPass(1, false)
	r.wantLines("listed=25 another=0 cleared=20 confirmed=0 left=5")
}
