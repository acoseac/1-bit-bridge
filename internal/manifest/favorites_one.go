package manifest

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/acoseac/1-bit-bridge/internal/dupes"
)

// ErrFavoritesFull refuses a new favorite: a phone could not send the
// document back with it. Taking a favorite away is never refused so.
var ErrFavoritesFull = errors.New("manifest: the favorites hold as many as a phone can send")

// FavoriteChange is one song or one album, exactly one of the two, to make a
// favorite or to stop being one. The store sets the time.
type FavoriteChange struct {
	Track    *FavoriteTrackRow
	Album    *FavoriteAlbumRow
	Favorite bool
}

// check refuses what no phone could read: a phone passes an album without a
// title over, and an entry with an origin is another bridge's or the phone's
// own, never this console's to change.
func (c FavoriteChange) check() error {
	switch {
	case (c.Track == nil) == (c.Album == nil):
		return errors.New("manifest: a favorite is one song or one album")
	case c.Track != nil && !(c.Track.Path != "" && favoriteTrackIdentityOK(c.Track.Path, c.Track.OriginFingerprint, c.Track.OriginPath)):
		return errors.New("manifest: only a song of this bridge can be changed here")
	case c.Album != nil && (strings.TrimSpace(c.Album.Album) == "" || c.Album.Year < 0):
		return errors.New("manifest: a favorite album needs a title, and no year below zero")
	}
	return nil
}

// phoneTrackKey is what a phone knows a favorite song by: its origin and its
// SongKey, where the tables key it by its exact strings.
func phoneTrackKey(k favTrackKey) favTrackKey {
	return favTrackKey{path: SongKey(k.path), fp: k.fp, origin: SongKey(k.origin)}
}

// phoneAlbumKey is what a phone knows a favorite album by: the identity the
// catalog's albums have (dupes.AlbumIDOf).
func phoneAlbumKey(k favAlbumKey) string {
	return dupes.AlbumIDOf(dupes.Resolved{AlbumArtist: k.artist, Album: k.album, Year: k.year})
}

// heartKind is one of the two kinds of favorite: how its entries E and its
// removal marks M are keyed, K being the table's key and P a phone's.
//
// The two differ where one song stands under two spellings, and the phone's
// decides: it reads a key that is both live and marked as removed as removed.
// So an entry is a favorite only while no mark of its phone's key stands, in
// any spelling.
type heartKind[E, M any, K, P comparable] struct {
	entry func(E) K
	mark  func(M) K
	phone func(K) P
	// removed is the mark an entry leaves, in the entry's own spelling.
	removed func(e E, now, revision int64) M
}

var songHearts = heartKind[FavoriteTrackRow, FavoriteTombstone, favTrackKey, favTrackKey]{
	entry: trackKeyOfRow,
	mark: func(m FavoriteTombstone) favTrackKey {
		return trackKeyOf(m.Path, m.OriginFingerprint, m.OriginPath)
	},
	phone: phoneTrackKey,
	removed: func(t FavoriteTrackRow, now, revision int64) FavoriteTombstone {
		return FavoriteTombstone{
			Path: t.Path, OriginFingerprint: t.OriginFingerprint, OriginPath: t.OriginPath,
			RemovedAt: now, Revision: revision,
		}
	},
}

var albumHearts = heartKind[FavoriteAlbumRow, FavoriteAlbumTombstone, favAlbumKey, string]{
	entry: albumKeyOfRow,
	mark: func(m FavoriteAlbumTombstone) favAlbumKey {
		return albumKeyOf(m.AlbumArtist, m.Album, m.Year)
	},
	phone: phoneAlbumKey,
	removed: func(a FavoriteAlbumRow, now, revision int64) FavoriteAlbumTombstone {
		return FavoriteAlbumTombstone{
			AlbumArtist: a.AlbumArtist, Album: a.Album, Year: a.Year, RemovedAt: now, Revision: revision,
		}
	},
}

// is reports whether an entry or a mark, by its table's key, is the one a
// phone knows by key.
func (k heartKind[E, M, K, P]) is(own K, key P) bool { return k.phone(own) == key }

// standing is the entries that are favorites.
func (k heartKind[E, M, K, P]) standing(live []E, marks []M) []E {
	gone := make(map[P]bool, len(marks))
	for _, m := range marks {
		gone[k.phone(k.mark(m))] = true
	}
	return slices.DeleteFunc(slices.Clone(live), func(e E) bool { return gone[k.phone(k.entry(e))] })
}

// give makes one a favorite: every mark of its key goes, whatever the mark's
// spelling, and one is written where no entry of its key stands. changed is
// false where it is a favorite already.
func (k heartKind[E, M, K, P]) give(live []E, marks []M, one E) (nextLive []E, nextMarks []M, changed bool) {
	key := k.phone(k.entry(one))
	nextMarks = slices.DeleteFunc(slices.Clone(marks), func(m M) bool { return k.is(k.mark(m), key) })
	if slices.ContainsFunc(live, func(e E) bool { return k.is(k.entry(e), key) }) {
		return live, nextMarks, len(nextMarks) != len(marks)
	}
	return slices.Concat(live, []E{one}), nextMarks, true
}

