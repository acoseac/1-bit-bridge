package cloudcopy

import (
	"cmp"
	"context"
	"errors"
	"io"
	"io/fs"
	"maps"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/upload"
)

// outcomeOf is what a file comes to by the library's word in a check, once it is held
// against the file at home where the library has one by a receipt. A word that is not
// here is a later release's, or none.
var outcomeOf = map[string]Outcome{
	upload.StateAbsent:   OutcomeGone,
	upload.StateStored:   OutcomeCopied,
	upload.StateReceived: OutcomeReceived,
	upload.StatePresent:  OutcomeSameSize,
	upload.StateConflict: OutcomeOther,
	upload.StateRefused:  OutcomeRefused,
}

// unit is the song that f belongs with: itself, or the song of a correction file.
func (f file) unit() string { return cmp.Or(f.song, f.name) }

// lose is f after a look at home that found it another one, or did not find it.
func (f *file) lose(err error, at time.Time) {
	f.outcome, f.reason, f.digest, f.said = OutcomeChanged, "", "", at.UnixNano()
	if !errors.Is(err, errChanged) {
		f.outcome, f.reason = OutcomeUnreadable, shorten(fsutil.ErrorWithoutPath(err))
	}
}

// lost reports an outcome that was found at home, and by no word of the library's.
func lost(o Outcome) bool { return o == OutcomeChanged || o == OutcomeUnreadable }

// size is how many bytes files are.
func size(files []file) (n int64) {
	for _, f := range files {
		n = plus(n, f.size)
	}
	return n
}

// pick is the first of files, in their order, that make one batch of no more than
// most files and bytes: a song together with its correction file, a folder that does
// not fit any more left for the next, and what is larger alone.
func pick(files []file, most int, bytes int64) []file {
	var units [][]file
	at := map[string]int{}
	for _, f := range files {
		i, known := at[f.unit()]
		if !known {
			i, units = len(units), append(units, nil)
			at[f.unit()] = i
		}
		units[i] = append(units[i], f)
	}
	var out []file
	folder, start := "", 0 // the last folder, and where in out it begins
	for n, unit := range units {
		dir := path.Dir(unit[0].unit())
		if n > 0 && (len(out)+len(unit) > most || plus(size(out), size(unit)) > bytes) {
			if dir == folder && start > 0 {
				out = out[:start]
			}
			break
		}
		if dir != folder {
			folder, start = dir, len(out)
		}
		out = append(out, unit...)
	}
	return out[:min(len(out), most)]
}

// batch is what is copied next, none where nothing is left: the files that are under
// way since before a wait, a pause or a restart, or else the next ones.
func (c *copying) batch(ctx context.Context) ([]file, error) {
	if c.own.batch != nil {
		return c.db.these(ctx, c.head.id, c.own.batch)
	}
	files, err := c.db.next(ctx, c.head.id, c.seams.batch+1)
	return pick(files, c.seams.batch, c.seams.bytes), err
}

// bring copies one batch. The library is asked about its files first, so nothing is
// sent that it has, and then for its room.
func (c *copying) bring(ctx context.Context, files []file) error {
	if err := c.homes(ctx, files); err != nil {
		return err
	}
	if c.own.batch == nil {
		rest, err := c.weigh(ctx, files)
		if err != nil || len(rest) == 0 {
			return err
		}
		if files, err = c.fit(ctx, rest); err != nil {
			return err
		}
	}
	return c.send(ctx, files)
}

// homes looks at every library folder that one of files lies in.
func (c *copying) homes(ctx context.Context, files []file) error {
	seen := map[int]bool{}
	for _, f := range files {
		if seen[f.root] {
			continue
		}
		seen[f.root] = true
		if err := c.look(ctx, f.root); err != nil {
			return c.blames(ctx, err)
		}
	}
	return nil
}

// blames is what ends the copy once a disk of the music has failed it, for why. A plan that
// does not hold any more comes first: the library folder may have been taken out of the
// bridge before its disk went, and then no resume helps. Where this bridge cannot say
// whether the plan holds, it is why.
func (c *copying) blames(ctx context.Context, why error) error {
	var other *stopped
	if errors.As(c.holds(ctx), &other) {
		return other
	}
	return why
}

// hears has the library say of each of files whether it has it, and keeps that and the
// time in files themselves.
func (c *copying) hears(ctx context.Context, files []file) error {
	c.halves = 0
	return c.check(ctx, files, func(part []file, said []checked) error {
		for i := range part { // a part of files, which has the same files behind it
			part[i].word, part[i].said = said[i], c.now().UnixNano()
		}
		return nil
	})
}

