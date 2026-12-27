package manifest

import (
	"context"
	"fmt"
	"maps"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/formatgate"
)

// Tests for backlog B1798: an ID3v2.2 tag (iTunes wrote them for years) names
// its release year TYE and its original year TOR, which nothing asked for, so
// every such file indexed with neither. ExtractorVersion 34.

// requireYears fails unless tr was read from its tag, which holds the title
// Song, and carries the release and original years want, nil for absent.
// Extraction is silent about a tag it cannot parse, so a missing year says
// nothing without the title.
func requireYears(t *testing.T, tr Track, year, original *int) {
	t.Helper()
	if tr.Title != "Song" {
		t.Fatalf("Title = %q, want Song: the tag was not read", tr.Title)
	}
	if !sameIntPtr(tr.Year, year) {
		t.Errorf("Year = %s, want %s", intPtrString(tr.Year), intPtrString(year))
	}
	if !sameIntPtr(tr.OriginalYear, original) {
		t.Errorf("OriginalYear = %s, want %s", intPtrString(tr.OriginalYear), intPtrString(original))
	}
}

// TestAnID3v22TagsYearsAreRead: an ID3v2.2 tag's TYE and TOR read as an
// ID3v2.3 tag's TYER and TORY with the same text do. A year is read alone, with
// what follows it in a date, and padded. A text that holds none, an empty one
// included, is a present 0 for the release year and no original year; no frame
// is neither. A whole number outside the four digits stands as a release year,
// as dhowden reads it, and of two frames of one name the first is read.
func TestAnID3v22TagsYearsAreRead(t *testing.T) {
	for _, tc := range []struct {
		name             string
		years, originals []string // the texts of the tag's frames, in order
		year, original   *int
	}{
		{"a year", []string{"1999"}, []string{"1968"}, yearPtr(1999), yearPtr(1968)},
		{"a full date", []string{"1999-03-01"}, []string{"1968-05-01"}, yearPtr(1999), yearPtr(1968)},
		{"a year and a month", []string{"1999-03"}, []string{"1968-05"}, yearPtr(1999), yearPtr(1968)},
		{"a padded year", []string{" 1999 "}, []string{" 1968 "}, yearPtr(1999), yearPtr(1968)},
		{"an empty text", []string{""}, []string{""}, yearPtr(0), nil},
		{"no year in the text", []string{"unknown"}, []string{"unknown"}, yearPtr(0), nil},
		{"zeros", []string{"0000"}, []string{"0000"}, yearPtr(0), nil},
		{"five digits", []string{"10000"}, []string{"10000"}, yearPtr(10000), nil},
		{"a negative number", []string{"-1"}, []string{"-1"}, yearPtr(-1), nil},
		{"two frames of each", []string{"1999-03", "2005"}, []string{"1968-05", "1970"}, yearPtr(1999), yearPtr(1968)},
		{"a release year alone", []string{"1999"}, nil, yearPtr(1999), nil},
		{"an original year alone", nil, []string{"1968"}, nil, yearPtr(1968)},
		{"no frame", nil, nil, nil, nil},
	} {
		for _, v := range []struct {
			version        byte
			year, original string
		}{{2, "TYE", "TOR"}, {3, "TYER", "TORY"}} {
			t.Run(fmt.Sprintf("ID3v2.%d/%s", v.version, tc.name), func(t *testing.T) {
				var frames [][2]string
				for _, s := range tc.years {
					frames = append(frames, [2]string{v.year, s})
				}
				for _, s := range tc.originals {
					frames = append(frames, [2]string{v.original, s})
				}
				data := append(id3v2NumberTag(v.version, frames...), mp3Audio()...)
				requireYears(t, extractBytesAs(t, "a.mp3", data), tc.year, tc.original)
			})
		}
	}
}

// TestAFieldCalledTYEOrTORIsAYearInAnID3v22TagAlone: a field that happens to
// have either name in an ID3v2.3 tag (a user text), a Vorbis comment or an MP4
// (a freeform) is no year, and a date with no year in it keeps its present 0
// beside one. Each title comes after the fields, so they were walked.
func TestAFieldCalledTYEOrTORIsAYearInAnID3v22TagAlone(t *testing.T) {
	flac := vorbisCommentFormats[0].extract
	free := func(name, value string) []byte { return ilstFreeform("com.apple.iTunes", name, value) }
	mp4 := func(items ...[]byte) Track {
		return *extractBytesAsM4A(t, buildMP4WithILST(true, append(items, ilstText("\xa9nam", "Song"))...))
	}
	for _, tc := range []struct {
		name string
		tr   Track
		year *int
	}{
		{"ID3v2.3 user texts", extractID3Frames(t, 3, txxxFrame(3, 0, "TYE", "1999"), txxxFrame(3, 0, "TOR", "1968"), textFrameBytes(3, "TIT2", "Song")), nil},
		{"Vorbis comments", flac(t, "TYE=1999", "TOR=1968", "TITLE=Song"), nil},
		{"MP4 freeforms", mp4(free("TYE", "1999"), free("TOR", "1968")), nil},
		{"a Vorbis date with no year in it", flac(t, "DATE=unknown", "TYE=1999", "TITLE=Song"), yearPtr(0)},
		{"an MP4 date with no year in it", mp4(ilstText("\xa9day", "unknown"), free("TYE", "1999")), yearPtr(0)},
	} {
		t.Run(tc.name, func(t *testing.T) { requireYears(t, tc.tr, tc.year, nil) })
	}
}

