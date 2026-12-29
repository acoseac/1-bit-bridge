package main

import (
	"cmp"
	"context"
	cryptotls "crypto/tls"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/admin"
	servertailscale "github.com/acoseac/1-bit-bridge/internal/tailscale"
	servertls "github.com/acoseac/1-bit-bridge/internal/tls"
)

// tailscaleStderrFormat is the operator-visible stderr line the
// tailscale auto-pilot emits on an error edge during a refresh (a check
// that misses as the one before it did prints none: see record).
// `(%s)` carries the trigger label, `%s\n` the error message.
const tailscaleStderrFormat = "tailscale (%s): %s\n"

// When the bridge asks the host's Tailscale, and how long one call may take.
const (
	// tailscaleDailyCheck is the wait after a settled answer (record says which
	// those are). A certificate is renewed from two weeks before it ends
	// (servertailscale.FreshnessThreshold), so one check a day leaves many tries
	// at it, and a mint that was refused isn't asked for sooner either: mints
	// have a quota.
	tailscaleDailyCheck = 24 * time.Hour
	// tailscaleFirstRetry is the wait after the first check that got no usable
	// answer. Most often the bridge was up before Tailscale was, and 30 seconds
	// later a boot is over. Each further miss doubles the wait.
	tailscaleFirstRetry = 30 * time.Second
	// tailscaleMaxRetry is where the doubling ends. A check is one short local
	// process, and once Tailscale is back a phone away from home waits at most
	// this long for the bridge.
	tailscaleMaxRetry = 15 * time.Minute
	// tailscaleDetectLimit ends a `tailscale status` that hangs, as one can while
	// the daemon starts. One goroutine makes every scheduled check, so without a
	// limit that call would be the last one it makes.
	tailscaleDetectLimit = 30 * time.Second
	// tailscaleMintLimit does the same for `tailscale cert`, which waits for
	// Let's Encrypt and may take minutes.
	tailscaleMintLimit = 10 * time.Minute
)

// tailscaleStatus is the snapshot the admin tile reads. Threaded
// through `*tailscaleAutoPilot` so a single struct owns "everything
// the admin handler needs to render the tile" — keeps the admin
// package free of Tailscale wire-format reasoning.
//
// All fields are copies; the snapshot is immutable once returned.
// Refresh is via `autoPilot.Snapshot()` on every admin GET.
//
// Optional time fields are pointers (Qodo on PR #102): a non-pointer
// `time.Time` with `json:",omitempty"` still serialises the zero
// value `"0001-01-01T00:00:00Z"` because `omitempty` doesn't recognise
// time-zero. Pointers honour `omitempty` correctly. Matches the
// `tokenRow.ExpiresAt *time.Time` precedent in [internal/admin].
type tailscaleStatus struct {
	CLIAvailable      bool       `json:"cliAvailable"`
	NodeName          string     `json:"nodeName,omitempty"`
	MagicDNSName      string     `json:"magicDNSName,omitempty"`
	HTTPSCertsEnabled bool       `json:"httpsCertsEnabled"`
	CertPresent       bool       `json:"certPresent"`
	CertNotAfter      *time.Time `json:"certNotAfter,omitempty"`
	CertPath          string     `json:"certPath,omitempty"`
	// MagicDNSURL is the operator-facing bridge URL on the magic-DNS
	// endpoint, including the configured listen port (NOT hard-coded
	// :7788 — operators using `cfg.ListenAddress: :8443` need the
	// right URL for manual recovery flows, CodeRabbit on PR #102).
	// Empty when MagicDNSName is empty or the listen port can't be
	// resolved.
	MagicDNSURL string     `json:"magicDNSURL,omitempty"`
	LastError   string     `json:"lastError,omitempty"`
	LastChecked *time.Time `json:"lastChecked,omitempty"`

	// TailscaleIPs are the local node's tailnet IPs as strings,
	// copied from `tailscale.NodeInfo.TailscaleIPs` per cli detect.
	// Plumbed through to `admin.TailscaleStatus.TailscaleIPs` so the
	// api layer's `reachableEndpoints` can advertise them in
	// `/v1/health.endpoints` (PR refactor/cli-mode-advertise-via-provider).
	// Empty when MagicDNS is off or detection failed.
	TailscaleIPs []string `json:"tailscaleIPs,omitempty"`
}

// tailscaleCLI is the auto-pilot's view of the host's Tailscale CLI:
// the two calls detectAndMint makes. Production uses hostTailscaleCLI,
// which is internal/tailscale. The boot tests hand runServe a fake
// through serveOpts, which is how the shutdown join is driven on a host
// with no tailscaled.
type tailscaleCLI interface {
	Detect(ctx context.Context) (servertailscale.NodeInfo, error)
	MintCert(ctx context.Context, binary, magicDNS, certPath, keyPath string) error
}

