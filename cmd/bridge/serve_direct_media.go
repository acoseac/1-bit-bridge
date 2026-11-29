package main

import (
	"context"
	"time"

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
}

// startDirectMedia starts serve's direct-media state from the boot snapshot
// cfg where directMedia.enabled or mirror.enabled is on (serve reads the
// settings once, as it starts): it says which settings cannot run, by their
// paths and never their values, and whose the state's owners are, reads the
// state once, before any listener accepts, and polls it on serve's context
// on a goroutine of its own, which stop, the teardown's, ends and joins
// within the shutdown grace. With both off it starts nothing and returns a
// nil reader. Nothing on the wire reads the state yet: the byte routes'
// classifier is PR 3b's.
func startDirectMedia(ctx context.Context, cfg *config.Config, w directMediaWiring) (*directmedia.Reader, func()) {
	if !cfg.DirectMedia.Enabled && !cfg.Mirror.Enabled {
		if w.Started != nil {
			w.Started(nil)
		}
		return nil, func() {}
	}
	cannot := cfg.DirectMediaCannotRun()
	attrs := []any{
		"directMedia", cfg.DirectMedia.Enabled, "mirror", cfg.Mirror.Enabled,
		"resolver", cfg.DirectMediaResolver(), "owners", cfg.DirectMediaOwners(),
	}
	if len(cannot) > 0 {
		logger.Warn("direct media: a configuration that cannot run fails closed", append(attrs, "cannotRun", cannot)...)
	} else {
		logger.Info("direct media: the configuration can run", attrs...)
	}
	r := directmedia.New(directmedia.Config{
		StateDir: cfg.DirectMedia.StateDir, DirectMedia: cfg.DirectMedia.Enabled,
		Owners: cfg.DirectMediaOwners(), CannotRun: cannot,
		Now: w.Now, Ticks: w.Ticks, Trust: w.Trust, OnPoll: w.OnPoll,
	})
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
	return r, func() {
		cancel()
		grace := time.NewTimer(shutdownGrace)
		defer grace.Stop()
		select {
		case <-done:
		case <-grace.C:
			logger.Warn("direct media: the state's watcher did not return within the shutdown grace", "grace", shutdownGrace)
		}
	}
}
