package upload

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"golang.org/x/text/unicode/norm"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/logging"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/transcode"
)

var logger = logging.Component("upload")

// Sentinels. Callers map these onto status codes; see the admin handlers.
var (
	ErrNotFound       = errors.New("upload: session not found")
	ErrOffsetMismatch = errors.New("upload: offset mismatch")
	ErrDigestMismatch = errors.New("upload: digest mismatch")
	ErrTooLarge       = errors.New("upload: exceeds limit")
	ErrNoSpace        = errors.New("upload: insufficient free space")
	ErrIncomplete     = errors.New("upload: file incomplete")
	ErrUnknownRoot    = errors.New("upload: not a configured library root")
	ErrInvalidPick    = errors.New("upload: the pick is not 64 lowercase hex characters")
	// ErrStagedFileShort means the staged `.part` holds fewer bytes than the
	// durable offset claims — the staged data is gone, so resuming would
	// commit a zero-filled prefix. See resumeOffset.
	ErrStagedFileShort = errors.New("upload: staged file is shorter than the durable offset")

	// ErrLibraryNotWritable is a CONFIGURATION fault, not a server fault, and
	// it is worth its own sentinel because the generic answer is actively
	// unhelpful: every session begins with a folder made inside the library
	// root, wherever it is staged then, so a read-only mount fails it at the
	// first mkdir, and the operator sees "upload failed" with the real cause —
	// "read-only file system" — only in the server log. A read-only library is
	// a perfectly reasonable setup to have and an easy one to forget you chose.
	ErrLibraryNotWritable = errors.New("upload: the library root is not writable")

	// ErrStagingNotWritable is its like for the folder upload.stagingDir names.
	ErrStagingNotWritable = errors.New("upload: the folder upload.stagingDir names is not writable")

	// ErrCommitRunning refuses an abandon, and a receiver's second commit, while
	// the session's commit runs (Manager.hold).
	ErrCommitRunning = errors.New("upload: the session is being finished or removed")
)

// OffsetMismatch carries the offset the server actually holds, so a client
// seeks instead of guessing. It wraps ErrOffsetMismatch.
type OffsetMismatch struct{ Actual int64 }

func (e *OffsetMismatch) Error() string {
	return fmt.Sprintf("%v: server holds %d", ErrOffsetMismatch, e.Actual)
}
func (e *OffsetMismatch) Unwrap() error { return ErrOffsetMismatch }

// NoSpace carries what a purge could reclaim, so a 507 can be turned into an
// "empty trash and resume" action rather than a dead end.
type NoSpace struct {
	FreeBytes        int64
	NeedBytes        int64
	ReclaimableBytes int64
	Staging          bool // the disk of upload.stagingDir is short, not the library's
}

func (e *NoSpace) Error() string {
	return fmt.Sprintf("%v: %d free, %d needed", ErrNoSpace, e.FreeBytes, e.NeedBytes)
}
func (e *NoSpace) Unwrap() error { return ErrNoSpace }

// Defaults. Every one resolves from zero AND from a negative value: a -1 typed
// hoping to disable a cap must not yield an unbounded one.
const (
	DefaultMaxFileBytes    = 8 << 30 // clears a SACD ISO (~4.7 GB)
	DefaultMaxSessionFiles = 2000    // the browser's ceiling, not the server's
	DefaultMinFreeBytes    = 5 << 30
	DefaultSessionTTL      = 24 * time.Hour
	DefaultChunkBytes      = 4 << 20 // a HINT; the server accepts any size
)

// Config is resolved once at construction.
type Config struct {
	MaxFileBytes    int64
	MaxSessionFiles int
	MinFreeBytes    int64
	SessionTTL      time.Duration
	ChunkBytes      int64
}

func (c Config) resolved() Config {
	if c.MaxFileBytes <= 0 {
		c.MaxFileBytes = DefaultMaxFileBytes
	}
	if c.MaxSessionFiles <= 0 {
		c.MaxSessionFiles = DefaultMaxSessionFiles
	}
	if c.MinFreeBytes <= 0 {
		c.MinFreeBytes = DefaultMinFreeBytes
	}
	if c.SessionTTL <= 0 {
		c.SessionTTL = DefaultSessionTTL
	}
	if c.ChunkBytes <= 0 {
		c.ChunkBytes = DefaultChunkBytes
	}
	return c
}

// Manager owns staging for every configured root.
type Manager struct {
	cfg   Config
	locks *keyedLocks
	// destLocks serialises commits by DESTINATION path, across sessions.
	destLocks *keyedLocks

	// roots returns the LIVE library roots. A snapshot would keep routing
	// against a set the admin has since changed (the same reason the api
	// server borrows a hot-reloading Resolver rather than a slice).
	roots func() []string

	// freeBytes probes a volume. Injected so tests can drive the floor and
	// the fail-closed path without filling a disk.
	freeBytes func(dir string) (int64, error)

	// destStat is the existence check at a commit destination, os.Stat but
	// in a test, which injects a fault so a failed check can be told from
	// "nothing there".
	destStat func(path string) (os.FileInfo, error)

	// reclaimable reports what a trash purge could return, for the NoSpace
	// error. Wired to trash.Manager.Reclaimable in cmd/bridge; nil only in a
	// test that does not care, in which case the 507 reports zero.
	reclaimable func(root string) int64

	// rootGuard answers for the absolute paths a request would write whether
	// any lies under a library root that reads as a volume not mounted
	// (WithRootGuard); nil asks nothing.
	rootGuard func(paths []string) error
	dataDir   fsutil.DataDir // the bridge's own (WithDataDir)

	// stagingDir is where new sessions are staged, empty for each root's own
	// folder (WithStagingDir). openCopy, the file a commit copies into, and
	// oneVolume, whether the folder and a root share a disk, serve that setting
	// alone. commits is what a commit, an abandon and the sweep hold a session
	// by, whatever is set (hold).
	stagingDir string
	commits    *keyedLocks
	openCopy   func(name string) (copyFile, error)
	oneVolume  func(a, b string) (bool, error)

	limit libraryLimit // the library's size limit (WithLibraryLimitFile)

	receipts Receipts  // of the files other bridges sent (WithReceipts)
	recv     receiving // how those files reach the disk
	proof    proving   // what says that one is stored (WithReceiverProof)

	now func() time.Time
}

// Option configures a Manager.
type Option func(*Manager)

// WithFreeBytes overrides the disk probe.
func WithFreeBytes(fn func(dir string) (int64, error)) Option {
	return func(m *Manager) { m.freeBytes = fn }
}

// WithDestStat overrides the stat of a commit destination. Production leaves
// it os.Stat.
func WithDestStat(fn func(path string) (os.FileInfo, error)) Option {
	return func(m *Manager) { m.destStat = fn }
}

// WithClock overrides time.Now.
func WithClock(fn func() time.Time) Option { return func(m *Manager) { m.now = fn } }

// WithReclaimable supplies the trash-purge estimate used by NoSpace.
func WithReclaimable(fn func(root string) int64) Option {
	return func(m *Manager) { m.reclaimable = fn }
}

