package upload

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// What a bridge does with the music another bridge sends it (backlog B2023):
// whose a session is, what a question about files is answered, and how much room
// there is said to be. The commits are receiver_commit_test.go's.

const (
	sender   = "up_0123" // an upload token's id
	stranger = "up_4567" // another one's
)

// receivingBridge is a Manager over one library with what serve gives it: the
// scanner's own guard, receipts in a real index, and a clock the test moves.
// Whatever it calls stored, in any test here, has to be on the disk.
type receivingBridge struct {
	*Manager
	root    string
	staging string // empty where uploads are staged in the library
	disk    *disk
	keeps   *keeper
	scanner *manifest.Scanner
	start   time.Time
	age     atomic.Int64 // how far the clock has moved since start
	free    atomic.Int64 // on every disk, where frees does not say it
	frees   func(dir string) (int64, error)
	opts    []Option // of every start
}

// keeper is the index with a test's hand on it.
type keeper struct {
	*manifest.Store
	refuse atomic.Pointer[error] // what a new receipt is answered with, nil where it is taken
}

func (k *keeper) PutUploadReceipt(ctx context.Context, r manifest.UploadReceipt) error {
	if why := k.refuse.Load(); why != nil {
		return *why
	}
	return k.Store.PutUploadReceipt(ctx, r)
}

// disk is what the syncs of a bridge have brought to the disk, across its
// starts.
type disk struct {
	mu      sync.Mutex
	files   []syncedFile
	entries map[string]os.FileInfo  // what lay in a folder when that was synced
	bad     func(name string) error // why the file or the folder at name cannot be synced, or nil
}

// syncedFile is a file as it was when it was synced, and where that was.
type syncedFile struct {
	at   string
	info os.FileInfo
}

func (d *disk) syncFile(f *os.File) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.bad(f.Name()); err != nil {
		return err
	}
	info, err := f.Stat()
	if err == nil {
		err = f.Sync()
	}
	if err == nil {
		d.files = append(d.files, syncedFile{f.Name(), info})
	}
	return err
}

func (d *disk) syncDir(name string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	dir := filepath.Dir(name)
	if err := d.bad(dir); err != nil {
		return err
	}
	if err := fsutil.SyncParentDir(name); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	for _, e := range entries {
		if info, err := e.Info(); err == nil {
			d.entries[filepath.Join(dir, e.Name())] = info
		}
	}
	return err
}

// breaks has the syncs of whatever bad has an error for fail with it. Nil mends
// the disk.
func (d *disk) breaks(bad func(name string) error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if bad == nil {
		bad = func(string) error { return nil }
	}
	d.bad = bad
}

// wantOnDisk ends in an error where a file that was called stored has not reached
// the disk, whole, in its place and with every folder up to the library's. A sync of
// the file before it was renamed there is not enough: some storage writes its size
// and where its bytes are anew for the new name.
func (d *disk) wantOnDisk(t *testing.T, root string, a FileAnswer) {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	name := filepath.Join(root, filepath.FromSlash(a.Path))
	body, err := os.ReadFile(name)
	info, serr := os.Lstat(name)
	if err != nil || serr != nil || sumOf(body) != a.SHA256 {
		t.Errorf("%s is called stored as %q, and holds other bytes (%v, %v)", a.Path, a.SHA256, err, serr)
		return
	}
	if !slices.ContainsFunc(d.files, func(was syncedFile) bool {
		return was.at == name && os.SameFile(was.info, info) && was.info.Size() == info.Size() && was.info.ModTime().Equal(info.ModTime())
	}) {
		t.Errorf("%s is called stored and was not synced since it came to its place", a.Path)
	}
	for at := name; at != root && fsutil.SyncsParentDir; at = filepath.Dir(at) {
		if now, err := os.Lstat(at); err != nil || d.entries[at] == nil || !os.SameFile(d.entries[at], now) {
			t.Errorf("%s is called stored, and the folder of %s was not synced since that came there", a.Path, filepath.Base(at))
		}
	}
}

// newReceivingBridge is one whose library holds the files of had, each scanned.
func newReceivingBridge(t *testing.T, elsewhere bool, had ...upFile) *receivingBridge {
	t.Helper()
	// The durable writer refuses a tmpfs, which a temporary folder often is.
	t.Cleanup(atomicwrite.SetMediumForTest(func(string) error { return nil }))
	b := &receivingBridge{root: t.TempDir(), start: time.Now(), disk: &disk{entries: map[string]os.FileInfo{}}}
	b.disk.breaks(nil)
	b.free.Store(roomyDisk)
	for _, f := range had {
		putFile(t, b.at(f.path), f.body)
	}
	if elsewhere {
		b.staging = filepath.Join(t.TempDir(), "staging")
		must(t, PrepareStaging(b.staging))
	}
	b.newIndex(t)
	b.begin()
	return b
}

// emptyIndex is a database no bridge has used yet, made once: making it takes a
// disk longer than all the rest of a case.
var emptyIndex = sync.OnceValues(func() ([]byte, error) {
	dir, err := os.MkdirTemp("", "index")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	name := filepath.Join(dir, "bridge.db")
	store, err := manifest.OpenStore(name)
	if err == nil {
		err = store.Close()
	}
	if err != nil {
		return nil, err
	}
	return os.ReadFile(name)
})

// newIndex gives the bridge a database that knows nothing but the library, as
// one that has lost its receipts.
func (b *receivingBridge) newIndex(t *testing.T) {
	t.Helper()
	empty, err := emptyIndex()
	must(t, err)
	name := filepath.Join(t.TempDir(), "bridge.db")
	must(t, os.WriteFile(name, empty, 0o600))
	store, err := manifest.OpenStore(name)
	must(t, err)
	t.Cleanup(func() { _ = store.Close() })
	b.keeps = &keeper{Store: store}
	b.scanner = manifest.NewScanner([]string{b.root}, store, t.TempDir())
	_, err = b.scanner.Scan(t.Context())
	must(t, err)
}

// begin puts a new Manager over the same folders and the same database, as a
// bridge started again does.
func (b *receivingBridge) begin() {
	b.Manager = NewManager(Config{}, func() []string { return []string{b.root} }, append([]Option{
		WithFreeBytes(func(dir string) (int64, error) {
			if b.frees != nil {
				return b.frees(dir)
			}
			return b.free.Load(), nil
		}),
		WithSameVolume(func(dir, _ string) (bool, error) { return dir != b.staging, nil }),
		WithStagingDir(b.staging),
		WithReceipts(b.keeps),
		WithRootGuard(b.scanner.WriteGuard(context.Background())),
		WithClock(func() time.Time { return b.start.Add(time.Duration(b.age.Load())) }),
	}, b.opts...)...)
	b.recv.syncFile, b.recv.syncDir = b.disk.syncFile, b.disk.syncDir
}

func (b *receivingBridge) later(by time.Duration) { b.age.Add(int64(by)) }

// at is where the library has rel.
func (b *receivingBridge) at(rel string) string {
	return filepath.Join(b.root, filepath.FromSlash(rel))
}

