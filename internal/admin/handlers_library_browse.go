// Admin Library Inspector browse endpoints (v1.3). Two surfaces:
//
//   - GET /api/library/browse?path=...
//     Lists one level of folders + tracks under `path`. Empty path
//     returns the top-level folders (root basenames in multi-root
//     mode, album folders in single-root mode). Each folder row
//     carries the recursive rollup (track / upscaled counts +
//     sizes) so the UI's status ring renders without a follow-up
//     call per row.
//
//   - GET /api/library/browse-projection?path=...
//     Computes the operator-facing pre-flight: walks every track
//     under `path`, runs each through `transcode.ProjectedSize`
//     (wired via deps closures), probes free disk space on the
//     bridge's data volume, returns (projected_files,
//     projected_size_bytes, available_bytes, would_fit).
//
// Both endpoints are admin-only (loopback-enforced at the
// listener layer). Path normalisation reuses
// `manifest.NormalizePathForLookup` semantics; traversal (`..`)
// rejected before the SQL call so a maliciously-crafted query
// can't escape the library root via the parameter.

package admin

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/formatgate"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/smartplaylist"
	"github.com/acoseac/1-bit-bridge/internal/transcode"
	"unicode"
)

// pathHash returns a stable 8-character lowercase hex digest of the
// library-relative path via CRC32 (IEEE polynomial). Used as a
// transient HTML identifier for the per-tile popover menus
// (`id="menu-<hash>"` + `popovertarget="menu-<hash>"`). Library
// paths regularly carry spaces, `/`, `.`, parentheses, and non-ASCII
// (`Édith Piaf/Mon Légionnaire (Remastered).flac`) — those
// characters are illegal or unstable as HTML `id` / `popovertarget`
// tokens, so a sanitized-string approach is fragile. CRC32 collision
// probability across the few-thousand-tile inspector view is
// vanishingly small; if a collision ever fires the popover opens
// for the wrong tile (no data corruption). JS reads `data-path`
// (the raw value) for any API call — `pathHash` is strictly an
// HTML-attribute escape hatch.
func pathHash(p string) string {
	return fmt.Sprintf("%08x", crc32.ChecksumIEEE([]byte(p)))
}

// --- response shapes ---

// browseFolderRow is the JSON shape for one folder entry in
// /api/library/browse responses. Variant counters / sizes split
// by kind (upscale vs CarPlay-optimized) so the inspector tile
// renders dual coverage bars without a follow-up call.
type browseFolderRow struct {
	Name               string `json:"name"`
	Path               string `json:"path"`
	TrackCount         int    `json:"trackCount"`
	UpscaledCount      int    `json:"upscaledCount"`
	OptimizedCount     int    `json:"optimizedCount"`
	TotalSizeBytes     int64  `json:"totalSizeBytes"`
	UpscaledSizeBytes  int64  `json:"upscaledSizeBytes"`
	OptimizedSizeBytes int64  `json:"optimizedSizeBytes"`
	PathHash           string `json:"pathHash"`
	// UpscaledCount / OptimizedCount are the NUMERATORS: tracks with a
	// FRESH variant of the kind (backlog B100); the two sizes count every
	// variant, stale ones included.
	//
	// *EligibleCount are the coverage-bar DENOMINATORS: tracks that
	// have a fresh variant of the kind OR are currently eligible to get one
	// (manifest.EligibleCountsForFolders). Tracks that need nothing —
	// at the CarPlay floor, at the upscale target, DSD, unknown
	// geometry — drop out so a fully-processed mixed folder reads
	// 100%, with the tile showing "N need nothing" for the rest.
	//
	// POINTERS, not plain ints: nil (field omitted) = "counts
	// unavailable" (store error — degrade) and the JS falls back to
	// TrackCount; a present 0 = genuinely nothing eligible (all-DSD
	// folder) and renders as "all set". A non-pointer 0 couldn't
	// distinguish the two.
	UpscaleEligibleCount  *int `json:"upscaleEligibleCount,omitempty"`
	OptimizeEligibleCount *int `json:"optimizeEligibleCount,omitempty"`
}

// browseTrackRow is the JSON shape for one track entry. Pointer
// fields preserve the "tag absent" vs "tag = 0" distinction that
// the manifest's `Track` wire shape already documents — same
// convention. `IsOptimized` mirrors `IsUpscaled` for the CarPlay
// variant kind; both mark a FRESH variant only (backlog B100).
type browseTrackRow struct {
	Name          string   `json:"name"`
	Path          string   `json:"path"`
	SizeBytes     int64    `json:"sizeBytes"`
	SampleRate    *float64 `json:"sampleRate,omitempty"`
	BitsPerSample *int     `json:"bitsPerSample,omitempty"`
	Codec         string   `json:"codec,omitempty"`
	IsDSD         *bool    `json:"isDSD,omitempty"`
	IsUpscaled    bool     `json:"isUpscaled"`
	IsOptimized   bool     `json:"isOptimized"`
	PathHash      string   `json:"pathHash"`
	// SkipReason is the kind-agnostic, target-independent reason this
	// track can never be upscaled/optimized (dsd_bitstream / lossy_source
	// / unknown_format / no_decoder), or "" when it has no hard block. The
	// inspector badges each tile with it inline — see fundamentalSkipReason.
	SkipReason string `json:"skipReason,omitempty"`
	// Favorite marks a song that is one (heartMarks).
	Favorite bool `json:"favorite,omitempty"`
}

