package main

import (
	"context"

	"github.com/acoseac/1-bit-bridge/internal/enrich"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// wrongArtistIDs is a stub: the list comes with the next change.
func wrongArtistIDs(ctx context.Context, store *manifest.Store) ([]enrich.StoredArtistID, error) {
	return nil, nil
}
