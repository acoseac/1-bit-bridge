package librarycat

import (
	"math/rand"
	"reflect"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/dupes"
)

var epoch = time.Unix(0, 0).UTC()

func build(rows ...Row) *Catalog {
	b := New()
	for _, r := range rows {
		b.Add(r)
	}
	return b.Build(epoch)
}

// TestAlbumPartitionMatchesDupes is THE contract test. If the catalog's
// grouping and dupes.KeyFor's AlbumID ever disagree, an album tile in
// the browser and an album tile on the phone are different albums —
// which is the one thing this whole package exists to prevent.
func TestAlbumPartitionMatchesDupes(t *testing.T) {
	rows := []Row{
		{Path: "Artist/Album/01 - A.flac", Title: "A", Artist: "Artist", Album: "Album", Year: 2001},
		{Path: "Artist/Album/02 - B.flac", Title: "B", Artist: "Artist", Album: "Album", Year: 2001},
		{Path: "2go/Music/Aerosmith/O, YEAH!/01-Mama Kin.dsf"},
		{Path: "2go/Music/Aerosmith/O, YEAH!/02-Dream On.dsf"},
		{Path: "V/Comp [2014]/03. T.flac", AlbumArtist: "Various Artists", Album: "Comp [2014]"},
		{Path: "X/Alph/1.flac", AlbumArtist: "Alphaville; Deutsches Filmorchester", Album: "Alph"},
		{Path: "X/Alph/2.flac", AlbumArtist: "Alphaville", Album: "Alph"},
	}
	cat := build(rows...)

	// Group the same rows independently through dupes and require the
	// two partitions to be identical as SETS OF PATH SETS.
	viaDupes := map[string][]string{}
	for _, r := range rows {
		k := dupes.KeyFor(r.dupeRow()).AlbumID
		viaDupes[k] = append(viaDupes[k], r.Path)
	}
	viaCatalog := map[string][]string{}
	for _, a := range cat.Albums {
		viaCatalog[a.ID] = append([]string(nil), a.TrackPaths...)
	}
	if len(viaDupes) != len(viaCatalog) {
		t.Fatalf("partition size: dupes %d albums, catalog %d", len(viaDupes), len(viaCatalog))
	}
	for key, paths := range viaDupes {
		got, ok := viaCatalog[HashID(key)]
		if !ok {
			t.Fatalf("dupes album %q has no catalog counterpart", key)
		}
		sort.Strings(paths)
		gotCopy := append([]string(nil), got...)
		sort.Strings(gotCopy)
		if !reflect.DeepEqual(paths, gotCopy) {
			t.Errorf("album %q members: dupes %v, catalog %v", key, paths, gotCopy)
		}
	}
}

// TestUntaggedRowsSplitByDirectory is the measured case: on the
// reference library 1,943 tracks carry no album tag, and a raw-tag
// GROUP BY collapses all of them into one absurd 1,943-track
// pseudo-album. The path-inferred fallback is what splits them.
func TestUntaggedRowsSplitByDirectory(t *testing.T) {
	cat := build(
		Row{Path: "2go/Music/Aerosmith/O, YEAH!/01-Mama Kin.dsf"},
		Row{Path: "2go/Music/Aerosmith/O, YEAH!/02-Dream On.dsf"},
		Row{Path: "2go/Music/Dire Straits/Brothers in Arms/01-So Far Away.flac"},
	)
	if len(cat.Albums) != 2 {
		t.Fatalf("got %d albums, want 2 — untagged rows must split by directory, "+
			"not collapse into one bucket", len(cat.Albums))
	}
	byTitle := map[string]Album{}
	for _, a := range cat.Albums {
		byTitle[a.Title] = a
	}
	if a, ok := byTitle["O, YEAH!"]; !ok || a.TrackCount != 2 || a.AlbumArtist != "Aerosmith" {
		t.Errorf("Aerosmith album not derived from the path: %+v", a)
	}
	if _, ok := byTitle["Brothers in Arms"]; !ok {
		t.Errorf("Dire Straits album not derived from the path; got %v", byTitle)
	}
}

// TestDiscInferenceOrdersMultiDiscAlbums is the single most likely
// real-world breakage: discNumber is tagged on 38 of 15,370 rows on
// the reference library, so a catalog that ordered on raw tags would
// interleave both discs of every box set.
func TestDiscInferenceOrdersMultiDiscAlbums(t *testing.T) {
	// Disc folders "CD 2" and "CD 10" are chosen so LEXICOGRAPHIC PATH
	// ORDER INVERTS numeric disc order ("CD 10" < "CD 2" as strings).
	// Without that inversion a fixture passes even when the sort has
	// fallen back to path — which is how the first two versions of this
	// test passed under a control that broke the ordering. The
	// directory component dominates a path compare, so varying only the
	// filenames is not enough.
	cat := build(
		Row{Path: "A/Set/CD 10/01 D10T1.flac", Album: "Set", AlbumArtist: "A"},
		Row{Path: "A/Set/CD 2/02 D2T2.flac", Album: "Set", AlbumArtist: "A"},
		Row{Path: "A/Set/CD 2/01 D2T1.flac", Album: "Set", AlbumArtist: "A"},
		Row{Path: "A/Set/CD 10/02 D10T2.flac", Album: "Set", AlbumArtist: "A"},
	)
	if len(cat.Albums) != 1 {
		t.Fatalf("disc subfolders must stay ONE album, got %d", len(cat.Albums))
	}
	a := cat.Albums[0]
	if a.DiscCount != 2 {
		t.Errorf("DiscCount = %d, want 2", a.DiscCount)
	}
	want := []string{
		"A/Set/CD 2/01 D2T1.flac",
		"A/Set/CD 2/02 D2T2.flac",
		"A/Set/CD 10/01 D10T1.flac",
		"A/Set/CD 10/02 D10T2.flac",
	}
	if !reflect.DeepEqual(a.TrackPaths, want) {
		t.Errorf("track order = %v, want %v", a.TrackPaths, want)
	}
}

