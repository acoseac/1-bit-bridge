package upload

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/text/unicode/norm"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// This file, receiver_commit.go and receiver_pass.go are what a bridge does with
// the music another bridge sends it (backlog B2023).
//
// Whoever reads "copied" at the sending bridge may delete the only other copy.
// So a file is called stored only where this bridge received or read its bytes
// itself, names their SHA-256, and has synced the file and every folder from its
// own up to the library's, or, on a mount of remote storage, where the storage has
// shown the file (receiver_proof.go). Every doubt goes the other way: received,
// present or absent. And nothing the library holds is ever replaced, renamed or
// removed.

// The states a file is answered with. A question (Receiver.Check) answers with
// the first six, a commit (Receiver.Commit) with the last four.
const (
	StateRefused  = "refused"  // the bridge would not take a file of that name or size
	StateAbsent   = "absent"   // nothing is there
	StateConflict = "conflict" // something else is there
	StatePresent  = "present"  // a file of that size is there, and no receipt is of it
	StateReceived = "received" // a receipt is of it; its folders are not synced yet, or its storage has not shown it
	StateStored   = "stored"   // a receipt is of it, and it and its folders are synced, or its storage has shown it
	StateExists   = "exists"   // something was there already, and stays as it was
	StateFailed   = "failed"   // it is not in the library, or not known to be
)

var (
	// ErrNoReplace refuses a session where no file could be brought in without
	// the risk of replacing one.
	ErrNoReplace = errors.New("upload: the library's storage has no rename that replaces nothing")
	// ErrNotDurable refuses a session whose files, or whose finished list, would
	// not last a power cut.
	ErrNotDurable = errors.New("upload: the library's storage, or the one uploads are prepared on, does not say that it keeps what is written to it")
	// ErrLibraryUnreadable is a library that is there and does not say what it
	// holds, which is never taken for a file that is not there.
	ErrLibraryUnreadable = errors.New("upload: the library cannot be read")
	// ErrNotEnded is a commit whose files are all in the library while the list
	// that says so could not be written. The session stays, and its next commit
	// says it again.
	ErrNotEnded = errors.New("upload: the finished list could not be written")

	// errAnothers is ErrNotFound for a session that is there and is somebody
	// else's. Only this package tells the two apart.
	errAnothers = fmt.Errorf("%w", ErrNotFound)
)

// Receipts keeps what this bridge knows of the files other bridges sent it:
// the library index, manifest.Store.
type Receipts interface {
	PutUploadReceipt(ctx context.Context, r manifest.UploadReceipt) error
	MarkUploadStored(ctx context.Context, r manifest.UploadReceipt, at time.Time) (bool, error)
	UploadReceipts(ctx context.Context, root string, paths []string) (map[string]manifest.UploadReceipt, error)
	UnstoredUploadReceipts(ctx context.Context, root, after string, limit int) ([]manifest.UploadReceipt, error)

	// Those that wait for the proof document (WithReceiverProof).
	ProveUploadsByDocument(ctx context.Context, root string) (int64, error)
	UnprovenUploads(ctx context.Context, root string) (bytes, oldest int64, err error)
	UnprovenUploadReceipts(ctx context.Context, root string, receivedAt int64, path string, limit int) ([]manifest.UploadReceipt, error)
	DropUploadReceipt(ctx context.Context, r manifest.UploadReceipt) (bool, error)
}

// WithReceipts names where the receipts are kept, which a Receiver needs.
func WithReceipts(r Receipts) Option { return func(m *Manager) { m.receipts = r } }

