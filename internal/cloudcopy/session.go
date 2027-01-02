package cloudcopy

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// Outcome is what became of one file.
type Outcome string

const (
	// OutcomeCopied is the one that says a file is copied: the library answered
	// "stored" for this path and size with the SHA-256 this run computed from
	// the file at home, and after that answer the file was still the same.
	OutcomeCopied     Outcome = "copied"
	OutcomeReceived   Outcome = "received"   // the library has these bytes and has not stored them yet
	OutcomeOther      Outcome = "other"      // something else has the name there
	OutcomeChanged    Outcome = "changed"    // at home, since the caller saw it
	OutcomeDamaged    Outcome = "damaged"    // it arrived as other bytes, twice, and is unchanged at home
	OutcomeRefused    Outcome = "refused"    // the library does not take it
	OutcomeFailed     Outcome = "failed"     // the library could not take it in, and trying once more did not help
	OutcomeUnreadable Outcome = "unreadable" // at home
	OutcomeUnknown    Outcome = "unknown"    // nobody can say: ask the library, and send it anew where it is not there
)

// The reasons that are this bridge's own words.
const (
	saidStuck  = "the library took no more of the file, three times in a row"
	saidNoName = "not a name that can be sent, or the name of two files"
)

// Result is what became of one file of a batch.
type Result struct {
	Outcome Outcome
	// Reason is the library's own words, shortened, but for saidStuck and saidNoName,
	// or the system's for a file that is unreadable: data to show, and nothing for a log.
	Reason string
	// Digest is the file's SHA-256 in hex, as this run or the record's read it.
	Digest string
	// At is when the outcome was found, zero for a file without one: for the
	// library's word the moment of its answer, which the last look at home then
	// bore out. A run that finds the outcome in its record, or hears the same of the
	// file once more, hands that time on.
	At  time.Time
	Err error // why a file is unreadable, as Open or the read said it in this run
}

// CurrentLibrary answers the library music goes to now, with its token, and
// the name of the sign-in both are from; ok is false while there is none.
type CurrentLibrary func() (library Library, signIn string, ok bool)

// Batch is what one session sends, and what the engine asks its caller for.
type Batch struct {
	Files   []BatchFile
	Library CurrentLibrary
	// Record is where an earlier run of this batch stopped, nil for none.
	Record *SessionRecord
	// SaveRecord writes the record down and answers nil only once it is on the
	// disk. The caller drops the record in the step in which it writes the
	// outcomes down itself, never earlier; the engine never does.
	SaveRecord func(SessionRecord) error
	// Hold is asked before every request, nil for a caller with nothing to wait for: it may
	// take its time, which is no part of the request's. It answers an error once its context
	// has ended, or where nothing more may be sent, and the run ends there, with that error.
	// The request that ends the session sends nothing, and goes out all the same for as long
	// as the context lives.
	Hold func(context.Context) error
	// Next is asked before a file is opened to be read for its digest, and before it is
	// opened to be sent: an error ends the run there, with that error. A look at a file,
	// of which nothing goes out, does not ask.
	Next func(context.Context) error
	// Pause is asked before every chunk and every part of a digest, and may
	// take its time: somebody is listening.
	Pause func(context.Context)
	// Sleep waits so long, or until its context has ended. why is what the
	// library answered instead of what it was asked for, or that it gave no answer.
	Sleep func(ctx context.Context, d time.Duration, why SessionError)
	// Moved is told whenever the library has taken more of a file, or a commit
	// has settled one that was without an outcome, which a file counts for once
	// in a run.
	Moved func()
	// Now dates an outcome.
	Now func() time.Time

	limits limits
}

// SessionRecord is what the next run needs where this one stopped: the caller
// keeps it on its disk. It holds no secret.
type SessionRecord struct {
	Library string       `json:"library"`
	SignIn  string       `json:"signIn"`
	Mark    string       `json:"mark"`              // of the last create: a session that carries it is this batch's
	Session string       `json:"session,omitempty"` // "" while nobody has heard that there is one
	Commit  bool         `json:"commit,omitempty"`  // one is under way
	Files   []FileRecord `json:"files"`             // in the batch's order
}

