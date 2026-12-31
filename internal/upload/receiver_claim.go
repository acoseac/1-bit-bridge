package upload

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// This file is how a received file gets its name where the library lies on a mount
// of remote storage (WithReceiverProof, backlog B2023). Such a mount has no rename
// that replaces nothing, but it makes a new file only where none is. So a commit
// claims the path with an empty file and renames its checked copy over that, back to
// back. This bridge is the only one that writes there.
//
// A stop can leave the empty file. It is this bridge's own by its mark alone, a time
// that was written down with the claim before anything was made. An empty file
// without it is somebody's, and stays.

// claimSuffix names the record of a claim, after its file's id, in the session's own
// folder. It outlasts the landing, until the session's finished list says as much
// (end): a power cut can take the last receipts.
const claimSuffix = ".claim"

// errNoClaim keeps a file out whose claim could not be written down.
var errNoClaim = errors.New("what it takes to place it safely could not be written down; commit again")

// Why a path that holds no file, or an empty one, is not free.
const (
	reasonEmpty   = "an empty file is there, and it is not known to be this upload's"
	reasonClaimed = "another upload has begun to bring a file to this path"
	reasonWaits   = "the file that came to this path is gone, and the storage has not confirmed it yet"
)

// claim is the right of one file of a session to its path, as it is written down
// before anything is made there.
type claim struct {
	Path       string `json:"path"`
	FileID     string `json:"fileId"`
	Owner      string `json:"owner"`
	Size       int64  `json:"size"`
	SHA256     string `json:"sha256"`
	ModTimeNS  int64  `json:"mtimeNs"` // of the checked copy, so of the file once it has landed
	ReceivedAt int64  `json:"receivedAt"`
	Proof      int    `json:"proof"`
	MarkNS     int64  `json:"markNs"` // of the empty file until then
}

// receipt is the receipt of the file the claim brought.
func (c claim) receipt(root, sid string) manifest.UploadReceipt {
	return manifest.UploadReceipt{Root: root, Path: c.Path, Size: c.Size, ModTimeNS: c.ModTimeNS, SHA256: c.SHA256,
		Owner: c.Owner, Session: sid, ReceivedAt: c.ReceivedAt, Proof: c.Proof}
}

// landed is whether info describes the file the claim was made for.
func (c claim) landed(info fs.FileInfo) bool {
	return info.Mode().IsRegular() && info.Size() == c.Size && info.ModTime().UnixNano() == c.ModTimeNS
}

// marks is whether info describes the claim's own empty file.
func (c claim) marks(info fs.FileInfo) bool {
	return info.Mode().IsRegular() && info.Size() == 0 && keeps(info.ModTime(), time.Unix(0, c.MarkNS))
}

// keeps is whether got is what storage makes of a time that was set to want: that
// time, or it cut or rounded to the steps the storage counts in, which are of two
// seconds at most.
func keeps(got, want time.Time) bool {
	for _, step := range []time.Duration{1, 100, time.Microsecond, time.Millisecond, time.Second, 2 * time.Second} {
		if got.UnixNano()%int64(step) == 0 && got.Sub(want).Abs() < step {
			return true
		}
	}
	return false
}

// newMark is a time no file has by itself: somewhere in January 2001, to the
// nanosecond, and another one each time.
func newMark() time.Time {
	var b [8]byte
	_, _ = rand.Read(b[:]) // which never fails
	in := time.Duration(binary.BigEndian.Uint64(b[:]) % uint64(31*24*time.Hour))
	return time.Date(2001, time.January, 1, 0, 0, 0, 0, time.UTC).Add(in)
}

// landingTime is the time a file lands with: its copy's, cut to a whole even second.
// Every storage keeps that as it is, also once a mount has let go of its own copy and
// asks the storage, which may count in milliseconds or in seconds.
func landingTime(at time.Time) time.Time { return time.Unix(at.Unix()&^1, 0) }

// claimPath makes the empty file of a claim, and never opens one that is there.
func claimPath(name string) (*os.File, error) {
	return os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
}

