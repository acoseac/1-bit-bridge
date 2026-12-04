package main

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/acoseac/1-bit-bridge/internal/alsactl"
	"github.com/acoseac/1-bit-bridge/internal/backup"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/dlna"
	"github.com/acoseac/1-bit-bridge/internal/logging"
	"github.com/acoseac/1-bit-bridge/internal/player/binding"
	"github.com/acoseac/1-bit-bridge/internal/player/dsdstate"
	"github.com/acoseac/1-bit-bridge/internal/player/engine"
	"github.com/acoseac/1-bit-bridge/internal/player/hotplug"
	"github.com/acoseac/1-bit-bridge/internal/player/library"
	"github.com/acoseac/1-bit-bridge/internal/player/openhome"
	"github.com/acoseac/1-bit-bridge/internal/player/playback"
)

// The player's files in the data directory, beside its identity
// (config.PlayerUUIDFile): the engine's queue file and its ID and token
// reservation (engine.Config.QueuePath, ReservePath). bridge output play
// keeps its own elsewhere, and never here.
const (
	playerQueueFile       = "player-queue.json"
	playerReservationFile = engine.ReservationFileName
)

// The bounds of the player's stop: the engine's shutdown, its release
// (engine.ReleaseTimeout) and its flush with room for both, as bridge output
// play waits for it, and then the backend's goroutines (playback.Backend.Wait);
// and the build of the library's index ahead of the first lookup
// (warmLibrary), stopped first and waited for last: it looks at its context
// every 256 rows it reads, and the read's query ends with that context.
const (
	playerEngineStopBound  = engine.ReleaseTimeout + 5*time.Second
	playerBackendWaitBound = 5 * time.Second
	playerWarmStopBound    = 2 * time.Second
)

// reasonBindingChanged is the output's reason, to the engine, while the
// live config binds another DAC than the one the player started with.
const reasonBindingChanged = "binding_changed"

// playerDetailBytes bounds the detail a line of the player's carries.
const playerDetailBytes = 256

// playerLog is where serve's player logs: the player component, as the
// engine and the backend do.
var playerLog = logging.Component("player")

// servePlayerPlan is serve's decision about its player, made once, at boot,
// from the boot snapshot of the config: a change of output.player while
// serve runs applies when serve next starts.
type servePlayerPlan struct {
	start bool
	// off is why the player does not start: "" when it starts, and when it
	// is simply off (output.player.enabled is not true).
	off string
	// told is an off reason the config's Validate has logged already:
	// config.PlayerEnabled's, which Load runs (logPlayerOff).
	told bool
	// openhome is a player that starts its OpenHome surface with it
	// (output.player.openhome, B470 PR 5a2a); openhomeOff is why the opt-in
	// is on and nothing of it starts, for a player that is simply off,
	// which boot says once.
	openhome    bool
	openhomeOff string
	// lists is a player GET /v1/outputs lists, as its element of kind
	// bridge, whenever the player has an identity (B470 PR 5b): one this
	// config enables (config.PlayerEnabled) with serve holding its data
	// directory's lock, under which alone the identity file is this serve's
	// player's. refused is the word for a plan that lists the player and
	// does not start it: refusedNotConfigured or refusedConfigInvalid.
	lists   bool
	refused string
}

// The words of a plan that lists the player and does not start it
// (servePlayerPlan.refused), as GET /v1/outputs gives them for its reason.
const (
	// refusedNotConfigured is no DAC bound: the binding is not configured.
	refusedNotConfigured = string(binding.StateNotConfigured)
	// refusedConfigInvalid is a pause release the engine does not take.
	refusedConfigInvalid = "config_invalid"
)

// planServePlayer decides whether serve starts its player: only when every
// gate holds, each refusal a reason. The player runs on this config
// (config.PlayerEnabled: enabled, a block that reads and is valid, Linux,
// not public); a DAC is bound (output.player.device), which PlayerEnabled
// does not ask; serve holds its data directory's lock, under which alone
// the player's identity and IDs are made (lockHeld); and the pause release
// is one the engine takes, 1 s to 10 min, of the config's 1 s to an hour.
// A player that starts starts its OpenHome surface too when
// output.player.openhome is on (B470 PR 5a2a); with the opt-in on and the
// player simply off, nothing of the surface starts, and boot says so once.
// The plan says too whether GET /v1/outputs lists the player (lists, B470
// PR 5b): enabled on this config with the lock held, whether or not it
// starts. goos is the host ("" is this one). It reads nothing but the
// config.
func planServePlayer(cfg *config.Config, goos string, lockHeld bool) servePlayerPlan {
	if goos == "" {
		goos = runtime.GOOS
	}
	player := cfg.Output.Player
	on, why := cfg.PlayerEnabled(goos)
	switch {
	case why != nil:
		return servePlayerPlan{off: why.Error(), told: true}
	case !on && player.OpenHome:
		return servePlayerPlan{openhomeOff: "output.player.openhome is on and the player is off (output.player.enabled is not true): " +
			"nothing of the OpenHome surface starts, no listener and no goroutine"}
	case !on:
		return servePlayerPlan{}
	case !player.Device.Configured():
		plan := servePlayerPlan{off: "output.player.device binds no DAC: bridge output dac bind <card> --binding serial|uniqueModel|port binds one, and the player starts when bridge serve next starts"}
		if lockHeld {
			plan.lists, plan.refused = true, refusedNotConfigured
		}
		return plan
	case !lockHeld:
		return servePlayerPlan{off: "serve holds no lock on its data directory (it said why above), and the player's identity and its IDs are made only under that lock"}
	}
	if r := player.PauseRelease(); r < playMinPauseRelease || r > playMaxPauseRelease {
		return servePlayerPlan{off: fmt.Sprintf("output.player.pauseReleaseSeconds is outside the %d to %d seconds the player's engine takes (the config takes up to an hour): set it to %d or less, and the player starts when bridge serve next starts",
			int(playMinPauseRelease/time.Second), int(playMaxPauseRelease/time.Second), int(playMaxPauseRelease/time.Second)),
			lists: true, refused: refusedConfigInvalid}
	}
	return servePlayerPlan{start: true, openhome: player.OpenHome, lists: true}
}

