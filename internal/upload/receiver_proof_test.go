package upload

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// mountedBridge is a receivingBridge whose library lies on a mount of remote
// storage, which answers as one of rclone 1.76 with a full cache was measured to: no
// rename that replaces nothing, success for every sync, and a rename that moves the
// file's time by 38 µs unless it was set. Uploads are staged on a disk of the
// bridge's own.
type mountedBridge struct {
	*receivingBridge
	data    string   // the bridge's data directory
	doc     string   // where the proof document is
	limit   int64    // upload.receiverMaxBacklogBytes
	without bool     // whether the next start is one without upload.receiverProofFile
	folders []string // the library folders of the next start
	timed   sync.Map // the files whose time was set, by path
}

func newMountedBridge(t *testing.T) *mountedBridge {
	t.Helper()
	return mounted(t, newReceivingBridge(t, true))
}

// mounted has the library of a bridge lie on such a mount from its next start on,
// which it makes.
func mounted(t *testing.T, on *receivingBridge) *mountedBridge {
	t.Helper()
	b := &mountedBridge{receivingBridge: on, data: t.TempDir(), folders: []string{on.root}}
	b.doc = filepath.Join(t.TempDir(), "stored.json")
	b.again()
	return b
}

// again is anew, two minutes ago: no document counts that is from before then.
func (b *mountedBridge) again() {
	b.anew()
	b.later(2 * time.Minute)
}

// anew starts the bridge anew over the same folders and the same database.
func (b *mountedBridge) anew() {
	folders := b.folders
	b.opts = []Option{WithDataDir(fsutil.DataDir{Dir: b.data}), func(m *Manager) { m.roots = func() []string { return folders } }}
	if !b.without {
		b.opts = append(b.opts, WithReceiverProof(b.doc, b.limit, b.keeps))
	}
	b.begin()
	b.recv.syncFile, b.recv.syncDir = func(*os.File) error { return nil }, func(string) error { return nil }
	b.recv.rename = func(_, to string) error {
		if _, err := os.Lstat(to); err == nil {
			return fs.ErrExist
		}
		return fsutil.ErrNoReplaceUnsupported
	}
	b.recv.setTime = func(name string, at time.Time) error {
		b.timed.Store(name, true)
		return os.Chtimes(name, at, at)
	}
	b.recv.replace = func(from, to string) error {
		info, err := os.Lstat(from)
		if err == nil {
			err = os.Rename(from, to)
		}
		if _, set := b.timed.LoadAndDelete(from); err == nil && !set {
			moved := info.ModTime().Add(38 * time.Microsecond)
			err = os.Chtimes(to, moved, moved)
		}
		return err
	}
}

// stop is stopAt for a mount: the bridge stops where a commit of sender's comes to
// step for the nth time, and is started again an hour later.
func (b *mountedBridge) stop(t *testing.T, sid, step string, nth int32) {
	t.Helper()
	held, free := b.holdAt(t, step, nth)
	comesFirst(t, "coming to "+step, held, b.commitBeside(t, sid, free).ended)
	b.later(time.Hour)
	b.again()
}

// lines is one line a file, as said gives them. What this disk has synced says
// nothing of storage behind a mount, so it is not asked.
func lines(files []FileAnswer) (out []string) {
	for _, f := range files {
		line := f.State + " " + f.Path
		if f.SHA256 != "" {
			line += " " + f.SHA256[:8]
		}
		if f.Reason != "" {
			line += ": " + f.Reason
		}
		out = append(out, line)
	}
	return out
}

func (b *mountedBridge) commit(t *testing.T, sid string) []string {
	t.Helper()
	res, err := b.Receiver(sender).Commit(t.Context(), sid)
	if err != nil {
		return []string{"error: " + err.Error()}
	}
	return lines(res.Files)
}

func (b *mountedBridge) check(t *testing.T, files ...upFile) []string {
	t.Helper()
	var ask []FileQuery
	for _, f := range files {
		ask = append(ask, FileQuery{Path: f.path, Size: int64(len(f.body))})
	}
	got, err := b.Receiver(stranger).Check(t.Context(), ask)
	if err != nil {
		return []string{"error: " + err.Error()}
	}
	return lines(got)
}

// waits is the line of a file the storage has not shown yet.
func waits(f upFile) string {
	return "received " + f.path + " " + sumOf(f.body)[:8] + ": the storage has not confirmed it yet"
}

func waitingLines(files ...upFile) (out []string) {
	for _, f := range files {
		out = append(out, waits(f))
	}
	return out
}

// land sends files and commits them, each a moment after the one before.
func (b *mountedBridge) land(t *testing.T, files ...upFile) {
	t.Helper()
	for _, f := range files {
		b.later(time.Second)
		wantLines(t, "the commit of "+f.path, b.commit(t, b.send(t, sender, f).ID), waitingLines(f))
	}
}

// shown is a file of a proof document.
type shown struct {
	Path     string    `json:"path"`
	Size     int64     `json:"size"`
	StoredAt time.Time `json:"storedAt"`
}

// proofOf is the document that lists files at the time listed.
func proofOf(t *testing.T, listed time.Time, files ...shown) []byte {
	t.Helper()
	if files == nil {
		files = []shown{}
	}
	out, err := json.Marshal(map[string]any{"schemaVersion": 1, "listedAt": listed, "files": files})
	must(t, err)
	return out
}

// put has the proof document hold body, and is the pass after it.
func (b *mountedBridge) put(t *testing.T, body []byte) {
	t.Helper()
	must(t, os.RemoveAll(b.doc))
	must(t, os.WriteFile(b.doc, body, 0o600))
	b.provePass(t.Context())
}

// confirm has the storage show files, each stored just now, and is the pass after it.
func (b *mountedBridge) confirm(t *testing.T, files ...upFile) {
	t.Helper()
	b.later(time.Second)
	var out []shown
	for _, f := range files {
		out = append(out, shown{f.path, int64(len(f.body)), b.now()})
	}
	b.put(t, proofOf(t, b.now(), out...))
}

// asked is what the bridge asks the storage about, one line a file, and since when
// the oldest of all that wait has.
func (b *mountedBridge) asked(t *testing.T) (files []string, oldest string) {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(b.data, "unproven.json"))
	must(t, err)
	var got struct {
		SchemaVersion    int
		OldestReceivedAt string
		Files            []struct {
			Path string
			Size int64
		}
	}
	must(t, json.Unmarshal(body, &got))
	for _, f := range got.Files {
		files = append(files, fmt.Sprint(f.Path, " ", f.Size))
	}
	return files, got.OldestReceivedAt
}

func (b *mountedBridge) wantAsked(t *testing.T, when string, want ...upFile) {
	t.Helper()
	var out []string
	for _, f := range want {
		out = append(out, fmt.Sprint(f.path, " ", len(f.body)))
	}
	got, _ := b.asked(t)
	wantLines(t, "what is asked about "+when, got, out)
}