// FileRecord is one file of a record. The times are for its reader: they prove
// nothing about what happened since, and the engine goes by the digest alone.
type FileRecord struct {
	Name     string  `json:"name"`
	Size     int64   `json:"size"`
	Modified int64   `json:"modified"`          // nanoseconds since 1970
	Changed  int64   `json:"changed,omitempty"` // the system's change time, the same way, 0 for none
	Digest   string  `json:"digest,omitempty"`  // SHA-256 in hex
	ID       string  `json:"id,omitempty"`      // the library's
	Outcome  Outcome `json:"outcome,omitempty"`
	Reason   string  `json:"reason,omitempty"`

	At time.Time `json:"at,omitzero"` // when it got its outcome (Result.At)
}

// of reports whether the record is of these files, under this sign-in.
func (r *SessionRecord) of(library, signIn string, files []BatchFile) bool {
	return r.Library == library && r.SignIn == signIn &&
		slices.EqualFunc(r.Files, files, func(f FileRecord, b BatchFile) bool { return f.Name == b.Name })
}

// session is one run over a batch.
type session struct {
	batch   Batch
	rec     SessionRecord
	files   []source // beside rec.Files
	by      *http.Transport
	buf     []byte
	chunk   int64
	settled int // files that were settled in this run, each counted once
}

// Send brings the files of a batch into the library in one upload session. It
// answers one result for each file, in their order, and nil once every file
// has its outcome and the library holds nothing that nobody will finish. It
// answers the context's error where the caller stopped it, or Hold's or Next's, and a
// SessionError for everything else; the files without an outcome are unknown then,
// and the next call goes on from the record. What is found once the caller has
// stopped it is written down nowhere. A library that cannot just now ends no run:
// it is asked again after a wait of the caller's (Batch.Sleep).
//
// It holds no lock over a read, a request or a call of the caller's, and logs
// nothing.
func Send(ctx context.Context, batch Batch) ([]Result, error) {
	life, end := context.WithCancel(context.Background())
	defer end()
	s := &session{batch: batch, by: dialing(life, batch.limits), buf: make([]byte, maxChunk)}
	defer s.by.CloseIdleConnections()
	names := map[string]bool{}
	for i, f := range batch.Files {
		s.files = append(s.files, source{BatchFile: f})
		s.rec.Files = append(s.rec.Files, FileRecord{Name: f.Name})
		if f.Seen != nil {
			s.rec.Files[i].Size, s.rec.Files[i].Modified = f.Seen.Size(), f.Seen.ModTime().UnixNano()
		}
		if names[f.Name] || !utf8.ValidString(f.Name) { // JSON would carry another name
			s.settle(i, OutcomeRefused, saidNoName)
		}
		names[f.Name] = true
	}
	err := s.run(ctx)
	if err != nil && ctx.Err() != nil {
		err = ctx.Err()
	}
	results := make([]Result, len(s.files))
	for i, f := range s.rec.Files {
		results[i] = Result{Outcome: f.Outcome, Reason: f.Reason, Digest: f.Digest, At: f.At, Err: s.files[i].err}
		if f.Outcome == "" || f.Outcome == OutcomeCopied && !s.files[i].read {
			results[i] = Result{Outcome: OutcomeUnknown}
		}
	}
	return results, err
}

func (s *session) run(ctx context.Context) error {
	library, signIn, ok := s.batch.Library()
	switch before := s.batch.Record; {
	case !ok:
		return &SessionError{Kind: KindSignedOut}
	case before == nil:
		s.rec.Library, s.rec.SignIn = library.URL, signIn
	case !before.of(library.URL, signIn, s.batch.Files):
		return &SessionError{Kind: KindOtherRecord}
	default:
		s.rec = *before
		s.rec.Files = slices.Clone(before.Files)
		for i, f := range s.rec.Files {
			s.files[i].stands = f.Outcome != ""
			s.files[i].told = f.Outcome == OutcomeCopied || f.Outcome == OutcomeReceived
		}
	}
	if !s.pending() {
		// The end of the session first: while the library is out of reach this run
		// is made again and again, and none of them is to read every file here.
		err := s.end(ctx)
		if err == nil {
			err = s.readAgain(ctx)
		}
		return s.lastLook(ctx, err)
	}
	ended, err := s.work(ctx)
	if err == nil {
		err = s.readAgain(ctx)
	}
	if err = s.lastLook(ctx, err); err == nil && s.rec.Session != "" {
		err = s.save()
	}
	if err != nil || ended {
		return err
	}
	return s.end(ctx)
}