// servePlayerWiring is what serve hands its player.
type servePlayerWiring struct {
	// Cfg is the boot snapshot of the config: what the player runs on until
	// serve next starts.
	Cfg *config.Config
	// Hold is serve's hold on its data directory's lock, which the player
	// shares while anything it started may still write there.
	Hold *dataDirHold
	// Store and Paths are the library index and the live path resolver the
	// player's resolver reads (internal/player/library).
	Store library.Store
	Paths library.Paths
	// Feed is the hotplug watcher's (startPlayerHotplug), which the output
	// reports are made from.
	Feed *hotplug.Feed
	// Live reads the live config's player block as the watcher does
	// (livePlayerSettings, the OpenHome port clash judged on Cfg), and
	// Changed is the holder's channel closed at its next change: the player
	// follows them itself, so the engine hears at once that the live config
	// turned it off or names another DAC, whatever the watcher's readings of
	// the box do. Nil Live is a config that never changes.
	Live    func() hotplug.Settings
	Changed func() <-chan struct{}
	// Trees are what the binding locator reads; the zero value is hostTrees.
	Trees outputTrees
	// Backend builds the backend; nil is playback.New. A boot test passes a
	// stand-in: no test opens a PCM node.
	Backend func(playback.Config) (playBackend, error)
	// Boot, when set, is told the player as serve decides it, before
	// anything of it starts.
	Boot func(*bridgePlayer)
	// Seams are a boot test's hold on the player; nil in production.
	Seams *servePlayerSeams
	// Bounds are the stop's bounds; the zero value is production's.
	Bounds servePlayerBounds
	// OpenHome is a boot test's hold on the player's OpenHome surface; the
	// zero value is production's.
	OpenHome openhomeWiring
	// SSDP is the one subsystem shared with the MediaServer, even with DLNA off.
	SSDP *dlna.SSDPSubsystem
	// Hosts are the hosts and ports an OpenHome Insert's Uri may name
	// (newPlayerHosts, B470 PR 5a4); nil names none, so the surface takes
	// no Insert.
	Hosts openhome.Hosts
}

// servePlayerSeams are where a boot test holds serve's player between two
// of its steps, or makes a step panic. Each runs on the goroutine that
// reaches it.
type servePlayerSeams struct {
	// reports runs before each output report reaches the engine.
	reports func(engine.OutputReport)
	// opens runs as the resolver opens a reference (library.Seams.Opens).
	opens func(engine.Reference)
	// runs runs on the goroutine that runs the engine, before its Run: a
	// panic there is one inside Run, which never reaches Run's shutdown.
	runs func()
	// engineConfig changes the engine's config before engine.New: a boot
	// test's way to have New refuse the player's storage.
	engineConfig func(*engine.Config)
	// store wraps the library index the player's resolver reads: a boot
	// test's hold on the index's build ahead of the first lookup.
	store func(library.Store) library.Store
	// migrates runs before each step of the DSD state's migration, on the
	// supervisor, with the player's context, which its stop ends, and the DAC
	// the step is for (nil for the start's): a boot test's hold on it
	// (playerDSD.migrate).
	migrates func(context.Context, *dsdstate.Bound)
	// dsdPolicy changes the effective DSD policy the backend is built with
	// (dsdPolicyFor) before the backend is: a boot test's way to read the
	// card's controls through a reader of its own, since no test opens a
	// control node.
	dsdPolicy func(*playback.DSDPolicy)
}

// servePlayerBounds are the stop's bounds: how long it waits for the
// engine's Run to return, and then for the backend's goroutines; what the
// OpenHome surface's own stop takes at most, which comes first; and how long
// it waits, last, for the library index's build ahead of the first lookup.
type servePlayerBounds struct {
	engine, backend, surface, discovery, warm time.Duration
}

// orProduction is b, or production's bounds where b sets none.
func (b servePlayerBounds) orProduction() servePlayerBounds {
	if b.engine <= 0 {
		b.engine = playerEngineStopBound
	}
	if b.backend <= 0 {
		b.backend = playerBackendWaitBound
	}
	if b.surface <= 0 {
		b.surface = openhome.DefaultLimits.StopBound()
	}
	if b.discovery <= 0 {
		b.discovery = openhome.DiscoveryStopBound
	}
	if b.warm <= 0 {
		b.warm = playerWarmStopBound
	}
	return b
}