// browseResponse is the JSON envelope returned by
// GET /api/library/browse.
//
// v1.4 PR C: cursor-based pagination. Callers can pass
// `?after=&limit=` (defaults: ""/500); response surfaces the
// total counts (immediate-children only, no rollup) AND the
// next cursors so the UI can render a "Load more (N remaining)"
// sentinel. Empty `nextFolderCursor` / `nextTrackCursor` signals
// "no more pages" for the respective collection.
type browseResponse struct {
	// Path is the normalised library-relative path the response
	// describes; echoed back so the UI can verify what it asked
	// for (especially helpful for traversal-rejected requests
	// that landed on the empty-path branch).
	Path             string            `json:"path"`
	Folders          []browseFolderRow `json:"folders"`
	Tracks           []browseTrackRow  `json:"tracks"`
	TotalFolders     int               `json:"totalFolders"`
	TotalTracks      int               `json:"totalTracks"`
	NextFolderCursor string            `json:"nextFolderCursor,omitempty"`
	NextTrackCursor  string            `json:"nextTrackCursor,omitempty"`
	Limit            int               `json:"limit"`
	// Recursive subtree rollup for the ENTIRE node — every track under
	// `path`, not just the paginated folder/track page in Folders/Tracks.
	// TotalTracks above is immediate loose tracks only; these are the
	// numbers the action-panel coverage header must use. Summing the
	// returned page client-side under-counts whenever a node has more
	// children than one page (e.g. a 647-folder root showed ~13k of 25k
	// tracks). Computed via RollupByPrefix — same source as the Dashboard's
	// "Library composition" tile, so the two always agree.
	//
	// Populated on the FIRST page only (omitempty): the client caches the
	// first-page response and reads these totals from there; load-more
	// pages don't update it, so re-walking the whole subtree on every
	// follow-up page would be wasted work on exactly the large-node case
	// pagination exists for (Gemini + CodeRabbit on PR #343).
	//
	// SubtreeUpscaled / SubtreeOptimized count tracks with a FRESH variant
	// of the kind (backlog B100), the numerators beside the eligible
	// denominators below. SubtreeUpscaledStale / SubtreeOptimizedStale are
	// the tracks holding only stale variants of the kind: work for a
	// Generate, and still disk a Delete frees, which is why the folder
	// panel needs them (covered + stale is what Delete removes).
	SubtreeTracks         int   `json:"subtreeTracks,omitempty"`
	SubtreeUpscaled       int   `json:"subtreeUpscaled,omitempty"`
	SubtreeOptimized      int   `json:"subtreeOptimized,omitempty"`
	SubtreeUpscaledStale  int   `json:"subtreeUpscaledStale,omitempty"`
	SubtreeOptimizedStale int   `json:"subtreeOptimizedStale,omitempty"`
	SubtreeSizeBytes      int64 `json:"subtreeSizeBytes,omitempty"`
	// Subtree*Eligible mirror the per-folder eligible denominators for
	// the ENTIRE node (manifest.EligibleRollupByPrefix) — the action
	// panel's coverage header uses these. First page only, like the
	// other Subtree fields. Pointers for the same nil-vs-genuine-zero
	// reason as browseFolderRow's eligible counts.
	SubtreeUpscaleEligible  *int `json:"subtreeUpscaleEligible,omitempty"`
	SubtreeOptimizeEligible *int `json:"subtreeOptimizeEligible,omitempty"`
	// KeyFilter / KeyName are set ONLY on the harmonic-key filter view
	// (?camelot=8A): the Camelot code echoed back (upper-cased) and its
	// human pitch name ("A minor"), driving the inspector's "filtering by
	// key" banner. Empty on a normal folder browse.
	KeyFilter string `json:"keyFilter,omitempty"`
	KeyName   string `json:"keyName,omitempty"`
}

// browseProjectionResponse is the JSON envelope returned by
// GET /api/library/browse-projection. Numbers are bytes;
// `wouldFit` carries the verdict against the free space of the
// volume holding the effective variants dir (the write target),
// which has to hold `requiredBytesWithMargin`: the conversions, their
// margin and `upscale.minFreeBytes` (`transcode.RequiredFreeBytes`).
type browseProjectionResponse struct {
	Path string `json:"path"`
	// Kind echoes the resolved variant kind ("upscale" / "optimize")
	// so the UI knows which section of the drawer this payload
	// populates.
	Kind                string `json:"kind"`
	ProjectedFiles      int    `json:"projectedFiles"`
	AlreadyCoveredFiles int    `json:"alreadyCoveredFiles"`
	ProjectedSizeBytes  int64  `json:"projectedSizeBytes"`
	AvailableBytes      int64  `json:"availableBytes"`
	WouldFit            bool   `json:"wouldFit"`
	TargetRate          int    `json:"targetRate"`
	TargetBits          int    `json:"targetBits"`
	// UnknownFormatFiles counts genuinely-skipped tracks (DSD, lossy,
	// unknown geometry); AlreadyAtTargetFiles counts tracks that need
	// NOTHING (PCM at/below the CarPlay floor for optimize; at/above
	// the target for upscale). The UI renders the former as a warning
	// hint and the latter as neutral "nothing to do" copy.
	UnknownFormatFiles      int   `json:"unknownFormatFiles"`
	AlreadyAtTargetFiles    int   `json:"alreadyAtTargetFiles"`
	RequiredBytesWithMargin int64 `json:"requiredBytesWithMargin"`
}

// isLossyCodecLabel answers "is this a lossy encode?" for the
// per-track skip badge AND the projection walk's upscale gate.
// Delegates to manifest.IsLossyCodec — the single source of truth
// shared with Coordinator.Submit / EnqueueOne and mirrored by
// upscaleEligibleSQL — so the badge and the gates can't drift.
// codec "" is unknown, NOT lossy, so it stays unknown_format.
func isLossyCodecLabel(codec string) bool {
	return manifest.IsLossyCodec(codec)
}

