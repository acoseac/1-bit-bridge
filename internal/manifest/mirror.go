package manifest

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// The copy route's index on a tenant bridge (backlog B1): mirror_objects
// (v63), the objects a home bridge copied, one a digest a bridge while live,
// and mirror_files (v64), its files, each pointing at the object it is
// served from. Nothing here reads or writes a track, a root or the manifest:
// a copy is no source, and the tenant reads no object.
//
// Every write that changes a reference is one write transaction, BEGIN
// IMMEDIATE under Store.mu (beginImmediate), so a count reaches 0 once, in
// the transaction that marks its object pending deletion, and a dedupe that
// races a drop either takes the object before the drop or finds it pending
// and takes nothing. A write the library hold fences runs its admit first
// inside the transaction, once the write lock is held: a hold that moved to
// held or deleting while a commit asked the signer publishes nothing.

// MirrorObjectKey names one object: its bridge and its id.
type MirrorObjectKey struct {
	BridgeID, ObjectID string
}

// MirrorObject is one object's row.
type MirrorObject struct {
	BridgeID, ObjectID string
	Size               int64
	SHA256             string
	Refs               int64
	// PendingSince is 0 for a live object, else the instant (Unix
	// nanoseconds) its count reached 0, since when it waits for the
	// deletion helper.
	PendingSince int64
	CommittedAt  int64
}

// MirrorPlacement is a file of a home bridge: its root and path as the home
// bridge's manifest names them, and the version token the manifest gave it.
type MirrorPlacement struct {
	Root, Path, Version string
}

// MirrorPublication is a commit's publication, recorded before its signer
// is asked (MirrorRecord) and settled by its commit or by a restart's; a
// later placement of its file, or a drop, fences it, and it then settles as
// an object no file will point at (MirrorStrand).
type MirrorPublication struct {
	BridgeID, ObjectID string
	Generation         int64
	Placement          MirrorPlacement
	Size               int64
	SHA256             string
}

// MirrorEntry is a file's row and the object it is served from.
type MirrorEntry struct {
	Version     string
	CommittedAt int64
	Object      MirrorObject
}

// The copy's refusals of a write.
var (
	// ErrMirrorSizeMismatch: a live object of the digest is there with
	// another size, which no file of that digest can have.
	ErrMirrorSizeMismatch = errors.New("mirror: a live object of that digest has another size")
	// ErrMirrorObjectConflict: the object id names an object of another
	// digest or size.
	ErrMirrorObjectConflict = errors.New("mirror: the object id names another object")
	// ErrMirrorObjectPending: the object id names an object pending
	// deletion, which is never published or taken again.
	ErrMirrorObjectPending = errors.New("mirror: the object is pending deletion")
	// ErrMirrorSuperseded: the publication is not recorded, or a later
	// placement of its file or a drop fenced it.
	ErrMirrorSuperseded = errors.New("mirror: a later placement or a drop fenced the publication")
	// errMirrorCount is a reference count the rows do not explain.
	errMirrorCount = errors.New("mirror: an object's reference count does not match its rows")
)

