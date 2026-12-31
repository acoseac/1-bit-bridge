package upload

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// This file is what upload.stagingDir adds (backlog B1946): uploads prepared in
// a folder that may be on another disk than the library's, and the copy that
// brings each file of a commit into the library, which a rename cannot.

// WithStagingDir names the folder new sessions are staged in, which
// PrepareStaging has made. Empty stages them inside each library root.
func WithStagingDir(dir string) Option { return func(m *Manager) { m.stagingDir = dir } }

// WithSameVolume overrides the check of whether the staging folder and a
// library root share a disk (transcode.SameVolume).
func WithSameVolume(fn func(a, b string) (bool, error)) Option {
	return func(m *Manager) { m.oneVolume = fn }
}

// place is a folder that holds sessions of root: the root's own
// (StagingDirName) where inside is set, else its part of the staging folder.
type place struct {
	root, dir string
	inside    bool
}

// places lists the folders the sessions of roots can be in, and is the one
// list everything goes by: first each root's part of the staging folder, where
// new sessions go, then each root's own folder, which holds every session
// without the setting and those begun before it was set. A root's part is
// named by a hash of the root as configured, so a session's root is told by
// where the session lies, never by what its manifest says.
func (m *Manager) places(roots ...string) (out []place) {
	var own []place
	for _, root := range roots {
		if m.stagingDir != "" {
			key := sha256.Sum256([]byte(filepath.Clean(root)))
			out = append(out, place{root: root, dir: filepath.Join(m.stagingDir, hex.EncodeToString(key[:]))})
		}
		own = append(own, place{root: root, dir: filepath.Join(root, StagingDirName), inside: true})
	}
	return append(out, own...)
}

// PrepareStaging makes the folder upload.stagingDir names, where its last part
// alone is missing, and proves that a file can be written, synced, renamed and
// deleted in it. Serve calls it at a real start, once
// config.CheckUploadStagingDir has passed.
func PrepareStaging(dir string) error {
	if dir == "" {
		return nil
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	probe := filepath.Join(dir, ".probe-"+newID())
	return cmp.Or(atomicwrite.WriteBytesInExisting(probe, []byte("bridge"), ".probe-"), os.Remove(probe))
}

// logStaging says, once a start, which folder uploads are staged in, how many
// sessions still lie in the libraries' own folders, begun before the setting,
// and how many in the staging folder belong to no configured root: those are
// left as they are, since a root taken out by mistake comes back.
func (m *Manager) logStaging() {
	all, _ := fs.Glob(os.DirFS(m.stagingDir), "*/*/manifest.json")
	found := map[bool]int{}
	for _, p := range m.places(m.roots()...) {
		here, _ := fs.Glob(os.DirFS(p.dir), "*/manifest.json")
		found[p.inside] += len(here)
	}
	logger.Info("uploads are staged in the folder upload.stagingDir names", "dir", m.stagingDir,
		"sessionsInLibraries", found[true], "sessionsOfRemovedRoots", len(all)-found[false])
}

// hold takes a session for its commit, which waits for it, or for what removes
// it, an abandon or the sweep, which does not: they get nil while a commit
// runs, since with files to copy, or a library to count and other commits to
// wait for, that can take minutes. It answers what lets the session go. A second
// commit waits where each file takes an instant too: beside the first it would
// lose the session's records as that one ends, and report files that landed as
// failed. A receiver's (Receiver.Commit) is refused in place of waiting.
func (m *Manager) hold(sid string, wait bool) func() { return m.commits.take(sid, wait) }

// copyFile is the file a commit copies into. A test wraps it to fail or to
// hold a copy half way.
type copyFile interface {
	io.WriteCloser
	Sync() error
}

// Why a staged file is of no use to a commit, which then has its file start over.
var (
	errPartGone    = errors.New("its uploaded copy is gone, so it has to be sent again")
	errPartChanged = errors.New("its uploaded copy has changed, so it has to be sent again")
)

// stillThere asks for the library again, for one file of a commit, which asked
// when it began: that can be long ago, and a volume that went away since then
// leaves its mount point. What is written there would be read as what the
// library holds (backlog B776), and what had landed is not found there. The
// guard's own words name the library's folder, so these stand in for them.
func (m *Manager) stillThere(doc sessionDoc, paths ...string) error {
	if m.guard(paths) != nil {
		return errors.New("the library folder reads as a volume that is not mounted; try again once it is")
	}
	return doc.here("try again once it is mounted")
}

// startOver has a file whose staged bytes are of no use, for the reason why,
// begin again at its first byte, and answers that reason, or what kept it from
// doing so. The record is written anew and never removed, with the time of the
// file's last chunk: the sweep ages the session by it, and a file that starts
// over makes none younger. WriteChunk cuts what is left of the staged file.
//
// The library is asked for first. With its volume away no file that landed is
// found, and each of them would be sent again.
func (m *Manager) startOver(doc sessionDoc, fd fileDoc, st fileState, dest string, why error) error {
	if err := m.stillThere(doc, dest); err != nil {
		return err
	}
	b, err := json.Marshal(fileState{UpdatedAt: st.UpdatedAt})
	if err == nil {
		err = atomicwrite.WriteBytesInExisting(doc.path(fd.ID+".meta"), b, ".meta-")
	}
	return cmp.Or(err, why)
}

// copyIn copies the staged file part to the new file to, in a library root's
// own staging folder, and answers nil only for a copy whose bytes, as they were
// written, are what the session recorded, and which the disk took. Other bytes
// are errPartChanged. A file of that name that was there before is refused and
// stays; a copy that failed is removed. It asks for the library first.
func (m *Manager) copyIn(ctx context.Context, doc sessionDoc, part, to, dest string, want fileState) error {
	if err := m.stillThere(doc, to, dest); err != nil {
		return err
	}
	src, err := os.Open(part)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	dst, err := m.openCopy(to)
	if err != nil {
		return err
	}
	h := sha256.New()
	// One byte past the length tells a file that grew without reading it all.
	n, err := io.CopyBuffer(io.MultiWriter(dst, h), io.LimitReader(readerUntil{ctx, src}, want.Offset+1), make([]byte, 1<<20))
	if err == nil && (n != want.Offset || hex.EncodeToString(h.Sum(nil)) != want.SHA256) {
		err = errPartChanged
	} else if err == nil {
		err = dst.Sync()
	}
	// A network share can report a failed write as late as the close.
	if err = cmp.Or(err, dst.Close()); err != nil {
		_ = os.Remove(to)
	}
	return err
}

// pathless says why a file did not land, naming no path. A mount nested in the
// library is another disk than the root the file is staged in or copied to, and
// no rename crosses that, which Windows says in plain words of its own.
func pathless(err error) string {
	if errors.Is(err, syscall.EXDEV) {
		return reasonOtherDisk
	}
	if link := (*os.LinkError)(nil); errors.As(err, &link) {
		return link.Op + ": " + link.Err.Error()
	}
	return fsutil.ErrorWithoutPath(err)
}