// eachStaging runs do for a bridge that stages in the library and for one that
// stages in a folder of its own.
func eachStaging(t *testing.T, do func(t *testing.T, b *receivingBridge)) {
	t.Helper()
	for _, elsewhere := range []bool{false, true} {
		name := "staged in the library"
		if elsewhere {
			name = "staged elsewhere"
		}
		t.Run(name, func(t *testing.T) { do(t, newReceivingBridge(t, elsewhere)) })
	}
}

// send begins a session of owner's and sends every file whole.
func (b *receivingBridge) send(t *testing.T, owner string, files ...upFile) *Session {
	t.Helper()
	s := b.declare(t, owner, files...)
	b.sendRest(t, owner, s.ID, files...)
	return s
}

// declare begins a session of owner's, which holds nothing of its files yet.
func (b *receivingBridge) declare(t *testing.T, owner string, files ...upFile) *Session {
	t.Helper()
	var decls []FileDecl
	for _, f := range files {
		decls = append(decls, FileDecl{Path: f.path, Size: int64(len(f.body)), Digest: sumOf(f.body)})
	}
	s, err := b.Receiver(owner).Create(decls)
	must(t, err)
	if len(s.Rejected) != 0 {
		t.Fatalf("rejected: %+v", s.Rejected)
	}
	return s
}

// sendRest sends what the bridge does not hold of these files.
func (b *receivingBridge) sendRest(t *testing.T, owner, sid string, files ...upFile) {
	t.Helper()
	s, err := b.Receiver(owner).Get(sid)
	must(t, err)
	for _, f := range files {
		for _, g := range s.Files {
			if g.Path != f.path || g.Complete || g.Size == 0 {
				continue
			}
			rest := f.body[g.Offset:]
			next, err := b.Receiver(owner).WriteChunk(sid, g.ID, g.Offset, bytes.NewReader(rest), nil, int64(len(rest)))
			if err != nil || next != g.Size {
				t.Fatalf("the rest of %s answers %d, %v", f.path, next, err)
			}
		}
	}
}

// commit is the commit of a session of sender's, one line a file.
func (b *receivingBridge) commit(t *testing.T, sid string) []string {
	t.Helper()
	res, err := b.Receiver(sender).Commit(t.Context(), sid)
	if err != nil {
		return []string{"error: " + err.Error()}
	}
	return b.said(t, res.Files)
}

// check asks about files as another token than the one that sent them would.
func (b *receivingBridge) check(t *testing.T, files ...upFile) []string {
	t.Helper()
	var ask []FileQuery
	for _, f := range files {
		ask = append(ask, FileQuery{Path: f.path, Size: int64(len(f.body))})
	}
	got, err := b.Receiver(stranger).Check(t.Context(), ask)
	if err != nil {
		return []string{"error: " + err.Error()}
	}
	return b.said(t, got)
}