// receiving is how a receiver's files reach the disk: the functions named here
// but in a test.
type receiving struct {
	write    func(f *os.File, b []byte) (int, error)               // os.File.Write: what a chunk brings, the console's too
	rename   func(from, to string) error                           // fsutil.RenameNoReplace
	open     func(name string) (*os.File, error)                   // openToSync
	syncFile func(f *os.File) error                                // os.File.Sync
	syncDir  func(name string) error                               // fsutil.SyncParentDir: the folder name lies in
	durable  func(top, name string, b []byte, prefix string) error // atomicwrite.WriteBytesDurable
	probe    func(top, name string) error                          // atomicwrite.ProbeDurable
	step     func(name string)                                     // told what a commit has done so far; a test's
	lstat    func(name string) (fs.FileInfo, error)                // os.Lstat: whether the storage takes a name (unplaceable)

	// With a proof document alone (WithReceiverProof), how a file gets its name.
	claim   func(name string) (*os.File, error)   // claimPath: a new, empty file, never one that is there
	setTime func(name string, at time.Time) error // setModTime
	replace func(from, to string) error           // atomicwrite.RenameWithRetry

	// lost is every file whose sync has failed, as lostFile: a second sync would
	// vouch for bytes the disk may not have.
	lost *sync.Map
}

// lostFile is a file of receiving.lost. One in the library goes by the key of its
// destination's lock (destLockKey), which two spellings of one path share, and by
// its time; a staged one goes by its path alone.
type lostFile struct {
	at        string
	modTimeNS int64
}

func newReceiving() receiving {
	return receiving{
		write:    (*os.File).Write,
		rename:   fsutil.RenameNoReplace,
		open:     openToSync,
		syncFile: (*os.File).Sync,
		syncDir:  fsutil.SyncParentDir,
		durable:  atomicwrite.WriteBytesDurable,
		probe:    atomicwrite.ProbeDurable,
		step:     func(string) {},
		lstat:    os.Lstat,
		claim:    claimPath,
		setTime:  setModTime,
		replace:  atomicwrite.RenameWithRetry,
		lost:     new(sync.Map),
	}
}

// Receiver is the Manager as one upload token has it: the sessions begun with
// that token, and nobody else's. The console has the Manager itself, which shows
// it the sessions that have no owner. One Manager serves both, so that the locks
// on a destination, the hold on a session and the count of a limited library are
// one too.
type Receiver struct {
	m     *Manager
	owner string
}

// Receiver is the view of the upload token whose id is owner. An empty id is
// nobody's, and never the console's.
func (m *Manager) Receiver(owner string) *Receiver {
	if owner == "" {
		owner = "-"
	}
	return &Receiver{m: m, owner: owner}
}

// Create begins a session in the first configured root, whose folder has to be
// there. Storage that cannot do what a commit needs is refused here, before
// anything is sent (ErrNoReplace, ErrNotDurable).
func (r *Receiver) Create(decls []FileDecl) (*Session, error) {
	return r.m.create(decls, CreateOptions{}, r.owner)
}

// List is every session of this owner that has not ended. None at all is asked
// of the library too, which can be away with the sessions on it.
func (r *Receiver) List() ([]*Session, error) {
	out, err := r.m.list(r.owner)
	if len(out) == 0 && err == nil {
		err = r.m.guard(r.m.roots())
	}
	return out, err
}

// Get is one of them. A session that has ended is not found: its commit, asked
// again, says what became of it.
func (r *Receiver) Get(sid string) (*Session, error) { return r.m.get(sid, r.owner) }

// File is Get for one file. A session can have thousands, each with a record of its
// own on the disk, so a chunk's answer asks for no more than its file.
func (r *Receiver) File(sid, fid string) (FileStatus, error) {
	doc, err := r.m.live(sid, r.owner)
	if err != nil {
		return FileStatus{}, err
	}
	i := slices.IndexFunc(doc.Files, func(f fileDoc) bool { return f.ID == fid })
	if i < 0 {
		return FileStatus{}, ErrNotFound
	}
	return doc.status(doc.Files[i]), nil
}

// WriteChunk is Manager.WriteChunk for a session of this owner.
func (r *Receiver) WriteChunk(sid, fid string, offset int64, body io.Reader, digest []byte, length int64) (int64, error) {
	return r.m.writeOwned(sid, r.owner, fid, offset, body, digest, length)
}

// Abandon is Manager.Abandon for a session of this owner.
func (r *Receiver) Abandon(sid string) error { return r.m.abandon(sid, r.owner) }

