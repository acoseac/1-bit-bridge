package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/integrity"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/transcode"
)

// plantLibraryInVariants writes, all past the grace, one orphan with a
// rendition's name into variants, and into the library folder it returns, in
// variants too, two originals, the second named as a rendition is. No other
// root of these cases has the folder's name: a bridge takes no two of one name.
func plantLibraryInVariants(t *testing.T, variants string) (library string) {
	t.Helper()
	library = filepath.Join(variants, "Recordings")
	writeAgedFile(t, transcode.VariantSidecarPath(variants, "Artist/Gone/01.flac", gcIdentityVariant), time.Hour)
	writeAgedFile(t, filepath.Join(library, "01.flac"), time.Hour)
	writeAgedFile(t, filepath.Join(library, "02.flac.optimized-v2-44100-16.flac"), time.Hour)
	return library
}

// requireGCRefusedForLibrary is requireGCRefused for a run that named library.
func requireGCRefusedForLibrary(t *testing.T, code int, stderr, library, dir string, before map[string]string) {
	t.Helper()
	requireGCRefused(t, code, stderr, dir, before, "library root "+strconv.Quote(library))
}

// requireGCRefused fails the test unless a run answered exit code 1 and said
// each of why on stderr, and dir holds the files it held before, with their
// bytes.
func requireGCRefused(t *testing.T, code int, stderr, dir string, before map[string]string, why ...string) {
	t.Helper()
	for _, want := range append(why, "GC: refusing to run — ", "no row was removed") {
		if code != 1 || !strings.Contains(stderr, want) {
			t.Errorf("exit %d, want 1 and %q on stderr:\n%s", code, want, stderr)
		}
	}
	if after := filesBelow(t, dir); !maps.Equal(after, before) {
		t.Errorf("the run left %q, want %q with their bytes", slices.Sorted(maps.Keys(after)), slices.Sorted(maps.Keys(before)))
	}
}

// TestNoGCRunsWhileALibraryRootIsInTheVariantsDirectory — an original there
// has no row and may be named as a rendition is, and each of the three
// commands removed it. A refused run removes nothing at all: not the orphan,
// the row of a rendition that is missing, or an old render scratch. A root the
// settings file names counts where BRIDGE_LIBRARY_ROOTS replaces the file's
// list in the command too: a service can serve that folder already.
func TestNoGCRunsWhileALibraryRootIsInTheVariantsDirectory(t *testing.T) {
	for _, tc := range []struct {
		name     string
		run      func(context.Context, []string, io.Writer, io.Writer) int
		flags    []string
		variable bool // BRIDGE_LIBRARY_ROOTS is set, to another folder
	}{
		{name: "upscale", run: upscaleCmd},
		{name: "optimize", run: optimizeCmd},
		{name: "render", run: renderCmd},
		{name: "upscale with every override", run: upscaleCmd, flags: []string{"--allow-empty", "--allow-mass-delete", "--allow-mass-orphans", "--allow-partial-walk"}},
		{name: "upscale with the root in the file alone", run: upscaleCmd, variable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, dataDir := t.TempDir(), t.TempDir()
			variants, temp := filepath.Join(base, "transcoded"), filepath.Join(base, "tmp")
			library := plantLibraryInVariants(t, variants)
			writeAgedFile(t, filepath.Join(transcode.RenderScratchDir(temp), "job.stageA.sox"), 24*time.Hour)
			body := fmt.Sprintf("dataDir: %q\nlibraryRoots:\n    - %q\nupscale:\n    enabled: true\n    variantsDir: %q\n    tempDir: %q\n", dataDir, library, variants, temp)
			cfgPath := filepath.Join(base, "bridge.yaml")
			if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			store := openGCStore(t, manifest.DefaultDBPath(dataDir))
			gcSeedVariant(t, store, variants, "Artist/Present/01.flac", true)
			gcSeedVariant(t, store, variants, "Artist/Missing/01.flac", false)
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			if tc.variable {
				t.Setenv("BRIDGE_LIBRARY_ROOTS", filepath.Join(base, "Library"))
			}
			before := filesBelow(t, base)

			var stdout, stderr bytes.Buffer
			code := tc.run(context.Background(), append([]string{"--config", cfgPath, "--gc"}, tc.flags...), &stdout, &stderr)
			requireGCRefusedForLibrary(t, code, stderr.String(), library, base, before)
			gcRequireKept(t, openGCStore(t, manifest.DefaultDBPath(dataDir)), 2, stderr.String())
		})
	}
}

