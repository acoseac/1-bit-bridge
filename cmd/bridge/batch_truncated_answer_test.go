package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/admin"
	"github.com/acoseac/1-bit-bridge/internal/api"
	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/config"
	bridgefs "github.com/acoseac/1-bit-bridge/internal/fs"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/transcode"
)

// batchAnswerRig is a bridge's two batch routes, the console's and /v1's,
// through their servers' own handlers and cmd/bridge's adapters, over a real
// store, coordinator and pool. The pool's one worker is held on a job of its own
// where it asks the live gate, so each lane has one free place.
type batchAnswerRig struct {
	console, v1 http.Handler
	token       string
	stopPool    func()
}

func newBatchAnswerRig(t *testing.T) *batchAnswerRig {
	t.Helper()
	f, dir := newAdapterFixture(t), t.TempDir()
	// Both kinds convert a 96/24 FLAC, hi-res in the background lane and
	// CarPlay in the foreground one.
	for _, rel := range []string{"Album/01.flac", "Album/02.flac", "Album/03.flac", "One/01.flac"} {
		f.seed(t, rel, "FLAC", 96000, 24, false, "", 1, 2)
	}
	cfg := &config.Config{
		LibraryRoots: []string{f.libDir}, LibraryName: "Batches", DataDir: dir,
		ListenAddress: "127.0.0.1:7788", AdminAddress: "127.0.0.1:7789",
	}
	tokens, err := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	if err != nil {
		t.Fatalf("auth.OpenStore: %v", err)
	}
	rig := &batchAnswerRig{}
	if rig.token, _, err = tokens.Mint("batch answers"); err != nil {
		t.Fatalf("Mint: %v", err)
	}

	pool := transcode.NewPool(f.store, 1, 1)
	taken, release := make(chan struct{}, 1), make(chan struct{})
	pool.SetLiveGate(func(transcode.JobSpec) bool {
		select {
		case taken <- struct{}{}:
		default:
		}
		<-release
		return false
	})
	var once sync.Once
	rig.stopPool = func() {
		once.Do(func() { close(release) })
		pool.Stop()
	}
	t.Cleanup(rig.stopPool)
	resolver := bridgefs.New(cfg.LibraryRoots)
	coord, err := transcode.NewCoordinator(pool, f.store, dir, nil, resolver.ResolveChecked)
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	if err := pool.Enqueue(transcode.JobSpec{SourceLibraryRel: "Held/00.flac", TargetSampleRate: 192000, TargetBits: 24}); err != nil {
		t.Fatalf("enqueue the held job: %v", err)
	}
	select {
	case <-taken:
	case <-time.After(15 * time.Second):
		t.Fatal("the worker never took the held job, so the queue's room is not known")
	}

	on := func() bool { return true }
	variants := func() string { return filepath.Join(dir, "variants") }
	console, err := admin.New(admin.Deps{
		CfgHolder: config.NewRuntimeConfig(cfg), CfgPath: filepath.Join(dir, "bridge.yaml"),
		Auth: tokens, Manifest: f.store, Resolver: resolver, UploadTokens: uploadTokensIn(dir),
		Scanner:          manifest.NewScanner(cfg.LibraryRoots, f.store, ""),
		UpscaleActive:    on,
		BatchCoordinator: &adminBatchCoordinatorAdapter{coord: coord, store: f.store, outputDir: variants},
	})
	if err != nil {
		t.Fatalf("admin.New: %v", err)
	}
	rig.console = console.Handler()
	rig.v1 = api.New(cfg, tokens, manifest.NewProvider(f.store, nil), "fp").
		WithUpscale(on, nil).WithCarPlayOptimize(on).
		WithBatchCoordinator(&upscaleBatchCoordinatorAdapter{coord: coord, store: f.store, outputDir: variants}).
		Handler()
	return rig
}

