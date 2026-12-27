package admin

// GET /api/jobs — the Jobs page's aggregated background-activity
// snapshot. One polled endpoint (10 s browser chain, page-visible only)
// carrying the slow-moving per-job state: gates, cadences, last/next
// runs, and the analysis coverage split. LIVE counters deliberately do
// NOT ride here — they arrive on the SSE events the page already
// receives (stats → scanner progress, enrichment, analysis → pool +
// sweep, upscale → batches/worker grid, updates), so this handler stays
// cheap and diff-free-by-construction.
//
// Every section degrades independently: a nil closure omits its
// field(s) rather than failing the response — the Jobs page renders
// whatever the bridge actually runs.

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/integrity"
	"github.com/acoseac/1-bit-bridge/internal/manifest"

	"github.com/acoseac/1-bit-bridge/internal/backup"
)

// analysisCoverageCacheTTL bounds how often the coverage query runs
// under polling. Cheap plain-column SQL, but N tabs × 10 s polls have
// no business re-running it each time.
const analysisCoverageCacheTTL = 30 * time.Second

// lastBackupCacheTTL bounds how often the snapshot directory is walked
// for the jobs card. Matched to analysisCoverageCacheTTL — both back the
// same 10s-polled endpoint, and a backup timestamp moves far more slowly
// than a scan does. An operator-triggered snapshot doesn't wait for it:
// invalidateLastBackup clears the entry directly.
const lastBackupCacheTTL = 30 * time.Second

// backupListTimeout bounds one snapshot listing. Larger than
// snapshotDBTimeout because this is filesystem work whose cost scales
// with the number of retained snapshots — and with a negative
// `backup.keep` the prune deletes no snapshot (its orphan sweep still
// runs; 0 is the default, 7), so that number has no ceiling.
const backupListTimeout = 5 * time.Second

// jobsScanner — the library scanner card. NextScanDue derives from the
// scanner's last full scan + interval (RunPeriodic's static ticker
// cadence); omitted until a first scan has completed.
//
// isScanning and lastFullScan are NOT here, deliberately: the console reads
// both off the /api/stats SSE payload (applyStats), and the jobs card never
// read them from this snapshot — they were two of six fields
// TestEveryJobsFieldIsRenderedSomewhere found being marshalled for nobody
// once it walked leaves instead of containers.
type jobsScanner struct {
	IntervalSec    int        `json:"intervalSec"`
	NextScanDue    *time.Time `json:"nextScanDue,omitempty"`
	WatcherEnabled bool       `json:"watcherEnabled"`
}

// jobsAnalysisCoverage is the analysed-vs-eligible split. Eligible =
// TotalLocal - DSDExcluded - WavPackAPEExcluded - ZeroByteExcluded.
// APPROXIMATE by design
// (scan-time sizes; mtime-stale rows count as analysed) — the sweep
// recorder's last-run counts are the exact per-run truth, and the UI
// shows both. DSD is a permanent by-design exclusion (sox can't decode
// 1-bit DSD), not a backlog — the whole reason this tile exists — and so
// are WavPack and Monkey's Audio, which the bridge serves as they are
// and decodes nothing of (backlog B489).
type jobsAnalysisCoverage struct {
	Eligible           int `json:"eligible"`
	Analysed           int `json:"analysed"`
	Stale              int `json:"stale,omitempty"`
	DSDExcluded        int `json:"dsdExcluded"`
	WavPackAPEExcluded int `json:"wavpackApeExcluded"`
	ZeroByteExcluded   int `json:"zeroByteExcluded"`
	// UnreadableExcluded: sources the decoders refused enough consecutive
	// times to stop being offered. Subtracted from Eligible like the other
	// two exclusions, so the bar can reach 100% on a library that holds a
	// few broken files — a remainder that never drains reads as a stuck job
	// and is what sent an operator to the journal in the first place.
	UnreadableExcluded int `json:"unreadableExcluded"`
}

// jobsAnalysis — the audio-analysis card. Coverage is omitted while the
// live gate is closed (Active false); Sweep is the sweeper's last-run
// state, present whenever its closure is wired, which serve does on
// every bridge (the sweeper runs whatever the gate says, #781; this
// said "omitted when the feature machinery is off" until 2026-09-29).
// The pool's counters are not here: they ride the SSE `analysis`
// event, which leaves them out while the gate is closed. DegradedReason
// explains an enabled-but-inactive state (no usable sox, judged live).
type jobsAnalysis struct {
	Enabled        bool                  `json:"enabled"`
	Active         bool                  `json:"active"`
	DegradedReason string                `json:"degradedReason,omitempty"`
	Sweep          *AnalysisSweepState   `json:"sweep,omitempty"`
	Coverage       *jobsAnalysisCoverage `json:"coverage,omitempty"`
}

