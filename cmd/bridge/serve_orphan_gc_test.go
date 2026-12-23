package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/integrity"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/transcode"
)

// TestServeReportsTheOrphanSweepRefusalOnTheJobsCard boots the real serve
// with the background orphan sweep on and reads the Jobs card's payload,
// over two shapes: the lost index (2 rows with their files, 40 stranded
// files no row names) and the empty catalog (no row, the same 40 files).
// The sweep refuses its boot tick in each; /api/jobs must say which.
//
// It pins the one line no package test can see, `OrphanSweepStatus:
// orphanSweepStatus` in runServe's admin.Deps: without it every test in
// internal/admin and internal/integrity stays green while the chip reads
// "on" over a sweep that refuses every tick, which is the defect. The
// empty catalog is the refusal that was not on the card at all until
// 2026-09-28: it WARNed on every tick, and the chip said "on".
func TestServeReportsTheOrphanSweepRefusalOnTheJobsCard(t *testing.T) {
	for _, c := range []struct {
		name string
		rows int
		want string
	}{
		{"a lost index", 2, "massOrphans"},
		{"an empty catalog", 0, "emptyCatalog"},
	} {
		t.Run(c.name, func(t *testing.T) {
			variantsDir := requireServeReportsARefusal(t, "orphanSidecarSweepIntervalSec: 3600",
				func(dataDir, variantsDir string) { seedVariantCatalog(t, dataDir, variantsDir, c.rows, 40) },
				"orphanSidecarGC", "orphanSidecarGCRefusal", c.want)
			for i := 0; i < 40; i++ {
				if _, err := os.Stat(transcode.VariantSidecarPath(variantsDir, fmt.Sprintf("Artist/Stranded %d/%02d.flac", i%3, i), "upscaled-v2-176400-24")); err != nil {
					t.Fatalf("a refusing sweep unlinked a stranded file: %v", err)
				}
			}
		})
	}
}

// TestServeReportsTheVariantWatcherRefusalOnTheJobsCard boots the real
// serve with the variant integrity watcher on and reads the Jobs card's
// payload over its two refusals (backlog B131): a variants directory that
// reads as unmounted (12 rows, the directory empty), and a relocation (12
// rows whose sidecars are gone, while the directory still holds one that no
// row names). The watcher refuses its boot tick in each; /api/jobs must say
// which. Like the orphan sweep's test, it pins the wiring line no package
// test can see: `VariantSweepStatus: variantSweepStatus` in runServe.
func TestServeReportsTheVariantWatcherRefusalOnTheJobsCard(t *testing.T) {
	for _, c := range []struct {
		name     string
		stranded int
		want     string
	}{
		{"an unmounted variants directory", 0, "variantsDirUnavailable"},
		{"a relocation", 1, "relocation"},
	} {
		t.Run(c.name, func(t *testing.T) {
			requireServeReportsARefusal(t, "variantSweepIntervalSec: 3600",
				func(dataDir, variantsDir string) {
					seedVariantCatalog(t, dataDir, variantsDir, 12, c.stranded)
					// The rows' sidecars go, the stranded ones stay.
					for i := 0; i < 12; i++ {
						p := transcode.VariantSidecarPath(variantsDir, fmt.Sprintf("Artist/Kept/%02d.flac", i), "upscaled-v2-176400-24")
						if err := os.Remove(p); err != nil {
							t.Fatal(err)
						}
					}
					if c.stranded == 0 {
						// Nothing left but empty folders: the mountpoint an
						// unmount leaves is an empty directory.
						if err := os.RemoveAll(variantsDir); err != nil {
							t.Fatal(err)
						}
						if err := os.MkdirAll(variantsDir, 0o755); err != nil {
							t.Fatal(err)
						}
					}
				},
				"variantIntegrityActive", "variantIntegrityRefusal", c.want)
		})
	}
}

// TestServesOrphanSweepCountsAFolderOnlyTheSettingsFileNames — a folder added
// in the console is served at once and written into the settings file, whose
// list BRIDGE_LIBRARY_ROOTS replaces at the next start: from then on the file
// alone names it, and the sweep of a variants directory around it took the
// originals in it for orphans (backlog B1669).
func TestServesOrphanSweepCountsAFolderOnlyTheSettingsFileNames(t *testing.T) {
	library, refusal := sweepOverAFolderInTheFileAlone(t, "libraryRoot")
	if want := "library root " + strconv.Quote(library); !strings.Contains(refusal, want) {
		t.Errorf("the sweep warns %q, without %q", refusal, want)
	}
}

