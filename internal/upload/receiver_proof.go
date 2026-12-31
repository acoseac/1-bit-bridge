package upload

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// This file is how a bridge says that a file is stored where its library lies on a
// mount of remote storage (WithReceiverProof, backlog B2023). A sync proves nothing
// there: the mount answers it with success, and brings the file to the storage later.
// So a program beside the bridge lists what the storage itself shows, in the proof
// document, and that alone makes a received file a stored one. For that program the
// bridge writes down what still waits (unprovenName). How a receipt is proved is the
// receipt's own (manifest.UploadReceipt.Proof): a start without the setting makes
// nothing stored that was received with it.

const (
	// unprovenName is the list of what waits, in the bridge's data directory.
	unprovenName = "unproven.json"

	mostProofFiles = 5000    // that either document names
	mostProofBytes = 4 << 20 // of the proof document
	mostListBytes  = 3 << 20 // of the list, whose entries are shorter than the proof's

	// mostKeyBytes is how long a path can be that a key of the storage has room for: a
	// key has 1,024 bytes, and 128 of them are kept for what stands before the path.
	mostKeyBytes = 1024 - 128

	proveEvery = time.Minute
	proofAhead = 2 * time.Minute // of this clock, at most, for a proof that counts
	proofAge   = 24 * time.Hour  // at most
	goneFor    = 24 * time.Hour  // how long a receipt waits on without its file

	defaultMaxBacklog int64 = 20 << 30
)

var (
	// ErrBacklogFull refuses a session or a commit while too much of what came before
	// waits for the storage's word. Nothing has failed, and it lifts by itself.
	ErrBacklogFull = errors.New("upload: too much of what was received waits for the storage to confirm it")

	// errNotProved is why a file that waits for the storage's word is not stored.
	errNotProved = errors.New("the storage has not confirmed it yet")
	// errTooMuch is ErrBacklogFull for one file of a commit that has begun.
	errTooMuch = errors.New("too much of what came before still waits for the storage to confirm it; commit again later")
	// errAfterThat stops a commit behind a file that landed and has no receipt.
	errAfterThat = errors.New("a file before it came into the library, and the bridge's own database took no receipt of it; commit again")
)

// WaitingReceipts is what the library index knows of the receipts that wait for the
// proof document, beside Receipts: manifest.Store.
type WaitingReceipts interface {
	ProveUploadsByDocument(ctx context.Context, root string) (int64, error)
	UnprovenUploads(ctx context.Context, root string) (bytes, oldest int64, err error)
	UnprovenUploadReceipts(ctx context.Context, root string, receivedAt int64, path string, limit int) ([]manifest.UploadReceipt, error)
	DropUploadReceipt(ctx context.Context, r manifest.UploadReceipt) (bool, error)
}

// proving is what a Manager keeps for the proof document.
type proving struct {
	file    string // the document, empty without the setting
	limit   int64  // how many bytes may wait before no more is taken
	waiting WaitingReceipts
	most    int // how many files the list of what waits names

	starting *keyedLocks // held while ready brings back what the last start left in a library folder

	waits   sync.Mutex         // held over a question about the backlog and what follows from it, and over the rest here
	root    string             // the library folder ready has had wait for the document
	whole   map[string]bool    // the folders it has gone through, and whether all that lay there could be read
	placing map[string]entered // each file on its way to its place, or there without its receipt, by its session's and its own id
	claims  map[string]string  // who has claimed a place in the library, by those ids, and by its path

	unasked atomic.Bool // it was said that receipts wait here for a document nobody reads

	pass   sync.Mutex              // held while the document is read and the list written, over all that follows
	of     string                  // the library folder the rest is about
	since  time.Time               // a document that was not listed later can speak of another library
	ahead  time.Time               // the latest time a document had that lay in the future as it was read
	said   string                  // why the document does not count, as it was logged last
	failed string                  // why the list could not be written, likewise
	wrote  []byte                  // the list as it was written last
	part   listPart                // what that list names of all that waits
	begun  time.Time               // when it was first written from there
	last   time.Time               // when the last document was listed that counted
	idle   int                     // how many of them in a row, since begun, stored no file of the list
	gone   map[listPlace]time.Time // since when a receipt that waits has no file, by its place
}

