package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/admin"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/transcode"
)

// The sweep's two lists, as sweepPages names them, and what the sweep logs
// when a page of either cannot be read.
const (
	optimizedList = "optimized"
	faithfulList  = "faithful"

	optimizedListWarning = "auto-optimize sweep: list candidates"
	faithfulListWarning  = "auto-optimize sweep: list superseded faithful renditions"
)

// sweepPage is one page a sweep read: the list it belongs to, how many rows
// the sweep asked for, and the rows it got.
type sweepPage struct {
	list  string
	limit int
	rows  []manifest.AutoOptimizeCandidate
}

// sweepPages stands between a sweep and its store and keeps every page the
// sweep reads. before, when set, runs just ahead of a read, whose number it
// gets counted from 1 within the list: rows or an error it returns are the
// read's answer, and nil, nil leaves the read to the store. A test calls
// sweepOnce on its own goroutine, so nothing here is locked.
type sweepPages struct {
	renditionCandidates
	before func(list string, page int) ([]manifest.AutoOptimizeCandidate, error)
	read   []sweepPage
}

func (p *sweepPages) ListAutoOptimizeCandidates(ctx context.Context, after manifest.CandidatePosition, limit int, opts manifest.EligibilityOpts) ([]manifest.AutoOptimizeCandidate, error) {
	return p.page(optimizedList, limit, func() ([]manifest.AutoOptimizeCandidate, error) {
		return p.renditionCandidates.ListAutoOptimizeCandidates(ctx, after, limit, opts)
	})
}

func (p *sweepPages) ListSupersededPCMRenditions(ctx context.Context, after manifest.CandidatePosition, limit int, opts manifest.EligibilityOpts) ([]manifest.AutoOptimizeCandidate, error) {
	return p.page(faithfulList, limit, func() ([]manifest.AutoOptimizeCandidate, error) {
		return p.renditionCandidates.ListSupersededPCMRenditions(ctx, after, limit, opts)
	})
}

func (p *sweepPages) page(list string, limit int, fromStore func() ([]manifest.AutoOptimizeCandidate, error)) ([]manifest.AutoOptimizeCandidate, error) {
	var rows []manifest.AutoOptimizeCandidate
	var err error
	if p.before != nil {
		rows, err = p.before(list, p.count(list)+1)
	}
	if rows == nil && err == nil {
		rows, err = fromStore()
	}
	p.read = append(p.read, sweepPage{list: list, limit: limit, rows: rows})
	return rows, err
}

// count is how many pages of list the sweep has read.
func (p *sweepPages) count(list string) int {
	n := 0
	for _, page := range p.read {
		if page.list == list {
			n++
		}
	}
	return n
}

// paths is every row the sweep was handed, in order.
func (p *sweepPages) paths() []string {
	var out []string
	for _, page := range p.read {
		for _, c := range page.rows {
			out = append(out, c.Path)
		}
	}
	return out
}

// newPagingFixture is newAutoOptimizeFixture with the pages its sweep reads
// recorded.
func newPagingFixture(t *testing.T) (*autoOptimizeFixture, *sweepPages) {
	t.Helper()
	f := newAutoOptimizeFixture(t)
	pages := &sweepPages{renditionCandidates: f.store}
	f.sweeper.store = pages
	return f, pages
}

// seedRowsOnly puts n hi-res rows of codec in the library and no file for any
// of them, and returns their paths in the order the sweep lists them. One
// batch writes them, so they share one stamp. The sweep passes over each: an
// ALAC row where nothing decodes ALAC, which it asks before it looks for the
// file, and a FLAC row because its file is not there. scannedSparseFile with
// 4096 bytes gives a row its file.
func (f *autoOptimizeFixture) seedRowsOnly(t *testing.T, codec string, n int) []string {
	t.Helper()
	paths := make([]string, 0, n)
	rows := make([]*manifest.Track, 0, n)
	for i := range n {
		rel := fmt.Sprintf("New/%04d.%s", i, map[string]string{"ALAC": "m4a", "FLAC": "flac"}[codec])
		rate, bits, dsd := 96000.0, 24, false
		paths = append(paths, rel)
		rows = append(rows, &manifest.Track{
			Path: rel, Size: 4096, ModTime: time.Unix(1700000000, 0),
			SampleRate: &rate, BitsPerSample: &bits, Codec: codec, IsDSD: &dsd,
		})
	}
	if err := f.store.UpsertTrackBatch(context.Background(), rows); err != nil {
		t.Fatalf("UpsertTrackBatch: %v", err)
	}
	return paths
}

