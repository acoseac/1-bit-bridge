package upload

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// What a commit leaves of an upload that it could not add whole (backlog B2008):
// the session, with all that was sent and has not landed, until every file is in
// the library or was skipped for one that is there. The next commit adds what is
// missing and asks for nothing twice.

const (
	copyGone    = "its uploaded copy is gone, so it has to be sent again"
	copyChanged = "its uploaded copy has changed, so it has to be sent again"
)

// way is where an upload is staged, and whether it replaces what is there.
type way struct{ elsewhere, overwrite bool }

// eachWay runs do for an upload staged in its library and for one staged in a
// folder of its own, both replacing what is there and not.
func eachWay(t *testing.T, do func(t *testing.T, w way)) {
	t.Helper()
	for _, c := range []struct {
		name string
		way
	}{
		{"staged in the library", way{}},
		{"staged in the library, overwriting", way{overwrite: true}},
		{"staged elsewhere", way{elsewhere: true}},
		{"staged elsewhere, overwriting", way{elsewhere: true, overwrite: true}},
	} {
		t.Run(c.name, func(t *testing.T) { do(t, c.way) })
	}
}

// rig is one library that takes its uploads this way.
func (w way) rig(t *testing.T, opts ...Option) *stagedRig {
	t.Helper()
	r := newStagedRig(t, 1, opts...)
	if !w.elsewhere {
		r.stagingDir = ""
	}
	return r
}

// skips is what a commit says of a file that an earlier one brought in.
func (w way) skips(rel string) string {
	if w.overwrite {
		return "skipped " + rel + ": it is in the library already"
	}
	return "skipped " + rel + ": a file already exists at this path"
}

// kept is the upload after a commit that could not add every file. A test that
// finds none ends.
func (r *stagedRig) kept(t *testing.T, sid string) *Session {
	t.Helper()
	s, err := r.Get(sid)
	if err != nil {
		t.Fatalf("the upload after a commit that could not add every file: %v, want it kept", err)
	}
	return s
}

// sentOf is what the bridge says it holds of each file of s.
func sentOf(s *Session) (out []string) {
	for _, f := range s.Files {
		line := fmt.Sprintf("%s %d/%d", f.Path, f.Offset, f.Size)
		switch {
		case f.Complete && f.SHA256 != "":
			line += " whole"
		case f.Complete || f.SHA256 != "":
			line += fmt.Sprintf(" complete=%t sha256=%q", f.Complete, f.SHA256)
		}
		out = append(out, line)
	}
	return out
}

// inStaging is every name in the two folders uploads of the library are staged
// in, its own, with the mark of one staged elsewhere, and that other one, but for
// the staged files of landed, which are files of s.
func (r *stagedRig) inStaging(t *testing.T, s *Session, landed ...string) []string {
	t.Helper()
	all := append(treeOf(t, filepath.Join(r.roots[0], StagingDirName)), treeOf(t, r.staging)...)
	return slices.DeleteFunc(all, func(name string) bool {
		return slices.ContainsFunc(landed, func(rel string) bool { return path.Base(name) == fileID(t, s, rel)+PartSuffix })
	})
}

// refuseRename has every rename onto dest refused until mend.
func refuseRename(t *testing.T, dest string) (mend func()) {
	t.Helper()
	refused := true
	onRename(t, dest, func() error {
		if refused {
			return &os.LinkError{Op: "rename", Old: "/a/path/on/this/host", New: dest, Err: syscall.EACCES}
		}
		return nil
	}, func() error { return nil })
	return func() { refused = false }
}

var (
	renameRefused = "rename: " + syscall.EACCES.Error()
	noSession     = []string{"refused: " + ErrNotFound.Error()}
)

