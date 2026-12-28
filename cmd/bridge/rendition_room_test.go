package main

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/api"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/transcode"
)

// roomOutcome is what an on-demand enqueue answered about the pre-flight.
type roomOutcome int

const (
	// roomQueued: every gate passed, and the fixture's stopped pool answered.
	roomQueued roomOutcome = iota
	// roomRefused: api.ErrUpscaleNoRoom, carrying the numbers.
	roomRefused
	// roomUnchecked: the probe's own failure, before the pool.
	roomUnchecked
	// roomUnexpected: anything else.
	roomUnexpected
)

// roomOutcomeOf reads an enqueue's answer. Reaching the fixture's stopped
// pool is the proof that every gate before it passed.
func roomOutcomeOf(err error) roomOutcome {
	switch {
	case errors.Is(err, transcode.ErrPoolClosed), errors.Is(err, api.ErrUpscaleSourceMissing):
		return roomQueued
	case errors.Is(err, api.ErrUpscaleNoRoom) && errors.Is(err, transcode.ErrInsufficientDiskSpace):
		return roomRefused
	case err != nil && !errors.Is(err, api.ErrUpscaleNoRoom) &&
		strings.Contains(err.Error(), "check free space for the rendition"):
		return roomUnchecked
	}
	return roomUnexpected
}

// catchingQueue stands in for the pool: it keeps each job handed to it, in
// order, and answers every one with answer.
type catchingQueue struct {
	answer error
	jobs   []transcode.JobSpec
}

func (q *catchingQueue) Enqueue(spec transcode.JobSpec) error {
	q.jobs = append(q.jobs, spec)
	return q.answer
}

// folders is the temp folder of each job caught, in order.
func (q *catchingQueue) folders() []string {
	var out []string
	for _, job := range q.jobs {
		out = append(out, job.TempDir)
	}
	return out
}

// soxTempDirs is what follows each --temp of a sox command line: the
// directories sox is told to keep its temporary files in.
func soxTempDirs(args []string) []string {
	var out []string
	for i, arg := range args {
		if arg == "--temp" && i+1 < len(args) {
			out = append(out, args[i+1])
		}
	}
	return out
}

// roomCase is one row of TestAnOnDemandRenditionIsQueuedOnlyWhereItHasRoom.
type roomCase struct {
	name                     string
	dsd, upscale             bool
	seconds                  float64 // the PCM file's duration in its row; 0 is none
	channels                 int     // and its channels; 0 is none
	noFolder                 bool    // no temp folder is chosen (upscale.tempDir)
	shared                   bool    // the variants directory and the render scratch share a volume
	variants, scratch        int64   // free bytes the probe reports for each
	probeFails, compareFails bool
	scratchProbed            bool // whether the render scratch is probed on its own
	want                     roomOutcome
}

