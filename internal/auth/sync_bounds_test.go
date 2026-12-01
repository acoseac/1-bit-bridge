package auth

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// The sync token store's and the sync codes' bounds: an unredeemed token, a
// store another version or a damage wrote, a store rewritten within its
// timestamp's granularity, a store at its reader's bound, and issuers in
// processes of their own.

// TestAnUnredeemedSyncTokenAuthenticatesNothing: a token pair minted and no
// code redeemed authenticates nothing, so a link is active only once its
// code is redeemed; the redeemed one does.
func TestAnUnredeemedSyncTokenAuthenticatesNothing(t *testing.T) {
	s, _ := newSyncStore(t)
	minted, tok, err := s.Mint("home-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Validate(minted); ok {
		t.Fatal("a sync token no code has redeemed validates")
	}
	fresh, _, err := s.Redeem(tok.ID, tok.Hash)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Validate(fresh); !ok {
		t.Fatal("the redeemed sync token does not validate")
	}
}

// TestASyncStoreThatDoesNotReadValidatesNothing: a store replaced by one of
// another schema, a later binary's, or by a damaged one validates no token
// the store read before held.
func TestASyncStoreThatDoesNotReadValidatesNothing(t *testing.T) {
	s, _ := newSyncStore(t)
	_, tok, err := s.Mint("home-1")
	if err != nil {
		t.Fatal(err)
	}
	fresh, _, err := s.Redeem(tok.ID, tok.Hash)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Validate(fresh); !ok {
		t.Fatal("the redeemed sync token does not validate")
	}
	for _, body := range []string{`{"schema":2,"tokens":[]}`, `{"schema":1,"tokens":[`} {
		if err := writeFileBeside(s.Path(), []byte(body)); err != nil {
			t.Fatal(err)
		}
		if _, ok := s.Validate(fresh); ok {
			t.Fatalf("over a store that reads %q the token still validates", body)
		}
	}
}

// TestASyncStoreRewrittenWithinItsTimestampIsReadAgain: a store rewritten in
// place, to the same size, with the modification time it had (two writes in
// one tick of a coarse clock, or a file index reused) is read again while
// its time is that recent, so the revoked token is refused.
func TestASyncStoreRewrittenWithinItsTimestampIsReadAgain(t *testing.T) {
	s, _ := newSyncStore(t)
	_, tok, err := s.Mint("home-1")
	if err != nil {
		t.Fatal(err)
	}
	fresh, redeemed, err := s.Redeem(tok.ID, tok.Hash)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := os.Chtimes(s.Path(), now, now); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Validate(fresh); !ok {
		t.Fatal("the redeemed sync token does not validate")
	}
	raw, err := os.ReadFile(s.Path())
	if err != nil {
		t.Fatal(err)
	}
	other := strings.Repeat("0", len(redeemed.Hash))
	if err := os.WriteFile(s.Path(), []byte(strings.Replace(string(raw), redeemed.Hash, other, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(s.Path(), now, now); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Validate(fresh); ok {
		t.Fatal("a store rewritten within its timestamp is not read again")
	}
}

// TestASyncStoreNeverGrowsPastItsReadersBound: a write that would take the
// file past what its reader takes is refused, so the store stays readable
// and a revocation still works. The store is filled with records of one
// length to less than one of them below the bound, and the mint's record is
// longer than such a record, so its write always crosses the bound.
func TestASyncStoreNeverGrowsPastItsReadersBound(t *testing.T) {
	s, _ := newSyncStore(t)
	var b strings.Builder
	b.WriteString(`{"schema":1,"tokens":[`)
	hash := strings.Repeat("ab", 32)
	for i := 0; ; i++ {
		rec := fmt.Sprintf(`{"id":"%012d","bridgeId":"b-%08d","hash":"%s","createdAt":"2026-11-30T00:00:00Z","rotatedAt":"2026-11-30T00:00:00Z","generation":1}`, i, i, hash)
		if b.Len()+len(rec)+4 > maxSyncStoreBytes {
			break
		}
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(rec)
	}
	b.WriteString("]}")
	if err := os.WriteFile(s.Path(), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Mint(strings.Repeat("x", 64)); !errors.Is(err, ErrSyncStoreFull) {
		t.Errorf("a mint past the bound: %v, want ErrSyncStoreFull", err)
	}
	if fi, err := os.Stat(s.Path()); err != nil || fi.Size() > maxSyncStoreBytes {
		t.Fatalf("the store is %d bytes (%v), past its reader's %d", fi.Size(), err, maxSyncStoreBytes)
	}
	if n, err := s.RevokeBridge("b-00000000"); err != nil || n != 1 {
		t.Fatalf("a revocation beside a store at its bound: %d, %v", n, err)
	}
}

// TestIssuersOfTheirOwnNeverHoldMoreThanTheCapBetweenThem: issuers that share
// no mutex, as two `bridge pair --scope sync` processes do, leave at most
// maxLiveSyncCodes live codes between them.
func TestIssuersOfTheirOwnNeverHoldMoreThanTheCapBetweenThem(t *testing.T) {
	s, dir := newSyncStore(t)
	_, tok, err := s.Mint("home-1")
	if err != nil {
		t.Fatal(err)
	}
	seed := NewSyncCodes(dir)
	for i := 0; i < maxLiveSyncCodes-1; i++ {
		if _, _, err := seed.Issue(tok); err != nil {
			t.Fatal(err)
		}
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := NewSyncCodes(dir)
			<-start
			_, _, _ = c.Issue(tok)
		}()
	}
	close(start)
	wg.Wait()
	codes, err := filepath.Glob(filepath.Join(dir, "synccode-*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(codes) > maxLiveSyncCodes {
		t.Fatalf("%d live codes, past the cap of %d", len(codes), maxLiveSyncCodes)
	}
}

// TestTheFullStoreHoldsATokenListedTwiceWhileAnEntryIsLive: Holds answers
// true where any entry of the hash is live, whatever entries follow it.
func TestTheFullStoreHoldsATokenListedTwiceWhileAnEntryIsLive(t *testing.T) {
	raw, hash := newRawToken()
	path := filepath.Join(t.TempDir(), "tokens.json")
	doc := fmt.Sprintf(`[{"id":"aaaaaaaaaaaa","name":"a","hash":%q,"createdAt":"2026-11-01T10:00:00Z"},`+
		`{"id":"bbbbbbbbbbbb","name":"b","hash":%q,"createdAt":"2026-11-01T10:00:00Z","expiresAt":"2026-11-02T10:00:00Z"}]`, hash, hash)
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	full, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if !full.Holds(raw) {
		t.Fatal("a token whose first entry is live is not held")
	}
}
