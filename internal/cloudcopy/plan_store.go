package cloudcopy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"

	_ "modernc.org/sqlite" // the driver sql.Open names

	"github.com/acoseac/1-bit-bridge/internal/dsn"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// PlanFileName is the database, in the data directory, that holds the plan of a
// copy and the copy, with no secret in it. The bridge's snapshot leaves it out as
// it does the sign-in's file: a plan belongs to one sign-in and to one state of the
// library, and is made again.
const PlanFileName = "cloud-copy.db"

// planVersion is the version of planTables. A database of any other is another
// release's, and is left as it is; no release has had 1.
const planVersion = 2

const planTables = `
	CREATE TABLE plans (
		id   INTEGER PRIMARY KEY AUTOINCREMENT,
		head TEXT NOT NULL                 -- the plan but for its files (planHead)
	);
	CREATE TABLE files (
		id    INTEGER PRIMARY KEY,
		plan  INTEGER NOT NULL,
		root  INTEGER NOT NULL,            -- which of the plan's roots, -1 for none
		disk  TEXT NOT NULL,               -- where it lies, in the disk's spelling
		name  TEXT NOT NULL,               -- what a copy would call it
		fold  TEXT NOT NULL,               -- name, whatever its case
		size  INTEGER NOT NULL,
		mtime INTEGER NOT NULL,            -- in nanoseconds
		grp   TEXT NOT NULL,               -- '' until the library has said
		song  TEXT NOT NULL,               -- of a correction file, the song it belongs to
		twin  INTEGER NOT NULL DEFAULT 0,  -- another to send differs from it in case alone
		-- What became of it in the copy, which changes nothing of the plan's own.
		outcome TEXT NOT NULL DEFAULT '',  -- '' for nothing yet
		reason  TEXT NOT NULL DEFAULT '',
		digest  TEXT NOT NULL DEFAULT '',  -- SHA-256 in hex, as this bridge read it
		said    INTEGER NOT NULL DEFAULT 0, -- when, in nanoseconds
		tries   INTEGER NOT NULL DEFAULT 0, -- how many batches gave it an outcome
		UNIQUE (plan, disk)
	);
	CREATE TABLE copy (
		id     INTEGER PRIMARY KEY CHECK (id = 1), -- the last copy alone
		plan   INTEGER NOT NULL,                   -- whose files it copies
		head   TEXT NOT NULL,                      -- the copy but for its files (copyHead)
		batch  TEXT NOT NULL,                      -- the ids of the files under way
		record TEXT NOT NULL                       -- how far they are (SessionRecord), '' for not begun
	);
	-- Each index ends with the id by itself, which is the row's own.
	CREATE INDEX files_by_group ON files (plan, grp, name);
	CREATE INDEX files_by_name ON files (plan, name);
	CREATE INDEX files_by_fold ON files (plan, fold);
	CREATE INDEX files_twins ON files (plan, name) WHERE twin = 1;
	CREATE INDEX files_of_songs ON files (plan, song) WHERE song <> '';
	CREATE INDEX files_to_copy ON files (plan, name) WHERE ` + toCopy + `;
	CREATE INDEX files_to_try ON files (plan, name) WHERE ` + toTry + `;
	CREATE INDEX files_by_outcome ON files (plan, outcome, name) WHERE outcome <> '';
	PRAGMA user_version = 2;`

// The files that a copy has to see to: those it takes from the plan and nothing
// became of yet, and those that get their one later try.
const (
	toCopy = `outcome = '' AND grp IN ('` + GroupToSend + `', '` + GroupThere + `')`
	toTry  = `tries = 1 AND outcome IN ('` + string(OutcomeUnreadable) + `', '` + string(OutcomeUnknown) + `')`
)

// tidyPart is how many files of a plan that is over go in one transaction.
const tidyPart = 5000

// groupExpected is the group of a song that the index has in a source, until the
// walk of the source comes to it or a look at the disk decides (making.missing).
// No plan that is ready has one.
const groupExpected = "expected"

// file is one file of a plan, and of the copy what became of it.
type file struct {
	id    int64
	root  int
	disk  string
	name  string
	size  int64
	mtime int64
	group string
	song  string

	outcome Outcome
	reason  string
	digest  string
	said    int64
	tries   int
	was     Outcome // outcome, as the database has it
	word    checked // the library's for it, where a check asked
}

// planStore is the database of the plan and of its copy. The planner's goroutine
// alone writes it, and no transaction of its is open while a disk of the music or
// the library is asked.
type planStore struct {
	// db is for reading, and for the parts of a plan: a commit of it may be lost
	// with the power, and the plan with it, which is made again. A sync with each
	// takes longer than all the rest: for 200,000 files in 20,000 folders the writes
	// came to 25 seconds with it and to 8 without, on an SSD.
	db *sql.DB
	// sure is for what cannot be made again: a commit of it is on the disk when it
	// returns, and with it every one before it.
	sure *sql.DB
}

