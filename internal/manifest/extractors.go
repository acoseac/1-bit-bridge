package manifest

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/acoseac/1-bit-bridge/internal/lyrics"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode"

	tag "github.com/dhowden/tag"
	"github.com/mewkiz/flac/meta"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// maxArtworkBytes caps the per-image bytes the local-artwork extractor
// will hash + cache. Modern audiophile rips routinely embed 10–20 MiB
// digital-booklet scans (the previous 10 MiB cap silently rejected
// near-boundary cases by ~30 KiB and lost the entire album's
// `ArtworkMBID` to the enricher's MusicBrainz fallback). 25 MiB
// accommodates ~99% of those cases while still rejecting genuine
// misuse like lossless TIFFs in tags or a misnamed 4K wallpaper saved
// as `cover.jpg`. RAM headroom under the parallel-worker model
// (`runtime.NumCPU()` workers each hold at most one buffer this size):
// 8–16 cores × 25 MiB ≈ 200–400 MiB peak — comfortable on any machine
// running the bridge (PC/Mac, not iOS). Overrun is logged + skipped;
// the track still gets indexed without an ArtworkMBID.
const maxArtworkBytes = 25 * 1024 * 1024 // 25 MiB

// canSetBitsPerSample reports whether `codec` is one of the canonical
// lossless codecs the bridge tracks AND for which `t.BitsPerSample`
// carries a meaningful integer bit-depth on the wire.
//
// **Allowlist by design** (CodeRabbit Major on PR #225): a lossy
// denylist (`isLossyCodec`) would fail open on `t.Codec == ""` —
// reachable today via the MP4 codec-walk error branch
// (`extractMP4Codec` returns "" on a truncated atom tree). Inverting
// to an allowlist closes that hole: any future enricher addition
// that writes `t.BitsPerSample` with an unset / unrecognised codec
// is correctly refused, since the iOS PR #371 "M4A 32-bit Now
// Playing chip" regression's root cause was exactly the
// container-width misclassification a fail-open gate would re-admit.
//
// Defense-in-depth contract: every extractor site that writes
// `t.BitsPerSample` MUST first check `canSetBitsPerSample(t.Codec)`.
// FLAC, ALAC (extractALACBitDepth), DSF and DFF assign it, and the WAV
// and AIFF walkers do for linear PCM alone: since ExtractorVersion 21
// they name a compressed AIFF-C or WAV by its encoding, which is not on
// this list (backlog B124, B154). Since ExtractorVersion 32 WavPack
// (WAVPACK, WAVPACK-DSD) and Monkey's Audio (APE) assign it too; a hybrid
// WavPack stream without its correction file is WAVPACK-LOSSY, which is
// not on the list (backlog B489). The allowlist is structural insurance
// against a future addition with an unknown codec slipping through.
//
// Case-folded via strings.EqualFold so the gate works regardless
// of how a caller-supplied codec string is cased.
func canSetBitsPerSample(codec string) bool {
	switch {
	case strings.EqualFold(codec, "FLAC"),
		strings.EqualFold(codec, "ALAC"),
		strings.EqualFold(codec, "DSF"),
		strings.EqualFold(codec, "DFF"),
		strings.EqualFold(codec, "WAV"),
		strings.EqualFold(codec, "AIFF"),
		strings.EqualFold(codec, CodecWavPack),
		strings.EqualFold(codec, CodecWavPackDSD),
		strings.EqualFold(codec, CodecAPE):
		return true
	}
	return false
}

// isValidDSDSampleRate reports whether `sr` (Hz) is a recognised
// DSD sample rate — any positive multiple of either 2,822,400 Hz
// (64 × 44.1 kHz, the DSD64 base) or 3,072,000 Hz (64 × 48 kHz,
// the alternate DSD64 base). Covers DSD64 / 128 / 256 / 512 / 1024
// and the 48k-derived variants.
//
// Used by `extractDSFWithContext` as a sanity floor on the
// default-true `IsDSD` flip: a `.dsf` file structurally IS DSD, so
// the default-true stance is correct for well-formed files; but a
// fmt chunk that reports a PCM-like rate (44100, 48000, …) is
// almost certainly a mislabeled PCM-in-DSF container and should
// classify as non-DSD to avoid the iOS decoder attempting a DoP
// lock that will fail.
func isValidDSDSampleRate(sr uint32) bool {
	if sr == 0 {
		return false
	}
	return sr%2_822_400 == 0 || sr%3_072_000 == 0
}

// ExtractContext carries the side channels Extract needs to perform
// local-artwork extraction (write cached JPEGs, dedupe per-directory
// folder.jpg lookups). nil → tag-only extraction (the original Extract
// behaviour); non-nil with empty ArtworkCacheDir → same effect.
//
// Why a struct instead of two positional params: callers (the scanner's
// runScanWorker) already build one per-worker and reuse it across every
// track — passing two args at every call site would be ergonomic noise
// and any future addition (e.g. a metrics counter) becomes a viral
// signature change.
type ExtractContext struct {
	ArtworkCacheDir string    // <dataDir>/artwork; "" disables local-art
	FolderArtCache  *sync.Map // dir-path string -> *folderArtPromise
	// SidecarIndex memoizes one os.ReadDir per directory so the lyrics
	// sidecar lookup and the folder-art state (extractor AND skip gate) cost
	// no per-file directory reads: dir-path string -> *sidecarListing. nil →
	// an unmemoized read per call. Like FolderArtCache, the scanner's is
	// shared by every worker (&s.dirListings) and replaced at the start and
	// the end of each Scan and ScanSubtree, so a directory is read once per
	// scan, and no listing outlives the scan that made it. It was per WORKER
	// until 2026-09-29 (backlog B141), which read an album's directory once
	// for each worker that took one of its tracks.
	SidecarIndex *sync.Map
	// LibraryRootDirs is the cleaned ABSOLUTE set of configured library
	// roots — callers must supply keys in the same path form the
	// extraction absPaths use (the scanner walks absolute paths, so a
	// relative configured root must be Abs'd before insertion or the
	// boundary check silently goes inert).
	// It is the set of configured library roots,
	// consulted by the disc-subfolder parent-art fallback so a root
	// directory literally named like a disc folder ("Disc 1") can never
	// read its PARENT — a directory outside the configured library
	// (the internal/fs traversal-rejection posture). nil is safe: the
	// guard is simply inert, which is correct for one-shot Extract /
	// test callers that have no root set; only the scanner's workers
	// need the boundary.
	LibraryRootDirs map[string]struct{}

	// openAudio, when set, opens the audio file in place of
	// fsutil.OpenAsFile (openAudioFile). The scan worker copies it from
	// Scanner.openAudio, a TEST seam; nil in production.
	openAudio func(abs string) (extractSource, error)

	// readArt, when set, reads a folder-art candidate in place of
	// readFolderArt. The scan worker copies it from Scanner.readArt, a TEST
	// seam; nil in production.
	readArt folderArtReader

	// openCorrection, when set, opens a hybrid WavPack file's correction
	// file in place of fsutil.OpenAsFile (openCorrectionFile). The scan
	// worker copies it from Scanner.openCorrection, a TEST seam; nil in
	// production.
	openCorrection func(abs string) (extractSource, error)
	checkDataDir   func(abs string) error // fsutil.DataDir's Check, or nil (fill)

	// reads records the reads of the audio file that did not complete. Set
	// by ExtractWithContext, on its own copy of the context, for one call.
	reads *readFaults
}

// isLibraryRoot reports whether dir (cleaned) is one of the configured
// library roots. Nil-safe — see LibraryRootDirs.
func (ec *ExtractContext) isLibraryRoot(dir string) bool {
	if ec == nil || ec.LibraryRootDirs == nil {
		return false
	}
	_, ok := ec.LibraryRootDirs[filepath.Clean(dir)]
	return ok
}

// Ext enumerates the file extensions the scanner considers. Case-
// insensitive; leading "." included for filepath.Ext matching.
//
// KEEP IN SYNC with extractByFormat's switch: the scanner's WalkDir
// gates discovery on this map (scanner.go — `if !Ext[ext]`), so an
// extension the dispatcher can parse but that's missing here is
// silently skipped at scan time (the dispatcher case becomes dead
// code). TestExtCoversDispatcher pins the intersection.
var Ext = map[string]bool{
	".flac": true,
	".dsf":  true,
	".dff":  true, // DSDIFF — rarer but found in audiophile libraries
	".iso":  true, // SACD disc image — expands to virtual DST tracks (sacd.go)
	".mp3":  true,
	".m4a":  true, // AAC / ALAC
	".m4b":  true, // MPEG-4 audiobook — same MP4 container/atoms as .m4a
	".m4p":  true, // legacy iTunes DRM AAC; tags parse even if playback can't decrypt
	".mp4":  true, // lossy audio inside MP4 container, uncommon but valid
	".ogg":  true,
	".oga":  true, // Ogg audio (Vorbis/Opus/FLAC-in-Ogg); same dhowden path as .ogg
	".wav":  true,
	".aif":  true,
	".aiff": true,
	".aifc": true, // AIFC = compressed-AIFF FORM type; same chunk-walker shape, accepted by extractAIFFWithContext
	".wv":   true, // WavPack; its correction file (.wvc) is a dependency of its row, never a track (correction.go)
	".ape":  true, // Monkey's Audio
}

