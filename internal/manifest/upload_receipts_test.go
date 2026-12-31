package manifest

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/dsn"
)

// receiptFor is a receipt of path under root, of its own bytes and session.
func receiptFor(root, path string, n int64) UploadReceipt {
	return UploadReceipt{
		Root: root, Path: path, Size: n, ModTimeNS: 1_700_000_000_000_000_000 + n,
		SHA256: fmt.Sprintf("%064x", n), Owner: "up_1", Session: fmt.Sprintf("session-%d", n),
		ReceivedAt: 1_800_000_000_000_000_000 + n,
	}
}

func keepReceipt(t *testing.T, s *Store, r UploadReceipt) {
	t.Helper()
	if err := s.PutUploadReceipt(context.Background(), r); err != nil {
		t.Fatal(err)
	}
}

func receiptsOf(t *testing.T, s *Store, root string, paths ...string) map[string]UploadReceipt {
	t.Helper()
	got, err := s.UploadReceipts(context.Background(), root, paths)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// TestUploadReceiptsV66 opens a filled v65 database: its rows are as they were
// and the receipts are there and empty, also where a step cut short had made
// the table and not its index, and at the open after.
func TestUploadReceiptsV66(t *testing.T) {
	for _, leg := range []struct{ name, added string }{
		{"no table yet", ""},
		{"the table without its index", `CREATE TABLE upload_receipts (
			root TEXT NOT NULL, path TEXT NOT NULL, size INTEGER NOT NULL, mtime_ns INTEGER NOT NULL,
			sha256 TEXT NOT NULL, owner TEXT NOT NULL, session TEXT NOT NULL, received_at INTEGER NOT NULL,
			stored_at INTEGER, PRIMARY KEY (root, path)) WITHOUT ROWID`},
	} {
		t.Run(leg.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "bridge.db")
			if err := WriteDatabaseAtVersionForTest(path, 65); err != nil {
				t.Fatal(err)
			}
			raw, err := sql.Open("sqlite", dsn.File(path, "_pragma=busy_timeout(5000)"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = raw.Close() })
			if _, err := raw.Exec(`
				INSERT INTO tracks (path, size, mtime_ns, tags_json, indexed_at)
				VALUES ('Artist/Album/01.flac', 10, 20, '{"path":"Artist/Album/01.flac","size":10}', 30);
				INSERT INTO playlists (id, device_token, name, last_modified_at, updated_at, deleted, deleted_by)
				VALUES ('p', 'dev', 'Road', 100, 200, 0, '')`); err != nil {
				t.Fatal(err)
			}
			if leg.added != "" {
				if _, err := raw.Exec(leg.added); err != nil {
					t.Fatal(err)
				}
			}
			if err := raw.Close(); err != nil {
				t.Fatal(err)
			}
			r := receiptFor("/music", "Artist/Album/01.flac", 10)
			for open := 1; open <= 2; open++ {
				s, err := OpenStore(path)
				if err != nil {
					t.Fatalf("open %d: %v", open, err)
				}
				if v := readUserVersion(t, s.db); v != LadderTop() {
					t.Errorf("open %d: user_version = %d, want %d", open, v, LadderTop())
				}
				var tracks, playlists, index int
				if err := s.db.QueryRow(`SELECT (SELECT COUNT(*) FROM tracks), (SELECT COUNT(*) FROM playlists),
					(SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_upload_receipts_unstored')`).
					Scan(&tracks, &playlists, &index); err != nil || tracks != 1 || playlists != 1 || index != 1 {
					t.Errorf("open %d: %d tracks, %d playlists, %d index (err %v), want one of each", open, tracks, playlists, index, err)
				}
				got := receiptsOf(t, s, r.Root, r.Path)
				if open == 1 {
					if len(got) != 0 {
						t.Errorf("a library nobody sent anything to has the receipts %v", got)
					}
					keepReceipt(t, s, r)
				} else if got[r.Path] != r {
					t.Errorf("after the next open the receipt is %+v, want %+v", got[r.Path], r)
				}
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// TestAReceiptIsOfOneRootAndPath: a new one takes the old one's place and its
// StoredAt with it, and the same path under another root has its own.
func TestAReceiptIsOfOneRootAndPath(t *testing.T) {
	s := newDeviceTestStore(t)
	first := receiptFor("/music", "a.flac", 1)
	first.StoredAt = 77
	other := receiptFor("/more", "a.flac", 2)
	keepReceipt(t, s, first)
	keepReceipt(t, s, other)
	if got := receiptsOf(t, s, "/music", "a.flac")["a.flac"]; got != first {
		t.Fatalf("read back %+v, want %+v", got, first)
	}
	second := receiptFor("/music", "a.flac", 3)
	keepReceipt(t, s, second)
	if got := receiptsOf(t, s, "/music", "a.flac")["a.flac"]; got != second {
		t.Errorf("after a second receipt the path has %+v, want %+v", got, second)
	}
	if got := receiptsOf(t, s, "/more", "a.flac")["a.flac"]; got != other {
		t.Errorf("the other root's receipt is %+v, want %+v", got, other)
	}
	if got := receiptsOf(t, s, "/music", "A.flac", "b.flac"); len(got) != 0 {
		t.Errorf("paths with no receipt answered %v", got)
	}
}

// TestReceiptsOfManyPathsAreReadInPieces asks for more paths than one query
// takes.
func TestReceiptsOfManyPathsAreReadInPieces(t *testing.T) {
	s := newDeviceTestStore(t)
	const n = 2*uploadReceiptPathsPerQuery + 1
	paths := make([]string, n)
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := range paths {
		paths[i] = fmt.Sprintf("%04d.flac", i)
		if i%2 == 0 {
			if _, err := tx.Exec(`INSERT INTO upload_receipts
				(root, path, size, mtime_ns, sha256, owner, session, received_at) VALUES ('/music', ?, ?, 0, '', '', '', 0)`,
				paths[i], i); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	got := receiptsOf(t, s, "/music", paths...)
	if len(got) != n/2+1 {
		t.Fatalf("%d receipts, want %d", len(got), n/2+1)
	}
	for i, p := range paths {
		if r, ok := got[p]; ok != (i%2 == 0) || ok && r.Size != int64(i) {
			t.Fatalf("%s: %+v (there: %v)", p, r, ok)
		}
	}
}

// TestAReceiptIsMarkedStoredOnlyAsItWasRead: the mark lands on the receipt it
// was decided for and on no other version of it, and once.
func TestAReceiptIsMarkedStoredOnlyAsItWasRead(t *testing.T) {
	s := newDeviceTestStore(t)
	r := receiptFor("/music", "a.flac", 1)
	keepReceipt(t, s, r)
	at := time.Unix(1_900_000_000, 5)
	mark := func(r UploadReceipt) bool {
		t.Helper()
		done, err := s.MarkUploadStored(context.Background(), r, at)
		if err != nil {
			t.Fatal(err)
		}
		return done
	}
	for name, change := range map[string]func(*UploadReceipt){
		"root":        func(r *UploadReceipt) { r.Root = "/more" },
		"path":        func(r *UploadReceipt) { r.Path = "b.flac" },
		"size":        func(r *UploadReceipt) { r.Size++ },
		"time":        func(r *UploadReceipt) { r.ModTimeNS++ },
		"digest":      func(r *UploadReceipt) { r.SHA256 = strings.Repeat("0", 64) },
		"session":     func(r *UploadReceipt) { r.Session = "another" },
		"received at": func(r *UploadReceipt) { r.ReceivedAt++ },
	} {
		old := r
		change(&old)
		if mark(old) {
			t.Errorf("a receipt of another %s was marked", name)
		}
	}
	if got := receiptsOf(t, s, r.Root, r.Path)[r.Path]; got != r {
		t.Fatalf("the refused marks left %+v, want %+v", got, r)
	}
	if !mark(r) {
		t.Fatal("the receipt itself was not marked")
	}
	want := r
	want.StoredAt = at.UnixNano()
	if got := receiptsOf(t, s, r.Root, r.Path)[r.Path]; got != want {
		t.Errorf("marked, it is %+v, want %+v", got, want)
	}
	if mark(r) {
		t.Error("a stored receipt was marked again")
	}
}

// TestTheUnstoredReceiptsAreAskedOfTheirIndex pages through them, past one that is
// stored and past a failed sync, which is no receipt, and holds the query to the
// partial index: the pass that asks it runs every ten minutes beside receipts that
// are nearly all stored.
func TestTheUnstoredReceiptsAreAskedOfTheirIndex(t *testing.T) {
	s := newDeviceTestStore(t)
	for i, name := range []string{"e", "b", "d", "a", "c", "ab"} {
		r := receiptFor("/music", name, int64(i))
		switch name {
		case "c":
			r.StoredAt = 1
		case "ab":
			r.SHA256 = ""
		}
		keepReceipt(t, s, r)
	}
	keepReceipt(t, s, receiptFor("/more", "a", 9))
	var got []string
	for after := ""; ; {
		page, err := s.UnstoredUploadReceipts(context.Background(), "/music", after, 2)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		for _, r := range page {
			got = append(got, r.Path)
		}
		after = page[len(page)-1].Path
	}
	if strings.Join(got, "") != "abde" {
		t.Errorf("the unstored receipts of the root are %v, want a, b, d and e", got)
	}

	// Without the index's name in it the same query reads every receipt of the
	// root, which is the control.
	const index = "idx_upload_receipts_unstored"
	unnamed := strings.Replace(unstoredUploadReceiptsSQL, "INDEXED BY "+index, "", 1)
	if plan := explainPlan(t, s, unnamed, "/music", "", 2); strings.Contains(plan, index) {
		t.Fatalf("the query uses the index unasked (%s), so its name can go", plan)
	}
	if plan := explainPlan(t, s, unstoredUploadReceiptsSQL, "/music", "", 2); !strings.Contains(plan, index+" (root=? AND path>?)") {
		t.Errorf("the plan is %q, want a search of %s", plan, index)
	}
}