// fundamentalSkipReason returns the kind-agnostic, target-independent
// reason a track can NEVER be upscaled or optimized — or "" when it has
// no such hard block (it may still be a soft, kind-specific skip like
// "already at target", which only the per-kind projection can decide).
// These are the cases that make an operator think the bridge is
// malfunctioning ("why are these tracks missing?!"), so the inspector
// badges them inline on every track tile, straight from the row's own
// data — no projection round-trip. Pure + table-tested.
//
//   - wavpack_ape    : a WavPack or Monkey's Audio file (formatgate.Gated,
//     by its path), which the bridge serves as it is and never renders
//     (backlog B489); ahead of the DSD and lossy arms, which a WavPack DSD
//     file and a lossy hybrid one would otherwise answer, as if a DSF's
//     renditions or a lossless copy's were open to them
//   - dsd_bitstream  : DSD (1-bit) — the SoX PCM pipeline rejects it
//   - lossy_source   : a known lossy codec (manifest.IsLossyCodec: MP3,
//     AAC, OGG, OPUS, WMA, and the compressed AIFF-C and WAV encodings)
//   - unknown_format : extractor couldn't determine sample rate / bit depth
//   - no_decoder     : lossless with valid geometry, but nothing on this host
//     decodes the container: this sox build has no handler for it and ffmpeg
//     does not stand in (ALAC-in-M4A without ffmpeg: essentially no sox build
//     has an MP4 demuxer)
//
// `no_decoder` is last on purpose: it is the only branch that depends on the
// host's toolchain rather than on the file, so a track is described by what
// it IS wherever that is knowable. It ranks after unknown_format for the same
// reason — a row with no geometry can't be judged decodable in the first
// place.
//
// `canDecode` is nil-safe and fails OPEN (unwired ⇒ no badge), matching the
// enqueue-side guards: the probe exists to explain refusals, never to invent
// them.
func fundamentalSkipReason(routed bool, isDSD bool, codec string, sampleRate *float64, bitsPerSample *int, path string, canDecode func(string) bool) string {
	switch {
	case routed:
		// FIRST, because it dominates every other reason: the bridge has
		// no local file to hand sox, so even a pristine 24/96 FLAC on an
		// upstream can never gain a variant.
		//
		// It also has to be said explicitly rather than fall out of the
		// geometry test below. DIDL-Lite has no bit-depth element — on a
		// real Chord 2Go, 0 of 15,283 items published one — so every
		// routed FLAC lands in unknown_format and the reader is told
		// "Format unreadable" about a file whose format is perfectly
		// well known. That was 13,519 tracks on the reference library.
		return "routed_upstream"
	case formatgate.Gated(path):
		return "wavpack_ape"
	case isDSD:
		return "dsd_bitstream"
	case isLossyCodecLabel(codec):
		return "lossy_source"
	case sampleRate == nil || *sampleRate <= 0 || bitsPerSample == nil || *bitsPerSample <= 0:
		return "unknown_format"
	case canDecode != nil && !canDecode(path):
		return "no_decoder"
	default:
		return ""
	}
}

// soxCanDecode adapts the wired probe into the shape fundamentalSkipReason
// wants. Returns nil when unwired so the badge is simply absent rather than
// asserting a guess about a toolchain this process cannot see.
func (s *Server) soxCanDecode() func(string) bool {
	if s.deps.SoxCanDecode == nil {
		return nil
	}
	return s.deps.SoxCanDecode()
}

// scrubForLog replaces control characters in an operator-supplied string with
// '?' before it reaches a log line. See the call site in
// apiVariantFailureRetry for why this exists even though slog escapes.
func scrubForLog(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return '?'
		}
		return r
	}, s)
}

// --- handlers ---

// apiLibraryBrowse handles GET /api/library/browse?path=...
//
// Returns one level of children under `path`. Empty / missing
// `path` returns the top-level folders + any root-level tracks.
//
// It reads the question and writes the answer, which may be one kept
// from an earlier visit (folder_answers.go).
func (s *Server) apiLibraryBrowse(w http.ResponseWriter, r *http.Request) {
	// Harmonic-key filter view (the coverage wheel's click-to-scope
	// deep-link): a flat, library-wide list of analyzed tracks in one
	// key. Same browseResponse shape (Folders empty) so the inspector
	// reuses its tile renderer + cursor pagination unchanged.
	if camelot := strings.TrimSpace(r.URL.Query().Get("camelot")); camelot != "" {
		s.browseByKey(w, r, camelot)
		return
	}
	rawPath := safeQuery(r).Get("path")
	normalised, ok := normaliseBrowsePath(rawPath)
	if !ok {
		writeError(w, http.StatusBadRequest, errCodeBadPath,
			errMsgBadPath)
		return
	}
	if s.deps.Manifest == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", errMsgNoManifest)
		return
	}
	// Cursor-based pagination (PR C). Folders and tracks paginate
	// INDEPENDENTLY — each has its own ordering scope on the
	// underlying table, so the client passes a separate cursor per
	// collection. The presence (not value) of each cursor param
	// signals "keep paginating this collection." A request that
	// omits `afterFolder` means folders are exhausted on the client
	// side; the server skips that query entirely. Mirror logic for
	// tracks. Initial-page request omits BOTH cursors → server
	// fetches the first page of each (treat as exhausted-of-nothing).
	// safeQuery, not r.URL.Query(): the cursors ARE paths (keyset
	// pagination runs on tracks.path), so a "+" in a folder or track
	// name would otherwise decode to a space and the next page would
	// resume from a position that does not exist.
	q := safeQuery(r)
	hasAfterFolder := q.Has("afterFolder")
	hasAfterTrack := q.Has("afterTrack")
	afterFolder := q.Get("afterFolder")
	afterTrack := q.Get("afterTrack")
	isFirstPage := !hasAfterFolder && !hasAfterTrack
	fetchFolders := isFirstPage || hasAfterFolder
	fetchTracks := isFirstPage || hasAfterTrack

	limit := folderPage
	if v := q.Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			if n > 2000 {
				n = 2000
			}
			limit = n
		}
	}

	k, err := s.folderAnswer(r.Context(), folderQuestion{
		path: normalised, first: isFirstPage, folders: fetchFolders, tracks: fetchTracks,
		afterFolder: afterFolder, afterTrack: afterTrack, limit: limit,
	})
	if err != nil {
		var failed browseError
		errors.As(err, &failed)
		writeError(w, http.StatusInternalServerError, failed.code, err.Error())
		return
	}
	// writeJSON's reply, but for the encoding, which buildFolder has done.
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(k.body)
}