// TestServesOrphanSweepCountsThatFolderWhereItsBootResolvedNoFile — a serve
// that could resolve its settings' name to a file at none of its boot reads
// read them by that name, so the file it opens can name a folder too, and the
// sweep reads it by name as well. The folder is the reason then, and that serve
// cannot tell its file a clause after it.
func TestServesOrphanSweepCountsThatFolderWhereItsBootResolvedNoFile(t *testing.T) {
	var asked atomic.Bool
	t.Cleanup(config.SetBootResolveForTest(func(string) (string, error) {
		asked.Store(true)
		return "", errors.New("the config's name cannot be resolved (for the test)")
	})) // put back once serve has ended: its launch is after this
	library, refusal := sweepOverAFolderInTheFileAlone(t, "libraryRoot")
	if !asked.Load() {
		t.Error("serve resolved its settings' name some other way, so this shows nothing")
	}
	for _, want := range []string{"library root " + strconv.Quote(library), "; and this bridge could not tell which file the settings name"} {
		if !strings.Contains(refusal, want) {
			t.Errorf("the sweep warns %q, without %q", refusal, want)
		}
	}
}

// TestServesOrphanSweepRefusesWhereItsBootResolvedNoFile — that serve cannot
// tell whether its settings' name still opens the file it started with, so its
// sweep refuses where the file shows no overlap too: here it does not name the
// folder in the variants directory, and nothing but the refusal keeps what lies
// there.
func TestServesOrphanSweepRefusesWhereItsBootResolvedNoFile(t *testing.T) {
	t.Cleanup(config.SetBootResolveForTest(func(string) (string, error) {
		return "", errors.New("the config's name cannot be resolved (for the test)")
	})) // put back once serve has ended: its launch is after this
	_, refusal := sweepOverAFolderInTheFileAlone(t, "settingsFile", func(b *refusalBoot) { b.fileRoots = b.fileRoots[:1] })
	for _, want := range []string{"this bridge could not tell which file the settings name",
		"names every folder that holds recordings of yours before you restart the bridge"} {
		if !strings.Contains(refusal, want) {
			t.Errorf("the sweep warns %q, without %q", refusal, want)
		}
	}
}

// TestServesOrphanSweepRefusesOverSettingsThatDoNotDecode — a settings file
// left unfinished or emptied while serve runs names no folder any more, and the
// folder that it alone named is not in the settings serve holds either. The
// sweep refuses, and says that the file is why and what to do about it.
func TestServesOrphanSweepRefusesOverSettingsThatDoNotDecode(t *testing.T) {
	for name, text := range map[string]string{"no YAML": "libraryRoots: [\n", "an empty file": ""} {
		t.Run(name, func(t *testing.T) {
			_, refusal := sweepOverAFolderInTheFileAlone(t, "settingsFile", func(b *refusalBoot) {
				b.opts.afterConfigRead = func() {
					if err := os.WriteFile(b.opts.configPath, []byte(text), 0o600); err != nil {
						t.Error(err)
					}
				}
			})
			for _, want := range []string{"the settings file is not valid (", "): mend what it holds"} { // the reason's, not the message's
				if !strings.Contains(refusal, want) {
					t.Errorf("the sweep warns %q, without %q", refusal, want)
				}
			}
		})
	}
}

// TestServesOrphanSweepRefusesOnceItsSettingsNameOpensAnotherFile — serve is
// given a link, and after its boot read the link is pointed at another file, as
// valid, where one of the two alone names the folder. The sweep read what the
// name opened by then, and took the originals in a folder that only the first
// names for orphans (backlog B1669). Such a folder is the reason now, and the
// settings a clause after it; one that only the second names is not looked for,
// and the name alone refuses. The advice is more than a restart in both: the
// next serve would know nothing of a folder that the new file leaves out.
func TestServesOrphanSweepRefusesOnceItsSettingsNameOpensAnotherFile(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		inFirst    bool // the first file names the folder and the second does not, or the reverse
	}{
		{"the first file alone names the folder", "libraryRoot", true},
		{"the second file alone names the folder", "settingsFile", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			library, refusal := sweepOverAFolderInTheFileAlone(t, tc.kind, func(b *refusalBoot) {
				first := b.opts.configPath
				link, second := filepath.Join(filepath.Dir(first), "settings.yaml"), filepath.Join(filepath.Dir(first), "second.yaml")
				symlinkOrSkip(t, first, link)
				b.opts.configPath = link
				from, to := "  - "+strings.Join(b.fileRoots, "\n  - ")+"\n", "  - "+b.fileRoots[0]+"\n"
				if !tc.inFirst {
					b.fileRoots, from, to = b.fileRoots[:1], to, from
				}
				b.opts.afterConfigRead = func() {
					raw, err := os.ReadFile(first)
					text := strings.Replace(string(raw), from, to, 1)
					if _, invalid := config.LoadBytes(link, []byte(text)); err != nil || invalid != nil || text == string(raw) {
						t.Errorf("the first file (%v) with the second's folders does not load (%v), or had them already:\n%s", err, invalid, text)
					}
					if err := errors.Join(os.WriteFile(second, []byte(text), 0o600), os.Remove(link), os.Symlink(second, link)); err != nil {
						t.Error(err)
					}
				}
			})
			wants := []string{"opens another file than the one this bridge started with",
				"names every folder that holds recordings of yours before you restart the bridge"}
			if tc.inFirst {
				wants = append(wants, "library root "+strconv.Quote(library), "; and the settings name ")
			}
			for _, want := range wants {
				if !strings.Contains(refusal, want) {
					t.Errorf("the sweep warns %q, without %q", refusal, want)
				}
			}
		})
	}
}