// mirrorWrite runs fn in one write transaction under s.mu, admit first: an
// error from either rolls everything back.
func (s *Store) mirrorWrite(ctx context.Context, admit func() error, fn func(tx *immediateTx, now int64) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.beginImmediate(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if admit != nil {
		if err := admit(); err != nil {
			return err
		}
	}
	if err := fn(tx, s.now().UnixNano()); err != nil {
		return err
	}
	return tx.Commit()
}

// MirrorDedupe points the file p of bridgeID at the bridge's live object of
// digest sha, a reference more and no byte: deduped is false, nothing
// written, where the bridge has no live object of that digest. released is
// the object the file pointed at before, where its count reached 0.
func (s *Store) MirrorDedupe(ctx context.Context, admit func() error, bridgeID string, p MirrorPlacement, size int64, sha string) (deduped bool, released []MirrorObjectKey, err error) {
	err = s.mirrorWrite(ctx, admit, func(tx *immediateTx, now int64) error {
		deduped, released = false, nil
		var objectID string
		var have int64
		switch err := tx.QueryRowContext(ctx,
			`SELECT object_id, size FROM mirror_objects WHERE bridge_id = ? AND sha256 = ? AND pending_since = 0`,
			bridgeID, sha).Scan(&objectID, &have); {
		case errors.Is(err, sql.ErrNoRows):
			return nil
		case err != nil:
			return err
		case have != size:
			return ErrMirrorSizeMismatch
		}
		r, err := pointFile(ctx, tx, bridgeID, p, objectID, now)
		if err != nil {
			return err
		}
		deduped, released = true, r
		return nil
	})
	if err != nil {
		return false, nil, err
	}
	return deduped, released, nil
}

// MirrorPublish publishes the verified object objectID of bridgeID, of size
// and digest sha, and points the file p at it, ending its recorded
// publication (ErrMirrorSuperseded where none is left). Published again, it
// changes no row but its record and holds while the file is at p's version
// of that digest.
// Where the bridge already has a live object of that digest (two
// uploads of one content), the file points at that one and objectID is
// recorded pending deletion at once. released is each object whose count
// reached 0 in this transaction: the file's earlier object, and such a
// duplicate.
func (s *Store) MirrorPublish(ctx context.Context, admit func() error, bridgeID, objectID string, p MirrorPlacement, size int64, sha string) (released []MirrorObjectKey, err error) {
	err = s.mirrorWrite(ctx, admit, func(tx *immediateTx, now int64) error {
		released = nil
		target := objectID
		var haveSize, pending int64
		var haveSHA string
		switch err := tx.QueryRowContext(ctx,
			`SELECT size, sha256, pending_since FROM mirror_objects WHERE bridge_id = ? AND object_id = ?`,
			bridgeID, objectID).Scan(&haveSize, &haveSHA, &pending); {
		case err == nil && (haveSize != size || haveSHA != sha):
			return ErrMirrorObjectConflict
		case err == nil:
			var version, fileSHA string
			if err := tx.QueryRowContext(ctx, `SELECT f.version, o.sha256 FROM mirror_files f JOIN mirror_objects o
				ON o.bridge_id = f.bridge_id AND o.object_id = f.object_id WHERE f.bridge_id = ? AND f.root = ? AND f.path = ?`,
				bridgeID, p.Root, p.Path).Scan(&version, &fileSHA); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			switch {
			case version == p.Version && fileSHA == sha:
				_, err := tx.ExecContext(ctx, `DELETE FROM mirror_publications WHERE bridge_id = ? AND object_id = ?`, bridgeID, objectID)
				return err
			case pending != 0:
				return ErrMirrorObjectPending
			}
			return ErrMirrorObjectConflict
		case !errors.Is(err, sql.ErrNoRows):
			return err
		default:
			res, err := tx.ExecContext(ctx, `DELETE FROM mirror_publications WHERE bridge_id = ? AND object_id = ? AND fenced = 0`, bridgeID, objectID)
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil || n != 1 {
				return cmp.Or(err, ErrMirrorSuperseded)
			}
			var live string
			var liveSize int64
			switch err := tx.QueryRowContext(ctx,
				`SELECT object_id, size FROM mirror_objects WHERE bridge_id = ? AND sha256 = ? AND pending_since = 0`,
				bridgeID, sha).Scan(&live, &liveSize); {
			case errors.Is(err, sql.ErrNoRows):
				if _, err := tx.ExecContext(ctx,
					`INSERT INTO mirror_objects(bridge_id, object_id, size, sha256, refs, pending_since, committed_at) VALUES (?, ?, ?, ?, 0, 0, ?)`,
					bridgeID, objectID, size, sha, now); err != nil {
					return err
				}
			case err != nil:
				return err
			case liveSize != size:
				return ErrMirrorSizeMismatch
			default:
				if _, err := tx.ExecContext(ctx,
					`INSERT INTO mirror_objects(bridge_id, object_id, size, sha256, refs, pending_since, committed_at) VALUES (?, ?, ?, ?, 0, ?, ?)`,
					bridgeID, objectID, size, sha, now, now); err != nil {
					return err
				}
				released = append(released, MirrorObjectKey{BridgeID: bridgeID, ObjectID: objectID})
				target = live
			}
		}
		r, err := pointFile(ctx, tx, bridgeID, p, target, now)
		if err != nil {
			return err
		}
		released = append(released, r...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return released, nil
}

// MirrorRecord records r durably, its commit synced (synchronous FULL on its
// connection), before the signer is asked to verify its object: a reply the
// bridge never takes leaves r for a restart to settle.
func (s *Store) MirrorRecord(ctx context.Context, r MirrorPublication) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `PRAGMA synchronous = FULL`); err != nil {
		return err
	}
	defer func() { _, _ = conn.ExecContext(context.WithoutCancel(ctx), `PRAGMA synchronous = NORMAL`) }()
	_, err = conn.ExecContext(ctx, `INSERT INTO mirror_publications(bridge_id, object_id, generation, root, path, version, size, sha256, recorded_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`, r.BridgeID, r.ObjectID, r.Generation,
		r.Placement.Root, r.Placement.Path, r.Placement.Version, r.Size, r.SHA256, s.now().UnixNano())
	return err
}

// MirrorPublications is every publication recorded and not settled.
func (s *Store) MirrorPublications(ctx context.Context) ([]MirrorPublication, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT bridge_id, object_id, generation, root, path, version, size, sha256
		FROM mirror_publications ORDER BY recorded_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MirrorPublication
	for rows.Next() {
		var r MirrorPublication
		p := &r.Placement
		if err := rows.Scan(&r.BridgeID, &r.ObjectID, &r.Generation, &p.Root, &p.Path, &p.Version, &r.Size, &r.SHA256); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// MirrorStrand settles r as an object no file will point at: its record
// ends and the object, of which the bridge holds no row, is pending deletion
// at once, so the deletion helper deletes what the signer kept.
func (s *Store) MirrorStrand(ctx context.Context, r MirrorPublication) error {
	return s.mirrorWrite(ctx, nil, func(tx *immediateTx, now int64) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM mirror_publications WHERE bridge_id = ? AND object_id = ?`, r.BridgeID, r.ObjectID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO mirror_objects(bridge_id, object_id, size, sha256, refs, pending_since, committed_at)
			VALUES (?, ?, ?, ?, 0, ?, ?) ON CONFLICT DO NOTHING`, r.BridgeID, r.ObjectID, r.Size, r.SHA256, now, now)
		return err
	})
}

// pointFile points the file p of bridgeID at target with p's version: a row
// new or moved takes a reference of target, and the object a moved row
// pointed at gives one up, marked pending deletion where its count reached 0
// (released). A row already at target changes its version and time alone.
func pointFile(ctx context.Context, tx *immediateTx, bridgeID string, p MirrorPlacement, target string, now int64) ([]MirrorObjectKey, error) {
	// A placement fences the file's other publications still recorded.
	if _, err := tx.ExecContext(ctx, `UPDATE mirror_publications SET fenced = 1 WHERE bridge_id = ? AND root = ? AND path = ?`, bridgeID, p.Root, p.Path); err != nil {
		return nil, err
	}
	var prev string
	err := tx.QueryRowContext(ctx,
		`SELECT object_id FROM mirror_files WHERE bridge_id = ? AND root = ? AND path = ?`,
		bridgeID, p.Root, p.Path).Scan(&prev)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO mirror_files(bridge_id, root, path, version, object_id, committed_at) VALUES (?, ?, ?, ?, ?, ?)`,
			bridgeID, p.Root, p.Path, p.Version, target, now); err != nil {
			return nil, err
		}
		return nil, addRefs(ctx, tx, bridgeID, target, 1)
	case err != nil:
		return nil, err
	case prev == target:
		_, err := tx.ExecContext(ctx,
			`UPDATE mirror_files SET version = ?, committed_at = ? WHERE bridge_id = ? AND root = ? AND path = ?`,
			p.Version, now, bridgeID, p.Root, p.Path)
		return nil, err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE mirror_files SET version = ?, object_id = ?, committed_at = ? WHERE bridge_id = ? AND root = ? AND path = ?`,
		p.Version, target, now, bridgeID, p.Root, p.Path); err != nil {
		return nil, err
	}
	if err := addRefs(ctx, tx, bridgeID, target, 1); err != nil {
		return nil, err
	}
	zero, err := releaseRefs(ctx, tx, bridgeID, prev, 1, now)
	if err != nil || !zero {
		return nil, err
	}
	return []MirrorObjectKey{{BridgeID: bridgeID, ObjectID: prev}}, nil
}

// addRefs gives the live object objectID n references more.
func addRefs(ctx context.Context, tx *immediateTx, bridgeID, objectID string, n int64) error {
	res, err := tx.ExecContext(ctx,
		`UPDATE mirror_objects SET refs = refs + ? WHERE bridge_id = ? AND object_id = ? AND pending_since = 0`,
		n, bridgeID, objectID)
	if err != nil {
		return err
	}
	if got, err := res.RowsAffected(); err != nil || got != 1 {
		return fmt.Errorf("%w: no live object took the reference", errMirrorCount)
	}
	return nil
}

// releaseRefs takes n references from objectID and reports whether its
// count reached 0 here, which marks it pending deletion at now.
func releaseRefs(ctx context.Context, tx *immediateTx, bridgeID, objectID string, n, now int64) (bool, error) {
	res, err := tx.ExecContext(ctx,
		`UPDATE mirror_objects SET refs = refs - ? WHERE bridge_id = ? AND object_id = ? AND refs >= ?`,
		n, bridgeID, objectID, n)
	if err != nil {
		return false, err
	}
	if got, err := res.RowsAffected(); err != nil || got != 1 {
		return false, fmt.Errorf("%w: fewer references than rows", errMirrorCount)
	}
	res, err = tx.ExecContext(ctx,
		`UPDATE mirror_objects SET pending_since = ? WHERE bridge_id = ? AND object_id = ? AND refs = 0 AND pending_since = 0`,
		now, bridgeID, objectID)
	if err != nil {
		return false, err
	}
	got, err := res.RowsAffected()
	return got == 1, err
}

// MirrorObjectOf is the object objectID of bridgeID; ok false where there is
// none.
func (s *Store) MirrorObjectOf(ctx context.Context, bridgeID, objectID string) (MirrorObject, bool, error) {
	o := MirrorObject{BridgeID: bridgeID, ObjectID: objectID}
	err := s.db.QueryRowContext(ctx,
		`SELECT size, sha256, refs, pending_since, committed_at FROM mirror_objects WHERE bridge_id = ? AND object_id = ?`,
		bridgeID, objectID).Scan(&o.Size, &o.SHA256, &o.Refs, &o.PendingSince, &o.CommittedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return MirrorObject{}, false, nil
	}
	if err != nil {
		return MirrorObject{}, false, err
	}
	return o, true, nil
}

// MirrorFileOf is the file root/path of bridgeID with its object; ok false
// where the bridge has copied no such file.
func (s *Store) MirrorFileOf(ctx context.Context, bridgeID, root, path string) (MirrorEntry, bool, error) {
	e := MirrorEntry{Object: MirrorObject{BridgeID: bridgeID}}
	err := s.db.QueryRowContext(ctx, `
		SELECT f.version, f.committed_at, o.object_id, o.size, o.sha256, o.refs, o.pending_since, o.committed_at
		  FROM mirror_files f
		  JOIN mirror_objects o ON o.bridge_id = f.bridge_id AND o.object_id = f.object_id
		 WHERE f.bridge_id = ? AND f.root = ? AND f.path = ?`,
		bridgeID, root, path).Scan(&e.Version, &e.CommittedAt, &e.Object.ObjectID, &e.Object.Size,
		&e.Object.SHA256, &e.Object.Refs, &e.Object.PendingSince, &e.Object.CommittedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return MirrorEntry{}, false, nil
	}
	if err != nil {
		return MirrorEntry{}, false, err
	}
	return e, true, nil
}

// MirrorDropScope is what a drop removes: every file of the bridge (All), or
// those of one root, or one path of a root and every path below it (a
// folder), compared as bytes.
type MirrorDropScope struct {
	BridgeID string
	All      bool
	Root     string
	// Path, where set, narrows the drop to it and what lies below it.
	Path string
}

// mirrorDropStatements is a drop's two statements, the references its rows
// hold an object and their removal, written out whole for each kind of
// scope; a folder is a byte range, never LIKE.
type mirrorDropStatements struct{ refs, drop string }

var (
	mirrorDropAll = mirrorDropStatements{
		`SELECT object_id, COUNT(*) FROM mirror_files WHERE bridge_id = ? GROUP BY object_id ORDER BY object_id`,
		`DELETE FROM mirror_files WHERE bridge_id = ?`,
	}
	mirrorDropRoot = mirrorDropStatements{
		`SELECT object_id, COUNT(*) FROM mirror_files WHERE bridge_id = ? AND root = ? GROUP BY object_id ORDER BY object_id`,
		`DELETE FROM mirror_files WHERE bridge_id = ? AND root = ?`,
	}
	mirrorDropPath = mirrorDropStatements{
		`SELECT object_id, COUNT(*) FROM mirror_files WHERE bridge_id = ? AND root = ? AND (path = ? OR (path >= ? AND path < ?)) GROUP BY object_id ORDER BY object_id`,
		`DELETE FROM mirror_files WHERE bridge_id = ? AND root = ? AND (path = ? OR (path >= ? AND path < ?))`,
	}
)

// statements is the scope's statements and their arguments.
func (d MirrorDropScope) statements() (mirrorDropStatements, []any) {
	switch {
	case d.All:
		return mirrorDropAll, []any{d.BridgeID}
	case d.Path == "":
		return mirrorDropRoot, []any{d.BridgeID, d.Root}
	}
	p := strings.TrimRight(d.Path, "/")
	return mirrorDropPath, []any{d.BridgeID, d.Root, p, p + "/", p + "0"}
}

// MirrorDrop removes the files of scope in one write transaction, takes their
// references from their objects and marks each object whose count reached 0
// pending deletion, returning those (marked) and how many files went
// (dropped). A drop that finds nothing changes nothing, so it is idempotent.
func (s *Store) MirrorDrop(ctx context.Context, scope MirrorDropScope) (dropped int64, marked []MirrorObjectKey, err error) {
	if scope.Path != "" && strings.TrimRight(scope.Path, "/") == "" {
		return 0, nil, errors.New("mirror: a drop's path names no file or folder")
	}
	stmts, args := scope.statements()
	err = s.mirrorWrite(ctx, nil, func(tx *immediateTx, now int64) error {
		dropped, marked = 0, nil
		counts, err := refsOf(ctx, tx, stmts.refs, args)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, stmts.drop, args...)
		if err != nil {
			return err
		}
		if dropped, err = res.RowsAffected(); err != nil {
			return err
		}
		// A drop fences the publications of its scope still recorded.
		if _, err := tx.ExecContext(ctx, strings.Replace(stmts.drop, "DELETE FROM mirror_files", "UPDATE mirror_publications SET fenced = 1", 1), args...); err != nil {
			return err
		}
		for _, c := range counts {
			zero, err := releaseRefs(ctx, tx, scope.BridgeID, c.objectID, c.n, now)
			if err != nil {
				return err
			}
			if zero {
				marked = append(marked, MirrorObjectKey{BridgeID: scope.BridgeID, ObjectID: c.objectID})
			}
		}
		return nil
	})
	if err != nil {
		return 0, nil, err
	}
	return dropped, marked, nil
}

