package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// Sync tokens (backlog B1, the copy route): a home bridge's credential for a
// tenant bridge's /v1/mirror/upload, commit, abort and status, and nothing
// else. They are kept in a store of their own, synctokens.json beside
// tokens.json, never in tokens.json: an older binary decodes tokens.json
// into its Token and rewrites it whole (Store.reload, writeLocked), so a
// scope kept there would be a full token to a serve rolled back below this
// version and erased by its first write. A rolled-back serve reads no
// synctokens.json, so it knows no sync token and refuses each one, and every
// entry of tokens.json is a full token whatever this version does.
//
// Three processes write the file: `bridge pair --scope sync` mints, serve's
// redemption of a sync code rotates, `bridge token revoke-scope sync` revokes.
// Each write holds the store's mutex and then an exclusive kernel lock on
// .synctokens.json.lock beside it from its read through its rename, so no
// write is built from a read another process's write has replaced; storage
// that grants no lock refuses the write (ErrSyncStoreUnlocked), since only
// a tenant bridge, on its own disk, holds sync tokens. A read takes no lock:
// every write renames a whole file into place.

// SyncTokensFileName is the sync token store's file in the data dir.
const SyncTokensFileName = "synctokens.json"

// syncStoreSchema is the file's schema. A file of another is refused, so a
// later binary's file is never rewritten by this one, and validates nothing
// here.
const syncStoreSchema = 1

// maxSyncStoreBytes bounds a read of the file: a store of thousands of
// bridges' tokens is far below it.
const maxSyncStoreBytes = 4 << 20

// SyncToken is one sync token's record. Hash is the SHA-256 (hex) of the
// raw token, which the store never holds; ID is stable across rotation.
type SyncToken struct {
	ID        string     `json:"id"`
	BridgeID  string     `json:"bridgeId"`
	Hash      string     `json:"hash"`
	CreatedAt time.Time  `json:"createdAt"`
	RotatedAt *time.Time `json:"rotatedAt,omitempty"`
	// Generation is the bridge's writer generation its redemption activated,
	// 0 until a code redeems it: an unredeemed token authenticates nothing,
	// so a link is active only once its code is redeemed.
	Generation int64 `json:"generation,omitempty"`
}

// syncStoreFile is the file's whole shape. Generations is each bridge's last
// writer generation, kept past its tokens' revocation, so a link made again
// never takes an earlier one's.
type syncStoreFile struct {
	Schema      int              `json:"schema"`
	Tokens      []SyncToken      `json:"tokens"`
	Generations map[string]int64 `json:"generations,omitempty"`
}

// Errors of the sync token store.
var (
	// ErrSyncStoreBusy is a write that waited syncStoreLockWait for the
	// store's lock and wrote nothing.
	ErrSyncStoreBusy = errors.New("another bridge process is writing the sync token store; try again")
	// ErrSyncStoreUnlocked is a write on storage that grants no lock, which
	// writes nothing.
	ErrSyncStoreUnlocked = errors.New("the sync token store's directory grants no lock, so nothing was written")
	// ErrSyncStoreFull is a write that would take the file past what its
	// reader takes, which writes nothing: the store stays readable.
	ErrSyncStoreFull = errors.New("the sync token store is at its bound; revoke a bridge's tokens first")
	// errSyncStoreDamaged is a file that is there and does not read as a
	// store of this schema.
	errSyncStoreDamaged = errors.New("the sync token store does not read as a store of this version")
)

// ValidBridgeID reports whether id names a home bridge as the copy route
// takes one: 1 to 64 bytes of ASCII letters, digits, '_' and '-'. It is an
// element of an object's key (tenants/<tenant>/mirror/<bridge>/<object id>),
// so it holds no '/', no '.' and nothing a key or a log line would read
// otherwise.
func ValidBridgeID(id string) bool {
	return validIDBytes(id, 64)
}