// end gives the session up, where there was one and it is still there.
func (s *session) end(ctx context.Context) error {
	if s.rec.Session == "" {
		return nil
	}
	err := s.ask(ctx, http.MethodDelete, s.path(""), nil, http.StatusNoContent, nil)
	if err == errGone {
		return nil
	}
	return err
}

// readAgain reads what the record of an earlier run calls copied and this run has not
// read yet, whether or not there was anything else to do: a run says that a file is
// copied only once it has read it itself.
func (s *session) readAgain(ctx context.Context) error {
	for i, f := range s.rec.Files {
		if f.Outcome == OutcomeCopied {
			if err := s.known(ctx, i); err != nil {
				return err
			}
		}
	}
	return nil
}

// lastLook looks once more at every file that this run has read and the library
// has. Every run ends with it, for err or for none: after the library's answer
// other files may have been read, or sent again, which takes hours where
// somebody is listening, and in that time a file can change at home. It answers what
// the run ends with: a look that the caller's end cut off says nothing of its file, and
// such a run writes none of this down.
func (s *session) lastLook(ctx context.Context, err error) error {
	for i, f := range s.rec.Files {
		if s.files[i].read && (f.Outcome == OutcomeCopied || f.Outcome == OutcomeReceived) {
			if err := s.files[i].look(); err != nil {
				s.lose(i, err)
			}
		}
	}
	return cmp.Or(err, ctx.Err())
}

// work has every file settled, and reports whether the session has ended with
// its commit.
func (s *session) work(ctx context.Context) (ended bool, err error) {
	switch {
	case s.rec.Session == "":
		err = s.begin(ctx)
	case !s.rec.Commit:
		err = s.refresh(ctx, false)
	}
	if err == nil && !s.rec.Commit {
		err = s.sendPending(ctx)
	}
	// A session that is gone may have ended with an answer that never came:
	// its commit knows.
	if err != nil && err != errGone {
		return false, err
	}
	for still := 0; s.pending(); { // still counts the last commits that settled nothing
		if !s.rec.Commit {
			s.rec.Commit = true
			if err := s.save(); err != nil {
				return false, err
			}
		}
		files, err := s.commit(ctx)
		if err == nil {
			before := s.settled
			if ended, err = s.judge(ctx, files); s.settled > before {
				still = 0
				s.batch.Moved()
			} else {
				still++
			}
			if err == nil && !s.pending() {
				return ended, nil
			}
		}
		if err == nil {
			// The library failed the files that are left, and may have lost
			// what it held of them.
			err = s.refresh(ctx, true)
		}
		switch {
		case err == errGone:
			s.settlePending(OutcomeUnknown)
			return true, nil
		case err != nil:
			return false, err
		case still == 2:
			s.settlePending(OutcomeFailed)
		default:
			if err := s.sendPending(ctx); err != nil && err != errGone {
				return false, err
			}
		}
	}
	return false, nil
}

// begin has a session for the files that are still without an outcome. Every
// create carries a mark of its own. Where one was sent and nobody heard the
// answer, the session with that mark is taken up, or a new one made under a
// new mark; any other session of this token is somebody else's, a copy of
// this bridge's data directory's perhaps.
func (s *session) begin(ctx context.Context) error {
	var err error
	for range 3 {
		if s.rec.Mark != "" {
			if err := s.find(ctx); err != nil || s.rec.Session != "" {
				return err
			}
		}
		for i := range s.files {
			if s.rec.Files[i].Outcome == "" {
				if err := s.known(ctx, i); err != nil {
					return err
				}
			}
		}
		if !s.pending() {
			return nil
		}
		mark := make([]byte, 64)
		_, _ = rand.Read(mark) // it never fails
		s.rec.Mark = hex.EncodeToString(mark)
		if err := s.save(); err != nil {
			return err
		}
		if err = s.create(ctx); about(err).Kind != KindNotReached {
			return err
		}
	}
	return err
}

