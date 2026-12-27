package manifest

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/dsn"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// coverFixture changes the covers of one scope, a playlist's unless a test says
// otherwise, beside its store's database, and hears what the store announces. A
// picture is a text, its own hash.
type coverFixture struct {
	*Store
	dir, scope string
	notes      *syncNotes
}

func newCoverFixture(t *testing.T) coverFixture {
	s, path, notes := openNotifyingStore(t)
	return coverFixture{s, filepath.Dir(path), CoverScopePlaylist, notes}
}

func (f coverFixture) path(key string) string { return PlaylistCoverPath(f.dir, f.scope, key, "jpg") }

func (f coverFixture) put(key, picture string) error {
	return f.PutPlaylistCover(context.Background(), f.dir, f.scope, key, []byte(picture), picture)
}

// live makes key a live playlist.
func (f coverFixture) live(key string) error {
	return f.UpsertPlaylist(context.Background(), "dev", PlaylistRow{ID: key, Name: "Favs", LastModifiedAt: 1}, nil)
}

func (f coverFixture) exec(t *testing.T, statements string) {
	t.Helper()
	if _, err := f.db.Exec(statements); err != nil {
		t.Fatal(err)
	}
}

// Under either of these the write of a cover's row answers an error, once the row is
// written or before it is. FAIL, unlike ABORT, keeps what the statement had written by
// then, its entry in failures included.
const (
	coverRowWrittenThenFailed = `CREATE TABLE failures (n);
		CREATE TRIGGER written_then_failed AFTER UPDATE ON playlist_covers
		BEGIN INSERT INTO failures VALUES (1); SELECT RAISE(FAIL, 'failed by the test'); END`
	coverRowRefused = `CREATE TABLE failures (n);
		CREATE TRIGGER refused BEFORE INSERT ON playlist_covers
		BEGIN INSERT INTO failures VALUES (1); SELECT RAISE(FAIL, 'refused by the test'); END`
)

// require requires the picture of a cover's file and the one its row names, ""
// for a file or a row that is not there.
func (f coverFixture) require(t *testing.T, key, wantFile, wantRow string) {
	t.Helper()
	file, err := os.ReadFile(f.path(key))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	row, _, err := f.GetPlaylistCover(context.Background(), f.scope, key)
	if err != nil {
		t.Fatal(err)
	}
	if string(file) != wantFile || row.ImageHash != wantRow {
		t.Errorf("the cover's file holds %q and its row names %q, want %q and %q", file, row.ImageHash, wantFile, wantRow)
	}
}

// TestACoverWriteThatFailsOnceItLandedIsPutBack: a write can answer an error with
// the new file in place, and what was there before is there again.
func TestACoverWriteThatFailsOnceItLandedIsPutBack(t *testing.T) {
	failed := errors.New("failed by the test")
	for name, old := range map[string]string{"over a cover": "old", "where there was none": ""} {
		t.Run(name, func(t *testing.T) {
			f := newCoverFixture(t)
			if old != "" {
				if err := f.put("a", old); err != nil {
					t.Fatal(err)
				}
			}
			f.SetAfterCoverWriteForTest(func() error { return failed })
			if err := f.put("a", "new"); !errors.Is(err, failed) || errors.Is(err, ErrCoverNotRecorded) {
				t.Errorf("put: %v, want the write's own error", err)
			}
			f.require(t, "a", old, old)
		})
	}
}

// TestACoverRecordedByAWriteThatAnswersAnErrorIsKept: the row says whether a
// cover was recorded, not the error of the statement that wrote it.
func TestACoverRecordedByAWriteThatAnswersAnErrorIsKept(t *testing.T) {
	f := newCoverFixture(t)
	if err := f.put("a", "old"); err != nil {
		t.Fatal(err)
	}
	f.exec(t, coverRowWrittenThenFailed)
	if _, err := f.db.Exec(`UPDATE playlist_covers SET image_hash = 'other'`); err == nil {
		t.Fatal("the row's write answered no error, so this shows nothing")
	}
	f.require(t, "a", "old", "other")
	if err := f.SetPlaylistCover(t.Context(), PlaylistCover{Scope: f.scope, Key: "a", ImageHash: "another"}); err != nil {
		t.Errorf("the row's write: %v, want one that landed to be a success", err)
	}
	f.require(t, "a", "old", "another")
	if err := f.put("a", "new"); err != nil {
		t.Errorf("put: %v, want a change that landed to be a success", err)
	}
	f.require(t, "a", "new", "new")
}