// sweepOverAFolderInTheFileAlone boots serve with the orphan sweep on and
// BRIDGE_LIBRARY_ROOTS naming Music, over a settings file that names Music and
// a folder in the variants directory, two originals in it, each of changes made
// before the launch. It requires the boot tick to refuse as kind and to leave
// every file as it was, and returns the folder and the sweep's warning. A tick
// that goes on instead ends the case at its summary line, with what it removed.
func sweepOverAFolderInTheFileAlone(t *testing.T, kind string, changes ...func(*refusalBoot)) (library, refusal string) {
	t.Helper()
	rec := loggingtest.Record(t)
	var before map[string]string
	var variants string
	variantsDir := requireServeReportsARefusal(t, "orphanSidecarSweepIntervalSec: 3600",
		func(dataDir, variantsDir string) {
			seedVariantCatalog(t, dataDir, variantsDir, 2, 0)
			rendered := len(filesBelow(t, variantsDir))
			library, variants = plantLibraryInVariants(t, variantsDir), variantsDir
			before = filesBelow(t, variantsDir)
			requireASweepWouldTakeTheOrphans(t, before, 2, rendered)
		},
		"orphanSidecarGC", "orphanSidecarGCRefusal", kind,
		append([]func(*refusalBoot){func(b *refusalBoot) {
			t.Setenv("BRIDGE_LIBRARY_ROOTS", b.fileRoots[0])
			b.fileRoots = append(b.fileRoots, library)
			b.unrefused = func() {
				if ticks := rec.Lines("orphan sidecar sweep: tick complete"); len(ticks) > 0 {
					requireKeptBelow(t, variants, before, "a tick that refused nothing: "+ticks[0])
				}
			}
		}}, changes...)...)

	// The warning follows the kind the Jobs card shows, so it is waited for.
	for giveUp := serveGiveUpTime(t); refusal == ""; time.Sleep(10 * time.Millisecond) {
		for _, line := range rec.Failures() {
			if strings.Contains(line, "orphan sidecar sweep: refusing to unlink") {
				refusal = line
			}
		}
		if refusal == "" && !giveUp.IsZero() && time.Now().After(giveUp) {
			t.Fatalf("the sweep refuses and logged no warning; serve's warnings:\n%s", strings.Join(rec.Failures(), "\n"))
		}
	}
	requireKeptBelow(t, variantsDir, before, "a refusing sweep")
	return library, refusal
}

// requireASweepWouldTakeTheOrphans fails the case unless nothing but a refusal
// for the library or the settings keeps the sweep from the files that are no
// row's, of files, all there are below a variants directory: the catalog has
// rows rows, each with its file, which rendered counts; the others are fewer
// than the mass-orphan check's ten; and no file is in the grace.
func requireASweepWouldTakeTheOrphans(t *testing.T, files map[string]string, rows, rendered int) {
	t.Helper()
	orphans := len(files) - rendered
	refusal := integrity.MassOrphanRefusal(orphans, len(files), rows, config.DefaultVariantSweepMaxDeletePercent)
	if rows < 1 || rendered != rows || orphans < 1 || orphans >= 10 || refusal != "" {
		t.Fatalf("%d rows with %d files, and %d files more: another check would keep the sweep from these (%s)",
			rows, rendered, orphans, refusal)
	}
	for path := range files {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if age := time.Since(info.ModTime()); age <= integrity.OrphanGracePeriod {
			t.Fatalf("%s is %v old, so the sweep leaves it alone whatever it decides", path, age)
		}
	}
}