// jobsEnrichment — gates only; live pending/matched/missing counts ride
// the existing SSE `enrichment` event. Off is enrich.enabled off (backlog
// B617), which the card's badge reads.
type jobsEnrichment struct {
	Off           bool `json:"off"`
	HarvestActive bool `json:"harvestActive"`
}

// jobsLyrics is the network lyrics tier's card. `Available` reports whether
// the counts could be read at all — a failed read must render as "unknown",
// never as a confident zero, which is the shape a missing availability flag
// produces and the one this console has been bitten by.
type jobsLyrics struct {
	Enabled      bool  `json:"enabled"`
	Available    bool  `json:"available"`
	SyncedRows   int64 `json:"syncedRows"`
	PlainRows    int64 `json:"plainRows"`
	Addressable  int64 `json:"addressable"`
	Instrumental int64 `json:"instrumental"`
	Unavailable  int64 `json:"unavailable"`
	Pending      int64 `json:"pending"`
	Unresolved   int64 `json:"unresolved"`
}

type jobsSmartMixes struct {
	Enabled     bool         `json:"enabled"`
	IntervalSec int          `json:"intervalSec,omitempty"`
	Run         *JobRunState `json:"run,omitempty"`
}

type jobsBackups struct {
	// IntervalHours 0 = ticker disabled by the operator (on-demand
	// snapshots stay available).
	IntervalHours int `json:"intervalHours"`
	Keep          int `json:"keep"`
	// LastBackupAt is when the newest snapshot was written, and
	// LastVerifiedAt when the newest whose database is verified was: the
	// recovery point, apart (backlog B653). NewestDatabase and NewestFiles
	// are the newest snapshot's two verdicts with their reason codes, as
	// every surface words them (backup.StateWords, backup.FilesWords).
	LastBackupAt   *time.Time   `json:"lastBackupAt,omitempty"`
	LastVerifiedAt *time.Time   `json:"lastVerifiedAt,omitempty"`
	NewestDatabase string       `json:"newestDatabase,omitempty"`
	NewestFiles    string       `json:"newestFiles,omitempty"`
	Run            *JobRunState `json:"run,omitempty"`
}

// backupCard is what the jobs card shows of the backups folder, from the
// manifests alone (backup.ReadStatus).
type backupCard struct {
	lastBackupAt, lastVerifiedAt *time.Time
	newestDatabase, newestFiles  string
}

type jobsUpdates struct {
	CheckIntervalHours int  `json:"checkIntervalHours"`
	AutoInstall        bool `json:"autoInstall"`
	// CheckEnabled is update.checkEnabled, resolved (backlog B761): off,
	// the card says "update checks off", hides Check now, and calls
	// auto-install suspended.
	CheckEnabled bool `json:"checkEnabled"`
}

// jobsMaintenance — the low-key maintenance sweepers: whether each runs
// (config/wiring-derived), and, for the two that refuse (the variant
// integrity watcher and the background orphan-sidecar sweep), whether each
// is refusing.
//
// The refusals are the runtime state here. The orphan sweep refuses a tick
// that would reap a stranded tree, that took its counts from a walk that
// could not list part of the variants directory, or whose catalog names no
// sidecar over a directory that holds some; the watcher refuses to delete
// rows that look relocated, and skips every tick over a variants directory
// that reads as unmounted. Neither has an override, and each says so in
// the journal once a day; the chips said "on" throughout (the orphan
// sweep's until 2026-09-28, the watcher's until 2026-09-29), so a bridge
// whose sweep had done nothing for weeks looked healthy. Each kind is a
// KEY (integrity.OrphanRefusalKind, integrity.VariantRefusalKind), worded
// by the console.
type jobsMaintenance struct {
	VariantIntegrityActive bool `json:"variantIntegrityActive"`
	// VariantIntegrityRefusal is the kind of refusal the watcher's current
	// streak is; omitted while it is not refusing, or not running.
	VariantIntegrityRefusal string `json:"variantIntegrityRefusal,omitempty"`
	// VariantIntegrityRefusingSince is when that streak started.
	VariantIntegrityRefusingSince *time.Time `json:"variantIntegrityRefusingSince,omitempty"`
	OrphanSidecarGC               bool       `json:"orphanSidecarGC"`
	// OrphanSidecarGCRefusal is the kind of refusal the sweep's current
	// streak is; omitted while it is not refusing, or not running.
	OrphanSidecarGCRefusal string `json:"orphanSidecarGCRefusal,omitempty"`
	// OrphanSidecarGCRefusingSince is when that streak started.
	OrphanSidecarGCRefusingSince *time.Time `json:"orphanSidecarGCRefusingSince,omitempty"`
	ArtworkCacheLRU              bool       `json:"artworkCacheLRU"`
}

