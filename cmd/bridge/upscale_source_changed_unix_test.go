//go:build !windows

package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/flactest"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/transcode"
)

// fakeRenderingSox is a script that stands in for sox(1): it writes flac to
// its output argument, the argv entry after `-t flac`, whatever its input is.
// The lines of first run just before that, in a call that names an output, so
// never for a probe. The tests leave it alone on PATH, so they may use the
// shell's own commands only.
func fakeRenderingSox(flac []byte, first string) string {
	return `#!/bin/sh
out=""; prev=""; prev2=""
for a in "$@"; do
  if [ "$prev2" = "-t" ] && [ "$prev" = "flac" ]; then out="$a"; break; fi
  prev2="$prev"; prev="$a"
done
[ -n "$out" ] || { echo "fake sox: no output argument" >&2; exit 1; }
` + first + `printf '` + flactest.ShPrintf(flac) + `' > "$out"
exit 0
`
}

// fakeRenderingSoxCLI is the stand-in whose FLAC is whole at the 48 kHz /
// 16-bit target the tests' jobs ask for, which transcode.Run reads before it
// publishes.
var fakeRenderingSoxCLI = fakeRenderingSox(flactest.Stream(48000, 2, 16, flactest.Block, 0), "")

// TestTheCLIRendersNothingFromAFileThatChangedDuringItsRun: `bridge
// optimize` / `render` / `upscale` classify the whole library first and
// render afterwards, so a file retagged while the run works through the
// candidates before it reaches the worker with the version classification
// saw. The worker renders through transcode.Run, which checks the file
// again: the file is reported as a failure naming the change, and no
// rendition is recorded. On main the worker rendered the new bytes under the
// row's older stamp and recorded a rendition the serve path refuses. The
// positive control renders an unchanged file.
func TestTheCLIRendersNothingFromAFileThatChangedDuringItsRun(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "sox"), []byte(fakeRenderingSoxCLI), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	for _, changed := range []bool{true, false} {
		t.Run(map[bool]string{true: "changed", false: "unchanged"}[changed], func(t *testing.T) {
			dir := t.TempDir()
			store, err := manifest.OpenStore(filepath.Join(dir, "bridge.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			const rel = "Album/01.flac"
			src := filepath.Join(dir, "lib", "Album", "01.flac")
			if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(src, make([]byte, 4096), 0o644); err != nil {
				t.Fatal(err)
			}
			fi, err := os.Stat(src)
			if err != nil {
				t.Fatal(err)
			}
			rate, bits := 96000.0, 24
			if err := store.UpsertTrack(context.Background(), &manifest.Track{Path: rel, Size: fi.Size(),
				ModTime: fi.ModTime(), Codec: "FLAC", SampleRate: &rate, BitsPerSample: &bits}); err != nil {
				t.Fatal(err)
			}
			spec := transcode.JobSpec{SourceAbsPath: src, SourceLibraryRel: rel,
				SourceMTimeNS: fi.ModTime().UnixNano(), SourceSize: fi.Size(), SourceSampleRate: 96000, SourceBits: 24,
				TargetSampleRate: 48000, TargetBits: 16, Kind: transcode.JobKindOptimize,
				Quality: transcode.QualityVeryHigh, OutputDir: filepath.Join(dir, "variants")}
			if changed {
				f, err := os.OpenFile(src, os.O_WRONLY|os.O_APPEND, 0)
				if err != nil {
					t.Fatal(err)
				}
				_, _ = f.Write([]byte("retagged"))
				_ = f.Close()
				later := time.Now().Add(time.Minute)
				if err := os.Chtimes(src, later, later); err != nil {
					t.Fatal(err)
				}
			}

			jobs := make(chan upscaleCandidate, 1)
			jobs <- upscaleCandidate{spec: spec, needsRun: true}
			close(jobs)
			var stderr bytes.Buffer
			var done, failed uint64
			runUpscaleWorker(context.Background(), &stderr, store, nil, jobs, &done, &failed)
			row, err := store.GetVariant(context.Background(), rel, spec.VariantID())
			if err != nil {
				t.Fatal(err)
			}
			if !changed {
				if done != 1 || row == nil {
					t.Fatalf("the positive control: done=%d row=%v stderr=%q, want it rendered and recorded", done, row, stderr.String())
				}
				return
			}
			if failed != 1 || done != 0 || !strings.Contains(stderr.String(), "FAIL "+rel) ||
				!strings.Contains(stderr.String(), "changed on disk") {
				t.Errorf("done=%d failed=%d stderr=%q, want one FAIL naming the file and the change", done, failed, stderr.String())
			}
			if row != nil {
				t.Errorf("a rendition was recorded (stamped %d/%d) from bytes that are not that version", row.SourceMTimeNS, row.SourceSize)
			}
		})
	}
}

// TestBridgeUpscaleKeepsItsScratchInTheChosenFolder: `bridge upscale` has sox
// keep its temporary files in the folder upscale.tempDir names, as `bridge
// optimize`, `bridge render` and the server do. The command left the folder
// out of what it hands its batch (backlog B1866), so sox kept them in the
// system's temp folder, TMPDIR's here. The stand-in keeps the arguments it
// was given, and its FLAC is whole at the command's own target for a 96 kHz
// file, 192 kHz at 24 bits, so the rendition is published and the run is one
// that worked.
func TestBridgeUpscaleKeepsItsScratchInTheChosenFolder(t *testing.T) {
	root := t.TempDir()
	folder := map[string]string{}
	for _, name := range []string{"bin", "data", "lib", "chosen", "system"} {
		folder[name] = filepath.Join(root, name)
		if err := os.Mkdir(folder[name], 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sox := fakeRenderingSox(flactest.Stream(192000, 2, 24, flactest.Block, 0), `printf '%s\n' "$@" >> "${0%/*}/args"
`)
	syscall.ForkLock.RLock() // no child may inherit the file while it is open for writing
	err := os.WriteFile(filepath.Join(folder["bin"], "sox"), []byte(sox), 0o755)
	syscall.ForkLock.RUnlock()
	if err != nil {
		t.Fatal(err)
	}

	src := filepath.Join(folder["lib"], "01.flac")
	writeFixtureFile(t, src, 4096)
	fi, err := os.Stat(src)
	if err != nil {
		t.Fatal(err)
	}
	store, err := manifest.OpenStore(manifest.DefaultDBPath(folder["data"]))
	if err != nil {
		t.Fatal(err)
	}
	rate, bits := 96000.0, 24
	err = store.UpsertTrack(context.Background(), &manifest.Track{Path: "01.flac", Size: fi.Size(),
		ModTime: fi.ModTime(), Codec: "FLAC", SampleRate: &rate, BitsPerSample: &bits})
	if closeErr := store.Close(); err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
	cfgPath := filepath.Join(root, "bridge.yaml")
	body := fmt.Sprintf("dataDir: %q\nlibraryRoots:\n    - %q\nupscale:\n    enabled: true\n    tempDir: %q\n",
		folder["data"], folder["lib"], folder["chosen"])
	if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", folder["system"])
	t.Setenv("PATH", folder["bin"])

	var stdout, stderr bytes.Buffer
	code := upscaleCmd(context.Background(), []string{"--config", cfgPath}, &stdout, &stderr)
	if code != 0 || !strings.Contains(stdout.String(), "Converted 1, failed 0") {
		t.Fatalf("exit %d, want 0 and the file converted\nstdout: %s\nstderr: %s", code, stdout.String(), stderr.String())
	}
	args, err := os.ReadFile(filepath.Join(folder["bin"], "args"))
	if err != nil {
		t.Fatal(err)
	}
	got, want := soxTempDirs(strings.Split(string(args), "\n")), []string{transcode.RenderScratchDir(folder["chosen"])}
	if !slices.Equal(got, want) {
		t.Errorf("sox kept its temporary files in %q, want %q", got, want)
	}
}
