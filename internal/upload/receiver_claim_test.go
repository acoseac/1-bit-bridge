package upload

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// Why a file stays out, in the words its sender gets.
const (
	emptyThere  = ": an empty file is there, and it is not known to be this upload's"
	claimedElse = ": another upload has begun to bring a file to this path"
	goneWaits   = ": the file that came to this path is gone, and the storage has not confirmed it yet"
)

// claims is what the sessions of the bridge have claimed: each record as it is
// written down.
func (b *mountedBridge) claims(t *testing.T) (out []claim) {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(b.places(b.root)[0].dir, "*", "*.claim"))
	must(t, err)
	for _, name := range names {
		body, err := os.ReadFile(name)
		must(t, err)
		var c claim
		must(t, json.Unmarshal(body, &c))
		out = append(out, c)
	}
	return out
}

// sizeAt is how many bytes the file at rel in the library has, and -1 where none is.
func (b *mountedBridge) sizeAt(rel string) int64 {
	info, err := os.Lstat(b.at(rel))
	if err != nil {
		return -1
	}
	return info.Size()
}

// TestAClaimIsWrittenDownBeforeAnythingIsMade: the claim says all that a stop after it
// needs, while nothing is at the destination yet; the empty file has the claim's mark
// before the rename; and the record outlives the landing, until the session's finished
// list says as much.
func TestAClaimIsWrittenDownBeforeAnythingIsMade(t *testing.T) {
	b := newMountedBridge(t)
	f := upFile{"Album/01.flac", pattern(1, 3000)}
	s := b.send(t, sender, f)
	var seen []string
	came := b.now().UnixNano()
	b.recv.step = func(step string) {
		switch step {
		case "folders made", "claim written", "claimed", "marked", "renamed", "receipt written", "list written":
		default:
			return
		}
		seen = append(seen, step)
		b.later(time.Second)
		c, at := b.claims(t), b.sizeAt(f.path)
		if step == "folders made" {
			if len(c) != 0 || at != -1 {
				t.Errorf("at %q: the claims are %+v and %d bytes are there, want neither", step, c, at)
			}
			return
		}
		want := map[string]int64{"claim written": -1, "claimed": 0, "marked": 0, "renamed": 3000, "receipt written": 3000, "list written": 3000}[step]
		if len(c) != 1 || at != want {
			t.Errorf("at %q: the claims are %+v and %d bytes are there, want one claim and %d", step, c, at, want)
			return
		}
		mark := time.Unix(0, c[0].MarkNS).UTC()
		if c[0].Path != f.path || c[0].FileID != s.Files[0].ID || c[0].Size != 3000 || c[0].SHA256 != sumOf(f.body) || c[0].Owner != sender ||
			c[0].Proof != manifest.ProofDocument || c[0].ReceivedAt != came+int64(time.Second) || mark.Year() != 2001 || mark.Month() != time.January {
			t.Errorf("at %q the claim is %+v", step, c[0])
		}
		info, _ := os.Lstat(b.at(f.path))
		if at > 0 && info.ModTime().UnixNano() != c[0].ModTimeNS || step == "marked" && !info.ModTime().Equal(mark) {
			t.Errorf("at %q the file there is of %v, and the claim %+v", step, info.ModTime(), c[0])
		}
	}
	wantLines(t, "the commit", b.commit(t, s.ID), waitingLines(f))
	wantLines(t, "the steps", seen, []string{"folders made", "claim written", "claimed", "marked", "renamed", "receipt written", "list written"})
	if c := b.claims(t); len(c) != 0 {
		t.Errorf("the ended session has the claims %+v", c)
	}
	left := slices.DeleteFunc(treeOf(t, b.at(StagingDirName)), func(name string) bool { return strings.HasPrefix(name, markPrefix) })
	wantLines(t, "what is left in the library's own staging folder", left, nil)
}