// mkdirBelowRoot makes a session's folder and the one it lies in, and never the
// library's above them, which os.MkdirAll would.
func mkdirBelowRoot(dir string, perm fs.FileMode) error {
	if err := os.Mkdir(filepath.Dir(dir), perm); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return os.Mkdir(dir, perm)
}

// proveNoReplace tries the rename a commit ends with, in a session's new folder
// in the library: a file goes to a name that is free, and a second one is kept
// from it. The free name first, since a kernel can refuse a taken one before it
// asks the storage whether it knows such a rename at all.
func (m *Manager) proveNoReplace(root, dir string) error {
	a, b, to := filepath.Join(dir, "a"), filepath.Join(dir, "b"), filepath.Join(dir, "to")
	defer func() {
		for _, name := range []string{a, b, to} {
			_ = os.Remove(name)
		}
	}()
	for _, name := range []string{a, b} {
		if err := os.WriteFile(name, []byte(name[len(name)-1:]), 0o600); err != nil {
			return classifyStagingError(root, err)
		}
	}
	err := m.recv.rename(a, to)
	if err == nil {
		if err = m.recv.rename(b, to); errors.Is(err, fs.ErrExist) {
			return nil
		}
	} else if !errors.Is(err, fsutil.ErrNoReplaceUnsupported) {
		return classifyStagingError(root, err)
	}
	logger.Error("the library's storage has no rename that replaces nothing; refusing what another bridge sends", "root", root, "err", err)
	return ErrNoReplace
}

// proveDurable asks whether the storage of top keeps what is written to it, in a
// session's new folder there: the library's, where the files end, and the one the
// session lies on, where its finished list does (end).
func (m *Manager) proveDurable(top, dir string) error {
	err := m.recv.probe(top, filepath.Join(dir, endedName))
	if err == nil || errors.Is(err, atomicwrite.ErrNoDirectoryBarrier) {
		return nil
	}
	logger.Error("this storage does not say that it keeps what is written to it; refusing what another bridge sends", "dir", top, "err", err)
	return ErrNotDurable
}

// Capacity is what a session could declare now.
type Capacity struct {
	// Available is the most bytes, never below 0, and nil where that cannot be
	// told: not known is neither none nor enough.
	Available       *int64
	MaxFileBytes    int64
	MaxSessionFiles int
	ChunkBytes      int64
}

// Capacity answers from what a create would ask (checkSpace, checkLimit). A
// library with a limit is counted for it, since a kept count may only say yes. That
// can take minutes, and who asks meanwhile shares the count.
func (r *Receiver) Capacity() (*Capacity, error) {
	m := r.m
	root, err := m.resolveRoot("")
	if err == nil {
		err = m.stands(root)
	}
	if err != nil {
		return nil, err
	}
	out := &Capacity{MaxFileBytes: m.cfg.MaxFileBytes, MaxSessionFiles: m.cfg.MaxSessionFiles, ChunkBytes: m.cfg.ChunkBytes}
	if free, err := m.available(root); err != nil {
		logger.Error("how much room there is cannot be told", "root", root, "err", fsutil.ErrorWithoutPath(err))
	} else {
		free = max(free, 0)
		out.Available = &free
	}
	return out, nil
}

// available is the most bytes of a session that checkSpace and checkLimit would
// both take. It can be less than nothing.
func (m *Manager) available(root string) (int64, error) {
	free, err := m.freeBytes(root)
	if err != nil {
		return 0, err
	}
	free -= m.cfg.MinFreeBytes
	if m.stagingDir != "" {
		if one, err := m.oneVolume(m.stagingDir, root); err != nil {
			return 0, err
		} else if one {
			free /= 2 // each file is there twice until its commit is over
		} else if there, err := m.freeBytes(m.stagingDir); err != nil {
			return 0, err
		} else {
			free = min(free, there-m.cfg.MinFreeBytes)
		}
	}
	if m.limit.file != "" {
		limit, err := m.limit.read(m.limit.file)
		if err != nil {
			return 0, err
		}
		roots := slices.Clone(m.roots())
		count, err, _ := m.limit.asked.Do(strings.Join(roots, "\x00"), func() (any, error) { return m.countLibrary(roots) })
		if err != nil {
			return 0, err
		}
		free = min(free, limit-count.(int64))
	}
	return free, nil
}

