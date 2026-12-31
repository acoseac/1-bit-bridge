package upload

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// endedName is the finished list of a receiver's session, in the session's own
// folder. A session that has one has ended: it is in no list, takes no chunk and
// holds no staged bytes. Only its commit, asked again, still finds it.
const endedName = "ended.json"

// endedLife is how long a sender that lost the answer can ask for it again.
const endedLife = 7 * 24 * time.Hour

// endedList is what endedName holds, the files in the session's order.
type endedList struct {
	EndedAt time.Time   `json:"endedAt"`
	Files   []endedFile `json:"files"`
}

// endedFile is one file of a session that ended. One with no digest was in the
// library before, or the disk did not take it there (StateExists), and has no
// receipt.
type endedFile struct {
	Path       string `json:"path"`
	Size       int64  `json:"size"`
	SHA256     string `json:"sha256,omitempty"`
	ModTimeNS  int64  `json:"mtimeNs,omitempty"`
	ReceivedAt int64  `json:"receivedAt,omitempty"`
	Proof      int    `json:"proof,omitempty"` // manifest.UploadReceipt.Proof
}

// Received is what a receiver's commit answers.
type Received struct {
	Root     string
	Files    []FileAnswer // every file of the session, in its order
	ScanDirs []string     // library-relative folders that hold one of them now
}

// Why a file is not in the library, or not known to be, beside what the console's
// commit says.
var (
	errBlocked     = errors.New(blocked.String())
	errNotSynced   = errors.New("the disk did not take its bytes, so it has to be sent again")
	errCopyLost    = errors.New("the library's disk did not keep the copy that was made of it; commit again")
	errCannotPlace = errors.New("the library's storage cannot place a file without the risk of replacing one")
	errIndex       = errors.New("the bridge's own database could not be asked or written")
	errNoReceipt   = fmt.Errorf("%w; commit again", errIndex)
)

// Commit brings the files of a session of this owner into the library, and
// answers for every one of them, failed ones too. The session ends once none has
// failed, with its finished list in its folder; until then its next commit tries
// the failed ones again. A commit asked again on an ended session answers from
// that list, each file as it is now.
//
// ctx is the bridge's own and no request's: a commit goes on when its sender
// goes away. Asked beside one that runs it answers ErrCommitRunning, where the
// console's waits: a sender that lost its answer asks again. Beside ErrNotEnded
// the result says what the library gained, for the scan. Where files wait for the
// proof document (WithReceiverProof), a commit at the limit on them answers
// ErrBacklogFull, after all that says whose the session is and whether it has
// ended. One that comes to the limit on its way answers for what it has placed, and
// so does one that has placed a file the database took no receipt of: it places no
// other.
func (r *Receiver) Commit(ctx context.Context, sid string) (*Received, error) {
	m := r.m
	// Before the hold, which would tell somebody else that the session is there
	// and busy.
	if err := m.anothers(sid, r.owner); err != nil {
		return nil, err
	}
	release := m.hold(sid, false)
	if release == nil {
		return nil, ErrCommitRunning
	}
	defer release()
	doc, err := m.findOwned(sid, r.owner)
	if err != nil {
		return nil, err
	}
	if err := doc.going(); errors.Is(err, ErrNotFound) {
		return m.receivedAgain(ctx, doc, sid)
	} else if err != nil {
		return nil, err
	}
	if err := m.ready(ctx, doc.Root); err != nil {
		return nil, err
	}
	res, done, err := m.receiveAll(ctx, doc, sid)
	if err != nil {
		return nil, err
	}
	if len(done) == len(doc.Files) {
		err = m.end(doc, sid, done)
	}
	m.listWaiting(ctx, doc.Root)
	return res, err
}

