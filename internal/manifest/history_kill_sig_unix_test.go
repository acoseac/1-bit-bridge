//go:build unix

package manifest

import (
	"errors"
	"fmt"
	"os/exec"
	"syscall"
	"testing"
)

func requireSIGKILLSupport(t *testing.T) {
	t.Helper()
}

func killChildSIGKILL(t *testing.T, cmd *exec.Cmd) string {
	t.Helper()
	pid := cmd.Process.Pid
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatalf("SIGKILL pid %d: %v", pid, err)
	}
	err := cmd.Wait()
	if err == nil {
		t.Fatalf("child pid %d exited 0 after SIGKILL (inconclusive)", pid)
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("child pid %d wait error = %v, want *exec.ExitError (inconclusive)", pid, err)
	}
	ws, ok := exitErr.Sys().(syscall.WaitStatus)
	if !ok || !ws.Signaled() || ws.Signal() != syscall.SIGKILL {
		t.Fatalf("child pid %d wait status = %v (signaled=%v sig=%v), want SIGKILL (inconclusive)",
			pid, exitErr.ProcessState, ws.Signaled(), ws.Signal())
	}
	return fmt.Sprintf("pid=%d signaled=%v signal=%s", pid, ws.Signaled(), ws.Signal())
}
