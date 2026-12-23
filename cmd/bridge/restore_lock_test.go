package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/backup"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// b261HolderEnv names the data dir a re-exec'd test process holds the
// serve lock on, until the parent kills it. The child reads it once m.Run has
// started, past the suite's sweep of BRIDGE_ names (sweepBridgeEnv).
const b261HolderEnv = "CMDBRIDGE_TEST_B261_HOLD_DATA_DIR"

// seedRestorableInstall writes a one-track install and a snapshot of it.
// adminAddr is the address the write gate probes. Like resetInstall it first
// waits for an earlier test's backup work, which refuses this install's.
func seedRestorableInstall(t *testing.T, adminAddr string) (cfgPath, dataDir, snap string) {
	t.Helper()
	awaitNoHolds(t, "an earlier test's backup work still held the process")
	dir := t.TempDir()
	lib := filepath.Join(dir, "Music")
	if err := os.MkdirAll(lib, 0o755); err != nil {
		t.Fatal(err)
	}
	dataDir = filepath.Join(dir, "data")
	cfgPath = filepath.Join(dir, "bridge.yaml")
	body := fmt.Sprintf("libraryRoots:\n  - %s\ndataDir: %s\nlistenAddress: 127.0.0.1:0\nadminAddress: %s\ndisableHttp3: true\nmdns:\n    enabled: false\n",
		lib, dataDir, adminAddr)
	if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	store, err := manifest.OpenStore(manifest.DefaultDBPath(dataDir))
	if err != nil {
		t.Fatal(err)
	}
	const trackPath = "Artist/Album/Song.flac"
	if err := store.UpsertTrack(ctx, &manifest.Track{
		Path: trackPath, Size: 1, ModTime: time.Unix(0, 0).UTC(), Title: "Song",
	}); err != nil {
		store.Close()
		t.Fatal(err)
	}
	if _, err := store.IncrementMissingTracksAndDeleteAtThreshold(ctx, []string{trackPath}, 99); err != nil {
		store.Close()
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	snap, err = backup.Snapshot(ctx, backup.Sources{
		DataDir:    dataDir,
		ManifestDB: manifest.DefaultDBPath(dataDir),
		BridgeYAML: cfgPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	return cfgPath, dataDir, snap
}

func closedAdminAddr(t *testing.T) string {
	t.Helper()
	return "127.0.0.1:" + closedLoopbackPort(t)
}

// squatAdminPort stands in for the parallel test that took a serve test's
// admin port in CI (backlog B562: run 40565409736, "admin listen
// 127.0.0.1:35347: bind: address already in use"). It binds addr if it can
// and holds it to the end of the test, so a test that leaves its admin port
// free between choosing it and serve's bind fails every run, as CI's did
// once. A port the test holds (holdLoopback) cannot be bound, and the
// squatter takes nothing.
func squatAdminPort(t *testing.T, addr string) {
	t.Helper()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return
	}
	t.Cleanup(func() { _ = ln.Close() })
	t.Errorf("the admin port %s was free between the test's choice and serve's bind: a parallel test could take it", addr)
}

// holdDataDirLock takes the serve lock and records this process in
// server.pid, so a refusal can name the holder the lock itself records.
func holdDataDirLock(t *testing.T, dataDir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dataDir, serverPIDFileName), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	release, err := lockServeDataDir(dataDir)
	if err != nil {
		t.Fatalf("take the data dir lock: %v", err)
	}
	t.Cleanup(release)
}

// blockDataDirLock puts a directory where the lock file goes, the shape
// serve already uses for "the lock cannot be taken".
func blockDataDirLock(t *testing.T, dataDir string) {
	t.Helper()
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dataDir, serveLockFileName), 0o700); err != nil {
		t.Fatal(err)
	}
}

