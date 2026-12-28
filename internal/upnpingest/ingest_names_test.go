package upnpingest

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/dsn"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/upnp"
)

// Backlog B1823: two songs of a media server that ended up under one made-up
// path had one row between them, which could show one and play the other. Each
// song has a path, a row and a route of its own, the same at every import.

const (
	introPath       = "Chord 2Go/Music/01 - Intro.flac"
	secondIntroPath = "Chord 2Go/Music/01 - Intro (2).flac"
	thirdIntroPath  = "Chord 2Go/Music/01 - Intro (3).flac"
)

// mediaServer answers each Browse by its object ID with the rows a test lists
// there, so that no case hangs on the order in which a walk asks. The container
// named failing does not answer.
type mediaServer struct {
	rows     map[string][]string
	updateID string
	failing  string
}

func (m *mediaServer) Do(_ context.Context, req *http.Request) (*http.Response, error) {
	body := wrapSystemUpdateID(m.updateID)
	if strings.Contains(req.Header.Get("SOAPAction"), "#Browse") {
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		_, rest, _ := strings.Cut(string(raw), "<ObjectID>")
		id, _, _ := strings.Cut(rest, "</ObjectID>")
		rows, listed := m.rows[id]
		if !listed || id == m.failing {
			return nil, fmt.Errorf("mediaServer: no answer for %q", id)
		}
		body = wrapBrowse(`<DIDL-Lite xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:upnp="urn:schemas-upnp-org:metadata-1-0/upnp/">`+
			strings.Join(rows, "")+`</DIDL-Lite>`, len(rows), len(rows))
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
}

// reverse turns every listing of the server round.
func (m *mediaServer) reverse() {
	for _, rows := range m.rows {
		slices.Reverse(rows)
	}
}

// serverFolder is a <container> of the server.
func serverFolder(id, title string) string {
	return `<container id="` + id + `" parentID="p"><dc:title>` + title + `</dc:title>` +
		`<upnp:class>object.container.storageFolder</upnp:class></container>`
}

// serverSong is one song as the server describes it. Its address is its object
// ID's, so both change when the server rebuilds its database (rebuilt).
type serverSong struct {
	id, title, artist, albumArtist, album, genre string
	number                                       int
	size                                         int64
}

func (s serverSong) row() string {
	return fmt.Sprintf(`<item id="%s" parentID="p"><dc:title>%s</dc:title><upnp:class>object.item.audioItem.musicTrack</upnp:class>`+
		`<upnp:artist>%s</upnp:artist><upnp:artist role="AlbumArtist">%s</upnp:artist><upnp:album>%s</upnp:album><upnp:genre>%s</upnp:genre>`+
		`<upnp:originalTrackNumber>%d</upnp:originalTrackNumber>`+
		`<res protocolInfo="http-get:*:audio/x-flac:*" size="%d" duration="0:03:20">%s</res></item>`,
		s.id, s.title, s.artist, s.albumArtist, s.album, s.genre, s.number, s.size, s.address())
}

func (s serverSong) address() string { return "http://h:8200/MediaItems/" + s.id + ".flac" }

func (s serverSong) rebuilt() serverSong {
	s.id = "new-" + s.id
	return s
}

// introOf is the first song, "Intro", of an album of its own.
func introOf(album string, size int64) serverSong {
	return serverSong{id: strings.ToLower(album), title: "Intro", number: 1, size: size,
		artist: "Artist of " + album, albumArtist: "Artist of " + album, album: album, genre: "Pop"}
}

// otherSongs are n songs of names of their own, and the paths they get.
func otherSongs(n int) (songs []serverSong, paths []string) {
	for i := range n {
		songs = append(songs, serverSong{id: fmt.Sprintf("other-%d", i), title: fmt.Sprintf("Other %d", i), number: i + 2,
			size: int64(5000 + i), artist: "Someone", albumArtist: "Someone", album: "Others", genre: "Pop"})
		paths = append(paths, fmt.Sprintf("Chord 2Go/Music/%02d - Other %d.flac", i+2, i))
	}
	return songs, paths
}

// nameRig is one bridge that imports a mediaServer again and again, a minute
// apart by a clock of its own.
type nameRig struct {
	t      *testing.T
	dbPath string
	store  *manifest.Store
	server *mediaServer
	ing    *Ingester
	ids    UpdateIDStore
	now    time.Time
}

func newNameRig(t *testing.T) *nameRig {
	t.Helper()
	r := &nameRig{t: t, dbPath: filepath.Join(t.TempDir(), "bridge.db"), now: time.Unix(1_000_000, 0),
		server: &mediaServer{updateID: "0", rows: map[string][]string{"64": {serverFolder("music", "Music")}}}}
	store, err := manifest.OpenStore(r.dbPath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	r.store = store
	r.restart()
	return r
}

// restart starts the import anew on the same store: it remembers no update ID.
func (r *nameRig) restart() {
	r.t.Helper()
	r.ids = newMemoryUpdateIDStore()
	ing, err := NewIngester(guardTestConfig(), upnp.NewContentDirectoryClient(r.server),
		&stubResolver{controlURL: "http://h:8200/ctl/CD"}, r.store, r.ids)
	if err != nil {
		r.t.Fatalf("NewIngester: %v", err)
	}
	r.ing = ing
}

// lists puts songs into the server's folder "Music", in this order.
func (r *nameRig) lists(songs ...serverSong) {
	r.server.rows["music"] = nil
	for _, s := range songs {
		r.server.rows["music"] = append(r.server.rows["music"], s.row())
	}
}

// walk is the next import, whatever comes of it.
func (r *nameRig) walk(opts Options) ServerIngestResult {
	r.t.Helper()
	r.now = r.now.Add(time.Minute)
	now := r.now
	opts.Now = func() time.Time { return now }
	res, err := r.ing.Run(context.Background(), opts)
	if err != nil || len(res.PerServer) != 1 {
		r.t.Fatalf("Run: %+v, %v", res, err)
	}
	return res.PerServer[0]
}

// imports is the next import, which must run to its end with these counts.
func (r *nameRig) imports(walked, unchanged, reaped int) {
	r.t.Helper()
	if res := r.walk(Options{}); res.Err != nil || res.Walked != walked || res.Unchanged != unchanged || res.Reaped != reaped {
		r.t.Errorf("the import: walked %d, unchanged %d, reaped %d, err %v; want %d, %d, %d and no error",
			res.Walked, res.Unchanged, res.Reaped, res.Err, walked, unchanged, reaped)
	}
}

// holds fails the test unless the store has these songs and no other, each
// shown by the row of its path and played from its own address.
func (r *nameRig) holds(want map[string]serverSong) {
	r.t.Helper()
	ctx := context.Background()
	paths, err := r.store.ListUPnPSourcePathsByServer(ctx, "uuid:test")
	if err != nil {
		r.t.Fatalf("ListUPnPSourcePathsByServer: %v", err)
	}
	slices.Sort(paths)
	if rows, err := r.store.CountTracks(ctx); err != nil || rows != len(paths) || !slices.Equal(paths, slices.Sorted(maps.Keys(want))) {
		r.t.Errorf("the store has %d rows (%v), and routes for\n\t%s\nwant\n\t%s", rows, err,
			strings.Join(paths, "\n\t"), strings.Join(slices.Sorted(maps.Keys(want)), "\n\t"))
	}
	for _, p := range slices.Sorted(maps.Keys(want)) {
		s := want[p]
		row, err := r.store.GetTrack(ctx, p)
		if err != nil || row == nil {
			r.t.Errorf("%s: no row (%v), want one that shows %s", p, err, s.id)
			continue
		}
		shown := serverSong{id: s.id, title: row.Title, artist: row.Artist, albumArtist: row.AlbumArtist, album: row.Album,
			genre: row.Genre, number: s.number, size: row.Size}
		if shown != s || row.TrackNumber == nil || *row.TrackNumber != s.number {
			r.t.Errorf("%s shows %+v, want %+v", p, shown, s)
		}
		route, err := r.store.GetUPnPRouting(ctx, p)
		if err != nil || route == nil || route.ResURL != s.address() || route.ObjectID != s.id {
			r.t.Errorf("%s plays %+v (%v), want %s", p, route, err, s.address())
		}
	}
}

// enrich gives the rows at paths a cover each, as the enricher does.
func (r *nameRig) enrich(paths ...string) {
	r.t.Helper()
	for _, p := range paths {
		row, err := r.store.GetTrack(context.Background(), p)
		if err != nil || row == nil {
			r.t.Fatalf("GetTrack(%s): %v, %v", p, row, err)
		}
		row.ArtworkMBID = "cover of " + p
		if err := r.store.MarkEnriched(context.Background(), row); err != nil {
			r.t.Fatalf("MarkEnriched(%s): %v", p, err)
		}
	}
}

// stillEnriched fails the test for each of paths whose row has lost the cover
// enrich gave it, or is queued for the enricher again.
func (r *nameRig) stillEnriched(paths ...string) {
	r.t.Helper()
	queue, err := r.store.UnenrichedTracks(context.Background(), 1000)
	if err != nil {
		r.t.Fatalf("UnenrichedTracks: %v", err)
	}
	for _, p := range paths {
		row, err := r.store.GetTrack(context.Background(), p)
		if err != nil || row == nil || row.ArtworkMBID != "cover of "+p {
			r.t.Errorf("%s has lost its cover: %+v, %v", p, row, err)
		}
		if slices.ContainsFunc(queue, func(tr manifest.Track) bool { return tr.Path == p }) {
			r.t.Errorf("%s is queued for enrichment again", p)
		}
	}
}

// watermark is the store's cursor: it moves with each row a phone is sent.
func (r *nameRig) watermark() int64 {
	r.t.Helper()
	mark, ok, err := r.store.LibraryWatermark(context.Background())
	if err != nil || !ok {
		r.t.Fatalf("LibraryWatermark: %v, %v", ok, err)
	}
	return mark
}

func TestIngester_Run_TwoSongsOfOneMadeUpPathGetARowEach(t *testing.T) {
	r := newNameRig(t)
	a, b := introOf("A", 1000), introOf("B", 2000)
	// A first import: no stored row says anything, so the smaller one is first.
	r.lists(b, a)
	r.imports(2, 0, 0)
	r.holds(map[string]serverSong{introPath: a, secondIntroPath: b})
	r.enrich(introPath, secondIntroPath)
	mark := r.watermark()

	// The server has rebuilt its database and lists them the other way round.
	a, b = a.rebuilt(), b.rebuilt()
	r.lists(a, b)
	r.imports(2, 2, 0)
	r.holds(map[string]serverSong{introPath: a, secondIntroPath: b})
	r.stillEnriched(introPath, secondIntroPath)
	if now := r.watermark(); now != mark {
		t.Errorf("an import that changed nothing moved the cursor from %d to %d", mark, now)
	}
}

// A library imported before the songs were told apart can hold a row that
// shows one song and plays the other. The song it shows keeps it.
func TestIngester_Run_AMixedRowBecomesTheSongItShows(t *testing.T) {
	// The larger one is shown, so that the sizes alone would give the row away.
	shown, played := introOf("Shown", 2000), introOf("Played", 1000)
	for name, listing := range map[string][]serverSong{
		"the one it shows is listed first": {shown, played}, "the one it plays is listed first": {played, shown},
	} {
		t.Run(name, func(t *testing.T) {
			r := newNameRig(t)
			r.lists(shown)
			r.imports(1, 0, 0)
			r.enrich(introPath)
			if err := r.store.UpsertUPnPRouting(context.Background(), &manifest.UPnPRouting{SourcePath: introPath,
				ServerUDN: "uuid:test", ObjectID: played.id, ResURL: played.address(), LastSeenAt: r.now}); err != nil {
				t.Fatalf("UpsertUPnPRouting: %v", err)
			}

			r.lists(listing...)
			r.imports(2, 1, 0)
			r.holds(map[string]serverSong{introPath: shown, secondIntroPath: played})
			r.stillEnriched(introPath)
		})
	}
}

// twoAlbumsOfOneName puts two albums called "Greatest Hits" side by side into
// the server, each with an "Intro", a song of its own and a "CD1" that begins
// with an "Opening", and returns the paths their songs get.
func (r *nameRig) twoAlbumsOfOneName() map[string]serverSong {
	song := func(artist, title string, number int, size int64) serverSong {
		return serverSong{id: artist + "-" + title, title: title, number: number, size: size,
			artist: artist, albumArtist: artist, album: "Greatest Hits", genre: "Pop"}
	}
	intro1, own1, opening1 := song("Abba", "Intro", 1, 1000), song("Abba", "Alpha", 2, 1100), song("Abba", "Opening", 1, 1200)
	intro2, own2, opening2 := song("Queen", "Intro", 1, 2000), song("Queen", "Beta", 3, 2100), song("Queen", "Opening", 1, 2200)
	r.server.rows["music"] = []string{serverFolder("abba", "Greatest Hits"), serverFolder("queen", "Greatest Hits")}
	r.server.rows["abba"] = []string{intro1.row(), own1.row(), serverFolder("abba-1", "CD1")}
	r.server.rows["queen"] = []string{intro2.row(), own2.row(), serverFolder("queen-1", "CD1")}
	r.server.rows["abba-1"] = []string{opening1.row()}
	r.server.rows["queen-1"] = []string{opening2.row()}
	return map[string]serverSong{
		"Chord 2Go/Music/Greatest Hits/01 - Intro.flac":           intro1,
		"Chord 2Go/Music/Greatest Hits/01 - Intro (2).flac":       intro2,
		"Chord 2Go/Music/Greatest Hits/02 - Alpha.flac":           own1,
		"Chord 2Go/Music/Greatest Hits/03 - Beta.flac":            own2,
		"Chord 2Go/Music/Greatest Hits/CD1/01 - Opening.flac":     opening1,
		"Chord 2Go/Music/Greatest Hits/CD1/01 - Opening (2).flac": opening2,
	}
}

func TestIngester_Run_TwoAlbumsOfOneNameAreOneFolder(t *testing.T) {
	r := newNameRig(t)
	want := r.twoAlbumsOfOneName()
	r.imports(6, 0, 0)
	r.holds(want)
	mark := r.watermark()

	r.server.reverse()
	r.imports(6, 6, 0)
	r.holds(want)
	if now := r.watermark(); now != mark {
		t.Errorf("the same albums listed the other way round moved the cursor from %d to %d", mark, now)
	}
}

func TestIngester_Run_ASongKeepsItsPathWhileOthersComeAndGo(t *testing.T) {
	r := newNameRig(t)
	a, b, c := introOf("A", 1000), introOf("B", 2000), introOf("C", 500)
	// A song that is really called what B's file is.
	real, realPath := introOf("Real", 700), "Chord 2Go/Music/01 - Intro (2) (2).flac"
	real.title = "Intro (2)"
	// Enough others that an import may remove what the server no longer lists.
	others, otherPaths := otherSongs(8)
	step := func(what string, unchanged, reaped int, want map[string]serverSong, listed ...serverSong) {
		t.Helper()
		r.lists(append(listed, others...)...)
		r.imports(len(listed)+len(others), unchanged, reaped)
		for i, p := range otherPaths {
			want[p] = others[i]
		}
		r.holds(want)
		if t.Failed() {
			t.Fatalf("that was: %s", what)
		}
	}

	step("two songs", 0, 0, map[string]serverSong{introPath: a, secondIntroPath: b}, a, b)
	r.enrich(introPath, secondIntroPath)
	step("a third, the smallest", 10, 0, map[string]serverSong{introPath: a, secondIntroPath: b, thirdIntroPath: c}, c, a, b)
	r.stillEnriched(introPath, secondIntroPath)
	r.enrich(thirdIntroPath)

	step("the third alone", 9, 2, map[string]serverSong{thirdIntroPath: c}, c)
	step("the third alone, still", 9, 0, map[string]serverSong{thirdIntroPath: c}, c)
	step("the third alone, a third time", 9, 0, map[string]serverSong{thirdIntroPath: c}, c)
	r.stillEnriched(thirdIntroPath)

	step("the first back", 9, 0, map[string]serverSong{introPath: a, thirdIntroPath: c}, c, a)
	step("the second back", 10, 0, map[string]serverSong{introPath: a, secondIntroPath: b, thirdIntroPath: c}, b, c, a)
	r.enrich(introPath, secondIntroPath)
	step("one really called Intro (2)", 11, 0,
		map[string]serverSong{introPath: a, secondIntroPath: b, thirdIntroPath: c, realPath: real}, real, a, b, c)
	step("and gone again", 11, 1, map[string]serverSong{introPath: a, secondIntroPath: b, thirdIntroPath: c}, c, b, a)
	r.stillEnriched(introPath, secondIntroPath, thirdIntroPath)

	// The second one's number is free then, and still what another song is called.
	d := introOf("D", 3000)
	step("called Intro (2) once more", 11, 0,
		map[string]serverSong{introPath: a, secondIntroPath: b, thirdIntroPath: c, realPath: real}, real, a, b, c)
	step("a new one for the second", 11, 1,
		map[string]serverSong{introPath: a, thirdIntroPath: c, "Chord 2Go/Music/01 - Intro (4).flac": d, realPath: real}, d, real, c, a)
}

// An update of the server, or of how the bridge reads it, changes the tags of
// a whole library at once. The size then says which row is whose.
func TestIngester_Run_SongsWhoseTagsChangeTogetherKeepTheirPaths(t *testing.T) {
	r := newNameRig(t)
	// The larger one came first, so the sizes contradict the names.
	a, b := introOf("A", 2000), introOf("B", 1000)
	r.lists(a)
	r.imports(1, 0, 0)
	r.lists(b, a)
	r.imports(2, 1, 0)
	r.holds(map[string]serverSong{introPath: a, secondIntroPath: b})

	for _, s := range []*serverSong{&a, &b} {
		s.genre, s.albumArtist = "Rock", "Various Artists"
	}
	r.lists(b, a)
	r.imports(2, 0, 0)
	r.holds(map[string]serverSong{introPath: a, secondIntroPath: b})
}

// The size says whose row it is where the details don't, but gives no song a
// row that another one has, nor any where the server sends no size.
func TestIngester_Run_OneSizeIsNotOneSong(t *testing.T) {
	r := newNameRig(t)
	a, b := introOf("A", 1000), introOf("B", 1000)
	r.lists(b)
	r.imports(1, 0, 0)
	r.lists(a, b)
	r.imports(2, 1, 0)
	r.holds(map[string]serverSong{introPath: b, secondIntroPath: a})

	r = newNameRig(t)
	a, b, c := introOf("A", 0), introOf("B", 0), introOf("C", 0)
	others, otherPaths := otherSongs(2)
	r.lists(append(others, a, b)...)
	r.imports(4, 0, 0)
	r.lists(append(others, b)...)
	r.imports(3, 3, 1)
	r.lists(append(others, c)...)
	r.imports(3, 2, 1)
	r.holds(map[string]serverSong{introPath: c, otherPaths[0]: others[0], otherPaths[1]: others[1]})
}

// Copies of one song that nothing but the object ID tells apart: each keeps its
// row while the server keeps the IDs, past the tenth too.
func TestIngester_Run_CopiesOfOneSongKeepTheirRows(t *testing.T) {
	r := newNameRig(t)
	first := introOf("A", 1000)
	first.id = "copy-01"
	copies, want := []serverSong{first}, map[string]serverSong{introPath: first}
	for n := 2; n <= 12; n++ {
		s := first
		s.id = fmt.Sprintf("copy-%02d", n)
		copies = append(copies, s)
		want[fmt.Sprintf("Chord 2Go/Music/01 - Intro (%d).flac", n)] = s
	}
	r.lists(copies...)
	r.imports(12, 0, 0)
	r.holds(want)

	r.server.reverse()
	r.imports(12, 12, 0)
	r.holds(want)
}

// An import that does not reach its end removes nothing and stores no update
// ID, so the next one walks again, and ends as if nothing had happened.
func TestIngester_Run_AFolderCutShortIsWholeAfterTheNextImport(t *testing.T) {
	const gonePath = "Chord 2Go/Music/Greatest Hits/09 - Gone.flac"
	gone := serverSong{id: "gone", title: "Gone", number: 9, size: 900, artist: "Abba", albumArtist: "Abba", album: "Greatest Hits", genre: "Pop"}
	for _, tc := range []struct {
		name    string
		failing string
		opts    Options
	}{
		// The larger songs are listed first here, and only they are reached.
		{"by the budget of songs", "", Options{MaxItems: 2}},
		{"by a second container that does not answer", "abba", Options{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newNameRig(t)
			r.server.updateID = "7"
			want := r.twoAlbumsOfOneName()
			r.server.reverse()
			cutShort := func() {
				t.Helper()
				r.server.failing = tc.failing
				if res := r.walk(tc.opts); res.Err == nil || res.Reaped != 0 {
					t.Errorf("the import cut short: err %v, reaped %d; want an error and nothing removed", res.Err, res.Reaped)
				}
				if id, stored := r.ids.Get("uuid:test"); stored {
					t.Errorf("the import cut short stored the update ID %q", id)
				}
				r.server.failing = ""
			}

			cutShort()
			r.server.rows["abba"] = append(r.server.rows["abba"], gone.row())
			if res := r.walk(Options{}); res.Err != nil || res.Reaped != 0 {
				t.Fatalf("the next import: err %v, reaped %d", res.Err, res.Reaped)
			}
			withGone := maps.Clone(want)
			withGone[gonePath] = gone
			r.holds(withGone)

			r.restart()
			r.server.rows["abba"] = r.server.rows["abba"][:3]
			mark := r.watermark()
			cutShort()
			r.holds(withGone)
			if now := r.watermark(); now != mark {
				t.Errorf("the import cut short moved the cursor from %d to %d", mark, now)
			}
			r.imports(6, 6, 1)
			r.holds(want)
			if id, _ := r.ids.Get("uuid:test"); id != "7" {
				t.Errorf("the whole import stored the update ID %q, want 7", id)
			}
		})
	}
}

// damage makes the row at p one that can't be read, which fails the read of
// all the server's rows, and returns what puts it back as it was.
func (r *nameRig) damage(p string) (repair func()) {
	r.t.Helper()
	ctx := context.Background()
	db, err := sql.Open("sqlite", dsn.File(r.dbPath, "_pragma=busy_timeout(5000)"))
	if err != nil {
		r.t.Fatalf("a second connection: %v", err)
	}
	r.t.Cleanup(func() { _ = db.Close() })
	var tags string
	if err := db.QueryRowContext(ctx, `SELECT tags_json FROM tracks WHERE path = ?`, p).Scan(&tags); err != nil {
		r.t.Fatalf("read the row to damage: %v", err)
	}
	set := func(expr, value string) {
		r.t.Helper()
		if _, err := db.ExecContext(ctx, `UPDATE tracks SET tags_json = `+expr+` WHERE path = ?`, value, p); err != nil {
			r.t.Fatalf("write the row: %v", err)
		}
	}
	set(`json_set(tags_json, '$.size', ?)`, "damaged")
	if rows, err := r.store.ListUPnPTracksByServer(ctx, "uuid:test"); err == nil {
		r.t.Fatalf("the stored rows can still be read: %d of them", len(rows))
	}
	return func() {
		r.t.Helper()
		set(`?`, tags)
	}
}

// One damaged row keeps the import from reading what it stored. It goes on, and
// leaves alone the songs it could then only confuse.
func TestIngester_Run_SongsOfOneNameWaitWhileTheStoredRowsCannotBeRead(t *testing.T) {
	r := newNameRig(t)
	// The larger one came first, so the sizes contradict the names.
	a, b := introOf("A", 2000), introOf("B", 1000)
	others, otherPaths := otherSongs(2)
	missing, added := others[0], others[1]
	r.lists(a, missing)
	r.imports(2, 0, 0)
	r.lists(a, b, missing)
	r.imports(3, 2, 0)
	r.enrich(introPath, secondIntroPath)

	repair := r.damage(otherPaths[0])
	// The server's update ID stays the same from here on. That skips no import
	// after this one, which has songs to catch up on.
	r.server.updateID = "7"
	r.lists(b, a, added)
	r.imports(1, 0, 0)
	repair()
	r.holds(map[string]serverSong{introPath: a, secondIntroPath: b, otherPaths[0]: missing, otherPaths[1]: added})
	r.stillEnriched(introPath, secondIntroPath)
	mark := r.watermark()

	a, b, missing, added = a.rebuilt(), b.rebuilt(), missing.rebuilt(), added.rebuilt()
	r.lists(added, b, missing, a)
	r.imports(4, 4, 0)
	r.holds(map[string]serverSong{introPath: a, secondIntroPath: b, otherPaths[0]: missing, otherPaths[1]: added})
	r.stillEnriched(introPath, secondIntroPath)
	if now := r.watermark(); now != mark {
		t.Errorf("the import after the repair moved the cursor from %d to %d", mark, now)
	}
}

// So does one that is really called what the file of such a song is: the row of
// its plain name may be the other's, whether or not the other is listed.
func TestIngester_Run_ASongCalledLikeAnothersFileWaitsToo(t *testing.T) {
	r := newNameRig(t)
	a, b := introOf("A", 1000), introOf("B", 2000)
	called, calledPath := introOf("Called", 700), "Chord 2Go/Music/01 - Intro (2) (2).flac"
	called.title = "Intro (2)"
	others, otherPaths := otherSongs(2)
	r.lists(a, b, others[0])
	r.imports(3, 0, 0)
	r.lists(a, b, called, others[0])
	r.imports(4, 3, 0)

	repair := r.damage(otherPaths[0])
	r.lists(called, b, a, others[1])
	r.imports(1, 0, 0)
	r.lists(called, a, others[1])
	r.imports(2, 0, 0)
	repair()
	r.holds(map[string]serverSong{introPath: a, secondIntroPath: b, calledPath: called, otherPaths[0]: others[0], otherPaths[1]: others[1]})
}

// The two sides of the comparison are one value each, and a field the server
// did not send is still another than one it sent as zero.
func TestWalkFieldsEqual_AMissingValueIsNotAZero(t *testing.T) {
	number, seconds, dsd := 0, 0.0, false
	for name, set := range map[string]func(*manifest.Track){
		"trackNumber":   func(x *manifest.Track) { x.TrackNumber = &number },
		"year":          func(x *manifest.Track) { x.Year = &number },
		"duration":      func(x *manifest.Track) { x.Duration = &seconds },
		"sampleRate":    func(x *manifest.Track) { x.SampleRate = &seconds },
		"bitsPerSample": func(x *manifest.Track) { x.BitsPerSample = &number },
		"isDSD":         func(x *manifest.Track) { x.IsDSD = &dsd },
	} {
		missing, zero := &manifest.Track{}, &manifest.Track{}
		set(zero)
		if walkFieldsEqual(missing, zero) || walkFieldsEqual(zero, missing) || !walkFieldsEqual(zero, zero) {
			t.Errorf("%s: a missing value and a zero must differ, and a zero equal itself", name)
		}
	}
}