// TestAFileThatCannotBeAddedKeepsTheUpload: whatever keeps one file out of the
// library, the others land, and the upload stays with all that was sent but for
// what landed, and no half made copy. The next commit adds that one file, from
// the bytes that are there, and ends the upload.
func TestAFileThatCannotBeAddedKeepsTheUpload(t *testing.T) {
	for _, tc := range []struct {
		name   string
		copies bool // only an upload staged elsewhere has a copy to fail
		fail   func(t *testing.T, r *stagedRig, dest string) (reason string, mend func())
	}{
		{"its copy fails", true, func(_ *testing.T, r *stagedRig, _ string) (string, func()) {
			r.atBlock(0, 0, func() error {
				return &fs.PathError{Op: "write", Path: "/a/path/on/this/host", Err: syscall.EIO}
			})
			return "write: " + syscall.EIO.Error(), func() {}
		}},
		{"its rename is refused", false, func(t *testing.T, _ *stagedRig, dest string) (string, func()) {
			return renameRefused, refuseRename(t, dest)
		}},
		{"its folder cannot be made", false, func(t *testing.T, _ *stagedRig, dest string) (string, func()) {
			album := filepath.Dir(dest)
			linkOrSkip(t, "nothing", album) // a link to nothing, so no file is there
			return fsutil.ErrorWithoutPath(os.Mkdir(album, 0o755)), func() { must(t, os.Remove(album)) }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eachWay(t, func(t *testing.T, w way) {
				if tc.copies && !w.elsewhere {
					t.Skip("nothing is copied there")
				}
				r := w.rig(t)
				root, song, other := r.roots[0], pattern(1, 5000), pattern(2, 3000)
				missing, landed := filepath.Join(root, "Album", "01.flac"), filepath.Join(root, "Other", "02.flac")
				s := r.staged(t, CreateOptions{Overwrite: w.overwrite}, upFile{"Album/01.flac", song}, upFile{"Other/02.flac", other})
				left := r.inStaging(t, s, "Other/02.flac")
				reason, mend := tc.fail(t, r, missing)

				wantLines(t, "the commit", reportOf(r.Commit(s.ID)), []string{"failed Album/01.flac: " + reason, "committed Other/02.flac"})
				wantFile(t, landed, other)
				wantLines(t, "the upload after it", sentOf(r.kept(t, s.ID)), []string{"Album/01.flac 5000/5000 whole", "Other/02.flac 3000/3000 whole"})
				wantLines(t, "what is staged after it", r.inStaging(t, s), left)

				mend()
				copies := 0
				r.tap(func(int, *tappedCopy) { copies++ })
				wantLines(t, "the next commit", reportOf(r.Commit(s.ID)), []string{"committed Album/01.flac", w.skips("Other/02.flac")})
				wantFile(t, missing, song)
				wantFile(t, landed, other)
				if want := map[bool]int{true: 1}[w.elsewhere]; copies != want {
					t.Errorf("the next commit copies %d files, want %d", copies, want)
				}
				wantLines(t, "the library", treeOf(t, root), []string{StagingDirName, "Album", "Album/01.flac", "Other", "Other/02.flac"})
				wantLines(t, "a third commit", reportOf(r.Commit(s.ID)), noSession)
			})
		})
	}
}

// TestEveryFileThatCouldNotBeAddedIsLogged: the console names the first alone,
// so the log has them all, each by its place in the library and none by a path
// of the host.
func TestEveryFileThatCouldNotBeAddedIsLogged(t *testing.T) {
	const line = "an uploaded file could not be added to the library"
	r := way{}.rig(t)
	root := r.roots[0]
	s := r.staged(t, CreateOptions{}, upFile{"Album/01.flac", []byte("one")}, upFile{"Album/02.flac", []byte("two")}, upFile{"Album/03.flac", []byte("three")})
	refuseRename(t, filepath.Join(root, "Album", "01.flac"))
	refuseRename(t, filepath.Join(root, "Album", "03.flac"))
	rec := loggingtest.Record(t)
	wantLines(t, "the commit", reportOf(r.Commit(s.ID)),
		[]string{"failed Album/01.flac: " + renameRefused, "committed Album/02.flac", "failed Album/03.flac: " + renameRefused})
	want := func(rel string) string {
		return fmt.Sprintf("WARN %s component=upload session=%s path=%s reason=%s", line, s.ID, rel, renameRefused)
	}
	wantLines(t, "the log", rec.Lines(line), []string{want("Album/01.flac"), want("Album/03.flac")})
	if got := rec.Carrying(root); len(got) != 0 {
		t.Errorf("the log names the library's folder on this host: %q", got)
	}
}

// TestARetryIsChargedForWhatIsMissingAlone: an upload that fills the library to
// its limit exactly lands in part. What landed counts as the library's and not
// as the upload's again, so the rest still fits, and a byte less room refuses it.
func TestARetryIsChargedForWhatIsMissingAlone(t *testing.T) {
	eachWay(t, func(t *testing.T, w way) {
		r := newLimitedRig(t, 1, 5000)
		if w.elsewhere {
			r.stagingDir = r.staging
		}
		one, two := pattern(1, 3000), pattern(2, 2000)
		s := r.staged(t, CreateOptions{Overwrite: w.overwrite}, upFile{"Album/01.flac", one}, upFile{"Album/02.flac", two})
		mend := refuseRename(t, filepath.Join(r.roots[0], "Album", "02.flac"))
		r.wantCommit(t, "the commit", s.ID, "committed Album/01.flac", "failed Album/02.flac: "+renameRefused)
		r.kept(t, s.ID)

		mend()
		r.limitTo(t, 4999)
		_, err := r.Commit(s.ID)
		wantFull(t, "the next commit, a byte short", err, 1999, 2000)
		r.limitTo(t, 5000)
		r.wantCommit(t, "the next commit, with room for what is missing", s.ID, w.skips("Album/01.flac"), "committed Album/02.flac")
		wantFile(t, filepath.Join(r.roots[0], "Album", "01.flac"), one)
		wantFile(t, filepath.Join(r.roots[0], "Album", "02.flac"), two)
	})
}