// TestFoldIsInputOrderIndependent — every tie-break resolves on values,
// never on arrival order or map iteration. Cheap, and it catches the
// whole class at once.
func TestFoldIsInputOrderIndependent(t *testing.T) {
	rows := []Row{
		{Path: "A/X/1.flac", Album: "X", AlbumArtist: "A", Artist: "A", Genre: "Rock; Pop",
			Composer: "Beethoven, Ludwig van", Codec: "FLAC", SampleRate: 44100, BitsPerSample: 16, IndexedAt: 10},
		{Path: "A/X/2.flac", Album: "X", AlbumArtist: "A", Artist: "A; B", Genre: "Rock",
			Composer: "Ludwig van Beethoven", Codec: "FLAC", SampleRate: 96000, BitsPerSample: 24, IndexedAt: 20},
		{Path: "B/Y/1.flac", Album: "Y", AlbumArtist: "B", Artist: "B", Genre: "Jazz",
			Codec: "MP3", SampleRate: 44100, IndexedAt: 5},
		{Path: "C/Z/1.dsf", Album: "Z", AlbumArtist: "C", IsDSD: true, Codec: "DSF", IndexedAt: 7},
	}
	base := build(rows...)
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 12; i++ {
		shuffled := append([]Row(nil), rows...)
		rng.Shuffle(len(shuffled), func(a, b int) { shuffled[a], shuffled[b] = shuffled[b], shuffled[a] })
		if got := build(shuffled...); !reflect.DeepEqual(got, base) {
			t.Fatalf("catalog differs after shuffle %d — the fold is order-dependent", i)
		}
	}
}

// TestPrimaryAlbumTileIsStable — albumIDs[0] is the cover a genre or
// artist tile renders, so a set-order fold would reshuffle it on every
// rebuild and the index would visibly flicker.
func TestPrimaryAlbumTileIsStable(t *testing.T) {
	rows := []Row{
		{Path: "A/Big/1.flac", Album: "Big", AlbumArtist: "A", Genre: "Rock"},
		{Path: "A/Big/2.flac", Album: "Big", AlbumArtist: "A", Genre: "Rock"},
		{Path: "A/Big/3.flac", Album: "Big", AlbumArtist: "A", Genre: "Rock"},
		{Path: "B/Small/1.flac", Album: "Small", AlbumArtist: "B", Genre: "Rock"},
	}
	first := build(rows...).Genres[0].AlbumIDs[0]
	rng := rand.New(rand.NewSource(7))
	for i := 0; i < 8; i++ {
		s := append([]Row(nil), rows...)
		rng.Shuffle(len(s), func(a, b int) { s[a], s[b] = s[b], s[a] })
		if got := build(s...).Genres[0].AlbumIDs[0]; got != first {
			t.Fatalf("primary tile changed between rebuilds: %q → %q", first, got)
		}
	}
}

// The artist ids the tests below give their rows.
const (
	mainArtistID  = "11111111-1111-4111-8111-111111111111"
	guestArtistID = "22222222-2222-4222-8222-222222222222"
)

// artistIDs is every artist row of a catalog, by name, with the id it shows.
func artistIDs(c *Catalog) map[string]string {
	ids := map[string]string{}
	for _, a := range c.Artists {
		ids[a.Name] = a.ArtistMBID
	}
	return ids
}

// TestSecondaryArtistsGetRows mirrors the client: every "; " segment of
// BOTH credits gets an artist row, so a featured credit is findable
// without owning album identity. The track's artist id is the first
// credit's alone.
func TestSecondaryArtistsGetRows(t *testing.T) {
	cat := build(
		Row{Path: "A/X/1.flac", Album: "X", AlbumArtist: "Alphaville", Artist: "Alphaville; Marian Gold",
			ArtistMBID: mainArtistID},
	)
	got := artistIDs(cat)
	for _, name := range []string{"Alphaville", "Marian Gold"} {
		if _, ok := got[name]; !ok {
			t.Errorf("both credits must get rows, got %v", got)
		}
	}
	if got["Alphaville"] != mainArtistID || got["Marian Gold"] != "" {
		t.Errorf("artist ids = %v, want Alphaville's alone: the id was looked up for the first credit", got)
	}
	// The album artist still owns album identity.
	if len(cat.Albums) != 1 || cat.Albums[0].AlbumArtist != "Alphaville" {
		t.Errorf("album artist = %q, want Alphaville", cat.Albums[0].AlbumArtist)
	}
}

