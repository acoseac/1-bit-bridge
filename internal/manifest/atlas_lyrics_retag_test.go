package manifest

import (
	"cmp"
	"context"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/lyrics"
)

// What the tests below move a track between (B1796): the recording its tags
// named when Atlas was asked, the one they name once corrected, and two
// releases.
const (
	retagPath = "a/x.flac"
	retagR1   = "eeeeeeee-1111-4111-8111-111111111111"
	retagR2   = "22222222-2222-4222-8222-222222222222"
	retagR3   = "33333333-3333-4333-8333-333333333333"
	retagA1   = "aaaaaaaa-1111-4111-8111-111111111111"
	retagA2   = "aaaaaaaa-2222-4222-8222-222222222222"

	// retagLater is a next attempt that is not due today, and is due once the
	// tests ask with every backoff run out (math.MaxInt64).
	retagLater = int64(math.MaxInt64) - 1
)

// atlasTrace is everything an answer of Atlas's may move for one track.
type atlasTrace struct {
	source, tag, body                    string
	docIndexedAt                         int64
	album, track, recording, status      string
	attempts, attemptedAt, nextAttemptAt int64
	extractorVersion, indexedAt          int64
}

func traceOf(t *testing.T, s *Store, path string) atlasTrace {
	t.Helper()
	var tr atlasTrace
	if err := s.db.QueryRow(`
		SELECT COALESCE(l.source, ''), COALESCE(l.tag, ''), COALESCE(l.body, ''), COALESCE(l.indexed_at, 0),
		       COALESCE(a.album_mbid, ''), COALESCE(a.recording_mbid_at_attempt, ''),
		       COALESCE(a.recording_mbid, ''), COALESCE(a.status, ''),
		       COALESCE(a.attempts, 0), COALESCE(a.attempted_at, 0), COALESCE(a.next_attempt_at, 0),
		       t.extractor_version, t.indexed_at
		  FROM tracks t
		  LEFT JOIN track_lyrics l ON l.source_path = t.path
		  LEFT JOIN atlas_lyrics_attempt a ON a.source_path = t.path
		 WHERE t.path = ?`, path).Scan(&tr.source, &tr.tag, &tr.body, &tr.docIndexedAt,
		&tr.album, &tr.track, &tr.recording, &tr.status,
		&tr.attempts, &tr.attemptedAt, &tr.nextAttemptAt,
		&tr.extractorVersion, &tr.indexedAt); err != nil {
		t.Fatalf("read the trace of %q: %v", path, err)
	}
	return tr
}

// asked is tr after an answer that left the document alone: the attempt alone
// has moved, to its first about these ids, at the frozen clock.
func (tr atlasTrace) asked(album, track, recording, status string, next int64) atlasTrace {
	tr.album, tr.track, tr.recording, tr.status = album, track, recording, status
	tr.attempts, tr.attemptedAt, tr.nextAttemptAt = 1, 1, next
	return tr
}

// atlasAnswer is one thing Atlas can say of a recording, as the sweep files
// it: a document, or a verdict without one.
type atlasAnswer struct {
	name   string
	source lyrics.Source
	body   string
	status string
}

var (
	timedAnswer        = atlasAnswer{"a timed document", lyrics.SourceAtlasLRC, "[00:01.00] the right words", AtlasLyricsAvailable}
	plainAnswer        = atlasAnswer{"a plain document", lyrics.SourceAtlas, "the right words", AtlasLyricsAvailable}
	unavailableAnswer  = atlasAnswer{name: AtlasLyricsUnavailable, status: AtlasLyricsUnavailable}
	instrumentalAnswer = atlasAnswer{name: AtlasLyricsInstrumental, status: AtlasLyricsInstrumental}
	pendingAnswer      = atlasAnswer{name: AtlasLyricsPending, status: AtlasLyricsPending}
	unresolvedAnswer   = atlasAnswer{name: AtlasLyricsUnresolved, status: AtlasLyricsUnresolved}

	everyAtlasAnswer = []atlasAnswer{timedAnswer, plainAnswer, unavailableAnswer,
		instrumentalAnswer, pendingAnswer, unresolvedAnswer}
)

func (a atlasAnswer) doc() lyrics.Doc {
	return atlasDoc(a.body, a.source == lyrics.SourceAtlasLRC)
}

// about is the recording the answer names: none, where none was found.
func (a atlasAnswer) about(recording string) string {
	if a.status == AtlasLyricsUnresolved {
		return ""
	}
	return recording
}

// next is when the answer lets the track be asked about again.
func (a atlasAnswer) next() int64 {
	if a.body != "" {
		return 0
	}
	return retagLater
}

// write files the answer about recording, for a track the sweep was offered
// with these ids, through the writer the sweep uses for it.
func (a atlasAnswer) write(s *Store, path, album, track, recording string) (bool, error) {
	if a.body != "" {
		return s.UpsertAtlasLyrics(context.Background(), path, album, track, recording, a.doc(), a.source)
	}
	return s.MarkAtlasLyricsAttempt(context.Background(), path, album, track, a.about(recording), a.status, a.next())
}

