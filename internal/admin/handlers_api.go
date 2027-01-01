package admin

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/directmedia"
	bridgefs "github.com/acoseac/1-bit-bridge/internal/fs"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/librarycat"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/version"
)

// Shared writeError codes / messages whose literals were flagged for
// duplication by SonarCloud (go:S1192). Extracted so a copy edit only
// happens once and code-points stay grep-able. Not exhaustive — only
// the codes the rule flagged at 3+ duplicates land here.
const (
	errCodeBadJSON         = "bad-json"
	errCodeSaveConfig      = "save-config"
	errCodeNoUpdater       = "no-updater"
	errMsgUpdaterNotConfig = "updater is not configured"

	// Codes. `bad-path` is the traversal refusal every path-bearing
	// handler answers with, and errMsgBadPath is the body that goes with
	// it — they travel together, so they are declared together.
	errCodeBadPath   = "bad-path"
	errCodeBadFormat = "bad-format"

	// Messages.
	errMsgBadPath    = "path contains traversal segments or is otherwise invalid"
	errMsgInternal   = "internal error"
	errMsgNoManifest = "manifest store not wired"
	errMsgNotCached  = "not cached"

	// errMsgPersistedNeedsRestart is the shared TAIL of the three
	// applied-but-inert settings reports. Only the tail: each site keeps
	// its own leading clause naming WHICH subsystem is unwired, because
	// that half is the information — a table of near-identical strings is
	// how the two that carry meaning get skipped.
	errMsgPersistedNeedsRestart = "so the persisted value cannot take effect until a restart"

	// scanAfterFailedRootWipe is the scan started when a root change
	// cancelled the walk and the wipe then failed.
	scanAfterFailedRootWipe = "scan after a failed root wipe"
	// scanAfterFailedPrefixDelete is the scan started when a root change
	// cancelled the walk and the prefix delete then failed.
	scanAfterFailedPrefixDelete = "scan after a failed prefix delete"
)

// cfgAbort lets a config-mutation fn passed to CfgHolder.Update carry
// the HTTP response the handler should write when fn rejects the
// change: Update returns fn's error verbatim, so the handler maps a
// *cfgAbort back to the exact status/code/body the pre-Update inline
// validation wrote. Any non-cfgAbort error out of Update is the
// on-disk Save failure (500 save-config).
type cfgAbort struct {
	status int
	code   string
	msg    string
}

func (e *cfgAbort) Error() string { return e.msg }

// writeCfgUpdateErr maps a CfgHolder.Update failure to the handler's
// error response: fn rejections (*cfgAbort) keep their intended
// status + wire code; anything else is the Save failure
// (writeSaveConfigErr).
func writeCfgUpdateErr(w http.ResponseWriter, err error) {
	var abort *cfgAbort
	if errors.As(err, &abort) {
		writeError(w, abort.status, abort.code, abort.msg)
		return
	}
	writeSaveConfigErr(w, err)
}

// The messages a console save of the config file answers a refusal or a
// failure with (saveConfigRefusal): each says what the refusal says to do,
// in words that name no path. The refusals' own texts name the config file
// (config.BusyError and its kin), the lock beside it or a staged save, and a
// console response names no path, while the log may name the bridge's own
// files and keeps the error whole (B604; the body was err.Error() until
// then).
var (
	errMsgSaveConfigBusy = fmt.Sprintf("another bridge command or the running bridge is changing the config file, "+
		"and held its lock for longer than %s, so nothing was written: try again", config.LockWait)
	errMsgSaveConfigNoLockManager = "the filesystem holding the config file gave no lock beside it, so nothing was written: " +
		"it has no working lock manager; mount it with local locking, or start its lock service, and try again"
	errMsgSaveConfigLockInaccessible = "the lock file beside the config file is there and this bridge's user may not open it " +
		"to read and write it (a bridge command run as another user, root among them, can leave it so), so nothing was " +
		"written: give the lock file the config file's owner and let that owner read and write it, or remove it while " +
		"the bridge is stopped and no bridge command runs"
	errMsgSaveConfigInTurn = "the config file was changed by another writer while this save had its turn at it (an edit, " +
		"or a bridge older than the config's lock), so this change was not saved, and the file keeps what that writer " +
		"left: make the change again, or restart the bridge to load the file first"
	errMsgSaveConfigRemoved = "the config file was removed since this bridge read it, so this change was not saved: put " +
		"the file back, then " + errMsgRestartToLoad
	errMsgSaveConfigRepointed = "the config file's name now opens another file than the one this bridge read (a link " +
		"at it repointed), so this change was not saved: " + errMsgRestartToLoad
	errMsgSaveConfigUndecodable = "the config file does not read as a bridge config as another writer left it, so this " +
		"change was not saved: correct the file, then " + errMsgRestartToLoad
	errMsgSaveConfigLeftUnloadable = "the config file another writer left would not load at the bridge's next start (the " +
		"bridge's log says why), so this change was not saved: correct it, and then make the change again"
	errMsgSaveConfigBootUnresolved = "this bridge could not resolve the file its config's name opens when it started, " +
		"so it cannot say which file its settings were read from, and this change was not saved: restart the bridge " +
		"once that name resolves, then make the change again"
	errMsgSaveConfigLinkToNothing = "the config file's name is a symbolic link to a file that is not there, so nothing " +
		"was written: point the link at the config file, or put the config file where the link is"
	errMsgSaveConfig = "the bridge could not save the config file, and the bridge's log says why"
)

// errMsgRestartToLoad is the remedy every refusal of a file another writer
// changed ends with.
const errMsgRestartToLoad = "restart the bridge to load the file, then make the change again"

// saveConfigRefusal is what the console says of err, a save of the config
// file that was refused or failed, by its class: try again past another
// writer's lock, repair the lock manager, give a lock file this user may not
// open the config file's owner and that owner's read and write, or remove it
// (backlog B537 item 2, config.LockInaccessibleError), and, of a file changed
// outside the holder, by its kind (changedOutsideRefusal: a change of a
// setting another writer changed, a deployment setting changed, a file gone,
// repointed, that does not decode or that the save would leave one the next
// start refuses, a change in the save's own turn, each restarted past; a file
// that writer left that the next start would refuse, corrected, never
// restarted over), restart once the name resolves, fix a link to no file, or,
// for any other failure, read the log. It never calls the error's Error,
// which names the config file.
func saveConfigRefusal(err error) string {
	var outside *config.ChangedOutsideError
	switch {
	case errors.Is(err, config.ErrBusy):
		return errMsgSaveConfigBusy
	case errors.Is(err, config.ErrNoLockManager):
		return errMsgSaveConfigNoLockManager
	case errors.Is(err, config.ErrLockInaccessible):
		return errMsgSaveConfigLockInaccessible
	case errors.As(err, &outside):
		return changedOutsideRefusal(outside)
	case errors.Is(err, config.ErrChangedInTurn):
		return errMsgSaveConfigInTurn
	case errors.Is(err, config.ErrNameMoved):
		return errMsgSaveConfigRepointed
	case errors.Is(err, config.ErrBootUnresolved):
		return errMsgSaveConfigBootUnresolved
	case errors.Is(err, fsutil.ErrDanglingLink):
		return errMsgSaveConfigLinkToNothing
	}
	return errMsgSaveConfig
}

// changedOutsideRefusal is what the console says of e, the live holder's
// refusal of a save once another writer changed the config file, by its kind
// (backlog B535): in fixed words, the settings it is about by their yaml
// paths, and never the file's path or a value.
func changedOutsideRefusal(e *config.ChangedOutsideError) string {
	settings, them := strings.Join(e.Settings, ", "), "it"
	if len(e.Settings) > 1 {
		them = "them"
	}
	switch e.Kind {
	case config.OutsideRemoved:
		return errMsgSaveConfigRemoved
	case config.OutsideRepointed:
		return errMsgSaveConfigRepointed
	case config.OutsideUndecodable:
		return errMsgSaveConfigUndecodable
	case config.OutsideDeployment:
		return "another writer changed the deployment settings in the config file (" + settings + "), which decide " +
			"what this console may change, so this change was not saved, and the file keeps what that writer left: " +
			errMsgRestartToLoad
	case config.OutsideConflict:
		return "another writer changed " + settings + " in the config file since this bridge read it, and this change " +
			"changes " + them + " too, so it was not saved, and the file keeps what that writer left: " + errMsgRestartToLoad
	case config.OutsideUnloadable:
		return "this change, beside the settings another writer changed in the config file (" + settings + "), would " +
			"leave a file this bridge would not load at its next start (the bridge's log says why), so it was not saved, " +
			"and the file keeps what that writer left: " + errMsgRestartToLoad
	case config.OutsideLeftUnloadable:
		return errMsgSaveConfigLeftUnloadable
	}
	return errMsgSaveConfigInTurn
}

// writeSaveConfigErr answers a save of the config file that was refused or
// failed: 500 save-config, with what to do in words (saveConfigRefusal), and
// the error itself in the log, where the config file may be named (the
// bridge's own files in fault lines). The one refusal whose error the line
// leaves out is the holder's of a file another writer left that would not
// load at the next start (leftUnloadable): the holder says why once for the
// bytes it found, naming the file and no value, and refuses every save after
// with the error it kept, which the line would repeat at each (backlog B974).
func writeSaveConfigErr(w http.ResponseWriter, err error) {
	if leftUnloadable(err) {
		logger.Error("admin: the config file was not saved", "why", "the file another writer left would not load at the bridge's next start, as the config's line said once when it was found")
	} else {
		logger.Error("admin: the config file was not saved", "err", err)
	}
	writeError(w, http.StatusInternalServerError, errCodeSaveConfig, saveConfigRefusal(err))
}

// leftUnloadable reports whether err, wrapped or not, is the holder's refusal
// of a save over a file another writer left that would not load at the next
// start (config.OutsideLeftUnloadable).
func leftUnloadable(err error) bool {
	var outside *config.ChangedOutsideError
	return errors.As(err, &outside) && outside.Kind == config.OutsideLeftUnloadable
}

// --- response shapes ---

type statsResponse struct {
	LibraryName     string `json:"libraryName"`
	ProtocolVersion int    `json:"protocolVersion"`
	ServerVersion   string `json:"serverVersion"`
	// UptimeSec is the process age. It is zeroed on the SSE path (see
	// getStatsSSESnapshot) and read on the REST path by `bridge status`.
	UptimeSec     int64      `json:"uptimeSec"`
	TracksIndexed int        `json:"tracksIndexed"`
	IsScanning    bool       `json:"isScanning"`
	ScanProgress  int64      `json:"scanProgress"`
	LastFullScan  *time.Time `json:"lastFullScan,omitempty"`
	// Library composition — an honest breakdown of what the bridge
	// holds. TracksIndexed above is originals-only (the `tracks`
	// table never includes variants); these surface the variant
	// coverage so the dashboard can show Originals vs Upscaled vs
	// Optimized vs total variant files instead of a single ambiguous
	// "total tracks". TracksWith* are DISTINCT source-track counts
	// (a track with several upscaled targets counts once) of tracks with
	// a FRESH variant of the kind (backlog B100: one a retag made stale
	// is not counted); VariantFiles is the raw sidecar-file count, stale
	// ones included. Populated from RollupByPrefix("") + VariantStatsByKind.
	TracksWithUpscaled  int   `json:"tracksWithUpscaled"`
	TracksWithOptimized int   `json:"tracksWithOptimized"`
	VariantFiles        int   `json:"variantFiles"`
	VariantBytes        int64 `json:"variantBytes"`
	// TracksUnreadable is how many local sources the decoders have refused
	// for the version currently indexed — the operator-facing answer to
	// "which of my files are broken". It is `AnalysisFailureCounts.
	// Recorded`, the same predicate the unreadable LIST is built from, so
	// the number and the list cannot describe different libraries.
	//
	// Not the candidate walk's predicate, which is the narrower
	// `Suppressed` one PLUS a live stat the walk holds and a count
	// cannot. This comment said "the analysis candidate walk" and that
	// was the reading behind the dashboard calling all of these
	// "excluded from analysis" — see the render, and the Jobs panel that
	// gets the split right.
	//
	// Rendered by app.js applyStats as the dashboard's alarm row, which
	// stays hidden at zero and links to the Jobs page panel that lists
	// the files. That render is the whole justification for the COUNT:
	// it is the one query in readStatsDBPart run for this field alone,
	// so an unrendered `tracksUnreadable` is a SELECT per snapshot for
	// nobody. TestEveryStatsFieldIsReadSomewhere is what keeps it wired.
	//
	// Every track with at least one current verdict, not only the
	// threshold-suppressed ones: a file on its second strike is already a
	// file the operator wants to know about, and showing only the
	// given-up-on set would make it invisible until the third sweep.
	TracksUnreadable int `json:"tracksUnreadable"`

	Fingerprint   string `json:"fingerprint"`
	DeviceCount   int    `json:"deviceCount"`
	ListenAddress string `json:"listenAddress"`
	AdminAddress  string `json:"adminAddress"`

	// Deliberately ABSENT, and each was here until #948 with no reader
	// anywhere — not applyStats, not `bridge status`. Listed so they are
	// not helpfully restored: this payload is rebuilt every five seconds
	// for every connected console, and all three were a second spelling
	// of a fact already carried somewhere a reader looks.
	//
	//   startedAt        — `uptimeSec` above is the same fact on the same
	//                      payload, and that one IS read.
	//   dbBytes          — GET /api/diagnostics serves the database
	//                      footprint with its page and freelist siblings,
	//                      and that is where the console reads it. Here it
	//                      cost an os.Stat per snapshot for nobody.
	//   upnpRoutedTracks — the COUNT is earned (statsDBPart.upnpRouted is
	//                      what trackSourceCounts hands /api/sources, which
	//                      the dashboard renders as the filesystem-vs-
	//                      upstream split); the scalar here was not.
	//                      `sources.routedTotal` is the same number one
	//                      payload over.
	//
	// TestEveryStatsFieldIsReadSomewhere is what keeps the rule, and it
	// has no exemption list on purpose — an exemption is the frictionless
	// way to put a fourth one back.
}

type rootRow struct {
	Path   string `json:"path"`
	Tracks int    `json:"tracks"`
}

// libraryRootRow is the Library *page* (HTML template) per-root row. It
// carries per-kind variant coverage that the JSON `/api/roots` shape
// (rootRow) deliberately does NOT — keeping the two separate so the
// roots API never emits zero-valued upscaled/optimized fields it doesn't
// populate (CodeRabbit on PR #340).
type libraryRootRow struct {
	Path            string
	Tracks          int
	UpscaledTracks  int
	OptimizedTracks int
	UpscaledBytes   int64
	OptimizedBytes  int64
}

// libraryPageData is the template payload for the Library page: the
// per-root rows plus a "Transcoded cache" summary (where variant
// sidecars live on disk + the global per-kind file count and size).
type libraryPageData struct {
	Roots             []libraryRootRow
	VariantsDir       string
	UpscaledVariants  int
	OptimizedVariants int
	UpscaledBytes     int64
	OptimizedBytes    int64
	// FilesUnreadable is the scanner's cumulative recovered-panic count
	// (Scanner.PanickedCount — files whose tag extraction crashed and
	// were skipped). Process-lifetime monotonic, not per-scan; the
	// template renders it only when > 0.
	FilesUnreadable int64
}

type tokenRow struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	CreatedAt  time.Time  `json:"createdAt"`
	LastUsedAt *time.Time `json:"lastUsedAt,omitempty"`
	RotatedAt  *time.Time `json:"rotatedAt,omitempty"`
	ExpiresAt  *time.Time `json:"expiresAt,omitempty"`
	// ExpiresText is the Devices page's words for ExpiresAt. Never in the
	// JSON.
	ExpiresText string `json:"-"`
	// UploadOnly marks a token that can only add music to the library
	// (auth.UploadStore). It belongs to no device, and a device's row leaves
	// the member out.
	UploadOnly bool `json:"uploadOnly,omitempty"`
	// ClientVersion is the device's most recent self-reported
	// X-Client-Version (auth.Token.LastClientVersion). Empty for
	// devices that have never presented the header (older iOS builds,
	// freshly-minted tokens). Display-only — the updater's compat gate
	// reads the auth store directly, not this DTO.
	ClientVersion string `json:"clientVersion,omitempty"`
}

type pairResult struct {
	RawToken    string `json:"rawToken"`
	ID          string `json:"id"`
	Name        string `json:"name"`
	Fingerprint string `json:"fingerprint"`
	URL         string `json:"url"`     // operator-supplied bridge URL (head of Alternates)
	PairURL     string `json:"pairURL"` // onebit://pair?... for QR
	// Alternates is the full ordered URL list baked into the
	// QR's `urls=` field — operator-supplied URL first, then every
	// other reachable endpoint the bridge self-discovered (LAN IPv4/
	// IPv6, .local mDNS, Tailscale magicdns). Surfaced to the admin
	// pair modal so the operator sees what the iOS app will roam
	// across, not just the single primary URL (a missing alternates
	// list misled an operator into thinking only one URL had been
	// shared with the device).
	Alternates []string `json:"alternates,omitempty"`
	QRDataURL  string   `json:"qrDataURL"` // data:image/png;base64,... rendered QR
}

