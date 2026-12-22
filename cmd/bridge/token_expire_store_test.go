package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/auth"
)

// TestTokenExpireExtendsClearsAndRefusesThroughTheRealStore drives `bridge
// token expire` through run(), as an operator runs it, against a config and
// the token store in its data dir: an extension of an existing expiry, a
// clear, and an ID the store does not hold, the flags before the ID. The
// store is opened again after each run, so what is pinned is what the
// command persisted; the exits and the words are pinned whole, as B1041 PR 1
// keeps them.
func TestTokenExpireExtendsClearsAndRefusesThroughTheRealStore(t *testing.T) {
	cfgPath := writeValidConfig(t)
	tokensPath := filepath.Join(filepath.Dir(cfgPath), "data", tokensFileName)
	if err := os.MkdirAll(filepath.Dir(tokensPath), 0o755); err != nil {
		t.Fatal(err)
	}
	store, err := auth.OpenStore(tokensPath)
	if err != nil {
		t.Fatal(err)
	}
	_, tok, err := store.Mint("Kitchen iPad")
	if err != nil {
		t.Fatal(err)
	}
	existing := time.Now().Add(time.Hour).UTC()
	if _, err := store.SetExpiry(tok.ID, &existing); err != nil {
		t.Fatal(err)
	}
	reopened := func() auth.Token {
		t.Helper()
		s, err := auth.OpenStore(tokensPath)
		if err != nil {
			t.Fatalf("reopen the token store: %v", err)
		}
		if n := len(s.List()); n != 1 {
			t.Fatalf("the token store holds %d tokens, want 1", n)
		}
		got, err := s.Get(tok.ID)
		if err != nil {
			t.Fatalf("reopened store lost the token: %v", err)
		}
		return got
	}

	// An extension of the expiry the token has.
	start := time.Now()
	stdout, stderr, code := runCapture(t, "token", "expire", "--config", cfgPath, "--in", "48h", tok.ID)
	end := time.Now()
	got := reopened()
	if code != 0 || stderr != "" {
		t.Fatalf("extend: exit %d, stderr %q; want 0 and nothing", code, stderr)
	}
	if got.ExpiresAt == nil {
		t.Fatal("extend: the persisted token has no expiry")
	}
	if !got.ExpiresAt.After(existing) ||
		got.ExpiresAt.Before(start.Add(48*time.Hour).Add(-time.Second)) ||
		got.ExpiresAt.After(end.Add(48*time.Hour).Add(time.Second)) {
		t.Errorf("extend: persisted expiry %v, want 48h from the run, past %v", got.ExpiresAt, existing)
	}
	if want := fmt.Sprintf("Token %s (Kitchen iPad) will expire at %s (UTC).\n", tok.ID,
		got.ExpiresAt.UTC().Format(time.RFC3339)); stdout != want {
		t.Errorf("extend: stdout %q, want %q", stdout, want)
	}

	// A clear of it.
	stdout, stderr, code = runCapture(t, "token", "expire", "--config", cfgPath, "--clear", tok.ID)
	got = reopened()
	if code != 0 || stderr != "" {
		t.Fatalf("clear: exit %d, stderr %q; want 0 and nothing", code, stderr)
	}
	if got.ExpiresAt != nil {
		t.Errorf("clear: the persisted token still expires at %v", got.ExpiresAt)
	}
	if want := fmt.Sprintf("Cleared expiry on token %s (Kitchen iPad).\n", tok.ID); stdout != want {
		t.Errorf("clear: stdout %q, want %q", stdout, want)
	}

	// An ID the store does not hold.
	before, err := os.ReadFile(tokensPath)
	if err != nil {
		t.Fatal(err)
	}
	stdout, stderr, code = runCapture(t, "token", "expire", "--config", cfgPath, "--in", "1h", "no-such-token")
	if code != 1 || stdout != "" || stderr != "expire: token not found\n" {
		t.Errorf("unknown: exit %d, stdout %q, stderr %q; want 1, nothing, %q", code, stdout, stderr, "expire: token not found\n")
	}
	after, err := os.ReadFile(tokensPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Errorf("unknown: the token store changed:\nbefore %s\nafter  %s", before, after)
	}
	if got := reopened(); got.ExpiresAt != nil {
		t.Errorf("unknown: the token's expiry became %v", got.ExpiresAt)
	}
}