// TestAGCReadsTheSettingsAgainBeforeItUnlinks — the running console can add a
// library folder while the walk goes on, and the settings the command read at
// its start do not name it. Settings that do not read by the second question
// may name one too. With BRIDGE_LIBRARY_ROOTS set, the added folder is in the
// file and never in the roots the command loads.
func TestAGCReadsTheSettingsAgainBeforeItUnlinks(t *testing.T) {
	noYAML := func(path string) error { return os.WriteFile(path, []byte("libraryRoots: [\n"), 0o600) }
	for _, tc := range []struct {
		name     string
		run      func(context.Context, []string, io.Writer, io.Writer) int
		damage   func(path string) error // done to the settings in place of the added folder
		variable bool                    // BRIDGE_LIBRARY_ROOTS names the folder the settings start with
	}{
		{name: "upscale", run: upscaleCmd},
		{name: "optimize", run: optimizeCmd},
		{name: "render", run: renderCmd},
		{name: "upscale over settings that are no YAML", run: upscaleCmd, damage: noYAML},
		{name: "upscale over settings that are gone", run: upscaleCmd, damage: os.Remove},
		{name: "upscale with the roots in the environment", run: upscaleCmd, variable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gcClearDirHooks(t)
			base, dataDir := t.TempDir(), t.TempDir()
			variants, cfgPath := filepath.Join(base, "transcoded"), filepath.Join(base, "bridge.yaml")
			setRoots := func(roots ...string) error {
				body := fmt.Sprintf("dataDir: %q\nupscale:\n    enabled: true\n    variantsDir: %q\n    tempDir: %q\nlibraryRoots:\n",
					dataDir, variants, filepath.Join(base, "tmp"))
				for _, root := range roots {
					body += fmt.Sprintf("    - %q\n", root)
				}
				return os.WriteFile(cfgPath, []byte(body), 0o600)
			}
			library, elsewhere := plantLibraryInVariants(t, variants), filepath.Join(base, "Library")
			if err := setRoots(elsewhere); err != nil {
				t.Fatal(err)
			}
			if tc.variable {
				t.Setenv("BRIDGE_LIBRARY_ROOTS", elsewhere)
			}
			store := openGCStore(t, manifest.DefaultDBPath(dataDir))
			gcSeedVariant(t, store, variants, "Artist/Present/01.flac", true)
			gcSeedVariant(t, store, variants, "Artist/Missing/01.flac", false)
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			why, change := "library root "+strconv.Quote(library), func() error { return setRoots(elsewhere, library) }
			if tc.damage != nil {
				why, change = "cannot read the settings again", func() error { return tc.damage(cfgPath) }
			}
			gcBeforeForwardSweep = func() {
				if err := change(); err != nil {
					t.Error(err)
				}
			}
			before := filesBelow(t, variants)

			var stdout, stderr bytes.Buffer
			code := tc.run(context.Background(), []string{"--config", cfgPath, "--gc"}, &stdout, &stderr)
			requireGCRefused(t, code, stderr.String(), variants, before, why, "No rendition file was unlinked")
			gcRequireKept(t, openGCStore(t, manifest.DefaultDBPath(dataDir)), 2, stderr.String())
		})
	}
}

