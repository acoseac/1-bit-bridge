//go:build !unix

package manifest

import (
	"os/exec"
	"testing"
)

func requireSIGKILLSupport(t *testing.T) {
	t.Helper()
	t.Skip("SIGKILL boundary tests require Unix signals")
}

func killChildSIGKILL(t *testing.T, cmd *exec.Cmd) string {
	t.Helper()
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	t.Skip("SIGKILL boundary tests require Unix signals")
	return ""
}
