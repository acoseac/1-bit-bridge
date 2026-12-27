// Package updater polls the GitHub Releases API for newer 1-bit-bridge
// builds and drives the full self-update lifecycle: poll → download →
// SHA-256 verify (always) → platform signature verify (macOS Apple
// codesign + Team-ID; Linux/Windows currently TLS-of-checksums.txt only,
// see verify_other.go for the seam where Sigstore / minisign / SignPath
// would land) → swap (atomic rename on Unix; live rename + caller-driven
// restart on Windows, see swap_windows.go — note this is NOT the
// MoveFileEx/MOVEFILE_DELAY_UNTIL_REBOOT "pending rename" mechanism)
// → arm rollback marker. The caller (admin
// REST endpoint or `bridge update` CLI) is responsible for triggering the
// process restart so a CLI run can print a final status line first.
//
// Concurrency: the poll goroutine is the only writer to the cached Status;
// readers (Status()) take the same mutex. Callers should not block in
// Status() — it returns a copy of the cached value.
//
// Rate-limit budget: GitHub's unauthenticated REST API allows 60 requests
// per hour per source IP. With a 6 h default poll cadence one bridge uses
// 4 hits/day; well under the cap even with many bridges sharing one
// egress IP.
//
// Why the GitHub Releases API and not a separate update server: every
// release goes through goreleaser to GitHub anyway, the artifacts are
// already hosted, the authentication story (TLS to api.github.com,
// SHA-256 in checksums.txt) is already solved, and we don't have a CDN
// pinning problem. Standing up a parallel update server would add code,
// infra, and a second source of truth for "what's the latest version"
// without buying anything users would notice.
package updater

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/mod/semver"

	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/ctxerr"
	"github.com/acoseac/1-bit-bridge/internal/logging"
	"github.com/acoseac/1-bit-bridge/internal/version"
)

var logger = logging.Component("updater")

// DefaultRepo is the GitHub repo the updater polls for new releases.
// Tests inject an alternate via Options.RepoOverride so a fake server
// can stand in.
const DefaultRepo = "acoseac/1-bit-bridge"

// DefaultCheckInterval is how often the background poller hits the
// GitHub Releases API. 6 h is well under the 60/hr unauthed rate limit
// (4 hits/day) and gives same-day "update available" turnaround
// without burning the budget.
const DefaultCheckInterval = 6 * time.Hour

// minCheckInterval is the floor enforced on operator-supplied poll
// cadences — lower values would push the unauthenticated GitHub API
// budget (60/hr per source IP) into rate-limit territory, especially
// when several bridges share one egress IP. PR #43 review (Gemini)
// flagged the 5 min original as a DoS vector + a doc/impl mismatch
// (PROTOCOL.md and the admin UI both advertise a 1 h floor); raising
// to 1 h aligns the contract end-to-end.
const minCheckInterval = 1 * time.Hour

// autoInstallDeferredMessage is the log message emitted whenever the
// auto-install scheduler steps off the install path (outside window,
// active downloads, compat-gate refusal). Three call sites; one string
// so log-aggregator queries match a single event name.
const autoInstallDeferredMessage = "auto-install deferred"

// activeDownloadsReason is the "reason" attribute value logged whenever
// the auto-installer (or its deferred restart) steps off for in-flight
// downloads — one constant so log-aggregator queries match a single
// value across the gate sites.
const activeDownloadsReason = "active downloads"

// Status is a snapshot of the updater's current view of the world.
// All times are UTC. Returned by Status() as a value so callers don't
// hold the mutex across reads.
type Status struct {
	// CurrentVersion is the bridge's own build version (version.ServerVersion).
	CurrentVersion string

	// LatestVersion is the most recent release tag the poller has seen,
	// stripped of the leading "v". Empty until the first poll succeeds.
	LatestVersion string

	// UpdateAvailable is LatestVersion > CurrentVersion (semver compare).
	// False when LatestVersion is empty or when the bridge is at-or-ahead.
	UpdateAvailable bool

	// ReleaseNotesURL points at the GitHub release page for LatestVersion,
	// or "" when no release has been observed yet.
	ReleaseNotesURL string

	// Channel is the channel the bridge is on (currently always "stable").
	Channel string

	// LastCheck is the wall-clock time of the most recent successful poll.
	// Zero until the first success.
	LastCheck time.Time

	// LastError captures the most recent poll error (rate limit, timeout,
	// JSON parse failure, etc.). Reset to "" on the next success. Useful
	// for surfacing "we tried, here's why nothing happened" in the admin
	// UI without spamming the operator's logs.
	LastError string

	// DeferredReason describes why an auto-install attempt was held
	// off when the gate refused. Empty when the most recent gate
	// decision was either "install proceeded" or "no candidate".
	// Currently the only deferred-with-reason code path is the
	// MinClientVersion compat gate ("would orphan device(s): X");
	// future gates can extend the same field.
	//
	// Surfaced to the admin dashboard as a yellow "held update"
	// card so the operator can see why a release didn't auto-
	// install. Reset to "" on each gate cycle so a one-shot
	// failure doesn't linger after the underlying state changes.
	DeferredReason string

	// InstallWarning is set on the Status a manual Install returns when
	// the candidate was installed without its settings check, because it
	// predates the check. Never set on the cached status.
	InstallWarning string

	// CheckEnabled is whether update checks are on (update.checkEnabled,
	// backlog B761), as the switch answers when the status is read
	// (Options.CheckEnabled). While it is false nothing is asked of GitHub
	// and nothing new is installed, and the status shows nothing a check
	// found before, which is not current: LatestVersion, UpdateAvailable,
	// ReleaseNotesURL, DeferredReason and LastError are empty, and LastCheck
	// is the last check that answered.
	CheckEnabled bool
}

