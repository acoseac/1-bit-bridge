package manifest

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/dsn"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// What a deleted playlist keeps once its content has been erased, 30 days
// after the delete (backlog B749).

// storedPlaylist is one playlist as the database holds it, whatever its state.
type storedPlaylist struct {
	Name, Writer, Deleter string
	Modified, Updated     int64
	Deleted               bool
	PurgedAt              sql.NullInt64
	Digest                string // body_digest in hexadecimal, empty where it is NULL
	Items                 int
}

func storedPlaylistOf(t *testing.T, db *sql.DB, id string) storedPlaylist {
	t.Helper()
	var p storedPlaylist
	if err := db.QueryRow(`
		SELECT name, device_token, deleted_by, last_modified_at, updated_at, deleted,
		       purged_at, hex(COALESCE(body_digest, '')),
		       (SELECT COUNT(*) FROM playlist_items WHERE playlist_id = playlists.id)
		  FROM playlists WHERE id = ?`, id).Scan(&p.Name, &p.Writer, &p.Deleter, &p.Modified,
		&p.Updated, &p.Deleted, &p.PurgedAt, &p.Digest, &p.Items); err != nil {
		t.Fatalf("read playlist %s: %v", id, err)
	}
	return p
}

// playlistsToErase fills a store with a live playlist, one deleted at deleted
// and one deleted a nanosecond later, each written a year before.
func playlistsToErase(t *testing.T, s *Store, deleted time.Time) {
	t.Helper()
	ctx := context.Background()
	for _, id := range []string{"live", "gone", "later"} {
		p, items := samplePlaylist(id, "Name of "+id, 100)
		s.now = func() time.Time { return deleted.AddDate(-1, 0, 0) }
		if err := s.UpsertPlaylist(ctx, "dev-writer", p, items); err != nil {
			t.Fatal(err)
		}
	}
	for id, at := range map[string]time.Time{"gone": deleted, "later": deleted.Add(1)} {
		s.now = func() time.Time { return at }
		if ok, err := s.TombstonePlaylist(ctx, id, "dev-deleter"); err != nil || !ok {
			t.Fatalf("delete %s: ok=%v err=%v", id, ok, err)
		}
	}
}

// erasedPlaylist is what one of those playlists is left with once erased.
func erasedPlaylist(before storedPlaylist, id string, at time.Time) storedPlaylist {
	_, items := samplePlaylist(id, "", 0)
	return storedPlaylist{
		Modified: before.Modified, Updated: before.Updated, Deleted: true,
		PurgedAt: sql.NullInt64{Int64: at.UnixNano(), Valid: true},
		Digest:   fmt.Sprintf("%X", playlistBodyDigest(playlistDigestV1, "Name of "+id, items)),
	}
}

