package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/backup"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/updater"
	"github.com/acoseac/1-bit-bridge/internal/version"
	"gopkg.in/yaml.v3"
)

const (
	// ddCapturedTrack is seedRestorableInstall's track, which the snapshot holds.
	ddCapturedTrack = "Artist/Album/Song.flac"
	// ddLiveTrack is the track the live library gains once the snapshot is taken.
	ddLiveTrack = "Live/After/Capture.flac"
	// ddLookupStep is the restore's read hook's name for its lookup of the data
	// directory the snapshot's bridge.yaml selects.
	ddLookupStep = "look up bridge.yaml's data directory"
	// ddMismatch is the refusal of a snapshot config that selects another data dir.
	ddMismatch = "restore: the locked data directory is %q, but the snapshot config selects %q. Nothing was restored. Keep the bridge stopped and retry with a snapshot whose config selects the locked directory.\n"
)

// ddSeal is a discard seal as the bridge's own marker writer writes it: one
// completion takes, writing player-initialized beside it where that is absent.
const ddSeal = "{\"version\":1}\n"

// ddInstall is TestRestoreEffectiveDataDir's install: seedRestorableInstall's,
// its data dir d1 (base/data) holding its track, a live config at cfg, and a
// snapshot outside the data dir at snap whose bridge.yaml holds captured.
type ddInstall struct {
	base, cfg, d1, snap string
	captured            []byte
}

// ddMkdir makes dir and the folders above it, and returns it.
func ddMkdir(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// ddScrub clears, for the test, every BRIDGE_ variable the process inherited
// (by any case on Windows, whose names fold it), so that no selector but the
// fixture's reaches a load, a backup or a restore; t.Setenv puts each back.
func ddScrub(t *testing.T) {
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		key := name
		if runtime.GOOS == "windows" {
			key = strings.ToUpper(name)
		}
		if !strings.HasPrefix(key, "BRIDGE_") {
			continue
		}
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
}

// ddNew is seedRestorableInstall's install, its admin port ephemeral, with
// its live config to be written at base/cfgAt, the environment scrubbed first.
func ddNew(t *testing.T, cfgAt string) *ddInstall {
	t.Helper()
	ddScrub(t)
	cfg0, d1, _ := seedRestorableInstall(t, "127.0.0.1:0")
	base := filepath.Dir(cfg0)
	cfg := filepath.Join(base, filepath.FromSlash(cfgAt))
	ddMkdir(t, filepath.Dir(cfg))
	return &ddInstall{base: base, cfg: cfg, d1: d1, snap: filepath.Join(base, "snaps", "backups", "snap")}
}

// ddDataDir is a dataDir line selecting p, quoted so that YAML reads it as written.
func ddDataDir(p string) string { return "dataDir: " + strconv.Quote(p) + "\n" }

// yaml is a config of i's library whose dataDir line is line ("" leaves the
// key out) and whose last line is the comment note.
func (i *ddInstall) yaml(line, note string) string {
	return fmt.Sprintf("libraryRoots:\n  - %s\n%slistenAddress: 127.0.0.1:0\nadminAddress: 127.0.0.1:0\ndisableHttp3: true\nmdns:\n    enabled: false\n# %s\n",
		strconv.Quote(filepath.Join(i.base, "Music")), line, note)
}

// ddTargets loads i's live config as the restore will and fails the test at
// once unless it selects i's data dir, by identity, TLS files below i's base
// and the fixture's admin address: an inherited selector reaches nothing.
func ddTargets(t *testing.T, i *ddInstall) {
	t.Helper()
	cfg, err := config.Load(i.cfg)
	if err != nil {
		t.Fatal(err)
	}
	tg := buildRestoreTargets(cfg, i.cfg)
	for _, p := range []string{tg.ServerCert, tg.ServerKey} {
		if rel, err := filepath.Rel(i.base, p); err != nil || !filepath.IsLocal(rel) {
			t.Fatalf("the restore would write the TLS file %s, outside the fixture %s", p, i.base)
		}
	}
	if !ddSame(cfg.DataDir, i.d1) || cfg.AdminAddress != "127.0.0.1:0" {
		t.Fatalf("the restore would run on the data dir %s and the admin address %s, want the fixture's %s and 127.0.0.1:0", cfg.DataDir, cfg.AdminAddress, i.d1)
	}
}

// capture snapshots captured, written at the live config, with the library
// database where withDB, outside the data dir, moving it to snap; then the
// live library gains ddLiveTrack and the live config selects live.
func (i *ddInstall) capture(t *testing.T, captured string, withDB bool, live string) {
	t.Helper()
	i.captured = []byte(captured)
	if err := os.WriteFile(i.cfg, i.captured, 0o600); err != nil {
		t.Fatal(err)
	}
	src := backup.Sources{DataDir: filepath.Join(i.base, "snaps"), BridgeYAML: i.cfg}
	if withDB {
		src.ManifestDB = manifest.DefaultDBPath(i.d1)
	}
	dir, err := backup.Snapshot(context.Background(), src)
	if err == nil {
		err = os.Rename(dir, i.snap)
	}
	if err != nil {
		t.Fatal(err)
	}
	store, err := manifest.OpenStore(manifest.DefaultDBPath(i.d1))
	if err != nil {
		t.Fatal(err)
	}
	err = store.UpsertTrack(context.Background(), &manifest.Track{Path: ddLiveTrack, Size: 1, ModTime: time.Unix(0, 0).UTC(), Title: "Live"})
	if cerr := store.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.WriteFile(i.cfg, []byte(i.yaml(ddDataDir(live), "live")), 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// ddOther makes d2 another install's data dir: a file of its own, and a
// library database of its own, closed, where withDB.
func ddOther(t *testing.T, d2 string, withDB bool) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(ddMkdir(t, d2), "unrelated.txt"), []byte("another install's file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !withDB {
		return
	}
	store, err := manifest.OpenStore(manifest.DefaultDBPath(d2))
	if err == nil {
		err = store.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
}

// ddMakeLink is os.Symlink, which a test stands in for.
var ddMakeLink = os.Symlink

// errNoFileLink is ddFileLink's answer to Windows' ERROR_PRIVILEGE_NOT_HELD.
var errNoFileLink = errors.New("this user may not make a symbolic link here")

// ddFileLink makes link, the config's name, a symbolic link to the file
// target in another folder, and checks that it is one.
func ddFileLink(target, link string) error {
	if err := ddMakeLink(target, link); runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(1314)) {
		return fmt.Errorf("%w: %v", errNoFileLink, err)
	} else if got, rerr := os.Readlink(link); err != nil || rerr != nil || got != target || filepath.Dir(link) == filepath.Dir(target) {
		return fmt.Errorf("%s is no link to %s in another folder: %v, %v, %q", link, target, err, rerr, got)
	}
	return nil
}

// ddLink is ddFileLink, skipping only where Windows' 1314 refuses the link.
func ddLink(t *testing.T, target, link string) {
	t.Helper()
	if err := ddFileLink(target, link); errors.Is(err, errNoFileLink) {
		t.Skip(err)
	} else if err != nil {
		t.Fatal(err)
	}
}

// ddMakeDirLink makes link lead to the directory target: a junction on
// Windows, made by PowerShell with both paths passed as values, never parsed
// as words, and a symbolic link elsewhere. ddRemoveLink removes a link.
var ddMakeDirLink, ddRemoveLink = func(target, link string) error {
	if runtime.GOOS != "windows" {
		return os.Symlink(target, link)
	}
	ps, err := exec.LookPath("powershell")
	if err != nil {
		return err
	}
	cmd := exec.Command(ps, "-NoProfile", "-NonInteractive", "-Command", "New-Item -ItemType Junction -Path $env:B1167_LINK -Target $env:B1167_TARGET | Out-Null")
	cmd.Env = append(os.Environ(), "B1167_LINK="+link, "B1167_TARGET="+target)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, out)
	}
	return nil
}, os.Remove