type settingsResponse struct {
	LibraryName     string `json:"libraryName"`
	ListenAddress   string `json:"listenAddress"`
	AdminAddress    string `json:"adminAddress"`
	DataDir         string `json:"dataDir"`
	ScanIntervalSec int    `json:"scanIntervalSec"`
	TLSCertPath     string `json:"tlsCertPath,omitempty"`
	TLSKeyPath      string `json:"tlsKeyPath,omitempty"`
	// CustomEndpoints is the operator-supplied URL list. JSON shape
	// is the raw []string for programmatic clients (curl-driven
	// config). The settings template renders via the sibling
	// CustomEndpointsText field (joined with "\n") so the textarea
	// input round-trips cleanly through form-encoding.
	CustomEndpoints []string `json:"customEndpoints,omitempty"`
	// CustomEndpointsText is the newline-joined form of
	// CustomEndpoints, populated server-side for template
	// consumption. Not part of the public JSON contract — emitted
	// with `omitempty` so curl callers don't see a redundant field
	// when the slice is empty. Template-only sibling; programmatic
	// PATCH consumers send `customEndpoints` (array form) which
	// the patch handler accepts directly.
	CustomEndpointsText string `json:"customEndpointsText,omitempty"`
	// Phase C update settings — auto-install opt-in + cadence +
	// quiet-hours window. All optional in the YAML and on the wire.
	UpdateAutoInstall        bool   `json:"updateAutoInstall"`
	UpdateQuietHours         string `json:"updateQuietHours,omitempty"`
	UpdateCheckIntervalHours int    `json:"updateCheckIntervalHours,omitempty"`
	// UpdateCheckEnabled is update.checkEnabled RESOLVED (absent is on):
	// whether the bridge checks for updates and installs a new release
	// (backlog B761).
	UpdateCheckEnabled bool `json:"updateCheckEnabled"`
	// v1.2 Upscale settings — operator opt-in flag for the
	// offline PCM-upscaling feature. Disabled by default per
	// the bridge.yaml schema; flipping this here writes the
	// config back to disk and surfaces a "restart required"
	// banner on the response so the operator knows to bounce
	// `bridge serve` for the long-lived transcode.Pool to
	// instantiate (or shut down).
	UpscaleEnabled bool `json:"upscaleEnabled"`
	// Audio analysis opt-in (waveform sidecars for the iOS scrubber).
	// Same restart-required contract as upscale. Shares the sox-missing
	// warning fields above (both features decode through sox).
	AnalysisEnabled bool `json:"analysisEnabled"`
	// Smart-playlist generation (the iOS Home tab's mixes): on by default
	// since 0.2.0, and live, not restart-bound: the route, the health flag
	// and the daily regenerator all read the running config
	// (cmd/bridge/main.go).
	SmartPlaylistsEnabled bool `json:"smartPlaylistsEnabled"`
	// OptimizeEnabled is the RESOLVED CarPlay-optimize gate
	// (cfg.Upscale.EffectiveOptimizeEnabled() — YAML nil defaults to
	// true; only active while UpscaleEnabled). Restart-required: the
	// optimize eligibility closures + the /v1/health advertisement are
	// resolved once at `bridge serve` startup.
	OptimizeEnabled bool `json:"optimizeEnabled"`

	// AutoOptimizeEnabled is the CarPlay variant PRE-GENERATION gate
	// (`upscale.autoOptimize.enabled`). Distinct from OptimizeEnabled,
	// which gates whether the optimize KIND exists at all: this one only
	// says whether the bridge builds those variants ahead of a request.
	// Hot-applying — the sweeper reads the flag live — so a flip does
	// NOT set restartRequired.
	AutoOptimizeEnabled bool `json:"autoOptimizeEnabled"`

	// DSDRenderEnabled is the DSD → PCM rendition gate
	// (`upscale.dsdRender.enabled`): DSD sources join the optimize kind
	// (the compact `optimized-dsd-*` tier, and therefore the pre-generation
	// sweep) and the `pcm` kind exists. Hot-applying — every DSD gate reads
	// the caps live — so a flip does NOT set restartRequired; whether
	// anything RENDERS depends on ffmpeg carrying the dsd_* decoders,
	// which the PATCH report's reason and the two fields below say.
	DSDRenderEnabled bool `json:"dsdRenderEnabled"`
	// DSDRenderFFmpegOK is the doctor's toolchain verdict for the
	// renditions (ffmpeg on PATH with all four dsd_* decoders); nil when
	// the verdict isn't wired (test harnesses).
	DSDRenderFFmpegOK *bool `json:"dsdRenderFFmpegOK,omitempty"`
	// DSDRenderFFmpegMissing / DSDRenderFFmpegHint are the template-only
	// conveniences (the UpscaleSoxMissing shape): true iff the verdict is
	// wired AND negative, with the bounded reason to show under the switch.
	DSDRenderFFmpegMissing bool   `json:"-"`
	DSDRenderFFmpegHint    string `json:"-"`

	// UploadEnabled gates the console's file-upload surface. Default OFF —
	// it is an open WRITE endpoint, so it holds the same line as every other
	// feature that commits an operator to something. Deleting content is a
	// SEPARATE gate (library.allowDelete): enabling an additive feature must
	// never silently enable a destructive one.
	UploadEnabled bool `json:"uploadEnabled"`

	// AllowDelete gates removing library content from the console. Its OWN
	// gate, never folded into uploadEnabled. Deleting moves files into
	// <root>/.bridge-trash rather than unlinking, so it is recoverable for
	// library.trashTtlSeconds — but it does NOT free space until purged.
	AllowDelete bool `json:"allowDelete"`
	// AutoOptimizeMaxPerSweep / AutoOptimizeMinFreeBytes are the RESOLVED
	// effective values (zero YAML → the package defaults), so the UI
	// shows what the sweeper will actually do rather than a blank.
	AutoOptimizeMaxPerSweep  int   `json:"autoOptimizeMaxPerSweep"`
	AutoOptimizeMinFreeBytes int64 `json:"autoOptimizeMinFreeBytes"`
	// LibraryWatchEnabled is the fsnotify instant-update watcher opt-in
	// (cfg.LibraryWatch.Enabled, default false). Restart-required: the
	// watcher goroutine is spawned once at `bridge serve` startup.
	LibraryWatchEnabled bool `json:"libraryWatchEnabled"`
	// CloudCopyEnabled is cloudCopy.enabled (backlog B2023).
	// Restart-required: serve starts the sign-in to 1-bit Cloud, or none, once.
	CloudCopyEnabled bool `json:"cloudCopyEnabled"`
	// CloudCopy is what the Settings page says beside that switch, for its
	// template alone.
	CloudCopy cloudCopyRow `json:"-"`
	// EnrichEnabled and EnrichDeezerEnabled are enrich.enabled and
	// enrich.deezerEnabled, RESOLVED (absent is on), as the live config
	// holds them, an environment value at the last start included (backlog
	// B617). Live.
	EnrichEnabled       bool `json:"enrichEnabled"`
	EnrichDeezerEnabled bool `json:"enrichDeezerEnabled"`
	// Enrich upstream base-URL overrides (from the `enrich` config block).
	// Empty = public MusicBrainz / Cover Art Archive defaults; point both at
	// a self-hosted Atlas mirror to keep those two lookups on-network. Live.
	EnrichMusicBrainzBaseURL string `json:"enrichMusicBrainzBaseURL"`
	EnrichCoverArtBaseURL    string `json:"enrichCoverArtBaseURL"`
	// AtlasEnabled is the rich-tier Atlas metadata opt-in (bios / descriptions
	// / genres via the app ferry — distinct from the Enrich base URLs above,
	// which are the artwork + MusicBrainz source). Restart-required.
	AtlasEnabled bool `json:"atlasEnabled"`
	// AtlasLyricsEnabled is the network lyrics tier's opt-in. Rides the same
	// harvest credential as the bios, so it is inert without AtlasEnabled and
	// the harvest — which the save reports as a reason rather than silently.
	AtlasLyricsEnabled bool `json:"atlasLyricsEnabled"`
	// Acoustic-fingerprint opt-in (fpcalc → AcoustID fallback for tracks no
	// text match can fix). Restart-required: the sweeper goroutine and its
	// fpcalc/key precheck run once at `bridge serve` startup.
	FingerprintEnabled bool `json:"fingerprintEnabled"`
	// FingerprintKeySet reports whether an AcoustID key is on file
	// (bridge.yaml or the ACOUSTID_API_KEY env var, via ResolvedAPIKey)
	// WITHOUT echoing it — the key is a credential and never travels back
	// out on this surface.
	FingerprintKeySet bool `json:"fingerprintKeySet"`
	// FingerprintUserKeySet reports the same of the AcoustID user key
	// (ACOUSTID_USER_KEY, ResolvedUserKey), and never the key either.
	FingerprintUserKeySet bool `json:"fingerprintUserKeySet"`
	// DuplicatesFilter is the RESOLVED duplicates.filter policy
	// (highest-quality | same-format | off; empty config resolves to the
	// default). Hot-applied — a PATCH re-runs the stamping pass via
	// Deps.TriggerDuplicatesPass instead of requiring a restart.
	DuplicatesFilter string `json:"duplicatesFilter"`
	// EnrichSource / EnrichAtlasURL are template-only conveniences for the
	// Settings → Enrichment tab's source picker, DERIVED from the two base
	// URLs above by deriveEnrichSource (the URLs stay the single source of
	// truth — there is no separate `enrich.source` config field, so an
	// existing Atlas-pointed bridge.yaml auto-detects as "atlas" with zero
	// migration). `json:"-"` keeps the JSON API surface clean: programmatic
	// PATCH consumers keep sending the raw base URLs. Same pattern as
	// UpscaleSoxMissing.
	EnrichSource   string `json:"-"`
	EnrichAtlasURL string `json:"-"`
	// PR 4: tailscale + mDNS posture.
	// TailscaleMode mirrors cfg.Tailscale.EffectiveMode (one of
	// "cli", "tsnet", "disabled"). IsPublic flags the
	// deployment posture so the UI can show a "default disabled
	// in public mode" caption without re-querying.
	TailscaleMode string `json:"tailscaleMode"`
	// TailscaleUploadDiagnosticLogs is tailscale.uploadDiagnosticLogs:
	// whether the embedded node (tsnet mode) may upload Tailscale's
	// diagnostic logs. Off unless the config says true (backlog B749).
	TailscaleUploadDiagnosticLogs bool `json:"tailscaleUploadDiagnosticLogs"`
	// MDNSEnabled reflects EffectiveMDNSEnabled — the resolved
	// posture-aware value, not the raw pointer. Loopback
	// defaults true; public defaults false. Validate refuses
	// the public+true combination.
	MDNSEnabled bool `json:"mdnsEnabled"`
	// IsPublic surfaces cfg.IsPublic() so the Settings UI can
	// gate mDNS / Tailscale controls (e.g. hide the mDNS
	// checkbox in public mode — Validate would refuse an
	// enabled toggle anyway).
	IsPublic bool `json:"isPublic"`
	// DLNAEnabled is the persisted cfg.DLNA.Enabled flag — the
	// operator opt-in for the UPnP/DLNA server. Restart-required
	// to take effect (the listener + SSDP advertisers are wired
	// at startup, same as upscaleEnabled).
	DLNAEnabled bool `json:"dlnaEnabled"`
	// DLNAListenAddress is the resolved TCP bind for the DLNA
	// HTTP server (default :7790), shown next to the toggle.
	DLNAListenAddress string `json:"dlnaListenAddress,omitempty"`
	// DLNABlockedByPublic is true when the deployment is in public
	// mode, where ShouldEnableDLNA force-disables the feature
	// regardless of the toggle (SSDP multicast has no meaning on a
	// public VPS). The UI shows a "not applicable in public mode"
	// caption so the operator isn't misled by a toggle that won't
	// take effect.
	DLNABlockedByPublic bool `json:"dlnaBlockedByPublic"`
	// UpscaleSoxAvailable reports whether `sox` is on PATH so
	// the Settings UI can warn the operator before they
	// enable the feature against a host that can't actually
	// run it. Computed at request time via PrecheckSox; nil
	// when the precheck hasn't been wired into the admin
	// dependencies (test harnesses).
	UpscaleSoxAvailable *bool `json:"upscaleSoxAvailable,omitempty"`
	// UpscaleSoxMissing is the template-only convenience
	// boolean (true iff the precheck succeeded AND sox was
	// reported unavailable). Lets the Settings template
	// avoid a custom `deref` helper that html/template
	// doesn't ship with. `json:"-"` keeps the JSON API
	// surface clean — PATCH consumers care about the
	// tri-state via UpscaleSoxAvailable.
	UpscaleSoxMissing bool `json:"-"`
	// UpscaleSoxInstallHint is the OS-appropriate package-
	// manager one-liner for installing sox. Computed
	// server-side via the bridge's runtime.GOOS so the
	// operator viewing the admin UI from any browser sees
	// the hint relevant to the BRIDGE host (where sox
	// needs to be installed), not the browser host.
	// Multi-line strings work via the template's `pre`
	// rendering. Empty when sox is already available.
	UpscaleSoxInstallHint string `json:"-"`
	// UpscaleSoxHasFLAC reports whether the host sox build has FLAC
	// support. The bridge forces `-t flac` for every conversion, so a
	// sox WITHOUT FLAC passes the availability check but fails every
	// job at runtime. nil when not wired OR `sox --help` couldn't be
	// parsed (conservative — the UI doesn't assert a guess). Admin-only;
	// deliberately NOT on the public /v1/upscale/stats wire.
	UpscaleSoxHasFLAC *bool `json:"upscaleSoxHasFLAC,omitempty"`
	// UpscaleSoxFLACMissing is the template-only convenience boolean:
	// sox IS present but lacks FLAC (so the tile shows the format-fix
	// hint instead of the install hint). json:"-" keeps the JSON API's
	// FLAC signal on the UpscaleSoxHasFLAC tri-state.
	UpscaleSoxFLACMissing bool `json:"-"`
	// UpscaleSoxFormatHint is the OS-appropriate "reinstall sox with
	// FLAC" one-liner (runtime.GOOS resolves on the bridge host).
	// Empty unless UpscaleSoxFLACMissing. Template-only.
	UpscaleSoxFormatHint string `json:"-"`
	// UpscaleStoragePath is the absolute on-disk directory the
	// long-lived transcode pool writes converted sidecar files
	// to. Surfaced to the operator on the Settings → Audio tab
	// AND the Library Inspector drawer so "where did my variants
	// land?" is answerable without an SSH session. Always
	// `<DataDir>/transcoded` today (see
	// `transcode.OutputDirFor`); a future operator-controlled
	// path would update this field, the runtime wiring, and
	// `bridge upscale --gc`'s walker together.
	UpscaleStoragePath string `json:"upscaleStoragePath,omitempty"`
	// IsSupervised reports whether the current bridge process is
	// running under launchd / systemd / Windows SCM — i.e.
	// whether `os.Exit(0)` will trigger an automatic relaunch.
	// The Settings page's "Restart now" button reads this to
	// pick honest button text and confirm wording: an
	// unsupervised bridge is told it's a STOP, not a restart.
	// Pre-fix the confirm dialog claimed the page would become
	// unreachable "until the service manager relaunches it"
	// even when there was no service manager — the lie this
	// field exists to retire. Always emitted (no `omitempty`)
	// so the JS doesn't have to disambiguate "field absent"
	// from "supervisor unknown" — false IS the supervisor-
	// unknown answer.
	IsSupervised bool `json:"isSupervised"`

	// Update carries the live update STATUS — current/latest version,
	// availability, rollback — as distinct from the update SETTINGS
	// above. It moved here with the Updates panel, which left Stats
	// because it is an action surface (Check / Install / Roll back),
	// not a metric, and because its IsSupervised caveat only makes
	// sense next to the auto-install toggle it qualifies.
	//
	// ManagedSettings names the fields a control plane owns on this
	// bridge. The console hides them and the PATCH refuses them; a
	// self-hosted install has none and the field is omitted.
	//
	// This is the EFFECTIVE set — deployment.managedSettings plus the
	// fields the declared managedControls own, because a control that
	// gates a route must also own the settings field that performs the
	// same action. The console must be told the wide set or it renders a
	// field, submits it, and the PATCH is refused whole.
	ManagedSettings []string `json:"managedSettings,omitempty"`

	// ManagedControls names the operator ACTIONS that control plane
	// owns — the buttons, as against the fields above. Same contract:
	// the console does not offer them and the endpoint refuses them.
	ManagedControls []string `json:"managedControls,omitempty"`

	// RestartManaged / UpdatesManaged are ManagedControls, read for
	// the template, which has no membership test. Template-only, so
	// they stay off the wire: the list above is the wire form and two
	// spellings of one fact on one payload is how they drift apart.
	RestartManaged bool `json:"-"`
	UpdatesManaged bool `json:"-"`

	// Populated by the page handler, not settingsResponseFromConfig:
	// it is runtime state from the updater, not config.
	Update *UpdateStatus `json:"update,omitempty"`
	// Backup tile data — moved from the dashboard envelope so the
	// Settings page's new Backups tab can render the operator-facing
	// retention copy without a second handler round trip. The
	// dashboard no longer surfaces this section.
	BackupIntervalHours int `json:"backupIntervalHours,omitempty"`
	BackupKeep          int `json:"backupKeep,omitempty"`

	// Retention windows for the two tables that grow without a bound.
	//
	// No omitempty on either: 0 is the DEFAULT and the recommended
	// setting ("keep everything"), so dropping it from the payload would
	// make the field indistinguishable from one the server does not
	// support -- and the control that renders it would come up blank.
	// This is the same trap the pointer-typed limits fields exist for,
	// one level out.
	RetentionPlaybackHistoryDays    int `json:"retentionPlaybackHistoryDays"`
	RetentionDeviceRegistrationDays int `json:"retentionDeviceRegistrationDays"`
}

// --- GET /api/stats ---

func (s *Server) apiStats(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.getStatsSnapshot(r.Context()))
}

// snapshotDBTimeout bounds the best-effort DB reads behind the dashboard
// stats / upscale / analysis SSE snapshots. These run from the
// per-connection SSE publisher (stats + composition via a
// context.Background(); the payloads are best-effort, not user-
// cancellable), so without a deadline a wedged read — SQLite lock
// contention past busy_timeout, a stalled volume — would block that
// publisher goroutine indefinitely and the connection couldn't even
// observe its own client-disconnect / shutdown until the read returned.
// modernc.org/sqlite honours context cancellation, so the deadline
// actually interrupts the query. 2s is far above the normal time for
// these COUNT / small-GROUP-BY reads, so a fire signals a genuine stall
// rather than a slow-but-valid query. (The heavier full-table
// composition scan gets its own, generous ceiling — see
// compositionDBTimeout.)
const snapshotDBTimeout = 2 * time.Second

// maxFingerprintKeyLen bounds each AcoustID key accepted by the settings
// PATCH. Real keys are ~10-char tokens; the cap only rejects
// obviously-wrong pastes (a URL, a whole config file) with a clear 400
// instead of persisting garbage the sweeper would then fail with.
const maxFingerprintKeyLen = 128

// statsDBPart is the DB-derived subset of statsResponse, cached as a unit
// so a transient SQL error or snapshotDBTimeout during a tick serves the
// last good numbers instead of zeroing the dashboard tiles. Pre-fix the
// reads zeroed silently on error; this just makes the degrade graceful,
// the same way getCompositionSnapshot already serves its last-good
// composition on a FormatDistribution error.
type statsDBPart struct {
	tracks          int
	upscaledTracks  int
	optimizedTracks int
	variantFiles    int
	variantBytes    int64
	upnpRouted      int
	unreadable      int
}

// readStatsDBPart runs the four best-effort stats DB reads under ctx and
// returns them as a unit. Returns the FIRST error encountered (with a
// zero part) so the caller falls back to the cached last-good values as
// a whole rather than mixing a fresh field with stale siblings.
//
// The total track count comes from rollup.TrackCount: the global
// RollupByPrefix("") fast path runs `SELECT COUNT(*) FROM tracks` —
// byte-for-byte what CountTracks runs — so a separate CountTracks call
// would be a redundant 4th round-trip AND open a divergence window
// between the two queries under concurrent writes. One query keeps the
// total + variant rollup consistent. (Gemini on PR #443.)
func (s *Server) readStatsDBPart(ctx context.Context) (statsDBPart, error) {
	var p statsDBPart
	if h := s.testStatsRead; h != nil {
		if err := h(ctx); err != nil {
			return statsDBPart{}, err
		}
	}
	rollup, err := s.deps.Manifest.RollupByPrefix(ctx, "")
	if err != nil {
		return statsDBPart{}, fmt.Errorf("library rollup: %w", err)
	}
	byKind, err := s.deps.Manifest.VariantStatsByKind(ctx)
	if err != nil {
		return statsDBPart{}, fmt.Errorf("variant stats by kind: %w", err)
	}
	upnpRouted, err := s.deps.Manifest.CountUPnPRoutingTotal(ctx)
	if err != nil {
		return statsDBPart{}, fmt.Errorf("upnp routing count: %w", err)
	}
	// Indexed (v46's partial index over analysis_fail_count), so this stays
	// a handful of index entries rather than the full `tracks` scan that
	// pulled the diagnostics block behind a TTL.
	unreadable, err := s.deps.Manifest.CountUnreadableTracks(ctx)
	if err != nil {
		return statsDBPart{}, fmt.Errorf("unreadable track count: %w", err)
	}
	for _, st := range byKind {
		p.variantFiles += st.Files
		p.variantBytes += st.Bytes
	}
	p.tracks = rollup.TrackCount
	p.upscaledTracks = rollup.UpscaledTrackCount
	p.optimizedTracks = rollup.OptimizedTrackCount
	p.upnpRouted = upnpRouted
	p.unreadable = unreadable.Recorded
	return p, nil
}

// getStatsSnapshot is the shared builder for the dashboard stats
// payload. Used by both the REST handler (apiStats) and the SSE
// handler (apiEvents). Cheap reads only — no DB writes, no external
// network. Suitable for sub-second polling. The DB reads wait on ctx, the
// request's (an event stream's ends at its socket's retirement and at the
// shutdown, backlog B989), bounded by snapshotDBTimeout, and degrade to the
// last-good statsDBPart on error/timeout so a tick during lock contention
// doesn't flash zeros.
func (s *Server) getStatsSnapshot(ctx context.Context) statsResponse {
	cfg := s.deps.CfgHolder.Load()
	now := time.Now().UTC()

	// Bounded as well as the request's, so a wedged read cannot hold the
	// stream that waits for it longer than the read's own bound.
	ctx, cancel := context.WithTimeout(ctx, snapshotDBTimeout)
	defer cancel()
	part, err := s.readStatsDBPart(ctx)
	s.statsMu.Lock()
	if err != nil {
		logger.Warn("stats: db read degraded, serving last-good",
			"err", err, "haveCache", s.statsDBValid)
		if s.statsDBValid {
			part = s.statsDB
		}
	} else {
		s.statsDB = part
		s.statsDBValid = true
	}
	s.statsMu.Unlock()

	return statsResponse{
		LibraryName:         cfg.LibraryName,
		ProtocolVersion:     version.ProtocolVersion,
		ServerVersion:       version.ServerVersion,
		UptimeSec:           int64(now.Sub(s.deps.StartedAt).Seconds()),
		TracksIndexed:       part.tracks,
		IsScanning:          s.deps.Scanner.IsScanning(),
		ScanProgress:        s.deps.Scanner.ScanProgress(),
		LastFullScan:        zeroTime(s.deps.Scanner.LastFullScan()),
		TracksWithUpscaled:  part.upscaledTracks,
		TracksWithOptimized: part.optimizedTracks,
		VariantFiles:        part.variantFiles,
		VariantBytes:        part.variantBytes,
		TracksUnreadable:    part.unreadable,
		Fingerprint:         s.deps.Fingerprint,
		DeviceCount:         len(s.deps.Auth.List()),
		ListenAddress:       cfg.ListenAddress,
		AdminAddress:        cfg.AdminAddress,
	}
}

// getStatsSSESnapshot returns the same payload as getStatsSnapshot
// but with UptimeSec zeroed. The SSE handler diffs serialised JSON
// frame-to-frame and only emits on change; UptimeSec increments
// every second and would otherwise force a frame on every tick,
// defeating the diff optimisation.
//
// Nothing in the console reads it: the one uptime an operator sees is
// the Diagnostics panel's, painted from `/api/diagnostics`. This
// docblock said it was server-rendered from StartedAt via the Go
// template, which was true until #948 removed StartedAt from this
// payload as a field with no reader. `UptimeSec` itself stays because
// `bridge status` prints it off the non-SSE form.
func (s *Server) getStatsSSESnapshot(ctx context.Context) statsResponse {
	snap := s.getStatsSnapshot(ctx)
	snap.UptimeSec = 0
	return snap
}

// --- library composition (master-quality breakdown) ---

// compositionBar is one labelled segment of a distribution bar — a
// sampling-density tier, a DSD tier, or a codec. Admin-local wire DTO.
type compositionBar struct {
	Label string `json:"label"`
	Count int    `json:"count"`
}

// compositionResponse is the dashboard "Library composition" master-
// quality breakdown: three distribution bars over the same track set.
// PCM + DSD partition the library (every track is in exactly one), so
// sum(PCM)+sum(DSD)==Total; Codecs is an orthogonal view that also sums
// to Total. Emitted on the SSE `composition` event, consumed by app.js
// applyComposition. Only non-zero buckets, in deterministic order, so
// the SSE byte-diff stays stable across idle ticks.
type compositionResponse struct {
	Total  int              `json:"total"`
	PCM    []compositionBar `json:"pcm"`
	DSD    []compositionBar `json:"dsd"`
	Codecs []compositionBar `json:"codecs"`
	// WavPackAPE is how many indexed tracks are WavPack or Monkey's Audio
	// files, by the path as the client format gate reads it
	// (manifest.Store.CountGatedFormatTracks, backlog B489): served as they
	// are to an app that says it plays them and to no other, which
	// applyComposition says beside the codec bar, hidden at zero.
	WavPackAPE int `json:"wavpackApe"`
}

// pcmTierOrder / dsdTierOrder fix the display + wire order of the PCM
// sampling-density and DSD-rate tiers (deterministic SSE diff).
var (
	pcmTierOrder = []string{"44.1–48 kHz", "88.2–96 kHz", "176.4–192 kHz", "≥352.8 kHz (DXD)", "32-bit PCM", "Unknown"}
	dsdTierOrder = []string{"DSD64", "DSD128", "DSD256", "DSD512", "DSD (other)"}
)

// pcmTier classifies a non-DSD track by sampling density. Labels are
// rate-honest (no bit-depth claim a merged bucket could contradict);
// 32-bit PCM is called out separately and an unparseable rate lands in
// "Unknown" so the bars still reconcile to the library total.
func pcmTier(rate, bits int) string {
	switch {
	case rate <= 0:
		return "Unknown"
	case bits >= 32:
		return "32-bit PCM"
	case rate <= 48000:
		return "44.1–48 kHz"
	case rate <= 96000:
		return "88.2–96 kHz"
	case rate <= 192000:
		return "176.4–192 kHz"
	default:
		return "≥352.8 kHz (DXD)"
	}
}

// dsdTier classifies a DSD track by modulation rate. `>=` thresholds
// (not exact equality) tolerate minor rate variance and keep ordering.
func dsdTier(rate int) string {
	switch {
	case rate >= 22579200:
		return "DSD512"
	case rate >= 11289600:
		return "DSD256"
	case rate >= 5644800:
		return "DSD128"
	case rate >= 2822400:
		return "DSD64"
	default:
		return "DSD (other)"
	}
}

// buildComposition buckets raw FormatDistribution groups into the three
// distribution bars. Pure + deterministic (fixed tier order; codecs by
// count desc then label asc) so identical inputs marshal to byte-
// identical JSON for the SSE diff.
func buildComposition(groups []manifest.FormatGroup) compositionResponse {
	pcm := map[string]int{}
	dsd := map[string]int{}
	codecs := map[string]int{}
	total := 0
	for _, g := range groups {
		total += g.Count
		label := g.Codec
		if label == "" {
			label = "Unknown"
		}
		codecs[label] += g.Count
		if g.IsDSD {
			dsd[dsdTier(g.SampleRate)] += g.Count
			continue
		}
		pcm[pcmTier(g.SampleRate, g.BitsPerSample)] += g.Count
	}
	orderedBars := func(counts map[string]int, order []string) []compositionBar {
		bars := []compositionBar{}
		for _, label := range order {
			if n := counts[label]; n > 0 {
				bars = append(bars, compositionBar{Label: label, Count: n})
			}
		}
		return bars
	}
	codecBars := make([]compositionBar, 0, len(codecs))
	for label, n := range codecs {
		codecBars = append(codecBars, compositionBar{Label: label, Count: n})
	}
	slices.SortFunc(codecBars, func(a, b compositionBar) int {
		if a.Count != b.Count {
			return b.Count - a.Count // count desc
		}
		return strings.Compare(a.Label, b.Label) // label asc — deterministic tie-break
	})
	return compositionResponse{
		Total:  total,
		PCM:    orderedBars(pcm, pcmTierOrder),
		DSD:    orderedBars(dsd, dsdTierOrder),
		Codecs: codecBars,
	}
}

// compositionCacheTTL bounds how long a bucketed composition snapshot is
// reused before FormatDistribution is re-scanned. Format only changes
// after a scan, so 60s is generous and keeps the full-table json_extract
// off the SSE hot path.
const compositionCacheTTL = 60 * time.Second

// compositionDBTimeout is a deliberately generous ceiling on the
// full-table FormatDistribution scan — a hang-breaker, NOT a perf gate.
// Unlike the small stats reads (snapshotDBTimeout = 2s), this scan can
// legitimately take several seconds on a large library, so a tight
// timeout would false-trip and the composition tile would never
// populate. SQLite's 5s busy_timeout already bounds lock contention
// (the read errors and we serve last-good); this only breaks a
// pathological I/O hang that would otherwise wedge the singleflight
// leader — and every caller queued behind it — forever.
const compositionDBTimeout = 60 * time.Second

// getCompositionSnapshot returns the cached master-quality breakdown,
// recomputing via a full-table json_extract scan only when the cache is
// older than compositionCacheTTL. The recompute is single-flighted so N
// SSE connections hitting the 30s tick (or initial-emit) after expiry
// collapse to ONE scan, not N concurrent ones. Best-effort: a SQL error
// serves the last good snapshot rather than failing the tile.
//
// The caller waits on its own ctx (backlog B989, I11): an event stream's
// request context, which a home-network socket's retirement cancels, so a
// stream waiting here returns at the cancellation. The flight itself is
// shared and keeps its own bound, compositionDBTimeout, for the callers
// still waiting on it. ok is false when ctx ended before the snapshot came.
func (s *Server) getCompositionSnapshot(ctx context.Context) (compositionResponse, bool) {
	if s.deps.Manifest == nil {
		return compositionResponse{}, true
	}
	s.compositionMu.Lock()
	if !s.compositionAt.IsZero() && time.Since(s.compositionAt) < compositionCacheTTL {
		snap := s.composition
		s.compositionMu.Unlock()
		return snap, true
	}
	s.compositionMu.Unlock()
	hold := s.testCompositionFlight
	ch := s.compositionSF.DoChan("composition", func() (any, error) {
		if hold != nil {
			hold()
		}
		// Re-check under the flight: a prior flight may have refreshed
		// the cache while this caller was queued behind Do.
		s.compositionMu.Lock()
		if !s.compositionAt.IsZero() && time.Since(s.compositionAt) < compositionCacheTTL {
			snap := s.composition
			s.compositionMu.Unlock()
			return snap, nil
		}
		s.compositionMu.Unlock()
		fctx, cancel := context.WithTimeout(context.Background(), compositionDBTimeout)
		defer cancel()
		groups, err := s.deps.Manifest.FormatDistribution(fctx)
		if err != nil {
			logger.Warn("composition: format distribution", "err", err)
			s.compositionMu.Lock()
			snap := s.composition // last good (possibly zero)
			s.compositionMu.Unlock()
			return snap, nil
		}
		snap := buildComposition(groups)
		gated, err := s.deps.Manifest.CountGatedFormatTracks(fctx)
		if err != nil {
			// The count belongs to the snapshot it is computed with, so
			// a failed count serves the last good snapshot whole, as a
			// failed distribution does.
			logger.Warn("composition: gated-format count", "err", err)
			s.compositionMu.Lock()
			last := s.composition
			s.compositionMu.Unlock()
			return last, nil
		}
		snap.WavPackAPE = gated
		s.compositionMu.Lock()
		s.composition = snap
		s.compositionAt = time.Now()
		s.compositionMu.Unlock()
		return snap, nil
	})
	select {
	case res := <-ch:
		if snap, ok := res.Val.(compositionResponse); ok {
			return snap, true
		}
		return compositionResponse{}, true
	case <-ctx.Done():
		return compositionResponse{}, false
	}
}

// --- library sources (dashboard filesystem-vs-UPnP breakdown) ---