// hostTailscaleCLI is the real CLI, via internal/tailscale.
type hostTailscaleCLI struct{}

func (hostTailscaleCLI) Detect(ctx context.Context) (servertailscale.NodeInfo, error) {
	return servertailscale.Detect(ctx)
}

func (hostTailscaleCLI) MintCert(ctx context.Context, binary, magicDNS, certPath, keyPath string) error {
	return servertailscale.MintCert(ctx, binary, magicDNS, certPath, keyPath)
}

// tailscaleAutoPilot owns the auto-mint + auto-renew lifecycle and
// surfaces the status snapshot for the admin tile. One instance per
// `bridge serve` process; threadsafe — admin handlers read via
// Snapshot, one goroutine (runRenewer) makes every scheduled check, and
// RefreshNow makes the button's on its caller's goroutine, so two checks
// may overlap.
type tailscaleAutoPilot struct {
	dataDir     string
	listenAddr  string
	certManager *servertls.Manager
	cli         tailscaleCLI
	stdout      io.Writer
	stderr      io.Writer

	// minMintInterval rate-limits operator-triggered "Re-mint now"
	// clicks so a panic-clicker can't hammer Let's Encrypt's quotas.
	// 30s is plenty for an LE cert mint (Tailscale serves a cached
	// response within a couple of seconds when the node is fresh).
	// It holds for one name: a new one clears lastMintAttempt.
	minMintInterval time.Duration

	// cancelLocal is the cancel function for the per-auto-pilot
	// context derived from the caller's Start ctx. Start replaces
	// the bare `ctx` propagation with a child ctx so Disable() can
	// stop ONLY the auto-pilot's goroutine (the scheduled checks)
	// without affecting the shared scanCtx that drives the rest of
	// the periodic workers. PR 4 hot-reload from the admin Settings
	// `tailscale.mode: disabled` patch fires Disable while this
	// auto-pilot runs, whatever mode was saved before it.
	cancelLocal context.CancelFunc

	// disabled is the monotonic post-Disable gate. detectAndMint
	// checks it at every cert-publish + snapshot-store site so an
	// in-flight detection started before Disable() can't re-publish
	// the LE cert + MagicDNS suffix after the operator turned
	// Tailscale off (CodeRabbit Major race on PR #294).
	//
	// **Monotonic**: false→true only. Disable() sets it; no caller
	// resets it back to false because re-enabling Tailscale at
	// runtime is RestartRequired (the auto-pilot + listener
	// composition need a clean boot). A future hot-reload of the
	// disabled→cli|tsnet path would need a fresh auto-pilot
	// instance anyway, so the flag's monotonicity is correct in
	// the PR 4 + future scope.
	disabled atomic.Bool

	mu              sync.Mutex
	lastMintAttempt time.Time
	lastSnapshot    atomic.Pointer[tailscaleStatus]
	// What the last answer left behind, written under mu by record and, for a
	// mint cut off, by mintSoon: retryWait is the wait before the next check
	// while Tailscale gives no usable answer (0 is the daily check), and
	// loggedMiss the last line logged in the present row of misses ("" is
	// none).
	retryWait  time.Duration
	loggedMiss string
	// latestName is the name in the latest complete answer, written under mu. A
	// pass that got another name has been overtaken and changes nothing more
	// (detectAndMint). A miss leaves it alone.
	latestName string
	// rearm tells the loop, in the middle of its wait, that a click changed
	// retryWait. One token is enough: the loop reads the wait anew.
	rearm chan struct{}
}

// newTailscaleAutoPilot wires the auto-pilot against an existing
// cert manager. Caller is responsible for kicking the goroutine
// (Start). Construction is free — actual work happens on Start.
//
// `listenAddr` is `cfg.ListenAddress` ("[host]:port" form). Used
// to compose the operator-facing magic-DNS URL with the right port
// for the admin tile's "iOS clients reach the bridge over Tailscale
// at <url>" hint.
//
// A nil cli is the host's CLI. stdout and stderr are serve's own
// streams, so every line the auto-pilot prints lands where the rest of
// serve's output does.
func newTailscaleAutoPilot(dataDir, listenAddr string, mgr *servertls.Manager, cli tailscaleCLI, stdout, stderr io.Writer) *tailscaleAutoPilot {
	if cli == nil {
		cli = hostTailscaleCLI{}
	}
	return &tailscaleAutoPilot{
		dataDir:         dataDir,
		listenAddr:      listenAddr,
		certManager:     mgr,
		cli:             cli,
		stdout:          stdout,
		stderr:          stderr,
		minMintInterval: 30 * time.Second,
		rearm:           make(chan struct{}, 1),
	}
}

