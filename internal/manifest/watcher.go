package manifest

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/logging"
)

var watcherLogger = logging.Component("watcher")

// pendingScan is one armed debounce entry. Wrapping the timer in a
// pointer struct gives each AfterFunc callback a STABLE IDENTITY to
// compare against wt.pending[dir]. time.Timer.Reset/Stop cannot cancel a
// callback that has already been dispatched, so a timer that fired but
// whose callback hasn't yet re-acquired wt.mu must NOT delete a fresh
// entry a concurrent scheduleScan installed in the meantime. Without the
// identity check the stale callback evicts the live entry, and under a
// sustained event storm the map loses track of the current timer per dir
// → unbounded timer creation + overlapping ScanSubtree dispatches.
type pendingScan struct {
	timer *time.Timer
}

// Watcher is the optional fsnotify-based instant-update layer.
// Off by default in config (LibraryWatchConfig.Enabled). When on,
// it adds a recursive watch over every configured library root and
// triggers a debounced ScanSubtree against the affected directory
// when files are created / written / renamed under it.
//
// The periodic full scan (Scanner.RunPeriodic) remains the safety
// net regardless: missed events (kernel limit hit, watcher crash,
// rapid rename storm) get reconciled on the next tick. The watcher
// is a "good UX in the common case" layer, not a correctness path.
// That holds only while the watcher leaves the rest of the bridge the
// files it needs: on kqueue (macOS) every watched folder AND every file
// in it is an open file, so the watcher there keeps to a budget and
// releases what fsnotify would otherwise keep open (watcher_fds.go).
//
// Concurrency: Run() owns one goroutine for the fsnotify event
// loop and spawns one fire-and-forget goroutine per debounced
// dispatch. On Linux a Rename's release has a goroutine too, which
// the loop waits for (releaseRenamed). The debounce map is
// mutex-protected; scan invocations serialise via Scanner's own s.mu.
type Watcher struct {
	scanner  *Scanner
	debounce time.Duration
	w        *fsnotify.Watcher

	mu      sync.Mutex
	pending map[string]*pendingScan
	// closing is set (under mu) at shutdown so a debounce timer that fires
	// during teardown skips its scan instead of racing the store close.
	// scanWG tracks the in-flight AfterFunc scan dispatches (each is its own
	// goroutine) so Run() can wait for them before returning — otherwise an
	// in-flight ScanSubtree mid UpsertTrackBatch could run while the caller's
	// deferred Store.Close() executes (B8, the SQLite-corruption class).
	closing bool
	scanWG  sync.WaitGroup

	// afterDispatchHookForTests fires at the tail of a debounced dispatch
	// — after ScanSubtree has returned (so its writes have landed) but
	// BEFORE the deferred scanWG.Done(), which is the only window in which
	// a dispatch is provably still counted as in-flight. That window is
	// what makes the shutdown drain testable at all: without it a test can
	// only sleep and hope, and a sleep that is slightly too LONG lets the
	// scan finish, drops scanWG to zero, and passes without exercising the
	// wait at all.
	//
	// Per-INSTANCE, not a package-level var — the same call the transcode
	// Pool's jobTimeout seam makes, and for the same reason, learned here
	// the hard way: as a package var this raced under -race, because a
	// dispatch goroutine left over from an EARLIER watcher test reads it
	// with no happens-before edge to the next test's assignment. Set before
	// Run starts (goroutine creation orders the write); nil in production,
	// one nil check per debounced directory change.
	afterDispatchHookForTests func()

	// afterInitialWalkHookForTests fires once Run's initial walk has
	// registered every watch it is going to, before the event loop starts:
	// a file created before then is one no watch sees, and nothing but the
	// periodic scan picks it up. A test that drops a file waits on it
	// (startWatcher), where it slept a guess at how long the walk takes,
	// and a starved host walked past the guess (backlog B104). Per-instance
	// and set before Run starts, for afterDispatchHookForTests' reason; nil
	// in production.
	afterInitialWalkHookForTests func()

	// aliases are the configured roots that are links, each watched at the
	// directory it resolves to (watchWalkStart), paired with the root as
	// configured so an event is named back under it (configuredName).
	// Written by Run's initial walk and read by handleEvent, both on Run's
	// goroutine, so no lock.
	aliases []rootAlias

	// fds is the account of the open files the watches hold where fsnotify
	// holds one per watched folder and per entry in it (kqueue,
	// watcher_fds.go), read and written on Run's goroutine alone; nil
	// elsewhere.
	fds *watchFDs
	// deferredAddWait and reconcileEvery are the package constants of those
	// names, per instance so a test can shorten them before Run starts.
	deferredAddWait time.Duration
	reconcileEvery  time.Duration

	// dropEventForTests, when it answers true, has Run act as though
	// fsnotify had never sent the event: a test stands in that way for an
	// event fsnotify swallows (a folder renamed while its listing changed
	// drops the folder's watch and sends nothing). afterReconcileForTests
	// fires after each reconcile pass. beforeReleaseForTests fires from
	// releaseTree after the account has forgotten the paths and before
	// their descriptors are closed. afterReleaseForTests fires after those
	// Removes return, with the path the event named. afterEventForTests
	// fires at the end of handleEvent. leakOneWatchForTests leaves the last
	// path of a release unclosed after the account has forgotten it, so a
	// later reconcile does not close it either. Each is per instance and
	// set before Run starts, for afterDispatchHookForTests' reason; nil and
	// false in production. The hooks run on Run's goroutine and must not
	// call back into the watcher.
	dropEventForTests      func(fsnotify.Event) bool
	afterReconcileForTests func()
	beforeReleaseForTests  func([]string)
	afterReleaseForTests   func(string)
	afterEventForTests     func(fsnotify.Event)
	leakOneWatchForTests   bool

	// immediateFlushForTests writes the signal in the same turn as the event
	// that recorded the folder, before the loop blocks. The folder is
	// watched when that write's event is read. The double-open test sets
	// it. Production waits deferredAddWait. Set before Run; false there.
	immediateFlushForTests bool

	// loopGate is idle while Run's loop waits for an event and busy while
	// it handles one. Idle says this handling has returned. A rename still
	// queued in the kernel is a later event. It does nothing unless a test
	// arms it before Run.
	loopGate loopGate

	// flushFile is a regular file outside the library. On kqueue the quiet
	// timer writes it instead of watching a new folder from the timer: the
	// write's event is what watches the folder, and that event is read only
	// after fsnotify has finished the watch it was opening. Nil when this
	// watcher does not account for open files, or when the file could not
	// be made (the timer then watches the folder directly).
	flushFile *os.File
	// flushPath is the name openFlushSignal published, empty until the
	// watch is registered and again after the file is closed. The loop
	// writes it and a test reads it.
	flushPath atomic.Value

	// held are the configured roots the watcher holds while they read as a
	// volume that is not mounted, each with what the look that held it found,
	// and rootWatches the watched roots by the path each one's own watch is
	// registered as (watcher_hold.go). recheckDelay is how long after the
	// last hold or retry the next retry of the held roots is due, and rearm
	// says the retry's timer is to be armed for it. Run's goroutine alone.
	held         map[string]rootLook
	rootWatches  map[string]string
	recheckDelay time.Duration
	rearm        bool
	// rootIDs is, for a root in rootWatches, the identity its folder had just
	// before its own watch was added (noteRootWatch), which checkRootWatches
	// compares with the folder at the root's path now (backlog B777). Run's
	// goroutine alone.
	rootIDs map[string]os.FileInfo
	// unwatched are the roots that are there whose own watch fsnotify would
	// not add (the watch limit spent, a permission), tried again on a backoff
	// of their own (retryUnwatched): addRetryDelay after the last try, and
	// addRearm says the try's timer is to be armed for it, as recheckDelay and
	// rearm are the held roots' (B777's round 2). Run's goroutine alone.
	unwatched     map[string]bool
	addRetryDelay time.Duration
	addRearm      bool
	// holdAsks are the roots a debounced dispatch found absent, for Run's
	// goroutine to hold, under mu; holdWake wakes Run's loop to take them.
	holdAsks map[string]rootLook
	holdWake chan struct{}
	// recheckFirst, recheckMax and rootCheckEvery are the package constants
	// heldRecheckFirst, heldRecheckMax and rootWatchCheckEvery, per instance
	// so a test can shorten them before Run starts (watcher_hold.go).
	recheckFirst, recheckMax, rootCheckEvery time.Duration
	// afterHoldForTests fires on Run's goroutine once a configured root is
	// held, and afterResumeForTests once a held root is watched again
	// (watcher_hold.go). Per instance and set before Run starts, for
	// afterDispatchHookForTests' reason; nil in production.
	afterHoldForTests, afterResumeForTests func(root string)
	// identityForTests stands in for the read of a root folder's identity
	// (rootIdentity); addForTests runs at the actual Add boundary (addWatch),
	// just before fsnotify's Add, and an answer that is not nil is that Add's
	// error, the Add not made; afterRootCheckForTests fires at the end of each
	// check of the roots' own watches (checkRootWatches), one that finds no
	// watched root included (backlog B777). Per instance and set before Run
	// starts, for afterDispatchHookForTests' reason; nil in production. They
	// run on Run's goroutine and must not call back into the watcher.
	identityForTests       func(root string) (os.FileInfo, error)
	addForTests            func(path string) error
	afterRootCheckForTests func()
}