// TestAFileOnAMountIsStoredByTheProofAlone: every sync succeeds on the mount and
// says nothing. A file is received at the commit, at a check, at a pass, at the
// commit asked again and after a start, until the proof document names it.
func TestAFileOnAMountIsStoredByTheProofAlone(t *testing.T) {
	b := newMountedBridge(t)
	f, empty := upFile{"Album/CD 2/01.flac", pattern(1, 70_000)}, upFile{"Album/cover.jpg", nil}
	s := b.send(t, sender, f, empty)
	want := waitingLines(f, empty)
	res, err := b.Receiver(sender).Commit(t.Context(), s.ID)
	must(t, err)
	wantLines(t, "the commit", lines(res.Files), want)
	wantLines(t, "the folders to scan", res.ScanDirs, []string{"Album", "Album/CD 2"})
	wantFile(t, b.at(f.path), f.body)
	wantFile(t, b.at(empty.path), nil)
	wantLines(t, "the library", b.music(t), []string{"Album", "Album/CD 2", "Album/CD 2/01.flac", "Album/cover.jpg"})
	if rec, ok := b.receiptOf(t, f.path); !ok || rec.Proof != manifest.ProofDocument || !stillFits(rec) {
		t.Errorf("the receipt is %+v (%v), want one of the proof document's that the file still fits", rec, ok)
	}
	must(t, b.pass(t))
	b.provePass(t.Context())
	wantLines(t, "a check", b.check(t, f, empty), want)
	wantLines(t, "the commit asked again", b.commit(t, s.ID), want)
	b.again()
	must(t, b.pass(t))
	wantLines(t, "a check after a start", b.check(t, f, empty), want)

	b.confirm(t, f)
	wantLines(t, "a check once the proof names one", b.check(t, f, empty), []string{stored(f), waits(empty)})
	b.confirm(t, empty)
	wantLines(t, "the commit once it named both", b.commit(t, s.ID), []string{stored(f), stored(empty)})
	b.without = true
	b.again()
	wantLines(t, "a check without the setting", b.check(t, f, empty), []string{stored(f), stored(empty)})
}

// TestOnlyAProofThatFitsMakesAFileStored: a document that says something else, or
// that cannot be trusted in any part of it, leaves the file received. The right one
// makes it stored in the end, so that nothing but the document was missing.
func TestOnlyAProofThatFitsMakesAFileStored(t *testing.T) {
	b := newMountedBridge(t)
	f := upFile{"Album/01.flac", pattern(1, 3000)}
	b.land(t, f)
	rec, _ := b.receiptOf(t, f.path)
	came := time.Unix(0, rec.ReceivedAt)
	b.later(49 * time.Hour)
	now, one := b.now(), shown{f.path, 3000, came}
	with := func(change func(s *shown)) shown { s := one; change(&s); return s }
	many := make([]shown, 5001)
	for i := range many {
		many[i] = shown{fmt.Sprintf("Many/%d.flac", i), 1, came}
	}
	entry := fmt.Sprintf(`{"path":%q,"size":3000,"storedAt":%q}`, f.path, came.Format(time.RFC3339Nano))
	raw := func(format string) []byte {
		return []byte(strings.NewReplacer("LISTED", now.Format(time.RFC3339Nano), "ENTRY", entry).Replace(format))
	}
	right := proofOf(t, now, one)
	for what, doc := range map[string][]byte{
		"another size":              proofOf(t, now, with(func(s *shown) { s.Size++ })),
		"stored before it came":     proofOf(t, now, with(func(s *shown) { s.StoredAt = came.Add(-1) })),
		"stored after the list":     proofOf(t, now, with(func(s *shown) { s.StoredAt = now.Add(time.Second) })),
		"a list too old":            proofOf(t, now.Add(-24*time.Hour-time.Second), one),
		"another file":              proofOf(t, now, with(func(s *shown) { s.Path = "Album/02.flac" })),
		"no file":                   proofOf(t, now),
		"one path twice":            proofOf(t, now, one, one),
		"a path out of the library": proofOf(t, now, one, shown{"../01.flac", 1, came}),
		"a second spelling":         proofOf(t, now, one, shown{"Zoe\u0308.flac", 1, came}),
		"a size below nothing":      proofOf(t, now, one, shown{"02.flac", -1, came}),
		"too many files":            proofOf(t, now, append(many, one)...),
		"nothing":                   nil,
		"no JSON":                   []byte("stored"),
		"half of it":                right[:len(right)-2],
		"more after it":             append(slices.Clone(right), " {}"...),
		"larger than 4 MiB":         append(slices.Clone(right), strings.Repeat(" ", 4<<20)...),
		"an unknown member":         raw(`{"schemaVersion":1,"listedAt":"LISTED","files":[ENTRY],"more":1}`),
		"another version":           raw(`{"schemaVersion":2,"listedAt":"LISTED","files":[ENTRY]}`),
		"no version":                raw(`{"listedAt":"LISTED","files":[ENTRY]}`),
		"no time":                   raw(`{"schemaVersion":1,"files":[ENTRY]}`),
		"no files":                  raw(`{"schemaVersion":1,"listedAt":"LISTED"}`),
		"a file without its size":   raw(`{"schemaVersion":1,"listedAt":"LISTED","files":[ENTRY,{"path":"a.flac","storedAt":"LISTED"}]}`),
		"a file without its time":   raw(`{"schemaVersion":1,"listedAt":"LISTED","files":[ENTRY,{"path":"a.flac","size":1}]}`),
		"a file without its path":   raw(`{"schemaVersion":1,"listedAt":"LISTED","files":[ENTRY,{"size":1,"storedAt":"LISTED"}]}`),
	} {
		b.put(t, doc)
		wantLines(t, "a check after a proof with "+what, b.check(t, f), waitingLines(f))
	}
	must(t, os.WriteFile(b.doc, right, 0o600))
	if _, err := b.readProof(); err != nil {
		t.Errorf("after them the right proof does not count either: %v; so none of them was refused for itself", err)
	}
	elsewhere := b.doc + ".real"
	must(t, os.WriteFile(elsewhere, right, 0o600))
	must(t, os.Remove(b.doc))
	must(t, os.Mkdir(b.doc, 0o700))
	b.provePass(t.Context())
	wantLines(t, "a check with a folder in the proof's place", b.check(t, f), waitingLines(f))
	must(t, os.Remove(b.doc))
	if err := os.Symlink(elsewhere, b.doc); err == nil {
		b.provePass(t.Context())
		wantLines(t, "a check with a link in the proof's place", b.check(t, f), waitingLines(f))
	}
	must(t, os.RemoveAll(b.doc))
	// Behind the others, since after it nothing counts that was not listed later.
	b.put(t, proofOf(t, now.Add(2*time.Minute+time.Second), one))
	wantLines(t, "a check after a list from the future", b.check(t, f), waitingLines(f))
	b.again()
	b.put(t, proofOf(t, now.Add(2*time.Minute), one))
	wantLines(t, "a check after a list from two minutes after the start", b.check(t, f), waitingLines(f))

	b.put(t, proofOf(t, now.Add(2*time.Minute+1), one))
	wantLines(t, "a check after the right proof", b.check(t, f), []string{stored(f)})
}