// TestAClaimAStopLeftIsLookedAfter: the bridge stops at each step between a claim and
// the file's receipt. The commit after the next start takes up what the claim says is
// this upload's own, with the time the receipt was to have, and leaves what it does not
// say. So does the end of the session, by its sender or by the sweep, which takes the
// empty file away.
func TestAClaimAStopLeftIsLookedAfter(t *testing.T) {
	for what, f := range map[string]upFile{"a file": {"Album/01.flac", pattern(1, 3000)}, "a file of no bytes": {"Album/cover.jpg", nil}} {
		size := int64(len(f.body))
		for _, c := range []struct {
			step   string
			commit string // what the next commit says
			after  int64  // the size of what is there after it
			end    int64  // and after the session's end in its place, -1 for nothing
		}{
			{"claim written", waits(f), size, -1},
			{"claimed", "exists " + f.path + emptyThere, 0, 0},
			{"marked", waits(f), size, -1},
			{"renamed", waits(f), size, size},
		} {
			stopped := func(t *testing.T) (b *mountedBridge, sid string, came int64) {
				b = newMountedBridge(t)
				s := b.send(t, sender, f)
				came = b.now().UnixNano()
				b.stop(t, s.ID, c.step, 1)
				return b, s.ID, came
			}
			t.Run(what+" "+c.step+", then a commit", func(t *testing.T) {
				b, sid, came := stopped(t)
				if c.step == "claim written" {
					came = b.now().UnixNano() // nothing was made, so it is claimed anew
				}
				log := loggingtest.Record(t)
				wantLines(t, "the commit", b.commit(t, sid), []string{c.commit})
				if got := b.sizeAt(f.path); got != c.after {
					t.Errorf("%d bytes are there, want %d", got, c.after)
				}
				rec, ok := b.receiptOf(t, f.path)
				if c.step == "claimed" {
					b.wantEmptySaid(t, log, f, 1)
					if ok {
						t.Errorf("the receipt is %+v, want none", rec)
					}
				} else if !ok || rec.ReceivedAt != came || rec.Proof != manifest.ProofDocument || !stillFits(rec) {
					t.Errorf("the receipt is %+v (%v), want one of %d that the file fits", rec, ok, came)
				}
			})
			for _, end := range []string{"its sender's end", "the sweep"} {
				t.Run(what+" "+c.step+", then "+end, func(t *testing.T) {
					b, sid, came := stopped(t)
					log := loggingtest.Record(t)
					if end == "the sweep" {
						b.later(8 * 24 * time.Hour)
						if n, err := b.Sweep(); n != 1 || err != nil {
							t.Fatalf("the sweep removed %d (%v), want the session", n, err)
						}
					} else {
						must(t, b.Receiver(sender).Abandon(sid))
					}
					if got := b.sizeAt(f.path); got != c.end {
						t.Errorf("%d bytes are there, want %d", got, c.end)
					}
					if rec, ok := b.receiptOf(t, f.path); ok != (c.step == "renamed") || ok && (rec.ReceivedAt != came || rec.Proof != manifest.ProofDocument) {
						t.Errorf("the receipt is %+v (%v)", rec, ok)
					}
					wantLines(t, "what is staged", b.staged(t), nil)
					said := 0
					if c.step == "claimed" {
						said = 1
					}
					b.wantEmptySaid(t, log, f, said)
				})
			}
		}
	}
}

// wantEmptySaid fails unless the log says n times where in the library the empty file at
// f's path lies.
func (b *mountedBridge) wantEmptySaid(t *testing.T, log *loggingtest.Recorder, f upFile, n int) {
	t.Helper()
	got := log.Lines("an empty file is in the way of an upload that is not known to have made it")
	if len(got) != n || n == 1 && (!strings.Contains(got[0], f.path) || strings.Contains(got[0], b.root)) {
		t.Errorf("%q in the log, want %d with the path in the library", got, n)
	}
}

// TestALibraryThatIsAwayKeepsItsClaims: with the library away nobody can say what a
// claim has left there, so the session stays, and its empty file goes once the library
// is back.
func TestALibraryThatIsAwayKeepsItsClaims(t *testing.T) {
	b := newMountedBridge(t)
	f := upFile{"Album/01.flac", pattern(1, 3000)}
	s := b.send(t, sender, f)
	b.stop(t, s.ID, "marked", 1)
	must(t, os.Rename(b.root, b.root+".away"))
	b.later(8 * 24 * time.Hour)
	if n, err := b.Sweep(); n != 0 || !errors.Is(err, manifest.ErrRootNotMounted) {
		t.Errorf("the sweep removed %d (%v), want none", n, err)
	}
	if got := b.claims(t); len(got) != 1 {
		t.Errorf("the claims are %+v, want the one", got)
	}
	must(t, os.Rename(b.root+".away", b.root))
	if n, err := b.Sweep(); n != 1 || err != nil || b.sizeAt(f.path) != -1 {
		t.Errorf("the sweep removed %d (%v), and %d bytes are there; want the session and its empty file gone", n, err, b.sizeAt(f.path))
	}
}

