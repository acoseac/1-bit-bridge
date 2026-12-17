package manifest

import (
	"context"
	"errors"
	"math"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// TestHistoryAtomicRetry pins atomic ordinary-row + evidence insertion via
// shared SQL, single-pass normalization, deterministic no-precision-loss field
// comparison, in-batch and cross-open retries, independent sources, class-only
// conflict warnings, trigger abort rollback, and COMMIT+ROLLBACK failure cleanup.
func TestHistoryAtomicRetry(t *testing.T) {
	ctx := context.Background()
	if !fsutil.SyncsParentDir {
		s := openTempStore(t)
		row := sampleIdentifiedRow("4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e6f7", "A/1.flac", 1765800000000000001, 31.25)
		if _, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{row}); !errors.Is(err, ErrDurableHistoryUnsupported) {
			t.Fatalf("no directory barrier = %v, want ErrDurableHistoryUnsupported", err)
		}
		t.Skip("durable-success identified retry tests require fsutil.SyncsParentDir")
	}

	s := openTempStore(t)
	e1 := sampleIdentifiedRow("4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e6f7", "  /Artist\\Album/01 Track.flac  ", 1765800000123456001, 31.25)
	if e1.Path != "Artist/Album/01 Track.flac" || NormalizeHistoryPath("//Double/Lead.flac") != "/Double/Lead.flac" {
		t.Fatalf("normalized paths: %q / %q", e1.Path, NormalizeHistoryPath("//Double/Lead.flac"))
	}
	// Single-pass normalization: pre-normalized "/Double/Lead.flac" is stored verbatim.
	doubleLead := sampleIdentifiedRow("3ae1f2a3-b4c5-4d6e-9507-91a2b3c4d5e6", "//Double/Lead.flac", 1765800000123456000, 12.0)
	if _, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{doubleLead}); err != nil {
		t.Fatal(err)
	}
	var storedPath string
	if err := s.db.QueryRow(`SELECT path FROM playback_history ORDER BY id DESC LIMIT 1`).Scan(&storedPath); err != nil || storedPath != "/Double/Lead.flac" {
		t.Fatalf("stored path = %q (err %v), want /Double/Lead.flac", storedPath, err)
	}
	if _, err := s.db.Exec(`DELETE FROM playback_history_identified; DELETE FROM playback_history; DELETE FROM sqlite_sequence WHERE name='playback_history'`); err != nil {
		t.Fatal(err)
	}

	// In-batch identical retry: both accepted, one row inserted, versioned SHA-256 recorded.
	e1Dup := sampleIdentifiedRow("4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e6f7", "Artist/Album/01 Track.flac", 1765800000123456001, 31.25)
	res, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{e1, e1Dup})
	if err != nil || len(res) != 2 || res[0].Outcome != IdentifiedOutcomeOrdinaryOnly || res[0].Reason != IdentifiedReasonNotShared || res[1] != res[0] {
		t.Fatalf("in-batch retry = %+v, %v", res, err)
	}
	if n, err := s.HistoryEventCount(ctx); err != nil || n != 1 {
		t.Fatalf("rows after in-batch retry = %d (err %v), want 1", n, err)
	}
	var histID int64
	var digest, outcome, reason string
	if err := s.db.QueryRow(`SELECT history_id, payload_digest, outcome, reason FROM playback_history_identified WHERE source_incarnation = ? AND history_event_id = ?`,
		e1.SourceIncarnation, e1.HistoryEventID).Scan(&histID, &digest, &outcome, &reason); err != nil ||
		histID != 1 || !strings.HasPrefix(digest, "v1:") || len(digest) != 67 || outcome != IdentifiedOutcomeOrdinaryOnly || reason != IdentifiedReasonNotShared {
		t.Fatalf("evidence = id=%d digest=%q outcome=%q reason=%q err=%v", histID, digest, outcome, reason, err)
	}

	// Retry-only batch advances singleton counter for fresh FULL barrier, adds no duplicate.
	var cBefore, cAfter int64
	_ = s.db.QueryRow(`SELECT counter FROM history_sync_state WHERE id = 1`).Scan(&cBefore)
	if res, err = s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{e1Dup}); err != nil || len(res) != 1 || res[0].Outcome != IdentifiedOutcomeOrdinaryOnly {
		t.Fatalf("retry-only = %+v, %v", res, err)
	}
	_ = s.db.QueryRow(`SELECT counter FROM history_sync_state WHERE id = 1`).Scan(&cAfter)
	if n, _ := s.HistoryEventCount(ctx); cAfter <= cBefore || n != 1 {
		t.Fatalf("retry-only counter=%d->%d rows=%d", cBefore, cAfter, n)
	}

	// Every changed field conflicts (incl. 1-ULP duration, producer, device, case, output); class-only WARN.
	t.Run("conflicts_and_class_only_warn", func(t *testing.T) {
		rec := loggingtest.Record(t)
		mut := func(fn func(*IdentifiedHistoryRow)) IdentifiedHistoryRow { c := e1Dup; fn(&c); return c }
		conflicts := []struct {
			name string
			row  IdentifiedHistoryRow
		}{
			{"duration_1ulp", mut(func(r *IdentifiedHistoryRow) { r.DurationUsed = math.Nextafter(r.DurationUsed, math.Inf(1)) })},
			{"producer", mut(func(r *IdentifiedHistoryRow) { r.ProducerBinding = "b2f8091a-2b3c-44d5-8c6e-08192a3b4c5d" })},
			{"device", mut(func(r *IdentifiedHistoryRow) { r.DeviceToken = "11223344" })},
			{"path_case", mut(func(r *IdentifiedHistoryRow) { r.Path = "artist/Album/01 Track.flac" })},
			{"started_at", mut(func(r *IdentifiedHistoryRow) { r.StartedAt++ })},
			{"codec", mut(func(r *IdentifiedHistoryRow) { r.Codec = "ALAC" })},
			{"variant", mut(func(r *IdentifiedHistoryRow) { r.VariantID = "v16" })},
			{"iface", mut(func(r *IdentifiedHistoryRow) { r.IfaceType = "CarPlay" })},
			{"device_name", mut(func(r *IdentifiedHistoryRow) { r.DeviceName = "Other DAC" })},
			{"output_rate", mut(func(r *IdentifiedHistoryRow) { r.OutputRate = 96000 })},
			{"is_dop", mut(func(r *IdentifiedHistoryRow) { r.IsDoP = false })},
		}
		good := sampleIdentifiedRow("5ca3b4c5-d6e7-4f80-b719-b3c4d5e6f708", "Artist/Album/02.dsf", 1765800000123456002, 0.5)
		batch := make([]IdentifiedHistoryRow, 0, len(conflicts)+1)
		for _, tc := range conflicts {
			batch = append(batch, tc.row)
		}
		batch = append(batch, good)
		got, err := s.InsertIdentifiedHistoryBatch(ctx, batch)
		if err != nil {
			t.Fatalf("mixed conflicts+good failed: %v", err)
		}
		for i, tc := range conflicts {
			if got[i].Outcome != IdentifiedOutcomeIDConflict || got[i].Reason != "" {
				if tc.name == "duration_1ulp" {
					t.Fatalf("changed duration accepted: %+v", got[i])
				}
				t.Errorf("%s: got %+v, want id_conflict", tc.name, got[i])
			}
		}
		if last := got[len(got)-1]; last.Outcome != IdentifiedOutcomeOrdinaryOnly || last.Reason != IdentifiedReasonNotShared {
			t.Fatalf("good sibling = %+v", last)
		}
		if len(rec.Lines("identified history batch dropped conflicting event ids")) == 0 {
			t.Fatal("expected WARN log for conflicts")
		}
		for _, v := range []string{e1.Path, e1.HistoryEventID, e1.SourceIncarnation, e1.ProducerBinding, e1.DeviceToken, "11223344"} {
			if len(rec.Carrying(v)) != 0 {
				t.Errorf("conflict warning leaked %q", v)
			}
		}
	})

	// Sources are independent.
	otherSrc := e1Dup
	otherSrc.SourceIncarnation = "11111111-1a2b-43c4-bb5d-f708192a3b4c"
	if got, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{otherSrc}); err != nil || got[0].Outcome != IdentifiedOutcomeOrdinaryOnly {
		t.Fatalf("independent source = %+v, %v", got, err)
	}

	// Racing opens accept identical retries concurrently with exactly one row.
	t.Run("racing_opens", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "bridge.db")
		a, err := OpenStore(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		defer a.Close()
		b, err := OpenStore(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		defer b.Close()
		row := sampleIdentifiedRow("6db4c5d6-e7f8-4091-882a-c4d5e6f70819", "Race/01.flac", 1765800000123456010, 42.5)
		start := make(chan struct{})
		var wg sync.WaitGroup
		errs := make([]error, 2)
		outs := make([][]IdentifiedHistoryResult, 2)
		for i, st := range []*Store{a, b} {
			wg.Add(1)
			go func(idx int, st *Store) {
				defer wg.Done()
				<-start
				outs[idx], errs[idx] = st.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{row})
			}(i, st)
		}
		close(start)
		wg.Wait()
		for i := range 2 {
			if errs[i] != nil || len(outs[i]) != 1 || outs[i][0].Outcome != IdentifiedOutcomeOrdinaryOnly {
				t.Fatalf("racer %d: %+v, %v", i, outs[i], errs[i])
			}
		}
		if n, err := a.HistoryEventCount(ctx); err != nil || n != 1 {
			t.Fatalf("racing opens rows=%d (err %v), want 1", n, err)
		}
	})

	// Trigger abort and COMMIT+ROLLBACK failure leave no partial siblings and recover cleanly.
	t.Run("trigger_abort_and_commit_rollback_failure", func(t *testing.T) {
		st := openTempStore(t)
		if _, err := st.db.Exec(`CREATE TRIGGER abort_second_identified BEFORE INSERT ON playback_history_identified
			WHEN NEW.history_event_id = '8fd6e7f8-091a-42b3-aa4c-e6f708192a3b'
			BEGIN SELECT RAISE(ABORT, 'second insert aborted'); END`); err != nil {
			t.Fatal(err)
		}
		r1 := sampleIdentifiedRow("7ec5d6e7-f809-41a2-993b-d5e6f708192a", "Atom/1.flac", 1765800000000000011, 10)
		r2 := sampleIdentifiedRow("8fd6e7f8-091a-42b3-aa4c-e6f708192a3b", "Atom/2.flac", 1765800000000000012, 20)
		if _, err := st.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r1, r2}); err == nil {
			t.Fatal("trigger abort succeeded")
		}
		var evN int
		_ = st.db.QueryRow(`SELECT COUNT(*) FROM playback_history_identified`).Scan(&evN)
		if n, _ := st.HistoryEventCount(ctx); n != 0 || evN != 0 {
			t.Fatalf("partial leak: rows=%d ev=%d", n, evN)
		}
		st.identifiedHooks = &identifiedHistoryHooks{onEnd: func(string) error { return errors.New("end failed") }}
		if _, err := st.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r1}); err == nil {
			t.Fatal("forced COMMIT+ROLLBACK failure succeeded")
		}
		if n, _ := st.HistoryEventCount(ctx); n != 0 {
			t.Fatalf("rows after failed commit = %d, want 0", n)
		}
		st.identifiedHooks = nil
		if res, err := st.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r1}); err != nil || len(res) != 1 {
			t.Fatalf("write after discarded conn = %+v, %v", res, err)
		}
	})
}

