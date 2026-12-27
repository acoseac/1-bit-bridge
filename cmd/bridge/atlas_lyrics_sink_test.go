package main

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/atlasharvest"
	"github.com/acoseac/1-bit-bridge/internal/lyrics"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// The sweep reaches the store through lyricsSinkAdapter, which hands it the ids
// as strings in a row. The store writes nothing under ids the track does not
// carry (B1796), so two of them in each other's place would compile, and the
// tier would find words and store none, with nothing said.
func TestTheLyricsAdapterHandsEachIDOverInItsPlace(t *testing.T) {
	const now, later = 10, 11
	ctx := t.Context()
	store, err := manifest.OpenStore(filepath.Join(t.TempDir(), "bridge.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	disc, number, seconds := 2, 3, 100.0
	byRelease := atlasharvest.LyricsCandidate{Path: "a/release.flac", AlbumMBID: "album-1",
		Title: "Song", DiscNumber: disc, TrackNumber: number, DurationMS: 100_000}
	byRecording := byRelease
	byRecording.Path, byRecording.AlbumMBID, byRecording.TrackMBID = "b/recording.flac", "album-2", "rec-2"
	for _, c := range []atlasharvest.LyricsCandidate{byRelease, byRecording} {
		if err := store.UpsertTrack(ctx, &manifest.Track{
			Path: c.Path, Size: 1, ModTime: time.Unix(0, 0).UTC(), Title: c.Title,
			DiscNumber: &disc, TrackNumber: &number, Duration: &seconds,
			MusicBrainzAlbumID: c.AlbumMBID, MusicBrainzTrackID: c.TrackMBID,
		}); err != nil {
			t.Fatal(err)
		}
	}

	sink := lyricsSinkAdapter{store: store}
	requireOffered := func(at int64, want ...atlasharvest.LyricsCandidate) {
		t.Helper()
		got, err := sink.AtlasLyricsCandidates(ctx, at, 5)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("offered at %d\n got %+v\nwant %+v", at, got, want)
		}
	}
	requireOffered(now, byRelease, byRecording)

	// An answer to come back for, about the recording the release led to.
	if removed, err := sink.MarkAtlasLyricsAttempt(ctx, byRelease.Path, byRelease.AlbumMBID, byRelease.TrackMBID,
		"rec-1", manifest.AtlasLyricsPending, later); err != nil || removed {
		t.Fatalf("the first attempt: removed %v, error %v", removed, err)
	}
	requireOffered(now, byRecording)
	byRelease.CachedMBID, byRelease.Attempts = "rec-1", 1
	requireOffered(later, byRelease, byRecording)

	// Then the words, for each of the two.
	words := lyrics.Doc{Format: lyrics.FormatLRC, Synced: true, Body: "[00:01.00] words"}
	for _, c := range []struct {
		atlasharvest.LyricsCandidate
		recording string
	}{{byRelease, "rec-1"}, {byRecording, "rec-2"}} {
		if took, err := sink.UpsertAtlasLyrics(ctx, c.Path, c.AlbumMBID, c.TrackMBID, c.recording,
			words, lyrics.SourceAtlasLRC); err != nil || !took {
			t.Fatalf("the words of %s: taken %v, error %v", c.recording, took, err)
		}
	}
	requireOffered(later)
}