// magicDNSURL composes the operator-facing bridge URL on the
// configured listen port for the given magic-DNS hostname. Returns
// "" when the listen address can't be parsed (test paths with
// `:0` mode fall through; the admin tile renders "—" then).
func (a *tailscaleAutoPilot) magicDNSURL(magicDNS string) string {
	if magicDNS == "" {
		return ""
	}
	_, port, err := net.SplitHostPort(a.listenAddr)
	if err != nil || port == "" || port == "0" {
		return ""
	}
	return "https://" + magicDNS + ":" + port
}

// Start kicks the goroutine that makes the first detect+mint pass and
// every scheduled one after it, and returns at once. It honours ctx.Done
// so SIGINT clears it out cleanly alongside the rest of the periodic
// workers.
//
// It is joined on wg, which runServe waits on, grace-bounded, before
// it returns. It WRITES: the mint's `tailscale cert` puts the LE pair
// in <dataDir>/tls. Launched bare, a mint still running at shutdown
// finished after runServe had returned (in 23 of 36 instrumented runs,
// by up to 9 ms), and on a host running tailscaled a boot test's
// cleanup then found <dataDir>/tls not empty. The cancel only asks the
// CLI to stop, and internal/tailscale's group kill can miss a process
// forked at that instant; the wait is what makes runServe's return mean
// that it has stopped.
//
// PR 4: derives a child ctx so Disable() can cancel ONLY the
// auto-pilot's goroutine without affecting the caller's
// shared scanCtx. The child ctx is also cancelled when the
// parent fires (SIGINT path stays correct).
func (a *tailscaleAutoPilot) Start(ctx context.Context, wg *sync.WaitGroup) {
	childCtx, cancel := context.WithCancel(ctx)
	a.mu.Lock()
	a.cancelLocal = cancel
	a.mu.Unlock()
	wg.Add(1)
	go func() {
		defer wg.Done()
		a.runRenewer(childCtx)
	}()
}

// Disable cancels the per-auto-pilot child ctx (stopping the
// goroutine of the scheduled checks) and clears the Tailscale cert +
// MagicDNS suffix from the certManager so the SNI switcher no
// longer routes traffic through the LE cert. Idempotent — calling
// twice is a cheap pair of no-ops.
//
// Used by the admin Settings hot-reload path: a saved change of
// tailscale.mode to disabled, while this auto-pilot runs (the
// built-in node of tsnet mode has no such stop and runs until the
// restart). Restart-into-cli|tsnet is NOT
// the inverse — it requires a fresh `bridge serve` start because
// the listener composition + provider wiring need a clean boot.
func (a *tailscaleAutoPilot) Disable() {
	// Set the gate AND clear certManager UNDER a.mu, atomically. Each
	// detectAndMint re-injection guards its certManager write with the
	// same lock + a disabled re-check, so serializing them here closes the
	// TOCTOU where a concurrent detection observed disabled=false and then
	// landed its cert write after this clear (Gemini on PR #480). The gate
	// is still set before cancel() (which runs after the unlock), so a
	// detection already past the ctx check still sees disabled=true.
	// CodeRabbit Major on PR #294 established the gate-before-clear intent;
	// this makes it lock-atomic. certManager.SetX are lock-free atomics,
	// so holding a.mu across them can't create a lock-ordering cycle.
	a.mu.Lock()
	a.disabled.Store(true)
	cancel := a.cancelLocal
	a.cancelLocal = nil
	if a.certManager != nil {
		a.certManager.SetTailscaleCert(nil)
		a.certManager.SetMagicDNSSuffix("")
	}
	a.mu.Unlock()
	// Cancel OUTSIDE the lock — ctx cancellation can run downstream
	// callbacks, and we never hold a.mu across arbitrary work.
	if cancel != nil {
		cancel()
	}
	// Reset the snapshot so the admin tile reflects "disabled"
	// instead of stale last-seen state.
	a.lastSnapshot.Store(&tailscaleStatus{
		CLIAvailable: false,
		LastError:    "Tailscale integration disabled by operator (Settings → Networking → tailscale.mode)",
	})
}

// runRenewer makes every scheduled check: one at once, on this goroutine so
// that a slow Tailscale CLI or a slow mint doesn't hold up `bridge serve`'s
// listen step, and then one after each wait nextWait gives. The daily one
// mints again once the pair on disk is within the freshness threshold. A
// check that follows a miss is labelled "retry" in the log.
func (a *tailscaleAutoPilot) runRenewer(ctx context.Context) {
	runSweepLoop[struct{}](ctx, nil, 0, a.nextWait, nil, a.rearm, func(boot bool) {
		trigger := "renew"
		if boot {
			trigger = "startup"
		} else if a.nextWait() != tailscaleDailyCheck {
			trigger = "retry"
		}
		a.detectAndMint(ctx, trigger)
	})
}