// validIDBytes reports whether s is 1 to limit bytes of [A-Za-z0-9_-].
func validIDBytes(s string, limit int) bool {
	if s == "" || len(s) > limit {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// SyncStore is the sync token store. Safe for concurrent use.
type SyncStore struct {
	path string

	mu     sync.Mutex
	tokens []SyncToken
	// stamp is the file the tokens were read from, by its handle's stat:
	// nil where none was read since the last write, which makes the next
	// Validate read it again. stampAt is when it was read: a stamp read
	// within racyStamp of its file's modification time is never trusted,
	// since a rewrite in that tick (or a file index reused) can match it.
	stamp      os.FileInfo
	stampAt    time.Time
	unreadable bool

	// lockWait and tryLock are the lock's seams: a test shortens the wait
	// and stands in for the kernel's answer.
	lockWait time.Duration
	tryLock  func(*os.File) error
	// now is the clock of a record's times; nil for time.Now.
	now func() time.Time
}

// syncStoreLockWait is how long a write waits for the store's lock: a
// holder holds it from a read through a rename, a few milliseconds but for
// Windows' rename retries.
var syncStoreLockWait = atomicwrite.RenameRetryBudget() + time.Second

// syncStoreLockRetry is how often a write asks again for a lock another holds.
const syncStoreLockRetry = 10 * time.Millisecond

// racyStamp is how long after its file's modification time a stamp is read
// again whatever it says: past the coarsest timestamp a filesystem the
// bridge runs on keeps (FAT's two seconds).
const racyStamp = 2 * time.Second

// OpenSyncStore is the store at path, which may not exist yet. Nothing is
// read until a call needs it.
func OpenSyncStore(path string) *SyncStore {
	return &SyncStore{path: path, lockWait: syncStoreLockWait, tryLock: fsutil.TryLock}
}

// Path is the store's file.
func (s *SyncStore) Path() string { return s.path }

func (s *SyncStore) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// hashRaw is a raw token's stored form.
func hashRaw(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// newRawToken draws a raw token and its hash.
func newRawToken() (raw, hash string) {
	var buf [rawTokenBytes]byte
	// Since Go 1.24 crypto/rand.Read never returns an error: it crashes the
	// program rather than hand back predictable bytes.
	_, _ = rand.Read(buf[:])
	raw = base64.RawURLEncoding.EncodeToString(buf[:])
	return raw, hashRaw(raw)
}

// Validate reports the redeemed sync token raw names, comparing every hash in
// constant time; a token no code has redeemed is none. It writes nothing: a
// sync token's use is recorded nowhere, and no client version or device is
// kept for it. The file is read again whenever it is not the one last read; a
// read that fails keeps the tokens last read, said once each way, and a file
// that does not read as this schema's store validates nothing.
func (s *SyncStore) Validate(raw string) (SyncToken, bool) {
	if raw == "" {
		return SyncToken{}, false
	}
	want := []byte(hashRaw(raw))
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refreshLocked()
	var hit SyncToken
	found := false
	for _, t := range s.tokens {
		if subtle.ConstantTimeCompare([]byte(t.Hash), want) == 1 && t.Generation > 0 {
			hit, found = t, true
		}
	}
	return hit, found
}

// LinkOf is bridgeID's active link: the id and the writer generation of its
// redeemed sync token; ok is false while it has none (unlinked, or linked by
// a code no one has redeemed yet).
func (s *SyncStore) LinkOf(bridgeID string) (tokenID string, generation int64, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refreshLocked()
	for _, t := range s.tokens {
		if t.BridgeID == bridgeID && t.Generation > 0 {
			return t.ID, t.Generation, true
		}
	}
	return "", 0, false
}

// List is every sync token, read afresh where the file changed.
func (s *SyncStore) List() []SyncToken {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refreshLocked()
	return slices.Clone(s.tokens)
}

// refreshLocked reads the file again where it is not the one last read.
// Caller holds s.mu.
func (s *SyncStore) refreshLocked() {
	fi, err := os.Stat(s.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		s.tokens, s.stamp = nil, nil
		s.noteReadLocked(nil)
		return
	case err != nil:
		s.noteReadLocked(err)
		return
	case s.stamp != nil && os.SameFile(s.stamp, fi) && fi.Size() == s.stamp.Size() &&
		fi.ModTime().Equal(s.stamp.ModTime()) && s.stampAt.Sub(fi.ModTime()) > racyStamp:
		return
	}
	f, stamp, err := readSyncStore(s.path)
	switch {
	case errors.Is(err, errSyncStoreDamaged):
		// Another schema's file or a damaged one validates nothing.
		s.tokens, s.stamp = nil, nil
		s.noteReadLocked(err)
		return
	case err != nil:
		s.noteReadLocked(err)
		return
	}
	s.tokens, s.stamp, s.stampAt = f.Tokens, stamp, time.Now()
	s.noteReadLocked(nil)
}

// noteReadLocked says once that the store cannot be read, and once that it
// can again: while it cannot, sync tokens are judged by the ones last read.
func (s *SyncStore) noteReadLocked(err error) {
	switch {
	case err != nil && !s.unreadable:
		s.unreadable = true
		logger.Warn("sync token store unreadable; judging sync tokens by the ones last read",
			"path", s.path, "tokens", len(s.tokens), "err", err)
	case err == nil && s.unreadable:
		s.unreadable = false
		logger.Info("sync token store readable again", "path", s.path, "tokens", len(s.tokens))
	}
}

// readSyncStore reads the file whole: an empty store and a nil stamp where it
// is not there, errSyncStoreDamaged where it does not read as this schema's.
// The stamp is the stat of the handle the bytes came from.
func readSyncStore(path string) (syncStoreFile, os.FileInfo, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return syncStoreFile{Schema: syncStoreSchema}, nil, nil
	}
	if err != nil {
		return syncStoreFile{}, nil, err
	}
	defer f.Close()
	stamp, err := f.Stat()
	if err != nil {
		return syncStoreFile{}, nil, err
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxSyncStoreBytes+1))
	if err != nil {
		return syncStoreFile{}, nil, err
	}
	if len(raw) > maxSyncStoreBytes {
		return syncStoreFile{}, nil, fmt.Errorf("%w: past %d bytes", errSyncStoreDamaged, maxSyncStoreBytes)
	}
	var file syncStoreFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return syncStoreFile{}, nil, fmt.Errorf("%w: %v", errSyncStoreDamaged, err)
	}
	if file.Schema != syncStoreSchema {
		return syncStoreFile{}, nil, fmt.Errorf("%w: schema %d", errSyncStoreDamaged, file.Schema)
	}
	for _, t := range file.Tokens {
		if t.ID == "" || len(t.Hash) != hex.EncodedLen(sha256.Size) || !ValidBridgeID(t.BridgeID) {
			return syncStoreFile{}, nil, fmt.Errorf("%w: a record is incomplete", errSyncStoreDamaged)
		}
	}
	return file, stamp, nil
}

