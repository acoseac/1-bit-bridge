//go:build linux

package directmedia

import (
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// The state directory's trust (the plan's §4.4), judged on the descriptors
// it reads through, never on a path asked again: every element is opened as
// a path alone (O_PATH|O_NOFOLLOW), so neither the way's directories nor a
// file need be readable to be judged, and a link at an element is opened as
// the link itself; each element of the way must be neither the bridge's UID's
// nor writable by it, and the state directory and each file must be owned by
// one of the owners (root, signerUID), never the bridge's UID, and refuse its
// writes, asked of the kernel as an open would ask (faccessat2, W_OK,
// AT_EACCESS, AT_EMPTY_PATH) on the element's own descriptor. Of each
// element, link, then owner, then writable: the first refusal met is the one
// reported, and a file whose descriptor cannot be had or stat'ed is refused
// too (uninspectable), its trust unjudged. A file that passes is read through
// that same inode, never opened by its name again. A bridge that runs as root can prove nothing out of its
// own reach, so its state is untrusted (writable, at the way's first element).

// pathFlags opens an element as a path alone, a link at it as the link.
const pathFlags = unix.O_PATH | unix.O_NOFOLLOW | unix.O_CLOEXEC

// readFlags reopens a judged file for reading, never waiting on a pipe; no
// O_NOFOLLOW, which refuses /proc's magic link to the descriptor.
const readFlags = unix.O_RDONLY | unix.O_NONBLOCK | unix.O_CLOEXEC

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
	fd, err := unix.Open(root, pathFlags|unix.O_DIRECTORY, 0)
	if err != nil {
		// The root itself, which only a test's can be, is a link.
		var st unix.Stat_t
		if unix.Lstat(root, &st) == nil && st.Mode&unix.S_IFMT == unix.S_IFLNK {
			return nil, trustProblem(ReasonLink, element(0))
		}
		return nil, trustProblem(ReasonStateDir, element(0))
	}
	for i := 0; ; i++ {
		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err != nil {
			_ = unix.Close(fd)
			return nil, trustProblem(ReasonStateDir, element(i))
		}
		if p := j.check(fd, &st, element(i), i == len(parts)); p != nil {
			_ = unix.Close(fd)
			return nil, p
		}
		if i == len(parts) {
			return &stateDir{fd: fd}, nil
		}
		next, err := unix.Openat(fd, parts[i], pathFlags|unix.O_DIRECTORY, 0)
		if err != nil {
			p := refusalAt(fd, parts[i], element(i+1))
			_ = unix.Close(fd)
			return nil, p
		}
		_ = unix.Close(fd)
		fd = next
	}
}

// entry opens name in d as a path alone and judges it as element. A path
// open that fails is missing for ENOENT, and otherwise, like a first stat of
// the descriptor that fails, uninspectable: a refusal of trust, since nothing
// was judged. Then a link is link, then owner and writable on that
// descriptor, then anything but a regular file is unreadable, never opened;
// unreadable is only ever a read's failure once trust is established. A file
// that passes is reopened for reading through /proc's link to that
// descriptor, so the bytes read are the inode judged (its device and inode
// compared), and its identity is the reopened file's.
func (d *stateDir) entry(j judge, name, element string) (*os.File, fileID, *problem) {
	pfd, err := j.trust.openPath(d.fd, name, element)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil, fileID{}, &problem{kind: problemMissing, reason: ReasonMissing}
		}
		// No descriptor to judge, so no trust can be established.
		return nil, fileID{}, trustProblem(ReasonUninspectable, element)
	}
	defer unix.Close(pfd)
	var st unix.Stat_t
	if err := j.trust.statPath(pfd, &st, element); err != nil {
		// No owner to judge, so no trust can be established.
		return nil, fileID{}, trustProblem(ReasonUninspectable, element)
	}
	if st.Mode&unix.S_IFMT == unix.S_IFLNK {
		return nil, fileID{}, trustProblem(ReasonLink, element)
	}
	if p := j.check(pfd, &st, element, true); p != nil {
		return nil, fileID{}, p
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil, fileID{}, &problem{kind: problemRead, reason: ReasonUnreadable}
	}
	rfd, err := unix.Open("/proc/self/fd/"+strconv.Itoa(pfd), readFlags, 0)
	if err != nil {
		return nil, fileID{}, &problem{kind: problemRead, reason: ReasonUnreadable}
	}
	var rst unix.Stat_t
	if err := unix.Fstat(rfd, &rst); err != nil || rst.Dev != st.Dev || rst.Ino != st.Ino || rst.Mode&unix.S_IFMT != unix.S_IFREG {
		_ = unix.Close(rfd)
		return nil, fileID{}, &problem{kind: problemRead, reason: ReasonUnreadable}
	}
	id := fileID{
		dev: rst.Dev, ino: rst.Ino, size: rst.Size,
		mtimeNs: rst.Mtim.Nano(), ctimeNs: rst.Ctim.Nano(),
	}
	return os.NewFile(uintptr(rfd), name), id, nil
}