func (s *planStore) close() error { return errors.Join(s.db.Close(), s.sure.Close()) }

// planFiles are the database and what SQLite keeps beside it, in the order they
// are removed: a log that outlived its database would be read into the next.
var planFiles = []string{PlanFileName + "-wal", PlanFileName + "-shm", PlanFileName + "-journal", PlanFileName}

// removePlans removes the plan's database from dir.
func removePlans(dir string) error {
	var failed error
	for _, name := range planFiles {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			failed = errors.Join(failed, err)
		}
	}
	return failed
}

// openPlans opens the plan's database in dir: nil where there is none, unless it
// is to be made. A link or anything else that is no file in its place, a file
// that is no database and one of another release are errors, and stay.
func openPlans(ctx context.Context, dir string, create bool) (_ *planStore, err error) {
	for _, name := range planFiles {
		info, err := os.Lstat(filepath.Join(dir, name))
		switch {
		case err == nil && !info.Mode().IsRegular():
			return nil, fmt.Errorf("%s is no file", name)
		case err != nil && !errors.Is(err, fs.ErrNotExist):
			return nil, err
		case err != nil && name == PlanFileName && !create:
			return nil, nil
		case err != nil && name == PlanFileName:
			if err := removePlans(dir); err != nil {
				return nil, err
			}
		}
	}
	if create { // 0600, and its owner the directory's: SQLite takes the file it finds
		f, err := fsutil.OpenLockFile(dir, PlanFileName)
		if err != nil {
			return nil, err
		}
		_ = f.Close()
	}
	db, err := openDB(dir, "_pragma=synchronous(NORMAL)")
	if err != nil {
		return nil, err
	}
	sure, err := openDB(dir, "_pragma=synchronous(FULL)&_pragma=fullfsync(ON)")
	if err != nil {
		return nil, errors.Join(err, db.Close())
	}
	sure.SetMaxOpenConns(1)
	s, version := &planStore{db, sure}, 0
	defer func() {
		if err != nil {
			_ = s.close()
		}
	}()
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return nil, err
	}
	if version == 0 {
		version = planVersion
		if err := write(ctx, db, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, planTables)
			return err
		}); err != nil {
			return nil, err
		}
	}
	if version != planVersion {
		return nil, fmt.Errorf("the database is of version %d, and this release reads %d", version, planVersion)
	}
	return s, nil
}

// openDB opens the database in dir with these settings beside those that every
// connection to it has.
func openDB(dir, settings string) (*sql.DB, error) {
	return sql.Open("sqlite", dsn.File(filepath.Join(dir, PlanFileName),
		"_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=checkpoint_fullfsync(ON)&"+settings))
}

// write makes change in a transaction of its own, over a planStore's db or sure.
func write(ctx context.Context, db *sql.DB, change func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := change(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// each runs query in one transaction, once for each of files, with what args
// gives for it, and answers how many rows that changed.
func (s *planStore) each(ctx context.Context, query string, files []file, args func(file) []any) (changed int64, err error) {
	err = write(ctx, s.db, func(tx *sql.Tx) (err error) {
		changed, err = eachIn(ctx, tx, query, files, args)
		return err
	})
	return changed, err
}

// eachIn is each in a transaction of the caller's.
func eachIn(ctx context.Context, tx *sql.Tx, query string, files []file, args func(file) []any) (changed int64, err error) {
	st, err := tx.PrepareContext(ctx, query)
	if err != nil {
		return 0, err
	}
	defer st.Close()
	for _, f := range files {
		res, err := st.ExecContext(ctx, args(f)...)
		if err != nil {
			return 0, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, err
		}
		changed += n
	}
	return changed, nil
}

// read is the rows of query, each as scan takes it.
func read[T any](ctx context.Context, s *planStore, scan func(*sql.Rows) (T, error), query string, args ...any) ([]T, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// The files of a plan, in the order that scanFile takes a row apart.
const (
	filesWhere   = `SELECT id, root, disk, name, size, mtime, grp, song, outcome, reason, digest, said, tries FROM files WHERE `
	filesOf      = filesWhere + `plan = ? AND `
	filesOfGroup = filesOf + `grp = ? AND (name, id) > (?, ?) ORDER BY name, id LIMIT ?`
	filesOfTwins = filesOf + `twin = 1 AND (name, id) > (?, ?) ORDER BY name, id LIMIT ?`
	filesAlike   = filesOf + `fold = unicode_lower(?) AND grp <> ?`
)

func scanFile(rows *sql.Rows) (f file, err error) {
	err = rows.Scan(&f.id, &f.root, &f.disk, &f.name, &f.size, &f.mtime, &f.group, &f.song, &f.outcome, &f.reason, &f.digest, &f.said, &f.tries)
	f.was = f.outcome
	return f, err
}

// begin writes down a plan that is about to be made, and gives it its id.
func (s *planStore) begin(ctx context.Context, h *planHead) error {
	data, err := json.Marshal(h)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO plans (head) VALUES (?)`, string(data))
	if err != nil {
		return err
	}
	h.id, err = res.LastInsertId()
	return err
}

// finish writes down what became of h, which has begun, with every part of it, and in the
// same transaction what became of the last copy, where beside is not nil.
func (s *planStore) finish(ctx context.Context, h *planHead, beside *copyHead) error {
	data, err := json.Marshal(h)
	if err != nil {
		return err
	}
	return write(ctx, s.sure, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE plans SET head = ? WHERE id = ?`, string(data), h.id); err != nil || beside == nil {
			return err
		}
		return beside.put(ctx, tx)
	})
}