// ExtractorVersion stamps every scanned track row (the `extractor_version`
// column). Bump it whenever tag-extraction LOGIC changes so the scan-skip
// gate (scanner.go) re-extracts any row whose stored stamp is < this value —
// a self-healing metadata migration with no explicit DB rewrite, mirroring
// analyze.WaveformSchemaVersion. MUST stay >= 1: a row's column default is 0,
// and the gate skips when `stored >= ExtractorVersion`, so at 0 the check
// would be `0 >= 0` (true) and nothing would ever re-extract.
//
// Bumped to 1 with the MP4 © atom canonicalization in normaliseRawTagKey
// (year / composer / multi-value artist were silently dropped for M4A). The
// first scan after this ships re-extracts every existing row once (all
// formats), then size+mtime skips resume.
//
// Bumped to 2 with the disc-subfolder parent folder-art fallback
// (extractLocalArtwork): the first scan after this ships re-extracts every
// stale row once so existing multi-disc albums (Album/cover.jpg +
// Album/Disc 1/track) pick up their album-root cover. The version-stale
// diff-guard (scanner.go reExtractUnchanged) keeps rows whose merged
// re-extract is byte-identical OUT of the iOS delta — only rows that
// actually gained something (art, extractor fixes) bump indexed_at.
//
// v3 (duplicates PR D): capture the FLAC STREAMINFO audio MD5 into the
// unexported Track.audioMD5 → tracks.audio_md5 (migration v32) — the
// identical-audio / different-audio duplicate evidence. The bump
// re-opens every file once over its mount (the 1→2 bump's measured
// precedent); per-file the MD5 read is free (the 34-byte STREAMINFO
// body was already in hand, previously discarded).
//
// v4 (artwork right-sizing): PNG covers (embedded APIC + cover.png /
// folder.png) are now accepted — transcoded to JPEG by
// scaleLocalArtwork — where the JPEG-only V1 gate silently skipped
// them. The bump's stamp-gated re-extract is what backfills those
// PNG-cover albums; tracks whose merged re-extract is byte-identical
// (the overwhelming majority) stay OUT of the iOS delta via the
// version-stale diff-guard, and already-cached oversized JPEG covers
// are handled by RunArtworkRescaleOnce, not this re-extract (the
// stampLocalArtwork Stat hit skips them here).
//
// v5 (DST typing + all-DFF duration, docs/DSTFeasibility.md §5/§6):
// DST-compressed DSDIFF rows now stamp SampleRate/IsDSD/BitsPerSample
// + the additive `Compression = "DST"` wire discriminator + Duration
// from FRTE, and EVERY DFF (compressed or not) gains Channels (CHNL)
// + Duration (net-new — the extractor never computed DFF duration
// before). The bump re-extracts existing DFF rows once so
// already-scanned SACD rips re-serve typed; iOS's delta sync then
// updates its rows through the same upsert chokepoint that maps
// `compression == "DST"` onto its canonical DST codec marker.
//
// v6 (SACD ISO expansion, sacd.go): `.iso` joins the discovery gate and
// an SACD image expands into virtual DST track rows at
// "<iso>/st/NN.dff" (TOC-derived tags; no container row; the pinned
// cross-repo path grammar in PROTOCOL.md). ISO pickup itself comes
// from the DISCOVERY gate (never-walked files have no rows to be
// stale), so this bump is the standing every-extraction-change rule —
// it makes any FUTURE sacd.go fix re-expand existing virtual rows.
// Unchanged non-ISO rows ride reExtractUnchanged's diff-guard onto the
// light version stamp, so no library-wide re-enrich wave fires.
// v7 (lyrics, Mirror-PR B1): every extraction now records the file's
// lyrics — ID3 SYLT (rendered to LRC) / USLT, Vorbis SYNCEDLYRICS /
// UNSYNCEDLYRICS / LYRICS, MP4 ©lyr, and <stem>.lrc / .ttml / .txt
// sidecars — into the unexported Track.lyrics → track_lyrics (migration
// v42), advertised as Track.lyricsTag. The bump re-opens every file once
// so already-scanned libraries gain their rows; byte-identical tag rows
// ride the version-stamp leg, which ALSO writes the lyrics row and bumps
// indexed_at only when the tag actually changed, so the iOS delta sees
// exactly the rows that gained lyrics.
// v8 (lyrics correctness, PRs #849 / #850 / #851): three changes to what
// extraction PRODUCES, none of which could reach an already-scanned
// library without this bump. `lrcTime` now clamps to 999:59.999, so a
// SYLT entry past 999 minutes renders a line the phone can parse instead
// of `[1000:00.000]`, which neither lineTag nor hoursTag accepts.
// `mergeDuplicate` keeps the LARGER DescriptorPriority, which is the
// whole fix that stops an "Amazon" / "Song ID" descriptor laundering
// itself back to the best rank through m.Lyrics()'s fabricated
// `Priority: 0`. And `lessCandidate` is a strict total order, so a pair
// the old comparator left equal now resolves the same way on every scan
// instead of flipping with Go's map iteration. Each changes the elected
// document — i.e. lyricsTag — on affected files only, and the skip gate
// at scanner.go's `existing.ExtractorVersion >= ExtractorVersion` would
// otherwise have kept the old answer forever. Byte-identical tag rows
// ride the version-stamp leg, whose writeLyricsRowTx bumps indexed_at
// only when the tag actually moved (PR #849), so the client delta stays
// bounded to the rows whose lyrics really changed.
// v9 (sparse timed coverage, mirror of iOS #1759): TextCandidate now ranks
// an LRC-shaped body whose timed lines are a SPARSE minority of its text —
// fewer than lyrics.MinimumTimedLines, or under lyrics.MinimumTimedShare
// of the non-blank lines — as PLAIN text (`text`, format `text`,
// `synced: false`) rather than `text-lrc` / `vorbis-synced`. A Genius-style
// transcript with one `[4:20]` cue was a rank-4 synced stub outranking the
// complete plain document in the same file's other frame, and a stored
// verdict the bridge could not stand behind. Same class as v8's
// lessCandidate change: it alters the ELECTED document on affected files,
// i.e. lyricsTag, and nothing but this bump reaches an already-scanned
// row. The phone is protected either way (it re-parses the body and treats
// `synced` as advisory), so the bump is for the bridge's own election and
// the honesty of what it stores; the version-stamp leg keeps the delta to
// the rows whose tag actually moved.
// v10 (SYLT bare-CR markers, mirror of iOS #1564): `hasNewlineMarker` and
// `splitMarkers` count a bare `\r` as a newline marker, as the phone has
// since 2026-09-03. A CR-only writer's frame rendered with its lines merged
// (the Trim stripped the CR from the body while `leading` / `trailing`
// read false) and its whole-line heuristic misjudged; the LRC `ToLRC`
// produces for such a file changes, so its lyricsTag changes, and only a
// bump reaches an already-scanned row. Both production bridges still sit
// at v7, so this is the same single re-extraction as v8 and v9.
// v11 (duration for every PCM container, mirror of iOS #1855's field
// report): MP4 (ALAC / AAC — the `mvhd` presentation duration), MP3
// (Xing / Info / VBRI frame counts, else a first-frame CBR estimate),
// AIFF (COMM `numSampleFrames` / rate, gated on the `SSND` payload
// fitting the file) and WAV (`data` bytes / `nAvgBytesPerSec`, gated
// the same way) now stamp `Track.Duration`, which only FLAC / DSF / DFF /
// SACD ever carried. On the phone a row without a duration falls back to
// its FILE SIZE in the track list — the deliberate pre-enrich placeholder
// that became permanent for every ALAC and MP3 track a bridge served
// (183-track demo library: all 65 ALAC + all 22 MP3 rows, 0 of 96 FLAC).
// `duration` is an existing additive wire field, so ProtocolVersion
// stays 1 and a pre-v11 phone simply keeps its fallback. Rows that
// already carried a duration re-extract byte-identical and ride the
// version-stamp leg; the rows that GAIN one are exactly the iOS delta.
//
// v12 — the duration sites v11's own docblock claims for
// plausibleDuration and did not route through it. FLAC (STREAMINFO's
// 36-bit totalSamples) and DSF (a uint64 sampleCount) each divide an
// unbounded header field by a declared rate, so a forged header stamped
// a Duration nothing downstream questions again — 99 days for FLAC's
// 2^36-1 samples at 8 kHz (2,177 years at the 1 Hz its rate field
// permits), 207,000 years for a DSF uint64 at DSD64 — and it went into
// tags_json, onto the wire, and into the phone's track list. SACD's TOC frame count goes
// through the same gate but is bounded by its own M:S:F timecode to
// about four hours, so that one is structural rather than a live fix
// and says so at the site. Also: a WAV/AIFF payload size of 0xFFFFFFFF
// — the streaming writer's "length unknown" sentinel — is treated as
// unknown rather than as 4 GiB of audio, which it passed for whenever
// the physical-size bound was itself unknown.
//
// NO legitimate file's duration changes: every rejected value is
// non-finite, non-positive, or longer than a week. The bump is the
// unconditional rule for an extraction-logic change, and the
// version-stale diff-guard is what keeps the client delta to rows that
// actually differ — here, none.
//
// v13 — the duration gate gains its FLOOR, and the IFF payload rule
// gains its zero. plausibleDuration defended the ceiling alone, so an
// `mvhd` declaring `timescale = 0xFFFFFFFF, duration = 1` stamped
// 2.3e-10 s: finite, positive, under a week, and rendered by the phone
// as "0:00" rather than as the absence it is. Its docblock matched the
// code exactly, which is why neither a test nor a review caught it —
// the gap was in the POLICY, not its implementation. And iffPayloadFits
// accepted a declared payload size of 0 as "fits", so an AIFF with a
// well-formed COMM and an SSND claiming no audio stamped ten minutes
// onto an empty file; #935 claimed that rule for both IFF walkers and
// shipped it in one (WAV was covered by accident, deriving its seconds
// from the data size it was checking).
//
// Again NO legitimate file changes: 100 ms is orders of magnitude below
// the shortest thing a library legitimately holds, and a zero-size audio
// chunk beside a non-zero frame count is an inconsistent file by
// definition.
//
// v14 — the AIFF sentinel v12 claimed, restored. v13's SSND narrowing
// runs BEFORE iffPayloadFits and subtracts the 8-byte prefix from the
// declared size, so the unknown-length sentinel arrived at the fit check
// as 0xFFFFFFF7 and the arm that refuses it saw an ordinary number. The
// fix that closed one hole opened the one beside it, in the same
// function, one release apart — and a small fixture cannot see it,
// because 0xFFFFFFF7 fails the physical-bounds check on any file under
// 4 GiB. What it reaches is the case v12 was written for: an unknown
// bound, where iffPayloadFits fails OPEN. So the sentinel is refused at
// the top of ssndSoundSpan, before any narrowing can disguise it. WAV
// does not narrow and was never affected.
//
// Once more NO legitimate file changes: 0xFFFFFFFF is what a streaming
// writer puts in a size field it cannot fill, and a genuine 4 GiB − 1
// payload is indistinguishable from it anyway (which is why RF64
// exists).
//
// v15 — three things an M4A lost, found from a user report that Rock
// and Pop listed their DSD files and none of their ALAC (2026-09-24).
// (1) dhowden/tag does not read `gnre`, the predefined-genre atom iTunes
// and Music write for every STANDARD genre, so those files carried no
// genre; extractMP4PredefinedGenre reads it when no `©gen` text exists.
// (2) dhowden keeps the data atom's 4-byte locale on every freeform
// (`----`) value, so an M4A's MusicBrainz ids reached the wire
// NUL-prefixed and its ReplayGain and ORIGINALDATE / ORIGINALYEAR did not
// parse; stripMP4FreeformLocales removes it. (3) findMoov stopped at
// 4 MiB, so an M4A written with its moov AFTER the audio (ffmpeg's
// default without -movflags +faststart) had no codec, sample rate, bit
// depth or duration.
//
// Unlike v12–v14, legitimate files DO change here: every M4A tagged by
// iTunes / Music with a standard genre, every Picard-tagged M4A, and
// every moov-at-end M4A. The version-stale diff-guard keeps the client
// delta to exactly those rows; every other row rides the version-stamp
// leg. The corrected MusicBrainz ids also make those albums eligible for
// the Cover Art Archive for the first time, so expect one artwork
// enrichment wave after the re-extract.
//
// v16 — skipID3v2 walks a STACK of prepended ID3v2 tags (at most
// maxStackedID3v2Tags), not only the first. A tagger that prepends a new
// tag without removing the old leaves two; Core Audio skips them in turn
// and plays the file (measured 2026-09-25, from the iOS app's FLAC
// follow-up to #1935, where the engine's STREAMINFO read and the scanner's
// streamStart now walk the same way). One skipped tag left the cursor on
// the second: a FLAC's fLaC check failed, dropping its sample rate, bit
// depth, duration and multi-value artists, and an MP3's frame search began
// inside a tag, where a sync in its body could pass for the first frame.
//
// Only files behind a tag stack change; the version-stale diff-guard keeps
// the client delta to exactly those rows.
//
// v17 — the compilation flag reaches the wire (`Track.Compilation`, from
// the TCMP / cpil / COMPILATION read populateFromTagMetadata already made
// for its "Various Artists" safety net). iOS keeps performers who appear
// only on compilations out of its Artists list, and a flagged album whose
// album artist is a DJ or a label is invisible to it without the flag.
// The field is omitempty, so only FLAGGED files change: they gain
// `"compilation":true` in tags_json, take the full-upsert leg (which
// re-queues their enrichment once; mergePostScanFields keeps their MBIDs
// and art meanwhile), and are the iOS delta. Every other non-ISO row
// re-extracts byte-identical and rides the version-stamp leg; SACD ISO
// virtual rows re-expand as on every bump (processSACDISO has no diff-guard),
// which the client's diff-before-write absorbs. No other field of any file
// changes — the synth's condition is unchanged.
//
// v18 — an Ogg FLAC file gets its tags (backlog B102). dhowden's Ogg reader
// looks only for a Vorbis or Opus comment packet, so a FLAC stream in Ogg (an
// .oga, or such a stream under any name) had none, and was read to its end
// to find that out. Its metadata blocks are now read from its header packets,
// laid out as a .flac file holds them (ogg_flac.go), through the same reader,
// guards and multi-value pass as a .flac file's. Only those files change:
// they gain their tags, their embedded pictures and their lyrics, take the
// full-upsert leg (their enrichment is re-queued once, with the file's own
// MusicBrainz ids now in hand) and are the iOS delta. Every other row
// re-extracts byte-identical and rides the version-stamp leg (an Ogg Vorbis
// or Opus stream is still dhowden's to read); SACD ISO virtual rows
// re-expand as on every bump. The codec stays "OGG", and an Ogg file still
// carries no sample rate, bit depth or duration: this bump is about tags.
//
// v19 — an ID3v2 tag's MusicBrainz ids and ReplayGain reach the manifest
// (backlog B116). dhowden files a TXXX frame under TXXX, TXXX_0, … and the
// MusicBrainz UFID under UFID, holding a description or an owner no lookup by
// key sees, so every MP3, DSF, AIFF and WAV lost the release id (TXXX
// "MusicBrainz Album Id"), the recording id (the UFID owned by
// http://musicbrainz.org) and its ReplayGain (TXXX "REPLAYGAIN_TRACK_GAIN" /
// "…_ALBUM_GAIN"), and every writer measured ends a TXXX value with a NUL
// dhowden keeps. id3v2NamedValues and namedValueOf (id3v2_named_values.go)
// read them under the aliases a Vorbis or MP4 name answers. Only the files
// whose tag carries one change: they gain the ids and gains, take the
// full-upsert leg (the tag's release id replaces one the enricher found by
// searching, since the re-extract's value wins mergePostScanFields; the
// enricher's cover stays until it runs again) and are the iOS delta. Their
// enrichment is re-queued once, and with a release id in hand the enricher does
// not search MusicBrainz for the release: it fetches that release's cover
// (unless the file has local art) and resolves the artist. A tag ReplayGain now
// outranks the analysis-derived loudness spliced in for a file with none (the
// PROTOCOL.md contract, which these files had not met). Every other row
// re-extracts byte-identical and rides the version-stamp leg; SACD ISO virtual
// rows re-expand as on every bump.
//
// v20 — a file's own text reaches its row where two chunk walkers let the
// path's guess win (backlog B140). The scanner fills a track's title, album and
// artist from its path before it extracts, and the DSDIFF DIIN walk and the WAV
// LIST/INFO walk wrote a field only while it was empty, which in a scan is
// never. The DIIN walk also read a 1-byte length where the DSDIFF 1.5 layout
// has a 4-byte count, so it read no title or artist any writer makes (TagLib
// writes the count, and ffmpeg and MediaInfo read it), took two chunks no
// specification defines (DIAL, DIGN) for an album and a genre, and the DFF walk
// skipped the "ID3 " chunk, which is where mutagen, and so Picard, tags a
// DSDIFF file. A DFF's DIIN title and artist and its ID3 chunk's tag now reach
// the track, the ID3 tag answering each field it has a value for and the DIIN
// the rest, as TagLib reads the two (containerText.applyUnder); an ID3 chunk
// nested in PROP counts where the file holds no root one, as TagLib reads it,
// and PROP is read up to the ID3 cap for it, where a nested tag with a cover
// over 1 MiB refused the file. A WAV's INFO title, artist, album and genre rank
// the same way beneath its ID3 chunk. A DIIN or ID3 chunk the file ends inside
// ends the walk with the format stamped and allocates nothing, where a
// truncated DIIN failed the file (indexed by name alone, no sample rate). The
// picture in a DFF's ID3 chunk is its cover.
//
// Only files carrying such text change: a DFF with a DIIN or an ID3 chunk, a
// WAV whose LIST/INFO names a title, artist or album, and a DFF cut short in a
// trailing DIIN. They take the full-upsert leg, are the iOS delta, and go back
// to the enricher, which had searched MusicBrainz with their folder names. Every
// other row re-extracts byte-identical and rides the version-stamp leg; SACD
// ISO virtual rows re-expand as on every bump.
//
// v21 — a compressed AIFF-C or WAV is named by its encoding, and counted lossy
// (backlog B124, B154). The AIFF walker named every AIFF-C "AIFF" and the RIFF
// walker every WAV "WAV", both on the lossless lists (librarycat's quality
// sets, the CarPlay optimize gate, the app's), so a µ-law AIFF-C at 44.1 kHz
// with no depth was filed CD Quality and an ADPCM WAV at 96 kHz Hi-Res, and
// either at 96 kHz was a CarPlay render candidate. An AIFF-C is named by its
// COMM compression type (aifcEncodingOf: the linear types keep "AIFF", µ-law,
// A-law and IMA4 are "ULAW", "ALAW" and "IMA4", anything else "AIFC", the
// app's name for an AIFF-C nothing has read), a WAV by its fmt format code
// (wavEncodingOf: PCM and float keep "WAV", the compressed ones are "ADPCM",
// "GSM", "ALAW", "ULAW", "MP3" and "MP2", as the app names them since its
// #2014 and #2028 but for MP2), and the six compressed names join
// IsLossyCodec. An IMA4 AIFF-C's COMM counts 64-frame packets, so its duration
// was 64 times too short (0.4688 s for a 30 s file) and now counts its frames;
// an "AIFC" of a compression the bridge does not know gets no duration, its
// count being in units it cannot read. A WAV whose format code the bridge does
// not know keeps "WAV", the app's name for it, and loses its rate, as a DFF of
// an unknown compression does, so the lossless name claims no quality tier.
// The linear AIFF-C types the old depth list lacked (42ni, FL32, FL64) gain
// their depth. A WAV of code 0x0050 is "MP3" where its MPEG1WAVEFORMAT header
// names layer III. And the first COMM or fmt chunk the walk can read names the
// file, a later one skipped whole, as TagLib (and ffmpeg, for a WAV) reads it:
// parsed one on top of the other, a second chunk's codec landed beside the
// first one's depth.
//
// Only those files change: they take the full-upsert leg (their enrichment is
// re-queued once) and are the iOS delta, where the app already files ULAW,
// ALAW, IMA4, ADPCM, GSM and MP3 as lossy and AIFC in no tier, and MP2 in none
// yet (backlog B158). Every linear AIFF, AIFF-C and WAV
// re-extracts byte-identical and rides the version-stamp leg; SACD ISO virtual
// rows re-expand as on every bump.
//
// v22 — a Vorbis DATE dhowden cannot parse no longer reads as year 1 (backlog
// B222, B234). dhowden's Vorbis reader (FLAC, Ogg Vorbis, Opus, Ogg FLAC)
// parses DATE with a layout chosen by its length and answers the zero time's
// year, 1, for anything else, and the parseYearPrefix fallback ran only on a
// 0, so an ISO timestamp ("2017-01-27T12:00:00Z"), "1974?", "2019/03/22" or a
// DATE holding no year indexed as year 1, which the year pass never fills and
// which splits an album on the phone. A Vorbis 1 is now re-read like a 0, and
// the fallback asks each year tag in turn for a year (rawDateYear) where it
// read only the first present, so a DATE holding none beside a YEAR holding
// one reads the YEAR, as the app does.
//
// Only those rows change: a row whose year moves is held to the scan's tail
// (#1128's reconcile hold, since Year is one of its four fields), where the
// passes fill a DATE holding no year from its folder, and it then takes the
// full-upsert leg (its enrichment re-queued once) and is the iOS delta. Every
// other row re-extracts byte-identical and rides the version-stamp leg; SACD
// ISO virtual rows re-expand as on every bump.
//
// v23 — explicit content reaches the wire (`Track.Explicit`). Any signal
// wins: an MP4 `rtng` of 1 or 4 (dhowden's atom map skips it), ITUNESADVISORY
// or EXPLICIT as an MP4 freeform atom of any mean, a Vorbis comment or an
// ID3v2 TXXX, or a marker on the raw track title. The text values are "1",
// "4", "true", "yes", "explicit" and "e" after trim and case-folding. A
// present `rtng` of 0 or 2 does not cancel another signal. The field name is
// exact, ignoring case; ITUNES_ADVISORY is not read. Within one field the
// first value wins: a FLAC comment block is read in order because dhowden's
// map keeps the last. A title marker is [E], [Explicit] or [Explicit Version]
// anywhere, or a title that ends with (Explicit) or (Explicit Version). That
// title is the title tag when one was read, and the filename stem when it
// was not. Clean forms and the bare word are not explicit, and neither is an
// album title. A UPnP row stays unset: the client applies the same title
// markers to the DIDL title. Nothing shipped at 23 before the title markers,
// the filename stem and the first Vorbis value were included, so the v23
// re-extract is the backfill. Only those rows change: a row the tags or the
// title now mark explicit takes the
// full-upsert leg (its enrichment re-queued once) and is the iOS delta. Every
// other row re-extracts byte-identical and rides the version-stamp leg; SACD
// ISO virtual rows re-expand as on every bump. ProtocolVersion stays 1.
//
// v24 — a repeated Vorbis comment for GENRE, ALBUM, COMPOSER, CONDUCTOR or
// WORK is joined with "; " (backlog B328). dhowden's map keeps the last
// value, so a FLAC the app reads as "Rock; Pop" arrived from the bridge as
// "Pop". The join is the app's VorbisCommentParser rule: empty values
// skipped before they count, comment order kept, 64 values per comment
// block, a later block appended. TITLE stays dhowden's last value; the
// first non-empty TITLE is only the explicit verdict's. ARTIST and
// ALBUMARTIST were already joined and stay uncapped. Only a row whose
// joined field differs from the value it stored takes the full-upsert leg
// (its enrichment re-queued once) and is the iOS delta. Every other row
// re-extracts byte-identical and rides the version-stamp leg; SACD ISO
// virtual rows re-expand as on every bump. ProtocolVersion stays 1.
//
// v25 — an Ogg row carries the format facts its container holds (backlog
// B118). An Ogg FLAC stream is read from the same STREAMINFO the .flac
// path reads, on the join oggFLACMetadata builds: codec FLAC, sample rate,
// bit depth, channel count, duration from the total sample count, and the
// audio MD5 when STREAMINFO carries one. Vorbis reads its identification
// header for rate and channels. Opus reads its channel count and the
// 48 kHz clock, and the duration subtracts the pre-skip. Vorbis and Opus
// stay codec OGG, with no bit depth, and their duration is the last page
// granule, read from the tail of the file. A truncated or malformed file
// keeps the codec alone. Only an Ogg row whose new facts differ takes the
// full-upsert leg. Every other row re-extracts byte-identical and rides
// the version-stamp leg, including a library that holds no Ogg file: the
// bump re-reads each version-stale file once and stamps it. SACD ISO
// virtual rows re-expand as on every bump. ProtocolVersion stays 1.
//
// v26 — an ID3v2 tag's TXXX:WORK is its work, and its content group (TIT1)
// only when it holds none (backlog B127). MusicBrainz Picard writes the work
// to TXXX:WORK and the grouping to TIT1 by default, and the work to TIT1 and
// the grouping to GRP1 under "Save iTunes compatible grouping and work"; the
// work was read from TIT1 alone, so every default-mode MP3, DSF, AIFF, WAV
// and DFF stored its grouping as its work, or no work. workOf takes the first
// TXXX (TXX) named WORK whose value is not empty, matched as B116's named
// values are, and TIT1 only in a tag with none; a version 2.2 tag's content
// group, TT1, which was never read, is read now too. Only the rows whose work
// changes take the full-upsert leg (their enrichment re-queued once) and are
// the iOS delta: a tag whose TXXX:WORK differs from its TIT1 or stands alone,
// and a version 2.2 tag holding TT1 or TXX:WORK. Every other row re-extracts
// byte-identical and rides the version-stamp leg; SACD ISO virtual rows
// re-expand as on every bump. ProtocolVersion stays 1.
//
// v27 — the AIFF, WAV, DFF and DSF walks apply the filename-stem explicit
// marker when they read no title tag (backlog B466). The v23 rule already
// said the stem counts when no title tag was read, and readDhowdenTags
// applied it on its no-tags branch, but a chunk walk that found no ID3 (or,
// for WAV, a LIST/INFO with no title) left Explicit false. applyStemExplicitMark
// is that branch, shared. A WAV with an untitled ID3 chunk already counted
// the stem through populateFromTagMetadata. Only a row the stem now marks
// explicit takes the full-upsert leg (its enrichment re-queued once) and is
// the iOS delta. Every other row re-extracts byte-identical and rides the
// version-stamp leg; SACD ISO virtual rows re-expand as on every bump.
// ProtocolVersion stays 1.
//
// Not bumped for the sample kind (backlog B513, Track.SampleFormat), though
// the WAV, AIFF, FLAC and ALAC reads record it since then. It lives in a
// column of its own (tracks.sample_format), which the version-stale diff
// does not compare, and its backfill reaches every row extracted before it
// without re-reading the library: migrate decides each row its codec decides,
// and BackfillSampleFormats reads only the headers of the WAV and AIFF rows,
// the formats a file can hold either kind in, where a bump re-opens every
// file once. A later change to what the kind reads is a bump like any other:
// the stamp leg records the kind a re-read finds (writeSampleFormatTx).
// v30 preserves the first parsed DFF PROP format facts across duplicate PROP.
//
// v31 — a track or disc number written with its total, "of" its total or
// padded reads as its number (backlog B743, found by the 0.2.3 Docker upgrade
// test on 0.2.2 and the candidate alike). dhowden's Vorbis reader (FLAC, Ogg
// Vorbis, Opus, Ogg FLAC) is strconv.Atoi of the whole value with the error
// dropped, so TRACKNUMBER=1/2 indexed as track 0 and its album played out of
// order, and its ID3v2 reader read " 3 " and "3 of 12" as 0. numberAsWritten
// reads them by leadingTagNumber, and the presence gates now ask for an
// ID3v2.2 tag's TRK and TPA and an ID3v1.1 tag's track byte, which dhowden
// reads and the gates left absent, each in a tag of that format alone. Only a
// row whose track or disc number changes takes the full-upsert leg (its
// enrichment re-queued once) and is the iOS delta; one whose track number
// moves is held to the scan's tail first (#1128's hold), and a number the
// file's name gave it gives way to the tag's, since the track-number pass
// fills only a missing one. Every other row re-extracts byte-identical and
// rides the version-stamp leg; SACD ISO virtual rows re-expand as on every
// bump. ProtocolVersion stays 1.
//
// v32 — WavPack (.wv) and Monkey's Audio (.ape) are indexed, decoding nothing
// (backlog B489): the format from each file's own header (wavpack.go, ape.go),
// the tags from its APEv2 tag (apev2.go), dhowden's ID3v1 read only where it
// has none, and a hybrid WavPack stream's correction file (.wvc), a dependency
// of its row, never a track (correction.go): codecs WAVPACK, WAVPACK-LOSSY,
// WAVPACK-DSD and APE. No existing row changes: a file of another format
// re-extracts byte-identical and rides the version-stamp leg; SACD ISO virtual
// rows re-expand as on every bump. What a client that does not declare the
// formats sees is unchanged (X-Bridge-Formats, PROTOCOL.md). ProtocolVersion
// stays 1.
//
// v33 — M4A work atoms (©wrk) and freeform WORK only under the exact
// com.apple.iTunes mean are read by the ilst walk (B428). Existing work answers
// keep their precedence; newly populated rows join the delta, unchanged rows
// only stamp. Protocol stays 1.
//
// v34 — an ID3v2.2 tag's years are read: TYE, its release year, and TOR, its
// original year (backlog B1798). dhowden reads TYE, but the presence gate asked
// for the longer names alone, so every file with such a tag (iTunes wrote them
// for years) indexed with no year, and nothing asked for TOR. Each is asked for
// in a tag of that format alone, by its exact name. Only a row whose year or
// original year changes takes the full-upsert leg (its enrichment re-queued
// once) and is the iOS delta. One whose year moves is held to the scan's tail
// first (#1128's hold) and votes there on its album's year, so a row beside it
// that the year pass then moves is in the delta too. One that loses the vote
// keeps the year it showed, its record of its tag renewed, and is stamped. One
// that already shows its TYE, because its album gave it that year, loses the
// pass's record alone and is stamped. A year is also part of what makes two rows copies of one track,
// so where duplicates are filtered a changed year can bring back a copy that
// was held back, or hold one back. Every other row re-extracts byte-identical and rides the
// version-stamp leg; SACD ISO virtual rows re-expand as on every bump.
// ProtocolVersion stays 1.
const ExtractorVersion = 34

// Extract reads as much metadata as it can from the file at absPath and
// fills in the Track at t. Path, Size, ModTime on t MUST already be set by
// the scanner; Extract only fills tag/format fields.
//
// Missing or unparseable tags are NOT an error — a file with no metadata
// still gets indexed (we fall back to path-derived heuristics later). What
// is an error: a file that could not be read whole (ExtractWithContext),
// and a file the DSF, DFF, AIFF or WAV walk refuses as not its format, which
// the scanner indexes by name all the same.
//
// Equivalent to ExtractWithContext(absPath, t, nil) — preserved for
// callers (existing tests, anyone with a one-shot tag read) that don't
// run the local-artwork extraction pipeline.
func Extract(absPath string, t *Track) error {
	return ExtractWithContext(absPath, t, nil)
}

// trackLogPath is how an extractor names its file in a log line: the
// library-relative path the scanner set on the track before extracting, or
// the base name when a caller set none, never the absolute path. The
// bridge's privacy page promises that paths into the library appear
// library-relative. A line that names a read's failure beside it gives the
// failure as walkErrReason says it: the file's own read, seek or stat error
// is an *fs.PathError naming the absolute path (faultNotingSource hands each
// parser the error as the file gave it), which the MP4 walks' warnings
// logged whole until B604. The older warnings of the other extractors still
// name the absolute path, and the page says so.
func trackLogPath(absPath string, t *Track) string {
	if t != nil && t.Path != "" {
		return t.Path
	}
	return filepath.Base(absPath)
}

// ExtractWithContext extracts tags for absPath into t (format-dispatched via
// extractByFormat), then backfills a MISSING track number from the filename's
// leading "NN" (e.g. ".../06. Congeniality.flac" → 6). Many files carry the
// number in the name but no track-number tag, which leaves them unordered on
// iOS (album order is disc+track). The backfill fires ONLY when the tag is
// absent — it never overrides a real tag — and parseLeadingTrackNumber's
// bounded, punctuation-anchored pattern keeps a year/title prefix from being
// misread. Bit-exact: a manifest-level fill, not a file edit.
//
// A file it could not read whole is an error, readIncompleteError
// (readFault answers it), whatever the extractor made of it: the open failed,
// or a read, seek or stat of the file failed with anything but an answer
// about what the file holds (faultNotingSource says which those are). A
// parser that drops such a failure and reads on (dhowden answers any read
// error as a tag it cannot parse, the MP4 walks and the FLAC format read log
// theirs) leaves a Track built from part of the file, or from nothing of it
// but the path's guess; the scanner must not write it (backlog B134). What
// the extractors made of it is left in t, which the caller discards.
func ExtractWithContext(absPath string, t *Track, ec *ExtractContext) error {
	// Text that is not UTF-8 is replaced before the caller stores the track.
	// A read that did not complete still returns above the write, and the
	// replacement on that discarded track changes nothing that is stored.
	defer coerceStoredUTF8(t)
	// Every open and read of the audio file goes through openAudioFile,
	// which notes, in this call's own copy of the context, the first that
	// did not complete.
	var run ExtractContext
	if ec != nil {
		run = *ec
	}
	run.reads = &readFaults{}
	err := extractByFormat(absPath, t, &run)
	if run.reads.first != nil {
		return &readIncompleteError{err: run.reads.first}
	}
	// The folder art this row was given, by identity, for the skip gate
	// (folderArtDrifted): every row a scan writes from here records it,
	// whichever extractor ran and whichever art won, a file its extractor
	// refused included (the scan writes that one by its name).
	if ec != nil && ec.ArtworkCacheDir != "" {
		recordFolderArtKey(absPath, t, ec)
	}
	if err != nil {
		return err
	}
	fillTrackNumberFromFilename(absPath, t)
	// Lyrics: the sidecar beside the file joins the embedded candidates
	// the format extractors collected, then ONE document is picked.
	applySidecarLyrics(absPath, t, ec)
	resolveLyrics(t)
	return nil
}

// parseLeadingTrackNumber extracts a leading 1–3 digit track number from a
// filename stem (extension already stripped). The digits must be followed by
// a punctuation separator — '.', '-', '_', or ')' — optionally spaced
// ("06. Title", "06 - Title", "06_Title"). Requiring punctuation (not a bare
// space) keeps a numeric title ("12 Monkeys") from being misread; the
// >3-digit guard rejects a bare year prefix ("1984 - …"). Returns (n, true)
// for 1..999, else (0, false).
func parseLeadingTrackNumber(stem string) (int, bool) {
	i := 0
	for i < len(stem) && i < 3 && stem[i] >= '0' && stem[i] <= '9' {
		i++
	}
	if i == 0 {
		return 0, false // no leading digit
	}
	if i < len(stem) && stem[i] >= '0' && stem[i] <= '9' {
		return 0, false // >3-digit run (e.g. a "1984" year) — not a track
	}
	j := i
	for j < len(stem) && stem[j] == ' ' {
		j++
	}
	if j >= len(stem) {
		return 0, false // digits with no following title — too ambiguous
	}
	switch stem[j] {
	case '.', '-', '_', ')':
		// punctuation separator — looks like a track prefix
	default:
		return 0, false
	}
	n, err := strconv.Atoi(stem[:i])
	if err != nil || n < 1 || n > 999 {
		return 0, false
	}
	return n, true
}

// fillTrackNumberFromFilename backfills t.TrackNumber from the filename's
// leading "NN" when the tag-derived value is ABSENT (nil, or the 0 sentinel
// the dhowden fallback writes for "no tag"). A real (>0) tag value is never
// overridden.
func fillTrackNumberFromFilename(absPath string, t *Track) {
	if t.TrackNumber != nil && *t.TrackNumber > 0 {
		return
	}
	stem := filepath.Base(absPath)
	stem = strings.TrimSuffix(stem, filepath.Ext(stem))
	if n, ok := parseLeadingTrackNumber(stem); ok {
		t.TrackNumber = &n
	}
}

