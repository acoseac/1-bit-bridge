package upload

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// What a bridge does about its receipts by itself (backlog B2023): it calls a
// received file stored once its folders are synced, and writes the receipts again
// that a power cut has taken.

// noFolder has every sync of a folder fail, and the files' go on.
func noFolder(name string) error {
	if info, err := os.Stat(name); err == nil && info.IsDir() {
		return badDisk(name)
	}
	return nil
}

// TestAPassCallsNothingStoredThatIsNoLongerThere: a file was received while its
// folder could not be synced. Before the disk syncs again it is replaced by one of
// its size, touched or removed, or the library goes away, and the pass leaves its
// receipt as it is. A library that comes back has its file stored by the next one.
func TestAPassCallsNothingStoredThatIsNoLongerThere(t *testing.T) {
	f, had := upFile{"Album/01.flac", pattern(1, 3000)}, upFile{"Had/01.flac", pattern(2, 100)}
	aside := ""
	for _, c := range []struct {
		name   string
		change func(t *testing.T, b *receivingBridge)
		back   func(t *testing.T, b *receivingBridge)
		then   string
	}{
		{"replaced", func(t *testing.T, b *receivingBridge) {
			putFile(t, b.at("theirs"), pattern(9, 3000))
			chtimes(t, b.at("theirs"), time.Now().Add(-time.Hour))
			must(t, os.Rename(b.at("theirs"), b.at(f.path)))
		}, nil, "present Album/01.flac"},
		{"touched", func(t *testing.T, b *receivingBridge) { chtimes(t, b.at(f.path), time.Now().Add(time.Hour)) }, nil, "present Album/01.flac"},
		{"removed", func(t *testing.T, b *receivingBridge) { must(t, os.RemoveAll(b.at("Album"))) }, nil, "absent Album/01.flac"},
		{"its volume away", func(t *testing.T, b *receivingBridge) { must(t, volume{b.root, aside}.away()) },
			func(t *testing.T, b *receivingBridge) { must(t, volume{b.root, aside}.back()) }, stored(f)},
		{"its library's folder gone", func(t *testing.T, b *receivingBridge) { must(t, os.Rename(b.root, aside)) },
			func(t *testing.T, b *receivingBridge) { must(t, os.Rename(aside, b.root)) }, stored(f)},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newReceivingBridge(t, false, had)
			aside = filepath.Join(t.TempDir(), "volume")
			s := b.send(t, sender, f)
			b.disk.breaks(noFolder)
			wantLines(t, "the commit", b.commit(t, s.ID), []string{received(f, whyBad)})
			c.change(t, b)
			b.disk.breaks(nil)
			b.begin()
			must(t, b.pass(t))
			if rec, ok := b.receiptOf(t, f.path); !ok || rec.StoredAt != 0 {
				t.Errorf("its receipt after the pass: %+v, %t; want it still not stored", rec, ok)
			}
			if c.back != nil {
				c.back(t, b)
				must(t, b.pass(t))
				if rec, ok := b.receiptOf(t, f.path); !ok || rec.StoredAt == 0 {
					t.Errorf("its receipt after the pass with the library back: %+v, %t; want it stored", rec, ok)
				}
			}
			wantLines(t, "a question", b.check(t, f), []string{c.then})
		})
	}
}

// receive lands f while no folder can be synced, and mends the disk.
func (b *receivingBridge) receive(t *testing.T, f upFile) {
	t.Helper()
	b.disk.breaks(noFolder)
	wantLines(t, "the commit", b.commit(t, b.send(t, sender, f).ID), []string{received(f, whyBad)})
	b.disk.breaks(nil)
}

// TestAPassAsksForTheLibrary: the library reads as a volume that is not mounted,
// and a file with the size and the time of a received one is at its path all the
// same. The pass calls nothing stored there, and does so once the library is back.
func TestAPassAsksForTheLibrary(t *testing.T) {
	b := newReceivingBridge(t, false)
	f := upFile{"Album/01.flac", pattern(1, 3000)}
	b.receive(t, f)
	guard := b.rootGuard
	b.rootGuard = func([]string) error { return manifest.ErrRootNotMounted }
	must(t, b.settleReceived(t.Context()))
	if rec, ok := b.receiptOf(t, f.path); !ok || rec.StoredAt != 0 {
		t.Errorf("its receipt after a pass while the library is away: %+v, %t; want it still not stored", rec, ok)
	}
	b.rootGuard = guard
	must(t, b.settleReceived(t.Context()))
	if rec, ok := b.receiptOf(t, f.path); !ok || rec.StoredAt == 0 {
		t.Errorf("its receipt after a pass with the library back: %+v, %t; want it stored", rec, ok)
	}
}

