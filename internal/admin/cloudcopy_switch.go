package admin

import (
	"context"
	"errors"
	"io/fs"
	"net/http"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// The switch of cloudCopy.enabled on the Settings page, "Copy music to 1-bit Cloud"
// (backlog B2023).

// cloudCopyRow is what that page says beside the switch, which the switch itself does
// not show.
type cloudCopyRow struct {
	// Offered is false where this bridge's control plane decides the switch: the page
	// then has no such row.
	Offered bool
	// Filed says that bridge.yaml writes the key, whatever is in effect: a release from
	// before the key does not start with such a file.
	Filed bool
	// Waits says that the switch waits for a restart, so the page has the button for one.
	Waits bool
	// SignedIn says that the bridge holds a permission in its owner's account, which
	// turning the switch off would leave there.
	SignedIn bool
}

// cloudCopyRowFor is the row for cfg, as the page asked for with r shows it. The
// home-network socket's page says nothing of the sign-in, as the routes there do not.
func (s *Server) cloudCopyRowFor(r *http.Request, cfg *config.Config) cloudCopyRow {
	if cfg.CloudCopyManaged() {
		return cloudCopyRow{}
	}
	row := cloudCopyRow{Offered: true, Filed: s.filesCloudCopy(), Waits: s.cloudCopyWaits(cfg)}
	if s.deps.CloudCopy != nil && !onLANSocket(r) {
		switch s.deps.CloudCopy.Status().State {
		case cloudcopy.StateFetching, cloudcopy.StateSignedIn, cloudcopy.StateEnding:
			row.SignedIn = true
		}
	}
	return row
}

// cloudCopyWaits reports whether the switch under cfg is not the one that this bridge runs
// with, which a restart changes, on or off: no demo bridge runs the feature, nor one whose
// control plane decides the switch. The page "1-bit Cloud" sends somebody to the button for
// the restart, and the Settings page has it there, by this one answer.
func (s *Server) cloudCopyWaits(cfg *config.Config) bool {
	return !cfg.CloudCopyManaged() && !cfg.Demo.Enabled && cfg.CloudCopy.Enabled != (s.deps.CloudCopy != nil)
}

// filesCloudCopy reports whether bridge.yaml writes the key. A file that is not there
// writes none, and one that cannot be read or understood may.
func (s *Server) filesCloudCopy() bool {
	raw, err := fsutil.ReadAsFile(s.deps.CfgPath)
	if err != nil {
		return !errors.Is(err, fs.ErrNotExist)
	}
	written, err := config.WritesCloudCopyKey(raw)
	return written || err != nil
}

// askCloudCopyOn asks Deps.CloudCopyOnSave for a settings PATCH that turns the switch on
// as the live settings stand, before the console's lock is taken; held says that the
// PATCH holds the install marker's lock already. One that turns it off, or leaves it on,
// asks nothing. release lets go what the ask took.
func (s *Server) askCloudCopyOn(ctx context.Context, want *bool, held bool) (release func(), asked bool, err error) {
	if want == nil || !*want || s.deps.CloudCopyOnSave == nil || s.deps.CfgHolder.Load().CloudCopy.Enabled {
		return func() { /* nothing was asked, so nothing is held */ }, false, nil
	}
	release, err = s.deps.CloudCopyOnSave(ctx, held)
	return release, true, err
}

// writeCloudCopyOnRefusal answers a settings PATCH whose on of the switch
// Deps.CloudCopyOnSave refused, with nothing saved. The words are the console's own, one
// answer for each refusal, and name no path; serve logs what failed.
func writeCloudCopyOnRefusal(w http.ResponseWriter, err error) {
	const not = `"Copy music to 1-bit Cloud" was not turned on, and nothing was saved. `
	switch {
	case errors.Is(err, ErrCloudCopyOnTrial):
		writeError(w, http.StatusConflict, "cloud-copy-on-trial", not+
			"This bridge has just been updated. Turn this on in a few minutes, when the update has proved itself.")
	case errors.Is(err, ErrCloudCopyOnUnchecked):
		writeError(w, http.StatusConflict, "cloud-copy-unchecked", not+
			"The bridge keeps a record of its last update, and that record could not be read, so whether the update has "+
			"proved itself is not known. The bridge log says what is wrong with it.")
	case errors.Is(err, ErrCloudCopyOnLocked):
		writeError(w, http.StatusConflict, "marker-locked", not+
			"Something else is using the bridge's record of its last update, an update perhaps. Try again in a minute; "+
			"if it stays like this, the bridge log says why.")
	case errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
		writeError(w, http.StatusServiceUnavailable, "stopping", not+
			"The save was stopped before it was decided. Once the bridge answers, look at the switch again.")
	default:
		logger.Error("admin: an on of cloudCopy.enabled was not decided", "err", err)
		writeError(w, http.StatusInternalServerError, errCodeSaveConfig, not+"The bridge log says why.")
	}
}