// sourceServerRow is one UPnP upstream in the dashboard "Sources"
// breakdown. Admin-local wire DTO (consumed by app.js applySources).
// RoutedTracks is budget-capped in getSourcesSnapshot so the rendered rows
// always reconcile to Total even during a transient cross-read skew.
// Online is only meaningful when Monitored: a manual-URL-only upstream has
// no SSDP presence to watch, so it's badged "manual", not a false "offline".
type sourceServerRow struct {
	Name string `json:"name"`
	// SourceID is the facet id the sidebar's UPnP rows link to, so the
	// live dot updates can match on identity rather than on the
	// operator-editable display name. Empty for a row whose stable key
	// the provider did not report.
	SourceID     string `json:"sourceId,omitempty"`
	RoutedTracks int    `json:"routedTracks"`
	Online       bool   `json:"online"`
	Monitored    bool   `json:"monitored"`
}

// sourcesResponse is the dashboard "Sources" panel payload: filesystem
// (on-this-bridge) vs per-UPnP-upstream track provenance. Filesystem +
// RoutedTotal == Total, and the per-server rows + orphan remainder always
// reconcile to Total (see getSourcesSnapshot). Emitted on the SSE
// `sources` event. Cosmetic / admin-only — iOS and the v1 wire are
// unaffected (offline-upstream tracks stay in the manifest as today).
type sourcesResponse struct {
	Filesystem  int               `json:"filesystem"`
	RoutedTotal int               `json:"routedTotal"`
	Total       int               `json:"total"`
	UPnPEnabled bool              `json:"upnpEnabled"`
	Servers     []sourceServerRow `json:"servers"`
}

// trackSourceCounts returns the library total and the UPnP-routed total,
// preferring the in-memory stats cache (s.statsDB, populated by the stats
// path every 5s and first in the SSE initial-emit) so the slow-tick
// `sources` publish costs zero DB reads, and stays byte-consistent with
// the headline "Original tracks" card.
//
// The cold path — reachable only by a bare GET /api/sources on a freshly-
// started bridge before any stats read, since the SSE initial-emit runs
// publishStats before publishSources — runs the same readStatsDBPart the
// stats path uses (it holds the two counts we need), warms the cache for
// subsequent calls, and degrades to the last-good part on a read error. Its
// read waits on ctx, the request's, bounded by snapshotDBTimeout. It
// deliberately does NOT route through getStatsSnapshot: that also does a
// scanner-status read and an auth-store lock we don't need here (Gemini on
// PR #510). It used to name an os.Stat on the DB file as a third reason —
// #948 removed that when it dropped `dbBytes`, whose value /api/diagnostics
// already served. The decision is unchanged; the evidence for it had gone
// stale, which is the class #955 swept and this one outlived.
func (s *Server) trackSourceCounts(ctx context.Context) (total, routed int) {
	s.statsMu.Lock()
	warm := s.statsDBValid
	if warm {
		total, routed = s.statsDB.tracks, s.statsDB.upnpRouted
	}
	s.statsMu.Unlock()
	if warm {
		return total, routed
	}
	ctx, cancel := context.WithTimeout(ctx, snapshotDBTimeout)
	defer cancel()
	part, err := s.readStatsDBPart(ctx)
	s.statsMu.Lock()
	if err == nil {
		s.statsDB = part
		s.statsDBValid = true
	} else if s.statsDBValid {
		part = s.statsDB
	}
	s.statsMu.Unlock()
	return part.tracks, part.upnpRouted
}

// getSourcesSnapshot assembles the dashboard "Sources" breakdown from the
// cached track counts plus the per-server ConfiguredServers state.
// filesystem = total - routedTotal.
//
// COST: this is NOT query-free. trackSourceCounts() is cached, but
// ConfiguredServers issues one routed-track COUNT(*) per configured
// upstream. (This comment claimed "no new store query" until 2026-08-06;
// it was wrong, and it was the claim a reader would have trusted when
// deciding what cadence to call this at.) The caller's ctx is threaded
// through and additionally bounded by snapshotDBTimeout so a slow query
// can neither outlive a disconnected SSE client nor pin the publisher —
// the same treatment the sibling snapshots get.
//
// Reconciliation: the upnp_track_routing.source_path -> tracks.path FK
// makes routedTotal <= total in a consistent snapshot, so filesystem is
// >= 0; the clamp only guards the astronomically-rare sub-ms window
// between the two (non-atomic) cached reads. The per-server RoutedTracks
// come from a separate ConfiguredServers() read, so we distribute the
// clamped routedTotal as a running budget across the rows — in steady
// state the budget lands exactly on the real counts (no capping), but in a
// transient skew it keeps sum(rows) <= routedTotal so the rendered
// breakdown never over-sums. Any leftover budget is the orphan remainder
// (rows whose upstream was just removed, pre-reap) that app.js renders as
// "Other UPnP sources".
func (s *Server) getSourcesSnapshot(ctx context.Context) sourcesResponse {
	total, routed := s.trackSourceCounts(ctx)
	if routed > total {
		routed = total
	}
	resp := sourcesResponse{
		Filesystem:  total - routed,
		RoutedTotal: routed,
		Total:       total,
		Servers:     []sourceServerRow{},
	}
	if s.deps.UPnPUpstream != nil {
		resp.UPnPEnabled = true
		// defer, not a manual cancel() after the call: ConfiguredServers
		// can panic (it walks the config + hits the DB), and a skipped
		// cancel leaves this child registered on the SSE connection ctx —
		// which lives for the whole connection, so the entry would sit
		// there until the 2s deadline fired. Deferring is safe because
		// the only work left after the call is the pure in-memory budget
		// loop below and then the return; nothing here blocks, so the
		// context is not held meaningfully longer than the manual form.
		dbCtx, cancel := context.WithTimeout(ctx, snapshotDBTimeout)
		defer cancel()
		configured := s.deps.UPnPUpstream.ConfiguredServers(dbCtx)
		resp.Servers = make([]sourceServerRow, 0, len(configured))
		budget := routed
		for _, srv := range configured {
			n := srv.RoutedTracks
			if n < 0 {
				n = 0
			}
			if n > budget {
				n = budget
			}
			budget -= n
			row := sourceServerRow{
				Name:         srv.Name,
				RoutedTracks: n,
				Online:       srv.Discovered,
				Monitored:    srv.ConfiguredUDN != "",
			}
			if srv.StableKey != "" {
				row.SourceID = librarycat.SourceID(srv.StableKey)
			}
			resp.Servers = append(resp.Servers, row)
		}
	}
	return resp
}

// apiSources serves GET /api/sources — the REST twin of the SSE `sources`
// event, for curl / tests / debugging. Loopback + csrfGuard apply via the
// shared middleware chain (registered alongside /api/stats).
func (s *Server) apiSources(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.getSourcesSnapshot(r.Context()))
}

// --- enrichment progress (dashboard legibility) ---

// enrichmentResponse is the dashboard "Enrichment" card payload: the derived
// pending / matched / missing split + last-enriched time + a coarse ETA. All of
// it is derived from existing columns (no enrich_status column, no migration) —
// see manifest.Store.EnrichmentBreakdown. Emitted on the SSE `enrichment` event
// + served by GET /api/enrichment. Admin-local wire DTO.
type enrichmentResponse struct {
	Pending            int        `json:"pending"`
	Matched            int        `json:"matched"`
	Missing            int        `json:"missing"`
	LastEnrichedAt     *time.Time `json:"lastEnrichedAt,omitempty"`
	EtaSecondsEstimate int64      `json:"etaSecondsEstimate"`
	// Source labels which enrichment upstream this bridge queries —
	// "musicbrainz" / "atlas" / "custom", derived from the live config by
	// deriveEnrichSource. Config-derived and stable, so it never churns the
	// SSE byte-diff.
	Source string `json:"source,omitempty"`
	// Coverage stats for the rich-tier facets, each nil (omitted) when the
	// backing data source isn't wired: artist images need the
	// Deps.ArtistImages closure; bios/descriptions come from the
	// artist_atlas / release_atlas tables. All three ride the 60s
	// enrichment-meta cache (getEnrichmentMetaSnapshot).
	ArtistImages      *coverageCounts `json:"artistImages,omitempty"`
	ArtistBios        *coverageCounts `json:"artistBios,omitempty"`
	AlbumDescriptions *coverageCounts `json:"albumDescriptions,omitempty"`
	// Booklets reports PDF album booklets known available upstream vs
	// already cached on the bridge's disk. Nil (omitted) on bridges
	// without the booklet wiring or when none are available yet.
	Booklets *bookletCounts `json:"booklets,omitempty"`
	// Off, DeezerOff and HarvestActive are the switches the card's Retry
	// missing answers to (enrichmentState, backlog B617), config-derived
	// like Source: Off is enrich.enabled off, and the card says "Off" with
	// the switch's place where it would say what is queued; DeezerOff is
	// enrich.deezerEnabled off; HarvestActive is the Atlas harvest running.
	Off           bool `json:"off,omitempty"`
	DeezerOff     bool `json:"deezerOff,omitempty"`
	HarvestActive bool `json:"harvestActive,omitempty"`
}

// bookletCounts is the available/cached pair for the booklet stat row.
type bookletCounts struct {
	Available int `json:"available"`
	Cached    int `json:"cached"`
}

// coverageCounts is a have/missing pair for one enrichment facet
// (admin-local wire DTO — rendered as "N have · M missing" on the card).
type coverageCounts struct {
	Have    int `json:"have"`
	Missing int `json:"missing"`
}

// enrichmentMetaPart is the cached slow half of the enrichment card: the
// coverage stats whose recompute costs a full-table CTE + an os.ReadDir.
type enrichmentMetaPart struct {
	ArtistImages      *coverageCounts
	ArtistBios        *coverageCounts
	AlbumDescriptions *coverageCounts
	Booklets          *bookletCounts
}

// Enrichment ETA is a deliberately rough reassurance number, not a promise. The
// single-goroutine enricher pays the MusicBrainz pace (MBMinInterval, ~1.1s)
// once per ALBUM, then sibling tracks on that album hit the in-memory albumCache
// for free — so `pending * 1.1s` overshoots by ~the average tracks-per-album.
// Dividing by avgTracksPerAlbum lands the estimate in the right order of
// magnitude (a 50k fresh scan → ~1.5h, not the ~15h a per-track multiply shows).
// It still ignores CAA/iTunes/Deezer pacing, so treat it as a ballpark.
const (
	avgTracksPerAlbum = 10.0
	enrichPaceSeconds = 1.1
)

// enrichmentCacheTTL bounds how long an EnrichmentBreakdown snapshot is reused.
// Short enough to visibly watch the queue drain on the 30s SSE tick, long enough
// to keep the full-table json_extract scan off the hot path (and to collapse N
// open tabs to one scan via the singleflight).
const enrichmentCacheTTL = 15 * time.Second

// enrichmentDBTimeout is a generous hang-breaker on the full-table scan, NOT a
// perf gate — same rationale as compositionDBTimeout. The matched/missing split
// is a full-table json_extract that legitimately takes seconds on a large
// library, so a tight timeout would false-trip and the card would never
// populate. The read holds no s.mu (WAL concurrent-reader), so it can't stall a
// writer regardless; this only breaks a pathological I/O hang that would
// otherwise wedge the singleflight leader and everyone queued behind it.
const enrichmentDBTimeout = 60 * time.Second

// getEnrichmentSnapshot composes the full enrichment-card payload: the
// 15s-cached pending/matched/missing breakdown, the config-derived source
// label, and the 60s-cached coverage stats. Every input is cached, so the
// marshalled bytes only change when data changes — SSE diff-suppression
// stays stable.
func (s *Server) getEnrichmentSnapshot() enrichmentResponse {
	snap, _ := s.getEnrichmentSnapshotCtx(context.Background())
	return snap
}

// getEnrichmentSnapshotCtx is getEnrichmentSnapshot for a caller that waits
// on its own ctx (backlog B989, I11): each flight it waits for is waited
// for on ctx, and ok is false when ctx ended first.
func (s *Server) getEnrichmentSnapshotCtx(ctx context.Context) (enrichmentResponse, bool) {
	part, ok := s.getEnrichmentBreakdownPart(ctx)
	if !ok {
		return enrichmentResponse{}, false
	}
	return s.decorateEnrichment(ctx, part)
}

// freshEnrichmentSnapshot reads the breakdown DIRECTLY, bypassing both the TTL
// cache and the singleflight group.
//
// Used only by the retry ack, which must reflect the reset it just performed.
// Invalidating the cache is not sufficient on its own: if an SSE tick had
// already entered the singleflight before the reset landed, a cached-path read
// would JOIN that in-flight call and be handed its pre-reset numbers — the very
// staleness the ack exists to avoid. `Forget` would not close it either, since
// the older flight still writes the cache when it finishes.
//
// Going direct is affordable precisely here: the retry is rate-guarded to once
// per enrichRetryMinInterval, so this cannot become a scan storm the way an
// uncached SSE path would. The caller still invalidates the cache so the next
// tick recomputes rather than serving the pre-reset entry.
//
// It deliberately does NOT write the cache. A concurrent stale flight may still
// store its result afterwards, which would silently undo the write; leaving the
// cache alone means the worst case is one stale entry that expires in
// enrichmentCacheTTL — comfortably before the 30s tick that would read it.
func (s *Server) freshEnrichmentSnapshot(ctx context.Context) enrichmentResponse {
	if s.deps.Manifest == nil {
		return enrichmentResponse{}
	}
	pending, matched, missing, last, err := s.deps.Manifest.EnrichmentBreakdown(ctx)
	if err != nil {
		// Fall back to the cached path rather than handing the card zeroes.
		logger.Warn("enrichment: fresh breakdown", "err", err)
		return s.getEnrichmentSnapshot()
	}
	snap, _ := s.decorateEnrichment(ctx, enrichmentResponse{
		Pending:            pending,
		Matched:            matched,
		Missing:            missing,
		LastEnrichedAt:     last,
		EtaSecondsEstimate: int64(math.Round((float64(pending) / avgTracksPerAlbum) * enrichPaceSeconds)),
	})
	return snap
}

// decorateEnrichment fills the config-derived source label and the Atlas meta
// facets onto a breakdown. The meta facets keep their own 60s cache — the retry
// does not move them the way it moves pending/matched/missing.
func (s *Server) decorateEnrichment(ctx context.Context, snap enrichmentResponse) (enrichmentResponse, bool) {
	if cfg := s.deps.CfgHolder.Load(); cfg != nil {
		snap.Source, _ = deriveEnrichSource(cfg.Enrich.MusicBrainzBaseURL, cfg.Enrich.CoverArtBaseURL)
		st := enrichmentStateOf(cfg)
		snap.Off, snap.DeezerOff, snap.HarvestActive = !st.on, !st.deezerOn, st.harvestActive
	}
	meta, ok := s.getEnrichmentMetaSnapshot(ctx)
	if !ok {
		return enrichmentResponse{}, false
	}
	snap.ArtistImages = meta.ArtistImages
	snap.ArtistBios = meta.ArtistBios
	snap.AlbumDescriptions = meta.AlbumDescriptions
	snap.Booklets = meta.Booklets
	return snap, true
}

// getEnrichmentBreakdownPart returns the cached enrichment breakdown, recomputing
// via a full-table scan only when the cache is older than enrichmentCacheTTL. The
// recompute is single-flighted so concurrent SSE ticks / initial-emits collapse
// to ONE scan. Best-effort: a SQL error serves the last good snapshot rather
// than failing the card. Mirrors getCompositionSnapshot, its caller's
// wait on its own ctx included (ok false when ctx ended first).
func (s *Server) getEnrichmentBreakdownPart(ctx context.Context) (enrichmentResponse, bool) {
	if s.deps.Manifest == nil {
		return enrichmentResponse{}, true
	}
	s.enrichmentMu.Lock()
	if !s.enrichmentAt.IsZero() && time.Since(s.enrichmentAt) < enrichmentCacheTTL {
		snap := s.enrichment
		s.enrichmentMu.Unlock()
		return snap, true
	}
	s.enrichmentMu.Unlock()
	ch := s.enrichmentSF.DoChan("enrichment", func() (any, error) {
		// Re-check under the flight: a prior flight may have refreshed the
		// cache while this caller was queued behind Do.
		s.enrichmentMu.Lock()
		if !s.enrichmentAt.IsZero() && time.Since(s.enrichmentAt) < enrichmentCacheTTL {
			snap := s.enrichment
			s.enrichmentMu.Unlock()
			return snap, nil
		}
		s.enrichmentMu.Unlock()
		fctx, cancel := context.WithTimeout(context.Background(), enrichmentDBTimeout)
		defer cancel()
		pending, matched, missing, last, err := s.deps.Manifest.EnrichmentBreakdown(fctx)
		if err != nil {
			logger.Warn("enrichment: breakdown", "err", err)
			s.enrichmentMu.Lock()
			snap := s.enrichment // last good (possibly zero)
			s.enrichmentMu.Unlock()
			return snap, nil
		}
		snap := enrichmentResponse{
			Pending:            pending,
			Matched:            matched,
			Missing:            missing,
			LastEnrichedAt:     last,
			EtaSecondsEstimate: int64(math.Round((float64(pending) / avgTracksPerAlbum) * enrichPaceSeconds)),
		}
		s.enrichmentMu.Lock()
		s.enrichment = snap
		s.enrichmentAt = time.Now()
		s.enrichmentMu.Unlock()
		return snap, nil
	})
	select {
	case res := <-ch:
		if snap, ok := res.Val.(enrichmentResponse); ok {
			return snap, true
		}
		return enrichmentResponse{}, true
	case <-ctx.Done():
		return enrichmentResponse{}, false
	}
}

// enrichmentMetaCacheTTL bounds how long the coverage stats (artist images /
// bios / album descriptions) are reused. The recompute is a full-table CTE +
// one os.ReadDir — composition-class cost, so composition-class TTL (60s).
const enrichmentMetaCacheTTL = 60 * time.Second

// getEnrichmentMetaSnapshot returns the cached coverage stats, recomputing
// only when older than enrichmentMetaCacheTTL. Single-flighted + last-good
// on error, mirroring getCompositionSnapshot. Facets whose data source is
// unavailable stay nil so the wire field is omitted rather than zero-lying.
// The caller waits on its own ctx, as getCompositionSnapshot's does.
func (s *Server) getEnrichmentMetaSnapshot(ctx context.Context) (enrichmentMetaPart, bool) {
	if s.deps.Manifest == nil {
		return enrichmentMetaPart{}, true
	}
	s.enrichmentMetaMu.Lock()
	if !s.enrichmentMetaAt.IsZero() && time.Since(s.enrichmentMetaAt) < enrichmentMetaCacheTTL {
		snap := s.enrichmentMeta
		s.enrichmentMetaMu.Unlock()
		return snap, true
	}
	s.enrichmentMetaMu.Unlock()
	ch := s.enrichmentMetaSF.DoChan("enrichment-meta", func() (any, error) {
		// Re-check under the flight: a prior flight may have refreshed the
		// cache while this caller was queued behind Do.
		s.enrichmentMetaMu.Lock()
		if !s.enrichmentMetaAt.IsZero() && time.Since(s.enrichmentMetaAt) < enrichmentMetaCacheTTL {
			snap := s.enrichmentMeta
			s.enrichmentMetaMu.Unlock()
			return snap, nil
		}
		s.enrichmentMetaMu.Unlock()
		fctx, cancel := context.WithTimeout(context.Background(), enrichmentDBTimeout)
		defer cancel()
		snap, ok := s.computeEnrichmentMeta(fctx)
		if !ok {
			s.enrichmentMetaMu.Lock()
			snap = s.enrichmentMeta // last good (possibly zero)
			s.enrichmentMetaMu.Unlock()
			return snap, nil
		}
		s.enrichmentMetaMu.Lock()
		s.enrichmentMeta = snap
		s.enrichmentMetaAt = time.Now()
		s.enrichmentMetaMu.Unlock()
		return snap, nil
	})
	select {
	case res := <-ch:
		if snap, ok := res.Val.(enrichmentMetaPart); ok {
			return snap, true
		}
		return enrichmentMetaPart{}, true
	case <-ctx.Done():
		return enrichmentMetaPart{}, false
	}
}

// computeEnrichmentMeta builds a fresh coverage snapshot (the singleflight
// body's compute half — split out for cognitive-complexity budget). ok=false
// means the primary breakdown read failed and the caller should serve
// last-good. A facet whose MBID universe is empty stays nil so the card
// doesn't render noise rows of "0 have · 0 missing".
func (s *Server) computeEnrichmentMeta(ctx context.Context) (enrichmentMetaPart, bool) {
	var snap enrichmentMetaPart
	b, err := s.deps.Manifest.AtlasMetaBreakdownCounts(ctx)
	if err != nil {
		logger.Warn("enrichment: atlas-meta breakdown", "err", err)
		return snap, false
	}
	if b.ArtistsTotal > 0 {
		snap.ArtistBios = &coverageCounts{Have: b.ArtistBiosFound, Missing: b.ArtistsTotal - b.ArtistBiosFound}
	}
	if b.ReleasesTotal > 0 {
		snap.AlbumDescriptions = &coverageCounts{Have: b.ReleaseDescsFound, Missing: b.ReleasesTotal - b.ReleaseDescsFound}
	}
	snap.ArtistImages = s.artistImageCoverage(ctx)
	// Booklets (v1.8): cheap two-COUNT read; omitted while nothing is
	// available (unwired bridges keep an empty table → nil facet).
	if avail, cached, berr := s.deps.Manifest.BookletCounts(ctx); berr != nil {
		logger.Warn("enrichment: booklet counts", "err", berr)
	} else if avail > 0 {
		snap.Booklets = &bookletCounts{Available: avail, Cached: cached}
	}
	return snap, true
}

// artistImageCoverage intersects the library's distinct artist MBIDs with the
// on-disk artist-image cache (via the nil-safe Deps.ArtistImages closure).
// Returns nil (facet omitted) when the closure isn't wired or either read
// fails — never a zero-lying pair. Only called inside the enrichment-meta
// flight, so both reads ride the 60s TTL.
func (s *Server) artistImageCoverage(ctx context.Context) *coverageCounts {
	if s.deps.ArtistImages == nil {
		return nil
	}
	files, err := s.deps.ArtistImages()
	if err != nil {
		logger.Warn("enrichment: artist image dir", "err", err)
		return nil
	}
	mbids, err := s.deps.Manifest.DistinctArtistMBIDs(ctx)
	if err != nil {
		logger.Warn("enrichment: distinct artist mbids", "err", err)
		return nil
	}
	if len(mbids) == 0 {
		return nil // empty universe — omit rather than render "0 have · 0 missing"
	}
	have := 0
	for _, m := range mbids {
		if _, ok := files[strings.ToLower(m)]; ok {
			have++
		}
	}
	return &coverageCounts{Have: have, Missing: len(mbids) - have}
}

// apiEnrichment serves GET /api/enrichment — the REST twin of the `enrichment`
// SSE event (same getEnrichmentSnapshot source), for scripting / first paint.
func (s *Server) apiEnrichment(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.getEnrichmentSnapshot())
}

// enrichRetryMinInterval is the POST /api/enrichment/retry rate guard: a
// second click inside the window is refused with 429. The underlying resets
// are idempotent — the guard just keeps a panic-clicked button from
// repeatedly re-nudging the enricher + harvest submit.
const enrichRetryMinInterval = 60 * time.Second

// enrichmentRetryResponse reports what the retry actually did: how many
// tracks were re-queued for the enricher, and whether the Atlas harvest
// client was nudged into a full re-submit (false when harvest isn't wired).
//
// Enrichment carries the post-retry snapshot so the card can repaint in one
// trip, the same way apiUpdatesCheck returns the post-check status. Without it
// the panel keeps rendering the pre-retry numbers until the next SSE slow tick
// — the enrichment event rides the 30s ticker — and "0 tracks in the queue ·
// all caught up" sitting under a button you just pressed reads as the button
// having done nothing.
type enrichmentRetryResponse struct {
	ResetTracks        int64 `json:"resetTracks"`
	HarvestResubmitted bool  `json:"harvestResubmitted"`
	// EnrichmentOff says the retry ran none of the facets that feed the
	// enricher, enrich.enabled being off; DeezerOff that it re-queued no
	// row for its portrait, enrich.deezerEnabled being off (backlog B617).
	EnrichmentOff bool                `json:"enrichmentOff,omitempty"`
	DeezerOff     bool                `json:"deezerOff,omitempty"`
	Enrichment    *enrichmentResponse `json:"enrichment,omitempty"`
}