// TestADocumentThatCanBeReadTwoWaysIsNone: a member that stands twice, or in other
// letters than its own, is one thing to one reader and another to the next, and a second
// list can leave an entry the size and the time of the one that was there before. Such a
// document is none, whatever else it says. The same one without that counts.
func TestADocumentThatCanBeReadTwoWaysIsNone(t *testing.T) {
	f := upFile{"Album/01.flac", pattern(1, 3000)}
	const (
		right = `{"schemaVersion":1,"listedAt":"TIME","files":[{"path":"Album/01.flac","size":3000,"storedAt":"TIME"}]}`
		early = `"2026-01-01T00:00:00Z"`
	)
	docs := map[string]string{
		"a second list by path alone": strings.TrimSuffix(strings.Replace(right, "01.flac", "02.flac", 1), "}") + `,"files":[{"path":"Album/01.flac"}]}`,
		"a byte that is no text":      strings.Replace(right, "}]", `},{"path":"`+"\xff"+`.flac","size":1,"storedAt":"TIME"}]`, 1),
	}
	for name, other := range map[string]string{
		"schemaVersion": "2", "listedAt": early, "files": "[]", "path": `"Album/02.flac"`, "size": "1", "storedAt": early,
	} {
		letters := strings.ToUpper(name[:1]) + name[1:]
		docs[name+" twice"] = strings.Replace(right, `"`+name+`":`, `"`+name+`":`+other+`,"`+name+`":`, 1)
		docs[letters] = strings.Replace(right, `"`+name+`":`, `"`+letters+`":`, 1)
		docs[letters+" beside it"] = strings.Replace(right, `"`+name+`":`, `"`+letters+`":`+other+`,"`+name+`":`, 1)
	}
	for what, doc := range docs {
		t.Run(what, func(t *testing.T) {
			b := newMountedBridge(t)
			b.land(t, f)
			b.later(time.Second)
			now := func(doc string) []byte {
				return []byte(strings.ReplaceAll(doc, "TIME", b.now().Format(time.RFC3339Nano)))
			}
			b.put(t, now(doc))
			if _, err := b.readProof(); !errors.Is(err, errProofForm) {
				t.Errorf("the document %q is answered %v, want %v", doc, err, errProofForm)
			}
			wantLines(t, "a check after it", b.check(t, f), waitingLines(f))
			b.put(t, now(right))
			wantLines(t, "a check after the one it should be", b.check(t, f), []string{stored(f)})
		})
	}
}

// TestADocumentFromBeforeCountsNowhere: a document can be listed before the bridge turns
// to another library folder, or before it starts, and come into its place after that,
// and the clock it was listed by can be ahead by as much as is let pass. It stores
// nothing in the folder that is first now, where a file of that path and size waits, not
// at once and not later. One that was listed more than two minutes after does.
func TestADocumentFromBeforeCountsNowhere(t *testing.T) {
	f := upFile{"Album/01.flac", pattern(1, 3000)}
	for what, turn := range map[string]func(b *mountedBridge){
		"a turn":  func(b *mountedBridge) { folders := b.folders; b.roots = func() []string { return folders } },
		"a start": (*mountedBridge).anew,
	} {
		t.Run(what, func(t *testing.T) {
			b, other := newMountedBridge(t), t.TempDir()
			b.land(t, f)
			b.folders = []string{other, b.root}
			b.again()
			b.provePass(t.Context())

			b.folders = []string{b.root, other}
			turn(b)
			b.provePass(t.Context())
			at := b.now()
			proof := func(listed time.Duration) []byte { return proofOf(t, at.Add(listed), shown{f.path, 3000, at}) }
			waits := func(when string) {
				t.Helper()
				wantLines(t, "a check "+when, b.check(t, f), waitingLines(f))
			}
			b.put(t, proof(90*time.Second))
			waits("once the other folder's document has come")
			for range 3 {
				b.later(time.Minute)
				b.provePass(t.Context())
				waits("a while later")
			}
			b.put(t, proof(2*time.Minute))
			waits("after one that was listed two minutes after " + what)
			b.put(t, proof(2*time.Minute+1))
			wantLines(t, "a check after one that was listed later than that", b.check(t, f), []string{stored(f)})
		})
	}
}

// TestADocumentEveryFewMinutesStoresAsEver: those two minutes are all that a start costs.
func TestADocumentEveryFewMinutesStoresAsEver(t *testing.T) {
	b := newMountedBridge(t)
	f := upFile{"Album/01.flac", pattern(1, 3000)}
	b.land(t, f)
	b.anew()
	for _, c := range []struct {
		after time.Duration
		want  string
	}{{time.Minute, waits(f)}, {5 * time.Minute, stored(f)}} {
		b.later(c.after)
		b.put(t, proofOf(t, b.now().Add(-10*time.Second), shown{f.path, 3000, b.oldest(t, f).Add(time.Second)}))
		wantLines(t, fmt.Sprintf("a check %v later", c.after), b.check(t, f), []string{c.want})
	}
}

// TestADocumentOfTheFutureNeverCounts: one that was ahead of this clock by more than is
// let pass says nothing later either, once the clock has come to it. So too where nobody
// asked it as it came, since nothing waited or the library was away. One that was listed
// after it counts.
func TestADocumentOfTheFutureNeverCounts(t *testing.T) {
	f := upFile{"Album/01.flac", pattern(1, 3000)}
	for what, meanwhile := range map[string]func(t *testing.T, b *mountedBridge, comes func()){
		"while a file waits": func(t *testing.T, b *mountedBridge, comes func()) {
			b.land(t, f)
			comes()
			b.later(4 * time.Minute)
		},
		"while nothing waits": func(t *testing.T, b *mountedBridge, comes func()) {
			comes()
			b.later(4 * time.Minute)
			b.land(t, f)
		},
		"while the library is away": func(t *testing.T, b *mountedBridge, comes func()) {
			b.land(t, f)
			must(t, os.Rename(b.root, b.root+".away"))
			comes()
			b.later(4 * time.Minute)
			must(t, os.Rename(b.root+".away", b.root))
		},
	} {
		t.Run(what, func(t *testing.T) {
			b := newMountedBridge(t)
			ahead := b.now().Add(5 * time.Minute)
			meanwhile(t, b, func() { b.put(t, proofOf(t, ahead, shown{f.path, 3000, ahead})) })
			for range 3 {
				b.provePass(t.Context())
				wantLines(t, "a check at "+b.now().Sub(ahead).String()+" from its time", b.check(t, f), waitingLines(f))
				b.later(time.Minute)
			}
			b.put(t, proofOf(t, ahead.Add(-1), shown{f.path, 3000, ahead.Add(-1)}))
			wantLines(t, "a check after one that was listed before it", b.check(t, f), waitingLines(f))
			b.put(t, proofOf(t, ahead.Add(1), shown{f.path, 3000, ahead}))
			wantLines(t, "a check after one that was listed after it", b.check(t, f), []string{stored(f)})
		})
	}
}

