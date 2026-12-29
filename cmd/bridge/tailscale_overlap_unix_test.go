//go:build unix

package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"golang.org/x/sys/unix"

	servertailscale "github.com/acoseac/1-bit-bridge/internal/tailscale"
	servertls "github.com/acoseac/1-bit-bridge/internal/tls"
)

// TestAMissBesideACompleteAnswerLeavesTheName holds a scheduled check between
// its complete answer and the end of its pass, while it reads the pair from
// disk: the certificate's file is a named pipe, which gives nothing until the
// test writes to it. A click misses in between and takes the name away. The
// held check is the last to keep its answer, so the next one is a day away,
// and the name has to be there for that day.
func TestAMissBesideACompleteAnswerLeavesTheName(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	freshPairOnDisk(t, dataDir)
	certPath, _ := servertailscale.LECertPaths(dataDir)
	cert, err := os.ReadFile(certPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(certPath); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(certPath, 0o600); err != nil {
		t.Fatal(err)
	}

	own := loadTestCert(t, dir, "self", "localhost")
	var asked atomic.Int32
	a := newTailscaleAutoPilot(dataDir, "127.0.0.1:7788", servertls.NewManager(own), scriptedCLI{
		detect: func(ctx context.Context) (servertailscale.NodeInfo, error) {
			return nth([]tailscaleAnswer{tailscaleUp, tailscaleDown}, int(asked.Add(1)))(ctx)
		},
		mint: func(context.Context, string, string) error { return errors.New("the pair on disk is fresh") },
	}, io.Discard, io.Discard)
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	a.Start(ctx, &wg)
	ended := make(chan struct{})
	go func() {
		wg.Wait()
		close(ended)
	}()
	drainLoopOnCleanup(t, cancel, ended, "the Tailscale auto-pilot")

	// This open succeeds only once the check has the pipe open for reading.
	var pipe *os.File
	eventually(t, func() bool {
		pipe, err = os.OpenFile(certPath, os.O_WRONLY|unix.O_NONBLOCK, 0)
		return err == nil
	}, "the check to read the pair on disk")
	t.Cleanup(func() { _ = pipe.Close() }) // lets the check go before the join above
	a.RefreshNow(t.Context())
	if _, err := pipe.Write(cert); err != nil {
		t.Fatal(err)
	}
	if err := pipe.Close(); err != nil {
		t.Fatal(err)
	}

	eventually(t, func() bool { return a.Snapshot().CertPresent }, "the held check to end")
	if servedFor(t, a, "bridge.example.ts.net") == own {
		t.Error("a handshake for the Tailscale name gets the bridge's own certificate, and the next check is a day away")
	}
}