// TestACoverRecordedByAWriteThatFailedIsAnnounced: a row's write that answered an
// error announces what one that answered none does, another cover of a live playlist
// and nothing else, and nothing where the row was not written.
func TestACoverRecordedByAWriteThatFailedIsAnnounced(t *testing.T) {
	deleted := func(f coverFixture) error {
		_, err := f.TombstonePlaylist(context.Background(), "a", "dev")
		return err
	}
	for name, c := range map[string]struct {
		scope, picture, fault string
		meanwhile             func(coverFixture) error // between the file and its row
		announced             int
	}{
		"another cover of a live playlist":            {CoverScopePlaylist, "new", coverRowWrittenThenFailed, nil, 1},
		"the same cover of a live playlist":           {CoverScopePlaylist, "old", coverRowWrittenThenFailed, nil, 0},
		"another cover of a smart mix":                {CoverScopeSmartMix, "new", coverRowWrittenThenFailed, nil, 0},
		"another cover of a playlist deleted by then": {CoverScopePlaylist, "new", coverRowWrittenThenFailed, deleted, 0},
		"a cover that was not recorded":               {CoverScopePlaylist, "new", coverRowRefused, nil, 0},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCoverFixture(t)
			f.scope = c.scope // the smart mix's key is the live playlist's id
			if err := errors.Join(f.live("a"), f.put("a", "old")); err != nil {
				t.Fatal(err)
			}
			f.exec(t, c.fault)
			f.SetAfterCoverWriteForTest(func() (err error) {
				if c.meanwhile != nil {
					err = c.meanwhile(f)
				}
				f.notes.pl = nil
				return err
			})
			want, wantErr := c.picture, error(nil)
			if c.fault == coverRowRefused {
				want, wantErr = "old", ErrCoverNotRecorded
			}
			if err := f.put("a", c.picture); !errors.Is(err, wantErr) {
				t.Errorf("put: %v, want %v", err, wantErr)
			}
			f.require(t, "a", want, want)
			var failures int
			if err := f.db.QueryRow(`SELECT count(*) FROM failures`).Scan(&failures); err != nil || failures != 1 {
				t.Errorf("the row's write failed %d times (%v), want once", failures, err)
			}
			if len(f.notes.pl) != c.announced {
				t.Errorf("announced %d times, want %d", len(f.notes.pl), c.announced)
			}
		})
	}
}

// TestACoverWhoseRowCannotBeReadAgainIsNotRecorded: the row's write fails and so
// does the look that would say whether it landed. The answer carries both errors,
// and the cover before is back.
func TestACoverWhoseRowCannotBeReadAgainIsNotRecorded(t *testing.T) {
	f := newCoverFixture(t)
	if err := f.put("a", "old"); err != nil {
		t.Fatal(err)
	}
	// A time that is no number keeps the row from being read whole, not its hash alone.
	f.exec(t, `UPDATE playlist_covers SET updated_at = 'no time'`)
	f.exec(t, coverRowRefused)
	err := f.put("a", "new")
	if !errors.Is(err, ErrCoverNotRecorded) || !strings.Contains(err.Error(), "refused by the test") || !strings.Contains(err.Error(), "updated_at") {
		t.Errorf("put: %v, want the cover not recorded, the write's refusal and what kept its row from being read", err)
	}
	f.exec(t, `UPDATE playlist_covers SET updated_at = 1`)
	f.require(t, "a", "old", "old")
}

// refusedOnce is a connector that gives no connection the first time it is asked for
// one once armed.
type refusedOnce struct {
	countingConnector
	armed, fired atomic.Bool
}

func (c *refusedOnce) Connect(ctx context.Context) (driver.Conn, error) {
	if c.armed.CompareAndSwap(true, false) {
		c.fired.Store(true)
		return nil, errors.New("no connection, by the test")
	}
	return c.countingConnector.Connect(ctx)
}

