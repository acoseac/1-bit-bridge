package manifest

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Backlog B761: the Deezer portrait lookups a stamp could not make are kept
// on their row, bound to its artist and its file, beside one retry account
// per artist and name (migration v63).

const (
	pendingArtist = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	pendingOther  = "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
)

// requireV63 fails unless db holds what v63 adds: the four claim columns, the
// shared retry table, the partial index and user_version 63; the first
// missing piece is named.
func requireV63(t *testing.T, db *sql.DB, stage string) {
	t.Helper()
	for _, col := range []string{"deezer_pending_query", "deezer_pending_mbid", "deezer_pending_size", "deezer_pending_mtime_ns"} {
		if ok, err := atlasColumnExists(db, "tracks", col); err != nil || !ok {
			t.Fatalf("tracks.%s absent after %s (err %v)", col, stage, err)
		}
	}
	var table, index string
	_ = db.QueryRow(`SELECT COALESCE((SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'deezer_portrait_attempts'), '')`).Scan(&table)
	_ = db.QueryRow(`SELECT COALESCE((SELECT sql FROM sqlite_master WHERE type = 'index' AND name = 'idx_tracks_deezer_pending'), '')`).Scan(&index)
	if table == "" || !strings.Contains(index, "WHERE deezer_pending_query IS NOT NULL") {
		t.Fatalf("after %s: deezer_portrait_attempts %q, idx_tracks_deezer_pending %q", stage, table, index)
	}
	var v int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil || v != LadderTop() {
		t.Fatalf("user_version %d after %s (err %v), want %d", v, stage, err, LadderTop())
	}
}

// TestDeferredPortraitMigration opens a genuine v62 store holding completed,
// imageless rows through the production open, once whole, once with v63's
// first column already added (a step that died before user_version moved),
// and a fresh store, each reopened: v63's schema is there every time, and no
// row of an older binary is given a claim it never recorded.
func TestDeferredPortraitMigration(t *testing.T) {
	ctx := context.Background()
	for _, leg := range []string{"upgrade", "partial", "fresh", "reopen"} {
		t.Run(leg, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "bridge.db")
			if leg != "fresh" {
				if err := WriteDatabaseAtVersionForTest(path, 62); err != nil {
					t.Fatal(err)
				}
				raw, err := sql.Open("sqlite", path)
				if err != nil {
					t.Fatal(err)
				}
				for i, p := range []string{"A/1.flac", "A/2.flac"} {
					if _, err := raw.Exec(`INSERT INTO tracks(path, size, mtime_ns, tags_json, indexed_at, enriched_at) VALUES (?, 1, 1, ?, ?, 5)`,
						p, `{"path":"`+p+`","artistMBID":"`+pendingArtist+`"}`, i+1); err != nil {
						t.Fatal(err)
					}
				}
				if leg == "partial" {
					if _, err := raw.Exec(`ALTER TABLE tracks ADD COLUMN deezer_pending_query TEXT`); err != nil {
						t.Fatal(err)
					}
				}
				_ = raw.Close()
			}
			for open := 1; open <= 2; open++ {
				s, err := OpenStore(path)
				if err != nil {
					t.Fatal(err)
				}
				requireV63(t, s.db, leg)
				var claimed int
				if err := s.db.QueryRow(`SELECT COUNT(*) FROM tracks WHERE deezer_pending_query IS NOT NULL OR deezer_pending_mbid IS NOT NULL`).Scan(&claimed); err != nil || claimed != 0 {
					t.Errorf("%s: %d legacy row(s) given a claim (err %v)", leg, claimed, err)
				}
				if probe, err := s.ArtistMBIDPortraitDeferred(ctx, pendingArtist); probe || err != nil {
					t.Errorf("%s: a legacy artist reads deferred (%v, %v)", leg, probe, err)
				}
				_ = s.Close()
				if leg != "reopen" {
					break
				}
			}
		})
	}
}

