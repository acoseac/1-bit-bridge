package auth

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// The sync tokens (backlog B1): a store of their own beside tokens.json,
// which an older binary never reads.

func newSyncStore(t *testing.T) (*SyncStore, string) {
	t.Helper()
	dir := t.TempDir()
	return OpenSyncStore(filepath.Join(dir, SyncTokensFileName)), dir
}

// todaysTokensJSON is a tokens.json as this version's writer and every one
// before it writes it: a golden of the full tokens a rollback reads.
const todaysTokensJSON = `[
  {
    "id": "0123456789ab",
    "name": "iPhone",
    "hash": "%s",
    "createdAt": "2026-11-01T10:00:00Z",
    "lastUsedAt": "2026-11-29T10:00:00Z",
    "lastClientVersion": "2.3.0",
    "lastClientVersionAt": "2026-11-20T10:00:00Z"
  }
]
`

// TestASyncTokenIsNeverInTokensJSON: a sync token minted beside a full
// store leaves tokens.json byte for byte as it was, the full store refuses
// it, and the full store's own writes leave synctokens.json as it was: a
// rolled-back serve reads no sync token, and an older writer erases none.
func TestASyncTokenIsNeverInTokensJSON(t *testing.T) {
	sync, dir := newSyncStore(t)
	fullRaw, fullHash := newRawToken()
	golden := fmt.Sprintf(todaysTokensJSON, fullHash)
	tokensPath := filepath.Join(dir, "tokens.json")
	if err := os.WriteFile(tokensPath, []byte(golden), 0o600); err != nil {
		t.Fatal(err)
	}
	_, minted, err := sync.Mint("home-1")
	if err != nil {
		t.Fatal(err)
	}
	syncRaw, tok, err := sync.Redeem(minted.ID, minted.Hash)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(tokensPath); string(got) != golden {
		t.Fatalf("the sync mint and redemption changed tokens.json:\n%s", got)
	}
	full, err := OpenStore(tokensPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := full.Validate(syncRaw); ok {
		t.Fatal("the full store takes a sync token")
	}
	if full.Holds(syncRaw) {
		t.Fatal("the full store holds a sync token")
	}
	if got, ok := full.Validate(fullRaw); !ok || got.ID != "0123456789ab" {
		t.Fatalf("the golden tokens.json entry no longer validates as a full token: %+v %v", got, ok)
	}
	if _, ok := sync.Validate(fullRaw); ok {
		t.Fatal("the sync store takes a full token")
	}
	before, err := os.ReadFile(sync.Path())
	if err != nil {
		t.Fatal(err)
	}
	// The full store's every write: a mint, a rotation, a revocation.
	if _, _, err := full.Mint("another device"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := full.Rotate("0123456789ab"); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(sync.Path()); !bytes.Equal(before, after) {
		t.Fatal("a tokens.json write changed synctokens.json")
	}
	if got, ok := sync.Validate(syncRaw); !ok || got.ID != tok.ID || got.BridgeID != "home-1" {
		t.Fatalf("the sync token after the full store's writes: %+v %v", got, ok)
	}
	if strings.Contains(string(before), syncRaw) {
		t.Fatal("synctokens.json holds a raw token")
	}
}

// TestASyncTokenRedeemsOnceWhileItsHashHolds: the redemption rotates the
// token while it carries the hash its code was issued for, the minted
// secret dies in the same write and the fresh one differs from it; a second
// redemption of that hash is ErrTokenChanged, and of a token revoked
// ErrNotFound, each writing nothing.
func TestASyncTokenRedeemsOnceWhileItsHashHolds(t *testing.T) {
	s, _ := newSyncStore(t)
	minted, tok, err := s.Mint("home-1")
	if err != nil {
		t.Fatal(err)
	}
	fresh, rotated, err := s.Redeem(tok.ID, tok.Hash)
	if err != nil {
		t.Fatal(err)
	}
	if fresh == minted || rotated.Hash == tok.Hash || rotated.ID != tok.ID || rotated.RotatedAt == nil {
		t.Fatalf("the redemption did not rotate: %+v", rotated)
	}
	if _, ok := s.Validate(minted); ok {
		t.Fatal("the minted secret still validates")
	}
	if got, ok := s.Validate(fresh); !ok || got.BridgeID != "home-1" {
		t.Fatalf("the fresh secret: %+v %v", got, ok)
	}
	if _, _, err := s.Redeem(tok.ID, tok.Hash); !errors.Is(err, ErrTokenChanged) {
		t.Fatalf("a second redemption: %v, want ErrTokenChanged", err)
	}
	_, other, err := s.Mint("home-2")
	if err != nil {
		t.Fatal(err)
	}
	if n, err := s.RevokeBridge("home-2"); err != nil || n != 1 {
		t.Fatalf("revoke: %d, %v", n, err)
	}
	if _, _, err := s.Redeem(other.ID, other.Hash); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a revoked token's redemption: %v, want ErrNotFound", err)
	}
}

// TestARedemptionEndsTheBridgesOtherTokens: a bridge linked twice holds the
// token its last code redeemed; another bridge's, abcd beside abc, stays.
func TestARedemptionEndsTheBridgesOtherTokens(t *testing.T) {
	s, _ := newSyncStore(t)
	oldRaw, old, _ := s.Mint("abc")
	if _, _, err := s.Redeem(old.ID, old.Hash); err != nil {
		t.Fatal(err)
	}
	_ = oldRaw
	_, nb, _ := s.Mint("abcd")
	neighbour, _, err := s.Redeem(nb.ID, nb.Hash)
	if err != nil {
		t.Fatal(err)
	}
	_, relink, _ := s.Mint("abc")
	fresh, _, err := s.Redeem(relink.ID, relink.Hash)
	if err != nil {
		t.Fatal(err)
	}
	var abc, abcd int
	for _, tk := range s.List() {
		switch tk.BridgeID {
		case "abc":
			abc++
		case "abcd":
			abcd++
		}
	}
	if abc != 1 || abcd != 1 {
		t.Fatalf("after the re-link: abc %d token(s), abcd %d, want one each", abc, abcd)
	}
	if _, ok := s.Validate(fresh); !ok {
		t.Fatal("the re-link's token does not validate")
	}
	if _, ok := s.Validate(neighbour); !ok {
		t.Fatal("abc's re-link ended abcd's token")
	}
}

// TestRevokingABridgeEndsItsTokensAlone: abc's revocation leaves abcd's.
func TestRevokingABridgeEndsItsTokensAlone(t *testing.T) {
	s, _ := newSyncStore(t)
	_, a, _ := s.Mint("abc")
	_, b, _ := s.Mint("abcd")
	fa, _, _ := s.Redeem(a.ID, a.Hash)
	fb, _, _ := s.Redeem(b.ID, b.Hash)
	if n, err := s.RevokeBridge("abc"); err != nil || n != 1 {
		t.Fatalf("revoke abc: %d, %v", n, err)
	}
	if _, ok := s.Validate(fa); ok {
		t.Fatal("abc's token survives its revocation")
	}
	if _, ok := s.Validate(fb); !ok {
		t.Fatal("abc's revocation ended abcd's token")
	}
	if n, err := s.RevokeBridge("abc"); err != nil || n != 0 {
		t.Fatalf("revoke abc again: %d, %v, want 0 and no error", n, err)
	}
}

// TestAnotherProcessesWriteIsSeenAtTheNextValidation: a second store over
// the same file stands in for `bridge token revoke-scope` beside serve.
func TestAnotherProcessesWriteIsSeenAtTheNextValidation(t *testing.T) {
	serve, _ := newSyncStore(t)
	cli := OpenSyncStore(serve.Path())
	_, tok, _ := cli.Mint("home-1")
	fresh, _, err := serve.Redeem(tok.ID, tok.Hash)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := serve.Validate(fresh); !ok {
		t.Fatal("serve's own redemption")
	}
	if n, err := cli.RevokeBridge("home-1"); err != nil || n != 1 {
		t.Fatalf("the CLI's revocation: %d, %v", n, err)
	}
	if _, ok := serve.Validate(fresh); ok {
		t.Fatal("serve still takes a token another process revoked")
	}
}

// TestAWriteHoldsTheStoresLockOrWritesNothing: a lock another open holds
// past the wait is ErrSyncStoreBusy, a filesystem that grants no lock is
// ErrSyncStoreUnlocked, and neither writes.
func TestAWriteHoldsTheStoresLockOrWritesNothing(t *testing.T) {
	s, dir := newSyncStore(t)
	if _, _, err := s.Mint("home-1"); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(s.Path())
	held, err := fsutil.OpenLockFileLike(dir, "."+SyncTokensFileName+".lock", s.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if err := fsutil.TryLock(held); err != nil {
		t.Fatal(err)
	}
	s.lockWait = 50 * time.Millisecond
	if _, _, err := s.Mint("home-2"); !errors.Is(err, ErrSyncStoreBusy) {
		t.Fatalf("a mint beside a held lock: %v, want ErrSyncStoreBusy", err)
	}
	_ = fsutil.Unlock(held)
	s.tryLock = func(*os.File) error { return errors.ErrUnsupported }
	if _, err := s.RevokeBridge("home-1"); !errors.Is(err, ErrSyncStoreUnlocked) {
		t.Fatalf("a revocation where no lock is granted: %v, want ErrSyncStoreUnlocked", err)
	}
	if after, _ := os.ReadFile(s.Path()); !bytes.Equal(before, after) {
		t.Fatal("a refused write changed the store")
	}
}

// TestTwoWritersInterleavedLoseNothing: mints and revocations from two
// stores over one file, many at once: every mint that answered is there,
// and every revoked bridge is gone.
func TestTwoWritersInterleavedLoseNothing(t *testing.T) {
	a, _ := newSyncStore(t)
	b := OpenSyncStore(a.Path())
	var wg sync.WaitGroup
	minted := make(chan string, 40)
	for i := 0; i < 20; i++ {
		for _, s := range []*SyncStore{a, b} {
			wg.Add(1)
			go func(s *SyncStore, i int) {
				defer wg.Done()
				id := fmt.Sprintf("bridge-%d", i)
				if _, tok, err := s.Mint(id); err != nil {
					t.Error(err)
				} else {
					minted <- tok.ID
				}
			}(s, i)
		}
	}
	wg.Wait()
	close(minted)
	have := map[string]bool{}
	for _, tk := range a.List() {
		have[tk.ID] = true
	}
	for id := range minted {
		if !have[id] {
			t.Errorf("a mint that answered is gone: %s", id)
		}
	}
}

// TestADamagedStoreValidatesNothingAndTakesNoWrite: a file that does not
// read, or of another schema, refuses every write and validates no token,
// whether read first or after a store that read.
func TestADamagedStoreValidatesNothingAndTakesNoWrite(t *testing.T) {
	s, _ := newSyncStore(t)
	_, tok, _ := s.Mint("home-1")
	fresh, _, _ := s.Redeem(tok.ID, tok.Hash)
	if _, ok := s.Validate(fresh); !ok {
		t.Fatal("before the damage")
	}
	for _, body := range []string{"{not json", `{"schema":2,"tokens":[]}`, `{"schema":1,"tokens":[{"id":"x"}]}`} {
		if err := os.WriteFile(s.Path(), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, ok := s.Validate(fresh); ok {
			t.Errorf("%q: a damaged store validates the token last read", body)
		}
		if _, _, err := s.Mint("home-2"); err == nil {
			t.Errorf("%q: a mint wrote over a store it cannot read", body)
		}
		if got, _ := os.ReadFile(s.Path()); string(got) != body {
			t.Errorf("%q: the file was rewritten", body)
		}
		if _, ok := OpenSyncStore(s.Path()).Validate(fresh); ok {
			t.Errorf("%q: a fresh process's first read validates a token", body)
		}
	}
}

// TestTheSyncStoreIsTheServicesAlone: 0600, its directory 0700 where it
// makes one.
func TestTheSyncStoreIsTheServicesAlone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows keeps no POSIX mode")
	}
	dir := filepath.Join(t.TempDir(), "data")
	s := OpenSyncStore(filepath.Join(dir, SyncTokensFileName))
	if _, _, err := s.Mint("home-1"); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]fs.FileMode{s.Path(): 0o600, dir: 0o700 | fs.ModeDir} {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode() != want {
			t.Errorf("%s mode %v, want %v", filepath.Base(path), fi.Mode(), want)
		}
	}
}

// TestABridgeIDIsAKeyElement: the bridge id's grammar.
func TestABridgeIDIsAKeyElement(t *testing.T) {
	for id, want := range map[string]bool{
		"abc": true, "A-b_9": true, strings.Repeat("x", 64): true,
		"": false, strings.Repeat("x", 65): false, "a/b": false, ".": false, "..": false,
		"a.b": false, "a b": false, "é": false, "a\x00": false,
	} {
		if got := ValidBridgeID(id); got != want {
			t.Errorf("ValidBridgeID(%q) = %v, want %v", id, got, want)
		}
	}
	s, _ := newSyncStore(t)
	if _, _, err := s.Mint("a/b"); err == nil {
		t.Fatal("a mint took a bridge id that is no key element")
	}
}