// wholeFaithfulPage is a full page of the faithful list: rows for DSD files
// that are not there, newer than any the store holds, and then last.
func wholeFaithfulPage(last ...manifest.AutoOptimizeCandidate) []manifest.AutoOptimizeCandidate {
	page := make([]manifest.AutoOptimizeCandidate, 0, autoOptimizePageRows)
	for i := range autoOptimizePageRows - len(last) {
		page = append(page, manifest.AutoOptimizeCandidate{
			Path: fmt.Sprintf("Gone/%04d.dsf", i), Size: 1 << 20, Codec: "DSF", IsDSD: true,
			SampleRate: 2822400, BitsPerSample: 1, IndexedAt: math.MaxInt64,
		})
	}
	return append(page, last...)
}

// faithfulMoves is the store's faithful list, whole.
func (f *autoOptimizeFixture) faithfulMoves(t *testing.T) []manifest.AutoOptimizeCandidate {
	t.Helper()
	rows, err := f.store.ListSupersededPCMRenditions(context.Background(), manifest.CandidatePosition{},
		autoOptimizePageRows, manifest.EligibilityOpts{DSDRender: true})
	if err != nil || len(rows) == 0 {
		t.Fatalf("fixture broken: ListSupersededPCMRenditions = %d rows, %v", len(rows), err)
	}
	return rows
}

// rendersDSD is the capability of a host that renders DSD.
func rendersDSD() transcode.DSDRenderCaps { return cliCapsDSD }

// TestAutoOptimizeSweepGoesPastTheRowsItPassesOver: a row the sweep looks at
// and queues nothing for uses up none of its cap. Until backlog B1861 a sweep
// listed as many rows as its cap and stopped there, so once the newest rows
// were all of that kind, no sweep ever reached an older one.
func TestAutoOptimizeSweepGoesPastTheRowsItPassesOver(t *testing.T) {
	const old = "Old/01.flac"

	t.Run("one row and a cap of one", func(t *testing.T) {
		ffmpegOnPath(t, false)
		f := newAutoOptimizeFixture(t)
		f.sweeper.soxInfo = stockSox
		f.sweeper.maxPerSweep = func() int { return 1 }
		f.seedTrack(t, old, 4096)
		f.seedALACTrack(t, "New/01.m4a", 4096)

		counts := sweepOnceOrFail(t, f)
		if got := sweptPaths(f); !slices.Equal(got, []string{old}) {
			t.Errorf("swept %v, want the FLAC behind the ALAC nothing here decodes", got)
		}
		if counts.Ineligible != 1 {
			t.Errorf("Ineligible = %d, want 1", counts.Ineligible)
		}
	})

	for _, tc := range []struct {
		name  string
		codec string
		// changed gives each row a file of another size than the row's.
		changed bool
		tally   func(*admin.AutoOptimizeSweepCounts) int
	}{
		{"more than a page that nothing decodes", "ALAC", false,
			func(c *admin.AutoOptimizeSweepCounts) int { return c.Ineligible }},
		{"more than a page whose files are not there", "FLAC", false,
			func(c *admin.AutoOptimizeSweepCounts) int { return c.Unresolvable }},
		{"more than a page whose files changed since the scan", "FLAC", true,
			func(c *admin.AutoOptimizeSweepCounts) int { return c.ChangedSinceScan }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ffmpegOnPath(t, false)
			f, pages := newPagingFixture(t)
			f.sweeper.soxInfo = stockSox
			f.sweeper.maxPerSweep = func() int { return 1 }
			f.seedTrack(t, old, 4096)
			passed := f.seedRowsOnly(t, tc.codec, autoOptimizePageRows+1)
			if tc.changed {
				for _, rel := range passed {
					f.scannedSparseFile(t, rel, 0)
				}
			}

			counts := sweepOnceOrFail(t, f)
			if got := sweptPaths(f); !slices.Equal(got, []string{old}) {
				t.Errorf("swept %v, want the FLAC behind the %d rows passed over", got, len(passed))
			}
			if got, want := pages.paths(), append(slices.Clone(passed), old); !slices.Equal(got, want) {
				t.Errorf("the sweep was handed %d rows, want each of the %d once, in the list's order", len(got), len(want))
			}
			if got := tc.tally(counts); got != len(passed) {
				t.Errorf("tallied %d of the rows passed over, want %d: every row looked at is counted, not the cap's worth", got, len(passed))
			}
			if want := len(passed) + 1; counts.Remaining != want {
				t.Errorf("Remaining = %d, want %d: the whole list, not a page of it", counts.Remaining, want)
			}
			// What the rows above were chosen for: a page's edge inside a stamp.
			if len(pages.read) != 2 || len(pages.read[0].rows) != autoOptimizePageRows {
				t.Fatalf("the sweep read %d pages, want a full one and the rest", len(pages.read))
			}
			before, after := pages.read[0].rows[autoOptimizePageRows-1], pages.read[1].rows[0]
			if before.IndexedAt == 0 || before.IndexedAt != after.IndexedAt {
				t.Errorf("fixture broken: the rows on the two sides of the page's edge are stamped %d and %d, want one stamp",
					before.IndexedAt, after.IndexedAt)
			}
		})
	}
}

