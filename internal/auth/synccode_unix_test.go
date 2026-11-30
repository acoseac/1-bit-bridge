//go:build unix

package auth

import (
	"errors"
	"io/fs"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestANamedPipeAtACodesNameIsNoCodeAndHoldsNothingUp: an entry at a code's
// name that is no regular file (a named pipe) is refused at once as no code,
// removed, and holds no redemption after it up.
func TestANamedPipeAtACodesNameIsNoCodeAndHoldsNothingUp(t *testing.T) {
	_, c, _, code := issueCode(t)
	other := strings.Repeat("A", 43)
	path := c.pathOf(other)
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	// A reader the code under test left in its open of the pipe is let go.
	t.Cleanup(func() {
		if f, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = f.Close()
		}
	})
	done := make(chan error, 1)
	go func() {
		_, err := c.Take(other)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrSyncCodeInvalid) {
			t.Fatalf("a named pipe at a code's name: %v, want ErrSyncCodeInvalid", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the redemption is held in the open of a named pipe")
	}
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the pipe is still there: %v", err)
	}
	if _, err := c.Take(code); err != nil {
		t.Fatalf("a code after the pipe: %v", err)
	}
}

// TestAStoreThatCannotBeReadIsJudgedByTheTokensLastRead: a read that fails
// (a permission refused for a moment) keeps the tokens last read, where a
// store that reads damaged validates none.
func TestAStoreThatCannotBeReadIsJudgedByTheTokensLastRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file its mode refuses")
	}
	s, _ := newSyncStore(t)
	_, tok, _ := s.Mint("home-1")
	fresh, _, err := s.Redeem(tok.ID, tok.Hash)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Validate(fresh); !ok {
		t.Fatal("the redeemed token does not validate")
	}
	if err := os.Chmod(s.Path(), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(s.Path(), 0o600) })
	s.mu.Lock()
	s.stamp = nil
	s.mu.Unlock()
	if _, ok := s.Validate(fresh); !ok {
		t.Fatal("a store this process cannot read for a moment validates nothing")
	}
}
