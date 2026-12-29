package manifest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/ctxerr"
	"github.com/acoseac/1-bit-bridge/internal/dupes"
	"github.com/acoseac/1-bit-bridge/internal/formatgate"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/logging"
)

// scanLogger is the scanner-specific component logger. The store
// half of internal/manifest uses the package-level `logger` declared
// in store.go (component=manifest); scanner uses its own
// component=scanner so high-volume scan output filters cleanly from
// store/manifest reads.
var scanLogger = logging.Component("scanner")

// afterExtractHookForTests, when non-nil, runs inside runScanWorker's
// per-iteration recovery scope after ExtractWithContext returns. The
// only intended use is to trigger a deterministic panic from a unit
// test so the recover branch can be exercised without depending on a
// specific dhowden/tag failure mode (which varies by version + file
// shape). Production cost: one nil-check per file, negligible against
// the actual extract work. Strictly internal to the package. A hook set
// on the scanner with SetAfterExtractHookForTests runs instead, so two
// packages' tests do not share this variable.
var afterExtractHookForTests func(absPath string)

// inflightScan is one Scan or ScanSubtree, cancelled when a root change
// cannot let that walk keep writing.
type inflightScan struct {
	ctx    context.Context
	cancel context.CancelFunc
}

// scanBatchSize is the per-transaction track-upsert batch size used by
// the scanner's writer goroutine. SQLite's per-transaction fsync
// dominated initial-scan time on large libraries — a 50k-track library
// at one row per implicit-tx hit the disk 50k times. Batching to 500
// rows per BEGIN/COMMIT collapses that to ~100 transactions.
const scanBatchSize = 500

// scanChannelBuffer sizes both the path → worker and worker → writer
// channels. Large enough that the walker / extractors don't stall on
// transient slow stretches (worker doing a slow Extract on one file,
// writer mid-fsync); small enough that backpressure still applies and
// memory stays bounded under unusually slow downstream stages.
const scanChannelBuffer = 256

// pathInfo carries one walker-discovered file from the WalkDir
// callback to the worker pool. Fields are immutable post-send.
type pathInfo struct {
	abs  string
	rel  string
	info fs.FileInfo
}

// Scanner walks the library roots, calls Extract on every audio file it
// finds, and persists the result in a Store. It is safe to call Scan
// concurrently but the scanner enforces only one scan in flight at a time
// (subsequent calls block until the running scan finishes).
//
// Derivation: library-relative paths are forward-slash form regardless of
// the server OS, matching the wire shape. On Windows that means the
// scanner translates native separators → "/" for storage and back for
// native filesystem access. On Unix it's a no-op.
//
// Roots are hot-swappable via SetRoots so the admin console can add or
// remove a library root without restarting the server. A scan that has
// read the roots keeps that snapshot for its walk. A root change that
// must not let that walk write afterwards goes through CommitRootChange,
// which cancels the scan and waits for it to leave before the roots move.
type Scanner struct {
	roots atomic.Pointer[[]string]
	store *Store
	// firstIndexed is the dates this scan's inserts may copy. The scan
	// publishes it before the workers start and does not write it again
	// until they have joined. The workers note on it which SACD images
	// they read whole (noteSACDRead).
	firstIndexed *firstIndexedSnap
	// scanSingleRootBase is the folder name of the one root this scan is
	// walking. A multi-root scan leaves it empty, because the stored path
	// already begins with that name. The scan writes it before the workers
	// start and clears it after they join. Workers prefix a single-root
	// path with it to look up a saved date.
	scanSingleRootBase string

	// artDir is the on-disk artwork cache directory the scanner writes
	// locally-extracted artwork (`local-<sha256>-500.jpg`) into. Empty
	// disables local-artwork extraction entirely (back-compat for the
	// 1-bit-bridge call sites that don't run the artwork pipeline). The
	// /v1/artwork handler reads from the same directory the enricher
	// writes to, so scanner-side files are served transparently.
	artDir string

	dataDir fsutil.DataDir // the bridge's own (SetDataDir)

	// folderArt single-flights `cover.jpg` / `folder.jpg` lookups on a
	// per-directory basis: the first worker to touch a given directory
	// installs a `*folderArtPromise`, runs the read + hash + atomic
	// write inside `once.Do`, and every subsequent worker on the same
	// directory parks inside Do until that work completes, then reads
	// the cached result. Reset at the top of each Scan / ScanSubtree,
	// so each scan reads a folder's cover afresh. A reset alone never
	// made a cover added between scans reach tracks already indexed,
	// though this comment said so until 2026-09-29: the skip gate never
	// extracted them for it. The folder-art key does (folderArtDrifted,
	// backlog B141).
	folderArt sync.Map // dir-path string -> *folderArtPromise

	// dirListings is the scan's directory listings, one os.ReadDir per
	// directory per scan, shared by every worker (ExtractContext.
	// SidecarIndex): the lyrics sidecars and the folder-art candidates,
	// with the candidates' stats (folderArtDirStateOf). Replaced at the
	// start and the end of each Scan / ScanSubtree, so no listing
	// outlives its scan.
	dirListings sync.Map // dir-path string -> *sidecarListing

	// heldReconciles are the scan's version-stale re-reads that await its
	// tail's judgement (Track.awaitsReconcile), unmerged: the scan's writer
	// appends them (runScanWriter), and the scan takes them once the writer
	// has returned (takeHeldReconciles). heldCount is what the workers count
	// against maxHeldReconciles. Both are a scan's own, under s.mu like the
	// rest of its state, and emptied at the start of each Scan / ScanSubtree.
	heldReconciles []*Track
	heldCount      atomic.Int64
	// heldLimit is the most re-reads a scan holds: maxHeldReconciles when
	// zero. A test lowers it.
	heldLimit int64

	// missingCleared counts the rows whose missing count this scan cleared
	// without writing them (the skip gate, an unread file, an SACD
	// container's rows: a file the walk saw again). Each changed the
	// duplicate election's input (dupes.Row.Missing), so ScanSubtree's
	// restamp gate reads it (backlog B756 round 3); Scan restamps anyway.
	// A scan's own, under s.mu, and zeroed at the start of each ScanSubtree.
	missingCleared atomic.Int64

	mu       sync.Mutex
	scanning atomic.Bool
	lastFull atomic.Int64 // UnixNano of last successful full scan
	progress atomic.Int64 // tracks indexed so far during the current scan

	// lastProgressAt is the UnixNano of the last time the running scan
	// COMMITTED rows (seeded at scan start so the walk's lead-in counts
	// as progress). Zero when no scan is running. Read by
	// ScanStalledFor to answer "is this scan actually getting anywhere",
	// which is what /v1/health advertises to clients — see
	// scanStallThreshold.
	lastProgressAt atomic.Int64

	// stallLogged latches the one loud log per stall episode, so a
	// wedged scan says so once rather than on every health poll. Reset
	// at scan start and whenever progress resumes.
	stallLogged atomic.Bool

	// activeScans counts the Scan / ScanSubtree invocations currently
	// executing. Both hold s.mu for their whole body so the value is 0
	// or 1 in practice, but a counter (rather than a bool) keeps the
	// increment/decrement pairing obvious under the defer.
	//
	// It exists because the duplicates sweeper calls RestampDuplicates
	// WITHOUT s.mu, so its two full-library streams can straddle a scan
	// that starts after the sweeper's own IsScanning() pre-check passed
	// — the classic check-then-act gap. The stamping pass re-reads this
	// immediately before committing and abandons rather than writing a
	// pre-scan snapshot over the scan's own fresher tail pass.
	//
	// Deliberately NOT `scanning` (the public IsScanning): that one is
	// full-Scan-only and drives the admin badge / SSE gating / booklet
	// GC skip, and widening it to subtree scans would churn all three.
	// ScanSubtree writes duplicate stamps too, so the guard needs a
	// predicate that covers it.
	activeScans atomic.Int64

	// panickedCnt counts files whose extraction panicked and was
	// recovered by the per-iteration `defer recover()` in
	// runScanWorker. Surfaced in the admin Library dashboard
	// alongside the existing scan counters so a malformed file the
	// dhowden/tag (or our own DSF/DFF parser) chokes on is visible
	// to operators instead of silently being skipped. Monotonic for
	// the process lifetime — rolls forward across scans.
	panickedCnt atomic.Int64

	// deleteThreshold is the N-consecutive-missing-scans grace period
	// before a row is reaped. Set via SetDeleteThreshold from cmd/bridge
	// at startup from cfg.Scanner.DeleteAfterMissingScans (default 3
	// per internal/config.DefaultDeleteAfterMissingScans). A value of
	// 1 preserves the pre-resilience immediate-delete behaviour for
	// operators on local-disk-only deployments where the silent-empty-
	// enumeration failure modes don't apply. Loaded via atomic.Int64
	// so a future admin-console live tune doesn't race the scanner's
	// deletion pass; today it's set once at boot.
	deleteThreshold atomic.Int64

	// rootEpoch moves before a root change. A scan loads it before taking
	// mu and leaves without reading the roots when it has moved.
	rootEpoch atomic.Uint64
	// inflight is the scan that holds mu. A scan stores it only after
	// taking the lock and clears it before unlocking. CommitRootChange
	// cancels it. Cleared with compare-and-swap, so a newer scan's slot
	// stays.
	inflight atomic.Pointer[inflightScan]
	// afterExtractHook is the per-scanner test hook. Nil falls through to
	// afterExtractHookForTests.
	afterExtractHook atomic.Pointer[func(string)]
	// beforeScanLock runs immediately before Scan or ScanSubtree takes mu.
	// Nil in production.
	beforeScanLock atomic.Pointer[func()]
	// beforeHeldWrite runs in writeHeld once the held re-reads are merged
	// with their stored rows and sorted, before the first of them is written:
	// the store's lock is not taken yet. Nil in production.
	beforeHeldWrite atomic.Pointer[func()]
	// beforeDupeStamps runs in restampDuplicates between the election and the
	// write of its stamps, with those stamps, before the store's lock is
	// taken. Nil in production.
	beforeDupeStamps atomic.Pointer[func([]DupeStamp)]

	// foldingHook, when set, answers in fsutil.FoldingIn's place for how a
	// folder compares the names in it (Scanner.foldingIn): a test stands in
	// for volumes this host does not have, one that folds case, one mounted
	// inside another, one that cannot tell. Per instance; nil in production.
	// Read on the scan's goroutine and the watcher's, so a test sets it
	// before either runs, or between scans.
	foldingHook func(dir string) fsutil.CaseFolding
	// lookupHook, when set, answers in os.Lstat's place for what a lookup of
	// a name in a folder finds when the scanner asks how two spellings
	// compare (Scanner.lstat: caseLook.sameName and mayBeOneName), so that a
	// test's stand-in volume answers both questions, how its folders compare
	// names and what a lookup there finds, and this host's own lookups decide
	// neither (B651's ninth round). A test sets the two together; per
	// instance, nil in production, read as foldingHook is.
	lookupHook func(name string) (fs.FileInfo, error)
	// resolveRootHook, when set, answers in fsutil.EvalSymlinksOrClean's place
	// for the form a configured root is compared in where a console write
	// lands (landingRoots.resolve), so that a test counts the roots a write
	// resolves. Per instance, nil in production; read on the writer's
	// goroutine, so a test sets it before the write.
	resolveRootHook func(root string) string

	// postScanHook, when set, fires after every successful full Scan —
	// see SetPostScanHook. atomic.Pointer so the boot-time SetPostScanHook
	// can't race a startup scan already in flight on another goroutine.
	postScanHook atomic.Pointer[func()]

	// libraryScanEnded fires after a successful full Scan once
	// s.scanning has been cleared, so health's scanState.isScanning is
	// already false when library.changed goes out. It is a separate
	// callback from postScanHook: that one runs while the flag is still
	// set, and a second SetPostScanHook would replace the sweeper fan-out.
	libraryScanEnded atomic.Pointer[func()]

	// dupePolicy, when set, supplies the duplicates-suppression policy
	// snapshot each stamping pass runs under — see SetDupePolicy
	// (scanner_dupes.go). Same atomic.Pointer rationale as postScanHook:
	// boot-time wiring must not race a startup scan already in flight.
	dupePolicy atomic.Pointer[func() dupes.Policy]

	// openSACD, when set, opens an `.iso` container for processSACDISO in
	// place of os.Open. It is a TEST seam, and per scanner rather than a
	// package var: a scanner test installs a reader that fails where the
	// test says, which no file on disk can be made to do, and the scanners
	// of other tests never see it. Nil in production. Set it before Scan,
	// never while one runs.
	openSACD func(abs string) (sacdContainer, error)

	// notSACD remembers each `.iso` whose last completed probe found
	// nothing to expand (a DVD or CD image, a disk image named `.iso`, a
	// plain-DSD or multichannel-only disc), by library-relative path, with
	// the size and mtime the probe read (backlog B157). Such an image has
	// no row for processSACDISO's skip gate to key on, so before this it
	// was opened and probed on every scan, forever. A probe that failed,
	// or a container that changed under it, records nothing, so it is
	// probed again (B134's line); a changed size or mtime probes again.
	// Kept in memory, where no manifest reader sees it, rather than in
	// the store: the Scanner lives as long as `serve`, so an image is
	// probed once per process, and ExtractorVersion is compiled in, so a
	// reader that learns a new layout is a new process with an empty map.
	notSACDMu sync.Mutex
	notSACD   map[string]sacdProbeStamp

	// openAudio, when set, opens an audio file for the extractors in place
	// of fsutil.OpenAsFile (openAudioFile), the way openSACD opens a
	// container: a TEST seam, per scanner, through which a test fails an
	// open or a read where it says, which no file on disk can be made to do
	// on every platform. Nil in production. Set it before Scan, never while
	// one runs.
	openAudio func(abs string) (extractSource, error)

	// readArt, when set, reads a folder-art candidate in place of
	// readFolderArt, the way openAudio opens an audio file: a TEST seam,
	// per scanner, through which a test fails a cover's read where it
	// says. Nil in production. Set it before Scan, never while one runs.
	readArt folderArtReader

	// openCorrection, when set, opens a hybrid WavPack file's correction
	// file in place of fsutil.OpenAsFile (openCorrectionFile), the way
	// openAudio opens an audio file: a TEST seam, per scanner, through which
	// a test fails a correction file's read where it says. Nil in
	// production. Set it before Scan, never while one runs.
	openCorrection func(abs string) (extractSource, error)

	// readPlaylist, when set, reads a playlist file in place of
	// readPlaylistFile (scanner_playlist_files.go): a TEST seam, per
	// scanner, like readArt, through which a test fails a read no file on
	// disk can be made to fail on every platform. Nil in production. Set it
	// before Scan, never while one runs.
	readPlaylist func(abs, rel string) (playlistFileRead, error)

	// unread counts the audio files a scan's workers could not read whole
	// (keepUnread), for the one line the scan logs about them. Reset at the
	// start of each Scan and ScanSubtree, which hold mu for their run, and
	// reported once their workers are done.
	unread unreadTally

	// artUnread counts the tracks whose folder's cover a scan could not
	// read (localArtUnsettled, or a retry the skip gate made that failed
	// again), for the one line the scan logs about them
	// (msgUnreadFolderArt). Reset and reported with unread.
	artUnread unreadTally
}

// sacdContainer is what processSACDISO reads an `.iso` container through:
// its bytes, the stat of the file the handle has open (the file the
// expansion READ, which the in-motion guard compares with what the path
// names once the read is done), and the close. *os.File is one.
type sacdContainer interface {
	io.ReaderAt
	io.Closer
	Stat() (fs.FileInfo, error)
}

// SetPostScanHook installs a callback invoked after every SUCCESSFUL
// full Scan (walk + deletion pass + DB commits all landed; reconciliation
// being skipped does not count as failure). cmd/bridge wires it to a
// non-blocking channel send that nudges the auto-analysis sweeper, so
// freshly indexed music gets analysed right after the scan instead of
// waiting out the next periodic tick. The hook MUST be cheap and
// non-blocking — it runs on the scanner goroutine, and a nil hook is a
// no-op. Not fired when the scan errored, panicked, or its context was
// already cancelled (shutdown).
func (s *Scanner) SetPostScanHook(fn func()) {
	if fn == nil {
		return
	}
	s.postScanHook.Store(&fn)
}

// SetLibraryScanEnded installs the callback that publishes library.changed
// once a successful full scan has cleared scanState.isScanning. A nil
// function clears it. The callback runs on the scanner goroutine after
// the flag is false and must be cheap.
func (s *Scanner) SetLibraryScanEnded(fn func()) {
	if fn == nil {
		s.libraryScanEnded.Store(nil)
		return
	}
	s.libraryScanEnded.Store(&fn)
}

// SetDeleteThreshold configures the missing-count grace period. Values
// <= 0 are normalised to 1 (immediate-delete behaviour). cmd/bridge
// calls this once after construction.
func (s *Scanner) SetDeleteThreshold(n int) {
	if n < 1 {
		n = 1
	}
	s.deleteThreshold.Store(int64(n))
}

// effectiveDeleteThreshold returns the configured threshold, falling
// back to 1 (immediate delete) when no SetDeleteThreshold call has been
// made — preserves the pre-resilience behaviour for any test harness
// or call path that constructs a Scanner without wiring the knob.
func (s *Scanner) effectiveDeleteThreshold() int {
	if t := int(s.deleteThreshold.Load()); t > 0 {
		return t
	}
	return 1
}

// folderArtResult records the per-directory outcome of a folder-art
// lookup. `found == true` means the directory had cover.jpg /
// folder.jpg (or a case-insensitive variant) and `mbid` carries the
// `local-<sha256>` sentinel ready to stamp on every track in that
// directory; `found == false` is a known-absent answer cached so
// sibling tracks short-circuit with no further filesystem work.
//
// `failure` is the first stat or read of a candidate that did not
// complete (folderArtReadIncomplete), a candidate read whole whose cache
// file could not be written (errLocalArtworkCacheWrite), or the
// directory's own failure when its state could not be seen: the answer is
// then not one, and the tracks given it keep the art they had
// (localArtUnsettled) until a scan reads and stores the cover. Settled
// refusals (a candidate too large, not an image, not a file) carry none.
type folderArtResult struct {
	found   bool
	mbid    string
	failure error
}

// folderArtPromise serializes per-directory read + hash + atomic
// write so a 15-track album processed by 15 parallel workers does
// the I/O exactly once instead of 15 times (the directory's listing
// is the scan's own, dirListings). The first worker to
// LoadOrStore the pointer wins the once.Do; the rest retrieve the
// same pointer and park inside Do until the first worker's
// scanFolderArtwork returns. After Do unblocks every caller reads
// `res` directly — by that point it's settled.
type folderArtPromise struct {
	once sync.Once
	res  folderArtResult
}

// NewScanner constructs a Scanner. Caller owns the Store's lifecycle.
// artworkCacheDir is the directory under which the scanner writes
// `local-<sha256>-500.jpg` for embedded ID3 APIC art and folder-level
// cover.jpg / folder.jpg. Pass "" to disable local-artwork extraction
// (the rest of the pipeline still works — tracks just don't get a
// scanner-side `local-` ArtworkMBID and fall through to the enricher's
// MusicBrainz / iTunes path).
//
// Reads the on-disk `last_full_scan` scan-state key into `s.lastFull`
// so a fresh process keeps showing the most-recent successful scan
// timestamp on the dashboard rather than "never" until the next scan
// completes (which on a 50k-track library can be a long minute or
// two). Read failures and parse failures fall through silently —
// `LastFullScan()` returns the zero time and the dashboard shows
// "never", same as a fresh install.
//
// `OpenStore` already created the `scan_state` table (CREATE TABLE
// IF NOT EXISTS) before any caller can construct a Scanner against
// the returned `*Store`, so this lookup is safe at init time. A
// nil store is treated as "no persisted state" — the test harness
// occasionally constructs a Scanner without a store backing it.
func NewScanner(roots []string, store *Store, artworkCacheDir string) *Scanner {
	s := &Scanner{store: store, artDir: artworkCacheDir}
	rc := append([]string(nil), roots...)
	s.roots.Store(&rc)
	if store != nil {
		if v, err := store.GetScanState(context.Background(), "last_full_scan"); err == nil && v != "" {
			if t, perr := time.Parse(time.RFC3339Nano, v); perr == nil && !t.IsZero() {
				s.lastFull.Store(t.UTC().UnixNano())
			}
		}
	}
	return s
}

// SetDataDir keeps the bridge's own data directory out of the scan and the watch.
func (s *Scanner) SetDataDir(d fsutil.DataDir) { s.dataDir = d }

// SetRoots atomically replaces the scanner's library roots. A scan that
// has already read the roots keeps that snapshot. Callers that change the
// roots while a scan may be running use CommitRootChange, which cancels
// that scan and waits for it to stop writing before SetRoots.
func (s *Scanner) SetRoots(roots []string) {
	rc := append([]string(nil), roots...)
	s.roots.Store(&rc)
}

// beginCancellable publishes a child of parent so CommitRootChange can
// cancel this scan without cancelling the serve-wide scan context. The
// caller holds mu. stop clears the slot only when it is still this run,
// and the caller defers stop ahead of the unlock so the slot is clear
// before another scan can take the lock.
func (s *Scanner) beginCancellable(parent context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(parent)
	run := &inflightScan{ctx: ctx, cancel: cancel}
	s.inflight.Store(run)
	return ctx, func() {
		s.inflight.CompareAndSwap(run, nil)
		cancel()
	}
}

// cancelInFlightScan cancels the published scan, if there is one.
func (s *Scanner) cancelInFlightScan() {
	if run := s.inflight.Load(); run != nil {
		run.cancel()
	}
}

// InFlightScanDone is closed when the published scan's context is
// cancelled, and already closed when no scan is published. Tests park a
// worker on it.
func (s *Scanner) InFlightScanDone() <-chan struct{} {
	if run := s.inflight.Load(); run != nil {
		return run.ctx.Done()
	}
	closed := make(chan struct{})
	close(closed)
	return closed
}

// SetAfterExtractHookForTests installs a hook that runs after a file is
// extracted, ahead of the package-level hook. A nil hook clears it.
// Production does not call this.
func (s *Scanner) SetAfterExtractHookForTests(hook func(string)) {
	if hook == nil {
		s.afterExtractHook.Store(nil)
		return
	}
	s.afterExtractHook.Store(&hook)
}

// SetBeforeScanLockForTests installs a hook that runs immediately before
// Scan or ScanSubtree takes the scanner lock. A nil hook clears it.
// Production does not call this.
func (s *Scanner) SetBeforeScanLockForTests(hook func()) {
	if hook == nil {
		s.beforeScanLock.Store(nil)
		return
	}
	s.beforeScanLock.Store(&hook)
}

// noteBeforeScanLock runs the test hook, if one is set.
func (s *Scanner) noteBeforeScanLock() {
	hook := s.beforeScanLock.Load()
	if hook == nil || *hook == nil {
		return
	}
	(*hook)()
}

// SetBeforeHeldWriteForTests installs a hook that runs once a scan has merged
// the re-reads it held with their stored rows, and before it writes the first
// of them. A nil hook clears it. Production does not call this.
func (s *Scanner) SetBeforeHeldWriteForTests(hook func()) {
	if hook == nil {
		s.beforeHeldWrite.Store(nil)
		return
	}
	s.beforeHeldWrite.Store(&hook)
}

// noteBeforeHeldWrite runs the test hook, if one is set.
func (s *Scanner) noteBeforeHeldWrite() {
	if hook := s.beforeHeldWrite.Load(); hook != nil {
		(*hook)()
	}
}

// SetBeforeDupeStampsForTests installs a hook that runs between a duplicate
// election and the write of its stamps, and is given them. A nil hook clears
// it. Production does not call this.
func (s *Scanner) SetBeforeDupeStampsForTests(hook func([]DupeStamp)) {
	if hook == nil {
		s.beforeDupeStamps.Store(nil)
		return
	}
	s.beforeDupeStamps.Store(&hook)
}

// noteBeforeDupeStamps runs the test hook, if one is set.
func (s *Scanner) noteBeforeDupeStamps(stamps []DupeStamp) {
	if hook := s.beforeDupeStamps.Load(); hook != nil {
		(*hook)(stamps)
	}
}

// StartParkedScanForTests installs the after-extract hook and starts Scan.
// parked closes when the hook runs. The hook then waits until that scan's
// context is cancelled or release is closed. done receives Scan's error
// and is then closed, so a second wait returns at once. Production code
// must not call this.
func (s *Scanner) StartParkedScanForTests(release <-chan struct{}) (parked <-chan struct{}, done <-chan error) {
	parkedCh := make(chan struct{})
	errCh := make(chan error, 1)
	var once sync.Once
	s.SetAfterExtractHookForTests(func(string) {
		once.Do(func() {
			close(parkedCh)
			select {
			case <-s.InFlightScanDone():
			case <-release:
			}
		})
	})
	go func() {
		_, err := s.Scan(context.Background())
		errCh <- err
		close(errCh)
	}()
	return parkedCh, errCh
}

func (s *Scanner) callExtractHook(abs string) {
	if p := s.afterExtractHook.Load(); p != nil {
		if hook := *p; hook != nil {
			hook(abs)
			return
		}
	}
	if hook := afterExtractHookForTests; hook != nil {
		hook(abs)
	}
}

// abandonedForRootChange reports why this scan must not read the roots.
// A parent deadline stays that error. A root change that landed after
// this scan loaded the epoch is context.Canceled.
func (s *Scanner) abandonedForRootChange(ctx context.Context, epoch uint64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.rootEpoch.Load() != epoch {
		return context.Canceled
	}
	return nil
}

// CommitRootChange runs fn only after a scan that already read the roots
// has stopped writing. It cancels the scan that holds the lock and waits
// for that lock. A scan registers as in flight only once it holds the
// lock, so one waiting on the lock is not cancelled: it loaded the epoch
// before the wait, and the epoch check returns context.Canceled before
// it reads the roots. fn then deletes or wipes and calls SetRoots. This
// does not cancel again after fn.
func (s *Scanner) CommitRootChange(fn func()) {
	if fn == nil {
		return
	}
	s.rootEpoch.Add(1)
	s.cancelInFlightScan()
	s.mu.Lock()
	defer s.mu.Unlock()
	fn()
}

// scanStopped is a cancellation of this scan, including a child cancel
// whose parent context is still live.
func scanStopped(err error, parent context.Context) bool {
	return errors.Is(err, parent.Err()) || errors.Is(err, context.Canceled)
}

// Roots returns a snapshot of the currently configured library roots.
func (s *Scanner) Roots() []string {
	p := s.roots.Load()
	if p == nil {
		return nil
	}
	return append([]string(nil), (*p)...)
}

// IsScanning reports whether a scan is currently running.
//
// This is "the Scan goroutine has not returned", NOT "the scan is
// getting anywhere" — a scan wedged in an uninterruptible read keeps
// this true forever. Consumers that gate CLIENT behaviour want
// ScanStalledFor as well; /v1/health composes the two (see
// scanStallThreshold).
func (s *Scanner) IsScanning() bool { return s.scanning.Load() }

// ScanInFlight reports whether ANY scan is running — full `Scan` or the
// watcher's `ScanSubtree`. This is the broader predicate; `IsScanning`
// covers only the full scan, because it drives the admin badge and the
// SSE fast tick, where a subtree scan is not what an operator means by
// "scanning".
//
// Use this, not IsScanning, for anything that must not overlap a scan's
// writes — `Store.Compact` is the first such caller, and the duplicate
// restamping pass uses the same counter internally.
func (s *Scanner) ScanInFlight() bool { return s.activeScans.Load() > 0 }