// said is one line a file: its state, its path, the start of its digest, and why.
// One that is called stored has to be on the disk.
func (b *receivingBridge) said(t *testing.T, files []FileAnswer) (out []string) {
	t.Helper()
	for _, f := range files {
		if f.State == StateStored {
			b.disk.wantOnDisk(t, b.root, f)
		}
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

// stored is the line of a file that is stored.
func stored(f upFile) string { return "stored " + f.path + " " + sumOf(f.body)[:8] }

// received is the line of a file whose folders could not be synced for why.
func received(f upFile, why string) string {
	return "received " + f.path + " " + sumOf(f.body)[:8] + ": its folder could not be synced to the disk yet: " + why
}

func sumOf(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// receiptOf is the receipt the database has of rel, and whether it has one: what it
// has with no digest says that the file could not be synced.
func (b *receivingBridge) receiptOf(t *testing.T, rel string) (manifest.UploadReceipt, bool) {
	t.Helper()
	got, err := b.keeps.UploadReceipts(t.Context(), b.root, []string{rel})
	must(t, err)
	r := got[rel]
	return r, r.SHA256 != ""
}

// within ends the test where do has not come back after waitLimit.
func within(t *testing.T, what string, do func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); do() }()
	select {
	case <-done:
	case <-time.After(waitLimit):
		t.Fatalf("%s: no answer after %v", what, waitLimit)
	}
}

// view is a bridge as somebody asks it: the console, or an upload token.
type view struct {
	name    string
	get     func(sid string) (*Session, error)
	list    func() ([]*Session, error)
	chunk   func(sid, fid string, offset int64, digest []byte) error
	commit  func(sid string) error
	abandon func(sid string) error
}

func (b *receivingBridge) consoles() view {
	return view{"the console", b.Get, b.List, func(sid, fid string, offset int64, digest []byte) error {
		_, err := b.WriteChunk(sid, fid, offset, strings.NewReader("x"), digest, 1)
		return err
	}, func(sid string) error { _, err := b.Commit(sid); return err }, b.Abandon}
}

func (b *receivingBridge) tokens(owner string) view {
	r := b.Receiver(owner)
	return view{"the token " + owner, r.Get, r.List, func(sid, fid string, offset int64, digest []byte) error {
		_, err := r.WriteChunk(sid, fid, offset, strings.NewReader("x"), digest, 1)
		return err
	}, func(sid string) error { _, err := r.Commit(context.Background(), sid); return err }, r.Abandon}
}

// wantNotTheirs wants every question v can ask about s to be answered as one
// about a session that is not there: at once, and in the same words, whatever is
// going on with the session.
func wantNotTheirs(t *testing.T, when string, v view, s *Session) {
	t.Helper()
	wrong := make([]byte, sha256.Size)
	for what, ask := range map[string]func() error{
		"its status":                    func() error { _, err := v.get(s.ID); return err },
		"a chunk at its offset":         func() error { return v.chunk(s.ID, s.Files[0].ID, 0, nil) },
		"a chunk at a wrong offset":     func() error { return v.chunk(s.ID, s.Files[0].ID, 1<<40, nil) },
		"a chunk with a wrong digest":   func() error { return v.chunk(s.ID, s.Files[0].ID, 0, wrong) },
		"a chunk of no file":            func() error { return v.chunk(s.ID, "none", 0, nil) },
		"its commit":                    func() error { return v.commit(s.ID) },
		"its end":                       func() error { return v.abandon(s.ID) },
		"a commit of what is not there": func() error { return v.commit(strings.Repeat("0", idLen)) },
	} {
		var err error
		within(t, when+", "+what, func() { err = ask() })
		if !errors.Is(err, ErrNotFound) || err.Error() != ErrNotFound.Error() {
			t.Errorf("%s, %s asked by %s: %v, want %q and nothing else", when, what, v.name, err, ErrNotFound)
		}
	}
}

// TestASessionIsItsOwnersAlone: the console's sessions and those of two upload
// tokens. Each list shows its own, and whatever is asked about another's is
// answered as if there were none: with a wrong offset or a wrong digest, while it
// commits, and after it has ended. Its owner has it all along.
func TestASessionIsItsOwnersAlone(t *testing.T) {
	eachStaging(t, func(t *testing.T, b *receivingBridge) {
		held, free := b.holdAt(t, "folders made", 1)
		mine := b.send(t, sender, upFile{"Mine/01.flac", pattern(1, 4000)})
		theirs := b.send(t, stranger, upFile{"Theirs/01.flac", pattern(2, 4000)})
		console := mustCreate(t, b.Manager, []FileDecl{{Path: "Console/01.flac", Size: 1}}, CreateOptions{})
		all := []*Session{mine, theirs, console}
		views := []view{b.tokens(sender), b.tokens(stranger), b.consoles()}
		others := func(when string, sessions ...*Session) {
			for i, v := range views {
				for j, s := range sessions {
					if i != j && s != nil {
						wantNotTheirs(t, when, v, s)
					}
				}
			}
		}

		for i, v := range views {
			list, err := v.list()
			if err != nil || len(list) != 1 || list[0].ID != all[i].ID {
				t.Errorf("the list of %s: %+v, %v; want its own session alone", v.name, list, err)
			}
			if s, err := v.get(all[i].ID); err != nil || s.ID != all[i].ID {
				t.Errorf("%s has its own session as %+v, %v", v.name, s, err)
			}
		}
		others("before", all...)

		commit := b.commitBeside(t, mine.ID, free)
		comesFirst(t, "coming to its rename", held, commit.ended)
		others("while it commits", mine)
		if err := views[0].abandon(mine.ID); !errors.Is(err, ErrCommitRunning) {
			t.Errorf("its owner ends it while it commits: %v, want ErrCommitRunning", err)
		}
		within(t, "while it commits, a second commit of its owner's", func() {
			if err := views[0].commit(mine.ID); !errors.Is(err, ErrCommitRunning) {
				t.Errorf("its owner commits it a second time meanwhile: %v, want ErrCommitRunning", err)
			}
		})
		free()
		waitFor(t, "the commit's end", commit.ended)
		must(t, commit.err)
		wantLines(t, "the commit", b.said(t, commit.res.Files), []string{stored(upFile{"Mine/01.flac", pattern(1, 4000)})})

		others("after it ended", mine)
		if _, err := views[0].get(mine.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("its owner asks for the ended session: %v, want ErrNotFound", err)
		}
		if err := views[0].commit(mine.ID); err != nil {
			t.Errorf("its owner commits the ended session again: %v", err)
		}
	})
}

// TestASessionFromBeforeTheOwnerIsTheConsoles: a session file with no owner, as
// every one on a disk today, is the console's and no token's; and the console's
// new ones are still written without one.
func TestASessionFromBeforeTheOwnerIsTheConsoles(t *testing.T) {
	b := newReceivingBridge(t, false)
	const sid = "0123456789abcdef0123456789abcdef"
	putFile(t, filepath.Join(b.root, StagingDirName, sid, "manifest.json"), []byte(`{"id":"`+sid+`","root":"/music","createdAt":"`+
		b.now().UTC().Format(time.RFC3339Nano)+`","overwrite":false,"files":[{"id":"f1","relPath":"Old/01.flac","size":1}]}`))
	wantNotTheirs(t, "from before", b.tokens(sender), &Session{ID: sid, Files: []FileStatus{{ID: "f1"}}})
	if s, err := b.Get(sid); err != nil || s.Files[0].Path != "Old/01.flac" {
		t.Fatalf("the console has the old session as %+v, %v", s, err)
	}
	if _, err := b.WriteChunk(sid, "f1", 0, strings.NewReader("x"), nil, 1); err != nil {
		t.Fatal(err)
	}
	if res, err := b.Commit(sid); err != nil || res.Committed != 1 {
		t.Fatalf("the console's commit of it: %+v, %v", res, err)
	}
	s := mustCreate(t, b.Manager, []FileDecl{{Path: "New/01.flac", Size: 1}}, CreateOptions{})
	if doc, err := os.ReadFile(b.manifestPath(b.root, s.ID)); err != nil || bytes.Contains(doc, []byte("owner")) {
		t.Errorf("the console's session file: %s, %v; want no owner in it", doc, err)
	}
}

// TestCheckSaysWhatIsThere: one question about every state a path can be in,
// answered in the order asked, one bad name failing no other.
func TestCheckSaysWhatIsThere(t *testing.T) {
	b := newReceivingBridge(t, false, upFile{"Had/01.flac", pattern(1, 300)}, upFile{"Had/02.flac", pattern(2, 300)})
	putFile(t, b.at("Folder.flac/x.txt"), nil)
	links := os.Symlink(b.at("Had/01.flac"), b.at("Had/link.flac")) == nil && os.Symlink(b.at("Had"), b.at("Linked")) == nil
	got := b.send(t, sender, upFile{"New/01.flac", pattern(3, 300)})
	wantLines(t, "the commit", b.commit(t, got.ID), []string{stored(upFile{"New/01.flac", pattern(3, 300)})})

	big := FileQuery{Path: "New/09.flac", Size: DefaultMaxFileBytes + 1}
	ask := []FileQuery{
		{"New/01.flac", 300}, {"New/01.flac", 301}, {"Had/01.flac", 300}, {"Had/01.flac", 7}, {"Nowhere/01.flac", 1}, {"Had/03.flac", 0},
		{"Folder.flac", 300}, {"Had/01.flac/02.flac", 300},
		{"Am\xc3\xa9lie/01.flac", 1}, {"Ame\xcc\x81lie/01.flac", 1},
		{"New/01.exe", 1}, {"../01.flac", 1}, {"/etc/01.flac", 1}, {".hidden/01.flac", 1}, {"New/09.flac", -1}, big, {"", 1},
	}
	want := []string{
		stored(upFile{"New/01.flac", pattern(3, 300)}),
		"conflict New/01.flac: a file of 300 bytes is there",
		"present Had/01.flac",
		"conflict Had/01.flac: a file of 300 bytes is there",
		"absent Nowhere/01.flac",
		"absent Had/03.flac",
		"conflict Folder.flac: a folder or a link is there",
		"conflict Had/01.flac/02.flac: a file or a link is where one of its folders would be",
		"absent Am\xc3\xa9lie/01.flac",
		"refused Ame\xcc\x81lie/01.flac: the name is not in Unicode's composed form (NFC)",
		`refused New/01.exe: ".exe" is not an accepted file type`,
		`refused ../01.flac: ".." segment`,
		"refused /etc/01.flac: absolute",
		"refused .hidden/01.flac: segment starts with a dot",
		"refused New/09.flac: negative size",
		fmt.Sprintf("refused New/09.flac: %d bytes, over the %d-byte per-file limit", big.Size, big.Size-1),
		"refused : empty",
	}
	if links {
		ask = append(ask, FileQuery{"Had/link.flac", 300}, FileQuery{"Linked/01.flac", 300}, FileQuery{"Linked/none.flac", 300})
		want = append(want, "conflict Had/link.flac: a folder or a link is there",
			"conflict Linked/01.flac: a file or a link is where one of its folders would be",
			"conflict Linked/none.flac: a file or a link is where one of its folders would be")
	}
	answers, err := b.Receiver(stranger).Check(t.Context(), ask)
	if err != nil {
		t.Fatal(err)
	}
	wantLines(t, "the answers", b.said(t, answers), want)
}

// TestAReceiptIsOfTheFileItWasWrittenFor: a file that was stored and then changed,
// replaced by another of its size, renamed or removed is stored no more, and one
// that was only looked at still is.
func TestAReceiptIsOfTheFileItWasWrittenFor(t *testing.T) {
	was, now := upFile{"A/01.flac", pattern(1, 5000)}, pattern(9, 5000)
	for _, c := range []struct {
		name   string
		change func(t *testing.T, at string)
		want   string
	}{
		{"left alone", func(t *testing.T, at string) { wantFile(t, at, was.body) }, stored(was)},
		{"written over with as many bytes", func(t *testing.T, at string) { putFile(t, at, now); chtimes(t, at, time.Now().Add(time.Second)) }, "present A/01.flac"},
		{"replaced by another of its size", func(t *testing.T, at string) {
			putFile(t, at+".new", now)
			chtimes(t, at+".new", time.Now().Add(-time.Hour))
			must(t, os.Rename(at+".new", at))
		}, "present A/01.flac"},
		{"touched", func(t *testing.T, at string) { chtimes(t, at, time.Now().Add(time.Second)) }, "present A/01.flac"},
		{"grown by a byte", func(t *testing.T, at string) { putFile(t, at, append(was.body[:5000:5000], 0)) }, "conflict A/01.flac: a file of 5001 bytes is there"},
		{"renamed", func(t *testing.T, at string) { must(t, os.Rename(at, at+".old")) }, "absent A/01.flac"},
		{"removed with its folder", func(t *testing.T, at string) { must(t, os.RemoveAll(filepath.Dir(at))) }, "absent A/01.flac"},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newReceivingBridge(t, false)
			s := b.send(t, sender, was)
			wantLines(t, "the commit", b.commit(t, s.ID), []string{stored(was)})
			c.change(t, b.at(was.path))
			wantLines(t, "the answer", b.check(t, was), []string{c.want})
			b.begin()
			wantLines(t, "the answer after a restart", b.check(t, was), []string{c.want})
		})
	}
}