// buildFolder computes the answer to q from the facts: one level of children
// under q.path, encoded as apiLibraryBrowse sends it. Beside them it reads the
// index, whose every write moves one of the facts, the favorites where it lists
// a song, whose revision is another, and this host's decoder check, whose
// verdicts it records. So folder_answers.go can tell when the answer is out of
// date, and whatever a change here comes to read belongs in the question, the
// facts or those verdicts.
func (s *Server) buildFolder(ctx context.Context, q folderQuestion, facts folderFacts) (*keptFolder, error) {
	k := &keptFolder{question: q, facts: facts, at: time.Now(), decodes: map[string]bool{}, whole: true}
	index := cmp.Or[folderLibrary](s.folders.library, s.deps.Manifest)
	var (
		folders []manifest.ChildFolderRollup
		tracks  []manifest.ChildTrack
		err     error
	)
	if q.folders {
		folders, err = index.ListChildFoldersPage(ctx, q.path, q.afterFolder, q.limit)
		if err != nil {
			return nil, browseError{"browse-folders", err}
		}
	}
	if q.tracks {
		tracks, err = index.ListChildTracksPage(ctx, q.path, q.afterTrack, q.limit)
		if err != nil {
			return nil, browseError{"browse-tracks", err}
		}
	}
	totalFolders, err := index.CountChildFolders(ctx, q.path)
	if err != nil {
		return nil, browseError{"count-folders", err}
	}
	totalTracks, err := index.CountChildTracks(ctx, q.path)
	if err != nil {
		return nil, browseError{"count-tracks", err}
	}
	resp := browseResponse{
		Path:         q.path,
		Folders:      make([]browseFolderRow, 0, len(folders)),
		Tracks:       make([]browseTrackRow, 0, len(tracks)),
		TotalFolders: totalFolders,
		TotalTracks:  totalTracks,
		Limit:        q.limit,
	}
	// Eligible-denominator counts for the coverage bars. They DEGRADE
	// rather than fail the browse: on any error the denominators stay
	// away and the JS falls back to trackCount (the pre-eligibility
	// rendering). A zero/unresolved upscale target likewise collapses
	// the upscale arm to covered-only inside the SQL — see
	// upscaleEligibleSQL.
	var eligible map[string]manifest.EligibleCounts
	if len(folders) > 0 {
		paths := make([]string, len(folders))
		for i, f := range folders {
			paths[i] = f.Path
		}
		eligible, err = index.EligibleCountsForFolders(ctx, paths, facts.rate, facts.bits, facts.opts)
		if err != nil {
			logger.Warn("browse: eligible counts unavailable; tiles fall back to all-tracks denominators", "err", err)
			eligible, k.whole = nil, false
		}
	}
	// Recursive subtree rollup for the whole node — only on the first page
	// (the client caches it from there; load-more pages don't use it, so
	// re-walking the subtree per follow-up page would be wasted work).
	if q.first {
		rollup, err := index.RollupByPrefix(ctx, q.path)
		if err != nil {
			return nil, browseError{"browse-rollup", err}
		}
		resp.SubtreeTracks = rollup.TrackCount
		resp.SubtreeUpscaled = rollup.UpscaledTrackCount
		resp.SubtreeOptimized = rollup.OptimizedTrackCount
		resp.SubtreeUpscaledStale = rollup.UpscaledStaleCount
		resp.SubtreeOptimizedStale = rollup.OptimizedStaleCount
		resp.SubtreeSizeBytes = rollup.TotalSizeBytes
		if ec, err := index.EligibleRollupByPrefix(ctx, q.path, facts.rate, facts.bits, facts.opts); err == nil {
			resp.SubtreeUpscaleEligible = intPtr(ec.Upscale)
			resp.SubtreeOptimizeEligible = intPtr(ec.Optimize)
		} else {
			logger.Warn("browse: eligible rollup unavailable; panel header falls back", "err", err)
			k.whole = false
		}
	}
	for _, f := range folders {
		row := browseFolderRow{
			Name:               path.Base(f.Path),
			Path:               f.Path,
			TrackCount:         f.TrackCount,
			UpscaledCount:      f.UpscaledTrackCount,
			OptimizedCount:     f.OptimizedTrackCount,
			TotalSizeBytes:     f.TotalSizeBytes,
			UpscaledSizeBytes:  f.UpscaledSizeBytes,
			OptimizedSizeBytes: f.OptimizedSizeBytes,
			PathHash:           pathHash(f.Path),
		}
		if ec, ok := eligible[f.Path]; ok {
			row.UpscaleEligibleCount = intPtr(ec.Upscale)
			row.OptimizeEligibleCount = intPtr(ec.Optimize)
		}
		resp.Folders = append(resp.Folders, row)
	}
	// One checker for the whole page: the probe cache has a 30s TTL, and
	// re-deriving per row could badge two tracks in the same listing from
	// different probe results.
	canDecode := s.soxCanDecode()
	if check := canDecode; check != nil {
		canDecode = func(p string) bool {
			ok := check(p)
			k.decodes[strings.ToLower(path.Ext(p))] = ok
			return ok
		}
	}
	var hearts *heartMarks
	if k.songs = len(tracks) > 0; k.songs {
		hearts = s.hearts(ctx)
		k.whole = k.whole && hearts != nil
	}
	for _, t := range tracks {
		resp.Tracks = append(resp.Tracks, toBrowseTrackRow(t, canDecode, hearts))
	}
	// Next-page cursors: a "full page" (len == limit) MIGHT have
	// more; signal continuation via the last row's path. A
	// short page (len < limit) is the final page — no cursor.
	// The exact-multiple-of-limit boundary case (page size == limit
	// AND exactly that many rows remain) costs one wasted round
	// trip — the next request will return 0 rows and the frontend
	// stops; acceptable v1 vs the alternative of an extra COUNT
	// query per page advance.
	if len(folders) == q.limit && q.folders {
		resp.NextFolderCursor = folders[len(folders)-1].Path
	}
	if len(tracks) == q.limit && q.tracks {
		resp.NextTrackCursor = tracks[len(tracks)-1].Path
	}
	var body bytes.Buffer
	if err := json.NewEncoder(&body).Encode(resp); err != nil {
		k.whole = false // sent without a body, as writeJSON sends one it cannot encode
	}
	k.body = body.Bytes()
	return k, nil
}

