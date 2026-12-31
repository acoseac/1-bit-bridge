package upload

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// How what another bridge sent comes into the library (backlog B2023): what each
// file of a commit is answered with, and what is left where the bridge stops, a
// sync fails, another program's file comes to the path, or something cannot be
// written. That a file called stored is on the disk is asked at every answer
// (receivingBridge.said).

// badDisk is how a disk refuses to sync name, with the path in it as the kernel
// has it, and whyBad what a sender reads of that.
func badDisk(name string) error { return &fs.PathError{Op: "sync", Path: name, Err: syscall.EIO} }

var whyBad = "sync: " + syscall.EIO.Error()

// holdAt parks the commit that comes to step for the nth time there, until free.
func (b *receivingBridge) holdAt(t *testing.T, step string, nth int32) (held <-chan struct{}, free func()) {
	t.Helper()
	reached, let := make(chan struct{}), make(chan struct{})
	var seen atomic.Int32
	b.recv.step = func(name string) {
		if name == step && seen.Add(1) == nth {
			close(reached)
			<-let
		}
	}
	free = sync.OnceFunc(func() { close(let) })
	t.Cleanup(free)
	return reached, free
}

// receiversCommit is a commit of sender's on a goroutine of its own.
type receiversCommit struct {
	ended chan struct{}
	res   *Received
	err   error
}

// commitBeside begins one. The test's end lets it go and waits for it.
func (b *receivingBridge) commitBeside(t *testing.T, sid string, free func()) *receiversCommit {
	t.Helper()
	c, r := &receiversCommit{ended: make(chan struct{})}, b.Receiver(sender)
	go func() {
		defer close(c.ended)
		c.res, c.err = r.Commit(context.Background(), sid)
	}()
	t.Cleanup(func() {
		free()
		waitFor(t, "the end of the commit that was held", c.ended)
	})
	return c
}

// stopAt stops the bridge where a commit of sender's comes to step for the nth
// time: the commit stands there until the test has ended, and another bridge is
// begun over the same folders and the same database.
func (b *receivingBridge) stopAt(t *testing.T, sid, step string, nth int32) {
	t.Helper()
	held, free := b.holdAt(t, step, nth)
	comesFirst(t, "coming to "+step, held, b.commitBeside(t, sid, free).ended)
	b.begin()
}

// pass is what a bridge does about its receipts at its start and every so often.
func (b *receivingBridge) pass(t *testing.T) error {
	t.Helper()
	b.regainReceipts(t.Context(), map[string]bool{})
	return b.settleReceived(t.Context())
}

// music is what is in the library, but for what uploads are staged in.
func (b *receivingBridge) music(t *testing.T) []string {
	t.Helper()
	return slices.DeleteFunc(treeOf(t, b.root), func(name string) bool { return strings.HasPrefix(name, StagingDirName) })
}

// held is what the bridge holds of each file of sender's session.
func (b *receivingBridge) held(t *testing.T, sid string) []string {
	t.Helper()
	s, err := b.Receiver(sender).Get(sid)
	if err != nil {
		return []string{"error: " + err.Error()}
	}
	return sentOf(s)
}

// TestACommitAnswersForEveryFile: every file of the session has its answer, in
// the session's order, the failed one too. The session stays until none has
// failed, and what landed answers by its receipt and is asked for no second time.
// Then it has ended: it is in no list, takes no chunk and holds no staged bytes,
// and its commit, asked again, answers the same for seven days, across a restart.
func TestACommitAnswersForEveryFile(t *testing.T) {
	eachStaging(t, func(t *testing.T, b *receivingBridge) {
		deep, late := upFile{"Album/CD 2/01.flac", pattern(1, 900)}, upFile{"Album/01.flac", pattern(2, 70_000)}
		there, empty := upFile{"Album/02.flac", pattern(3, 500)}, upFile{"Album/cover.jpg", nil}
		putFile(t, b.at(there.path), pattern(4, 300))
		s := b.declare(t, sender, deep, late, there, empty)
		b.sendRest(t, sender, s.ID, deep, there)
		if _, err := b.Receiver(sender).WriteChunk(s.ID, fileID(t, s, late.path), 0, bytes.NewReader(late.body[:400]), nil, 0); err != nil {
			t.Fatal(err)
		}

		res, err := b.Receiver(sender).Commit(t.Context(), s.ID)
		must(t, err)
		skipped := "exists " + there.path + ": a file is there already"
		wantLines(t, "the first commit", b.said(t, res.Files), []string{stored(deep), "failed " + late.path + ": incomplete", skipped, stored(empty)})
		wantLines(t, "the folders to scan", res.ScanDirs, []string{"Album", "Album/CD 2"})
		wantLines(t, "the session after it", b.held(t, s.ID), []string{deep.path + " 900/900 whole", late.path + " 400/70000", there.path + " 500/500 whole", empty.path + " 0/0 whole"})

		b.sendRest(t, sender, s.ID, late)
		want := []string{stored(deep), stored(late), skipped, stored(empty)}
		wantLines(t, "the commit after the rest was sent", b.commit(t, s.ID), want)
		wantFile(t, b.at(there.path), pattern(4, 300))
		for _, f := range []upFile{deep, late, empty} {
			wantFile(t, b.at(f.path), f.body)
		}
		wantLines(t, "the library", b.music(t), []string{"Album", "Album/01.flac", "Album/02.flac", "Album/CD 2", "Album/CD 2/01.flac", "Album/cover.jpg"})

		for _, start := range []string{"after its end", "after a restart"} {
			wantLines(t, "the commit asked again "+start, b.commit(t, s.ID), want)
			r := b.Receiver(sender)
			if list, err := r.List(); err != nil || len(list) != 0 {
				t.Errorf("the list %s: %+v, %v; want none", start, list, err)
			}
			wantLines(t, "the session "+start, b.held(t, s.ID), []string{"error: " + ErrNotFound.Error()})
			if _, err := r.WriteChunk(s.ID, fileID(t, s, late.path), 0, strings.NewReader("x"), nil, 1); !errors.Is(err, ErrNotFound) {
				t.Errorf("a chunk %s: %v, want ErrNotFound", start, err)
			}
			if err := r.Abandon(s.ID); !errors.Is(err, ErrNotFound) {
				t.Errorf("its abandon %s: %v, want ErrNotFound", start, err)
			}
			for _, who := range []func(string) error{b.tokens(stranger).commit, b.consoles().commit} {
				if err := who(s.ID); !errors.Is(err, ErrNotFound) {
					t.Errorf("somebody else's commit of it %s: %v, want ErrNotFound", start, err)
				}
			}
			wantLines(t, "what is left of the session "+start, b.staged(t), []string{s.ID, s.ID + "/" + endedName, s.ID + "/manifest.json"})
			b.begin()
			must(t, b.pass(t))
		}

		b.later(endedLife - time.Minute)
		if n, err := b.Sweep(); n != 0 || err != nil {
			t.Errorf("a sweep within the seven days takes %d sessions, %v; want none", n, err)
		}
		wantLines(t, "the commit asked again within the seven days", b.commit(t, s.ID), want)
		b.later(2 * time.Minute)
		wantLines(t, "the commit asked again after them", b.commit(t, s.ID), []string{"error: " + ErrNotFound.Error()})
		if n, err := b.Sweep(); n != 1 || err != nil {
			t.Errorf("a sweep after them takes %d sessions, %v; want the one", n, err)
		}
		wantLines(t, "what is left of the session after them", b.staged(t), nil)
		wantLines(t, "a question after them", b.check(t, deep, late, there, empty), []string{stored(deep), stored(late), "conflict Album/02.flac: a file of 300 bytes is there", stored(empty)})
	})
}

// staged is what lies in the folder the library's sessions are in, but for the
// marks and the copies in the library's own.
func (b *receivingBridge) staged(t *testing.T) []string {
	t.Helper()
	at := b.places(b.root)[0].dir
	return slices.DeleteFunc(treeOf(t, at), func(name string) bool { return strings.HasPrefix(name, ".") })
}

// TestACommittedFileHasAnUploadsMode: a received file and its new folder have the
// modes an upload of the console's gives them, whatever the staged file had.
func TestACommittedFileHasAnUploadsMode(t *testing.T) {
	eachStaging(t, func(t *testing.T, b *receivingBridge) {
		f, g := upFile{"Received/01.flac", pattern(1, 100)}, upFile{"Uploaded/01.flac", pattern(2, 100)}
		s := b.send(t, sender, f)
		wantLines(t, "the commit", b.commit(t, s.ID), []string{stored(f)})
		c := mustCreate(t, b.Manager, []FileDecl{{Path: g.path, Size: 100}}, CreateOptions{})
		mustChunk(t, b.Manager, c.ID, fileID(t, c, g.path), 0, g.body)
		if res, err := b.Commit(c.ID); err != nil || res.Committed != 1 {
			t.Fatalf("the console's commit: %+v, %v", res, err)
		}
		for got, want := range map[string]string{f.path: g.path, "Received": "Uploaded"} {
			a, err := os.Stat(b.at(got))
			must(t, err)
			c, err := os.Stat(b.at(want))
			must(t, err)
			if a.Mode() != c.Mode() {
				t.Errorf("%s has mode %v, and %s of the console's %v", got, a.Mode(), want, c.Mode())
			}
		}
	})
}

