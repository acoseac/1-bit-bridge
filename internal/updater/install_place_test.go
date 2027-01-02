//go:build !windows

package updater

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// The folder an install downloads and unpacks in: where it is made, what
// stays beside it, and that it is gone once the install ends.

// placedInstall is a bridge at 0.1.0 whose program and whose data folder have
// a folder each, and a release server that offers 0.2.0.
type placedInstall struct {
	fix *installFixture
	// bin is the program's folder and data the data folder, with no link in
	// either's path; live is the program.
	bin, data, live string

	// at is the install's working folder, as the verifier found the new
	// program in it; mode is that folder's, and open what this process held
	// open below it then (openBelow).
	at   string
	mode os.FileMode
	open []string
	// verdict is the verifier's answer.
	verdict error
}

func newPlacedInstall(t *testing.T) *placedInstall {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p := &placedInstall{fix: newInstallFixture(t, "0.2.0"), bin: filepath.Join(home, "bin"), data: filepath.Join(home, "data")}
	for _, dir := range []string{p.bin, p.data} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	p.live = fakeBinary(t, p.bin, "bridge", "bridge-binary-0.1.0")
	return p
}

// ownedBy makes this test's process a root that finds uid as the owner of the
// data folder, and itself as the owner of everything else.
func (p *placedInstall) ownedBy(t *testing.T, uid int) {
	t.Helper()
	_, restore := fsutil.SimulateRootOwnersForTest(func(path string) (int, int) {
		if path == p.data {
			return uid, uid
		}
		return 0, 0
	})
	t.Cleanup(restore)
}

// opts are the options of a manual install whose verifier looks where it is.
func (p *placedInstall) opts() InstallOptions {
	return InstallOptions{DataDir: p.data, BinaryPath: p.live, Force: true,
		Verifier: func(_ context.Context, newBinary string) error {
			p.at = filepath.Dir(newBinary)
			if fi, err := os.Stat(p.at); err == nil {
				p.mode = fi.Mode().Perm()
			}
			p.open = openBelow(p.at)
			return p.verdict
		}}
}

// install runs Install with opts, in an Updater whose last check saw 0.2.0.
func (p *placedInstall) install(ctx context.Context, opts InstallOptions) error {
	upd := New(Options{RepoOverride: "fake/repo", Client: NewClient("fake/repo", time.Second).WithBaseURL(p.fix.server.URL)})
	upd.mu.Lock()
	upd.status.CurrentVersion = "0.1.0"
	upd.status.LatestVersion = p.fix.latestVersion
	upd.status.UpdateAvailable = true
	upd.mu.Unlock()
	_, err := upd.Install(ctx, opts)
	return err
}

// requireProgram asserts which version the program is.
func (p *placedInstall) requireProgram(t *testing.T, version string) {
	t.Helper()
	if got := readFile(t, p.live); got != "bridge-binary-"+version {
		t.Errorf("the program is %q, want %s", got, version)
	}
}

// workingFolders are the working folders of an install, of either name, in the
// program's folder and in the data folder. It fails no test, so that a handler
// may ask it.
func (p *placedInstall) workingFolders() []string {
	dirs := []string{p.bin, p.data}
	if p.bin == p.data {
		dirs = dirs[:1]
	}
	var found []string
	for _, dir := range dirs {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), scratchDirPrefix) || strings.HasPrefix(e.Name(), besideScratchPrefix) {
				found = append(found, filepath.Join(dir, e.Name()))
			}
		}
	}
	return found
}

// openBelow are the files below dir that this process holds open, on Linux,
// which lists them; elsewhere it answers none.
func openBelow(dir string) []string {
	if runtime.GOOS != "linux" {
		return nil
	}
	const fds = "/proc/self/fd"
	entries, _ := os.ReadDir(fds)
	var open []string
	for _, e := range entries {
		if path, err := os.Readlink(filepath.Join(fds, e.Name())); err == nil && strings.HasPrefix(path, dir+"/") {
			open = append(open, path)
		}
	}
	return open
}