// setModTime sets a file's modification time.
func setModTime(name string, at time.Time) error { return os.Chtimes(name, at, at) }

// giveTime sets a file's time, and answers nil only where the file has that time now.
// The one a mount gives to a file that was just written can move by itself.
func (m *Manager) giveTime(name string, at time.Time) error {
	if err := m.recv.setTime(name, at); err != nil {
		return err
	}
	info, err := os.Lstat(name)
	if err == nil && !info.ModTime().Equal(at) {
		err = errCannotPlace
	}
	return err
}

// markPath makes an empty file at dest, where nothing is (else fs.ErrExist), and gives
// it the mark. Storage that does not keep that is no place for a file which must
// replace nothing. The empty file goes again there, if it is still the one just made.
func (m *Manager) markPath(dest string, mark time.Time) error {
	f, err := m.recv.claim(dest)
	if err != nil {
		return err
	}
	made, err := f.Stat()
	err = cmp.Or(err, f.Close())
	m.recv.step("claimed")
	if err == nil {
		err = m.recv.setTime(dest, mark)
	}
	info, lerr := os.Lstat(dest)
	empty := lerr == nil && info.Mode().IsRegular() && info.Size() == 0
	if err == nil && empty && keeps(info.ModTime(), mark) {
		m.recv.step("marked")
		return nil
	}
	if empty && made != nil && os.SameFile(info, made) && info.ModTime().Equal(made.ModTime()) {
		_ = os.Remove(dest)
	}
	err = cmp.Or(err, lerr, errors.New("the time it was given is not the time it has"))
	logger.Error("the library's storage does not keep the mark of a new file", "err", pathless(err))
	return errCannotPlace
}

// proveClaim tries what takePath does, in a session's new folder in the library: a
// claim is made where nothing is and kept from what is there, and a file lands on it
// with the time it was given.
func (m *Manager) proveClaim(root, dir string) error {
	from, to := filepath.Join(dir, "a"), filepath.Join(dir, "to")
	defer func() { _, _ = os.Remove(from), os.Remove(to) }()
	if err := os.WriteFile(from, []byte("a"), 0o600); err != nil {
		return classifyStagingError(root, err)
	}
	at := landingTime(m.now())
	err := m.giveTime(from, at)
	if err == nil {
		err = m.markPath(to, newMark())
	}
	if err == nil && !errors.Is(m.markPath(to, newMark()), fs.ErrExist) {
		err = errors.New("a new file was made where one is")
	}
	if err == nil {
		err = m.recv.replace(from, to)
	}
	if err == nil {
		var info fs.FileInfo
		if info, err = os.Lstat(to); err == nil && (info.Size() != 1 || !info.ModTime().Equal(at)) {
			err = errors.New("a renamed file is not the one it was")
		}
	}
	if err == nil {
		return nil
	}
	logger.Error("the library's storage cannot hold a path for a file; refusing what another bridge sends", "root", root, "err", pathless(err))
	return ErrNoReplace
}

