package manifest

import (
	"context"
	"fmt"
	"slices"
	"time"
)

// This file is the store's half of a bridge that receives music from another
// one (backlog B2023, internal/upload's receiver): the receipts, table
// upload_receipts of migrations v66 and v67. What a receipt lets anybody say is
// decided there; the store keeps it and never looks at a file.

// What proves a receipt's file stored (UploadReceipt.Proof). It is kept with the
// receipt, so that no later setting changes what its file still waits for.
const (
	ProofSync     = 0 // this bridge's own sync of the file and of its folders
	ProofDocument = 1 // the proof document of a library on mounted remote storage
)

// UploadReceipt says that this bridge read these bytes and brought them into
// the library at this path. It is about a version of the file: with another
// size or modification time there now, it says nothing. One with no SHA256 is no
// receipt: it says that a sync of that version of the file has failed.
type UploadReceipt struct {
	Root      string // the library root, as configured
	Path      string // relative to Root, with forward slashes
	Size      int64
	ModTimeNS int64
	SHA256    string // of the whole file, lower-case hex, or empty
	Owner     string // the id of the upload token it came with
	Session   string // the upload session that brought it in

	// ReceivedAt is when this bridge began to place the file, and StoredAt when
	// the file was known to be stored, in the way Proof names, 0 until then.
	// Both in Unix nanoseconds.
	ReceivedAt int64
	StoredAt   int64
	Proof      int // ProofSync or ProofDocument
}

const uploadReceiptColumns = `root, path, size, mtime_ns, sha256, owner, session, received_at, COALESCE(stored_at, 0), proof`

