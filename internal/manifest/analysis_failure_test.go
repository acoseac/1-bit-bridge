package manifest

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/sqlitetest"
)

// TestAnalysisFailureThresholdMirrorsSQL is the variant-debounce guard's twin:
// the predicate must be a true Go const, so the number lives inlined as a
// string literal beside it, and retuning one alone would suppress at a count
// no docblock claims.
func TestAnalysisFailureThresholdMirrorsSQL(t *testing.T) {
	if got := strconv.Itoa(analysisFailureThreshold); got != analysisFailureThresholdSQL {
		t.Fatalf("threshold drift: Go const = %s, SQL literal = %s", got, analysisFailureThresholdSQL)
	}
}

// TestAnalysisFailurePredicatesTakeOneBind pins the assumption
// analysisFailureSuppressedSQL2's derivation rests on.
//
// That variant is built with a single strings.Replace of the FIRST `?`, which
// is correct only while the predicate has exactly one placeholder. A second
// bind added to the base would leave the derived form mixing `?2` with a bare
// `?` — and SQLite numbers a bare `?` by position, so AnalysisCoverage would
// bind the schema version where a cutoff belongs and silently answer with a
// nonsense suppression count rather than failing.
func TestAnalysisFailurePredicatesTakeOneBind(t *testing.T) {
	for _, tc := range []struct{ name, sql string }{
		{"recorded", analysisFailureRecordedSQL},
		{"suppressed", analysisFailureSuppressedSQL},
	} {
		if n := strings.Count(tc.sql, "?"); n != 1 {
			t.Errorf("%s predicate has %d placeholders, want 1 — callers bind exactly one cutoff, "+
				"and analysisFailureSuppressedSQL2 renumbers by replacing the first", tc.name, n)
		}
	}
	if strings.Count(analysisFailureSuppressedSQL2, "?") != 1 ||
		!strings.Contains(analysisFailureSuppressedSQL2, "?2") {
		t.Errorf("derived predicate = %q, want exactly one placeholder, numbered ?2",
			analysisFailureSuppressedSQL2)
	}
}