// weigh settles those of files that are not to be sent, by the library's word and,
// for what it has by a receipt, by the bytes at home. It answers the rest. A file that
// the plan has not to send is never among them: whoever pressed was shown that the
// library has it.
func (c *copying) weigh(ctx context.Context, files []file) (rest []file, err error) {
	if err := c.hears(ctx, files); err != nil {
		return nil, err
	}
	var settled []file
	for _, f := range files {
		if f.group == GroupToSend && f.word.State == upload.StateAbsent {
			rest = append(rest, f)
			continue
		}
		f.tries++
		settled = append(settled, f)
	}
	if err = c.compare(ctx, settled); err != nil || len(settled) == 0 {
		return rest, err
	}
	return rest, c.done(ctx, settled, false)
}

// fit is as many of files as the library takes in one session, where it has room for
// them.
func (c *copying) fit(ctx context.Context, files []file) ([]file, error) {
	room, err := c.capacity(ctx)
	if err != nil {
		return nil, err
	}
	if room.MaxSessionFiles <= 0 {
		return nil, stop(reasonBadAnswer)
	}
	files = pick(files, int(min(int64(c.seams.batch), room.MaxSessionFiles)), c.seams.bytes)
	if need := size(files); room.AvailableBytes != nil && need > *room.AvailableBytes {
		return nil, &stopped{reason: reasonFull, kind: KindFull, short: c.short(need, room)}
	}
	return files, nil
}

// short is how much room the library lacks for need, or for all that is left to send
// where that is more; 0 where it does not say.
func (c *copying) short(need int64, room capacity) int64 {
	if room.AvailableBytes == nil {
		return 0
	}
	return max(0, max(need, c.own.Left[GroupToSend].Bytes)-*room.AvailableBytes)
}

// send has the engine bring files into the library in one session, and writes down
// what became of them. What it needs to go on is on the disk before each step
// (SaveRecord), beside the ids of the files.
func (c *copying) send(ctx context.Context, files []file) error {
	r := c.reading(ctx)
	defer r.halt(nil)
	b := Batch{Library: c.current, Hold: c.hold, Next: r.next, Pause: c.pace, Moved: c.moved, Now: c.now, limits: c.seams.limits,
		Sleep: func(ctx context.Context, d time.Duration, why SessionError) {
			if err := c.later(ctx, d, waiting(why)); err != nil {
				r.halt(err)
			}
		}}
	ids := make([]int64, len(files))
	for i, f := range files {
		if err := c.hold(ctx); err != nil {
			return err
		}
		ids[i], b.Files = f.id, append(b.Files, r.file(f))
	}
	b.SaveRecord = func(rec SessionRecord) error {
		next := *c.own
		next.batch, next.record = ids, &rec
		return c.become(ctx, &next, nil)
	}
	b.Record = anew(c.own.record)
	results, err := Send(r.ctx, b)
	if err == nil {
		for i, got := range results {
			f := &files[i]
			f.outcome, f.reason, f.said, f.digest = got.Outcome, got.Reason, got.At.UnixNano(), ""
			if got.Outcome == OutcomeCopied || got.Outcome == OutcomeReceived {
				f.digest = got.Digest
			}
			f.tries++
		}
		return c.done(ctx, files, true)
	}
	if r.ctx.Err() != nil {
		return context.Cause(r.ctx)
	}
	why := about(err)
	stops := &stopped{kind: why.Kind, cause: errors.New(why.Cause)}
	switch why.Kind {
	case KindNotReached, KindNotAvailable:
		return c.later(ctx, why.Wait, waiting(why))
	case KindFull:
		c.briefly = true
		room, unknown := c.capacity(ctx) // without an answer nobody knows how much is missing
		c.briefly = false
		if because(unknown).final() {
			return unknown // room would not help: the plan has stopped holding before that question
		}
		stops.reason, stops.short = reasonFull, c.short(size(files), room)
	case KindSignedOut:
		if why.Cause == wireUnauthorized {
			c.j.refused(Library{Grant: c.head.Grant})
		}
		stops.reason = reasonOtherSignIn
	case KindNotSupported:
		stops.reason = reasonTakesNone
	case KindNotUnderstood:
		stops.reason = reasonBadAnswer
	default: // this bridge's own files
		return err
	}
	return stops
}

// anew is rec, where an earlier run of a batch stopped, for the next run. What that one
// found wrong at home with a file of its session may have been the trouble of a moment, and
// the library still has what was sent of it: the file is judged again. One without an id is
// no file of that session, and stays what it was found to be.
func anew(rec *SessionRecord) *SessionRecord {
	if rec == nil {
		return nil
	}
	next := *rec
	next.Files = slices.Clone(rec.Files)
	for i := range next.Files {
		if f := &next.Files[i]; f.ID != "" && lost(f.Outcome) {
			f.Outcome, f.Reason, f.At = "", "", time.Time{}
		}
	}
	return &next
}

