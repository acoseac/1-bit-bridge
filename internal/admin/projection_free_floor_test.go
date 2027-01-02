package admin

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// The console's projection and what a conversion leaves free
// (upscale.minFreeBytes). The number it answers and its verdict are the
// batch's own (transcode.RequiredFreeBytes, transcode.RoomFor). The figures
// below are written out, since a call of the same functions would agree with
// whatever they say.

// floorServer serves browseTestSeed's library and a DSD file under MusicA,
// with every kind's gates open. Under MusicA one file is then left to convert
// for an upscale, one and the DSD file for an optimize, and the DSD file for
// the pcm kind.
func floorServer(t *testing.T) *Server {
	t.Helper()
	srv, _, _ := newTestServer(t)
	browseTestSeed(t, srv)
	wireOptimizeTestDeps(t, srv)
	rate, bits, isDSD := 2822400.0, 1, true
	if err := srv.deps.Manifest.UpsertTrack(context.Background(), &manifest.Track{
		Path: "MusicA/Album2/02.dsf", Size: 4000, SampleRate: &rate, BitsPerSample: &bits,
		Codec: "DSF", IsDSD: &isDSD,
	}); err != nil {
		t.Fatal(err)
	}
	srv.deps.DSDRenderCaps = func() (bool, bool) { return true, false }
	srv.deps.DSDRenderEligible = func(_, _ string, dsd bool, _ int, _ string) bool { return dsd }
	srv.deps.TargetRateForPCMRender = func(int) int { return 176400 }
	return srv
}

// projectFloor asks srv for a projection where each file projects to perFile
// bytes, the copies' volume has free and the settings say minFree.
func projectFloor(t *testing.T, srv *Server, query string, perFile, free, minFree int64) browseProjectionResponse {
	t.Helper()
	srv.deps.ProjectedSize = func(int64, int, int, int, int) int64 { return perFile }
	srv.deps.AvailableDiskSpace = func(string) (int64, error) { return free, nil }
	next := config.Clone(srv.deps.CfgHolder.Load())
	next.Upscale.MinFreeBytes = minFree
	srv.deps.CfgHolder.Store(next)
	var resp browseProjectionResponse
	if code := doJSON(t, srv.Handler(), "GET", "/api/library/browse-projection?"+query, nil, &resp); code != http.StatusOK {
		t.Fatalf("GET browse-projection?%s = %d, want 200", query, code)
	}
	return resp
}

// TestTheProjectionIsDecidedAtTheByte: the console says a folder fits with
// exactly the conversions, their margin and what stays free on the copies'
// volume, and that it does not with a byte less. One server answers every
// row, so the setting counts from the next request on.
func TestTheProjectionIsDecidedAtTheByte(t *testing.T) {
	srv := floorServer(t)
	for _, tc := range []struct {
		name, query string
		files       int
		minFree     int64
		want        int64
	}{
		{"an upscale, the default floor", "path=MusicA&kind=upscale", 1, 0, 1_074_841_824},
		{"a negative floor is the default", "path=MusicA&kind=upscale", 1, -1, 1_074_841_824},
		{"a floor of 10 GiB", "path=MusicA&kind=upscale", 1, 10 << 30, 10_738_518_240},
		{"a floor of one byte", "path=MusicA&kind=upscale", 1, 1, 1_100_001},
		{"an optimize, a DSD file in it", "path=MusicA&kind=optimize", 2, 0, 1_075_941_824},
		{"a DSD render", "path=MusicA&kind=pcm", 1, 0, 1_074_841_824},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const perFile = 1_000_000
			for _, room := range []struct {
				free int64
				fits bool
			}{{tc.want, true}, {tc.want - 1, false}} {
				got := projectFloor(t, srv, tc.query, perFile, room.free, tc.minFree)
				if got.ProjectedFiles != tc.files || got.ProjectedSizeBytes != int64(tc.files)*perFile {
					t.Fatalf("projected %d file(s), %d bytes; want %d of %d each", got.ProjectedFiles, got.ProjectedSizeBytes, tc.files, perFile)
				}
				if got.RequiredBytesWithMargin != tc.want || got.WouldFit != room.fits {
					t.Errorf("with %d free: required %d, fits %v; want %d and %v",
						room.free, got.RequiredBytesWithMargin, got.WouldFit, tc.want, room.fits)
				}
			}
		})
	}
}

// TestAProjectionWithNothingToConvertFits: whatever is free, and whatever has
// to stay free.
func TestAProjectionWithNothingToConvertFits(t *testing.T) {
	got := projectFloor(t, floorServer(t), "path=MusicA&kind=upscale", 0, 0, math.MaxInt64)
	if got.ProjectedFiles != 0 || got.RequiredBytesWithMargin != 0 || !got.WouldFit {
		t.Errorf("projection = %+v, want no file, nothing required and a fit", got)
	}
}

// TestAProjectionPastTheLargestNumberDoesNotFit: two files that each project
// to half the largest number pass it together, and so does any file beside
// the largest floor. A sum that wrapped would be negative, which fits
// anywhere.
func TestAProjectionPastTheLargestNumberDoesNotFit(t *testing.T) {
	srv := floorServer(t)
	for _, tc := range []struct {
		name, query      string
		perFile, minFree int64
		projected        int64
	}{
		{"two PCM files", "path=&kind=upscale", 1 << 62, 1, math.MaxInt64},
		{"a PCM and a DSD file", "path=MusicA&kind=optimize", 1 << 62, 1, math.MaxInt64},
		{"the largest floor", "path=MusicA&kind=upscale", 1, math.MaxInt64, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := projectFloor(t, srv, tc.query, tc.perFile, math.MaxInt64, tc.minFree)
			if got.ProjectedSizeBytes != tc.projected || got.RequiredBytesWithMargin != math.MaxInt64 || got.WouldFit {
				t.Errorf("projection = %+v, want %d projected, the largest number required and no fit", got, tc.projected)
			}
		})
	}
}

// TestTheSettingsSayNothingOfWhatAConversionLeavesFree: upscale.minFreeBytes
// is bridge.yaml's alone, so the settings' answer is the same whatever it
// says.
func TestTheSettingsSayNothingOfWhatAConversionLeavesFree(t *testing.T) {
	srv, _, _ := newTestServer(t)
	answer := func() map[string]any {
		t.Helper()
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, loopbackReq("GET", "/api/settings", ""))
		var got map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &got); w.Code != http.StatusOK || err != nil || len(got) == 0 {
			t.Fatalf("GET /api/settings = %d with %d fields, %v", w.Code, len(got), err)
		}
		return got
	}
	before := answer()
	next := config.Clone(srv.deps.CfgHolder.Load())
	next.Upscale.MinFreeBytes = 7_654_321_987
	srv.deps.CfgHolder.Store(next)
	if after := answer(); !reflect.DeepEqual(after, before) {
		t.Errorf("the settings' answer moved with upscale.minFreeBytes:\n%v\nbefore\n%v", after, before)
	}
}