// bridgePlayer is serve's player: the engine (internal/player/engine), the
// backend (internal/player/playback) over the library's resolver
// (internal/player/library) and the bound DAC, and the output reports made
// from the hotplug watcher's snapshots. It starts on a goroutine of its
// own, its supervisor, so serve's library serving never waits on the
// player's storage, and every fault stays inside it.
type bridgePlayer struct {
	plan   servePlayerPlan
	bounds servePlayerBounds
	hold   *dataDirHold
	seams  *servePlayerSeams
	// device is the binding the player started with.
	device config.PlayerDevice
	// Immutable wiring for the outputs view, independent of the supervisor.
	feed  *hotplug.Feed
	trees outputTrees

	// cancel ends the player; nil when it never started.
	cancel context.CancelFunc
	// ready is closed once the player runs, or once it has failed to;
	// done once its supervisor has returned; settled once nothing it
	// started runs, its share of the data directory's lock let go: never,
	// for an engine whose Run a panic ended (settle).
	ready, done, settled chan struct{}
	readyOnce            sync.Once

	// Set before ready closes: the engine and the backend that run and the
	// identity they run (GET /v1/outputs reads it once ready, B470 PR 5b),
	// the library resolver the backend opens through, whose index the
	// console's Player page names the track heard by (B601), or why the
	// player did not start past its plan.
	eng    *engine.Engine
	be     playBackend
	res    *library.Resolver
	id     string
	failed string

	// The supervisor's alone: the engine as it runs, the live config it
	// follows, what it tells the engine of the output, the OpenHome surface,
	// when the opt-in starts it, the player's DSD state with the migration of
	// the legacy keys (B728 B6), and the console's test tone's gate (B601).
	run     *playerRun
	live    func() hotplug.Settings
	changed func() <-chan struct{}
	out     playerOutput
	surface *openhome.Surface
	dsd     *playerDSD
	gate    toneGate

	mu            sync.Mutex
	closing       bool
	discoveryStop context.Context
	stopped       time.Duration // how long its stop took, once it has

	// closedFacts is what the shutdown found of the engine it closed, under
	// mu, and closedKnown is closed once it is set (B634): the console's
	// barrier counts a closed engine silent only on those facts. One
	// bridgePlayer runs one engine run, so they are set once.
	closedFacts playerClosedFacts
	closedKnown chan struct{}
}

// playerClosedFacts is what the player's shutdown found of the engine it
// closed: the four facts on which alone a closed engine is silent (B634).
// Ended is Run returned within its bound; Panicked is a Run a panic ended,
// whose sessions the backend was asked to let go (releaseAll), ReleaseErr
// that release's answer; DeviceHeld is the backend's wait that gave up with
// a goroutine of the device's still running; Unconfirmed is the engine's
// last snapshot holding a release never confirmed.
type playerClosedFacts struct {
	Ended, Panicked bool
	ReleaseErr      error
	DeviceHeld      bool
	Unconfirmed     bool
}

// Silent reports whether no session of the closed engine can hold the
// device: Run returned within its bound, a panic's release of every session
// answered without error, no goroutine of the device's runs, and no release
// is unconfirmed.
func (f playerClosedFacts) Silent() bool {
	return f.Ended && (!f.Panicked || f.ReleaseErr == nil) && !f.DeviceHeld && !f.Unconfirmed
}

