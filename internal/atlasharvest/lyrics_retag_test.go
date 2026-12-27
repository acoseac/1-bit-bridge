package atlasharvest

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/lyrics"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// These tests run the sweep over the REAL store, for what a correction of the
// tags does to the words Atlas gave a track (backlog B1796). The fake sink
// offers whatever it was handed, so it cannot show which tracks come back once
// their recording has changed, nor what is left of their words.

const (
	retagPath   = "a/x.flac"
	firstWords  = "[00:01.00] the first words"
	secondWords = "the second words"
)

// storeSink is the store as cmd/bridge hands it to the sweep: the two writers
// are the store's own, and the candidates are converted.
type storeSink struct{ *manifest.Store }

func (s storeSink) AtlasLyricsCandidates(ctx context.Context, now int64, limit int) ([]LyricsCandidate, error) {
	rows, err := s.Store.AtlasLyricsCandidates(ctx, now, limit)
	if err != nil {
		return nil, err
	}
	out := make([]LyricsCandidate, 0, len(rows))
	for _, row := range rows {
		out = append(out, LyricsCandidate(row))
	}
	return out, nil
}

// sweepRig is a library in a real store beside an Atlas that answers as
// scripted, and the client that sweeps the one with the other.
type sweepRig struct {
	storeSink
	atlas  *atlasStub
	client *Client
	state  State
}