// TestAReceiptsTimeIsFromBeforeItsFileIsPlaced: received_at is no later than the
// file's coming to its path, however long that takes.
func TestAReceiptsTimeIsFromBeforeItsFileIsPlaced(t *testing.T) {
	eachStaging(t, func(t *testing.T, b *receivingBridge) {
		f := upFile{"Album/01.flac", pattern(1, 3000)}
		s := b.send(t, sender, f)
		rename, before := b.recv.rename, int64(0)
		b.recv.rename = func(from, to string) error {
			before = b.now().UnixNano()
			b.later(time.Minute)
			return rename(from, to)
		}
		wantLines(t, "the commit", b.commit(t, s.ID), []string{stored(f)})
		if rec, ok := b.receiptOf(t, f.path); !ok || rec.ReceivedAt == 0 || rec.ReceivedAt > before || rec.StoredAt <= before {
			t.Errorf("its receipt: %+v, %t; want it received by %d and stored later", rec, ok, before)
		}
	})
}

// TestAnEndedSessionAnswersForTheFileThatIsThereNow: the file a session brought was
// replaced since by one of its size. Its receipt is of the old one, so the commit
// asked again says that a file is there, and not that what was sent is stored.
func TestAnEndedSessionAnswersForTheFileThatIsThereNow(t *testing.T) {
	eachStaging(t, func(t *testing.T, b *receivingBridge) {
		f := upFile{"Album/01.flac", pattern(1, 3000)}
		s := b.send(t, sender, f)
		wantLines(t, "the commit", b.commit(t, s.ID), []string{stored(f)})
		putFile(t, b.at("theirs"), pattern(9, 3000))
		chtimes(t, b.at("theirs"), time.Now().Add(-time.Hour))
		must(t, os.Rename(b.at("theirs"), b.at(f.path)))
		for _, start := range []string{"after its end", "after a restart"} {
			wantLines(t, "the commit asked again "+start, b.commit(t, s.ID), []string{"exists Album/01.flac: a file is there already"})
			b.begin()
			must(t, b.pass(t))
		}
	})
}

// TestAnEndedSessionAnswersForItsOwnBytesAlone: the file a session brought was
// removed, and another session brought a file of its size to the path. What that
// one sent is stored, and what the first one sent is not: its commit, asked again,
// says that a file is there, for as long as the bytes there are not its own.
func TestAnEndedSessionAnswersForItsOwnBytesAlone(t *testing.T) {
	eachStaging(t, func(t *testing.T, b *receivingBridge) {
		mine, other := upFile{"Album/01.flac", pattern(1, 3000)}, upFile{"Album/01.flac", pattern(2, 3000)}
		s := b.send(t, sender, mine)
		wantLines(t, "the commit", b.commit(t, s.ID), []string{stored(mine)})
		for _, c := range []struct {
			what string
			file upFile
			want string
		}{
			{"other bytes", other, "exists Album/01.flac: a file is there already"},
			{"the same bytes", mine, stored(mine)},
		} {
			must(t, os.Remove(b.at(mine.path)))
			res, err := b.Receiver(stranger).Commit(t.Context(), b.send(t, stranger, c.file).ID)
			must(t, err)
			wantLines(t, "the commit of "+c.what, b.said(t, res.Files), []string{stored(c.file)})
			wantLines(t, "the first commit asked again after "+c.what, b.commit(t, s.ID), []string{c.want})
			must(t, b.pass(t))
			if rec, ok := b.receiptOf(t, mine.path); !ok || rec.SHA256 != sumOf(c.file.body) {
				t.Errorf("the receipt after %s and a pass: %+v, %t; want it of them", c.what, rec, ok)
			}
		}
	})
}

// TestAnEndedSessionCountsForNothing: under a library limit, what a session that
// ended holds takes no room from the next, but for the files it brought.
func TestAnEndedSessionCountsForNothing(t *testing.T) {
	eachStaging(t, func(t *testing.T, b *receivingBridge) {
		limit := filepath.Join(t.TempDir(), "limit")
		putFile(t, limit, []byte("10000"))
		b.opts = []Option{WithLibraryLimitFile(limit)}
		b.begin()
		f := upFile{"A/01.flac", pattern(1, 4000)}
		s := b.send(t, sender, f)
		wantLines(t, "the commit", b.commit(t, s.ID), []string{stored(f)})
		if got, err := b.Receiver(sender).Capacity(); err != nil || got.Available == nil || *got.Available != 6000 {
			t.Errorf("the room after it: %+v, %v; want 6000 bytes", got, err)
		}
		rest := upFile{"A/02.flac", pattern(2, 6000)}
		s = b.send(t, sender, rest)
		wantLines(t, "the commit of the rest", b.commit(t, s.ID), []string{stored(rest)})
	})
}

// slowChunk begins a chunk of sender's that brings f's first byte and then nothing,
// until finish, which waits for its end.
func (b *receivingBridge) slowChunk(t *testing.T, s *Session, f upFile) (finish func()) {
	t.Helper()
	from, to := io.Pipe()
	ended, fid := make(chan struct{}), fileID(t, s, f.path)
	go func() {
		defer close(ended)
		_, err := b.Receiver(sender).WriteChunk(s.ID, fid, 0, from, nil, int64(len(f.body)))
		if err != nil {
			t.Errorf("the slow chunk: %v", err)
		}
		_ = from.CloseWithError(io.ErrClosedPipe) // nobody reads what comes past its answer
	}()
	finish = sync.OnceFunc(func() {
		_, _ = to.Write(f.body[1:])
		_ = to.Close()
		waitFor(t, "the end of the slow chunk", ended)
	})
	t.Cleanup(finish)
	within(t, "the slow chunk's first byte", func() { _, _ = to.Write(f.body[:1]) })
	return finish
}

// TestASlowChunkHoldsUpNobodyElsesCommit: with a limit on the library commits take
// turns, and a chunk takes as long as its bytes keep coming. A commit waits for one of
// its own session before it has the turn, and for none that begins beside it, not as it
// clears up either. So somebody else's commit gets through.
func TestASlowChunkHoldsUpNobodyElsesCommit(t *testing.T) {
	was, mine := upFile{"Had/01.flac", pattern(1, 200)}, upFile{"Had/01.flac", pattern(2, 300)}
	f, g := upFile{"New/01.flac", pattern(3, 300)}, upFile{"New/02.flac", pattern(4, 300)}
	limited := func(t *testing.T) *receivingBridge {
		b := newReceivingBridge(t, false, was)
		limit := filepath.Join(t.TempDir(), "limit")
		putFile(t, limit, []byte("1000000"))
		b.opts = []Option{WithLibraryLimitFile(limit)}
		b.begin()
		return b
	}
	anothers := func(t *testing.T, b *receivingBridge) {
		t.Helper()
		c := mustCreate(t, b.Manager, []FileDecl{{Path: "Uploaded/01.flac", Size: 100}}, CreateOptions{})
		mustChunk(t, b.Manager, c.ID, c.Files[0].ID, 0, pattern(5, 100))
		within(t, "somebody else's commit", func() {
			if res, err := b.Commit(c.ID); err != nil || res.Committed != 1 {
				t.Errorf("somebody else's commit: %+v, %v", res, err)
			}
		})
	}
	answered := func(t *testing.T, b *receivingBridge, c *receiversCommit, want ...string) {
		t.Helper()
		waitFor(t, "the commit", c.ended)
		must(t, c.err)
		wantLines(t, "the commit", b.said(t, c.res.Files), want)
	}

	t.Run("that comes as the commit begins", func(t *testing.T) {
		b := limited(t)
		s := b.declare(t, sender, f, g)
		b.sendRest(t, sender, s.ID, g)
		finish := b.slowChunk(t, s, f)
		c := b.commitBeside(t, s.ID, finish)
		waitForWaiter(t, b.locks, s.ID+"/"+fileID(t, s, f.path))
		anothers(t, b)
		finish()
		answered(t, b, c, stored(f), stored(g))
	})
	t.Run("that begins beside it", func(t *testing.T) {
		b := limited(t)
		s := b.declare(t, sender, g, f)
		b.sendRest(t, sender, s.ID, g)
		held, free := b.holdAt(t, "receipt written", 1)
		c := b.commitBeside(t, s.ID, free)
		comesFirst(t, "the first file's receipt", held, c.ended)
		finish := b.slowChunk(t, s, f)
		free()
		anothers(t, b)
		answered(t, b, c, stored(g), "failed "+f.path+": incomplete")
		finish()
		wantLines(t, "the next commit", b.commit(t, s.ID), []string{stored(g), stored(f)})
	})
	t.Run("of a file the library had", func(t *testing.T) {
		b := limited(t)
		s := b.declare(t, sender, mine, g)
		b.sendRest(t, sender, s.ID, g)
		held, free := b.holdAt(t, "receipt written", 1)
		c := b.commitBeside(t, s.ID, free)
		comesFirst(t, "the second file's receipt", held, c.ended)
		finish := b.slowChunk(t, s, mine)
		free()
		answered(t, b, c, "exists "+mine.path+": a file is there already", stored(g))
		anothers(t, b)
		finish()
	})
}