// TestAFileWhoseUploadedCopyIsGoneIsSentAgain: somebody removed a staged file,
// and nothing is in its place in the library, or what the upload is to replace.
// The file fails and says so, and starts over at its first byte. What it is to
// replace stands until it was sent again and lands.
func TestAFileWhoseUploadedCopyIsGoneIsSentAgain(t *testing.T) {
	for name, old := range map[string][]byte{"nothing in its place": nil, "another file in its place": []byte("the file that was here")} {
		t.Run(name, func(t *testing.T) {
			eachWay(t, func(t *testing.T, w way) {
				if old != nil && !w.overwrite {
					t.Skip("that is skipped, whatever is staged")
				}
				r := w.rig(t)
				root, song, next := r.roots[0], pattern(1, 5000), pattern(2, 3000)
				dest := filepath.Join(root, "Album", "01.flac")
				if old != nil {
					putFile(t, dest, old)
				}
				stands := func() {
					t.Helper()
					if old != nil {
						wantFile(t, dest, old)
					} else if _, err := os.Lstat(dest); !errors.Is(err, fs.ErrNotExist) {
						t.Errorf("something is in the file's place before it was sent again (%v)", err)
					}
				}
				s := r.staged(t, CreateOptions{Overwrite: w.overwrite}, upFile{"Album/01.flac", song}, upFile{"Album/02.flac", next})
				fid := fileID(t, s, "Album/01.flac")
				must(t, os.Remove(r.partPath(root, s.ID, fid)))

				wantLines(t, "the commit", reportOf(r.Commit(s.ID)), []string{"failed Album/01.flac: " + copyGone, "committed Album/02.flac"})
				stands()
				wantLines(t, "the upload after it", sentOf(r.kept(t, s.ID)), []string{"Album/01.flac 0/5000", "Album/02.flac 3000/3000 whole"})
				wantLines(t, "a commit before it was sent again", reportOf(r.Commit(s.ID)), []string{"failed Album/01.flac: incomplete", w.skips("Album/02.flac")})

				writeAll(t, r.Manager, s.ID, fid, song, 2000)
				stands()
				wantLines(t, "the commit once it was", reportOf(r.Commit(s.ID)), []string{"committed Album/01.flac", w.skips("Album/02.flac")})
				wantFile(t, dest, song)
				wantFile(t, filepath.Join(root, "Album", "02.flac"), next)
				wantLines(t, "one more", reportOf(r.Commit(s.ID)), noSession)
			})
		})
	}
}

// TestAnUploadedCopyThatCannotBeReadIsNotGone: only a staged file that is not
// there starts over. One the disk gives an error for fails its file and keeps
// what is recorded of it, so nothing is sent again once it can be read.
func TestAnUploadedCopyThatCannotBeReadIsNotGone(t *testing.T) {
	for _, tc := range []struct {
		name  string
		opens bool // it can be looked at, so only a commit that opens it to copy it meets the error
		spoil func(t *testing.T, part string) (cause error, mend func())
	}{
		{"it cannot be looked at", false, func(t *testing.T, part string) (error, func()) {
			aside := filepath.Join(t.TempDir(), "part")
			must(t, os.Rename(part, aside))
			linkOrSkip(t, filepath.Base(part), part) // a link to itself
			_, cause := os.Stat(part)
			return cause, func() { must(t, cmp.Or(os.Remove(part), os.Rename(aside, part))) }
		}},
		{"it may not be opened", true, func(t *testing.T, part string) (error, func()) {
			chmodOrSkip(t, part, 0)
			_, cause := os.Open(part)
			return cause, func() { must(t, os.Chmod(part, 0o600)) }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eachWay(t, func(t *testing.T, w way) {
				if tc.opens && !w.elsewhere {
					t.Skip("no commit opens it there")
				}
				r := w.rig(t)
				root, song, next := r.roots[0], pattern(1, 5000), pattern(2, 3000)
				s := r.staged(t, CreateOptions{Overwrite: w.overwrite}, upFile{"Album/01.flac", song}, upFile{"Album/02.flac", next})
				cause, mend := tc.spoil(t, r.partPath(root, s.ID, fileID(t, s, "Album/01.flac")))
				if cause == nil || errors.Is(cause, fs.ErrNotExist) {
					t.Fatalf("the staged file reads as %v, want an error that is not its absence", cause)
				}

				wantLines(t, "the commit", reportOf(r.Commit(s.ID)),
					[]string{"failed Album/01.flac: " + fsutil.ErrorWithoutPath(cause), "committed Album/02.flac"})
				wantLines(t, "the upload after it", sentOf(r.kept(t, s.ID)), []string{"Album/01.flac 5000/5000 whole", "Album/02.flac 3000/3000 whole"})
				mend()
				wantLines(t, "the commit once it can be read", reportOf(r.Commit(s.ID)), []string{"committed Album/01.flac", w.skips("Album/02.flac")})
				wantFile(t, filepath.Join(root, "Album", "01.flac"), song)
			})
		})
	}
}