func newSweepRig(t *testing.T, recordings map[string][]recordingResponse) sweepRig {
	t.Helper()
	store, err := manifest.OpenStore(filepath.Join(t.TempDir(), "bridge.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	r := sweepRig{
		storeSink: storeSink{store},
		atlas:     &atlasStub{recordings: recordings, hits: map[string]int{}},
	}
	r.client, r.state = lyricsClient(t, r.atlas, r.storeSink)
	return r
}

// taggedTrack is the row of a file whose tags name this album and this
// recording, either of them empty for a tag the file does not carry.
func taggedTrack(path, album, recording string) *manifest.Track {
	number := 1
	return &manifest.Track{
		Path: path, Size: 1, ModTime: time.Unix(0, 0).UTC(),
		Title: "A Song", TrackNumber: &number,
		MusicBrainzAlbumID: album, MusicBrainzTrackID: recording,
	}
}

// tag indexes the one track of these tests as a scan does once its file is
// tagged so.
func (r sweepRig) tag(t *testing.T, album, recording string) {
	t.Helper()
	if err := r.UpsertTrack(context.Background(), taggedTrack(retagPath, album, recording)); err != nil {
		t.Fatal(err)
	}
}

// list makes every release Atlas knows hold one track, the one these tests
// use, as this recording.
func (r sweepRig) list(recording string) {
	r.atlas.mu.Lock()
	defer r.atlas.mu.Unlock()
	r.atlas.release = []ReleaseTrack{{
		MediumPosition: 1, Position: 1, Title: "A Song", RecordingMBID: recording,
	}}
}

func (r sweepRig) sweep(t *testing.T) {
	t.Helper()
	if err := r.client.tickLyrics(context.Background(), r.state); err != nil {
		t.Fatal(err)
	}
}

// wordsOf is the body of a track's lyrics document, empty when it has none.
func (r sweepRig) wordsOf(t *testing.T, path string) string {
	t.Helper()
	row, err := r.GetLyrics(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if row == nil {
		return ""
	}
	return row.Body
}

func (r sweepRig) requireWords(t *testing.T, when, want string) {
	t.Helper()
	if got := r.wordsOf(t, retagPath); got != want {
		t.Fatalf("%s: the track's words are %q, want %q", when, got, want)
	}
}

// requireAsks fails unless the recordings Atlas has been asked about so far,
// and how often each of them, are exactly want.
func (r sweepRig) requireAsks(t *testing.T, when string, want map[string]int) {
	t.Helper()
	r.atlas.mu.Lock()
	defer r.atlas.mu.Unlock()
	if !maps.Equal(r.atlas.hits, want) {
		t.Fatalf("%s: Atlas was asked about %v, want %v", when, r.atlas.hits, want)
	}
}

// correctedTrack is a track that got the words of rec-1 from a sweep and was
// then tagged rec-2, about which Atlas gives these answers in turn.
func correctedTrack(t *testing.T, answers []recordingResponse) sweepRig {
	t.Helper()
	r := newSweepRig(t, map[string][]recordingResponse{
		"rec-1": {{Status: "available", Synced: firstWords}},
		"rec-2": answers,
	})
	r.tag(t, "alb-1", "rec-1")
	r.sweep(t)
	r.requireWords(t, "before the correction", firstWords)
	r.requireAsks(t, "before the correction", map[string]int{"rec-1": 1})
	r.tag(t, "alb-1", "rec-2")
	return r
}

// TestACorrectedTrackEndsWithTheAnswerAboutItsOwnRecording: the sweep after a
// correction asks about the recording the tags name now, and about that one
// alone, and the track is left with that answer, which is often no words at
// all. The sweep after it has nothing left to ask.
func TestACorrectedTrackEndsWithTheAnswerAboutItsOwnRecording(t *testing.T) {
	words := recordingResponse{Status: "available", Plain: secondWords}
	warming := recordingResponse{Status: "pending"}
	for _, tc := range []struct {
		name    string
		answers []recordingResponse
		asks    int
		words   string
	}{
		{"it has words", []recordingResponse{words}, 1, secondWords},
		{"it has words once it is warm", []recordingResponse{warming, words}, 2, secondWords},
		{"it is still warming", []recordingResponse{warming}, 2, ""},
		{"it has none", []recordingResponse{{Status: "unavailable"}}, 1, ""},
		{"it is instrumental", []recordingResponse{{Status: "instrumental"}}, 1, ""},
		{"Atlas does not have it", nil, 1, ""},
		{"a status this build does not know", []recordingResponse{{Status: "queued", Plain: secondWords}}, 1, ""},
		{"an answer that brings no words", []recordingResponse{{Status: "available"}}, 1, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := correctedTrack(t, tc.answers)
			asked := map[string]int{"rec-1": 1, "rec-2": tc.asks}

			r.sweep(t)
			r.requireWords(t, "after the correction", tc.words)
			r.requireAsks(t, "after the correction", asked)

			r.sweep(t)
			r.requireWords(t, "a sweep later", tc.words)
			r.requireAsks(t, "a sweep later", asked)
		})
	}
}

// TestACorrectedTrackIsNeverAskedAboutByItsOldRecording: a track the first
// answer left without words came back after a correction, but with the
// recording its old tags had led to, and the answer about that one was filed
// under the new tags. An `instrumental` filed so was never asked about again.
func TestACorrectedTrackIsNeverAskedAboutByItsOldRecording(t *testing.T) {
	for _, tc := range []struct {
		name                            string
		album                           string
		recordingBefore, recordingAfter string
		releases                        []string
	}{
		{"its recording was corrected", "alb-1", "rec-1", "rec-2", nil},
		{"its release was corrected", "alb-2", "", "", []string{"alb-1", "alb-2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSweepRig(t, map[string][]recordingResponse{
				"rec-1": {{Status: "instrumental"}},
				"rec-2": {{Status: "available", Plain: secondWords}},
			})
			r.list("rec-1")
			r.tag(t, "alb-1", tc.recordingBefore)
			r.sweep(t)
			r.requireAsks(t, "before the correction", map[string]int{"rec-1": 1})

			r.list("rec-2")
			r.tag(t, tc.album, tc.recordingAfter)
			r.sweep(t)
			r.requireAsks(t, "after the correction", map[string]int{"rec-1": 1, "rec-2": 1})
			if !slices.Equal(r.atlas.releases, tc.releases) {
				t.Errorf("Atlas was asked for the releases %q, want %q", r.atlas.releases, tc.releases)
			}
			r.requireWords(t, "after the correction", secondWords)
		})
	}
}

