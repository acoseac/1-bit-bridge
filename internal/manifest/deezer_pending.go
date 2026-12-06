package manifest

import (
	"context"
	"time"
)

// Backlog B761's red-first commit: the names its tests use, with main's
// behaviour (nothing is kept, nothing is read). The fix replaces this file.

// PortraitName is one name a Deezer portrait lookup searches by, and its key.
type PortraitName struct {
	Name string `json:"name"`
	Key  string `json:"key"`
}

// DeferredPortrait is a row's kept portrait lookups.
type DeferredPortrait struct {
	Path, MBID string
	Names      []PortraitName
}

// PortraitAttempt is one artist and name's retry account.
type PortraitAttempt struct {
	Failures int
	NextAt   time.Time
	Terminal bool
}

// DeferPortrait keeps nothing yet.
func (t *Track) DeferPortrait(mbid string, n PortraitName) {}

// SettlePortrait settles nothing yet.
func (t *Track) SettlePortrait(mbid, key string) {}

// HoldPortrait settles nothing yet.
func (t *Track) HoldPortrait(mbid string) {}

// DeferredPortraitOf reads nothing yet.
func (s *Store) DeferredPortraitOf(ctx context.Context, path string) (DeferredPortrait, bool, error) {
	return DeferredPortrait{}, false, nil
}

// DeferredPortraitPage reads nothing yet.
func (s *Store) DeferredPortraitPage(ctx context.Context, now time.Time, limit int) ([]DeferredPortrait, error) {
	return nil, nil
}

// SettleDeferredPortrait writes nothing yet.
func (s *Store) SettleDeferredPortrait(ctx context.Context, d DeferredPortrait, keep []PortraitName) error {
	return nil
}

// PortraitAttemptOf reads nothing yet.
func (s *Store) PortraitAttemptOf(ctx context.Context, mbid, key string) (PortraitAttempt, error) {
	return PortraitAttempt{}, nil
}

// RecordPortraitFailure records nothing yet.
func (s *Store) RecordPortraitFailure(ctx context.Context, mbid, key string, at time.Time, eligible bool) (PortraitAttempt, error) {
	return PortraitAttempt{}, nil
}

// RecordPortraitAnswer records nothing yet.
func (s *Store) RecordPortraitAnswer(ctx context.Context, mbid, key string, held bool, at time.Time) error {
	return nil
}

// ArtistMBIDPortraitDeferred answers false yet.
func (s *Store) ArtistMBIDPortraitDeferred(ctx context.Context, mbid string) (bool, error) {
	return false, nil
}

// ArtistMBIDPortraitDeferred answers false yet.
func (p *Provider) ArtistMBIDPortraitDeferred(ctx context.Context, mbid string) (bool, error) {
	return false, nil
}
