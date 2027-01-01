package manifest

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// ConsoleDeviceToken is the last writer the console's own saves are recorded
// under, where a phone's save carries its device token. No phone can hold it:
// a device token is hexadecimal. The web player calls it "this console", and
// it is no device that syncs (noteFavoriteDeviceTx).
const ConsoleDeviceToken = "admin-console"

// What a phone's PUT of a playlist may hold: internal/api's bounds. What the
// console writes is held to them too, since the next phone to change that
// playlist sends the whole of it back.
const (
	MaxPlaylistNameLen   = 1024 // bytes
	MaxPlaylistItems     = 50000
	MaxPlaylistBodyBytes = 16 << 20
)

// What AddToPlaylist and CreatePlaylist refuse. Nothing is written then.
var (
	// ErrPlaylistNotThere: no live playlist has that id. A deleted one is not
	// there either, erased or not: an add never brings one back.
	ErrPlaylistNotThere = errors.New("manifest: no such playlist")
	// ErrPlaylistTooLarge: a phone could not send the result back.
	ErrPlaylistTooLarge = errors.New("manifest: the playlist would be larger than a phone can send")
	// ErrPlaylistName: the name is empty without the spaces around it, or
	// longer than MaxPlaylistNameLen.
	ErrPlaylistName = errors.New("manifest: a playlist needs a name, of 1024 bytes at most")
)

// PlaylistNameTaken refuses a new playlist whose name a live one has already,
// and says which. A phone takes a playlist's name for what the playlist is:
// one that receives a second playlist of the same name can delete its own.
type PlaylistNameTaken struct {
	ID, Name string
}

func (e *PlaylistNameTaken) Error() string {
	return "manifest: a playlist has that name already"
}

// PlaylistSong is a song of this bridge to put into a playlist, with the
// title and the artist a device shows where it cannot find the file.
type PlaylistSong struct {
	Path, Title, Artist string
}

// PlaylistAdded is what became of the songs given to a playlist. A song given
// twice counts once.
type PlaylistAdded struct {
	Name    string // the playlist's, as stored
	Added   int
	Already int // songs that were in it before
}

// dottedI is the one letter whose lower case Go and the app write otherwise:
// for U+0130, a capital I with a dot, the app writes an i and the dot of its
// own (U+0307), and Go a plain i, which would make two names one.
var dottedI = strings.NewReplacer(string(rune(0x130)), "i"+string(rune(0x307)))

// SongKey is what a phone knows a song of this bridge by: its path without a
// leading slash, in lower case, an accented letter being one letter however
// it is written (NFC). Two paths of one key are one song, in a playlist and
// among the favorites.
func SongKey(path string) string {
	return NFCCompose(strings.ToLower(dottedI.Replace(strings.TrimPrefix(path, "/"))))
}