// receiveAll is a commit's part in the library: the answers, and for the finished list
// each file that has not failed.
//
// With a limit on the library it has the turn of every commit, the console's too, while
// a chunk may take as long as its bytes keep coming. So a chunk of the session is waited
// for before the turn, in it one that came since is not (receiveOne), and the end of the
// session, which takes the locks of its files as well (dropParts), comes after it.
func (m *Manager) receiveAll(ctx context.Context, doc sessionDoc, sid string) (*Received, []endedFile, error) {
	if m.limit.file != "" {
		for _, fd := range doc.Files {
			m.locks.lock(sid + "/" + fd.ID)()
		}
		defer m.limit.turn.lock("")()
	}
	if err := m.mayCommit(doc); err != nil {
		return nil, nil, err
	}
	// One that has a receipt to write goes on, however much waits: that is no new music.
	if !m.proof.entered(sid + "/") {
		if err := m.roomInBacklog(ctx, doc.Root); err != nil {
			return nil, nil, err
		}
	}
	m.limit.moved(doc.Files)
	defer m.limit.moved(nil)

	res := &Received{Root: doc.Root}
	done := make([]endedFile, 0, len(doc.Files))
	stopped, last := 0, false // by the limit on what waits for the proof document, or after a last file, which landed without its receipt
	for _, fd := range doc.Files {
		a, rec := m.receiveOne(ctx, doc, sid, fd, last)
		last = last || m.proof.entered(sid+"/"+fd.ID)
		if err := ctx.Err(); err != nil {
			return nil, nil, err // the bridge stops; what landed is found again
		}
		switch {
		case a.Reason == errNotProved.Error(): // as every file does there
		case a.Reason == errTooMuch.Error() || a.Reason == errAfterThat.Error():
			stopped++
		case a.State == StateFailed || a.State == StateReceived:
			logger.Warn("a received file is not stored", "session", sid, "path", a.Path, "state", a.State, "reason", a.Reason)
		}
		if a.State != StateFailed {
			done = append(done, endedFile{Path: a.Path, Size: a.Size, SHA256: a.SHA256, ModTimeNS: rec.ModTimeNS, ReceivedAt: rec.ReceivedAt, Proof: rec.Proof})
		}
		if dir := path.Dir(a.Path); rec.Path != "" && !slices.Contains(res.ScanDirs, dir) {
			res.ScanDirs = append(res.ScanDirs, dir)
		}
		res.Files = append(res.Files, a)
	}
	if stopped == len(doc.Files) {
		return nil, nil, ErrBacklogFull
	} else if stopped > 0 {
		logger.Info("a commit has stopped where too much waits for the storage to confirm it, or a file has no receipt yet", "session", sid, "filesLeft", stopped)
	}
	slices.Sort(res.ScanDirs)
	return res, done, nil
}

