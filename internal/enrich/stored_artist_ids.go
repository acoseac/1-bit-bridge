package enrich

import "context"

// StoredArtistID is a finished row whose stored artist id is another artist's:
// its path, the version it was listed at (indexed_at) and that id.
type StoredArtistID struct {
	Path       string
	IndexedAt  int64
	ArtistMBID string
}

// WithStoredArtistIDs is a stub: the pass comes with the next change.
func (e *Enricher) WithStoredArtistIDs(list func(context.Context) ([]StoredArtistID, error), scanning func() bool) *Enricher {
	return e
}