// nextWait is how long runRenewer waits before its next check.
func (a *tailscaleAutoPilot) nextWait() time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	return cmp.Or(a.retryWait, tailscaleDailyCheck)
}

// record keeps what one check came to, and with it when Tailscale is asked
// next. A miss is an answer nobody can use: the call failed, or the program
// is there and gave no name yet, as while Tailscale starts. After a miss the
// loop asks again within minutes. Everything else is settled and waits for
// the daily check: a complete answer, whatever its mint does afterwards, and
// a host with no Tailscale on it.
//
// detectAndMint calls it where it knows the answer, never at the end of the
// pass, because a click and a scheduled check may overlap. The last answer
// then decides, not the last pass to end: a click that misses while a
// scheduled mint runs is not hidden by that mint's success. The daily wait
// must also never begin beside what an older miss left. So a miss takes the
// name away and publishes its snapshot before it is recorded, and a complete
// answer sets its name and its pair from disk once more in here, in one step
// with the wait, and publishes afterwards.
//
// Only the loop's own misses lengthen the wait. A click changes it by turning
// settled into a miss or a miss into settled, and then wakes the loop.
//
// line is what a miss logs ("" for nothing), suffix is empty for all but a
// complete answer, and pair is nil unless this check read one from disk that is
// valid for the name (servesName). record reports whether the caller has a line
// to print: a miss's own, where it differs from the last one logged or came
// from a click, or that the name is back, where a row of misses with a logged
// line has ended. After Disable it keeps nothing and answers no.
func (a *tailscaleAutoPilot) record(trigger string, missed bool, line, suffix string, pair *cryptotls.Certificate) (say bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return !a.disabled.Load() && a.recordLocked(trigger, missed, line, suffix, pair)
}

// recordLocked is record for a caller that holds mu and has asked, in the same
// step, whether its pass still counts.
func (a *tailscaleAutoPilot) recordLocked(trigger string, missed bool, line, suffix string, pair *cryptotls.Certificate) (say bool) {
	a.certManager.SetMagicDNSSuffix(suffix)
	if pair != nil {
		a.certManager.SetTailscaleCert(pair)
	}
	click := trigger == "admin"
	if line != "" || !missed {
		say = line != a.loggedMiss || (click && missed)
		a.loggedMiss = line
	}
	was := a.retryWait
	if !missed {
		a.retryWait = 0
	} else if was == 0 || !click {
		a.retryWait = min(max(2*was, tailscaleFirstRetry), tailscaleMaxRetry)
	}
	if click && a.retryWait != was {
		a.wakeLoop()
	}
	return say
}

// mintSoon puts the first short wait back after a mint that was cut off: the
// client of a click went away, and record had settled the answer for a day
// before that mint began. The loop then makes one that no browser can cancel. A
// short wait that a newer miss has set stays as it is. The caller holds mu and
// has asked, in the same step, whether its pass still counts.
func (a *tailscaleAutoPilot) mintSoon() {
	if a.retryWait == 0 {
		a.retryWait = tailscaleFirstRetry
		a.wakeLoop()
	}
}

// wakeLoop tells the loop to read its wait anew.
func (a *tailscaleAutoPilot) wakeLoop() {
	select {
	case a.rearm <- struct{}{}:
	default:
	}
}

// servesName reports whether pair can answer for name now. A Tailscale
// certificate counts only while it can. After a rename in Tailscale the one on
// disk, and the one in memory, still names the old address, and every client
// refuses it at the new one.
//
// VerifyHostname is the check a client makes, wildcards and letter case
// included. The end is compared with the clock, as servertls.Manager.Get does,
// and not with the start of the pass, which a mint can leave ten minutes behind.
// The day the certificate starts is left out on purpose: a small computer
// without a clock of its own starts in the past, and a good pair must not be
// thrown away for that.
func servesName(pair *cryptotls.Certificate, name string) bool {
	return pair != nil && pair.Leaf != nil && pair.Leaf.VerifyHostname(name) == nil && !time.Now().After(pair.Leaf.NotAfter)
}