// FileQuery is a file a sender asks about: its path below the library's folder,
// and its size.
type FileQuery struct {
	Path string
	Size int64
}

// FileAnswer is what is known of one file. Size is the size its session
// declared, and SHA256 is named with StateStored and StateReceived alone.
type FileAnswer struct {
	Path   string
	Size   int64
	State  string
	SHA256 string
	Reason string // in words, and with no path of the host
}

// Check says what the library holds at each path, in the order asked. It names
// no other place where the same song lies.
//
// A receipt answers for its file while the file has the size and the time the
// receipt says, whichever token sent it. One that is not stored yet is tried
// again here (settle).
//
// A library that is not there or cannot be read fails the whole question. It is
// asked for before the first look and after the last: with the volume gone every
// file would read as absent.
func (r *Receiver) Check(ctx context.Context, files []FileQuery) ([]FileAnswer, error) {
	m := r.m
	if err := m.ready(ctx); err != nil {
		return nil, err
	}
	root, err := m.resolveRoot("")
	if err != nil {
		return nil, err
	}
	out := make([]FileAnswer, len(files))
	asked := make([]string, 0, len(files))
	for i, f := range files {
		out[i] = FileAnswer{Path: f.Path, Size: f.Size, Reason: m.unfit(root, f)}
		if out[i].Reason != "" {
			out[i].State = StateRefused
		} else {
			asked = append(asked, f.Path)
		}
	}
	if err := m.stands(root, asked...); err != nil {
		return nil, err
	}
	receipts, err := m.receipts.UploadReceipts(ctx, root, asked)
	if err != nil {
		return nil, err
	}
	folders, synced := map[string]bool{}, map[string]error{}
	for i, f := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if a := &out[i]; a.State == "" {
			info, what, err := look(root, f.Path, folders)
			rec, known := receipts[f.Path]
			switch {
			case err == nil && what == nothing && known && m.proves(root) && m.waits(rec):
				a.State, a.Reason = StateConflict, reasonWaits
			case err == nil && what == nothing || errors.Is(err, syscall.ENAMETOOLONG):
				if a.State, a.Reason = StateAbsent, m.unplaceable(root, f.Path); a.Reason != "" {
					a.State = StateRefused
				}
			case err != nil:
				return nil, unreadable(root, f.Path, err)
			case what != regular:
				a.State, a.Reason = StateConflict, what.String()
			case info.Size() != f.Size:
				a.State, a.Reason = StateConflict, fmt.Sprintf("a file of %d bytes is there", info.Size())
			case known && fits(rec, info):
				*a = m.byReceipt(ctx, rec, synced)
			default:
				a.State = StatePresent
			}
		}
	}
	if err := m.stands(root, asked...); err != nil {
		return nil, err
	}
	return out, nil
}

// unfit is why the bridge would not take a file, and empty where it would. Its
// words name no path of the host.
func (m *Manager) unfit(root string, f FileQuery) string {
	clean, err := ValidateRelPath(f.Path)
	switch {
	case err != nil:
		return strings.TrimPrefix(err.Error(), ErrInvalidPath.Error()+": ")
	case !norm.NFC.IsNormalString(clean):
		return reasonNotNFC
	case m.dataDir.Names(root, filepath.Join(root, filepath.FromSlash(clean))):
		return reasonInDataDir
	}
	return m.unfitSize(f.Size)
}