// TestACommitStoppedAnywhereIsTakenUpAgain: the bridge stops at every step from
// the last chunk to the finished list, and starts again, with its last receipts
// and without. Nothing is called stored then that is not on the disk, no file is
// lost or has to be sent again, and the next commit answers for all of them.
func TestACommitStoppedAnywhereIsTakenUpAgain(t *testing.T) {
	one, two := upFile{"Album/01.flac", pattern(1, 3000)}, upFile{"Album/CD 2/01.flac", pattern(2, 4000)}
	for _, c := range []struct {
		step      string // of the second file, or none: before the commit
		elsewhere bool   // a step of a session staged elsewhere alone
		then      string // what is known of the second file at the next start
	}{
		{step: "", then: StateAbsent},
		{step: "copied", elsewhere: true, then: StateAbsent},
		{step: "folders made", then: StateAbsent},
		{step: "renamed", then: StatePresent},
		{step: "synced in place", then: StatePresent},
		{step: "folders synced", then: StatePresent},
		{step: "receipt written", then: StateStored},
		{step: "part removed", elsewhere: true, then: StateStored},
		{step: "list written", then: StateStored},
	} {
		for _, lost := range []bool{false, true} {
			name := cmp.Or(c.step, "before the commit")
			if lost {
				name += ", its receipts lost"
			}
			t.Run(name, func(t *testing.T) {
				eachStaging(t, func(t *testing.T, b *receivingBridge) {
					if c.elsewhere && b.staging == "" {
						return
					}
					s := b.send(t, sender, one, two)
					switch c.step {
					case "":
						b.begin()
					case "list written":
						b.stopAt(t, s.ID, c.step, 1)
					default:
						b.stopAt(t, s.ID, c.step, 2)
					}
					if lost {
						b.newIndex(t)
						b.begin()
					}
					must(t, b.pass(t))
					want := []string{stored(one), "absent " + two.path}
					switch c.then {
					case StatePresent:
						want[1] = "present " + two.path
					case StateStored:
						want[1] = stored(two)
					}
					if c.step == "" {
						want[0] = "absent " + one.path
					} else if lost && c.step != "list written" { // whose list brings them back
						want[0] = "present " + one.path
						want[1] = strings.Replace(want[1], stored(two), "present "+two.path, 1)
					}
					wantLines(t, "a question at the next start", b.check(t, one, two), want)
					if _, err := b.Sweep(); err != nil {
						t.Error(err)
					}
					wantLines(t, "the next commit", b.commit(t, s.ID), []string{stored(one), stored(two)})
					wantLines(t, "a question after it", b.check(t, one, two), []string{stored(one), stored(two)})
					wantFile(t, b.at(one.path), one.body)
					wantFile(t, b.at(two.path), two.body)
					wantLines(t, "the library", b.music(t), []string{"Album", "Album/01.flac", "Album/CD 2", "Album/CD 2/01.flac"})
					b.later(endedLife + 48*time.Hour)
					if _, err := b.Sweep(); err != nil {
						t.Error(err)
					}
					wantLines(t, "what is staged in the end", treeOf(t, b.at(StagingDirName)), nil)
					wantLines(t, "the commit in the end", b.commit(t, s.ID), []string{"error: " + ErrNotFound.Error()})
				})
			})
		}
	}
}

// TestACommitTheBridgeEndsIsTakenUpAgain: the bridge's own context ends at every
// step of the first file. The commit answers that it was stopped, and says nothing
// of any file; a file that landed has its receipt all the same.
func TestACommitTheBridgeEndsIsTakenUpAgain(t *testing.T) {
	one, two := upFile{"Album/01.flac", pattern(1, 3000)}, upFile{"Album/02.flac", pattern(2, 4000)}
	for _, step := range []string{"", "copied", "folders made", "renamed", "synced in place", "folders synced", "receipt written", "part removed"} {
		t.Run(cmp.Or(step, "before the first byte"), func(t *testing.T) {
			eachStaging(t, func(t *testing.T, b *receivingBridge) {
				if (step == "copied" || step == "part removed") && b.staging == "" {
					return
				}
				s := b.send(t, sender, one, two)
				ctx, end := context.WithCancel(t.Context())
				defer end()
				b.recv.step = func(name string) {
					if name == step {
						end()
					}
				}
				first := stored(one)
				if step == "" {
					end()
					first = "absent " + one.path
				}
				if res, err := b.Receiver(sender).Commit(ctx, s.ID); res != nil || !errors.Is(err, context.Canceled) {
					t.Errorf("the stopped commit: %+v, %v; want its context's end alone", res, err)
				}
				b.begin()
				wantLines(t, "a question at the next start", b.check(t, one, two), []string{first, "absent " + two.path})
				wantLines(t, "the next commit", b.commit(t, s.ID), []string{stored(one), stored(two)})
			})
		})
	}
}

// TestAFileOfAnotherProgramsStays: another program puts its own file at the path
// just before the rename, just after it, or once what was placed there is synced, one
// of the same size too. It stays as it was, what was sent is not called stored, and no
// receipt is of it.
func TestAFileOfAnotherProgramsStays(t *testing.T) {
	f := upFile{"Album/01.flac", pattern(1, 3000)}
	for _, c := range []struct {
		name string
		step string // of the commit, or none: as it makes the rename
		size int
		says string
		then string
	}{
		{"before, of the same size", "", 3000, "exists Album/01.flac: a file came to this path meanwhile", "present Album/01.flac"},
		{"before, of another size", "", 10, "exists Album/01.flac: a file came to this path meanwhile", "conflict Album/01.flac: a file of 10 bytes is there"},
		{"after, of the same size", "renamed", 3000, "exists Album/01.flac: another file came to this path", "present Album/01.flac"},
		{"after, of another size", "renamed", 10, "exists Album/01.flac: another file came to this path", "conflict Album/01.flac: a file of 10 bytes is there"},
		{"after its sync, of the same size", "synced in place", 3000, "exists Album/01.flac: another file came to this path", "present Album/01.flac"},
		{"after its sync, of another size", "synced in place", 10, "exists Album/01.flac: another file came to this path", "conflict Album/01.flac: a file of 10 bytes is there"},
	} {
		t.Run(c.name, func(t *testing.T) {
			eachStaging(t, func(t *testing.T, b *receivingBridge) {
				s := b.send(t, sender, f)
				theirs, at := pattern(9, c.size), b.at(f.path)
				b.recv.step = func(step string) {
					if step == c.step {
						putFile(t, at+".theirs", theirs)
						chtimes(t, at+".theirs", time.Now().Add(time.Second)) // the clock of a file can be coarse
						must(t, os.Rename(at+".theirs", at))
					}
				}
				rename := b.recv.rename
				b.recv.rename = func(from, to string) error {
					b.recv.step("")
					return rename(from, to)
				}
				wantLines(t, "the commit", b.commit(t, s.ID), []string{c.says})
				wantFile(t, at, theirs)
				if rec, ok := b.receiptOf(t, f.path); ok {
					t.Errorf("it has a receipt: %+v", rec)
				}
				wantLines(t, "a question about it", b.check(t, f), []string{c.then})
				wantLines(t, "the commit asked again", b.commit(t, s.ID), []string{"exists Album/01.flac: a file is there already"})
			})
		})
	}
}

