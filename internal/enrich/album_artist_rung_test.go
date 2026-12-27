package enrich

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// The id a track stores is its ARTIST's: the picture and the biography follow
// it, in the app and in the web player. So the album artist, the last rung of
// the artist ladder, may answer only for a tag that names nobody. Asked for a
// performer MusicBrainz does not know, it gave that performer the album
// artist's identity (backlog B1825).
//
// These tests assert the exact names searched, in order: an id alone cannot
// tell a name that was never asked for from one that found nothing.

const (
	rungAlbumArtistID = "11111111-1111-4111-8111-111111111111"
	rungPerformerID   = "22222222-2222-4222-8222-222222222222"
)

// knownArtists is a MusicBrainz that knows some artists, each under its exact
// name, and nothing else. It keeps every artist name it is searched for.
type knownArtists struct {
	ids map[string]string

	mu       sync.Mutex
	searched []string
}

func (k *knownArtists) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.Contains(r.URL.Path, "/artist/") {
		_, _ = w.Write([]byte(`{"releases":[]}`))
		return
	}
	name := searchedArtistName(r)
	k.mu.Lock()
	k.searched = append(k.searched, name)
	k.mu.Unlock()
	if id, ok := k.ids[name]; ok {
		_, _ = fmt.Fprintf(w, `{"artists":[{"id":%q,"name":%q,"score":100}]}`, id, name)
		return
	}
	_, _ = w.Write([]byte(`{"artists":[]}`))
}

// searchedArtistName reads the name back out of an artist search: SearchArtist
// sends artist:"…" with the characters Lucene treats as special escaped.
func searchedArtistName(r *http.Request) string {
	q := strings.TrimSuffix(strings.TrimPrefix(r.URL.Query().Get("query"), `artist:"`), `"`)
	var name []byte
	for i := 0; i < len(q); i++ {
		if q[i] == '\\' && i+1 < len(q) {
			i++
		}
		name = append(name, q[i])
	}
	return string(name)
}

// enrichTracks stores the tracks, runs one batch over them against a
// MusicBrainz that knows the given artists, and returns the artist id each row
// holds afterwards, in the tracks' order, with the names searched.
func enrichTracks(t *testing.T, known map[string]string, tracks ...manifest.Track) (ids, searched []string) {
	t.Helper()
	ctx := context.Background()
	mb := &knownArtists{ids: known}
	e, store := newOfflineEnricher(t, mb.ServeHTTP)
	tuneForTest(e)
	paths := make([]string, len(tracks))
	for i, tr := range tracks {
		paths[i] = fmt.Sprintf("Album %02d/01.flac", i+1)
		tr.Path, tr.Size, tr.ModTime = paths[i], 1, time.Unix(1, 0)
		if err := store.UpsertTrack(ctx, &tr); err != nil {
			t.Fatalf("UpsertTrack(%s): %v", tr.Path, err)
		}
	}
	e.turn(ctx)
	// A row the batch never reached holds no id either.
	left, err := store.UnenrichedTracks(ctx, len(tracks))
	if err != nil {
		t.Fatalf("UnenrichedTracks: %v", err)
	}
	if len(left) != 0 {
		t.Fatalf("%d of %d tracks were not enriched", len(left), len(tracks))
	}
	for _, p := range paths {
		got, err := store.GetTrack(ctx, p)
		if err != nil {
			t.Fatalf("GetTrack(%s): %v", p, err)
		}
		ids = append(ids, got.ArtistMBID)
	}
	mb.mu.Lock()
	defer mb.mu.Unlock()
	return ids, slices.Clone(mb.searched)
}

// TestAPerformerThatMissesNeverTakesTheAlbumArtistsID: MusicBrainz knows every
// album artist here and none of the performers. A miss stays a miss.
func TestAPerformerThatMissesNeverTakesTheAlbumArtistsID(t *testing.T) {
	for _, tc := range []struct {
		name, artist, albumArtist string
		searched                  []string
	}{
		{
			"one performer",
			"Obscure Soprano", "Herbert von Karajan",
			[]string{"Obscure Soprano"},
		},
		{
			// The id is stored for the first credit, whoever else the tag names.
			"the album artist is a later credit of the tag",
			"Solisti; Ennio Morricone", "Ennio Morricone",
			[]string{"Solisti; Ennio Morricone", "Solisti"},
		},
		{
			"a band whose name is a number",
			"311", "Abdullah Ibrahim",
			[]string{"311"},
		},
		{
			"a band whose name is symbols",
			"!!!", "Abdullah Ibrahim",
			[]string{"!!!"},
		},
		{
			"a band whose name begins like a placeholder",
			"Unknown Mortal Orchestra", "Abdullah Ibrahim",
			[]string{"Unknown Mortal Orchestra"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ids, searched := enrichTracks(t,
				map[string]string{tc.albumArtist: rungAlbumArtistID},
				manifest.Track{Artist: tc.artist, AlbumArtist: tc.albumArtist, Album: "Some Album"})
			if !slices.Equal(searched, tc.searched) {
				t.Errorf("searched %q, want %q", searched, tc.searched)
			}
			if ids[0] != "" {
				t.Errorf("%q has the id %s, which is %q's", tc.artist, ids[0], tc.albumArtist)
			}
		})
	}
}