// pitchNames maps keyRoot 0..11 (C=0) to its pitch-class name for the
// inspector's harmonic-key banner. Sharps match the Camelot wheel labels.
var pitchNames = [12]string{"C", "C♯", "D", "D♯", "E", "F", "F♯", "G", "G♯", "A", "A♯", "B"}

// camelotKeyName renders a (keyRoot, mode) as a human pitch name, e.g.
// "A minor" / "C major". Empty for an out-of-range root.
func camelotKeyName(keyRoot int, mode string) string {
	if keyRoot < 0 || keyRoot > 11 {
		return ""
	}
	return pitchNames[keyRoot] + " " + mode
}

// toBrowseTrackRow projects a manifest.ChildTrack into the wire row shape.
// Shared by the folder browse and the harmonic-key filter so the
// skip-reason + pointer-field mapping lives in one place.
func toBrowseTrackRow(t manifest.ChildTrack, canDecode func(string) bool, hearts *heartMarks) browseTrackRow {
	return browseTrackRow{
		Name:          path.Base(t.Path),
		Path:          t.Path,
		SizeBytes:     t.Size,
		SampleRate:    t.SampleRate,
		BitsPerSample: t.BitsPerSample,
		Codec:         t.Codec,
		IsDSD:         t.IsDSD,
		IsUpscaled:    t.IsUpscaled,
		IsOptimized:   t.IsOptimized,
		PathHash:      pathHash(t.Path),
		// Not routed: the folder browse queries anti-join
		// upnp_track_routing, so an upstream row cannot reach this
		// surface. If that ever changes, pass the row's real
		// routed-ness — the reason above exists for it.
		SkipReason: fundamentalSkipReason(false, t.IsDSD != nil && *t.IsDSD, t.Codec, t.SampleRate, t.BitsPerSample, t.Path, canDecode),
		Favorite:   hearts.song(t.Path),
	}
}

// browseByKey serves the harmonic-key filter view: a flat, library-wide,
// cursor-paginated list of analyzed tracks whose key matches the Camelot
// code. Folders are always empty (a key view has no hierarchy); the
// inspector renders it with its existing tile + load-more machinery and
// shows a "filtering by key" banner from KeyFilter/KeyName. Track-cursor
// pagination only (afterTrack); afterFolder doesn't apply.
func (s *Server) browseByKey(w http.ResponseWriter, r *http.Request, camelot string) {
	keyRoot, keyMode, ok := smartplaylist.FromCamelot(camelot)
	if !ok {
		writeError(w, http.StatusBadRequest, "bad-key",
			"camelot must be a wheel code like 8A (minor) or 8B (major)")
		return
	}
	if s.deps.Manifest == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", errMsgNoManifest)
		return
	}
	q := safeQuery(r)
	afterTrack := q.Get("afterTrack")
	isFirstPage := !q.Has("afterTrack")
	limit := 500
	if v := q.Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			if n > 2000 {
				n = 2000
			}
			limit = n
		}
	}
	tracks, err := s.deps.Manifest.ListTracksByKeyPage(r.Context(), keyRoot, keyMode, afterTrack, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "browse-by-key", err.Error())
		return
	}
	total, err := s.deps.Manifest.CountTracksByKey(r.Context(), keyRoot, keyMode)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "count-by-key", err.Error())
		return
	}
	resp := browseResponse{
		Path:        "",
		KeyFilter:   strings.ToUpper(strings.TrimSpace(camelot)),
		KeyName:     camelotKeyName(keyRoot, keyMode),
		Folders:     []browseFolderRow{},
		Tracks:      make([]browseTrackRow, 0, len(tracks)),
		TotalTracks: total,
		Limit:       limit,
	}
	// The flat key list IS its own subtree; surface the total on the first
	// page so the action-panel coverage header has a denominator.
	if isFirstPage {
		resp.SubtreeTracks = total
	}
	// One checker for the whole page: the probe cache has a 30s TTL, and
	// re-deriving per row could badge two tracks in the same listing from
	// different probe results.
	canDecode := s.soxCanDecode()
	hearts := s.hearts(r.Context())
	for _, t := range tracks {
		resp.Tracks = append(resp.Tracks, toBrowseTrackRow(t, canDecode, hearts))
	}
	if len(tracks) == limit {
		resp.NextTrackCursor = tracks[len(tracks)-1].Path
	}
	writeJSON(w, http.StatusOK, resp)
}

