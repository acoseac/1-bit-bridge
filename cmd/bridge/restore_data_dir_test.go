package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/backup"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/updater"
	"github.com/acoseac/1-bit-bridge/internal/version"
)

const (
	// ddCapturedTrack is seedRestorableInstall's track, the one the
	// snapshot holds.
	ddCapturedTrack = "Artist/Album/Song.flac"
	// ddLiveTrack is the track the live library gains once the snapshot is
	// taken, so a database tells the live library from the captured one.
	ddLiveTrack = "Live/After/Capture.flac"
	// ddLookupStep is the restore's lookup of the data directory its
	// snapshot's bridge.yaml selects, as the restore's read hook names it.
	ddLookupStep = "look up bridge.yaml's data directory"
	// ddMismatch is the refusal of a snapshot whose bridge.yaml selects
	// another data directory than the one the restore locked.
	ddMismatch = "restore: the locked data directory is %q, but the snapshot config selects %q. Nothing was restored. Keep the bridge stopped and retry with a snapshot whose config selects the locked directory.\n"
)

// ddInstall is an install bridge restore runs over in
// TestRestoreEffectiveDataDir: seedRestorableInstall's, whose data dir d1 is
// base/data and holds its track, a live config at cfg, and a snapshot outside
// the data dir at snap whose bridge.yaml holds captured.
type ddInstall struct {
	base, cfg, d1, snap string
	captured            []byte
}

// ddNew is seedRestorableInstall's install, its admin port ephemeral, with
// its live config to be written at base/cfgAt.
func ddNew(t *testing.T, cfgAt string) *ddInstall {
	t.Helper()
	cfg0, d1, _ := seedRestorableInstall(t, "127.0.0.1:0")
	base := filepath.Dir(cfg0)
	cfg := filepath.Join(base, filepath.FromSlash(cfgAt))
	if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
		t.Fatal(err)
	}
	return &ddInstall{base: base, cfg: cfg, d1: d1, snap: filepath.Join(base, "snaps", "backups", "snap")}
}

// yaml is a config of i's library whose dataDir line is line ("" leaves the
// key out) and whose last line is the comment note.
func (i *ddInstall) yaml(line, note string) string {
	return fmt.Sprintf("libraryRoots:\n  - %s\n%slistenAddress: 127.0.0.1:0\nadminAddress: 127.0.0.1:0\ndisableHttp3: true\nmdns:\n    enabled: false\n# %s\n",
		filepath.Join(i.base, "Music"), line, note)
}

// capture writes captured at the live config and snapshots it, with the
// library database where withDB, outside the data dir, the snapshot moved to
// snap; then the live library gains ddLiveTrack and the live config is
// written again, selecting live.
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
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir, i.snap); err != nil {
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
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(i.cfg, []byte(i.yaml("dataDir: "+live+"\n", "live")), 0o600); err != nil {
		t.Fatal(err)
	}
}

// ddOther makes d2 a data directory of another install: a file of its own,
// and a library database of its own where withDB, closed.
func ddOther(t *testing.T, d2 string, withDB bool) {
	t.Helper()
	if err := os.MkdirAll(d2, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d2, "unrelated.txt"), []byte("another install's file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !withDB {
		return
	}
	store, err := manifest.OpenStore(manifest.DefaultDBPath(d2))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
}

// ddSame reports whether a and b name one directory.
func ddSame(a, b string) bool {
	fa, errA := os.Stat(a)
	fb, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(fa, fb)
}

// ddAccepted requires a restore of i that went through: exit 0, the
// completion line, the captured bytes at the live config, and the captured
// library, not the live one, in the data dir the live config selects when it
// is loaded again in the restore's environment, which is i's data dir.
func ddAccepted(t *testing.T, i *ddInstall, code int, out, errOut string) {
	t.Helper()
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
		t.Errorf("the restored config selects the data dir %s, want %s", cfg.DataDir, i.d1)
	}
	store, err := manifest.OpenStore(manifest.DefaultDBPath(cfg.DataDir))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	for _, c := range []struct {
		path string
		want bool
	}{{ddCapturedTrack, true}, {ddLiveTrack, false}} {
		if tr, err := store.GetTrack(context.Background(), c.path); err != nil || (tr != nil) != c.want {
			t.Errorf("%s in the library the restored config selects: present %v (%v), want %v", c.path, tr != nil, err, c.want)
		}
	}
}

