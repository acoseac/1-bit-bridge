package main

import (
	"errors"
	"math"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/api"
	"github.com/acoseac/1-bit-bridge/internal/transcode"
)

// TestARequestedRenditionIsDecidedAtTheByte: a client's request for a
// rendition is queued with exactly its room and what stays free
// (upscale.minFreeBytes) on each volume it writes to, and refused with the
// numbers where one of them has a byte less. Where the variants directory and
// the render scratch share a volume, that is one sum with one floor.
func TestARequestedRenditionIsDecidedAtTheByte(t *testing.T) {
	const floor = int64(3_000_000_000)
	// The PCM file is 1 MiB of 96 kHz / 24-bit, the DSD file five minutes of
	// stereo DSD64; the two-channel gain guard's file of an upscale to 192 kHz
	// is as long as the PCM file's row says, five minutes.
	optimized := transcode.ProjectedSize(1<<20, 96000, 24, 48000, 16, transcode.DefaultCompressionFactor(16))
	upscaled := transcode.ProjectedSize(1<<20, 96000, 24, 192000, 24, transcode.DefaultCompressionFactor(24))
	guard := transcode.TempBytesForRender(2, 192000, 300)
	compact := transcode.ProjectedSize(1<<20, 2822400, 1, 44100, 16, transcode.DefaultCompressionFactor(16))
	stageA := transcode.TempBytesForRender(2, 44100, 300)

	for _, tc := range []struct {
		name                 string
		dsd, upscale, shared bool
		// what the rendition holds on each volume; 0 for one it has nothing on.
		variants, scratch int64
	}{
		{name: "an optimize", variants: optimized},
		{name: "an upscale and its guard file", upscale: true, variants: upscaled, scratch: guard},
		{name: "an upscale and its guard file on one volume", upscale: true, shared: true, variants: upscaled + guard},
		{name: "a DSD render", dsd: true, variants: compact, scratch: 2 * stageA},
		{name: "a DSD render on one volume", dsd: true, shared: true, variants: 2 * stageA},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAdapterFixture(t).withCaps(capsDSD)
			rel, enqueue := "A/Album/01.flac", f.a.EnqueueOptimize
			switch {
			case tc.dsd:
				rel = "A/DSD/01.dsf"
				f.seed(t, rel, "DSF", 2822400, 1, true, "", 300, 2)
			case tc.upscale:
				enqueue = f.a.EnqueueOne
				f.seed(t, rel, "FLAC", 96000, 24, false, "", 300, 2)
			default:
				f.seed(t, rel, "FLAC", 96000, 24, false, "", 0, 0)
			}
			keep := floor
			f.a.minFreeBytes = func() int64 { return keep }
			f.a.sameVolume = func(string, string) (bool, error) { return tc.shared, nil }
			free := map[bool]int64{}
			f.a.diskFree = func(dir string) (int64, error) {
				return free[dir == transcode.RenderScratchDir(f.a.renderTempDir())], nil
			}
			// required is today's sum and the floor, for a volume the
			// rendition holds bytes on.
			required := func(bytes int64) int64 {
				return transcode.RequiredBytesWithMargin(bytes, transcode.DefaultDiskSafetyMargin) + floor
			}
			ask := func(variantsFree, scratchFree int64) (queued int, err error) {
				queue := &catchingQueue{}
				f.a.pool = queue
				free[false], free[true] = variantsFree, scratchFree
				err = enqueue(rel)
				return len(queue.jobs), err
			}
			refused := func(variantsFree, scratchFree, want int64) {
				t.Helper()
				queued, err := ask(variantsFree, scratchFree)
				var short *transcode.InsufficientDiskSpaceError
				if queued != 0 || !errors.Is(err, api.ErrUpscaleNoRoom) || !errors.As(err, &short) {
					t.Fatalf("with a byte less: %d job(s) queued, %v; want the request refused for want of room", queued, err)
				}
				if short.RequiredBytes != want || short.AvailableBytes != want-1 {
					t.Errorf("refused for %d required and %d available, want %d and a byte less", short.RequiredBytes, short.AvailableBytes, want)
				}
			}

			onVariants, onScratch := required(tc.variants), required(tc.scratch)
			if queued, err := ask(onVariants, onScratch); queued != 1 || err != nil {
				t.Fatalf("with exactly the room: %d job(s) queued, %v; want one", queued, err)
			}
			refused(onVariants-1, onScratch, onVariants)
			if tc.scratch > 0 {
				refused(onVariants, onScratch-1, onScratch)
			}

			// The setting is read at each request, and the largest one leaves
			// room for none.
			keep = math.MaxInt64
			if queued, err := ask(math.MaxInt64, math.MaxInt64); queued != 0 || !errors.Is(err, api.ErrUpscaleNoRoom) {
				t.Errorf("with the largest floor: %d job(s) queued, %v; want the request refused", queued, err)
			}
			keep = 0
			if queued, err := ask(onVariants-floor, onScratch-floor); queued != 1 || err != nil {
				t.Errorf("once nothing has to stay free: %d job(s) queued, %v; want one", queued, err)
			}
		})
	}
}