// rootAlias pairs the directory a linked configured root resolves to with
// the root as configured.
type rootAlias struct {
	resolved   string
	configured string
}

// NewWatcher constructs a Watcher against the scanner's currently
// configured roots. `debounce` is the per-directory event coalesce
// window — picks the configured value or the default if zero.
//
// Returns an error if fsnotify can't be initialised at all (e.g.
// older kernel without inotify support; in practice every supported
// platform satisfies this). Per-root Add failures during Run() are
// non-fatal and surface as Warn logs.
func NewWatcher(scanner *Scanner, debounce time.Duration) (*Watcher, error) {
	if debounce <= 0 {
		debounce = 10 * time.Second
	}
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	wt := &Watcher{
		scanner:         scanner,
		debounce:        debounce,
		w:               w,
		pending:         make(map[string]*pendingScan),
		deferredAddWait: deferredAddWait,
		reconcileEvery:  reconcileEvery,
		held:            make(map[string]rootLook),
		rootWatches:     make(map[string]string),
		rootIDs:         make(map[string]os.FileInfo),
		unwatched:       make(map[string]bool),
		holdWake:        make(chan struct{}, 1),
		recheckFirst:    heldRecheckFirst,
		recheckMax:      heldRecheckMax,
		rootCheckEvery:  rootWatchCheckEvery,
	}
	if kqueueBackend {
		wt.fds = newWatchFDs(WatchFileLimits())
	}
	return wt, nil
}

// Run starts the watch loop. Walks every configured root, adds a
// watch on every directory under each root (one Add per directory on
// every platform: the watcher asks fsnotify for no recursive watch),
// then loops on events until ctx is cancelled. On macOS fsnotify
// watches through kqueue, not FSEvents, and kqueue makes every
// watched directory and every entry in one an open file of this
// process, so there the watcher first counts what the library would
// hold open and stays off, with one warning, when that is more than
// its budget (watchRootsWithinBudget, watcher_fds.go).
//
// Linux watch-limit handling: any fsnotify Add() that fails with
// ENOSPC ("too many watches") logs a single Error with the
// directory count walked so far and a hint to raise
// `fs.inotify.max_user_watches`, then continues with a partial
// watch set. The doctor check pre-flags this case so operators
// see it before runtime; this fallback exists for the case where
// the limit is hit AFTER the operator passed doctor (e.g. another
// app on the host claimed a chunk of inotify watches between
// `bridge doctor` and `bridge serve`).
//
// On Create events for directories, the watcher recursively adds
// watches for the new subtree so newly-mkdir'd folders inside an
// already-watched root get picked up automatically.
//
// A root that reads as a volume that is not mounted (not there, or the bare
// mount point holding nothing while the index holds its tracks) is held
// rather than watched, and watched once it reads as it did (B651,
// watcher_hold.go). Each root's own watch is confirmed once the walks are
// done, against the identity its folder had before them (confirmRootWatches,
// B777).
func (wt *Watcher) Run(ctx context.Context) error {
	// Stop armed debounce timers on EVERY exit path — ctx cancel AND the
	// fsnotify Events/Errors channels closing (an internal fatal error) —
	// not just the ctx-cancel branch. Without this, the `!ok` returns
	// below would leave armed timers running that fire ScanSubtree after
	// Run has already returned. cancelAllPending is idempotent, so the
	// defer is safe on every path.
	defer func() {
		wt.cancelAllPending()     // stop un-fired timers
		wt.waitForInflightScans() // wait for already-fired ScanSubtree dispatches (B8)
	}()
	defer wt.w.Close()

	roots := wt.holdAbsentRoots(ctx, slices.DeleteFunc(wt.scanner.Roots(),
		func(r string) bool { return wt.scanner.dataDir.Names(r, r) })) // nothing to watch there
	ids := wt.rootIdentities(roots)
	fails, on := wt.watchRoots(roots)
	if !on {
		// Logged: the watcher stays off, holding nothing, and the
		// periodic scan picks up changes. No scan is pending yet.
		return nil
	}
	wt.confirmRootWatches(ctx, roots, ids, fails)
	if hook := wt.afterInitialWalkHookForTests; hook != nil {
		hook()
	}
	return wt.loop(ctx)
}