// takePath gives the checked copy at from its name, dest: it claims the path, where
// nothing is, and renames the copy over the claim's empty file. Mine is a claim whose
// empty file was found there, and nil without one. It answers fs.ErrExist for a path
// that something came to first. After any other error the empty file is gone too, or
// its claim is still written down. The caller holds the destination's lock.
func (m *Manager) takePath(doc sessionDoc, sid string, fd fileDoc, rec *manifest.UploadReceipt, from, dest string, mine *claim) error {
	if mine != nil {
		rec.ReceivedAt, rec.Proof = mine.ReceivedAt, mine.Proof
		// The copy was made since it was found.
		if info, err := os.Lstat(dest); err != nil {
			return err
		} else if !mine.marks(info) {
			return fs.ErrExist
		}
	} else {
		// Taken before anything is there, so that nothing the storage gets of this
		// file can be from before its receipt.
		rec.ReceivedAt = m.now().UnixNano()
		mine = &claim{Path: rec.Path, FileID: fd.ID, Owner: rec.Owner, Size: rec.Size, SHA256: rec.SHA256,
			ModTimeNS: rec.ModTimeNS, ReceivedAt: rec.ReceivedAt, Proof: rec.Proof, MarkNS: newMark().UnixNano()}
		if err := m.keep(doc, fd.ID+claimSuffix, ".claim-", mine); err != nil {
			logger.Error("the claim of a received file could not be written down", "session", sid, "path", rec.Path, "err", pathless(err))
			return errNoClaim
		}
		m.proof.claimed(dest, sid+"/"+fd.ID)
		m.recv.step("claim written")
		if err := m.markPath(dest, time.Unix(0, mine.MarkNS)); err != nil {
			m.unclaimOrSay(doc, sid, dest, *mine)
			return err
		}
	}
	err := m.recv.replace(from, dest)
	// Storage that is far away can have done what it reports as failed.
	if info, lerr := os.Lstat(dest); err != nil && lerr == nil && mine.landed(info) {
		err = nil
	}
	if err != nil {
		m.unclaimOrSay(doc, sid, dest, *mine)
	}
	return err
}

// keep writes v down in the session's folder, to last a power cut, or leaves nothing
// of that name there. On a platform that syncs no folder the file alone is synced.
func (m *Manager) keep(doc sessionDoc, base, prefix string, v any) error {
	name := doc.path(base)
	b, err := json.Marshal(v)
	if err == nil {
		err = m.recv.durable(m.top(doc), name, b, prefix)
	}
	if errors.Is(err, atomicwrite.ErrNoDirectoryBarrier) {
		err = atomicwrite.WriteBytesInExisting(name, b, prefix)
	}
	if err != nil {
		_ = os.Remove(name) // one that landed and was not synced says nothing
	}
	return err
}

// claimOf is the claim one of the session's files has made, nil where it has none. In
// a library's own folder, where no such session lies, there is none.
func claimOf(doc sessionDoc, fid string) (*claim, error) {
	if !doc.staged() {
		return nil, nil
	}
	var c claim
	err := readJSONFile(doc.path(fid+claimSuffix), &c)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return &c, nil
}