type jobsUPnP struct {
	Enabled           bool `json:"enabled"`
	ConfiguredServers int  `json:"configuredServers"`
}

// jobsDuplicates — the duplicate-stamping card: live policy, the last
// pass's headline numbers (from the persisted summary), and the
// on-demand sweeper's run state. Cadence is implicit (every full scan's
// tail) so there is no interval field.
type jobsDuplicates struct {
	Policy     string       `json:"policy"`
	Stamped    bool         `json:"stamped"`
	Groups     int          `json:"groups"`
	Suppressed int          `json:"suppressed"`
	StampedAt  *time.Time   `json:"stampedAt,omitempty"`
	Run        *JobRunState `json:"run,omitempty"`
}

type jobsSnapshotResponse struct {
	Scanner     jobsScanner          `json:"scanner"`
	Analysis    jobsAnalysis         `json:"analysis"`
	Fingerprint *FingerprintJobState `json:"fingerprint,omitempty"`
	// AutoOptimize is the CarPlay-variant pre-generation card. Pointer +
	// omitempty so a Server with no AutoOptimizeState closure (a test
	// harness) renders no card rather than an empty one; serve wires it
	// on every bridge, the sweeper running whatever the switches say
	// (#781). This said "a bridge without an upscale pool" until
	// 2026-09-29, a bridge #781 retired.
	AutoOptimize *AutoOptimizeJobState `json:"autoOptimize,omitempty"`
	Enrichment   jobsEnrichment        `json:"enrichment"`
	Lyrics       jobsLyrics            `json:"lyrics"`
	Duplicates   jobsDuplicates        `json:"duplicates"`
	SmartMixes   jobsSmartMixes        `json:"smartMixes"`
	Backups      jobsBackups           `json:"backups"`
	Updates      jobsUpdates           `json:"updates"`
	Maintenance  jobsMaintenance       `json:"maintenance"`
	UPnP         jobsUPnP              `json:"upnp"`
}

// apiJobs: GET /api/jobs
func (s *Server) apiJobs(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.getJobsSnapshot(r.Context()))
}

