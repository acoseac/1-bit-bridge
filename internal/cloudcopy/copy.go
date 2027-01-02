package cloudcopy

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"time"
)

// What a press on the copy is refused with, beside what one on a plan is.
var (
	// ErrCopying: one copy is made at a time, and no plan while it is.
	ErrCopying = errors.New("cloudcopy: a copy is under way")
	// ErrNoRoom: the plan found less room in the library than it needs.
	ErrNoRoom = errors.New("cloudcopy: the plan does not fit")
	// ErrNothingToCopy: the plan has nothing to send or to compare, or nothing more.
	ErrNothingToCopy = errors.New("cloudcopy: nothing to copy")
	// ErrNotPaused: only a copy that is paused can be resumed.
	ErrNotPaused = errors.New("cloudcopy: no copy is paused")
	// ErrNoCopy: no copy is here, or another than the press or the list of files named.
	ErrNoCopy = errors.New("cloudcopy: no such copy")
)

const (
	patience = 24 * time.Hour // without a step forward, before a copy that waits is paused
	askFirst = time.Minute    // the first wait before the library is asked whether it has stored a file
)

// copyHead is the copy of one plan, but for its files. One that was shown is
// replaced, never changed.
type copyHead struct {
	plan    *planHead      // whose files it copies
	batch   []int64        // the files under way, by their ids; nil for none
	record  *SessionRecord // how far these are, as Send saved it; nil with batch alone
	trouble string         // what is behind Reason, for the log

	State    string            `json:"state"`
	Reason   string            `json:"reason,omitempty"`
	Folder   string            `json:"folder,omitempty"` // the one that Reason is about
	Kind     Kind              `json:"kind,omitempty"`   // of the library's answer behind Reason, and Cause its code
	Cause    string            `json:"cause,omitempty"`
	Short    int64             `json:"short,omitempty"` // the bytes that the library lacks room for
	Began    time.Time         `json:"began"`
	Moved    time.Time         `json:"moved"`
	Ended    time.Time         `json:"ended,omitzero"`
	Left     map[string]tally  `json:"left"` // the files that nothing became of yet, by their group in the plan
	Outcomes map[Outcome]tally `json:"outcomes"`
}

// over reports whether the copy has ended, for whatever reason.
func (h *copyHead) over() bool {
	return h.State == CopyFinished || h.State == CopyCancelled || h.State == CopyStopped
}

// in is h in state, for the reason that it has.
func (h copyHead) in(state string) *copyHead {
	h.State = state
	return &h
}

// as is h in state, for the reason why, nil for none.
func (h copyHead) as(state string, why *stopped) *copyHead {
	why = cmp.Or(why, &stopped{})
	h.State, h.Reason, h.Folder, h.Kind, h.Short = state, why.reason, why.folder, why.kind, why.short
	h.Cause, h.trouble = "", ""
	if why.cause != nil {
		h.trouble = why.Error()
	}
	if why.kind != "" {
		h.Cause = h.trouble
	}
	return &h
}

// stops is h once its sign-in is over, for reason and at the time at: a copy that has ended
// stays as it is, and where there is none there is none.
func (h *copyHead) stops(reason string, at time.Time) *copyHead {
	if h == nil || h.over() {
		return h
	}
	h = h.as(CopyStopped, &stopped{reason: reason})
	h.Ended = at
	return h
}

// CopyName is what a press on a copy calls it: by what CopyStatus says of it. Its plan
// alone does not name it, since a copy that was cancelled can be begun again with the same
// one. It is the same through a pause, a resume and a restart of the bridge.
type CopyName struct {
	Plan  string    `json:"plan"`      // CopyStatus.PlanID
	Began time.Time `json:"startedAt"` // CopyStatus.StartedAt
}

