package transcode

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// truncationLoops are the two enqueue loops, and each lane a job of theirs can
// take: hi-res jobs and every DSD render wait in the background lane, a CarPlay
// copy of a PCM track in the foreground one.
var truncationLoops = []struct {
	name   string
	paths  []string
	submit func(c *Coordinator, paths []string, out string) (*SubmitResult, error)
}{
	{"hi-res", truncationPCM, func(c *Coordinator, paths []string, out string) (*SubmitResult, error) {
		return c.SubmitPaths(context.Background(), "Album", paths, 192000, 24, out)
	}},
	{"CarPlay of PCM", truncationPCM, func(c *Coordinator, paths []string, out string) (*SubmitResult, error) {
		return c.SubmitOptimizePaths(context.Background(), "Album", paths, out)
	}},
	{"CarPlay of DSD", truncationDSD, func(c *Coordinator, paths []string, out string) (*SubmitResult, error) {
		return c.SubmitOptimizePaths(context.Background(), "Album", paths, out)
	}},
	{"PCM of DSD", truncationDSD, func(c *Coordinator, paths []string, out string) (*SubmitResult, error) {
		return c.SubmitPCMRenderPaths(context.Background(), "Album", paths, out)
	}},
}

var (
	truncationPCM = []string{"PCM/01.flac", "PCM/02.flac", "PCM/03.flac"}
	truncationDSD = []string{"DSD/01.dsf", "DSD/02.dsf", "DSD/03.dsf"}
)

// heldPoolCoordinator is a coordinator over a pool whose one worker is held on a
// job of its own, so each lane has exactly `room` free places and nothing leaves
// it while a case runs. The worker is let go by the pool's stop.
func heldPoolCoordinator(t *testing.T, room int) (*Coordinator, *Pool) {
	t.Helper()
	s := openTempStoreForBatch(t)
	for i, p := range append(append([]string{}, truncationPCM...), truncationDSD...) {
		rate, bits, isDSD, codec := 96000.0, 24, false, "FLAC"
		if i >= len(truncationPCM) {
			rate, bits, isDSD, codec = 2822400, 1, true, "DSF"
		}
		if err := s.UpsertTrack(context.Background(), &manifest.Track{
			Path: p, Size: 1_000_000, SampleRate: &rate, BitsPerSample: &bits,
			Codec: codec, IsDSD: &isDSD, ModTime: time.Unix(0, 1),
		}); err != nil {
			t.Fatalf("UpsertTrack %q: %v", p, err)
		}
	}
	p := NewPool(s, 1, room)
	t.Cleanup(p.Stop)
	p.fsyncFn = noopFsync
	taken := make(chan struct{}, 1)
	p.runner = func(ctx context.Context, _ JobSpec) (RunResult, error) {
		select {
		case taken <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return RunResult{}, ctx.Err()
	}
	c, err := NewCoordinator(p, s, t.TempDir(), nil, scannedResolver(s))
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	c.SetPublish(func(BatchProgressEvent) {})
	c.WithDSDRender(capsFn(dsdCapsOn))
	if err := p.Enqueue(JobSpec{SourceLibraryRel: "Held/00.flac", TargetSampleRate: 192000, TargetBits: 24}); err != nil {
		t.Fatalf("enqueue the held job: %v", err)
	}
	select {
	case <-taken:
	case <-time.After(15 * time.Second):
		t.Fatal("the worker never took the held job, so the queue's room is not known")
	}
	return c, p
}

// TestABatchSaysWhatEndedItsLoop: the count alone cannot tell a batch that
// fitted from one the queue cut, nor one with nothing to do from one with no
// room for its first track (backlog B1857). One free place takes the first of
// three tracks. Enqueue looks for a running copy before it looks for room, so
// that track asked for again, over the full queue, has lost nothing. A stopped
// pool is no full queue, and the error says which it was.
func TestABatchSaysWhatEndedItsLoop(t *testing.T) {
	for _, l := range truncationLoops {
		t.Run(l.name, func(t *testing.T) {
			c, p := heldPoolCoordinator(t, 1)
			out := t.TempDir()
			for _, step := range []struct {
				what    string
				before  func()
				paths   []string
				wantIn  int
				wantEnd error
			}{
				{"three tracks, one free place", nil, l.paths, 1, ErrQueueFull},
				{"the two left out, no free place", nil, l.paths[1:], 0, ErrQueueFull},
				{"the track that is running, no free place", nil, l.paths[:1], 0, nil},
				{"three tracks, a stopped pool", p.Stop, l.paths, 0, ErrPoolClosed},
			} {
				if step.before != nil {
					step.before()
				}
				res, err := l.submit(c, step.paths, out)
				if err != nil {
					t.Fatalf("%s: %v", step.what, err)
				}
				if res.EnqueuedCount != step.wantIn || !errors.Is(res.Truncated, step.wantEnd) {
					t.Errorf("%s: %d in, Truncated = %v, want %d in, %v",
						step.what, res.EnqueuedCount, res.Truncated, step.wantIn, step.wantEnd)
				}
			}
		})
	}
}

// TestABatchThatFitsIsNotCut: a queue with room for the whole batch, filled to
// its last place by it, cuts nothing.
func TestABatchThatFitsIsNotCut(t *testing.T) {
	for _, l := range truncationLoops {
		t.Run(l.name, func(t *testing.T) {
			c, _ := heldPoolCoordinator(t, len(l.paths))
			res, err := l.submit(c, l.paths, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if res.EnqueuedCount != len(l.paths) || res.Truncated != nil {
				t.Errorf("%d in, Truncated = %v, want %d in, nil", res.EnqueuedCount, res.Truncated, len(l.paths))
			}
		})
	}
}
