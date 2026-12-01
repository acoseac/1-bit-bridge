package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// Sync codes (backlog B1): the one-time code a home bridge redeems for its
// sync token. `bridge pair --scope sync --code-only` mints the token and a
// code bound to it, in another process than the serve that redeems it on
// POST /v1/mirror/redeem, so each code is a file of its own in the data dir,
// as each console login ticket is (internal/adminauth, ticket.go): named by
// the code's SHA-256 (synccode-<hex>.json), 0600, holding the token's ID, its
// hash when the code was issued, the scope, the bridge and the expiry, and
// never the code. A mint creates its own file and a redemption removes its
// own, so no process rewrites a code another wrote. The redemption reads the
// file, removes it, and only then judges it (take before judging): of two
// redemptions one removal wins, and a code presented once is spent whatever
// it turned out to be. The control plane hands the code, never a token, to
// the app; the token's secret, rotated at the redemption, exists only on the
// home bridge.

// SyncCodeTTL is how long a sync code stays redeemable once issued.
const SyncCodeTTL = 10 * time.Minute

// maxLiveSyncCodes bounds the live code files a mint adds to: a mint at the
// bound is refused and evicts nothing, since every file is a code somebody
// may hold.
const maxLiveSyncCodes = 32

// syncCodeSchema is a code file's schema; syncCodeScope is the one scope a
// code names.
const (
	syncCodeSchema = 1
	syncCodeScope  = "sync"
)

// syncCodePrefix and syncCodeSuffix bound every code file's name.
const (
	syncCodePrefix = "synccode-"
	syncCodeSuffix = ".json"
)

// ErrSyncCodeInvalid is every reason a code does not redeem: unknown, spent,
// expired, damaged or of another scope. A caller never tells them apart.
var ErrSyncCodeInvalid = errors.New("the sync code is not valid")

// SyncCode is what a code's file holds: the token it redeems, the token's
// hash when the code was issued, its bridge and its expiry.
type SyncCode struct {
	TokenID, TokenHash, BridgeID string
	ExpiresAt                    time.Time
}

// syncCodeFile is a code file's shape.
type syncCodeFile struct {
	Schema    int    `json:"schema"`
	Scope     string `json:"scope"`
	TokenID   string `json:"tokenId"`
	TokenHash string `json:"tokenHash"`
	BridgeID  string `json:"bridgeId"`
	ExpiresAt int64  `json:"expiresAt"`
}

// SyncCodes is the code files in one directory, the data dir. Safe for
// concurrent use within one process; across processes each file is written
// and removed atomically on its own.
type SyncCodes struct {
	dir string
	mu  sync.Mutex
	// now is the clock; nil for time.Now.
	now func() time.Time
}

// NewSyncCodes is the codes of dir.
func NewSyncCodes(dir string) *SyncCodes { return &SyncCodes{dir: dir} }

func (c *SyncCodes) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// ValidSyncCodeShape reports whether code is a code's shape: 43 bytes of
// base64url, 32 random bytes unpadded. Anything else is refused before it
// is hashed or a file is asked for.
func ValidSyncCodeShape(code string) bool {
	if len(code) != 43 {
		return false
	}
	for i := 0; i < len(code); i++ {
		ch := code[i]
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_') {
			return false
		}
	}
	return true
}

func (c *SyncCodes) pathOf(code string) string {
	sum := sha256.Sum256([]byte(code))
	return filepath.Join(c.dir, syncCodePrefix+hex.EncodeToString(sum[:])+syncCodeSuffix)
}

