// Derived serve-tier thumbnails for the admin web player.
//
// The cover cache stores ONE tier per image. `stampLocalArtwork` writes
// local covers at `localArtMaxDimensionPx` (1200 px) under a `-500`
// suffix that has been a misnomer since the scaling module landed, and
// `ArtistImagePath` writes portraits at whatever Deezer returned. The
// serve ladder then stats the requested size, misses, and falls back —
// so `?size=250` answered with a 1200 px / ~190 KB JPEG.
//
// That is right for iOS, which fetches a cover once and reuses it at
// every size. It is wrong for a browser album grid, where each of ~12
// visible tiles is a separate request for a ~190 px box: measured on the
// reference library, one grid paint pulled ~2.3 MB to paint ~0.5 MP of
// actual pixels.
//
// EnsureThumb derives the missing smaller tier once, on demand, and the
// normal `os.Open` + `http.ServeContent` path serves it forever after.
//
// WHY A SUBDIRECTORY. Derived tiers land in `<artworkDir>/thumbs/`, not
// beside their sources, and that separation is load-bearing three times
// over:
//
//   - `/v1/artwork` shares the artwork dir and stats the requested size
//     FIRST, so writing `local-<sha>-250.jpg` next to the original would
//     silently change the bytes iOS receives. artwork_scale.go's header
//     records a deliberate 2026-08-19 decision that clients get one
//     1200 px tier; this module must not reverse it as a side effect.
//   - `enrich.CachedArtistImages` enumerates that directory to build
//     the artist-image coverage set, keying on the `artist-<uuid>.jpg`
//     shape. Size-suffixed portraits alongside it would need that parser
//     taught about them.
//   - `RunArtworkRescaleOnce` walks with a flat `os.ReadDir` and skips
//     directory entries, so a subdirectory is invisible to it.
//
// Extending derived tiers to `/v1` would be a real win for iOS list
// thumbnails, but it reverses the decision above and wants its own
// measurement plus an iOS-side look. Deliberately not done here.
package manifest

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// ThumbsDirName is the subdirectory under the artwork cache that holds
// derived serve tiers. Exported so the wiring in cmd/bridge can build
// thumb paths without duplicating the literal.
const ThumbsDirName = "thumbs"

// ArtistThumbKey is the cache key an artist portrait's derived tiers are
// filed under in ThumbsDirName (`<key>-<size>.jpg`), for the artist MBID
// the portrait `artist-<mbid>.jpg` is keyed by. The console derives them
// under it, and `bridge artwork --gc` keeps a thumbnail under it while a
// track row carries that artist MBID; one function, so the two cannot
// spell the key differently.
func ArtistThumbKey(artistMBID string) string {
	return "artist-" + artistMBID
}

// ArtworkLongestSide returns the longest side of the JPEG at path,
// reading only the header (a few KB), and whether it could be read.
//
// It exists because a cache filename is NOT evidence of a file's size.
// `stampLocalArtwork` writes every local cover under a `-500` suffix
// whatever its real dimensions are — the suffix predates the scaling
// module and has been a misnomer since. So a serve path that trusts an
// exact filename match answers `?size=500` with whatever that file
// happens to hold, which on the reference library is routinely 1200 px.
func ArtworkLongestSide(path string) (int, bool) {
	dims, ok := jpegHeaderDimensions(path)
	if !ok {
		return 0, false
	}
	if dims.X > dims.Y {
		return dims.X, true
	}
	return dims.Y, true
}

// longestSideOf reads the longest side out of encoded image bytes,
// header only. Used to confirm a scale actually happened.
func longestSideOf(data []byte) (int, bool) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, false
	}
	if cfg.Width > cfg.Height {
		return cfg.Width, true
	}
	return cfg.Height, true
}

// errThumbNotNeeded means the source is already at or below the target
// size, so there is nothing smaller to derive. Callers fall through to
// the existing serve ladder, which will find the source tier.
var errThumbNotNeeded = errors.New("artwork already within the requested tier")

// ErrThumbNotNeeded reports whether err means "no derivation was
// warranted" rather than a failure. A caller that sees it should serve
// the source tier exactly as it did before this module existed.
func ErrThumbNotNeeded(err error) bool { return errors.Is(err, errThumbNotNeeded) }

// errThumbSourceReplaced means the source is not the file the thumb was made
// from any more. No thumb is left; the next call makes the new source's.
var errThumbSourceReplaced = errors.New("artwork replaced while its thumbnail was made")