// TestAutoOptimizeSweepPagesWhileItsListMoves: the list changes under the
// sweep, and the next page still starts at the first row not looked at.
func TestAutoOptimizeSweepPagesWhileItsListMoves(t *testing.T) {
	// The finished row is no longer listed, so everything behind it moves up
	// by one, and an offset of one page would pass over Old/01.flac.
	t.Run("a job of the first page finishes", func(t *testing.T) {
		f, pages := newPagingFixture(t)
		f.seedTrack(t, "Old/01.flac", 4096)
		first := f.seedRowsOnly(t, "FLAC", autoOptimizePageRows)
		f.scannedSparseFile(t, first[0], 4096)
		pages.before = func(_ string, page int) ([]manifest.AutoOptimizeCandidate, error) {
			if page == 2 {
				job, ok := sweptJob(t, f, first[0])
				if !ok {
					t.Fatalf("fixture broken: the first page queued %v, want %s", sweptPaths(f), first[0])
				}
				f.seedRendition(t, first[0], job.VariantID(), job.TargetSampleRate, job.TargetBits)
			}
			return nil, nil
		}

		counts := sweepOnceOrFail(t, f)
		if got, want := sweptPaths(f), []string{first[0], "Old/01.flac"}; !slices.Equal(got, want) {
			t.Errorf("swept %v, want %v", got, want)
		}
		// The list is one shorter than it was: the finished row has left it.
		if counts.Remaining != len(first) {
			t.Errorf("Remaining = %d, want %d", counts.Remaining, len(first))
		}
	})

	t.Run("a row not looked at yet moves to the top", func(t *testing.T) {
		f, pages := newPagingFixture(t)
		f.seedTrack(t, "Old/b.flac", 4096)
		f.seedTrack(t, "Old/a.flac", 4096)
		first := f.seedRowsOnly(t, "FLAC", autoOptimizePageRows)
		pages.before = func(_ string, page int) ([]manifest.AutoOptimizeCandidate, error) {
			if page == 2 {
				f.seedTrack(t, "Old/a.flac", 8192) // a scan reads a new version
			}
			return nil, nil
		}

		sweepOnceOrFail(t, f)
		if got, want := pages.paths(), append(slices.Clone(first), "Old/b.flac"); !slices.Equal(got, want) {
			t.Errorf("the sweep was handed %d rows, want %d: none twice, and none missed but the one that moved", len(got), len(want))
		}
		pages.before = nil
		sweepOnceOrFail(t, f)
		if got, want := sweptPaths(f), []string{"Old/b.flac", "Old/a.flac", "Old/b.flac"}; !slices.Equal(got, want) {
			t.Errorf("two sweeps queued %v, want %v: the next one meets the moved row first", got, want)
		}
	})
}

