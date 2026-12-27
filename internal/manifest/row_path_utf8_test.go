package manifest

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/formatgate"
)

// Backlog B1804. tracks.path holds a file's name byte for byte as the disk has
// it. The copy inside tags_json is UTF-8, each run of other bytes one U+FFFD
// (marshalForStorage, backlog B181), and every reader took its Track's Path
// from that copy. So a file named in an old encoding came back under a name no
// row has, and what the enricher and the passes after a scan wrote back
// matched no row, or the row of a file really named with U+FFFD. The tests
// write such names into the database only: macOS refuses to create them.

const (
	// illFormedPair is illFormedFolder with two such bytes in a row, which
	// tags_json holds as one U+FFFD and strings.ToLower turns into two.
	illFormedPair = "Alb\xe9\xe8um"
	// replacedFolder is how tags_json spells both folders, and a name a
	// folder can really have.
	replacedFolder = "Alb\uFFFDum"
)

// putRows writes rows in one batch, so they all have one indexed_at.
func putRows(t *testing.T, s *Store, rows ...*Track) {
	t.Helper()
	if err := s.UpsertTrackBatch(context.Background(), rows); err != nil {
		t.Fatal(err)
	}
}

// requireStored fails the test unless the tags_json of the row at path holds
// want in member, "" for no such member. It reads by the row's key, never
// through a Track.
func requireStored(t *testing.T, s *Store, path, member, want string) {
	t.Helper()
	var got sql.NullString
	if err := s.db.QueryRow(`SELECT CAST(json_extract(tags_json, '$.' || ?) AS TEXT) FROM tracks WHERE path = ?`,
		member, path).Scan(&got); err != nil {
		t.Fatalf("%s of %q: %v", member, path, err)
	}
	if got.String != want {
		t.Errorf("the row at %q holds %s %q, want %q", path, member, got.String, want)
	}
}

// requireUntouched fails the test unless the row at path still holds before.
func requireUntouched(t *testing.T, s *Store, path string, before storedRow) {
	t.Helper()
	if got, ok := storedRowAt(t, s, path); !ok || got != before {
		t.Errorf("the row at %q holds %+v, want it as it was, %+v", path, got, before)
	}
}

// runStep runs one pass over the library and requires that it writes want
// rows.
func runStep(t *testing.T, sc *Scanner, routed map[string]struct{}, step reconcileStep, want int) {
	t.Helper()
	n, err := sc.runReconcileStep(context.Background(), routed, step)
	if err != nil {
		t.Fatalf("%s: %v", step.label, err)
	}
	if n != want {
		t.Errorf("%s wrote %d rows, want %d", step.label, n, want)
	}
}

