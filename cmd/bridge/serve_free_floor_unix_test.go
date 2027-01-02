//go:build !windows

package main

import (
	"encoding/json"
	"io/fs"
	"log/slog"
	"math"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/api"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// TestServeLeavesTheSettingsRoomFree: upscale.minFreeBytes of the bridge.yaml
// serve starts on reaches each place of a running bridge that decides whether
// a conversion has room: its own pool, just before a conversion starts, a
// client's request for one rendition, the console's batch and the console's
// projection. At the largest number each of them refuses a track the stand-in
// sox would render, and nothing is written. The pre-generation sweep queues by
// a floor of its own, set to one byte here, so its conversion is what reaches
// the pool. That a conversion runs at a floor of one byte is
// TestServesOwnPoolWritesNothingIntoAVariantsVolumeThatIsAway's half, whose
// pool gets as far as its output guard.
func TestServeLeavesTheSettingsRoomFree(t *testing.T) {
	useRenderingSox(t)
	// Both registered before startConsoleBridge registers its drain, so each
	// is put back after serve has returned.
	prev := autoOptimizeSettleDelay
	autoOptimizeSettleDelay = time.Millisecond
	t.Cleanup(func() { autoOptimizeSettleDelay = prev })
	rec := loggingtest.Record(t)
	const rel = "Artist/Album/01.flac"
	largest := strconv.FormatInt(math.MaxInt64, 10)
	b := startConsoleBridge(t, "upscale:\n  enabled: true\n  minFreeBytes: "+largest+
		"\n  autoOptimize:\n    enabled: true\n    minFreeBytes: 1\n", func(lib string) {
		writeHiResFLACFixture(t, filepath.Join(lib, filepath.FromSlash(rel)))
	}, withUsableSox)
	waitForTracksIndexed(t, b.console, b.adminBase, 1, b.stderr)

	// The pool, through the sweep.
	before := b.autoOptimizeSweeps.Load()
	nudgeAutoOptimize(t, b.console, b.adminBase)
	if card := waitForAutoOptimizeSweep(t, b, before); card.Last == nil {
		t.Fatalf("fixture broken: the pre-generation card records no sweep; stderr=%s", b.stderr.String())
	}
	if got := waitForThePoolToSettle(t, b); got.Pool.Done != 0 || got.Pool.Failed == 0 {
		t.Errorf("serve's pool: %+v, want the sweep's conversion failed and none done", *got.Pool)
	}
	var said []string
	for _, l := range rec.Carrying("pool: rendition output unavailable") {
		if strings.HasPrefix(l, "WARN") && strings.Contains(l, "output=variants") && strings.Contains(l, largest) {
			said = append(said, l)
		}
	}
	if len(said) != 1 {
		t.Errorf("serve's pool said %d time(s) that the variants directory has no room, want once:\n%s",
			len(said), strings.Join(rec.All(), "\n"))
	}

	// A client's request for the one rendition.
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, b.apiBase+"/v1/upscale",
		strings.NewReader(`{"path":"`+rel+`","kind":"optimize"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+mintedToken(t, b))
	resp, err := b.phone.Do(req)
	if err != nil {
		t.Fatalf("POST /v1/upscale: %v; stderr=%s", err, b.stderr.String())
	}
	defer resp.Body.Close()
	var one api.UpscaleResponse
	if resp.StatusCode != http.StatusAccepted || json.NewDecoder(resp.Body).Decode(&one) != nil ||
		one.Enqueued != 0 || one.Rejected != 1 {
		t.Errorf("POST /v1/upscale = %d, %+v; want a 202 with nothing queued and one rejected", resp.StatusCode, one)
	}
	requireLine(t, rec, "upscale: not enough free space for the rendition; nothing queued for it", slog.LevelWarn, largest)

	// The console's batch.
	status, body := postConsoleJSON(t, b, "/api/upscale/batch", `{"path":"","kind":"optimize"}`)
	var batch struct {
		Error         string `json:"error"`
		RequiredBytes int64  `json:"requiredBytes"`
	}
	if status != http.StatusInsufficientStorage || json.Unmarshal([]byte(body), &batch) != nil ||
		batch.Error != "insufficient_disk_space" || batch.RequiredBytes != math.MaxInt64 {
		t.Errorf("POST /api/upscale/batch = %d, %s; want a 507 insufficient_disk_space that requires %s bytes", status, body, largest)
	}

	// The console's projection, which says before the batch what the batch
	// answers.
	var projection struct {
		WouldFit bool  `json:"wouldFit"`
		Required int64 `json:"requiredBytesWithMargin"`
	}
	getJSON(t, b.console, b.adminBase+"/api/library/browse-projection?path=&kind=optimize", "", &projection)
	if projection.WouldFit || projection.Required != math.MaxInt64 {
		t.Errorf("the projection says %+v, want that it does not fit and requires %s bytes", projection, largest)
	}

	stopServed(t, b.servedBridge)
	err = filepath.WalkDir(b.dataDir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && filepath.Ext(p) == ".flac" {
			t.Errorf("a refused conversion left %s", d.Name())
		}
		return err
	})
	if err != nil {
		t.Errorf("reading the data directory: %v", err)
	}
}