// TestTheLibraryLayoutHoldsTheRootsTheFileNames — each of `--gc`'s and the
// background sweep's readings holds the roots in effect and the ones the
// settings file names itself, which BRIDGE_LIBRARY_ROOTS keeps out of the
// loaded settings: each made absolute as the loader makes it, from the file's
// folder, however the file is named. A file the loader refuses for a setting's
// value names its roots all the same. One that did not read, does not decode or
// holds nothing is an error, which quotes no value of it.
func TestTheLibraryLayoutHoldsTheRootsTheFileNames(t *testing.T) {
	folder, err := filepath.Abs("conf") // nothing is read from it
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	music, more := filepath.Join(base, "Music"), filepath.Join(base, "More")
	naming := func(root string) string { return fmt.Sprintf("libraryRoots:\n    - %q\n", root) }

	const secret = "made-up-secret"
	invalid := naming(more) + "integrity:\n    variantSweepMaxDeletePercent: 500\n"
	if _, err := config.LoadBytes(filepath.Join(base, "bridge.yaml"), []byte(invalid)); err == nil {
		t.Fatalf("the loader takes %q, so its row shows nothing", invalid)
	}
	quoted := "tailscale:\n    authKey: *" + secret + "\n" // unquoted, a leading * names an anchor
	if err := config.DecodeFile([]byte(quoted), &config.Config{}); err == nil || !strings.Contains(err.Error(), secret) {
		t.Fatalf("the decoder says %v and quotes no value of %q, so its row shows nothing", err, quoted)
	}
	for _, tc := range []struct {
		name   string
		effect []string // the roots in effect
		file   string   // the settings file's text
		read   error    // what reading it met
		want   []string // roots the answer must hold; nil where it must be an error
	}{
		{"the roots in effect, the file naming another", []string{music}, naming(more), nil, []string{music}},
		{"the file's own", nil, naming(more), nil, []string{more}},
		{"both", []string{music}, naming(more), nil, []string{music, more}},
		{"a root relative to the file's folder", nil, naming("Music"), nil, []string{filepath.Join(folder, "Music")}},
		{"a file the loader refuses for a value", []string{music}, invalid, nil, []string{music, more}},
		{"an empty file", []string{music}, "", nil, nil},
		{"a file of comments alone", []string{music}, "# libraryRoots:\n#     - /Music\n", nil, nil},
		{"a file that does not decode", []string{music}, "libraryRoots: [\n", nil, nil},
		{"a file that does not decode at a secret", []string{music}, quoted, nil, nil},
		{"a file that did not read", []string{music}, naming(more), fs.ErrPermission, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{LibraryRoots: tc.effect, DataDir: filepath.Join(base, "data")}
			got, err := libraryLayoutIn(cfg, filepath.Join("conf", "bridge.yaml"), []byte(tc.file), tc.read)
			if (err != nil) != (tc.want == nil) || !errors.Is(err, tc.read) && tc.read != nil {
				t.Fatalf("the answer is %+v, %v; want an error: %v (%v)", got, err, tc.want == nil, tc.read)
			}
			if err != nil && strings.Contains(err.Error(), secret) {
				t.Errorf("the error quotes the file's value: %v", err)
			}
			if err == nil && got.DataDir != cfg.DataDir {
				t.Errorf("the data directory is %q, want %q", got.DataDir, cfg.DataDir)
			}
			for _, root := range tc.want {
				if !slices.Contains(got.Roots, root) {
					t.Errorf("the roots are %q, and %q is not in them", got.Roots, root)
				}
			}
		})
	}
}

// addFolder publishes settings with a further library folder, as a save of the
// console's does: a snapshot of their own, the one before it left as it was.
func addFolder(live *config.RuntimeConfig, folder string) {
	next := live.Clone()
	next.LibraryRoots = append(next.LibraryRoots, folder)
	live.Store(next)
}

// askTheSweepsLayout asks sweepLibraryLayout as serve's sweep does, live
// answering the settings in effect, and fails the case unless it looks at those
// once.
func askTheSweepsLayout(t *testing.T, live func() *config.Config, name string, boot config.BootFile, read func(string) ([]byte, error)) (integrity.LibraryLayout, error) {
	t.Helper()
	looks := 0
	look := func() *config.Config {
		looks++
		return live()
	}
	layout, err := sweepLibraryLayout(look, name, boot, read)
	if looks != 1 {
		t.Errorf("it looked at the settings in effect %d times, want once", looks)
	}
	return layout, err
}