// Options configures a new Updater. Zero values pick sane defaults so
// callers can pass Options{} for the production path.
type Options struct {
	// RepoOverride replaces DefaultRepo. Production passes "". Tests pass
	// a fake server's path or an alternate repo for fixture builds.
	RepoOverride string

	// CheckInterval overrides DefaultCheckInterval. Values below
	// minCheckInterval are clamped up; zero picks the default.
	CheckInterval time.Duration

	// Channel overrides version.Channel. "" picks the version package
	// default ("stable").
	Channel string

	// Client overrides the github.Client. Tests inject one pointed at a
	// httptest.Server. Nil picks a default with a 10 s timeout.
	Client *Client

	// AutoInstall enables the poll-loop's automatic install attempt
	// after every successful check. Off by default — production
	// callers wire this from cfg.Update.AutoInstall, which is also
	// off by default. Even when on, the auto-installer honours
	// QuietHoursWindow and the Sessions tracker (active downloads
	// block the install).
	AutoInstall bool

	// QuietHoursWindow restricts auto-install to a daily window in
	// minutes-of-day (server-local time). Zero start AND zero end
	// means "any time" (no restriction). Wrap-around windows (start
	// > end) are supported for overnight schedules. Validate the raw
	// "HH:MM-HH:MM" string at config-load time via
	// config.ParseQuietHours.
	QuietHoursStart int
	QuietHoursEnd   int

	// AutoInstallOpts is the pre-built InstallOptions the auto-
	// installer hands to Install on each cycle. Nil disables the
	// auto-install path entirely (regardless of AutoInstall — a
	// guard so the server can't auto-install if it doesn't know
	// where its own binary is).
	AutoInstallOpts *InstallOptions

	// LiveAutoInstall, LiveQuietHours and LiveCheckInterval override
	// their static twins above when non-nil, re-read at DECISION time
	// rather than captured here. They exist so the three update settings
	// hot-apply: cmd/bridge wires them to closures over the live config
	// holder, and every other caller (tests, the CLI) leaves them nil and
	// keeps the static fields.
	//
	// The distinction that matters for AutoInstall: it gates a background
	// binary swap and a supervised restart, so "applies live" has to be
	// read precisely. maybeAutoInstall runs ONLY from Run's poll loop —
	// the admin "Check now" path deliberately does not call it — and
	// DefaultCheckInterval is 6 h with a 1 h floor. So flipping this on
	// cannot begin anything sooner than the next scheduled poll, and that
	// poll still has to clear the quiet-hours window and the in-flight
	// sessions gate (which is re-checked AFTER the download, since a
	// stream may have started during it). There is no path from "operator
	// ticked the box" to "restart within seconds".
	LiveAutoInstall   func() bool
	LiveQuietHours    func() (start, end int)
	LiveCheckInterval func() time.Duration

	// Rearm wakes Run's wait so LiveCheckInterval is re-read immediately.
	//
	// Without it the new cadence is not consulted until the CURRENT wait
	// expires — up to 6 h on the default — which is indistinguishable
	// from the change being ignored, and would make the settings
	// response's `live` a lie in the one way that matters. Receiving on
	// it never polls: a settings save is not a request to check for
	// updates.
	Rearm <-chan struct{}

	// AutoInstallRestart is invoked after a successful auto-install
	// to trigger the process restart that loads the new binary.
	// Nil disables the auto-install path.
	//
	// **It must route through the graceful cancellation closure, NEVER
	// os.Exit(0)** — the same closure SIGINT/SIGTERM and the admin
	// console's Restart use. os.Exit skips every runServe defer: the
	// bgWriters drain (SQLite corruption), the in-flight job cleanup,
	// the auth store's last-used debounce flush, and the manifest DB
	// checkpoint. cmd/bridge/main.go wires it to `cancel()` and says so
	// at the call site.
	//
	// This docblock said the opposite — "cmd/bridge/main.go wires this
	// to os.Exit(0)" — while the wiring did the right thing and the
	// invariant forbade what the comment recommended. Options is the
	// package's public configuration surface: a second caller reads
	// THIS, not main.go.
	AutoInstallRestart func()

	// TokenSnapshot returns the live token list. Used by the
	// MinClientVersion compat gate to decide whether a candidate
	// release would orphan a still-paired older client. nil
	// disables the gate (tests, or pre-Phase-C bridges where
	// auto-install ran without compat checks). Production wires
	// this to `(*auth.Store).List`.
	TokenSnapshot func() []auth.Token

	// Now overrides time.Now for the quiet-hours check. Tests
	// inject a fixed clock. Nil = real clock.
	Now func() time.Time

	// Uptime overrides how long this process has been up, which the
	// auto-installer's wait for the running install's confirmation reads
	// (ProbationHolds; backlog B660). Nil is the time since New, on the
	// monotonic clock. Tests inject one.
	Uptime func() time.Duration

	// CheckEnabled is the update check's switch (update.checkEnabled,
	// backlog B761), nil for on: asked at every check's admission, the
	// scheduled ones, the one at the start and "Check now", at every
	// install's start and again at its decision under the install marker's
	// lock, by the auto-installer before it begins one, and by Status. While
	// it answers false the updater asks GitHub nothing and installs nothing
	// new; a status, a rollback and a restart the auto-installer deferred
	// after a swap that committed go on. cmd/bridge wires serve's to the live
	// config holder, and `bridge update` to the config it loaded. A caller
	// whose answer can change while the updater runs tells it of each change
	// through ChecksSwitched, which stops what an off stops.
	CheckEnabled func() bool
}

// Updater owns the cached status and the polling goroutine.
type Updater struct {
	repo     string
	interval time.Duration
	channel  string
	client   *Client

	autoInstall        bool
	quietHoursStart    int
	quietHoursEnd      int
	liveAutoInstall    func() bool
	liveQuietHours     func() (int, int)
	liveCheckInterval  func() time.Duration
	rearm              <-chan struct{}
	autoInstallOpts    *InstallOptions
	autoInstallRestart func()
	tokenSnapshot      func() []auth.Token
	now                func() time.Time
	uptime             func() time.Duration

	mu     sync.RWMutex
	status Status

	// installInFlight is the try-lock serializing Install across every
	// in-process caller (the auto-installer poll and the admin POST
	// share one Updater). Held for the WHOLE attempt: a second caller
	// fails fast with ErrInstallInFlight instead of racing the first
	// on the .bak rename target and update-state.json. The `bridge
	// update` CLI is a separate process and can't share this lock —
	// the per-attempt scratch dir is what keeps its cleanup from
	// deleting an in-flight install's files, and the install marker's
	// lock (update-state.lock, held from Install's decision through its
	// swap and by Rollback throughout; backlog B692) is what keeps the
	// two processes' marker writes and swaps apart.
	installInFlight atomic.Bool

	// pendingRestart is the auto-installer's restart INTENT: "auto-install
	// swapped the binary, restart deferred for active downloads". While
	// set, maybeAutoInstall skips the whole install (a ~30 MiB
	// re-download + verify per poll cycle) and only waits for sessions to
	// drain before firing the restart. In-memory only: a manual admin/CLI
	// install must NOT trigger the auto-installer's restart, so this
	// can't be derived from update-state.json (which any successful
	// Install arms).
	//
	// Set ONLY by maybeAutoInstall. An earlier draft of the repeat-install
	// guard set it from Install for every path, which is exactly what the
	// paragraph above forbids — with autoInstall on, an operator's manual
	// install would have been followed by an unrequested restart hours
	// later (CodeRabbit on #977). The state that guard actually needed is
	// swapPending.
	pendingRestart atomic.Bool

	// swapPending is the STATE the intent above is often confused with:
	// this process completed a swap and nothing has restarted into it. It
	// says nothing about whether a restart is wanted.
	//
	// Set by Install on every successful swap, cleared by Rollback. Read
	// by swapAwaitingRestart, where it covers the case the persisted
	// marker's recency window cannot: recencyWindow is six hours and a
	// manual restart can take longer, after which the marker reads
	// abandoned while the binary on disk really is still the target and
	// .bak really is still the rollback copy. Within THIS process we know
	// better than the clock does, so the two are ORed (CodeRabbit on
	// #977).
	//
	// Version-agnostic, which is why swapAwaitingRestart consults it only
	// AFTER it has matched the target: consulted before, it refused a
	// genuinely newer release.
	swapPending atomic.Bool

	// swapMu is held by Install and Rollback from the marker's lock through
	// their marker's writes, their renames and swapPending, so WaitSwap can
	// wait for the end of one. Taken under installInFlight and the marker's
	// lock, with nothing taken under it but the leaf mutexes.
	swapMu sync.Mutex

	// restampSave, nil in production (SaveState), is the auto-installer's
	// restamp's write of the marker (refreshInstallAttemptedAt): a test's
	// stand-in for a write that is under way when a stop lands.
	restampSave func(dataDir string, st State) error

	// armed is every install marker this updater armed, by its identity
	// (noteArmed, Armed; backlog B831), which an off's wait for the install
	// marker's lock asks of a hold of it. A handful a process: one an install
	// and one a restamp of it. Guarded by armedMu.
	armedMu sync.Mutex
	armed   []armedMarker

	// checkEnabled is Options.CheckEnabled, the update check's switch
	// (checksEnabled reads it).
	checkEnabled func() bool

	// gateMu orders the switch's admissions against its off transition
	// (backlog B761): every check and every install not yet past its
	// decision is admitted, and registered in active, holding it (admit),
	// and the off transition stops what active holds, holding it
	// (ChecksSwitched); an install's decision leaves active holding it too
	// (commit). Never held across a request or a file's write.
	gateMu sync.Mutex
	active map[*admission]struct{}

	// switchGen counts the switch's transitions (ChecksSwitched, either
	// way), under gateMu: a wait of the poll loop polls at its tick only
	// where it was armed with the switch on and no transition has come since
	// (schedule, B761's round 2).
	switchGen uint64

	// wake is the switch's own rearm: turned on, the poll loop's wait starts
	// again at a full interval, asking nothing (ChecksSwitched). Buffered 1.
	wake chan struct{}

	// after is the poll loop's timer, time.After in production: a test's
	// stand-in records each wait the loop asks for and fires a tick with no
	// real hour.
	after func(time.Duration) <-chan time.Time
}