// TestTheEnrichersBatchCarriesTheRowsOwnPath: the enricher is handed the path
// its row has, so its stamp lands, what it found is stored, and the next batch
// is empty. The stamp was refused as a row changed meanwhile, and the track
// was offered again in every batch for as long as the bridge ran.
func TestTheEnrichersBatchCarriesTheRowsOwnPath(t *testing.T) {
	requireIllFormed(t, illFormedPath)
	ctx := context.Background()
	s := openTestStore(t)
	putRows(t, s, &Track{Path: illFormedPath, Title: "Track", Artist: "Artist", Album: "Album"})

	batch, err := s.UnenrichedTracks(ctx, 10)
	if err != nil || len(batch) != 1 {
		t.Fatalf("UnenrichedTracks: %d tracks, err %v, want the one row", len(batch), err)
	}
	if batch[0].Path != illFormedPath {
		t.Errorf("the enricher is handed the path %q, want the row's own, %q", batch[0].Path, illFormedPath)
	}
	found := batch[0]
	found.MusicBrainzAlbumID, found.ArtistMBID = stampRelease, stampArtist
	if err := s.MarkEnriched(ctx, &found); err != nil {
		t.Errorf("MarkEnriched: %v, want the row stamped", err)
	}
	if enrichedAtOf(t, s, illFormedPath) == 0 {
		t.Error("enriched_at is still 0 after the stamp")
	}
	requireStored(t, s, illFormedPath, "musicBrainzAlbumID", stampRelease)
	requireStored(t, s, illFormedPath, "artistMBID", stampArtist)

	next, err := s.UnenrichedTracks(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(next) != 0 {
		t.Errorf("the next batch offers %d tracks, want none", len(next))
	}
}

// TestGetTrackReturnsThePathItWasAsked: a Track read by its key carries that
// key, whatever bytes it holds, and not the copy inside tags_json.
func TestGetTrackReturnsThePathItWasAsked(t *testing.T) {
	s := openTestStore(t)
	for _, path := range []string{
		"Album/track.flac", illFormedPath, illFormedPair + "/track.flac", replacedFolder + "/track.flac",
	} {
		putRows(t, s, &Track{Path: path, Title: "Track"})
		if got := readTrack(t, s, path).Path; got != path {
			t.Errorf("GetTrack(%q) carries the path %q", path, got)
		}
	}
}

// TestAStampReachesItsOwnRowBesideAFileWithTheReplacedName: two files written
// in one batch have one indexed_at, so a stamp that named the first by the
// copy inside tags_json passed the second row's compare-and-set, and wrote the
// first file's tags over the second's.
func TestAStampReachesItsOwnRowBesideAFileWithTheReplacedName(t *testing.T) {
	const other = replacedFolder + "/track.flac"
	ctx := context.Background()
	s := openTestStore(t)
	putRows(t, s, &Track{Path: illFormedPath, Title: "Not UTF-8"}, &Track{Path: other, Title: "Another file"})
	before, _ := storedRowAt(t, s, other)
	if at := trackIndexedAt(t, s, illFormedPath); at != before.indexedAt {
		t.Fatalf("the rows have indexed_at %d and %d, want one: this test proves nothing", at, before.indexedAt)
	}

	batch, err := s.UnenrichedTracks(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(batch, func(tr Track) bool { return tr.Title == "Not UTF-8" })
	if i < 0 {
		t.Fatalf("the enricher's batch of %d tracks does not hold the track", len(batch))
	}
	batch[i].MusicBrainzAlbumID = stampRelease
	if err := s.MarkEnriched(ctx, &batch[i]); err != nil {
		t.Errorf("MarkEnriched: %v, want the row stamped", err)
	}
	requireStored(t, s, illFormedPath, "musicBrainzAlbumID", stampRelease)
	requireUntouched(t, s, other, before)
	if at := enrichedAtOf(t, s, other); at != 0 {
		t.Errorf("the other file's row has enriched_at %d, want 0: it was not looked up", at)
	}
}

// TestAPassWritesItsOwnRowBesideAFileWithTheReplacedName is the same for the
// passes after a scan, with the byte in the file's name and in its folder's:
// the value the first file misses is filled in its own row, and the other
// file's row, in a folder of its own in the second case, is left as it was.
func TestAPassWritesItsOwnRowBesideAFileWithTheReplacedName(t *testing.T) {
	for _, tc := range []struct {
		name         string
		step         reconcileStep
		track, other *Track
		beside       []*Track
		member, want string
	}{
		{
			name: "in the file's name", step: trackNumberStep,
			track:  &Track{Path: "Album/06. Caf\xe9.flac", Title: "Not UTF-8"},
			other:  &Track{Path: "Album/06. Caf\uFFFD.flac", Title: "Another file", TrackNumber: intptr(60)},
			member: "trackNumber", want: "6",
		},
		{
			name: "in the folder's name", step: yearStep,
			track: &Track{Path: illFormedPath, Title: "Not UTF-8", Album: "Album Title"},
			other: &Track{Path: replacedFolder + "/track.flac", Title: "Another file", Album: "Album Title"},
			beside: []*Track{
				{Path: illFormedFolder + "/02.flac", Title: "Two", Album: "Album Title", Year: intptr(2001)},
				{Path: illFormedFolder + "/03.flac", Title: "Three", Album: "Album Title", Year: intptr(2001)},
			},
			member: "year", want: "2001",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, sc := newScanFixture(t, t.TempDir())
			putRows(t, s, append(tc.beside, tc.track, tc.other)...)
			before, _ := storedRowAt(t, s, tc.other.Path)
			runStep(t, sc, nil, tc.step, 1)
			requireStored(t, s, tc.track.Path, tc.member, tc.want)
			requireUntouched(t, s, tc.other.Path, before)
		})
	}
}

// TestEachPassSettlesARowWhoseNameIsNotUTF8 runs every pass of reconcileSteps
// over a track that needs it and two that do not, under an ordinary name,
// which was settled before backlog B1804 too, and under names that are not
// UTF-8. Each time the pass writes that track's row alone, once, keeping its
// enriched_at. The year by MBID comes from another folder.
func TestEachPassSettlesARowWhoseNameIsNotUTF8(t *testing.T) {
	const title = "Album Title"
	missesItsYear := func(string) Track { return Track{Album: title} }
	cases := []struct {
		step         reconcileStep
		track        func(folder string) Track
		beside       Track
		elsewhere    []*Track
		member, want string
	}{
		{
			step:   albumTitleStep,
			track:  func(folder string) Track { return Track{Album: folder} },
			beside: Track{Album: title}, member: "album", want: title,
		},
		{
			step:   albumArtistStep,
			track:  func(string) Track { return Track{Album: title, AlbumArtist: "Band; Guest"} },
			beside: Track{Album: title, AlbumArtist: "Band"}, member: "albumArtist", want: "Band",
		},
		{
			step: yearStep, track: missesItsYear,
			beside: Track{Album: title, Year: intptr(2001)}, member: "year", want: "2001",
		},
		{
			step:   yearByMBIDStep,
			track:  func(string) Track { return Track{Album: title, MusicBrainzAlbumID: stampRelease} },
			beside: Track{Album: title},
			elsewhere: []*Track{{Path: "Elsewhere/01. Plain.flac", Title: "Plain", Album: title,
				MusicBrainzAlbumID: stampRelease, Year: intptr(1999), TrackNumber: intptr(1)}},
			member: "year", want: "1999",
		},
		{
			step: yearAfterMBIDStep, track: missesItsYear,
			beside: Track{Album: title, Year: intptr(2001)}, member: "year", want: "2001",
		},
		{
			step:   trackNumberStep,
			track:  func(string) Track { return Track{} },
			member: "trackNumber", want: "6",
		},
	}
	if len(cases) != len(reconcileSteps) {
		t.Fatalf("%d cases for the %d passes of reconcileSteps", len(cases), len(reconcileSteps))
	}
	for i, tc := range cases {
		if tc.step.label != reconcileSteps[i].label {
			t.Fatalf("case %d is %q, want reconcileSteps' %q", i, tc.step.label, reconcileSteps[i].label)
		}
		for _, name := range []struct{ of, folder, file string }{
			{"an ordinary name", "Album", "06. Cafe.flac"},
			{"a bad byte in the folder", illFormedFolder, "06. Cafe.flac"},
			{"two bad bytes in a row in the folder", illFormedPair, "06. Cafe.flac"},
			{"a bad byte in the file's name", "Album", "06. Caf\xe9.flac"},
		} {
			t.Run(tc.step.label+"/"+name.of, func(t *testing.T) {
				s, sc := newScanFixture(t, t.TempDir())
				track := tc.track(name.folder)
				track.Path, track.Title = name.folder+"/"+name.file, "Track"
				seven, eight := tc.beside, tc.beside
				seven.Path, seven.Title, seven.TrackNumber = name.folder+"/07. Plain.flac", "Seven", intptr(7)
				eight.Path, eight.Title, eight.TrackNumber = name.folder+"/08. Plain.flac", "Eight", intptr(8)
				putRows(t, s, append([]*Track{&track, &seven, &eight}, tc.elsewhere...)...)
				before := rewindAll(t, s)

				runStep(t, sc, nil, tc.step, 1)
				requireStored(t, s, track.Path, tc.member, tc.want)
				if moved := movedRows(t, s, before); !slices.Equal(moved, []string{track.Path}) {
					t.Errorf("rows moved: %q, want %q alone", moved, track.Path)
				}
				if at := enrichedAtOf(t, s, track.Path); at != 1 {
					t.Errorf("enriched_at = %d, want 1: a pass keeps it", at)
				}
				runStep(t, sc, nil, tc.step, 0)
			})
		}
	}
}

// TestTheAlbumTitlePassTakesTwoBadBytesForTheFoldersName: a title taken from a
// folder named with two bad bytes in a row is stored with one U+FFFD, and the
// album title pass still takes it for the folder's name. What the pass decides
// is as it was; that its answer is written is the test before this one.
func TestTheAlbumTitlePassTakesTwoBadBytesForTheFoldersName(t *testing.T) {
	s, sc := newScanFixture(t, t.TempDir())
	first := illFormedPair + "/01.flac"
	putRows(t, s,
		&Track{Path: first, Title: "One", Album: illFormedPair},
		&Track{Path: illFormedPair + "/02.flac", Title: "Two", Album: "Album Title"},
		&Track{Path: illFormedPair + "/03.flac", Title: "Three", Album: "Album Title"})
	requireStored(t, s, first, "album", replacedFolder)

	targets, err := sc.streamReconcileTargets(context.Background(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	fixes := albumTitleStep.decide(targets)
	if len(fixes) != 1 || fixes[0].Album != "Album Title" {
		t.Errorf("the pass gives %d tracks a title, want the first alone: %+v", len(fixes), fixes)
	}
}

// heldRow is a track of the held re-reads' album, as its file and the passes
// left it.
func heldRow(path string) *Track {
	return &Track{Path: path, Size: 10, ModTime: time.Unix(1577934245, 0).UTC(),
		Title: "Track", Artist: "Band", Album: "Album Title", AlbumArtist: "Band", Year: intptr(2011)}
}

// TestAHeldReReadFindsTheRowWhoseNameIsNotUTF8: a version-stale re-read held
// for the scan's tail (settleHeldReconciles) is found by its row's path among
// the library's rows, so it is judged by the values the passes give it. One
// that changes nothing is stamped, the year pass's record beside the stamp
// where that alone differs, with no revision and its enrichment kept, and one
// whose tags did change is written once, with nothing left for the passes. The
// lookup missed, and each was written whole with its file's own values.
func TestAHeldReReadFindsTheRowWhoseNameIsNotUTF8(t *testing.T) {
	seed := func(t *testing.T, stored *Track) (*Store, *Scanner, map[string]int64) {
		t.Helper()
		s, sc := newScanFixture(t, t.TempDir())
		dir := trackDir(stored.Path)
		putRows(t, s, stored, heldRow(dir+"/02.flac"), heldRow(dir+"/03.flac"))
		return s, sc, rewindAll(t, s)
	}
	settle := func(t *testing.T, sc *Scanner, reread *Track) {
		t.Helper()
		reread.awaitsReconcile = true
		sc.heldReconciles = []*Track{reread}
		if n := sc.settleHeldReconciles(context.Background(), nil); n != 1 {
			t.Errorf("the tail wrote %d held re-reads, want 1", n)
		}
	}

	t.Run("what a pass gives back is stamped", func(t *testing.T) {
		s, sc, before := seed(t, heldRow(illFormedPath))
		reread := heldRow(illFormedPath)
		reread.AlbumArtist = "Band; Guest"
		settle(t, sc, reread)
		requireStored(t, s, illFormedPath, "albumArtist", "Band")
		requireNoRevision(t, s, "the held re-read", []string{illFormedPath}, before)
	})
	t.Run("a year record alone is written beside the stamp", func(t *testing.T) {
		stored := heldRow(illFormedPath)
		stored.taggedYear = &yearRecord{year: intptr(1950)}
		s, sc, before := seed(t, stored)
		reread := heldRow(illFormedPath)
		reread.Year = intptr(1968)
		settle(t, sc, reread)
		requireStored(t, s, illFormedPath, "year", "2011")
		requireStored(t, s, illFormedPath, "taggedYear.year", "1968")
		requireNoRevision(t, s, "the held re-read", []string{illFormedPath}, before)
	})
	// A file with no album tag has its folder's name for one, which the
	// extractor hands over as tags_json stores it and the title pass replaces.
	t.Run("its folder's name for a title, two bad bytes in a row", func(t *testing.T) {
		pair := illFormedPair + "/track.flac"
		s, sc, before := seed(t, heldRow(pair))
		reread := heldRow(pair)
		reread.Album = replacedFolder
		settle(t, sc, reread)
		requireStored(t, s, pair, "album", "Album Title")
		requireNoRevision(t, s, "the held re-read", []string{pair}, before)
	})
	t.Run("a changed track is written once", func(t *testing.T) {
		s, sc, before := seed(t, heldRow(illFormedPath))
		reread := heldRow(illFormedPath)
		reread.Title, reread.AlbumArtist = "Track (Remaster)", "Band; Guest"
		settle(t, sc, reread)
		requireStored(t, s, illFormedPath, "title", "Track (Remaster)")
		requireStored(t, s, illFormedPath, "albumArtist", "Band")
		if moved := movedRows(t, s, before); !slices.Equal(moved, []string{illFormedPath}) {
			t.Errorf("rows moved: %q, want the re-read's alone", moved)
		}
		for _, step := range reconcileSteps {
			runStep(t, sc, nil, step, 0)
		}
	})
}

// TestARoutedRowWhoseNameIsNotUTF8StaysOutOfThePasses: the routed set holds the
// row's own path, so the passes know the row by it, neither writing it nor
// lending its year to a stray of its release in the filesystem.
func TestARoutedRowWhoseNameIsNotUTF8StaysOutOfThePasses(t *testing.T) {
	const stray = "Elsewhere/01. Plain.flac"
	ctx := context.Background()
	s, sc := newScanFixture(t, t.TempDir())
	seedRoutedAlbumTrack(t, s, &Track{Path: illFormedPath, Album: "Album Title",
		MusicBrainzAlbumID: stampRelease, Year: intptr(1999)})
	putRows(t, s, &Track{Path: stray, Title: "Plain", Album: "Album Title",
		MusicBrainzAlbumID: stampRelease, TrackNumber: intptr(1)})
	before := rewindAll(t, s)

	routed, err := sc.routedExclusionSet(ctx)
	if err != nil {
		t.Fatal(err)
	}
	targets, err := sc.streamReconcileTargets(ctx, routed, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 1 || targets[0].Path != stray {
		t.Errorf("the passes read %d rows, want the one in the filesystem", len(targets))
	}
	for _, step := range reconcileSteps {
		runStep(t, sc, routed, step, 0)
	}
	if moved := movedRows(t, s, before); len(moved) != 0 {
		t.Errorf("rows moved: %q, want none", moved)
	}
}

// TestAStampLeavesTheStoredCopyOfThePathReplaced holds what a stamp stores to
// what it stored before backlog B1804: the path inside tags_json is UTF-8, one
// U+FFFD for each run of bad bytes, though the Track stamped carries its row's
// own path.
func TestAStampLeavesTheStoredCopyOfThePathReplaced(t *testing.T) {
	const want = "{\"path\":\"Alb\uFFFDum/track.flac\","
	for _, path := range []string{illFormedPath, illFormedPair + "/track.flac"} {
		ctx := context.Background()
		s := openTestStore(t)
		tr := &Track{Path: path, Title: "Track"}
		if err := s.UpsertTrack(ctx, tr); err != nil {
			t.Fatal(err)
		}
		tr.MusicBrainzAlbumID = stampRelease
		if err := s.MarkEnriched(ctx, tr); err != nil {
			t.Fatal(err)
		}
		requireStored(t, s, path, "musicBrainzAlbumID", stampRelease)
		if row, _ := storedRowAt(t, s, path); !strings.HasPrefix(row.tags, want) {
			t.Errorf("the stamp of %q stored %s, want it to begin %s", path, row.tags, want)
		}
	}
}

// TestAClientIsSentTheReplacedPath holds what a client reads to what it read
// before backlog B1804: StreamTracks and the pages send the copy of the path
// inside tags_json, and a page's cursor is made of that copy.
func TestAClientIsSentTheReplacedPath(t *testing.T) {
	const (
		wantTrack = "{\"path\":\"Alb\uFFFDum/track.flac\",\"size\":10,\"mtime\":\"2020-01-02T03:04:05Z\"," +
			"\"firstIndexedAt\":\"2020-01-02T03:04:05Z\",\"title\":\"Track\",\"enriched\":false}"
		// The path itself, and "ape,wavpack", a NUL and the path, in base64.
		wantCursor         = "Alb\uFFFDum/track.flac"
		wantDeclaredCursor = "f1.YXBlLHdhdnBhY2sAQWxi77-9dW0vdHJhY2suZmxhYw"
	)
	requireTrack := func(t *testing.T, reader string, tr *Track) {
		t.Helper()
		got, err := json.Marshal(tr)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != wantTrack {
			t.Errorf("%s sends %s, want %s", reader, got, wantTrack)
		}
	}
	for _, path := range []string{illFormedPath, illFormedPair + "/track.flac"} {
		ctx := context.Background()
		s := openTestStore(t)
		at := time.Unix(1577934245, 0).UTC()
		putRows(t, s, &Track{Path: path, Size: 10, ModTime: at, Title: "Track"},
			&Track{Path: "Zed/01.flac", Size: 10, ModTime: at, Title: "Last"})
		if _, err := s.db.Exec(`UPDATE tracks SET first_indexed_at = ?`, at.UnixNano()); err != nil {
			t.Fatal(err)
		}

		rows := 0
		if err := s.StreamTracks(ctx, nil, func(tr *Track) error {
			if rows == 0 {
				requireTrack(t, "StreamTracks", tr)
			}
			rows++
			return nil
		}); err != nil || rows != 2 {
			t.Fatalf("StreamTracks: %d rows, err %v, want 2", rows, err)
		}
		for _, view := range []struct {
			name    string
			formats formatgate.Set
			cursor  string
		}{
			{"a page", formatgate.Set{}, wantCursor},
			{"a declared view's page", formatgate.All(), wantDeclaredCursor},
		} {
			page, err := BuildManifestPage(ctx, s, []string{"/library"}, "", 1, view.formats)
			if err != nil || len(page.Tracks) != 1 || page.NextCursor == nil {
				t.Fatalf("%s of one row: %+v, err %v", view.name, page, err)
			}
			requireTrack(t, view.name, &page.Tracks[0])
			if *page.NextCursor != view.cursor {
				t.Errorf("%s hands back the cursor %q, want %q", view.name, *page.NextCursor, view.cursor)
			}
		}
	}
}