// TestAutoOptimizeSweepPagesTheFaithfulListToo: the second list goes past a
// whole page of rows it passes over as the first does.
func TestAutoOptimizeSweepPagesTheFaithfulListToo(t *testing.T) {
	f, pages := newPagingFixture(t)
	f.sweeper.dsdCaps = rendersDSD
	seedSchemaMoveLibrary(t, f)
	pages.before = func(list string, page int) ([]manifest.AutoOptimizeCandidate, error) {
		if list == faithfulList && page == 1 {
			return wholeFaithfulPage(), nil
		}
		return nil, nil
	}

	counts := sweepOnceOrFail(t, f)
	v := transcode.DSDRenditionSchemaVersion
	checkSweptJobIDs(t, f, sweptJobsByID(f), []string{
		"A/DSD/03.dsf optimized-dsd-" + v + "-48000-16",
		"A/DSD/03.dsf pcm-" + v + "-192000-24",
		"A/DSD/01.dsf pcm-" + v + "-176400-24",
	})
	if counts.Unresolvable != autoOptimizePageRows {
		t.Errorf("Unresolvable = %d, want %d", counts.Unresolvable, autoOptimizePageRows)
	}
}

// TestAutoOptimizeSweepCapCountsEveryJobHandedOver: the cap bounds the jobs a
// sweep hands to the queue, over both lists and whatever the queue answers. A
// sweep that runs while the last one's jobs still wait then queues no more
// beside them, and a queue that refuses every job costs one warning for each
// job of the cap, not for each row of the library.
func TestAutoOptimizeSweepCapCountsEveryJobHandedOver(t *testing.T) {
	for _, tc := range []struct {
		name     string
		answer   error
		inflight int
		warnings int
	}{
		{"all in flight already", transcode.ErrDuplicateInflight, 2, 0},
		{"an error for each", errors.New("boom"), 0, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := loggingtest.Record(t)
			f := newAutoOptimizeFixture(t)
			for _, rel := range []string{"A/Al/01.flac", "A/Al/02.flac", "A/Al/03.flac", "A/Al/04.flac"} {
				f.seedTrack(t, rel, 4096)
			}
			f.sweeper.maxPerSweep = func() int { return 2 }
			handed := 0
			f.sweeper.enqueue = func(transcode.JobSpec) error {
				handed++
				return tc.answer
			}

			counts := sweepOnceOrFail(t, f)
			if handed != 2 {
				t.Errorf("handed %d jobs to the queue, want the cap's 2", handed)
			}
			if counts.AlreadyInflight != tc.inflight {
				t.Errorf("AlreadyInflight = %d, want %d", counts.AlreadyInflight, tc.inflight)
			}
			if got := rec.Failures("auto-optimize sweep: enqueue failed"); len(got) != tc.warnings {
				t.Errorf("logged %d warnings, want %d: %q", len(got), tc.warnings, got)
			}
		})
	}

	t.Run("the first list's jobs leave the second none", func(t *testing.T) {
		f := newAutoOptimizeFixture(t)
		f.sweeper.dsdCaps = rendersDSD
		f.sweeper.maxPerSweep = func() int { return 1 }
		seedSchemaMoveLibrary(t, f)
		var handed []string
		f.sweeper.enqueue = func(spec transcode.JobSpec) error {
			handed = append(handed, spec.SourceLibraryRel+" "+spec.VariantID())
			return transcode.ErrDuplicateInflight
		}

		sweepOnceOrFail(t, f)
		want := []string{"A/DSD/03.dsf optimized-dsd-" + transcode.DSDRenditionSchemaVersion + "-48000-16"}
		if !slices.Equal(handed, want) {
			t.Errorf("handed over %v, want %v: that job spent the cap, though it was in flight already", handed, want)
		}
	})
}

// TestAutoOptimizeSweepWithNoCapReadsNoPage: a cap of zero or less stops the
// sweep before its first page, which is longer than any small cap. The rest
// of the counts are reported all the same.
func TestAutoOptimizeSweepWithNoCapReadsNoPage(t *testing.T) {
	for _, limit := range []int{0, -1} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			f, pages := newPagingFixture(t)
			f.sweeper.dsdCaps = rendersDSD
			f.sweeper.maxPerSweep = func() int { return limit }
			seedSchemaMoveLibrary(t, f)

			counts := sweepOnceOrFail(t, f)
			if len(pages.read) != 0 || f.submitted.count() != 0 {
				t.Errorf("read %d pages and queued %v, want neither", len(pages.read), sweptPaths(f))
			}
			if counts.Remaining != 3 {
				t.Errorf("Remaining = %d, want 3", counts.Remaining)
			}
		})
	}
}

