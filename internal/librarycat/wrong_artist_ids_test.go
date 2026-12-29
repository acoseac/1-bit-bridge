package librarycat

import (
	"slices"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/dupes"
	"github.com/acoseac/1-bit-bridge/internal/enrich"
)

const conductorID = "33333333-3333-4333-8333-333333333333"

// wrongIDs returns the rows WrongArtistIDs lists of rows, and fails t where the
// same rows in reverse give another list.
func wrongIDs(t *testing.T, rows ...Row) []enrich.StoredArtistID {
	t.Helper()
	list := func(rows []Row) []enrich.StoredArtistID {
		w := NewWrongArtistIDs()
		for _, r := range rows {
			w.Add(r)
		}
		return w.Rows()
	}
	got := list(rows)
	reversed := slices.Clone(rows)
	slices.Reverse(reversed)
	if again := list(reversed); !slices.Equal(again, got) {
		t.Errorf("the rows in reverse list %v, as given %v", again, got)
	}
	return got
}

// TestWrongArtistIDsListsWhatTheCatalogLeavesOut: a row is listed where every
// name its id was stored for is a performer whom the catalog refuses that id,
// the album artist's own tracks proving whose it is. One name that keeps its vote
// keeps the row off the list (backlog B1911b). Beside each case stands a tenor on
// an album of Marriner's, whose row is on every list.
func TestWrongArtistIDsListsWhatTheCatalogLeavesOut(t *testing.T) {
	const capitals, small = "ABCDEFAB-1111-4111-8111-111111111111", "abcdefab-1111-4111-8111-111111111111"
	tenor := Row{Path: "M/Messiah/1.flac", Album: "Messiah", AlbumArtist: "Marriner", Artist: "Unheard Tenor", ArtistMBID: conductorID, IndexedAt: 41}
	marriners := Row{Path: "M/Suites/1.flac", Album: "Suites", AlbumArtist: "Marriner", Artist: "Marriner", ArtistMBID: conductorID, IndexedAt: 42}

	karajans := Row{Path: "K/Overtures/1.flac", Album: "Overtures", AlbumArtist: "Karajan", Artist: "Karajan", ArtistMBID: mainArtistID, IndexedAt: 12}
	aria := func(artist string) Row {
		return Row{Path: "K/Arias/1.flac", Album: "Arias", AlbumArtist: "Karajan", Artist: artist, ArtistMBID: mainArtistID, IndexedAt: 11}
	}
	with := func(r Row, change func(*Row)) Row {
		change(&r)
		return r
	}
	for _, tc := range []struct {
		name string
		row  Row
		also []Row
		on   bool
	}{
		{"a performer on the album artist's album", aria("Obscure Soprano"), []Row{karajans}, true},
		{"the performer named before the album artist", aria("Obscure Soprano; Karajan"), []Row{karajans}, true},
		{
			"the same id in capitals on the album artist's track",
			with(aria("Obscure Soprano"), func(r *Row) { r.ArtistMBID = small }),
			[]Row{with(karajans, func(r *Row) { r.ArtistMBID = capitals })},
			true,
		},
		{
			// The id was stored for the first credit and for its lead, "Marian
			// Gold", who has a track of her own with it: that vote counts.
			"a lead credit that keeps its vote",
			aria("Marian Gold, Vocals; Marian Gold"),
			[]Row{karajans, {Path: "G/Songs/1.flac", Album: "Songs", AlbumArtist: "Marian Gold", Artist: "Marian Gold", ArtistMBID: mainArtistID, IndexedAt: 13}},
			false,
		},
		{
			// The first credit holds the album artist's whole name, so its vote is no
			// doubtful one and counts. The lead credit's is, and is left out.
			"a first credit that may be the album artist",
			aria("Obscure Soprano feat. Karajan; Obscure Soprano"),
			[]Row{karajans},
			false,
		},
		{
			"the album artist's own tracks carry two ids",
			aria("Obscure Soprano"),
			[]Row{karajans, {Path: "K/Overtures/2.flac", Album: "Overtures", AlbumArtist: "Karajan", Artist: "Karajan", ArtistMBID: guestArtistID, IndexedAt: 13}},
			false,
		},
		{
			"a track of the performer's own carries the id",
			aria("Obscure Soprano"),
			[]Row{karajans, {Path: "S/Debut/1.flac", Album: "Debut", AlbumArtist: "Obscure Soprano", Artist: "Obscure Soprano", ArtistMBID: mainArtistID, IndexedAt: 13}},
			false,
		},
		{
			"two names that may be one artist's",
			Row{Path: "B/Vespertine/1.flac", Album: "Vespertine", AlbumArtist: "Björk", Artist: "Bjork", ArtistMBID: mainArtistID, IndexedAt: 11},
			[]Row{{Path: "B/Homogenic/1.flac", Album: "Homogenic", AlbumArtist: "Björk", Artist: "Björk", ArtistMBID: mainArtistID, IndexedAt: 12}},
			false,
		},
		{"a placeholder the lookup never asks for", aria("CD 01"), []Row{karajans}, false},
		{"no id", with(aria("Obscure Soprano"), func(r *Row) { r.ArtistMBID = "" }), []Row{karajans}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var want []enrich.StoredArtistID
			for _, r := range []Row{tc.row, tenor} {
				if tc.on || r.Path == tenor.Path {
					want = append(want, enrich.StoredArtistID{Path: r.Path, IndexedAt: r.IndexedAt, ArtistMBID: r.ArtistMBID})
				}
			}
			rows := append([]Row{tc.row, tenor, marriners}, tc.also...)
			if got := wrongIDs(t, rows...); !slices.Equal(got, want) {
				t.Errorf("listed %v, want %v", got, want)
			}
		})
	}
}