// entered is a file's place in the backlog of its library folder.
type entered struct {
	root  string
	bytes int64
}

// listPart is what a list names of the row of what waits: what comes after from, up to to.
type listPart struct {
	from, to listPlace
	more     bool // and more waits after that
}

// listPlace is a place in the row of what waits, the longest first. The zero one is
// before all of it.
type listPlace struct {
	receivedAt int64
	path       string
}

func placeOf(rec manifest.UploadReceipt) listPlace { return listPlace{rec.ReceivedAt, rec.Path} }

func (a listPlace) before(b listPlace) bool {
	return cmp.Or(cmp.Compare(a.receivedAt, b.receivedAt), strings.Compare(a.path, b.path)) < 0
}

// WithReceiverProof has what other bridges send to the first library folder called
// stored on the word of the document at file alone (upload.receiverProofFile), and has
// it placed by a claim and a plain rename. Once maxBacklog bytes wait for that word no
// more is taken; 0 or less is 20 GiB. An empty file changes nothing. WithStagingDir
// belongs to it: a claim has to lie on a disk whose sync is one.
func WithReceiverProof(file string, maxBacklog int64, waiting WaitingReceipts) Option {
	return func(m *Manager) {
		if maxBacklog <= 0 {
			maxBacklog = defaultMaxBacklog
		}
		m.proof.file, m.proof.limit, m.proof.waiting = file, maxBacklog, waiting
	}
}

// proves is whether the proof document speaks for the library folder root. It speaks
// for one, the first.
func (m *Manager) proves(root string) bool {
	if m.proof.file == "" {
		return false
	}
	first, err := m.resolveRoot("")
	return err == nil && first == root
}

// proofKind is how a receipt of root is proved that was written as had says. It is
// the one place that decides, and every caller asks it: one that waits for the
// document does so under any settings, and one of the library the document speaks for
// does so from now on.
func (m *Manager) proofKind(root string, had int) int {
	if had == manifest.ProofDocument || m.proves(root) {
		return manifest.ProofDocument
	}
	return manifest.ProofSync
}

// byProof is whether the proof document alone can have rec called stored.
func (m *Manager) byProof(rec manifest.UploadReceipt) bool {
	return m.proofKind(rec.Root, rec.Proof) == manifest.ProofDocument
}

// unprovable is why the storage behind the library folder root could never confirm a file
// of the path rel, and empty where it could. The signs are those a mount writes in place
// of what a key of the storage may not hold, so that a name which has one itself stands
// there as another; and a longer path has no room in a key. No proof would name such a
// file: it would wait for ever, and fill the backlog.
func (m *Manager) unprovable(root, rel string) string {
	if !m.proves(root) {
		return ""
	}
	for _, r := range rel {
		if 0x2400 <= r && r <= 0x2421 && r != 0x2420 || r == 0x201B || r == unicode.ReplacementChar {
			return fmt.Sprintf("the library's storage can never confirm a name with the sign %U", r)
		}
	}
	for part := range strings.SplitSeq(rel, "/") {
		if part == "\uFF0E" || part == "\uFF0E\uFF0E" {
			return "the library's storage can never confirm a folder named with one or two full-width dots alone"
		}
	}
	if len(rel) > mostKeyBytes {
		return fmt.Sprintf("the library's storage can never confirm a path of more than %d bytes", mostKeyBytes)
	}
	return ""
}

// waits is whether rec still waits for that.
func (m *Manager) waits(rec manifest.UploadReceipt) bool {
	return rec.SHA256 != "" && rec.StoredAt == 0 && m.byProof(rec)
}