// unplaceable is why no commit could bring the file rel into root, whatever was sent
// of it, and empty where nothing says so: a name longer than the storage takes, or a
// folder on another disk, which no rename reaches. A folder that is not there yet
// says nothing of a name in it, so the longest of the names is asked of the root as
// well. A file that is there is met by the commit, which then places nothing.
func (m *Manager) unplaceable(root, rel string) string {
	dest := filepath.Join(root, filepath.FromSlash(rel))
	_, err := m.recv.lstat(dest)
	if err == nil {
		return ""
	}
	longest := slices.MaxFunc(strings.Split(rel, "/"), func(a, b string) int { return len(a) - len(b) })
	_, inRoot := m.recv.lstat(filepath.Join(root, longest))
	if errors.Is(errors.Join(err, inRoot), syscall.ENAMETOOLONG) {
		return reasonTooLong
	}
	if one, err := m.oneVolume(filepath.Dir(dest), root); err == nil && !one {
		return reasonOtherDisk
	}
	return ""
}

// Why a file is not taken, in words that name no path of the host. The first refuses
// a second spelling of a name: a Mac's file system hands out the decomposed one, and
// one song would lie here under both.
const (
	reasonNotNFC    = "the name is not in Unicode's composed form (NFC)"
	reasonInDataDir = "it leads into the bridge's own folder"
	reasonTooLong   = "the library's storage does not take a name that long"
	reasonOtherDisk = "the destination is on another disk than its library folder"
)

// stands refuses what would answer for a library, or write to one, that is not
// there. It asks the look the console's writers ask (WithRootGuard) of the root
// that owns each path, and for the root's own folder besides: the console's
// first upload makes that, and a receiver never does.
func (m *Manager) stands(root string, rels ...string) error {
	paths := make([]string, 0, len(rels)+1)
	paths = append(paths, filepath.Join(root, StagingDirName))
	for _, rel := range rels {
		paths = append(paths, filepath.Join(root, filepath.FromSlash(rel)))
	}
	if err := m.guard(paths); err != nil {
		return err
	}
	return rootStands(root)
}

// rootStands is the second half of stands.
func rootStands(root string) error {
	info, err := os.Stat(root)
	switch {
	case err == nil && info.IsDir():
		return nil
	case err == nil || errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("the %w: its folder is not there", manifest.ErrRootNotMounted)
	}
	return unreadable(root, "", err)
}

// unreadable logs why rel in root could not be looked at, and is
// ErrLibraryUnreadable.
func unreadable(root, rel string, err error) error {
	// rel is a client's text. It holds no line break once ValidateRelPath has let it
	// through; written as one line here, that does not rest on every caller.
	rel = strings.ReplaceAll(strings.ReplaceAll(rel, "\n", `\n`), "\r", `\r`)
	logger.Error("the library cannot be read", "root", root, "path", rel, "err", fsutil.ErrorWithoutPath(err))
	return ErrLibraryUnreadable
}

// standing is what a look at a path finds.
type standing int

const (
	nothing standing = iota // neither the file nor, perhaps, a folder on its way
	regular                 // a regular file
	other                   // a folder, a link or a device
	blocked                 // a file or a link where one of its folders would be
)

func (s standing) String() string {
	switch s {
	case nothing:
		return "nothing is there"
	case regular:
		return "a file is there already"
	case other:
		return "a folder or a link is there"
	}
	return "a file or a link is where one of its folders would be"
}

// look says what is at rel in root. It follows no link below the root, at the
// file or on its way, as no scan does: what lies behind one is not the
// library's, and a file placed there would not be found. It looks through the
// root's own handle, so no path, and no folder swapped for a link in between, leads
// it out of the root. folders holds the folders of root the same request has looked
// at before.
func look(root, rel string, folders map[string]bool) (fs.FileInfo, standing, error) {
	dir, err := fsutil.OpenRoot(root)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nothing, nil // stands is what says that a root is gone
	case err != nil:
		return nil, nothing, err
	}
	defer dir.Close()
	at, rest, deeper := "", rel, true
	for deeper {
		var name string
		name, rest, deeper = strings.Cut(rest, "/")
		at = filepath.Join(at, name)
		if deeper && folders[at] {
			continue
		}
		info, err := dir.Lstat(at)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil, nothing, nil
		case err != nil:
			return nil, nothing, err
		case !deeper && info.Mode().IsRegular():
			return info, regular, nil
		case !deeper:
			return info, other, nil
		case !info.IsDir():
			return info, blocked, nil
		}
		folders[at] = true
	}
	return nil, nothing, nil // not reached: the last part has answered
}