// projectedBytes is what the sweep charges the renditions' volume for job.
func projectedBytes(job transcode.JobSpec) int64 {
	return transcode.ProjectedSize(job.SourceSize, job.SourceSampleRate, job.SourceBits,
		job.TargetSampleRate, job.TargetBits, transcode.DefaultCompressionFactor(job.TargetBits))
}

// TestAutoOptimizeSweepKeepsOneDiskSumOverItsPages: what the first page's
// jobs will take still counts when the second page is looked at.
func TestAutoOptimizeSweepKeepsOneDiskSumOverItsPages(t *testing.T) {
	const floor int64 = 1 << 20
	f, pages := newPagingFixture(t)
	f.seedTrack(t, "Old/01.flac", 4096)
	first := f.seedRowsOnly(t, "FLAC", autoOptimizePageRows)
	f.scannedSparseFile(t, first[0], 4096)

	// Both jobs are this size, and there is room for one and a half of them.
	projected := transcode.ProjectedSize(4096, 96000, 24, 48000, 16, transcode.DefaultCompressionFactor(16))
	f.sweeper.minFreeBytes = func() int64 { return floor }
	f.sweeper.diskFree = func(string) (int64, error) { return floor + projected + projected/2, nil }

	counts := sweepOnceOrFail(t, f)
	if len(pages.read) != 2 {
		t.Errorf("read %d pages, want 2: the job that does not fit is on the second", len(pages.read))
	}
	if got := sweptPaths(f); !slices.Equal(got, []string{first[0]}) || !counts.DiskFloorReached {
		t.Errorf("swept %v, DiskFloorReached = %t; want %s alone, and the floor", got, counts.DiskFloorReached, first[0])
	}
	if counts.ProjectedBytes != projected {
		t.Errorf("ProjectedBytes = %d, want %d, the one job's", counts.ProjectedBytes, projected)
	}
}

// TestAutoOptimizeSweepKeepsOneDiskSumOverBothLists: where the renditions and
// the render scratch share one volume, and the reading taken for the scratch
// is the lower one, the second list stops where one long list would have. The
// sweep used to take the first list's jobs off the other reading alone, which
// the lower one then hid.
func TestAutoOptimizeSweepKeepsOneDiskSumOverBothLists(t *testing.T) {
	const floor int64 = 1 << 20
	f := newAutoOptimizeFixture(t)
	f.sweeper.dsdCaps = rendersDSD
	f.sweeper.maxPerSweep = func() int { return 2 }
	f.sweeper.minFreeBytes = func() int64 { return floor }
	f.sweeper.tempDir = func() string { return "/scratch/render" }
	f.sweeper.sameVolume = func(string, string) (bool, error) { return true, nil }
	scratchFree := int64(1 << 50)
	f.sweeper.diskFree = func(dir string) (int64, error) {
		if dir == transcode.RenderScratchDir("/scratch/render") {
			return scratchFree, nil
		}
		return 1 << 50, nil
	}
	seedSchemaMoveLibrary(t, f)

	// With room for everything: one compact job, then one faithful job.
	sweepOnceOrFail(t, f)
	jobs := f.submitted.snapshot()
	if len(jobs) != 2 || jobs[0].Kind != transcode.JobKindOptimize || jobs[1].Kind != transcode.JobKindPCMRender {
		t.Fatalf("fixture broken: swept %v, want a job of each list", sweptPaths(f))
	}
	compact, faithful := projectedBytes(jobs[0]), projectedBytes(jobs[1])
	// What one lane rendering the faithful job holds at its peak.
	peak := transcode.SharedVolumeHold(faithful, jobs[1].RenderScratchBytes(), jobs[1].GuardTempBytes(), 1)

	for _, tc := range []struct {
		name      string
		free      int64
		enqueued  int
		projected int64
	}{
		{"room for both", floor + compact + peak, 2, compact + faithful},
		{"one byte less", floor + compact + peak - 1, 1, compact},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scratchFree = tc.free
			counts := sweepOnceOrFail(t, f)
			if counts.Enqueued != tc.enqueued || counts.DiskFloorReached != (tc.enqueued == 1) {
				t.Errorf("Enqueued = %d, DiskFloorReached = %t; want %d, %t",
					counts.Enqueued, counts.DiskFloorReached, tc.enqueued, tc.enqueued == 1)
			}
			if counts.ProjectedBytes != tc.projected {
				t.Errorf("ProjectedBytes = %d, want %d", counts.ProjectedBytes, tc.projected)
			}
		})
	}
}

