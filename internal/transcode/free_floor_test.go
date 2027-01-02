package transcode

import (
	"context"
	"errors"
	"fmt"
	"math"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// TestRequiredFreeBytesIsTheSumAndWhatStaysFree pins the one sum every
// verdict on a conversion's room asks.
func TestRequiredFreeBytesIsTheSumAndWhatStaysFree(t *testing.T) {
	for _, tc := range []struct {
		name            string
		projected, keep int64
		want            int64
	}{
		{"the projection, its margin, and what stays free", 1000, 500, 1600},
		{"nothing to stay free", 1000, 0, 1100},
		{"a negative floor is none", 1000, -500, 1100},
		{"nothing to write needs nothing", 0, 500, 0},
		{"a negative projection needs nothing", -1, 500, 0},
		{"the margin passes the largest number", math.MaxInt64, 1, math.MaxInt64},
		{"the floor passes it", 1000, math.MaxInt64 - 1000, math.MaxInt64},
		{"the largest floor", 1, math.MaxInt64, math.MaxInt64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := RequiredFreeBytes(tc.projected, tc.keep); got != tc.want {
				t.Errorf("RequiredFreeBytes(%d, %d) = %d, want %d", tc.projected, tc.keep, got, tc.want)
			}
		})
	}
}

// TestRoomIsDecidedAtTheByte: a volume with exactly what is required takes
// the conversion and one with a byte less does not; nothing required fits
// anywhere, and a sum at the largest number nowhere.
func TestRoomIsDecidedAtTheByte(t *testing.T) {
	for _, tc := range []struct {
		required, free int64
		want           bool
	}{
		{1600, 1600, true},
		{1600, 1599, false},
		{0, 0, true},
		{0, -1, true},
		{math.MaxInt64, math.MaxInt64, false},
		{math.MaxInt64 - 1, math.MaxInt64 - 1, true},
	} {
		if got := RoomFor(tc.required, tc.free); got != tc.want {
			t.Errorf("RoomFor(%d, %d) = %v, want %v", tc.required, tc.free, got, tc.want)
		}
	}
	if err := CheckRoom(1600, 1000, 500, "out", ProbeRoleVariants); err != nil {
		t.Errorf("CheckRoom with exactly the room = %v", err)
	}
	var short *InsufficientDiskSpaceError
	if err := CheckRoom(1599, 1000, 500, "out", ProbeRoleVariants); !errors.As(err, &short) ||
		*short != (InsufficientDiskSpaceError{ProjectedBytes: 1000, RequiredBytes: 1600, AvailableBytes: 1599, Dir: "out", Role: ProbeRoleVariants}) {
		t.Errorf("CheckRoom with a byte less = %#v, want the numbers it decided by", err)
	}
}