// watchRoots adds every configured root's tree and reports whether the
// watcher is on. Where fsnotify holds an open file per watched entry the
// library must fit the watcher's budget first (watchRootsWithinBudget); a
// root that cannot be walked is logged, and is among fails, and the others are
// watched, on every platform.
func (wt *Watcher) watchRoots(roots []string) (fails map[string]bool, on bool) {
	if wt.fds != nil {
		return wt.watchRootsWithinBudget(roots)
	}
	fails = make(map[string]bool)
	for _, root := range roots {
		if err := wt.addTree(root, true); err != nil {
			watcherLogger.Warn(msgInitialWatchFailed, "root", root, "err", err)
			fails[root] = true
		}
	}
	return fails, true
}

// msgInitialWatchFailed is the line a root whose watch the start could not add
// is said with.
const msgInitialWatchFailed = "initial watch add failed (partial coverage; periodic scan still runs)"

// loop handles fsnotify's events and errors until ctx is done or fsnotify
// closes them. Where fsnotify holds an open file per watched entry it also
// reconciles the account on its schedule and, once deferredAddWait has
// passed with no library event, writes a file outside the library. That
// write is read only after fsnotify has finished the watch it was opening,
// and the event is what asks for the folders that were waiting. Once the
// watches are released, the loop waits for ctx alone, so a scan an event
// already asked for still runs and still finishes before the caller closes
// the store. Elsewhere quiet and reconcile stay nil, and the loop is what
// it was: inotify and ReadDirectoryChangesW never open the signal file,
// because fds is nil there, and a new folder is watched from its Create. On
// every platform it also holds the roots a dispatch found absent, retries the
// held roots, and checks the watched roots' own watches (watcher_hold.go).
func (wt *Watcher) loop(ctx context.Context) error {
	events, errs := wt.w.Events, wt.w.Errors
	// quiet is wait's channel while new folders wait for their watch, nil
	// otherwise: one timer serves every wait, Reset each time (since Go 1.23
	// a Reset timer delivers nothing from before it, and Go 1.27 removed the
	// asynctimerchan setting that could turn that off, so a wait the loop
	// abandoned cannot end the next one early).
	var quiet, reconcile <-chan time.Time
	var wait *time.Timer
	if wt.fds != nil {
		t := time.NewTicker(wt.reconcileEvery)
		defer t.Stop()
		reconcile = t.C
		wait = time.NewTimer(wt.deferredAddWait)
		wait.Stop()
		defer wait.Stop()
		wt.openFlushSignal()
		defer wt.closeFlushSignal()
	}
	// The held roots' retry, armed only while a hold or a retry asks for it
	// (rearmRecheck), the wake for the roots a dispatch found absent, and the
	// check of the watched roots' own watches, on every platform: inotify
	// drops a volume's watches as it is unmounted, and kqueue a renamed
	// folder's, with no event either way (watcher_hold.go).
	recheck := time.NewTimer(wt.recheckFirst)
	recheck.Stop()
	defer recheck.Stop()
	rootCheck := time.NewTicker(wt.rootCheckEvery)
	defer rootCheck.Stop()
	// The try of the roots whose own watch fsnotify would not add, armed only
	// while one is waiting for it (rearmAddRetry).
	addRetry := time.NewTimer(wt.recheckFirst)
	addRetry.Stop()
	defer addRetry.Stop()
	holdWake, recheckC, rootCheckC, addRetryC := wt.holdWake, recheck.C, rootCheck.C, addRetry.C
	wt.rearmRecheck(recheck)
	wt.rearmAddRetry(addRetry)
	// flushAsked is set when the quiet timer has written the signal and the
	// event that watches the waiting folders has not been read yet. Arming
	// the timer again before that event would write on every tick.
	var flushAsked bool
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-holdWake:
			wt.loopGate.enter()
			wt.takeHoldAsks()
		case <-recheckC:
			wt.loopGate.enter()
			wt.recheckHeld(ctx)
			wt.heldRetried()
		case <-rootCheckC:
			wt.loopGate.enter()
			wt.checkRootWatches(ctx)
		case <-addRetryC:
			wt.loopGate.enter()
			wt.retryUnwatched(ctx)
			wt.unwatchedRetried()
		case ev, ok := <-events:
			if !ok {
				return nil
			}
			quiet = nil
			flushAsked = false
			wt.loopGate.enter()
			wt.receive(ctx, ev)
		case err, ok := <-errs:
			if !ok {
				return nil
			}
			quiet = nil
			flushAsked = false
			wt.loopGate.enter()
			wt.flushPendingAdds(ctx)
			watcherLogger.Warn("fsnotify error", "err", err)
		case <-quiet:
			quiet = nil
			wt.loopGate.enter()
			flushAsked = wt.askFlush(ctx)
		case <-reconcile:
			wt.loopGate.enter()
			wt.reconcileWatches()
		}
		wt.loopGate.leave()
		if !flushAsked && wt.flushNowForTests(ctx) {
			flushAsked = true
		}
		switch {
		case wt.fds == nil:
		case wt.fds.off:
			events, errs, quiet, reconcile = nil, nil, nil, nil
			holdWake, recheckC, rootCheckC, addRetryC = nil, nil, nil, nil
		case quiet == nil && !flushAsked && wt.fds.waiting():
			wait.Reset(wt.deferredAddWait)
			quiet = wait.C
		}
		if recheckC != nil {
			wt.rearmRecheck(recheck)
		}
		if addRetryC != nil {
			wt.rearmAddRetry(addRetry)
		}
	}
}

// receive handles one event fsnotify sent. A library event is read only
// after fsnotify has watched every new folder it sent a Create for before
// that event, so the folders waiting for their watch can have it first.
// A write of the file openFlushSignal watches is that event: it watches
// those folders and returns before any library handling. A Remove or
// Rename of the file replaces it and leaves the folders waiting, because
// watching them from this event is the race the file exists to avoid.
func (wt *Watcher) receive(ctx context.Context, ev fsnotify.Event) {
	if wt.ownFlushEvent(ctx, ev) {
		return
	}
	wt.flushPendingAdds(ctx)
	if drop := wt.dropEventForTests; drop != nil && drop(ev) {
		return
	}
	wt.handleEvent(ctx, ev)
}

// ownFlushEvent reports whether ev names the signal file. A write watches
// the folders that are waiting. A removal replaces the file. Any other
// event for it is ignored, so a change of mode does not scan the temp
// directory.
func (wt *Watcher) ownFlushEvent(ctx context.Context, ev fsnotify.Event) bool {
	path := wt.signalPath()
	if path == "" || filepath.Clean(ev.Name) != filepath.Clean(path) {
		return false
	}
	if ev.Has(fsnotify.Remove) || ev.Has(fsnotify.Rename) {
		wt.replaceFlushSignal()
		return true
	}
	if ev.Has(fsnotify.Write) {
		wt.flushPendingAdds(ctx)
	}
	return true
}