// TestSomebodyElsesFileStaysAtAClaimedPath: whatever has no mark of the claim and is
// not the file it brought is somebody's, an empty file too, whether the path was
// claimed or not.
func TestSomebodyElsesFileStaysAtAClaimedPath(t *testing.T) {
	f := upFile{"Album/01.flac", pattern(1, 3000)}
	for what, theirs := range map[string][]byte{"an empty file": nil, "one of its size": pattern(9, 3000), "another": pattern(9, 7)} {
		want := "exists " + f.path + emptyThere
		if len(theirs) > 0 {
			want = "exists " + f.path + ": a file is there already"
		}
		for _, claimed := range []bool{false, true} {
			t.Run(what, func(t *testing.T) {
				b := newMountedBridge(t)
				s := b.send(t, sender, f)
				other := b.send(t, sender, f)
				if claimed {
					b.stop(t, s.ID, "claim written", 1)
				}
				putFile(t, b.at(f.path), theirs)
				if claimed {
					must(t, b.Receiver(sender).Abandon(s.ID))
					s = other
				}
				wantLines(t, "the commit", b.commit(t, s.ID), []string{want})
				wantFile(t, b.at(f.path), theirs)
				if _, ok := b.receiptOf(t, f.path); ok {
					t.Error("it has a receipt")
				}
			})
		}
	}
}

// TestWhatHappensAsAFileIsPlaced: something comes to the path, the storage keeps no
// time, the rename or the claim's record fails. Nothing that is not this upload's own
// is touched, nothing of it is left, and what can pass is made up for by the next
// commit.
func TestWhatHappensAsAFileIsPlaced(t *testing.T) {
	f := upFile{"Album/01.flac", pattern(1, 3000)}
	cannot := "failed " + f.path + ": the library's storage cannot place a file without the risk of replacing one"
	for _, c := range []struct {
		what  string
		first string
		there int64
		harm  func(b *mountedBridge)
	}{
		{"a file comes before the claim", "exists " + f.path + ": a file came to this path meanwhile", 7, func(b *mountedBridge) {
			b.recv.step = func(step string) {
				if step == "claim written" {
					putFile(t, b.at(f.path), pattern(9, 7))
				}
			}
		}},
		{"the mark is not kept", cannot, -1, func(b *mountedBridge) {
			set := b.recv.setTime
			b.recv.setTime = func(name string, at time.Time) error {
				if name == b.at(f.path) {
					return nil
				}
				return set(name, at)
			}
		}},
		{"another file takes the empty one's place", cannot, 7, func(b *mountedBridge) {
			b.recv.step = func(step string) {
				if step == "claimed" {
					must(t, os.Remove(b.at(f.path)))
					putFile(t, b.at(f.path), pattern(9, 7))
				}
			}
			b.recv.setTime = func(name string, at time.Time) error {
				if name == b.at(f.path) {
					return nil
				}
				return os.Chtimes(name, at, at)
			}
		}},
		{"the rename fails", "failed " + f.path + ": " + syscall.EIO.Error(), -1, func(b *mountedBridge) {
			b.recv.replace = func(from, to string) error { return &os.LinkError{Op: "rename", Old: from, New: to, Err: syscall.EIO} }
		}},
		{"the claim cannot be written down", "failed " + f.path + ": what it takes to place it safely could not be written down; commit again", -1, func(b *mountedBridge) {
			durable := b.recv.durable
			b.recv.durable = func(top, name string, body []byte, prefix string) error {
				if strings.HasSuffix(name, ".claim") {
					return syscall.EIO
				}
				return durable(top, name, body, prefix)
			}
		}},
	} {
		t.Run(c.what, func(t *testing.T) {
			b := newMountedBridge(t)
			s := b.send(t, sender, f)
			c.harm(b)
			got := b.commit(t, s.ID)
			if c.what == "the rename fails" && len(got) == 1 {
				got[0] = strings.Replace(got[0], "rename: ", "", 1)
			}
			wantLines(t, "the commit", got, []string{c.first})
			if got := b.sizeAt(f.path); got != c.there {
				t.Errorf("%d bytes are there, want %d", got, c.there)
			}
			if got := b.claims(t); len(got) != 0 && c.there != 7 {
				t.Errorf("the claims are %+v, want none", got)
			}
			if c.there == 7 {
				wantFile(t, b.at(f.path), pattern(9, 7))
				return
			}
			b.again()
			wantLines(t, "the next commit", b.commit(t, s.ID), waitingLines(f))
			wantFile(t, b.at(f.path), f.body)
		})
	}
}

