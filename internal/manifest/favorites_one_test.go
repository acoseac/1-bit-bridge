package manifest

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

// What the console's hearts do to the one document every phone syncs
// (backlog B2040).

// seedFavorites writes a document as it can stand in the tables, spellings and
// all, past what a phone's save would refuse, at revision 7.
func seedFavorites(t *testing.T, s *Store, doc FavoritesDocument) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.writeFavoritesDocument(context.Background(), "0a1b2c", 100, 7, false, doc); err != nil {
		t.Fatal(err)
	}
}

func favoritesOf(t *testing.T, s *Store) FavoritesDocument {
	t.Helper()
	doc, err := s.ReadFavorites(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

// sameRows compares two lists whatever their order.
func sameRows[T comparable](got, want []T) bool {
	left := slices.Clone(got)
	for _, w := range want {
		i := slices.Index(left, w)
		if i < 0 {
			return false
		}
		left = slices.Delete(left, i, i+1)
	}
	return len(left) == 0
}

func requireFavorites(t *testing.T, s *Store, want FavoritesDocument) {
	t.Helper()
	got := favoritesOf(t, s)
	if !sameRows(got.Tracks, want.Tracks) || !sameRows(got.Tombstones, want.Tombstones) ||
		!sameRows(got.Albums, want.Albums) || !sameRows(got.AlbumTombstones, want.AlbumTombstones) {
		t.Errorf("the document holds\n songs   %+v\n removed %+v\n albums  %+v\n removed %+v\nwant\n songs   %+v\n removed %+v\n albums  %+v\n removed %+v",
			got.Tracks, got.Tombstones, got.Albums, got.AlbumTombstones,
			want.Tracks, want.Tombstones, want.Albums, want.AlbumTombstones)
	}
	if got.Revision != want.Revision {
		t.Errorf("its revision is %d, want %d", got.Revision, want.Revision)
	}
}

// TestASongAndAnAlbumBecomeFavoritesAndStopBeingThem: one entry changes, at
// the clock's time, under the console's token, with one note. Asked for what
// is so already, nothing is written.
func TestASongAndAnAlbumBecomeFavoritesAndStopBeingThem(t *testing.T) {
	soWhat := FavoriteTrackRow{Path: "Miles/So What.flac", Title: "So What", Artist: "Miles Davis"}
	blue := FavoriteAlbumRow{AlbumArtist: "Miles Davis", Album: "Kind of Blue", Year: 1959}
	others := FavoritesDocument{
		Tracks:          []FavoriteTrackRow{{Path: "Bill/Peace Piece.flac", FavoritedAt: 1}, {OriginFingerprint: "smb", OriginPath: "/music/x.flac", Title: "X", FavoritedAt: 2}},
		Tombstones:      []FavoriteTombstone{{Path: "Bill/Gone.flac", RemovedAt: 3, Revision: 2}},
		Albums:          []FavoriteAlbumRow{{AlbumArtist: "Bill Evans", Album: "Portrait in Jazz", Year: 1960, FavoritedAt: 4}},
		AlbumTombstones: []FavoriteAlbumTombstone{{Album: "Untitled", RemovedAt: 5, Revision: 3}},
	}
	for _, tc := range []struct {
		name       string
		change     FavoriteChange
		given      func(d *FavoritesDocument, at int64)
		takenAgain func(d *FavoritesDocument, at, revision int64)
	}{
		{"a song", FavoriteChange{Track: &soWhat},
			func(d *FavoritesDocument, at int64) {
				one := soWhat
				one.FavoritedAt = at
				d.Tracks = append(slices.Clone(d.Tracks), one)
			},
			func(d *FavoritesDocument, at, revision int64) {
				d.Tombstones = append(slices.Clone(d.Tombstones), FavoriteTombstone{Path: soWhat.Path, RemovedAt: at, Revision: revision})
			}},
		{"an album", FavoriteChange{Album: &blue},
			func(d *FavoritesDocument, at int64) {
				one := blue
				one.FavoritedAt = at
				d.Albums = append(slices.Clone(d.Albums), one)
			},
			func(d *FavoritesDocument, at, revision int64) {
				d.AlbumTombstones = append(slices.Clone(d.AlbumTombstones), FavoriteAlbumTombstone{
					AlbumArtist: blue.AlbumArtist, Album: blue.Album, Year: blue.Year, RemovedAt: at, Revision: revision,
				})
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, notes := openNotifyingStore(t)
			ctx := context.Background()
			seedFavorites(t, s, others)
			notes.fav = nil
			set := func(favorite, wantChanged bool, now int64) {
				t.Helper()
				setClock(s, now)
				change := tc.change
				change.Favorite = favorite
				changed, err := s.SetFavorite(ctx, ConsoleDeviceToken, change)
				if err != nil || changed != wantChanged {
					t.Fatalf("favorite=%v answered %v, %v, want %v", favorite, changed, err, wantChanged)
				}
			}
			want := others
			want.Revision = 7
			set(false, false, 1_000)
			requireFavorites(t, s, want)
			if doc := favoritesOf(t, s); doc.DeviceToken != "0a1b2c" || len(notes.fav) != 0 {
				t.Errorf("a removal of what was no favorite: written by %q, published %v", doc.DeviceToken, notes.fav)
			}

			set(true, true, 2_000)
			tc.given(&want, 2_000)
			want.Revision = 8
			requireFavorites(t, s, want)
			if doc := favoritesOf(t, s); doc.DeviceToken != ConsoleDeviceToken || doc.LastModifiedAt != 2_000 || doc.UpdatedAt != 2_000 {
				t.Errorf("written by %q at %d and %d", doc.DeviceToken, doc.LastModifiedAt, doc.UpdatedAt)
			}
			set(true, false, 3_000)
			requireFavorites(t, s, want)

			set(false, true, 4_000)
			want.Tracks, want.Albums = others.Tracks, others.Albums
			tc.takenAgain(&want, 4_000, 9)
			want.Revision = 9
			requireFavorites(t, s, want)
			set(false, false, 5_000)
			requireFavorites(t, s, want)

			set(true, true, 6_000)
			want = others
			tc.given(&want, 6_000)
			want.Revision = 10
			requireFavorites(t, s, want)
			if !slices.Equal(notes.fav, []int64{8, 9, 10}) {
				t.Errorf("published revisions %v, want 8, 9 and 10", notes.fav)
			}
		})
	}
}

// TestAHeartGoesByAPhonesIdentity, whatever the spellings the tables hold: a
// song or an album is a favorite while an entry of it stands and no removal
// mark, and what is asked changes every entry and every mark of it, and
// nothing else.
func TestAHeartGoesByAPhonesIdentity(t *testing.T) {
	const now, revision = 5_000, 8
	song := func(path string) FavoriteTrackRow { return FavoriteTrackRow{Path: path, Title: "t", FavoritedAt: 1} }
	removed := func(path string) FavoriteTombstone {
		return FavoriteTombstone{Path: path, RemovedAt: 2, Revision: 3}
	}
	removedNow := func(path string) FavoriteTombstone {
		return FavoriteTombstone{Path: path, RemovedAt: now, Revision: revision}
	}
	album := func(artist, title string, year int) FavoriteAlbumRow {
		return FavoriteAlbumRow{AlbumArtist: artist, Album: title, Year: year, FavoritedAt: 1}
	}
	gone := func(artist, title string, year int, at, rev int64) FavoriteAlbumTombstone {
		return FavoriteAlbumTombstone{AlbumArtist: artist, Album: title, Year: year, RemovedAt: at, Revision: rev}
	}
	elsewhere := FavoriteTrackRow{OriginFingerprint: "AB", OriginPath: "Miles/So What.flac", FavoritedAt: 1}
	goneElsewhere := FavoriteTombstone{OriginFingerprint: "CD", OriginPath: "Miles/So What.flac", RemovedAt: 2, Revision: 3}
	asked := FavoriteTrackRow{Path: "Miles/So What.flac", Title: "So What", Artist: "Miles Davis"}
	written := asked
	written.FavoritedAt = now
	blue := FavoriteAlbumRow{AlbumArtist: "Miles Davis", Album: "Kind of Blue", Year: 1959}
	blueNow := blue
	blueNow.FavoritedAt = now

	for _, tc := range []struct {
		name     string
		stored   FavoritesDocument
		change   FavoriteChange
		favorite bool // before the change
		want     FavoritesDocument
		same     bool // the change writes nothing
	}{
		{
			name:     "an entry in another spelling is the favorite",
			stored:   FavoritesDocument{Tracks: []FavoriteTrackRow{song("/miles/SO WHAT.flac")}},
			change:   FavoriteChange{Track: &asked, Favorite: true},
			favorite: true, same: true,
		},
		{
			name:     "an entry in another spelling is taken away, and its mark is in its own",
			stored:   FavoritesDocument{Tracks: []FavoriteTrackRow{song("miles/SO WHAT.flac"), song("Miles/Blue in Green.flac")}},
			change:   FavoriteChange{Track: &asked},
			favorite: true,
			want: FavoritesDocument{
				Tracks:     []FavoriteTrackRow{song("Miles/Blue in Green.flac")},
				Tombstones: []FavoriteTombstone{removedNow("miles/SO WHAT.flac")},
			},
		},
		{
			name:     "two entries of one song are both taken away",
			stored:   FavoritesDocument{Tracks: []FavoriteTrackRow{song("Miles/So What.flac"), song("miles/so what.flac")}},
			change:   FavoriteChange{Track: &asked},
			favorite: true,
			want:     FavoritesDocument{Tombstones: []FavoriteTombstone{removedNow("Miles/So What.flac"), removedNow("miles/so what.flac")}},
		},
		{
			name:   "every mark of the song goes, whatever its spelling",
			stored: FavoritesDocument{Tombstones: []FavoriteTombstone{removed("miles/so what.flac"), removed("MILES/So What.flac"), removed("Miles/Other.flac")}},
			change: FavoriteChange{Track: &asked, Favorite: true},
			want: FavoritesDocument{
				Tracks:     []FavoriteTrackRow{written},
				Tombstones: []FavoriteTombstone{removed("Miles/Other.flac")},
			},
		},
		{
			name: "an entry with a mark beside it is no favorite, and is made one",
			stored: FavoritesDocument{
				Tracks:     []FavoriteTrackRow{song("Miles/So What.flac")},
				Tombstones: []FavoriteTombstone{removed("miles/so what.flac")},
			},
			change: FavoriteChange{Track: &asked, Favorite: true},
			want:   FavoritesDocument{Tracks: []FavoriteTrackRow{song("Miles/So What.flac")}},
		},
		{
			name: "an entry with a mark beside it leaves one of its own",
			stored: FavoritesDocument{
				Tracks:     []FavoriteTrackRow{song("Miles/So What.flac")},
				Tombstones: []FavoriteTombstone{removed("miles/so what.flac")},
			},
			change: FavoriteChange{Track: &asked},
			want:   FavoritesDocument{Tombstones: []FavoriteTombstone{removed("miles/so what.flac"), removedNow("Miles/So What.flac")}},
		},
		{
			name: "a mark with the entry's very key gives way to the new one",
			stored: FavoritesDocument{
				Tracks:     []FavoriteTrackRow{song("Miles/So What.flac")},
				Tombstones: []FavoriteTombstone{removed("Miles/So What.flac")},
			},
			change: FavoriteChange{Track: &asked},
			want:   FavoritesDocument{Tombstones: []FavoriteTombstone{removedNow("Miles/So What.flac")}},
		},
		{
			name:   "an entry of another source is another song, to give",
			stored: FavoritesDocument{Tracks: []FavoriteTrackRow{elsewhere}, Tombstones: []FavoriteTombstone{goneElsewhere}},
			change: FavoriteChange{Track: &asked, Favorite: true},
			want:   FavoritesDocument{Tracks: []FavoriteTrackRow{elsewhere, written}, Tombstones: []FavoriteTombstone{goneElsewhere}},
		},
		{
			name:   "an entry of another source is another song, to take",
			stored: FavoritesDocument{Tracks: []FavoriteTrackRow{elsewhere}, Tombstones: []FavoriteTombstone{goneElsewhere}},
			change: FavoriteChange{Track: &asked},
			same:   true,
		},
		{
			name: "two entries of one album are both taken away",
			stored: FavoritesDocument{Albums: []FavoriteAlbumRow{
				album("miles  davis", "KIND OF BLUE", 1959), album("Miles Davis; Bill Evans", "Kind of Blue [Explicit]", 1959), album("Miles Davis", "Kind of Blue", 1997),
			}},
			change:   FavoriteChange{Album: &blue},
			favorite: true,
			want: FavoritesDocument{
				Albums: []FavoriteAlbumRow{album("Miles Davis", "Kind of Blue", 1997)},
				AlbumTombstones: []FavoriteAlbumTombstone{
					gone("miles  davis", "KIND OF BLUE", 1959, now, revision), gone("Miles Davis; Bill Evans", "Kind of Blue [Explicit]", 1959, now, revision),
				},
			},
		},
		{
			name: "an album's marks go, whatever their spelling",
			stored: FavoritesDocument{AlbumTombstones: []FavoriteAlbumTombstone{
				gone("MILES DAVIS", "Kind of Blue", 1959, 2, 3), gone("Miles Davis", "kind of blue ", 1959, 2, 3), gone("Miles Davis", "Kind of Blue", 0, 2, 3),
			}},
			change: FavoriteChange{Album: &blue, Favorite: true},
			want: FavoritesDocument{
				Albums:          []FavoriteAlbumRow{blueNow},
				AlbumTombstones: []FavoriteAlbumTombstone{gone("Miles Davis", "Kind of Blue", 0, 2, 3)},
			},
		},
		{
			name: "an album with a mark beside it is no favorite, and is made one",
			stored: FavoritesDocument{
				Albums:          []FavoriteAlbumRow{album("Miles Davis", "Kind of Blue", 1959)},
				AlbumTombstones: []FavoriteAlbumTombstone{gone("miles davis", "Kind of Blue", 1959, 2, 3)},
			},
			change: FavoriteChange{Album: &blue, Favorite: true},
			want:   FavoritesDocument{Albums: []FavoriteAlbumRow{album("Miles Davis", "Kind of Blue", 1959)}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newDeviceTestStore(t)
			seedFavorites(t, s, tc.stored)
			setClock(s, now)
			isOne := func() bool {
				songs, albums := favoritesOf(t, s).Hearts()
				if tc.change.Track != nil {
					return slices.ContainsFunc(songs, func(r FavoriteTrackRow) bool {
						return r.OriginFingerprint == "" && SongKey(r.Path) == SongKey(asked.Path)
					})
				}
				return slices.ContainsFunc(albums, func(r FavoriteAlbumRow) bool {
					return phoneAlbumKey(albumKeyOfRow(r)) == phoneAlbumKey(albumKeyOfRow(blue))
				})
			}
			if got := isOne(); got != tc.favorite {
				t.Errorf("before the change it is a favorite: %v, want %v", got, tc.favorite)
			}
			changed, err := s.SetFavorite(context.Background(), ConsoleDeviceToken, tc.change)
			if err != nil || changed == tc.same {
				t.Fatalf("answered %v, %v, want a change: %v", changed, err, !tc.same)
			}
			want := tc.want
			want.Revision = revision
			if tc.same {
				want = tc.stored
				want.Revision = 7
			}
			requireFavorites(t, s, want)
			if got := isOne(); got != tc.change.Favorite {
				t.Errorf("after the change it is a favorite: %v, want %v", got, tc.change.Favorite)
			}
		})
	}
}

// TestAnAlbumIsKnownByItsArtistTitleAndYear, each key written by hand.
func TestAnAlbumIsKnownByItsArtistTitleAndYear(t *testing.T) {
	for _, tc := range []struct {
		artist, title string
		year          int
		want          string
	}{
		{"Miles Davis", "Kind of Blue", 1959, "miles davis|kind of blue|1959"},
		{" MILES  DAVIS", "Kind  Of BLUE ", 1959, "miles davis|kind of blue|1959"},
		{"Miles Davis; Bill Evans", "Kind of Blue", 1959, "miles davis|kind of blue|1959"},
		{"Miles Davis", "Kind of Blue", 0, "miles davis|kind of blue|"},
		{"", "Kind of Blue", 1959, "|kind of blue|1959"},
		{"", "Kind of Blue", 0, "|kind of blue|"},
		{"/Miles", "/Kind", 1959, "/miles|/kind|1959"},
		{string([]rune{'B', 'J', 0xd6, 'R', 'K'}), string([]rune{0x416, 0x423, 0x41a}), 1997,
			string([]rune{'b', 'j', 0xf6, 'r', 'k', '|', 0x436, 0x443, 0x43a}) + "|1997"},
	} {
		if got := phoneAlbumKey(albumKeyOf(tc.artist, tc.title, tc.year)); got != tc.want {
			t.Errorf("%q, %q, %d is known as %+q, want %+q", tc.artist, tc.title, tc.year, got, tc.want)
		}
	}
}

// TestAPhonesNextSaveMeetsTheConsolesHeart: from the revision before it the
// save is refused and nothing is lost; from the new one it goes in.
func TestAPhonesNextSaveMeetsTheConsolesHeart(t *testing.T) {
	s := newDeviceTestStore(t)
	ctx := context.Background()
	stored := FavoritesDocument{Tracks: []FavoriteTrackRow{{Path: "a.flac", FavoritedAt: 1}}}
	seedFavorites(t, s, stored)
	setClock(s, 5_000)
	if changed, err := s.SetFavorite(ctx, ConsoleDeviceToken, FavoriteChange{Track: &FavoriteTrackRow{Path: "b.flac"}, Favorite: true}); err != nil || !changed {
		t.Fatalf("the heart: %v, %v", changed, err)
	}
	phones := []FavoriteTrackRow{{Path: "a.flac", FavoritedAt: 1}, {Path: "c.flac", FavoritedAt: 9}}
	if _, err := s.SaveFavorites(ctx, "0a1b2c", FavoritesSave{BaseRevision: revPtr(7), Tracks: phones}); !errors.Is(err, ErrFavoritesStale) {
		t.Fatalf("a save from the revision before the heart answered %v, want ErrFavoritesStale", err)
	}
	if doc := favoritesOf(t, s); !hasPath(trackPaths(doc), "b.flac") || doc.Revision != 8 {
		t.Fatalf("the refused save left %v at revision %d", trackPaths(doc), doc.Revision)
	}
	merged := append(phones, FavoriteTrackRow{Path: "b.flac", FavoritedAt: 5_000})
	if res, err := s.SaveFavorites(ctx, "0a1b2c", FavoritesSave{BaseRevision: revPtr(8), Tracks: merged}); err != nil || res.Revision != 9 {
		t.Fatalf("a save from the heart's revision answered %+v, %v", res, err)
	}
	if got := trackPaths(favoritesOf(t, s)); !sameRows(got, []string{"a.flac", "b.flac", "c.flac"}) {
		t.Errorf("the document holds %v", got)
	}
}

// TestTheConsoleIsNoDeviceThatSyncs: none of its writes is listed as one, and
// none holds back the clean-up of removal marks, as a legacy save does.
func TestTheConsoleIsNoDeviceThatSyncs(t *testing.T) {
	ctx := context.Background()
	for name, write := range map[string]func(s *Store) error{
		"a heart": func(s *Store) error {
			_, err := s.SetFavorite(ctx, ConsoleDeviceToken, FavoriteChange{Track: &FavoriteTrackRow{Path: "b.flac"}, Favorite: true})
			return err
		},
		"a heart taken away": func(s *Store) error {
			_, err := s.SetFavorite(ctx, ConsoleDeviceToken, FavoriteChange{Track: &FavoriteTrackRow{Path: "a.flac"}})
			return err
		},
		"a save of the whole document": func(s *Store) error {
			_, err := s.SaveFavorites(ctx, ConsoleDeviceToken, FavoritesSave{Tracks: []FavoriteTrackRow{{Path: "b.flac", FavoritedAt: 1}}})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newDeviceTestStore(t)
			seedFavorites(t, s, FavoritesDocument{
				Tracks:     []FavoriteTrackRow{{Path: "a.flac", FavoritedAt: 1}},
				Tombstones: []FavoriteTombstone{{Path: "gone.flac", RemovedAt: 100, Revision: 2}},
			})
			setClock(s, 100+int64(favoriteTombstoneRetention)-1)
			if err := write(s); err != nil {
				t.Fatal(err)
			}
			if n := syncDeviceCount(t, s, ConsoleDeviceToken); n != 0 {
				t.Errorf("the console has %d rows among the devices that sync", n)
			}
			setClock(s, 100+int64(favoriteTombstoneRetention))
			collectFavoriteTombstones(t, s, ctx)
			if hasPath(tombPaths(favoritesOf(t, s)), "gone.flac") {
				t.Error("the console's write held back the clean-up of a removal mark")
			}
		})
	}
}

// phonesFavorites is a phone's PUT of the favorites, PROTOCOL.md's names.
type phonesFavorites struct {
	BaseRevision    int64           `json:"baseRevision"`
	LastModifiedAt  int64           `json:"lastModifiedAt"`
	Tracks          []phonesHeart   `json:"tracks"`
	Albums          []phonesHeart   `json:"albums"`
	Tombstones      []phonesRemoval `json:"tombstones"`
	AlbumTombstones []phonesRemoval `json:"albumTombstones"`
}

type phonesHeart struct {
	Path              string `json:"path,omitempty"`
	OriginFingerprint string `json:"originFingerprint,omitempty"`
	OriginPath        string `json:"originPath,omitempty"`
	Title             string `json:"title,omitempty"`
	Artist            string `json:"artist,omitempty"`
	AlbumArtist       string `json:"albumArtist,omitempty"`
	Album             string `json:"album,omitempty"`
	Year              int    `json:"year,omitempty"`
	FavoritedAt       int64  `json:"favoritedAt"`
}

type phonesRemoval struct {
	Path              string `json:"path,omitempty"`
	OriginFingerprint string `json:"originFingerprint,omitempty"`
	OriginPath        string `json:"originPath,omitempty"`
	AlbumArtist       string `json:"albumArtist,omitempty"`
	Album             string `json:"album,omitempty"`
	Year              int    `json:"year,omitempty"`
	RemovedAt         int64  `json:"removedAt"`
}

func phonesFavoritesBytes(t *testing.T, d FavoritesDocument) int {
	t.Helper()
	body := phonesFavorites{BaseRevision: math.MaxInt64, LastModifiedAt: math.MaxInt64}
	for _, r := range d.Tracks {
		body.Tracks = append(body.Tracks, phonesHeart{
			Path: r.Path, OriginFingerprint: r.OriginFingerprint, OriginPath: r.OriginPath, Title: r.Title, Artist: r.Artist, FavoritedAt: r.FavoritedAt,
		})
	}
	for _, r := range d.Albums {
		body.Albums = append(body.Albums, phonesHeart{AlbumArtist: r.AlbumArtist, Album: r.Album, Year: r.Year, FavoritedAt: r.FavoritedAt})
	}
	for _, r := range d.Tombstones {
		body.Tombstones = append(body.Tombstones, phonesRemoval{
			Path: r.Path, OriginFingerprint: r.OriginFingerprint, OriginPath: r.OriginPath, RemovedAt: r.RemovedAt,
		})
	}
	for _, r := range d.AlbumTombstones {
		body.AlbumTombstones = append(body.AlbumTombstones, phonesRemoval{AlbumArtist: r.AlbumArtist, Album: r.Album, Year: r.Year, RemovedAt: r.RemovedAt})
	}
	return phonesBytes(t, body)
}

// favoriteAlbums is n albums that are favorites, the first "Album 00000".
func favoriteAlbums(n int) (rows []FavoriteAlbumRow) {
	for i := range n {
		rows = append(rows, FavoriteAlbumRow{Album: fmt.Sprintf("Album %05d", i), FavoritedAt: 1})
	}
	return rows
}

// TestAHeartCleansUpTheOldRemovalMarks: they count toward what a phone can
// send, and no phone may save for months. The clean-up is the one before a
// phone's save, with a revision and one note of its own, also where the heart
// is then refused or was so already.
func TestAHeartCleansUpTheOldRemovalMarks(t *testing.T) {
	const marked = 1_000
	song := []FavoriteTombstone{{Path: "gone.flac", RemovedAt: marked, Revision: 2}}
	albums := []FavoriteAlbumTombstone{{Album: "Gone", RemovedAt: marked, Revision: 2}, {Album: "Gone too", RemovedAt: marked, Revision: 2}}
	one, other := favoriteAlbums(1)[0], FavoriteAlbumRow{Album: "New"}
	for _, tc := range []struct {
		name      string
		stored    FavoritesDocument
		change    FavoriteChange
		err       error
		albums    int // favorites after it
		published []int64
	}{
		{"with them the favorites are full, and the heart is given",
			FavoritesDocument{Albums: favoriteAlbums(MaxFavoriteAlbums - 2), AlbumTombstones: albums},
			FavoriteChange{Album: &other, Favorite: true}, nil, MaxFavoriteAlbums - 1, []int64{8, 9}},
		{"without them they are full, and the heart is refused",
			FavoritesDocument{Albums: favoriteAlbums(MaxFavoriteAlbums), Tombstones: song},
			FavoriteChange{Album: &other, Favorite: true}, ErrFavoritesFull, MaxFavoriteAlbums, []int64{8}},
		{"the heart was given before",
			FavoritesDocument{Albums: favoriteAlbums(1), Tombstones: song, AlbumTombstones: albums},
			FavoriteChange{Album: &one, Favorite: true}, nil, 1, []int64{8}},
		{"the heart to take away was never there",
			FavoritesDocument{Albums: favoriteAlbums(1), Tombstones: song},
			FavoriteChange{Album: &other}, nil, 1, []int64{8}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, notes := openNotifyingStore(t)
			seedFavorites(t, s, tc.stored)
			notes.fav = nil
			setClock(s, marked+int64(favoriteTombstoneRetention))
			changed, err := s.SetFavorite(context.Background(), ConsoleDeviceToken, tc.change)
			if wrote := len(tc.published) == 2; !errors.Is(err, tc.err) || changed != wrote {
				t.Errorf("the heart answered %v, %v, want %v, %v", changed, err, wrote, tc.err)
			}
			doc := favoritesOf(t, s)
			if n := len(doc.Tombstones) + len(doc.AlbumTombstones); n != 0 {
				t.Errorf("%d removal marks are past their time and stand", n)
			}
			if len(doc.Albums) != tc.albums || doc.Revision != tc.published[len(tc.published)-1] {
				t.Errorf("%d albums at revision %d, want %d at %d", len(doc.Albums), doc.Revision, tc.albums, tc.published[len(tc.published)-1])
			}
			if !slices.Equal(notes.fav, tc.published) {
				t.Errorf("published revisions %v, want %v", notes.fav, tc.published)
			}
		})
	}
}