// apiEnrichmentRetry handles POST /api/enrichment/retry — the dashboard's
// "Retry missing" button. Three facets, each via its correct mechanism:
//
//  1. Tracks enriched without artwork or an artist match get enriched_at
//     reset (ResetEnrichedMisses) so the enricher worker re-runs them.
//  2. Tracks whose artist RESOLVED but whose cached artist image file is
//     missing on disk get the same reset via the MBID-set overload — the
//     file check can't be expressed in SQL, so the missing set is computed
//     here from the artwork cache dir.
//  3. Bios / album descriptions are NOT enricher-owned (they arrive via the
//     Atlas harvest results), so their retry is a forced full re-submit on
//     the harvest client's next tick (HarvestForceSubmit, nil-safe).
//
// The facets that feed only the enricher (1, 2 and the fingerprint clear)
// run only while it runs (backlog B617): a re-queue that would wait for a
// turn the enricher does not take while enrich.enabled is off is the
// dishonest answer, so they are skipped and the answer says so
// (enrichmentOff), and with no other facet that can run the retry is
// refused, 409, before anything is written or the rate guard is stamped.
// With enrich.deezerEnabled off, facet 2 is skipped too (deezerOff): it would
// re-run each portrait-less row and stamp it again with no portrait.
func (s *Server) apiEnrichmentRetry(w http.ResponseWriter, r *http.Request) {
	if s.deps.Manifest == nil {
		writeError(w, http.StatusServiceUnavailable, "not-wired", "manifest store not available")
		return
	}
	st := enrichmentStateOf(s.deps.CfgHolder.Load())
	if !st.on && !st.harvestActive {
		writeError(w, http.StatusConflict, errCodeEnrichmentOff, errMsgEnrichmentOffRetry)
		return
	}
	s.enrichRetryMu.Lock()
	if !s.enrichRetryAt.IsZero() && time.Since(s.enrichRetryAt) < enrichRetryMinInterval {
		s.enrichRetryMu.Unlock()
		writeError(w, http.StatusTooManyRequests, "rate_limited",
			"retry already triggered — wait a minute before retrying again")
		return
	}
	s.enrichRetryAt = time.Now()
	s.enrichRetryMu.Unlock()

	ctx, cancel := context.WithTimeout(r.Context(), enrichmentDBTimeout)
	defer cancel()
	var reset int64
	if st.on {
		n, err := s.deps.Manifest.ResetEnrichedMisses(ctx)
		if err != nil {
			// The reset failed — nothing was re-queued — so don't hold the 60s
			// rate-guard against the operator's next click; the reset is idempotent.
			s.enrichRetryMu.Lock()
			s.enrichRetryAt = time.Time{}
			s.enrichRetryMu.Unlock()
			writeError(w, http.StatusInternalServerError, "reset-failed", err.Error())
			return
		}
		reset = n
		// Facet 2: artist image gaps (extracted helper — see its doc).
		if st.artistImagesOn() {
			reset += s.resetArtistImageGaps(ctx)
		}
		// Facet 3: fingerprint suppression markers — files AcoustID declined, and
		// files whose answer the enricher vetoed against their own tags. Without
		// this the button would silently exclude both, which is the objection that
		// kept those verdicts in memory in the first place — "Retry missing" has to
		// mean try again. Deliberately not added to `reset`, which counts rows
		// re-queued for the ENRICHER; these re-enter the fingerprint sweep instead.
		s.clearFingerprintSuppression(ctx, "enrichment retry", "")
	}
	resubmitted := false
	if s.deps.HarvestForceSubmit != nil {
		resubmitted = s.deps.HarvestForceSubmit()
	}
	// Invalidate the breakdown cache so the next SSE tick recomputes rather
	// than serving the 15s-TTL entry taken before the rows moved.
	s.enrichmentMu.Lock()
	s.enrichmentAt = time.Time{}
	s.enrichmentMu.Unlock()
	// Same for the library-wide misses snapshot: the retry is about to
	// re-populate the very fields it enumerates, so a stale entry would
	// keep listing tracks that are already back in the queue.
	s.libMetaInvalidateUnder("")
	logger.Info("enrichment retry triggered", "resetTracks", reset, "harvestResubmitted", resubmitted,
		"enrichmentOff", !st.on, "deezerOff", st.on && !st.deezerOn)
	// Hand the card its new numbers with the ack. The enrichment SSE event
	// rides the 30s slow ticker, so without this the panel shows the pre-retry
	// counts for up to half a minute after the click. Read direct rather than
	// through the cache — see freshEnrichmentSnapshot for why invalidation
	// alone would not be enough.
	fresh := s.freshEnrichmentSnapshot(ctx)
	writeJSON(w, http.StatusOK, enrichmentRetryResponse{
		ResetTracks:        reset,
		HarvestResubmitted: resubmitted,
		EnrichmentOff:      !st.on,
		DeezerOff:          st.on && !st.deezerOn,
		Enrichment:         &fresh,
	})
}

// clearFingerprintSuppression re-opens files the fingerprint path has already
// settled — whether AcoustID declined them or the enricher vetoed the answer
// against their own tags — for a scope, "" being the whole library.
//
// Shared by the global and folder-scoped retries because the two LAYERS must
// be cleared TOGETHER and in this order-independent pair: the persisted
// markers in SQLite, and the in-process outcome cache the sweeper consults
// before it. Clearing one without the other is the failure this centralises
// away — the database alone leaves files answered this session suppressed
// until a restart, and the cache alone forgets them only until the next sweep
// re-reads the row.
//
// The two KINDS of persisted marker need no such coordination here: they are
// cleared by a single statement (Store.ClearAcoustIDSuppression), so a future
// third kind is added there rather than in another call site somebody has to
// find.
//
// Best-effort throughout: the caller's own reset has already landed, so a
// failure here must not turn a partial success into an error response. A
// cancelled context is an ordinary client disconnect, not a fault, so it logs
// nothing.
//
// `scope` names the caller for the journal ("enrichment retry" /
// "library retry"); the folder, when there is one, rides the `path` attribute.
func (s *Server) clearFingerprintSuppression(ctx context.Context, scope, prefix string) {
	attrs := func(extra ...any) []any {
		if prefix == "" {
			return extra
		}
		return append([]any{"path", prefix}, extra...)
	}
	n, err := s.deps.Manifest.ClearAcoustIDSuppressionUnderPrefix(ctx, prefix)
	switch {
	case err != nil:
		if ctx.Err() == nil {
			logger.Warn(scope+": clear fingerprint suppression markers", attrs("err", err)...)
		}
	case n > 0:
		logger.Info(scope+": cleared fingerprint suppression markers", attrs("rows", n)...)
	}
	if s.deps.FingerprintForget != nil {
		if dropped := s.deps.FingerprintForget(prefix); dropped > 0 {
			logger.Info(scope+": dropped in-process fingerprint outcomes", attrs("entries", dropped)...)
		}
	}
}

// resetArtistImageGaps re-queues enriched tracks whose resolved artist lacks
// a cached image file — one dir read + one distinct-MBID query computing the
// missing set directly (calling artistImageCoverage first would duplicate
// both reads; Gemini on PR #495). Best-effort: any failure degrades to 0
// (covers-only retry) rather than failing the caller's request.
// ResetEnrichedByArtistMBIDs no-ops on an empty set.
func (s *Server) resetArtistImageGaps(ctx context.Context) int64 {
	if s.deps.ArtistImages == nil {
		return 0
	}
	files, err := s.deps.ArtistImages()
	if err != nil {
		return 0
	}
	mbids, err := s.deps.Manifest.DistinctArtistMBIDs(ctx)
	if err != nil {
		return 0
	}
	var missing []string
	for _, m := range mbids {
		if _, ok := files[strings.ToLower(m)]; !ok {
			missing = append(missing, m)
		}
	}
	n, err := s.deps.Manifest.ResetEnrichedByArtistMBIDs(ctx, missing)
	if err != nil {
		logger.Warn("enrichment retry: artist-image reset", "err", err)
	}
	return n
}

// --- GET /api/endpoints ---

// adminEndpointEntry is the JSON shape for the admin console's
// "Reachable endpoints" panel. Mirrors the per-URL shape iOS sees
// in `/v1/health.endpoints`, plus a class label so the operator
// can tell at a glance which interface is which (LAN / Tailscale
// / mDNS / Public).
//
// The Class string is stable per `advertise.Class.String()` —
// admin-side wire shape, not the device-facing `/v1/*` protocol.
type adminEndpointEntry struct {
	URL   string `json:"url"`
	Class string `json:"class"`
}

// apiEndpoints returns the live set of advertised endpoints —
// computed fresh on each call so a just-connected Tailscale
// interface (or a just-dropped LAN one) is reflected immediately.
// The list IS `internal/api`'s `ReachableEndpoints` — the one
// `/v1/health` serves — reached through `Deps.Endpoints`; the
// panel used to run its own `advertise.Endpoints` walk "mirroring"
// it, and the mirror silently lost every Tailscale entry when
// PR #269 moved that append to the api layer. The panel's own
// prose ("bring a Tailscale tunnel up … to see the new entry")
// described a row it could no longer render.
//
// No reachability indicator from the bridge side — only the iOS
// client knows reachability from its network position. Operators
// see the list of addresses; iOS sees per-URL reachability via
// the unified probe (paired iOS PR #150).
func (s *Server) apiEndpoints(w http.ResponseWriter, r *http.Request) {
	out, err := s.getEndpointsSnapshot(r.Context())
	if err != nil {
		if r.Context().Err() != nil {
			// The request ended while the list was read: its client left, or
			// its socket's retirement or the shutdown ended it. Nobody reads
			// an answer.
			return
		}
		writeError(w, http.StatusInternalServerError, err.code, err.msg)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// endpointsErr is the typed error getEndpointsSnapshot returns so
// the REST handler can map it to the existing HTTP status + short
// code surface. The SSE handler only ever logs and skips — it
// can't surface 5xx mid-stream.
type endpointsErr struct {
	code string
	msg  string
}

func (e *endpointsErr) Error() string { return e.code + ": " + e.msg }

// getEndpointsSnapshot enumerates the live set of advertised endpoints —
// computed fresh on each call (see apiEndpoints for the source) so a
// just-connected Tailscale interface (or a just-dropped LAN one) is
// reflected immediately. Shared by apiEndpoints (REST) and
// apiEvents (SSE), each with its request's context, which the list is
// waited for on (endpointsWithin): an event stream's ends at its socket's
// retirement and at the shutdown (backlog B989).
//
// Returns (entries, nil) on success, ([], nil) for the deliberate
// `:0` test-binding case, or (nil, *endpointsErr) on listen-address
// parse failure, or once ctx has ended before the list was read. The
// error type is opaque to callers — REST maps to 500 + short code; SSE
// just skips the publish, or ends on an ended context.
func (s *Server) getEndpointsSnapshot(ctx context.Context) ([]adminEndpointEntry, *endpointsErr) {
	cfg := s.deps.CfgHolder.Load()
	_, portStr, err := net.SplitHostPort(cfg.ListenAddress)
	if err != nil {
		return nil, &endpointsErr{code: "bad_listen", msg: "could not parse listen address"}
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return nil, &endpointsErr{code: "bad_port", msg: "invalid listen port"}
	}
	// Reject out-of-range ports up-front with a typed error rather
	// than letting the enumeration synthesize URLs around them. Ports
	// must be 1..65535 by RFC 6335.
	if port < 0 || port > 65535 {
		return nil, &endpointsErr{code: "bad_port", msg: "listen port out of range (must be 1..65535)"}
	}
	// Listen address ":0" is the OS-pick-a-port mode the codebase
	// supports for testing — `cmd/bridge` binds first then logs the
	// actual port. The configured address still reads `:0`, so the
	// admin handler can't synthesise a useful URL here. Return an
	// empty list instead of HTTP 500 so the devices-page panel
	// renders "No external addresses detected" honestly. (Qodo
	// flagged on PR #69 review — without this, the panel poll
	// 500's every 30s and the operator can't tell whether the
	// bridge is misconfigured or simply in port-zero mode.)
	if port == 0 {
		return []adminEndpointEntry{}, nil
	}
	eps, err := s.endpointsWithin(ctx)
	if err != nil {
		return nil, &endpointsErr{code: "request_ended", msg: "the request ended before the endpoint list was read"}
	}
	out := make([]adminEndpointEntry, 0, len(eps))
	for _, e := range eps {
		out = append(out, adminEndpointEntry{
			URL:   e.URL,
			Class: e.Class.String(),
		})
	}
	return out, nil
}

// --- POST /api/scan ---

func (s *Server) apiScan(w http.ResponseWriter, r *http.Request) {
	// Route through spawnBackgroundScan so the goroutine is tracked
	// by s.bgScans — admin shutdown waits for the WG (capped at 5s
	// grace) and a process exit during a mid-write scan won't
	// corrupt SQLite. The previous raw `go func()` was untracked.
	s.spawnBackgroundScan("triggered scan")
	writeJSON(w, http.StatusAccepted, map[string]bool{"started": true})
}

// --- GET /api/roots ---

func (s *Server) apiRootsList(w http.ResponseWriter, r *http.Request) {
	roots := s.deps.Scanner.Roots()
	multi := len(roots) > 1
	out := make([]rootRow, 0, len(roots))
	for _, root := range roots {
		var n int
		if multi {
			n, _ = s.deps.Manifest.CountTracksByPrefix(r.Context(), filepath.Base(root)+"/")
		} else {
			n, _ = s.deps.Manifest.CountTracks(r.Context())
		}
		out = append(out, rootRow{Path: root, Tracks: n})
	}
	writeJSON(w, http.StatusOK, out)
}

// --- POST /api/roots {path} ---

// What the console answers a root add or remove whose path it refuses, in
// words that name no path (B604's second round: the stat's *fs.PathError
// and the path the handler resolved were the body, and a relative path,
// resolved against the bridge's working directory, gave that directory away
// too). A folder's own name, the part of a root the app keys its tracks by,
// is not a path: the two basename refusals name it.
const (
	errMsgRootPathUnresolved = "a relative path is taken from the bridge's working directory, which the bridge " +
		"cannot read now: type the folder's absolute path"
	errMsgRootNotFound     = "there is no folder at that path on this machine: check it, and type the folder's absolute path"
	errMsgRootNotPermitted = "the bridge is not allowed to reach that folder: give the user the bridge runs as " +
		"permission to open each folder on the way to it, then add it again"
	errMsgRootNotAFolder   = "that path names a file, not a folder: type the path of the folder that holds the music"
	errMsgRootThroughALink = "the library roots would then hold one folder inside another through a link or another spelling, which the " +
		"scans would index twice and could drop from the library while a volume is away, so nothing was added: to add the inner " +
		"folder, add it by its path inside the outer root; to add the outer root, first edit the inner root already configured " +
		"in place to its path inside the outer root, then add the outer one again; either way, give each root a folder name of its own"
)

// rootStatRefusal is what the console says of err, the stat of a root it was
// asked to add: no folder there, a permission the bridge lacks on the way to
// it, or what the stat answered with its path left out.
func rootStatRefusal(err error) string {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return errMsgRootNotFound
	case errors.Is(err, fs.ErrPermission):
		return errMsgRootNotPermitted
	}
	return "the bridge could not read that path (" + fsutil.ErrorWithoutPath(err) +
		"): check it, and type the folder's absolute path"
}

// rootBasenameCollision is the refusal of abs, whose folder's name folds to
// the name of a root in current (ValidateRoots, which this asks the same
// fold), naming the two names and no path. A pair already in current, which
// a config written before ValidateRoots refused one can carry, is said as
// that.
func rootBasenameCollision(abs string, current []string) string {
	key := bridgefs.FoldRootBasename(abs)
	for _, other := range current {
		if bridgefs.FoldRootBasename(other) == key {
			return fmt.Sprintf("a library root's folder is already named %q, and this one is %q: the app tells "+
				"roots apart by their folder's name, compared without case, so rename one of the two folders, "+
				"then add it again", filepath.Base(other), filepath.Base(abs))
		}
	}
	return "two of the library roots already configured have folder names that differ only by case: the app " +
		"tells roots apart by their folder's name, so rename one of them, then add this one again"
}

// normalizeRootPathReq trims + absolutizes a library-root path from an
// admin roots request. On a rejectable input (empty, or unresolvable by
// filepath.Abs) it writes the error response and returns ok=false so the
// caller returns immediately. Shared by apiRootsAdd + apiRootsRemove so
// both agree on the canonical absolute form Scanner.Roots() stores — a
// mismatch there makes remove false-trip a 404 against an added root.
// filepath.Abs("") resolves to the process CWD, so rejecting empty is
// load-bearing, not cosmetic.
func normalizeRootPathReq(w http.ResponseWriter, raw string) (abs string, ok bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		writeError(w, http.StatusBadRequest, "path-required", "path must not be empty")
		return "", false
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, errCodeBadPath, errMsgRootPathUnresolved)
		return "", false
	}
	return abs, true
}

func (s *Server) apiRootsAdd(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, adminMaxBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, errCodeBadJSON, err.Error())
		return
	}
	abs, ok := normalizeRootPathReq(w, req.Path)
	if !ok {
		return
	}
	info, err := os.Stat(abs)
	if err != nil {
		writeError(w, http.StatusBadRequest, "not-found", rootStatRefusal(err))
		return
	}
	if !info.IsDir() {
		writeError(w, http.StatusBadRequest, "not-a-dir", errMsgRootNotAFolder)
		return
	}
	// A folder that is, or holds, one of the bridge's own output folders
	// (backlog B1865), in fixed words, asked of the settings the bridge runs
	// on and of what a BRIDGE_* variable makes of them at its next start. It
	// comes before the console's lock and before the change of roots stops a
	// scan: a folder refused here costs no scan, and an output folder on a
	// disk that does not answer holds up this request alone.
	// applyRootAddition asks again in the save's turn.
	if err := s.deps.CfgHolder.Load().CheckAddedRoot(s.deps.CfgPath, abs); err != nil {
		writeError(w, http.StatusConflict, "holds-output-folder", err.Error())
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	current := s.deps.Scanner.Roots()
	if slices.Contains(current, abs) {
		writeError(w, http.StatusConflict, "already-exists", "root already configured")
		return
	}
	// Basename-collision check — iOS routes multi-root by basename so two
	// roots with the same final path segment would mask each other.
	newList := append(append([]string(nil), current...), abs)
	if err := bridgefs.ValidateRoots(newList); err != nil {
		writeError(w, http.StatusConflict, "basename-collision", rootBasenameCollision(abs, current))
		return
	}
	// A root inside another through a link (backlog B796), in fixed words.
	if manifest.CheckNestedRootLinks(newList) != nil {
		writeError(w, http.StatusConflict, "nested-through-link", errMsgRootThroughALink)
		return
	}
	// A root that holds the uploads' folder or lies in it (backlog B1946).
	if err := s.deps.CfgHolder.Load().CheckUploadStagingOverlap(abs); err != nil {
		writeError(w, http.StatusConflict, "overlaps-upload-staging", err.Error())
		return
	}
	// A root that holds the receiver's proof document, be it the one this run
	// reads or the file's own, which the save keeps (backlog B2023).
	// applyRootAddition asks for the file's again in the save's turn.
	cfg := s.deps.CfgHolder.Load()
	if err := cmp.Or(cfg.CheckUploadReceiverProof(abs), cfg.CheckFiledReceiverProof(s.deps.CfgPath, abs)); err != nil {
		writeError(w, http.StatusConflict, "holds-receiver-proof", err.Error())
		return
	}

	// 1 → N flips the stored path form. The wipe, the save and SetRoots
	// run only after a scan that already read the previous roots has
	// stopped writing (CommitRootChange).
	willTransition := len(current) == 1
	s.deps.Scanner.CommitRootChange(func() {
		s.applyRootAddition(w, r, abs, newList, current, willTransition)
	})
}

// applyRootAddition asks CheckAddedRoot and CheckFiledReceiverProof again and
// wipes on a single-to-multi flip, all in the save's turn of bridge.yaml's lock
// and after its comparison of the file, saves the root list and points the
// scanner at it.
// CommitRootChange calls it while it holds the scanner lock, after the
// previous scan has stopped writing.
func (s *Server) applyRootAddition(w http.ResponseWriter, r *http.Request, abs string, newList, current []string, willTransition bool) {
	// A single↔multi transition changes the stored path form
	// (bare "Artist/…" vs "<basename>/Artist/…"), so filesystem tracks
	// have to be wiped and re-populated from a fresh scan.
	// WipeFilesystemTracks SPARES UPnP-routed rows — their "<server>/…"
	// form is independent of the FS root count, and a bare WipeAllTracks
	// here would CASCADE-destroy the entire upstream library + its cached
	// enrichment, forcing a full re-ingest.
	//
	// Commit order matches apiRootsRemove: run the destructive
	// manifest op FIRST, persist the root list only after it succeeds.
	// The reverse (save config → wipe tracks) can leave disk in a
	// state where the config advertises the new root but the manifest
	// still serves the previous form's tracks — the next restart
	// would serve phantom paths. With this order, a wipe failure
	// means the config file is untouched; a config-save failure after
	// a successful wipe means the next scan simply re-populates —
	// every failure window lands in a state the scanner can heal.
	//
	// The wipe runs inside the Update below, in bridge.yaml's turn and
	// after the holder's comparison of the file (backlog B506): a save
	// refused there (a file gone or that does not decode, a name repointed,
	// a deployment setting another writer changed, another writer's lock
	// held past the wait) is refused before the wipe, so it wipes nothing
	// (and unlinks no rendition), however often the operator retries.
	// Before, the wipe ran first and the refusal came after it. The root
	// list is set on the clone first, and the turn's check is asked just
	// before the wipe starts (check): it reads the file again, and refuses a
	// root list another writer changed too, and a file the save would write
	// that the next start would refuse (another writer's variants folder
	// below the added root), before anything is unlinked (backlog B535). An
	// output folder saved through this bridge since apiRootsAdd asked is no
	// other writer's change, and check reads what the save would write only
	// beside one: it is in the settings the clone was taken from, and
	// CheckAddedRoot, asked of the clone ahead of all this, refuses the add
	// for it (backlog B1865). No
	// destructive step runs before a check that could refuse it: an add
	// that takes the library past two roots wipes nothing, and the holder
	// checks its file again once fn returns, before the save. The one
	// refusal that can still come after the wipe is a writer that takes no
	// turns (an edit, a bridge older than the lock) landing during the wipe
	// itself or the save's staging: that costs the renditions and waveforms
	// the wipe unlinked, which a successful add drops too (the rows' path
	// form changes), and which come back as they first came (B506's third
	// round, ops/History-rules-config-lifecycle.md); the rows come back with
	// the compensating scan.
	var carryGen int64
	var wiped bool
	var wipeErr error
	// Persist via CfgHolder.Update: the clone-from-live → Save → Store
	// sequence runs under the holder's single write lock, shared with
	// every other config writer (settings PATCH, UPnP server CRUD, …).
	// The clone is taken from the live snapshot inside that lock, so a
	// concurrent writer committing between our checks above and here
	// can't be silently dropped by our Save. If Save fails the clone
	// is discarded — no manual rollback required.
	err := s.deps.CfgHolder.UpdateChecked(s.deps.CfgPath, func(next *config.Config, check func() error) error {
		if err := next.CheckAddedRoot(s.deps.CfgPath, abs); err != nil {
			return &cfgAbort{status: http.StatusConflict, code: "holds-output-folder", msg: err.Error()}
		}
		if err := next.CheckFiledReceiverProof(s.deps.CfgPath, abs); err != nil {
			return &cfgAbort{status: http.StatusConflict, code: "holds-receiver-proof", msg: err.Error()}
		}
		next.LibraryRoots = newList
		if willTransition {
			if err := check(); err != nil {
				return err
			}
			gen, err := s.deps.Manifest.RecordFirstIndexedCarryAndWipe(r.Context(), false, filepath.Base(current[0]))
			if err != nil {
				wipeErr = err
				return err
			}
			carryGen, wiped = gen, true
		}
		return nil
	})
	if wipeErr != nil {
		// The in-flight scan was cancelled so it would not write
		// after this wipe. The wipe did not happen; redo the walk.
		s.spawnBackgroundScan(scanAfterFailedRootWipe)
		writeError(w, http.StatusInternalServerError, "wipe-tracks", wipeErr.Error())
		return
	}
	if err != nil {
		// Compensating scan: if the wipe ran (the save failed after it,
		// or the file changed during the wipe or while the save staged),
		// WipeFilesystemTracks has already cleared the filesystem rows
		// (UPnP-routed rows were spared) but the config was never
		// persisted — /v1/manifest will serve only the upstream tracks
		// until the next scheduled/manual scan. Kick off a best-effort
		// scan against the RESTORED
		// (previous) roots so the outage is bounded by one scan-duration
		// rather than one scan-interval. The answer the user sees is the
		// real failure (Save's 500, or the 409 of a check asked again, which
		// comes before the wipe); a compensating-scan failure is an
		// additional recovery attempt, so we log (not return) any
		// error it produces for server-side observability.
		if wiped {
			// The library is still one root. Point the saved dates at
			// that form so this scan copies them, then clears those it can
			// judge.
			s.deps.Manifest.RetargetFirstIndexedCarry(r.Context(), carryGen, false)
		}
		// The in-flight scan was cancelled. Redo it against the roots
		// still configured: neither a failed save nor a refusal moved them.
		s.spawnBackgroundScan("compensating-scan (add)")
		writeCfgUpdateErr(w, err)
		return
	}
	s.deps.Scanner.SetRoots(newList)
	s.deps.Resolver.SetRoots(newList)
	s.spawnBackgroundScan("post-add scan")
	writeJSON(w, http.StatusCreated, rootRow{Path: abs, Tracks: 0})
}

// --- DELETE /api/roots {path} ---

