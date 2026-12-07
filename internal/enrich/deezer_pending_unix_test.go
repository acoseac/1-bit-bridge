//go:build unix

package enrich

import (
	"os"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/fsutil/fsutiltest"
)

// TestPortraitCanonicalFIFO: a named pipe at the canonical portrait's path is this host's cache failing, never a portrait (backlog B761).
func TestPortraitCanonicalFIFO(t *testing.T) {
	r := newPortraitRig(t)
	r.artists["name a"] = [2]string{rigArtist, "Name A"}
	r.track("A/1.flac", "name a", "Album")
	r.turn()
	fifo, key := ArtistImagePathByName(r.art, "Name A"), artistNameKey("Name A")
	if fsutiltest.MakeFIFO(t, fifo); os.Link(fifo, fifo+".link") != nil {
		t.Skip("this filesystem cannot hard-link a named pipe")
	}
	for range 4 {
		_, _ = r.store.RecordPortraitFailure(t.Context(), rigArtist, key, r.clock().AddDate(0, 0, -1), false)
	}
	r.deezerOn.Store(true)
	done := make(chan struct{})
	go func() { defer close(done); r.turn() }()
	fsutiltest.AwaitPastFIFOs(t, "the lookup at a named pipe", enricherWaitBound, done, fifo)
	mbid, names := r.claim("A/1.flac")
	if a, err := r.store.PortraitAttemptOf(t.Context(), rigArtist, key); mbid != rigArtist || len(names) != 1 || names[0] != "Name A" ||
		r.portrait(rigArtist) || err != nil || a.Failures != 5 || a.NextAt.Sub(r.clock()).Minutes() != 16 || a.Terminal || r.deezer.count() != 0 {
		t.Errorf("waits by %q for %q, MBID entry %v, %+v (%v), %d request(s); want Name A, no entry, five failures due in 16m, none", names, mbid, r.portrait(rigArtist), a, err, r.deezer.count())
	}
}