func (a atlasAnswer) mustWrite(t *testing.T, s *Store, path, album, track, recording string) bool {
	t.Helper()
	changed, err := a.write(s, path, album, track, recording)
	if err != nil {
		t.Fatalf("file %q: %v", a.name, err)
	}
	return changed
}

// seedAtlasWords leaves path as the sweep leaves a track it found words for:
// a document of recording, and the attempt that names it.
func seedAtlasWords(t *testing.T, s *Store, path, album, track, recording string, source lyrics.Source) {
	t.Helper()
	words := atlasAnswer{name: "the words of " + recording, source: source,
		body: "[00:01.00] the words of " + recording, status: AtlasLyricsAvailable}
	if !words.mustWrite(t, s, path, album, track, recording) {
		t.Fatalf("the words of %s were not stored", recording)
	}
}

// plantAtlasWords writes a network document and nothing beside it, which no
// writer of today's leaves.
func plantAtlasWords(t *testing.T, s *Store, path, recording string, source lyrics.Source) {
	t.Helper()
	doc := atlasDoc("[00:01.00] the words of "+recording, source == lyrics.SourceAtlasLRC)
	if _, err := s.db.Exec(`
		INSERT INTO track_lyrics(source_path, format, synced, body, language, source, sidecar_name, tag,
		                         source_mtime_ns, source_size, indexed_at)
		VALUES (?, ?, ?, ?, '', ?, '', ?, 0, 0, 1)`,
		path, doc.Format, boolToInt(doc.Synced), doc.Body, string(source), lyrics.Tag(doc)); err != nil {
		t.Fatalf("plant the words of %s: %v", recording, err)
	}
}

// plantAtlasAttempt writes an attempt as it stands, whoever may have left it.
func plantAtlasAttempt(t *testing.T, s *Store, path, album, track, recording, status string, next int64) {
	t.Helper()
	if _, err := s.db.Exec(`
		INSERT OR REPLACE INTO atlas_lyrics_attempt(source_path, album_mbid, recording_mbid_at_attempt,
			recording_mbid, status, attempts, attempted_at, next_attempt_at)
		VALUES (?, ?, ?, ?, ?, 1, 1, ?)`, path, album, track, recording, status, next); err != nil {
		t.Fatalf("plant an attempt for %q: %v", path, err)
	}
}

// offeredAt lists what the sweep is offered at now, by path.
func offeredAt(t *testing.T, s *Store, now int64) map[string]AtlasLyricsCandidate {
	t.Helper()
	cands, err := s.AtlasLyricsCandidates(context.Background(), now, 1000)
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[string]AtlasLyricsCandidate, len(cands))
	for _, c := range cands {
		out[c.Path] = c
	}
	return out
}

// offeredOnceDue lists what the sweep is offered once every backoff has run
// out, and holds the operator's count to it: the two are one set.
func offeredOnceDue(t *testing.T, s *Store) map[string]AtlasLyricsCandidate {
	t.Helper()
	due := offeredAt(t, s, math.MaxInt64)
	stats, err := s.AtlasLyricsStats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.Addressable != int64(len(due)) {
		t.Errorf("Addressable = %d, and %d tracks are offered once every backoff has run out: %v",
			stats.Addressable, len(due), due)
	}
	return due
}

// requireAskedAfresh asserts that path is offered now, with its ids and with
// nothing of an attempt about another recording.
func requireAskedAfresh(t *testing.T, s *Store, path, album, track string) {
	t.Helper()
	offeredOnceDue(t, s)
	cand, ok := offeredAt(t, s, time.Now().UnixNano())[path]
	if !ok {
		t.Errorf("%q is not offered, so the other recording's answer stands", path)
		return
	}
	if cand.AlbumMBID != album || cand.TrackMBID != track {
		t.Errorf("offered with the ids %q and %q, want %q and %q", cand.AlbumMBID, cand.TrackMBID, album, track)
	}
	if cand.CachedMBID != "" || cand.Attempts != 0 {
		t.Errorf("offered with the cached recording %q and %d attempts, both of another recording's",
			cand.CachedMBID, cand.Attempts)
	}
}

func requireNeverOffered(t *testing.T, s *Store, why string) {
	t.Helper()
	if due := offeredOnceDue(t, s); len(due) != 0 {
		t.Errorf("%s, and it is offered: %v", why, due)
	}
}

// freezeAtlasClock puts the store's clock before every stamp the library
// holds, so that one advance of the delta cursor is one step past the newest.
func freezeAtlasClock(s *Store) {
	s.now = func() time.Time { return time.Unix(0, 1) }
}

// openRetagged is a store whose one track has the timed words of retagR1,
// found under the first two ids, and whose tags have since been corrected to
// the last two. Its clock is frozen and its notes are empty.
func openRetagged(t *testing.T, album, track, toAlbum, toTrack string) (*Store, *syncNotes) {
	t.Helper()
	s, _, notes := openNotifyingStore(t)
	seedAtlasTrack(t, s, retagPath, album, track, "Song", 1, 1, 100)
	seedAtlasWords(t, s, retagPath, album, track, retagR1, lyrics.SourceAtlasLRC)
	requireNeverOffered(t, s, "the track has its own recording's words")
	seedAtlasTrack(t, s, retagPath, toAlbum, toTrack, "Song", 1, 1, 100)
	freezeAtlasClock(s)
	notes.lib = nil
	return s, notes
}