// MarkScanInFlightForTests moves the in-flight counter directly. Test-only
// seam for callers OUTSIDE this package (internal/admin's compaction
// guard) that need the predicate true without standing up a real
// long-running scan — far more fixture than such an assertion needs, and
// the counter IS the predicate. Production code MUST NOT call it; the
// name is deliberately unusable-looking.
func (s *Scanner) MarkScanInFlightForTests(inFlight bool) {
	if inFlight {
		s.activeScans.Add(1)
		return
	}
	s.activeScans.Add(-1)
}

// scanStallThreshold is how long a running scan may go without
// committing a single row before the bridge stops advertising it to
// clients as an active scan.
//
// **Why this exists.** iOS defers every incremental sync while the
// bridge reports a scan in flight. That is a good optimisation and a
// terrible failure mode: on 2026-08-29 two scanner threads on the
// production bridge wedged in `fuse_open` on a network mount —
// uninterruptible in the kernel, so unkillable and never returning —
// and the flag stayed true across the process's whole lifetime. Every
// phone silently stopped syncing, showing "Bridge is indexing — sync
// will resume" indefinitely, with nothing in the logs to say why. The
// scan cannot be rescued from userspace; what CAN be contained is the
// blast radius reaching the clients.
//
// **Why so generous.** A healthy scan can legitimately go minutes
// without committing: walking a large tree before the first batch
// fills, or the post-walk phases. The asymmetry favours a long
// threshold — tripping early merely lets a client sync against a
// mid-scan manifest, which is safe (rows are served from SQLite, and
// the client's delta cursor re-fetches anything committed later), while
// never tripping leaves every client stranded.
const scanStallThreshold = 15 * time.Minute

// ScanStalledFor reports how long the running scan has gone without
// committing rows. Zero when no scan is running, or when the scan has
// not yet been seeded (both mean "nothing to report").
func (s *Scanner) ScanStalledFor(now time.Time) time.Duration {
	if !s.scanning.Load() {
		return 0
	}
	last := s.lastProgressAt.Load()
	if last == 0 {
		return 0
	}
	d := now.Sub(time.Unix(0, last))
	if d < 0 {
		// A backward clock step must not manufacture a stall.
		return 0
	}
	return d
}

// IsScanStalled reports whether a scan is running but has committed
// nothing for longer than scanStallThreshold. Logs once per stall
// episode so a wedged scan is visible in the journal rather than only
// as an absence of activity.
func (s *Scanner) IsScanStalled(now time.Time) bool {
	stalled := s.ScanStalledFor(now)
	if stalled < scanStallThreshold {
		return false
	}
	if s.stallLogged.CompareAndSwap(false, true) {
		scanLogger.Warn("scan appears stalled — no rows committed; "+
			"clients will be told no scan is running so their syncs resume",
			"stalledFor", stalled.Round(time.Second).String(),
			"progress", s.progress.Load())
	}
	return true
}

// AdvertisedScan is the scan /v1/health reports as in progress: running,
// and not stalled. library.changed follows this predicate, so a stalled
// scan does not keep the topic quiet.
func AdvertisedScan(scanning, stalled bool) bool {
	return scanning && !stalled
}

// AdvertisedScanning reports AdvertisedScan for this scanner at now.
func (s *Scanner) AdvertisedScanning(now time.Time) bool {
	scanning := s.IsScanning()
	return AdvertisedScan(scanning, scanning && s.IsScanStalled(now))
}

// noteScanProgress records that the scan just got somewhere, clearing
// any stall latch so a scan that recovers logs again if it stalls
// twice.
func (s *Scanner) noteScanProgress(now time.Time) {
	s.lastProgressAt.Store(now.UnixNano())
	s.stallLogged.Store(false)
}

// LastFullScan returns the timestamp of the most recent successful scan,
// or the zero time if none has completed yet.
func (s *Scanner) LastFullScan() time.Time {
	ns := s.lastFull.Load()
	if ns == 0 {
		return time.Time{}
	}
	return time.Unix(0, ns).UTC()
}

// ScanProgress returns the number of tracks indexed during the current
// scan (resets at the start of each Scan).
func (s *Scanner) ScanProgress() int64 { return s.progress.Load() }

// PanickedCount returns the cumulative number of files whose extraction
// panicked and was recovered by the per-iteration `defer recover()` in
// runScanWorker. Monotonic for the process lifetime — does NOT reset
// between scans, so the admin "Library" dashboard can surface a steady
// "N files unreadable" hint that persists past the latest scan.
func (s *Scanner) PanickedCount() int64 { return s.panickedCnt.Load() }

// setScanRootBase records the folder name a single-root scan prefixes
// onto a stored path when it looks a saved date up. A multi-root scan
// stores that name already, so the field stays empty. The scan writes
// it before the workers start and clears it after they join.
func (s *Scanner) setScanRootBase(roots []string, multiRoot bool) {
	s.scanSingleRootBase = ""
	if multiRoot || len(roots) == 0 {
		return
	}
	s.scanSingleRootBase = filepath.Base(roots[0])
}

// Scan runs a full walk of the library roots. Safe to cancel via ctx;
// any tracks whose batch flushed before cancellation are committed.
// Returns the count of tracks upserted (= committed by the writer).
//
// Pipeline: one walker goroutine drives `filepath.WalkDir`, fanning
// audio paths into a NumCPU-sized worker pool that does the CPU-bound
// tag extraction. Workers feed completed Tracks into a single writer
// goroutine that batches via `Store.upsertTrackBatch` (one BEGIN/COMMIT
// per `scanBatchSize` rows). Folder upserts stay inline on the walker
// — they're 10× less common than tracks and serialising them avoids a
// second pipeline. The previous shape was fully serial: a 50k-track
// library left multi-core extraction unused AND paid a per-row SQLite
// fsync (50k transactions). The new shape is bound by walker+writer
// throughput, not single-core extract.
//
// **Progress semantics**: `s.progress` reflects rows committed (i.e.
// post-`upsertTrackBatch`-flush), not rows extracted-but-pending. iOS
// reads this for its "scanning · X tracks" hint, and the older meaning
// would briefly over-report on a crash mid-batch.
func (s *Scanner) Scan(ctx context.Context) (int, error) {
	epoch := s.rootEpoch.Load()
	s.noteBeforeScanLock()
	s.mu.Lock()
	defer s.mu.Unlock()
	// Before scanning and activeScans, so a scan a root change has
	// already superseded does not count as running. The publish follows
	// the check and still precedes every read of the roots: the lock is
	// held, so a root change cannot move the epoch in between.
	if err := s.abandonedForRootChange(ctx, epoch); err != nil {
		return 0, err
	}
	ctx, stop := s.beginCancellable(ctx)
	defer stop()
	s.scanning.Store(true)
	s.progress.Store(0)
	// Seed the stall clock at the start so the walk's lead-in (which
	// commits nothing until the first batch fills) counts as progress
	// rather than as a stall in flight.
	s.noteScanProgress(time.Now())
	// Per-Scan reset of the folder-art single-flight cache and the
	// directory listings: each scan reads a folder's listing and cover
	// afresh. (This said until 2026-09-29 that the scanner re-extracts a
	// track when a user adds cover.jpg between scans; it did not, since
	// the skip gate kept the track. folderArtDrifted does, backlog B141.)
	s.resetScanCaches()
	defer s.resetScanCaches()
	s.unread.reset()
	s.artUnread.reset()
	// Declared here so the scan-end event, registered BEFORE the flag
	// clears, closes over the same scanOK the post-scan hook uses. dates
	// is what this scan found about the saved first-indexed dates; the
	// hook deletes those it is done with, only on that same successful
	// exit. Exit order is LIFO: the hook runs while IsScanning is still
	// true, the flag then clears, and this callback publishes after that.
	scanOK := false
	var dates *savedDates
	defer func() {
		if !scanOK || ctx.Err() != nil {
			return
		}
		if fn := s.libraryScanEnded.Load(); fn != nil {
			(*fn)()
		}
	}()
	defer s.scanning.Store(false)
	// Zeroing the clock alongside the flag keeps ScanStalledFor's "no
	// scan running" answer honest without depending on read ordering
	// between the two.
	defer s.lastProgressAt.Store(0)

	// Post-scan hook: fired via defer so every successful return site is
	// covered, gated on scanOK so an error return or a panic mid-scan
	// never nudges downstream consumers, and on ctx liveness so a
	// shutdown-time completion stays quiet. scanOK is set ONLY
	// immediately before the successful `return count, nil` sites below.
	defer func() {
		if !scanOK || ctx.Err() != nil {
			return
		}
		if dates != nil {
			if err := s.store.settleFirstIndexedCarry(ctx, dates); err != nil {
				scanLogger.Warn("first-indexed carry", "err", err)
			}
		}
		if fn := s.postScanHook.Load(); fn != nil {
			(*fn)()
		}
	}()

	// Marks a scan in flight for the duplicates sweeper's commit-time
	// guard (see Scanner.activeScans / restampDuplicates).
	s.activeScans.Add(1)
	defer s.activeScans.Add(-1)

	// Duplicate stamping is pass #6 of the success tail and runs from a
	// DEFER rather than inline at the bottom, because "the tail" has
	// three successful exits, not one: the ctx-done skip and the
	// routed-exclusion-set failure both `return count, nil` AFTER the
	// deletion pass has already committed. Reached inline, a reaped
	// winner would leave its twin stamped `dupe_suppressed = 1` with no
	// served copy in its group — invisible to every client until the next
	// full scan. LIFO puts this before the post-scan hook above (stamps
	// land, then the analysis sweeper is nudged) and before
	// scanning/unlock (registered earlier), so it still runs inside the
	// scan's critical section with activeScans held — which is why it
	// takes the insideScan path and cannot abandon.
	//
	// It still runs LAST among the tail passes, so the client-key
	// grouping sees post-reconciliation tags — that invariant is
	// structural here rather than positional.
	//
	// The ctx-done exit is the one leg this cannot cover: a cancelled
	// context cannot write, so its stamps stay stale until the next scan
	// (the startup scan, in the shutdown case that produces it).
	defer func() {
		if !scanOK || ctx.Err() != nil {
			return
		}
		s.restampDuplicatesNonFatal(ctx)
	}()
	// The re-reads the scan held for its reconciliation head
	// (settleHeldReconciles) and did not reach it with (a walk error, a
	// return before the head) are written as they stand. Registered after
	// the restamp, so it runs before it: the restamp reads the rows written.
	s.takeHeldReconciles()
	defer s.settleHeldUnreconciled(ctx)

	// A row that carried a duplicate stamp was deleted since the last
	// stamping pass, where none followed: a root removal, the console's
	// delete of more folders than it rescans one by one, `bridge manifest
	// clear-missing` while the bridge was stopped, or a scan whose tail
	// pass did not finish. Each is followed by a full scan, whose tail
	// restamps, but after the walk, which on a large library is minutes,
	// while the copy of a duplicate whose served twin went stays hidden on
	// every device. So the pass runs here as well, before the walk, on the
	// tags the last pass grouped (backlog B218); the tail's pass still runs
	// last, on this scan's own changes. Said, because it is the one scan
	// that stamps twice.
	if ctx.Err() == nil && s.stampsBehindDeletions(ctx) {
		scanLogger.Info(msgDupeStampingBeforeWalk)
		s.restampDuplicatesNonFatal(ctx)
	}

	// Snapshot of paths we knew about BEFORE this scan. At the end we drop
	// rows whose paths weren't touched during the walk — that's the
	// "deleted from disk" pass. Folders snapshot the same way so the
	// folder deletion pass can reap rows for directories the walker
	// no longer encounters (rename / removal upstream of any tracks
	// the user kept). Both snapshots are read-only once built: the writer
	// asks the tracks' one beside the walk (hadRow).
	before, err := s.store.TrackPaths(ctx)
	if err != nil {
		return 0, fmt.Errorf("list existing: %w", err)
	}
	beforeSet := make(map[string]struct{}, len(before))
	for _, p := range before {
		beforeSet[p] = struct{}{}
	}
	hadRow := func(path string) bool {
		_, had := beforeSet[path]
		return had
	}
	beforeFolders, err := s.store.FolderPaths(ctx)
	if err != nil {
		return 0, fmt.Errorf("list existing folders: %w", err)
	}
	beforeFolderSet := make(map[string]struct{}, len(beforeFolders))
	for _, p := range beforeFolders {
		beforeFolderSet[p] = struct{}{}
	}

	// Walker writes `seen` (tracks) and `seenFolders` (directories)
	// from a single goroutine — workers don't touch either. Whether a
	// worker actually persists a row is independent of the deletion-
	// pass invariant ("we saw it on disk during this walk"); the
	// walker decides on visibility, not the worker.
	seen := make(map[string]struct{}, len(before))
	seenFolders := make(map[string]struct{}, len(beforeFolders))
	// The playlist files the walk passes (notePlaylistFile), for the
	// playlist-file pass after the deletion passes (backlog B431). Written
	// by the walker alone, like seen.
	playlists := make(map[string]playlistSighting)

	// Subtrees where the walker hit a transient I/O error (NAS drop,
	// antivirus lock, permission flap). The deletion pass below MUST
	// NOT delete tracks under these subtrees — pre-fix, a 200ms
	// network blip during a NAS scan caused every track in the
	// affected subtree to drop out of `seen` and get DeleteTrack'd
	// from the manifest. Files on disk were untouched but the
	// bridge served an empty/partial library until the next clean
	// scan repopulated. PR #74 closes this hole.
	//
	// Keys are LIBRARY-RELATIVE directory paths — `relPath(root, dir,
	// multiRoot)`, the same form stored in `tracks.path` — NOT the
	// absolute paths WalkDir hands its err callback. Every writer
	// converts. Two of them are sentinels rather than real
	// directories: `"."` for a whole-root outage in single-root mode,
	// and `"<rootBase>/."` for the multi-root equivalent, both of
	// which isUnderErroredSubtree special-cases.
	//
	// The shape is load-bearing, which is why it is stated here: the
	// guard compares these keys against candidate paths taken from the
	// tracks table, so an absolute key matches nothing and the guard
	// goes silently inert — no error, no log, just a deletion pass
	// with its safety off. (This comment previously claimed the keys
	// WERE absolute, and still carried an unfilled "PR #N". On a guard
	// that has already regressed twice — #549 and #568, both by
	// letting some other classification run ahead of it — a comment
	// pointing at the wrong key shape is a live hazard, not a typo.)
	//
	// The deletion-pass guard checks each candidate against every
	// entry as a hierarchical prefix, appending a separator so a
	// sibling like "foo-other" cannot match "foo".
	errorSubtrees := make(map[string]struct{})

	// Snapshot roots once per scan so a mid-flight SetRoots doesn't re-enter
	// the walk with a different set.
	rootsPtr := s.roots.Load()
	var roots []string
	if rootsPtr != nil {
		roots = *rootsPtr
	}
	multiRoot := len(roots) > 1
	// Cleaned ABSOLUTE roots set for the disc-subfolder parent-art
	// fallback's library boundary (ExtractContext.LibraryRootDirs). The
	// walk hands workers absolute paths, so a RELATIVE configured root
	// must be Abs'd here or the boundary key never matches and the
	// guard silently goes inert (filepath.Abs Cleans its result; the
	// error fallback keeps the raw-Clean form — strictly no worse than
	// no guard).
	rootDirs := make(map[string]struct{}, len(roots))
	for _, r := range roots {
		if abs, err := filepath.Abs(r); err == nil {
			rootDirs[abs] = struct{}{}
		} else {
			rootDirs[filepath.Clean(r)] = struct{}{}
		}
	}

	// Worker → writer pipeline. Both channels are buffered so a slow
	// stage doesn't stall the others over short blips, but bounded so
	// memory stays predictable under sustained slow downstream.
	paths := make(chan pathInfo, scanChannelBuffer)
	writes := make(chan *Track, scanChannelBuffer)

	s.setScanRootBase(roots, multiRoot)
	s.publishFirstIndexed(ctx, multiRoot)
	committed := new(atomic.Int64)
	backed := newBackedPaths()
	nWorkers := runtime.NumCPU()
	var workersWG sync.WaitGroup
	for i := 0; i < nWorkers; i++ {
		workersWG.Add(1)
		go s.runScanWorker(ctx, paths, writes, multiRoot, rootDirs, backed, &workersWG)
	}

	var writerWG sync.WaitGroup
	writerWG.Add(1)
	go s.runScanWriter(ctx, writes, hadRow, committed, backed, &writerWG)

	// Walker drives `filepath.WalkDir` for each configured root,
	// enqueuing audio files for the workers. Folder upserts stay inline
	// — single-goroutine writes, no contention with the batched
	// track-upsert path (which holds s.mu).
	//
	// FUSE drop mode (b) — clean-empty mount: immediately after each
	// per-root walk, if the walk found no library content (the
	// directories it descends into and the files it indexes,
	// isLibraryEntry: a .DS_Store or a Synology @eaDir is none) AND the
	// DB carries history for this root AND no `.bridge-allow-empty`
	// sentinel file is present, sentinel the whole root so the deletion
	// pass spares its rows. The sentinel is the operator saying the root
	// is empty on purpose, and it is the only thing that says so: it
	// used to count as an entry like any other, so it, and any stray
	// dot-file, disarmed the guard by making the root "non-empty".
	// Without this guard a cleanly-unmounted FUSE
	// mount (host directory still exists, contents vanished) is
	// indistinguishable from "operator legitimately wiped the root"
	// — `os.Stat(root)` and `WalkDir(root)` both succeed silently,
	// `errorSubtrees` stays empty, and the deletion pass nukes every
	// row under the dropped root. Per-root interrogation (not a
	// global post-loop check) isolates the protection to the failing
	// mount.
	//
	// The guard finds no history once a change of folders has wiped the
	// rows. The saved first-indexed dates are judged by the emptiness alone
	// (emptyRoots, by folder name): the root is not sentinel'd for them, so
	// a new folder that is really empty is scanned as it always was.
	var (
		walkErr    error
		tallies    walkTallies
		emptyRoots = make(map[string]struct{})
	)
	for _, root := range roots {
		rootSentinel := relPath(root, root, multiRoot)
		linksBefore := len(tallies.dirLinks.rels)
		// The roots nested in this one that read as not mounted are spared
		// before the walk, reached by it or not (protectNestedRoots).
		pass := s.protectNestedRoots(ctx, root, s.nestedRootsUnder(roots, root), multiRoot,
			[]map[string]struct{}{beforeSet, beforeFolderSet}, errorSubtrees)
		observed, err := s.walkRoot(ctx, root, pass, multiRoot, seen, seenFolders, errorSubtrees, playlists, &tallies, paths)
		if err != nil {
			walkErr = err
			break
		}
		// Mode (a) already sentinel'd via walkRoot's upfront os.Stat;
		// skip the (b) interrogation for roots already errored.
		if _, errored := errorSubtrees[rootSentinel]; errored {
			// The root itself failed to walk → it contributed 0 files and
			// the deletion pass is spared. Surface ONE actionable line for
			// the silent-empty-library case (common in Docker when the
			// container user can't read a bind-mount). Re-probe with ReadDir:
			// os.Stat succeeds on a mounted-but-unreadable dir, so only the
			// directory-READ error distinguishes "unreadable by this user"
			// from "not mounted" (the latter is already logged as "root
			// unreachable" by walkRoot — don't double-log it here).
			if observed == 0 {
				if _, readErr := os.ReadDir(root); errors.Is(readErr, fs.ErrPermission) {
					scanLogger.Error("library root unreadable",
						"root", root, "uid", os.Getuid(),
						"hint", "indexed 0 files here — the mount isn't readable by this user; on Docker chown the bind-mount to the container UID or run with --user/PUID. See docs/docker.md")
				}
			}
			continue
		}
		// The links this root's walk passed over: a root holding nothing
		// else gets the line that names them (emptyRootMustBeSpared).
		rootLinks := tallies.dirLinks.rels[linksBefore:]
		if observed == 0 && !hasAllowEmptySentinel(root) {
			emptyRoots[filepath.Base(root)] = struct{}{}
			if s.emptyRootMustBeSpared(ctx, root, multiRoot, rootLinks) {
				errorSubtrees[rootSentinel] = struct{}{}
			}
		}
	}

	// Drain order matters: close `paths` first so workers can exit
	// their range loop; wait for all workers; close `writes` so the
	// writer can exit its range loop; wait for the writer to flush its
	// final batch.
	close(paths)
	workersWG.Wait()
	close(writes)
	writerWG.Wait()
	// The workers have finished reading the snapshot. Take what the saved
	// dates are judged by: only those of the generation this scan loaded,
	// and only when the library is already in the form that record was
	// saving toward. An error return below leaves scanOK false, so all of
	// them stay for the next scan.
	dates = s.releaseFirstIndexed(roots, emptyRoots, seen, errorSubtrees)

	count := int(committed.Load())
	// A ctx cancel during the workers/writer Wait window (clean walk
	// already drained, walkErr==nil) MUST NOT run the deletion pass,
	// stamp last_full_scan, or run reconciliation — a cut-short full
	// scan would otherwise be indistinguishable from a complete one and
	// falsely advance the dashboard's "last full scan". Mirror of the
	// guard ScanSubtree carries (ctx first, then walkErr).
	if ctx.Err() != nil {
		return count, ctx.Err()
	}
	if walkErr != nil {
		return count, walkErr
	}
	tallies.report()
	s.unread.report()
	s.artUnread.reportAs(msgUnreadFolderArt)

	// Deletion pass: anything in the "before" snapshot that we didn't
	// see in this walk gets its missing_count bumped; rows whose
	// missing_count hits the configured threshold get reaped.
	// errorSubtrees-spared paths are skipped entirely (their counter
	// is NOT incremented, so a transient flap doesn't burn one of
	// their N grace scans). The threshold defaults to 3 — see
	// internal/config.DefaultDeleteAfterMissingScans + the
	// `missing_count` migration doc for the silent-empty-enumeration
	// rationale.
	threshold := s.effectiveDeleteThreshold()
	// UPnP-routed rows are NOT filesystem-owned — they never appear in
	// a disk walk, so without this exclusion every scan would bump
	// their missing_count and the threshold pass would mass-delete the
	// routed catalog (15k rows for a Chord 2Go upstream) after
	// `threshold` scans. Their lifecycle belongs to the upstream
	// ingest's last_seen_at reconcile. A fetch failure degrades to an
	// empty set — the store-side NOT-IN guard on the threshold DELETE
	// is the backstop that keeps routed rows undeletable regardless.
	routedSet := s.routedPathSet(ctx)
	missingTracks := make([]string, 0)
	renamed := make([]string, 0)
	spared := 0
	renames := caseOnlyRenames(beforeSet, seen)
	backedFolds := backedSeenFolds(renames, seen, backed)
	for p := range beforeSet {
		if _, ok := seen[p]; ok {
			continue
		}
		if c, ok := SACDVirtualContainer(p); ok {
			if _, containerSeen := seen[c]; containerSeen {
				// SACD virtual rows never appear in a disk walk — the
				// row is SEEN whenever its CONTAINER is (the routed-row
				// hazard, one row-species over; the iOS scanner's
				// reapRowIsSeen mirror). A container genuinely gone
				// falls through and its rows reap at the threshold;
				// rows a re-expansion superseded are retired
				// immediately by processSACDISO, never here.
				continue
			}
		}
		if _, routed := routedSet[p]; routed {
			continue
		}
		// Walk-error sparing comes FIRST — before any branch that can
		// delete. "We could not see this path" must dominate "this path
		// looks like a rename": on a case-sensitive FS `Album/` and
		// `album/` are distinct real directories, so a transient walk
		// error on one leaves its rows absent from `seen` while the
		// other's rows fold-match them. Reaping on that match would
		// delete live rows outright, bypassing BOTH this guard and the
		// missing_count debounce below (PR #74's invariant, re-broken by
		// the #549 case-rename pass and fixed here).
		if isUnderErroredSubtree(p, errorSubtrees) {
			spared++
			continue
		}
		if reapCaseRename(p, renames, backedFolds) {
			// The seen spelling is backed this pass, so reap the old
			// spelling now. A fold match nothing backed falls through
			// and is counted missing: a file the scan could not read
			// keeps its row.
			renamed = append(renamed, p)
			continue
		}
		missingTracks = append(missingTracks, p)
	}
	// Rows under a link to a directory the walk passed over are missing
	// because the walk follows no such link, not because their files went.
	// Asked before the increment, which is what makes a row's first miss
	// tell-able from its second; said once the increment has landed.
	linkMisses := s.firstMissesUnderDirLinks(ctx, missingTracks, &tallies.dirLinks)
	// A pass the shutdown stopped rolled back, so it is not reported, and
	// the scan returns at the ctx check below without reconciling.
	deletedTracks, err := s.store.IncrementMissingTracksAndDeleteAtThreshold(ctx, missingTracks, threshold)
	if failure := ctxerr.WithoutCancellation(ctx, err); failure != nil {
		scanLogger.Error("missing-count tracks pass", "err", failure, "missing", len(missingTracks))
	} else if err == nil {
		linkMisses.report(threshold)
	}
	if len(renamed) > 0 {
		if err := s.store.DeleteTracksBatch(ctx, renamed); err != nil {
			if failure := ctxerr.WithoutCancellation(ctx, err); failure != nil {
				scanLogger.Error("case-only rename reap", "err", failure, "renamed", len(renamed))
			}
		} else {
			scanLogger.Info("reaped stale rows from case-only rename", "renamed", len(renamed))
		}
	}
	if spared > 0 {
		scanLogger.Warn("spared tracks from deletion pass (parent walk error)",
			"spared", spared, "subtrees", len(errorSubtrees))
	}
	if len(missingTracks) > 0 {
		scanLogger.Info("tracks missing this scan",
			"missing", len(missingTracks), "deleted", deletedTracks, "threshold", threshold)
	}

	// Folder orphan-cleanup pass: a directory the walker no longer
	// encounters (renamed or removed upstream of every track that was
	// originally indexed under it) leaves a folders-table row behind
	// otherwise. Without this pass the table grows unboundedly and
	// `/v1/manifest`-derived "Folders" surfaces would ship phantom
	// directories. Same threshold-based grace period as tracks — a
	// transient walk error AND a brief flap that escapes the
	// errorSubtrees catch both get one missed-scan increment without
	// data loss.
	missingFolders := make([]string, 0)
	sparedFolders := 0
	for p := range beforeFolderSet {
		if _, ok := seenFolders[p]; ok {
			continue
		}
		if isUnderErroredSubtree(p, errorSubtrees) {
			sparedFolders++
			continue
		}
		missingFolders = append(missingFolders, p)
	}
	deletedFolders, err := s.store.IncrementMissingFoldersAndDeleteAtThreshold(ctx, missingFolders, threshold)
	if failure := ctxerr.WithoutCancellation(ctx, err); failure != nil {
		scanLogger.Error("missing-count folders pass", "err", failure, "missing", len(missingFolders))
	}
	if sparedFolders > 0 {
		scanLogger.Warn("spared folders from deletion pass (parent walk error)",
			"spared", sparedFolders, "subtrees", len(errorSubtrees))
	}
	if len(missingFolders) > 0 {
		scanLogger.Info("folders missing this scan",
			"missing", len(missingFolders), "deleted", deletedFolders, "threshold", threshold)
	}

	// The playlist files the walk passed (backlog B431): read the new and
	// changed ones, keep what the walk could not see, count the rest
	// missing, under the same errored subtrees and threshold.
	s.indexPlaylistFiles(ctx, "", true, playlists, errorSubtrees, seen, backed)

	s.lastFull.Store(time.Now().UTC().UnixNano())
	_ = s.store.SetScanState(ctx, "last_full_scan", time.Now().UTC().Format(time.RFC3339Nano))

	// Deletion-journal retention (deletion_journal.go): drop tombstones
	// past the window + advance the coverage start. Placed HERE — after
	// the reap passes above committed this scan's new tombstones and on
	// the path every successful exit passes through (the ctx-done early
	// return below included, deliberately: retention is bookkeeping, not
	// reconciliation). Best-effort like the scan-state stamp beside it.
	if pruned, pruneErr := s.store.PruneDeletionJournal(ctx); pruneErr != nil {
		if ctx.Err() == nil {
			scanLogger.Warn("prune deletion journal", "err", pruneErr)
		}
	} else if pruned > 0 {
		scanLogger.Info("pruned deletion journal", "tombstones", pruned)
	}

	// Skip reconciliation cleanly if the scan context is already done (shutdown
	// / deadline) — the passes are best-effort and the next scan retries, so
	// there's no point starting them (and no ERROR-log noise on a normal stop).
	if ctx.Err() != nil {
		scanOK = true // walk + deletion pass committed; hook still ctx-gated
		return count, nil
	}
	// Compute the UPnP-routed exclusion set ONCE for the five reconciliation
	// passes below (the year pass runs twice) — they all skip routed rows,
	// and recomputing it per-pass re-queried the DB + re-allocated a
	// ~15k-entry map five times (Gemini PR #511). Fail closed: a fetch error skips ALL reconciliation this scan
	// (each pass would otherwise abort identically), logged non-fatal; the next
	// scan retries. See routedExclusionSet for the full rationale + contract.
	routedSet, rsErr := s.routedExclusionSet(ctx)
	if rsErr != nil {
		// A context end here is expected on shutdown — log it at Info so it
		// doesn't surface as an ERROR in log monitoring; any other failure is a
		// real error (the passes have no store-side backstop, so skip them all).
		if errors.Is(rsErr, context.Canceled) || errors.Is(rsErr, context.DeadlineExceeded) {
			scanLogger.Info("reconciliation skipped: scan context ended", "err", rsErr)
		} else {
			scanLogger.Error("reconciliation skipped: routed exclusion set", "err", rsErr)
		}
		// No pass runs, so the held re-reads are written as they stand.
		count += s.settleHeldUnreconciled(ctx)
		scanOK = true // scan itself succeeded; reconciliation is best-effort
		return count, nil
	}

	// The version-stale re-reads the scan held (reExtractUnchanged), written
	// as the passes below will leave them, so a row whose file did not change
	// is only stamped (backlog B188). Before the passes, so they read the
	// rows as written.
	count += s.settleHeldReconciles(ctx, routedSet)
	// The reconciliation passes, in order (reconcileSteps: album title, album
	// artist, year, year by MBID, year again, track number), each reading
	// what the one before it wrote. DB-only, enriched_at untouched.
	// Non-fatal: a reconciliation error must not fail an otherwise-successful
	// scan.
	for _, step := range reconcileSteps {
		if n, rErr := s.runReconcileStep(ctx, routedSet, step); rErr != nil {
			reportReconciliation(ctx, step.label, rErr)
		} else if n > 0 {
			scanLogger.Info(step.fixed, "tracks", n)
		}
	}
	// Duplicate stamping runs LAST, after every metadata reconciliation,
	// so the client-key grouping sees post-reconciliation tags. It is
	// dispatched by the defer registered at the top of Scan, NOT inline
	// here — the routed-set failure above returns before this point and
	// must still restamp, because the deletion pass it already ran can
	// have reaped a group's served winner. The pass does not take
	// routedSet: its ref stream anti-joins UPnP-routed rows in SQL.
	scanOK = true
	return count, nil
}

