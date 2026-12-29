package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/analyze"
	"github.com/acoseac/1-bit-bridge/internal/config"
	bridgefs "github.com/acoseac/1-bit-bridge/internal/fs"
	"github.com/acoseac/1-bit-bridge/internal/integrity"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/transcode"
)

// Copies of an album whose folder has a name a FAT32 or exFAT drive refuses, or
// stores without the dots and spaces at its end (2026-12-28, backlog B1829): the
// commands' and the server's half. The layout gives such a folder another name
// now, so what stood under the one before has to stay found, protected and
// counted as rendered.

// albumFolder is an album's folder in the library, and the one its copies go to.
type albumFolder struct{ library, copies string }

// renamedAlbum is one that every host lets a test make: it ends as a name the
// layout made ends.
var renamedAlbum = albumFolder{"Live~5a33e15d", "Live~5a33e15d~bb51fbb8"}

// renamedAlbums are the ones a test can make on this host. Windows makes no
// `A:B`: that is a stream of the file A there.
func renamedAlbums() []albumFolder {
	if runtime.GOOS == "windows" {
		return []albumFolder{renamedAlbum}
	}
	return []albumFolder{renamedAlbum, {"A:B", "A_B~5a33e15d"}}
}

// song is the album's first song, as the manifest names it.
func (a albumFolder) song() string { return "Artist/" + a.library + "/01.flac" }

// copyIn is where the layout puts the song's copy below dir, its folder spelled
// out here.
func (a albumFolder) copyIn(dir, variant string) string {
	return filepath.Join(dir, "Artist", a.copies, "01.flac."+variant+".flac")
}

// copyBefore is where the layout put source's copy below dir before it gave a
// folder another name: in folders named as the source's own.
func copyBefore(dir, source, variant string) string {
	return filepath.Join(dir, filepath.FromSlash(path.Dir(source)), transcode.VariantSidecarBasename(path.Base(source), variant))
}