// flushSignalName is one file in the temp directory for this process. The
// watcher has no data directory to put it in, and a library root would
// count the file as a library descriptor and scan its parent. A crash
// leaves this name; the next open of this process removes it first, and
// another process has another pid.
func flushSignalName() string {
	return filepath.Join(os.TempDir(), "bridge-watch-flush-"+strconv.Itoa(os.Getpid()))
}

// openFlushSignal watches a regular file outside the library. The quiet
// timer writes that file; it does not watch a library folder itself. The
// name is published only after the watch is registered.
func (wt *Watcher) openFlushSignal() {
	name := flushSignalName()
	os.Remove(name)
	f, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return
	}
	// The file is new, so KeepOwner gives it the temp directory's owner
	// when this process is root. The job-writer sweep requires that call
	// in the function that creates the file. A chown that fails leaves
	// nothing, and the timer flushes directly.
	if err := fsutil.KeepOwner(f, f.Name()); err != nil {
		f.Close()
		os.Remove(name)
		return
	}
	if err := wt.w.Add(name); err != nil {
		f.Close()
		os.Remove(name)
		return
	}
	wt.flushFile = f
	wt.setSignalPath(name)
}

// flushFileCurrent reports whether the open signal is the file at its
// path. A write to an unlinked descriptor succeeds and wakes nothing, so
// the path is asked as well as the descriptor.
func (wt *Watcher) flushFileCurrent() bool {
	f := wt.flushFile
	if f == nil {
		return false
	}
	opened, err := f.Stat()
	if err != nil {
		return false
	}
	onDisk, err := os.Lstat(wt.signalPath())
	if err != nil {
		return false
	}
	return os.SameFile(opened, onDisk)
}

// replaceFlushSignal closes the signal and opens it again under the same
// name. A watch fsnotify already dropped is not an error.
func (wt *Watcher) replaceFlushSignal() {
	wt.closeFlushSignal()
	wt.openFlushSignal()
}

// askFlush writes the signal file so its event watches the folders that
// are waiting. It reports whether that write is what will watch them. A
// file that is gone is replaced first. A write that still does not land
// watches them here, and the timer may run again.
func (wt *Watcher) askFlush(ctx context.Context) bool {
	if !wt.flushFileCurrent() {
		wt.replaceFlushSignal()
	}
	if !wt.flushFileCurrent() {
		wt.flushPendingAdds(ctx)
		return false
	}
	if _, err := wt.flushFile.WriteAt([]byte{1}, 0); err != nil {
		wt.replaceFlushSignal()
		if !wt.flushFileCurrent() || writeFlush(wt.flushFile) != nil {
			wt.flushPendingAdds(ctx)
			return false
		}
	}
	return true
}

// writeFlush writes one byte at the start of the signal file.
func writeFlush(f *os.File) error {
	_, err := f.WriteAt([]byte{1}, 0)
	return err
}

// flushNowForTests asks for a waiting folder before the loop blocks again.
// The double-open test sets immediateFlushForTests. Production waits
// deferredAddWait. It reports whether the signal write is what will watch
// the folder.
func (wt *Watcher) flushNowForTests(ctx context.Context) bool {
	if !wt.immediateFlushForTests || wt.fds == nil || wt.fds.off || !wt.fds.waiting() {
		return false
	}
	wt.loopGate.enter()
	asked := wt.askFlush(ctx)
	wt.loopGate.leave()
	return asked
}

// closeFlushSignal removes the signal file. Run's loop defers it, and a
// replacement closes the one it is about to open again. The watch is
// dropped first so this removal is not read as the file disappearing.
func (wt *Watcher) closeFlushSignal() {
	name := wt.signalPath()
	wt.setSignalPath("")
	if wt.flushFile != nil {
		wt.flushFile.Close()
		wt.flushFile = nil
	}
	if name != "" {
		_ = wt.w.Remove(name)
		os.Remove(name)
	}
}

func (wt *Watcher) signalPath() string {
	p, _ := wt.flushPath.Load().(string)
	return p
}

func (wt *Watcher) setSignalPath(p string) {
	wt.flushPath.Store(p)
}

// loopGate is idle while Run's loop waits for an event. enabled is set
// before Run and is not written again. Production leaves it false, so
// enter and leave do not take the lock.
type loopGate struct {
	enabled bool
	mu      sync.Mutex
	busy    bool
	idle    chan struct{}
}

func (g *loopGate) enter() {
	if !g.enabled {
		return
	}
	g.mu.Lock()
	g.busy = true
	g.idle = nil
	g.mu.Unlock()
}