// WithRootGuard refuses a write into a library root that reads as a volume
// not mounted (backlog B776): fn is asked, before anything is written, for
// every path a request would write (a create's staging and its declared
// destinations, a chunk's staging, a commit's destinations), and for every
// root when a session is in none, and an answer that is not nil refuses the
// whole request with it. A commit asks again before it copies a file, finishes an
// empty one or has one start over, and there the answer refuses that file alone
// (stillThere). cmd/bridge passes the scanner's (manifest.Scanner.WriteGuard).
func WithRootGuard(fn func(paths []string) error) Option {
	return func(m *Manager) { m.rootGuard = fn }
}

// WithDataDir names the bridge's own data directory, which no upload writes into.
func WithDataDir(d fsutil.DataDir) Option { return func(m *Manager) { m.dataDir = d } }

// NewManager builds a Manager over the given live-root accessor.
func NewManager(cfg Config, roots func() []string, opts ...Option) *Manager {
	m := &Manager{
		cfg:       cfg.resolved(),
		locks:     newKeyedLocks(),
		destLocks: newKeyedLocks(),
		roots:     roots,
		freeBytes: defaultFreeBytes,
		destStat:  os.Stat,
		commits:   newKeyedLocks(),
		oneVolume: transcode.SameVolume,
		limit:     libraryLimit{read: readLimit, walk: fsutil.WalkConfigured, turn: newKeyedLocks()},
		recv:      newReceiving(),
		proof: proving{most: mostProofFiles, starting: newKeyedLocks(), whole: map[string]bool{},
			placing: map[string]entered{}, claims: map[string]string{}},
		now: time.Now,
		// A new file, never one that is there. Its mode is a staged file's
		// (openStagedFile), and the one it keeps in the library.
		openCopy: func(name string) (copyFile, error) {
			return os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		},
	}
	for _, o := range opts {
		o(m)
	}
	m.proof.since = m.now().Add(proofAhead) // as for another folder (turnTo)
	return m
}

// ChunkBytes is the size hint handed to clients at session create.
func (m *Manager) ChunkBytes() int64 { return m.cfg.ChunkBytes }

// resolveRoot matches a caller-supplied root against the live set. An empty
// string selects the first configured root, which is the unambiguous cloud
// case (exactly one bridge-managed root).
func (m *Manager) resolveRoot(want string) (string, error) {
	roots := m.roots()
	if len(roots) == 0 {
		return "", ErrUnknownRoot
	}
	if want == "" {
		return roots[0], nil
	}
	for _, r := range roots {
		if fsutil.EvalSymlinksOrClean(r) == fsutil.EvalSymlinksOrClean(want) {
			return r, nil
		}
		if filepath.Base(r) == want {
			return r, nil
		}
	}
	return "", ErrUnknownRoot
}

// FileDecl is one client-declared file at session create.
type FileDecl struct {
	Path        string
	Size        int64
	Digest      string // optional hex SHA-256 of the whole file
	Modified    int64  // client file mtime, unix milliseconds; 0 means absent
	Fingerprint string // optional hex(sha256(head))||hex(sha256(tail)), 128 chars
}

// CreateOptions are the per-session knobs a caller (ultimately the control
// plane) supplies.
type CreateOptions struct {
	Root      string
	Overwrite bool
	// MaxBytes is a request-scoped ceiling. It is NOT per-root accounting —
	// the bridge never tries to learn what a tenant is allowed to hold.
	MaxBytes int64
	// Pick is the client's mark of everything the operator chose, the files
	// this session leaves out included, by which a later choice can be told to
	// be the same one: 64 lowercase hex characters, or nil for none. It is kept
	// and given back as it came. The bridge compares it with nothing.
	Pick *string
}

// FileStatus is the per-file view returned to clients.
type FileStatus struct {
	ID          string
	Path        string
	Size        int64
	Offset      int64
	SHA256      string
	Complete    bool
	DuplicateOf string // an existing library path this looks like
	// Digest, Modified and Fingerprint are what the client declared when
	// the session was created. Digest is the whole-file check; the other
	// two are the resume identity. SHA256 is the hash of bytes that landed.
	Digest      string
	Modified    int64
	Fingerprint string
}

// RejectedFile is a declared file the session would not accept.
//
// These are REPORTED rather than fatal. A folder picked on a Mac contains a
// .DS_Store, one picked on Windows a Thumbs.db, and a curated album may carry a
// stray .txt — refusing the whole session for any of them would mean an
// operator cannot upload an album because of a file the operating system put
// there without asking. Every one of these is a file that CANNOT be uploaded,
// so skipping is the only possible outcome; the only question is whether the
// operator is told, and they are.
type RejectedFile struct {
	Path   string
	Reason string
}

// Session is the client-facing session view.
type Session struct {
	ID         string
	Root       string
	RootName   string
	CreatedAt  time.Time
	Overwrite  bool
	ChunkBytes int64
	Pick       string // CreateOptions.Pick as it came; "" where none did
	Files      []FileStatus
	Rejected   []RejectedFile
}

// Create validates the declaration, reserves staging, and writes the manifest.
// A session staged outside its library leaves a mark there first, which its
// commit asks for (sessionDoc.mark).
//
// Validation is deliberately front-loaded: a rejection here costs nothing,
// whereas the same rejection at commit costs the whole transfer.
func (m *Manager) Create(decls []FileDecl, opts CreateOptions) (*Session, error) {
	return m.create(decls, opts, "")
}