// receiveOne brings one file into the library, or says what is there. A file
// answered as stored or received comes with its receipt, and one that was brought in
// and that the disk did not take there with one that names no digest.
//
// A file that landed and has no receipt, since the database took none, keeps the place
// in the backlog that it was placed with (enter), until the receipt stands or a look
// finds the file gone. Here, in its next commit and in lookAfter it is let go of with the
// destination's lock held, and only after the receipt is written: at no time does
// nothing count the file. With last set such a file came before this one in its commit,
// and no other is placed.
func (m *Manager) receiveOne(ctx context.Context, doc sessionDoc, sid string, fd fileDoc, last bool) (a FileAnswer, rec manifest.UploadReceipt) {
	if err := m.finishEmpty(doc, sid, fd); err != nil {
		return notReceived(fd, err)
	}
	// The lock a chunk of this file takes, which with a limit is not waited for.
	release := m.locks.take(sid+"/"+fd.ID, m.limit.file == "")
	if release == nil {
		return notReceived(fd, errIncomplete)
	}
	defer release()
	st, err := doc.readState(fd.ID)
	if err != nil {
		return notReceived(fd, err)
	}
	// Validated again, as in commitOne: the manifest has been on the disk.
	clean, err := ValidateRelPath(fd.RelPath)
	dest := filepath.Join(doc.Root, filepath.FromSlash(clean))
	if err == nil {
		err = AssertRootContains(doc.Root, dest)
	}
	if err == nil {
		err = m.refuseDataDir(doc.Root, dest)
	}
	if err != nil {
		return notReceived(fd, err)
	}
	// The lock a commit of the console's and a restore take too.
	defer m.destLocks.lock(destLockKey(dest))()
	who := sid + "/" + fd.ID
	defer func() {
		if m.proof.entered(who) && (a.State != StateFailed || !m.mayStand(doc, fd.ID, dest)) {
			m.proof.leaves(who)
		}
	}()

	whole := fileRecordedComplete(st.Offset, fd.Size, st.SHA256)
	mine, err := claimOf(doc, fd.ID)
	if err != nil {
		return notReceived(fd, err)
	}
	info, what, err := look(doc.Root, clean, map[string]bool{})
	marked := err == nil && what == regular && mine != nil && mine.marks(info)
	switch {
	case err != nil:
		return notReceived(fd, err)
	case what == blocked:
		return notReceived(fd, errBlocked)
	case what == other:
		return wasThere(fd, what.String())
	case what == regular && !marked:
		return m.meet(ctx, doc, sid, fd, st, whole, info, mine)
	}
	// Asked again before anything is placed: the session can be from before the setting.
	if why := m.unprovable(doc.Root, clean); why != "" {
		return notReceived(fd, errors.New(why))
	}
	if why, err := m.taken(ctx, doc.Root, clean, dest, who); err != nil {
		return notReceived(fd, err)
	} else if why != "" {
		return wasThere(fd, why)
	}
	if !whole {
		return notReceived(fd, errIncomplete)
	}
	// The empty file of this upload's own claim is taken again for the file it was made
	// for, and else removed. A claim that has nothing at its path is made anew.
	if marked && (mine.SHA256 != st.SHA256 || !m.proves(doc.Root)) {
		if err := m.unclaim(doc, sid, dest, *mine); err != nil {
			return notReceived(fd, err)
		}
		marked = false
	}
	if !marked {
		mine = nil
	}
	if err := m.enter(ctx, doc.Root, who, fd.Size, last); err != nil {
		return notReceived(fd, err)
	}
	return m.place(ctx, doc, sid, fd, st, dest, mine)
}

func notReceived(fd fileDoc, why error) (FileAnswer, manifest.UploadReceipt) {
	return FileAnswer{Path: fd.RelPath, Size: fd.Size, State: StateFailed, Reason: pathless(why)}, manifest.UploadReceipt{}
}

func wasThere(fd fileDoc, why string) (FileAnswer, manifest.UploadReceipt) {
	return FileAnswer{Path: fd.RelPath, Size: fd.Size, State: StateExists, Reason: why}, manifest.UploadReceipt{}
}

// meet answers for a file that is at the path already. It stays as it is, and is
// said to be there, with two exceptions. One this session brought in before has
// its receipt. And where the database knows nothing of the file, while the session
// has a whole file of that size, the file is read and compared once: that finds one
// that landed as the bridge stopped, before its receipt was written. Where the
// proof document speaks for the library, or did as the session began, the claim of
// the file, mine, says which one that is, and since when it can have come to the
// storage. Without a claim nothing is read there, nor in any library where the
// file can be one that another session brought for the document to prove (doubts).
func (m *Manager) meet(ctx context.Context, doc sessionDoc, sid string, fd fileDoc, st fileState, whole bool, info fs.FileInfo, mine *claim) (FileAnswer, manifest.UploadReceipt) {
	receipts, err := m.receipts.UploadReceipts(ctx, doc.Root, []string{fd.RelPath})
	if err != nil {
		logger.Error("the receipts cannot be read", "session", sid, "path", fd.RelPath, "err", err)
		return notReceived(fd, errNoReceipt)
	}
	rec, known := receipts[fd.RelPath]
	if known && rec.Session == sid && fits(rec, info) {
		return m.byReceipt(ctx, rec, nil), rec
	}
	if mine != nil && mine.landed(info) {
		return m.landed(ctx, doc, sid, fd, st, mine.receipt(doc.Root, sid), true)
	}
	if known && isOf(rec, info) {
		return wasThere(fd, regular.String())
	}
	byProof := m.proofKind(doc.Root, doc.Proof) == manifest.ProofDocument ||
		m.doubts(ctx, doc.Root, filepath.Join(doc.Root, filepath.FromSlash(fd.RelPath)))
	if byProof && info.Size() == 0 {
		sayEmpty(sid, fd.RelPath)
		return wasThere(fd, reasonEmpty)
	}
	if !whole || info.Size() != fd.Size || byProof {
		return wasThere(fd, regular.String())
	}
	return m.landed(ctx, doc, sid, fd, st, m.receiptFor(doc, sid, fd, st), true)
}