// TestTheSweepsLayoutIsOfTheFileTheBridgeStartedWith — serve was given a link,
// or the settings file itself where a row says so, and each row changes what
// that name opens, the file or the settings in effect: before the background
// sweep's question, while it reads, or as it asks for the settings in effect
// (backlog B1669). It reads the file of the boot, never what the name opens by
// then, but where the boot could tell of no file. A save that put a new file in
// that one's place is read as such, and a relative folder is in the directory
// of the name serve was given, where the loader has it. The console writes a
// folder into the file before it publishes the settings, so one that it adds
// once the file has been read is in the settings in effect alone, which are
// asked for last. Wherever the folders the settings name cannot be told, the
// error says what is wrong and what to do about it, which is no bare restart,
// and the folders that can be told come with it: those in effect, and the
// file's where it decodes.
func TestTheSweepsLayoutIsOfTheFileTheBridgeStartedWith(t *testing.T) {
	const ( // the errors' words
		repointed = "now opens another file than the one this bridge started with, or none: point it back"
		nowhere   = "no longer leads to the file this bridge started with ("
		unknown   = "could not tell which file the settings name"
		before    = "names every folder that holds recordings of yours before you restart the bridge"
		unread    = "the settings file cannot be read ("
		readable  = "): make it readable"
		invalid   = "the settings file is not valid ("
		mend      = "): mend what it holds"
		gone      = "is gone: put it back"

		first, cut = "libraryRoots: [Recordings]\n", "libraryRoots: [\n" // the first file's text, and one that does not decode
	)
	type files struct {
		link, first, second string
		live                *config.RuntimeConfig // the settings in effect
	}
	leadTo := func(f files, target string) error { return errors.Join(os.Remove(f.link), os.Symlink(target, f.link)) }
	repoint := func(f files) error { return leadTo(f, f.second) }
	remove := func(f files) error { return os.Remove(f.first) }
	write := func(text string) func(files) error {
		return func(f files) error { return os.WriteFile(f.first, []byte(text), 0o600) }
	}
	for _, tc := range []struct {
		name             string
		earlier, reading func(files) error // done before the question, and once the file has been read
		asked            func(files) error // done as the settings in effect are asked for
		direct           bool              // serve was given the first file itself and no link
		noFile           bool              // the boot resolved the name to no file
		folder           string            // the settings file's, in the answer
		says             []string          // the words above that the error holds, in their order; none where it answers without one
	}{
		{name: "the link as it was", folder: "Recordings"},
		{name: "a save in the file's place", earlier: func(f files) error { return os.Rename(f.second, f.first) }, folder: "Elsewhere"},
		{name: "a folder added during the read", reading: func(f files) error { addFolder(f.live, f.first+".added"); return nil }, folder: "Recordings"},
		{name: "the file gone during the read", direct: true, reading: remove, folder: "Recordings", says: []string{gone}},
		{name: "the file put back as the settings in effect are asked for", direct: true, reading: remove, asked: write(first),
			folder: "Recordings", says: []string{gone}},
		{name: "a directory in the file's place during the read", direct: true,
			reading: func(f files) error { return errors.Join(os.Remove(f.first), os.Mkdir(f.first, 0o755)) },
			folder:  "Recordings", says: []string{gone}},
		{name: "the name repointed", earlier: repoint, folder: "Recordings", says: []string{repointed, before}},
		{name: "the name repointed during the read", reading: repoint, folder: "Recordings", says: []string{repointed, before}},
		{name: "the name pointed back as the settings in effect are asked for", reading: repoint,
			asked: func(f files) error { return leadTo(f, f.first) }, folder: "Recordings", says: []string{repointed, before}},
		{name: "the name gone", earlier: func(f files) error { return os.Remove(f.link) }, folder: "Recordings", says: []string{repointed, before}},
		{name: "a link that leads nowhere", earlier: func(f files) error { return leadTo(f, f.second+".gone") },
			folder: "Recordings", says: []string{nowhere, before}},
		{name: "the file gone", earlier: remove, says: []string{unread, readable}},
		{name: "a file that does not decode", earlier: write(cut), says: []string{invalid, mend}},
		{name: "an empty file", earlier: write(""), says: []string{invalid, mend}},
		{name: "a boot that resolved no file", noFile: true, folder: "Recordings", says: []string{unknown, before}},
		{name: "a boot that resolved no file, over one that does not decode", noFile: true, earlier: write(cut),
			says: []string{unknown, before, invalid, mend}},
		{name: "a boot that resolved no file, where none is", noFile: true, earlier: remove, says: []string{unknown, before, unread, readable}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			links, kept := filepath.Join(base, "links"), filepath.Join(base, "files")
			live := config.NewRuntimeConfig(&config.Config{LibraryRoots: []string{filepath.Join(base, "Music")}, DataDir: filepath.Join(base, "data")})
			f := files{filepath.Join(links, "settings.yaml"), filepath.Join(kept, "bridge.yaml"), filepath.Join(kept, "second.yaml"), live}
			if err := errors.Join(os.Mkdir(links, 0o755), os.Mkdir(kept, 0o755), write(first)(f),
				os.WriteFile(f.second, []byte("libraryRoots: [Elsewhere]\n"), 0o600)); err != nil {
				t.Fatal(err)
			}
			name := f.first
			if !tc.direct {
				symlinkOrSkip(t, f.first, f.link)
				name = f.link
			}
			_, _, boot, err := config.LoadFileAt(name)
			started, known := boot.File()
			if err != nil || !known || started == f.link {
				t.Fatalf("the boot read %q (known: %v), %v; want the first file", started, known, err)
			}
			if tc.noFile {
				boot, started = config.BootFile{}, name
			}
			do := func(change func(files) error) {
				if change != nil {
					if err := change(f); err != nil {
						t.Fatal(err)
					}
				}
			}

			do(tc.earlier)
			inEffect := func() *config.Config {
				do(tc.asked)
				return live.Load()
			}
			var reads []string
			got, err := askTheSweepsLayout(t, inEffect, name, boot, func(path string) ([]byte, error) {
				reads = append(reads, path)
				raw, err := config.ReadConfigBytes(path)
				do(tc.reading)
				if now, err := config.ResolveFile(name); tc.direct && (err != nil || now != started) {
					t.Errorf("the name leads to %q, %v by then, want %q still: it is refused for that, so this row shows nothing", now, err, started)
				}
				return raw, err
			})

			if !slices.Equal(reads, []string{started}) {
				t.Errorf("it read %q, want %q alone", reads, started)
			}
			want, dataDir := live.Load().LibraryRoots, live.Load().DataDir // as they are by the end
			if tc.folder != "" {
				want = append([]string{filepath.Join(filepath.Dir(name), tc.folder)}, want...)
			}
			if !slices.Equal(got.Roots, want) || got.DataDir != dataDir {
				t.Errorf("the answer is %+v, want the roots %q and the data directory %q", got, want, dataDir)
			}
			var says []string
			for _, words := range []string{repointed, nowhere, unknown, before, unread, readable, invalid, mend, gone} {
				if err != nil && strings.Contains(err.Error(), words) {
					says = append(says, words)
				}
			}
			if (err == nil) != (tc.says == nil) || !slices.Equal(says, tc.says) {
				t.Errorf("the error is %v, which says %q of the words above; want %q", err, says, tc.says)
			}
		})
	}
}