// armedMarker is an install marker's identity: its target and the time its
// arming, or a restamp of it, wrote (State.AttemptedAt, which every install
// takes from its own clock as it arms).
type armedMarker struct {
	target string
	at     time.Time
}

// Armed reports whether st is an install marker this updater armed: one
// whose target and time are those of a marker its Install wrote, or its
// restamp wrote over one of those (backlog B831). Told by that identity,
// never by a flag: installInFlight covers a download, during which another
// process may arm an install of its own, and swapPending says a swap landed
// and not which. A nil updater armed none.
func (u *Updater) Armed(st State) bool {
	if u == nil || st.Status != "installing" {
		return false
	}
	u.armedMu.Lock()
	defer u.armedMu.Unlock()
	for _, a := range u.armed {
		if a.target == normalizeTag(st.TargetVersion) && a.at.Equal(st.AttemptedAt) {
			return true
		}
	}
	return false
}

// noteArmed records st, an install marker this updater is about to write, as
// one it armed: before the write, so that no read of the marker finds it
// written and not yet this updater's.
func (u *Updater) noteArmed(st State) {
	u.armedMu.Lock()
	defer u.armedMu.Unlock()
	u.armed = append(u.armed, armedMarker{target: normalizeTag(st.TargetVersion), at: st.AttemptedAt})
}

// NoteArmedForTest takes st for an install marker u armed, as Install takes
// the marker it writes just before writing it, for a test in another package
// that stands in for an install of this process's own (backlog B831): there
// no install can be made, the release it downloads being on GitHub's hosts
// alone (ValidateUpdaterAssetURL). Production code MUST NOT call it.
func (u *Updater) NoteArmedForTest(st State) { u.noteArmed(st) }

// SwapPending reports whether this process swapped its binary and nothing has
// restarted into it: what runs is no longer the program at its path. For a
// process that outlives its serve, as the launcher menu does (backlog B1869):
// a serve started there again is the old version over a recent install marker,
// which its start takes for a failed install and rolls back. Only a rollback
// that landed clears it. A nil updater swapped nothing.
func (u *Updater) SwapPending() bool { return u != nil && u.swapPending.Load() }

// WaitSwap returns once no install or rollback of this updater's is between
// its decision under the marker's lock and its end, so that SwapPending and
// the marker then say what became of it. For the launcher menu too (backlog
// B1869), which would otherwise end the process that puts the old program
// back where the new one is refused its place, or serve over a swap about to
// land. A download is not waited for: nothing is armed yet. An install that
// is refused its place tries for some 25 s at the longest, on Windows, the
// stop of the service included; the disk's own time comes on top. A nil
// updater swaps nothing.
func (u *Updater) WaitSwap() {
	if u == nil {
		return
	}
	u.swapMu.Lock()
	defer u.swapMu.Unlock()
}

// HoldSwapForTest stands in for an install or a rollback that has decided,
// for a test in another package: WaitSwap waits until release is called.
// Production code MUST NOT call it.
func (u *Updater) HoldSwapForTest() (release func()) {
	u.swapMu.Lock()
	return u.swapMu.Unlock
}

// SetSwapPendingForTest sets what SwapPending answers, for a test in another
// package that stands in for an install's swap or for a rollback of it: none
// can be made there (NoteArmedForTest). Production code MUST NOT call it.
func (u *Updater) SetSwapPendingForTest(pending bool) { u.swapPending.Store(pending) }

// ErrUpdateChecksOff means update checks are off (update.checkEnabled,
// backlog B761): the check or the install asked for was refused before
// anything was asked of GitHub, or one under way was stopped as they were
// turned off, and nothing was installed for it. The remedy is the switch.
var ErrUpdateChecksOff = errors.New("update checks are off")

// admission is one check or install admitted while update checks were on:
// the cancel of its context, which the off transition calls (ChecksSwitched),
// and whether it did. The cancel is a plain one, its cause context.Canceled:
// net/http answers a request a cause stopped with the cause itself, not
// context.Canceled, and every caller that tells a stop from a failure
// (ctxerr.WithoutCancellation) asks for the cancellation, so a check the
// switch stopped would be logged and recorded as one that failed.
type admission struct {
	cancel  context.CancelFunc
	stopped atomic.Bool
}

// schedule is what a wait of the poll loop was armed under (backlog B761's
// round 2): the switch's generation (Updater.switchGen) and whether the
// switch was on. Its tick polls only where both still hold (admitScheduled):
// a wait armed while checks were off never polls, though the switch reads on
// by its tick (the settings save publishes the switch before it tells the
// updater, ChecksSwitched), and nor does one armed before a transition, which
// a notification ready beside its tick could otherwise lose the select to.
// Turning checks on so never asks GitHub before the full interval the
// notification rearms.
type schedule struct {
	gen uint64
	on  bool
}

// arm is the schedule a wait armed now is armed under.
func (u *Updater) arm() schedule {
	u.gateMu.Lock()
	defer u.gateMu.Unlock()
	return schedule{gen: u.switchGen, on: u.checksEnabled()}
}

