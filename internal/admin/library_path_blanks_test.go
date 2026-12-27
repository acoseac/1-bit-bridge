package admin

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/urlquery"
)

// blankTwins are folder names that differ in their blanks alone, each with a
// count of tracks no other has, so an answer names the folder it is about.
// Two blanks name a folder that is not there. They are rows of the index and
// no folders on disk, which Windows could not keep.
var blankTwins = []struct {
	folder string
	tracks int
}{{"Live", 1}, {"Live ", 2}, {" ", 3}, {"  ", 0}}

// seedBlankTwins puts the twins' folders and tracks in the index, each track
// held back from Generate by three failures, as the retry clears them.
func seedBlankTwins(t *testing.T, st *manifest.Store) {
	t.Helper()
	rate, bits, dsd := 44100.0, 16, false
	for _, twin := range blankTwins {
		if twin.tracks == 0 {
			continue
		}
		if err := st.UpsertFolder(t.Context(), &manifest.Folder{Path: twin.folder}); err != nil {
			t.Fatal(err)
		}
		for i := range twin.tracks {
			p := twin.folder + "/0" + strconv.Itoa(i+1) + ".flac"
			if err := st.UpsertTrack(t.Context(), &manifest.Track{
				Path: p, Size: 1000, ModTime: time.Unix(0, 1), Codec: "FLAC",
				SampleRate: &rate, BitsPerSample: &bits, IsDSD: &dsd,
			}); err != nil {
				t.Fatal(err)
			}
			for range 3 {
				if err := st.RecordVariantFailure(t.Context(), p, 1000, 1); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}

// TestAFoldersOuterBlanksAreItsName asks each of the console's folder routes
// for each of the twins, and each answers for that folder alone: until B1841
// the path was trimmed, so "Live " was answered as "Live" and a folder called
// by blanks alone as the whole library.
func TestAFoldersOuterBlanksAreItsName(t *testing.T) {
	srv, _, _ := newTestServer(t)
	seedBlankTwins(t, srv.deps.Manifest)
	stub := &fakeBatchCoordinator{}
	srv.deps.BatchCoordinator = stub
	srv.deps.ProjectedSize = func(size int64, _, _, _, _ int) int64 { return size }
	srv.deps.AvailableDiskSpace = func(string) (int64, error) { return 1 << 40, nil }
	next := config.Clone(srv.deps.CfgHolder.Load())
	next.Upscale.Enabled = true
	srv.deps.CfgHolder.Store(next)

	for _, twin := range blankTwins {
		t.Run(strconv.Quote(twin.folder), func(t *testing.T) {
			query := "?path=" + urlquery.Escape(twin.folder)
			var listed browseResponse
			if code := doJSON(t, srv.Handler(), "GET", "/api/library/browse"+query, nil, &listed); code != http.StatusOK ||
				listed.Path != twin.folder || len(listed.Tracks) != twin.tracks {
				t.Errorf("browse answered %d for %q with %d tracks, want %q with %d",
					code, listed.Path, len(listed.Tracks), twin.folder, twin.tracks)
			}
			var projected browseProjectionResponse
			if code := doJSON(t, srv.Handler(), "GET", "/api/library/browse-projection"+query, nil, &projected); code != http.StatusOK ||
				projected.Path != twin.folder || projected.ProjectedFiles != twin.tracks {
				t.Errorf("the projection answered %d for %q with %d files, want %q with %d",
					code, projected.Path, projected.ProjectedFiles, twin.folder, twin.tracks)
			}
			stub.submitOptimizeCalls = nil
			body := map[string]any{"path": twin.folder, "kind": "optimize"}
			if code := doJSON(t, srv.Handler(), "POST", "/api/upscale/batch", body, nil); code != http.StatusAccepted ||
				len(stub.submitOptimizeCalls) != 1 || stub.submitOptimizeCalls[0].path != twin.folder {
				t.Errorf("Generate answered %d and submitted %+v, want %q alone", code, stub.submitOptimizeCalls, twin.folder)
			}
			var retried variantFailureRetryResponse
			if code := doJSON(t, srv.Handler(), "POST", "/api/upscale/failures/retry",
				map[string]any{"path": twin.folder}, &retried); code != http.StatusOK || retried.Cleared != int64(twin.tracks) {
				t.Errorf("the retry answered %d and cleared %d, want %d", code, retried.Cleared, twin.tracks)
			}
		})
	}
}

// TestGenerateTakesTheWholeLibraryOnlyWhereItIsAskedFor: an omitted or empty
// path, or one of slashes and single dots alone, is the whole library, and a
// folder with its parent after it is not, though path.Clean makes both the
// root.
func TestGenerateTakesTheWholeLibraryOnlyWhereItIsAskedFor(t *testing.T) {
	srv, _, _ := newTestServer(t)
	stub := &fakeBatchCoordinator{}
	srv.deps.BatchCoordinator = stub
	submit := func(path string) (int, []fakeBatchCall) {
		stub.submitOptimizeCalls = nil
		code := doJSON(t, srv.Handler(), "POST", "/api/upscale/batch", map[string]any{"path": path, "kind": "optimize"}, nil)
		return code, stub.submitOptimizeCalls
	}
	for _, path := range []string{"", "/", ".", "/./"} {
		if code, calls := submit(path); code != http.StatusAccepted || len(calls) != 1 || calls[0].path != "" {
			t.Errorf("Generate for %q answered %d and submitted %+v, want the whole library", path, code, calls)
		}
	}
	for _, path := range []string{" /..", " /../", "foo/..", "/foo/../"} {
		if code, calls := submit(path); code != http.StatusBadRequest || len(calls) != 0 {
			t.Errorf("Generate for %q answered %d and submitted %+v, want 400 and nothing", path, code, calls)
		}
	}
}