// ddDirLinkTo makes link lead to the directory target, in its folder or
// another, replacing only a link there, and checks the entry is a link and
// leads to target's directory.
func ddDirLinkTo(target, link string) error {
	if fi, err := os.Lstat(link); err == nil && fi.Mode()&(fs.ModeSymlink|fs.ModeIrregular) == 0 {
		return fmt.Errorf("%s is there and is no link", link)
	} else if err == nil {
		if err := ddRemoveLink(link); err != nil {
			return fmt.Errorf("the link %s could not be removed: %w", link, err)
		}
	}
	if err := ddMakeDirLink(target, link); err != nil {
		return fmt.Errorf("the link %s to %s could not be made: %w", link, target, err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&(fs.ModeSymlink|fs.ModeIrregular) == 0 {
		return fmt.Errorf("no link stands at %s: %v", link, err)
	}
	if !ddSame(link, target) {
		return fmt.Errorf("the link %s does not lead to %s", link, target)
	}
	return nil
}

// ddDirLink is ddDirLinkTo, failing the test where it fails.
func ddDirLink(t *testing.T, target, link string) {
	t.Helper()
	if err := ddDirLinkTo(target, link); err != nil {
		t.Fatal(err)
	}
}

// ddWrite writes body at path.
func ddWrite(t *testing.T, path, body string) {
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// ddSame reports whether a and b name one directory.
func ddSame(a, b string) bool {
	fa, errA := os.Stat(a)
	fb, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(fa, fb)
}

// ddAccepted runs bridge restore --yes over i and requires exit 0, the
// completion line, the captured bytes at the live config, and the captured
// library in i's data dir, which that config, loaded again here, selects.
func ddAccepted(t *testing.T, i *ddInstall) {
	t.Helper()
	ddTargets(t, i)
	code, out, errOut := runRestoreYes(t, i.cfg, i.snap)
	if code != 0 || !strings.Contains(out, "Restore complete. Start the bridge service.") {
		t.Fatalf("bridge restore = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
	}
	if got := readFileT(t, i.cfg); !bytes.Equal(got, i.captured) {
		t.Errorf("the live config after the restore:\n%s\nwant the captured bytes:\n%s", got, i.captured)
	}
	cfg, err := config.Load(i.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !ddSame(cfg.DataDir, i.d1) {
		t.Fatalf("the restored config selects the data dir %s, want %s", cfg.DataDir, i.d1)
	}
	store, err := manifest.OpenStore(manifest.DefaultDBPath(cfg.DataDir))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	for p, want := range map[string]bool{ddCapturedTrack: true, ddLiveTrack: false} {
		if tr, err := store.GetTrack(context.Background(), p); err != nil || (tr != nil) != want {
			t.Errorf("%s in the library the restored config selects: present %v (%v), want %v", p, tr != nil, err, want)
		}
	}
}

// ddBaseline is what a refused restore of i leaves as it found it: the trees
// of the locked data dir and of d2 (by its absence where it was not there),
// and the live config's bytes.
type ddBaseline struct {
	i              *ddInstall
	d2             string
	d1Tree, d2Tree []string
	d2Gone         bool
	cfg            []byte
}

// ddArm gives i's data dir what a refused restore must keep (distinctive -wal
// and -shm, an armed install marker a database's restore records in) and every
// lock file the admission makes (the data dir's, the store's, the marker's,
// the backups folder's, the config's by its target), then reads the baseline.
func ddArm(t *testing.T, i *ddInstall, d2 string) ddBaseline {
	t.Helper()
	ddTargets(t, i)
	for _, name := range []string{"bridge.db-wal", "bridge.db-shm"} {
		if err := os.WriteFile(filepath.Join(i.d1, name), []byte("live "+name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := updater.SaveState(i.d1, updater.State{Status: "installing", TargetVersion: version.ServerVersion,
		PreviousVersion: "0.0.0-previous", SwapStarted: true, AttemptedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	target, err := filepath.EvalSymlinks(i.cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(i.d1, serveLockFileName), manifest.StoreOpenLockPath(manifest.DefaultDBPath(i.d1)),
		filepath.Join(i.d1, "update-state.lock"), filepath.Join(filepath.Dir(i.snap), backup.LockFileName),
		filepath.Join(filepath.Dir(target), "."+filepath.Base(target)+".lock")} {
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, err = os.Lstat(d2)
	return ddBaseline{i: i, d2: d2, d1Tree: treeOf(t, i.d1), d2Tree: treeOf(t, d2), d2Gone: errors.Is(err, fs.ErrNotExist), cfg: readFileT(t, i.cfg)}
}

// ddChanged names each entry of two treeOf listings that one of them alone holds.
func ddChanged(a, b []string) (out []string) {
	for _, e := range slices.Concat(a, b) {
		if !slices.Contains(a, e) || !slices.Contains(b, e) {
			out = append(out, strings.SplitN(e, " ", 2)[0])
		}
	}
	return out
}

// require fails the test for each change a refused restore made since the
// baseline was read, asked when (after its answer, once a late lookup ended).
func (b ddBaseline) require(t *testing.T, when string) {
	t.Helper()
	if got := treeOf(t, b.i.d1); !slices.Equal(got, b.d1Tree) {
		t.Errorf("%s, the locked data dir %s changed: %v", when, b.i.d1, ddChanged(got, b.d1Tree))
	}
	if got := treeOf(t, b.d2); !slices.Equal(got, b.d2Tree) {
		t.Errorf("%s, the other data dir %s changed: %v", when, b.d2, ddChanged(got, b.d2Tree))
	}
	if _, err := os.Lstat(b.d2); b.d2Gone && !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s, the other data dir %s, not there before, is there: %v", when, b.d2, err)
	}
	if got := readFileT(t, b.i.cfg); !bytes.Equal(got, b.cfg) {
		t.Errorf("%s, the live config was written:\n%s", when, got)
	}
}

// ddRefused requires a refusal: exit 1 and no completion line, and stderr
// exactly want, or, where want is "", holding each of phrases.
func ddRefused(t *testing.T, code int, out, errOut, want string, phrases ...string) {
	t.Helper()
	if code != 1 || strings.Contains(out, "Restore complete") {
		t.Errorf("bridge restore = %d, want 1 and no completion\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
	}
	if want != "" && errOut != want {
		t.Errorf("stderr:\n%q\nwant:\n%q", errOut, want)
	}
	for _, p := range phrases {
		if !strings.Contains(errOut, p) {
			t.Errorf("stderr does not say %q:\n%s", p, errOut)
		}
	}
}

// ddAsk runs bridge restore over i without --yes, runs at once it asks for
// confirmation, then answers yes, its answer and code within 30 s; its
// cleanup stops the restore and joins it.
func ddAsk(t *testing.T, i *ddInstall, at func()) (int, string, string) {
	t.Helper()
	pr, pw := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	var stdout, stderr safeBuffer
	done, finished := make(chan int, 1), make(chan struct{})
	go func() {
		defer close(finished)
		done <- restoreCmd(ctx, []string{"--config", i.cfg, i.snap}, pr, &stdout, &stderr)
	}()
	drainLoopOnCleanup(t, func() { cancel(); _ = pw.Close() }, finished, "the restore ddAsk asked")
	waitForRestorePrompt(t, &stderr, done)
	at()
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	code, err := ddAnswer(pw, "yes\n", done, timer.C)
	if err != nil {
		t.Fatalf("ddAsk, within 30 s: %v\nstderr:\n%s", err, stderr.String())
	}
	return code, stdout.String(), stderr.String()
}

// ddAnswer writes answer for a restore that asks, then waits for its code until expired fires;
// the write runs beside the wait, and either end closes w and joins it, an unread answer an error.
func ddAnswer(w *io.PipeWriter, answer string, done <-chan int, expired <-chan time.Time) (int, error) {
	wrote := make(chan error, 1)
	go func() { _, err := io.WriteString(w, answer); wrote <- err }()
	select {
	case code := <-done:
		_ = w.CloseWithError(errors.New("the restore returned"))
		if err := <-wrote; err != nil {
			return code, fmt.Errorf("the restore returned %d without reading its answer: %w", code, err)
		}
		return code, nil
	case <-expired:
		_ = w.CloseWithError(errors.New("the restore's wait ended"))
		<-wrote
		return 0, errors.New("the restore did not answer before its wait ended")
	}
}

// TestDDAskBoundsItsAnswerByItsWait (B1167): ddAnswer returns within its
// wait, the pipe unread, whether the restore returned without reading its
// answer or neither reads nor returns, its wait's end a signal the case sends.
func TestDDAskBoundsItsAnswerByItsWait(t *testing.T) {
	for _, c := range []struct {
		name, want string
		returned   bool
	}{
		{"a restore that returned without reading it", "returned 1 without reading its answer", true},
		{"a restore that neither reads nor returns", "did not answer before its wait ended", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			pr, pw := io.Pipe()
			done, expired := make(chan int, 1), make(chan time.Time, 1)
			if c.returned {
				done <- 1
			}
			got, exited := make(chan error, 1), make(chan struct{})
			go func() {
				defer close(exited)
				_, err := ddAnswer(pw, "yes\n", done, expired)
				got <- err
			}()
			drainLoopOnCleanup(t, func() { _ = pr.CloseWithError(errors.New("the case ended")) }, exited, "ddAnswer")
			if !c.returned {
				select {
				case err := <-got:
					t.Fatalf("ddAnswer answered before its wait ended, the restore neither reading nor returning: %v", err)
				case <-time.After(200 * time.Millisecond):
				}
				expired <- time.Now()
			}
			select {
			case err := <-got:
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("ddAnswer answered %v, want an error saying %q", err, c.want)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("ddAnswer did not return within 5 s: its write of the answer held it past its wait")
			}
		})
	}
}

// ddStalled runs bridge restore --yes over b's install with its lookup of the
// data dir parked as its worker begins, stops it where stop, and requires its
// refusal, saying want, while the lookup is still parked; the cleanup lets the
// lookup go, joins it and the command, and asks again for late writes. A
// restore that never looks the data dir up answers before the park, and fails.
func ddStalled(t *testing.T, b ddBaseline, stop bool, want string) {
	t.Helper()
	entered, release, ended, finished := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	var in, out sync.Once
	var same atomic.Int32
	t.Cleanup(backup.SetRestoreReadHookForTest(func(step, at string) {
		switch {
		case step != ddLookupStep:
		case at == "begin":
			in.Do(func() { close(entered) })
			<-release
		case at == "same":
			same.Add(1)
		case at == "end":
			out.Do(func() { close(ended) })
		}
	}))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	var stdout, stderr safeBuffer
	done := make(chan int, 1)
	go func() {
		defer close(finished)
		done <- restoreCmd(ctx, []string{"--config", b.i.cfg, "--yes", b.i.snap}, strings.NewReader(""), &stdout, &stderr)
	}()
	drainLoopOnCleanup(t, cancel, finished, "the restore whose lookup was parked")
	t.Cleanup(func() {
		close(release)
		joins := map[string]<-chan struct{}{"the command": finished}
		select {
		case <-entered:
			joins["the lookup"] = ended
		default:
		}
		for what, ch := range joins {
			select {
			case <-ch:
			case <-time.After(30 * time.Second):
				t.Errorf("%s did not end within 30 s of the lookup's release", what)
			}
		}
		if got := same.Load(); got != 1 {
			t.Errorf("the lookup let go found the locked data dir selected %d times, want once, late", got)
		}
		b.require(t, "once the lookup was let go")
	})
	select {
	case <-entered:
	case code := <-done:
		t.Fatalf("bridge restore answered %d before it looked up the data dir its snapshot's bridge.yaml selects\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	case <-time.After(30 * time.Second):
		t.Fatal("bridge restore never looked up the data dir its snapshot's bridge.yaml selects")
	}
	if stop {
		cancel()
	}
	var code int
	select {
	case code = <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("bridge restore did not answer within 20 s while its lookup was parked")
	}
	select {
	case <-ended:
		t.Error("the lookup ended before it was let go")
	default:
	}
	ddRefused(t, code, stdout.String(), stderr.String(), "", want, "nothing was restored")
	b.require(t, "with the lookup parked")
}

// TestRestoreEffectiveDataDir (backlog B1167): bridge restore restores only a
// snapshot whose bridge.yaml, installed at the live config's name in the
// restore's environment, selects the data dir it locked, by identity; any other,
// and a lookup that does not answer, is refused within its bound before the
// first write, the install marker's record included. Red on main, which
// installed it whatever it selected, through a link repointed while it asked.
func TestRestoreEffectiveDataDir(t *testing.T) {
	ddScrub(t)
	mismatch := func(t *testing.T, i *ddInstall, d2, snap string) {
		t.Helper()
		b := ddArm(t, i, d2)
		code, out, errOut := runRestoreYes(t, i.cfg, snap)
		ddRefused(t, code, out, errOut, fmt.Sprintf(ddMismatch, i.d1, d2))
		b.require(t, "after the refusal")
	}

	t.Run("an absolute D2 holding a database of its own", func(t *testing.T) {
		i := ddNew(t, "conf/bridge.yaml")
		d2 := filepath.Join(i.base, "d2")
		i.capture(t, i.yaml(ddDataDir(d2), "captured"), true, i.d1)
		ddOther(t, d2, true)
		mismatch(t, i, d2, i.snap)
	})
	t.Run("a relative D2 from the live config's name", func(t *testing.T) {
		i := ddNew(t, "conf/bridge.yaml")
		// A link at the name to a file a folder deeper: two folders, two answers.
		ddLink(t, filepath.Join(ddMkdir(t, filepath.Join(i.base, "real", "deeper")), "bridge.yaml"), i.cfg)
		i.capture(t, i.yaml("dataDir: d2rel\n", "captured"), true, i.d1)
		mismatch(t, i, filepath.Join(i.base, "conf", "d2rel"), i.snap)
	})
	t.Run("a missing D2 below a snapshot given by a relative name", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX: a quoted Windows path escapes its separators, which the restore's respelling of the snapshot's paths does not match")
		}
		i := ddNew(t, "conf/bridge.yaml")
		resolved, err := filepath.EvalSymlinks(ddMkdir(t, filepath.Dir(i.snap)))
		if err != nil {
			t.Fatal(err)
		}
		d2 := filepath.Join(resolved, filepath.Base(i.snap), "d2")
		i.capture(t, i.yaml(ddDataDir(d2), "captured"), true, i.d1)
		chdir(t, ddMkdir(t, filepath.Join(i.base, "work")))
		mismatch(t, i, d2, filepath.Join("..", "snaps", "backups", "snap"))
	})
	t.Run("an omitted dataDir beside a data dir elsewhere", func(t *testing.T) {
		i := ddNew(t, "conf/bridge.yaml")
		i.capture(t, i.yaml("", "captured"), true, i.d1)
		mismatch(t, i, filepath.Join(i.base, "conf", "data"), i.snap)
	})
	t.Run("an omitted dataDir beside the data dir it selects", func(t *testing.T) {
		i := ddNew(t, "bridge.yaml")
		i.capture(t, i.yaml("", "captured"), true, i.d1)
		ddAccepted(t, i)
	})
	t.Run("an override that selects the data dir for both configs", func(t *testing.T) {
		i := ddNew(t, "conf/bridge.yaml")
		a, b := filepath.Join(i.base, "alt-a"), filepath.Join(i.base, "alt-b")
		ddOther(t, a, false)
		ddOther(t, b, false)
		i.capture(t, i.yaml(ddDataDir(b), "captured"), true, a)
		chdir(t, ddMkdir(t, filepath.Join(i.base, "work", "deeper")))
		// Relative: the data dir from the config's folder, another from here.
		t.Setenv("BRIDGE_DATA_DIR", filepath.Join("..", "data"))
		before := [][]string{treeOf(t, a), treeOf(t, b)}
		ddAccepted(t, i)
		for k, dir := range []string{a, b} {
			if got := treeOf(t, dir); !slices.Equal(got, before[k]) {
				t.Errorf("the restore changed %s, which a config names: %v", dir, ddChanged(got, before[k]))
			}
		}
		_ = os.Unsetenv("BRIDGE_DATA_DIR")
		if cfg, err := config.Load(i.cfg); err != nil || cfg.DataDir != b {
			t.Errorf("without the override the restored config does not select the captured %s (%v)", b, err)
		}
	})
	t.Run("an empty override", func(t *testing.T) {
		i := ddNew(t, "conf/bridge.yaml")
		t.Setenv("BRIDGE_DATA_DIR", "")
		b := filepath.Join(i.base, "alt-b")
		ddOther(t, b, false)
		i.capture(t, i.yaml(ddDataDir(b), "captured"), true, i.d1)
		mismatch(t, i, b, i.snap)
	})
	t.Run("an override set while it asks", func(t *testing.T) {
		i := ddNew(t, "conf/bridge.yaml")
		d2 := filepath.Join(i.base, "d2")
		ddOther(t, d2, false)
		i.capture(t, i.yaml(ddDataDir(i.d1), "captured"), true, i.d1)
		b := ddArm(t, i, d2)
		t.Setenv("BRIDGE_DATA_DIR", "")
		code, out, errOut := ddAsk(t, i, func() {
			if err := os.Setenv("BRIDGE_DATA_DIR", d2); err != nil {
				t.Error(err)
			}
		})
		ddRefused(t, code, out, errOut, "Type 'yes' to continue: "+fmt.Sprintf(ddMismatch, i.d1, d2))
		b.require(t, "after the refusal")
	})
	t.Run("a link to the data dir repointed while it asks", func(t *testing.T) {
		i := ddNew(t, "conf/bridge.yaml")
		link, d2 := filepath.Join(i.base, "link"), filepath.Join(i.base, "d2")
		ddDirLink(t, i.d1, link)
		ddOther(t, d2, false)
		i.capture(t, i.yaml(ddDataDir(link), "captured"), true, link)
		b := ddArm(t, i, d2)
		code, out, errOut := ddAsk(t, i, func() { ddDirLink(t, d2, link) })
		ddRefused(t, code, out, errOut, "", "is no longer the directory this restore found there before its lock", "Nothing was restored")
		if strings.Contains(errOut, "the snapshot config selects") {
			t.Errorf("the refusal of a data dir moved while it asked names a snapshot's choice:\n%s", errOut)
		}
		b.require(t, "after the refusal")
	})
	for _, c := range []struct {
		name  string
		spell func(t *testing.T, i *ddInstall) string
	}{
		{"the data dir spelled as the live config spells it", func(t *testing.T, i *ddInstall) string { return i.d1 }},
		{"the data dir spelled relative with dots and a trailing separator", func(t *testing.T, i *ddInstall) string {
			return filepath.FromSlash("../conf/./../data/")
		}},
		{"the data dir reached through a link", func(t *testing.T, i *ddInstall) string {
			link := filepath.Join(i.base, "alias")
			ddDirLink(t, i.d1, link)
			return link
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			i := ddNew(t, "conf/bridge.yaml")
			i.capture(t, i.yaml(ddDataDir(c.spell(t, i)), "captured"), true, i.d1)
			ddAccepted(t, i)
		})
	}
	t.Run("the data dir spelled in another case", func(t *testing.T) {
		i := ddNew(t, "conf/bridge.yaml")
		// Where the volume tells case apart, a folder of its own stands there.
		variant := filepath.Join(i.base, "DATA")
		alias := ddSame(variant, i.d1)
		if !alias {
			ddOther(t, variant, false)
		}
		i.capture(t, i.yaml(ddDataDir(variant), "captured"), true, i.d1)
		if alias {
			ddAccepted(t, i)
			return
		}
		mismatch(t, i, variant, i.snap)
	})
	t.Run("a config without a database", func(t *testing.T) {
		i := ddNew(t, "conf/bridge.yaml")
		d2 := filepath.Join(i.base, "d2")
		i.capture(t, i.yaml(ddDataDir(d2), "captured"), false, i.d1)
		mismatch(t, i, d2, i.snap)
	})
	t.Run("a config without a database beside a player seal not completed", func(t *testing.T) {
		i := ddNew(t, "conf/bridge.yaml")
		d2 := filepath.Join(i.base, "d2")
		i.capture(t, i.yaml(ddDataDir(d2), "captured"), false, i.d1)
		ddWrite(t, filepath.Join(i.d1, "player-floor-discarded.json"), ddSeal)
		if _, err := os.Lstat(filepath.Join(i.d1, "player-initialized")); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("the seal's second record is there before the restore: %v", err)
		}
		mismatch(t, i, d2, i.snap)
	})
	t.Run("a snapshot in the data dir's backups folder beside a stale hold", func(t *testing.T) {
		i := ddNew(t, "conf/bridge.yaml")
		d2 := filepath.Join(i.base, "d2")
		i.capture(t, i.yaml(ddDataDir(d2), "captured"), true, i.d1)
		ddWrite(t, filepath.Join(i.d1, "player-floor-discarded.json"), ddSeal)
		snap := filepath.Join(ddMkdir(t, filepath.Join(i.d1, "backups")), "snap")
		if err := os.Rename(i.snap, snap); err != nil {
			t.Fatal(err)
		}
		i.snap = snap
		b := ddArm(t, i, d2)
		marker := writeHoldMarker(t, filepath.Dir(snap), backup.StuckCheck{Snapshot: "snap", Step: "its check", Since: time.Now().UTC()})
		if rrBusy(t, filepath.Dir(snap), backup.LockFileName) {
			t.Fatal("the hold's lock is held: its marker is no stale one")
		}
		code, out, errOut := runRestoreYes(t, i.cfg, i.snap)
		ddRefused(t, code, out, errOut, fmt.Sprintf(ddMismatch, i.d1, d2))
		if _, err := os.Lstat(marker); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the stale hold's marker outlived the restore's admission: %v", err)
		}
		b.require(t, "after the refusal")
	})
	for _, c := range []struct {
		name           string
		link, retarget bool
	}{
		{"a data dir whose path holds YAML's and the shell's characters", false, false},
		{"a link beside such a data dir, in its folder", true, false},
		{"a link beside such a data dir repointed while it asks", true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			i := ddNew(t, "conf/bridge.yaml")
			lit := ddMkdir(t, filepath.Join(i.base, map[bool]string{true: `lit 'q #$;&()`, false: "lit \"q' #$`;&|()"}[runtime.GOOS == "windows"]))
			if err := os.Rename(i.d1, filepath.Join(lit, "data")); err != nil {
				t.Fatal(err)
			}
			i.d1 = filepath.Join(lit, "data")
			spelled, d2 := i.d1, filepath.Join(lit, "d2 #'")
			if c.link {
				spelled = filepath.Join(lit, "alias #'")
				ddDirLink(t, i.d1, spelled)
			}
			i.capture(t, i.yaml(ddDataDir(spelled), "captured"), true, spelled)
			if sel, err := config.DataDirIn(i.captured, i.cfg); err != nil || sel != spelled {
				t.Fatalf("the captured config selects %q (%v), want %q as written", sel, err, spelled)
			}
			if !c.retarget {
				ddAccepted(t, i)
				return
			}
			ddOther(t, d2, false)
			b := ddArm(t, i, d2)
			code, out, errOut := ddAsk(t, i, func() { ddDirLink(t, d2, spelled) })
			ddRefused(t, code, out, errOut, "", "is no longer the directory this restore found there before its lock", "Nothing was restored")
			b.require(t, "after the refusal")
		})
	}
	const sentinel = "b1167-sentinel-c0ffee"
	for _, c := range []struct{ name, line string }{
		{"an empty config", ""},
		{"a dataDir that does not decode", "dataDir: *" + sentinel + "\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			i := ddNew(t, "conf/bridge.yaml")
			captured := ""
			if c.line != "" {
				captured = i.yaml(c.line, "captured")
				if err := yaml.Unmarshal([]byte(captured), &struct {
					DataDir string `yaml:"dataDir"`
				}{}); err == nil || !strings.Contains(err.Error(), sentinel) {
					t.Fatalf("the raw decoder's error does not quote the sentinel, so the row shows nothing: %v", err)
				}
			}
			i.capture(t, captured, true, i.d1)
			b := ddArm(t, i, filepath.Join(i.base, "d2"))
			code, out, errOut := runRestoreYes(t, i.cfg, i.snap)
			ddRefused(t, code, out, errOut, "", "bridge.yaml could not be read for the data directory it selects", "nothing was restored")
			if strings.Contains(errOut, sentinel) {
				t.Errorf("the refusal quotes the snapshot's config:\n%s", errOut)
			}
			b.require(t, "after the refusal")
		})
	}
	for _, c := range []struct {
		name, want string
		stop       bool
	}{
		{"a lookup that does not answer before a stop", "was stopped before it restored anything", true},
		{"a lookup that does not answer within its wait", "did not answer within", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			prev := verifyCmdLockWait
			t.Cleanup(func() { verifyCmdLockWait = prev })
			if !c.stop {
				verifyCmdLockWait = 50 * time.Millisecond
			}
			i := ddNew(t, "conf/bridge.yaml")
			i.capture(t, i.yaml(ddDataDir(i.d1), "captured"), true, i.d1)
			ddStalled(t, ddArm(t, i, filepath.Join(i.base, "d2")), c.stop, c.want)
		})
	}
}

// TestARestoreFixtureIgnoresInheritedSelectors (backlog B1167): selectors
// the test process inherits for another install, a disposable decoy here,
// reach neither the fixture's setup nor its restore nor its checks: the
// restore completes into the fixture's data dir, the decoy left as it was.
func TestARestoreFixtureIgnoresInheritedSelectors(t *testing.T) {
	decoy := t.TempDir()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	ddOther(t, filepath.Join(decoy, "data"), true)
	for k, v := range map[string]string{"BRIDGE_DATA_DIR": filepath.Join(decoy, "data"), "BRIDGE_TLS_CERT_PATH": filepath.Join(decoy, "tls.crt"),
		"BRIDGE_TLS_KEY_PATH": filepath.Join(decoy, "tls.key"), "BRIDGE_ADMIN_ADDRESS": ln.Addr().String()} {
		t.Setenv(k, v)
	}
	i := ddNew(t, "conf/bridge.yaml")
	i.capture(t, i.yaml(ddDataDir(i.d1), "captured"), true, i.d1)
	store, err := manifest.OpenStore(manifest.DefaultDBPath(i.d1))
	if err == nil {
		err = errors.Join(store.DeleteTrack(context.Background(), ddCapturedTrack), store.Close())
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{i.d1, filepath.Join(decoy, "data")} {
		store, err := manifest.OpenStore(manifest.DefaultDBPath(dir))
		if err != nil {
			t.Fatal(err)
		}
		tr, err := store.GetTrack(context.Background(), ddCapturedTrack)
		if err = errors.Join(err, store.Close()); err != nil || tr != nil {
			t.Fatalf("%s holds the captured track before the restore (%v): it would show nothing", dir, err)
		}
	}
	before := treeOf(t, decoy)
	ddAccepted(t, i)
	if got := treeOf(t, decoy); !slices.Equal(got, before) {
		t.Errorf("the restore changed the decoy %s: %v", decoy, ddChanged(got, before))
	}
}

// TestTheFixturesLinksCheckTheirOwnPrerequisites (backlog B1167): a directory
// link the fixtures make, in its target's folder or another, replaces only a
// link and is a link leading to its target; a config's file link must be one.
func TestTheFixturesLinksCheckTheirOwnPrerequisites(t *testing.T) {
	dir := t.TempDir()
	target, other, link := ddMkdir(t, filepath.Join(dir, "target")), ddMkdir(t, filepath.Join(dir, "other")), filepath.Join(dir, "link")
	ddDirLink(t, target, link)
	ddDirLink(t, other, link)
	if !ddSame(link, other) {
		t.Fatalf("%s was not repointed at %s", link, other)
	}
	failed := errors.New("b1167 injected failure")
	mk, rm := ddMakeDirLink, ddRemoveLink
	t.Cleanup(func() { ddMakeDirLink, ddRemoveLink, ddMakeLink = mk, rm, os.Symlink })
	for _, c := range []struct {
		name, at, want string
		mk             func(target, link string) error
		rm             func(string) error
	}{
		{"a removal that fails", "link", "could not be removed", mk, func(string) error { return failed }},
		{"a creation that fails", "fails", "could not be made", func(string, string) error { return failed }, rm},
		{"a creation that makes no link", "nolink", "no link stands at", func(_, l string) error { return os.Mkdir(l, 0o755) }, rm},
		{"a link to another directory", "wrong", "does not lead to", func(_, l string) error { return mk(other, l) }, rm},
	} {
		ddMakeDirLink, ddRemoveLink = c.mk, c.rm
		if err := ddDirLinkTo(target, filepath.Join(dir, c.at)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want an error saying %q", c.name, err, c.want)
		}
	}
	ddMakeLink = func(string, string) error { return nil }
	cfg := filepath.Join(ddMkdir(t, filepath.Join(dir, "real")), "bridge.yaml")
	if err := ddFileLink(cfg, filepath.Join(dir, "bridge.yaml")); err == nil || errors.Is(err, errNoFileLink) {
		t.Errorf("a config link that was never made passed: %v", err)
	}
}
