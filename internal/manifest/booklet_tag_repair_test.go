package manifest

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/formatgate"
)

// A booklet's tag is a copy on the row of each track of its release, so a row
// the scanner writes anew has none while the booklet's own record stands
// (backlog B1797). These tests are the store's half of putting it back: which
// releases BookletTagsToRepair finds, how it reads the tracks, and each way a
// row comes to lack the tag.

// TestBookletTagsToRepairFindsEachReleaseOnce: a release is found for each
// kind of tag that is not its booklet's, once however many of its tracks have
// one, with the booklet's tag to write. A release is left out for each reason
// alone, every other condition holding. Writing what it found leaves nothing
// to find: the read and the write match the same tracks.
func TestBookletTagsToRepairFindsEachReleaseOnce(t *testing.T) {
	const own = "this booklet's tag"
	releases := []struct {
		name        string
		tags        []any // each of its tracks' booklet_tag, nil for NULL
		etag        string
		unavailable bool
		artworkID   bool // its tracks name it by their artwork id alone
		stamped     int64
	}{
		{name: "a track with no tag", tags: []any{nil}, etag: own, stamped: 1},
		{name: "a track with an empty tag", tags: []any{""}, etag: own, stamped: 1},
		{name: "a track with another tag", tags: []any{"another"}, etag: own, stamped: 1},
		{name: "three such tracks beside one that has it", tags: []any{nil, "", own, "another"}, etag: own, stamped: 3},
		{name: "tracks that all have it", tags: []any{own, own}, etag: own},
		{name: "no booklet any more", tags: []any{nil}, etag: own, unavailable: true},
		{name: "a booklet with no tag of its own", tags: []any{"another"}},
		{name: "no tracks", etag: own},
		{name: "tracks whose artwork id alone names it", tags: []any{nil}, etag: own, artworkID: true},
	}
	ctx := context.Background()
	s := openAtlasTestStore(t)
	idOf := func(i int) string { return fmt.Sprintf("%08d-1797-4000-8000-000000000000", i+1) }
	want := map[string]int64{}
	for i, r := range releases {
		tracks := make([]*Track, len(r.tags))
		for n := range tracks {
			tracks[n] = &Track{Path: fmt.Sprintf("%d/%d.flac", i, n), Size: 1, ModTime: reproT0, MusicBrainzAlbumID: idOf(i)}
			if r.artworkID {
				tracks[n].MusicBrainzAlbumID, tracks[n].ArtworkMBID = "", idOf(i)
			}
		}
		if err := s.UpsertTrackBatch(ctx, tracks); err != nil {
			t.Fatal(err)
		}
		if err := s.UpsertBookletAvailability(ctx, idOf(i), true, r.etag, 1024); err != nil {
			t.Fatal(err)
		}
		// By SQL, for the two states no writer leaves today: an empty tag on
		// a track, and an unavailable record that still has its own.
		for n, tag := range r.tags {
			if _, err := s.db.Exec(`UPDATE tracks SET booklet_tag = ? WHERE path = ?`, tag, tracks[n].Path); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.db.Exec(`UPDATE booklets SET available = ? WHERE release_mbid = ?`, !r.unavailable, idOf(i)); err != nil {
			t.Fatal(err)
		}
		if r.stamped > 0 {
			want[idOf(i)] = r.stamped
		}
	}

	found, err := s.BookletTagsToRepair(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stamped := map[string]int64{}
	for _, row := range found {
		if _, twice := stamped[row.ReleaseMBID]; twice {
			t.Errorf("release %s was found twice", row.ReleaseMBID)
		}
		if row.Etag != own || !row.Available {
			t.Errorf("release %s was found as %+v, want its booklet's record", row.ReleaseMBID, row)
		}
		if stamped[row.ReleaseMBID], err = s.SetBookletTagAndBumpIndex(ctx, row.ReleaseMBID, row.Etag); err != nil {
			t.Fatal(err)
		}
	}
	for i, r := range releases {
		if stamped[idOf(i)] != want[idOf(i)] {
			t.Errorf("%s: %d track(s) stamped, want %d", r.name, stamped[idOf(i)], want[idOf(i)])
		}
	}
	if left, err := s.BookletTagsToRepair(ctx); err != nil || len(left) != 0 {
		t.Errorf("once what was found is written, %+v is found (%v), want nothing", left, err)
	}
}

// TestBookletTagsToRepairSearchesTheTracks pins the plan: the tracks of each
// booklet are searched through their release index and never scanned, for a
// scan reads every track's tags. The same read without the + scans them,
// which is why the + is there.
func TestBookletTagsToRepairSearchesTheTracks(t *testing.T) {
	s := openAtlasTestStore(t)
	const search, scan = "SEARCH t USING INDEX idx_tracks_release_mbid", "SCAN t"
	if plan := explainPlan(t, s, bookletTagsToRepairSQL); !strings.Contains(plan, search) || strings.Contains(plan, scan) {
		t.Errorf("the plan is %q, want %q and no %q", plan, search, scan)
	}
	bare := strings.Replace(bookletTagsToRepairSQL, "= +b.release_mbid", "= b.release_mbid", 1)
	if plan := explainPlan(t, s, bare); !strings.Contains(plan, scan) {
		t.Errorf("without the + the plan is %q, want a %q: if SQLite no longer needs it, drop it", plan, scan)
	}
}

// bookletAlbum is a scanned album of two songs whose booklet an earlier check
// found: its record is there and both rows have its tag.
type bookletAlbum struct {
	root  string
	store *Store
	sc    *Scanner
}

const albumEtag = "the album's booklet"

func newBookletAlbum(t *testing.T) *bookletAlbum {
	t.Helper()
	a := &bookletAlbum{root: t.TempDir()}
	a.song(t, a.root, "Band/Album/01.flac", bkRel1)
	a.song(t, a.root, "Band/Album/02.flac", bkRel1)
	a.store, a.sc = newScanFixture(t, a.root)
	scanOnce(t, a.sc, "the first scan")
	ctx := context.Background()
	if _, err := a.store.SetBookletTagAndBumpIndex(ctx, bkRel1, albumEtag); err != nil {
		t.Fatal(err)
	}
	if err := a.store.UpsertBookletAvailability(ctx, bkRel1, true, albumEtag, 1024); err != nil {
		t.Fatal(err)
	}
	a.requireTags(t, "after the check", map[string]string{"Band/Album/01.flac": albumEtag, "Band/Album/02.flac": albumEtag})
	return a
}

// song writes a file whose tags name release.
func (a *bookletAlbum) song(t *testing.T, root, rel, release string) {
	t.Helper()
	tags := bandTags(rel, "Band", "Album", "2001")
	tags["MUSICBRAINZ_ALBUMID"] = release
	libraryFLAC(t, root, rel, tags)
}

// requireTags fails the test unless the served rows are these with these tags.
func (a *bookletAlbum) requireTags(t *testing.T, when string, want map[string]string) {
	t.Helper()
	tracks, err := a.store.ListServedTracks(context.Background(), nil, formatgate.Set{})
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]string, len(tracks))
	for _, track := range tracks {
		got[track.Path] = track.BookletTag
	}
	if !maps.Equal(got, want) {
		t.Fatalf("%s: the served rows' booklet tags are %q, want %q", when, got, want)
	}
}

