package updater

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
)

// archiveAndChecksumFor finds the goreleaser-conventional archive
// asset + checksums.txt asset for the host's GOOS/GOARCH within a
// Release.
//
// Naming convention (matches .goreleaser.yaml in this repo):
//
//	1-bit-bridge_<version>_macos_arm64.tar.gz   (darwin → "macos")
//	1-bit-bridge_<version>_linux_amd64.tar.gz
//	1-bit-bridge_<version>_windows_amd64.zip
//	checksums.txt
//
// Returns ErrNoMatchingAsset when nothing matches — the operator
// either downloaded a release missing assets for their platform, or
// goreleaser changed naming under us. The error mentions both the
// expected pattern and the assets the release actually published so
// the operator has enough to debug from the admin UI.
func archiveAndChecksumFor(rel *Release) (archive, checksums *ReleaseAsset, err error) {
	osName := runtime.GOOS
	if osName == "darwin" {
		osName = "macos" // goreleaser's archive name template
	}
	arch := runtime.GOARCH
	ext := ".tar.gz"
	if runtime.GOOS == "windows" {
		ext = ".zip"
	}
	suffix := "_" + osName + "_" + arch + ext

	for i := range rel.Assets {
		a := &rel.Assets[i]
		switch {
		case a.Name == "checksums.txt":
			checksums = a
		case strings.HasSuffix(a.Name, suffix):
			archive = a
		}
	}
	if archive == nil {
		names := make([]string, 0, len(rel.Assets))
		for _, a := range rel.Assets {
			names = append(names, a.Name)
		}
		return nil, nil, fmt.Errorf("%w: looking for *%s, release published %v",
			ErrNoMatchingAsset, suffix, names)
	}
	if checksums == nil {
		return nil, nil, fmt.Errorf("%w: release published the archive but no checksums.txt",
			ErrNoMatchingAsset)
	}
	return archive, checksums, nil
}

// ErrNoMatchingAsset means a release's assets don't include
// something the install path can use — different to "GitHub is
// down" or "checksum mismatch", and surfaced separately to the
// operator.
var ErrNoMatchingAsset = errors.New("no matching asset")

// maxArchiveDownloadBytes caps the release archive written to disk
// before its checksum is verified. The bridge archive is ~30 MiB; 1 GiB
// is generous headroom while bounding the damage from a hung CDN or a
// compromised release that streams endlessly — the checksum is only
// checked AFTER the full download, so without a bound the disk would
// fill before the mismatch is caught. Matches the extract-side ceiling
// in writeExecutable.
//
// A var (not a const) solely so tests can shrink it — same test-seam
// convention as renameFunc / commandContext elsewhere in the repo.
// Production code MUST NOT mutate it.
var maxArchiveDownloadBytes int64 = 1 << 30

// downloadVerified streams the archive into dst and verifies its
// SHA-256 matches the entry in checksums.txt. The two URLs are
// fetched in sequence on the same http.Client (TLS to github.com
// cached) so the checksum file is the immediate sibling of the
// asset, not a stale cache.
//
// Returns the archive it verified, still open and at its start, so that
// the bytes that were checked are the bytes that are unpacked
// (extractBridgeBinary), whatever dst names by then. The caller closes it,
// before it runs or removes anything in dst's folder: Windows renames and
// deletes no open file. On an error it is closed here.
func downloadVerified(ctx context.Context, hc *http.Client,
	archiveURL, archiveName, checksumsURL string,
	dst string,
) (*os.File, error) {
	// Both URLs come from the GitHub API JSON, so validate them against
	// the https + allowlist policy before either is requested — the
	// client's CheckRedirect guard only fires on a 3xx and would never
	// see a directly-hostile URL. Checked up front (not per-fetch) so a
	// bad archive URL can't be discovered only after the checksum
	// round trip.
	if err := validateAssetURL(archiveURL); err != nil {
		return nil, err
	}
	if err := validateAssetURL(checksumsURL); err != nil {
		return nil, err
	}

	// Fetch checksums.txt first so we know the expected hash before
	// committing disk to the archive download.
	expected, err := fetchChecksum(ctx, hc, checksumsURL, archiveName)
	if err != nil {
		return nil, fmt.Errorf("read checksum for %s: %w", archiveName, err)
	}

	out, err := os.Create(dst)
	if err != nil {
		return nil, fmt.Errorf("create archive dst: %w", err)
	}
	verified := false
	defer func() {
		if !verified {
			_ = out.Close()
		}
	}()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, archiveURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build archive request: %w", err)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch archive: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("archive fetch status %d", resp.StatusCode)
	}

	h := sha256.New()
	// Bound the write-to-disk. Read one byte past the cap so a legit
	// exactly-cap-sized archive isn't false-rejected; n > cap means the
	// source overran and we bail with an explicit error (before the
	// checksum compare, which would otherwise report a confusing generic
	// mismatch). The truncated dst is never committed — install swaps
	// only on a returned nil error.
	tee := io.TeeReader(io.LimitReader(resp.Body, maxArchiveDownloadBytes+1), h)
	n, err := io.Copy(out, tee)
	if err != nil {
		return nil, fmt.Errorf("write archive: %w", err)
	}
	if n > maxArchiveDownloadBytes {
		return nil, fmt.Errorf("archive exceeds size limit of %d bytes", maxArchiveDownloadBytes)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if got != expected {
		return nil, fmt.Errorf("archive checksum mismatch: got %s, want %s",
			got, expected)
	}
	if _, err := out.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("go back to the archive's start: %w", err)
	}
	verified = true
	return out, nil
}