// TestAFileReplacedAsItsFoldersAreSyncedIsNotStored: another program's file comes
// to the path of a received one while a question or a pass syncs its folders. The
// one that was received is gone, and is not called stored.
func TestAFileReplacedAsItsFoldersAreSyncedIsNotStored(t *testing.T) {
	f := upFile{"Album/01.flac", pattern(1, 3000)}
	for _, by := range []string{"a question", "a pass"} {
		t.Run("by "+by, func(t *testing.T) {
			b := newReceivingBridge(t, false)
			b.receive(t, f)
			replace := sync.OnceFunc(func() {
				putFile(t, b.at("theirs"), pattern(9, 3000))
				chtimes(t, b.at("theirs"), time.Now().Add(-time.Hour))
				must(t, os.Rename(b.at("theirs"), b.at(f.path)))
			})
			b.disk.breaks(func(name string) error {
				if name == b.at("Album") {
					replace()
				}
				return nil
			})
			if by == "a pass" {
				must(t, b.settleReceived(t.Context()))
			} else {
				wantLines(t, "the question", b.check(t, f), []string{"received Album/01.flac " + sumOf(f.body)[:8] + ": it is not known yet to be synced to the disk"})
			}
			if rec, ok := b.receiptOf(t, f.path); !ok || rec.StoredAt != 0 {
				t.Errorf("its receipt: %+v, %t; want it still not stored", rec, ok)
			}
			wantLines(t, "a question after it", b.check(t, f), []string{"present Album/01.flac"})
		})
	}
}

// TestAPassSyncsAFolderAgainForItsNextPage: a file comes into a folder that the
// pass has synced already, and its own sync of that folder fails. The pass finds
// its receipt on its next page, and syncs the folder again before it is stored.
func TestAPassSyncsAFolderAgainForItsNextPage(t *testing.T) {
	b := newReceivingBridge(t, false)
	first, late := upFile{"Album/01.flac", pattern(1, 3000)}, upFile{"Album/02.flac", pattern(2, 3000)}
	b.receive(t, first)
	b.receipts = &twoPages{keeper: b.keeps, between: func() { b.receive(t, late) }}
	must(t, b.settleReceived(t.Context()))
	if rec, ok := b.receiptOf(t, late.path); !ok || rec.StoredAt == 0 {
		t.Errorf("the receipt of the second page: %+v, %t; want it stored", rec, ok)
	}
	wantLines(t, "a question", b.check(t, first, late), []string{stored(first), stored(late)})
}

// twoPages is a keeper whose first page is full, for the most part with receipts of
// a file that is not there. It runs between before it answers the second.
type twoPages struct {
	*keeper
	pages   int
	between func()
}

func (p *twoPages) UnstoredUploadReceipts(ctx context.Context, root, after string, limit int) ([]manifest.UploadReceipt, error) {
	if p.pages++; p.pages == 2 {
		p.between()
	}
	page, err := p.keeper.UnstoredUploadReceipts(ctx, root, after, limit)
	for p.pages == 1 && err == nil && len(page) < limit {
		page = append(page, manifest.UploadReceipt{Root: root, Path: "Album/01.flac, which is not there"})
	}
	return page, err
}

// faulty is a keeper that cannot be read, or that lets no receipt become stored. It
// counts how often it was asked to.
type faulty struct {
	*keeper
	read, mark error
	asked      atomic.Int32
}

func (f *faulty) UnstoredUploadReceipts(ctx context.Context, root, after string, limit int) ([]manifest.UploadReceipt, error) {
	if f.read != nil {
		f.asked.Add(1)
		return nil, f.read
	}
	return f.keeper.UnstoredUploadReceipts(ctx, root, after, limit)
}