// recordCopyAt writes a copy of source at stands and its row, which records it at
// recorded, made from the version of the source its track row holds.
func recordCopyAt(store *manifest.Store, source, variant, recorded, stands string) error {
	ctx := context.Background()
	track, err := store.LookupTrack(ctx, source)
	if err != nil {
		return err
	}
	if track == nil {
		return errors.New("no track row for " + source)
	}
	body := []byte("the copy at " + filepath.Base(filepath.Dir(stands)))
	if err := os.MkdirAll(filepath.Dir(stands), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(stands, body, 0o644); err != nil {
		return err
	}
	return store.UpsertVariant(ctx, manifest.VariantRow{
		SourcePath: source, VariantID: variant, SidecarPath: recorded, Format: "flac",
		SampleRate: 176400, BitsPerSample: 24, SizeBytes: int64(len(body)),
		SourceMTimeNS: track.ModTime.UnixNano(), SourceSize: track.Size, CreatedAt: time.Now().UnixNano(),
	})
}

// requireRowAt fails the test unless source's row records its copy at want and a
// file stands there.
func requireRowAt(t *testing.T, store *manifest.Store, source, variant, want string) {
	t.Helper()
	row, err := store.GetVariant(context.Background(), source, variant)
	if err != nil || row == nil {
		t.Fatalf("the copy's row: %v, %v", row, err)
	}
	if row.SourcePath != source || row.SidecarPath != want {
		t.Errorf("the row records %q at %q, want %q at %q", row.SourcePath, row.SidecarPath, source, want)
	}
	if _, err := os.Stat(want); err != nil {
		t.Errorf("no copy stands where its row should name it: %v", err)
	}
}

// TestTheWriterTheMoverAndTheChecksNameOnePlaceForACopy, whatever the names of
// the folders above it, a library root's own among them.
func TestTheWriterTheMoverAndTheChecksNameOnePlaceForACopy(t *testing.T) {
	out := filepath.Join("out", "variants")
	for _, folder := range []string{
		"A:B", "A*B", "A?B", `A"B`, "A<B", "A>B", "A|B", `A\B`, "a:b", "A_B", "A_B~5a33e15d",
		"R.E.M.", "Live", "Live.", "Live ", "Live. . ", "...", "   ", ".38 Special", " Intro",
		strings.Repeat("é", 200) + "1", strings.Repeat("é", 200) + "2",
	} {
		for _, source := range []string{folder + "/01.flac", "My: Music/" + folder + "/CD 1/" + folder + "/01.flac"} {
			spec := transcode.JobSpec{SourceLibraryRel: source, OutputDir: out,
				TargetSampleRate: 176400, TargetBits: 24, Quality: transcode.QualityVeryHigh}
			writes := spec.SidecarPath()
			moves := computeNewSidecarPath(out, manifest.VariantRow{SourcePath: source, VariantID: spec.VariantID()})
			looks := integrity.CanonicalSidecarPath(out, integrity.VariantSnapshot{SourcePath: source, VariantID: spec.VariantID()})
			if moves != writes || looks != writes {
				t.Errorf("the copy of %q is written to %q, moved to %q and looked for at %q", source, writes, moves, looks)
			}
		}
	}
}

// TestVariantsMoveTakesAnAlbumToADriveThatRefusesItsFolder runs `bridge variants
// move`. An ordinary drive refuses no folder, so a file stands in the new
// directory where the album's folder would be under its own name.
func TestVariantsMoveTakesAnAlbumToADriveThatRefusesItsFolder(t *testing.T) {
	const variant = "upscaled-v2-176400-24"
	for _, album := range renamedAlbums() {
		t.Run(album.library, func(t *testing.T) {
			base := t.TempDir()
			cfgDir := filepath.Join(base, "install")
			if code, out := loopbackInit(t, cfgDir, testLibrary(t), "Moves"); code != 0 {
				t.Fatalf("bridge init = %d:\n%s", code, out)
			}
			cfg := loadInstallConfig(t, cfgDir)
			store, err := manifest.OpenStore(manifest.DefaultDBPath(cfg.DataDir))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			ctx := context.Background()
			if err := store.UpsertTrack(ctx, &manifest.Track{Path: album.song(), Size: 100, ModTime: time.Now().Add(-time.Hour)}); err != nil {
				t.Fatal(err)
			}
			from := copyBefore(cfg.Upscale.EffectiveVariantsDir(cfg.DataDir), album.song(), variant)
			if err := recordCopyAt(store, album.song(), variant, from, from); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(from)
			if err != nil {
				t.Fatal(err)
			}
			to := filepath.Join(base, "new-drive", "copies")
			writeFixtureFile(t, filepath.Join(to, "Artist", album.library), 1)

			var stdout, stderr bytes.Buffer
			if code := variantsMoveCmd(ctx, []string{"--config", filepath.Join(cfgDir, "bridge.yaml"),
				"--to", to, "--confirm", "MOVE"}, &stdout, &stderr); code != 0 {
				t.Errorf("variants move = %d\n%s%s", code, stdout.String(), stderr.String())
			}
			requireRowAt(t, store, album.song(), variant, album.copyIn(to, variant))
			if moved, err := os.ReadFile(album.copyIn(to, variant)); err != nil || !bytes.Equal(moved, before) {
				t.Errorf("the moved copy holds %q (%v), want %q", moved, err, before)
			}
			if _, err := os.Stat(from); !os.IsNotExist(err) {
				t.Errorf("the copy is still at its old place (%v)", err)
			}
		})
	}
}

// TestADownloadServesACopyOfATreeMovedUnderTheLayoutBefore: the rows name a
// directory that is gone, the files stand below the one in use in folders named
// as the library's. A download finds the copy, serves it and points the row at it.
func TestADownloadServesACopyOfATreeMovedUnderTheLayoutBefore(t *testing.T) {
	for _, album := range renamedAlbums() {
		t.Run(album.library, func(t *testing.T) {
			b := newEmptyStampBridge(t)
			rate, bits := 96000.0, 24
			b.seed(t, album.song(), &manifest.Track{Codec: "FLAC", SampleRate: &rate, BitsPerSample: &bits})
			gone, stands := copyBefore(filepath.Join(t.TempDir(), "gone"), album.song(), stampPCMUpscaled),
				copyBefore(b.adapter.outputDir(), album.song(), stampPCMUpscaled)
			if err := recordCopyAt(b.store, album.song(), stampPCMUpscaled, gone, stands); err != nil {
				t.Fatal(err)
			}
			want, err := os.ReadFile(stands)
			if err != nil {
				t.Fatal(err)
			}
			resp := b.do(t, http.MethodGet, "/v1/download?path="+url.QueryEscape(album.song())+"&variant="+stampPCMUpscaled, nil)
			defer resp.Body.Close()
			if got, err := io.ReadAll(resp.Body); resp.StatusCode != http.StatusOK || err != nil || !bytes.Equal(got, want) {
				t.Errorf("GET /v1/download = %d %q (%v), want 200 and %q", resp.StatusCode, got, err, want)
			}
			requireRowAt(t, b.store, album.song(), stampPCMUpscaled, stands)
		})
	}
}

// TestEveryGCSweepKeepsAFileInAFolderStoredWithoutItsLastDots: a FAT32 or exFAT
// drive stores `R.E.M.` as `R.E.M` and opens it under either name, so the row
// names a live file by another folder than the walk does. The file is what this
// is about: on an ordinary drive the row's own path opens nothing, and the
// sweep's other half drops the row.
func TestEveryGCSweepKeepsAFileInAFolderStoredWithoutItsLastDots(t *testing.T) {
	const variant = "upscaled-v2-176400-24"
	ctx := context.Background()
	for _, tc := range []struct{ written, stored string }{
		{"R.E.M./Album/01.flac", "R.E.M/Album/01.flac"},
		{"Artist/Live /01.flac", "Artist/Live/01.flac"},
	} {
		t.Run("upscale --gc, "+tc.written, func(t *testing.T) {
			dir, store := t.TempDir(), emptyCatalogStore(t)
			if err := store.UpsertTrack(ctx, &manifest.Track{Path: tc.written, Size: 100, ModTime: time.Now()}); err != nil {
				t.Fatal(err)
			}
			live := copyBefore(dir, tc.stored, variant)
			if err := recordCopyAt(store, tc.written, variant, copyBefore(dir, tc.written, variant), live); err != nil {
				t.Fatal(err)
			}
			ageFiles(t, live)
			runGCExpectingSuccess(t, store, dir, "--gc over a folder stored without its last dots")
			requireAllExist(t, "--gc removed a live copy", live)
		})
		t.Run("analyze --gc, "+tc.written, func(t *testing.T) {
			dir, store := t.TempDir(), emptyCatalogStore(t)
			if err := store.UpsertTrack(ctx, &manifest.Track{Path: tc.written, Size: 10, ModTime: time.Now()}); err != nil {
				t.Fatal(err)
			}
			if err := store.UpsertAnalysis(ctx, manifest.AnalysisRow{
				SourcePath: tc.written, WaveformPath: analyze.AnalyzeSpec{OutputDir: dir, SourceLibraryRel: tc.written}.SidecarPath(),
				SourceMTimeNS: 1, SourceSize: 10, SchemaVersion: "wf4",
			}); err != nil {
				t.Fatal(err)
			}
			live := analyze.AnalyzeSpec{OutputDir: dir, SourceLibraryRel: tc.stored}.SidecarPath()
			writeFixtureFile(t, live, 20)
			ageFiles(t, live)
			var stdout, stderr bytes.Buffer
			if rc := runAnalyzeGC(ctx, &stdout, &stderr, store, dir, analyzeGCOptions{}); rc != 0 {
				t.Fatalf("analyze --gc: rc=%d\n%s%s", rc, stdout.String(), stderr.String())
			}
			requireAllExist(t, "analyze --gc removed a live waveform", live)
		})
	}
}

// TestACopyUnderTheLayoutBeforeIsNotRenderedAgain: whether a song has its copy
// is asked of the row, never of the path the layout gives now. Its two copies
// stand and are recorded in the folder named as the library's, and every way a
// render is asked for passes over the song: the CLI, a request for the one song,
// a batch and the background sweep's list. Without the rows each asks for one.
func TestACopyUnderTheLayoutBeforeIsNotRenderedAgain(t *testing.T) {
	ctx := context.Background()
	b := newEmptyStampBridge(t)
	rate, bits := 96000.0, 24
	source, dir := renamedAlbum.song(), b.adapter.outputDir()
	b.seed(t, source, &manifest.Track{Codec: "FLAC", SampleRate: &rate, BitsPerSample: &bits})
	for _, variant := range []string{stampPCMUpscaled, stampPCMCompact} {
		at := copyBefore(dir, source, variant)
		if at == renamedAlbum.copyIn(dir, variant) {
			t.Fatalf("%s is the path the layout gives now, so this shows nothing", at)
		}
		if err := recordCopyAt(b.store, source, variant, at, at); err != nil {
			t.Fatal(err)
		}
	}
	resolver := bridgefs.New([]string{b.libDir})
	pool := transcode.NewPool(b.store, 1, 4)
	t.Cleanup(pool.Stop)
	coord, err := transcode.NewCoordinator(pool, b.store, t.TempDir(), nil, resolver.ResolveChecked)
	if err != nil {
		t.Fatal(err)
	}

	// asks counts what each way of asking would render. The requests come last:
	// what they queue is rendered, and that writes the song's rows.
	asks := func(when string, want int) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		if code := runUpscaleBatch(ctx, &stdout, &stderr, b.store, &config.Config{}, resolver, runUpscaleParams{
			targetRateFlag: "auto", targetBits: 24, quality: transcode.QualityVeryHigh, workers: 1,
			kind: transcode.JobKindUpscale, outputDir: dir, dryRun: true,
		}); code != 0 || strings.Count(stdout.String(), "WILL CONVERT") != want ||
			strings.Count(stdout.String(), "SKIP (already up-to-date)") != 1-want {
			t.Errorf("%s: bridge upscale --dry-run = %d, want %d song(s) to convert\n%s%s", when, code, want, stdout.String(), stderr.String())
		}
		list, err := b.store.ListAutoOptimizeCandidates(ctx, manifest.CandidatePosition{}, 10, manifest.EligibilityOpts{})
		if err != nil || len(list) != want {
			t.Errorf("%s: the background sweep's list holds %d song(s) (%v), want %d", when, len(list), err, want)
		}
		for _, kind := range []string{"upscale", "optimize"} {
			if got := b.request(t, source, kind); got != want {
				t.Errorf("%s: POST /v1/upscale %s queued %d job(s), want %d", when, kind, got, want)
			}
		}
	}
	for kind, submit := range map[string]func() (*transcode.SubmitResult, error){
		"upscale":  func() (*transcode.SubmitResult, error) { return coord.Submit(ctx, path.Dir(source), 192000, 24, dir) },
		"optimize": func() (*transcode.SubmitResult, error) { return coord.SubmitOptimize(ctx, path.Dir(source), dir) },
	} {
		if res, err := submit(); err != nil || res.AlreadyCovered != 1 || res.EnqueuedCount != 0 {
			t.Errorf("a batch of kind %s answers %+v (%v), want the song already covered", kind, res, err)
		}
	}
	asks("with the copies recorded", 0)
	for _, variant := range []string{stampPCMUpscaled, stampPCMCompact} {
		requireRowAt(t, b.store, source, variant, copyBefore(dir, source, variant))
		if err := b.store.DeleteVariant(ctx, source, variant); err != nil {
			t.Fatal(err)
		}
	}
	asks("without their rows", 1)
}