// TestAHeartLeavesTheMarksAPhoneMayStillNeed, which count as before: those not
// 90 days old, and every one while a phone that can only add still saves.
func TestAHeartLeavesTheMarksAPhoneMayStillNeed(t *testing.T) {
	const marked, day = int64(1_000), int64(24 * time.Hour)
	for _, tc := range []struct {
		name            string
		legacySave, now int64
	}{
		{"89 days old", 0, marked + 89*day},
		{"91 days old beside such a phone", marked + 2*day, marked + 91*day},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, notes := openNotifyingStore(t)
			ctx := context.Background()
			seedFavorites(t, s, FavoritesDocument{
				Albums:          favoriteAlbums(MaxFavoriteAlbums - 1),
				AlbumTombstones: []FavoriteAlbumTombstone{{Album: "Gone", RemovedAt: marked, Revision: 2}},
			})
			if tc.legacySave != 0 {
				setClock(s, tc.legacySave)
				if _, err := s.SaveFavorites(ctx, "0a1b2c", FavoritesSave{Legacy: true}); err != nil {
					t.Fatal(err)
				}
			}
			notes.fav = nil
			setClock(s, tc.now)
			if changed, err := s.SetFavorite(ctx, ConsoleDeviceToken, FavoriteChange{Album: &FavoriteAlbumRow{Album: "New"}, Favorite: true}); !errors.Is(err, ErrFavoritesFull) || changed {
				t.Errorf("a heart with no room beside the mark answered %v, %v, want ErrFavoritesFull", changed, err)
			}
			if doc := favoritesOf(t, s); len(doc.AlbumTombstones) != 1 || doc.Revision != 7 || len(notes.fav) != 0 {
				t.Errorf("the marks are %+v at revision %d, published %v", doc.AlbumTombstones, doc.Revision, notes.fav)
			}
		})
	}
}