// extractMP4WithContext handles the MP4 container family (.m4a/.mp4/.m4b/.m4p):
// distinguish ALAC from AAC, capture ALAC source bit depth, then hand the
// rewound reader to dhowden for tags. Split out of extractByFormat so that
// dispatcher's cognitive complexity stays in budget (SonarCloud go:S3776) —
// the logic is unchanged from the inlined case.
func extractMP4WithContext(absPath string, t *Track, ec *ExtractContext) error {
	// MP4 container — distinguish ALAC from AAC via the sample-
	// description box (`tag.FileType()` doesn't actually do this
	// for MP4 in dhowden/tag, despite the documented promise; their
	// source carries a `FIXME: actually detect this` for the
	// ALAC FileType constant). Open the file once for the codec
	// walk + tag read; rewind in between. Per Gemini A1 / iOS
	// bug review #1.
	f, err := openAudioFile(absPath, ec)
	if err != nil {
		return err
	}
	defer f.Close()
	// Log walker errors at Warn so a corrupted container, truncated
	// atom tree, or NFS glitch mid-seek surfaces in the operator's
	// scanner log instead of being silently swallowed. Per
	// CodeRabbit Trivial round-1 on PR #168 — degraded-but-functional
	// outcomes use Warn per the project logging convention. Codec
	// stays unset on failure so downstream classification falls
	// through to the extension-derived name.
	if codec, err := extractMP4Codec(f); err != nil {
		scanLogger.Warn("mp4 codec walk failed; falling back to extension classification",
			"path", trackLogPath(absPath, t), "err", walkErrReason(err))
	} else if codec != "" {
		t.Codec = codec
		if codec == "ALAC" {
			// Apple Lossless is integer-only (backlog B513). AAC states no
			// PCM kind.
			t.SampleFormat = SampleFormatInteger
		}
	}
	// When the codec walk identified ALAC, descend one level into
	// the inner `alac` config atom to capture the source bit depth
	// from ALACSpecificConfig (the `dhowden/tag` MP4 path does NOT
	// surface it). `canSetBitsPerSample` keeps the gate aligned
	// with the wider lossless set; for MP4 today that's effectively
	// ALAC only — `mp4a` paths fall through. Logged at Warn on
	// walker failure with manifest carrying nil bits (consistent
	// with the codec-walk Warn path above).
	if canSetBitsPerSample(t.Codec) {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return err
		}
		if bits, err := extractALACBitDepth(f); err != nil {
			scanLogger.Warn("mp4 ALAC bit-depth walk failed; manifest will carry nil bits",
				"path", trackLogPath(absPath, t), "err", walkErrReason(err))
		} else if bits > 0 {
			t.BitsPerSample = &bits
		}
	}
	// Sample rate: ALAC reads the authoritative rate from
	// ALACSpecificConfig (so hi-res 96/192 kHz survives), AAC reads the
	// AudioSampleEntry 16.16 rate. Unlike bits, rate is meaningful for
	// the lossy `mp4a` path too, so this runs regardless of codec — it
	// moves AAC tracks out of the composition bar's "Unknown" bucket.
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if rate, err := extractMP4SampleRate(f); err != nil {
		scanLogger.Warn("mp4 sample-rate walk failed; manifest will carry nil sampleRate",
			"path", trackLogPath(absPath, t), "err", walkErrReason(err))
	} else if rate > 0 {
		t.SampleRate = &rate
	}
	// Duration: the `mvhd` presentation duration (movie timescale),
	// which is what AVFoundation reports as the asset duration and what
	// the FLAC / DSF / DFF paths' sample-count arithmetic lands for
	// those containers. findMoov rewinds the reader itself. A missing
	// or malformed box is honest suppression (nil duration, no Warn —
	// the same errMP4StructureNotFound contract the rate walk uses);
	// only a genuine I/O failure is worth an operator's attention.
	if d, err := extractMP4Duration(f); err != nil {
		scanLogger.Warn("mp4 duration walk failed; manifest will carry nil duration",
			"path", trackLogPath(absPath, t), "err", walkErrReason(err))
	} else if plausibleDuration(d) {
		t.Duration = &d
	}
	// Seek to head before handing the reader to dhowden/tag —
	// the codec / bit-depth / sample-rate / duration walks all
	// consumed bytes.
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if err := extractViaDhowdenFromReader(f, absPath, t, ec); err != nil {
		return err
	}
	// Preserve every work already selected by populateFromTagMetadata. This
	// supplemental read also runs when dhowden could not parse the metadata,
	// just like the genre and advisory walks below.
	if t.Work == "" {
		if raw, err := extractMP4WorkTags(f); err != nil {
			scanLogger.Warn("mp4 work walk failed; manifest will carry no work",
				"path", trackLogPath(absPath, t), "err", walkErrReason(err))
		} else if work, ok := workOf(tag.MP4, raw, nil); ok {
			t.Work = work
		}
	}
	// The iTunes predefined genre (`gnre`), which dhowden does not read —
	// see extractMP4PredefinedGenre. Only when no text genre was found: a
	// file carrying `©gen` chose its text on purpose, and iTunes writes one
	// atom or the other. findMoov rewinds the reader itself.
	if t.Genre == "" {
		if genre, err := extractMP4PredefinedGenre(f); err != nil {
			scanLogger.Warn("mp4 predefined-genre walk failed; manifest will carry no genre",
				"path", trackLogPath(absPath, t), "err", walkErrReason(err))
		} else if genre != "" {
			t.Genre = genre
		}
	}
	// Freeform ITUNESADVISORY and EXPLICIT, any mean. dhowden keeps a
	// `----` only for com.apple.iTunes and two other means, so a walk
	// here is what sees the rest. The first value of each name wins;
	// a walk that fails leaves the title marker populate already set.
	if advisory, explicitField, err := extractMP4FreeformAdvisory(f); err != nil {
		scanLogger.Warn("mp4 freeform-advisory walk failed; the other explicit signals stand",
			"path", trackLogPath(absPath, t), "err", walkErrReason(err))
	} else if ExplicitVerdict(ExplicitSignals{ItunesAdvisory: advisory, Explicit: explicitField}) {
		t.Explicit = true
	}
	// The iTunes content rating (`rtng`), which dhowden does not read.
	// 1 or 4 is one more explicit signal (ExplicitVerdict). A present 0
	// or 2 does not cancel a freeform, an EXPLICIT field or a title
	// marker. Absence is not an error; a walk that fails leaves the
	// other signals.
	if rating, found, err := extractMP4ContentRating(f); err != nil {
		scanLogger.Warn("mp4 content-rating walk failed; the other explicit signals stand",
			"path", trackLogPath(absPath, t), "err", walkErrReason(err))
	} else if found && ExplicitVerdict(ExplicitSignals{Rtng: &rating}) {
		t.Explicit = true
	}
	return nil
}

// extractByFormat is the context-aware variant of Extract. When ec
// is non-nil and ec.ArtworkCacheDir is non-empty, after tag extraction
// the local-artwork pipeline runs (extractLocalArtwork): an embedded
// picture, or a directory-level cover (folderArtCandidates), is hashed
// (SHA-256), atomic-written to <ec.ArtworkCacheDir>/local-<hash>-500.jpg,
// and t.ArtworkMBID is stamped with `local-<hash>`. The /v1/artwork
// handler serves the file transparently via its relaxed MBID regex.
//
// The cache file is JPEG whatever the source: JPEG and PNG are accepted
// by their magic bytes, and scaleLocalArtwork transcodes a PNG, so the
// `*-500.jpg` path and its `image/jpeg` Content-Type stay honest. This
// said until 2026-09-29 that only JPEG was accepted and PNG was a
// follow-up; PNG candidates joined with the scaler (folderArtCandidates).
func extractByFormat(absPath string, t *Track, ec *ExtractContext) error {
	ext := strings.ToLower(filepath.Ext(absPath))
	// KEEP IN SYNC with the Ext map: every extension routed to a
	// dedicated case below must also be registered in Ext, or the
	// scanner's discovery gate skips those files before they ever
	// reach this dispatcher. TestExtCoversDispatcher pins it.
	switch ext {
	case ".iso":
		// SACD ISO expansion happens in the scanner worker via
		// processSACDISO (one container → N virtual rows — this 1:1
		// dispatcher cannot express it). The case exists to satisfy
		// the Ext↔dispatcher lockstep above; reaching it means a
		// non-scanner caller fed an ISO — extract nothing, no error.
		return nil
	case ".dsf":
		return extractDSFWithContext(absPath, t, ec)
	case ".dff":
		return extractDFFWithContext(absPath, t, ec)
	case ".aif", ".aiff", ".aifc":
		return extractAIFFWithContext(absPath, t, ec)
	case ".wav":
		return extractWAVWithContext(absPath, t, ec)
	case ".wv":
		return extractWavPackWithContext(absPath, t, ec)
	case ".ape":
		return extractAPEWithContext(absPath, t, ec)
	case ".m4a", ".mp4", ".m4b", ".m4p":
		return extractMP4WithContext(absPath, t, ec)
	case ".mp3":
		// MP3 is unambiguous; stamp the codec at the path level so
		// the iOS `Track.codec` filter matches "MP3" without
		// fallback. dhowden's `tag.FileType()` IS reliable for MP3
		// (returns `tag.MP3`), but we set it directly here to avoid
		// an extra step.
		t.Codec = "MP3"
		// Open once: read the sample rate + duration from the first
		// MPEG frame (dhowden surfaces tags but not frame geometry),
		// then rewind and hand the same handle to the tag reader — the
		// single-open-then-rewind pattern the FLAC branch uses. Bit
		// depth stays nil (not meaningful for a lossy codec). Duration
		// comes from a Xing / Info / VBRI frame count when the encoder
		// wrote one, else the first frame's bitrate against the audio
		// byte span (exact for CBR, the classic estimate for a
		// header-less VBR file) — see extractMP3Format.
		f, err := openAudioFile(absPath, ec)
		if err != nil {
			return err
		}
		defer f.Close()
		if fmtInfo, err := extractMP3Format(f); err != nil {
			scanLogger.Warn("mp3 frame parse failed; manifest will carry nil sampleRate + duration",
				"path", trackLogPath(absPath, t), "err", err)
		} else {
			if fmtInfo.sampleRate > 0 {
				rate := fmtInfo.sampleRate
				t.SampleRate = &rate
			}
			if plausibleDuration(fmtInfo.duration) {
				d := fmtInfo.duration
				t.Duration = &d
			}
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return err
		}
		return extractViaDhowdenFromReader(f, absPath, t, ec)
	case ".ogg", ".oga":
		// Vorbis and Opus stay OGG. An Ogg FLAC stream is restamped
		// FLAC from its STREAMINFO once the header join is in hand.
		t.Codec = "OGG"
		return extractOggWithContext(absPath, t, ec)
	case ".flac":
		// Pre-fix the FLAC branch opened the file twice: once for
		// `extractFLACFormat` (`flac.ParseFile`) and once for
		// `extractViaDhowdenWithContext` (`os.Open` + `tag.ReadFrom`).
		// On NAS-mounted libraries (or low-RAM Pi hosts where pages
		// get evicted between reads), the embedded artwork — usually
		// 5–10 MiB JPEGs — went over the wire twice per track, halving
		// scanner throughput. Per Gemini A8 / iOS bug review #7.
		//
		// Open once, hand the *os.File to both layers with a
		// Seek(0,Start) between. flac.New buffers internally via
		// bufio.NewReader so the file's read pointer is somewhere
		// inside the FLAC blocks when it returns; the Seek rewinds
		// for tag.ReadFrom (which is io.ReadSeeker-shaped). On local
		// disk this is a no-op (kernel page cache absorbed the second
		// open before too); on a NAS mount it halves the per-track
		// network read.
		f, err := openAudioFile(absPath, ec)
		if err != nil {
			return err
		}
		defer f.Close()
		if err := extractFLACFormatFromReader(f, absPath, t); err != nil {
			// Format parse failure is non-fatal — the tag pass below may
			// still populate the track — but a corrupt STREAMINFO leaves
			// it with no sampleRate/bits/duration, so surface a breadcrumb
			// (DSF returns the err → scanner logs; MP3/MP4 log at Warn).
			// Kept non-fatal: don't fail the whole extraction.
			scanLogger.Warn("flac format parse failed; sampleRate/bits/duration will be nil", "path", absPath, "err", err)
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return err
		}
		// The picture allocation guard runs behind
		// extractViaDhowdenFromReader (in readDhowdenTags), for every
		// extension: dhowden picks its parser by the file's first bytes, so
		// a FLAC-shaped .mp3 is read as FLAC too (dhowden_picture_guard.go).
		if err := extractViaDhowdenFromReader(f, absPath, t, ec); err != nil {
			return err
		}
		// dhowden/tag's Vorbis reader collapses multi-value tags into a
		// single value (last-wins map insert) — a FLAC tagged with
		// `ARTIST=Abdullah Ibrahim` + `ARTIST=Ekaya` arrives at
		// `m.Artist() == "Ekaya"`, losing the primary credit. A third
		// pass over the same file handle reads the raw Vorbis Comment
		// block via mewkiz/flac and overrides `t.Artist` /
		// `t.AlbumArtist` with `"; "`-joined strings when multi-value
		// is detected. Cheap: only the Vorbis Comment block body is
		// actually parsed (typically a few hundred bytes); every other
		// block, PICTURE included, is seeked past using the length its
		// header declares. No extra `os.Open` — uses the same
		// `*os.File` after a rewind.
		//
		// That claim was true of the INTENT and false of the code until
		// 2026-09-23: the walk called block.Skip(), which drains. The
		// wording is kept because it is what the pass is for.
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return err
		}
		applyFLACMultiValueArtists(f, t)
		return nil
	default:
		return extractViaDhowdenWithContext(absPath, t, ec)
	}
}

// extractViaDhowden uses github.com/dhowden/tag to read common tag formats.
// Supports ID3v1/2 in MP3, iTunes tags in M4A/MP4, Vorbis comments in FLAC
// and OGG. Unsupported extensions return nil without modifying t — a file
// indexed only by name is still useful, and enrichment (PR #8) can fill in.
func extractViaDhowden(absPath string, t *Track) error {
	return extractViaDhowdenWithContext(absPath, t, nil)
}

// extractViaDhowdenWithContext is the variant called from
// ExtractWithContext for non-FLAC paths. Opens the file itself and
// hands it to extractViaDhowdenFromReader. The FLAC path uses
// extractViaDhowdenFromReader directly — see ExtractWithContext for
// the single-open-then-rewind pattern.
func extractViaDhowdenWithContext(absPath string, t *Track, ec *ExtractContext) error {
	f, err := openAudioFile(absPath, ec)
	if err != nil {
		return err
	}
	defer f.Close()
	return extractViaDhowdenFromReader(f, absPath, t, ec)
}

// extractViaDhowdenFromReader is the underlying tag-reading worker.
// Takes an already-open io.ReadSeeker so the FLAC branch in
// ExtractWithContext can hand off the same *os.File previously used
// by extractFLACFormatFromReader (after a Seek(0,Start)) — single
// open per FLAC scan instead of two. The tags are read by
// readDhowdenTags, which hands the dhowden Metadata (holding the
// embedded APIC bytes behind its Picture() accessor) to
// extractLocalArtwork, so embedded art and the folder.jpg fallback run
// from the same code path.
//
// Per Gemini A8 / iOS bug review #7.
//
// An Ogg FLAC stream, which dhowden's Ogg reader cannot read (it reads the
// whole file looking for a Vorbis or Opus comment packet), is read from its
// own metadata blocks instead, laid out as a .flac file holds them
// (oggFLACMetadata, ogg_flac.go), and the FLAC multi-value pass follows, as it
// follows the tag read of a .flac file. So an Ogg FLAC file's tags are a .flac
// file's in every respect, whatever the file is called.
func extractViaDhowdenFromReader(f io.ReadSeeker, absPath string, t *Track, ec *ExtractContext) error {
	if flac, ok := oggFLACMetadata(f); ok {
		applyJoinedFLACFacts(flac, absPath, t)
		err := readDhowdenTags(flac, absPath, t, ec)
		if _, serr := flac.Seek(0, io.SeekStart); serr == nil {
			applyFLACMultiValueArtists(flac, t)
		}
		return err
	}
	return readDhowdenTags(f, absPath, t, ec)
}

// readDhowdenTags reads f's tags through dhowden into t, and runs the local
// artwork pipeline over the embedded picture it found, or the folder's.
//
// It is the one call of tag.ReadFrom, so both dhowden guards are here, for
// every extension: a file whose pictures would make dhowden allocate beyond
// what the file holds (dhowden_picture_guard.go), or whose ID3v2 tag would
// make it rename repeated frames, or store frames, past what it does in
// bounded time (dhowden_id3v2_guard.go), is not handed to it, and ends as a
// file whose tags dhowden could not read. What passes is read through a
// dhowdenReadBuffer, a page at a time (dhowden_read_buffer.go, backlog B117),
// which leaves f where dhowden's reading got to.
func readDhowdenTags(f io.ReadSeeker, absPath string, t *Track, ec *ExtractContext) error {
	if ok, refusal := dhowdenPicturesWithinBudget(f); !ok {
		scanLogger.Warn("embedded picture declares more than the file could hold; skipping tag read",
			"path", trackLogPath(absPath, t), "picture", refusal.What,
			"declaredBytes", refusal.Declared, "budgetBytes", refusal.Budget)
		if ec != nil && ec.ArtworkCacheDir != "" {
			extractLocalArtwork(absPath, t, nil, ec)
		}
		return nil
	}
	if ok, refusal := dhowdenID3v2WithinBudget(f); !ok {
		warnID3v2Refused(absPath, t, refusal)
		if ec != nil && ec.ArtworkCacheDir != "" {
			extractLocalArtwork(absPath, t, nil, ec)
		}
		return nil
	}
	buffered, release := newDhowdenReadBuffer(f)
	m, err := tag.ReadFrom(buffered)
	release()
	if errors.Is(err, tag.ErrNoTagsFound) {
		// No embedded tags. A marker on the filename stem still counts;
		// fillFromPath stored that stem before this read.
		applyStemExplicitMark(t)
		// A folder.jpg next to the file is still possible. Run
		// extractLocalArtwork with m=nil so the embedded branch is
		// skipped and only the folder-level fallback fires.
		if ec != nil && ec.ArtworkCacheDir != "" {
			extractLocalArtwork(absPath, t, nil, ec)
		}
		return nil
	}
	if err != nil {
		// Corrupt/partial tag — skip but don't fail the whole scan.
		// Folder fallback is still worth attempting.
		if ec != nil && ec.ArtworkCacheDir != "" {
			extractLocalArtwork(absPath, t, nil, ec)
		}
		return nil
	}
	if m.Format() == tag.MP4 {
		// dhowden keeps the data-atom locale on every freeform (`----`)
		// value — see stripMP4FreeformLocales. Before ANY reader of m.Raw():
		// populate's MusicBrainz ids / ReplayGain / original year, the
		// multi-value pickup, and the lyrics walk all read these values.
		stripMP4FreeformLocales(m.Raw())
	}
	populateFromTagMetadata(m, t)
	// ID3v2 / MP4 multi-value pickup. Reads m.Raw() for embedded
	// NULL-separators (ID3v2.4) or []string slices (MP4 multiple-
	// data-atom), joins with "; " and overrides Artist /
	// AlbumArtist on hit. Runs AFTER populateFromTagMetadata so the
	// override sees dhowden's last-wins value as the baseline.
	applyMultiValueArtistsFromRaw(m, t)
	applyEmbeddedLyricsFromTag(m, t)
	if ec != nil && ec.ArtworkCacheDir != "" {
		extractLocalArtwork(absPath, t, m, ec)
	}
	return nil
}

// populateFromTagMetadata copies known fields out of a dhowden/tag Metadata
// into our Track, leaving empty what the file didn't have.
//
// **Codec invariant** (DO NOT VIOLATE): this function MUST NOT set
// `t.Codec` from `m.FileType()` or any other source. Format-specific
// identification runs upstream — mp4codec.go's stsd FourCC walk
// discriminates ALAC vs AAC for M4A, the extension routing pins
// MP3 / OGG / FLAC / DSF / DFF / WAV / AIFF — and is authoritative.
// Overwriting from `m.FileType()` here would erase the ALAC-vs-AAC
// discrimination the `canSetBitsPerSample` gate at every `t.BitsPerSample`
// write site depends on, re-introducing the iOS PR #371 "M4A 32-bit"
// chip regression by a different path.
//
// **Whitespace hygiene** (Gemini A6 / iOS bug review #6e): every string
// tag is `strings.TrimSpace`'d before persisting. iOS already
// re-trims + collapses whitespace via `MetadataNormalizer.normalize`
// at album-id-build time, so this is defensive cleanup — but the
// trim happens once at the bridge and benefits any future consumer
// of the manifest that doesn't normalize.
//
// **Compilation safety net** (Gemini A6 / iOS bug review #6b): when
// the file carries a `COMPILATION` / `TCMP` / `cpil` flag set to "1"
// AND has no explicit `AlbumArtist`, force `AlbumArtist = "Various
// Artists"`. Pre-fix the iOS bridge upsert fell back to per-track
// `Artist` for albumArtist on missing-tag, which produced one Album
// row per artist on multi-artist compilations. The synth still happens
// here, so album identity is settled before the row reaches the wire.
//
// **The flag itself is on the wire too** (`Track.Compilation`, since
// ExtractorVersion 17): the synth only covers a flagged file with NO
// album artist, and a flagged file whose album artist is a DJ or a
// label ("Ministry of Sound") looked like an ordinary album to iOS.
// Same read, same "1" test, so the two can never disagree about which
// files are compilations.
func populateFromTagMetadata(m tag.Metadata, t *Track) {
	if v := strings.TrimSpace(m.Title()); v != "" {
		t.Title = v
	}
	if v := strings.TrimSpace(m.Artist()); v != "" {
		t.Artist = v
	}
	if v := strings.TrimSpace(m.AlbumArtist()); v != "" {
		t.AlbumArtist = v
	}
	if v := strings.TrimSpace(m.Album()); v != "" {
		t.Album = v
	}
	if v := genreFromTag(m); v != "" {
		t.Genre = v
	}
	// **Pointer-zero correctness pass** (PR-B): `dhowden/tag` returns
	// 0 for BOTH "tag absent" and "tag value is 0" — at the parsed-
	// value layer they're indistinguishable. To preserve the
	// `*int` "absent" semantic (nil vs Some(0)), we probe the raw
	// tag map BEFORE calling m.Year() / m.Track() / m.Disc() and
	// only assign the pointer when at least one alias for the
	// underlying tag is actually present in the raw map.
	//
	// stringOf already returns (string, bool) with case-folded +
	// space-to-underscore normalisation via normaliseRawTagKey, so
	// the presence signal is the second return value. Aliases are
	// passed in lowercase to match the normalised lookup form.
	// A returned "0" still counts as present (the user-intent case
	// the original docblock was protecting); only absence drops
	// to nil so the iOS client can distinguish "no tag" from
	// "explicit year=0" and surface "Unknown" cleanly.
	//
	// When raw is nil (defensive — most format parsers return a
	// non-nil map even when empty), fall back to the legacy
	// always-Some-pointer shape so partial-tag scenarios stay
	// observable from the wire.
	if raw := m.Raw(); raw != nil {
		// CodeRabbit Major on PR #226: `stringOf` returns `ok=false`
		// when the key IS present but its value is empty once trimmed,
		// or of a type it does not decode (an ID3v2 frame dhowden keeps
		// as `[]byte`, say). Using stringOf-based presence here would
		// drop `Year` / `TrackNumber` / `DiscNumber` for a tag that is
		// present. `hasAnyRawKey` is key-only — value shape is
		// irrelevant. (This named MP4's `trkn` as the case, surfacing
		// as `*tag.Position`, until backlog B743: the dhowden pinned
		// here has no such type and keeps `trkn` as an int, the atom's
		// low byte.)
		if hasAnyRawKey(raw, yearTagAliases...) || id3v22HasFrame(m.Format(), raw, "TYE") {
			y := m.Year()
			// dhowden's `Year()` reads an ID3v2 value that is a whole
			// number or a full date ("2023-06-09") and returns 0 for any
			// other: a year and a month, a timestamp, a padded year.
			// Recover the 4-digit year from the raw tags the same way
			// `OriginalYear` already does (`parseYearPrefix`), so such a
			// release tag doesn't surface as year 0.
			//
			// Its Vorbis reader (FLAC, Ogg Vorbis, Opus, Ogg FLAC) answers
			// 1 instead (backlog B222): it parses DATE with a layout chosen
			// by the value's length (4, 7 or 10 bytes) and returns the zero
			// time's year for any other length or a value time.Parse
			// refuses, so an ISO timestamp ("2017-01-27T12:00:00Z"),
			// "1974?" or a DATE holding no year read as year 1, a positive
			// year the year pass never fills. No reader makes a 1 the tag
			// does not say but this one, and year 1 is no recording's, so
			// for it a 1 is re-read too: a literal "0001" still reads 1,
			// and a value holding no year reads 0 (present, no year).
			// A clean `m.Year()` (plain "2022") is left untouched.
			if y == 0 || (y == 1 && m.Format() == tag.VORBIS) {
				y = rawDateYear(raw)
			}
			// An ID3v2.2 tag's TYE is not among rawDateYear's tags, and is
			// read in a tag of that format alone (backlog B1798): a Vorbis
			// DATE holding no year keeps its 0 beside a comment named TYE.
			if y == 0 {
				y, _ = id3v22Year(m.Format(), raw, "TYE")
			}
			t.Year = &y
		}
		// A track or disc number is the one the tag writes, read by
		// numberAsWritten (backlog B743): dhowden's Vorbis reader is
		// strconv.Atoi of the whole value, so "3/12", "3 of 12" and
		// " 3 " were 0, and its ID3v2 reader made 0 of " 3 " and
		// "3 of 12". The gates ask for an ID3v2.2 tag's TRK and TPA and
		// an ID3v1.1 tag's track byte too, which dhowden reads and the
		// gates left absent, each in a tag of its own format alone: as
		// aliases of every format, TRK and TPA made a Vorbis comment of
		// that name a present 0, a number nothing reads.
		if hasAnyRawKey(raw, "trck", "tracknumber", "trkn") ||
			id3v22HasFrame(m.Format(), raw, trackNumberKeys.id3v22) || id3v1HasTrack(m.Format(), raw) {
			tn, _ := m.Track()
			tn = numberAsWritten(m.Format(), raw, tn, trackNumberKeys)
			t.TrackNumber = &tn
		}
		if hasAnyRawKey(raw, "tpos", "discnumber", "disk") || id3v22HasFrame(m.Format(), raw, discNumberKeys.id3v22) {
			d, _ := m.Disc()
			d = numberAsWritten(m.Format(), raw, d, discNumberKeys)
			t.DiscNumber = &d
		}
	} else {
		y := m.Year()
		t.Year = &y
		tn, _ := m.Track()
		t.TrackNumber = &tn
		d, _ := m.Disc()
		t.DiscNumber = &d
	}
	// MusicBrainz IDs — many tagged libraries carry these. The case- and
	// space-agnostic lookup below matches a Vorbis comment's name
	// (`MUSICBRAINZ_ALBUMID`) and an MP4 freeform atom's (`MusicBrainz
	// Album Id`, Picard's form) by the raw map's keys, and an ID3v2 TXXX
	// frame's description and the MusicBrainz UFID through namedValueOf
	// (backlog B116: dhowden files those under TXXX, TXXX_0, … and UFID,
	// which no key matches, so until ExtractorVersion 19 no ID3v2 tag gave
	// up these ids or its ReplayGain).
	if raw := m.Raw(); raw != nil {
		named := id3v2NamedValues(raw)
		// Compilation flag + safety net (CLAUDE.md / Gemini A6 / iOS
		// bug review #6b). TCMP (ID3v2), CPIL (iTunes / MP4),
		// COMPILATION (Vorbis / FLAC) all carry the same semantic, and
		// only "1" means yes. The flag always reaches the wire; the
		// synth only fires when albumArtist is empty — it preserves the
		// user's explicit albumArtist when one is tagged.
		if comp, ok := stringOf(raw, "tcmp", "cpil", "compilation"); ok && comp == "1" {
			t.Compilation = true
			if t.AlbumArtist == "" {
				t.AlbumArtist = "Various Artists"
			}
		}
		// Explicit content: ITUNESADVISORY and EXPLICIT, plus a marker on
		// the title. Vorbis comments answer through the raw map here
		// (dhowden keeps the last duplicate; the FLAC comment walk
		// replaces that with the first value). An ID3v2 TXXX of either
		// description answers through the named values (neither has a
		// frame of its own). Each field is looked up on its own, so the
		// first value of one cannot hide the other. Title is the tag
		// when one was read, otherwise the filename stem fillFromPath
		// already stored. An MP4 file's freeform atoms are not read
		// here: dhowden keeps a
		// `----` only for a few means, and extractMP4 walks every mean
		// itself. A present `rtng` of 1 or 4 is OR-ed in there too, and
		// never clears a signal already set.
		var advisory, explicitField string
		if m.Format() != tag.MP4 {
			advisory, _ = namedValueOf(raw, named, "itunesadvisory")
			explicitField, _ = namedValueOf(raw, named, "explicit")
		}
		t.Explicit = ExplicitVerdict(ExplicitSignals{
			ItunesAdvisory: advisory,
			Explicit:       explicitField,
			Title:          explicitTrackTitle(m.Title(), t.Title),
		})
		// Pass BOTH underscore-joined ("musicbrainz_trackid") AND
		// space-derived ("musicbrainz_track_id") variants — they
		// normalise differently and both are valid spellings (a Vorbis
		// comment's, an MP4 freeform atom's, and either as a TXXX
		// description). See stringOf docstring. The recording id: the
		// MusicBrainz UFID answers "musicbrainz_trackid" ahead of a TXXX of
		// that name (musicBrainzUFIDName), and Picard's TXXX "MusicBrainz
		// Release Track Id", the release's track, answers neither.
		if v, ok := namedValueOf(raw, named, "musicbrainz_trackid", "musicbrainz_track_id"); ok {
			t.MusicBrainzTrackID = v
		}
		if v, ok := namedValueOf(raw, named, "musicbrainz_albumid", "musicbrainz_album_id"); ok {
			t.MusicBrainzAlbumID = v
		}
		// ReplayGain.
		if v, ok := namedValueOf(raw, named, "replaygain_track_gain"); ok {
			if g := parseReplayGain(v); g != nil {
				t.ReplayGainTrackDB = g
			}
		}
		if v, ok := namedValueOf(raw, named, "replaygain_album_gain"); ok {
			if g := parseReplayGain(v); g != nil {
				t.ReplayGainAlbumDB = g
			}
		}
		// Classical-metadata fields (PR-D). Each is presence-gated
		// via stringOf's (string, bool) return — present-but-empty
		// raw values are dropped at the populate site below by the
		// non-empty check, but the bool gate also lets explicit
		// zero values surface for OriginalYear / BPM (the iOS-side
		// absent-vs-zero discipline established in PR-B).
		if v, ok := stringOf(raw, "tcom", "composer", "©wrt"); ok && v != "" {
			t.Composer = v
		}
		if v, ok := stringOf(raw, "tpe3", "conductor", "©con"); ok && v != "" {
			t.Conductor = v
		}
		// The work (backlog B127): an ID3v2 tag's TXXX:WORK, else its
		// content group (TIT1, TT1 in version 2.2), which MusicBrainz
		// Picard fills with the grouping by default; a Vorbis comment's
		// WORK. The movement stays the title (TIT2), so the two coexist.
		if v, ok := workOf(m.Format(), raw, named); ok && v != "" {
			t.Work = v
		}
		// OriginalYear: parsed via strconv to mirror dhowden's
		// year parse. Accepts both 4-digit "YYYY" and ISO-8601
		// "YYYY-MM-DD" prefixes (TDOR is ISO-8601 in ID3v2.4). An
		// ID3v2.2 tag names it TOR, read in a tag of that format
		// alone (backlog B1798).
		if v, ok := stringOf(raw, "tory", "tdor", "originalyear", "originaldate"); ok && v != "" {
			if y, err := parseYearPrefix(v); err == nil {
				t.OriginalYear = &y
			}
		} else if y, ok := id3v22Year(m.Format(), raw, "TOR"); ok {
			t.OriginalYear = &y
		}
		// BPM: TBPM is an integer-valued text frame in ID3v2; the
		// MP4 `tmpo` atom is a uint16. Both surface via stringOf
		// as the parsed-int's string form.
		if v, ok := stringOf(raw, "tbpm", "bpm", "tmpo"); ok && v != "" {
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				t.BPM = &n
			}
		}
	} else {
		applyStemExplicitMark(t)
	}
	decodeID3v1Text(m, t)
}

