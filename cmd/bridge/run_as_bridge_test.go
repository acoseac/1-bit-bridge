package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"syscall"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/acoseac/1-bit-bridge/internal/backup"
	"github.com/acoseac/1-bit-bridge/internal/packaging"
	"github.com/acoseac/1-bit-bridge/internal/updater"
	"github.com/acoseac/1-bit-bridge/internal/version"
)

// The test binary re-execs as the bridge itself, this tree's CLI through
// run: a copy of it is the backup the early rollback asks for its version
// (`bridge version`), or a candidate the updater asks for its settings check
// (`bridge serve --validate-config`), so both are answered by the code that
// ships. TestMain checks runAsBridgeEnv before the suite starts, and
// runAsBridgeVersionEnv names the version the copy says it is.
//
// Neither name starts with BRIDGE_: updater.ConfigDigest reads every BRIDGE_
// variable as part of the settings.
const (
	runAsBridgeEnv        = "CMDBRIDGE_TEST_RUN_AS_BRIDGE"
	runAsBridgeVersionEnv = "CMDBRIDGE_TEST_RUN_AS_BRIDGE_VERSION"
	// runAsBridgeCheckEnv makes the copy answer a settings check (`serve
	// --validate-config`) as a backup of another kind would (backlog B660):
	// "refused" refuses the settings, a reason on its line, exit 78;
	// "predates" answers as a release from before the check, the flag
	// package's own words and exit 2; "fails" exits 1, a check that did not
	// answer; "takes" loads them, exit 0, as a backup of a version that takes
	// what this one refuses does (backlog B760: 0.2.1 took the leading zero
	// 0.2.2 refuses); "predatesUpdateSwitch" answers as a release from before
	// update.checkEnabled (backlog B761's round 2), whose strict decoder
	// refuses the key on its line where the settings write it, and takes
	// them otherwise. Empty is the code that ships.
	runAsBridgeCheckEnv = "CMDBRIDGE_TEST_RUN_AS_BRIDGE_CHECK"
	// runAsBridgeProbationAskEnv, a duration, is how often the copy's serve
	// asks whether its start is ready before its first yes (probationTiming's
	// ask), in place of production's five seconds, so a test of a real serve
	// process waits that long for its readiness (backlog B660's third round).
	runAsBridgeProbationAskEnv = "CMDBRIDGE_TEST_RUN_AS_BRIDGE_PROBATION_ASK"
	// runAsBridgeRestoreStallEnv, a file's path, parks the copy's restore.
	runAsBridgeRestoreStallEnv = "CMDBRIDGE_TEST_RUN_AS_BRIDGE_RESTORE_STALL"
	// runAsBridgeMenuEnv, a bridge.yaml's path, makes the copy show the
	// launcher menu over that config, which the bridge itself shows in a
	// terminal alone. The menu's state is fixed: set up, no service installed,
	// not running. The host is not asked for it: where a service is installed
	// there, the menu's first row would start that one.
	runAsBridgeMenuEnv = "CMDBRIDGE_TEST_RUN_AS_BRIDGE_MENU"
)