// refuseAmbiguousRootBasename refuses a removal when a SURVIVING root's
// basename case-folds to the removed one, reporting whether it answered (in
// which case the caller must stop).
//
// `ValidateRoots` now rejects that configuration up front, but a bridge.yaml
// written before it did — or hand-edited since — can still carry the pair, and
// the remove handler is the point where it turns destructive: the prefix
// delete removes rows by basename and unlinks their variant + waveform
// sidecars from disk. The delete predicate is case-exact now, so the
// survivor's rows are safe, but the operator's intent is genuinely ambiguous
// here and the right answer is to make them fix the config rather than guess.
//
// The CLI's offline `library remove` has carried an equivalent guard since
// PR #82; the admin path never did. Folded, not byte-exact, via the same
// helper ValidateRoots uses — those agreeing is the point.
//
// Extracted from the handler rather than inlined: the loop and its nested
// compare were four of apiRootsRemove's cognitive-complexity points
// (SonarCloud go:S3776, 16 against a ceiling of 15 — a finding that predates
// #948 and surfaced on it only because the file changed). Named, the guard
// also reads as the one thing it is.
//
// The refusal names the two folders by their names, never by their paths
// (B604's second round), as the add's basename refusal does.
func (s *Server) refuseAmbiguousRootBasename(w http.ResponseWriter, removed string, survivors []string) bool {
	removedKey := bridgefs.FoldRootBasename(removed)
	for _, other := range survivors {
		if bridgefs.FoldRootBasename(other) != removedKey {
			continue
		}
		writeError(w, http.StatusConflict, "ambiguous-basename",
			fmt.Sprintf("can't remove this root: the root whose folder is named %q stays, and that name differs "+
				"from this one's, %q, only by case. Track paths are keyed by the folder's name, so the removal "+
				"target is ambiguous — rename one root's folder, or remove both and re-add the one you want to keep.",
				filepath.Base(other), filepath.Base(removed)))
		return true
	}
	return false
}

func (s *Server) apiRootsRemove(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, adminMaxBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, errCodeBadJSON, err.Error())
		return
	}

	// Normalize identically to apiRootsAdd (shared helper) so the cleaned
	// absolute form matches what Scanner.Roots() stores — otherwise a
	// relative / untrimmed / trailing-slash input (e.g. "/Music/" or
	// " ./Music") false-trips the slices.Index 404 below.
	abs, ok := normalizeRootPathReq(w, req.Path)
	if !ok {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	current := s.deps.Scanner.Roots()
	idx := slices.Index(current, abs)
	if idx < 0 {
		writeError(w, http.StatusNotFound, "unknown-root", "not in current library")
		return
	}
	if len(current) == 1 {
		writeError(w, http.StatusBadRequest, "last-root",
			"can't remove the last remaining library root — add another root first")
		return
	}

	newList := slices.Delete(append([]string(nil), current...), idx, idx+1)

	// Drop tracks under the removed root so /v1/manifest stops advertising
	// paths that will never resolve. If the removal takes us back to
	// single-root, the storage form flips again so EVERY filesystem row
	// must be re-derived — use WipeFilesystemTracks (which spares
	// UPnP-routed rows) rather than a prefix delete.
	willCollapse := len(newList) == 1
	removedBasename := filepath.Base(current[idx])

	// Skipped on the collapse branch: multi-root → single-root flips the
	// stored path form, so that path runs WipeFilesystemTracks and
	// rescans rather than selecting by basename, and there is nothing to
	// be ambiguous about. The prefix delete is only reachable when two or
	// more roots survive.
	if !willCollapse && s.refuseAmbiguousRootBasename(w, current[idx], newList) {
		return
	}

	// The prefix delete or the collapse wipe runs only after a scan that
	// already read the previous roots has stopped writing.
	s.deps.Scanner.CommitRootChange(func() {
		s.applyRootRemoval(w, r, newList, willCollapse, removedBasename)
	})
}

// applyRootRemoval deletes the removed root's rows, or wipes on a collapse
// to one root, in the save's turn of bridge.yaml's lock and after its
// comparison of the file, then saves the root list. CommitRootChange calls
// it while it holds the scanner lock.
func (s *Server) applyRootRemoval(w http.ResponseWriter, r *http.Request, newList []string, willCollapse bool, removedBasename string) {
	// Commit order matters: run the destructive manifest op FIRST, and
	// only persist the root list + broadcast SetRoots after it succeeds.
	// The reverse (save config → wipe tracks) can leave disk in a state
	// where the root is gone from the config but the manifest still
	// advertises its tracks — the next restart would then serve phantom
	// paths with no hope of resolving. With this order, a manifest failure
	// means the config file is untouched; a config-save failure after a
	// successful wipe means the next scan simply re-populates — every
	// failure window lands in a state the scanner can heal.
	//
	// The manifest op runs inside the Update below, in bridge.yaml's turn
	// and after the holder's comparison of the file, as the add path's
	// wipe does (backlog B506): a save refused before it (the file gone or
	// undecodable, its name repointed, a deployment setting another writer
	// changed, another writer's lock held past the wait) deletes no row and
	// unlinks no sidecar. The root list is set on the clone first and the
	// turn's check is asked just before the op starts (check), which reads
	// the file again and refuses a root list another writer changed too and
	// a file the next start would refuse (backlog B535), so only a writer
	// that takes no turns landing during the op itself or the save's staging
	// is refused after it: at the cost of the renditions and waveforms the
	// op unlinked, those a successful remove drops too.
	var carryGen int64
	var collapsed bool
	var opErr error
	var opCode string
	// Persist via CfgHolder.Update — same shape as apiRootsAdd: the
	// clone-from-live → Save → Store sequence runs under the holder's
	// single write lock, so a concurrent config writer committing
	// between our checks above and here can't be silently dropped.
	// On Save failure the clone is discarded — no manual rollback.
	err := s.deps.CfgHolder.UpdateChecked(s.deps.CfgPath, func(next *config.Config, check func() error) error {
		next.LibraryRoots = newList
		if err := check(); err != nil {
			return err
		}
		if willCollapse {
			gen, err := s.deps.Manifest.RecordFirstIndexedCarryAndWipe(r.Context(), true, filepath.Base(newList[0]))
			if err != nil {
				opErr, opCode = err, "wipe-tracks"
				return err
			}
			carryGen, collapsed = gen, true
		} else if _, err := s.deps.Manifest.DeleteTracksByPrefix(r.Context(), removedBasename+"/"); err != nil {
			opErr, opCode = err, "delete-tracks"
			return err
		}
		return nil
	})
	if opErr != nil {
		if willCollapse {
			s.spawnBackgroundScan(scanAfterFailedRootWipe)
		} else {
			s.spawnBackgroundScan(scanAfterFailedPrefixDelete)
		}
		writeError(w, http.StatusInternalServerError, opCode, opErr.Error())
		return
	}
	if err != nil {
		// Compensating scan — same rationale as the Add path: when the
		// manifest op ran (the save failed after it, or the file changed
		// during the op or while the save staged), it already mutated the
		// manifest (wipe
		// or prefix-delete), and without a rescan the manifest sits in
		// a post-mutation state until the next scheduled scan.
		// Rescan against the restored (previous) roots to bound
		// the outage by one scan-duration. Errors logged (not
		// returned) — the 500 the user sees is the real Save
		// failure; a compensating-scan error is additional recovery
		// and only matters for operator observability.
		if collapsed {
			// The library is still several roots. Point the saved
			// dates at that form before the scan that copies them and
			// clears those it can judge.
			// A prefix delete that stays multi-root recorded nothing.
			s.deps.Manifest.RetargetFirstIndexedCarry(r.Context(), carryGen, true)
		}
		s.spawnBackgroundScan("compensating-scan (remove)")
		writeSaveConfigErr(w, err)
		return
	}
	s.deps.Scanner.SetRoots(newList)
	s.deps.Resolver.SetRoots(newList)
	s.spawnBackgroundScan("post-remove scan")
	w.WriteHeader(http.StatusNoContent)
}

// --- GET /api/tokens ---

func (s *Server) apiTokensList(w http.ResponseWriter, r *http.Request) {
	rows, _, _ := s.tokenRows()
	writeJSON(w, http.StatusOK, rows)
}

// What the console answers a write of the device tokens that failed, after
// what did not happen: what to do, in words that name no path (B604's second
// round: the body was the store's error, whose *fs.PathError names
// tokens.json or its staging file in the data directory, as a read-only data
// directory or a tokens.json a root CLI left root's produces). A write is
// adopted only once its rename lands (auth.Store's commitLocked), so a token
// it would have revoked or rotated still works.
const (
	errMsgTokensNotPermitted = "the bridge is not allowed to write its device tokens: give the user the bridge " +
		"runs as write access to tokens.json and to the data directory that holds it, then try again"
	errMsgTokensNotSaved = "the bridge could not save its device tokens, and the bridge's log says why"
)

// writeTokenStoreFault answers a write of the device tokens that failed: 500
// code, saying outcome (what did not happen) and what to do, with the error
// itself in the log, where the bridge's own files may be named.
func writeTokenStoreFault(w http.ResponseWriter, code, outcome string, err error) {
	logger.Error("admin: the device tokens were not saved", "err", err)
	msg := errMsgTokensNotSaved
	if errors.Is(err, fs.ErrPermission) {
		msg = errMsgTokensNotPermitted
	}
	writeError(w, http.StatusInternalServerError, code, outcome+": "+msg)
}

// --- POST /api/tokens {name, url} ---

func (s *Server) apiTokensMint(w http.ResponseWriter, r *http.Request) {
	cfg := s.deps.CfgHolder.Load()
	var req struct {
		Name string `json:"name"`
		URL  string `json:"url"` // bridge URL iOS will dial (e.g. https://host.local:7788)
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, adminMaxBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, errCodeBadJSON, err.Error())
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	req.URL = strings.TrimSpace(req.URL)
	if req.Name == "" {
		writeError(w, http.StatusBadRequest, "name-required", "name must not be empty")
		return
	}
	url, refusal := resolvePairingURL(cfg, req.URL)
	if refusal != "" {
		writeError(w, http.StatusBadRequest, "pairing-url", refusal)
		return
	}
	req.URL = url
	// The QR's endpoint list is read before the console's lock and the mint
	// (pairingEndpoints): a request that ends while it waits mints nothing,
	// and nobody reads an answer.
	eps, err := s.pairingEndpoints(r.Context(), cfg)
	if err != nil {
		return
	}

	s.lockPairingWrite()
	defer s.mu.Unlock()
	// A request whose context has ended when the lock is held mints nothing
	// (backlog B997's second round): it may have waited here behind another
	// pairing write, or come down a path that reads no endpoint list. Nobody
	// reads an answer.
	if r.Context().Err() != nil {
		return
	}

	rawToken, tok, err := s.deps.Auth.Mint(req.Name)
	if err != nil {
		writeTokenStoreFault(w, "mint", "no device token was made", err)
		return
	}
	// Bake the fingerprint the device will actually capture when it dials
	// req.URL (public-domain LE cert for a public dial URL, self-signed
	// otherwise) so the iOS first-contact pin check can't reject pairing.
	fp := pairFingerprint(req.URL, s.deps.Fingerprint, s.deps.FingerprintForHost)
	// alternates baked into the pairing QR so iOS learns every
	// reachable endpoint (LAN IPv4/IPv6, `.local`, Tailscale) at the
	// moment of pairing. Empty slice if enumeration fails — the
	// operator-supplied primary URL is always the first entry, so the
	// QR always pairs even on an interface-less environment.
	alternates := ensurePrimaryFirst(req.URL, pairAlternates(req.URL, cfg, eps))
	pairURL := buildPairURL(req.URL, rawToken, s.pairingCodeFor(tok), fp, cfg.LibraryName, alternates)
	qrData, err := qrDataURL(pairURL)
	if err != nil {
		// QR render failures don't block the pairing — the user can still
		// copy/paste the token + fingerprint manually.
		qrData = ""
	}
	writeJSON(w, http.StatusCreated, pairResult{
		RawToken:    rawToken,
		ID:          tok.ID,
		Name:        tok.Name,
		Fingerprint: fp,
		URL:         req.URL,
		PairURL:     pairURL,
		Alternates:  alternates,
		QRDataURL:   qrData,
	})
}

// --- DELETE /api/tokens/{id} ---