// TestAFileThatCannotStartOverKeepsItsRecord: where the record of a file cannot
// be written anew, the file fails with that error and its record stays as it is.
func TestAFileThatCannotStartOverKeepsItsRecord(t *testing.T) {
	eachWay(t, func(t *testing.T, w way) {
		r := w.rig(t)
		s := r.staged(t, CreateOptions{Overwrite: w.overwrite}, upFile{"Album/01.flac", pattern(1, 5000)})
		folder := r.sessionDir(r.roots[0], s.ID)
		must(t, os.Remove(r.partPath(r.roots[0], s.ID, s.Files[0].ID)))
		chmodOrSkip(t, folder, 0o500)
		_, cause := os.Create(filepath.Join(folder, "new"))

		wantLines(t, "the commit", reportOf(r.Commit(s.ID)), []string{"failed Album/01.flac: " + fsutil.ErrorWithoutPath(cause)})
		wantLines(t, "the upload after it", sentOf(r.kept(t, s.ID)), []string{"Album/01.flac 5000/5000 whole"})
		must(t, os.Chmod(folder, 0o700))
		wantLines(t, "the next commit", reportOf(r.Commit(s.ID)), []string{"failed Album/01.flac: " + copyGone})
		wantLines(t, "the upload after that", sentOf(r.kept(t, s.ID)), []string{"Album/01.flac 0/5000"})
	})
}

// TestADestinationThatCannotBeReadKeepsAnOverwrite: whether a file landed cannot
// be told where its place in the library cannot be looked at. It fails, and is
// not sent again for that.
func TestADestinationThatCannotBeReadKeepsAnOverwrite(t *testing.T) {
	for _, elsewhere := range []bool{false, true} {
		t.Run(fmt.Sprintf("staged elsewhere: %t", elsewhere), func(t *testing.T) {
			blind, w := false, way{elsewhere: elsewhere, overwrite: true}
			r := w.rig(t, WithDestStat(func(path string) (os.FileInfo, error) {
				if blind {
					return fsutil.StatIOFault(path)
				}
				return os.Stat(path)
			}))
			song, next := pattern(1, 5000), pattern(2, 3000)
			s := r.staged(t, CreateOptions{Overwrite: true}, upFile{"Album/01.flac", song}, upFile{"Album/02.flac", next})
			mend := refuseRename(t, filepath.Join(r.roots[0], "Album", "02.flac"))
			wantLines(t, "the commit", reportOf(r.Commit(s.ID)), []string{"committed Album/01.flac", "failed Album/02.flac: " + renameRefused})

			mend()
			blind = true
			wantLines(t, "the next commit", reportOf(r.Commit(s.ID)), []string{
				"failed Album/01.flac: could not check whether a file is already at this path: input/output error", "committed Album/02.flac"})
			wantLines(t, "the upload after it", sentOf(r.kept(t, s.ID)), []string{"Album/01.flac 5000/5000 whole", "Album/02.flac 3000/3000 whole"})
			blind = false
			wantLines(t, "the commit once it can be read", reportOf(r.Commit(s.ID)), []string{w.skips("Album/01.flac"), w.skips("Album/02.flac")})
			wantFile(t, filepath.Join(r.roots[0], "Album", "01.flac"), song)
			wantLines(t, "one more", reportOf(r.Commit(s.ID)), noSession)
		})
	}
}