// TestARowsArtistIDGoesToTheNameItWasLookedUpFor: a row holds one artist id
// and may name several artists, and the picture and the biography follow the
// id. So only a name it was looked up for takes it, and none where the row does
// not say whose it is (backlog B1800). Here that is one name at most; two share
// it in TestABandWithAGuestOnEveryTrackKeepsItsID. Each case lists every artist
// row it makes, so a name that lost its row fails too.
func TestARowsArtistIDGoesToTheNameItWasLookedUpFor(t *testing.T) {
	for _, tc := range []struct {
		name string
		row  Row
		want map[string]string
	}{
		{
			"a performer on a compilation",
			Row{Path: "V/Comp/1.flac", Album: "Comp", AlbumArtist: "Various Artists", Artist: "Obscure Soprano"},
			map[string]string{"Obscure Soprano": mainArtistID, "Various Artists": ""},
		},
		{
			"the album artist is the tag's second credit",
			Row{Path: "A/X/1.flac", Album: "X", AlbumArtist: "Alphaville", Artist: "Marian Gold; Alphaville"},
			map[string]string{"Marian Gold": mainArtistID, "Alphaville": ""},
		},
		{
			"two album artists",
			Row{Path: "A/X/1.flac", Album: "X", AlbumArtist: "Alphaville; Marian Gold", Artist: "Obscure Soprano"},
			map[string]string{"Obscure Soprano": mainArtistID, "Alphaville": "", "Marian Gold": ""},
		},
		{
			"a band whose name is a number",
			Row{Path: "A/X/1.flac", Album: "X", AlbumArtist: "Alphaville", Artist: "311"},
			map[string]string{"311": mainArtistID, "Alphaville": ""},
		},
		{
			"a band whose name is symbols",
			Row{Path: "A/X/1.flac", Album: "X", AlbumArtist: "Alphaville", Artist: "!!!"},
			map[string]string{"!!!": mainArtistID, "Alphaville": ""},
		},
		{
			"a folder label, never asked for, with one album artist",
			Row{Path: "A/X/CD 01/1.flac", Album: "X", AlbumArtist: "Abdullah Ibrahim", Artist: "CD 01"},
			map[string]string{"Abdullah Ibrahim": mainArtistID, "CD 01": ""},
		},
		{
			"the same label in a spelling the catalog shortens",
			Row{Path: "A/X/CD 01/1.flac", Album: "X", AlbumArtist: "Abdullah Ibrahim", Artist: "CD [01]"},
			map[string]string{"Abdullah Ibrahim": mainArtistID, "CD": ""},
		},
		{
			"a folder label with two album artists",
			Row{Path: "A/X/CD 01/1.flac", Album: "X", AlbumArtist: "Alphaville; Marian Gold", Artist: "CD 01"},
			map[string]string{"Alphaville": "", "Marian Gold": "", "CD 01": ""},
		},
		{
			"a folder label on a compilation",
			Row{Path: "V/Comp/CD 01/1.flac", Album: "Comp", AlbumArtist: "Various Artists", Artist: "CD 01"},
			map[string]string{"Various Artists": "", "CD 01": ""},
		},
		{
			"a folder label and no album artist",
			Row{Path: "A/X/CD 01/1.flac", Album: "X", Artist: "CD 01"},
			map[string]string{"CD 01": ""},
		},
		{
			"a folder label the catalog shortens, and no album artist",
			Row{Path: "A/X/CD 01/1.flac", Album: "X", Artist: "CD [01]"},
			map[string]string{"CD": ""},
		},
		{
			"a placeholder that may be a real entry's name",
			Row{Path: "A/X/1.flac", Album: "X", AlbumArtist: "Alphaville", Artist: "Various Artists"},
			map[string]string{"Alphaville": "", "Various Artists": ""},
		},
		{
			"another placeholder",
			Row{Path: "A/X/1.flac", Album: "X", AlbumArtist: "Alphaville", Artist: "Unknown"},
			map[string]string{"Alphaville": "", "Unknown": ""},
		},
		{
			"no artist tag, the folder naming one",
			Row{Path: "Alphaville/X/1.flac", Album: "X"},
			map[string]string{"Alphaville": ""},
		},
		{
			"no artist tag, and an album artist",
			Row{Path: "Marian Gold/X/1.flac", Album: "X", AlbumArtist: "Alphaville"},
			map[string]string{"Marian Gold": "", "Alphaville": ""},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.row.ArtistMBID = mainArtistID
			if got := artistIDs(build(tc.row)); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("artist ids = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestABandWithAGuestOnEveryTrackKeepsItsID: "Band feat. Guest" is one name to
// the catalog, so the band's own row comes from the album artist alone. The
// lookup narrows the tag to the band, and that row takes the id as well, however
// the tag spells the band.
func TestABandWithAGuestOnEveryTrackKeepsItsID(t *testing.T) {
	for _, tc := range []struct{ artist, shown string }{
		{"Band feat. Guest", "Band feat. Guest"},
		{"Band ft. Guest", "Band ft. Guest"},
		{"Band / Guest", "Band / Guest"},
		{"Band, Conductor", "Band, Conductor"},
		{"Band* feat. Guest", "Band feat. Guest"},
		{"Band [123] feat. Guest", "Band feat. Guest"},
	} {
		t.Run(tc.artist, func(t *testing.T) {
			track := Row{Album: "X", AlbumArtist: "Band", Artist: tc.artist, ArtistMBID: mainArtistID}
			first, second := track, track
			first.Path, second.Path = "B/X/1.flac", "B/X/2.flac"
			want := map[string]string{"Band": mainArtistID, tc.shown: mainArtistID}
			if got := artistIDs(build(first, second)); !reflect.DeepEqual(got, want) {
				t.Errorf("artist ids = %v, want %v", got, want)
			}
		})
	}
}

// TestNoGuestOrPlaceholderTakesTheLeadCreditsID: an album artist who is not the
// tag's lead credit takes no id from it. Nor does one who is, where that name is
// a placeholder, as the tag writes it or as the catalog cleans it.
func TestNoGuestOrPlaceholderTakesTheLeadCreditsID(t *testing.T) {
	for _, tc := range []struct{ artist, shown, albumArtist string }{
		{"Lead feat. Guest", "Lead feat. Guest", "Guest"},
		{"Lead; Guest", "Lead", "Guest"},
		{"Unknown feat. Guest", "Unknown feat. Guest", "Unknown"},
		{"CD [01] feat. Guest", "CD feat. Guest", "CD"},
		{"Unknown [12] feat. Guest", "Unknown feat. Guest", "Unknown"},
	} {
		t.Run(tc.artist, func(t *testing.T) {
			row := Row{Path: "A/X/1.flac", Album: "X", AlbumArtist: tc.albumArtist, Artist: tc.artist,
				ArtistMBID: mainArtistID}
			want := map[string]string{tc.shown: mainArtistID, tc.albumArtist: ""}
			if got := artistIDs(build(row)); !reflect.DeepEqual(got, want) {
				t.Errorf("artist ids = %v, want %v", got, want)
			}
		})
	}
}

// TestAGuestsOwnTracksGiveTheirID: the id a name shows is its rows' most common
// one, so a guest on more tracks than they have of their own showed the main
// artist's.
func TestAGuestsOwnTracksGiveTheirID(t *testing.T) {
	guest := Row{Album: "X", AlbumArtist: "Alphaville", Artist: "Alphaville; Marian Gold", ArtistMBID: mainArtistID}
	first, second := guest, guest
	first.Path, second.Path = "A/X/1.flac", "A/X/2.flac"
	cat := build(first, second,
		Row{Path: "M/Y/1.flac", Album: "Y", AlbumArtist: "Marian Gold", Artist: "Marian Gold", ArtistMBID: guestArtistID})
	want := map[string]string{"Alphaville": mainArtistID, "Marian Gold": guestArtistID}
	if got := artistIDs(cat); !reflect.DeepEqual(got, want) {
		t.Errorf("artist ids = %v, want %v", got, want)
	}
}

// wantArtistIDs builds the rows in the order given and in reverse, and compares
// the id of every artist row with want each time: which of an artist's rows came
// first must not decide what the artist shows.
func wantArtistIDs(t *testing.T, want map[string]string, rows ...Row) {
	t.Helper()
	reversed := slices.Clone(rows)
	slices.Reverse(reversed)
	for _, order := range []struct {
		name string
		rows []Row
	}{{"as listed", rows}, {"reversed", reversed}} {
		if got := artistIDs(build(order.rows...)); !reflect.DeepEqual(got, want) {
			t.Errorf("rows %s: artist ids = %v, want %v", order.name, got, want)
		}
	}
}

// TestAPerformerDoesNotShowTheAlbumArtistsID: before B1825 the lookup of a
// performer MusicBrainz did not know went on to the album artist and stored that
// artist's id on the performer's track, and a row with an id is not looked up
// again. Where a track of the album artist's own carries the same id, it is the
// album artist's, and the performer shows none (backlog B1911).
func TestAPerformerDoesNotShowTheAlbumArtistsID(t *testing.T) {
	for _, tc := range []struct {
		name string
		rows []Row
		want map[string]string
	}{
		{
			"the album artist has a track of their own",
			[]Row{
				{Path: "K/Arias/1.flac", Album: "Arias", AlbumArtist: "Karajan", Artist: "Obscure Soprano", ArtistMBID: mainArtistID},
				{Path: "K/Overtures/1.flac", Album: "Overtures", AlbumArtist: "Karajan", Artist: "Karajan", ArtistMBID: mainArtistID},
			},
			map[string]string{"Karajan": mainArtistID, "Obscure Soprano": ""},
		},
		{
			"that track has no album artist tag",
			[]Row{
				{Path: "K/Arias/1.flac", Album: "Arias", AlbumArtist: "Karajan", Artist: "Obscure Soprano", ArtistMBID: mainArtistID},
				{Path: "K/Overtures/1.flac", Album: "Overtures", Artist: "Karajan", ArtistMBID: mainArtistID},
			},
			map[string]string{"Karajan": mainArtistID, "Obscure Soprano": ""},
		},
		{
			// ∆ is U+2206, a symbol like the marks beside it. The lookup's
			// comparison folds both names to nothing, which is not one name.
			"two different names, both of symbols alone",
			[]Row{
				{Path: "T/X/1.flac", Album: "X", AlbumArtist: "∆", Artist: "!!!", ArtistMBID: mainArtistID},
				{Path: "T/X/2.flac", Album: "X", AlbumArtist: "∆", Artist: "∆", ArtistMBID: mainArtistID},
			},
			map[string]string{"∆": mainArtistID, "!!!": ""},
		},
		{
			// A file's own id is stored in the letter case of its tag.
			"the same id in capitals on the album artist's track",
			[]Row{
				{Path: "K/Arias/1.flac", Album: "Arias", AlbumArtist: "Karajan", Artist: "Obscure Soprano", ArtistMBID: "abcdefab-1111-4111-8111-111111111111"},
				{Path: "K/Overtures/1.flac", Album: "Overtures", AlbumArtist: "Karajan", Artist: "Karajan", ArtistMBID: "ABCDEFAB-1111-4111-8111-111111111111"},
			},
			map[string]string{"Karajan": "ABCDEFAB-1111-4111-8111-111111111111", "Obscure Soprano": ""},
		},
	} {
		t.Run(tc.name, func(t *testing.T) { wantArtistIDs(t, tc.want, tc.rows...) })
	}
}

// TestAPerformerKeepsAnIDNotProvenTheAlbumArtists: nothing says that the id on a
// performer's row is the album artist's where the album artist's own tracks do
// not carry it, or carry a second one. Nor does a row that only looks like such
// a track: each of the last four would prove it if it were one.
func TestAPerformerKeepsAnIDNotProvenTheAlbumArtists(t *testing.T) {
	aria := Row{Path: "K/Arias/1.flac", Album: "Arias", AlbumArtist: "Karajan", Artist: "Obscure Soprano", ArtistMBID: mainArtistID}
	for _, tc := range []struct {
		name string
		rows []Row
		want map[string]string
	}{
		{
			"the album artist has no track of their own",
			nil,
			map[string]string{"Karajan": "", "Obscure Soprano": mainArtistID},
		},
		{
			"their own tracks carry another id",
			[]Row{{Path: "K/Overtures/1.flac", Album: "Overtures", AlbumArtist: "Karajan", Artist: "Karajan", ArtistMBID: guestArtistID}},
			map[string]string{"Karajan": guestArtistID, "Obscure Soprano": mainArtistID},
		},
		{
			"their own tracks carry two ids",
			[]Row{
				{Path: "K/Overtures/1.flac", Album: "Overtures", AlbumArtist: "Karajan", Artist: "Karajan", ArtistMBID: mainArtistID},
				{Path: "K/Overtures/2.flac", Album: "Overtures", AlbumArtist: "Karajan", Artist: "Karajan", ArtistMBID: guestArtistID},
			},
			map[string]string{"Karajan": mainArtistID, "Obscure Soprano": mainArtistID},
		},
		{
			"their track has no album tag, the folder naming one",
			[]Row{{Path: "K/Overtures/1.flac", AlbumArtist: "Karajan", Artist: "Karajan", ArtistMBID: mainArtistID}},
			map[string]string{"Karajan": mainArtistID, "Obscure Soprano": mainArtistID},
		},
		{
			"a track has no artist tag, the folder naming them",
			[]Row{{Path: "Karajan/Overtures/1.flac", Album: "Overtures", ArtistMBID: mainArtistID}},
			map[string]string{"Karajan": "", "Obscure Soprano": mainArtistID},
		},
		{
			"they are the first of two artists on their track",
			[]Row{{Path: "K/Overtures/1.flac", Album: "Overtures", AlbumArtist: "Karajan", Artist: "Karajan; Somebody", ArtistMBID: mainArtistID}},
			map[string]string{"Karajan": mainArtistID, "Somebody": "", "Obscure Soprano": mainArtistID},
		},
		{
			"they are the first of two album artists on their track",
			[]Row{{Path: "K/Overtures/1.flac", Album: "Overtures", AlbumArtist: "Karajan; Berliner Philharmoniker", Artist: "Karajan", ArtistMBID: mainArtistID}},
			map[string]string{"Karajan": mainArtistID, "Berliner Philharmoniker": "", "Obscure Soprano": mainArtistID},
		},
	} {
		t.Run(tc.name, func(t *testing.T) { wantArtistIDs(t, tc.want, append(tc.rows, aria)...) })
	}
}

// TestAnIDThePerformersOwnTrackCarriesKeepsItsVotes: one track of an album of the
// soprano's own carries the id as well, so it may be the soprano's after all, and
// the two votes from Karajan's album count. Without them the soprano's other id
// would win by two to one, and as one vote they would leave a tie, which that
// other id wins as the lower of the two.
func TestAnIDThePerformersOwnTrackCarriesKeepsItsVotes(t *testing.T) {
	wantArtistIDs(t, map[string]string{"Karajan": guestArtistID, "Obscure Soprano": guestArtistID},
		Row{Path: "K/Arias/1.flac", Album: "Arias", AlbumArtist: "Karajan", Artist: "Obscure Soprano", ArtistMBID: guestArtistID},
		Row{Path: "K/Arias/2.flac", Album: "Arias", AlbumArtist: "Karajan", Artist: "Obscure Soprano", ArtistMBID: guestArtistID},
		Row{Path: "K/Overtures/1.flac", Album: "Overtures", AlbumArtist: "Karajan", Artist: "Karajan", ArtistMBID: guestArtistID},
		Row{Path: "S/Recital/1.flac", Album: "Recital", AlbumArtist: "Obscure Soprano", Artist: "Obscure Soprano", ArtistMBID: guestArtistID},
		Row{Path: "S/Songs/1.flac", Album: "Songs", AlbumArtist: "Obscure Soprano", Artist: "Obscure Soprano", ArtistMBID: mainArtistID},
		Row{Path: "S/Songs/2.flac", Album: "Songs", AlbumArtist: "Obscure Soprano", Artist: "Obscure Soprano", ArtistMBID: mainArtistID},
	)
}

// TestAPerformerKeepsTheIDWhereNoOneArtistHasTheAlbum: a row that names two album
// artists, none or a placeholder names no one artist the id could be instead of
// the performer's. Karajan's own track carries the id in every case, and so does
// a track with the placeholder for its artist, which is nobody's own.
func TestAPerformerKeepsTheIDWhereNoOneArtistHasTheAlbum(t *testing.T) {
	aria := Row{Path: "K/Arias/1.flac", Album: "Arias", Artist: "Obscure Soprano", ArtistMBID: mainArtistID}
	overture := Row{Path: "K/Overtures/1.flac", Album: "Overtures", AlbumArtist: "Karajan", Artist: "Karajan", ArtistMBID: mainArtistID}
	for _, tc := range []struct {
		name, albumArtist string
		rows              []Row
		want              map[string]string
	}{
		{
			"two album artists", "Karajan; Berliner Philharmoniker", nil,
			map[string]string{"Karajan": mainArtistID, "Berliner Philharmoniker": "", "Obscure Soprano": mainArtistID},
		},
		{
			"no album artist tag", "", nil,
			map[string]string{"Karajan": mainArtistID, "Obscure Soprano": mainArtistID},
		},
		{
			"a placeholder", "Various Artists",
			[]Row{{Path: "V/Comp/1.flac", Album: "Comp", AlbumArtist: "Various Artists", Artist: "Various Artists", ArtistMBID: mainArtistID}},
			map[string]string{"Karajan": mainArtistID, "Various Artists": "", "Obscure Soprano": mainArtistID},
		},
		{
			"a placeholder as written", "CD [01]",
			[]Row{{Path: "V/Comp/1.flac", Album: "Comp", AlbumArtist: "CD [01]", Artist: "CD [01]", ArtistMBID: mainArtistID}},
			map[string]string{"Karajan": mainArtistID, "CD": "", "Obscure Soprano": mainArtistID},
		},
		{
			// As written it is no placeholder and is looked up, so the name the
			// catalog shortens it to has the id (artistIDOwners).
			"a placeholder once cleaned", "Unknown [12]",
			[]Row{{Path: "V/Comp/1.flac", Album: "Comp", AlbumArtist: "Unknown [12]", Artist: "Unknown [12]", ArtistMBID: mainArtistID}},
			map[string]string{"Karajan": mainArtistID, "Unknown": mainArtistID, "Obscure Soprano": mainArtistID},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			aria := aria
			aria.AlbumArtist = tc.albumArtist
			wantArtistIDs(t, tc.want, append(tc.rows, aria, overture)...)
		})
	}
}

// TestANameThatMayBeTheAlbumArtistsKeepsTheID: a performer and an album artist
// whose names differ can be one artist, whose id is then right for both rows. The
// album artist has a track of their own with the id in each case, which would
// take it from a name that is surely another's.
func TestANameThatMayBeTheAlbumArtistsKeepsTheID(t *testing.T) {
	for _, tc := range []struct{ performer, albumArtist string }{
		{"Herbert von Karajan", "Karajan"},
		{"Karajan, Herbert von", "Herbert von Karajan"},
		{"The Carpenters", "Carpenters"},
		{"The Who", "Who"},
		{"Björk", "Bjork"},
		{"Band feat. Guest", "Band"},
		{"U2 feat. Guest", "U2"},
	} {
		t.Run(tc.performer, func(t *testing.T) {
			wantArtistIDs(t, map[string]string{tc.performer: mainArtistID, tc.albumArtist: mainArtistID},
				Row{Path: "A/X/1.flac", Album: "X", AlbumArtist: tc.albumArtist, Artist: tc.performer, ArtistMBID: mainArtistID},
				Row{Path: "A/Y/1.flac", Album: "Y", AlbumArtist: tc.albumArtist, Artist: tc.albumArtist, ArtistMBID: mainArtistID},
			)
		})
	}
}

// TestAlbumTitleIsDisplayCleaned — the routed library's folder names
// carry bracket cruft, and the tile must read like the phone's.
func TestAlbumTitleIsDisplayCleaned(t *testing.T) {
	cat := build(Row{Path: "A/x.flac", AlbumArtist: "A", Album: "Almost Heaven [1991]"})
	if got := cat.Albums[0].Title; got != "Almost Heaven" {
		t.Errorf("title = %q, want %q", got, "Almost Heaven")
	}
}

// TestCommonDirComparesWholeSegments — a prefix compare would return a
// directory that exists on neither member.
func TestCommonDirComparesWholeSegments(t *testing.T) {
	for _, tc := range []struct {
		dirs []string
		want string
	}{
		{[]string{"A/Live", "A/Live Deluxe"}, "A"},
		{[]string{"A/Set/CD 01", "A/Set/CD 02"}, "A/Set"},
		{[]string{"A/Album", "A/Album"}, "A/Album"},
		{[]string{"A/X", "B/Y"}, ""},
		{[]string{"A/X"}, "A/X"},
		{nil, ""},
	} {
		if got := commonDir(tc.dirs); got != tc.want {
			t.Errorf("commonDir(%v) = %q, want %q", tc.dirs, got, tc.want)
		}
	}
}

// TestRoutedFlags — an album is "routed" only when EVERY member is,
// so a mixed album isn't wrongly greyed out when its upstream drops.
func TestRoutedFlags(t *testing.T) {
	all := build(
		Row{Path: "2go/A/X/1.flac", Album: "X", AlbumArtist: "A", RoutedUDN: "uuid:1"},
		Row{Path: "2go/A/X/2.flac", Album: "X", AlbumArtist: "A", RoutedUDN: "uuid:1"},
	).Albums[0]
	if !all.Routed || len(all.RoutedUDNs) != 1 {
		t.Errorf("fully routed album: Routed=%v UDNs=%v", all.Routed, all.RoutedUDNs)
	}
	mixed := build(
		Row{Path: "A/X/1.flac", Album: "X", AlbumArtist: "A"},
		Row{Path: "A/X/2.flac", Album: "X", AlbumArtist: "A", RoutedUDN: "uuid:1"},
	).Albums[0]
	if mixed.Routed {
		t.Error("a mixed album must not report as fully routed")
	}
}

// TestLocalPathsAreTheSongsOnThisBridgesDisks, in the album's own order, whatever
// else it draws from. A path of another device's song can be a folder's here too,
// so nobody may take one for a file.
func TestLocalPathsAreTheSongsOnThisBridgesDisks(t *testing.T) {
	row := func(path string, track int, udn string) Row {
		return Row{Path: path, Track: track, TrackTagged: true, Album: "X", AlbumArtist: "A", RoutedUDN: udn}
	}
	for _, tc := range []struct {
		name string
		rows []Row
		want []string
	}{
		{"all here", []Row{row("A/X/2.flac", 2, ""), row("A/X/1.flac", 1, "")}, []string{"A/X/1.flac", "A/X/2.flac"}},
		{"none here", []Row{row("A/X/1.flac", 1, "uuid:1"), row("B/X/2.flac", 2, "uuid:2")}, nil},
		{"some here", []Row{row("A/X/3.flac", 3, ""), row("A/X/2.flac", 2, "uuid:1"), row("B/X/1.flac", 1, "")}, []string{"B/X/1.flac", "A/X/3.flac"}},
	} {
		if got := build(tc.rows...).Albums[0]; !slices.Equal(got.LocalPaths, tc.want) || len(got.TrackPaths) != len(tc.rows) {
			t.Errorf("%s: LocalPaths = %v of %v, want %v", tc.name, got.LocalPaths, got.TrackPaths, tc.want)
		}
	}
}

// TestAddedAtIsMinIndexedAt — MIN, not MAX. indexed_at is bumped by
// nine writers, so MAX means one enrichment retry makes the whole
// library read as "just added"; MIN degrades gracefully because a
// variant write bumps only the row it touched.
func TestAddedAtIsMinIndexedAt(t *testing.T) {
	a := build(
		Row{Path: "A/X/1.flac", Album: "X", AlbumArtist: "A", IndexedAt: 300},
		Row{Path: "A/X/2.flac", Album: "X", AlbumArtist: "A", IndexedAt: 100},
		Row{Path: "A/X/3.flac", Album: "X", AlbumArtist: "A", IndexedAt: 200},
	).Albums[0]
	if a.AddedAt != 100 {
		t.Errorf("AddedAt = %d, want 100 (the minimum)", a.AddedAt)
	}
	if a.UpdatedAt != 300 {
		t.Errorf("UpdatedAt = %d, want 300 (the maximum)", a.UpdatedAt)
	}
}

func TestTrackAlbumIndex(t *testing.T) {
	cat := build(Row{Path: "A/X/1.flac", Album: "X", AlbumArtist: "A"})
	id, ok := cat.AlbumIDForPath("A/X/1.flac")
	if !ok || id != cat.Albums[0].ID {
		t.Errorf("AlbumIDForPath = %q,%v; want %q,true", id, ok, cat.Albums[0].ID)
	}
	if _, ok := cat.AlbumIDForPath("nope"); ok {
		t.Error("unknown path must miss")
	}
}

func TestHashIDIsBoundedAlphabet(t *testing.T) {
	for _, key := range []string{"", "a|b|1999", "../etc/passwd", "Ünïcödé; ok/slash"} {
		id := HashID(key)
		if len(id) != 16 {
			t.Errorf("HashID(%q) length %d, want 16", key, len(id))
		}
		for _, r := range id {
			if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
				t.Errorf("HashID(%q) = %q contains a non-hex rune %q — the route regex "+
					"must be able to validate it before any lookup", key, id, r)
			}
		}
	}
}

// TestSearchMatchesOnTheSortKey pins the property that makes search
// behave the way a listener expects: matching runs on the SORT KEY, so
// it is diacritic-folded, punctuation-stripped and article-stripped.
// A display-name substring match would find none of these.
func TestSearchMatchesOnTheSortKey(t *testing.T) {
	cat := build(
		Row{Path: "A/1.flac", AlbumArtist: "The Beatles", Album: "Revolver", Artist: "The Beatles"},
		Row{Path: "B/1.flac", AlbumArtist: "Éric Serra", Album: "Le Grand Bleu", Artist: "Éric Serra"},
		Row{Path: "C/1.flac", AlbumArtist: "a-ha", Album: "Hunting High and Low", Artist: "a-ha"},
		Row{Path: "D/1.flac", AlbumArtist: "Diana Krall", Album: "Wallflower", Artist: "Diana Krall"},
	)
	for _, tc := range []struct {
		q         string
		wantAlbum string
	}{
		{"beatles", "Revolver"},         // leading article stripped from the key
		{"eric", "Le Grand Bleu"},       // diacritic folded
		{"aha", "Hunting High and Low"}, // punctuation stripped
		{"krall", "Wallflower"},         // album matches on its ARTIST too
		{"wallflower", "Wallflower"},
		{"REVOLVER", "Revolver"}, // case-insensitive via the key
	} {
		albums, _ := cat.Search(tc.q, 10)
		found := false
		for _, h := range albums {
			if h.Name == tc.wantAlbum {
				found = true
			}
		}
		if !found {
			t.Errorf("Search(%q) did not surface album %q; got %v", tc.q, tc.wantAlbum, names(albums))
		}
	}
	if a, ar := cat.Search("", 10); a != nil || ar != nil {
		t.Error("an empty query must match nothing, not everything")
	}
	if a, _ := cat.Search("zzzznope", 10); len(a) != 0 {
		t.Errorf("a non-matching query returned %v", names(a))
	}
}

// TestSearchPrefersPrefixMatches — a listener typing "wall" wants
// "Wallflower" before an album that merely contains the word.
func TestSearchPrefersPrefixMatches(t *testing.T) {
	cat := build(
		Row{Path: "A/1.flac", AlbumArtist: "X", Album: "The Wall Comes Down"},
		Row{Path: "B/1.flac", AlbumArtist: "Y", Album: "Wallflower"},
	)
	albums, _ := cat.Search("wall", 10)
	if len(albums) != 2 {
		t.Fatalf("got %v, want both", names(albums))
	}
	// "The Wall Comes Down" folds to WALLCOMESDOWN (article stripped),
	// so BOTH are prefix matches here — assert the set, and that the
	// ranking helper does not drop either.
	got := map[string]bool{}
	for _, h := range albums {
		got[h.Name] = true
	}
	if !got["Wallflower"] || !got["The Wall Comes Down"] {
		t.Errorf("expected both albums, got %v", names(albums))
	}

	// An interior match must rank BELOW a prefix match.
	cat2 := build(
		Row{Path: "A/1.flac", AlbumArtist: "X", Album: "Midnight Wall"},
		Row{Path: "B/1.flac", AlbumArtist: "Y", Album: "Wallflower"},
	)
	ranked, _ := cat2.Search("wall", 10)
	if len(ranked) < 1 || ranked[0].Name != "Wallflower" {
		t.Errorf("prefix match must lead; got %v", names(ranked))
	}
}

func TestSearchLimitIsHonoured(t *testing.T) {
	rows := make([]Row, 0, 20)
	for i := 0; i < 20; i++ {
		rows = append(rows, Row{Path: "A/" + string(rune('a'+i)) + "/1.flac",
			AlbumArtist: "Artist", Album: "Wall " + string(rune('a'+i))})
	}
	cat := build(rows...)
	albums, _ := cat.Search("wall", 5)
	if len(albums) != 5 {
		t.Errorf("limit 5 returned %d", len(albums))
	}
	if a, _ := cat.Search("wall", 0); a != nil {
		t.Error("limit 0 must return nothing")
	}
}

func names(hits []SearchHit) []string {
	out := make([]string, len(hits))
	for i, h := range hits {
		out[i] = h.Name
	}
	return out
}