func (s *Server) getJobsSnapshot(ctx context.Context) jobsSnapshotResponse {
	cfg := s.deps.CfgHolder.Load()
	var resp jobsSnapshotResponse

	// Scanner.
	resp.Scanner = jobsScanner{
		IntervalSec:    cfg.ScanIntervalSec,
		WatcherEnabled: cfg.LibraryWatch.Enabled,
	}
	if sc := s.deps.Scanner; sc != nil {
		if last := sc.LastFullScan(); !last.IsZero() && cfg.ScanIntervalSec > 0 {
			due := last.Add(time.Duration(cfg.ScanIntervalSec) * time.Second)
			resp.Scanner.NextScanDue = &due
		}
	}

	// Audio analysis.
	resp.Analysis = jobsAnalysis{Enabled: cfg.Analysis.Enabled}
	if a := s.deps.AnalysisActive; a != nil {
		resp.Analysis.Active = a()
	}
	if resp.Analysis.Enabled && !resp.Analysis.Active {
		resp.Analysis.DegradedReason = "sox_missing"
	}
	if sw := s.deps.AnalysisSweep; sw != nil {
		if st := sw(); st != nil {
			sweep := *st
			sweep.NextDueAt = nextSweepWhileOpen(resp.Analysis.Active, sweep.NextDueAt)
			resp.Analysis.Sweep = &sweep
		}
	}
	if resp.Analysis.Active {
		resp.Analysis.Coverage = s.getAnalysisCoverage(ctx)
	}

	// Fingerprint. Its gate is the card's own `active`, read once by the
	// closure that built it.
	if fp := s.deps.FingerprintState; fp != nil {
		if st := fp(); st != nil {
			card := *st
			card.NextDueAt = nextSweepWhileOpen(card.Active, card.NextDueAt)
			resp.Fingerprint = &card
		}
	}

	// Auto-optimize (CarPlay variant pre-generation), the same way.
	if ao := s.deps.AutoOptimizeState; ao != nil {
		if st := ao(); st != nil {
			card := *st
			card.NextDueAt = nextSweepWhileOpen(card.Active, card.NextDueAt)
			resp.AutoOptimize = &card
		}
	}

	// Enrichment: the worker runs on every bridge, gated live by
	// enrich.enabled (backlog B617); the card links to Settings for the
	// switches and the source picker, and shows live counts from the SSE
	// event. Both fields are CONFIG-derived (enrichmentStateOf).
	st := enrichmentStateOf(cfg)
	resp.Enrichment.Off, resp.Enrichment.HarvestActive = !st.on, st.harvestActive

	// Network lyrics tier. The counts are only READ when the feature is on:
	// they cost a full scan, and a bridge that never enabled this should not
	// pay for it on every poll. Behind lyricsStatsTTL when it is on.
	// The SAME predicate the sweeper reads. Spelling the conjunction out here
	// while the sweeper spelled it out there is what let the two disagree:
	// this side was live, that side was a boot-time `if`.
	resp.Lyrics.Enabled = cfg.Atlas.LyricsTierActive()
	if resp.Lyrics.Enabled {
		if ls := s.lyricsStats(ctx); ls != nil {
			resp.Lyrics.Available = true
			resp.Lyrics.SyncedRows = ls.syncedRows
			resp.Lyrics.PlainRows = ls.plainRows
			resp.Lyrics.Addressable = ls.addressable
			resp.Lyrics.Instrumental = ls.byStatus[manifest.AtlasLyricsInstrumental]
			resp.Lyrics.Unavailable = ls.byStatus[manifest.AtlasLyricsUnavailable]
			resp.Lyrics.Pending = ls.byStatus[manifest.AtlasLyricsPending]
			resp.Lyrics.Unresolved = ls.byStatus[manifest.AtlasLyricsUnresolved]
		}
	}

	// Duplicates stamping. Policy is live config; the headline numbers
	// come from the persisted summary (one scan_state row — cheap on
	// the 10 s poll). A load failure degrades to the policy-only card.
	resp.Duplicates = jobsDuplicates{Policy: resolvedDuplicatesFilter(cfg)}
	if sum, derr := s.deps.Manifest.LoadDupeSummary(ctx); derr == nil && sum != nil {
		resp.Duplicates.Stamped = true
		resp.Duplicates.Groups = sum.Groups
		resp.Duplicates.Suppressed = sum.Suppressed
		st := sum.StampedAt
		resp.Duplicates.StampedAt = &st
	}
	if run := s.deps.DuplicatesSweepRun; run != nil {
		resp.Duplicates.Run = run()
	}

	// Smart mixes. The switch is the regenerator's whole gate, read per
	// run, so it is what the cadence and the next run are withheld on.
	resp.SmartMixes = jobsSmartMixes{Enabled: cfg.SmartPlaylists.EffectiveEnabled()}
	if resp.SmartMixes.Enabled {
		resp.SmartMixes.IntervalSec = int(cfg.SmartPlaylists.EffectiveRegenerateInterval() / time.Second)
	}
	if run := s.deps.SmartMixRun; run != nil {
		if st := run(); st != nil {
			state := *st
			state.NextDueAt = nextSweepWhileOpen(resp.SmartMixes.Enabled, state.NextDueAt)
			resp.SmartMixes.Run = &state
		}
	}

	// Backups.
	resp.Backups = jobsBackups{
		IntervalHours: cfg.Backup.EffectiveIntervalHours(),
		Keep:          cfg.Backup.EffectiveKeep(),
	}
	if run := s.deps.BackupRun; run != nil {
		resp.Backups.Run = run()
	}
	// The newest snapshot, its verdicts, and the newest verified one —
	// covers snapshots from before this process started (the recorder is
	// process-lifetime only). Cached: see getBackupCard.
	card := s.getBackupCard(ctx)
	resp.Backups.LastBackupAt, resp.Backups.LastVerifiedAt = card.lastBackupAt, card.lastVerifiedAt
	resp.Backups.NewestDatabase, resp.Backups.NewestFiles = card.newestDatabase, card.newestFiles

	// Updates. CheckIntervalHours 0 means "updater default" (6 h,
	// updater.DefaultCheckInterval) — resolve it here so the card never
	// shows a literal 0 for a running poller.
	resp.Updates = jobsUpdates{
		CheckIntervalHours: cfg.Update.CheckIntervalHours,
		AutoInstall:        cfg.Update.AutoInstall,
		CheckEnabled:       cfg.Update.EffectiveCheckEnabled(),
	}
	if resp.Updates.CheckIntervalHours <= 0 {
		resp.Updates.CheckIntervalHours = 6
	}

	// Maintenance (display-only). Both sweepers are constructed whenever
	// their interval is positive — the upscale block in cmd/bridge is
	// unconditional since #781, and they reconcile EXISTING sidecars,
	// which is right with the feature off too. These chips used to be
	// gated on UpscaleStats(), which answers nil while `upscale.enabled`
	// is false, so a bridge whose watchers ticked every hour reported
	// them inactive. The interval is the only gate the wiring applies,
	// so it is the only gate here.
	resp.Maintenance = jobsMaintenance{
		VariantIntegrityActive: cfg.VariantSweepInterval() > 0,
		OrphanSidecarGC:        cfg.OrphanSidecarSweepInterval() > 0,
		ArtworkCacheLRU:        cfg.Artwork.CacheMaxBytes > 0,
	}
	// Each refusing sweep's refusal, read from its latch (an atomic
	// snapshot: no lock, no I/O, cheap on the 10 s poll).
	resp.Maintenance.VariantIntegrityRefusal, resp.Maintenance.VariantIntegrityRefusingSince =
		refusalOf(s.deps.VariantSweepStatus, resp.Maintenance.VariantIntegrityActive)
	resp.Maintenance.OrphanSidecarGCRefusal, resp.Maintenance.OrphanSidecarGCRefusingSince =
		refusalOf(s.deps.OrphanSweepStatus, resp.Maintenance.OrphanSidecarGC)

	// UPnP ingest (trigger + detail live on the UPnP page).
	resp.UPnP = jobsUPnP{
		Enabled:           cfg.UPnPUpstream.Enabled,
		ConfiguredServers: len(cfg.UPnPUpstream.Servers),
	}
	return resp
}