func (s *session) create(ctx context.Context) error {
	var ask struct {
		Files []wireDeclared `json:"files"`
	}
	for _, f := range s.rec.Files {
		if f.Outcome == "" {
			ask.Files = append(ask.Files, wireDeclared{Path: f.Name, Size: f.Size, Digest: f.Digest, Fingerprint: s.rec.Mark})
		}
	}
	body, err := json.Marshal(ask)
	if err != nil {
		return err
	}
	var got wireSession
	err = s.ask(ctx, http.MethodPost, "", body, http.StatusCreated, into(&got))
	if about(err).Cause == wireInvalid { // it takes none of them, and says no more
		s.settlePending(OutcomeRefused)
		return s.save()
	}
	if err != nil {
		return err
	}
	left, err := s.take(got, false)
	if err != nil {
		return err
	}
	for _, no := range got.Rejected {
		i, ok := left[no.Path]
		if !ok {
			return notUnderstood("a refusal of another file")
		}
		delete(left, no.Path)
		s.settle(i, OutcomeRefused, no.Reason)
	}
	if len(left) > 0 {
		return notUnderstood("a file is missing")
	}
	return s.save()
}

// find takes up the session with the record's mark, where the library lists
// one. What is not in it was refused, and the reason was in the answer that
// nobody heard.
func (s *session) find(ctx context.Context) error {
	var ours *wireSession
	err := s.ask(ctx, http.MethodGet, "", nil, http.StatusOK, func(in *json.Decoder) error {
		start, err := in.Token()
		if err == nil && start != json.Delim('[') {
			err = &json.SyntaxError{}
		}
		if err != nil {
			return err
		}
		for in.More() {
			var one wireSession
			if err := in.Decode(&one); err != nil {
				return err
			}
			if slices.ContainsFunc(one.Files, func(f wireFile) bool { return f.Fingerprint == s.rec.Mark }) {
				ours = &one
			}
		}
		_, err = in.Token()
		return err
	})
	if err != nil || ours == nil {
		return err
	}
	left, err := s.take(*ours, false)
	if err != nil {
		return err
	}
	for _, i := range left {
		s.settle(i, OutcomeRefused, "")
	}
	return s.save()
}

// refresh reads how much the library has of each file. back allows it less
// than it had: after a commit that failed files it can have lost some.
func (s *session) refresh(ctx context.Context, back bool) error {
	var got wireSession
	if err := s.ask(ctx, http.MethodGet, s.path(""), nil, http.StatusOK, into(&got)); err != nil {
		return err
	}
	left, err := s.take(got, back)
	if err == nil && len(left) > 0 {
		err = notUnderstood("a file is missing")
	}
	return err
}

// take holds a session to what was asked for and takes the ids and the offsets
// from it. It answers the files that are not in it.
func (s *session) take(got wireSession, back bool) (map[string]int, error) {
	at, left, err := s.pair(got.Files)
	if err != nil {
		return nil, err
	}
	if !wireID.MatchString(got.ID) || s.rec.Session != "" && s.rec.Session != got.ID {
		return nil, notUnderstood("another session")
	}
	ids := map[string]bool{}
	for n, i := range at {
		one, f := got.Files[n], &s.rec.Files[i]
		if !wireID.MatchString(one.ID) || ids[one.ID] || f.ID != "" && f.ID != one.ID {
			return nil, notUnderstood("another file's id")
		}
		if one.Offset < 0 || one.Offset > f.Size || one.Offset < s.files[i].at && !back {
			return nil, notUnderstood("an offset that cannot be")
		}
		f.ID, s.files[i].at, ids[one.ID] = one.ID, one.Offset, true
	}
	s.rec.Session, s.chunk = got.ID, min(max(got.ChunkBytes, minChunk), maxChunk)
	return left, nil
}

// pair matches an answer's files with those of the session, each once, by path
// and size: at is the place of each in the batch, left what is not among them.
func (s *session) pair(got []wireFile) (at []int, left map[string]int, err error) {
	left = map[string]int{}
	for i, f := range s.rec.Files {
		if f.ID != "" || f.Outcome == "" {
			left[f.Name] = i
		}
	}
	for _, one := range got {
		i, ok := left[one.Path]
		if !ok || one.Size != s.rec.Files[i].Size {
			return nil, nil, notUnderstood("another file")
		}
		delete(left, one.Path)
		at = append(at, i)
	}
	return at, left, nil
}