// TestACoverItsRowAlreadyNamesOutlivesAFailedLook uploads again the picture a row
// names and whose file is gone. The look at the hash before it fails: the upload is a
// success, since the row names its picture, and announces nothing, since what it
// changed was not read.
func TestACoverItsRowAlreadyNamesOutlivesAFailedLook(t *testing.T) {
	f := newCoverFixture(t)
	if err := errors.Join(f.live("a"), f.put("a", "old"), os.Remove(f.path("a"))); err != nil {
		t.Fatal(err)
	}
	// Another store on the same database, whose first statement is that look.
	look := &refusedOnce{countingConnector: countingConnector{
		dsn: dsn.File(filepath.Join(f.dir, "bridge.db"), "_pragma=busy_timeout(5000)"), n: new(atomic.Int32)}}
	f.Store = &Store{db: sql.OpenDB(look), now: time.Now}
	t.Cleanup(func() { _ = f.db.Close() })
	f.SetSyncHooks(f.notes.hooks())
	f.SetAfterCoverWriteForTest(func() error { f.notes.pl = nil; look.armed.Store(true); return nil })
	if err := f.put("a", "old"); err != nil || !look.fired.Load() {
		t.Errorf("put: %v, over a look that failed: %v, want no error and true", err, look.fired.Load())
	}
	f.require(t, "a", "old", "old")
	if len(f.notes.pl) != 0 {
		t.Errorf("announced %d times, want not at all", len(f.notes.pl))
	}
}

// TestACopyWithNoPictureToCopyLeavesTheTargetsCover: a source with no cover is
// nothing to do, one whose file is gone an error, and neither changes the target.
func TestACopyWithNoPictureToCopyLeavesTheTargetsCover(t *testing.T) {
	f := newCoverFixture(t)
	copyCover := func() error {
		return f.CopyPlaylistCover(t.Context(), f.dir, CoverScopePlaylist, "from", CoverScopePlaylist, "to")
	}
	if err := errors.Join(f.put("to", "old"), copyCover()); err != nil {
		t.Errorf("a copy of no cover: %v", err)
	}
	f.require(t, "to", "old", "old")
	if err := errors.Join(f.put("from", "new"), os.Remove(f.path("from"))); err != nil {
		t.Fatal(err)
	}
	if err := copyCover(); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a copy of a cover whose file is gone: %v, want its absence", err)
	}
	f.require(t, "to", "old", "old")
}

// TestACoversFileThatCannotBeChangedIsSaid: a cover that cannot be put back is an
// error in the log, and one whose file stays once it was removed a warning.
func TestACoversFileThatCannotBeChangedIsSaid(t *testing.T) {
	f, log := newCoverFixture(t), loggingtest.Record(t)
	if err := f.put("a", "old"); err != nil {
		t.Fatal(err)
	}
	failed := errors.New("failed by the test")
	f.SetAfterCoverWriteForTest(func() error {
		// A folder that is not empty: no rename replaces it, no removal takes it.
		return errors.Join(failed, os.Remove(f.path("a")), os.MkdirAll(filepath.Join(f.path("a"), "held"), 0o700))
	})
	if err := f.put("a", "new"); !errors.Is(err, failed) {
		t.Errorf("put: %v, want the write's own error", err)
	}
	if err := f.RemovePlaylistCover(t.Context(), f.dir, CoverScopePlaylist, "a"); err != nil {
		t.Errorf("remove: %v, want the file that stays to be no error", err)
	}
	if _, there, err := f.GetPlaylistCover(t.Context(), CoverScopePlaylist, "a"); there || err != nil {
		t.Errorf("the removed cover's row is there: %v, %v", there, err)
	}
	if said := log.Failures(); len(said) != 2 ||
		!strings.HasPrefix(said[0], "ERROR a cover could not be put back after a change that failed: the cover on disk and its record may differ ") ||
		!strings.HasPrefix(said[1], "WARN the file of a cover that was removed is still there ") {
		t.Errorf("logged %q, want the cover that could not be put back and the file that stayed", said)
	}
}