func (f *faulty) MarkUploadStored(ctx context.Context, r manifest.UploadReceipt, at time.Time) (bool, error) {
	if f.mark != nil {
		f.asked.Add(1)
		return false, f.mark
	}
	return f.keeper.MarkUploadStored(ctx, r, at)
}

// TestAReceiptThatCannotBeMarkedIsNoFoldersFault: the folders of a received file
// are synced, and the database does not take that it is stored. The file stays
// received, and what a sender reads of it has no word of the database's and does
// not blame a folder. The log has the database's words.
func TestAReceiptThatCannotBeMarkedIsNoFoldersFault(t *testing.T) {
	log := loggingtest.Record(t)
	b := newReceivingBridge(t, false)
	f := upFile{"Album/01.flac", pattern(1, 3000)}
	b.receive(t, f)
	b.receipts = &faulty{keeper: b.keeps, mark: errors.New("database is locked (/a/path/on/this/host)")}
	wantLines(t, "a question", b.check(t, f), []string{"received Album/01.flac " + sumOf(f.body)[:8] + ": the bridge's own database could not be asked or written"})
	if lines := log.Carrying("database is locked"); len(lines) != 1 {
		t.Errorf("the log has the database's words as %q, want one line", lines)
	}
}

// TestAnIndexThatFailsAPassIsLoggedAsThat: the receipts cannot be read, or what is
// stored cannot be written down. A pass ends there, asks for nothing more, and the
// log says once, until that changes, what it was, and blames no folder.
func TestAnIndexThatFailsAPassIsLoggedAsThat(t *testing.T) {
	locked := errors.New("database is locked")
	for name, index := range map[string]*faulty{"not read": {read: locked}, "not written": {mark: locked}} {
		t.Run(name, func(t *testing.T) {
			log := loggingtest.Record(t)
			b := newReceivingBridge(t, false)
			b.receive(t, upFile{"Album/01.flac", pattern(1, 3000)})
			b.receive(t, upFile{"Album/02.flac", pattern(2, 3000)})
			index.keeper, b.receipts = b.keeps, index
			if err := b.settleReceived(t.Context()); !errors.Is(err, locked) || index.asked.Load() != 1 {
				t.Errorf("a pass asks %d times and ends with %v; want once and the index's error", index.asked.Load(), err)
			}
			ctx, stop := context.WithCancel(t.Context())
			ended := make(chan struct{})
			go func() { defer close(ended); b.RunReceipts(ctx, time.Millisecond) }()
			t.Cleanup(func() { stop(); waitFor(t, "the end of the passes", ended) })
			within(t, "three more passes", func() {
				for index.asked.Load() < 4 {
					time.Sleep(time.Millisecond)
				}
			})
			stop()
			waitFor(t, "the end of the passes", ended)
			if lines := log.Lines("received files are not stored yet: their receipts could not be read or written"); len(lines) != 1 || len(log.Carrying("database is locked")) != 1 {
				t.Errorf("the log says of the index %q, want one line with its words", lines)
			}
			if lines := log.Lines("received files are not stored yet: their folders could not be synced"); len(lines) != 0 {
				t.Errorf("the log blames the folders: %q", lines)
			}
		})
	}
}

// TestAStagingFolderThatCannotBeListedIsLogged: no session in it is found, so no
// receipt that was lost is written again. The log says so once for as long as that
// lasts, and says nothing of a library no session was begun in yet.
func TestAStagingFolderThatCannotBeListedIsLogged(t *testing.T) {
	log := loggingtest.Record(t)
	b := newReceivingBridge(t, false)
	checked := map[string]bool{}
	for i, c := range []struct {
		mode os.FileMode // of the folder, 0 where it cannot be listed
		want int
	}{{want: 0}, {0, 1}, {0, 1}, {0o700, 1}, {0, 2}} {
		if i == 1 {
			must(t, os.Mkdir(b.at(StagingDirName), 0o700))
		}
		if i > 0 {
			chmodOrSkip(t, b.at(StagingDirName), c.mode)
		}
		b.regainReceipts(t.Context(), checked)
		if lines := log.Lines("a folder of upload sessions could not be listed"); len(lines) != c.want {
			t.Errorf("after pass %d the log has %q, want %d lines", i+1, lines, c.want)
		}
	}
}