// TestATagThatNamesNobodyAsksTheAlbumArtist is what the last rung is for: the
// album artist is the only name such a row holds. A placeholder that could be
// a real entry's name is asked for first, a folder label never.
func TestATagThatNamesNobodyAsksTheAlbumArtist(t *testing.T) {
	const albumArtist = "Abdullah Ibrahim"
	for _, tc := range []struct {
		artist   string
		searched []string
	}{
		{"Unknown", []string{"Unknown", albumArtist}},
		{"Various Artists", []string{"Various Artists", albumArtist}},
		{"N/A", []string{"N/A", albumArtist}},
		{"CD 01", []string{albumArtist}},
		{"[Unknown Artist]", []string{albumArtist}},
	} {
		t.Run(tc.artist, func(t *testing.T) {
			ids, searched := enrichTracks(t,
				map[string]string{albumArtist: rungAlbumArtistID},
				manifest.Track{Artist: tc.artist, AlbumArtist: albumArtist, Album: "Some Album"})
			if !slices.Equal(searched, tc.searched) {
				t.Errorf("searched %q, want %q", searched, tc.searched)
			}
			if ids[0] != rungAlbumArtistID {
				t.Errorf("the track has the id %q, want %s's, %s", ids[0], albumArtist, rungAlbumArtistID)
			}
		})
	}
}

// TestAPlaceholderAlbumArtistIsNeverAsked: MusicBrainz has an entry for each of
// these album artists, as it does for "Various Artists", and its id would say
// nothing about the track.
func TestAPlaceholderAlbumArtistIsNeverAsked(t *testing.T) {
	for _, tc := range []struct {
		artist, albumArtist string
		searched            []string
	}{
		{"Obscure Soprano", "Various Artists", []string{"Obscure Soprano"}},
		{"Unknown", "Various Artists", []string{"Unknown"}},
		{"Untitled", "VA", []string{"Untitled"}},
		{"CD 01", "Various Artists", nil},
		// Passed before the change too: no rung ever asks for this name.
		{"CD 01", "Unknown Artist", nil},
	} {
		t.Run(tc.artist+" by "+tc.albumArtist, func(t *testing.T) {
			ids, searched := enrichTracks(t,
				map[string]string{tc.albumArtist: rungAlbumArtistID},
				manifest.Track{Artist: tc.artist, AlbumArtist: tc.albumArtist, Album: "Some Album"})
			if !slices.Equal(searched, tc.searched) {
				t.Errorf("searched %q, want %q", searched, tc.searched)
			}
			if ids[0] != "" {
				t.Errorf("the track has %q's id, %s", tc.albumArtist, ids[0])
			}
		})
	}
}

// TestAPerformerIsSearchedOnceWhoeverTheAlbumArtistIs: the album artist is no
// part of what is asked for a performer, so it is no part of the cache key
// either. Only a match shows it, because a miss is never cached.
func TestAPerformerIsSearchedOnceWhoeverTheAlbumArtistIs(t *testing.T) {
	const performer = "Berliner Philharmoniker"
	ids, searched := enrichTracks(t,
		map[string]string{performer: rungPerformerID},
		manifest.Track{Artist: performer, AlbumArtist: "Beethoven", Album: "Symphony No. 5"},
		manifest.Track{Artist: performer, AlbumArtist: "Mahler", Album: "Symphony No. 5"})
	if want := []string{performer}; !slices.Equal(searched, want) {
		t.Errorf("searched %q, want %q", searched, want)
	}
	if want := []string{rungPerformerID, rungPerformerID}; !slices.Equal(ids, want) {
		t.Errorf("the tracks have the ids %q, want %q", ids, want)
	}
}

// TestTheArtistKeySplitsWhereTheLadderAsksTheAlbumArtist holds the ladder and
// its cache key to one rule over every pair of these tags: the album artist
// counts when the artist tag names nobody and the album artist names somebody.
// A key that splits elsewhere searches one performer once per album artist; one
// that does not split there gives a tag like "Unknown" the first album artist
// that answered.
func TestTheArtistKeySplitsWhereTheLadderAsksTheAlbumArtist(t *testing.T) {
	somebody := []string{"Obscure Soprano", "Solisti; Ennio Morricone", "Unknown Mortal Orchestra", "311", "!!!", "∆"}
	nobody := append([]string{"CD 01", "Disc 2", "Track 7", "(an unknown artist)"},
		slices.Sorted(maps.Keys(junkArtistTags))...)
	blank := []string{"", "  "}

	var ladders, keys []string // the pairs each is wrong about
	tags := slices.Concat(somebody, nobody, blank)
	for _, artist := range tags {
		for _, albumArtist := range tags {
			want := slices.Contains(nobody, artist) && slices.Contains(somebody, albumArtist)
			pair := fmt.Sprintf("%q by %q, want %v", artist, albumArtist, want)
			if asks := !slices.Equal(buildArtistLadder(artist, albumArtist), buildArtistLadder(artist, "")); asks != want {
				ladders = append(ladders, pair)
			}
			if splits := artistCacheKey(artist, albumArtist) != artistCacheKey(artist, ""); splits != want {
				keys = append(keys, pair)
			}
		}
	}
	if n := len(ladders); n > 0 {
		t.Errorf("whether the ladder asks the album artist is wrong for %d of %d pairs: %s",
			n, len(tags)*len(tags), strings.Join(ladders[:min(n, 5)], "; "))
	}
	if n := len(keys); n > 0 {
		t.Errorf("whether the cache key names the album artist is wrong for %d of %d pairs: %s",
			n, len(tags)*len(tags), strings.Join(keys[:min(n, 5)], "; "))
	}
}