// TestHistoryEvidenceAfterPrune pins that ReapPlaybackHistory removes old
// ordinary rows by started_at while keeping identified retry evidence.
func TestHistoryEvidenceAfterPrune(t *testing.T) {
	ctx := context.Background()
	if !fsutil.SyncsParentDir {
		t.Skip("durable-success prune tests require fsutil.SyncsParentDir")
	}
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	s, err := OpenStoreWithClockForTest(filepath.Join(t.TempDir(), "bridge.db"), func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	oldRow := sampleIdentifiedRow("4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e6f7", "Old/01.flac", now.AddDate(0, 0, -120).UnixNano(), 45.5)
	newRow := sampleIdentifiedRow("5ca3b4c5-d6e7-4f80-b719-b3c4d5e6f708", "New/01.flac", now.AddDate(0, 0, -5).UnixNano(), 60.0)
	if _, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{oldRow, newRow}); err != nil {
		t.Fatal(err)
	}
	if n, err := s.ReapPlaybackHistory(ctx, 0); err != nil || n != 0 {
		t.Fatalf("unlimited reap = %d, %v", n, err)
	}
	if n, err := s.ReapPlaybackHistory(ctx, now.AddDate(0, 0, -90).UnixNano()); err != nil || n != 1 {
		t.Fatalf("90d reap = %d (err %v), want 1", n, err)
	}
	var evCount int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM playback_history_identified`).Scan(&evCount); err != nil || evCount != 2 {
		t.Fatalf("evidence count after reap = %d (err %v), want 2", evCount, err)
	}
	if res, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{oldRow}); err != nil || res[0].Outcome != IdentifiedOutcomeOrdinaryOnly || res[0].Reason != IdentifiedReasonNotShared {
		t.Fatalf("resend pruned event = %+v, %v", res, err)
	}
	if n, err := s.HistoryEventCount(ctx); err != nil || n != 1 {
		t.Fatalf("rows after pruned resend = %d (err %v), want 1", n, err)
	}
	changed := oldRow
	changed.DurationUsed = 46.0
	if res, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{changed}); err != nil || res[0].Outcome != IdentifiedOutcomeIDConflict {
		t.Fatalf("changed pruned resend = %+v, %v", res, err)
	}
	if list, err := s.ListHistory(ctx, "", 10, 0); err != nil || len(list) != 1 || list[0].HistoryEventID != newRow.HistoryEventID {
		t.Fatalf("feed after reap = %+v (err %v)", list, err)
	}
}
