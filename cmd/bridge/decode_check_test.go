package main

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"syscall"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/transcode"
	"github.com/acoseac/1-bit-bridge/internal/urlquery"
)

// ffmpegOnPath makes PATH a new directory of the test's own, holding an
// ffmpeg and an ffprobe when present, and returns it. Every snapshot reads
// the two from PATH as it stands, and an MP4's route asks only that both are
// there, so an empty file is enough. A new directory each time also means a
// new ffmpeg path, which the 30-second cache of the decoder listing is keyed
// on.
//
// Each file is written with syscall.ForkLock held for reading: another
// goroutine's fork would otherwise keep a file made executable open for
// writing.
func ffmpegOnPath(t *testing.T, present bool) (dir string) {
	t.Helper()
	dir = t.TempDir()
	if present {
		for _, name := range []string{"ffmpeg", "ffprobe"} {
			if runtime.GOOS == "windows" {
				name += ".exe"
			}
			syscall.ForkLock.RLock()
			err := os.WriteFile(filepath.Join(dir, name), nil, 0o755)
			syscall.ForkLock.RUnlock()
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Setenv("PATH", dir)
	if got := transcode.FFmpegSnapshot().Available(); got != present {
		t.Fatalf("fixture broken: ffmpeg available = %t on PATH %s, want %t", got, dir, present)
	}
	return dir
}

// stockSox is the probe of a sox that opens no MP4 container, as stock builds
// are: it reads FLAC and WAV.
func stockSox() (transcode.SoxInfo, error) {
	return transcode.SoxInfo{FormatsKnown: true, HasFLAC: true, Formats: []string{"flac", "wav"}}, nil
}

// TestAutoOptimizeSweepTakesALACThroughFFmpeg: with ffmpeg on the host the
// sweep queues the hi-res ALAC beside the FLAC, as a phone's own request for
// it does (backlog B1860). TestAutoOptimizeSweepSkipsUndecodableSources is the
// same library on a host without ffmpeg.
func TestAutoOptimizeSweepTakesALACThroughFFmpeg(t *testing.T) {
	ffmpegOnPath(t, true)
	f := newAutoOptimizeFixture(t)
	f.seedTrack(t, "Artist/Album/01.flac", 4096)
	f.seedALACTrack(t, "Artist/Album/02.m4a", 4096)
	f.sweeper.soxInfo = stockSox

	counts := sweepOnceOrFail(t, f)
	got := sweptPaths(f)
	slices.Sort(got)
	if want := []string{"Artist/Album/01.flac", "Artist/Album/02.m4a"}; !slices.Equal(got, want) {
		t.Errorf("swept %v, want %v: ffmpeg decodes the ALAC this sox cannot open", got, want)
	}
	if counts.Ineligible != 0 {
		t.Errorf("Ineligible = %d, want 0", counts.Ineligible)
	}
}

// TestTheConsolesNoDecoderBadgeCountsFFmpeg boots serve over a library of one
// ALAC file, its sox probe answering a build with no MP4 container, and asks
// the console for the file's folder twice: with no ffmpeg on PATH the row
// carries `no_decoder`, and once ffmpeg is there it carries no badge, with no
// restart (backlog B1860). The first answer is also what shows that nothing
// but the decode check stands between the row and a clean one.
func TestTheConsolesNoDecoderBadgeCountsFFmpeg(t *testing.T) {
	const folder = "Artist/Album"
	ffmpegOnPath(t, false)
	b := startConsoleBridge(t, "", func(lib string) {
		copySampleFormatFixture(t, "m4a/itunes_alac.m4a",
			filepath.Join(lib, filepath.FromSlash(folder), "01 Lossless.m4a"))
	}, withUsableSox)
	waitForTracksIndexed(t, b.console, b.adminBase, 1, b.stderr)

	badge := func() string {
		t.Helper()
		var page struct {
			Tracks []struct {
				Path       string `json:"path"`
				SkipReason string `json:"skipReason"`
			} `json:"tracks"`
		}
		getJSON(t, b.console, b.adminBase+"/api/library/browse?path="+urlquery.Escape(folder), "", &page)
		if len(page.Tracks) != 1 {
			t.Fatalf("the folder lists %+v, want its one ALAC file; stderr=%s", page.Tracks, b.stderr.String())
		}
		return page.Tracks[0].SkipReason
	}
	if got := badge(); got != "no_decoder" {
		t.Fatalf("without ffmpeg the ALAC file's badge is %q, want no_decoder", got)
	}
	ffmpegOnPath(t, true)
	if got := badge(); got != "" {
		t.Errorf("with ffmpeg on the host the ALAC file's badge is %q, want none: a request for its copy is taken", got)
	}
}
