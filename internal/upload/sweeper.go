package upload

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Sweep removes abandoned staging directories.
//
// It enumerates the staging directory PHYSICALLY rather than iterating a list
// of sessions it knows about. A crash mid-commit, or a manifest that fails to
// parse, orphans files a state-driven sweeper would never look at — and those
// are exactly the ones nothing else will ever clean up.
//
// A readable session is idle once its last accepted chunk (fileState.UpdatedAt
// on each file's meta; the manifest stays immutable) is older than SessionTTL.
// A meta written before that field existed falls back to the meta file's
// mtime, then to CreatedAt. The session also expires once CreatedAt is older
// than sessionMaxAge, or older than SessionTTL when that window is longer.
// An orphan whose manifest does not parse falls back to the directory's own
// mtime against the idle window. Age is never taken from a staged payload's
// stat: see removeExpiredTrash for the same rule stated where it bites hardest.
//
// A session whose commit runs is left alone. In the folder upload.stagingDir
// names nothing goes but the sessions of configured roots: what else is there
// is not the bridge's.
func (m *Manager) Sweep() (removed int, err error) {
	now := m.now()
	for _, p := range m.places(m.roots()...) {
		root, base := p.root, p.dir
		entries, rerr := os.ReadDir(base)
		if rerr != nil {
			if os.IsNotExist(rerr) {
				continue
			}
			err = rerr
			continue
		}
		for _, e := range entries {
			// Not a session's folder in the staging folder is not ours. A file
			// in a library's own folder may be the copy a commit is making; one
			// that began since the entries were read has none among them.
			if !p.inside && (!e.IsDir() || len(e.Name()) != 32 || strings.Trim(e.Name(), "0123456789abcdef") != "") ||
				!e.IsDir() && m.commits.size() > 0 {
				continue
			}
			if !e.IsDir() {
				// A stray file directly under the staging root is debris by
				// construction — every session is a directory.
				_ = os.Remove(filepath.Join(base, e.Name()))
				continue
			}
			if !m.sessionExpired(root, e, now) {
				continue
			}
			release := m.hold(e.Name(), false)
			if release == nil {
				continue
			}
			rmErr := m.removeSession(root, e.Name())
			release()
			if rmErr != nil {
				logger.Warn("sweep staging dir", "root", root, "session", e.Name(), "err", rmErr)
				err = rmErr
				continue
			}
			removed++
			logger.Info("swept abandoned upload session", "session", e.Name())
		}
	}
	return removed, err
}

// sessionMaxAge is the wall-clock bound on a session, whatever its last
// chunk. The idle window is SessionTTL (default 24h). Without a bound, one
// byte an hour holds staged bytes forever. Seven days is the library trash
// window: uncommitted staged bytes do not outlive bytes the operator already
// deleted. When SessionTTL is longer than this, the bound is SessionTTL, so
// the bound never fires inside the idle window the operator set.
const sessionMaxAge = 7 * 24 * time.Hour

func (m *Manager) sessionExpired(root string, e os.DirEntry, now time.Time) bool {
	idle := now.Add(-m.cfg.SessionTTL)
	var doc sessionDoc
	if rerr := readJSONFile(m.manifestPath(root, e.Name()), &doc); rerr != nil {
		// No readable manifest: an orphan. Fall back to the directory's own
		// mtime, which is meaningful here because the directory was created
		// when the session started.
		info, ierr := e.Info()
		if ierr != nil {
			return false
		}
		return info.ModTime().Before(idle)
	}
	bound := sessionMaxAge
	if m.cfg.SessionTTL > bound {
		bound = m.cfg.SessionTTL
	}
	if !doc.CreatedAt.IsZero() && doc.CreatedAt.Before(now.Add(-bound)) {
		return true
	}
	activity, ok := m.sessionActivity(root, e.Name(), doc)
	if !ok {
		return false
	}
	return activity.Before(idle)
}

// sessionActivity is the latest accepted chunk across the session's files.
// A zero UpdatedAt is a meta from before the field existed, and the file's
// mtime stands in for it. A missing meta means that file has taken no chunk
// yet. ok is false when a meta cannot be read: the idle check then stands
// down, and the absolute cap above still applies.
func (m *Manager) sessionActivity(root, sid string, doc sessionDoc) (time.Time, bool) {
	latest := doc.CreatedAt
	ok := true
	for _, f := range doc.Files {
		st, err := m.readState(root, sid, f.ID)
		if err != nil {
			ok = false
			continue
		}
		if !st.UpdatedAt.IsZero() {
			if st.UpdatedAt.After(latest) {
				latest = st.UpdatedAt
			}
			continue
		}
		info, err := os.Stat(m.statePath(root, sid, f.ID))
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			ok = false
			continue
		}
		if info.ModTime().After(latest) {
			latest = info.ModTime()
		}
	}
	return latest, ok
}

// RunSweeper runs one pass immediately, then on a ticker until ctx is done.
//
// The startup pass is not optional: a crash leaves orphaned .part files, and a
// ticker-only sweeper waits a full period before noticing them.
func (m *Manager) RunSweeper(ctx interface{ Done() <-chan struct{} }, every time.Duration) {
	if every <= 0 {
		every = time.Hour
	}
	if m.stagingDir != "" {
		m.logStaging()
	}
	if _, err := m.Sweep(); err != nil {
		logger.Warn("upload sweep (startup)", "err", err)
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if _, err := m.Sweep(); err != nil {
				logger.Warn("upload sweep", "err", err)
			}
		}
	}
}
