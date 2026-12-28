package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// The refusal of a folder that is, or holds, one of the bridge's own output
// folders, whole: it names the setting and what to do, and no path. The
// console answers with the same words.
const (
	holdsCopiesRefusal = "this folder is, or holds, the folder for converted files (upscale.variantsDir), and the bridge would not start with it in the library: choose another folder, or first set upscale.variantsDir to a folder outside this one, wherever it is set. A running bridge takes a change made in bridge.yaml or in a BRIDGE_* variable only when it restarts"
	holdsRenderRefusal = "this folder is, or holds, the folder the bridge renders in (upscale.tempDir), and the bridge would not start with it in the library: choose another folder, or first set upscale.tempDir to a folder outside this one, wherever it is set. A running bridge takes a change made in bridge.yaml or in a BRIDGE_* variable only when it restarts"
)

// keptCopyID is the variant id of a stoppedLibrary's converted copy.
const keptCopyID = "upscaled-v2-176400-24"

// stoppedLibrary is a bridge that is not running: its config, and an index
// that holds one track, the date it was first indexed, and one converted copy
// with its file. An add that is refused leaves all of it as it was.
type stoppedLibrary struct {
	cfgPath string
	dataDir string
	saved   []byte    // the config's bytes before the add
	track   string    // the indexed track's path
	dated   time.Time // when it was first indexed
	copied  string    // the converted copy's file
}