// decodeID3v1Text reads an ID3v1 title, artist and album as ISO-8859-1.
// dhowden returns those fields as the raw bytes (ReadID3v1Tags), and the
// ID3v1 specification defines them as ISO-8859-1. A string that is already
// UTF-8 is left as it is. The genre comes from the ASCII genre table.
func decodeID3v1Text(m tag.Metadata, t *Track) {
	if m == nil || m.Format() != tag.ID3v1 {
		return
	}
	t.Title = latin1String(t.Title)
	t.Artist = latin1String(t.Artist)
	t.Album = latin1String(t.Album)
}

// applyMultiValueArtistsFromRaw mirrors applyFLACMultiValueArtists
// for MP4 (M4A / M4B / M4P) iTunes-style multi-value tagging. Reads
// dhowden/tag's `m.Raw()` map for entries surfaced as `[]string`
// (multiple `data` sub-atoms inside one ilst tag atom — `©ART` /
// `aART`) and overrides Artist / AlbumArtist with `"; "`-joined
// strings.
//
// Also includes a defensive NULL-separated-string code path that
// fires when ANY consumer (dhowden, a future tag library) surfaces
// a tag value with embedded `\x00` separators in m.Raw(). Today's
// dhowden ID3v2 text-frame reader strips NULLs internally (see
// readTFrame in dhowden/id3v2frames.go: `strings.Join(strings.Split
// (txt, string([]byte{0})), "")`), so this branch is forward-
// compatible against a future dhowden release that preserves NULLs
// rather than load-bearing for v2.4 today.
//
// Limitations (documented honestly):
//   - ID3v2.3 multi-FRAME (two separate TPE1 frames): NOT covered.
//     dhowden's map collapses repeated frame IDs to last-wins, and
//     there's no public dhowden API to recover prior frame
//     instances. A custom ID3v2 frame walker could close this;
//     deferred until field reports require it.
//   - ID3v2.4 NULL-separated within one TPE1 frame: NOT effectively
//     covered today (dhowden strips NULLs). The same custom walker
//     would close this. The NULL-detection path stays as forward-
//     compat insurance — it costs nothing when no NULLs are seen.
//
// In practice, this PR primarily benefits MP4-tagged libraries
// (where dhowden DOES surface multi-data atoms as []string).
// FLAC / OGG already have the FLAC-specific multi-value pass via
// applyFLACMultiValueArtists. MP3 / DSF multi-value remains
// last-wins until a custom ID3v2 walker lands.
//
// Best-effort: a single-value tag (no NULLs, single-string raw)
// no-ops — dhowden's last-wins value already populated the field
// via populateFromTagMetadata. Detected multi-value with only one
// non-empty entry after trim also no-ops (the override would be
// a no-op rewrite of the same single value).
func applyMultiValueArtistsFromRaw(m tag.Metadata, t *Track) {
	if m == nil {
		return
	}
	raw := m.Raw()
	if raw == nil {
		return
	}
	// ID3v2: tpe1 (artist), tpe2 (album artist).
	// MP4 ilst: ©art (artist), aart (album artist).
	// Vorbis (FLAC/OGG): artist, albumartist, album_artist —
	// included for the case where applyFLACMultiValueArtists
	// missed (it's only invoked on the FLAC branch; OGG paths
	// can still benefit from the generic NULL-separated detection).
	if values := extractMultiValueTagFromRaw(raw, "tpe1", "©art", "artist"); len(values) > 1 {
		t.Artist = strings.Join(values, "; ")
	}
	if values := extractMultiValueTagFromRaw(raw, "tpe2", "aart", "albumartist", "album_artist"); len(values) > 1 {
		t.AlbumArtist = strings.Join(values, "; ")
	}
}

// extractMultiValueTagFromRaw iterates m.Raw() looking for entries
// whose normalised key matches any of the supplied aliases. On
// match, the entry's value is converted to a `[]string` from
// either:
//   - a `string` with embedded `\x00` NULL-separators (split into
//     pieces — ID3v2.4 convention), OR
//   - a `[]string` (each element treated as one value — MP4
//     multiple-data-atom convention).
//
// **Scans all matching aliases and returns the longest list**
// rather than returning on first match (CodeRabbit Minor on
// PR #227). Map iteration order is non-deterministic in Go, so an
// early-return on the first match would make override behaviour
// order-dependent: if `raw` happened to surface a single-value
// alias before a truly-multi-value one, the multi-value alias
// would be silently masked. The "longest wins" tie-break is the
// least-surprising shape — it always picks the genuinely multi-
// valued entry when one is present, regardless of map order.
//
// Returns nil when no match OR every match collapses to one
// non-empty entry; caller checks `len(values) > 1` before
// overriding so a single-value tag doesn't get pointlessly
// rewritten.
//
// Aliases passed in lowercase to match normaliseRawTagKey output.
func extractMultiValueTagFromRaw(raw map[string]any, keys ...string) []string {
	var best []string
	for rawKey, v := range raw {
		if !rawKeyMatches(normaliseRawTagKey(rawKey), keys) {
			continue
		}
		var candidate []string
		switch s := v.(type) {
		case string:
			if strings.Contains(s, "\x00") {
				candidate = trimNonEmpty(strings.Split(s, "\x00"))
			}
		case []string:
			candidate = trimNonEmpty(s)
		}
		if multiValueCandidateWins(candidate, best) {
			best = candidate
		}
	}
	return best
}

// rawKeyMatches reports whether a normalised raw-tag key equals any of the
// wanted aliases. Extracted so extractMultiValueTagFromRaw stays within the
// cognitive-complexity budget (the inline match loop plus the tie-break
// pushed it over).
func rawKeyMatches(norm string, keys []string) bool {
	for _, k := range keys {
		if norm == k {
			return true
		}
	}
	return false
}

// multiValueCandidateWins reports whether `candidate` should replace `best`
// as the chosen multi-value result: a longer slice wins, and on a length
// tie the lexicographically-smaller slice wins so the choice is
// deterministic regardless of Go's randomised map iteration order
// (honouring the "regardless of map order" contract documented on
// extractMultiValueTagFromRaw). Inputs are already trimmed to non-empty
// entries by the caller; equal-length equal-content (or both empty) keeps
// `best`.
func multiValueCandidateWins(candidate, best []string) bool {
	if len(candidate) != len(best) {
		return len(candidate) > len(best)
	}
	for i := range candidate {
		if candidate[i] != best[i] {
			return candidate[i] < best[i]
		}
	}
	return false
}