// New builds an Updater. The poller is not started — call Run on it
// from the serveCmd goroutine that owns scanCtx.
func New(opts Options) *Updater {
	repo := opts.RepoOverride
	if repo == "" {
		repo = DefaultRepo
	}
	interval := opts.CheckInterval
	if interval <= 0 {
		interval = DefaultCheckInterval
	}
	if interval < minCheckInterval {
		interval = minCheckInterval
	}
	channel := opts.Channel
	if channel == "" {
		channel = version.Channel
	}
	client := opts.Client
	if client == nil {
		client = NewClient(repo, 10*time.Second)
	} else {
		// Honour caller-injected client, but make sure its repo matches
		// the override so RepoOverride alone is enough to redirect.
		client.repo = repo
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	uptime := opts.Uptime
	if uptime == nil {
		// time.Now carries the monotonic clock, and Since reads it: a
		// clock stepped at boot (a box with no RTC) moves nothing here.
		started := time.Now()
		uptime = func() time.Duration { return time.Since(started) }
	}
	return &Updater{
		repo:               repo,
		interval:           interval,
		channel:            channel,
		client:             client,
		autoInstall:        opts.AutoInstall,
		quietHoursStart:    opts.QuietHoursStart,
		quietHoursEnd:      opts.QuietHoursEnd,
		liveAutoInstall:    opts.LiveAutoInstall,
		liveQuietHours:     opts.LiveQuietHours,
		liveCheckInterval:  opts.LiveCheckInterval,
		rearm:              opts.Rearm,
		autoInstallOpts:    opts.AutoInstallOpts,
		autoInstallRestart: opts.AutoInstallRestart,
		tokenSnapshot:      opts.TokenSnapshot,
		now:                now,
		uptime:             uptime,
		checkEnabled:       opts.CheckEnabled,
		active:             map[*admission]struct{}{},
		wake:               make(chan struct{}, 1),
		after:              time.After,
		status: Status{
			CurrentVersion: version.ServerVersion,
			Channel:        channel,
		},
	}
}

// Run blocks until ctx is cancelled, polling once on entry then once
// per interval. Errors are stored in Status.LastError and logged at
// info level (not stderr-fatal — a transient GitHub outage shouldn't
// noise the operator's terminal).
//
// When auto-install is configured (AutoInstall=true + InstallOptions
// + RestartCallback all wired in Options), every successful poll
// that surfaces an update is followed by `maybeAutoInstall`, which
// honours the quiet-hours window and the sessions tracker. A
// successful auto-install ends with the restart callback firing,
// which terminates the process; service-manager respawn loads the
// new binary. The Phase B `maybeRollbackOnBoot` housekeeping then puts
// the install on probation (or rolls back) on the next start, and the
// start that answers and stays up confirms it (ConfirmInstall; backlog
// B660).
//
// Designed to be invoked as `go updater.Run(scanCtx)` from serveCmd
// alongside the periodic scanner — same lifetime, same cancellation
// semantics.
//
// While update checks are off (backlog B761) the start asks nothing, and
// the timer keeps ticking with no request at all, each tick firing only the
// restart an automatic install deferred after its swap had committed
// (tick). Turned on, the wait starts again at a full interval, asking
// nothing (ChecksSwitched): each wait is armed under a schedule (arm), and
// one armed while checks were off, or before a transition, does not poll at
// its tick (B761's round 2).
func (u *Updater) Run(ctx context.Context) {
	// Initial check on startup so the admin UI has something to show
	// before the first interval elapses. Best-effort; errors are
	// captured in Status.LastError. Admitted only while update checks are
	// on (admit): off, the start asks GitHub nothing.
	//
	// maybeAutoInstall ONLY runs after a successful checkOnce — a
	// failed poll (GitHub down, rate-limited, transient network
	// blip) leaves the previous poll's cached UpdateAvailable=true
	// untouched, so an unconditional call would fire auto-install
	// off stale state. Caught in PR #43 review (CodeRabbit).
	if cctx, a, ok := u.admit(ctx); ok {
		polled := u.checkOnce(cctx)
		u.done(a)
		if polled {
			u.maybeAutoInstall(ctx)
		}
	}

	// A fresh timer per iteration rather than one ticker: a ticker cannot
	// change period, and re-reading the cadence is what makes
	// update.checkIntervalHours hot.
	for {
		sched := u.arm()
		wait := u.after(u.checkInterval())
		select {
		case <-ctx.Done():
			return
		case <-wait:
			u.tick(ctx, sched)
		case <-u.rearm:
			// Cadence changed; re-read it on the next iteration.
			// Deliberately no poll — see Options.Rearm.
		case <-u.wake:
			// Update checks turned on (ChecksSwitched): a full interval
			// from now, and deliberately no poll and no install.
		}
	}
}

// tick is one turn of the poll loop's timer, of a wait armed under sched: a
// check while update checks are on, and the auto-installer after a check that
// answered; while they are off (backlog B761), or where the wait was armed
// while they were off or before a transition since (B761's round 2), no
// request at all, and only the restart an automatic install deferred after
// its swap had committed (finishDeferredRestart). Its gate is its own
// admission (admitScheduled), apart from the start's in Run.
func (u *Updater) tick(ctx context.Context, sched schedule) {
	cctx, a, ok := u.admitScheduled(ctx, sched)
	if !ok {
		u.finishDeferredRestart(ctx)
		return
	}
	polled := u.checkOnce(cctx)
	u.done(a)
	if polled {
		u.maybeAutoInstall(ctx)
	}
}

// checksEnabled is the update check's switch as it answers now
// (Options.CheckEnabled), on where none was given.
func (u *Updater) checksEnabled() bool {
	return u.checkEnabled == nil || u.checkEnabled()
}

// admit admits a check or an install while update checks are on (backlog
// B761): a context of parent's that the switch's off transition cancels,
// marking the admission stopped, and the admission to end with done; ok is
// false, nothing registered and parent handed back, while they are off. The
// switch is read and the admission registered in one hold of gateMu, which
// the off transition takes too, so an admission either comes after an off,
// which it then refuses, or is registered before it, which then stops it.
func (u *Updater) admit(parent context.Context) (context.Context, *admission, bool) {
	u.gateMu.Lock()
	defer u.gateMu.Unlock()
	if !u.checksEnabled() {
		return parent, nil, false
	}
	return u.register(parent)
}

// admitScheduled is admit for the tick of a wait armed under sched (B761's
// round 2): refused too where the wait was armed while update checks were
// off, or a transition has come since its arming, both read in the hold of
// gateMu that ChecksSwitched takes to count one.
func (u *Updater) admitScheduled(parent context.Context, sched schedule) (context.Context, *admission, bool) {
	u.gateMu.Lock()
	defer u.gateMu.Unlock()
	if !sched.on || sched.gen != u.switchGen || !u.checksEnabled() {
		return parent, nil, false
	}
	return u.register(parent)
}

// register registers an admission with a context of its own; gateMu is the
// caller's.
func (u *Updater) register(parent context.Context) (context.Context, *admission, bool) {
	ctx, cancel := context.WithCancel(parent)
	a := &admission{cancel: cancel}
	u.active[a] = struct{}{}
	return ctx, a, true
}

// done ends an admission: no longer the off transition's to stop, and its
// context let go. A refused admission, nil, is nothing to end.
func (u *Updater) done(a *admission) {
	if a == nil {
		return
	}
	u.gateMu.Lock()
	delete(u.active, a)
	u.gateMu.Unlock()
	a.cancel()
}

// commit is an install's decision under the install marker's lock, the
// switch's boundary (backlog B761): true while update checks are on and the
// off transition has not stopped the install, and from then on no off
// transition stops it, so its swap finishes; false, the install to be
// refused, once either has happened.
func (u *Updater) commit(a *admission) bool {
	u.gateMu.Lock()
	defer u.gateMu.Unlock()
	if _, live := u.active[a]; !live || !u.checksEnabled() {
		return false
	}
	delete(u.active, a)
	return true
}

// ChecksSwitched is told that the update check's switch may have changed
// (Options.CheckEnabled, backlog B761): serve's settings save calls it once a
// change of update.checkEnabled is saved and published, and never for a save
// that failed, which changed nothing. Off, it stops every check under way,
// scheduled or "Check now", and every install not yet past its decision
// under the install marker's lock, each through its own context (admit), its
// request ended where it is on the wire; an install past its decision is not
// stopped, and finishes its swap. On, the poll loop's wait starts again at a
// full interval (wake), asking nothing and installing nothing. Either way it
// counts a transition (switchGen), so a wait the loop armed before it polls
// at no tick (schedule, B761's round 2). It reads the switch as it stands,
// so calls in any number and order leave what the switch says.
func (u *Updater) ChecksSwitched() {
	u.gateMu.Lock()
	u.switchGen++
	on := u.checksEnabled()
	if !on {
		for a := range u.active {
			a.stopped.Store(true)
			a.cancel()
			delete(u.active, a)
		}
	}
	u.gateMu.Unlock()
	if on {
		select {
		case u.wake <- struct{}{}:
		default: // buffered 1: a wake already pending covers this one
		}
	}
}

// autoInstallEnabled resolves the auto-install gate, preferring the live
// provider. Read at the top of every poll cycle, so an operator's flip
// binds on the next one without a restart.
func (u *Updater) autoInstallEnabled() bool {
	if u.liveAutoInstall != nil {
		return u.liveAutoInstall()
	}
	return u.autoInstall
}

// quietHours resolves the auto-install window, preferring the live
// provider. Read at the gate rather than at construction.
func (u *Updater) quietHours() (int, int) {
	if u.liveQuietHours != nil {
		return u.liveQuietHours()
	}
	return u.quietHoursStart, u.quietHoursEnd
}

// checkInterval resolves the poll cadence, preferring the live provider
// and applying the same floor/default clamps New() applies to the static
// value — the clamps are the contract, not an artifact of construction,
// so a live value that skipped them could poll GitHub every second.
func (u *Updater) checkInterval() time.Duration {
	d := u.interval
	if u.liveCheckInterval != nil {
		d = u.liveCheckInterval()
	}
	if d <= 0 {
		d = DefaultCheckInterval
	}
	if d < minCheckInterval {
		d = minCheckInterval
	}
	return d
}

// maybeAutoInstall is the auto-install entry point. Returns
// silently when auto-install is disabled, no update is available,
// quiet-hours forbids it, sessions are inflight, or the
// install/restart wiring is missing. On success the restart
// callback is invoked — the process exits and service-manager
// respawns into the new binary. When a previous cycle installed
// but deferred the restart (pendingRestart), the install is NOT
// re-run — only the sessions gate is re-checked.
//
// All conditional gates log at info level (so the operator can
// audit "why didn't auto-install fire") but never escalate to
// stderr; a deferred install is a normal state.
//
// While update checks are off (backlog B761) it begins no install: a check
// that answered just before the switch went off leaves its candidate cached,
// and nothing installs it; only the restart a swap that committed deferred
// fires, as at every tick while they are off (finishDeferredRestart). Install
// asks the switch again, at its start and at its decision under the install
// marker's lock.
func (u *Updater) maybeAutoInstall(ctx context.Context) {
	if !u.checksEnabled() {
		u.finishDeferredRestart(ctx)
		return
	}
	st, ok := u.autoInstallGate()
	if !ok {
		return
	}
	// Pending-restart fast path: a previous cycle already installed
	// the candidate but deferred the restart for active downloads.
	// Don't re-run the whole install (a ~30 MiB re-download + extract
	// + verify per poll cycle) — just wait for sessions to drain,
	// then restart into the binary already on disk.
	if u.pendingRestart.Load() {
		u.restartWhenDrained(ctx)
		return
	}
	// The running install's probation (backlog B660): while the running
	// version awaits its confirmation, the backup beside it is the last
	// version known to run here, and a swap now would replace it with the
	// unconfirmed one. Waits at most twice the window, and only where the
	// crash rollback would put that backup back (ProbationHolds). Asked again
	// under the install marker's lock (decideUnderLock), as the hold is.
	if why := u.probationHolds(u.autoInstallOpts.DataDir, u.autoInstallOpts.BinaryPath, st.CurrentVersion); why != "" {
		u.recordDeferredReason(why)
		logger.Info(autoInstallDeferredMessage, "reason", "the running install awaits its confirmation", "version", st.CurrentVersion)
		return
	}
	// Sessions inflight gate: refuse cleanly. The next poll cycle
	// will try again.
	if n := u.inflightSessions(); n > 0 {
		logger.Info(autoInstallDeferredMessage, "reason", activeDownloadsReason, "inflight", n)
		return
	}

	logger.Info("auto-installing", "from", st.CurrentVersion, "to", st.LatestVersion)
	opts := *u.autoInstallOpts
	opts.Automatic = true
	if _, err := u.Install(ctx, opts); err != nil {
		// Compat-gate refusals are a normal deferred state; the
		// Install path has already populated DeferredReason. Other
		// failures (download, verify, swap) are operator-actionable
		// and stay in the log without polluting the dashboard's
		// held-update card.
		if reason, ok := RefusalReason(err); ok {
			// The candidate refused the settings, or predates their
			// check: the hold is on disk now, and the gate above says it
			// from the next poll; this one says it too.
			if hold := u.heldBack(st.LatestVersion); hold.Version != "" {
				reason = hold.Reason
			}
			u.recordDeferredReason(reason)
			logger.Info(autoInstallDeferredMessage, "err", err)
		} else if errors.Is(err, ErrCompatGateRefused) || errors.Is(err, ErrInstallPendingRestart) ||
			errors.Is(err, ErrUpdateChecksOff) {
			// All three are normal deferred states, not failures.
			//
			// ErrInstallPendingRestart is reachable here BECAUSE intent
			// and state are separate: an operator's manual install sets
			// swapPending (so the guard refuses a repeat) but not
			// pendingRestart (so this path does not take the fast path
			// above and tries an install). Logging that at Error would
			// put a line in the journal every poll cycle for a bridge
			// that is simply waiting to be restarted. ErrUpdateChecksOff
			// is the switch turned off while the install ran, before its
			// decision (backlog B761): nothing was installed.
			logger.Info(autoInstallDeferredMessage, "err", err)
		} else if failure := ctxerr.WithoutCancellation(ctx, err); failure != nil {
			// An install the shutdown stopped is not a failed one: the
			// next poll cycle after the restart tries again.
			logger.Error("auto-install failed", "err", failure)
		}
		return
	}
	// The binary on disk is now the candidate. Mark restart INTENT —
	// here and nowhere else, because it is this path's intent and not a
	// property of the install. Install records the STATE (swapPending),
	// which is what the repeat-install guard reads.
	u.pendingRestart.Store(true)
	// restartWhenDrained re-checks the sessions gate AFTER the
	// install: the download phase can run for many minutes and a
	// stream may have started in the meantime (Install itself only
	// gates at entry, and the auto-installer's opts carry
	// Force=false). Restarting now would kill it — defer to the next
	// poll cycle, which takes the pending-restart fast path above.
	u.restartWhenDrained(ctx)
}

// autoInstallGate is the auto-installer's gates ahead of any install or
// restart, in their order: auto-install on and wired, a candidate cached,
// that candidate not held back, and the quiet hours. It answers the status as
// the last check left it, and whether every gate let it through, saying why
// where one did not. The candidate is read as cached (cached), whatever the
// switch says: the deferred restart a swap that committed leaves runs with
// update checks off (finishDeferredRestart).
func (u *Updater) autoInstallGate() (Status, bool) {
	if !u.autoInstallEnabled() {
		return Status{}, false
	}
	// Reset DeferredReason at the start of each cycle so a stale
	// "would orphan device X" from the previous attempt doesn't
	// linger after X updates or disconnects. The Install path
	// re-sets it on this cycle's gate decision if applicable.
	u.clearDeferredReason()
	if u.autoInstallOpts == nil || u.autoInstallRestart == nil {
		// Defensive: the configuration says auto-install is on but
		// the wiring is incomplete. Likely a programming error in
		// cmd/bridge — log loudly so it's visible.
		logger.Warn("autoInstall=true but install opts/restart callback are missing; skipping")
		return Status{}, false
	}
	st := u.cached()
	if !st.UpdateAvailable || st.LatestVersion == "" {
		return st, false
	}
	// The rejection gate, ahead of every other gate INCLUDING the
	// pending-restart fast path: a rejected release must not be
	// re-installed, and a restart still pending for one must not fire. A
	// release the operator rolled back is held until a newer one; one that
	// refused this bridge's settings, until they change (HeldBack).
	if hold := u.heldBack(st.LatestVersion); hold.Version != "" {
		u.recordDeferredReason(hold.Reason)
		why := "operator rolled this release back"
		if hold.Recorded {
			why = "this release refuses the settings, or predates their check"
		}
		logger.Info(autoInstallDeferredMessage, "reason", why, "version", hold.Version)
		return st, false
	}
	if !u.inAllowedWindow(u.now()) {
		logger.Info(autoInstallDeferredMessage, "reason", "outside quiet-hours window")
		return st, false
	}
	return st, true
}

// finishDeferredRestart fires the restart an automatic install deferred
// once its swap had committed (pendingRestart: a download in flight held it
// back, or the quiet hours), and does nothing else, asking GitHub nothing: a
// tick while update checks are off calls it, and the auto-installer while
// they are off (backlog B761). The restart is the pending-restart fast
// path's, through the auto-installer's own gates (autoInstallGate:
// auto-install on, the version not held back, the quiet hours) and
// restartWhenDrained's (no download in flight, the marker's restamp, a stop).
// Before B761 only that fast path fired it, after a check that answered, so
// with checks off it never would, and the install would sit swapped and
// unrestarted while the windows that run from its marker's time ran out.
func (u *Updater) finishDeferredRestart(ctx context.Context) {
	if !u.pendingRestart.Load() {
		return
	}
	if _, ok := u.autoInstallGate(); !ok {
		return
	}
	u.restartWhenDrained(ctx)
}

// inflightSessions reports the auto-installer session tracker's
// inflight-download count (0 when no tracker is wired). Read ONCE per
// gate so the condition and the log line can't observe different
// values.
func (u *Updater) inflightSessions() int64 {
	if u.autoInstallOpts.Sessions == nil {
		return 0
	}
	return u.autoInstallOpts.Sessions.Inflight()
}

// heldBack reports what holds `candidate` back from the auto-installer
// (HeldBack): a release the operator rolled back, or one that refused this
// bridge's settings or predates their check. The rejection lives in
// update-state.json (State.RejectedVersion) because it has to survive
// the restart the rollback needs to take effect.
//
// Read at the gate rather than cached on the Updater: the gate runs at
// most once per poll interval (6 h by default), so the cost is one tiny
// file read and a digest of the settings, and there is no cache to go
// stale against a hold another process recorded (a `bridge update` whose
// candidate refused the settings, in a process of its own: it has no
// rollback, which is the console's and a start's), or against settings an
// operator just fixed.
func (u *Updater) heldBack(candidate string) Hold {
	if u.autoInstallOpts == nil {
		return Hold{}
	}
	return HeldBack(u.autoInstallOpts.DataDir, u.autoInstallOpts.ConfigPath, candidate)
}

// probationHolds is ProbationHolds over the marker in dataDir, for the
// running version current serving as binaryPath, at this process's uptime:
// why the automatic install waits for the running install's confirmation, ""
// where it does not (backlog B660). A marker that cannot be read holds
// nothing back, as HeldBack's does not.
func (u *Updater) probationHolds(dataDir, binaryPath, current string) string {
	if dataDir == "" {
		return ""
	}
	st, err := LoadState(dataDir)
	if err != nil {
		return ""
	}
	return ProbationHolds(st, current, binaryPath, u.uptime())
}

// rejectionBlocks reports whether an operator rollback of `rejected`
// should hold `candidate` back. Only a STRICTLY NEWER candidate gets
// through — the operator rejected one build, not every future one, and
// a bare string equality would leave the auto-installer re-installing
// vN+1 forever the moment vN+2 published nothing.
//
// Exact-string equality is checked first so the block holds even for a
// rejected version semver can't parse (semverGreater deliberately treats
// an unparseable "current" as v0.0.0, which would otherwise let
// everything through).
func rejectionBlocks(candidate, rejected string) bool {
	if rejected == "" {
		return false
	}
	c, r := normalizeTag(candidate), normalizeTag(rejected)
	if c == r {
		return true
	}
	return !semverGreater(c, r)
}

// restartWhenDrained fires the auto-install restart, or — when
// downloads are inflight — logs and defers to the next poll cycle.
// Shared by the pending-restart fast path and the tail of a fresh
// install; the caller guarantees an install candidate is on disk.
//
// A stop is a stop (backlog B692's round 2): where ctx ends while the
// restamp waits for the install marker's lock, or had ended before its
// take, no restart is requested, which would turn the operator's or the
// service manager's stop into supervision.RestartExitCode and a
// supervisor's restart; the next start finds the install as it is. So
// where it ends while the restamp writes, holding the lock (round 3,
// Codex on round 2): ctx is asked again once the restamp has returned,
// just before the restart is requested. What is left is the few
// statements from that ask to the request.
//
// And no restart is requested while the binary is not at its path (the
// recovery latch, backlog B898): the restart has passed its gates, and may
// have waited for the install marker's lock behind a rollback or a swap that
// left none, which it asks under that lock (refreshInstallAttemptedAt), and
// again just before the request; the process the restart ends is the one
// bridge running, and nothing could start again.
func (u *Updater) restartWhenDrained(ctx context.Context) {
	if n := u.inflightSessions(); n > 0 {
		logger.Info("auto-install restart deferred", "reason", activeDownloadsReason, "inflight", n)
		return
	}
	err := u.refreshInstallAttemptedAt(ctx)
	if err == nil {
		err = ctx.Err()
	}
	if err == nil && u.autoInstallOpts != nil {
		err = binaryLatch(u.autoInstallOpts.BinaryPath)
	}
	var latch *latchError
	switch {
	case errors.As(err, &latch):
		logger.Error("auto-install restart not requested: the bridge would not start again", "err", err)
		return
	case err != nil:
		logger.Info("auto-install restart not requested: the bridge is stopping")
		return
	}
	logger.Info("auto-install complete; restarting to load new binary")
	u.autoInstallRestart()
}

// refreshInstallAttemptedAt re-stamps the pending install marker so the
// boot-time recency window is measured from the RESTART rather than from
// the swap.
//
// A restart deferred for an in-flight download waits a full poll
// interval, and DefaultCheckInterval (6 h) EQUALS recencyWindow — with
// quiet hours configured the next in-window tick can be a day later. The
// windows that run from the marker's time are the rollbacks': the boot
// rollback of a restart that does not come up as the version installed
// (BootInstallFailed) and the early rollback of one whose settings that
// version refuses (EarlyRollback), and a marker stamped at swap time
// would be past both on the very boot it was armed for, the install left
// with no boot-time rollback protection. The boot of the version
// installed confirms it whatever the marker's age (backlog B705); before
// B705 it read such a marker as abandoned too, so InstalledAt was never
// stamped and a ~30 MiB bridge.bak never reclaimed.
//
// Best-effort and narrow: only an "installing" marker is touched, and a
// failure just leaves the pre-existing behaviour. The read and the write
// hold the install marker's lock (backlog B692), so a migrating store open
// or a start's housekeeping cannot record in between and see its record
// written over; where the lock cannot be held (another holder past the
// wait, no lock to give, a failure, a filesystem that keeps none) the marker
// is left as it is and the restart goes on. A stop in the wait, or one
// before an uncontended take, writes nothing and is returned, ctx's error,
// for the caller to request no restart (round 2); so is the recovery
// latch's refusal (binaryLatch, backlog B898), asked once the lock is
// held, before the marker is read, where it orders the restart against a
// rollback or a swap that held the lock first; it returns nothing else.
func (u *Updater) refreshInstallAttemptedAt(ctx context.Context) error {
	if u.autoInstallOpts == nil || u.autoInstallOpts.DataDir == "" {
		return nil
	}
	dir := u.autoInstallOpts.DataDir
	lock, err := lockMarkerForUpdate(ctx, dir, "the install marker was not re-stamped before the restart")
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(err, ctxErr) {
			return err
		}
		logger.Warn("could not refresh the install marker before restarting; a boot that does not come up as the version installed may find it past the rollback's window",
			"err", err)
		return nil
	}
	defer lock.Release()
	if err := binaryLatch(u.autoInstallOpts.BinaryPath); err != nil {
		return err
	}
	st, err := LoadState(dir)
	if err != nil || st.Status != "installing" {
		return nil
	}
	// A marker this updater armed stays its own under its new time (Armed);
	// another process's does not become its own.
	own := u.Armed(st)
	st.AttemptedAt = time.Now().UTC()
	if own {
		u.noteArmed(st)
	}
	save := u.restampSave
	if save == nil {
		save = SaveState
	}
	if err := save(dir, st); err != nil {
		logger.Warn("could not refresh the install marker before restarting; a boot that does not come up as the version installed may find it past the rollback's window",
			"err", err)
	}
	return nil
}