// known has this run read file i whole, once. The record of an earlier run says
// what the file was, and only this reading what it is: a file with another
// digest than the record's has changed, and so has every file whose digest the
// record has lost, since nothing ties it any more to what was sent.
func (s *session) known(ctx context.Context, i int) error {
	f := &s.rec.Files[i]
	if s.files[i].read {
		return nil
	}
	if err := s.batch.Next(ctx); err != nil {
		return err
	}
	digest, err := s.files[i].digest(s.buf[:digestPart], func() error { return s.pause(ctx) })
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case err != nil:
		s.lose(i, err)
	case s.batch.Record != nil && f.Digest != digest:
		s.lose(i, errChanged)
	default:
		s.files[i].read = true
		f.Digest, f.Modified, f.Changed = digest, s.files[i].Seen.ModTime().UnixNano(), s.files[i].changed
	}
	return nil
}

func (s *session) pause(ctx context.Context) error {
	s.batch.Pause(ctx)
	return ctx.Err()
}

// sendPending sends what the library lacks of the files without an outcome. One
// that it has whole is looked at all the same: after a restart that is the first
// time, and a file that is another one by now is not worth a commit.
func (s *session) sendPending(ctx context.Context) error {
	for i := range s.files {
		if s.rec.Files[i].Outcome == "" {
			if err := s.send(ctx, i); err != nil {
				return err
			}
		}
	}
	return nil
}

// send brings one file from the library's offset to its end. An error ends the
// run; what is wrong with this file alone settles it, and the others go on.
func (s *session) send(ctx context.Context, i int) error {
	f, file := &s.rec.Files[i], &s.files[i]
	if err := s.known(ctx, i); err != nil || f.Outcome != "" {
		return err
	}
	if err := s.batch.Next(ctx); err != nil {
		return err
	}
	h, err := file.open(false)
	if err != nil {
		return s.loses(ctx, i, err)
	}
	defer h.Close()
	for refused, stuck := false, 0; file.at < f.Size; {
		if err := s.pause(ctx); err != nil {
			return err
		}
		at := file.at
		chunk := s.buf[:min(s.chunk, f.Size-at)]
		if n, err := h.ReadAt(chunk, at); n < len(chunk) {
			if err == io.EOF {
				err = errChanged // cut short
			}
			return s.loses(ctx, i, err)
		}
		err := s.put(ctx, i, chunk)
		switch why := about(err); {
		case err == nil:
		case why.Cause == wireDigest:
			// The bytes are not those of the digest, the chunk's own or, with
			// the last one, the whole file's.
			if err := file.look(); err != nil {
				return s.loses(ctx, i, err)
			}
			if refused {
				s.settle(i, OutcomeDamaged, "")
				return nil
			}
			refused = true
		case why.Cause == wireLost:
			s.settle(i, OutcomeUnknown, "")
			return nil
		case why.Kind == KindNotReached || why.Cause == wireOffset || why.Cause == wireInternal:
			if err := s.refresh(ctx, false); err != nil {
				return err
			}
			if file.at > at { // it arrived, and the answer did not
				s.batch.Moved()
			}
		default:
			return err
		}
		if file.at > at {
			refused, stuck = false, 0
		} else if stuck++; stuck == 3 {
			s.settle(i, OutcomeFailed, saidStuck)
			return nil
		}
	}
	if err := file.look(); err != nil {
		return s.loses(ctx, i, err)
	}
	return nil
}

// put sends one chunk of file i and goes on where the library says.
func (s *session) put(ctx context.Context, i int, chunk []byte) error {
	f, file := &s.rec.Files[i], &s.files[i]
	var got wireFile
	path := s.path(fmt.Sprintf("/files/%s?offset=%d", f.ID, file.at))
	if err := s.ask(ctx, http.MethodPut, path, chunk, http.StatusOK, into(&got)); err != nil {
		return err
	}
	if got.Size != f.Size || got.Offset < file.at || got.Offset > f.Size {
		return notUnderstood("an offset that cannot be")
	}
	if got.Offset > file.at {
		file.at = got.Offset
		s.batch.Moved()
	}
	return nil
}

// commit has the library bring the files in. The commit goes on when its
// sender is gone, so one without an answer is asked for again, on the same
// session, for as long as the caller waits: nothing is sent anew for it.
func (s *session) commit(ctx context.Context) (files []wireFile, err error) {
	err = s.patient(ctx, func() error {
		var got wireSession // afresh: an answer that broke off can have left something in it
		err := s.askOnce(ctx, http.MethodPost, s.path("/commit"), nil, http.StatusOK, into(&got))
		files = got.Files
		return err
	}, KindNotAvailable, KindNotReached)
	return files, err
}

