package manifest

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

const finishedArtistID = "11111111-1111-4111-8111-111111111111"

// finishedRow is a finished row at path whose artist id is finishedArtistID, with
// the hidden year record of a row the year pass moved. It returns the version the
// row then has.
func finishedRow(t *testing.T, s *Store, path string) int64 {
	t.Helper()
	ctx := context.Background()
	year := 1960
	if err := s.UpsertTrackBatch(ctx, []*Track{{Path: path, Size: 1, ModTime: time.Unix(1_700_000_000, 0),
		Title: "Aria", Artist: "Obscure Soprano", AlbumArtist: "Karajan", Album: "Arias", Year: &year}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE tracks SET tags_json = json_set(tags_json, '$.taggedYear', json('{"year":1950}')) WHERE path = ?`, path); err != nil {
		t.Fatal(err)
	}
	tr, err := s.GetTrack(ctx, path)
	if err != nil || tr == nil {
		t.Fatalf("GetTrack(%s) = %v, %v", path, tr, err)
	}
	tr.ArtistMBID = finishedArtistID
	if err := s.MarkEnriched(ctx, tr); err != nil {
		t.Fatal(err)
	}
	version, finished, _ := rowState(t, s, path)
	if !finished {
		t.Fatalf("%s is not finished after its stamp", path)
	}
	return version
}

// rowState is the version of the row at path, whether it is finished, and what
// it stores.
func rowState(t *testing.T, s *Store, path string) (version int64, finished bool, tags string) {
	t.Helper()
	if err := s.db.QueryRow(`SELECT indexed_at, enriched_at != 0, tags_json FROM tracks WHERE path = ?`, path).Scan(&version, &finished, &tags); err != nil {
		t.Fatal(err)
	}
	return version, finished, tags
}

// TestAFinishedTrackIsReadAtItsVersionAlone: FinishedTrack gives a finished row
// as GetTrack does, with its version, and nothing, without an error, for one that
// has another version, was queued again or is gone (backlog B1911b).
func TestAFinishedTrackIsReadAtItsVersionAlone(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	const path = "K/Arias/1.flac"
	none := func(what, path string, version int64) {
		t.Helper()
		if tr, err := s.FinishedTrack(ctx, path, version); tr != nil || err != nil {
			t.Errorf("%s: FinishedTrack = %v, %v, want nothing and no error", what, tr, err)
		}
	}
	version := finishedRow(t, s, path)
	want, err := s.GetTrack(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.FinishedTrack(ctx, path, version)
	if err != nil || got == nil {
		t.Fatalf("FinishedTrack = %v, %v, want the row", got, err)
	}
	if a, b := mustJSON(t, got), mustJSON(t, want); a != b {
		t.Errorf("FinishedTrack gives\n%s\nGetTrack\n%s", a, b)
	}
	if !got.hasRowVersion || got.rowVersion != want.rowVersion || !sameYearRecord(got.taggedYear, want.taggedYear) || got.taggedYear == nil {
		t.Errorf("version %d (%t) and year record %v, want GetTrack's %d and %v",
			got.rowVersion, got.hasRowVersion, got.taggedYear, want.rowVersion, want.taggedYear)
	}

	none("an older version", path, version-1)
	none("a path with no row", "K/Arias/2.flac", version)
	if n, err := s.ResetEnrichedByArtistMBIDs(ctx, []string{finishedArtistID}); n != 1 || err != nil {
		t.Fatalf("queued %d rows again (%v), want 1", n, err)
	}
	if again, finished, _ := rowState(t, s, path); again != version || finished {
		t.Fatalf("queued again, the row is at version %d and finished %t, want the version it had, %d, and unfinished", again, finished, version)
	}
	none("a row queued again at the version it had", path, version)
}

// mustJSON is v as encoding/json writes it.
func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestAFinishedReadDoesNotStampARowQueuedAgain: each function that queues a row
// again leaves its indexed_at, so the version a stamp compares cannot tell. A
// Track FinishedTrack gave is refused all the same, and the row waits for its
// ordinary lookup; one read as unfinished is stamped as ever (backlog B1911b).
func TestAFinishedReadDoesNotStampARowQueuedAgain(t *testing.T) {
	const path = "K/Arias/1.flac"
	for _, tc := range []struct {
		name  string
		queue func(ctx context.Context, s *Store) (int64, error)
	}{
		{"ResetEnrichedMisses", func(ctx context.Context, s *Store) (int64, error) { return s.ResetEnrichedMisses(ctx) }},
		{"ResetEnrichedMissesUnderPrefix", func(ctx context.Context, s *Store) (int64, error) {
			return s.ResetEnrichedMissesUnderPrefix(ctx, "K/Arias")
		}},
		{"ResetEnrichedByArtistMBIDs", func(ctx context.Context, s *Store) (int64, error) {
			return s.ResetEnrichedByArtistMBIDs(ctx, []string{finishedArtistID})
		}},
		{"ResetEnrichedByPaths", func(ctx context.Context, s *Store) (int64, error) {
			return s.ResetEnrichedByPaths(ctx, []AcoustIDMatch{{Path: path, AcoustID: "9ff43b6a-4f16-427c-93c2-92307ca505e0"}})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s := openTestStore(t)
			version := finishedRow(t, s, path)
			_, _, before := rowState(t, s, path)
			tr, err := s.FinishedTrack(ctx, path, version)
			if err != nil || tr == nil {
				t.Fatalf("FinishedTrack = %v, %v, want the row", tr, err)
			}
			if n, err := tc.queue(ctx, s); n != 1 || err != nil {
				t.Fatalf("queued %d rows again (%v), want 1", n, err)
			}
			tr.ArtistMBID = ""
			if err := s.MarkEnriched(ctx, tr); !errors.Is(err, ErrTrackChanged) {
				t.Errorf("the stamp answered %v, want ErrTrackChanged", err)
			}
			if at, finished, tags := rowState(t, s, path); at != version || finished || tags != before {
				t.Errorf("the row is at %d (it was %d), finished %t, and holds\n%s\nwant it queued, with\n%s", at, version, finished, tags, before)
			}

			waiting, err := s.UnenrichedTracks(ctx, 10)
			if err != nil || len(waiting) != 1 {
				t.Fatalf("UnenrichedTracks = %v, %v, want the row", waiting, err)
			}
			if err := s.MarkEnriched(ctx, &waiting[0]); err != nil {
				t.Errorf("the ordinary stamp of the queued row: %v", err)
			}
		})
	}
}