// detectAndMint is the unified "look at the world, mint if needed,
// publish snapshot" routine called from the scheduled checks
// (runRenewer) and the admin "Re-mint now" path. The trigger string
// lands in the log so operators can tell which path produced a given
// line.
//
// Returns the resulting snapshot so the admin Re-mint handler can
// reply with the post-action state synchronously.
func (a *tailscaleAutoPilot) detectAndMint(ctx context.Context, trigger string) tailscaleStatus {
	// Disable gate: short-circuit BEFORE touching the certManager
	// or running any IO. Defense in depth against a detection
	// started just before Disable() that would otherwise re-
	// install the LE cert + MagicDNS suffix after the operator
	// turned Tailscale off (CodeRabbit Major race on PR #294).
	// The publish() helper has a matching gate so a slow code
	// path can't slip a stale snapshot in either.
	if a.disabled.Load() {
		return a.Snapshot()
	}
	now := time.Now().UTC()
	snap := tailscaleStatus{LastChecked: &now}

	// passCancelled below asks the pass's own context: this one has always
	// ended by then.
	detectCtx, cancel := context.WithTimeout(ctx, tailscaleDetectLimit)
	info, err := a.cli.Detect(detectCtx)
	cancel()
	if err != nil {
		if passCancelled(ctx) {
			return a.Snapshot()
		}
		snap.CLIAvailable = info.CLIAvailable
		snap.LastError = info.LastError
		// Detect-side failure is "we don't know what state we're in" —
		// safer to clear cached LE state than to keep serving a
		// possibly-stale LE cert under a since-rotated SNI suffix.
		a.certManager.SetMagicDNSSuffix("")
		a.certManager.SetTailscaleCert(nil)
		a.publish(snap)
		if line := fmt.Sprintf("detect failed: %v", err); a.record(trigger, true, line, "", nil) {
			fmt.Fprintf(a.stderr, tailscaleStderrFormat, trigger, line)
		}
		return snap
	}
	snap.CLIAvailable = info.CLIAvailable
	snap.NodeName = info.NodeName
	snap.MagicDNSName = info.MagicDNSName
	snap.MagicDNSURL = a.magicDNSURL(info.MagicDNSName)
	snap.TailscaleIPs = append([]string(nil), info.TailscaleIPs...)
	if !info.CLIAvailable {
		// Tailscale uninstalled / removed from PATH between bridge
		// startup and this tick. Without clearing, the SNI switcher
		// would keep serving a previously-installed LE cert against
		// a now-orphaned suffix (CodeRabbit on PR #102).
		a.certManager.SetMagicDNSSuffix("")
		a.certManager.SetTailscaleCert(nil)
		snap.LastError = info.LastError
		a.publish(snap)
		a.record(trigger, false, "", "", nil) // no name is back, so nothing to print
		return snap
	}
	// Treat empty TailnetSuffix as the canonical "MagicDNS off" state
	// regardless of whether MagicDNSName happens to be set (Qodo on
	// PR #102 — defensive synthesis in Detect could in theory leave
	// a name without a suffix; the SNI switcher needs the suffix to
	// classify connections, so an empty suffix means "fall through to
	// self-signed for everything"). Equivalent to the
	// !info.CLIAvailable branch from a routing-state perspective, but
	// not for the schedule: Tailscale gives the same answer while it is
	// still starting, so this one is a miss.
	if info.TailnetSuffix == "" || info.MagicDNSName == "" {
		a.certManager.SetMagicDNSSuffix("")
		a.certManager.SetTailscaleCert(nil)
		snap.LastError = info.LastError
		if snap.LastError == "" {
			snap.LastError = "no MagicDNS name detected"
		}
		a.publish(snap)
		a.record(trigger, true, "", "", nil) // a miss that logs nothing
		return snap
	}

	// Re-check the disable gate and inject UNDER a.mu so a concurrent
	// operator Disable() — which now sets the gate AND clears certManager
	// under the same lock — can't be clobbered by this re-injection. The
	// top-of-function gate narrowed the window; holding a.mu across the
	// check+write pair closes the residual TOCTOU (Gemini on PR #480).
	// a.mu is held ONLY across check+write, never across the slow
	// Detect()/MintCert IO.
	//
	// Hand the suffix to the SNI switcher even before we know the LE
	// cert's status — that way Get() can already classify SNI without
	// waiting on the mint. If MintCert ultimately fails, Get falls
	// through to self-signed for that SNI (= pre-PR behaviour).
	//
	// Before the suffix, a certificate in memory that can't answer for this
	// name goes. A renamed machine keeps its tailnet and so its suffix, and the
	// old certificate would go on answering for the new name through every early
	// return below and a mint that is refused.
	//
	// A name that differs from the last one is published at once, with no
	// certificate yet. The snapshot before it would have the bridge give out the
	// dead name for as long as the mint takes, or until the next check after a
	// mint that was cut off. The first name of all replaces none and waits for
	// the pass's end.
	a.mu.Lock()
	if a.disabled.Load() {
		a.mu.Unlock()
		return a.Snapshot()
	}
	if !servesName(a.certManager.TailscaleCert(), info.MagicDNSName) {
		a.certManager.SetTailscaleCert(nil)
	}
	a.certManager.SetMagicDNSSuffix(info.TailnetSuffix)
	if a.latestName != "" && a.latestName != info.MagicDNSName {
		a.publish(snap)
		a.lastMintAttempt = time.Time{}
	}
	a.latestName = info.MagicDNSName
	a.mu.Unlock()

	// A mint takes minutes, and a click or the next check may get another name
	// meanwhile. This pass has then been overtaken and changes nothing more, as
	// after Disable. The caller of overtaken holds a.mu, and step asks it and
	// makes its change under one lock, so nothing can come between the two.
	overtaken := func() bool { return a.disabled.Load() || a.latestName != info.MagicDNSName }
	step := func(change func()) (made bool) {
		a.mu.Lock()
		defer a.mu.Unlock()
		if made = !overtaken(); made {
			change()
		}
		return made
	}
	// settled records the complete answer with the usable pair it found on disk.
	settled := func(pair *cryptotls.Certificate) {
		var isBack bool
		step(func() { isBack = a.recordLocked(trigger, false, "", info.TailnetSuffix, pair) })
		if isBack {
			fmt.Fprintf(a.stdout, "tailscale (%s): %s is back\n", trigger, info.MagicDNSName)
		}
	}
	certPath, keyPath := servertailscale.LECertPaths(a.dataDir)
	snap.CertPath = certPath
	if err := servertailscale.EnsureCertDir(a.dataDir); err != nil {
		settled(nil)
		snap.LastError = fmt.Sprintf("create %s/tls: %v", a.dataDir, err)
		if !step(func() { a.publish(snap) }) {
			return a.Snapshot()
		}
		fmt.Fprintf(a.stderr, tailscaleStderrFormat, trigger, snap.LastError)
		return snap
	}

	// Install the on-disk cert FIRST however near its end it is (Qodo on
	// PR #102 reliability concern). Pre-fix: if the cert was within
	// the renewal window AND a subsequent mint failed, the manager
	// was left with no LE cert at all — magic-DNS handshakes fell
	// through to self-signed, breaking ATS for iOS clients even
	// though we had a still-unexpired cert on disk. Now: install
	// what we have so connections keep working, then attempt re-mint
	// to refresh; if mint succeeds we swap to the new cert below,
	// otherwise the existing one keeps serving until the next daily
	// check. Skip-mint short-circuit only kicks in when the cert is
	// outside the renewal window.
	//
	// Only a pair that is valid for this name counts. The files keep their
	// names through a rename (servertailscale.LECertPaths), so afterwards they
	// hold the old name's. Such a pair, or one that has ended, is treated as
	// none: not installed, not reported, not handed to settled, and no reason
	// to skip the mint, which overwrites it.
	existing, err := servertls.LoadTailscaleCertFromDisk(certPath, keyPath)
	if err != nil || !servesName(existing, info.MagicDNSName) {
		existing = nil
	} else {
		a.mu.Lock()
		if overtaken() { // Disable() or another name may have landed during the load
			a.mu.Unlock()
			return a.Snapshot()
		}
		a.certManager.SetTailscaleCert(existing)
		a.mu.Unlock()
		snap.CertPresent = true
		expiry := existing.Leaf.NotAfter
		snap.CertNotAfter = &expiry
		snap.HTTPSCertsEnabled = true
		if time.Until(existing.Leaf.NotAfter) > servertailscale.FreshnessThreshold {
			settled(existing)
			if !step(func() { a.publish(snap) }) {
				return a.Snapshot()
			}
			// Cert is fresh enough to skip the mint, but still
			// warn if we're under the 30-day window (cert is in
			// the 14d-30d zone). Tailscale's auto-renew should
			// refresh well before this point — a persistent
			// warning means the renewer's stuck.
			//
			// Uses `now` (captured at the function head) for a
			// consistent time reference across this detection
			// pass, and includes `trigger` in the prefix so the
			// log line matches the other stderr messages in this
			// function. Gemini medium on PR #250.
			if msg := warnLECertExpiringSoon(info.MagicDNSName, existing.Leaf.NotAfter, now); msg != "" {
				fmt.Fprintf(a.stderr, tailscaleStderrFormat, trigger, msg)
			}
			return snap
		}
	}

	// No usable cert, or one within the renewal window — mint a fresh one.
	a.mu.Lock()
	if overtaken() || (time.Since(a.lastMintAttempt) < a.minMintInterval && trigger == "admin") {
		// Operator-triggered re-clicks within the rate-limit window —
		// silently no-op and re-publish the existing snapshot. The
		// admin handler will see the unchanged state and render the
		// "minting…" affordance accordingly. A pass that has been
		// overtaken asks for no mint either.
		defer a.mu.Unlock()
		if last := a.lastSnapshot.Load(); last != nil {
			return *last
		}
		a.publish(snap)
		return snap
	}
	a.lastMintAttempt = time.Now()
	a.mu.Unlock()
	settled(existing)

	mintCtx, cancel := context.WithTimeout(ctx, tailscaleMintLimit)
	defer cancel()
	if err := a.cli.MintCert(mintCtx, info.BinaryPath, info.MagicDNSName, certPath, keyPath); err != nil {
		if passCancelled(ctx) {
			step(a.mintSoon)
			return a.Snapshot()
		}
		switch {
		case errors.Is(err, servertailscale.ErrHTTPSCertsDisabled):
			snap.LastError = "HTTPS Certificates not enabled in tailnet — visit https://login.tailscale.com/admin/dns and toggle on"
		case errors.Is(err, servertailscale.ErrPermission):
			snap.LastError = err.Error()
		default:
			snap.LastError = err.Error()
		}
		if !step(func() { a.publish(snap) }) {
			return a.Snapshot()
		}
		fmt.Fprintf(a.stderr, "tailscale (%s): mint failed: %s\n", trigger, snap.LastError)
		return snap
	}

	// The minted pair answers the same question before it is installed. One for
	// another name goes the way of one that can't be read: an error, and an older
	// pair that is still valid keeps serving.
	loaded, err := servertls.LoadTailscaleCertFromDisk(certPath, keyPath)
	if err == nil && !servesName(loaded, info.MagicDNSName) {
		err = fmt.Errorf("not valid for %s now", info.MagicDNSName)
	}
	if err != nil {
		snap.LastError = fmt.Sprintf("load freshly-minted cert: %v", err)
		if !step(func() { a.publish(snap) }) {
			return a.Snapshot()
		}
		fmt.Fprintf(a.stderr, tailscaleStderrFormat, trigger, snap.LastError)
		return snap
	}
	a.mu.Lock()
	if overtaken() { // Disable() or another name may have landed during the slow MintCert
		a.mu.Unlock()
		return a.Snapshot()
	}
	a.certManager.SetTailscaleCert(loaded)
	snap.CertPresent = true
	snap.HTTPSCertsEnabled = true
	expiryStr := "unknown"
	if loaded.Leaf != nil {
		expiry := loaded.Leaf.NotAfter
		snap.CertNotAfter = &expiry
		expiryStr = expiry.Format("2006-01-02")
	}
	a.publish(snap)
	a.mu.Unlock()
	fmt.Fprintf(a.stdout, "tailscale (%s): minted LE cert for %s, expires %s\n",
		trigger, info.MagicDNSName, expiryStr)
	// A freshly-minted LE cert should be ~90 days from expiry. If
	// we're already under 30 days remaining, Tailscale's control
	// plane / LE pipeline is having trouble — surface the diagnostic
	// rather than letting it expire silently. Same wording surface
	// as the existing-cert path above; uses `now` + `trigger`
	// prefix for consistency.
	if loaded.Leaf != nil {
		if msg := warnLECertExpiringSoon(info.MagicDNSName, loaded.Leaf.NotAfter, now); msg != "" {
			fmt.Fprintf(a.stderr, tailscaleStderrFormat, trigger, msg)
		}
	}
	return snap
}