// nextSweepWhileOpen is a Jobs card's next-sweep time while the card's
// gate is open, and nil while it is closed (backlog B156).
//
// Every sweeper loop runs on every bridge whatever its gate says (#781),
// and runSweepLoop arms its next pass from the interval alone, so the
// recorder holds a time for a pass the gate will refuse: the analysis,
// fingerprint and CarPlay cards read "Next sweep: in 5h", and the smart
// mixes card "Next run: in 23h", beside an "off" badge (seen in a browser
// on a real serve, 2026-09-29). A pass the gate refuses does nothing, so
// that time is a promise the loop will not keep, which is why
// runSweepLoop's dormant branch clears it. The gate is the card's own
// (`active`, or the smart mixes' switch), read once for the snapshot, so
// the badge and this line cannot disagree. A card whose feature is
// switched on over a missing tool reads closed too: its next pass runs
// only if the tool is back by then, and the card turns active, next time
// and all, within a minute of it coming back. The recorder keeps the
// time; only the payload leaves it out.
func nextSweepWhileOpen(open bool, next *time.Time) *time.Time {
	if !open {
		return nil
	}
	return next
}

// refusalOf reads a refusing sweep's latch for its Jobs line: the kind of
// refusal as a key, and when the streak started. Nothing while the sweep is
// not refusing, and nothing for a sweep that does not run: the status
// closure is nil then, and a refusal left in a latch the interval now says
// is off would describe a sweep that is not there.
func refusalOf[K ~string](status func() integrity.RefusalStatus[K], running bool) (kind string, since *time.Time) {
	if status == nil || !running {
		return "", nil
	}
	st := status()
	if st.Refusing == "" {
		return "", nil
	}
	started := st.Since
	return string(st.Refusing), &started
}