// emptyRootMustBeSpared audits a root whose walk found no library content
// (isLibraryEntry) and holds no `.bridge-allow-empty`, and
// reports whether the deletion pass must spare it: when the DB carries rows
// for it (a suspected clean-empty mount), and when the count fails.
//
// Fail closed on a failed count: we can't audit, so the root is spared
// rather than letting the deletion pass run on untrusted state. CodeRabbit
// Major + Gemini medium on PR #289 — pre-fix the .warn+continue silently
// disabled the safety gate.
//
// links are the links to directories the walk of the root passed over
// (dirLinkTally), library-relative. A root holding nothing else is not a
// suspected mount failure (the walk stat'ed through each link to a
// directory, so the volume holding them is there), and its line says what it
// is instead: the scanner follows none of them, the sentinel the old hint
// asked for deletes the rows under them while the links still lead to them,
// and the way to index a linked directory is to make it a library root. Until
// 2026-09-29 the line was the mount-failure one, with that hint (backlog B74).
// The rows are kept either way, as before. The case is decided by the reading
// the watcher's look shares (lookAtContentlessRoot, B742).
func (s *Scanner) emptyRootMustBeSpared(ctx context.Context, root string, multiRoot bool, links []string) bool {
	look := lookAtContentlessRoot(ctx, s.store, root, multiRoot, len(links))
	switch look.reason {
	case rootAbsentUncounted:
		// Spared either way. A count the shutdown stopped is not reported:
		// the scan stops before its deletion pass regardless.
		if failure := ctxerr.WithoutCancellation(ctx, look.err); failure != nil {
			scanLogger.Warn("count tracks under root; conservatively sparing deletion for root",
				"root", root, "err", failure)
		}
	case rootOnlyDirLinks:
		scanLogger.Error(msgRootOnlyDirLinks, rootLineAttrs(root, rootLinkTarget(root),
			"rows_in_db", look.rows, "rows_under_links", s.rowsUnderDirLinks(ctx, links),
			"dir_links", len(links), "example", links[0], "hint", dirLinkSentinelHint)...)
	case rootAbsentEmpty:
		// For a linked root, the directory the walk found empty is the
		// one the link points at, and that is where the sentinel is
		// looked for (through the link), so the line names it.
		target := rootLinkTarget(root)
		hint := "place .bridge-allow-empty at the root to confirm intent"
		if target != "" {
			hint = "the root is a link and the directory it links to is empty: check that volume is mounted; " +
				"place .bridge-allow-empty in that directory to confirm intent"
		}
		scanLogger.Error("suspected clean-empty mount failure",
			rootLineAttrs(root, target, "rows_in_db", look.rows, "hint", hint)...)
	}
	return look.absent
}

// lookAtContentlessRoot is the one reading of a library root whose walk or
// listing found no library content (isLibraryEntry) and that holds no
// .bridge-allow-empty, by what the index holds under it and by dirLinks, the
// links to directories (dirLinkEntry) that walk or listing passed over. The
// scan's clean-empty guard (emptyRootMustBeSpared), the owning-root audit
// (auditOwningRootOnSubtreeMiss) and the watcher's look (lookAtRoot) all read
// such a root through it, so none tells the cases apart otherwise than the
// others: the look read a root holding only links to directories as an
// emptied mount point, and the watcher holding it said to check that its
// volume is mounted, while the guard told that root apart (backlog B742).
//
// The root is absent, its rows spared and the watcher holding it, when the
// index holds tracks under it (rootOnlyDirLinks where it holds a link to a
// directory, rootAbsentEmpty where it holds none) or cannot count them
// (rootAbsentUncounted). A root the index holds nothing of (a fresh install,
// a wiped library) reads as it is.
func lookAtContentlessRoot(ctx context.Context, store *Store, root string, multiRoot bool, dirLinks int) rootLook {
	n, err := store.CountTracksUnderRoot(ctx, root, multiRoot)
	switch {
	case err != nil:
		return rootLook{absent: true, reason: rootAbsentUncounted, err: err}
	case n == 0:
		return rootLook{}
	case dirLinks > 0:
		return rootLook{absent: true, reason: rootOnlyDirLinks, rows: n}
	}
	return rootLook{absent: true, reason: rootAbsentEmpty, rows: n}
}

// rootLook is what a look at a configured library root found
// (Scanner.lookAtRoot): whether the full scan would spare every row under it,
// the way the scan's guards read it, and how.
type rootLook struct {
	// absent: the root reads as a volume that is not mounted, or as one
	// holding nothing but links to directories over tracks the index holds
	// (rootOnlyDirLinks), whose rows the scan spares as well. reason says
	// how (the rootAbsent constants and rootOnlyDirLinks), "" when it does
	// not.
	absent bool
	reason string
	// rows is the number of tracks the index holds under the root, when the
	// look counted them.
	rows int
	// err is what showed it: the root's stat or listing, or the count.
	err error
}

// The ways a root reads as a volume that is not mounted (rootLook.reason).
const (
	// rootAbsentUnreachable: the root cannot be stat'ed through, the scan's
	// "root unreachable" (walkRoot): not there, a link to nothing.
	rootAbsentUnreachable = "unreachable"
	// rootAbsentUnreadable: its listing could not be read, which the scan's
	// walk records as an errored subtree.
	rootAbsentUnreadable = "unreadable"
	// rootAbsentEmpty: it holds no library content while the index holds
	// tracks under it and no .bridge-allow-empty says it is empty on purpose,
	// the scan's suspected clean-empty mount (emptyRootMustBeSpared).
	rootAbsentEmpty = "empty"
	// rootAbsentUncounted: it holds no library content and the tracks under
	// it could not be counted, which the scan takes as the clean-empty case.
	rootAbsentUncounted = "uncounted"
	// rootOnlyDirLinks: it holds no library content but links to directories,
	// which no walk follows, while the index holds tracks under it. Not a
	// volume that is not mounted: a link stat'ed through to a directory says
	// the volume holding the root is there (B74). The scan spares its rows
	// all the same and says so (msgRootOnlyDirLinks), so the watcher holds it
	// too, and its held line gives that account (heldHint, B742).
	rootOnlyDirLinks = "only-dir-links"
)

// lookAtRoot reads a configured root as the scan's guards read it, for a
// caller that must not act on a root whose volume is not mounted: the library
// watcher, which neither watches such a root nor scans it, and looks again
// until it reads as it did (B651, watcher_hold.go). It is absent where the
// full scan would spare every row under it: a root it cannot see (walkRoot's
// fsutil.WalkableRoot), one whose listing fails, and one that holds no
// library content (isLibraryEntry) and no .bridge-allow-empty while the index
// holds tracks under it, or cannot count them (emptyRootMustBeSpared), read
// through the reading the scan's guard shares (lookAtContentlessRoot), so a
// root holding nothing but links to directories reads as rootOnlyDirLinks, as
// the guard reads it. A root that holds content, the sentinel, or nothing the
// index knows of (a fresh install) reads as it is. The listing is read a
// batch at a time, so a root of thousands of folders is answered by its first
// entries, and it logs nothing: the caller says what it does about the
// answer.
func (s *Scanner) lookAtRoot(ctx context.Context, root string) rootLook {
	walkFrom, err := fsutil.WalkableRoot(root)
	if err != nil {
		return rootLook{absent: true, reason: rootAbsentUnreachable, err: err}
	}
	holds, dirLinks, err := dirHoldsLibraryContent(walkFrom, s.dataDir)
	if err != nil {
		return rootLook{absent: true, reason: rootAbsentUnreadable, err: err}
	}
	if holds || hasAllowEmptySentinel(root) {
		return rootLook{}
	}
	return lookAtContentlessRoot(ctx, s.store, root, len(s.Roots()) > 1, dirLinks)
}

// rootLookBatch is how many entries of a root's listing dirHoldsLibraryContent
// reads at a time.
const rootLookBatch = 64

// dirHoldsLibraryContent reports whether the directory dir holds library
// content (listingContent), reading its listing rootLookBatch entries at a
// time and stopping at the first batch that holds some, and how many links to
// directories the entries it read before that content hold: every one in the
// listing, when it holds no content.
func dirHoldsLibraryContent(dir string, dataDir fsutil.DataDir) (holds bool, dirLinks int, err error) {
	f, err := fsutil.OpenDir(dir)
	if err != nil {
		return false, 0, err
	}
	defer f.Close()
	for {
		entries, err := f.ReadDir(rootLookBatch)
		holds, links := listingContent(dir, entries, dataDir)
		dirLinks += links
		if holds {
			return true, dirLinks, nil
		}
		if errors.Is(err, io.EOF) {
			return false, dirLinks, nil
		}
		if err != nil {
			return false, dirLinks, err
		}
	}
}

// rootLineAttrs is a log line's attributes about a library root: the root,
// then what it links to when target (rootLinkTarget) is not "", then attrs.
// A line about what a walk of the root saw names the directory the walk
// looked in, which for a linked root is not the path in the config.
func rootLineAttrs(root, target string, attrs ...any) []any {
	out := []any{"root", root}
	if target != "" {
		out = append(out, "links_to", target)
	}
	return append(out, attrs...)
}

// rootLinkTarget names what a library root links to: the fully resolved
// directory when filepath.EvalSymlinks resolves it, else the link's own
// destination, which is what a dangling link (EvalSymlinks cannot resolve
// one) and a Windows junction (EvalSymlinks leaves one as it is, since Go
// 1.23) give. "" when the root is not a link, or its destination cannot be
// read.
func rootLinkTarget(root string) string {
	own, err := os.Lstat(filepath.Clean(root))
	if err != nil || own.IsDir() || own.Mode().IsRegular() {
		return ""
	}
	if own.Mode()&fs.ModeSymlink != 0 {
		if resolved, err := filepath.EvalSymlinks(root); err == nil {
			return resolved
		}
	}
	if dest, err := os.Readlink(root); err == nil {
		return dest
	}
	return ""
}

// rowsUnderDirLinks is countRowsUnderDirLinks over the scanner's store.
func (s *Scanner) rowsUnderDirLinks(ctx context.Context, links []string) any {
	return countRowsUnderDirLinks(ctx, s.store, links)
}

// countRowsUnderDirLinks is the number of rows a walk owns under the given
// links to directories (library-relative), for the guard's line and the
// owning-root audit's refusal: the rows the sentinel would delete while the
// links still lead to them. "unknown" when a count fails; the line is said
// anyway, and the rows are kept either way.
func countRowsUnderDirLinks(ctx context.Context, store *Store, links []string) any {
	total := 0
	for _, link := range links {
		n, err := store.CountOwnTracksUnderPrefix(ctx, link)
		if err != nil {
			return "unknown"
		}
		total += n
	}
	return total
}

// reportReconciliation logs a reconciliation pass that failed. One the
// shutdown stopped is not reported: its transaction rolled back, and the
// passes after it fail the same way on the same cancelled context, so a
// shutdown during the tail would otherwise put up to six failures (five
// passes, the year pass run twice) in the journal for passes that failed at
// nothing. The next scan reconciles.
func reportReconciliation(ctx context.Context, pass string, err error) {
	if failure := ctxerr.WithoutCancellation(ctx, err); failure != nil {
		scanLogger.Error(pass, "err", failure)
	}
}

// routedExclusionSet returns the set of UPnP-routed source paths that the
// reconciliation passes MUST skip. Routed rows are owned by the upstream
// ingest's skip-if-unchanged reconcile; the bridge-side reconcilers write the
// exact fields walkFieldsEqual diffs (AlbumArtist / Album / Year /
// TrackNumber), so reconciling a routed row makes the next UPnP walk see a
// mismatch and re-upsert it — resetting enriched_at and re-bumping indexed_at
// on every cycle (the PR #369 enrich→walk→wipe loop, otherwise re-opened via
// the reconciliation vector; mirrors the missing-pass's routed sparing, #370).
//
// FAIL CLOSED on a fetch error: these passes have no store-side NOT-IN backstop
// (unlike the missing-pass DELETE), so continuing with an empty exclusion set
// would reconcile routed rows. Aborting is safe — the Scan tail logs + continues
// (non-fatal) and the next scan retries. A filesystem-only library returns an
// empty set with no error and proceeds normally.
func (s *Scanner) routedExclusionSet(ctx context.Context) (map[string]struct{}, error) {
	routed, err := s.store.UPnPRoutedSourcePaths(ctx)
	if err != nil {
		return nil, fmt.Errorf("routed source paths: %w", err)
	}
	set := make(map[string]struct{}, len(routed))
	for _, p := range routed {
		set[p] = struct{}{}
	}
	return set, nil
}

// loadAndApplyReconciled loads the full Track for each changed target, stamps
// the reconciled value via set, skips rows deleted since the stream (not
// fatal), and persists the batch via apply. Shared by the post-scan
// reconciliation passes (album title, AlbumArtist, Year, the MBID year,
// TrackNumber); apply bumps indexed_at and leaves enriched_at untouched (see
// applyReconciledTracks). Each Track carries the version GetTrack read it at,
// and apply writes a row only while it still has that version: the enricher
// stamps rows while this tail runs, and a write of the tags_json read before
// a stamp would take the stamp's MBIDs away (backlog B187). The pass decided
// from the stream's values, read earlier still; while Scan holds the
// scanner's mutex the enricher is the one other writer of a row it may hold
// (routed rows are excluded), and it writes none of the fields a pass sets,
// only the MBIDs and the artwork.
func (s *Scanner) loadAndApplyReconciled(
	ctx context.Context,
	changed []ReconcileTarget,
	set func(t *Track, c ReconcileTarget),
	apply func(context.Context, []Track) (int, error),
) (int, error) {
	if len(changed) == 0 {
		return 0, nil
	}
	tracks := make([]Track, 0, len(changed))
	for _, c := range changed {
		t, err := s.store.GetTrack(ctx, c.Path)
		if err != nil {
			return 0, fmt.Errorf("get track %q: %w", c.Path, err)
		}
		if t == nil {
			continue // deleted between the stream and the get — skip, not fatal
		}
		set(t, c)
		tracks = append(tracks, *t)
	}
	if len(tracks) == 0 {
		return 0, nil
	}
	if hook := beforeApplyReconciledHookForTests; hook != nil {
		paths := make([]string, len(tracks))
		for i := range tracks {
			paths[i] = tracks[i].Path
		}
		hook(paths)
	}
	return apply(ctx, tracks)
}

// beforeApplyReconciledHookForTests, when non-nil, runs in
// loadAndApplyReconciled after a pass has read the rows it will write and
// before it writes them, with their paths: the window in which another
// writer (the enricher's stamp) can change a row the pass read. Set only by
// tests, before the scan, and cleared by them; production code MUST NOT set
// it.
var beforeApplyReconciledHookForTests func(paths []string)

// runScanWorker is one of NumCPU workers reading walker-supplied paths
// off `paths`, doing the early-skip GetTrack check + the CPU-bound
// Extract, and feeding completed Tracks into the writer's `writes`
// channel. Errors from GetTrack/Extract are logged-and-skipped (matches
// the legacy walker's "log + continue" semantics — a single corrupt
// FLAC must not abort the whole scan).
func (s *Scanner) runScanWorker(ctx context.Context, paths <-chan pathInfo, writes chan<- *Track, multiRoot bool, rootDirs map[string]struct{}, backed *backedPaths, wg *sync.WaitGroup) {
	defer wg.Done()
	// One ExtractContext per worker, reused across every track this
	// worker pulls. The pointers to s.folderArt and s.dirListings are
	// stable for the lifetime of the Scan (we replaced the values at the
	// top of Scan, and nothing else mutates the fields during the scan),
	// so all workers share the same single-flight maps: one listing and
	// one cover lookup per directory per scan. Empty s.artDir disables
	// local-artwork extraction inside ExtractWithContext. rootDirs is
	// the per-scan roots snapshot (cleaned) so the disc-subfolder
	// parent-art fallback can't climb out of the library.
	ec := &ExtractContext{
		SidecarIndex:    &s.dirListings,
		ArtworkCacheDir: s.artDir,
		FolderArtCache:  &s.folderArt,
		LibraryRootDirs: rootDirs,
		openAudio:       s.openAudio,
		readArt:         s.readArt,
		openCorrection:  s.openCorrection,
		checkDataDir:    func(p string) error { return s.dataDir.Check(p, s.Roots()) },
	}
	for pi := range paths {
		if ctx.Err() != nil {
			// Drain remaining paths without doing work so the walker
			// can close the channel and we exit cleanly.
			continue
		}
		// Per-iteration panic recovery: dhowden/tag and our own DSF/
		// DFF parsers can panic on malformed files (truncated ID3v2
		// headers, bad MP4 atom trees, FLAC blocks lying about their
		// length). Without recovery a single bad file would crash the
		// worker goroutine and reduce pool capacity for the rest of
		// the scan; with recovery the file is logged + skipped and
		// the worker proceeds to the next path on the channel.
		// Mirrors the same pattern processJob uses in
		// internal/transcode/pool.go.
		var tracksToWrite []*Track
		func() {
			defer func() {
				if r := recover(); r != nil {
					s.panickedCnt.Add(1)
					scanLogger.Error("panic extracting track",
						"path", pi.abs,
						"panic", r,
						"stack", string(debug.Stack()))
					tracksToWrite = nil
				}
			}()
			// SACD ISO container: one input file → N virtual track
			// rows (sacd.go — the 1:1 dispatcher below cannot express
			// it). The branch owns its OWN skip-gate keyed on the
			// representative first virtual row carrying the
			// container's size+mtime, so an unchanged image costs one
			// stat like any other file.
			if strings.EqualFold(filepath.Ext(pi.rel), ".iso") {
				tracksToWrite = s.processSACDISO(ctx, pi, ec)
				return
			}
			// Early-skip on unchanged-since-last-scan: matches the legacy
			// walker. Concurrent reads from N workers against the same
			// SQLite handle are fine (modernc.org/sqlite WAL mode allows
			// concurrent readers).
			//
			// The mtime comparison is Equal, NOT "stored >= file": a
			// same-size replacement carrying an OLDER mtime (cp -p
			// restore, backup rollback) is a changed file and must be
			// re-extracted — the pre-fix `!Before` gate skipped it
			// forever, serving stale tags.
			//
			// Recovery exception (PR #98 follow-up): if the existing row
			// carries a `local-<hash>` ArtworkMBID but the matching cache
			// file is missing on disk (operator wiped <dataDir>/artwork
			// after a scan, or copied the data dir without the artwork
			// subdir), fall through to re-extract so the cache is
			// rebuilt. Without this, the API serves 202+Retry-After
			// indefinitely for the missing local- mbid because the
			// enricher won't refetch a local- value. Pure UUID-bearing
			// rows AND empty-ArtworkMBID rows still take the fast skip —
			// the recovery cost is one os.Stat per `local-` track per
			// scan, scoped narrowly to the one case the cache might
			// genuinely need rebuilding.
			existing, statErr := s.store.GetTrackStat(ctx, pi.rel)
			if statErr != nil && ctx.Err() == nil {
				// Not fatal: a failed lookup only means we can't prove
				// the row is unchanged, so we fall through and
				// re-extract. Logged because silently losing the skip
				// gate turns every scan into a full re-extract of the
				// entire library — an expensive thing to have happen
				// quietly. (Previously this error was discarded.)
				//
				// Gated on ctx.Err() so a shutdown or scan timeout
				// doesn't emit one line per in-flight file across every
				// worker — that burst is normal cancellation, not a
				// lookup fault. Same posture as the enricher's
				// quiet-on-ctx-cancel logging.
				scanLogger.Warn("skip-gate lookup", "path", pi.rel, "err", statErr)
			}
			// A version-stale stamp (or a local-art recovery need) on a
			// size+mtime-UNCHANGED file must still re-extract — that is
			// the self-healing metadata-migration trigger (e.g. the MP4 ©
			// atom fix that recovers M4A year/composer): the first scan
			// after an ExtractorVersion bump re-extracts every stale row
			// once. But it routes through `reExtractUnchanged`'s
			// diff-guard, NOT the unconditional full path below — the
			// upsert bumps indexed_at + zeroes enriched_at + replaces
			// tags_json wholesale on EVERY conflicting row, so a naive
			// bump would surface the whole library in every iOS client's
			// next delta sync (twice: once for the re-extract wave, once
			// for the re-enrichment wave) and temporarily strip every
			// enricher-owned field. Only a genuinely CHANGED row (or one
			// whose merged re-extract differs) takes the full path.
			if existing != nil && statUnchanged(existing.Size, existing.MTimeNS, pi.info) {
				if s.rowIsCurrent(pi, existing, ec) {
					// The row is already there. A case-only twin of
					// this spelling can be reaped: the file was read
					// on an earlier pass, and this pass did not write.
					backed.add(pi.rel)
					// Even on the early-skip path we MUST reset the
					// missing_count for this row, otherwise a flap-
					// then-restore on a mtime-equal file (the exact
					// production case: silent partial enumeration came
					// back and the file never changed) leaves the
					// counter stuck and the row eventually gets reaped
					// even though it's right there on disk. The
					// UpsertTrack reset only fires on the slow extract
					// path; without this targeted reset the skip
					// optimization defeats the resilience contract.
					// Cheap PRIMARY-KEY UPDATE, no-op when already 0.
					cleared, err := s.store.ResetTrackMissingCount(ctx, pi.rel)
					s.noteMissingCleared(ctx, cleared, err, "reset missing_count on skip", pi.rel)
					return
				}
				// Content-unchanged but version-stale (or the local-art
				// cache needs rebuilding, or the lyrics sidecar or the
				// folder's cover changed): re-extract honestly, diff
				// before deciding what to write. A byte-identical merged
				// result becomes a light extractor_version stamp (no
				// indexed_at bump — see reExtractUnchanged); a real
				// change takes the normal upsert. The art-recovery case
				// lands on the stamp leg naturally: the fresh extract's
				// stampLocalArtwork already re-wrote the missing cache
				// file, and the row itself is unchanged. So does a cover
				// change beside a track whose embedded picture wins: the
				// stamp records the folder's new key. And so does a file
				// its extractor refuses: its row as it was, stamped
				// current and refused.
				if t := s.reExtractUnchanged(ctx, pi, multiRoot, ec, existing, backed); t != nil {
					tracksToWrite = []*Track{t}
				}
				s.callExtractHook(pi.abs)
				return
			}
			t := &Track{
				Path:    pi.rel,
				Size:    pi.info.Size(),
				ModTime: pi.info.ModTime().UTC(),
			}
			fillFromPath(t, pi.rel, multiRoot) // last-resort heuristics for files with no tags
			if err := ExtractWithContext(pi.abs, t, ec); err != nil {
				if kind := notAFileNow(pi.abs, err); kind != "" {
					// The walk saw a file here; what the worker
					// found is not one. The row would carry the
					// walk's stat of a file that is gone and the
					// path's tags in place of its own.
					warnNoLongerAFile(pi.rel, kind)
					return
				}
				if fault := readFault(err); fault != nil {
					// The file is there and was not read whole: t
					// is the path's guess, or part of the file,
					// under the file's own size and mtime, which the
					// skip gate would trust from the next scan on.
					s.keepUnread(ctx, pi, existing != nil, fault, backed)
					return
				}
				// A file read whole that its extractor refused (not
				// its format): indexed by name, as it always was, and
				// its row records the refusal, so the skip gate asks it
				// nothing more until the file or the extractor changes
				// (rowIsCurrent). Logged once for each size and mtime:
				// this path reads a file only when no row describes it
				// (new, changed, or its row could not be looked up).
				scanLogger.Error("extract", "path", pi.abs, "err", err)
				t.extractRefused = true
			}
			if existing != nil {
				// A folder cover the extraction could not read: the
				// row keeps the art it had (keepArtOfUnsettledRead),
				// and records folderArtUnsettledKey for the next scan.
				keepArtOfUnsettledRead(t, existing.ArtworkMBID)
			}
			s.noteUnsettledArt(pi.rel, t)
			// callExtractHook copies the hook before calling it, so a
			// concurrent test that nils it cannot nil-deref (Gemini
			// medium on PR #188).
			s.callExtractHook(pi.abs)
			tracksToWrite = []*Track{t}
		}()
		if len(tracksToWrite) == 0 {
			// An early-skip-unchanged hit, a panic during extraction,
			// or a non-expandable ISO. All paths skip the hand-off.
			continue
		}
		if ctx.Err() != nil {
			// A root change cancels this scan after the extract hook
			// and before the hand-off. The select below is random when
			// the writes channel can also take the track, so this check
			// comes first. continue drains the rest of the channel.
			continue
		}
		for _, tw := range tracksToWrite {
			s.noteFirstIndexed(ctx, tw, multiRoot)
			select {
			case writes <- tw:
			case <-ctx.Done():
				return
			}
		}
	}
}