// TestAFileThatIsNoLongerTheReceiptsIsNotStored: the storage can still show what
// was replaced or removed here meanwhile. The file that replaces one here is as long and
// does not have the time that a commit gives a file before it lands, which is left out:
// by its size and that time a receipt knows its file.
func TestAFileThatIsNoLongerTheReceiptsIsNotStored(t *testing.T) {
	b := newMountedBridge(t)
	f, g := upFile{"Album/01.flac", pattern(1, 3000)}, upFile{"Album/02.flac", pattern(2, 3000)}
	b.land(t, f, g)
	putFile(t, b.at(f.path), pattern(3, 3000))
	must(t, os.Remove(b.at(g.path)))
	b.confirm(t, f, g)
	for _, h := range []upFile{f, g} {
		if rec, ok := b.receiptOf(t, h.path); !ok || rec.StoredAt != 0 {
			t.Errorf("the receipt of %s is %+v (%v), want one that waits", h.path, rec, ok)
		}
	}
	wantLines(t, "a check of the replaced one", b.check(t, f), []string{"present " + f.path})
}

// TestAReceiptKeepsHowItIsProved: that a file waits for the proof document belongs to
// its receipt. A commit stops at the limit after its first file, the database is lost
// and the next start is one without the setting: the claim says how the file is
// proved, and no sync makes it stored.
func TestAReceiptKeepsHowItIsProved(t *testing.T) {
	b := newMountedBridge(t)
	b.limit = 1000
	b.again()
	f, g := upFile{"Album/01.flac", pattern(1, 3000)}, upFile{"Album/02.flac", pattern(2, 3000)}
	s := b.send(t, sender, f, g)
	wantLines(t, "the commit", b.commit(t, s.ID), []string{waits(f), "failed " + g.path + ": " + errBacklogStop})

	b.newIndex(t)
	b.without = true
	b.again()
	log := loggingtest.Record(t)
	cannot := "failed " + g.path + ": the library's storage cannot place a file without the risk of replacing one"
	wantLines(t, "the commit without the setting", b.commit(t, s.ID), []string{waits(f), cannot})
	for range 2 {
		must(t, b.pass(t))
	}
	wantLines(t, "a check after two passes", b.check(t, f), waitingLines(f))
	if rec, ok := b.receiptOf(t, f.path); !ok || rec.Proof != manifest.ProofDocument || rec.StoredAt != 0 {
		t.Errorf("the receipt is %+v (%v), want one that waits for the document", rec, ok)
	}
	if got := log.Lines("received files wait for a proof document, and this bridge reads none for their library folder"); len(got) != 1 {
		t.Errorf("%d lines say why the file stays received, want 1: %q", len(got), got)
	}
}

const errBacklogStop = "too much of what came before still waits for the storage to confirm it; commit again later"

// TestAListKeepsHowItsFilesAreProved: receipts that come back from a finished list,
// after the database lost them, wait for the document as before.
func TestAListKeepsHowItsFilesAreProved(t *testing.T) {
	b := newMountedBridge(t)
	f := upFile{"Album/01.flac", pattern(1, 3000)}
	s := b.send(t, sender, f)
	wantLines(t, "the commit", b.commit(t, s.ID), waitingLines(f))
	was, _ := b.receiptOf(t, f.path)
	b.later(time.Hour)
	b.newIndex(t)
	b.without = true
	b.again()
	must(t, b.pass(t))
	if rec, ok := b.receiptOf(t, f.path); !ok || rec != was {
		t.Errorf("the receipt that came back is %+v (%v), want %+v", rec, ok, was)
	}
	wantLines(t, "the commit asked again", b.commit(t, s.ID), waitingLines(f))
	b.without = false
	b.again()
	b.confirm(t, f)
	wantLines(t, "the commit once the storage has shown it", b.commit(t, s.ID), []string{stored(f)})
}

// wantWaiting holds the database to a receipt of f that waits for the document.
func (b *mountedBridge) wantWaiting(t *testing.T, f upFile) {
	t.Helper()
	if rec, ok := b.receiptOf(t, f.path); !ok || rec.Proof != manifest.ProofDocument || rec.StoredAt != 0 {
		t.Errorf("the receipt of %s is %+v (%v), want one that waits for the document", f.path, rec, ok)
	}
}

// competing is a bridge with two sessions that bring the same file: older was begun before
// the setting came, and lands after it. For the older one it can have another name.
func competing(t *testing.T, f upFile, named ...string) (b *mountedBridge, older, lands string) {
	t.Helper()
	on, was := newReceivingBridge(t, true), f
	for _, was.path = range named {
	}
	older = on.send(t, sender, was).ID
	b = mounted(t, on)
	return b, older, b.send(t, sender, f).ID
}

// whatIsLeft is how a file can be in the library with nothing in the database that says
// how it is proved, as the bridge starts: its commit stopped before the receipt was
// written, and only its claim tells of it, or the session has ended, and a power cut
// took the receipt.
var whatIsLeft = map[string]func(t *testing.T, b *mountedBridge, sid string){
	"a claim": func(t *testing.T, b *mountedBridge, sid string) { b.stop(t, sid, "folders synced", 1) },
	"a finished list": func(t *testing.T, b *mountedBridge, sid string) {
		if got := b.commit(t, sid); len(got) != 1 || !strings.HasPrefix(got[0], "received ") {
			t.Fatalf("the commit that lands the file: %q", got)
		}
		b.newIndex(t)
		b.again()
	},
}

// TestAClaimCountsAtEveryStart: what a claim says of a file, and a finished list, holds
// under any settings, and in a library folder too that is not the first any more. The
// file waits for the document, for the session that landed it and for a check, whoever
// asks first. For an older session of the same file, whose own files a sync would have
// called stored, it is there and no more.
func TestAClaimCountsAtEveryStart(t *testing.T) {
	other := t.TempDir()
	f := upFile{"Album/01.flac", pattern(1, 3000)}
	for what, change := range map[string]struct {
		make  func(b *mountedBridge)
		check []string // which speaks of the first folder
	}{
		"without the setting":       {func(b *mountedBridge) { b.without = true }, waitingLines(f)},
		"with another folder first": {func(b *mountedBridge) { b.folders = []string{other, b.root} }, []string{"absent " + f.path}},
	} {
		for left, leave := range whatIsLeft {
			for first := range 3 {
				t.Run(fmt.Sprintf("%s/%s/%d", what, left, first), func(t *testing.T) {
					b, older, lands := competing(t, f)
					change.make(b)
					leave(t, b, lands)
					asks := []func(){
						func() {
							wantLines(t, "the older session's commit", b.commit(t, older), []string{"exists " + f.path + ": a file is there already"})
						},
						func() { wantLines(t, "the commit of the one that landed it", b.commit(t, lands), waitingLines(f)) },
						func() { wantLines(t, "a check", b.check(t, f), change.check) },
					}
					for i := range asks {
						asks[(first+i)%len(asks)]()
					}
					must(t, b.pass(t))
					b.wantWaiting(t, f)
				})
			}
		}
	}
}

// TestAFileAMountShowsLateIsNotCalledStored: after a power cut a mount can show a file only
// once its cache has brought it to the storage, and so after the start's look at what the
// claims name. No receipt tells of the file then: that its path is claimed says, for any
// other session of it, that the document has to prove it.
func TestAFileAMountShowsLateIsNotCalledStored(t *testing.T) {
	f := upFile{"Album/01.flac", pattern(1, 3000)}
	b, older, lands := competing(t, f)
	b.without = true
	b.stop(t, lands, "renamed", 1)
	late := filepath.Join(t.TempDir(), "01.flac")
	must(t, os.Rename(b.at(f.path), late))
	wantLines(t, "a check while the mount does not show it", b.check(t, f), []string{"absent " + f.path})
	must(t, os.Rename(late, b.at(f.path)))
	wantLines(t, "the older session's commit", b.commit(t, older), []string{"exists " + f.path + ": a file is there already"})
	wantLines(t, "the commit of the one that landed it", b.commit(t, lands), waitingLines(f))
	b.wantWaiting(t, f)
}

