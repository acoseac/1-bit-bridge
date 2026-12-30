package manifest

import "database/sql"

// UnmarkedWrites counts the commits of this Store that changed what the
// console's folder browser reads and that LibraryWatermark does not tell of: a
// row of `folders` added or removed, a song's upstream route added, and
// DeleteTrack's row, which goes one commit after its journal entry. A reader
// that finds both numbers where they were knows that nothing this Store wrote
// in between has changed such an answer.
//
// A new writer of a table that answer reads moves one of the two:
// `indexed_at` or the deletion journal in its own transaction, or this number
// right after its commit, never before it.
func (s *Store) UnmarkedWrites() uint64 { return s.unmarkedWrites.Load() }

// noteUnmarked counts the change res tells of, once the transaction that made
// it has ended with err. An error counts too: it can stand for a change that
// landed.
func (s *Store) noteUnmarked(res sql.Result, err error) {
	if err != nil || rowsChanged(res) {
		s.unmarkedWrites.Add(1)
	}
}
