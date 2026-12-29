package enrich_test

import (
	"bytes"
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
	"github.com/acoseac/1-bit-bridge/internal/formatgate"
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
	ids      map[string]string           // the artists it knows, by name
	status   int                         // its answer to every artist search, while not 0
	answers  map[string]http.HandlerFunc // its answer for one artist instead, by name, or under "" for each
	onSearch func()                      // run before an artist search is answered
	searched []string                    // the names searched for, in order
	others   []string                    // every other request
}

// answerWith answers a search with status and body.
func answerWith(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

// newFakeMusicBrainz is a MusicBrainz that knows nobody, and its address.
func newFakeMusicBrainz(t *testing.T) (m *fakeMusicBrainz, url string) {
	t.Helper()
	m = &fakeMusicBrainz{ids: map[string]string{}, answers: map[string]http.HandlerFunc{}}
	srv := httptest.NewServer(m)
	t.Cleanup(srv.Close)
	return m, srv.URL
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
	var answer http.HandlerFunc
	m.set(func() {
		id, status = m.ids[name], m.status
		if answer = m.answers[name]; answer == nil {
			answer = m.answers[""]
		}
	})
	switch {
	case r.Context().Err() != nil:
		panic(http.ErrAbortHandler)
	case answer != nil:
		answer(w, r)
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
	base  func() string // MusicBrainz's address as it is now, where a test moves it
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
	r := &storedIDs{t: t, store: store, db: db, log: loggingtest.Record(t)}
	r.mb, r.url = newFakeMusicBrainz(t)
	r.on.Store(true)
	r.now.Store(time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC).UnixNano())
	r.e = r.enricher()
	return r
}

// enricher is a new process's enricher over the same store.
func (r *storedIDs) enricher() *enrich.Enricher {
	sw := enrichgate.Enrichment(r.on.Load)
	mb := enrich.NewMusicBrainzClient(r.url, "t", nil, sw)
	if r.base != nil {
		mb = mb.WithLiveBase(r.base)
	}
	e := enrich.NewEnricher(r.store, mb, enrich.NewCoverArtClient(r.url, "t", nil, sw), nil, r.t.TempDir())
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

// movable makes MusicBrainz's address one that can change while the enricher runs, as
// enrich.musicbrainzBaseURL can, and returns what changes it.
func (r *storedIDs) movable() (move func(url string)) {
	var at atomic.Value
	at.Store(r.url)
	r.base = func() string { return at.Load().(string) }
	r.e = r.enricher()
	return func(url string) { at.Store(url) }
}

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

// arrives stores tracks as a scan does, for their ordinary lookup.
func (r *storedIDs) arrives(tracks ...*manifest.Track) {
	r.t.Helper()
	if err := r.store.UpsertTrackBatch(context.Background(), tracks); err != nil {
		r.t.Fatal(err)
	}
}

// finished stores tracks as the enricher leaves them, with id as their artist's.
func (r *storedIDs) finished(id string, tracks ...*manifest.Track) {
	r.t.Helper()
	r.arrives(tracks...)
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
// him, say which id it was, stay finished, move for the next sync, and keep
// everything else; his does not move. She is asked for once.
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
		was.tags["artistMBIDWithdrawn"] = karajanID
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
// they have, the second one with no search of its own, and no mark is set. The next
// pass is an hour away, with a list of its own. Once it has corrected them, neither
// this process nor the next makes another list, and the next reads the mark once.
func TestNoAnswerKeepsTheIDForAnotherPass(t *testing.T) {
	r := newStoredIDs(t)
	r.finished(karajanID, song(aria1, soprano), song(aria2, soprano), song(overture, "Karajan"))
	before := r.rows()
	r.mb.set(func() { r.mb.status = http.StatusServiceUnavailable })
	r.turn()
	r.wantUnmoved(before, aria1, aria2, overture)
	r.wantSearched(soprano)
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

// TestAFailureThatWillRepeatSettlesTheRow: MusicBrainz refuses the soprano's name
// itself (HTTP 400), as it will every time, and answers for the tenor's. Her rows keep
// their id and the pass ends all the same, whatever it answers for him.
func TestAFailureThatWillRepeatSettlesTheRow(t *testing.T) {
	for _, tc := range []struct{ name, answer, want, counts string }{
		{"an id of his own", secondID, secondID, "listed=3 another=1 cleared=0 confirmed=0 left=2"},
		{"the stored id", karajanID, karajanID, "listed=3 another=0 cleared=0 confirmed=1 left=2"},
		{"nobody", "", "", "listed=3 another=0 cleared=1 confirmed=0 left=2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStoredIDs(t)
			r.finished(karajanID, song(aria1, soprano), song(aria2, soprano), song(tenorAria, tenor), song(overture, "Karajan"))
			before := r.rows()
			r.mb.set(func() { r.mb.answers[soprano], r.mb.ids[tenor] = answerWith(http.StatusBadRequest, ""), tc.answer })
			r.turn()
			r.wantIDs(map[string]string{aria1: karajanID, aria2: karajanID, tenorAria: tc.want, overture: karajanID})
			r.wantUnmoved(before, aria1, aria2, overture)
			r.wantSearched(soprano, tenor)
			r.wantPass(1, true)
			r.wantLines(tc.counts)
		})
	}
}

// TestARefusalAloneSettlesNothing: a wrong address can refuse every name, so a refusal
// settles its row only in a pass that had an answer to a request of its own. An id that
// an ordinary lookup left in the cache is no such answer.
func TestARefusalAloneSettlesNothing(t *testing.T) {
	refuses := answerWith(http.StatusBadRequest, "")
	t.Run("every name is refused", func(t *testing.T) {
		r := newStoredIDs(t)
		r.finished(karajanID, song(aria1, soprano), song(aria2, soprano), song(tenorAria, tenor), song(overture, "Karajan"))
		before := r.rows()
		r.mb.set(func() { r.mb.answers[""] = refuses })
		r.turn()
		r.wantUnmoved(before, aria1, aria2, tenorAria, overture)
		r.wantSearched(soprano, tenor)
		r.wantPass(1, false)
		r.wantLines("listed=3 another=0 cleared=0 confirmed=0 left=3")

		r.mb.set(func() { r.mb.answers = nil })
		r.after(time.Hour)
		r.turn()
		r.wantIDs(map[string]string{aria1: "", aria2: "", tenorAria: "", overture: karajanID})
		r.wantSearched(soprano, tenor, soprano, tenor)
		r.wantPass(2, true)
	})
	t.Run("the other id was in the cache", func(t *testing.T) {
		r := newStoredIDs(t)
		r.finished(karajanID, song(aria1, soprano), song(aria2, tenor), song(overture, "Karajan"))
		r.arrives(song(tenorAria, tenor))
		r.mb.set(func() { r.mb.ids[tenor] = secondID })
		r.turn()
		r.wantPass(0, false)
		r.mb.set(func() { r.mb.answers[soprano] = refuses })
		r.turn()
		r.wantIDs(map[string]string{aria1: karajanID, aria2: secondID, tenorAria: secondID, overture: karajanID})
		r.wantSearched(tenor, soprano)
		r.wantPass(1, false)
	})
	t.Run("the other tag names nobody", func(t *testing.T) {
		// The web player's evidence lists no such row, so this list is the test's own.
		r := newStoredIDs(t)
		unnamed := song(aria2, "CD 01")
		unnamed.AlbumArtist = ""
		r.finished(karajanID, song(aria1, soprano), unnamed)
		rows := r.rows()
		r.e.WithStoredArtistIDs(func(context.Context) ([]enrich.StoredArtistID, error) {
			return []enrich.StoredArtistID{
				{Path: aria1, IndexedAt: rows[aria1].at, ArtistMBID: karajanID},
				{Path: aria2, IndexedAt: rows[aria2].at, ArtistMBID: karajanID}}, nil
		}, r.scanning.Load)
		r.mb.set(func() { r.mb.answers[soprano] = refuses })
		r.turn()
		r.wantIDs(map[string]string{aria1: karajanID, aria2: ""})
		r.wantSearched(soprano)
		r.wantPass(0, false)
	})
}

// TestAnEarlierAnswerSettlesARefusal: an answer says that the address is MusicBrainz's.
// That outlives a list that is thrown away and the end of a pass, so a refused name settles
// its row in a list that has no answer of its own.
func TestAnEarlierAnswerSettlesARefusal(t *testing.T) {
	refuses := answerWith(http.StatusBadRequest, "")
	t.Run("before the list was thrown away", func(t *testing.T) {
		const last = "K/Lieder/1.flac"
		r := newStoredIDs(t)
		names, tracks := choir(20)
		r.finished(karajanID, append(tracks, song(last, soprano), song(overture, "Karajan"))...)
		before := r.rows()
		r.mb.set(func() { r.mb.answers[soprano] = refuses })
		r.turn()
		r.wantSearched(names...)
		r.scanning.Store(true)
		r.turn()
		r.scanning.Store(false)
		r.turn()
		r.wantUnmoved(before, last)
		r.wantSearched(append(names, soprano)...)
		r.wantPass(2, true)
	})
	t.Run("in an earlier pass", func(t *testing.T) {
		r := newStoredIDs(t)
		r.finished(karajanID, song(aria1, soprano), song(tenorAria, tenor), song(overture, "Karajan"))
		r.mb.set(func() { r.mb.answers[soprano] = answerWith(http.StatusServiceUnavailable, "") })
		r.turn()
		r.wantPass(1, false)
		r.mb.set(func() { r.mb.answers[soprano] = refuses })
		r.after(time.Hour)
		r.turn()
		r.wantIDs(map[string]string{aria1: karajanID, tenorAria: "", overture: karajanID})
		r.wantSearched(soprano, tenor, soprano)
		r.wantPass(2, true)
	})
}

// TestRefusedNamesEndNoPass: MusicBrainz is not down while it refuses names, so three in a
// row do not keep the pass from the fourth performer, whose answer settles them all.
func TestRefusedNamesEndNoPass(t *testing.T) {
	r := newStoredIDs(t)
	names, tracks := choir(4)
	r.finished(karajanID, append(tracks, song(overture, "Karajan"))...)
	r.mb.set(func() {
		for _, name := range names[:3] {
			r.mb.answers[name] = answerWith(http.StatusBadRequest, "")
		}
	})
	r.turn()
	r.wantSearched(names...)
	r.wantPass(1, true)
	r.wantLines("listed=4 another=0 cleared=1 confirmed=0 left=3")
}

// TestARefusalSettlesForItsAddressAlone: MusicBrainz's address can change while the
// bridge runs. A refusal settles its row beside an answer from the address that gave it,
// while that one is configured as the list ends, so none of these passes sets the mark.
func TestARefusalSettlesForItsAddressAlone(t *testing.T) {
	const alto = "Silent Alto"
	refuses := answerWith(http.StatusBadRequest, "")
	for _, tc := range []struct {
		name          string
		during        bool                        // the address changes during the first search, not after it
		first, second map[string]http.HandlerFunc // what each address answers but nobody
		asked, then   []string                    // the names searched for at each
		kept          []string                    // the rows that keep Karajan's id
	}{
		{
			"an answer, then an address that refuses every name", false,
			nil, map[string]http.HandlerFunc{"": refuses},
			[]string{soprano}, []string{alto, tenor}, []string{aria2, tenorAria},
		},
		{
			"an answer the address changed under", true,
			nil, map[string]http.HandlerFunc{"": refuses},
			[]string{soprano}, []string{alto, tenor}, []string{aria2, tenorAria},
		},
		{
			"a refusal and an answer, then an address that answers", false,
			map[string]http.HandlerFunc{soprano: refuses}, nil,
			[]string{soprano, alto}, []string{tenor}, []string{aria1},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStoredIDs(t)
			move := r.movable()
			second, url := newFakeMusicBrainz(t)
			r.finished(karajanID, song(aria1, soprano), song(aria2, alto), song(tenorAria, tenor), song(overture, "Karajan"))
			before := r.rows()
			r.mb.set(func() { r.mb.answers = tc.first })
			second.set(func() { second.answers = tc.second })
			if tc.during {
				r.mb.set(func() { r.mb.onSearch = func() { move(url) } })
			} else {
				// Once the first row is written, its search has ended.
				r.store.SetSyncHooks(manifest.SyncHooks{Library: func(int64) { move(url) }})
			}
			r.turn()
			want := map[string]string{aria1: "", aria2: "", tenorAria: "", overture: karajanID}
			for _, file := range tc.kept {
				want[file] = karajanID
			}
			r.wantIDs(want)
			r.wantUnmoved(before, tc.kept...)
			r.wantSearched(tc.asked...)
			if then, _ := second.asked(); !slices.Equal(then, tc.then) {
				t.Errorf("the second address was asked for %q, want %q", then, tc.then)
			}
			r.wantPass(1, false)

			second.set(func() { second.answers = nil })
			r.after(time.Hour)
			r.turn()
			r.wantIDs(map[string]string{aria1: "", aria2: "", tenorAria: "", overture: karajanID})
			r.wantPass(2, true)
		})
	}
}

// TestAFailedSearchIsNoAnswer: a search that ends in anything but MusicBrainz's list or
// a refusal of the name says nothing about the performer, a 200 without the list
// included. The row keeps its id, the log says why, three such performers in a row end
// the pass, and the next pass corrects them all, in the same process.
func TestAFailedSearchIsNoAnswer(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer http.HandlerFunc
	}{
		{"the connection ends before the answer", func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }},
		{"HTTP 401", answerWith(http.StatusUnauthorized, "")},
		{"HTTP 403", answerWith(http.StatusForbidden, "")},
		{"HTTP 404", answerWith(http.StatusNotFound, "")},
		{"a page that is not JSON", answerWith(http.StatusOK, "<html>Sign in</html>")},
		{"an object with nothing in it", answerWith(http.StatusOK, `{}`)},
		{"an error with status 200", answerWith(http.StatusOK, `{"error":"The search server is busy."}`)},
		{"null", answerWith(http.StatusOK, `null`)},
		{"null for the list", answerWith(http.StatusOK, `{"artists":null}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStoredIDs(t)
			names, tracks := choir(5)
			r.finished(karajanID, append(tracks, song(overture, "Karajan"))...)
			before := r.rows()
			r.mb.set(func() { r.mb.answers[""] = tc.answer })
			r.turn()
			r.wantUnmoved(before, slices.Collect(maps.Keys(before))...)
			r.wantSearched(names[:3]...)
			r.wantPass(1, false)
			r.wantLines("listed=5 another=0 cleared=0 confirmed=0 left=5")
			if got := r.log.Lines("MB artist search"); len(got) != 3 {
				t.Errorf("logged %q for the searches, want a line for each of the three", got)
			}

			r.mb.set(func() { r.mb.answers = nil })
			r.after(time.Hour)
			r.turn()
			for file, row := range r.rows() {
				if id := row.tags["artistMBID"]; file != overture && id != nil {
					t.Errorf("%s has the artist id %v, want none", file, id)
				}
			}
			r.wantSearched(append(names[:3:3], names...)...)
			r.wantPass(2, true)
		})
	}
}

// TestASearchWithAListMissingIsNoAnswer: a tag with two credits is searched for whole, then
// by its first. Where one of the two answers has no list, nobody can say that MusicBrainz
// does not know her, or that it refuses her name, unless the other answer names her. The
// alto beside her has an answer each time, so a refusal alone would settle its row.
func TestASearchWithAListMissingIsNoAnswer(t *testing.T) {
	const both, alto = soprano + "; " + tenor, "Silent Alto"
	type answers = map[string]http.HandlerFunc
	noList, refuses := answerWith(http.StatusOK, `{}`), answerWith(http.StatusBadRequest, "")
	for _, tc := range []struct {
		name     string
		answers  answers // to the two searches, where not with the artists it knows
		id, want string  // hers at MusicBrainz, and what her track then has
		marked   bool
	}{
		{"the first, and the second names her", answers{both: noList}, sopranoID, sopranoID, true},
		{"the first, and the second names nobody", answers{both: noList}, "", karajanID, false},
		{"the second, and the first names nobody", answers{soprano: noList}, "", karajanID, false},
		{"the first, and the second is refused", answers{both: noList, soprano: refuses}, "", karajanID, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStoredIDs(t)
			r.finished(karajanID, song(aria1, both), song(aria2, alto), song(overture, "Karajan"))
			r.mb.set(func() { r.mb.answers, r.mb.ids[soprano] = tc.answers, tc.id })
			r.turn()
			r.wantIDs(map[string]string{aria1: tc.want, aria2: "", overture: karajanID})
			r.wantSearched(both, soprano, alto)
			r.wantPass(1, tc.marked)
		})
	}
}

// TestAnAnswerWithoutAListIsAMissToAnOrdinaryLookup: only the pass tells an answer without a
// list from one that names nobody. An ordinary lookup goes on to the next of the tag's
// credits, logs nothing and keeps nothing for the performer's other tracks. Where that
// credit is refused, it says and keeps the refusal alone.
func TestAnAnswerWithoutAListIsAMissToAnOrdinaryLookup(t *testing.T) {
	const both = soprano + "; " + tenor
	type answers = map[string]http.HandlerFunc
	noList, refuses := answerWith(http.StatusOK, `{}`), answerWith(http.StatusBadRequest, "")
	for _, tc := range []struct {
		name          string
		answers       answers
		asked, logged []string
	}{
		{"for each credit", answers{"": noList}, []string{both, soprano, both, soprano}, nil},
		{
			"for the first, and the second is refused", answers{both: noList, soprano: refuses}, []string{both, soprano},
			[]string{"ERROR MB artist search component=enricher artist=" + both + " err=musicbrainz: HTTP 400: "},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStoredIDs(t)
			r.arrives(song(aria1, both), song(aria2, both))
			r.mb.set(func() { r.mb.answers = tc.answers })
			r.turn()
			r.wantIDs(map[string]string{aria1: "", aria2: ""})
			r.wantSearched(tc.asked...)
			if got := r.log.Lines("MB artist search"); !slices.Equal(got, tc.logged) {
				t.Errorf("logged %q for the searches, want %q", got, tc.logged)
			}
		})
	}
}

// TestAListOfOtherArtistsNamesNobody: MusicBrainz answers with its nearest names, none of
// them the soprano's. That is an answer: it knows no such soprano.
func TestAListOfOtherArtistsNamesNobody(t *testing.T) {
	r := newStoredIDs(t)
	r.finished(karajanID, song(aria1, soprano), song(overture, "Karajan"))
	r.mb.set(func() {
		r.mb.answers[soprano] = answerWith(http.StatusOK, `{"artists":[{"id":"`+secondID+`","name":"Another Soprano","score":60}]}`)
	})
	r.turn()
	r.wantIDs(map[string]string{aria1: "", overture: karajanID})
	r.wantPass(1, true)
}

// TestThePassKeepsNoFailureForOrdinaryLookups: a search of the pass's own fails. A new track
// of the soprano's is then looked up as if the pass had never asked for her.
func TestThePassKeepsNoFailureForOrdinaryLookups(t *testing.T) {
	r := newStoredIDs(t)
	r.finished(karajanID, song(aria1, soprano), song(overture, "Karajan"))
	r.mb.set(func() { r.mb.answers[soprano] = answerWith(http.StatusNotFound, "") })
	r.turn()
	r.wantPass(1, false)
	r.arrives(song(aria2, soprano))
	r.mb.set(func() { r.mb.answers, r.mb.ids[soprano] = nil, sopranoID })
	r.turn()
	r.wantIDs(map[string]string{aria1: karajanID, aria2: sopranoID, overture: karajanID})
	r.wantSearched(soprano, soprano)
}

// TestACachedFailureDoesNotKeepThePassFromAsking: an ordinary track of the soprano's was
// looked up while MusicBrainz answered 404, which the enricher keeps until the process
// ends, so that her other tracks don't ask again. The pass asks for her all the same.
func TestACachedFailureDoesNotKeepThePassFromAsking(t *testing.T) {
	r := newStoredIDs(t)
	r.finished(karajanID, song(aria1, soprano), song(overture, "Karajan"))
	r.arrives(song(aria2, soprano))
	r.mb.set(func() { r.mb.answers[soprano] = answerWith(http.StatusNotFound, "") })
	r.turn()
	r.wantIDs(map[string]string{aria1: karajanID, aria2: "", overture: karajanID})
	r.wantSearched(soprano)
	r.wantPass(0, false)

	r.mb.set(func() { r.mb.answers, r.mb.ids[soprano] = nil, sopranoID })
	r.turn()
	r.wantIDs(map[string]string{aria1: sopranoID, aria2: "", overture: karajanID})
	r.wantSearched(soprano, soprano)
	r.wantPass(1, true)
}

// TestAPerformerIsAskedForOnceInAPass: three tracks of a performer whose search fails are
// one failure, so the pass gets to the performer after her. It asks for her again an
// hour later.
func TestAPerformerIsAskedForOnceInAPass(t *testing.T) {
	const encore = "K/Arias/0.flac"
	r := newStoredIDs(t)
	r.finished(karajanID, song(encore, soprano), song(aria1, soprano), song(aria2, soprano), song(tenorAria, tenor),
		song(overture, "Karajan"))
	before := r.rows()
	r.mb.set(func() { r.mb.answers[soprano] = answerWith(http.StatusServiceUnavailable, "") })
	r.turn()
	r.wantIDs(map[string]string{encore: karajanID, aria1: karajanID, aria2: karajanID, tenorAria: "", overture: karajanID})
	r.wantUnmoved(before, encore, aria1, aria2, overture)
	r.wantSearched(soprano, tenor)
	r.wantPass(1, false)
	r.wantLines("listed=4 another=0 cleared=1 confirmed=0 left=3")

	r.mb.set(func() { r.mb.answers = nil })
	r.after(time.Hour)
	r.turn()
	r.wantIDs(map[string]string{encore: "", aria1: "", aria2: "", tenorAria: "", overture: karajanID})
	r.wantSearched(soprano, tenor, soprano)
	r.wantPass(2, true)
}

// TestANewListAsksForNoFailedNameAgain: a scan throws the list away after the soprano's
// search failed. The list made after it belongs to the same pass: it does not ask for
// her again, her rows still keep the library from its mark, and she is asked for once
// the hour has passed. A name MusicBrainz refuses is not asked for again either, and does
// not keep the mark away.
func TestANewListAsksForNoFailedNameAgain(t *testing.T) {
	for _, status := range []int{http.StatusServiceUnavailable, http.StatusNotFound, http.StatusBadRequest} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			r := newStoredIDs(t)
			names, tracks := choir(25)
			r.finished(karajanID, append(tracks, song(aria1, soprano), song(aria2, soprano), song(tenorAria, soprano),
				song(overture, "Karajan"))...)
			before := r.rows()
			r.mb.set(func() { r.mb.answers[soprano] = answerWith(status, "") })
			r.turn()
			r.wantSearched(append([]string{soprano}, names[:17]...)...)
			r.scanning.Store(true)
			r.turn()
			r.scanning.Store(false)
			r.turn()
			searched := append([]string{soprano}, names...)
			r.wantSearched(searched...)
			r.wantUnmoved(before, aria1, aria2, tenorAria)
			r.wantPass(2, status == http.StatusBadRequest)
			r.wantLines("listed=28 another=0 cleared=17 confirmed=0 left=11", "listed=11 another=0 cleared=8 confirmed=0 left=3")
			if status == http.StatusBadRequest {
				return
			}

			r.mb.set(func() { r.mb.answers = nil })
			r.after(time.Hour)
			r.turn()
			r.wantSearched(append(searched, soprano)...)
			r.wantPass(3, true)
		})
	}
}

// TestACorrectedRowSaysWhichIDItLost: the app keeps one id for an artist, so a row that
// only arrives without one cannot tell it that the old id was another's. A row the pass
// stamped names the id it took off, whether another took its place or none: in the store,
// in the manifest, whole and by pages, and in the delta since before the pass. A row it
// confirmed, one whose name was refused and one it never took have no such key.
func TestACorrectedRowSaysWhichIDItLost(t *testing.T) {
	const alto, bass, bassAria = "Silent Alto", "Known Bass", "K/Arias/4.flac"
	ctx := context.Background()
	r := newStoredIDs(t)
	r.finished(karajanID, song(aria1, soprano), song(aria2, alto), song(tenorAria, tenor), song(bassAria, bass),
		song(overture, "Karajan"))
	r.mb.set(func() {
		r.mb.ids[soprano], r.mb.ids[bass] = sopranoID, karajanID
		r.mb.answers[tenor] = answerWith(http.StatusBadRequest, "")
	})
	var since int64
	for _, row := range r.rows() {
		since = max(since, row.at)
	}
	r.turn()
	r.wantIDs(map[string]string{aria1: sopranoID, aria2: "", tenorAria: karajanID, bassAria: karajanID, overture: karajanID})
	r.wantPass(1, true)

	stored := map[string]any{}
	for file, row := range r.rows() {
		if id, ok := row.tags["artistMBIDWithdrawn"]; ok {
			stored[file] = id
		}
	}
	want := map[string]any{aria1: karajanID, aria2: karajanID}
	if !maps.Equal(stored, want) {
		t.Errorf("the rows with a withdrawn id are %v, want %v", stored, want)
	}
	provider := manifest.NewProvider(r.store, manifest.NewScanner(nil, r.store, ""))
	for _, tc := range []struct {
		name   string
		tracks int
		write  func(io.Writer) error
	}{
		{"the whole manifest", 5, func(w io.Writer) error {
			return provider.WriteManifest(ctx, w, time.Time{}, formatgate.Set{})
		}},
		{"a page of it", 5, func(w io.Writer) error {
			page, err := provider.BuildManifestPage(ctx, "", 100, formatgate.Set{})
			return errors.Join(err, json.NewEncoder(w).Encode(page))
		}},
		{"the delta", 2, func(w io.Writer) error {
			return provider.WriteManifest(ctx, w, time.Unix(0, since), formatgate.Set{})
		}},
	} {
		var body bytes.Buffer
		if err := tc.write(&body); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		var sent struct {
			Tracks []map[string]any `json:"tracks"`
		}
		if err := json.Unmarshal(body.Bytes(), &sent); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		withdrawn := map[string]any{}
		for _, track := range sent.Tracks {
			if id, ok := track["artistMBIDWithdrawn"]; ok {
				withdrawn[track["path"].(string)] = id
			}
		}
		if len(sent.Tracks) != tc.tracks || !maps.Equal(withdrawn, want) {
			t.Errorf("%s has %d tracks and the withdrawn ids %v, want %d and %v", tc.name, len(sent.Tracks), withdrawn, tc.tracks, want)
		}
	}
}

// TestAnOrdinaryLookupTakesAWithdrawnIDBack: once her row is looked up again MusicBrainz
// names the withdrawn id for the soprano herself. The row then has it as her own and no
// longer says that it is another's.
func TestAnOrdinaryLookupTakesAWithdrawnIDBack(t *testing.T) {
	r := newStoredIDs(t)
	r.finished("", song(aria1, soprano))
	r.stamp(aria1, func(tr *manifest.Track) { tr.ArtistMBIDWithdrawn = karajanID })
	if n, err := r.store.ResetEnrichedMisses(context.Background()); n != 1 || err != nil {
		t.Fatalf("queued %d rows again (%v), want 1", n, err)
	}
	r.mb.set(func() { r.mb.ids[soprano] = karajanID })
	r.turn()
	r.wantIDs(map[string]string{aria1: karajanID})
	if id, ok := r.rows()[aria1].tags["artistMBIDWithdrawn"]; ok {
		t.Errorf("the row has the id %s and says that %v was withdrawn", karajanID, id)
	}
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

// TestRowsThatMovedAreNoFailures: three rows are written anew between the list and their
// turn. That says nothing about MusicBrainz or the database, so the pass goes on to the
// fourth, which did not move, and corrects it in the same turn.
func TestRowsThatMovedAreNoFailures(t *testing.T) {
	r := newStoredIDs(t)
	names, tracks := choir(4)
	r.finished(karajanID, append(tracks, song(overture, "Karajan"))...)
	var moved map[string]storedRow
	r.onList = func() {
		_, again := choir(3)
		r.finished(karajanID, again...)
		moved = r.rows()
	}
	r.turn()
	if moved == nil {
		t.Fatal("no list was made")
	}
	for _, track := range tracks[:3] {
		r.wantUnmoved(moved, track.Path)
	}
	r.wantSearched(names[3])
	r.wantPass(1, false)
	r.wantLines("listed=4 another=0 cleared=1 confirmed=0 left=3")
	r.wantNoFailure()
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
