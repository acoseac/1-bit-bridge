//go:build linux

package directmedia

import (
	"errors"
	"os"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

// The state directory's trust (the plan's §4.4), judged on the descriptors
// it reads through, never on a path asked again: the way from the root is
// opened an element at a time, each as a directory without following a
// link; each element of the way must be neither the bridge's UID's nor
// writable by it, and the state directory and each file must be owned by
// one of the owners (root, signerUID), never the bridge's UID, and refuse
// its writes, asked of the kernel as an open would ask (faccessat2, W_OK,
// AT_EACCESS) on the entry's own descriptor. Of each element, link, then
// owner, then writable: the first refusal met is the one reported. A bridge
// that runs as root can prove nothing out of its own reach, so its state is
// untrusted (writable, at the way's first element).

const dirFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC

// fileFlags opens an entry as a file without following a link, and without
// waiting on a named pipe (fsutil.OpenAsFile's rule).
const fileFlags = unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC

// stateDir is the trusted state directory, held by its descriptor.
type stateDir struct{ fd int }

func (d *stateDir) close() { _ = unix.Close(d.fd) }

// openStateDir walks from the root to dir and judges every element.
func openStateDir(j judge, dir string) (*stateDir, *problem) {
	uid := j.trust.uid()
	if uid == 0 {
		return nil, trustProblem(ReasonWritable, ElementWay)
	}
	root := j.trust.root()
	rel, ok := below(root, dir)
	if !ok {
		return nil, trustProblem(ReasonStateDir, ElementDirectory)
	}
	parts := []string{}
	if rel != "" {
		parts = strings.Split(rel, "/")
	}
	element := func(i int) string {
		if i == len(parts) {
			return ElementDirectory
		}
		return ElementWay
	}
	fd, err := unix.Open(root, dirFlags, 0)
	if err != nil {
		// The root itself, which only a test's can be, is a link.
		if errors.Is(err, unix.ELOOP) {
			return nil, trustProblem(ReasonLink, element(0))
		}
		return nil, trustProblem(ReasonStateDir, element(0))
	}
	for i := 0; ; i++ {
		if p := j.check(fd, element(i), i == len(parts)); p != nil {
			_ = unix.Close(fd)
			return nil, p
		}
		if i == len(parts) {
			return &stateDir{fd: fd}, nil
		}
		next, err := unix.Openat(fd, parts[i], dirFlags, 0)
		if err != nil {
			p := refusalAt(fd, parts[i], err, element(i+1), true)
			_ = unix.Close(fd)
			return nil, p
		}
		_ = unix.Close(fd)
		fd = next
	}
}

// entry opens name in d as a regular file, judged as element.
func (d *stateDir) entry(j judge, name, element string) (*os.File, fileID, *problem) {
	fd, err := unix.Openat(d.fd, name, fileFlags, 0)
	if err != nil {
		return nil, fileID{}, refusalAt(d.fd, name, err, element, false)
	}
	if p := j.check(fd, element, true); p != nil {
		_ = unix.Close(fd)
		return nil, fileID{}, p
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG {
		_ = unix.Close(fd)
		return nil, fileID{}, &problem{kind: problemRead, reason: ReasonUnreadable}
	}
	id := fileID{
		dev: st.Dev, ino: st.Ino, size: st.Size,
		mtimeNs: st.Mtim.Nano(), ctimeNs: st.Ctim.Nano(),
	}
	return os.NewFile(uintptr(fd), name), id, nil
}

// check judges the element fd holds: owned by the bridge's UID, or, where
// owned is asked, by none of the owners, is owner; writable by it is
// writable.
func (j judge) check(fd int, element string, owned bool) *problem {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return trustProblem(ReasonStateDir, element)
	}
	uid := int(st.Uid)
	if uid == j.trust.uid() || (owned && !slices.Contains(j.owners, uid)) {
		return trustProblem(ReasonOwner, element)
	}
	if writable(fd) {
		return trustProblem(ReasonWritable, element)
	}
	return nil
}

// writable asks the kernel whether this process could open fd's entry for
// writing: a refusal (EACCES, EROFS, EPERM) is no, and any other answer
// fails closed.
func writable(fd int) bool {
	err := unix.Faccessat2(fd, "", unix.W_OK, unix.AT_EACCESS|unix.AT_EMPTY_PATH)
	if err == nil {
		return true
	}
	return !errors.Is(err, unix.EACCES) && !errors.Is(err, unix.EROFS) && !errors.Is(err, unix.EPERM)
}

// refusalAt is why name in fd did not open: a link is link; for a
// directory, anything else is state_dir; for a file, missing where it is not
// there, and unreadable otherwise (a socket, a device the open refused).
func refusalAt(fd int, name string, err error, element string, dir bool) *problem {
	var st unix.Stat_t
	if serr := unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW); serr == nil {
		if st.Mode&unix.S_IFMT == unix.S_IFLNK {
			return trustProblem(ReasonLink, element)
		}
	} else if errors.Is(serr, unix.ENOENT) && !dir {
		return &problem{kind: problemMissing, reason: ReasonMissing}
	}
	if dir {
		return trustProblem(ReasonStateDir, element)
	}
	if errors.Is(err, unix.ENOENT) {
		return &problem{kind: problemMissing, reason: ReasonMissing}
	}
	return &problem{kind: problemRead, reason: ReasonUnreadable}
}

// below is dir relative to root, slash-separated, "" for root itself; ok is
// false where dir is not root or below it.
func below(root, dir string) (string, bool) {
	if dir == root {
		return "", true
	}
	prefix := root
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	if !strings.HasPrefix(dir, prefix) || len(dir) == len(prefix) {
		return "", false
	}
	rel := dir[len(prefix):]
	for _, part := range strings.Split(rel, "/") {
		if part == "" || part == "." || part == ".." {
			return "", false
		}
	}
	return rel, true
}