// TestADeletedPlaylistIsErasedAtTheWindowAndNotBefore: to the nanosecond, and
// whatever cutoff a caller passes. A live playlist, however old, is never
// touched, the ids a client is sent stay as they were, and nothing is published.
// A snapshot taken before the erase holds the content again, and its own next
// pass erases that too.
func TestADeletedPlaylistIsErasedAtTheWindowAndNotBefore(t *testing.T) {
	s, path, notes := openNotifyingStore(t)
	ctx := context.Background()
	deleted := time.Unix(1_700_000_000, 5)
	end := deleted.Add(DeletedPlaylistRetention)
	playlistsToErase(t, s, deleted)
	want := map[string]storedPlaylist{}
	for _, id := range []string{"live", "gone", "later"} {
		want[id] = storedPlaylistOf(t, s.db, id)
	}
	ids, err := s.ListPlaylistTombstoneIDs(ctx)
	if err != nil || len(ids) != 2 {
		t.Fatalf("deleted ids = %v (err %v), want two", ids, err)
	}
	snapshot := filepath.Join(filepath.Dir(path), "snapshot.db")
	if _, err := s.db.Exec(`VACUUM INTO ?`, snapshot); err != nil {
		t.Fatal(err)
	}
	notes.pl = nil

	for _, leg := range []struct {
		name        string
		now, cutoff time.Time
		erased      int64
	}{
		{"two days on, with yesterday for a cutoff", deleted.Add(48 * time.Hour), deleted.Add(24 * time.Hour), 0},
		{"a nanosecond before the window ends", end.Add(-1), end.Add(-2), 0},
		{"with no cutoff", end, time.Unix(0, 0), 0},
		{"with a cutoff before the window's own", end, deleted.Add(-1), 0},
		{"at the window's end", end, deleted, 1},
		{"again", end, deleted, 0},
	} {
		s.now = func() time.Time { return leg.now }
		if n, err := s.EraseDeletedPlaylists(ctx, leg.cutoff.UnixNano()); err != nil || n != leg.erased {
			t.Fatalf("%s: erased %d (err %v), want %d", leg.name, n, err, leg.erased)
		}
		if leg.erased > 0 {
			want["gone"] = erasedPlaylist(want["gone"], "gone", leg.now)
		}
		for id := range want {
			if got := storedPlaylistOf(t, s.db, id); got != want[id] {
				t.Fatalf("%s: %s = %+v, want %+v", leg.name, id, got, want[id])
			}
		}
	}
	if after, err := s.ListPlaylistTombstoneIDs(ctx); err != nil || !slices.Equal(after, ids) {
		t.Errorf("deleted ids after the erase = %v (err %v), want %v", after, err, ids)
	}
	if len(notes.pl) != 0 {
		t.Errorf("the erase published %d playlist changes", len(notes.pl))
	}

	restored, err := OpenStore(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = restored.Close() })
	restored.now = func() time.Time { return end }
	if n, err := restored.EraseDeletedPlaylists(ctx, deleted.UnixNano()); err != nil || n != 1 {
		t.Fatalf("a snapshot's erase = %d (err %v), want 1", n, err)
	}
	if got := storedPlaylistOf(t, restored.db, "gone"); got != want["gone"] {
		t.Errorf("a snapshot's playlist = %+v, want %+v", got, want["gone"])
	}
}