// passCancelled reports whether a CLI call's error came from the pass
// being CANCELLED rather than from the call failing. It is consulted on
// the two error paths only. Three things cancel a pass and none is a
// failure: shutdown, Disable(), and an admin client that went away
// mid-"Re-mint now" (RefreshNow runs on the request's context). A call
// stopped that way returns the latest snapshot. It logs no failure,
// publishes nothing (a new name was published before its mint began), and
// above all does not unload an LE cert that is still valid for the name
// Tailscale gives. The Detect error branch unloads any, so a
// cancelled `tailscale status` used to leave every *.ts.net client on
// the self-signed cert until a later pass succeeded, up to a day later
// on the renewer. Since serve now waits for this pass, its shutdown-time
// "mint failed: context canceled" would otherwise reach the journal too.
//
// A call that COMPLETED is not second-guessed. exec reports success only
// when the process finished on its own (a kill it sent turns the result
// into ctx.Err()), so the answer, MagicDNS off or a fresh pair on disk,
// is true whatever the context did afterwards, and the pass applies it.
// Checking again after a success would discard exactly what "Re-mint
// now" asked for; TestACompletedTailscaleCallIsAppliedAfterACancel pins
// that.
//
// Cancelled, not merely done: a pass that ran out of time failed, and
// is reported like any other failure.
func passCancelled(ctx context.Context) bool {
	return errors.Is(ctx.Err(), context.Canceled)
}

