//go:build !windows

package main

import (
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The bridge's questions and the two signals that end a command (backlog
// B1867). main registers SIGINT and SIGTERM for every command, and the reads
// of the launcher menu and of bridge init know nothing of the context it
// makes of them, so at a question Ctrl-C did nothing, and a plain kill
// neither. These tests run this tree's bridge as a process of its own and
// send it the signal once its question is on the screen. Not on Windows,
// whose processes take no SIGINT from another.

// askingBridge is this tree's bridge as a process, at a question: its
// standard input stays open with nothing on it, as a terminal nobody types
// at, and its output is kept as it comes, since a question ends without a
// newline.
type askingBridge struct {
	cmd            *exec.Cmd
	stdin          io.Writer
	stdout, stderr *safeBuffer
	exited         chan struct{}
}

// startAskingBridge runs the bridge with args. Its home, its working folder
// and its whole environment are the test's own, so that no setting of the
// host reaches it; env adds to them. The test's end kills it.
func startAskingBridge(t *testing.T, env []string, args ...string) *askingBridge {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	b := &askingBridge{cmd: exec.Command(exe, args...), stdout: &safeBuffer{}, stderr: &safeBuffer{},
		exited: make(chan struct{})}
	b.cmd.Dir = home
	b.cmd.Env = append([]string{"HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, "xdg"),
		"TMPDIR=" + home, runAsBridgeEnv + "=1"}, env...)
	b.cmd.Stdout, b.cmd.Stderr = b.stdout, b.stderr
	if b.stdin, err = b.cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	if err := b.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		_ = b.cmd.Wait()
		close(b.exited)
	}()
	t.Cleanup(func() {
		_ = b.cmd.Process.Kill()
		<-b.exited
	})
	return b
}

// printed is what the bridge has printed so far, for a failure.
func (b *askingBridge) printed() string {
	return fmt.Sprintf("stdout:\n%s\nstderr:\n%s", b.stdout.String(), b.stderr.String())
}

// waitFor waits for done to hold, failing where the bridge ends first or the
// test's own bound passes; what names the wait.
func (b *askingBridge) waitFor(t *testing.T, done func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(withinTheTest)
	for !done() {
		select {
		case <-b.exited:
			t.Fatalf("the bridge ended (%v) before %s\n%s", b.cmd.ProcessState, what, b.printed())
		case <-time.After(5 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatalf("not within %s: %s\n%s", withinTheTest, what, b.printed())
		}
	}
}

// waitForText waits for text on the bridge's stdout.
func (b *askingBridge) waitForText(t *testing.T, text string) {
	t.Helper()
	b.waitFor(t, func() bool { return strings.Contains(b.stdout.String(), text) }, fmt.Sprintf("it printed %q", text))
}

// send sends the bridge sig, as a terminal's Ctrl-C and `kill` do.
func (b *askingBridge) send(t *testing.T, sig syscall.Signal) {
	t.Helper()
	if err := b.cmd.Process.Signal(sig); err != nil {
		t.Fatalf("sending %v: %v\n%s", sig, err, b.printed())
	}
}

// requireEndedBy sends sig to the bridge, which waits at a question, and
// requires it to exit by itself with code. One that goes on past the test's
// bound is killed, and the case fails.
func (b *askingBridge) requireEndedBy(t *testing.T, sig syscall.Signal, code int) {
	t.Helper()
	b.send(t, sig)
	select {
	case <-b.exited:
	case <-time.After(withinTheTest):
		_ = b.cmd.Process.Kill()
		<-b.exited
		t.Fatalf("%v at a question did not end the bridge within %s\n%s", sig, withinTheTest, b.printed())
	}
	if got := b.cmd.ProcessState.ExitCode(); got != code {
		t.Fatalf("%v at a question ended the bridge with %v, want exit status %d\n%s", sig, b.cmd.ProcessState, code, b.printed())
	}
}

// TestASignalEndsInitAtItsQuestions: Ctrl-C at a question of bridge init ends
// it with 130 and a plain kill with 143, as a shell reports a command the two
// ended, and init has written no config. It went on waiting before, and the
// Enter pressed next to get out took the question's default.
func TestASignalEndsInitAtItsQuestions(t *testing.T) {
	for _, c := range []struct {
		name     string
		library  bool // named on the command line, so that init asks for the name
		question string
		sig      syscall.Signal
		code     int
	}{
		{"SIGINT at the library folder", false, "Library folder to expose (absolute path): ", syscall.SIGINT, 130},
		{"SIGTERM at the library folder", false, "Library folder to expose (absolute path): ", syscall.SIGTERM, 143},
		{"SIGINT at the library's name", true, "Library display name [", syscall.SIGINT, 130},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfgDir := filepath.Join(t.TempDir(), "config")
			args := []string{"init", "--dir", cfgDir, "--no-service", "--skip-doctor"}
			if c.library {
				args = append(args, "--library", t.TempDir())
			}
			b := startAskingBridge(t, nil, args...)
			b.waitForText(t, c.question)
			b.requireEndedBy(t, c.sig, c.code)
			if _, err := os.Lstat(filepath.Join(cfgDir, "bridge.yaml")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("a config after init was ended at its question: %v, want none", err)
			}
		})
	}
}