// TestARetryWhoseVolumeGoesStartsNothingOver: on the bare mount point a volume
// leaves, no file is in the library, and none of what landed is staged any more.
// A retry that is under way as the volume goes takes neither for a loss: each
// further file fails, and once the volume is back the upload ends with nothing
// sent again. So it is whether the guard or the upload's mark tells.
func TestARetryWhoseVolumeGoesStartsNothingOver(t *testing.T) {
	for _, tc := range []struct {
		name    string
		indexed int
		reason  string
	}{{"nothing is indexed", 0, failedAlone}, {"a track is", 1, guardsAnswer}} {
		for _, overwrite := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, overwriting: %t", tc.name, overwrite), func(t *testing.T) {
				var library volume
				leavesAt, w := "", way{elsewhere: true, overwrite: overwrite}
				r := w.rig(t, WithDestStat(func(path string) (os.FileInfo, error) {
					if path == leavesAt {
						leavesAt = ""
						must(t, library.away())
					}
					return os.Stat(path)
				}))
				root := r.roots[0]
				if tc.indexed > 0 {
					putFile(t, filepath.Join(root, "Other", "01.wav"), wav(4, 5000))
				}
				if n := r.guarded(t); n != tc.indexed {
					t.Fatalf("the index holds %d tracks, want %d", n, tc.indexed)
				}
				library = r.volume(t)
				s := r.staged(t, CreateOptions{Overwrite: overwrite},
					upFile{"Album/01.flac", pattern(1, 5000)}, upFile{"Album/02.flac", pattern(2, 5000)}, upFile{"Album/03.flac", pattern(3, 5000)})
				mend := refuseRename(t, filepath.Join(root, "Album", "03.flac"))
				wantLines(t, "the commit", reportOf(r.Commit(s.ID)),
					[]string{"committed Album/01.flac", "committed Album/02.flac", "failed Album/03.flac: " + renameRefused})

				mend()
				leavesAt = filepath.Join(root, "Album", "02.flac")
				wantLines(t, "the retry the volume leaves", reportOf(r.Commit(s.ID)),
					[]string{w.skips("Album/01.flac"), "failed Album/02.flac: " + tc.reason, "failed Album/03.flac: " + tc.reason})
				wantLines(t, "the bare mount point", treeOf(t, root), nil)
				wantLines(t, "the upload after it", sentOf(r.kept(t, s.ID)),
					[]string{"Album/01.flac 5000/5000 whole", "Album/02.flac 5000/5000 whole", "Album/03.flac 5000/5000 whole"})

				must(t, library.back())
				wantLines(t, "the commit once the volume is back", reportOf(r.Commit(s.ID)),
					[]string{w.skips("Album/01.flac"), w.skips("Album/02.flac"), "committed Album/03.flac"})
				for i := 1; i <= 3; i++ {
					wantFile(t, filepath.Join(root, "Album", fmt.Sprintf("0%d.flac", i)), pattern(i, 5000))
				}
			})
		}
	}
}

// TestAStagingDiskThatGoesLetsNothingPassForLanded: the disk an upload is staged
// on goes away in the middle of its commit, and each file the upload replaces is
// as long as the new one. Its staged files are gone then, as they are of files
// that landed. The file whose turn it is fails, and what it is to replace stands
// until the commit once the disk is back.
func TestAStagingDiskThatGoesLetsNothingPassForLanded(t *testing.T) {
	r := way{elsewhere: true, overwrite: true}.rig(t)
	one, two, old := pattern(1, 5000), pattern(2, 5000), pattern(3, 5000)
	first, second := filepath.Join(r.roots[0], "Album", "01.flac"), filepath.Join(r.roots[0], "Album", "02.flac")
	putFile(t, first, old)
	putFile(t, second, old)
	s := r.staged(t, CreateOptions{Overwrite: true}, upFile{"Album/01.flac", one}, upFile{"Album/02.flac", two})
	aside := filepath.Join(t.TempDir(), "disk")
	onRename(t, first, func() error { return nil }, sync.OnceValue(func() error { return os.Rename(r.staging, aside) }))

	wantLines(t, "the commit the disk leaves", reportOf(r.Commit(s.ID)), []string{"committed Album/01.flac", "failed Album/02.flac: incomplete"})
	wantFile(t, second, old)
	must(t, os.Rename(aside, r.staging))
	wantLines(t, "the upload once it is back", sentOf(r.kept(t, s.ID)), []string{"Album/01.flac 5000/5000 whole", "Album/02.flac 5000/5000 whole"})
	wantLines(t, "the commit then", reportOf(r.Commit(s.ID)), []string{"committed Album/01.flac", "committed Album/02.flac"})
	wantFile(t, first, one)
	wantFile(t, second, two)
}

// TestAStagingDiskThatGoesBeforeItsFileIsLookedForIsNoLanding: the same disk goes
// away once the record of a file is read and before its staged file is looked
// for, and stays away or is back a moment later, as its destination is looked at.
// The file it replaces is as long as the new one, and is not taken for it. Where
// nothing is there to replace, the upload does not start over either.
func TestAStagingDiskThatGoesBeforeItsFileIsLookedForIsNoLanding(t *testing.T) {
	song, old := pattern(1, 5000), pattern(2, 5000)
	for _, back := range []bool{false, true} {
		for _, replaces := range []bool{false, true} {
			t.Run(fmt.Sprintf("back at once %t, replaces %t", back, replaces), func(t *testing.T) {
				aside := filepath.Join(t.TempDir(), "disk")
				looked := func() {}
				r := way{elsewhere: true, overwrite: true}.rig(t, WithDestStat(func(path string) (os.FileInfo, error) {
					looked()
					return os.Stat(path)
				}))
				dest := filepath.Join(r.roots[0], "Album", "01.flac")
				if replaces {
					putFile(t, dest, old)
				}
				s := r.staged(t, CreateOptions{Overwrite: true}, upFile{"Album/01.flac", song})
				doc, err := r.findSession(s.ID)
				must(t, err)
				st, err := doc.readState(doc.Files[0].ID)
				must(t, err)

				must(t, os.Rename(r.staging, aside))
				comeBack := sync.OnceFunc(func() { must(t, os.Rename(aside, r.staging)) })
				if back {
					looked = comeBack
				}
				if status, reason := r.settled(doc, doc.Files[0], st, dest); status != "failed" || reason != "incomplete" {
					t.Errorf("the file is %q (%s), want it failed as incomplete", status, reason)
				}
				comeBack()
				wantLines(t, "the upload after it", sentOf(r.kept(t, s.ID)), []string{"Album/01.flac 5000/5000 whole"})
				wantLines(t, "the commit then", reportOf(r.Commit(s.ID)), []string{"committed Album/01.flac"})
				wantFile(t, dest, song)
			})
		}
	}
}

