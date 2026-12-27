package manifest

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var (
	reproT0 = time.Date(2015, 1, 1, 0, 0, 0, 0, time.UTC)
	reproT1 = time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	reproT2 = time.Date(2021, 6, 7, 8, 9, 10, 0, time.UTC)
	reproT3 = time.Date(2022, 6, 7, 8, 9, 10, 0, time.UTC)
)

func clockAt(s *Store, at time.Time) { s.now = func() time.Time { return at } }

func listedName(t *testing.T, dir, want string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() == want {
			return e.Name()
		}
	}
	return ""
}

func firstIndexedTime(t *testing.T, s *Store, path string) time.Time {
	t.Helper()
	got, err := s.GetTrack(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.FirstIndexedAt == nil {
		t.Fatalf("%s has no first-indexed date", path)
	}
	return got.FirstIndexedAt.UTC()
}

// scanSeededAlbum indexes Artist/Album/song.flac at the given clock and
// returns the root the scan walked.
func scanSeededAlbum(t *testing.T, at time.Time) (string, *Store, *Scanner) {
	t.Helper()
	root := t.TempDir()
	seedTrackDirs(t, filepath.Join(root, "Artist", "Album"))
	store, sc := newScanFixture(t, root)
	clockAt(store, at)
	scanOnce(t, sc, "first")
	return root, store, sc
}

// recordAndWipe saves the dates for a root flip and wipes the filesystem
// rows in the one transaction a production flip uses.
func recordAndWipe(t *testing.T, store *Store, fromMultiRoot bool, base string) {
	t.Helper()
	if _, err := store.RecordFirstIndexedCarryAndWipe(context.Background(), fromMultiRoot, base); err != nil {
		t.Fatal(err)
	}
}

func renameAlbumCase(t *testing.T, root string) {
	t.Helper()
	if err := os.Rename(filepath.Join(root, "Artist", "Album"), filepath.Join(root, "Artist", "album")); err != nil {
		t.Fatal(err)
	}
	if listedName(t, filepath.Join(root, "Artist"), "album") != "album" {
		t.Skip("this volume did not store the renamed case")
	}
}

func carryCount(t *testing.T, store *Store) int {
	t.Helper()
	var n int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM first_indexed_carry`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// savedKeys is the key of every date that still waits for its track, sorted.
func savedKeys(t *testing.T, store *Store) []string {
	t.Helper()
	rows, err := store.db.Query(`SELECT path_key FROM first_indexed_carry ORDER BY path_key`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return keys
}

// requireSaved asserts which dates still wait, by their keys. The test goes
// on after a miss, so a date that went too early also shows in the date its
// track gets.
func requireSaved(t *testing.T, store *Store, when string, want ...string) {
	t.Helper()
	slices.Sort(want)
	if got := savedKeys(t, store); !slices.Equal(got, want) {
		t.Errorf("%s: the saved dates are those of %q, want %q", when, got, want)
	}
}

// refuseWrites makes every write spec names fail, as abortOn does, until the
// step it returns takes that back. spec is the trigger's timing and event.
func refuseWrites(t *testing.T, store *Store, spec string) (lift func()) {
	t.Helper()
	const name = "test_refuse_writes"
	if _, err := store.db.Exec(`CREATE TRIGGER ` + name + ` ` + spec + ` BEGIN SELECT RAISE(ABORT, 'injected failure'); END`); err != nil {
		t.Fatalf("create trigger %q: %v", spec, err)
	}
	return func() {
		t.Helper()
		if _, err := store.db.Exec(`DROP TRIGGER ` + name); err != nil {
			t.Fatal(err)
		}
	}
}

// emptyFolder moves what dir holds aside, which leaves what the mount point
// of an unmounted volume looks like, until the step it returns.
func emptyFolder(t *testing.T, dir string) (back func()) {
	t.Helper()
	aside := t.TempDir()
	moveEntries(t, dir, aside)
	return func() {
		t.Helper()
		moveEntries(t, aside, dir)
	}
}

func moveEntries(t *testing.T, from, to string) {
	t.Helper()
	entries, err := os.ReadDir(from)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if err := os.Rename(filepath.Join(from, e.Name()), filepath.Join(to, e.Name())); err != nil {
			t.Fatal(err)
		}
	}
}

// removeFolder takes dir itself away until the step it returns.
func removeFolder(t *testing.T, dir string) (back func()) {
	t.Helper()
	away := dir + "-away"
	if err := os.Rename(dir, away); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := os.Rename(away, dir); err != nil {
			t.Fatal(err)
		}
	}
}

// seededSong is the track scanSeededAlbum indexes, by its path in the root.
const seededSong = "Artist/Album/song.flac"

// folderChange is a library whose set of folders changes so that every
// stored path takes the other form: one folder gains a second, or two go
// back to one. root is in the library before and after; other is the folder
// the change adds or removes.
type folderChange struct {
	root, other string
	store       *Store
	sc          *Scanner
	toTwo       bool
}

// inBothDirections runs body for a library going from one folder to two and
// for one going back.
func inBothDirections(t *testing.T, body func(t *testing.T, toTwo bool)) {
	t.Helper()
	t.Run("one folder to two", func(t *testing.T) { body(t, true) })
	t.Run("two folders to one", func(t *testing.T) { body(t, false) })
}

// stageFolderChange indexes the seeded album, and a track in each further
// folder of root named, at reproT1 and in the form the library has before
// the change.
func stageFolderChange(t *testing.T, toTwo bool, folders ...string) *folderChange {
	t.Helper()
	root, store, sc := scanSeededAlbum(t, reproT1)
	c := &folderChange{root: root, other: t.TempDir(), store: store, sc: sc, toTwo: toTwo}
	seedTrackDirs(t, filepath.Join(c.other, "Elsewhere"))
	for _, dir := range folders {
		seedTrackDirs(t, c.abs(dir))
	}
	if !toTwo {
		recordAndWipe(t, store, false, filepath.Base(root))
		sc.SetRoots([]string{root, c.other})
	}
	scanOnce(t, sc, "before the change")
	requireSaved(t, store, "before the change")
	return c
}

// change saves the dates and wipes the rows, then gives the scanner the new
// set of folders, as the console does.
func (c *folderChange) change(t *testing.T) {
	t.Helper()
	recordAndWipe(t, c.store, !c.toTwo, filepath.Base(c.root))
	c.setRoots()
}

// setRoots gives the scanner the set of folders the library has after the
// change.
func (c *folderChange) setRoots() {
	if c.toTwo {
		c.sc.SetRoots([]string{c.root, c.other})
	} else {
		c.sc.SetRoots([]string{c.root})
	}
}

// abs is where rel, a path in root, is on disk.
func (c *folderChange) abs(rel string) string {
	return filepath.Join(c.root, filepath.FromSlash(rel))
}

// key is the key the date of rel, a path in root, is saved under.
func (c *folderChange) key(rel string) string { return filepath.Base(c.root) + "/" + rel }

// path is what rel, a path in root, is stored as after the change.
func (c *folderChange) path(rel string) string {
	if c.toTwo {
		return c.key(rel)
	}
	return rel
}

func (c *folderChange) scanAt(t *testing.T, at time.Time, label string) {
	t.Helper()
	clockAt(c.store, at)
	scanOnce(t, c.sc, label)
}

// requireOriginalDates asserts that each file of root has the date it had
// before the change.
func (c *folderChange) requireOriginalDates(t *testing.T, when string, rels ...string) {
	t.Helper()
	for _, rel := range rels {
		if got := firstIndexedTime(t, c.store, c.path(rel)); !got.Equal(reproT1) {
			t.Errorf("%s: %s is dated %s, want %s", when, rel, got, reproT1)
		}
	}
}

// requireBack scans once everything can be read again, and asserts that each
// file of root has its original date and that no date waits any longer.
func (c *folderChange) requireBack(t *testing.T, rels ...string) {
	t.Helper()
	const when = "once it can be read again"
	c.scanAt(t, reproT3, when)
	c.requireOriginalDates(t, when, rels...)
	requireSaved(t, c.store, when)
}

func explainPlan(t *testing.T, s *Store, query string, args ...any) string {
	t.Helper()
	rows, err := s.db.QueryContext(context.Background(), "EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id, parent, notUsed int
		var detail string
		if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
			t.Fatal(err)
		}
		out = append(out, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(out, " | ")
}