// outage answers 503 to every request for one path while it lasts, and passes
// every other request on.
type outage struct {
	next    http.RoundTripper
	path    string
	over    bool
	refused int
}

func (o *outage) RoundTrip(req *http.Request) (*http.Response, error) {
	if o.over || !strings.HasSuffix(req.URL.Path, o.path) {
		return o.next.RoundTrip(req)
	}
	o.refused++
	return &http.Response{
		Status: "503 Service Unavailable", StatusCode: http.StatusServiceUnavailable,
		Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{}, Body: http.NoBody, Request: req,
	}, nil
}

// TestAFailedRequestLeavesTheWordsForTheNextSweep: a request that got no
// answer says nothing about the track, so it neither removes its words nor
// records an attempt, and the next sweep asks again.
func TestAFailedRequestLeavesTheWordsForTheNextSweep(t *testing.T) {
	r := correctedTrack(t, []recordingResponse{{Status: "available", Plain: secondWords}})
	down := &outage{next: r.client.HTTP.Transport, path: "/recording/rec-2"}
	behind := *r.client.HTTP
	behind.Transport = down
	r.client.HTTP = &behind

	r.sweep(t)
	if down.refused != 1 {
		t.Fatalf("the sweep asked about the corrected recording %d times, want once", down.refused)
	}
	r.requireWords(t, "after a request that failed", firstWords)

	down.over = true
	r.sweep(t)
	r.requireWords(t, "once Atlas answered", secondWords)
	r.requireAsks(t, "once Atlas answered", map[string]int{"rec-1": 1, "rec-2": 1})
}

// TestASweepStoppedBeforeItsSecondPassLeavesTheWords: the first pass only
// collects a recording that is still warming. Where a scan stops the sweep
// before the second one nothing has been written about the track, its words
// included, and the next sweep asks again.
func TestASweepStoppedBeforeItsSecondPassLeavesTheWords(t *testing.T) {
	r := correctedTrack(t, []recordingResponse{
		{Status: "pending"}, {Status: "available", Plain: secondWords},
	})
	scanning := true
	r.client.ScanInProgress = func() bool {
		r.atlas.mu.Lock()
		defer r.atlas.mu.Unlock()
		return scanning && r.atlas.hits["rec-2"] > 0
	}

	r.sweep(t)
	r.requireAsks(t, "after the stopped sweep", map[string]int{"rec-1": 1, "rec-2": 1})
	r.requireWords(t, "after the stopped sweep", firstWords)

	scanning = false
	r.sweep(t)
	r.requireAsks(t, "after the next sweep", map[string]int{"rec-1": 1, "rec-2": 2})
	r.requireWords(t, "after the next sweep", secondWords)
}

// wordCount says of how many tracks a sweep kept, replaced and removed the
// words they had before it.
type wordCount struct{ kept, replaced, removed int }

func libraryPath(i int) string { return fmt.Sprintf("a/%03d.flac", i) }

func (r sweepRig) count(t *testing.T, tracks int) wordCount {
	t.Helper()
	var n wordCount
	for i := range tracks {
		switch got := r.wordsOf(t, libraryPath(i)); got {
		case firstWords:
			n.kept++
		case secondWords:
			n.replaced++
		case "":
			n.removed++
		default:
			t.Fatalf("%s holds %q", libraryPath(i), got)
		}
	}
	return n
}