// TestScanner_V34_AnID3v22YearJoinsTheDelta_AnUnchangedRowOnlyStamps is the
// upgrade, end to end. Rows are seeded at the literal version 33, their files'
// size and mtime unchanged, as a v33 bridge stored them: a file with TYE alone
// and one with TOR alone hold no year, and one whose album filled its year in
// holds that year and the year pass's record that its tag gave none. One scan
// re-reads each row once and leaves it as a fresh index holds it. The first two
// are in the full manifest and the delta with their years, their enrichment
// re-queued. The third already shows its TYE, so the record alone goes, which
// no client reads: like the ID3v2.3 files, read alike, it is only stamped. The
// scan after that moves nothing. With ExtractorVersion left at 33 no row is
// re-read.
func TestScanner_V34_AnID3v22YearJoinsTheDelta_AnUnchangedRowOnlyStamps(t *testing.T) {
	const filled = "Band/Filled/Old.mp3"
	rows := []struct {
		rel     string
		version byte
		frames  [][2]string
		years   [2]string // the year and the original year a client then reads
		changed bool      // in the delta, its enrichment re-queued
	}{
		{"Band/Release/Song.mp3", 2, [][2]string{{"TAL", "Release"}, {"TYE", "1999"}}, [2]string{"1999", "nil"}, true},
		{"Band/Original/Song.mp3", 2, [][2]string{{"TAL", "Original"}, {"TOR", "1968"}}, [2]string{"nil", "1968"}, true},
		{filled, 2, [][2]string{{"TAL", "Filled"}, {"TYE", "1999"}}, [2]string{"1999", "nil"}, false},
		{"Band/Filled/New.mp3", 3, [][2]string{{"TALB", "Filled"}, {"TYER", "1999"}}, [2]string{"1999", "nil"}, false},
		{"Band/Plain/Song.mp3", 3, [][2]string{{"TALB", "Plain"}, {"TYER", "1999"}, {"TORY", "1968"}}, [2]string{"1999", "1968"}, false},
	}
	root := t.TempDir()
	wantFull, wantDelta := map[string][2]string{}, map[string][2]string{}
	for _, r := range rows {
		writeLibraryFile(t, root, r.rel, append(id3v2NumberTag(r.version, r.frames...), mp3Audio()...))
		wantFull[r.rel] = r.years
		if r.changed {
			wantDelta[r.rel] = r.years
		}
	}
	store, sc := newScanFixture(t, root)
	scanOnce(t, sc, "index")
	fresh := map[string]storedRow{}
	for _, r := range rows {
		fresh[r.rel], _ = storedRowAt(t, store, r.rel)
	}

	for _, q := range []string{
		`UPDATE tracks SET extractor_version = 33, enriched_at = 1`,
		`UPDATE tracks SET tags_json = json_remove(tags_json, '$.year') WHERE path = 'Band/Release/Song.mp3'`,
		`UPDATE tracks SET tags_json = json_remove(tags_json, '$.originalYear') WHERE path = 'Band/Original/Song.mp3'`,
	} {
		if _, err := store.db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	seedRecords(t, store, []string{filled}, `{}`)
	served := func(since time.Time) map[string][2]string {
		t.Helper()
		m, err := BuildManifest(context.Background(), store, []string{root}, since, formatgate.All())
		if err != nil {
			t.Fatal(err)
		}
		if len(m.Deleted) != 0 || m.DeltaIncomplete {
			t.Errorf("the manifest since %v deletes %v (incomplete %v), want nothing", since, m.Deleted, m.DeltaIncomplete)
		}
		out := map[string][2]string{}
		for i := range m.Tracks {
			tr := &m.Tracks[i]
			out[tr.Path] = [2]string{intPtrString(tr.Year), intPtrString(tr.OriginalYear)}
		}
		return out
	}
	since := syncedThrough(t, store)

	scanOnce(t, sc, "v34")

	if got := served(time.Time{}); !maps.Equal(got, wantFull) {
		t.Errorf("the full manifest says %v, want %v", got, wantFull)
	}
	if got := served(since); !maps.Equal(got, wantDelta) {
		t.Errorf("the delta says %v, want exactly %v", got, wantDelta)
	}
	requireNoTaggedYear(t, store, filled)
	for _, r := range rows {
		got, _ := storedRowAt(t, store, r.rel)
		want, enriched := fresh[r.rel], int64(1)
		if r.changed {
			want.indexedAt, enriched = got.indexedAt, 0
		}
		if got != want || got.extractorVersion != ExtractorVersion {
			t.Errorf("%s: the row is %+v, want %+v, as a fresh index holds it", r.rel, got, want)
		}
		if at := enrichedAtOf(t, store, r.rel); at != enriched {
			t.Errorf("%s: enriched_at = %d, want %d", r.rel, at, enriched)
		}
	}

	settled := syncedThrough(t, store)
	scanOnce(t, sc, "after")
	if got := served(settled); len(got) != 0 {
		t.Errorf("the scan after the upgrade put %v in the delta, want nothing", got)
	}
}
