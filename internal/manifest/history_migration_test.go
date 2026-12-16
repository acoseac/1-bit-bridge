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
		if err := db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil || v != 64 {
			t.Fatalf("%s: user_version=%d (err %v), want schema 64", stage, v, err)
		}
		for _, obj := range []struct{ kind, name string }{
			{"table", "playback_history_identified"},
			{"table", "history_sync_state"},
			{"index", "idx_history_identified_row"},
		} {
			var ddl string
			_ = db.QueryRow(`SELECT COALESCE((SELECT sql FROM sqlite_master WHERE type = ? AND name = ?), '')`, obj.kind, obj.name).Scan(&ddl)
			if ddl == "" {
				t.Fatalf("%s: missing %s %s", stage, obj.kind, obj.name)
			}
		}
		var fkCount int
		rows, err := db.Query(`PRAGMA foreign_key_list('playback_history_identified')`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			fkCount++
		}
		_ = rows.Close()
		if fkCount != 0 {
			t.Fatalf("%s: playback_history_identified has %d foreign keys, want 0 (no cascade)", stage, fkCount)
		}
		var counter int64
		if err := db.QueryRow(`SELECT counter FROM history_sync_state WHERE id = 1`).Scan(&counter); err != nil {
			t.Fatalf("%s: singleton sync counter missing: %v", stage, err)
		}
		if _, err := db.Exec(`INSERT INTO history_sync_state(id, counter) VALUES (2, 0)`); err == nil {
			t.Fatalf("%s: history_sync_state allowed id=2, want singleton CHECK", stage)
		}
	}

	for _, leg := range []string{"fresh", "upgrade", "partial-table", "partial-index", "reopen"} {
		t.Run(leg, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "bridge.db")
			if leg != "fresh" {
				seedV63(t, path)
			}
			if leg == "partial-table" || leg == "partial-index" {
				raw, err := sql.Open("sqlite", dsn.File(path, "_pragma=busy_timeout(5000)"))
				if err != nil {
					t.Fatal(err)
				}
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
				_ = raw.Close()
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
						if e.StartedAt != 1765800000123456001 || e.DurationUsed != 31.375 ||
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
		_ = raw.Close()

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
		if tables, ok := RequiredSchema(64); !ok || len(tables["playback_history_identified"]) == 0 || len(tables["history_sync_state"]) == 0 {
			t.Errorf("RequiredSchema(64) = %v, ok=%v", tables, ok)
		}
		if tables, ok := RequiredSchema(65); ok || tables != nil {
			t.Errorf("RequiredSchema(65) = %v, ok=%v, want rejected", tables, ok)
		}
	})
}