// requireNotes asserts how many library changes the store has announced.
func requireNotes(t *testing.T, notes *syncNotes, want int) {
	t.Helper()
	if len(notes.lib) != want {
		t.Errorf("%d library changes were announced, want %d", len(notes.lib), want)
	}
}

// The correction B1796 is about, whichever id carries it: the old recording's
// words go with every answer about the new one, and the delta cursor moves
// once for it. A document takes their place whatever its rank, since a
// document of another recording has none.
func TestACorrectedTrackLosesTheOtherRecordingsWords(t *testing.T) {
	for _, tag := range []struct{ name, album, track, toAlbum, toTrack string }{
		{"the recording id corrected", retagA1, retagR1, retagA1, retagR2},
		{"the album id corrected and no recording id", retagA1, "", retagA2, ""},
	} {
		for _, answer := range everyAtlasAnswer {
			// No sweep files `unresolved` under tags that name a recording. It
			// would not be about the track, which would be asked about again.
			notAbout := tag.toTrack != "" && answer.status == AtlasLyricsUnresolved
			t.Run(tag.name+"/"+answer.name, func(t *testing.T) {
				s, notes := openRetagged(t, tag.album, tag.track, tag.toAlbum, tag.toTrack)
				requireAskedAfresh(t, s, retagPath, tag.toAlbum, tag.toTrack)
				before := traceOf(t, s, retagPath)

				if !answer.mustWrite(t, s, retagPath, tag.toAlbum, tag.toTrack, retagR2) {
					t.Error("the store did not say that the document changed")
				}

				got := traceOf(t, s, retagPath)
				want := before.asked(tag.toAlbum, tag.toTrack, answer.about(retagR2), answer.status, answer.next())
				want.source, want.body, want.tag = string(answer.source), answer.body, ""
				if answer.body != "" {
					want.tag = lyrics.Tag(answer.doc())
				}
				want.docIndexedAt = got.docIndexedAt
				want.indexedAt = before.indexedAt + 1
				if answer.source != lyrics.SourceAtlasLRC {
					// No timed document took the place of the timed one, so
					// the file is read again for words of its own.
					want.extractorVersion = 0
				}
				if got != want {
					t.Errorf("after %q\n got %+v\nwant %+v", answer.name, got, want)
				}
				requireNotes(t, notes, 1)
				if again := atlasCandidatePaths(t, s); (len(again) != 0) != notAbout {
					t.Errorf("offered again at once: %v, want that to be %v", again, notAbout)
				}
				offeredOnceDue(t, s)
			})
		}
	}
}

// A tag that now names the recording the words were found for, or an album
// corrected beside a recording id that was right, asks nothing.
func TestAnIDThatAgreesWithTheWordsAsksNothing(t *testing.T) {
	for _, tag := range []struct{ name, album, track, toAlbum, toTrack string }{
		{"the recording id added", retagA1, "", retagA1, retagR1},
		{"the album id corrected beside a recording id", retagA1, retagR1, retagA2, retagR1},
		{"the tags written again as they were", retagA1, retagR1, retagA1, retagR1},
		{"the ids written in capitals", retagA1, retagR1, strings.ToUpper(retagA1), strings.ToUpper(retagR1)},
		{"the only id written in capitals", retagA1, "", strings.ToUpper(retagA1), ""},
	} {
		t.Run(tag.name, func(t *testing.T) {
			s, notes := openRetagged(t, tag.album, tag.track, tag.toAlbum, tag.toTrack)
			before := traceOf(t, s, retagPath)
			if before.source != string(lyrics.SourceAtlasLRC) {
				t.Fatalf("the scan left the document %q", before.source)
			}
			requireNeverOffered(t, s, "the words are of the recording the tags name")
			if got := traceOf(t, s, retagPath); got != before {
				t.Errorf("asking changed the track\n got %+v\nwant %+v", got, before)
			}
			requireNotes(t, notes, 0)
		})
	}
}

