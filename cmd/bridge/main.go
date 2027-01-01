// Command bridge is the 1-bit-bridge server CLI.
//
// Subcommands:
//
//	bridge init    first-time setup: config, TLS cert, launchd/systemd unit
//	bridge serve   run the HTTPS server (default port 7788)
//	bridge pair    mint a new bearer token for an iOS client
//	bridge scan    force a full library rescan
//	bridge version print version and protocol version
package main

import (
	"bufio"
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"database/sql"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/quic-go/quic-go/http3"
	"golang.org/x/term"

	"github.com/acoseac/1-bit-bridge/internal/acoustid"
	"github.com/acoseac/1-bit-bridge/internal/admin"
	"github.com/acoseac/1-bit-bridge/internal/adminauth"
	"github.com/acoseac/1-bit-bridge/internal/albumgain"
	"github.com/acoseac/1-bit-bridge/internal/analyze"
	"github.com/acoseac/1-bit-bridge/internal/api"
	"github.com/acoseac/1-bit-bridge/internal/atlasharvest"
	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/backup"
	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/ctxerr"
	"github.com/acoseac/1-bit-bridge/internal/dlna"
	"github.com/acoseac/1-bit-bridge/internal/dupes"
	"github.com/acoseac/1-bit-bridge/internal/enrich"
	"github.com/acoseac/1-bit-bridge/internal/enrichgate"
	"github.com/acoseac/1-bit-bridge/internal/formatgate"
	bridgefs "github.com/acoseac/1-bit-bridge/internal/fs"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/handshakelog"
	"github.com/acoseac/1-bit-bridge/internal/integrity"
	"github.com/acoseac/1-bit-bridge/internal/logging"
	"github.com/acoseac/1-bit-bridge/internal/lyrics"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/pairing"
	"github.com/acoseac/1-bit-bridge/internal/pairingcode"
	"github.com/acoseac/1-bit-bridge/internal/player/binding"
	"github.com/acoseac/1-bit-bridge/internal/player/hotplug"
	"github.com/acoseac/1-bit-bridge/internal/player/playback"
	"github.com/acoseac/1-bit-bridge/internal/supervision"
	servertls "github.com/acoseac/1-bit-bridge/internal/tls"
	"github.com/acoseac/1-bit-bridge/internal/tlsacme"
	"github.com/acoseac/1-bit-bridge/internal/transcode"
	"github.com/acoseac/1-bit-bridge/internal/trash"
	"github.com/acoseac/1-bit-bridge/internal/updater"
	"github.com/acoseac/1-bit-bridge/internal/upload"
	"github.com/acoseac/1-bit-bridge/internal/version"
)

// Package-scoped logger for the cmd/bridge wiring layer. Most
// startup output is `fmt.Fprintf(stdout/stderr)` because it's user-
// facing; this is for backend-style telemetry from helpers like
// upscaleStatsAdapter that fire on every request and shouldn't spam
// the operator's terminal but should be visible via `bridge logs`.
var logger = logging.Component("bridge")

// variantStoreAdapter implements api.VariantStore on top of the
// manifest provider — and is the serve-side half of the relocation
// story. `serveVariant` opens the record's SidecarPath and, on ENOENT,
// REAPS the row (the reactive cleanup for "operator deleted this file
// while it was playing"). After a host move every row's recorded path
// is ENOENT while every file sits at its canonical place under the
// current variants dir, so a plain lookup would hand that path over and
// the first play of each track would delete its row — one at a time,
// until the integrity watcher's boot sweep had adopted them, or forever
// on a bridge that runs the watcher off. So the lookup asks
// integrity.LocateSidecar first: a relocated row is adopted here, in
// the same call, and the record already carries the path the file is
// at. Only a row missing at BOTH locations reaches serveVariant's
// reaper, which is the case it was written for.
//
// The stat this adds to the download path is one syscall against a
// stream of thousands, and the TOCTOU window it reopens (present at
// stat, gone at open) lands in serveVariant's existing ENOENT branch,
// where reaping is the right answer.
type variantStoreAdapter struct {
	provider *manifest.Provider
	// store performs the adoption UPDATE; nil in fixtures that only
	// project, which turns a relocated row into a plain miss (the
	// pre-relocation behaviour) rather than a nil deref.
	store *manifest.Store
	// variantsDir is liveVariantsDir — the CURRENT directory, asked per
	// lookup, because the probe has to look where a sidecar belongs NOW.
	variantsDir func() string
}

func (a *variantStoreAdapter) LookupVariant(ctx context.Context, sourcePath, variantID string) (*api.VariantRecord, error) {
	v, err := a.provider.LookupVariant(ctx, sourcePath, variantID)
	if err != nil {
		return nil, err
	}
	if v == nil {
		return nil, nil
	}
	rec := &api.VariantRecord{
		// Canonical values from the row — NOT the request input.
		// Case-insensitive lookup may have resolved a folded
		// request against the canonical-case row; the api
		// consumer needs the canonical form for any subsequent
		// DeleteVariant + SSE publish so the wire shape matches
		// `Track.path` byte-for-byte. CodeRabbit Major on PR #209.
		SourcePath:    v.SourcePath,
		VariantID:     v.VariantID,
		SidecarPath:   v.SidecarPath,
		SourceMTimeNS: v.SourceMTimeNS,
		SourceSize:    v.SourceSize,
		SizeBytes:     v.SizeBytes,
		CreatedAt:     v.CreatedAt,
	}
	if a.store == nil || a.variantsDir == nil {
		return rec, nil
	}
	loc := integrity.LocateSidecar(a.variantsDir(), integrity.VariantSnapshot{
		SourcePath: v.SourcePath, VariantID: v.VariantID, SidecarPath: v.SidecarPath, SizeBytes: v.SizeBytes,
	})
	switch loc.Verdict {
	case integrity.SidecarRelocated:
		// adopted below
	case integrity.SidecarMismatched:
		// A file is at the canonical place but not the one the row
		// records — a copy in flight. Handing serveVariant the recorded
		// (missing) path would have its reaper delete the row; handing
		// it the canonical path would stream a partial file. Neither:
		// the client gets the 410 it already handles and the row waits
		// for the watcher, which keeps it for the same reason.
		return nil, fmt.Errorf("variant %s/%s: sidecar at %s does not match the row: %w",
			v.SourcePath, v.VariantID, loc.Canonical, api.ErrVariantSidecarUnavailable)
	default:
		// Present (serve it), Missing at both (serveVariant's ENOENT
		// branch reaps — the case it was written for), Unknown (the
		// open surfaces the real error as a 5xx).
		return rec, nil
	}
	// Serve from the canonical path whether or not the UPDATE lands: the
	// bytes are there. A failed adoption is logged and the watcher's next
	// tick tries again; it is never a reason to hand serveVariant the
	// stale path and have it reap a row whose file exists.
	if err := a.store.UpdateVariantSidecarPath(ctx, v.SourcePath, v.VariantID, v.SidecarPath, loc.Canonical); err != nil {
		logger.Warn("variant lookup: adopting relocated sidecar failed; serving it anyway",
			slog.String("source_path", v.SourcePath),
			slog.String("variant_id", v.VariantID),
			slog.String("canonical", loc.Canonical),
			slog.Any("err", err),
		)
	} else {
		logger.Info("variant lookup: adopted relocated sidecar",
			slog.String("source_path", v.SourcePath),
			slog.String("variant_id", v.VariantID),
			slog.String("from", v.SidecarPath),
			slog.String("to", loc.Canonical),
		)
	}
	rec.SidecarPath = loc.Canonical
	return rec, nil
}

// atlasHarvestSink adapts the manifest store to the Phase-H harvest client's
// MetaSink. The harvest result's Source/SourceURL (the winning bio's provenance
// — wiki / lastfm / tadb + its URL) is persisted into artist_atlas so iOS can
// render "Read more on <source>" (Phase A4).
type atlasHarvestSink struct{ store *manifest.Store }

func (a atlasHarvestSink) UpsertArtistMeta(ctx context.Context, m atlasharvest.ArtistMeta) error {
	return a.store.UpsertArtistAtlasMeta(ctx, manifest.ArtistAtlasMeta{
		ArtistMBID: m.MBID,
		Found:      m.Found,
		Bio:        m.Bio,
		BioSummary: m.BioSummary,
		Genres:     m.Genres,
		Source:     m.Source,
		SourceURL:  m.SourceURL,
	})
}

// UpsertReleaseMeta persists harvested album text (description / record label /
// genre) into release_atlas — the same overlay the iOS ferry writes via
// /v1/atlas-ingest — so the bulk harvest fills "About this album" the way it
// fills artist bios (Phase D).
func (a atlasHarvestSink) UpsertReleaseMeta(ctx context.Context, m atlasharvest.ReleaseMeta) error {
	return a.store.UpsertReleaseAtlasMeta(ctx, manifest.ReleaseAtlasMeta{
		ReleaseMBID: m.MBID,
		Found:       m.Found,
		Description: m.Description,
		RecordLabel: m.RecordLabel,
		Genres:      m.Genres,
		Source:      m.Source,
		SourceURL:   m.SourceURL,
	})
}

// Compile-time proof the adapters satisfy the harvest client's interfaces. The
// conversion below is hand-written, so a signature change on either side would
// otherwise surface as a feature that silently stopped being wired.
var (
	_ atlasharvest.LyricsSink  = lyricsSinkAdapter{}
	_ atlasharvest.BookletSink = bookletSinkAdapter{}
)

// lyricsSinkAdapter converts between the store's candidate type and the
// harvest client's, so internal/atlasharvest keeps its independence from
// internal/manifest — the same shape as bookletSinkAdapter below.
type lyricsSinkAdapter struct{ store *manifest.Store }

func (l lyricsSinkAdapter) AtlasLyricsCandidates(ctx context.Context, now int64, limit int) ([]atlasharvest.LyricsCandidate, error) {
	rows, err := l.store.AtlasLyricsCandidates(ctx, now, limit)
	if err != nil {
		return nil, err
	}
	out := make([]atlasharvest.LyricsCandidate, 0, len(rows))
	for _, r := range rows {
		out = append(out, atlasharvest.LyricsCandidate{
			Path: r.Path, AlbumMBID: r.AlbumMBID, TrackMBID: r.TrackMBID, CachedMBID: r.CachedMBID,
			Title: r.Title, TrackNumber: r.TrackNumber, DiscNumber: r.DiscNumber,
			DurationMS: r.DurationMS, Attempts: r.Attempts,
		})
	}
	return out, nil
}

func (l lyricsSinkAdapter) UpsertAtlasLyrics(ctx context.Context, path, albumMBID, trackMBID, resolvedMBID string,
	doc lyrics.Doc, source lyrics.Source) (bool, error) {
	return l.store.UpsertAtlasLyrics(ctx, path, albumMBID, trackMBID, resolvedMBID, doc, source)
}

func (l lyricsSinkAdapter) MarkAtlasLyricsAttempt(ctx context.Context, path, albumMBID, trackMBID,
	resolvedMBID, status string, nextAttemptAt int64) (bool, error) {
	return l.store.MarkAtlasLyricsAttempt(ctx, path, albumMBID, trackMBID, resolvedMBID, status, nextAttemptAt)
}

// bookletSinkAdapter adapts *manifest.Store to the harvest client's
// BookletSink — a pass-through except BookletsToFetch and
// BookletTagsToRepair, whose row type is narrowed to the (mbid, etag) pair
// the fetch sweep and the tag repair need (keeps the atlasharvest package
// from importing internal/manifest).
type bookletSinkAdapter struct{ store *manifest.Store }

func (b bookletSinkAdapter) DistinctAlbumReleaseMBIDs(ctx context.Context) ([]string, error) {
	return b.store.DistinctAlbumReleaseMBIDs(ctx)
}

func (b bookletSinkAdapter) BookletsToCheck(ctx context.Context, candidates []string, maxAttempts int) ([]string, error) {
	return b.store.BookletsToCheck(ctx, candidates, maxAttempts)
}

func (b bookletSinkAdapter) UpsertBookletAvailability(ctx context.Context, mbid string, available bool, etag string, size int64) error {
	return b.store.UpsertBookletAvailability(ctx, mbid, available, etag, size)
}

func (b bookletSinkAdapter) SetBookletTagAndBumpIndex(ctx context.Context, releaseMBID, tag string) (int64, error) {
	return b.store.SetBookletTagAndBumpIndex(ctx, releaseMBID, tag)
}

func (b bookletSinkAdapter) BookletsToFetch(ctx context.Context, limit, maxAttempts int) ([]atlasharvest.BookletFetchItem, error) {
	return bookletItems(b.store.BookletsToFetch(ctx, limit, maxAttempts))
}

func (b bookletSinkAdapter) BookletTagsToRepair(ctx context.Context) ([]atlasharvest.BookletFetchItem, error) {
	return bookletItems(b.store.BookletTagsToRepair(ctx))
}

func (b bookletSinkAdapter) LibraryWatermark(ctx context.Context) (int64, bool, error) {
	return b.store.LibraryWatermark(ctx)
}

// bookletItems narrows the store's booklet rows to the harvest's pairs.
func bookletItems(rows []manifest.BookletRow, err error) ([]atlasharvest.BookletFetchItem, error) {
	if err != nil {
		return nil, err
	}
	out := make([]atlasharvest.BookletFetchItem, 0, len(rows))
	for _, r := range rows {
		out = append(out, atlasharvest.BookletFetchItem{ReleaseMBID: r.ReleaseMBID, Etag: r.Etag})
	}
	return out, nil
}

func (b bookletSinkAdapter) MarkBookletFetched(ctx context.Context, mbid string) error {
	return b.store.MarkBookletFetched(ctx, mbid)
}

func (b bookletSinkAdapter) MarkBookletFetchFailed(ctx context.Context, mbid string) error {
	return b.store.MarkBookletFetchFailed(ctx, mbid)
}

func (b bookletSinkAdapter) MarkBookletUnavailable(ctx context.Context, mbid string) error {
	return b.store.MarkBookletUnavailable(ctx, mbid)
}

func (b bookletSinkAdapter) DeleteBookletsNotIn(ctx context.Context, universe []string) ([]string, error) {
	return b.store.DeleteBookletsNotIn(ctx, universe)
}

// bookletDiskStore persists fetched booklet PDFs under <dataDir>/booklets/
// via the atomicwrite helpers. Paths come from api.BookletPath so the
// writer and the /v1/booklet server can never disagree about layout.
//
// Both methods validate the MBID themselves. The previous docblock claimed
// the values were "strict UUIDs by the time they reach here (validated at
// the check-response boundary and the API handler)" — that was FALSE for
// this path: the GET handler validates, but nothing in the harvest chain
// did (grepping mbidPattern/isValidMBID across internal/atlasharvest and
// internal/manifest/booklets.go returned nothing), and
// DistinctAlbumReleaseMBIDs filtered only on NULL/empty/`local-%`. Since
// `mbid` is the LEADING component of the join and atomicwrite.WriteBytes
// runs os.MkdirAll on the parent, a traversing tag value would create its
// own parent directories rather than failing (2026-07-20 review, F29).
type bookletDiskStore struct{ dir string }

// errInvalidBookletMBID is returned rather than silently skipping so a
// malformed value surfaces in the harvest logs instead of looking like a
// booklet that simply never arrived.
var errInvalidBookletMBID = errors.New("booklet: mbid is not a MusicBrainz UUID")

func (b bookletDiskStore) WriteBooklet(mbid string, r io.Reader) error {
	if !api.IsValidBookletMBID(mbid) {
		return errInvalidBookletMBID
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	return atomicwrite.WriteBytes(api.BookletPath(b.dir, mbid), data, ".booklet-*.pdf.tmp")
}

func (b bookletDiskStore) RemoveBooklet(mbid string) error {
	if !api.IsValidBookletMBID(mbid) {
		return errInvalidBookletMBID
	}
	err := os.Remove(api.BookletPath(b.dir, mbid))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// atlasCoverRefetcher adapts the enricher's authenticated premium-cover fetcher
// to the harvest client's CoverRefetcher: it upgrades a release's cached cover
// (<artworkDir>/<mbid>-<coverSize>.jpg) to premium once Atlas has
// reverse-resolved one. coverSize is the configured `enrich.coverSize`
// (default 1200) — the same tier the enricher caches; /v1/artwork's size
// ladder serves whichever tier exists for any requested size.
//
// enrichmentOn is enrich.enabled, read live (backlog B617): off, no premium
// cover is asked of Atlas, and the sweep is told so (ErrCoversPaused), which
// leaves the pending covers and their attempts as they are. Each fetch runs
// on the switch's context (enrichgate.CancelWhenOff), and the premium
// fetcher's own client, built with the same switch, refuses a request that
// starts after the flip and an answer whose headers arrive after it, and cuts
// one on the wire off within a second, whatever context it is handed; a miss
// that meets the switch off is no miss either. A cover the fetcher's write
// has committed is got, whatever the switch says by then (backlog B617, round
// 5): it is in the cache, its stale tiers go, and the harvest settles it,
// where a pause would have fetched it again.
// Nil is off, as everywhere enrichgate asks a switch: nothing is asked of
// Atlas. switchEvery is how far apart the fetch's context asks the switch (a
// second when zero; a test seam).
type atlasCoverRefetcher struct {
	premium      enrich.PremiumCoverFetcher
	artworkDir   string
	store        *manifest.Store
	coverSize    int
	enrichmentOn func() bool
	switchEvery  time.Duration
}

func (a atlasCoverRefetcher) RefetchPremium(ctx context.Context, releaseMBID string) (bool, error) {
	if a.premium == nil {
		return false, atlasharvest.ErrNoCredential
	}
	if a.enrichmentOn == nil || !a.enrichmentOn() {
		return false, atlasharvest.ErrCoversPaused
	}
	// FIRST LAYER. releaseMBID comes off the Atlas harvest RESULTS page
	// (atlasharvest pollResults -> AddPendingCovers -> this sweep), so it
	// is chosen by the UPSTREAM and not by this bridge — and it is then
	// the LEADING component of ArtworkCachePath's filepath.Join, whose
	// writer does os.MkdirAll(filepath.Dir(path)). A traversing value
	// therefore CREATED its own parent directories and wrote up to
	// MaxCoverArtBytes of attacker-chosen bytes outside artworkDir, then
	// unlinked two sibling paths beside it.
	//
	// Every other ArtworkCachePath caller validates at entry — tags, MB
	// search, release-group, AcoustID all gate on isValidMBID, and the
	// two read handlers regex-match. This adapter and the delete loop
	// below were the pair that did not. Same class, same remedy as
	// api.IsValidBookletMBID (2026-07-20 review, F29): the [0-9a-f-]
	// alphabet a UUID draws from makes traversal impossible.
	//
	// Refusing rather than sanitising: a value that is not a UUID is not
	// a release this bridge asked about, so there is nothing to recover.
	// nil error — a hostile or broken upstream entry must not abort the
	// sweep for the releases behind it (the "a release is not the RUN"
	// rule), and burning an attempt on it is exactly right.
	if !enrich.IsValidMBID(releaseMBID) {
		logging.Component("atlasharvest").Warn("refusing cover refetch for a malformed release MBID",
			"mbid", releaseMBID)
		return false, nil
	}
	size := a.coverSize
	if size == 0 {
		size = enrich.DefaultCoverSize
	}
	path := enrich.ArtworkCachePath(a.artworkDir, releaseMBID, size)
	fetchCtx, release := enrichgate.CancelWhenOff(ctx, a.enrichmentOn, a.switchEvery)
	got, err := a.premium.RefetchPremium(fetchCtx, path, releaseMBID, size)
	// Asked again once the fetch has answered: the switch refused its
	// request, its answer or the read of it, or meets what it learnt off. No
	// answer to count, so no miss and no failure.
	paused := !got && enrichgate.Admit(fetchCtx, a.enrichmentOn) != nil
	release()
	if paused {
		return false, atlasharvest.ErrCoversPaused
	}
	if errors.Is(err, enrich.ErrNoCredential) {
		// Translate the enrich-layer sentinel to the harvest client's contract
		// sentinel (this adapter is the bridge between the two packages).
		return got, atlasharvest.ErrNoCredential
	}
	if got {
		// The premium bytes deliberately REPLACE the release's cover.
		// Remove the same release's files at the OTHER tiers (the
		// pre-upgrade CAA `-500.jpg`, typically): /v1/artwork's ladder
		// tries the requested size first, so a stale sibling would keep
		// serving the OLD cover to every default-size request. Best-
		// effort — a lingering sibling only delays the upgrade until
		// the next GC, never breaks serving.
		for _, s := range enrich.SupportedCoverSizes {
			if s == size {
				continue
			}
			stale := enrich.ArtworkCachePath(a.artworkDir, releaseMBID, s)
			// Redundant today — the shape gate at the top of this
			// function returns before `got` can be true for a value
			// that could escape — and kept because this is the half
			// that UNLINKS. The gate and the loop are twenty lines
			// apart, and the enumeration this whole fix exists to
			// correct was itself a list that had stopped matching its
			// sites. fsutil.IsUnderAny is the tree's canonical
			// containment check: symlink-resolving on both sides, and
			// not-nested on a cross-volume Rel error.
			if fsutil.IsUnderAny(stale, []string{a.artworkDir}) == "" {
				continue
			}
			if rmErr := os.Remove(stale); rmErr != nil && !os.IsNotExist(rmErr) {
				logging.Component("atlasharvest").Warn("artwork upgrade: remove stale tier", "mbid", releaseMBID, "size", s, "err", rmErr)
			}
		}
	}
	if got && a.store != nil {
		// The cover file was just overwritten with premium bytes. Record its
		// content version + bump indexed_at so the iOS delta-sync re-receives
		// these tracks and invalidates its (albumID-keyed, not URL-keyed) cover
		// cache — the /v1/artwork/{mbid} URL is stable while the bytes changed.
		// Idempotent (the store guards on a version change), so a re-fetch of the
		// same premium bytes is a no-op. Best-effort: a hash/DB hiccup leaves the
		// cover served correctly (just not auto-refreshed on iOS until the manual
		// Clear-caches or a periodic full sync) — never fail the refetch over it,
		// but log at warn so a persistent permission / DB-lock issue is visible.
		if ver, herr := hashFileShort(path); herr != nil {
			logging.Component("atlasharvest").Warn("artwork version: hash cover", "mbid", releaseMBID, "err", herr)
		} else if ver != "" {
			if _, serr := a.store.SetArtworkVersionAndBumpIndex(ctx, releaseMBID, ver); serr != nil {
				// A record the shutdown stopped is not settled. Answering
				// with the cancellation keeps the cover pending in the
				// harvest sweep, whose next pass fetches the same premium
				// bytes and records their version then; settling it here
				// would leave clients keyed to the old cover until a manual
				// clear or a full sync.
				if ctxerr.WithoutCancellation(ctx, serr) == nil {
					return false, serr
				}
				logging.Component("atlasharvest").Warn("artwork version: record", "mbid", releaseMBID, "err", serr)
			}
		}
	}
	return got, err
}

// hashFileShort returns a short hex SHA-256 (16 chars / 64 bits — ample for a
// cover-change marker) of the file at path. Used as the artwork content version
// so the manifest signals a cover upgrade to iOS without ferrying the bytes.
func hashFileShort(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil))[:16], nil
}

// analysisStoreAdapter implements api.AnalysisStore on top of a
// manifest.Provider — the /v1/waveform handler's lookup. Same
// upward-cycle-avoidance pattern as variantStoreAdapter, and the same
// relocation duty: a recorded `waveform_path` is a CLAIM about where
// the curve was, never proof that it is gone.
//
// Where the variant adapter is protecting a row from serveVariant's
// reaper, this one is protecting the FILE from never being looked at
// again. Nothing reaps a waveform row, and the analysis skip gate keys
// on the SOURCE's mtime and size, which a host move or a deleted curve
// leaves untouched, so the candidate walk never offers the track: a
// relocated curve is adopted here (#937's named follow-up, #938), and
// since backlog B652 a curve proven missing at both places, or a
// partial copy at the canonical one, is asked to be rendered again,
// waveform only (waveformRegenerator), from a /v1/waveform lookup alone.
type analysisStoreAdapter struct {
	provider *manifest.Provider
	// store performs the adoption UPDATE; nil in fixtures that only
	// project, which turns a relocated row into the plain 410 it was
	// before rather than a nil deref.
	store *manifest.Store
	// waveformDir is the CURRENT `<dataDir>/waveforms`, asked per
	// lookup for liveVariantsDir's reason: the probe has to look where
	// a curve belongs NOW.
	waveformDir func() string
	// regen asks for a curve proven missing to be rendered again; nil
	// in fixtures that only project or adopt. Serve sets it once its
	// analysis pool exists, before any listener starts.
	regen *waveformRegenerator
}

// LookupAnalysis is the row, with a relocated curve adopted: the lookup
// /v1/spectrum makes, and /v1/waveform's before its regeneration.
func (a *analysisStoreAdapter) LookupAnalysis(ctx context.Context, sourcePath string) (*api.AnalysisRecord, error) {
	rec, _, err := a.lookup(ctx, sourcePath)
	return rec, err
}

// LookupWaveform is LookupAnalysis, and for a curve DecideWaveform proves
// missing (or finds a partial copy of), a request that it be rendered again,
// keyed on the row's own source path, never the request's spelling: a
// folded request names the same row, and the job it asks for is the same
// job. The request returns at once; the record is the row's as it stands,
// so the handler answers this request as it always has.
func (a *analysisStoreAdapter) LookupWaveform(ctx context.Context, sourcePath string) (*api.AnalysisRecord, error) {
	rec, d, err := a.lookup(ctx, sourcePath)
	if err != nil || rec == nil {
		return rec, err
	}
	if d.Regenerates() && a.regen != nil {
		a.regen.request(ctx, rec.SourcePath)
	}
	return rec, nil
}

// lookup is the row, with what DecideWaveform makes of its curve; a
// relocated curve is adopted.
func (a *analysisStoreAdapter) lookup(ctx context.Context, sourcePath string) (*api.AnalysisRecord, integrity.WaveformDecision, error) {
	al, err := a.provider.LookupAnalysis(ctx, sourcePath)
	if err != nil {
		return nil, integrity.WaveformDecision{}, err
	}
	if al == nil {
		return nil, integrity.WaveformDecision{}, nil
	}
	rec := &api.AnalysisRecord{
		// Canonical row values — the case-insensitive lookup may have
		// resolved a folded request against the canonical-case row.
		SourcePath:    al.SourcePath,
		WaveformPath:  al.WaveformPath,
		WaveformTag:   al.WaveformTag,
		SourceMTimeNS: al.SourceMTimeNS,
		SourceSize:    al.SourceSize,
		Spectrum:      al.Spectrum,
	}
	if a.store == nil || a.waveformDir == nil || al.WaveformPath == "" {
		return rec, integrity.WaveformDecision{Action: integrity.WaveformServe}, nil
	}
	d := integrity.DecideWaveform(a.waveformDir(), integrity.WaveformSnapshot{
		SourcePath:   al.SourcePath,
		WaveformPath: al.WaveformPath,
		SizeBytes:    al.WaveformSize,
	})
	if d.Action != integrity.WaveformAdopt {
		// Serve (present), Regenerate (missing at both: LookupWaveform
		// asks for it), Replace (a partial copy at the canonical path:
		// the open of the recorded path fails and the handler answers as
		// it always has, rather than streaming a partial curve), or Leave.
		return rec, d, nil
	}
	// Serve from the canonical path whether or not the UPDATE lands:
	// the bytes are there. No `indexed_at` bump — a path correction
	// changes nothing a client can see.
	if err := a.store.UpdateAnalysisWaveformPath(ctx, al.SourcePath, d.Canonical); err != nil {
		logger.Warn("waveform lookup: adopting relocated sidecar failed; serving it anyway",
			slog.String("source_path", al.SourcePath),
			slog.String("canonical", d.Canonical),
			slog.Any("err", err),
		)
	} else {
		logger.Info("waveform lookup: adopted relocated sidecar",
			slog.String("source_path", al.SourcePath),
			slog.String("from", al.WaveformPath),
			slog.String("to", d.Canonical),
		)
	}
	rec.WaveformPath = d.Canonical
	return rec, d, nil
}

// lyricsStoreAdapter implements api.LyricsStore on top of the manifest
// provider — the sibling of analysisStoreAdapter.
type lyricsStoreAdapter struct {
	provider *manifest.Provider
}

func (a *lyricsStoreAdapter) LookupLyrics(ctx context.Context, sourcePath string) (*api.LyricsRecord, error) {
	l, err := a.provider.LookupLyrics(ctx, sourcePath)
	if err != nil || l == nil {
		return nil, err
	}
	return &api.LyricsRecord{
		SourcePath: l.SourcePath, Format: l.Format, Synced: l.Synced, Body: l.Body,
		Language: l.Language, Source: l.Source, SidecarName: l.SidecarName, Tag: l.Tag,
		SourceMTimeNS: l.SourceMTimeNS, SourceSize: l.SourceSize,
	}, nil
}

// variantDeleterAdapter implements api.VariantDeleter on top of a
// manifest.Store. Translates between manifest.VariantRow and
// api.VariantSummary (the api-package-local projection). Same
// upward-cycle-avoidance pattern variantStoreAdapter uses.
type variantDeleterAdapter struct {
	store *manifest.Store
	// variantsDir is liveVariantsDir — the CURRENT directory, asked per
	// row, for the reason variantStoreAdapter asks per lookup: the
	// recorded sidecar_path is absolute and a moved tree leaves every
	// row naming the old one. nil in fixtures, which degrades to
	// unlinking the recorded path (the pre-relocation behaviour).
	variantsDir func() string
}

// LocateVariantSidecar projects integrity.LocateSidecar's verdict into the
// api-package shape, at the wiring point — internal/api cannot import
// internal/integrity without an upward cycle, the same reason
// VariantSummary exists rather than manifest.VariantRow.
//
// Present and Unknown both take the RECORDED path: Present because it is
// right, Unknown because a stat that failed for a reason other than
// "absent" is not grounds to change what a delete unlinks.
// SidecarStoreState answers serveVariant's "is the file gone, or the
// volume?" from the same probe the two sweeps refuse on, so the three
// reapers cannot disagree about what an unmounted variants directory
// looks like. Both halves of integrity.SidecarDirBlock are carried
// across: the delete handler can explain an EMPTY directory away once it
// has unlinked files itself, and nothing else on that list.
//
// A nil variantsDir (fixtures) answers available: no live directory to
// judge, and the reap is the behaviour those fixtures were written
// against.
func (a *variantDeleterAdapter) SidecarStoreState() api.VariantSidecarStoreState {
	if a.variantsDir == nil {
		return api.VariantSidecarStoreState{Available: true}
	}
	dir := a.variantsDir()
	if dir == "" {
		return api.VariantSidecarStoreState{}
	}
	block := integrity.VariantsDirSweepBlock(dir)
	st := api.VariantSidecarStoreState{Available: block.Reason == "", Empty: block.Empty}
	// The directory INSTANCE, so the delete handler can tell "I emptied
	// this" from "something else is at this path now". os.SameFile is
	// the portable comparison (device+inode on POSIX, volume+file index
	// on Windows) and there is no exported value type for it, hence the
	// wrapper. A directory the probe could not read leaves it nil,
	// which the handler reads as "cannot claim I emptied it".
	//
	// The probe's own Info: the stat of the handle it read the
	// directory's first entry with, so Empty and the identity are about
	// one directory (a second lookup could take them from a directory
	// swapped in between; CodeRabbit on #1127). Never an os.Stat: on
	// Windows that reads a plain directory's identity only when SameFile
	// asks, from whatever the path names then, so the instance the
	// handler kept at its first unlink compared as the same as any
	// directory put at the path later (backlog B203).
	if block.Info != nil {
		st.Store = sidecarStoreID{block.Info}
	}
	return st
}

// sidecarStoreID is api.SidecarStoreIdentifier over an os.FileInfo.
type sidecarStoreID struct{ fi os.FileInfo }

// Same reports whether other observed the same directory. A nil or
// foreign implementation is NOT the same — the comparison exists to
// refuse an unmount, so anything it cannot verify is a refusal.
func (s sidecarStoreID) Same(other api.SidecarStoreIdentifier) bool {
	o, ok := other.(sidecarStoreID)
	return ok && s.fi != nil && o.fi != nil && os.SameFile(s.fi, o.fi)
}

// An EMPTY recorded path is still asked where its file is. The
// short-circuit that skipped the lookup for one made the row's silence
// about its own path the end of the enquiry, when the canonical path
// under the current variants directory is exactly where a file with no
// recorded path would be found — locateRecordedFile stats "" (ENOENT on
// every platform), then the canonical one, which is the whole shape
// #959 added the lookup for. Without it such a row was deleted as
// already-gone while its file stayed on disk: deletedCount up,
// freedBytes flat, and a tree `--gc` then refuses.
func (a *variantDeleterAdapter) LocateVariantSidecar(v api.VariantSummary) api.VariantSidecarLocation {
	if a.variantsDir == nil {
		// No directory to be inside, and SidecarStoreState answers
		// available for the same reason, so WithinStore is never read.
		return api.VariantSidecarLocation{Placement: api.VariantSidecarRecorded, Path: v.SidecarPath, WithinStore: true}
	}
	dir := a.variantsDir()
	loc := integrity.LocateSidecar(dir, integrity.VariantSnapshot{
		SourcePath:  v.SourcePath,
		VariantID:   v.VariantID,
		SidecarPath: v.SidecarPath,
		SizeBytes:   v.SizeBytes,
	})
	switch loc.Verdict {
	case integrity.SidecarRelocated:
		// The path found is BUILT from dir, so it is under it by
		// construction rather than by comparison.
		return api.VariantSidecarLocation{Placement: api.VariantSidecarRelocated, Path: loc.Canonical, WithinStore: true}
	case integrity.SidecarMismatched:
		return api.VariantSidecarLocation{Placement: api.VariantSidecarCopyInFlight}
	case integrity.SidecarMissing:
		return api.VariantSidecarLocation{Placement: api.VariantSidecarAbsent}
	default:
		return api.VariantSidecarLocation{
			Placement:   api.VariantSidecarRecorded,
			Path:        v.SidecarPath,
			WithinStore: pathUnder(dir, v.SidecarPath),
		}
	}
}

// pathUnder reports whether p lies at or below dir.
//
// filepath.Rel rather than a string prefix, the rule the fsnotify
// watcher's containment already follows: a prefix compare calls
// `/srv/variants-old/x` a child of `/srv/variants`, and here that would
// let an unlink from the old tree explain the current one being empty.
//
// Byte-exact, so a case-twin spelling answers false on a
// case-insensitive filesystem. That is the safe direction for the one
// caller: a false reads as "this unlink proves nothing about the probed
// directory", which keeps the row rather than deleting it.
func pathUnder(dir, p string) bool {
	if dir == "" || p == "" {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(p))
	if err != nil {
		return false // different volumes on Windows; cannot be nested.
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (a *variantDeleterAdapter) AllVariants(ctx context.Context) ([]api.VariantSummary, error) {
	rows, err := a.store.AllVariants(ctx)
	if err != nil {
		return nil, err
	}
	return variantSummariesFromRows(rows), nil
}

func (a *variantDeleterAdapter) ListVariantsByPathPrefix(ctx context.Context, prefix string) ([]api.VariantSummary, error) {
	rows, err := a.store.ListVariantsByPathPrefix(ctx, prefix)
	if err != nil {
		return nil, err
	}
	return variantSummariesFromRows(rows), nil
}

func (a *variantDeleterAdapter) ListVariantsForPath(ctx context.Context, sourcePath string) ([]api.VariantSummary, error) {
	rows, err := a.store.ListVariantsForPath(ctx, sourcePath)
	if err != nil {
		return nil, err
	}
	return variantSummariesFromRows(rows), nil
}

func (a *variantDeleterAdapter) DeleteVariant(ctx context.Context, sourcePath, variantID string) error {
	return a.store.DeleteVariant(ctx, sourcePath, variantID)
}

// DeleteVariantIfUnchanged deletes the looked-up row only while it still
// records that snapshot. A miss is api.ErrVariantChanged: the row was
// rewritten or is already gone, and the reap publishes nothing for it.
func (a *variantDeleterAdapter) DeleteVariantIfUnchanged(ctx context.Context, rec api.VariantRecord) error {
	err := a.store.DeleteVariantIfUnchanged(ctx, manifest.VariantRow{
		SourcePath:  rec.SourcePath,
		VariantID:   rec.VariantID,
		SidecarPath: rec.SidecarPath,
		SizeBytes:   rec.SizeBytes,
		CreatedAt:   rec.CreatedAt,
	})
	if errors.Is(err, manifest.ErrVariantChanged) {
		return api.ErrVariantChanged
	}
	return err
}

func variantSummariesFromRows(rows []manifest.VariantRow) []api.VariantSummary {
	out := make([]api.VariantSummary, len(rows))
	for i, r := range rows {
		out[i] = api.VariantSummary{
			SourcePath:  r.SourcePath,
			VariantID:   r.VariantID,
			SidecarPath: r.SidecarPath,
			SizeBytes:   r.SizeBytes,
		}
	}
	return out
}

// inflightDropperAdapter implements api.InflightDropper on top of a
// transcode.Pool. One-line passthrough; lives here so the api
// package keeps its narrow handler-facing interface without an
// inverted dependency on internal/transcode.
type inflightDropperAdapter struct {
	pool *transcode.Pool
}

func (a *inflightDropperAdapter) DropInflight(matches func(sourcePath string) bool) int {
	return a.pool.DropInflight(matches)
}

// integrityVariantListerAdapter implements integrity.VariantLister on
// top of a manifest.Store. Mirrors variantDeleterAdapter's narrow
// projection but for the watcher's use — no SidecarPath/SizeBytes
// in the api.VariantSummary mapping is needed here since the
// watcher reads them off its own VariantSnapshot type.
type integrityVariantListerAdapter struct {
	store *manifest.Store
	// baseCtx is runServe's scanCtx. The integrity interfaces take no
	// ctx, so without it these adapters used context.Background() and a
	// tick could keep walking or deleting after shutdown began — the
	// thing the joined stopFn now waits for, which only means something
	// if the work is actually cancellable.
	baseCtx context.Context
}

// ctx resolves baseCtx, tolerating a zero-value adapter in tests.
func (a *integrityVariantListerAdapter) ctx() context.Context {
	if a.baseCtx != nil {
		return a.baseCtx
	}
	return context.Background()
}

func (a *integrityVariantListerAdapter) AllVariants() ([]integrity.VariantSnapshot, error) {
	rows, err := a.store.AllVariants(a.ctx())
	if err != nil {
		return nil, err
	}
	return integritySnapshotsFromRows(rows), nil
}

// integritySnapshotsFromRows is the ONE projection from a store row to
// the integrity package's snapshot, shared by both listers so the
// reverse and forward sweeps see the same fields — SizeBytes included,
// which the relocation probe compares against a file found at the
// canonical location, and CreatedAt, which the watcher's conditional
// delete compares, with SidecarPath and SizeBytes, against the row as it
// is when the delete runs
// (integrityVariantReconcilerAdapter.DeleteVariantIfUnchanged).
func integritySnapshotsFromRows(rows []manifest.VariantRow) []integrity.VariantSnapshot {
	out := make([]integrity.VariantSnapshot, len(rows))
	for i, r := range rows {
		out[i] = integrity.VariantSnapshot{
			SourcePath:  r.SourcePath,
			VariantID:   r.VariantID,
			SidecarPath: r.SidecarPath,
			SizeBytes:   r.SizeBytes,
			CreatedAt:   r.CreatedAt,
		}
	}
	return out
}

// integrityVariantReconcilerAdapter implements integrity.VariantReconciler
// on top of a manifest.Store: DeleteVariantIfUnchanged deletes the row the
// watcher listed only while it is still that row (Store.
// DeleteVariantIfUnchanged; backlog B204), where variantDeleterAdapter's
// DeleteVariant deletes whatever the row records now, and
// AdoptVariantSidecar is the path-only UPDATE `bridge variants move` uses
// (no `indexed_at` bump — nothing changed for a client). Lives separately
// so the integrity package stays decoupled from internal/api's
// VariantSummary type.
type integrityVariantReconcilerAdapter struct {
	store *manifest.Store
	// baseCtx is runServe's scanCtx. The integrity interfaces take no
	// ctx, so without it these adapters used context.Background() and a
	// tick could keep walking or deleting after shutdown began — the
	// thing the joined stopFn now waits for, which only means something
	// if the work is actually cancellable.
	baseCtx context.Context
}

// ctx resolves baseCtx, tolerating a zero-value adapter in tests.
func (a *integrityVariantReconcilerAdapter) ctx() context.Context {
	if a.baseCtx != nil {
		return a.baseCtx
	}
	return context.Background()
}

func (a *integrityVariantReconcilerAdapter) DeleteVariantIfUnchanged(r integrity.VariantSnapshot) error {
	return a.store.DeleteVariantIfUnchanged(a.ctx(), manifest.VariantRow{
		SourcePath:  r.SourcePath,
		VariantID:   r.VariantID,
		SidecarPath: r.SidecarPath,
		SizeBytes:   r.SizeBytes,
		CreatedAt:   r.CreatedAt,
	})
}

func (a *integrityVariantReconcilerAdapter) AdoptVariantSidecar(r integrity.VariantSnapshot, newSidecarPath string) error {
	return a.store.UpdateVariantSidecarPath(a.ctx(), r.SourcePath, r.VariantID, r.SidecarPath, newSidecarPath)
}

// integritySidecarListerAdapter implements integrity.SidecarLister on
// top of a manifest.Store for the forward-sweep sweeper. It projects
// the same snapshot the reverse sweep reads (integritySnapshotsFromRows)
// rather than bare paths: the sweeper's known set carries each row's
// CANONICAL path beside its recorded one, and the canonical path is
// computed from (source_path, variant_id).
type integritySidecarListerAdapter struct {
	store *manifest.Store
}

func (a *integritySidecarListerAdapter) AllVariants(ctx context.Context) ([]integrity.VariantSnapshot, error) {
	rows, err := a.store.AllVariants(ctx)
	if err != nil {
		return nil, err
	}
	return integritySnapshotsFromRows(rows), nil
}

// upscaleEnqueuerAdapter implements api.UpscaleEnqueuer on top
// of a transcode.Pool plus a manifest.Store + bridgefs.Resolver.
// Per-call work:
//  1. Resolve the library-relative path to abs via the canonical
//     resolver (handles single-root + multi-root layouts).
//  2. Fetch the Track row from the store to read source rate /
//     isDSD for eligibility.
//  3. Pick target rate via transcode.ResolveTargetRate; skip
//     when the source is already at/above it (returns
//     ErrUpscaleIneligible).
//  4. Construct a JobSpec, capture freshness from disk, hand to
//     the Pool. Translate transcode.ErrQueueFull → the api
//     package's ErrUpscaleQueueFull sentinel so the handler can
//     `errors.Is` cleanly without importing transcode.
type upscaleEnqueuerAdapter struct {
	pool     renditionQueue
	store    *manifest.Store
	resolver *bridgefs.Resolver
	cfg      *config.Config
	// outputDir resolves the CURRENT effective variants dir per call
	// (closure over the live config holder). A construction-time
	// string snapshot silently ignored hot variants-dir changes
	// (POST /api/upscale/variants-dir) until restart — new sidecars
	// kept landing on, and disk checks kept grading, the old path.
	outputDir func() string
	// soxInfo returns the cached ProbeSox snapshot, so the eligibility
	// gate can refuse a source this HOST cannot decode instead of
	// advertising it and failing the job later. Read through the same
	// 30 s-TTL cache the admin tile uses, so the two surfaces agree and
	// an enqueue costs no extra fork-exec. Nil-safe: an unwired closure
	// (direct-construction tests) skips the check, matching its
	// documented fail-open posture.
	soxInfo func() (transcode.SoxInfo, error)
	// dsdCaps returns the live DSD-render capability (the operator flag
	// folded with the ffmpeg probe). Nil-safe and fail-CLOSED: unwired
	// grants nothing, so a DSD source is refused exactly as before the
	// renditions existed.
	dsdCaps func() transcode.DSDRenderCaps
	// tempDir resolves the render scratch directory per call (empty =
	// the OS temp dir). Nil-safe.
	tempDir func() string
	// rescan asks for the directory of a file whose row is behind it to
	// be read again (sourceRescanner.request, with the path the file's row
	// records). Nil-safe: unwired, a refused file waits for the periodic
	// scan.
	rescan func(rel string)
	// diskFree probes a volume's free space for the pre-flight
	// (roomForRendition); nil is quietDiskFree. A seam, as the auto-optimize
	// sweeper's diskFree is.
	diskFree func(dir string) (int64, error)
	// sameVolume answers whether the variants directory and the render
	// scratch are on one volume, for the same pre-flight; nil is
	// transcode.SameVolume.
	sameVolume func(a, b string) (bool, error)
}

// renditionQueue is the one transcode.Pool method the adapter calls. It is
// an interface so a test can stand in for the pool and commit each job the
// way the pool does, without sox (rendition_stamp_test.go).
type renditionQueue interface {
	Enqueue(spec transcode.JobSpec) error
}

func (a *upscaleEnqueuerAdapter) caps() transcode.DSDRenderCaps {
	if a.dsdCaps == nil {
		return transcode.DSDRenderCaps{}
	}
	return a.dsdCaps()
}

func (a *upscaleEnqueuerAdapter) renderTempDir() string {
	if a.tempDir == nil {
		return ""
	}
	return a.tempDir()
}

// isDSDTrack reads the manifest's own DSD flag (nil = unknown = not DSD).
func isDSDTrack(track *manifest.Track) bool {
	return track.IsDSD != nil && *track.IsDSD
}

// soxCanDecode reports whether this host can decode absPath, through sox or
// through ffmpeg. Fail-open policy lives in transcode.DecodeCheck.
func (a *upscaleEnqueuerAdapter) soxCanDecode(absPath string) bool {
	return transcode.CanDecodeVia(a.soxInfo, absPath)
}

// resolveAndLookupTrack is the shared scaffolding for `EnqueueOne`
// and `EnqueueOptimize`: resolve abs path + look up the manifest
// Track row + filter DSD. Returns the typed error sentinels both
// callers map directly into their wire response. Kind-specific
// checks (rate/bits validation, eligibility predicate, target
// resolution) stay in each caller.
//
// Use Lookup (not Get): iOS hands in a path through
// `share.normalize(path:)` — lowercase + leading slash — while
// the manifest stores the FS-canonical case. LookupTrack does an
// exact-match fast path then falls back to LOWER() via the v3
// functional index. Per CLAUDE.md PR #126.
func (a *upscaleEnqueuerAdapter) resolveAndLookupTrack(libraryRelativePath string) (string, *manifest.Track, error) {
	abs, err := a.resolver.Resolve(libraryRelativePath)
	if err != nil {
		return "", nil, api.ErrUpscaleSourceMissing
	}
	track, err := a.store.LookupTrack(context.Background(), libraryRelativePath)
	if err != nil {
		// DB errors propagate so the handler logs the real cause
		// instead of silently enqueuing — the resumability check
		// below depends on the same store.
		return "", nil, fmt.Errorf("get track row: %w", err)
	}
	if track == nil {
		// File exists on disk but scanner hasn't reached it yet.
		// Silent reject (no remediation path beyond rescan).
		return "", nil, api.ErrUpscaleIneligible
	}
	// A WavPack or Monkey's Audio file is never a rendition's source, of
	// any kind (backlog B489): the bridge serves those as they are and
	// decodes nothing of theirs. Asked before the sox check below, which
	// fails open on an extension it does not map. The batch walks and the
	// coverage bars ask the same predicate (formatgate.Gated; the upscale
	// mirror's SQL twin, and the optimize and pcm allowlists, which name
	// neither format).
	if formatgate.Gated(track.Path) {
		return "", nil, api.ErrUpscaleIneligible
	}
	// A DSD source (DSF / DSDIFF) is no longer refused HERE: it is the
	// input of the two rendition kinds, and each caller decides — the
	// upscale path (EnqueueOne) refuses it outright, the optimize and pcm
	// paths gate it on the DSD-render caps (transcode.DSDRenderEligible).
	// Its decodability is the ffmpeg half of those caps, not a sox
	// question, so the decode check below is PCM-only. That is
	// LAYERING, not a second verdict: decodeRouteFor answers a DSD path
	// from the ffmpeg snapshot alone — the same snapshot the caps fold —
	// so the check would agree either way; skipping it keeps the DSD
	// refusal attributed to the caps gate and evaluates the route once.
	//
	// Refuse what this host cannot decode (transcode.DecodeCheck). It
	// answers the same question as the eligibility gates — "can the
	// pipeline actually process this?" — and every caller must get the
	// same answer.
	//
	// The case that motivated it is ALAC: lossless, so IsLossyCodec
	// doesn't exclude it; OptimizeEligible names "ALAC" outright; and
	// since PR #440 populated PCM geometry for M4A it has non-nil
	// SampleRate/BitsPerSample too. So it cleared every gate and reached
	// a sox with no MP4 demuxer — the client had already been told the
	// track was eligible (wand enabled on iOS) before the job failed.
	if !isDSDTrack(track) && !a.soxCanDecode(abs) {
		return "", nil, api.ErrUpscaleIneligible
	}
	return abs, track, nil
}

// finalizeAndEnqueue is the shared trailing scaffolding for the three
// enqueue entry points: stamp the source version, run the resumability
// check, hand to the pool, map pool errors. The kind-specific spec
// construction (target rate, bits, Kind field) stays in each caller;
// this function takes the prepared spec and the track row it came from.
//
// The spec records the version the ROW records, as every other writer's
// does, and a file that changed on disk after its row was written is not
// rendered: whichever version such a render recorded, the sweeper or the
// serve path would call it stale (rendition_stamp.go). It is refused with
// errSourceAheadOfRow, and its directory is queued for a rescan, so the
// next request finds the row current and renders.
//
// `errPoolClosedAsSourceMissing` chooses between the two documented
// `ErrPoolClosed` mappings:
//   - true → `api.ErrUpscaleSourceMissing` (upscale path; matches
//     CLAUDE.md PR #109's CodeRabbit nit — iOS UX wants the
//     "feature unavailable" framing).
//   - false → `fmt.Errorf("pool closed: %w", ...)` (optimize path;
//     Gemini bot review on PR #270 — wrap original sentinel so the
//     handler logs the real cause; optimize is invisible runtime
//     infrastructure with no user-facing toast).
func (a *upscaleEnqueuerAdapter) finalizeAndEnqueue(spec transcode.JobSpec, track *manifest.Track, errPoolClosedAsSourceMissing bool) error {
	info, err := os.Stat(spec.SourceAbsPath)
	if err != nil {
		return api.ErrUpscaleSourceMissing
	}
	spec.SourceMTimeNS, spec.SourceSize = track.ModTime.UnixNano(), track.Size
	if !transcode.SourceIsAtRow(info, spec.SourceMTimeNS, spec.SourceSize) {
		if a.rescan != nil {
			a.rescan(track.Path)
		}
		return errSourceAheadOfRow
	}
	existing, getVErr := a.store.LookupVariant(context.Background(), track.Path, spec.VariantID())
	if getVErr != nil {
		return fmt.Errorf("get variant row: %w", getVErr)
	}
	if existing != nil && existing.SourceMTimeNS == spec.SourceMTimeNS && existing.SourceSize == spec.SourceSize {
		return api.ErrUpscaleIneligible
	}
	if err := a.roomForRendition(spec); err != nil {
		return err
	}
	enqueueErr := a.pool.Enqueue(spec)
	switch {
	case errors.Is(enqueueErr, transcode.ErrQueueFull):
		return api.ErrUpscaleQueueFull
	case errors.Is(enqueueErr, transcode.ErrPoolClosed):
		if errPoolClosedAsSourceMissing {
			return api.ErrUpscaleSourceMissing
		}
		return fmt.Errorf("pool closed: %w", enqueueErr)
	case errors.Is(enqueueErr, transcode.ErrDuplicateInflight):
		// Already queued/running from a prior request — treat as accepted.
		return nil
	case enqueueErr != nil:
		return fmt.Errorf("enqueue: %w", enqueueErr)
	}
	return nil
}

// roomForRendition refuses a job whose volumes have no room for it, before it
// is queued: the variants volume for the projected rendition, and the temp
// volume for what the job holds there (two DSD Stage A scratches while the
// album survey runs, or a PCM job's gain-guard file). The batch and the
// auto-optimize sweep check before they queue too, through the same
// one-volume peak (`SharedVolumeHold` counts a batch's sidecars once).
// Where the two directories share a volume the peak is the survey's two
// scratches, or one scratch beside the rendition, whichever is larger —
// a PCM job holds its guard beside the rendition. A probe that cannot
// read a volume refuses too.
//
// Every refusal names a directory by its role, the variants dir or the
// scratch, never by its path: POST /v1/upscale logs it at Error or Warn and a
// stale download's re-render at Warn or Debug, and a log line names an
// operator's directory by its role (B604). The probes' own errors name no
// path (transcode's probeError).
func (a *upscaleEnqueuerAdapter) roomForRendition(spec transcode.JobSpec) error {
	projected := transcode.ProjectedSize(spec.SourceSize, spec.SourceSampleRate, spec.SourceBits,
		spec.TargetSampleRate, spec.TargetBits, transcode.DefaultCompressionFactor(spec.TargetBits))
	scratch := spec.TempVolumeBytes()
	if scratch <= 0 {
		return a.roomOn(spec.OutputDir, transcode.ProbeRoleVariants, projected)
	}
	scratchDir := transcode.RenderScratchDir(spec.TempDir)
	same := a.sameVolume
	if same == nil {
		same = transcode.SameVolume
	}
	shared, err := same(spec.OutputDir, scratchDir)
	if err != nil {
		return fmt.Errorf("check free space for the rendition: compare the %s's volume with the %s's: %w",
			transcode.ProbeRoleVariants, transcode.ProbeRoleScratch, err)
	}
	if shared {
		return a.roomOn(spec.OutputDir, transcode.ProbeRoleVariants,
			transcode.RenditionHoldOnOneVolume(projected, spec.RenderScratchBytes(), scratch))
	}
	if err := a.roomOn(spec.OutputDir, transcode.ProbeRoleVariants, projected); err != nil {
		return err
	}
	return a.roomOn(scratchDir, transcode.ProbeRoleScratch, scratch)
}

// roomOn answers whether dir's volume has room for need bytes and the
// safety margin: nil, api.ErrUpscaleNoRoom wrapping the numbers, or the
// probe's own failure, each naming dir by role (ProbeRoleVariants or
// ProbeRoleScratch). A need of 0 (a projection with an unknown factor)
// passes once the probe has read the volume.
func (a *upscaleEnqueuerAdapter) roomOn(dir, role string, need int64) error {
	free := a.diskFree
	if free == nil {
		free = quietDiskFree
	}
	have, err := free(dir)
	if err != nil {
		return fmt.Errorf("check free space for the rendition: the %s: %w", role, err)
	}
	if want := transcode.RequiredBytesWithMargin(need, transcode.DefaultDiskSafetyMargin); want > have {
		return fmt.Errorf("%w: %w", api.ErrUpscaleNoRoom, &transcode.InsufficientDiskSpaceError{
			ProjectedBytes: need, RequiredBytes: want, AvailableBytes: have, Dir: dir, Role: role,
		})
	}
	return nil
}

// quietDiskFree is transcode.AvailableDiskSpaceNearest without its warning
// about a missing directory: the on-demand pre-flight runs per request, and
// a variants directory or a render scratch nothing has written yet is missing
// on every request until the first render makes it. The sweep and the batch,
// which probe once a pass, keep the warning.
func quietDiskFree(dir string) (int64, error) {
	return transcode.AvailableDiskSpace(transcode.NearestExistingDir(dir))
}

// buildOptimizeSpec runs the optimize-kind eligibility gate against
// `track` and returns the JobSpec on accept, or a typed error on
// reject. Split out of `EnqueueOptimize` to keep that function's
// cognitive complexity below the repo gate. Pure path / DB-free.
//
// The gate is transcode.OptimizeEligibleFor: the PCM rule, OR the DSD
// rule under `caps` — a DSD source becomes the compact `optimized-dsd-`
// tier, with the render facts filled from its manifest row.
func buildOptimizeSpec(track *manifest.Track, absPath, outputDir, tempDir string, caps transcode.DSDRenderCaps) (transcode.JobSpec, error) {
	if track.SampleRate == nil || track.BitsPerSample == nil {
		return transcode.JobSpec{}, api.ErrUpscaleIneligible
	}
	sourceHz := int(*track.SampleRate)
	sourceBits := *track.BitsPerSample
	if !transcode.OptimizeEligibleFor(track.Path, track.Codec, sourceHz, sourceBits, isDSDTrack(track), track.Compression, caps) {
		return transcode.JobSpec{}, api.ErrUpscaleIneligible
	}
	target, err := transcode.ResolveTargetRateForOptimize(sourceHz)
	if err != nil {
		return transcode.JobSpec{}, fmt.Errorf("resolve optimize target rate: %w", err)
	}
	// `OptimizeEligibleFor` above is the authoritative gate; the
	// resolver always returns a real target now (does NOT re-evaluate
	// "is the source at the floor" — a 44.1/24 candidate flows
	// through with target=44.1k). Don't reintroduce a `target == 0`
	// skip (Gemini bot review on PR #270).
	return renditionSpec(track, absPath, outputDir, tempDir, sourceHz, sourceBits, target, 16, transcode.JobKindOptimize), nil
}

// buildPCMRenderSpec is buildOptimizeSpec's faithful-tier twin: the DSD
// gate only (transcode.PCMRenderEligible under `caps` — a non-DSD source
// is ineligible, which is the SINGLE-FILE refusal the batch walks
// deliberately do not make), the family's 4× base rate, 24 bits, kind
// pcm.
func buildPCMRenderSpec(track *manifest.Track, absPath, outputDir, tempDir string, caps transcode.DSDRenderCaps) (transcode.JobSpec, error) {
	if track.SampleRate == nil {
		return transcode.JobSpec{}, api.ErrUpscaleIneligible
	}
	sourceHz := int(*track.SampleRate)
	sourceBits := 0
	if track.BitsPerSample != nil {
		sourceBits = *track.BitsPerSample
	}
	if !transcode.PCMRenderEligible(track.Path, track.Codec, isDSDTrack(track), sourceHz, track.Compression, caps) {
		return transcode.JobSpec{}, api.ErrUpscaleIneligible
	}
	target, err := transcode.ResolveTargetRateForPCMRender(sourceHz)
	if err != nil {
		return transcode.JobSpec{}, fmt.Errorf("resolve pcm render target rate: %w", err)
	}
	return renditionSpec(track, absPath, outputDir, tempDir, sourceHz, sourceBits, target, 24, transcode.JobKindPCMRender), nil
}

// renditionSpec assembles the JobSpec of every on-demand rendition, whatever
// its kind. Channels, duration and the temp dir ride along for every source:
// a PCM job's -G file lands in that dir and is sized from the duration, and a
// DSD job's Stage A scratch does too. The DSD flag and compression stay on a
// DSD source. The nominal DSD rate is SourceSampleRate already.
//
// Don't build one by hand in an enqueuer. EnqueueOne did, without those three,
// so an upscale's -G file went to the system's temp dir and nothing asked
// whether it had room there (backlog B1866).
//
// `SourceLibraryRel` is the manifest's canonical-case path, NOT the iOS-shaped
// input. The variant insert hits a `FOREIGN KEY (source_path) REFERENCES
// tracks(path)` constraint on the case-sensitive PRIMARY KEY; passing the
// lowercase iOS shape through to UpsertVariant makes the FK fail at write
// time. Per CLAUDE.md PR #126.
func renditionSpec(track *manifest.Track, absPath, outputDir, tempDir string, sourceHz, sourceBits, targetRate, targetBits int, kind transcode.JobKind) transcode.JobSpec {
	spec := transcode.JobSpec{
		SourceAbsPath:    absPath,
		SourceLibraryRel: track.Path,
		SourceSampleRate: sourceHz,
		SourceBits:       sourceBits,
		TargetSampleRate: targetRate,
		TargetBits:       targetBits,
		Quality:          transcode.QualityVeryHigh,
		OutputDir:        outputDir,
		TempDir:          tempDir,
		Kind:             kind,
	}
	if track.Channels != nil {
		spec.SourceChannels = *track.Channels
	}
	if track.Duration != nil {
		spec.SourceDurationSec = *track.Duration
	}
	if isDSDTrack(track) {
		spec.SourceIsDSD = true
		spec.SourceCompression = track.Compression
	}
	return spec
}

// EnqueueOptimize is the CarPlay-targeted parallel of EnqueueOne.
// Downsamples hi-res PCM sources to 16-bit / 44.1k or 48k
// (family-preserving — see transcode.TargetRateForOptimize). Reuses
// the same Pool, same `track_variants` table, same resumability
// gate via spec.VariantID() (kind-aware). The only shape
// differences vs. upscale: eligibility predicate
// (transcode.OptimizeEligible — PCM-hi-res only), target-rate
// resolver (ResolveTargetRateForOptimize), TargetBits fixed to 16,
// and Kind: transcode.JobKindOptimize on the JobSpec.
//
// Same error taxonomy as EnqueueOne so the handler's switch arm
// doesn't have to discriminate.
func (a *upscaleEnqueuerAdapter) EnqueueOptimize(libraryRelativePath string) error {
	return a.enqueueOptimize(libraryRelativePath, false)
}

// enqueueOptimize is EnqueueOptimize on the lane `background` picks
// (transcode.JobSpec.Background): a client's request takes the foreground
// one, a stale download's re-render the background one (enqueueKind).
func (a *upscaleEnqueuerAdapter) enqueueOptimize(libraryRelativePath string, background bool) error {
	abs, track, err := a.resolveAndLookupTrack(libraryRelativePath)
	if err != nil {
		return err
	}
	spec, err := buildOptimizeSpec(track, abs, a.outputDir(), a.renderTempDir(), a.caps())
	if err != nil {
		return err
	}
	spec.Background = background
	return a.finalizeAndEnqueue(spec, track, false)
}

// EnqueuePCMRender is the faithful DSD rendition's per-track entry point
// (`pcm-v2-<176400|192000>-24`). Same scaffolding, error taxonomy and
// resumability gate as EnqueueOptimize; the only shape differences are
// the gate (transcode.PCMRenderEligible — a non-DSD source is refused
// with the typed ineligible error), the target resolver and the bits.
func (a *upscaleEnqueuerAdapter) EnqueuePCMRender(libraryRelativePath string) error {
	return a.enqueuePCMRender(libraryRelativePath, false)
}

// enqueuePCMRender is EnqueuePCMRender on the lane `background` picks, as
// enqueueOptimize is EnqueueOptimize.
func (a *upscaleEnqueuerAdapter) enqueuePCMRender(libraryRelativePath string, background bool) error {
	abs, track, err := a.resolveAndLookupTrack(libraryRelativePath)
	if err != nil {
		return err
	}
	spec, err := buildPCMRenderSpec(track, abs, a.outputDir(), a.renderTempDir(), a.caps())
	if err != nil {
		return err
	}
	spec.Background = background
	return a.finalizeAndEnqueue(spec, track, false)
}

// enqueueKind is the entry point a client's request for kind reaches
// (POST /v1/upscale routes on the same three), for the file whose track row
// records libraryRelativePath, on the BACKGROUND lane. A stale download's
// re-render goes through it (staleRerender), so it renders what such a
// request would, under the same refusals; and on the lane the auto-optimize
// sweep's renders take, since nobody waits on it (the download that asked
// has already played the source), so a library retagged at once cannot
// queue its renditions ahead of a request a client does wait on (a CarPlay
// plug-in). An upscale takes that lane whatever its flag.
func (a *upscaleEnqueuerAdapter) enqueueKind(kind transcode.JobKind, libraryRelativePath string) error {
	switch kind {
	case transcode.JobKindOptimize:
		return a.enqueueOptimize(libraryRelativePath, true)
	case transcode.JobKindPCMRender:
		return a.enqueuePCMRender(libraryRelativePath, true)
	default:
		return a.EnqueueOne(libraryRelativePath)
	}
}

// albumMateSpec is the album-level gain's albumgain.SpecFor: the spec that
// measures an album-mate's true peak on the rendering job's profile. It is
// built the way an on-demand request builds one — the same lookup, the same
// tier gate, so a mate this bridge could not render is not measured either —
// under the job's own tier, quality and directories.
//
// Source facts come from the TRACK ROW, as every writer stamps them
// (rendition_stamp.go): a peak is judged fresh against the row
// (manifest.FreshDSDPeaks), so a live stat would make the measurement of a
// file the scanner has not caught up with read as stale on every render
// until it does. Unlike a render, a measurement of such a file is not
// refused: it measures the bytes on disk, which are what an album-mate's
// render uses the figure for, and the row's next version re-measures it.
func (a *upscaleEnqueuerAdapter) albumMateSpec(_ context.Context, path string, like transcode.JobSpec) (transcode.JobSpec, error) {
	abs, track, err := a.resolveAndLookupTrack(path)
	if err != nil {
		return transcode.JobSpec{}, albumMateSpecErr(err)
	}
	var spec transcode.JobSpec
	if like.Kind == transcode.JobKindPCMRender {
		spec, err = buildPCMRenderSpec(track, abs, like.OutputDir, like.TempDir, a.caps())
	} else {
		spec, err = buildOptimizeSpec(track, abs, like.OutputDir, like.TempDir, a.caps())
	}
	if err != nil {
		return transcode.JobSpec{}, albumMateSpecErr(err)
	}
	spec.Quality = like.Quality
	spec.SourceMTimeNS = track.ModTime.UnixNano()
	spec.SourceSize = track.Size
	return spec, nil
}

// albumMateSpecErr marks an album-mate this bridge would not render (no
// track row, or a source its rendition gate refuses: api.ErrUpscaleIneligible)
// as albumgain.ErrMateIneligible, so the survey leaves it out of the album.
// Any other error (a store read, a path that does not resolve) passes as it
// is, which the survey takes as transient (backlog B215): a mate whose file
// is gone keeps its row until a scan reaps it, and the album waits for that.
func albumMateSpecErr(err error) error {
	if errors.Is(err, api.ErrUpscaleIneligible) {
		return fmt.Errorf("%w: %w", albumgain.ErrMateIneligible, err)
	}
	return err
}

// wireAlbumGain gives the pool the album-level gain: every DSD render it
// runs — on-demand, batch or swept — shares its boost with its album (the
// pool injects the resolver when a job runs), and an album-mate without a
// recorded peak is measured with the spec an on-demand request would build
// (albumMateSpec). Only a DSD job consults it, so a PCM-only bridge pays
// nothing. The caller keeps the resolver to invalidate its album index when
// a scan lands. TestAlbumGainEndToEnd_RealToolchain runs exactly this.
func wireAlbumGain(pool *transcode.Pool, store *manifest.Store, enqueuer *upscaleEnqueuerAdapter) (*albumgain.Resolver, error) {
	r, err := albumgain.New(albumgain.Config{Catalog: store, Peaks: store, SpecFor: enqueuer.albumMateSpec})
	if err != nil {
		return nil, err
	}
	pool.SetAlbumGainer(r)
	return r, nil
}

func (a *upscaleEnqueuerAdapter) EnqueueOne(libraryRelativePath string) error {
	abs, track, err := a.resolveAndLookupTrack(libraryRelativePath)
	if err != nil {
		return err
	}
	// DSD is never UPSCALED — it is not a PCM source. The renditions are
	// the optimize / pcm kinds, which take it through their own gates.
	if isDSDTrack(track) {
		return api.ErrUpscaleIneligible
	}
	// Lossy sources are never upscaled (PROTOCOL.md documents the
	// gate as "PCM"; upscaling decoded lossy audio adds no fidelity).
	// Mirrors Coordinator.Submit's batch walk — single source of
	// truth in manifest.IsLossyCodec.
	if manifest.IsLossyCodec(track.Codec) {
		return api.ErrUpscaleIneligible
	}
	if track.SampleRate == nil {
		return api.ErrUpscaleIneligible
	}
	sourceHz := int(*track.SampleRate)
	// SourceBits feeds the live worker grid's signal chain only; nil → 0
	// (unknown). Upscale targets a fixed bit depth, so a missing source
	// bit depth is not an eligibility concern.
	srcBits := 0
	if track.BitsPerSample != nil {
		srcBits = *track.BitsPerSample
	}
	// Resolve the target from the LIVE operator-controlled setting in
	// scan_state (GetUpscaleTarget) — the same source the batch path
	// (upscaleBatchCoordinatorAdapter.Submit) and the admin Inspector
	// PATCH use. Reading a.cfg here froze the boot-time YAML target:
	// admin target edits go to the DB via SetUpscaleTarget and NEVER
	// touch the copy-on-write config, so the per-track POST /v1/upscale
	// path kept converting to the stale bootstrap rate/bits after any
	// runtime change (the sibling outputDir field was made a live closure
	// for this same staleness class). Fall back to the bridge.yaml
	// bootstrap value when the DB target is unset — startup seeds it, so
	// this is a belt-and-braces path. Passing the resolved integer rate
	// as a string keeps ResolveTargetRate's "never downsample /
	// already-at-target → skip" semantics intact.
	rateSetting := a.cfg.Upscale.EffectiveTargetRate()
	targetBits := a.cfg.Upscale.EffectiveTargetBits()
	if liveRate, liveBits, gErr := a.store.GetUpscaleTarget(context.Background()); gErr == nil {
		rateSetting = strconv.Itoa(liveRate)
		targetBits = liveBits
	} else if !errors.Is(gErr, manifest.ErrUpscaleTargetUnset) {
		// ErrUpscaleTargetUnset is the fresh-DB "never seeded" case → fall
		// through to the bridge.yaml bootstrap default (startup seeds
		// scan_state). Any OTHER error is a real store fault — and the
		// imminent LookupVariant in finalizeAndEnqueue reads the same
		// store and would hit it too — so propagate it (matching the
		// adapter's LookupTrack/LookupVariant DB-error propagation) rather
		// than silently converting at the stale bootstrap target. Gemini
		// medium on PR #524.
		return fmt.Errorf("get live upscale target: %w", gErr)
	}
	target, err := transcode.ResolveTargetRate(rateSetting, sourceHz)
	if err != nil {
		return fmt.Errorf("resolve target rate: %w", err)
	}
	if target == 0 {
		return api.ErrUpscaleIneligible
	}
	// The kind stays empty, which means an upscale: the rendition's name, the
	// queue's lane and the live switch (renditionGates.admits) all read it
	// so. transcode.JobKindUpscale would show in the console's list of
	// running jobs, which names no kind for an upscale, a batch's included.
	spec := renditionSpec(track, abs, a.outputDir(), a.renderTempDir(), sourceHz, srcBits, target, targetBits, "")
	return a.finalizeAndEnqueue(spec, track, true)
}

// upscaleBatchCoordinatorAdapter implements api.BatchCoordinator
// over a *transcode.Coordinator. Translates between the two
// packages' equivalent value types (SubmitResult, ThroughputSnapshot,
// UpscaleBatchRow → BatchSubmitResult, BatchThroughput, BatchRow)
// and injects the bridge-wired `outputDir` so the api package
// stays free of that concern. Mirrors the upscaleEnqueuerAdapter
// shape.
type upscaleBatchCoordinatorAdapter struct {
	coord *transcode.Coordinator
	store *manifest.Store
	// outputDir resolves the CURRENT effective variants dir per call
	// — see upscaleEnqueuerAdapter.outputDir for the hot-reload
	// rationale.
	outputDir func() string
}

// translateApiSubmitResult is the shared result/error translator
// used by both Submit and SubmitOptimize on the api-side adapter.
// Translates transcode's typed disk-space error into the api
// package's mirror, and copies the success-result fields field-
// for-field (the two value types intentionally don't share a
// definition so the api package stays free of internal/transcode).
// Extracted to dedup the result-copy boilerplate after the
// optimize-batch surface landed on PR #276.
func translateApiSubmitResult(res *transcode.SubmitResult, err error) (api.BatchSubmitResult, error) {
	if err != nil {
		var dskErr *transcode.InsufficientDiskSpaceError
		if errors.As(err, &dskErr) {
			return api.BatchSubmitResult{}, &api.BatchInsufficientDiskSpace{
				ProjectedBytes: dskErr.ProjectedBytes,
				RequiredBytes:  dskErr.RequiredBytes,
				AvailableBytes: dskErr.AvailableBytes,
			}
		}
		return api.BatchSubmitResult{}, err
	}
	return api.BatchSubmitResult{
		BatchID:            res.BatchID.String(),
		Path:               res.Path,
		TargetRate:         res.TargetRate,
		TargetBits:         res.TargetBits,
		TotalFiles:         res.TotalFiles,
		AlreadyCovered:     res.AlreadyCovered,
		ProjectedSizeBytes: res.ProjectedSizeBytes,
		AvailableBytes:     res.AvailableBytes,
		EnqueuedCount:      res.EnqueuedCount,
	}, nil
}

func (a *upscaleBatchCoordinatorAdapter) Submit(ctx context.Context, libraryRelPath string, targetRate, targetBits int) (api.BatchSubmitResult, error) {
	// Resolve the active target from scan_state when the caller
	// didn't override. Coordinator.Submit validates the resolved
	// values and returns an error on out-of-range.
	if targetRate == 0 || targetBits == 0 {
		rate, bits, err := a.store.GetUpscaleTarget(ctx)
		if err == nil {
			if targetRate == 0 {
				targetRate = rate
			}
			if targetBits == 0 {
				targetBits = bits
			}
		}
	}
	res, err := a.coord.Submit(ctx, libraryRelPath, targetRate, targetBits, a.outputDir())
	return translateApiSubmitResult(res, err)
}

func (a *upscaleBatchCoordinatorAdapter) SubmitOptimize(ctx context.Context, libraryRelPath string) (api.BatchSubmitResult, error) {
	res, err := a.coord.SubmitOptimize(ctx, libraryRelPath, a.outputDir())
	return translateApiSubmitResult(res, err)
}

func (a *upscaleBatchCoordinatorAdapter) SubmitPCMRender(ctx context.Context, libraryRelPath string) (api.BatchSubmitResult, error) {
	res, err := a.coord.SubmitPCMRender(ctx, libraryRelPath, a.outputDir())
	return translateApiSubmitResult(res, err)
}

func (a *upscaleBatchCoordinatorAdapter) Cancel(id uuid.UUID) error {
	return a.coord.Cancel(id)
}

func (a *upscaleBatchCoordinatorAdapter) ListBatches(limit int) ([]api.BatchRow, error) {
	rows, err := a.store.ListUpscaleBatches(context.Background(), limit)
	if err != nil {
		return nil, err
	}
	out := make([]api.BatchRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, api.BatchRow{
			ID:             r.ID.String(),
			Path:           r.Path,
			TargetRate:     r.TargetRate,
			TargetBits:     r.TargetBits,
			Status:         r.Status,
			TotalFiles:     r.TotalFiles,
			ProcessedFiles: r.ProcessedFiles,
			FailedFiles:    r.FailedFiles,
			SkippedFiles:   r.SkippedFiles,
			Error:          r.Error,
			CreatedAt:      r.CreatedAt,
			UpdatedAt:      r.UpdatedAt,
			Kind:           r.Kind,
		})
	}
	return out, nil
}

func (a *upscaleBatchCoordinatorAdapter) Throughput() api.BatchThroughput {
	t := a.coord.Throughput()
	return api.BatchThroughput{
		JobsPerHour: t.JobsPerHour,
		EtaSeconds:  t.EtaSeconds,
		Samples:     t.Samples,
	}
}

// adminBatchCoordinatorAdapter implements admin.AdminBatchCoordinator
// over a *transcode.Coordinator. Translates between the two
// packages' equivalent value types so the admin package stays free
// of internal/transcode (mirrors UpscaleEnqueuer / UpscaleStats).
//
// Built on every bridge, because the coordinator is (the "Constructed
// UNCONDITIONALLY" block in runServe), so its presence gates nothing: a
// submit through it is refused by admin.Deps.UpscaleActive, the live
// predicate /v1 reads, before the adapter is reached.
type adminBatchCoordinatorAdapter struct {
	coord *transcode.Coordinator
	store *manifest.Store
	// outputDir resolves the CURRENT effective variants dir per call
	// — see upscaleEnqueuerAdapter.outputDir for the hot-reload
	// rationale.
	outputDir func() string
}

// translateAdminSubmitResult mirrors translateApiSubmitResult for
// the admin-side adapter; same dedup pattern, different target
// value types (admin.AdminBatchSubmitResult / AdminBatchInsufficient-
// DiskSpace can't share with api's because the admin package
// intentionally doesn't import internal/api). The console's answer
// carries one thing more, what ended the batch (truncatedWord).
func translateAdminSubmitResult(res *transcode.SubmitResult, err error) (admin.AdminBatchSubmitResult, error) {
	if err != nil {
		var dskErr *transcode.InsufficientDiskSpaceError
		if errors.As(err, &dskErr) {
			return admin.AdminBatchSubmitResult{}, &admin.AdminBatchInsufficientDiskSpace{
				ProjectedBytes: dskErr.ProjectedBytes,
				RequiredBytes:  dskErr.RequiredBytes,
				AvailableBytes: dskErr.AvailableBytes,
			}
		}
		return admin.AdminBatchSubmitResult{}, err
	}
	return admin.AdminBatchSubmitResult{
		BatchID:            res.BatchID.String(),
		Path:               res.Path,
		TargetRate:         res.TargetRate,
		TargetBits:         res.TargetBits,
		TotalFiles:         res.TotalFiles,
		AlreadyCovered:     res.AlreadyCovered,
		ProjectedSizeBytes: res.ProjectedSizeBytes,
		AvailableBytes:     res.AvailableBytes,
		EnqueuedCount:      res.EnqueuedCount,
		Truncated:          truncatedWord(res.Truncated),
	}, nil
}

// truncatedWord is what the console is told ended a batch before its last
// track, "" where nothing did. Only a full queue says to wait for room: anything
// else, a closed pool above all, is "stopped".
func truncatedWord(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, transcode.ErrQueueFull):
		return "queue_full"
	default:
		return "stopped"
	}
}

func (a *adminBatchCoordinatorAdapter) Submit(ctx context.Context, libraryRelPath string, targetRate, targetBits int) (admin.AdminBatchSubmitResult, error) {
	targetRate, targetBits = a.resolveTarget(ctx, targetRate, targetBits)
	res, err := a.coord.Submit(ctx, libraryRelPath, targetRate, targetBits, a.outputDir())
	return translateAdminSubmitResult(res, err)
}

func (a *adminBatchCoordinatorAdapter) SubmitOptimize(ctx context.Context, libraryRelPath string) (admin.AdminBatchSubmitResult, error) {
	res, err := a.coord.SubmitOptimize(ctx, libraryRelPath, a.outputDir())
	return translateAdminSubmitResult(res, err)
}

func (a *adminBatchCoordinatorAdapter) SubmitPCMRender(ctx context.Context, libraryRelPath string) (admin.AdminBatchSubmitResult, error) {
	res, err := a.coord.SubmitPCMRender(ctx, libraryRelPath, a.outputDir())
	return translateAdminSubmitResult(res, err)
}

func (a *adminBatchCoordinatorAdapter) SubmitPCMRenderPaths(ctx context.Context, label string, paths []string) (admin.AdminBatchSubmitResult, error) {
	res, err := a.coord.SubmitPCMRenderPaths(ctx, label, paths, a.outputDir())
	return translateAdminSubmitResult(res, err)
}

func (a *adminBatchCoordinatorAdapter) SubmitPaths(ctx context.Context, label string, paths []string, targetRate, targetBits int) (admin.AdminBatchSubmitResult, error) {
	targetRate, targetBits = a.resolveTarget(ctx, targetRate, targetBits)
	res, err := a.coord.SubmitPaths(ctx, label, paths, targetRate, targetBits, a.outputDir())
	return translateAdminSubmitResult(res, err)
}

func (a *adminBatchCoordinatorAdapter) SubmitOptimizePaths(ctx context.Context, label string, paths []string) (admin.AdminBatchSubmitResult, error) {
	res, err := a.coord.SubmitOptimizePaths(ctx, label, paths, a.outputDir())
	return translateAdminSubmitResult(res, err)
}

// resolveTarget fills an unset rate / bits from the DB-backed admin
// Settings, leaving a caller-supplied value alone. A lookup failure is
// deliberately swallowed: the Coordinator validates the target and
// returns a precise error, which is a better message than one invented
// here from a scan_state read.
func (a *adminBatchCoordinatorAdapter) resolveTarget(ctx context.Context, targetRate, targetBits int) (int, int) {
	if targetRate != 0 && targetBits != 0 {
		return targetRate, targetBits
	}
	if rate, bits, err := a.store.GetUpscaleTarget(ctx); err == nil {
		if targetRate == 0 {
			targetRate = rate
		}
		if targetBits == 0 {
			targetBits = bits
		}
	}
	return targetRate, targetBits
}

func (a *adminBatchCoordinatorAdapter) Cancel(idHex string) error {
	id, err := uuid.Parse(idHex)
	if err != nil {
		return fmt.Errorf("parse batch id %q: %w", idHex, err)
	}
	return a.coord.Cancel(id)
}

func (a *adminBatchCoordinatorAdapter) ListBatches(limit int) ([]admin.AdminBatchRow, error) {
	rows, err := a.store.ListUpscaleBatches(context.Background(), limit)
	if err != nil {
		return nil, err
	}
	out := make([]admin.AdminBatchRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, admin.AdminBatchRow{
			ID:             r.ID.String(),
			Path:           r.Path,
			TargetRate:     r.TargetRate,
			TargetBits:     r.TargetBits,
			Status:         r.Status,
			TotalFiles:     r.TotalFiles,
			ProcessedFiles: r.ProcessedFiles,
			FailedFiles:    r.FailedFiles,
			SkippedFiles:   r.SkippedFiles,
			Error:          r.Error,
			Kind:           r.Kind,
			// time.Time encoded as RFC 3339 — avoids JS Number
			// precision loss on int64 ns values > 2^53. The
			// iOS-facing api.BatchRow keeps int64 ns because Swift
			// handles Int64 natively. Per Gemini high on PR #202.
			CreatedAt: time.Unix(0, r.CreatedAt).UTC(),
			UpdatedAt: time.Unix(0, r.UpdatedAt).UTC(),
		})
	}
	return out, nil
}

// adminVariantDeleterAdapter implements admin.AdminVariantDeleter
// over the api.Server's `RunVariantDelete` method. Translates
// between the two packages' equivalent request / response types so
// the admin package stays free of internal/api (mirrors
// `adminBatchCoordinatorAdapter` / UpscaleStats decoupling), AND so
// the destructive list/unlink/DB-delete/SSE loop has exactly one
// implementation regardless of caller (admin console vs. iOS app
// vs. direct curl). The shared loop is what guarantees the
// `upscale.deleted` SSE event fans out identically across all
// three surfaces — paired clients reconcile their local state
// regardless of origin.
//
// Nil-safe at construction: when `apiSrv` is nil (a test harness)
// the admin Deps field is set to nil, and the admin handler's
// `s.deps.VariantDeleter == nil` short-circuit surfaces 503. The
// adapter itself never panics on a nil server.
//
// In serve it is wired whatever `upscale.enabled` says, and that is
// deliberate: it calls RunVariantDelete, which checks only that a
// deleter is wired, not the upscale flag the /v1 handler checks, so an
// operator who switched upscaling off can still reclaim the disk.
type adminVariantDeleterAdapter struct {
	apiSrv *api.Server
}

func (a *adminVariantDeleterAdapter) Delete(ctx context.Context, req admin.AdminVariantDeleteRequest) (admin.AdminVariantDeleteResponse, error) {
	if a == nil || a.apiSrv == nil {
		return admin.AdminVariantDeleteResponse{}, admin.ErrAdminVariantDeleterUnavailable
	}
	apiReq := api.VariantDeleteRequest{
		All:    req.All,
		Prefix: req.Prefix,
		Path:   req.Path,
		Paths:  req.Paths,
		Kind:   req.Kind,
	}
	resp, err := a.apiSrv.RunVariantDelete(ctx, apiReq)
	if err != nil {
		if errors.Is(err, api.ErrVariantDeleteUnavailable) {
			// Translate the api package's sentinel to the admin
			// package's sentinel so the admin handler can match
			// without importing internal/api.
			return admin.AdminVariantDeleteResponse{}, admin.ErrAdminVariantDeleterUnavailable
		}
		return admin.AdminVariantDeleteResponse{}, err
	}
	return admin.AdminVariantDeleteResponse{
		DeletedCount: resp.DeletedCount,
		FreedBytes:   resp.FreedBytes,
		DeletedPaths: resp.DeletedPaths,
	}, nil
}

func (a *adminBatchCoordinatorAdapter) Throughput() admin.AdminBatchThroughput {
	t := a.coord.Throughput()
	return admin.AdminBatchThroughput{
		JobsPerHour: t.JobsPerHour,
		EtaSeconds:  t.EtaSeconds,
		Samples:     t.Samples,
	}
}

// upscaleStatsAdapter implements api.UpscaleStatsProvider. Mirrors
// the admin /api/upscale/stats handler's data sources field-for-
// field so the operator's Settings tile and a paired iOS client see
// the same numbers.
//
// Two closures rather than a captured `*transcode.Pool`: the pool
// lives for the whole process (always constructed, never stopped),
// while whether the feature is ON moves with the live gate. `enabled`
// is that gate, the closure /v1/health's `upscaleEnabled` reads (the
// flag AND a usable sox), evaluated per snapshot so `enabled` and the
// `pool` payload move together and agree with health. It read the flag
// alone until 2026-09-28, so a bridge with no sox answered `enabled:
// true` beside `soxAvailable: false` while health said off.
//
// `soxAvailable` comes from soxPrecheck, runServe's soxCache.precheck: the
// one TTL-cached probe the gate behind `enabled` reads, so the two answer
// from the same probe. Each adapter kept a 30 s cache of its own over
// `transcode.PrecheckSox` until 2026-09-28, so `enabled` and
// `soxAvailable` could disagree for up to 30 s after sox was installed or
// removed, and each cache cost a fork of its own every 30 s it was polled.
// The per-poll cost gemini-code-assist flagged on PR #111 is the shared
// cache's to cap (TestServeReadsSoxThroughTheSharedProbe).
type upscaleStatsAdapter struct {
	pool        func() *transcode.Pool
	enabled     func() bool
	soxPrecheck func() error
	store       *manifest.Store
}

func (a *upscaleStatsAdapter) UpscaleStatsSnapshot(ctx context.Context) (api.UpscaleStats, error) {
	var snap api.UpscaleStats
	if a.enabled() {
		if p := a.pool(); p != nil {
			s := p.Stats()
			snap.Pool = &api.UpscalePoolStats{
				Workers:  s.Workers,
				QueueCap: s.QueueCap,
				QueueLen: s.QueueLen,
				Inflight: s.Inflight,
				Enqueued: s.Enqueued,
				Done:     s.Done,
				Failed:   s.Failed,
			}
		}
	}
	snap.Enabled = (snap.Pool != nil)
	snap.SoxAvailable = precheckPassed(a.soxPrecheck)
	if a.store != nil {
		count, bytes, err := a.store.CountVariants(ctx)
		if err != nil {
			// Two failure shapes get different treatment
			// (Gemini HIGH on PR #218):
			//
			//   - ctx-cancellation (handler 2s timeout fired,
			//     SSE publisher 2s timeout fired, or the caller
			//     disconnected) — return the error so the
			//     handler can emit a 5xx promptly. iOS treats
			//     5xx as "feature status unknown" (same UX
			//     the pre-PR-218 silent-zero produced).
			//
			//   - Genuine SQL faults (disk full, corruption,
			//     migration mid-flight) — keep the legacy
			//     degrade-and-log policy: log + return live
			//     counters with zero cachedVariants. Operators
			//     check logs; iOS shows "feature off". This
			//     mirrors the admin tile's PR #110 contract.
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return snap, err
			}
			logger.Warn("upscale stats: count variants", "err", err)
		} else {
			snap.CachedVariants = count
			snap.CachedBytes = bytes
		}
	}
	return snap, nil
}

// precheckPassed is a stats DTO's optional `soxAvailable`: whether the
// precheck passes, read now, or nil when none is wired.
func precheckPassed(precheck func() error) *bool {
	if precheck == nil {
		return nil
	}
	ok := precheck() == nil
	return &ok
}

// analysisStatsAdapter implements api.AnalysisStatsProvider. Mirrors
// upscaleStatsAdapter, minus the pool: `Enabled` is the live analysis
// gate itself (the flag AND a usable sox), Pool stays nil, counts come
// from CountAnalysis, and `soxAvailable` from soxPrecheck, the shared
// probe that gate reads, as the upscale adapter's does.
type analysisStatsAdapter struct {
	enabled     func() bool
	soxPrecheck func() error
	store       *manifest.Store
}

func (a *analysisStatsAdapter) AnalysisStatsSnapshot(ctx context.Context) (api.AnalysisStats, error) {
	var snap api.AnalysisStats
	snap.Enabled = a.enabled()
	snap.SoxAvailable = precheckPassed(a.soxPrecheck)
	if a.store != nil {
		count, bytes, err := a.store.CountAnalysis(ctx)
		if err != nil {
			// Same two-shape treatment as upscaleStatsAdapter: ctx
			// cancellation/timeout surfaces as a 5xx; genuine SQL
			// faults degrade to logged + zero counts.
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return snap, err
			}
			logger.Warn("analysis stats: count analysis", "err", err)
		} else {
			snap.CachedWaveforms = count
			snap.CachedBytes = bytes
		}
	}
	return snap, nil
}

// soxToolchainCache memoizes one transcode.ProbeSox result for adminSoxTTL
// so the admin Settings page (which probes sox on every load) doesn't
// fork-exec sox per request. Both the availability closure (precheck, the
// admin.Deps.UpscalePrecheck contract) and the FLAC closure
// (admin.Deps.UpscaleSoxFLAC) read the SAME snapshot, so wiring both costs
// at most one probe per TTL window.
//
// Two rules since backlog B142, both because a probe that does not answer
// is no verdict ("could not see is not not there"):
//   - Only the first snapshot waits for a probe. Once there is a verdict, a
//     snapshot after the TTL answers from it at once and starts ONE probe in
//     the background, which replaces the verdict when it answers. The probe
//     ran on the request path under the lock until then: the first
//     /v1/health, manifest page, stats read or SSE tick after the TTL waited
//     for `sox --help`, up to its 2 s, and every concurrent one behind it.
//   - A probe that times out (transcode.ErrSoxProbeTimeout) keeps the last
//     verdict a probe answered, and says so once per run of timeouts. Cached
//     as "no sox" for the TTL, it closed the live upscale and analysis gates,
//     said `upscaleEnabled: false` and stripped every track's variants from
//     the manifests for 30 s, on a host whose sox was only slow to start. A
//     sox that is not on PATH, or one that runs and fails, is still the
//     verdict the moment its probe answers. With no verdict yet, a timeout
//     is the verdict, as before: the gates stay closed until a probe answers.
type soxToolchainCache struct {
	mu   sync.Mutex
	at   time.Time
	info transcode.SoxInfo
	err  error
	// answered: the verdict above came from a probe that answered (any
	// result but a timeout), so a timeout keeps it.
	answered bool
	// timeoutSaid: this run of timeouts has been logged.
	timeoutSaid bool
	// refreshing is closed when the running probe has landed; nil when no
	// probe runs.
	refreshing chan struct{}
	// probe answers in place of transcode.ProbeSox when set: serveOpts'
	// soxProbe, which only the boot tests give.
	probe func(context.Context) (transcode.SoxInfo, error)
}

const adminSoxTTL = 30 * time.Second

func (c *soxToolchainCache) snapshot() (transcode.SoxInfo, error) {
	c.mu.Lock()
	if c.at.IsZero() {
		// No verdict yet: wait for the one probe, starting it if none runs.
		done := c.startProbeLocked()
		c.mu.Unlock()
		<-done
		c.mu.Lock()
	} else if time.Since(c.at) >= adminSoxTTL {
		c.startProbeLocked()
	}
	info, err := c.info, c.err
	c.mu.Unlock()
	return info, err
}

// startProbeLocked starts the background probe unless one runs, and returns
// the channel closed when it lands. c.mu is held.
func (c *soxToolchainCache) startProbeLocked() chan struct{} {
	if c.refreshing == nil {
		c.refreshing = make(chan struct{})
		go c.refresh(c.refreshing)
	}
	return c.refreshing
}

// refresh runs one probe and records its answer (snapshot's rules).
func (c *soxToolchainCache) refresh(done chan struct{}) {
	var info transcode.SoxInfo
	var err error
	if c.probe != nil {
		info, err = c.probe(context.Background())
	} else {
		info, err = transcode.ProbeSox(context.Background())
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	defer close(done)
	c.refreshing = nil
	c.at = time.Now()
	if errors.Is(err, transcode.ErrSoxProbeTimeout) && c.answered {
		if !c.timeoutSaid {
			c.timeoutSaid = true
			logger.Warn("sox probe: `sox --help` did not answer in time, so the last answer stands until one does",
				"soxAvailable", c.err == nil, "err", err)
		}
		return
	}
	c.info, c.err = info, err
	c.answered = !errors.Is(err, transcode.ErrSoxProbeTimeout)
	if c.answered {
		c.timeoutSaid = false
	}
}

// precheck satisfies admin.Deps.UpscalePrecheck (nil == sox runnable).
func (c *soxToolchainCache) precheck() error {
	_, err := c.snapshot()
	return err
}

// flac satisfies admin.Deps.UpscaleSoxFLAC. known is false when the probe
// errored or `sox --help` couldn't be parsed — the admin then omits the
// FLAC field rather than asserting a guess.
func (c *soxToolchainCache) flac() (hasFLAC, known bool) {
	info, err := c.snapshot()
	if err != nil {
		return false, false
	}
	return info.HasFLAC, info.FormatsKnown
}

// fingerprintToolchainCache is the lazily-probed, TTL-cached fpcalc
// availability check, mirroring soxToolchainCache.
//
// LAZY because the probe is a fork-exec and the feature is off by
// default: running it at boot would charge every bridge for a capability
// almost none of them use. CACHED because the sweeper, the enricher's
// acoustic gate and the admin Jobs card all consult it, and an uncached
// probe would fork once per consult.
//
// hasKey is a parameter rather than a captured value because the API key
// is itself a hot setting — an operator can paste one in and the answer
// has to change without a restart. It is not part of the cache key: the
// fpcalc probe does not depend on it, so the cached probe is reused and
// only the key half is re-evaluated.
type fingerprintToolchainCache struct {
	mu  sync.Mutex
	at  time.Time
	err error
	// Two flags, not one. The feature is hot now, so an operator can fix
	// one prerequisite and immediately hit the other — register a key,
	// then discover fpcalc is missing, or install fpcalc and discover
	// there is no key. A single flag would permanently suppress whichever
	// warning came second, for the lifetime of the process, at exactly
	// the moment it became the useful one.
	loggedProbeErr bool
	loggedNoKey    bool
	stderr         io.Writer
}

const fingerprintToolchainTTL = 30 * time.Second

// ready reports whether acoustic fingerprinting can actually run, and the
// bounded degraded-reason key when it cannot.
//
// The reason is one of a closed set of keys ("fpcalc_missing" or
// "no_api_key", "" when ready; fingerprintGates answers "enrichment_off"
// ahead of this probe) that the admin Jobs card renders its remediation
// copy from, the same bounded-key discipline as the enricher's skip
// reasons. Both prerequisites are checked here rather than at
// config-validation time: Validate() is a pure predicate, and a host with
// BRIDGE_FINGERPRINT_ENABLED set but no key still has to boot. The verdict
// is always "inactive", never "disabling": every consumer reads it live, so
// fixing the prerequisite starts the feature with no restart.
func (c *fingerprintToolchainCache) ready(hasKey bool) (bool, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.at.IsZero() || time.Since(c.at) >= fingerprintToolchainTTL {
		_, c.err = acoustid.Probe(context.Background())
		c.at = time.Now()
	}
	if c.err != nil {
		// Logged ONCE per process, not per probe: this is consulted on
		// every sweep and every Jobs-card render, so an unconditional
		// line would be the 12-per-minute spam the M-SEARCH suppression
		// exists to prevent.
		if !c.loggedProbeErr && c.stderr != nil {
			c.loggedProbeErr = true
			fmt.Fprintf(c.stderr, "fingerprint: enabled but fpcalc is not available — feature inactive: %v\n", c.err)
		}
		return false, "fpcalc_missing"
	}
	if !hasKey {
		if !c.loggedNoKey && c.stderr != nil {
			c.loggedNoKey = true
			fmt.Fprint(c.stderr, "fingerprint: enabled but no AcoustID API key is configured — feature inactive.\n"+
				"  Register a free application key at https://acoustid.org/new-application,\n"+
				"  then set ACOUSTID_API_KEY (preferred) or fingerprint.apiKey in bridge.yaml.\n")
		}
		return false, "no_api_key"
	}
	return true, ""
}

// updateInfoAdapter bridges *updater.Updater to api.UpdaterStatus +
// admin's read-side without coupling those packages to the updater
// type. Trivial; lives here at the wiring point so the api / admin
// packages stay agnostic of where their update info comes from.
//
// dataDir + binaryPath are needed for the install path so the
// adapter can construct InstallOptions on each call without making
// the admin package aware of either. canInstall is captured at
// construction time from runtime.GOOS so the dashboard can gate the
// Install button on platform support.
type updateInfoAdapter struct {
	u          *updater.Updater
	sessions   *updater.Tracker
	dataDir    string
	binaryPath string
	canInstall bool
	// configPath is the settings file serve loaded: a console install
	// checks the candidate against it, and a version held back for
	// refusing it is held only while it is unchanged.
	configPath string
	// restoreBackup is the console's rollback's restore
	// (InstallOptions.RestoreBackup): nil, updater.RollbackBinary, but in a
	// boot test (serveOpts.restoreBackup).
	restoreBackup func(dst, backupExt string) error
}

func (a updateInfoAdapter) UpdateInfo() api.UpdateInfo {
	s := a.u.Status()
	return api.UpdateInfo{
		LatestVersion:    s.LatestVersion,
		UpdateAvailable:  s.UpdateAvailable,
		ReleaseNotesURL:  s.ReleaseNotesURL,
		MinClientVersion: version.MinClientVersion,
		ChecksOff:        !s.CheckEnabled,
	}
}

func (a updateInfoAdapter) Status() admin.UpdateStatus {
	s := a.u.Status()
	m := a.readMarker()
	canRollback, rollbackRefusal := a.rollback(m)
	probation, probationLevel := a.probation(m)
	return admin.UpdateStatus{
		CurrentVersion:   s.CurrentVersion,
		LatestVersion:    s.LatestVersion,
		UpdateAvailable:  s.UpdateAvailable,
		ReleaseNotesURL:  s.ReleaseNotesURL,
		Channel:          s.Channel,
		LastCheck:        timePtrIfSet(s.LastCheck),
		LastError:        s.LastError,
		MinClientVersion: version.MinClientVersion,
		CanInstall:       a.canInstall,
		CanRollback:      canRollback,
		RollbackRefusal:  rollbackRefusal,
		Probation:        probation,
		ProbationLevel:   probationLevel,
		DeferredReason:   a.deferredReason(s),
		RejectedVersion:  m.st.RejectedVersion,
		RejectedReason:   m.st.RejectedReason,
		CheckEnabled:     s.CheckEnabled,
	}
}

// probation is the Updates panel's Probation row, from the marker read m
// (backlog B660): updater.ProbationStatus's words for the running start,
// which is this serve and takes itself off the count, and the row's level,
// graded on the starts before it (the second round: until then on the count
// with this start in it, so two starts that crashed read as the failure the
// third makes); nothing where no install of the running version awaits its
// confirmation, or where the marker cannot be read (the Rollback row says
// that).
func (a updateInfoAdapter) probation(m markerRead) (says, level string) {
	if m.err != nil {
		return "", ""
	}
	p := updater.ProbationStatus(m.st, version.ServerVersion, true)
	switch p.ThisStartLevel {
	case updater.ProbationOK:
		return p.ThisStart, "ok"
	case updater.ProbationWarn:
		return p.ThisStart, "warn"
	case updater.ProbationFail:
		return p.ThisStart, "fail"
	}
	return "", ""
}

// deferredReason is the Updates panel's "Held update" line: the
// auto-installer's reason from its last cycle in this process, or else the
// reason recorded with a version held back for refusing this bridge's
// settings or predating their check (updater.HeldBack), which holds across
// restarts and whether or not auto-install is on, read from the marker the
// gate reads, so the two cannot disagree. An operator's rollback is left to
// the auto-installer's wording, as it was.
func (a updateInfoAdapter) deferredReason(s updater.Status) string {
	if s.DeferredReason != "" || !s.UpdateAvailable {
		return s.DeferredReason
	}
	if hold := updater.HeldBack(a.dataDir, a.configPath, s.LatestVersion); hold.Recorded {
		return hold.Reason
	}
	return ""
}

// markerRead is one read of the install marker for the Updates panel: the
// marker, or the error LoadState answered for it.
type markerRead struct {
	st  updater.State
	err error
}

// readMarker reads the install marker once for each status the panel is
// sent, and both the release held back on this host and why (a rollback
// leaves no reason), which explain a bridge that reports an available
// update and never installs it, and the rollback the panel offers, are of
// that one read (backlog B707), so the two cannot disagree. It is the
// marker the auto-install gate and the rollback consult, read without its
// lock: a read for display decides nothing, and the rollback decides again
// under the lock. Per call, on the updates frame's 30 s cadence. A marker
// that cannot be read holds no release back here, and refuses the rollback.
func (a updateInfoAdapter) readMarker() markerRead {
	if a.dataDir == "" {
		return markerRead{}
	}
	st, err := updater.LoadState(a.dataDir)
	return markerRead{st: st, err: err}
}

// rollback is what the Updates panel offers of the backup beside the binary,
// from the marker read m: Roll back where the console's rollback would put
// the backup back (Updater.Rollback), and where the backup is there and that
// rollback would refuse, on the binary or on the marker, why, in the
// rollback's own words, which name no path (updater.RollbackRefusalAt: the
// recovery latch, backlog B898, then RollbackRefusalOn); with no backup,
// nothing, and no reason. Since B692 and B705 the rollback refuses once a
// version other than the backup's has opened the data dir, so a Roll back
// offered from the backup alone showed, and then answered 409 (backlog B707).
func (a updateInfoAdapter) rollback(m markerRead) (can bool, refusal string) {
	if !a.backupPresent() {
		return false, ""
	}
	if why := updater.RollbackRefusalAt(m.st, m.err, a.binaryPath); why != "" {
		return false, why
	}
	return true, ""
}

// backupPresent reports whether the installer's backup of the previous
// binary is present. RollbackBinary renames "<binary>.bak" over the live
// path, so the presence of that file IS the rollback's precondition on
// disk — deriving it any other way (a flag in update-state.json, say)
// would let the two disagree after a manual cleanup.
//
// Conservative on a stat error: an unreadable path means we cannot
// promise a rollback would work, and offering one we can't honour is the
// failure the panel's canRollback exists to prevent.
func (a updateInfoAdapter) backupPresent() bool {
	if a.binaryPath == "" {
		return false
	}
	fi, err := os.Stat(a.binaryPath + ".bak")
	return err == nil && !fi.IsDir()
}

// CheckNow is the console's Check now: the status as it stands after the
// check, and the updater's refusal while update checks are off, or of a
// check they stopped, as admin.ErrUpdateChecksOff (backlog B761).
func (a updateInfoAdapter) CheckNow(ctx context.Context) (admin.UpdateStatus, error) {
	_, err := a.u.CheckNow(ctx)
	return a.Status(), mapUpdaterError(err, updaterInstall)
}

func (a updateInfoAdapter) Install(ctx context.Context, force bool) (admin.UpdateStatus, error) {
	st, err := a.u.Install(ctx, updater.InstallOptions{
		DataDir:    a.dataDir,
		BinaryPath: a.binaryPath,
		Force:      force,
		Sessions:   a.sessions,
		ConfigPath: a.configPath,
	})
	logUpdaterFailure(updaterInstall, err)
	// The marker as the install left it, read once, as Status reads it.
	m := a.readMarker()
	canRollback, rollbackRefusal := a.rollback(m)
	probation, probationLevel := a.probation(m)
	// The same field set Status() returns, deliberately. Install used to drop
	// CanRollback, DeferredReason and RejectedVersion — so when an install was
	// DEFERRED (playback sessions in flight, st.DeferredReason =
	// "sessions_active") the console got an empty reason and showed the
	// operator nothing until an asynchronous status refresh happened to land.
	// The reason is the whole point of a deferral.
	return admin.UpdateStatus{
		CurrentVersion:   st.CurrentVersion,
		LatestVersion:    st.LatestVersion,
		UpdateAvailable:  st.UpdateAvailable,
		ReleaseNotesURL:  st.ReleaseNotesURL,
		Channel:          st.Channel,
		LastCheck:        timePtrIfSet(st.LastCheck),
		LastError:        st.LastError,
		MinClientVersion: version.MinClientVersion,
		CanInstall:       a.canInstall,
		CanRollback:      canRollback,
		RollbackRefusal:  rollbackRefusal,
		Probation:        probation,
		ProbationLevel:   probationLevel,
		DeferredReason:   a.deferredReason(st),
		RejectedVersion:  m.st.RejectedVersion,
		RejectedReason:   m.st.RejectedReason,
		InstallWarning:   st.InstallWarning,
		CheckEnabled:     st.CheckEnabled,
	}, mapUpdaterError(err, updaterInstall)
}

func (a updateInfoAdapter) Rollback(ctx context.Context, force bool) error {
	err := a.u.Rollback(ctx, updater.InstallOptions{
		DataDir:       a.dataDir,
		BinaryPath:    a.binaryPath,
		Force:         force,
		Sessions:      a.sessions,
		RestoreBackup: a.restoreBackup,
	})
	logUpdaterFailure(updaterRollback, err)
	return mapUpdaterError(err, updaterRollback)
}

// updaterAction is what the console asked of the updater, for the words of an
// answer that differ between an install and a rollback.
type updaterAction bool

const (
	updaterInstall  updaterAction = false
	updaterRollback updaterAction = true
)

// logUpdaterFailure logs an install's or a rollback's failure of backlog
// B898's three classes whole, at Error, where the bridge's own files may be
// named: the console's answer carries fixed words alone (mapUpdaterError).
func logUpdaterFailure(act updaterAction, err error) {
	if !errors.Is(err, updater.ErrBinaryMissing) && !errors.Is(err, updater.ErrMarkerNotRestored) &&
		!errors.Is(err, updater.ErrBinaryInUse) {
		return
	}
	what := "install"
	if act == updaterRollback {
		what = "rollback"
	}
	logger.Error("the console's "+what+" failed", "err", err)
}

// mapUpdaterError translates internal/updater's typed sentinel
// errors to the admin-package equivalents so handlers_api.go's
// classifyUpdateError can switch on errors.Is without importing
// internal/updater. The original error message is preserved as the
// %w child so the operator-facing detail still threads through, but
// for backlog B898's three classes, which come first in their
// precedence (a binary not on disk, a marker not put back, a hold
// that ended an install or a rollback act asked for) and are answered
// in fixed words that name no path (updaterWords).
//
// New sentinel pairings land here as the Phase C / future work
// expands the install error surface.
func mapUpdaterError(err error, act updaterAction) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, updater.ErrBinaryMissing):
		return detailError{sentinel: admin.ErrUpdateBinaryMissing, msg: updaterWords(err, act)}
	case errors.Is(err, updater.ErrMarkerNotRestored):
		return detailError{sentinel: admin.ErrUpdateMarkerNotRestored, msg: updaterWords(err, act)}
	case errors.Is(err, updater.ErrBinaryInUse):
		return detailError{sentinel: admin.ErrUpdateBinaryInUse, msg: updaterWords(err, act)}
	case errors.Is(err, updater.ErrNoUpdate):
		return fmt.Errorf(errWrapDetailFormat, admin.ErrUpdateNoUpdate, err.Error())
	case errors.Is(err, updater.ErrActiveSessions):
		return fmt.Errorf(errWrapDetailFormat, admin.ErrUpdateActiveSessions, err.Error())
	case errors.Is(err, updater.ErrInstallInFlight):
		return fmt.Errorf(errWrapDetailFormat, admin.ErrUpdateInstallInFlight, err.Error())
	case errors.Is(err, updater.ErrInstallPendingRestart):
		return fmt.Errorf(errWrapDetailFormat, admin.ErrUpdatePendingRestart, err.Error())
	case errors.Is(err, updater.ErrInstallNotSupported):
		return fmt.Errorf(errWrapDetailFormat, admin.ErrUpdateNotSupported, err.Error())
	case errors.Is(err, updater.ErrPathNotWritable):
		return fmt.Errorf(errWrapDetailFormat, admin.ErrUpdatePathNotWritable, err.Error())
	case errors.Is(err, updater.ErrConfigRefused):
		// The updater's sentence says it whole: the version, that it
		// refuses the settings, and each reason by line.
		return detailError{sentinel: admin.ErrUpdateConfigRefused, msg: err.Error()}
	case errors.Is(err, updater.ErrConfigCheckFailed):
		return fmt.Errorf(errWrapDetailFormat, admin.ErrUpdateConfigCheckFailed,
			strings.TrimPrefix(err.Error(), updater.ErrConfigCheckFailed.Error()+": "))
	case errors.Is(err, updater.ErrMarkerLockUnavailable):
		// The updater's sentence says what was not done and why, naming no
		// path (backlog B692).
		return detailError{sentinel: admin.ErrUpdateMarkerLocked, msg: err.Error()}
	case errors.Is(err, updater.ErrRollbackRefused):
		return detailError{sentinel: admin.ErrUpdateRollbackRefused, msg: err.Error()}
	case errors.Is(err, updater.ErrUpdateChecksOff):
		// The updater's sentence says what was refused or stopped, and
		// that nothing was asked or installed (backlog B761).
		return detailError{sentinel: admin.ErrUpdateChecksOff, msg: err.Error()}
	default:
		return err
	}
}

// updaterWords is what the console says of err, one of backlog B898's three
// classes, for an install or a rollback (act), in that precedence: a binary
// not on disk (the latch's refusal, or what a failed put-back left), a marker
// not put back, and a hold that ended it with the binary in place, which says
// how long it was waited for where it was. No path, no error's text: the log
// has the error whole (logUpdaterFailure).
func updaterWords(err error, act updaterAction) string {
	did, done, of := "installed", "nothing is installed or rolled back", "update"
	if act == updaterRollback {
		did, of = "rolled back", "rollback"
	}
	var swapErr *updater.SwapError
	isSwap := errors.As(err, &swapErr)
	switch {
	case errors.Is(err, updater.ErrBinaryMissing) && isSwap && swapErr.Outcome == updater.BinaryMissing:
		return fmt.Sprintf("The bridge's program file is not on disk: the %s moved it aside and could not put it back. "+
			"The bridge goes on running until it stops, but cannot start again until the file is back, and %s until then. "+
			"The bridge log names the one rename that puts it back.", of, done)
	case errors.Is(err, updater.ErrBinaryMissing):
		return "The bridge's program file is not on disk, so " + done + " until it is back: the bridge log names the rename " +
			"that puts it back."
	case errors.Is(err, updater.ErrMarkerNotRestored):
		return fmt.Sprintf("Nothing was %s and the bridge's program file is as it was, but the install marker could not be "+
			"put back as it was read: the bridge log says why. Check the data dir's disk; the next start leaves the backup "+
			"as it is.", did)
	}
	held := fmt.Sprintf("Windows reported a file of the %s in use by another program, most likely a virus scanner", of)
	if isSwap && swapErr.Waited > 0 {
		held += fmt.Sprintf(", for %s seconds", strconv.FormatFloat(swapErr.Waited.Seconds(), 'f', -1, 64))
	}
	if isSwap && swapErr.Outcome == updater.PutBack {
		held += ", so the running version was put back and nothing was " + did
		if act == updaterInstall {
			held += "; the backup of the version before it was replaced in the attempt"
		}
		return held + "."
	}
	return held + ", so nothing was " + did + ": try again in a minute."
}

// detailError is an admin sentinel with a message of its own: the console
// classifies it by the sentinel (errors.Is) and shows the message alone.
type detailError struct {
	sentinel error
	msg      string
}

func (e detailError) Error() string { return e.msg }

func (e detailError) Unwrap() error { return e.sentinel }

// artworkDirBridge lets cmd/bridge expose the enricher's cache dir to
// internal/api without importing internal/enrich from there.
type artworkDirBridge string

func (a artworkDirBridge) ArtworkCacheDir() string { return string(a) }

// shutdownGrace is how long we wait for in-flight requests to drain before
// forcing the listener closed.
const shutdownGrace = 5 * time.Second

// backupShutdownWait is how long shutdown waits for the backup ticker after
// the shared writer grace would have given up. A startup snapshot's VACUUM
// INTO keeps its output file open until the statement returns, and the last
// pages of that copy read no interrupt, so a cancel can leave the file open
// for longer than shutdownGrace. The other writers keep the short grace;
// this one is the file a serve test's TempDir then cannot delete on Windows
// (backlog B309).
const backupShutdownWait = 45 * time.Second

// maybeRollbackOnBoot consults <dataDir>/update-state.json and acts
// on whatever the previous install attempt's outcome was:
//
//   - a boot of the version installed, however late it comes (backlog
//     B705): nothing, and no lock asked for. The install is on probation
//     (backlog B660): this runs before anything listens, so a version
//     match proves only that the binary started; the start that has
//     answered as ready and stayed up confirms it (serve_probation.go,
//     updater.ConfirmInstall), and bridge.bak stays until the boot after
//     that. Until B660 this stamped installedAt, and a version that
//     crashed after this point had its .bak removed by its own next start.
//   - boot after the confirmation: delete bridge.bak, and clear the marker
//     once it is gone; a removal that fails leaves the marker for the next
//     boot.
//   - first boot after a FAILED install (we're not at TargetVersion):
//     restore bridge.bak and clear the marker. Service manager will
//     then respawn into the restored old binary on next exit.
//   - a rollback's record still under way (the early rollback's or the
//     crash rollback's, of an install a start stopped before the backup was
//     back, or an operator's that the process's end stopped before or after
//     its rename: backlog B692's round 2): put the install back on
//     probation when its version boots (its settings loaded, and a crash
//     rollback's record was asked first, before the admission, so the
//     rollback is over), and clear the install, keeping the hold and the
//     veto, when the backup's version does.
//   - everything else: no-op.
//
// Each clear keeps a hold recorded beside the install, a veto of a
// version's store migrations, and, where it leaves bridge.bak, the record
// that a version other than the backup's opened the data dir, which an
// operator's rollback refuses on (updater.ClearInstall; backlog B705).
// Failures here are logged but non-fatal — a botched rollback still
// lets the server start up; the operator can recover manually.
//
// All of it runs holding the install marker's lock (updater.LockState), from
// the marker's read through the decision, every write and the backup's
// rename or removal (backlog B613's round 4), so that no store open that
// migrates (a `bridge doctor`, a scan) records or migrates in between: it is
// taken inside the data dir's lock, once the store's open has let its ladder
// go, as the documented order has it, and let go when this returns. A lock
// that cannot be held, for any reason (another holder past the wait, no lock
// to give, a filesystem that keeps none, a failure, serve's stop), leaves the
// marker and both binaries as they are, said on one line: the boot after it
// asks again.
//
// A restore that left no binary at its path returns its error, which
// matches updater.ErrBinaryMissing, the vetoed marker kept, and serve ends
// the start (backlog B898). opts gives the restore and the backup's
// version's ask and bound (serveOpts.restoreBackup, probeVersion,
// backupProbeBound), production's where unset.
func maybeRollbackOnBoot(ctx context.Context, stderr io.Writer, dataDir, binaryPath string, opts serveOpts) error {
	return bootHousekeepingWith(ctx, stderr, dataDir, binaryPath, version.ServerVersion,
		bootSeams{restore: opts.restoreBackup, probeVersion: opts.probeVersion, probeBound: backupProbeBound(opts)})
}

// bootHousekeeping is maybeRollbackOnBoot as the boot of version current,
// which puts the backup back through restore (nil is updater.RollbackBinary)
// once the backup has said its version within probeBound: a test runs it as
// the version a rollback put back, or holds it in its restore. It returns
// why it left the marker as it is, where it did for a reason of its own: the
// install marker's lock it could not hold, an interrupted rollback's record
// it would not confirm, a stop, or a restore that left no binary.
func bootHousekeeping(ctx context.Context, stderr io.Writer, dataDir, binaryPath, current string,
	restore func(dst, suffix string) error, probeBound time.Duration) error {
	return bootHousekeepingWith(ctx, stderr, dataDir, binaryPath, current, bootSeams{restore: restore, probeBound: probeBound})
}

// bootSeams are what the boot's housekeeping calls that a test stands in for,
// production's where unset: restore puts the backup back
// (updater.RollbackBinary), remove takes it away after a confirmed install
// (updater.RemoveBackup), probeVersion asks the backup its version
// (updater.ProbeVersionWithin) within probeBound, and now reads the clock the
// housekeeping decides by (time.Now). answered, nil in production, hears what
// backupNotPrevious answered as it returns, before anything is decided on it:
// a test parks the housekeeping there while it stops it (backlog B951).
type bootSeams struct {
	restore, remove func(dst, suffix string) error
	probeVersion    func(ctx context.Context, binary string, within time.Duration) (string, error)
	probeBound      time.Duration
	now             func() time.Time
	answered        func(why string, unanswered error)
}

// bootHousekeepingWith is bootHousekeeping through seams: a test removes the
// backup through a removal that fails, as one can on Windows.
func bootHousekeepingWith(ctx context.Context, stderr io.Writer, dataDir, binaryPath, current string, seams bootSeams) error {
	restore, remove := seams.restore, seams.remove
	if restore == nil {
		restore = updater.RollbackBinary
	}
	if remove == nil {
		remove = updater.RemoveBackup
	}
	now := seams.now
	if now == nil {
		now = time.Now
	}
	// A marker that asks nothing of this boot asks for no lock: a filesystem
	// that keeps none, or a lock another process holds, costs a boot with
	// nothing to do no wait and no line. An install of this version on
	// probation is one (backlog B660). What a boot acts on is read again
	// under the lock, and decided there.
	if st, err := updater.LoadState(dataDir); err == nil {
		if action := updater.DecideBootAction(st, current, now().UTC()); action == updater.BootNoop || action == updater.BootInstallProbation {
			return nil
		}
	}
	lock, err := updater.LockState(ctx, dataDir)
	if err == nil && !lock.Held() {
		err = fmt.Errorf("the data dir's filesystem keeps no locks (%s), so nothing would keep a store's migration out", fsutil.ErrorWithoutPath(lock.Unheld()))
	}
	if err != nil {
		fmt.Fprintf(stderr, "updater: not acting on the install marker at this start, since its lock cannot be held (%v): "+
			"the install is left as it is, for a later start\n", err)
		return err
	}
	defer lock.Release()
	st, err := updater.LoadState(dataDir)
	if err != nil {
		fmt.Fprintf(stderr, "updater: load state: %s\n", fsutil.ErrorWithoutPath(err))
		return nil
	}
	action := updater.DecideBootAction(st, current, now().UTC())
	switch action {
	case updater.BootNoop, updater.BootInstallProbation:
		// The install of this version on probation, however long after its
		// install (backlog B705): nothing to write here, since this runs
		// before anything listens (backlog B660). The start that answers and
		// stays up confirms it, and .bak stays until the boot after that.
		return nil
	case updater.BootCleanupBak:
		// The boot after the install's confirmation (a start that answered
		// and stayed up, backlog B660): clean up. Every clear here
		// keeps a hold recorded beside the install (updater.ClearInstall): it
		// is about another version and the settings (backlog B613). A removal
		// that fails leaves the marker as it is (backlog B705): the backup is
		// still there, the marker's record that the version installed opened
		// the data dir is what refuses an operator's rollback of it, and the
		// next boot tries the removal again. Once the backup is gone the
		// record has nothing left to guard, and goes with the install.
		if err := remove(binaryPath, ".bak"); err != nil {
			fmt.Fprintf(stderr, "updater: remove .bak: %v; the install marker is left as it is, for the next start to remove it\n", err)
			return nil
		}
		st.DataDirOpenedBy = ""
		if err := updater.ClearInstall(dataDir, st); err != nil {
			fmt.Fprintf(stderr, "updater: clear state: %v\n", err)
		}
	case updater.BootInstallFailed:
		// New binary didn't come up at the expected version.
		// Restore the previous binary and clear the marker so the
		// next exit (planned or via service-manager respawn) lands
		// us back on the old version.
		//
		// Unless a version other than the backup's has opened the data
		// dir under this marker (disarmEarlyRollback): this boot runs past
		// the store's migrations, and putting the backup back would be a
		// downgrade past what that version wrote (backlog B613). Said, and
		// the install cleared, as for a restore that failed, its record of
		// the data dir kept beside the backup left where it is
		// (updater.ClearInstall), so an operator's rollback of that backup
		// refuses for the same reason (backlog B705).
		if st.DataDirOpenedBy != "" {
			fmt.Fprintf(stderr, "updater: install of %s did not reach the expected version (running %s); not rolling back to %s.bak, "+
				"since %s has opened the data dir and its store may hold changes %s does not know: put the backup back by hand if that is safe\n",
				st.TargetVersion, current, binaryPath, st.DataDirOpenedBy, st.PreviousVersion)
			if err := updater.ClearInstall(dataDir, st); err != nil {
				fmt.Fprintf(stderr, "updater: clear state: %v\n", err)
			}
			return nil
		}
		// The backup first (backlog B898): a regular file whose version names
		// the install's PreviousVersion, as the early and crash rollbacks ask
		// it. A marker left armed over a swap that moved nothing, its disarm
		// not written, has an older backup beside the binary that runs, and
		// putting that back would be a downgrade by two versions. A backup
		// that is not there or is no regular file, or that says another
		// version, is left where it is, and the install cleared as one never
		// swapped. A stop while it answers or once it has answered, and a
		// backup that did not say its version (backlog B898FU) or could not
		// be inspected (a lookup that failed otherwise than finding nothing
		// there: its round 2), which shows neither, leave the marker as it
		// was read, nothing written or renamed, as those rollbacks leave their
		// install and a restore refused for a hold keeps it below, for the
		// next start to ask again: the window bounds the keep, a start past it
		// clearing the install as abandoned (BootClearAbandoned). Until then
		// swapAwaitingRestart refuses an install of the target as waiting for
		// its restart, which a restart does not end while the backup does not
		// answer: the line says so, and when the window ends (backlog B898FU's
		// round 3), or, where it ended while the backup was asked, that it has
		// (backlog B951).
		why, unanswered := backupNotPrevious(ctx, binaryPath+".bak", st.PreviousVersion, seams)
		if seams.answered != nil {
			seams.answered(why, unanswered)
		}
		// Serve's stop, asked again whatever the backup answered and before
		// anything is written (backlog B951): the probe's last look at the
		// context comes before its answer is read, so a stop that landed after
		// it, the backup's version said, went on to the veto's write and the
		// restore during serve's stop. What is left is the moment between
		// this look and that write, which holds no wait.
		if err := ctx.Err(); err != nil {
			fmt.Fprintf(stderr, "updater: stopped as the backup said its version; the install is left as it is, for a later start\n")
			return err
		}
		if why != "" || unanswered != nil {
			if unanswered != nil {
				// The decision read the clock before the backup was asked, and
				// the ask can outlast the window (backlog B951): asked again, a
				// window that has ended is said so, and nothing is promised
				// past its end.
				if updater.DecideBootAction(st, current, now().UTC()) == updater.BootClearAbandoned {
					fmt.Fprintf(stderr, "updater: install of %s did not reach the expected version (running %s); not rolling back to %s.bak "+
						"at this start, since the backup did not say its version: %v; the install's marker is kept by this start, but its window "+
						"ended at %s while the backup was asked: the next start of %s clears the install as abandoned, without asking the "+
						"backup, and leaves the backup where it is\n",
						st.TargetVersion, current, binaryPath, unanswered, st.AttemptedAt.Add(updater.RecencyWindow()).UTC().Format(time.RFC3339),
						current)
					return nil
				}
				fmt.Fprintf(stderr, "updater: install of %s did not reach the expected version (running %s); not rolling back to %s.bak "+
					"at this start, since the backup did not say its version: %v; the install's marker is kept, for the next start to ask again; "+
					"until the backup says its version or the window ends at %s, an install of %s is refused as waiting for its restart, "+
					"and a restart only asks the backup again\n",
					st.TargetVersion, current, binaryPath, unanswered, st.AttemptedAt.Add(updater.RecencyWindow()).UTC().Format(time.RFC3339),
					st.TargetVersion)
				return nil
			}
			fmt.Fprintf(stderr, "updater: install of %s did not reach the expected version (running %s); not rolling back to %s.bak, "+
				"since %s: it is left where it is\n", st.TargetVersion, current, binaryPath, why)
			if err := updater.ClearInstall(dataDir, st); err != nil {
				fmt.Fprintf(stderr, "updater: clear state: %v\n", err)
			}
			return nil
		}
		// The veto of the install's version's store migrations first,
		// durably, then the rename (round 4): a command of that version may be
		// running from its image, its store open waiting for this lock, and
		// must find its migrations refused once the backup is back, however
		// this start ends after the rename. A veto that cannot be recorded
		// leaves the install as it is.
		vetoed := st
		vetoed.MigrationVeto = st.TargetVersion
		if err := updater.SaveState(dataDir, vetoed); err != nil {
			fmt.Fprintf(stderr, "updater: install of %s did not reach the expected version (running %s); not rolling back to %s.bak, "+
				"since the veto of %s's store migrations could not be recorded (%v), and a command of it could migrate the store past the backup\n",
				st.TargetVersion, current, binaryPath, st.TargetVersion, err)
			return nil
		}
		fmt.Fprintf(stderr, "updater: install of %s did not reach the expected version (running %s); rolling back to .bak\n",
			st.TargetVersion, current)
		if err := restore(binaryPath, ".bak"); err != nil {
			// The vetoed marker stays where nothing was put back for another
			// process's hold or for the rollback's deadline (backlog B898), for
			// the next start to ask again within the window, and where no
			// binary is left, which ends the start; any other failure clears
			// the install, as before.
			switch {
			case errors.Is(err, updater.ErrBinaryMissing):
				fmt.Fprintf(stderr, "updater: rollback failed, and the bridge's program file is not at its path: %v; the install's marker "+
					"is kept: %s\n", err, binaryMissing(err))
				return err
			case errors.Is(err, updater.ErrBinaryInUse), errors.Is(err, updater.ErrDeadlinePassed):
				fmt.Fprintf(stderr, "updater: rollback failed: %v; the install's marker is kept, for the next start to ask again\n", err)
				return nil
			}
			fmt.Fprintf(stderr, "updater: rollback failed: %v (manual recovery needed at %s)\n",
				err, binaryPath)
		}
		if err := updater.ClearInstall(dataDir, vetoed); err != nil {
			fmt.Fprintf(stderr, "updater: clear state: %v\n", err)
		}
	case updater.BootClearNotSwapped:
		// The marker was armed but the install never reached its first
		// destructive step (killed during the Windows SCM stop, say), so
		// .bak predates the binary we're running — restoring it would
		// downgrade the host rather than roll it back. Clear only.
		fmt.Fprintf(stderr, "updater: install of %s never reached the binary swap; leaving %s.bak alone\n",
			st.TargetVersion, binaryPath)
		if err := updater.ClearInstall(dataDir, st); err != nil {
			fmt.Fprintf(stderr, "updater: clear state: %v\n", err)
		}
	case updater.BootClearAbandoned:
		// Marker is older than the recency window and this boot is not
		// of the install's version, whose own boot puts it on probation at
		// any age (backlog B705) — no restore so long after, just clean up,
		// keeping the record of the data dir beside the backup left where
		// it is (updater.ClearInstall).
		if err := updater.ClearInstall(dataDir, st); err != nil {
			fmt.Fprintf(stderr, "updater: clear abandoned state: %v\n", err)
		}
	case updater.BootRollbackOvertaken:
		// A rollback's record of an install of this version, left by a start
		// stopped before the backup was back (the early rollback's, or the
		// crash rollback's that this start's own recoverCrashedInstall did not
		// finish, its checks no longer holding), or by an operator's rollback
		// stopped before its rename (B692's round 2), and this boot got past
		// its settings: the rollback will not be finished (the boot's
		// admission recorded that this version opened the data dir), and the
		// install goes back on probation, however old the record (backlog
		// B660; confirmed here until B660), its count kept, since it has not
		// been confirmed. .bak stays until it is. Only on that record (round
		// 4): a record no admission of this version wrote is left as it is.
		resumed, err := updater.ProbationOverRollback(st, current)
		if err != nil {
			fmt.Fprintf(stderr, "updater: not putting the install of %s back on probation over the rollback begun before this start: %v; "+
				"the install marker is left as it is\n", current, err)
			return err
		}
		fmt.Fprintf(stderr, "updater: %s starts on settings it loads, so the rollback to %s begun before this start is not finished: "+
			"the install is back on probation, and %s.bak is kept until it is confirmed\n", current, st.PreviousVersion, binaryPath)
		if err := updater.SaveState(dataDir, resumed); err != nil {
			fmt.Fprintf(stderr, "updater: put the install back on probation: %v\n", err)
		}
	case updater.BootRollbackFinished:
		// That record, and the version the backup held runs: the rollback was
		// finished (an operator's may have ended past its rename and before it
		// cleared its record: Argon's mirror window). The install it describes
		// goes, its hold and its veto stay, and nothing is restored.
		if err := updater.ClearInstall(dataDir, st); err != nil {
			fmt.Fprintf(stderr, "updater: clear state: %v\n", err)
		}
	}
	return nil
}

// backupNotPrevious says why the backup at bak is not the version an install
// replaced, previous, for the boot rollback to leave it (backlog B898): why,
// where that is shown (nothing at bak, an entry there that is no regular
// file, or another version), for the rollback to clear the install; and apart
// from it (backlog B898FU), where the backup said no version within
// seams.probeBound, or its lookup failed otherwise than finding nothing there
// (a permission, a link loop on the way: B898FU's round 2), what failed, which
// shows neither, for the rollback to keep the marker; "" and nil where the
// backup is previous.
func backupNotPrevious(ctx context.Context, bak, previous string, seams bootSeams) (why string, unanswered error) {
	fi, err := os.Lstat(bak)
	switch {
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return "", fmt.Errorf("it could not be inspected (%s)", fsutil.ErrorWithoutPath(err))
	case err != nil || !fi.Mode().IsRegular():
		return fmt.Sprintf("there is no backup to put back, a regular file at %s", bak), nil
	}
	probe := seams.probeVersion
	if probe == nil {
		probe = updater.ProbeVersionWithin
	}
	got, err := probe(ctx, bak, seams.probeBound)
	if err != nil {
		return "", err
	}
	if !updater.SameVersion(got, previous) {
		return fmt.Sprintf("the backup is %s, where the install replaced %s", got, previous), nil
	}
	return "", nil
}

func main() {
	// Windows-service dispatch. When SCM launches bridge.exe, os.Args
	// is the service binary's configured ImagePath (`bridge.exe serve
	// --config <path>`), and stdout/stderr aren't attached to a console.
	// runAsWindowsService translates SCM Stop into ctx cancel, so the
	// existing graceful-shutdown path in serveCmd runs unchanged.
	//
	// The stub in service_other.go always returns false on non-Windows,
	// so this branch is a no-op off Windows.
	if isWindowsService() {
		redirectServiceIO() // stdout/stderr → %PROGRAMDATA%\1-bit-bridge\bridge.log
		// Init slog AFTER the service IO redirect — the redirected
		// os.Stderr is what we want telemetry to land in (the
		// service log file).
		logging.Init(os.Stderr)
		// Surface service-dispatch errors to whatever stdio we have so
		// operators see them in the log. Previously this was
		// `_ = runAsWindowsService(...)`, which meant a service that
		// failed on boot (e.g. svc.Run couldn't register with the SCM,
		// or the subcommand exited non-zero) became a clean exit 0 —
		// SCM would just retry silently per its restart policy, leaving
		// no trace of what actually broke.
		if err := runAsWindowsService(
			context.Background(),
			"1-bit-bridge",
			func(ctx context.Context) error {
				return serviceServeResult(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
			},
			os.Stderr,
		); err != nil {
			fmt.Fprintf(os.Stderr, "service dispatch: %v\n", err)
			os.Exit(1)
		}
		return
	}

	// Init slog telemetry. CLI commands keep their `fmt.Fprintf`
	// stdout/stderr surfaces — slog is for backend telemetry only
	// (scanner / enricher / admin / etc.) and lands on stderr by
	// default, matching the service log destination on Windows
	// (post-redirect) and stderr on macOS / Linux.
	logging.Init(os.Stderr)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

// run parses argv (without the program name) and dispatches to a subcommand.
// It is extracted from main so tests can drive it without spawning a process.
// Exit codes: 0 success, 1 subcommand failure, 2 usage error, and
// supervision.RestartExitCode (75) from serve stopped by a restart request,
// so that its supervisor starts it again.
//
// ctx is used by serveCmd to trigger graceful shutdown (signal from main or
// cancellation from a test).
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		// Bare `bridge` on a real TTY drops into the launcher menu.
		// Pipes / non-TTY (CI scripts, `bridge | cat`, automation)
		// fall through to the existing usage + exit 2 — automation
		// MUST keep seeing the original behavior.
		//
		// menuLoop owns its own ctx (context.Background) and creates
		// per-action signal scopes inside dispatch — see the comment
		// on menuLoop. The serve subcommand path keeps using ctx as
		// before.
		if term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd())) {
			return menuLoop(context.Background(), bufio.NewReader(os.Stdin), stdout, stderr)
		}
		usage(stderr)
		return 2
	}
	switch args[0] {
	case "init":
		return initCmd(args[1:], os.Stdin, stdout, stderr)
	case "serve":
		return serveCmd(ctx, args[1:], stdout, stderr)
	case "pair":
		return pairCmd(args[1:], stdout, stderr)
	case "scan":
		return scanCmd(ctx, args[1:], stdout, stderr)
	case "upscale":
		return upscaleCmd(ctx, args[1:], stdout, stderr)
	case "analyze":
		return analyzeCmd(ctx, args[1:], stdout, stderr)
	case "optimize":
		return optimizeCmd(ctx, args[1:], stdout, stderr)
	case "render":
		return renderCmd(ctx, args[1:], stdout, stderr)
	case "variants":
		return variantsCmd(ctx, args[1:], stdout, stderr)
	case "artwork":
		return artworkCmd(ctx, args[1:], stdout, stderr)
	case "enrichment":
		return enrichmentCmd(ctx, args[1:], stdout, stderr)
	case "duplicates":
		return duplicatesCmd(ctx, args[1:], stdout, stderr)
	case "fingerprint":
		return fingerprintCmd(ctx, args[1:], stdout, stderr)
	case "doctor":
		return doctorCmd(args[1:], stdout, stderr)
	case "update":
		return updateCmd(ctx, args[1:], os.Stdin, stdout, stderr)
	case "backup":
		return backupCmdContext(ctx, args[1:], stdout, stderr)
	case "restore":
		return restoreCmd(ctx, args[1:], os.Stdin, stdout, stderr)
	case "reset-player":
		return playerResetCmd(ctx, args[1:], os.Stdin, stdout, stderr)
	case "token":
		return tokenCmd(args[1:], stdout, stderr)
	case "cert":
		return certCmd(args[1:], os.Stdin, stdout, stderr)
	case "status":
		return statusCmd(ctx, args[1:], stdout, stderr)
	case "health":
		return healthCmd(ctx, args[1:], stdout, stderr)
	case "logs":
		return logsCmd(ctx, args[1:], stdout, stderr)
	case "library":
		return libraryCmd(ctx, args[1:], stdout, stderr)
	case "admin":
		return adminCmd(args[1:], os.Stdin, stdout, stderr)
	case "manifest":
		return manifestCmd(ctx, args[1:], os.Stdin, stdout, stderr)
	case "output":
		return outputCmd(ctx, args[1:], stdout, stderr)
	case "tsnet":
		return tsnetCmd(ctx, args[1:], os.Stdin, stdout, stderr)
	case "start":
		return startCmd(args[1:], stdout, stderr)
	case "stop":
		return stopCmd(args[1:], stdout, stderr)
	case "restart":
		return restartCmd(args[1:], stdout, stderr)
	case "version":
		fmt.Fprintf(stdout, "1-bit-bridge %s (protocol v%d)\n", version.ServerVersion, version.ProtocolVersion)
		return 0
	case "-h", "--help", "help":
		usage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown subcommand: %s\n\n", args[0])
		usage(stderr)
		return 2
	}
}

func usage(w io.Writer) {
	fmt.Fprint(w, `1-bit-bridge — companion server for the 1-bit iOS app.

Usage:
  bridge <subcommand> [flags]

Subcommands:
  init     First-time setup: writes config, mints TLS cert, installs service.
  serve    Run the HTTPS server.
  start    Boot the installed service (launchd / systemd / SCM).
  stop     Stop the installed service.
  restart  Bounce the installed service.
  status   Probe the running bridge — track count, endpoints, uptime.
  health   Container liveness probe: exit 0 iff the API listener accepts TCP on the
           configured listen address (the Docker HEALTHCHECK; no auth, no TLS probe).
  logs     Tail the per-OS bridge log file. -f to follow.
  library  Manage library roots: bridge library add|remove <path>.
  manifest Library-index maintenance: bridge manifest clear-missing purges tracks +
           folders rows marked missing across recent scans (typed-WIPE confirmation;
           --yes for scripts).
  admin    Manage admin console credentials (public-mode deployments).
  pair     Generate a new bearer token for an iOS client, or, with --upload-only, one
           that can add music and do nothing else.
  scan     Force a full library rescan.
  analyze  Generate peak-envelope waveform sidecars for the iOS scrubber (requires sox +
           opt-in flag). bridge analyze --gc removes orphan sidecars.
  upscale  Generate high-rate FLAC sidecars from PCM sources (requires sox + opt-in flag).
  optimize Generate CarPlay-targeted 16-bit / 44.1k or 48k FLAC sidecars from hi-res PCM
           sources (requires sox + opt-in flag). Family-preserving downsample: 88.2/176.4k
           → 44.1k; 96/192k → 48k. Shrinks 100 MB hi-res FLAC to ~15-20 MB for fast
           CarPlay / cellular streaming with zero fidelity loss vs. what the head unit
           accepts.
  render   Generate 24-bit PCM FLAC sidecars from DSD (DSF / DFF) sources — the faithful
           tier, for a wired DAC that cannot take the file's DSD rate (requires ffmpeg +
           sox and upscale.dsdRender.enabled). Family-preserving: DSD64/128/256 of the
           44.1k family → 176.4k, the 48k family → 192k. The COMPACT DSD tier is built by
           bridge optimize, which admits DSD sources under the same flag.
  variants Manage the transcoded-variant cache: bridge variants move --to <path>
           relocates every cached sidecar (and its DB row) onto another disk.
  artwork  Maintain on-disk artwork cache: bridge artwork --gc removes orphans.
  enrichment
           Inspect and re-queue metadata gaps: bridge enrichment misses lists tracks
           short of a cover / artist MBID / release MBID and which of the three each
           lacks; bridge enrichment retry re-queues them (the "Retry missing" button,
           scripted).
  fingerprint
           Acoustically fingerprint audio files and report what AcoustID knows about
           them (requires fpcalc). A diagnostic for the tracks whose tags are too poor
           to match on text — it prints coverage, cost and the acceptance verdict, and
           writes nothing.
  duplicates
           Report duplicate track groups the iOS client would collapse, tiered by
           evidence (different-format / same-format / inconclusive, plus self-nested
           upload accidents). Read-only: deletes and moves are structurally absent.
  doctor   Preflight: check ports, directories, service manager before init.
  output   This box as an audio output: bridge output dac lists its ALSA sound cards,
           each one's USB id and stream formats, and what an open playback
           substream receives (format, rate, altset, the thread holding it);
           bridge output dac inspect shows each card's unit and port and how
           the player's binding resolves, and bridge output dac bind writes
           one. bridge output player reports the box's MPD and how it is set.
           Host readings and dac bind require Linux; explicit reading paths
           work on other platforms. Of these listed output commands, only dac bind
           writes: the config file, and the player's UUID file on its first
           binding of an enabled player.
  update   Check for / install a new bridge release from GitHub.
  backup   Snapshot bridge state into <dataDir>/backups/<timestamp>/.
  restore  Restore bridge state from a snapshot directory.
  reset-player
           Rotate the player's identity and clear its queue, keeping the counter
           floor. With the service stopped:
           bridge reset-player [--config X] [--yes] [--discard-floor].
           --discard-floor drops the floor and permanently seals identity restores.
  token    Manage paired tokens (list / rotate / expire / revoke).
  cert     Inspect or rotate the TLS cert (info / rotate).
  tsnet    Embedded tailnet node management (auth | status | logout).
  version  Print version and protocol version.

Run "bridge <subcommand> -h" for subcommand-specific flags.

First-time install:
  bridge init                    # writes config + installs launchd/systemd unit
                                 # prints admin console URL at http://127.0.0.1:7789/
`)
}

// serveOpts bundles the inputs runServe needs. Lifted out of serveCmd's
// flag parsing so PR 2's interactive "Start now" picker (and PR 3's
// menu launcher) can drive a serve session in-process without
// re-parsing flags. Each call gets a fresh, signal-wired ctx from the
// caller — never share a parent ctx across multiple runServe
// invocations or the second call sees a canceled parent and shuts
// down instantly (Go contexts can't be un-canceled).
type serveOpts struct {
	configPath             string
	addrOverride           string
	initIfMissing          bool
	menuBackupOrigin       uint64
	priorMenuBackupOrigins map[uint64]bool
	// afterConfigRead runs once serve has read its config, the read its
	// live holder is told of (RecordFile), before anything else of the
	// boot. Nil in production. A boot test repoints a link at the config's
	// name there, a thousand lines before the holder is told what was read
	// (B506's fourth round). Per invocation for tailscaleCLI's reason.
	afterConfigRead func()
	// rootsCheck stands in for serve's check of its library roots
	// (config.Config.CheckLibraryRootsAccessible), which serve enters right
	// after it logs its layout's line, and is entered where that check is.
	// Nil (the config's own) everywhere but the boot tests: one records what
	// serve had logged as the check was entered, the layout's line among it
	// (backlog B884's round 2), and runs the check itself. Per invocation for
	// tailscaleCLI's reason.
	rootsCheck func(*config.Config) []*config.LibraryRootError
	// tailscaleCLI stands in for the host's Tailscale CLI in the cli-mode
	// auto-pilot. Nil (the host's CLI) everywhere but the boot tests,
	// which pass a fake so a mint can be held open across a shutdown
	// without a tailscaled on the host. Per invocation, not a package
	// var: a leaked auto-pilot from an earlier test could otherwise read
	// a later test's fake.
	tailscaleCLI tailscaleCLI
	// tsnetNode stands in for the embedded tailnet node in tsnet mode.
	// Nil (a node built from the config) everywhere but the boot tests,
	// which pass a fake so a start or a listen can be held open across a
	// shutdown, with no tailnet. Per invocation for tailscaleCLI's reason.
	tsnetNode tsnetNode
	// tsnetNotice stands in for tsnetStartNotice, serve's wait before it says
	// that the embedded node isn't up yet. Zero (the constant) everywhere but
	// the boot tests, which cannot wait five minutes. Per invocation for
	// tailscaleCLI's reason.
	tsnetNotice time.Duration
	// wrapAPIHandler wraps the API handler every listener serves: LAN
	// HTTPS, LAN HTTP/3 and the tailnet's. Nil (the handler as built)
	// everywhere but the boot tests, which add a route that ignores its
	// request's context, to hold a drain open across a shutdown. Per
	// invocation for tailscaleCLI's reason.
	wrapAPIHandler func(http.Handler) http.Handler
	// autoOptimizeSwept is called after each pre-generation sweep has
	// recorded its result on the Jobs card. Nil everywhere but the boot
	// tests, which count sweeps with it: a sweep the gate refuses ends
	// inside the clock tick it started in on Windows (about 15.6 ms), so
	// a finish time read off the card cannot say whether the sweep ran
	// after a nudge the test sent. Per invocation for tailscaleCLI's
	// reason.
	autoOptimizeSwept func()
	// soxProbe stands in for transcode.ProbeSox in the one sox probe
	// serve makes (soxToolchainCache), which the upscale and analysis
	// gates, the console's tiles, the /v1 stats adapters and the boot line
	// all read. Nil (the host's sox) everywhere but the boot tests, which
	// answer the gate's toolchain half themselves: a stand-in sox on PATH
	// is a process, a starved host ran it past ProbeSox's 2 s timeout, and
	// the cache kept that "no sox" for its 30 s (backlog B105). Per
	// invocation for tailscaleCLI's reason.
	soxProbe func(context.Context) (transcode.SoxInfo, error)
	// adminListener, lanListener and lanPacket are listeners a test
	// already bound, so the port cannot be taken between the choice and
	// serve's own bind. Nil in production. Serve adopts one only when
	// its address is the address the config (or --addr, for the LAN
	// pair) names; a mismatch is a startup error and the listener stays
	// with the caller. Per invocation for tailscaleCLI's reason
	// (backlog B313).
	adminListener net.Listener
	lanListener   net.Listener
	lanPacket     *net.UDPConn
	// mdnsPick stands in for the LAN interface pick the mDNS responder pins
	// itself to (dlna.PickLANEligibleInterface). Nil in production. A boot
	// test that leaves mDNS on pins the responder to loopback, so it
	// answers nothing on the LAN. Per invocation for tailscaleCLI's reason.
	mdnsPick func() (*net.Interface, error)
	// mdnsStart stands in for the responder's start (bridgemdns.Advertise).
	// Nil in production. A boot test forces a responder that fails to start.
	mdnsStart mdnsStartFunc
	// beforeAdminServe runs immediately before ServeListener on the
	// handed admin path. Nil in production. A test holds serve there,
	// where the port already accepts and the console does not yet
	// (backlog B313).
	beforeAdminServe func()
	// consoleLAN stands in, field by field, for the home-network socket's
	// production reading, hold, Windows table, bind, .local name and tick
	// (backlog B989, consoleLANProduction): a field left zero is
	// production's. No boot test binds the host's LAN addresses: each hands
	// a reading and a bind of its own. Per invocation for tailscaleCLI's
	// reason.
	consoleLAN consoleLANSeams
	// dataDirTryLock stands in for fsutil.TryLock on the data dir's lock
	// file (lockServeDataDirWith). Nil (the kernel's answer) everywhere
	// but the boot tests, which answer what a filesystem that keeps no
	// locks, or one that fails, answers. Per invocation for tailscaleCLI's
	// reason.
	dataDirTryLock func(*os.File) error
	// cloudCopyStart stands in for cloudcopy.Start, which reads the sign-in to
	// 1-bit Cloud and goes on with it at once. Nil in production. A boot test
	// records the call and starts nothing, so that nothing of it can reach the
	// account service, whose address is a constant. Per invocation for
	// tailscaleCLI's reason.
	cloudCopyStart cloudCopyStart
	// playerStatePreflight stands in for the player's state preflight
	// (playerStatePreflight), which serve calls once its data dir is
	// prepared and its lock tried, whether or not the lock was taken. Nil
	// (the bridge's own) everywhere but the boot tests, which fail on a
	// call where serve must refuse before the player's state is touched,
	// or record what the call found. Per invocation for tailscaleCLI's
	// reason.
	playerStatePreflight func(dataDir string, lockHeld bool) error
	// dataDirRecording stands in for serve's writes of its data dir's
	// identity, the marker in the data dir and the record beside the config,
	// and for the probe of how each folder on the data dir's way compares
	// names, which the record keeps (recordServeDataDir). Nil fields, the
	// ones of their own, in production; a boot test fails either write, as a
	// start interrupted between them leaves them, and answers for a folder as
	// a volume this host does not have would (backlog B741). Per invocation
	// for tailscaleCLI's reason.
	dataDirRecording dataDirRecording
	// localOutputsGOOS stands in for runtime.GOOS in the localOutputs
	// gate (api.LocalOutputsConfig.GOOS), which GET /v1/outputs and the
	// loopback track route answer to and which is true on Linux only.
	// Empty (this host) in production; a boot test on another host stands
	// in for Linux. Per invocation for tailscaleCLI's reason.
	localOutputsGOOS string
	// outputLoopbackBoot is called once serve has decided at boot whether
	// the loopback track route serves, with its base URL, or "" when it
	// does not. Nil in production. A boot test waits on it instead of
	// polling. Per invocation for tailscaleCLI's reason.
	outputLoopbackBoot func(baseURL string)
	// playerGOOS stands in for runtime.GOOS where serve decides whether
	// the player's hotplug watcher runs, which is Linux alone. Empty (this
	// host) in production; a boot test on another host stands in for
	// Linux. Per invocation for tailscaleCLI's reason.
	playerGOOS string
	// hotplugSource opens the hotplug watcher's event source; nil is the
	// kernel's netlink socket. A boot test passes one that hears nothing.
	hotplugSource func(context.Context) hotplug.Source
	// hotplugBoot is told serve's decision about the hotplug watcher (see
	// playerHotplugWiring.Boot). Nil in production; a boot test waits on
	// it instead of polling.
	hotplugBoot func(*hotplug.Service, *config.RuntimeConfig, <-chan struct{})
	// hotplugObserve and hotplugTiming are a boot test's hold on the
	// watcher's readings of the box (playerHotplugWiring.Observe) and its
	// timing: nil and production's in production.
	hotplugObserve func(next func(context.Context) (binding.Inventory, error)) func(context.Context) (binding.Inventory, error)
	hotplugTiming  hotplug.Timing
	// sampleFormatPassed is told what each sample-format header pass did
	// (manifest.Store.BackfillSampleFormats). Nil in production; a boot
	// test waits on it instead of polling. Per invocation for
	// tailscaleCLI's reason.
	sampleFormatPassed func(manifest.SampleFormatBackfill)
	// playerTrees are the trees the player's hotplug watcher and its
	// binding locator read; the zero value is hostTrees. A boot test lays
	// out a box of its own. Per invocation for tailscaleCLI's reason.
	playerTrees outputTrees
	// playerBackend builds serve's player's backend; nil is playback.New.
	// A boot test passes a stand-in, since no test opens a PCM node.
	playerBackend func(playback.Config) (playBackend, error)
	// playerBoot is told serve's player as serve decides it, before
	// anything of it starts. Nil in production; a boot test waits on it
	// instead of polling.
	playerBoot func(*bridgePlayer)
	// playerSeams and playerBounds are a boot test's hold on serve's
	// player and the bounds of its stop: nil and production's in
	// production.
	playerSeams  *servePlayerSeams
	playerBounds servePlayerBounds
	// playerControlSeams are a boot test's holds on the console's control of
	// the player (B634); nil in production.
	playerControlSeams *controlSeams
	// playerOpenHome is a boot test's box for the player's OpenHome
	// surface (its addresses and listeners) and its hold on it; the zero
	// value is production's. Per invocation for tailscaleCLI's reason.
	playerOpenHome openhomeWiring
	ssdpNetwork    *dlna.SSDPNetwork
	// ssdpStopTimeout shortens the shared retirement budget in boot tests.
	ssdpStopTimeout time.Duration
	dlnaNetwork     *dlnaBootNetwork
	// upnpStopping observes the upstream stop boundary in boot tests.
	upnpStopping func()
	// binaryPath stands in for the binary serve runs as (os.Executable,
	// its links resolved): the file the updater swaps and the early
	// rollback restores, with its backup beside it. Empty in production; a
	// boot test points it at a binary and a backup of its own, so nothing
	// is ever restored over the test binary. Per invocation for
	// tailscaleCLI's reason.
	binaryPath string
	// fileCapability stands in for the read of a file's capabilities (its
	// security.capability attribute) that a bind refused for a permission
	// asks of the binary and its backup (backlog B660's second round). Nil
	// in production, which reads the attribute; a boot test says what each
	// carries, since only root can set one.
	fileCapability func(path string) ([]byte, error)
	// restoreBackup and saveUpdateState stand in for updater.RollbackBinary
	// and updater.SaveState in the early rollback and its disarm, so a
	// boot test can make either fail. Nil (the updater's) in production.
	// restoreBackup is the crash, the boot and the console's rollbacks'
	// restore too.
	restoreBackup   func(dst, backupExt string) error
	saveUpdateState func(dataDir string, st updater.State) error
	// probeVersion and checkConfig stand in for updater.ProbeVersionWithin
	// and updater.CheckConfig where a rollback at a start asks the backup its
	// version (the early, crash and boot rollbacks) and the crash rollback
	// its settings check. Nil (the updater's) in production; a boot test
	// records the bound each is asked within and answers as the backup would
	// (backlog B898's pin of what holds the install marker's lock).
	probeVersion func(ctx context.Context, binary string, within time.Duration) (string, error)
	checkConfig  func(ctx context.Context, binary, configPath string) updater.ConfigCheck
	// backupIdentity stands in for the crash rollback's observations of its
	// backup's entry, each with its identity read as it is taken
	// (fsutil.EntryIdentity), so a test can make that read fail before the
	// install marker's lock or under it (backlog B898FU's round 4). Nil in
	// production, which reads through fsutil.EntryIdentity.
	backupIdentity func(path string) (os.FileInfo, error)
	// updateReleases is the releases API serve's updater asks (its Client):
	// nil, GitHub's, everywhere but the boot tests, which point it at a
	// server of their own and count what it is asked (backlog B761). Per
	// invocation for tailscaleCLI's reason.
	updateReleases *updater.Client
	// windowsService stands in for isWindowsService where serve tells the
	// console's off of update checks whether it is the bridge's Windows
	// service, which another process's swap stops (updater.ChecksOffWait,
	// backlog B831; asWindowsService). Nil in production; a boot test stands
	// in for the service. Per invocation for tailscaleCLI's reason.
	windowsService func() bool
	// updaterBuilt is handed serve's updater once it is built, before
	// anything serves. The launcher menu keeps it (actStartNow, backlog
	// B1869); nil under bridge serve. A boot test stands in for an install of
	// serve's own through it (updater.Updater.NoteArmedForTest).
	updaterBuilt func(*updater.Updater)
	// tokensWired is handed serve's store of the tokens that can only add
	// music, and what serve gives the three that read the paired devices'
	// tokens: the updater's compatibility gate, the player checklist and the
	// retention sweep. Nil in production. A boot test asks the store, and each
	// of the three for its ids: a token of the other kind among them would show
	// nowhere, since the gate passes over one that named no app version. Per
	// invocation for tailscaleCLI's reason.
	tokensWired func(uploads *auth.UploadStore, gate, checklist func() []auth.Token, live func() ([]string, error))
	// backupProbeTimeout is how long the early rollback gives its backup to
	// say its version (backupProbeBound). Zero in production, which gives it
	// updater.VersionProbeTimeout. A boot test whose backup is a fresh copy
	// of the test binary gives it longer, since that copy's first start on a
	// loaded Windows runner took longer than production's bound (backlog
	// B706), and a test of the bound gives it less. Per invocation for
	// tailscaleCLI's reason.
	backupProbeTimeout time.Duration
	// upscaleTargetBeforeCommit runs in every SetUpscaleTarget of serve's
	// store, the boot's upscale seed among them, once both keys are written
	// and before the transaction commits
	// (manifest.Store.SetUpscaleTargetBeforeCommitForTest). Nil in
	// production. A boot test holds the seed there to land a stop after its
	// last statement and before its commit (backlog B662). Per invocation for
	// tailscaleCLI's reason.
	upscaleTargetBeforeCommit func(*sql.Tx) error
	// probation is a boot test's hold on the confirmation of an install of
	// this version (serve_probation.go): its timing, what it does, told as
	// it does it, and a stand-in for its round's store read. Nil in
	// production. Per invocation for tailscaleCLI's reason.
	probation *probationSeams
	// stopArriving runs on the goroutine that tells the take-back of the
	// start's count that a stop arrived (the AfterFunc of serve's caller's
	// context, or a restart request), before it tells it. Nil in production;
	// a boot test holds a stop's arrival there, past the end of a start the
	// stop came before (backlog B660's third round).
	stopArriving func()
	// teardownHold runs last in serve's teardown, before the take-back of the
	// start's count decides, on every path that ends a counted start. Nil in
	// production; a boot test holds the teardown there, as a stop whose
	// teardown a supervisor kills (backlog B660's third round).
	teardownHold func()
	// saveTakeBack stands in for updater.SaveState in the take-back of the
	// start's count (updater.TakeBackFailedStart's save), and takeBackAsked
	// is told each answer the take-back's asks get, on its goroutine, as it
	// gets it. Both nil in production; a boot test makes the take-back's write
	// publish and then fail, and waits for a take-back that writes nothing
	// (backlog B760's second round).
	saveTakeBack  func(dataDir string, st updater.State) error
	takeBackAsked func(reached bool, err error)
	// scannerBoot is handed serve's scanner before its periodic loop starts.
	// Nil in production; a boot test parks a scan on the scanner's own test
	// hooks (manifest.Scanner.SetAfterExtractHookForTests). Per invocation
	// for tailscaleCLI's reason.
	scannerBoot func(*manifest.Scanner)
	// deezerBase stands in for the public Deezer API root the enricher's
	// portrait lookups go to; empty (the public service) in production. A
	// boot test points it at a server that counts what it is asked
	// (backlog B617). Per invocation for tailscaleCLI's reason.
	deezerBase string
	// enricherPoll shortens the enricher's PollInterval, how long it waits
	// before it asks enrich.enabled again while that is off; zero is the
	// enricher's own. enricherAsked is told each answer the enricher's gate
	// gives it. Both nil and zero in production; a boot test counts the
	// enricher's turns with them, a wait it can make for an event (backlog
	// B617).
	enricherPoll  time.Duration
	enricherAsked func(on bool)
	// enricherBoot is handed the enricher before it starts: nil in
	// production; a boot test installs the enricher's own test seams there
	// (backlog B761).
	enricherBoot func(*enrich.Enricher)
	// harvestHTTP is the client the Atlas harvest and the premium cover
	// fetch it shares with the enricher make their requests through; nil
	// (their own) in production. A boot test hands the client of a TLS
	// Atlas of its own (backlog B617). Per invocation for tailscaleCLI's
	// reason.
	harvestHTTP *http.Client
	// harvestPoll shortens the Atlas harvest's tick, PollInterval; zero is
	// its own (a minute). A boot test runs ticks enough to show what a
	// switch-off leaves of the pending covers with it (backlog B617).
	harvestPoll time.Duration
	// directMedia is a boot test's seams for the direct-media state (backlog
	// B1004 PR 3a): its trust check, its clock and its watcher's poll, and
	// the reader serve started. The zero value is production's.
	directMedia directMediaWiring
}

// adoptHandedListener returns lis when it is nil or when its address is
// want. A listener bound on another address is an error: serving there
// would answer a port the config does not name.
func adoptHandedListener(lis net.Listener, want string) (net.Listener, error) {
	if lis == nil {
		return nil, nil
	}
	if got := lis.Addr().String(); got != want {
		return nil, fmt.Errorf("handed listener %s is not %s", got, want)
	}
	return lis, nil
}

// adoptHandedPacket is adoptHandedListener for the LAN HTTP/3 socket.
func adoptHandedPacket(conn *net.UDPConn, want string) (*net.UDPConn, error) {
	if conn == nil {
		return nil, nil
	}
	if got := conn.LocalAddr().String(); got != want {
		return nil, fmt.Errorf("handed UDP socket %s is not %s", got, want)
	}
	return conn, nil
}

// refuseHandedPacket reports why a handed UDP socket cannot be adopted.
// The LAN TCP listen comes after this, so a refusal holds no listener
// (backlog B313). A nil socket is the production path.
func refuseHandedPacket(conn *net.UDPConn, listenAddress string, http3Disabled bool) error {
	if conn == nil {
		return nil
	}
	if http3Disabled {
		return fmt.Errorf("handed UDP socket with HTTP/3 disabled")
	}
	_, err := adoptHandedPacket(conn, listenAddress)
	return err
}

// adminListenAddress is the address Serve binds when no listener is
// handed to it: the configured admin address, or the default when that
// is empty.
func adminListenAddress(cfg *config.Config) string {
	if cfg == nil || cfg.AdminAddress == "" {
		return config.DefaultAdminAddress
	}
	return cfg.AdminAddress
}

func serveCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", configFlagUsage)
	addrOverride := fs.String("addr", "", "override listenAddress from config (host:port)")
	initIfMissing := fs.Bool("init-if-missing", false, "on first run, write a default config if --config is missing, then serve (container convenience; env overrides still apply)")
	validateConfig := fs.Bool(updater.ConfigCheckFlag, false, "check the config as serve would load it, then exit: 0 when it loads, 78 when it is refused (each reason on stderr), 1 when it cannot be read; writes nothing, opens no store, binds nothing")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	// A stray argument is named on stderr either way. --validate-config is a
	// verification and refuses it as the other four do; plain serve starts as
	// before, since a running service must not be stopped by a stray word in a
	// launcher nobody here can see, and its journal or log keeps the two lines.
	if refuseStrayArgument(fs, "serve", stderr) && *validateConfig {
		return 2
	}
	if *validateConfig {
		if *initIfMissing {
			fmt.Fprintf(stderr, "serve: --%s writes nothing, so it takes no --init-if-missing\n", updater.ConfigCheckFlag)
			return 2
		}
		return checkServeConfig(*configPath, *addrOverride, stdout, stderr)
	}
	return runServe(ctx, serveOpts{configPath: *configPath, addrOverride: *addrOverride, initIfMissing: *initIfMissing}, stdout, stderr)
}

// autoInitDefaultRoot is the library mount path serve's --init-if-missing
// seeds into the config when BRIDGE_LIBRARY_ROOTS is unset — the convention
// docs/docker.md uses (`-v ~/music:/library:ro`).
const autoInitDefaultRoot = "/library"

// writeAutoInitConfig writes a minimal loopback seed config for serve's
// --init-if-missing container path. It is DELIBERATELY sparse and does NOT
// read BRIDGE_* env: the config.Load that immediately follows applies
// applyEnvOverrides, so BRIDGE_LIBRARY_ROOTS / BRIDGE_LIBRARY_NAME /
// BRIDGE_DATA_DIR inject dynamically at runtime every boot — env stays the
// live source of truth and the YAML is only a fallback (baking day-one env
// values onto disk would mask a later docker-compose change). libraryRoots
// defaults to /library; dataDir "data" resolves under the config dir
// (matching init). No cert mint here — serve's LoadOrGenerate first-mints on
// the persistent volume. MkdirAll(0o700) because config.Save writes its temp
// file in the config dir, which fails if the parent doesn't exist yet.
//
// The seed is written in a turn of bridge.yaml's lock (config.LockFile,
// backlog B506), and only while the turn finds no file: a config another
// writer saved since serve looked (an init, a second container start) is
// kept, and serve loads it. Its save asks once more before each attempt at
// its rename, as every save in a turn does, so a config a writer that takes
// no turns (an edit, a bridge older than the lock) put there meanwhile is
// kept too. A name that is a link to no file is refused by the turn, so the
// seed neither makes a file where the link points nor puts one in its place.
// wrote says whether the seed was written.
func writeAutoInitConfig(cfgPath string) (wrote bool, err error) {
	if err := os.MkdirAll(configDirAsWritten(cfgPath), 0o700); err != nil {
		return false, fmt.Errorf("create config dir: %w", err)
	}
	cfg := baseConfig([]string{autoInitDefaultRoot}, config.DefaultLibraryName, "data")
	if err := cfg.NormalizeAndValidate(); err != nil {
		return false, fmt.Errorf("validate seed config: %w", err)
	}
	lock, err := config.LockFile(cfgPath)
	if err != nil {
		return false, fmt.Errorf("save seed config: %w", err)
	}
	defer lock.Unlock()
	if _, found := lock.Found(); found {
		return false, nil
	}
	// The save asks again just before its rename, in the comparison every
	// save in a turn makes: a config a writer that takes no turns put there
	// meanwhile is kept, and serve loads it.
	if err := cfg.Save(lock); errors.Is(err, config.ErrChangedInTurn) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("save seed config: %w", err)
	}
	return true, nil
}

// configDirAsWritten is the directory part of a config's name as written,
// nothing cleaned: the directory the OS creates the file in, a `..` after a
// link included, where filepath.Dir would clean the `..` away with the link.
// On Windows it is filepath.Dir, whose cleaning is Win32's own.
func configDirAsWritten(cfgPath string) string {
	if filepath.Separator != '/' {
		return filepath.Dir(cfgPath)
	}
	switch i := strings.LastIndexByte(cfgPath, '/'); {
	case i > 0:
		return cfgPath[:i]
	case i == 0:
		return "/"
	}
	return "."
}

// thumbKeyPattern bounds the cache keys ArtworkThumbPath will build a
// path from: a release UUID, a local-<sha256> cover sentinel, a 16-hex
// artworkVersion alias, or an "artist-"-prefixed UUID. It mirrors
// admin's adminArtworkMBIDPattern plus the artist form the artist-image
// route adds. Defense in depth — the handlers validate first — but this
// is the function that touches the filesystem, so it does not trust
// that.
var thumbKeyPattern = regexp.MustCompile(
	`^(artist-)?([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}|local-[0-9a-f]{64}|[0-9a-f]{16})$`)

// dsdRenderToolchainVerdict phrases the DSD-render toolchain verdict the
// settings page shows: ok, or why turning `dsdRender` on would render
// nothing.
//
// Pure, over an FFmpegInfo, because the interesting states are a probe
// away and the console closure cannot be driven from a test — the same
// reason packaging.NeedsRootFor is exported. A verdict nothing pins is
// how this one came to be wrong.
//
// **The DecodersKnown branch is the fix.** HasDSD is false whenever the
// listing did not parse — a timeout, a PATH wrapper, an ffmpeg that
// errored — so without its own case every one of those told the operator
// "this ffmpeg build lacks the dsd_* decoders": a confident claim about
// their BUILD that the bridge never established. It was reported from the
// field against the v0.2.0 Docker image, whose Dockerfile asserts all
// four decoders at BUILD time and fails the build without them — so the
// build is the one explanation it could not have been.
//
// `bridge doctor` (checkDSDRenderToolchain) and the `bridge render`
// precheck (ffmpegDSDCLIReady) both call ProbeFFmpeg directly, keep the
// error, and already distinguish the two. Only the console read the
// cached snapshot, which discards it — hence FFmpegInfo.ProbeErr.
func dsdRenderToolchainVerdict(ff transcode.FFmpegInfo) (ok bool, why string) {
	switch {
	case !ff.Available():
		return false, "ffmpeg (with ffprobe) is not on PATH on the bridge host"
	case !ff.DecodersKnown:
		// Phrased to COMPOSE. The caller renders this as
		// "saved, but "+why+", so no DSD track will be rendered", so
		// doctor's standalone wording ("ffmpeg is on PATH but its
		// decoder listing could not be read") produces "saved, but
		// ffmpeg is on PATH but …". Caught by running the real
		// container, not by the unit test — the test asserts the
		// substrings, and a reader is what notices the sentence.
		why = "ffmpeg's decoder listing could not be read"
		if ff.ProbeErr != "" {
			why += ": " + ff.ProbeErr
		}
		return false, why
	case !ff.HasDSD:
		return false, "this ffmpeg build lacks the dsd_* decoders (dsd_lsbf, dsd_lsbf_planar, dsd_msbf, dsd_msbf_planar)"
	}
	return true, ""
}

// runServe is the library-callable serve loop. Identical behavior to
// the flag-driven serveCmd path — same TLS material, same admin
// listener, same SIGINT graceful-shutdown — just with the inputs
// pre-parsed. Returns the exit code the CLI would:
// supervision.RestartExitCode when a restart request stopped it
// (serveRestart). stdout and stderr must be safe for concurrent use:
// goroutines runServe starts write them while it does, the cli-mode Tailscale
// auto-pilot's among them (backlog B847). The process's own *os.File streams
// are.
func runServe(ctx context.Context, opts serveOpts, stdout, stderr io.Writer) (code int) {
	// The caller's context, which only a stop cancels (SIGINT, SIGTERM, the
	// SCM's Stop, the launcher's or a test's), where serve's own, below, is
	// also cancelled on every exit: the stop's take-back of the start's count
	// is keyed on this one (backlog B660's second round).
	stopped := ctx
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// A restart request cancels through this same cancel, and says so in
	// the exit code. This defer runs after every one registered below it,
	// so the whole shutdown has run when it sets the code (backlog B201).
	restart := newServeRestart(cancel)
	defer func() { code = restart.exitCode(code) }()

	configPath := &opts.configPath
	addrOverride := &opts.addrOverride
	// Resolve the config location ONCE, before anything reads it — and
	// keep the resolved value in *configPath, because every later
	// consumer of the path (the auto-init stat just below, the admin
	// console's Save target via filepath.Abs, the backup source set, the
	// doctor runner) reads that same variable.
	//
	// The flag's default is "" (an explicit value still wins), so the raw
	// value is NOT a usable path: filepath.Abs("") returns the process
	// CWD — a DIRECTORY — which silently became admin.Deps.CfgPath and
	// made every admin config mutation fail its temp-file rename, put
	// BridgeYAML: "" in the backup set (bridge.yaml silently absent from
	// every snapshot), and had the admin Diagnostics page load a
	// directory as YAML. os.Stat("") likewise reports IsNotExist, which
	// sent every flag-less `serve --init-if-missing` down the auto-init
	// branch even with a perfectly good ./bridge.yaml sitting there.
	//
	// resolveConfigPath returns the location a config SHOULD live at even
	// when none exists yet (ok=false), which is exactly what the
	// auto-init writer needs.
	//
	// ABSOLUTE, because resolving is only half the job: two of
	// resolveConfigPath's four branches hand back the bare relative
	// "bridge.yaml" (the local-first hit and the no-config-anywhere
	// fallback), and an explicit relative --config is echoed verbatim.
	// The path is then STORED and read much later by consumers that do
	// their own file I/O — the backup ticker's first snapshot can be 24h
	// after boot — so a relative value silently means "wherever the
	// process CWD happens to be by then". That is not hypothetical here:
	// the installed service units set WorkingDirectory to the DATA dir,
	// so a relative "bridge.yaml" resolves under <cfgDir>/data, where
	// backup.Snapshot's os.Stat misses and it SKIPS the config with no
	// error — the same silently-configless snapshot this commit is
	// fixing, reintroduced through a different door.
	//
	// Made absolute AS WRITTEN (fsutil.AbsAsWritten), never cleaned: a `..`
	// after a link climbs from where the link leads, so filepath.Abs's
	// lexical cleaning of cfg/link/../bridge.yaml named cfg/bridge.yaml,
	// another file than the one the OS opens for the name and every CLI
	// writer locks and saves (B506's third round). config.Load still takes
	// the base of the config's relative paths from the name as Abs cleans
	// it, as it always has, so the data dir does not move.
	//
	// AbsAsWritten only fails when os.Getwd does; keep the relative value
	// in that case rather than losing the path entirely.
	resolved, _ := resolveConfigPath(*configPath)
	if abs, absErr := fsutil.AbsAsWritten(resolved); absErr == nil {
		resolved = abs
	}
	*configPath = resolved
	// Container convenience: if --init-if-missing is set (the Docker CMD
	// sets it) and no config exists yet, write a sparse default so the
	// image needs only a single `docker run` / `docker compose up`. A bare
	// `bridge serve` without the flag is unchanged — a missing config still
	// errors below, directing the operator to `bridge init`.
	if opts.initIfMissing {
		if _, statErr := os.Stat(*configPath); os.IsNotExist(statErr) {
			wrote, werr := writeAutoInitConfig(*configPath)
			if werr != nil {
				fmt.Fprintf(stderr, "auto-init: %v\n", werr)
				return 2
			}
			if wrote {
				logger.Info("no config found — wrote a default; env (BRIDGE_LIBRARY_ROOTS/NAME/…) still overrides it at runtime",
					"path", *configPath, "libraryRoots", autoInitDefaultRoot)
			}
		}
	}
	// The bytes the config is read from, and the file its name opened for
	// that read, resolved at the read (config.LoadFileAt), are kept for the
	// live holder (RecordFile, below): a console save then writes only into
	// that file, refuses a name repointed to another file, and, over a file
	// another writer changed since, keeps each setting that writer changed as
	// the file holds it (backlog B535). A name no resolution could follow at
	// the read boots on the read through the name, and every console save is
	// refused until a restart.
	cfg, cfgFile, cfgRead, cfgBootFile, err := loadServeConfigFile(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, configLoadFailedFormat, err)
		// A config this version refuses at the first start after the
		// updater installed it: the early rollback puts the previous
		// binary back when it can prove the install (backlog B613), and
		// otherwise serve refuses to start, as it always has.
		var refused *config.RefusedError
		if errors.As(err, &refused) {
			if code, acted := recoverRefusedInstall(ctx, *configPath, refused.Reasons(), opts, stderr); acted {
				return code
			}
		}
		return 2
	}
	if opts.afterConfigRead != nil {
		opts.afterConfigRead()
	}
	// Identical to `resolved` by construction (resolveConfigPath echoes a
	// non-empty explicit path back), but taking the loader's own answer
	// keeps the two from drifting if that ever stops being true — this is
	// the file whose contents `cfg` came from, and the file the admin
	// console must write back to.
	*configPath = cfgFile
	if refusal := serveConfigRefusal(cfg, cfgFile); refusal != nil {
		fmt.Fprintln(stderr, refusal.printed)
		if code, acted := recoverRefusedInstall(ctx, *configPath, []string{refusal.reason}, opts, stderr); acted {
			return code
		}
		return 2
	}
	// Runtime library-root accessibility check.
	//
	// The shape check in config.Validate() no longer stats individual
	// roots (see CLAUDE.md "Things that have bitten before" — public-
	// mode VPS deployments with FUSE-mounted libraries can't be
	// stat'd by root, which would otherwise take down `sudo bridge
	// update` and friends). Strictness is mode-dependent here:
	//
	//   - loopback: any unreachable root is a refuse-to-start, matches
	//     the historical contract (typo'd YAML protection).
	//
	//   - public: log a warning per failing root and continue. The
	//     scanner's PR-#74 error-subtree machinery prevents the
	//     deletion pass from wiping the manifest of a momentarily-
	//     unreadable root, so the bridge can come up serving cached
	//     state while a slow FUSE mount catches up.
	// A managed-control name this build does not know manages NOTHING —
	// the control stays live. Tolerated rather than refused so a control
	// plane that learns a new name before its fleet is upgraded (or a
	// binary rolled BACK during an incident) cannot stop every bridge on
	// the host from booting; see config.DeploymentConfig.UnknownManagedControls
	// for the whole argument. The warning is what keeps the permissive
	// direction from also being the silent one. It names each entry by its
	// place in the list and never by what it holds, which can be anything
	// (B505's round 4); the known names are a fixed set.
	if unknown := cfg.Deployment.UnknownManagedControls(); len(unknown) > 0 {
		logger.Warn("deployment.managedControls: unrecognised name(s) — these manage nothing on this build, and the control they were meant to disable is still available",
			"entries", strings.Join(unknown, ", "),
			"known", strings.Join(config.KnownManagedControls(), ", "))
	}
	// The config file or the data directory inside a library root (backlog
	// B884), said once at each start, before the roots' check below and
	// before the data directory is prepared: the check touches nothing, so a
	// mount that does not answer cannot hold it. It is not before every touch
	// of a root: the config's load has validated a non-empty
	// upscale.variantsDir or upscale.tempDir through fsutil.IsUnderAny, which
	// resolves each root's links, and a root whose mount does not answer
	// holds that load, and this line with it. Never a refusal.
	logInstallLayout(*configPath, cfg)
	// A public console that answers plain HTTP for a proxy at an address other
	// machines may reach (backlog B1875), said once at each start too, and
	// never a refusal: a proxy on another machine needs such an address.
	logConsoleProxy(cfg)

	checkRoots := (*config.Config).CheckLibraryRootsAccessible
	if opts.rootsCheck != nil {
		checkRoots = opts.rootsCheck
	}
	if cfg.IsPublic() {
		for _, e := range checkRoots(cfg) {
			logger.Warn("library root not accessible at startup — scan will retry, manifest will reflect what's currently visible",
				"path", e.Path, "err", e.Err)
		}
	}
	// Before the data dir's lock, the start's count and the console: the scans
	// and writes of a library root inside another through a link (backlog B796)
	// would put rows the volume holds at risk.
	if refusal := serveRootsRefusal(cfg, checkRoots); refusal != "" {
		fmt.Fprint(stderr, refusal)
		return 2
	}
	// The folder uploads are staged in (backlog B1946), which passed the
	// settings check above: made where its last part is missing, and tried
	// with a file. A refusal, never a fall back to the libraries' own folders,
	// which would fill the disk the operator meant to spare. The overlap is
	// asked again: a public bridge starts over a library root that is a link to
	// nothing, and the folder just made may be what it leads to.
	if err := cmp.Or(upload.PrepareStaging(cfg.Upload.StagingDir), cfg.CheckUploadStagingOverlap()); err != nil {
		fmt.Fprintf(stderr, "config: upload.stagingDir: the folder cannot be used: %v\n", err)
		return 2
	}
	// Load reported the configured player's refusal, if any. An override
	// can introduce a different refusal which still needs its boot warning.
	var configuredPlayerPlan servePlayerPlan
	if *addrOverride != "" {
		// Validate the override the same way config.Validate validates
		// ListenAddress — otherwise an invalid value like "notaport"
		// slips through and only surfaces much later as a net.Listen
		// failure with an opaque error.
		if err := config.ValidateBindAddress("--addr", *addrOverride); err != nil {
			fmt.Fprintf(stderr, "invalid --addr: %v\n", err)
			return 2
		}
		configuredPlayerPlan = planServePlayer(cfg, opts.playerGOOS, true)
		cfg.ListenAddress = *addrOverride
	}

	// A data dir serve can make or use, decided before anything writes
	// there (backlog B606, the owner's decision of 2026-10-31): a regular
	// file, a link to one or a link to nothing where it goes, or above it,
	// refuses here, naming the path and what stands in its way, before the
	// lock, the player's state, the TLS mint, the token store, server.pid
	// and the migrations. Serve used to go on without its lock and its
	// player, mint the TLS pair and fail further on. The preparation comes
	// before serve initialises any of its runtime state; the one write
	// above it is --init-if-missing's seed config (writeAutoInitConfig),
	// which can make the config's directories and write bridge.yaml, and
	// only where no config is there.
	//
	// Ahead of it, a data dir the record beside the config names (the data
	// dir a serve opened its database in) that holds neither its database nor
	// its lock file is refused, never made: that is a volume not mounted yet
	// (a NAS that starts the bridge before its disks), which a fresh data dir
	// on the system disk would hide under a new TLS pair and no paired device
	// (backlog B651, serve_data_dir_record.go); and so is one that does not
	// hold the identity the record holds, and a record or a marker that does
	// not read (backlog B741, serve_data_dir_identity.go). Its service
	// manager starts serve again until the volume is there. The record is
	// the one beside the file the boot read was of, here and where serve
	// writes it below, never beside the file the config's name opens by then
	// (serveDataDirRecord).
	// The refusal is said once per state, not at every start of the service
	// manager's retries (serve_data_dir_refusal.go, backlog B727).
	dataDirRecord := serveDataDirRecord(cfgBootFile)
	if err := checkServeDataDirRecord(dataDirRecord, cfg.DataDir); err != nil {
		var gone *dataDirGoneError
		if errors.As(err, &gone) {
			sayServeRefusal(gone, stderr, time.Now())
		} else {
			fmt.Fprintf(stderr, "serve: %v\n", err)
		}
		return 1
	}
	// Read before the preparation and the lock make the data dir and its lock
	// file: a start calls back only a data dir that held its identity, or for a
	// record that held none its database or its lock file, before it.
	heldBefore := dataDirEvidenceOf(cfg.DataDir)
	if err := prepareServeDataDir(cfg.DataDir); err != nil {
		fmt.Fprintf(stderr, "serve: %v; bridge serve starts only on a data directory it can make or use: "+
			"move what stands in its way, or set dataDir in bridge.yaml to a directory\n", err)
		return 1
	}
	// One serve per data dir, decided before anything below writes there
	// or binds a port (backlog B208): the TLS mint, the token store's
	// flush, server.pid, the migrations, the batch coordinator's recovery,
	// the updater's boot marker, the sweepers and the startup scan all
	// come after this line. Released last, after every teardown registered
	// below it has run.
	releaseDataDir, lockErr := lockServeDataDirWith(cfg.DataDir, opts.dataDirTryLock)
	var heldErr *serveDataDirHeldError
	var unlocked *dataDirUnlockedError
	switch {
	case errors.As(lockErr, &heldErr):
		fmt.Fprintf(stderr, "serve: %v; stop it first, or give this serve a data dir of its own\n", heldErr)
		return 1
	case errors.As(lockErr, &unlocked) && unlocked.noLocks:
		// Never a refusal, and said its own way (B537 item 1): the answer
		// of a filesystem that keeps no locks, which ENOLCK, one of these
		// answers, does not prove, so the line says another process may
		// still hold one.
		fmt.Fprintf(stderr, "serve: %v: another process may still hold one, and serve continues without "+
			"exclusive use of the data dir\n", unlocked)
	case lockErr != nil:
		// Never a refusal: a lock that cannot be taken on a data dir that
		// is there (a lock file this user cannot open, a read-only
		// filesystem, an I/O error) must not stop a bridge from starting.
		// Said once, where the pid file's own non-fatal failure is said.
		fmt.Fprintf(stderr, "serve: %v; serving without the check that no other bridge serve runs on this data dir\n", lockErr)
	}
	// A refusal an earlier start said is over once the data dir is prepared
	// and its lock taken, or serve goes on without it: said here, never at
	// the record's check, which the preparation and the lock can still
	// overrule (B727's round 2).
	endServeRefusal(dataDirRecord, cfg.DataDir, heldBefore)
	// Shared with the player, and with the sign-in to 1-bit Cloud, each of
	// which lets go of its share once nothing it started may still write the
	// data dir: an engine's state write that outlived its stop keeps the lock
	// past this return (dataDirHold).
	dataDirLock := newDataDirHold(releaseDataDir)
	defer dataDirLock.done()
	// The crash rollback (backlog B660), right after the data dir's lock and
	// before the admission, so nothing of this start has written: an install
	// of this version whose starts did not end cleanly
	// updater.ProbationFailedStarts times is rolled back here where every
	// check allows it, and otherwise says why and goes on. Only the data
	// dir's owner puts the backup back.
	if lockErr == nil {
		if code, acted := recoverCrashedInstall(ctx, cfg.DataDir, *configPath, opts, crashRollbackGoesOn, stderr); acted {
			return code
		}
	} else {
		sayCrashRollbackNeedsTheDataDir(cfg.DataDir, crashRollbackGoesOn, stderr)
	}
	// Before the first write to the data dir, and so before the store's
	// migrations: an armed install marker records that this version went on
	// past its config, so neither the early rollback of a later start nor
	// the boot rollback puts a backup back over what it writes (backlog
	// B613), and counts this start against the install (backlog B660). Not
	// starting is the answer when the record cannot be made. A stop while it
	// waits for the install marker's lock ends the start there, with nothing
	// written: a stop's exit (round 4).
	admission, err := disarmEarlyRollback(ctx, cfg.DataDir, opts, stderr)
	if err != nil {
		if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
			fmt.Fprintf(stderr, "serve: stopped before it started, while it waited for the install marker's lock\n")
			return 0
		}
		fmt.Fprintf(stderr, "updater: %v; not starting, so that no rollback to the backup can pass over what this version would write\n", err)
		return 1
	}
	// A start counts as failed unless it ends clean (backlog B660): the
	// admission counted it, and it takes its count back where it ends in a
	// stop, serve's (the caller's context, stopped) or a restart request; or
	// where a listener's bind was refused for an address in use or not there,
	// or for a permission the backup would meet too, or serve itself began
	// closing the tailnet side. Every other exit stays counted: an error
	// return, a kill before a stop, a panic. Once the start has answered as
	// ready (the confirmation's first yes, which arms it: stopTakeBack.arm) a
	// stop's take-back begins as the stop arrives, since a supervisor may kill
	// a teardown it finds too slow (the second round); before that, and for
	// the other clean ends, once the teardown has run, so a start that hangs
	// before it is ready, stopped and killed, stays counted (the third round).
	// Whether the end is a stop is asked of the caller's context and the
	// restart request as they stand once the teardown has run, never of
	// serve's own context, which runServe cancels on every exit, nor of the
	// stop's notice, which an error at once after the stop can beat (the third
	// round). A panic on serve's own goroutine runs these defers with code
	// still 0, so the take-back reads notAFailedStart, which exactly the
	// host's paths set, and never code; and its defer recovers such a panic,
	// to read the end as no clean one whatever came before it (a stop, a
	// restart request, a refusal of the host's), to count again a ready start
	// whose stop's take-back reached its write as the stop arrived, and to
	// raise it again as it was (backlog B760: until then the end of a panic
	// after a stop was read as the stop's).
	// Registered here, right after the admission, so it runs after every
	// teardown and while the data dir's lock is held: the take-back is joined
	// there, within the stop's budget (stopBudget), before the lock is let go.
	// A start that tried to count tries to take back (backlog B760). On every
	// return the start's token is cleared and its own lock let go
	// (updater.StartHold; the third round), so a start that returned, the
	// launcher's own included, is never read as running. And a counted
	// start is watched from here until it begins serving (startWatch; backlog
	// B760), so one that has not begun within its deadline is said not ready.
	notAFailedStart := false
	var takeBack *stopTakeBack
	var starting *startWatch
	if admission.CountTried > 0 {
		takeBack = newStopTakeBack(cfg.DataDir, admission.CountTried, opts)
		arrived := takeBack.arrived
		if opts.stopArriving != nil {
			arrived = func() {
				opts.stopArriving()
				takeBack.arrived()
			}
		}
		unregister := context.AfterFunc(stopped, arrived)
		restart.onRequest(arrived)
		defer func() {
			panicked := recover()
			unregister()
			end := panicked == nil && (stopped.Err() != nil || restart.requested.Load() || notAFailedStart)
			answered, missed, deadline := takeBack.finish(end)
			if end && !answered {
				fmt.Fprintf(stderr, "updater: this start ended cleanly, and the take-back of its count of the install's starts had no answer "+
					"within %s (%v); run bridge doctor, whose install-probation line says where the install stands\n", stopBudget, missed)
			}
			if panicked != nil {
				switch tried, again, err := takeBack.countAgain(); {
				case again:
					fmt.Fprintf(stderr, "updater: this start panicked after its stop had taken its count of the install's starts back, "+
						"so it is counted again, as a start that did not end cleanly\n")
				case tried && err != nil:
					fmt.Fprintf(stderr, "updater: this start panicked after its stop may have taken its count of the install's starts back, "+
						"and could not be counted again (%v)\n", err)
				}
			}
			if !answered {
				endCtx, cancel := context.WithDeadline(context.Background(), deadline)
				_, _ = updater.EndStart(endCtx, cfg.DataDir, admission.Start.Token())
				cancel()
			}
			admission.Start.Release()
			if panicked != nil {
				panic(panicked)
			}
		}()
		if opts.teardownHold != nil {
			defer opts.teardownHold()
		}
		starting = watchTheStart(ctx, cfg.DataDir, version.ServerVersion, opts.probation, stderr)
		defer starting.end()
	}
	sayTheAdmissionsCount(admission, stderr)
	// Adopt pre-floor identities before any live backup can run, even with
	// playback disabled, under the data dir's lock alone. A pristine box
	// still gets no player identity here.
	preflight := playerStatePreflight
	if opts.playerStatePreflight != nil {
		preflight = opts.playerStatePreflight
	}
	playerStateErr := preflight(cfg.DataDir, lockErr == nil)
	if playerStateErr != nil {
		playerLog.Warn("player: not started", "reason", playerStateErr.Error())
	}
	// The legacy DSD keys still load, and are warned of once in this start
	// (B728 B6): the scope is this start's, handed to the boot snapshot before
	// the live holder is built from it, so every reader of the config here,
	// the console's settings and Player page saves among them, shares it. A
	// serve the lock refused returned above, having warned of nothing.
	cfg.WarnLegacyDSDKeysIn(&config.LegacyDSDWarnings{})

	// Resolve TLS material (default: dataDir/server.{crt,key}; overridable
	// via cfg.TLSCertPath / cfg.TLSKeyPath), through the helper `bridge init`
	// loads its pair with, so init prints the fingerprint serve presents.
	certPath, keyPath := resolveCertPaths(cfg)
	// Serve loads the existing cert if any; the SAN-stale check
	// inside LoadOrGenerateWithOptions warns at startup when the
	// on-disk cert's SANs don't cover the currently-advertised
	// endpoints (Tailscale IPs/DNS, custom URLs). We pass the broader
	// option set so that warning fires correctly — first-mint inside
	// `bridge serve` also picks up the broader set on a fresh data
	// dir without a prior `bridge init`. `bridge doctor` grades the
	// same comparison from the same gather, BEFORE the first start.
	tlsOpts := certSANOptions(cfg)
	cert, fingerprint, err := servertls.LoadOrGenerateWithOptions(certPath, keyPath, tlsOpts)
	if err != nil {
		fmt.Fprintf(stderr, "TLS material: %v\n", err)
		return 1
	}
	// Read the cert's NotAfter so /v1/health can surface it to iOS,
	// which uses it to warn the operator before the cert actually
	// expires (Apple's 397-day cap means re-pair roughly annually).
	// Use the in-memory `CertNotAfter(cert)` helper rather than
	// re-reading the PEM from disk via `Inspect(certPath)` — the cert
	// object was already loaded a few lines up and parsing it twice
	// is wasted I/O. Gemini bot review on PR #134.
	//
	// On failure we log so operators can diagnose why the iOS expiry
	// warning isn't firing — silent omission was the prior behaviour
	// and matched CodeRabbit's concern. The wire field still drops
	// out cleanly via omitempty when certNotAfter stays zero.
	var certNotAfter time.Time
	if when, infoErr := servertls.CertNotAfter(cert); infoErr == nil {
		certNotAfter = when
	} else {
		logger.Warn("could not read cert NotAfter; /v1/health certNotAfter omitted",
			"path", certPath, "err", infoErr)
	}

	// SNI cert switcher. Routes incoming TLS handshakes to the
	// self-signed cert (LAN/mDNS/IP-literal SNI — iOS pins this
	// fingerprint at first contact) or to a Tailscale-issued LE cert
	// when the SNI ends in the local node's MagicDNS suffix. The LE
	// cert is loaded asynchronously by the auto-mint goroutine below;
	// until that completes the manager falls through to self-signed
	// for every connection (= today's behaviour).
	//
	// PR 3 extension: when `autocert.enabled` is set, a third
	// route fires for the operator-configured public domain
	// (see `acmeManager` wiring below). Routes are mutually
	// exclusive by SNI: autocert serves only its configured
	// domain, Tailscale serves only `*.<magicdns>.ts.net`, every
	// other SNI falls through to self-signed.
	certManager := servertls.NewManager(cert)

	// Autocert (ACME / Let's Encrypt) wiring. Only fires when
	// the operator opts in via `autocert.enabled: true` in
	// public mode — the config Validate already enforced the
	// prerequisites (domain + email + port-443 reachability).
	// Loopback installs and public installs running behind a
	// reverse proxy stay autocert-free; the SNI switcher keeps
	// the self-signed cert as the only routing target.
	var acmeManager *tlsacme.Manager
	if cfg.Autocert.Enabled {
		am, amErr := tlsacme.New(tlsacme.Config{
			Domain:     cfg.Autocert.Domain,
			Email:      cfg.Autocert.Email,
			CacheDir:   cfg.EffectiveAutocertCacheDir(),
			UseStaging: cfg.Autocert.UseStaging,
		})
		if amErr != nil {
			fmt.Fprintf(stderr, "autocert: %v\n", amErr)
			return 1
		}
		acmeManager = am
		certManager.SetAutocertProvider(am.Domain(), am.GetCertificate, am.NextProtos())
		// Pairing-QR fingerprint reads the SERVED leaf from the autocert
		// cache (not a synthetic-hello GetCertificate, which returns a
		// different leaf) so the QR advertises the cert iOS captures.
		certManager.SetAutocertCachedCertFn(am.CachedCert)
		fmt.Fprintf(stdout, "autocert: ACME provisioning enabled for %q (cache: %s)\n",
			am.Domain(), cfg.EffectiveAutocertCacheDir())
		if cfg.Autocert.UseStaging {
			fmt.Fprintf(stdout, "autocert: using LE STAGING directory — certs will not be browser-trusted\n")
		}
	}

	store, err := auth.OpenStore(filepath.Join(cfg.DataDir, tokensFileName))
	if err != nil {
		fmt.Fprintf(stderr, "open token store: %v\n", err)
		return 1
	}
	// The tokens that can only add music, in a file of their own. Building
	// their store reads nothing, so nothing that file holds keeps serve from
	// starting or a device from its library; the console lists and revokes
	// them, and the API takes them below /v1/uploads alone.
	uploadTokens := uploadTokensIn(cfg.DataDir)
	if cfg.Demo.Enabled {
		fmt.Fprintln(stdout, "demo mode: read-only posture — playlist backup, favorites, playback-history uploads and device registration are disabled")
		if cfg.Demo.TokenSHA256 != "" {
			// Config-seeded static bearer token (in-memory only; survives
			// a tokens.json wipe by construction — see auth.SetStaticToken).
			if err := store.SetStaticToken(cfg.Demo.TokenSHA256, "Demo access (config)"); err != nil {
				fmt.Fprintf(stderr, "demo mode: %v\n", err)
				return 1
			}
			fmt.Fprintln(stdout, "demo mode: config-seeded bearer token active")
		}
	}
	defer func() {
		// Flush any LastUsedAt updates debounced by Validate so a
		// just-before-exit hit doesn't lose its timestamp.
		if err := store.FlushLastUsed(); err != nil {
			fmt.Fprintf(stderr, "auth: flush LastUsedAt on shutdown: %v\n", err)
		}
	}()

	// Record our PID so `bridge doctor` can attribute the bound port to
	// this process rather than reporting a conflict against the
	// operator's own running bridge. doctor has read this file since it
	// was written; nothing ever wrote it, so the attribution branch (and
	// PR #432's native Windows port->PID probe, which only runs once
	// there is a PID to attribute to) was unreachable.
	//
	// Non-fatal by design: a diagnostic aid failing to write must not
	// stop the bridge serving.
	pidPath, pidErr := writeServerPIDFile(cfg.DataDir)
	if pidErr != nil {
		fmt.Fprintf(stderr, "pidfile: %v (doctor will not be able to "+
			"attribute the bound port to this process)\n", pidErr)
	} else {
		defer removeServerPIDFile(pidPath)
	}

	// With its admission's permission: this start migrates the store whatever
	// the install's count, where a command of this version waits for the
	// install's confirmation after a start that did not end cleanly (backlog
	// B660's second round).
	manifestStore, err := manifest.OpenStoreAdmitted(manifest.DefaultDBPath(cfg.DataDir), admission.Permit)
	if err != nil {
		fmt.Fprintf(stderr, "open manifest store: %v\n", err)
		return 1
	}
	defer manifestStore.Close()
	dataDir, err := fsutil.IdentifyDataDir(cfg.DataDir)
	if err != nil {
		fmt.Fprintf(stderr, "the data directory (dataDir) could not be identified: %s\n", fsutil.ErrorWithoutPath(err))
		return 1
	}
	if opts.upscaleTargetBeforeCommit != nil {
		manifestStore.SetUpscaleTargetBeforeCommitForTest(opts.upscaleTargetBeforeCommit)
	}
	// The database is there now, and the lock file beside it: the record
	// beside the file the boot read was of names this data dir for the check
	// at the next start (backlog B651), and holds its identity, which the
	// marker in it holds first (backlog B741).
	recordServeDataDir(dataDirRecord, cfg.DataDir, opts.dataDirRecording)
	// Direct media's state (backlog B1004 PR 3a), from the boot snapshot:
	// read once here, before any listener accepts, then watched on serve's
	// context; its stop, deferred after the store's close, joins the
	// watcher, and the metrics socket where direct media is on (PR 3b),
	// before the store closes. The console's doctor reads the state, and the
	// byte routes of both surfaces ask the guard, nil while direct media is
	// off.
	directMediaState, directMediaGuard, stopDirectMedia := startDirectMedia(ctx, cfg, opts.directMedia, lockErr == nil)
	defer stopDirectMedia()
	// The sign-in to 1-bit Cloud and the copy there (backlog B2023), for the
	// console, or why this bridge offers neither, decided here once: their files
	// are read here, and the stop joins their goroutines. A copy that the last stop
	// interrupted goes on below, once this start serves.
	cloudCopy, cloudCopyShut, stopCloudCopy := startCloudCopy(ctx, cfg, lockErr == nil, dataDirLock, opts.cloudCopyStart)
	defer stopCloudCopy()
	// bgWriters tracks the background goroutines that WRITE the manifest store
	// (periodic scanner, enricher, fs watcher, atlas harvester, and the admin
	// server whose bgScans drain is the SQLite guard). On shutdown they MUST
	// fully drain before manifestStore.Close() runs — an in-flight
	// UpsertTrackBatch / MarkEnriched / booklet / admin-scan write racing the
	// close is the SQLite-corruption class (B8, via the watcher's fired
	// AfterFunc dispatches) or "database is closed" shutdown noise + a
	// truncated final batch (B27). The deferred scanCancel()/adminCancel()
	// below run FIRST in LIFO order, so by the time this fires the writers are
	// already exiting; it just waits for them, grace-bounded so a wedged
	// writer can't block process exit.
	//
	// It joins writers of FILES too, not only of the store: the backup
	// ticker, the trash, upload and artwork-cache sweepers, the updater, the
	// commits of music another bridge sent, and the Tailscale auto-pilot,
	// whose `tailscale cert` writes <dataDir>/tls.
	// The contract is that nothing runServe starts outlives its return; its
	// timeout line says "background writers" for that reason.
	//
	// The wait is INLINE here, NOT routed through a function variable assigned
	// later in runServe: any early return between the first tracked goroutine
	// and that assignment would leave the variable nil, make this defer a
	// no-op, and let a live writer race Store.Close() — reintroducing the exact
	// corruption class this guards (Gemini HIGH, post-merge review of #534).
	// `WaitGroup.Wait` on a zero counter returns immediately, so exiting before
	// any writer starts costs nothing.
	//
	// An invalid tailscale mode is refused by Validate at load, and serve's
	// own check of it, a second line, runs before the data dir's lock with
	// the config's other refusals (serveConfigRefusal): it used to run here,
	// after the stores had opened, and before that ~160 lines down, after
	// RunPeriodic and the artwork rescaler had started.
	var bgWriters sync.WaitGroup
	defer func() {
		done := make(chan struct{})
		go func() { bgWriters.Wait(); close(done) }()
		// NewTimer + defer Stop, NOT time.After: time.After's Timer survives
		// until it fires even when `done` wins the select, and runServe is
		// re-entered every time the launcher menu starts the bridge again, so
		// the abandoned timers would accumulate (the PR #290 convention).
		graceTimer := time.NewTimer(shutdownGrace)
		defer graceTimer.Stop()
		select {
		case <-done:
		case <-graceTimer.C:
			fmt.Fprintln(stderr, "shutdown: background writers did not drain within grace")
		}
	}()
	// Single source of truth for the artwork cache directory. The
	// scanner writes scanner-side `local-<sha256>-500.jpg` here when
	// it finds embedded ID3 APIC art or a folder-level cover.jpg /
	// folder.jpg; the enricher writes MusicBrainz `<mbid>-500.jpg`
	// here for its CAA / iTunes path; the API handler reads from the
	// same directory and serves both transparently via the relaxed
	// /v1/artwork mbid regex.
	artworkDir := filepath.Join(cfg.DataDir, "artwork")
	scanner := manifest.NewScanner(cfg.LibraryRoots, manifestStore, artworkDir)
	scanner.SetDataDir(dataDir)
	// missing_count grace period — defaults applied in config.applyDefaults
	// so operators who never touch the `scanner:` YAML block still get the
	// standard 3-scan threshold.
	scanner.SetDeleteThreshold(cfg.Scanner.DeleteAfterMissingScans)
	// Duplicates policy MUST be wired BEFORE RunPeriodic starts below:
	// the startup scan runs the stamping pass, and an unwired scanner
	// stamps with FilterOff — which would CLEAR every suppression on
	// each boot (mass indexed_at bumps → iOS delta churn) only for the
	// next pass to re-suppress. The live config holder doesn't exist yet
	// at this point (it belongs to apiSrv), so the closure late-binds it:
	// boot snapshot until the holder lands, live holder afterwards — the
	// two can't differ in between, because config mutations only arrive
	// via the admin server, which starts later.
	// lateCfgHolder is the live config holder, late-bound because it
	// belongs to apiSrv and apiSrv is built ~500 lines below — while the
	// scanner, its duplicates policy and its scan cadence all have to be
	// wired here, BEFORE RunPeriodic starts. Boot snapshot until the
	// holder lands, live holder afterwards; the two cannot differ in
	// between, because config mutations only arrive via the admin server,
	// which starts later still.
	var lateCfgHolder atomic.Pointer[config.RuntimeConfig]
	// cfgHolderLanded closes once lateCfgHolder holds the live holder.
	cfgHolderLanded := make(chan struct{})
	liveCfg := func() *config.Config {
		if h := lateCfgHolder.Load(); h != nil {
			if live := h.Load(); live != nil {
				return live
			}
		}
		return cfg
	}
	// liveInterval builds a cadence provider that re-reads the live
	// snapshot on every call, which is what makes the interval settings
	// hot. Never returns zero from a nil snapshot — zero means DORMANT,
	// and silently parking a sweeper is the worse failure.
	liveInterval := func(pick func(*config.Config) time.Duration) func() time.Duration {
		return func() time.Duration { return pick(liveCfg()) }
	}
	// liveVariantsDir resolves the effective variants dir from the LIVE
	// config so hot changes via POST /api/upscale/variants-dir take effect
	// without a restart — for where new sidecars land, for the pre-flight
	// disk checks that grade that volume, for the integrity watchers'
	// probes, and for the serve-side relocation lookup below, which is
	// why it is defined up here beside liveCfg rather than in the pool
	// block: every consumer reads the ONE closure, live.
	liveVariantsDir := func() string {
		live := liveCfg()
		return live.Upscale.EffectiveVariantsDir(live.DataDir)
	}
	// The waveform twin, read live for the same reason even though
	// dataDir is a boot value today: the rule is that every consumer of
	// a sidecar directory reads ONE closure, so the day one of them
	// becomes hot there is no second half to remember.
	liveWaveformDir := func() string {
		return analyze.WaveformDirFor(liveCfg().DataDir)
	}
	// cadenceRearms collects every buffered-1 channel that wants a poke
	// when a CADENCE setting changes, so the loop re-reads its interval
	// and re-arms instead of waiting out the old one. Fanned out by
	// Deps.TriggerCadenceRearm below.
	//
	// Separate from postScanNudges because the two mean opposite things:
	// a post-scan nudge asks a sweeper to DO THE WORK NOW, a rearm asks it
	// only to re-read its schedule. Sending a work-nudge on a settings
	// save would turn "I changed the backup cadence" into "run a backup",
	// which is not what the operator asked for and, on a large library,
	// not what they would want.
	var cadenceRearms []chan struct{}

	scanner.SetDupePolicy(func() dupes.Policy {
		return dupePolicyFromConfig(liveCfg())
	})
	provider := manifest.NewProvider(manifestStore, scanner)

	// Fire up the periodic scanner in the background. It runs an initial
	// scan on startup, then rescans every cfg.ScanInterval().
	//
	// scanCtx derives from serveCmd's parent ctx so a SIGINT (or
	// any other parent cancel) propagates straight to the scanner,
	// enricher, and updater goroutines that share this context. The
	// previous version derived from context.Background() and relied
	// on the deferred scanCancel() to fire — which works in steady
	// state but trips the contextcheck linter and means the
	// background workers can't observe cancellation until serveCmd's
	// shutdown path runs.
	scanCtx, scanCancel := context.WithCancel(backup.WithHoldOrigin(ctx, opts.menuBackupOrigin))
	defer scanCancel()
	scanRearm := make(chan struct{}, 1)
	cadenceRearms = append(cadenceRearms, scanRearm)
	if opts.scannerBoot != nil {
		opts.scannerBoot(scanner)
	}
	bgWriters.Add(1)
	go func() {
		defer bgWriters.Done()
		scanner.RunPeriodic(scanCtx, liveInterval((*config.Config).ScanInterval), scanRearm)
	}()

	// One-shot in-place rescale of the pre-right-sizing local-artwork
	// cache (raw scanner-written covers up to 19 MB on the production
	// VPS). scan_state-marker-gated so completed deployments skip it in
	// one GetScanState read; an interrupted pass resumes next boot.
	// bgWriters-joined like every store writer (the marker write must
	// not race shutdown); background + decode-semaphore-bounded, so it
	// never blocks serving (see internal/manifest/artwork_rescale.go).
	bgWriters.Add(1)
	go func() {
		defer bgWriters.Done()
		manifest.RunArtworkRescaleOnce(scanCtx, manifestStore, artworkDir)
	}()

	// Tailscale integration. Branched on cfg.Tailscale.EffectiveMode():
	//
	//   - `cli` (default): existing flow — tailscaleAutoPilot shells
	//     out to `tailscale status --json` + `tailscale cert <magic>`
	//     and feeds the resulting LE cert into certManager's SNI
	//     switcher.
	//   - `tsnet` (opt-in): bridge becomes its own embedded tailnet
	//     node via internal/tsnet. The tsnet listener (added below)
	//     terminates LE in-process — no on-disk cert material, no
	//     SNI switcher needed for *.ts.net connections. CLI auto-
	//     pilot is skipped entirely.
	//   - `disabled`: skip both. LAN listener only; *.ts.net
	//     connections aren't served.
	//
	// All three modes converge on the same handler/admin/scanner.
	// In all modes, errors from the tailscale path are logged but
	// non-fatal — the bridge keeps serving on the LAN listener.
	// Fail closed on an invalid mode — silently defaulting to `cli`
	// would let a typo (`mode: tnset`) re-enable the CLI shell-out
	// when the operator intended `tsnet`. EffectiveMode's whole
	// purpose is to reject typos; respecting that here is the
	// honest shape (CodeRabbit Major on PR #139).
	//
	// Exit code 2 = config/usage error (CodeRabbit round-2 on PR
	// #139). Matches the rest of runServe's config-validation
	// branches; a config typo shouldn't look like a runtime
	// failure (1) to whatever supervisor is watching.
	tsMode, modeErr := cfg.Tailscale.EffectiveMode()
	if modeErr != nil {
		fmt.Fprintf(stderr, "tailscale.mode: %v\n", modeErr)
		return 2
	}

	var tailscaleAuto *tailscaleAutoPilot
	var tsnetServer tsnetNode
	switch tsMode {
	case config.TailscaleModeCLI:
		tailscaleAuto = newTailscaleAutoPilot(cfg.DataDir, cfg.ListenAddress, certManager, opts.tailscaleCLI, stdout, stderr)
		// bgWriters-joined: the startup mint writes <dataDir>/tls, and a
		// bare goroutine let it land after runServe had returned.
		tailscaleAuto.Start(scanCtx, &bgWriters)
	case config.TailscaleModeTsnet:
		// Build the tsnet.Server but DO NOT block the listen step
		// on Up() — interactive auth can take minutes on first
		// run, and we want the LAN listener up immediately.
		// Up() runs in a goroutine; the second http.Server gated
		// on its success is started later in this function.
		if opts.tsnetNode != nil {
			tsnetServer = opts.tsnetNode
		} else if ts, err := newTsnetServer(cfg, stderr); err != nil {
			fmt.Fprintf(stderr, "tsnet: %v (LAN listener still active)\n", err)
		} else {
			tsnetServer = ts
		}
	case config.TailscaleModeDisabled:
		// No-op. Operator explicitly opted out.
	}

	// Optional fsnotify-based instant-update watcher. Off by default
	// (cfg.LibraryWatch.Enabled). When on, the periodic full scan
	// remains the safety net — the watcher just shortens the
	// time-to-visibility for newly-dropped files in the common case.
	// Failure to construct the watcher (e.g. older kernel without
	// inotify support) is non-fatal — log a Warn and continue
	// periodic-only.
	if cfg.LibraryWatch.Enabled {
		debounce := time.Duration(cfg.LibraryWatch.EffectiveDebounceSeconds()) * time.Second
		watcher, werr := manifest.NewWatcher(scanner, debounce)
		if werr != nil {
			fmt.Fprintf(stderr, "library watcher: %v (periodic scan still active)\n", werr)
		} else {
			bgWriters.Add(1)
			go func() {
				defer bgWriters.Done()
				if err := watcher.Run(scanCtx); err != nil {
					fmt.Fprintf(stderr, "library watcher exited: %v\n", err)
				}
			}()
		}
	}

	// Fire up the MusicBrainz/CoverArt enricher in the background. It
	// pulls un-enriched tracks from the store and fills in
	// MusicBrainzAlbumID / ArtworkMBID, caching cover images under
	// <dataDir>/artwork/.
	userAgent := fmt.Sprintf(
		"%s/%s (+https://github.com/acoseac/1-bit-bridge)",
		"1-bit-bridge", version.ServerVersion,
	)
	// Upstream metadata/cover-art roots are configurable (default public
	// MusicBrainz / Cover Art Archive). Point cfg.Enrich.* at a self-hosted
	// 1-bit-atlas mirror to keep those two lookups on your own network; the
	// Deezer portrait lookups go to Deezer whatever the mirror, and stop
	// only with enrich.deezerEnabled.
	// Live base URLs: the operator can repoint enrichment at (or away
	// from) a self-hosted Atlas mirror without a restart. The politeness
	// pacing re-derives from the same live value inside the clients —
	// see WithLiveBase, and note that a frozen interval pointed at a
	// changed host is the one mistake here that reaches a third party.
	// enrich.enabled and enrich.deezerEnabled, read live (backlog B617). The
	// clients and the enricher's goroutine are built and started on every
	// bridge ("always construct, never stop"), and these two closures are the
	// gates: each client holds them (enrichgate.Enrichment, enrichgate.Deezer)
	// and asks them whatever context a request carries, the enricher asks
	// them, the fingerprint gate and its sweep ask the first, and so do the
	// artwork misses and the manifest's enrichmentProgress, so a console save,
	// or an environment value at the next start, turns the lookups off
	// everywhere at once, with no restart.
	enrichmentOn := func() bool { return liveCfg().Enrich.EffectiveEnabled() }
	deezerOn := func() bool { return liveCfg().Enrich.EffectiveDeezerEnabled() }
	mbClient := enrich.NewMusicBrainzClient(cfg.Enrich.MusicBrainzBaseURL, userAgent, nil, enrichgate.Enrichment(enrichmentOn)).
		WithLiveBase(func() string { return liveCfg().Enrich.MusicBrainzBaseURL })
	caaClient := enrich.NewCoverArtClient(cfg.Enrich.CoverArtBaseURL, userAgent, nil, enrichgate.Enrichment(enrichmentOn)).
		WithLiveBase(func() string { return liveCfg().Enrich.CoverArtBaseURL })
	// opts.deezerBase is empty, the public service, everywhere but a boot
	// test.
	deezerClient := enrich.NewDeezerClient(opts.deezerBase, userAgent, nil, enrichgate.Deezer(enrichmentOn, deezerOn))
	// Phase-H harvest credential store, opened early so the enricher can wire
	// the Phase-B authenticated premium-cover fetcher BEFORE its worker
	// goroutine starts (avoids a field-write/read race). The same store is
	// reused by the bulk-harvest client below. Gated identically to that
	// client: harvest requires atlas.enabled (the bios it pulls are only
	// served when WithAtlasMeta is wired). nil = feature off, or the state
	// file failed to open.
	var harvestState *atlasharvest.StateStore
	if cfg.Atlas.HarvestEnabled && cfg.Atlas.Enabled {
		hs, herr := atlasharvest.OpenStateStore(harvestStatePath(cfg.DataDir))
		if herr != nil {
			fmt.Fprintf(stderr, "atlas harvest: open state: %v (feature disabled)\n", herr)
		} else {
			harvestState = hs
		}
	}

	// artworkDir is defined above (single source of truth) and shared
	// with the scanner so scanner-side `local-*` files and enricher-
	// side `<mbid>-*` files cohabit one directory.
	enricher := enrich.NewEnricher(manifestStore, mbClient, caaClient, deezerClient, artworkDir)
	enricher.CoverSize = cfg.Enrich.EffectiveCoverSize()
	enricherOn := enrichmentOn
	if opts.enricherAsked != nil {
		enricherOn = func() bool {
			on := enrichmentOn()
			opts.enricherAsked(on)
			return on
		}
	}
	enricher.WithEnabled(enricherOn).WithDeezerEnabled(deezerOn)
	// A console save ends the enricher's wait (backlog B761): the turn it
	// starts reads the switches again, so a switch turned on takes effect at
	// once, its kept portrait lookups among it. Its turns begin once the
	// holder has landed (its goroutine, below), so every wait hears saves.
	enricher.WithWake(func() <-chan struct{} {
		if h := lateCfgHolder.Load(); h != nil {
			return h.Changed()
		}
		return nil
	})
	// Once per library, with nothing else to look up and no scan running: the
	// artist ids that the library itself proves wrong (backlog B1911b).
	enricher.WithStoredArtistIDs(func(ctx context.Context) ([]enrich.StoredArtistID, error) {
		return wrongArtistIDs(ctx, manifestStore)
	}, scanner.ScanInFlight)
	if opts.enricherPoll > 0 {
		enricher.PollInterval = opts.enricherPoll
	}
	if opts.enricherBoot != nil {
		opts.enricherBoot(enricher)
	}
	// Phase B: when the harvest credential store is available, fetch the
	// cross-source premium canonical (Qobuz/Tidal) from Atlas ahead of CAA,
	// caching it under the MBID path /v1/artwork already serves — premium
	// covers with zero iOS change. The bulk_harvest bearer is read from the
	// store at request time (never baked into the open-source binary).
	var premiumCovers enrich.PremiumCoverFetcher
	if harvestState != nil {
		premiumCovers = enrich.NewAtlasPremiumFetcher(harvestState, userAgent, opts.harvestHTTP, artworkDir, enrichgate.Enrichment(enrichmentOn))
		enricher.WithPremiumCovers(premiumCovers)
	}
	// Acoustic fingerprinting: the cache is constructed here and attached
	// BEFORE the enricher goroutine starts, so there is no field-write/read
	// race — the same reasoning as the premium-cover wiring above. It is
	// populated later by the sweeper, which needs apiSrv's hot-reloading
	// resolver and therefore cannot be built until further down.
	//
	// Wired UNCONDITIONALLY, with both the on/off flag and the toolchain
	// prerequisites resolved LIVE — the flag hot-applies, so a cache and a
	// lookup built only when it was on at boot would make it restart-bound
	// no matter how live the rest of the path is. NewCache allocates two
	// empty maps, so an unused one costs nothing.
	//
	// The prerequisite probe is LAZY, not run at boot: `fpcalc -version`
	// is a fork-exec, and paying it on every boot of every bridge to
	// support a feature that is off by default is the wrong trade. The
	// cached probe below runs the first time anything actually asks.
	fingerprintCache := acoustid.NewCache(fingerprintCacheCap)
	fingerprintToolchain := &fingerprintToolchainCache{stderr: stderr}
	// fingerprintReady is the SHARED live predicate: the sweeper asks it
	// whether to work, the enricher asks it whether to consult a verdict,
	// and the admin card asks it what to report. One closure, deliberately
	// — three copies of the same three gates is how a card comes to claim
	// "active" while every sweep short-circuits. fingerprintDegradedReason
	// is "" when the feature is off (not degraded, just off) or ready;
	// otherwise the bounded key the Jobs card renders. Both ask
	// enrich.enabled too (fingerprintGates).
	fingerprintReady, fingerprintDegradedReason := fingerprintGates(liveCfg, fingerprintToolchain)
	enricher.WithAcousticFallback(acousticLookupAdapter{cache: fingerprintCache}).
		WithAcousticEnabled(fingerprintReady)
	bgWriters.Add(1)
	go func() {
		defer bgWriters.Done()
		select {
		case <-cfgHolderLanded:
		case <-scanCtx.Done():
			return
		}
		enricher.Run(scanCtx)
	}()

	// Artwork-cache LRU eviction. Bounds the on-disk size of the shared
	// <dataDir>/artwork/ cache (scanner local-* + enricher <mbid>-* + Atlas
	// premium covers) at cfg.Artwork.CacheMaxBytes. Off by default
	// (cap <= 0 = unbounded, the historical behaviour) — only spawned when a
	// cap is configured, where it becomes the prerequisite for whole-library
	// hi-res covers not filling a small host disk. It reads the manifest
	// store for the covers and portraits it must keep (backlog B84).
	if cfg.Artwork.CacheMaxBytes > 0 {
		// bgWriters-joined: it os.Removes files under <dataDir>/artwork, and
		// the documented shutdown contract is that nothing this loop starts
		// outlives runServe's return. Leaving it fire-and-forget is what
		// produced the intermittent "TempDir RemoveAll: directory not empty"
		// the backup ticker's own comment records. The join also keeps its
		// store reads ahead of manifestStore.Close.
		bgWriters.Add(1)
		go func() {
			defer bgWriters.Done()
			runArtworkCacheSweeper(scanCtx, manifestStore, artworkDir, cfg.Artwork.CacheMaxBytes, artworkCacheSweepInterval)
		}()
	}

	// Periodic state-snapshot ticker. Captures bridge.db / tokens.json /
	// cert / key / config / adminauth.json / atlas-harvest.json into
	// <dataDir>/backups/<timestamp>/ at the
	// configured cadence (default 24h). Uses the same scanCtx as the
	// other periodic workers so a SIGINT cancels it cleanly. Snapshots
	// are best-effort — failures are logged but never crash serve.
	//
	// `EffectiveIntervalHours` returns 0 when the operator has explicitly
	// disabled the ticker (`intervalHours: 0`); the loop then parks before
	// its startup snapshot, so it writes and prunes nothing (backlog B209:
	// it took that snapshot, and pruned, at every boot until 2026-10-02).
	// The on-demand CLI path stays available regardless.
	backupSources := buildBackupSources(cfg, *configPath)
	// Started UNCONDITIONALLY, unlike the pre-hot-cadence shape which
	// only spawned it when the interval was > 0. A dormant loop is what
	// makes `backupIntervalHours: 0 → 24` observable without a restart:
	// with no loop alive there is nothing to notice the change. It costs
	// one parked goroutine on a bridge that has backups disabled.
	//
	// Joined on bgWriters like every other background worker. It is not a
	// manifest-store writer — `vacuumInto` opens its own mode=ro
	// connection, so it never races Store.Close() — but leaving it
	// fire-and-forget still let Snapshot/Prune/ReapOrphans run past
	// runServe's return, which is what the documented shutdown contract
	// forbids and what produced an intermittent
	// `TempDir RemoveAll: directory not empty` under data/backups/ in
	// TestServeStartsAndServesHealth. The shared grace still gives that
	// join up after shutdownGrace, and a VACUUM INTO that has not returned
	// keeps data/backups/<stamp>/bridge.db open. The defer below waits for
	// this goroutine first (backlog B309).
	backupRunState := &sweepStatus[struct{}]{}
	backupRearm := make(chan struct{}, 1)
	cadenceRearms = append(cadenceRearms, backupRearm)
	bgWriters.Add(1)
	backupDone := make(chan struct{})
	go func() {
		defer bgWriters.Done()
		defer close(backupDone)
		runBackupTickerWithOrigin(scanCtx, backupSources,
			func() int { return liveCfg().Backup.EffectiveKeep() },
			liveInterval(func(c *config.Config) time.Duration {
				return time.Duration(c.Backup.EffectiveIntervalHours()) * time.Hour
			}),
			backupRearm, stdout, stderr, backupRunState, opts.priorMenuBackupOrigins)
	}()
	// Registered after the shared grace wait, so on the way out it runs
	// before that wait, and it waits until the ticker's snapshot connection
	// has closed the output file.
	//
	// It cancels scanCtx itself first. On a stop the parent is already
	// cancelled, but on an early error return (the admin port in use, say)
	// nothing has cancelled it yet, and `defer scanCancel()` above runs only
	// after this defer. Without this cancel the ticker stayed parked and every
	// early exit sat out the whole backupShutdownWait (backlog B311).
	defer func() {
		scanCancel()
		timer := time.NewTimer(backupShutdownWait)
		defer timer.Stop()
		select {
		case <-backupDone:
		case <-timer.C:
			fmt.Fprintf(stderr, "shutdown: backup snapshot did not close its files within %s\n", backupShutdownWait)
		}
	}()

	// Sessions tracker counts inflight /v1/read + /v1/download
	// requests. The Install path consults Inflight() before
	// swapping the binary so Hugo 2 / XMOS DAC DoP-lock loss can't
	// happen via a mid-stream restart.
	//
	// Constructed BEFORE the updater so the Phase C auto-installer's
	// InstallOptions can reference it.
	sessions := updater.NewTracker()

	// Resolve the running binary path once at startup. Install
	// swaps the file at this exact path.
	binaryPath := servingBinaryPath(opts, stderr)

	// Boot-time rollback housekeeping: read update-state.json and
	// restore .bak when the new version failed to come up as itself,
	// remove .bak the boot after a confirmed install, or leave an install
	// of this version on probation, which this start confirms once it has
	// answered as ready and stayed up (backlog B660; serve_probation.go,
	// started once ServeTLS runs). Nothing listens yet here, so this
	// confirms nothing. Failures are logged but non-fatal — operator can
	// still recover by hand — but for a restore that left no binary at its
	// path, which ends the start here, before the updater and every
	// listener (backlog B898): this process runs from its image, and what it
	// would write past this point is what the backup put back must read.
	if err := maybeRollbackOnBoot(ctx, stderr, cfg.DataDir, binaryPath, opts); errors.Is(err, updater.ErrBinaryMissing) {
		fmt.Fprintf(stderr, "serve: not starting: the boot's rollback left no binary at its path, and the bridge could not start again\n")
		return 1
	}

	// Background updater: polls GitHub Releases on a configurable
	// cadence (Phase A), exposes operator-triggered Install via the
	// admin console + CLI (Phase B), and optionally auto-installs
	// inside a quiet-hours window with the same safeties as Phase
	// B's manual path (Phase C).
	//
	// Lives off scanCtx so a SIGINT cancels it cleanly alongside
	// the scanner. Poll failures are non-fatal — the bridge serves
	// fine without update awareness; the admin UI shows "couldn't
	// reach GitHub" in the LastError field.
	// Rearm for the update poll cadence — without it the loop re-reads the
	// interval only after the CURRENT wait expires, up to 6 h away, which
	// is indistinguishable from the change being ignored.
	updateRearm := make(chan struct{}, 1)
	cadenceRearms = append(cadenceRearms, updateRearm)
	updOpts := updater.Options{
		// AutoInstall is on every platform now that Phase B-Windows
		// (PR #48) wired the rename-trick swap with SCM-stop
		// coordination. The auto-installer still gates on the
		// session tracker, quiet-hours, and the Phase C compat
		// gate identically across platforms.
		AutoInstall: cfg.Update.AutoInstall,
		// Live overrides: the three update settings hot-apply, re-read
		// at decision time off the live holder rather than captured here.
		LiveAutoInstall: func() bool { return liveCfg().Update.AutoInstall },
		LiveQuietHours: func() (int, int) {
			// Validate() already rejected an unparseable window at load
			// AND at every settings PATCH, so a parse failure here means
			// the stored value is one neither path could produce. Fall
			// back to "any time" — the documented meaning of an unset
			// window, and the same answer the boot path gives.
			raw := liveCfg().Update.QuietHours
			if raw == "" {
				return 0, 0
			}
			start, end, err := config.ParseQuietHours(raw)
			if err != nil {
				return 0, 0
			}
			return start, end
		},
		LiveCheckInterval: func() time.Duration {
			return time.Duration(liveCfg().Update.CheckIntervalHours) * time.Hour
		},
		Rearm: updateRearm,
		// The update check's switch (backlog B761), off the live holder:
		// the console's settings save tells the updater of a change once it
		// is published (admin.Deps.UpdateChecksSwitched, below), which stops
		// what an off stops and rearms the cadence for an on.
		CheckEnabled: func() bool { return liveCfg().Update.EffectiveCheckEnabled() },
		// The releases API serve asks: nil, GitHub's, but in a boot test,
		// which counts what is asked of a server of its own.
		Client: opts.updateReleases,
		// Compat-gate token snapshot. The updater calls this on each
		// install attempt to decide whether the candidate's
		// MinClientVersion would orphan a still-paired older client.
		TokenSnapshot: store.List,
	}
	if cfg.Update.CheckIntervalHours > 0 {
		updOpts.CheckInterval = time.Duration(cfg.Update.CheckIntervalHours) * time.Hour
	}
	if cfg.Update.QuietHours != "" {
		// Validate already passed; this can't fail.
		start, end, _ := config.ParseQuietHours(cfg.Update.QuietHours)
		updOpts.QuietHoursStart = start
		updOpts.QuietHoursEnd = end
	}
	// Wired UNCONDITIONALLY, unlike the pre-hot-cadence shape which only
	// built these when auto-install was on at boot.
	//
	// They are inert on their own: maybeAutoInstall returns at its first
	// line unless autoInstallEnabled() is true, so an installed-but-unused
	// InstallOptions does nothing. Leaving them boot-gated is what would
	// make the toggle a lie — a bridge that started with auto-install off
	// would flip the switch, hit the "install opts missing" defensive
	// branch, log a warning nobody reads, and never install anything.
	//
	// Same move as making the auto-optimize sweeper unconditional: the
	// gate belongs in ONE place, read live, not duplicated as a wiring
	// decision taken once at boot.
	{
		// Phase B-Windows (PR #48) added the SCM-coordinated rename-trick
		// swap, so Windows is a supported auto-install platform — same
		// gate sequence as darwin/linux.
		updOpts.AutoInstallOpts = &updater.InstallOptions{
			DataDir:    cfg.DataDir,
			BinaryPath: binaryPath,
			Sessions:   sessions,
			Force:      false,
			// The settings file serve loaded: each candidate is checked
			// against it before its swap (backlog B613).
			ConfigPath: *configPath,
		}
		// On successful auto-install we exit with
		// supervision.RestartExitCode, and the service manager (launchd
		// / systemd / SCM) respawns into the new binary. The Phase B
		// `maybeRollbackOnBoot` housekeeping then verifies version-match
		// and either puts the install on probation or rolls back, and the
		// new binary's start that answers and stays up confirms it, or three
		// that do not end cleanly roll it back where nothing forbids it
		// (backlog B660).
		updOpts.AutoInstallRestart = func() {
			fmt.Fprintln(stdout, "Restarting after auto-install (service manager will respawn).")
			// Route through the graceful cancellation — the same cancel SIGINT
			// and the admin restart reach (admin.Deps.Restart ==
			// restart.request) — so the transcode/analysis pools drain, the
			// auth debounce flushes, and the manifest DB checkpoints before
			// exit. os.Exit here would skip every runServe defer (the
			// "restart MUST NOT os.Exit(0)" contract). restart.request, not
			// cancel alone: an exit 0 is a stop, which launchd and the SCM
			// do not relaunch (backlog B201).
			restart.request()
		}
	}
	upd := updater.New(updOpts)
	if opts.updaterBuilt != nil {
		opts.updaterBuilt(upd)
	}
	// The console's off of update checks waits for the install marker's lock
	// behind another open's hold as serve says (backlog B831): whether it is
	// the bridge's Windows service, its version and its own updater, whose
	// installs are never another process's.
	checksOffWait := updater.ChecksOffWait{Service: opts.asWindowsService(), Current: version.ServerVersion, Updater: upd}
	// Start the background poll loop: it refreshes the GitHub-release status on
	// the configured cadence AND drives the opt-in auto-installer (maybeAutoInstall
	// runs ONLY from Run). Lives off scanCtx so a SIGINT cancels it alongside the
	// scanner. Without this call, background update checks never fire and
	// update.autoInstall is dead — only the manual "Check now" path works.
	// bgWriters-joined: Run drives the opt-in auto-installer, so it can be
	// mid-binary-swap when runServe returns.
	bgWriters.Add(1)
	go func() {
		defer bgWriters.Done()
		upd.Run(scanCtx)
	}()

	updAdapter := updateInfoAdapter{
		u:             upd,
		sessions:      sessions,
		dataDir:       cfg.DataDir,
		binaryPath:    binaryPath,
		configPath:    *configPath,
		restoreBackup: opts.restoreBackup,
		// Phase B-Windows (PR #48) wired the swap path on Windows
		// alongside darwin/linux. CanInstall is true everywhere
		// the binary builds.
		canInstall: true,
	}

	// pairing.Store backs the admin-approval pairing flow (POST/GET/DELETE
	// /v1/pairing/*). In-memory: pending requests are ephemeral by design,
	// and a bridge restart is detected by iOS via the bridgeStartedAt echo.
	// Approve mints a real bearer token via auth.Store.Mint; an undelivered
	// approval (TTL+grace without iOS DELETE ack) revokes the minted token
	// to prevent orphans after a network blip mid-handoff.
	pairingStore := pairing.NewStore(pairing.Options{
		RevokeToken: store.Revoke,
	})
	defer pairingStore.Close()

	// Reclaim DSD-render scratch a crash left behind (SIGKILL / power loss
	// skip the render's deferred remove). Bridge-owned subdirectory only,
	// files older than the purge age; a fresh scratch another instance is
	// writing is never touched.
	if n, err := transcode.PurgeStaleRenderScratch(cfg.Upscale.TempDir); err != nil {
		fmt.Fprintf(stderr, "render scratch purge: %v\n", err)
	} else if n > 0 {
		fmt.Fprintf(stderr, "render scratch purge: removed %d stale file(s)\n", n)
	}
	// ONE TTL-cached sox probe shared by every consumer: the live feature
	// gates below, the upscale enqueuer's per-source decodability check,
	// the admin tiles (so the Settings page does at most one fork-exec per
	// 30 s window regardless of tile count) and the boot line. Declared
	// here rather than beside the admin wiring because the gates need it
	// first.
	soxCache := &soxToolchainCache{probe: opts.soxProbe}
	// soxOK is the LIVE toolchain verdict. Lazy + cached rather than a
	// boot snapshot: the probe is a fork-exec, and an operator who
	// installs sox and then enables the feature should not have to bounce
	// the bridge to be believed.
	soxOK := func(feature string) bool {
		info, err := soxCache.snapshot()
		// nil stderr: this is consulted per request, so a line per
		// consult would be the per-minute spam the SSDP send-suppression
		// exists to prevent. The boot check below logs once.
		return soxUsable(info, err, feature, nil)
	}
	// upscaleActiveFn / analysisActiveFn are the LIVE gates. Both pools
	// are constructed UNCONDITIONALLY below, so these decide whether the
	// feature does anything — not whether it exists. That split is what
	// makes the toggles hot without any runtime teardown: the dangerous
	// half of a pool lifecycle is stopping one, and nothing stops these
	// until shutdown.
	//
	// Each is the config flag AND a usable sox (soxOK). A missing sox
	// with the flag on keeps the feature off, as the flag off does, and
	// iOS sees `upscaleEnabled: false` (or no analysis flags) on
	// /v1/health either way; installing sox opens the gate within the
	// probe's 30 s cache, with no restart. Nothing here is decided at
	// startup; this function's comments, and PROTOCOL.md in five places,
	// described a startup probe that demoted the feature in memory until
	// 2026-09-29 (backlog B44).
	upscaleActiveFn := func() bool { return liveCfg().Upscale.Enabled && soxOK("upscale") }
	analysisActiveFn := func() bool { return liveCfg().Analysis.Enabled && soxOK("analysis") }
	// carPlayOptimizeActiveFn is the LIVE gate for the CarPlay-optimize
	// kind: the upscale gate (the flag AND a usable sox) AND the optimize
	// switch. ONE closure for /v1/health's carPlayOptimize and the /v1
	// optimize paths (WithCarPlayOptimize), the console's optimize kind
	// (admin.Deps.OptimizeActive) and, with the pre-generation flag, the
	// auto-optimize sweeper, so none of them can answer the switches
	// without the toolchain: until 2026-09-28 the console's and the
	// sweeper's copies read the flags alone.
	carPlayOptimizeActiveFn := func() bool {
		return upscaleActiveFn() && liveCfg().Upscale.EffectiveOptimizeEnabled()
	}
	// dsdRenderCapsFn is the LIVE DSD-render capability every DSD gate
	// reads — the coordinator's walks, the per-track enqueuer, the
	// auto-optimize sweeper: the operator flag from the live config AND
	// the cached ffmpeg decoder probe (FFmpegSnapshot, 30 s TTL — one
	// fork-exec per window however many gates ask, and none at all while
	// the flag is off). Fail-CLOSED by construction: a missing or
	// decoder-less ffmpeg yields a zero-capability value and every DSD
	// source stays skipped, exactly as before the renditions existed.
	dsdRenderCapsFn := func() transcode.DSDRenderCaps {
		if !upscaleActiveFn() || !liveCfg().Upscale.DSDRender.Enabled {
			return transcode.DSDRenderCaps{}
		}
		ff := transcode.FFmpegSnapshot()
		return transcode.DSDRenderCaps{Enabled: true, DecodeDSD: ff.HasDSD, DecodeDST: ff.HasDST}
	}
	// dsdRenderActiveFn is the live gate of the faithful `pcm` kind: the
	// caps above, active. One closure for /v1/health's `dsdRender` and the
	// /v1 pcm path (WithDSDRender) and a stale download's re-render of a
	// `pcm-` rendition (renditionGates).
	dsdRenderActiveFn := func() bool { return dsdRenderCapsFn().Active() }
	liveRenderTempDir := func() string { return liveCfg().Upscale.TempDir }
	// Boot-time courtesy log, once: an operator who enabled either
	// feature without a usable sox gets told at startup rather than
	// discovering it from a silent no-op. It reads the shared probe the
	// gates read, so it cannot say otherwise than they do at boot, and the
	// gates' first read finds that probe cached: one sox fork at boot,
	// where there was one per line and another for the gates. Until
	// 2026-09-29 it probed for itself, the one serve consumer the boot
	// tests' stand-in (serveOpts.soxProbe) did not reach (backlog B105).
	// The cache takes no context, so a stop that lands during this probe
	// waits for it, 2 s at most (ProbeSox's own cap), where it cancelled it.
	if cfg.Upscale.Enabled || cfg.Analysis.Enabled {
		info, err := soxCache.snapshot()
		if cfg.Upscale.Enabled {
			_ = soxUsable(info, err, "upscale", stderr)
		}
		if cfg.Analysis.Enabled {
			_ = soxUsable(info, err, "analysis", stderr)
		}
	}
	// Live source, not a boot snapshot: the atomic is written once, so
	// after a settings PATCH the manifest would keep stripping (or keep
	// emitting) variants against a value /v1/health had already moved
	// past.
	provider.SetUpscaleEnabledSource(upscaleActiveFn)
	// The same for enrich.enabled: no enrichmentProgress block while it is
	// off, on every leg of /v1/manifest.
	provider.SetEnrichmentEnabledSource(enrichmentOn)

	// Analysis feature gate: analysisActiveFn above, the same shape as
	// upscale (the flag AND a usable sox, read live; analysis decodes
	// through sox). Serve generates as well as serves: the auto-analysis
	// sweeper below enqueues the tracks missing a fresh waveform, beside
	// the `bridge analyze` CLI, and /v1/waveform serves the sidecars.

	// Smart playlists read precomputed analysis + history (no decode), so
	// there's no sox precheck — and no boot snapshot of the flag either:
	// both the API gate and the regenerator read it live (see their wiring
	// below), which is what makes the toggle hot. The harmonic Auto Mix +
	// Daily Mix discovery self-omit when analysis isn't active; the
	// listening families work from history alone.

	// LE-cert expiry provider for /v1/health (public mode). Live
	// closure so background autocert renewals surface on the next
	// health probe without a restart; same backing source as the
	// admin's autocert tile so the two surfaces never drift.
	// Returns the zero time when autocert isn't wired (loopback /
	// pre-mint window), and api.Server omits the wire field in
	// that case.
	var leCertExpiry func() time.Time
	if acmeManager != nil {
		am := acmeManager
		leCertExpiry = func() time.Time { return am.Status().NotAfter }
	}

	// The pairing link's one-time codes (internal/pairingcode): the
	// console issues them into this store (admin.Deps.PairingCodes, below)
	// and POST /v1/pairing/redeem takes them from it. ONE store in THIS
	// process: a code issued anywhere else could never be redeemed.
	pairingCodes := pairingcode.New()

	// The /v1/waveform and /v1/spectrum lookup. Its regenerator, which asks
	// for a curve proven missing to be rendered again (backlog B652), is set
	// once the analysis pool exists, below, before any listener starts.
	waveformLookup := &analysisStoreAdapter{provider: provider, store: manifestStore, waveformDir: liveWaveformDir}

	apiSrv := api.New(cfg, store, provider, fingerprint).
		WithArtworkDirs(artworkDirBridge(artworkDir)).
		WithMBIDProbe(provider).
		// A miss that waits for the enricher is terminal while
		// enrich.enabled is off: no 202 for a turn that is not coming; nor
		// is a kept portrait lookup pending while Deezer is off (B761).
		WithEnrichmentEnabled(enrichmentOn).
		WithDeezerEnabled(deezerOn).
		WithUpdater(updAdapter).
		WithSessionTracker(sessions).
		WithPairing(pairingStore).
		WithPairingCodes(pairingCodes).
		WithUploadTokens(uploadTokens).
		WithCertExpiry(certNotAfter).
		WithLECertExpiry(leCertExpiry).
		WithUpscale(upscaleActiveFn, &variantStoreAdapter{provider: provider, store: manifestStore, variantsDir: liveVariantsDir}).
		// The CarPlay kind's live gate, the closure the console's optimize
		// kind and the auto-optimize sweeper read too, so the health flag,
		// the console and the sweeper cannot disagree about whether the
		// feature is on.
		WithCarPlayOptimize(carPlayOptimizeActiveFn).
		// The `dsdRender` flag and the `pcm` kind gate read the SAME caps
		// every DSD gate on the bridge reads (dsdRenderCapsFn: the live
		// flag ∧ the cached ffmpeg probe, fail-closed), so the health
		// response cannot advertise a kind the enqueuer would refuse.
		WithDSDRender(dsdRenderActiveFn).
		WithAnalysis(analysisActiveFn, waveformLookup).
		WithLyrics(&lyricsStoreAdapter{provider: provider}).
		WithAnalysisStats(&analysisStatsAdapter{
			enabled:     analysisActiveFn,
			soxPrecheck: soxCache.precheck,
			store:       manifestStore,
		}).
		WithAtlasMeta(cfg.Atlas.Enabled, cfg.Atlas.EffectiveMetaTTL(), manifestStore).
		WithPlaylistCoverStore(manifestStore).
		WithDirectMedia(directMediaGuard).
		WithDemoMode(cfg.Demo.Enabled)
	apiSrv.Resolver().WithDataDir(dataDir)
	// The live holder is told the bytes its snapshot was read from, and the
	// file the config's name opened for that read, resolved at the read and
	// not here, before anything can save through it: a console save then
	// writes only into that file, refuses a name a link repointed since, and
	// over a file another writer changed meanwhile writes each setting that
	// writer changed as the file holds it, refusing a change of one of them
	// (config.RuntimeConfig.Update, backlogs B506 and B535; resolved here, a
	// link repointed during the boot above would have the holder record a
	// file serve never read).
	apiSrv.ConfigHolder().RecordFile(cfgBootFile, cfgRead)
	// Demo mode (read-only public demo bridge): the three user-data
	// stores + the device registrar are deliberately NOT wired, so
	// PUT /v1/playlists/{id}, DELETE /v1/playlists/{id}, PUT /v1/favorites
	// and POST /v1/history/batch return their existing typed 404s,
	// /v1/health honestly drops playlistBackup / playlistsCrossDevice /
	// favorites / playbackHistory / playbackHistoryRead (advertising
	// `demoMode` instead), and demo clients leave no device rows behind.
	// Everything read-side (manifest, streaming, artwork, waveforms,
	// analysis scalars, smart playlists) is untouched.
	if !cfg.Demo.Enabled {
		apiSrv.WithDeviceRegistrar(manifestStore).
			WithPlaylistStore(manifestStore).
			WithFavoritesStore(manifestStore).
			WithHistoryStore(manifestStore)
	}
	// Wired UNCONDITIONALLY, with the on/off decision handed to a LIVE
	// predicate. A store wired only when the flag was on at boot makes the
	// flag restart-bound however live the rest of the path is, and the
	// health flag + the 404-when-off shape both key off the same
	// smartPlaylistsActive() so they cannot disagree with each other.
	apiSrv.WithSmartPlaylistStore(manifestStore).
		WithSmartPlaylistEnabled(func() bool {
			return liveCfg().SmartPlaylists.EffectiveEnabled()
		})
	// The playlist files the scanner reads from the library (backlog B431),
	// served read-only at GET /v1/playlist-files on every bridge, the demo
	// included: library data, like the manifest, not one of the user-data
	// stores the demo leaves unwired.
	apiSrv.WithPlaylistFileStore(manifestStore)
	// The box as an output. The flag and the route read output.mpd at
	// request time, and the track list is the filesystem index only.
	//
	// The loopback track route serves this bridge's own tracks over plain
	// HTTP on 127.0.0.1 and ::1 to the MPD beside it (backlog B473,
	// decision 2), through the index adapter the DLNA listener reads, so
	// a track id is the DLNA one. It starts the first time the
	// localOutputs gate answers true: here at boot, or later through
	// OnActive, when auto finds an MPD that was not there at boot. Every
	// request then asks the gate's answer as it stands (Enabled), which
	// never dials MPD, so the route stops serving when output.mpd stops
	// resolving on: at once for off, at the gate's next answer for auto. It
	// is stopped before the store it reads closes (the store's close is
	// deferred above, so it runs after this one).
	//
	// The reading (GET /v1/outputs/{id}/reading) names the song MPD is on
	// as one of this bridge's rows through the same index, so a song MPD
	// fetches from the route is the row the route serves.
	//
	// Every format, WavPack and Monkey's Audio included (backlog B489): the
	// route hands MPD the file as it is, MPD decodes it with its own
	// plugins, and the app that casts a track there was served its row,
	// which the client format gate decided for the app. The ContentDirectory
	// keeps its own view, which offers neither.
	loopLib := newManifestLibraryAdapter(manifestStore, apiSrv.Resolver(), cfg.LibraryRoots, formatgate.All(), logger)
	outLoop := newOutputLoopback(outputLoopbackWiring{
		Library: loopLib,
		Roots:   apiSrv.Resolver().Roots,
		Enabled: apiSrv.LocalOutputsActiveNow,
		Port:    cfg.Output.EffectiveLoopbackPort(),
		Logger:  logger,
		Hosted:  cfg.DirectMedia.HostedTenant,
	})
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
		defer cancel()
		outLoop.Stop(stopCtx)
	}()
	apiSrv.WithLocalOutputs(api.LocalOutputsConfig{
		GOOS: opts.localOutputsGOOS,
		Tracks: func(ctx context.Context) ([]string, error) {
			return manifestStore.TrackPathsLocal(ctx)
		},
		Cards:           hostTrees.cards,
		LoopbackBaseURL: outLoop.BaseURL,
		OnActive:        outLoop.ensureStarted,
		Track:           outputTrackLookup(manifestStore),
		LoopbackTrack:   loopbackTrackLookup(loopLib),
	})
	// The boot decision: asking the gate starts the route when it is on.
	apiSrv.LocalOutputsActive(ctx)
	if opts.outputLoopbackBoot != nil {
		opts.outputLoopbackBoot(outLoop.BaseURL())
	}
	// The endpoint list publishes an IPv6 address of the interface walk
	// only while the certificate this process serves names it (backlog
	// B457), and only for a pair this bridge minted: `bridge cert rotate`
	// and a restart bring an address back, and rotation is not advised for
	// any other certificate, whose walk is published whole, as before. An
	// IPv4 address is published either way. `cert` is the pair loaded
	// above, so a rotation on disk takes effect at the restart, as the
	// certificate itself does.
	if certIPs, minted, err := servertls.NamedIPs(cert); err != nil {
		logger.Warn("could not read the served certificate's addresses; every address of the host is advertised",
			"err", err)
	} else if minted {
		apiSrv.WithCertifiedAddrs(certIPs)
	}

	// Phase-H bulk harvest (opt-in via cfg.Atlas.HarvestEnabled). The iOS app
	// provisions a bulk_harvest credential to POST /v1/atlas-harvest/credential;
	// the client below submits the library's artist MBIDs to Atlas + delta-syncs
	// the harvested bios into the artist_atlas overlay served by /v1/atlas-meta.
	// Dormant (cheap idle ticks) until a credential lands.
	var harvestClient *atlasharvest.Client
	// Harvest requires Atlas enrichment: the harvested bios land in artist_atlas,
	// which is only SERVED (GET /v1/atlas-meta) when cfg.Atlas.Enabled wires
	// WithAtlasMeta above. Harvesting without it would write bios nothing serves.
	if cfg.Atlas.HarvestEnabled && !cfg.Atlas.Enabled {
		fmt.Fprintln(stderr, "atlas harvest: harvestEnabled requires atlas.enabled (bios are served via /v1/atlas-meta) — harvest disabled")
	}
	// Same shape one level down: the lyrics sweep rides the harvest
	// credential, so it is inert without it and the operator has no way to
	// tell from the outside — the console card simply never appears.
	//
	// A WARNING, not a validation error. Config.Validate is a pure shape
	// check, and refusing to start over a combination that is merely useless
	// rather than dangerous is how a binary rolled back during an incident
	// fails to boot. Same reasoning as an unrecognised managed-control name.
	// (Gemini, PR #888.)
	if cfg.Atlas.LyricsEnabled && !(cfg.Atlas.Enabled && cfg.Atlas.HarvestEnabled) {
		fmt.Fprintln(stderr, "atlas lyrics: lyricsEnabled requires atlas.enabled and atlas.harvestEnabled "+
			"(the sweep rides the harvest credential) — network lyrics disabled")
	}
	// A demo bridge's bearer is public by construction (the static
	// demo.tokenSHA256 ships inside every installed app), so an unpinned
	// credential endpoint there lets anyone repoint the harvest pull at a
	// host of their choosing and inject the bios /v1/atlas-meta serves.
	// The endpoint refuses the write in this state; say so at startup so the
	// operator finds out from the log rather than from a silent 403.
	if cfg.Demo.Enabled && cfg.Atlas.HarvestEnabled && cfg.Atlas.CanonicalHarvestBaseURL() == "" {
		fmt.Fprintln(stderr, "atlas harvest: demo mode requires atlas.harvestBaseUrl to be set — "+
			"credential submissions will be refused until it is")
	}
	// bookletsDir is the PDF booklet cache path. Declared outside the
	// harvest block: the admin inspector's loopback booklet route
	// serves from it too (Deps.BookletPath below), and the path is
	// derivable whether or not the harvest client is running.
	bookletsDir := filepath.Join(cfg.DataDir, "booklets")
	// harvestState was opened earlier (so the enricher could wire the premium-
	// cover fetcher before its worker started). Reuse it for the bulk-harvest
	// client; nil = feature off or the state file failed to open.
	if harvestState != nil {
		apiSrv.WithAtlasHarvest(harvestState, cfg.Atlas.CanonicalHarvestBaseURL())
		harvestClient = &atlasharvest.Client{
			State: harvestState,
			MBIDs: manifestStore,
			Sink:  atlasHarvestSink{store: manifestStore},
			// Cover bulk-harvest: submit the library's release MBIDs + upgrade
			// their cached covers to premium once Atlas resolves them. Reuses
			// the enricher's authenticated premium fetcher (premiumCovers is
			// non-nil whenever harvestState is, both gated on atlas.enabled).
			// enrich.enabled stops the premium cover fetches alone (backlog
			// B617): the rest of the harvest is its own opt-in.
			Refetcher: atlasCoverRefetcher{premium: premiumCovers, artworkDir: artworkDir, store: manifestStore,
				coverSize: cfg.Enrich.EffectiveCoverSize(), enrichmentOn: enrichmentOn},
			Log: logging.Component("atlasharvest"),
			// Skip the booklet orphan-GC while a library (re)scan is in flight
			// (B46): mid-rescan the album-release-MBID universe is transiently
			// partial (e.g. a hybrid root add/remove runs WipeFilesystemTracks +
			// rescan), so GCing against it would delete + re-fetch live booklets.
			ScanInProgress: scanner.IsScanning,
			HTTP:           opts.harvestHTTP,
			PollInterval:   opts.harvestPoll,
			// The booklet tag repair stands down for a scan of one folder
			// too, which IsScanning leaves out (backlog B1797).
			ScanInFlight: scanner.ScanInFlight,
		}
		// PDF booklet check + fetch loops (v1.8) ride the same harvest
		// credential. The cache dir failing to create degrades to
		// availability-checks-only (no downloads, /v1/booklet answers 202)
		// rather than disabling the feature.
		// The network lyrics tier rides the same credential. The sink is wired
		// UNCONDITIONALLY and the flag is the gate, read live per tick — the
		// "always construct, never stop" shape, so `atlas.lyricsEnabled` hot-
		// applies rather than needing a restart. Wiring it inside an `if` made
		// the nil-ness of the sink the gate, which the console could not see:
		// /api/jobs read the flag live while the sweeper had taken it at boot.
		// config.AtlasConfig.LyricsTierActive is the single definition both
		// now read.
		harvestClient.Lyrics = lyricsSinkAdapter{store: manifestStore}
		// apiSrv.ConfigHolder() rather than the `cfgHolder` local, which is
		// not bound until below this block — the holder itself is a stable
		// pointer, so reading it through the accessor per call is the same
		// object with no ordering dependency to get wrong later.
		harvestClient.LyricsEnabled = func() bool {
			live := apiSrv.ConfigHolder().Load()
			return live != nil && live.Atlas.LyricsTierActive()
		}
		harvestClient.Booklets = bookletSinkAdapter{store: manifestStore}
		if err := os.MkdirAll(bookletsDir, 0o700); err != nil {
			fmt.Fprintf(stderr, "booklets: create cache dir: %v (downloads disabled)\n", err)
		} else {
			harvestClient.BookletFiles = bookletDiskStore{dir: bookletsDir}
		}
		apiSrv.WithBooklets(manifestStore, bookletsDir, harvestClient.NudgeBookletFetch)
	} else {
		// No live store, so no sink: the harvest is off (or its state file
		// would not open). DELETE /v1/atlas-harvest/credential still clears
		// a credential the file holds from when the harvest was on, because
		// re-enabling the harvest reads that file again.
		apiSrv.WithStoredHarvestCredentialClearer(func() error {
			return atlasharvest.ClearStoredCredential(harvestStatePath(cfg.DataDir))
		})
	}
	if harvestClient != nil {
		bgWriters.Add(1)
		go func() {
			defer bgWriters.Done()
			harvestClient.Run(scanCtx)
		}()
	}

	cfgHolder := apiSrv.ConfigHolder()
	// Flip the duplicates-policy closure from the boot snapshot to the
	// live holder (see SetDupePolicy above) so settings PATCHes reach
	// the next stamping pass.
	lateCfgHolder.Store(cfgHolder)
	close(cfgHolderLanded)

	// The bridge's own player (B470 PR 4b3), decided once, here, from the
	// boot snapshot: it starts only when every gate holds
	// (planServePlayer), and a change of output.player while serve runs
	// applies when serve next starts. A player that does not start adds
	// nothing: no goroutine, no file.
	playerPlan := planServePlayer(cfg, opts.playerGOOS, lockErr == nil)
	if *addrOverride != "" {
		playerPlan.told = playerPlan.told && playerPlan.off == configuredPlayerPlan.off
		// A new API-port clash comes from the override, not the address
		// still written in the file. Name its source without quoting it.
		if !playerPlan.told {
			playerPlan.off = strings.Replace(playerPlan.off, "for listenAddress:", "for listenAddress, set by --addr:", 1)
		}
	}
	if playerStateErr != nil {
		playerPlan = servePlayerPlan{off: playerStateErr.Error(), told: true}
	}

	var playerFeed *hotplug.Feed
	if playerPlan.start {
		playerFeed = hotplug.NewFeed()
	}
	// The player's hotplug watcher (B470 PR 4a2), on Linux: it watches
	// for DACs while the live config enables the player and does nothing
	// while it does not, reading output.player from the holder on every
	// reading and waking on its changes. The console's Player page changes
	// output.player while serve runs (B601: its switch and its DAC choice,
	// through the holder; bind refuses a data dir a serve holds). The
	// OpenHome port clash it judges on cfg, the boot snapshot this serve
	// binds its listeners and starts its surface from (B612's second
	// round), as serve's player below does. Its stop, the teardown's,
	// cancels and joins it; it writes nothing a later close waits for. It
	// publishes to the player's feed when the player starts.
	stopPlayerHotplug := startPlayerHotplug(ctx, playerHotplugWiring{
		GOOS:       opts.playerGOOS,
		Holder:     cfgHolder,
		BootConfig: cfg,
		OpenSource: opts.hotplugSource,
		Boot:       opts.hotplugBoot,
		Feed:       playerFeed,
		Trees:      opts.playerTrees,
		Observe:    opts.hotplugObserve,
		Timing:     opts.hotplugTiming,
	})
	defer stopPlayerHotplug()
	// The player runs on a goroutine of its own, so the library is served
	// whatever its storage or its DAC does, and its stop, deferred after the
	// watcher's and the store's, so it runs before both, ends the engine and
	// joins it, then the backend, each within its bound (bridgePlayer.stop).
	// Its output reports are the watcher's, through a hotplug.Reporter, and
	// the live config's own: a live disable, or a live binding other than
	// the boot snapshot's, reports the output unavailable at once, whatever
	// the watcher's readings do. The player keeps the DAC it started with
	// until serve next starts.
	// One socket-free subsystem, before either owner starts. Every owner
	// withdraws under the same absolute deadline before final Close.
	ssdpSubsystem := newServeSSDP(ctx, logger, opts.ssdpNetwork)
	// What an OpenHome Insert's Uri may name (B470 PR 5a4): a host
	// /v1/health advertises, its very snapshot, or an address the DLNA
	// listener takes connections on, told to the inventory once DLNA has
	// started below.
	playerHosts, playerHostsDLNA := newPlayerHosts(apiSrv.HealthEndpoints, cfg)
	var player *bridgePlayer
	// The console's control of the player (B634), built below over the same
	// player: joined once the player has stopped, so every step an operation
	// waits on has its answer, and before the store closes.
	var playerControl *consoleControl
	discoveryStopped := false
	// Cover an early return before the DLNA teardown is registered. The
	// full teardown below runs before upstream resolution is stopped.
	defer func() {
		if !discoveryStopped && player != nil {
			player.closeTones()
			player.refuseOpenHome(context.Background())
			player.stop()
			if playerControl != nil {
				playerControl.stop()
			}
		}
	}()
	player = startServePlayer(playerPlan, servePlayerWiring{
		Cfg:      cfg,
		Hold:     dataDirLock,
		Store:    manifestStore,
		Paths:    apiSrv.Resolver(),
		Feed:     playerFeed,
		Live:     livePlayerSettings(cfgHolder, cfg, opts.playerGOOS),
		Changed:  cfgHolder.Changed,
		Trees:    opts.playerTrees,
		Backend:  opts.playerBackend,
		Boot:     opts.playerBoot,
		Seams:    opts.playerSeams,
		Bounds:   opts.playerBounds,
		OpenHome: opts.playerOpenHome,
		SSDP:     ssdpSubsystem,
		Hosts:    playerHosts,
	})
	// The console's test tones end as serve's stop begins (B601): a tone that
	// plays ends with serve_stopping, and none is counted from then on, but on
	// a goroutine nothing orders; the closes deferred beside adminCancel and
	// ml.Close come before the console's requests end (B1033).
	stopTones := context.AfterFunc(ctx, player.closeTones)
	defer stopTones()

	// GET /v1/outputs lists the player as its element of kind bridge, and
	// /v1/health advertises bridgeOutput while the plan lists it (B470 PR
	// 5b): the route's view over this plan and this player, installed
	// before the API listeners start, whether or not the plan starts it.
	// It starts no route, probes nothing, and shows no checklist: those
	// stay on the MPD gate above.
	playerView := newBridgeOutput(playerPlan, player, cfg)
	apiSrv.WithBridgeOutput(playerView)
	// PUT /v1/outputs/{id}/dsd writes the bound DAC's DSD choice through the
	// same view (B728 B9 PR 3), under the engine's configuration reservation:
	// /v1/health advertises bridgeDSDChoice beside bridgeOutput.
	apiSrv.WithBridgeDSDChoice(playerView)
	// The console's Player page (B601) reads the same player through the
	// same view, and the live config the console hands it: its status, the
	// box's DACs, and what the next start decides.
	playerConsole := newConsolePlayer(consolePlayerWiring{
		Plan: playerPlan, Player: player, View: playerView, Boot: cfg,
		GOOS: opts.playerGOOS, LockHeld: lockErr == nil, StateErr: playerStateErr,
		Trees: opts.playerTrees, Store: manifestStore,
	})
	// The console's player bar drives the same player through its control
	// (B634): operations run one at a time, every state ordered by one
	// publisher's revision, the engine's queue edited as every OpenHome
	// controller edits it, a console entry's reference on the first host an
	// Insert would take (playerHosts).
	playerControl = newConsoleControl(consoleControlWiring{
		Plan: playerPlan, Player: player, View: playerConsole, Boot: cfg,
		Live: cfgHolder.Load, Watch: cfgHolder.Changed, Store: manifestStore,
		Hosts: playerHosts, GOOS: opts.playerGOOS, Seams: opts.playerControlSeams,
	})
	// The console's doctor checks the serving process's own access to the
	// player's DAC node (B676), and says when the config names another DAC
	// than the one its player started with.
	doctorDAC := servingDACHost(hostTrees, nil)
	if playerPlan.start {
		boot := cfg.Output.Player.Device
		doctorDAC.boot = &boot
	}
	if opts.playerGOOS != "" {
		doctorDAC.goos = opts.playerGOOS
	}

	// DLNA MediaServer (opt-in, LAN-only). Starts a parallel
	// http.Server on its own port + an SSDP advertiser so any DLNA
	// renderer (Chord 2go, Lumin, Bluesound, etc.) on the LAN can
	// browse the library and stream files. Refused in public
	// deployment mode by `dlna.ShouldEnableDLNA` regardless of the
	// operator's `cfg.DLNA.Enabled` value — the gate is non-
	// overridable. nil-safe lifecycle: when disabled or setup fails,
	// the returned wrapper's Stop is a no-op. Where the computer has no
	// network yet, serve goes on without one and tries again until the
	// MediaServer runs (B1981); each attempt is `tryDLNA`'s, below, and
	// `apiSrv.WithDLNA(...)` is told there, so /v1/health.features
	// advertises `dlnaServer` and `dsdSilence` in lockstep with the actual
	// running listener.
	// UPnP UPSTREAM ingestion + file-serving proxy. Opt-in via
	// `upnpUpstream.enabled` in bridge.yaml. Walks each configured
	// MediaServer's "Browse Folders" tree into the manifest at the
	// scan-interval cadence + proxies /v1/download for any path whose
	// row carries a upnp_track_routing entry. When disabled the
	// lifecycle is a no-op + the proxy hooks stay nil + the filesystem
	// path serves every track.
	//
	// **Started BEFORE the DLNA MediaServer** so the DLNA file
	// handler can pick up `upnpLC.HostResolver()` and pass the proxy
	// + routing lookup into the dlna ServerConfig. Pre-this-reorder
	// the DLNA `/dlna/file/{trackID}` handler returned 404 for any
	// UPnP-routed track (silent decline on cast), since it only knew
	// the local filesystem resolver.
	//
	// The ingest cadence follows scanIntervalSec LIVE, like RunPeriodic and the
	// analysis sweeper — this loop was the third consumer and the only one that
	// took the value at boot.
	upnpIngestRearm := make(chan struct{}, 1)
	cadenceRearms = append(cadenceRearms, upnpIngestRearm)
	upnpLC := startUPnPUpstreamIfEnabled(ctx, cfg, manifestStore, apiSrv, logger,
		liveInterval((*config.Config).ScanInterval), upnpIngestRearm)
	defer func() {
		if opts.upnpStopping != nil {
			opts.upnpStopping()
		}
		upnpLC.Stop()
	}()

	// apiSrv doubles as the DLNA listener's ArtworkSource: its ServeArtwork
	// IS /v1/artwork/{key}, so /dlna/artwork/{key} serves the same bytes by
	// construction, and `dlnaArtwork` in /v1/health advertises exactly that.
	dlnaWires := dlnaWiring{
		Cfg:         cfg,
		Store:       manifestStore,
		Resolver:    apiSrv.Resolver(),
		Artwork:     apiSrv,
		UPnP:        upnpLC,
		VariantsDir: liveVariantsDir,
		Logger:      logger,
		SSDP:        ssdpSubsystem,
		Network:     opts.dlnaNetwork,
		Run:         &dlnaRun{},
	}
	var dlnaLC *dlnaLifecycle
	var discLC *dlnaDiscoveryLifecycle
	// tryDLNA is one attempt at the MediaServer and everything that follows
	// from its answer, whether serve makes it here or later; it reports
	// whether to make another. What an attempt started is the teardown's from
	// then on, and all of it where serve's context has ended meanwhile.
	tryDLNA := func() (again bool) {
		lc, out := startDLNAIfEnabled(ctx, dlnaWires)
		dlnaLC = lc
		if ctx.Err() != nil {
			return false
		}
		if out.again() {
			return true
		}
		if out == dlnaRunning {
			playerHostsDLNA(lc.server)
			playerControl.setDLNA(lc.server)
		}
		// SSDP MediaRenderer discovery — opt-in via
		// `dlna.discovery.enabled` in bridge.yaml. Gated AND-wise on
		// the DLNA MediaServer being up so the `rendererDiscovery`
		// feature flag in /v1/health stays coherent, and refused, with a
		// line, once the MediaServer is off for good. When disabled, the
		// lifecycle is a no-op + the api.Server's `rendererDiscovery` slot
		// stays nil + the `/v1/renderers` handler returns 404.
		discLC = startDLNADiscoveryIfEnabled(ctx, cfg, out == dlnaRunning, logger, opts.dlnaNetwork)
		if discLC.snapshotter != nil {
			apiSrv.WithRendererDiscovery(discLC.snapshotter)
		}
		// Last: from here a health response names all of a late start's
		// features, and before it none.
		if out == dlnaRunning {
			apiSrv.WithDLNA(true)
		}
		return false
	}
	stopTryingDLNA := func() {}
	defer func() {
		discoveryStopped = true
		// Who owns the MediaServer and the search for players is known only
		// once no attempt can come and the last one has ended, however long
		// that one took: the devices' withdrawal has its budget from here.
		stopTryingDLNA()
		dlnaOwner := dlnaLC
		discLC.Stop()
		budget := shutdownGrace
		if opts.ssdpStopTimeout > 0 && opts.ssdpStopTimeout < budget {
			budget = opts.ssdpStopTimeout
		}
		stopCtx, cancel := context.WithTimeout(context.Background(), budget)
		defer cancel()
		if player != nil {
			// The console's test tones close first, before the OpenHome
			// surface is refused (B601): serve closed them before its
			// console's requests ended (B1033), and as its stop began.
			player.closeTones()
			player.refuseOpenHome(stopCtx)
		}
		if dlnaOwner != nil && dlnaOwner.server != nil {
			dlnaOwner.server.WithdrawSSDP(stopCtx)
		}
		if player != nil {
			player.withdrawOpenHome(stopCtx)
		}
		if err := ssdpSubsystem.Close(stopCtx); err != nil {
			logger.Warn("SSDP shutdown error", slog.String("err", err.Error()))
		}
		// HTTP and player shutdown get separate budgets after discovery.
		if dlnaOwner != nil {
			httpCtx, done := context.WithTimeout(context.Background(), shutdownGrace)
			dlnaOwner.Stop(httpCtx)
			done()
		}
		if player != nil {
			player.stop()
		}
		if playerControl != nil {
			playerControl.stop()
		}
	}()
	if tryDLNA() {
		stopTryingDLNA = keepTryingDLNA(ctx, opts.dlnaNetwork, tryDLNA)
	}

	// (UPnP upstream wiring moved above the DLNA wiring so the DLNA
	// file handler can pick up the proxy + routing lookup — see the
	// new location.)

	// Public advertisement of upstream MediaServers on `/v1/health` —
	// nil-safe (returns nil when the feature is disabled, so the
	// `upnpUpstreamServers` field stays off the wire on pre-feature
	// deploys). iOS uses the published rows for sub-source filtering
	// inside the bridge's Library view (Track.path starts_with
	// pathPrefix).
	apiSrv.WithUPnPUpstreamPublicProvider(upnpLC.installPublicProvider(cfgHolder, manifestStore))

	// Background sweep for the pairing rate-limiter's per-IP map.
	// Hourly cadence drops limiters untouched for ≥ 6 h, keeping the
	// map bounded under high churn (operator deep-links + diverse
	// client-IP set on the LAN). Stop fn is deferred so the goroutine
	// exits cleanly on shutdown.
	stopRLGC := apiSrv.StartPairingRateLimitGC()
	defer stopRLGC()

	// /v1/manifest per-token rate limiter idle-entry reaper. 10 min
	// cadence + 1 h idle timeout keeps the limiter map bounded across
	// long-running bridges with high client churn. Defaults in
	// internal/config.DefaultManifest* — operators tune via
	// `limits: manifest:` in bridge.yaml.
	// Retention sweep. Two tables have grown without a bound since v1.7:
	// device_registrations (a row per device token that ever presented a
	// valid bearer, with nothing removing one — not even token
	// revocation) and playback_history (a row per play, forever).
	//
	// The orphan half is unconditional garbage collection; the two
	// time-window halves are policy and default OFF. The config is read
	// live on every pass, so a settings change lands on the next tick.
	//
	// The same pass erases what a playlist held, 30 days after its delete,
	// always.
	//
	// bgWriters-joined: these are writers, and shutdown must not race
	// Store.Close.
	retention := &retentionSweeper{
		store: manifestStore,
		// The paired devices' ids alone: a token that can only add music
		// registers nothing, and its id here would make a list that is
		// empty, which reaps nothing, one that reaps every device.
		liveToken: func() ([]string, error) {
			toks := store.List()
			ids := make([]string, 0, len(toks))
			for _, t := range toks {
				ids = append(ids, t.ID)
			}
			return ids, nil
		},
		cfg: cfgHolder.Load,
		now: time.Now,
	}
	bgWriters.Add(1)
	go func() {
		defer bgWriters.Done()
		runRetentionSweeper(scanCtx, retention)
	}()

	stopManifestRL := apiSrv.StartTokenRateLimitReapers()
	defer stopManifestRL()

	// deviceSeen debounce-map reaper. The map is keyed on the
	// client-supplied X-Device-Token, so a token-rotating authed
	// client would grow it unboundedly without a sweep. Entries
	// at/past deviceRegistrarTTL are dead weight (touchDevice
	// re-upserts past the TTL anyway), so reaping changes only
	// memory, never the registration cadence.
	stopDeviceSeen := apiSrv.StartDeviceSeenReaper()
	defer stopDeviceSeen()

	// Start the event broker that backs GET /v1/events. iOS uses
	// it to receive push notifications for upscale completions and
	// pairing approvals (in lieu of polling). When publishers
	// aren't yet wired (this PR ships the endpoint + broker; the
	// transcode + pairing wiring follows in a separate PR), the
	// endpoint stays functional but emits only heartbeats. iOS
	// clients fall back to polling when /v1/events returns 404 (no
	// broker) or when no real events arrive within the management
	// section's lifetime.
	stopBroker := apiSrv.StartEventBroker()
	defer stopBroker()

	// The three user-data topics. Wired only outside the demo: a demo
	// token is public, and these events describe one operator's library.
	// The publisher is not constructed there, and syncEvents stays absent
	// from /v1/health. SetLibraryScanEnded is separate from the single
	// post-scan hook below.
	if !cfg.Demo.Enabled {
		syncPub := api.NewSyncEventPublisher(apiSrv.EventPublisher(), func() bool { return scanner.AdvertisedScanning(time.Now()) }, manifestStore.LibraryWatermark)
		manifestStore.SetSyncHooks(syncPub.Hooks())
		scanner.SetLibraryScanEnded(func() { syncPub.ScanEnded(context.Background()) })
		apiSrv.EnableSyncEvents()
	}

	// postScanNudges collects every buffered-1 nudge channel that wants a
	// non-blocking poke after each successful scan. ONE SetPostScanHook
	// registration (below, once every sweeper has appended) fans out to
	// all of them.
	//
	// **The single registration is load-bearing**: SetPostScanHook
	// REPLACES the stored callback, so a second call silently unhooks the
	// first sweeper. When the auto-optimize sweeper was added, registering
	// its own hook here would have left freshly scanned tracks unanalysed
	// with nothing failing anywhere. Append to the slice; never call
	// SetPostScanHook a second time.
	var postScanNudges []chan struct{}

	// The player's library catalog is invalidated after every
	// successful scan. Buffered-1 and coalescing like its siblings; the
	// drain goroutine is started once adminSrv exists (see
	// startCatalogInvalidator), and the buffer is what carries a nudge
	// fired in the gap between here and there.
	catalogNudge := make(chan struct{}, 1)
	postScanNudges = append(postScanNudges, catalogNudge)

	// The sample kind of the WAV and AIFF rows indexed before
	// tracks.sample_format (backlog B513): a header pass at once and one
	// after every successful scan, each reading only the rows still
	// undecided, through the resolver the API serves files with (hot on a
	// root change). The store's open already decided every other row by its
	// codec. Joined through bgWriters: a pass writes the store.
	sampleFormatNudge := make(chan struct{}, 1)
	postScanNudges = append(postScanNudges, sampleFormatNudge)
	bgWriters.Add(1)
	go func() {
		defer bgWriters.Done()
		runSampleFormatBackfill(scanCtx, sampleFormatNudge, func(ctx context.Context) {
			res, err := manifestStore.BackfillSampleFormats(ctx, apiSrv.Resolver().ResolveChecked)
			logSampleFormatPass(ctx, res, err)
			if opts.sampleFormatPassed != nil {
				opts.sampleFormatPassed(res)
			}
		})
	}()

	// Auto-analysis: a long-lived analyze pool + a background sweeper that
	// enqueues tracks missing a fresh waveform on a settle-delay-then-
	// scan-interval cadence, whenever the live analysis gate is open (a
	// pass the gate refuses stands down). Generation also stays available
	// via `bridge analyze`. The pool's deferred Stop drains in-flight
	// decodes during graceful shutdown (shares scanCtx with the other
	// periodic workers). apiSrv.Resolver() is the hot-reloading resolver so
	// a runtime root add/remove is reflected without restart (same
	// rationale as the upscale enqueuer). analysisPool + the sweeper's
	// nudge/status live in runServe scope so the admin Deps closures (wired
	// further down) can read them. All are set on every bridge, and the
	// closures installed on every bridge: this said until 2026-09-29 that
	// they stayed nil with the feature off and the closures were installed
	// only when analysisActive, which #781 ended.
	var analysisPool *analyze.Pool
	var analysisNudge chan struct{}
	var analysisSweepState *sweepStatus[admin.AnalysisSweepCounts]
	// Constructed UNCONDITIONALLY. The pool is a few goroutines parked on
	// a channel when nothing is enqueued, and building it always is what
	// makes analysis.enabled hot: a pool that exists only when the flag
	// was on at boot makes the flag restart-bound however live the rest
	// of the path is.
	//
	// Note this is always-construct-NEVER-STOP, not runtime start/stop.
	// The dangerous half of a pool lifecycle is Stop — its ordering
	// against Enqueue and the publisher drain has produced live panics —
	// and nothing here stops the pool before shutdown.
	{
		// The pool asks analysisActiveFn, the gate /v1 reads, when a worker
		// takes a job, so a switch-off drops the queued analyses instead of
		// running the queue to its end (backlog B155; the sweeper offers them
		// again once analysis is on).
		analysisPool = analyze.NewPool(manifestStore, cfg.Analysis.EffectiveWorkers(), cfg.Analysis.EffectiveQueueCap(),
			analyze.WithLiveGate(analysisActiveFn))
		defer analysisPool.Stop()
		// A waveform curve proven missing is rendered again on its next
		// /v1/waveform lookup, waveform only, through this pool, under the
		// live analysis gate and the catalog's guard (backlog B652). Its
		// guard judges the catalog on a goroutine of its own, on a context
		// scanCtx parents; the deferred Close, registered after the pool's
		// Stop, runs before it and before the store closes, so no judgment
		// reads the store and no admission reaches the pool after either.
		waveformRegen := newWaveformRegenerator(scanCtx, waveformRegenConfig{
			store:    manifestStore,
			resolver: apiSrv.Resolver(),
			enabled:  analysisActiveFn,
			dir:      liveWaveformDir,
			queue:    analysisPool,
			build:    waveformRegenBuild(),
		})
		defer waveformRegen.Close()
		waveformLookup.regen = waveformRegen
		// Buffered-1 nudge: the scanner's post-scan hook and the admin
		// "Analyze now" button both non-blocking-send; a pending nudge
		// coalesces (the sweep about to run covers it).
		analysisNudge = make(chan struct{}, 1)
		analysisSweepState = &sweepStatus[admin.AnalysisSweepCounts]{}
		// Post-scan nudge: analyse freshly indexed music right after every
		// successful scan (periodic, startup, and admin-triggered — all
		// route through Scanner.Scan) instead of waiting out the next
		// sweep tick. Registered via postScanNudges rather than its own
		// SetPostScanHook call — see that slice's docstring.
		postScanNudges = append(postScanNudges, analysisNudge)
		analysisRearm := make(chan struct{}, 1)
		cadenceRearms = append(cadenceRearms, analysisRearm)
		// Joined via bgWriters: the sweeper queries the store and enqueues
		// analysis jobs whose completions write it back, so it must drain
		// before Store.Close() like the other manifest writers.
		bgWriters.Add(1)
		go func() {
			defer bgWriters.Done()
			runAnalysisSweeper(scanCtx, &analysisSweeper{
				store:     manifestStore,
				resolver:  apiSrv.Resolver(),
				outputDir: analyze.WaveformDirFor(cfg.DataDir),
				pool:      analysisPool,
				enabled:   analysisActiveFn,
			},
				liveInterval((*config.Config).ScanInterval),
				analysisNudge, analysisRearm, analysisSweepState)
		}()
	}

	// Fingerprint sweeper. Wired HERE rather than beside the enricher because
	// it needs apiSrv's hot-reloading resolver: a snapshot taken at enricher
	// construction would keep routing against the old roots after an admin
	// add/remove. Joined to bgWriters so a live fpcalc child cannot outlive
	// runServe.
	sweeper := &fingerprintSweeper{
		store:    manifestStore,
		resolver: apiSrv.Resolver(),
		// Live keys: they are otherwise read once here, so an operator
		// pasting a freshly registered AcoustID key would keep getting
		// "no API key configured" until they bounced the bridge. The client
		// holds enrich.enabled as the enricher's clients do (backlog B617).
		client: acoustid.NewClient("", "", userAgent, nil, enrichgate.Enrichment(enrichmentOn)).
			WithLiveKeys(liveAcoustIDKeys(liveCfg)),
		cache:     fingerprintCache,
		workers:   cfg.Fingerprint.EffectiveWorkers(),
		maxPerRun: cfg.Fingerprint.EffectiveMaxPerRun(),
		length:    cfg.Fingerprint.EffectiveLength(),
	}
	// Buffered-1 nudge for the admin "Sweep now" button — same
	// coalescing contract as the analysis sweeper's.
	fingerprintNudge := make(chan struct{}, 1)
	fingerprintSweepState := &sweepStatus[admin.FingerprintSweepCounts]{}
	fingerprintRearm := make(chan struct{}, 1)
	cadenceRearms = append(cadenceRearms, fingerprintRearm)
	bgWriters.Add(1)
	go func() {
		defer bgWriters.Done()
		runFingerprintSweeper(scanCtx, sweeper, fingerprintReady, enrichmentOn,
			liveInterval(func(c *config.Config) time.Duration {
				return c.Fingerprint.EffectiveSweepInterval()
			}),
			fingerprintNudge, fingerprintRearm, fingerprintSweepState)
	}()

	// Duplicates stamping sweeper — ALWAYS wired (not feature-gated):
	// stamping runs regardless of policy (stats work with the filter
	// off), and the nudge is what makes an off→on settings flip
	// hot-apply. Nudge-only (no tick, no startup run — the scan tail
	// owns the periodic cadence); bgWriters-joined because the pass
	// writes the store.
	duplicatesNudge := make(chan struct{}, 1)
	duplicatesSweepState := &sweepStatus[duplicatesSweepCounts]{}
	bgWriters.Add(1)
	go func() {
		defer bgWriters.Done()
		runDuplicatesSweeper(scanCtx, scanner, duplicatesNudge, duplicatesSweepState, duplicatesDeferRetry)
	}()

	// Smart-playlist regenerator (shares scanCtx). analysisActive (the
	// sox-resolved flag) gates the harmonic/discovery families.
	// Started unconditionally, gated live — same shape as the api wiring
	// above, and for the same reason: a goroutine that only exists when
	// the flag was on at boot is what makes the flag restart-bound.
	// Joined via bgWriters — the regenerator persists generated playlists
	// to the store, so it must drain before Store.Close().
	smartMixRunState := &sweepStatus[struct{}]{}
	smartMixRearm := make(chan struct{}, 1)
	cadenceRearms = append(cadenceRearms, smartMixRearm)
	bgWriters.Add(1)
	go func() {
		defer bgWriters.Done()
		runSmartPlaylistRegenerator(scanCtx, manifestStore, analysisActiveFn,
			func() bool { return liveCfg().SmartPlaylists.EffectiveEnabled() },
			liveInterval(func(c *config.Config) time.Duration {
				return c.SmartPlaylists.EffectiveRegenerateInterval()
			}),
			smartMixRearm, smartMixRunState)
	}()

	// Phase 2.5: long-lived transcode worker pool inside `bridge serve`,
	// constructed on every bridge (the block below) whatever
	// `upscale.enabled` says. What keeps work away from it with the
	// feature off is the live upscale gate, read at every enqueue path.
	// Until #781 it was instantiated only when the feature was fully
	// active, and this comment said so until 2026-09-29.
	//
	// Constructed AFTER apiSrv so the adapter can borrow the
	// api server's Resolver instance via `apiSrv.Resolver()`
	// instead of building a snapshot from cfg.LibraryRoots.
	// Critical: the api Resolver hot-reloads via SetRoots when
	// the admin removes/adds a library root at runtime; a
	// snapshot resolver would silently keep routing to the old
	// root set and the upscale endpoint would either resolve
	// stale paths or 404 on freshly-added ones (Qodo bug 2 on
	// PR #109).
	//
	// Pool lives for the rest of serveCmd's lifetime; deferred
	// Stop() drains in-flight sox processes during graceful
	// shutdown (SIGTERM from the service manager → cancellable
	// via `transcode.Pool.stopCtx`). The defer fires AFTER
	// httpSrv.Shutdown completes, so accepting POST /v1/upscale
	// can't race the pool teardown.
	var upscalePool *transcode.Pool
	var upscaleCoordinator *transcode.Coordinator
	// The album-level gain's decider (internal/albumgain), in runServe
	// scope so THE post-scan hook below can drop its album index when a
	// scan lands — the moment album membership changes.
	var albumGainResolver *albumgain.Resolver
	// Auto-optimize sweeper handles, in runServe scope so the admin Deps
	// closures wired further down can read them. Set on every bridge,
	// since the sweeper is wired unconditionally below.
	var autoOptimizeNudge chan struct{}
	var autoOptimizeSweepState *sweepStatus[admin.AutoOptimizeSweepCounts]
	// autoOptimizeEnabledFn is the SHARED live predicate: the sweeper asks
	// it whether to do work, and the admin card reports it as `active`.
	// One closure, deliberately — duplicating the gates would let the card
	// claim "active" while every sweep short-circuits, which is the same
	// live-runtime-vs-persisted-config divergence /v1/upscale/stats exists
	// to avoid. autoOptimizeSwitchedOnFn is the operator's three switches
	// without the toolchain, the card's `enabled`: the two differ exactly
	// when sox is unusable, which the card then says.
	var autoOptimizeEnabledFn, autoOptimizeSwitchedOnFn func() bool
	// orphanSweepStatus reads the background orphan-sidecar sweep's refusal
	// latch for the Jobs card. Nil unless the sweep runs (its interval is
	// zero by default), in runServe scope because the sweep is built inside
	// the upscale block and admin.New comes after it.
	var orphanSweepStatus func() integrity.OrphanSweepStatus
	// variantSweepStatus is the variant integrity watcher's, the same way:
	// nil unless the watcher runs (it does by default, hourly).
	var variantSweepStatus func() integrity.VariantSweepStatus
	// Constructed UNCONDITIONALLY — see the analysis pool above for why,
	// and for why always-construct-never-stop avoids the Stop-ordering
	// invariants that make a real pool lifecycle dangerous.
	{
		upscalePool = transcode.NewPool(manifestStore, cfg.Upscale.EffectiveWorkers(), cfg.Upscale.EffectiveQueueCap())
		defer upscalePool.Stop()
		// The live gates of the three kinds, the closures /v1 reads per kind
		// (TestAStaleDownloadRendersUnderTheV1KindGates). The pool asks them
		// when a worker takes a job, so switching a kind off drops the jobs
		// queued for it rather than running the queue to its end (backlog
		// B155; renditionGates.admits says which gate a job answers to), and
		// the stale-rendition heal below reads the same ones.
		kindGates := renditionGates{upscale: upscaleActiveFn, optimize: carPlayOptimizeActiveFn, pcm: dsdRenderActiveFn}
		upscalePool.SetLiveGate(kindGates.admits)
		// Every job the pool runs asks before it writes into its variants
		// directory, refused while it reads as a volume not mounted and the
		// catalog records renditions there (backlog B727).
		upscalePool.SetOutputGuard(renditionOutputGuard{store: manifestStore})
		// v1.3 Coordinator wraps the Pool with per-batch tracking.
		// `RecoverInterruptedBatches` runs synchronously inside
		// NewCoordinator — any rows left in pending/running from a
		// crash mid-batch transition to `interrupted` BEFORE Submit
		// is reachable. The publish closure is wired below after
		// the SSE broker handle is in scope; Pool callbacks are
		// wired alongside.
		var err error
		// Resolver closure: library-relative → absolute via the live
		// api.Server resolver. Without this the Coordinator enqueues
		// JobSpecs with empty SourceAbsPath and every sox run fails
		// (CodeRabbit critical on PR #201).
		// Its stat is what the batch walks compare with each track's row,
		// so a file that changed after its last scan is passed over.
		batchResolver := func(libraryRel string) (string, os.FileInfo, error) {
			return apiSrv.Resolver().ResolveChecked(libraryRel)
		}

		upscaleCoordinator, err = transcode.NewCoordinator(upscalePool, manifestStore, cfg.DataDir, nil, batchResolver)
		if err != nil {
			fmt.Fprintf(stderr, "upscale coordinator: %v\n", err)
			return 1
		}
		// Same cached probe the per-track enqueuer and the admin tile read,
		// so the batch walk refuses sources this host cannot decode
		// instead of enqueuing jobs that are certain to fail.
		upscaleCoordinator.WithSoxInfo(soxCache.snapshot)
		// The DSD-render caps every candidate walk consults, and the
		// scratch dir every DSD JobSpec carries. The caps closure is live
		// (a settings flip applies to the next submit); the scratch dir is
		// the boot value — it is not a hot setting.
		upscaleCoordinator.WithDSDRender(dsdRenderCapsFn).WithRenderTempDir(cfg.Upscale.TempDir)
		// Seed the DB-backed target settings from the YAML bootstrap
		// on first run. Once seeded, admin Settings edits become
		// authoritative; YAML stays the bootstrap-only path.
		if _, _, err := manifestStore.GetUpscaleTarget(ctx); err != nil {
			if errors.Is(err, manifest.ErrUpscaleTargetUnset) {
				rate := cfg.Upscale.EffectiveBootstrapTargetRate()
				bits := cfg.Upscale.EffectiveBootstrapTargetBits()
				if seedErr := manifestStore.SetUpscaleTarget(ctx, rate, bits); seedErr != nil {
					// A shutdown that lands in the seed stops serve before
					// it served anything. That is a requested stop, not a
					// failed start, so it exits as a shutdown does, and a
					// stop leaves the seed one of two errors: the
					// cancellation, from its begin or a statement, or
					// sql.ErrTxDone, from a commit that database/sql's own
					// rollback of the transaction got to first (backlog
					// B662; stoppedBeforeServing takes those and nothing
					// else). The seed is the one start-up database step on
					// ctx (B662's audit, in ops/engineering-log.md);
					// disarmEarlyRollback, the other start-up step on ctx
					// that can exit 1, says its stop itself. A stop is no
					// failed start of an install (backlog B660).
					if stoppedBeforeServing(ctx, seedErr) {
						notAFailedStart = true
						return 0
					}
					fmt.Fprintf(stderr, "seed upscale target: %v\n", seedErr)
					return 1
				}
			}
		}
		// A request for a rendition of a file that changed after its last
		// scan is refused, and queues a rescan of the file's directory so
		// the next request finds the row current (rendition_stamp.go). So
		// does a job that finds its source changed when it starts or
		// before it publishes, a batch walk that passes over such a file,
		// and a download that finds a rendition stale because its source
		// changed. The directory is resolved from the path the row records,
		// through the live resolver. The loop starts below, once the
		// auto-optimize nudge it signals exists.
		rescanner := newSourceRescanner(func(rel string) (string, error) {
			return apiSrv.Resolver().Resolve(rel)
		})
		upscalePool.SetSourceRescan(rescanner.request)
		enqueuer := &upscaleEnqueuerAdapter{
			pool:      upscalePool,
			store:     manifestStore,
			resolver:  apiSrv.Resolver(),
			cfg:       cfg,
			outputDir: liveVariantsDir,
			soxInfo:   soxCache.snapshot,
			dsdCaps:   dsdRenderCapsFn,
			tempDir:   liveRenderTempDir,
			rescan:    rescanner.request,
		}
		apiSrv.WithUpscaleEnqueuer(enqueuer)
		// A download that finds a rendition stale has it rendered again
		// (staleRenditionHeal, backlog B82): with auto-optimize off nothing
		// else does unasked: a batch renders it only when an operator submits
		// one (backlog B100), and a client asks for a new one only once it
		// stops listing the old one. At once when the
		// row is current, after the rescan it asks for when the file is ahead
		// of its row (the rescanner's loop, below, runs that step). The
		// render goes through the enqueuer, under the live gate of the
		// rendition's kind: the closures /v1 reads, never a copy
		// (TestAStaleDownloadRendersUnderTheV1KindGates).
		staleHeal := newStaleRenditionHeal(manifestStore.LookupTrack, rescanner.queue,
			staleRerender{
				enqueue:    enqueuer.enqueueKind,
				open:       kindGates.open,
				suppressed: manifestStore.VariantFailureSuppressed,
				demo:       cfg.Demo.Enabled,
			}.rerender,
			func(rel string) (os.FileInfo, error) {
				_, info, err := apiSrv.Resolver().ResolveChecked(rel)
				return info, err
			})
		apiSrv.WithStaleRendition(staleHeal.observe)
		albumGainResolver, err = wireAlbumGain(upscalePool, manifestStore, enqueuer)
		if err != nil {
			fmt.Fprintf(stderr, "album gain: %v\n", err)
			return 1
		}
		apiSrv.WithBatchCoordinator(&upscaleBatchCoordinatorAdapter{
			coord:     upscaleCoordinator,
			store:     manifestStore,
			outputDir: liveVariantsDir,
		})
		// Variant lifecycle: DELETE /v1/upscale/variants + reactive
		// serve-side cleanup + integrity ticker all share the same
		// store + pool refs. Wired together so the feature flag
		// `deleteVariants` in /v1/health reliably reflects whether
		// the underlying paths are reachable — see api.go's health
		// handler for the gate.
		apiSrv.WithVariantDeleter(&variantDeleterAdapter{store: manifestStore, variantsDir: liveVariantsDir})
		apiSrv.WithInflightDropper(&inflightDropperAdapter{pool: upscalePool})

		// Auto-optimize sweeper: pre-generates CarPlay `optimized-*`
		// variants so iOS never has to play the hi-res source while it
		// waits for one (see cmd/bridge/auto_optimize.go for why the lazy
		// path structurally misses on first play). Its gate is read LIVE
		// per sweep, so an admin Settings flip hot-applies on the next
		// nudge.
		//
		// bgWriters-joined: completions call UpsertVariant, so the
		// sweeper's work must drain before Store.Close() like every other
		// manifest writer.
		// Wired UNCONDITIONALLY, like the pool, not behind a boot read of
		// the switches: autoOptimizeEnabledFn below checks them and the
		// toolchain live, so a boot `if` would buy nothing except making
		// them restart-bound: off→on could not start a sweeper that was
		// never created.
		{
			autoOptimizeNudge = make(chan struct{}, 1)
			autoOptimizeSweepState = &sweepStatus[admin.AutoOptimizeSweepCounts]{}
			postScanNudges = append(postScanNudges, autoOptimizeNudge)
			// The three switches: the master toggle, the optimize kind, and
			// the pre-generation flag. `upscale.enabled` is included even
			// though the pool is wired at boot — an operator can PATCH it
			// off mid-flight, and the sweeper must stop with it.
			autoOptimizeSwitchedOnFn = func() bool {
				live := liveCfg()
				return live.Upscale.Enabled &&
					live.Upscale.EffectiveOptimizeEnabled() &&
					live.Upscale.AutoOptimize.Enabled
			}
			// The sweeper's gate adds the toolchain, through the CarPlay
			// kind's gate. Until 2026-09-28 it was the switches alone, and
			// on a bridge without sox each sweep offered up to maxPerSweep
			// tracks to the pool (the sweeper's decodability check reads a
			// failed probe as "can decode"). Every job failed with a WARN
			// and struck its file, and a third strike suppresses a file
			// from pre-generation for 30 days: a toolchain fault recorded
			// as a fact about the files, which installing sox does not
			// clear, while the card reads "all caught up".
			autoOptimizeEnabledFn = func() bool {
				return carPlayOptimizeActiveFn() && liveCfg().Upscale.AutoOptimize.Enabled
			}
			sweeper := &autoOptimizeSweeper{
				store: manifestStore,
				// apiSrv.Resolver() is the hot-reloading resolver, so a
				// runtime root add/remove is honoured without a restart
				// (same rationale as the upscale enqueuer's).
				resolver:  apiSrv.Resolver(),
				enqueue:   upscalePool.Enqueue,
				outputDir: liveVariantsDir,
				enabled:   autoOptimizeEnabledFn,
				// Same cached probe every other consumer reads, so a source
				// this host can't decode is skipped instead of being
				// re-enqueued and re-failed on every sweep.
				soxInfo: soxCache.snapshot,
				// The DSD-render caps decide whether the sweep's candidate
				// query admits DSD sources at all (the compact tier), and
				// the scratch dir is what the sweep grades its second disk
				// budget on.
				dsdCaps: dsdRenderCapsFn,
				tempDir: liveRenderTempDir,
				maxPerSweep: func() int {
					if live := cfgHolder.Load(); live != nil {
						return live.Upscale.AutoOptimize.EffectiveMaxPerSweep()
					}
					return config.DefaultAutoOptimizeMaxPerSweep
				},
				minFreeBytes: func() int64 {
					if live := cfgHolder.Load(); live != nil {
						return live.Upscale.AutoOptimize.EffectiveMinFreeBytes()
					}
					return config.DefaultAutoOptimizeMinFreeBytes
				},
				// diskFree stays nil: probeFree names the variants dir and the
				// scratch by role. A test sets diskFree.
				lanes: func() int {
					if live := cfgHolder.Load(); live != nil {
						return live.Upscale.EffectiveWorkers()
					}
					return 1
				},
				swept: opts.autoOptimizeSwept,
			}
			autoOptimizeRearm := make(chan struct{}, 1)
			cadenceRearms = append(cadenceRearms, autoOptimizeRearm)
			bgWriters.Add(1)
			go func() {
				defer bgWriters.Done()
				runAutoOptimizeSweeper(scanCtx, sweeper,
					liveInterval((*config.Config).AutoOptimizeInterval),
					autoOptimizeNudge, autoOptimizeRearm, autoOptimizeSweepState)
			}()
		}

		// The rescanner's loop. Each rescan drops the album-gain index, then
		// queues the renders stale downloads asked for while its rows were
		// behind, then nudges the auto-optimize sweep, which renders again
		// what the rows it read made stale; its tick otherwise follows the
		// periodic scan (afterRescan). bgWriters-joined: the scan writes the
		// store, and it runs on scanCtx, which the shutdown cancels.
		var invalidateAlbums func()
		if albumGainResolver != nil {
			invalidateAlbums = albumGainResolver.Invalidate
		}
		afterEachRescan := afterRescan(invalidateAlbums, staleHeal.rescanned, autoOptimizeNudge)
		bgWriters.Add(1)
		go func() {
			defer bgWriters.Done()
			rescanner.run(scanCtx, scanner.ScanSubtree, afterEachRescan)
		}()

		// Periodic integrity sweep: walks `track_variants` on the
		// configured cadence (default 1 h, opt-out via
		// `integrity.variantSweepIntervalSec: 0`) and reconciles
		// rows whose sidecar files no longer exist on disk. Pairs
		// with the reactive open-on-serve cleanup in
		// internal/api/files.go::serveVariant — that path closes
		// the active-playback case immediately; this one catches
		// the not-currently-playing case. The publish closure
		// builds the typed api.UpscaleDeletedEvent so the SSE wire
		// shape stays in lockstep with the operator-driven delete
		// handler. Skipped silently when the interval is ≤ 0.
		// The effective variants dir is passed so the watcher can
		// refuse a sweep when the whole directory reads missing /
		// empty with rows in the catalog (cleanly-unmounted
		// variants volume) instead of mass-deleting every row.
		// Passed as liveVariantsDir, resolved per tick: the dir is
		// hot (POST /api/upscale/variants-dir), and a boot-time
		// snapshot kept this guard probing the volume the operator
		// had moved away from.
		// The relocation threshold is a boot value like the interval
		// beside it: none of the integrity knobs are on the settings
		// page, so there is no live half to split from.
		sweepInterval := cfg.VariantSweepInterval()
		if sweepInterval > 0 {
			variantWatcher := integrity.NewVariantWatcher(
				&integrityVariantListerAdapter{store: manifestStore, baseCtx: scanCtx},
				&integrityVariantReconcilerAdapter{store: manifestStore, baseCtx: scanCtx},
				func(paths, variantIDs []string) {
					apiSrv.EventPublisher().Publish("upscale.deleted", api.UpscaleDeletedEvent{
						Paths:      paths,
						VariantIDs: variantIDs,
						DeletedAt:  time.Now(),
					})
				},
				liveVariantsDir,
				sweepInterval,
				cfg.VariantSweepMaxDeletePercent(),
			)
			stopVariantWatcher := variantWatcher.Start(scanCtx)
			defer stopVariantWatcher()
			variantSweepStatus = variantWatcher.Status
		}

		// Background forward-sweep GC: walks the variants directory
		// for renditions (integrity.ConsiderVariantSidecar, no other
		// file) NOT present in `track_variants.sidecar_path` and
		// unlinks them. Pairs with the operator-triggered
		// `bridge upscale --gc` (cmd/bridge/upscale.go) and, since
		// 2026-09-28, decides as it does: each tick takes the whole
		// tree's inventory and refuses a mass orphaning
		// (integrity.MassOrphanRefusalFor) or a walk that could not list
		// part of the tree (integrity.PartialWalkRefusal) — with no
		// override, where `--gc` has --allow-mass-orphans and
		// --allow-partial-walk — then unlinks a chunk of orphans, trying
		// past any it cannot remove. Like `--gc`, it never runs while a
		// library root and the variants directory overlap
		// (integrity.LibraryLayout, made anew below at each question: the
		// roots the settings file names itself, since BRIDGE_LIBRARY_ROOTS
		// hides a folder the console added there from the next start on,
		// then the ones in effect, a hot setting), nor while it cannot tell
		// the file's: that file does not read or is gone, its name opens
		// another one by then, or the boot could not say which one it read
		// (sweepLibraryLayout). Its refusal reaches the Jobs card
		// through orphanSweepStatus. Opt-in via `cfg.Integrity.OrphanSidecarSweepIntervalSec`;
		// default zero (disabled), skipped silently when ≤ 0. The rules
		// are in CLAUDE.md under "Job pools" (the forward sweep's
		// denominator bullet). The tree to walk is liveVariantsDir,
		// resolved per tick — a boot-time path had this sweeper walking
		// the directory the operator moved away from while new sidecars
		// landed where it never looked. The refusal threshold is the
		// variant watcher's, a boot value like the interval: none of the
		// integrity knobs are on the settings page.
		gcInterval := cfg.OrphanSidecarSweepInterval()
		if gcInterval > 0 {
			orphanSweeper := integrity.NewOrphanSidecarSweeper(
				&integritySidecarListerAdapter{store: manifestStore},
				liveVariantsDir,
				gcInterval,
				cfg.VariantSweepMaxDeletePercent(),
			)
			orphanSweeper.SetLibraryLayout(func() (integrity.LibraryLayout, error) {
				return sweepLibraryLayout(liveCfg, *configPath, cfgBootFile, config.ReadConfigBytes)
			})
			stopOrphanSweeper := orphanSweeper.Start(scanCtx)
			defer stopOrphanSweeper()
			orphanSweepStatus = orphanSweeper.Status
		}
	}

	// THE post-scan hook — one registration fanning out to every sweeper
	// that asked for a nudge (see postScanNudges). Registered here, after
	// both the analysis and auto-optimize blocks have appended, because
	// SetPostScanHook REPLACES rather than appends.
	//
	// Landing after RunPeriodic already started is the pre-existing,
	// intended pattern: Scanner.postScanHook is an atomic.Pointer
	// specifically so boot-time wiring can't race an in-flight startup
	// scan, and each sweeper's settle-delay-then-sweep covers a startup
	// scan that finished before this line ran.
	//
	// The sends are non-blocking on buffered-1 channels, so the hook
	// stays cheap enough for the scanner goroutine as its contract
	// requires — a pending nudge coalesces with the sweep it would have
	// triggered.
	if len(postScanNudges) > 0 || albumGainResolver != nil {
		nudges := postScanNudges // capture; the slice isn't appended to after this
		albumGains := albumGainResolver
		scanner.SetPostScanHook(func() {
			// A scan is when album membership changes: the next DSD render
			// rebuilds the album-level gain's index. A mutex and a nil
			// store, so the hook stays as cheap as its contract requires.
			if albumGains != nil {
				albumGains.Invalidate()
			}
			for _, ch := range nudges {
				select {
				case ch <- struct{}{}:
				default:
				}
			}
		})
	}

	// /v1/upscale/stats wiring. Always registered so a client can
	// read a clean "feature off" state on bridges where the operator
	// hasn't enabled upscaling — the contract the admin tile keeps.
	// The adapter mirrors the admin /api/upscale/stats handler so the
	// operator's Settings page and a bearer-token client read the same
	// numbers (the app's upscaling section that polled it is gone).
	//
	// Three sources combined:
	//   1. Live pool counters — only while the live upscale gate is
	//      open (upscaleActiveFn: the flag AND a usable sox). The
	//      long-lived Pool stays alive whatever the gate says, so the
	//      gate, not the pool, decides; reading the same closure as
	//      /v1/health.upscaleEnabled is what keeps the two in lockstep,
	//      which reading the flag alone did not on a host without sox.
	//   2. Cached-variants count + total bytes from `track_variants`
	//      — survives across restarts and reflects historical work,
	//      so it stays non-zero when the feature was disabled without
	//      `--gc`. SQL failure degrades to "0 cached" with a logged
	//      warning rather than turning the whole response into a 5xx.
	//   3. Sox availability — soxCache.precheck, the one TTL-cached
	//      probe the gate in (1) reads and the admin tile reads too, so
	//      `soxAvailable` and `enabled` answer from the same probe, here
	//      and on the console.
	upscaleStats := &upscaleStatsAdapter{
		pool:        func() *transcode.Pool { return upscalePool },
		enabled:     upscaleActiveFn,
		soxPrecheck: soxCache.precheck,
		store:       manifestStore,
	}
	apiSrv.WithUpscaleStats(upscaleStats)

	// SSE upstream-publisher wiring. The broker started at line 992
	// (StartEventBroker) is now ready; hook the two upstream services
	// (transcode pool, pairing store) to publish state-change events
	// to it. Both use a setter pattern post-construction because
	// pairingStore is built before apiSrv (chicken-and-egg with the
	// broker reference), and the upscalePool snapshot needs the
	// upscaleStatsAdapter built above.
	//
	// Pool fires onStateChange after each job transition (enqueue,
	// completion, sox-fail, store-fail). The closure captures the
	// `upscaleStats` adapter so the published payload is identical
	// to what `/v1/upscale/stats` returns — iOS reuses the same
	// decoder across SSE and polling transports.
	if upscalePool != nil {
		broker := apiSrv.EventPublisher()
		upscalePool.SetOnStateChange(func() {
			// SSE publisher fires from a single long-lived
			// goroutine. A wedged CountVariants query inside
			// UpscaleStatsSnapshot would otherwise block all
			// subsequent SSE deliveries (job completions, batch
			// updates, etc.). 2 s is the same budget the
			// /v1/upscale/stats HTTP route uses for the same
			// query. Gemini Medium on PR #218.
			//
			// `defer cancel()` (vs. explicit `cancel()` after the
			// Snapshot call) keeps the cleanup robust against a
			// future panic or early-return between the WithTimeout
			// and the Snapshot. Matches the project-wide convention
			// for `context.WithTimeout` (mirror of the four
			// `defer cancel()` sites at lines 1900-1977 below).
			// Gemini Medium on PR #219.
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			snap, err := upscaleStats.UpscaleStatsSnapshot(ctx)
			if err != nil {
				// Drop the publish — pushing a partial snapshot
				// (zero cachedVariants on timeout) would cause
				// iOS clients to flash "feature off" briefly
				// before the next successful poll. The
				// degrade-and-log policy lives inside the
				// adapter; here we just suppress the event.
				logger.Debug("upscale.stats SSE: snapshot timed out", "err", err)
				return
			}
			broker.Publish("upscale.stats", snap)
		})
		// Wire the Coordinator's SSE publish closure now that the
		// broker is in scope. Coordinator was constructed earlier
		// (with publish=nil) to keep `RecoverInterruptedBatches`
		// running BEFORE we accept any pool callbacks.
		if upscaleCoordinator != nil {
			upscaleCoordinator.SetPublish(func(evt transcode.BatchProgressEvent) {
				broker.Publish("upscale.batch", evt)
			})
		}
		// Per-job completion fires after UpsertVariant commits. The
		// pool passes primitives so it never imports the api package;
		// the closure builds the typed wire shape here. Topic name is
		// flat alphanumeric+dot per the broker convention (sister to
		// "upscale.stats" / "pairing.<id>"). iOS gates ladder rungs on
		// the "upscaleCompleteEvents" capability flag advertised in
		// /v1/health, so pre-feature iOS clients won't observe this
		// event yet.
		upscalePool.SetOnJobComplete(func(path, variantID string, sampleRate, bitsPerSample int, durationSeconds float64, batchID uuid.UUID, completedAt time.Time) {
			broker.Publish("upscale.complete", api.UpscaleCompleteEvent{
				Path:          path,
				VariantID:     variantID,
				SampleRate:    sampleRate,
				BitsPerSample: bitsPerSample,
				CompletedAt:   completedAt,
			})
			// v1.3 batch attribution: forward to the Coordinator's
			// callback so the owning `upscale_batches` row's
			// `processed_files` counter advances. The Coordinator
			// no-ops on zero batchID (legacy per-track jobs from the
			// pre-v1.3 `POST /v1/upscale` path).
			if upscaleCoordinator != nil {
				upscaleCoordinator.OnJobComplete(path, variantID, sampleRate, bitsPerSample, durationSeconds, batchID, completedAt)
			}
		})
		// v1.3 per-job failure callback. Used by the Coordinator to
		// bump `failed_files` on the owning batch's row AND surface
		// the redacted error string to the admin Jobs page via the
		// `upscale.batch` SSE event.
		upscalePool.SetOnJobFailed(func(path, variantID, errMsg string, durationSeconds float64, batchID uuid.UUID, failedAt time.Time) {
			if upscaleCoordinator != nil {
				upscaleCoordinator.OnJobFailed(path, variantID, errMsg, durationSeconds, batchID, failedAt)
			}
		})
		// A job the pool dropped because its kind's gate closed before a
		// worker reached it (backlog B155): its batch stops waiting on it and,
		// once nothing else is left, ends cancelled. No upscale.complete goes
		// out for it, as none goes out for a failure.
		upscalePool.SetOnJobDropped(func(path, variantID string, batchID uuid.UUID, droppedAt time.Time) {
			if upscaleCoordinator != nil {
				upscaleCoordinator.OnJobDropped(path, variantID, batchID, droppedAt)
			}
		})
	}

	// Pairing store fires onStateChange after Approve / Decline /
	// timer-driven Pending→Expired. The closure builds an
	// `api.PairingStateEvent` from the Request snapshot — same wire
	// shape `/v1/pairing/{id}` returns. TTLSecondsRemaining is
	// computed exactly the way Store.Poll computes it (deadline =
	// CreatedAt + ttl, floor at zero). Token / TokenID land only
	// for the Approved state per the existing wire contract.
	bridgeStartedAtUnix := apiSrv.StartedAt().UnixMilli()
	// Use the live store's TTL rather than the package default — if
	// pairing.NewStore was constructed with a custom TTL via Options
	// (or a future config field), this closure must match. Gemini bot
	// review on PR #136 caught the fragility of the package-constant
	// reference.
	pairingTTL := pairingStore.TTL()
	pairingStore.SetOnStateChange(func(snap pairing.Request) {
		ev := api.PairingStateEvent{
			Status:           snap.State.String(),
			BridgeStartedAt:  bridgeStartedAtUnix,
			VerificationCode: snap.VerificationCode,
		}
		if snap.State == pairing.StatePending {
			deadline := snap.CreatedAt.Add(pairingTTL)
			rem := time.Until(deadline)
			if rem < 0 {
				rem = 0
			}
			ev.TTLSecondsRemaining = int(rem / time.Second)
		}
		if snap.State == pairing.StateApproved {
			ev.Token = snap.RawToken
			ev.TokenID = snap.TokenID
		}
		apiSrv.EventPublisher().Publish("pairing."+snap.ID, ev)
	})

	tlsConfig := &tls.Config{
		GetCertificate: certManager.Get,
		MinVersion:     tls.VersionTLS12,
	}
	// Merge autocert's required ALPN proto-id ("acme-tls/1") into
	// the public API listener's NextProtos so LE's TLS-ALPN-01
	// challenge handshake finds the right path.
	//
	// **MUST include "h2" + "http/1.1" explicitly** when NextProtos
	// is non-empty (Gemini-high security review on PR #293).
	// `http.Server.serveTLS` auto-adds these only when
	// `TLSConfig.NextProtos == nil`; once we set it to anything
	// (e.g. just `acme-tls/1`), the auto-add is suppressed and
	// modern browsers fail to negotiate HTTP/2 against the public
	// API. Loopback installs (extra==nil) skip this branch entirely
	// and see byte-identical handshake behaviour.
	if extra := certManager.NextProtos(); len(extra) > 0 {
		tlsConfig.NextProtos = append([]string{"h2", "http/1.1"}, extra...)
	}

	// apiHandler is the API handler a listener serves: a fresh mux per
	// call over the server's shared state (its rate limiters are the
	// server's), as apiSrv.Handler() is, wrapped for a boot test that
	// asked (serveOpts.wrapAPIHandler).
	apiHandler := func() http.Handler {
		if opts.wrapAPIHandler != nil {
			return opts.wrapAPIHandler(apiSrv.Handler())
		}
		return apiSrv.Handler()
	}

	// Event streams select on this context. Ordinary requests do not
	// inherit it: Shutdown lets those finish inside the grace. The
	// tailnet servers share this handler, so one call covers both.
	apiSrv.EndEventStreamsWhen(ctx)

	httpSrv := &http.Server{
		Addr:      cfg.ListenAddress,
		Handler:   apiHandler(),
		TLSConfig: tlsConfig,
		// Defence-in-depth against slow-loris / half-open sockets.
		// WriteTimeout is deliberately left UNSET (zero) because
		// `/v1/download` streams multi-GB DSD files to iOS (and needs
		// many minutes under slow Wi-Fi / Tailscale relays); setting
		// WriteTimeout would cut the response mid-flight and crash
		// Hugo 2's DoP lock. ReadHeaderTimeout + ReadTimeout guard the
		// request side only; IdleTimeout drains kept-alive connections.
		//
		// ReadHeaderTimeout tightened from 10s to 5s (PR-C audit
		// follow-up). A legitimate request completes its header
		// transmission in well under a second on every supported
		// network (LAN, Tailscale, Wi-Fi over mobile); 5s leaves
		// ample headroom for the slowest legitimate clients while
		// halving the slot-occupation window a slowloris attacker
		// can hold per connection. ReadTimeout (60s) covers the
		// body-read window for `POST /v1/pairing/requests` (4 KiB
		// max body, easily comfortable inside 60s under any sane
		// network).
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       60 * time.Second,
		IdleTimeout:       120 * time.Second,
		// No BaseContext. Shutdown does not cancel a handler, and the
		// event streams select on the serve context themselves
		// (EndEventStreamsWhen, set above). Parenting every request
		// here would cancel a manifest page and a favorites write the
		// moment a stop begins. A download still occupies the grace:
		// ServeContent does not read the request context.
	}

	// Admin console: plain HTTP on a loopback address (default
	// 127.0.0.1:7789). Shares the api server's Resolver so hot-add/remove
	// of library roots lands on both sides in lockstep.
	//
	// *configPath was already resolved AND absolutised at the top of
	// runServe, as written: cleaning it here (filepath.Abs) would name
	// another file than the one serve loaded for a name with a `..` after a
	// link, and the console would lock and save that one.
	absCfgPath := *configPath
	// Shared instance across the admin tile AND the api server: the
	// api layer's `/v1/health.endpoints` advertising in tsnet mode
	// queries this same source for the embedded node's MagicDNSName +
	// tailnet IPs (5s TTL cached at the api boundary). Constructed
	// once so the per-source state (rare LastError stickiness, etc.)
	// stays consistent across both consumers.
	tailscaleAdminSrc := newTailscaleAdminSource(tailscaleAuto, tsnetServer, absCfgPath, cfgHolder)
	apiSrv.SetTailscaleStatus(tailscaleAdminSrc)

	// Admin auth (public mode only). adminauth.Store holds the
	// bcrypt-hashed credentials + in-memory session state; the
	// rate limiter caps failed-login attempts per (clientIP,
	// username). In loopback mode both stay nil and the admin
	// middleware is a passthrough — preserves the historical
	// no-auth contract.
	//
	// Public-mode refuse-to-start: if `deployment.mode: public`
	// is set but no admin credentials have been minted yet (no
	// `bridge init --public` run, no `bridge admin reset-password`),
	// surface a clear error rather than serve unauthenticated
	// traffic.
	var adminAuthStore *adminauth.Store
	var loginLimiter *adminauth.RateLimiter
	if cfg.IsPublic() {
		adminAuthPath := filepath.Join(cfg.DataDir, adminauth.FileName)
		adminAuthStore, err = adminauth.OpenStore(adminAuthPath)
		if err != nil {
			fmt.Fprintf(stderr, "adminauth: open %s: %v\n", adminAuthPath, err)
			return 1
		}
		// Seed from the environment before refusing. On a host nobody
		// has a shell on, `bridge admin reset-password` is not a step
		// anyone can take — reading the credential from the platform's
		// own secret mechanism is how a bridge gets provisioned without
		// a human at the keyboard. Only ever seeds an EMPTY store, so a
		// configured bridge whose environment still carries the variable
		// is not reset on every restart.
		if seeded, err := adminAuthStore.SeedFromEnv(); err != nil {
			fmt.Fprintf(stderr, "adminauth: seed from %s: %v\n", adminauth.SeedSource(), err)
			return 1
		} else if seeded {
			fmt.Fprintf(stderr, "adminauth: admin credential seeded from %s (user %q)\n",
				adminauth.SeedSource(), adminAuthStore.Username())
		}
		if !adminAuthStore.IsInitialised() {
			fmt.Fprintf(stderr, "adminauth: no admin credentials at %s — set BRIDGE_ADMIN_PASSWORD (or BRIDGE_ADMIN_PASSWORD_FILE), or run `bridge admin reset-password` (or `bridge init --public` on a fresh install)\n", adminAuthPath)
			return 1
		}
		loginLimiter = adminauth.NewRateLimiter()
		defer loginLimiter.Stop()
		// Land debounced session activity, the auth.Store.FlushLastUsed
		// convention. Without it a session touched seconds before exit
		// reloads with a stale LastUsedAt and expires that much earlier.
		defer func() {
			if err := adminAuthStore.FlushSessions(); err != nil {
				fmt.Fprintf(stderr, "adminauth: flush sessions on shutdown: %v\n", err)
			}
		}()
	}

	// Admin TLS wiring (public mode + direct-TLS path only). When
	// IsPublic() && !AdminTLSTerminatedByProxy, wrap the admin
	// listener via certManager's AdminTLSConfig — the same SNI
	// switcher fronts both the public API and the admin
	// console. Loopback installs and reverse-proxy deployments
	// stay on plain HTTP (the proxy fronts TLS; the bridge
	// serves on a private interface).
	var adminTLSConfig *tls.Config
	adminScheme := "http"
	if cfg.IsPublic() && !cfg.Deployment.AdminTLSTerminatedByProxy {
		adminTLSConfig = certManager.AdminTLSConfig()
		adminScheme = "https"
	}
	// Autocert status closure for the admin tile / API endpoint.
	// Nil-safe: when autocert isn't wired, returns the
	// "disabled" snapshot (admin tile hidden, /api returns
	// disabled shape).
	autocertStatusClosure := func() admin.AutocertStatusSnapshot {
		if acmeManager == nil {
			return admin.AutocertStatusSnapshot{}
		}
		st := acmeManager.Status()
		return admin.AutocertStatusSnapshot{
			Domain:      st.Domain,
			CertPresent: st.CertPresent,
			NotAfter:    timePtrIfSet(st.NotAfter),
			LastError:   st.LastError,
			LastCheck:   timePtrIfSet(st.LastCheck),
		}
	}

	// PR 4 hot-reload callbacks. The Settings PATCH path fires
	// these after persisting the new config so the runtime
	// flips into the new posture without a restart.
	//
	// **atomic.Pointer indirection** is load-bearing on two
	// fronts (Gemini High + CodeRabbit Major on PR #294):
	//   1. Race-safe across the admin-Serve goroutine (which
	//      may receive a PATCH before main reaches the
	//      net.Listen step below) and the main goroutine
	//      that populates the pointer post-listener.
	//   2. **Catch-up apply**: if a PATCH arrives during the
	//      startup window, the callback records the desired
	//      state in `mdnsDesired` (atomic.Bool) — the
	//      post-listener init reads this and applies the
	//      latest desired state to the freshly-created
	//      lifecycle, so config-on-disk and runtime stay in
	//      lockstep.
	var mdnsLife atomic.Pointer[mdnsLifecycle]
	var mdnsDesired atomic.Pointer[bool] // nil = no override pending
	mdnsToggleCallback := func(b bool) {
		// Capture desired state for the startup-window catch-up.
		v := b
		mdnsDesired.Store(&v)
		if ml := mdnsLife.Load(); ml != nil {
			ml.Set(b)
		}
	}
	tailscaleDisableCallback := func() {
		if tailscaleAuto != nil {
			tailscaleAuto.Disable()
		}
	}

	// Upload staging. Roots are read LIVE from the scanner rather than
	// snapshotted, so an admin root add/remove applies without a restart —
	// the same reason the api server borrows a hot-reloading Resolver.
	//
	// The console opens it by cfg.Upload.Enabled, read per request by its
	// handlers; the subsystem is wired unconditionally so the setting
	// hot-applies (WIRED vs ACTIVE). cfg.Upload.Receiver, read once, opens the
	// same manager to another bridge (startUploadReceiver).
	// Trash. Built BEFORE the upload manager because upload's 507 reports
	// what emptying the trash would free, and an Option cannot be handed a
	// manager that does not exist yet. The gate is read LIVE on every mutating call, so
	// library.allowDelete hot-applies; a nil gate would fail closed, which is
	// the right direction for the only thing in the bridge that removes
	// library content.
	//
	// Both writers refuse a write under a library root that reads as a volume
	// not mounted (backlog B776): the guard asks the look the watcher holds a
	// root by, of the deepest root that owns each path a request would write,
	// before anything is written.
	writeGuard := scanner.WriteGuard(scanCtx)
	trashMgr := trash.New(
		scanner.Roots,
		// The SAME resolver every byte route uses. A path names its own root;
		// this is what reads that, and handing trash a second copy of the
		// mapping is the defect it was built to close.
		apiSrv.Resolver(),
		func() bool {
			live := cfgHolder.Load()
			return live != nil && live.Library.AllowDelete
		},
		time.Duration(cfg.Library.TrashTtlSeconds)*time.Second,
		trash.WithRootGuard(writeGuard),
	)
	// bgWriters-joined for the same reason the upload sweeper is: it unlinks
	// files inside a library root.
	bgWriters.Add(1)
	go func() {
		defer bgWriters.Done()
		trashMgr.RunSweeper(scanCtx, trashSweepInterval)
	}()

	uploadMgr := upload.NewManager(upload.Config{
		MaxFileBytes:    cfg.Upload.MaxFileBytes,
		MaxSessionFiles: cfg.Upload.MaxSessionFiles,
		MinFreeBytes:    cfg.Upload.MinFreeBytes,
		SessionTTL:      time.Duration(cfg.Upload.SessionTTLSeconds) * time.Second,
		ChunkBytes:      cfg.Upload.ChunkBytes,
	}, scanner.Roots,
		// Without this every 507 answered `reclaimableBytes: 0` — the one
		// value the field exists to be non-zero for. The comment on it says it
		// "lets the UI turn a dead end into 'empty trash and resume'", and it
		// had no production caller at all: the option was passed only by two
		// tests, which is why they were green.
		upload.WithReclaimable(trashMgr.Reclaimable),
		upload.WithStagingDir(cfg.Upload.StagingDir),
		upload.WithLibraryLimitFile(cfg.Upload.LibraryLimitFile),
		upload.WithDataDir(dataDir),
		upload.WithRootGuard(writeGuard),
		upload.WithReceipts(manifestStore),
		receiverProof(cfg, manifestStore))
	// A restore and a commit of one path share the commit's destination lock.
	// Trash is built first (the 507 needs it), so the bind is applied after
	// the upload manager exists.
	trash.WithDestinationLock(uploadMgr.LockDestination)(trashMgr)
	// bgWriters-joined: the sweeper unlinks staged files inside a library
	// root, so it must finish before Store.Close the same way every other
	// background writer does.
	bgWriters.Add(1)
	go func() {
		defer bgWriters.Done()
		uploadMgr.RunSweeper(scanCtx, uploadSweepInterval)
	}()

	// The player checklist (Player, DAC, Music, Phone) for the dashboard's
	// panel and the console's doctor: one source, over this process's own
	// GET /v1/outputs builder, with its caches and its lazy MPD session,
	// so the console reads the box the way the app does. Its DAC line reads
	// the player's gate as serve decided it at boot (B1022), since the body
	// lists the player's element only once the player has an identity.
	checklistSrc := outputChecklistSource{
		Active:          apiSrv.LocalOutputsActive,
		Outputs:         apiSrv.LocalOutputsResponse,
		Roots:           apiSrv.Resolver().Roots,
		LoopbackBaseURL: outLoop.BaseURL,
		LoopbackErr:     outLoop.StartErr,
		Tokens:          store.List,
		BridgePlayerOn:  playerView.Enabled,
	}
	if opts.tokensWired != nil {
		opts.tokensWired(uploadTokens, updOpts.TokenSnapshot, checklistSrc.Tokens, retention.liveToken)
	}
	// The console's doctor reads its own process's home-network socket
	// (backlog B989) through this, set once the console exists.
	var consoleLANServer atomic.Pointer[admin.Server]
	adminSrv, err := admin.New(admin.Deps{
		CfgHolder:    cfgHolder,
		CfgPath:      absCfgPath,
		Auth:         store,
		UploadTokens: uploadTokens,
		Manifest:     manifestStore,
		Scanner:      scanner,
		Upload:       uploadMgr,
		TrashManager: trashMgr,
		Trash:        trashMgr.Reclaimable,
		Resolver:     apiSrv.Resolver(),
		Fingerprint:  fingerprint,
		// Pairing-QR baker asks the SNI cert switcher what fingerprint a
		// device will capture when it dials a given host, so a public-mode
		// QR advertises the autocert LE fingerprint (what the device sees)
		// instead of the self-signed LAN pin (which it never would).
		FingerprintForHost: certManager.FingerprintForServerName,
		// Web player runtime deps (cmd/bridge/player_wiring.go). All
		// three are nil-safe on the admin side; nil means the player
		// degrades (no routed playback, unknown upstream state, no
		// update interlock) rather than failing.
		ProxyUPnPAudio:       playerUPnPAudioAdapter(upnpLC, logger),
		UPnPHostOnline:       playerHostOnlineAdapter(upnpLC),
		UPnPSources:          playerUPnPSourcesAdapter(upnpLC, cfgHolder),
		UPnPWalkProgress:     playerUPnPWalkAdapter(upnpLC),
		BeginPlaybackSession: playerSessionAdapter(sessions),
		DirectMedia:          directMediaGuard,
		AdminAuth:            adminAuthStore,
		LoginLimiter:         loginLimiter,
		TLSConfig:            adminTLSConfig,
		AutocertStatus:       autocertStatusClosure,
		MDNSToggle:           mdnsToggleCallback,
		TailscaleDisable:     tailscaleDisableCallback,
		TailscaleRunning:     tailscaleAdminSrc.running,
		StartedAt:            time.Now().UTC(),
		ScanCtx:              scanCtx,
		// The same cancel SIGINT and SIGTERM reach, marked so serve exits
		// with supervision.RestartExitCode, which launchd and the SCM
		// relaunch where they do not relaunch an exit 0 (backlog B201).
		Restart: restart.request,
		// Same tracker the auto-installer gates on before swapping a
		// binary — the admin restart path simply never consulted it.
		InflightSessions: sessions.Inflight,
		// UPnP upstream admin surface (Bridge PR E). Nil when the
		// feature is disabled — admin handlers return a clean 404 +
		// the Devices page hides the card. ctx is passed so async
		// rescans inherit the bridge's run-scope (a request-context
		// would cancel the walk when the operator's browser
		// disconnects).
		UPnPUpstream:  upnpLC.installAdminAdapter(ctx, cfgHolder, absCfgPath, manifestStore, upnpLC.ingester),
		Updater:       updAdapter,
		BackupSources: backupSources,
		LogPath:       adminLogPath(),
		Tailscale:     tailscaleAdminSrc,
		// The pairing QR's `urls=` list and the Settings "Reachable
		// endpoints" panel read the SAME enumeration /v1/health serves —
		// including the Tailscale MagicDNS + tailnet IPs that only the api
		// layer appends (from tailscaleAdminSrc, above). Unwired, there is
		// no list at all: the QR carries the operator's primary alone and
		// the panel renders empty — deliberately not the admin's old
		// host-network walk, which is the no-Tailscale shape both shipped
		// in from PR #269 until 2026-09-20 (see advertisedEndpoints).
		Endpoints:       apiSrv.ReachableEndpoints,
		PairingCodes:    pairingCodes,
		Pairing:         pairingStore,
		IsSupervised:    supervision.IsSupervised(),
		UpscalePrecheck: soxCache.precheck,
		UpscaleSoxFLAC:  soxCache.flac,
		// Backs the Inspector's no_decoder badge from the SAME probe and the
		// SAME check the enqueue gates use, so a tile can't say "eligible"
		// about a source the batch walk would refuse, nor "no decoder" about
		// one it would take. One check for each request.
		SoxCanDecode: func() func(string) bool {
			return transcode.DecodeCheck(transcode.SnapshotOrOpen(soxCache.snapshot))
		},
		// The live analysis gate (the flag AND a usable sox, read per
		// call), so the admin tile's `enabled` matches /v1/health's
		// `waveform` flag rather than the persisted config flag.
		AnalysisActive: analysisActiveFn,
		// Analysis pool + sweeper surfaces, wired on every bridge: the
		// pool and the sweeper exist whatever the gate says (#781), and
		// the pool runs no job a worker takes while it is closed (B155).
		// The console leaves the pool's counters out while the gate is
		// closed, as the upscale tile does, and keeps the sweeper's
		// last-run lines.
		AnalysisPoolStats: analysisPoolStatsClosure(analysisPool),
		// Ports this process bound, so the console's preflight answers
		// the port checks from knowledge rather than a bind probe that
		// can only fail against our own listeners.
		DoctorRun: adminDoctorRunnerForServing(absCfgPath, ownedListenPorts(cfg), checklistDoctorChecks(checklistSrc), doctorDAC, hostLogs(),
			func() (admin.ConsoleLANState, int) {
				return consoleLANServer.Load().ConsoleLAN(), consoleLANPortOf(cfg)
			},
			// The direct-media state serve's own reader publishes, beside the
			// settings it started with, judged when the console asks
			// (backlog B1004 PR 3a), and the signer's health, asked through
			// serve's own resolver (PR 3c).
			servingDirectMediaChecks(cfg, readerSnapshot(directMediaState), time.Now, apiSrv.MediaResolver())),
		OutputChecklist:       consoleOutputChecklist(checklistSrc),
		PlayerOutput:          playerConsole,
		PlayerControl:         playerControl,
		CloudCopy:             cloudCopy,
		CloudCopyShut:         cloudCopyShut,
		AnalysisSweep:         analysisSweepClosure(analysisSweepState),
		TriggerAnalysisSweep:  nudgeTriggerClosure(analysisNudge),
		AnalysisSchemaVersion: analyze.WaveformSchemaVersion,
		// Fingerprint job card: always wired so a feature-off bridge still
		// explains WHY (config flag + degraded reason). The trigger is wired
		// on every bridge too, since the sweeper runs on every bridge (its
		// gate is live); a nudge while the feature is inactive wakes a pass
		// that stands down, as the analysis trigger's does.
		FingerprintState: fingerprintStateClosure(
			func() bool { return liveCfg().Fingerprint.Enabled },
			fingerprintReady, fingerprintDegradedReason, fingerprintSweepState),
		TriggerFingerprintSweep: nudgeTriggerClosure(fingerprintNudge),
		// Auto-optimize card + trigger. Both nil unless the sweeper is
		// wired, which since #781 is every bridge. `enabled` is the
		// operator's switches and `active` the sweeper's own gate, both
		// read live; the two differ only when sox is unusable, and the
		// card then says so (degradedReason "sox_missing") rather than
		// reading as switched off.
		AutoOptimizeState:        autoOptimizeStateClosure(autoOptimizeSwitchedOnFn, autoOptimizeEnabledFn, autoOptimizeSweepState),
		TriggerAutoOptimizeSweep: nudgeTriggerClosure(autoOptimizeNudge),
		TriggerDuplicatesPass:    nudgeTriggerClosure(duplicatesNudge),
		// Free-space probe for the database compaction guard. Injected
		// because internal/manifest cannot import internal/transcode (the
		// dependency runs the other way) and internal/admin deliberately
		// imports neither.
		DBFreeBytes: func(dir string) (int64, error) {
			return transcode.AvailableDiskSpaceNearest(dir, transcode.ProbeRoleData)
		},
		FingerprintDegraded: fingerprintDegradedReason,
		// Fan-out over every cadence loop. Captured by value: the slice
		// is fully appended by this point (every sweeper is wired above),
		// so the closure sees the complete set.
		TriggerCadenceRearm: func(chans []chan struct{}) func() {
			if len(chans) == 0 {
				return nil
			}
			return func() {
				for _, c := range chans {
					select {
					case c <- struct{}{}:
					default: // buffered-1; a pending rearm already covers this
					}
				}
			}
		}(cadenceRearms),
		// The update check's switch changed (backlog B761): the updater
		// stops every check and install under way for an off, and rearms
		// its cadence for an on.
		UpdateChecksSwitched: upd.ChecksSwitched,
		// A save that turns update checks off takes the install marker's lock
		// first, and is decided under it (backlog B761's round 3); its wait as
		// checksOffWait says (backlog B831).
		UpdateChecksOffSave: updateChecksOffSave(cfg.DataDir, binaryPath, *configPath, opts.backupProbeTimeout, checksOffWait),
		// So does one that turns the copy to 1-bit Cloud on, which is refused while
		// this version is on trial after its install (backlog B2023).
		CloudCopyOnSave:    cloudCopyOnSave(cfg.DataDir, checksOffWait),
		DuplicatesSweepRun: jobRunClosure(duplicatesSweepState),
		// The orphan sweep's and the variant watcher's refusal latches, so
		// the Jobs card says each is refusing rather than "on" (nil when the
		// sweep does not run).
		OrphanSweepStatus:  orphanSweepStatus,
		VariantSweepStatus: variantSweepStatus,
		// Last/next-run recorders for the smart-mix + backup cards (nil
		// when the respective loop isn't running).
		SmartMixRun: jobRunClosure(smartMixRunState),
		BackupRun:   jobRunClosure(backupRunState),
		// Artist-image coverage source for the dashboard enrichment card —
		// one ReadDir over the shared artwork cache dir, called behind the
		// admin's 60s enrichment-meta TTL (never per-tick).
		ArtistImages: func() (map[string]string, error) {
			return enrich.CachedArtistImages(artworkDir)
		},
		// Why the enricher stopped short, by bounded reason. In-memory and
		// process-lifetime — it answers "is this library unmatchable, or is
		// the matcher broken?", which the aggregate miss count cannot.
		EnrichSkipReasons: enricher.SkipReasons,
		// "Retry missing" harvest nudge: zeroing the last-submit stamp makes
		// the harvest client's next tick re-submit the full library (Atlas
		// re-attempts unresolved bios/descriptions; submit is idempotent).
		// nil-equivalent when harvest isn't wired: returns false.
		HarvestForceSubmit: func() bool {
			if harvestState == nil {
				return false
			}
			if err := harvestState.SetLastSubmit(harvestState.Snapshot().AtlasBaseURL, time.Time{}); err != nil {
				logger.Warn("enrichment retry: reset harvest submit stamp", "err", err)
				return false
			}
			return true
		},
		// The in-process half of "Retry missing" for fingerprinting. The
		// persisted no-match verdict and this cache suppress the same
		// candidates, and the sweeper reads the cache first, so a retry that
		// cleared only the database would not re-open a file answered this
		// session. The cache is built on every bridge, whatever the switch
		// says (fingerprintCache above), so the nil arm is only defensive.
		FingerprintForget: func(prefix string) int {
			if fingerprintCache == nil {
				return 0
			}
			return fingerprintCache.Forget(prefix)
		},
		// Inspector byte-route path resolvers (loopback-only routes;
		// ids are regex-validated in the handlers before these run).
		// Cover + artist-image paths are wired unconditionally — the
		// caches exist with or without Atlas (CAA / local extraction).
		// Booklet closures are gated on the harvest client, mirroring
		// the /v1/health `booklets` flag condition.
		ArtworkPath: func(mbid string, size int) string {
			return enrich.ArtworkCachePath(artworkDir, mbid, size)
		},
		ArtistImagePath: func(mbid string) string {
			return enrich.ArtistImagePath(artworkDir, mbid)
		},
		// Derived serve tiers for the web player's grids. The key is
		// already regex-validated by the handler; validate again here,
		// because this is the function that joins a path. Anything
		// outside the two shapes the artwork routes admit returns "",
		// which the caller reads as "no derivation" and answers from the
		// normal size ladder.
		ArtworkThumbPath: func(key string, size int) string {
			if !thumbKeyPattern.MatchString(key) || size <= 0 || size > 4096 {
				return ""
			}
			return filepath.Join(artworkDir, manifest.ThumbsDirName,
				fmt.Sprintf("%s-%d.jpg", key, size))
		},
		BookletPath: func() func(string) string {
			if harvestClient == nil {
				return nil
			}
			return func(mbid string) string { return api.BookletPath(bookletsDir, mbid) }
		}(),
		BookletNudge: func() func(string) {
			if harvestClient == nil {
				return nil
			}
			return harvestClient.NudgeBookletFetch
		}(),
		UpscaleStats: func() *admin.UpscalePoolStats {
			// Snapshot the pool's live counters while the feature is
			// active, and nil otherwise, so the admin handler omits the
			// `pool` field (and reports `enabled: false`) rather than
			// surfacing zero-padded clutter on the Settings page.
			// "Active" is the live upscale gate, the closure
			// /v1/health's `upscaleEnabled` reads (the flag AND a
			// usable sox): the long-lived Pool is alive whatever the
			// operator's switch says, so the gate decides. It read the
			// flag alone until 2026-09-28, so the tile, and the Settings
			// chip that takes its verdict from it, said "active" on a
			// bridge with no sox while health said off.
			if upscalePool == nil || !upscaleActiveFn() {
				return nil
			}
			s := upscalePool.Stats()
			// Map the pool's live per-worker grid into the admin DTO
			// (keeps internal/admin from importing internal/transcode).
			aw := upscalePool.ActiveWorkers()
			workers := make([]admin.ActiveWorkerView, len(aw))
			for i, w := range aw {
				workers[i] = admin.ActiveWorkerView{
					WorkerID:         w.WorkerID,
					Busy:             w.Busy,
					SourceRel:        w.SourceRel,
					SourceSampleRate: w.SourceSampleRate,
					SourceBits:       w.SourceBits,
					TargetSampleRate: w.TargetSampleRate,
					TargetBits:       w.TargetBits,
					Quality:          w.Quality,
					Kind:             w.Kind,
					StartedAtUnixMs:  w.StartedAtUnixMs,
				}
			}
			return &admin.UpscalePoolStats{
				Workers:       s.Workers,
				QueueCap:      s.QueueCap,
				QueueLen:      s.QueueLen,
				Inflight:      s.Inflight,
				Enqueued:      s.Enqueued,
				Done:          s.Done,
				Failed:        s.Failed,
				ActiveWorkers: workers,
			}
		},
		UpscaleBusy: func() bool {
			// Cheap in-memory probe (Stats() = counters + a map-len read
			// in one short p.mu section, no DB) gating the fast-tick
			// worker grid. The same live gate as UpscaleStats above, so a
			// feature that is off (PATCHed off, or without a usable sox)
			// reports not-busy even while the long-lived pool drains.
			if upscalePool == nil || !upscaleActiveFn() {
				return false
			}
			st := upscalePool.Stats()
			return st.Inflight > 0 || st.QueueLen > 0
		},
		// The projection endpoint's two helpers, WIRED on every bridge.
		// Whether the endpoint may answer is the live upscale gate's
		// question (UpscaleActive below, which the handler reads per
		// request), and free space is a fact about the disk, which the
		// variants-dir panel reports whether upscaling is on or not.
		// Until 2026-09-28 both were closures called ONCE, here, that
		// answered nil when `upscale.enabled` was false at that moment,
		// and the handler's nil check was its whole gate: 503 after the
		// Settings PATCH that switched upscaling on and reported it
		// `live`, until a restart; projections after the PATCH that
		// switched it off; and "0 B free" on the panel of every bridge
		// booted with upscaling off.
		ProjectedSize: func(sourceSize int64, sourceRate, sourceBits, targetRate, targetBits int) int64 {
			return transcode.ProjectedSize(sourceSize, sourceRate, sourceBits,
				targetRate, targetBits,
				transcode.DefaultCompressionFactor(targetBits))
		},
		// Nearest-existing-ancestor probe: the variants dir is created
		// lazily, so a bare statfs on it would ENOENT before the first
		// sidecar lands.
		AvailableDiskSpace: func(dir string) (int64, error) {
			return transcode.AvailableDiskSpaceNearest(dir, transcode.ProbeRoleVariants)
		},
		// CarPlay-optimize deps closures, WIRED vs ACTIVE split. These two
		// answer only "is the feature wired on this bridge" — the pool
		// exists, which is a boot fact and cannot change — while
		// OptimizeActive below carries the operator's toggle and is read
		// live. (PR #276 had gated them, at construction, on
		// `Upscale.Enabled` AND `EffectiveOptimizeEnabled()`, so that the
		// projection endpoint's optimize kind answered 503 in lockstep
		// with /v1/health's carPlayOptimize; before that a bridge with
		// optimize DISABLED still served `?kind=optimize` projections.)
		//
		// Before the split both questions were folded into whether these
		// were nil, evaluated ONCE at Deps construction. That is what made
		// optimizeEnabled restart-bound on the admin projection endpoint
		// even after the sweeper and the health flag went live: the
		// endpoint kept its boot answer while the rest of the feature had
		// moved on, which is exactly the split-halves failure the
		// per-field report exists to make impossible.
		OptimizeEligible: func() func(string, string, int, int) bool {
			if upscalePool == nil {
				return nil
			}
			return transcode.OptimizeEligible
		}(),
		TargetRateForOptimize: func() func(int) int {
			if upscalePool == nil {
				return nil
			}
			return transcode.TargetRateForOptimize
		}(),
		// The LIVE upscale gate for POST /api/upscale/batch and GET
		// /api/library/browse-projection: the same closure WithUpscale
		// hands the /v1 server, so the console refuses a batch, and a
		// projection, exactly when /v1/health reports
		// `upscaleEnabled: false`. BatchCoordinator below cannot say this,
		// nor can ProjectedSize above; both are always wired.
		UpscaleActive: upscaleActiveFn,
		// The CarPlay kind's live gate: the closure WithCarPlayOptimize
		// hands /v1 and the auto-optimize sweeper reads, so the console's
		// optimize kind answers exactly as /v1/health's carPlayOptimize.
		// Until 2026-09-28 this was a copy that read the two switches
		// alone. Both of its readers ask UpscaleActive first, so the copy
		// refused nothing less; a reader that asked it alone would have
		// heard "on" from a bridge without sox.
		OptimizeActive: carPlayOptimizeActiveFn,
		// The DSD-render caps, folded to the two bools the admin's SQL
		// mirrors bind (admin never imports transcode): whether DSD
		// sources are eligible at all, and whether DST-compressed ones
		// are. The SAME closure every other gate reads, so the coverage
		// numbers and the sweep cannot disagree.
		DSDRenderCaps: func() (active, dst bool) {
			c := dsdRenderCapsFn()
			return c.Active(), c.Active() && c.DecodeDST
		},
		// The per-track DSD gates for the projection endpoint's optimize
		// and pcm kinds (transcode.DSDRenderEligible / PCMRenderEligible
		// under the live caps) and the pcm target resolver.
		DSDRenderEligible: func() func(string, string, bool, int, string) bool {
			if upscalePool == nil {
				return nil
			}
			return func(path, codec string, isDSD bool, rate int, compression string) bool {
				return transcode.DSDRenderEligible(path, codec, isDSD, rate, compression, dsdRenderCapsFn())
			}
		}(),
		TargetRateForPCMRender: func() func(int) int {
			if upscalePool == nil {
				return nil
			}
			return transcode.TargetRateForPCMRender
		}(),
		// The doctor's verdict for the settings page: ok, or why the
		// `dsdRender` switch would apply and render nothing.
		DSDRenderToolchain: func() (ok bool, why string) {
			return dsdRenderToolchainVerdict(transcode.FFmpegSnapshot())
		},
		BatchCoordinator: func() admin.AdminBatchCoordinator {
			// WIRED, not ACTIVE. The coordinator is constructed
			// unconditionally above, whatever `upscale.enabled` says, so
			// this returns a real adapter on every bridge that booted;
			// the nil arm survives only to hand admin an untyped nil
			// rather than a typed-nil pointer if that ever changes.
			// Whether a submit may start work is UpscaleActive's answer
			// (above). Until 2026-09-28 this comment said the adapter
			// existed only with the flag on and sox usable: true before
			// PR #781, and after it this nil check was the admin batch's
			// whole gate.
			if upscaleCoordinator == nil {
				return nil
			}
			return &adminBatchCoordinatorAdapter{
				coord: upscaleCoordinator,
				store: manifestStore,
				// Live-resolved so hot variants-dir changes apply
				// without restart (see upscaleEnqueuerAdapter). Nil
				// snapshot → "" → coordinator falls back to dataDir.
				outputDir: func() string {
					live := cfgHolder.Load()
					if live == nil {
						return ""
					}
					return live.Upscale.EffectiveVariantsDir(live.DataDir)
				},
			}
		}(),
		VariantDeleter: func() admin.AdminVariantDeleter {
			// Same untyped-nil pattern as BatchCoordinator, and wired on
			// every bridge for the same reason: apiSrv always exists
			// here and its deleter is wired unconditionally, so the
			// admin delete answers whatever `upscale.enabled` says. That
			// is deliberate (the owner's decision, 2026-09-28): an
			// operator who switched upscaling off can still reclaim the
			// disk. The adapter maps a deleter the api server lacks to
			// ErrAdminVariantDeleterUnavailable, which admin answers
			// with 503, so neither layer reaches a panicking call site.
			if apiSrv == nil {
				return nil
			}
			return &adminVariantDeleterAdapter{apiSrv: apiSrv}
		}(),
	})
	if err != nil {
		fmt.Fprintf(stderr, "admin: %v\n", err)
		return 1
	}

	// Drain the post-scan nudge into the player's catalog invalidation.
	// Started here, after adminSrv exists; the nudge channel's buffer
	// carries anything fired in the gap.
	consoleLANServer.Store(adminSrv)
	folderRootAgain := make(chan struct{}, 1)
	startCatalogInvalidator(scanCtx, catalogNudge, adminSrv, folderRootAgain)

	// What a visitor would otherwise wait for is made ahead of them, now and
	// after each full scan the loop above hears of, by three workers that do
	// not wait for each other: the player's library snapshot; the album
	// covers' missing 500 px copies, whose first pass takes minutes; and the
	// first page of Folders. Joined to bgWriters so that none can still be
	// reading the store after Store.Close.
	for _, ahead := range []func(context.Context){
		adminSrv.KeepCatalogWarm,
		adminSrv.RunCoversAhead,
		func(ctx context.Context) { keepFolderRootReady(ctx, adminSrv.PrepareFolderRoot, folderRootAgain) },
	} {
		bgWriters.Add(1)
		go func() {
			defer bgWriters.Done()
			ahead(scanCtx)
		}()
	}

	// Music from another bridge, where upload.receiver is on as serve starts.
	if takesUploads(cfg) {
		startUploadReceiver(scanCtx, &bgWriters, apiSrv, uploadMgr, scanner, adminSrv.InvalidateLibraryCatalog)
	}

	adminCtx, adminCancel := context.WithCancel(context.Background())
	defer adminCancel()
	// Registered after adminCancel, this runs before it: the console's test
	// tones close before its requests end (B1033).
	defer player.closeTones()
	// The console on the home network (backlog B989): its plan is opened
	// here, before the console's goroutine starts, so the loop ServeListener
	// starts is the plan's, and its first attempt is made once the mDNS
	// responder's start has answered (BeginConsoleLAN, below), so the first
	// reading holds the box's .local name exactly while the responder runs.
	// The loop that retries and reads the box again runs from ServeListener,
	// which stops it and retires the socket at the shutdown; every other way
	// out of the console's goroutine retires it first (AbortConsoleLAN). A
	// bind that fails never reaches adminErr: the console serves loopback
	// alone and says why.
	consoleLANSeamsNow := opts.consoleLAN.over(consoleLANProduction(func() bool { return mdnsLife.Load().Running() }))
	adminSrv.PrepareConsoleLAN(adminCtx, consoleLANPlanFor(cfg, consoleLANSeamsNow))
	adminErr := make(chan error, 1)
	bgWriters.Add(1)
	go func() {
		defer bgWriters.Done()
		if opts.adminListener != nil {
			want := adminListenAddress(cfg)
			lis, aerr := adoptHandedListener(opts.adminListener, want)
			if aerr != nil {
				adminSrv.AbortConsoleLAN()
				adminErr <- fmt.Errorf("admin listen %s: %w", want, aerr)
				return
			}
			if opts.beforeAdminServe != nil {
				opts.beforeAdminServe()
			}
			adminErr <- adminSrv.ServeListener(adminCtx, lis)
			return
		}
		adminErr <- adminSrv.Serve(adminCtx)
	}()
	// A handed UDP socket is refused before this listen. Returning
	// afterwards leaves the port open: ServeTLS has not taken the
	// listener yet (backlog B313).
	if err := refuseHandedPacket(opts.lanPacket, cfg.ListenAddress, cfg.DisableHTTP3); err != nil {
		fmt.Fprintf(stderr, "listen %s: %v\n", cfg.ListenAddress, err)
		return 1
	}
	// Listen first so we can report the actual bound address (useful when
	// cfg.ListenAddress is ":0" — which test code uses). A test that
	// already holds the listener hands it in, and it is used only when
	// it is this address.
	lis, err := adoptHandedListener(opts.lanListener, cfg.ListenAddress)
	if err != nil {
		fmt.Fprintf(stderr, "listen %s: %v\n", cfg.ListenAddress, err)
		return 1
	}
	if lis == nil {
		lis, err = net.Listen("tcp", cfg.ListenAddress)
		if err != nil {
			fmt.Fprintf(stderr, "listen %s: %v\n", cfg.ListenAddress, err)
			// A port another process holds, an address the host does not
			// have, or a permission the host refuses this user where the
			// backup would meet it too, is the host's trouble: no failed
			// start of an install (backlog B660; bindRefusalIsTheHosts).
			// Asked through doctor's checks, whose Windows arm reads
			// Winsock's errnos.
			notAFailedStart = bindRefusalIsTheHosts(err, opts, stderr)
			return 1
		}
	}
	// The image's HEALTHCHECK (`bridge health`) connects and closes before
	// any ClientHello, and net/http logs every failed handshake: one line
	// per probe, every 30 s. Wrap drops exactly that line (see
	// internal/handshakelog), and takes the peer's address out of every
	// line it keeps. It needs a RAW listener, so the tsnet server, whose
	// listener yields *tls.Conn and never sees a local peer, takes
	// handshakelog.ErrorLog for the redaction alone.
	lis, httpSrv.ErrorLog = handshakelog.Wrap(lis)
	// What this process's accept loop takes, which the confirmation of an
	// install of this version asks of each of its rounds (backlog B660): a
	// connect alone can land in the kernel's backlog with nobody accepting.
	accepts := newAcceptWatch(lis)
	lis = accepts

	// Format string uses bare %s — ServerVersion already carries the
	// "v" prefix when the Makefile / goreleaser inject it via -ldflags
	// (the Makefile reads `git describe --tags` which emits "v0.1.3..."
	// verbatim; goreleaser's {{.Version}} is also v-prefixed at release
	// time). Pre-fix this format string prepended an extra "v" and the
	// banner read "1-bit-bridge vv0.1.3-9-..." on every Makefile-built
	// bridge. The other format sites that print ServerVersion
	// (main.go's `bridge version` subcommand, styles.go's logo) now
	// agree on bare %s; tests in main_test.go's TestVersion pin the
	// same shape.
	fmt.Fprintf(stdout, "1-bit-bridge %s (protocol v%d) — listening on https://%s\n",
		version.ServerVersion, version.ProtocolVersion, lis.Addr())
	// Public-mode banner (PR 5): shorter shape — operator's
	// iOS clients dial the public domain (not the bound LAN
	// address), iOS doesn't pin the LE cert (so the fingerprint
	// box would mislead more than help), and the mDNS line
	// doesn't apply on a VPS. Loopback installs see the
	// historical banner unchanged.
	if cfg.IsPublic() {
		fmt.Fprintf(stdout, "Public mode — domain: %s\n", cfg.Autocert.Domain)
		if len(cfg.LibraryRoots) == 0 {
			fmt.Fprintf(stdout, "Library: %q (no roots — add one via the admin console or `bridge library add` once your storage is mounted)\n", cfg.LibraryName)
		} else {
			fmt.Fprintf(stdout, "Library: %q (roots: %v)\n", cfg.LibraryName, cfg.LibraryRoots)
		}
		// Operator-reachable URL — derived from the
		// configured public domain, NOT cfg.AdminAddress
		// (which is a bind target like 0.0.0.0:7789 or
		// 127.0.0.1:7789 — neither helps an operator
		// browsing from elsewhere). CodeRabbit Major review
		// post-PR-#295.
		//
		// **Proxy-mode special case** (CodeRabbit Major
		// review post-PR-#296): when admin TLS is terminated
		// by a reverse proxy, the bridge's local transport
		// is plain http on a private port (e.g.
		// http://bridge.example.com:7789/) — but THAT is the
		// backend, not the URL the operator visits. The
		// reverse proxy fronts admin at https://<domain>/
		// (or some operator-chosen path). The bridge can't
		// know what the proxy maps externally, so we print
		// the canonical assumption: https + domain, no port.
		// Operators with a non-standard proxy mapping will
		// recognise this is just the prompt and substitute
		// their actual URL.
		adminURL := operatorAdminURL(cfg, adminScheme)
		fmt.Fprintf(stdout, "Admin console: %s — log in with the credentials from `bridge admin reset-password`\n", adminURL)
	} else {
		fmt.Fprintf(stdout, "Library: %q (roots: %v)\n", cfg.LibraryName, cfg.LibraryRoots)
		fmt.Fprintf(stdout, "TLS fingerprint (pin this on the iOS side):\n  %s\n", fingerprint)
		fmt.Fprintf(stdout, "Admin console: %s — add library folders, pair devices, view stats\n", operatorAdminURL(cfg, adminScheme))
	}

	// Advertise on mDNS so iOS clients on the same LAN auto-discover
	// this server. Failures are non-fatal — mDNS is a nice-to-have,
	// and the server runs fine without it (users connect by IP).
	//
	// PR 4 promotes the advertiser into a hot-reloadable
	// lifecycle struct: the admin Settings PATCH path can flip
	// mdns.enabled on/off without a restart by firing the
	// `mdnsLife.Set(bool)` callback. Initial state is gated on
	// `EffectiveMDNSEnabled()` so an operator who set
	// `mdns.enabled: false` in YAML doesn't get a Bonjour
	// service emitted briefly at boot.
	boundAddr, _ := lis.Addr().(*net.TCPAddr)
	if boundAddr != nil {
		// nameSource closure reads the LIVE library name on every
		// Set(true) so a Settings PATCH that renamed the library
		// before toggling mDNS off→on picks up the new name
		// (Gemini medium on PR #294).
		nameSource := func() string {
			if live := cfgHolder.Load(); live != nil {
				return live.LibraryName
			}
			return cfg.LibraryName
		}
		ml := newMDNSLifecycle(boundAddr.Port, version.ProtocolVersion, nameSource, stdout, stderr)
		ml.pick = opts.mdnsPick
		ml.start = opts.mdnsStart
		// Resolve the effective initial state. Catch-up apply:
		// if an admin PATCH arrived during the pre-listener
		// window, mdnsDesired carries its target value — that
		// wins over the cfg-on-disk default (operator pressed
		// the button; runtime should honour it).
		want := cfg.EffectiveMDNSEnabled()
		if d := mdnsDesired.Load(); d != nil {
			want = *d
		}
		if want {
			ml.Set(true)
		} else if cfg.IsPublic() {
			fmt.Fprintf(stdout, "mDNS: disabled by public-mode default\n")
		}
		mdnsLife.Store(ml)
	}
	if ml := mdnsLife.Load(); ml != nil {
		defer ml.Close()
		// And before the responder stops, after which a tick retires the home-network socket.
		defer player.closeTones()
	}
	// The home-network socket's first attempt, now that the responder's
	// start has answered (backlog B989), and the banner's line on it.
	consoleLANState := adminSrv.BeginConsoleLAN(adminCtx)
	if !cfg.IsPublic() {
		consoleLANBanner(stdout, consoleLANState, consoleLANPortOf(cfg))
	}

	var lanH3 *lanHTTP3

	if !cfg.DisableHTTP3 {
		// 1. Resilient LAN Listener. A test that already holds the UDP
		// socket of this address hands it in; anything else is a startup
		// error, and a socket serve binds itself keeps today's warn and
		// the HTTP/2-only fallback.
		serveLANHTTP3 := func(udpConn *net.UDPConn) {
			// Expand the UDP window to accommodate heavy FLAC/PCM streaming arrays
			const socketBufferSize = 2500 * 1024 // 2.5 MB
			if err := udpConn.SetReadBuffer(socketBufferSize); err != nil {
				logger.Debug("Could not expand UDP read buffer size", "err", err)
			}
			if err := udpConn.SetWriteBuffer(socketBufferSize); err != nil {
				logger.Debug("Could not expand UDP write buffer size", "err", err)
			}

			var lanTLSConfig *tls.Config
			if tlsConfig != nil {
				lanTLSConfig = tlsConfig.Clone()
				lanTLSConfig.NextProtos = []string{"h3"} // Force HTTP/3 ALPN exclusively
				lanTLSConfig.MinVersion = tls.VersionTLS13
			}

			if lanTLSConfig != nil {
				lanH3 = &lanHTTP3{
					srv: &http3.Server{
						Handler:   apiHandler(), // Crucial: Extract the compiled http.Handler
						TLSConfig: lanTLSConfig,
						// No ConnContext. The event streams select on
						// the serve context (EndEventStreamsWhen). A
						// connection that closes still ends its
						// request: quic-go parents each request on
						// the QUIC connection's own context.
					},
					conn:   udpConn,
					stderr: stderr,
				}
				go lanH3.serve()
			} else {
				logger.Warn("LAN TLS configuration is missing; bypassing LAN HTTP/3 initialization")
				_ = udpConn.Close()
			}
		}
		udpConn, err := adoptHandedPacket(opts.lanPacket, cfg.ListenAddress)
		if err != nil {
			// Checked before the TCP listen. Close the listener this
			// function bound so a refusal here does not leave the port
			// taken (backlog B313).
			_ = lis.Close()
			fmt.Fprintf(stderr, "listen %s: %v\n", cfg.ListenAddress, err)
			return 1
		}
		if udpConn != nil {
			serveLANHTTP3(udpConn)
		} else {
			udpAddr, err := net.ResolveUDPAddr("udp", cfg.ListenAddress)
			if err != nil {
				logger.Warn("Failed to resolve UDP address, bypassing HTTP/3", "err", err)
			} else {
				udpConn, err = net.ListenUDP("udp", udpAddr)
				if err != nil {
					logger.Warn("Failed to bind LAN UDP socket, running HTTP/2 only", "err", err)
				} else {
					serveLANHTTP3(udpConn)
				}
			}
		}

		// 2. Tailscale HTTP/3 listener is set up by the tsnet
		// goroutine below (tsnetFront.serveHTTP3), after the node's
		// Start succeeds. The wrapper's ListenPacket guard returns an
		// error if called before Start, so the original synchronous
		// shape here always failed at boot for tsnet-mode bridges
		// (PR #264 regression): the WARN fired and the bridge
		// silently fell through to HTTP/2-only on the tailnet.
	}

	// LAN HTTP/3 teardown as a defer so EVERY exit path drains the QUIC
	// listener and closes the bound UDP socket — not just the ctx.Done
	// graceful branch. The three startup-error branches below (serveErr /
	// adminErr / tsnetServeErr) `return 1` without touching the LAN HTTP/3
	// server, and its Serve doesn't observe ctx; because runServe can
	// return to the launcher menu (the process stays alive), a leaked
	// Serve goroutine + a still-bound UDP port made the next "Start now"
	// fail net.ListenUDP with "address already in use" and silently fall
	// back to HTTP/2-only. Mirrors the tsnet side's stop below.
	//
	// stop is bounded, like the tsnet side's: a handler that ignores its
	// context once held this drain, and the exit, for as long as it
	// blocked. It drains once, so after the ctx.Done branch, which drains
	// the server beside the HTTPS one and the tailnet side, this call
	// does nothing (see lanHTTP3.stop for why a second drain would be a
	// second wait).
	// Nil-guarded — either bind may have failed or HTTP/3 may be disabled.
	defer func() {
		if lanH3 != nil {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
			defer cancel()
			lanH3.stop(shutdownCtx)
		}
	}()

	fmt.Fprintln(stdout, "Press Ctrl-C to shut down.")

	// A boot test's hold on a start that has not begun serving (backlog
	// B760). Nil in production.
	if opts.probation != nil && opts.probation.beforeServing != nil {
		opts.probation.beforeServing()
	}
	// This start begins serving: the watch on it from its admission ends
	// here, and the confirmation takes over below (backlog B760).
	starting.served()
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- httpSrv.ServeTLS(lis, "", "")
	}()
	cloudCopy.Ready(cloudcopy.Here{Store: manifestStore, Scanner: scanner, Resolver: apiSrv.Resolver(), Playing: sessions.Inflight})

	// The confirmation of an install of this version (backlog B660), once
	// ServeTLS is running and only where the marker awaits it: confirmed
	// once this start has answered as ready (this process's accept loop,
	// /v1/health through this handler, this store) and stayed up for
	// updater.ProbationWindow. Its first ready answer arms the take-back of
	// this start's count as a stop arrives, on serve's own context, where no
	// stop came first (the third round). Joined through bgWriters on scanCtx;
	// a round still out at the stop is not waited for (serve_probation.go).
	if probation := newServeProbation(cfg.DataDir, version.ServerVersion, readiness{
		accepts: accepts,
		handler: httpSrv.Handler,
		current: version.ServerVersion,
		store: func(ctx context.Context) error {
			_, err := manifestStore.CountServedTracks(ctx, formatgate.All())
			return err
		},
	}, opts.probation, stderr); probation != nil {
		if takeBack != nil {
			probation.onReady = func() bool { return takeBack.arm(ctx) }
		}
		bgWriters.Add(1)
		go func() {
			defer bgWriters.Done()
			probation.run(scanCtx)
		}()
	}

	// Tsnet path: a SECOND http.Server, and HTTP/3 servers, bound to the
	// embedded tsnet node. tsnet.Server.ListenTLS auto-renews LE certs
	// in-process; the listener accepts only on the tailnet virtual
	// interface, so dual-binding the same logical port (cfg.ListenAddress)
	// is safe — the LAN listener bind above sees the host's real
	// interface, this listener sees the tsnet stack only.
	//
	// tsnetFront runs it all on one goroutine, and stop tears it down,
	// cancelling that goroutine and joining it BEFORE the node is
	// closed. The ctx.Done branch below calls stop beside the LAN
	// drains; the defer is for every other exit path (serveErr,
	// adminErr, tsnetServeErr), and does nothing after that branch,
	// since only the first stop stops. The teardown this replaced shut
	// down what it found published and closed the node without either,
	// so an error exit closed the node under a goroutine still in
	// Start, a bind or a listen, on a context still live (runServe's own
	// cancel is its first defer, so it runs last). See tsnetFront.
	var tsFront *tsnetFront
	var tsnetServeErr <-chan error // nil outside tsnet mode, so never ready
	if tsnetServer != nil {
		tsFront = startTsnetFront(ctx, tsnetServer, apiHandler(), cfg.ListenAddress, !cfg.DisableHTTP3,
			cmp.Or(opts.tsnetNotice, tsnetStartNotice), stderr)
		defer func() {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
			defer cancel()
			tsFront.stop(shutdownCtx)
		}()
		tsnetServeErr = tsFront.serveErr
	}

	select {
	case err := <-serveErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintf(stderr, "server error: %v\n", err)
			return 1
		}
	case err := <-adminErr:
		// The admin console's bind can fail after main's first listen
		// succeeds (e.g. another process already owns :7789). Previously
		// this was swallowed via a fire-and-forget goroutine, leaving the
		// operator with a silently-broken admin URL — this case surfaces
		// it at startup, matches the signal the serveErr branch gives for
		// the main API listener.
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintf(stderr, "admin server: %v\n", err)
			// The console's port held by another process, its address not
			// the host's, or its port refused this user where the backup
			// would meet that too, is the host's trouble: no failed start of
			// an install (backlog B660; bindRefusalIsTheHosts).
			notAFailedStart = bindRefusalIsTheHosts(err, opts, stderr)
			// Tear down the main API listener cleanly before exit so
			// in-flight iOS requests get `http.ErrServerClosed` rather
			// than a socket RST mid-stream. Without this, a 404 on
			// :7789 binds → process-exit on 1 leaves the :7788 server
			// to be killed by the runtime's ungraceful goroutine halt.
			shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
			defer cancel()
			_ = httpSrv.Shutdown(shutdownCtx)
			return 1
		}
	case err := <-tsnetServeErr:
		// tsnet's secondary listener errored. LAN listener is still
		// running, but a dead tsnet listener means *.ts.net iOS
		// clients are silently failing — surface and exit so the
		// operator notices.
		// Only an end serve itself began (its close of the tailnet side, or
		// the server's closed answer) is no failed start of an install; any
		// other end of the listener is, closed or not (backlog B660's third
		// round: the second took a closed listener and any accept error for a
		// failure of the tailnet's network). The line says which.
		notAFailedStart = tailnetEndIsServes(tsFront, err)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			class := "it counts as a start of this install that did not end cleanly"
			if notAFailedStart {
				class = "serve had begun closing the tailnet side: not counted against this install"
			}
			fmt.Fprintf(stderr, "tsnet listener: %v (%s)\n", err, class)
			shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
			defer cancel()
			_ = httpSrv.Shutdown(shutdownCtx)
			return 1
		}
	case <-ctx.Done():
		// Serve's stop, or a restart request, which cancels the same
		// context: no failed start of an install, whenever it lands, before
		// the install answered as ready too (backlog B660). A process that
		// ignores it is killed, and stays counted.
		notAFailedStart = true
		fmt.Fprintln(stdout, "\nShutting down...")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
		// No defer cancel() here — we need to control the release timing manually
		// to avoid leaks during reboots while guaranteeing resource release.

		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := httpSrv.Shutdown(shutdownCtx); err != nil {
				fmt.Fprintf(stderr, "http shutdown: %v\n", err)
			}
		}()

		if lanH3 != nil {
			// Under the same grace as the HTTPS server, so neither goes
			// on accepting while the other drains. stop is bounded, and
			// http.Server.Shutdown returns at its deadline, so this wait
			// is bounded too. stop closes the UDP socket as well.
			wg.Add(1)
			go func() {
				defer wg.Done()
				lanH3.stop(shutdownCtx)
			}()
		}
		if tsFront != nil {
			// The tailnet side too, on the same context, so it drains
			// beside the LAN servers, under their grace. Left to the
			// deferred stop, its drain began only once theirs had
			// ended: an HTTP/3 request held on each side cost two
			// graces and two force-close allowances (12 s, measured,
			// against 6), and the tailnet went on accepting new
			// requests for as long as the LAN drained. stop is the
			// tailnet's only drainer, and it is bounded; it closes the
			// node once its drains and its goroutine are done, and the
			// deferred call then does nothing.
			wg.Add(1)
			go func() {
				defer wg.Done()
				tsFront.stop(shutdownCtx)
			}()
		}

		wg.Wait()
		cancel() // Explicitly release context resources immediately
	}
	return 0
}

func pairCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("pair", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", configFlagUsage)
	name := fs.String("name", "", "client name (e.g. \"iPhone 15 Pro\")")
	uploadOnly := fs.Bool("upload-only", false, "make a token that can add music and do nothing else, not one for a device; prints its id and the token as one line of JSON")
	var grants grantFlag
	fs.Var(&grants, "grant", "with --upload-only: your own word for this permission, 1 to 64 characters of A-Z a-z 0-9 _ -; a token it has already is replaced")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if refuseStrayArgument(fs, "pair", stderr) || refuseSecondGrant("pair", grants, stderr) {
		return 2
	}
	// By the flag, not by its value: --grant "" must not pair a device.
	if *uploadOnly != (len(grants) > 0) {
		fmt.Fprintln(stderr, "pair: --upload-only and --grant go together")
		return 2
	}
	if *uploadOnly && refuseBadGrant("pair", grants[0], stderr) {
		return 2
	}
	if *name == "" {
		fmt.Fprintln(stderr, "pair: --name is required")
		return 2
	}
	if *uploadOnly {
		return pairUploadOnly(*configPath, grants[0], *name, stdout, stderr)
	}
	store, exit := openTokenStoreFromCfg(*configPath, "pair", stderr)
	if exit != 0 {
		return exit
	}
	raw, tok, err := store.Mint(*name)
	if err != nil {
		fmt.Fprintf(stderr, "mint token: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, "Paired successfully.")
	fmt.Fprintf(stdout, "  Device: %s\n", tok.Name)
	fmt.Fprintf(stdout, "  ID:     %s\n", tok.ID)
	fmt.Fprintf(stdout, "\nBearer token (copy this into the 1-bit iOS app; it won't be shown again):\n")
	fmt.Fprintf(stdout, "  %s\n", raw)
	return 0
}

func scanCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("scan", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", configFlagUsage)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if refuseStrayArgument(fs, "scan", stderr) {
		return 2
	}
	cfg, cfgPath, err := loadCLIConfig(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, configLoadFailedFormat, err)
		return 2
	}
	if refuseDataDirAway("scan", cfgPath, cfg.DataDir, stderr) {
		return 1
	}
	// Serve's refusal of a root inside another through a link (backlog B796),
	// before the store opens: this scan is no serve's.
	if err := manifest.CheckNestedRootLinks(cfg.LibraryRoots); err != nil {
		fmt.Fprintf(stderr, "scan: %v; %s\n", err, nestedRootLinkSteps(err))
		return 1
	}
	store, err := manifest.OpenStore(manifest.DefaultDBPath(cfg.DataDir))
	if err != nil {
		fmt.Fprintf(stderr, "open manifest store: %v\n", err)
		return 1
	}
	defer store.Close()
	dataDir, err := fsutil.IdentifyDataDir(cfg.DataDir)
	if err != nil {
		fmt.Fprintf(stderr, "scan: the data directory (dataDir) could not be identified: %s\n", fsutil.ErrorWithoutPath(err))
		return 1
	}
	// Same artwork-cache directory the long-running serve mode uses.
	// Standalone `bridge scan` runs a one-shot full pass and exits;
	// without this, scanner-side local-artwork extraction would be a
	// no-op for the CLI scan path.
	artworkDir := filepath.Join(cfg.DataDir, "artwork")
	scanner := manifest.NewScanner(cfg.LibraryRoots, store, artworkDir)
	scanner.SetDataDir(dataDir)
	// Same missing_count grace period `bridge serve` wires. Without
	// this the CLI scan falls back to effectiveDeleteThreshold's
	// unwired default of 1 — immediate delete — so a single flaky
	// enumeration under a manual `bridge scan` reaps rows that the
	// documented 3-scan grace period exists to spare.
	scanner.SetDeleteThreshold(cfg.Scanner.DeleteAfterMissingScans)
	// Same duplicates policy `bridge serve` wires. Scan's success tail
	// ALWAYS runs the stamping pass, and an unwired scanner reports
	// FilterOff — so a single `bridge scan` under the default
	// `duplicates.filter: highest-quality` would clear every suppression
	// in the library, strict-advance indexed_at on each cleared row (a
	// full-library delta to every paired device), and rewrite the
	// dupe_summary document with `policy: "off"`. Exactly the failure
	// SetDupePolicy's "wire it BEFORE the scan starts" contract exists to
	// prevent, reached through the other entry point.
	//
	// The CLI has no live config holder — it loads once and exits — so a
	// closure over the loaded cfg is the whole story here.
	scanner.SetDupePolicy(func() dupes.Policy { return dupePolicyFromConfig(cfg) })

	fmt.Fprintf(stdout, "Scanning %v ...\n", cfg.LibraryRoots)
	start := time.Now()
	// Honor the signal-wired ctx from run() so Ctrl-C cancels the scan
	// (signal.NotifyContext intercepts the first SIGINT without killing
	// the process; a fresh context.Background() here would ignore it).
	n, err := scanner.Scan(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "scan error: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "Scan complete: %d tracks indexed in %s\n", n, time.Since(start).Round(time.Millisecond))
	// WavPack and Monkey's Audio are indexed like every file, served to a
	// 1-bit app only when it says it plays them, and listed by the console
	// (backlog B489): the operator sees how many there are and who lists
	// them.
	if g, err := store.CountGatedFormatTracks(ctx); err == nil && g > 0 {
		fmt.Fprintln(stdout, gatedFormatSummary(g))
	}
	return 0
}

// gatedFormatSummary is bridge scan's line about the WavPack and Monkey's
// Audio files the library holds (backlog B489), n of them. The console is
// no 1-bit app: its player lists every format and offers each file's
// download, marking one no browser plays as not playable.
func gatedFormatSummary(n int) string {
	what := fmt.Sprintf("The library holds %d WavPack or Monkey's Audio files", n)
	if n == 1 {
		what = "The library holds 1 WavPack or Monkey's Audio file"
	}
	return "  " + what + ": served as they are to a 1-bit app that plays these formats, " +
		"and left out for earlier versions of the app and DLNA renderers; " +
		"the console lists them and offers their download, marked not playable in a browser"
}

// harvestStatePath is the bulk harvest's state file, holding its credential
// and sync position: opened by serve when the harvest is on, and cleared of
// its credential by the revoke route when it is off.
func harvestStatePath(dataDir string) string {
	return filepath.Join(dataDir, "atlas-harvest.json")
}