// ready brings back what the last start left of the library folder root, once, before
// anything is answered that rests on it: what claims and finished lists say has its
// receipts again. How a file is proved is a claim's own, as a receipt's, so that is done
// under any settings, for each folder a session can still commit to. Where the document
// speaks for the folder, receipts from before the setting wait for it from now on, and a
// folder that comes first again begins anew. It is asked by everything that reads the
// backlog, places a file or meets one.
func (m *Manager) ready(ctx context.Context, root string) error {
	if m.receipts == nil {
		return nil // no other bridge sends anything here
	}
	p := &m.proof
	defer p.starting.lock(root)()
	by := m.proves(root)
	p.waits.Lock()
	_, done := p.whole[root]
	done = done && (!by || p.root == root)
	p.waits.Unlock()
	if done {
		return nil
	}
	if by {
		if err := m.stands(root); err != nil {
			return err
		}
		if _, err := p.waiting.ProveUploadsByDocument(ctx, root); err != nil {
			return fmt.Errorf("%w: %w", errIndex, err)
		}
	}
	whole, err := m.bringBack(ctx, root, by)
	if err := cmp.Or(ctx.Err(), err); err != nil {
		return err
	}
	if by {
		m.sayInside(root)
	}
	p.waits.Lock()
	defer p.waits.Unlock()
	if p.whole[root] = whole; by {
		p.root = root
	}
	return nil
}

// bringBack goes through the sessions of root (leftBy), and tells whether all they have
// left could be read. What keeps one of them from it is no fault of the others, but for a
// library that is away and a database that does not answer. In the library itself lies
// nothing that was received for the document, and only with all set is it gone through:
// then a staging folder that cannot be listed is an error too.
func (m *Manager) bringBack(ctx context.Context, root string, all bool) (whole bool, err error) {
	whole = true
	for _, at := range m.places(root) {
		if at.inside && !all {
			continue
		}
		entries, err := os.ReadDir(at.dir)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			if all && !at.inside {
				return false, classifyStagingError("", err)
			}
			whole = false
			logger.Warn("what received sessions have left could not be listed", "dir", at.dir, "err", fsutil.ErrorWithoutPath(err))
		}
		for _, e := range entries {
			if !e.IsDir() || !isID(e.Name()) {
				continue
			}
			err := m.leftBy(ctx, sessionDoc{Root: root, dir: filepath.Join(at.dir, e.Name())}, e.Name(), all)
			if ctx.Err() != nil || errors.Is(err, errIndex) || errors.Is(err, manifest.ErrRootNotMounted) {
				return false, cmp.Or(ctx.Err(), err)
			} else if err != nil {
				whole = false
				logger.Warn("what a received session has left could not all be read", "session", e.Name(), "err", pathless(err))
			}
		}
	}
	return whole, nil
}

// leftBy looks after every claim of a session (lookAfter), and has their paths known as
// claimed. Of one that has ended it brings back what its finished list names (regain),
// where the document has to prove any of it, and with all set in any case.
func (m *Manager) leftBy(ctx context.Context, doc sessionDoc, sid string, all bool) error {
	claims, err := claimsOf(doc)
	for _, c := range claims {
		m.proof.claimed(filepath.Join(doc.Root, filepath.FromSlash(c.Path)), sid+"/"+c.FileID)
		why := m.lookAfter(ctx, doc, sid, c, false)
		if ctx.Err() != nil || errors.Is(why, errIndex) || errors.Is(why, manifest.ErrRootNotMounted) {
			return why
		}
		err = cmp.Or(err, why)
	}
	var list endedList
	if why := readJSONFile(doc.path(endedName), &list); errors.Is(why, fs.ErrNotExist) {
		return err
	} else if why != nil {
		return why
	}
	if !all && !slices.ContainsFunc(list.Files, func(f endedFile) bool { return f.Proof == manifest.ProofDocument }) {
		return nil
	}
	var is sessionDoc
	if err := readJSONFile(doc.path("manifest.json"), &is); err != nil {
		return err
	}
	is.Root, is.dir = doc.Root, doc.dir
	_, _, err = m.regain(ctx, is, sid, list)
	return cmp.Or(err, m.stands(doc.Root)) // so that its looks were at the library
}

