package upload

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// receiptsPage is how many receipts a pass reads at once.
const receiptsPage = 500

// RunReceipts goes through what was received and is not stored yet, at once and
// then every so often until ctx ends, and every minute through what the proof
// document shows (provePass). It writes to the receipts, so whoever starts it waits
// for its return before they are closed.
func (m *Manager) RunReceipts(ctx context.Context, every time.Duration) {
	if every <= 0 {
		every = 10 * time.Minute
	}
	t := time.NewTicker(every)
	defer t.Stop()
	var prove <-chan time.Time
	if m.proof.file != "" {
		t := time.NewTicker(proveEvery)
		defer t.Stop()
		prove = t.C
		m.provePass(ctx)
	}
	checked := map[string]bool{} // what regainReceipts keeps from one pass to the next
	said := ""
	for {
		m.regainReceipts(ctx, checked)
		waiting, err := "", m.settleReceived(ctx)
		if err != nil && ctx.Err() == nil {
			waiting = pathless(err)
		}
		switch {
		case waiting == "" || waiting == said: // once, until it changes: some storage never syncs a folder
		case errors.Is(err, errIndex):
			logger.Warn("received files are not stored yet: their receipts could not be read or written", "err", waiting)
		default:
			logger.Warn("received files are not stored yet: their folders could not be synced", "err", waiting)
		}
		said = waiting
		for due := false; !due; {
			select {
			case <-ctx.Done():
				return
			case <-prove:
				m.provePass(ctx)
			case <-t.C:
				due = true
			}
		}
	}
}

// settleReceived tries every receipt that is not stored again, in the libraries
// that are there. It answers the first thing that kept one from it, or the index's
// failure, which ends it. A file that is no longer its receipt's waits for nothing,
// and is no such thing. One that waits for the proof document is provePass's, and in
// a library folder no document is read for, as after a start without the setting, it
// goes on waiting: a sync here says nothing of the storage it was received on.
func (m *Manager) settleReceived(ctx context.Context) (first error) {
	unasked := 0
	for _, root := range m.roots() {
		for after := ""; !m.proves(root) && m.stands(root) == nil; {
			page, err := m.receipts.UnstoredUploadReceipts(ctx, root, after, receiptsPage)
			if err != nil {
				return fmt.Errorf("%w: %w", errIndex, err)
			}
			// A page has its own: the files of the next can land after these syncs.
			synced := map[string]error{}
			for _, rec := range page {
				_, err := m.settle(ctx, rec, synced)
				if ctx.Err() != nil {
					return ctx.Err()
				} else if errors.Is(err, errIndex) {
					return err
				} else if errors.Is(err, errNotProved) {
					unasked++
					err = nil
				}
				first, after = cmp.Or(first, err), rec.Path
			}
			if len(page) < receiptsPage {
				break
			}
		}
	}
	if m.proof.unasked.Swap(unasked > 0) != (unasked > 0) && unasked > 0 {
		logger.Warn("received files wait for a proof document, and this bridge reads none for their library folder", "files", unasked)
	}
	return first
}

// regainReceipts writes the receipts again that the database has lost of the
// sessions that ended before this start (regain), and of one that has not ended those
// it did not take (lookAgain). A session whose library is away is asked again the next
// time. checked holds the folders of the sessions that were gone through, and those of
// sessions that could not be listed.
func (m *Manager) regainReceipts(ctx context.Context, checked map[string]bool) {
	for _, p := range m.places(m.roots()...) {
		entries, err := os.ReadDir(p.dir)
		hidden := err != nil && !errors.Is(err, fs.ErrNotExist)
		if hidden && !checked[p.dir] {
			logger.Warn("a folder of upload sessions could not be listed", "dir", p.dir, "err", fsutil.ErrorWithoutPath(err))
		}
		checked[p.dir] = hidden
		for _, e := range entries {
			doc, list := sessionDoc{}, endedList{}
			dir := filepath.Join(p.dir, e.Name())
			if checked[dir] || !e.IsDir() || ctx.Err() != nil ||
				readJSONFile(filepath.Join(dir, "manifest.json"), &doc) != nil || doc.Owner == "" {
				continue
			}
			doc.Root, doc.dir = p.root, dir
			err := readJSONFile(doc.path(endedName), &list)
			gone := false
			if errors.Is(err, fs.ErrNotExist) { // it has not ended
				if err = nil; m.proof.entered(e.Name() + "/") {
					if release := m.hold(e.Name(), false); release != nil { // else its commit sees to them
						err = m.lookAgain(ctx, doc, e.Name())
						release()
					}
				}
			} else if err == nil {
				gone = m.dropParts(doc, e.Name()) // which a stop of the bridge can have kept
				_, _, err = m.regain(ctx, doc, e.Name(), list)
			}
			if err == nil {
				checked[dir] = gone
			} else if !errors.Is(err, manifest.ErrRootNotMounted) {
				logger.Warn("the receipts of a received session could not be checked", "session", e.Name(), "err", pathless(err))
			}
		}
	}
}