// getBackupCard returns what the jobs card shows of the backups folder,
// cached and single-flighted so concurrent polls collapse to one listing.
//
// backup.ListContext walks every snapshot directory and reads a manifest
// out of each. /api/jobs is polled every 10s per open admin tab, so doing
// that inline — as this did — put unbounded, uncached filesystem work on a
// hot polling path, right beside a database query the same handler was
// careful to bound at 2s. It is also unbounded in the case that matters
// most: with a negative `backup.keep` (0 is the default, 7) the prune
// keeps every snapshot, so the listing grows with them.
//
// The entry stands for lastBackupCacheTTL while the backups folder's
// modification time is the one it was filled at, one stat a poll: a
// snapshot made or removed moves it, and so does a verdict's write
// (backup's stampChange), whichever process made them (backlog B653).
//
// The zero card means "no snapshots, or we couldn't tell" — the card just
// shows dashes, which is the pre-existing behaviour on a listing error.
func (s *Server) getBackupCard(ctx context.Context) backupCard {
	dataDir := s.deps.BackupSources.DataDir
	if dataDir == "" {
		return backupCard{}
	}
	root := filepath.Join(dataDir, backup.BackupsDirName)
	stamp := folderStamp(root)
	fresh := func() bool {
		return !s.lastBackupAt.IsZero() && time.Since(s.lastBackupAt) < lastBackupCacheTTL && s.lastBackupStamp.Equal(stamp)
	}
	s.lastBackupMu.Lock()
	if fresh() {
		card := s.lastBackupCard
		s.lastBackupMu.Unlock()
		return card
	}
	s.lastBackupMu.Unlock()

	v, _, _ := s.lastBackupSF.Do("lastBackup", func() (any, error) {
		s.lastBackupMu.Lock()
		if fresh() {
			card := s.lastBackupCard
			s.lastBackupMu.Unlock()
			return card, nil
		}
		s.lastBackupMu.Unlock()

		// Detached from the request ctx: the result is shared by every
		// queued caller, so one client's hang-up must not synthesize a
		// failure for the rest (the PR #373 singleflight rule).
		listCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), backupListTimeout)
		defer cancel()
		s.lastBackupListings.Add(1)
		st, err := backup.ReadStatus(listCtx, root)
		if err != nil {
			logger.Warn("jobs: backup list", "err", err)
			s.lastBackupMu.Lock()
			card := s.lastBackupCard // last good (possibly zero)
			// Stamp on failure too, so a slow or failing listing backs
			// off for a TTL instead of being retried on every poll.
			s.lastBackupAt, s.lastBackupStamp = time.Now(), stamp
			s.lastBackupMu.Unlock()
			return card, nil
		}
		var card backupCard
		if sn, ok := st.Newest(); ok {
			t := sn.CreatedAt
			card.lastBackupAt = &t
			card.newestDatabase = backup.StateWords(sn.Verdict.DatabaseState, sn.Verdict.DatabaseReasons)
			card.newestFiles = backup.FilesWords(sn.Verdict)
		}
		if sn, ok := st.NewestVerified(); ok {
			t := sn.CreatedAt
			card.lastVerifiedAt = &t
		}
		s.lastBackupMu.Lock()
		s.lastBackupCard = card
		s.lastBackupAt, s.lastBackupStamp = time.Now(), stamp
		s.lastBackupMu.Unlock()
		return card, nil
	})
	if card, ok := v.(backupCard); ok {
		return card
	}
	return backupCard{}
}

// folderStamp is the folder at path's modification time, or the zero time
// where it cannot be read (a folder not made yet).
func folderStamp(path string) time.Time {
	info, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}

// invalidateAnalysisCoverage drops the TTL-cached coverage snapshot so the
// next /api/jobs poll rebuilds it.
//
// Called by the OPERATOR-driven change only — "Retry all", which clears the
// analysis-failure markers. A third strike also changes what the snapshot
// counts (a suppressed track is subtracted from eligible), and is
// deliberately NOT hooked: it is written by the analysis pool, two packages
// away with no handle on this server, and the cost of not hooking it is that
// the bar moves within one TTL instead of immediately. Nobody is watching
// for a strike the way they watch for the button they just pressed — the
// same split invalidateLastBackup makes between an operator snapshot and a
// scheduled one.
func (s *Server) invalidateAnalysisCoverage() {
	s.analysisCoverageMu.Lock()
	s.analysisCoverage = nil
	s.analysisCoverageAt = time.Time{}
	// Bumping the generation is what makes this stick against a query that
	// is ALREADY RUNNING. Clearing the two fields alone is not enough: the
	// in-flight reader holds pre-clear numbers and would publish them a
	// moment later with a fresh timestamp.
	s.analysisCoverageGen++
	s.analysisCoverageMu.Unlock()
}

// invalidateLastBackup drops the cached snapshot timestamp so the next
// poll re-reads it. Called after an operator-triggered snapshot, one that
// failed included, which on a full disk may have removed older ones to make
// room first (backlog B1811): waiting out a TTL there would trade "why is
// the jobs page slow" for "did my backup actually work", and the second
// question is the one that gets answered with refresh-spam.
//
// A snapshot taken by the SCHEDULER is deliberately not hooked: nobody is
// watching for it, so TTL-bounded staleness is fine.
func (s *Server) invalidateLastBackup() {
	s.lastBackupMu.Lock()
	s.lastBackupAt = time.Time{}
	s.lastBackupMu.Unlock()
}