// sayInside logs how many sessions of other bridges lie in the library itself, begun
// before the setting. A claim there would be on the mount, whose sync says nothing, so
// they are not there for their senders (findOwned), who begin again.
func (m *Manager) sayInside(root string) {
	n := 0
	for _, p := range m.places(root) {
		names, _ := fs.Glob(os.DirFS(p.dir), "*/manifest.json")
		for _, name := range names {
			doc := sessionDoc{}
			if p.inside && readJSONFile(filepath.Join(p.dir, filepath.FromSlash(name)), &doc) == nil && doc.Owner != "" {
				n++
			}
		}
	}
	if n > 0 {
		logger.Info("sessions that other bridges began in the library itself are not there for them any more; the sweep removes them", "sessions", n)
	}
}

// claimed has a path known as claimed by who, a session's and a file's id. It goes by
// the path as it is written: two names that differ by case alone are two files where
// the storage tells them apart, and where it does not, the second finds the first there.
func (p *proving) claimed(dest, who string) {
	p.waits.Lock()
	defer p.waits.Unlock()
	p.claims[dest] = who
}

// unclaimed forgets the claim of who, or those of a whole session where who is its id
// and a slash, and their places in the backlog with them.
func (p *proving) unclaimed(who string) {
	p.waits.Lock()
	defer p.waits.Unlock()
	maps.DeleteFunc(p.claims, func(_, by string) bool { return isOne(by, who) })
	maps.DeleteFunc(p.placing, func(by string, _ entered) bool { return isOne(by, who) })
}

func isOne(by, who string) bool {
	return by == who || strings.HasSuffix(who, "/") && strings.HasPrefix(by, who)
}

// claimant is who has claimed a path, empty where nobody has.
func (p *proving) claimant(dest string) string {
	p.waits.Lock()
	defer p.waits.Unlock()
	return p.claims[dest]
}

// doubts is whether a file at dest that the database does not know can be one that the
// document has to prove, whatever the settings are now: something waits for that in its
// library folder, root, where it can be the same file under its name in other letters, or
// its path is claimed, or not all that the last start left there could be read.
func (m *Manager) doubts(ctx context.Context, root, dest string) bool {
	p := &m.proof
	p.waits.Lock()
	doubt := p.claims[dest] != "" || !p.whole[root]
	p.waits.Unlock()
	for after := ""; !doubt; {
		page, err := m.receipts.UnstoredUploadReceipts(ctx, root, after, receiptsPage)
		doubt = err != nil || slices.ContainsFunc(page, m.byProof)
		if len(page) < receiptsPage {
			break
		}
		after = page[len(page)-1].Path
	}
	return doubt
}

// backlog is how many bytes wait for the storage's word: those of the receipts that do,
// of the files on their way there, and of those that landed without a receipt. No total
// is kept, so nothing that writes a receipt has to count, and nothing is counted twice
// for good. The caller holds waits.
func (m *Manager) backlog(ctx context.Context, root string) (int64, error) {
	sum, _, err := m.proof.waiting.UnprovenUploads(ctx, root)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", errIndex, err)
	}
	for _, f := range m.proof.placing {
		if f.root == root {
			sum = addCapped(sum, f.bytes)
		}
	}
	return sum, nil
}

// roomInBacklog is ErrBacklogFull at the limit, for a session or a commit that would
// begin.
func (m *Manager) roomInBacklog(ctx context.Context, root string) error {
	if !m.proves(root) {
		return nil
	}
	m.proof.waits.Lock()
	defer m.proof.waits.Unlock()
	sum, err := m.backlog(ctx, root)
	if err == nil && sum >= m.proof.limit {
		err = ErrBacklogFull
	}
	return err
}

// enter counts a file of n bytes that is about to be placed, by who, its session's and
// its own id, until it leaves, or answers errTooMuch at the limit, and with last set
// errAfterThat before it. The question and the entry are one step, so that commits beside
// each other pass the limit by one file between them.
func (m *Manager) enter(ctx context.Context, root, who string, n int64, last bool) error {
	if !m.proves(root) {
		return nil
	}
	p := &m.proof
	p.waits.Lock()
	defer p.waits.Unlock()
	delete(p.placing, who) // which is not there, or it would not be placed
	sum, err := m.backlog(ctx, root)
	if err == nil && sum >= p.limit {
		err = errTooMuch
	} else if err == nil && last {
		err = errAfterThat
	}
	if err == nil {
		p.placing[who] = entered{root, n}
	}
	return err
}