// TestAutoOptimizeSweepWithoutItsFirstPageReportsNothing: with no page of the
// first list read, the sweep has no result, and the last good one stays.
func TestAutoOptimizeSweepWithoutItsFirstPageReportsNothing(t *testing.T) {
	rec := loggingtest.Record(t)
	f, pages := newPagingFixture(t)
	f.sweeper.dsdCaps = rendersDSD
	seedSchemaMoveLibrary(t, f)
	pages.before = func(string, int) ([]manifest.AutoOptimizeCandidate, error) {
		return nil, errors.New("disk I/O error")
	}

	if counts := f.sweeper.sweepOnce(context.Background()); counts != nil {
		t.Errorf("sweepOnce = %+v, want nil", counts)
	}
	if len(pages.read) != 1 {
		t.Errorf("read %d pages, want 1: the one that failed ends the sweep", len(pages.read))
	}
	if got := rec.Failures(); len(got) != 1 || len(rec.Failures(optimizedListWarning)) != 1 {
		t.Errorf("logged %q, want one warning, %q", got, optimizedListWarning)
	}
}

// TestAutoOptimizeSweepReportsWhatItDidBeforeAPageFailed: a page that fails
// after the first list's first ends its own list, with the list's warning.
// What the sweep did until then is reported, be it only rows passed over, and
// after the first list the second still gets its turn.
func TestAutoOptimizeSweepReportsWhatItDidBeforeAPageFailed(t *testing.T) {
	broken := errors.New("disk I/O error")

	for _, queued := range []int{1, 0} {
		t.Run(fmt.Sprintf("the first list's second page, %d queued", queued), func(t *testing.T) {
			rec := loggingtest.Record(t)
			f, pages := newPagingFixture(t)
			f.sweeper.dsdCaps = rendersDSD
			first := f.seedRowsOnly(t, "FLAC", autoOptimizePageRows)
			if queued == 1 {
				f.scannedSparseFile(t, first[0], 4096)
			}
			pages.before = func(list string, page int) ([]manifest.AutoOptimizeCandidate, error) {
				if list == optimizedList && page == 2 {
					return nil, broken
				}
				return nil, nil
			}

			counts := sweepOnceOrFail(t, f)
			if want := len(first) - queued; counts.Enqueued != queued || counts.Unresolvable != want {
				t.Errorf("Enqueued/Unresolvable = %d/%d, want %d/%d", counts.Enqueued, counts.Unresolvable, queued, want)
			}
			if got := rec.Failures(); len(got) != 1 || len(rec.Failures(optimizedListWarning)) != 1 {
				t.Errorf("logged %q, want one warning, %q", got, optimizedListWarning)
			}
			if got := pages.count(faithfulList); got != 1 {
				t.Errorf("read %d pages of the second list, want 1", got)
			}
		})
	}

	// The second list's first page, and its second behind a full one that
	// holds the two faithful renditions to move.
	for _, tc := range []struct {
		name         string
		page         int
		enqueued     int
		unresolvable int
		moved        int
	}{
		{"the second list's first page", 1, 1, 0, 0},
		{"the second list's second page", 2, 3, autoOptimizePageRows - 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := loggingtest.Record(t)
			f, pages := newPagingFixture(t)
			f.sweeper.dsdCaps = rendersDSD
			seedSchemaMoveLibrary(t, f)
			moves := f.faithfulMoves(t)
			pages.before = func(list string, page int) ([]manifest.AutoOptimizeCandidate, error) {
				switch {
				case list == optimizedList:
					return nil, nil
				case page == tc.page:
					return nil, broken
				}
				return wholeFaithfulPage(moves...), nil
			}

			counts := sweepOnceOrFail(t, f)
			if counts.Enqueued != tc.enqueued || counts.Unresolvable != tc.unresolvable {
				t.Errorf("Enqueued/Unresolvable = %d/%d, want %d/%d",
					counts.Enqueued, counts.Unresolvable, tc.enqueued, tc.unresolvable)
			}
			if got := rec.Failures(); len(got) != 1 || len(rec.Failures(faithfulListWarning)) != 1 {
				t.Errorf("logged %q, want one warning, %q", got, faithfulListWarning)
			}
			if got := rec.Lines("auto-optimize sweep: faithful renditions moved to the current DSD schema"); len(got) != tc.moved {
				t.Errorf("said %d times that faithful renditions moved, want %d: %q", len(got), tc.moved, got)
			}
		})
	}
}