// A MusicBrainz id is the same id in either case, so a tagger that writes it
// in capitals has asked no new question: the attempts are counted on, and an
// answer about the recording leaves its words.
func TestAnIDInCapitalsIsTheSameID(t *testing.T) {
	album, recording := strings.ToUpper(retagA1), strings.ToUpper(retagR1)
	for _, tag := range []struct{ name, track, toTrack string }{
		{"the recording id", retagR1, recording},
		{"the album id alone", "", ""},
	} {
		t.Run(tag.name, func(t *testing.T) {
			s, _, _ := openNotifyingStore(t)
			seedAtlasTrack(t, s, retagPath, retagA1, tag.track, "Song", 1, 1, 100)
			pendingAnswer.mustWrite(t, s, retagPath, retagA1, tag.track, retagR1)
			seedAtlasTrack(t, s, retagPath, album, tag.toTrack, "Song", 1, 1, 100)
			pendingAnswer.mustWrite(t, s, retagPath, album, tag.toTrack, retagR1)
			if cand := offeredOnceDue(t, s)[retagPath]; cand.Attempts != 2 || cand.CachedMBID != retagR1 {
				t.Errorf("offered with %d attempts and the cached recording %q, want 2 and %q",
					cand.Attempts, cand.CachedMBID, retagR1)
			}
		})
	}
	t.Run("written while Atlas answers", func(t *testing.T) {
		s, _, _ := openNotifyingStore(t)
		seedAtlasTrack(t, s, retagPath, album, recording, "Song", 1, 1, 100)
		pendingAnswer.mustWrite(t, s, retagPath, retagA1, retagR1, retagR1)
		if cand := offeredOnceDue(t, s)[retagPath]; cand.Attempts != 1 {
			t.Errorf("offered with %d attempts, want 1: the answer was dropped", cand.Attempts)
		}
	})
	s, notes := openRetagged(t, retagA1, retagR1, album, recording)
	if unavailableAnswer.mustWrite(t, s, retagPath, album, recording, recording) {
		t.Error("the store said that the document changed")
	}
	if got := traceOf(t, s, retagPath); got.source != string(lyrics.SourceAtlasLRC) {
		t.Errorf("the words of the recording went: %+v", got)
	}
	requireNotes(t, notes, 0)
}

// Another release of the same recording: the words were right, so an answer
// that is no better leaves them, the cursor and the extractor version as they
// are. The attempt takes the new album id, or the track would be asked about
// at every sweep, and it says available, which is what the track has.
func TestAnotherReleaseOfTheSameRecordingKeepsItsWords(t *testing.T) {
	for _, answer := range []atlasAnswer{plainAnswer, unavailableAnswer, instrumentalAnswer, pendingAnswer} {
		t.Run(answer.name, func(t *testing.T) {
			s, notes := openRetagged(t, retagA1, "", retagA2, "")
			requireAskedAfresh(t, s, retagPath, retagA2, "")
			before := traceOf(t, s, retagPath)

			if answer.mustWrite(t, s, retagPath, retagA2, "", retagR1) {
				t.Error("the store said that the document changed")
			}

			want := before.asked(retagA2, "", retagR1, AtlasLyricsAvailable, 0)
			if got := traceOf(t, s, retagPath); got != want {
				t.Errorf("after %q\n got %+v\nwant %+v", answer.name, got, want)
			}
			requireNotes(t, notes, 0)
			requireNeverOffered(t, s, "the attempt names the recording the words are of")
		})
	}
}

// The corrected recording has the very words the old one had: nothing a
// client can see has changed, so the cursor stays, and the attempt says whose
// words they are now.
func TestTheSameWordsForTheCorrectedRecordingStaySilent(t *testing.T) {
	s, notes := openRetagged(t, retagA1, retagR1, retagA1, retagR2)
	before := traceOf(t, s, retagPath)
	same := atlasAnswer{name: "the same document", source: lyrics.SourceAtlasLRC,
		body: before.body, status: AtlasLyricsAvailable}

	same.mustWrite(t, s, retagPath, retagA1, retagR2, retagR2)

	want := before.asked(retagA1, retagR2, retagR2, AtlasLyricsAvailable, 0)
	if got := traceOf(t, s, retagPath); got != want {
		t.Errorf("after the same words\n got %+v\nwant %+v", got, want)
	}
	requireNotes(t, notes, 0)
	requireNeverOffered(t, s, "the words are of the recording the tags name")
}

// A changed file loses the ids the enricher looked up at the scan and gets
// them back from the enricher, so a track with neither id is asked about only
// once the enricher has been there. Until then nothing is offered, and an
// answer that arrives all the same writes nothing.
func TestATrackWithNoIDsIsAskedAboutOnlyOnceTheEnricherHasBeenThere(t *testing.T) {
	open := func(t *testing.T) (*Store, *syncNotes) {
		s, notes := openRetagged(t, retagA1, retagR1, "", "")
		var enrichedAt int64
		if err := s.db.QueryRow(`SELECT enriched_at FROM tracks WHERE path = ?`, retagPath).Scan(&enrichedAt); err != nil {
			t.Fatal(err)
		}
		if enrichedAt != 0 {
			t.Fatalf("fixture: the changed file is left with enriched_at %d", enrichedAt)
		}
		requireNeverOffered(t, s, "the enricher has not looked at the changed file yet")
		return s, notes
	}

	t.Run("an answer before the enricher", func(t *testing.T) {
		s, notes := open(t)
		before := traceOf(t, s, retagPath)
		for _, answer := range everyAtlasAnswer {
			if answer.mustWrite(t, s, retagPath, "", "", retagR2) {
				t.Errorf("%q: the store said that the document changed", answer.name)
			}
			if got := traceOf(t, s, retagPath); got != before {
				t.Fatalf("%q wrote\n got %+v\nwant %+v", answer.name, got, before)
			}
		}
		requireNotes(t, notes, 0)
	})

	t.Run("the enricher finds the ids again", func(t *testing.T) {
		s, _ := open(t)
		seedAtlasTrack(t, s, retagPath, retagA1, retagR1, "Song", 1, 1, 100)
		requireNeverOffered(t, s, "the ids are back")
	})

	t.Run("the enricher finds none", func(t *testing.T) {
		s, notes := open(t)
		if _, err := s.db.Exec(`UPDATE tracks SET enriched_at = 1 WHERE path = ?`, retagPath); err != nil {
			t.Fatal(err)
		}
		requireAskedAfresh(t, s, retagPath, "", "")
		before := traceOf(t, s, retagPath)
		if !unresolvedAnswer.mustWrite(t, s, retagPath, "", "", "") {
			t.Error("the store did not say that the document went")
		}
		want := before.asked("", "", "", AtlasLyricsUnresolved, retagLater)
		want.source, want.tag, want.body, want.docIndexedAt = "", "", "", 0
		want.extractorVersion, want.indexedAt = 0, before.indexedAt+1
		if got := traceOf(t, s, retagPath); got != want {
			t.Errorf("after the answer\n got %+v\nwant %+v", got, want)
		}
		requireNotes(t, notes, 1)
		requireNeverOffered(t, s, "a track with neither words nor an id is not Atlas's to answer")
	})
}