func (s *Server) apiTokensRevoke(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if auth.IsUploadID(id) {
		s.revokeUploadToken(w, id)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.deps.Auth.Revoke(id); err != nil {
		if errors.Is(err, auth.ErrNotFound) {
			writeError(w, http.StatusNotFound, "unknown-token", id)
			return
		}
		writeTokenStoreFault(w, "revoke", "the token was not revoked, and it still works", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- GET /api/settings ---

// settingsResponseFromConfig builds the config-derived portion of the
// settings payload shared by the JSON API (apiSettingsGet) and the
// server-rendered page (pageSettings) — the single source of truth for every
// field that mirrors the live config, so the two handlers can't drift. They
// previously did: pageSettings silently omitted the enrich / atlas / mDNS /
// Tailscale fields, so the Settings → General tab rendered them blank (the
// enrich URLs showed only their public-default placeholders; rich-metadata +
// mDNS unchecked; Tailscale mode unselected) and a Save would clobber those
// config values back to defaults. Handler-specific extras — the
// sox-availability bool + the install/format hint strings — are layered on by
// each caller afterward.
func settingsResponseFromConfig(cfg *config.Config, isSupervised bool) settingsResponse {
	resp := settingsResponse{
		LibraryName:              cfg.LibraryName,
		ManagedSettings:          cfg.Deployment.EffectiveManagedSettings(),
		ManagedControls:          cfg.Deployment.ManagedControls,
		RestartManaged:           cfg.Deployment.IsManagedControl(config.ManagedControlRestart),
		UpdatesManaged:           cfg.Deployment.IsManagedControl(config.ManagedControlUpdates),
		ListenAddress:            cfg.ListenAddress,
		AdminAddress:             cfg.AdminAddress,
		DataDir:                  cfg.DataDir,
		ScanIntervalSec:          cfg.ScanIntervalSec,
		TLSCertPath:              cfg.TLSCertPath,
		TLSKeyPath:               cfg.TLSKeyPath,
		CustomEndpoints:          cfg.CustomEndpoints,
		CustomEndpointsText:      strings.Join(cfg.CustomEndpoints, "\n"),
		UpdateAutoInstall:        cfg.Update.AutoInstall,
		UpdateQuietHours:         cfg.Update.QuietHours,
		UpdateCheckIntervalHours: cfg.Update.CheckIntervalHours,
		UpdateCheckEnabled:       cfg.Update.EffectiveCheckEnabled(),
		UpscaleEnabled:           cfg.Upscale.Enabled,
		UpscaleStoragePath:       cfg.Upscale.EffectiveVariantsDir(cfg.DataDir),
		AnalysisEnabled:          cfg.Analysis.Enabled,
		SmartPlaylistsEnabled:    cfg.SmartPlaylists.EffectiveEnabled(),
		OptimizeEnabled:          cfg.Upscale.EffectiveOptimizeEnabled(),
		AutoOptimizeEnabled:      cfg.Upscale.AutoOptimize.Enabled,
		DSDRenderEnabled:         cfg.Upscale.DSDRender.Enabled,
		UploadEnabled:            cfg.Upload.Enabled,
		AllowDelete:              cfg.Library.AllowDelete,
		AutoOptimizeMaxPerSweep:  cfg.Upscale.AutoOptimize.EffectiveMaxPerSweep(),
		AutoOptimizeMinFreeBytes: cfg.Upscale.AutoOptimize.EffectiveMinFreeBytes(),
		LibraryWatchEnabled:      cfg.LibraryWatch.Enabled,
		CloudCopyEnabled:         cfg.CloudCopy.Enabled,
		EnrichEnabled:            cfg.Enrich.EffectiveEnabled(),
		EnrichDeezerEnabled:      cfg.Enrich.EffectiveDeezerEnabled(),
		EnrichMusicBrainzBaseURL: cfg.Enrich.MusicBrainzBaseURL,
		EnrichCoverArtBaseURL:    cfg.Enrich.CoverArtBaseURL,
		AtlasEnabled:             cfg.Atlas.Enabled,
		AtlasLyricsEnabled:       cfg.Atlas.LyricsEnabled,
		FingerprintEnabled:       cfg.Fingerprint.Enabled,
		FingerprintKeySet:        cfg.Fingerprint.ResolvedAPIKey() != "",
		FingerprintUserKeySet:    cfg.Fingerprint.ResolvedUserKey() != "",
		DuplicatesFilter:         resolvedDuplicatesFilter(cfg),
		IsSupervised:             isSupervised,
		BackupIntervalHours:      cfg.Backup.EffectiveIntervalHours(),
		BackupKeep:               cfg.Backup.EffectiveKeep(),

		RetentionPlaybackHistoryDays:    cfg.Retention.PlaybackHistoryDays,
		RetentionDeviceRegistrationDays: cfg.Retention.DeviceRegistrationDays,
		TailscaleUploadDiagnosticLogs:   cfg.Tailscale.UploadDiagnosticLogs,
		MDNSEnabled:                     cfg.EffectiveMDNSEnabled(),
		IsPublic:                        cfg.IsPublic(),
		DLNAEnabled:                     cfg.DLNA.Enabled,
		DLNAListenAddress:               cfg.DLNA.EffectiveDLNAListenAddress(),
		DLNABlockedByPublic:             cfg.IsPublic(),
	}
	// Tailscale mode: tolerate an unknown YAML value by falling back to the
	// effective default so the UI shows a recognizable selection even if
	// Validate is currently rejecting the config (defensive).
	if tm, err := cfg.Tailscale.EffectiveMode(); err == nil {
		resp.TailscaleMode = string(tm)
	} else {
		resp.TailscaleMode = string(config.TailscaleModeCLI)
	}
	resp.EnrichSource, resp.EnrichAtlasURL = deriveEnrichSource(
		cfg.Enrich.MusicBrainzBaseURL, cfg.Enrich.CoverArtBaseURL)
	return resp
}

// Enrichment-source labels for the Settings picker + the dashboard card.
// "musicbrainz" = both base URLs empty (public defaults); "atlas" = the
// canonical Atlas-mirror shape (MB = <atlas>/ws/2, CoverArt = <atlas>);
// anything else = "custom" (hand-tuned mirrors — the Advanced fields).
const (
	enrichSourceMusicBrainz = "musicbrainz"
	enrichSourceAtlas       = "atlas"
	enrichSourceCustom      = "custom"
)

// deriveEnrichSource classifies the stored enrich base URLs into the
// Settings picker's source state, returning the Atlas base URL when the
// shape matches. Both inputs are trailing-slash-trimmed defensively —
// applyEnrichBase and Config.Validate already normalize persisted values,
// but env-var overrides (BRIDGE_MUSICBRAINZ_BASE_URL) reach the live config
// unnormalized and must not drop the operator into "custom" over a slash.
func deriveEnrichSource(mbBase, caBase string) (source, atlasURL string) {
	mb := strings.TrimRight(strings.TrimSpace(mbBase), "/")
	ca := strings.TrimRight(strings.TrimSpace(caBase), "/")
	switch {
	case mb == "" && ca == "":
		return enrichSourceMusicBrainz, ""
	case ca != "" && strings.HasSuffix(mb, "/ws/2") && strings.TrimSuffix(mb, "/ws/2") == ca:
		return enrichSourceAtlas, ca
	default:
		return enrichSourceCustom, ""
	}
}

func (s *Server) apiSettingsGet(w http.ResponseWriter, r *http.Request) {
	cfg := s.deps.CfgHolder.Load()
	resp := settingsResponseFromConfig(cfg, s.deps.IsSupervised)
	// Probe sox availability so the Settings UI can warn before the operator
	// enables the feature. Cheap (LookPath + a 2 s --version check inside
	// PrecheckSox); logged-but-swallowed on failure. The JSON API needs only
	// the bool — the page render adds the install/format hint strings.
	if s.deps.UpscalePrecheck != nil {
		ok := s.deps.UpscalePrecheck() == nil
		resp.UpscaleSoxAvailable = &ok
	}
	if hasFLAC, known := s.soxFLACStatus(); known {
		resp.UpscaleSoxHasFLAC = &hasFLAC
	}
	writeJSON(w, http.StatusOK, resp)
}

// soxFLACStatus returns whether the host sox build has FLAC support via the
// nil-safe UpscaleSoxFLAC closure. known is false when the closure isn't
// wired (test harness) OR `sox --help` couldn't be parsed — callers then
// omit the FLAC field rather than asserting a guess.
func (s *Server) soxFLACStatus() (hasFLAC, known bool) {
	if s.deps.UpscaleSoxFLAC == nil {
		return false, false
	}
	return s.deps.UpscaleSoxFLAC()
}

// --- PATCH /api/settings ---

// settingsPatch is a partial update. Pointer fields distinguish "not
// supplied" from "supplied as empty/zero" so the operator can't
// accidentally clear a field by omitting it.
type settingsPatch struct {
	// Backup cadence + retention. Display-only until the settings
	// consolidation; both are pointers so an omitted field is
	// "unchanged" and an explicit 0 (disable the ticker) is a value.
	BackupIntervalHours *int `json:"backupIntervalHours"`
	BackupKeep          *int `json:"backupKeep"`
	// Retention windows. Pointers for the usual reason and a sharper one
	// than most: 0 is the meaningful default ("keep everything"), so an
	// omitted field and an explicit zero must not collapse -- the second
	// is how an operator turns a window back OFF.
	//
	// The Diagnostics page told operators to "set a window in Settings"
	// from the day it shipped, and until now there was no such control:
	// not in this struct, not in settings_apply.go, not in the template,
	// not in ops/settings-apply-semantics.md. The knob was reachable only
	// by hand-editing bridge.yaml or setting a derived env var whose name
	// is printed nowhere.
	RetentionPlaybackHistoryDays    *int    `json:"retentionPlaybackHistoryDays"`
	RetentionDeviceRegistrationDays *int    `json:"retentionDeviceRegistrationDays"`
	LibraryName                     *string `json:"libraryName,omitempty"`
	ListenAddress                   *string `json:"listenAddress,omitempty"`
	AdminAddress                    *string `json:"adminAddress,omitempty"`
	ScanIntervalSec                 *int    `json:"scanIntervalSec,omitempty"`
	UpdateAutoInstall               *bool   `json:"updateAutoInstall,omitempty"`
	UpdateQuietHours                *string `json:"updateQuietHours,omitempty"`
	UpdateCheckIntervalHours        *int    `json:"updateCheckIntervalHours,omitempty"`
	// UpdateCheckEnabled sets update.checkEnabled (backlog B761), compared
	// against the RESOLVED value, since absent is on; only off is written.
	UpdateCheckEnabled *bool `json:"updateCheckEnabled,omitempty"`
	// CustomEndpoints accepts the array form (programmatic clients)
	// or the textarea form via CustomEndpointsText (web UI). Sending
	// both is supported but redundant; the array form wins.
	CustomEndpoints     *[]string `json:"customEndpoints,omitempty"`
	CustomEndpointsText *string   `json:"customEndpointsText,omitempty"`
	// v1.2 Upscale opt-in. Toggling this writes the change
	// to disk; the long-lived transcode.Pool inside `bridge
	// serve` is wired at constructor time, so flipping the
	// flag at runtime triggers a `RestartRequired: true`
	// response.
	UpscaleEnabled *bool `json:"upscaleEnabled,omitempty"`
	// Audio analysis opt-in. Same restart-required contract as
	// upscale — the serve-side `waveform` health flag + /v1/waveform
	// wiring are decided once at startup.
	AnalysisEnabled *bool `json:"analysisEnabled,omitempty"`
	// Smart-playlist generation, on by default since 0.2.0. Live: the
	// daily regenerator is launched once at `bridge serve` startup but
	// reads the running config, as the route and the health flag do, so
	// a save takes effect without a restart (cmd/bridge/main.go).
	SmartPlaylistsEnabled *bool `json:"smartPlaylistsEnabled,omitempty"`
	// OptimizeEnabled sets the CarPlay-optimize gate. The config field
	// is a *bool whose nil defaults to true (EffectiveOptimizeEnabled),
	// so the patch compares against the RESOLVED value — a same-value
	// submit against an unset YAML field skips the restart banner.
	// Restart-required: the optimize closures + health advertisement
	// are resolved once at `bridge serve` startup.
	OptimizeEnabled *bool `json:"optimizeEnabled,omitempty"`
	// DSDRenderEnabled is `upscale.dsdRender.enabled` (default OFF). Live:
	// every DSD gate reads the caps per call; the flip nudges the
	// auto-optimize sweeper so a newly-admitted DSD library starts
	// rendering without waiting for the next tick.
	DSDRenderEnabled *bool `json:"dsdRenderEnabled,omitempty"`

	// AutoOptimizeEnabled toggles background pre-generation of CarPlay
	// variants. HOT-APPLYING (no restartRequired): the sweeper reads the
	// flag on every sweep, and the PATCH nudges it so an off→on flip
	// starts work immediately — the TriggerDuplicatesPass precedent.
	AutoOptimizeEnabled *bool `json:"autoOptimizeEnabled,omitempty"`

	// UploadEnabled hot-applies: the routes are wired unconditionally and
	// the handlers read the flag per request (WIRED vs ACTIVE).
	UploadEnabled *bool `json:"uploadEnabled,omitempty"`

	// AllowDelete hot-applies: the trash manager reads the gate live on
	// every mutating call.
	AllowDelete *bool `json:"allowDelete,omitempty"`
	// LibraryWatchEnabled toggles the fsnotify instant-update watcher.
	// Restart-required: the watcher goroutine is spawned once at
	// `bridge serve` startup (same startup-wired shape as UpscaleEnabled).
	LibraryWatchEnabled *bool `json:"libraryWatchEnabled,omitempty"`
	// CloudCopyEnabled sets cloudCopy.enabled (backlog B2023).
	// Restart-required, both ways. Off writes no key, so that the file stays
	// one a release from before the key loads; an on is asked of
	// Deps.CloudCopyOnSave first.
	CloudCopyEnabled *bool `json:"cloudCopyEnabled,omitempty"`
	// EnrichEnabled and EnrichDeezerEnabled set enrich.enabled and
	// enrich.deezerEnabled (backlog B617). Live: the enricher, the
	// fingerprint gate, the artwork misses and the manifest read them per
	// use. Only off is written; on clears the key, so the file stays one an
	// older binary loads.
	EnrichEnabled       *bool `json:"enrichEnabled,omitempty"`
	EnrichDeezerEnabled *bool `json:"enrichDeezerEnabled,omitempty"`
	// Enrich upstream base-URL overrides. Live: both clients read the base
	// per use (WithLiveBase), their pacing re-derived from it.
	// Config.Validate normalizes (trailing slash) + validates (absolute
	// http/https) these before save.
	EnrichMusicBrainzBaseURL *string `json:"enrichMusicBrainzBaseURL,omitempty"`
	EnrichCoverArtBaseURL    *string `json:"enrichCoverArtBaseURL,omitempty"`
	// AtlasEnabled is the rich-tier Atlas metadata opt-in. Restart-required:
	// the /v1/atlas-ingest + /v1/atlas-meta routes and the atlasEnrichment
	// health flag are wired once at `bridge serve` startup.
	AtlasEnabled *bool `json:"atlasEnabled,omitempty"`
	// AtlasLyricsEnabled is the network lyrics tier's opt-in. HOT-APPLIED: the
	// sweep's sink is wired unconditionally and the flag is read live per tick
	// (config.AtlasConfig.LyricsTierActive), the same predicate /api/jobs
	// renders the card from.
	//
	// Its two halves used to disagree — the sweeper took the flag at boot,
	// inside the `if` that decided whether to wire the sink, while the console
	// read it live. Invisible while a restart was the only way to change the
	// value; adding this field is exactly what would have made it bite, which
	// is why the conversion landed with it rather than after.
	AtlasLyricsEnabled *bool `json:"atlasLyricsEnabled,omitempty"`
	// FingerprintEnabled is the acoustic-fingerprint opt-in. Restart-required:
	// the sweeper goroutine + its fpcalc/key precheck are wired once at
	// `bridge serve` startup (same rationale as UpscaleEnabled).
	FingerprintEnabled *bool `json:"fingerprintEnabled,omitempty"`
	// DuplicatesFilter sets the duplicates.filter suppression policy
	// (highest-quality | same-format | off, case/whitespace-tolerant).
	// HOT-APPLIED: never sets RestartRequired — the handler fires
	// Deps.TriggerDuplicatesPass so the stamping pass re-evaluates
	// immediately.
	DuplicatesFilter *string `json:"duplicatesFilter,omitempty"`
	// FingerprintAPIKey SETS the stored AcoustID application key. nil or
	// blank = keep the current key — the settings form always submits the
	// field, so blank MUST be a no-op or every unrelated save would wipe
	// the stored key. Clearing is deliberately a YAML edit. Trimmed before
	// compare; never echoed back by GET (see FingerprintKeySet).
	FingerprintAPIKey *string `json:"fingerprintApiKey,omitempty"`
	// FingerprintUserKey SETS the stored AcoustID user key by the same rules.
	FingerprintUserKey *string `json:"fingerprintUserKey,omitempty"`
	// PR 4: TailscaleMode dropdown (cli|tsnet|disabled).
	//   - into cli or tsnet: RestartRequired:true (the auto-pilot, the
	//                        built-in node and the listener composition
	//                        are built at startup).
	//   - into disabled:     answered from what this process runs, never
	//                        from the mode saved last (reportTailscaleOff,
	//                        backlog B1839): the cli auto-pilot stops at
	//                        once (Deps.TailscaleDisable), the built-in
	//                        node at the next restart.
	TailscaleMode *string `json:"tailscaleMode,omitempty"`
	// TailscaleUploadDiagnosticLogs sets tailscale.uploadDiagnosticLogs,
	// the operator's consent to the embedded node uploading Tailscale's
	// diagnostic logs (backlog B749). Restart-required: the node applies
	// it to the process (TS_NO_LOGS_NO_SUPPORT) when it is built at
	// startup, and upstream chooses its log transport as the node starts.
	TailscaleUploadDiagnosticLogs *bool `json:"tailscaleUploadDiagnosticLogs,omitempty"`
	// PR 4: MDNSEnabled checkbox. Hot-reloadable in BOTH
	// directions — main.go's mdnsLifecycle.Set(enabled) starts
	// or stops the Bonjour advertiser without a restart.
	// Validate refuses public+true (no LAN to advertise on).
	MDNSEnabled *bool `json:"mdnsEnabled,omitempty"`
	// DLNAEnabled toggles the UPnP/DLNA server. Restart-required:
	// a run of `bridge serve` reads the switch once, as it starts,
	// though the server itself may start later in that run, once there
	// is a network (same rationale as UpscaleEnabled).
	DLNAEnabled *bool `json:"dlnaEnabled,omitempty"`
}

type settingsPatchResponse struct {
	// RestartRequired is the legacy blanket answer, kept indefinitely
	// and DERIVED from Fields (applyReport.needsRestart) rather than
	// tracked beside it. The bridge is open-source and self-hosted, so
	// the set of scripts reading this key is unknowable; carrying it
	// costs one line and deprecating it buys nothing.
	RestartRequired bool `json:"restartRequired"`
	// Fields is the per-field outcome, keyed by the field's JSON tag on
	// settingsPatch. Present for every field the patch SUPPLIED,
	// including ones that turned out to be unchanged. See
	// settings_apply.go for the three statuses and when Reason is set.
	Fields applyReport `json:"fields"`
}

// resolvedDuplicatesFilter renders the effective duplicates.filter for
// the settings surface. A stored value that no longer resolves (only
// possible via a hand-edited bridge.yaml newer than this binary) falls
// back to the raw string so the operator sees what is actually on disk
// rather than a silently-substituted default.
func resolvedDuplicatesFilter(cfg *config.Config) string {
	v, err := cfg.Duplicates.EffectiveFilter()
	if err != nil {
		return cfg.Duplicates.Filter
	}
	return v
}

// errCodeOpenHomePortClash is the settings save's refusal of a listener
// address on the OpenHome surface's port while its opt-in is on
// (openHomePortClashRefusal).
const errCodeOpenHomePortClash = "openhome-port-clash"

// openHomePortClashRefusal is the settings save's answer to a config whose
// listeners take the OpenHome surface's port while output.player.openhome
// is on, err its config.OpenHomePortClash (B612's second round): saved, it
// would have the next start turn the player off (config.PlayerEnabled), so
// it is refused, 409, as the OpenHome switch refuses to turn the opt-in on
// over a clash. It names the setting and the surface's port setting, never
// a port.
func openHomePortClashRefusal(err error) *cfgAbort {
	setting := "an address of the bridge's own listeners"
	var clash *config.OpenHomePortClashError
	if errors.As(err, &clash) {
		setting = clash.Setting
	}
	return &cfgAbort{status: http.StatusConflict, code: errCodeOpenHomePortClash,
		msg: setting + ": casting from the 1-bit app is on (output.player.openhome), and the player's OpenHome " +
			"surface takes that port (output.player.openhomePort), so the bridge would not start the player at its " +
			"next start: nothing was saved. Choose another port, or turn casting off on the Player page first."}
}

// reportTailscaleOff answers a change of the Tailscale mode to disabled from
// what this process runs (Deps.TailscaleRunning), never from the mode saved
// last: serve builds one of the two at startup, and a mode saved since has
// moved neither (backlog B1839). It says whether the cli auto-pilot is to be
// stopped once the change is saved and published. The built-in node counts
// from the moment it is built, its start failed or not, so the reason does not
// say that it is on; and nothing here promises a stop this bridge cannot make.
func (s *Server) reportTailscaleOff(report applyReport) (stopAutoPilot bool) {
	var running config.TailscaleMode
	if s.deps.TailscaleRunning != nil {
		running = s.deps.TailscaleRunning()
	}
	switch {
	case running == config.TailscaleModeDisabled:
		report.live("tailscaleMode")
	case running == config.TailscaleModeCLI && s.deps.TailscaleDisable != nil:
		report.live("tailscaleMode")
		return true
	case running == config.TailscaleModeTsnet:
		report.restartBecause("tailscaleMode",
			"turning the built-in Tailscale node off takes effect at the next restart; "+
				"until then the bridge may stay reachable through it")
	default:
		// Nothing says what runs, or nothing here stops the auto-pilot: words
		// of their own, so that a missing wire does not read as the built-in
		// node's answer.
		report.restartBecause("tailscaleMode",
			"this bridge cannot stop its Tailscale integration while it runs, "+
				"so the change takes effect at the next restart")
	}
	return false
}

func (s *Server) apiSettingsPatch(w http.ResponseWriter, r *http.Request) {
	var p settingsPatch
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, adminMaxBodyBytes)).Decode(&p); err != nil {
		writeError(w, http.StatusBadRequest, errCodeBadJSON, err.Error())
		return
	}

	// Refuse managed fields BEFORE taking the lock or touching the config.
	// Refused, never silently dropped: a control plane that owns a field
	// and a caller that quietly fails to set it is the "reports success
	// and changes nothing" failure the per-field report exists to remove.
	if bad := managedFieldsIn(s.deps.CfgHolder.Load(), p); len(bad) > 0 {
		writeError(w, http.StatusForbidden, "managed-setting",
			"these settings are managed by the control plane on this bridge and cannot be "+
				"changed here: "+strings.Join(bad, ", "))
		return
	}

	// An off of the update check's switch is decided and saved under the
	// install marker's lock (backlog B761's round 3; updater's checksoff.go
	// for the one order of B761's locks), taken here, before the console's
	// lock and the holder's, never under either, and let go once the updater
	// has been told (the deferred release runs after s.mu's unlock): the off
	// lands before an install's decision, which then reads it and refuses, or
	// after its swap, never between the two, and it is refused while the crash
	// rollback of an install on probation would put back a backup that
	// refuses the key. Asked for a PATCH that turns the switch off as the live
	// config stands; the switch turned on by another save between that look
	// and the turn refuses this off in the turn (offGuarded).
	offGuarded := false
	if p.UpdateCheckEnabled != nil && !*p.UpdateCheckEnabled && s.deps.UpdateChecksOffSave != nil &&
		s.deps.CfgHolder.Load().Update.EffectiveCheckEnabled() {
		release, err := s.deps.UpdateChecksOffSave(r.Context())
		if err != nil {
			writeUpdateChecksOffRefusal(w, err)
			return
		}
		defer release()
		offGuarded = true
	}
	// An on of cloudCopy.enabled is decided under the same lock, in the same
	// place, and under one hold of it with an off of the update checks: the
	// lock is one of the kernel's on an open file, and a second ask for it in
	// this save would wait for the first.
	letCloudCopyGo, cloudCopyAsked, err := s.askCloudCopyOn(r.Context(), p.CloudCopyEnabled, offGuarded)
	if err != nil {
		writeCloudCopyOnRefusal(w, err)
		return
	}
	defer letCloudCopyGo()

	s.lockSettingsWrite()
	defer s.mu.Unlock()

	// Mutate + persist via CfgHolder.Update: the clone-from-live →
	// mutate → validate → Save → Store sequence runs under the
	// holder's single write lock, shared with every other config
	// writer (roots add/remove, variants-dir PATCH, UPnP server CRUD),
	// so a concurrent writer committing between two of our steps can't
	// be silently dropped by our Save (2026-07-21 review finding M13).
	// s.mu stays held across the commit AND the side effects below so
	// two concurrent PATCHes fire their hot-reload callbacks in commit
	// order. fn rejections ride back as *cfgAbort; updateErr is either
	// one of those or the Save failure.
	// report is populated INSIDE the Update closure, at the same sites
	// that used to set `restart = true`. Deliberately not derived
	// afterwards from a static field→semantics table: several answers
	// are conditional on this bridge's wiring (no auto-optimize sweeper
	// → the flip cannot hot-apply; which Tailscale backend this process
	// runs), and a table computed outside the closure cannot see any of that.
	report := applyReport{}
	var (
		// stopTailscale: the cli auto-pilot runs and was turned off, so it is
		// told to stop once the save is published (reportTailscaleOff).
		stopTailscale     bool
		mdnsWasEnabled    bool
		mdnsNowEnabled    bool
		duplicatesChanged bool
		// cadenceChanged: a background loop's schedule changed, so the
		// rearm fan-out should wake them to re-read it.
		cadenceChanged bool
		// updateChecksSwitched: update.checkEnabled changed, so the
		// updater is told once the save is published (backlog B761).
		updateChecksSwitched bool
		// fingerprintOn / upscaleOn / analysisOn / optimizeOn /
		// autoOptimizeOn: the toggle was switched ON, so the post-commit
		// block below can check whether the toolchain will actually let
		// it run and say so. autoOptimizeOn is set only where the switch
		// reported `live`, since a restart-bound one already says why.
		fingerprintOn  bool
		upscaleOn      bool
		analysisOn     bool
		optimizeOn     bool
		autoOptimizeOn bool
		// autoOptimizeFlipped: the pre-generation gate changed value.
		// Hot-applies via a sweeper nudge instead of restartRequired.
		autoOptimizeFlipped bool
		// dsdRenderFlipped: the DSD → PCM rendition gate changed value
		// (nudges the same sweeper — a newly-admitted DSD library should
		// start rendering now, not at the next tick). dsdRenderOn: it was
		// switched ON, so the toolchain verdict below applies.
		dsdRenderFlipped bool
		dsdRenderOn      bool
	)
	updateErr := s.deps.CfgHolder.Update(s.deps.CfgPath, func(next *config.Config) error {
		if p.LibraryName != nil {
			// Trimmed and without its control characters, read as runes
			// (config.CleanTypedLibraryName, backlog B744), as Load serves a
			// name a config holds, so the name served live is the one served
			// after a restart. JSON has already replaced any byte that is not
			// UTF-8, so its refusal is for the length alone here.
			v, nameErr := config.CleanTypedLibraryName(*p.LibraryName)
			// A blank name is REFUSED, never stored, and so is one that is
			// nothing but control characters. Stored, it was served
			// as "" live (in /v1/health, and in the name= of every pairing
			// QR, which the app then refuses) and as DefaultLibraryName
			// after a restart, which is what Load serves a config without
			// one: one field, two values (measured 2026-09-27). Taking it as
			// that default here would keep the halves together and replace
			// the operator's name with one nobody chose, and the console
			// sends this field on every Save, so a cleared box is a mistake
			// to report rather than a name to guess.
			if v == "" && nameErr == nil {
				return &cfgAbort{status: http.StatusBadRequest, code: "validate",
					msg: "libraryName: must not be blank (devices show this bridge under it, " +
						"and a pairing code without one does not pair)"}
			}
			// Nor one the pairing code cannot carry: over
			// MaxLibraryNameLength runes (JSON has already replaced any
			// byte that is not UTF-8). Measured 2026-09-27: 257 characters
			// answered 200 `live` and the next QR did not pair. Refused,
			// not cut, for the blank name's reason: the operator typed it,
			// and Normalize cutting it would store a name nobody typed.
			if nameErr != nil {
				return &cfgAbort{status: http.StatusBadRequest, code: "validate",
					msg: "libraryName: " + nameErr.Error()}
			}
			// Compare before assigning: the write is idempotent either
			// way (the stored value is already trimmed), but without the
			// compare a same-value submit could not be reported as
			// `unchanged`.
			if v != next.LibraryName {
				next.LibraryName = v
				// Library name reaches iOS via /v1/health, which reads the live
				// cfg each request — no restart needed.
				report.live("libraryName")
			} else {
				report.unchanged("libraryName")
			}
		}
		if p.ListenAddress != nil {
			if *p.ListenAddress != next.ListenAddress {
				next.ListenAddress = *p.ListenAddress
				report.restart("listenAddress")
			} else {
				report.unchanged("listenAddress")
			}
		}
		if p.AdminAddress != nil {
			if *p.AdminAddress != next.AdminAddress {
				next.AdminAddress = *p.AdminAddress
				report.restart("adminAddress")
			} else {
				report.unchanged("adminAddress")
			}
		}
		if p.ScanIntervalSec != nil {
			if *p.ScanIntervalSec != next.ScanIntervalSec {
				next.ScanIntervalSec = *p.ScanIntervalSec
				// HOT: Scanner.RunPeriodic and the analysis sweeper both
				// read the interval from a provider before each wait, and
				// the cadence rearm below wakes them so the new value
				// binds now rather than after the old interval.
				cadenceChanged = true
				report.live("scanIntervalSec")
			} else {
				report.unchanged("scanIntervalSec")
			}
		}
		if p.BackupIntervalHours != nil {
			// EffectiveIntervalHours resolves nil to 24 while an
			// explicit 0 genuinely disables the ticker, so the compare
			// has to be against the RESOLVED value or every save of an
			// unset field would look like a change and raise the
			// restart banner.
			if *p.BackupIntervalHours != next.Backup.EffectiveIntervalHours() {
				v := *p.BackupIntervalHours
				next.Backup.IntervalHours = &v
				// HOT: runBackupTicker re-reads the interval before each
				// wait, and is started unconditionally so 0 → N has a loop
				// alive to notice.
				cadenceChanged = true
				report.live("backupIntervalHours")
			} else {
				report.unchanged("backupIntervalHours")
			}
		}
		if p.BackupKeep != nil {
			if *p.BackupKeep != next.Backup.EffectiveKeep() {
				next.Backup.Keep = *p.BackupKeep
				// HOT: read at prune time, which is the only moment
				// retention means anything.
				report.live("backupKeep")
			} else {
				report.unchanged("backupKeep")
			}
		}
		// Retention. LIVE with no rearm, exactly like backupKeep beside
		// it: the daily sweeper reads cfg through the runtime holder at
		// the top of every pass, so the next tick sees the change. There
		// is no parked wait to disturb -- the interval is a compile-time
		// const, not a config field.
		//
		// Until this arm existed the sweeper's own "read LIVE on every
		// pass, so a settings change takes effect on the next tick rather
		// than at the next restart" described a capability nothing could
		// reach: the holder only ever moves through this handler, and
		// there is no config-file watcher.
		//
		// Range checking is Config.Validate's, which this handler already
		// runs -- the >= 90 day floor that protects the bounded smart-mix
		// families, and the ceiling that keeps the cutoff arithmetic from
		// overflowing into "delete everything".
		if p.RetentionPlaybackHistoryDays != nil {
			if *p.RetentionPlaybackHistoryDays != next.Retention.PlaybackHistoryDays {
				next.Retention.PlaybackHistoryDays = *p.RetentionPlaybackHistoryDays
				report.live("retentionPlaybackHistoryDays")
			} else {
				report.unchanged("retentionPlaybackHistoryDays")
			}
		}
		if p.RetentionDeviceRegistrationDays != nil {
			if *p.RetentionDeviceRegistrationDays != next.Retention.DeviceRegistrationDays {
				next.Retention.DeviceRegistrationDays = *p.RetentionDeviceRegistrationDays
				report.live("retentionDeviceRegistrationDays")
			} else {
				report.unchanged("retentionDeviceRegistrationDays")
			}
		}
		if p.UpdateAutoInstall != nil {
			if *p.UpdateAutoInstall != next.Update.AutoInstall {
				next.Update.AutoInstall = *p.UpdateAutoInstall
				// HOT: the updater reads this at the top of every poll
				// cycle. Symmetric in both directions — an asymmetry that
				// hot-applied only the OFF direction would be a hidden
				// state machine, and the ON direction cannot surprise
				// anyone: maybeAutoInstall runs only from the poll loop
				// (never from the admin "Check now" path), the cadence
				// floor is 1 h, and the install still has to clear
				// quiet-hours and the in-flight sessions gate.
				report.live("updateAutoInstall")
			} else {
				report.unchanged("updateAutoInstall")
			}
		}
		if p.UpdateQuietHours != nil {
			if *p.UpdateQuietHours != next.Update.QuietHours {
				next.Update.QuietHours = *p.UpdateQuietHours
				// HOT: resolved at the auto-install gate, not at
				// construction.
				report.live("updateQuietHours")
			} else {
				report.unchanged("updateQuietHours")
			}
		}
		if p.UpdateCheckIntervalHours != nil {
			if *p.UpdateCheckIntervalHours != next.Update.CheckIntervalHours {
				next.Update.CheckIntervalHours = *p.UpdateCheckIntervalHours
				// HOT: the poll loop re-reads the cadence before each
				// wait (clamped by the same floor/default New() applies).
				cadenceChanged = true
				report.live("updateCheckIntervalHours")
			} else {
				report.unchanged("updateCheckIntervalHours")
			}
		}
		// update.checkEnabled (backlog B761), compared against the RESOLVED
		// value, since absent is on. HOT: the updater asks the live config at
		// every check's admission and every install's start and decision,
		// and is told of the change once it is published (below), which
		// stops a check or an install under way when it goes off and rearms
		// the poll loop's cadence, asking nothing, when it goes on. Only off
		// is written: on clears the key.
		if p.UpdateCheckEnabled != nil {
			if *p.UpdateCheckEnabled != next.Update.EffectiveCheckEnabled() {
				// An off whose decision under the install marker's lock was
				// not made, the switch read off before the turn and turned
				// on by another save since (B761's round 3): refused whole.
				if !*p.UpdateCheckEnabled && s.deps.UpdateChecksOffSave != nil && !offGuarded {
					return &cfgAbort{status: http.StatusConflict, code: "update-checks-changed",
						msg: "updateCheckEnabled: update checks were turned on by another save while this one was made, " +
							"so this off was not decided under the install marker's lock; nothing was saved: save it again"}
				}
				next.Update.CheckEnabled = enrichSwitchValue(*p.UpdateCheckEnabled)
				updateChecksSwitched = true
				report.live("updateCheckEnabled")
			} else {
				report.unchanged("updateCheckEnabled")
			}
		}
		// Custom endpoints: array form takes precedence; textarea form is
		// split on newlines (also tolerates `,` so curl-driven flat
		// strings work). Validate() runs at the end and prunes invalid
		// entries — we don't reject the whole patch on per-entry typos.
		// Live behaviour: handlers read `cfg.CustomEndpoints` per-request
		// (Endpoints / /v1/health), so config-on-disk + in-memory cfg
		// updates suffice — no restart_required for this field alone.
		// Cert SAN coverage for new entries is operator-driven from the
		// CLI — `bridge cert rotate`, then a re-pair of every device. The
		// console reports the staleness (the Cert tile, `bridge doctor`'s
		// tls-cert-sans line) and deliberately offers no button: rotating
		// from a browser burns every paired device's pin.
		if p.UpscaleEnabled != nil {
			if *p.UpscaleEnabled != next.Upscale.Enabled {
				next.Upscale.Enabled = *p.UpscaleEnabled
				// HOT: the pool is constructed unconditionally and
				// never stopped before shutdown, so the flag decides
				// only whether the feature DOES anything. The health
				// flag, the manifest variant gate and every enqueue
				// path read one shared live predicate.
				upscaleOn = *p.UpscaleEnabled
				report.live("upscaleEnabled")
			} else {
				report.unchanged("upscaleEnabled")
			}
		}
		if p.AnalysisEnabled != nil {
			if *p.AnalysisEnabled != next.Analysis.Enabled {
				next.Analysis.Enabled = *p.AnalysisEnabled
				// HOT, same shape as upscale.
				analysisOn = *p.AnalysisEnabled
				report.live("analysisEnabled")
			} else {
				report.unchanged("analysisEnabled")
			}
		}
		if p.SmartPlaylistsEnabled != nil {
			// Compare against the RESOLVED value: the field is
			// nil-means-on, so a bare nil compare would read an unset
			// config as "off" and every save would look like a change.
			if *p.SmartPlaylistsEnabled != next.SmartPlaylists.EffectiveEnabled() {
				// Persist explicitly — either value is now a choice.
				v := *p.SmartPlaylistsEnabled
				next.SmartPlaylists.Enabled = &v
				// HOT: the API feed gate and the regenerator both read
				// the flag live, and both are wired unconditionally so
				// there is always something there to read it.
				report.live("smartPlaylistsEnabled")
			} else {
				report.unchanged("smartPlaylistsEnabled")
			}
		}
		if p.OptimizeEnabled != nil {
			// Compare against the RESOLVED value (nil YAML pointer
			// defaults to true) so a same-value submit against an
			// unset field doesn't flag a spurious restart. Store a
			// fresh copy, never the decoded patch pointer (mirrors
			// the MDNSEnabled pointer-copy idiom below).
			if *p.OptimizeEnabled != next.Upscale.EffectiveOptimizeEnabled() {
				v := *p.OptimizeEnabled
				next.Upscale.OptimizeEnabled = &v
				// HOT: the health advertisement, the admin projection
				// gate and the pre-generation sweeper all read the flag
				// live. The sweeper is wired unconditionally, like the
				// pool, so off→on has something to start.
				optimizeOn = v
				report.live("optimizeEnabled")
			} else {
				report.unchanged("optimizeEnabled")
			}
		}
		if p.DSDRenderEnabled != nil {
			if *p.DSDRenderEnabled != next.Upscale.DSDRender.Enabled {
				next.Upscale.DSDRender.Enabled = *p.DSDRenderEnabled
				// HOT: the health flag, the `pcm` kind gate, the enqueuer,
				// the coordinator walks and the sweeper all read the caps
				// live (dsdRenderCapsFn). A flip ON is also a nudge — the
				// sweeper's candidate query admits the DSD library from
				// the next sweep, and the operator who just turned it on
				// should not have to wait for the tick to see the Jobs
				// card move (the autoOptimizeEnabled precedent).
				dsdRenderFlipped = true
				dsdRenderOn = *p.DSDRenderEnabled
				report.live("dsdRenderEnabled")
			} else {
				report.unchanged("dsdRenderEnabled")
			}
		}
		if p.AllowDelete != nil {
			if *p.AllowDelete != next.Library.AllowDelete {
				next.Library.AllowDelete = *p.AllowDelete
				if s.deps.TrashManager == nil {
					report.restartBecause("allowDelete",
						"the trash subsystem is not wired on this bridge, "+
							errMsgPersistedNeedsRestart)
				} else {
					report.live("allowDelete")
				}
			} else {
				report.unchanged("allowDelete")
			}
		}
		if p.UploadEnabled != nil {
			if *p.UploadEnabled != next.Upload.Enabled {
				next.Upload.Enabled = *p.UploadEnabled
				// Live in the strict sense: the handlers read
				// cfg.Upload.Enabled from the runtime holder on every
				// request, and the upload manager is wired at boot
				// regardless. Nothing to nudge and nothing to restart.
				if s.deps.Upload == nil {
					report.restartBecause("uploadEnabled",
						"the upload subsystem is not wired on this bridge, "+
							errMsgPersistedNeedsRestart)
				} else {
					report.live("uploadEnabled")
				}
			} else {
				report.unchanged("uploadEnabled")
			}
		}
		if p.AutoOptimizeEnabled != nil {
			if *p.AutoOptimizeEnabled != next.Upscale.AutoOptimize.Enabled {
				next.Upscale.AutoOptimize.Enabled = *p.AutoOptimizeEnabled
				// Hot-applies WHEN A SWEEPER EXISTS: it reads this flag live on
				// every sweep, so the only thing a flip needs is a nudge (fired
				// after the config is persisted and published — see the nudge
				// block at the end of this handler). Same shape as
				// duplicates.filter.
				//
				// With no sweeper wired the persisted value cannot take effect
				// until a restart, so the honest answer is the banner. Reporting
				// a silent success there would have the operator flip the switch,
				// see nothing happen, and have nothing to act on. serve wires the
				// sweeper on every bridge since #781, whatever the switches say,
				// so this branch is a harness's; it named "no upscale pool at
				// boot, or the optimize kind opted out" as its causes until
				// 2026-09-29, neither of which leaves the sweeper unwired now.
				autoOptimizeFlipped = true
				if s.deps.TriggerAutoOptimizeSweep == nil {
					report.restartBecause("autoOptimizeEnabled",
						"no auto-optimize sweeper is wired on this bridge, "+
							errMsgPersistedNeedsRestart)
				} else {
					autoOptimizeOn = *p.AutoOptimizeEnabled
					report.live("autoOptimizeEnabled")
				}
			} else {
				report.unchanged("autoOptimizeEnabled")
			}
		}
		if p.LibraryWatchEnabled != nil {
			if *p.LibraryWatchEnabled != next.LibraryWatch.Enabled {
				next.LibraryWatch.Enabled = *p.LibraryWatchEnabled
				// The fsnotify watcher goroutine is spawned once at
				// `bridge serve` startup; there is no runtime
				// start/stop hook, so a flip needs a restart in both
				// directions. Idempotent same-value submissions skip
				// the banner.
				report.restart("libraryWatchEnabled")
			} else {
				report.unchanged("libraryWatchEnabled")
			}
		}
		// cloudCopy.enabled (backlog B2023): serve starts the sign-in to 1-bit
		// Cloud once, with its plan and its copy, so a flip waits for a restart
		// both ways.
		if p.CloudCopyEnabled != nil {
			switch on := *p.CloudCopyEnabled; {
			case on == next.CloudCopy.Enabled:
				report.unchanged("cloudCopyEnabled")
			case on && !cloudCopyAsked && s.deps.CloudCopyOnSave != nil:
				// The switch was on at the look before the turn, so nothing was
				// asked, and another save has turned it off since.
				return &cfgAbort{status: http.StatusConflict, code: "cloud-copy-changed",
					msg: `"Copy music to 1-bit Cloud" was turned off by another save while this one was made. ` +
						"Nothing was saved: save it again"}
			default:
				next.CloudCopy.Enabled = on
				report.restart("cloudCopyEnabled")
			}
		}
		// enrich.enabled and enrich.deezerEnabled (backlog B617), compared
		// against the RESOLVED value, since absent is on. HOT: the enricher,
		// the fingerprint gate, the artwork misses and the manifest read both
		// through serve's live closures, so a switch-off stops the enricher's
		// batch under way within a second (and Deezer's next request), and a
		// switch-on resumes at the enricher's next poll. Only off is written:
		// on clears the key, so the file goes back to what an older binary
		// loads.
		if p.EnrichEnabled != nil {
			if *p.EnrichEnabled != next.Enrich.EffectiveEnabled() {
				next.Enrich.Enabled = enrichSwitchValue(*p.EnrichEnabled)
				report.live("enrichEnabled")
			} else {
				report.unchanged("enrichEnabled")
			}
		}
		if p.EnrichDeezerEnabled != nil {
			if *p.EnrichDeezerEnabled != next.Enrich.EffectiveDeezerEnabled() {
				next.Enrich.DeezerEnabled = enrichSwitchValue(*p.EnrichDeezerEnabled)
				report.live("enrichDeezerEnabled")
			} else {
				report.unchanged("enrichDeezerEnabled")
			}
		}
		// Enrich upstream base URLs (#406's config). Trim to match
		// normalizeBaseURL so a re-submit of the stored value doesn't spuriously
		// flag a change; Config.Validate() below does the authoritative
		// normalize + http(s) validation.
		applyEnrichBase := func(field string, in *string, dst *string) {
			if in == nil {
				return
			}
			if v := strings.TrimRight(strings.TrimSpace(*in), "/"); v != *dst {
				*dst = v
				// HOT: both clients read the base per use, and re-derive
				// their politeness pacing from the same live value — a
				// live base with a frozen interval would hammer public
				// MusicBrainz at the self-hosted rate the moment an
				// operator cleared the mirror URL.
				report.live(field)
			} else {
				report.unchanged(field)
			}
		}
		applyEnrichBase("enrichMusicBrainzBaseURL", p.EnrichMusicBrainzBaseURL, &next.Enrich.MusicBrainzBaseURL)
		applyEnrichBase("enrichCoverArtBaseURL", p.EnrichCoverArtBaseURL, &next.Enrich.CoverArtBaseURL)
		if p.AtlasEnabled != nil {
			if *p.AtlasEnabled != next.Atlas.Enabled {
				next.Atlas.Enabled = *p.AtlasEnabled
				// Restart-required: the /v1/atlas-ingest + /v1/atlas-meta routes
				// and the atlasEnrichment health flag are wired once at startup.
				// Idempotent same-value submits skip the banner.
				report.restart("atlasEnabled")
			} else {
				report.unchanged("atlasEnabled")
			}
		}
		if p.AtlasLyricsEnabled != nil {
			if *p.AtlasLyricsEnabled != next.Atlas.LyricsEnabled {
				next.Atlas.LyricsEnabled = *p.AtlasLyricsEnabled
				// HOT: the sweep reads the flag per tick.
				//
				// The reason names THIS bridge's runtime state rather than
				// restating the rule — the tier rides the harvest credential,
				// so on a bridge without one the save is applied-but-inert and
				// saying nothing would be the confident-wrong answer. On a
				// bridge that has one there is nothing to add, and twenty
				// near-identical strings is how the informative ones get
				// skipped.
				// The reason is only for someone turning it ON into a bridge
				// that cannot run it. Reported on the way OFF as well, it told
				// an operator who had just deliberately disabled the tier that
				// their save needed two other settings — advice about a thing
				// they had asked to stop. (Gemini on #894.)
				switch {
				case !*p.AtlasLyricsEnabled, next.Atlas.LyricsTierActive():
					report.live("atlasLyricsEnabled")
				default:
					report.liveWithReason("atlasLyricsEnabled",
						"saved, but the lyrics sweep needs Atlas enrichment and harvest turned on as well")
				}
			} else {
				report.unchanged("atlasLyricsEnabled")
			}
		}
		if p.FingerprintEnabled != nil {
			if *p.FingerprintEnabled != next.Fingerprint.Enabled {
				next.Fingerprint.Enabled = *p.FingerprintEnabled
				// HOT: the sweeper, the enricher's acoustic gate and the
				// Jobs card share one live predicate, and the fpcalc
				// probe behind it is lazy + cached rather than a boot
				// snapshot.
				//
				// `live` even when fpcalc is missing, with a reason: the
				// SETTING did apply, a restart would not help, and the
				// degraded state is what a bridge booting with the
				// feature on and no fpcalc already reports. Answering
				// `restart` there would send the operator to bounce a
				// bridge that would come back identically inert.
				fingerprintOn = *p.FingerprintEnabled
				report.live("fingerprintEnabled")
			} else {
				report.unchanged("fingerprintEnabled")
			}
		}
		if p.DuplicatesFilter != nil {
			trial := config.DuplicatesConfig{Filter: *p.DuplicatesFilter}
			resolved, derr := trial.EffectiveFilter()
			if derr != nil {
				return &cfgAbort{status: http.StatusBadRequest, code: "validate", msg: derr.Error()}
			}
			if cur, _ := next.Duplicates.EffectiveFilter(); cur != resolved {
				// Store the CANONICAL value (the UI is a select; there is
				// no operator formatting to preserve). Hot-applied: the
				// post-Update hook nudges the stamping sweeper — this is
				// deliberately NOT a restart flag, unlike every other
				// feature toggle, because the pass is DB-only and reads
				// its policy per run.
				next.Duplicates.Filter = resolved
				duplicatesChanged = true
				report.live("duplicatesFilter")
			} else {
				report.unchanged("duplicatesFilter")
			}
		}
		// The two AcoustID keys, by one set of rules.
		applyAcoustIDKey := func(field string, in *string, dst *string) error {
			if in == nil {
				return nil
			}
			// Blank = keep current (the form always submits the field);
			// clearing a stored key is deliberately a YAML edit. Both the
			// blank case and a re-submit of the stored key report
			// `unchanged` — nothing was written either way, and the
			// alternative (omitting the field) would leave a caller unable
			// to distinguish "you sent it and it was a no-op" from "you
			// forgot to send it".
			report.unchanged(field)
			if v := strings.TrimSpace(*in); v != "" && v != *dst {
				if len(v) > maxFingerprintKeyLen {
					return &cfgAbort{status: http.StatusBadRequest, code: "validate",
						msg: fmt.Sprintf("%s: implausibly long (%d bytes; AcoustID keys are short tokens)", field, len(v))}
				}
				*dst = v
				// HOT: the AcoustID client reads both keys per lookup, so
				// a freshly registered key binds on the next one —
				// including on a bridge that booted with no key at all,
				// where the sweeper simply reported itself degraded.
				// ACOUSTID_API_KEY and ACOUSTID_USER_KEY env, when set,
				// still win over the stored values (ResolvedAPIKey,
				// ResolvedUserKey).
				report.live(field)
			}
			return nil
		}
		if err := applyAcoustIDKey("fingerprintApiKey", p.FingerprintAPIKey, &next.Fingerprint.APIKey); err != nil {
			return err
		}
		if err := applyAcoustIDKey("fingerprintUserKey", p.FingerprintUserKey, &next.Fingerprint.UserKey); err != nil {
			return err
		}
		// Both forms report under `customEndpoints`: the array form wins
		// when both are sent, so reporting the textarea form under its own
		// key would name a field that did not decide the outcome.
		//
		// The VERDICT is deferred until after NormalizeAndValidate below,
		// which prunes invalid entries. Deciding here would report `live`
		// for a request whose entries validation then dropped — the saved
		// list unchanged, the response claiming otherwise, which is the one
		// answer worse than no answer for a control plane reconciling
		// desired state.
		var customEndpointsBefore []string
		customEndpointsTouched := false
		if p.CustomEndpoints != nil || p.CustomEndpointsText != nil {
			customEndpointsBefore = slices.Clone(next.CustomEndpoints)
			customEndpointsTouched = true
			if p.CustomEndpoints != nil {
				next.CustomEndpoints = *p.CustomEndpoints
			} else {
				next.CustomEndpoints = splitCustomEndpointsText(*p.CustomEndpointsText)
			}
			// A typed entry carrying a user name, password, query or
			// fragment is refused, whole, before anything is written
			// (backlog B54): /v1/health publishes the list to any caller,
			// and Normalize would store it without them, a URL nobody
			// typed. The stored list is already without them (Normalize
			// ran when it was loaded), so a console that sends back what
			// it showed is never refused here.
			if err := config.CheckCustomEndpoints(next.CustomEndpoints); err != nil {
				return &cfgAbort{status: http.StatusBadRequest, code: "validate", msg: err.Error()}
			}
		}

		// PR 4 — Tailscale mode dropdown. A change into cli or tsnet is
		// RestartRequired: the auto-pilot, the built-in node and the
		// listener composition need a clean boot. A change to disabled is
		// answered from what this process runs (reportTailscaleOff).
		// Same posture-default rule from applyDefaults applies on
		// validation: the new value is taken literally (empty string
		// is rejected by EffectiveMode → caught by next.Validate
		// below if user typoed).
		if p.TailscaleMode != nil {
			prevMode, _ := next.Tailscale.EffectiveMode()
			// Empty payload is ambiguous: EffectiveMode() resolves
			// "" to "cli" (historical default), but applyDefaults
			// sets it to "disabled" in public mode. The PATCH
			// surface tolerates whitespace but rejects the bare-
			// empty form so an operator who accidentally clears the
			// dropdown doesn't silently flip into the wrong mode.
			// (Gemini medium on PR #294 caught the divergence.)
			trimmed := strings.TrimSpace(*p.TailscaleMode)
			if trimmed == "" {
				return &cfgAbort{status: http.StatusBadRequest, code: "validate",
					msg: "tailscaleMode: must be one of cli|tsnet|disabled (empty payload not accepted — would silently differ between loopback and public defaults)"}
			}
			next.Tailscale.Mode = trimmed
			newMode, modeErr := next.Tailscale.EffectiveMode()
			if modeErr != nil {
				return &cfgAbort{status: http.StatusBadRequest, code: "validate", msg: modeErr.Error()}
			}
			switch {
			case newMode == prevMode:
				report.unchanged("tailscaleMode")
			case newMode == config.TailscaleModeDisabled:
				stopTailscale = s.reportTailscaleOff(report)
			default:
				// Name the transition: a bare "restart" would drop the
				// only fact a reader needs to understand why a change to
				// disabled can get a different answer than this did.
				report.restartBecause("tailscaleMode", fmt.Sprintf(
					"the %s → %s transition rewires the Tailscale auto-pilot and the "+
						"listener composition, both of which are built at startup",
					prevMode, newMode))
			}
		}
		// The embedded node reads the consent as it is built at startup,
		// and upstream picks its log transport as the node starts, so a
		// change waits for a restart in every mode.
		if p.TailscaleUploadDiagnosticLogs != nil {
			if *p.TailscaleUploadDiagnosticLogs != next.Tailscale.UploadDiagnosticLogs {
				next.Tailscale.UploadDiagnosticLogs = *p.TailscaleUploadDiagnosticLogs
				report.restart("tailscaleUploadDiagnosticLogs")
			} else {
				report.unchanged("tailscaleUploadDiagnosticLogs")
			}
		}
		if p.DLNAEnabled != nil {
			if *p.DLNAEnabled != next.DLNA.Enabled {
				next.DLNA.Enabled = *p.DLNAEnabled
				// `bridge serve` reads the switch once, as it starts, and
				// binds the DLNA HTTP listener + SSDP advertisers then or
				// once there is a network (dlna_wiring.startDLNAIfEnabled).
				// A live flip would have to spin up / tear down the
				// listener and the per-interface SSDP advertisers — same
				// startup-wired shape as upscaleEnabled, so restart-required
				// is the honest answer rather than a partial hot-apply.
				report.restart("dlnaEnabled")
			} else {
				report.unchanged("dlnaEnabled")
			}
		}
		// PR 4 — mDNS toggle. Hot-reloadable in BOTH directions.
		mdnsWasEnabled = next.EffectiveMDNSEnabled()
		mdnsNowEnabled = mdnsWasEnabled
		if p.MDNSEnabled != nil {
			v := *p.MDNSEnabled
			next.MDNS.Enabled = &v
			mdnsNowEnabled = v
			switch {
			case mdnsNowEnabled == mdnsWasEnabled:
				report.unchanged("mdnsEnabled")
			case s.deps.MDNSToggle == nil:
				// Same honesty rule as the auto-optimize sweeper: with no
				// lifecycle wired the persisted value cannot take effect
				// in this process, so say so rather than report a success
				// the operator would watch fail to happen.
				report.restartBecause("mdnsEnabled",
					"no mDNS lifecycle is wired on this bridge, so the persisted "+
						"value cannot take effect until a restart")
			default:
				report.live("mdnsEnabled")
			}
		}

		// Validate first so an invalid request answers 400 even if its port
		// also clashes. This pass is quiet: a candidate refused below must
		// neither log a warning nor change the process-wide player-off reason.
		// It runs on a clone so the saved candidate still receives the normal
		// warnings and canonicalisation after the clash check.
		if err := config.Clone(next).NormalizeAndValidateQuiet(); err != nil {
			return &cfgAbort{status: http.StatusBadRequest, code: "validate", msg: err.Error()}
		}
		// A save the next start would refuse is refused (B612's second
		// round). Judge the whole candidate, never the sockets serve bound
		// from its boot snapshot (config.PlayerEnabledAsBooted).
		if next.Output.Player.OpenHome {
			if err := next.OpenHomePortClash(); err != nil {
				return openHomePortClashRefusal(err)
			}
		}
		// NormalizeAndValidate, not bare Validate: this path PERSISTS `next`,
		// so it depends on the canonicalisation (customEndpoints prune, enrich
		// base-URL trimming, autocert-domain trim) landing on the saved YAML.
		// `next` is the fresh clone of the live snapshot Update hands this fn.
		if err := next.NormalizeAndValidate(); err != nil {
			return &cfgAbort{status: http.StatusBadRequest, code: "validate", msg: err.Error()}
		}
		// Now that pruning has run, compare what was actually SAVED against
		// what was there before. Read per request by the /v1/health handler
		// — `api.(*Server).ReachableEndpoints`, which is also what the
		// pairing QR and the console's endpoints panel go through since
		// #936 — off the live snapshot, so a real change is live. (It said
		// `advertise.Endpoints()` here; that walk stopped being the reader
		// in #269.)
		if customEndpointsTouched {
			if slices.Equal(next.CustomEndpoints, customEndpointsBefore) {
				report.unchanged("customEndpoints")
			} else {
				report.live("customEndpoints")
			}
		}
		return nil
	})
	if updateErr != nil {
		writeCfgUpdateErr(w, updateErr)
		return
	}

	// Fire hot-reload side effects AFTER persisting + publishing
	// the new config. Order matters: the mdns-toggle + tailscale-
	// disable callbacks read the same RuntimeConfig (via cfgHolder)
	// for their up-to-date view, and we want them to see the
	// already-Store'd next snapshot.
	if stopTailscale {
		s.deps.TailscaleDisable()
	}
	if p.MDNSEnabled != nil && mdnsNowEnabled != mdnsWasEnabled && s.deps.MDNSToggle != nil {
		s.deps.MDNSToggle(mdnsNowEnabled)
	}
	if duplicatesChanged && s.deps.TriggerDuplicatesPass != nil {
		s.deps.TriggerDuplicatesPass()
	}
	// Rearm AFTER the new config is persisted and published, so a loop
	// woken by this reads the new value rather than racing the Store.
	if cadenceChanged && s.deps.TriggerCadenceRearm != nil {
		s.deps.TriggerCadenceRearm()
	}
	// The update check's switch, likewise only once the change is saved and
	// published (backlog B761): a save that failed returned above, having
	// changed nothing, and the updater reads the switch from the config it
	// is told of.
	if updateChecksSwitched && s.deps.UpdateChecksSwitched != nil {
		s.deps.UpdateChecksSwitched()
	}
	// Fingerprint turned ON: the setting applied, but whether anything
	// will RUN depends on a toolchain this bridge may not have. Say so
	// here rather than leaving the operator to notice on the Jobs card
	// that the switch they just moved did nothing.
	//
	// Attached to a `live` status, not a `restart` one: the value did
	// take effect and a bounce would change nothing. This is the honesty
	// rule applied to the case where the obstacle is not the wiring.
	if fingerprintOn && s.deps.FingerprintDegraded != nil {
		if why := s.deps.FingerprintDegraded(); why != "" {
			report.set("fingerprintEnabled", applyLive, fingerprintDegradedMessage(why))
		}
	}
	// Same shape for the sox-backed features: the setting applied, but
	// whether anything RUNS depends on a toolchain this bridge may not
	// have. A restart would not install sox, so `live` is the honest
	// status — with a reason, so the operator is not left watching a
	// switch they just moved do nothing. The CarPlay kind and its
	// pre-generation read the upscale gate, sox included, since
	// 2026-09-28; before that the sweeper ran without sox, and a switch
	// turned on here answered a bare `live` while every job it queued
	// failed.
	if hasFLAC, known := s.soxFLACStatus(); s.deps.UpscalePrecheck != nil {
		soxErr := s.deps.UpscalePrecheck()
		if why := soxDegradedMessage(soxErr, hasFLAC, known); why != "" {
			if upscaleOn {
				report.set("upscaleEnabled", applyLive, why)
			}
			if analysisOn {
				report.set("analysisEnabled", applyLive, why)
			}
			if optimizeOn {
				report.set("optimizeEnabled", applyLive, why)
			}
			if autoOptimizeOn {
				report.set("autoOptimizeEnabled", applyLive, why)
			}
		}
	}
	// The renditions' toolchain verdict, the same shape as the sox one
	// above: the setting applied, but nothing renders without ffmpeg's
	// dsd_* decoders, and a restart would not install them.
	if dsdRenderOn && s.deps.DSDRenderToolchain != nil {
		if ok, why := s.deps.DSDRenderToolchain(); !ok && why != "" {
			report.set("dsdRenderEnabled", applyLive, "saved, but "+why+", so no DSD track will be rendered")
		}
	}
	// Nudge on BOTH directions of the auto-optimize flip. On→off matters
	// as much as off→on: the sweeper re-reads the flag and records a
	// disabled sweep, so the Jobs card reflects the operator's change
	// immediately instead of showing frozen numbers from the last real
	// run until the next tick (which can be hours away).
	if (autoOptimizeFlipped || dsdRenderFlipped) && s.deps.TriggerAutoOptimizeSweep != nil {
		s.deps.TriggerAutoOptimizeSweep()
	}

	writeJSON(w, http.StatusOK, settingsPatchResponse{
		RestartRequired: report.needsRestart(),
		Fields:          report,
	})
}

// upscaleStatsResponse is the JSON shape /api/upscale/stats
// returns. Three sources combined into one tile-friendly
// payload:
//
//   - Live pool counters (workers / queue / inflight / lifetime
//     totals) — present only when the feature is active. The
//     Settings page renders "Feature off" when these are nil.
//   - Cached-variants count + total bytes from `track_variants`.
//     Survives across restarts and reflects the operator's
//     historical conversion work — useful even when the feature
//     is currently off.
//   - Sox-availability probe — same closure as the Settings
//     page consumes so the two surfaces agree about whether
//     the host can run conversions.
type upscaleStatsResponse struct {
	// Enabled is the live upscale gate (the flag AND a usable sox),
	// read through the pool closure: false while the flag is off or
	// sox is unusable, and true again once sox is installed, with no
	// restart.
	Enabled bool `json:"enabled"`
	// SoxAvailable is the sox precheck (on PATH and runnable), read
	// for this snapshot from the one cached probe the gate reads
	// (soxAvailability), so it moves when Enabled does. Nil when the
	// precheck closure isn't wired (test harnesses).
	SoxAvailable *bool `json:"soxAvailable,omitempty"`
	// Pool reports the live worker-pool snapshot. Nil while the
	// live upscale gate is closed: the Deps closure answers nil
	// then, although the pool itself runs on every bridge (#781).
	// This said "no pool to query" until 2026-09-29.
	Pool *UpscalePoolStats `json:"pool,omitempty"`
	// SuppressedFailures counts sources sidelined by the transcode-failure
	// debounce (migration v39): repeated failures on the same file version.
	// Surfaced so a backlog that never reaches zero has a visible reason
	// instead of looking stuck, and so the operator knows there is something
	// to retry. Admin-only — the public /v1/upscale/stats DTO is a separate
	// type and deliberately unchanged, so no protocol implications.
	SuppressedFailures int `json:"suppressedFailures"`
	// CachedVariants is the number of rows in `track_variants`
	// — represents historical conversion work that survives
	// across restarts and a feature-flag round trip. May be
	// non-zero even when `Enabled` is false (operator
	// disabled the feature without running --gc).
	CachedVariants int `json:"cachedVariants"`
	// CachedBytes is the total size of all sidecar files,
	// summed from `track_variants.size_bytes`. Helps the
	// operator gauge disk usage before deciding to re-enable
	// or `--gc`.
	CachedBytes int64 `json:"cachedBytes"`
	// Per-kind split of CachedVariants / CachedBytes. The combined
	// totals above conflated upscale + optimize variants — a library
	// with only CarPlay-optimize sidecars still showed them all under
	// "cached variants", reading as upscaled work that never happened.
	// These four fields let the Settings → Audio quality tile show
	// "Upscaled: N (X)" and "Optimized: M (Y)" honestly; they sum to
	// the combined totals. Populated from `Store.VariantStatsByKind`.
	UpscaledVariants  int   `json:"upscaledVariants"`
	UpscaledBytes     int64 `json:"upscaledBytes"`
	OptimizedVariants int   `json:"optimizedVariants"`
	OptimizedBytes    int64 `json:"optimizedBytes"`
	// StoragePath is the absolute on-disk directory the
	// runtime pool writes converted sidecars to. Same value
	// surfaced on /api/settings.upscaleStoragePath; included
	// here too so the Settings page's live "Upscale stats"
	// tile and the Library Inspector's drawer can render
	// "Stored at <path>" without a second handler round
	// trip. Computed via `cfg.Upscale.EffectiveVariantsDir(cfg.DataDir)`
	// — always populated regardless of whether the pool
	// itself is running.
	StoragePath string `json:"storagePath,omitempty"`
}

// apiUpscaleStats: GET /api/upscale/stats
//
// Returns a snapshot of the upscale feature's runtime + on-disk
// state. Used by the Settings page tile that shows "12 cached
// variants (4.2 GB) — 3 jobs in flight". Cheap (single SQL
// COUNT + a mutex-protected pool snapshot + a TTL-cached sox
// precheck); fires on dashboard refresh every 5 s.
//
// **`enabled` reports live runtime state**, NOT the persisted
// config (CodeRabbit major on PR #110). The two diverge when the
// flag is on and sox is unusable, and when the operator has just
// PATCHed `upscaleEnabled = false` while the long-lived Pool stays
// alive (it lives until shutdown whatever the flag says). Both
// surface as `pool == nil` from the Deps closure, which cmd/bridge
// gates on the live upscale gate /v1/health reads (the flag AND a
// usable sox; the flag alone until 2026-09-28, so a bridge without
// sox answered `enabled: true` here); we report
// `enabled = (pool != nil)` so the iOS-facing /v1/health semantics
// and the admin tile agree about what "active" means. The Settings
// PATCH form reads the persisted `cfg.Upscale.Enabled` from
// `/api/settings.upscaleEnabled` separately for the toggle's
// initial state.
func (s *Server) apiUpscaleStats(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.getUpscaleStatsSnapshot(r.Context()))
}

// getUpscaleStatsSnapshot builds the upscale runtime + on-disk snapshot
// shared by the REST handler (apiUpscaleStats) and the SSE `upscale`
// event publisher — the single source of truth, like getStatsSnapshot ↔
// getStatsSSESnapshot. See apiUpscaleStats' doc for the live-vs-persisted
// `enabled` semantics. Cheap: one VariantStatsByKind GROUP BY (small,
// PK-planned table) + a mutex-guarded pool snapshot + the TTL-cached sox
// precheck. No monotonic-per-tick field, so it diff-suppresses cleanly on
// an idle bridge (Enqueued/Done/Failed only move when jobs run).
func (s *Server) getUpscaleStatsSnapshot(ctx context.Context) upscaleStatsResponse {
	cfg := s.deps.CfgHolder.Load()
	var resp upscaleStatsResponse
	resp.StoragePath = cfg.Upscale.EffectiveVariantsDir(cfg.DataDir)
	resp.SoxAvailable = s.soxAvailability()
	if s.deps.UpscaleStats != nil {
		resp.Pool = s.deps.UpscaleStats()
	}
	resp.Enabled = (resp.Pool != nil)
	if s.deps.Manifest != nil {
		// Bound the read so a wedged query can't hold the SSE publisher
		// past snapshotDBTimeout — the connection ctx alone only cancels
		// on client disconnect, not on a slow/stalled query.
		dbCtx, cancel := context.WithTimeout(ctx, snapshotDBTimeout)
		defer cancel()
		// Per-kind split drives both the combined totals (back-compat)
		// and the honest "Upscaled / Optimized" breakdown. One query
		// instead of the prior kind-agnostic CountVariants.
		// Same bounded ctx: one cheap COUNT over the debounce columns, so a
		// stuck backlog shows its reason rather than looking mysterious.
		// Degrades to 0 on error like every other field in this snapshot.
		if n, serr := s.deps.Manifest.SuppressedVariantFailureCount(dbCtx); serr != nil {
			logger.Warn("upscale stats: suppressed failure count", "err", serr)
		} else {
			resp.SuppressedFailures = n
		}
		byKind, err := s.deps.Manifest.VariantStatsByKind(dbCtx)
		if err != nil {
			// Log + degrade: caller still gets the live fields. A SQL
			// failure here should be visible in logs but not turn the
			// whole tile into an error state.
			logger.Warn("upscale stats: variant stats by kind", "err", err)
		} else {
			up := byKind["upscale"]
			opt := byKind["optimize"]
			resp.UpscaledVariants = up.Files
			resp.UpscaledBytes = up.Bytes
			resp.OptimizedVariants = opt.Files
			resp.OptimizedBytes = opt.Bytes
			// Combined totals sum every kind (including a stray
			// "unknown" bucket) so the back-compat fields still
			// account for all rows the way CountVariants did.
			for _, st := range byKind {
				resp.CachedVariants += st.Files
				resp.CachedBytes += st.Bytes
			}
		}
	}
	return resp
}

// soxAvailability is the sox precheck for one stats snapshot: true
// when sox is on PATH and runnable, nil when no precheck closure is
// wired (test harnesses).
//
// It reads UpscalePrecheck every time and keeps no cache of its own.
// cmd/bridge wires the one TTL-cached probe that the upscale and
// analysis gates read too, so the snapshot's `enabled` and
// `soxAvailable` come from the same probe, and a second cache here
// could only lag it. One did, until 2026-09-28: a 30 s cache on top of
// the shared one answered a probe older than the gate's, so for up to
// 30 s after sox was installed or removed both stats endpoints said
// `enabled: false` beside `soxAvailable: true`, or the reverse
// (measured on a live bridge: 14 s after sox left the PATH). The cost
// the old cache existed to cap, a `sox --help` per 5 s poll (CodeRabbit
// on PR #110), is the shared cache's to cap: it probes at most once per
// TTL, and a warm read is a mutex and a clock read.
func (s *Server) soxAvailability() *bool {
	if s.deps.UpscalePrecheck == nil {
		return nil
	}
	v := s.deps.UpscalePrecheck() == nil
	return &v
}

// analysisStatsResponse is the JSON shape /api/analysis/stats returns
// (and the SSE `analysis` event payload). Pool and Sweep surface the
// serve-side auto-analysis machinery: the long-lived analyze.Pool's
// counters (same DTO the upscale pool uses — the field sets match
// one-for-one, Dropped aside, ActiveWorkers stays empty) and the
// sweeper's lifecycle.
//
// Pool is present only while Enabled is (the live gate), as the upscale
// tile's is: counters beside an off or degraded badge read as a feature
// that is on and idle. The pool itself runs on every bridge (#781), so
// the closure answers whatever the gate says and getAnalysisStatsSnapshot
// decides, from the read that sets Enabled. Sweep is present whenever
// its closure is wired, which serve does on every bridge: its lines are
// the last run's, which a pass the gate refuses leaves as they were.
// Both closures are nil only in a test harness. This said until
// 2026-09-29 that both were omitted with the feature off because the
// closures were nil then, which #781 ended, and the Jobs card showed the
// pool's counters beside its off badge (backlog B113).
//
// Diff-stable on the SSE tick: no field in Pool/Sweep ticks
// monotonically while idle (NextDueAt moves once per tick arm;
// countdowns are computed browser-side — the PR #107 UptimeSec lesson).
type analysisStatsResponse struct {
	Enabled         bool                `json:"enabled"`
	SoxAvailable    *bool               `json:"soxAvailable,omitempty"`
	CachedWaveforms int                 `json:"cachedWaveforms"`
	CachedBytes     int64               `json:"cachedBytes"`
	StoragePath     string              `json:"storagePath,omitempty"`
	Pool            *UpscalePoolStats   `json:"pool,omitempty"`
	Sweep           *AnalysisSweepState `json:"sweep,omitempty"`
}

// apiAnalysisStats: GET /api/analysis/stats — the admin tile's data
// source for the Audio analysis section. Cheap (one SQL COUNT + the
// TTL-cached sox precheck).
func (s *Server) apiAnalysisStats(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.getAnalysisStatsSnapshot(r.Context()))
}

