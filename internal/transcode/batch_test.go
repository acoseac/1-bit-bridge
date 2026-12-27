package transcode

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/google/uuid"
)

// openTempStoreForBatch reuses the pool test's helper — same dir
// shape, lightweight DB. The test file uses raw SQL for track
// seeding so the json_extract path in `ListTrackProjectionsUnderPrefix`
// returns the rates / bits the projector needs.
func openTempStoreForBatch(t *testing.T) *manifest.Store {
	t.Helper()
	dir := t.TempDir()
	s, err := manifest.OpenStore(filepath.Join(dir, "bridge.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	// After TempDir, so this close runs before that directory is removed.
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// scannedResolver stands in for the production resolver
// (fs.Resolver.ResolveChecked) over a library that matches its rows, as one
// does right after a scan: it resolves every path under /tmp/abs and answers
// the size and mtime the track's row records, so the batch walks' check of a
// file against its row passes. A test about a file that changed after its
// scan resolves real files instead (batch_source_changed_test.go).
func scannedResolver(s *manifest.Store) ResolverFunc {
	return func(rel string) (string, os.FileInfo, error) {
		st, err := s.GetTrackStat(context.Background(), rel)
		if err != nil {
			return "", nil, err
		}
		if st == nil {
			return "", nil, fmt.Errorf("no track row for %s", rel)
		}
		return "/tmp/abs/" + rel, rowFileInfo{name: path.Base(rel), size: st.Size, mtimeNS: st.MTimeNS}, nil
	}
}

// projectionResolver is scannedResolver for a walk over hand-made
// projections that have no rows in the store: each path answers the size
// and mtime its projection records.
func projectionResolver(ps []manifest.TrackProjection) ResolverFunc {
	byPath := make(map[string]manifest.TrackProjection, len(ps))
	for _, p := range ps {
		byPath[p.Path] = p
	}
	return func(rel string) (string, os.FileInfo, error) {
		p, ok := byPath[rel]
		if !ok {
			return "", nil, fmt.Errorf("no projection for %s", rel)
		}
		return "/tmp/abs/" + rel, rowFileInfo{name: path.Base(rel), size: p.Size, mtimeNS: p.MTimeNS}, nil
	}
}

// rowFileInfo is the os.FileInfo scannedResolver answers: a regular file of
// the row's size and mtime.
type rowFileInfo struct {
	name          string
	size, mtimeNS int64
}

func (f rowFileInfo) Name() string       { return f.name }
func (f rowFileInfo) Size() int64        { return f.size }
func (f rowFileInfo) Mode() os.FileMode  { return 0o644 }
func (f rowFileInfo) ModTime() time.Time { return time.Unix(0, f.mtimeNS) }
func (f rowFileInfo) IsDir() bool        { return false }
func (f rowFileInfo) Sys() any           { return nil }

// seedBatchFixture plants a small library with mixed-format tracks:
// one already-covered (has variant), two uncovered, one ineligible
// (above target). Exercises every Submit-side filter.
func seedBatchFixture(t *testing.T, s *manifest.Store) {
	t.Helper()
	if err := s.UpsertFolder(context.Background(), &manifest.Folder{Path: "Album"}); err != nil {
		t.Fatal(err)
	}
	tracks := []struct {
		path string
		rate int
		bits int
		size int64
	}{
		{"Album/01.flac", 44100, 16, 1_000_000},
		{"Album/02.flac", 48000, 24, 2_000_000},
		{"Album/03.flac", 96000, 24, 3_000_000},
		// 04.flac already at 192/24 — ineligible.
		{"Album/04.flac", 192000, 24, 4_000_000},
	}
	for _, tr := range tracks {
		rate := float64(tr.rate)
		bits := tr.bits
		isDSD := false
		if err := s.UpsertTrack(context.Background(), &manifest.Track{
			Path: tr.path,
			Size: tr.size,
			// The version 01's variant below records, so it is fresh: only
			// a fresh variant covers its track (backlog B100).
			ModTime:       time.Unix(0, 1),
			SampleRate:    &rate,
			BitsPerSample: &bits,
			Codec:         "FLAC",
			IsDSD:         &isDSD,
		}); err != nil {
			t.Fatalf("UpsertTrack %q: %v", tr.path, err)
		}
	}
	// 01.flac is already covered.
	if err := s.UpsertVariant(context.Background(), manifest.VariantRow{
		SourcePath: "Album/01.flac", VariantID: "upscaled-v2-192000-24",
		SidecarPath: "/tmp/sidecar.flac", Format: "flac",
		SampleRate: 192000, BitsPerSample: 24, SizeBytes: 1_500_000,
		SourceMTimeNS: 1, SourceSize: 1_000_000,
		SoxSettings: "{}", CreatedAt: 1,
	}); err != nil {
		t.Fatal(err)
	}
}

// eventLog wraps a slice + mutex so the helper can return a stable
// reference. Pre-fix the helper returned the slice header by value;
// the publish closure's `append` updates the helper's local slice
// but the caller's local copy of the header remains the original
// empty slice (slice header is 3 words + the backing array can
// reallocate on append). Wrapping in a struct gives both readers
// and writers the same pointer to the same field.
type eventLog struct {
	mu     sync.Mutex
	events []BatchProgressEvent
}

func (l *eventLog) append(evt BatchProgressEvent) {
	l.mu.Lock()
	l.events = append(l.events, evt)
	l.mu.Unlock()
}

func (l *eventLog) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.events)
}

// newTestCoordinatorWithStubbedPool builds a Coordinator backed by
// a Pool whose runner always succeeds (size = projected source size).
// Returns the Pool too so tests can drive jobs to completion.
func newTestCoordinatorWithStubbedPool(t *testing.T, s *manifest.Store) (*Coordinator, *Pool, *eventLog) {
	t.Helper()
	p := NewPool(s, 2, 16)
	t.Cleanup(p.Stop)
	p.fsyncFn = noopFsync
	p.runner = func(ctx context.Context, spec JobSpec) (RunResult, error) {
		return RunResult{SizeBytes: spec.SourceSize * 2}, nil // arbitrary non-zero size
	}
	dataDir := t.TempDir()
	c, err := NewCoordinator(p, s, dataDir, nil, scannedResolver(s))
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	// Capture published progress events for assertion.
	log := &eventLog{}
	c.SetPublish(log.append)
	// Wire pool callbacks the way cmd/bridge does — Coordinator
	// consumes them.
	p.SetOnJobComplete(func(path, variantID string, sampleRate, bitsPerSample int, durationSeconds float64, batchID uuid.UUID, completedAt time.Time) {
		c.OnJobComplete(path, variantID, sampleRate, bitsPerSample, durationSeconds, batchID, completedAt)
	})
	p.SetOnJobFailed(func(path, variantID, errMsg string, durationSeconds float64, batchID uuid.UUID, failedAt time.Time) {
		c.OnJobFailed(path, variantID, errMsg, durationSeconds, batchID, failedAt)
	})
	return c, p, log
}

// TestSubmit_FiltersIneligibleAndCovered locks the eligibility
// filter: already-covered tracks contribute to AlreadyCovered,
// tracks at/above target are silently filtered out (not enqueued
// AND not counted as covered).
func TestSubmit_FiltersIneligibleAndCovered(t *testing.T) {
	s := openTempStoreForBatch(t)
	seedBatchFixture(t, s)

	c, p, _ := newTestCoordinatorWithStubbedPool(t, s)
	t.Cleanup(p.Stop)

	res, err := c.Submit(context.Background(), "Album", 192000, 24, t.TempDir())
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	// 4 tracks total. 01.flac already covered → AlreadyCovered=1.
	// 04.flac at 192/24 → ineligible (filtered out, not counted).
	// 02 + 03 are submission candidates → TotalFiles=2,
	// EnqueuedCount=2.
	if res.AlreadyCovered != 1 {
		t.Errorf("AlreadyCovered = %d, want 1", res.AlreadyCovered)
	}
	if res.TotalFiles != 2 {
		t.Errorf("TotalFiles = %d, want 2", res.TotalFiles)
	}
	if res.EnqueuedCount != 2 {
		t.Errorf("EnqueuedCount = %d, want 2", res.EnqueuedCount)
	}
	if res.ProjectedSizeBytes <= 0 {
		t.Errorf("ProjectedSizeBytes = %d, want > 0", res.ProjectedSizeBytes)
	}
}

// seedHugeTrack plants one uncovered, hi-res track whose projected
// variant size exceeds any real volume's free space, so the disk
// pre-flight deterministically refuses. 96k/24 makes it BOTH
// upscale-eligible (below a 192/24 target) AND optimize-eligible
// (above the CarPlay floor), so the same fixture drives both
// Submit paths.
func seedHugeTrack(t *testing.T, s *manifest.Store) {
	t.Helper()
	if err := s.UpsertFolder(context.Background(), &manifest.Folder{Path: "Huge"}); err != nil {
		t.Fatal(err)
	}
	rate := float64(96000)
	bits := 24
	isDSD := false
	if err := s.UpsertTrack(context.Background(), &manifest.Track{
		Path:          "Huge/01.flac",
		Size:          1 << 60, // ~1 EiB source → projection dwarfs any real free space
		SampleRate:    &rate,
		BitsPerSample: &bits,
		Codec:         "FLAC",
		IsDSD:         &isDSD,
	}); err != nil {
		t.Fatal(err)
	}
}

// TestSubmit_RefusesOnInsufficientDiskSpace exercises the pre-flight
// with a projection no real volume can hold, and pins that the check
// grades the OUTPUT dir (the variants write target) — not the
// coordinator's dataDir. The outputDir deliberately doesn't exist
// yet: AvailableDiskSpaceNearest must fall back to its existing
// parent volume instead of erroring (the lazily-created variants
// dir cold-start case).
func TestSubmit_RefusesOnInsufficientDiskSpace(t *testing.T) {
	s := openTempStoreForBatch(t)
	seedHugeTrack(t, s)

	p := NewPool(s, 1, 4)
	t.Cleanup(p.Stop)
	c, err := NewCoordinator(p, s, t.TempDir(), nil, scannedResolver(s))
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	outDir := filepath.Join(t.TempDir(), "variants", "not-created-yet")
	_, err = c.Submit(context.Background(), "Huge", 192000, 24, outDir)
	var dskErr *InsufficientDiskSpaceError
	if !errors.As(err, &dskErr) {
		t.Fatalf("Submit: want *InsufficientDiskSpaceError, got %v", err)
	}
	if dskErr.Dir != outDir {
		t.Errorf("disk check graded %q, want the outputDir %q", dskErr.Dir, outDir)
	}
}

// TestSubmitOptimize_DiskCheckTargetsOutputDir is the optimize twin:
// the pre-flight for CarPlay-optimize batches must also grade the
// per-call outputDir.
func TestSubmitOptimize_DiskCheckTargetsOutputDir(t *testing.T) {
	s := openTempStoreForBatch(t)
	seedHugeTrack(t, s)

	p := NewPool(s, 1, 4)
	t.Cleanup(p.Stop)
	c, err := NewCoordinator(p, s, t.TempDir(), nil, scannedResolver(s))
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	outDir := filepath.Join(t.TempDir(), "variants", "not-created-yet")
	_, err = c.SubmitOptimize(context.Background(), "Huge", outDir)
	var dskErr *InsufficientDiskSpaceError
	if !errors.As(err, &dskErr) {
		t.Fatalf("SubmitOptimize: want *InsufficientDiskSpaceError, got %v", err)
	}
	if dskErr.Dir != outDir {
		t.Errorf("disk check graded %q, want the outputDir %q", dskErr.Dir, outDir)
	}
}

// TestSubmit_DiskCheckFallsBackToDataDir pins the outputDir==""
// fallback: legacy/test callers that don't pass a write target get
// the coordinator's dataDir graded, preserving pre-fix behaviour.
func TestSubmit_DiskCheckFallsBackToDataDir(t *testing.T) {
	s := openTempStoreForBatch(t)
	seedHugeTrack(t, s)

	p := NewPool(s, 1, 4)
	t.Cleanup(p.Stop)
	dataDir := t.TempDir()
	c, err := NewCoordinator(p, s, dataDir, nil, scannedResolver(s))
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	_, err = c.Submit(context.Background(), "Huge", 192000, 24, "")
	var dskErr *InsufficientDiskSpaceError
	if !errors.As(err, &dskErr) {
		t.Fatalf("Submit: want *InsufficientDiskSpaceError, got %v", err)
	}
	if dskErr.Dir != dataDir {
		t.Errorf("disk check graded %q, want the dataDir fallback %q", dskErr.Dir, dataDir)
	}
}

// TestSubmit_InsertsBatchRowAndPublishesProgress drives Submit and
// verifies (a) a row appears in `upscale_batches` with status
// running, (b) at least one progress event was emitted.
func TestSubmit_InsertsBatchRowAndPublishesProgress(t *testing.T) {
	s := openTempStoreForBatch(t)
	seedBatchFixture(t, s)

	c, p, log := newTestCoordinatorWithStubbedPool(t, s)
	t.Cleanup(p.Stop)

	res, err := c.Submit(context.Background(), "Album", 192000, 24, t.TempDir())
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	// Wait briefly for the publisher to drain.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if log.count() >= 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if log.count() == 0 {
		t.Errorf("no progress events published; want ≥ 1")
	}
	// Verify the row landed in SQLite.
	rows, err := s.ListUpscaleBatches(context.Background(), 10)
	if err != nil {
		t.Fatalf("ListUpscaleBatches: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("ListUpscaleBatches: got %d rows, want 1", len(rows))
	}
	if rows[0].ID != res.BatchID {
		t.Errorf("row ID mismatch: got %s, want %s", rows[0].ID, res.BatchID)
	}
	if rows[0].TotalFiles != 2 {
		t.Errorf("row.TotalFiles = %d, want 2", rows[0].TotalFiles)
	}
}

// TestCancel_TransitionsRow exercises the Cancel path.
func TestCancel_TransitionsRow(t *testing.T) {
	s := openTempStoreForBatch(t)
	seedBatchFixture(t, s)

	c, p, _ := newTestCoordinatorWithStubbedPool(t, s)
	t.Cleanup(p.Stop)

	res, err := c.Submit(context.Background(), "Album", 192000, 24, t.TempDir())
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if err := c.Cancel(res.BatchID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	// Read back — status may be `cancelled` OR `completed` depending
	// on whether the stubbed pool finished before Cancel landed.
	// Either is a legitimate terminal state under the documented
	// Cancel semantics (it stops tracking but doesn't kill in-flight).
	rows, err := s.ListUpscaleBatches(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("got %d rows, want 1", len(rows))
	}
	got := rows[0].Status
	if got != "cancelled" && got != "completed" {
		t.Errorf("status = %q, want cancelled or completed", got)
	}
}

// TestRecoverInterruptedBatches_RunsAtNewCoordinator pins the boot
// recovery semantics: a row left in `running` from a prior process
// run transitions to `interrupted` on the next NewCoordinator.
func TestRecoverInterruptedBatches_RunsAtNewCoordinator(t *testing.T) {
	s := openTempStoreForBatch(t)

	id := uuid.Must(uuid.NewRandom())
	if err := s.InsertUpscaleBatch(context.Background(), manifest.UpscaleBatchRow{
		ID: id, Path: "Album", TargetRate: 192000, TargetBits: 24,
		Status: "running", CreatedAt: 1, UpdatedAt: 1,
	}); err != nil {
		t.Fatal(err)
	}
	p := NewPool(s, 1, 4)
	t.Cleanup(p.Stop)
	c, err := NewCoordinator(p, s, t.TempDir(), nil, scannedResolver(s))
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	_ = c

	rows, err := s.ListUpscaleBatches(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("got %d rows", len(rows))
	}
	if rows[0].Status != "interrupted" {
		t.Errorf("status = %q, want interrupted", rows[0].Status)
	}
}

// TestThroughput_ReturnsZeroBeforeMinSamples locks the
// throughputMinSamples gate.
func TestThroughput_ReturnsZeroBeforeMinSamples(t *testing.T) {
	s := openTempStoreForBatch(t)

	p := NewPool(s, 1, 4)
	t.Cleanup(p.Stop)
	c, err := NewCoordinator(p, s, t.TempDir(), nil, scannedResolver(s))
	if err != nil {
		t.Fatal(err)
	}
	tp := c.Throughput()
	if tp.JobsPerHour != 0 || tp.EtaSeconds != 0 {
		t.Errorf("throughput non-zero with no samples: %+v", tp)
	}

	// Inject samples directly to bump past the min-samples gate.
	c.recordThroughputDuration(10.0, time.Now())
	c.recordThroughputDuration(20.0, time.Now())
	c.recordThroughputDuration(30.0, time.Now())
	tp = c.Throughput()
	if tp.JobsPerHour <= 0 {
		t.Errorf("throughput should be > 0 with 3 samples; got %+v", tp)
	}
}

// TestRedactSoxErr_DropsPrefixesAndCaps locks the redaction
// contract for sox stderr that lands in upscale_batches.error.
func TestRedactSoxErr_DropsPrefixesAndCaps(t *testing.T) {
	emptySpec := JobSpec{}
	cases := []struct {
		raw  string
		want string
	}{
		{"sox FAIL formats: invalid bit depth", "formats: invalid bit depth"},
		{"sox: corrupt header", "corrupt header"},
		{"exit status 1: sox FAIL", "1: sox FAIL"}, // strips "exit status " only
		{"unrelated content", "unrelated content"},
	}
	for _, c := range cases {
		got := redactSoxErr(c.raw, emptySpec)
		if got != c.want {
			t.Errorf("redactSoxErr(%q) = %q, want %q", c.raw, got, c.want)
		}
	}
	// Cap test.
	long := strings.Repeat("a", 5000)
	got := redactSoxErr(long, emptySpec)
	if !strings.HasSuffix(got, "…(truncated)") {
		t.Errorf("long input not truncated: ends with %q", got[len(got)-30:])
	}
	if len(got) > 4096+len("…(truncated)") {
		t.Errorf("truncated length = %d, expected ~4100", len(got))
	}
}

// TestRedactSoxErr_TruncatesAtUTF8Boundary pins the rune-boundary
// trim on the 4 KiB cap: a multi-byte rune straddling the cut must be
// dropped entirely, never persisted as a half-encoded sequence (same
// invariant auth.RecordClientVersion carries, PR #75).
func TestRedactSoxErr_TruncatesAtUTF8Boundary(t *testing.T) {
	// 4095 ASCII bytes + a 3-byte rune whose bytes occupy 4095..4097 —
	// the cut at 4096 lands mid-rune.
	in := strings.Repeat("a", 4095) + "世" + strings.Repeat("b", 100)
	got := redactSoxErr(in, JobSpec{})
	if !utf8.ValidString(got) {
		t.Errorf("truncated output is not valid UTF-8: %q", got[4080:])
	}
	if !strings.HasSuffix(got, "…(truncated)") {
		t.Errorf("long input not marked truncated: %q", got[len(got)-30:])
	}
	if want := strings.Repeat("a", 4095) + "…(truncated)"; got != want {
		t.Errorf("expected the straddling rune dropped to the boundary; got len %d", len(got))
	}
}

// TestRedactSoxErr_ScrubsAbsolutePath locks the path-redaction
// contract: when the JobSpec carries SourceAbsPath, every occurrence
// of that absolute path in stderr is replaced with the library-
// relative form. CodeRabbit security-medium on PR #201 — the
// docstring promised this and the implementation only trimmed
// prefixes.
func TestRedactSoxErr_ScrubsAbsolutePath(t *testing.T) {
	spec := JobSpec{
		SourceAbsPath:    "/Users/alice/Music/Album/01.flac",
		SourceLibraryRel: "Album/01.flac",
		OutputDir:        "/var/lib/bridge/transcoded",
	}
	in := "sox FAIL formats: can't open input file '/Users/alice/Music/Album/01.flac': Not a directory"
	got := redactSoxErr(in, spec)
	if strings.Contains(got, "/Users/alice/Music") {
		t.Errorf("redactSoxErr leaked absolute path: %q", got)
	}
	if !strings.Contains(got, "Album/01.flac") {
		t.Errorf("redactSoxErr dropped library-relative form: %q", got)
	}
}

// TestRedactSoxErr_ScrubsOutputDir locks the OutputDir scrub pass.
func TestRedactSoxErr_ScrubsOutputDir(t *testing.T) {
	spec := JobSpec{OutputDir: "/var/lib/bridge/transcoded"}
	in := "sox FAIL formats: write failed on /var/lib/bridge/transcoded/abc123-upscaled-v2-192000-24.flac.tmp"
	got := redactSoxErr(in, spec)
	if strings.Contains(got, "/var/lib/bridge/transcoded/") {
		t.Errorf("redactSoxErr leaked OutputDir prefix: %q", got)
	}
}

// TestErrInsufficientDiskSpaceTypedShape locks the api-side error
// wrapping survives `errors.As` so the handler can render typed
// fields.
func TestErrInsufficientDiskSpaceTypedShape(t *testing.T) {
	want := &InsufficientDiskSpaceError{
		ProjectedBytes: 1_000_000,
		RequiredBytes:  1_100_000,
		AvailableBytes: 500_000,
		Dir:            "/tmp/x",
	}
	var got *InsufficientDiskSpaceError
	if !errors.As(want, &got) {
		t.Fatal("errors.As against own pointer type failed")
	}
	if got.ProjectedBytes != 1_000_000 {
		t.Errorf("ProjectedBytes = %d", got.ProjectedBytes)
	}
}

// TestRedactSoxErr_InteriorGarbagePreservesMessage pins the O(1)
// trim posture: an invalid byte EARLY in an over-limit string must not
// discard the rest of the message (a validate-the-whole-string loop
// would trim everything after the first bad byte — Gemini HIGH on
// PR #375).
func TestRedactSoxErr_InteriorGarbagePreservesMessage(t *testing.T) {
	in := "sox FAIL formats: \xff " + strings.Repeat("x", 5000)
	got := redactSoxErr(in, JobSpec{})
	if len(got) < 4000 {
		t.Fatalf("interior invalid byte collapsed the message: len=%d", len(got))
	}
	if !strings.HasSuffix(got, "…(truncated)") {
		t.Errorf("missing truncation marker: %q", got[len(got)-30:])
	}
}

// TestSubmit_SkipsLossySources pins the upscale lossy gate: a lossy
// track that slips past the geometry gate (a fabricated bits tag —
// real MP3s carry no bit depth) must NOT be enqueued, matching the
// inspector's lossy_source badge and PROTOCOL.md's documented "PCM"
// eligibility. The sibling FLAC still enqueues.
func TestSubmit_SkipsLossySources(t *testing.T) {
	s := openTempStoreForBatch(t)
	if err := s.UpsertFolder(context.Background(), &manifest.Folder{Path: "Mixed"}); err != nil {
		t.Fatal(err)
	}
	seed := func(path, codec string, rate float64, bits int) {
		t.Helper()
		isDSD := false
		if err := s.UpsertTrack(context.Background(), &manifest.Track{
			Path: path, Size: 1_000_000, Codec: codec,
			SampleRate: &rate, BitsPerSample: &bits, IsDSD: &isDSD,
		}); err != nil {
			t.Fatal(err)
		}
	}
	seed("Mixed/01.flac", "FLAC", 44100, 16)
	seed("Mixed/02.mp3", "MP3", 44100, 16) // bogus-bits lossy row

	c, p, _ := newTestCoordinatorWithStubbedPool(t, s)
	t.Cleanup(p.Stop)
	res, err := c.Submit(context.Background(), "Mixed", 192000, 24, t.TempDir())
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if res.TotalFiles != 1 || res.EnqueuedCount != 1 {
		t.Errorf("TotalFiles/Enqueued = %d/%d, want 1/1 (the FLAC only — lossy row gated)",
			res.TotalFiles, res.EnqueuedCount)
	}
}

// TestRedactSoxErr_TrailingSeparatorOnOutputDir pins the redaction
// against an OutputDir carrying a trailing separator.
//
// sox's real sidecar path comes from SidecarPath(), which builds with
// filepath.Join and therefore Cleans — so a configured
// `/var/lib/bridge/variants/` made the search string
// `/var/lib/bridge/variants//`, which matches nothing. The absolute
// host path then survived into upscale_batches.error (rendered on the
// admin Jobs page) and the SSE payload, defeating the exact privacy
// contract this function exists to enforce.
//
// Reachable through BOTH config routes: config.resolvePaths didn't
// canonicalise Upscale.VariantsDir, and the admin hot-patch handler
// only checked TrimSpace + filepath.IsAbs — and IsAbs is true for a
// path ending in a separator.
func TestRedactSoxErr_TrailingSeparatorOnOutputDir(t *testing.T) {
	for _, outDir := range []string{
		"/var/lib/bridge/variants",
		"/var/lib/bridge/variants/",
		"/var/lib/bridge/variants//",
	} {
		spec := JobSpec{OutputDir: outDir}
		in := "sox FAIL formats: can't write '/var/lib/bridge/variants/Artist/Album/01.flac.upscaled-v2-192000-24.flac.tmp': No space left"
		got := redactSoxErr(in, spec)
		if strings.Contains(got, "/var/lib/bridge") {
			t.Errorf("OutputDir %q: leaked the absolute variants path: %q", outDir, got)
		}
		if !strings.Contains(got, "Artist/Album/") {
			t.Errorf("OutputDir %q: dropped the relative remainder: %q", outDir, got)
		}
	}
}

// The Windows separator form must keep working — redactSoxErr replaces
// BOTH `dir/` and `dir\`, because sox stderr is arbitrary subprocess
// output and the source-path pass in the same function relies on the
// native form. (This is why the fix trims the trailing separator
// rather than normalising the whole string through filepath.ToSlash,
// which would corrupt legitimate backslashes and break that pass.)
func TestRedactSoxErr_WindowsSeparatorStillRedacted(t *testing.T) {
	spec := JobSpec{OutputDir: `C:\ProgramData\bridge\variants\`}
	in := `sox FAIL formats: can't write 'C:\ProgramData\bridge\variants\Artist\01.flac.tmp': No space left`
	got := redactSoxErr(in, spec)
	if strings.Contains(got, `C:\ProgramData`) {
		t.Errorf("leaked the absolute Windows variants path: %q", got)
	}
}

// seedALACAndFLAC seeds one ALAC-in-M4A track and one FLAC track, both
// lossless with real PCM geometry below the upscale target and above the
// CarPlay floor — so both clear every gate except decodability.
func seedALACAndFLAC(t *testing.T, s *manifest.Store) {
	t.Helper()
	if err := s.UpsertFolder(context.Background(), &manifest.Folder{Path: "Mixed"}); err != nil {
		t.Fatal(err)
	}
	rate := float64(96000)
	bits := 24
	isDSD := false
	for _, tr := range []struct{ path, codec string }{
		{"Mixed/01.m4a", "ALAC"},
		{"Mixed/02.flac", "FLAC"},
	} {
		if err := s.UpsertTrack(context.Background(), &manifest.Track{
			Path:          tr.path,
			Size:          10 << 20,
			SampleRate:    &rate,
			BitsPerSample: &bits,
			Codec:         tr.codec,
			IsDSD:         &isDSD,
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// soxWithoutMP4 is a SoxInfo for a build that reads FLAC but has no MP4
// demuxer — i.e. every sox build in practice, and the one in our own
// container image (verified 2026-08-17).
func soxWithoutMP4() (SoxInfo, error) {
	return SoxInfo{FormatsKnown: true, HasFLAC: true, Formats: []string{"flac", "wav", "aiff"}}, nil
}

// newALACGateFixture builds a coordinator over a store holding one ALAC and
// one FLAC track — both lossless, both with real PCM geometry below the
// upscale target — so a test only has to say what the sox probe returns and
// then count what survived the walk.
func newALACGateFixture(t *testing.T) *Coordinator {
	t.Helper()
	s := openTempStoreForBatch(t)
	seedALACAndFLAC(t, s)

	p := NewPool(s, 1, 4)
	t.Cleanup(p.Stop)
	c, err := NewCoordinator(p, s, t.TempDir(), nil,
		scannedResolver(s))
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	return c
}

// TestBatchWalksRefuseUndecodableSources pins the gate that was missing.
//
// ALAC is lossless (IsLossyCodec doesn't exclude it) and carries real PCM
// geometry since PR #440, so it cleared every candidate check and was
// enqueued — then failed with `sox FAIL formats: no handler for file
// extension 'm4a'`. Measured against the Docker image on 2026-08-17: a
// whole-library batch enqueued 13 such files and failed all 13, after the
// operator had been shown them as eligible.
//
// The per-track EnqueueOne path already had this guard; the batch walks did
// not. Covers BOTH walks, since each has its own candidate loop.
//
// With ffmpeg present the ALAC decodes through its pipe, and both walks take
// it (backlog B1860): they asked sox alone until then, and refused a file the
// per-track request took.
func TestBatchWalksRefuseUndecodableSources(t *testing.T) {
	for _, tc := range []struct {
		name   string
		submit func(*Coordinator, string) (*SubmitResult, error)
	}{
		{"upscale", func(c *Coordinator, out string) (*SubmitResult, error) {
			return c.Submit(context.Background(), "Mixed", 192000, 24, out)
		}},
		{"optimize", func(c *Coordinator, out string) (*SubmitResult, error) {
			return c.SubmitOptimize(context.Background(), "Mixed", out)
		}},
	} {
		for _, ffmpeg := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, ffmpeg %t", tc.name, ffmpeg), func(t *testing.T) {
				// Before the pool, whose workers read the same lookups: its
				// cleanup then stops them before these are put back.
				withFFmpeg(t, ffmpeg)
				c := newALACGateFixture(t)
				c.WithSoxInfo(soxWithoutMP4)

				b, err := tc.submit(c, t.TempDir())
				if err != nil {
					t.Fatalf("submit: %v", err)
				}
				// The FLAC survives either way. Without ffmpeg a count of 2
				// means the undecodable source was enqueued to fail; with it a
				// count of 1 means a source the pool can render was refused.
				want := 1
				if ffmpeg {
					want = 2
				}
				if b.TotalFiles != want {
					t.Errorf("enqueued %d files, want %d", b.TotalFiles, want)
				}
			})
		}
	}
}

// TestTheUpscaleWalkRefusesADSDRow: ffmpeg with the DSD decoders makes the
// decode check say yes to a DSD file, and the walk's rate rule alone passes a
// row whose recorded rate is no higher than the target. The walk refuses the
// row for being DSD, whatever its rate and whatever the sox probe answered,
// as upscaleEligibleSQL does. The third row is a .dsf whose header gives no DSD
// rate, which the scanner records as not DSD: the decode check refuses that one.
func TestTheUpscaleWalkRefusesADSDRow(t *testing.T) {
	withFakeFFmpeg(t, readFixture(t, "ffmpeg-decoders-brew-8.1.txt"), 0)
	if !FFmpegSnapshot().HasDSD {
		t.Fatal("fixture broken: this ffmpeg has no DSD decoders")
	}
	projections := []manifest.TrackProjection{
		{Path: "DSD/01.dsf", Size: 1 << 20, SampleRate: 176400, BitsPerSample: 1, Codec: "DSF", IsDSD: true},
		{Path: "DSD/02.flac", Size: 1 << 20, SampleRate: 96000, BitsPerSample: 24, Codec: "FLAC"},
		{Path: "DSD/03.dsf", Size: 1 << 20, SampleRate: 96000, BitsPerSample: 1, Codec: "DSF"},
	}
	for _, tc := range []struct {
		name string
		sox  func() (SoxInfo, error)
	}{
		{"a stock sox", soxWithoutMP4},
		{"a sox that lists dsf", func() (SoxInfo, error) { return soxThatReads("flac", "dsf"), nil }},
		{"a sox probe that failed", func() (SoxInfo, error) { return SoxInfo{}, errors.New("sox exploded") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, _ := newTestCoordinatorWithStubbedPool(t, openTempStoreForBatch(t))
			c.WithSoxInfo(tc.sox)
			c.resolver = projectionResolver(projections)

			cands := c.buildUpscaleCandidates("DSD", projections, 192000, 24).cands
			if len(cands) != 1 || cands[0].path != "DSD/02.flac" {
				t.Errorf("candidates = %+v, want the FLAC alone", cands)
			}
		})
	}
}

// TestBatchWalkFailsOpenWithoutProbe pins the nil-safe posture: an unwired
// or failing probe must never cost the batch real candidates.
func TestBatchWalkFailsOpenWithoutProbe(t *testing.T) {
	for _, tc := range []struct {
		name string
		wire func(*Coordinator)
	}{
		{"unwired", func(c *Coordinator) {}},
		{"probe errors", func(c *Coordinator) {
			c.WithSoxInfo(func() (SoxInfo, error) { return SoxInfo{}, errors.New("sox exploded") })
		}},
		{"formats unparseable", func(c *Coordinator) {
			c.WithSoxInfo(func() (SoxInfo, error) { return SoxInfo{FormatsKnown: false}, nil })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newALACGateFixture(t)
			tc.wire(c)

			b, err := c.Submit(context.Background(), "Mixed", 192000, 24, t.TempDir())
			if err != nil {
				t.Fatalf("submit: %v", err)
			}
			if b.TotalFiles != 2 {
				t.Errorf("enqueued %d files, want 2 — an absent verdict must not drop candidates", b.TotalFiles)
			}
		})
	}
}

// TestRedactSoxErr_ScrubsRenderScratchDir locks the third absolute-path
// family the DSD renditions added. `upscale.tempDir` (or the OS temp dir) is
// an absolute HOST path that lands in sox's argv — Stage A's output, Stage
// B/C's input — so a failing stage names it in stderr, and a mkdir failure
// names it in the PathError. Neither the SourceAbsPath pass nor the
// OutputDir pass can see it. The scratch basename is an opaque token, so the
// prefix goes and the name stays; the bare directory becomes a placeholder.
func TestRedactSoxErr_ScrubsRenderScratchDir(t *testing.T) {
	spec := JobSpec{
		SourceAbsPath:    "/mnt/music/Artist/Album/01.dsf",
		SourceLibraryRel: "Artist/Album/01.dsf",
		OutputDir:        "/mnt/bridge-variants",
		TempDir:          "/home/arsenie/bridge-data/tmp",
		Kind:             JobKindPCMRender,
	}
	scratch := renderScratchDir(spec.TempDir)
	cases := map[string]string{
		"stage output": "sox FAIL formats: can't open output file `" + scratch + "/7f3a9c.raw': No space left on device",
		"mkdir":        "mkdir render scratch dir: mkdir " + scratch + ": permission denied",
		"parent":       "mkdir render scratch dir: mkdir /home/arsenie/bridge-data/tmp: read-only file system",
	}
	for name, in := range cases {
		got := redactSoxErr(in, spec)
		if strings.Contains(got, "/home/arsenie") {
			t.Errorf("%s: redactSoxErr leaked the scratch host path: %q", name, got)
		}
	}
	if got := redactSoxErr(cases["stage output"], spec); !strings.Contains(got, "7f3a9c.raw") {
		t.Errorf("the opaque scratch basename should survive: %q", got)
	}
	// An empty TempDir means the OS temp dir — still an absolute host path.
	spec.TempDir = ""
	in := "sox FAIL formats: can't open input file `" + renderScratchDir("") + "/abc.raw': No such file"
	if got := redactSoxErr(in, spec); strings.Contains(got, renderScratchDir("")) {
		t.Errorf("OS temp dir scratch leaked: %q", got)
	}
}

// TestRedactSoxErr_BareDirectoriesBecomePlaceholders pins Pass 2c. A
// root-level source's sidecar sits directly in the variants directory, so a
// failed parent-directory fsync names that directory with no separator after
// it, and Pass 2's prefix strip cannot see it (CodeRabbit on #1055). Each
// bare directory becomes its placeholder, the longest first: the variants
// directory and tempDir can nest either way or share a string prefix, and a
// shorter one replaced first would leave the rest of a longer one behind.
func TestRedactSoxErr_BareDirectoriesBecomePlaceholders(t *testing.T) {
	for _, tc := range []struct {
		name            string
		outDir, tempDir string
		in, want        string
	}{
		{
			name:   "a root-level source's parent-directory fsync",
			outDir: "/mnt/ssd/variants",
			in:     `fsync parent dir: open dir "/mnt/ssd/variants": open /mnt/ssd/variants: permission denied`,
			want:   `fsync parent dir: open dir "<variantsDir>": open <variantsDir>: permission denied`,
		},
		{
			name:   "a trailing separator on the configured directory",
			outDir: "/mnt/ssd/variants/",
			in:     "mkdir /mnt/ssd/variants: read-only file system",
			want:   "mkdir <variantsDir>: read-only file system",
		},
		{
			name:    "the variants directory inside tempDir",
			outDir:  "/data/variants",
			tempDir: "/data",
			in:      "mkdir /data/variants: permission denied",
			want:    "mkdir <variantsDir>: permission denied",
		},
		{
			// Pass 2 runs first, so a directory below the variants
			// directory reads relative to it, as a sidecar does.
			name:    "tempDir inside the variants directory",
			outDir:  "/data",
			tempDir: "/data/tmp",
			in:      "mkdir /data/tmp: permission denied",
			want:    "mkdir tmp: permission denied",
		},
		{
			name:    "a tempDir sharing the variants directory's string prefix",
			outDir:  "/srv/v",
			tempDir: "/srv/v-tmp",
			in:      "mkdir /srv/v-tmp: permission denied",
			want:    "mkdir <tempDir>: permission denied",
		},
	} {
		got := redactSoxErr(tc.in, JobSpec{OutputDir: tc.outDir, TempDir: tc.tempDir})
		if got != tc.want {
			t.Errorf("%s: redactSoxErr(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
}