// A network document whose attempt names no recording, or that has no attempt
// at all, is nobody's: it is asked about at once, whatever the backoff says,
// and gives way to any document that names its recording.
func TestWordsNoAttemptVouchesForAreAskedAboutAgain(t *testing.T) {
	for _, tc := range []struct {
		name     string
		attempts int64
	}{
		{"an attempt that named no recording", 1},
		{"no attempt", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openTestStore(t)
			seedAtlasTrack(t, s, retagPath, retagA1, "", "Song", 1, 1, 100)
			plantAtlasWords(t, s, retagPath, retagR1, lyrics.SourceAtlasLRC)
			if tc.attempts > 0 {
				plantAtlasAttempt(t, s, retagPath, retagA1, "", "", AtlasLyricsUnresolved, retagLater)
			}
			offeredOnceDue(t, s)
			if cand, ok := offeredAt(t, s, time.Now().UnixNano())[retagPath]; !ok || cand.CachedMBID != "" {
				t.Fatalf("offered %v, with the cached recording %q", ok, cand.CachedMBID)
			}

			if !plainAnswer.mustWrite(t, s, retagPath, retagA1, "", retagR2) {
				t.Error("the plain document was refused by the rank of words nobody vouches for")
			}

			got := traceOf(t, s, retagPath)
			if got.source != string(lyrics.SourceAtlas) || got.body != plainAnswer.body {
				t.Errorf("the track has %q from %q", got.body, got.source)
			}
			if got.recording != retagR2 || got.status != AtlasLyricsAvailable || got.attempts != tc.attempts+1 {
				t.Errorf("the attempt names %q, %q, after %d attempts", got.recording, got.status, got.attempts)
			}
			requireNeverOffered(t, s, "the attempt names the recording the words are of")
		})
	}
}

// The sweep reads its candidates first and writes minutes later. An answer to
// a question the track no longer asks writes nothing at all: neither the
// words, nor an attempt that would vouch for them under the new ids.
func TestAnAnswerToAnotherQuestionWritesNothing(t *testing.T) {
	for _, change := range []struct{ name, album, track string }{
		{"the recording id changed", retagA1, retagR3},
		{"the album id changed", retagA2, retagR2},
		{"both ids gone", "", ""},
	} {
		for _, answer := range everyAtlasAnswer {
			t.Run(change.name+"/"+answer.name, func(t *testing.T) {
				s, _, notes := openNotifyingStore(t)
				seedAtlasTrack(t, s, retagPath, retagA1, retagR1, "Song", 1, 1, 100)
				// Plain words, which a timed document outranks: its ids must
				// refuse it here, not its rank.
				seedAtlasWords(t, s, retagPath, retagA1, retagR1, retagR1, lyrics.SourceAtlas)
				seedAtlasTrack(t, s, retagPath, retagA1, retagR2, "Song", 1, 1, 100)
				requireAskedAfresh(t, s, retagPath, retagA1, retagR2)
				seedAtlasTrack(t, s, retagPath, change.album, change.track, "Song", 1, 1, 100)
				notes.lib = nil
				before := traceOf(t, s, retagPath)

				if answer.mustWrite(t, s, retagPath, retagA1, retagR2, retagR2) {
					t.Error("the store said that the document changed")
				}
				if got := traceOf(t, s, retagPath); got != before {
					t.Errorf("an answer about other ids wrote\n got %+v\nwant %+v", got, before)
				}
				requireNotes(t, notes, 0)
			})
		}
	}
}