// TestAReceiptTakesItsTimeFromTheClaim: a file that landed and whose receipt could
// not be written is read and compared by the next commit, and its receipt says when
// it was claimed: an upload of the mount's can be older than that commit. Other bytes
// of its size and time are not it.
func TestAReceiptTakesItsTimeFromTheClaim(t *testing.T) {
	for _, changed := range []bool{false, true} {
		b := newMountedBridge(t)
		f := upFile{"Album/01.flac", pattern(1, 3000)}
		s := b.send(t, sender, f)
		came, full := b.now().UnixNano(), errors.New("disk full")
		b.keeps.refuse.Store(&full)
		wantLines(t, "the commit", b.commit(t, s.ID), []string{"failed " + f.path + ": the bridge's own database could not be asked or written; commit again"})
		b.keeps.refuse.Store(nil)
		b.later(time.Hour)
		want := waits(f)
		if changed {
			was, err := os.Stat(b.at(f.path))
			must(t, err)
			must(t, os.WriteFile(b.at(f.path), pattern(9, 3000), 0o644))
			chtimes(t, b.at(f.path), was.ModTime())
			want = "exists " + f.path + ": a file is there already"
		}
		wantLines(t, "the next commit", b.commit(t, s.ID), []string{want})
		if rec, ok := b.receiptOf(t, f.path); ok == changed || ok && (rec.ReceivedAt != came || rec.Proof != manifest.ProofDocument) {
			t.Errorf("the receipt is %+v (%v), want one of %d", rec, ok, came)
		}
	}
}

// TestAPathThatWaitsIsNotTakenTwice: the storage shows a path, a size and a time, so
// two files that waited at one path could not be told apart. A path stays taken while
// a file is there, while another upload has claimed it, and while a receipt of it
// waits, its file gone or not. Then an older object of the same size, shown with a
// clock that is ahead, proves nothing.
func TestAPathThatWaitsIsNotTakenTwice(t *testing.T) {
	b := newMountedBridge(t)
	f, second := upFile{"Album/01.flac", pattern(1, 3000)}, upFile{"Album/01.flac", pattern(2, 3000)}
	b.land(t, f)
	wantLines(t, "a second file while the first is there", b.commit(t, b.send(t, sender, second).ID), []string{"exists " + f.path + ": a file is there already"})
	must(t, os.Remove(b.at(f.path)))
	wantLines(t, "a second file with the first gone", b.commit(t, b.send(t, sender, second).ID), []string{"exists " + f.path + goneWaits})
	wantLines(t, "a check with the first gone", b.check(t, second), []string{"conflict " + f.path + goneWaits})
	if got := b.sizeAt(f.path); got != -1 {
		t.Errorf("%d bytes are there, want nothing", got)
	}
	ahead := shown{f.path, 3000, b.now().Add(time.Minute)}
	b.put(t, proofOf(t, b.now().Add(time.Minute), ahead))
	if rec, ok := b.receiptOf(t, f.path); !ok || rec.StoredAt != 0 {
		t.Errorf("the receipt is %+v (%v), want one that waits", rec, ok)
	}
	b.later(24 * time.Hour)
	b.provePass(t.Context())
	b.land(t, second)
	b.put(t, proofOf(t, b.now(), ahead))
	wantLines(t, "a check once the older object is shown again", b.check(t, second), waitingLines(second))

	g, other := upFile{"Album/02.flac", pattern(3, 3000)}, upFile{"Album/02.flac", pattern(4, 3000)}
	s, late := b.send(t, sender, g), b.send(t, sender, other)
	b.stop(t, s.ID, "claim written", 1)
	wantLines(t, "a file for a path another upload has claimed", b.commit(t, late.ID), []string{"exists " + g.path + claimedElse})
	wantLines(t, "the upload that claimed it", b.commit(t, s.ID), waitingLines(g))
}