// submit posts one batch of a folder and returns the answer's members.
func (r *batchAnswerRig) submit(t *testing.T, h http.Handler, route, kind, folder string) map[string]any {
	t.Helper()
	body, err := json.Marshal(map[string]any{"path": folder, "kind": kind, "targetRate": 192000, "targetBits": 24})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7789"+route, strings.NewReader(string(body)))
	req.RemoteAddr = "127.0.0.1:50000"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+r.token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("%s %s of %s = %d, want 202: %s", route, kind, folder, rec.Code, rec.Body)
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("%s %s of %s: %v in %s", route, kind, folder, err, rec.Body)
	}
	return out
}

// requireConsole holds the console's answer to its count and to the word for
// what ended the batch; an empty word is a key that is not there at all.
func (r *batchAnswerRig) requireConsole(t *testing.T, kind, folder string, wantIn int, wantWord string) {
	t.Helper()
	got := r.submit(t, r.console, "/api/upscale/batch", kind, folder)
	if got["enqueuedCount"] != float64(wantIn) {
		t.Errorf("%s of %s: enqueuedCount = %v, want %d", kind, folder, got["enqueuedCount"], wantIn)
	}
	word, there := got["truncated"]
	if wantWord == "" {
		if there {
			t.Errorf("%s of %s: truncated = %v, want no such key: nothing was cut", kind, folder, word)
		}
		return
	}
	if word != wantWord {
		t.Errorf("%s of %s: truncated = %v, want %q", kind, folder, word, wantWord)
	}
}

// TestTheConsolesBatchAnswerSaysWhatEndedIt drives POST /api/upscale/batch for
// each kind: a queue with one place left, the same queue with none, and a pool
// that has stopped, which is never reported as a full queue. A batch nothing was
// left out of carries no such key, whether it queued its track, found it running
// for another batch, or held nothing to convert.
func TestTheConsolesBatchAnswerSaysWhatEndedIt(t *testing.T) {
	for _, kind := range []string{"upscale", "optimize"} {
		t.Run(kind+" cut", func(t *testing.T) {
			rig := newBatchAnswerRig(t)
			rig.requireConsole(t, kind, "Album", 1, "queue_full")
			rig.requireConsole(t, kind, "Album", 0, "queue_full")
			rig.stopPool()
			rig.requireConsole(t, kind, "Album", 0, "stopped")
		})
		t.Run(kind+" whole", func(t *testing.T) {
			rig := newBatchAnswerRig(t)
			rig.requireConsole(t, kind, "One", 1, "")
			rig.requireConsole(t, kind, "One", 0, "")
			rig.requireConsole(t, kind, "Nothing Here", 0, "")
		})
	}
}

// TestTheV1BatchAnswerKeepsItsKeys: what ended the batch is the console's to
// say. /v1 answers a cut batch, and one cut to nothing, with the keys PROTOCOL.md
// gives it and no other.
func TestTheV1BatchAnswerKeepsItsKeys(t *testing.T) {
	want := []string{"alreadyCovered", "availableBytes", "batchID", "enqueuedCount", "path",
		"projectedSizeBytes", "targetBits", "targetRate", "totalFiles"}
	for _, kind := range []string{"upscale", "optimize"} {
		t.Run(kind, func(t *testing.T) {
			rig := newBatchAnswerRig(t)
			for _, wantIn := range []float64{1, 0} {
				got := rig.submit(t, rig.v1, "/v1/upscale/batch", kind, "Album")
				if got["enqueuedCount"] != wantIn {
					t.Fatalf("enqueuedCount = %v, want %v: the batch was not cut where this case needs it cut", got["enqueuedCount"], wantIn)
				}
				keys := make([]string, 0, len(got))
				for k := range got {
					keys = append(keys, k)
				}
				slices.Sort(keys)
				if !slices.Equal(keys, want) {
					t.Errorf("keys = %v, want %v", keys, want)
				}
			}
		})
	}
}