// landed answers for a file that is in its place, once it is synced there: one that
// this commit has just renamed, or, with read set, one that was met there and is read
// and compared. One that the disk does not take is there and no more, and the session
// holds it no longer, so that it is compared no second time. What can pass, as when no
// handle is left to open the file with, is a failure, which the next commit goes over.
// That the bridge may not read a file lasts; but one that waits for the proof document is
// a failure then too, since the session must not end without the receipt of what its claim
// has brought.
func (m *Manager) landed(ctx context.Context, doc sessionDoc, sid string, fd fileDoc, st fileState, rec manifest.UploadReceipt, read bool) (FileAnswer, manifest.UploadReceipt) {
	err := m.syncThere(ctx, &rec, read)
	switch {
	case err == nil:
		m.recv.step("synced in place")
		return m.writeDown(ctx, fd, rec)
	case errors.Is(err, errNotSynced):
		if kept := m.startOver(doc, fd, st, fileOf(rec), err); !errors.Is(kept, err) {
			logger.Error("that a file starts over could not be written down", "session", sid, "path", fd.RelPath, "err", pathless(kept))
		}
		if !read {
			a, _ := wasThere(fd, "it is in its place now, but the disk did not take its bytes")
			rec.SHA256 = ""
			return a, rec
		}
	case errors.Is(err, errPartChanged) && !read:
		return wasThere(fd, "another file came to this path")
	case !errors.Is(err, errPartChanged) && (!errors.Is(err, fs.ErrPermission) || m.byProof(rec)):
		return notReceived(fd, err)
	}
	return wasThere(fd, regular.String())
}

// receiptFor begins the receipt of a file, whose size and time are still to be
// asked of the file itself.
func (m *Manager) receiptFor(doc sessionDoc, sid string, fd fileDoc, st fileState) manifest.UploadReceipt {
	return manifest.UploadReceipt{Root: doc.Root, Path: fd.RelPath, SHA256: st.SHA256, Size: st.Offset,
		Owner: doc.Owner, Session: sid, ReceivedAt: m.now().UnixNano(), Proof: m.proofKind(doc.Root, doc.Proof)}
}