// …and neither does an answer about a track that has left the library since:
// it is no error of the sweep's either.
func TestAnAnswerAboutATrackThatIsGoneWritesNothing(t *testing.T) {
	s, notes := openRetagged(t, retagA1, retagR1, retagA1, retagR2)
	if err := s.DeleteTrack(context.Background(), retagPath); err != nil {
		t.Fatal(err)
	}
	notes.lib = nil
	for _, answer := range everyAtlasAnswer {
		changed, err := answer.write(s, retagPath, retagA1, retagR2, retagR2)
		if changed || err != nil {
			t.Errorf("%q: changed %v, %v", answer.name, changed, err)
		}
	}
	var rows int
	if err := s.db.QueryRow(`SELECT (SELECT COUNT(*) FROM track_lyrics) +
		(SELECT COUNT(*) FROM atlas_lyrics_attempt)`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Errorf("%d rows are left about a track that is gone", rows)
	}
	requireNotes(t, notes, 0)
}

// The verdict and what happens to the document are one transaction: an
// attempt that cannot be written takes the document, the extractor version and
// the cursor back with it, and nothing is announced. A document kept without
// its attempt would be one nobody vouches for.
func TestAVerdictThatFailsLeavesTheDocumentAsItWas(t *testing.T) {
	for _, answer := range []atlasAnswer{plainAnswer, unavailableAnswer} {
		t.Run(answer.name, func(t *testing.T) {
			s, notes := openRetagged(t, retagA1, retagR1, retagA1, retagR2)
			abortOn(t, s, "BEFORE UPDATE ON atlas_lyrics_attempt")
			before := traceOf(t, s, retagPath)

			changed, err := answer.write(s, retagPath, retagA1, retagR2, retagR2)
			if err == nil {
				t.Error("the attempt that could not be written was not reported")
			}
			if changed {
				t.Error("the store said that the document changed")
			}
			if got := traceOf(t, s, retagPath); got != before {
				t.Errorf("a failed verdict left\n got %+v\nwant %+v", got, before)
			}
			requireNotes(t, notes, 0)
		})
	}
}

// A virtual track of an SACD image has no file of its own to read again, so
// its extractor version stays where its container's gate expects it.
func TestAVirtualTrackLosesTheWordsAndKeepsItsExtractorVersion(t *testing.T) {
	path := SACDVirtualTrackPath("Album/Disc.iso", 1)
	s := openTestStore(t)
	seedAtlasTrack(t, s, path, retagA1, retagR1, "Song", 1, 1, 100)
	seedAtlasWords(t, s, path, retagA1, retagR1, retagR1, lyrics.SourceAtlasLRC)
	seedAtlasTrack(t, s, path, retagA1, retagR2, "Song", 1, 1, 100)
	before := extractorVersionOf(t, s, path)
	if before == 0 {
		t.Fatal("fixture: the virtual track has no extractor version to keep")
	}

	if !unavailableAnswer.mustWrite(t, s, path, retagA1, retagR2, retagR2) {
		t.Error("the store did not say that the document went")
	}
	if got := traceOf(t, s, path); got.source != "" {
		t.Errorf("the track still has the document %q", got.source)
	}
	if after := extractorVersionOf(t, s, path); after != before {
		t.Errorf("extractor_version went from %d to %d", before, after)
	}
}

// A document of the owner's own that took the place of the network one in the
// meantime is not Atlas's to remove, whatever Atlas says of the corrected
// recording, and it gives way to rank alone.
func TestNoAnswerRemovesTheOwnersOwnWords(t *testing.T) {
	for _, own := range []lyrics.Source{lyrics.SourceSidecarLRC, lyrics.SourceTextPlain} {
		for _, answer := range everyAtlasAnswer {
			if answer.body != "" && answer.source.Rank() < own.Rank() {
				continue // the ladder's, as it was: timed words over plain ones
			}
			t.Run(string(own)+"/"+answer.name, func(t *testing.T) {
				s, _, notes := openNotifyingStore(t)
				seedAtlasTrack(t, s, retagPath, retagA1, retagR1, "Song", 1, 1, 100)
				seedAtlasWords(t, s, retagPath, retagA1, retagR1, retagR1, lyrics.SourceAtlas)
				seedOwnWords(t, s, retagPath, retagA1, retagR2, own)
				requireNeverOffered(t, s, "the track has words of its own")
				freezeAtlasClock(s)
				notes.lib = nil
				before := traceOf(t, s, retagPath)

				if answer.mustWrite(t, s, retagPath, retagA1, retagR2, retagR2) {
					t.Error("the store said that the document changed")
				}
				want := before.asked(retagA1, retagR2, answer.about(retagR2), answer.status, answer.next())
				if got := traceOf(t, s, retagPath); got != want {
					t.Errorf("after %q\n got %+v\nwant %+v", answer.name, got, want)
				}
				requireNotes(t, notes, 0)
			})
		}
	}
}

// seedOwnWords scans path in with these ids and a document of its owner's.
func seedOwnWords(t *testing.T, s *Store, path, album, track string, source lyrics.Source) {
	t.Helper()
	doc := atlasDoc("[00:02.00] the owner's words", source == lyrics.SourceSidecarLRC)
	if err := s.UpsertTrack(context.Background(), &Track{
		Path: path, Size: 1, ModTime: time.Unix(0, 0).UTC(), Title: "Song",
		MusicBrainzAlbumID: album, MusicBrainzTrackID: track,
		lyrics: &extractedLyrics{Format: doc.Format, Synced: doc.Synced, Body: doc.Body,
			Source: string(source), Tag: lyrics.Tag(doc)},
	}); err != nil {
		t.Fatal(err)
	}
	if got := traceOf(t, s, path); got.source != string(source) {
		t.Fatalf("fixture: the owner's words did not take the row, %q has it", got.source)
	}
}

