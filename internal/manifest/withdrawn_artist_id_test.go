package manifest

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// Track.ArtistMBIDWithdrawn, the artist id a row carried until the bridge found that it
// is another artist's (backlog B1911b): what keeps it on the row and what takes it off.

const withdrawnID = "abcdefab-2222-4222-8222-222222222222"

// withdrawnOf is the withdrawn id the row at path stores, and whether it has the key.
func withdrawnOf(t *testing.T, s *Store, path string) (id any, ok bool) {
	t.Helper()
	_, _, raw := rowState(t, s, path)
	var tags map[string]any
	if err := json.Unmarshal([]byte(raw), &tags); err != nil {
		t.Fatal(err)
	}
	id, ok = tags["artistMBIDWithdrawn"]
	return id, ok
}

// withdraw stamps the row at path as the enricher's pass does: with artistID as its
// artist's id, and with withdrawnID withdrawn.
func withdraw(t *testing.T, s *Store, path, artistID string) {
	t.Helper()
	tr := readTrack(t, s, path)
	tr.ArtistMBID, tr.ArtistMBIDWithdrawn = artistID, withdrawnID
	if err := s.MarkEnriched(context.Background(), tr); err != nil {
		t.Fatal(err)
	}
}

// TestAReadOfAnUnchangedFileKeepsTheWithdrawnID: a newer extractor reads each file again,
// and a file that did not change says nothing about the id. Its row stays what it was,
// byte for byte, at its version and finished; only the extractor's version moves on.
func TestAReadOfAnUnchangedFileKeepsTheWithdrawnID(t *testing.T) {
	const rel = "song.mp3"
	for _, artistID := range []string{"", finishedArtistID} {
		t.Run("with the artist id "+artistID, func(t *testing.T) {
			root := t.TempDir()
			store, sc := newScanFixture(t, root)
			writeMinimalMP3(t, filepath.Join(root, rel), map[string]string{
				"title": "Aria", "artist": "Obscure Soprano", "album": "Arias", "year": "1960"})
			scanOnce(t, sc, "the first scan")
			withdraw(t, store, rel, artistID)
			if id, ok := withdrawnOf(t, store, rel); !ok || id != withdrawnID {
				t.Fatalf("the row says that %v was withdrawn (%t) before the scan, want %s", id, ok, withdrawnID)
			}
			version, _, tags := rowState(t, store, rel)
			if _, err := store.db.Exec(`UPDATE tracks SET extractor_version = 0 WHERE path = ?`, rel); err != nil {
				t.Fatal(err)
			}

			scanOnce(t, sc, "a newer extractor's scan")

			if at, finished, now := rowState(t, store, rel); at != version || !finished || now != tags {
				t.Errorf("the row is at %d (it was at %d), finished %t, and holds\n%s\nwant it finished, with\n%s", at, version, finished, now, tags)
			}
			if st, err := store.GetTrackStat(context.Background(), rel); err != nil || st == nil || st.ExtractorVersion != ExtractorVersion {
				t.Errorf("the row's stat is %+v (%v), want the extractor's version %d", st, err, ExtractorVersion)
			}
		})
	}
}

// TestAFileReadAgainKeepsTheWithdrawnIDForItsPerformerAlone: a newer extractor reads a
// file again whose tag changed at the same size and time, and the row is written whole
// from what was read and what it held. The withdrawn id stays while the file names the
// same performer. It goes once the file names another, who may be the artist it is the
// id of.
func TestAFileReadAgainKeepsTheWithdrawnIDForItsPerformerAlone(t *testing.T) {
	const rel = "song.mp3"
	for _, tc := range []struct {
		name, title, artist string
		kept                bool
	}{
		{"with another title", "Duet", "Obscure Soprano", true},
		{"with another performer", "Aria", "Herbert Karajan", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			store, sc := newScanFixture(t, root)
			song := filepath.Join(root, rel)
			write := func(title, artist string) os.FileInfo {
				t.Helper()
				writeMinimalMP3(t, song, map[string]string{
					"title": title, "artist": artist, "album": "Arias", "year": "1960"})
				info, err := os.Stat(song)
				if err != nil {
					t.Fatal(err)
				}
				return info
			}
			was := write("Aria", "Obscure Soprano")
			scanOnce(t, sc, "the first scan")
			withdraw(t, store, rel, "")

			if now := write(tc.title, tc.artist); now.Size() != was.Size() {
				t.Fatalf("the file has %d bytes now and had %d: a scan replaces the row of such a file whole", now.Size(), was.Size())
			}
			if err := os.Chtimes(song, was.ModTime(), was.ModTime()); err != nil {
				t.Fatal(err)
			}
			if _, err := store.db.Exec(`UPDATE tracks SET extractor_version = 0 WHERE path = ?`, rel); err != nil {
				t.Fatal(err)
			}
			scanOnce(t, sc, "a newer extractor's scan")

			if tr := readTrack(t, store, rel); tr.Title != tc.title || tr.Artist != tc.artist {
				t.Fatalf("the row is %q by %q, want what the file says now, %q by %q", tr.Title, tr.Artist, tc.title, tc.artist)
			}
			if id, ok := withdrawnOf(t, store, rel); ok != tc.kept || ok && id != withdrawnID {
				t.Errorf("the row says that %v was withdrawn (%t), want %s kept: %t", id, ok, withdrawnID, tc.kept)
			}
		})
	}
}

// TestAnotherIDLeavesTheWithdrawnOne: an ordinary lookup that finds the performer's own id
// later says nothing about the id the row lost.
func TestAnotherIDLeavesTheWithdrawnOne(t *testing.T) {
	const path = "K/Arias/1.flac"
	s := openTestStore(t)
	finishedRow(t, s, path)
	withdraw(t, s, path, "")
	tr := readTrack(t, s, path)
	tr.ArtistMBID = finishedArtistID
	if err := s.MarkEnriched(context.Background(), tr); err != nil {
		t.Fatal(err)
	}
	if id, ok := withdrawnOf(t, s, path); !ok || id != withdrawnID {
		t.Errorf("the row says that %v was withdrawn (%t), want %s", id, ok, withdrawnID)
	}
}

// TestTheWithdrawnIDIsStoredAsUTF8, as a row's other text is.
func TestTheWithdrawnIDIsStoredAsUTF8(t *testing.T) {
	tr := &Track{ArtistMBIDWithdrawn: "id\xff"}
	coerceStoredUTF8(tr)
	if !utf8.ValidString(tr.ArtistMBIDWithdrawn) {
		t.Errorf("the withdrawn id %q is not UTF-8", tr.ArtistMBIDWithdrawn)
	}
}

// TestARowNeverHasAnIDAndSaysItWasWithdrawn: a stamp that gives the row the withdrawn id
// as its own, whatever its letter case, takes the other mention off.
func TestARowNeverHasAnIDAndSaysItWasWithdrawn(t *testing.T) {
	const path = "K/Arias/1.flac"
	for _, artistID := range []string{withdrawnID, strings.ToUpper(withdrawnID)} {
		t.Run(artistID, func(t *testing.T) {
			s := openTestStore(t)
			finishedRow(t, s, path)
			withdraw(t, s, path, artistID)
			if id, ok := withdrawnOf(t, s, path); ok {
				t.Errorf("the row has the artist id %s and says that %v was withdrawn", artistID, id)
			}
		})
	}
}