// syncThere syncs the file that is at a receipt's path, and answers nil only for the
// bytes the receipt names. With read set the file is read for that, and gives the
// receipt its time; else it has to have the time of the one that was renamed there.
// It is looked at through the handle that syncs it and by its path, before and after:
// one that another program wrote to, or put there meanwhile (errPartChanged), is not
// the one that was read or renamed.
//
// A file that was synced before its rename is synced here again. Its entry in the
// folder is a new one, and storage can write that with no size and no place of the
// bytes, and add both only as the file itself is written next, as FAT does under
// Linux: no sync of the folder brings them. This is no second try, since the sync
// before has succeeded.
//
// A file whose sync has failed is not tried again while it is the same file: after
// a restart too its bytes may be read from memory alone. The database keeps that,
// as a receipt without a digest, which is none. Its synchronous(NORMAL) is enough
// for it: a power cut that takes the row takes that memory too, and what is read
// then is what the disk holds. Where it refuses the row, this process remembers the
// file (lost), and the session has it no more (startOver).
//
// A file that waits for the proof document is looked at alone (lookThere).
func (m *Manager) syncThere(ctx context.Context, rec *manifest.UploadReceipt, read bool) error {
	if m.byProof(*rec) {
		return m.lookThere(ctx, *rec, read)
	}
	name := fileOf(*rec)
	f, err := m.recv.open(name)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	open, err := f.Stat()
	if err != nil {
		return err
	}
	if read {
		rec.ModTimeNS = open.ModTime().UnixNano()
	}
	same := func() error {
		info, err := os.Lstat(name)
		if err == nil && (!info.Mode().IsRegular() || !os.SameFile(info, open) || !fits(*rec, info)) {
			err = errPartChanged
		}
		return err
	}
	if err := same(); err != nil {
		return err
	}
	this := lostFile{destLockKey(name), rec.ModTimeNS}
	if _, lost := m.recv.lost.Load(this); lost {
		err = errNotSynced
	} else {
		_, err = m.readAndSync(ctx, f, *rec, read)
	}
	if errors.Is(err, errNotSynced) {
		m.recv.lost.Store(this, true)
		none := *rec
		none.SHA256 = ""
		if err := m.receipts.PutUploadReceipt(context.WithoutCancel(ctx), none); err != nil {
			logger.Error("that a file could not be synced could not be written down", "session", rec.Session, "path", rec.Path, "err", err)
		}
	}
	if err == nil {
		err = same()
	}
	return err
}

// openToSync opens a file that is read and synced: for writing too, which
// Windows asks of a handle that syncs, and for reading alone where the bridge may
// do no more.
func openToSync(name string) (*os.File, error) {
	f, err := os.OpenFile(name, os.O_RDWR, 0)
	if errors.Is(err, fs.ErrPermission) {
		f, _, err = fsutil.OpenAsFile(name)
	}
	return f, err
}

// readAndSync reads f, where read is set, and syncs it, and answers what the open
// file says of itself then. Other bytes than the receipt's are errPartChanged, and
// so is a file that was written to meanwhile. A sync that fails is errNotSynced,
// and f is not to be synced again: that can succeed over bytes the first has lost.
func (m *Manager) readAndSync(ctx context.Context, f *os.File, rec manifest.UploadReceipt, read bool) (fs.FileInfo, error) {
	before, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if before.Size() != rec.Size {
		return nil, errPartChanged
	}
	if read {
		if err := sameBytes(ctx, f, rec); err != nil {
			return nil, err
		}
	}
	if err := m.recv.syncFile(f); err != nil {
		logger.Error("a received file could not be synced", "session", rec.Session, "path", rec.Path, "err", fsutil.ErrorWithoutPath(err))
		return nil, errNotSynced
	}
	after, err := f.Stat()
	if err == nil && (after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime())) {
		err = errPartChanged
	}
	return after, err
}

// sameBytes reads f, and answers nil for the bytes the receipt names alone.
func sameBytes(ctx context.Context, f io.Reader, rec manifest.UploadReceipt) error {
	h := sha256.New()
	if _, err := io.CopyBuffer(h, readerUntil{ctx, f}, make([]byte, 1<<20)); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != rec.SHA256 {
		return errPartChanged
	}
	return nil
}

// readerUntil is r until ctx ends, so that a bridge that stops does not wait for
// gigabytes.
type readerUntil struct {
	ctx context.Context
	r   io.Reader
}

func (r readerUntil) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