// notAFileNow names what absPath is now when opening it failed with err
// because it is not a file (fsutil.NotAFile), and answers "" when it failed
// for another reason.
//
// A worker opens a path the walk judged a moment, or on a large library a
// long while, earlier, and a path can change in between: a file renamed over
// by a named pipe, a link repointed at a device. fsutil.OpenAsFile refuses
// such an open at once and names what it found, a named pipe, a device or a
// directory; a socket no open reaches (the kernel refuses it before there is
// a file to stat), so a failed open is followed by a stat of the path, as the
// walk would take one, to name that too.
func notAFileNow(absPath string, err error) string {
	if kind := fsutil.NotAFileKind(err); kind != "" {
		return kind
	}
	var pe *fs.PathError
	if !errors.As(err, &pe) || pe == nil || pe.Op != "open" {
		return ""
	}
	info, serr := os.Stat(absPath)
	if serr != nil {
		return ""
	}
	return fsutil.NotAFile(info.Mode())
}

// warnNoLongerAFile logs the path the walk handed a worker as a file that is
// no longer one when the worker opens it (notAFileNow), library-relative,
// with what it is now. Nothing is written for it: the row would carry the
// walk's stat of a file that is gone, and in place of the file's tags the
// path's (fillFromPath). The next walk sees what is there, and the row goes
// as a deleted file's does, after the missing-count grace. One line per path:
// what makes one is a swap inside the window between a walk and a worker,
// which nothing does to many paths at once.
func warnNoLongerAFile(rel, kind string) {
	scanLogger.Warn("audio file replaced after the walk by something that is not a file; nothing is written for it",
		"path", rel, "kind", kind)
}

// keepUnread answers a file the worker could not read whole (readFault: its
// open, or a read, seek or stat of it, failed with an EIO, an ESTALE, a
// permission, a file gone since the walk, ...): nothing is written for it.
// "We could not see this file" dominates, as it does in the deletion pass: a
// failed read says nothing about what the file holds. So a row it has is kept
// as it was, stat included, which is what makes the next scan read it again
// (a changed file's row still carries the old size and mtime; a version-stale
// one its old version), and a new file gets no row until a scan reads it
// whole. The row the worker would have written carried the file's own size
// and mtime with the path's guess at its tags, or part of them, and the skip
// gate kept it until the file changed again.
//
// The row's missing count is reset, as the skip gate resets an unchanged
// file's: the walk saw the file, and a row the walk sees ends the scan at
// zero. The scan's one line counts the file (unreadTally).
func (s *Scanner) keepUnread(ctx context.Context, pi pathInfo, hasRow bool, fault error, backed *backedPaths) {
	s.unread.note(pi.rel, fault)
	if !hasRow {
		return
	}
	// The row is already there, so a case-only twin of this spelling
	// can be reaped. A new spelling records nothing: it has no row.
	backed.add(pi.rel)
	cleared, err := s.store.ResetTrackMissingCount(ctx, pi.rel)
	s.noteMissingCleared(ctx, cleared, err, "reset missing_count of an unread file", pi.rel)
}

// keepSACDRowsSeen resets the missing count of every virtual row of the SACD
// container at pi, which the walk saw, where processSACDISO writes no row:
// the skip gate's early return, a read that did not complete, and a
// container that changed during the scan (backlog B217). The deletion pass
// counts a virtual row seen whenever its container is, and never counts it
// missing then; nothing reset its count, so a container hidden for one scan
// on three separate occasions had its rows deleted at threshold 3, with a
// tombstone each, while it was on disk (measured: the counts went 1, 1, 2,
// 2, and the third hide deleted them). A plain file seen unchanged has its
// count reset by the skip gate (ResetTrackMissingCount) and one whose read
// failed by keepUnread; a re-expansion's rows by the upserts that write
// them. The rows are every row under the container, by byte range
// (ResetTrackMissingCountsUnder): nothing but its virtual rows can be.
func (s *Scanner) keepSACDRowsSeen(ctx context.Context, pi pathInfo) {
	cleared, err := s.store.ResetTrackMissingCountsUnder(ctx, pi.rel)
	s.noteMissingCleared(ctx, cleared, err, "reset missing_count of an SACD container's rows", pi.rel)
}

// noteMissingCleared counts a reset that cleared a missing count
// (missingCleared), and logs its failure as msg, which a shutdown's
// cancellation silences.
func (s *Scanner) noteMissingCleared(ctx context.Context, cleared bool, err error, msg, rel string) {
	if cleared {
		s.missingCleared.Add(1)
	}
	if err == nil {
		return
	}
	if failure := ctxerr.WithoutCancellation(ctx, err); failure != nil {
		scanLogger.Warn(msg, "path", rel, "err", failure)
	}
}

// rowIsCurrent is the skip gate's question for a file whose size and mtime
// are its row's: is the row what extracting the file now would give it? Not
// when its extractor version is stale. When the row records that this
// version refused the file (TrackStat.ExtractRefused: read whole, not its
// format), yes, and nothing else is asked: the extraction of a refused file
// stops before its lyrics and its artwork, so no sidecar, cover or cache
// file can change what it is given, and each of those questions, asked of a
// refused row, said yes and re-read the file on every scan, forever
// (backlog B145). For any other row, no when its local-art cache file is
// missing, its lyrics sidecar changed, its folder's cover did, or, for a
// hybrid WavPack file, its correction file did (correctionDrifted, backlog
// B489).
func (s *Scanner) rowIsCurrent(pi pathInfo, existing *TrackStat, ec *ExtractContext) bool {
	if existing.ExtractorVersion < ExtractorVersion {
		return false
	}
	if existing.ExtractRefused {
		return true
	}
	return !s.needsLocalArtworkRecovery(existing.ArtworkMBID) &&
		!sidecarLyricsDrifted(pi.abs, existing, ec) &&
		!s.folderArtDrifted(pi.abs, pi.rel, existing, ec) &&
		!correctionDrifted(pi.abs, existing, ec)
}

// noteUnsettledArt counts, for the scan's one line (msgUnreadFolderArt),
// a track whose extraction could not read its folder's cover.
func (s *Scanner) noteUnsettledArt(rel string, t *Track) {
	if t.localArt == localArtUnsettled {
		s.artUnread.note(rel, t.localArtFailure)
	}
}

// needsLocalArtworkRecovery reports whether an unchanged-eligible
// track must still be re-extracted because its locally-curated
// artwork cache file went missing. Takes the bare ArtworkMBID rather
// than a *Track: that is the only field it ever read, and the skip
// gate now projects it via GetTrackStat instead of unmarshalling a
// whole Track. Returns true only when the value
// carries a `local-<hash>` prefix AND the matching
// `<artDir>/<mbid>-500.jpg` is absent. Pure UUID-bearing or empty-
// MBID rows always return false — those don't have a scanner-side
// cache to rebuild. Empty `s.artDir` also returns false (no local-
// artwork pipeline configured).
//
// The os.Stat cost is paid only on tracks with the `local-` prefix,
// not on the whole library — for a typical install this is 0% of
// rows on first scan and at most a fraction once local-artwork
// extraction has run.
func (s *Scanner) needsLocalArtworkRecovery(artworkMBID string) bool {
	if s.artDir == "" {
		return false
	}
	if !strings.HasPrefix(artworkMBID, "local-") {
		return false
	}
	cachePath := filepath.Join(s.artDir, artworkMBID+"-500.jpg")
	_, err := os.Stat(cachePath)
	if err == nil {
		return false
	}
	if os.IsNotExist(err) {
		return true
	}
	// Transient I/O error (NAS drop, permission flap, antivirus
	// lock). Recovery would force an audio-file reopen + tag re-
	// parse for every affected track on every flaky scan — much
	// worse than the alternative of leaving the existing local-
	// MBID in place until the underlying I/O issue resolves.
	// Pre-fix this branch fell through to `return true` and wasted
	// scan time on every NAS hiccup; CodeRabbit Major review on
	// the PR #98 fix-up commit caught it.
	scanLogger.Warn("local-art recovery probe failed",
		"path", cachePath, "err", err)
	return false
}

// reExtractUnchanged is the version-stale leg of the skip gate: the file's
// size+mtime are UNCHANGED but its extractor_version is stale (or its
// local-art cache file needs rebuilding, its lyrics sidecar drifted, or its
// folder's cover changed: folderArtDrifted), so it must re-extract — yet a
// blind hand-off to the upsert would bump indexed_at, zero enriched_at,
// and replace tags_json wholesale for a row that most likely didn't
// change, turning every ExtractorVersion bump into a full-library iOS
// delta plus a full re-enrichment crawl.
//
// It builds the fresh extract, merges the POST-SCAN-owned fields from the
// stored row (copy-old-only-where-fresh-is-zero — see
// mergePostScanFields), and compares both sides through
// marshalForStorage. Byte-identical → the versionStampOnly marker routes
// the row through StampExtractorVersionBatch (extractor_version +
// missing_count only). Different (the row genuinely gained something —
// e.g. parent-dir disc art) → the normal upsert path, whose indexed_at
// bump is exactly what lets iOS pull the improvement.
//
// A re-extraction that differs in a field a reconciliation pass writes
// (reconciledFieldsDiffer: the album, the album artist, the year, the track
// number) is decided by neither. The pass that rewrote the row's value from
// its directory's rows rewrites the file's value again, so until backlog
// B188 the diff called the row changed when its file was not: the upsert
// served the file's value, reset enriched_at, and the scan's tail reconciled
// it back (a second indexed_at bump), for every reconciled row on every
// ExtractorVersion bump; and a subtree scan, which runs no pass, served the
// file's value until the next full scan. Such a re-extraction is held,
// unmerged (awaitsReconcile), and the scan's tail writes it as the passes
// would leave it (settleHeldReconciles). At most maxHeldReconciles are held
// per scan; the rest are decided as before.
//
// Failure posture: a read that did not complete (readFault: an EIO, an
// ESTALE, a permission, a file gone since the walk) returns nil, writing
// and stamping nothing (keepUnread), so the row keeps its stale version and
// the next scan reads the file again: clobbering a good row with a partial
// extract would be strictly worse, and a transient NAS flap heals itself.
// That includes a read the extractor itself dropped (dhowden answers a
// failed read as a tag it cannot parse): ExtractWithContext says the file
// was not read whole, and until 2026-09-29, when it did not, such a partial
// extract reached the diff below as a changed row, replaced the stored one
// and was stamped current, which no later scan re-read. A stored-row LOOKUP
// failure fails OPEN to the full upsert (today's pre-guard behaviour —
// churn plus the same bounded post-scan re-fill window the
// mergePostScanFields maintenance note describes).
//
// A file its extractor REFUSED (read whole, not its format) is a read that
// completed, and its answer holds until the file or the extractor changes.
// The row keeps what it had (its tags may be what an older extractor read
// before a stricter one refused the file) and is stamped current and
// refused: versionStampOnly with extractRefused, so
// StampExtractorVersionBatch leaves its tags, its lyrics row, indexed_at and
// enriched_at as they are and records the folder-art key a refusal gets
// (folderArtNotLookedKey), and the skip gate asks the row nothing more
// (rowIsCurrent). This returned nil for a refusal too until backlog B145,
// and the file was re-read, and logged at ERROR, on every scan after an
// ExtractorVersion bump, forever. The refusal is logged only when the row
// did not record one: at the same size and mtime, it was logged when it
// was recorded. stored is the row's stat as the skip gate read it.
func (s *Scanner) reExtractUnchanged(ctx context.Context, pi pathInfo, multiRoot bool, ec *ExtractContext, stored *TrackStat, backed *backedPaths) *Track {
	t := &Track{
		Path:    pi.rel,
		Size:    pi.info.Size(),
		ModTime: pi.info.ModTime().UTC(),
	}
	fillFromPath(t, pi.rel, multiRoot)
	if err := ExtractWithContext(pi.abs, t, ec); err != nil {
		if kind := notAFileNow(pi.abs, err); kind != "" {
			warnNoLongerAFile(pi.rel, kind)
			return nil
		}
		if fault := readFault(err); fault != nil {
			s.keepUnread(ctx, pi, true, fault, backed)
			return nil
		}
		if stored == nil || !stored.ExtractRefused {
			scanLogger.Error("re-extract (version-stale)", "path", pi.abs, "err", err)
		}
		t.versionStampOnly = true
		t.extractRefused = true
		return t
	}
	s.noteUnsettledArt(pi.rel, t)
	old, err := s.store.GetTrack(ctx, pi.rel)
	if err != nil || old == nil {
		if err != nil && ctx.Err() == nil {
			scanLogger.Warn("version-stale diff lookup; falling back to full upsert",
				"path", pi.rel, "err", err)
		}
		return t
	}
	unmerged := *t
	mergePostScanFields(t, old)
	if reconciledFieldsDiffer(t, old) && s.mayHoldAnother() {
		unmerged.awaitsReconcile = true
		return &unmerged
	}
	markStampIfUnchanged(t, old)
	return t
}

// markStampIfUnchanged marks a merged re-extraction versionStampOnly when it
// marshals byte-identical to the stored row it was merged with, and leaves it
// for the full upsert otherwise, a marshal failure included: equality cannot
// be proved, so it fails open to the upsert.
//
// A re-extraction that differs from its row in the year pass's record alone
// (Track.taggedYear) is stamped too, with yearRecordOnly: nothing a client
// reads changed, and the stamp leg writes the record beside the stamp, at the
// version of the row it was merged with (backlog B756 round 3). Until then it
// took the full upsert, an indexed_at advance and an enrichment reset for a
// record (an older extractor's reading of 1950 replaced by 1968 under a
// served 2011, or a record dropped).
func markStampIfUnchanged(fresh, old *Track) {
	freshRaw, freshErr := marshalForStorage(fresh)
	oldRaw, oldErr := marshalForStorage(old)
	if freshErr != nil || oldErr != nil {
		return
	}
	if bytes.Equal(freshRaw, oldRaw) {
		fresh.versionStampOnly = true
		return
	}
	if !old.hasRowVersion || sameYearRecord(fresh.taggedYear, old.taggedYear) {
		return
	}
	freshBare, oldBare := *fresh, *old
	freshBare.taggedYear, oldBare.taggedYear = nil, nil
	freshRaw, freshErr = marshalForStorage(&freshBare)
	oldRaw, oldErr = marshalForStorage(&oldBare)
	if freshErr != nil || oldErr != nil || !bytes.Equal(freshRaw, oldRaw) {
		return
	}
	fresh.versionStampOnly = true
	fresh.yearRecordOnly = true
	fresh.rowVersion, fresh.hasRowVersion = old.rowVersion, true
}

// sameYearRecord reports whether a and b record the same tag: both none, or
// both a record of the same year (nil for a tag that gave none).
func sameYearRecord(a, b *yearRecord) bool {
	if a == nil || b == nil {
		return a == b
	}
	return sameIntPtr(a.year, b.year)
}

// mergePostScanFields copies the POST-SCAN-owned fields from the stored
// row onto a fresh re-extract, old-wins-only-where-fresh-is-zero. The
// set is DERIVED from the writers that mutate tags_json after the
// scanner: MarkEnriched (MusicBrainzAlbumID / ArtworkMBID / ArtistMBID —
// incl. its markSkipped resolveArtist leg), the enricher's acoustic
// fallback (applyAcousticFallback stamps MusicBrainzTrackID from the
// AcoustID recording id and commits through the same MarkEnriched), and
// the applyReconciledTracks passes (Album / AlbumArtist / Year /
// TrackNumber, and the year pass's record of what a tag said,
// taggedYear: mergeYear). Do NOT pad it with fields no post-scan writer touches
// (Genre, Composer, DiscNumber, …): those are extractor-owned, and
// copying old values for them would mask the very extractor changes an
// ExtractorVersion bump exists to apply. The passes also REWRITE values a
// file sets (a folder-name album, a minority album artist, a year of 0, a
// minority year in an album), which no copy-where-empty rule can keep
// without masking the same changes: a re-read still differing in one of
// those fields after this merge is judged by the passes themselves, at the
// scan's tail (reExtractUnchanged holds it, settleHeldReconciles writes it).
//
// Fresh-non-zero WINS: a re-extract that now finds a `local-` cover
// overrides a stored CAA UUID (the curated-art-outranks-remote
// contract), and a tag the file genuinely carries beats a reconciler
// fill. MusicBrainzTrackID follows the same rule and is NOT
// extractor-exclusive: the tag path fills it when the file carries a
// MUSICBRAINZ_TRACKID, and the fingerprint path fills it when the file
// does not — so omitting it (as this list did until the arm below
// landed) made every fingerprint-recovered row differ from its stored
// twin, take the full-upsert leg on an ExtractorVersion bump, and lose
// the recording MBID plus its enriched_at stamp.
//
// A file's release or recording id that is not an MBID (IsValidMBID) is
// read as no id, as the enricher reads it: the enricher drops such a
// release id and stores what its search finds, and the acoustic fallback
// stores the fingerprint's recording id over one. Until backlog B188 the
// merge kept the file's value wherever it was not empty, so each such row
// took the full upsert on every bump: it served the file's value again and
// was re-enriched.
//
// ArtistMBIDWithdrawn (backlog B1911b) is withdrawn for the performer the file
// names, so it is kept only while the file still names them: a file retagged to
// the id's real owner must not take the picture away from that owner.
//
// Maintenance contract: a future post-scan writer that gains a NEW
// field must be added here. Missing it makes the merged row DIFFER
// from the stored one, so the row takes the full-upsert leg and the
// fresh (zero) value overwrites the post-scan value — a bounded,
// self-healing loss window rather than silence: the upsert zeroes
// enriched_at (so the enricher re-fills its fields on the next pass)
// and the reconciliation passes re-run every scan. Still: add the
// field.
//
// ArtworkMBID has two writers, and only the enricher's value is
// post-scan: a `local-<sha256>` value is the SCANNER's (the enricher
// writes MusicBrainz ids, never over a `local-` one). So an old `local-`
// value is not copied onto a fresh extraction whose artwork pipeline
// ran and completed (localArtSettled) and found nothing: its cover is
// gone (a folder's cover.jpg removed, say), and the row loses it, as a
// changed file re-extracted on the full path always did; the upsert's
// enriched_at reset lets the enricher give it a network cover. Until
// 2026-09-29 the copy kept a removed cover's art forever (backlog
// B141). A pipeline that did not complete (localArtUnsettled: a folder
// cover it could not read or store) keeps the old value whatever it found
// (keepArtOfUnsettledRead), and one that did not run
// (localArtNotLooked), or could not store an embedded picture it read in
// the artwork cache (localArtWriteFailed), says nothing, so the old value
// is copied: dropped there, a wiped cache whose rewrite failed lost its
// cover for good, where the copy keeps it for needsLocalArtworkRecovery to
// retry.
func mergePostScanFields(fresh, old *Track) {
	keepArtOfUnsettledRead(fresh, old.ArtworkMBID)
	if fresh.ArtworkMBID == "" &&
		!(fresh.localArt == localArtSettled && !fresh.localArtWriteFailed &&
			isLocalArtworkMBID(old.ArtworkMBID)) {
		fresh.ArtworkMBID = old.ArtworkMBID
	}
	if fresh.ArtistMBID == "" {
		fresh.ArtistMBID = old.ArtistMBID
	}
	if fresh.Artist == old.Artist {
		fresh.ArtistMBIDWithdrawn = old.ArtistMBIDWithdrawn
	}
	if !IsValidMBID(fresh.MusicBrainzAlbumID) {
		fresh.MusicBrainzAlbumID = old.MusicBrainzAlbumID
	}
	if !IsValidMBID(fresh.MusicBrainzTrackID) {
		fresh.MusicBrainzTrackID = old.MusicBrainzTrackID
	}
	if fresh.Album == "" {
		fresh.Album = old.Album
	}
	if fresh.AlbumArtist == "" {
		fresh.AlbumArtist = old.AlbumArtist
	}
	mergeYear(fresh, old)
	if fresh.TrackNumber == nil {
		fresh.TrackNumber = old.TrackNumber
	}
}

// mergeYear is mergePostScanFields' rule for the year. A row the year pass
// moved holds the album's year and a record of what its tag said
// (Track.taggedYear, backlog B756): a re-read whose tag still reads so keeps
// both, so an ExtractorVersion bump stamps it, a tag that gave no year
// included; one whose tag now reads otherwise keeps its own reading and no
// record, and the passes judge it with that reading in place (the hold). A
// row the pass never moved keeps a stored year only where the fresh one is
// nil, as it always has.
func mergeYear(fresh, old *Track) {
	if old.taggedYear != nil {
		if sameIntPtr(fresh.Year, old.taggedYear.year) {
			fresh.Year = old.Year
			fresh.taggedYear = old.taggedYear
		}
		return
	}
	if fresh.Year == nil {
		fresh.Year = old.Year
	}
}

// processSACDISO is the worker leg for an `.iso` container: its own
// skip-gate (the generic gate keys `GetTrackStat` on `pi.rel`, and a
// container has NO row — the representative FIRST virtual row carries
// the container's size+mtime instead), then TOC parse + expansion
// (expandSACDContainer), then a journaled retire of any STALE virtual rows
// the fresh expansion no longer covers — a re-rip that SHRINKS (or an image
// that stopped being SACD) must not leave trailing rows alive forever
// behind the deletion pass's container-seen sparing.
//
// That retire runs at threshold 1, so the answer it acts on must be a
// completed one: "we could not see this file" dominates "it looks like it
// stopped being an SACD". A read that did not complete (an EIO, ETIMEDOUT
// or ESTALE from a NAS still serving the file) is an expansion ERROR, never
// the empty answer (sacdReadOutcome); a container that changed during the
// scan is skipped (expandSACDContainer), since a copy being written in place
// reads as a file that ends early. Either one leaves the rows exactly as
// they were, retired by nothing and rewritten by nothing, until a later scan
// reads the file whole.
//
// An unchanged image whose folder cover changed is not re-expanded. The
// representative row's folder-art key is the cover's identity, the same
// key a folder's tracks record, taken from the image's own directory.
// A drift, or a local cover whose cache file is gone, restamps every
// virtual row from that lookup. Artwork that changed is written whole.
// A key that moved while the artwork did not is recorded alone, so the
// next scan does not look again and a lyrics row the expansion does not
// carry is left where it is.
//
// Runs inside the worker's panic-recovery closure; returns nil for an
// image whose bytes and cover are unchanged, a non-SACD/plain-DSD/
// multichannel-only image, a parse or read failure (logged — the image
// contributes no rows), or a container that changed during the scan
// (logged, and left for the next one).
func (s *Scanner) processSACDISO(ctx context.Context, pi pathInfo, ec *ExtractContext) []*Track {
	// An image this process already probed whole and found nothing in,
	// unchanged since: no open, no probe (backlog B157).
	if s.knownNotSACD(pi) {
		s.noteSACDRead(pi.rel, nil)
		return nil
	}
	rep := SACDVirtualTrackPath(pi.rel, 1)
	existing, statErr := s.store.GetTrackStat(ctx, rep)
	if statErr != nil && ctx.Err() == nil {
		scanLogger.Warn("sacd skip-gate lookup", "path", pi.rel, "err", statErr)
	}
	if existing != nil && existing.Size == pi.info.Size() &&
		existing.MTimeNS == pi.info.ModTime().UnixNano() &&
		existing.ExtractorVersion >= ExtractorVersion {
		return s.unchangedSACD(ctx, pi, existing, ec)
	}

	tracks, changed, err := s.expandSACDContainer(pi)
	if err != nil {
		if kind := notAFileNow(pi.abs, err); kind != "" {
			warnNoLongerAFile(pi.rel, kind)
			return nil
		}
		scanLogger.Error("sacd expand", "path", pi.rel, "err", sacdLibraryRelative(err.Error(), pi))
		// A read that did not complete retires nothing, and the walk saw
		// the container: its rows are seen, as a plain file's are when its
		// read fails (keepUnread).
		s.keepSACDRowsSeen(ctx, pi)
		return nil
	}
	if changed != "" {
		scanLogger.Info("sacd container changed during the scan; left for the next one",
			"path", pi.rel, "change", changed)
		s.keepSACDRowsSeen(ctx, pi)
		return nil
	}

	// Retire virtual rows the fresh expansion no longer mints. The
	// container-seen sparing in the deletion pass deliberately keeps
	// EVERY virtual row of a present container, so supersession must
	// happen here, where the current track set is known. Routed through
	// the SAME journaled threshold writer the deletion pass uses
	// (threshold 1 = immediate, scoped delete) so client delta syncs
	// see the removals as tombstones.
	fresh := make(map[string]struct{}, len(tracks))
	for _, t := range tracks {
		fresh[t.Path] = struct{}{}
	}
	s.noteSACDRead(pi.rel, fresh)
	// Whether the retire below ran to the end: a "not an SACD" verdict is
	// recorded only then, or rows it could not list or retire would wait
	// for this process to end.
	retired := false
	if under, err := s.store.TrackPathsUnder(ctx, pi.rel); err == nil {
		retired = true
		var stale []string
		for _, p := range under {
			if _, ok := fresh[p]; ok {
				continue
			}
			if IsSACDVirtualPath(p) {
				stale = append(stale, p)
			}
		}
		if len(stale) > 0 {
			if n, derr := s.store.IncrementMissingTracksAndDeleteAtThreshold(ctx, stale, 1); derr != nil {
				retired = false
				if failure := ctxerr.WithoutCancellation(ctx, derr); failure != nil {
					scanLogger.Warn("sacd stale-row retire", "path", pi.rel, "err", failure)
				}
			} else if n > 0 {
				scanLogger.Info("sacd retired stale virtual rows", "path", pi.rel, "count", n)
			}
		}
	} else if ctx.Err() == nil {
		scanLogger.Warn("sacd stale-row listing", "path", pi.rel, "err", err)
	}

	if len(tracks) == 0 {
		scanLogger.Debug("iso is not an expandable SACD image", "path", pi.rel)
		if retired {
			s.noteNotSACD(pi)
		}
		return nil
	}
	s.forgetNotSACD(pi.rel)
	s.stampSACDFolderArt(pi, tracks, ec)
	return tracks
}

// sacdProbeStamp is the size and mtime of an `.iso` whose completed probe
// found nothing to expand (Scanner.notSACD).
type sacdProbeStamp struct {
	size, mtimeNS int64
}

// knownNotSACD reports whether pi is an image this process probed whole
// and found nothing in, at the size and mtime the walk sees now.
func (s *Scanner) knownNotSACD(pi pathInfo) bool {
	s.notSACDMu.Lock()
	defer s.notSACDMu.Unlock()
	st, ok := s.notSACD[pi.rel]
	return ok && st.size == pi.info.Size() && st.mtimeNS == pi.info.ModTime().UnixNano()
}

// noteNotSACD records pi's completed "nothing to expand" probe.
func (s *Scanner) noteNotSACD(pi pathInfo) {
	s.notSACDMu.Lock()
	defer s.notSACDMu.Unlock()
	if s.notSACD == nil {
		s.notSACD = make(map[string]sacdProbeStamp)
	}
	s.notSACD[pi.rel] = sacdProbeStamp{size: pi.info.Size(), mtimeNS: pi.info.ModTime().UnixNano()}
}

