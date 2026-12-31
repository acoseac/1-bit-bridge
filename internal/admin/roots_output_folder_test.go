package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// The refusal of a folder that is, or holds, one of the bridge's own output
// folders, whole: it names the setting and what to do, and no path. `bridge
// library add` prints the same words.
const (
	holdsCopiesRefusal = "this folder is, or holds, the folder for converted files (upscale.variantsDir), and the bridge would not start with it in the library: choose another folder, or first set upscale.variantsDir to a folder outside this one, wherever it is set. A running bridge takes a change made in bridge.yaml or in a BRIDGE_* variable only when it restarts"
	holdsRenderRefusal = "this folder is, or holds, the folder the bridge renders in (upscale.tempDir), and the bridge would not start with it in the library: choose another folder, or first set upscale.tempDir to a folder outside this one, wherever it is set. A running bridge takes a change made in bridge.yaml or in a BRIDGE_* variable only when it restarts"
)

// servedSince is when a servedLibrary's track was first indexed.
var servedSince = time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)

// servedLibrary is a running bridge as its console holds it: the settings it
// runs on and their file, and an index that holds one track, the date it was
// first indexed, and one converted copy with its file. An add that is refused
// leaves all of it as it was.
type servedLibrary struct {
	srv     *Server
	base    string // where the library's folders lie
	dataDir string
	cfgPath string
	track   string // the indexed track's path
	copied  string // the converted copy's file
}

// serveLibrary makes a servedLibrary over the folders named.
func serveLibrary(t *testing.T, names ...string) *servedLibrary {
	t.Helper()
	srv, cfg, cfgPath := newTestServer(t)
	lib := &servedLibrary{srv: srv, base: t.TempDir(), dataDir: cfg.DataDir, cfgPath: cfgPath, track: singleRootSong}
	if len(names) > 1 {
		lib.track = names[0] + "/" + singleRootSong
	}
	var roots []string
	for _, name := range names {
		roots = append(roots, lib.folder(t, name))
	}
	holdRootsInTheConsole(t, srv, roots...)
	srv.deps.Resolver.SetRoots(roots)
	writeStubTrack(t, filepath.Join(roots[0], "Artist", "Album"))
	if err := srv.deps.Manifest.UpsertTrack(t.Context(), &manifest.Track{
		Path: lib.track, Size: 14, ModTime: servedSince,
	}); err != nil {
		t.Fatal(err)
	}
	stampFirstIndexed(t, lib.dataDir, lib.track, servedSince)
	lib.copied = seedRendition(t, srv, lib.dataDir, lib.track)
	recordBootRead(t, srv, cfgPath)
	return lib
}