// TestAFileThatIsThereAlready: whatever is at the path stays as it is. It is
// called stored only where the session's own whole file is byte for byte the one
// that is there, which is how a file that landed as the bridge stopped is found.
func TestAFileThatIsThereAlready(t *testing.T) {
	f := upFile{"Album/01.flac", pattern(1, 3000)}
	was := time.Now().Add(-time.Hour)
	for _, c := range []struct {
		name string
		put  func(t *testing.T, b *receivingBridge, at string)
		want string
	}{
		{"the same bytes", func(t *testing.T, _ *receivingBridge, at string) { putFile(t, at, f.body); chtimes(t, at, was) }, stored(f)},
		{"other bytes of that size", func(t *testing.T, _ *receivingBridge, at string) { putFile(t, at, pattern(2, 3000)) }, "exists Album/01.flac: a file is there already"},
		{"a longer file", func(t *testing.T, _ *receivingBridge, at string) { putFile(t, at, pattern(1, 3001)) }, "exists Album/01.flac: a file is there already"},
		{"a folder", func(t *testing.T, _ *receivingBridge, at string) { must(t, os.MkdirAll(at, 0o755)) }, "exists Album/01.flac: a folder or a link is there"},
		{"a link to the same bytes", func(t *testing.T, b *receivingBridge, at string) {
			putFile(t, b.at("Else/01.flac"), f.body)
			must(t, os.Mkdir(filepath.Dir(at), 0o755))
			linkOrSkip(t, b.at("Else/01.flac"), at)
		}, "exists Album/01.flac: a folder or a link is there"},
		{"a link to nothing", func(t *testing.T, b *receivingBridge, at string) {
			must(t, os.Mkdir(filepath.Dir(at), 0o755))
			linkOrSkip(t, b.at("Nowhere"), at)
		}, "exists Album/01.flac: a folder or a link is there"},
		{"a file for its folder", func(t *testing.T, b *receivingBridge, _ string) { putFile(t, b.at("Album"), nil) }, "failed Album/01.flac: a file or a link is where one of its folders would be"},
		{"a link for its folder", func(t *testing.T, b *receivingBridge, _ string) {
			must(t, os.Mkdir(b.at("Else"), 0o755))
			linkOrSkip(t, b.at("Else"), b.at("Album"))
		}, "failed Album/01.flac: a file or a link is where one of its folders would be"},
		{"what another session brought", func(t *testing.T, b *receivingBridge, _ string) {
			wantLines(t, "the other session's commit", b.commit(t, b.send(t, sender, f).ID), []string{stored(f)})
		}, "exists Album/01.flac: a file is there already"},
	} {
		t.Run(c.name, func(t *testing.T) {
			eachStaging(t, func(t *testing.T, b *receivingBridge) {
				s := b.send(t, sender, f)
				c.put(t, b, b.at(f.path))
				before, look := b.music(t), func() string {
					info, err := os.Lstat(b.at(f.path))
					if err != nil {
						return ""
					}
					return info.Mode().String() + info.ModTime().String()
				}
				were := look()
				wantLines(t, "the commit", b.commit(t, s.ID), []string{c.want})
				wantLines(t, "the library after it", b.music(t), before)
				if are := look(); are != were {
					t.Errorf("what is at the path was %q, and is %q", were, are)
				}
			})
		})
	}
}

// askedContext tells the test each time it is asked whether it has ended, as it is
// before every block that is read.
type askedContext struct {
	context.Context
	asked func()
}

func (c askedContext) Err() error { c.asked(); return c.Context.Err() }

// TestAFileThatChangesWhileItIsReadHasNoReceipt: the file at the path has the
// bytes of the session's own as it is opened, and another program writes to it, or
// puts another of its size there, half way through the reading or as that ends. It
// is called there, and is no more than present.
func TestAFileThatChangesWhileItIsReadHasNoReceipt(t *testing.T) {
	f := upFile{"Album/01.flac", pattern(1, copied)}
	for name, change := range map[string]func(t *testing.T, at string){
		"written to where it was read already": func(t *testing.T, at string) {
			w, err := os.OpenFile(at, os.O_WRONLY, 0)
			must(t, err)
			_, err = w.WriteAt([]byte("other"), 0)
			must(t, errors.Join(err, w.Close()))
			chtimes(t, at, time.Now().Add(time.Second)) // the clock of a file can be coarse
		},
		"another of its size in its place": func(t *testing.T, at string) {
			if runtime.GOOS == "windows" {
				t.Skip("Windows lets nothing take the place of a file that is open for reading")
			}
			putFile(t, at+".theirs", pattern(2, copied))
			must(t, os.Rename(at+".theirs", at))
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newReceivingBridge(t, false)
			s := b.send(t, sender, f)
			at := b.at(f.path)
			there := func() {
				putFile(t, at, f.body)
				chtimes(t, at, time.Now().Add(-time.Hour))
			}
			// Half way: asked of the reading alone, since the index asks a commit's
			// context too, on a goroutine of its own.
			there()
			reads, rec := 0, manifest.UploadReceipt{Root: b.root, Path: f.path, Size: copied, SHA256: sumOf(f.body)}
			err := b.syncThere(askedContext{t.Context(), func() {
				if reads++; reads == 3 { // after two of its blocks
					change(t, at)
				}
			}}, &rec, true)
			if !errors.Is(err, errPartChanged) || reads < 4 {
				t.Errorf("a file that changes at block 3 of %d: %v, want errPartChanged", reads, err)
			}

			there()
			b.disk.breaks(func(name string) error {
				if name == at { // it has been read
					change(t, at)
				}
				return nil
			})
			wantLines(t, "the commit", b.commit(t, s.ID), []string{"exists Album/01.flac: a file is there already"})
			wantLines(t, "a question about it", b.check(t, f), []string{"present Album/01.flac"})
		})
	}
}

// TestStorageThatLosesTheRenameKeepsTheStagedFile: the rename that replaces
// nothing answered as the session was made, and is not there at its commit. The
// file is not brought in another way, it fails, and its bytes stay for a commit
// that has the rename again.
func TestStorageThatLosesTheRenameKeepsTheStagedFile(t *testing.T) {
	eachStaging(t, func(t *testing.T, b *receivingBridge) {
		f := upFile{"Album/01.flac", pattern(1, 3000)}
		s := b.send(t, sender, f)
		healthy := b.recv.rename
		b.recv.rename = func(from, to string) error {
			return &os.LinkError{Op: "rename", Old: from, New: to, Err: fsutil.ErrNoReplaceUnsupported}
		}
		wantLines(t, "the commit", b.commit(t, s.ID), []string{"failed Album/01.flac: " + errCannotPlace.Error()})
		wantLines(t, "the library", b.music(t), []string{"Album"})
		wantLines(t, "the session", b.held(t, s.ID), []string{"Album/01.flac 3000/3000 whole"})
		b.recv.rename = healthy
		wantLines(t, "the commit once it is back", b.commit(t, s.ID), []string{stored(f)})
	})
}

// TestAFolderThatCannotBeSyncedLeavesItsFileReceived: the sync of the file's own
// folder, of a new one above it and of the library's own folder. The file is
// received and not stored, in the commit, in a question, and after a restart, and
// its session has ended all the same. Once the disk syncs again, a question or the
// next pass calls it stored, and so then does the ended session.
func TestAFolderThatCannotBeSyncedLeavesItsFileReceived(t *testing.T) {
	f := upFile{"Artist/Album/01.flac", pattern(1, 3000)}
	for _, folder := range []string{"Artist/Album", "Artist", ""} {
		for _, asks := range []bool{false, true} {
			name := "of " + cmp.Or(folder, "the library")
			if asks {
				name += ", mended by a question"
			}
			t.Run(name, func(t *testing.T) {
				eachStaging(t, func(t *testing.T, b *receivingBridge) {
					s := b.send(t, sender, f)
					b.disk.breaks(func(name string) error {
						if name == b.at(folder) {
							return badDisk(name)
						}
						return nil
					})
					want := []string{received(f, whyBad)}
					wantLines(t, "the commit", b.commit(t, s.ID), want)
					wantLines(t, "a question", b.check(t, f), want)
					b.begin()
					if err := b.pass(t); !errors.Is(err, syscall.EIO) {
						t.Errorf("the pass at the next start: %v, want what the disk says", err)
					}
					wantLines(t, "a question after a restart", b.check(t, f), want)
					wantLines(t, "the commit asked again", b.commit(t, s.ID), want)
					if rec, ok := b.receiptOf(t, f.path); !ok || rec.StoredAt != 0 || rec.ReceivedAt == 0 {
						t.Errorf("its receipt: %+v, %t; want one that is not stored", rec, ok)
					}

					b.disk.breaks(nil)
					if !asks {
						must(t, b.pass(t))
						if rec, ok := b.receiptOf(t, f.path); !ok || rec.StoredAt == 0 {
							t.Errorf("its receipt after the next pass: %+v, %t; want it stored", rec, ok)
						}
					}
					wantLines(t, "a question once the disk is well", b.check(t, f), []string{stored(f)})
					wantLines(t, "the commit asked again then", b.commit(t, s.ID), []string{stored(f)})
				})
			})
		}
	}
}