// TestLostReceiptsAreWrittenAgain: a power cut has taken the last receipts, and the
// list of the ended session has not gone with them. The next start writes them
// again, but not for a file that changed since, one that was there before the
// session, or one that has a receipt; and while the library is away it waits.
func TestLostReceiptsAreWrittenAgain(t *testing.T) {
	eachStaging(t, func(t *testing.T, b *receivingBridge) {
		kept, changed, gone := upFile{"Album/01.flac", pattern(1, 3000)}, upFile{"Album/02.flac", pattern(2, 3000)}, upFile{"Album/03.flac", pattern(3, 3000)}
		there, later := upFile{"Album/04.flac", pattern(4, 3000)}, upFile{"Album/05.flac", pattern(5, 3000)}
		putFile(t, b.at(there.path), pattern(9, 3000))
		s := b.send(t, sender, kept, changed, gone, there, later)
		wantLines(t, "the commit", b.commit(t, s.ID), []string{stored(kept), stored(changed), stored(gone), "exists Album/04.flac: a file is there already", stored(later)})
		before, _ := b.receiptOf(t, kept.path)

		chtimes(t, b.at(changed.path), time.Now().Add(time.Hour))
		must(t, os.Remove(b.at(gone.path)))
		must(t, os.Remove(b.at(later.path)))
		b.newIndex(t)
		b.begin()
		again := b.send(t, stranger, later)
		if _, err := b.Receiver(stranger).Commit(t.Context(), again.ID); err != nil {
			t.Fatal(err)
		}
		of, _ := b.receiptOf(t, later.path)

		v, checked := volume{b.root, filepath.Join(t.TempDir(), "volume")}, map[string]bool{}
		must(t, v.away())
		b.regainReceipts(t.Context(), checked)
		must(t, v.back())
		if rec, ok := b.receiptOf(t, kept.path); ok {
			t.Errorf("a receipt written while the library is away: %+v", rec)
		}
		b.regainReceipts(t.Context(), checked)
		after, _ := b.receiptOf(t, kept.path)
		if before.StoredAt, after.ReceivedAt = 0, before.ReceivedAt; after != before {
			t.Errorf("the receipt that is back: %+v\nwant it as it was, and not stored yet: %+v", after, before)
		}
		must(t, b.settleReceived(t.Context()))
		if rec, _ := b.receiptOf(t, kept.path); rec.StoredAt == 0 {
			t.Errorf("the receipt after the pass: %+v, want it stored", rec)
		}
		if rec, _ := b.receiptOf(t, later.path); rec != of {
			t.Errorf("the receipt of a later session's: %+v, want it left alone: %+v", rec, of)
		}
		for _, f := range []upFile{changed, gone, there} {
			if rec, ok := b.receiptOf(t, f.path); ok {
				t.Errorf("%s has a receipt: %+v", f.path, rec)
			}
		}
		wantLines(t, "a question", b.check(t, kept, changed, gone, there, later), []string{stored(kept),
			"present Album/02.flac", "absent Album/03.flac", "present Album/04.flac", stored(later)})
		wantLines(t, "the commit asked again", b.commit(t, s.ID), []string{stored(kept), "exists Album/02.flac: a file is there already",
			"failed Album/03.flac: it is no longer in the library", "exists Album/04.flac: a file is there already", stored(later)})
	})
}