// take stops one being a favorite: every entry of its key goes, and each
// leaves a mark in its own spelling, in place of a mark that has that very
// key. changed is false where no entry of its key stands.
func (k heartKind[E, M, K, P]) take(live []E, marks []M, one E, now, revision int64) (nextLive []E, nextMarks []M, changed bool) {
	key := k.phone(k.entry(one))
	gone := map[K]bool{}
	var left []M
	for _, e := range live {
		if !k.is(k.entry(e), key) {
			nextLive = append(nextLive, e)
			continue
		}
		gone[k.entry(e)] = true
		left = append(left, k.removed(e, now, revision))
	}
	if len(left) == 0 {
		return live, marks, false
	}
	nextMarks = slices.DeleteFunc(slices.Clone(marks), func(m M) bool { return gone[k.mark(m)] })
	return nextLive, append(nextMarks, left...), true
}

// Hearts is what is a favorite in the document: its entries but for those a
// phone reads as removed, because a mark of the same song or album stands
// beside them, in whatever spelling.
func (d FavoritesDocument) Hearts() ([]FavoriteTrackRow, []FavoriteAlbumRow) {
	return songHearts.standing(d.Tracks, d.Tombstones), albumHearts.standing(d.Albums, d.AlbumTombstones)
}

// SetFavorite makes one song or album a favorite, or stops it being one, in
// one read and one write under s.mu, and reports whether that changed the
// document. What is so already is not written again. It is a revisioned save,
// never a legacy one, which would hold back the clean-up of removal marks for
// months, and it starts from what is stored, so no other entry of the document
// changes.
//
// Before that read it cleans up the removal marks that are past their time, as
// a phone's save does: they count toward what a phone can send, and no phone
// may save for months. The clean-up commits by itself, with a revision and a
// notice of its own, also where the favorite is then refused or was so already.
func (s *Store) SetFavorite(ctx context.Context, deviceToken string, c FavoriteChange) (bool, error) {
	if deviceToken == "" {
		return false, errors.New("manifest: SetFavorite requires a device token")
	}
	if err := c.check(); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.collectFavoriteTombstonesLocked(ctx); err != nil {
		return false, err
	}
	doc, err := readFavoritesDocument(ctx, s.db)
	if err != nil {
		return false, err
	}
	now, revision := s.now().UnixNano(), doc.Revision+1
	next, changed := doc, false
	switch {
	case c.Track != nil && c.Favorite:
		one := *c.Track
		one.FavoritedAt = now
		next.Tracks, next.Tombstones, changed = songHearts.give(doc.Tracks, doc.Tombstones, one)
	case c.Track != nil:
		next.Tracks, next.Tombstones, changed = songHearts.take(doc.Tracks, doc.Tombstones, *c.Track, now, revision)
	case c.Favorite:
		one := *c.Album
		one.FavoritedAt = now
		next.Albums, next.AlbumTombstones, changed = albumHearts.give(doc.Albums, doc.AlbumTombstones, one)
	default:
		next.Albums, next.AlbumTombstones, changed = albumHearts.take(doc.Albums, doc.AlbumTombstones, *c.Album, now, revision)
	}
	if !changed {
		return false, nil
	}
	grew := len(next.Tracks) > len(doc.Tracks) || len(next.Albums) > len(doc.Albums)
	if grew && !phoneCanSendFavorites(next) {
		return false, ErrFavoritesFull
	}
	if err := s.writeFavoritesDocument(ctx, deviceToken, now, revision, false, next); err != nil {
		return false, err
	}
	return true, nil
}

// phoneCanSendFavorites reports whether a phone could send the document back:
// the caps count what is live and what is marked as removed together.
func phoneCanSendFavorites(d FavoritesDocument) bool {
	if len(d.Tracks)+len(d.Tombstones) > MaxFavoriteTracks || len(d.Albums)+len(d.AlbumTombstones) > MaxFavoriteAlbums {
		return false
	}
	body := phoneFrameBytes
	for _, t := range d.Tracks {
		body += phoneEntryBytes("favoritedAt", t.FavoritedAt, "path", t.Path,
			"originFingerprint", t.OriginFingerprint, "originPath", t.OriginPath,
			"title", t.Title, "artist", t.Artist)
	}
	for _, t := range d.Tombstones {
		body += phoneEntryBytes("removedAt", t.RemovedAt, "path", t.Path,
			"originFingerprint", t.OriginFingerprint, "originPath", t.OriginPath)
	}
	for _, a := range d.Albums {
		body += phoneEntryBytes("favoritedAt", a.FavoritedAt, "albumArtist", a.AlbumArtist,
			"album", a.Album, "year", strconv.Itoa(a.Year))
	}
	for _, a := range d.AlbumTombstones {
		body += phoneEntryBytes("removedAt", a.RemovedAt, "albumArtist", a.AlbumArtist,
			"album", a.Album, "year", strconv.Itoa(a.Year))
	}
	return body <= MaxFavoritesBodyBytes
}