// TestAFileThatCannotBeSyncedHasNoReceipt: a second sync can succeed over bytes the
// first one lost. So a staged file whose sync failed once is sent again, a copy
// whose sync failed is made again, and a file that lay at the path already is only
// said to be there, however often it is asked while the bridge runs.
func TestAFileThatCannotBeSyncedHasNoReceipt(t *testing.T) {
	f := upFile{"Album/01.flac", pattern(1, 3000)}
	failed := func(b *receivingBridge) []string {
		if b.staging != "" {
			return []string{"failed Album/01.flac: " + errCopyLost.Error()}
		}
		return []string{"failed Album/01.flac: " + errNotSynced.Error()}
	}
	fails := func(b *receivingBridge, times int) {
		b.disk.breaks(func(name string) error {
			if info, err := os.Stat(name); err != nil || info.IsDir() || times == 0 {
				return nil
			}
			times--
			return badDisk(name)
		})
	}
	t.Run("once", func(t *testing.T) {
		eachStaging(t, func(t *testing.T, b *receivingBridge) {
			s := b.send(t, sender, f)
			fails(b, 1)
			wantLines(t, "the commit", b.commit(t, s.ID), failed(b))
			wantLines(t, "the library", b.music(t), nil)
			if b.staging == "" {
				wantLines(t, "the session", b.held(t, s.ID), []string{"Album/01.flac 0/3000"})
				wantLines(t, "the next commit", b.commit(t, s.ID), []string{"failed Album/01.flac: incomplete"})
				b.sendRest(t, sender, s.ID, f)
			} else {
				wantLines(t, "the session", b.held(t, s.ID), []string{"Album/01.flac 3000/3000 whole"})
			}
			wantLines(t, "the commit in the end", b.commit(t, s.ID), []string{stored(f)})
		})
	})
	t.Run("for good", func(t *testing.T) {
		eachStaging(t, func(t *testing.T, b *receivingBridge) {
			s := b.send(t, sender, f)
			fails(b, -1)
			for range 3 {
				wantLines(t, "a commit", b.commit(t, s.ID), failed(b))
				b.sendRest(t, sender, s.ID, f)
			}
			wantLines(t, "a question", b.check(t, f), []string{"absent Album/01.flac"})
			if rec, ok := b.receiptOf(t, f.path); ok {
				t.Errorf("it has a receipt: %+v", rec)
			}
		})
	})
	t.Run("of a file that was there", func(t *testing.T) {
		eachStaging(t, func(t *testing.T, b *receivingBridge) {
			there := []string{"exists Album/01.flac: a file is there already"}
			putFile(t, b.at(f.path), f.body)
			fails(b, 1)
			wantLines(t, "the commit", b.commit(t, b.send(t, sender, f).ID), there)
			wantLines(t, "another session's commit", b.commit(t, b.send(t, sender, f).ID), there)
			wantLines(t, "a question", b.check(t, f), []string{"present Album/01.flac"})
			if rec, ok := b.receiptOf(t, f.path); ok {
				t.Errorf("it has a receipt: %+v", rec)
			}
		})
	})
}

// breaksAt has the syncs of the file rel fail where the library has it, and nothing
// else.
func (b *receivingBridge) breaksAt(rel string) {
	b.disk.breaks(func(name string) error {
		if name == b.at(rel) {
			return badDisk(name)
		}
		return nil
	})
}

// unsynced is why a file that this commit brought in is only there.
const unsynced = "it is in its place now, but the disk did not take its bytes"

// receiptsTold is the index of a bridge, and tells the test of each receipt first.
type receiptsTold struct {
	Receipts
	told func()
}

func (r receiptsTold) PutUploadReceipt(ctx context.Context, rec manifest.UploadReceipt) error {
	r.told()
	return r.Receipts.PutUploadReceipt(ctx, rec)
}

// TestAFileIsSyncedOnceMoreWhereItLanded: storage can write the entry of a file's new
// name with no size and no place of its bytes, and add both only as the file itself is
// written next, which no sync of a folder does: FAT does, under Linux. So a file is
// synced again once it has its name in the library, then its folders are, and then it
// has its receipt.
func TestAFileIsSyncedOnceMoreWhereItLanded(t *testing.T) {
	eachStaging(t, func(t *testing.T, b *receivingBridge) {
		f := upFile{"Album/01.flac", pattern(1, 3000)}
		s := b.send(t, sender, f)
		var steps []string
		b.disk.breaks(func(name string) error {
			rel, err := filepath.Rel(b.root, name)
			steps = append(steps, "sync "+filepath.ToSlash(rel))
			return err
		})
		rename := b.recv.rename
		b.recv.rename = func(from, to string) error {
			steps = []string{"rename"} // what came before was the staged file's
			return rename(from, to)
		}
		b.receipts = receiptsTold{b.receipts, func() { steps = append(steps, "receipt") }}
		wantLines(t, "the commit", b.commit(t, s.ID), []string{stored(f)})
		wantLines(t, "from the rename on", steps, []string{"rename", "sync Album/01.flac", "sync Album", "sync .", "receipt"})
	})
}

// TestAFileThatDoesNotSyncWhereItLandedIsOnlyThere: the sync of a file fails that this
// commit has just brought in. Its bytes stay where they are, and the library is told of
// them, but nothing calls them stored or received, then or after a restart, though a
// sync would succeed now: a question, the next commit, another session, a pass, and the
// session once it has ended. Sent again once it is gone, the file is stored.
func TestAFileThatDoesNotSyncWhereItLandedIsOnlyThere(t *testing.T) {
	eachStaging(t, func(t *testing.T, b *receivingBridge) {
		f, late := upFile{"Album/01.flac", pattern(1, 3000)}, upFile{"Album/02.flac", pattern(2, 3000)}
		s := b.declare(t, sender, f, late)
		b.sendRest(t, sender, s.ID, f)
		b.breaksAt(f.path)
		res, err := b.Receiver(sender).Commit(t.Context(), s.ID)
		must(t, err)
		wantLines(t, "the commit", b.said(t, res.Files), []string{"exists Album/01.flac: " + unsynced, "failed Album/02.flac: incomplete"})
		wantLines(t, "the folders to scan", res.ScanDirs, []string{"Album"})
		wantLines(t, "the session", b.held(t, s.ID), []string{"Album/01.flac 0/3000", "Album/02.flac 0/3000"})

		b.disk.breaks(nil)
		there := "exists Album/01.flac: a file is there already"
		for _, when := range []string{"", " after a restart"} {
			wantLines(t, "a question"+when, b.check(t, f), []string{"present Album/01.flac"})
			wantLines(t, "the next commit"+when, b.commit(t, s.ID), []string{there, "failed Album/02.flac: incomplete"})
			wantLines(t, "another session's commit"+when, b.commit(t, b.send(t, sender, f).ID), []string{there})
			b.begin()
			must(t, b.pass(t))
		}
		b.sendRest(t, sender, s.ID, late)
		for _, what := range []string{"the commit once the rest was sent", "the commit asked again"} {
			wantLines(t, what, b.commit(t, s.ID), []string{there, stored(late)})
		}
		wantFile(t, b.at(f.path), f.body)
		if rec, ok := b.receiptOf(t, f.path); ok {
			t.Errorf("it has a receipt: %+v", rec)
		}
		must(t, os.Remove(b.at(f.path)))
		wantLines(t, "the commit that brings it again", b.commit(t, b.send(t, sender, f).ID), []string{stored(f)})
	})
}

// TestAFileThatFailedToSyncIsComparedNoSecondTime: a file was at the path and its sync
// failed as a session compared it, or as one had brought it in, and the database does
// not take that this is written down. No session gets it as stored while the bridge
// runs, under another spelling of its path neither, and its own session, which another
// file keeps going, does not after a restart either: it holds the file no more.
func TestAFileThatFailedToSyncIsComparedNoSecondTime(t *testing.T) {
	f, late := upFile{"Album/01.flac", pattern(1, 3000)}, upFile{"Album/02.flac", pattern(2, 3000)}
	there, want := "exists Album/01.flac: a file is there already", "failed Album/02.flac: incomplete"
	for _, c := range []struct {
		name string
		had  bool // it was there before
		says string
	}{
		{"one that was there", true, there},
		{"one the session brought", false, "exists Album/01.flac: " + unsynced},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newReceivingBridge(t, false)
			if c.had {
				putFile(t, b.at(f.path), f.body)
			}
			s := b.declare(t, sender, f, late)
			b.sendRest(t, sender, s.ID, f)
			b.breaksAt(f.path)
			refused := errors.New("database is locked (/a/path/on/this/host)")
			b.keeps.refuse.Store(&refused)
			wantLines(t, "the commit", b.commit(t, s.ID), []string{c.says, want})
			wantLines(t, "the session", b.held(t, s.ID), []string{"Album/01.flac 0/3000", "Album/02.flac 0/3000"})
			b.disk.breaks(nil)
			wantLines(t, "another session's commit", b.commit(t, b.send(t, sender, f).ID), []string{there})
			// One file under both spellings, as storage that tells no case has it.
			was, err := os.Stat(b.at(f.path))
			must(t, err)
			other := upFile{"ALBUM/01.FLAC", f.body}
			putFile(t, b.at(other.path), other.body)
			chtimes(t, b.at(other.path), was.ModTime())
			wantLines(t, "the commit of another spelling", b.commit(t, b.send(t, sender, other).ID), []string{"exists ALBUM/01.FLAC: a file is there already"})
			b.begin() // which forgets what failed
			b.keeps.refuse.Store(nil)
			b.sendRest(t, sender, s.ID, late)
			wantLines(t, "the next commit", b.commit(t, s.ID), []string{there, stored(late)})
		})
	}
}

