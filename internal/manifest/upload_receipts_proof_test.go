package manifest

import (
	"context"
	"database/sql"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/dsn"
)

// What proves a receipt's file stored is kept with the receipt (migration v67,
// backlog B2023): the receipts that wait for the proof document of a library on
// mounted remote storage, and what is asked of them.

// byDocument is a receipt that waits for the proof document.
func byDocument(root, path string, n int64) UploadReceipt {
	r := receiptFor(root, path, n)
	r.Proof = ProofDocument
	return r
}

// TestUploadReceiptsV67 opens a filled v66 database: every receipt in it is
// proved by this bridge's own sync, as it was, stored or not, also where a step
// cut short had made the column and not its index, and at the open after.
func TestUploadReceiptsV67(t *testing.T) {
	for _, leg := range []struct{ name, added string }{
		{"no column yet", ""},
		{"the column without its index", `ALTER TABLE upload_receipts ADD COLUMN proof INTEGER NOT NULL DEFAULT 0`},
	} {
		t.Run(leg.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "bridge.db")
			if err := WriteDatabaseAtVersionForTest(path, 66); err != nil {
				t.Fatal(err)
			}
			raw, err := sql.Open("sqlite", dsn.File(path, "_pragma=busy_timeout(5000)"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = raw.Close() })
			waits, stored := receiptFor("/music", "waits.flac", 1), receiptFor("/music", "stored.flac", 2)
			stored.StoredAt = 1_900_000_000_000_000_000
			for _, r := range []UploadReceipt{waits, stored} {
				if _, err := raw.Exec(`INSERT INTO upload_receipts
					(root, path, size, mtime_ns, sha256, owner, session, received_at, stored_at)
					VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULLIF(?, 0))`, r.Root, r.Path, r.Size, r.ModTimeNS,
					r.SHA256, r.Owner, r.Session, r.ReceivedAt, r.StoredAt); err != nil {
					t.Fatal(err)
				}
			}
			if leg.added != "" {
				if _, err := raw.Exec(leg.added); err != nil {
					t.Fatal(err)
				}
			}
			if err := raw.Close(); err != nil {
				t.Fatal(err)
			}
			for open := 1; open <= 2; open++ {
				s, err := OpenStore(path)
				if err != nil {
					t.Fatalf("open %d: %v", open, err)
				}
				if v := readUserVersion(t, s.db); v != LadderTop() {
					t.Errorf("open %d: user_version = %d, want %d", open, v, LadderTop())
				}
				var index int
				if err := s.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master
					WHERE type = 'index' AND name = 'idx_upload_receipts_unproven'`).Scan(&index); err != nil || index != 1 {
					t.Errorf("open %d: %d indexes (err %v), want one", open, index, err)
				}
				got := receiptsOf(t, s, "/music", waits.Path, stored.Path)
				if len(got) != 2 || got[waits.Path] != waits || got[stored.Path] != stored {
					t.Errorf("open %d: the receipts are %+v, want %+v and %+v", open, got, waits, stored)
				}
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// TestAReceiptKeepsWhatProvesIt: the kind is read back as it was kept, a mark
// and a drop ask for it as for the rest of the receipt, and neither touches a
// receipt that is stored.
func TestAReceiptKeepsWhatProvesIt(t *testing.T) {
	s, ctx := newDeviceTestStore(t), context.Background()
	r := byDocument("/music", "a.flac", 1)
	keepReceipt(t, s, r)
	if got := receiptsOf(t, s, r.Root, r.Path)[r.Path]; got != r {
		t.Fatalf("read back %+v, want %+v", got, r)
	}
	at := time.Unix(1_900_000_000, 5)
	for name, change := range map[string]func(*UploadReceipt){
		"kind":    func(r *UploadReceipt) { r.Proof = ProofSync },
		"size":    func(r *UploadReceipt) { r.Size++ },
		"session": func(r *UploadReceipt) { r.Session = "another" },
	} {
		old := r
		change(&old)
		marked, err := s.MarkUploadStored(ctx, old, at)
		dropped, err2 := s.DropUploadReceipt(ctx, old)
		if marked || dropped || err != nil || err2 != nil {
			t.Errorf("a receipt of another %s: marked %v (%v), dropped %v (%v)", name, marked, err, dropped, err2)
		}
	}
	if done, err := s.MarkUploadStored(ctx, r, at); !done || err != nil {
		t.Fatalf("the receipt itself was not marked: %v, %v", done, err)
	}
	if done, err := s.DropUploadReceipt(ctx, r); done || err != nil {
		t.Errorf("a stored receipt was dropped: %v, %v", done, err)
	}
	next := byDocument("/music", "b.flac", 2)
	keepReceipt(t, s, next)
	if done, err := s.DropUploadReceipt(ctx, next); !done || err != nil {
		t.Errorf("a receipt that waits was not dropped: %v, %v", done, err)
	}
	if got := receiptsOf(t, s, "/music", "a.flac", "b.flac"); len(got) != 1 || got["a.flac"].StoredAt != at.UnixNano() {
		t.Errorf("left are %+v, want the stored one alone", got)
	}
}

// TestWhatWaitsIsProvedByTheDocumentFromNowOn: the change of a library's kind
// takes its waiting receipts alone. A stored one is proved already, a failed
// sync is no receipt, and another root is another library.
func TestWhatWaitsIsProvedByTheDocumentFromNowOn(t *testing.T) {
	s, ctx := newDeviceTestStore(t), context.Background()
	waits, stored := receiptFor("/music", "waits", 1), receiptFor("/music", "stored", 2)
	failed, other := receiptFor("/music", "failed", 3), receiptFor("/more", "waits", 4)
	stored.StoredAt, failed.SHA256 = 7, ""
	for _, r := range []UploadReceipt{waits, stored, failed, other} {
		keepReceipt(t, s, r)
	}
	for turn, want := range []int64{1, 0} {
		if n, err := s.ProveUploadsByDocument(ctx, "/music"); n != want || err != nil {
			t.Errorf("turn %d changed %d receipts (%v), want %d", turn, n, err, want)
		}
	}
	waits.Proof = ProofDocument
	got := receiptsOf(t, s, "/music", "waits", "stored", "failed")
	if got["waits"] != waits || got["stored"] != stored || got["failed"] != failed {
		t.Errorf("the library has %+v", got)
	}
	if got := receiptsOf(t, s, "/more", "waits")["waits"]; got != other {
		t.Errorf("the other library has %+v, want %+v", got, other)
	}
}

// TestWhatWaitsForTheDocumentComesOldestFirst pages through the receipts of one
// root that wait for the document, two of them received at one moment, past one
// that is stored, one this bridge proves itself and another root's, and sums
// them. Both questions are held to the partial index: they are asked beside
// receipts that are nearly all stored, the sum before every file a commit
// places.
func TestWhatWaitsForTheDocumentComesOldestFirst(t *testing.T) {
	s, ctx := newDeviceTestStore(t), context.Background()
	if bytes, oldest, err := s.UnprovenUploads(ctx, "/music"); bytes != 0 || oldest != 0 || err != nil {
		t.Errorf("an empty table waits for %d bytes since %d (%v)", bytes, oldest, err)
	}
	keep := func(path string, received, size int64, change func(*UploadReceipt)) {
		r := byDocument("/music", path, size)
		r.ReceivedAt = received
		if change != nil {
			change(&r)
		}
		keepReceipt(t, s, r)
	}
	keep("e", 30, 1, nil)
	keep("d", 10, 10, nil)
	keep("b", 20, 100, nil)
	keep("a", 20, 1000, nil)
	keep("c", 40, 10_000, nil)
	keep("stored", 1, 100_000, func(r *UploadReceipt) { r.StoredAt = 5 })
	keep("synced", 2, 100_000, func(r *UploadReceipt) { r.Proof = ProofSync })
	keep("more", 3, 100_000, func(r *UploadReceipt) { r.Root = "/more" })

	var got []string
	for at, after := int64(0), ""; ; {
		page, err := s.UnprovenUploadReceipts(ctx, "/music", at, after, 2)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		for _, r := range page {
			got = append(got, r.Path)
		}
		at, after = page[len(page)-1].ReceivedAt, page[len(page)-1].Path
	}
	if want := []string{"d", "a", "b", "e", "c"}; !slices.Equal(got, want) {
		t.Errorf("what waits comes as %v, want %v", got, want)
	}
	if bytes, oldest, err := s.UnprovenUploads(ctx, "/music"); bytes != 11_111 || oldest != 10 || err != nil {
		t.Errorf("%d bytes wait since %d (%v), want 11111 since 10", bytes, oldest, err)
	}

	// Without the whole of the index's WHERE in it a question reads every
	// receipt of the root, which is the control.
	const index = "idx_upload_receipts_unproven"
	short := strings.Replace(unprovenUploadsSQL, " AND proof = 1", "", 1)
	if plan := explainPlan(t, s, short, "/music"); short == unprovenUploadsSQL || strings.Contains(plan, index) {
		t.Fatalf("the control's plan is %q", plan)
	}
	for _, q := range []struct {
		name, sql, search string
		args              []any
	}{
		{"the receipts", unprovenUploadReceiptsSQL, index + " (root=? AND (received_at,path)>(?,?))", []any{"/music", 0, "", 2}},
		{"their sum", unprovenUploadsSQL, "COVERING INDEX " + index + " (root=?)", []any{"/music"}},
	} {
		if plan := explainPlan(t, s, q.sql, q.args...); !strings.Contains(plan, q.search) || strings.Contains(plan, "TEMP B-TREE") {
			t.Errorf("%s: the plan is %q, want a search of %s and no sort", q.name, plan, q.search)
		}
	}
}