// recordDeferredReason persists a single-line explanation of why
// the most-recent install attempt didn't proceed. Surfaced to the
// admin dashboard via Status.DeferredReason. Reset on every gate
// cycle (clearDeferredReason) so a stale "would orphan iPhone X"
// doesn't linger after the device updates.
func (u *Updater) recordDeferredReason(reason string) {
	u.mu.Lock()
	u.status.DeferredReason = reason
	u.mu.Unlock()
}

// clearDeferredReason wipes any prior deferred-install reason.
// Called when the gate decision changes (install succeeds, no
// candidate, etc.) so the dashboard stops showing stale state.
func (u *Updater) clearDeferredReason() {
	u.mu.Lock()
	u.status.DeferredReason = ""
	u.mu.Unlock()
}

// compatGateReason returns a non-empty string when at least one
// paired token's `LastClientVersion` is strictly below
// `minRequired`. The string is the user-visible "would orphan"
// explanation suitable for admin display + log line. Tokens with
// an empty `LastClientVersion` (older iOS builds that don't send
// X-Client-Version) are skipped — we have no signal to compare
// against, and refusing every install on their behalf would mean
// the gate never opens until they update.
//
// Empty `minRequired` (or "0.0.0") short-circuits with no reason —
// no floor means no orphaning is possible.
//
// Exported for tests; production callers go through Install.
func compatGateReason(minRequired string, tokens []auth.Token) string {
	clean := strings.TrimSpace(minRequired)
	if clean == "" || clean == "0.0.0" {
		return ""
	}
	required := normalizeForSemver(clean)
	if !semver.IsValid(required) {
		// Treat malformed floors as "no floor" rather than
		// blocking every install — the operator can spot the
		// release-meta.json bug from the bridge log without
		// users noticing.
		logger.Warn("compat-gate ignoring malformed MinClientVersion", "value", clean)
		return ""
	}
	var orphans []string
	for _, t := range tokens {
		raw := strings.TrimSpace(t.LastClientVersion)
		if raw == "" {
			continue
		}
		live := normalizeForSemver(raw)
		if !semver.IsValid(live) {
			continue
		}
		if semver.Compare(live, required) < 0 {
			orphans = append(orphans, fmt.Sprintf("%q on %s", t.Name, raw))
		}
	}
	if len(orphans) == 0 {
		return ""
	}
	return fmt.Sprintf("would orphan device(s): %s (requires %s+)",
		strings.Join(orphans, ", "), clean)
}