// TestAStartOverThatCannotBeWrittenDownIsLogged: a file's sync failed in its place, and
// that its session holds it no more cannot be written down. No answer says so, so the
// log does, and names no path of the host.
func TestAStartOverThatCannotBeWrittenDownIsLogged(t *testing.T) {
	for name, spoil := range map[string]func(t *testing.T, b *receivingBridge, session string){
		"the library reads as away": func(_ *testing.T, b *receivingBridge, _ string) {
			guard := b.rootGuard
			b.rootGuard = func([]string) error { b.rootGuard = guard; return manifest.ErrRootNotMounted }
		},
		"its folder takes nothing": func(t *testing.T, _ *receivingBridge, session string) { chmodOrSkip(t, session, 0o500) },
	} {
		t.Run(name, func(t *testing.T) {
			b := newReceivingBridge(t, false)
			f, late := upFile{"Album/01.flac", pattern(1, 3000)}, upFile{"Album/02.flac", pattern(2, 3000)}
			s := b.declare(t, sender, f, late)
			b.sendRest(t, sender, s.ID, f)
			b.disk.breaks(func(name string) error {
				if name != b.at(f.path) {
					return nil
				}
				spoil(t, b, filepath.Dir(b.partPath(b.root, s.ID, fileID(t, s, f.path))))
				return badDisk(name)
			})
			log := loggingtest.Record(t)
			wantLines(t, "the commit", b.commit(t, s.ID), []string{"exists Album/01.flac: " + unsynced, "failed Album/02.flac: incomplete"})
			wantLines(t, "the session", b.held(t, s.ID), []string{"Album/01.flac 3000/3000 whole", "Album/02.flac 0/3000"})
			said := log.Lines("that a file starts over could not be written down")
			if len(said) != 1 || !strings.Contains(said[0], "session="+s.ID+" path="+f.path+" err=") {
				t.Errorf("the log says %q, want one line with the session and the file", said)
			}
			if got := log.Carrying(b.root); len(got) != 0 {
				t.Errorf("a path of the host is in the log: %q", got)
			}
		})
	}
}

// TestAFileThatCannotBeReadJustNowIsLookedAtAgain: the bridge has no handle left for a
// file that is at the path, one it has just brought there too, or cannot read it to its
// end. That passes, so the file has failed and its session stays, and the next commit
// answers for it with nothing sent again. That the bridge may not read a file lasts, and
// such a file is there.
func TestAFileThatCannotBeReadJustNowIsLookedAtAgain(t *testing.T) {
	f := upFile{"Album/01.flac", pattern(1, 3000)}
	noHandle := func(name string) (*os.File, error) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: syscall.EMFILE}
	}
	for _, c := range []struct {
		name string
		had  bool // it was there before
		open func(name string) (*os.File, error)
		why  string
	}{
		{"no handle for one that was there", true, noHandle, "open: " + syscall.EMFILE.Error()},
		{"no handle for one just brought in", false, noHandle, "open: " + syscall.EMFILE.Error()},
		{"no reading of one that was there", true, func(name string) (*os.File, error) { return os.OpenFile(name, os.O_WRONLY, 0) }, "read: " + syscall.EBADF.Error()},
	} {
		t.Run(c.name, func(t *testing.T) {
			if runtime.GOOS == "windows" && strings.HasPrefix(c.why, "read") {
				t.Skip("Windows says of a handle that is not for reading that access is denied")
			}
			eachStaging(t, func(t *testing.T, b *receivingBridge) {
				if c.had {
					putFile(t, b.at(f.path), f.body)
				}
				s := b.send(t, sender, f)
				healthy, failed := b.recv.open, false
				b.recv.open = func(name string) (*os.File, error) {
					if name != b.at(f.path) || failed {
						return healthy(name)
					}
					failed = true
					return c.open(name)
				}
				wantLines(t, "the commit", b.commit(t, s.ID), []string{"failed Album/01.flac: " + c.why})
				wantLines(t, "a question", b.check(t, f), []string{"present Album/01.flac"})
				wantLines(t, "the session", b.held(t, s.ID), []string{"Album/01.flac 3000/3000 whole"})
				wantLines(t, "the next commit", b.commit(t, s.ID), []string{stored(f)})
			})
		})
	}
	t.Run("one the bridge may not read", func(t *testing.T) {
		eachStaging(t, func(t *testing.T, b *receivingBridge) {
			putFile(t, b.at(f.path), f.body)
			chmodOrSkip(t, b.at(f.path), 0)
			s := b.send(t, sender, f)
			for _, what := range []string{"the commit", "the commit asked again"} {
				wantLines(t, what, b.commit(t, s.ID), []string{"exists Album/01.flac: a file is there already"})
			}
		})
	})
}

// TestAFileWhoseSyncFailedIsNotStoredAfterARestart: a file was at the path, and its
// sync failed as a session compared it. The bridge starts again, the machine does
// not, and a sync that succeeds now can be one over bytes the first has lost. So the
// file is there and no more, to a question, to another session, and to one that
// brought it here before and has ended, whose receipt is lost. No pass changes that.
// Another file that comes to the path is stored.
func TestAFileWhoseSyncFailedIsNotStoredAfterARestart(t *testing.T) {
	eachStaging(t, func(t *testing.T, b *receivingBridge) {
		f := upFile{"Album/01.flac", pattern(1, 3000)}
		there := []string{"exists Album/01.flac: a file is there already"}
		ended := b.send(t, sender, f)
		wantLines(t, "the commit that brings it", b.commit(t, ended.ID), []string{stored(f)})
		b.newIndex(t)
		b.begin()
		b.breaksAt(f.path)
		wantLines(t, "another session's commit", b.commit(t, b.send(t, sender, f).ID), there)
		b.disk.breaks(nil)
		b.begin()
		must(t, b.pass(t))
		wantLines(t, "a question after a restart", b.check(t, f), []string{"present Album/01.flac"})
		wantLines(t, "a third session's commit", b.commit(t, b.send(t, sender, f).ID), there)
		wantLines(t, "the ended session's commit asked again", b.commit(t, ended.ID), there)
		if rec, ok := b.receiptOf(t, f.path); ok {
			t.Errorf("it has a receipt: %+v", rec)
		}
		must(t, os.Remove(b.at(f.path)))
		wantLines(t, "a question once it is gone", b.check(t, f), []string{"absent Album/01.flac"})
		wantLines(t, "the commit that brings it again", b.commit(t, b.send(t, sender, f).ID), []string{stored(f)})
	})
}

// TestAStagedFileThatFailedToSyncIsSyncedNoSecondTime: the staged file's sync fails,
// and that it starts over cannot be written down, since the library reads as away
// just then. The session still has it whole. The next commit does not take it all
// the same, writes down that it starts over, and lands it once it was sent again.
func TestAStagedFileThatFailedToSyncIsSyncedNoSecondTime(t *testing.T) {
	b := newReceivingBridge(t, false)
	f := upFile{"Album/01.flac", pattern(1, 3000)}
	s := b.send(t, sender, f)
	guard, failed := b.rootGuard, 0
	b.disk.breaks(func(name string) error {
		if name != b.partPath(b.root, s.ID, fileID(t, s, f.path)) || failed != 0 {
			return nil
		}
		failed++
		return badDisk(name)
	})
	b.rootGuard = func(paths []string) error {
		if failed == 1 {
			failed++
			return manifest.ErrRootNotMounted
		}
		return guard(paths)
	}
	wantLines(t, "the commit", b.commit(t, s.ID), []string{"failed Album/01.flac: the library folder reads as a volume that is not mounted; try again once it is"})
	wantLines(t, "the session", b.held(t, s.ID), []string{"Album/01.flac 3000/3000 whole"})
	wantLines(t, "the next commit", b.commit(t, s.ID), []string{"failed Album/01.flac: " + errNotSynced.Error()})
	wantLines(t, "the session then", b.held(t, s.ID), []string{"Album/01.flac 0/3000"})
	b.sendRest(t, sender, s.ID, f)
	wantLines(t, "the commit in the end", b.commit(t, s.ID), []string{stored(f)})
}