// place brings a whole staged file to a path where nothing is, by a rename that
// replaces nothing. The bytes are read once more for it: where the session lies
// in the library here, and elsewhere as they are copied into the library
// (copyIn). The size and the time of its receipt are the staged file's, which a
// rename keeps, and never the destination's, where another program can have put
// a file of its own by then.
//
// On a mount of remote storage no rename replaces nothing, and the time of a file that
// was just written can still move. There the copy is given its time, and its name by
// takePath, with all that is slow behind it. Mine is the claim of the file whose empty
// file is at the path, and nil without one.
func (m *Manager) place(ctx context.Context, doc sessionDoc, sid string, fd fileDoc, st fileState, dest string, mine *claim) (FileAnswer, manifest.UploadReceipt) {
	part := doc.path(fd.ID + PartSuffix)
	from, rec := part, m.receiptFor(doc, sid, fd, st)
	_, gone, err := doc.stagedFile(fd.ID)
	if gone {
		err = errPartGone
	} else if _, lost := m.recv.lost.Load(lostFile{at: part}); lost && err == nil {
		err = errNotSynced
	}
	if err == nil && doc.staged() {
		from = filepath.Join(doc.Root, StagingDirName, "."+newID()+".tmp")
		if err = m.reserveStands(doc.Root, st.Offset); err == nil {
			err = m.copyIn(ctx, doc, part, from, dest, st)
		}
		if err == nil {
			defer func() { _ = os.Remove(from) }() // of a copy that landed, nothing is left there
			m.recv.step("copied")
		}
	}
	if err == nil {
		var info fs.FileInfo
		if info, err = m.lastLook(ctx, from, rec, from == part); err == nil {
			rec.ModTimeNS = info.ModTime().UnixNano()
		} else if from != part && (errors.Is(err, errPartChanged) || errors.Is(err, errNotSynced)) {
			err = errCopyLost // which is no fault of the part's
		}
	}
	// The part is of no more use. One whose sync failed is remembered until that is
	// written down, which can fail too.
	if why := err; errors.Is(why, errPartGone) || errors.Is(why, errPartChanged) || errors.Is(why, errNotSynced) {
		if errors.Is(why, errNotSynced) {
			m.recv.lost.Store(lostFile{at: part}, true)
		}
		if err = m.startOver(doc, fd, st, dest, why); errors.Is(err, why) {
			m.recv.lost.Delete(lostFile{at: part})
		}
	}
	if err == nil && m.byProof(rec) {
		at := landingTime(time.Unix(0, rec.ModTimeNS))
		if mine != nil {
			at = time.Unix(0, mine.ModTimeNS)
		}
		rec.ModTimeNS = at.UnixNano()
		err = m.giveTime(from, at)
	}
	// Reading takes long enough for the library to go away.
	if err == nil {
		err = m.stillThere(doc, dest)
	}
	if err == nil {
		err = makeFolders(doc.Root, fd.RelPath)
	}
	if err != nil {
		return notReceived(fd, err)
	}
	m.recv.step("folders made")
	if m.proves(doc.Root) {
		err = m.takePath(doc, sid, fd, &rec, from, dest, mine)
	} else {
		rec.ReceivedAt = m.now().UnixNano()
		err = m.recv.rename(from, dest)
	}
	switch {
	case errors.Is(err, fs.ErrExist):
		return wasThere(fd, "a file came to this path meanwhile")
	case errors.Is(err, fsutil.ErrNoReplaceUnsupported):
		return notReceived(fd, errCannotPlace)
	case err != nil:
		return notReceived(fd, err)
	}
	m.recv.step("renamed")
	a, rec := m.landed(ctx, doc, sid, fd, st, rec, false)
	if from != part && a.SHA256 != "" {
		_ = os.Remove(part)
		m.recv.step("part removed")
	}
	return a, rec
}

// lastLook is readAndSync for the staged file at name, which is closed again: a
// file that is open cannot be renamed on Windows.
func (m *Manager) lastLook(ctx context.Context, name string, rec manifest.UploadReceipt, read bool) (fs.FileInfo, error) {
	f, err := m.recv.open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return m.readAndSync(ctx, f, rec, read)
}

// makeFolders makes the folders of rel that are not there yet, one below the
// other, and never the root. A link in the place of one is not followed.
func makeFolders(root, rel string) error {
	at, rest := root, rel
	for {
		name, more, deeper := strings.Cut(rest, "/")
		if !deeper {
			return nil
		}
		at, rest = filepath.Join(at, name), more
		err := os.Mkdir(at, 0o755)
		if errors.Is(err, fs.ErrExist) {
			var info fs.FileInfo
			if info, err = os.Lstat(at); err == nil && !info.IsDir() {
				err = errBlocked
			}
		}
		if err != nil {
			return err
		}
	}
}