// trimNonEmpty trims whitespace from each entry and drops empties.
// Used by extractMultiValueTagFromRaw to filter trailing-empty
// segments (a trailing NULL or a `data` atom with empty payload).
func trimNonEmpty(in []string) []string {
	var out []string
	for _, s := range in {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// maxStackedID3v2Tags bounds skipID3v2's walk over a STACK of tags. A real
// stack is two or three (a tagger prepending a new tag without removing the
// old); the bound stops a crafted file from keeping the walk reading. The
// iOS app's twin, FLACStreamInfo.maxStackedID3Tags, is the same 8.
const maxStackedID3v2Tags = 8

// skipID3v2 advances r past the ID3v2 tags a tagger prepended, leaving the
// cursor at the real payload start (the fLaC magic for our FLAC callers, the
// first frame for MP3). Some taggers prepend an ID3v2 tag to FLAC — out of
// spec but common enough that dhowden/tag tolerates it; our STREAMINFO +
// Vorbis passes read the magic at the current offset and would otherwise
// bail, silently dropping hi-res format fields and multi-value artists.
//
// Consecutive tags are skipped in turn, up to maxStackedID3v2Tags: Core
// Audio plays a FLAC behind a stack (measured 2026-09-25), and skipping only
// the first left the cursor on the second, so the magic check failed and an
// MP3's frame search began inside a tag. The iOS app's
// FLACStreamInfo.magicOffset(reading:) walks the same way — the same cap,
// the same v2.4-only footer — and additionally refuses a size byte that
// isn't synchsafe (Core Audio refuses such a file), where this masks it,
// as it always has.
//
// No-op (rewinds to the original offset) when no ID3v2 tag is present or
// the stream is too short to hold a header; otherwise the cursor is left
// where the last tag skipped ends.
func skipID3v2(r io.ReadSeeker) error {
	pos, err := r.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	for range maxStackedID3v2Tags {
		var h [10]byte
		if _, err := io.ReadFull(r, h[:]); err != nil || string(h[0:3]) != "ID3" {
			// No (further) tag, or too short to hold a header. Rewind to
			// where the last tag ended and let the caller's fLaC-magic read
			// produce the real verdict; only a failed rewind is worth
			// surfacing.
			if _, serr := r.Seek(pos, io.SeekStart); serr != nil {
				return serr
			}
			return nil
		}
		// 28-bit synchsafe size (7 bits/byte), excludes the 10-byte header.
		pos += 10 + int64(unsyncsafe(h[6:10]))
		// The footer flag (bit 4) is only defined in ID3v2.4 — in v2.2/v2.3
		// that bit is unused, so a non-conforming tagger setting it must not
		// make us over-skip into the payload. Gate on the major version.
		if h[3] >= 4 && h[5]&0x10 != 0 {
			pos += 10 // optional ID3v2.4 footer
		}
		if _, err := r.Seek(pos, io.SeekStart); err != nil {
			return err
		}
	}
	return nil
}

// applyFLACMultiValueArtists scans every FLAC Vorbis comment block for
// repeated ARTIST, ALBUMARTIST, ALBUM, GENRE, COMPOSER, CONDUCTOR and
// WORK entries (which dhowden/tag's last-wins map collapses to a single
// value) and overrides those fields with a "; "-joined string when the
// walk collected at least one non-empty value. The separator, the
// per-block cap of 64 and the append across later blocks match
// VorbisCommentParser.MultiValueFields, so the phone's genre split and
// album identity see the same string. ARTIST and ALBUMARTIST stay
// uncapped. TITLE is not joined: the first non-empty TITLE feeds only
// the explicit-content verdict.
//
// Cost: parses the block header for every metadata block (cheap —
// 4 bytes each) and the BODY of every Vorbis Comment block.
// Every other block is SEEKED past using the length its header
// declares, so a PICTURE block's 5–25 MiB never crosses the wire
// here.
//
// This used to say the payload was "skipped via the block's Skip()
// method ... without materialising the large payload into any buffer
// of ours" — accurate about ALLOCATION and silent about I/O, which is
// the distinction that matters on a NAS mount and the one #165 had
// already drawn for the STREAMINFO walk ("CONSUMES the bytes from the
// underlying reader, not just the bufio buffer"). Skip() always
// drains, because `*io.LimitedReader` is never an io.Seeker.
//
// Best-effort: malformed / corrupt FLAC streams silently no-op
// rather than failing the scan. A single non-empty value is written,
// which is the string dhowden kept when it kept that value; a trailing
// empty that left dhowden's map empty is overridden by the non-empty
// one. A parse error after an earlier block still applies what that
// block collected. Non-FLAC formats are NOT covered by this helper —
// ID3v2 TPE1 multi-value (MP3 / DSF / M4A) is a deferred follow-up,
// and so is a plain Ogg Vorbis or Opus comment packet.
func applyFLACMultiValueArtists(r io.ReadSeeker, t *Track) {
	// Skip a leading ID3v2 tag if some tagger prepended one (out of
	// spec but common); otherwise the fLaC magic check below fails and
	// the multi-value artists silently collapse to dhowden's last-wins
	// single value.
	if err := skipID3v2(r); err != nil {
		return
	}
	// FLAC magic.
	var magic [4]byte
	if _, err := io.ReadFull(r, magic[:]); err != nil {
		return
	}
	if string(magic[:]) != "fLaC" {
		return
	}
	// Accumulators span every comment block. The five capped fields
	// reset their counts at each block; artists do not, and neither do
	// the first-non-empty title and advisory flags.
	var artists, albumArtists []string
	var albums, genres, composers, conductors, works []string
	var advisory, explicitField, tagTitle string
	var sawAdvisory, sawExplicit, sawTitle bool
	var sawComment bool
	for {
		block, err := meta.New(r)
		if err != nil {
			break
		}
		if block.Type == meta.TypeVorbisComment {
			// NOT block.Parse(): mewkiz's parseVorbisComment allocates
			// directly from two unvalidated little-endian uint32s read out
			// of the file — `readString`'s `make([]byte, n)` for the vendor
			// string and `make([][2]string, x)` for the tag count — BOTH
			// before the io.ReadFull that would fail. `block.lr` is an
			// io.LimitReader, which bounds READS, not allocations, and the
			// 24-bit block length does not constrain the inner u32s. A
			// 12-byte crafted file therefore requests ~137 GiB (the tag
			// slice is `[2]string` = 32 B/elem). That is below Go's
			// maxAlloc, so `makeslice` does NOT panic — the runtime throws
			// "out of memory", which does not unwind defers, so the
			// scanner's per-iteration recover() cannot catch it. The
			// process dies, the startup scan re-runs on the next boot and
			// re-encounters the file before it is ever indexed: a
			// crash-loop with no log line naming the culprit.
			//
			// Upstream never does this to itself — flac.go uses
			// block.Skip() at all three of its own call sites; Parse() is
			// documented as "additional granularity" with validation left
			// to the caller. So this is ours to bound.
			//
			// **The two hazards named above were fixed upstream in
			// mewkiz/flac v1.0.14** (readString now refuses a length past
			// its *io.LimitedReader, and parseVorbisComment caps the tag
			// count at 50000). The DECISION still stands, for a reason
			// the upstream caps do not cover: our bound is BLOCK-RELATIVE
			// and theirs is absolute.
			//
			// parseVorbisCommentBounded refuses a count above `lr.N/4` —
			// four bytes being the smallest a tag can occupy — so a
			// 100-byte block can never claim 50000 tags, and the initial
			// allocation is capped at 64 entries regardless of what the
			// count declares. Upstream still does `make([][2]string, x)`
			// for x up to 50000 (~1.6 MB) whether or not the block could
			// hold them. Our parser also leaves the reader positioned at
			// the next block header, which this walk depends on and
			// TestParseVorbisCommentBoundedLeavesReaderAtNextBlock pins.
			//
			// (An earlier draft of this paragraph justified the decision
			// with parsePicture's 128 MiB cap. That cap is real and
			// irrelevant here: this branch reaches parseVorbisComment,
			// never parsePicture. CodeRabbit on #981.)
			tags, perr := parseVorbisCommentBounded(r, block.Length)
			if perr != nil {
				break
			}
			sawComment = true
			var nAlbum, nGenre, nComposer, nConductor, nWork int
			for _, tg := range tags {
				switch strings.ToLower(tg[0]) {
				case "title":
					// The first non-empty TITLE. dhowden's map keeps the last.
					// It is the explicit verdict's title, not t.Title: the
					// app joins TITLE and the bridge does not.
					if !sawTitle && strings.TrimSpace(tg[1]) != "" {
						tagTitle = tg[1]
						sawTitle = true
					}
				case "artist":
					if v := strings.TrimSpace(tg[1]); v != "" {
						artists = append(artists, v)
					}
				case "album":
					albums = appendVorbisField(albums, &nAlbum, tg[1])
				case "genre":
					genres = appendVorbisField(genres, &nGenre, tg[1])
				case "composer":
					composers = appendVorbisField(composers, &nComposer, tg[1])
				case "conductor":
					conductors = appendVorbisField(conductors, &nConductor, tg[1])
				case "work":
					works = appendVorbisField(works, &nWork, tg[1])
				case "syncedlyrics", "synced lyrics", "lrc":
					if c, ok := lyrics.TextCandidate(tg[1], "", true, 0); ok {
						t.lyricsCandidates = append(t.lyricsCandidates, c)
					}
				case "lyrics", "x-lyrics", "unsyncedlyrics", "unsynced lyrics":
					if c, ok := lyrics.TextCandidate(tg[1], "", false, 0); ok {
						t.lyricsCandidates = append(t.lyricsCandidates, c)
					}
				case "albumartist", "album artist":
					// Both spellings exist in the wild — Picard /
					// dBpoweramp use `ALBUMARTIST`, older taggers +
					// some manual edits use `ALBUM ARTIST` (with
					// space). dhowden/tag normalises both internally
					// when querying via `AlbumArtist()` but on raw
					// iteration we have to accept either spelling
					// or multi-value `ALBUM ARTIST` Vorbis files
					// would silently fall through this branch.
					// Gemini HIGH on PR #208.
					if v := strings.TrimSpace(tg[1]); v != "" {
						albumArtists = append(albumArtists, v)
					}
				}
				// The first non-empty value of each field. dhowden's map
				// keeps the last, so ITUNESADVISORY=0 then =1 is not explicit.
				switch explicitFieldName(tg[0]) {
				case "advisory":
					if !sawAdvisory && strings.TrimSpace(tg[1]) != "" {
						advisory = tg[1]
						sawAdvisory = true
					}
				case "explicit":
					if !sawExplicit && strings.TrimSpace(tg[1]) != "" {
						explicitField = tg[1]
						sawExplicit = true
					}
				}
			}
			// parseVorbisCommentBounded already consumed this body and
			// left the reader on the next header. A block flagged last
			// ends the metadata; reading on would parse an audio frame
			// as a header.
			if block.IsLast {
				break
			}
			continue
		}
		// Non-Vorbis block (STREAMINFO, PICTURE, PADDING, etc.) — SEEK
		// past the body, do not drain it.
		//
		// `block.Skip()` checks whether the body reader is an io.Seeker;
		// `meta.New` wraps it in a plain io.LimitReader and
		// `*io.LimitedReader` never is, so Skip ALWAYS falls to
		// `io.Copy(io.Discard, …)` — which reads every byte off the
		// underlying file. That is fine for a buffer and not fine for a
		// NAS mount: a 5–25 MiB embedded cover crosses the wire here,
		// having already crossed it once for dhowden two rewinds
		// earlier.
		//
		// This exact defect was diagnosed and fixed once already, for
		// the STREAMINFO walk. extractFLACFormatFromReader's docblock:
		// "flac.New(r) ... walks every remaining metadata block via
		// block.Skip() — which CONSUMES the bytes from the underlying
		// reader, NOT JUST THE BUFIO BUFFER ... so the only thing the
		// single-open path had actually saved was the second os.Open
		// syscall." PR #208's multi-value walk then reintroduced it,
		// justified as avoiding "any buffer of ours" — which is true
		// about allocation and silent about I/O, the distinction #165
		// had already drawn.
		//
		// ONE relative seek. `meta.New` consumed exactly the 4-byte
		// header through a non-buffering reader (verified against
		// mewkiz/flac v1.0.14), so the offset here IS the body start and
		// advancing by block.Length lands on the next header.
		//
		// A walk that READS part of a body first would need to note the
		// start and seek back to it absolutely (the picture guard reads by
		// offset instead, dhowden_picture_guard.go); this walk reads
		// nothing, so the query would be a syscall bought for nothing — and
		// this runs per block on the NAS mounts the whole single-open path
		// exists for (Gemini on #981). Fail-open on a seek error, like every
		// other bail here.
		if _, serr := r.Seek(block.Length, io.SeekCurrent); serr != nil {
			break
		}
		if block.IsLast {
			break
		}
	}
	// Applied once, after every block. Override whenever the walk found
	// at least one non-empty value. A trailing empty (`ARTIST=Name`
	// then `ARTIST=`) leaves dhowden's last-wins map empty, and
	// populateFromTagMetadata skips that assignment, so the path-derived
	// fallback would otherwise stay. Filtering empties per segment makes
	// a single non-empty value the ground truth. Gemini medium on PR #208.
	// An empty slice leaves dhowden's value. A walk that parsed no
	// comment leaves the explicit verdict populate recorded.
	if len(artists) > 0 {
		t.Artist = strings.Join(artists, "; ")
	}
	if len(albumArtists) > 0 {
		t.AlbumArtist = strings.Join(albumArtists, "; ")
	}
	if len(albums) > 0 {
		t.Album = strings.Join(albums, "; ")
	}
	if len(genres) > 0 {
		t.Genre = strings.Join(genres, "; ")
	}
	if len(composers) > 0 {
		t.Composer = strings.Join(composers, "; ")
	}
	if len(conductors) > 0 {
		t.Conductor = strings.Join(conductors, "; ")
	}
	if len(works) > 0 {
		t.Work = strings.Join(works, "; ")
	}
	if sawComment {
		t.Explicit = ExplicitVerdict(ExplicitSignals{
			ItunesAdvisory: advisory,
			Explicit:       explicitField,
			Title:          explicitTrackTitle(tagTitle, t.Title),
		})
	}
}

// maxVorbisValuesPerField is VorbisCommentParser.maxValuesPerField: a cap
// per comment block, not per file. appendVorbisField skips an empty value
// before the value counts toward it.
const maxVorbisValuesPerField = 64

// appendVorbisField keeps a trimmed value while this block still has a
// free slot. The cap is checked before trimming: a value past it is
// skipped whether or not it is empty. Whitespace-only is empty and does
// not consume a slot. The caller resets kept at each comment block, so a
// later block appends another 64.
func appendVorbisField(dst []string, kept *int, value string) []string {
	if *kept >= maxVorbisValuesPerField {
		return dst
	}
	v := strings.TrimSpace(value)
	if v == "" {
		return dst
	}
	*kept++
	return append(dst, v)
}

// errVorbisCommentOverrun reports a VORBIS_COMMENT body whose declared
// internal lengths do not fit the metadata block that contains them —
// i.e. a corrupt or hostile file. Callers treat it as "no multi-value
// artists here" and fall through to the dhowden-populated values.
var errVorbisCommentOverrun = errors.New("vorbis comment: declared length exceeds block")

// maxVorbisCommentTags bounds the tag slice independently of the block
// length. Each tag costs at least 4 bytes of block (its own length
// prefix), so the block length already caps the count at ~4M for a
// maximal 16 MiB block — still 128 MiB of [2]string headers. Real files
// carry tens of tags; 64k is far past any legitimate tagger and keeps the
// worst case at ~2 MB of slice headers.
const maxVorbisCommentTags = 64 << 10

// parseVorbisCommentBounded reads a VORBIS_COMMENT block body from r and
// returns its `KEY=value` pairs, validating EVERY declared length against
// the bytes actually remaining in the block before allocating anything.
//
// This is the bounded replacement for mewkiz's Block.Parse (see the call
// site for why that one is unsafe). Two properties matter:
//
//   - Nothing is allocated on an unvalidated length. Each string length is
//     checked against the LimitedReader's remaining N first, so the peak
//     allocation is one tag, not the whole block — and never more than the
//     block's own 24-bit-bounded size.
//   - r is left positioned at the next block header on EVERY return path,
//     including the error paths, by draining the remainder. The caller's
//     loop depends on that; a short read would desync it into parsing
//     audio frames as metadata.
//
// Reading the body straight from r (rather than the block's unexported
// limited reader) is correct because the metadata block header is exactly
// 32 bits — a whole number of bytes — so mewkiz's bit reader holds no
// buffered partial byte when parseHeader returns.
func parseVorbisCommentBounded(r io.Reader, blockLen int64) ([][2]string, error) {
	lr := &io.LimitedReader{R: r, N: blockLen}
	// Always leave r at the next block header, even on a malformed body.
	defer func() { _, _ = io.Copy(io.Discard, lr) }()

	if blockLen < 0 {
		return nil, errVorbisCommentOverrun
	}

	// 32 bits: vendor length, then the vendor string (which we discard —
	// only the tags matter here).
	vendorLen, err := readUint32LE(lr)
	if err != nil {
		return nil, err
	}
	if int64(vendorLen) > lr.N {
		return nil, errVorbisCommentOverrun
	}
	if _, err := io.CopyN(io.Discard, lr, int64(vendorLen)); err != nil {
		return nil, err
	}

	// 32 bits: tag count.
	count, err := readUint32LE(lr)
	if err != nil {
		return nil, err
	}
	// Each tag needs at least its own 4-byte length prefix, so a count
	// claiming more than remaining/4 is structurally impossible. This is
	// the check that turns the 137 GiB request into an early error.
	if int64(count) > lr.N/4 {
		return nil, errVorbisCommentOverrun
	}
	if count > maxVorbisCommentTags {
		return nil, errVorbisCommentOverrun
	}

	// Capacity hint only — the real bound is the per-iteration validation
	// below, so a lying count can't pre-allocate a large slice.
	hint := int(count)
	if hint > 64 {
		hint = 64
	}
	tags := make([][2]string, 0, hint)
	for i := uint32(0); i < count; i++ {
		vecLen, err := readUint32LE(lr)
		if err != nil {
			return nil, err
		}
		if int64(vecLen) > lr.N {
			return nil, errVorbisCommentOverrun
		}
		buf := make([]byte, vecLen)
		if _, err := io.ReadFull(lr, buf); err != nil {
			return nil, err
		}
		// Vorbis comments are `KEY=value`; a vector without '=' is
		// malformed per spec — skip it rather than failing the block, so
		// one bad entry doesn't cost the file its other tags.
		k, v, ok := strings.Cut(string(buf), "=")
		if !ok {
			continue
		}
		tags = append(tags, [2]string{k, v})
	}
	return tags, nil
}

// readUint32LE reads a little-endian uint32. Vorbis comment length
// prefixes are little-endian regardless of the enclosing FLAC container's
// big-endian block header.
func readUint32LE(r io.Reader) (uint32, error) {
	var b [4]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint32(b[:]), nil
}

// stringOf looks up keys in a raw tag map. Caller-provided keys
// MUST already be in normalised form: lowercased AND with spaces
// replaced by underscores (the `normaliseRawTagKey` shape). The
// function normalises each map key and compares it with the caller's
// alias. Call sites pass the normalised literals, which are not
// normalised again.
//
// To match BOTH Vorbis-style ("MUSICBRAINZ_ALBUMID") and Picard's
// spaced ("MusicBrainz Album Id") shapes, callers MUST pass BOTH
// normalised variants where they differ — e.g. "musicbrainz_album_id"
// (from the space-separated form) AND "musicbrainz_albumid" (from
// the underscore-separated form). The normaliser bridges minor case
// + space-vs-underscore variants WITHIN one spelling but NOT across
// fundamentally different word-boundary shapes.
//
// When several raw keys normalise to one requested alias, the first
// non-empty value in ascending raw-key order wins (stringOfAlias,
// backlog B182). Map keys are unique, so that order has no ties. A
// value that trims to nothing is skipped and a later key can answer.
// A file with one matching key is unchanged.
//
// Pre-fix the lookup did exact case-sensitive map subscripts, so
// MBID extraction silently failed for Picard's spaced names. What
// that fixed is an MP4 file's: dhowden keys an MP4 freeform atom by
// its name ("MusicBrainz Album Id"). It never fixed an ID3v2 tag's,
// though this docblock and the call site said so until 2026-09-29:
// dhowden keys an ID3v2 TXXX frame "TXXX", "TXXX_0", …, holding the
// description inside a *tag.Comm, which no key matches. Those are
// read through namedValueOf (id3v2_named_values.go, backlog B116).
// Per Gemini A6 / iOS bug review #6d.
//
// Trimmed return: every matched value is `strings.TrimSpace`'d
// before being returned, defending against trailing-space tagging
// hygiene issues at the consuming layer (Vorbis comments and MP4
// freeform values rarely carry leading/trailing whitespace, but
// hand-edited tags occasionally do).
func stringOf(raw map[string]any, keys ...string) (string, bool) {
	if len(keys) == 0 {
		return "", false
	}
	// Aliases stay in the caller's order: DATE before YEAR, TDRC before
	// TYER (Gemini HIGH on PR #447). Within one alias, stringOfAlias
	// chooses. The first raw key a range visits is not that choice: Go
	// starts each range at a random slot.
	for _, k := range keys {
		if out, ok := stringOfAlias(raw, k); ok {
			return out, true
		}
	}
	return "", false
}

// stringOfAlias returns the first non-empty coerced value among raw keys
// that normalise to alias, in ascending raw-key order. Two spellings of
// one alias then read the same way on every extraction.
func stringOfAlias(raw map[string]any, alias string) (string, bool) {
	var matches []string
	for mapKey := range raw {
		if normaliseRawTagKey(mapKey) == alias {
			matches = append(matches, mapKey)
		}
	}
	sort.Strings(matches)
	for _, mapKey := range matches {
		if out, ok := coerceRawTagValue(raw[mapKey]); ok {
			return out, true
		}
	}
	return "", false
}

// coerceRawTagValue returns a non-empty trimmed string for the value
// shapes dhowden/tag surfaces, and reports false when the value is empty
// or of another type.
func coerceRawTagValue(v any) (string, bool) {
	switch s := v.(type) {
	case string:
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			return trimmed, true
		}
	case []string:
		// Scan the whole slice. Vorbis comments can carry the same key
		// more than once, and a leading blank used to hide a later value
		// (CodeRabbit Minor round-1 on PR #166).
		for _, item := range s {
			if trimmed := strings.TrimSpace(item); trimmed != "" {
				return trimmed, true
			}
		}
	case int:
		// dhowden/tag surfaces an MP4 cpil atom as int via getInt, so the
		// compilation check can compare it with "1" (CodeRabbit Critical
		// round-1 on PR #166).
		return strconv.Itoa(s), true
	case int64:
		return strconv.FormatInt(s, 10), true
	case uint8:
		// atomTypes class 21 is uint8. Some versions return that instead
		// of promoting to int. Both mean the same thing on the wire.
		return strconv.FormatUint(uint64(s), 10), true
	case bool:
		// "1" and "0" match the string comparisons at the call sites.
		if s {
			return "1", true
		}
		return "0", true
	}
	return "", false
}

// mp4CopyrightAtomPrefix is the single 0xA9 lead byte dhowden uses for MP4
// ilst © atoms (`\xa9day` / `\xa9ART` / `\xa9wrt`). It is invalid UTF-8 on its
// own — see normaliseRawTagKey for why it must be canonicalized to UTF-8 ©
// before strings.ToLower.
const mp4CopyrightAtomPrefix = "\xa9"

// normaliseRawTagKey lowercases and replaces spaces with underscores
// so the search keys passed to stringOf can match both Vorbis-style
// (`MUSICBRAINZ_ALBUMID`) and Picard's spaced (`MusicBrainz Album Id`)
// shapes uniformly. It normalises a raw map key (a Vorbis comment's or
// an MP4 freeform atom's name) and an ID3v2 TXXX frame's description
// (id3v2NamedValues) alike. The replacement is space → underscore only —
// other punctuation (slash, colon, etc.) stays intact since dhowden's
// raw map keys preserve them on the surfaces we care about.
//
// MP4 © atoms need a canonicalization pass FIRST. dhowden stores them
// with a single 0xA9 lead byte (`\xa9day`, `\xa9ART`, `\xa9wrt`, …),
// which is invalid UTF-8; the strings.ToLower below would rewrite that
// byte to utf8.RuneError (0xEF 0xBF 0xBD), so the source-literal
// aliases (`"©day"` etc., which are UTF-8 0xC2 0xA9) could never match
// — silently dropping year / composer / multi-value artist for M4A.
// Canonicalize a leading 0xA9 to UTF-8 © BEFORE ToLower so the
// normalized key becomes `"©day"`/`"©art"`/`"©wrt"` and matches those
// aliases. Prefix-anchored (MP4 © atoms are always byte 0) so a 0xA9
// continuation byte inside a multibyte key is left untouched, and
// behavior-preserving for every ASCII key (ID3/Vorbis frame IDs + MP4
// non-© atoms `trkn`/`disk`/`aART`/… don't start with 0xA9).
func normaliseRawTagKey(k string) string {
	if strings.HasPrefix(k, mp4CopyrightAtomPrefix) {
		k = "©" + k[1:]
	}
	return strings.ReplaceAll(strings.ToLower(k), " ", "_")
}

// hasAnyRawKey reports whether `raw` contains a tag entry whose
// normalised key (lowercased + space→underscore) matches any of the
// supplied aliases. Value-shape agnostic — unlike `stringOf` which
// peeks at the value and returns `ok=false` for unsupported types,
// this helper only checks for key presence.
//
// **Why a key-only helper exists alongside `stringOf`** (CodeRabbit
// Major on PR #226): the `populateFromTagMetadata` presence gates for
// `Year` / `TrackNumber` / `DiscNumber` need to know whether the
// underlying ID3v2 / Vorbis / MP4 tag was actually present, not
// whether stringOf can decode its value. stringOf answers absent for a
// value that is empty once trimmed (a present `TRACKNUMBER=` is a
// present 0) and for a shape it does not decode (`[]byte` for a binary
// frame), so a stringOf-based gate would drop a number the file
// carries. This said MP4's `trkn` atom surfaces as `*tag.Position`
// until backlog B743: the dhowden pinned here has no such type and
// keeps `trkn` as an int, the atom's low byte, which stringOf decodes.
//
// Aliases are passed in their normalised lowercase form to match
// what `normaliseRawTagKey` produces.
func hasAnyRawKey(raw map[string]any, keys ...string) bool {
	if raw == nil {
		return false
	}
	for mapKey := range raw {
		norm := normaliseRawTagKey(mapKey)
		for _, k := range keys {
			if norm == k {
				return true
			}
		}
	}
	return false
}

// parseReplayGain parses a Vorbis/ID3 ReplayGain string like "-7.32 dB".
//
// Lowercase + suffix strip is case-insensitive (handles "dB", "db",
// "Db", "DB"). Two TrimSpace calls are load-bearing: the leading one
// strips any trailing space AFTER the suffix (e.g. "-7.32 dB ") so
// TrimSuffix("db") can match; the trailing one removes the inner
// space the suffix removal exposed (e.g. "-7.32 db" → "-7.32 ").
func parseReplayGain(s string) *float64 {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimSpace(strings.TrimSuffix(s, "db"))
	if s == "" {
		return nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return nil
	}
	// strconv.ParseFloat accepts "nan"/"inf" — real ReplayGain
	// scanners emit those for digital-silence tracks. A non-finite
	// gain would survive marshalForStorage (tag-derived values are
	// never scrubbed) and fail json.Marshal at batch-write time,
	// poisoning the whole 500-track scan batch on EVERY rescan.
	// Mirror of the parseAIFFExtended guard.
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return &v
}

// yearTagAliases are the raw tags a release year is read from, in the order
// rawDateYear asks them: ID3v2.4's recording and release times, ID3v2.3's
// year, Vorbis's DATE and YEAR, MP4's ©day. A track carries a year (Some, if
// only 0) exactly when one of them, or an ID3v2.2 tag's TYE, is present. TYE is
// asked for apart, in a tag of that format alone (id3v22HasFrame): in this list
// a Vorbis comment or an MP4 freeform of that name would be a year.
var yearTagAliases = []string{"tdrc", "tdrl", "tyer", "date", "year", "©day", "©yyy"}

// rawDateYear is the year the first of the year tags that holds one says, the
// tags asked in yearTagAliases' order and each read by parseYearPrefix, or 0
// when none holds one. Each tag in turn, not only the first present: a Vorbis
// DATE of "22.03.2019" beside a YEAR of "2019" reads 2019, as the app's
// reader (VorbisCommentParser) does, where the first tag alone read 0.
func rawDateYear(raw map[string]any) int {
	for _, alias := range yearTagAliases {
		if v, ok := stringOf(raw, alias); ok {
			if y, err := parseYearPrefix(v); err == nil {
				return y
			}
		}
	}
	return 0
}

// parseYearPrefix extracts a 4-digit year from the leading characters
// of `s`. Accepts both bare year strings ("1985") and ISO-8601 dates
// ("1985-06-22", "1985-06", "1985"). Returns an error if the first
// four characters aren't a parseable integer in the realistic
// year range [1, 9999].
//
// Used by populateFromTagMetadata for `OriginalYear` parsing: ID3v2.2
// `TOR` and ID3v2.3 `TORY` are a 4-digit year, ID3v2.4 `TDOR` is an
// ISO-8601 timestamp, Vorbis `ORIGINALDATE` is operator-discretion
// (often ISO-8601). The prefix parse handles all four uniformly.
//
// **5+ digit prefix rejection** (CodeRabbit Minor post-merge on
// PR #228 → #231): a malformed value like `"10000-01-01"` used to
// silently truncate to `1000`, corrupting OriginalYear. Now refuse
// the parse when the 5th character (if present) is also a digit —
// real ISO-8601 years are bounded at 4 digits in this format, and
// real bare-year strings end at 4 digits too. A 5th-position
// non-digit (separator, end-of-string) confirms the prefix is the
// year.
func parseYearPrefix(s string) (int, error) {
	s = strings.TrimSpace(s)
	if len(s) < 4 {
		return 0, fmt.Errorf("year prefix too short: %q", s)
	}
	if len(s) > 4 && s[4] >= '0' && s[4] <= '9' {
		return 0, fmt.Errorf("year prefix too long (5+ digit): %q", s)
	}
	y, err := strconv.Atoi(s[:4])
	if err != nil {
		return 0, err
	}
	if y < 1 || y > 9999 {
		return 0, fmt.Errorf("year out of range: %d", y)
	}
	return y, nil
}

// tagNumberKeys name the raw value dhowden's Track or Disc accessor reads, by
// the tag's format, in the case that format's raw map keeps it: a Vorbis
// comment's name lowercased (dhowden lowercases every name it stores), an
// ID3v2.2 frame's three letters, an ID3v2.3 or 2.4 frame's four. A normalised
// lookup (stringOf) would answer another key than the accessor read: a Vorbis
// comment named TRCK, say.
type tagNumberKeys struct{ vorbis, id3v22, id3v2 string }

var (
	trackNumberKeys = tagNumberKeys{vorbis: "tracknumber", id3v22: "TRK", id3v2: "TRCK"}
	discNumberKeys  = tagNumberKeys{vorbis: "discnumber", id3v22: "TPA", id3v2: "TPOS"}
)

// numberAsWritten is the track or disc number a tag of format f writes, given
// read, the answer of dhowden's accessor (backlog B743).
//
// A Vorbis comment's (FLAC, Ogg Vorbis, Opus, Ogg FLAC) is leadingTagNumber of
// its value. The accessor is strconv.Atoi of the whole value with the error
// dropped, which leadingTagNumber keeps for a value that is a whole number and
// replaces for every other.
//
// An ID3v2 frame's is the accessor's answer unless that is 0, which is read
// again by leadingTagNumber. dhowden reads the side before a "/", trimmed, when
// the frame holds one "/", and the whole value as it stands otherwise, so
// "3/12" and "3 / 12" read 3 there and " 3 ", "3 of 12" and "3/12/2" read 0.
// An answer that is not 0 stands: the rule reads each alike but an overflow
// dhowden saturates, which stands as dhowden gave it.
//
// Any other format's is the accessor's: MP4's trkn and disk atoms and ID3v1's
// track byte are binary, which no form reaches.
func numberAsWritten(f tag.Format, raw map[string]any, read int, keys tagNumberKeys) int {
	var key string
	switch f {
	case tag.VORBIS:
		if s, ok := raw[keys.vorbis].(string); ok {
			return leadingTagNumber(s)
		}
		return read
	case tag.ID3v2_2:
		key = keys.id3v22
	case tag.ID3v2_3, tag.ID3v2_4:
		key = keys.id3v2
	default:
		return read
	}
	if s, ok := raw[key].(string); ok && read == 0 {
		return leadingTagNumber(s)
	}
	return read
}

// leadingTagNumber reads a track or disc number as taggers write it: the
// leading number of the value, trimmed, with an optional sign, followed by
// nothing; by "/", with whitespace before it or none, and whatever follows it
// ("3/12", "3 / 12", "3/"); or by whitespace, "of" in any case and whatever
// follows that ("3 of 12", "3 OF 12"). Any other tail reads 0: a vinyl side
// ("A1"), "1.2", "2-1", a date. A value that is a whole number as it stands
// keeps strconv.Atoi's answer, which is dhowden's, saturated where it
// overflows an int; a leading number that overflows in any other form reads
// 0, as a value that holds no number does. A 0 is a present value naming no
// number, which the extractor stores as Some(0), as before (backlog B743).
func leadingTagNumber(s string) int {
	if isWholeInteger(s) {
		n, _ := strconv.Atoi(s) // saturated on overflow, as dhowden's is
		return n
	}
	s = strings.TrimSpace(s)
	end := 0
	if end < len(s) && (s[end] == '+' || s[end] == '-') {
		end++
	}
	digits := end
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	if end == digits || !acceptedNumberTail(s[end:]) {
		return 0
	}
	n, err := strconv.Atoi(s[:end])
	if err != nil {
		return 0
	}
	return n
}

// isWholeInteger reports whether s is an optional sign and one or more ASCII
// digits, the values strconv.Atoi reads whole.
func isWholeInteger(s string) bool {
	if s != "" && (s[0] == '+' || s[0] == '-') {
		s = s[1:]
	}
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// acceptedNumberTail reports whether tail, what follows a track or disc
// number, is one leadingTagNumber reads the number before: nothing; "/",
// whitespace before it or none, and what follows it; or whitespace, "of" in
// any case, and what follows that. "of" needs the whitespace ("3of12" reads 0),
// and a 2-byte prefix that folds to "of" can only be those two ASCII letters.
func acceptedNumberTail(tail string) bool {
	rest := strings.TrimLeftFunc(tail, unicode.IsSpace)
	if rest == "" || rest[0] == '/' {
		return true
	}
	return len(rest) < len(tail) && len(rest) >= 2 && strings.EqualFold(rest[:2], "of")
}

// id3v22HasFrame reports whether an ID3v2.2 tag holds the frame named frame,
// which dhowden keys by those three letters: its track and disc numbers (TRK,
// TPA), its release and original years (TYE, TOR; backlog B1798). A tag of any
// other format answers no: a Vorbis comment or an MP4 freeform of that name is
// nothing dhowden's accessors read, and counted present it was stored as a 0
// (backlog B743, round 2).
func id3v22HasFrame(f tag.Format, raw map[string]any, frame string) bool {
	_, ok := raw[frame]
	return f == tag.ID3v2_2 && ok
}

// id3v22Year is the year an ID3v2.2 tag's frame (TYE or TOR) holds, read by
// parseYearPrefix, or 0 and false when the frame is missing or holds none, or
// the tag is of any other format (id3v22HasFrame).
func id3v22Year(f tag.Format, raw map[string]any, frame string) (int, bool) {
	if !id3v22HasFrame(f, raw, frame) {
		return 0, false
	}
	s, _ := raw[frame].(string)
	y, err := parseYearPrefix(s)
	return y, err == nil
}

// id3v1HasTrack reports whether an ID3v1 tag holds a track number: ID3v1.1's
// last comment byte, which dhowden reads into the raw map's "track" (an int)
// when the byte before it is a NUL. 0 is no track: ID3v1.0's comment runs on
// there, and dhowden writes 0 for a tag that names none (backlog B743).
func id3v1HasTrack(f tag.Format, raw map[string]any) bool {
	n, ok := raw["track"].(int)
	return f == tag.ID3v1 && ok && n > 0
}

// extractFLACFormat reads STREAMINFO from a FLAC file and fills sample
// rate, bit depth, and duration. Path-based shim — opens the file and
// hands it to extractFLACFormatFromReader. Used by anything outside
// ExtractWithContext (e.g. tests calling Extract directly).
func extractFLACFormat(absPath string, t *Track) error {
	f, err := openAudioFile(absPath, nil)
	if err != nil {
		return err
	}
	defer f.Close()
	return extractFLACFormatFromReader(f, absPath, t)
}

// extractFLACFormatFromReader reads STREAMINFO from an already-open
// FLAC file. Duration is derived from total samples / sample rate,
// which is exact for FLAC. Used by ExtractWithContext's FLAC branch
// in the single-open-then-rewind path so we don't pull the file's
// embedded artwork twice over the network on NAS-mounted libraries.
//
// **STREAMINFO-only parse** (CodeRabbit Major round-1 on PR #165): the
// previous implementation called `flac.New(r)`, which after parsing
// STREAMINFO walks every remaining metadata block via `block.Skip()`
// — which CONSUMES the bytes from the underlying reader, not just
// the bufio buffer. For a track with embedded ~5–10 MiB PICTURE
// blocks, that meant the FLAC scan still pulled the picture bytes
// over the network, and the subsequent `tag.ReadFrom` re-pulled them
// — so the only thing the single-open path had actually saved was
// the second `os.Open` syscall. This parser stops AFTER the first
// metadata block (STREAMINFO is mandatory and must be first per the
// FLAC spec), so the metadata-tail bytes (PICTURE / VORBIS_COMMENT /
// etc.) are pulled exactly once, by the downstream `tag.ReadFrom`.
//
// Caller MUST `Seek(0, io.SeekStart)` after this returns before
// handing the reader to `tag.ReadFrom` — we read the FLAC magic +
// STREAMINFO header + body sequentially, so the read pointer is
// inside the metadata region when this returns.
//
// Per Gemini A8 / iOS bug review #7 + CodeRabbit Major round-1 on PR #165.
func extractFLACFormatFromReader(r io.ReadSeeker, absPath string, t *Track) error {
	// Skip a leading ID3v2 tag if present (some taggers prepend one to
	// FLAC — out of spec but common; dhowden tolerates it downstream).
	// Without this the magic check below fails on those files and the
	// hi-res format fields (sample rate, bit depth, duration) are
	// silently dropped.
	if err := skipID3v2(r); err != nil {
		return fmt.Errorf("flac: %q: skip id3v2: %w", absPath, err)
	}
	// FLAC magic: 4 bytes "fLaC".
	var magic [4]byte
	if _, err := io.ReadFull(r, magic[:]); err != nil {
		return fmt.Errorf("flac: %q: read magic: %w", absPath, err)
	}
	if string(magic[:]) != "fLaC" {
		return fmt.Errorf("flac: %q: bad magic %q", absPath, magic[:])
	}
	// First metadata block header: 1 byte (is_last+type) + 3 bytes
	// (length, big-endian).
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return fmt.Errorf("flac: %q: read block header: %w", absPath, err)
	}
	blockType := hdr[0] & 0x7F
	if blockType != 0 {
		// STREAMINFO is mandatory and MUST be the first metadata
		// block per the FLAC spec — refusing to recover from a
		// non-conforming file rather than silently skipping it.
		return fmt.Errorf("flac: %q: first metadata block is type %d, expected STREAMINFO (0)", absPath, blockType)
	}
	bodySize := uint32(hdr[1])<<16 | uint32(hdr[2])<<8 | uint32(hdr[3])
	if bodySize != 34 {
		return fmt.Errorf("flac: %q: STREAMINFO body size %d, expected 34", absPath, bodySize)
	}
	// STREAMINFO body — 34 bytes. Layout (big-endian, bit-packed):
	//   16 bits: min block size
	//   16 bits: max block size
	//   24 bits: min frame size
	//   24 bits: max frame size
	//   20 bits: sample rate (Hz)
	//    3 bits: channels - 1
	//    5 bits: bits per sample - 1
	//   36 bits: total samples
	//  128 bits: MD5 checksum (ignored)
	var body [34]byte
	if _, err := io.ReadFull(r, body[:]); err != nil {
		return fmt.Errorf("flac: %q: read STREAMINFO body: %w", absPath, err)
	}
	// Skip min/max block + min/max frame sizes (bytes 0..9).
	// Sample rate occupies bytes 10..12 (top 20 bits).
	sampleRate := uint32(body[10])<<12 | uint32(body[11])<<4 | uint32(body[12])>>4
	// Channels: byte 12 bits 4..6 (lower 4 of byte 12 + … we just
	// want bits-per-sample). Bit layout of bytes 12..13 (16 bits):
	//   bits 0..3 (top of byte 12): low 4 bits of sample rate
	//   bits 4..6 (mid of byte 12): channels - 1
	//   bits 7..11: bits per sample - 1   ← spans byte 12 bit 7 and byte 13 bits 0..3
	//   bits 12..15: top 4 bits of total samples
	// Extract bits-per-sample (5 bits, packed across byte 12 bit 7
	// and byte 13 top 4 bits):
	bitsPerSample := int(((uint32(body[12])&0x01)<<4)|(uint32(body[13])>>4)) + 1
	// Total samples (36 bits, packed across byte 13 low 4 bits +
	// bytes 14..17):
	totalSamples := (uint64(body[13])&0x0F)<<32 |
		uint64(body[14])<<24 |
		uint64(body[15])<<16 |
		uint64(body[16])<<8 |
		uint64(body[17])

	// Audio MD5 — bytes 18..33. An ALL-ZERO checksum is the FLAC spec's
	// "encoder did not compute it" sentinel and MUST read as unknown
	// (""): without this guard every checksum-less encode would collide
	// with every other one — a library-wide false "bit-identical" claim
	// in the one duplicate tier that asserts certainty. Mirrors the
	// hasMD5 check in internal/analyze/flacmd5.go.
	md5Zero := true
	for _, b := range body[18:34] {
		if b != 0 {
			md5Zero = false
			break
		}
	}
	if !md5Zero {
		t.audioMD5 = hex.EncodeToString(body[18:34])
	}

	// v1.2 additive: stamp the canonical codec for the iOS-side
	// `Track.codec` column. FLAC files are unambiguously FLAC at
	// this point. Codec MUST be stamped BEFORE BitsPerSample so the
	// `canSetBitsPerSample` gate sees the authoritative value (FLAC is
	// lossless → gate allows the bits write).
	t.Codec = "FLAC"

	sr := float64(sampleRate)
	bps := bitsPerSample
	t.SampleRate = &sr
	if canSetBitsPerSample(t.Codec) {
		t.BitsPerSample = &bps
	}
	// FLAC is always PCM by spec — set the explicit false so the
	// iOS decoder can trust `isDSD: false` to mean "definitely PCM"
	// rather than "format unknown". Mirrors the explicit `true` set
	// in `extractDSF` below.
	isDSD := false
	t.IsDSD = &isDSD
	// And always integer PCM: FLAC has no floating-point samples (backlog
	// B513). An Ogg FLAC stream reads its STREAMINFO here too.
	t.SampleFormat = SampleFormatInteger
	// Through plausibleDuration like every other derived duration (v12).
	// STREAMINFO's totalSamples is a 36-bit field read straight out of an
	// untrusted header, and the rate beside it is declared by the same
	// header: 2^36-1 samples is 99 days at 8 kHz and 2,177 YEARS at the
	// 1 Hz the format's 20-bit rate field permits. Nothing downstream
	// questions a Duration once it is in tags_json. No legitimate file's
	// value moves — the gate rejects only non-finite, non-positive, and
	// past a week.
	if sampleRate > 0 && totalSamples > 0 {
		if d := float64(totalSamples) / float64(sampleRate); plausibleDuration(d) {
			t.Duration = &d
		}
	}
	return nil
}

// extractDSF reads a DSD Stream File: "DSD " chunk → "fmt " chunk (sample
// rate, bit depth, sample count) → optional ID3v2 metadata at the pointer
// in the DSD chunk header. The iOS scanner's DSF parser does roughly the
// same walk; we mirror it so manifest data matches what the app would
// extract locally.
func extractDSF(absPath string, t *Track) error {
	return extractDSFWithContext(absPath, t, nil)
}

// extractDSFWithContext is the variant called from ExtractWithContext.
// Identical format-parse logic; after tag extraction it runs the
// local-artwork hook so embedded APIC art inside DSF's ID3v2 chunk gets
// cached the same way as MP3 / FLAC / M4A. Folder-level cover.jpg
// fallback fires whether or not the DSF carried embedded tags.
func extractDSFWithContext(absPath string, t *Track, ec *ExtractContext) error {
	f, err := openAudioFile(absPath, ec)
	if err != nil {
		return err
	}
	defer f.Close()
	return extractDSFFromReader(f, absPath, t, ec)
}

// extractDSFFromReader is extractDSFWithContext's walk over an open stream:
// the DSD and fmt chunks from where the stream is, then the ID3v2 tag at the
// metadata pointer. The stream is its own argument so a test can see the reads
// that reach it.
func extractDSFFromReader(f io.ReadSeeker, absPath string, t *Track, ec *ExtractContext) error {
	header := make([]byte, 28)
	if _, err := io.ReadFull(f, header); err != nil {
		return fmt.Errorf("dsf: short header: %w", err)
	}
	if string(header[0:4]) != "DSD " {
		return fmt.Errorf("dsf: bad magic %q", header[0:4])
	}
	metadataPointer := le64(header[20:28])

	fmtChunk := make([]byte, 52)
	if _, err := io.ReadFull(f, fmtChunk); err != nil {
		return fmt.Errorf("dsf: short fmt chunk: %w", err)
	}
	if string(fmtChunk[0:4]) != "fmt " {
		return fmt.Errorf("dsf: bad fmt magic %q", fmtChunk[0:4])
	}
	sampleRate := le32(fmtChunk[28:32])
	bitsPerSample := le32(fmtChunk[32:36]) // 1 for DSD
	// DSF v1.5 fmt chunk layout: sampleCount is bytes [36:44] and
	// blockSizePerChannel is [44:48]. Reading [40:48] straddles both
	// and yields garbage on every real-encoder (Korg/Sony/dCS) DSF.
	sampleCount := le64(fmtChunk[36:44])
	// Preserve unknown channels on invalid fmt evidence; never assume stereo.
	channelType, channelCount := le32(fmtChunk[20:24]), le32(fmtChunk[24:28])
	counts := map[uint32]uint32{1: 1, 2: 2, 3: 3, 4: 4, 5: 4, 6: 5, 7: 6}
	t.Channels = nil
	if le64(fmtChunk[4:12]) == 52 && le32(fmtChunk[12:16]) == 1 && le32(fmtChunk[16:20]) == 0 && counts[channelType] == channelCount && channelCount > 0 && (bitsPerSample == 1 || bitsPerSample == 8) && le32(fmtChunk[44:48]) == 4096 {
		channels := int(channelCount)
		t.Channels = &channels
	}

	// v1.2 additive: canonical codec for iOS-side `Track.codec`.
	// Codec MUST be stamped BEFORE BitsPerSample so the
	// `canSetBitsPerSample` gate sees the authoritative value (DSF is
	// lossless → gate allows the bits write).
	t.Codec = "DSF"

	sr := float64(sampleRate)
	bps := int(bitsPerSample)
	t.SampleRate = &sr
	if canSetBitsPerSample(t.Codec) {
		t.BitsPerSample = &bps
	}
	// IsDSD policy (PR-A2):
	//   - `.dsf` is structurally a DSD container — default `IsDSD`
	//     to true rather than the pre-PR strict `bitsPerSample == 1`
	//     gate. The strict gate left well-formed files alone but
	//     mis-classified any anomalous-fmt-chunk DSF (e.g. a Korg
	//     encoder bug declaring bitsPerSample=8) as non-DSD even
	//     though the audio data structurally IS DSD.
	//   - BUT: a fmt chunk reporting a PCM-like sample rate
	//     (44100, 48000, etc.) is almost certainly a mislabeled
	//     PCM-in-DSF container; in that case force IsDSD=false to
	//     avoid the iOS decoder attempting a DoP lock that will
	//     fail. `isValidDSDSampleRate` accepts any multiple of
	//     64×44.1kHz or 64×48kHz (DSD64/128/256/512/1024).
	//   - Anomalous-bits-but-valid-DSD-rate case logs a warn so
	//     operators can correlate against offending files without
	//     blocking playback.
	isDSD := true
	if !isValidDSDSampleRate(sampleRate) {
		isDSD = false
		scanLogger.Warn("dsf: fmt chunk reports non-DSD sampleRate; classifying as non-DSD",
			"path", absPath, "sampleRate", sampleRate, "bitsPerSample", bitsPerSample)
	} else if bitsPerSample != 1 {
		scanLogger.Warn("dsf: fmt chunk reports non-1 bitsPerSample on valid DSD rate; keeping IsDSD=true",
			"path", absPath, "bitsPerSample", bitsPerSample, "sampleRate", sampleRate)
	}
	t.IsDSD = &isDSD
	// Gated like the rest (v12). `sampleCount` is a full uint64 from the
	// fmt chunk, so a forged header stamps millennia; the conversion to
	// float64 cannot trap, and plausibleDuration is what refuses the
	// result.
	if sampleRate > 0 && sampleCount > 0 {
		if d := float64(sampleCount) / float64(sampleRate); plausibleDuration(d) {
			t.Duration = &d
		}
	}

	// Tags optional: the folder-level fallback is still worth attempting
	// without them, since the directory-level cache does not depend on
	// tag-read success.
	dsfMeta := readDSFTags(f, metadataPointer, absPath, t)
	// No ID3 tag (pointer 0, or a tag that could not be read): the path
	// stem's marker still counts. When an ID3 tag was read,
	// populateFromTagMetadata already decided.
	if dsfMeta == nil {
		applyStemExplicitMark(t)
	}
	if ec != nil && ec.ArtworkCacheDir != "" {
		extractLocalArtwork(absPath, t, dsfMeta, ec)
	}
	return nil
}

// readDSFTags reads the ID3v2 tag at a DSF's metadata pointer into t, and
// returns it for the artwork hook: nil when there is none to hand on (a zero
// pointer, a seek that failed, a tag the guard refused or dhowden could not
// read).
func readDSFTags(f io.ReadSeeker, metadataPointer uint64, absPath string, t *Track) tag.Metadata {
	if metadataPointer == 0 {
		return nil
	}
	if _, err := f.Seek(int64(metadataPointer), io.SeekStart); err != nil {
		return nil
	}
	// The ID3v2 guard (dhowden_id3v2_guard.go) walks the tag from here,
	// where ReadID3v2Tags will read it, through a dhowdenReadBuffer (a page
	// at a time: backlog B117).
	if ok, refusal := id3v2TagWithinBudget(f); !ok {
		warnID3v2Refused(absPath, t, refusal)
		return nil
	}
	buffered, release := newDhowdenReadBuffer(f)
	m, err := tag.ReadID3v2Tags(buffered)
	release()
	if err != nil || m == nil {
		return nil
	}
	populateFromTagMetadata(m, t)
	applyEmbeddedLyricsFromTag(m, t)
	return m
}

// extractDFFWithContext walks a DSDIFF (.dff) container for its format
// (Codec / IsDSD / SampleRate / Channels / Duration) and its tags. Unlike DSF
// (a fixed binary header), DFF is chunk-based (FRM8 outer container with PROP
// and DSD children) and uses BIG-endian sizes.
//
// Tags (ExtractorVersion 20, backlog B140): the DIIN chunk's title (DITI) and
// artist (DIAR), in the DSDIFF 1.5 layout TagLib writes and ffmpeg, TagLib and
// MediaInfo read (parseDIINChunks), and an "ID3 " chunk's ID3v2 tag, which is
// where mutagen (so Picard) tags a DSDIFF file, read as an AIFF's ID3 chunk is
// (applyEmbeddedID3). An ID3 chunk nested in PROP is read too, as TagLib reads
// it, where the file holds no root one (a root tag wins whole). The ID3 tag
// answers each field it has a value for and the DIIN the rest, and both
// outrank the path's guess the scanner filled first (containerText.applyUnder,
// once the walk is over). Until v20 the walk read
// the DIIN in a layout no writer produces, only into EMPTY fields, and skipped
// the ID3 chunk, so no DSDIFF file's own tags ever reached a scanned row.
//
// Compression handling (docs/DSTFeasibility.md §5/§6 — the Mirror-PR
// reversal of the PR #186 default-deny, both sides in one release so a
// file types identically regardless of source): `DSD ` (uncompressed)
// stamps as before, and `DST ` (Direct Stream Transfer, the lossless
// SACD compressor) is now TYPED too — SampleRate + IsDSD +
// BitsPerSample stamped TOGETHER (the DIDL `<res>` `!IsDSD` co-gate
// must never observe a half-stamped row — the PR #563 renderer
// silent-decline class), plus the additive `Compression = "DST"` wire
// discriminator (Codec stays "DFF" for both) and an exact Duration
// from the DST chunk's FRTE header. iOS maps `compression == "DST"`
// onto its canonical DST codec marker and refuses playback with an
// honest pre-flight error until its decoder ships. UNKNOWN CMPR
// FOURCCs keep the default-deny (row classifies as unknown audio).
//
// Duration is stamped for BOTH DFF shapes (net-new for all DFF — the
// extractor never computed it before): DST from `FRTE`
// (numFrames / frameRate), uncompressed from the declared `DSD ` chunk
// size (`bytes × 8 / (channels × rate)`, needing the newly-parsed
// `CHNL` count). Channels stamp whenever CHNL is present.
func extractDFFWithContext(absPath string, t *Track, ec *ExtractContext) error {
	t.Codec = "DFF"

	f, err := openAudioFile(absPath, ec)
	if err != nil {
		return err
	}
	defer f.Close()

	// FRM8 outer chunk: 4 bytes magic, 8 bytes BE size, 4 bytes form
	// type. The "DSD " form-type tag is what disambiguates a DSDIFF
	// audio file from any other FRM8-based IFF dialect (e.g. AIFF
	// shares the chunk-walker shape but a different form magic).
	var frm8 [16]byte
	if _, err := io.ReadFull(f, frm8[:]); err != nil {
		return fmt.Errorf("dff: short outer header: %w", err)
	}
	if string(frm8[0:4]) != "FRM8" {
		return fmt.Errorf("dff: bad FRM8 magic %q", frm8[0:4])
	}
	if string(frm8[12:16]) != "DSD " {
		return fmt.Errorf("dff: not a DSDIFF DSD form (got %q)", frm8[12:16])
	}

	// Walk top-level chunks looking for PROP, the sound chunk and DIIN.
	// Each chunk: 4 bytes FOURCC, 8 bytes BE size, payload, then a
	// single pad byte if size is odd (DSDIFF / IFF chunk-pad rule). The
	// DSD audio chunk holds the actual samples — for high-resolution
	// DSD256+ stereo this routinely exceeds 1 GiB. We don't allocate
	// for it (we just Seek past), so no sanity limit is needed at the
	// outer walk; only the PROP / DIIN body allocations have size caps.
	//
	// Chunk ORDER in DSDIFF is FRM8 → FVER → PROP → DSD → DIIN (DIIN
	// typically follows the audio payload per the spec). The walker
	// continues past every recognised chunk until EOF so DIIN is
	// reached regardless of where it lands.
	//
	// Format stamps COMMIT AT THE EOF TERMINATOR, not inside the PROP
	// case — the duration inputs (the `DSD ` chunk's declared size, the
	// `DST ` chunk's FRTE header) arrive AFTER PROP in the walk, and
	// committing everything in one place is what keeps the
	// SampleRate/IsDSD/BitsPerSample trio atomic per the docblock. A
	// malformed file that errors mid-walk therefore stamps nothing
	// beyond Codec — strictly more honest than the old inline commit
	// (don't stamp a file we errored on).
	// Physical file size — the truncation bound for the uncompressed
	// duration: `Seek` happily lands past EOF, so a truncated file
	// declaring a large `DSD ` payload would otherwise get a duration
	// for audio bytes that don't exist (CodeRabbit on the DST PR). A
	// Stat failure leaves the bound at 0 = unknown, and an UNKNOWN bound
	// fails OPEN (the fit check is skipped; typing and duration both
	// land) — parity with the iOS `DFFHeadScan.typeStamp(fileSizeBound:
	// nil)` semantics. In practice Stat on an open handle doesn't fail,
	// and a genuinely empty file EOFs the walk before any DSD chunk.
	var physicalSize uint64
	if fi, statErr := f.Stat(); statErr == nil && fi.Size() > 0 {
		physicalSize = uint64(fi.Size())
	}
	var (
		props        int
		parsedProp   bool
		invalidProps bool
		prop         dffPropInfo
		sound        dffSoundInfo
		diin         containerText
		id3          tag.Metadata
	)
	sound.physicalSize = physicalSize
	logPath := trackLogPath(absPath, t)
	// finish commits everything the walk gathered, once: the format stamps,
	// the ID3 tag nested in PROP where no root one was read (a root tag wins
	// whole, wherever the chunks sit, as TagLib reads the two), the DIIN's
	// text beneath the ID3 tag (whichever chunk came first), and the cover,
	// the ID3 tag's picture ahead of a cover.jpg beside the file.
	finish := func() error {
		if invalidProps {
			prop.malformed = true
		}
		applyDFFStamps(t, absPath, prop, sound)
		if id3 == nil && prop.id3 != nil {
			id3 = applyEmbeddedID3(prop.id3, t, nil, absPath, "dff")
		}
		diin.applyUnder(t, id3)
		// No ID3 chunk: the path stem's marker still counts. applyUnder
		// already recomputed from a DIIN title that replaced it. When an
		// ID3 chunk was read, populateFromTagMetadata already decided.
		if id3 == nil {
			applyStemExplicitMark(t)
		}
		if ec != nil && ec.ArtworkCacheDir != "" {
			extractLocalArtwork(absPath, t, id3, ec)
		}
		return nil
	}
	for {
		var chunkHeader [12]byte
		if _, err := io.ReadFull(f, chunkHeader[:]); err != nil {
			// EOF — normal terminator regardless of whether we found
			// PROP / DIIN. Codec already stamped; the format stamps
			// commit here from everything the walk gathered.
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return finish()
			}
			return fmt.Errorf("dff: chunk header read: %w", err)
		}
		fourcc := string(chunkHeader[0:4])
		size := be64(chunkHeader[4:12])
		switch fourcc {
		case "PROP":
			props++
			if props > 1 {
				invalidProps = true
			}
			// PROP body: 4 bytes form type ("SND "), then nested
			// chunks. 1 MiB cap on the body allocation — real PROP
			// chunks hold a handful of small property chunks (FS,
			// CHNL, CMPR, ABSS, LSCO) totalling well under 1 KiB; a
			// multi-MiB declared PROP is a corruption signal, not a
			// high-res DSD payload.
			if size < 4 {
				invalidProps = true
				// Malformed: PROP payload too short to hold the
				// "SND " form-type. Pre-fix the bare `continue`
				// left the cursor at the start of the payload —
				// next iteration read 12 bytes from INSIDE the
				// PROP body and mis-interpreted them as a chunk
				// header, mis-aligning the rest of the walk.
				// Seek past whatever's declared (+ pad if odd) so
				// the walker stays aligned for later valid chunks.
				// CodeRabbit Critical post-merge on PR #223.
				skip, err := safeSeekSkip(size)
				if err != nil {
					return fmt.Errorf("dff: PROP short payload unsafe to skip: %w", err)
				}
				if err := seekPastChunk(f, skip); err != nil {
					return fmt.Errorf("dff: PROP short seek: %w", err)
				}
				continue
			}
			// The cap admits an ID3 tag nested in PROP (the placement
			// TagLib reads beside a root one, and keeps when it rewrites
			// a tag it found there), cover and all: 1 MiB for the
			// property chunks and the ID3 chunk cap beside it. Until
			// ExtractorVersion 20 it was 1 MiB, and a nested tag holding
			// a cover over it refused the whole file (backlog B140).
			const maxPROPSize = 1<<20 + maxID3ChunkSize
			if size > maxPROPSize {
				return fmt.Errorf("dff: PROP chunk size %d exceeds %d-byte sanity limit", size, maxPROPSize)
			}
			// Allocated only once the file is known to hold it: a PROP
			// that runs past the end is refused as its failed read always
			// refused it, without the body a file cut short cannot back.
			if physicalSize > 0 {
				pos, err := f.Seek(0, io.SeekCurrent)
				if err != nil {
					return fmt.Errorf("dff: PROP position: %w", err)
				}
				if pos < 0 || uint64(pos) > physicalSize || size > physicalSize-uint64(pos) {
					return fmt.Errorf("dff: PROP chunk of %d bytes runs past the end of the file", size)
				}
			}
			body := make([]byte, size)
			if _, err := io.ReadFull(f, body); err != nil {
				return fmt.Errorf("dff: PROP body read: %w", err)
			}
			if len(body) < 4 || string(body[0:4]) != "SND " {
				invalidProps = true
				// Body consumed (size bytes), but the odd-size pad
				// byte still belongs to this chunk's footprint and
				// must be consumed before the next iteration reads
				// the next chunk header. Pre-fix the bare `continue`
				// left the pad byte unread on odd-size payloads,
				// shifting every subsequent chunk header by one
				// byte. CodeRabbit Critical post-merge on PR #223.
				if size%2 == 1 {
					if _, err := f.Seek(1, io.SeekCurrent); err != nil {
						return fmt.Errorf("dff: PROP non-SND pad seek: %w", err)
					}
				}
				continue
			}
			// A duplicate invalidates compression evidence, but must not
			// erase the format facts already parsed from the first PROP.
			if !parsedProp {
				prop = parsePropChunks(body[4:])
				parsedProp = true
			}
			// Pad byte after odd-size payload — the body slice already
			// consumed `size` bytes, but the file cursor needs a pad
			// advance to stay aligned for the next chunk.
			if size%2 == 1 {
				if _, err := f.Seek(1, io.SeekCurrent); err != nil {
					return fmt.Errorf("dff: PROP pad seek: %w", err)
				}
			}
		case "DIIN":
			// DIIN (Edited Master Information) body: nested chunks, the
			// title and artist among them. 1 MiB cap mirrors PROP — real
			// DIIN bodies are well under 1 KiB.
			const maxDIINSize = 1 << 20
			body, done, err := readDFFTagChunk(f, size, maxDIINSize, physicalSize, "DIIN", logPath)
			if err != nil {
				return err
			}
			if done {
				return finish()
			}
			diin.keepFirst(parseDIINChunks(body, logPath))
		case "ID3 ", "id3 ":
			// An ID3v2 tag in a chunk of its own, after the audio: where
			// mutagen, and so Picard, tags a DSDIFF file. Both spellings,
			// as the AIFF and WAV walkers take them. The earliest chunk
			// wins whole (applyEmbeddedID3).
			body, done, err := readDFFTagChunk(f, size, maxID3ChunkSize, physicalSize, "ID3", logPath)
			if err != nil {
				return err
			}
			if done {
				return finish()
			}
			if body != nil {
				id3 = applyEmbeddedID3(body, t, id3, absPath, "dff")
			}
		case "DSD ":
			// Uncompressed audio chunk — capture the declared payload
			// size (the duration input: interleaved byte count) AND
			// the payload's file offset (the fit check needs
			// `offset + size <= physicalSize`, not size alone — a file
			// truncated after the payload START but before its
			// declared END would otherwise stamp a duration for audio
			// that isn't there; CodeRabbit round 2, mirrored on the
			// iOS `DFFHeadScan`). Then seek past exactly like the
			// default arm. The payload is never read.
			sound.dsdSize = size
			sound.haveDSD = true
			if pos, posErr := f.Seek(0, io.SeekCurrent); posErr == nil && pos > 0 {
				sound.dsdPayloadOffset = uint64(pos)
			}
			skip, err := safeSeekSkip(size)
			if err != nil {
				return fmt.Errorf("dff: DSD chunk unsafe to skip: %w", err)
			}
			if _, err := f.Seek(skip, io.SeekCurrent); err != nil {
				return fmt.Errorf("dff: seek past DSD chunk: %w", err)
			}
		case "DST ":
			// DST Sound Data chunk — its FIRST nested chunk is FRTE
			// (DST Frame Information: u32 numFrames + u16 frameRate,
			// 6 bytes) per DSDIFF 1.5, which gives the EXACT duration
			// without decoding anything. Read the 18 bytes (12-byte
			// nested header + 6 payload) only when the declared chunk
			// size can hold them, then seek past the remainder (the
			// compressed audio frames) — the same skip math as the
			// default arm, minus what was consumed.
			skip, err := safeSeekSkip(size)
			if err != nil {
				return fmt.Errorf("dff: DST chunk unsafe to skip: %w", err)
			}
			var consumed int64
			if size >= 18 {
				var frte [18]byte
				if _, err := io.ReadFull(f, frte[:]); err != nil {
					return fmt.Errorf("dff: DST FRTE read: %w", err)
				}
				consumed = 18
				if string(frte[0:4]) == "FRTE" && be64(frte[4:12]) >= 6 {
					sound.dstFrames = be32(frte[12:16])
					sound.dstFrameRate = be16(frte[16:18])
					sound.haveFRTE = true
				}
			}
			if _, err := f.Seek(skip-consumed, io.SeekCurrent); err != nil {
				return fmt.Errorf("dff: seek past DST chunk: %w", err)
			}
		default:
			// Skip the chunk payload + odd-byte pad. Real DSD audio
			// chunks reach single-digit GB for DSD512+ — well below
			// int64 max (~9.2 EiB). But a malformed header declaring
			// `size = 0xFFFFFFFFFFFFFFFF` would convert to int64(-1)
			// and seek BACKWARD by one byte, causing the walker to
			// re-read the same chunk header in an infinite loop.
			// Guard the conversion (CodeRabbit Major on PR #223).
			skip, err := safeSeekSkip(size)
			if err != nil {
				return fmt.Errorf("dff: chunk %q unsafe to skip: %w", fourcc, err)
			}
			// safeSeekSkip already applied the odd-byte pad.
			if _, err := f.Seek(skip, io.SeekCurrent); err != nil {
				return fmt.Errorf("dff: seek past %q: %w", fourcc, err)
			}
			// DSDIFF spec allows DIIN to follow the audio payload, so
			// the walker continues past every unrecognised / non-PROP
			// / non-DIIN chunk (including the DSD audio chunk itself).
			// Natural termination is the EOF branch at the top of the
			// loop.
		}
	}
}