// claimsOf is every claim of a session that has not ended, and what kept one from being
// read, which is no fault of the others.
func claimsOf(doc sessionDoc) (out []claim, err error) {
	if _, err := os.Lstat(doc.path(endedName)); err == nil {
		return nil, nil
	}
	entries, err := os.ReadDir(doc.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	for _, e := range entries {
		if fid, ok := strings.CutSuffix(e.Name(), claimSuffix); ok {
			c, why := claimOf(doc, fid)
			if c != nil {
				out = append(out, *c)
			}
			err = cmp.Or(err, why)
		}
	}
	return out, err
}

// lookAfter sees to a claim that a stop has left. A file that landed gets its receipt,
// where the database has none of it, by its size and its time, as from a finished list
// (regain). With last set the session goes, and gives up the claim. A library that is
// away says nothing of either, so there the claim stays.
func (m *Manager) lookAfter(ctx context.Context, doc sessionDoc, sid string, c claim, last bool) error {
	clean, err := ValidateRelPath(c.Path)
	dest := filepath.Join(doc.Root, filepath.FromSlash(clean))
	if err != nil || AssertRootContains(doc.Root, dest) != nil {
		return nil // no commit has claimed such a path
	}
	defer m.destLocks.lock(destLockKey(dest))()
	if err := m.stands(doc.Root, clean); err != nil {
		return err
	}
	info, err := os.Lstat(dest)
	if err == nil && c.landed(info) {
		have, err := m.receipts.UploadReceipts(ctx, doc.Root, []string{clean})
		if rec, ok := have[clean]; err == nil && (!ok || !isOf(rec, info)) {
			rec = c.receipt(doc.Root, sid)
			rec.Proof = m.proofKind(doc.Root, rec.Proof)
			err = m.receipts.PutUploadReceipt(ctx, rec)
		}
		if err != nil {
			return fmt.Errorf("%w: %w", errIndex, err)
		}
	} else if err != nil && !fsutil.NotThere(err) {
		return err
	} else if err := m.stands(doc.Root, clean); err != nil {
		return err
	}
	m.proof.leaves(sid + "/" + c.FileID) // its receipt counts, or nothing is there to count
	if last {
		return m.unclaim(doc, sid, dest, c)
	}
	return nil
}

// mayStand is whether a file that was not received can be in its place all the same: its
// claim is written down, and a look finds the claim's file, or does not tell. The caller
// holds the destination's lock.
func (m *Manager) mayStand(doc sessionDoc, fid, dest string) bool {
	c, err := claimOf(doc, fid)
	if c == nil {
		return err != nil
	}
	info, err := os.Lstat(dest)
	if err != nil && !fsutil.NotThere(err) {
		return true
	}
	return err == nil && c.landed(info) || m.stands(doc.Root, c.Path) != nil
}

// lookAgain looks after the files of a session that are there without their receipts, or
// may be, and still count in the backlog (lookAfter). It is the pass's, as regain is:
// a commit reads such a file (meet).
func (m *Manager) lookAgain(ctx context.Context, doc sessionDoc, sid string) (err error) {
	for _, fd := range doc.Files {
		if m.proof.entered(sid + "/" + fd.ID) {
			c, why := claimOf(doc, fd.ID)
			if c != nil {
				why = m.lookAfter(ctx, doc, sid, *c, false)
			}
			err = cmp.Or(err, why)
		}
	}
	return err
}

// sayEmpty logs where an empty file lies that a stop of this bridge may have left. It
// is not known to be the bridge's own, so nothing removes it.
func sayEmpty(sid, rel string) {
	logger.Warn("an empty file is in the way of an upload that is not known to have made it", "session", sid, "path", rel)
}

// unclaim gives a claim up: its empty file goes, known by its mark, and whatever else is
// at its path stays. The record goes last, and only once the path was looked at in a
// library that is there. The caller holds the destination's lock.
func (m *Manager) unclaim(doc sessionDoc, sid, dest string, c claim) error {
	if err := m.stands(doc.Root, c.Path); err != nil {
		return err
	}
	info, err := os.Lstat(dest)
	if err == nil && c.marks(info) {
		err = os.Remove(dest)
	} else if err == nil && info.Mode().IsRegular() && info.Size() == 0 && !c.landed(info) {
		sayEmpty(sid, c.Path)
	}
	if err != nil && !fsutil.NotThere(err) {
		return err
	}
	if err := m.stands(doc.Root, c.Path); err != nil {
		return err
	}
	if err := os.Remove(doc.path(c.FileID + claimSuffix)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	m.proof.unclaimed(sid + "/" + c.FileID)
	return nil
}

// unclaimOrSay is unclaim for a commit whose file did not land. A claim that stays is
// seen to by the session's next commit or its end.
func (m *Manager) unclaimOrSay(doc sessionDoc, sid, dest string, c claim) {
	if err := m.unclaim(doc, sid, dest, c); err != nil {
		logger.Warn("the claim of a file that did not land is still there", "session", sid, "path", c.Path, "err", pathless(err))
	}
}

// taken is why a path where nothing is takes no file of who's, a session's and a file's
// id, and empty where it does. The storage shows a path, a size and a time, so two
// files that waited for its word at one path could not be told apart. It is asked with
// the destination's lock held, and for a library the proof document speaks for alone.
func (m *Manager) taken(ctx context.Context, root, rel, dest, who string) (string, error) {
	if !m.proves(root) {
		return "", nil
	}
	receipts, err := m.receipts.UploadReceipts(ctx, root, []string{rel})
	if err != nil {
		return "", fmt.Errorf("%w: %w", errIndex, err)
	}
	if rec, ok := receipts[rel]; ok && m.waits(rec) {
		return reasonWaits, nil
	}
	if by := m.proof.claimant(dest); by != "" && by != who {
		return reasonClaimed, nil
	}
	return "", nil
}