// warnLECertExpiringSoon returns the operator-facing warning string
// when a Tailscale LE cert is within 30 days of expiry — typically
// signalling renewal-loop or tailnet-misconfig trouble since Tailscale
// auto-renews well before that window. Returns "" when the cert is
// comfortably fresh OR the input is zero (no cert known).
//
// Pure helper so `TestWarnLECertExpiringSoon` can pin the thresholding
// without spinning up a real autopilot. The 30-day threshold mirrors
// `bridge cert info`'s manual diagnostic (cmd/bridge/cert.go:105-106)
// so operators see the same signal regardless of which surface they
// look at.
func warnLECertExpiringSoon(magicDNS string, notAfter, now time.Time) string {
	if notAfter.IsZero() {
		return ""
	}
	remaining := notAfter.Sub(now)
	if remaining > 30*24*time.Hour {
		return ""
	}
	if remaining < 0 {
		// Report elapsed time as "expired N days past" rather than a
		// negative "expires in -3 days". Round UP so a cert expired less
		// than a day ago reads "1 day past", not "0 days past" — integer
		// truncation on -remaining/24h floored every sub-day expiry to 0.
		daysOver := int(math.Ceil(float64(-remaining) / float64(24*time.Hour)))
		return fmt.Sprintf("WARNING: tailscale LE cert for %s has EXPIRED (%d days past). "+
			"Auto-renew appears stuck — run `bridge tailscale status` and check the admin DNS page.",
			magicDNS, daysOver)
	}
	daysLeft := int(remaining / (24 * time.Hour))
	return fmt.Sprintf("WARNING: tailscale LE cert for %s expires in %d days. "+
		"Auto-renew should refresh inside this window; if the warning persists, "+
		"run `bridge tailscale status` and check the admin DNS page.",
		magicDNS, daysLeft)
}