// done writes down what became of files and, with over, that their batch is, in one
// step. Before a file is called changed or unreadable, its library folder is looked at
// once more: where that is away, empty or another one, nothing at home is judged, and
// done answers what ends the copy then (blames), once the rest is written.
func (c *copying) done(ctx context.Context, files []file, over bool) error {
	away := c.homes(ctx, slices.DeleteFunc(slices.Clone(files), func(f file) bool { return !lost(f.outcome) }))
	if away != nil {
		files = slices.DeleteFunc(files, func(f file) bool { return lost(f.outcome) })
	}
	next, now := *c.own, c.now()
	next.Left, next.Outcomes = maps.Clone(next.Left), maps.Clone(next.Outcomes)
	for _, f := range files {
		one := tally{1, f.size}
		if f.was == "" {
			next.Left[f.group] = next.Left[f.group].without(one)
		} else {
			next.Outcomes[f.was] = next.Outcomes[f.was].without(one)
		}
		next.Outcomes[f.outcome] = next.Outcomes[f.outcome].and(one)
	}
	if over {
		next.batch, next.record = nil, nil
	}
	if len(files) > 0 {
		c.forward(&next)
	}
	if c.own.Outcomes[OutcomeReceived].Count == 0 {
		c.every, c.due = askFirst, now.Add(askFirst)
	}
	if err := c.become(ctx, &next, files); err != nil {
		return err
	}
	return away
}

// follow asks the library about the files that it had received and not stored yet.
// One that is stored by now is read at home once more before it is called copied. One
// that the library has lost is unknown, which has it asked about once more and then
// sent.
func (c *copying) follow(ctx context.Context) error {
	c.follows, c.every = true, max(askFirst, longer(c.every))
	defer func() { c.follows, c.due = false, c.now().Add(c.every) }()
	for name, id := "", int64(0); ; {
		files, err := c.db.became(ctx, c.head.id, OutcomeReceived, name, id, askAtOnce)
		if err != nil || len(files) == 0 {
			return err
		}
		name, id = files[len(files)-1].name, files[len(files)-1].id
		if err := c.hears(ctx, files); err != nil {
			return err
		}
		news := slices.DeleteFunc(files, func(f file) bool {
			_, known := outcomeOf[f.word.State]
			return !known || f.word.State == upload.StateReceived
		})
		for len(news) > 0 {
			part := pick(news, c.seams.batch, c.seams.bytes)
			news = slices.DeleteFunc(news, func(f file) bool {
				return slices.ContainsFunc(part, func(p file) bool { return p.id == f.id })
			})
			if err := c.holds(ctx); err != nil {
				return err
			}
			if err := c.homes(ctx, part); err != nil {
				return err
			}
			if err := c.compare(ctx, part); err != nil {
				return err
			}
			if err := c.done(ctx, part, false); err != nil {
				return err
			}
			c.every = askFirst
		}
	}
}

// compare gives each of files the outcome that the library's word for it comes to.
// What the library has by a receipt is read here whole, and held to its digest there,
// by the tests that Send goes by: the plan has to hold before each is opened, and the last
// look at each comes when all are read. Where it answers an error, nothing that it found
// counts.
func (c *copying) compare(ctx context.Context, files []file) error {
	r := c.reading(ctx)
	defer r.halt(nil)
	if c.part == nil {
		c.part = make([]byte, digestPart)
	}
	read := make([]*source, len(files))
	for i := range files {
		f := &files[i]
		as, known := outcomeOf[f.word.State]
		if !known || as == OutcomeGone && f.group == GroupToSend {
			as = OutcomeUnknown
		}
		digest := f.digest // of what was sent, "" for a file that was not
		f.outcome, f.reason, f.digest = as, shorten(f.word.Reason), ""
		if as != OutcomeCopied && as != OutcomeReceived {
			continue
		}
		if r.next(r.ctx) != nil {
			return context.Cause(r.ctx)
		}
		src := &source{BatchFile: r.file(*f)}
		is, err := src.digest(c.part, func() error { c.pace(r.ctx); return r.ctx.Err() })
		if err == nil && digest != "" && digest != is {
			err = errChanged
		}
		switch {
		case err != nil:
			f.lose(err, c.now())
		case is != f.word.SHA256:
			f.outcome = OutcomeOther
		default:
			f.digest, read[i] = is, src
		}
	}
	for i, src := range read {
		if src != nil {
			if err := src.look(); err != nil {
				files[i].lose(err, c.now())
			}
		}
	}
	return context.Cause(r.ctx)
}

// reading is one go at files of the music, for the engine or for a comparison. A disk
// that does not answer ends it, and a plan that does not hold any more, with that for its
// cause.
type reading struct {
	*copying
	ctx  context.Context
	halt context.CancelCauseFunc
}

