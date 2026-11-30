package auth

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// The sync codes (backlog B1): one file a code, the console login ticket's
// layout (internal/adminauth's ticket.go).

func issueCode(t *testing.T) (*SyncStore, *SyncCodes, SyncToken, string) {
	t.Helper()
	s, dir := newSyncStore(t)
	_, tok, err := s.Mint("home-1")
	if err != nil {
		t.Fatal(err)
	}
	c := NewSyncCodes(dir)
	code, _, err := c.Issue(tok)
	if err != nil {
		t.Fatal(err)
	}
	return s, c, tok, code
}

// TestASyncCodeIsAFileNamedByItsDigest: the file is named by the code's
// SHA-256, 0600, and holds the token's id, its hash at issue, the scope,
// the bridge and the expiry, never the code.
func TestASyncCodeIsAFileNamedByItsDigest(t *testing.T) {
	_, c, tok, code := issueCode(t)
	sum := sha256.Sum256([]byte(code))
	path := filepath.Join(c.dir, "synccode-"+hex.EncodeToString(sum[:])+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the code's file: %v", err)
	}
	for _, want := range []string{`"schema":1`, `"scope":"sync"`, `"tokenId":"` + tok.ID + `"`, `"tokenHash":"` + tok.Hash + `"`, `"bridgeId":"home-1"`, `"expiresAt":`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("the file holds no %s: %s", want, raw)
		}
	}
	if strings.Contains(string(raw), code) {
		t.Fatal("the file holds the code")
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(path); fi.Mode() != 0o600 {
			t.Errorf("mode %v, want 0600", fi.Mode())
		}
	}
	if !ValidSyncCodeShape(code) {
		t.Fatalf("the code %q is not its own shape", code)
	}
}

// TestASyncCodeIsSpentWhetherOrNotItRedeems: once, then never; an expired
// code is spent by its presentation and redeems nothing; a damaged file is
// removed; a malformed code asks for no file.
func TestASyncCodeIsSpentWhetherOrNotItRedeems(t *testing.T) {
	_, c, tok, code := issueCode(t)
	got, err := c.Take(code)
	if err != nil || got.TokenID != tok.ID || got.TokenHash != tok.Hash || got.BridgeID != "home-1" {
		t.Fatalf("take: %+v, %v", got, err)
	}
	if _, err := c.Take(code); !errors.Is(err, ErrSyncCodeInvalid) {
		t.Fatalf("a second take: %v, want ErrSyncCodeInvalid", err)
	}
	now := time.Now()
	c.now = func() time.Time { return now }
	late, _, err := c.Issue(tok)
	if err != nil {
		t.Fatal(err)
	}
	c.now = func() time.Time { return now.Add(SyncCodeTTL) }
	if _, err := c.Take(late); !errors.Is(err, ErrSyncCodeInvalid) {
		t.Fatalf("an expired code: %v, want ErrSyncCodeInvalid", err)
	}
	c.now = nil
	if _, err := c.Take(late); !errors.Is(err, ErrSyncCodeInvalid) {
		t.Fatalf("the expired code again once the clock is back: %v, want it spent", err)
	}
	damaged, _, _ := c.Issue(tok)
	if err := os.WriteFile(c.pathOf(damaged), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Take(damaged); !errors.Is(err, ErrSyncCodeInvalid) {
		t.Fatalf("a damaged code: %v", err)
	}
	if _, err := os.Stat(c.pathOf(damaged)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the damaged file is still there: %v", err)
	}
	if _, err := c.Take("short"); !errors.Is(err, ErrSyncCodeInvalid) {
		t.Fatalf("a malformed code: %v", err)
	}
}

// TestTwoRedemptionsOfOneCodeOneWins: many takes of one code at once, one
// wins, every other is ErrSyncCodeInvalid.
func TestTwoRedemptionsOfOneCodeOneWins(t *testing.T) {
	_, c, _, code := issueCode(t)
	other := NewSyncCodes(c.dir)
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			cc := c
			if i%2 == 1 {
				cc = other
			}
			if _, err := cc.Take(code); err == nil {
				mu.Lock()
				wins++
				mu.Unlock()
			} else if !errors.Is(err, ErrSyncCodeInvalid) {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("%d take(s) won, want 1", wins)
	}
}

// TestATakeRacedBetweenItsReadAndItsRemovalRedeemsNothing: a removal that
// finds the file gone (another redemption won after this one read it).
func TestATakeRacedBetweenItsReadAndItsRemovalRedeemsNothing(t *testing.T) {
	_, c, _, code := issueCode(t)
	beforeSyncCodeSpendHook = func() { _ = os.Remove(c.pathOf(code)) }
	t.Cleanup(func() { beforeSyncCodeSpendHook = nil })
	if _, err := c.Take(code); !errors.Is(err, ErrSyncCodeInvalid) {
		t.Fatalf("take: %v, want ErrSyncCodeInvalid", err)
	}
}

// TestAnIssuePrunesWhatCanNeverRedeemAndIsBounded: expired and damaged
// files go at the next issue; past maxLiveSyncCodes live ones an issue is
// refused; a directory named like a code is no code.
func TestAnIssuePrunesWhatCanNeverRedeemAndIsBounded(t *testing.T) {
	s, dir := newSyncStore(t)
	_, tok, _ := s.Mint("home-1")
	c := NewSyncCodes(dir)
	now := time.Now()
	c.now = func() time.Time { return now }
	stale, _, _ := c.Issue(tok)
	c.now = func() time.Time { return now.Add(SyncCodeTTL + time.Second) }
	if err := os.Mkdir(filepath.Join(dir, "synccode-"+strings.Repeat("a", 64)+".json"), 0o700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < maxLiveSyncCodes; i++ {
		if _, _, err := c.Issue(tok); err != nil {
			t.Fatalf("issue %d: %v", i, err)
		}
	}
	if _, err := os.Stat(c.pathOf(stale)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("the expired code's file was not pruned")
	}
	if _, _, err := c.Issue(tok); err == nil {
		t.Fatal("an issue past the bound was taken")
	}
}

// TestAbsentReadsWindowsPendingDeletes: on Windows a permission error is a
// file whose delete is pending; elsewhere it is a fault.
func TestAbsentReadsWindowsPendingDeletes(t *testing.T) {
	for _, c := range []struct {
		err  error
		goos string
		want bool
	}{
		{fs.ErrNotExist, "linux", true},
		{fs.ErrPermission, "linux", false},
		{fs.ErrPermission, "windows", true},
		{errors.New("io"), "windows", false},
	} {
		if got := absent(c.err, c.goos); got != c.want {
			t.Errorf("absent(%v, %s) = %v, want %v", c.err, c.goos, got, c.want)
		}
	}
}