// safeSeekSkip converts a `uint64` chunk size to the even-aligned
// `int64` byte-count `os.File.Seek` requires, applying the IFF/DSDIFF
// odd-byte pad itself and refusing the conversion when the result
// wouldn't fit `int64`. Without this guard, a malformed DSDIFF header
// declaring `size = 0xFFFFFFFFFFFFFFFF` would convert to `int64(-1)`
// and seek BACKWARD by one byte instead of skipping the chunk — the
// next iteration would re-read the same chunk header in an infinite
// loop.
//
// The pad MUST happen here, in `uint64`, BEFORE the `int64` check, and
// the reject MUST use `>=` not `>`: a caller that took `int64(size)`
// first and then did `skip++` would overflow when `size == MaxInt64`
// (odd) — `MaxInt64 + 1` wraps to `MinInt64` and seeks ~9.2 EiB
// backward (the exact bug this rewrite closes). Rejecting `size >=
// MaxInt64` up front means `size + 1` can never overflow `int64` and
// never wraps `uint64` (`MaxUint64 + 1 == 0`, which would otherwise
// pass as a bogus 0-skip). Callers therefore MUST NOT re-pad the
// returned value — it is already even.
//
// Real DSD audio chunks (single-digit GB at DSD512+) sit comfortably
// below `int64` max (~9.2 EiB), so this guard never fires for
// well-formed files. CodeRabbit Major on PR #223.
func safeSeekSkip(size uint64) (int64, error) {
	if size >= math.MaxInt64 {
		return 0, fmt.Errorf("chunk size %d exceeds int64 seek limit", size)
	}
	// size < MaxInt64 here, so size+1 fits int64 and can't wrap uint64.
	if size%2 == 1 {
		size++
	}
	return int64(size), nil
}