// TestAStagingFolderThatCannotBeListedKeepsNoCommit: a session in the library itself needs
// nothing of the staging folder. Without the setting it ends as ever while that cannot be
// listed, and only a file that it did not place itself is not called stored then. With the
// setting nothing is answered, since a claim there is not seen. Windows says of a file in
// the folder's place that there is no folder, which is no error.
func TestAStagingFolderThatCannotBeListedKeepsNoCommit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a file in a folder's place reads as no folder there")
	}
	f, g := upFile{"Album/01.flac", pattern(1, 3000)}, upFile{"Album/02.flac", pattern(2, 3000)}
	b := newReceivingBridge(t, false)
	s := b.send(t, sender, f, g)
	putFile(t, b.at(g.path), g.body)
	b.staging = t.TempDir()
	b.begin()
	must(t, os.WriteFile(b.places(b.root)[0].dir, nil, 0o600))
	wantLines(t, "the commit", b.commit(t, s.ID), []string{stored(f), "exists " + g.path + ": a file is there already"})

	m := mounted(t, b)
	if got := m.check(t, f); len(got) != 1 || !strings.HasPrefix(got[0], "error: ") {
		t.Errorf("a check with the setting: %q, want an error", got)
	}
}

// TestAFileInOtherLettersIsNotCalledStored: storage can find a file under its name in
// other letters too, where the database knows it by one of them alone. While anything
// waits for the document in a library folder, a file there that the database does not know
// is not taken for one that a sync can prove, however many files wait for that before it.
func TestAFileInOtherLettersIsNotCalledStored(t *testing.T) {
	f := upFile{"Album/01.flac", pattern(1, 3000)}
	for left, leave := range whatIsLeft {
		t.Run(left, func(t *testing.T) {
			b, older, lands := competing(t, f, "album/01.flac")
			b.without = true
			leave(t, b, lands)
			must(t, os.MkdirAll(b.at("album"), 0o755))
			if err := os.Link(b.at(f.path), b.at("album/01.flac")); err != nil && !errors.Is(err, fs.ErrExist) {
				t.Skipf("no second name can be made here: %v", err)
			}
			for i := range receiptsPage {
				must(t, b.keeps.PutUploadReceipt(t.Context(), manifest.UploadReceipt{Root: b.root, Path: fmt.Sprintf("A/%03d.flac", i),
					Size: 1, SHA256: sumOf(f.body), ReceivedAt: 1}))
			}
			wantLines(t, "the older session's commit", b.commit(t, older), []string{"exists album/01.flac: a file is there already"})
			if rec, ok := b.receiptOf(t, "album/01.flac"); ok {
				t.Errorf("the receipt of the other name is %+v, want none", rec)
			}
		})
	}
}

// TestAKnownFileAsksNothingOfWhatWaits: a file the database knows as another session's is
// there and no more, whatever else waits. On a disk that never syncs a folder everything
// does, and a commit would go through all of it for each file.
func TestAKnownFileAsksNothingOfWhatWaits(t *testing.T) {
	b, f := newReceivingBridge(t, false), upFile{"Album/01.flac", pattern(1, 3000)}
	s := b.send(t, sender, f)
	wantLines(t, "the first commit", b.commit(t, b.send(t, sender, f).ID), []string{stored(f)})
	index := &faulty{keeper: b.keeps, read: errors.New("database is locked")}
	b.receipts = index
	wantLines(t, "the commit", b.commit(t, s.ID), []string{"exists " + f.path + ": a file is there already"})
	if n := index.asked.Load(); n != 0 {
		t.Errorf("the database was asked %d times what waits, want none", n)
	}
}

// TestWhatCannotBeReadAtAStartLeavesADoubt: a claim or a finished list that cannot be read
// may be about any file, and one whose file cannot be looked at tells nothing of it now. So
// the bridge reads no file any more that it has no receipt of: it is there, and a sync
// says nothing of it. A database that does not answer fails the commit.
func TestWhatCannotBeReadAtAStartLeavesADoubt(t *testing.T) {
	f := upFile{"Album/01.flac", pattern(1, 3000)}
	there := []string{"exists " + f.path + ": a file is there already"}
	for what, c := range map[string]struct{ left, damaged string }{
		"a claim":                    {"a claim", "*" + claimSuffix},
		"a finished list":            {"a finished list", endedName},
		"whose the finished list is": {"a finished list", "manifest.json"},
	} {
		t.Run(what, func(t *testing.T) {
			b, older, lands := competing(t, f)
			b.without = true
			whatIsLeft[c.left](t, b, lands)
			names, err := filepath.Glob(filepath.Join(b.places(b.root)[0].dir, lands, c.damaged))
			must(t, err)
			if len(names) != 1 {
				t.Fatalf("the records are %q, want one", names)
			}
			must(t, os.WriteFile(names[0], []byte("{"), 0o600))
			wantLines(t, "the older session's commit", b.commit(t, older), there)
		})
	}
	for left, leave := range whatIsLeft {
		t.Run("a look at the file of "+left, func(t *testing.T) {
			if runtime.GOOS == "windows" || os.Geteuid() == 0 {
				t.Skip("every folder can be read here")
			}
			b, older, lands := competing(t, f)
			b.without = true
			leave(t, b, lands)
			folder := filepath.Dir(b.at(f.path))
			must(t, os.Chmod(folder, 0))
			t.Cleanup(func() { _ = os.Chmod(folder, 0o755) })
			if got := b.check(t, f); len(got) != 1 || !strings.HasPrefix(got[0], "error: ") {
				t.Errorf("a check of a folder that cannot be read: %q", got)
			}
			must(t, os.Chmod(folder, 0o755))
			wantLines(t, "the older session's commit", b.commit(t, older), there)
		})
		t.Run("a database that takes nothing, with "+left, func(t *testing.T) {
			b, older, lands := competing(t, f)
			b.without = true
			leave(t, b, lands)
			why := errors.New("disk I/O error")
			b.keeps.refuse.Store(&why)
			for range 2 {
				if got := b.commit(t, older); len(got) != 1 || !strings.HasPrefix(got[0], "error: "+errIndex.Error()) {
					t.Errorf("the older session's commit: %q, want the database's error", got)
				}
			}
			b.keeps.refuse.Store(nil)
			wantLines(t, "its commit once the database writes again", b.commit(t, older), there)
			b.wantWaiting(t, f)
		})
	}
}