// TestTheEraseOfOnePlaylistRefusesOneThatIsNotDue calls the write for one
// playlist as a caller that looked at nothing would, and commits whatever it
// left behind.
func TestTheEraseOfOnePlaylistRefusesOneThatIsNotDue(t *testing.T) {
	s := newDeviceTestStore(t)
	ctx := context.Background()
	yesterday := time.Unix(1_700_000_000, 0)
	now := yesterday.Add(24 * time.Hour)
	playlistsToErase(t, s, yesterday)
	erase := func(id string, cutoff time.Time) error {
		conn, err := s.db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		tx, _, err := beginImmediatePinned(ctx, conn, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		erased := eraseDeletedPlaylist(ctx, conn, id, cutoff.UnixNano(), now.UnixNano())
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		return erased
	}
	refused := func(what, id string, cutoff time.Time) {
		t.Helper()
		before := storedPlaylistOf(t, s.db, id)
		if err := erase(id, cutoff); err == nil {
			t.Errorf("%s: the erase did not refuse it", what)
		}
		if got := storedPlaylistOf(t, s.db, id); got != before {
			t.Errorf("%s: left as %+v, want %+v", what, got, before)
		}
	}
	due := now.Add(-DeletedPlaylistRetention)
	refused("a live playlist written a year ago", "live", due)
	refused("a playlist deleted yesterday", "gone", due)
	refused("one deleted a nanosecond after the cutoff", "later", yesterday)
	if err := erase("gone", yesterday); err != nil {
		t.Fatalf("a playlist deleted at the cutoff: %v", err)
	}
	refused("one erased already", "gone", yesterday)
}

// TestTheEraseGivesItsConnectionBackAsItWas: on every way out the one
// connection of the pool has its own secure_delete again, here 2 (fast), or is
// gone and a new one, with SQLite's 0, is in its place.
func TestTheEraseGivesItsConnectionBackAsItWas(t *testing.T) {
	failed := errors.New("injected")
	for _, leg := range []struct {
		name    string
		arrange func(s *Store, cancel func())
		erased  int64
		fails   error
		kept    bool
		warned  bool
	}{
		{"an erase that lands", func(*Store, func()) {}, 1, nil, true, false},
		{"a cancellation before its commit", func(s *Store, cancel func()) {
			s.immediateOnEnd = func(stmt string) error {
				if stmt == "COMMIT" {
					cancel()
				}
				return nil
			}
		}, 0, context.Canceled, true, false},
		{"a commit and a rollback that fail", func(s *Store, _ func()) {
			s.immediateOnEnd = func(string) error { return failed }
		}, 0, failed, false, false},
		{"a setting that cannot be put back", func(s *Store, _ func()) {
			s.secureDeleteRestore = func() error { return failed }
		}, 1, nil, false, true},
	} {
		t.Run(leg.name, func(t *testing.T) {
			s := newDeviceTestStore(t)
			deleted := time.Unix(1_700_000_000, 0)
			playlistsToErase(t, s, deleted)
			s.now = func() time.Time { return deleted.Add(DeletedPlaylistRetention) }
			want := storedPlaylistOf(t, s.db, "gone")
			if leg.erased > 0 {
				want = erasedPlaylist(want, "gone", s.now())
			}
			markSinglePoolConn(t, context.Background(), s)
			if _, err := s.db.Exec(`PRAGMA secure_delete = FAST`); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			leg.arrange(s, cancel)
			var log bytes.Buffer
			loggingtest.SetDefault(t, slog.New(slog.NewTextHandler(&log, nil)))

			if n, err := s.EraseDeletedPlaylists(ctx, deleted.UnixNano()); n != leg.erased || !errors.Is(err, leg.fails) {
				t.Errorf("erased %d (err %v), want %d (%v)", n, err, leg.erased, leg.fails)
			}
			if got := strings.Contains(log.String(), "did not take its secure_delete setting back"); got != leg.warned {
				t.Errorf("the log says the setting was not put back: %v, want %v\n%s", got, leg.warned, log.String())
			}
			setting := 2
			if !leg.kept {
				setting = 0
				requireMarkedConnDiscarded(t, context.Background(), s, leg.name)
			}
			var got int
			if err := s.db.QueryRow(`PRAGMA secure_delete`).Scan(&got); err != nil || got != setting {
				t.Errorf("the pool's connection has secure_delete %d (err %v), want %d", got, err, setting)
			}
			if got := storedPlaylistOf(t, s.db, "gone"); got != want {
				t.Errorf("the playlist is %+v, want %+v", got, want)
			}
		})
	}
}

// TestTheEraseZeroesTheTracksItDeletes reads the database file itself, closed
// so that nothing is left in the WAL: the row is gone either way, and only
// secure_delete takes its bytes.
func TestTheEraseZeroesTheTracksItDeletes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bridge.db")
	deleted := time.Unix(1_700_000_000, 0)
	holds := func(step func(*Store)) bool {
		t.Helper()
		s, err := OpenStore(path)
		if err != nil {
			t.Fatal(err)
		}
		step(s)
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return bytes.Contains(raw, []byte("Secret/Track.flac"))
	}
	ctx := context.Background()
	if !holds(func(s *Store) {
		s.now = func() time.Time { return deleted }
		if err := s.UpsertPlaylist(ctx, "dev", PlaylistRow{ID: "gone", Name: "Name", LastModifiedAt: 1},
			[]PlaylistItemRow{{Path: "Secret/Track.flac"}}); err != nil {
			t.Fatal(err)
		}
		if ok, err := s.TombstonePlaylist(ctx, "gone", "dev"); err != nil || !ok {
			t.Fatalf("delete: ok=%v err=%v", ok, err)
		}
	}) {
		t.Fatal("the file does not hold the track's path before the erase")
	}
	if holds(func(s *Store) {
		s.now = func() time.Time { return deleted.Add(DeletedPlaylistRetention) }
		if n, err := s.EraseDeletedPlaylists(ctx, deleted.UnixNano()); err != nil || n != 1 {
			t.Fatalf("erased %d (err %v), want 1", n, err)
		}
	}) {
		t.Error("the file still holds the track's path after the erase")
	}
}