// correctedLibrary is a library of tracks that each hold the words of the
// recording their tags named, and whose tags were then all corrected: to
// another recording, or, where the tags name none, to another release.
func correctedLibrary(t *testing.T, tracks int, named bool, answers func(int) []recordingResponse) sweepRig {
	t.Helper()
	recordings := map[string][]recordingResponse{}
	before := make([]*manifest.Track, 0, tracks)
	after := make([]*manifest.Track, 0, tracks)
	for i := range tracks {
		if !named {
			before = append(before, taggedTrack(libraryPath(i), "alb-1", ""))
			after = append(after, taggedTrack(libraryPath(i), "alb-2", ""))
			continue
		}
		corrected := fmt.Sprintf("new-%03d", i)
		recordings[corrected] = answers(i)
		before = append(before, taggedTrack(libraryPath(i), "alb-1", fmt.Sprintf("old-%03d", i)))
		after = append(after, taggedTrack(libraryPath(i), "alb-1", corrected))
	}

	r := newSweepRig(t, recordings)
	ctx := context.Background()
	if err := r.UpsertTrackBatch(ctx, before); err != nil {
		t.Fatal(err)
	}
	words := lyrics.Doc{Format: lyrics.FormatLRC, Synced: true, Body: firstWords}
	for i, tr := range before {
		if _, err := r.UpsertAtlasLyrics(ctx, tr.Path, "alb-1", tr.MusicBrainzTrackID,
			fmt.Sprintf("old-%03d", i), words, lyrics.SourceAtlasLRC); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.UpsertTrackBatch(ctx, after); err != nil {
		t.Fatal(err)
	}
	return r
}

// TestASweepOfCorrectedTracksStopsAtItsBudget: a removal moves `indexed_at` as
// a new document does, so it is a delta to every paired device as well, and it
// counts against the same budget in both passes, whichever answer it comes
// from. What one sweep leaves the next one finishes.
func TestASweepOfCorrectedTracksStopsAtItsBudget(t *testing.T) {
	const beyond = 20
	const tracks = lyricsSweepBudget + beyond
	always := func(a ...recordingResponse) func(int) []recordingResponse {
		return func(int) []recordingResponse { return a }
	}
	for _, tc := range []struct {
		name    string
		named   bool
		answers func(int) []recordingResponse
		first   wordCount
		second  wordCount
	}{
		{"words and none in turn", true, func(i int) []recordingResponse {
			if i%2 == 0 {
				return []recordingResponse{{Status: "available", Plain: secondWords}}
			}
			return []recordingResponse{{Status: "unavailable"}}
		}, wordCount{beyond, lyricsSweepBudget / 2, lyricsSweepBudget / 2}, wordCount{0, tracks / 2, tracks / 2}},
		{"every recording still warming", true, always(recordingResponse{Status: "pending"}),
			wordCount{beyond, 0, lyricsSweepBudget}, wordCount{0, 0, tracks}},
		{"every status unknown", true, always(recordingResponse{Status: "queued"}),
			wordCount{beyond, 0, lyricsSweepBudget}, wordCount{0, 0, tracks}},
		{"every recording instrumental", true, always(recordingResponse{Status: "instrumental"}),
			wordCount{beyond, 0, lyricsSweepBudget}, wordCount{0, 0, tracks}},
		{"every answer without words", true, always(recordingResponse{Status: "available"}),
			wordCount{beyond, 0, lyricsSweepBudget}, wordCount{0, 0, tracks}},
		{"no recording Atlas has", true, always(),
			wordCount{beyond, 0, lyricsSweepBudget}, wordCount{0, 0, tracks}},
		{"a release that names no recording", false, nil,
			wordCount{beyond, 0, lyricsSweepBudget}, wordCount{0, 0, tracks}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := correctedLibrary(t, tracks, tc.named, tc.answers)
			r.sweep(t)
			if got := r.count(t, tracks); got != tc.first {
				t.Fatalf("one sweep left %+v, want %+v", got, tc.first)
			}
			r.sweep(t)
			if got := r.count(t, tracks); got != tc.second {
				t.Fatalf("two sweeps left %+v, want %+v", got, tc.second)
			}
		})
	}
}