// requireKeptBelow ends the case, naming what sweep took, unless dir holds
// every file of before with its bytes.
func requireKeptBelow(t *testing.T, dir string, before map[string]string, sweep string) {
	t.Helper()
	after := filesBelow(t, dir)
	var gone []string
	for path, body := range before {
		if now, there := after[path]; !there || now != body {
			gone = append(gone, strings.TrimPrefix(path, dir+string(filepath.Separator)))
		}
	}
	if slices.Sort(gone); len(gone) > 0 {
		t.Fatalf("%d of the %d files are gone or changed, %q, after %s", len(gone), len(before), gone, sweep)
	}
}

// refusalBoot is the serve requireServeReportsARefusal is about to launch, for
// a case to change: the library roots its settings file names, which are Music
// alone to begin with, and serve's options. unrefused, where a case gives one,
// is run after each look at the Jobs card that finds no refusal.
type refusalBoot struct {
	fileRoots []string
	opts      serveOpts
	unrefused func()
}

// requireServeReportsARefusal boots serve over the catalog seed makes, with
// the integrity setting integrityYAML and each of changes made, in their order,
// once the catalog is there, and requires /api/jobs to carry the refusal kind
// want under kindKey, beside runningKey true, with a start. It returns the
// variants directory.
func requireServeReportsARefusal(t *testing.T, integrityYAML string, seed func(dataDir, variantsDir string),
	runningKey, kindKey, want string, changes ...func(*refusalBoot)) string {
	t.Helper()
	dir := t.TempDir()
	lib := filepath.Join(dir, "Music")
	if err := os.MkdirAll(lib, 0o755); err != nil {
		t.Fatal(err)
	}
	dataDir, variantsDir := filepath.Join(dir, "data"), filepath.Join(dir, "variants")
	seed(dataDir, variantsDir)

	admin := holdLoopback(t)
	cfgPath := filepath.Join(dir, "bridge.yaml")
	boot := refusalBoot{fileRoots: []string{lib}, opts: serveOpts{
		configPath: cfgPath, addrOverride: "127.0.0.1:0", adminListener: admin.ln,
	}}
	for _, change := range changes {
		change(&boot)
	}
	body := fmt.Sprintf("libraryRoots:\n  - %s\ndataDir: %s\nadminAddress: %s\n"+
		"upscale:\n    variantsDir: %s\nintegrity:\n    %s\n",
		strings.Join(boot.fileRoots, "\n  - "), dataDir, admin.addr, variantsDir, integrityYAML)
	if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	served := launchServe(t, func(ctx context.Context, stdout, stderr io.Writer) int {
		return runServe(ctx, boot.opts, stdout, stderr)
	})
	adminAddr := admin.addr
	waitForAdminReady(t, adminAddr, served.done, served.stderr)

	client := &http.Client{Timeout: 10 * time.Second}
	var last map[string]any
	// Until serve's waits give up (serveGiveUp), not a fixed bound: the
	// sweep's boot tick walks the tree and lists the catalog, which a
	// starved runner can take longer than any number chosen here (B63).
	giveUp := serveGiveUpTime(t)
	for {
		last = jobsMaintenanceOf(t, client, "http://"+adminAddr+"/api/jobs")
		if last[kindKey] != nil || (!giveUp.IsZero() && time.Now().After(giveUp)) {
			break
		}
		if boot.unrefused != nil {
			boot.unrefused()
		}
		time.Sleep(100 * time.Millisecond)
	}
	if last[runningKey] != true || last[kindKey] != want {
		t.Fatalf("the Jobs payload does not carry the sweep's %s refusal: %v\nstderr: %s\nserve's goroutines:\n%s",
			want, last, served.stderr.String(), serveStacks())
	}
	sinceKey := kindKey[:len(kindKey)-len("Refusal")] + "RefusingSince"
	if since, _ := last[sinceKey].(string); since == "" {
		t.Errorf("the refusal carries no start (%s): %v", sinceKey, last)
	}
	return variantsDir
}

// jobsMaintenanceOf GETs the admin's /api/jobs and returns its maintenance
// object as decoded JSON, so a key's absence stays visible.
func jobsMaintenanceOf(t *testing.T, client *http.Client, url string) map[string]any {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	var got struct {
		Maintenance map[string]any `json:"maintenance"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("decode %s: %v", url, err)
	}
	return got.Maintenance
}