// TestNoNameOutlivesTheErase reads the closed file too. The name of a playlist
// saved once can stay in two places: in the row the erase empties, and where
// that row was before its delete made it longer, which the erase never sees. (A
// rename or a restore can leave one more, which neither wipes.) Every other
// playlist is deleted: SQLite joins the places of two neighbours and writes the
// next row there, which would hide the second.
func TestNoNameOutlivesTheErase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bridge.db")
	deleted := time.Unix(1_700_000_000, 0)
	ctx := context.Background()
	const count, step = 16, 2
	name := func(i int) string { return fmt.Sprintf("Secret name %d.", i) }
	namesAfter := func(run func(*Store)) (held []string) {
		t.Helper()
		s, err := OpenStore(path)
		if err != nil {
			t.Fatal(err)
		}
		run(s)
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < count; i += step {
			if bytes.Contains(raw, []byte(name(i))) {
				held = append(held, name(i))
			}
		}
		return held
	}
	if held := namesAfter(func(s *Store) {
		s.now = func() time.Time { return deleted }
		for i := range count {
			if err := s.UpsertPlaylist(ctx, "dev", PlaylistRow{ID: fmt.Sprint("p", i), Name: name(i), LastModifiedAt: 1}, nil); err != nil {
				t.Fatal(err)
			}
		}
		for i := 0; i < count; i += step {
			if ok, err := s.TombstonePlaylist(ctx, fmt.Sprint("p", i), "dev"); err != nil || !ok {
				t.Fatalf("delete %d: ok=%v err=%v", i, ok, err)
			}
		}
	}); len(held) != count/step {
		t.Fatalf("before the erase the file holds %q, want all %d names", held, count/step)
	}
	if held := namesAfter(func(s *Store) {
		s.now = func() time.Time { return deleted.Add(DeletedPlaylistRetention) }
		if n, err := s.EraseDeletedPlaylists(ctx, deleted.UnixNano()); err != nil || n != count/step {
			t.Fatalf("erased %d (err %v), want %d", n, err, count/step)
		}
	}); len(held) != 0 {
		t.Errorf("the file still holds %q after the erase", held)
	}
}

// TestAPutJudgesAnErasedPlaylistAsTheDeletedOneItWas sends every kind of PUT to
// two playlists deleted with one body, one of them erased since, and both answer
// alike. So an identical body revives neither, whatever its stamp and its base.
// Another body goes by those two, and a playlist it revives keeps no mark of the
// erase.
func TestAPutJudgesAnErasedPlaylistAsTheDeletedOneItWas(t *testing.T) {
	s := newDeviceTestStore(t)
	ctx := context.Background()
	deleted := time.Unix(1_700_000_000, 0)
	at := func(when time.Time) { s.now = func() time.Time { return when } }
	_, items := samplePlaylist("", "", 0)
	edited := slices.Clone(items)
	edited[1].Title = "Another"
	const identical = "the deleted body"
	type put struct {
		body, name  string
		items       []PlaylistItemRow
		stamp, base int64 // no base where it is 0
	}
	var puts []put
	for _, stamp := range []int64{99, 100, 101} {
		for _, base := range []int64{0, 99, 100} {
			puts = append(puts, put{identical, "Mix", items, stamp, base},
				put{"another name", "Other", items, stamp, base},
				put{"another title", "Mix", edited, stamp, base})
		}
	}
	for i := range puts {
		for id, when := range map[string]time.Time{fmt.Sprint("erased-", i): deleted, fmt.Sprint("kept-", i): deleted.Add(1)} {
			at(when)
			if err := s.UpsertPlaylist(ctx, "dev", PlaylistRow{ID: id, Name: "Mix", LastModifiedAt: 100}, items); err != nil {
				t.Fatal(err)
			}
			if ok, err := s.TombstonePlaylist(ctx, id, "dev"); err != nil || !ok {
				t.Fatalf("delete %s: ok=%v err=%v", id, ok, err)
			}
		}
	}
	end := deleted.Add(DeletedPlaylistRetention)
	at(end)
	if n, err := s.EraseDeletedPlaylists(ctx, deleted.UnixNano()); err != nil || n != int64(len(puts)) {
		t.Fatalf("erased %d (err %v), want %d", n, err, len(puts))
	}

	for i, p := range puts {
		what := fmt.Sprintf("%s with stamp %d and base %d", p.body, p.stamp, p.base)
		var base *int64
		if p.base != 0 {
			base = &p.base
		}
		send := func(id string) (PlaylistPutResult, error) {
			return s.PutPlaylist(ctx, "dev-late", PlaylistRow{ID: id, Name: p.name, LastModifiedAt: p.stamp}, p.items, base)
		}
		id := fmt.Sprint("erased-", i)
		want := storedPlaylistOf(t, s.db, id)
		res, err := send(id)
		if kept, keptErr := send(fmt.Sprint("kept-", i)); res != kept || fmt.Sprint(err) != fmt.Sprint(keptErr) {
			t.Errorf("%s: an erased playlist answers %+v (%v), one with its content %+v (%v)", what, res, err, kept, keptErr)
		}
		if res.Unchanged != (p.body == identical) {
			t.Errorf("%s: unchanged = %v", what, res.Unchanged)
		}
		if err == nil && !res.Unchanged {
			want = storedPlaylist{Name: p.name, Writer: "dev-late", Modified: res.LastModifiedAt, Updated: end.UnixNano(), Items: 2}
		}
		if got := storedPlaylistOf(t, s.db, id); got != want {
			t.Errorf("%s: left %+v, want %+v", what, got, want)
		}
		var mismatch *PlaylistBaseMismatch
		if errors.As(err, &mismatch) && (len(mismatch.Items) != 0 ||
			mismatch.Row != PlaylistRow{ID: id, LastModifiedAt: 100, UpdatedAt: deleted.UnixNano(), Deleted: true}) {
			t.Errorf("%s: the mismatch carries %+v and %d items, want the bare marker", what, mismatch.Row, len(mismatch.Items))
		}
	}
}