// TestAnUploadedCopyOfAnotherLengthIsNotBroughtIn: a staged file is cut short, or
// grew, after it was sent. Where the commit renames it nothing reads its bytes, so
// its length is what tells. The file fails, starts over, and what it is to replace
// stands until it was sent again.
func TestAnUploadedCopyOfAnotherLengthIsNotBroughtIn(t *testing.T) {
	song, old := pattern(1, 5000), []byte("the file that was here")
	for name, now := range map[string][]byte{"shorter": song[:4999], "longer": append(bytes.Clone(song), 0), "empty": {}} {
		t.Run(name, func(t *testing.T) {
			eachWay(t, func(t *testing.T, w way) {
				r := w.rig(t)
				root := r.roots[0]
				dest := filepath.Join(root, "Album", "01.flac")
				if w.overwrite {
					putFile(t, dest, old)
				}
				s := r.staged(t, CreateOptions{Overwrite: w.overwrite}, upFile{"Album/01.flac", song})
				fid := fileID(t, s, "Album/01.flac")
				putFile(t, r.partPath(root, s.ID, fid), now)

				wantLines(t, "the commit", reportOf(r.Commit(s.ID)), []string{"failed Album/01.flac: " + copyChanged})
				if w.overwrite {
					wantFile(t, dest, old)
				} else if _, err := os.Lstat(dest); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("something is in the file's place before it was sent again (%v)", err)
				}
				wantLines(t, "the upload after it", sentOf(r.kept(t, s.ID)), []string{"Album/01.flac 0/5000"})

				writeAll(t, r.Manager, s.ID, fid, song, 2000)
				wantLines(t, "the commit once it was", reportOf(r.Commit(s.ID)), []string{"committed Album/01.flac"})
				wantFile(t, dest, song)
			})
		})
	}
}

// TestAFileThatStartsOverMakesItsUploadNoYounger: the sweep ages an upload by
// the last chunk any of its files took. Where that file starts over, the upload
// is as old as before, and goes when it would have gone.
func TestAFileThatStartsOverMakesItsUploadNoYounger(t *testing.T) {
	eachWay(t, func(t *testing.T, w way) {
		start := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
		now := start
		r := w.rig(t, WithClock(func() time.Time { return now }))
		root := r.roots[0]
		s := mustCreate(t, r.Manager, []FileDecl{{Path: "Album/01.flac", Size: 1}, {Path: "Album/02.flac", Size: 1}}, CreateOptions{Overwrite: w.overwrite})
		older, newest := fileID(t, s, "Album/01.flac"), fileID(t, s, "Album/02.flac")
		writeByte(t, r.Manager, s.ID, older, 0)
		now = start.Add(20 * time.Hour)
		writeByte(t, r.Manager, s.ID, newest, 0)
		must(t, os.Remove(r.partPath(root, s.ID, newest)))

		now = start.Add(30 * time.Hour)
		wantLines(t, "the commit", reportOf(r.Commit(s.ID)), []string{"committed Album/01.flac", "failed Album/02.flac: " + copyGone})
		wantLines(t, "the upload after it", sentOf(r.kept(t, s.ID)), []string{"Album/01.flac 1/1 whole", "Album/02.flac 0/1"})

		now = start.Add(20*time.Hour + DefaultSessionTTL)
		if n, err := r.Sweep(); n != 0 || err != nil {
			t.Errorf("a sweep at the end of the upload's day takes %d (%v), want none", n, err)
		}
		now = now.Add(time.Nanosecond)
		if n, err := r.Sweep(); n != 1 || err != nil {
			t.Errorf("a sweep just after it takes %d (%v), want the upload", n, err)
		}
	})
}