func (g *loopGate) leave() {
	if !g.enabled {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.busy {
		return
	}
	g.busy = false
	if g.idle != nil {
		close(g.idle)
		g.idle = nil
	}
}

// waitIdle returns when the loop is between events. Called from a test,
// never from the loop. With the gate off it returns at once.
func (g *loopGate) waitIdle() {
	if !g.enabled {
		return
	}
	g.mu.Lock()
	if !g.busy {
		g.mu.Unlock()
		return
	}
	if g.idle == nil {
		g.idle = make(chan struct{})
	}
	ch := g.idle
	g.mu.Unlock()
	<-ch
}

// addTree adds a watch on every directory of the tree at root, as
// walkWatchTree walks it, passing over a root the watcher holds that is
// nested below it (heldBelow). Stops walking on the first ENOSPC ("watch
// limit reached") to avoid spamming the log once per directory — the
// operator gets one clear signal that the kernel limit needs raising.
// Where fsnotify holds an open file per watched entry (kqueue) the tree
// is planned and checked against the watcher's budget first
// (addTreeWithinBudget, watcher_fds.go).
func (wt *Watcher) addTree(root string, isConfiguredRoot bool) error {
	if wt.fds != nil {
		return wt.addTreeWithinBudget(root, isConfiguredRoot)
	}
	pass := wt.heldBelow(root)
	var base string
	limitHit := false
	rootWatch, err := walkWatchTree(wt.walkRootOf(root, isConfiguredRoot), isConfiguredRoot, wt.scanner.dataDir, func(path string, _ fs.DirEntry, watch bool) error {
		if !watch {
			return nil
		}
		if base == "" {
			// The walk's first folder is its root.
			base = path
		} else if pass.passes(base, path) {
			return filepath.SkipDir
		}
		if limitHit {
			// Every subsequent Add would fail the same way, so there
			// is nothing left to do — SkipAll stops the walk instead
			// of stat-ing the rest of the tree for no benefit.
			// (SkipDir would be wrong: it only prunes descendants and
			// the walk would continue through every sibling.) The
			// periodic full scan covers the gap.
			return filepath.SkipAll
		}
		res, _ := wt.addWatch(path)
		limitHit = res == watchLimitReached
		return nil
	})
	wt.noteAlias(root, rootWatch)
	return err
}

// heldBelow is the roots the watcher holds strictly below root (a root
// configured inside another), by their paths relative to root: a walk of root
// passes over each, watching nothing at or under it, as no walk watches a held
// root (B651's fifth round, CodeRabbit on #1397): the startup walk of the
// outer root, a resume's, and a new folder's under it. root is named in its
// configured spelling first (configuredName), as the held roots are. Compared
// as what is spared compares (caseLook.under and spareFolds), each element of
// a held root's path by the folder it is looked up in: where that folder folds
// case, or may, a held root configured as USB is the folder the walk lists as
// usb (B651's sixth and seventh rounds, Codex on rounds 5 and 6). Empty when
// there is none, which is every walk but one of a root a held root is nested
// in.
type heldBelow struct {
	held []heldFolder
}

// heldFolder is a held root's path below the walked root, in the configured
// spelling, element by element, and for each whether a walk's spelling of it
// may differ in case alone.
type heldFolder struct {
	elems []string
	folds []bool
}

func (wt *Watcher) heldBelow(root string) heldBelow {
	if len(wt.held) == 0 {
		return heldBelow{}
	}
	named, err := filepath.Abs(wt.configuredName(root))
	if err != nil {
		return heldBelow{}
	}
	c := wt.scanner.caseLook()
	var out heldBelow
	for h := range wt.held {
		a, err := filepath.Abs(h)
		if err != nil {
			continue
		}
		tail, ok := c.under(named, a, true)
		if !ok || tail == "." {
			continue
		}
		out.held = append(out.held, heldFolder{
			elems: strings.Split(tail, string(filepath.Separator)),
			folds: c.spareFolds(named, tail),
		})
	}
	return out
}

// passes reports whether a walk that started at the folder base passes over
// the folder at path: a held root below it.
func (h heldBelow) passes(base, path string) bool {
	if len(h.held) == 0 {
		return false
	}
	rel, err := filepath.Rel(base, path)
	if err != nil {
		return false
	}
	got := strings.Split(rel, string(filepath.Separator))
	for _, f := range h.held {
		if spelledAs(got, f.elems, f.folds) {
			return true
		}
	}
	return false
}

// noteAlias records a configured root that is watched where it resolves to,
// so an event under it is named back under the root (configuredName).
func (wt *Watcher) noteAlias(root, rootWatch string) {
	if rootWatch != "" && rootWatch != root {
		wt.aliases = append(wt.aliases, rootAlias{resolved: rootWatch, configured: root})
	}
}

// walkWatchTree walks the tree the watcher watches from root and hands visit
// every path it reaches: watch is true for a directory the watcher asks
// fsnotify to watch, and false for everything else the walk reaches in such a
// directory (a file, a link, a ShouldSkipDir or dataDir folder, which it does not
// enter). It is the one walk: addTree, the kqueue budget's plan
// (planWatches) and CountWatchSet (bridge doctor's pre-flight) all go through
// it, so what the watcher watches and what it counts cannot disagree. visit
// may answer filepath.SkipAll to stop the walk, or an error to end it with
// that error. It returns the path the root's own watch is registered as.
//
// `isConfiguredRoot` says whether `root` is an operator-configured
// library root (Run's startup pass) or a directory the watcher just
// saw appear at runtime (handleEvent's Create branch). It gates the
// dot-directory carve-out, and the distinction is load-bearing: the
// exemption exists so an operator who configures
// `/mnt/storage/.music` as a library root gets it watched, and it must
// apply to THAT decision only. Keyed on `path != root` alone it also
// exempted every runtime-created directory from itself, so a
// freshly-appeared `.Trashes` / `.stversions` got a watch, a later
// event under it dispatched ScanSubtree INSIDE it (whose own walker
// exempts the directory it was pointed at), and its files were indexed
// as `.Trashes/501/Album/track.flac`. The full Scan never sees those
// paths — ShouldSkipDir prunes them as descendants — so they accrued
// missing_count and were reaped three scans later, then reappeared:
// deleted albums cycling in and out of /v1/manifest.
//
// **Root-level walk failure surfaces** (CodeRabbit Major post-merge
// on PR #83): a permission/missing/IO error AT the root path
// itself produces an err callback with `path == root`. Pre-fix,
// the per-callsite `return nil` swallowed it and the caller
// reported success with zero watches registered — an entire
// library could lose instant-update coverage with no signal.
// Now we surface it as an error, and the caller in `Run()` logs
// "initial watch add failed (partial coverage)" so the operator
// at least knows.
//
// A configured root that is itself a link to a directory (or on Windows a
// junction) is walked THROUGH, as the scanner walks it: walked as the link,
// the root was one entry that is not a directory, so not a single watch was
// registered and addTree still returned nil — the library had no instant
// updates and nothing said so. Where the link resolves to a directory
// (filepath.EvalSymlinks), the tree is watched THERE, and every event under
// it is named back under the configured root (configuredName), so the scan
// it asks for is one ScanSubtree finds under its configured root. That is
// what makes a link to a link work on macOS: fsnotify's kqueue backend
// follows ONE level of a link it is asked to watch, so a root that is a
// chain had its own watch registered as a watch on a FILE, saw no Create
// event, and named each change after the root itself, which the watcher
// took for a change in the root's parent (see watchWalkStart). A Windows
// junction, which EvalSymlinks leaves as it is, is walked through its
// configured spelling (fsutil.WalkableRoot) and watched as the configured
// path, which ReadDirectoryChangesW follows. Only a configured root is
// followed: a directory that appears at runtime is walked as the scanner
// walks it, and the scanner walks no link below a root.
func walkWatchTree(root string, isConfiguredRoot bool, dataDir fsutil.DataDir, visit func(path string, d fs.DirEntry, watch bool) error) (string, error) {
	walkFrom, rootWatch, err := watchWalkStart(root, isConfiguredRoot)
	if err != nil {
		// The root cannot be seen through: the caller logs it as a
		// failed initial watch, which is the "root-level walk failure
		// surfaces" rule above.
		return "", err
	}
	return rootWatch, fsutil.WalkConfigured(walkFrom, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == walkFrom {
				// Failure to even open the root — surface so the
				// caller can log a clear warning. Returning the
				// error stops the walk, which is what we want
				// (no point trying subdirs of an unreachable
				// root).
				return err
			}
			// Permission flaps on individual subdirs are non-fatal;
			// the periodic full scan would surface them anyway.
			return nil
		}
		if !d.IsDir() {
			return visit(path, d, false)
		}
		// `isConfiguredRoot && path == walkFrom` is the ONLY exemption.
		// Without it a configured root whose basename starts with a dot
		// (`/mnt/storage/.music`) registers ZERO watches and addTree
		// returns nil, so the caller's "initial watch add failed
		// (partial coverage)" warning never fires either: the library
		// silently loses instant-update coverage with no operator
		// signal at all. WalkDir hands the callback the string it was
		// handed verbatim, so string identity is exact against
		// walkFrom (never root: a linked root's walkFrom carries the
		// separator WalkableRoot appended). A runtime-discovered
		// directory gets no exemption — see the docblock.
		// dataDir is asked by root's own name: a linked root is walked elsewhere.
		if (!isConfiguredRoot || path != walkFrom) && ShouldSkipDir(d.Name()) ||
			dataDir.Names(root, filepath.Join(root, strings.TrimPrefix(path, walkFrom))) {
			// Not entered, but fsnotify's kqueue backend opens it as an
			// entry of the folder that holds it.
			if err := visit(path, d, false); err != nil {
				return err
			}
			return filepath.SkipDir
		}
		watchPath := path
		if path == walkFrom {
			watchPath = rootWatch
		}
		return visit(watchPath, d, true)
	})
}