// TestALibraryThatIsNotThereAnswersNothing: with the volume away, the library's
// folder missing, or a folder in it that cannot be read, every question about
// files is an error, and none is told that its file is absent.
func TestALibraryThatIsNotThereAnswersNothing(t *testing.T) {
	had, gone := upFile{"Had/01.flac", pattern(1, 300)}, upFile{"Gone/01.flac", pattern(2, 300)}
	for _, c := range []struct {
		name string
		lose func(t *testing.T, b *receivingBridge)
		had  []upFile
		want error
	}{
		{"its volume is away", func(t *testing.T, b *receivingBridge) {
			must(t, volume{b.root, filepath.Join(t.TempDir(), "volume")}.away())
		}, []upFile{had}, manifest.ErrRootNotMounted},
		{"its folder is missing", func(t *testing.T, b *receivingBridge) {
			must(t, os.Rename(b.root, filepath.Join(t.TempDir(), "volume")))
		}, []upFile{had}, manifest.ErrRootNotMounted},
		{"its folder is missing and nothing is indexed", func(t *testing.T, b *receivingBridge) {
			must(t, os.Rename(b.root, filepath.Join(t.TempDir(), "volume")))
		}, nil, manifest.ErrRootNotMounted},
		{"a folder cannot be read", func(t *testing.T, b *receivingBridge) { chmodOrSkip(t, b.at("Had"), 0) }, []upFile{had}, ErrLibraryUnreadable},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newReceivingBridge(t, false, c.had...)
			c.lose(t, b)
			answers, err := b.Receiver(sender).Check(t.Context(), []FileQuery{{gone.path, 300}, {had.path, 300}})
			if !errors.Is(err, c.want) || answers != nil {
				t.Errorf("a question about files: %+v, %v; want none and %v", answers, err, c.want)
			}
			// The guard's own error names the folder, for the log. What is said to
			// a sender is its Message.
			if away := (*manifest.RootAwayError)(nil); err != nil && !errors.As(err, &away) && strings.Contains(err.Error(), b.root) {
				t.Errorf("the error names the library's folder: %v", err)
			}
			if c.want != manifest.ErrRootNotMounted {
				return
			}
			if got, err := b.Receiver(sender).Capacity(); !errors.Is(err, c.want) {
				t.Errorf("how much room there is: %+v, %v; want %v", got, err, c.want)
			}
			if got, err := b.Receiver(sender).List(); !errors.Is(err, c.want) && c.had != nil {
				t.Errorf("the sessions: %+v, %v; want %v", got, err, c.want)
			}
			if s, err := b.Receiver(sender).Create([]FileDecl{{Path: gone.path, Size: 300}}); !errors.Is(err, c.want) {
				t.Errorf("a new session: %+v, %v; want %v", s, err, c.want)
			}
			if tree, err := os.ReadDir(b.root); err == nil && len(tree) != 0 || err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the library's folder holds %v (%v), want what it held", tree, err)
			}
		})
	}
}

// TestAFolderThatCannotBeReadHoldsUpItsOwnFiles: with a folder the bridge may not
// look into, a question about a file in it, or further down, has no answer, and a
// session with such a file, or with one behind a link to there, is not begun and
// leaves nothing. In a session whose files were sent before that, the commit fails
// those files alone, and one whose folder has become a link into the bridge's own. The
// next commit, with all of that mended, brings them in.
func TestAFolderThatCannotBeReadHoldsUpItsOwnFiles(t *testing.T) {
	eachStaging(t, func(t *testing.T, b *receivingBridge) {
		must(t, os.MkdirAll(b.at("Had/CD 1"), 0o755))
		must(t, os.Mkdir(b.at("state"), 0o755))
		dataDir, err := fsutil.IdentifyDataDir(b.at("state"))
		must(t, err)
		b.opts = []Option{WithDataDir(dataDir)}
		b.begin()
		in, below := upFile{"Had/01.flac", pattern(1, 300)}, upFile{"Had/CD 1/01.flac", pattern(2, 300)}
		other, led := upFile{"New/01.flac", pattern(3, 300)}, upFile{"Led/01.flac", pattern(4, 300)}
		s := b.send(t, sender, in, other, below, led)

		linkOrSkip(t, b.at("state"), b.at("Led"))
		linkOrSkip(t, b.at("Had/CD 1"), b.at("Behind"))
		chmodOrSkip(t, b.at("Had"), 0)
		prepared := func() []string { return append(b.staged(t), treeOf(t, b.at(StagingDirName))...) }
		was := prepared()
		for _, f := range []upFile{in, below} {
			if answers, err := b.Receiver(sender).Check(t.Context(), []FileQuery{{other.path, 300}, {f.path, 300}}); !errors.Is(err, ErrLibraryUnreadable) || answers != nil {
				t.Errorf("a question about %s: %+v, %v; want none and %v", f.path, answers, err, ErrLibraryUnreadable)
			}
		}
		for _, rel := range []string{in.path, below.path, "Behind/01.flac"} {
			if s, err := b.Receiver(sender).Create([]FileDecl{{Path: other.path, Size: 300}, {Path: rel, Size: 300}}); !errors.Is(err, ErrLibraryUnreadable) {
				t.Errorf("a session with %s: %+v, %v; want none and %v", rel, s, err, ErrLibraryUnreadable)
			}
		}
		wantLines(t, "what lies prepared after the sessions that were not begun", prepared(), was)
		wantLines(t, "the commit", b.commit(t, s.ID), []string{
			"failed " + in.path + ": statat: permission denied", stored(other),
			"failed " + below.path + ": lstat: permission denied", "failed " + led.path + ": " + fsutil.ErrInDataDir.Error()})
		wantLines(t, "the bridge's own folder", treeOf(t, b.at("state")), nil)

		must(t, os.Chmod(b.at("Had"), 0o755))
		must(t, os.Remove(b.at("Led")))
		wantLines(t, "the next commit", b.commit(t, s.ID), []string{stored(in), stored(other), stored(below), stored(led)})
	})
}