// TestTheReceiptsAreGoneThroughUntilTheBridgeStops: at once, and then again and
// again, however short its interval is said to be, until its context ends; and
// what keeps files from being stored is logged once and not each time.
func TestTheReceiptsAreGoneThroughUntilTheBridgeStops(t *testing.T) {
	rec := loggingtest.Record(t)
	b := newReceivingBridge(t, false)
	var files []upFile
	for i := range 3 {
		files = append(files, upFile{"Album/0" + string(rune('1'+i)) + ".flac", pattern(i, 100)})
	}
	b.disk.breaks(noFolder)
	wantLines(t, "the commit", b.commit(t, b.send(t, sender, files...).ID), []string{received(files[0], whyBad), received(files[1], whyBad), received(files[2], whyBad)})

	var tries atomic.Int32
	enough := make(chan struct{})
	b.disk.breaks(func(name string) error {
		if err := noFolder(name); err != nil && tries.Add(1) <= 20 {
			return err
		}
		return nil
	})
	b.receipts = &told{keeper: b.keeps, after: 3, done: enough}
	ctx, stop := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		b.RunReceipts(ctx, time.Millisecond)
	}()
	t.Cleanup(func() { stop(); waitFor(t, "the end of the passes", ended) })
	waitFor(t, "every file to be stored", enough)
	stop()
	waitFor(t, "the end of the passes", ended)
	if n := len(rec.Lines("received files are not stored yet: their folders could not be synced")); n != 1 {
		t.Errorf("why they are not stored yet is logged %d times, want once", n)
	}
	wantLines(t, "a question", b.check(t, files...), []string{stored(files[0]), stored(files[1]), stored(files[2])})

	stopped, end := context.WithCancel(t.Context())
	end()
	b.RunReceipts(stopped, 0)
}

// told tells the test once so many files were called stored.
type told struct {
	*keeper
	after int
	done  chan struct{}
}

func (w *told) MarkUploadStored(ctx context.Context, r manifest.UploadReceipt, at time.Time) (bool, error) {
	ok, err := w.keeper.MarkUploadStored(ctx, r, at)
	if ok {
		if w.after--; w.after == 0 {
			close(w.done)
		}
	}
	return ok, err
}

// TestMoreReceiptsThanAPageAreAllGoneThrough: a pass reads the receipts that are not
// stored in pages, and one that stays as it is does not keep it on its page.
func TestMoreReceiptsThanAPageAreAllGoneThrough(t *testing.T) {
	b := newReceivingBridge(t, false)
	must(t, os.Mkdir(b.at("Album"), 0o755))
	const n = receiptsPage + 7
	for i := range n {
		f := upFile{filepath.ToSlash(filepath.Join("Album", string(rune('a'+i/26/26))+string(rune('a'+i/26%26))+string(rune('a'+i%26))+".flac")), pattern(i, 10)}
		must(t, os.WriteFile(b.at(f.path), f.body, 0o644))
		info, err := os.Stat(b.at(f.path))
		must(t, err)
		if i%2 == 0 {
			info = nil
		}
		at := int64(1)
		if info != nil {
			at = info.ModTime().UnixNano()
		}
		must(t, b.keeps.PutUploadReceipt(t.Context(), manifest.UploadReceipt{Root: b.root, Path: f.path, Size: 10, ModTimeNS: at, SHA256: sumOf(f.body), ReceivedAt: 1}))
	}
	must(t, b.settleReceived(t.Context()))
	left, err := b.keeps.UnstoredUploadReceipts(t.Context(), b.root, "", n)
	must(t, err)
	if len(left) != (n+1)/2 {
		t.Errorf("%d receipts are not stored after the pass, want the %d whose files are others", len(left), (n+1)/2)
	}
}

// TestAPassSaysWhatTheIndexSays: an index that cannot be read ends the pass with
// its error, and the bridge's own end with that.
func TestAPassSaysWhatTheIndexSays(t *testing.T) {
	b := newReceivingBridge(t, false)
	f := upFile{"Album/01.flac", pattern(1, 100)}
	b.disk.breaks(noFolder)
	wantLines(t, "the commit", b.commit(t, b.send(t, sender, f).ID), []string{received(f, whyBad)})
	if err := b.settleReceived(t.Context()); !errors.Is(err, syscall.EIO) {
		t.Errorf("the pass over a bad disk: %v, want what the disk says", err)
	}
	ctx, stop := context.WithCancel(t.Context())
	stop()
	if err := b.settleReceived(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("the pass of a bridge that stops: %v, want context.Canceled", err)
	}
	must(t, b.keeps.Close())
	if err := b.settleReceived(t.Context()); err == nil {
		t.Error("the pass over a closed index ends with no error")
	}
	if got, err := b.Receiver(sender).Check(t.Context(), []FileQuery{{f.path, 100}}); err == nil {
		t.Errorf("a question over a closed index: %+v, want an error", got)
	}
}