func openAnalysisFailStore(t *testing.T) *Store {
	t.Helper()
	s, err := OpenStore(filepath.Join(t.TempDir(), "bridge.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func seedAnalysisTrack(t *testing.T, s *Store, path string, size, mtimeNS int64) {
	t.Helper()
	if err := s.UpsertTrack(context.Background(), &Track{
		Path:    path,
		Size:    size,
		ModTime: time.Unix(0, mtimeNS),
		Codec:   "FLAC",
	}); err != nil {
		t.Fatalf("UpsertTrack %q: %v", path, err)
	}
}

func analysisSuppressed(t *testing.T, s *Store, path string) bool {
	t.Helper()
	var n int
	if err := s.db.QueryRow(
		`SELECT COUNT(*) FROM tracks WHERE path = ? AND `+analysisFailureSuppressedSQL,
		path, s.AnalysisFailureCutoff()).Scan(&n); err != nil {
		t.Fatalf("suppression query: %v", err)
	}
	return n > 0
}

// TestRecordAnalysisFailureCountsConsecutiveVerdicts walks the whole debounce:
// the count the caller uses as its log gate, and the strike at which the
// candidate stops being offered.
func TestRecordAnalysisFailureCountsConsecutiveVerdicts(t *testing.T) {
	s := openAnalysisFailStore(t)
	ctx := context.Background()
	seedAnalysisTrack(t, s, "a/broken.flac", 4096, 1234)

	for want := 1; want <= analysisFailureThreshold; want++ {
		got, err := s.RecordAnalysisFailure(ctx, "a/broken.flac", "sox: truncated", RefusalOfTheFile(SourceVersion{4096, 1234}))
		if err != nil {
			t.Fatalf("strike %d: %v", want, err)
		}
		if got != want {
			t.Fatalf("strike %d returned %d, want %d — the pool uses this as its "+
				"once-per-file-version log gate", want, got, want)
		}
		wantSuppressed := want >= analysisFailureThreshold
		if analysisSuppressed(t, s, "a/broken.flac") != wantSuppressed {
			t.Errorf("after %d strike(s): suppressed = %v, want %v", want, !wantSuppressed, wantSuppressed)
		}
	}
}

// TestRecordAnalysisFailureStampsFromTheRowNotTheCaller: the version the
// caller passes, here another than the row's, never reaches the strike.
//
// The strike must record the version the PREDICATES compare against. Binding
// the live stat the job decoded would stamp one world and compare in another,
// so a strike written while the scanner was behind could never match and the
// debounce would never suppress anything — the auto-optimize lesson
// ("staleness compares against the TRACK ROW, and the sweeper stamps from
// that same row") in a different subsystem.
func TestRecordAnalysisFailureStampsFromTheRowNotTheCaller(t *testing.T) {
	s := openAnalysisFailStore(t)
	ctx := context.Background()
	seedAnalysisTrack(t, s, "a/broken.flac", 4096, 1234)
	if _, err := s.RecordAnalysisFailure(ctx, "a/broken.flac", "sox: truncated", RefusalOfTheFile(SourceVersion{9001, 5678})); err != nil {
		t.Fatal(err)
	}
	var size, mtime int64
	if err := s.db.QueryRow(
		`SELECT analysis_fail_size, analysis_fail_mtime_ns FROM tracks WHERE path = ?`,
		"a/broken.flac").Scan(&size, &mtime); err != nil {
		t.Fatal(err)
	}
	if size != 4096 || mtime != 1234 {
		t.Fatalf("stamped (size=%d, mtime=%d), want the row's (4096, 1234)", size, mtime)
	}
}

// TestANewFileVersionRestartsTheCount pins the operator's natural remedy:
// replacing the file re-opens it, with no flag and no button.
//
// The old strikes described a file that no longer exists at this path.
// Carrying them over would let two old failures plus one new one cross the
// threshold and suppress a freshly-repaired file on its FIRST refusal.
func TestANewFileVersionRestartsTheCount(t *testing.T) {
	s := openAnalysisFailStore(t)
	ctx := context.Background()
	seedAnalysisTrack(t, s, "a/broken.flac", 4096, 1234)
	for i := 0; i < analysisFailureThreshold; i++ {
		if _, err := s.RecordAnalysisFailure(ctx, "a/broken.flac", "sox: truncated", RefusalOfTheFile(SourceVersion{4096, 1234})); err != nil {
			t.Fatal(err)
		}
	}
	if !analysisSuppressed(t, s, "a/broken.flac") {
		t.Fatal("not suppressed after the threshold — the rest of this test proves nothing")
	}

	// The operator replaces the file; the next scan records its new geometry.
	seedAnalysisTrack(t, s, "a/broken.flac", 9001, 5678)
	if analysisSuppressed(t, s, "a/broken.flac") {
		t.Fatal("still suppressed after the file was replaced — the version gate did not re-open it")
	}
	n, err := s.RecordAnalysisFailure(ctx, "a/broken.flac", "sox: truncated again", RefusalOfTheFile(SourceVersion{9001, 5678}))
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("first verdict against the new version returned %d, want 1 "+
			"(stale strikes must not carry over)", n)
	}
	if analysisSuppressed(t, s, "a/broken.flac") {
		t.Error("one verdict against a fresh file version suppressed it")
	}
}

// TestRecordAnalysisFailureDoesNotBumpIndexedAt — a refused decode that drops
// no measurements changes nothing a client can see, so it must not enter any
// paired device's delta. The field report was 30 files; a bump per strike per
// sweep is 30 no-op delta rows to every phone, forever.
func TestRecordAnalysisFailureDoesNotBumpIndexedAt(t *testing.T) {
	s := openAnalysisFailStore(t)
	ctx := context.Background()
	seedAnalysisTrack(t, s, "a/broken.flac", 4096, 1234)
	before := indexedAtOf(t, s, "a/broken.flac")
	for i := 0; i < analysisFailureThreshold; i++ {
		if _, err := s.RecordAnalysisFailure(ctx, "a/broken.flac", "sox: truncated", RefusalOfTheFile(SourceVersion{4096, 1234})); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.ClearAnalysisFailure(ctx, "a/broken.flac"); err != nil {
		t.Fatal(err)
	}
	if after := indexedAtOf(t, s, "a/broken.flac"); after != before {
		t.Errorf("indexed_at moved %d → %d across the debounce", before, after)
	}
}

// TestASuccessClearsTheCount — the counter measures CONSECUTIVE failures.
// Without the clear it measures lifetime ones, and a file that fails twice a
// year with successes in between eventually suppresses itself.
func TestASuccessClearsTheCount(t *testing.T) {
	s := openAnalysisFailStore(t)
	ctx := context.Background()
	seedAnalysisTrack(t, s, "a/flaky.flac", 4096, 1234)
	for i := 0; i < analysisFailureThreshold-1; i++ {
		if _, err := s.RecordAnalysisFailure(ctx, "a/flaky.flac", "sox: pipe died", RefusalOfTheFile(SourceVersion{4096, 1234})); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.ClearAnalysisFailure(ctx, "a/flaky.flac"); err != nil {
		t.Fatal(err)
	}
	n, err := s.RecordAnalysisFailure(ctx, "a/flaky.flac", "sox: pipe died", RefusalOfTheFile(SourceVersion{4096, 1234}))
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("after a success the next verdict returned %d, want 1", n)
	}
}

// TestAnalysisSuppressionExpiresWithTheTTL — the toolchain is what can change
// the answer for a file nobody touched, and it needs no operator action to
// take effect.
func TestAnalysisSuppressionExpiresWithTheTTL(t *testing.T) {
	s := openAnalysisFailStore(t)
	ctx := context.Background()
	base := time.Unix(1_700_000_000, 0)
	s.now = func() time.Time { return base }
	seedAnalysisTrack(t, s, "a/broken.flac", 4096, 1234)
	for i := 0; i < analysisFailureThreshold; i++ {
		if _, err := s.RecordAnalysisFailure(ctx, "a/broken.flac", "sox: truncated", RefusalOfTheFile(SourceVersion{4096, 1234})); err != nil {
			t.Fatal(err)
		}
	}
	if !analysisSuppressed(t, s, "a/broken.flac") {
		t.Fatal("not suppressed while fresh")
	}
	s.now = func() time.Time { return base.Add(analysisFailureTTL - time.Hour) }
	if !analysisSuppressed(t, s, "a/broken.flac") {
		t.Error("expired an hour BEFORE the TTL")
	}
	s.now = func() time.Time { return base.Add(analysisFailureTTL + time.Hour) }
	if analysisSuppressed(t, s, "a/broken.flac") {
		t.Error("still suppressed an hour past the TTL — a toolchain upgrade would never get a retry")
	}
}

// TestSuppressedAnalysisPathsCarryTheVersionTheyMatched — the walk holds a
// live stat and must be able to overrule a stale claim. Without the version
// travelling back it could only take the set on trust, and a file replaced
// between the last scan and this sweep would stay suppressed.
func TestSuppressedAnalysisPathsCarryTheVersionTheyMatched(t *testing.T) {
	s := openAnalysisFailStore(t)
	ctx := context.Background()
	seedAnalysisTrack(t, s, "a/broken.flac", 4096, 1234)
	seedAnalysisTrack(t, s, "a/fine.flac", 512, 99)
	for i := 0; i < analysisFailureThreshold; i++ {
		if _, err := s.RecordAnalysisFailure(ctx, "a/broken.flac", "sox: truncated", RefusalOfTheFile(SourceVersion{4096, 1234})); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.SuppressedAnalysisPaths(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("suppressed set = %v, want exactly a/broken.flac", got)
	}
	v, ok := got["a/broken.flac"]
	if !ok {
		t.Fatalf("suppressed set = %v, missing a/broken.flac", got)
	}
	if v.SizeBytes != 4096 || v.MTimeNS != 1234 {
		t.Errorf("version = (%d, %d), want (4096, 1234)", v.SizeBytes, v.MTimeNS)
	}
}

// TestClearAnalysisFailuresByPathsRefusesAnEmptyList — an empty path list
// means "nothing was selected", never "so everything qualifies".
//
// This is the `nil` vs `[]string{}` trap the retention reap records, where
// one spelling deleted zero rows and the other deleted every one. Clearing
// the library is a DIFFERENT function here, so the dangerous reading has no
// spelling at all — this test pins that the safe one stays safe.
func TestClearAnalysisFailuresByPathsRefusesAnEmptyList(t *testing.T) {
	s := openAnalysisFailStore(t)
	ctx := context.Background()
	seedAnalysisTrack(t, s, "a/broken.flac", 4096, 1234)
	for i := 0; i < analysisFailureThreshold; i++ {
		if _, err := s.RecordAnalysisFailure(ctx, "a/broken.flac", "sox: truncated", RefusalOfTheFile(SourceVersion{4096, 1234})); err != nil {
			t.Fatal(err)
		}
	}
	for _, empty := range [][]string{nil, {}} {
		n, err := s.ClearAnalysisFailuresByPaths(ctx, empty)
		if err != nil {
			t.Fatalf("empty clear returned an error: %v", err)
		}
		if n != 0 {
			t.Fatalf("empty list cleared %d row(s), want 0", n)
		}
		if !analysisSuppressed(t, s, "a/broken.flac") {
			t.Fatal("an empty path list cleared the suppression")
		}
	}
	// The named form still works, so the refusal above is not vacuous.
	n, err := s.ClearAnalysisFailuresByPaths(ctx, []string{"a/broken.flac"})
	if err != nil || n != 1 {
		t.Fatalf("named clear = (%d, %v), want (1, nil)", n, err)
	}
	if analysisSuppressed(t, s, "a/broken.flac") {
		t.Error("still suppressed after an explicit clear")
	}
}

// TestClearAllAnalysisFailuresIsWholeLibrary backs the console's "Retry all"
// and `bridge analyze --retry-failed` with no filter.
func TestClearAllAnalysisFailuresIsWholeLibrary(t *testing.T) {
	s := openAnalysisFailStore(t)
	ctx := context.Background()
	for _, p := range []string{"a/one.flac", "b/two.flac"} {
		seedAnalysisTrack(t, s, p, 4096, 1234)
		if _, err := s.RecordAnalysisFailure(ctx, p, "sox: truncated", RefusalOfTheFile(SourceVersion{4096, 1234})); err != nil {
			t.Fatal(err)
		}
	}
	n, err := s.ClearAllAnalysisFailures(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("cleared %d, want 2", n)
	}
	counts, err := s.CountUnreadableTracks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if counts.Recorded != 0 {
		t.Errorf("recorded = %d after clearing the library, want 0", counts.Recorded)
	}
}

// TestUnreadableCountAndListDescribeTheSameSet — the summary heads the list,
// so the two disagreeing is the console telling two stories about one
// library. Both come from the same pair of predicates; this pins that they
// stay that way, including the recorded-vs-suppressed split.
func TestUnreadableCountAndListDescribeTheSameSet(t *testing.T) {
	s := openAnalysisFailStore(t)
	ctx := context.Background()
	seedAnalysisTrack(t, s, "a/gone.flac", 4096, 1234)   // past the threshold
	seedAnalysisTrack(t, s, "b/trying.flac", 2048, 5678) // one verdict only
	seedAnalysisTrack(t, s, "c/fine.flac", 512, 99)      // never refused
	for i := 0; i < analysisFailureThreshold; i++ {
		if _, err := s.RecordAnalysisFailure(ctx, "a/gone.flac", "sox: truncated", RefusalOfTheFile(SourceVersion{4096, 1234})); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.RecordAnalysisFailure(ctx, "b/trying.flac", "sox: bad header", RefusalOfTheFile(SourceVersion{2048, 5678})); err != nil {
		t.Fatal(err)
	}

	counts, err := s.CountUnreadableTracks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if counts.Recorded != 2 || counts.Suppressed != 1 {
		t.Fatalf("counts = %+v, want {Recorded:2 Suppressed:1}", counts)
	}
	rows, err := s.ListUnreadableTracksForAdmin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != counts.Recorded {
		t.Fatalf("list has %d rows, count says %d", len(rows), counts.Recorded)
	}
	var listSuppressed int
	byPath := map[string]AdminUnreadableTrack{}
	for _, r := range rows {
		byPath[r.Path] = r
		if r.Suppressed {
			listSuppressed++
		}
	}
	if listSuppressed != counts.Suppressed {
		t.Errorf("list says %d suppressed, count says %d", listSuppressed, counts.Suppressed)
	}
	gone := byPath["a/gone.flac"]
	if gone.Strikes != analysisFailureThreshold || !gone.Suppressed {
		t.Errorf("a/gone.flac = %+v, want %d strikes and suppressed", gone, analysisFailureThreshold)
	}
	if gone.Reason != "sox: truncated" {
		t.Errorf("reason = %q, want the decoder's own message", gone.Reason)
	}
	if gone.SizeBytes != 4096 {
		t.Errorf("sizeBytes = %d, want 4096", gone.SizeBytes)
	}
	trying := byPath["b/trying.flac"]
	if trying.Strikes != 1 || trying.Suppressed {
		t.Errorf("b/trying.flac = %+v, want 1 strike and NOT suppressed — a file still "+
			"being retried must be visible without being reported as given up on", trying)
	}
	if _, listed := byPath["c/fine.flac"]; listed {
		t.Error("a track that was never refused is in the unreadable list")
	}
}

// TestFirstSeenSurvivesLaterVerdicts — the console renders first-seen so the
// operator can tell a file that broke this morning from one that has been
// broken for a month. A later strike must not restamp it.
func TestFirstSeenSurvivesLaterVerdicts(t *testing.T) {
	s := openAnalysisFailStore(t)
	ctx := context.Background()
	base := time.Unix(1_700_000_000, 0)
	s.now = func() time.Time { return base }
	seedAnalysisTrack(t, s, "a/broken.flac", 4096, 1234)
	if _, err := s.RecordAnalysisFailure(ctx, "a/broken.flac", "sox: truncated", RefusalOfTheFile(SourceVersion{4096, 1234})); err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return base.Add(6 * time.Hour) }
	if _, err := s.RecordAnalysisFailure(ctx, "a/broken.flac", "sox: truncated", RefusalOfTheFile(SourceVersion{4096, 1234})); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListUnreadableTracksForAdmin(ctx)
	if err != nil || len(rows) != 1 {
		t.Fatalf("list = (%d rows, %v), want 1", len(rows), err)
	}
	if rows[0].FirstSeenAt != base.UnixNano() {
		t.Errorf("firstSeenAt = %d, want the first verdict's %d", rows[0].FirstSeenAt, base.UnixNano())
	}
	if rows[0].LastSeenAt != base.Add(6*time.Hour).UnixNano() {
		t.Errorf("lastSeenAt = %d, want the latest verdict's %d",
			rows[0].LastSeenAt, base.Add(6*time.Hour).UnixNano())
	}
}

// TestRecordAnalysisFailureBoundsTheStoredReason — the reason is a decoder's
// stderr, i.e. a program's output about an untrusted file, and it is read
// back into a console page. Cap it at the source rather than at every render.
func TestRecordAnalysisFailureBoundsTheStoredReason(t *testing.T) {
	s := openAnalysisFailStore(t)
	ctx := context.Background()
	seedAnalysisTrack(t, s, "a/broken.flac", 4096, 1234)
	if _, err := s.RecordAnalysisFailure(ctx, "a/broken.flac",
		strings.Repeat("é", analysisFailureReasonMax), RefusalOfTheFile(SourceVersion{4096, 1234})); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListUnreadableTracksForAdmin(ctx)
	if err != nil || len(rows) != 1 {
		t.Fatalf("list = (%d rows, %v), want 1", len(rows), err)
	}
	if len(rows[0].Reason) > analysisFailureReasonMax {
		t.Errorf("stored reason is %d bytes, cap is %d", len(rows[0].Reason), analysisFailureReasonMax)
	}
	// A multi-byte rune straddling the cut must not be stored half-written:
	// the row goes out as JSON, and an invalid UTF-8 byte there is a
	// replacement character in the operator's list at best.
	if !utf8ValidString(rows[0].Reason) {
		t.Errorf("stored reason is not valid UTF-8: %q", rows[0].Reason)
	}
}

// TestRecordAnalysisFailureOnAVanishedTrackIsNotAFirstStrike — the pool logs
// on count == 1, and a track deleted between the job starting and the verdict
// landing has no row to strike. Reporting 1 would put a WARN in the journal
// naming a track the manifest no longer has.
func TestRecordAnalysisFailureOnAVanishedTrackIsNotAFirstStrike(t *testing.T) {
	s := openAnalysisFailStore(t)
	n, err := s.RecordAnalysisFailure(context.Background(), "gone/entirely.flac", "sox: truncated", RefusalOfTheFile(SourceVersion{4096, 1234}))
	if err != nil {
		t.Fatalf("unexpected error for a missing row: %v", err)
	}
	if n != 0 {
		t.Errorf("returned %d for a track with no row, want 0", n)
	}
}

func utf8ValidString(s string) bool {
	for _, r := range s {
		if r == '�' {
			return false
		}
	}
	return true
}

// TestMigrationV46AddsColumnsAndIndexIdempotently — the six columns and the
// partial index exist after a fresh open, and a RE-RUN (version rewound, DDL
// already applied) neither fails nor duplicates. The ladder is append-only and
// every shipped migration has already run on both live bridges, so a re-run is
// the only thing a later edit could ever exercise.
//
// The index is part of the claim, not a detail: without it the unreadable
// count on /api/stats is a full scan of `tracks` on a 5-second SSE tick, which
// is the shape /api/diagnostics was pulled behind a TTL for.
func TestMigrationV46AddsColumnsAndIndexIdempotently(t *testing.T) {
	s := openAnalysisFailStore(t)
	ctx := context.Background()

	cols := []string{
		"analysis_fail_count", "analysis_fail_at", "analysis_fail_first_at",
		"analysis_fail_size", "analysis_fail_mtime_ns", "analysis_fail_reason",
	}
	for _, c := range cols {
		exists, err := atlasColumnExists(s.db, "tracks", c)
		if err != nil {
			t.Fatalf("inspect tracks.%s: %v", c, err)
		}
		if !exists {
			t.Errorf("v46 column tracks.%s missing after a fresh open", c)
		}
	}
	indexExists := func() bool {
		var n int
		if err := s.db.QueryRow(
			`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='idx_tracks_analysis_fail'`).
			Scan(&n); err != nil {
			t.Fatalf("inspect index: %v", err)
		}
		return n == 1
	}
	if !indexExists() {
		t.Error("v46 partial index idx_tracks_analysis_fail missing after a fresh open")
	}

	// A recorded verdict survives the re-run: the migration must not touch
	// data, only shape.
	seedAnalysisTrack(t, s, "a/broken.flac", 4096, 1234)
	if _, err := s.RecordAnalysisFailure(ctx, "a/broken.flac", "sox: source appears truncated", RefusalOfTheFile(SourceVersion{4096, 1234})); err != nil {
		t.Fatal(err)
	}

	for run := 1; run <= 2; run++ {
		if _, err := s.db.ExecContext(ctx, `PRAGMA user_version = 45`); err != nil {
			t.Fatalf("rewind user_version: %v", err)
		}
		if err := s.migrate(); err != nil {
			t.Fatalf("re-run %d of migrate: %v", run, err)
		}
		if v, want := readUserVersion(t, s.db), migrations[len(migrations)-1].version; v != want {
			t.Errorf("re-run %d: user_version = %d, want %d", run, v, want)
		}
		if !indexExists() {
			t.Errorf("re-run %d: the partial index is gone", run)
		}
		rows, err := s.ListUnreadableTracksForAdmin(ctx)
		if err != nil || len(rows) != 1 {
			t.Fatalf("re-run %d: list = (%d rows, %v), want the recorded verdict intact", run, len(rows), err)
		}
	}
}

// TestASuppressedTrackIsNotAlsoCountedAsAwaitingReanalysis — the coverage
// buckets are documented as DISJOINT, and a suppressed row with an
// OLD-SCHEMA waveform landed in two of them.
//
// Reachable: a track analysed under one WaveformSchemaVersion becomes a
// candidate when the version bumps, and three refusals of the same file
// suppress it, one whose bytes went bad under an unchanged size and date, say.
// (A file replaced with a truncated copy got here too, until its third refusal
// dropped the row: backlog B2050.) It now has a stale waveform AND a
// suppression, so it was counted in `AnalysedStale` (rendered as "N awaiting
// re-analysis (schema update)") while also being subtracted from eligible as
// unreadable — the console promising a re-analysis that will never happen.
//
// The walk already answers this the other way round: its freshness gate only
// skips a FRESH sidecar, so a stale+suppressed track falls through to the
// suppression check and is counted unreadable. The query has to agree, for
// the same reason TestAFreshWaveformOutranksASuppression exists. (CodeRabbit
// on #947.)
func TestASuppressedTrackIsNotAlsoCountedAsAwaitingReanalysis(t *testing.T) {
	s := openAnalysisFailStore(t)
	ctx := context.Background()
	seedAnalysisTrack(t, s, "a/stale-and-broken.flac", 4096, 1234)
	if err := s.UpsertAnalysis(ctx, AnalysisRow{
		SourcePath:    "a/stale-and-broken.flac",
		WaveformPath:  "/w/x.bin",
		WaveformTag:   "deadbeef",
		WaveformSize:  42,
		SourceMTimeNS: 1234,
		SourceSize:    4096,
		SchemaVersion: "wf-OLD",
	}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < analysisFailureThreshold; i++ {
		if _, err := s.RecordAnalysisFailure(ctx, "a/stale-and-broken.flac",
			"sox: source appears truncated", RefusalOfTheFile(SourceVersion{4096, 1234})); err != nil {
			t.Fatal(err)
		}
	}

	cov, err := s.AnalysisCoverage(ctx, "wf-CURRENT")
	if err != nil {
		t.Fatal(err)
	}
	if cov.UnreadableExcluded != 1 {
		t.Fatalf("unreadableExcluded = %d, want 1 — the rest of this test proves nothing",
			cov.UnreadableExcluded)
	}
	if cov.AnalysedStale != 0 {
		t.Errorf("analysedStale = %d, want 0 — a suppressed track is not awaiting "+
			"re-analysis, and counting it in both buckets makes the console promise "+
			"work that will never happen", cov.AnalysedStale)
	}
}

// TestRecordAnalysisFailureSurfacesADatabaseError — a database fault must not
// read as a missing row.
//
// The post-update read tells the caller whether this is the FIRST verdict
// against this file version, and the pool uses that as its once-per-version
// log gate. Every Scan failure used to return `(0, nil)`: the strike had
// committed, the caller was told there was none, and the error vanished.
// (Gemini and CodeRabbit on #947.)
//
// SCOPE, stated because the two halves are not equally strong. The
// missing-row half is exact. The fault half never reaches the Scan: a
// cancelled context fails as the transaction begins.
// TestTheStrikeTheDropAndTheStampAreOneWrite has a fault past the Scan. The
// property asserted here is the one that matters to the caller either way:
// a fault is returned, never laundered into "no row".
func TestRecordAnalysisFailureSurfacesADatabaseError(t *testing.T) {
	s := openAnalysisFailStore(t)
	seedAnalysisTrack(t, s, "a/broken.flac", 4096, 1234)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	n, err := s.RecordAnalysisFailure(ctx, "a/broken.flac", "sox: source appears truncated", RefusalOfTheFile(SourceVersion{4096, 1234}))
	if err == nil {
		t.Errorf("a cancelled context returned (%d, nil)", n)
	}
	// And the genuine missing-row case still reads as "not a first strike",
	// so the error path above has not been widened over it.
	if n, err := s.RecordAnalysisFailure(context.Background(),
		"gone/entirely.flac", "sox: source appears truncated", RefusalOfTheFile(SourceVersion{4096, 1234})); err != nil || n != 0 {
		t.Errorf("missing row = (%d, %v), want (0, nil)", n, err)
	}
}

// TestSuppressedPredicateUsesThePartialIndex.
//
// Migration v46 creates `idx_tracks_analysis_fail … WHERE
// analysis_fail_count != 0` and its comment asserts that "every predicate
// leads with `analysis_fail_count != 0` so the planner can use it". That
// held for analysisFailureRecordedSQL and not for the suppressed twin,
// which opened on `analysis_fail_count >= 3`: SQLite admits a partial
// index only when a query term matches the index's WHERE EXPRESSION, and
// it does not reason that `x >= 3` implies `x != 0`.
//
// SuppressedAnalysisPaths uses that predicate as its ENTIRE where clause,
// so the miss was a full scan of `tracks` — whose tags_json BLOB sits
// ahead of these columns in the record — on the hourly serve-side sweep
// and on every `bridge analyze`.
//
// Asserted on the PLAN, not on a duration: the property that regressed is
// "the planner reaches the index", and a timing test measures the host.
func TestSuppressedPredicateUsesThePartialIndex(t *testing.T) {
	st := openAnalysisFailStore(t)
	plan := func(where string) string {
		return explainPlan(t, st, "SELECT path FROM tracks WHERE "+where, int64(0))
	}

	// Control FIRST: the sibling predicate already reached the index, so
	// a fixture where NEITHER does would pass the assertion below for the
	// wrong reason (a missing index, a planner that ignores partials).
	if got := plan(analysisFailureRecordedSQL); !strings.Contains(got, idxAnalysisFail) {
		t.Fatalf("the RECORDED predicate does not reach %s either — the fixture cannot "+
			"tell a predicate problem from an index problem.\nplan: %s", idxAnalysisFail, got)
	}
	if got := plan(analysisFailureSuppressedSQL); !strings.Contains(got, idxAnalysisFail) {
		t.Errorf("the SUPPRESSED predicate does not reach %s, so SuppressedAnalysisPaths "+
			"scans every row of `tracks` on the hourly sweep and on every `bridge analyze`.\n"+
			"plan: %s\nLead with `analysis_fail_count != 0` — SQLite matches the index's "+
			"WHERE expression and does not infer it from `>= 3`.", idxAnalysisFail, got)
	}
}

// idxAnalysisFail is the v46 partial index the two predicates above are
// shaped for. Named rather than inlined twice so a rename reaches both.
const idxAnalysisFail = "idx_tracks_analysis_fail"

// measuredRow is an analysis row of version v of path, with a value for
// everything the analysis measures.
func measuredRow(path string, v SourceVersion) AnalysisRow {
	loudness, peak := -3.25, 0.75
	key, bpm, dr, bandwidth := 0, 171, 3, 15001 // 0 is a key too, C
	return AnalysisRow{
		SourcePath: path, SourceSize: v.SizeBytes, SourceMTimeNS: v.MTimeNS,
		WaveformPath: "/w/" + path + ".bin", WaveformTag: "deadbeef", WaveformSize: 42,
		SchemaVersion: "wf-CURRENT", CreatedAt: 1,
		ReplayGainTrackDB: &loudness, BPM: &bpm, KeyRoot: &key, KeyMode: "minor",
		TruePeakDB: &peak, DRScore: &dr, AudioMD5State: "verified", BandwidthHz: &bandwidth,
	}
}

func seedMeasured(t *testing.T, s *Store, path string, v SourceVersion) {
	t.Helper()
	if err := s.UpsertAnalysis(context.Background(), measuredRow(path, v)); err != nil {
		t.Fatalf("UpsertAnalysis %q: %v", path, err)
	}
}

// analysisOf is path's analysis row, or nil where it has none.
func analysisOf(t *testing.T, s *Store, path string) *AnalysisRow {
	t.Helper()
	row, err := s.GetAnalysis(context.Background(), path)
	if err != nil {
		t.Fatalf("GetAnalysis %q: %v", path, err)
	}
	return row
}

// refuse records that the decoders refused version v of path, times in a row,
// each a refusal that can be about the file, and returns the count after the
// last. Each has to count on from the one before, so a test that says three has
// had three.
func refuse(t *testing.T, s *Store, path string, v SourceVersion, times int) int {
	t.Helper()
	var n int
	for i := 0; i < times; i++ {
		got, err := s.RecordAnalysisFailure(context.Background(), path, "sox: truncated", RefusalOfTheFile(v))
		if err != nil {
			t.Fatalf("refusal %d of %q: %v", i+1, path, err)
		}
		if i > 0 && got != n+1 {
			t.Fatalf("refusal %d of %q counts %d after %d", i+1, path, got, n)
		}
		n = got
	}
	return n
}

// listedSince is path's track in the song list since a stamp, the whole list
// where since is nil, or nil where the list does not hold it.
func listedSince(t *testing.T, s *Store, path string, since *time.Time) *Track {
	t.Helper()
	tracks, err := s.ListTracks(context.Background(), since)
	if err != nil {
		t.Fatalf("ListTracks: %v", err)
	}
	for i := range tracks {
		if tracks[i].Path == path {
			return &tracks[i]
		}
	}
	return nil
}

// measuredValues is what tr carries of its analysis, as one value to compare.
func measuredValues(tr *Track) string {
	return fmt.Sprintf("waveform %q, loudness %s, tempo %s, key %s %q, true peak %s, dynamic range %s, MD5 %q, bandwidth %s",
		tr.WaveformTag, orNone(tr.ReplayGainTrackDB), orNone(tr.BPM), orNone(tr.KeyRoot), tr.KeyMode,
		orNone(tr.TruePeakDB), orNone(tr.DRScore), tr.AudioMD5State, orNone(tr.BandwidthHz))
}

func orNone[T any](v *T) string {
	if v == nil {
		return "none"
	}
	return fmt.Sprint(*v)
}

// replacedSong is a library with two songs. The first was measured, and then
// its file was replaced by the version cut, which the decoders are to refuse;
// the second was written last, so its stamp is the library's highest.
func replacedSong(t *testing.T) (s *Store, song, other string, cut SourceVersion) {
	t.Helper()
	s = openAnalysisFailStore(t)
	song, other, cut = "a/replaced.flac", "b/other.flac", SourceVersion{9001, 5678}
	old := SourceVersion{4096, 1234}
	seedAnalysisTrack(t, s, song, old.SizeBytes, old.MTimeNS)
	seedMeasured(t, s, song, old)
	seedAnalysisTrack(t, s, song, cut.SizeBytes, cut.MTimeNS)
	seedAnalysisTrack(t, s, other, 512, 99)
	return s, song, other, cut
}

// TestAReplacedSongThatCannotBeReadLosesTheOldRecordingsMeasurements: the song
// list, the mixes and the coverage count read a song's analysis row by its
// path alone, so until the row goes they give the new file the loudness, tempo
// and key of the recording it replaced.
func TestAReplacedSongThatCannotBeReadLosesTheOldRecordingsMeasurements(t *testing.T) {
	s, song, other, cut := replacedSong(t)
	ctx := context.Background()
	nothing := measuredValues(&Track{})
	if tr := listedSince(t, s, song, nil); tr == nil || measuredValues(tr) == nothing {
		t.Fatal("the song list gives nothing of the old recording before the refusals, so the rest shows nothing")
	}
	stamp := time.Unix(0, indexedAtOf(t, s, song))
	highest := time.Unix(0, indexedAtOf(t, s, other)) // where a phone stands that is up to date

	refuse(t, s, song, cut, analysisFailureThreshold)

	if tr := listedSince(t, s, song, nil); tr == nil {
		t.Error("the song list lost the song itself")
	} else if got := measuredValues(tr); got != nothing {
		t.Errorf("the song list gives the old recording's values\n got: %s\nwant: %s", got, nothing)
	}
	features, err := s.TrackFeaturesForPaths(ctx, []string{song})
	if err != nil || len(features) != 1 {
		t.Fatalf("TrackFeaturesForPaths = (%d rows, %v), want the one song", len(features), err)
	}
	if f := features[0]; f.BPM != nil || f.KeyRoot != nil || f.KeyMode != "" || f.ReplayGainTrackDB != nil {
		t.Errorf("the mixes get the old recording's tempo %s, key %s %q and loudness %s",
			orNone(f.BPM), orNone(f.KeyRoot), f.KeyMode, orNone(f.ReplayGainTrackDB))
	}
	cov, err := s.AnalysisCoverage(ctx, "wf-CURRENT")
	if err != nil {
		t.Fatal(err)
	}
	if cov.UnreadableExcluded != 1 || cov.AnalysedFresh != 0 || cov.AnalysedStale != 0 {
		t.Errorf("coverage = %+v, want the song unreadable and not analysed", cov)
	}
	if got := indexedAtOf(t, s, song); got <= highest.UnixNano() {
		t.Errorf("indexed_at = %d, want it above the library's highest before, %d", got, highest.UnixNano())
	}
	if listedSince(t, s, song, &stamp) == nil {
		t.Error("the list since the song's old stamp does not hold it")
	}
	if listedSince(t, s, song, &highest) == nil {
		t.Error("a phone that was up to date is not told that the values are gone")
	}
}

// TestTwoRefusalsLeaveTheOldRecordingsMeasurements: what makes a decoder refuse
// a file once or twice may lie outside the file, so nothing goes before the
// count at which the file is given up on.
func TestTwoRefusalsLeaveTheOldRecordingsMeasurements(t *testing.T) {
	s, song, _, cut := replacedSong(t)
	before := indexedAtOf(t, s, song)
	refuse(t, s, song, cut, analysisFailureThreshold-1)
	if analysisOf(t, s, song) == nil {
		t.Error("two refusals dropped the analysis row")
	}
	if after := indexedAtOf(t, s, song); after != before {
		t.Errorf("two refusals moved indexed_at %d → %d", before, after)
	}
}

// TestARefusedSongKeepsTheMeasurementsOfItsOwnVersion: a row of the version the
// track has is right, whatever schema measured it, and nothing would measure
// the song again.
func TestARefusedSongKeepsTheMeasurementsOfItsOwnVersion(t *testing.T) {
	for _, schema := range []string{"wf-CURRENT", "wf-OLD"} {
		t.Run(schema, func(t *testing.T) {
			s := openAnalysisFailStore(t)
			const song = "a/refused.flac"
			own := SourceVersion{4096, 1234}
			seedAnalysisTrack(t, s, song, own.SizeBytes, own.MTimeNS)
			row := measuredRow(song, own)
			row.SchemaVersion = schema
			if err := s.UpsertAnalysis(context.Background(), row); err != nil {
				t.Fatal(err)
			}
			before := indexedAtOf(t, s, song)
			for n := 1; n <= analysisFailureThreshold+1; n++ {
				if got := refuse(t, s, song, own, 1); got != n {
					t.Fatalf("refusal %d counts %d", n, got)
				}
				if analysisOf(t, s, song) == nil {
					t.Fatalf("refusal %d dropped a row of the track's own version", n)
				}
			}
			if after := indexedAtOf(t, s, song); after != before {
				t.Errorf("the refusals moved indexed_at %d → %d", before, after)
			}
		})
	}
}

// TestARowOfAnotherVersionGoesAtTheThirdRefusal: two versions are the same only
// where the size and the date both are, to the nanosecond.
func TestARowOfAnotherVersionGoesAtTheThirdRefusal(t *testing.T) {
	own := SourceVersion{4096, 1234}
	for _, tc := range []struct {
		name     string
		measured SourceVersion
	}{
		{"another size", SourceVersion{4095, 1234}},
		{"another date", SourceVersion{4096, 1234 + int64(time.Hour)}},
		{"a date one nanosecond off", SourceVersion{4096, 1235}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openAnalysisFailStore(t)
			const song = "a/replaced.flac"
			seedAnalysisTrack(t, s, song, own.SizeBytes, own.MTimeNS)
			seedMeasured(t, s, song, tc.measured)
			refuse(t, s, song, own, analysisFailureThreshold-1)
			if analysisOf(t, s, song) == nil {
				t.Fatal("the row went before the third refusal")
			}
			refuse(t, s, song, own, 1)
			if analysisOf(t, s, song) != nil {
				t.Error("the row of another version is there after the third refusal")
			}
		})
	}
}

// TestOnlyTheRefusalThatDropsTheRowMovesTheStamp: the refusals after it find no
// row to drop. This asks nothing of the drop itself, which
// TestAReplacedSongThatCannotBeReadLosesTheOldRecordingsMeasurements shows over
// the same library.
func TestOnlyTheRefusalThatDropsTheRowMovesTheStamp(t *testing.T) {
	s, song, _, cut := replacedSong(t)
	refuse(t, s, song, cut, analysisFailureThreshold)
	third := indexedAtOf(t, s, song)
	refuse(t, s, song, cut, 1)
	if fourth := indexedAtOf(t, s, song); fourth != third {
		t.Errorf("the fourth refusal moved indexed_at %d → %d", third, fourth)
	}
}

// TestASongGivenUpOnBeforeThisIsClearedAtItsNextRefusal: a song whose third
// refusal came while a refusal dropped nothing. It is offered again once its
// seven days are over, and that refusal is its fourth.
func TestASongGivenUpOnBeforeThisIsClearedAtItsNextRefusal(t *testing.T) {
	s, song, _, cut := replacedSong(t)
	then := time.Now().Add(-analysisFailureTTL - 24*time.Hour).UnixNano()
	if _, err := s.db.Exec(`
		UPDATE tracks
		   SET analysis_fail_count = ?, analysis_fail_at = ?, analysis_fail_first_at = ?,
		       analysis_fail_size = size, analysis_fail_mtime_ns = mtime_ns,
		       analysis_fail_reason = 'sox: truncated'
		 WHERE path = ?`, analysisFailureThreshold, then, then, song); err != nil {
		t.Fatal(err)
	}
	before := indexedAtOf(t, s, song)
	if n := refuse(t, s, song, cut, 1); n != analysisFailureThreshold+1 {
		t.Fatalf("the next refusal counts %d, want %d, or this is no song given up on before", n, analysisFailureThreshold+1)
	}
	if analysisOf(t, s, song) != nil {
		t.Error("the old recording's row is there after the fourth refusal")
	}
	if after := indexedAtOf(t, s, song); after <= before {
		t.Errorf("indexed_at stayed at %d (now %d), so no phone is told", before, after)
	}
}

// TestARefusalTheHostMayHaveCausedDropsNothing: a refusal whose caller does not
// say that it can be about the file counts as every other does, and leaves the
// row whatever the count. The first one after those whose caller does say so
// drops it.
func TestARefusalTheHostMayHaveCausedDropsNothing(t *testing.T) {
	s, song, _, cut := replacedSong(t)
	ctx := context.Background()
	before := indexedAtOf(t, s, song)
	for want := 1; want <= analysisFailureThreshold+2; want++ {
		got, err := s.RecordAnalysisFailure(ctx, song, "sox: no handler for file extension", Refusal{})
		if err != nil || got != want {
			t.Fatalf("refusal %d = (%d, %v), want it counted", want, got, err)
		}
		if analysisOf(t, s, song) == nil {
			t.Fatalf("refusal %d dropped the row, and nobody said that it can be about the file", want)
		}
	}
	if !analysisSuppressed(t, s, song) {
		t.Error("the song is still offered: who caused a refusal is no matter to the strike")
	}
	if after := indexedAtOf(t, s, song); after != before {
		t.Errorf("the refusals moved indexed_at %d → %d", before, after)
	}
	cov, err := s.AnalysisCoverage(ctx, "wf-CURRENT")
	if err != nil {
		t.Fatal(err)
	}
	if cov.AnalysedFresh != 1 || cov.UnreadableExcluded != 0 {
		t.Errorf("coverage = %+v, want the song counted once, as analysed", cov)
	}

	if n := refuse(t, s, song, cut, 1); n != analysisFailureThreshold+3 {
		t.Fatalf("the later refusal counts %d, want %d", n, analysisFailureThreshold+3)
	}
	if analysisOf(t, s, song) != nil {
		t.Error("the old recording's row outlived a refusal that can be about the file")
	}
}

// TestAScannerThatIsBehindDropsNothing: a walk offers the decoders the file as
// it is on disk, which the track's row knows only once a scan has read it. A
// row of the track's version stays, and so does one of the file's on disk,
// which is right though the track's row is still the old one.
func TestAScannerThatIsBehindDropsNothing(t *testing.T) {
	scanned, onDisk := SourceVersion{4096, 1234}, SourceVersion{9001, 5678}
	for _, tc := range []struct {
		name     string
		measured SourceVersion
	}{
		{"the row is of the version the track has", scanned},
		{"the row is of the file on disk", onDisk},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openAnalysisFailStore(t)
			const song = "a/replaced.flac"
			seedAnalysisTrack(t, s, song, scanned.SizeBytes, scanned.MTimeNS)
			seedMeasured(t, s, song, tc.measured)
			before := indexedAtOf(t, s, song)
			refuse(t, s, song, onDisk, analysisFailureThreshold)
			if analysisOf(t, s, song) == nil {
				t.Error("the row went, and it was right")
			}
			if after := indexedAtOf(t, s, song); after != before {
				t.Errorf("the refusals moved indexed_at %d → %d", before, after)
			}
		})
	}
}

// TestThreeVersionsAtOnceDropTheRowAtTheThirdRefusal: a scanner can be two
// versions behind. The row is of the recording that was measured, the track's
// row of the file that came after it, and the file just refused is a third. The
// values are right for neither of the two files, so they go.
func TestThreeVersionsAtOnceDropTheRowAtTheThirdRefusal(t *testing.T) {
	s, song, _, _ := replacedSong(t) // the row is of one version, the track of a second
	third := SourceVersion{7000, 9999}
	refuse(t, s, song, third, analysisFailureThreshold-1)
	if analysisOf(t, s, song) == nil {
		t.Fatal("the row went before the third refusal")
	}
	refuse(t, s, song, third, 1)
	if analysisOf(t, s, song) != nil {
		t.Error("a row of neither the track's version nor the refused one is there after the third refusal")
	}
}

// TestAValueOfTheFilesOwnTagsOutlivesTheDrop: a loudness the file's tags name is
// on the track's own row, which the drop does not touch.
func TestAValueOfTheFilesOwnTagsOutlivesTheDrop(t *testing.T) {
	s := openAnalysisFailStore(t)
	ctx := context.Background()
	const song = "a/tagged.flac"
	tagged := -7.5 // the analysis row names another, -3.25
	upsert := func(v SourceVersion) {
		t.Helper()
		if err := s.UpsertTrack(ctx, &Track{
			Path: song, Size: v.SizeBytes, ModTime: time.Unix(0, v.MTimeNS),
			Codec: "FLAC", ReplayGainTrackDB: &tagged,
		}); err != nil {
			t.Fatal(err)
		}
	}
	old, cut := SourceVersion{4096, 1234}, SourceVersion{9001, 5678}
	upsert(old)
	seedMeasured(t, s, song, old)
	upsert(cut)

	refuse(t, s, song, cut, analysisFailureThreshold)

	if analysisOf(t, s, song) != nil {
		t.Error("the old recording's row is there after the third refusal")
	}
	tr := listedSince(t, s, song, nil)
	if tr == nil || tr.ReplayGainTrackDB == nil || *tr.ReplayGainTrackDB != tagged {
		t.Errorf("the song list does not give the tags' loudness %v: %+v", tagged, tr)
	}
	features, err := s.TrackFeaturesForPaths(ctx, []string{song})
	if err != nil || len(features) != 1 {
		t.Fatalf("TrackFeaturesForPaths = (%d rows, %v), want the one song", len(features), err)
	}
	if got := features[0].ReplayGainTrackDB; got == nil || *got != tagged {
		t.Errorf("the mixes get the loudness %s, want the tags' %v", orNone(got), tagged)
	}
}

// TestTheStrikeTheDropAndTheStampAreOneWrite: where the stamp cannot be
// written, the strike and the drop are taken back with it, and nothing is
// announced. The values of a row that went without its stamp would stay on
// every phone that has them, and of a strike that stood alone the caller would
// be told that it failed.
func TestTheStrikeTheDropAndTheStampAreOneWrite(t *testing.T) {
	s, dbPath, notes := openNotifyingStore(t)
	ctx := context.Background()
	const song = "a/replaced.flac"
	old, cut := SourceVersion{4096, 1234}, SourceVersion{9001, 5678}
	seedAnalysisTrack(t, s, song, old.SizeBytes, old.MTimeNS)
	seedMeasured(t, s, song, old)
	seedAnalysisTrack(t, s, song, cut.SizeBytes, cut.MTimeNS)
	before, sent := indexedAtOf(t, s, song), len(notes.lib)
	refuse(t, s, song, cut, analysisFailureThreshold-1)

	if _, err := s.db.Exec(`
		CREATE TRIGGER no_stamp BEFORE UPDATE OF indexed_at ON tracks
		BEGIN SELECT RAISE(ABORT, 'no stamp'); END`); err != nil {
		t.Fatal(err)
	}
	if n, err := s.RecordAnalysisFailure(ctx, song, "sox: truncated", RefusalOfTheFile(cut)); err == nil {
		t.Fatalf("a refusal whose stamp could not be written returned (%d, nil)", n)
	}
	var strikes int
	if err := s.db.QueryRow(`SELECT analysis_fail_count FROM tracks WHERE path = ?`, song).Scan(&strikes); err != nil {
		t.Fatal(err)
	}
	if strikes != analysisFailureThreshold-1 {
		t.Errorf("the count is %d after the write that failed, want %d as before it", strikes, analysisFailureThreshold-1)
	}
	if analysisOf(t, s, song) == nil {
		t.Error("the row went in a write that failed")
	}
	if after := indexedAtOf(t, s, song); after != before {
		t.Errorf("indexed_at moved %d → %d with nothing dropped", before, after)
	}
	if got := len(notes.lib) - sent; got != 0 {
		t.Errorf("%d library notice(s) were sent with nothing dropped", got)
	}

	if _, err := s.db.Exec(`DROP TRIGGER no_stamp`); err != nil {
		t.Fatal(err)
	}
	var told []int64
	s.SetSyncHooks(SyncHooks{Library: func(ns int64) {
		told = append(told, ns)
		other, err := OpenStore(dbPath)
		if err != nil {
			t.Errorf("second open: %v", err)
			return
		}
		defer other.Close()
		if got, ok, err := other.LibraryWatermark(ctx); err != nil || !ok || got != ns {
			t.Errorf("the notice says %d while another reader sees (%d, %v, %v)", ns, got, ok, err)
		}
	}})
	if n := refuse(t, s, song, cut, 1); n != analysisFailureThreshold {
		t.Errorf("the next refusal counts %d, want %d", n, analysisFailureThreshold)
	}
	if analysisOf(t, s, song) != nil {
		t.Error("the old recording's row is there after the third refusal")
	}
	refuse(t, s, song, cut, 1) // the fourth drops nothing and says nothing
	if len(told) != 1 || told[0] != indexedAtOf(t, s, song) {
		t.Errorf("the library notices were %v, want one, of the song's new stamp %d", told, indexedAtOf(t, s, song))
	}
}

// startHeld starts run on a goroutine, which something the test holds stops on
// its way, and answers the channel that closes once run has returned. However
// the test ends, it calls letGo and waits for run before the store is closed
// under it. letGo is called once more where the test has called it already.
func startHeld(t *testing.T, letGo, run func()) <-chan struct{} {
	t.Helper()
	done := make(chan struct{})
	t.Cleanup(func() {
		letGo()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Error("the held call did not finish within 30s of being let go")
		}
	})
	go func() {
		defer close(done)
		run()
	}()
	return done
}