// getAnalysisStatsSnapshot builds the audio-analysis snapshot shared by
// the REST handler (apiAnalysisStats) and the SSE `analysis` event
// publisher. Cheap (one CountAnalysis COUNT + the TTL-cached sox
// precheck); diff-suppresses cleanly when idle (counts move only after
// `bridge analyze` runs).
func (s *Server) getAnalysisStatsSnapshot(ctx context.Context) analysisStatsResponse {
	cfg := s.deps.CfgHolder.Load()
	var resp analysisStatsResponse
	// Tracks analyze.WaveformDirSubdir ("waveforms"); inlined to avoid
	// an admin → analyze import (config does the same for transcode).
	resp.StoragePath = filepath.Join(cfg.DataDir, "waveforms")
	avail := s.soxAvailability()
	resp.SoxAvailable = avail
	// Enabled is the live analysis gate (`analysisActive`: the flag AND
	// a usable sox, read per call), so the tile agrees with /v1/health's
	// `waveform` flag. Falls back to the persisted-config + sox
	// derivation when the closure isn't wired (test harnesses).
	// (CodeRabbit on #395.)
	if a := s.deps.AnalysisActive; a != nil {
		resp.Enabled = a()
	} else {
		resp.Enabled = cfg.Analysis.Enabled && avail != nil && *avail
	}
	if s.deps.Manifest != nil {
		// Bound the read (see getUpscaleStatsSnapshot) so a stalled
		// query can't pin the SSE publisher past snapshotDBTimeout.
		dbCtx, cancel := context.WithTimeout(ctx, snapshotDBTimeout)
		defer cancel()
		count, bytes, err := s.deps.Manifest.CountAnalysis(dbCtx)
		if err != nil {
			logger.Warn("analysis stats: count analysis", "err", err)
		} else {
			resp.CachedWaveforms = count
			resp.CachedBytes = bytes
		}
	}
	// The pool's counters only while the gate this snapshot read is open,
	// so `pool` and `enabled` cannot disagree within one snapshot. The
	// closure answers whatever the gate says (the pool runs on every
	// bridge), and a second read of the gate there could land on the
	// other side of a flip.
	if ps := s.deps.AnalysisPoolStats; ps != nil && resp.Enabled {
		resp.Pool = ps()
	}
	// The sweeper's last-run lines stay whatever the gate says; its next
	// sweep only while the gate is open, the /api/jobs card's rule
	// (nextSweepWhileOpen), since this frame paints the same line.
	if sw := s.deps.AnalysisSweep; sw != nil {
		if st := sw(); st != nil {
			sweep := *st
			sweep.NextDueAt = nextSweepWhileOpen(resp.Enabled, sweep.NextDueAt)
			resp.Sweep = &sweep
		}
	}
	return resp
}