// StartCopy begins the copy of the plan called id: the one that is ready, holds and
// was looked at. Nothing but this press ever has a file sent, and no file that is
// not in that plan's groups GroupToSend and GroupThere is touched by it.
func (j *Job) StartCopy(ctx context.Context, by Caller, here Here, id string) error {
	if err := j.allows(by); err != nil {
		return err
	}
	epoch, unread := here.Store.BackupEpoch(ctx)
	roots := here.Resolver.Roots()
	return j.pressCopy(ctx, by, here, func(p *planner) (*copyHead, error) {
		if err := cmp.Or(unread, j.mayPlan(by)); err != nil {
			return nil, err
		}
		lib, _ := j.library()
		plan, now := p.ready, j.clock.now().UTC()
		switch {
		case plan == nil || plan.ID != id || plan.stale(lib, roots, epoch) != "":
			return nil, ErrNoPlan
		case plan.room().ShortBytes != nil:
			return nil, ErrNoRoom
		}
		h := &copyHead{plan: plan, State: CopyRunning, Began: now, Moved: now, Outcomes: map[Outcome]tally{},
			Left: map[string]tally{GroupToSend: plan.Groups[GroupToSend], GroupThere: plan.Groups[GroupThere]}}
		again := int64(0)
		if before := p.copy; before != nil && before.plan.ID == id {
			h.Left, h.Outcomes = before.Left, before.Outcomes
			again = h.Outcomes[OutcomeReceived].Count
			if before.State == CopyCancelled { // and may owe these their later try
				again += h.Outcomes[OutcomeUnreadable].Count + h.Outcomes[OutcomeUnknown].Count
			}
			// Two that begin at one reading of the clock have two names all the same.
			if d := now.Sub(before.Began); d >= 0 && d < time.Microsecond {
				h.Began = before.Began.Add(-time.Nanosecond)
			}
		}
		if h.left().Count+again == 0 {
			return nil, ErrNothingToCopy
		}
		return h, nil
	})
}

func (h *copyHead) left() tally { return h.Left[GroupToSend].and(h.Left[GroupThere]) }

// PauseCopy has the copy stop where it is until somebody resumes it. One that is
// not under way stays as it is. A second press on a pause that is not on the disk yet
// tries that again at once.
func (j *Job) PauseCopy(ctx context.Context, by Caller, of CopyName) error {
	return j.pressOn(ctx, by, Here{}, of, func(h *copyHead) (*copyHead, error) {
		switch h.State {
		case CopyRunning, CopyWaiting:
			return h.as(CopyPausing, nil), nil
		case CopyPausing:
			return h.in(CopyPausing), nil
		}
		return nil, nil
	})
}

// ResumeCopy has a copy go on that is paused, or is being paused, for whatever reason.
func (j *Job) ResumeCopy(ctx context.Context, by Caller, here Here, of CopyName) error {
	return j.pressOn(ctx, by, here, of, func(h *copyHead) (*copyHead, error) {
		if h.State == CopyPaused || h.State == CopyPausing {
			return h.as(CopyRunning, nil), nil
		}
		return nil, ErrNotPaused
	})
}

// CancelCopy ends the copy, where it is under way or paused. What was copied stays
// in the library. A second press on a cancel that is not on the disk yet tries that
// again at once.
func (j *Job) CancelCopy(ctx context.Context, by Caller, of CopyName) error {
	return j.pressOn(ctx, by, Here{}, of, func(h *copyHead) (*copyHead, error) {
		if !h.over() {
			return h.as(CopyCancelling, nil), nil
		}
		return nil, nil
	})
}

// pressOn is pressCopy for the copy called of, and refuses a press that any other one would
// take for its own: whoever pressed can have last looked before somebody else cancelled that
// copy and began the next.
func (j *Job) pressOn(ctx context.Context, by Caller, here Here, of CopyName, change func(*copyHead) (*copyHead, error)) error {
	return j.pressCopy(ctx, by, here, func(p *planner) (*copyHead, error) {
		if h := p.copy; h == nil || h.plan.ID != of.Plan || !h.Began.Equal(of.Began) || !j.shows(by, h.plan.Grant) {
			return nil, ErrNoCopy
		}
		return change(p.copy)
	})
}

// pressCopy has change answer what a press makes of the copy, nil for nothing, and
// the goroutine go by that. It comes back once the disk has it, or after a moment,
// and the status then says how far it is, to whoever may still read it.
func (j *Job) pressCopy(ctx context.Context, by Caller, here Here, change func(*planner) (*copyHead, error)) error {
	written, most, err := j.changeCopy(by, here, change)
	if written == nil {
		return err
	}
	j.await(ctx, written, most)
	j.back()
	return j.allows(by)
}

func (j *Job) changeCopy(by Caller, here Here, change func(*planner) (*copyHead, error)) (written <-chan struct{}, most time.Duration, err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.may(by); err != nil {
		return nil, 0, err
	}
	p := j.plans
	h, err := change(p)
	if h == nil {
		return nil, 0, err
	}
	p.goBy(here, h)
	return p.written, p.seams.press, nil
}