// TestTheDropIsStampedAfterASyncThatBeganWhileItWaited: a phone's next cursor
// is its own clock as its sync begins, and the list it reads then waits for no
// writer. So a sync can begin while a refusal waits for the store's lock, and
// read the values that the refusal then drops. That phone hears of the drop
// only where the stamp is later than its cursor.
func TestTheDropIsStampedAfterASyncThatBeganWhileItWaited(t *testing.T) {
	s, song, _, cut := replacedSong(t)
	refuse(t, s, song, cut, analysisFailureThreshold-1)

	var clock atomic.Int64
	clock.Store(time.Now().Add(time.Hour).UnixNano()) // past every stamp in the library
	read := make(chan struct{})
	var once sync.Once
	s.now = func() time.Time {
		at := time.Unix(0, clock.Load())
		once.Do(func() { close(read) })
		return at
	}
	s.mu.Lock() // another writer's
	letGo := sync.OnceFunc(s.mu.Unlock)
	var strikes int
	var err error
	done := startHeld(t, letGo, func() {
		strikes, err = s.RecordAnalysisFailure(context.Background(), song, "sox: truncated", RefusalOfTheFile(cut))
	})
	waitForSignal(t, read, "the refusal read no clock while another writer held the lock, so there is nothing here that could be stamped too early")

	cursor := time.Unix(0, clock.Add(int64(time.Second)))
	if tr := listedSince(t, s, song, nil); tr == nil || measuredValues(tr) == measuredValues(&Track{}) {
		t.Fatal("the sync that began meanwhile reads nothing of the old recording, so it has nothing to hear of")
	}
	clock.Add(int64(time.Second))
	letGo()
	waitForSignal(t, done, "the refusal did not finish once the lock was free")

	if err != nil || strikes != analysisFailureThreshold {
		t.Fatalf("the refusal = (%d, %v), want the third", strikes, err)
	}
	if analysisOf(t, s, song) != nil {
		t.Fatal("the third refusal dropped nothing, so there is no stamp to judge")
	}
	if got := indexedAtOf(t, s, song); got <= cursor.UnixNano() {
		t.Errorf("the drop is stamped %v before the cursor of a sync that read the old values", cursor.Sub(time.Unix(0, got)))
	}
	if listedSince(t, s, song, &cursor) == nil {
		t.Error("the phone's next list does not hold the song, so it keeps the old recording's values")
	}
}