// TestASignalAtTheOverwriteQuestionKeepsTheConfig: Ctrl-C at init's question
// over a config that is there ends it with 130 and leaves the config's bytes.
func TestASignalAtTheOverwriteQuestionKeepsTheConfig(t *testing.T) {
	cfgPath, lib := writeAskingConfig(t)
	before := mustRead(t, cfgPath)
	b := startAskingBridge(t, nil, "init", "--dir", filepath.Dir(cfgPath), "--no-service", "--skip-doctor", "--library", lib)
	b.waitForText(t, "Config file exists. Overwrite? [y/N]: ")
	b.requireEndedBy(t, syscall.SIGINT, 130)
	if after := mustRead(t, cfgPath); after != before {
		t.Errorf("the config after init was ended at its question:\n%s\nwant it as it was:\n%s", after, before)
	}
}

// TestASignalEndsTheMenu: Ctrl-C at the launcher menu's prompt ends the
// bridge with 130, and writes nothing to a standard error that is no
// terminal, where a full pipe would hold the exit up.
func TestASignalEndsTheMenu(t *testing.T) {
	b := startAskingMenu(t)
	b.requireEndedBy(t, syscall.SIGINT, 130)
	if got := b.stderr.String(); got != "" {
		t.Errorf("the menu wrote %q to a pipe as it was ended, want nothing", got)
	}
}

// TestCtrlCStopsTheMenusBridgeAndTheNextSignalEndsTheMenu: Ctrl-C while the
// bridge the menu started runs stops that bridge, with its drain, and goes
// back to the menu, whose process lives; at the question that follows a
// signal ends it. That one is SIGTERM, so that a late SIGINT, 130, cannot
// pass for it.
func TestCtrlCStopsTheMenusBridgeAndTheNextSignalEndsTheMenu(t *testing.T) {
	const drains, back = "Shutting down...", "Press Enter to return to the menu"
	b := startAskingMenu(t)
	if row := "[1]  Start the bridge now (this terminal)"; !strings.Contains(b.stdout.String(), row) {
		t.Fatalf("the menu does not offer %q\n%s", row, b.printed())
	}
	if _, err := io.WriteString(b.stdin, "1\n"); err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, DisableKeepAlives: true}}
	b.waitFor(t, func() bool {
		_, rest, _ := strings.Cut(b.stdout.String(), "listening on https://")
		addr, _, whole := strings.Cut(rest, "\n")
		if !whole {
			return false
		}
		resp, err := client.Get("https://" + strings.TrimSpace(addr) + "/v1/health")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, "the bridge it started answered /v1/health")

	b.send(t, syscall.SIGINT)
	b.waitForText(t, back)
	// In this order: the menu asks the same after a serve that failed.
	if out := b.stdout.String(); !strings.Contains(out[:strings.Index(out, back)], drains) {
		t.Fatalf("the menu came back and the bridge it started had not printed %q\n%s", drains, b.printed())
	}
	b.requireEndedBy(t, syscall.SIGTERM, 143)
}

// startAskingMenu runs the launcher menu over a config of the test's own and
// returns once it asks: at the `>` itself, not at the options above it.
func startAskingMenu(t *testing.T) *askingBridge {
	t.Helper()
	cfgPath, _ := writeAskingConfig(t)
	b := startAskingBridge(t, []string{runAsBridgeMenuEnv + "=" + cfgPath})
	b.waitForText(t, "\n  > ")
	return b
}

// writeAskingConfig writes a config whose bridge listens on loopback alone,
// on ports the kernel picks, and asks nothing of the network: no mDNS, no
// update check, no enrichment. It returns its path and its library.
func writeAskingConfig(t *testing.T) (cfgPath, lib string) {
	t.Helper()
	dir := t.TempDir()
	cfgPath, lib = filepath.Join(dir, "bridge.yaml"), filepath.Join(dir, "library")
	if err := os.Mkdir(lib, 0o700); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf("libraryRoots:\n  - %s\ndataDir: %s\nlistenAddress: 127.0.0.1:0\nadminAddress: 127.0.0.1:0\n"+
		"disableHttp3: true\nmdns:\n  enabled: false\ntailscale:\n  mode: disabled\nenrich:\n  enabled: false\n"+
		"update:\n  checkEnabled: false\noutput:\n  mpd: off\n", yamlStr(lib), yamlStr(filepath.Join(dir, "data")))
	if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return cfgPath, lib
}