// TestAStagedFileThatChangedStartsOver: the staged file has its size and other
// bytes than were sent, or it is gone. It does not land, and is sent again.
func TestAStagedFileThatChangedStartsOver(t *testing.T) {
	f := upFile{"Album/01.flac", pattern(1, 3000)}
	for name, c := range map[string]struct {
		spoil func(part string) error
		why   error
	}{
		"other bytes of its size": {func(part string) error { return os.WriteFile(part, pattern(2, 3000), 0o600) }, errPartChanged},
		"cut short":               {func(part string) error { return os.Truncate(part, 10) }, errPartChanged},
		"grown":                   {func(part string) error { return os.WriteFile(part, pattern(1, 3001), 0o600) }, errPartChanged},
		"gone":                    {os.Remove, errPartGone},
	} {
		t.Run(name, func(t *testing.T) {
			eachStaging(t, func(t *testing.T, b *receivingBridge) {
				s := b.send(t, sender, f)
				must(t, c.spoil(b.partPath(b.root, s.ID, fileID(t, s, f.path))))
				wantLines(t, "the commit", b.commit(t, s.ID), []string{"failed Album/01.flac: " + c.why.Error()})
				wantLines(t, "the library", b.music(t), nil)
				wantLines(t, "the session", b.held(t, s.ID), []string{"Album/01.flac 0/3000"})
				b.sendRest(t, sender, s.ID, f)
				wantLines(t, "the commit in the end", b.commit(t, s.ID), []string{stored(f)})
			})
		})
	}
}

// TestAStagedFileWrittenToAsItIsReadStartsOver: the staged file is read as it was
// sent, and another program writes to it before it is synced. Its size stays, and
// its bytes are no longer the ones its digest names. It does not land, and is sent
// again. Where that befalls the copy of a file that is staged elsewhere, nothing is
// sent again: the next commit makes another copy.
func TestAStagedFileWrittenToAsItIsReadStartsOver(t *testing.T) {
	eachStaging(t, func(t *testing.T, b *receivingBridge) {
		f := upFile{"Album/01.flac", pattern(1, 3000)}
		says, held := errPartChanged, "Album/01.flac 0/3000"
		if b.staging != "" {
			says, held = errCopyLost, "Album/01.flac 3000/3000 whole"
		}
		s := b.send(t, sender, f)
		writes := 0
		b.disk.breaks(func(name string) error { // a file has been read by then
			if info, err := os.Stat(name); err != nil || !info.Mode().IsRegular() {
				return err
			}
			writes++
			w, err := os.OpenFile(name, os.O_WRONLY, 0)
			must(t, err)
			_, err = w.WriteAt([]byte("other"), 0)
			must(t, errors.Join(err, w.Close()))
			chtimes(t, name, time.Now().Add(time.Second)) // the clock of a file can be coarse
			return nil
		})
		wantLines(t, "the commit", b.commit(t, s.ID), []string{"failed Album/01.flac: " + says.Error()})
		wantLines(t, "the library", b.music(t), nil)
		wantLines(t, "the session", b.held(t, s.ID), []string{held})
		if writes != 1 {
			t.Errorf("it was written to %d times, want once", writes)
		}
		b.disk.breaks(nil)
		b.sendRest(t, sender, s.ID, f)
		wantLines(t, "the commit in the end", b.commit(t, s.ID), []string{stored(f)})
	})
}

// TestAReceiptThatIsRefusedLeavesTheFile: the database takes no receipt. The file
// has landed and stays, its answer is a failure with no word of the database's,
// and the next commit finds it by reading it: nothing is sent or placed again.
func TestAReceiptThatIsRefusedLeavesTheFile(t *testing.T) {
	eachStaging(t, func(t *testing.T, b *receivingBridge) {
		f := upFile{"Album/01.flac", pattern(1, 3000)}
		s := b.send(t, sender, f)
		refused := errors.New("database is locked (/a/path/on/this/host)")
		b.keeps.refuse.Store(&refused)
		want := []string{"failed Album/01.flac: " + errNoReceipt.Error()}
		wantLines(t, "the commit", b.commit(t, s.ID), want)
		placed, err := os.Stat(b.at(f.path))
		must(t, err)
		wantLines(t, "a question", b.check(t, f), []string{"present Album/01.flac"})
		wantLines(t, "the next commit", b.commit(t, s.ID), want)
		b.keeps.refuse.Store(nil)
		b.recv.rename = func(string, string) error { t.Error("the file is placed again"); return nil }
		wantLines(t, "the commit once it takes one", b.commit(t, s.ID), []string{stored(f)})
		if now, err := os.Stat(b.at(f.path)); err != nil || !os.SameFile(now, placed) || !now.ModTime().Equal(placed.ModTime()) {
			t.Errorf("the file is not the one that was placed: %v, %v", now, err)
		}
	})
}

// TestAListThatCannotBeWrittenKeepsTheSession: every file is in the library and
// the list that says so cannot be written. The commit says that it is to be asked
// again, and what the library gained; the session stays, and its next commit gives
// the list.
func TestAListThatCannotBeWrittenKeepsTheSession(t *testing.T) {
	eachStaging(t, func(t *testing.T, b *receivingBridge) {
		f := upFile{"Album/01.flac", pattern(1, 3000)}
		s := b.send(t, sender, f)
		b.recv.durable = func(string, string, []byte, string) error { return syscall.ENOSPC }
		for range 2 {
			res, err := b.Receiver(sender).Commit(t.Context(), s.ID)
			if !errors.Is(err, ErrNotEnded) || res == nil {
				t.Fatalf("the commit: %+v, %v; want ErrNotEnded and what landed", res, err)
			}
			wantLines(t, "what landed", b.said(t, res.Files), []string{stored(f)})
			wantLines(t, "the folders to scan", res.ScanDirs, []string{"Album"})
			if list, err := b.Receiver(sender).List(); err != nil || len(list) != 1 {
				t.Errorf("the sessions: %+v, %v; want the one", list, err)
			}
		}
		b.begin()
		wantLines(t, "the commit once it can be written", b.commit(t, s.ID), []string{stored(f)})
		if list, err := b.Receiver(sender).List(); err != nil || len(list) != 0 {
			t.Errorf("the sessions then: %+v, %v; want none", list, err)
		}
		wantLines(t, "the commit asked again", b.commit(t, s.ID), []string{stored(f)})
	})
}

// TestAListThatLandedUnsyncedEndsNoSession: the finished list is in the session's
// folder, and that folder cannot be synced, so a power cut can take the list back.
// It ends no session: every commit says that it is to be asked again, until the
// list can be synced.
func TestAListThatLandedUnsyncedEndsNoSession(t *testing.T) {
	if !fsutil.SyncsParentDir {
		t.Skip("this platform syncs no folder")
	}
	eachStaging(t, func(t *testing.T, b *receivingBridge) {
		f := upFile{"Album/01.flac", pattern(1, 3000)}
		s := b.send(t, sender, f)
		landed := 0
		mend := sync.OnceFunc(atomicwrite.SetSyncDirForTest(func(dir string) error {
			// The folders above the session's are synced before the list is written.
			if filepath.Base(dir) != s.ID {
				return nil
			}
			if _, err := os.Lstat(filepath.Join(dir, endedName)); err == nil {
				landed++
			}
			return badDisk(dir)
		}))
		t.Cleanup(mend)
		for n := range 2 {
			res, err := b.Receiver(sender).Commit(t.Context(), s.ID)
			if !errors.Is(err, ErrNotEnded) || res == nil || landed != n+1 {
				t.Fatalf("commit %d: %+v, %v, after %d lists that landed; want ErrNotEnded, what landed and a list each", n+1, res, err, landed)
			}
			wantLines(t, "what landed", b.said(t, res.Files), []string{stored(f)})
			if list, err := b.Receiver(sender).List(); err != nil || len(list) != 1 {
				t.Errorf("the sessions: %+v, %v; want the one", list, err)
			}
		}
		mend()
		wantLines(t, "the commit once it can be synced", b.commit(t, s.ID), []string{stored(f)})
		if list, err := b.Receiver(sender).List(); err != nil || len(list) != 0 {
			t.Errorf("the sessions then: %+v, %v; want none", list, err)
		}
	})
}