// TestADeletedAnalysisIsStampedAfterItsDelete: with a clock that steps on at
// each reading, a stamp names the reading it was made from. The DELETE is held
// inside its statement while the readings so far are counted, so a stamp read
// before the row was gone, however shortly, is one of those.
func TestADeletedAnalysisIsStampedAfterItsDelete(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		drop func(s *Store, song string, cut SourceVersion) error
	}{
		{"the third refusal", func(s *Store, song string, cut SourceVersion) error {
			_, err := s.RecordAnalysisFailure(ctx, song, "sox: truncated", RefusalOfTheFile(cut))
			return err
		}},
		{"DeleteAnalysis", func(s *Store, song string, _ SourceVersion) error {
			return s.DeleteAnalysis(ctx, song)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, song, other, cut := replacedSong(t)
			seedMeasured(t, s, other, SourceVersion{512, 99}) // the key the DELETE's is compared with
			refuse(t, s, song, cut, analysisFailureThreshold-1)
			parkIndex(t, s, `track_analysis (source_path COLLATE `+sqlitetest.Collation+`)`)

			start := time.Now().Add(time.Hour).UnixNano() // past every stamp in the library
			var readings atomic.Int64
			s.now = func() time.Time { return time.Unix(0, start+readings.Add(1)) }
			var err error
			park := sqlitetest.Arm(t)
			done := startHeld(t, park.Disarm, func() { err = tc.drop(s, song, cut) })
			park.Wait(t)
			before := readings.Load()
			park.ReleaseUntil(t, done)
			park.Disarm()

			if err != nil {
				t.Fatal(err)
			}
			if analysisOf(t, s, song) != nil {
				t.Fatal("the row is still there, so there is no stamp to judge")
			}
			if got := indexedAtOf(t, s, song) - start; got <= before {
				t.Errorf("the stamp is the clock's reading %d, and %d had been taken before the row was gone", got, before)
			}
		})
	}
}