// TestAnOnDemandRenditionIsQueuedOnlyWhereItHasRoom: a client's request for
// a rendition is refused before it is queued when the variants volume has no
// room for the projected rendition, or a DSD render's scratch volume none for
// the two Stage A files it holds while it surveys, as the batch and the
// auto-optimize sweep refuse. It made no check: every request on a full
// volume queued a render that could only fail. Where the two directories
// share a volume the peak is those two files, or one of them beside the
// rendition, and that volume alone is probed.
//
// An upscale's scratch is the one file sox's gain guard keeps beside the
// rendition, sized from the source's duration and channels: 460,800,000
// bytes for five minutes of stereo at 192 kHz. A request for an upscale
// built its job without either and without the folder the owner chose
// (backlog B1866), so that file was never counted, and it went to the
// system's temp folder. A row with no duration still cannot say how large it
// is, so the variants volume alone is asked; one with no channels is counted
// as stereo; and every job queued names the folder chosen.
func TestAnOnDemandRenditionIsQueuedOnlyWhereItHasRoom(t *testing.T) {
	const gib = int64(1) << 30
	one := transcode.TempBytesForRender(2, 44100, 300)
	margin := transcode.DefaultDiskSafetyMargin
	oneFree := transcode.RequiredBytesWithMargin(one, margin)
	twoFree := transcode.RequiredBytesWithMargin(one*2, margin)
	// The PCM file is 1 MiB of 96 kHz / 24-bit, which upscales to 192 kHz / 24.
	mono, stereo := transcode.TempBytesForRender(1, 192000, 300), transcode.TempBytesForRender(2, 192000, 300)
	upscaled := transcode.ProjectedSize(1<<20, 96000, 24, 192000, 24, transcode.DefaultCompressionFactor(24))
	monoFree := transcode.RequiredBytesWithMargin(mono, margin)
	stereoFree := transcode.RequiredBytesWithMargin(stereo, margin)
	bothFree := transcode.RequiredBytesWithMargin(stereo+upscaled, margin)
	for _, tc := range []roomCase{
		{name: "PCM, room", variants: gib, scratch: gib},
		{name: "PCM, no room on the variants volume", variants: 100 << 10, scratch: gib, want: roomRefused},
		{name: "upscale, no room on the variants volume", upscale: true, variants: 100 << 10, scratch: gib, want: roomRefused},
		{name: "DSD, room on two volumes", dsd: true, variants: gib, scratch: gib, scratchProbed: true},
		{name: "DSD, no room for the scratch", dsd: true, variants: gib, scratch: 50 << 20, want: roomRefused, scratchProbed: true},
		{name: "DSD, room for one scratch file and not two", dsd: true, variants: gib, scratch: oneFree, want: roomRefused, scratchProbed: true},
		{name: "DSD, room for two scratch files", dsd: true, variants: gib, scratch: twoFree, scratchProbed: true},
		{name: "DSD, no room on the variants volume", dsd: true, variants: 10 << 10, scratch: gib, want: roomRefused},
		{name: "DSD, one volume with room for both", dsd: true, shared: true, variants: gib},
		{name: "DSD, one volume with room for one scratch and not two", dsd: true, shared: true, variants: oneFree, want: roomRefused},
		{name: "DSD, one volume with room for two scratches", dsd: true, shared: true, variants: twoFree},
		{name: "a volume the probe cannot read", variants: gib, scratch: gib, probeFails: true, want: roomUnchecked},
		{name: "volumes that cannot be compared", dsd: true, variants: gib, scratch: gib, compareFails: true, want: roomUnchecked},
		{name: "upscale, no room for the scratch", upscale: true, seconds: 300, channels: 2, variants: gib, scratch: 50 << 20, want: roomRefused, scratchProbed: true},
		{name: "upscale, one volume with room for either file and not for both", upscale: true, seconds: 300, channels: 2, shared: true, variants: stereoFree, want: roomRefused},
		{name: "upscale, one volume with room for both", upscale: true, seconds: 300, channels: 2, shared: true, variants: bothFree},
		{name: "upscale, no duration, a full scratch volume", upscale: true, variants: gib},
		{name: "upscale, no channels, room for a mono scratch", upscale: true, seconds: 300, variants: gib, scratch: monoFree, want: roomRefused, scratchProbed: true},
		{name: "upscale, no channels, room for a stereo scratch", upscale: true, seconds: 300, variants: gib, scratch: stereoFree, scratchProbed: true},
		{name: "upscale, no folder chosen, no room for the scratch", upscale: true, noFolder: true, seconds: 300, channels: 2, variants: gib, scratch: 50 << 20, want: roomRefused, scratchProbed: true},
	} {
		t.Run(tc.name, tc.run)
	}
}

func (tc roomCase) run(t *testing.T) {
	f := newAdapterFixture(t).withCaps(capsDSD)
	rel := "A/Album/01.flac"
	if tc.dsd {
		rel = "A/DSD/01.dsf"
		f.seed(t, rel, "DSF", 2822400, 1, true, "", 300, 2)
	} else {
		f.seed(t, rel, "FLAC", 96000, 24, false, "", tc.seconds, tc.channels)
	}
	if tc.noFolder {
		f.a.tempDir = func() string { return "" }
	}
	queue := &catchingQueue{answer: transcode.ErrPoolClosed} // as the fixture's stopped pool answers
	f.a.pool = queue
	var variantsProbed, scratchProbed bool
	f.a.diskFree = tc.probe(t, f.a.outputDir(), transcode.RenderScratchDir(f.a.renderTempDir()), &variantsProbed, &scratchProbed)
	f.a.sameVolume = func(string, string) (bool, error) {
		if tc.compareFails {
			return false, errors.New("stat: input/output error")
		}
		return tc.shared, nil
	}
	enqueue := f.a.EnqueueOptimize
	if tc.upscale {
		enqueue = f.a.EnqueueOne
	}
	if err := enqueue(rel); roomOutcomeOf(err) != tc.want {
		t.Errorf("enqueue = %v, outcome %d; want %d", err, roomOutcomeOf(err), tc.want)
	}
	if scratchProbed != tc.scratchProbed {
		t.Errorf("the render scratch was probed = %v, want %v", scratchProbed, tc.scratchProbed)
	}
	// An earlier gate can answer as the pool does (EnqueueOne reads a stopped
	// pool as a missing source), so an outcome the pre-flight decided needs
	// the variants volume probed.
	if (tc.want == roomQueued || tc.want == roomRefused) && !variantsProbed {
		t.Error("the variants volume was never probed")
	}
	// A request refused hands the queue nothing, and one that passes hands it
	// one job, whose scratch goes to the folder chosen.
	var folders []string
	if tc.want == roomQueued {
		folders = []string{f.a.renderTempDir()}
	}
	if got := queue.folders(); !slices.Equal(got, folders) {
		t.Errorf("the queue was handed jobs with the temp folders %q, want %q", got, folders)
	}
}

