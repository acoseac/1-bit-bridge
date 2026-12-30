package auth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// uploadIDPrefix begins the id of every upload token and of no device's,
// which is hex, so an id says which of the two files its token is in.
const uploadIDPrefix = "up_"

// IsUploadID reports whether id is spelled as an upload token's.
func IsUploadID(id string) bool { return strings.HasPrefix(id, uploadIDPrefix) }

// grantPattern is what a grant may be: see ValidGrant.
var grantPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// ValidGrant reports whether grant is a word a permission can go by: 1 to 64
// characters of A-Z, a-z, 0-9, _ and -.
func ValidGrant(grant string) bool { return grantPattern.MatchString(grant) }

// UploadToken is the stored, hash-only record of a token that can add music
// to the library and do nothing else. Grant is its maker's own word for the
// permission: a grant has one token at most (UploadStore.Make).
type UploadToken struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Hash      string    `json:"hash"` // SHA-256 hex of the raw token bytes
	CreatedAt time.Time `json:"createdAt"`
	Grant     string    `json:"grant"`
}

var (
	// ErrUploadTokensUnreadable is every answer of the store while its file is
	// there and cannot be read, or holds anything but the tokens this store
	// writes. It says nothing about the token asked for, so whoever asked
	// refuses it without calling it unknown.
	ErrUploadTokensUnreadable = errors.New("the upload tokens cannot be read, so every one of them is refused")

	// ErrUploadTokensBusy is a write that waited uploadLockWait for the file's
	// lock while another writer held it.
	ErrUploadTokensBusy = errors.New("another bridge process is writing the upload tokens; try again")

	// ErrUploadTokensNoLock is a write whose lock could not be had at all. It
	// does not say that the storage keeps none, which an ENOLCK does not show.
	ErrUploadTokensNoLock = errors.New("the storage gave no lock for the upload tokens, and they are never written without one")
)

// UploadStore is the upload tokens' file, <dataDir>/upload-tokens.json. It is
// a type of its own and not a mode of Store, and its tokens are never written
// to tokens.json: a bridge program that does not know a field saying "upload
// only" would take such a row for a paired device's, with all a device may
// read, after a rollback or a restore on this machine.
//
// It keeps no token in memory: every check, list and write reads the file, so
// a token revoked by another process is refused at the next check, and a file
// that cannot be read or is damaged refuses every token, one it took a moment
// ago included, until it reads again. Store does the opposite on purpose (it
// skips a read whose stat did not change and goes on with the last good copy),
// since refusing there would unpair every phone over a permissions mistake;
// here a last good copy is a revoked token that still works.
//
// Make, Revoke and RevokeGrant are its only writers, and each holds the file's
// interprocess lock from its read through its rename (change). When a token
// was last used is not recorded, since that would be a writer more, on a path
// that a revoked token's holder drives.
type UploadStore struct {
	path string

	// lockWait bounds a write's wait for the lock and tryLock takes it:
	// uploadLockWait and fsutil.TryLock, but in a test.
	lockWait time.Duration
	tryLock  func(*os.File) error

	// stepHook, when set, is told of each step of a write before it runs, the
	// lock held, and fails the step with what it returns; waitHook is called
	// when a write first finds the lock held by another. Test seams, nil in
	// production, on the store they serve.
	stepHook atomic.Pointer[func(step string) error]
	waitHook atomic.Pointer[func()]
}

// uploadLockWait is how long a write waits for the lock: the time a holder's
// rename can take on Windows, and a second.
var uploadLockWait = atomicwrite.RenameRetryBudget() + time.Second

// NewUploadStore is the store over the file at path. It reads nothing, so no
// state of the file keeps a server from starting.
func NewUploadStore(path string) *UploadStore {
	return &UploadStore{path: path, lockWait: uploadLockWait, tryLock: fsutil.TryLock}
}