// Mint makes a sync token for bridgeID and returns its raw form, which the
// store never holds. `bridge pair --scope sync` prints none of it: it binds a
// code to the record (SyncCodes.Issue), and the redemption of the code
// rotates the token, so the secret a home bridge holds exists nowhere else.
// A token no code can redeem any more, unredeemed past SyncCodeTTL, is
// dropped in the same write, so abandoned links do not pile up.
func (s *SyncStore) Mint(bridgeID string) (raw string, tok SyncToken, err error) {
	if !ValidBridgeID(bridgeID) {
		return "", SyncToken{}, errors.New("a bridge id is 1 to 64 letters, digits, '_' or '-'")
	}
	raw, hash := newRawToken()
	now := s.clock().UTC()
	tok = SyncToken{ID: hash[:tokenIDLen], BridgeID: bridgeID, Hash: hash, CreatedAt: now}
	err = s.write(func(f *syncStoreFile) error {
		f.Tokens = append(slices.DeleteFunc(f.Tokens, func(t SyncToken) bool {
			return t.Generation == 0 && now.Sub(t.CreatedAt) > SyncCodeTTL
		}), tok)
		return nil
	})
	if err != nil {
		return "", SyncToken{}, err
	}
	return raw, tok, nil
}

// Redeem rotates the sync token id while it still carries wantHash, the hash
// its code was issued for (RotateIfHash's rule, backlog B160), activates the
// bridge's next writer generation on it, and ends every other sync token of
// its bridge in the same write: a bridge holds the token its last code
// redeemed, and none it was linked with before. ErrNotFound for a token gone
// (revoked) and ErrTokenChanged for one rotated since the code was issued,
// each with nothing written.
func (s *SyncStore) Redeem(id, wantHash string) (raw string, tok SyncToken, err error) {
	raw, hash := newRawToken()
	at := s.clock().UTC()
	err = s.write(func(f *syncStoreFile) error {
		i := slices.IndexFunc(f.Tokens, func(t SyncToken) bool { return t.ID == id })
		if i < 0 {
			return ErrNotFound
		}
		if f.Tokens[i].Hash != wantHash || wantHash == "" {
			return ErrTokenChanged
		}
		tok = f.Tokens[i]
		if f.Generations == nil {
			f.Generations = map[string]int64{}
		}
		f.Generations[tok.BridgeID]++
		tok.Hash, tok.RotatedAt, tok.Generation = hash, &at, f.Generations[tok.BridgeID]
		f.Tokens = append(slices.DeleteFunc(f.Tokens, func(t SyncToken) bool { return t.BridgeID == tok.BridgeID }), tok)
		return nil
	})
	if err != nil {
		return "", SyncToken{}, err
	}
	return raw, tok, nil
}

// RevokeBridge ends every sync token of bridgeID and reports how many it
// ended: an unlink. None is no error.
func (s *SyncStore) RevokeBridge(bridgeID string) (int, error) {
	if !ValidBridgeID(bridgeID) {
		return 0, errors.New("a bridge id is 1 to 64 letters, digits, '_' or '-'")
	}
	ended := 0
	err := s.write(func(f *syncStoreFile) error {
		n := len(f.Tokens)
		f.Tokens = slices.DeleteFunc(f.Tokens, func(t SyncToken) bool { return t.BridgeID == bridgeID })
		ended = n - len(f.Tokens)
		return nil
	})
	if err != nil {
		return 0, err
	}
	return ended, nil
}