// TestASessionBegunWithTheSettingCallsNothingStoredByASync: two sessions bring the same
// file. The first one has placed it as its commit stops at the limit, and the database
// loses the receipt. The next start is one without the setting, or has another library
// folder first, and the second session meets the file. No sync says anything of it
// there, so it is not read, and what the database has of it is what the first one's claim
// says. That session has the claim still, and what it brings now waits for the document
// too.
func TestASessionBegunWithTheSettingCallsNothingStoredByASync(t *testing.T) {
	other := t.TempDir()
	for what, change := range map[string]func(b *mountedBridge){
		"without the setting":       func(b *mountedBridge) { b.without = true },
		"with another folder first": func(b *mountedBridge) { b.folders = []string{other, b.root} },
	} {
		t.Run(what, func(t *testing.T) {
			b := newMountedBridge(t)
			b.limit = 1000
			b.again()
			f, g := upFile{"Album/01.flac", pattern(1, 3000)}, upFile{"Album/02.flac", pattern(2, 3000)}
			first, second := b.send(t, sender, f, g), b.send(t, sender, f)
			wantLines(t, "the first commit", b.commit(t, first.ID), []string{waits(f), "failed " + g.path + ": " + errBacklogStop})
			b.newIndex(t)
			change(b)
			b.again()
			wantLines(t, "the second commit", b.commit(t, second.ID), []string{"exists " + f.path + ": a file is there already"})
			b.wantWaiting(t, f)
			cannot := "failed " + g.path + ": the library's storage cannot place a file without the risk of replacing one"
			wantLines(t, "the first commit, asked again", b.commit(t, first.ID), []string{waits(f), cannot})
			b.recv.rename = fsutil.RenameNoReplace
			wantLines(t, "the one after it, on storage that has the rename", b.commit(t, first.ID), waitingLines(f, g))
			must(t, b.pass(t))
			if rec, ok := b.receiptOf(t, g.path); !ok || rec.Proof != manifest.ProofDocument || rec.StoredAt != 0 {
				t.Errorf("after a pass the receipt is %+v (%v), want one that waits for the document", rec, ok)
			}
		})
	}
	t.Run("an empty file that a stop left", func(t *testing.T) {
		b := newMountedBridge(t)
		f := upFile{"Album/01.flac", pattern(1, 3000)}
		s := b.send(t, sender, f)
		b.without = true
		b.stop(t, s.ID, "claimed", 1)
		log := loggingtest.Record(t)
		wantLines(t, "the commit without the setting", b.commit(t, s.ID), []string{"exists " + f.path + emptyThere})
		b.wantEmptySaid(t, log, f, 1)
	})
}

// TestAnotherLibrarysProofStoresNothing: the document is of the first library folder.
// With the folders in another order the one that is still there is of another
// library, and names a path and a size that wait here too.
func TestAnotherLibrarysProofStoresNothing(t *testing.T) {
	b := newMountedBridge(t)
	other := t.TempDir()
	f := upFile{"Album/01.flac", pattern(1, 3000)}
	b.folders = []string{other, b.root}
	b.again()
	b.land(t, f)
	b.folders = []string{b.root, other}
	b.again()
	b.land(t, f)
	b.later(time.Minute)
	must(t, os.WriteFile(b.doc, proofOf(t, b.now(), shown{f.path, 3000, b.now()}), 0o600))
	b.later(time.Minute)
	b.folders = []string{other, b.root}
	b.again()
	b.provePass(t.Context())
	must(t, b.pass(t))
	wantLines(t, "a check of the folder that is first now", b.check(t, f), waitingLines(f))
	if rec, ok := b.receiptOf(t, f.path); !ok || rec.StoredAt != 0 {
		t.Errorf("the receipt of the other folder is %+v (%v), want one that waits", rec, ok)
	}
}

// TestAReceiptThatWaitedForASyncWaitsForTheProof: with the setting there, what this
// disk's sync was to prove is the document's to prove.
func TestAReceiptThatWaitedForASyncWaitsForTheProof(t *testing.T) {
	b := newMountedBridge(t)
	f := upFile{"Album/01.flac", pattern(1, 3000)}
	b.land(t, f)
	rec, _ := b.receiptOf(t, f.path)
	rec.Proof = manifest.ProofSync
	must(t, b.keeps.PutUploadReceipt(t.Context(), rec))
	b.again()
	must(t, b.pass(t))
	b.provePass(t.Context())
	wantLines(t, "a check", b.check(t, f), waitingLines(f))
	if rec, _ := b.receiptOf(t, f.path); rec.Proof != manifest.ProofDocument {
		t.Errorf("the receipt is %+v, want one of the proof document's", rec)
	}
	b.confirm(t, f)
	wantLines(t, "a check after the proof", b.check(t, f), []string{stored(f)})
}

// TestWhatWaitsIsWrittenDown: unproven.json has its form, its order and its mode,
// from the commit on. It is written again only as it changes or is gone, and a write
// that failed is made up for at the next pass.
func TestWhatWaitsIsWrittenDown(t *testing.T) {
	b := newMountedBridge(t)
	name := filepath.Join(b.data, "unproven.json")
	b.provePass(t.Context())
	want := func(when, text string) {
		t.Helper()
		body, err := os.ReadFile(name)
		if string(body) != text {
			t.Errorf("%s unproven.json is %q (%v), want %q", when, body, err, text)
		}
	}
	want("with nothing waiting", `{"schemaVersion":1,"files":[]}`)
	late, early := upFile{"a.flac", pattern(1, 30)}, upFile{"b/é.flac", pattern(2, 20)}
	b.start = time.Date(2026, 3, 1, 8, 0, 0, 120_000_000, time.FixedZone("", 3600))
	b.age.Store(0)
	b.land(t, early, late)
	both := `{"schemaVersion":1,"oldestReceivedAt":"2026-03-01T07:00:01.120000000Z","files":[{"path":"b/é.flac","size":20},{"path":"a.flac","size":30}]}`
	want("after the commits", both)
	info, err := os.Stat(name)
	must(t, err)
	if fsutil.SyncsParentDir && info.Mode().Perm() != 0o600 {
		t.Errorf("its mode is %v, want 0600", info.Mode())
	}
	must(t, os.WriteFile(name, []byte("planted"), 0o600))
	b.provePass(t.Context())
	want("after a pass that changed nothing", "planted")
	must(t, os.Remove(name))
	b.provePass(t.Context())
	want("after a pass that found no list", both)

	must(t, os.Remove(b.at(early.path)))
	log := loggingtest.Record(t)
	must(t, os.Rename(b.data, b.data+".away"))
	b.provePass(t.Context())
	b.provePass(t.Context())
	must(t, os.Rename(b.data+".away", b.data))
	if got := log.Lines("the list of what waits for the storage could not be written; it is tried again"); len(got) != 1 {
		t.Errorf("%d lines say that the list could not be written, want 1: %q", len(got), got)
	}
	b.provePass(t.Context())
	want("with a file gone", `{"schemaVersion":1,"oldestReceivedAt":"2026-03-01T07:00:01.120000000Z","files":[{"path":"a.flac","size":30}]}`)
	putFile(t, b.at(early.path), early.body)
	rec, _ := b.receiptOf(t, early.path)
	chtimes(t, b.at(early.path), time.Unix(0, rec.ModTimeNS))
	b.again()
	b.provePass(t.Context())
	want("with it back", both)
	b.confirm(t, early, late)
	want("with both stored", `{"schemaVersion":1,"files":[]}`)
}

