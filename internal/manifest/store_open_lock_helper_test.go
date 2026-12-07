package manifest

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// The store's lifetime lock is the kernel's, so its tests hold it in a second
// process: this test binary run again as a helper (TestStoreLockHelperProcess),
// told what to do by its operands, lockHelperRole first, then its mode, the
// database's absolute path and its options, saying what it did on its stdout,
// one line at a time, and waiting on its stdin until its parent closes it.
// Nothing in the environment selects or changes it (B1191).
const lockHelperRole = "store-lock-helper"

// TestStoreLockHelperProcess is the helper the lock's tests run as a second
// process; it skips without its role, and refuses operands it does not take,
// an empty path included, before it touches anything. Its modes:
//
//   - open: a real OpenStore; "ready"; then a "close" line closes it
//     ("closed"), and its stdin's end ends it.
//   - exclusive: HoldStoreExclusive; "ready" or "refused <err>"; held until
//     its stdin ends.
//   - shared: the opener's hold alone (holdStoreShared); "ready" or
//     "refused <err>"; held until its stdin ends.
//   - try-exclusive: HoldStoreExclusive once, "held" or "refused <err>",
//     let go at once.
//
// Its options: readonly makes its open of the lock file for writing answer
// EACCES (a user who may read it alone); record makes its tries POSIX record
// locks, as a Linux NFS mount carries flock out (recordLockSeams).
func TestStoreLockHelperProcess(t *testing.T) {
	args := flag.Args()
	if len(args) == 0 || args[0] != lockHelperRole {
		t.Skip("the store lock's helper process: run by its tests alone")
	}
	if len(args) < 3 || !slices.Contains([]string{"open", "exclusive", "shared", "try-exclusive"}, args[1]) || !filepath.IsAbs(args[2]) ||
		slices.ContainsFunc(args[3:], func(o string) bool { return o != "readonly" && o != "record" }) {
		t.Fatalf("the helper takes a mode (open, exclusive, shared or try-exclusive), a database's absolute path and the options readonly and record, not %q", args[1:])
	}
	mode, path := args[1], args[2]
	if slices.Contains(args[3:], "record") {
		restore := useRecordLocks()
		defer restore()
	}
	if slices.Contains(args[3:], "readonly") {
		restore := SetStoreLockOpenForTest(func(real func(dir, name, like string, write bool) (*os.File, error), dir, name, like string, write bool) (*os.File, error) {
			if write {
				return nil, &os.PathError{Op: "open", Path: filepath.Join(dir, name), Err: fs.ErrPermission}
			}
			f, err := real(dir, name, like, write)
			if err == nil {
				fmt.Println("opened for reading")
			}
			return f, err
		})
		defer restore()
	}
	in := bufio.NewScanner(os.Stdin)
	switch mode {
	case "open":
		s, err := OpenStore(path)
		if err != nil {
			fmt.Printf("refused %v\n", err)
			os.Exit(0)
		}
		fmt.Println("ready")
		for in.Scan() {
			if in.Text() == "close" {
				_ = s.Close()
				fmt.Println("closed")
			}
		}
	case "exclusive":
		h, err := HoldStoreExclusive(path)
		if err != nil {
			fmt.Printf("refused %v\n", err)
			os.Exit(0)
		}
		fmt.Println("ready")
		for in.Scan() {
		}
		h.Release()
	case "shared":
		release, err := holdStoreShared(path)
		if err != nil {
			fmt.Printf("refused %v\n", err)
			os.Exit(0)
		}
		fmt.Println("ready")
		for in.Scan() {
		}
		release()
	case "try-exclusive":
		h, err := HoldStoreExclusive(path)
		if err != nil {
			fmt.Printf("refused %v\n", err)
			os.Exit(0)
		}
		fmt.Println("held")
		h.Release()
	}
	os.Exit(0)
}