// TestAnUpdateByRootWorksInAFolderThatIsRootsAlone: where root installs, the
// working folder is made in the data folder only where that is root's and
// nobody else may write to it, a link to it followed first, and beside the
// program otherwise. It is the update's own either way, and gone at its end.
func TestAnUpdateByRootWorksInAFolderThatIsRootsAlone(t *testing.T) {
	const service = 4242
	for _, tc := range []struct {
		name   string
		owner  int
		mode   os.FileMode
		linked bool // both folders, each by a link to it
		beside bool
	}{
		{"the data folder is another user's", service, 0o700, false, true},
		{"its group may write to it", 0, 0o770, false, true},
		{"everybody may write to it", 0, 0o777 | os.ModeSticky, false, true},
		{"a link leads to another user's", service, 0o700, true, true},
		{"a link leads to one its group may write to", 0, 0o770, true, true},
		{"it is root's own", 0, 0o700, false, false},
		{"it is root's own, and everybody may read it", 0, 0o755, false, false},
		{"a link leads to root's own", 0, 0o700, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPlacedInstall(t)
			if err := os.Chmod(p.data, tc.mode); err != nil {
				t.Fatal(err)
			}
			opts := p.opts()
			if tc.linked {
				link := func(dir string) string {
					if err := os.Symlink(dir, dir+"-link"); err != nil {
						t.Fatal(err)
					}
					return dir + "-link"
				}
				opts.DataDir = link(p.data)
				opts.BinaryPath = filepath.Join(link(p.bin), filepath.Base(p.live))
			}
			p.ownedBy(t, tc.owner)
			held := 0
			opts.holdAfterDownload = func(archivePath string) { held = len(openBelow(filepath.Dir(archivePath))) }

			if err := p.install(t.Context(), opts); err != nil {
				t.Fatalf("Install: %v", err)
			}
			p.requireProgram(t, "0.2.0")
			dir, prefix := p.data, scratchDirPrefix
			if tc.beside {
				dir, prefix = p.bin, besideScratchPrefix
			}
			if filepath.Dir(p.at) != dir || !strings.HasPrefix(filepath.Base(p.at), prefix) {
				t.Errorf("the update worked in %s, want a folder %s* in %s", p.at, prefix, dir)
			}
			if p.mode != 0o700 {
				t.Errorf("the update's folder was at %v, want 0700", p.mode)
			}
			if runtime.GOOS == "linux" && held == 0 {
				t.Error("the archive was not open once its checksum had matched")
			}
			if len(p.open) != 0 {
				t.Errorf("open as the verifier began: %q, want nothing", p.open)
			}
			if left := p.workingFolders(); len(left) != 0 {
				t.Errorf("left behind: %q", left)
			}
		})
	}
}

// TestAnUpdateThatIsNotRootsKeepsTheDataFolder: whoever else installs works in
// the data folder, whoever may write to it.
func TestAnUpdateThatIsNotRootsKeepsTheDataFolder(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("this test is of a process that is not root")
	}
	p := newPlacedInstall(t)
	if err := os.Chmod(p.data, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := p.install(t.Context(), p.opts()); err != nil {
		t.Fatalf("Install: %v", err)
	}
	p.requireProgram(t, "0.2.0")
	if filepath.Dir(p.at) != p.data || !strings.HasPrefix(filepath.Base(p.at), scratchDirPrefix) {
		t.Errorf("the update worked in %s, want a folder %s* in %s", p.at, scratchDirPrefix, p.data)
	}
	if left := p.workingFolders(); len(left) != 0 {
		t.Errorf("left behind: %q", left)
	}
}