// TestAutoOptimizeSweepCancelledDuringAPageReportsNothing: whichever page a
// shutdown stops, and whatever the sweep queued before it, there is no result
// and no warning.
func TestAutoOptimizeSweepCancelledDuringAPageReportsNothing(t *testing.T) {
	for _, tc := range []struct {
		list string
		page int
	}{
		{optimizedList, 2},
		{faithfulList, 1},
		{faithfulList, 2},
	} {
		t.Run(fmt.Sprintf("page %d of the %s list", tc.page, tc.list), func(t *testing.T) {
			rec := loggingtest.Record(t)
			f, pages := newPagingFixture(t)
			f.sweeper.dsdCaps = rendersDSD
			seedSchemaMoveLibrary(t, f)
			moves := f.faithfulMoves(t)
			if tc.list == optimizedList {
				first := f.seedRowsOnly(t, "FLAC", autoOptimizePageRows)
				f.scannedSparseFile(t, first[0], 4096)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			pages.before = func(list string, page int) ([]manifest.AutoOptimizeCandidate, error) {
				if list != tc.list {
					return nil, nil
				}
				if page == tc.page {
					cancel() // the store's own read then answers for it
					return nil, nil
				}
				if list == faithfulList {
					return wholeFaithfulPage(moves...), nil
				}
				return nil, nil
			}

			if counts := f.sweeper.sweepOnce(ctx); counts != nil {
				t.Errorf("sweepOnce = %+v, want nil", counts)
			}
			if ctx.Err() == nil || f.submitted.count() == 0 {
				t.Errorf("the sweep queued %v and read %d pages; want a job queued, and then the page that is cancelled",
					sweptPaths(f), len(pages.read))
			}
			if got := rec.Failures(); len(got) != 0 {
				t.Errorf("logged %q, want nothing: a shutdown is no fault", got)
			}
		})
	}
}

// TestAutoOptimizeSweepStopsMakingDSDCopiesOnceTheyAreSwitchedOff: the switch
// counts for the very next row, not from the next sweep on. The library offers
// a job of the first list and two of the second.
func TestAutoOptimizeSweepStopsMakingDSDCopiesOnceTheyAreSwitchedOff(t *testing.T) {
	for _, tc := range []struct {
		name string
		off  int // the job after which the switch goes off
	}{{"in the first list", 1}, {"in the second list", 2}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAutoOptimizeFixture(t)
			f.seedTrack(t, "Old/01.flac", 4096)
			seedSchemaMoveLibrary(t, f)
			dsdJobs := func() int {
				n := 0
				for _, job := range f.submitted.snapshot() {
					if job.SourceIsDSD {
						n++
					}
				}
				return n
			}
			f.sweeper.dsdCaps = func() transcode.DSDRenderCaps {
				if dsdJobs() >= tc.off {
					return transcode.DSDRenderCaps{}
				}
				return rendersDSD()
			}

			sweepOnceOrFail(t, f)
			if got := dsdJobs(); got != tc.off {
				t.Errorf("queued %v, %d of them DSD; want %d", sweptPaths(f), got, tc.off)
			}
			if !slices.Contains(sweptPaths(f), "Old/01.flac") {
				t.Errorf("queued %v, want the FLAC too: the switch is for DSD alone", sweptPaths(f))
			}
		})
	}
}