// TestALibraryGoneBetweenTwoLooksIsNoAbsentFile: the volume goes away while a
// question is answered, after the library was asked for the first time. The files
// that read as absent then are no answer.
func TestALibraryGoneBetweenTwoLooksIsNoAbsentFile(t *testing.T) {
	had := upFile{"Had/01.flac", pattern(1, 300)}
	b := newReceivingBridge(t, false, had)
	v := volume{b.root, filepath.Join(t.TempDir(), "volume")}
	guard, asked := b.rootGuard, 0
	b.rootGuard = func(paths []string) error {
		err := guard(paths)
		if asked++; asked == 1 {
			must(t, v.away())
		}
		return err
	}
	answers, err := b.Receiver(sender).Check(t.Context(), []FileQuery{{had.path, 300}})
	if !errors.Is(err, manifest.ErrRootNotMounted) || answers != nil {
		t.Errorf("the answer: %+v, %v; want none and that the library is not mounted", answers, err)
	}
}

// TestALibraryThatIsBackAtTheFirstLookAnswers: the volume is mounted again as a
// question comes in. The files are looked at once the library was asked for, and
// not before that, so none of them reads as absent.
func TestALibraryThatIsBackAtTheFirstLookAnswers(t *testing.T) {
	had := upFile{"Had/01.flac", pattern(1, 300)}
	b := newReceivingBridge(t, false, had)
	v := volume{b.root, filepath.Join(t.TempDir(), "volume")}
	must(t, v.away())
	guard, back := b.rootGuard, sync.OnceFunc(func() { must(t, v.back()) })
	b.rootGuard = func(paths []string) error {
		back()
		return guard(paths)
	}
	wantLines(t, "the answer", b.check(t, had), []string{"present Had/01.flac"})
}

// TestALibraryOfOneCoverAnswers: a library that holds nothing but a cover that was
// received, of which the index has no track, is a library all the same, and so it
// is once somebody has removed the cover.
func TestALibraryOfOneCoverAnswers(t *testing.T) {
	b := newReceivingBridge(t, false)
	cover := upFile{"cover.jpg", pattern(4, 900)}
	s := b.send(t, sender, cover)
	wantLines(t, "the commit", b.commit(t, s.ID), []string{stored(cover)})
	_, err := b.scanner.Scan(t.Context())
	must(t, err)
	wantLines(t, "with the cover", b.check(t, cover), []string{stored(cover)})
	must(t, os.Remove(b.at(cover.path)))
	_, err = b.scanner.Scan(t.Context())
	must(t, err)
	b.begin()
	wantLines(t, "without it", b.check(t, cover), []string{"absent cover.jpg"})
}

// TestAReceiverTakesNoSecondSpelling: a name that is not composed is left out of a
// session and told why, and the console takes it as it always has.
func TestAReceiverTakesNoSecondSpelling(t *testing.T) {
	b := newReceivingBridge(t, false)
	decls := []FileDecl{{Path: "Am\xc3\xa9lie/01.flac", Size: 1}, {Path: "Ame\xcc\x81lie/01.flac", Size: 1}}
	s, err := b.Receiver(sender).Create(decls)
	must(t, err)
	if len(s.Files) != 1 || s.Files[0].Path != decls[0].Path || len(s.Rejected) != 1 || s.Rejected[0] != (RejectedFile{decls[1].Path, reasonNotNFC}) {
		t.Errorf("the receiver's session: %+v, rejected %+v", s.Files, s.Rejected)
	}
	if s := mustCreate(t, b.Manager, decls, CreateOptions{}); len(s.Rejected) != 0 {
		t.Errorf("the console's session rejects %+v", s.Rejected)
	}
}

// TestAFileTheLibraryCouldNeverTakeIsLeftOut: a name longer than the storage takes, in
// a folder that is there, in a new one and as a folder's; a folder that is another
// disk's; and a path into the bridge's own folder, by its name and through a link.
// Each is left out of a session by itself and told why before anything is sent, and a
// question about it is answered so. The rest goes on, with a file that lies on the
// other disk already. The console's session is what it was.
func TestAFileTheLibraryCouldNeverTakeIsLeftOut(t *testing.T) {
	long, there, f := strings.Repeat("n", 160), upFile{"Mount/01.flac", pattern(2, 300)}, upFile{"New/01.flac", pattern(3, 300)}
	b := newReceivingBridge(t, false, upFile{"Had/01.flac", pattern(1, 300)}, there)
	must(t, os.Mkdir(b.at("state"), 0o755))
	dataDir, err := fsutil.IdentifyDataDir(b.at("state"))
	must(t, err)
	b.opts = []Option{WithDataDir(dataDir), WithSameVolume(func(dir, _ string) (bool, error) {
		return !strings.HasPrefix(dir, b.at("Mount")), nil
	})}
	b.begin()
	// Names of up to 143 bytes, as a folder that encrypts them takes, which says so
	// only of a folder that is there.
	b.recv.lstat = func(name string) (fs.FileInfo, error) {
		if _, err := os.Lstat(filepath.Dir(name)); err == nil && len(filepath.Base(name)) > 143 {
			return nil, &fs.PathError{Op: "lstat", Path: name, Err: syscall.ENAMETOOLONG}
		}
		return os.Lstat(name)
	}

	left := []RejectedFile{
		{"Had/" + long + ".flac", reasonTooLong}, {"New/" + long + ".flac", reasonTooLong}, {long + "/01.flac", reasonTooLong},
		{"Mount/02.flac", reasonOtherDisk}, {"Mount/New/02.flac", reasonOtherDisk},
		{"state/01.flac", reasonInDataDir},
	}
	var asked []FileQuery
	var want []string
	for _, r := range left {
		asked, want = append(asked, FileQuery{r.Path, 300}), append(want, "refused "+r.Path+": "+r.Reason)
	}
	answers, err := b.Receiver(stranger).Check(t.Context(), append(asked, FileQuery{there.path, 300}, FileQuery{f.path, 300}))
	must(t, err)
	wantLines(t, "a question about them", b.said(t, answers), append(want, "present "+there.path, "absent "+f.path))

	if os.Symlink(b.at("state"), b.at("alias")) == nil {
		left = append(left, RejectedFile{"alias/01.flac", reasonInDataDir})
	}
	var decls []FileDecl
	for _, r := range left {
		decls = append(decls, FileDecl{Path: r.Path, Size: 300})
	}
	if s, err := b.Receiver(sender).Create(decls); !errors.Is(err, ErrInvalidPath) || !strings.Contains(err.Error(), reasonTooLong) {
		t.Errorf("a session of nothing else: %+v, %v; want none, and why of its first file", s, err)
	}
	s, err := b.Receiver(sender).Create(append(slices.Clone(decls), FileDecl{Path: there.path, Size: 300}, FileDecl{Path: f.path, Size: 300}))
	must(t, err)
	if !slices.Equal(s.Rejected, left) {
		t.Errorf("left out of the session:\n got %q\nwant %q", s.Rejected, left)
	}
	wantLines(t, "the session", sentOf(s), []string{there.path + " 0/300", f.path + " 0/300"})
	b.sendRest(t, sender, s.ID, there, f)
	wantLines(t, "the commit", b.commit(t, s.ID), []string{stored(there), stored(f)})

	if s := mustCreate(t, b.Manager, decls[:5], CreateOptions{}); len(s.Rejected) != 0 {
		t.Errorf("the console's session leaves out %q", s.Rejected)
	}
	if s, err := b.Create(decls[4:6], CreateOptions{}); !errors.Is(err, fsutil.ErrInDataDir) {
		t.Errorf("the console's session into the bridge's own folder: %+v, %v", s, err)
	}
}