// TestAnUpdateBesideTheProgramRemovesItsOwnFolderAlone: whatever an install
// that works beside the program ends with, its own folder is gone and every
// other one stays, however old and whatever its name: nothing shows that it was
// an update's. So it is in the data folder, and where the two are one folder.
func TestAnUpdateBesideTheProgramRemovesItsOwnFolderAlone(t *testing.T) {
	refused := errors.New("the verifier refuses it")
	for _, end := range []string{"installed", "refused", "cancelled"} {
		for _, oneFolder := range []bool{false, true} {
			name := end + ", the data folder apart"
			if oneFolder {
				name = end + ", the program in the data folder"
			}
			t.Run(name, func(t *testing.T) {
				p := newPlacedInstall(t)
				if oneFolder {
					p.live = fakeBinary(t, p.data, "bridge", "bridge-binary-0.1.0")
					p.bin = p.data
				}
				old := []string{
					mkScratch(t, p.bin, besideScratchPrefix+"x", scratchReapAge+time.Hour),
					mkScratch(t, p.bin, scratchDirPrefix+"x", scratchReapAge+time.Hour),
				}
				if !oneFolder {
					old = append(old, mkScratch(t, p.data, scratchDirPrefix+"x", scratchReapAge+time.Hour))
				}
				p.ownedBy(t, 4242)

				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var during []string // as the archive is downloaded
				hold := func(r *http.Request) {
					during = p.workingFolders()
					if end != "cancelled" {
						return
					}
					cancel()
					select {
					case <-r.Context().Done():
					case <-time.After(30 * time.Second):
					}
					// The client gave up: answer nothing.
					panic(http.ErrAbortHandler)
				}
				p.fix.archiveHold.Store(&hold)
				var want error
				version := "0.1.0"
				switch end {
				case "installed":
					version = "0.2.0"
				case "refused":
					p.verdict, want = refused, refused
				case "cancelled":
					want = context.Canceled
				}

				err := p.install(ctx, p.opts())
				// The handler is done with what it noted once the server is.
				p.fix.server.Close()
				if !errors.Is(err, want) {
					t.Fatalf("Install = %v, want %v", err, want)
				}
				p.requireProgram(t, version)
				if len(during) != len(old)+1 {
					t.Errorf("working folders during the download: %q, want the %d old ones and the update's", during, len(old))
				}
				if left := p.workingFolders(); len(left) != len(old) {
					t.Errorf("working folders once it ended: %q, want the old ones alone: %q", left, old)
				}
				for _, dir := range old {
					if got := readFile(t, filepath.Join(dir, "archive.tar.gz")); got != "payload" {
						t.Errorf("what %s held is %q, want it untouched", dir, got)
					}
				}
			})
		}
	}
}

// TestRootsOwnDataFolderIsSweptAsBefore: where root works in its own data
// folder, a folder an update left there is swept, and one beside the program is
// not.
func TestRootsOwnDataFolderIsSweptAsBefore(t *testing.T) {
	p := newPlacedInstall(t)
	swept := mkScratch(t, p.data, scratchDirPrefix+"x", scratchReapAge+time.Hour)
	kept := mkScratch(t, p.bin, besideScratchPrefix+"x", scratchReapAge+time.Hour)
	p.ownedBy(t, 0)
	if err := p.install(t.Context(), p.opts()); err != nil {
		t.Fatalf("Install: %v", err)
	}
	if left := p.workingFolders(); len(left) != 1 || left[0] != kept {
		t.Errorf("working folders left: %q, want %s alone, and %s swept", left, kept, swept)
	}
}

// TestAnUpdateWithNoFolderBesideTheProgramDownloadsNothing: where the working
// folder cannot be made beside the program, the install says so in a sentence
// and ends there: nothing is downloaded, and the data folder is no second
// choice. A folder that takes nothing at all is the preflight's refusal, as
// before, and one that stops taking anything just after it is the folder's.
func TestAnUpdateWithNoFolderBesideTheProgramDownloadsNothing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("no mode keeps root from making a folder")
	}
	for _, tc := range []struct {
		name  string
		first bool // the program's folder takes nothing from the start
		asked int32
	}{
		{"it never took anything", true, 0},
		{"it takes nothing once the preflight is done", false, 1}, // the release, which comes between
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPlacedInstall(t)
			p.ownedBy(t, 4242)
			shut := func() error { return os.Chmod(p.bin, 0o500) }
			remove := removeFunc
			t.Cleanup(func() {
				removeFunc = remove
				_ = os.Chmod(p.bin, 0o700) // for the test's own clean-up
			})
			want := "the update could not make its working folder beside the program, in " + p.bin + ": " +
				syscall.EACCES.Error() + "; nothing was downloaded or installed"
			if tc.first {
				want = ErrPathNotWritable.Error()
				if err := shut(); err != nil {
					t.Fatal(err)
				}
			} else {
				removeFunc = func(name string) error {
					if err := remove(name); err != nil {
						return err
					}
					return shut()
				}
			}

			err := p.install(t.Context(), p.opts())
			if err == nil || !strings.HasPrefix(err.Error(), want) {
				t.Errorf("Install = %v, want %q", err, want)
			}
			if got := p.fix.requests.Load(); got != tc.asked {
				t.Errorf("the release server was asked %d times, want %d", got, tc.asked)
			}
			p.requireProgram(t, "0.1.0")
			if left := p.workingFolders(); len(left) != 0 {
				t.Errorf("working folders: %q, want none", left)
			}
			if st, err := LoadState(p.data); err != nil || st != (State{}) {
				t.Errorf("the install marker is %+v (%v), want none", st, err)
			}
		})
	}
}