// normalizeForSemver makes "1.2.3" parseable by golang.org/x/mod/
// semver, which expects a leading lowercase "v". Tolerates an
// existing leading "v" / "V" by normalizing — `semver.IsValid` is
// case-sensitive on the prefix, so "V1.0.0" would otherwise be
// rejected as malformed and the gate would silently skip the
// token (Gemini flagged on PR #47).
func normalizeForSemver(v string) string {
	if len(v) > 0 && (v[0] == 'v' || v[0] == 'V') {
		return "v" + v[1:]
	}
	return "v" + v
}

// inAllowedWindow returns true when the auto-installer is allowed
// to fire at wall-clock `t`. The "quiet hours" config field names
// the period the bridge is *quiet enough* to absorb a restart —
// auto-install runs INSIDE the window, defers OUTSIDE.
//
// Default (start == end) means "any time" — no window restriction.
// Under that semantics, an unset config implicitly allows the
// auto-installer at every poll cycle, matching the principle that
// a missing config field shouldn't surprise-disable behaviour the
// operator explicitly opted into via AutoInstall=true.
func (u *Updater) inAllowedWindow(t time.Time) bool {
	// start == end means "any time" (no window restriction). This covers
	// BOTH the unset-config (0,0) case AND a degenerate operator window
	// like "02:00-02:00" (start == end == 120), which config.ParseQuietHours
	// accepts. Handling it HERE — the updater's policy layer — rather than
	// in inWindow keeps inWindow byte-for-byte in lockstep with
	// config.IsInQuietHours, which deliberately treats a zero-length window
	// as "always outside" (false). The updater's policy is the opposite
	// ("any time"), so the two diverge only at this layer; pre-fix the
	// short-circuit fired only for (0,0), so a non-zero equal window fell
	// through to inWindow(120,120,…) → false and auto-install fired NEVER.
	start, end := u.quietHours()
	if start == end {
		return true
	}
	mod := t.Hour()*60 + t.Minute()
	return inWindow(start, end, mod)
}