// renderThenAdopt is the serve wiring's reconciler with a render that ends just
// before each adoption: after the tick has found the row's copy, and before the
// row is pointed at it.
type renderThenAdopt struct {
	integrityVariantReconcilerAdapter
	render func() error
	found  []string
	err    error
}

func (r *renderThenAdopt) AdoptVariantSidecar(row integrity.VariantSnapshot, found string) error {
	r.found, r.err = append(r.found, found), r.render()
	return r.integrityVariantReconcilerAdapter.AdoptVariantSidecar(row, found)
}

// TestAnAdoptionLeavesARowThatARenderRewrote: a sweep finds a copy under the
// layout before, and a render records its own, under the present one, before the
// sweep points the row at what it found. The row stays the render's, or it would
// name the older file, and that counts as no failure.
func TestAnAdoptionLeavesARowThatARenderRewrote(t *testing.T) {
	const variant = "upscaled-v2-176400-24"
	source := renamedAlbum.song()
	// moved is a catalog of one copy whose row names a directory that is gone,
	// and what a render does to it.
	moved := func(t *testing.T) (store *manifest.Store, dir string, render func() error) {
		t.Helper()
		store, dir = emptyCatalogStore(t), t.TempDir()
		if err := store.UpsertTrack(context.Background(), &manifest.Track{Path: source, Size: 100, ModTime: time.Now()}); err != nil {
			t.Fatal(err)
		}
		gone, found := copyBefore(filepath.Join(t.TempDir(), "gone"), source, variant), copyBefore(dir, source, variant)
		if err := recordCopyAt(store, source, variant, gone, found); err != nil {
			t.Fatal(err)
		}
		rendered := renamedAlbum.copyIn(dir, variant)
		return store, dir, func() error { return recordCopyAt(store, source, variant, rendered, rendered) }
	}

	t.Run("upscale --gc", func(t *testing.T) {
		store, dir, render := moved(t)
		var verdicts []integrity.SidecarVerdict
		var renderErr error
		gcAfterClassifiedRow = func(_ string, verdict integrity.SidecarVerdict) {
			verdicts, renderErr = append(verdicts, verdict), render()
		}
		t.Cleanup(func() { gcAfterClassifiedRow = nil })
		stderr := runGCExpectingSuccess(t, store, dir, "--gc beside a render")
		if len(verdicts) != 1 || verdicts[0] != integrity.SidecarRelocated || renderErr != nil {
			t.Fatalf("the sweep judged %v and the render said %v, want the one copy found and rendered again", verdicts, renderErr)
		}
		requireRowAt(t, store, source, variant, renamedAlbum.copyIn(dir, variant))
		if !strings.Contains(stderr, "the row changed after this run listed it") {
			t.Errorf("--gc does not say it left the row alone:\n%s", stderr)
		}
	})
	t.Run("the background check", func(t *testing.T) {
		store, dir, render := moved(t)
		through := &renderThenAdopt{integrityVariantReconcilerAdapter: integrityVariantReconcilerAdapter{store: store}, render: render}
		report, published := runOneVariantSweepThrough(t, through, &integrityVariantListerAdapter{store: store}, dir)
		if len(through.found) != 1 || through.found[0] != copyBefore(dir, source, variant) || through.err != nil {
			t.Fatalf("the check found the copy at %q and the render said %v, want the one under the layout before", through.found, through.err)
		}
		requireRowAt(t, store, source, variant, renamedAlbum.copyIn(dir, variant))
		if report.Adopted != 0 || report.Changed != 1 || report.Failed != 0 || report.Deleted != 0 || len(published) != 0 {
			t.Errorf("the check reports %+v and published %v, want one changed row and nothing else", report, published)
		}
	})
}