// EnsureThumb makes dst a JPEG of src whose longest side is at most
// targetPx. dst is usable when the error is nil; wrote says whether this
// call wrote it or found it fresh, which the console's covers-ahead pass
// counts and rests by.
//
// It is idempotent and cheap on the hot path: an existing, fresh dst
// costs two stats and no decode. A derivation costs one decode+encode
// under `artDecodeSem` (cap 1 package-wide — the same bound that keeps
// peak decode memory to a single RGBA matrix on a Pi-class host) and one
// atomic rename.
//
// FRESHNESS. An existing dst is reused only when it is at least as new
// as src. That check is redundant for album covers, whose filenames are
// content keys (`local-<sha256>`) — a changed cover is a changed name,
// so its thumb can never be stale. It is REQUIRED for artist portraits:
// `ArtistImagePath` is `artist-<mbid>.jpg`, a fixed key the enricher
// overwrites in place, so without it a refreshed portrait would serve
// its old thumbnail forever. `RunArtworkRescaleOnce` rewrites sources
// atomically and therefore bumps their mtime, so the first request after
// it re-derives each thumb once — correct, and self-limiting.
func EnsureThumb(src, dst string, targetPx int) (wrote bool, err error) {
	if targetPx <= 0 {
		return false, fmt.Errorf("artwork thumb: non-positive target %d", targetPx)
	}
	srcInfo, err := os.Stat(src)
	if err != nil {
		return false, err
	}
	if dstInfo, err := os.Stat(dst); err == nil && !srcInfo.ModTime().After(dstInfo.ModTime()) {
		return false, nil // fresh enough — the common path
	}

	// Header-only read: a source already within the tier has nothing
	// smaller to give, and saying so costs a few KB rather than a full
	// decode.
	if dims, ok := jpegHeaderDimensions(src); ok && dims.X <= targetPx && dims.Y <= targetPx {
		return false, errThumbNotNeeded
	}
	if srcInfo.Size() > maxArtworkBytes {
		// Larger than anything this cache's writers ever produce; treat
		// it as foreign and leave it to the serve ladder untouched — the
		// same posture rescaleOneArtworkFile takes.
		return false, errThumbNotNeeded
	}
	data, err := fsutil.ReadAsFile(src)
	if err != nil {
		return false, err
	}
	scaled, err := scaleLocalArtworkImpl(data, true, targetPx)
	if err != nil {
		return false, err
	}
	// scaleLocalArtworkImpl returns the input VERBATIM on its passthrough
	// paths (a JPEG whose pixels Go can't decode, or one over the
	// source-dimension caps). Writing those bytes under a smaller tier's
	// name would make the filename lie the same way `-500` already does.
	//
	// Detect that DIMENSIONALLY, not by comparing byte lengths. A
	// downscale is NOT guaranteed to shrink the file: the earlier
	// byte-length form discarded a valid thumbnail whenever the q82
	// re-encode came out larger than a low-quality source, and then
	// served the oversized original — silently not honouring ?size= on
	// exactly the files that most need it. Measured on a q5 400 px
	// source: 10,897 bytes in, a correct 250 px thumb of 24,648 bytes
	// out, refused. Pinned by
	// TestEnsureThumbWritesEvenWhenTheScaledFileIsLarger.
	if px, ok := longestSideOf(scaled); !ok || px > targetPx {
		return false, errThumbNotNeeded
	}
	if err := fsutil.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return false, err
	}
	if err := atomicwrite.WriteBytes(dst, scaled, ".thumb-*.jpg.tmp"); err != nil {
		return false, err
	}
	// A source replaced since it was read leaves a thumb of the old picture,
	// which is the younger file and would pass for fresh above for good.
	if now, err := os.Stat(src); err != nil || !now.ModTime().Equal(srcInfo.ModTime()) || now.Size() != srcInfo.Size() {
		return false, errors.Join(errThumbSourceReplaced, err, os.Remove(dst))
	}
	// A derived tier must never look older than its source, or the
	// freshness check above would re-derive it on every request. Rename
	// carries the temp file's own mtime, which is `now` and therefore
	// already newer; the guard is here for a source stamped in the
	// future by clock skew or an rsync that preserved times.
	if srcInfo.ModTime().After(time.Now()) {
		_ = os.Chtimes(dst, srcInfo.ModTime(), srcInfo.ModTime().Add(time.Second))
	}
	return true, nil
}

// ArtworkFileVersion derives a short content token for an image the
// cache overwrites IN PLACE, so its URL can carry a cache-buster and be
// served immutable.
//
// It lives here because both producers need it and they cannot see each
// other: internal/enrich builds the token when it enumerates the
// portrait cache, internal/admin recomputes it from the file it is
// about to serve, and admin deliberately does not import enrich (the
// Deps-closure decoupling). internal/manifest is the package both
// already depend on.
//
// mtime+size, not a hash of the bytes, and it does not claim to be one.
// It is sound for this use precisely because the writers overwrite in
// place via atomic rename: a replacement always moves at least the
// mtime, and a half-written file is never observable. Two writes inside
// one filesystem timestamp tick with an identical length would collide;
// for an image refetched from an upstream at most once per enrichment
// pass, that is not a case that arises.
func ArtworkFileVersion(mod time.Time, size int64) string {
	// Fixed-size binary rather than fmt.Sprintf: this runs once per
	// artist on every directory sweep, and the string form cost three
	// heap allocations a call (format, interface boxing, []byte
	// conversion) for a value that is two int64s. (Gemini on PR #799.)
	var buf [16]byte
	binary.BigEndian.PutUint64(buf[0:8], uint64(mod.UnixNano()))
	binary.BigEndian.PutUint64(buf[8:16], uint64(size))
	sum := sha256.Sum256(buf[:])
	return hex.EncodeToString(sum[:8])
}