// inWindow mirrors config.IsInQuietHours but lives here so the
// updater package doesn't import the config package (one-way
// dependency: cmd/bridge wires config → updater Options, never the
// other direction). The two functions are tested against each
// other to stay in lockstep.
func inWindow(startMin, endMin, now int) bool {
	if startMin == endMin {
		return false
	}
	if startMin < endMin {
		return now >= startMin && now <= endMin
	}
	return now >= startMin || now <= endMin
}

// CheckNow forces a poll outside the regular schedule. Used by the
// admin "Check now" button and `bridge update`. Returns the post-check
// status — same as the next Status() call would return. A poll that failed
// upstream is no error here: the admin UI reads success/failure from the
// returned Status.LastError field.
//
// While update checks are off (backlog B761) it asks GitHub nothing and
// answers ErrUpdateChecksOff, and so it answers a check the switch's off
// transition stopped under way.
func (u *Updater) CheckNow(ctx context.Context) (Status, error) {
	cctx, a, ok := u.admit(ctx)
	if !ok {
		return u.Status(), fmt.Errorf("%w: nothing was asked of GitHub", ErrUpdateChecksOff)
	}
	_ = u.checkOnce(cctx)
	u.done(a)
	if a.stopped.Load() {
		return u.Status(), fmt.Errorf("%w: they were turned off while it asked GitHub, and the check was stopped", ErrUpdateChecksOff)
	}
	return u.Status(), nil
}

// Status returns a copy of the cached status, as it is shown (shown).
// Cheap; safe to call from request handlers.
func (u *Updater) Status() Status {
	return u.shown(u.cached())
}

// cached is the status as the last check left it, whatever the switch says:
// the auto-installer's own read of its candidate, and an install's.
func (u *Updater) cached() Status {
	u.mu.RLock()
	defer u.mu.RUnlock()
	return u.status
}

// shown is st as a caller is shown it (backlog B761): CheckEnabled the
// switch's answer now, and while update checks are off none of what a check
// found, which is not current while nothing checks: no version, no update
// available, no release notes, no deferred reason and no error, LastCheck
// the last check that answered. On again, the last check's answer shows
// again until the next one, as after a check that failed.
func (u *Updater) shown(st Status) Status {
	st.CheckEnabled = u.checksEnabled()
	if !st.CheckEnabled {
		st.LatestVersion, st.UpdateAvailable, st.ReleaseNotesURL = "", false, ""
		st.DeferredReason, st.LastError = "", ""
	}
	return st
}