// fetchChecksum pulls checksums.txt and returns the SHA-256 hex for
// the row that mentions archiveName. The goreleaser format is one
// "<sha256> <name>" line per artifact (sha256sum-style).
func fetchChecksum(ctx context.Context, hc *http.Client, url, archiveName string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("checksums fetch status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20)) // checksums.txt is tiny
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(body), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		// goreleaser writes "<hash>  <name>" (two spaces, but
		// strings.Fields handles any whitespace). Match by
		// basename so a checksums file using "./<name>" or
		// "binaries/<name>" prefixes still works.
		// `sha256sum -b` writes binary-mode lines as "<hash> *<name>";
		// the '*' is a mode marker, not part of the filename, and
		// path.Base keeps it. goreleaser doesn't emit that form, but a
		// hand-rolled or mirrored checksums.txt can, and the failure is
		// an opaque "no checksum entry for <archive>" that blocks the
		// update entirely.
		name := strings.TrimPrefix(path.Base(fields[1]), "*")
		if name == archiveName {
			return strings.ToLower(fields[0]), nil
		}
	}
	return "", fmt.Errorf("no checksum entry for %s", archiveName)
}

// extractBridgeBinary walks the verified archive and copies the
// "bridge" / "bridge.exe" binary into dst. Hardened against
// path-traversal (no ZipSlip / TarSlip): we ignore everything that
// isn't the bare binary name and refuse any entry whose name
// includes a directory separator pointing outside.
//
// archive is the open file downloadVerified returned, at its start. It is
// read through that file alone, never opened by its name again, and stays
// open: the caller closes it.
func extractBridgeBinary(archive *os.File, dst string) error {
	binaryName := "bridge"
	if runtime.GOOS == "windows" {
		binaryName = "bridge.exe"
	}
	if strings.HasSuffix(archive.Name(), ".zip") {
		return unpackZip(archive, binaryName, dst)
	}
	return unpackTarGz(archive, binaryName, dst)
}

// unpackTarGz copies the entry named binaryName of archive, an open tar.gz at
// its start, into dst.
func unpackTarGz(archive *os.File, binaryName, dst string) error {
	gz, err := gzip.NewReader(archive)
	if err != nil {
		return fmt.Errorf("gzip open: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("tar next: %w", err)
		}
		if !isBinaryEntry(hdr.Name, binaryName) {
			continue
		}
		// Only a regular file is a real binary. A tampered/malformed
		// archive could carry a symlink, directory, or device node
		// sharing the basename; feeding one to writeExecutable would
		// install a 0-byte or bogus binary. Skip and keep scanning.
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		return writeExecutable(dst, tr, hdr.Size)
	}
	return fmt.Errorf("archive %s: %s not found", filepath.Base(archive.Name()), binaryName)
}