// TestAPlaylistAnOlderVersionBroughtBackIsNotAnErasedOne: a version from before
// v65 can open this database, and its PUT revives an erased playlist without
// clearing the two columns it does not know. Deleted again, the playlist has
// content like any other, for all that purged_at says: it is listed, restored,
// compared with a PUT and erased by that content.
func TestAPlaylistAnOlderVersionBroughtBackIsNotAnErasedOne(t *testing.T) {
	s := newDeviceTestStore(t)
	ctx := context.Background()
	deleted := time.Unix(1_700_000_000, 0)
	playlistsToErase(t, s, deleted)
	later := deleted.Add(1)
	s.now = func() time.Time { return later.Add(DeletedPlaylistRetention) }
	if n, err := s.EraseDeletedPlaylists(ctx, later.UnixNano()); err != nil || n != 2 {
		t.Fatalf("erased %d (err %v), want 2", n, err)
	}
	marker := storedPlaylistOf(t, s.db, "gone")
	if _, err := s.db.Exec(`
		UPDATE playlists SET device_token = 'dev-old', name = 'Back', last_modified_at = 200, deleted = 0, deleted_by = ''
		 WHERE deleted = 1;
		INSERT INTO playlist_items (playlist_id, position, path) VALUES ('gone', 0, 'c.flac'), ('later', 0, 'c.flac')`); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"gone", "later"} {
		if ok, err := s.TombstonePlaylist(ctx, id, "dev-old"); err != nil || !ok {
			t.Fatalf("delete %s again: ok=%v err=%v", id, ok, err)
		}
	}
	back := storedPlaylistOf(t, s.db, "gone")
	if back.Name != "Back" || back.Items != 1 || back.PurgedAt != marker.PurgedAt || back.Digest != marker.Digest {
		t.Fatalf("the fixture is %+v, want its content beside the old marks of %+v", back, marker)
	}

	// The console lists both, and a restore leaves no mark behind.
	listed := func() int {
		t.Helper()
		rows, err := s.ListDeletedPlaylistsForAdmin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return len(rows)
	}
	if n := listed(); n != 2 {
		t.Errorf("the console lists %d deleted playlists, want both", n)
	}
	if ok, err := s.RestorePlaylist(ctx, "later"); err != nil || !ok {
		t.Errorf("restore: ok=%v err=%v", ok, err)
	}
	live := storedPlaylist{Name: "Back", Writer: "dev-old", Modified: 200, Updated: s.now().UnixNano(), Items: 1}
	if got := storedPlaylistOf(t, s.db, "later"); got != live {
		t.Errorf("restored as %+v, want %+v", got, live)
	}

	// A PUT is judged by that content, and not by the old digest.
	content := []PlaylistItemRow{{Path: "c.flac"}}
	res, err := s.PutPlaylist(ctx, "dev", PlaylistRow{ID: "gone", Name: "Back", LastModifiedAt: 300}, content, nil)
	if err != nil || !res.Unchanged {
		t.Errorf("a PUT of its content = %+v (err %v), want unchanged", res, err)
	}
	erased, items := samplePlaylist("gone", "Name of gone", 300)
	var mismatch *PlaylistBaseMismatch
	if res, err = s.PutPlaylist(ctx, "dev", erased, items, rev(100)); !errors.As(err, &mismatch) || mismatch.Row.Name != "Back" {
		t.Errorf("a PUT of the body erased before = %+v (err %v), want a mismatch with its content", res, err)
	}

	redeleted := s.now()
	s.now = func() time.Time { return redeleted.Add(DeletedPlaylistRetention) }
	if n, err := s.EraseDeletedPlaylists(ctx, redeleted.UnixNano()); err != nil || n != 1 {
		t.Fatalf("the next pass erased %d (err %v), want 1", n, err)
	}
	want := erasedPlaylist(back, "gone", s.now())
	want.Digest = fmt.Sprintf("%X", playlistBodyDigest(playlistDigestV1, "Back", content))

	// Now it is an erased one: not listed, and a restore refuses it.
	if n := listed(); n != 0 {
		t.Errorf("the console lists %d deleted playlists, want none", n)
	}
	if ok, err := s.RestorePlaylist(ctx, "gone"); ok || !errors.Is(err, ErrPlaylistErased) {
		t.Errorf("restore of an erased playlist: ok=%v err=%v, want ErrPlaylistErased", ok, err)
	}
	if got := storedPlaylistOf(t, s.db, "gone"); got != want {
		t.Errorf("erased again as %+v, want %+v", got, want)
	}
}