// heads are the plans that are written down, the newest last.
func (s *planStore) heads(ctx context.Context) ([]*planHead, error) {
	return read(ctx, s, func(rows *sql.Rows) (*planHead, error) {
		h, data := &planHead{}, ""
		if err := rows.Scan(&h.id, &data); err != nil {
			return nil, err
		}
		if json.Unmarshal([]byte(data), h) != nil {
			return nil, errors.New("the database holds a plan this release cannot read")
		}
		return h, nil
	}, `SELECT id, head FROM plans ORDER BY id`)
}

// tidy forgets every plan but the last, the one that is ready, the one whose copy is
// shown and the one whose copy the disk has, and some of the files of every one but the
// latter three. more says that there may be others.
func (s *planStore) tidy(ctx context.Context, last, ready, shown, kept int64) (more bool, err error) {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM plans WHERE id NOT IN (?, ?, ?, ?)`, last, ready, shown, kept); err != nil {
		return false, err
	}
	whole := []int64{ready, shown, kept}
	slices.Sort(whole)
	res, err := s.db.ExecContext(ctx, `DELETE FROM files WHERE id IN
		(SELECT id FROM files WHERE plan < ?1 UNION ALL SELECT id FROM files WHERE plan > ?1 AND plan < ?2
			UNION ALL SELECT id FROM files WHERE plan > ?2 AND plan < ?3
			UNION ALL SELECT id FROM files WHERE plan > ?3 LIMIT ?4)`, whole[0], whole[1], whole[2], tidyPart)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// add puts files into plan, each of which is in it once, and answers how many
// that changed: one that is there already stays as it is, unless it was no more
// than expected. A correction file is given its song in either case.
func (s *planStore) add(ctx context.Context, plan int64, files []file) (int64, error) {
	added, err := s.each(ctx, `INSERT INTO files (plan, root, disk, name, fold, size, mtime, grp, song)
		VALUES (?1, ?2, ?3, ?4, unicode_lower(?4), ?5, ?6, ?7, '')
		ON CONFLICT (plan, disk) DO UPDATE SET root = excluded.root, name = excluded.name, fold = excluded.fold,
			size = excluded.size, mtime = excluded.mtime, grp = excluded.grp
		WHERE files.grp = ?8`, files,
		func(f file) []any {
			return []any{plan, f.root, f.disk, f.name, f.size, f.mtime, f.group, groupExpected}
		})
	if err != nil {
		return 0, err
	}
	var corrections []file
	for _, f := range files {
		if f.song != "" {
			corrections = append(corrections, f)
		}
	}
	_, err = s.each(ctx, `UPDATE files SET song = ? WHERE plan = ? AND disk = ?`, corrections,
		func(f file) []any { return []any{f.song, plan, f.disk} })
	return added, err
}

// settle writes down the groups that files have been given.
func (s *planStore) settle(ctx context.Context, files []file) error {
	_, err := s.each(ctx, `UPDATE files SET grp = ? WHERE id = ?`, files, func(f file) []any { return []any{f.group, f.id} })
	return err
}

// drop takes files out of their plan.
func (s *planStore) drop(ctx context.Context, files []file) error {
	_, err := s.each(ctx, `DELETE FROM files WHERE id = ?`, files, func(f file) []any { return []any{f.id} })
	return err
}

// page is the next n files of plan's group, by name, past the one of that name
// and id: "" and 0 for the first.
func (s *planStore) page(ctx context.Context, plan int64, group, name string, id int64, n int) ([]file, error) {
	if group == GroupMayNotFit {
		return read(ctx, s, scanFile, filesOfTwins, plan, name, id, n)
	}
	return read(ctx, s, scanFile, filesOfGroup, plan, group, name, id, n)
}

// after is page past the file id, 0 for the first; ok is false where the group
// has no such file.
func (s *planStore) after(ctx context.Context, plan int64, group string, id int64, n int) (files []file, ok bool, err error) {
	name, ok, err := s.name(ctx, id, `SELECT name FROM files WHERE plan = ?1 AND id = ?2 AND (grp = ?3 OR twin = 1 AND ?3 = ?4)`,
		plan, id, group, GroupMayNotFit)
	if !ok {
		return nil, false, err
	}
	files, err = s.page(ctx, plan, group, name, id, n)
	return files, err == nil, err
}

// name is what query finds for the file id, "" for the id 0, which is before every
// file; ok is false where it finds none.
func (s *planStore) name(ctx context.Context, id int64, query string, args ...any) (name string, ok bool, err error) {
	if id == 0 {
		return "", true, nil
	}
	err = s.db.QueryRowContext(ctx, query, args...).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return name, err == nil, err
}

// alike is what the walk has found for plan under name, whatever its case.
func (s *planStore) alike(ctx context.Context, plan int64, name string) ([]file, error) {
	return read(ctx, s, scanFile, filesAlike, plan, name, groupExpected)
}

// clashesSQL gives ?2 to every file of the plan ?1 whose name another claims
// too, and to every one that would be a file where another needs a folder, with
// what lies in that folder: its name sorts between a slash and '0', the next
// byte. A file claims its name also where it is not taken for its size, or
// because it cannot be opened.
const clashesSQL = `
	WITH claims AS NOT MATERIALIZED
		(SELECT id, name FROM files WHERE plan = ?1 AND grp IN ('', ?3, ?4, ?5))
	UPDATE files SET grp = ?2 WHERE id IN (
		SELECT id FROM claims WHERE name IN (SELECT name FROM claims GROUP BY name HAVING COUNT(*) > 1)
		UNION ALL
		SELECT below.id FROM claims f CROSS JOIN claims below ON below.name > f.name || '/' AND below.name < f.name || '0'
		UNION ALL
		SELECT f.id FROM claims f WHERE EXISTS (SELECT 1 FROM claims below WHERE below.name > f.name || '/' AND below.name < f.name || '0'))`

// clashes puts the files that cannot all have their names in one library into
// GroupTwoHere, over the whole plan, before the library is asked about any.
func (s *planStore) clashes(ctx context.Context, plan int64) error {
	_, err := s.db.ExecContext(ctx, clashesSQL, plan, GroupTwoHere, GroupEmpty, GroupTooLarge, GroupUnreadable)
	return err
}

// twins marks the files of plan to send that differ from another in case alone.
func (s *planStore) twins(ctx context.Context, plan int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE files SET twin = 1 WHERE plan = ?1 AND grp = ?2 AND fold IN
		(SELECT fold FROM files WHERE plan = ?1 AND grp = ?2 GROUP BY fold HAVING COUNT(*) > 1)`, plan, GroupToSend)
	return err
}

