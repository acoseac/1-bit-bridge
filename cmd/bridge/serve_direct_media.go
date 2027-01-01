package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"path/filepath"
	"slices"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/directmedia"
)

// directMediaWiring is a boot test's seams for serve's direct-media state
// (backlog B1004 PR 3a); the zero value is production's.
type directMediaWiring struct {
	// Trust is the state's trust check's seam (directmedia.Trust).
	Trust directmedia.Trust
	// Now and Ticks are the reader's clock and its watcher's poll.
	Now   func() time.Time
	Ticks <-chan time.Time
	// Started, where set, is told the reader serve started, nil for none;
	// OnPoll each snapshot a poll of its watcher publishes.
	Started func(*directmedia.Reader)
	OnPoll  func(*directmedia.Snapshot)
	// MetricsPeer, where set, is the UID the metrics socket serves in
	// place of root's (PR 3b): a test runs as itself.
	MetricsPeer *int
}

// metricsSocketSetting is the metrics socket's yaml path.
const metricsSocketSetting = "directMedia.metricsSocket"

// directMediaInstanceFile is where serve records in its data dir the
// instance its metrics socket's document carries.
const directMediaInstanceFile = "direct-media-instance"

// startDirectMedia starts serve's direct-media state from the boot snapshot
// cfg where directMedia.enabled, mirror.enabled or directMedia.hostedTenant
// is on (serve reads the settings once, as it starts): it says which settings cannot run, by their
// paths and never their values, and whose the state's owners are, reads the
// state once, before any listener accepts, and polls it on serve's context
// on a goroutine of its own, which stop, the teardown's, ends and joins
// within the shutdown grace. With all three off it starts nothing and returns a
// nil reader. Where directMedia.enabled is on (PR 3b) it also makes the
// metrics socket, before that first reading, so the reading asks whether it
// serves, and the guard the byte routes ask, both stopped by stop; with it
// off the guard is nil and the byte routes answer as before, but where
// directMedia.hostedTenant is on (PR 3h), whose guard holds the whole
// library: a hold-only one, its poll signal beside it, with no counters
// and no metrics socket. The socket's
// start records the start's instance in the data dir, 0600 and replaced
// whole, before it binds, and only where serve holds the data dir's lock
// (lockHeld): a serve beside the data dir's own makes no socket.
func startDirectMedia(ctx context.Context, cfg *config.Config, w directMediaWiring, lockHeld bool) (*directmedia.Reader, *directmedia.Guard, func()) {
	if !cfg.DirectMedia.Enabled && !cfg.Mirror.Enabled && !cfg.DirectMedia.HostedTenant {
		if w.Started != nil {
			w.Started(nil)
		}
		return nil, nil, func() {}
	}
	cannot := cfg.DirectMediaCannotRun()
	attrs := []any{
		"directMedia", cfg.DirectMedia.Enabled, "mirror", cfg.Mirror.Enabled, "hostedTenant", cfg.DirectMedia.HostedTenant,
		"resolver", cfg.DirectMediaResolver(), "owners", cfg.DirectMediaOwners(),
	}
	if len(cannot) > 0 {
		logger.Warn("direct media: a configuration that cannot run fails closed", append(attrs, "cannotRun", cannot)...)
	} else {
		logger.Info("direct media: the configuration can run", attrs...)
	}
	now := w.Now
	if now == nil {
		now = time.Now
	}
	rc := directmedia.Config{
		StateDir: cfg.DirectMedia.StateDir, DirectMedia: cfg.DirectMedia.Enabled,
		Owners: cfg.DirectMediaOwners(), CannotRun: cannot,
		Now: now, Ticks: w.Ticks, Trust: w.Trust, OnPoll: w.OnPoll,
		HoldByCutoffAlone: holdByCutoffAlone(cfg),
	}
	var (
		guard   *directmedia.Guard
		metrics *directmedia.MetricsServer
	)
	if cfg.DirectMedia.Enabled {
		counters := directmedia.NewCounters(now())
		learned := directmedia.NewLearned(now)
		polls := directmedia.NewPollSignal()
		rc.Polls = polls
		// The reader asks the socket at each poll, the first included, and
		// the socket serves the reader's snapshot: made in turn, the
		// socket before that first poll.
		rc.MetricsServing = func() bool { return metrics.Serving() }
		r := directmedia.New(rc)
		var b [16]byte
		_, _ = rand.Read(b[:])
		id := hex.EncodeToString(b[:])
		mc := directmedia.MetricsConfig{Socket: cfg.DirectMedia.MetricsSocket, Facts: r, Learned: learned,
			Counters: counters, Resolver: cfg.DirectMediaResolver(), Now: now, Instance: id, Record: func() error {
				return atomicwrite.WriteBytesInExisting(filepath.Join(cfg.DataDir, directMediaInstanceFile), []byte(id+"\n"), ".direct-media-instance-")
			}}
		if w.MetricsPeer != nil {
			mc.Peer = *w.MetricsPeer
		}
		metrics = directmedia.NewMetricsServer(mc)
		switch {
		case slices.Contains(cannot, metricsSocketSetting):
		case !lockHeld:
			logger.Warn("direct media: this serve does not hold its data dir's lock, so it records no instance and makes no metrics socket; the eligible class is refused",
				"setting", metricsSocketSetting)
		case metrics.Listen():
			logger.Info("direct media: the metrics socket serves")
		}
		guard = directmedia.NewGuard(directmedia.GuardConfig{Facts: r, Polls: polls, Now: now, Learned: learned,
			Counters: counters, LibraryRoot: cfg.DirectMedia.LibraryRoot, Hosted: cfg.DirectMedia.HostedTenant})
		return startDirectMediaReader(ctx, r, w, metrics, guard)
	}
	if cfg.DirectMedia.HostedTenant {
		polls := directmedia.NewPollSignal()
		rc.Polls = polls
		r := directmedia.New(rc)
		guard = directmedia.NewGuard(directmedia.GuardConfig{Facts: r, Polls: polls, Now: now, Hosted: true, HoldOnly: true})
		return startDirectMediaReader(ctx, r, w, nil, guard)
	}
	return startDirectMediaReader(ctx, directmedia.New(rc), w, nil, nil)
}