// entered is whether a file of who's, as in unclaimed, has a place in the backlog.
func (p *proving) entered(who string) bool {
	p.waits.Lock()
	defer p.waits.Unlock()
	for by := range p.placing {
		if isOne(by, who) {
			return true
		}
	}
	return false
}

// leaves gives up a file's place in the backlog.
func (p *proving) leaves(who string) {
	p.waits.Lock()
	defer p.waits.Unlock()
	delete(p.placing, who)
}

// Backlog is how many bytes of what was received wait for the storage's word, and nil
// where no proof document is asked for one.
func (r *Receiver) Backlog(ctx context.Context) (*int64, error) {
	m := r.m
	if m.proof.file == "" {
		return nil, nil
	}
	root, err := m.resolveRoot("")
	if err == nil {
		err = m.ready(ctx, root)
	}
	if err != nil {
		return nil, err
	}
	m.proof.waits.Lock()
	defer m.proof.waits.Unlock()
	sum, err := m.backlog(ctx, root)
	if err != nil {
		return nil, err
	}
	return &sum, nil
}

// proofDocument is what the storage was seen to hold, as another program wrote it down.
type proofDocument struct {
	listed time.Time
	files  []provedFile
}

type provedFile struct {
	path   string
	size   int64
	stored time.Time // when it came there
}

// Why a proof document does not count, in words that stay the same while it does so.
var (
	errProofLarge  = errors.New("it is larger than 4 MiB")
	errProofForm   = errors.New("it is not a document of the form this bridge reads")
	errProofFile   = errors.New("it names a file without a path, a size and a time that this bridge takes, or one twice")
	errProofAhead  = errors.New("its listedAt lies in the future")
	errProofOld    = errors.New("its listedAt is more than a day ago")
	errProofCaught = errors.New("it was listed no later than one that had a listedAt in the future as it was read")
	errProofBefore = errors.New("it was not listed more than two minutes after this bridge started, or after another library folder came first")
)

// readProof reads the proof document, whole or not at all. It is somebody else's file,
// replaced as they like: no link is followed at its name, nothing but a regular file is
// read, and never more than a document can hold. It has one reading or none: a member that
// stands twice or in other letters is refused, both of which encoding/json takes, and so is
// a name that is no text. One of the future does not count once this clock has come to its
// time either, nor does any that is not later than it. The caller holds pass.
func (m *Manager) readProof() (proofDocument, error) {
	var out proofDocument
	f, err := fsutil.OpenLockFileNoFollow(filepath.Dir(m.proof.file), filepath.Base(m.proof.file), "", 0, false)
	if err != nil {
		return out, errors.New(fsutil.ErrorWithoutPath(err))
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, mostProofBytes+1))
	if err != nil {
		return out, errors.New(fsutil.ErrorWithoutPath(err))
	} else if len(b) > mostProofBytes {
		return out, errProofLarge
	}
	var doc struct {
		SchemaVersion int        `json:"schemaVersion"`
		ListedAt      *time.Time `json:"listedAt"`
		Files         *[]struct {
			Path     string     `json:"path"`
			Size     *int64     `json:"size"`
			StoredAt *time.Time `json:"storedAt"`
		} `json:"files"`
	}
	if jsonv2.Unmarshal(b, &doc, jsonv2.RejectUnknownMembers(true)) != nil ||
		doc.SchemaVersion != 1 || doc.ListedAt == nil || doc.Files == nil || len(*doc.Files) > mostProofFiles {
		return out, errProofForm
	}
	named := make(map[string]bool, len(*doc.Files))
	for _, f := range *doc.Files {
		clean, err := ValidateRelPath(f.Path)
		if err != nil || clean != f.Path || !norm.NFC.IsNormalString(clean) || named[clean] || f.Size == nil || *f.Size < 0 || f.StoredAt == nil {
			return out, errProofFile
		}
		named[clean] = true
		out.files = append(out.files, provedFile{clean, *f.Size, *f.StoredAt})
	}
	out.listed = *doc.ListedAt
	switch now, p := m.now(), &m.proof; {
	case out.listed.After(now.Add(proofAhead)):
		if out.listed.After(p.ahead) {
			p.ahead = out.listed
		}
		return out, errProofAhead
	case out.listed.Before(now.Add(-proofAge)):
		return out, errProofOld
	case !out.listed.After(p.ahead):
		return out, errProofCaught
	case !out.listed.After(p.since):
		return out, errProofBefore
	}
	return out, nil
}

