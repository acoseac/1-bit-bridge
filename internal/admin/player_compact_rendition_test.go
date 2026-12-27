package admin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/urlquery"
)

// compactTrack is a DSD track: a browser plays its renditions alone.
const compactTrack = "Artist/One Bit/01.dsf"

// consoleWirings are the ways serve wires the console's byte routes: with
// direct media off, as a home bridge runs, under the hosted switch alone, and
// with direct media on.
var consoleWirings = []struct {
	name string
	wire func(p *playerDM)
}{
	{"direct media off", func(p *playerDM) { p.srv.deps.DirectMedia = nil }},
	{"the hosted switch alone", func(p *playerDM) { p.rewireHosted(true, nil); p.set(playerHostedHeld()) }},
	{"direct media on", func(p *playerDM) { p.set(nil) }},
}

// seedCompactTrack puts compactTrack on disk and in the store with a rendition
// for each id, no two of the same bytes, and returns those bytes by id.
func seedCompactTrack(t *testing.T, p *playerDM, ids ...string) map[string][]byte {
	t.Helper()
	write := func(file string, b []byte) {
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		writePlayerGoldenFile(t, file, b)
	}
	cfg, st, dsd := p.srv.deps.CfgHolder.Load(), p.srv.deps.Manifest, true
	source := playerGoldenBytes(4096, 7)
	write(filepath.Join(p.root, filepath.FromSlash(compactTrack)), source)
	if err := st.UpsertTrack(t.Context(), &manifest.Track{Path: compactTrack, Title: "One", Artist: "Artist", Album: "One Bit",
		Codec: "DSF", IsDSD: &dsd, Size: int64(len(source)), ModTime: playerGoldenModTime}); err != nil {
		t.Fatal(err)
	}
	bodies := map[string][]byte{}
	for i, id := range ids {
		bodies[id] = playerGoldenBytes(600+i, byte(3+2*i))
		sidecar := filepath.Join(cfg.Upscale.EffectiveVariantsDir(cfg.DataDir), "Artist", "One Bit", "01."+id+".flac")
		write(sidecar, bodies[id])
		if err := st.UpsertVariant(t.Context(), manifest.VariantRow{SourcePath: compactTrack, VariantID: id, SidecarPath: sidecar,
			Format: "flac", SampleRate: 44100, BitsPerSample: 16, SizeBytes: int64(len(bodies[id])),
			SourceMTimeNS: playerGoldenModTime.UnixNano(), SourceSize: int64(len(source))}); err != nil {
			t.Fatal(err)
		}
	}
	return bodies
}

// TestTheCompactCopyTheConsoleOffersPlays: a DSD track's row names its compact
// copy, alone and beside a pcm- one, and the address the page makes of that
// name answers with that copy's own bytes, whole and for a range, however serve
// wired the byte routes. With direct media off it was always 400 (B1845).
func TestTheCompactCopyTheConsoleOffersPlays(t *testing.T) {
	for _, wiring := range consoleWirings {
		for _, ids := range [][]string{{playerDMCompact}, {"pcm-v1-176400-24", playerDMCompact}} {
			t.Run(wiring.name+"/of "+strconv.Itoa(len(ids)), func(t *testing.T) {
				p := newPlayerDM(t, nil)
				bodies := seedCompactTrack(t, p, ids...)
				wiring.wire(p)
				cat, err := p.srv.libraryCatalog(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				albumID, _ := cat.AlbumIDForPath(compactTrack)
				var album struct {
					Tracks []playerTrackDTO `json:"tracks"`
				}
				page := p.get(http.MethodGet, "/api/player/albums/"+albumID, nil)
				if err := json.Unmarshal(page.Body.Bytes(), &album); err != nil || len(album.Tracks) != 1 {
					t.Fatalf("the album answered %d with %d tracks: %v", page.Code, len(album.Tracks), err)
				}
				offered := album.Tracks[0].Play.VariantID
				if offered != playerDMCompact {
					t.Fatalf("the row offers %q, want %q", offered, playerDMCompact)
				}
				target := "/api/player/audio?path=" + urlquery.Escape(compactTrack) + "&variant=" + urlquery.Escape(offered)
				if w := p.get(http.MethodGet, target, nil); w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), bodies[offered]) {
					t.Errorf("the copy the row offers answered %d with %.60q, want 200 with its own bytes", w.Code, w.Body)
				}
				w := p.get(http.MethodGet, target, map[string]string{"Range": "bytes=100-199"})
				if w.Code != http.StatusPartialContent || !bytes.Equal(w.Body.Bytes(), bodies[offered][100:200]) {
					t.Errorf("a range of it answered %d with %.60q, want 206 with its own bytes", w.Code, w.Body)
				}
			})
		}
	}
}

// TestTheConsolesAlphabetGainedTheCompactTiersFormAlone: every other id the
// console's own alphabet refused is refused as before, 400 ahead of any lookup,
// on both routes, with direct media off and under the hosted switch alone.
func TestTheConsolesAlphabetGainedTheCompactTiersFormAlone(t *testing.T) {
	for _, wiring := range consoleWirings[:2] {
		p := newPlayerDM(t, nil)
		wiring.wire(p)
		for _, id := range []string{
			"pcm-dsd-v2-44100-16", "upscaled-dsd-v2-44100-16", "optimized-dsd-dsd-v2-44100-16", "optimized--v2-44100-16",
			"-dsd-v2-44100-16", "../" + playerDMCompact, playerDMCompact + "\n",
		} {
			for _, route := range []string{"/api/player/audio", "/api/player/download"} {
				w := p.get(http.MethodGet, route+"?path="+playerDMSmall+"&variant="+urlquery.Escape(id), nil)
				if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid variant id") {
					t.Errorf("%s: %s with the id %q answered %d %q, want 400 invalid variant id", wiring.name, route, id, w.Code, w.Body)
				}
			}
		}
	}
}