// List returns every upload token, as the file holds them now: none where
// there is no file, and an ErrUploadTokensUnreadable where the file cannot be
// read or any part of it is damaged.
func (s *UploadStore) List() ([]UploadToken, error) {
	var data []byte
	err := atomicwrite.ReadWithRetryCtx(context.Background(), func() (err error) {
		data, err = os.ReadFile(s.path)
		return err
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var tokens []UploadToken
	if err == nil {
		if tokens, err = parseUploadTokens(data); err != nil {
			err = fmt.Errorf("%s is damaged: %w", s.path, err)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUploadTokensUnreadable, err)
	}
	return tokens, nil
}

// parseUploadTokens reads a whole file of upload tokens, or says what in it no
// write of this store puts there. One bad row condemns the file: a row that
// was altered, or copied from tokens.json, says the rest cannot be trusted
// either. An empty file and a null are no list: a writer of ours leaves `[]`,
// and a file cut short must not read as "no tokens".
func parseUploadTokens(data []byte) ([]UploadToken, error) {
	if !bytes.HasPrefix(bytes.TrimSpace(data), []byte("[")) {
		return nil, errors.New("the file holds no list")
	}
	var tokens []UploadToken
	if err := json.Unmarshal(data, &tokens); err != nil {
		return nil, err
	}
	ids, grants := map[string]bool{}, map[string]bool{}
	for i, t := range tokens {
		hash, err := hex.DecodeString(t.Hash)
		switch {
		case !IsUploadID(t.ID):
			return nil, fmt.Errorf("row %d's id does not begin with %s", i+1, uploadIDPrefix)
		case err != nil || len(hash) != sha256.Size:
			return nil, fmt.Errorf("row %d's hash is not 64 hex digits", i+1)
		case !ValidGrant(t.Grant):
			return nil, fmt.Errorf("row %d's grant is not 1 to 64 of A-Z a-z 0-9 _ -", i+1)
		case ids[t.ID] || grants[t.Grant]:
			return nil, fmt.Errorf("row %d has the id or the grant of a row before it", i+1)
		}
		ids[t.ID], grants[t.Grant] = true, true
	}
	return tokens, nil
}

// Check returns the upload token rawToken is. It answers ErrNotFound for one
// the file does not hold; any other error says that the file could not be
// read, and nothing about rawToken. The comparison is constant-time, as in
// Store.Validate.
func (s *UploadStore) Check(rawToken string) (UploadToken, error) {
	tokens, err := s.List()
	if err != nil {
		return UploadToken{}, err
	}
	want := sha256.Sum256([]byte(rawToken))
	for _, t := range tokens {
		if hash, err := hex.DecodeString(t.Hash); err == nil && subtle.ConstantTimeCompare(hash, want[:]) == 1 {
			return t, nil
		}
	}
	return UploadToken{}, ErrNotFound
}

// Get returns the upload token with id, or ErrNotFound.
func (s *UploadStore) Get(id string) (UploadToken, error) {
	tokens, err := s.List()
	if err != nil {
		return UploadToken{}, err
	}
	for _, t := range tokens {
		if t.ID == id {
			return t, nil
		}
	}
	return UploadToken{}, ErrNotFound
}

// Make makes a token for grant and returns the raw token, which is kept
// nowhere, and its record. A grant that has a token gets the new one in its
// place, in the same write: never two, and after a crash the old one or the
// new one.
func (s *UploadStore) Make(grant, name string) (rawToken string, tok UploadToken, err error) {
	if name == "" {
		return "", UploadToken{}, errors.New("name must not be empty")
	}
	if !ValidGrant(grant) {
		return "", UploadToken{}, errors.New("a grant is 1 to 64 characters of A-Z a-z 0-9 _ -")
	}
	rawToken, hashHex, err := newSecret()
	if err != nil {
		return "", UploadToken{}, err
	}
	tok = UploadToken{
		ID:        uploadIDPrefix + hashHex[:tokenIDLen],
		Name:      name,
		Hash:      hashHex,
		CreatedAt: time.Now().UTC(),
		Grant:     grant,
	}
	if err := fsutil.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return "", UploadToken{}, fmt.Errorf("make the upload tokens' directory: %w", err)
	}
	if err := s.change(func(cur []UploadToken) ([]UploadToken, error) {
		others := slices.DeleteFunc(cur, func(t UploadToken) bool { return t.Grant == grant })
		return append(others, tok), nil
	}); err != nil {
		return "", UploadToken{}, err
	}
	return rawToken, tok, nil
}

// Revoke takes the token with id out of the file, or answers ErrNotFound.
func (s *UploadStore) Revoke(id string) error {
	return s.revoke(func(t UploadToken) bool { return t.ID == id })
}

// RevokeGrant takes grant's token out of the file, or answers ErrNotFound.
func (s *UploadStore) RevokeGrant(grant string) error {
	return s.revoke(func(t UploadToken) bool { return t.Grant == grant })
}

func (s *UploadStore) revoke(gone func(UploadToken) bool) error {
	// Where the directory is not there no token is either, and none is being
	// made: Make makes the directory before it asks for the lock.
	if _, err := os.Stat(filepath.Dir(s.path)); errors.Is(err, fs.ErrNotExist) {
		return ErrNotFound
	}
	return s.change(func(cur []UploadToken) ([]UploadToken, error) {
		kept := slices.DeleteFunc(cur, gone)
		if len(kept) == len(cur) {
			return nil, ErrNotFound
		}
		return kept, nil
	})
}

// change is the one way the file is written: with its lock held it reads the
// file, hands build the tokens in it, which are build's to alter, and puts
// what build returns in their place. An error, build's own included, leaves
// the file as it was.
//
// The lock comes before the read, never after it: held from the read through
// the rename it keeps every other writer out between the two, so no second
// read is needed before the rename (Store and adminauth's store, which read
// first, make one). A list read before the lock would put a token back that
// another process revoked while this one waited.
func (s *UploadStore) change(build func(cur []UploadToken) ([]UploadToken, error)) error {
	release, err := s.lock()
	if err != nil {
		return err
	}
	defer release()
	cur, err := s.List()
	if err != nil {
		return err
	}
	next, err := build(cur)
	if err != nil {
		return err
	}
	return s.write(next)
}

// lock takes the exclusive kernel lock every write holds, on a hidden file
// beside the store's as adminauth's store takes its own, and returns what lets
// it go. Without the lock nothing is written, whatever kept it from being
// taken: adminauth goes on where the storage keeps no locks, and two unlocked
// writers here would bring a revoked token back.
func (s *UploadStore) lock() (release func(), err error) {
	f, err := fsutil.OpenLockFileLike(filepath.Dir(s.path), "."+filepath.Base(s.path)+".lock", s.path)
	if err != nil {
		return nil, fmt.Errorf("the upload tokens' lock could not be opened: %w", err)
	}
	err = fsutil.WaitLock(f, s.lockWait, s.tryLock, func() {
		if hook := s.waitHook.Load(); hook != nil {
			(*hook)()
		}
	})
	if err == nil {
		return func() {
			_ = fsutil.Unlock(f)
			_ = f.Close()
		}, nil
	}
	_ = f.Close()
	switch {
	case errors.Is(err, fsutil.ErrLocked):
		return nil, ErrUploadTokensBusy
	case fsutil.KeepsNoLocks(err):
		return nil, fmt.Errorf("%w: %w", ErrUploadTokensNoLock, err)
	default:
		return nil, fmt.Errorf("the upload tokens' lock could not be taken: %w", err)
	}
}

// write stages tokens beside the file and renames them over it, in
// Store.writeLocked's order: the owner is given before the bytes are written.
// Caller holds the lock.
func (s *UploadStore) write(tokens []UploadToken) error {
	data, err := json.MarshalIndent(tokens, "", "  ")
	if err != nil {
		return err
	}
	// Nothing is written that the next read would refuse for every token: a
	// null for no tokens, or a drawn id that another row has already.
	if _, err := parseUploadTokens(data); err != nil {
		return fmt.Errorf("the upload tokens were not written: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".upload-tokens-*.json")
	if err != nil {
		return fmt.Errorf("temp file: %w", err)
	}
	landed := false
	defer func() {
		if !landed {
			_ = os.Remove(tmp.Name())
		}
	}()
	defer tmp.Close() // before the Remove: Windows removes no open file
	for _, step := range []struct {
		name string
		run  func() error
	}{
		{"chmod", func() error { return tmp.Chmod(0o600) }},
		{"keep the owner of", func() error { return fsutil.KeepOwner(tmp, s.path) }},
		{"write", func() error { _, err := tmp.Write(append(data, '\n')); return err }},
		{"sync", tmp.Sync},
		{"close", tmp.Close},
		{"rename", func() error { return atomicwrite.RenameWithRetry(tmp.Name(), s.path) }},
	} {
		if hook := s.stepHook.Load(); hook != nil {
			if err := (*hook)(step.name); err != nil {
				return fmt.Errorf("%s the upload tokens: %w", step.name, err)
			}
		}
		if err := step.run(); err != nil {
			return fmt.Errorf("%s the upload tokens: %w", step.name, err)
		}
	}
	landed = true
	return nil
}
