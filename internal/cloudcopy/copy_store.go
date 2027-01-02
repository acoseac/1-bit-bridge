package cloudcopy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

// What the database has of the copy, beside the plan whose files it sends.

const (
	inOrder = ` ORDER BY name, id LIMIT ?`
	isSong  = ` AND name IN (SELECT value FROM json_each(?))`
	ofSong  = ` AND song <> '' AND song IN (SELECT value FROM json_each(?))`

	filesOfOutcome = filesOf + `outcome <> '' AND outcome = ? AND (name, id) > (?, ?)` + inOrder
	filesByID      = filesWhere + `+plan = ? AND id IN (SELECT value FROM json_each(?))` // the plus: by the ids, and no index of the plan
)

// turns find the files that a copy still has to see to: those that nothing became
// of yet, and once there are none, those that get another try. first is the next of
// them by name, and the other two are what belongs to these: the song of a
// correction file, and the correction file of a song.
var turns = []struct{ first, songs, corrections string }{
	{filesOf + toCopy + inOrder, filesOf + toCopy + isSong, filesOf + toCopy + ofSong},
	{filesOf + toTry + inOrder, filesOf + toTry + isSong, filesOf + toTry + ofSong},
}

// next is the next n files of plan that the copy has to see to, by name, and after
// them whatever else belongs to one of them; none once there is nothing left.
func (s *planStore) next(ctx context.Context, plan int64, n int) ([]file, error) {
	for _, turn := range turns {
		files, err := read(ctx, s, scanFile, turn.first, plan, n)
		if err != nil {
			return nil, err
		}
		if len(files) == 0 {
			continue
		}
		songs, had := make([]string, len(files)), map[int64]bool{}
		for i, f := range files {
			songs[i], had[f.id] = f.unit(), true
		}
		names, err := json.Marshal(songs)
		if err != nil {
			return nil, err
		}
		for _, query := range []string{turn.songs, turn.corrections} {
			more, err := read(ctx, s, scanFile, query, plan, string(names))
			if err != nil {
				return nil, err
			}
			for _, f := range more {
				if !had[f.id] {
					files = append(files, f)
				}
			}
		}
		return files, nil
	}
	return nil, nil
}

// these are the files of plan with these ids, in their order.
func (s *planStore) these(ctx context.Context, plan int64, ids []int64) ([]file, error) {
	list, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	files, err := read(ctx, s, scanFile, filesByID, plan, string(list))
	if err == nil && len(files) != len(ids) {
		err = errors.New("the database has lost files of the batch under way")
	}
	slices.SortFunc(files, func(a, b file) int { return slices.Index(ids, a.id) - slices.Index(ids, b.id) })
	return files, err
}

// became is the next n files of plan with this outcome, by name, past the one of
// that name and id: "" and 0 for the first.
func (s *planStore) became(ctx context.Context, plan int64, outcome Outcome, name string, id int64, n int) ([]file, error) {
	return read(ctx, s, scanFile, filesOfOutcome, plan, outcome, name, id, n)
}

// becameAfter is became past the file id, 0 for the first, whatever that file has
// become since; ok is false where the plan has no such file.
func (s *planStore) becameAfter(ctx context.Context, plan int64, outcome Outcome, id int64, n int) (files []file, ok bool, err error) {
	name, ok, err := s.name(ctx, id, `SELECT name FROM files WHERE plan = ? AND id = ?`, plan, id)
	if !ok {
		return nil, false, err
	}
	files, err = s.became(ctx, plan, outcome, name, id, n)
	return files, err == nil, err
}

// keep writes down where the copy is and what became of files, in one transaction
// that is on the disk when it returns.
func (s *planStore) keep(ctx context.Context, h *copyHead, files []file) error {
	return write(ctx, s.sure, func(tx *sql.Tx) error {
		if _, err := eachIn(ctx, tx, `UPDATE files SET outcome = ?, reason = ?, digest = ?, said = ?, tries = ? WHERE id = ?`, files,
			func(f file) []any { return []any{f.outcome, f.reason, f.digest, f.said, f.tries, f.id} }); err != nil {
			return err
		}
		return h.put(ctx, tx)
	})
}

// put writes h down in the place of the copy before it, in a transaction of the caller's.
// A wait is a run's own, and the next start finds the copy under way; and one that is being
// paused is, once that is here.
func (h *copyHead) put(ctx context.Context, tx *sql.Tx) error {
	switch h.State {
	case CopyWaiting:
		h = h.as(CopyRunning, nil)
	case CopyPausing:
		h = h.in(CopyPaused)
	}
	head, err := json.Marshal(h)
	if err != nil {
		return err
	}
	batch, err := json.Marshal(h.batch)
	if err != nil {
		return err
	}
	var record []byte
	if h.record != nil {
		if record, err = json.Marshal(h.record); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT OR REPLACE INTO copy (id, plan, head, batch, record) VALUES (1, ?, ?, ?, ?)`,
		h.plan.id, string(head), string(batch), string(record))
	return err
}

// kept is the last copy, nil for none; plans has its plan.
func (s *planStore) kept(ctx context.Context, plans []*planHead) (*copyHead, error) {
	found, err := read(ctx, s, func(rows *sql.Rows) (*copyHead, error) {
		var (
			h                   = &copyHead{}
			plan                int64
			head, batch, record string
		)
		if err := rows.Scan(&plan, &head, &batch, &record); err != nil {
			return nil, err
		}
		i := slices.IndexFunc(plans, func(p *planHead) bool { return p.id == plan })
		if i < 0 || json.Unmarshal([]byte(head), h) != nil || json.Unmarshal([]byte(batch), &h.batch) != nil ||
			record != "" && json.Unmarshal([]byte(record), &h.record) != nil {
			return nil, errors.New("the database holds a copy this release cannot read")
		}
		h.plan = plans[i]
		return h, nil
	}, `SELECT plan, head, batch, record FROM copy`)
	if err != nil || len(found) == 0 {
		return nil, err
	}
	return found[0], nil
}