// TestTheListAndTheCatalogAgree: both judge by one evidence, so the id an artist
// shows was stored for them on a row that is not listed. A performer whose every row
// with an id is listed shows none, as the tenor does here, and a listed row's id is
// shown only where another row keeps it, as the compilation keeps the soprano's. Both
// helpers take the rows in two orders.
func TestTheListAndTheCatalogAgree(t *testing.T) {
	const singerID = "44444444-4444-4444-8444-444444444444"
	rows := []Row{
		{Path: "K/Overtures/1.flac", Album: "Overtures", AlbumArtist: "Karajan", Artist: "Karajan", ArtistMBID: mainArtistID},
		{Path: "K/Arias/1.flac", Album: "Arias", AlbumArtist: "Karajan", Artist: "Obscure Soprano", ArtistMBID: mainArtistID},
		{Path: "V/Gala/1.flac", Album: "Gala", AlbumArtist: "Various Artists", Artist: "Obscure Soprano", ArtistMBID: mainArtistID},
		{Path: "K/Arias/2.flac", Album: "Arias", AlbumArtist: "Karajan", Artist: "Unheard Tenor; Karajan", ArtistMBID: mainArtistID},
		{Path: "K/Mass/1.flac", Album: "Mass", AlbumArtist: "Karajan", Artist: "Unheard Tenor", ArtistMBID: mainArtistID},
		{Path: "K/Arias/3.flac", Album: "Arias", AlbumArtist: "Karajan", Artist: "CD 01", ArtistMBID: mainArtistID},
		// The lead credit of the first keeps its vote, by the second.
		{Path: "K/Arias/4.flac", Album: "Arias", AlbumArtist: "Karajan", Artist: "Marian Gold, Vocals; Marian Gold", ArtistMBID: mainArtistID},
		{Path: "G/Songs/1.flac", Album: "Songs", AlbumArtist: "Marian Gold", Artist: "Marian Gold", ArtistMBID: mainArtistID},
		// Two ids on Marriner's own rows prove nothing about the bass's.
		{Path: "M/Suites/1.flac", Album: "Suites", AlbumArtist: "Marriner", Artist: "Marriner", ArtistMBID: conductorID},
		{Path: "M/Suites/2.flac", Album: "Suites", AlbumArtist: "Marriner", Artist: "Marriner", ArtistMBID: guestArtistID},
		{Path: "M/Messiah/1.flac", Album: "Messiah", AlbumArtist: "Marriner", Artist: "Unheard Bass", ArtistMBID: conductorID},
		{Path: "B/Homogenic/1.flac", Album: "Homogenic", AlbumArtist: "Björk", Artist: "Björk", ArtistMBID: singerID},
		{Path: "B/Vespertine/1.flac", Album: "Vespertine", AlbumArtist: "Björk", Artist: "Bjork", ArtistMBID: singerID},
	}
	wantArtistIDs(t, map[string]string{
		"Karajan": mainArtistID, "CD 01": "", "Various Artists": "",
		"Obscure Soprano": mainArtistID, "Unheard Tenor": "",
		"Marian Gold, Vocals": "", "Marian Gold": mainArtistID,
		"Marriner": guestArtistID, "Unheard Bass": conductorID,
		"Björk": singerID, "Bjork": singerID,
	}, rows...)

	var listed []string
	for _, r := range wrongIDs(t, rows...) {
		listed = append(listed, r.Path)
	}
	if want := []string{"K/Arias/1.flac", "K/Arias/2.flac", "K/Mass/1.flac"}; !slices.Equal(listed, want) {
		t.Errorf("listed %v, want %v", listed, want)
	}
	kept := map[string][]string{} // by artist row, the ids its rows off the list hold for it
	for _, r := range rows {
		if slices.Contains(listed, r.Path) {
			continue
		}
		for _, key := range artistIDOwners(r, dupes.Resolve(r.dupeRow())) {
			kept[HashID(key)] = append(kept[HashID(key)], r.ArtistMBID)
		}
	}
	for _, a := range build(rows...).Artists {
		if a.ArtistMBID != "" && !slices.Contains(kept[a.ID], a.ArtistMBID) {
			t.Errorf("%s shows %s, an id that only listed rows hold for them", a.Name, a.ArtistMBID)
		}
	}
}