// The words a file holds itself, which the timed document outranked, come back
// with the scan after that document was removed, though the file has not
// changed since. The real scanner: what brings them back is its gate.
func TestTheFilesOwnWordsComeBackAtTheNextScan(t *testing.T) {
	const own = "the file's own words"
	root := t.TempDir()
	song := filepath.Join(root, "song.flac")
	write := func(recording string, more ...[2]string) {
		writeMinimalFLACPairs(t, song, 44100, 16, append([][2]string{
			{"TITLE", "Song"}, {"ARTIST", "A"}, {"MUSICBRAINZ_TRACKID", recording}}, more...))
	}
	write(retagR1)
	s, sc := newScanFixture(t, root)
	scanOnce(t, sc, "the first scan")
	mustIndexed(t, s, "song.flac")
	seedAtlasWords(t, s, "song.flac", "", retagR1, retagR1, lyrics.SourceAtlasLRC)

	write(retagR2, [2]string{"UNSYNCEDLYRICS", own})
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(song, later, later); err != nil {
		t.Fatal(err)
	}
	scanOnce(t, sc, "the scan of the corrected file")
	if got := traceOf(t, s, "song.flac"); got.source != string(lyrics.SourceAtlasLRC) {
		t.Fatalf("the scan of the corrected file left the document %q", got.source)
	}
	requireAskedAfresh(t, s, "song.flac", "", retagR2)
	if !unavailableAnswer.mustWrite(t, s, "song.flac", "", retagR2, retagR2) {
		t.Error("the store did not say that the document went")
	}

	scanOnce(t, sc, "the scan after the removal")
	got := traceOf(t, s, "song.flac")
	if got.source != string(lyrics.SourceTextPlain) || got.body != own {
		t.Errorf("the track has %q from %q, want the file's own words", got.body, got.source)
	}
	if got.extractorVersion != int64(ExtractorVersion) {
		t.Errorf("extractor_version = %d after the scan, want %d", got.extractorVersion, ExtractorVersion)
	}
}