// holdByCutoffAlone reports whether, by cfg's settings, a policy's legacy
// cutoff alone makes a new request ask the library hold: neither the mirror
// nor the hosted-tenant hold is on, each of which asks it whatever the
// policy says (directmedia.Snapshot.HoldNotAsked).
func holdByCutoffAlone(cfg *config.Config) bool {
	return !cfg.Mirror.Enabled && !cfg.DirectMedia.HostedTenant
}

// startDirectMediaReader reads r's state once, then serves the metrics
// socket and polls on goroutines of their own, and answers r, guard and
// the stop that ends and joins both within the shutdown grace.
func startDirectMediaReader(ctx context.Context, r *directmedia.Reader, w directMediaWiring, metrics *directmedia.MetricsServer, guard *directmedia.Guard) (*directmedia.Reader, *directmedia.Guard, func()) {
	r.Poll()
	if w.Started != nil {
		w.Started(r)
	}
	wctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Run(wctx)
	}()
	served := make(chan struct{})
	go func() {
		defer close(served)
		if metrics != nil {
			metrics.Serve()
		}
	}()
	return r, guard, func() {
		cancel()
		if metrics != nil {
			metrics.Close()
		}
		grace := time.NewTimer(shutdownGrace)
		defer grace.Stop()
		for _, c := range []struct {
			done <-chan struct{}
			what string
		}{{done, "the state's watcher"}, {served, "the metrics socket"}} {
			select {
			case <-c.done:
			case <-grace.C:
				logger.Warn("direct media: a goroutine did not return within the shutdown grace", "what", c.what, "grace", shutdownGrace)
				return
			}
		}
	}
}