// TestTheFavoritesStayWhatAPhoneCanSendBack: at each cap, which counts what is
// live and what is marked as removed together, a new favorite is refused with
// nothing written, and one can still be taken away.
func TestTheFavoritesStayWhatAPhoneCanSendBack(t *testing.T) {
	ctx := context.Background()
	newSong, newAlbum := FavoriteTrackRow{Path: "new.flac"}, FavoriteAlbumRow{Album: "New"}
	songs := func(n int) (rows []FavoriteTrackRow) {
		for i := range n {
			rows = append(rows, FavoriteTrackRow{Path: fmt.Sprintf("a/%05d.flac", i), FavoritedAt: 1})
		}
		return rows
	}
	// Removed yesterday: a mark past its time would be cleaned up first.
	yesterday := time.Now().Add(-24 * time.Hour).UnixNano()
	set := func(t *testing.T, s *Store, c FavoriteChange, want error) {
		t.Helper()
		before := favoritesOf(t, s).Revision
		changed, err := s.SetFavorite(ctx, ConsoleDeviceToken, c)
		if !errors.Is(err, want) || changed != (want == nil) {
			t.Errorf("answered %v, %v, want %v", changed, err, want)
		}
		if after := favoritesOf(t, s).Revision; (after != before) != (want == nil) {
			t.Errorf("the revision went from %d to %d", before, after)
		}
	}
	for _, tc := range []struct {
		name           string
		full           FavoritesDocument
		asked, another FavoriteChange // one that is not in the document, two more
		stands         FavoriteChange // one that is
	}{
		{"songs", FavoritesDocument{
			Tracks:     songs(MaxFavoriteTracks - 3),
			Tombstones: []FavoriteTombstone{{Path: "gone.flac", RemovedAt: yesterday, Revision: 1}, {Path: "NEW.flac", RemovedAt: yesterday, Revision: 1}, {Path: "New.flac", RemovedAt: yesterday, Revision: 1}},
		}, FavoriteChange{Track: &newSong, Favorite: true}, FavoriteChange{Track: &FavoriteTrackRow{Path: "x.flac"}, Favorite: true},
			FavoriteChange{Track: &FavoriteTrackRow{Path: "a/00000.flac"}}},
		{"albums", FavoritesDocument{
			Albums:          favoriteAlbums(MaxFavoriteAlbums - 3),
			AlbumTombstones: []FavoriteAlbumTombstone{{Album: "Gone", RemovedAt: yesterday, Revision: 1}, {Album: "NEW", RemovedAt: yesterday, Revision: 1}, {Album: "new", RemovedAt: yesterday, Revision: 1}},
		}, FavoriteChange{Album: &newAlbum, Favorite: true}, FavoriteChange{Album: &FavoriteAlbumRow{Album: "X"}, Favorite: true},
			FavoriteChange{Album: &FavoriteAlbumRow{Album: "Album 00000"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if len(tc.full.Tracks) > 0 {
				fullSizeOnly(t)
			}
			s := newDeviceTestStore(t)
			seedFavorites(t, s, tc.full)
			set(t, s, tc.another, ErrFavoritesFull)
			// Two marks go and one entry comes, which leaves room for one more.
			set(t, s, tc.asked, nil)
			set(t, s, tc.another, nil)
			one := FavoriteChange{Track: &FavoriteTrackRow{Path: "y.flac"}, Favorite: true}
			if tc.asked.Album != nil {
				one = FavoriteChange{Album: &FavoriteAlbumRow{Album: "Y"}, Favorite: true}
			}
			set(t, s, one, ErrFavoritesFull)
			set(t, s, tc.stands, nil)
		})
	}

	t.Run("bytes", func(t *testing.T) {
		text := "a/b \"c\"\\\t\x01&" + string(rune(0xe9)) + strings.Repeat("d", 80)
		full := FavoritesDocument{Tracks: []FavoriteTrackRow{{Path: "long.flac", Title: strings.Repeat("t", MaxFavoritesBodyBytes-64<<10), FavoritedAt: 1}}}
		for i := range 20 {
			full.Tracks = append(full.Tracks, FavoriteTrackRow{OriginFingerprint: "AB:CD", OriginPath: fmt.Sprint(i, text), Title: text, Artist: text, FavoritedAt: math.MaxInt64})
			full.Tombstones = append(full.Tombstones, FavoriteTombstone{Path: fmt.Sprint(i, text), RemovedAt: math.MaxInt64, Revision: 1})
			full.Albums = append(full.Albums, FavoriteAlbumRow{AlbumArtist: text, Album: text, Year: i, FavoritedAt: math.MaxInt64})
			full.AlbumTombstones = append(full.AlbumTombstones, FavoriteAlbumTombstone{Album: text, Year: i, RemovedAt: math.MaxInt64, Revision: 1})
		}
		with := func(n int) FavoritesDocument {
			next := full
			next.Tracks = append(slices.Clone(full.Tracks), FavoriteTrackRow{Path: "new.flac", Title: strings.Repeat("u", n), FavoritedAt: 5_000})
			return next
		}
		refused := sort.Search(64<<10, func(n int) bool { return !phoneCanSendFavorites(with(n)) })
		if at := phonesFavoritesBytes(t, with(refused-1)); at > MaxFavoritesBodyBytes {
			t.Errorf("a document a phone sends in %d bytes is taken, more than the %d its PUT may have", at, MaxFavoritesBodyBytes)
		}
		if at := phonesFavoritesBytes(t, with(refused)); at < MaxFavoritesBodyBytes-4*phoneFrameBytes {
			t.Errorf("a document a phone sends in %d bytes is refused, far under the %d its PUT may have", at, MaxFavoritesBodyBytes)
		}
		s := newDeviceTestStore(t)
		seedFavorites(t, s, full)
		setClock(s, 5_000)
		heart := func(n int) FavoriteChange {
			row := with(n).Tracks[len(full.Tracks)]
			return FavoriteChange{Track: &row, Favorite: true}
		}
		set(t, s, heart(refused), ErrFavoritesFull)
		set(t, s, heart(refused-1), nil)
		set(t, s, FavoriteChange{Track: &FavoriteTrackRow{Path: "long.flac"}}, nil)
	})
}

// TestAHeartRefusesWhatNoPhoneCouldRead, and one with no writer: nothing is
// written, not even an empty document.
func TestAHeartRefusesWhatNoPhoneCouldRead(t *testing.T) {
	s, _, notes := openNotifyingStore(t)
	song, album := &FavoriteTrackRow{Path: "a.flac"}, &FavoriteAlbumRow{Album: "A"}
	for name, c := range map[string]FavoriteChange{
		"neither a song nor an album":  {},
		"a song and an album at once":  {Track: song, Album: album},
		"a song without a path":        {Track: &FavoriteTrackRow{Title: "A"}},
		"a song of another source":     {Track: &FavoriteTrackRow{OriginFingerprint: "AB", OriginPath: "a.flac"}},
		"a song of here and elsewhere": {Track: &FavoriteTrackRow{Path: "a.flac", OriginFingerprint: "AB", OriginPath: "a.flac"}},
		"an album without a title":     {Album: &FavoriteAlbumRow{AlbumArtist: "A"}},
		"an album titled with spaces":  {Album: &FavoriteAlbumRow{AlbumArtist: "A", Album: "  "}},
		"a year below zero":            {Album: &FavoriteAlbumRow{Album: "A", Year: -1}},
	} {
		for _, favorite := range []bool{true, false} {
			c.Favorite = favorite
			if changed, err := s.SetFavorite(context.Background(), ConsoleDeviceToken, c); err == nil || changed {
				t.Errorf("%s, favorite=%v: answered %v, %v, want a refusal", name, favorite, changed, err)
			}
		}
	}
	if _, err := s.SetFavorite(context.Background(), "", FavoriteChange{Track: song, Favorite: true}); err == nil {
		t.Error("a heart with no writer was taken")
	}
	if doc := favoritesOf(t, s); doc.Stored || len(notes.fav) != 0 {
		t.Errorf("the refused hearts left a document (%+v), published %v", doc, notes.fav)
	}
}

// TestAHeartIsWrittenAtTheTimeAPhoneReads: nanoseconds since 1970, by this
// bridge's own clock.
func TestAHeartIsWrittenAtTheTimeAPhoneReads(t *testing.T) {
	s := newDeviceTestStore(t)
	before := time.Now().UnixNano()
	if _, err := s.SetFavorite(context.Background(), ConsoleDeviceToken, FavoriteChange{Track: &FavoriteTrackRow{Path: "a.flac", FavoritedAt: 3}, Favorite: true}); err != nil {
		t.Fatal(err)
	}
	if at := favoritesOf(t, s).Tracks[0].FavoritedAt; at < before || at > time.Now().UnixNano() {
		t.Errorf("the heart is of %d, want the time it was given, after %d", at, before)
	}
}