// Ready hands over what a copy needs of this bridge that was under way when the
// bridge stopped, and has it go on. One that was paused stays so, and where there is
// none, nobody is asked anything. A nil Job has none.
func (j *Job) Ready(here Here) {
	if j == nil || j.broken != "" {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if p := j.plans; p.resumes {
		p.goBy(here, p.copy)
	}
}

// goBy makes h the copy and has the goroutine go by it, for a caller that holds mu. Before
// anything of it goes to the library, the pairing of the phone it is for is looked at: a
// pause and a cancel alone need no look.
func (p *planner) goBy(here Here, h *copyHead) {
	p.pressed()
	p.copy = h
	c := &copying{task: p.task(here, *h.plan), to: h}
	c.again, c.hold, p.order = c.patient, c.held, c.run
	if h.State != CopyPausing && h.State != CopyCancelling {
		p.j.doubt()
	}
}

// copying is what the goroutine is at for one press on the copy.
type copying struct {
	task
	to *copyHead // what the press made of the copy

	since   time.Time     // the first wait since the last step forward, zero for none
	backoff time.Duration // the last wait for which the library named no time
	every   time.Duration // the wait between two askings whether files are stored by now (follow)
	due     time.Time     // and when the next of these is
	follows bool          // one is under way
	briefly bool          // what is asked now is not to be waited for

	part, spare []byte // what is read of a file: by the job for a digest, and in a call to the disk
}

func (c *copying) now() time.Time { return c.j.clock.now() }

// run writes down what the press made of the copy and, where it is to go on, copies
// until it has ended or the next press comes. The last word about the copy before comes
// first, and no press ends that: so it is asked after it whether one has come meanwhile.
// That one has this one's place then. Nothing more is written, asked or waited for here,
// and where that word is still to be said, the next run of a copy says it.
func (c *copying) run(ctx context.Context) {
	c.leave(ctx)
	newest := false
	c.settle(c.press, func() { newest = true })
	if !newest {
		return
	}
	if c.take(ctx) {
		c.end(ctx, c.work(ctx))
	}
	c.leave(ctx)
}

// take writes down what the press made of the copy, with what the goroutine knows of
// its files, and answers whether it goes on. Where the disk does not take that it is to,
// it is paused, or stays so for the reason that the disk has. A pause and a cancel hold all
// the same, and are written as soon as that is possible; the status says so until then.
func (c *copying) take(ctx context.Context) bool {
	if c.to.over() || ctx.Err() != nil { // leave alone had something to do, or another press came
		return false
	}
	next := *c.to
	if own := c.own; own != nil && own.plan.ID == next.plan.ID {
		next.batch, next.record, next.Left, next.Outcomes = own.batch, own.record, own.Left, own.Outcomes
		if own.Moved.After(next.Moved) {
			next.Moved = own.Moved
		}
	}
	switch next.State {
	case CopyCancelling:
		next.State, next.Ended = CopyCancelled, c.now().UTC()
	case CopyPausing:
		next.State = CopyPaused
	}
	err := c.become(ctx, &next, nil)
	switch was := c.onDisk; {
	case err == nil:
	case next.State != CopyRunning:
		c.insist(ctx, &next, err)
	case was != nil && was.State == CopyPaused && was.plan.ID == next.plan.ID:
		logger.Warn("cloud copy: a resume is not on the disk, and the copy stays paused", "file", PlanFileName, "cause", because(err).Error())
		c.be(was)
	default:
		c.pauses(ctx, next.as(CopyPaused, because(err)))
	}
	return err == nil && next.State == CopyRunning
}

// pauses makes h the copy, which is paused. It is called so once the disk has it: a restart
// before that would have it go on.
func (c *copying) pauses(ctx context.Context, h *copyHead) {
	c.be(h.in(CopyPausing))
	if err := c.become(ctx, h, nil); err != nil {
		c.insist(ctx, h, err)
	}
}

// insist writes h down, which the disk did not take for err, as soon as that is possible or
// until the next press, and shows it only then.
func (c *copying) insist(ctx context.Context, h *copyHead, err error) {
	what := "pause"
	if h.over() {
		what = "cancel"
	}
	logger.Warn("cloud copy: a "+what+" is not on the disk yet", "file", PlanFileName, "cause", because(err).Error())
	for wait := longer(0); c.wait(ctx, wait) == nil && c.become(ctx, h, nil) != nil; {
		wait = longer(wait)
	}
}

// become writes down that h is the copy now, with what became of files, and shows it.
// No press ends the write: what it says has happened.
func (c *copying) become(ctx context.Context, h *copyHead, files []file) error {
	if err := c.keep(context.WithoutCancel(ctx), h, files); err != nil {
		return &stopped{reason: reasonOwnFiles, cause: err}
	}
	c.be(h)
	return nil
}

func (c *copying) keep(ctx context.Context, h *copyHead, files []file) error {
	err := c.seams.keep(func() error { return c.db.keep(ctx, h, files) })
	if err == nil {
		c.onDisk = h
	}
	return err
}

// be makes h the copy as far as this run goes. Unless a press came since, it shows that,
// answers whoever made the last one, and logs what is new to whoever looks: a return to
// work after a wait is, once there was a step forward, and a pause once the disk has it.
func (c *copying) be(h *copyHead) {
	c.own = h
	shown, at := false, h.State+" "+h.Reason
	c.settle(c.press, func() {
		c.copy, c.leaving, shown = h, h.over() && h.batch != nil, true
		c.tell()
	})
	if !shown || at == c.logged || h.State == CopyPausing || h.State == CopyRunning && !c.since.IsZero() {
		return
	}
	c.logged = at
	log := logger.Info
	if h.State == CopyStopped || h.State == CopyPaused && h.Reason != "" {
		log = logger.Warn
	}
	log("cloud copy: "+h.words().is, "state", h.State, "reason", h.Reason, "kind", h.Kind, "cause", h.trouble)
}

// final reports whether s is that the plan does not hold any more, which no resume changes.
func (s *stopped) final() bool {
	return slices.Contains([]string{reasonOtherFolders, reasonRestored, reasonOtherSignIn}, s.reason)
}

// end is what the copy comes to by itself. A press has made another of it, and a
// stop of the bridge changes nothing.
func (c *copying) end(ctx context.Context, err error) {
	if ctx.Err() != nil {
		return
	}
	next := c.own.as(CopyFinished, nil)
	if err != nil {
		why, state := because(err), CopyPaused
		if why.final() {
			state = CopyStopped
		}
		next = c.own.as(state, why)
	}
	if !next.over() {
		c.pauses(ctx, next)
		return
	}
	next.Ended = c.now().UTC()
	if err := c.become(ctx, next, nil); err != nil {
		c.pauses(ctx, c.own.as(CopyPaused, because(err)))
	}
}

// leave is the last word about a copy that has ended with files under way: their
// record goes first, which nothing goes by any more, and then their session in the
// library, by one request. Where only the session's mark is known nothing is asked,
// and the library ends the session itself. A press lets that one request be, a
// sign-out does not. All of it waits until the phone that the copy was for is known to be
// paired, and until then the record stays.
func (c *copying) leave(ctx context.Context) {
	h := c.own
	if h == nil || !h.over() || h.batch == nil {
		return
	}
	c.settle(c.press, func() { c.leaving = true })
	defer func() {
		c.j.mu.Lock()
		defer c.j.mu.Unlock()
		c.leaving = false
	}()
	bare := *h
	bare.batch, bare.record = nil, nil
	if c.j.stillPaired(ctx, nil) != nil || c.keep(ctx, &bare, nil) != nil {
		return // the next start of a copy, or of the bridge, does it
	}
	c.own = &bare
	if h.record == nil || h.record.Session == "" {
		return
	}
	if err := farewell(ctx, c.current, *h.record, c.seams); about(err).Cause == wireUnauthorized {
		c.j.refused(Library{Grant: h.record.SignIn})
	}
}

// current answers the library, its token and the sign-in, for as long as they are
// what the plan was made for.
func (c *copying) current() (Library, string, bool) {
	lib, ok := c.j.Library()
	return lib, lib.Grant, ok && lib.URL == c.head.Library && lib.Grant == c.head.Grant
}

// held is a copy's hold. While nobody can read the pairings the status says that the copy waits,
// and why, and that time counts for no day without a step forward, since it is not the library
// that it waits for. However long it has waited and whatever for, it goes on where it was only
// if its plan still holds: in the middle of a batch nothing else asks for that, and somebody may
// have taken the library folder out of the bridge meanwhile. Without a wait it does not ask.
func (c *copying) held(ctx context.Context) error {
	was, waited, from := c.own, false, time.Time{}
	err := c.j.stillPaired(ctx, func(blind bool) {
		waited = true
		if blind && from.IsZero() {
			from = c.now()
			c.be(was.as(CopyWaiting, &stopped{reason: reasonPairings}))
		}
	})
	if !waited || err != nil {
		return err
	}
	if !from.IsZero() {
		if !c.since.IsZero() {
			c.since = c.since.Add(c.now().Sub(from))
		}
		c.be(was)
	}
	return c.holds(ctx)
}

// work copies batch by batch until nothing is left. A file that the library has
// received and not stored yet is left: it is asked about between the batches, and
// waited for after the last.
func (c *copying) work(ctx context.Context) error {
	for {
		if err := cmp.Or(c.hold(ctx), c.holds(ctx)); err != nil {
			return err
		}
		waits := c.own.Outcomes[OutcomeReceived].Count > 0
		if waits && !c.now().Before(c.due) {
			if err := c.follow(ctx); err != nil {
				return err
			}
			waits = c.own.Outcomes[OutcomeReceived].Count > 0
		}
		files, err := c.batch(ctx)
		switch {
		case err != nil:
		case len(files) > 0:
			err = c.bring(ctx, files)
		case waits:
			err = c.later(ctx, c.due.Sub(c.now()), &stopped{reason: reasonStoring})
		default:
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// later waits for d, or where d is 0 for half as long again as the last time, and
// says meanwhile that the copy waits, and why. What the library has received is
// asked about in between. After a day without a step forward it answers why, which
// pauses the copy; and after any wait, that the plan does not hold any more, where
// it does not: somebody may have taken its library folder out of the bridge meanwhile.
func (c *copying) later(ctx context.Context, d time.Duration, why *stopped) error {
	if err := ctx.Err(); err != nil {
		return err // which ended the request, and no trouble of the library's
	}
	if c.briefly {
		return errNotNow
	}
	if d == 0 {
		c.backoff = longer(c.backoff)
		d = c.backoff
	}
	for end := c.now().Add(d); ; {
		now := c.now()
		if c.since.IsZero() {
			c.since = now
		}
		left := patience - now.Sub(c.since)
		switch {
		case !now.Before(end):
			return nil
		case left <= 0:
			return why
		}
		c.be(c.own.as(CopyWaiting, why))
		step := min(left, end.Sub(now))
		asks := !c.follows && c.own.Outcomes[OutcomeReceived].Count > 0 && c.due.Before(end)
		if asks {
			step = min(step, max(0, c.due.Sub(now)))
		}
		if err := c.wait(ctx, step); err != nil {
			return err
		}
		if err := c.holds(ctx); err != nil {
			return err
		}
		if asks { // also where the day is over before their time: the last word is theirs
			c.briefly = true
			err := c.follow(ctx)
			c.briefly = false
			if err != nil && !errors.Is(err, errNotNow) {
				return err
			}
		}
	}
}

// errNotNow: the library cannot now, and this asking is not to wait for it.
var errNotNow = errors.New("cloudcopy: not now")

// patient is a copy's again: nobody looks on, and it waits for as long as it takes.
func (c *copying) patient(ctx context.Context, a answer, _ string, _ int, d time.Duration) error {
	why := SessionError{Kind: KindNotReached, Cause: a.cause}
	if a.status != 0 { // the library's own refusal, whatever its code
		why = SessionError{Kind: KindNotAvailable, Cause: cmp.Or(a.code, "an unknown code")}
	}
	return c.later(ctx, d, waiting(why))
}

// waiting is why a copy waits after e, which passes by itself.
func waiting(e SessionError) *stopped {
	why := &stopped{reason: reasonNotNow, kind: e.Kind, cause: errors.New(e.Cause)}
	switch {
	case e.Cause == causeCertificate:
		why.reason = reasonCertificate
	case e.Kind == KindNotReached:
		why.reason = reasonUnreachable
	case e.Cause == wireNoRoot:
		why.reason = reasonLibraryAway
	case e.Cause == wireUnreadable:
		why.reason = reasonLibraryUnreadable
	}
	return why
}

// moved is a step forward: the library took more, or stored more.
func (c *copying) moved() {
	h := c.own.as(CopyRunning, nil)
	c.forward(h)
	c.be(h)
}

// forward notes a step forward in h: the next wait is a first one.
func (c *copying) forward(h *copyHead) { h.Moved, c.since, c.backoff = c.now().UTC(), time.Time{}, 0 }

// pace comes before each part of a file that is read or sent. The copy is at work
// then, and gives way for a moment to whoever listens.
func (c *copying) pace(ctx context.Context) {
	if c.own.State == CopyWaiting {
		c.be(c.own.as(CopyRunning, nil))
	}
	_ = c.giveWay(ctx, c.seams.pause)
}

// farewell ends the session that rec names in the library, by one request.
func farewell(ctx context.Context, library CurrentLibrary, rec SessionRecord, by seams) error {
	ctx, cancel := context.WithTimeout(ctx, by.leave)
	defer cancel()
	s := &session{batch: Batch{Library: library, limits: by.limits}, rec: rec, by: dialing(ctx, by.limits)}
	return s.askOnce(ctx, http.MethodDelete, s.path(""), nil, http.StatusNoContent, nil)
}