func runRestoreYes(t *testing.T, cfgPath, snap string) (int, string, string) {
	t.Helper()
	var stdout, stderr strings.Builder
	code := restoreCmd(context.Background(), []string{"--config", cfgPath, "--yes", snap}, strings.NewReader(""), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func runClearMissingYes(t *testing.T, cfgPath string) (int, string, string) {
	t.Helper()
	var stdout, stderr strings.Builder
	code := manifestClearMissingCmd(context.Background(), []string{"--config", cfgPath, "--yes"}, strings.NewReader(""), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestAHeldDataDirLockRefusesRestoreAndClearMissing(t *testing.T) {
	cfgPath, dataDir, snap := seedRestorableInstall(t, closedAdminAddr(t))
	holdDataDirLock(t, dataDir)
	pid := strconv.Itoa(os.Getpid())

	code, _, stderr := runRestoreYes(t, cfgPath, snap)
	if code == 0 {
		t.Errorf("restore proceeded while the data dir lock was held\nstderr:\n%s", stderr)
	} else if !strings.Contains(stderr, "already running") || !strings.Contains(stderr, dataDir) || !strings.Contains(stderr, pid) {
		t.Errorf("restore refusal does not name the holder the lock records (pid %s, %s)\nstderr:\n%s", pid, dataDir, stderr)
	} else if strings.Contains(stderr, "a bridge is answering") {
		t.Errorf("restore fell through to the admin-port probe\nstderr:\n%s", stderr)
	}

	code, _, stderr = runClearMissingYes(t, cfgPath)
	if code == 0 {
		t.Fatalf("clear-missing proceeded while the data dir lock was held\nstderr:\n%s", stderr)
	}
	if !strings.Contains(stderr, "already running") || !strings.Contains(stderr, dataDir) || !strings.Contains(stderr, pid) {
		t.Fatalf("clear-missing refusal does not name the holder the lock records (pid %s, %s)\nstderr:\n%s", pid, dataDir, stderr)
	}
	if strings.Contains(stderr, "a bridge is answering") {
		t.Fatalf("clear-missing fell through to the admin-port probe\nstderr:\n%s", stderr)
	}
	if !trackExists(t, filepath.Dir(dataDir), "Artist/Album/Song.flac") {
		t.Fatal("clear-missing purged the row while the lock was held")
	}
}

func TestRestoreHoldsTheDataDirLockThroughThePrompt(t *testing.T) {
	cfgPath, dataDir, snap := seedRestorableInstall(t, closedAdminAddr(t))
	pr, pw := io.Pipe()
	t.Cleanup(func() { pw.Close() })
	var stdout, stderr safeBuffer
	done := make(chan int, 1)
	go func() {
		done <- restoreCmd(context.Background(), []string{"--config", cfgPath, snap}, pr, &stdout, &stderr)
	}()
	waitForRestorePrompt(t, &stderr, done)

	release, err := lockServeDataDir(dataDir)
	if err == nil {
		release()
		_, _ = pw.Write([]byte("no\n"))
		<-done
		t.Fatal("the data dir lock was free while restore waited at the prompt")
	}
	var held *serveDataDirHeldError
	if !errors.As(err, &held) {
		_, _ = pw.Write([]byte("no\n"))
		<-done
		t.Fatalf("lock error while restore waits: %v", err)
	}

	code, _, secondErr := runRestoreYes(t, cfgPath, snap)
	if code == 0 || !strings.Contains(secondErr, "already running") || !strings.Contains(secondErr, dataDir) {
		t.Errorf("a second restore during the prompt exited %d\nstderr:\n%s", code, secondErr)
	}

	if _, err := pw.Write([]byte("no\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code == 0 {
			t.Errorf("the prompting restore completed after 'no'")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the prompting restore did not return")
	}
}

func TestAServeStartedWhileRestoreHoldsTheLockRefuses(t *testing.T) {
	cfgPath, dataDir, snap := seedRestorableInstall(t, closedAdminAddr(t))
	pr, pw := io.Pipe()
	t.Cleanup(func() { pw.Close() })
	var stdout, stderr safeBuffer
	done := make(chan int, 1)
	go func() {
		done <- restoreCmd(context.Background(), []string{"--config", cfgPath, snap}, pr, &stdout, &stderr)
	}()
	waitForRestorePrompt(t, &stderr, done)

	code, serveOut, serveErr := runSecondServe(t, "--config", cfgPath)
	if _, err := pw.Write([]byte("no\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the prompting restore did not return")
	}
	if code != 1 || !strings.Contains(serveErr, "already running") || !strings.Contains(serveErr, dataDir) {
		t.Fatalf("serve started while restore held the lock exited %d\nstdout:\n%s\nstderr:\n%s", code, serveOut, serveErr)
	}
	if strings.Contains(serveOut, "listening on") {
		t.Fatalf("serve bound listeners while restore held the lock\nstdout:\n%s", serveOut)
	}
}

func TestRestoreRequiresAnExclusiveDataDirLock(t *testing.T) {
	t.Run("answering admin", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(srv.Close)
		u, err := url.Parse(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		cfgPath, dataDir, snap := seedRestorableInstall(t, u.Host)
		blockDataDirLock(t, dataDir)
		code, _, stderr := runRestoreYes(t, cfgPath, snap)
		if code == 0 || !strings.Contains(stderr, "exclusive lock could not be taken") {
			t.Fatalf("restore did not require its lock, exit %d\nstderr:\n%s", code, stderr)
		}
		if strings.Contains(stderr, "already running") {
			t.Fatalf("a lock that could not be taken was reported as held\nstderr:\n%s", stderr)
		}
	})
	t.Run("nothing listening", func(t *testing.T) {
		cfgPath, dataDir, snap := seedRestorableInstall(t, closedAdminAddr(t))
		blockDataDirLock(t, dataDir)
		code, stdout, stderr := runRestoreYes(t, cfgPath, snap)
		if code == 0 || !strings.Contains(stderr, "exclusive lock could not be taken") || strings.Contains(stdout, "Restore complete") {
			t.Fatalf("restore ran without its lock, exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}
	})
	t.Run("ephemeral admin port", func(t *testing.T) {
		cfgPath, dataDir, snap := seedRestorableInstall(t, "127.0.0.1:0")
		blockDataDirLock(t, dataDir)
		code, stdout, stderr := runRestoreYes(t, cfgPath, snap)
		if code == 0 || !strings.Contains(stderr, "exclusive lock could not be taken") || strings.Contains(stdout, "Restore complete") {
			t.Fatalf("restore ran without its lock, exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}
		code, _, stderr = runClearMissingYes(t, cfgPath)
		if code == 0 || !strings.Contains(stderr, "no fixed port") {
			t.Fatalf("fallback did not keep the ephemeral-port refusal, exit %d\nstderr:\n%s", code, stderr)
		}
		if strings.Contains(stderr, "a bridge is answering") {
			t.Fatalf("ephemeral fallback said a bridge was answering\nstderr:\n%s", stderr)
		}
	})
}

// TestARestoreOverAnUnlockedServeRefusesWithTheProbe is a serve whose
// lock failed for a reason other than contention: it keeps serving, and
// holds no lock. Once that block is gone a restore takes the lock. The
// admin port is fixed and the serve is answering on it, so the restore
// must still refuse with the probe's message.
//
// The admin port is held from the moment it is chosen and handed to serve
// (serveOpts.adminListener), never learned and released: a port free
// between the choice and serve's bind was taken by a parallel test in CI,
// and serve exited "address already in use" (backlog B562). The config on
// disk names that port, and the restore finds the serve through it as it
// would in production.
func TestARestoreOverAnUnlockedServeRefusesWithTheProbe(t *testing.T) {
	admin := holdLoopback(t)
	adminAddr := admin.addr
	cfgPath, dataDir, snap := seedRestorableInstall(t, adminAddr)
	blockDataDirLock(t, dataDir)
	squatAdminPort(t, adminAddr)
	served := launchServe(t, func(ctx context.Context, stdout, stderr io.Writer) int {
		return runServe(ctx, serveOpts{configPath: cfgPath, adminListener: admin.ln}, stdout, stderr)
	})
	if s := served.stderr.String(); !strings.Contains(s, "could not lock") {
		t.Fatalf("serve did not start unlocked\nstderr:\n%s", s)
	}
	waitForAdminReady(t, adminAddr, served.done, served.stderr)
	if err := os.Remove(filepath.Join(dataDir, serveLockFileName)); err != nil {
		t.Fatal(err)
	}
	release, err := lockServeDataDir(dataDir)
	if err != nil {
		t.Fatalf("the lock was not takeable once the block was gone: %v", err)
	}
	release()

	code, stdout, stderr := runRestoreYes(t, cfgPath, snap)
	if code == 0 || !strings.Contains(stderr, "a bridge is answering on "+adminAddr) {
		t.Fatalf("restore wrote under an unlocked serve, exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
}

func TestAFreeLockLetsRestoreProceedOnAnEphemeralAdminPort(t *testing.T) {
	cfgPath, _, snap := seedRestorableInstall(t, "127.0.0.1:0")
	code, stdout, stderr := runRestoreYes(t, cfgPath, snap)
	if code != 0 || !strings.Contains(stdout, "Restore complete") {
		t.Fatalf("restore refused a free data dir whose admin port is ephemeral, exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if strings.Contains(stderr, "no fixed port") || strings.Contains(stderr, "a bridge is answering") {
		t.Fatalf("restore probed the admin port while it held the lock\nstderr:\n%s", stderr)
	}
}

func TestAKilledDataDirHolderDoesNotBlockRestore(t *testing.T) {
	if dir := os.Getenv(b261HolderEnv); dir != "" {
		release, err := lockServeDataDir(dir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "hold: %v\n", err)
			os.Exit(2)
		}
		defer release()
		os.Stdout.WriteString("holding\n")
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}

	cfgPath, dataDir, snap := seedRestorableInstall(t, closedAdminAddr(t))
	cmd := exec.Command(os.Args[0], "-test.run=^TestAKilledDataDirHolderDoesNotBlockRestore$")
	cmd.Env = append(os.Environ(), b261HolderEnv+"="+dataDir)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	holderErr := &strings.Builder{}
	cmd.Stderr = holderErr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("holder did not start: %v\nstderr:\n%s", err, holderErr.String())
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = stdin.Close()
		_ = cmd.Wait()
	})
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || !strings.Contains(line, "holding") {
		t.Fatalf("holder did not take the lock (%q, %v)\nstderr:\n%s", line, err, holderErr.String())
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()

	deadline := time.Now().Add(5 * time.Second)
	var code int
	var out, stderr string
	for {
		code, out, stderr = runRestoreYes(t, cfgPath, snap)
		if code == 0 {
			break
		}
		if !strings.Contains(stderr, "already running") || time.Now().After(deadline) {
			t.Fatalf("a killed holder still blocked restore, exit %d\nstdout:\n%s\nstderr:\n%s", code, out, stderr)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(out, "Restore complete") {
		t.Fatalf("restore did not finish after the holder was killed\nstdout:\n%s", out)
	}
}

func waitForRestorePrompt(t *testing.T, stderr *safeBuffer, done <-chan int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for time.Now().Before(deadline) {
		if strings.Contains(stderr.String(), "Type 'yes' to continue:") {
			return
		}
		select {
		case code := <-done:
			t.Fatalf("restore exited %d before the prompt\nstderr:\n%s", code, stderr.String())
		case <-tick.C:
		}
	}
	t.Fatalf("restore never prompted\nstderr:\n%s", stderr.String())
}

// The B1181 proof (TestRestoreFixtureEnvironment): a leaf that needs a start
// of its own runs as a test process of its own (runFixtureChild), its role and
// paths in CMDBRIDGE_TEST_ variables it reads once m.Run has started.
const (
	// fixtureEnvRole names the leaf a child acts as, and fixtureEnvConfig and
	// fixtureEnvSnapshot what it acts on.
	fixtureEnvRole     = "CMDBRIDGE_TEST_FIXTURE_ENV_ROLE"
	fixtureEnvConfig   = "CMDBRIDGE_TEST_FIXTURE_ENV_CONFIG"
	fixtureEnvSnapshot = "CMDBRIDGE_TEST_FIXTURE_ENV_SNAPSHOT"
	// fixtureEnvMarker begins the line a child prints once its leaf has acted.
	fixtureEnvMarker = "the fixture environment's child acted as"
	// capturedTrack is the row seedRestorableInstall's snapshot holds, and
	// decoyTrack the one row of seedDecoyInstall's database.
	capturedTrack = "Artist/Album/Song.flac"
	decoyTrack    = "Decoy/Album/Decoy.flac"
)

// firstAssertion is a test's failure line in a child's output.
var firstAssertion = regexp.MustCompile(`(?m)^\s+\S+_test\.go:\d+: .*$`)

// TestRestoreFixtureEnvironment is B1181's proof that a BRIDGE_ variable this
// suite inherits reaches no fixture; run each leaf on its own.
// inherited_data_dir restores A's snapshot through A's config with
// BRIDGE_DATA_DIR naming D's data dir, D a stopped installation beside A that
// must keep its bytes, its identity and its whole tree; namespace loads a
// config with every kind of BRIDGE_ entry inherited; retired_fingerprint_key
// inherits the fingerprint stand-in's retired key; test_owned_child_override
// shows a test's own BRIDGE_DATA_DIR still reaching the bridge it runs.
func TestRestoreFixtureEnvironment(t *testing.T) {
	role := os.Getenv(fixtureEnvRole)
	t.Run("inherited_data_dir", func(t *testing.T) {
		if role == "inherited_data_dir" {
			code, stdout, stderr := runRestoreYes(t, os.Getenv(fixtureEnvConfig), os.Getenv(fixtureEnvSnapshot))
			if code != 0 || !strings.Contains(stdout, "Restore complete") {
				t.Fatalf("the restore exited %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
			}
			fmt.Println(fixtureEnvMarker, role)
			return
		}
		cfgA, dataA, snap := seedRestorableInstall(t, "127.0.0.1:0")
		rootA, rootD := filepath.Dir(dataA), seedDecoyInstall(t)
		dropTrack(t, rootA, capturedTrack)
		for _, pair := range [][2]string{{rootA, rootD}, {rootD, rootA}} {
			if rel, err := filepath.Rel(pair[0], pair[1]); err != nil || !strings.HasPrefix(rel, "..") {
				t.Fatalf("A (%s) and D (%s) are not two installations apart", rootA, rootD)
			}
		}
		dbD, tree := manifest.DefaultDBPath(filepath.Join(rootD, "data")), treeOf(t, rootD)
		info, before := openedFile(t, dbD)
		inherited := "BRIDGE_DATA_DIR"
		if runtime.GOOS == "windows" {
			inherited = "Bridge_Data_Dir"
		}
		runFixtureChild(t, "inherited_data_dir", inherited+"="+filepath.Join(rootD, "data"), fixtureEnvConfig+"="+cfgA, fixtureEnvSnapshot+"="+snap)
		infoAfter, after := openedFile(t, dbD)
		if string(before) != string(after) {
			t.Errorf("decoy database changed: %d bytes, %d before the restore", len(after), len(before))
		}
		if !os.SameFile(info, infoAfter) {
			t.Error("decoy database identity changed")
		}
		if changed := changedPaths(tree, treeOf(t, rootD)); len(changed) > 0 {
			t.Errorf("D's installation changed at %q", changed)
		}
		if t.Failed() {
			copied := filepath.Join(t.TempDir(), "data")
			if err := os.Mkdir(copied, 0o700); err != nil {
				t.Fatal(err)
			}
			for _, sidecar := range []string{"", "-wal", "-shm"} {
				if b, err := os.ReadFile(dbD + sidecar); err == nil {
					if err := os.WriteFile(manifest.DefaultDBPath(copied)+sidecar, b, 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			t.Logf("D's database, copied: the decoy row %v, the captured row %v; A's live database: the captured row %v",
				trackExists(t, filepath.Dir(copied), decoyTrack), trackExists(t, filepath.Dir(copied), capturedTrack), trackExists(t, rootA, capturedTrack))
			return
		}
		if !trackExists(t, rootA, capturedTrack) {
			t.Error("A's live database lacks the captured row: the restore did not land in A")
		}
	})
	t.Run("namespace", func(t *testing.T) {
		const admin, inheritedAdmin = "127.0.0.1:0", "127.0.0.1:17789"
		names := []string{"BRIDGE_TLS_CERT_PATH", "BRIDGE_TLS_KEY_PATH", "BRIDGE_ADMIN_ADDRESS", "BRIDGE_B1181_UNKNOWN"}
		unrelated := []string{"B1181_UNRELATED=one=two=="}
		if runtime.GOOS != "windows" {
			unrelated = append(unrelated, "bRiDgE_B1181_MIXED=kept")
		}
		if role == "namespace" {
			path := os.Getenv(fixtureEnvConfig)
			cfg, err := config.Load(path)
			if err != nil {
				t.Fatalf("the fixture's config: %v", err)
			}
			fmt.Println(fixtureEnvMarker, role)
			// The admin address is the witness of precedence: a leaked variable
			// takes effect there. No variable sets a TLS path (backlog B1183), so
			// the configured pair holds with the sweep or without it, and only the
			// raw lookups below show a leaked TLS name.
			if cfg.AdminAddress != admin {
				t.Errorf("effective admin address differs from fixture: %s, want %s", cfg.AdminAddress, admin)
			}
			if want := filepath.Join(filepath.Dir(path), "fixture.crt"); cfg.TLSCertPath != want {
				t.Errorf("effective TLS cert path differs from fixture: %s, want %s", cfg.TLSCertPath, want)
			}
			if want := filepath.Join(filepath.Dir(path), "fixture.key"); cfg.TLSKeyPath != want {
				t.Errorf("effective TLS key path differs from fixture: %s, want %s", cfg.TLSKeyPath, want)
			}
			for _, name := range names {
				if _, ok := os.LookupEnv(name); ok {
					t.Errorf("%s reached the suite", name)
				}
			}
			for _, kv := range unrelated {
				name, want, _ := strings.Cut(kv, "=")
				if got, ok := os.LookupEnv(name); !ok || got != want {
					t.Errorf("the unrelated %s is %q (present: %v), want %q", name, got, ok, want)
				}
			}
			return
		}
		dir := t.TempDir()
		path := filepath.Join(dir, "bridge.yaml")
		body := fmt.Sprintf("libraryRoots:\n  - %s\ndataDir: %s\ntlsCertPath: %s\ntlsKeyPath: %s\nadminAddress: %s\n", filepath.Join(dir, "Music"),
			filepath.Join(dir, "data"), filepath.Join(dir, "fixture.crt"), filepath.Join(dir, "fixture.key"), admin)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		env := append([]string{fixtureEnvConfig + "=" + path}, unrelated...)
		for i, value := range []string{filepath.Join(dir, "inherited.crt"), filepath.Join(dir, "inherited.key"), inheritedAdmin, ""} {
			env = append(env, names[i]+"="+value)
		}
		runFixtureChild(t, "namespace", env...)
	})
	t.Run("retired_fingerprint_key", func(t *testing.T) {
		const retired = "BRIDGE_FPCALC_STAND_IN"
		if role == "retired_fingerprint_key" {
			fmt.Println(fixtureEnvMarker, role)
			if _, ok := os.LookupEnv(retired); ok {
				t.Errorf("%s reached the suite", retired)
			}
			return
		}
		runFixtureChild(t, "retired_fingerprint_key", retired+"=1")
	})
	t.Run("test_owned_child_override", func(t *testing.T) {
		cfgA, _, snap := seedRestorableInstall(t, "127.0.0.1:0")
		second := seedDecoyInstall(t)
		if trackExists(t, second, capturedTrack) {
			t.Fatalf("the second store holds %s before the restore", capturedTrack)
		}
		t.Setenv("BRIDGE_DATA_DIR", filepath.Join(second, "data"))
		name := "bridge"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		bridge := installBridgeCopy(t, filepath.Join(t.TempDir(), name), "")
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		out, err := exec.CommandContext(ctx, bridge, "restore", "--config", cfgA, "--yes", snap).CombinedOutput()
		if err != nil || !strings.Contains(string(out), "Restore complete") {
			t.Fatalf("the bridge's restore: %v\n%s", err, out)
		}
		if !trackExists(t, second, capturedTrack) {
			t.Errorf("the second store lacks %s: the restore did not follow the test's own BRIDGE_DATA_DIR", capturedTrack)
		}
	})
}

// runFixtureChild runs leaf as a normal test process of its own, once, under
// a deadline, with this process's environment but every BRIDGE_ and
// CMDBRIDGE_TEST_ name in any case, then the leaf's role and env; it fails the
// test, the child's first assertion first, unless the child exits 0 having
// printed the leaf's marker.
func runFixtureChild(t *testing.T, leaf string, env ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRestoreFixtureEnvironment$/^"+leaf+"$", "-test.count=1", "-test.v")
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(strings.ToUpper(kv), "="); !strings.HasPrefix(name, "BRIDGE_") && !strings.HasPrefix(name, "CMDBRIDGE_TEST_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(append(cmd.Env, fixtureEnvRole+"="+leaf), env...)
	out, err := cmd.CombinedOutput()
	switch first := firstAssertion.FindString(string(out)); {
	case ctx.Err() != nil:
		t.Fatalf("the child of %s did not end within its deadline\n%s", leaf, out)
	case err != nil && first != "":
		t.Fatalf("%s\n(the child of %s: %v)\n%s", strings.TrimSpace(first), leaf, err, out)
	case !strings.Contains(string(out), fixtureEnvMarker+" "+leaf+"\n"):
		t.Fatalf("selected leaf marker missing from the child of %s (%v)\n%s", leaf, err, out)
	case err != nil:
		t.Fatalf("the child of %s: %v\n%s", leaf, err, out)
	}
}

// seedDecoyInstall writes a stopped installation of its own, its config and a
// closed database whose one row is decoyTrack, and answers its root.
func seedDecoyInstall(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	data := filepath.Join(root, "data")
	body := fmt.Sprintf("libraryRoots:\n  - %s\ndataDir: %s\nadminAddress: 127.0.0.1:0\n", filepath.Join(root, "Music"), data)
	if err := os.WriteFile(filepath.Join(root, "bridge.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := manifest.OpenStore(manifest.DefaultDBPath(data))
	if err != nil {
		t.Fatal(err)
	}
	err = store.UpsertTrack(context.Background(), &manifest.Track{Path: decoyTrack, Size: 1, ModTime: time.Unix(0, 0).UTC(), Title: "Decoy"})
	if cerr := store.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// dropTrack removes path's row from the live store of the installation at
// root, and requires it gone once that store is closed.
func dropTrack(t *testing.T, root, path string) {
	t.Helper()
	store, err := manifest.OpenStore(manifest.DefaultDBPath(filepath.Join(root, "data")))
	if err != nil {
		t.Fatal(err)
	}
	err = store.DeleteTrack(context.Background(), path)
	if cerr := store.Close(); err == nil {
		err = cerr
	}
	if err != nil || trackExists(t, root, path) {
		t.Fatalf("%s is still in %s's live store (%v)", path, root, err)
	}
}

// openedFile answers path's identity and bytes, both through one handle,
// closed before it returns.
func openedFile(t *testing.T, path string) (os.FileInfo, []byte) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return info, b
}

// changedPaths names by its relative path alone each entry treeOf found in
// one of two trees and not the other.
func changedPaths(before, after []string) []string {
	var out []string
	for _, pair := range [][2][]string{{before, after}, {after, before}} {
		for _, entry := range pair[0] {
			if !slices.Contains(pair[1], entry) {
				name, _, _ := strings.Cut(entry, " ")
				out = append(out, name)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