// TestPlaylistEraseColumnsV65: a v64 database with a live playlist and a
// deleted one opens with both as they were and neither marked erased, also
// where a step cut short had added one of the two columns, and opens again.
func TestPlaylistEraseColumnsV65(t *testing.T) {
	for _, leg := range []struct{ name, added string }{
		{"no column yet", ""},
		{"purged_at alone", `ALTER TABLE playlists ADD COLUMN purged_at INTEGER`},
		{"body_digest alone", `ALTER TABLE playlists ADD COLUMN body_digest BLOB`},
	} {
		t.Run(leg.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "bridge.db")
			if err := WriteDatabaseAtVersionForTest(path, 64); err != nil {
				t.Fatal(err)
			}
			raw, err := sql.Open("sqlite", dsn.File(path, "_pragma=busy_timeout(5000)"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = raw.Close() })
			if _, err := raw.Exec(`
				INSERT INTO playlists (id, device_token, name, last_modified_at, updated_at, deleted, deleted_by)
				VALUES ('live', 'dev-a', 'Road', 100, 200, 0, ''), ('gone', 'dev-a', 'Dusk', 100, 300, 1, 'dev-b');
				INSERT INTO playlist_items (playlist_id, position, path)
				VALUES ('live', 0, 'a.flac'), ('gone', 0, 'a.flac'), ('gone', 1, 'b.flac')`); err != nil {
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
			for open := 1; open <= 2; open++ {
				s, err := OpenStore(path)
				if err != nil {
					t.Fatalf("open %d: %v", open, err)
				}
				var version int
				if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != LadderTop() {
					t.Errorf("open %d: user_version = %d (err %v), want %d", open, version, err, LadderTop())
				}
				for id, want := range map[string]storedPlaylist{
					"live": {Name: "Road", Writer: "dev-a", Modified: 100, Updated: 200, Items: 1},
					"gone": {Name: "Dusk", Writer: "dev-a", Deleter: "dev-b", Modified: 100, Updated: 300, Deleted: true, Items: 2},
				} {
					if got := storedPlaylistOf(t, s.db, id); got != want {
						t.Errorf("open %d: %s = %+v, want %+v", open, id, got, want)
					}
				}
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// TestTheDigestAnswersAsPlaylistBodyEqual asks every pair of these bodies both
// ways. Each wire field is edited in turn, so one that playlistItemWireEqual
// compares and the digest leaves out fails here.
func TestTheDigestAnswersAsPlaylistBodyEqual(t *testing.T) {
	type body struct {
		name  string
		items []PlaylistItemRow
	}
	item := PlaylistItemRow{Position: 1, Path: "ab", OriginFingerprint: "cd", OriginPath: "ef", Title: "gh", Artist: "ij"}
	last := PlaylistItemRow{Position: 2, Path: "kl"}
	bodies := []body{
		{"Mix", nil},
		{"Mi", nil},
		{"mix", nil},
		{"Mix", []PlaylistItemRow{{Position: 1}}},
		{"Mix", []PlaylistItemRow{{Position: 257}}},
		{"Mix", []PlaylistItemRow{{Position: 1<<24 + 1}}},
		{"Mix", []PlaylistItemRow{item}},
		{"Mix", []PlaylistItemRow{item, last}},
		{"Mix", []PlaylistItemRow{last, item}}, // the same body, listed out of order
		// Text moved over the boundary of the name, of a field and of an item.
		{"Mixab", []PlaylistItemRow{{Position: 1, OriginFingerprint: "cd", OriginPath: "ef", Title: "gh", Artist: "ij"}}},
		{"Mix", []PlaylistItemRow{{Position: 1, Path: "abc", OriginFingerprint: "d", OriginPath: "ef", Title: "gh", Artist: "ij"}}},
		{"Mix", []PlaylistItemRow{{Position: 1, Path: "ab", OriginFingerprint: "cde", OriginPath: "f", Title: "gh", Artist: "ij"}}},
		{"Mix", []PlaylistItemRow{{Position: 1, Path: "ab", OriginFingerprint: "cd", OriginPath: "efg", Title: "h", Artist: "ij"}}},
		{"Mix", []PlaylistItemRow{{Position: 1, Path: "ab", OriginFingerprint: "cd", OriginPath: "ef", Title: "ghij"}}},
		{"Mix", []PlaylistItemRow{{Position: 1, Artist: "ab"}, {Position: 2}}},
		{"Mix", []PlaylistItemRow{{Position: 1}, {Position: 2, Path: "ab"}}},
	}
	for _, field := range playlistItemWireFields {
		edited := item
		if f := reflect.ValueOf(&edited).Elem().FieldByName(field); f.CanInt() {
			f.SetInt(f.Int() + 1)
		} else {
			f.SetString(f.String() + "x")
		}
		bodies = append(bodies, body{"Mix", []PlaylistItemRow{edited}})
	}
	for i, a := range bodies {
		digest := playlistBodyDigest(playlistDigestV1, a.name, a.items)
		for j, b := range bodies {
			want := playlistBodyEqual(a.name, a.items, b.name, b.items)
			if got := playlistMatchesDigest(digest, b.name, b.items); got != want {
				t.Errorf("bodies %d and %d: the digest says %v, playlistBodyEqual %v", i, j, got, want)
			}
		}
	}
}

// TestTheDigestsFormatIsPinned: a digest outlives the text it was made of, so
// version 1 must hash as it always has. The expected value was computed apart
// from this code, from the format's description.
func TestTheDigestsFormatIsPinned(t *testing.T) {
	const name = "Café"
	items := []PlaylistItemRow{
		{Position: 0, Path: "Dir/One.flac"},
		{Position: 1, OriginFingerprint: "share", OriginPath: "Dir/Two.flac", Title: "Two", Artist: "Artist"},
	}
	digest := playlistBodyDigest(playlistDigestV1, name, items)
	if got, want := hex.EncodeToString(digest), "018e84e90794d1f284afdb6aed609feef13a7db0ce69f90eb2f26e650600f00db7"; got != want {
		t.Fatalf("the version 1 digest is %s, want %s", got, want)
	}
	for what, stored := range map[string][]byte{
		"a digest in an unknown format": append([]byte{playlistDigestV1 + 1}, digest[1:]...),
		"a digest cut short":            digest[:32],
		"a version byte alone":          digest[:1],
		"no digest":                     nil,
	} {
		if playlistMatchesDigest(stored, name, items) {
			t.Errorf("%s matches a body", what)
		}
	}
}