// TestVariantsMoveTakesATreeMovedByHand: the owner moved the whole tree first
// and named its new place to the command afterwards. The rows name the old one,
// and the files stand in folders named as the library's. The command finds
// them, as it did while both layouts were one.
func TestVariantsMoveTakesATreeMovedByHand(t *testing.T) {
	const variant = "upscaled-v2-176400-24"
	for _, album := range renamedAlbums() {
		t.Run(album.library, func(t *testing.T) {
			base := t.TempDir()
			cfgDir := filepath.Join(base, "install")
			if code, out := loopbackInit(t, cfgDir, testLibrary(t), "Moves"); code != 0 {
				t.Fatalf("bridge init = %d:\n%s", code, out)
			}
			cfg := loadInstallConfig(t, cfgDir)
			store, err := manifest.OpenStore(manifest.DefaultDBPath(cfg.DataDir))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			ctx := context.Background()
			if err := store.UpsertTrack(ctx, &manifest.Track{Path: album.song(), Size: 100, ModTime: time.Now().Add(-time.Hour)}); err != nil {
				t.Fatal(err)
			}
			to := filepath.Join(base, "new-drive", "copies")
			recorded := copyBefore(cfg.Upscale.EffectiveVariantsDir(cfg.DataDir), album.song(), variant)
			stands := copyBefore(to, album.song(), variant)
			if err := recordCopyAt(store, album.song(), variant, recorded, stands); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			if code := variantsMoveCmd(ctx, []string{"--config", filepath.Join(cfgDir, "bridge.yaml"),
				"--to", to, "--confirm", "MOVE"}, &stdout, &stderr); code != 0 {
				t.Errorf("variants move = %d\n%s%s", code, stdout.String(), stderr.String())
			}
			requireRowAt(t, store, album.song(), variant, album.copyIn(to, variant))
			if _, err := os.Stat(stands); !os.IsNotExist(err) {
				t.Errorf("the copy is still in the folder named as before (%v)", err)
			}
		})
	}
}

