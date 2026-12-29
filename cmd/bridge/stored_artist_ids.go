package main

import (
	"context"

	"github.com/acoseac/1-bit-bridge/internal/enrich"
	"github.com/acoseac/1-bit-bridge/internal/librarycat"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// wrongArtistIDs lists the rows of store whose artist id the library itself proves is
// the album artist's, for the enricher to look up once more (backlog B1911b). It joins
// the two packages because librarycat, which has the evidence, imports enrich. Each row
// goes over with the fields that evidence reads, and no more.
func wrongArtistIDs(ctx context.Context, store *manifest.Store) ([]enrich.StoredArtistID, error) {
	wrong := librarycat.NewWrongArtistIDs()
	err := store.StreamCatalogRefs(ctx, func(r manifest.CatalogRef) error {
		wrong.Add(librarycat.Row{
			Path: r.Path, Artist: r.Artist, AlbumArtist: r.AlbumArtist, Album: r.Album,
			ArtistMBID: r.ArtistMBID, IndexedAt: r.IndexedAt,
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return wrong.Rows(), nil
}