// TestACommitWithNoRoomKeepsTheSession: the disk is full as the file is copied, and
// the library's limit has come down below what the session brings. Nothing lands,
// nothing is lost, and the commit once there is room brings the file in.
func TestACommitWithNoRoomKeepsTheSession(t *testing.T) {
	f := upFile{"Album/01.flac", pattern(1, 3000)}
	t.Run("on the disk", func(t *testing.T) {
		b := newReceivingBridge(t, true)
		s := b.send(t, sender, f)
		healthy := b.openCopy
		b.openCopy = func(name string) (copyFile, error) {
			c, err := healthy(name)
			return fullCopy{c}, err
		}
		wantLines(t, "the commit", b.commit(t, s.ID), []string{"failed Album/01.flac: write: " + syscall.ENOSPC.Error()})
		wantLines(t, "the library", b.music(t), nil)
		wantLines(t, "the session", b.held(t, s.ID), []string{"Album/01.flac 3000/3000 whole"})
		b.openCopy = healthy
		wantLines(t, "the commit once there is room", b.commit(t, s.ID), []string{stored(f)})
	})
	t.Run("under the limit", func(t *testing.T) {
		eachStaging(t, func(t *testing.T, b *receivingBridge) {
			limit := filepath.Join(t.TempDir(), "limit")
			putFile(t, limit, []byte("3000"))
			b.opts = []Option{WithLibraryLimitFile(limit)}
			b.begin()
			s := b.send(t, sender, f)
			putFile(t, limit, []byte("2999"))
			var full *NoSpace
			if res, err := b.Receiver(sender).Commit(t.Context(), s.ID); res != nil || !errors.As(err, &full) {
				t.Errorf("the commit: %+v, %v; want it refused whole for its room", res, err)
			}
			wantLines(t, "the library", b.music(t), nil)
			wantLines(t, "the session", b.held(t, s.ID), []string{"Album/01.flac 3000/3000 whole"})
			putFile(t, limit, []byte("3000"))
			wantLines(t, "the commit once there is room", b.commit(t, s.ID), []string{stored(f)})
		})
	})
}

// fullCopy is a copy onto a full disk.
type fullCopy struct{ copyFile }

func (fullCopy) Write([]byte) (int, error) {
	return 0, &fs.PathError{Op: "write", Path: "/a/path/on/this/host", Err: syscall.ENOSPC}
}

// TestACommitIntoALibraryThatIsAway: the library's volume is away as the commit
// begins, or goes away after its first file. Nothing is written where the library
// was, nothing starts over, and once it is back the next commit goes on.
func TestACommitIntoALibraryThatIsAway(t *testing.T) {
	had := upFile{"Had/01.flac", pattern(7, 100)}
	one, two := upFile{"Album/01.flac", pattern(1, 3000)}, upFile{"Album/02.flac", pattern(2, 3000)}
	for _, elsewhere := range []bool{false, true} {
		t.Run(map[bool]string{false: "staged in the library", true: "staged elsewhere"}[elsewhere], func(t *testing.T) {
			b := newReceivingBridge(t, elsewhere, had)
			s := b.send(t, sender, one, two)
			v := volume{b.root, filepath.Join(t.TempDir(), "volume")}
			must(t, v.away())
			if res, err := b.Receiver(sender).Commit(t.Context(), s.ID); res != nil || !errors.Is(err, manifest.ErrRootNotMounted) {
				t.Errorf("the commit: %+v, %v; want that the library is not mounted", res, err)
			}
			wantLines(t, "the bare mount point", treeOf(t, b.root), nil)
			must(t, v.back())

			gone := false
			b.recv.step = func(name string) {
				if (name == "receipt written" && !elsewhere || name == "part removed") && !gone {
					gone = true
					must(t, v.away())
				}
			}
			res, err := b.Receiver(sender).Commit(t.Context(), s.ID)
			if err != nil || len(res.Files) != 2 || res.Files[0].State != StateStored || res.Files[1].State != StateFailed {
				t.Errorf("the commit the volume leaves: %+v, %v; want one stored and one failed", res, err)
			}
			wantLines(t, "the bare mount point then", treeOf(t, b.root), nil)
			must(t, v.back())
			if elsewhere {
				wantLines(t, "the session", b.held(t, s.ID), []string{"Album/01.flac 3000/3000 whole", "Album/02.flac 3000/3000 whole"})
			}
			wantLines(t, "the commit once it is back", b.commit(t, s.ID), []string{stored(one), stored(two)})
		})
	}
}

// TestALibraryThatGoesAwayAsAFileIsReadIsNotWrittenTo: the volume goes away once
// the file was read for the last time, before its folders are made. None is made
// where the volume was, and the file lands once it is back.
func TestALibraryThatGoesAwayAsAFileIsReadIsNotWrittenTo(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a folder with an open file in it cannot be moved there")
	}
	had, f := upFile{"Had/01.flac", pattern(7, 100)}, upFile{"Album/01.flac", pattern(1, 3000)}
	for _, elsewhere := range []bool{false, true} {
		t.Run(map[bool]string{false: "staged in the library", true: "staged elsewhere"}[elsewhere], func(t *testing.T) {
			b := newReceivingBridge(t, elsewhere, had)
			s := b.send(t, sender, f)
			v := volume{b.root, filepath.Join(t.TempDir(), "volume")}
			away := sync.OnceFunc(func() { must(t, v.away()) })
			b.disk.breaks(func(string) error { away(); return nil }) // a file has been read by then
			wantLines(t, "the commit", b.commit(t, s.ID), []string{"failed Album/01.flac: the library folder reads as a volume that is not mounted; try again once it is"})
			wantLines(t, "the bare mount point", treeOf(t, b.root), nil)
			must(t, v.back())
			wantLines(t, "the commit once it is back", b.commit(t, s.ID), []string{stored(f)})
		})
	}
}

// TestTheConsolesCommitWaitsForAReceivers: both write to one path, and one Manager
// has them. The console's, which would replace what is there, waits until the
// received file is in its place and its receipt written.
func TestTheConsolesCommitWaitsForAReceivers(t *testing.T) {
	eachStaging(t, func(t *testing.T, b *receivingBridge) {
		f := upFile{"Album/01.flac", pattern(1, 3000)}
		s := b.send(t, sender, f)
		c := mustCreate(t, b.Manager, []FileDecl{{Path: f.path, Size: 100}}, CreateOptions{Overwrite: true})
		mustChunk(t, b.Manager, c.ID, fileID(t, c, f.path), 0, pattern(2, 100))

		held, free := b.holdAt(t, "folders made", 1)
		received := b.commitBeside(t, s.ID, free)
		comesFirst(t, "coming to its rename", held, received.ended)
		console := make(chan struct{})
		go func() {
			defer close(console)
			if res, err := b.Commit(c.ID); err != nil || res.Committed != 1 {
				t.Errorf("the console's commit: %+v, %v", res, err)
			}
		}()
		t.Cleanup(func() { free(); waitFor(t, "the console's commit", console) })
		waitForWaiter(t, b.destLocks, destLockKey(b.at(f.path)))
		free()
		waitFor(t, "the receiver's commit", received.ended)
		waitFor(t, "the console's commit", console)
		if received.err != nil || len(received.res.Files) != 1 || received.res.Files[0].State != StateStored {
			t.Errorf("the receiver's commit: %+v, %v; want its file stored", received.res, received.err)
		}
		wantFile(t, b.at(f.path), pattern(2, 100))
		wantLines(t, "a question about it now", b.check(t, f), []string{"conflict Album/01.flac: a file of 100 bytes is there"})
	})
}

// TestEverySpellingOfANameTakesOneLock: the console takes a name as it is sent, so a
// commit of its can be at a path in a second spelling, decomposed or in other letters,
// while a receiver's is at the composed one. Some disks have one file for the two, so
// it waits all the same.
func TestEverySpellingOfANameTakesOneLock(t *testing.T) {
	for _, c := range []struct{ name, composed, second string }{
		{"decomposed", "Am\xc3\xa9lie", "Ame\xcc\x81lie"},
		{"decomposed and in capitals", "Am\xc3\xa9lie", "AME\xcc\x81LIE"},
		{"a letter that is composed in one case alone", "\xc7\xb0", "J\xcc\x8c"},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newReceivingBridge(t, false)
			f := upFile{c.composed + "/01.flac", pattern(1, 3000)}
			s := b.send(t, sender, f)
			beside := mustCreate(t, b.Manager, []FileDecl{{Path: c.second + "/01.flac", Size: 100}}, CreateOptions{Overwrite: true})
			mustChunk(t, b.Manager, beside.ID, beside.Files[0].ID, 0, pattern(2, 100))

			held, free := b.holdAt(t, "renamed", 1)
			received := b.commitBeside(t, s.ID, free)
			comesFirst(t, "its rename", held, received.ended)
			console := make(chan struct{})
			go func() {
				defer close(console)
				if res, err := b.Commit(beside.ID); err != nil || res.Committed != 1 {
					t.Errorf("the console's commit: %+v, %v", res, err)
				}
			}()
			t.Cleanup(func() { free(); waitFor(t, "the console's commit", console) })
			waitsOrEnds(t, b.destLocks, destLockKey(b.at(f.path)), console)
			select {
			case <-console:
				t.Error("the console's commit has ended while the receiver's was at the same name")
			default:
			}
			free()
			waitFor(t, "the receiver's commit", received.ended)
			if received.err != nil || len(received.res.Files) != 1 || received.res.Files[0].State != StateStored {
				t.Errorf("the receiver's commit: %+v, %v; want its file stored", received.res, received.err)
			}
		})
	}
}