// tellingLister is a catalog that says when the sweep lists it.
type tellingLister struct {
	integrity.SidecarLister
	listed func()
}

func (l tellingLister) AllVariants(ctx context.Context) ([]integrity.VariantSnapshot, error) {
	l.listed()
	return l.SidecarLister.AllVariants(ctx)
}

// TestTheSweepKeepsAFolderAddedWhileItAsksAgain — the sweep asks where the
// library lies a second time right before its unlinks. The console adds a folder
// in the variants directory while that question reads the settings file, and the
// bridge serves it by the time the question is answered. The sweep had looked at
// the settings in effect before the read, found the folder in neither place and
// removed the originals in it (backlog B1669).
func TestTheSweepKeepsAFolderAddedWhileItAsksAgain(t *testing.T) {
	base := t.TempDir()
	dataDir, variants, name := filepath.Join(base, "data"), filepath.Join(base, "variants"), filepath.Join(base, "bridge.yaml")
	seedVariantCatalog(t, dataDir, variants, 2, 0)
	rendered := len(filesBelow(t, variants))
	added := plantLibraryInVariants(t, variants)
	files := filesBelow(t, variants)
	requireASweepWouldTakeTheOrphans(t, files, 2, rendered)

	if err := os.WriteFile(name, []byte("libraryRoots: [Music]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, _, boot, err := config.LoadFileAt(name)
	if err != nil {
		t.Fatal(err)
	}
	live := config.NewRuntimeConfig(cfg)
	catalog := &integritySidecarListerAdapter{store: openGCStore(t, manifest.DefaultDBPath(dataDir))}

	var steps []string // the tick's, in their order; read once it has ended
	sweep := integrity.NewOrphanSidecarSweeper(tellingLister{catalog, func() { steps = append(steps, "list") }},
		func() string { return variants }, time.Hour, config.DefaultVariantSweepMaxDeletePercent)
	sweep.SetLibraryLayout(func() (integrity.LibraryLayout, error) {
		return askTheSweepsLayout(t, live.Load, name, boot, func(file string) ([]byte, error) {
			raw, err := config.ReadConfigBytes(file)
			if slices.Contains(steps, "list") {
				addFolder(live, added)
			}
			steps = append(steps, "read")
			return raw, err
		})
	})
	ticked := make(chan struct{})
	sweep.SetOnTickComplete(func(int) { close(ticked) })
	stop := sweep.Start(t.Context())
	t.Cleanup(stop) // before the store closes
	select {
	case <-ticked:
	case <-serveGiveUp(t):
		t.Fatal("the sweep's first tick did not end")
	}
	stop()

	if want := []string{"read", "list", "read"}; !slices.Equal(steps, want) {
		t.Errorf("the tick's steps were %q, want %q", steps, want)
	}
	if got := sweep.Status(); got.Refusing != integrity.OrphanRefusalLibraryRoot {
		t.Errorf("the sweep refuses as %q, want %q", got.Refusing, integrity.OrphanRefusalLibraryRoot)
	}
	requireKeptBelow(t, variants, files, "the sweep's first tick")
}

// TestAGCAsksTheLateOverlapQuestionOfTheTreeItWalked — the unlinks go to the
// tree the walk visited, so a root in that tree refuses them wherever the
// variants link leads by then. The link leads to "b" as the run starts and
// takes its directory's identity, to "a", which holds the library, for the
// walk alone, and to "b" again before that identity is asked: led from "a" to
// "b" there and nowhere else, the changed identity would refuse the run
// first. Read again, the settings name no library folder any more, and the
// one they named at the start refuses the run still.
func TestAGCAsksTheLateOverlapQuestionOfTheTreeItWalked(t *testing.T) {
	gcClearDirHooks(t)
	base := t.TempDir()
	a, b, link := filepath.Join(base, "a"), filepath.Join(base, "b"), filepath.Join(base, "transcoded")
	library := plantLibraryInVariants(t, a)
	leadTo := func(dir string) {
		_ = os.Remove(link)
		if err := os.Symlink(dir, link); err != nil {
			t.Skipf("symlink: %v", err)
		}
	}
	store := gcIdentityStore(t)
	for _, dir := range []string{a, b} { // the one row's rendition, in both
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		leadTo(dir)
		gcSeedVariant(t, store, link, "Artist/Present/01.flac", true)
	}
	gcAfterClassifiedRow = func(string, integrity.SidecarVerdict) { leadTo(a) }
	gcBeforeForwardSweep = func() { leadTo(b) }
	before := filesBelow(t, base)

	var stdout, stderr bytes.Buffer
	code := runGC(context.Background(), &stdout, &stderr, store, link, t.TempDir(), gcOptions{maxDeletePercent: 20,
		library:    integrity.LibraryLayout{Roots: []string{library}, DataDir: t.TempDir()},
		libraryNow: func() (integrity.LibraryLayout, error) { return integrity.LibraryLayout{}, nil }})
	requireGCRefusedForLibrary(t, code, stderr.String(), library, base, before)
	gcRequireKept(t, store, 1, stderr.String())
}

// TestServesOrphanSweepIsGivenTheLibraryLayout reads main.go: runServe gives
// the orphan sweep it starts, before the start, a layout made anew at each
// question, of the file its boot read was of as that file reads by then, and of
// the live config, which it hands over as what loads it, for a look after that
// read (sweepLibraryLayout), the error beside it included. A sweep with no
// layout asks nothing and refuses nothing, one of the live config alone misses
// a folder that only the file names, and one of a live config loaded for it
// before the read misses a folder added during the read (backlog B1669).
func TestServesOrphanSweepIsGivenTheLibraryLayout(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	serve := topLevelFuncNamed(f, "runServe")
	if serve == nil {
		t.Fatal("main.go has no runServe")
	}
	var calls []string  // the sweep's methods, in the order runServe calls them
	var layout []string // the statements of the function given for the layout
	ast.Inspect(serve.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && isIdent(sel.X, "orphanSweeper") {
			calls = append(calls, sel.Sel.Name)
			for _, arg := range call.Args {
				if fn, ok := arg.(*ast.FuncLit); ok {
					for _, stmt := range fn.Body.List {
						layout = append(layout, sourceOf(t, fset, stmt))
					}
				}
			}
		}
		return true
	})
	if want := []string{"SetLibraryLayout", "Start"}; !slices.Equal(calls, want) {
		t.Errorf("runServe calls %v on its orphan sweep, want %v", calls, want)
	}
	if want := []string{
		"return sweepLibraryLayout(liveCfg, *configPath, cfgBootFile, config.ReadConfigBytes)",
	}; !slices.Equal(layout, want) {
		t.Errorf("the layout it gives is made by %q, want %q", layout, want)
	}
}