// Issue writes a code bound to tok, the token as its mint wrote it, and
// returns the code and its expiry. The code files that can never redeem
// again are removed first; past maxLiveSyncCodes live ones, it refuses.
func (c *SyncCodes) Issue(tok SyncToken) (string, time.Time, error) {
	if tok.ID == "" || tok.Hash == "" || !ValidBridgeID(tok.BridgeID) {
		return "", time.Time{}, errors.New("a sync code needs a sync token")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.clock()
	var buf [32]byte
	_, _ = rand.Read(buf[:])
	code := base64.RawURLEncoding.EncodeToString(buf[:])
	expires := now.Add(SyncCodeTTL).UTC()
	body, err := json.Marshal(syncCodeFile{
		Schema: syncCodeSchema, Scope: syncCodeScope, TokenID: tok.ID, TokenHash: tok.Hash,
		BridgeID: tok.BridgeID, ExpiresAt: expires.UnixNano(),
	})
	if err != nil {
		return "", time.Time{}, err
	}
	if err := os.MkdirAll(c.dir, 0o700); err != nil {
		return "", time.Time{}, fmt.Errorf("make the sync codes' directory: %w", err)
	}
	if err := writeFileBeside(c.pathOf(code), body); err != nil {
		return "", time.Time{}, err
	}
	// Counted once its own file is there, so issuers in processes of their
	// own, which share no mutex, never leave more than the cap between them.
	if live, err := c.pruneLocked(now); err != nil || live > maxLiveSyncCodes {
		_ = os.Remove(c.pathOf(code))
		if err == nil {
			err = errors.New("too many live sync codes; wait for one to expire")
		}
		return "", time.Time{}, err
	}
	return code, expires, nil
}

// errSyncCodeDamaged is a code file that was read and does not parse.
var errSyncCodeDamaged = errors.New("a sync code file is damaged")

func readSyncCodeFile(path string) (syncCodeFile, error) {
	// Opened as a file: a named pipe at a code's name is refused at once,
	// never waited on, and is no code (damaged), as any entry no mint wrote.
	file, _, err := fsutil.OpenAsFile(path)
	var notFile *fsutil.NotAFileError
	if errors.As(err, &notFile) {
		return syncCodeFile{}, fmt.Errorf("%w: %v", errSyncCodeDamaged, err)
	}
	if err != nil {
		return syncCodeFile{}, err
	}
	defer file.Close()
	b, err := io.ReadAll(io.LimitReader(file, 4<<10))
	if err != nil {
		return syncCodeFile{}, err
	}
	var f syncCodeFile
	if err := json.Unmarshal(b, &f); err != nil {
		return syncCodeFile{}, fmt.Errorf("%w: %v", errSyncCodeDamaged, err)
	}
	return f, nil
}

// live reports whether f can still redeem at now.
func (f syncCodeFile) live(now time.Time) bool {
	return f.Schema == syncCodeSchema && f.Scope == syncCodeScope && f.TokenID != "" && f.TokenHash != "" &&
		ValidBridgeID(f.BridgeID) && now.Before(time.Unix(0, f.ExpiresAt))
}

// Take spends code: its file read, then removed, then judged. Every answer
// about the code is ErrSyncCodeInvalid; any other error is about the store
// (the file could not be read or removed) and leaves the code unspent. A
// code that does not exist costs the open of a name that is not there, and
// writes nothing.
func (c *SyncCodes) Take(code string) (SyncCode, error) {
	if !ValidSyncCodeShape(code) {
		return SyncCode{}, ErrSyncCodeInvalid
	}
	path := c.pathOf(code)
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.clock()
	f, err := readSyncCodeFile(path)
	switch {
	case errors.Is(err, errSyncCodeDamaged):
		if rmErr := os.Remove(path); rmErr != nil && !absent(rmErr, runtime.GOOS) {
			return SyncCode{}, fmt.Errorf("remove a damaged sync code: %w", rmErr)
		}
		return SyncCode{}, ErrSyncCodeInvalid
	case err != nil && absent(err, runtime.GOOS):
		return SyncCode{}, ErrSyncCodeInvalid
	case err != nil:
		return SyncCode{}, fmt.Errorf("read the sync code: %w", err)
	}
	if beforeSyncCodeSpendHook != nil {
		beforeSyncCodeSpendHook()
	}
	if err := os.Remove(path); err != nil {
		if absent(err, runtime.GOOS) {
			return SyncCode{}, ErrSyncCodeInvalid
		}
		return SyncCode{}, fmt.Errorf("spend the sync code: %w", err)
	}
	if !f.live(now) {
		return SyncCode{}, ErrSyncCodeInvalid
	}
	return SyncCode{TokenID: f.TokenID, TokenHash: f.TokenHash, BridgeID: f.BridgeID, ExpiresAt: time.Unix(0, f.ExpiresAt).UTC()}, nil
}

// beforeSyncCodeSpendHook is a test-only seam (nil in production), fired in a
// redemption between the read of its code's file and the removal that spends
// it.
var beforeSyncCodeSpendHook func()

// pruneLocked removes the code files that can never redeem again (expired,
// damaged, of another schema) and counts the ones that still can. A file
// that cannot be read is counted, since it may be live; an entry that is not
// a regular file is no code, whatever its name. Caller holds c.mu.
func (c *SyncCodes) pruneLocked(now time.Time) (int, error) {
	entries, err := os.ReadDir(c.dir)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("list the sync codes: %w", err)
	}
	live := 0
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || !syncCodeName(name) {
			continue
		}
		path := filepath.Join(c.dir, name)
		f, err := readSyncCodeFile(path)
		switch {
		case err == nil && f.live(now):
			live++
		case err == nil, errors.Is(err, errSyncCodeDamaged):
			_ = os.Remove(path)
		case absent(err, runtime.GOOS):
		default:
			live++
		}
	}
	return live, nil
}

// syncCodeName reports whether name is a code file's: the prefix, 64
// lower-case hex characters, the suffix.
func syncCodeName(name string) bool {
	if len(name) != len(syncCodePrefix)+64+len(syncCodeSuffix) ||
		!strings.HasPrefix(name, syncCodePrefix) || !strings.HasSuffix(name, syncCodeSuffix) {
		return false
	}
	for _, ch := range name[len(syncCodePrefix) : len(name)-len(syncCodeSuffix)] {
		if !(ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'f') {
			return false
		}
	}
	return true
}