// states is what each word of a commit's answer can come to at best.
var states = map[string]Outcome{
	"stored": OutcomeCopied, "received": OutcomeReceived, "exists": OutcomeOther, "failed": OutcomeFailed,
}

// judge settles the files a commit's answer speaks of and leaves those it
// failed. A file that an earlier commit spoke of, in this run or in the one whose
// record this is, is judged anew: the library can have lost it since. One that it
// says the same of as then keeps the time of that. ended says that it failed none,
// whoever's outcome that was, which ends the session.
func (s *session) judge(ctx context.Context, got []wireFile) (ended bool, err error) {
	at, left, err := s.pair(got)
	if err != nil {
		return false, err
	}
	if len(left) > 0 {
		return false, notUnderstood("a file is missing")
	}
	said := s.batch.Now().UTC()
	ended = true
	for n, i := range at {
		one, f, file, as := got[n], &s.rec.Files[i], &s.files[i], states[got[n].State]
		ended = ended && as != "" && as != OutcomeFailed
		if f.Outcome != "" && !file.told {
			continue // it was settled at home, whatever the library made of it
		}
		// What the commit before this one said of it is no longer the last word.
		was := *f
		f.Outcome, f.Reason, f.At, file.told = "", "", time.Time{}, false
		switch {
		case as == "":
			as = OutcomeUnknown // a newer library's word, which is not "copied"
		case as == OutcomeFailed:
			file.failed, file.stands = one.Reason, false
			continue
		case as != OutcomeOther:
			// Bytes are there. They have to be those this run has read, whatever
			// a record says of an earlier one.
			if err := s.known(ctx, i); err != nil {
				return false, err
			}
			if f.Outcome != "" {
				continue
			}
			if one.SHA256 != f.Digest {
				as = OutcomeOther
			}
		}
		s.settle(i, as, one.Reason)
		f.At, file.told = said, true // not of the reading that came after the answer
		if f.Outcome == was.Outcome {
			f.At = was.At
		}
	}
	return ended, nil
}

// pending reports whether a file is still without an outcome.
func (s *session) pending() bool {
	return slices.ContainsFunc(s.rec.Files, func(f FileRecord) bool { return f.Outcome == "" })
}

// settle gives file i its outcome, found now. That counts once in a run, and for a file that
// the record has an outcome for only after a commit of this run has failed it. So a library
// that repeats itself, or loses a file and has it again by turns, keeps no run going.
func (s *session) settle(i int, as Outcome, reason string) {
	if file := &s.files[i]; !file.settled && !file.stands {
		file.settled = true
		s.settled++
	}
	s.rec.Files[i].Outcome, s.rec.Files[i].Reason, s.rec.Files[i].At = as, shorten(reason), s.batch.Now().UTC()
}

// shorten is reason, which may be the library's: cut short, and without what is not to
// be seen.
func shorten(reason string) string {
	reason = strings.Map(func(r rune) rune {
		if unicode.IsGraphic(r) {
			return r
		}
		return -1
	}, reason)
	if long := []rune(reason); len(long) > 200 {
		reason = string(long[:200]) + "…"
	}
	return reason
}

// settlePending gives every file without an outcome the same one.
func (s *session) settlePending(as Outcome) {
	for i, f := range s.rec.Files {
		if f.Outcome == "" {
			s.settle(i, as, s.files[i].failed)
		}
	}
}

// lose settles file i for what became of it at home.
func (s *session) lose(i int, err error) {
	if errors.Is(err, errChanged) {
		s.settle(i, OutcomeChanged, "")
		return
	}
	s.files[i].err = err
	s.settle(i, OutcomeUnreadable, fsutil.ErrorWithoutPath(err))
}

// loses is lose, unless the caller has stopped the run: that can be all that is wrong with
// the file then, and it is what the run ends with.
func (s *session) loses(ctx context.Context, i int, err error) error {
	if ctx.Err() == nil {
		s.lose(i, err)
	}
	return ctx.Err()
}

// save has the caller write the record down. The next request waits for it,
// and is not made where it fails.
func (s *session) save() error {
	rec := s.rec
	rec.Files = slices.Clone(rec.Files)
	if err := s.batch.SaveRecord(rec); err != nil {
		return &SessionError{Kind: KindNotSaved, Err: err}
	}
	return nil
}

// path is a route of this session.
func (s *session) path(rest string) string { return "/" + s.rec.Session + rest }