// TestTheListEndsAtItsBounds: 5,000 files or 3 MiB, the longest waiting first. The
// library is away meanwhile, so that every file that waits is listed and none is
// looked at.
func TestTheListEndsAtItsBounds(t *testing.T) {
	b := newMountedBridge(t)
	b.provePass(t.Context())
	must(t, os.Rename(b.root, b.root+".away"))
	put := func(i int, path string) {
		must(t, b.keeps.PutUploadReceipt(t.Context(), manifest.UploadReceipt{Root: b.root, Path: path, Size: 1,
			SHA256: "00", ReceivedAt: b.start.UnixNano() + int64(i), Proof: manifest.ProofDocument}))
	}
	for i := range 5001 {
		put(i, fmt.Sprintf("%04d.flac", i))
	}
	b.provePass(t.Context())
	if got, _ := b.asked(t); len(got) != 5000 || got[0] != "0000.flac 1" || got[4999] != "4999.flac 1" {
		t.Errorf("%d files are asked about, want the 5000 that wait longest", len(got))
	}
	for i := range 2200 {
		put(i, fmt.Sprintf("%04d%s.flac", i, strings.Repeat("x", 1500)))
	}
	b.provePass(t.Context())
	info, err := os.Stat(filepath.Join(b.data, "unproven.json"))
	must(t, err)
	if info.Size() > 3<<20 || info.Size() < 3<<20-2000 {
		t.Errorf("the list has %d bytes, want 3 MiB at most and no file fewer than fit", info.Size())
	}
	if got, _ := b.asked(t); len(got) >= 5000 {
		t.Errorf("%d files are asked about, want the end by the bytes to come first", len(got))
	}
}

// TestNoFileKeepsOthersFromBeingAskedAbout: where more wait than a list holds, two
// proofs in a row that store none of its files move it on, and past the end it
// begins at the front again. A proof that names a file with another size stores
// nothing. One listed before the list was written, or read a second time, is no
// second proof.
func TestNoFileKeepsOthersFromBeingAskedAbout(t *testing.T) {
	b := newMountedBridge(t)
	b.proof.most = 2
	var f [5]upFile
	for i := range f {
		f[i] = upFile{fmt.Sprintf("%d.flac", i), pattern(i, 100)}
	}
	b.later(time.Minute)
	b.land(t, f[:]...)
	b.wantAsked(t, "at first", f[0], f[1])
	b.put(t, proofOf(t, b.now().Add(-30*time.Second)))
	wrong := func() {
		t.Helper()
		b.later(time.Minute)
		b.put(t, proofOf(t, b.now(), shown{f[0].path, 99, b.now()}))
		b.provePass(t.Context())
	}
	wrong()
	b.wantAsked(t, "after one proof that stored nothing", f[0], f[1])
	wrong()
	b.wantAsked(t, "after two", f[2], f[3])
	if _, oldest := b.asked(t); !strings.HasPrefix(oldest, b.oldest(t, f[0]).UTC().Format("2006-01-02T15:04:05.000000000")) {
		t.Errorf("the oldest that waits has done so since %s, want since the first file came", oldest)
	}
	wrong()
	b.confirm(t, f[3])
	b.wantAsked(t, "after a proof that stored one of them", f[2], f[4])
	wrong()
	b.wantAsked(t, "after one more that stored nothing", f[2], f[4])
	wrong()
	b.wantAsked(t, "past the end", f[0], f[1])
	b.confirm(t, f[0], f[1], f[2], f[4])
	b.wantAsked(t, "once all are stored")
}

// unread is a keeper that cannot say what waits.
type unread struct{ *keeper }

func (unread) UnprovenUploadReceipts(context.Context, string, int64, string, int) ([]manifest.UploadReceipt, error) {
	return nil, errors.New("database is locked")
}

// TestAListThatWasNotWrittenMovesNothingOn: the storage's owner answers for the list
// they can read. So a pass that could not make a new one, or not write it, leaves the
// list's place as it is, and the count of the proofs that stored nothing of it.
func TestAListThatWasNotWrittenMovesNothingOn(t *testing.T) {
	for _, why := range []string{"the database did not answer", "the write failed"} {
		t.Run(why, func(t *testing.T) {
			b := newMountedBridge(t)
			b.proof.most = 2
			f := []upFile{{"1.flac", pattern(1, 100)}, {"2.flac", pattern(2, 100)}, {"3.flac", pattern(3, 100)}}
			b.land(t, f...)
			nothing := func() {
				t.Helper()
				b.later(time.Minute)
				b.put(t, proofOf(t, b.now()))
			}
			nothing()
			if why == "the write failed" {
				must(t, os.Rename(b.data, b.data+".away"))
				for range 3 {
					nothing()
				}
				must(t, os.Rename(b.data+".away", b.data))
				b.provePass(t.Context())
			} else {
				b.proof.waiting = unread{b.keeps}
				b.provePass(t.Context())
				b.proof.waiting = b.keeps
				nothing()
			}
			b.wantAsked(t, "after two proofs that stored nothing", f[2])
		})
	}
}

func (b *mountedBridge) oldest(t *testing.T, f upFile) time.Time {
	t.Helper()
	rec, _ := b.receiptOf(t, f.path)
	return time.Unix(0, rec.ReceivedAt)
}

// TestAReceiptWhoseFileIsGoneIsDroppedAfterADay: a day after a pass found the file
// gone, and not before. A library that is away, or a file that cannot be looked at,
// counts for nothing.
func TestAReceiptWhoseFileIsGoneIsDroppedAfterADay(t *testing.T) {
	b := newMountedBridge(t)
	f, g := upFile{"Gone/01.flac", pattern(1, 3000)}, upFile{"There/01.flac", pattern(2, 3000)}
	b.land(t, f, g)
	has := func(when string, want bool) {
		t.Helper()
		b.provePass(t.Context())
		if _, ok := b.receiptOf(t, f.path); ok != want {
			t.Errorf("%s the receipt is there: %v, want %v", when, ok, want)
		}
	}
	must(t, os.Rename(b.root, b.root+".away"))
	has("with the library away", true)
	b.later(48 * time.Hour)
	has("two days later", true)
	b.wantAsked(t, "with the library away", f, g)
	must(t, os.Rename(b.root+".away", b.root))
	must(t, os.RemoveAll(b.at("Gone")))
	has("as the file is found gone", true)
	b.wantAsked(t, "with the file gone", g)
	b.later(24*time.Hour - time.Second)
	has("almost a day later", true)
	b.later(time.Second)
	has("a day later", false)
	if _, ok := b.receiptOf(t, g.path); !ok {
		t.Error("the receipt of the file that is there is gone too")
	}
}