// check judges the element fd holds, st its stat: owned by the bridge's UID,
// or, where owned is asked, by none of the owners, is owner; writable by it
// is writable.
func (j judge) check(fd int, st *unix.Stat_t, element string, owned bool) *problem {
	uid := int(st.Uid)
	if o, ok := j.trust.OwnerFor[element]; ok {
		uid = o
	}
	if uid == j.trust.uid() || (owned && !slices.Contains(j.owners, uid)) {
		return trustProblem(ReasonOwner, element)
	}
	if j.writable(fd, element) {
		return trustProblem(ReasonWritable, element)
	}
	return nil
}

// writable asks the kernel whether this process could open fd's element for
// writing: EACCES and EROFS are no; EPERM is no only where the inode is
// shown immutable (statx on that descriptor), which is what the kernel
// answers EPERM for, and otherwise cannot be told from a security module's
// refusal, so it fails closed; any other answer fails closed.
func (j judge) writable(fd int, element string) bool {
	err, injected := j.trust.AccessErr[element]
	if !injected {
		err = unix.Faccessat2(fd, "", unix.W_OK, unix.AT_EACCESS|unix.AT_EMPTY_PATH)
	}
	switch {
	case err == nil:
		return true
	case errors.Is(err, unix.EACCES), errors.Is(err, unix.EROFS):
		return false
	case errors.Is(err, unix.EPERM):
		return !immutable(fd)
	}
	return true
}

// immutable reports whether fd's inode carries the immutable attribute, as
// statx reads it on the descriptor itself, which needs no open for reading.
func immutable(fd int) bool {
	var stx unix.Statx_t
	if err := unix.Statx(fd, "", unix.AT_EMPTY_PATH|unix.AT_STATX_SYNC_AS_STAT, unix.STATX_BASIC_STATS, &stx); err != nil {
		return false
	}
	return stx.Attributes_mask&unix.STATX_ATTR_IMMUTABLE != 0 && stx.Attributes&unix.STATX_ATTR_IMMUTABLE != 0
}

// openPath opens name in dirfd as a path alone, for element: the kernel's
// answer, or the error Trust.OpenErr gives a test for that element.
func (t Trust) openPath(dirfd int, name, element string) (int, error) {
	if err, ok := t.OpenErr[element]; ok && err != nil {
		return -1, err
	}
	return unix.Openat(dirfd, name, pathFlags, 0)
}

// statPath is the first stat of element's path descriptor fd: the kernel's
// answer, or the error Trust.StatErr gives a test for that element.
func (t Trust) statPath(fd int, st *unix.Stat_t, element string) error {
	if err, ok := t.StatErr[element]; ok && err != nil {
		return err
	}
	return unix.Fstat(fd, st)
}

// refusalAt is why the directory name in fd did not open: a link is link,
// and anything else, its absence included, state_dir.
func refusalAt(fd int, name string, element string) *problem {
	var st unix.Stat_t
	if unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW) == nil && st.Mode&unix.S_IFMT == unix.S_IFLNK {
		return trustProblem(ReasonLink, element)
	}
	return trustProblem(ReasonStateDir, element)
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