// create is Create for the console, whose sessions have no owner, and for the
// upload token whose id is owner (Receiver.Create).
func (m *Manager) create(decls []FileDecl, opts CreateOptions, owner string) (*Session, error) {
	if opts.Pick != nil && !validPick(*opts.Pick) {
		return nil, ErrInvalidPick
	}
	root, err := m.resolveRoot(opts.Root)
	if err != nil {
		return nil, err
	}
	if len(decls) == 0 {
		return nil, fmt.Errorf("%w: no files declared", ErrInvalidPath)
	}
	if len(decls) > m.cfg.MaxSessionFiles {
		return nil, fmt.Errorf("%w: %d files declared, limit is %d", ErrTooLarge, len(decls), m.cfg.MaxSessionFiles)
	}

	doc := sessionDoc{
		ID:        newID(),
		Root:      root,
		CreatedAt: m.now().UTC(),
		Overwrite: opts.Overwrite,
		MaxBytes:  opts.MaxBytes,
		Owner:     owner,
	}
	if opts.Pick != nil {
		doc.Pick = *opts.Pick
	}

	var total int64
	var rejected []RejectedFile
	reject := func(path, reason string) { rejected = append(rejected, RejectedFile{Path: path, Reason: reason}) }

	seen := make(map[string]bool, len(decls))
	for _, d := range decls {
		clean, err := ValidateRelPath(d.Path)
		if err != nil {
			reject(d.Path, strings.TrimPrefix(err.Error(), ErrInvalidPath.Error()+": "))
			continue
		}
		if owner != "" {
			if why := m.unfitName(root, clean); why != "" {
				reject(d.Path, why)
				continue
			}
		}
		if seen[clean] {
			reject(d.Path, "declared twice")
			continue
		}
		seen[clean] = true
		why := m.unfitSize(d.Size)
		if owner != "" && why == "" {
			why = m.unplaceable(root, clean)
			if err := m.refuseDataDir(root, filepath.Join(root, filepath.FromSlash(clean))); errors.Is(err, fsutil.ErrInDataDir) {
				why = reasonInDataDir
			}
		}
		if why != "" {
			reject(clean, why)
			continue
		}
		if d.Digest != "" {
			if _, err := hex.DecodeString(d.Digest); err != nil || len(d.Digest) != 64 {
				reject(clean, "malformed digest")
				continue
			}
		}
		if d.Modified < 0 {
			reject(clean, "negative modified")
			continue
		}
		fp := d.Fingerprint
		if fp != "" {
			if _, err := hex.DecodeString(fp); err != nil || len(fp) != 128 {
				reject(clean, "malformed fingerprint")
				continue
			}
			fp = strings.ToLower(fp)
		}
		total += d.Size
		doc.Files = append(doc.Files, fileDoc{
			ID: newID(), RelPath: clean, Size: d.Size,
			Digest: strings.ToLower(d.Digest), Modified: d.Modified, Fingerprint: fp,
		})
	}

	// Nothing acceptable IS an error — there is no session to create — and the
	// first reason is the useful half of the message.
	if len(doc.Files) == 0 {
		reason := "no acceptable files"
		if len(rejected) > 0 {
			reason = fmt.Sprintf("%q: %s", rejected[0].Path, rejected[0].Reason)
		}
		return nil, fmt.Errorf("%w: nothing to upload (%s)", ErrInvalidPath, reason)
	}

	// Request-scoped ceiling, supplied by the caller.
	if opts.MaxBytes > 0 && total > opts.MaxBytes {
		return nil, fmt.Errorf("%w: %d bytes declared, session limit is %d", ErrTooLarge, total, opts.MaxBytes)
	}
	// Nothing is staged in a root that reads as a volume not mounted: the
	// session would land on the bare mount point, which the mount then hides
	// (backlog B776). Each declared destination's root is asked too, a root
	// nested in this one among them, so a refusal costs nothing here rather
	// than the whole transfer at the commit.
	targets := m.createTargets(root, doc)
	if err := m.guard(targets); err != nil {
		return nil, err
	}
	if owner != "" {
		if err := rootStands(root); err != nil {
			return nil, err
		}
		// As in Check, a path that cannot be looked at fails the whole request.
		folders := map[string]bool{}
		for _, f := range doc.Files {
			if _, _, err := look(root, f.RelPath, folders); err != nil {
				return nil, unreadable(root, f.RelPath, err)
			}
		}
	}
	if err := m.refuseDataDir(root, targets...); owner != "" && err != nil && !errors.Is(err, fsutil.ErrInDataDir) {
		return nil, unreadable(root, "", err)
	} else if err != nil {
		return nil, err
	}
	if err := m.checkSpace(root, total); err != nil {
		return nil, err
	}
	if err := m.checkLimit(doc); err != nil {
		return nil, err
	}
	if owner != "" {
		if err := m.ready(context.Background(), root); err != nil {
			return nil, err
		}
		if err := m.roomInBacklog(context.Background(), root); err != nil {
			return nil, err
		}
	}

	// With the setting this folder is made and taken back, so that a library
	// the bridge may not write to is told here, as it is without the setting,
	// and not by a commit once everything is uploaded.
	dir := filepath.Join(root, StagingDirName, doc.ID)
	mkdir := os.MkdirAll
	if owner != "" {
		mkdir = mkdirBelowRoot
	}
	if err := mkdir(dir, 0o700); err != nil && m.stagingDir != "" {
		return nil, fmt.Errorf("%w: every upload ends in %q, and the bridge cannot write there. Check that it is mounted read-write, and its ownership and mode", ErrLibraryNotWritable, root)
	} else if err != nil {
		return nil, classifyStagingError(root, err)
	}
	if owner != "" {
		prove := m.proveNoReplace
		if doc.Proof = m.proofKind(root, manifest.ProofSync); doc.Proof == manifest.ProofDocument {
			prove = m.proveClaim
		}
		err := prove(root, dir)
		if err == nil {
			err = m.proveDurable(root, dir)
		}
		if err != nil {
			_ = os.RemoveAll(dir)
			return nil, err
		}
	}
	if m.stagingDir != "" {
		// The staging folder itself is not made: where it is gone, its disk is
		// away.
		_ = os.Remove(dir)
		dir = filepath.Join(m.places(root)[0].dir, doc.ID)
		_ = os.Mkdir(filepath.Dir(dir), 0o700)
		if err := os.Mkdir(dir, 0o700); err != nil {
			return nil, classifyStagingError("", err)
		}
		if owner != "" {
			if err := m.proveDurable(m.stagingDir, dir); err != nil {
				_ = os.RemoveAll(dir)
				return nil, err
			}
		}
	}
	doc.dir = dir
	b, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	// The mark first, so that no session that can be found is without one, and
	// both into the folders just made: one that is gone is an error, never a
	// new one.
	if m.stagingDir != "" {
		err = atomicwrite.WriteBytesInExisting(doc.mark(), []byte(doc.CreatedAt.Format(time.RFC3339Nano)), markPrefix)
	}
	if err == nil {
		err = atomicwrite.WriteBytesInExisting(doc.path("manifest.json"), b, ".manifest-")
	}
	if err != nil {
		_ = os.RemoveAll(dir)
		_ = os.Remove(doc.mark())
		return nil, fmt.Errorf("write session manifest: %w", err)
	}
	out := m.view(doc)
	out.Rejected = rejected
	return out, nil
}

// unfitSize is why a file of that many bytes is not taken, and empty where it is.
func (m *Manager) unfitSize(n int64) string {
	switch {
	case n < 0:
		return "negative size"
	case n > m.cfg.MaxFileBytes:
		return fmt.Sprintf("%d bytes, over the %d-byte per-file limit", n, m.cfg.MaxFileBytes)
	}
	return ""
}

// validPick reports whether p is what CreateOptions.Pick takes: 64 lowercase
// hex characters, a SHA-256 as the console writes one.
func validPick(p string) bool {
	return len(p) == 64 && strings.Trim(p, "0123456789abcdef") == ""
}

// checkSpace fails CLOSED. A probe error means no way to honour the floor, and
// a refused session costs a retry while a wrong guess fills the volume.
//
// With a staging folder set, the files must fit on its disk too, which is asked
// first, by this same function; no emptied trash frees anything there. One disk
// for both holds each file twice until the commit is over, so the files count
// twice there, and the floor once.
func (m *Manager) checkSpace(root string, need int64) error {
	if m.stagingDir != "" && root != m.stagingDir {
		if one, err := m.oneVolume(m.stagingDir, root); err != nil {
			return fmt.Errorf("%w: volume probe failed: %v", ErrNoSpace, err)
		} else if one {
			need *= 2
		} else if err := m.checkSpace(m.stagingDir, need); err != nil {
			return err
		}
	}
	return m.reserveStands(root, need)
}