// intPtr boxes an int for the optional (nil = unavailable) JSON
// fields on browse rows.
func intPtr(v int) *int { return &v }

// resolveUpscaleTarget resolves the ACTIVE upscale target: the
// DB-backed setting wins; the YAML bootstrap is the fallback for
// unseeded installs. Shared by the projection endpoint (which fails
// the request on error) and the browse endpoint's eligible-count
// computation (which degrades to covered-only denominators instead).
func (s *Server) resolveUpscaleTarget(ctx context.Context, cfg *config.Config) (int, int, error) {
	rate, bits, err := s.deps.Manifest.GetUpscaleTarget(ctx)
	switch {
	case err == nil:
		return rate, bits, nil
	case errors.Is(err, manifest.ErrUpscaleTargetUnset):
		return cfg.Upscale.EffectiveBootstrapTargetRate(),
			cfg.Upscale.EffectiveBootstrapTargetBits(), nil
	default:
		return 0, 0, err
	}
}

// apiLibraryBrowseProjection handles
// GET /api/library/browse-projection?path=...&kind=upscale|optimize
//
// Walks every track under `path`, computes per-track projected
// size via the wired closure (transcode.ProjectedSize), probes
// disk space on the volume holding the effective variants dir
// (the actual write target — NOT the bridge data volume), and
// returns the pre-flight verdict the Library Inspector renders in
// the action drawer.
//
// `?kind=upscale` (default when omitted, back-compat) projects
// against the active upscale target (rate/bits resolved from
// scan_state). `?kind=optimize` projects against per-track
// family-preserving 16/44.1 or 16/48 targets (via the wired
// `TargetRateForOptimize` closure); tracks failing
// `OptimizeEligible` (DSD, lossy, already-at-CarPlay-floor) roll
// into `unknownFormatFiles` so the UI's "X skipped" copy
// reconciles with the JSON payload.
//
// Tracks that ALREADY have a FRESH variant OF THE REQUESTED KIND are
// counted separately (`alreadyCoveredFiles`) and excluded from
// the projection; a stale one is projected work, as it is for the
// batch this previews (backlog B100). **Kind-scoped HasVariant** (senior-review fix):
// a track with only an upscale variant correctly shows as
// eligible (not "already covered") under kind=optimize, and
// vice versa.
func (s *Server) apiLibraryBrowseProjection(w http.ResponseWriter, r *http.Request) {
	cfg := s.deps.CfgHolder.Load()
	rawPath := safeQuery(r).Get("path")
	normalised, ok := normaliseBrowsePath(rawPath)
	if !ok {
		writeError(w, http.StatusBadRequest, errCodeBadPath,
			errMsgBadPath)
		return
	}
	if s.deps.Manifest == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", errMsgNoManifest)
		return
	}
	// The live upscale gate, read per request: the closure the /v1 server
	// and the batch submit read (Deps.UpscaleActive), so this endpoint and
	// /v1/health cannot disagree about whether the feature is on, and a
	// Settings flip applies to the next request. It comes before the
	// target read, the projection walk and the disk probe, and applies to
	// every kind. The nil closures are a harness that wired nothing;
	// cmd/bridge wires both on every bridge. Until 2026-09-28 cmd/bridge
	// wired them only when `upscale.enabled` was true at boot and this
	// nil check was the gate: 503 after the feature was switched on, until
	// a restart, and projections after it was switched off.
	if s.deps.ProjectedSize == nil || s.deps.AvailableDiskSpace == nil || !s.upscaleActive() {
		writeError(w, http.StatusServiceUnavailable, errCodeUpscaleDisabled,
			errMsgUpscalingNotEnabled)
		return
	}

	// Resolve kind (back-compat default = "upscale").
	kind := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("kind")))
	switch kind {
	case "", "upscale":
		kind = "upscale"
	case "optimize":
		// Optimize requires both eligibility + target-rate closures AND
		// the live on/off gate — the closures say the feature is wired on
		// this bridge, optimizeActive says the operator has it switched
		// on. Both, or the endpoint would keep projecting optimize work
		// for a feature /v1/health has stopped advertising.
		if s.deps.OptimizeEligible == nil || s.deps.TargetRateForOptimize == nil ||
			!s.optimizeActive() {
			writeError(w, http.StatusServiceUnavailable, "optimize-disabled",
				"carplay-optimize feature is not configured on this bridge")
			return
		}
	case "pcm":
		// The faithful DSD → PCM tier: wired (the two closures) AND the
		// live caps active, the same predicate /v1/health's `dsdRender`
		// reads through cmd/bridge.
		if s.deps.DSDRenderEligible == nil || s.deps.TargetRateForPCMRender == nil ||
			!s.eligibilityOpts().DSDRender {
			writeError(w, http.StatusServiceUnavailable, "dsd-render-disabled",
				"DSD → PCM renditions are not active on this bridge")
			return
		}
	default:
		writeError(w, http.StatusBadRequest, "invalid-kind",
			`unknown kind: `+kind+` (expected "upscale", "optimize" or "pcm")`)
		return
	}

	// Resolve active upscale target: DB-backed setting wins; YAML
	// bootstrap is the fall-back for unseeded installs.
	// Used by kind=upscale; kind=optimize derives per-track instead.
	var (
		rate, bits int
		err        error
	)
	if kind == "upscale" {
		rate, bits, err = s.resolveUpscaleTarget(r.Context(), cfg)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "read-target", err.Error())
			return
		}
	}

	// Kind-scoped HasVariant: pass the prefix matching the requested
	// kind so a track with only an upscale variant correctly shows
	// as eligible under kind=optimize, and vice versa.
	variantPrefix := manifest.VariantKindPrefixUpscaled
	switch kind {
	case "optimize":
		variantPrefix = manifest.VariantKindPrefixOptimized
	case "pcm":
		variantPrefix = manifest.VariantKindPrefixPCM
	}
	projections, err := s.deps.Manifest.ListTrackProjectionsUnderPrefix(r.Context(), normalised, variantPrefix)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "list-projections", err.Error())
		return
	}

	var (
		totalProjected int64
		projectedFiles int
		coveredFiles   int
		unknownFormat  int
		atTarget       int
	)
	// One checker for the whole page: the probe cache has a 30s TTL, and
	// re-deriving per row could badge two tracks in the same listing from
	// different probe results.
	canDecode := s.soxCanDecode()
	for _, t := range projections {
		if t.HasVariant {
			coveredFiles++
			continue
		}
		if t.IsDSD {
			// A DSD source is never UPSCALED (a delta-sigma stream has
			// no PCM rate to raise) — but under the DSD-render caps it
			// IS the input of the optimize kind's compact tier and of
			// the pcm kind, each at its own target. Gated per track on
			// the same transcode.DSDRenderEligible the coordinator's
			// walk uses, so this projection predicts what Submit does.
			// Without caps (or for the upscale kind) it folds into
			// `unknownFormat`, the "DSD, lossy, or unknown — they'll
			// be skipped" bucket, as it always has.
			if kind == "upscale" || s.deps.DSDRenderEligible == nil ||
				!s.deps.DSDRenderEligible(t.Path, t.Codec, true, t.SampleRate, t.Compression) {
				unknownFormat++
				continue
			}
			var trackRate, trackBits int
			if kind == "pcm" {
				trackRate, trackBits = s.deps.TargetRateForPCMRender(t.SampleRate), 24
			} else {
				trackRate, trackBits = s.deps.TargetRateForOptimize(t.SampleRate), 16
			}
			if trackRate <= 0 {
				unknownFormat++
				continue
			}
			size := s.deps.ProjectedSize(t.Size, t.SampleRate, t.BitsPerSample, trackRate, trackBits)
			if size <= 0 {
				continue
			}
			totalProjected = transcode.SaturatingSum(totalProjected, size)
			projectedFiles++
			continue
		}
		if kind == "pcm" {
			// The faithful tier is DSD-only: a PCM source needs nothing
			// from it — at target for this kind, not skipped.
			atTarget++
			continue
		}
		if t.SampleRate <= 0 || t.BitsPerSample <= 0 {
			// Extractor couldn't determine source format — surface
			// these separately so the operator sees them but they
			// don't contribute zero/garbage to the projection.
			unknownFormat++
			continue
		}
		// Per-track target derivation for optimize: family-preserving
		// 16/44.1 or 16/48 depending on source rate. Upscale uses the
		// static outer-scope target resolved above.
		//
		// The at-target split (alreadyAtTargetFiles): tracks that need
		// NOTHING are counted separately from the genuinely-skipped
		// bucket. Pre-split, an at-floor CD track (optimize) landed in
		// unknownFormat — rendered as "DSD, lossy, or unknown — skipped",
		// which read as a failure for a track that is simply already
		// CarPlay-ready — and an at/above-target track (upscale) vanished
		// from every bucket via the ProjectedSize<=0 fall-through,
		// under-reporting the panel. The UI renders atTarget as a
		// neutral hint, not a warning.
		var trackRate, trackBits int
		if kind == "optimize" {
			if !s.deps.OptimizeEligible(t.Path, t.Codec, t.SampleRate, t.BitsPerSample) {
				// fundamentalSkipReason distinguishes hard blocks
				// (DSD / lossy / unknown geometry) from "PCM but
				// already at/below the CarPlay floor" — the latter
				// is the at-target case. Reuses the tile badges'
				// classifier so the two surfaces can't disagree.
				sr := float64(t.SampleRate)
				bps := t.BitsPerSample
				// Not routed: the projection walk excludes upstream rows.
				if fundamentalSkipReason(false, t.IsDSD, t.Codec, &sr, &bps, t.Path, canDecode) == "" {
					atTarget++
				} else {
					unknownFormat++
				}
				continue
			}
			trackRate = s.deps.TargetRateForOptimize(t.SampleRate)
			trackBits = 16
			if trackRate <= 0 {
				unknownFormat++
				continue
			}
		} else {
			if isLossyCodecLabel(t.Codec) || formatgate.Gated(t.Path) {
				// Lossy sources are never upscaled (Submit's gate,
				// PROTOCOL.md "PCM"), nor is a WavPack or Monkey's
				// Audio file (backlog B489) — genuinely skipped, so they
				// belong in the unknownFormat bucket the UI labels
				// "DSD / lossy / unknown format", NOT at-target.
				// Same shared predicates as the tile badge (the local
				// wrapper delegates to manifest.IsLossyCodec).
				unknownFormat++
				continue
			}
			if t.SampleRate > rate || t.BitsPerSample > bits ||
				(t.SampleRate == rate && t.BitsPerSample == bits) {
				// At or above the upscale target on either axis
				// (Submit's never-downsample gate) or exactly at it
				// (no-op) — nothing to generate for this track.
				atTarget++
				continue
			}
			trackRate = rate
			trackBits = bits
		}
		size := s.deps.ProjectedSize(t.Size, t.SampleRate, t.BitsPerSample, trackRate, trackBits)
		if size <= 0 {
			continue
		}
		totalProjected = transcode.SaturatingSum(totalProjected, size)
		projectedFiles++
	}

	// Probe the volume the variants are actually WRITTEN to — the
	// effective variants dir may live on a different (much larger)
	// volume than the bridge data dir (field case: bridge.ars.md's
	// B2-mounted variants vs a 29 GB root disk; grading DataDir
	// refused batches that fit easily). The wired closure routes
	// through AvailableDiskSpaceNearest, so a lazily-created /
	// not-yet-existing variants dir is graded by its closest
	// existing ancestor.
	free, err := s.deps.AvailableDiskSpace(cfg.Upscale.EffectiveVariantsDir(cfg.DataDir))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "disk-probe", err.Error())
		return
	}
	// Required bytes, and below whether they are there, from the SAME
	// helpers Coordinator.Submit's pre-flight uses, upscale.minFreeBytes
	// counted in. This endpoint's entire contract is predicting
	// what Submit will refuse, so it can't restate the arithmetic —
	// a local copy drifts the moment the margin or the floor moves and
	// the operator gets a green panel followed by a 507. The helper
	// carries the overflow guard (saturate to MaxInt64, never wrap
	// negative — the hazard the earlier hand-rolled integer form was
	// avoiding).
	required := transcode.RequiredFreeBytes(totalProjected, cfg.Upscale.EffectiveMinFreeBytes())
	// For kind=optimize, surface TargetBits=16 (always) but
	// TargetRate=0 to signal "per-track family-preserved" — the UI
	// renders "Target: 16-bit / 44.1k or 48k (family-preserved)"
	// rather than a single static rate that would lie about mixed-
	// family scopes.
	respTargetRate := rate
	respTargetBits := bits
	switch kind {
	case "optimize":
		respTargetRate = 0
		respTargetBits = 16
	case "pcm":
		// Per-track family rate (176.4k / 192k), signalled the same way.
		respTargetRate = 0
		respTargetBits = 24
	}
	writeJSON(w, http.StatusOK, browseProjectionResponse{
		Path:                    normalised,
		Kind:                    kind,
		ProjectedFiles:          projectedFiles,
		AlreadyCoveredFiles:     coveredFiles,
		ProjectedSizeBytes:      totalProjected,
		AvailableBytes:          free,
		WouldFit:                transcode.RoomFor(required, free),
		TargetRate:              respTargetRate,
		TargetBits:              respTargetBits,
		UnknownFormatFiles:      unknownFormat,
		AlreadyAtTargetFiles:    atTarget,
		RequiredBytesWithMargin: required,
	})
}

