package updater

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// TestTheScratchDirIsInTheDataDirForAnybodyButRoot: on every platform, and on
// Windows for every process, an update that is not root's makes its working
// folder in the data folder, whoever may write there.
func TestTheScratchDirIsInTheDataDirForAnybodyButRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("this test is of a process that is not root")
	}
	data, bin := t.TempDir(), t.TempDir()
	if err := os.Chmod(data, 0o777); err != nil {
		t.Fatal(err)
	}
	scratch, err := makeScratch(InstallOptions{DataDir: data, BinaryPath: filepath.Join(bin, "bridge")})
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(scratch) != data || !strings.HasPrefix(filepath.Base(scratch), scratchDirPrefix) {
		t.Errorf("the working folder is %s, want %s* in %s", scratch, scratchDirPrefix, data)
	}
	cleanScratch(scratch)
	if _, err := os.Lstat(scratch); !os.IsNotExist(err) {
		t.Errorf("the working folder is still there: %v", err)
	}
}

// TestAWorkingFolderThatCannotBeMadeSaysWhy: in the data folder in today's
// words, and beside the program in a sentence that says the update changed
// nothing.
func TestAWorkingFolderThatCannotBeMadeSaysWhy(t *testing.T) {
	home := t.TempDir()
	taken := filepath.Join(home, "data")
	if err := os.WriteFile(taken, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	refused := func(what, dataDir string) {
		t.Helper()
		if dir, err := makeScratch(InstallOptions{DataDir: dataDir, BinaryPath: filepath.Join(home, "bridge")}); err == nil ||
			dir != "" || !strings.HasPrefix(err.Error(), "create scratch: ") {
			t.Errorf("makeScratch with %s = %q, %v; want no folder and why", what, dir, err)
		}
	}
	refused("a file where the data folder should be", taken)
	_, asBefore := fsutil.SimulateRootForTest(0, 0)
	refused("root, and a file where the data folder should be", taken)
	asBefore()
	if runtime.GOOS != "windows" && os.Geteuid() != 0 { // no mode of a folder keeps these two from making one in it
		shut := filepath.Join(home, "shut")
		if err := os.Mkdir(shut, 0o500); err != nil {
			t.Fatal(err)
		}
		refused("a data folder that takes nothing", shut)
	}

	gone := filepath.Join(home, "gone")
	dir, err := makeScratchBeside(filepath.Join(gone, "bridge"))
	if !errors.Is(err, fs.ErrNotExist) || dir != "" ||
		!strings.HasPrefix(err.Error(), "the update could not make its working folder beside the program, in "+gone+": ") ||
		!strings.HasSuffix(err.Error(), "; nothing was downloaded or installed") {
		t.Errorf("makeScratchBeside where the program's folder is gone = %q, %v; want no folder and the sentence", dir, err)
	}
}

// bridgeInTarGz is a tar.gz that holds body as its one entry, name.
func bridgeInTarGz(t *testing.T, name, body string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// bridgeInZip is bridgeInTarGz for a zip.
func bridgeInZip(t *testing.T, name, body string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestTheArchiveUnpackedIsTheOneThatWasChecked: for both kinds of archive, what
// downloadVerified checked is what extractBridgeBinary unpacks, with another
// archive at its path in between. Windows lets nothing take the name of a file
// that is open, and the unpacking is the same there.
func TestTheArchiveUnpackedIsTheOneThatWasChecked(t *testing.T) {
	binary := "bridge"
	if runtime.GOOS == "windows" {
		binary = "bridge.exe"
	}
	for _, tc := range []struct {
		name string
		pack func(t *testing.T, name, body string) []byte
	}{
		{"bridge.tar.gz", bridgeInTarGz},
		{"bridge.zip", bridgeInZip},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checked := tc.pack(t, binary, "the checked program")
			mux := http.NewServeMux()
			mux.HandleFunc("/"+tc.name, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(checked) })
			mux.HandleFunc("/checksums.txt", func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintf(w, "%x  %s\n", sha256.Sum256(checked), tc.name)
			})
			srv := httptest.NewServer(mux)
			defer srv.Close()
			allowTestAssetHost(t, srv.URL)

			dir := t.TempDir()
			path := filepath.Join(dir, tc.name)
			archive, err := downloadVerified(context.Background(), srv.Client(), srv.URL+"/"+tc.name, tc.name, srv.URL+"/checksums.txt", path)
			if err != nil {
				t.Fatal(err)
			}
			defer archive.Close()

			other := filepath.Join(dir, "another")
			if err := os.WriteFile(other, tc.pack(t, binary, "another program"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(other, path); err != nil && runtime.GOOS != "windows" {
				t.Fatal(err)
			}

			out := filepath.Join(dir, binary)
			if err := extractBridgeBinary(archive, out); err != nil {
				t.Fatal(err)
			}
			if got, err := os.ReadFile(out); err != nil || string(got) != "the checked program" {
				t.Errorf("unpacked %q (%v), want the checked program", got, err)
			}
			if err := archive.Close(); err != nil {
				t.Errorf("the archive was not left open for its caller to close: %v", err)
			}
		})
	}
}