// sayProof logs why the document does not count, or that it does again, once for each
// change.
func (m *Manager) sayProof(why error) {
	said := ""
	if why != nil {
		said = why.Error()
	}
	switch {
	case said == m.proof.said:
	case said == "":
		logger.Info("the proof document counts again")
	default:
		logger.Warn("the proof document says nothing: what was received waits", "why", said)
	}
	m.proof.said = said
}

// provePass is the look of every minute: it has what the proof document shows called
// stored, and writes down what still waits. The document is asked, and spoken of, only
// while something does. But it is read first and at every look, so that one of the future
// is known for that before this clock has come to its time.
func (m *Manager) provePass(ctx context.Context) {
	if m.proof.file == "" {
		return
	}
	root, err := m.resolveRoot("")
	if err != nil {
		return
	}
	m.proof.pass.Lock()
	defer m.proof.pass.Unlock()
	m.turnTo(root)
	proof, why := m.readProof()
	ready := m.ready(ctx, root)
	if _, oldest, err := m.proof.waiting.UnprovenUploads(ctx, root); ready == nil && err == nil && oldest != 0 && m.stands(root) == nil {
		m.sayProof(why)
		if why == nil {
			err = m.settleProved(ctx, root, proof)
		}
		if err != nil && ctx.Err() == nil {
			logger.Warn("what the proof document shows could not all be written down", "err", pathless(err))
		}
	}
	m.sayList(ctx, m.writeWaiting(ctx, root))
}

// listWaiting writes down what waits, after a commit that may have left something.
func (m *Manager) listWaiting(ctx context.Context, root string) {
	if !m.proves(root) {
		return
	}
	m.proof.pass.Lock()
	defer m.proof.pass.Unlock()
	m.turnTo(root)
	m.sayList(ctx, m.writeWaiting(ctx, root))
}

// turnTo has the pass be about root. A document listed while another library folder was
// the first one can be about that, whenever it comes, and by a clock that is ahead by
// what is let pass (proofAhead) it can seem to be from after the turn. So one counts only
// from that much later on, as after a start (NewManager). The caller holds pass, as for
// all below.
func (m *Manager) turnTo(root string) {
	p := &m.proof
	if p.of == root {
		return
	}
	if p.of != "" {
		p.since = m.now().Add(proofAhead)
	}
	p.of, p.wrote, p.gone = root, nil, map[listPlace]time.Time{}
	p.part, p.idle = listPart{}, 0
}

// shows is whether a file the document names is the one of a receipt: as large, and come
// to the storage since the receipt was made, by a document that was listed after both.
// There is no tolerance between the clocks: one that is behind leaves a file received.
func (f provedFile) shows(rec manifest.UploadReceipt, listed time.Time) bool {
	received := time.Unix(0, rec.ReceivedAt)
	return f.size == rec.Size && !f.stored.Before(received) && !f.stored.After(listed) && !listed.Before(received)
}