// probe is the free-space probe a row reports: its two volumes' free bytes,
// or its failure. It notes which volumes were asked.
func (tc roomCase) probe(t *testing.T, variantsDir, scratchDir string, variantsProbed, scratchProbed *bool) func(string) (int64, error) {
	return func(dir string) (int64, error) {
		switch {
		case tc.probeFails:
			return 0, errors.New("statfs: input/output error")
		case strings.HasPrefix(dir, variantsDir):
			*variantsProbed = true
			return tc.variants, nil
		case dir == scratchDir:
			*scratchProbed = true
			return tc.scratch, nil
		}
		t.Errorf("probed %q, neither the variants directory nor the render scratch", dir)
		return 0, errors.New("an unexpected probe")
	}
}

// TestAnUpscaleRequestQueuesAWholeJob: the job a request for an upscale
// queues names the folder upscale.tempDir gives at that request, where sox is
// then told to keep its gain guard's file, and carries the duration and the
// channels of the track's row, six channels here, so that the stereo an
// unknown count is read as cannot pass for them. It carried none of the three
// (backlog B1866). The rest is as it was: no kind, which transcode reads as
// an upscale, and not in the background. So the rendition keeps its name, the
// job its lane (TestRoutesToForegroundLane's row for a job of no kind), and
// upscaling's own switch is the one that stops it while it waits.
func TestAnUpscaleRequestQueuesAWholeJob(t *testing.T) {
	f := newAdapterFixture(t)
	const rel = "A/Album/01.flac"
	tr := f.seed(t, rel, "FLAC", 96000, 24, false, "", 300, 6)
	abs, err := f.a.resolver.Resolve(rel)
	if err != nil {
		t.Fatal(err)
	}
	queue := &catchingQueue{}
	f.a.pool = queue
	f.a.diskFree = func(string) (int64, error) { return 1 << 40, nil }
	f.a.sameVolume = func(string, string) (bool, error) { return false, nil }
	var folder string
	f.a.tempDir = func() string { return folder }
	for i, name := range []string{"the first folder", "the next one"} {
		folder = filepath.Join(t.TempDir(), name)
		if err := f.a.EnqueueOne(rel); err != nil || len(queue.jobs) != i+1 {
			t.Fatalf("request %d: %v, with %d job(s) queued in all; want one more", i+1, err, len(queue.jobs))
		}
		want := transcode.JobSpec{
			SourceAbsPath: abs, SourceLibraryRel: rel, SourceMTimeNS: tr.ModTime.UnixNano(), SourceSize: tr.Size,
			SourceSampleRate: 96000, SourceBits: 24, SourceChannels: 6, SourceDurationSec: 300,
			TargetSampleRate: 192000, TargetBits: 24, Quality: transcode.QualityVeryHigh,
			OutputDir: f.a.outputDir(), TempDir: folder,
		}
		job := queue.jobs[i]
		if job != want {
			t.Errorf("request %d queued\n%+v\nwant\n%+v", i+1, job, want)
		}
		if id := job.VariantID(); id != "upscaled-v2-192000-24" {
			t.Errorf("request %d queued the rendition %q", i+1, id)
		}
		args, _, _, _ := job.SoxArgs()
		if dirs := soxTempDirs(args); !slices.Equal(dirs, []string{transcode.RenderScratchDir(folder)}) {
			t.Errorf("request %d has sox keep its temporary files in %q, want %q", i+1, dirs, transcode.RenderScratchDir(folder))
		}
		for _, on := range []bool{true, false} {
			gates := renditionGates{upscale: func() bool { return on }} // the other two are closed
			if got := gates.admits(job); got != on {
				t.Errorf("request %d's job may run = %v with upscaling on = %v", i+1, got, on)
			}
		}
	}
}