// writeDown writes the receipt of a file that is in its place and synced: as
// stored where all its folders can be synced too, and else as received. A file
// that is no longer the one that was placed gets none, and one the database
// refuses stays where it is: the next commit reads it (meet).
func (m *Manager) writeDown(ctx context.Context, fd fileDoc, rec manifest.UploadReceipt) (FileAnswer, manifest.UploadReceipt) {
	a := FileAnswer{Path: rec.Path, Size: rec.Size, State: StateStored, SHA256: rec.SHA256}
	if err := m.syncUp(rec, nil); err != nil {
		a.State, a.Reason = StateReceived, notStored(err)
	} else {
		rec.StoredAt = m.now().UnixNano()
	}
	m.recv.step("folders synced")
	if err := m.lookThere(ctx, rec, false); m.byProof(rec) && err != nil && !errors.Is(err, errPartChanged) {
		return notReceived(fd, err) // which its claim tells of still
	} else if err != nil {
		return wasThere(fd, "another file came to this path")
	}
	// Written although the bridge stops: the file has landed.
	if err := m.receipts.PutUploadReceipt(context.WithoutCancel(ctx), rec); err != nil {
		logger.Error("a received file's receipt could not be written", "session", rec.Session, "path", rec.Path, "err", err)
		return notReceived(fd, errNoReceipt)
	}
	m.recv.step("receipt written")
	return a, rec
}

// end writes the finished list, to last a power cut, and the session has ended.
// Where it cannot be written the session has not, and its commit is asked again.
func (m *Manager) end(doc sessionDoc, sid string, files []endedFile) error {
	if err := m.keep(doc, endedName, ".ended-", endedList{EndedAt: m.now().UTC(), Files: files}); err != nil {
		logger.Error("the finished list of a received session could not be written", "session", sid, "err", err)
		return ErrNotEnded
	}
	m.recv.step("list written")
	m.dropParts(doc, sid)
	return nil
}

// top is the folder a session's own folder is synced up to: the library's, or
// the one uploads are staged in.
func (m *Manager) top(doc sessionDoc) string {
	if doc.staged() {
		return m.stagingDir
	}
	return doc.Root
}

// going is nil for a session that has not ended, and ErrNotFound for one that
// has. The console's sessions leave nothing behind as they end.
func (d sessionDoc) going() error {
	if d.Owner == "" {
		return nil
	}
	_, err := os.Lstat(d.path(endedName))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err == nil {
		return ErrNotFound
	}
	return err
}