// TestStorageThatKeepsNoClaimIsRefusedAtOnce: making a session tries the claim and the
// rename in the library's own staging folder, and leaves nothing there.
func TestStorageThatKeepsNoClaimIsRefusedAtOnce(t *testing.T) {
	for what, harm := range map[string]func(b *mountedBridge){
		"a claim that takes what is there": func(b *mountedBridge) {
			b.recv.claim = func(name string) (*os.File, error) { return os.Create(name) }
		},
		"no time that stays": func(b *mountedBridge) { b.recv.setTime = func(string, time.Time) error { return nil } },
		"a rename that moves the time": func(b *mountedBridge) {
			replace := b.recv.replace
			b.recv.replace = func(from, to string) error { b.timed.Delete(from); return replace(from, to) }
		},
		"no rename": func(b *mountedBridge) { b.recv.replace = func(string, string) error { return syscall.EPERM } },
	} {
		b := newMountedBridge(t)
		harm(b)
		if _, err := b.Receiver(sender).Create([]FileDecl{{Path: "01.flac", Size: 10}}); !errors.Is(err, ErrNoReplace) {
			t.Errorf("with %s a session answers %v, want %v", what, err, ErrNoReplace)
		}
		wantLines(t, "what is left in the library with "+what, treeOf(t, b.root), []string{StagingDirName})
		wantLines(t, "what is staged with "+what, treeOf(t, filepath.Dir(b.places(b.root)[0].dir)), nil)
	}
}

func (b *mountedBridge) wantBacklog(t *testing.T, when string, want int64) {
	t.Helper()
	got, err := b.Receiver(sender).Backlog(t.Context())
	if err != nil || got == nil {
		t.Errorf("%s the backlog is not told (%v), want %d", when, err, want)
	} else if *got != want {
		t.Errorf("%s the backlog is %d, want %d", when, *got, want)
	}
}

// TestTwoNamesThatDifferByCaseBothArrive: Cover.jpg and cover.jpg lie side by side where
// the library's storage tells them apart, and one session brings both. The claim of the
// one is no claim of the other, though they share the lock of a destination.
func TestTwoNamesThatDifferByCaseBothArrive(t *testing.T) {
	b := newMountedBridge(t)
	f, g := upFile{"Album/Cover.jpg", pattern(1, 300)}, upFile{"Album/cover.jpg", pattern(2, 400)}
	want := waitingLines(f, g)
	s := b.send(t, sender, f, g)
	got := b.commit(t, s.ID)
	if _, err := os.Lstat(b.at("album/COVER.jpg")); err == nil { // one name, on a disk that folds case
		want[1] = "exists " + g.path + ": a file is there already"
	}
	wantLines(t, "the commit", got, want)

	// So too where a stop has left the one claimed and nothing at its path.
	h, i := upFile{"Album/Back.jpg", pattern(3, 300)}, upFile{"Album/back.jpg", pattern(4, 400)}
	b.stop(t, b.send(t, sender, h).ID, "claim written", 1)
	b.land(t, i)
}

// create is what beginning a session for a file of ten bytes answers.
func (b *mountedBridge) create() error {
	_, err := b.Receiver(sender).Create([]FileDecl{{Path: "new.flac", Size: 10}})
	return err
}

// TestTheBacklogHoldsBackNewMusic: at the limit a new session and a commit have to
// wait. A chunk does not, and who asks for a session that is not theirs, not there or
// over is answered as ever. The storage's word lifts it.
func TestTheBacklogHoldsBackNewMusic(t *testing.T) {
	b := newMountedBridge(t)
	if got := NewManager(Config{}, b.roots, WithReceiverProof(b.doc, -1, nil)).proof.limit; got != 20<<30 {
		t.Errorf("the limit without a setting is %d, want 20 GiB", got)
	}
	b.limit = 5000
	b.again()
	f, g, h := upFile{"1.flac", pattern(1, 3000)}, upFile{"2.flac", pattern(2, 3000)}, upFile{"3.flac", pattern(3, 100)}
	b.wantBacklog(t, "at first", 0)
	open := b.declare(t, sender, h)
	s := b.send(t, sender, f, g)
	wantLines(t, "the commit that passes the limit by one file", b.commit(t, s.ID), waitingLines(f, g))
	b.wantBacklog(t, "after it", 6000)
	if err := b.create(); !errors.Is(err, ErrBacklogFull) {
		t.Errorf("a new session answers %v, want %v", err, ErrBacklogFull)
	}
	b.sendRest(t, sender, open.ID, h)
	wantLines(t, "a commit", b.commit(t, open.ID), []string{"error: " + ErrBacklogFull.Error()})
	wantLines(t, "the commit asked again", b.commit(t, s.ID), waitingLines(f, g))
	for _, sid := range []string{open.ID, strings.Repeat("0", 32)} {
		if _, err := b.Receiver(stranger).Commit(t.Context(), sid); !errors.Is(err, ErrNotFound) {
			t.Errorf("a commit of a session that is not theirs answers %v, want %v", err, ErrNotFound)
		}
	}
	b.confirm(t, f)
	b.wantBacklog(t, "once one is stored", 3000)
	must(t, b.create())
	wantLines(t, "the commit once one is stored", b.commit(t, open.ID), waitingLines(h))

	b.limit = 3500
	b.again()
	i, j := upFile{"4.flac", pattern(4, 3000)}, upFile{"5.flac", pattern(5, 10)}
	s = b.send(t, sender, i, j)
	wantLines(t, "a commit that stops at the limit", b.commit(t, s.ID), []string{waits(i), "failed " + j.path + ": " + errBacklogStop})
	wantLines(t, "its session", b.held(t, s.ID), []string{i.path + " 3000/3000 whole", j.path + " 10/10 whole"})
	wantLines(t, "its next commit", b.commit(t, s.ID), []string{"error: " + ErrBacklogFull.Error()})
	b.confirm(t, g, h, i)
	wantLines(t, "its next commit once the storage has them", b.commit(t, s.ID), []string{stored(i), waits(j)})

	b.without = true
	b.again()
	if got, err := b.Receiver(sender).Backlog(t.Context()); got != nil || err != nil {
		t.Errorf("without the setting the backlog is %v (%v), want none", got, err)
	}
}