// Every state the tier can meet, in one library: which tracks it is offered,
// and that the operator's count is that set.
func TestTheTierIsOfferedEveryTrackWhoseWordsAreNotItsRecordings(t *testing.T) {
	s := openTestStore(t)
	track := func(path, album, recording string) string {
		seedAtlasTrack(t, s, path, album, recording, "Song", 1, 1, 100)
		return path
	}
	exec := func(query string, args ...any) {
		if _, err := s.db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	timed := lyrics.SourceAtlasLRC

	// No document: an id to ask with, and no answer about it that still holds.
	track("none/never asked", retagA1, "")
	track("none/no ids", "", "")
	plantAtlasAttempt(t, s, track("none/backing off", retagA1, ""), retagA1, "", retagR1, AtlasLyricsUnavailable, retagLater)
	plantAtlasAttempt(t, s, track("none/instrumental", retagA1, ""), retagA1, "", retagR1, AtlasLyricsInstrumental, 0)
	plantAtlasAttempt(t, s, track("none/instrumental on another album", retagA2, ""), retagA1, "", retagR1, AtlasLyricsInstrumental, 0)
	plantAtlasAttempt(t, s, track("none/instrumental of another recording", retagA1, retagR2), retagA1, retagR1, retagR1, AtlasLyricsInstrumental, 0)
	// As the old query left it: asked with the corrected id, answered from the
	// recording it had cached, and filed as final.
	plantAtlasAttempt(t, s, track("none/filed under the correction", retagA1, retagR2), retagA1, retagR2, retagR1, AtlasLyricsInstrumental, 0)

	// A network document: offered unless its attempt is about the track and
	// names whose words they are.
	seedAtlasWords(t, s, track("words/of the album's track", retagA1, ""), retagA1, "", retagR1, timed)
	seedAtlasWords(t, s, track("words/of the tagged recording", retagA1, retagR1), retagA1, retagR1, retagR1, timed)
	seedAtlasWords(t, s, track("words/recording corrected", retagA1, retagR1), retagA1, retagR1, retagR1, timed)
	track("words/recording corrected", retagA1, retagR2)
	seedAtlasWords(t, s, track("words/album corrected", retagA1, ""), retagA1, "", retagR1, timed)
	track("words/album corrected", retagA2, "")
	seedAtlasWords(t, s, track("words/recording id added", retagA1, ""), retagA1, "", retagR1, timed)
	track("words/recording id added", retagA1, retagR1)
	seedAtlasWords(t, s, track("words/recording id removed", retagA1, retagR1), retagA1, retagR1, retagR1, timed)
	track("words/recording id removed", retagA1, "")
	plantAtlasWords(t, s, track("words/filed under the correction", retagA1, retagR2), retagR1, timed)
	plantAtlasAttempt(t, s, "words/filed under the correction", retagA1, retagR2, retagR1, AtlasLyricsAvailable, 0)
	plantAtlasWords(t, s, track("words/of no recording", retagA1, ""), retagR1, timed)
	plantAtlasAttempt(t, s, "words/of no recording", retagA1, "", "", AtlasLyricsUnresolved, retagLater)
	plantAtlasWords(t, s, track("words/no attempt", retagA1, ""), retagR1, lyrics.SourceAtlas)

	// Neither id: only once the enricher has looked.
	for _, path := range []string{"words/ids gone, not looked up", "words/ids gone, looked up"} {
		seedAtlasWords(t, s, track(path, retagA1, retagR1), retagA1, retagR1, retagR1, timed)
		track(path, "", "")
	}
	exec(`UPDATE tracks SET enriched_at = 1 WHERE path = 'words/ids gone, looked up'`)

	// Not the tier's: the owner's own words, a track of another server's, and
	// a duplicate no client is served.
	track("own/plain", retagA1, "")
	seedOwnWords(t, s, "own/plain", retagA1, "", lyrics.SourceTextPlain)
	for _, path := range []string{"off/routed", "off/suppressed"} {
		seedAtlasWords(t, s, track(path, retagA1, retagR1), retagA1, retagR1, retagR1, timed)
		track(path, retagA1, retagR2)
	}
	exec(`INSERT INTO upnp_track_routing(source_path, server_udn, object_id, res_url, last_seen_at)
		VALUES ('off/routed', 'udn', 'oid', 'http://x/1', 1)`)
	exec(`UPDATE tracks SET dupe_suppressed = 1 WHERE path = 'off/suppressed'`)

	now := []string{
		"none/filed under the correction",
		"none/instrumental of another recording",
		"none/instrumental on another album",
		"none/never asked",
		"words/album corrected",
		"words/filed under the correction",
		"words/ids gone, looked up",
		"words/no attempt",
		"words/of no recording",
		"words/recording corrected",
		"words/recording id removed",
	}
	requireOffered(t, "now", offeredAt(t, s, time.Now().UnixNano()), now...)
	due := offeredOnceDue(t, s)
	requireOffered(t, "once due", due, append(now, "none/backing off")...)

	// What an attempt about the track resolved is kept for the next request,
	// and nothing of an attempt about another recording is.
	for path, cand := range due {
		if path == "none/backing off" {
			if cand.CachedMBID != retagR1 || cand.Attempts != 1 {
				t.Errorf("%q lost its own attempt: %+v", path, cand)
			}
		} else if cand.CachedMBID != "" {
			t.Errorf("%q is offered with another recording cached: %+v", path, cand)
		}
	}
}

func requireOffered(t *testing.T, when string, offered map[string]AtlasLyricsCandidate, want ...string) {
	t.Helper()
	got := make([]string, 0, len(offered))
	for path := range offered {
		got = append(got, path)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("offered %s\n got %q\nwant %q", when, got, want)
	}
}

// The store tells one question from another as the candidate query does, so an
// answer is always counted as one more than the track was offered with. That
// count is what ends the short wait for a recording that never gets warm.
func TestAnAnswerIsCountedOnFromTheAttemptsOffered(t *testing.T) {
	const asked = 3
	for _, tc := range []struct {
		name             string
		album, track     string // what the attempts so far were made with, all about retagR1
		toAlbum, toTrack string // what the track carries now
		about            int    // how many of those are about it as it is now
	}{
		{"a tagged recording", retagA1, retagR1, retagA1, retagR1, asked},
		{"a tagged recording on another release", retagA1, retagR1, retagA2, retagR1, asked},
		{"another tagged recording", retagA1, retagR1, retagA1, retagR2, 0},
		{"a recording id taken away", retagA1, retagR1, retagA1, "", 0},
		{"a release", retagA1, "", retagA1, "", asked},
		{"another release", retagA1, "", retagA2, "", 0},
		{"the recording the release led to, now tagged", retagA1, "", retagA1, retagR1, asked},
		{"another recording than the release led to, now tagged", retagA1, "", retagA1, retagR2, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openTestStore(t)
			seedAtlasTrack(t, s, retagPath, tc.album, tc.track, "Song", 1, 1, 100)
			for range asked {
				pendingAnswer.mustWrite(t, s, retagPath, tc.album, tc.track, retagR1)
			}
			seedAtlasTrack(t, s, retagPath, tc.toAlbum, tc.toTrack, "Song", 1, 1, 100)

			cand, ok := offeredOnceDue(t, s)[retagPath]
			if !ok || cand.Attempts != tc.about {
				t.Errorf("offered: %v, with %d attempts, want %d", ok, cand.Attempts, tc.about)
			}
			// As the sweep resolves it, the last for a release that leads elsewhere.
			recording := cmp.Or(cand.CachedMBID, cand.TrackMBID, retagR2)
			pendingAnswer.mustWrite(t, s, retagPath, tc.toAlbum, tc.toTrack, recording)
			if n := attemptCount(t, s, retagPath); n != tc.about+1 {
				t.Errorf("the answer was counted as attempt %d, want %d", n, tc.about+1)
			}
		})
	}
}