// stampWithClaim reads path back, gives it artist mbid and a claim for name,
// and stamps it, as a pass the Deezer switch refused does.
func stampWithClaim(t *testing.T, s *Store, path, mbid, name string) {
	t.Helper()
	tr, err := s.GetTrack(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	tr.ArtistMBID = mbid
	tr.DeferPortrait(mbid, PortraitName{Name: name, Key: strings.ToLower(name)})
	if err := s.MarkEnriched(context.Background(), tr); err != nil {
		t.Fatal(err)
	}
}

// v62MarkEnrichedSQL is the stamp v62's binary runs: it writes tags_json and
// enriched_at, and nothing of the claim columns it does not know.
const v62MarkEnrichedSQL = `UPDATE tracks SET tags_json = ?, enriched_at = ?, indexed_at = indexed_at + 1 WHERE path = ?`

// TestStalePortraitCompletionKeepsReplacement holds a deferred completion
// after its read while the path is changed, or deleted and inserted again,
// and its replacement is stamped with a claim of its own by the same artist
// and name: the late completion settles nothing of the replacement. And an
// older binary's stamp that moves the artist, or its upsert of a changed file
// stamped with the same artist, leaves no claim the queue or the route's
// probe reads, once the store is opened again.
func TestStalePortraitCompletionKeepsReplacement(t *testing.T) {
	ctx := context.Background()
	for _, leg := range []string{"changed", "reinserted"} {
		t.Run(leg, func(t *testing.T) {
			s := openTestStore(t)
			tr := Track{Path: "A/1.flac", Size: 1, ModTime: time.Unix(10, 0), Artist: "Tag"}
			if err := s.UpsertTrack(ctx, &tr); err != nil {
				t.Fatal(err)
			}
			stampWithClaim(t, s, tr.Path, pendingArtist, "Name A")
			page, err := s.DeferredPortraitPage(ctx, time.Now(), 10)
			if err != nil || len(page) != 1 {
				t.Fatalf("the page read %d claim(s) (err %v), want the one stamped", len(page), err)
			}
			if leg == "changed" {
				tr.Size = 2
			} else if err := s.DeleteTrack(ctx, tr.Path); err != nil {
				t.Fatal(err)
			}
			if err := s.UpsertTrack(ctx, &tr); err != nil {
				t.Fatal(err)
			}
			stampWithClaim(t, s, tr.Path, pendingArtist, "Name A")
			if d, ok, err := s.DeferredPortraitOf(ctx, tr.Path); !ok || err != nil || len(d.Names) != 1 {
				t.Fatalf("the replacement's claim was not recorded with Deezer off (%+v, %v, %v)", d, ok, err)
			}
			if err := s.SettleDeferredPortrait(ctx, page[0], nil); err != nil {
				t.Fatal(err)
			}
			if d, ok, _ := s.DeferredPortraitOf(ctx, tr.Path); !ok || len(d.Names) != 1 || d.Names[0].Name != "Name A" {
				t.Fatalf("stale completion cleared replacement query: %+v %v", d, ok)
			}
		})
	}

	t.Run("v62 writes", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "bridge.db")
		s, err := OpenStore(path)
		if err != nil {
			t.Fatal(err)
		}
		moved := Track{Path: "A/moved.flac", Size: 1, ModTime: time.Unix(10, 0)}
		replaced := Track{Path: "A/replaced.flac", Size: 1, ModTime: time.Unix(10, 0)}
		for _, tr := range []*Track{&moved, &replaced} {
			if err := s.UpsertTrack(ctx, tr); err != nil {
				t.Fatal(err)
			}
			stampWithClaim(t, s, tr.Path, pendingArtist, "Old Name")
		}
		// v62's stamp gives the first row another artist, and v62's upsert of a
		// changed file, then its stamp with the same artist, the second.
		blob, _ := json.Marshal(Track{Path: moved.Path, ArtistMBID: pendingOther})
		if _, err := s.db.Exec(v62MarkEnrichedSQL, blob, 9, moved.Path); err != nil {
			t.Fatal(err)
		}
		replaced.Size, replaced.Title = 2, "New Take"
		if err := s.UpsertTrack(ctx, &replaced); err != nil {
			t.Fatal(err)
		}
		blob, _ = json.Marshal(Track{Path: replaced.Path, ArtistMBID: pendingArtist, Size: 2})
		if _, err := s.db.Exec(v62MarkEnrichedSQL, blob, 9, replaced.Path); err != nil {
			t.Fatal(err)
		}
		_ = s.Close()
		if s, err = OpenStore(path); err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		page, err := s.DeferredPortraitPage(ctx, time.Now(), 10)
		if err != nil || len(page) != 0 {
			t.Errorf("the queue reads %+v (err %v) after an older binary's writes, want nothing", page, err)
		}
		for _, mbid := range []string{pendingArtist, pendingOther} {
			if probe, err := s.ArtistMBIDPortraitDeferred(ctx, mbid); probe || err != nil {
				t.Errorf("artist %s reads deferred (%v, %v) after an older binary's writes", mbid, probe, err)
			}
		}
		var stale int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM tracks WHERE deezer_pending_query IS NOT NULL`).Scan(&stale); err != nil || stale != 0 {
			t.Errorf("%d stale claim(s) kept past the reopen (err %v)", stale, err)
		}
	})
}

// TestPortraitRetentionOnOpen: an open drops an account no claim names once
// its last outcome is more than thirty days behind the store's clock, the one
// its writes are stamped by, keeps one a claim names whatever its age, and
// stamps and queues no row (backlog B761).
func TestPortraitRetentionOnOpen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "bridge.db")
	recorded := time.Now().Add(-31 * 24 * time.Hour)
	var now atomic.Int64
	open := func(at time.Time) *Store {
		now.Store(at.UnixNano())
		s, err := OpenStoreWithClockForTest(path, func() time.Time { return time.Unix(0, now.Load()) })
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	// kept reads which accounts the store holds, and the row's stamps.
	kept := func(s *Store) (lone, peer bool, stamps [2]int64) {
		for _, a := range []struct {
			key string
			to  *bool
		}{{"lone", &lone}, {"peer", &peer}} {
			got, err := s.PortraitAttemptOf(ctx, pendingArtist, a.key)
			if err != nil {
				t.Fatal(err)
			}
			*a.to = got.Terminal
		}
		if err := s.db.QueryRow(`SELECT enriched_at, indexed_at FROM tracks WHERE path = 'A/1.flac'`).Scan(&stamps[0], &stamps[1]); err != nil {
			t.Fatal(err)
		}
		return lone, peer, stamps
	}
	s := open(recorded)
	if err := s.UpsertTrack(ctx, &Track{Path: "A/1.flac", Size: 1, ModTime: time.Unix(10, 0)}); err != nil {
		t.Fatal(err)
	}
	stampWithClaim(t, s, "A/1.flac", pendingArtist, "Peer")
	for _, key := range []string{"lone", "peer"} {
		if err := s.RecordPortraitAnswer(ctx, pendingArtist, key, false, recorded); err != nil {
			t.Fatal(err)
		}
	}
	lone, peer, before := kept(s)
	_ = s.Close()
	if !lone || !peer || before[0] == 0 {
		t.Fatalf("recorded: lone %v, peer %v, stamps %v", lone, peer, before)
	}
	for _, c := range []struct {
		age  time.Duration
		kept bool
		says string
	}{
		{time.Minute, true, "recent terminal account pruned"},
		{30 * 24 * time.Hour, true, "an account exactly thirty days old pruned"},
		{30*24*time.Hour + time.Nanosecond, false, "an account past thirty days kept"},
	} {
		s := open(recorded.Add(c.age))
		lone, peer, stamps := kept(s)
		_ = s.Close()
		if lone != c.kept {
			t.Fatalf("reopened %v later: %s", c.age, c.says)
		}
		if !peer || stamps != before {
			t.Errorf("reopened %v later: the account a claim names kept %v, the row's stamps %v, want kept and %v", c.age, peer, stamps, before)
		}
	}
}
