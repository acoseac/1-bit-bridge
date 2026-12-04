//go:build !windows

package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/version"
)

// TestBridgeRestoreStoppedInItsDatabasesStageSaysWhatItLeaves runs bridge
// restore as a process, its database's stage parked once it has written its
// bytes, and stops it with SIGINT: it gives the stage up and exits 1 in the
// give-up's words, naming the staging file, and its data dir holds what it
// held but for that file (backlog B927).
func TestBridgeRestoreStoppedInItsDatabasesStageSaysWhatItLeaves(t *testing.T) {
	cfgPath, dataDir, snap := seedRestorableInstall(t, closedAdminAddr(t))
	before := unlocked(treeOf(t, dataDir))
	ready := filepath.Join(t.TempDir(), "staged")
	t.Setenv(runAsBridgeRestoreStallEnv, ready)
	cmd := exec.Command(installBridgeCopy(t, filepath.Join(t.TempDir(), "bridge"), version.ServerVersion),
		"restore", "--config", cfgPath, "--yes", snap)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill() }()
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	eventually(t, func() bool { _, err := os.Stat(ready); return err == nil }, "bridge restore's stage to park")
	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	var err error
	select {
	case err = <-exited:
	case <-time.After(30 * time.Second):
		t.Fatal("bridge restore did not end within 30 s of its stop")
	}
	var exit *exec.ExitError
	msg, after := stderr.String(), unlocked(treeOf(t, dataDir))
	added := slices.DeleteFunc(slices.Clone(after), func(e string) bool { return slices.Contains(before, e) })
	gone := slices.DeleteFunc(slices.Clone(before), func(e string) bool { return slices.Contains(after, e) })
	name, _, _ := strings.Cut(strings.Join(added, ""), " ")
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || len(gone) != 0 || len(added) != 1 ||
		!strings.HasPrefix(name, ".bridge-bak-") || !strings.Contains(msg, filepath.Join(dataDir, name)) ||
		!strings.Contains(msg, "context canceled") || !strings.Contains(msg, "nothing was restored") {
		t.Errorf("bridge restore stopped in its stage ended %v, beside %d entries took %d and added %d (%.80q), and said:\n%s",
			err, len(before), len(gone), len(added), added, msg)
	}
}

// unlocked is treeOf's entries but the files the restore's locks make.
func unlocked(entries []string) []string {
	return slices.DeleteFunc(entries, func(e string) bool { p, _, _ := strings.Cut(e, " "); return strings.HasSuffix(p, ".lock") })
}
