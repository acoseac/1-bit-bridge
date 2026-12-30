package admin

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/ctxerr"
	"github.com/acoseac/1-bit-bridge/internal/transcode"
)

// coverAheadSize is the size the Albums page asks for: coverURL's default in
// static/player/api.js.
const coverAheadSize = 500

// coversState is what RunCoversAhead works with. now and rest are its clock
// and its pause between two copies, which a test replaces.
type coversState struct {
	ask  chan struct{} // holds one request for a pass; see askCovers
	now  func() time.Time
	rest func(ctx context.Context, d time.Duration)
}

// RunCoversAhead makes the album covers' missing 500 px copies before anybody
// asks for them: a scan stores one large image a cover, and its copy was made
// at the first look, one at a time, 272 ms each on a Raspberry Pi 400
// (B1997). It makes a pass whenever the catalog has been warmed
// (WarmLibraryCatalog), until ctx ends. Its caller joins it at shutdown,
// before the store closes.
func (s *Server) RunCoversAhead(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.covers.ask:
			s.makeCovers(ctx)
		}
	}
}

// askCovers asks for a pass. One request waits at most. It ends the pass under
// way after the cover in hand, and the next pass begins at the top of the
// newest catalog: what exists is skipped, and an album just added does not
// wait behind every older one.
func (s *Server) askCovers() {
	select {
	case s.covers.ask <- struct{}{}:
	default:
	}
}

// makeCovers is one pass over the albums' covers. Each is asked for as the
// page asks for it (apiLibraryArtwork), through the same single flight, so
// nothing is made that a request would not make; and once a pass, so a cover
// that fails is not tried again in it.
//
// After each copy it wrote it rests for as long as that copy took. So it uses
// about half of one processor, and a person waits for one cover at most.
func (s *Server) makeCovers(ctx context.Context) {
	start, made := s.covers.now(), 0
	done := make(map[string]bool)
	for _, id := range s.coverIDs() {
		if ctx.Err() != nil || len(s.covers.ask) > 0 || !s.coversWanted() {
			break
		}
		key, _, err := s.artworkKey(ctx, id)
		if err := ctxerr.WithoutCancellation(ctx, err); err != nil {
			logger.Warn("resolve artwork version", "version", id, "err", err)
		}
		if key == "" || done[key] || ctx.Err() != nil { // a stop may come during the looks above
			continue
		}
		done[key] = true
		began := s.covers.now()
		_, _, wrote := s.resolveArtworkTier(key, coverAheadSize, func(px int) string {
			return s.deps.ArtworkPath(key, px)
		})
		if wrote {
			made++
			s.covers.rest(ctx, s.covers.now().Sub(began))
		}
	}
	if made > 0 {
		logger.Info("album covers made ahead", "covers", made,
			"took", s.covers.now().Sub(start).Round(time.Millisecond))
	}
}

// coverIDs are the artwork ids of the newest catalog's albums, in the order
// the Albums page shows first. They are copied out: a first pass can take a
// quarter of an hour, and must not keep a replaced catalog in memory.
func (s *Server) coverIDs() []string {
	c := s.catalog.Load()
	if c == nil {
		return nil
	}
	idx := make([]int, len(c.cat.Albums))
	for i := range idx {
		idx[i] = i
	}
	sortAlbumIndices(c.cat, idx, "")
	ids := make([]string, len(idx))
	for i, a := range idx {
		ids[i] = c.cat.Albums[a].ArtworkMBID
	}
	return ids
}

// coversWanted says whether a copy may be made ahead now. Not where the
// artwork cache has a size cap: such copies would push out covers people have
// looked at. And not where the disk the copies go to has less room than the
// automatic CarPlay copies leave free on theirs, or does not say how much. It
// need not be the data folder's disk: artwork/ can be a link to another.
func (s *Server) coversWanted() bool {
	if s.deps.ArtworkPath == nil || s.deps.ArtworkThumbPath == nil {
		return false
	}
	cfg := s.deps.CfgHolder.Load()
	if cfg.Artwork.CacheMaxBytes > 0 {
		return false
	}
	if s.deps.DBFreeBytes == nil {
		return true
	}
	// One folder holds them all, whatever the key, and the first copy makes it.
	dst := s.deps.ArtworkThumbPath("local-"+strings.Repeat("0", 64), coverAheadSize)
	free, err := s.deps.DBFreeBytes(transcode.NearestExistingDir(filepath.Dir(dst)))
	return err == nil && free >= cfg.Upscale.AutoOptimize.EffectiveMinFreeBytes()
}

// restFor waits d, or until ctx ends.
func restFor(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}