// PutUploadReceipt keeps r, in place of any receipt its path had.
func (s *Store) PutUploadReceipt(ctx context.Context, r UploadReceipt) error {
	var stored any
	if r.StoredAt != 0 {
		stored = r.StoredAt
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO upload_receipts
			(root, path, size, mtime_ns, sha256, owner, session, received_at, stored_at, proof)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (root, path) DO UPDATE SET
			size        = excluded.size,
			mtime_ns    = excluded.mtime_ns,
			sha256      = excluded.sha256,
			owner       = excluded.owner,
			session     = excluded.session,
			received_at = excluded.received_at,
			stored_at   = excluded.stored_at,
			proof       = excluded.proof`,
		r.Root, r.Path, r.Size, r.ModTimeNS, r.SHA256, r.Owner, r.Session, r.ReceivedAt, stored, r.Proof); err != nil {
		return fmt.Errorf("keep upload receipt: %w", err)
	}
	return nil
}

// whereTheReceiptWaits is one receipt as it was read, while it is not stored.
const whereTheReceiptWaits = `
	 WHERE root = ? AND path = ? AND stored_at IS NULL
	   AND size = ? AND mtime_ns = ? AND sha256 = ? AND session = ? AND received_at = ? AND proof = ?`

// MarkUploadStored sets r's StoredAt to at, where the table still holds r as it
// was read, and reports whether it did: a receipt that took its place since is
// of another file, and one whose proof is another by now waits for that one.
func (s *Store) MarkUploadStored(ctx context.Context, r UploadReceipt, at time.Time) (bool, error) {
	return s.changeUploadReceipt(ctx, "mark upload stored",
		`UPDATE upload_receipts SET stored_at = ?`+whereTheReceiptWaits, r, at.UnixNano())
}

// DropUploadReceipt removes r, where the table still holds it as it was read
// and it is not stored, and reports whether it did.
func (s *Store) DropUploadReceipt(ctx context.Context, r UploadReceipt) (bool, error) {
	return s.changeUploadReceipt(ctx, "drop upload receipt", `DELETE FROM upload_receipts`+whereTheReceiptWaits, r)
}

func (s *Store) changeUploadReceipt(ctx context.Context, what, query string, r UploadReceipt, first ...any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.ExecContext(ctx, query, append(first,
		r.Root, r.Path, r.Size, r.ModTimeNS, r.SHA256, r.Session, r.ReceivedAt, r.Proof)...)
	if err != nil {
		return false, fmt.Errorf("%s: %w", what, err)
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// ProveUploadsByDocument makes ProofDocument the proof of every receipt under
// root that waits for ProofSync, and reports how many there were. What has no
// SHA256 waits for nothing, and stays as it is.
func (s *Store) ProveUploadsByDocument(ctx context.Context, root string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.ExecContext(ctx, `UPDATE upload_receipts SET proof = 1
		 WHERE root = ? AND stored_at IS NULL AND proof = 0 AND sha256 != ''`, root)
	if err != nil {
		return 0, fmt.Errorf("change the proof of upload receipts: %w", err)
	}
	return res.RowsAffected()
}

// uploadReceiptPathsPerQuery bounds one query's list of paths.
const uploadReceiptPathsPerQuery = 500

// UploadReceipts is the receipts of these paths under root, by path; a path
// with none is not in it. Read-only; no s.mu.
func (s *Store) UploadReceipts(ctx context.Context, root string, paths []string) (map[string]UploadReceipt, error) {
	out := make(map[string]UploadReceipt)
	for some := range slices.Chunk(paths, uploadReceiptPathsPerQuery) {
		args := make([]any, 0, len(some)+1)
		args = append(args, root)
		for _, p := range some {
			args = append(args, p)
		}
		found, err := s.queryUploadReceipts(ctx, `SELECT `+uploadReceiptColumns+`
			FROM upload_receipts WHERE root = ? AND path IN (`+placeholders(len(some))+`)`, args...)
		if err != nil {
			return nil, err
		}
		for _, r := range found {
			out[r.Path] = r
		}
	}
	return out, nil
}

// unstoredUploadReceiptsSQL asks the partial index of v66, whose WHERE it
// repeats. It names the index, since SQLite takes the primary key otherwise and
// reads every receipt of the root for the few that are not stored.
const unstoredUploadReceiptsSQL = `SELECT ` + uploadReceiptColumns + `
	FROM upload_receipts INDEXED BY idx_upload_receipts_unstored
	WHERE root = ? AND stored_at IS NULL AND path > ? AND sha256 != '' ORDER BY path LIMIT ?`

// UnstoredUploadReceipts is the receipts under root that have no StoredAt yet,
// in the order of their paths, from the first past after, at most limit of
// them. What has no SHA256 waits for nothing, and is left out. Read-only; no
// s.mu.
func (s *Store) UnstoredUploadReceipts(ctx context.Context, root, after string, limit int) ([]UploadReceipt, error) {
	return s.queryUploadReceipts(ctx, unstoredUploadReceiptsSQL, root, after, limit)
}

// The receipts that wait for the proof document are asked of the partial index
// of v67, whose WHERE both queries repeat, and which answers the sum by itself.
const (
	unprovenUploadReceiptsSQL = `SELECT ` + uploadReceiptColumns + `
	FROM upload_receipts
	WHERE root = ? AND stored_at IS NULL AND proof = 1 AND (received_at, path) > (?, ?)
	ORDER BY received_at, path LIMIT ?`

	unprovenUploadsSQL = `SELECT COALESCE(SUM(size), 0), COALESCE(MIN(received_at), 0)
	FROM upload_receipts
	WHERE root = ? AND stored_at IS NULL AND proof = 1`
)

// UnprovenUploadReceipts is the receipts under root that wait for the proof
// document, the one that waits longest first, from the first past the one of
// receivedAt and path, at most limit of them. Read-only; no s.mu.
func (s *Store) UnprovenUploadReceipts(ctx context.Context, root string, receivedAt int64, path string, limit int) ([]UploadReceipt, error) {
	return s.queryUploadReceipts(ctx, unprovenUploadReceiptsSQL, root, receivedAt, path, limit)
}

// UnprovenUploads is the bytes of all of those together, and the ReceivedAt of
// the one that waits longest, 0 where none waits. Read-only; no s.mu.
func (s *Store) UnprovenUploads(ctx context.Context, root string) (bytes, oldest int64, err error) {
	if err := s.db.QueryRowContext(ctx, unprovenUploadsSQL, root).Scan(&bytes, &oldest); err != nil {
		return 0, 0, fmt.Errorf("read upload receipts: %w", err)
	}
	return bytes, oldest, nil
}

func (s *Store) queryUploadReceipts(ctx context.Context, query string, args ...any) ([]UploadReceipt, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read upload receipts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []UploadReceipt
	for rows.Next() {
		var r UploadReceipt
		if err := rows.Scan(&r.Root, &r.Path, &r.Size, &r.ModTimeNS, &r.SHA256,
			&r.Owner, &r.Session, &r.ReceivedAt, &r.StoredAt, &r.Proof); err != nil {
			return nil, fmt.Errorf("read upload receipts: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read upload receipts: %w", err)
	}
	return out, nil
}