// forgetNotSACD drops rel's verdict once it expands, so the map holds only
// images that are not SACDs.
func (s *Scanner) forgetNotSACD(rel string) {
	s.notSACDMu.Lock()
	defer s.notSACDMu.Unlock()
	delete(s.notSACD, rel)
}

// unchangedSACD is the container skip gate once size, mtime and extractor
// version already match. A cover that has not moved leaves the rows seen
// and expands nothing. A cover that has is read through the folder-art
// lookup and written only as far as that reading changed the rows.
func (s *Scanner) unchangedSACD(ctx context.Context, pi pathInfo, existing *TrackStat, ec *ExtractContext) []*Track {
	if !s.sacdCoverDrifted(pi, existing, ec) {
		s.keepSACDRowsSeen(ctx, pi)
		return nil
	}
	tracks, err := s.sacdTracks(ctx, pi.rel)
	if err != nil || len(tracks) == 0 {
		s.warnSACDCover(ctx, "sacd cover restamp", pi.rel, err)
		s.keepSACDRowsSeen(ctx, pi)
		return nil
	}
	before := sacdArtworkIDs(tracks)
	s.stampSACDFolderArt(pi, tracks, ec)
	if sacdArtworkChanged(before, tracks) {
		return tracks
	}
	if sacdRepKeyMoved(SACDVirtualTrackPath(pi.rel, 1), existing.FolderArtKey, tracks) {
		s.warnSACDCover(ctx, "sacd cover key", pi.rel, s.store.stampFolderArtKeys(ctx, tracks))
	}
	s.keepSACDRowsSeen(ctx, pi)
	return nil
}

// sacdCoverDrifted reports whether the image's folder cover, or a local
// cover cache the representative row names, is no longer what that row
// recorded. An empty artwork cache asks nothing: there is no lookup to
// retry, and the key stays empty so a later cache still sees the drift.
func (s *Scanner) sacdCoverDrifted(pi pathInfo, existing *TrackStat, ec *ExtractContext) bool {
	if s.artDir == "" || existing == nil || ec == nil {
		return false
	}
	if s.needsLocalArtworkRecovery(existing.ArtworkMBID) {
		return true
	}
	return s.folderArtDrifted(pi.abs, pi.rel, existing, ec)
}

// sacdTracks reads the virtual rows under the container. A missing row is
// left out; an error returns what it has not, so the caller writes nothing
// and asks again next scan.
func (s *Scanner) sacdTracks(ctx context.Context, rel string) ([]*Track, error) {
	under, err := s.store.TrackPathsUnder(ctx, rel)
	if err != nil {
		return nil, err
	}
	tracks := make([]*Track, 0, len(under))
	for _, p := range under {
		if !IsSACDVirtualPath(p) {
			continue
		}
		t, err := s.store.GetTrack(ctx, p)
		if err != nil {
			return nil, err
		}
		if t != nil {
			tracks = append(tracks, t)
		}
	}
	return tracks, nil
}

// stampSACDFolderArt gives each virtual row the cover beside the image,
// through the folder lookup a folder's tracks use. The image path is what
// the key is taken from: a virtual path's directory is the area folder,
// which holds no cover. An empty artwork cache records nothing, so the
// key stays empty rather than the not-looked mark the gate never retries.
func (s *Scanner) stampSACDFolderArt(pi pathInfo, tracks []*Track, ec *ExtractContext) {
	if s.artDir == "" || ec == nil || len(tracks) == 0 {
		return
	}
	dir := filepath.Dir(pi.abs)
	for _, t := range tracks {
		if t == nil {
			continue
		}
		old := t.ArtworkMBID
		t.ArtworkMBID = ""
		applyFolderArtwork(dir, t, ec)
		keepArtOfUnsettledRead(t, old)
		if t.ArtworkMBID == "" && !sacdDroppedLocalCover(t, old) {
			t.ArtworkMBID = old
		}
		recordFolderArtKey(pi.abs, t, ec)
		s.noteUnsettledArt(t.Path, t)
	}
}

func sacdDroppedLocalCover(t *Track, old string) bool {
	return t.localArt == localArtSettled && !t.localArtWriteFailed && isLocalArtworkMBID(old)
}

func sacdArtworkIDs(tracks []*Track) []string {
	ids := make([]string, len(tracks))
	for i, t := range tracks {
		if t != nil {
			ids[i] = t.ArtworkMBID
		}
	}
	return ids
}

func sacdArtworkChanged(before []string, tracks []*Track) bool {
	for i, t := range tracks {
		if t != nil && t.ArtworkMBID != before[i] {
			return true
		}
	}
	return false
}

func sacdRepKeyMoved(rep, stored string, tracks []*Track) bool {
	for _, t := range tracks {
		if t != nil && t.Path == rep {
			return t.folderArtKey != stored
		}
	}
	return false
}

func (s *Scanner) warnSACDCover(ctx context.Context, msg, rel string, err error) {
	if err == nil {
		return
	}
	if failure := ctxerr.WithoutCancellation(ctx, err); failure != nil {
		scanLogger.Warn(msg, "path", rel, "err", failure)
	}
}

// What processSACDISO logs as the change when a container is not the file
// the walk saw, or not still (sacdContainerChange).
const (
	sacdChangedIdentity   = "the path names another file than the one read"
	sacdChangedDuringRead = "its size or mtime moved while it was read"
	sacdChangedSinceWalk  = "its size or mtime moved since the walk saw it"
)

// expandSACDContainer opens pi's container through the scanner's opener,
// expands it (expandSACD), and says whether the file it read is the one the
// walk saw and still there. changed is empty when it is; otherwise it says
// what moved, and processSACDISO then neither retires nor writes a row.
//
// The guard exists because a container being written in place (cp over it,
// a download to its final name, a NAS sync) reads as a file that ends early,
// and a read that stops at the end of a file is a COMPLETED read, whose
// answer, "not an SACD", retires every virtual row at threshold 1. It makes
// two comparisons, each between two stats that describe one thing the same
// way (sacdContainerChange):
//
//   - The handle's stat, taken before the first read, against a stat of the
//     path after it: the same file (os.SameFile), size and mtime. A write
//     during the read, or a rename over the path, moves one of them. On
//     Windows os.SameFile compares file indexes from
//     GetFileInformationByHandle; a handle's stat carries its index, and a
//     path's stat loads it when asked.
//   - The walk's stat against that same stat of the path after the read: the
//     same size and mtime. This covers the time before the open, which is
//     long (the walk runs ahead of the workers): a copy that truncated the
//     file then, and was idle while it was read, is caught only here. A
//     stat, because that is what the walk's stat is of the file read: a
//     regular file's own (its lstat, or on Windows its directory entry,
//     which for a file that is no link is what a stat of the path answers
//     too), and a linked container's TARGET's (walkedFileInfo), so a
//     symlinked container compares its target with its target. Compared
//     with an lstat, every symlinked container would read as moved, and
//     none would ever expand. Identity is NOT compared here: on Windows a
//     directory entry carries a file index only where the volume supports
//     object IDs, and none on FAT or exFAT (os/dir_windows.go), so
//     os.SameFile would call every container there moved, and none would
//     ever expand.
//
// The path is stat'ed after the handle is closed, so nothing of the
// expansion's is open while the guard looks. A stat that fails counts as a
// change: the guard cannot vouch for a file it cannot see.
//
// What it cannot see: an in-place overwrite that keeps the size and the
// inode inside one coarse mtime tick (FAT's 2 s), and a link repointed,
// after the walk, at another file with the size and mtime of the first.
// Until 2026-09-28 it could not see a write to a symlinked container's
// target before the open either: the walk's stat was then the link's own,
// and it was compared with the link's lstat. Where a directory listing and a
// stat of an unchanged file disagree (Windows documents that a listing's
// attributes on NTFS may lag the file's), the container reads as changed,
// and keeps its rows, unwritten, until the two agree.
func (s *Scanner) expandSACDContainer(pi pathInfo) (tracks []*Track, changed string, err error) {
	src, err := s.openSACDContainer(pi.abs)
	if err != nil {
		return nil, "", err
	}
	var (
		opened    fs.FileInfo
		openedErr error
	)
	func() {
		defer func() { _ = src.Close() }()
		opened, openedErr = src.Stat()
		tracks, err = expandSACD(src, pi.rel, pi.info.Size(), pi.info.ModTime().UTC())
	}()
	if err != nil {
		return nil, "", err
	}
	if openedErr != nil {
		return tracks, "stat of the opened container failed: " +
			sacdLibraryRelative(openedErr.Error(), pi), nil
	}
	post, statErr := os.Stat(pi.abs)
	if statErr != nil {
		return tracks, "stat of the container after the read failed: " +
			sacdLibraryRelative(statErr.Error(), pi), nil
	}
	return tracks, sacdContainerChange(pi.info, opened, post), nil
}

// sacdContainerChange is the in-motion guard's decision, apart from the stats
// it is made from so a test can drive every arm: walk is the walk's stat of
// the path (for a link, its target's), opened the stat of the handle the
// expansion read (taken before its first read), and post the path's stat
// after the read. It returns "" when nothing moved, and otherwise the first
// change it finds (expandSACDContainer says why these pairs, and not others).
func sacdContainerChange(walk, opened, post fs.FileInfo) string {
	switch {
	case !os.SameFile(opened, post):
		return sacdChangedIdentity
	case opened.Size() != post.Size() ||
		opened.ModTime().UnixNano() != post.ModTime().UnixNano():
		return sacdChangedDuringRead
	case walk.Size() != post.Size() ||
		walk.ModTime().UnixNano() != post.ModTime().UnixNano():
		return sacdChangedSinceWalk
	}
	return ""
}

// openSACDContainer opens the container at abs as a file
// (fsutil.OpenAsFile), or through the opener a test installed
// (Scanner.openSACD).
func (s *Scanner) openSACDContainer(abs string) (sacdContainer, error) {
	if s.openSACD != nil {
		return s.openSACD(abs)
	}
	f, _, err := fsutil.OpenAsFile(abs)
	if err != nil {
		return nil, err // never a nil *os.File inside a non-nil interface
	}
	return f, nil
}

// sacdLibraryRelative writes msg's mentions of pi's absolute path
// library-relative: the rule for a log line that names a library file
// (#1055). processSACDISO logs read and stat failures through it, and the
// *os.PathError an *os.File returns names the file's absolute path.
func sacdLibraryRelative(msg string, pi pathInfo) string {
	if pi.abs == "" {
		return msg
	}
	return strings.ReplaceAll(msg, pi.abs, pi.rel)
}

// runScanWriter is the single writer goroutine that consumes Tracks
// from `writes`, batches them into `scanBatchSize`-row chunks, and
// flushes via `Store.upsertTrackBatch` (one BEGIN/COMMIT per chunk).
// `committed` is incremented post-flush so `ScanProgress()` always
// reflects rows actually persisted to disk.
//
// hadRow answers whether a path had a row in the snapshot the scan took
// before its walk. A worker can read a file, or hold what it read here in
// the batch, while the console moves that file to the trash and deletes its
// row, so such a path is written only while it still has one (backlog
// B1801). A path that had none is new, and is written as it was read. A
// track the store refused is neither committed nor backed. nil asks it of
// no path.
//
// On a flush error we log and clear the batch — partial rows are lost
// but the scan continues. The legacy walker had the same behaviour
// (bare `log.Printf` on UpsertTrack failure); per-batch failure is
// rarer because a single transaction wraps many rows.
//
// A flush the shutdown stopped drops its batch too, deliberately, and
// says nothing. It is the same decision the drain below makes for every
// batch after a cancel, and nothing is lost that the next scan cannot redo:
// the skip gate compares each file against its STORED row, which the
// dropped write never touched, so the next scan re-extracts exactly what
// was dropped. Writing it on a context detached from the cancel instead
// would hold shutdown for a batch of up to scanBatchSize rows, for rows
// the next scan writes anyway.
// TestAScanStoppedInItsFinalWriteLosesNothingTheNextScanCannotRedo pins it.
//
// backed records each path this pass can stand behind. This goroutine adds
// a path a successful upsert or stamp persisted. The workers add a path
// the skip gate accepted and a path keepUnread kept because it already
// had a row. The deletion pass reads the set after both have returned. A
// failed flush, a held reconcile, a full write refused because the track's
// row was deleted since the snapshot, and a new spelling the worker could
// not read record nothing, so the case-only rename reap treats that spelling
// as unseen. A version stamp does not say whether it found its row: one
// deleted since the snapshot is still counted and recorded.
func (s *Scanner) runScanWriter(ctx context.Context, writes <-chan *Track, hadRow func(path string) bool, committed *atomic.Int64, backed *backedPaths, wg *sync.WaitGroup) {
	defer wg.Done()
	batch := make([]*Track, 0, scanBatchSize)
	flush := func() {
		if len(batch) == 0 {
			return
		}
		// Partition on the versionStampOnly marker (reExtractUnchanged):
		// unchanged version-stale rows, and the refusals of files whose
		// rows are kept, take the light stamp (no indexed_at /
		// enriched_at / tags_json churn), everything else the normal
		// upsert. Both legs keep the one-transaction-per-
		// batch shape and both count into `committed` so the admin
		// progress bar doesn't stall during an ExtractorVersion-bump scan.
		var full []*Track
		var stampRows []*Track
		for _, t := range batch {
			if t.awaitsReconcile {
				// Held for the scan's tail (settleHeldReconciles), which
				// reads the slice once this goroutine has returned.
				s.heldReconciles = append(s.heldReconciles, t)
				continue
			}
			if t.versionStampOnly {
				// Whole *Track, not just the path: the stamp leg carries
				// the freshly-captured audio_md5 (unexported field the
				// store reads directly) — a paths-only stamp would leave
				// the v32 column empty forever, because byte-identical
				// rows never reach the upsert leg.
				stampRows = append(stampRows, t)
			} else {
				full = append(full, t)
			}
		}
		committedRows := 0
		if len(full) > 0 {
			written, err := s.store.upsertTrackBatch(ctx, full, hadRow)
			if err != nil {
				if failure := ctxerr.WithoutCancellation(ctx, err); failure != nil {
					scanLogger.Error("upsert batch", "rows", len(full), "err", failure)
				}
			}
			committedRows += len(written)
			backed.addTracks(written)
		}
		if len(stampRows) > 0 {
			if err := s.store.StampExtractorVersionBatch(ctx, stampRows); err != nil {
				if failure := ctxerr.WithoutCancellation(ctx, err); failure != nil {
					scanLogger.Error("stamp extractor-version batch", "rows", len(stampRows), "err", failure)
				}
			} else {
				committedRows += len(stampRows)
				backed.addTracks(stampRows)
			}
		}
		if committedRows > 0 {
			n := committed.Add(int64(committedRows))
			s.progress.Store(n)
			// The stall clock advances on COMMITTED rows only — the same
			// signal `progress` reports. A scan that is reading but never
			// committing is exactly the case worth surfacing.
			s.noteScanProgress(time.Now())
		}
		batch = batch[:0]
	}
	for t := range writes {
		batch = append(batch, t)
		if len(batch) >= scanBatchSize {
			flush()
			if ctx.Err() != nil {
				// Honour cancellation between batches. The current
				// batch was just flushed; anything still inbound is
				// drained without flushing so workers can exit and
				// the writer can return promptly.
				for range writes {
				}
				return
			}
		}
	}
	flush()
}

