package manifest

import (
	"context"
	"fmt"
	"slices"
	"time"
)

// This file is the store's half of a bridge that receives music from another
// one (backlog B2023, internal/upload's receiver): the receipts, table
// upload_receipts of migration v66. What a receipt lets anybody say is decided
// there; the store keeps it and never looks at a file.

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
	// the file and every folder on its way were known to be on the disk, 0
	// until then. Both in Unix nanoseconds.
	ReceivedAt int64
	StoredAt   int64
}

const uploadReceiptColumns = `root, path, size, mtime_ns, sha256, owner, session, received_at, COALESCE(stored_at, 0)`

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
			(root, path, size, mtime_ns, sha256, owner, session, received_at, stored_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (root, path) DO UPDATE SET
			size        = excluded.size,
			mtime_ns    = excluded.mtime_ns,
			sha256      = excluded.sha256,
			owner       = excluded.owner,
			session     = excluded.session,
			received_at = excluded.received_at,
			stored_at   = excluded.stored_at`,
		r.Root, r.Path, r.Size, r.ModTimeNS, r.SHA256, r.Owner, r.Session, r.ReceivedAt, stored); err != nil {
		return fmt.Errorf("keep upload receipt: %w", err)
	}
	return nil
}

// MarkUploadStored sets r's StoredAt to at, where the table still holds r as it
// was read, and reports whether it did: a receipt that took its place since is
// of another file.
func (s *Store) MarkUploadStored(ctx context.Context, r UploadReceipt, at time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.ExecContext(ctx, `
		UPDATE upload_receipts SET stored_at = ?
		 WHERE root = ? AND path = ? AND stored_at IS NULL
		   AND size = ? AND mtime_ns = ? AND sha256 = ? AND session = ? AND received_at = ?`,
		at.UnixNano(), r.Root, r.Path, r.Size, r.ModTimeNS, r.SHA256, r.Session, r.ReceivedAt)
	if err != nil {
		return false, fmt.Errorf("mark upload stored: %w", err)
	}
	n, err := res.RowsAffected()
	return n == 1, err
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
			&r.Owner, &r.Session, &r.ReceivedAt, &r.StoredAt); err != nil {
			return nil, fmt.Errorf("read upload receipts: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read upload receipts: %w", err)
	}
	return out, nil
}