// TestAnIDThisBridgeNeverMadeIsNoSession: whatever a sender asks about one is not
// found, however long it is, where a disk that has sessions says something else of a
// name it cannot hold.
func TestAnIDThisBridgeNeverMadeIsNoSession(t *testing.T) {
	b := newReceivingBridge(t, false)
	b.declare(t, sender, upFile{"01.flac", pattern(1, 300)})
	for _, sid := range []string{strings.Repeat("a", 300), strings.Repeat("a", idLen+1), strings.Repeat("A", idLen), "a"} {
		wantNotTheirs(t, fmt.Sprintf("an id of %d", len(sid)), b.tokens(sender), &Session{ID: sid, Files: []FileStatus{{ID: "f1"}}})
	}
}

// TestCapacityIsWhatASessionCouldDeclare: the bytes said to be free are the most a
// session is taken with, one more is refused, and the reserve, a disk that holds
// every file twice and a limit on the library are taken off. Never below none.
func TestCapacityIsWhatASessionCouldDeclare(t *testing.T) {
	const reserve, free = int64(1000), int64(9000)
	limit := filepath.Join(t.TempDir(), "limit")
	putFile(t, limit, []byte("2000"))
	for _, c := range []struct {
		name      string
		elsewhere bool
		opts      []Option
		free      int64
		want      int64
	}{
		{name: "staged in the library", free: free, want: 8000},
		{name: "staged on the same disk", elsewhere: true, free: free, want: 4000,
			opts: []Option{WithSameVolume(func(string, string) (bool, error) { return true, nil })}},
		{name: "staged on another disk with less room", elsewhere: true, free: free, want: 3000,
			opts: []Option{WithFreeBytes(func(dir string) (int64, error) {
				if strings.HasSuffix(dir, "staging") {
					return 4000, nil
				}
				return free, nil
			})}},
		{name: "a library with a limit", free: free, want: 1500, opts: []Option{WithLibraryLimitFile(limit)}},
		{name: "a full disk", free: 10, want: 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newReceivingBridge(t, c.elsewhere, upFile{"Had/01.flac", pattern(1, 500)})
			b.free.Store(c.free)
			b.opts = append(c.opts, func(m *Manager) { m.cfg.MinFreeBytes = reserve })
			b.begin()
			got, err := b.Receiver(sender).Capacity()
			must(t, err)
			if got.Available == nil || *got.Available != c.want {
				t.Fatalf("free for a session: %v, want %d", got.Available, c.want)
			}
			if got.MaxFileBytes != DefaultMaxFileBytes || got.MaxSessionFiles != DefaultMaxSessionFiles || got.ChunkBytes != DefaultChunkBytes {
				t.Errorf("the limits: %+v", got)
			}
			var full *NoSpace
			if _, err := b.Receiver(sender).Create([]FileDecl{{Path: "New/01.flac", Size: c.want + 1}}); !errors.As(err, &full) {
				t.Errorf("a session of one byte more: %v, want it refused for its room", err)
			}
			if c.want == 0 {
				return
			}
			if _, err := b.Receiver(sender).Create([]FileDecl{{Path: "New/01.flac", Size: c.want}}); err != nil {
				t.Errorf("a session of all of them: %v", err)
			}
		})
	}
}

// TestWhoAsksForTheRoomMeanwhileSharesTheCount: a library with a limit is walked for
// whoever asks how much room there is, which can take minutes. Who asks before that has
// ended has its answer too, and who asks after it has the library walked again.
func TestWhoAsksForTheRoomMeanwhileSharesTheCount(t *testing.T) {
	r := newLimitedRig(t, 1, 10_000)
	putFile(t, filepath.Join(r.roots[0], "Had", "01.flac"), pattern(1, 4000))
	synctest.Test(t, func(t *testing.T) {
		walk, began, let := r.limit.walk, atomic.Int32{}, make(chan struct{})
		r.limit.walk = func(at string, fn fs.WalkDirFunc) error {
			began.Add(1)
			<-let
			return walk(at, fn)
		}
		answers := make(chan string, 3)
		ask := func(who string) {
			room, err := r.Receiver(who).Capacity()
			if err != nil || room.Available == nil {
				answers <- fmt.Sprintf("%+v, %v", room, err)
				return
			}
			answers <- fmt.Sprint(*room.Available)
		}
		go ask(sender)
		go ask(stranger)
		synctest.Wait() // one walks, and the other has nothing left to do but wait
		if n := began.Load(); n != 1 {
			t.Errorf("two who ask at once have the library walked %d times, want once", n)
		}
		close(let)
		wantLines(t, "the room", []string{<-answers, <-answers}, []string{"6000", "6000"})
		ask(sender)
		if n := began.Load(); n != 2 {
			t.Errorf("one who asks after them has it walked %d times in all, want twice", n)
		}
	})
}