func (c *copying) reading(ctx context.Context) *reading {
	ctx, halt := context.WithCancelCause(ctx)
	return &reading{c, ctx, halt}
}

// next comes before a file is opened to be sent or compared: hours may have gone by since
// the last, and its library folder been taken out of the bridge, or the phone that the copy
// is for unpaired.
func (r *reading) next(ctx context.Context) error {
	err := cmp.Or(r.hold(ctx), r.holds(ctx))
	if err != nil {
		r.halt(err)
	}
	return err
}

// disk is touch for a file in library folder i. Where it finds something wrong and the
// folder itself is away, empty or another one, that ends the reading (blames): its files are
// not judged then, and while the plan holds, a session goes on where it is once the folder
// is back.
func disk[T any](r *reading, i int, look func() (T, error)) (T, error) {
	v, err := touch(r.ctx, &r.task, i, look)
	switch {
	case err == nil, err == io.EOF, r.ctx.Err() != nil:
	case errors.Is(err, errNoAnswer):
		r.halt(r.blames(r.ctx, r.stopAt(r.ctx, i, r.head.Roots[i].Path, err)))
	default:
		if away := r.look(r.ctx, i); away != nil {
			r.halt(r.blames(r.ctx, away))
		}
	}
	return v, err
}

// file is f as the engine takes it, looked at here once more. What is wrong with it
// the engine hears as it opens it, and settles it for that.
func (r *reading) file(f file) BatchFile {
	root := r.head.Roots[f.root].Path
	seen, err := disk(r, f.root, func() (fs.FileInfo, error) { return see(root, f) })
	rel, unnamed := filepath.Rel(root, f.disk)
	if err = cmp.Or(err, unnamed); err != nil {
		return BatchFile{Name: f.name, Open: func() (Handle, error) { return nil, err }}
	}
	return BatchFile{Name: f.name, Seen: seen, Open: func() (Handle, error) {
		open, err := disk(r, f.root, func() (*os.File, error) {
			in, err := os.OpenRoot(root)
			if err != nil {
				return nil, err
			}
			defer in.Close()
			open, info, err := fsutil.OpenAsFileIn(in, rel)
			if err == nil && !os.SameFile(info, seen) {
				_ = open.Close()
				return nil, errChanged // or the whole folder is another one
			}
			return open, err
		})
		if err != nil {
			return nil, err
		}
		return &opened{r.seams.handle(f.name, open), r, f.root}, nil
	}}
}

// see looks at f, in the library folder root, as the plan did, and answers which file
// it is. One that is a link by now, lies behind one, or has another size or time than
// in the plan is another one. The links are looked for once the file is open, so that
// none can come in between.
func see(root string, f file) (fs.FileInfo, error) {
	now := f
	if err := now.judge(math.MaxInt64); err != nil {
		return nil, err
	}
	if now.group == GroupLink || now.group == GroupKind || now.size != f.size || now.mtime != f.mtime {
		return nil, errChanged
	}
	open, info, err := fsutil.OpenAsFile(f.disk)
	if err != nil {
		return nil, err
	}
	defer open.Close()
	linked, err := behindLink(root, filepath.Dir(f.disk))
	if err != nil {
		return nil, err
	}
	named, err := os.Lstat(f.disk)
	if err != nil {
		return nil, err
	}
	if linked || isLink(f.disk, named) || !os.SameFile(named, info) || info.Size() != f.size || info.ModTime().UnixNano() != f.mtime {
		return nil, errChanged
	}
	return info, nil
}

// opened is a file of the music as the engine reads it: each call to the disk goes
// through touch. One that does not come back ends the reading, and this go at the copy
// with it: what it still writes, it writes into a buffer that nothing reads any more.
type opened struct {
	file Handle
	r    *reading
	root int
}

func (o *opened) ReadAt(p []byte, at int64) (int, error) {
	if len(o.r.spare) < len(p) {
		o.r.spare = make([]byte, max(len(p), maxChunk))
	}
	into := o.r.spare[:len(p)]
	n, err := disk(o.r, o.root, func() (int, error) { return o.file.ReadAt(into, at) })
	return copy(p, into[:n]), err
}

func (o *opened) Stat() (fs.FileInfo, error) { return disk(o.r, o.root, o.file.Stat) }

// Close begins in every case, and once: where touch gives up before it has come to it, for
// the reading's end or for a call that does not come back, it goes beside whatever the disk
// is at, and nobody waits for it.
func (o *opened) Close() error {
	shut := sync.OnceValue(o.file.Close)
	_, err := disk(o.r, o.root, func() (struct{}, error) { return struct{}{}, shut() })
	if err != nil {
		go shut()
	}
	return err
}