// watchWalkStart is where the watcher's walk starts (walkWatchTree), and
// the path the root's own watch is registered as. A directory that
// appeared at runtime, and a configured root that is a directory, are
// both as they are. A configured root that is a link to a directory is
// watched at the directory the link
// resolves to, when filepath.EvalSymlinks answers one: registered as the
// link itself, fsnotify's kqueue backend (macOS, the BSDs) follows one level
// of it, so a link to a link got a watch that sees the root as a file. What
// EvalSymlinks does not resolve to a plain directory (a Windows junction,
// which it leaves as it is since Go 1.23) is walked through its configured
// spelling (fsutil.WalkableRoot) and watched as the configured path, as
// before, which inotify and ReadDirectoryChangesW follow at every level.
func watchWalkStart(root string, isConfiguredRoot bool) (walkFrom, rootWatch string, err error) {
	if !isConfiguredRoot {
		return root, root, nil
	}
	walkFrom, err = fsutil.WalkableRoot(root)
	if err != nil {
		return "", "", err
	}
	if walkFrom == root {
		return root, root, nil
	}
	if resolved, evalErr := filepath.EvalSymlinks(root); evalErr == nil && resolved != root {
		if info, lstatErr := os.Lstat(resolved); lstatErr == nil && info.IsDir() {
			return resolved, resolved, nil
		}
	}
	return walkFrom, root, nil
}

// walkRootOf is where a walk of root starts: a configured root's listedRoot,
// and a folder that appeared at runtime as it is.
func (wt *Watcher) walkRootOf(root string, isConfiguredRoot bool) string {
	if !isConfiguredRoot {
		return root
	}
	return wt.listedRoot(root)
}

// listedRoot is the path the walk of the root a configured root is nested in
// reaches the nested root's folder by, which the nested root's own walk starts
// from: where that walk starts (its own listedRoot, then watchWalkStart), and
// below it each element as the folder above lists it, where the folder takes
// the configured spelling for that name (caseLook.listedName). A root nested
// in none, and one whose own folder is no plain directory (a link, which no
// walk of another root descends), is as configured; so is any element a
// folder does not establish as the listed one. fsnotify's kqueue backend and
// the watcher's account key a watch by its path's spelling, so a nested root
// configured as music/USB and watched so, where music lists usb, was a second
// tree beside the one the outer walk watches, from the start, and again after
// each resume, the next change in music sending a Create for usb (B651's
// tenth round, Codex on round 9). Events under it are named back under the
// configured root (noteAlias, configuredName).
func (wt *Watcher) listedRoot(root string) string {
	roots := wt.scanner.Roots()
	return wt.listedRootIn(roots, root, len(roots))
}

// listedRootIn is listedRoot among roots, following at most depth roots out.
func (wt *Watcher) listedRootIn(roots []string, root string, depth int) string {
	if depth <= 0 {
		return root
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return root
	}
	others := slices.DeleteFunc(slices.Clone(roots), func(r string) bool { return r == root })
	outer, _, tail := wt.scanner.deepestRootOf(others, abs)
	if outer == "" || tail == "." {
		return root
	}
	if info, err := wt.scanner.lstat(abs); err != nil || !info.IsDir() {
		return root
	}
	walkFrom, _, err := watchWalkStart(wt.listedRootIn(roots, outer, depth-1), true)
	if err != nil {
		return root
	}
	c := wt.scanner.caseLook()
	p := walkFrom
	for _, e := range strings.Split(tail, string(filepath.Separator)) {
		p = filepath.Join(p, c.listedName(p, e))
	}
	return p
}

// configuredName is an event's path in the spelling of the configured root it
// is under: a path under a linked root's resolved directory is renamed onto
// the root as configured (the longest resolved directory that holds it, should
// two nest), and every other path is returned as it is.
func (wt *Watcher) configuredName(name string) string {
	var match *rootAlias
	for i := range wt.aliases {
		a := &wt.aliases[i]
		if !pathAtOrUnder(name, a.resolved) {
			continue
		}
		if match == nil || len(a.resolved) > len(match.resolved) {
			match = a
		}
	}
	if match == nil {
		return name
	}
	return filepath.Join(match.configured, strings.TrimPrefix(name[len(match.resolved):], string(filepath.Separator)))
}

// pathAtOrUnder reports whether p is dir or a path below it, by string.
func pathAtOrUnder(p, dir string) bool {
	if p == dir {
		return true
	}
	if !strings.HasSuffix(dir, string(filepath.Separator)) {
		dir += string(filepath.Separator)
	}
	return strings.HasPrefix(p, dir)
}

// watchAddResult is how asking fsnotify to watch one directory went.
type watchAddResult int

const (
	// watchAdded: fsnotify watches the directory.
	watchAdded watchAddResult = iota
	// watchAddFailed: this directory could not be watched (logged), and the
	// walk goes on.
	watchAddFailed
	// watchLimitReached: a limit every later Add would meet too (logged), and
	// the walk stops.
	watchLimitReached
	// watchOutOfFiles: on kqueue, this process ran out of open files, which
	// its watches are; the caller releases every watch and says so
	// (stopWatching).
	watchOutOfFiles
)

// tryAdd asks fsnotify to watch one directory, through addForTests, at the
// actual Add boundary, and says nothing of its answer.
func (wt *Watcher) tryAdd(path string) error {
	if hook := wt.addForTests; hook != nil {
		if err := hook(path); err != nil {
			return err
		}
	}
	return wt.w.Add(path)
}

// msgWatchLimitReached is the line an Add that meets inotify's watch limit is
// said with, once a walk: the walk stops there.
const msgWatchLimitReached = "watch limit reached — periodic scan covers the gap; raise fs.inotify.max_user_watches to fix"