// fits is whether a receipt is of the file info describes. One without a digest is
// no receipt (syncThere).
func fits(rec manifest.UploadReceipt, info fs.FileInfo) bool {
	return rec.SHA256 != "" && isOf(rec, info)
}

// isOf is whether rec is about the file info describes, a receipt or not.
func isOf(rec manifest.UploadReceipt, info fs.FileInfo) bool {
	return rec.Size == info.Size() && rec.ModTimeNS == info.ModTime().UnixNano()
}

// stillFits is whether a receipt is of what is at its path now.
func stillFits(rec manifest.UploadReceipt) bool { return rec.SHA256 != "" && stillOf(rec) }

// stillOf is whether rec is about what is at its path now, a receipt or not.
func stillOf(rec manifest.UploadReceipt) bool {
	info, err := os.Lstat(fileOf(rec))
	return err == nil && info.Mode().IsRegular() && isOf(rec, info)
}

// fileOf is where a receipt's file is.
func fileOf(rec manifest.UploadReceipt) string {
	return filepath.Join(rec.Root, filepath.FromSlash(rec.Path))
}

// byReceipt answers for a file its receipt fits.
func (m *Manager) byReceipt(ctx context.Context, rec manifest.UploadReceipt, synced map[string]error) FileAnswer {
	a := FileAnswer{Path: rec.Path, Size: rec.Size, State: StateStored, SHA256: rec.SHA256}
	if rec.StoredAt == 0 {
		if done, err := m.settle(ctx, rec, synced); !done {
			a.State, a.Reason = StateReceived, notStored(err)
			if errors.Is(err, errIndex) && ctx.Err() == nil {
				logger.Error("a received file could not be written down as stored", "session", rec.Session, "path", rec.Path, "err", err)
			}
		}
	}
	return a
}

// notStored says in words why a file is received and not stored. The database's
// own are for the log.
func notStored(err error) string {
	switch {
	case err == nil:
		return "it is not known yet to be synced to the disk"
	case errors.Is(err, errIndex):
		return errIndex.Error()
	case errors.Is(err, errNotProved):
		return errNotProved.Error()
	}
	return "its folder could not be synced to the disk yet: " + pathless(err)
}

// settle has a received file called stored, once its folders are synced. The
// file is looked at before that and after, so the folders are the ones that hold
// it. False is no failure of the file: it stays received.
func (m *Manager) settle(ctx context.Context, rec manifest.UploadReceipt, synced map[string]error) (bool, error) {
	if !stillFits(rec) {
		return false, nil
	}
	if err := m.syncUp(rec, synced); err != nil || !stillFits(rec) {
		return false, err
	}
	done, err := m.receipts.MarkUploadStored(ctx, rec, m.now())
	if err != nil {
		err = fmt.Errorf("%w: %w", errIndex, err)
	}
	return done, err
}

// syncUp syncs every folder from the file's own up to the root, the root's too:
// always the whole chain, since nothing remembers which of them is new. synced
// holds the answers of a request that read its receipts, and so found their
// files in place, before its first sync; without one each folder is synced here.
// No sync does it for a file that waits for the proof document (errNotProved).
func (m *Manager) syncUp(rec manifest.UploadReceipt, synced map[string]error) error {
	if m.byProof(rec) {
		return errNotProved
	}
	top := filepath.Clean(rec.Root)
	for at := fileOf(rec); at != top && at != filepath.Dir(at); at = filepath.Dir(at) {
		dir := filepath.Dir(at)
		err, known := synced[dir]
		if !known {
			err = m.recv.syncDir(at)
			if synced != nil {
				synced[dir] = err
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}