// TestADSDRenderOnOneVolumeNeedsRoomForItsScratchAndItsRendition: a DSD
// render holds two Stage A scratches while it surveys, and one of them
// beside the rendition at Stage C. Where the volumes are separate the
// scratch volume needs the two files. Where they are one volume the peak
// is the larger of those two moments, and room for that peak queues even
// when the rendition added on top of both scratches would not fit.
func TestADSDRenderOnOneVolumeNeedsRoomForItsScratchAndItsRendition(t *testing.T) {
	f := newAdapterFixture(t).withCaps(capsDSD)
	const rel = "A/DSD/01.dsf"
	tr := f.seed(t, rel, "DSF", 2822400, 1, true, "", 300, 2)
	spec, err := buildOptimizeSpec(tr, filepath.Join(f.libDir, rel), f.a.outputDir(), f.a.renderTempDir(), capsDSD)
	if err != nil {
		t.Fatal(err)
	}
	spec.SourceSize = tr.Size // finalizeAndEnqueue's stamp, from the row
	one := spec.RenderScratchBytes()
	two := spec.TempVolumeBytes()
	if one <= 0 || two != one*2 {
		t.Fatalf("temp volume = %d, want two scratch files of %d", two, one)
	}
	projected := transcode.ProjectedSize(spec.SourceSize, spec.SourceSampleRate, spec.SourceBits,
		spec.TargetSampleRate, spec.TargetBits, transcode.DefaultCompressionFactor(spec.TargetBits))
	peak := transcode.RenditionHoldOnOneVolume(projected, one, two)
	over := projected + two
	if projected <= 0 || peak != two || over <= peak {
		t.Fatalf("premise: projected %d, two scratches %d, peak %d, rendition on top of both %d", projected, two, peak, over)
	}
	margin := transcode.DefaultDiskSafetyMargin
	scratchDir := transcode.RenderScratchDir(f.a.renderTempDir())
	need := func(scratchFree, variantsFree int64, shared bool, want roomOutcome, wantProbes int) {
		t.Helper()
		var probes int
		f.a.diskFree = func(dir string) (int64, error) {
			probes++
			if dir == scratchDir {
				return scratchFree, nil
			}
			return variantsFree, nil
		}
		f.a.sameVolume = func(string, string) (bool, error) { return shared, nil }
		err := f.a.EnqueueOptimize(rel)
		if got := roomOutcomeOf(err); got != want || probes != wantProbes {
			t.Errorf("shared=%v scratch=%d variants=%d: enqueue = %v, outcome %d after %d probe(s); want %d after %d",
				shared, scratchFree, variantsFree, err, got, probes, want, wantProbes)
		}
	}
	rendition := transcode.RequiredBytesWithMargin(projected, margin)
	need(transcode.RequiredBytesWithMargin(two, margin), rendition, false, roomQueued, 2)
	need(transcode.RequiredBytesWithMargin(one, margin), rendition, false, roomRefused, 2)
	need(0, transcode.RequiredBytesWithMargin(two, margin), true, roomQueued, 1)
	need(0, transcode.RequiredBytesWithMargin(one, margin), true, roomRefused, 1)
}

// TestTheOnDemandPreFlightSaysNothingOfADirectoryNothingHasWrittenYet: the
// pre-flight runs per request, and before the first render makes them the
// variants directory and the render scratch are missing on every request,
// so it probes their closest existing ancestors without the warning the
// sweep's and the batch's probe logs once a pass.
func TestTheOnDemandPreFlightSaysNothingOfADirectoryNothingHasWrittenYet(t *testing.T) {
	logs := loggingtest.Record(t)
	f := newAdapterFixture(t).withCaps(capsDSD)
	const rel = "A/DSD/01.dsf"
	f.seed(t, rel, "DSF", 2822400, 1, true, "", 300, 2)
	f.a.tempDir = func() string { return filepath.Join(t.TempDir(), "not-yet") }
	f.a.sameVolume = func(string, string) (bool, error) { return false, nil } // probe both
	for range 3 {
		if err := f.a.EnqueueOptimize(rel); roomOutcomeOf(err) != roomQueued {
			t.Fatalf("enqueue = %v, want the job to reach the pool", err)
		}
	}
	if lines := logs.Lines("disk probe: directory missing; probing nearest existing ancestor"); len(lines) != 0 {
		t.Errorf("the per-request pre-flight warned about a missing directory:\n%s", strings.Join(lines, "\n"))
	}
}