// stopLibrary makes a stoppedLibrary over the folders library, each below
// base, with settings appended to its config.
func stopLibrary(t *testing.T, base string, library []string, settings string) *stoppedLibrary {
	t.Helper()
	mkdirsUnder(t, base, append([]string{"kept"}, library...)...)
	lib := &stoppedLibrary{
		track:  "Artist/Album/song.flac",
		copied: filepath.Join(base, "kept", "song.flac"),
	}
	if len(library) > 1 {
		lib.track = library[0] + "/" + lib.track
	}
	var roots []string
	for _, name := range library {
		roots = append(roots, filepath.Join(base, name))
	}
	lib.cfgPath, lib.dataDir = lockTestConfig(t, roots, settings)
	lib.saved = readBytes(t, lib.cfgPath)
	if err := os.WriteFile(lib.copied, []byte("a converted copy"), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	store, err := manifest.OpenStore(manifest.DefaultDBPath(lib.dataDir))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.UpsertTrack(ctx, &manifest.Track{Path: lib.track, Size: 1, ModTime: time.Unix(1, 0)}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertVariant(ctx, manifest.VariantRow{
		SourcePath: lib.track, VariantID: keptCopyID, SidecarPath: lib.copied,
		Format: "FLAC", SampleRate: 176400, BitsPerSample: 24, SizeBytes: 16,
		SourceMTimeNS: time.Unix(1, 0).UnixNano(), SourceSize: 1, CreatedAt: 1,
	}); err != nil {
		t.Fatal(err)
	}
	track, err := store.GetTrack(ctx, lib.track)
	if err != nil || track == nil || track.FirstIndexedAt == nil {
		t.Fatalf("the fixture's track reads %+v (%v), want one with the date it was first indexed", track, err)
	}
	lib.dated = *track.FirstIndexedAt
	return lib
}

// requireAddRefused adds folder to the stopped bridge on env and requires the
// refusal in the words refusal and nothing beside them, the config's bytes as
// they were, a config that still loads, and the index as it was.
func (lib *stoppedLibrary) requireAddRefused(t *testing.T, env libraryEnv, folder, refusal string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := runLibrary(context.Background(), []string{"add", "--config", lib.cfgPath, folder}, env, &out, &errOut)
	if code != 1 || out.Len() != 0 || errOut.String() != "library add: "+refusal+"\n" {
		t.Errorf("library add: exit %d, stdout %q, stderr %q; want exit 1, nothing on stdout and the refusal alone on stderr: %q",
			code, out.String(), errOut.String(), refusal)
	}
	if now := readBytes(t, lib.cfgPath); !bytes.Equal(now, lib.saved) {
		t.Errorf("the refused add changed the config:\n%s\nwant it as it was:\n%s", now, lib.saved)
	}
	if _, err := config.Load(lib.cfgPath); err != nil {
		t.Errorf("the config after the refused add does not load: %v", err)
	}
	lib.requireIndexKept(t)
}

// requireIndexKept requires the track, the date it was first indexed, and the
// converted copy's row and file as stopLibrary made them.
func (lib *stoppedLibrary) requireIndexKept(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	store, err := manifest.OpenStore(manifest.DefaultDBPath(lib.dataDir))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	track, err := store.GetTrack(ctx, lib.track)
	switch {
	case err != nil:
		t.Fatal(err)
	case track == nil:
		t.Error("the refused add deleted the indexed track")
	case track.FirstIndexedAt == nil || !track.FirstIndexedAt.Equal(lib.dated):
		t.Errorf("the track was first indexed at %v after the refused add, want %v", track.FirstIndexedAt, lib.dated)
	}
	variant, err := store.GetVariant(ctx, lib.track, keptCopyID)
	switch {
	case err != nil:
		t.Fatal(err)
	case variant == nil:
		t.Error("the refused add deleted the converted copy's row")
	case variant.SidecarPath != lib.copied:
		t.Errorf("the converted copy's row names %s after the refused add, want %s", variant.SidecarPath, lib.copied)
	}
	if _, err := os.Stat(lib.copied); err != nil {
		t.Errorf("the converted copy's file after the refused add: %v", err)
	}
}

// requireAdded adds folder to the stopped bridge and requires a saved config
// that loads and names it.
func (lib *stoppedLibrary) requireAdded(t *testing.T, folder string) {
	t.Helper()
	if code, out := runLibraryCapture(libraryEnv{}, "add", "--config", lib.cfgPath, folder); code != 0 {
		t.Fatalf("library add: exit %d\n%s", code, out)
	}
	cfg, err := config.Load(lib.cfgPath)
	if err != nil {
		t.Fatalf("the config after the add does not load: %v", err)
	}
	if !slices.Contains(cfg.LibraryRoots, folder) {
		t.Errorf("the config after the add names %q, want %s among them", cfg.LibraryRoots, folder)
	}
}

// TestOfflineLibraryAddRefusesAFolderThatHoldsAnOutputFolder: `bridge library
// add` to a bridge that is not running refuses a folder that is, or holds,
// upscale.variantsDir or upscale.tempDir, before it changes anything (backlog
// B1865). It said the folder was added, and left a config the bridge would not
// start on; the second folder had deleted the index and the converted copies
// before that.
func TestOfflineLibraryAddRefusesAFolderThatHoldsAnOutputFolder(t *testing.T) {
	const publicBridge = "deployment:\n  mode: public\n  adminTLSTerminatedByProxy: true\nautocert:\n  domain: bridge.example.com\n"
	for _, tc := range []struct {
		name     string
		library  []string // the library's folders before the add
		settings string   // the config's other settings
		key      string   // the output folder's setting, under upscale
		output   string   // the output folder
		notThere bool     // the output folder is not there yet, only its parent
		variable string   // the folder BRIDGE_UPSCALE_VARIANTS_DIR names in place of it
		link     string   // a link that leads to the output folder's parent
		add      string   // the folder added
		refusal  string
	}{
		{name: "second folder, variantsDir", library: []string{"Music"}, key: "variantsDir",
			output: "audio/copies", add: "audio", refusal: holdsCopiesRefusal},
		{name: "second folder, tempDir", library: []string{"Music"}, key: "tempDir",
			output: "audio/render", add: "audio", refusal: holdsRenderRefusal},
		{name: "third folder", library: []string{"Music", "Jazz"}, key: "variantsDir",
			output: "audio/copies", add: "audio", refusal: holdsCopiesRefusal},
		{name: "first folder of a public bridge", settings: publicBridge, key: "variantsDir",
			output: "audio/copies", add: "audio", refusal: holdsCopiesRefusal},
		{name: "the output folder itself", library: []string{"Music"}, key: "variantsDir",
			output: "audio/copies", add: "audio/copies", refusal: holdsCopiesRefusal},
		{name: "a link to its parent", library: []string{"Music"}, key: "variantsDir",
			output: "audio/copies", link: "shelf", add: "shelf", refusal: holdsCopiesRefusal},
		{name: "not there yet", library: []string{"Music"}, key: "variantsDir",
			output: "audio/copies", notThere: true, add: "audio", refusal: holdsCopiesRefusal},
		{name: "a variable's folder", library: []string{"Music"}, key: "variantsDir",
			output: "other/copies", variable: "audio/copies", add: "audio", refusal: holdsCopiesRefusal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			mkdirsUnder(t, base, path.Dir(tc.output))
			if !tc.notThere {
				mkdirsUnder(t, base, tc.output)
			}
			output := filepath.Join(base, filepath.FromSlash(tc.output))
			if tc.variable != "" {
				mkdirsUnder(t, base, tc.variable)
				t.Setenv("BRIDGE_UPSCALE_VARIANTS_DIR", filepath.Join(base, filepath.FromSlash(tc.variable)))
			}
			if tc.link != "" {
				linkCacheDirOrSkip(t, filepath.Dir(output), filepath.Join(base, tc.link))
			}
			lib := stopLibrary(t, base, tc.library, tc.settings+fmt.Sprintf("upscale:\n  %s: '%s'\n", tc.key, output))
			lib.requireAddRefused(t, libraryEnv{}, filepath.Join(base, filepath.FromSlash(tc.add)), tc.refusal)
		})
	}
}

// TestOfflineLibraryAddRefusesAnOutputFolderSavedAfterItsFirstRead: another
// writer moves the folder for converted files into the folder being added,
// between the command's first read of the config and its turn. The add is
// refused, that writer's bytes stay, and the index is untouched: the command
// asks the config its turn read (backlog B1865).
func TestOfflineLibraryAddRefusesAnOutputFolderSavedAfterItsFirstRead(t *testing.T) {
	base := t.TempDir()
	mkdirsUnder(t, base, "audio/copies")
	lib := stopLibrary(t, base, []string{"Music"}, "")
	copies := filepath.Join(base, "audio", "copies")
	before := lib.saved
	env := libraryEnv{beforeLock: func() {
		if err := config.Edit(lib.cfgPath, func(cfg *config.Config) (bool, error) {
			cfg.Upscale.VariantsDir = copies
			return true, nil
		}); err != nil {
			t.Fatal(err)
		}
		lib.saved = readBytes(t, lib.cfgPath)
	}}
	lib.requireAddRefused(t, env, filepath.Join(base, "audio"), holdsCopiesRefusal)
	if bytes.Equal(lib.saved, before) {
		t.Error("the other writer's save never came, so the add's turn read nothing new")
	}
}

// TestOfflineLibraryAddTakesAFolderBesideTheOutputFolders: an output folder
// lies in the folder being added only as a folder does, so a name that begins
// the same is a neighbour; and a setting left empty refuses nothing, though
// its default lies in the data directory, which the scan leaves out (backlog
// B1865).
func TestOfflineLibraryAddTakesAFolderBesideTheOutputFolders(t *testing.T) {
	t.Run("a name that begins the same", func(t *testing.T) {
		base := t.TempDir()
		mkdirsUnder(t, base, "Music", "Music2/copies", "Music2/render")
		lib := stopLibrary(t, base, []string{"Jazz"}, fmt.Sprintf("upscale:\n  variantsDir: '%s'\n  tempDir: '%s'\n",
			filepath.Join(base, "Music2", "copies"), filepath.Join(base, "Music2", "render")))
		lib.requireAdded(t, filepath.Join(base, "Music"))
	})
	t.Run("the data directory's parent, nothing set", func(t *testing.T) {
		lib := stopLibrary(t, t.TempDir(), []string{"Jazz"}, "")
		lib.requireAdded(t, filepath.Dir(lib.dataDir))
	})
}
