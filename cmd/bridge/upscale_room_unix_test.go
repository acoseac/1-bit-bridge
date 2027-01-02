//go:build !windows

package main

import (
	"context"
	"math"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/config"
	bridgefs "github.com/acoseac/1-bit-bridge/internal/fs"
	"github.com/acoseac/1-bit-bridge/internal/transcode"
)

// heldJob is a job's output guard that holds the job at its first question,
// which transcode.Run asks before it writes a byte, until the job is let go
// or its context ends.
type heldJob struct {
	reached, released chan struct{}
	once              sync.Once
	letGo             func()
}

func newHeldJob() *heldJob {
	h := &heldJob{reached: make(chan struct{}), released: make(chan struct{})}
	h.letGo = sync.OnceFunc(func() { close(h.released) })
	return h
}

func (h *heldJob) CheckOutput(ctx context.Context, _ string) error {
	first := false
	h.once.Do(func() { first = true })
	if !first {
		return nil
	}
	close(h.reached)
	select {
	case <-h.released:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// awaitRoomStep waits, bounded, for a step of the commands' workers.
func awaitRoomStep[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(time.Minute):
		t.Fatalf("waited a minute for %s", what)
		panic("unreachable")
	}
}

// TestTheCommandsWorkersCountWhatEachOtherWasGranted: two of the workers
// `bridge upscale`, `optimize` and `render` share, over a volume with room for
// one conversion beside what stays free. The second conversion waits while the
// first, held before it writes a byte, has its room; then it runs, or, where
// the first's file took the room, it is a FAIL line with the refusal's words,
// counted once.
func TestTheCommandsWorkersCountWhatEachOtherWasGranted(t *testing.T) {
	for _, tc := range []struct {
		name         string
		tookTheRoom  bool
		done, failed uint64
	}{
		{"the first ends and leaves room", false, 2, 0},
		{"the first's file took the room", true, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useRenderingSox(t)
			a := newAwayVolume(t, 0)
			first, second := a.spec(t, "Artist/Album/01.flac"), a.spec(t, "Artist/Album/02.flac")
			const floor = int64(5_000_000)
			projected := transcode.ProjectedSize(second.SourceSize, 96000, 24, 48000, 16, transcode.DefaultCompressionFactor(16))
			one := transcode.RequiredFreeBytes(projected, floor)
			var free atomic.Int64
			free.Store(one)
			waits := make(chan string, 1)
			room := transcode.NewDiskRoom(transcode.DiskRoomConfig{
				MinFree:  func() int64 { return floor },
				DiskFree: func(string) (int64, error) { return free.Load(), nil },
				Volume:   func(string) (uint64, error) { return 1, nil },
				OnWait:   func(spec transcode.JobSpec) { waits <- spec.SourceLibraryRel },
			})

			ctx, cancel := context.WithCancel(context.Background())
			held := newHeldJob()
			first.OutputGuard = held
			jobs := make(chan upscaleCandidate, 2)
			noMore := sync.OnceFunc(func() { close(jobs) })
			var stderr safeBuffer
			var done, failed uint64
			var workers sync.WaitGroup
			for range 2 {
				workers.Go(func() { runUpscaleWorker(ctx, &stderr, a.store, room, jobs, &done, &failed) })
			}
			ended := make(chan struct{})
			go func() { workers.Wait(); close(ended) }()
			t.Cleanup(func() {
				cancel()
				noMore()
				awaitRoomStep(t, ended, "the workers to end")
			})

			jobs <- upscaleCandidate{spec: first, needsRun: true}
			awaitRoomStep(t, held.reached, "the first conversion to start")
			jobs <- upscaleCandidate{spec: second, needsRun: true}
			if got := awaitRoomStep(t, waits, "the second conversion to wait"); got != second.SourceLibraryRel {
				t.Fatalf("%s waits, want the second conversion", got)
			}
			if tc.tookTheRoom {
				free.Store(one - 1)
			}
			held.letGo()
			noMore()
			awaitRoomStep(t, ended, "the workers to end")

			if done != tc.done || failed != tc.failed {
				t.Errorf("done %d, failed %d; want %d and %d\n%s", done, failed, tc.done, tc.failed, stderr.String())
			}
			_, err := os.Stat(second.SidecarPath())
			if rendered := err == nil; rendered == tc.tookTheRoom {
				t.Errorf("the second conversion's file is there = %v (%v)", rendered, err)
			}
			want := ""
			if tc.tookTheRoom {
				want = "FAIL Artist/Album/02.flac: " + (&transcode.InsufficientDiskSpaceError{ProjectedBytes: projected,
					RequiredBytes: one, AvailableBytes: one - 1, Role: transcode.ProbeRoleVariants}).Error() + "\n"
			}
			if got := stderr.String(); got != want {
				t.Errorf("the workers printed\n%q\nwant\n%q", got, want)
			}
		})
	}
}

// TestTheRenderCommandsLeaveTheSettingsRoomFree: the batch `bridge upscale`,
// `optimize` and `render` share reads upscale.minFreeBytes from its settings.
// At the largest number each conversion is a FAIL line and nothing is written;
// at one byte the same run renders every one.
func TestTheRenderCommandsLeaveTheSettingsRoomFree(t *testing.T) {
	useRenderingSox(t)
	a := newAwayVolume(t, 0)
	for _, rel := range []string{"Artist/Album/01.flac", "Artist/Album/02.flac", "Artist/Album/03.flac"} {
		a.writeSource(t, rel)
	}
	run := func(minFree int64) (int, string) {
		cfg := &config.Config{Upscale: config.UpscaleConfig{MinFreeBytes: minFree}}
		var stdout, stderr safeBuffer
		// One worker: the variants directory isn't there at first, and each
		// conversion's output guard is to find the rendition before it both
		// written and recorded, or neither.
		code := runUpscaleBatch(context.Background(), &stdout, &stderr, a.store, cfg, bridgefs.New([]string{a.lib}),
			runUpscaleParams{targetRateFlag: "auto", targetBits: 16, quality: transcode.QualityVeryHigh, workers: 1,
				kind: transcode.JobKindOptimize, outputDir: a.dir})
		return code, stdout.String() + stderr.String()
	}

	code, out := run(math.MaxInt64)
	if code != 1 || !strings.Contains(out, "Converted 0, failed 3.") || strings.Count(out, "FAIL Artist/Album/") != 3 ||
		strings.Count(out, transcode.ErrInsufficientDiskSpace.Error()) != 3 {
		t.Errorf("with the largest floor: exit %d, want 1 and a FAIL line for each of three\n%s", code, out)
	}
	if _, err := os.Stat(a.dir); !os.IsNotExist(err) {
		t.Errorf("a refused conversion made the variants directory (%v)", err)
	}
	if code, out := run(1); code != 0 || !strings.Contains(out, "Converted 3, failed 0.") {
		t.Errorf("with one byte to stay free: exit %d, want 0 and three converted\n%s", code, out)
	}
}