// AddToPlaylist puts songs at the end of a playlist, in the order given, and
// leaves out those that are in it. It adds to what is stored, in one
// transaction, and no entry that stands in the playlist is read from the
// caller or written again: not one this library does not know, not one of
// another source, not a song that is in it twice. Its stamp moves as a PUT
// with a base moves it. A call that has nothing to add writes nothing.
func (s *Store) AddToPlaylist(ctx context.Context, deviceToken, id string, songs []PlaylistSong) (PlaylistAdded, error) {
	if deviceToken == "" {
		return PlaylistAdded{}, errors.New("manifest: AddToPlaylist requires a device token")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PlaylistAdded{}, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit; unwind guard otherwise

	var name string
	var stamp int64
	err = tx.QueryRowContext(ctx, `
		SELECT name, last_modified_at FROM playlists WHERE id = ? AND deleted = 0
	`, id).Scan(&name, &stamp)
	if errors.Is(err, sql.ErrNoRows) {
		return PlaylistAdded{}, ErrPlaylistNotThere
	}
	if err != nil {
		return PlaylistAdded{}, err
	}
	stored, err := loadPlaylistItems(ctx, tx, id)
	if err != nil {
		return PlaylistAdded{}, err
	}
	rows, already, err := rowsForSongs(name, stored, songs)
	if err != nil {
		return PlaylistAdded{}, err
	}
	done := PlaylistAdded{Name: name, Added: len(rows), Already: already}
	if len(rows) == 0 {
		return done, nil
	}
	now := s.now().UnixNano()
	if _, err := tx.ExecContext(ctx, `
		UPDATE playlists SET device_token = ?, last_modified_at = ?, updated_at = ?
		 WHERE id = ? AND deleted = 0
	`, deviceToken, max(now, stamp+1), now, id); err != nil {
		return PlaylistAdded{}, err
	}
	if err := insertPlaylistItems(ctx, tx, id, rows); err != nil {
		return PlaylistAdded{}, err
	}
	if err := tx.Commit(); err != nil {
		return PlaylistAdded{}, err
	}
	s.notePlaylists(ctx)
	return done, nil
}

// CreatePlaylist makes a playlist under a new id and puts songs into it. id is
// a UUID in lower case, or phones pass the playlist over. Whether a live
// playlist has the name is asked in the transaction that writes, and where one
// has, nothing is written and the answer is a *PlaylistNameTaken.
func (s *Store) CreatePlaylist(ctx context.Context, deviceToken, id, name string, songs []PlaylistSong) (PlaylistAdded, error) {
	if deviceToken == "" || id == "" {
		return PlaylistAdded{}, errors.New("manifest: CreatePlaylist requires a device token and an id")
	}
	name = strings.TrimSpace(name)
	if name == "" || len(name) > MaxPlaylistNameLen {
		return PlaylistAdded{}, ErrPlaylistName
	}
	rows, _, err := rowsForSongs(name, nil, songs)
	if err != nil {
		return PlaylistAdded{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PlaylistAdded{}, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit; unwind guard otherwise

	if err := playlistMayBeMade(ctx, tx, id, name); err != nil {
		return PlaylistAdded{}, err
	}
	if err := writePlaylist(ctx, tx, s, deviceToken, PlaylistRow{ID: id, Name: name}, rows, s.now().UnixNano()); err != nil {
		return PlaylistAdded{}, err
	}
	if err := tx.Commit(); err != nil {
		return PlaylistAdded{}, err
	}
	s.notePlaylists(ctx)
	return PlaylistAdded{Name: name, Added: len(rows)}, nil
}

// playlistMayBeMade refuses an id that any playlist has, a deleted one
// included, which a write would bring back, and a name that a live one has. Of
// several with that name it answers the one changed last. The names are
// compared here, not in SQL, whose own fold knows ASCII alone.
func playlistMayBeMade(ctx context.Context, q rowQueryer, id, name string) error {
	rows, err := q.QueryContext(ctx, `
		SELECT id, name, deleted FROM playlists ORDER BY last_modified_at DESC, id
	`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var taken *PlaylistNameTaken
	for rows.Next() {
		var p PlaylistRow
		if err := rows.Scan(&p.ID, &p.Name, &p.Deleted); err != nil {
			return err
		}
		if p.ID == id {
			return errors.New("manifest: a playlist has that id already")
		}
		if taken == nil && !p.Deleted && samePlaylistName(p.Name, name) {
			taken = &PlaylistNameTaken{ID: p.ID, Name: p.Name}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if taken != nil {
		return taken
	}
	return nil
}

// samePlaylistName reports whether two names are one name: spaces around them,
// capitals, and an accent written as part of its letter or after it make no
// difference.
func samePlaylistName(a, b string) bool {
	plain := func(s string) string { return norm.NFD.String(strings.TrimSpace(s)) }
	return strings.EqualFold(plain(a), plain(b))
}

// rowsForSongs is the rows that adding songs to a playlist writes: one for
// each song that is not in it, in the order given, from the position after its
// last one. A phone's positions may have gaps, and they stay. stored is in
// position order. already counts the songs that are in it.
func rowsForSongs(name string, stored []PlaylistItemRow, songs []PlaylistSong) (rows []PlaylistItemRow, already int, err error) {
	next := 0
	there := make(map[string]bool, len(stored))
	for _, it := range stored {
		next = it.Position + 1
		if it.OriginFingerprint == "" && it.OriginPath == "" {
			there[SongKey(it.Path)] = true
		}
	}
	given := make(map[string]bool, len(songs))
	for _, song := range songs {
		if song.Path == "" {
			return nil, 0, errors.New("manifest: a song without a path cannot go into a playlist")
		}
		key := SongKey(song.Path)
		if given[key] {
			continue
		}
		given[key] = true
		if there[key] {
			already++
			continue
		}
		rows = append(rows, PlaylistItemRow{
			Position: next + len(rows), Path: song.Path, Title: song.Title, Artist: song.Artist,
		})
	}
	if len(rows) > 0 && !phoneCanSend(name, stored, rows) {
		return nil, 0, ErrPlaylistTooLarge
	}
	return rows, already, nil
}

// phoneCanSend reports whether a phone could send back a playlist of stored
// and then rows. A position past the largest an int holds wraps below zero,
// which a PUT refuses.
func phoneCanSend(name string, stored, rows []PlaylistItemRow) bool {
	if rows[0].Position < 0 || rows[len(rows)-1].Position < 0 {
		return false
	}
	if len(stored)+len(rows) > MaxPlaylistItems {
		return false
	}
	body := phoneFrameBytes + phoneTextBytes(name)
	for _, items := range [][]PlaylistItemRow{stored, rows} {
		for _, it := range items {
			body += phoneEntryBytes("position", int64(it.Position), "path", it.Path,
				"originFingerprint", it.OriginFingerprint, "originPath", it.OriginPath,
				"title", it.Title, "artist", it.Artist)
		}
	}
	return body <= MaxPlaylistBodyBytes
}

// phoneFrameBytes is more than what a phone's body holds beside its entries
// and its name: the names of its members, an id, stamps and brackets.
const phoneFrameBytes = 512

// phoneTextBytes is the most a phone's encoder writes for s between its
// quotes: what Go's writes, and one byte more for each slash, which Swift's
// writes as \/ unless it is told not to.
func phoneTextBytes(s string) int {
	return jsonStringBytes(s) + strings.Count(s, "/")
}

// phoneEntryBytes is the most one entry takes in a phone's body: its braces
// and its comma, its number, and each text it has. texts are names and values
// in turn, and an empty value is one the entry does not have.
func phoneEntryBytes(number string, value int64, texts ...string) int {
	n := len(`{"":},`) + len(number) + len(strconv.FormatInt(value, 10))
	for i := 0; i+1 < len(texts); i += 2 {
		if texts[i+1] != "" {
			n += len(`"":"",`) + len(texts[i]) + phoneTextBytes(texts[i+1])
		}
	}
	return n
}
