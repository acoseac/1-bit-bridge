package main

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/flactest"
)

// TestServesLoopbackRouteServesNothingOfItsDataDirectory: with the data
// directory inside the library root, serve's loopback route answers a track
// whose file is in the data directory, or a link to one, as a track it does
// not have, and serves the library beside it.
func TestServesLoopbackRouteServesNothingOfItsDataDirectory(t *testing.T) {
	root := t.TempDir()
	music := filepath.Join(root, "Music")
	dataDir := filepath.Join(music, "state")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	track := flactest.Stream(44100, 2, 16, 4096, 7)
	held := flactest.Stream(44100, 2, 16, 4096, 11)
	if err := os.WriteFile(filepath.Join(music, "a.flac"), track, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "library.flac"), held, 0o644); err != nil {
		t.Fatal(err)
	}
	seedTrack(t, dataDir, "a.flac", len(track))
	seedTrack(t, dataDir, "state/library.flac", len(held))
	refused := []string{"state/library.flac"}
	if runtime.GOOS != "windows" {
		if err := os.Symlink(filepath.Join(dataDir, "library.flac"), filepath.Join(music, "linked.flac")); err != nil {
			t.Fatal(err)
		}
		seedTrack(t, dataDir, "linked.flac", len(held))
		refused = append(refused, "linked.flac")
	}

	s := bootLoopbackServe(t, music, dataDir, "  mpd: on\n  loopbackPort: 0\n")
	if s.base == "" {
		t.Fatalf("no loopback route; stderr=%s", s.stderr.String())
	}
	if status, body, _ := loopbackFetch(t, s.base, "a.flac"); status != http.StatusOK || !bytes.Equal(body, track) {
		t.Fatalf("a library track: status %d, %d bytes", status, len(body))
	}
	for _, rel := range refused {
		status, body, code := loopbackFetch(t, s.base, rel)
		if status != http.StatusNotFound || code != "not_found" || bytes.Contains(body, held) {
			t.Errorf("%s: status %d, code %q, want 404 not_found", rel, status, code)
		}
	}
}