// settleProved has every receipt called stored whose file the document shows, and which
// is still the one that is here. And it notes whether the document stored any file of
// the list, by which that moves on (writeWaiting).
func (m *Manager) settleProved(ctx context.Context, root string, proof proofDocument) error {
	p := &m.proof
	paths := make([]string, len(proof.files))
	for i, f := range proof.files {
		paths[i] = f.path
	}
	receipts, err := m.receipts.UploadReceipts(ctx, root, paths)
	if err != nil {
		return fmt.Errorf("%w: %w", errIndex, err)
	}
	var shown []manifest.UploadReceipt
	for _, f := range proof.files {
		if err := ctx.Err(); err != nil {
			return err // the bridge stops, and on a mount each look takes its time
		}
		if rec, ok := receipts[f.path]; ok && m.waits(rec) && f.shows(rec, proof.listed) && stillFits(rec) {
			shown = append(shown, rec)
		}
	}
	if err := m.stands(root); err != nil { // so that those looks were at the library
		return err
	}
	stored, listed := 0, false
	for _, rec := range shown {
		done, err := m.receipts.MarkUploadStored(ctx, rec, m.now())
		if err != nil {
			return fmt.Errorf("%w: %w", errIndex, err)
		} else if done {
			stored++
			listed = listed || p.part.from.before(placeOf(rec)) && !p.part.to.before(placeOf(rec))
		}
	}
	if stored > 0 {
		logger.Info("the storage has confirmed received files", "files", stored)
	}
	if listed {
		p.idle = 0
	} else if proof.listed.After(p.begun) && !proof.listed.Equal(p.last) {
		p.idle++
	}
	p.last = proof.listed
	return nil
}

// sayList logs that the list of what waits could not be written, once for each reason.
func (m *Manager) sayList(ctx context.Context, err error) {
	if ctx.Err() != nil {
		return
	}
	failed := ""
	if err != nil {
		failed = pathless(err)
	}
	if failed != "" && failed != m.proof.failed {
		logger.Warn("the list of what waits for the storage could not be written; it is tried again", "err", failed)
	}
	m.proof.failed = failed
}

// writeWaiting writes the list of what waits for the storage's word, the longest first,
// where it is another than the last one written, or that one is gone.
//
// No file may keep others from being asked about. So where more waits than the list
// names, and two documents in a row that were listed since it was first written stored
// none of its files, the next list begins after it, and after the last of them all at
// the front again. A list that was not written, since the database did not answer or
// the write failed, moves nothing on.
func (m *Manager) writeWaiting(ctx context.Context, root string) error {
	p := &m.proof
	if m.dataDir.Dir == "" {
		return nil
	}
	_, oldest, err := m.proof.waiting.UnprovenUploads(ctx, root)
	if err != nil {
		return fmt.Errorf("%w: %w", errIndex, err)
	}
	from, anew := p.part.from, !p.part.more && p.part.from == listPlace{} // the last list named all there was
	if !anew && p.idle >= 2 {
		from, anew = p.part.to, true
	}
	files, part, err := m.waitingFrom(ctx, root, from)
	if err == nil && len(files) == 0 && from != (listPlace{}) {
		anew = true
		files, part, err = m.waitingFrom(ctx, root, listPlace{})
	}
	if err != nil {
		return err
	}
	list := struct {
		SchemaVersion    int               `json:"schemaVersion"`
		OldestReceivedAt string            `json:"oldestReceivedAt,omitempty"`
		Files            []json.RawMessage `json:"files"`
	}{SchemaVersion: 1, Files: files}
	if oldest != 0 {
		list.OldestReceivedAt = time.Unix(0, oldest).UTC().Format("2006-01-02T15:04:05.000000000Z07:00")
	}
	b, err := json.Marshal(list)
	if err != nil {
		return err
	}
	name := filepath.Join(m.dataDir.Dir, unprovenName)
	if _, err := os.Lstat(name); err != nil || !bytes.Equal(b, p.wrote) {
		if err := atomicwrite.WriteBytesInExisting(name, b, ".unproven-"); err != nil {
			return err
		}
	}
	p.wrote, p.part = b, part
	if anew {
		p.begun, p.idle = m.now(), 0
	}
	return nil
}