// checkOnce hits the GitHub Releases API and updates the cached
// status. Splits into a separate method so Run / CheckNow share one
// definition of "what does a poll do".
//
// Returns true on a successful poll, false otherwise. Run uses the
// bool to gate maybeAutoInstall — a failed poll leaves the cached
// UpdateAvailable from a prior successful poll untouched, and we
// must not auto-install off that stale state.
func (u *Updater) checkOnce(ctx context.Context) bool {
	rel, err := u.client.LatestRelease(ctx)
	now := time.Now().UTC()

	u.mu.Lock()
	defer u.mu.Unlock()

	if err != nil {
		// A poll that was STOPPED says nothing about GitHub. Shutdown
		// cancels Run's context, "Check now" polls on the admin
		// request's, which the client can leave, and the update check's
		// switch turned off stops either through the check's own context
		// (admit, backlog B761). The status keeps what the last poll that
		// answered found, and nothing is logged. It is still not a
		// successful poll, so no auto-install runs off it.
		failure := ctxerr.WithoutCancellation(ctx, err)
		if failure == nil {
			return false
		}
		u.status.LastError = failure.Error()
		// Don't reset LastCheck — a transient failure shouldn't make the
		// admin UI claim "haven't checked in days". Operators reading
		// the UI care about the last *successful* poll.
		//
		// "Definitely no candidate" sentinels (`ErrNoReleasesPublished`)
		// must also CLEAR the cached version-availability fields. The
		// dashboard template branches on `UpdateAvailable` first, then
		// `LatestVersion`, then `LastError` — a stale "update available"
		// state from a previous successful poll would mask the
		// "check failed" badge once the repo is wiped or made private.
		// Transient errors (rate limit, network blip) leave the cached
		// state alone so the operator still sees the last good answer
		// while the bridge retries (Qodo bot review on PR #89).
		if errors.Is(failure, ErrNoReleasesPublished) {
			u.status.LatestVersion = ""
			u.status.UpdateAvailable = false
			u.status.ReleaseNotesURL = ""
		}
		logger.Error("poll", "repo", u.repo, "err", failure)
		return false
	}

	latest := normalizeTag(rel.TagName)
	current := normalizeTag(u.status.CurrentVersion)
	avail := semverGreater(latest, current)

	u.status.LatestVersion = latest
	u.status.UpdateAvailable = avail
	u.status.ReleaseNotesURL = rel.HTMLURL
	u.status.LastCheck = now
	u.status.LastError = ""
	return true
}

// normalizeTag strips a leading "v" from a release tag so semver
// compares against the bare numeric form. GitHub release tags
// conventionally carry the "v" prefix; version.ServerVersion does not.
func normalizeTag(s string) string {
	return strings.TrimPrefix(strings.TrimSpace(s), "v")
}

// describeSuffixRE matches the tail `git describe --tags --always --dirty`
// appends to the nearest tag: `-<commits ahead>-g<abbrev sha>`, optionally
// followed by `-dirty`. Anchored at the end and specific about its shape so
// a genuine pre-release (`0.2.0-rc.1`, `0.2.0-beta1`) is left alone — those
// MUST keep pre-release ordering, where they sort BELOW their release.
var describeSuffixRE = regexp.MustCompile(`-(\d+)-g([0-9a-fA-F]+)(-dirty)?$`)

// dirtySuffix is the other shape describe emits: an exact tag on a dirty
// tree, `v0.1.9-dirty`, with no commit count.
const dirtySuffix = "-dirty"

// normalizeDescribe rewrites a `git describe` version string so it compares
// as a DESCENDANT of its tag rather than a pre-release of it.
//
// This is the whole fix for the downgrade bug. `make build` stamps
// ServerVersion from `git describe --tags --always --dirty`, so a build 65
// commits past v0.1.9 reports `0.1.9-65-g8b092ad`. Semver reads a hyphenated
// suffix as a PRE-RELEASE, and a pre-release sorts BELOW its release — so
// `0.1.9 > 0.1.9-65-g8b092ad` is true under the spec, and the updater
// correctly-but-uselessly concluded that the tag was an upgrade. It armed
// Install, and with auto-install on it would have reverted every edge build
// to the last tag on the next poll.
//
// The commits-ahead and sha are BUILD METADATA, not a pre-release: they
// identify which build of 0.1.9-and-then-some this is, and semver ignores
// build metadata when ordering. So `0.1.9+65.g8b092ad` compares EQUAL to
// `0.1.9` — no update offered, which is right — while `0.1.10` still
// compares greater, so a genuine release still lands. Both halves matter;
// a fix that only suppressed the downgrade would also suppress real updates.
//
// Returns the input unchanged when it carries no describe suffix, so this is
// a no-op on every release tag and every hand-written pre-release.
func normalizeDescribe(v string) string {
	if m := describeSuffixRE.FindStringSubmatch(v); m != nil {
		base := v[:len(v)-len(m[0])]
		meta := m[1] + ".g" + m[2]
		if m[3] != "" {
			meta += ".dirty"
		}
		return appendBuildMeta(base, meta)
	}
	if base, ok := strings.CutSuffix(v, dirtySuffix); ok {
		return appendBuildMeta(base, "dirty")
	}
	return v
}

// appendBuildMeta attaches build metadata to a version that may already
// carry some.
//
// Semver permits exactly ONE "+", so a tag that itself carries build
// metadata — `v0.1.9+ci.1`, which `git describe` extends to
// `v0.1.9+ci.1-65-g8b092ad` — must have the commits-ahead appended with a
// "." to the existing metadata rather than a second "+".
//
// Getting this wrong is not cosmetic: `v0.1.9+ci.1+65.g8b092ad` fails
// semver.IsValid, `current` falls back to the v0.0.0 floor, and the tag is
// reported as an upgrade — reinstating the exact downgrade this whole
// function exists to prevent, for that one input shape. Verified against
// golang.org/x/mod: the double-plus form is rejected, the dotted form is
// accepted. (CodeRabbit on PR #797.)
func appendBuildMeta(base, meta string) string {
	if strings.Contains(base, "+") {
		return base + "." + meta
	}
	return base + "+" + meta
}

// semverGreater returns true if latest > current under semver ordering.
// Both inputs are bare (no "v" prefix); we re-add the "v" because
// golang.org/x/mod/semver insists on it. Invalid `latest` returns false
// — a malformed remote tag isn't comparable.
//
// Both sides pass through normalizeDescribe first so a build that is a
// descendant of a tag is never treated as older than it; see that
// function for why that is the load-bearing part. The transform is a
// no-op on anything that isn't a `git describe` string, so applying it
// symmetrically costs nothing and avoids an asymmetry a future caller
// would have to remember.
//
// **Invalid `current` is treated as the floor (`v0.0.0`)** so that
// non-semver dev/CI builds — `make build` artefacts stamped with a
// bare git short-SHA on a tagless or shallow clone, or the `dev`
// fallback — still surface a real release as an available update. The
// previous "any invalid → false" rule meant operators running such a
// build couldn't see updates at all (Qodo bot review on PR #89).
func semverGreater(latest, current string) bool {
	lv := "v" + normalizeDescribe(latest)
	if !semver.IsValid(lv) {
		return false
	}
	cv := "v" + normalizeDescribe(current)
	if !semver.IsValid(cv) {
		// Treat a non-semver current as the lowest possible version so
		// any valid release is reported as an upgrade candidate. The
		// admin UI then renders "update available" with the real
		// `latest` tag — operators see a route forward without having
		// to first rebuild against a tagged ref.
		cv = "v0.0.0"
	}
	return semver.Compare(lv, cv) > 0
}