// apiAnalysisSweep: POST /api/analysis/sweep — queue an out-of-band
// auto-analysis sweep. The trigger only nudges the already-running
// serve-side sweeper goroutine (buffered-1 channel, coalescing), so
// there is nothing to track or cancel here: 202 means "queued" — a
// nudge sent during the sweeper's startup settle window is honored
// once the settle elapses. 503 only when no trigger is wired, which
// serve never leaves unset: it runs the sweeper on every bridge since
// #781, so a nudge while analysis is inactive (the flag off, or no
// usable sox) is accepted and wakes a pass that stands down, recording
// nothing. The console offers the button only while the job is active.
func (s *Server) apiAnalysisSweep(w http.ResponseWriter, _ *http.Request) {
	trigger := s.deps.TriggerAnalysisSweep
	if trigger == nil {
		writeError(w, http.StatusServiceUnavailable, "analysis_unavailable", "audio analysis is not active on this bridge")
		return
	}
	trigger()
	writeJSON(w, http.StatusAccepted, map[string]bool{"triggered": true})
}

// splitCustomEndpointsText parses the textarea form of the custom-
// endpoints field. Tolerates newline OR comma separators (paste-
// friendly curl-from-spreadsheet input) and trims surrounding
// whitespace per entry. Empty entries drop silently. Validation /
// HTTPS-only filtering happens downstream in `cfg.Validate()`.
func splitCustomEndpointsText(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	// Replace commas with newlines so the single Split below handles
	// both delimiters. Two passes would be equivalent; one is faster.
	normalised := strings.ReplaceAll(s, ",", "\n")
	lines := strings.Split(normalised, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

// --- GET /api/updates ---
//
// Returns the cached updater Status. Cheap (mutex-protected snapshot).
// Used by the dashboard tile to refresh "Update available" without
// re-polling GitHub on every browser tick.
//
// When no Updater is wired (test harnesses, future opt-out flag) the
// response is a stub showing the bridge's own version and a
// "not-configured" Channel — the dashboard JS treats this the same as
// "no update info" and hides the tile's action button.
func (s *Server) apiUpdatesGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.getUpdatesSnapshot())
}

// getUpdatesSnapshot returns the cached updater status, or the
// "not-configured" stub when no updater is wired (test harnesses,
// future opt-out flag). Shared by apiUpdatesGet (REST) and
// apiEvents (SSE).
func (s *Server) getUpdatesSnapshot() UpdateStatus {
	if s.deps.Updater == nil {
		return UpdateStatus{
			CurrentVersion: version.ServerVersion,
			Channel:        "not-configured",
		}
	}
	return s.deps.Updater.Status()
}

// --- POST /api/updates/check ---
//
// Forces an out-of-schedule poll. Used by the dashboard's "Check now"
// button. The handler waits for the poll to return so the JSON
// response carries the post-check status — operator gets a single
// round-trip, no second fetch needed.
//
// Uses r.Context() so a browser disconnect cancels the (potentially
// slow) GitHub call rather than letting it run uselessly to completion.
//
// While update checks are off (backlog B761) it asks nothing and answers
// 409 `update-checks-off`, and so does a check the switch stopped under way.
// A check that failed upstream is still a 200, its status's lastError
// saying why.
func (s *Server) apiUpdatesCheck(w http.ResponseWriter, r *http.Request) {
	if s.deps.Updater == nil {
		writeError(w, http.StatusServiceUnavailable, errCodeNoUpdater, errMsgUpdaterNotConfig)
		return
	}
	st, err := s.deps.Updater.CheckNow(r.Context())
	if err != nil {
		code, short := classifyUpdateError(err)
		writeError(w, code, short, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// --- POST /api/updates/install[?force=1] ---
//
// Downloads, verifies, swaps the binary, and arms the rollback
// marker for the most recent release the updater has cached. Does
// NOT trigger restart itself — operator hits the existing
// /api/restart endpoint to actually load the new binary, OR the
// admin UI's "Install & restart" button calls install then restart
// in sequence. Splitting the two keeps the failure modes
// distinguishable in the UI ("install OK but restart hung" vs
// "install failed").
//
// Returns:
//   - 200 with the post-install Status on success
//   - 400 when no update is available
//   - 409 when downloads are inflight (use ?force=1 to override) or
//     another install is already in progress (retry once it finishes),
//     or the install marker's lock cannot be held (`marker-locked`:
//     another process holds it, or the data dir's filesystem keeps no
//     locks; backlog B692), or update checks are off, or were turned off
//     before the install's swap (`update-checks-off`, backlog B761), or
//     another program held a file of the swap past its wait and nothing
//     was installed (`binary-in-use`, backlog B898)
//   - 501 on Windows (Phase B is darwin/linux; Windows is a follow-up)
//   - 403 when the binary path isn't writable (system install needs sudo)
//   - 500 when the bridge's program file is not on disk, left so by the
//     swap's put-back or found so (`recovery-required`), or the install
//     marker could not be put back (`marker-not-restored`; backlog B898)
//   - 502 on download / verify / swap failures
func (s *Server) apiUpdatesInstall(w http.ResponseWriter, r *http.Request) {
	if s.deps.Updater == nil {
		writeError(w, http.StatusServiceUnavailable, errCodeNoUpdater, errMsgUpdaterNotConfig)
		return
	}
	force := r.URL.Query().Get("force") == "1"
	st, err := s.deps.Updater.Install(r.Context(), force)
	if err != nil {
		code, short := classifyUpdateError(err)
		writeError(w, code, short, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// --- POST /api/updates/rollback[?force=1] ---
//
// Restores bridge.bak over the live binary. Used when the operator
// has installed an update but wants to revert before the boot-time
// rollback path would fire (i.e. the new version starts up but
// behaves badly). Requires a recent install attempt — otherwise
// .bak is missing and the rollback fails with a clear message.
//
// Returns:
//   - 204 on success (no body — operator clicks Restart next)
//   - 409 when downloads are inflight (use ?force=1), the install
//     marker's lock cannot be held (`marker-locked`), or the version
//     rolled back from has opened the data dir, so its store may hold
//     what the backup's version does not read (`rollback-refused`;
//     backlog B692), or another program held a file of the rollback past
//     its wait and nothing was rolled back (`binary-in-use`, backlog B898)
//   - 500 when the bridge's program file is not on disk
//     (`recovery-required`) or the install marker could not be put back
//     (`marker-not-restored`; backlog B898)
//   - 501 on Windows
//   - 502 on rollback I/O failure (.bak missing, etc.)
func (s *Server) apiUpdatesRollback(w http.ResponseWriter, r *http.Request) {
	if s.deps.Updater == nil {
		writeError(w, http.StatusServiceUnavailable, errCodeNoUpdater, errMsgUpdaterNotConfig)
		return
	}
	force := r.URL.Query().Get("force") == "1"
	if err := s.deps.Updater.Rollback(r.Context(), force); err != nil {
		code, short := classifyUpdateError(err)
		writeError(w, code, short, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// classifyUpdateError maps the typed sentinel errors the
// UpdateProvider adapter wraps onto sensible HTTP status codes +
// short error codes. The adapter (cmd/bridge/main.go) is
// responsible for wrapping internal/updater's own typed errors with
// the admin-side sentinels (admin.ErrUpdateXxx) via fmt.Errorf
// "%w: …", so this classification stays robust under refactoring of
// the underlying error messages.
//
// PR #42 review (Gemini) flagged the original string-contains
// implementation as fragile — fixed.
func classifyUpdateError(err error) (status int, short string) {
	switch {
	// The three of backlog B898 first, in their precedence: a binary not on
	// disk, then a marker not put back, then a hold that ended an install or
	// a rollback with the binary in place. Their words are the adapter's,
	// fixed and naming no path; it logs the error whole.
	case errors.Is(err, ErrUpdateBinaryMissing):
		return http.StatusInternalServerError, "recovery-required"
	case errors.Is(err, ErrUpdateMarkerNotRestored):
		return http.StatusInternalServerError, "marker-not-restored"
	case errors.Is(err, ErrUpdateBinaryInUse):
		return http.StatusConflict, "binary-in-use"
	case errors.Is(err, ErrUpdateNoUpdate):
		return http.StatusBadRequest, "no-update"
	case errors.Is(err, ErrUpdateActiveSessions):
		return http.StatusConflict, "active-sessions"
	case errors.Is(err, ErrUpdateInstallInFlight):
		return http.StatusConflict, "install-in-flight"
	case errors.Is(err, ErrUpdatePendingRestart):
		// 409, not the default 502: nothing went wrong, the host is in a
		// state where the requested action is the wrong one.
		return http.StatusConflict, "pending-restart"
	case errors.Is(err, ErrUpdateNotSupported):
		return http.StatusNotImplemented, "platform-unsupported"
	case errors.Is(err, ErrUpdatePathNotWritable):
		return http.StatusForbidden, "path-not-writable"
	case errors.Is(err, ErrUpdateConfigRefused):
		// 409: the host's settings are what refuses the install, and the
		// message says which line.
		return http.StatusConflict, "config-refused"
	case errors.Is(err, ErrUpdateConfigCheckFailed):
		return http.StatusBadGateway, "config-check-failed"
	case errors.Is(err, ErrUpdateMarkerLocked):
		// 409: another process holds the install marker's lock, or the data
		// dir's filesystem keeps none; nothing was done (backlog B692).
		return http.StatusConflict, "marker-locked"
	case errors.Is(err, ErrUpdateRollbackRefused):
		// 409: a newer version opened the data dir, so putting the backup
		// back would be a downgrade past its store; nothing was done.
		return http.StatusConflict, "rollback-refused"
	case errors.Is(err, ErrUpdateChecksOff):
		// 409: update checks are off (backlog B761), so the check or the
		// install was refused, or stopped before its swap; the switch is
		// the remedy, and nothing went wrong.
		return http.StatusConflict, "update-checks-off"
	default:
		return http.StatusBadGateway, "install-failed"
	}
}

// lockSettingsWrite takes the console's lock (Server.mu) for a settings PATCH,
// after its look at the update check's switch and, where that look asked for
// it, the install marker's lock. A test that holds the lock is told, through
// testSettingsWriteWaits, that the PATCH found it held and waits: the window
// between the look and the turn, in which another save can turn the switch on
// (B761's round 3). A lock it finds free tells the test nothing. With no
// hook, as in production, it is mu.Lock.
func (s *Server) lockSettingsWrite() {
	if waits := s.testSettingsWriteWaits; waits != nil {
		if s.mu.TryLock() {
			return
		}
		waits()
	}
	s.mu.Lock()
}

// writeUpdateChecksOffRefusal answers a settings PATCH whose off of the update
// check's switch Deps.UpdateChecksOffSave refused (backlog B761's round 3),
// nothing saved, the live settings and the updater as they were: 409 with the
// refusal's code and its words, which name no path and say what to do, for
// the install marker's lock it could not hold (`marker-locked`), a crash
// rollback the off would keep from its backup (`update-checks-off-refused`)
// and a backup that did not answer or an install marker that could not be
// read (`update-checks-off-unchecked`); 503 `stopping` for a wait the
// request's end stopped (serve's stop, which the console's requests take, or
// the client's), in words that say only that it was stopped and what to do,
// since the end does not say what stopped it (round 4); anything else a 500
// in words, logged whole. On the bridge's Windows service a wait behind
// another process's install, whose swap stops the service, is refused at once
// instead, `marker-locked` in the refusal's own words (backlog B831,
// updater.LockForChecksOff).
func writeUpdateChecksOffRefusal(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrUpdateChecksOffLocked):
		writeError(w, http.StatusConflict, "marker-locked", err.Error())
	case errors.Is(err, ErrUpdateChecksOffRefused):
		writeError(w, http.StatusConflict, "update-checks-off-refused", err.Error())
	case errors.Is(err, ErrUpdateChecksOffUnchecked):
		writeError(w, http.StatusConflict, "update-checks-off-unchecked", err.Error())
	case errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
		writeError(w, http.StatusServiceUnavailable, "stopping",
			"update checks were not turned off: the save was stopped before the off was decided, and nothing was "+
				"saved; once the bridge answers, check the switch and turn them off again if they are on")
	default:
		logger.Error("admin: an off of the update check's switch was not decided", "err", err)
		writeError(w, http.StatusInternalServerError, "save-config",
			"update checks were not turned off: whether the off could be saved was not decided, and nothing was saved; "+
				"the bridge log says why")
	}
}

// --- POST /api/restart ---

// apiRestart moved to handlers_restart.go when it gained the drain.

// --- GET /api/pair-qr?data=<url> ---
//
// Renders an arbitrary URL as a QR PNG. Useful for debugging and for the
// admin UI's "re-show QR" flow after a page reload (tokens are never
// stored plaintext on the server, so we can't regenerate the original
// pairing QR — but the admin UI can stash the pairURL in memory and
// repost it here to re-render if the modal needs to reappear).
func (s *Server) apiPairQR(w http.ResponseWriter, r *http.Request) {
	data := r.URL.Query().Get("data")
	if data == "" {
		writeError(w, http.StatusBadRequest, "data-required", "data query param required")
		return
	}
	png, err := qrPNG(data)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "qr", err.Error())
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(png)
}

// --- helpers ---

func writeJSON(w http.ResponseWriter, code int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, code int, short, msg string) {
	if markedForErrorCodes(w) {
		w.Header().Set(directmedia.HeaderErrorCode, short)
	}
	writeJSON(w, code, map[string]string{"error": short, "message": msg})
}
