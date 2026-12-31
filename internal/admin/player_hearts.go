package admin

import (
	"context"

	"github.com/acoseac/1-bit-bridge/internal/ctxerr"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// What the web player marks as a favorite (backlog B2040).

// heartsAt names one state of the stored favorites: two equal ones are one
// state, since the revision moves with every change of the document.
type heartsAt struct {
	epoch    string
	revision int64
	stored   bool
}

// heartMarks is what was a favorite in one state of them, keyed as a phone
// knows it: a song by manifest.SongKey, an album by the catalog's id
// (favoriteAlbumID). Nothing of it changes once it is read. nil marks nothing.
type heartMarks struct {
	at     heartsAt
	songs  map[string]bool
	albums map[string]bool
}

// song reports whether the song of this bridge at path is a favorite.
func (m *heartMarks) song(path string) bool {
	return m != nil && len(m.songs) > 0 && m.songs[manifest.SongKey(path)]
}

// album reports whether the album of that id is one.
func (m *heartMarks) album(id string) bool { return m != nil && m.albums[id] }

// readHearts is the marks as they stand now. The rows are read again only after
// a change of the favorites: a call that finds the marks of this revision reads
// the revision alone.
func (s *Server) readHearts(ctx context.Context) (*heartMarks, error) {
	have := s.heartsRead.Load()
	doc, same, err := s.deps.Manifest.ReadFavoritesIfUnchanged(ctx, func(epoch string, revision int64, stored bool) bool {
		return have != nil && have.at == heartsAt{epoch, revision, stored}
	})
	if err != nil {
		return nil, err
	}
	if same {
		return have, nil
	}
	songs, albums := doc.Hearts()
	m := &heartMarks{
		at:     heartsAt{doc.Epoch, doc.Revision, doc.Stored},
		songs:  make(map[string]bool, len(songs)),
		albums: make(map[string]bool, len(albums)),
	}
	for _, t := range songs {
		if t.OriginFingerprint == "" { // another bridge's song has no row here
			m.songs[manifest.SongKey(t.Path)] = true
		}
	}
	for _, a := range albums {
		m.albums[favoriteAlbumID(a.AlbumArtist, a.Album, a.Year)] = true
	}
	s.heartsRead.Store(m)
	return m, nil
}

// hearts is readHearts for an answer that can do without: favorites that
// cannot be read leave its songs unmarked and never fail it.
func (s *Server) hearts(ctx context.Context) *heartMarks {
	m, err := s.readHearts(ctx)
	if failure := ctxerr.WithoutCancellation(ctx, err); failure != nil {
		logger.Warn("player: the favorites cannot be read, so nothing is marked as one", "err", failure)
	}
	return m
}

// thisConsole is what the player's pages call the console where it wrote a
// playlist or the favorites last.
const thisConsole = "this console"

// lastWriter names who wrote a playlist or the favorites last: a device by its
// name, where it has one, and the start of its token, and the console, whose
// token is neither a secret nor a device's, in words.
func lastWriter(names map[string]string, token string) (name, tokenPrefix string) {
	if token == manifest.ConsoleDeviceToken {
		return thisConsole, ""
	}
	return names[token], redactDeviceToken(token)
}
