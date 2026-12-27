//go:build !windows

package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/transcode"
)

// stockSoxCLI is a sox that answers `--help` with the containers a stock
// build opens, FLAC and WAV, and can do nothing else. It uses the shell's own
// commands alone, since PATH holds nothing beside it but ffmpeg and ffprobe.
const stockSoxCLI = `#!/bin/sh
[ "$1" = --help ] || exit 1
printf 'sox: SoX v14.4.2\n\nAUDIO FILE FORMATS: flac wav\n\nEFFECTS: rate dither\n'
`

// TestTheCLITakesALACThroughFFmpeg runs `bridge upscale` and `bridge
// optimize` as dry runs over one hi-res ALAC file, with a sox that opens no
// MP4 container: the file is a candidate where ffmpeg is on PATH, and skipped
// as today where it is not (backlog B1860).
func TestTheCLITakesALACThroughFFmpeg(t *testing.T) {
	const rel = "Artist/Album/02.m4a"
	for _, tc := range []struct {
		kind   transcode.JobKind
		rate   string
		ffmpeg bool
		want   string
	}{
		{transcode.JobKindUpscale, "192000", true, "WILL CONVERT  " + rel + " → 24/192000 FLAC"},
		{transcode.JobKindUpscale, "192000", false, "Skipped 1 non-PCM or unparseable track(s)."},
		{transcode.JobKindOptimize, "auto", true, "WILL CONVERT  " + rel + " → 16/48000 FLAC"},
		{transcode.JobKindOptimize, "auto", false, "Skipped 1 non-PCM or unparseable track(s)."},
	} {
		name := string(tc.kind) + " without ffmpeg"
		if tc.ffmpeg {
			name = string(tc.kind) + " with ffmpeg"
		}
		t.Run(name, func(t *testing.T) {
			f := newAutoOptimizeFixture(t)
			f.seedALACTrack(t, rel, 4096)
			bin := ffmpegOnPath(t, tc.ffmpeg)
			syscall.ForkLock.RLock()
			err := os.WriteFile(filepath.Join(bin, "sox"), []byte(stockSoxCLI), 0o755)
			syscall.ForkLock.RUnlock()
			if err != nil {
				t.Fatal(err)
			}
			if info, err := transcode.ProbeSox(context.Background()); err != nil || !info.FormatsKnown || info.CanDecode(rel) {
				t.Fatalf("fixture broken: the stand-in sox answers %+v, %v; want a build known to open no MP4", info, err)
			}

			var stdout, stderr bytes.Buffer
			code := runUpscaleBatch(context.Background(), &stdout, &stderr, f.store, &config.Config{}, f.sweeper.resolver,
				runUpscaleParams{targetRateFlag: tc.rate, targetBits: 24, quality: transcode.QualityVeryHigh, workers: 1,
					kind: tc.kind, dryRun: true, outputDir: t.TempDir()})
			if code != 0 || !strings.Contains(stdout.String(), tc.want) {
				t.Errorf("exit %d, want 0 and %q in:\n%s%s", code, tc.want, stdout.String(), stderr.String())
			}
		})
	}
}