// dropParts removes what an ended session still has staged, and answers whether
// all of it is gone. It takes each file's lock, so that a chunk that comes
// after it finds the session ended. One that is still coming is not waited for,
// since it takes as long as its sender likes: what it writes goes with a later pass.
func (m *Manager) dropParts(doc sessionDoc, sid string) (all bool) {
	all = true
	for _, fd := range doc.Files {
		unlock := m.locks.take(sid+"/"+fd.ID, false)
		if unlock == nil {
			all = false
			continue
		}
		for _, name := range []string{fd.ID + PartSuffix, fd.ID + ".meta", fd.ID + claimSuffix} {
			if err := os.Remove(doc.path(name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				all = false
			}
		}
		unlock()
	}
	m.locks.forgetPrefix(sid + "/")
	m.proof.unclaimed(sid + "/")
	return all
}

// receivedAgain answers for a session that has ended, from its finished list:
// each file as it is now. What another session brought to a path since is answered
// for only where it is the same bytes.
func (m *Manager) receivedAgain(ctx context.Context, doc sessionDoc, sid string) (*Received, error) {
	var list endedList
	if err := readJSONFile(doc.path(endedName), &list); err != nil {
		return nil, err
	}
	if m.now().Sub(list.EndedAt) > endedLife {
		return nil, ErrNotFound
	}
	receipts, paths, err := m.regain(ctx, doc, sid, list)
	if err != nil {
		return nil, err
	}
	res := &Received{Root: doc.Root}
	folders, synced := map[string]bool{}, map[string]error{}
	for _, f := range list.Files {
		fd := fileDoc{RelPath: f.Path, Size: f.Size}
		info, what, err := look(doc.Root, f.Path, folders)
		rec, known := receipts[f.Path]
		var a FileAnswer
		switch {
		case err != nil:
			return nil, unreadable(doc.Root, f.Path, err)
		case what == nothing:
			a, _ = notReceived(fd, errors.New("it is no longer in the library"))
		case what == regular && known && rec.SHA256 == f.SHA256 && fits(rec, info):
			a = m.byReceipt(ctx, rec, synced)
		default:
			a, _ = wasThere(fd, what.String())
		}
		res.Files = append(res.Files, a)
	}
	return res, m.stands(doc.Root, paths...)
}

// regain writes the receipts again that an ended session's list names and the
// database has not, and answers those of all its files, by their paths. The last
// rows can go with a power cut, which the list outlasts. It asks for the library
// first, and only a file that still has the list's size and time gets its
// receipt back, as received and proved as the list says: before it is stored its
// folders are synced again, or the proof document names it. What the database has of
// the file as it is now stays, a failed sync too (syncThere).
func (m *Manager) regain(ctx context.Context, doc sessionDoc, sid string, list endedList) (map[string]manifest.UploadReceipt, []string, error) {
	paths := make([]string, len(list.Files))
	for i, f := range list.Files {
		paths[i] = f.Path
	}
	if err := m.stands(doc.Root, paths...); err != nil {
		return nil, nil, err
	}
	receipts, err := m.receipts.UploadReceipts(ctx, doc.Root, paths)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", errIndex, err)
	}
	for _, f := range list.Files {
		if f.SHA256 == "" {
			continue // it was never this session's
		}
		rec := manifest.UploadReceipt{Root: doc.Root, Path: f.Path, Size: f.Size, ModTimeNS: f.ModTimeNS,
			SHA256: f.SHA256, Owner: doc.Owner, Session: sid, ReceivedAt: f.ReceivedAt, Proof: m.proofKind(doc.Root, f.Proof)}
		have, ok := receipts[f.Path]
		if ok && have.Size == rec.Size && have.ModTimeNS == rec.ModTimeNS && have.SHA256 == rec.SHA256 {
			continue // nothing was lost, and a look at storage far away takes its time
		}
		if ok && stillOf(have) {
			continue
		} else if there, err := stillThere(rec); err != nil {
			return nil, nil, err
		} else if !there {
			continue
		}
		if receipts[f.Path], err = m.regainOne(ctx, rec); err != nil {
			return nil, nil, err
		}
	}
	return receipts, paths, nil
}

// regainOne writes rec, and answers it, or the receipt its file has by now: that is asked
// again under the lock a commit places a file under, which writes one of its own.
func (m *Manager) regainOne(ctx context.Context, rec manifest.UploadReceipt) (manifest.UploadReceipt, error) {
	defer m.destLocks.lock(destLockKey(fileOf(rec)))()
	now, err := m.receipts.UploadReceipts(ctx, rec.Root, []string{rec.Path})
	if have, ok := now[rec.Path]; ok && stillOf(have) {
		return have, nil
	}
	if err == nil {
		var there bool
		if there, err = stillThere(rec); err != nil || !there {
			return rec, err
		}
		err = m.receipts.PutUploadReceipt(ctx, rec)
	}
	if err != nil {
		err = fmt.Errorf("%w: %w", errIndex, err)
	}
	return rec, err
}

// stillThere is stillFits, but for a look that fails at a file the proof document has to
// prove. Taken for one that is not there, it would leave the file without its receipt, and
// then a sync could have it called stored.
func stillThere(rec manifest.UploadReceipt) (bool, error) {
	there, err := isThere(rec)
	if err != nil && rec.Proof == manifest.ProofDocument {
		return false, unreadable(rec.Root, rec.Path, err)
	}
	return there, nil
}
