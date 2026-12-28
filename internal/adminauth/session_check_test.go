package adminauth

import (
	"crypto/sha256"
	"errors"
	"os"
	"testing"
	"time"
)

// sessionChecks are the store's ways to ask whether a session stands.
var sessionChecks = []struct {
	name string
	ask  func(s *Store, raw string) error
}{
	{"ValidateSession", func(s *Store, raw string) error {
		_, err := s.ValidateSession(raw)
		return err
	}},
	{"CheckSession", (*Store).CheckSession},
}

// TestASessionCheckReadsItsClockAfterTheFile: a check judges a session's
// limits by the time it is once the file has been read, which is when it
// decides. The session here is at its idle limit as the check begins, where
// it still stands, and past it by the end of the read.
func TestASessionCheckReadsItsClockAfterTheFile(t *testing.T) {
	for _, c := range sessionChecks {
		t.Run(c.name, func(t *testing.T) {
			a, path, session, clock := runningBridge(t)
			clock.t = clock.t.Add(SessionIdleTimeout)
			// The same contents at another size: a file the check reads, with
			// nothing in it to take.
			saved, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, append(saved, '\n'), 0o600); err != nil {
				t.Fatal(err)
			}
			read := false
			readStoreHook = func() { read, clock.t = true, clock.t.Add(1) }
			t.Cleanup(func() { readStoreHook = nil })

			if err := c.ask(a, session); !errors.Is(err, ErrSessionExpired) {
				t.Errorf("a session past its idle limit once the file was read = %v, want ErrSessionExpired", err)
			}
			if !read {
				t.Error("the check did not read the changed file, so the clock never moved under it")
			}
		})
	}
}

// TestBothSessionChecksAnswerAlike holds CheckSession to ValidateSession's
// answers. At each limit the session stands; past it the session has expired
// and is gone from the store, with its end left for the next write. One that
// another process signed out is not found, as one that never was. One that
// cannot be judged, since the file does not read, is refused and kept.
func TestBothSessionChecksAnswerAlike(t *testing.T) {
	type bridge struct {
		store   *Store
		path    string
		session string
		clock   *testClock
	}
	// at asks at past from the sign-in about a session last used at used.
	at := func(past, used time.Duration) func(*testing.T, bridge) string {
		return func(_ *testing.T, b bridge) string {
			sess := b.store.sessions[sha256.Sum256([]byte(b.session))]
			sess.LastUsedAt = sess.IssuedAt.Add(used)
			b.clock.t = sess.IssuedAt.Add(past)
			return b.session
		}
	}
	for _, c := range []struct {
		name string
		// arrange returns the token to ask about.
		arrange func(*testing.T, bridge) string
		want    error
		held    bool // whether the store holds the session after the check
	}{
		{"no token", func(*testing.T, bridge) string { return "" }, ErrSessionNotFound, true},
		{"a token of no session", func(*testing.T, bridge) string { return "no session's" }, ErrSessionNotFound, true},
		{"at the idle limit", at(SessionIdleTimeout, 0), nil, true},
		{"past the idle limit", at(SessionIdleTimeout+1, 0), ErrSessionExpired, false},
		{"in use, at the seven-day limit", at(SessionHardCap, SessionHardCap), nil, true},
		{"in use, past the seven-day limit", at(SessionHardCap+1, SessionHardCap), ErrSessionExpired, false},
		{"signed out by another process", func(t *testing.T, b bridge) string {
			signOutElsewhere(t, b.path)
			return b.session
		}, ErrSessionNotFound, false},
		{"a file that does not read", func(t *testing.T, b bridge) string {
			damage(t, b.path)
			return b.session
		}, ErrStoreUnreadable, true},
	} {
		for _, check := range sessionChecks {
			t.Run(c.name+"/"+check.name, func(t *testing.T) {
				a, path, session, clock := runningBridge(t)
				raw := c.arrange(t, bridge{a, path, session, clock})
				if err := check.ask(a, raw); !errors.Is(err, c.want) {
					t.Errorf("the check answers %v, want %v", err, c.want)
				}
				if _, held := a.sessions[sha256.Sum256([]byte(session))]; held != c.held {
					t.Errorf("the store holds the session after the check: %t, want %t", held, c.held)
				}
				if c.want == ErrSessionExpired && !a.sessionsDirty {
					t.Error("the expired session's end does not wait for the next write")
				}
			})
		}
	}
}

// TestACheckThatIsNoActivityLeavesTheStoreAsItWas: a session that passes
// CheckSession leaves the store and its file as they were, past the window
// after which a request of the session's own would be written at once. Where
// nothing waits to be written, nothing starts to; and a date already waiting
// goes on waiting, and is the one the next flush writes.
func TestACheckThatIsNoActivityLeavesTheStoreAsItWas(t *testing.T) {
	a, path, session, clock := runningBridge(t)
	digest := sha256.Sum256([]byte(session))
	type state struct {
		waiting       bool
		flushed, used time.Time
		file          string
	}
	look := func() state {
		t.Helper()
		file, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return state{a.sessionsDirty, a.lastSessionFlush, a.sessions[digest].LastUsedAt, string(file)}
	}
	requireLeft := func(waiting bool) {
		t.Helper()
		clock.t = clock.t.Add(2 * sessionFlushInterval)
		before := look()
		if before.waiting != waiting {
			t.Fatalf("before the check a change waits to be written: %t, want %t", before.waiting, waiting)
		}
		if err := a.CheckSession(session); err != nil {
			t.Fatal(err)
		}
		if after := look(); after != before {
			t.Errorf("the check left %+v, want %+v", after, before)
		}
	}

	requireLeft(false)

	// The first of two requests is written at once, its window being past,
	// and the second waits inside the window that write began.
	for range 2 {
		clock.t = clock.t.Add(time.Second)
		if _, err := a.ValidateSession(session); err != nil {
			t.Fatal(err)
		}
	}
	used := clock.t
	requireLeft(true)
	if err := a.FlushSessions(); err != nil {
		t.Fatal(err)
	}
	if saved := reopen(t, path).sessions[digest]; saved == nil || !saved.LastUsedAt.Equal(used) {
		t.Errorf("the next flush wrote %+v, want the session last used at %v", saved, used)
	}
}