// waitingFrom is a list's entries after the place from, up to its bounds. A receipt whose
// file is gone, or is another now, is left out, and dropped a day after that was first
// seen. A look that fails counts for nothing, and with the library away no look counts.
func (m *Manager) waitingFrom(ctx context.Context, root string, from listPlace) ([]json.RawMessage, listPart, error) {
	looks := m.stands(root) == nil
	files, part, gone, err := m.walkWaiting(ctx, root, from, looks)
	if err == nil && looks && m.stands(root) != nil {
		files, part, gone, err = m.walkWaiting(ctx, root, from, false)
	}
	if err != nil {
		return nil, part, err
	}
	dropped := 0
	for _, rec := range gone {
		// Not by its path alone, which another file can have had before.
		at := placeOf(rec)
		if since, ok := m.proof.gone[at]; !ok {
			m.proof.gone[at] = m.now()
		} else if ctx.Err() == nil && m.now().Sub(since) >= goneFor && m.dropGone(ctx, rec) {
			delete(m.proof.gone, at)
			dropped++
		}
	}
	if dropped > 0 {
		logger.Info("received files that were gone for a day before the storage confirmed them are waited for no longer", "files", dropped)
	}
	return files, part, nil
}

// walkWaiting goes through the receipts that wait, those after the place from, until the
// list is full, and with looks set looks at the file of each.
func (m *Manager) walkWaiting(ctx context.Context, root string, from listPlace, looks bool) (files []json.RawMessage, part listPart, gone []manifest.UploadReceipt, err error) {
	p := &m.proof
	files, part = []json.RawMessage{}, listPart{from: from, to: from}
	size := len(`{"schemaVersion":1,"oldestReceivedAt":"2006-01-02T15:04:05.000000000Z","files":[]}`)
	for at := from; ; {
		page, err := m.proof.waiting.UnprovenUploadReceipts(ctx, root, at.receivedAt, at.path, receiptsPage)
		if err != nil {
			return nil, part, nil, fmt.Errorf("%w: %w", errIndex, err)
		}
		for _, rec := range page {
			if err := ctx.Err(); err != nil {
				return nil, part, nil, err // as in settleProved
			}
			at = placeOf(rec)
			if looks {
				if there, err := isThere(rec); err == nil && !there {
					gone = append(gone, rec)
					continue
				} else if there {
					delete(p.gone, at)
				}
			}
			entry, err := json.Marshal(struct {
				Path string `json:"path"`
				Size int64  `json:"size"`
			}{rec.Path, rec.Size})
			if err != nil {
				return nil, part, nil, err
			}
			if size += len(entry) + 1; len(files) == p.most || size > mostListBytes {
				part.more = true
				return files, part, gone, nil
			}
			files, part.to = append(files, entry), at
		}
		if len(page) < receiptsPage {
			return files, part, gone, nil
		}
	}
}

// isThere is whether the file of a receipt is at its path, and an error where a look
// does not tell.
func isThere(rec manifest.UploadReceipt) (bool, error) {
	info, err := os.Lstat(fileOf(rec))
	if fsutil.NotThere(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return info.Mode().IsRegular() && fits(rec, info), nil
}

// dropGone drops a receipt that still waits and whose file is gone, which frees its path.
// It looks once more, with the lock held that a commit places a file under; while one
// does, the next pass comes back to it.
func (m *Manager) dropGone(ctx context.Context, rec manifest.UploadReceipt) bool {
	release := m.destLocks.take(destLockKey(fileOf(rec)), false)
	if release == nil {
		return false
	}
	defer release()
	if there, err := isThere(rec); there || err != nil || m.stands(rec.Root, rec.Path) != nil {
		return false
	}
	dropped, err := m.proof.waiting.DropUploadReceipt(ctx, rec)
	return err == nil && dropped
}

// lookThere is syncThere for a file the proof document alone can have called stored: it
// answers nil while the receipt's file is at its path, and syncs nothing, since on a
// mount that says nothing. With read set its bytes are compared. That it is there no more
// (errPartChanged) is said only of a library that is there.
func (m *Manager) lookThere(ctx context.Context, rec manifest.UploadReceipt, read bool) error {
	if read {
		f, _, err := fsutil.OpenAsFile(fileOf(rec))
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		if err := sameBytes(ctx, f, rec); err != nil {
			return err
		}
	}
	there, err := isThere(rec)
	if err == nil && !there {
		err = cmp.Or(m.stands(rec.Root, rec.Path), errPartChanged)
	}
	return err
}