// TestInheritedManifestStoreSelector: an ordinary run of the store lock's
// helper, given the mode and the path its parent once set (their old
// spellings, literal), skips in every mode, holding and making nothing in its
// decoy or its working directory; so does its clean twin.
func TestInheritedManifestStoreSelector(t *testing.T) {
	for _, mode := range []string{"open", "exclusive", "shared", "try-exclusive"} {
		t.Run(mode, func(t *testing.T) {
			root := selectorRoot(t)
			env := []string{"BRIDGE_STORE_LOCK_HELPER=" + mode}
			if mode != "exclusive" { // exclusive alone: the empty path's lock file, in the working directory
				env = append(env, "BRIDGE_STORE_LOCK_PATH="+filepath.Join(root, "decoy", "bridge.db"))
			}
			for _, e := range [][]string{env, nil} {
				out, err := ordinaryRun(t, root, "TestStoreLockHelperProcess", e)
				requireNamed(t, out, err, "TestStoreLockHelperProcess", "SKIP")
			}
		})
	}
}

// TestAHelperGivenItsRoleRefusesOperandsItDoesNotTake: the store lock's helper
// and the hdiutil retry's, given their role and operands they do not take
// (exclusive with its path explicitly empty among them), fail saying what
// they take, making nothing in the decoy or the working directory.
func TestAHelperGivenItsRoleRefusesOperandsItDoesNotTake(t *testing.T) {
	root := selectorRoot(t)
	db := filepath.Join(root, "decoy", "bridge.db")
	for _, c := range []struct {
		target, says string
		args         []string
	}{
		{"TestStoreLockHelperProcess", "the helper takes a mode", []string{lockHelperRole, "exclusive", ""}},
		{"TestStoreLockHelperProcess", "the helper takes a mode", []string{lockHelperRole, "unlock", db}},
		{"TestStoreLockHelperProcess", "the helper takes a mode", []string{lockHelperRole, "shared", db, "flock"}},
		{"TestHdiutilHelperProcess", "unknown mode", []string{hdiutilRole}},
		{"TestHdiutilHelperProcess", "no absolute state folder", []string{hdiutilRole, "script", "decoy", "info"}},
	} {
		out, err := ordinaryRun(t, root, c.target, nil, append([]string{"--"}, c.args...)...)
		if err == nil || !strings.Contains(out, c.says) {
			t.Errorf("%q = %v, want a nonzero exit saying %q:\n%s", c.args, err, c.says, out)
		}
	}
}