// readDFFTagChunk reads the body of a DIIN or ID3 chunk whose 12-byte header
// the walk has just read, declaring size bytes: nil when the chunk is empty or
// larger than limit (skipped, with a line), and done when the file ends inside
// the body. The body is allocated only once the file is known to hold it (the
// payloadFits rule the audio chunk's duration keeps), so a chunk declaring more
// than a file cut short holds costs nothing, and the walk ends where the file
// does with the format it gathered stamped (backlog B140). Until
// ExtractorVersion 20 the DIIN arm allocated the declared body (up to its
// 1 MiB cap), failed to read it, and failed the file, which left it indexed by
// name alone, with no sample rate or DSD flag. An unknown file size
// (physicalSize 0) fails open, as payloadFits does, and a read that meets the
// end of the file ends the walk the same way.
func readDFFTagChunk(f extractSource, size, limit, physicalSize uint64, chunk, logPath string) (body []byte, done bool, err error) {
	if size == 0 {
		return nil, false, nil
	}
	if physicalSize > 0 {
		pos, err := f.Seek(0, io.SeekCurrent)
		if err != nil {
			return nil, false, fmt.Errorf("dff: %s position: %w", chunk, err)
		}
		if pos < 0 || uint64(pos) > physicalSize || size > physicalSize-uint64(pos) {
			scanLogger.Warn("dff: "+chunk+" chunk runs past the end of the file; stopping the chunk walk",
				"path", logPath, "size", size)
			return nil, true, nil
		}
	}
	if size > limit {
		scanLogger.Warn("dff: "+chunk+" chunk size exceeds sanity limit; skipping",
			"path", logPath, "size", size, "limit", limit)
		// safeSeekSkip refuses a size past int64 (a seek backward, and the
		// same chunk header read forever) and applies the odd-byte pad.
		skip, err := safeSeekSkip(size)
		if err != nil {
			return nil, false, fmt.Errorf("dff: oversized %s unsafe to skip: %w", chunk, err)
		}
		if _, err := f.Seek(skip, io.SeekCurrent); err != nil {
			return nil, false, fmt.Errorf("dff: seek past oversized %s: %w", chunk, err)
		}
		return nil, false, nil
	}
	body = make([]byte, size)
	if _, err := io.ReadFull(f, body); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			scanLogger.Warn("dff: "+chunk+" body truncated; stopping the chunk walk", "path", logPath, "err", err)
			return nil, true, nil
		}
		return nil, false, fmt.Errorf("dff: %s body read: %w", chunk, err)
	}
	if size%2 == 1 {
		if _, err := f.Seek(1, io.SeekCurrent); err != nil {
			return nil, false, fmt.Errorf("dff: %s pad seek: %w", chunk, err)
		}
	}
	return body, false, nil
}

// parseDIINChunks walks the body of a DSDIFF DIIN (Edited Master Information)
// chunk and returns its title (DITI) and artist (DIAR). The DSDIFF 1.5
// specification gives the chunk nothing else a track holds: the edited
// master's id (EMID) is an opaque identifier and its markers (MARK) are
// positions in the audio. ffmpeg and TagLib 2 read the same two, MediaInfo the
// title (measured; TagLib's DIIN tag keeps no album: one set on it is dropped
// on save). Each text chunk is a 4-byte big-endian count and that many
// bytes of text (readDIINText); the first DITI and the first DIAR keep their
// fields.
//
// Until ExtractorVersion 20 (backlog B140) this read a 1-byte length in place
// of the count, a layout no writer produces: a real DITI's first byte is the
// top byte of its count, 0 for any text under 16 MiB, so every real title read
// as empty (and ffmpeg reads the 1-byte layout as garbage). It also took a DIAL
// chunk for an album and a DIGN for a genre, chunks no specification defines
// and no writer makes, and it wrote into the Track only an EMPTY field, which
// in a scan, after the path's guess, is never.
//
// Bounds: a nested chunk's size is checked against what the body holds before
// it is sliced, a count against its chunk (readDIINText), and the walk stops at
// the first chunk that does not fit. COMT, a top-level chunk in the
// specification, is skipped here as any other nested chunk is.
func parseDIINChunks(body []byte, logPath string) containerText {
	var c containerText
	for len(body) >= 12 {
		fourcc := string(body[0:4])
		size := be64(body[4:12])
		if size > uint64(len(body)-12) {
			break
		}
		payload := body[12 : 12+size]
		switch fourcc {
		case "DITI":
			c.keepFirst(containerText{title: readDIINText(payload, fourcc, logPath)})
		case "DIAR":
			c.keepFirst(containerText{artist: readDIINText(payload, fourcc, logPath)})
		}
		advance := 12 + size
		if advance%2 == 1 {
			advance++
		}
		if advance > uint64(len(body)) {
			break
		}
		body = body[advance:]
	}
	return c
}

// readDIINText reads a DITI or DIAR chunk's body as the DSDIFF 1.5
// specification lays it out and TagLib writes it: a 4-byte big-endian count,
// then that many bytes of text (diinText decodes them; the pad byte after an
// odd size is outside the body). A body too short for its count, or whose count
// claims more than it holds, is no text: a line, and "" (TagLib reads nothing
// from it either).
func readDIINText(payload []byte, fourcc, logPath string) string {
	if len(payload) < 4 {
		scanLogger.Warn("dff: DIIN text chunk too short for its count",
			"path", logPath, "chunk", fourcc, "size", len(payload))
		return ""
	}
	count := uint64(be32(payload[0:4]))
	if count > uint64(len(payload)-4) {
		scanLogger.Warn("dff: DIIN text chunk's count overruns its size",
			"path", logPath, "chunk", fourcc, "count", count, "available", len(payload)-4)
		return ""
	}
	return diinText(payload[4 : 4+count])
}

// dffCompression classifies the PROP `CMPR` chunk. `Absent` is
// spec-legal (DSDIFF 1.5 allows omission — treat as uncompressed);
// `Unknown` is any FOURCC that is neither "DSD " nor "DST " and keeps
// the default-deny (future/unknown variants stay untyped).
type dffCompression int

const (
	dffCompressionAbsent dffCompression = iota
	dffCompressionUncompressed
	dffCompressionDST
	dffCompressionUnknown
)

// dffPropInfo carries what the PROP walk gathered; the commit policy
// over it (plus the sound-chunk facts) lives in applyDFFStamps —
// gathered here, committed at the walk's EOF terminator, mirroring the
// iOS `DFFHeadScan.Result` / `typeStamp` split so the two sides can't
// drift on the commit rules.
type dffPropInfo struct {
	malformed   bool
	fsRate      uint32
	haveFS      bool
	channels    int
	haveCHNL    bool
	compression dffCompression
	// id3 is the body of the first ID3 chunk nested in PROP ("ID3 " or
	// "id3 "), a slice of the PROP body: the placement TagLib reads beside
	// a root ID3 chunk, used only where the file holds no root one (the
	// walk's finish). Tags only; nothing the iOS DFFHeadScan mirrors.
	id3 []byte
}

// parsePropChunks walks the body of a DSDIFF PROP chunk (after the
// leading "SND " form-type) and pulls FS (sample rate), CHNL (channels),
// CMPR (compression), and an ID3 chunk nested there (its body, for the
// walk's finish to read where the file holds no root one: backlog B140).
// Other property chunks (ABSS, LSCO) aren't needed for the Track row.
//
// FS values are held in locals during the walk and committed to the
// Track only after CMPR has been confirmed as "DSD " (uncompressed).
// Any other CMPR FOURCC — including "DST " (Direct Stream Transfer)
// AND any future / unknown variant — leaves IsDSD/SampleRate nil so
// iOS classifies the row as unknown audio rather than DSD that
// fails to load. Pre-this-fix, the parser stamped the DSD fields as
// soon as it saw FS and only rolled back for "DST " specifically;
// any other compression code (corrupt encoder, future variant) was
// left as playable uncompressed DFF (Greptile + CodeRabbit on PR #186).
//
// Returns true when CMPR == "DST " so the caller can log a specific
// "DST not supported" message; an unknown CMPR (or absent CMPR)
// returns false but still leaves the DSD fields nil unless the
// compression was confirmed as "DSD ". Chunk-walking errors aren't
// surfaced because PROP is well-bounded by its parent and partial
// reads stay inside the buffer.
func parsePropChunks(body []byte) dffPropInfo {
	info := dffPropInfo{compression: dffCompressionAbsent}
	cmprSeen := false
	for len(body) >= 12 {
		fourcc := string(body[0:4])
		size := be64(body[4:12])
		// Bound size against the remaining slice — a corrupt header
		// could over-read.
		if size > uint64(len(body)-12) {
			info.malformed = true
			break
		}
		payload := body[12 : 12+size]
		switch fourcc {
		case "FS  ":
			if len(payload) >= 4 {
				info.fsRate = be32(payload[0:4])
				info.haveFS = true
			}
		case "CHNL":
			// CHNL payload: u16 BE channel count + one 4-byte channel
			// ID per channel. Only the count is needed (the duration
			// math + the DLNA `nrAudioChannels` attribute).
			if len(payload) >= 2 {
				info.channels = int(be16(payload[0:2]))
				info.haveCHNL = true
			}
		case "CMPR":
			if cmprSeen || len(payload) < 4 {
				info.malformed = true
			}
			cmprSeen = true
			// CMPR payload: 4 bytes compression FOURCC + variable-
			// length compression name. "DSD " = uncompressed,
			// "DST " = DST compressed, anything else = unknown.
			if len(payload) >= 4 {
				switch string(payload[0:4]) {
				case "DSD ":
					info.compression = dffCompressionUncompressed
				case "DST ":
					info.compression = dffCompressionDST
				default:
					info.compression = dffCompressionUnknown
				}
			}
		case "ID3 ", "id3 ":
			// An ID3 tag nested in PROP, which TagLib reads (and rewrites
			// in place) beside a root one. The first one keeps it, as the
			// first root chunk does (applyEmbeddedID3).
			if info.id3 == nil && len(payload) > 0 {
				info.id3 = payload
			}
		}
		// Advance past chunk + odd-byte pad. Use uint64 arithmetic
		// against a capped size to avoid signed overflow on a
		// pathological header.
		advance := 12 + size
		if advance%2 == 1 {
			advance++
		}
		if advance > uint64(len(body)) {
			info.malformed = true
			break
		}
		body = body[advance:]
	}
	if len(body) != 0 {
		info.malformed = true
	}
	return info
}

// dffSoundInfo bundles what the DFF walk gathered from the sound
// chunks plus the physical-size bound — the trailing-scalar parameters
// applyDFFStamps used to take positionally (CodeRabbit on the DST PR:
// six same-typed trailing scalars are a call-site transposition
// hazard; the struct names each fact once).
type dffSoundInfo struct {
	// Uncompressed `DSD ` chunk: declared interleaved payload byte
	// count + the payload's file offset (0 = unknown; a real payload
	// never starts at 0 — the FRM8 header precedes it).
	dsdSize          uint64
	dsdPayloadOffset uint64
	haveDSD          bool
	// DST `FRTE` header: frame count + frames/s.
	dstFrames    uint32
	dstFrameRate uint16
	haveFRTE     bool
	// On-disk byte count (0 = unknown → the fit check fails OPEN,
	// parity with iOS `fileSizeBound: nil`).
	physicalSize uint64
}

// payloadFits reports whether the declared `DSD ` payload physically
// fits inside the file: offset + size <= physicalSize, overflow-safe.
// Unknown bound (0) fails OPEN; unknown offset (0) fails CLOSED — an
// unverifiable fit must not stamp a duration (iOS `DFFHeadScan`
// applies the identical rule).
func (s dffSoundInfo) payloadFits() bool {
	if s.physicalSize == 0 {
		return true
	}
	if s.dsdPayloadOffset == 0 {
		return false
	}
	if s.dsdPayloadOffset > s.physicalSize {
		return false
	}
	return s.dsdSize <= s.physicalSize-s.dsdPayloadOffset
}

// dffMaxPlausibleDurationSeconds caps a derived duration — a forged
// `DSD ` chunk size or FRTE frame count must not stamp an absurd value.
// A week (no real DSD track approaches it); at or past the ceiling the
// Duration stays nil (honest absence beats garbage). Mirrors the iOS
// `DFFHeadScan.maxPlausibleDurationSeconds` constant. Named for the DFF
// path that introduced it; every derived duration (MP4 / MP3 / AIFF /
// WAV, v11) applies the SAME ceiling through plausibleDuration.
const dffMaxPlausibleDurationSeconds = 604_800.0

// minPlausibleDurationSeconds is the FLOOR the ceiling above was missing.
//
// `d > 0` admits any positive value, and a forged header reaches absurdly
// SMALL as easily as absurdly large: an `mvhd` declaring
// `timescale = 0xFFFFFFFF, duration = 1` yields 2.3e-10 s, which is
// finite, positive and comfortably under a week — so it was stamped into
// tags_json and onto the wire as a real duration, where nothing
// downstream re-derives it. A WAV with a forged `nAvgBytesPerSec`
// arrives at the same place from the other side.
//
// 100 ms, because a track shorter than that is not a track. The shortest
// things a music library legitimately holds — UI stingers, sample
// slices, the silent lead-in some rips keep as a separate index point —
// are comfortably above it, while every value this gate exists to reject
// is orders of magnitude below. An honest absent Duration beats a
// confident wrong one: iOS renders nil as "--:--" and renders 0.0000000002
// as "0:00".
const minPlausibleDurationSeconds = 0.1

// plausibleDuration reports whether a derived duration may be stamped:
// finite and inside [100 ms, one week). NaN fails every comparison and
// +Inf fails the ceiling, so no separate checks are needed.
//
// The ONE gate every Duration write site consults — a forged header
// (an `mvhd` timescale of 1, a Xing frame count of 2^32−1, a WAV
// `nAvgBytesPerSec` of 1) must not persist a multi-year duration, and
// a non-finite value would fail json.Marshal for the whole tags_json
// batch (the parseAIFFExtended precedent).
//
// It defended the ceiling and not the floor until v13. The docblock
// matched the code exactly, which is why no test and no review caught
// it: the gap was in the POLICY, not in its implementation.
func plausibleDuration(d float64) bool {
	return d >= minPlausibleDurationSeconds && d < dffMaxPlausibleDurationSeconds
}