// TestAnEmptyFileIsAddedWithoutAChunk: the console sends no chunk for a file
// that has no bytes. The commit adds it all the same, with the rest.
func TestAnEmptyFileIsAddedWithoutAChunk(t *testing.T) {
	eachWay(t, func(t *testing.T, w way) {
		r := w.rig(t)
		root, song := r.roots[0], pattern(1, 5000)
		s := mustCreate(t, r.Manager, []FileDecl{{Path: "Album/01.flac"}, {Path: "Album/02.flac", Size: 5000}}, CreateOptions{Overwrite: w.overwrite})
		writeAll(t, r.Manager, s.ID, fileID(t, s, "Album/02.flac"), song, 5000)
		wantLines(t, "the commit", reportOf(r.Commit(s.ID)), []string{"committed Album/01.flac", "committed Album/02.flac"})
		wantFile(t, filepath.Join(root, "Album", "01.flac"), nil)
		wantFile(t, filepath.Join(root, "Album", "02.flac"), song)
		wantLines(t, "a second commit", reportOf(r.Commit(s.ID)), noSession)
	})
}

// TestAnEmptyFileThatCannotBeStagedFailsAlone: what goes wrong as the commit
// finishes an empty file is that file's failure. The others land, and the next
// commit finishes it.
func TestAnEmptyFileThatCannotBeStagedFailsAlone(t *testing.T) {
	eachWay(t, func(t *testing.T, w way) {
		r := w.rig(t)
		root, song := r.roots[0], pattern(1, 5000)
		s := mustCreate(t, r.Manager, []FileDecl{{Path: "Album/01.flac"}, {Path: "Album/02.flac", Size: 5000}}, CreateOptions{Overwrite: w.overwrite})
		writeAll(t, r.Manager, s.ID, fileID(t, s, "Album/02.flac"), song, 5000)
		inTheWay := r.partPath(root, s.ID, fileID(t, s, "Album/01.flac"))
		must(t, os.Mkdir(inTheWay, 0o700))
		_, cause := openStagedFile(inTheWay)

		wantLines(t, "the commit", reportOf(r.Commit(s.ID)), []string{"failed Album/01.flac: " + fsutil.ErrorWithoutPath(cause), "committed Album/02.flac"})
		r.kept(t, s.ID)
		must(t, os.Remove(inTheWay))
		wantLines(t, "the next commit", reportOf(r.Commit(s.ID)), []string{"committed Album/01.flac", w.skips("Album/02.flac")})
		wantFile(t, filepath.Join(root, "Album", "01.flac"), nil)
		wantFile(t, filepath.Join(root, "Album", "02.flac"), song)
	})
}

// TestAnEmptyFileIsNotFinishedWithItsLibraryAway: the volume goes once the file
// before has landed. The commit asks for the library before it finishes an empty
// file too, so that one fails with what is the matter, and is not recorded as
// sent. The commit once the volume is back adds it.
func TestAnEmptyFileIsNotFinishedWithItsLibraryAway(t *testing.T) {
	eachWay(t, func(t *testing.T, w way) {
		r := w.rig(t)
		root, song := r.roots[0], pattern(1, 5000)
		putFile(t, filepath.Join(root, "Other", "01.wav"), wav(4, 5000))
		if n := r.guarded(t); n != 1 {
			t.Fatalf("the index holds %d tracks, want the one there is", n)
		}
		library := r.volume(t)
		s := mustCreate(t, r.Manager, []FileDecl{{Path: "Album/01.flac", Size: 5000}, {Path: "Album/02.flac"}}, CreateOptions{Overwrite: w.overwrite})
		writeAll(t, r.Manager, s.ID, fileID(t, s, "Album/01.flac"), song, 5000)
		onRename(t, filepath.Join(root, "Album", "01.flac"), func() error { return nil }, library.away)

		// The guard answers for a staging folder in the library. For the other one,
		// which is in no library, the upload's mark does.
		away := map[bool]string{false: guardsAnswer, true: failedAlone}[w.elsewhere]
		wantLines(t, "the commit the volume leaves", reportOf(r.Commit(s.ID)), []string{"committed Album/01.flac", "failed Album/02.flac: " + away})
		wantLines(t, "the bare mount point", treeOf(t, root), nil)
		must(t, library.back())
		wantLines(t, "the upload once it is back", sentOf(r.kept(t, s.ID)), []string{"Album/01.flac 5000/5000 whole", "Album/02.flac 0/0"})
		wantLines(t, "the commit then", reportOf(r.Commit(s.ID)), []string{w.skips("Album/01.flac"), "committed Album/02.flac"})
		wantFile(t, filepath.Join(root, "Album", "01.flac"), song)
		wantFile(t, filepath.Join(root, "Album", "02.flac"), nil)
	})
}

