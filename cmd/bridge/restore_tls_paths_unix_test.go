//go:build unix

package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestBridgeRestoreEndsBesideANamedPipeWhereItsSettingsLook (backlog B1812): a
// named pipe at a path the restored settings name has no writer, and a plain
// open of it waits for one with the data directory's lock held. The restore
// ends, says that file could not be read, and gives no forecast of a start.
func TestBridgeRestoreEndsBesideANamedPipeWhereItsSettingsLook(t *testing.T) {
	for _, c := range []struct {
		name, cert, key string
	}{
		{"at the certificate's path", saidUnread, saidNone},
		{"at the key's path", saidNone, saidUnread},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newTLSRestore(t, tlsOld, tlsPlace{}, true)
			r.leave(t, tlsOld, saidNone, saidNone)
			cert, pipe := r.at(tlsOld)
			if c.cert == saidUnread {
				pipe = cert
			}
			ddMkdir(t, filepath.Dir(pipe))
			if err := syscall.Mkfifo(pipe, 0o600); err != nil {
				t.Fatal(err)
			}
			var (
				code        int
				out, errOut string
			)
			done := make(chan struct{})
			go func() {
				defer close(done)
				code, out, errOut = runRestoreYes(t, r.cfg, r.snap)
			}()
			// A write end that does not wait opens only where a reader has the
			// pipe open, and lets it go.
			drainLoopOnCleanup(t, func() {
				if w, err := os.OpenFile(pipe, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
					_ = w.Close()
				}
			}, done, "the restore beside a named pipe")
			select {
			case <-done:
			case <-time.After(time.Minute):
				t.Fatal("bridge restore did not end within a minute beside a named pipe where its settings look for the pair")
			}
			if want := r.notice(tlsOld, tlsPlace{}, c.cert, c.key, ""); code != 0 || out != want || errOut != "" {
				t.Errorf("bridge restore = %d, want 0\nstdout:\n%s\nwant:\n%s\nstderr:\n%s", code, out, want, errOut)
			}
			r.requireRestored(t, tlsPlace{})
		})
	}
}