// selectorRoot is a fresh fixture for ordinaryRun: its decoy, and work, the
// run's working directory, both empty.
func selectorRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, d := range []string{"decoy", "work"} {
		if err := os.Mkdir(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// ordinaryRun runs this test binary as an ordinary run of target alone
// (-test.v, -test.count=1, args after the flags, stdin at EOF) in root's work,
// within three minutes, its environment this process's with every BRIDGE_
// name and B524_TEST_HOLD_SERVER_LOCK removed, as the host compares names,
// then env. It names each entry the run made in decoy or work, with what it
// holds, requires the rest unchanged, and answers what the run printed and how
// it ended.
func ordinaryRun(t *testing.T, root, target string, env []string, args ...string) (string, error) {
	t.Helper()
	state := func() map[string]string {
		m := map[string]string{}
		for _, d := range []string{"decoy", "work"} {
			for k, v := range dirState(t, filepath.Join(root, d)) {
				m[filepath.Join(d, k)] = v
			}
		}
		return m
	}
	before := state()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^" + target + "$", "-test.v", "-test.count=1"}, args...)...)
	cmd.Dir, cmd.Env = filepath.Join(root, "work"), []string{}
	for _, kv := range os.Environ() {
		n, _, _ := strings.Cut(kv, "=")
		if runtime.GOOS == "windows" {
			n = strings.ToUpper(n)
		}
		if !strings.HasPrefix(n, "BRIDGE_") && n != "B524_TEST_HOLD_SERVER_LOCK" {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	after := state()
	for _, name := range slices.Sorted(maps.Keys(after)) {
		if _, ok := before[name]; !ok {
			b, _ := os.ReadFile(filepath.Join(root, name))
			t.Errorf("%s created %q", name, b[:min(len(b), 64)])
		}
	}
	if !maps.Equal(before, after) {
		t.Errorf("the fixture changed:\nbefore %v\nafter  %v", before, after)
	}
	if ctx.Err() != nil {
		t.Errorf("the run of %s did not end within its deadline", target)
	}
	return string(out), err
}

// requireNamed requires a run that exited 0 printing target's line of verdict
// (SKIP or PASS), then the binary's final PASS (namedVerdict).
func requireNamed(t *testing.T, out string, err error, target, verdict string) {
	t.Helper()
	if !namedVerdict(out, err, target, verdict) {
		t.Errorf("the run of %s = %v, want exit 0, its named %s and the final PASS:\n%s", target, err, verdict, out)
	}
}

// namedVerdict holds where a run exited 0 and its output, CRLF read as LF, ends
// with target's verdict line, then PASS alone or PASS and one coverage line.
func namedVerdict(out string, err error, target, verdict string) bool {
	_, rest, found := strings.Cut("\n"+strings.TrimSuffix(strings.ReplaceAll(out, "\r\n", "\n"), "\n"), "\n--- "+verdict+": "+target+" (")
	_, rest, _ = strings.Cut(rest, "\n")
	cov, covered := strings.CutPrefix(rest, "PASS\ncoverage: ")
	return err == nil && found && (rest == "PASS" || covered && !strings.Contains(cov, "\n"))
}

// TestNamedVerdictReadsTheEndOfARun: namedVerdict over a helper's captured
// output, plain and covered, and the endings it refuses.
func TestNamedVerdictReadsTheEndOfARun(t *testing.T) {
	n, run := "TestStoreLockHelperProcess", "=== RUN   TestStoreLockHelperProcess\n    store_open_lock_helper_test.go:53: the store lock's helper process: run by its tests alone\n--- SKIP: TestStoreLockHelperProcess (0.00s)\n"
	for out, want := range map[string]bool{run + "PASS\n": true, run + "PASS\ncoverage: 0.0% of statements\n": true, strings.ReplaceAll(run+"PASS\n", "\n", "\r\n"): true,
		strings.Replace(run, "SKIP: Test", "SKIP: TestThe", 1) + "PASS\n": false, "=== RUN   " + n + "\nready\n": false, "PASS\n" + run: false,
		run + "ready\nPASS\n": false, run + "PASSED\n": false, run + "PASS\ncoverage: 0.0% of statements\nok\n": false} {
		if namedVerdict(out, nil, n, "SKIP") != want || namedVerdict(out, errors.New("exit status 1"), n, "SKIP") {
			t.Errorf("namedVerdict(%q) is not %v, or holds with a nonzero exit", out, want)
		}
	}
}

// lockHelper is a helper process a test started.
type lockHelper struct {
	t     *testing.T
	cmd   *exec.Cmd
	stdin io.WriteCloser
	lines chan string
	done  chan struct{}
}

// startLockHelper starts the helper in mode over the database at path, with
// opts (readonly, record), and kills it at the test's end. The helper
// inherits this process's environment and takes nothing from it.
func startLockHelper(t *testing.T, mode, path string, opts ...string) *lockHelper {
	t.Helper()
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestStoreLockHelperProcess$", "-test.timeout=2m", "--", lockHelperRole, mode, path}, opts...)...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	h := &lockHelper{t: t, cmd: cmd, stdin: stdin, lines: make(chan string, 16), done: make(chan struct{})}
	go func() {
		defer close(h.done)
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			h.lines <- sc.Text()
		}
	}()
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return h
}

// next is the helper's next line, within 30 s; "" where its output ended.
func (h *lockHelper) next() string {
	h.t.Helper()
	for {
		select {
		case l := <-h.lines:
			// The test binary's own lines (PASS, a skip, coverage) are not
			// the helper's.
			if l == "PASS" || strings.HasPrefix(l, "=== ") || strings.HasPrefix(l, "--- ") || strings.HasPrefix(l, "ok ") {
				continue
			}
			return l
		case <-h.done:
			select {
			case l := <-h.lines:
				return l
			default:
				return ""
			}
		case <-time.After(30 * time.Second):
			h.t.Fatalf("the helper said nothing for 30 s")
			return ""
		}
	}
}

// expect requires the helper's next line to begin with want.
func (h *lockHelper) expect(want string) string {
	h.t.Helper()
	got := h.next()
	if !strings.HasPrefix(got, want) {
		h.t.Fatalf("the helper said %q, want %q", got, want)
	}
	return got
}

// send writes one line to the helper.
func (h *lockHelper) send(line string) {
	h.t.Helper()
	if _, err := io.WriteString(h.stdin, line+"\n"); err != nil {
		h.t.Fatal(err)
	}
}

// stop ends the helper by its stdin's end and waits for it.
func (h *lockHelper) stop() {
	h.t.Helper()
	_ = h.stdin.Close()
	if err := h.cmd.Wait(); err != nil {
		h.t.Fatalf("the helper ended with %v", err)
	}
}

// kill kills the helper (SIGKILL; TerminateProcess on Windows) and waits for
// it: the kernel lets its locks go.
func (h *lockHelper) kill() {
	h.t.Helper()
	if err := h.cmd.Process.Kill(); err != nil {
		h.t.Fatal(err)
	}
	_ = h.cmd.Wait()
}

// otherProcessTries asks a helper process to take the store's lock at path
// exclusively, once, with opts, and answers what it said: "held", or
// "refused …".
func otherProcessTries(t *testing.T, path string, opts ...string) string {
	t.Helper()
	h := startLockHelper(t, "try-exclusive", path, opts...)
	got := h.next()
	h.stop()
	return got
}

// waitForOtherProcessToHold asks again until another process takes the lock
// at path exclusively, within 10 s.
func waitForOtherProcessToHold(t *testing.T, path string, opts ...string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		got := otherProcessTries(t, path, opts...)
		if got == "held" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("another process still cannot take the lock: %s", got)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// dirState is every entry of dir: its kind, and a regular file's size and
// SHA-256, so two states compare byte for byte. A lock file (a name ending
// .lock) is compared by its size, mode and modification time alone, never
// read: Windows refuses a read of a byte range another handle has locked,
// and the tests take these states while a restore's hold stands.
func dirState(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		fi, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		if !fi.Mode().IsRegular() {
			out[e.Name()] = fi.Mode().Type().String()
			continue
		}
		if strings.HasSuffix(e.Name(), ".lock") {
			out[e.Name()] = fmt.Sprintf("lock file %d %v %d", fi.Size(), fi.Mode(), fi.ModTime().UnixNano())
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(b)
		out[e.Name()] = fmt.Sprintf("file %d %s", len(b), hex.EncodeToString(sum[:]))
	}
	return out
}

// requireNoDatabaseFiles requires that none of the database's files is at
// path: no bridge.db, -wal, -shm or -journal.
func requireNoDatabaseFiles(t *testing.T, path string) {
	t.Helper()
	for _, p := range []string{path, path + "-wal", path + "-shm", path + "-journal"} {
		if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s was made (%v)", filepath.Base(p), err)
		}
	}
}

// setStoreLockTry stands in for the lock's try, restored at the test's end.
func setStoreLockTry(t *testing.T, fn func(f *os.File, exclusive bool) error) {
	t.Helper()
	t.Cleanup(SetStoreLockTryForTest(fn))
}

// answering is a try that answers err, of the kind exclusive, or the
// platform's own for the other kind.
func answering(err error) func(*os.File, bool) error {
	return func(*os.File, bool) error { return err }
}

// realTry is the platform's own try.
func realTry(f *os.File, exclusive bool) error {
	if exclusive {
		return fsutil.TryLock(f)
	}
	return fsutil.TryLockShared(f)
}