// TestOneCommitOfAnUploadRunsAtATimeOnOneDisk: with no staging folder and no
// limit too. A person can press Try again while the first commit still runs. The
// second waits for it, and the first is held at its last file, so the one before
// has landed: beside the first, the second would find that file neither staged
// nor recorded. An abandon is refused meanwhile, and the sweep passes over the
// upload, however old it is.
func TestOneCommitOfAnUploadRunsAtATimeOnOneDisk(t *testing.T) {
	start := time.Now()
	var age atomic.Int64
	r := way{}.rig(t, WithClock(func() time.Time { return start.Add(time.Duration(age.Load())) }))
	root, one, two := r.roots[0], pattern(1, 5000), pattern(2, 3000)
	s := r.staged(t, CreateOptions{}, upFile{"Album/01.flac", one}, upFile{"Album/02.flac", two})
	reached, free := heldAtRename(t, filepath.Join(root, "Album", "02.flac"))
	first := r.commitBeside(t, s.ID, free)
	comesFirst(t, "the first commit's last rename", reached, first.ended)
	second := r.commitBeside(t, s.ID, free)
	last := s.ID + "/" + fileID(t, s, "Album/02.flac")
	for end := time.Now().Add(waitLimit); !waitedFor(r.commits, s.ID) && !waitedFor(r.locks, last); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the second commit waits for nothing")
		}
	}

	if err := r.Abandon(s.ID); !errors.Is(err, ErrCommitRunning) {
		t.Errorf("an abandon beside the commit answers %v, want %v", err, ErrCommitRunning)
	}
	age.Store(int64(30 * 24 * time.Hour))
	if n, err := r.Sweep(); n != 0 || err != nil {
		t.Errorf("a sweep beside the commit takes %d (%v), want none", n, err)
	}
	free()
	wantLines(t, "the first commit", reportOf(first.finish(t)), []string{"committed Album/01.flac", "committed Album/02.flac"})
	wantLines(t, "the second", reportOf(second.finish(t)), noSession)
	wantFile(t, filepath.Join(root, "Album", "01.flac"), one)
	wantFile(t, filepath.Join(root, "Album", "02.flac"), two)
	if n := r.commits.size() + r.locks.size() + r.destLocks.size(); n != 0 {
		t.Errorf("%d locks are left after the commits", n)
	}
}

// TestAKeptUploadGoesAtItsAgeOrWithADiscard: an upload that can never land ends
// as any other does: a day after its last chunk, however often it was tried
// since, or once its owner discards it. Its mark goes with it, and what landed
// stays.
func TestAKeptUploadGoesAtItsAgeOrWithADiscard(t *testing.T) {
	start := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	for name, end := range map[string]func(t *testing.T, r *stagedRig, sid string, now *time.Time){
		"the sweep": func(t *testing.T, r *stagedRig, sid string, now *time.Time) {
			*now = start.Add(DefaultSessionTTL)
			if n, err := r.Sweep(); n != 0 || err != nil {
				t.Errorf("a sweep at the end of the upload's day takes %d (%v), want none", n, err)
			}
			r.kept(t, sid)
			*now = now.Add(time.Nanosecond)
			if n, err := r.Sweep(); n != 1 || err != nil {
				t.Errorf("a sweep just after it takes %d (%v), want the upload", n, err)
			}
		},
		"a discard": func(t *testing.T, r *stagedRig, sid string, _ *time.Time) { must(t, r.Abandon(sid)) },
	} {
		t.Run(name, func(t *testing.T) {
			eachWay(t, func(t *testing.T, w way) {
				now := start
				r := w.rig(t, WithClock(func() time.Time { return now }))
				root, next := r.roots[0], pattern(2, 3000)
				before := treeOf(t, r.staging)
				s := r.staged(t, CreateOptions{Overwrite: w.overwrite}, upFile{"Album/01.flac", pattern(1, 5000)}, upFile{"Album/02.flac", next})
				refuseRename(t, filepath.Join(root, "Album", "01.flac"))
				for i, second := range []string{"committed Album/02.flac", w.skips("Album/02.flac")} {
					now = start.Add(time.Duration(10*(i+1)) * time.Hour)
					wantLines(t, "a commit", reportOf(r.Commit(s.ID)), []string{"failed Album/01.flac: " + renameRefused, second})
					r.kept(t, s.ID)
				}

				end(t, r, s.ID, &now)
				if _, err := r.Get(s.ID); !errors.Is(err, ErrNotFound) {
					t.Errorf("the upload is still there: %v, want %v", err, ErrNotFound)
				}
				wantLines(t, "the library", treeOf(t, root), []string{StagingDirName, "Album", "Album/02.flac"})
				wantFile(t, filepath.Join(root, "Album", "02.flac"), next)
				if w.elsewhere {
					before = []string{filepath.Base(r.partOf(root))}
				}
				wantLines(t, "the staging folder", treeOf(t, r.staging), before)
			})
		})
	}
}