// folder makes the folder name, a slash-separated path below the folder the
// library's folders lie in, and returns where it is.
func (lib *servedLibrary) folder(t *testing.T, name string) string {
	t.Helper()
	dir := filepath.Join(lib.base, filepath.FromSlash(name))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// change saves a change of the settings the bridge runs on, as a route of its
// console does.
func (lib *servedLibrary) change(t *testing.T, set func(*config.Config)) {
	t.Helper()
	if err := lib.srv.deps.CfgHolder.Update(lib.cfgPath, func(c *config.Config) error {
		set(c)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// startWith makes the bridge one that was started with
// BRIDGE_UPSCALE_VARIANTS_DIR set to value, which names the folder copies: its
// console holds the settings that start loads from the file, and the file as
// it read it, as serve does.
func (lib *servedLibrary) startWith(t *testing.T, value, copies string) {
	t.Helper()
	t.Setenv("BRIDGE_UPSCALE_VARIANTS_DIR", value)
	cfg, raw, file, err := config.LoadFileAt(lib.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Upscale.VariantsDir != copies {
		t.Fatalf("a start with the variable %q puts converted files into %s, want %s", value, cfg.Upscale.VariantsDir, copies)
	}
	lib.srv.deps.CfgHolder.Store(cfg)
	lib.srv.deps.CfgHolder.RecordFile(file, raw)
}

// moveCopies has the console move the folder for converted files to copies: the
// running bridge puts them there from now on, and its next start puts them into
// atStart, the folder its variable names.
func (lib *servedLibrary) moveCopies(t *testing.T, copies, atStart string) {
	t.Helper()
	if code := doJSON(t, lib.srv.Handler(), http.MethodPost, "/api/upscale/variants-dir",
		map[string]string{"path": copies}, nil); code != http.StatusOK {
		t.Fatalf("the console's change of the folder for converted files answered %d, want 200", code)
	}
	if now := lib.srv.deps.CfgHolder.Load().Upscale.VariantsDir; now != copies {
		t.Fatalf("the running bridge puts converted files into %s after the console's change, want %s", now, copies)
	}
	next, err := config.Load(lib.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if next.Upscale.VariantsDir != atStart {
		t.Fatalf("the next start puts converted files into %s after the console's change, want %s", next.Upscale.VariantsDir, atStart)
	}
}

// add asks the console to add folder and returns its answer. It ends no test,
// so another goroutine may call it.
func (lib *servedLibrary) add(folder string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]string{"path": folder})
	req := httptest.NewRequest(http.MethodPost, "/api/roots", bytes.NewReader(body))
	req.RemoteAddr = "127.0.0.1:54321"
	req.Host = testConsoleHost
	req.Header.Set("content-type", "application/json")
	answer := httptest.NewRecorder()
	lib.srv.Handler().ServeHTTP(answer, req)
	return answer
}

// folders is the library's folders as each part of the running bridge holds
// them.
func (lib *servedLibrary) folders() map[string][]string {
	return map[string][]string{
		"settings": lib.srv.deps.CfgHolder.Load().LibraryRoots,
		"scanner":  lib.srv.deps.Scanner.Roots(),
		"resolver": lib.srv.deps.Resolver.Roots(),
	}
}

// requireRefused requires answer to refuse an add in the words refusal, 409
// holds-output-folder and nothing beside them, and the bridge to be as it was:
// folders as each part of it held them, saved the settings file's bytes, which
// still load, and the index with its track, its date and its converted copy.
func (lib *servedLibrary) requireRefused(t *testing.T, answer *httptest.ResponseRecorder, refusal string,
	folders map[string][]string, saved []byte) {
	t.Helper()
	var got any
	if err := json.Unmarshal(answer.Body.Bytes(), &got); err != nil {
		t.Errorf("the add's answer does not decode: %v", err)
	}
	want := map[string]any{"error": "holds-output-folder", "message": refusal}
	if answer.Code != http.StatusConflict || !reflect.DeepEqual(got, any(want)) {
		t.Errorf("the add answered %d %v, want 409 %v", answer.Code, got, want)
	}
	lib.requireAsItWas(t, folders, saved)
}

// requireAsItWas requires the bridge to be as it was before a refused add, as
// requireRefused says.
func (lib *servedLibrary) requireAsItWas(t *testing.T, folders map[string][]string, saved []byte) {
	t.Helper()
	// A scan the add started may still be reading the library.
	srvBgScansWait(t, lib.srv)
	if now := lib.folders(); !reflect.DeepEqual(now, folders) {
		t.Errorf("the library's folders after the refused add are %q, want %q", now, folders)
	}
	if now := readFileOrNil(lib.cfgPath); !bytes.Equal(now, saved) {
		t.Errorf("the refused add changed the settings file:\n%s\nwant it as it was:\n%s", now, saved)
	}
	if _, err := config.Load(lib.cfgPath); err != nil {
		t.Errorf("the settings file after the refused add does not load: %v", err)
	}
	if _, err := os.Stat(lib.copied); err != nil {
		t.Errorf("the converted copy's file after the refused add: %v", err)
	}
	copied, err := lib.srv.deps.Manifest.GetVariant(t.Context(), lib.track, "upscaled-v2-176400-24")
	if err != nil || copied == nil || copied.SidecarPath != lib.copied {
		t.Errorf("the converted copy's row after the refused add is %+v (%v), want one that names %s", copied, err, lib.copied)
	}
	requireKeptDate(t, lib.srv, lib.track, servedSince, "the indexed track after the refused add:")
}

// TestTheConsoleRefusesAFolderThatHoldsAnOutputFolder: the console refuses to
// add a folder that is, or holds, upscale.variantsDir or upscale.tempDir,
// before it changes anything (backlog B1865). It answered that the folder was
// added, and left settings the bridge would not start on; the second folder
// had deleted the index and the converted copies before that.
func TestTheConsoleRefusesAFolderThatHoldsAnOutputFolder(t *testing.T) {
	for _, tc := range []struct {
		name    string
		library []string // the library's folders before the add
		set     func(c *config.Config, output string)
		refusal string
	}{
		{"second folder, variantsDir", []string{"Music"},
			func(c *config.Config, output string) { c.Upscale.VariantsDir = output }, holdsCopiesRefusal},
		{"second folder, tempDir", []string{"Music"},
			func(c *config.Config, output string) { c.Upscale.TempDir = output }, holdsRenderRefusal},
		{"third folder", []string{"Music", "Jazz"},
			func(c *config.Config, output string) { c.Upscale.VariantsDir = output }, holdsCopiesRefusal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lib := serveLibrary(t, tc.library...)
			output := lib.folder(t, "audio/output")
			lib.change(t, func(c *config.Config) { tc.set(c, output) })
			folders, saved := lib.folders(), readFileOrNil(lib.cfgPath)
			lib.requireRefused(t, lib.add(filepath.Dir(output)), tc.refusal, folders, saved)
		})
	}
}

// TestTheConsoleAsksForTheOutputFolderOfThisRunAndOfTheNextStart: a BRIDGE_*
// variable names the folder for converted files, and the console has moved it
// since, so the running bridge uses one folder and its next start, where the
// variable counts again, another. The console refuses to add a folder that
// holds either of them (backlog B1865). It asked for the running bridge's
// alone: a folder that held the next start's was added, the index and the
// converted copies were deleted for it, and the bridge would not start again.
func TestTheConsoleAsksForTheOutputFolderOfThisRunAndOfTheNextStart(t *testing.T) {
	for _, tc := range []struct {
		name     string
		variable string // the folder the variable names
		relative bool   // it names it as seen from the settings file's folder
		running  string // the folder the console has moved it to
	}{
		{name: "the next start's", variable: "audio/copies", running: "other/copies"},
		{name: "the next start's, by a relative name", variable: "audio/copies", relative: true, running: "other/copies"},
		{name: "this run's", variable: "other/copies", running: "audio/copies"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lib := serveLibrary(t, "Music")
			atStart, running := lib.folder(t, tc.variable), lib.folder(t, tc.running)
			value := atStart
			if tc.relative {
				rel, err := filepath.Rel(filepath.Dir(lib.cfgPath), atStart)
				if err != nil {
					t.Fatal(err)
				}
				value = rel
			}
			lib.startWith(t, value, atStart)
			lib.moveCopies(t, running, atStart)
			folders, saved := lib.folders(), readFileOrNil(lib.cfgPath)
			lib.requireRefused(t, lib.add(lib.folder(t, "audio")), holdsCopiesRefusal, folders, saved)
		})
	}
}

// TestAFolderRefusedForAnOutputFolderLeavesTheRunningScanAlone: the console
// asks before the change of folders stops the scan under way, so a folder it
// refuses costs that scan nothing (backlog B1865).
func TestAFolderRefusedForAnOutputFolderLeavesTheRunningScanAlone(t *testing.T) {
	lib := serveLibrary(t, "Music")
	copies := lib.folder(t, "audio/copies")
	lib.change(t, func(c *config.Config) { c.Upscale.VariantsDir = copies })
	folders, saved := lib.folders(), readFileOrNil(lib.cfgPath)

	sc := lib.srv.deps.Scanner
	release := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	parked, ended := sc.StartParkedScanForTests(release)
	t.Cleanup(func() { sc.SetAfterExtractHookForTests(nil) })
	t.Cleanup(func() {
		letGo()
		select {
		case <-ended:
		case <-time.After(bgScansWaitBound):
			t.Errorf("the scan under way did not end within %v of its release", bgScansWaitBound)
		}
	})
	waitClosed(t, parked, "the scan's first extracted file")
	stopped := sc.InFlightScanDone()

	lib.requireRefused(t, lib.add(filepath.Dir(copies)), holdsCopiesRefusal, folders, saved)
	select {
	case <-stopped:
		t.Error("the refused add stopped the scan under way")
	default:
	}
	letGo()
	select {
	case err := <-ended:
		if err != nil {
			t.Errorf("the scan under way ended with %v, want it to finish", err)
		}
	case <-time.After(bgScansWaitBound):
		t.Fatalf("the scan under way did not end within %v of its release", bgScansWaitBound)
	}
}

// TestAnOutputFolderSavedWhileAnAddWaitsRefusesTheAdd: the folder for
// converted files is moved into the folder being added after the console first
// asked, while the add waits for the scan it stopped to let the scanner go.
// The add asks again on the settings its save starts from, before the index
// changes: it is refused, the settings file keeps that move, and the scan it
// stopped is made again (backlog B1865).
func TestAnOutputFolderSavedWhileAnAddWaitsRefusesTheAdd(t *testing.T) {
	lib := serveLibrary(t, "Music")
	copies := lib.folder(t, "audio/copies")
	folders := lib.folders()
	sc := lib.srv.deps.Scanner
	var finished atomic.Int32
	sc.SetPostScanHook(func() { finished.Add(1) })

	var saved []byte
	answer := lib.addWhileAScanStops(t, filepath.Dir(copies), func() {
		lib.change(t, func(c *config.Config) { c.Upscale.VariantsDir = copies })
		saved = readFileOrNil(lib.cfgPath)
	})

	lib.requireRefused(t, answer, holdsCopiesRefusal, folders, saved)
	if n := finished.Load(); n != 1 {
		t.Errorf("%d scans finished after the refused add, want 1: the one that makes the stopped scan again", n)
	}
}

// addWhileAScanStops asks the console to add folder while a scan is under way,
// and returns its answer. meanwhile comes to pass after the console first asked
// for the folder, once the add has stopped that scan and waits for it to let the
// scanner go.
func (lib *servedLibrary) addWhileAScanStops(t *testing.T, folder string, meanwhile func()) *httptest.ResponseRecorder {
	t.Helper()
	sc := lib.srv.deps.Scanner
	// The scan under way keeps the scanner until it is let go, stopped or not.
	parked, release := make(chan struct{}), make(chan struct{})
	park := sync.OnceFunc(func() { close(parked) })
	letGo := sync.OnceFunc(func() { close(release) })
	sc.SetAfterExtractHookForTests(func(string) {
		park()
		<-release
	})
	t.Cleanup(func() { sc.SetAfterExtractHookForTests(nil) })
	var running sync.WaitGroup
	t.Cleanup(func() {
		letGo()
		ended := make(chan struct{})
		go func() { running.Wait(); close(ended) }()
		select {
		case <-ended:
		case <-time.After(bgScansWaitBound):
			t.Errorf("the scan and the add did not end within %v of the scan's release", bgScansWaitBound)
		}
	})
	running.Go(func() { _, _ = sc.Scan(context.Background()) })
	waitClosed(t, parked, "the scan's first extracted file")
	stopped := sc.InFlightScanDone()

	var answer *httptest.ResponseRecorder
	answered := make(chan struct{})
	running.Go(func() {
		defer close(answered)
		answer = lib.add(folder)
	})
	select {
	case <-stopped:
	case <-answered:
		t.Fatalf("the add answered %d %s before it stopped the scan under way", answer.Code, answer.Body)
	case <-time.After(bgScansWaitBound):
		t.Fatalf("the add did not stop the scan under way within %v", bgScansWaitBound)
	}
	meanwhile()
	letGo()
	waitClosed(t, answered, "the add's answer")
	return answer
}

// TestTheConsoleTakesAFolderBesideTheOutputFolders: an output folder lies in
// the folder being added only as a folder does, so a name that begins the same
// is a neighbour; a setting left empty refuses nothing, though its default lies
// in the data directory, which the scan leaves out; and a variable refuses
// nothing where the folder it names and the running bridge's both lie elsewhere
// (backlog B1865).
func TestTheConsoleTakesAFolderBesideTheOutputFolders(t *testing.T) {
	requireAdded := func(t *testing.T, lib *servedLibrary, folder string) {
		t.Helper()
		if answer := lib.add(folder); answer.Code != http.StatusCreated {
			t.Fatalf("the add answered %d %s, want 201", answer.Code, answer.Body)
		}
		srvBgScansWait(t, lib.srv)
		cfg, err := config.Load(lib.cfgPath)
		if err != nil {
			t.Fatalf("the settings file after the add does not load: %v", err)
		}
		if !slices.Contains(cfg.LibraryRoots, folder) {
			t.Errorf("the settings file after the add names %q, want %s among them", cfg.LibraryRoots, folder)
		}
	}
	t.Run("a name that begins the same", func(t *testing.T) {
		lib := serveLibrary(t, "Jazz")
		copies, render := lib.folder(t, "Music2/copies"), lib.folder(t, "Music2/render")
		lib.change(t, func(c *config.Config) { c.Upscale.VariantsDir, c.Upscale.TempDir = copies, render })
		requireAdded(t, lib, lib.folder(t, "Music"))
	})
	t.Run("the data directory's parent, nothing set", func(t *testing.T) {
		lib := serveLibrary(t, "Jazz")
		requireAdded(t, lib, filepath.Dir(lib.dataDir))
	})
	t.Run("a variable's folder and the running one, both elsewhere", func(t *testing.T) {
		lib := serveLibrary(t, "Music")
		atStart, running := lib.folder(t, "kept/copies"), lib.folder(t, "other/copies")
		lib.startWith(t, atStart, atStart)
		lib.moveCopies(t, running, atStart)
		requireAdded(t, lib, lib.folder(t, "audio"))
	})
}