type objectRefs struct {
	objectID string
	n        int64
}

// refsOf reads query's rows of an object id and a count, closing them before
// the transaction goes on.
func refsOf(ctx context.Context, tx *immediateTx, query string, args []any) ([]objectRefs, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []objectRefs
	for rows.Next() {
		var r objectRefs
		if err := rows.Scan(&r.objectID, &r.n); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// MirrorPendingDeletions is every object pending deletion, by bridge and id:
// listed again at every call until the deletion helper acknowledges it, so a
// lost listing loses nothing.
func (s *Store) MirrorPendingDeletions(ctx context.Context) ([]MirrorObject, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT bridge_id, object_id, size, sha256, refs, pending_since, committed_at
		  FROM mirror_objects WHERE pending_since != 0
		 ORDER BY bridge_id, object_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MirrorObject
	for rows.Next() {
		var o MirrorObject
		if err := rows.Scan(&o.BridgeID, &o.ObjectID, &o.Size, &o.SHA256, &o.Refs, &o.PendingSince, &o.CommittedAt); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// MirrorAcknowledgeDeleted removes each object of keys the deletion helper
// deleted, in one write transaction: removed counts those it removed, and an
// object already gone is none of its business (an acknowledgement repeated).
// A live object is never removed: it is returned in live.
func (s *Store) MirrorAcknowledgeDeleted(ctx context.Context, keys []MirrorObjectKey) (removed int64, live []MirrorObjectKey, err error) {
	err = s.mirrorWrite(ctx, nil, func(tx *immediateTx, _ int64) error {
		removed, live = 0, nil
		for _, k := range keys {
			res, err := tx.ExecContext(ctx,
				`DELETE FROM mirror_objects WHERE bridge_id = ? AND object_id = ? AND pending_since != 0 AND refs = 0`,
				k.BridgeID, k.ObjectID)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n == 1 {
				removed++
				continue
			}
			var pending int64
			switch err := tx.QueryRowContext(ctx,
				`SELECT pending_since FROM mirror_objects WHERE bridge_id = ? AND object_id = ?`,
				k.BridgeID, k.ObjectID).Scan(&pending); {
			case errors.Is(err, sql.ErrNoRows):
			case err != nil:
				return err
			default:
				live = append(live, k)
			}
		}
		return nil
	})
	if err != nil {
		return 0, nil, err
	}
	return removed, live, nil
}

// MirrorUsage is one bridge's copy: VerifiedBytes and Objects count its live
// objects, each once however many files it serves; the objects pending
// deletion are counted apart; Roots counts its files a root.
type MirrorUsage struct {
	BridgeID       string
	VerifiedBytes  int64
	Objects        int64
	PendingBytes   int64
	PendingObjects int64
	Files          int64
	Roots          []MirrorRootFiles
	// LastCommitAt is the latest commit of a file still copied (Unix
	// nanoseconds), 0 for none.
	LastCommitAt int64
}

// MirrorRootFiles is a root's count of copied files.
type MirrorRootFiles struct {
	Root  string
	Files int64
}

// MirrorUsage is each bridge's copy, by bridge id, or bridgeID's alone where
// it is set, read in one read transaction. A bridge with nothing copied is
// absent.
func (s *Store) MirrorUsage(ctx context.Context, bridgeID string) ([]MirrorUsage, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	// One bridge's, or every bridge's where bridgeID is "": the same three
	// statements, bridgeID bound once as ?1.
	args := []any{bridgeID}
	by := map[string]*MirrorUsage{}
	get := func(id string) *MirrorUsage {
		u := by[id]
		if u == nil {
			u = &MirrorUsage{BridgeID: id}
			by[id] = u
		}
		return u
	}
	objects := func(query string, set func(u *MirrorUsage, bytes, n int64)) error {
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var bytes, n int64
			if err := rows.Scan(&id, &bytes, &n); err != nil {
				return err
			}
			set(get(id), bytes, n)
		}
		return rows.Err()
	}
	if err := objects(`SELECT bridge_id, COALESCE(SUM(size), 0), COUNT(*) FROM mirror_objects WHERE pending_since = 0 AND (?1 = '' OR bridge_id = ?1) GROUP BY bridge_id`,
		func(u *MirrorUsage, b, n int64) { u.VerifiedBytes, u.Objects = b, n }); err != nil {
		return nil, err
	}
	if err := objects(`SELECT bridge_id, COALESCE(SUM(size), 0), COUNT(*) FROM mirror_objects WHERE pending_since != 0 AND (?1 = '' OR bridge_id = ?1) GROUP BY bridge_id`,
		func(u *MirrorUsage, b, n int64) { u.PendingBytes, u.PendingObjects = b, n }); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT bridge_id, root, COUNT(*), MAX(committed_at) FROM mirror_files WHERE (?1 = '' OR bridge_id = ?1) GROUP BY bridge_id, root`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, root string
		var n, last int64
		if err := rows.Scan(&id, &root, &n, &last); err != nil {
			return nil, err
		}
		u := get(id)
		u.Files += n
		u.Roots = append(u.Roots, MirrorRootFiles{Root: root, Files: n})
		u.LastCommitAt = max(u.LastCommitAt, last)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]MirrorUsage, 0, len(by))
	for _, u := range by {
		sort.Slice(u.Roots, func(i, j int) bool { return u.Roots[i].Root < u.Roots[j].Root })
		out = append(out, *u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].BridgeID < out[j].BridgeID })
	return out, nil
}