// Snapshot returns the latest tile state. Cheap (atomic load) so the
// admin handler can call it on every GET without coordinating with
// the renewer.
func (a *tailscaleAutoPilot) Snapshot() tailscaleStatus {
	if s := a.lastSnapshot.Load(); s != nil {
		return *s
	}
	return tailscaleStatus{}
}

// RefreshNow is the entry point for the admin "Re-mint now" button.
// Forces a detect+mint pass and returns the resulting snapshot.
// Rate-limited via minMintInterval inside detectAndMint to absorb
// double-clicks before they reach `tailscale cert` and the LE quota.
func (a *tailscaleAutoPilot) RefreshNow(ctx context.Context) tailscaleStatus {
	return a.detectAndMint(ctx, "admin")
}

func (a *tailscaleAutoPilot) publish(snap tailscaleStatus) {
	// Disable gate: refuse stale publishes from in-flight
	// detections that started before Disable(). The detectAndMint
	// entrypoint already short-circuits, but cert-publish sites
	// in the middle of the function aren't on a single linear
	// path; this belt-and-braces check ensures any future detect
	// branch that calls publish without re-checking the gate
	// stays correct (CodeRabbit Major on PR #294).
	if a.disabled.Load() {
		return
	}
	a.lastSnapshot.Store(&snap)
}

// tailscaleAdminAdapter is the bridge between the cmd/bridge auto-pilot
// (which knows about exec.Cmd, file paths, and timer goroutines) and the
// internal/admin TailscaleProvider interface (which is purely wire-shape +
// Status()/RefreshNow() reads). Keeping the adapter in cmd/bridge means
// internal/admin doesn't import internal/tailscale or this file's types,
// so admin tests don't need to spin up the auto-pilot.
//
// Translates between the local `tailscaleStatus` and admin's
// `TailscaleStatus` field-by-field. They're field-identical today; the
// adapter exists so a future divergence (admin adds/removes a field) is
// localised here instead of needing to touch the auto-pilot itself.
type tailscaleAdminAdapter struct {
	auto *tailscaleAutoPilot
}

func (a tailscaleAdminAdapter) Status() admin.TailscaleStatus {
	return toAdminStatus(a.auto.Snapshot())
}

func (a tailscaleAdminAdapter) RefreshNow(ctx context.Context) admin.TailscaleStatus {
	return toAdminStatus(a.auto.RefreshNow(ctx))
}

func toAdminStatus(s tailscaleStatus) admin.TailscaleStatus {
	return admin.TailscaleStatus{
		CLIAvailable:      s.CLIAvailable,
		NodeName:          s.NodeName,
		MagicDNSName:      s.MagicDNSName,
		HTTPSCertsEnabled: s.HTTPSCertsEnabled,
		CertPresent:       s.CertPresent,
		CertNotAfter:      s.CertNotAfter,
		CertPath:          s.CertPath,
		MagicDNSURL:       s.MagicDNSURL,
		LastError:         s.LastError,
		LastChecked:       s.LastChecked,
		// BackendState stays empty in cli mode — cli-mode "is the LE
		// cert ready?" gates on CertPresent, not BackendState. The
		// tsnet-mode admin source populates BackendState from the
		// embedded `ipnstate.Status.BackendState`.
		TailscaleIPs: append([]string(nil), s.TailscaleIPs...),
	}
}