// TestTwoCommitsPassTheLimitByOneFileBetweenThem: a file that is being placed counts
// from before its claim, so that a second commit beside it finds the limit reached.
func TestTwoCommitsPassTheLimitByOneFileBetweenThem(t *testing.T) {
	b := newMountedBridge(t)
	b.limit = 1000
	b.again()
	f, g := upFile{"1.flac", pattern(1, 3000)}, upFile{"2.flac", pattern(2, 3000)}
	first, second := b.send(t, sender, f), b.send(t, sender, g)
	held, free := b.holdAt(t, "copied", 1)
	c := b.commitBeside(t, first.ID, free)
	comesFirst(t, "coming to the copy", held, c.ended)
	b.wantBacklog(t, "with a file on its way", 3000)
	within(t, "the second commit", func() {
		wantLines(t, "the second commit", b.commit(t, second.ID), []string{"error: " + ErrBacklogFull.Error()})
	})
	free()
	waitFor(t, "the end of the first commit", c.ended)
	if c.err != nil {
		t.Fatal(c.err)
	}
	wantLines(t, "the first commit", lines(c.res.Files), waitingLines(f))
	b.wantBacklog(t, "after it", 3000)
}

// over is all that RunSweeper asks of a context, at its end.
type over struct{}

func (over) Done() <-chan struct{} {
	done := make(chan struct{})
	close(done)
	return done
}

// TestWhatAStartBringsBackCounts: the first request after a start finds the limit
// reached by what the claims, the finished lists and the receipts of before the
// setting say, and all of it waits for the document.
func TestWhatAStartBringsBackCounts(t *testing.T) {
	f := upFile{"Album/01.flac", pattern(1, 3000)}
	for what, before := range map[string]func(t *testing.T, b *mountedBridge){
		"a claim": func(t *testing.T, b *mountedBridge) { b.stop(t, b.send(t, sender, f).ID, "renamed", 1) },
		"a finished list": func(t *testing.T, b *mountedBridge) {
			b.land(t, f)
			b.newIndex(t)
		},
		"a claim whose receipt was lost": func(t *testing.T, b *mountedBridge) {
			b.stop(t, b.send(t, sender, f).ID, "receipt written", 1)
			b.newIndex(t)
		},
		"a receipt of before the setting": func(t *testing.T, b *mountedBridge) {
			b.land(t, f)
			rec, _ := b.receiptOf(t, f.path)
			rec.Proof = manifest.ProofSync
			must(t, b.keeps.PutUploadReceipt(t.Context(), rec))
		},
	} {
		for _, first := range []string{"a new session", "a pass", "the sweeper's start"} {
			t.Run(what+", then "+first, func(t *testing.T) {
				b := newMountedBridge(t)
				before(t, b)
				b.limit = 1000
				b.again()
				switch first {
				case "a new session":
					if err := b.create(); !errors.Is(err, ErrBacklogFull) {
						t.Errorf("a new session answers %v, want %v", err, ErrBacklogFull)
					}
				case "a pass":
					b.provePass(t.Context())
					b.wantAsked(t, "after it", f)
				default:
					b.RunSweeper(over{}, time.Hour)
				}
				if rec, ok := b.receiptOf(t, f.path); !ok || rec.Proof != manifest.ProofDocument || rec.StoredAt != 0 {
					t.Errorf("the receipt is %+v (%v), want one that waits for the document", rec, ok)
				}
				b.wantBacklog(t, "after the start", 3000)
			})
		}
	}
}