// PlausibleDuration is plausibleDuration for the one writer of
// `Track.Duration` outside this package: internal/upnpingest, which
// stamps a duration parsed out of a DIDL-Lite `res@duration` attribute.
//
// That value is no more trustworthy than a file header — it is whatever
// an upstream server chose to put in an XML attribute — and it reached
// the same `tags_json`, the same wire field and the same track list with
// only a `> 0` check in front of it. `0:00:00.001` and `10000:00:00` are
// both well-formed DLNA durations.
//
// Exported rather than duplicated: this file's docblock is the policy,
// and a second copy in the ingest package is the copy that drifts. The
// gate itself is the only thing shared — the extractor's per-format
// derivations stay here, because there is nothing about a DIDL string to
// derive.
func PlausibleDuration(d float64) bool { return plausibleDuration(d) }

// applyDFFStamps is the single commit policy over everything the DFF
// walk gathered — called once, at the EOF terminator. Truth table
// (mirrors iOS `DFFHeadScan.typeStamp`, the Mirror-PR lockstep):
//
//   - no usable FS            → nothing (matches the old gate)
//   - CMPR unknown variant    → nothing (default-deny PRESERVED)
//   - CMPR absent / "DSD "    → SampleRate + IsDSD + bits + Channels +
//     Duration from the declared DSD payload (bytes × 8 / (ch × rate))
//   - CMPR "DST "             → the same trio stamped TOGETHER (the
//     DIDL !IsDSD co-gate must never see a half-stamped row) +
//     Compression = "DST" + Channels + Duration from FRTE
//
// Duration math runs in float64 throughout — `dsdSize × 8` in integer
// space could overflow uint64 on a forged header; float math cannot
// trap, and implausible results (non-finite, ≤ 0, ≥ a week) stamp
// nothing.
// sound.physicalSize is the on-disk byte count (0 = unknown): a
// declared `DSD ` payload that does not FIT inside the file
// (payload offset + declared size > on-disk bytes, overflow-safe —
// size alone would pass a file truncated after the payload start)
// stamps NO duration; typing still lands. The same bound the iOS
// `DFFHeadScan.typeStamp(from:fileSizeBound:)` applies (Mirror
// parity).
func applyDFFStamps(t *Track, absPath string, prop dffPropInfo,
	sound dffSoundInfo) {
	t.DFFCompressionEvidence = "missing"
	switch prop.compression {
	case dffCompressionUncompressed:
		t.DFFCompressionEvidence = "raw"
	case dffCompressionDST, dffCompressionUnknown:
		t.DFFCompressionEvidence = "unsupported"
	}
	if prop.malformed {
		t.DFFCompressionEvidence = "unsupported"
	}
	if !prop.haveFS || prop.fsRate == 0 {
		return
	}
	stampFormat := func() {
		rate := float64(prop.fsRate)
		t.SampleRate = &rate
		isDSD := true
		t.IsDSD = &isDSD
		// `t.Codec` is stamped as "DFF" at the top of
		// extractDFFWithContext — the lossy-codec gate sees the
		// authoritative value (DFF is lossless → bits write allowed).
		if canSetBitsPerSample(t.Codec) {
			bits := 1
			t.BitsPerSample = &bits
		}
		if prop.haveCHNL && prop.channels > 0 {
			ch := prop.channels
			t.Channels = &ch
		}
	}
	setDuration := func(d float64) {
		if plausibleDuration(d) {
			t.Duration = &d
		}
	}
	switch prop.compression {
	case dffCompressionAbsent, dffCompressionUncompressed:
		stampFormat()
		if sound.haveDSD && sound.dsdSize > 0 &&
			sound.payloadFits() &&
			prop.haveCHNL && prop.channels > 0 {
			setDuration(float64(sound.dsdSize) * 8.0 /
				(float64(prop.channels) * float64(prop.fsRate)))
		}
	case dffCompressionDST:
		stampFormat()
		t.Compression = "DST"
		if sound.haveFRTE && sound.dstFrames > 0 && sound.dstFrameRate > 0 {
			setDuration(float64(sound.dstFrames) / float64(sound.dstFrameRate))
		}
		scanLogger.Info("dff: DST-compressed DSDIFF — typed as DST (playback needs the DST decoder)",
			"path", trackLogPath(absPath, t))
	case dffCompressionUnknown:
		// Default-deny: unknown compression variants stay untyped so
		// clients classify the row as unknown audio rather than DSD
		// that fails to load (the PR #186 contract, now scoped to
		// genuinely-unknown FOURCCs only).
		scanLogger.Warn("dff: unknown CMPR compression; skipping format stamp",
			"path", absPath)
	}
}

// extractLocalArtwork stamps t.ArtworkMBID with `local-<sha256>` when
// embedded artwork (preferred), folder-level art (cover.jpg /
// folder.jpg / cover.png / folder.png, case-insensitive — JPEG and
// PNG, normalized to ≤1200 px JPEG by scaleLocalArtwork), or — for
// tracks living in a disc-style subfolder ("Disc 1" / "CD2" /
// "LP 1"…) — the PARENT directory's folder art is found. The parent
// climb is exactly ONE level and disc-name-gated; see the fallback
// block below. Caller must guarantee ec != nil and
// ec.ArtworkCacheDir != "".
//
// The embedded branch wins on a per-track basis — two tracks in the
// same album with different embedded APIC images each get their own
// hash-keyed cache file. Two tracks with byte-identical embedded
// artwork share one cache file via SHA-256 dedup (desired efficiency,
// not a bug). The folder-level branch is single-flighted so a
// 15-track album with no embedded art does ReadDir + read + hash +
// write exactly once total.
//
// It records on t what it concluded (t.localArt): settled when every
// picture and cover it looked at was read and judged, unsettled when a
// folder's cover could not be seen or read (folderArtResult.failure),
// so that the row keeps the art it had and a later scan reads the cover
// again (backlog B141).
func extractLocalArtwork(absPath string, t *Track, m tag.Metadata, ec *ExtractContext) {
	// dhowden's Picture() returns nil for ID3v1 (no image support) and
	// for any other format whose parser didn't surface a picture frame —
	// both safe to skip.
	var pic *tag.Picture
	if m != nil {
		pic = m.Picture()
	}
	extractLocalArtworkPicture(absPath, t, pic, ec)
}

// extractLocalArtworkPicture is extractLocalArtwork for an embedded picture
// read by other means than dhowden's (an APEv2 tag's front cover, apev2.go),
// or none: the same checks, then the same folder-level fallback.
func extractLocalArtworkPicture(absPath string, t *Track, pic *tag.Picture, ec *ExtractContext) {
	t.localArt = localArtSettled
	// 1) Embedded picture, when the file carries one.
	//
	//    Accepted by MAGIC BYTES, not MIME: JPEG (SOI) and PNG
	//    (signature) both pass; everything else is skipped + warned.
	//    The old two-layer MIME + magic gate existed because bytes
	//    were written VERBATIM into a `*-500.jpg` path — with
	//    `scaleLocalArtwork` normalizing every candidate to JPEG
	//    output (PNG is transcoded, never written raw), the magic
	//    sniff alone is the load-bearing check, and a MIME gate would
	//    wrongly reject the PNG-cover population the ExtractorVersion
	//    3→4 re-extract exists to backfill. MIME still rides the log
	//    line for diagnosis.
	if pic != nil {
		switch {
		case len(pic.Data) > maxArtworkBytes:
			scanLogger.Warn("embedded artwork too large; skipping",
				"path", absPath, "bytes", len(pic.Data), "cap", maxArtworkBytes)
		case len(pic.Data) == 0:
			// nothing to stamp
		case !looksLikeLocalArtCandidate(pic.Data):
			scanLogger.Warn("embedded artwork is neither JPEG nor PNG; skipping",
				"path", absPath, "mime", pic.MIMEType)
		default:
			mbid, err := stampLocalArtworkCached(pic.Data, ec.ArtworkCacheDir)
			if err == nil {
				t.ArtworkMBID = mbid
				return
			}
			if errors.Is(err, errLocalArtworkCacheWrite) {
				logArtworkCacheWrite(err)
				t.localArtWriteFailed = true
			}
		}
	}

	// 2) Folder-level fallback, then one disc-folder parent.
	applyFolderArtwork(filepath.Dir(absPath), t, ec)
}

// applyFolderArtwork writes the cover beside dir onto t, the same lookup
// a folder's tracks use. It is single-flighted per directory so a
// 15-track album does not ReadDir and hash 15 times. A nil folder-art
// cache is left unread: sharing nothing would race every track, and the
// row stays unsettled so a later scan reads the cover.
//
// The disc-subfolder parent is the standard multi-disc layout, one cover
// at the album root with tracks a level deeper (Album/cover.jpg beside
// Album/Disc 1/track.dsf). The own directory can never see that cover.
// The climb is exactly one level, and only when dir is named like a disc
// folder: an unconditional walk-up would give Artist/cover.jpg to every
// Artist/Album/track. The own directory's candidates win first.
//
// A disc folder that sits directly under the artist, with a cover at the
// artist, inherits that cover. A wrong cover there beats a missing one,
// and the layout itself is a disc folder outside an album.
//
// The parent lookup uses the same cache, keyed on the parent path, so
// two disc folders and loose tracks in the album share one ReadDir and
// hash of the album root per scan. discArtParent decides the climb, and
// the folder-art key asks it too, so the key names the directories read
// here. An SACD image passes its own directory: a virtual track's
// directory is the area folder, which holds no cover.
func applyFolderArtwork(dir string, t *Track, ec *ExtractContext) {
	t.localArt = localArtSettled
	if ec.FolderArtCache == nil {
		t.localArt = localArtUnsettled
		return
	}
	own := folderArtFor(ec, dir)
	notePendingFolderArt(t, own)
	if own.found {
		t.ArtworkMBID = own.mbid
		return
	}
	parent, climbs := discArtParent(dir, ec)
	if !climbs {
		return
	}
	up := folderArtFor(ec, parent)
	notePendingFolderArt(t, up)
	if up.found {
		t.ArtworkMBID = up.mbid
	}
}

// notePendingFolderArt marks t unsettled when a folder-art lookup it was
// given did not complete (folderArtResult.failure), keeping the first
// failure for the scan's line.
func notePendingFolderArt(t *Track, res folderArtResult) {
	if res.failure == nil {
		return
	}
	t.localArt = localArtUnsettled
	if t.localArtFailure == nil {
		t.localArtFailure = res.failure
	}
}

// discFolderRe matches directory basenames that follow the common
// multi-disc subfolder conventions: an optional-separator media word
// (disc / disk / cd / lp / bd / dvd, any case) followed by a 1-3 digit
// disc number, optionally followed by a separator-introduced suffix
// ("Disc 1 - Bonus Material", "CD 1 [Remaster]", "Disc 2 (Live)").
//
// The digit anchor directly after the optional separator is what rejects
// real album titles like "Disco 2" / "Discovery" (the trailing letters
// fail the anchor) and bare "cd" / "Disc" (no number). The 1-3 digit cap
// rejects year/catalog shapes ("CD 1234"). "Vol 1" / "Volume 2" are
// deliberately NOT matched — volumes are usually distinct albums with
// their own covers, and matching them would mis-attribute series-level
// art. "Side A" (vinyl sides) likewise excluded: an album could
// plausibly carry that name. Roman numerals ("Disc II") and localized
// words ("Disque 1") are a future extension.
var discFolderRe = regexp.MustCompile(`^(?i:disc|disk|cd|lp|bd|dvd)\s*[-_.#]?\s*[0-9]{1,3}(?:[\s._()\[\]\-].*)?$`)

// isDiscFolderName reports whether name looks like a multi-disc
// subfolder (see discFolderRe). Trims surrounding whitespace first so a
// directory named "Disc 1 " (trailing space, common on SMB copies from
// Windows) still matches.
func isDiscFolderName(name string) bool {
	return discFolderRe.MatchString(strings.TrimSpace(name))
}

// folderArtCandidates is the set of filenames the folder-level
// fallback recognises — for BOTH the own-directory lookup and the
// disc-subfolder parent fallback (one candidate set, one contract).
// Compared case-insensitively (Linux
// filesystems are case-sensitive — Windows-tagger output
// `Cover.JPG`, `FOLDER.JPG`, etc. would silently miss a hardcoded
// lowercase os.Stat).
//
// PNG candidates joined the set with `scaleLocalArtwork` (the
// JPEG-only V1 restriction existed because bytes were written
// VERBATIM into a `<dir>/local-<hash>-500.jpg` path served as
// `Content-Type: image/jpeg`; the scaler transcodes PNG to JPEG so
// the path + Content-Type contract stays honest). The magic-byte
// sniff below (`looksLikeLocalArtCandidate`) remains the
// authoritative gate — a GIF named cover.jpg is still skipped.
var folderArtCandidates = []string{"cover.jpg", "folder.jpg", "cover.png", "folder.png"}

// jpegSOI is the 3-byte JPEG Start-Of-Image marker (FF D8 FF). All
// real JPEGs begin with these three bytes regardless of the APP0 /
// APP1 / EXIF marker that follows; PNG begins with `89 50 4E 47`,
// GIF with `47 49 46 38`. Sniffing the magic guards against ID3
// APIC frames that lie about their MIME type AND folder-level files
// misnamed `cover.jpg` while actually carrying PNG/GIF bytes.
var jpegSOI = []byte{0xFF, 0xD8, 0xFF}

// looksLikeJPEG reports whether data starts with the JPEG SOI
// marker. Used as a defense-in-depth check before stampLocalArtwork
// commits bytes to a `*-500.jpg` cache file — see folderArtCandidates
// for why JPEG-only is the V1 contract.
func looksLikeJPEG(data []byte) bool {
	return len(data) >= len(jpegSOI) && bytes.HasPrefix(data, jpegSOI)
}

// folderArtReader reads a folder-art candidate whose stat is info
// (readFolderArt; a scanner test's reader in its place, Scanner.readArt).
type folderArtReader func(full string, info os.FileInfo) ([]byte, error)

// scanFolderArtwork looks at the folder-art candidates names in dir (the
// ones its folder-art state listed and stat'ed, folderArtDirStateOf) in
// listing order. On the first that reads as an image, it reads the file
// (capped at maxArtworkBytes), hashes the bytes, atomically writes
// <cacheDir>/local-<hash>-500.jpg, and returns
// folderArtResult{found: true, mbid: "local-<hash>"}. On a miss it returns
// found false.
//
// A candidate whose stat or read did not complete (folderArtReadIncomplete:
// an EIO or ESTALE from a NAS, a permission the service user lacks), or whose
// cache file could not be written (a full or read-only data directory), is
// noted in the result's failure and passed over: the answer is then not one,
// and the tracks given it keep the art they had until a scan reads and
// stores it (backlog B141). The skip gate retries such a folder on every
// scan, so its line is the scan's one (msgUnreadFolderArt), never one per
// folder here, where a failed read used to be a Warn per extraction naming
// the absolute path, and a failed write an Error. A candidate too large, not
// an image, or not a file is a verdict about it, logged as it always was; a
// candidate gone since the listing is no cover, and quiet.
func scanFolderArtwork(dir string, names []string, cacheDir string, read folderArtReader) folderArtResult {
	if read == nil {
		read = readFolderArt
	}
	var res folderArtResult
	for _, name := range names {
		full := filepath.Join(dir, name)
		// Stat to enforce the size cap before we slurp the file —
		// otherwise a misnamed huge image (someone called their
		// 4K wallpaper cover.jpg) lands in RAM before we reject it.
		// os.Stat (not entry.Info) so a symlinked cover.jpg is measured
		// by its TARGET size: entry.Info() reports the link itself
		// (lstat) — a small size that passes the cap — while os.ReadFile
		// below follows the link and would slurp the full target.
		info, err := os.Stat(full)
		if err != nil {
			if folderArtReadIncomplete(err) {
				notePendingFolderArtRead(&res, err)
			}
			continue
		}
		if info.Size() > maxArtworkBytes {
			scanLogger.Warn("folder-art too large; skipping",
				"path", full, "bytes", info.Size(), "cap", maxArtworkBytes)
			continue
		}
		data, err := read(full, info)
		if err != nil {
			if folderArtReadIncomplete(err) {
				notePendingFolderArtRead(&res, err)
			} else {
				scanLogger.Warn("folder-art read", "path", full, "err", err)
			}
			continue
		}
		// Magic-byte sniff: JPEG and PNG both pass (PNG is transcoded
		// to JPEG inside stampLocalArtwork via scaleLocalArtwork, so
		// the `*-500.jpg` path + `Content-Type: image/jpeg` contract
		// holds regardless of the source container). Anything else —
		// a GIF or junk named cover.jpg — is skipped + warned so the
		// operator can re-save.
		if !looksLikeLocalArtCandidate(data) {
			scanLogger.Warn("folder-art bytes not JPEG/PNG; skipping",
				"path", full, "first", fmt.Sprintf("%x", data[:min(len(data), 4)]))
			continue
		}
		mbid, err := stampLocalArtworkCached(data, cacheDir)
		if err == nil {
			res.found, res.mbid = true, mbid
			return res
		}
		// Fall through in case the directory has another candidate
		// (rare). A cover whose bytes could not be scaled was logged and
		// is no cover. One whose cache file could not be written (a full
		// or read-only data directory) is a cover this scan could not
		// store: the lookup did not complete, so the rows keep the art
		// they had and the skip gate tries the cover again on the next
		// scan. Recorded as settled, a replaced cover's rows kept the old
		// art under the new cover's identity, and nothing tried again
		// (CodeRabbit on #1117).
		if errors.Is(err, errLocalArtworkCacheWrite) {
			notePendingFolderArtRead(&res, err)
		}
	}
	return res
}

// notePendingFolderArtRead keeps in res the first folder-art stat, read or
// cache write that did not complete. It logs nothing: the scan's one Warn
// counts the tracks such a folder left unsettled (msgUnreadFolderArt), by
// their library-relative paths.
func notePendingFolderArtRead(res *folderArtResult, err error) {
	if res.failure == nil {
		res.failure = err
	}
}

// readFolderArt reads a folder-art candidate whose stat is info, and refuses
// one that does not open as a file (fsutil.NotAFile) on that stat, so a
// device named cover.jpg is never opened, and on the opened file's own stat
// (fsutil.ReadAsFile), so one replaced since the stat is judged as what it
// is now.
//
// The walk judges only audio-named entries, so nothing else stood between a
// candidate's name and its read: until 2026-09-29 a named pipe called
// cover.jpg held the scan worker that read it, and with it the scan, until
// something wrote to the pipe, and a link to /dev/zero called cover.jpg (its
// stat says 0 bytes, under the cap) was read until the process ran out of
// memory.
func readFolderArt(full string, info os.FileInfo) ([]byte, error) {
	if kind := fsutil.NotAFile(info.Mode()); kind != "" {
		return nil, &os.PathError{Op: "open", Path: full, Err: &fsutil.NotAFileError{Kind: kind}}
	}
	return fsutil.ReadAsFile(full)
}

// stampLocalArtwork hashes data, computes the local-<hash> sentinel,
// scales the bytes via scaleLocalArtwork (longest side ≤ 1200 px,
// JPEG output — PNG sources are transcoded), and writes
// <cacheDir>/local-<hash>-500.jpg atomically. If the file already
// exists (idempotent across re-scans / cache-dir wipe recovery on the
// next pass), the write is skipped. Returns (mbid, true) on success,
// ("", false) on any scale/I/O error (logged).
//
// The hash is over the ORIGINAL bytes, deliberately — key stability:
// the same source file yields the same `local-<hash>` sentinel whether
// this bridge version scales or an older one wrote raw bytes, so a
// bridge upgrade neither churns iOS clients' artworkHash-keyed cover
// caches nor re-writes already-cached files (the Stat below hits).
// The one-shot RunArtworkRescaleOnce pass rewrites pre-existing
// oversized files IN PLACE under their original names for the same
// reason. The `-500` filename suffix is likewise historical (the
// pre-scaling name); post-scaling the content is ≤ 1200 px and the
// /v1/artwork size ladder serves it for any requested size.
func stampLocalArtwork(data []byte, cacheDir string) (string, bool) {
	mbid, err := stampLocalArtworkCached(data, cacheDir)
	logArtworkCacheWrite(err)
	return mbid, err == nil
}

// errLocalArtworkCacheWrite marks a stamp whose cache file could not be
// written (stampLocalArtworkCached): a failure of the bridge's own artwork
// directory (full, read-only), which says nothing about the picture.
var errLocalArtworkCacheWrite = errors.New("the artwork cache file could not be written")

// logArtworkCacheWrite logs err when it is a cache file that could not be
// written, as stampLocalArtwork always did.
func logArtworkCacheWrite(err error) {
	if errors.Is(err, errLocalArtworkCacheWrite) {
		scanLogger.Error("write local artwork", "err", err)
	}
}

// stampLocalArtworkCached is stampLocalArtwork answering why a stamp failed:
// errLocalArtworkCacheWrite when the cache file could not be written, another
// error when the bytes could not be scaled (a verdict about the picture,
// logged here as it always was).
//
// A failed cache write is not logged here: the caller says it, since the two
// kinds of picture answer it differently. A picture that cannot be scaled is
// no picture; one whose cache write failed is one this extraction could not
// store. An embedded picture's is logged once per
// extraction (logArtworkCacheWrite), and the row keeps its old art
// (localArtWriteFailed; mergePostScanFields copies it), which the recovery
// of a wiped cache (needsLocalArtworkRecovery) retries on the next scan. A
// folder's cover makes the lookup incomplete (folderArtResult.failure), so
// the rows keep their art, the skip gate retries the cover on every scan
// (one read and write per folder) until it is stored, and the scan's one
// line counts them (msgUnreadFolderArt), never a line per folder per scan.
func stampLocalArtworkCached(data []byte, cacheDir string) (string, error) {
	sum := sha256.Sum256(data)
	mbid := "local-" + hex.EncodeToString(sum[:])
	path := filepath.Join(cacheDir, mbid+"-500.jpg")
	if _, err := os.Stat(path); err == nil {
		// Already on disk — no-op write, return the mbid so the
		// track gets stamped. Stat-before-write also recovers
		// transparently from a wiped cache-dir on the next scan.
		return mbid, nil
	}
	scaled, err := scaleLocalArtwork(data)
	if err != nil {
		scanLogger.Warn("scale local artwork; skipping", "err", err)
		return "", err
	}
	if err := writeArtworkAtomicScan(path, scaled); err != nil {
		return "", fmt.Errorf("%w: %w", errLocalArtworkCacheWrite, err)
	}
	return mbid, nil
}

// writeArtworkAtomicScan writes data to path via tmp-file + rename
// so a concurrent reader (the API handler) never sees a torn file.
// Routes through the shared `internal/atomicwrite.WriteBytes`
// helper so the tmp-file + fsync + rename-with-retry +
// byte-equality-fallback contract stays defined in exactly one
// place. The `.scan-*.jpg.tmp` prefix is preserved as the
// diagnostic shape: a stale tmp left on disk after a crash tells
// operators the scanner (not the enricher) was the writer.
func writeArtworkAtomicScan(path string, data []byte) error {
	return atomicwrite.WriteBytes(path, data, ".scan-*.jpg.tmp")
}

// renameFunc + renameWithRetry used to live here. The
// `os.Rename` retry loop now lives in
// internal/atomicwrite.RenameWithRetry; tests that need to inject
// a failing rename swap the package-level seam via
// `atomicwrite.SetRenameFuncForTest`.

// le32/le64 read little-endian integers (DSF's fmt-chunk dialect);
// callers pass slices already bounds-guaranteed to hold the width.
func le32(b []byte) uint32 { return binary.LittleEndian.Uint32(b) }

func le64(b []byte) uint64 { return binary.LittleEndian.Uint64(b) }

// DSDIFF (DFF) chunks use big-endian sizes (IFF/AIFF dialect), unlike
// DSF's little-endian header. Kept narrowly scoped to extractor needs.
func be16(b []byte) uint16 { return binary.BigEndian.Uint16(b) }

func be32(b []byte) uint32 { return binary.BigEndian.Uint32(b) }

func be64(b []byte) uint64 { return binary.BigEndian.Uint64(b) }