// TestAFileMissedOnceLeavesTheNextOneItsDay: one pass misses a file that is back, and
// stored, at the next. What comes to its path later waits a day of its own once its file
// is gone, also where no list has named it by then.
func TestAFileMissedOnceLeavesTheNextOneItsDay(t *testing.T) {
	b := newMountedBridge(t)
	b.proof.most = 1
	first, second := upFile{"Album/01.flac", pattern(1, 3000)}, upFile{"Album/01.flac", pattern(2, 3000)}
	b.land(t, first)
	must(t, os.Rename(b.at(first.path), b.at("away.flac")))
	b.provePass(t.Context())
	b.wantAsked(t, "with the first file away")
	must(t, os.Rename(b.at("away.flac"), b.at(first.path)))
	b.confirm(t, first)
	wantLines(t, "a check once it was back", b.check(t, first), []string{stored(first)})
	must(t, os.Remove(b.at(first.path)))

	b.later(48 * time.Hour)
	older := []upFile{{"Older/01.flac", pattern(3, 10)}, {"Older/02.flac", pattern(4, 10)}}
	b.land(t, older...)
	b.land(t, second)
	b.wantAsked(t, "with two that have waited longer", older[0])
	must(t, os.Remove(b.at(second.path)))
	b.confirm(t, older...)
	wantLines(t, "a check as the second file is found gone", b.check(t, second), []string{"conflict " + second.path + goneWaits})
	b.later(24 * time.Hour)
	b.provePass(t.Context())
	wantLines(t, "a check a day later", b.check(t, second), []string{"absent " + second.path})
}

// stopping has the bridge stop once its database has answered for the files of one kind.
type stopping struct {
	*keeper
	at   string
	stop func()
}

func (s stopping) answered(of string) {
	if of == s.at {
		s.stop()
	}
}

func (s stopping) UploadReceipts(ctx context.Context, root string, paths []string) (map[string]manifest.UploadReceipt, error) {
	defer s.answered("the document's files")
	return s.keeper.UploadReceipts(ctx, root, paths)
}

func (s stopping) UnprovenUploadReceipts(ctx context.Context, root string, receivedAt int64, path string, limit int) ([]manifest.UploadReceipt, error) {
	defer s.answered("the files that wait")
	return s.keeper.UnprovenUploadReceipts(ctx, root, receivedAt, path, limit)
}

func (s stopping) DropUploadReceipt(ctx context.Context, r manifest.UploadReceipt) (bool, error) {
	defer s.answered("the files that are gone")
	return s.keeper.DropUploadReceipt(ctx, r)
}

// TestAPassEndsAsTheBridgeStops: thousands of files can wait, and each look at one takes
// its time on a mount. So a pass that is under way as the bridge stops goes through no
// more of them: it asks the library nothing further, and leaves the list as it is.
func TestAPassEndsAsTheBridgeStops(t *testing.T) {
	for _, at := range []string{"the document's files", "the files that wait", "the files that are gone"} {
		t.Run(at, func(t *testing.T) {
			b := newMountedBridge(t)
			f, g := upFile{"Album/01.flac", pattern(1, 3000)}, upFile{"Album/02.flac", pattern(2, 3000)}
			b.land(t, f, g)
			must(t, os.Remove(b.at(f.path))) // which a whole pass would leave out of the list
			if at == "the files that are gone" {
				must(t, os.Remove(b.at(g.path)))
				b.provePass(t.Context())
				b.later(24 * time.Hour)
			}
			must(t, os.WriteFile(b.doc, proofOf(t, b.now(), shown{g.path, 3000, b.now()}), 0o600))
			listed, _ := b.asked(t)

			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			index := stopping{b.keeps, at, stop}
			b.receipts, b.proof.waiting = index, index
			guard, after := b.rootGuard, 0
			b.rootGuard = func(paths []string) error {
				if ctx.Err() != nil {
					after++
				}
				return guard(paths)
			}
			b.provePass(ctx)
			if ctx.Err() == nil {
				t.Fatal("the pass came to its end before the bridge stopped")
			}
			if after != 0 {
				t.Errorf("the library was asked for %d times after that, want none", after)
			}
			still, _ := b.asked(t)
			wantLines(t, "what is asked about once the bridge has stopped", still, listed)
		})
	}
}

// TestTheProofsStateIsSaidOnce: a document that is missing, damaged, old or of the
// future is one line in the log as that begins, and none a pass.
func TestTheProofsStateIsSaidOnce(t *testing.T) {
	b := newMountedBridge(t)
	log := loggingtest.Record(t)
	said := func(when string, want int) {
		t.Helper()
		b.provePass(t.Context())
		b.provePass(t.Context())
		if got := log.Lines("the proof document says nothing: what was received waits"); len(got) != want {
			t.Errorf("%s %d lines are in the log, want %d: %q", when, len(got), want, got)
		}
	}
	said("with nothing waiting", 0)
	b.land(t, upFile{"01.flac", pattern(1, 30)})
	said("without a document", 1)
	b.later(30 * time.Hour)
	b.put(t, []byte("{}"))
	said("with a damaged one", 2)
	b.put(t, proofOf(t, b.now().Add(-25*time.Hour)))
	said("with an old one", 3)
	b.put(t, proofOf(t, b.now().Add(time.Hour)))
	said("with one of the future", 4)
	b.put(t, proofOf(t, b.now()))
	said("with one that was listed before that", 5)
	b.later(time.Hour + 1)
	b.put(t, proofOf(t, b.now()))
	said("with one that counts", 5)
	if got := log.Lines("the proof document counts again"); len(got) != 1 {
		t.Errorf("%d lines say that it counts again, want 1: %q", len(got), got)
	}
	must(t, os.Remove(b.doc))
	said("with it gone again", 6)
}

// TestASessionBegunInTheLibraryIsNotThereForItsToken: a session from before the
// setting lies on the mount, where a sync proves nothing. To its token it is as one
// that never was, and the sweep removes it as any other. The console's stays.
func TestASessionBegunInTheLibraryIsNotThereForItsToken(t *testing.T) {
	before := newReceivingBridge(t, false)
	f := upFile{"Album/01.flac", pattern(1, 3000)}
	s := before.send(t, sender, f)
	console := mustCreate(t, before.Manager, []FileDecl{{Path: "c.flac", Size: 10}}, CreateOptions{})
	before.staging = filepath.Join(t.TempDir(), "staging")
	must(t, PrepareStaging(before.staging))
	log := loggingtest.Record(t)
	b := mounted(t, before)
	r := b.Receiver(sender)
	for what, ask := range map[string]func() error{
		"a read":     func() error { _, err := r.Get(s.ID); return err },
		"its commit": func() error { _, err := r.Commit(t.Context(), s.ID); return err },
		"its end":    func() error { return r.Abandon(s.ID) },
		"a chunk": func() error {
			_, err := r.WriteChunk(s.ID, s.Files[0].ID, 0, strings.NewReader("x"), nil, 1)
			return err
		},
	} {
		if err := ask(); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s answers %v, want %v", what, err, ErrNotFound)
		}
	}
	if all, err := r.List(); err != nil || len(all) != 0 {
		t.Errorf("the list has %d sessions (%v), want none", len(all), err)
	}
	b.provePass(t.Context())
	if got := log.Lines("sessions that other bridges began in the library itself are not there for them any more; the sweep removes them"); len(got) != 1 {
		t.Errorf("%d lines say so, want 1: %q", len(got), got)
	}
	if _, err := b.Get(console.ID); err != nil {
		t.Errorf("the console's session answers %v", err)
	}
	b.later(8 * 24 * time.Hour)
	if n, err := b.Sweep(); err != nil || n != 2 {
		t.Errorf("the sweep removed %d (%v), want both", n, err)
	}
	wantLines(t, "the commit begun again", b.commit(t, b.send(t, sender, f).ID), waitingLines(f))
}
