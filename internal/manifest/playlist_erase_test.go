package manifest

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/dsn"
)

// What a deleted playlist keeps once its content has been erased, 30 days
// after the delete (backlog B749).

// storedPlaylist is one playlist as the database holds it, whatever its state.
type storedPlaylist struct {
	Name, Writer, Deleter string
	Modified, Updated     int64
	Deleted               bool
	PurgedAt              sql.NullInt64
	Digest                string // body_digest's bytes, none where it is NULL
	Items                 int
}

func storedPlaylistOf(t *testing.T, db *sql.DB, id string) storedPlaylist {
	t.Helper()
	var p storedPlaylist
	if err := db.QueryRow(`
		SELECT name, device_token, deleted_by, last_modified_at, updated_at, deleted,
		       purged_at, COALESCE(body_digest, ''),
		       (SELECT COUNT(*) FROM playlist_items WHERE playlist_id = playlists.id)
		  FROM playlists WHERE id = ?`, id).Scan(&p.Name, &p.Writer, &p.Deleter, &p.Modified,
		&p.Updated, &p.Deleted, &p.PurgedAt, &p.Digest, &p.Items); err != nil {
		t.Fatalf("read playlist %s: %v", id, err)
	}
	return p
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