// getAnalysisCoverage returns the TTL-cached analysed-vs-eligible
// split, single-flighted so concurrent polls collapse to one query.
// Serves last-good (possibly nil) on query failure — the tile just
// hides. Mirrors getCompositionSnapshot's shape.
func (s *Server) getAnalysisCoverage(ctx context.Context) *jobsAnalysisCoverage {
	if s.deps.Manifest == nil || s.deps.AnalysisSchemaVersion == "" {
		return nil
	}
	s.analysisCoverageMu.Lock()
	if !s.analysisCoverageAt.IsZero() && time.Since(s.analysisCoverageAt) < analysisCoverageCacheTTL {
		snap := s.analysisCoverage
		s.analysisCoverageMu.Unlock()
		return snap
	}
	s.analysisCoverageMu.Unlock()
	v, _, _ := s.analysisCoverageSF.Do("coverage", func() (any, error) {
		s.analysisCoverageMu.Lock()
		if !s.analysisCoverageAt.IsZero() && time.Since(s.analysisCoverageAt) < analysisCoverageCacheTTL {
			snap := s.analysisCoverage
			s.analysisCoverageMu.Unlock()
			return snap, nil
		}
		// Captured BEFORE the query, compared after. The query runs outside
		// the mutex, so a clear landing while it is in flight would otherwise
		// see its own invalidation overwritten by the pre-clear numbers this
		// call is already holding — with a fresh timestamp, so the stale
		// answer would then be served for a full TTL.
		gen := s.analysisCoverageGen
		s.analysisCoverageMu.Unlock()
		// Detached from the request ctx: the result is shared by every
		// queued caller, so one client's hang-up must not synthesize a
		// failure for the rest (the PR #373 singleflight rule).
		dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), snapshotDBTimeout)
		defer cancel()
		cov, err := s.deps.Manifest.AnalysisCoverage(dbCtx, s.deps.AnalysisSchemaVersion)
		if err != nil {
			logger.Warn("jobs: analysis coverage", "err", err)
			s.analysisCoverageMu.Lock()
			snap := s.analysisCoverage // last good (possibly nil)
			// Stamp on failure too. Without this the TTL never trips
			// after an error, so every 10s poll re-runs a full-table
			// scan that is already failing — most likely because it is
			// slow, which is exactly when hammering it is worst. The
			// cache then backs off for a TTL and retries once.
			s.analysisCoverageAt = time.Now()
			s.analysisCoverageMu.Unlock()
			return snap, nil
		}
		snap := &jobsAnalysisCoverage{
			Eligible: cov.TotalLocal - cov.DSDExcluded - cov.WavPackAPEExcluded -
				cov.ZeroByteExcluded - cov.UnreadableExcluded,
			Analysed:           cov.AnalysedFresh,
			Stale:              cov.AnalysedStale,
			DSDExcluded:        cov.DSDExcluded,
			WavPackAPEExcluded: cov.WavPackAPEExcluded,
			ZeroByteExcluded:   cov.ZeroByteExcluded,
			UnreadableExcluded: cov.UnreadableExcluded,
		}
		s.analysisCoverageMu.Lock()
		if s.analysisCoverageGen != gen {
			// Invalidated while this query was in flight: the numbers
			// describe a library that no longer exists. Return them to THIS
			// caller — they were true when read, and a nil would blank the
			// tile — but do not publish them, so the next poll recomputes
			// rather than serving them for a TTL.
			s.analysisCoverageMu.Unlock()
			return snap, nil
		}
		s.analysisCoverage = snap
		s.analysisCoverageAt = time.Now()
		s.analysisCoverageMu.Unlock()
		return snap, nil
	})
	if snap, ok := v.(*jobsAnalysisCoverage); ok {
		return snap
	}
	return nil
}

// apiFingerprintSweep: POST /api/fingerprint/sweep — the fingerprint
// twin of apiAnalysisSweep. 202 = queued (nudge coalesces; honored
// after the sweeper's settle window), 503 = no trigger wired, which
// serve never leaves unset: a nudge while the feature is inactive is
// accepted and wakes a pass that stands down, as apiAnalysisSweep's
// does.
func (s *Server) apiFingerprintSweep(w http.ResponseWriter, _ *http.Request) {
	trigger := s.deps.TriggerFingerprintSweep
	if trigger == nil {
		writeError(w, http.StatusServiceUnavailable, "fingerprint_unavailable", "acoustic fingerprinting is not active on this bridge")
		return
	}
	trigger()
	writeJSON(w, http.StatusAccepted, map[string]bool{"triggered": true})
}