// ScanSubtree walks just `dir` (which must be at or under one of
// the configured library roots) and feeds its audio files into the
// same worker → writer pipeline as `Scan`. Used by the fsnotify
// watcher (PR-4) for incremental updates after a debounced
// directory event — a 50k-track library doesn't need to walk every
// root just because one folder gained a file.
//
// Runs a deletion pass **scoped to the resolved subtree**: tracks
// and folders that were under `dir` per the previous DB state but
// are NOT seen this pass get deleted. The original cross-root
// concern ("could this be a moved file?") is closed by scope: a file
// that moved from /A/foo to /B/bar fires fsnotify on both, and each
// event's ScanSubtree only looks at rows under its own scope —
// /A/foo's scan deletes the source-side row, /B/bar's scan adds the
// destination-side row. No phantom duplicates, no ~6h wait for the
// next periodic full Scan.
//
// Honours the same errored-subtree sparing as Scan: a transient
// WalkDir error must not wipe rows for paths still on disk.
//
// Cancelable via ctx. Returns the count of rows committed by the
// writer goroutine. A subtree scan that resolves to no audio
// files is a fast no-op.
func (s *Scanner) ScanSubtree(ctx context.Context, dir string) (int, error) {
	epoch := s.rootEpoch.Load()
	s.noteBeforeScanLock()
	s.mu.Lock()
	defer s.mu.Unlock()
	// Before scanning and activeScans, so a scan a root change has
	// already superseded does not count as running. The publish follows
	// the check and still precedes every read of the roots.
	if err := s.abandonedForRootChange(ctx, epoch); err != nil {
		return 0, err
	}
	ctx, stop := s.beginCancellable(ctx)
	defer stop()
	// Same per-scan reset rationale as Scan(): each subtree scan starts
	// with a fresh folder-art single-flight cache and directory listings,
	// and counts its own unread files.
	s.resetScanCaches()
	defer s.resetScanCaches()
	s.unread.reset()
	s.artUnread.reset()
	s.missingCleared.Store(0)
	// The re-reads a return before the tail (settleSubtreeHeldReconciles)
	// leaves held are written as they stand.
	s.takeHeldReconciles()
	defer s.settleHeldUnreconciled(ctx)

	// Marks a scan in flight for the duplicates sweeper's commit-time
	// guard. ScanSubtree deliberately does NOT set `scanning` (that is
	// full-Scan-only and drives operator-facing surfaces), but it does
	// write duplicate stamps in its tail, so the sweeper must be able to
	// see it. See Scanner.activeScans.
	s.activeScans.Add(1)
	defer s.activeScans.Add(-1)

	rootsPtr := s.roots.Load()
	var roots []string
	if rootsPtr != nil {
		roots = *rootsPtr
	}
	if len(roots) == 0 {
		return 0, fmt.Errorf("no library roots configured")
	}
	multiRoot := len(roots) > 1
	// Cleaned ABSOLUTE roots set for the disc-subfolder parent-art
	// fallback's library boundary (ExtractContext.LibraryRootDirs). The
	// walk hands workers absolute paths, so a RELATIVE configured root
	// must be Abs'd here or the boundary key never matches and the
	// guard silently goes inert (filepath.Abs Cleans its result; the
	// error fallback keeps the raw-Clean form — strictly no worse than
	// no guard).
	rootDirs := make(map[string]struct{}, len(roots))
	for _, r := range roots {
		if abs, err := filepath.Abs(r); err == nil {
			rootDirs[abs] = struct{}{}
		} else {
			rootDirs[filepath.Clean(r)] = struct{}{}
		}
	}

	// Resolve `dir` to its parent root so relPath produces the
	// same library-relative form the full scan uses. Refuse when
	// the dir doesn't live under any configured root — silently
	// scanning unrelated paths would let an arbitrary fsnotify
	// event poison the manifest with garbage paths.
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return 0, fmt.Errorf("resolve %q: %w", dir, err)
	}
	// The owning root is the deepest configured root that holds absDir
	// (deepestRootOf), compared element by element: pre-fix strings.HasPrefix
	// was byte-exact, which broke on case-insensitive filesystems where an
	// event for `/Music/Album/track.flac` could surface against a configured
	// root path `/music` and false-negative (Gemini High on PR #79). The
	// deepest, where roots nest: a folder under a root configured inside
	// another is that root's, whichever is listed first (B651's fifth round;
	// nested_roots.go). An element that differs in case alone matches only
	// where the folder it is looked up in is established to fold case, never
	// by filepath.Rel, which on Windows folds in a case-sensitive folder too
	// (B651's sixth and seventh rounds): a nested root configured as USB is
	// the folder a walk spells usb on a volume that folds case, and on one
	// that does not, or cannot tell, another folder.
	_, owningRoot, tail := s.deepestRootOf(roots, absDir)
	if owningRoot == "" {
		return 0, fmt.Errorf("dir %q is not under any configured library root", dir)
	}
	// The root's own part of absDir in the root's configured spelling, so the
	// rows this scan writes carry the prefix the root's full scan gives them;
	// the part below the root stays as it was handed, the walk's own spelling
	// (B219: no respelling here). It differs from absDir's own in case alone,
	// and only where that names the same folder: the folder above it folds
	// case, established, and the two spellings, where both are there, are one
	// folder, so this never sends the scan into another root's folder.
	absDir = filepath.Join(owningRoot, tail)
	// Only a scan that starts above the data directory retires the rows in it.
	if s.dataDir.Names(owningRoot, absDir) {
		return 0, nil
	}

	// A subtree scan OF the root walks the root as Scan does: through it,
	// when the root is a link to a directory (fsutil.WalkableRoot, the
	// walkRoot docblock), with every path below it in the configured
	// spelling. Walked as the link, it saw one entry that is not a
	// directory, and the bounded deletion pass below, whose scope is then
	// the whole root, reaped every row under it at the threshold
	// (measured: three subtree scans of a linked root deleted every row,
	// and so did three of a DANGLING one). A root this walk cannot see
	// through (missing, a dangling link, a link into a mount that went
	// away) is "could not see": the scan stops here, before any row is
	// touched, as the owning-root audit stops it for a missing subtree.
	// Only the root is followed; a link to a directory below it is not
	// walked, by this scan or by Scan.
	walkFrom := absDir
	atRoot := false
	if tail == "." {
		atRoot = true
		if walkFrom, err = fsutil.WalkableRoot(absDir); err != nil {
			return 0, fmt.Errorf("library root %q cannot be seen: %w", owningRoot, err)
		}
	}

	// `relScope` is the library-relative path of the subtree being
	// scanned, used as the predicate for the bounded deletion pass.
	// Same form `relPath` produces for everything the walker upserts,
	// so set membership in `seen`/`seenFolders` is directly
	// comparable against the snapshot keys.
	relScope := relPath(owningRoot, absDir, multiRoot)
	// The roots configured inside the owning root that are, or may be, at or
	// below the folder this scan walks, which it spares while one reads as not
	// mounted, reached by the walk or not (protectNestedRoots, after the
	// snapshots below); and those that may hold the folder in another
	// spelling, which the owning root took it from only because folding was
	// not established (holding, below).
	c := s.caseLook()
	var nested, holding []nestedRoot
	for _, n := range s.nestedRootsUnder(roots, owningRoot) {
		if _, ok := c.under(absDir, n.abs, true); ok {
			nested = append(nested, n)
		} else if _, ok := c.under(n.abs, absDir, true); ok {
			holding = append(holding, n)
		}
	}

	// Subtree-scoped "before" snapshots. Smaller than Scan's whole-
	// library snapshot — one query per scope — and the deletion pass
	// only considers rows that were already inside the scope.
	beforeTracks, err := s.store.TrackPathsUnder(ctx, relScope)
	if err != nil {
		return 0, fmt.Errorf("list existing tracks under %q: %w", relScope, err)
	}
	beforeTrackSet := make(map[string]struct{}, len(beforeTracks))
	for _, p := range beforeTracks {
		beforeTrackSet[p] = struct{}{}
	}
	// The scope can be one audio file, whose own row TrackPathsUnder does not
	// list: what is below a path never holds the path. The writer has to know
	// that the file had a row, and the deletion pass has no say over it, so
	// it is asked apart and beforeTrackSet stays what lies below the scope.
	scopeRow, err := s.store.GetTrackStat(ctx, relScope)
	if err != nil {
		return 0, fmt.Errorf("look up the row of %q: %w", relScope, err)
	}
	hadRow := func(path string) bool {
		_, had := beforeTrackSet[path]
		return had || (scopeRow != nil && path == relScope)
	}
	beforeFolders, err := s.store.FolderPathsUnder(ctx, relScope)
	if err != nil {
		return 0, fmt.Errorf("list existing folders under %q: %w", relScope, err)
	}
	beforeFolderSet := make(map[string]struct{}, len(beforeFolders))
	for _, p := range beforeFolders {
		beforeFolderSet[p] = struct{}{}
	}

	seen := make(map[string]struct{}, len(beforeTrackSet))
	seenFolders := make(map[string]struct{}, len(beforeFolderSet))
	errorSubtrees := make(map[string]struct{})
	pass := s.protectNestedRoots(ctx, owningRoot, nested, multiRoot,
		[]map[string]struct{}{beforeTrackSet, beforeFolderSet}, errorSubtrees)
	// A nested root that may hold this folder in another spelling, where
	// which root it is could not be established (caseLook.sameName counts an
	// Unknown answer as two folders, what is spared as one): while it reads
	// as not mounted, this scan reaps nothing (B651's seventh round).
	for _, n := range holding {
		if s.lookAtRoot(ctx, n.root).absent {
			errorSubtrees[relScope] = struct{}{}
			break
		}
	}
	// The playlist files this walk passes, for the scoped playlist-file
	// pass after the deletion passes (backlog B431).
	playlists := make(map[string]playlistSighting)
	var tallies walkTallies

	paths := make(chan pathInfo, scanChannelBuffer)
	writes := make(chan *Track, scanChannelBuffer)

	s.setScanRootBase(roots, multiRoot)
	committed := new(atomic.Int64)
	backed := newBackedPaths()
	nWorkers := runtime.NumCPU()
	var workersWG sync.WaitGroup
	for i := 0; i < nWorkers; i++ {
		workersWG.Add(1)
		go s.runScanWorker(ctx, paths, writes, multiRoot, rootDirs, backed, &workersWG)
	}

	var writerWG sync.WaitGroup
	writerWG.Add(1)
	go s.runScanWriter(ctx, writes, hadRow, committed, backed, &writerWG)

	// Subtree walker: same shape as walkRoot, including the err-
	// callback's errored-subtree recording so the deletion pass
	// below skips rows under transiently-unreachable directories.
	// `observed` counts the library content below the walk's start
	// (isLibraryEntry, as walkRoot counts it), for the clean-empty
	// guard a scan of the root runs after the walk.
	var observed int
	walkErr := fsutil.WalkConfigured(walkFrom, func(abs string, d fs.DirEntry, err error) error {
		if err != nil {
			// `fs.ErrNotExist` on the subtree root (or any descendant)
			// is the SIGNAL we're here for — fsnotify fired because the
			// directory was deleted/renamed, and the bounded deletion
			// pass below is what reaps the now-stale rows. Recording
			// errorSubtrees in this case would spare exactly the rows
			// we came to clean (CodeRabbit Major review on PR #160's
			// first commit).
			//
			// FUSE drop mode (c) — host-dir-vs-mount-state distinction:
			// a cleanly-unmounted FUSE binds the host directory back to
			// an empty inode, so the owning root *succeeds* `os.Stat`
			// while nested paths fail with `fs.ErrNotExist`
			// indistinguishable from "operator rm -rf'd this folder."
			// Naive trust-on-fs.ErrNotExist would let the bounded
			// deletion pass nuke every row under the dropped mount.
			// Audit the owning root before proceeding:
			//   (i) os.Stat root — if missing/unreadable, hard error.
			//   (ii) os.ReadDir root — any error is a hard stop (we
			//        can't audit the root, so the state is untrusted).
			//   (iii) only if ReadDir succeeds AND the root holds no
			//        library content (holdsLibraryContent: a .DS_Store
			//        or an @eaDir is none) AND no .bridge-allow-empty
			//        sentinel AND DB has tracks → hard error.
			// Otherwise (root alive AND holding content, or sentinel present)
			// fs.ErrNotExist on the subtree is a legitimate operator
			// delete and the bounded deletion pass runs as before.
			if errors.Is(err, fs.ErrNotExist) {
				return s.auditSubtreeMiss(ctx, abs, owningRoot, multiRoot)
			}
			// Genuine transient failures (permission flap, EACCES, NAS
			// drop) still record the subtree so the spare kicks in.
			scanLogger.Warn("subtree walk", "path", abs, "err", err)
			key := abs
			if d != nil && !d.IsDir() {
				key = filepath.Dir(abs)
			}
			errorSubtrees[relPath(owningRoot, key, multiRoot)] = struct{}{}
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() {
			// `abs != walkFrom` exempts the walk entry — same contract as
			// walkRoot's: the skip heuristic prunes DISCOVERED
			// descendants, never the explicitly-targeted directory.
			// Reachable when a configured root is itself dot-named.
			if abs != walkFrom {
				// A root nested in this one that reads as not mounted:
				// walkRoot's decision (protectNestedRoots).
				if pass.has(abs) {
					errorSubtrees[relPath(owningRoot, abs, multiRoot)] = struct{}{}
					return filepath.SkipDir
				}
				if !isLibraryEntry(abs, d.Name(), true) || s.dataDir.Names(owningRoot, abs) {
					return filepath.SkipDir
				}
				observed++
			}
			info, err := d.Info()
			if err != nil {
				// Stat failure on a directory must record the subtree
				// as errored so the deletion pass spares its folder
				// row AND any tracks under it. Without this, a
				// transient stat failure (NAS drop mid-walk) on a
				// directory whose row already existed would silently
				// leak through and the row would be reaped — same
				// regression class the file-stat branch below
				// addresses.
				scanLogger.Warn("subtree dir stat", "path", abs, "err", err)
				errorSubtrees[relPath(owningRoot, abs, multiRoot)] = struct{}{}
				return nil
			}
			rel := relPath(owningRoot, abs, multiRoot)
			if err := s.store.UpsertFolder(ctx, &Folder{Path: rel, ModTime: info.ModTime().UTC()}); err != nil {
				// Surface the failure but treat the row as errored-
				// subtree so the bounded deletion pass spares it AND
				// its descendants — without this guard, an UpsertFolder
				// failure on a pre-existing row would leave seenFolders
				// unmarked and the deletion pass would reap a still-
				// valid row (CodeRabbit Major review on PR #160's
				// second round).
				if failure := ctxerr.WithoutCancellation(ctx, err); failure != nil {
					scanLogger.Error("subtree upsert folder", "path", rel, "err", failure)
				}
				errorSubtrees[rel] = struct{}{}
				return nil
			}
			seenFolders[rel] = struct{}{}
			return nil
		}
		// A link to a directory: walkRoot's decision (dirLinkEntry). The
		// subtree scanned can be one itself (a scan asked for at a link's
		// path), which WalkDir hands over as its one entry.
		through := throughStat{abs: abs}
		if info, linked := dirLinkEntry(d.Type(), d.Name(), through.stat); linked {
			rel := relPath(owningRoot, abs, multiRoot)
			tallies.dirLinks.note(rel)
			if isLibraryEntry(abs, d.Name(), false) {
				tallies.noteNotAFile(rel, info.Mode())
			}
			return nil
		}
		// walkRoot's decision for a playlist file (notePlaylistFile).
		if notePlaylistFile(abs, relPath(owningRoot, abs, multiRoot), d, through.stat, playlists) {
			return nil
		}
		if !isLibraryEntry(abs, d.Name(), false) {
			return nil
		}
		observed++
		// The same decision walkRoot makes (walkedFileInfo), and the same
		// answer to each verdict.
		rel := relPath(owningRoot, abs, multiRoot)
		info, verdict, err := walkedFileInfo(d.Type(), d.Info, through.stat)
		switch verdict {
		case walkedFileStatFailed:
			scanLogger.Warn("subtree stat", "path", abs, "err", err)
			errorSubtrees[relPath(owningRoot, filepath.Dir(abs), multiRoot)] = struct{}{}
			return nil
		case walkedFileTargetUnreadable:
			errorSubtrees[rel] = struct{}{}
			tallies.noteUnreadable(rel, err)
			return nil
		case walkedFileNotAFile:
			tallies.noteNotAFile(rel, info.Mode())
			return nil
		}
		seen[rel] = struct{}{}
		select {
		case paths <- pathInfo{abs: abs, rel: rel, info: info}:
		case <-ctx.Done():
			return ctx.Err()
		}
		return nil
	})

	close(paths)
	workersWG.Wait()
	s.scanSingleRootBase = ""
	close(writes)
	writerWG.Wait()
	// A subtree scan looks each insert up on its own. It keeps no
	// snapshot and does not clear saved dates.
	s.firstIndexed = nil

	// Surface cancellation so a partial subtree update doesn't
	// look like a clean completion (CodeRabbit Major post-merge
	// on PR #83). `Scan` carries the identical guard before its
	// own deletion pass; converting ctx.Err() to nil here would
	// let the watcher's debounce loop log a success line for a
	// scan that actually only committed a prefix of the work.
	// Skip the deletion pass on cancel for the same reason —
	// half-walked state is a poor input.
	if ctx.Err() != nil {
		return int(committed.Load()), ctx.Err()
	}
	if walkErr != nil {
		return int(committed.Load()), walkErr
	}
	tallies.report()
	s.unread.report()
	s.artUnread.reportAs(msgUnreadFolderArt)

	// FUSE drop mode (b), the guard Scan runs after each root's walk, for a
	// subtree scan of the root: a root that holds nothing, over a store
	// that carries rows for it and with no `.bridge-allow-empty`, is a
	// suspected clean-empty mount, and its rows are spared. The owning-root
	// audit covers a subtree that is not there; nothing covered the root
	// itself, so a subtree scan of an emptied mount point, or of a linked
	// root whose target is one, reaped every row under it at the threshold
	// while Scan spared them (measured on a plain root: three subtree scans,
	// every row deleted, no line logged). A root whose walk already failed
	// is spared by that failure and says so, as in Scan.
	rootSentinel := relPath(owningRoot, owningRoot, multiRoot)
	if _, errored := errorSubtrees[rootSentinel]; atRoot && !errored && observed == 0 &&
		!hasAllowEmptySentinel(owningRoot) && s.emptyRootMustBeSpared(ctx, owningRoot, multiRoot, tallies.dirLinks.rels) {
		errorSubtrees[rootSentinel] = struct{}{}
	}

	// Bounded deletion pass: only rows that were under `relScope`
	// to begin with are candidates, so a cross-root move (the
	// original concern) cleans the source-side row from /A/foo's
	// scan and the destination-side row already came in via
	// /B/bar's scan. Same missing_count threshold model as the
	// full-scan path — see Scan's docblock for the rationale.
	threshold := s.effectiveDeleteThreshold()
	// Same UPnP-routed exclusion the full-scan pass runs. Reachable
	// here: a single-root watcher event at the library root yields
	// relScope "." which short-circuits TrackPathsUnder to the WHOLE
	// library, so every routed row lands in beforeTrackSet. The
	// store-side NOT-IN guard stops the reap today, but the counter
	// still climbs — and a row that later leaves upnp_track_routing
	// (server retired / re-UDN'd) is then already far past threshold
	// and gets reaped on its next pass.
	routedSet := s.routedPathSet(ctx)
	missingTracks := make([]string, 0)
	renamed := make([]string, 0)
	sparedTracks := 0
	renames := caseOnlyRenames(beforeTrackSet, seen)
	backedFolds := backedSeenFolds(renames, seen, backed)
	for p := range beforeTrackSet {
		if _, ok := seen[p]; ok {
			continue
		}
		if c, ok := SACDVirtualContainer(p); ok {
			if _, containerSeen := seen[c]; containerSeen {
				// SACD virtual rows never appear in a disk walk — the
				// row is SEEN whenever its CONTAINER is (the routed-row
				// hazard, one row-species over; the iOS scanner's
				// reapRowIsSeen mirror). A container genuinely gone
				// falls through and its rows reap at the threshold;
				// rows a re-expansion superseded are retired
				// immediately by processSACDISO, never here.
				continue
			}
		}
		if _, routed := routedSet[p]; routed {
			continue
		}
		// Walk-error sparing before the rename reap — see the full-scan
		// deletion pass above for why the order is load-bearing.
		if isUnderErroredSubtree(p, errorSubtrees) {
			sparedTracks++
			continue
		}
		if reapCaseRename(p, renames, backedFolds) {
			// Same backed-spelling rule as the full-scan pass.
			renamed = append(renamed, p)
			continue
		}
		missingTracks = append(missingTracks, p)
	}
	// tracksDelErr / foldersDelErr are deliberately DISTINCT names. They
	// were both `derr`, and because a short declaration only introduces
	// the variables that are new, the folders pass below RE-ASSIGNED the
	// tracks pass's error in the same block — so the restamp gate at the
	// tail read the wrong one and skipped the pass whenever the tracks
	// pass failed while the folders pass succeeded. Separate names make
	// that class of clobber impossible rather than merely fixed.
	// Scan's rule for rows under a link to a directory (firstMissesUnderDirLinks).
	linkMisses := s.firstMissesUnderDirLinks(ctx, missingTracks, &tallies.dirLinks)
	tracksPass, tracksDelErr := s.store.IncrementMissingTracks(ctx, missingTracks, threshold)
	deletedTracks := tracksPass.Deleted
	if failure := ctxerr.WithoutCancellation(ctx, tracksDelErr); failure != nil {
		scanLogger.Error("subtree missing-count tracks pass", "err", failure, "missing", len(missingTracks))
	} else if tracksDelErr == nil {
		linkMisses.report(threshold)
	}
	if len(renamed) > 0 {
		if err := s.store.DeleteTracksBatch(ctx, renamed); err != nil {
			if failure := ctxerr.WithoutCancellation(ctx, err); failure != nil {
				scanLogger.Error("subtree case-only rename reap", "err", failure, "renamed", len(renamed))
			}
		} else {
			scanLogger.Info("reaped stale rows from case-only rename", "renamed", len(renamed))
		}
	}
	missingFolders := make([]string, 0)
	sparedFolders := 0
	for p := range beforeFolderSet {
		if _, ok := seenFolders[p]; ok {
			continue
		}
		if isUnderErroredSubtree(p, errorSubtrees) {
			sparedFolders++
			continue
		}
		missingFolders = append(missingFolders, p)
	}
	deletedFolders, foldersDelErr := s.store.IncrementMissingFoldersAndDeleteAtThreshold(ctx, missingFolders, threshold)
	if failure := ctxerr.WithoutCancellation(ctx, foldersDelErr); failure != nil {
		scanLogger.Error("subtree missing-count folders pass", "err", failure, "missing", len(missingFolders))
	}
	if sparedTracks > 0 || sparedFolders > 0 {
		scanLogger.Warn("subtree scan spared rows from deletion pass (parent walk error)",
			"tracks", sparedTracks, "folders", sparedFolders, "subtrees", len(errorSubtrees))
	}
	if len(missingTracks) > 0 || len(missingFolders) > 0 {
		scanLogger.Info("subtree scan missing rows",
			"tracks_missing", len(missingTracks), "tracks_deleted", deletedTracks,
			"folders_missing", len(missingFolders), "folders_deleted", deletedFolders,
			"threshold", threshold)
	}

	// The playlist files under the scope (backlog B431), Scan's pass with
	// the scope the deletion passes used.
	s.indexPlaylistFiles(ctx, relScope, false, playlists, errorSubtrees, seen, backed)

	// Duplicate stamping, same tail position as the full Scan. A subtree
	// scan mutates exactly the two inputs the stamps are derived from:
	// its upserts can retag a row out of (or into) a group — and the
	// upserts deliberately leave the v31 dupe columns alone, on the
	// stated premise that "the full-scan tail runs in the SAME scan as
	// these upserts", which is true of Scan and was never true here — and
	// its bounded deletion pass can reap a group's served winner. Without
	// this pass a row that stopped being a duplicate kept
	// `dupe_suppressed = 1` and stayed invisible to every client until
	// the next full scan, up to ScanIntervalSec (6h by default) away.
	//
	// Whole-library, like Scan's, NOT subtree-scoped: duplicates group
	// ACROSS directories, so an election run inside one subtree cannot
	// see the twin that lives in another. But the pass is two full-table
	// json_extract streams (the StreamTrackDupeRefsUnderPrefix cost
	// class), and unlike Scan this runs per debounced watcher event — so
	// it is gated on an input to the stamps having moved: a row this scan
	// touched, or a stamped row deleted anywhere since the last pass
	// (stampsBehindDeletions). The second term is not a nicety. The
	// console's delete retires its rows BEFORE the subtree scan it runs,
	// which then writes and reaps nothing, and until backlog B218 this
	// gate stayed shut there: delete a duplicate's served copy and the
	// copy it suppressed stayed hidden on every device until the next
	// full scan (6 h by default), which this comment called the safety
	// net. A deletion of a row that carried no stamp moves nothing, and
	// costs no pass.
	//
	// The error term is the TRACKS pass's specifically. The folders pass
	// writes a different table that is not an input to the stamps at all,
	// so its failure says nothing about their staleness — and it is the
	// one the gate used to read, back when both errors shared the name
	// `derr`. A tracks-pass error opens the gate because this caller
	// cannot see how far that pass got: today it is one transaction that
	// rolls back whole, but the gate must not depend on the store keeping
	// that shape, and the cost of being wrong in this direction is one
	// DB-only pass against leaving a group with no served member.
	// Non-fatal. A tracks pass the shutdown stopped opens the gate too; the
	// pass then fails at its first read on the same cancelled context, and
	// restampDuplicatesNonFatal does not report that.
	//
	// A missing count is an input too (dupes.Row.Missing: a row the last
	// scan did not find never wins its group, backlog B756 round 2), and it
	// moves without a write or a delete: the pass counts a deleted copy
	// missing for the first time inside the deletion grace
	// (tracksPass.NewlyMissing), and the skip gate clears the count of a file
	// that came back unchanged (missingCleared). Until round 3 neither opened
	// the gate, so a subtree scan after the winning copy's file went left it
	// elected and the copy still there suppressed, and one after it came back
	// left it suppressed, each until a full scan (6 h by default). A row
	// already missing that stays missing moves nothing, and costs no pass.
	settled := s.settleSubtreeHeldReconciles(ctx)
	if committed.Load() > 0 || settled > 0 || deletedTracks > 0 || len(renamed) > 0 || tracksDelErr != nil ||
		tracksPass.NewlyMissing > 0 || s.missingCleared.Load() > 0 || s.stampsBehindDeletions(ctx) {
		s.restampDuplicatesNonFatal(ctx)
	}

	return int(committed.Load()) + settled, nil
}

// settleSubtreeHeldReconciles writes a subtree scan's held re-reads
// (reExtractUnchanged) as the reconciliation passes will leave them, as a full
// scan's reconciliation head does (settleHeldReconciles), and returns how many
// rows it wrote. A subtree scan runs no pass, and until backlog B188 a
// re-read of a reconciled row (a folder whose cover was touched: B141) served
// the file's value until the next full scan. Without a routed set the held
// re-reads are written as they stand.
func (s *Scanner) settleSubtreeHeldReconciles(ctx context.Context) int {
	if len(s.heldReconciles) == 0 || ctx.Err() != nil {
		return 0
	}
	routedSet, err := s.routedExclusionSet(ctx)
	if err != nil {
		if failure := ctxerr.WithoutCancellation(ctx, err); failure != nil {
			scanLogger.Error("held re-reads written unreconciled: routed exclusion set", "err", failure)
		}
		return s.settleHeldUnreconciled(ctx)
	}
	return s.settleHeldReconciles(ctx, routedSet)
}

// auditSubtreeMiss is ScanSubtree's answer to a subtree that is not there:
// nil, so the bounded deletion pass reaps its rows, once the owning root
// passes auditOwningRootOnSubtreeMiss, and the audit's error otherwise,
// which aborts the walk so the deletion pass never runs on untrusted state.
func (s *Scanner) auditSubtreeMiss(ctx context.Context, abs, owningRoot string, multiRoot bool) error {
	// Logged by its library-relative path, the form the privacy page
	// promises: "subtree removed" is an Info line in normal operation (the
	// watcher, an upload, a delete).
	rel := relPath(owningRoot, abs, multiRoot)
	if auditErr := auditOwningRootOnSubtreeMiss(ctx, s.store, s.dataDir, owningRoot, multiRoot); auditErr != nil {
		// Returned either way, so the walk aborts. An audit the shutdown
		// stopped is not reported.
		if failure := ctxerr.WithoutCancellation(ctx, auditErr); failure != nil {
			scanLogger.Error("subtree absent but owning root audit failed",
				"path", rel, "root", owningRoot, "err", failure)
		}
		return auditErr
	}
	scanLogger.Info("subtree removed", "path", rel)
	return nil
}