// runAsBridge is the re-exec'd test binary's whole run.
func runAsBridge() int {
	holdIfSilent()
	// Bridge restore's database stage parks once written, making ready.
	if ready := os.Getenv(runAsBridgeRestoreStallEnv); ready != "" {
		backup.SetRestoreReadHookForTest(func(step, at string) {
			if step == "stage bridge.db" && at == "staged" {
				_ = os.WriteFile(ready, nil, 0o600)
				select {}
			}
		})
	}
	if v := os.Getenv(runAsBridgeVersionEnv); v != "" {
		version.ServerVersion = v
	}
	if ask, err := time.ParseDuration(os.Getenv(runAsBridgeProbationAskEnv)); err == nil && ask > 0 {
		productionProbation.ask = ask
	}
	if mode := os.Getenv(runAsBridgeCheckEnv); mode != "" && slices.Contains(os.Args[1:], "--"+updater.ConfigCheckFlag) {
		switch mode {
		case "refused":
			fmt.Fprintln(os.Stderr, updater.ConfigRefusedPrefix+"line 3: a setting this version does not take")
			return updater.ConfigCheckRefusedExit
		case "predates":
			fmt.Fprintln(os.Stderr, "flag provided but not defined: -"+updater.ConfigCheckFlag)
			return 2
		case "fails":
			fmt.Fprintln(os.Stderr, "the settings could not be read")
			return updater.ConfigCheckFailedExit
		case "takes":
			fmt.Fprintf(os.Stdout, "config ok: 1-bit-bridge %s loads these settings\n", version.ServerVersion)
			return updater.ConfigCheckValidExit
		case "predatesUpdateSwitch":
			if line := updateSwitchLine(os.Args[1:]); line > 0 {
				fmt.Fprintf(os.Stderr, "%sline %d: field checkEnabled not found in type config.UpdateConfig\n", updater.ConfigRefusedPrefix, line)
				return updater.ConfigCheckRefusedExit
			}
			fmt.Fprintf(os.Stdout, "config ok: 1-bit-bridge %s loads these settings\n", version.ServerVersion)
			return updater.ConfigCheckValidExit
		}
	}
	// A stop by SIGINT or SIGTERM, as main gives the bridge one, so that a
	// serve the test runs as a process drains as the bridge's does.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	// Below that registration, as in main, whose run opens the menu. Above it
	// the two signals would still end the process by default, and no test
	// could tell a menu that does nothing about them.
	if cfgPath := os.Getenv(runAsBridgeMenuEnv); cfgPath != "" {
		menuStateNow = func() menuState {
			return menuState{initialized: true, cfgPath: cfgPath, kind: packaging.KindNone, isAdmin: true}
		}
		return menuLoop(context.Background(), bufio.NewReader(os.Stdin), os.Stdout, os.Stderr)
	}
	return run(ctx, os.Args[1:], os.Stdout, os.Stderr)
}

// updateSwitchLine is the line update.checkEnabled is written on in the
// settings file args name after --config, as a release from before the key
// finds it; 0 where the file writes none, or cannot be read.
func updateSwitchLine(args []string) int {
	i := slices.Index(args, "--config")
	if i < 0 || i+1 >= len(args) {
		return 0
	}
	raw, err := os.ReadFile(args[i+1])
	if err != nil {
		return 0
	}
	var doc yaml.Node
	if yaml.Unmarshal(raw, &doc) != nil || len(doc.Content) == 0 {
		return 0
	}
	// entry is the key named name in the mapping m, and its value.
	entry := func(m *yaml.Node, name string) (key, value *yaml.Node) {
		if m == nil || m.Kind != yaml.MappingNode {
			return nil, nil
		}
		for j := 0; j+1 < len(m.Content); j += 2 {
			if m.Content[j].Value == name {
				return m.Content[j], m.Content[j+1]
			}
		}
		return nil, nil
	}
	_, block := entry(doc.Content[0], "update")
	if k, _ := entry(block, "checkEnabled"); k != nil {
		return k.Line
	}
	return 0
}

// installBridgeCopy puts a copy of the running test binary at path, which
// runs as this tree's bridge of version v for the rest of the test, and
// returns path. The environment that makes it the bridge is set here with
// the copy, so that no copy is ever run as the test binary, which would run
// the whole suite. A hard link where the host makes one; on Windows a copy,
// since a link to the mapped test binary cannot be removed by TempDir's
// cleanup.
func installBridgeCopy(t *testing.T, path, v string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" || os.Link(exe, path) != nil {
		copyExecutable(t, exe, path)
	}
	t.Setenv(runAsBridgeVersionEnv, v)
	t.Setenv(runAsBridgeEnv, "1")
	return path
}

func copyExecutable(t *testing.T, src, dst string) {
	t.Helper()
	in, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}