// rowTimes is what a repair must leave as it is on every row.
type rowTimes struct{ enriched, firstIndexed int64 }

func (a *bookletAlbum) times(t *testing.T) map[string]rowTimes {
	t.Helper()
	rows, err := a.store.db.Query(`SELECT path, enriched_at, first_indexed_at FROM tracks`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]rowTimes{}
	for rows.Next() {
		var path string
		var at rowTimes
		if err := rows.Scan(&path, &at.enriched, &at.firstIndexed); err != nil {
			t.Fatal(err)
		}
		out[path] = at
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// repair asserts that the booklet's record is still there and that the check
// would leave its release out, then reads and writes as the harvest's repair
// does, and asserts that no row's enrichment or first-indexed time moved.
func (a *bookletAlbum) repair(t *testing.T, when string) {
	t.Helper()
	ctx := context.Background()
	if row := mustGetBooklet(t, a.store, bkRel1); !row.Available || row.Etag != albumEtag {
		t.Fatalf("%s: the booklet's record is %+v, want it as the check left it", when, row)
	}
	if ask, err := a.store.BookletsToCheck(ctx, []string{bkRel1}, 8); err != nil || len(ask) != 0 {
		t.Fatalf("%s: the check would ask about %q (%v), want nothing", when, ask, err)
	}
	if _, err := a.store.db.Exec(`UPDATE tracks SET enriched_at = 1797`); err != nil {
		t.Fatal(err)
	}
	before := a.times(t)
	found, err := a.store.BookletTagsToRepair(ctx)
	if err != nil || len(found) != 1 {
		t.Fatalf("%s: %+v to repair (%v), want the album alone", when, found, err)
	}
	if _, err := a.store.SetBookletTagAndBumpIndex(ctx, found[0].ReleaseMBID, found[0].Etag); err != nil {
		t.Fatal(err)
	}
	if after := a.times(t); !maps.Equal(after, before) {
		t.Errorf("%s: the repair moved the rows' times from %v to %v", when, before, after)
	}
}

// TestARenamedAlbumGetsItsBookletBack: the scans after a rename write the
// album's songs as new rows with no tag, and delete the old ones.
func TestARenamedAlbumGetsItsBookletBack(t *testing.T) {
	a := newBookletAlbum(t)
	if err := os.Rename(filepath.Join(a.root, "Band", "Album"), filepath.Join(a.root, "Band", "Renamed")); err != nil {
		t.Fatal(err)
	}
	a.sc.SetDeleteThreshold(3) // serve's
	for range 3 {
		scanOnce(t, a.sc, "a scan after the rename")
	}
	a.requireTags(t, "after the rename", map[string]string{"Band/Renamed/01.flac": "", "Band/Renamed/02.flac": ""})
	a.repair(t, "after the rename")
	a.requireTags(t, "after the repair", map[string]string{"Band/Renamed/01.flac": albumEtag, "Band/Renamed/02.flac": albumEtag})
}

// TestAChangeOfLibraryFoldersGetsTheBookletBack: a second library folder wipes
// every row and the scan writes them again under the first one's name, with no
// tag, and so does taking it away again.
func TestAChangeOfLibraryFoldersGetsTheBookletBack(t *testing.T) {
	a := newBookletAlbum(t)
	other := filepath.Join(t.TempDir(), "Second")
	a.song(t, other, "Band/Other/01.flac", bkRel2)
	base := filepath.Base(a.root)

	recordAndWipe(t, a.store, false, base)
	a.sc.SetRoots([]string{a.root, other})
	scanOnce(t, a.sc, "the scan of two folders")
	two := map[string]string{base + "/Band/Album/01.flac": "", base + "/Band/Album/02.flac": "", "Second/Band/Other/01.flac": ""}
	a.requireTags(t, "with two folders", two)
	a.repair(t, "with two folders")
	two[base+"/Band/Album/01.flac"], two[base+"/Band/Album/02.flac"] = albumEtag, albumEtag
	a.requireTags(t, "with two folders, repaired", two)

	recordAndWipe(t, a.store, true, base)
	a.sc.SetRoots([]string{a.root})
	scanOnce(t, a.sc, "the scan of one folder again")
	a.requireTags(t, "with one folder again", map[string]string{"Band/Album/01.flac": "", "Band/Album/02.flac": ""})
	a.repair(t, "with one folder again")
	a.requireTags(t, "with one folder again, repaired",
		map[string]string{"Band/Album/01.flac": albumEtag, "Band/Album/02.flac": albumEtag})
}

// TestASongAddedToAnAlbumGetsItsBooklet: the new song's row alone lacks the
// tag, and the repair's write leaves the other rows as they are.
func TestASongAddedToAnAlbumGetsItsBooklet(t *testing.T) {
	a := newBookletAlbum(t)
	a.song(t, a.root, "Band/Album/03.flac", bkRel1)
	scanOnce(t, a.sc, "the scan after the song came")
	want := map[string]string{"Band/Album/01.flac": albumEtag, "Band/Album/02.flac": albumEtag, "Band/Album/03.flac": ""}
	a.requireTags(t, "after the song came", want)
	stamp := trackIndexedAt(t, a.store, "Band/Album/01.flac")
	a.repair(t, "after the song came")
	want["Band/Album/03.flac"] = albumEtag
	a.requireTags(t, "after the repair", want)
	if got := trackIndexedAt(t, a.store, "Band/Album/01.flac"); got != stamp {
		t.Errorf("the repair sent a song that had its tag again: indexed_at %d, was %d", got, stamp)
	}
}