// reserveStands refuses need more bytes on the disk of root where they would leave
// less free than the reserve, and where that disk cannot be asked.
func (m *Manager) reserveStands(root string, need int64) error {
	free, err := m.freeBytes(root)
	if err != nil {
		logger.Error("free-space probe failed; refusing upload", "root", root, "err", err)
		return fmt.Errorf("%w: free-space probe failed: %v", ErrNoSpace, err)
	}
	if free-need < m.cfg.MinFreeBytes {
		return m.noSpace(root, free, need)
	}
	return nil
}

// noSpace is what is said of the disk of root, a library's or upload.stagingDir's,
// where it has no room for need more bytes.
func (m *Manager) noSpace(root string, free, need int64) *NoSpace {
	e := &NoSpace{FreeBytes: free, NeedBytes: need + m.cfg.MinFreeBytes, Staging: root == m.stagingDir}
	if m.reclaimable != nil && !e.Staging {
		e.ReclaimableBytes = m.reclaimable(root)
	}
	return e
}

func (m *Manager) view(doc sessionDoc) *Session {
	s := &Session{
		ID:         doc.ID,
		Root:       doc.Root,
		RootName:   filepath.Base(doc.Root),
		CreatedAt:  doc.CreatedAt,
		Overwrite:  doc.Overwrite,
		ChunkBytes: m.cfg.ChunkBytes,
		Pick:       doc.Pick,
	}
	for _, f := range doc.Files {
		s.Files = append(s.Files, doc.status(f))
	}
	return s
}

// status is what a session's view says of one of its files.
func (d sessionDoc) status(f fileDoc) FileStatus {
	st, err := d.readState(f.ID)
	if err != nil {
		logger.Warn("read upload file state", "session", d.ID, "file", f.ID, "err", err)
	}
	return FileStatus{
		ID:          f.ID,
		Path:        f.RelPath,
		Size:        f.Size,
		Offset:      st.Offset,
		SHA256:      st.SHA256,
		Complete:    fileRecordedComplete(st.Offset, f.Size, st.SHA256),
		Digest:      f.Digest,
		Modified:    f.Modified,
		Fingerprint: f.Fingerprint,
	}
}

// findSession is findOwned for the console.
func (m *Manager) findSession(sid string) (sessionDoc, error) { return m.findOwned(sid, "") }

// findOwned locates a session in every place of every configured root. A
// place that cannot be read hides no session in another: its error is the
// answer only where the session is in none of the rest. One that is somebody
// else's is not found (errAnothers), and nothing else about it is told: its
// owner is looked at before anything else. A token's id is asked of no disk
// unless newID could have given it: one that folds case would find a session by
// a second spelling, which the locks take for another session.
func (m *Manager) findOwned(sid, owner string) (sessionDoc, error) {
	if sid == "" || strings.ContainsAny(sid, `/\.`) || owner != "" && !isID(sid) {
		return sessionDoc{}, ErrNotFound
	}
	missing := ErrNotFound
	for _, p := range m.places(m.roots()...) {
		if owner != "" && p.inside && m.proves(p.root) {
			continue // begun before the proof document was named (sayInside)
		}
		var doc sessionDoc
		err := readJSONFile(filepath.Join(p.dir, sid, "manifest.json"), &doc)
		if err == nil && doc.Owner != owner {
			return sessionDoc{}, errAnothers
		}
		if err == nil {
			// The manifest records its own root; trust the location we
			// found it in, so a hand-edited Root cannot redirect a commit.
			doc.Root, doc.dir = p.root, filepath.Join(p.dir, sid)
			return doc, nil
		}
		if !os.IsNotExist(err) {
			missing = err
		}
	}
	// A session staged on a volume that is away is in no root the bridge can
	// see, and its id names no root, so a root that reads as a volume not
	// mounted answers for it: a 404 reads as an upload lost, while the
	// session is on the volume and its commit lands once the volume is back
	// (backlog B776). With more than one root, a session that is gone for
	// good is answered so too while any root's volume is away.
	if err := m.guard(m.roots()); err != nil {
		return sessionDoc{}, err
	}
	return sessionDoc{}, missing
}

// anothers is errAnothers for a session that is there and not owner's. It is
// asked before anything that waits for the session or finds it busy.
func (m *Manager) anothers(sid, owner string) error {
	if _, err := m.findOwned(sid, owner); errors.Is(err, errAnothers) {
		return err
	}
	return nil
}

// live is findOwned for everything but a commit, to which alone a session that
// has ended is still there.
func (m *Manager) live(sid, owner string) (sessionDoc, error) {
	doc, err := m.findOwned(sid, owner)
	if err == nil {
		err = doc.going()
	}
	return doc, err
}

// guard asks the root guard (WithRootGuard) about paths, nil without one.
func (m *Manager) guard(paths []string) error {
	if m.rootGuard == nil || len(paths) == 0 {
		return nil
	}
	return m.rootGuard(paths)
}

// refuseDataDir is fsutil.ErrInDataDir where one of targets, in root, lies in the
// data directory by name, or by where the nearest folder that is there leads.
func (m *Manager) refuseDataDir(root string, targets ...string) error {
	// Above a root inside it by name, not made yet, nothing is asked.
	asked := map[string]bool{filepath.Dir(root): m.dataDir.Names("", root)}
	for _, p := range targets {
		if m.dataDir.Names(root, p) {
			return fsutil.ErrInDataDir
		}
		for dir := filepath.Dir(p); !asked[dir]; dir = filepath.Dir(dir) {
			asked[dir] = true
			if err := m.dataDir.Check(dir, m.roots()); err == nil {
				break
			} else if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
				return err
			}
		}
	}
	return nil
}

// createTargets is what a session's create would write in its root: the
// folder it makes there, whether or not the session is staged elsewhere, and
// every destination it declares, which its commit writes.
func (m *Manager) createTargets(root string, doc sessionDoc) []string {
	out := make([]string, 0, len(doc.Files)+1)
	out = append(out, filepath.Join(root, StagingDirName, doc.ID))
	for _, f := range doc.Files {
		out = append(out, filepath.Join(root, filepath.FromSlash(f.RelPath)))
	}
	return out
}

// commitTargets is what a session's commit would write: every destination
// whose path validates, joined onto the root the session was found in, and
// that root's own staging folder, which the commit empties or copies through.
func (m *Manager) commitTargets(doc sessionDoc) []string {
	out := make([]string, 0, len(doc.Files)+1)
	out = append(out, filepath.Join(doc.Root, StagingDirName, doc.ID))
	for _, f := range doc.Files {
		if clean, err := ValidateRelPath(f.RelPath); err == nil {
			out = append(out, filepath.Join(doc.Root, filepath.FromSlash(clean)))
		}
	}
	return out
}

// Get returns the current view of a session, including per-file offsets. This
// is the resume read.
func (m *Manager) Get(sid string) (*Session, error) { return m.get(sid, "") }

func (m *Manager) get(sid, owner string) (*Session, error) {
	doc, err := m.live(sid, owner)
	if err != nil {
		return nil, err
	}
	return m.view(doc), nil
}