// addWatch registers one directory's watch, and says how it went, with the
// error that answered a failure.
func (wt *Watcher) addWatch(path string) (watchAddResult, error) {
	addErr := wt.tryAdd(path)
	switch {
	case addErr == nil:
		return watchAdded, nil
	case wt.fds != nil && isOpenFileLimitError(addErr):
		// kqueue: what ran out is the table every other open of this
		// process goes into, so keeping the watches it has would leave
		// the periodic scan nothing to open files with either.
		return watchOutOfFiles, addErr
	case isWatchLimitError(addErr):
		watcherLogger.Error(msgWatchLimitReached,
			"path", path, "err", addErr,
			"hint", "echo fs.inotify.max_user_watches=524288 | sudo tee -a /etc/sysctl.d/99-bridge.conf && sudo sysctl -p")
		return watchLimitReached, addErr
	case isOpenFileLimitError(addErr):
		// fd-exhaustion (EMFILE) is a DIFFERENT limit from the
		// watch budget — pointing the operator at
		// max_user_watches here would send them down the wrong
		// path. Same degrade-to-periodic fallback, different hint.
		// A backstop: no Add outside kqueue opens a file per watch
		// (inotify_add_watch reports no EMFILE, and Windows words its
		// handle exhaustion otherwise), and kqueue takes the case above.
		watcherLogger.Error("open-file limit reached — periodic scan covers the gap; raise the open-files limit to fix",
			"path", path, "err", addErr,
			"hint", "raise the process open-files limit (ulimit -n, or LimitNOFILE= in the systemd unit) or the system-wide fs.file-max")
		return watchLimitReached, addErr
	default:
		watcherLogger.Warn("watch add", "path", path, "err", addErr)
		return watchAddFailed, addErr
	}
}

// handleEvent debounces and dispatches one fsnotify event. We
// trigger ScanSubtree against the parent directory of the
// affected file (the file itself isn't a watchable target on most
// platforms; the watch is on the dir).
//
// On directory Create we also add a watch over the new subtree so
// drops into freshly-mkdir'd folders inside already-watched
// libraries get seen. On kqueue the event is accounted for first
// (accountEvent), and the new folder waits for its watch
// (flushPendingAdds). On Linux a Rename first releases the watches
// at and under the name it carries (releaseRenamed).
func (wt *Watcher) handleEvent(ctx context.Context, ev fsnotify.Event) {
	if wt.fds != nil {
		wt.accountEvent(ev)
	}
	if ev.Op&(fsnotify.Create|fsnotify.Write|fsnotify.Rename|fsnotify.Remove) == 0 {
		return
	}
	// In the configured spelling, which is the one ScanSubtree finds under a
	// configured root. A held root's events are dropped: the retry looks at
	// it again. An event naming a root itself, removed or moved away, asks
	// for a look at that root, never for a scan of the folder above it,
	// which no root holds (watcher_hold.go).
	name := wt.configuredName(ev.Name)
	if root, itself := wt.scanner.rootOf(name); root != "" {
		if _, held := wt.held[root]; held {
			return
		}
		if itself && ev.Op&(fsnotify.Remove|fsnotify.Rename) != 0 {
			wt.lookAgain(ctx, root, msgWatchRootRewatched)
			return
		}
		// A Create of a root the watcher watches is the folder above naming
		// it again: fsnotify's kqueue backend forgets having seen a path it
		// stops watching (a hold's release, a resume's) and sends a Create
		// for it at the next change there. The root's tree is watched, and
		// watching it asked for its scan (B651's tenth round). Which root it
		// is was decided as every path's is (rootOf), never by a fold of
		// names alone. That holds only while the root's own watch is still
		// fsnotify's: kqueue drops a renamed root's watch without a word, and
		// a Create at its path is then another folder put there, which is
		// looked at and watched where it is now, or held (B651's eleventh
		// round, Claude on round 10). On kqueue the look waits for the flush,
		// as a new folder's watch does (below): fsnotify watches the folder at
		// the root's path itself right after sending this event, and the
		// look's Add would race that (B651's twelfth round, Codex on round
		// 11).
		if rw, watched := wt.rootWatches[root]; itself && watched && ev.Op&fsnotify.Create != 0 {
			if _, installed := wt.watchSet()[rw]; installed {
				return
			}
			if wt.fds != nil {
				wt.fds.waitLook(root)
				return
			}
			wt.lookAgain(ctx, root, msgWatchRootRewatched)
			return
		}
	}
	if runtime.GOOS == "linux" && ev.Op&fsnotify.Rename != 0 {
		wt.releaseRenamed(ev.Name)
	}
	if ev.Op&fsnotify.Create != 0 {
		if info, err := dirStat(ev.Name); err == nil && info.IsDir() {
			// New subtree under a watched root — start watching it.
			// Failures are non-fatal (logged inside addTree).
			// isConfiguredRoot=false: this directory just appeared, so
			// it gets no dot-name carve-out — a `.Trashes` that shows
			// up at runtime must be pruned exactly like one discovered
			// by the startup walk. Watched as fsnotify named it, which
			// under a linked root is the resolved spelling its parent's
			// watch uses (kqueue already holds an entry watch under
			// that name, and another spelling would be a second one).
			if wt.fds != nil {
				// kqueue: fsnotify watches the folder itself right after
				// sending this event, on its own goroutine, and an Add of
				// it now races that and loses a descriptor for good.
				wt.fds.wait(ev.Name)
			} else {
				_ = wt.addTree(ev.Name, false)
			}
		}
	}
	dir := filepath.Dir(name)
	wt.scheduleScan(ctx, dir)
	if hook := wt.afterEventForTests; hook != nil {
		hook(ev)
	}
}

// releaseRenamed releases, on Linux, every watch at or under name, the path a
// Rename carries (backlog B1806). inotify's watches follow the folders a rename
// moves, while fsnotify goes on naming their events after the path each watch
// was added on, and answers an Add of a folder's new path with the watch it
// has, old path included (register, backend_inotify.go). On macOS the account
// releases them (accountEvent), and Windows refuses such a rename while the
// folders are watched. name is cleaned, as the paths fsnotify keeps are: it
// joins one of them and what changed there with a separator, so a root of /
// sends //Artist.
//
// Why the order is safe, for a move between watched folders: the kernel notes
// that the folder left the one, that it came to the other, and then that it
// moved itself (IN_MOVED_FROM, IN_MOVED_TO, IN_MOVE_SELF). That order is the
// kernel's; fsnotify's source cannot show it. fsnotify sends the first as this
// Rename and the second as the Create. Its events channel has no buffer
// (fsnotify.NewWatcher), so before the loop is done here its reader can neither
// send the Create nor reach the IN_MOVE_SELF behind it, whose handling removes
// the folder's watch; and it drops an event the kernel had queued for a watch
// that is gone (byWd answers nil). Where no Create follows, the folder having
// left the library, the reader may reach IN_MOVE_SELF during the release: the
// two take turns at fsnotify's lock, and the second finds the watch gone, so an
// error of Remove says nothing here (as in releaseTree).
//
// The release has a goroutine of its own, which ends with it, because the loop
// is the only receiver of fsnotify's errors. The reader holds fsnotify's lock
// while it handles IN_MOVE_SELF, and where the kernel has dropped that watch
// already (a folder moved out, then deleted) it sends the error of its own
// removal with the lock still held: a loop that waited for the lock itself, in
// WatchList or Remove, would never receive it. So the loop receives errors until
// the release is done, and no event, since the Create has to wait.
//
// Whether name itself is watched is not asked first, though that would spare the
// pass for a file renamed: for a folder moved out the reader may have removed
// that one watch already, while the watches below it stay. A pass over 20,000
// watches took 0.8 ms.
func (wt *Watcher) releaseRenamed(name string) {
	name = filepath.Clean(name)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, p := range wt.w.WatchList() {
			if pathAtOrUnder(p, name) {
				_ = wt.w.Remove(p)
			}
		}
	}()
	errs := wt.w.Errors
	for {
		select {
		case <-done:
			return
		case err, ok := <-errs:
			if !ok {
				errs = nil // fsnotify has closed: the release alone is waited for
				continue
			}
			watcherLogger.Warn("fsnotify error", "err", err)
		}
	}
}