// normaliseBrowsePath cleans the user-supplied `path` query
// parameter into the library-relative form the manifest store's
// `ListChild*` helpers expect (no leading slash, no `.`/`..`
// segments, no trailing slash). Returns ok=false when the input
// contains a parent-traversal segment that would escape the
// library root, which indicates either a buggy frontend or a
// deliberate attempt to break scope.
//
// Empty input returns ("", true) — that's the root-level browse.
//
// Nothing is trimmed: a blank is part of the name it stands in, so
// a folder may begin or end with one, or be called by blanks alone,
// and trimmed it would be its neighbour, or the root (B1841).
//
// We deliberately call `path.Clean` WITHOUT a leading slash so
// the function preserves any unresolved `..` segments. A `..`
// at the root of the cleaned result means the input would
// escape; rooting the path with a slash before cleaning would
// silently absorb such cases (path.Clean("/../etc") returns
// "/etc", losing the escape signal).
func normaliseBrowsePath(raw string) (string, bool) {
	// Forward slashes only — manifest stores forward-slash paths
	// exclusively. Reject the input rather than silently
	// normalising backslashes.
	if strings.Contains(raw, `\`) {
		return "", false
	}
	// Strip ALL leading slashes so a UI that sent
	// "/MusicA", "//MusicA", or "///MusicA" lands in the same
	// shape as "MusicA". Pre-fix the helper used `TrimPrefix`
	// which only strips one — an input like `//../etc` would
	// post-trim to `/../etc`, slip past path.Clean's
	// resolution (which still saw a leading slash anchor), and
	// could evade the `..`-traversal refusal. Per CodeRabbit
	// med-sec on PR #203 round 2.
	raw = strings.TrimLeft(raw, "/")
	if raw == "" {
		return "", true
	}
	cleaned := path.Clean(raw)
	// path.Clean("") and path.Clean(".") both return "." — both
	// mean "the root we already are at." Map to empty so callers
	// that compare `==""` don't have to handle a special sentinel.
	// Slashes and single dots alone, which hold no two dots side by
	// side, ask for the root. A name with a `..` after it (" /..",
	// "foo/..") cleans to it too and is refused: a scope that names a
	// folder never becomes the whole library.
	if cleaned == "." {
		return "", !strings.Contains(raw, "..")
	}
	// `..` at the head of the cleaned result means the input
	// would resolve above the library root. path.Clean leaves
	// such cases intact when no absolute anchor is provided:
	//   path.Clean("..")             = ".."
	//   path.Clean("../etc/passwd")  = "../etc/passwd"
	//   path.Clean("foo/../../bar")  = "../bar"
	// All three are escapes; the cleaned-result-starts-with-`..`
	// check handles all of them in one place.
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", false
	}
	return cleaned, true
}