// apiAutoOptimizeSweep: POST /api/upscale/auto-optimize/sweep — the
// auto-optimize twin of apiAnalysisSweep. 202 = queued (the nudge
// coalesces and is honored after the sweeper's settle window),
// 503 = no trigger is wired, which serve never leaves unset: it runs the
// sweeper on every bridge since #781, whatever the switches say (this
// said "no upscale pool, or the optimize kind is opted out in config"
// until 2026-09-29).
//
// Deliberately does NOT check whether the feature FLAG is on: the
// sweeper reads that live and reports a disabled sweep, which is more
// useful to an operator than a 503 that can't distinguish "off" from
// "unavailable".
func (s *Server) apiAutoOptimizeSweep(w http.ResponseWriter, _ *http.Request) {
	trigger := s.deps.TriggerAutoOptimizeSweep
	if trigger == nil {
		writeError(w, http.StatusServiceUnavailable, "auto_optimize_unavailable",
			"CarPlay variant pre-generation is not available on this bridge")
		return
	}
	trigger()
	writeJSON(w, http.StatusAccepted, map[string]bool{"triggered": true})
}

// lyricsStatsTTL bounds how stale the network lyrics block on GET /api/jobs
// may be.
//
// Not a guess at an acceptable cost — the same rule this server already
// applies to its database-accounting block, applied to the other query that
// turned a polled handler into a full table scan. Measured at 25.8 ms over
// 21,000 tracks, and the count takes over half as long again since B1796: it
// is a scan with a few `json_extract`s per row and a lookup in three other
// tables, and the JSON predicate cannot use the functional index on
// `$.musicBrainzAlbumID` because it is wrapped in COALESCE. The Jobs page
// polls every 10 s, so this cuts the rate by three for numbers that move once
// a sweep.
const lyricsStatsTTL = 30 * time.Second

// lyricsStatsSnapshot is the cached half. Unexported and unTAGGED: not a wire
// type — the handler copies each field into the DTO it owns.
//
// No `ok` field: a nil snapshot IS the unavailable state, which is what lets a
// failed query serve the last good one instead of blanking the card.
type lyricsStatsSnapshot struct {
	syncedRows  int64
	plainRows   int64
	byStatus    map[string]int64
	addressable int64
}

// lyricsStats returns the TTL-cached network-lyrics rollup, single-flighted so
// concurrent polls collapse to one query. Mirrors getAnalysisCoverage's shape,
// which is the pattern this endpoint already uses — /api/jobs is polled every
// 10s per open tab, and this query is a full scan with a json_extract per row.
//
// Three things it takes from that sibling rather than from the diagnostics
// cache, which holds its mutex across the query:
//
//   - The db context is DETACHED (the PR #373 singleflight rule). The result is
//     shared by every queued caller, so one client hanging up must not
//     synthesize a failure for the rest — and detaching removes the
//     cancelled-request-poisons-the-cache case entirely rather than guarding it.
//   - A failure serves LAST-GOOD (possibly nil), so a transient error does not
//     blank a card that was reading correctly a moment ago.
//   - The timestamp is stamped on failure TOO. Without it the TTL never trips
//     after an error, so every poll re-runs a scan that is already failing —
//     most likely because it is slow, which is exactly when hammering it is
//     worst.
func (s *Server) lyricsStats(ctx context.Context) *lyricsStatsSnapshot {
	if s.deps.Manifest == nil {
		return nil
	}
	s.lyricsStatsMu.Lock()
	if !s.lyricsStatsAt.IsZero() && time.Since(s.lyricsStatsAt) < lyricsStatsTTL {
		snap := s.lyricsStatsSnap
		s.lyricsStatsMu.Unlock()
		return snap
	}
	s.lyricsStatsMu.Unlock()
	v, _, _ := s.lyricsStatsSF.Do("lyricsStats", func() (any, error) {
		s.lyricsStatsMu.Lock()
		if !s.lyricsStatsAt.IsZero() && time.Since(s.lyricsStatsAt) < lyricsStatsTTL {
			snap := s.lyricsStatsSnap
			s.lyricsStatsMu.Unlock()
			return snap, nil
		}
		s.lyricsStatsMu.Unlock()
		dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), snapshotDBTimeout)
		defer cancel()
		st, err := s.deps.Manifest.AtlasLyricsStats(dbCtx)
		s.lyricsStatsMu.Lock()
		defer s.lyricsStatsMu.Unlock()
		s.lyricsStatsAt = time.Now()
		if err != nil {
			logger.Warn("jobs: atlas lyrics stats", "err", err)
			return s.lyricsStatsSnap, nil // last good, possibly nil
		}
		s.lyricsStatsSnap = &lyricsStatsSnapshot{
			syncedRows:  st.SyncedRows,
			plainRows:   st.PlainRows,
			byStatus:    st.ByStatus,
			addressable: st.Addressable,
		}
		return s.lyricsStatsSnap, nil
	})
	snap, _ := v.(*lyricsStatsSnapshot)
	return snap
}