// tally is how many files, and how many bytes.
type tally struct {
	Count int64 `json:"count"`
	Bytes int64 `json:"bytes"`
}

func (t tally) and(o tally) tally { return tally{t.Count + o.Count, plus(t.Bytes, o.Bytes)} }

func (t tally) without(o tally) tally {
	return tally{t.Count - o.Count, max(0, t.Bytes-o.Bytes)}
}

// plus stops at the largest number there is, for numbers that are not negative.
func plus(a, b int64) int64 {
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

// billion is what tallies takes a size apart by.
const billion = 1_000_000_000

// tallies adds up the groups of plan, and under GroupMayNotFit the twins.
// SQLite's own sum fails past 64 bits, so the sizes are added in two parts that
// come nowhere near.
func (s *planStore) tallies(ctx context.Context, plan int64) (map[string]tally, error) {
	type part struct {
		group                  string
		twin                   bool
		count, billions, bytes int64
	}
	parts, err := read(ctx, s, func(rows *sql.Rows) (p part, err error) {
		err = rows.Scan(&p.group, &p.twin, &p.count, &p.billions, &p.bytes)
		return p, err
	}, `SELECT grp, twin, COUNT(*), SUM(size / ?2), SUM(size % ?2) FROM files WHERE plan = ?1 GROUP BY grp, twin`, plan, billion)
	out := map[string]tally{}
	for _, p := range parts {
		sum := tally{p.count, math.MaxInt64}
		if p.billions <= math.MaxInt64/billion {
			sum.Bytes = plus(p.billions*billion, p.bytes)
		}
		out[p.group] = out[p.group].and(sum)
		if p.twin {
			out[GroupMayNotFit] = out[GroupMayNotFit].and(sum)
		}
	}
	return out, err
}