// TestRoomThatCannotBeToldIsLeftOut: where a probe fails the number is left out,
// which is neither none nor enough, the rest is said, and a session is refused.
func TestRoomThatCannotBeToldIsLeftOut(t *testing.T) {
	broken := errors.New("the probe is broken")
	for name, opt := range map[string]Option{
		"the library's disk": WithFreeBytes(func(dir string) (int64, error) {
			if strings.HasSuffix(dir, "staging") {
				return roomyDisk, nil
			}
			return 0, broken
		}),
		"the staging's disk": WithFreeBytes(func(dir string) (int64, error) {
			if strings.HasSuffix(dir, "staging") {
				return 0, broken
			}
			return roomyDisk, nil
		}),
		"which disk is which": WithSameVolume(func(string, string) (bool, error) { return false, broken }),
		"the library's limit": WithLibraryLimitFile(filepath.Join(t.TempDir(), "none")),
	} {
		t.Run(name, func(t *testing.T) {
			b := newReceivingBridge(t, true)
			b.opts = []Option{opt}
			b.begin()
			got, err := b.Receiver(sender).Capacity()
			must(t, err)
			if got.Available != nil || got.ChunkBytes != DefaultChunkBytes {
				t.Errorf("the room: %+v (%v), want everything but how much", got, got.Available)
			}
			if _, err := b.Receiver(sender).Create([]FileDecl{{Path: "New/01.flac", Size: 1}}); !errors.Is(err, ErrNoSpace) && !errors.Is(err, ErrStorageUnavailable) {
				t.Errorf("a session: %v, want it refused", err)
			}
		})
	}
}

// TestStorageThatCannotReceiveIsRefusedAtOnce: storage with no rename that
// replaces nothing, storage whose rename replaces all the same, and storage that
// does not keep what is written to it, the library's own or the one a finished list
// goes to, are told as the session is made, before anything is sent, and leave
// nothing behind. The console's uploads need none of it.
func TestStorageThatCannotReceiveIsRefusedAtOnce(t *testing.T) {
	eachStaging(t, func(t *testing.T, b *receivingBridge) {
		if b.staging != "" { // the first upload made both folders, which stay
			s := b.send(t, sender, upFile{"A/01.flac", pattern(1, 10)})
			must(t, b.Receiver(sender).Abandon(s.ID))
		}
		must(t, os.MkdirAll(b.at(StagingDirName), 0o700))
		before := append(treeOf(t, b.root), stagingTree(t, b)...)
		forgets := func(top string) func(r *receiving) {
			return func(r *receiving) {
				r.probe = func(at, _ string) error {
					if at == top {
						return atomicwrite.ErrVolatile
					}
					return nil
				}
			}
		}
		for _, c := range []struct {
			name  string
			spoil func(r *receiving)
			want  error
		}{
			{"no such rename", func(r *receiving) {
				r.rename = func(from, to string) error {
					return &os.LinkError{Op: "rename", Old: from, New: to, Err: fsutil.ErrNoReplaceUnsupported}
				}
			}, ErrNoReplace},
			{"a rename that replaces", func(r *receiving) { r.rename = os.Rename }, ErrNoReplace},
			{"a library that does not last", forgets(b.root), ErrNotDurable},
			{"no lasting list", forgets(cmp.Or(b.staging, b.root)), ErrNotDurable},
		} {
			healthy := b.recv
			c.spoil(&b.recv)
			if s, err := b.Receiver(sender).Create([]FileDecl{{Path: "New/01.flac", Size: 1}}); !errors.Is(err, c.want) {
				t.Errorf("%s: %+v, %v; want %v", c.name, s, err, c.want)
			} else if strings.Contains(err.Error(), b.root) {
				t.Errorf("%s: the error names the library's folder: %v", c.name, err)
			}
			wantLines(t, c.name+": what is left", append(treeOf(t, b.root), stagingTree(t, b)...), before)
			s := mustCreate(t, b.Manager, []FileDecl{{Path: "New/01.flac", Size: 1}}, CreateOptions{})
			must(t, b.Abandon(s.ID))
			b.recv = healthy
		}
		b.send(t, sender, upFile{"New/01.flac", pattern(1, 10)})
	})
}

// stagingTree is what lies in the bridge's staging folder, where it has one.
func stagingTree(t *testing.T, b *receivingBridge) []string {
	t.Helper()
	if b.staging == "" {
		return nil
	}
	return treeOf(t, b.staging)
}

// TestAChunkTheDiskDoesNotTakeIsNoFaultOfItsSender: the storage ends a chunk part way.
// A full disk is told as it is where a session is begun, anything else by its own
// error, and neither as other bytes than the sender meant. The file stays where it
// was before the chunk, on the disk too, and goes on from there.
func TestAChunkTheDiskDoesNotTakeIsNoFaultOfItsSender(t *testing.T) {
	eachStaging(t, func(t *testing.T, b *receivingBridge) {
		f := upFile{"Album/01.flac", pattern(1, 3000)}
		s := b.declare(t, sender, f)
		fid := fileID(t, s, f.path)
		chunk := func(from, to int) (int64, error) {
			sum, body := sha256.Sum256(f.body[from:to]), iotest.HalfReader(bytes.NewReader(f.body[from:to]))
			return b.Receiver(sender).WriteChunk(s.ID, fid, int64(from), body, sum[:], int64(to-from))
		}
		if next, err := chunk(0, 1000); next != 1000 || err != nil {
			t.Fatalf("the first chunk answers %d, %v", next, err)
		}
		b.free.Store(10)
		var begun *NoSpace
		if _, err := b.Receiver(sender).Create([]FileDecl{{Path: "Album/02.flac", Size: 2000}}); !errors.As(err, &begun) {
			t.Fatalf("a session begun on that disk: %v, want it refused for its room", err)
		}
		b.free.Store(roomyDisk) // the chunks get as far as the write
		for _, c := range []struct {
			name string
			why  error
			told func(err error) bool
		}{
			{"a full disk", fullErrnos[0], func(err error) bool {
				var full *NoSpace
				return errors.As(err, &full) && full.NeedBytes == begun.NeedBytes && full.Staging == begun.Staging
			}},
			{"a broken one", syscall.EIO, func(err error) bool { return errors.Is(err, syscall.EIO) && !errors.Is(err, ErrNoSpace) }},
		} {
			writes := 0
			b.recv.write = func(to *os.File, p []byte) (int, error) {
				if writes++; writes == 1 {
					return to.Write(p)
				}
				n, _ := to.Write(p[:len(p)/2])
				return n, &fs.PathError{Op: "write", Path: to.Name(), Err: c.why}
			}
			if next, err := chunk(1000, 3000); next != 1000 || !c.told(err) {
				t.Errorf("%s: the chunk answers %d, %v", c.name, next, err)
			}
			wantLines(t, c.name+": the session", b.held(t, s.ID), []string{"Album/01.flac 1000/3000"})
			wantFile(t, b.partPath(b.root, s.ID, fid), f.body[:1000])
		}
		b.recv.write = (*os.File).Write
		if next, err := chunk(1000, 3000); next != 3000 || err != nil {
			t.Errorf("the chunk once the disk takes it answers %d, %v", next, err)
		}
		wantLines(t, "the commit", b.commit(t, s.ID), []string{stored(f)})
	})
}

