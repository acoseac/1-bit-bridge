package manifest

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/dsn"
)

// TestHistoryV64 pins migration v64 across fresh opens, upgrades from a real
// v63 store holding duplicate legacy rows, partial pre-created v64 objects,
// reopens, and v63-SQL writes followed by reopen.
func TestHistoryV64(t *testing.T) {
	ctx := context.Background()
	seedV63 := func(t *testing.T, path string) {
		t.Helper()
		if err := WriteDatabaseAtVersionForTest(path, 63); err != nil {
			t.Fatal(err)
		}
		raw, err := sql.Open("sqlite", dsn.File(path, "_pragma=busy_timeout(5000)"))
		if err != nil {
			t.Fatal(err)
		}
		defer raw.Close()
		if _, err := raw.Exec(`INSERT INTO device_registrations(device_token, token_id, device_name, first_seen_at, last_seen_at) VALUES ('aabbccdd', 'tok-1', 'Desk Phone', 100, 100)`); err != nil {
			t.Fatal(err)
		}
		// Two identical legacy rows (must both survive without dedup or backfill).
		for range 2 {
			if _, err := raw.Exec(`INSERT INTO playback_history
				(device_token, path, started_at, duration_used, codec, variant_id, iface_type, device_name, output_rate, is_dop, received_at)
				VALUES ('aabbccdd', 'Artist/Album/01 Track.flac', 1765800000123456001, 31.375, 'FLAC', 'v24', 'USB-DAC', 'Desk DAC', 176400, 1, 1765800001000000000)`); err != nil {
				t.Fatal(err)
			}
		}
	}

	requireV64 := func(t *testing.T, db *sql.DB, stage string) {
		t.Helper()
		var v int
		if err := db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil || v != LadderTop() {
			t.Fatalf("%s: user_version=%d (err %v), want schema %d", stage, v, err, LadderTop())
		}
		for _, obj := range []struct{ kind, name string }{
			{"table", "playback_history_identified"},
			{"table", "history_sync_state"},
			{"index", "idx_history_identified_row"},
		} {
			var ddl string
			if err := db.QueryRow(`SELECT COALESCE((SELECT sql FROM sqlite_master WHERE type = ? AND name = ?), '')`, obj.kind, obj.name).Scan(&ddl); err != nil {
				t.Fatalf("%s: query sqlite_master %s %s: %v", stage, obj.kind, obj.name, err)
			}
			if ddl == "" {
				t.Fatalf("%s: missing %s %s", stage, obj.kind, obj.name)
			}
		}

		// Verify exact ordered primary key (source_incarnation, history_event_id)
		// and no extra key columns on playback_history_identified.
		tiRows, err := db.Query(`PRAGMA table_info('playback_history_identified')`)
		if err != nil {
			t.Fatalf("%s: table_info: %v", stage, err)
		}
		pkCols := map[int]string{}
		pkCount := 0
		for tiRows.Next() {
			var cid, notnull, pk int
			var name, colType string
			var dflt sql.NullString
			if err := tiRows.Scan(&cid, &name, &colType, &notnull, &dflt, &pk); err != nil {
				_ = tiRows.Close()
				t.Fatalf("%s: scan table_info: %v", stage, err)
			}
			if pk > 0 {
				pkCount++
				pkCols[pk] = name
			}
		}
		if err := tiRows.Err(); err != nil {
			_ = tiRows.Close()
			t.Fatalf("%s: iterate table_info: %v", stage, err)
		}
		if err := tiRows.Close(); err != nil {
			t.Fatalf("%s: close table_info: %v", stage, err)
		}
		if pkCount != 2 || len(pkCols) != 2 || pkCols[1] != "source_incarnation" || pkCols[2] != "history_event_id" {
			t.Fatalf("%s: playback_history_identified PK = %v (count=%d), want (1:source_incarnation, 2:history_event_id)", stage, pkCols, pkCount)
		}

		// Verify idx_history_identified_row is unique, non-partial, and indexes
		// exactly history_id (required for ListHistory LEFT JOIN cardinality).
		ilRows, err := db.Query(`PRAGMA index_list('playback_history_identified')`)
		if err != nil {
			t.Fatalf("%s: index_list: %v", stage, err)
		}
		foundIdx := false
		for ilRows.Next() {
			var seq, unique, partial int
			var name, origin string
			if err := ilRows.Scan(&seq, &name, &unique, &origin, &partial); err != nil {
				_ = ilRows.Close()
				t.Fatalf("%s: scan index_list: %v", stage, err)
			}
			if name == "idx_history_identified_row" {
				foundIdx = true
				if unique != 1 {
					t.Errorf("%s: idx_history_identified_row unique=%d, want 1", stage, unique)
				}
				if partial != 0 {
					t.Errorf("%s: idx_history_identified_row partial=%d, want 0 (non-partial)", stage, partial)
				}
			}
		}
		if err := ilRows.Err(); err != nil {
			_ = ilRows.Close()
			t.Fatalf("%s: iterate index_list: %v", stage, err)
		}
		if err := ilRows.Close(); err != nil {
			t.Fatalf("%s: close index_list: %v", stage, err)
		}
		if !foundIdx {
			t.Fatalf("%s: idx_history_identified_row missing from PRAGMA index_list", stage)
		}

		iiRows, err := db.Query(`PRAGMA index_info('idx_history_identified_row')`)
		if err != nil {
			t.Fatalf("%s: index_info: %v", stage, err)
		}
		var idxCols []string
		for iiRows.Next() {
			var seqno, cid int
			var name sql.NullString
			if err := iiRows.Scan(&seqno, &cid, &name); err != nil {
				_ = iiRows.Close()
				t.Fatalf("%s: scan index_info: %v", stage, err)
			}
			if !name.Valid {
				idxCols = append(idxCols, "<expr>")
			} else {
				idxCols = append(idxCols, name.String)
			}
		}
		if err := iiRows.Err(); err != nil {
			_ = iiRows.Close()
			t.Fatalf("%s: iterate index_info: %v", stage, err)
		}
		if err := iiRows.Close(); err != nil {
			t.Fatalf("%s: close index_info: %v", stage, err)
		}
		if len(idxCols) != 1 || idxCols[0] != "history_id" {
			t.Fatalf("%s: idx_history_identified_row columns = %v, want [history_id]", stage, idxCols)
		}

		var fkCount int
		rows, err := db.Query(`PRAGMA foreign_key_list('playback_history_identified')`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			fkCount++
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			t.Fatalf("%s: iterate foreign_key_list: %v", stage, err)
		}
		if err := rows.Close(); err != nil {
			t.Fatalf("%s: close foreign_key_list: %v", stage, err)
		}
		if fkCount != 0 {
			t.Fatalf("%s: playback_history_identified has %d foreign keys, want 0 (no cascade)", stage, fkCount)
		}

		// Verify history_sync_state singleton has exactly one row (id=1, counter=0)
		// and preserves the CHECK (id = 1) constraint.
		ssRows, err := db.Query(`SELECT id, counter FROM history_sync_state`)
		if err != nil {
			t.Fatalf("%s: query history_sync_state: %v", stage, err)
		}
		var ssCount int
		var ssID, counter int64
		for ssRows.Next() {
			if err := ssRows.Scan(&ssID, &counter); err != nil {
				_ = ssRows.Close()
				t.Fatalf("%s: scan history_sync_state: %v", stage, err)
			}
			ssCount++
		}
		if err := ssRows.Err(); err != nil {
			_ = ssRows.Close()
			t.Fatalf("%s: iterate history_sync_state: %v", stage, err)
		}
		if err := ssRows.Close(); err != nil {
			t.Fatalf("%s: close history_sync_state: %v", stage, err)
		}
		if ssCount != 1 || ssID != 1 || counter != 0 {
			t.Fatalf("%s: history_sync_state rows=%d (id=%d, counter=%d), want 1 row with (id=1, counter=0)", stage, ssCount, ssID, counter)
		}
		if _, err := db.Exec(`INSERT INTO history_sync_state(id, counter) VALUES (2, 0)`); err == nil {
			t.Fatalf("%s: history_sync_state allowed id=2, want singleton CHECK", stage)
		}
	}

	for _, leg := range []string{"fresh", "upgrade", "partial-table", "partial-index", "partial-sync-state", "reopen"} {
		t.Run(leg, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "bridge.db")
			if leg != "fresh" {
				seedV63(t, path)
			}
			if leg == "partial-table" || leg == "partial-index" || leg == "partial-sync-state" {
				raw, err := sql.Open("sqlite", dsn.File(path, "_pragma=busy_timeout(5000)"))
				if err != nil {
					t.Fatal(err)
				}
				if leg == "partial-table" || leg == "partial-index" {
					if _, err := raw.Exec(`CREATE TABLE IF NOT EXISTS playback_history_identified (
						source_incarnation TEXT NOT NULL,
						history_event_id   TEXT NOT NULL,
						history_id         INTEGER NOT NULL,
						payload_digest     TEXT NOT NULL,
						outcome            TEXT NOT NULL,
						reason             TEXT NOT NULL DEFAULT '',
						PRIMARY KEY (source_incarnation, history_event_id)
					)`); err != nil {
						t.Fatal(err)
					}
					if leg == "partial-index" {
						if _, err := raw.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_history_identified_row ON playback_history_identified(history_id)`); err != nil {
							t.Fatal(err)
						}
					}
				} else {
					if _, err := raw.Exec(`CREATE TABLE IF NOT EXISTS history_sync_state (
						id      INTEGER PRIMARY KEY CHECK (id = 1),
						counter INTEGER NOT NULL DEFAULT 0
					); INSERT OR IGNORE INTO history_sync_state (id, counter) VALUES (1, 0)`); err != nil {
						t.Fatal(err)
					}
				}
				if err := raw.Close(); err != nil {
					t.Fatal(err)
				}
			}
			opens := 1
			if leg == "reopen" {
				opens = 2
			}
			for open := 1; open <= opens; open++ {
				s, err := OpenStore(path)
				if err != nil {
					t.Fatalf("open %d: %v", open, err)
				}
				requireV64(t, s.db, leg)
				var evCount int
				if err := s.db.QueryRow(`SELECT COUNT(*) FROM playback_history_identified`).Scan(&evCount); err != nil || evCount != 0 {
					t.Fatalf("%s: evidence count=%d (err %v), want 0 (no backfill)", leg, evCount, err)
				}
				if leg != "fresh" {
					list, err := s.ListHistory(ctx, "", 10, 0)
					if err != nil || len(list) != 2 {
						t.Fatalf("%s: legacy rows=%d (err %v), want 2", leg, len(list), err)
					}
					if list[0].ID != 2 || list[1].ID != 1 {
						t.Errorf("%s: IDs=%d,%d, want 2,1", leg, list[0].ID, list[1].ID)
					}
					for _, e := range list {
						if e.HistoryEventID != "" {
							t.Errorf("%s: legacy row id=%d has HistoryEventID=%q, want empty", leg, e.ID, e.HistoryEventID)
						}
						if e.Path != "Artist/Album/01 Track.flac" || e.StartedAt != 1765800000123456001 || e.DurationUsed != 31.375 ||
							e.Codec != "FLAC" || e.VariantID != "v24" || e.IfaceType != "USB-DAC" || e.DeviceName != "Desk DAC" ||
							e.SourceDeviceToken != "aabbccdd" || e.SourceDeviceName != "Desk Phone" ||
							!e.IsDoP || e.OutputRate != 176400 {
							t.Errorf("%s: legacy row mutated: %+v", leg, e)
						}
					}
				}
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}

	t.Run("v63_sql_then_reopen", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "bridge.db")
		s, err := OpenStore(path)
		if err != nil {
			t.Fatal(err)
		}
		requireV64(t, s.db, "initial")
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		// Simulate a v63 binary opening a v64 store: skips higher steps, keeps extra tables, writes ID-less row.
		raw, err := sql.Open("sqlite", dsn.File(path, "_pragma=busy_timeout(5000)"))
		if err != nil {
			t.Fatal(err)
		}
		var v int
		if err := raw.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil || v < 64 {
			t.Fatalf("v63 read user_version=%d (err %v), want >=64", v, err)
		}
		if _, err := raw.Exec(`INSERT INTO playback_history
			(device_token, path, started_at, duration_used, codec, variant_id, iface_type, device_name, output_rate, is_dop, received_at)
			VALUES ('deadbeef', 'Legacy/01.flac', 1765800000000000009, 12.25, 'FLAC', NULL, NULL, NULL, 0, 0, 1765800001000000000)`); err != nil {
			t.Fatal(err)
		}
		if err := raw.Close(); err != nil {
			t.Fatal(err)
		}

		s2, err := OpenStore(path)
		if err != nil {
			t.Fatal(err)
		}
		defer s2.Close()
		requireV64(t, s2.db, "reopen after v63 write")
		list, err := s2.ListHistory(ctx, "", 10, 0)
		if err != nil || len(list) != 1 || list[0].Path != "Legacy/01.flac" || !strings.EqualFold(list[0].SourceDeviceToken, "deadbeef") {
			t.Fatalf("after v63 write: %+v (err %v)", list, err)
		}
		if list[0].HistoryEventID != "" {
			t.Errorf("after v63 write: legacy row has HistoryEventID=%q, want empty", list[0].HistoryEventID)
		}
		if tables, ok := RequiredSchema(64); !ok || len(tables["playback_history_identified"]) == 0 || len(tables["history_sync_state"]) == 0 {
			t.Errorf("RequiredSchema(64) = %v, ok=%v", tables, ok)
		}
		if tables, ok := RequiredSchema(LadderTop() + 1); ok || tables != nil {
			t.Errorf("RequiredSchema(%d) = %v, ok=%v, want rejected", LadderTop()+1, tables, ok)
		}
	})
}