// scheduleScan resets / arms a debounce timer for `dir`. Multiple
// events under the same dir within the debounce window collapse
// into a single ScanSubtree invocation. The timer fire path
// re-checks `ctx.Err()` so a watcher shutdown doesn't dispatch a
// stale scan after Run() returns.
//
// Reschedule vs. re-arm is decided by Stop(): if the existing timer is
// stopped before it fired, we reuse the same entry with a fresh window;
// if Stop() reports the timer already fired (its callback is in flight,
// blocked on wt.mu which we hold), we install a FRESH entry instead. The
// in-flight stale callback then finds `wt.pending[dir] != its own ps` and
// no-ops, so it can neither evict nor double-dispatch the new entry.
func (wt *Watcher) scheduleScan(ctx context.Context, dir string) {
	wt.mu.Lock()
	defer wt.mu.Unlock()
	if existing, ok := wt.pending[dir]; ok {
		if existing.timer.Stop() {
			existing.timer.Reset(wt.debounce)
			return
		}
		// Stop() == false: the timer already fired; its callback is
		// blocked on wt.mu. Fall through to a fresh entry — the stale
		// callback's identity check keeps it from touching this one.
	}
	ps := &pendingScan{}
	ps.timer = time.AfterFunc(wt.debounce, func() {
		wt.mu.Lock()
		if wt.pending[dir] == ps {
			delete(wt.pending, dir)
		}
		if wt.closing {
			// Shutting down: skip the scan and do NOT Add to scanWG —
			// waitForInflightScans (which set closing under the same mu) is
			// already waiting, and an Add here could race its Wait.
			wt.mu.Unlock()
			return
		}
		// Register this dispatch under mu, before releasing: it pairs with
		// waitForInflightScans's closing=true+Wait so a fired-during-shutdown
		// callback is either counted here (Add before closing → waited for) or
		// observes closing and no-ops — never lost, never leaked.
		wt.scanWG.Add(1)
		wt.mu.Unlock()
		defer wt.scanWG.Done()
		if ctx.Err() != nil {
			return
		}
		// The root the scan is under is looked at as the scan is due: an
		// unmount takes the volume's content from under the watches, and the
		// watch left on the bare mount point is what sent the event. A root
		// that reads as a volume not mounted gets no scan, and Run's
		// goroutine holds it (watcher_hold.go).
		if root, look, absent := wt.absentRootOf(ctx, dir); absent {
			wt.askHold(root, look)
			return
		}
		watcherLogger.Info("subtree scan", "dir", dir)
		if _, err := wt.scanner.ScanSubtree(ctx, dir); err != nil && ctx.Err() == nil {
			watcherLogger.Error("subtree scan", "dir", dir, "err", err)
		}
		// Deliberately here rather than in a defer: this must run BEFORE
		// the deferred scanWG.Done() above, and defers unwind LIFO.
		if hook := wt.afterDispatchHookForTests; hook != nil {
			hook()
		}
	})
	wt.pending[dir] = ps
}

// cancelAllPending stops every armed debounce timer. Called via a
// defer in Run() so every exit path — ctx cancel AND the fsnotify
// Events/Errors channels closing — stops armed timers before Run
// returns; otherwise a timer could fire ScanSubtree against a context
// the scanner is about to refuse (or after Run has already returned).
// Idempotent: a second call over an already-drained map is a no-op.
func (wt *Watcher) cancelAllPending() {
	wt.mu.Lock()
	defer wt.mu.Unlock()
	for k, ps := range wt.pending {
		ps.timer.Stop()
		delete(wt.pending, k)
	}
}

// waitForInflightScans marks the watcher closing (so no debounce timer that
// fires from here on starts a scan) and blocks until every already-dispatched
// ScanSubtree has returned. Called from Run()'s defer AFTER cancelAllPending,
// so Run doesn't return while a scan is mid UpsertTrackBatch — the caller can
// then safely close the store once Run returns (B8). The closing flag and the
// per-dispatch scanWG.Add both live under wt.mu, so a fired-during-shutdown
// callback is deterministically either counted (waited for) or skipped.
func (wt *Watcher) waitForInflightScans() {
	wt.mu.Lock()
	wt.closing = true
	wt.mu.Unlock()
	wt.scanWG.Wait()
}

// dirStat is a tiny helper that returns FileInfo for a path
// without opening the file. Wraps os.Stat so it's mockable from
// tests if needed.
func dirStat(path string) (fs.FileInfo, error) {
	return os.Stat(path)
}

// isWatchLimitError matches the inotify WATCH-budget exhaustion errors
// fsnotify surfaces — ENOSPC ("no space left on device", the
// fs.inotify.max_user_watches ceiling) and the documented "watch limit
// reached". Elsewhere no Add reports either: Windows has no such budget,
// and kqueue's budget is this process's open files, which is
// isOpenFileLimitError's and the watcher's own account (watcher_fds.go).
// We rely on the error string
// match rather than syscall.ENOSPC so the helper compiles cleanly on
// Windows / macOS where ENOSPC isn't relevant to the watcher budget.
// The match is conservative — only the canonical strings — so it
// doesn't fire on unrelated disk-full errors. fd-exhaustion (EMFILE,
// "too many open files") is deliberately NOT matched here — it's a
// different limit with a different remedy; see isOpenFileLimitError.
func isWatchLimitError(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	for _, marker := range []string{
		"no space left on device",
		"watch limit reached",
	} {
		if strings.Contains(s, marker) {
			return true
		}
	}
	return false
}

// isOpenFileLimitError matches fd-exhaustion (EMFILE / ENFILE, surfaced
// as "too many open files"). An Add meets it on kqueue (macOS), where
// every watched folder and every entry in one is an open file of this
// process, once the process's or the system's open-file limit is
// reached; there the watcher releases every watch (addWatch,
// stopWatching), since keeping them would leave the periodic scan, and
// everything else the bridge opens, no file to open. inotify_add_watch
// opens no file and reports no EMFILE. Distinct from isWatchLimitError:
// the remedy is raising the open-files limit, NOT
// fs.inotify.max_user_watches — pointing an fd-exhausted host at
// max_user_watches would send the operator down the wrong path.
func isOpenFileLimitError(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(err.Error(), "too many open files")
}