// ddBaseline is what a refused restore of i leaves as it found it: the trees
// of the data dir it locked and of the other one, d2 (by its absence where it
// was not there), and the live config's bytes.
type ddBaseline struct {
	i              *ddInstall
	d2             string
	d1Tree, d2Tree []string
	d2Gone         bool
	cfg            []byte
}

// ddArm gives i's data dir what a refused restore must keep as it is (the
// live database's -wal and -shm, distinctive, and an armed install marker a
// restore of the database records in) and every lock file the restore's
// admission makes (the data dir's, the store's and the marker's there, the
// backups folder's beside the snapshot, the config's beside its resolved
// target), and reads the baseline, d2 as its case left it.
func ddArm(t *testing.T, i *ddInstall, d2 string) ddBaseline {
	t.Helper()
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
		f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
	}
	_, err = os.Lstat(d2)
	return ddBaseline{i: i, d2: d2, d1Tree: treeOf(t, i.d1), d2Tree: treeOf(t, d2), d2Gone: errors.Is(err, fs.ErrNotExist), cfg: readFileT(t, i.cfg)}
}

// ddChanged names each entry of a treeOf listing that differs from want's.
func ddChanged(got, want []string) []string {
	var out []string
	for _, e := range got {
		if !slices.Contains(want, e) {
			out = append(out, "+"+strings.SplitN(e, " ", 2)[0])
		}
	}
	for _, e := range want {
		if !slices.Contains(got, e) {
			out = append(out, "-"+strings.SplitN(e, " ", 2)[0])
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
// confirmation, then answers yes.
func ddAsk(t *testing.T, i *ddInstall, at func()) (int, string, string) {
	t.Helper()
	pr, pw := io.Pipe()
	t.Cleanup(func() { _ = pw.Close() })
	var stdout, stderr safeBuffer
	done := make(chan int, 1)
	go func() {
		done <- restoreCmd(context.Background(), []string{"--config", i.cfg, i.snap}, pr, &stdout, &stderr)
	}()
	waitForRestorePrompt(t, &stderr, done)
	at()
	if _, err := pw.Write([]byte("yes\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		return code, stdout.String(), stderr.String()
	case <-time.After(30 * time.Second):
		t.Fatal("the restore never answered")
		return 0, "", ""
	}
}

// ddJoin waits for ch, closed once what ends.
func ddJoin(t *testing.T, what string, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(30 * time.Second):
		t.Errorf("%s did not end within 30 s of the lookup's release", what)
	}
}

// ddStalled runs bridge restore --yes over b's install with its lookup of the
// data dir parked as its worker begins, stops the command where stop, and
// requires its refusal, saying want, while the lookup is still parked; its
// cleanup lets the lookup go, joins it and the command, and asks again for
// writes made late. A restore that never looks the data dir up answers
// before the park, and fails.
func ddStalled(t *testing.T, b ddBaseline, stop bool, want string) {
	t.Helper()
	entered, release, ended, finished := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	var in, out sync.Once
	t.Cleanup(backup.SetRestoreReadHookForTest(func(step, at string) {
		switch {
		case step != ddLookupStep:
		case at == "begin":
			in.Do(func() { close(entered) })
			<-release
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
	t.Cleanup(func() {
		close(release)
		ddJoin(t, "the command", finished)
		select {
		case <-entered:
			ddJoin(t, "the lookup", ended)
		default:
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
// restore's environment, selects the data dir the restore locked, compared by
// identity; any other is refused before the restore's first write, the install
// marker's record included, both data dirs and the live config as they were,
// and a lookup that does not answer is refused within its bound. Red on main,
// which installed the snapshot's bridge.yaml whatever data dir it selected,
// and wrote through a link repointed while it asked.
func TestRestoreEffectiveDataDir(t *testing.T) {
	t.Setenv("BRIDGE_DATA_DIR", "")
	if err := os.Unsetenv("BRIDGE_DATA_DIR"); err != nil {
		t.Fatal(err)
	}
	mismatch := func(t *testing.T, i *ddInstall, d2, snap string) {
		t.Helper()
		b := ddArm(t, i, d2)
		code, out, errOut := runRestoreYes(t, i.cfg, snap)
		ddRefused(t, code, out, errOut, fmt.Sprintf(ddMismatch, i.d1, d2))
		b.require(t, "after the refusal")
	}
	accept := func(t *testing.T, i *ddInstall) {
		t.Helper()
		code, out, errOut := runRestoreYes(t, i.cfg, i.snap)
		ddAccepted(t, i, code, out, errOut)
	}

	t.Run("an absolute D2 holding a database of its own", func(t *testing.T) {
		i := ddNew(t, "conf/bridge.yaml")
		d2 := filepath.Join(i.base, "d2")
		i.capture(t, i.yaml("dataDir: "+d2+"\n", "captured"), true, i.d1)
		ddOther(t, d2, true)
		mismatch(t, i, d2, i.snap)
	})
	t.Run("a relative D2 from the live config's name", func(t *testing.T) {
		i := ddNew(t, "conf/bridge.yaml")
		// The name a link to a file a folder deeper elsewhere, where a link
		// can be made: the name's folder and the file's give two answers.
		file := filepath.Join(i.base, "real", "deeper", "bridge.yaml")
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(file, i.cfg); err != nil && runtime.GOOS != "windows" {
			t.Fatal(err)
		}
		i.capture(t, i.yaml("dataDir: d2rel\n", "captured"), true, i.d1)
		mismatch(t, i, filepath.Join(i.base, "conf", "d2rel"), i.snap)
	})
	t.Run("a missing D2 below a snapshot given by a relative name", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX: a quoted Windows path escapes its separators, which the restore's respelling of the snapshot's paths does not match")
		}
		i := ddNew(t, "conf/bridge.yaml")
		backups := filepath.Dir(i.snap)
		if err := os.MkdirAll(backups, 0o755); err != nil {
			t.Fatal(err)
		}
		resolved, err := filepath.EvalSymlinks(backups)
		if err != nil {
			t.Fatal(err)
		}
		d2 := filepath.Join(resolved, filepath.Base(i.snap), "d2")
		i.capture(t, i.yaml("dataDir: "+d2+"\n", "captured"), true, i.d1)
		work := filepath.Join(i.base, "work")
		if err := os.MkdirAll(work, 0o755); err != nil {
			t.Fatal(err)
		}
		chdir(t, work)
		rel, err := filepath.Rel(work, i.snap)
		if err != nil {
			t.Fatal(err)
		}
		mismatch(t, i, d2, rel)
	})
	t.Run("an omitted dataDir beside a data dir elsewhere", func(t *testing.T) {
		i := ddNew(t, "conf/bridge.yaml")
		i.capture(t, i.yaml("", "captured"), true, i.d1)
		mismatch(t, i, filepath.Join(i.base, "conf", "data"), i.snap)
	})
	t.Run("an omitted dataDir beside the data dir it selects", func(t *testing.T) {
		i := ddNew(t, "bridge.yaml")
		i.capture(t, i.yaml("", "captured"), true, i.d1)
		accept(t, i)
	})
	t.Run("an override that selects the data dir for both configs", func(t *testing.T) {
		i := ddNew(t, "conf/bridge.yaml")
		a, b := filepath.Join(i.base, "alt-a"), filepath.Join(i.base, "alt-b")
		ddOther(t, a, false)
		ddOther(t, b, false)
		i.capture(t, i.yaml("dataDir: "+b+"\n", "captured"), true, a)
		work := filepath.Join(i.base, "work", "deeper")
		if err := os.MkdirAll(work, 0o755); err != nil {
			t.Fatal(err)
		}
		chdir(t, work)
		// Relative: against the config's folder it is the data dir, against
		// the working directory another folder.
		t.Setenv("BRIDGE_DATA_DIR", filepath.Join("..", "data"))
		before := [][]string{treeOf(t, a), treeOf(t, b)}
		accept(t, i)
		for k, dir := range []string{a, b} {
			if got := treeOf(t, dir); !slices.Equal(got, before[k]) {
				t.Errorf("the restore changed %s, which a config names: %v", dir, ddChanged(got, before[k]))
			}
		}
		if err := os.Unsetenv("BRIDGE_DATA_DIR"); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.Load(i.cfg)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.DataDir != b {
			t.Errorf("without the override the restored config selects %s, want the captured %s", cfg.DataDir, b)
		}
	})
	t.Run("an empty override", func(t *testing.T) {
		t.Setenv("BRIDGE_DATA_DIR", "")
		i := ddNew(t, "conf/bridge.yaml")
		b := filepath.Join(i.base, "alt-b")
		ddOther(t, b, false)
		i.capture(t, i.yaml("dataDir: "+b+"\n", "captured"), true, i.d1)
		mismatch(t, i, b, i.snap)
	})
	t.Run("an override set while it asks", func(t *testing.T) {
		i := ddNew(t, "conf/bridge.yaml")
		d2 := filepath.Join(i.base, "d2")
		ddOther(t, d2, false)
		i.capture(t, i.yaml("dataDir: "+i.d1+"\n", "captured"), true, i.d1)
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
		linkCacheDirOrSkip(t, i.d1, link)
		ddOther(t, d2, false)
		i.capture(t, i.yaml("dataDir: "+link+"\n", "captured"), true, link)
		b := ddArm(t, i, d2)
		code, out, errOut := ddAsk(t, i, func() {
			if err := os.Remove(link); err != nil {
				t.Fatal(err)
			}
			linkCacheDirOrSkip(t, d2, link)
		})
		ddRefused(t, code, out, errOut, "", "is no longer the directory this restore locked", "Nothing was restored")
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
			linkCacheDirOrSkip(t, i.d1, link)
			return link
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			i := ddNew(t, "conf/bridge.yaml")
			i.capture(t, i.yaml("dataDir: "+c.spell(t, i)+"\n", "captured"), true, i.d1)
			accept(t, i)
		})
	}
	t.Run("the data dir spelled in another case", func(t *testing.T) {
		i := ddNew(t, "conf/bridge.yaml")
		// The fixture's volume says whether the spelling is the data dir's:
		// where it tells case apart, a folder of its own stands there.
		variant := filepath.Join(i.base, "DATA")
		alias := ddSame(variant, i.d1)
		if !alias {
			ddOther(t, variant, false)
		}
		i.capture(t, i.yaml("dataDir: "+variant+"\n", "captured"), true, i.d1)
		if alias {
			accept(t, i)
			return
		}
		mismatch(t, i, variant, i.snap)
	})
	t.Run("a config without a database", func(t *testing.T) {
		i := ddNew(t, "conf/bridge.yaml")
		d2 := filepath.Join(i.base, "d2")
		i.capture(t, i.yaml("dataDir: "+d2+"\n", "captured"), false, i.d1)
		mismatch(t, i, d2, i.snap)
	})
	const sentinel = "b1167-sentinel-c0ffee"
	for _, c := range []struct{ name, line string }{
		{"an empty config", ""},
		{"a dataDir that does not decode", "dataDir: [" + sentinel + "]\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			i := ddNew(t, "conf/bridge.yaml")
			captured := ""
			if c.line != "" {
				captured = i.yaml(c.line, "captured")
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
			d2 := filepath.Join(i.base, "d2")
			i.capture(t, i.yaml("dataDir: "+d2+"\n", "captured"), true, i.d1)
			ddStalled(t, ddArm(t, i, d2), c.stop, c.want)
		})
	}
}