// TestSaturatingSumStopsAtTheLargestNumber: a wrapped sum is negative, which
// a pre-flight reads as nothing to write.
func TestSaturatingSumStopsAtTheLargestNumber(t *testing.T) {
	for _, tc := range []struct{ a, b, want int64 }{
		{1, 2, 3},
		{-5, 2, 2},
		{2, -5, 2},
		{-5, -5, 0},
		{math.MaxInt64, 1, math.MaxInt64},
		{1, math.MaxInt64, math.MaxInt64},
		{math.MaxInt64, math.MaxInt64, math.MaxInt64},
		{math.MaxInt64 - 1, 1, math.MaxInt64},
	} {
		if got := SaturatingSum(tc.a, tc.b); got != tc.want {
			t.Errorf("SaturatingSum(%d, %d) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

// floorTrack is a row of a batch fixture under Album.
type floorTrack struct {
	size        int64
	rate        float64
	bits        int
	isDSD       bool
	durationSec float64
}

func seedFloorTracks(t *testing.T, s *manifest.Store, rows ...floorTrack) {
	t.Helper()
	for i, r := range rows {
		codec, ext, ch := "FLAC", "flac", 2
		if r.isDSD {
			codec, ext = "DSF", "dsf"
		}
		tr := &manifest.Track{
			Path: fmt.Sprintf("Album/%d.%s", i+1, ext), Size: r.size, Codec: codec,
			SampleRate: &rows[i].rate, BitsPerSample: &rows[i].bits, IsDSD: &rows[i].isDSD, Channels: &ch,
		}
		if r.durationSec > 0 {
			tr.Duration = &rows[i].durationSec
		}
		if err := s.UpsertTrack(context.Background(), tr); err != nil {
			t.Fatal(err)
		}
	}
}

// The three submits over the fixture's folder.
func submitFloorUpscale(c *Coordinator, out string) (*SubmitResult, error) {
	return c.Submit(context.Background(), "Album", 192000, 24, out)
}

func submitFloorOptimize(c *Coordinator, out string) (*SubmitResult, error) {
	return c.SubmitOptimize(context.Background(), "Album", out)
}

func submitFloorPCM(c *Coordinator, out string) (*SubmitResult, error) {
	return c.SubmitPCMRender(context.Background(), "Album", out)
}

// TestABatchIsDecidedAtTheByte: with exactly its sum and what stays free on
// each volume it writes to, a batch is accepted, and with a byte less on any
// of them it is refused with the numbers. Each volume keeps the floor once:
// where the two directories are one volume, it is one sum with one floor.
func TestABatchIsDecidedAtTheByte(t *testing.T) {
	pcm := floorTrack{size: 1_000_000, rate: 96000, bits: 24}
	guarded := pcm
	guarded.durationSec = 1
	dsd := floorTrack{size: 1_000_000, rate: 2822400, bits: 1, isDSD: true, durationSec: 1}
	up := ProjectedSize(pcm.size, 96000, 24, 192000, 24, DefaultCompressionFactor(24))
	guard := (JobSpec{SourceDurationSec: 1, SourceChannels: 2, TargetSampleRate: 192000}).GuardTempBytes()
	scratch := (JobSpec{SourceIsDSD: true, SourceDurationSec: 1, SourceChannels: 2, TargetSampleRate: 176400}).RenderScratchBytes()
	render := ProjectedSize(dsd.size, 2822400, 1, 176400, 24, DefaultCompressionFactor(24))
	optimized := ProjectedSize(pcm.size, 96000, 24, 48000, 16, DefaultCompressionFactor(16))
	const lanes = 2

	for _, tc := range []struct {
		name   string
		tracks []floorTrack
		submit func(*Coordinator, string) (*SubmitResult, error)
		// shared says the two directories are one volume, whose sum is then
		// onScratch: a batch grades that one on the scratch directory.
		shared                bool
		onVariants, onScratch int64
	}{
		{"an upscale", []floorTrack{pcm, pcm}, submitFloorUpscale, false, 2 * up, 0},
		{"an optimize", []floorTrack{pcm, pcm}, submitFloorOptimize, false, 2 * optimized, 0},
		{"an upscale and its guard files", []floorTrack{guarded}, submitFloorUpscale, false, up, lanes * guard},
		{"an upscale and its guard files on one volume", []floorTrack{guarded}, submitFloorUpscale, true, 0, up + lanes*guard},
		{"a DSD render", []floorTrack{dsd}, submitFloorPCM, false, render, lanes * 2 * scratch},
		{"a DSD render on one volume", []floorTrack{dsd}, submitFloorPCM, true, 0, SharedVolumeHold(render, scratch, 0, lanes)},
	} {
		// short names the directory whose volume lacks one byte; "" none.
		for _, short := range []string{"", "variants", "scratch"} {
			if (short == "variants" && tc.onVariants == 0) || (short == "scratch" && tc.onScratch == 0) {
				continue
			}
			t.Run(tc.name+"/short="+short, func(t *testing.T) {
				s := openTempStoreForBatch(t)
				seedFloorTracks(t, s, tc.tracks...)
				c, _, _ := newTestCoordinatorWithStubbedPool(t, s)
				tempDir, outDir := t.TempDir(), t.TempDir()
				c.WithDSDRender(capsFn(dsdCapsOn)).WithRenderTempDir(tempDir).WithMinFree(func() int64 { return roomFloor })
				if got := c.laneCount(); got != lanes {
					t.Fatalf("laneCount = %d, want %d", got, lanes)
				}
				c.sameVolume = func(string, string) (bool, error) { return tc.shared, nil }
				free := map[string]int64{
					outDir:                    RequiredFreeBytes(tc.onVariants, roomFloor),
					renderScratchDir(tempDir): RequiredFreeBytes(tc.onScratch, roomFloor),
				}
				dir, need := outDir, tc.onVariants
				if short == "scratch" {
					dir, need = renderScratchDir(tempDir), tc.onScratch
				}
				if short != "" {
					free[dir]--
				}
				c.diskFree = func(dir string) (int64, error) { return free[dir], nil }

				res, err := tc.submit(c, outDir)
				if short == "" {
					if err != nil || res.EnqueuedCount != len(tc.tracks) {
						t.Fatalf("submit with exactly the room = %+v, %v; want %d files queued", res, err, len(tc.tracks))
					}
					graded := outDir
					if tc.shared {
						graded = renderScratchDir(tempDir)
					}
					if res.AvailableBytes != free[graded] {
						t.Errorf("the answer says %d bytes are free, want the %d of %q", res.AvailableBytes, free[graded], graded)
					}
					return
				}
				var refusal *InsufficientDiskSpaceError
				if !errors.As(err, &refusal) {
					t.Fatalf("submit with a byte less = %+v, %v; want an *InsufficientDiskSpaceError", res, err)
				}
				if want := RequiredFreeBytes(need, roomFloor); refusal.Dir != dir || refusal.RequiredBytes != want || refusal.AvailableBytes != want-1 {
					t.Errorf("refusal = %+v, want %d required of %q and one byte less available", refusal, want, dir)
				}
				if rows := batchRows(t, s); len(rows) != 0 {
					t.Errorf("a refused batch left the row %+v", rows)
				}
			})
		}
	}
}

// TestABatchAsksTheHostForWhatStaysFree: with no stand-in for the disk, the
// pre-flight asks the host's own free space, and reads what stays free there
// at each submit.
func TestABatchAsksTheHostForWhatStaysFree(t *testing.T) {
	s := openTempStoreForBatch(t)
	seedFloorTracks(t, s, floorTrack{size: 1000, rate: 96000, bits: 24})
	c, _, _ := newTestCoordinatorWithStubbedPool(t, s)
	keep := int64(math.MaxInt64)
	c.WithMinFree(func() int64 { return keep })
	_, err := submitFloorUpscale(c, t.TempDir())
	var refusal *InsufficientDiskSpaceError
	if !errors.As(err, &refusal) || refusal.RequiredBytes != math.MaxInt64 {
		t.Fatalf("submit with the largest floor = %v, want it refused for that number", err)
	}
	keep = 0
	if res, err := submitFloorUpscale(c, t.TempDir()); err != nil || res.EnqueuedCount != 1 {
		t.Errorf("submit once nothing has to stay free = %+v, %v; want the file queued", res, err)
	}
}

// TestABatchWhoseSumPassesTheLargestNumberIsRefused: each file projects to
// less than the largest number and together they pass it. A sum that wrapped
// would be negative, which needs no room at all. The volumes report the
// largest number free, and nothing has to stay free.
func TestABatchWhoseSumPassesTheLargestNumberIsRefused(t *testing.T) {
	huge := floorTrack{size: math.MaxInt64, rate: 96000, bits: 24}
	dsd := floorTrack{size: math.MaxInt64, rate: 2822400, bits: 1, isDSD: true, durationSec: 1}
	for _, tc := range []struct {
		name   string
		tracks []floorTrack
		submit func(*Coordinator, string) (*SubmitResult, error)
	}{
		{"an upscale", []floorTrack{{size: 1 << 62, rate: 96000, bits: 24}, {size: 1 << 62, rate: 96000, bits: 24}}, submitFloorUpscale},
		{"an optimize", []floorTrack{huge, huge, huge, huge, huge, huge}, submitFloorOptimize},
		{"a DSD render", []floorTrack{dsd, dsd}, submitFloorPCM},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openTempStoreForBatch(t)
			seedFloorTracks(t, s, tc.tracks...)
			c, _, _ := newTestCoordinatorWithStubbedPool(t, s)
			c.WithDSDRender(capsFn(dsdCapsOn)).WithRenderTempDir(t.TempDir())
			c.sameVolume = func(string, string) (bool, error) { return false, nil }
			c.diskFree = func(string) (int64, error) { return math.MaxInt64, nil }
			res, err := tc.submit(c, t.TempDir())
			var refusal *InsufficientDiskSpaceError
			if !errors.As(err, &refusal) || refusal.ProjectedBytes != math.MaxInt64 {
				t.Errorf("submit = %+v, %v; want it refused with a sum at the largest number", res, err)
			}
		})
	}
}
