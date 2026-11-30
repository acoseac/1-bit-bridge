package main

import (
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
// mirror.enabled is on (serve reads the settings once, as it starts): its
// work over the library hold the state reader holds (startDirectMedia's,
// which runs while the mirror is on), the store, the signer's transport, and
// the data dir's sync tokens and codes. Nil where the mirror is off: every
// /v1/mirror route then answers 404 and no sync token is taken. A setting it
// needs that cannot run leaves it wired and refusing (503), said here by its
// path.
func newServeMirror(cfg *config.Config, facts *directmedia.Reader, store *manifest.Store, w mirrorWiring) *serveMirror {
	if !cfg.Mirror.Enabled {
		return nil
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
	if len(cannot) > 0 {
		logger.Warn("mirror: the copy route cannot run with its settings and refuses every request", "cannotRun", cannot)
	} else {
		logger.Info("mirror: the copy route serves a home bridge's copy")
	}
	return &serveMirror{
		svc:    svc,
		tokens: auth.OpenSyncStore(filepath.Join(cfg.DataDir, auth.SyncTokensFileName)),
		codes:  auth.NewSyncCodes(cfg.DataDir),
	}
}
