package main

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/mirror"
)

// mirrorWiring is a boot test's seams for serve's copy route (backlog B1);
// the zero value is production's.
type mirrorWiring struct {
	// Signer stands in for the transport to the tenant's signer.
	Signer mirror.Transport
	// Now is the copy's clock, which a test shares with the state reader's.
	Now func() time.Time
}

// serveMirror is the copy route serve wires into its API.
type serveMirror struct {
	svc    *mirror.Service
	tokens *auth.SyncStore
	codes  *auth.SyncCodes
}

// newServeMirror builds the copy route from the boot snapshot cfg where
// mirror.enabled is on (serve reads the settings once, as it starts), on a
// bridge that is no demo: its work over the library hold the state reader
// holds (startDirectMedia's, which runs while the mirror is on), the store,
// the signer's transport, and the data dir's sync tokens and codes; the
// publications a commit recorded and never settled are settled first. Off,
// every /v1/mirror route answers 404, and the sync tokens a data dir holds
// are still known, so one is refused 403 on every other route. A setting it
// needs that cannot run leaves it wired and refusing (503), said here by its
// path.
func newServeMirror(ctx context.Context, cfg *config.Config, facts *directmedia.Reader, store *manifest.Store, w mirrorWiring) *serveMirror {
	tokens := filepath.Join(cfg.DataDir, auth.SyncTokensFileName)
	if !cfg.Mirror.Enabled || cfg.Demo.Enabled {
		if cfg.Mirror.Enabled {
			logger.Warn("mirror: a demo bridge keeps no copy; the copy route is off")
		}
		if _, err := os.Lstat(tokens); err != nil {
			return nil
		}
		return &serveMirror{tokens: auth.OpenSyncStore(tokens)}
	}
	cannot := cfg.MirrorCannotRun()
	signer := w.Signer
	if signer == nil {
		uid := -1
		if p := cfg.DirectMedia.SignerUID; p != nil {
			uid = *p
		}
		signer = &directmedia.Signer{Socket: cfg.DirectMedia.SignerSocket, UID: uid}
	}
	svc := &mirror.Service{
		Signer: signer, Store: store, Now: w.Now,
		CapabilityHost: cfg.DirectMedia.CapabilityHost, UploadHost: cfg.Mirror.UploadHost,
		CannotRun: cannot,
	}
	if facts != nil {
		svc.Facts = facts
	}
	m := &serveMirror{svc: svc, tokens: auth.OpenSyncStore(tokens), codes: auth.NewSyncCodes(cfg.DataDir)}
	svc.Links = m.tokens
	if len(cannot) > 0 {
		logger.Warn("mirror: the copy route cannot run with its settings and refuses every request", "cannotRun", cannot)
	} else {
		logger.Info("mirror: the copy route serves a home bridge's copy")
		svc.Recover(ctx)
	}
	return m
}