// TestAnArchiveThatDoesNotUnpackEndsTheInstall: nothing of it is asked whether
// it runs, the program stays, and the working folder is gone.
func TestAnArchiveThatDoesNotUnpackEndsTheInstall(t *testing.T) {
	p := newPlacedInstall(t)
	opts := p.opts()
	// A folder where the unpacked program belongs.
	opts.holdAfterDownload = func(archivePath string) {
		if err := os.Mkdir(filepath.Join(filepath.Dir(archivePath), "bridge"), 0o700); err != nil {
			t.Error(err)
		}
	}
	err := p.install(t.Context(), opts)
	if err == nil || !strings.HasPrefix(err.Error(), "extract: ") {
		t.Errorf("Install = %v, want it to end at the unpacking", err)
	}
	if p.at != "" {
		t.Errorf("the verifier was asked about %s", p.at)
	}
	p.requireProgram(t, "0.1.0")
	if left := p.workingFolders(); len(left) != 0 {
		t.Errorf("left behind: %q", left)
	}
}

// TestADownloadThatFailsLeavesItsArchiveClosed: its folder is removed next, and
// Windows removes no open file. Linux lists what this process holds open.
func TestADownloadThatFailsLeavesItsArchiveClosed(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only Linux lists what this process holds open")
	}
	const name = "bridge.tar.gz"
	for _, tc := range []struct {
		name   string
		answer http.HandlerFunc
		words  string
	}{
		{"there is none", http.NotFound, "archive fetch status 404"},
		{"it is another one", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("another")) }, "archive checksum mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("/"+name, tc.answer)
			mux.HandleFunc("/checksums.txt", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(strings.Repeat("0", 64) + "  " + name + "\n"))
			})
			srv := httptest.NewServer(mux)
			defer srv.Close()
			allowTestAssetHost(t, srv.URL)

			dir := t.TempDir()
			archive, err := downloadVerified(t.Context(), srv.Client(), srv.URL+"/"+name, name, srv.URL+"/checksums.txt", filepath.Join(dir, name))
			if err == nil || !strings.Contains(err.Error(), tc.words) || archive != nil {
				t.Errorf("downloadVerified = %v, %v; want no file and %q", archive, err, tc.words)
			}
			if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
				t.Errorf("the fixture never made the archive's file: %v", err)
			}
			if open := openBelow(dir); len(open) != 0 {
				t.Errorf("still open: %q", open)
			}
		})
	}
}

// TestTheInstallTakesTheArchiveItChecked: an install unpacks the archive whose
// checksum matched, whatever has its name by then, or nothing.
func TestTheInstallTakesTheArchiveItChecked(t *testing.T) {
	another := newInstallFixtureWith(t, "0.2.0", []byte("another program")).archiveBytes
	for name, change := range map[string]func(archivePath string) error{
		"another archive has its name": func(archivePath string) error {
			other := archivePath + ".new"
			if err := os.WriteFile(other, another, 0o600); err != nil {
				return err
			}
			return os.Rename(other, archivePath)
		},
		"nothing has its name": os.Remove,
	} {
		t.Run(name, func(t *testing.T) {
			p := newPlacedInstall(t)
			opts := p.opts()
			changed := errors.New("the hold never ran")
			opts.holdAfterDownload = func(archivePath string) { changed = change(archivePath) }
			if err := p.install(t.Context(), opts); err != nil {
				t.Fatalf("Install: %v", err)
			}
			if changed != nil {
				t.Fatal(changed)
			}
			p.requireProgram(t, "0.2.0")
		})
	}
}