// walkRoot drives `filepath.WalkDir` for one root, recording folder
// mtimes inline (single-writer; no contention with the workers'
// track-upsert pipeline) and handing off audio files to the worker
// pool via `paths`. The deletion-pass `seen` (tracks) and
// `seenFolders` maps are written here so workers don't need a mutex
// around them — visibility-during-walk is a walker-domain concern,
// independent of whether the worker actually re-extracts (early-skip
// case) or persists. `errorSubtrees` is also written here when the
// WalkDir err callback fires — the deletion pass uses it to spare
// tracks AND folders under transiently-unreachable subtrees from
// being wiped from the manifest — and for a link whose target the
// walk could not stat. `tallies` counts those links, and the entries
// that are not files, for the lines the caller logs about them
// (walkedFileInfo).
//
// Returns the count of library-content entries beneath the root
// (isLibraryEntry: the directories it descends into and the files it
// indexes, the root itself excluded) and any walk error. The count
// drives the caller's "clean-empty mount" detection — no content
// beneath a root that the DB carries history for is a strong FUSE-drop
// signal, since `os.Stat(root)` and `WalkDir(root)` both succeed
// silently in that scenario. What the walk does not take as content
// (a dot-file, a directory ShouldSkipDir names, a file it does not
// index) is not counted: a .DS_Store Finder wrote into an unmounted
// mount point made the root "non-empty" until 2026-09-28, and the
// deletion pass reaped every row under it.
//
// FUSE drop mode (a) — unreadable / nonexistent root: explicit
// upfront stat of the root (fsutil.WalkableRoot) so the operator gets
// a clear .error log keyed on the root rather than a generic mid-walk
// warning. Sentinel the whole root into errorSubtrees and return
// (0, nil) so the outer Scan loop continues to the next root rather
// than fatal-aborting. In a multi-root deployment (local SSD + remote
// FUSE archive), a cloud outage on the archive must NOT block cleanup
// of legitimately-deleted files on the SSD.
//
// A root that is itself a link to a directory (`/music ->
// /mnt/nas/music`), or on Windows a junction, is walked THROUGH:
// WalkDir starts from the path fsutil.WalkableRoot answers, and every
// path below keeps the configured spelling, so relPath stores what it
// always stored and a multi-root prefix is the configured root's
// basename, never the target's. Walked as the link, the root was one
// entry that is not a directory: nothing was indexed under it, and an
// install whose root became a link after it was indexed was told every
// scan that its mount looked empty. A link that dangles (the mount it
// points into went away) is the unreachable case above, never an
// empty library.
func (s *Scanner) walkRoot(ctx context.Context, root string, pass nestedPass, multiRoot bool, seen, seenFolders, errorSubtrees map[string]struct{}, playlists map[string]playlistSighting, tallies *walkTallies, paths chan<- pathInfo) (int, error) {
	walkFrom, err := fsutil.WalkableRoot(root)
	if err != nil {
		scanLogger.Error("root unreachable", rootLineAttrs(root, rootLinkTarget(root), "err", err,
			"hint", "the library root can't be reached — is the volume/mount present? On Docker check the -v / compose volumes mapping. See docs/docker.md")...)
		errorSubtrees[relPath(root, root, multiRoot)] = struct{}{}
		return 0, nil
	}
	var observed int
	walkErr := fsutil.WalkConfigured(walkFrom, func(abs string, d fs.DirEntry, err error) error {
		if err != nil {
			// Permission error on one dir shouldn't kill the whole scan.
			scanLogger.Warn("walk", "path", abs, "err", err)
			// Record the affected subtree so the deletion pass
			// won't wipe its tracks. If `d` is non-nil and a
			// directory, key on `abs` itself; otherwise key on
			// the parent (the closest known directory at the
			// error point). The walker will not descend into
			// the failed dir, so any tracks in `beforeSet`
			// under this prefix won't reach `seen` this pass.
			key := abs
			if d != nil && !d.IsDir() {
				key = filepath.Dir(abs)
			}
			rel := relPath(root, key, multiRoot)
			errorSubtrees[rel] = struct{}{}
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() {
			if s.dataDir.Names(root, abs) { // a root that is it included
				return filepath.SkipDir
			}
			// Check skip *before* upserting — otherwise .Trash,
			// .Spotlight-V100, $RECYCLE.BIN, etc. land in the folders
			// table and the iOS client sees them in the manifest.
			//
			// `abs != walkFrom` exempts the WALK ROOT itself: the skip
			// heuristic applies to DISCOVERED DESCENDANTS, never to a
			// path the operator explicitly configured. Without it, a
			// root whose own basename starts with a dot
			// (`/mnt/storage/.music`) makes WalkDir's very first
			// callback return SkipDir, which terminates the walk and
			// returns nil — 0 files indexed, no error, and on a fresh
			// install not even the `observed == 0` sentinel fires.
			//
			// String identity is the right test, not a relative-path
			// compare: WalkDir invokes the callback for the root with
			// the string it was handed VERBATIM (no Clean, no Abs —
			// see path/filepath.WalkDir), and only descendants go
			// through Join. So this holds for a relative root, a
			// trailing slash, or a linked root alike, provided it
			// compares against walkFrom, the string WalkDir was handed
			// (a linked root's carries the separator WalkableRoot
			// appended; comparing against root would count the root
			// as an entry and could prune it). A `rel != "."` form
			// would be WRONG: relPath returns `<rootBase>/.` for the
			// root in multi-root mode, so the guard would never fire
			// there.
			if abs != walkFrom {
				// A root configured inside this one that reads as a volume
				// not mounted is passed over, and the rows this root holds
				// under it are spared (recorded before the walk): its bare
				// mount point is no evidence that the files under it are
				// gone (protectNestedRoots, B651's fifth and sixth rounds).
				if pass.has(abs) {
					errorSubtrees[relPath(root, abs, multiRoot)] = struct{}{}
					return filepath.SkipDir
				}
				if !isLibraryEntry(abs, d.Name(), true) {
					return filepath.SkipDir
				}
				observed++
			}
			// Record folder mtimes for the manifest / future skip logic.
			info, err := d.Info()
			if err != nil {
				// Same containment as the file-stat branch below: a
				// transient I/O hiccup on a directory's stat must NOT
				// leave the folder row eligible for deletion-pass
				// reaping. Record the subtree as errored so the spare
				// kicks in for the row AND every track / folder under it.
				scanLogger.Warn("dir stat", "path", abs, "err", err)
				errorSubtrees[relPath(root, abs, multiRoot)] = struct{}{}
				return nil
			}
			rel := relPath(root, abs, multiRoot)
			if err := s.store.UpsertFolder(ctx, &Folder{Path: rel, ModTime: info.ModTime().UTC()}); err != nil {
				// Surface the failure but treat the row as errored-
				// subtree so the deletion pass spares it AND its
				// descendants — without this guard, an UpsertFolder
				// failure on a pre-existing row would leave seenFolders
				// unmarked and the deletion pass would reap a still-
				// valid row (CodeRabbit Major review on PR #160's
				// second round).
				if failure := ctxerr.WithoutCancellation(ctx, err); failure != nil {
					scanLogger.Error("upsert folder", "path", rel, "err", failure)
				}
				errorSubtrees[rel] = struct{}{}
				return nil
			}
			seenFolders[rel] = struct{}{}
			return nil
		}
		// A link to a directory is not walked (#1070: loops) and is not
		// library content, whatever its name (dirLinkEntry). It is
		// recorded, so the clean-empty guard can name it when the root
		// holds nothing else and the deletion pass can say when rows
		// under it start going. An audio-named one is also an entry
		// that is not a file, as it always was.
		through := throughStat{abs: abs}
		if info, linked := dirLinkEntry(d.Type(), d.Name(), through.stat); linked {
			rel := relPath(root, abs, multiRoot)
			tallies.dirLinks.note(rel)
			if isLibraryEntry(abs, d.Name(), false) {
				tallies.noteNotAFile(rel, info.Mode())
			}
			return nil
		}
		// A playlist file is recorded for the playlist-file pass and goes
		// no further: never a track, and not library content to the
		// clean-empty guard, which counts what it counted before.
		if notePlaylistFile(abs, relPath(root, abs, multiRoot), d, through.stat, playlists) {
			return nil
		}
		// Skip dot-files and anything else the walk does not index;
		// what is left is library content, which is all the
		// clean-empty guard counts.
		if !isLibraryEntry(abs, d.Name(), false) {
			return nil
		}
		observed++

		rel := relPath(root, abs, multiRoot)
		info, verdict, err := walkedFileInfo(d.Type(), d.Info, through.stat)
		switch verdict {
		case walkedFileStatFailed:
			scanLogger.Warn("stat", "path", abs, "err", err)
			// Stat failure on a known audio extension — record the
			// parent so the file isn't wiped from the manifest.
			// Same containment rationale as the err-callback branch
			// above: a transient I/O hiccup shouldn't trigger a
			// delete.
			errorSubtrees[relPath(root, filepath.Dir(abs), multiRoot)] = struct{}{}
			return nil
		case walkedFileTargetUnreadable:
			// A link whose content the walk could not see: its row,
			// if it has one, is spared as it was (the key is the
			// entry itself, so its siblings are not, and a linked
			// SACD container's virtual rows sit under it), and
			// nothing is minted for it. Minting one from its path
			// alone under the link's own stat is what the scanner
			// did until 2026-09-28, and the skip gate then kept
			// those tags once the target came back.
			errorSubtrees[rel] = struct{}{}
			tallies.noteUnreadable(rel, err)
			return nil
		case walkedFileNotAFile:
			// Not a track, and the walk knows what is there: nothing
			// is minted, and a row at rel is reaped like a deleted
			// file's. Handing it to a worker is what held a scan
			// forever on a named pipe until 2026-09-28.
			tallies.noteNotAFile(rel, info.Mode())
			return nil
		}

		seen[rel] = struct{}{}

		select {
		case paths <- pathInfo{abs: abs, rel: rel, info: info}:
		case <-ctx.Done():
			return ctx.Err()
		}
		return nil
	})
	return observed, walkErr
}

// allowEmptySentinelFilename is the marker file an operator places
// at a library root to confirm "yes, this root is legitimately empty
// now — proceed with the deletion pass." Without the sentinel, the
// scanner's FUSE drop-mode (b) guard treats an empty root with DB
// history as a suspected mount failure and spares the rows.
const allowEmptySentinelFilename = ".bridge-allow-empty"

// hasAllowEmptySentinel reports whether the operator has placed the
// `.bridge-allow-empty` marker file at the given library root.
// Returning true bypasses the clean-empty-mount guard for this root,
// so a deliberate "I really did wipe this library" operation can
// complete without manual sentinel cleanup.
//
// MUST be a regular file — an accidental directory or symlink of
// that name would otherwise authorise deletion silently
// (CodeRabbit Major review on PR #289). Any os.Stat error or
// non-regular shape returns false; only an explicit, successfully-
// stat'd regular-file sentinel authorises the deletion pass to
// proceed.
func hasAllowEmptySentinel(root string) bool {
	info, err := os.Stat(filepath.Join(root, allowEmptySentinelFilename))
	if err != nil {
		return false
	}
	return info.Mode().IsRegular()
}

// auditOwningRootOnSubtreeMiss validates that a subtree walker's
// `fs.ErrNotExist` reflects a legitimate operator-deleted directory
// rather than a FUSE mount that has dropped underneath the bridge.
// Returns nil when the subtree absence is trustworthy and the
// caller's deletion pass should proceed; returns a non-nil error
// when the state is untrusted and the deletion pass MUST be aborted.
//
// Decision matrix:
//   - root missing/unreadable: untrusted — return wrapped os.Stat err.
//   - os.ReadDir on root fails: untrusted — return wrapped err. Any
//     ReadDir failure (permission drop, transient FUSE disruption)
//     means we can't audit the root state, so the safe default is
//     to refuse the deletion.
//   - root holds library content (holdsLibraryContent: a directory
//     the walk would descend into, or a file it would index), or the
//     `.bridge-allow-empty` sentinel: trustworthy — fs.ErrNotExist on
//     the subtree is a legitimate operator delete, return nil. The
//     sentinel is asked for by name since 2026-09-28: until then any
//     entry made the root "non-empty", the sentinel included (Gemini on
//     PR #289 called an explicit check redundant on that ground), and
//     so did a .DS_Store or a Synology @eaDir, so an emptied mount point
//     holding one passed this audit and the bounded pass reaped the
//     subtree's rows.
//   - root holds no content AND CountTracksUnderRoot > 0:
//     untrusted — DB carries history but the root has nothing, this
//     looks like a mount drop. Return a suspected-mount-drop error
//     to abort the deletion pass. A root whose only entries of note are
//     links to directories (dirLinkEntry) is refused the same way, with
//     the guard's account of it instead (emptyRootMustBeSpared): the
//     scanner follows none of them, and the sentinel deletes the rows
//     under them while the links still lead to them.
//   - root holds no content AND CountTracksUnderRoot == 0:
//     trustworthy — fresh install or post-wipe state with no rows
//     to protect.
//
// The three cases of a root holding no content are the reading the scan's
// guard and the watcher's look share (lookAtContentlessRoot, B742).
func auditOwningRootOnSubtreeMiss(ctx context.Context, store *Store, dataDir fsutil.DataDir, owningRoot string, multiRoot bool) error {
	if _, err := os.Stat(owningRoot); err != nil {
		return fmt.Errorf("audit owning root: stat: %w", err)
	}
	entries, err := os.ReadDir(owningRoot)
	if err != nil {
		return fmt.Errorf("audit owning root: read dir: %w", err)
	}
	if holdsLibraryContent(owningRoot, entries, dataDir) || hasAllowEmptySentinel(owningRoot) {
		return nil
	}
	links := dirLinksIn(owningRoot, entries, multiRoot)
	look := lookAtContentlessRoot(ctx, store, owningRoot, multiRoot, len(links))
	switch look.reason {
	case "":
		return nil
	case rootAbsentUncounted:
		return fmt.Errorf("audit owning root: count tracks: %w", look.err)
	case rootOnlyDirLinks:
		return fmt.Errorf("audit owning root %q: no library content on disk but %d tracks in DB, %v of them under the links to directories it holds (%d, e.g. %s), "+
			"which the scanner does not follow; placing .bridge-allow-empty would delete them, with a tombstone to every paired device, though the links still lead to their files; "+
			"to index what a link leads to, add that directory as a library root of its own",
			owningRoot, look.rows, countRowsUnderDirLinks(ctx, store, links), len(links), links[0])
	}
	return fmt.Errorf("audit owning root %q: no library content on disk but %d tracks in DB (suspected mount drop; place .bridge-allow-empty to confirm intent)", owningRoot, look.rows)
}

// dirLinksIn returns the links to directories among a root's entries
// (dirLinkEntry), each by its library-relative path.
func dirLinksIn(root string, entries []fs.DirEntry, multiRoot bool) []string {
	var links []string
	for _, e := range entries {
		abs := filepath.Join(root, e.Name())
		through := throughStat{abs: abs}
		if _, linked := dirLinkEntry(e.Type(), e.Name(), through.stat); linked {
			links = append(links, relPath(root, abs, multiRoot))
		}
	}
	return links
}

// isUnderErroredSubtree reports whether `path` is at or under any of
// the directory paths the walker recorded in `errorSubtrees`. Used
// by the deletion pass to spare tracks whose parent dir hit a
// transient I/O error this pass — without this guard a single
// network blip during a NAS scan wipes the affected subtree from
// the manifest. Both `path` and the keys are in the
// library-relative forward-slash form `relPath` produces.
//
// **Root-level error sentinels** (qodo + gemini bot review on
// PR #74, plus coderabbit follow-up CRITICAL): the walker keys an
// errored root via `relPath(root, root, multiRoot)`, which produces:
//   - single-root mode: "."
//   - multi-root mode:  "<rootBase>/." (because relPath in multi-
//     root mode prepends the root's basename + "/" then appends the
//     `filepath.Rel(root, root)` result, which is ".")
//
// Without normalising both forms, a whole-library outage in either
// mode would spare zero tracks. We treat "." / "" as "every track"
// (single-root) AND any path ending in "/." as "everything under
// that root prefix" (multi-root). The latter handles the multi-
// root case exactly without false-positive matching.
func isUnderErroredSubtree(path string, errorSubtrees map[string]struct{}) bool {
	if len(errorSubtrees) == 0 {
		return false
	}
	for sub := range errorSubtrees {
		if sub == "." || sub == "" {
			// Whole-root outage in single-root mode — every track
			// under this root counts as under the errored subtree
			// by definition.
			return true
		}
		if strings.HasSuffix(sub, "/.") {
			// Multi-root whole-root sentinel of the form
			// "<rootBase>/." — every path under "<rootBase>/" is
			// unreachable this pass.
			rootPrefix := strings.TrimSuffix(sub, ".")
			if strings.HasPrefix(path, rootPrefix) {
				return true
			}
			continue
		}
		if path == sub {
			return true
		}
		// Append a trailing slash so a sibling like "foo-other" can't
		// match "foo" — only paths actually under `sub/` qualify.
		prefix := sub
		if !strings.HasSuffix(prefix, "/") {
			prefix += "/"
		}
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

// caseOnlyRenames returns the subset of before paths that are absent
// from seen exactly but present after renameFold: a case-only rename
// (Album to album) on a case-insensitive filesystem, or two spellings of
// one name. The result is a candidate set. The deletion pass reaps a
// candidate only when this pass backs the seen spelling: the writer
// committed it, or the skip gate or an unread file that already had a
// row kept it. A new spelling the worker could not read is not backed,
// so the old row is counted missing. A backed spelling is reaped at
// once, so the old row does not shadow it.
//
// The fold is renameFold (sqlfunc.go): NFC, then the Unicode
// lowercase pathFold uses. A case difference and a composition
// difference (NFC "Café" beside NFD "Café", U+0130 beside
// I+U+0307) are one folder. A plain "i" beside U+0130 is not.
// A stored path that fold-matches a seen entry refers to a file the
// walker enumerated this pass. The workers and the writer, not this
// map, decide whether that file's row is backed. An exact spelling in seen is
// skipped here; two names the walk saw both of are left alone. The
// errored-subtree check stays in the deletion loop, ahead of this map.
// GetTrack stays exact-key (pinned by store_lookup_case_test.go); the
// fold applies ONLY to this deletion-pass filter.
func caseOnlyRenames(before, seen map[string]struct{}) map[string]struct{} {
	seenFolded := make(map[string]struct{}, len(seen))
	for p := range seen {
		seenFolded[renameFold(p)] = struct{}{}
	}
	renames := make(map[string]struct{})
	for p := range before {
		if _, ok := seen[p]; ok {
			continue
		}
		if _, ok := seenFolded[renameFold(p)]; ok {
			renames[p] = struct{}{}
		}
	}
	return renames
}

// backedPaths records library paths whose rows this scan can stand behind.
// Workers add a path the skip gate accepted and a path keepUnread kept
// because it already had a row. The writer adds a path a successful upsert
// or stamp persisted. The deletion pass reads the set after both have
// returned. A new spelling the worker could not read is absent, so its
// old spelling is counted missing.
type backedPaths struct {
	mu sync.Mutex
	m  map[string]struct{}
}

func newBackedPaths() *backedPaths {
	return &backedPaths{m: map[string]struct{}{}}
}

func (b *backedPaths) add(path string) {
	b.mu.Lock()
	b.m[path] = struct{}{}
	b.mu.Unlock()
}

func (b *backedPaths) addTracks(rows []*Track) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, t := range rows {
		if t == nil {
			continue
		}
		b.m[t.Path] = struct{}{}
	}
}

// backedSeenFolds is renameFold of each path the walk saw and this pass
// backs. A path the writer committed that the walk did not see (a SACD
// virtual row) is not a case-rename of a walked file. It is built only
// when the pass found a case-only rename: with none, reapCaseRename never
// reads it, and folding every backed path would cost a typical scan
// a Unicode normalization per file for nothing.
func backedSeenFolds(renames, seen map[string]struct{}, backed *backedPaths) map[string]struct{} {
	if len(renames) == 0 {
		return nil
	}
	folds := make(map[string]struct{})
	backed.mu.Lock()
	defer backed.mu.Unlock()
	for p := range backed.m {
		if _, ok := seen[p]; !ok {
			continue
		}
		folds[renameFold(p)] = struct{}{}
	}
	return folds
}

// reapCaseRename reports whether p is the old spelling of a path the walk
// saw and this pass backs. A fold match nothing backed is counted missing,
// so a file the scan could not read keeps its old row for the missing-count
// grace.
func reapCaseRename(p string, renames, backedFolds map[string]struct{}) bool {
	if _, ok := renames[p]; !ok {
		return false
	}
	_, wrote := backedFolds[renameFold(p)]
	return wrote
}

// relPath converts an absolute on-disk path to the library-relative,
// forward-slash form used in storage. In multi-root mode the first segment
// is the root's basename so the resolver can route back.
func relPath(root, abs string, multiRoot bool) string {
	rel, err := filepath.Rel(root, abs)
	if err != nil {
		return filepath.ToSlash(abs)
	}
	rel = filepath.ToSlash(rel)
	if multiRoot {
		return filepath.Base(root) + "/" + rel
	}
	return rel
}

// fillFromPath populates Title / Album / Artist fields from the library-
// relative path as a last-resort heuristic for files with no embedded
// tags. The iOS scanner does the same thing on its local walk path.
//
// In multi-root mode `relPath` prefixes every track's library-relative
// form with the root's basename (e.g. `Music/Pink Floyd/Dark Side/
// Money.flac` for root `/Music`). The album/artist heuristics here
// derive Album/Artist from the trailing directory segments, so the
// prefix has to be stripped FIRST — otherwise an untagged file directly
// under a root named "Alphaville" was deriving Artist="Alphaville"
// from the root basename instead of falling through to "no artist
// guessable". (Bug ROOT.) Single-root scans don't carry the prefix
// and pass through unchanged.
//
// Title is computed BEFORE the strip because the filename always lives
// at the leaf regardless of prefix mode — stripping wouldn't change
// `parts[len-1]`.
func fillFromPath(t *Track, rel string, multiRoot bool) {
	parts := strings.Split(rel, "/")
	// (strings.Split never returns a zero-length slice — even rel=="" yields
	// [""] — so parts[len-1] below is always in bounds; the real emptiness
	// guards are the len(parts) >= 2 / >= 3 checks further down.)
	// Title = filename without extension.
	base := parts[len(parts)-1]
	if ext := filepath.Ext(base); ext != "" {
		base = strings.TrimSuffix(base, ext)
	}
	if t.Title == "" {
		t.Title = base
	}
	// Strip the multi-root prefix before the album/artist heuristics so
	// they evaluate the legitimate `Artist/Album/Track.ext` shape.
	if multiRoot && len(parts) > 1 {
		parts = parts[1:]
	}
	// Album = immediate parent dir.
	if len(parts) >= 2 && t.Album == "" {
		t.Album = parts[len(parts)-2]
	}
	// Artist = grandparent dir.
	if len(parts) >= 3 && t.Artist == "" {
		t.Artist = parts[len(parts)-3]
	}
}

// routedPathSet returns the set of track paths owned by a UPnP
// upstream, for the missing-tracks passes to skip.
//
// Routed rows live in `tracks` but never appear in a disk walk, so
// without this every scan counts the whole upstream catalog (15k rows
// for a Chord 2Go) as "missing" and drives its missing_count up
// forever. Their lifecycle belongs EXCLUSIVELY to the ingest's
// last_seen_at reconcile (PR #370).
//
// A fetch failure degrades to an empty set — the store-side
// `NOT IN (SELECT source_path FROM upnp_track_routing)` guard on the
// threshold DELETE is the backstop that keeps routed rows undeletable
// regardless. Both the full `Scan` and `ScanSubtree` missing passes
// call this; keep them in step.
func (s *Scanner) routedPathSet(ctx context.Context) map[string]struct{} {
	routedSet := make(map[string]struct{})
	routed, err := s.store.UPnPRoutedSourcePaths(ctx)
	if err != nil {
		// A cancelled ctx here is an ordinary shutdown, not a fault —
		// logging it produces a burst of alarming warnings every time
		// the operator stops the bridge mid-scan. The caller's own
		// ctx checks abort the pass regardless.
		if ctx.Err() == nil {
			scanLogger.Warn("routed-paths fetch for missing pass failed", "err", err)
		}
		return routedSet
	}
	for _, p := range routed {
		routedSet[p] = struct{}{}
	}
	return routedSet
}

// ShouldSkipDir reports whether a walk of a library root leaves out a
// directory of this name: never descended, never a folder row, never
// watched, never counted by the doctor's inotify budget, and never taken as
// content by the clean-empty guard (isLibraryEntry). Every directory its
// leading dot hides (fsutil.HiddenDir: .Trashes, .Spotlight-V100, .fseventsd,
// a Samba .recycle, a ZFS .zfs, the bridge's own upload staging and trash, but
// neither "...And Justice for All" nor ".38 Special", which a walk passed
// over below its start until 2026-12-22, backlog B1369), and the directories
// an operating system or NAS firmware puts in a volume or share: Windows'
// recycle bin (`$RECYCLE.BIN`, `$Recycle.Bin` on a system drive) and System Volume
// Information, ext4's lost+found, Synology's @eaDir (thumbnails and metadata
// beside every media folder, holding one directory per file, named like the
// file), #recycle and #snapshot, QNAP's @Recycle and @Recently-Snapshot, and
// NetApp's snapshots as an SMB client sees them (~snapshot). A recycle bin or
// a snapshot holds copies of library files, which the walk indexed as tracks
// of their own until 2026-09-28. The names are exact, case included: a
// folder named for an artist or an album ("Lost+Found", "Recycler") must
// never match one.
//
// Exported for internal/doctor, whose inotify count must skip exactly what
// the watcher skips.
func ShouldSkipDir(name string) bool {
	switch name {
	case "$RECYCLE.BIN", "$Recycle.Bin", "System Volume Information",
		"lost+found",
		"@eaDir", "#recycle", "#snapshot",
		"@Recycle", "@Recently-Snapshot",
		"~snapshot":
		return true
	}
	return fsutil.HiddenDir(name)
}

// isLibraryEntry reports whether a walk of a library root takes an entry as
// library content, by the walk's own rules: a directory it descends into
// (ShouldSkipDir says no), or a file it indexes (not a dot-file, and an
// audio file it can enqueue). Both walks skip by it, and it is all the
// clean-empty guard counts, in the walks and in the owning-root audit
// (holdsLibraryContent), so to the guard a root holding only what it
// refuses (a .DS_Store Finder wrote into an unmounted mount point, a
// Synology @eaDir, a desktop.ini, a cover image) is empty. The guard
// counted every entry until 2026-09-28, so one stray .DS_Store let the
// deletion pass reap every row under an emptied mount point.
//
// It is the NAME rule, and it is never asked about a link to a directory:
// the walks and holdsLibraryContent take one out first (dirLinkEntry), since
// by its name alone a link named like a track counted as content, and a root
// holding nothing else lost its rows with no line (2026-09-29, backlog B74).
func isLibraryEntry(abs, name string, isDir bool) bool {
	if isDir {
		return !ShouldSkipDir(name)
	}
	return !strings.HasPrefix(name, ".") && enqueueableAudioFile(abs, name)
}

// holdsLibraryContent reports whether a directory's listing holds an entry
// isLibraryEntry takes as library content, never counting a link to a
// directory (dirLinkEntry) or the data directory, as the walks do not.
func holdsLibraryContent(dir string, entries []fs.DirEntry, dataDir fsutil.DataDir) bool {
	holds, _ := listingContent(dir, entries, dataDir)
	return holds
}

// listingContent is holdsLibraryContent's answer, and how many links to
// directories (dirLinkEntry) the entries before the first that is content
// hold: every one in the listing, when none is content.
func listingContent(dir string, entries []fs.DirEntry, dataDir fsutil.DataDir) (holds bool, dirLinks int) {
	for _, e := range entries {
		abs := filepath.Join(dir, e.Name())
		through := throughStat{abs: abs}
		if _, linked := dirLinkEntry(e.Type(), e.Name(), through.stat); linked {
			dirLinks++
			continue
		}
		if isLibraryEntry(abs, e.Name(), e.IsDir()) && !dataDir.Names(dir, abs) {
			return true, dirLinks
		}
	}
	return false, dirLinks
}

// variantIDInfixRe matches a bridge variant ID EXACTLY:
// `<kind>-v<schemaVersion>-<targetRate>-<targetBits>` (kind ∈ upscaled / optimized /
// optimized-dsd / pcm — every VariantKindPrefix*), e.g. `optimized-v2-44100-16`,
// `upscaled-v2-176400-24`, `optimized-dsd-v2-44100-16`, `pcm-v2-176400-24`. Anchored to
// the whole segment so a coincidental `.optimized-…` substring in a real filename doesn't
// match. Version-agnostic (`v[0-9]+`) — a future schema bump must still be excluded.
// Mirrors the `VariantKindPrefix*` LIKE-discriminator rationale (kept in `manifest` to
// avoid the `transcode` import cycle). A DSD rendition's source is a `.dsf` / `.dff`, so a
// sidecar reads `01.dsf.pcm-v2-176400-24.flac` — without the two DSD families here every
// rendition would index as a phantom track under the variants dir.
var variantIDInfixRe = regexp.MustCompile(`^` + VariantIDPattern + `$`)

// VariantIDPattern is the regexp source for ONE well-formed bridge variant id
// — `<kind>-v<schema>-<rate>-<bits>` over every VariantKindPrefix* — with no
// anchors, so each consumer adds its own. The scanner anchors it to a whole
// dot-segment (variantIDInfixRe above: a real track must never be mistaken
// for a sidecar); internal/integrity's relocation guard matches it LOOSELY
// inside a basename (a real sidecar in either the source-mirrored or the
// legacy hash-flat layout must never be mistaken for junk). One list of
// kinds, so a fifth family added here reaches both without a second edit.
const VariantIDPattern = `(?:` + VariantKindPrefixUpscaled + `|` + VariantKindPrefixOptimized + `|` +
	VariantKindPrefixOptimizedDSD + `|` + VariantKindPrefixPCM + `)-v[0-9]+-[0-9]+-[0-9]+`

// isVariantSidecarName reports whether a file basename is one of the bridge's own
// optimize/upscale transcode artifacts and therefore must NOT be indexed as a library
// track. Sidecars are `<srcBase>.<variantID>.flac` (the transcoder always emits FLAC) —
// e.g. `01 Love Letters.flac.upscaled-v2-176400-24.flac`. They live in the on-demand
// variant pool (`upscale.variantsDir`), served via the variant path + aggregated onto
// their PARENT track's manifest entry — never standalone library content. But if a
// `variantsDir` resolves inside a `libraryRoot`, or variants get synced into a scanned
// mount (the field case: a `variants/` folder inside a read-only B2 library bucket —
// ~26% of a 24k-track library indexed as phantom downscaled "tracks", doubling every
// affected album), the extension-only walk gate would otherwise enqueue them; skipping
// them drops the phantom rows on the next scan via the bounded deletion pass.
//
// The match is ANCHORED (not a loose `.optimized-` substring): the trailing dot-segment
// before `.flac` must be a well-formed variant ID AND the part before it must itself be a
// supported audio file (the source), so a legitimately-named single-extension track like
// `Song.optimized-Mix.flac` or `01.upscaled-mix.flac` is never mistaken for a sidecar.
func isVariantSidecarName(name string) bool {
	const variantExt = ".flac"
	if !strings.HasSuffix(name, variantExt) {
		return false
	}
	base := name[:len(name)-len(variantExt)]
	dot := strings.LastIndex(base, ".")
	if dot < 0 {
		return false
	}
	return variantIDInfixRe.MatchString(base[dot+1:]) &&
		Ext[strings.ToLower(filepath.Ext(base[:dot]))]
}

// enqueueableAudioFile reports whether a walked file should be enqueued for extraction:
// a supported audio extension AND not one of our own variant sidecars. Shared by both
// WalkDir callbacks (full Scan + incremental subtree walk) so the file-inclusion gate
// lives in ONE place.
func enqueueableAudioFile(abs, name string) bool {
	return Ext[strings.ToLower(filepath.Ext(abs))] && !isVariantSidecarName(name)
}

// walkedFileVerdict is what a walk does with an audio-named entry that is not
// a directory (walkedFileInfo).
type walkedFileVerdict int

const (
	// walkedFileIndex: hand the entry to the workers under the stat returned.
	walkedFileIndex walkedFileVerdict = iota
	// walkedFileStatFailed: the entry's own stat failed. The walk spares the
	// entry's directory, as it always has for a file it could not stat.
	walkedFileStatFailed
	// walkedFileTargetUnreadable: the entry points at content the walk could
	// not stat (a dangling link, a link into a mount that went away, a link
	// loop). The walk spares the entry's own row and mints none for it.
	walkedFileTargetUnreadable
	// walkedFileNotAFile: the entry is, or names, something that does not
	// open as a file (fsutil.NotAFile): a directory, a named pipe, a socket
	// or a device. It is not a track, whatever its name says, and the walk
	// follows no directory link. Nothing is minted for it, and a row at its
	// path is reaped like a deleted file's, after the same missing-count
	// grace: the walk stat'ed the entry and knows what is there, which is
	// not "we could not see this path" (walkedFileTargetUnreadable).
	walkedFileNotAFile
)

// walkedFileInfo decides the stat under which a walk indexes an audio-named
// entry that is not a directory, from the entry's type bits and two stats of
// it: own, the entry's own (DirEntry.Info, an lstat), and through, a stat that
// follows a link (os.Stat).
//
// A regular file is indexed under its own stat, as it always was. Anything
// else is stat'ed through, so that the row describes the file whose bytes are
// served: /v1/read, /v1/download and /v1/stat reach it through the resolver's
// os.Stat, and /v1/list reports a link by its target (PROTOCOL.md). The walk's
// own stat of a symlink is the LINK's, the length of the path it stores and
// the link's mtime, and until 2026-09-28 a symlinked file was indexed under
// it: the phone stored the length of the link's path as the file's size, the
// skip gate never saw a change to the target, and a check that compares a
// stat taken from the row with a stat of the file disagreed with it (the
// /v1/lyrics drift check answered 410 for its embedded lyrics). That stat is
// also the identity of a symlinked SACD container, its rows' and the
// in-motion guard's (expandSACDContainer).
//
// The test is "not a regular file", never "is a symlink", for the listing's
// reason (resolveEntryInfo in internal/api): since Go 1.23 a Windows junction
// reports ModeIrregular and no ModeDir, with no symlink bit. The other kinds
// stat to themselves through os.Stat (a FIFO, a device, and on Windows a
// reparse point that names nothing, such as a cloud placeholder), so widening
// the test costs them one syscall.
//
// Whatever the stat, it must describe something that opens as a file, or the
// entry is not indexed (fsutil.NotAFile): a directory, a named pipe, a socket
// or a device, or a link to one. A worker opens what it is handed, and opening a
// named pipe waits for a writer, with nothing to cancel the wait, so until
// 2026-09-28 a FIFO named like a track held a scan worker forever, and the
// scan with it: Scan holds the scanner's mutex for its whole run, so every
// later scan waited on it, and IsScanning stayed true. A link to a device or
// a socket was indexed from its path alone. The refusal reads the stat, not
// the listing's type bits, and a regular file whose own stat says it is no
// longer one (replaced since the directory was listed) is judged through,
// as what it is now.
//
// Taken as a function of (type, own, through) so the Windows shape can be
// driven on any platform.
func walkedFileInfo(typ fs.FileMode, own, through func() (fs.FileInfo, error)) (fs.FileInfo, walkedFileVerdict, error) {
	if typ.IsRegular() {
		info, err := own()
		if err != nil {
			return nil, walkedFileStatFailed, err
		}
		if info.Mode().IsRegular() {
			return info, walkedFileIndex, nil
		}
	}
	info, err := through()
	if err != nil {
		return nil, walkedFileTargetUnreadable, err
	}
	if fsutil.NotAFile(info.Mode()) != "" {
		return info, walkedFileNotAFile, nil
	}
	return info, walkedFileIndex, nil
}

// walkTally counts the audio-named entries a walk passed over for one reason,
// for the one line a scan logs about them. One line, not one per entry: a
// link is unreadable because its target is, and a mount that went away takes
// every link into it at once, on every scan until it comes back.
type walkTally struct {
	count   int
	example string // library-relative
	detail  string // what the example was
}

// note records the entry at rel, and what it was.
func (w *walkTally) note(rel, detail string) {
	w.count++
	if w.example == "" {
		w.example, w.detail = rel, detail
	}
}

// report logs the tally as msg, once, when there is one, with the example's
// detail under key.
func (w *walkTally) report(msg, key string) {
	if w.count == 0 {
		return
	}
	scanLogger.Warn(msg, "count", w.count, "example", w.example, key, w.detail)
}

// walkTallies are the audio-named entries a scan's walk passed over
// (walkedFileInfo), each reason reported in one line once the walk is done,
// and the links to directories it passed over, which the clean-empty guard
// and the deletion pass name (dirLinkTally).
type walkTallies struct {
	// unreadable: links whose target could not be stat'ed. Their rows are
	// kept (walkedFileTargetUnreadable).
	unreadable walkTally
	// notFiles: entries that are not files. Nothing is indexed for them
	// (walkedFileNotAFile).
	notFiles walkTally
	// dirLinks: links to directories, whatever their names. Nothing under
	// them is walked.
	dirLinks dirLinkTally
}

// throughStat stats one walked entry through a link, once: the walk asks
// whether an entry is a link to a directory (dirLinkEntry) before
// walkedFileInfo asks what an audio-named one is, and a link is then stat'ed
// once, not twice. A regular file never reaches it.
type throughStat struct {
	abs  string
	done bool
	info fs.FileInfo
	err  error
}

// stat is os.Stat of the entry, the first answer kept.
func (t *throughStat) stat() (fs.FileInfo, error) {
	if !t.done {
		t.info, t.err = os.Stat(t.abs)
		t.done = true
	}
	return t.info, t.err
}

// dirLinkEntry reports whether an entry the walk does not take for a
// directory (its listing type is not ModeDir) is a link to one, and returns
// the stat through it when it is. A symbolic link, and on Windows a junction
// or a volume mounted in a folder, which since Go 1.23 are ModeIrregular
// without ModeDir: WalkDir descends none of them, and the scanner follows no
// link to a directory below a library root (loops, #1070), so nothing under
// one is indexed and a row under one is not seen by any walk. A name the walk
// would skip as a directory (ShouldSkipDir: .Trashes, a recycle bin) is not
// one: nothing could be indexed under it if it were a directory, so it is
// nothing to report. A link whose target cannot be stat'ed is not one either:
// what it names is not known, as for walkedFileTargetUnreadable.
//
// It is never library content (isLibraryEntry), whatever its name: counted,
// a root holding nothing else passed the clean-empty guard, and its rows went
// at the threshold where the guard exists to keep them and say why.
func dirLinkEntry(typ fs.FileMode, name string, through func() (fs.FileInfo, error)) (fs.FileInfo, bool) {
	if typ.IsRegular() || typ.IsDir() || ShouldSkipDir(name) {
		return nil, false
	}
	info, err := through()
	if err != nil || !info.IsDir() {
		return nil, false
	}
	return info, true
}

// dirLinkTally is the links to directories a walk passed over, each by its
// library-relative path (relPath), in the order the walk met them. The
// clean-empty guard names them when a root held nothing else, and the
// deletion pass says when rows under them start going (dirLinkMisses).
type dirLinkTally struct {
	rels []string
	set  map[string]struct{}
}

// note records the link at rel.
func (d *dirLinkTally) note(rel string) {
	if d.set == nil {
		d.set = make(map[string]struct{})
	}
	if _, dup := d.set[rel]; dup {
		return
	}
	d.set[rel] = struct{}{}
	d.rels = append(d.rels, rel)
}

// holding returns the link whose tree holds the library-relative path p, and
// whether there is one. p itself is never its own holder: a row AT a link's
// path is a file that became a link, reaped like a deleted file's (#1070).
func (d *dirLinkTally) holding(p string) (string, bool) {
	if len(d.set) == 0 {
		return "", false
	}
	for dir := path.Dir(p); dir != "." && dir != "/" && dir != ""; dir = path.Dir(dir) {
		if _, ok := d.set[dir]; ok {
			return dir, true
		}
	}
	return "", false
}

// msgRootOnlyDirLinks is the clean-empty guard's line for a root whose walk
// found no library content and at least one link to a directory. It is not a
// suspected mount failure: a link the walk stat'ed through to a directory
// says the volume holding the root's entries is there. The rows are kept as
// the guard keeps an emptied root's, and the hint is dirLinkSentinelHint. The
// console's refusal of a write into such a root says what it holds in the
// same words (holdsOnlyDirLinks, RootAwayError).
const msgRootOnlyDirLinks = "library root " + holdsOnlyDirLinks + "; its rows are kept"

// holdsOnlyDirLinks is what a root read as rootOnlyDirLinks holds.
const holdsOnlyDirLinks = "holds no content but links to directories, which the scanner does not follow"

// dirLinkSentinelHint is what the guard's line, and the owning-root audit's
// refusal, tell an operator whose root holds only links to directories. The
// hint they gave before, to place .bridge-allow-empty, deleted every row under
// the links, a tombstone to every paired device, while the links still led to
// the files (measured 2026-09-29, backlog B74).
const dirLinkSentinelHint = "the scanner follows no link to a directory below a library root, so nothing under these links is read or rescanned. " +
	"Placing .bridge-allow-empty lets the scans delete every row kept here, with a tombstone to every paired device, " +
	"the rows_under_links under the links included, though the links still lead to their files. " +
	"To index what a link leads to, add that directory as a library root of its own"

// msgDirLinkRows is the line a deletion pass logs when rows under a link to a
// directory start going: once per row's streak (TracksNotYetCountedMissing),
// never once per scan.
const msgDirLinkRows = "rows under links to directories are counted missing: the scanner does not follow links below a library root"

// dirLinkRowsHint is msgDirLinkRows's hint.
const dirLinkRowsHint = "these rows are deleted, with a tombstone to every paired device, by the scan that has missed them threshold times in a row, " +
	"though the links still lead to their files. To keep them, add the directory each link leads to as a library root of its own " +
	"(one already under a library root is indexed there)"

// dirLinkMisses are the rows a deletion pass is about to count missing for the
// first time (a streak's start) that are under a link to a directory its walk
// passed over, and the links holding them, in the order met.
type dirLinkMisses struct {
	links []string
	rows  int
}

// firstMissesUnderDirLinks returns the rows among missing (the paths a
// deletion pass is about to count) that sit under one of the walk's links to
// directories and that no pass has counted missing yet. It must run BEFORE the
// pass increments: after it, every such row reads as counted. A failed read
// takes every row under a link as a first miss: the line is then said twice
// in a rare failure rather than, if the pass's increment lands, never for
// that streak.
func (s *Scanner) firstMissesUnderDirLinks(ctx context.Context, missing []string, links *dirLinkTally) dirLinkMisses {
	var under []string
	for _, p := range missing {
		if _, ok := links.holding(p); ok {
			under = append(under, p)
		}
	}
	if len(under) == 0 {
		return dirLinkMisses{}
	}
	first, err := s.store.TracksNotYetCountedMissing(ctx, under)
	if err != nil {
		first = under
	}
	var out dirLinkMisses
	seen := make(map[string]struct{})
	for _, p := range first {
		link, _ := links.holding(p)
		if _, dup := seen[link]; !dup {
			seen[link] = struct{}{}
			out.links = append(out.links, link)
		}
		out.rows++
	}
	return out
}

// report logs msgDirLinkRows for the misses, when there are any. Called once
// the pass's increment has landed: a pass that failed or was stopped counted
// nothing, so its rows are still at the start of their streak for the next.
func (m dirLinkMisses) report(threshold int) {
	if m.rows == 0 {
		return
	}
	scanLogger.Warn(msgDirLinkRows, "dir_links", len(m.links), "example", m.links[0],
		"rows", m.rows, "threshold", threshold, "hint", dirLinkRowsHint)
}

// noteUnreadable records the link at rel, whose target the walk could not
// stat.
func (w *walkTallies) noteUnreadable(rel string, err error) {
	w.unreadable.note(rel, walkErrReason(err))
}

// walkErrReason describes err for a scan's line or an extractor's: an
// *fs.PathError by its operation and cause, without the absolute path it
// names (a log line names a library file library-relative, #1055, and the
// line's example or path already says which). It is fsutil.ErrorWithoutPath,
// the one reading of it, which never panics whatever err holds: it runs in
// the walk's callback, which no recover covers (the workers' per-file
// recover does not), so a panic there ends the scan and the process with it.
func walkErrReason(err error) string { return fsutil.ErrorWithoutPath(err) }

// noteNotAFile records the entry at rel, whose stat reports m.
func (w *walkTallies) noteNotAFile(rel string, m fs.FileMode) {
	w.notFiles.note(rel, fsutil.NotAFile(m))
}

// report logs each tally, once, when there is one.
func (w *walkTallies) report() {
	w.unreadable.report("links whose target could not be read; their rows are kept", "err")
	w.notFiles.report("audio-named entries that are not files; nothing is indexed for them", "kind")
}

// msgUnreadAudio is the line a scan logs, once, for the audio files its
// workers could not read whole (keepUnread).
const msgUnreadAudio = "audio files the scan could not read; their rows are kept as they were, and a new one gets no row until a scan reads it"

// unreadTally is walkTally for the scan's workers, which note concurrently:
// the audio files they could not read whole, for one line a scan. One line,
// not one per file: a mount that drops mid-scan fails every open after it,
// and a file this user may not read fails on every scan until it can.
type unreadTally struct {
	mu    sync.Mutex
	files walkTally
}

// reset empties the tally, at the start of a scan.
func (u *unreadTally) reset() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.files = walkTally{}
}

// note records the file at rel, and the failure that kept it from being
// read, by its operation and cause (walkErrReason), without the absolute
// path it names.
func (u *unreadTally) note(rel string, fault error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.files.note(rel, walkErrReason(fault))
}

// report logs msgUnreadAudio, once, when the scan noted a file.
func (u *unreadTally) report() {
	u.reportAs(msgUnreadAudio)
}

// reportAs logs msg, once, when the scan noted a file.
func (u *unreadTally) reportAs(msg string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.files.report(msg, "err")
}

// msgUnreadFolderArt is the line a scan logs, once, for the tracks whose
// folder's cover it could not read or store (localArtUnsettled): an EIO or
// ESTALE from a NAS, a permission the service user lacks, a folder it could
// not list, an artwork cache it could not write. Their rows keep the art
// they had, record folderArtUnsettledKey, and the skip gate tries the cover
// again on every scan until it is stored, at one failed attempt per folder a
// scan; the count is of tracks, the example one of them.
const msgUnreadFolderArt = "tracks whose folder cover the scan could not read or store; they keep the art they had, and a later scan tries the cover again"

// resetScanCaches replaces the scan's per-directory caches, the folder-art
// lookups and the directory listings, at the start and the end of a scan
// (which holds mu, so no worker is running): each scan reads a folder
// afresh, and nothing a scan read outlives it.
func (s *Scanner) resetScanCaches() {
	s.folderArt = sync.Map{}
	s.dirListings = sync.Map{}
}

// RunPeriodic runs an initial scan, then rescans every interval until ctx
// is done.
//
// `interval` is a PROVIDER, re-read before each wait rather than captured
// once. It used to be a time.Duration feeding one time.NewTicker built
// before the loop, which is precisely why changing scanIntervalSec needed
// a restart: the ticker never re-evaluated it. A nil provider, or one
// returning <= 0, falls back to one hour — the historical behaviour for a
// non-positive interval.
//
// `rearm`, when non-nil, wakes the wait so the provider is re-read
// immediately. Without it a cadence change would not be observed until
// the OLD interval elapsed, which on the 6 h default means an operator
// who shortens the cadence waits out the long one first — technically
// "applied", indistinguishable from ignored. The channel carries no data;
// receiving on it re-arms and never scans, because a settings save is not
// a request to scan.
func (s *Scanner) RunPeriodic(ctx context.Context, interval func() time.Duration, rearm <-chan struct{}) {
	resolve := func() time.Duration {
		if interval == nil {
			return time.Hour
		}
		if d := interval(); d > 0 {
			return d
		}
		return time.Hour
	}
	var initial sync.WaitGroup
	initial.Add(1)
	go func() {
		defer initial.Done()
		if _, err := s.Scan(ctx); err != nil && !scanStopped(err, ctx) {
			scanLogger.Error("initial scan", "err", err)
		}
	}()
	defer initial.Wait()
	// Periodic rescans. A fresh timer per iteration rather than one
	// ticker: a ticker cannot change period, and that is the whole point.
	for {
		t := time.NewTimer(resolve())
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
			if _, err := s.Scan(ctx); err != nil && !scanStopped(err, ctx) {
				scanLogger.Error("periodic scan", "err", err)
			}
		case <-rearm:
			// Cadence changed; re-read it on the next iteration.
			t.Stop()
		}
	}
}