// TestAPlatformThatSyncsNoFolderReceives: where no folder can be synced at all, as
// on Windows, the durable writer says so of every storage. That refuses nothing.
func TestAPlatformThatSyncsNoFolderReceives(t *testing.T) {
	eachStaging(t, func(t *testing.T, b *receivingBridge) {
		b.recv.probe = func(string, string) error { return atomicwrite.ErrNoDirectoryBarrier }
		b.recv.durable = func(string, string, []byte, string) error { return atomicwrite.ErrNoDirectoryBarrier }
		f := upFile{"A/01.flac", pattern(1, 3000)}
		s := b.send(t, sender, f)
		wantLines(t, "the commit", b.commit(t, s.ID), []string{stored(f)})
		wantLines(t, "asked again", b.commit(t, s.ID), []string{stored(f)})
	})
}

// TestSessionsBegunTogetherLeaveTheReserve: each was begun while there was room for it,
// and there is none for all of them. The chunk that would go into the reserve is refused,
// and so is a commit's copy to the library's disk, each by the disk it is written to. Both
// go on once there is room again.
func TestSessionsBegunTogetherLeaveTheReserve(t *testing.T) {
	eachStaging(t, func(t *testing.T, b *receivingBridge) {
		f := upFile{"Album/01.flac", pattern(1, 3000)}
		s := b.declare(t, sender, f)
		doc, err := b.findOwned(s.ID, sender)
		must(t, err)
		first := b.top(doc) // the disk the chunks go to
		room := map[bool]int64{true: 2999, false: 1 << 40}
		b.frees = func(dir string) (int64, error) { return DefaultMinFreeBytes + room[dir == first], nil }
		var full *NoSpace
		if _, err := b.Receiver(sender).WriteChunk(s.ID, fileID(t, s, f.path), 0, bytes.NewReader(f.body), nil, 3000); !errors.As(err, &full) {
			t.Errorf("a chunk that goes into the reserve: %v, want it refused for its room", err)
		}
		wantLines(t, "the session", b.held(t, s.ID), []string{"Album/01.flac 0/3000"})
		room[true] = 3000
		b.sendRest(t, sender, s.ID, f)
		if b.staging != "" {
			room = map[bool]int64{true: 0, false: 2999}
			if got := b.commit(t, s.ID); len(got) != 1 || !strings.Contains(got[0], "insufficient free space") {
				t.Errorf("a copy that goes into the reserve: %q, want it refused for its room", got)
			}
			room[false] = 3000
		}
		wantLines(t, "the commit", b.commit(t, s.ID), []string{stored(f)})
	})
}

// TestAFullDiskHidesNothingElse: a chunk is asked for its room last. One the bridge has
// already is told where it goes on, one that says it is too long is told that, and one that
// came as other bytes gives its room back to the next try. A disk that cannot be asked
// takes none, as at the start of a session.
func TestAFullDiskHidesNothingElse(t *testing.T) {
	eachStaging(t, func(t *testing.T, b *receivingBridge) {
		f := upFile{"Album/01.flac", pattern(1, 3000)}
		s := b.declare(t, sender, f)
		doc, err := b.findOwned(s.ID, sender)
		must(t, err)
		// The disk has room for this one file and the reserve.
		b.frees = func(string) (int64, error) {
			parts, _ := filepath.Glob(filepath.Join(doc.dir, "*"+PartSuffix))
			free := int64(DefaultMinFreeBytes + 3000)
			for _, part := range parts {
				info, err := os.Stat(part)
				must(t, err)
				free -= info.Size()
			}
			return free, nil
		}
		chunk := func(from, to int, digest [32]byte) error {
			_, err := b.Receiver(sender).WriteChunk(s.ID, fileID(t, s, f.path), int64(from), bytes.NewReader(f.body[from:to]), digest[:], int64(to-from))
			return err
		}
		if err := chunk(0, 3000, [32]byte{}); !errors.Is(err, ErrDigestMismatch) {
			t.Fatalf("other bytes than the digest's: %v", err)
		}
		must(t, chunk(0, 1000, sha256.Sum256(f.body[:1000])))

		b.free.Store(0)
		hasRoom := b.frees
		b.frees = nil
		var at *OffsetMismatch
		if err := chunk(0, 1000, sha256.Sum256(f.body[:1000])); !errors.As(err, &at) || at.Actual != 1000 {
			t.Errorf("a chunk the bridge has already, on a full disk: %v, want offset 1000", err)
		}
		if _, err := b.Receiver(sender).WriteChunk(s.ID, fileID(t, s, f.path), 1000, bytes.NewReader(nil), nil, 2001); !errors.Is(err, ErrTooLarge) {
			t.Errorf("a chunk longer than what is left, on a full disk: %v, want ErrTooLarge", err)
		}
		b.frees = func(string) (int64, error) { return 0, errors.New("the disk does not say") }
		var full *NoSpace
		if err := chunk(1000, 3000, sha256.Sum256(f.body[1000:])); !errors.Is(err, ErrNoSpace) || errors.As(err, &full) {
			t.Errorf("a chunk for a disk that cannot be asked: %v, want ErrNoSpace without a figure", err)
		}
		b.frees = hasRoom
		must(t, chunk(1000, 3000, sha256.Sum256(f.body[1000:])))
	})
}

// TestAnEndedSessionWaitsForNoChunk: a chunk of a file that the library has already is
// still coming as its session ends, and takes as long as its sender likes. The commit
// answers, and what the chunk leaves goes with a pass after it.
func TestAnEndedSessionWaitsForNoChunk(t *testing.T) {
	eachStaging(t, func(t *testing.T, b *receivingBridge) {
		had, f := upFile{"Album/01.flac", pattern(1, 3000)}, upFile{"Album/02.flac", pattern(2, 3000)}
		s := b.declare(t, sender, had, f)
		b.sendRest(t, sender, s.ID, f)
		putFile(t, b.at(had.path), pattern(3, 3000))

		body, rest := io.Pipe()
		wrote := make(chan struct{})
		durable := b.recv.durable
		b.recv.durable = func(top, name string, list []byte, prefix string) error {
			go func() {
				defer close(wrote)
				_, _ = b.Receiver(sender).WriteChunk(s.ID, fileID(t, s, had.path), 0, body, nil, 3000)
			}()
			_, err := rest.Write(had.body[:1000]) // returns once the chunk reads: it has the lock
			return errors.Join(err, durable(top, name, list, prefix))
		}
		within(t, "the commit", func() {
			wantLines(t, "the commit", b.commit(t, s.ID), []string{"exists " + had.path + ": " + regular.String(), stored(f)})
		})
		checked := map[string]bool{}
		within(t, "a pass", func() { b.regainReceipts(t.Context(), checked) })
		must(t, rest.Close())
		<-wrote
		b.regainReceipts(t.Context(), checked)
		doc, err := b.findOwned(s.ID, sender)
		must(t, err)
		if left, _ := filepath.Glob(filepath.Join(doc.dir, "*"+PartSuffix)); len(left) != 0 {
			t.Errorf("the chunk's bytes stay: %q", left)
		}
	})
}