// TestAMoveLeavesTheCopyARenderPutAtItsDestination: the bridge renders a song
// again after the command listed its copy, and the new copy goes to the path
// the old one would move to. Moved over it, the old one's bytes would play under
// the new one's row.
func TestAMoveLeavesTheCopyARenderPutAtItsDestination(t *testing.T) {
	const variant = "upscaled-v2-176400-24"
	source, ctx := renamedAlbum.song(), context.Background()
	for _, ends := range []string{"before the move", "while the move copies"} {
		t.Run(ends, func(t *testing.T) {
			store, dir := emptyCatalogStore(t), t.TempDir()
			if err := store.UpsertTrack(ctx, &manifest.Track{Path: source, Size: 100, ModTime: time.Now()}); err != nil {
				t.Fatal(err)
			}
			from, to := copyBefore(dir, source, variant), renamedAlbum.copyIn(dir, variant)
			if err := recordCopyAt(store, source, variant, from, from); err != nil {
				t.Fatal(err)
			}
			row, err := store.GetVariant(ctx, source, variant)
			if err != nil || row == nil {
				t.Fatalf("the copy's row: %v, %v", row, err)
			}
			render := func() error { return recordCopyAt(store, source, variant, to, to) }
			if ends == "before the move" {
				err = render()
			} else {
				prev := linkSidecar
				t.Cleanup(func() { linkSidecar = prev })
				linkSidecar = func(string, string) error {
					err = render()
					return errors.New("cross-device")
				}
			}
			moveErr := moveOneVariant(ctx, store, *row, to)
			if err != nil {
				t.Fatalf("the render: %v", err)
			}
			if !errors.Is(moveErr, manifest.ErrVariantChanged) {
				t.Errorf("the move answers %v, want %v", moveErr, manifest.ErrVariantChanged)
			}
			want := "the copy at " + renamedAlbum.copies
			if body, err := os.ReadFile(to); err != nil || string(body) != want {
				t.Errorf("the render's copy holds %q (%v), want %q", body, err, want)
			}
			requireRowAt(t, store, source, variant, to)
		})
	}
}