// BuildManifest returns a Manifest built from the current Store contents.
// since, if non-zero, filters tracks by `indexed_at` (the delta-sync
// watermark `ListTracks` applies as `WHERE indexed_at > since`) — NOT by
// file mtime, which an earlier version of this comment claimed:
// enrichment, reconciliation, and variant writes all strict-advance
// indexed_at precisely so incremental iOS syncs surface them.
//
// Every row, tombstone and count is view's (format_view.go): the formats a
// client's request declared.
// Nothing in production calls it: the wire's manifest is the Provider's
// (WriteManifest, BuildManifestPage), which alone asks enrich.enabled before
// it builds the enrichmentProgress block. This one always carries it.
func BuildManifest(ctx context.Context, store *Store, roots []string, since time.Time, view formatgate.Set) (*Manifest, error) {
	var sp *time.Time
	if !since.IsZero() {
		sp = &since
	}
	tracks, err := store.ListServedTracks(ctx, sp, view)
	if err != nil {
		return nil, err
	}
	// Full-manifest leg only — parity with writeManifestGated's delta
	// omission (P2-41): a delta response never carries the folders
	// array, so the builder and the streamer can't disagree.
	var folders []Folder
	if since.IsZero() {
		folders, err = store.ListFolders(ctx)
		if err != nil {
			return nil, err
		}
	}
	basenames := make([]string, len(roots))
	for i, r := range roots {
		basenames[i] = filepath.Base(r)
	}
	m := &Manifest{
		Version:      1,
		GeneratedAt:  time.Now().UTC(),
		LibraryRoots: basenames,
		Folders:      folders,
		Tracks:       tracks,
	}
	// Delta-only tombstone fields (deletion_journal.go) — parity with
	// writeManifestGated's since-leg; full manifests never carry either.
	if !since.IsZero() {
		deleted, incomplete := deltaDeletionFields(ctx, store, since, view)
		m.Deleted = deleted
		m.DeltaIncomplete = incomplete
	}
	// Library-wide enrichment counters land on every non-paginated
	// response. `EnrichmentCounts` query failure is non-fatal — the
	// manifest stays useful even if the counter rollup hits a
	// transient error; older clients ignore the field anyway. We DO
	// log on failure (Qodo #3) so an operational issue doesn't slip by
	// silently — the same functions return hard errors on
	// `ListTracks` / `ListFolders`, so a quiet failure here is an
	// observability gap specific to this code path.
	//
	// `tracksTotal` is sourced from a single `CountTracks()` (Qodo #2)
	// to guarantee the protocol invariant that the manifest's top-
	// level `total` and `EnrichmentProgress.TracksTotal` cannot
	// diverge in the same response under concurrent writes. For the
	// non-paginated `BuildManifest` path the manifest doesn't carry a
	// top-level `total`, so we still need this count — but we now do
	// it once, here, instead of letting both the manifest builder and
	// EnrichmentCounts each issue their own `COUNT(*)`.
	m.EnrichmentProgress = enrichmentProgressBlock(ctx, store, view, true, nil, "EnrichmentCounts")
	return m, nil
}

// enrichmentProgressBlock is the manifest's enrichmentProgress block, as all
// three builders build it (BuildManifest, the stream, the paginated first
// page). on is enrich.enabled, which the Provider's two builders, the wire's,
// ask (BuildManifest, which no production path calls, passes true): off,
// there is no block, since a client reads one whose tracksEnriched is short
// of tracksTotal as enrichment under way, and an operator's off is not that
// (backlog B617). total is the served
// count the block reports, the paginated first page's own `total`; nil, it
// is counted here, for the non-paginated legs, which carry no `total`. A
// count that cannot be read leaves no block and is logged, under what for
// EnrichmentCounts.
func enrichmentProgressBlock(ctx context.Context, store *Store, view formatgate.Set, on bool, total *int, what string) *EnrichmentProgress {
	if !on {
		return nil
	}
	if total == nil {
		n, err := store.CountServedTracks(ctx, view)
		if err != nil {
			logger.Error("CountServedTracks for enrichment-progress", "err", err)
			return nil
		}
		total = &n
	}
	enriched, lastEnrichedAt, err := store.EnrichmentCounts(ctx, view)
	if err != nil {
		logger.Error(what, "err", err)
		return nil
	}
	return &EnrichmentProgress{
		TracksTotal:    *total,
		TracksEnriched: enriched,
		LastEnrichedAt: lastEnrichedAt,
	}
}

// WriteManifest streams the legacy non-paginated manifest as JSON
// directly to w, bounding peak memory regardless of library size.
//
// The original BuildManifest materialised the full []Track in RAM via
// ListTracks + per-row json.Unmarshal — a 50k-track library at ~3-5 KB
// per row pushes well over 200 MB during a single legacy /v1/manifest
// request, which OOM-kills Pi-class hosts (review item). This streams
// each track straight from rows.Next() into the writer so peak alloc
// stays bounded by the envelope (folders + counts) plus one Track at
// a time.
//
// **Wire shape parity with BuildManifest** is enforced by emitting the
// same JSON keys in the same order, with the same omitempty rules:
// version → generatedAt → libraryRoots → folders (omit when empty) →
// tracks (always emitted as `[]` for empty libraries) →
// enrichmentProgress (omit on counter failure).
//
// **Mid-stream errors are unrecoverable** — the headers and prefix are
// already on the wire, so we can't switch to a 5xx. The error is
// returned for the caller to log; the truncated JSON will fail to parse
// on iOS, surfacing as a sync error which iOS handles by retrying.
//
// since, if non-zero, filters tracks by indexed_at (matches the
// BuildManifest semantics), and view is the formats the client declared
// (format_view.go).
func WriteManifest(ctx context.Context, w io.Writer, store *Store, roots []string, since time.Time, view formatgate.Set) error {
	return writeManifestGated(ctx, w, store, roots, since, view, false, true)
}

// writeManifestGated is the gated worker behind the public
// WriteManifest. `withVariants=false` (the test-friendly default)
// strips Track.Variants before emitting each row; `true` (set by
// the runtime Provider when `cfg.Upscale.Enabled`) lets variants
// flow through unchanged. Existing tests continue to call the
// public WriteManifest unchanged. `withProgress` is enrich.enabled:
// off, no enrichmentProgress block (enrichmentProgressBlock), on the
// full leg and the delta leg alike.
//
// `ctx` is checked inside the per-row callback so a client disconnect
// mid-stream terminates the scan within at most one row instead of
// running to EOF. The check returns ctx.Err() which propagates up
// through `streamErr` and surfaces in the caller's log line.
//
// Every row, tombstone and count is view's (format_view.go). The folders
// block is not: a folder is a directory the walk saw, whether or not it
// holds tracks, so one holding only files of a format a view does not
// declare is listed to it as a folder holding no audio always was.
func writeManifestGated(ctx context.Context, w io.Writer, store *Store, roots []string, since time.Time, view formatgate.Set, withVariants, withProgress bool) (err error) {
	// Folders ship ONLY on the full-manifest leg. A delta sync
	// (`since` set) used to walk + marshal the ENTIRE folders table on
	// every foreground sync — a per-sync DB query + payload cost on
	// large libraries for an array the delta consumer never reads
	// (iOS decodes, merges, never reads it; the documented
	// directory-mtime use is a full-scan concern). Additive-safe: the
	// key is `omitempty` and clients treat an absent array as "no
	// folder update". P2-41, 2026-08-14 feature review.
	var folders []Folder
	if since.IsZero() {
		folders, err = store.ListFolders(ctx)
		if err != nil {
			return fmt.Errorf("list folders: %w", err)
		}
	}

	// EnrichmentProgress block: same best-effort behaviour as
	// BuildManifest — counter failures log but don't fail the request.
	// `tracksTotal` and the iOS-side enrichment hint cohabit a single
	// CountTracks() call so the protocol invariant `manifest.total ==
	// EnrichmentProgress.TracksTotal` holds (Qodo #2 carry-over).
	// SERVED-population rule: every number that leaves /v1 describes the
	// served set (dupe_suppressed = 0), so the totals agree with the rows
	// a client can actually fetch from the stream below. Operator-facing
	// admin surfaces keep full-store counts instead.
	ep := enrichmentProgressBlock(ctx, store, view, withProgress, nil, "EnrichmentCounts")

	basenames := make([]string, len(roots))
	for i, r := range roots {
		basenames[i] = filepath.Base(r)
	}

	// bufio.Writer keeps the per-track Write calls from each becoming
	// a syscall — large libraries would otherwise pay one write(2) per
	// row, dominating the streaming win.
	bw := bufio.NewWriter(w)
	// Flush via defer so an early return on stream error still ships
	// the bytes already buffered (CodeRabbit on PR #70). Without this,
	// a mid-stream failure could leave the client with no body at all
	// — the deferred status writer in the handler still emits 200 once
	// the first byte lands, so an unflushed prefix produces a
	// 200-with-empty-body. The first error wins (named return shadows
	// the flush error if streaming already failed).
	defer func() {
		if flushErr := bw.Flush(); err == nil && flushErr != nil {
			err = flushErr
		}
	}()

	writeField := func(prefix string, v any) error {
		if _, err := bw.WriteString(prefix); err != nil {
			return err
		}
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		_, err = bw.Write(b)
		return err
	}

	if _, err := bw.WriteString(`{"version":1`); err != nil {
		return err
	}
	if err := writeField(`,"generatedAt":`, time.Now().UTC()); err != nil {
		return err
	}
	if err := writeField(`,"libraryRoots":`, basenames); err != nil {
		return err
	}
	// Match Manifest's `omitempty` on Folders — empty slice → no key.
	if len(folders) > 0 {
		if err := writeField(`,"folders":`, folders); err != nil {
			return err
		}
	}
	if _, err := bw.WriteString(`,"tracks":[`); err != nil {
		return err
	}

	var sp *time.Time
	if !since.IsZero() {
		sp = &since
	}
	// Per-track encoder reuses bw's buffer directly — no intermediate
	// []byte allocation per track. For a 50k-track library the prior
	// `json.Marshal(t) + bw.Write(b)` pattern allocated 50k separate
	// byte slices and made the streaming path GC-bound rather than
	// I/O-bound. `Encoder.Encode` appends `\n` after each value;
	// JSON spec treats `\n` as ignorable whitespace inside an array,
	// so the wire shape `{...}\n,{...}\n,{...}\n` stays valid for
	// any spec-compliant parser (iOS JSONDecoder included). Trailing
	// `]` lands after the last track's `\n` — also valid whitespace.
	enc := json.NewEncoder(bw)
	first := true
	streamErr := store.StreamServedTracks(ctx, sp, view, func(t *Track) error {
		// Cheap per-row cancel check. SQLite's row iteration is
		// synchronous so this is the natural pulse to honour the
		// client's deadline / disconnect. Returning the ctx error
		// terminates the scan; the caller's log line surfaces it
		// (CancellationError vs DeadlineExceeded is preserved).
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if !first {
			if err := bw.WriteByte(','); err != nil {
				return err
			}
		}
		first = false
		// Variant gate: the store always populates Variants from
		// `track_variants` (cheap, one column per page). When the
		// runtime feature flag is off, strip them here so the wire
		// shape matches a pre-v1.2 bridge — operator can disable
		// the feature without losing the cached sidecars on disk.
		if !withVariants {
			t.Variants = nil
		}
		return enc.Encode(t)
	})
	if streamErr != nil {
		return fmt.Errorf("stream tracks: %w", streamErr)
	}
	if _, err := bw.WriteString(`]`); err != nil {
		return err
	}
	// Delta-only tombstone fields (deletion_journal.go) — resolution is
	// SHARED with BuildManifest via deltaDeletionFields so the streaming
	// and buffered legs cannot drift (the parity test compares both).
	// Full + paginated legs never emit either field.
	if !since.IsZero() {
		deleted, incomplete := deltaDeletionFields(ctx, store, since, view)
		if len(deleted) > 0 {
			if err := writeField(`,"deleted":`, deleted); err != nil {
				return err
			}
		}
		if incomplete {
			if _, err := bw.WriteString(`,"deltaIncomplete":true`); err != nil {
				return err
			}
		}
	}
	if ep != nil {
		if err := writeField(`,"enrichmentProgress":`, ep); err != nil {
			return err
		}
	}
	if _, err := bw.WriteString(`}`); err != nil {
		return err
	}
	// Final flush handled by the deferred call above so error paths
	// also get one.
	return nil
}

// BuildManifestPage returns one page of a paginated full-manifest
// iteration. The caller walks the whole library by calling with
// `cursor=""` on the first page and feeding each response's
// `NextCursor` back in until it comes back nil.
//
// **First-page-only fields.** `Folders` and `Total` are populated
// only when `cursor == ""`. For a 50k-track library with 5k folders,
// repeating them on every page would add ~250k rows of redundant
// JSON across a pagination run. iOS snapshots them from the first
// page and ignores later pages' values (they're absent on the wire
// via omitempty).
//
// **limit+1 query trick.** We ask the store for `limit+1` rows.
// When we get back exactly `limit+1`, we know for certain there's
// another page and set `NextCursor` to the last in-page row. When
// we get back ≤ `limit`, we've hit the tail and `NextCursor` stays
// nil. Old behaviour ("request limit; if exactly limit, assume more")
// caused an extra round-trip that returned zero rows whenever the
// track count was an exact multiple of limit.
//
// **A cursor continues only the view that made it** (format_view.go):
// the zero view's is the last path a page held, as it always was, and a
// declared view's carries the view, so a cursor presented with another
// view answers ErrCursorOfAnotherView, never a page that skips rows the
// other view did not deliver.
func BuildManifestPage(ctx context.Context, store *Store, roots []string, cursor string, limit int, view formatgate.Set) (*Manifest, error) {
	return buildManifestPageGated(ctx, store, roots, cursor, limit, view, false, true)
}

// buildManifestPageGated is the gated worker behind the public
// BuildManifestPage. Strips Track.Variants when the feature flag
// is off, and leaves the first page's enrichmentProgress out while
// enrich.enabled is off (withProgress) — see writeManifestGated for
// the symmetrical contract.
func buildManifestPageGated(ctx context.Context, store *Store, roots []string, cursor string, limit int, view formatgate.Set, withVariants, withProgress bool) (*Manifest, error) {
	if limit <= 0 {
		limit = 1000
	}
	after, err := pagePath(view, cursor)
	if err != nil {
		return nil, err
	}
	// Over-fetch by one so the last row of the current query tells us
	// "is there another page" definitively. Served set only — the wire
	// never carries suppressed duplicates — in the client's view.
	tracks, err := store.ListServedTracksPage(ctx, after, limit+1, view)
	if err != nil {
		return nil, err
	}
	basenames := make([]string, len(roots))
	for i, r := range roots {
		basenames[i] = filepath.Base(r)
	}
	m := &Manifest{
		Version:      1,
		GeneratedAt:  time.Now().UTC(),
		LibraryRoots: basenames,
	}
	// Only the first page pays the folders + total + enrichment-counts
	// lookups. A `COUNT(*)` on a 50k-track sqlite table is cheap but not
	// free; ListFolders walks the folders table fully; EnrichmentCounts
	// runs a CASE/SUM aggregate over enriched_at. iOS snapshots all three
	// from the first page and ignores them on subsequent pages, so paying
	// the queries once per pagination run instead of once per page is the
	// meaningful win for large libs.
	//
	// `tracksTotal` reuses the local `total` from CountTracks above (Qodo
	// #2) — the protocol guarantees `manifest.total` and
	// `EnrichmentProgress.TracksTotal` match in paginated mode, and that
	// invariant only holds if both fields read from the same query. The
	// previous shape called `EnrichmentProgress()` separately and could
	// disagree under concurrent `UpsertTrack` / `DeleteTrack`.
	//
	// EnrichmentCounts failure is non-fatal — older clients ignore the
	// field, newer clients fall back to "no progress hint" — but we
	// log so the failure isn't invisible (Qodo #3).
	if cursor == "" {
		folders, ferr := store.ListFolders(ctx)
		if ferr != nil {
			return nil, ferr
		}
		// Served count, so `total` equals the rows this pagination run
		// will actually deliver (the served-population rule), in this view.
		total, terr := store.CountServedTracks(ctx, view)
		if terr != nil {
			return nil, terr
		}
		m.Folders = folders
		m.Total = &total
		m.EnrichmentProgress = enrichmentProgressBlock(ctx, store, view, withProgress, &total, "EnrichmentCounts (paginated)")
	}
	if len(tracks) > limit {
		// Trim the over-fetched row — it becomes the cursor for the
		// next page. The remaining `limit` rows are what we ship.
		next := pageCursor(view, tracks[limit-1].Path)
		m.NextCursor = &next
		m.Tracks = tracks[:limit]
	} else {
		// Short read — this is the last page. `NextCursor` stays nil.
		m.Tracks = tracks
	}
	// Variant gate (mirror of the streaming path in
	// writeManifestGated). Strip Variants when the feature flag is
	// off so a disabled bridge advertises the same shape as a pre-
	// v1.2 server, preserving operator intent without losing the
	// cached sidecars on disk.
	if !withVariants {
		for i := range m.Tracks {
			m.Tracks[i].Variants = nil
		}
	}
	return m, nil
}

// DefaultDBPath returns the SQLite path used when the user doesn't
// override. Lives under dataDir so the same config logic applies.
func DefaultDBPath(dataDir string) string { return filepath.Join(dataDir, "bridge.db") }