// Revoke ends the sync token id; ErrNotFound where it is not there.
func (s *SyncStore) Revoke(id string) error {
	return s.write(func(f *syncStoreFile) error {
		i := slices.IndexFunc(f.Tokens, func(t SyncToken) bool { return t.ID == id })
		if i < 0 {
			return ErrNotFound
		}
		f.Tokens = slices.Delete(f.Tokens, i, i+1)
		return nil
	})
}

// write is every write of the store: under s.mu and the store's lock, the
// file read, changed by build and written in its place, and the store's
// memory taken from it. build changes the store it is handed, a read of its
// own; an error from it ends the write with nothing written.
func (s *SyncStore) write(build func(f *syncStoreFile) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	release, err := s.lockLocked()
	if err != nil {
		return err
	}
	defer release()
	f, _, err := readSyncStore(s.path)
	if err != nil {
		return fmt.Errorf("read the sync token store; nothing written: %w", err)
	}
	if err := build(&f); err != nil {
		return err
	}
	if err := s.writeFileLocked(f); err != nil {
		return err
	}
	s.tokens, s.stamp = f.Tokens, nil
	return nil
}

// lockLocked takes the store's interprocess lock and returns its release,
// which unlocks before it closes. Caller holds s.mu: the order is s.mu, then
// this lock, in every writer.
func (s *SyncStore) lockLocked() (func(), error) {
	dir, name := filepath.Dir(s.path), "."+filepath.Base(s.path)+".lock"
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("make the sync token store's directory: %w", err)
	}
	f, err := fsutil.OpenLockFileLike(dir, name, s.path)
	if err != nil {
		return nil, fmt.Errorf("open the sync token store's lock: %w", err)
	}
	deadline := time.Now().Add(s.lockWait)
	for {
		err := s.tryLock(f)
		switch {
		case err == nil:
			return func() {
				_ = fsutil.Unlock(f)
				_ = f.Close()
			}, nil
		case errors.Is(err, fsutil.ErrLocked):
			if !time.Now().Before(deadline) {
				_ = f.Close()
				return nil, ErrSyncStoreBusy
			}
			time.Sleep(syncStoreLockRetry)
		case fsutil.KeepsNoLocks(err):
			_ = f.Close()
			return nil, ErrSyncStoreUnlocked
		default:
			_ = f.Close()
			return nil, fmt.Errorf("take the sync token store's lock: %w", err)
		}
	}
}

// writeFileLocked stages f beside the store, 0600 and with the owner of the
// file it replaces, and renames it over it; a file past what its reader takes
// is never written (ErrSyncStoreFull). Written compact, so a write that adds
// no token is never larger than the store its reader took: a revocation
// always lands.
func (s *SyncStore) writeFileLocked(f syncStoreFile) error {
	f.Schema = syncStoreSchema
	if f.Tokens == nil {
		f.Tokens = []SyncToken{}
	}
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	if len(data)+1 > maxSyncStoreBytes {
		return ErrSyncStoreFull
	}
	return writeFileBeside(s.path, append(data, '\n'))
}

// writeFileBeside writes data at path through a staged file in its
// directory: 0600 and synced, with the owner of the entry it replaces (a
// root run keeps the service user's file), renamed into place.
func writeFileBeside(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return fmt.Errorf("stage %s: %w", filepath.Base(path), err)
	}
	tmpName := tmp.Name()
	defer func() {
		if tmpName != "" {
			_ = os.Remove(tmpName)
		}
	}()
	defer func() { _ = tmp.Close() }()
	if err := tmp.Chmod(0o600); err != nil {
		return fmt.Errorf("chmod %s: %w", filepath.Base(path), err)
	}
	if err := fsutil.KeepOwner(tmp, path); err != nil {
		return fmt.Errorf("keep the owner of %s: %w", filepath.Base(path), err)
	}
	if _, err := tmp.Write(data); err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("sync %s: %w", filepath.Base(path), err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", filepath.Base(path), err)
	}
	if err := atomicwrite.RenameWithRetry(tmpName, path); err != nil {
		return fmt.Errorf("commit %s: %w", filepath.Base(path), err)
	}
	tmpName = ""
	return nil
}

// absent reports whether err, from a read or a removal of a file the store
// writes, means it is not there. On Windows a permission error reads as
// absent too: a file whose delete is pending refuses every open with
// ERROR_ACCESS_DENIED (the login ticket's ticketAbsent, internal/adminauth).
// goos is a parameter so the Windows arm runs on every CI leg.
func absent(err error, goos string) bool {
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	return goos == "windows" && errors.Is(err, fs.ErrPermission)
}