// List returns every live session of the console's across every root. A place
// that cannot be read fails it, with an error that names the place: the console
// takes what it gets for the whole list, and an upload it lost cannot be resumed
// there.
func (m *Manager) List() ([]*Session, error) { return m.list("") }

func (m *Manager) list(owner string) ([]*Session, error) {
	var out []*Session
	for _, p := range m.places(m.roots()...) {
		if owner != "" && p.inside && m.proves(p.root) {
			continue // as in findOwned
		}
		entries, err := os.ReadDir(p.dir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("list the uploads: %w", err)
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			var doc sessionDoc
			if err := readJSONFile(filepath.Join(p.dir, e.Name(), "manifest.json"), &doc); err != nil {
				continue // orphan; the sweeper reaps it
			}
			doc.Root, doc.dir = p.root, filepath.Join(p.dir, e.Name())
			if doc.Owner != owner {
				continue
			}
			if err := doc.going(); errors.Is(err, ErrNotFound) {
				continue
			} else if err != nil {
				return nil, err
			}
			out = append(out, m.view(doc))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

// fileRecordedComplete is an offset at the declared size. A zero-length
// file is complete only once its finishing chunk has recorded the digest:
// a missing meta reads as offset 0, which would otherwise look finished
// before that chunk.
func fileRecordedComplete(offset, size int64, sha string) bool {
	if offset != size {
		return false
	}
	if size == 0 && sha == "" {
		return false
	}
	return true
}

// chunkProgressChanged reports whether next records a different offset,
// completion, or running hash than prev. A zero-byte copy leaves the
// hasher where resume left it: no stored state and the marshal of a
// fresh hasher are the same progress, so that difference is not a change.
func chunkProgressChanged(prev, next fileState) bool {
	if next.Offset != prev.Offset || next.SHA256 != prev.SHA256 {
		return true
	}
	return !sameHashProgress(prev.HashState, next.HashState)
}

func sameHashProgress(stored, next []byte) bool {
	if bytes.Equal(stored, next) {
		return true
	}
	initial, err := marshalHasher(sha256.New())
	if err != nil {
		return false
	}
	storedInitial := len(stored) == 0 || bytes.Equal(stored, initial)
	nextInitial := len(next) == 0 || bytes.Equal(next, initial)
	return storedInitial && nextInitial
}

// WriteChunk appends one chunk at offset.
//
// chunkDigest, when non-nil, is the expected raw SHA-256 of THIS chunk's bytes
// (RFC 9530 Content-Digest). A mismatch leaves the offset untouched so the
// client simply re-sends.
func (m *Manager) WriteChunk(sid, fid string, offset int64, r io.Reader, chunkDigest []byte, contentLength int64) (int64, error) {
	return m.writeOwned(sid, "", fid, offset, r, chunkDigest, contentLength)
}

func (m *Manager) writeOwned(sid, owner, fid string, offset int64, r io.Reader, chunkDigest []byte, contentLength int64) (int64, error) {
	doc, err := m.live(sid, owner)
	if err != nil {
		return 0, err
	}
	var fd *fileDoc
	for i := range doc.Files {
		if doc.Files[i].ID == fid {
			fd = &doc.Files[i]
			break
		}
	}
	if fd == nil {
		return 0, ErrNotFound
	}
	// A session found is no proof its root reads as it did: a root that kept
	// its staging folder while its library content went, and an old session's
	// staging left on a bare mount point, both read as a volume not mounted.
	// Every chunk asks the root its staging is in before it writes, and the
	// answer is never kept: a look a chunk (backlog B776's round 2). The folder
	// upload.stagingDir names is in no root, so there an upload goes on while
	// its library is away, and the commit asks.
	if err := m.guard([]string{doc.dir}); err != nil {
		return 0, err
	}
	next, err := m.writeChunk(doc, sid, *fd, offset, r, chunkDigest, contentLength)
	if owner != "" && slices.ContainsFunc(fullErrnos, func(full error) bool { return errors.Is(err, full) }) {
		top := m.top(doc)
		free, _ := m.freeBytes(top) // for the answer alone: the disk has said that it is full
		err = m.noSpace(top, free, fd.Size-next)
	}
	return next, err
}

// writeChunk is WriteChunk for a session and a file that were found, with the
// root its staging is in asked for. A commit finishes an empty file by it
// (finishEmpty), and looks for its session no second time.
func (m *Manager) writeChunk(doc sessionDoc, sid string, fd fileDoc, offset int64, r io.Reader, chunkDigest []byte, contentLength int64) (int64, error) {
	unlock := m.locks.lock(sid + "/" + fd.ID)
	defer unlock()

	// Asked again under the lock: a chunk that waited for a commit to end the
	// session would stage bytes nothing removes.
	if err := doc.going(); err != nil {
		return 0, err
	}
	st, err := doc.readState(fd.ID)
	if err != nil {
		return 0, err
	}
	if offset != st.Offset {
		return st.Offset, &OffsetMismatch{Actual: st.Offset}
	}
	// Already recorded complete: an idempotent re-send leaves the offset
	// and the activity where they are. A zero-length file starts at
	// offset 0 with nothing recorded, so its first empty chunk falls
	// through and writes the completion.
	if st.Offset > fd.Size || fileRecordedComplete(st.Offset, fd.Size, st.SHA256) {
		return st.Offset, nil
	}

	// io.LimitReader below already bounds what is WRITTEN to the declared
	// size, so an oversize payload cannot overflow the file or the disk
	// budget. But silently truncating a client that announced more than the
	// file can hold hides its bug behind a 200; when the length is declared,
	// say so instead.
	if remaining := fd.Size - st.Offset; contentLength > 0 && contentLength > remaining {
		return st.Offset, fmt.Errorf("%w: chunk declares %d bytes, only %d remain for this file",
			ErrTooLarge, contentLength, remaining)
	}

	part := doc.path(fd.ID + PartSuffix)
	f, err := openStagedFile(part)
	if err != nil {
		return st.Offset, err
	}
	defer func() { _ = f.Close() }()

	// Refuse a staged file SHORTER than the offset claims, before truncating.
	//
	// os.Truncate grows as readily as it shrinks — on a short file it extends
	// with zeros — and openStagedFile carries O_CREATE, so a `.part` that has
	// gone missing beside a live `.meta` produces an st.Offset-byte run of
	// zeros that the resume then appends to and commits. Only a client that
	// declared a whole-file digest would catch it. The trigger is external
	// (an operator tidying the staging dir, a snapshot restore of the staging
	// volume), which makes this a missing assertion rather than a live bug —
	// but the failure it admits is a silently corrupt file in the library,
	// and the session is cheap to restart.
	fi, err := f.Stat()
	if err != nil {
		return st.Offset, fmt.Errorf("stat staged file: %w", err)
	}
	if fi.Size() < st.Offset {
		return st.Offset, fmt.Errorf(
			"%w: staged file is %d bytes but the durable offset is %d — the staged data is "+
				"gone; start the upload again", ErrStagedFileShort, fi.Size(), st.Offset)
	}

	// Discard anything past the durable offset: a dropped PUT leaves a tail
	// that was never acknowledged.
	if err := f.Truncate(st.Offset); err != nil {
		return st.Offset, fmt.Errorf("truncate staged file to durable offset: %w", err)
	}
	// What sessions were begun with is still to come, of each of them, so a sending
	// bridge's chunk asks for the reserve again: last, since what it holds already or
	// may not send needs no room, and since a tail that is gone has given its own back.
	if doc.Owner != "" {
		n := fd.Size - st.Offset
		if contentLength >= 0 {
			n = min(n, contentLength)
		}
		if n > 0 {
			if err := m.reserveStands(m.top(doc), n); err != nil {
				return st.Offset, err
			}
		}
	}
	if _, err := f.Seek(st.Offset, io.SeekStart); err != nil {
		return st.Offset, err
	}

	h, err := resumeHasher(st)
	if err != nil {
		return st.Offset, err
	}
	chunkHash := sha256.New()
	remaining := fd.Size - st.Offset
	limited := io.LimitReader(r, remaining)
	staged := &chunkWriter{f: f, write: m.recv.write}
	written, copyErr := io.Copy(io.MultiWriter(staged, h, chunkHash), limited)

	// A sending bridge is told that the storage did not take the chunk: its digest
	// below would only say that other bytes came. What did fit goes again.
	if doc.Owner != "" && staged.err != nil {
		_ = f.Truncate(st.Offset)
		return st.Offset, fmt.Errorf("write staged file: %w", staged.err)
	}
	if written == 0 && copyErr != nil {
		return st.Offset, copyErr
	}
	if chunkDigest != nil && !bytes.Equal(chunkHash.Sum(nil), chunkDigest) {
		// Offset unchanged: the next attempt truncates this away.
		return st.Offset, ErrDigestMismatch
	}
	// Bytes durable BEFORE the offset that advertises them. The reverse order
	// lets a crash advertise an offset the file cannot honour, and then the
	// truncate-on-open would be discarding real data instead of garbage.
	if err := f.Sync(); err != nil {
		return st.Offset, fmt.Errorf("sync staged file: %w", err)
	}

	next := st.Offset + written
	newState := fileState{Offset: next}
	if next >= fd.Size {
		sum := hex.EncodeToString(h.Sum(nil))
		if fd.Digest != "" && sum != fd.Digest {
			// Do not advertise a completed file whose content disagrees
			// with what the client said it was sending.
			return st.Offset, fmt.Errorf("%w: declared %s, received %s", ErrDigestMismatch, fd.Digest, sum)
		}
		newState.SHA256 = sum
	} else {
		if newState.HashState, err = marshalHasher(h); err != nil {
			return st.Offset, err
		}
	}
	// An accepted chunk that changes neither the offset, the completion,
	// nor the running hash does not rewrite .meta. An empty reader is
	// that chunk for a file that is still short: io.Copy returns 0 and
	// no error, and a fresh UpdatedAt would hold the session until the
	// age cap. A zero-length file's first empty chunk sets SHA256 and
	// is recorded.
	if !chunkProgressChanged(st, newState) {
		return st.Offset, nil
	}
	newState.UpdatedAt = m.now().UTC()
	b, err := json.Marshal(newState)
	if err != nil {
		return st.Offset, err
	}
	// Into the session's folder or nowhere: with the session discarded meanwhile
	// that is gone, and a new one would hold a chunk of no upload.
	if err := atomicwrite.WriteBytesInExisting(doc.path(fd.ID+".meta"), b, ".meta-"); err != nil {
		return st.Offset, fmt.Errorf("persist upload offset: %w", err)
	}
	if copyErr != nil && !errors.Is(copyErr, io.EOF) {
		// Partial chunk: the bytes we did take are durable and recorded, so
		// the client resumes from `next` rather than re-sending them.
		return next, copyErr
	}
	return next, nil
}

// chunkWriter writes a chunk to its staged file and keeps the error the storage ended
// it with, which io.Copy does not tell from the end of a body.
type chunkWriter struct {
	f     *os.File
	write func(f *os.File, b []byte) (int, error)
	err   error
}

func (w *chunkWriter) Write(b []byte) (n int, err error) {
	n, w.err = w.write(w.f, b)
	return n, w.err
}

// Abandon removes a session's staging directory, or answers ErrCommitRunning
// while its commit runs (hold).
func (m *Manager) Abandon(sid string) error { return m.abandon(sid, "") }

func (m *Manager) abandon(sid, owner string) error {
	if err := m.anothers(sid, owner); err != nil {
		return err
	}
	release := m.hold(sid, false)
	if release == nil {
		return ErrCommitRunning
	}
	defer release()
	doc, err := m.live(sid, owner)
	if err != nil {
		return err
	}
	return m.removeSession(doc, sid)
}

// removeSession removes the session's folder and then its mark, which a session
// that is still there needs. A folder in the library takes none with it: a
// create that could not take back the one it tried there (Create) leaves one of
// a staged session's name. What the session has claimed is given up first, and while
// that cannot be done, as with the library away, the session stays.
func (m *Manager) removeSession(doc sessionDoc, sid string) error {
	claims, err := claimsOf(doc)
	for _, c := range claims {
		err = cmp.Or(err, m.lookAfter(context.Background(), doc, sid, c, true))
	}
	if err != nil {
		return err
	}
	if err := os.RemoveAll(doc.dir); err != nil {
		return err
	}
	if doc.staged() {
		_ = os.Remove(doc.mark())
	}
	m.locks.forgetPrefix(sid + "/")
	m.proof.unclaimed(sid + "/")
	return nil
}

// CommitOutcome is one file's result.
type CommitOutcome struct {
	Path   string
	Status string // "committed" | "skipped" | "failed"
	Reason string
	Bytes  int64
}

// CommitResult is what the caller reports and scans.
type CommitResult struct {
	Root      string
	Outcomes  []CommitOutcome
	ScanDirs  []string // library-relative directories that gained content
	Committed int
	Skipped   int
	Failed    int
}

// Commit brings every complete staged file into the library: by a rename, or,
// where the session is staged elsewhere (WithStagingDir), by a copy and a
// rename. The session ends with the commit after which every one of its files is
// in the library or was skipped for one that is there. Until then it stays, with
// all that was sent and has not landed, and its next commit adds what is
// missing. No failure is taken for a lasting one: an upload that can never land
// goes at its age (Sweep), or once it is discarded.
//
// A second commit of a session waits for the one that runs, and then finds the
// session gone or adds what that one could not. With a limit on the library
// (WithLibraryLimitFile) commits run one at a time, and one whose files do not
// fit is refused whole, its session kept.
//
// Per-file best-effort with an honest report: files that landed are real files,
// so a partial album is incomplete rather than corrupt, and the caller is told
// exactly which failed and why.
func (m *Manager) Commit(sid string) (*CommitResult, error) {
	if err := m.anothers(sid, ""); err != nil {
		return nil, err
	}
	defer m.hold(sid, true)()
	if m.limit.file != "" {
		defer m.limit.turn.lock("")()
	}
	doc, err := m.findSession(sid)
	if err != nil {
		return nil, err
	}
	if err := m.mayCommit(doc); err != nil {
		return nil, err
	}
	m.limit.moved(doc.Files)
	defer m.limit.moved(nil)
	res := &CommitResult{Root: doc.Root}
	dirs := make(map[string]struct{})

	for _, fd := range doc.Files {
		// Hold the same per-file lock WriteChunk takes.
		//
		// The completeness check below plus the fsync-before-offset ordering
		// already prevent a partial file reaching the library, so this is not
		// closing a demonstrated corruption. What it does close is Windows,
		// where renaming a file with an open handle fails with a sharing
		// violation and RenameWithRetry burns its whole budget before
		// reporting failure — and the class of reasoning that has to be
		// redone from scratch every time either side is edited.
		//
		// An empty file is finished first, which takes that lock itself.
		var out CommitOutcome
		var dir string
		if err := m.finishEmpty(doc, sid, fd); err != nil {
			out = CommitOutcome{Path: fd.RelPath, Status: "failed", Reason: pathless(err), Bytes: fd.Size}
		} else {
			unlock := m.locks.lock(sid + "/" + fd.ID)
			out, dir = m.commitOne(doc, sid, fd)
			unlock()
		}

		switch out.Status {
		case "committed":
			res.Committed++
			if dir != "" {
				dirs[dir] = struct{}{}
			}
		case "skipped":
			res.Skipped++
		default:
			res.Failed++
			// Each of them here: the console names the first alone.
			logger.Warn("an uploaded file could not be added to the library", "session", sid, "path", out.Path, "reason", out.Reason)
		}
		res.Outcomes = append(res.Outcomes, out)
	}

	for d := range dirs {
		res.ScanDirs = append(res.ScanDirs, d)
	}
	sort.Strings(res.ScanDirs)

	if res.Failed == 0 {
		if err := m.removeSession(doc, sid); err != nil {
			logger.Warn("remove staging dir after commit", "session", sid, "err", err)
		}
	}
	return res, nil
}

// mayCommit refuses a commit whole, before any file is renamed, with the session
// left as it is.
func (m *Manager) mayCommit(doc sessionDoc) error {
	// Where a root the commit would write under reads as a volume not mounted,
	// the deepest that owns each destination, a root nested in the session's
	// included: the commit once the volume is back lands every file (backlog
	// B776).
	targets := m.commitTargets(doc)
	ready := func() error {
		if err := m.guard(targets); err != nil {
			return err
		}
		if doc.Owner != "" {
			if err := rootStands(doc.Root); err != nil {
				return err
			}
		}
		return doc.here("mount it and finish the upload, or discard the upload and start it again")
	}
	if err := ready(); err != nil {
		return err
	}
	whole := targets
	if doc.Owner != "" {
		whole = targets[:1] // a receiver's files are each asked for alone (receiveOne)
	}
	if err := m.refuseDataDir(doc.Root, whole...); err != nil {
		return err
	}
	// A refusal once one file has landed would leave part of an album in a
	// library that has no room for the rest. Counting a library can take minutes,
	// so the volumes are asked for again after it.
	if err := m.checkLimit(doc); err != nil {
		return err
	}
	if m.limit.file != "" {
		return ready()
	}
	return nil
}

// finishEmpty records a file that has no bytes as sent, and leaves one that was
// recorded, and every other file, as it is. A client that sends bytes in chunks
// has none to send for it, as the console does not, and without this its session
// would never end.
func (m *Manager) finishEmpty(doc sessionDoc, sid string, fd fileDoc) error {
	if fd.Size > 0 {
		return nil
	}
	if st, err := doc.readState(fd.ID); err != nil || st.SHA256 != "" {
		return nil // commitOne answers for a record that cannot be read
	}
	err := m.stillThere(doc, doc.dir)
	if err == nil {
		_, err = m.writeChunk(doc, sid, fd, 0, strings.NewReader(""), nil, 0)
	}
	return err
}

// commitOne brings ONE staged file into the library. The caller holds this
// file's lock.
//
// One staged outside its root is first copied to a temporary name in the
// root's own staging folder, which the scanner skips, and renamed from there:
// the destination is never written under its own name, and what it replaces
// stands until the rename. Its part goes last, so a crash anywhere leaves the
// part, or the file in the library, or both.
func (m *Manager) commitOne(doc sessionDoc, sid string, fd fileDoc) (CommitOutcome, string) {
	out := CommitOutcome{Path: fd.RelPath, Bytes: fd.Size}
	st, err := doc.readState(fd.ID)
	if err != nil || !fileRecordedComplete(st.Offset, fd.Size, st.SHA256) {
		out.Status, out.Reason = "failed", "incomplete"
		return out, ""
	}
	// Re-validate. The manifest has been on disk since Create and is not
	// trusted to still say what it said.
	clean, err := ValidateRelPath(fd.RelPath)
	if err != nil {
		out.Status, out.Reason = "failed", err.Error()
		return out, ""
	}
	dest := filepath.Join(doc.Root, filepath.FromSlash(clean))
	err = AssertRootContains(doc.Root, dest)
	if err == nil {
		err = m.refuseDataDir(doc.Root, dest)
	}
	if err != nil {
		out.Status, out.Reason = "failed", pathless(err)
		return out, ""
	}
	// The collision check and the rename must be atomic AGAINST OTHER
	// SESSIONS, not just against this file's own chunks. Two sessions
	// targeting the same destination would otherwise both stat it, both
	// find nothing, and both rename — and os.Rename REPLACES, so the
	// second silently destroys the first, which is exactly what
	// skip-by-default exists to prevent.
	//
	// A destination-keyed lock rather than an exclusive-create rename:
	// RENAME_NOREPLACE is Linux-only, and the os.Link trick needs
	// hardlinks, which the reference deployment's rclone/B2 mount does not
	// provide. One bridge is one process, which is the scope that matters.
	// Keyed on the case-FOLDED destination when the volume is
	// case-insensitive. Two sessions committing `Artist/Album/Song.flac` and
	// `artist/album/song.flac` are addressing ONE file on APFS/NTFS, but the
	// raw byte string gives them different keys — so neither waits for the
	// other, both os.Stat miss, and the second rename destroys the first.
	// That is precisely the outcome this lock exists to prevent.
	unlockDest := m.destLocks.lock(destLockKey(dest))
	defer unlockDest()

	part := doc.path(fd.ID + PartSuffix)
	if out.Status, out.Reason = m.settled(doc, fd, st, dest); out.Status != "" {
		return out, ""
	}
	from, own := part, filepath.Join(doc.Root, StagingDirName)
	if filepath.Dir(part) != filepath.Join(own, sid) {
		from = filepath.Join(own, "."+newID()+".tmp")
		err := m.copyIn(context.Background(), doc, part, from, dest, st)
		if errors.Is(err, errPartChanged) {
			err = m.startOver(doc, fd, st, dest, err)
		}
		if err != nil {
			out.Status, out.Reason = "failed", pathless(err)
			return out, ""
		}
		defer func() { _ = os.Remove(from) }() // of a copy that landed, nothing is left there
		// Asked again: a copy takes long enough for a file to come here by
		// another way than an upload, which the lock above keeps out.
		if there, why := fsutil.StatDestination(m.destStat, dest); !doc.Overwrite && there != fsutil.DestAbsent {
			if out.Status, out.Reason = "failed", why; there == fsutil.DestPresent {
				out.Status, out.Reason = "skipped", "a file came to this path during the copy"
			}
			return out, ""
		}
		// So is the library: an open file outlives the unmount of its disk, so
		// the copy may have ended well after it, and an album's folder on the
		// bare mount point would have the guard take that for the library.
		if err := doc.here("try again once it is mounted"); err != nil {
			out.Status, out.Reason = "failed", pathless(err)
			return out, ""
		}
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		out.Status, out.Reason = "failed", pathless(err)
		return out, ""
	}
	// RenameWithRetry absorbs the Windows scan-on-close window.
	if err := atomicwrite.RenameWithRetry(from, dest); err != nil {
		out.Status, out.Reason = "failed", pathless(err)
		return out, ""
	}
	if err := fsutil.SyncParentDir(dest); err != nil {
		logger.Warn("sync parent dir after commit", "path", dest, "err", err)
	}
	if from != part {
		_ = os.Remove(part)
		logger.Info("upload copied into the library", "path", clean, "bytes", fd.Size, "sha256", st.SHA256)
	}
	out.Status = "committed"
	if d := path.Dir(clean); d != "." {
		return out, d
	}
	return out, "."
}

// settled is the outcome of a file that is not to be brought in, or whose staged
// file cannot be, and empty where it is to be. commitOne asks it under both its
// locks, before it writes anything, and once it has read st, the file's record.
// A staging disk that went away since, or went and came back, is no staged file
// that is gone (stagedFile), so nothing passes for landed because of it.
//
// No record says that a file landed under an earlier commit of its session. Its
// staged file does, which leaves the session's folder only once the file is in
// the library: where it is gone, the file is there already, or it is lost and
// starts over. Under a session that overwrites, a file of its size is taken for
// it. So an old file of exactly that size reads as landed where somebody removed
// the new one's staged file by hand; a staged file that could not be removed once
// it had landed is brought in again, the same bytes over the same; and a file
// that landed and was deleted since, or was given another size where the session
// overwrites, by a tag editor say, reads as lost and is sent again.
func (m *Manager) settled(doc sessionDoc, fd fileDoc, st fileState, dest string) (status, reason string) {
	info, gone, err := doc.stagedFile(fd.ID)
	if !doc.Overwrite || gone {
		landed := false
		presence, unreadable := fsutil.StatDestination(func(path string) (os.FileInfo, error) {
			info, err := m.destStat(path)
			landed = err == nil && info.Mode().IsRegular() && info.Size() == fd.Size
			return info, err
		}, dest)
		switch {
		case presence == fsutil.DestPresent && !doc.Overwrite:
			return "skipped", "a file already exists at this path"
		case landed:
			return "skipped", "it is in the library already"
		case presence == fsutil.DestUnreadable:
			// A failed check is not "nothing there". os.Rename replaces, so
			// going ahead on EIO or ESTALE would overwrite a file the stat
			// could not see.
			return "failed", unreadable
		}
	}
	switch {
	case gone:
		err = m.startOver(doc, fd, st, dest, errPartGone)
	case info != nil && info.Size() != fd.Size:
		// A rename would bring it in as it is. Its bytes are compared where
		// they are copied (copyIn), and only there.
		err = m.startOver(doc, fd, st, dest, errPartChanged)
	}
	if err != nil {
		return "failed", pathless(err)
	}
	return "", ""
}

// destLockKey folds a commit destination so two spellings of one file take one
// lock: in other letters, and with its accents composed or decomposed, which some
// volumes take for one name too. Decomposed first, since some letters are composed
// in one case alone.
//
// Folded UNCONDITIONALLY rather than probing the volume. On a case-insensitive
// filesystem the fold is required — the two spellings are the same file, and
// unfolded keys let both sessions past the collision check so the second rename
// destroys the first. On a case-SENSITIVE one they are different files, and
// folding only means two genuinely-distinct commits serialise behind one lock:
// conservative, never wrong, and no filesystem probe on the commit path. The
// existence check below still runs against the real path, so nothing about
// which file is written changes.
func destLockKey(dest string) string { return strings.ToLower(norm.NFD.String(dest)) }

// LockDestination serialises another writer with a commit of abs. The key is
// destLockKey, so a restore and a commit of two spellings of one file take one
// lock. The returned function releases it.
func (m *Manager) LockDestination(abs string) func() {
	return m.destLocks.lock(destLockKey(abs))
}

// openStagedFile opens a .part for positioned writing.
//
// The flags are the point: NOT O_APPEND. POSIX sets the file offset to
// end-of-file before EVERY O_APPEND write, so an explicit Seek is silently
// ignored. Here that would produce the right bytes by accident — the caller
// truncates to the durable offset first, making EOF equal that offset — and an
// accident that happens to be correct is one edit away from not being. With
// explicit positioning the offset is an assertion: a future change that drops
// the truncate fails loudly instead of appending to garbage.
func openStagedFile(path string) (*os.File, error) {
	// 0o644, not 0o600: this mode SURVIVES the commit rename, so it is the
	// mode the file has once it is part of the library. 0o600 leaves an
	// uploaded track readable only by the bridge's own user — unlike every
	// other file in the library — so a Samba share, a backup tool, or any
	// other service running as a different user silently cannot read it.
	// The process umask still applies, so a hardened host gets its own
	// stricter answer rather than this one.
	//
	// Staging is not exposed in the meantime: its directory is 0o700.
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE, 0o644)
}

// classifyStagingError turns a failure to create the staging directory into
// something the operator can act on.
//
// This is the first thing every session does, so it is where a read-only or
// unwritable library surfaces — before a single byte has been uploaded. Both
// cases are configuration, not a bridge fault, so they get their own sentinel
// rather than falling through to a 500 whose message names nothing. An empty
// root stands for the folder upload.stagingDir names, which can also be gone,
// with the disk it is on.
func classifyStagingError(root string, err error) error {
	switch {
	case root == "" && (errors.Is(err, syscall.EROFS) || errors.Is(err, fs.ErrPermission) || errors.Is(err, fs.ErrNotExist)):
		return fmt.Errorf("%w: check that its disk is mounted and that the bridge may write there", ErrStagingNotWritable)
	case errors.Is(err, syscall.EROFS):
		return fmt.Errorf("%w: %q is mounted read-only, and uploads stage inside the "+
			"library root so that committing a file is an instant rename rather than a "+
			"copy. Remount it read-write to accept uploads", ErrLibraryNotWritable, root)
	case errors.Is(err, fs.ErrPermission):
		return fmt.Errorf("%w: the bridge cannot write to %q. Check the ownership and "+
			"mode of the library root", ErrLibraryNotWritable, root)
	}
	return fmt.Errorf("create staging dir: %w", err)
}