// unpackZip is unpackTarGz for an open zip, which is read from its end: hence
// its size.
func unpackZip(archive *os.File, binaryName, dst string) error {
	info, err := archive.Stat()
	if err != nil {
		return fmt.Errorf("zip size: %w", err)
	}
	zr, err := zip.NewReader(archive, info.Size())
	if err != nil {
		return fmt.Errorf("zip open: %w", err)
	}
	for _, zf := range zr.File {
		if !isBinaryEntry(zf.Name, binaryName) {
			continue
		}
		// archive/zip has no Typeflag; the file mode is the equivalent
		// guard. A directory or symlink entry named like the binary must
		// not be extracted (see the tar path's tar.TypeReg check).
		if !zf.Mode().IsRegular() {
			continue
		}
		rc, err := zf.Open()
		if err != nil {
			return fmt.Errorf("zip entry open: %w", err)
		}
		defer rc.Close()
		return writeExecutable(dst, rc, int64(zf.UncompressedSize64))
	}
	return fmt.Errorf("archive %s: %s not found", filepath.Base(archive.Name()), binaryName)
}

// isBinaryEntry tolerates the few archive layouts goreleaser
// produces (bare basename, sometimes nested under a release
// directory) while rejecting traversal attempts.
func isBinaryEntry(entry, binaryName string) bool {
	// Reject traversal on the RAW entry. The prior post-Clean check
	// (`strings.Contains(path.Clean("/"+entry), "/..")`) was dead code —
	// path.Clean resolves ".." away, so the cleaned form can never
	// contain "/..". path.Base below is the load-bearing guard (a
	// basename is never ".." and can't contain a separator), but a raw
	// reject fails fast and documents the intent. goreleaser archive
	// names never contain "..", so this can't false-reject a real asset.
	if strings.Contains(entry, "..") {
		return false
	}
	// Normalise separators before path.Base. The `path` package only
	// knows '/', so a zip entry written with Windows separators
	// ("bridge_windows_amd64\bridge.exe") returns the whole string from
	// path.Base and never matches. The ZIP spec mandates '/', and
	// goreleaser complies — so our own archives are unaffected — but a
	// non-conforming producer would otherwise fail the update with
	// "bridge.exe not found". The '..' reject above still runs on the
	// RAW entry, so this can't be used to smuggle traversal.
	entry = strings.ReplaceAll(entry, `\`, "/")
	return path.Base(entry) == binaryName
}

// maxExtractedBinaryBytes caps the extracted binary written to disk. The
// bridge binary is ~30 MiB; 1 GiB is generous headroom while bounding a
// decompression-bomb / lying-header archive that declares a huge size. A
// declared size ABOVE this is rejected outright; a missing/zero declared
// size falls back to it as the LimitReader ceiling. Mirrors
// maxArchiveDownloadBytes (the compressed-download cap).
const maxExtractedBinaryBytes = 1 << 30

// writeExecutable copies up to size bytes from src into dst, sets
// the executable bit, and fsyncs. The size cap defends against a
// tampered archive header lying about its content length.
func writeExecutable(dst string, src io.Reader, size int64) error {
	// Reject a declared size beyond the ceiling BEFORE creating dst — a
	// malformed/hostile archive header (decompression bomb) declaring a
	// huge size must not drive an unbounded write, and even with a
	// declared-size guard below, io.LimitReader would otherwise stream up
	// to that declared size. >1 GiB is always abnormal for the ~30 MiB
	// bridge binary. Rejecting before OpenFile leaves no 0-byte dst.
	if size > maxExtractedBinaryBytes {
		return fmt.Errorf("declared binary size %d exceeds %d-byte ceiling", size, maxExtractedBinaryBytes)
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return fmt.Errorf("create extracted binary: %w", err)
	}
	defer out.Close()
	// LimitReader provides the size cap; the caller's checksum
	// already verified the archive bytes match, but a malformed
	// header in the archive itself shouldn't blow up disk.
	//
	// Track "declared size present" with a bool rather than reusing the
	// ceiling as a sentinel for "no declared size". Overloading it let a
	// tar/zip entry declaring EXACTLY the ceiling skip the truncation
	// check, so a truncated ceiling-declared payload would be silently
	// accepted.
	hasDeclaredSize := size > 0
	if !hasDeclaredSize {
		size = maxExtractedBinaryBytes // bridge binary is ~30 MiB
	}
	n, err := io.Copy(out, io.LimitReader(src, size))
	if err != nil {
		return fmt.Errorf("write extracted binary: %w", err)
	}
	if hasDeclaredSize && n != size {
		return fmt.Errorf("extracted binary size mismatch: got %d, want %d", n, size)
	}
	if err := out.Sync(); err != nil {
		return fmt.Errorf("sync extracted binary: %w", err)
	}
	return nil
}