// closedEngine is what the shutdown found of the engine it closed, false
// until it has.
func (p *bridgePlayer) closedEngine() (playerClosedFacts, bool) {
	if p.closedKnown == nil || !signalled(p.closedKnown) {
		return playerClosedFacts{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closedFacts, true
}

// noteClosed keeps f, once.
func (p *bridgePlayer) noteClosed(f playerClosedFacts) {
	if p.closedKnown == nil || signalled(p.closedKnown) {
		return
	}
	p.mu.Lock()
	p.closedFacts = f
	p.mu.Unlock()
	close(p.closedKnown)
}

// playerRun is the engine as it runs: its Run, ended by stop and over once
// done is closed, and the feed it is reported from.
type playerRun struct {
	eng  *engine.Engine
	be   playBackend
	done chan struct{}
	stop context.CancelFunc
	sub  *hotplug.Subscription
	// calls is what the supervisor's calls to the engine run on: it ends with
	// serve's stop and with the goroutine that runs the engine, so an engine
	// whose Run a panic ended, whose owner answers nothing, never holds the
	// supervisor in a call.
	calls context.Context
	// panicked is a Run a panic ended, set before done closes.
	panicked bool
	// stopWarm ends the build of the library's index ahead of the first
	// lookup, and warmed is closed once that build's goroutine has returned
	// (warmLibrary); both nil when no build was started.
	stopWarm context.CancelFunc
	warmed   chan struct{}
}

// startServePlayer starts the player plan allows, on a goroutine of its
// own, and returns at once; for a plan that refuses it, it logs why (but a
// reason Validate has logged) and starts nothing: no goroutine, no file.
// The caller defers stop.
func startServePlayer(plan servePlayerPlan, w servePlayerWiring) *bridgePlayer {
	p := &bridgePlayer{plan: plan, bounds: w.Bounds.orProduction(), hold: w.Hold, seams: w.Seams,
		feed: w.Feed, trees: w.Trees.or(hostTrees),
		ready: make(chan struct{}), done: make(chan struct{}), settled: make(chan struct{}), closedKnown: make(chan struct{})}
	if !plan.start {
		if plan.off != "" && !plan.told {
			playerLog.Warn("player: not started", "reason", plan.off)
		}
		if plan.openhomeOff != "" {
			playerLog.Warn("player: the OpenHome surface does not start", "reason", plan.openhomeOff)
		}
		p.markReady()
		close(p.done)
		close(p.settled)
		if w.Boot != nil {
			w.Boot(p)
		}
		return p
	}
	p.device = w.Cfg.Output.Player.Device
	p.live, p.changed = w.Live, w.Changed
	if p.live == nil {
		boot := hotplug.Settings{Enabled: true, Device: p.device}
		p.live = func() hotplug.Settings { return boot }
	}
	if p.changed == nil {
		p.changed = func() <-chan struct{} { return nil }
	}
	p.out = playerOutput{rep: &hotplug.Reporter{}, boot: p.device}
	w.Hold.acquire()
	ctx, cancel := context.WithCancel(context.Background())
	p.cancel = cancel
	if w.Boot != nil {
		w.Boot(p)
	}
	go p.supervise(ctx, w)
	return p
}

// markReady closes ready, once.
func (p *bridgePlayer) markReady() { p.readyOnce.Do(func() { close(p.ready) }) }

// stop is serve's teardown of the player: it closes the console's test tones
// first (closeTones, B601; serve closed them as its stop began, and the
// supervisor's shutdown closes them again, for an engine that stopped on its
// own), then ends the player and waits for its
// supervisor, which stops the OpenHome surface first, then the engine and
// joins it, and then the backend, each within its bound, before serve's
// watcher and store close (the caller's defer order). A player whose start or whose state storage is
// stalled past the bounds is abandoned, said so, and keeps its share of the
// data directory's lock until it ends; one whose engine's Run a panic ended
// keeps it until the process exits (settle).
func (p *bridgePlayer) stop() {
	if p.cancel == nil {
		return
	}
	p.closeTones()
	p.refuseOpenHome(context.Background())
	p.cancel()
	bound := p.bounds.discovery + p.bounds.surface + p.bounds.engine + p.bounds.backend + p.bounds.warm + time.Second
	t := time.NewTimer(bound)
	defer t.Stop()
	select {
	case <-p.done:
	case <-t.C:
		playerLog.Warn("player: did not stop within its bound: its start or its state storage is stalled; it is abandoned and ends with the process, and serve keeps its data directory's lock until then",
			"bound", bound)
	}
}

// closeTones closes the console's test tones for good (CloseTones, B601): the
// one that plays ends with serve_stopping, and none is counted from then on.
// Serve calls it as its stop begins, on a goroutine nothing orders, and before
// its console's requests end (B1033); stop and the supervisor's shutdown call it
// again first; any goroutine may, any number of times. The backend is set before
// ready closes, and a player not ready yet has admitted no tone, since the
// console's view asks only a player that runs.
func (p *bridgePlayer) closeTones() {
	if p.cancel == nil || !signalled(p.ready) {
		return
	}
	if tb := tonesOf(p.be); tb != nil {
		tb.CloseTones()
	}
}

// supervise runs the player: it starts it, reports the output to it and
// logs what it does until ctx ends, and then stops it. A panic anywhere in
// it is recovered and logged, and the player stops.
func (p *bridgePlayer) supervise(ctx context.Context, w servePlayerWiring) {
	defer func() {
		if r := recover(); r != nil {
			logPlayerPanic("the player's supervisor", r)
		}
		p.markReady()
		if p.run != nil {
			p.shutdown()
		}
		// done closes last, so a caller that sees it sees what settle
		// did: the lock's share let go, or why it is kept.
		p.settle()
		close(p.done)
	}()
	if !p.start(ctx, w) {
		return
	}
	p.watch(ctx)
}

// fail records why the player did not start past its plan, logs it, and
// marks it ready.
func (p *bridgePlayer) fail(why string) bool {
	p.failed = why
	playerLog.Warn("player: not started", "reason", why)
	p.markReady()
	return false
}

// start opens the player's DSD state and migrates the legacy keys' part of
// the bridge's into it (playerDSD), makes the player's identity under the
// data directory's lock, builds the resolver, the backend and the engine,
// and runs the engine; it reports whether the player runs. A stop during the
// migration ends the start there, a requested stop, the player never run. A
// migration that is not saved, or a state that does not read, stops nothing:
// the player starts all the same. A player refused once its identity is made
// leaves none this start made: the engine is what refuses storage it cannot
// keep IDs on (an overlay that does not outlive a reboot, a directory that
// cannot be synced), where an identity made now would outlive the refusal.
func (p *bridgePlayer) start(ctx context.Context, w servePlayerWiring) bool {
	cfg, player := w.Cfg, w.Cfg.Output.Player
	if w.Feed == nil {
		return p.fail("serve started no hotplug watcher for the player")
	}
	// A stop begun before the supervisor ran ends the start here: the state's
	// open writes when it finds a damaged file, and nothing of the player's is
	// written once its stop has begun.
	if ctx.Err() != nil {
		p.markReady()
		return false
	}
	p.dsd = openPlayerDSD(cfg.DataDir, player, w.Trees.or(hostTrees), p.seams)
	_ = p.dsd.migrate(ctx, nil, nil)
	if ctx.Err() != nil {
		p.markReady()
		return false
	}
	id, made, err := backup.EnsurePlayerUUID(cfg.DataDir)
	if err != nil {
		return p.fail("the player's identity: " + err.Error())
	}
	refuse := func(why string) bool {
		if made {
			if err := config.ForgetPlayerUUID(cfg.DataDir, id); err != nil {
				playerLog.Warn("player: the identity this start made, for a player that does not start, could not be removed", "err", err)
			}
		}
		return p.fail(why)
	}
	var seams *library.Seams
	if p.seams != nil && p.seams.opens != nil {
		seams = &library.Seams{Opens: p.seams.opens}
	}
	store := w.Store
	if p.seams != nil && p.seams.store != nil {
		store = p.seams.store(store)
	}
	res, err := library.New(library.Config{Store: store, Paths: w.Paths, Seams: seams})
	if err != nil {
		return refuse(err.Error())
	}
	newBackend := w.Backend
	if newBackend == nil {
		newBackend = newServePlayerBackend
	}
	// DSD plays by the effective policy (B728 B7): no approval record is read
	// here, and no Authorization is given.
	dsd := dsdPolicyFor(p.dsd, w.Feed, player.Device, w.Trees.or(hostTrees), alsactl.Reader{})
	if p.seams != nil && p.seams.dsdPolicy != nil {
		p.seams.dsdPolicy(dsd)
	}
	be, err := newBackend(playback.Config{
		Resolver: res,
		DSD:      dsd,
		Locator:  playback.BindingLocator{Device: player.Device, Observer: w.Trees.or(hostTrees).observer()},
		Notify:   p.note,
	})
	if err != nil {
		return refuse("the player's backend: " + err.Error())
	}
	ecfg := engine.Config{
		PlayerUUID:   id,
		Backend:      be,
		QueuePath:    filepath.Join(cfg.DataDir, playerQueueFile),
		ReservePath:  filepath.Join(cfg.DataDir, playerReservationFile),
		DataDir:      cfg.DataDir,
		PauseRelease: player.PauseRelease(),
	}
	if p.seams != nil && p.seams.engineConfig != nil {
		p.seams.engineConfig(&ecfg)
	}
	eng, err := engine.New(ecfg)
	if err != nil {
		return refuse(err.Error())
	}
	if made {
		playerLog.Info("player: made the player's identity", "uuid", id)
	}
	if ctx.Err() != nil {
		// Serve stopped while the player started: the engine never runs, and
		// an engine that never ran holds nothing.
		p.markReady()
		return false
	}
	runCtx, stopRun := context.WithCancel(context.Background())
	calls, endCalls := context.WithCancel(ctx)
	run := &playerRun{eng: eng, be: be, done: make(chan struct{}), stop: stopRun, sub: w.Feed.Subscribe(), calls: calls}
	p.run = run
	go func() {
		defer close(run.done)
		defer endCalls()
		defer func() {
			if r := recover(); r != nil {
				run.panicked = true
				logPlayerPanic("the player's engine", r)
			}
		}()
		if p.seams != nil && p.seams.runs != nil {
			p.seams.runs()
		}
		_ = eng.Run(runCtx)
	}()
	p.eng, p.be, p.res, p.id = eng, be, res, id
	playerLog.Info("player: started", "uuid", id, "entries", eng.Snapshot().Len(), "pauseRelease", player.PauseRelease())
	if p.plan.openhome {
		// The build of the library's index begins first, on a goroutine of its
		// own, so it is under way before a controller can find the surface,
		// whose listener and discovery do not wait for it (warmLibrary); a
		// surface that does not start takes no Insert, so the build stops at
		// once, and the shutdown still waits for it.
		p.warmLibrary(ctx, res)
		if !p.startOpenHome(id, w, res) {
			p.run.stopWarm()
		}
	}
	p.markReady()
	return true
}

// watch reports the output to the engine as the watcher publishes it and as
// the live config changes, and logs what the engine does, until ctx ends or
// the engine stops on its own, which only a recovered panic in it makes it
// do. A snapshot that resolves the boot binding to its DAC first gets the
// DAC its part of the migration of the legacy DSD keys, while that waits
// (playerDSD.resolve), and then its report; a part that could not be made
// then is asked again at the policy tick (playerDSD.retry), bounded.
func (p *bridgePlayer) watch(ctx context.Context) {
	policyTick := time.NewTicker(100 * time.Millisecond)
	defer policyTick.Stop()
	// The effective DSD policy's supervisor (B728 B7): its refresh, forced
	// where an input changed (a snapshot, a migration's part for a DAC) and
	// otherwise at most once a dsdIdle; and the silent probe, at a snapshot
	// that resolves the boot binding, and while one is owed (a migration's
	// part for a DAC changed the state, the device slot refused it, its
	// answers were dropped) at each tick until it runs. Both run on the
	// backend's goroutines, and this loop only asks (B762): a read of the box
	// or an open the kernel holds never holds a report, the live config or the
	// engine's end. What it asked ends with it, whichever way it leaves (work),
	// a panic in it included, before its shutdown waits for the backend.
	be, _ := p.be.(*playback.Backend)
	work, endWork := context.WithCancel(ctx)
	defer endWork()
	refresh := func(force bool) {
		if be != nil {
			be.RequestRefreshDSD(work, force)
		}
	}
	probe := func(snap hotplug.Snapshot) {
		if be != nil {
			be.RequestProbeDSD(work, probeConditions(snap, p.device))
		}
	}
	if be != nil {
		p.dsd.changed = dsdPartChanged(work, be)
	}
	refresh(true)
	run := p.run
	// The holder's channel is taken before the config is read, so a change
	// in between still wakes the loop.
	cfgChanged := p.changed()
	p.follow()
	var last *engine.Snapshot
	for {
		changed := run.eng.Changed()
		s := run.eng.Snapshot()
		logPlayerChanges(last, s)
		last = s
		select {
		case <-ctx.Done():
			return
		case <-policyTick.C:
			refresh(false)
			p.dsd.retry(ctx)
			if be != nil && be.ProbeDSDPending() {
				if snap, ok := p.feed.Latest(); ok {
					probe(snap)
				}
			}
		case <-run.done:
			playerLog.Error("player: the engine stopped on its own, which only a panic in it does (logged above): the player is off until bridge serve next starts, and the backend is asked to let go of the device; the release outcome follows")
			return
		case snap := <-run.sub.C():
			// The tone's gate reads every snapshot, a republish at its
			// generation included, which makes no report: a stale one shuts it
			// before anything else is done with it, and whether it opens again
			// is asked once the snapshot is reported, against the report the
			// engine took (toneGate).
			p.toneSnapshot(probeConditions(snap, p.device).Fresh)
			p.dsd.resolve(ctx, snap)
			p.report(snap)
			p.toneOpenIfDue()
			refresh(true)
			probe(snap)
		case <-cfgChanged:
			cfgChanged = p.changed()
			p.follow()
		case <-changed:
		}
	}
}

// follow reads the live config and tells the engine what it calls for, at
// once, whatever the watcher has read of the box (playerOutput).
func (p *bridgePlayer) follow() {
	p.out.readLive(p.live())
	if rp, ok := p.out.fromConfig(); ok {
		p.send(rp)
	}
}

// report hands the engine the report snap makes, held to the live config,
// read again first.
func (p *bridgePlayer) report(snap hotplug.Snapshot) {
	p.out.readLive(p.live())
	if rp, ok := p.out.fromSnapshot(snap); ok {
		p.send(rp)
	}
}

// playerOutput is what serve's player tells its engine of the output. The
// engine keeps the boot snapshot of output.player; the watcher follows the
// live config, but only as fast as it reads the box, and a reading can stall
// on a USB device's lock or fail, so the player reads the live config
// itself, at each of its changes. While the live config turns the player off
// (disabled), or names another binding than the one the player started with
// (binding_changed), the output is reported unavailable, at once and
// whatever the watcher found; so is a snapshot of another binding. A player
// that is off is disabled, whatever it would bind. The output comes back
// only from a snapshot of the boot binding: the latest the watcher
// published, once the live config names that binding again and runs the
// player, or the next one. Every report is numbered from the Reporter's one
// count (Report for a snapshot, Withhold and Restate for the live config),
// so the engine's input is monotonic whichever source made a report, and no
// generation carries two. It is the supervisor's alone.
type playerOutput struct {
	rep  *hotplug.Reporter
	boot config.PlayerDevice
	// live is the live config's verdict as last read: the player turned off,
	// and another binding named, which follows the binding alone, whatever
	// the player's state.
	live struct{ off, foreign bool }
	// snap is the last snapshot reported: of the player turned off, or of
	// another binding, and the Reporter's own report of it.
	snap struct {
		ok, off, foreign bool
		own              engine.OutputReport
	}
	// sent is the last report the engine took, if told.
	sent engine.OutputReport
	told bool
}

// readLive takes the live config's verdict, set, and logs a change of the
// binding, once each way: it follows the binding alone, so a player turned
// off and on again on the other binding logs nothing more.
func (o *playerOutput) readLive(set hotplug.Settings) {
	o.live.off = !set.Enabled
	foreign := !hotplug.SameBinding(set.Device, o.boot)
	if foreign == o.live.foreign {
		return
	}
	o.live.foreign = foreign
	if foreign {
		playerLog.Warn("player: output.player.device changed while serve runs: the player keeps the binding it started with until bridge serve next starts, and its output is unavailable until then, or until the binding is put back")
		return
	}
	playerLog.Info("player: output.player.device names the binding the player started with again")
}

// withheld is why the output is unavailable whatever the last snapshot says
// of it, "" when nothing withholds it.
func (o *playerOutput) withheld() string {
	switch {
	case o.live.off:
		return string(binding.StateDisabled)
	case o.live.foreign, o.snap.foreign && !o.snap.off:
		return reasonBindingChanged
	}
	return ""
}

// fromSnapshot is the report snap makes, held to the live config; false
// for a generation reported already.
func (o *playerOutput) fromSnapshot(snap hotplug.Snapshot) (engine.OutputReport, bool) {
	rp, ok := o.rep.Report(snap)
	if !ok {
		return rp, false
	}
	o.snap.ok, o.snap.own = true, rp
	o.snap.off = snap.Resolution().State == binding.StateDisabled
	o.snap.foreign = !hotplug.SameBinding(snap.Binding(), o.boot)
	if why := o.withheld(); why != "" {
		rp.Available, rp.Reason = false, why
	}
	return rp, true
}

// fromConfig is the report the live config calls for now: the output
// withheld, or the last snapshot's own report restated; false when the
// engine has it already, or when no snapshot has been reported yet (the
// engine holds the output unknown until then, which refuses Play).
func (o *playerOutput) fromConfig() (engine.OutputReport, bool) {
	if !o.snap.ok {
		return engine.OutputReport{}, false
	}
	if why := o.withheld(); why != "" {
		if o.told && !o.sent.Available && o.sent.Reason == why {
			return engine.OutputReport{}, false
		}
		return o.rep.Withhold(why)
	}
	if o.told && o.sent.Available == o.snap.own.Available && o.sent.Reason == o.snap.own.Reason {
		return engine.OutputReport{}, false
	}
	return o.rep.Restate()
}

// send hands the engine rp and logs what it says of the output. The call
// ends with serve's stop and with the engine's Run (playerRun.calls). The
// console's test tone's gate shuts before the engine hears a report that
// takes the output away or names another unit, and opens only once the engine
// has taken an available one (toneGate).
func (p *bridgePlayer) send(rp engine.OutputReport) {
	if why, shut := toneShutFor(rp); shut {
		p.toneShut(why)
	}
	if p.seams != nil && p.seams.reports != nil {
		p.seams.reports(rp)
	}
	calls := p.run.calls
	if err := p.run.eng.ReportOutput(calls, rp); err != nil {
		if calls.Err() == nil && engine.ReasonOf(err) != engine.ReasonClosed {
			playerLog.Warn("player: the engine refused the output's report", "report", rp.Generation, "err", err)
		}
		p.toneRefused()
		return
	}
	p.out.sent, p.out.told = rp, true
	p.toneTaken(rp)
	attrs := []any{"report", rp.Generation}
	if rp.UnitChanged {
		attrs = append(attrs, "unitChanged", true)
	}
	if rp.Available {
		playerLog.Info("player: the output is available", attrs...)
		return
	}
	playerLog.Info("player: the output is unavailable", append(attrs, "reason", rp.Reason)...)
}

// shutdown closes the console's test tones first (CloseTones, B601), ending
// the one that plays; then it stops the library index's build ahead of the
// first lookup and the OpenHome surface, when the opt-in started them, so no
// request reaches the engine as it stops (the surface refuses, shuts down
// within its grace, and closes what is open); then it stops the engine and
// waits for it, then
// for the backend's goroutines, each within its bound, and says what it
// left: an engine whose state write did not return, a write of the player's
// DSD state (which keeps the lock's share) and any other goroutine of the
// backend's (a device call held in the kernel), each that runs, a release
// never confirmed. An engine whose Run a panic ended
// never ran its own shutdown, which releases the session it plays, so the
// backend lets go of every session it holds first, within the backend's
// bound (releaseAll). Then it waits for the index's build within a bound of
// its own (joinWarm), since the build reads the library index, which serve
// closes after the player, and closes the feed's subscription. It is the
// supervisor's last step, and recovers its own panic.
func (p *bridgePlayer) shutdown() {
	defer func() {
		if r := recover(); r != nil {
			logPlayerPanic("the player's shutdown", r)
		}
	}()
	run := p.run
	began := time.Now()
	// The console's test tones first: none is counted from now on, and the
	// one that plays ends, so nothing opens the DAC as the player stops; the
	// backend's Wait below joins every tone it counted (CloseTones, B601).
	if tb := tonesOf(run.be); tb != nil {
		tb.CloseTones()
	}
	// The library index's build ahead of the first lookup is stopped at once:
	// the player's context has ended it already, unless the engine stopped on
	// its own. It is waited for last (joinWarm).
	if run.stopWarm != nil {
		run.stopWarm()
	}
	// The surface first, so no request reaches the engine as it stops.
	p.stopOpenHome()
	run.stop()
	t := time.NewTimer(p.bounds.engine)
	ended := false
	select {
	case <-run.done:
		t.Stop()
		ended = true
	case <-t.C:
		playerLog.Warn("player: the engine did not shut down within its bound: its state storage may be stalled, a write or an fsync that does not return; it is abandoned and ends with the process, and serve keeps its data directory's lock until then",
			"bound", p.bounds.engine)
	}
	wctx, cancel := context.WithTimeout(context.Background(), p.bounds.backend)
	facts := playerClosedFacts{Ended: ended, Panicked: ended && run.panicked}
	if facts.Panicked {
		facts.ReleaseErr = releaseAll(wctx, run.be)
	}
	err := run.be.Wait(wctx)
	cancel()
	if err != nil {
		// Each kind of goroutine still running is said for what it holds, both
		// where both run (B762 round 2): a write of the player's DSD state the
		// lock's share, any other the device.
		writes, others := stillRunning(run.be)
		if writes {
			playerLog.Warn("player: a write of the player's DSD state did not finish within the stop's bound: the player keeps its share of the data directory's lock until it ends",
				"err", err)
		}
		if others {
			playerLog.Warn("player: the backend did not finish within its bound: a call to the device is held in the kernel, and the device may still be held until the process exits",
				"err", err)
		}
		facts.DeviceHeld = others
	}
	if u, ok := run.eng.Snapshot().ReleaseUnconfirmed(); ok {
		playerLog.Warn("player: a session's release was never confirmed: the device may still be held until the process exits",
			"session", uint64(u.Session))
		facts.Unconfirmed = true
	}
	// What the console's barrier counts a closed engine silent on (B634),
	// kept beside the lines above, which say the same to the log.
	p.noteClosed(facts)
	p.joinWarm(run)
	run.sub.Close()
	took := time.Since(began)
	p.mu.Lock()
	p.stopped = took
	p.mu.Unlock()
	playerLog.Info("player: shut down", "took", took.Round(time.Millisecond))
}

// releaseAll has the backend let go of every session it holds, for an
// engine whose Run a panic ended: the engine's owner, the backend's only
// caller, is gone, and the session it played would hold the DAC until the
// process exits. It waits at most until ctx ends, says how it went, and
// answers the backend's error, which serve's player keeps for the console's
// barrier (playerClosedFacts).
func releaseAll(ctx context.Context, be playBackend) error {
	if err := be.ReleaseAll(ctx); err != nil {
		playerLog.Warn("player: the engine's Run ended in a panic, and the backend did not let go of every session it held within its bound: the device may still be held until the process exits",
			"err", err)
		return err
	}
	playerLog.Info("player: the engine's Run ended in a panic, so the backend let go of every session it held: the device is free")
	return nil
}

// settle lets go of the player's share of the data directory's lock and
// closes settled, once the engine's Run has returned, and then, the writes of
// the player's DSD state closed to any asked from then on (closeDSDWrites,
// B762 round 2), once every one the backend started before has returned: at
// once when they have, and when they do for those the stop abandoned. A
// write a goroutine the stop abandoned asks for after that is never made, so
// none lands in the data directory once its lock is let go. A Run a panic
// ended is abandoned for good: the panic skipped Run's own shutdown, which
// waits for the engine's reservation writes and its queue writer, so they may
// still write in the data directory, and the player keeps its share of the
// lock until the process exits, saying so; settled never closes. It runs once
// the supervisor, the only one that asks the backend for a probe, has left.
func (p *bridgePlayer) settle() {
	finish := func() {
		if p.run != nil && p.run.panicked {
			playerLog.Error("player: the engine's Run ended in a panic, before its own shutdown, which waits for its state writes: they may still run, so the player keeps its share of the data directory's lock until the process exits")
			return
		}
		p.hold.done()
		close(p.settled)
	}
	if p.run == nil {
		finish()
		return
	}
	runDone, be := p.run.done, p.run.be
	if closed(runDone) && closed(closeDSDWrites(be)) {
		finish()
		return
	}
	go func() {
		<-runDone
		<-closeDSDWrites(be)
		finish()
	}()
}

// closeDSDWrites closes the writes of the player's DSD state the backend
// makes to any asked from now on (playback.Backend.CloseDSDWrites) and
// returns the channel closed once those under way have returned: at once for
// a backend that makes none.
func closeDSDWrites(be playBackend) <-chan struct{} {
	if w, ok := be.(interface{ CloseDSDWrites() <-chan struct{} }); ok {
		return w.CloseDSDWrites()
	}
	return noWrites
}

// stillRunning says what of the goroutines be started still runs, once its
// wait has given up: writes of the player's DSD state, or the probe's
// goroutine, which may start one (playback.Backend.Running), and any other,
// a session's or a reading's that a call into the kernel holds. A backend
// that does not count them may run any other.
func stillRunning(be playBackend) (writes, others bool) {
	if c, ok := be.(interface{ Running() (int, int) }); ok {
		n, w := c.Running()
		return w > 0, n > w
	}
	return false, true
}

// noWrites is the writes of a backend that makes none.
var noWrites = func() <-chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}()

// closed reports whether ch is closed.
func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// note logs what a session's sink did: the DAC opened, with what the kernel
// committed and the status file of its substream, which reads closed once
// the device is let go, and let go. It runs on the backend's goroutine and
// recovers its own panic.
func (p *bridgePlayer) note(n playback.Note) {
	defer func() {
		if r := recover(); r != nil {
			logPlayerPanic("the player's note of a sink", r)
		}
	}()
	pr := n.Params
	attrs := []any{"session", uint64(n.Session), "card", pr.Endpoint.Card, "device", pr.Endpoint.Device, "subdevice", pr.Subdevice, "status", n.StatusPath()}
	switch n.Kind {
	case playback.NoteOpened, playback.NoteReopened:
		playerLog.Info("player: the DAC is "+n.Kind.String(), append(attrs, "unit", n.Unit, "format", string(pr.Format),
			"channels", pr.Channels, "rateHz", pr.RateHz, "validBits", n.Transport.ValidBits)...)
	default:
		playerLog.Info("player: the DAC is let go ("+n.Kind.String()+"), and its status file reads closed", attrs...)
	}
}

// logPlayerChanges logs what s changed since last, at each new generation:
// the transport's state, a stop with its reason, each fault and each entry
// skipped; and, whatever the generation, a resume that failed
// (logPlayerResume). Nothing logs a position, which moves no generation.
func logPlayerChanges(last, s *engine.Snapshot) {
	logPlayerResume(last, s)
	if last != nil && last.Generation() == s.Generation() {
		return
	}
	if st := s.State(); (last == nil || last.State() != st) && st != engine.Releasing {
		playerLog.Info("player: the transport is "+st.String(), "selected", s.Selected())
	}
	if stop := s.LastStop(); stop.Reason != "" && (last == nil || last.LastStop() != stop) {
		playerLog.Info("player: playback stopped", "reason", string(stop.Reason), "detail", clipDetail(stop.Detail), "entry", stop.Entry)
	}
	var before []engine.Fault
	if last != nil {
		before = last.Faults()
	}
	for _, f := range s.Faults() {
		if !hasFault(before, f) {
			playerLog.Warn("player: a fault stopped playback", "reason", string(f.Reason), "detail", clipDetail(f.Detail),
				"entry", f.Entry, "frames", f.Frames)
		}
	}
	for id, sk := range s.Skips() {
		if last != nil {
			if was, ok := last.Skipped(id); ok && was == sk {
				continue
			}
		}
		playerLog.Info("player: an entry was skipped", "entry", id, "reason", string(sk.Reason), "detail", clipDetail(sk.Detail))
	}
}

// logPlayerResume logs the last play attempt once, when it is a resume that
// failed (B676): a refused one moves no generation and stops nothing, so no
// other line says it, and one past its deadline is said before the stop it
// causes. The line carries the cause by the engine's word for it
// (consoleLastError: device_busy, permission_denied, or none) and the
// failure's words, clipped as a stop's are; a start that failed is said by
// its stop.
func logPlayerResume(last, s *engine.Snapshot) {
	a := s.LastAttempt()
	if !a.Failed || !a.Resume || (last != nil && last.LastAttempt().Seq == a.Seq) {
		return
	}
	playerLog.Warn("player: a resume failed", "cause", consoleLastError(a), "detail", clipDetail(a.Detail))
}

// hasFault reports whether faults holds f.
func hasFault(faults []engine.Fault, f engine.Fault) bool {
	for _, g := range faults {
		if g.Occurrence == f.Occurrence && g.Reason == f.Reason && g.At.Equal(f.At) {
			return true
		}
	}
	return false
}

// clipDetail is d cut to playerDetailBytes, on a rune's boundary.
func clipDetail(d string) string {
	if len(d) <= playerDetailBytes {
		return d
	}
	cut := playerDetailBytes
	for cut > 0 && !utf8.RuneStart(d[cut]) {
		cut--
	}
	return d[:cut] + "…"
}

// logPlayerPanic logs a panic recovered in serve's player: where, its
// stack, and its value only when it is the runtime's own error, which
// carries nothing the player read (a value code panics with could quote a
// path).
func logPlayerPanic(where string, r any) {
	attrs := []any{"where", where, "stack", string(debug.Stack())}
	if rerr, ok := r.(runtime.Error); ok {
		attrs = append(attrs, "error", rerr.Error())
	}
	playerLog.Error("player: a panic was recovered; the library is served as before", attrs...)
}

func newServePlayerBackend(c playback.Config) (playBackend, error) { return playback.New(c) }