// TestAutoOptimizeSweepAsksTheHostOnce: a sweep judges every row that is not
// DSD by one reading of the host's tools, whatever installs or removes them
// meanwhile.
func TestAutoOptimizeSweepAsksTheHostOnce(t *testing.T) {
	t.Run("the sox probe", func(t *testing.T) {
		f := newAutoOptimizeFixture(t)
		seedSchemaMoveLibrary(t, f)
		f.sweeper.dsdCaps = rendersDSD
		probes := 0
		f.sweeper.soxInfo = func() (transcode.SoxInfo, error) {
			probes++
			return stockSox()
		}

		if counts := sweepOnceOrFail(t, f); counts.Enqueued != 3 {
			t.Fatalf("fixture broken: swept %v, want a job of the first list and two of the second", sweptPaths(f))
		}
		if probes != 1 {
			t.Errorf("read the sox probe %d times, want once", probes)
		}
	})

	// The second ALAC is on the second page, and ffmpeg leaves the host once
	// the first is queued.
	t.Run("ffmpeg", func(t *testing.T) {
		ffmpegOnPath(t, true)
		f, pages := newPagingFixture(t)
		f.sweeper.soxInfo = stockSox
		f.seedALACTrack(t, "Old/01.m4a", 4096)
		f.seedRowsOnly(t, "FLAC", autoOptimizePageRows)
		f.seedALACTrack(t, "Newest/01.m4a", 4096)
		f.sweeper.enqueue = func(spec transcode.JobSpec) error {
			ffmpegOnPath(t, false)
			return f.submitted.enqueue(spec)
		}

		sweepOnceOrFail(t, f)
		want := []string{"Newest/01.m4a", "Old/01.m4a"}
		if got := sweptPaths(f); !slices.Equal(got, want) || len(pages.read) != 2 {
			t.Errorf("swept %v over %d pages, want %v over 2", got, len(pages.read), want)
		}
		if counts := sweepOnceOrFail(t, f); counts.Enqueued != 0 || counts.Ineligible != 2 {
			t.Errorf("the next sweep: Enqueued/Ineligible = %d/%d, want 0/2, by a reading of its own",
				counts.Enqueued, counts.Ineligible)
		}
	})
}

// TestAutoOptimizeSweepPageHoldsFiveHundredRowsOrTheCap: pages are no smaller
// than that, so a library of rows passed over takes few reads.
func TestAutoOptimizeSweepPageHoldsFiveHundredRowsOrTheCap(t *testing.T) {
	for _, tc := range []struct{ limit, want int }{{100, 500}, {700, 700}} {
		t.Run(fmt.Sprintf("a cap of %d", tc.limit), func(t *testing.T) {
			f, pages := newPagingFixture(t)
			f.sweeper.maxPerSweep = func() int { return tc.limit }
			f.seedTrack(t, "A/Al/01.flac", 4096)

			sweepOnceOrFail(t, f)
			if len(pages.read) != 1 || pages.read[0].limit != tc.want {
				t.Errorf("the sweep read %d pages, the first of %d rows; want 1 of %d",
					len(pages.read), pages.read[0].limit, tc.want)
			}
		})
	}
}

// TestAutoOptimizeSweepReadsNoPagePastItsEnd: once the cap is spent, the
// queue full or the disk floor reached, neither list is read any further,
// however much of it is left.
func TestAutoOptimizeSweepReadsNoPagePastItsEnd(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func(*autoOptimizeFixture)
	}{
		{"the cap is spent", func(f *autoOptimizeFixture) { f.sweeper.maxPerSweep = func() int { return 1 } }},
		{"the queue is full", func(f *autoOptimizeFixture) { f.submitted.failWith(transcode.ErrQueueFull) }},
		{"the disk floor", func(f *autoOptimizeFixture) { f.sweeper.minFreeBytes = func() int64 { return 1 << 50 } }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, pages := newPagingFixture(t)
			f.sweeper.dsdCaps = rendersDSD
			seedSchemaMoveLibrary(t, f)
			first := f.seedRowsOnly(t, "FLAC", autoOptimizePageRows)
			f.scannedSparseFile(t, first[0], 4096)
			tc.end(f)

			counts := sweepOnceOrFail(t, f)
			if len(pages.read) != 1 || counts.Unresolvable != 0 {
				t.Errorf("read %d pages and passed over %d rows after the first row ended the sweep, want 1 and 0",
					len(pages.read), counts.Unresolvable)
			}
		})
	}
}
