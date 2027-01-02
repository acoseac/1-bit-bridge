package cloudcopy

import (
	"context"
	"crypto/rand"
	"errors"
	"io/fs"
	"path/filepath"
	"time"

	bridgefs "github.com/acoseac/1-bit-bridge/internal/fs"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// What a press on a plan is refused with; the PlanStatus beside it says the rest.
var (
	// ErrNotSignedIn: a plan is made for the library of a sign-in.
	ErrNotSignedIn = errors.New("cloudcopy: not signed in")
	// ErrPlanning: one plan is made at a time.
	ErrPlanning = errors.New("cloudcopy: a plan is being made")
	// ErrNoPlan: no plan is here that holds, or another than the one that was named.
	ErrNoPlan = errors.New("cloudcopy: no such plan")
	// ErrNoGroup: a plan has no such group, or a page of it no such place, or no
	// plan was named.
	ErrNoGroup = errors.New("cloudcopy: no such group, or no such place in it")
)

// Here is what a plan reads of this bridge: its index, its scanner's rules, its
// library folders, and how many streams are under way, nil where nobody counts.
type Here struct {
	Store    *manifest.Store
	Scanner  *manifest.Scanner
	Resolver *bridgefs.Resolver
	Playing  func() int64
}

// The kinds of a Choice.
const (
	ChoiceSources   = "sources" // library folders, whole
	ChoiceAlbums    = "albums"
	ChoicePlaylists = "playlists"
	ChoiceMixes     = "mixes"
)

// Choice is what a plan is made of, looked up by the console at the press.
type Choice struct {
	Kind  string
	IDs   []string           // as they were asked for: a source by its folder's name
	Names []string           // in words
	From  *bridgefs.Resolver // the library folders as they were before the rest was looked up (Resolver.Snapshot)

	// Of any kind but ChoiceSources, whose folders the plan lists itself.
	Songs     []string          // the songs' library paths
	Folders   []string          // the library folders whose pictures and PDFs all go along
	Elsewhere map[string]string // what each entry of another device is called, by what tells it from the others
}

// planHead is a plan but for its files. It holds for one library, one sign-in,
// the library folders of the press and one epoch of the index (stale).
type planHead struct {
	id      int64            // the row's, whose files are the plan's; a later database gives it again
	ID      string           `json:"id"` // random, and no other plan's: what it is called outside
	State   string           `json:"state"`
	Reason  string           `json:"reason,omitempty"`
	Folder  string           `json:"folder,omitempty"` // the one that Reason is about
	Made    time.Time        `json:"made"`
	Kind    string           `json:"kind"`
	IDs     []string         `json:"ids"`
	Names   []string         `json:"names"`
	Library string           `json:"library"`
	Grant   string           `json:"grant"`
	Epoch   string           `json:"epoch"`
	Roots   []planRoot       `json:"roots"`
	Passed  int              `json:"passed"` // folders that the library's scan passes over
	Copies  int              `json:"copies"` // the bridge's own converted copies
	Groups  map[string]tally `json:"groups"`
	Room    *int64           `json:"room"` // null where the library does not say
}

// planRoot is a library folder and the name it goes by.
type planRoot struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// planner makes the plans of a Job and copies what one says, one thing at a time, on
// a goroutine of its own that alone writes the database, asks the library and has the
// music's disks asked. A press changes the state in memory, ends what the goroutine is
// at and wakes it, as the sign-in's does.
type planner struct {
	j    *Job
	wake chan struct{}

	// Its goroutine's own.
	busy   map[string]chan struct{} // the disk calls under way, by library folder
	own    *copyHead                // the copy as the disk has it, but for a wait and a failed write; nil for none
	onDisk *copyHead                // the copy of the last write that went through: until a new one's first has, the copy before it
	logged string                   // the state of the copy that the log has

	// Under the Job's mu.
	seams  seams
	db     *planStore            // written by the goroutine alone; nil for none
	last   *planHead             // the newest attempt, nil for none; replaced, never changed
	ready  *planHead             // the newest that became ready
	order  func(context.Context) // what a press asks for that the goroutine has not come to
	press  uint64                // counts the presses: what belongs to an earlier one changes nothing
	cancel context.CancelFunc
	drop   bool  // the sign-in is over, and the database goes
	files  int64 // how many the plan that is being made has found
	asked  int64 // and how many of them the library has answered for

	copy    *copyHead     // the last copy, as it is shown; nil for none
	written chan struct{} // closed, and replaced, once the disk has the last press on the copy, or will not
	resumes bool          // the copy was under way when the bridge stopped, and waits for Ready
	leaving bool          // the copy's last word to the library is under way (copying.leave)
}

// seams are what tests change of a planner.
type seams struct {
	walk   func(string, fs.WalkDirFunc) error
	search func()                                // comes before the look for the songs that no listing held
	touch  func(root string)                     // comes before each call to the disk of a library folder, on the goroutine that makes it
	look   time.Duration                         // the longest a disk of the music is waited for
	listen time.Duration                         // from one look whether somebody listens to the next
	yield  time.Duration                         // the longest wait for whoever does, before a folder or a request
	pause  time.Duration                         // and before a part of a file
	press  time.Duration                         // how long a press on the copy waits for the disk to have it
	leave  time.Duration                         // the longest that the last word about a session takes
	batch  int                                   // the most files of one batch
	bytes  int64                                 // and its most bytes, but for one file that is larger
	limits limits                                // the engine's
	keep   func(write func() error) error        // writes the copy down
	handle func(name string, open Handle) Handle // what the copy reads in place of a file of the music that it has open
	back   func()                                // comes where a call of the Job takes mu again (Job.back)
}

// newPlanner reads the plan that j's data directory holds, and the copy. A plan that
// was being made when the bridge stopped is none, and all of it goes where the sign-in
// is over.
func newPlanner(ctx context.Context, j *Job) *planner {
	p := &planner{j: j, wake: make(chan struct{}, 1), busy: map[string]chan struct{}{}, cancel: func() {}, written: make(chan struct{}),
		seams: seams{walk: fsutil.WalkConfigured, search: func() {}, touch: func(string) {}, look: 2 * time.Minute, listen: 2 * time.Second,
			yield: 30 * time.Second, pause: 5 * time.Second, press: 5 * time.Second, leave: 30 * time.Second, batch: 100, bytes: 2 << 30,
			keep: func(write func() error) error { return write() }, handle: func(_ string, open Handle) Handle { return open }, back: func() {}}}
	lib, ok := j.library()
	if !ok {
		p.drop = true
		return p
	}
	db, err := openPlans(ctx, j.dir, false)
	if err == nil && db == nil {
		return p
	}
	var heads []*planHead
	if err == nil {
		if heads, err = db.heads(ctx); err == nil {
			p.own, err = db.kept(ctx, heads)
		}
		if err != nil {
			_ = db.close()
		}
	}
	if err != nil {
		if ctx.Err() == nil {
			logger.Warn("cloud copy: the plan cannot be read", "file", PlanFileName, "cause", fsutil.ErrorWithoutPath(err))
		}
		p.last = &planHead{State: PlanStopped, Reason: reasonOwnFiles, Grant: lib.Grant} // nobody can tell whose it was
		return p
	}
	p.db, p.copy, p.onDisk = db, p.own, p.own
	p.resumes = p.own != nil && (p.own.State == CopyRunning || p.own.over() && p.own.batch != nil)
	for _, h := range heads {
		switch h.State {
		case PlanReady:
			p.ready = h
		case PlanMaking:
			h.State, h.Reason = PlanStopped, reasonRestarted
		}
		p.last = h
	}
	return p
}

// run takes up each press until ctx ends. Nothing is dropped and nothing tidied away
// while it is open whether the phone that owns the sign-in is still paired.
func (p *planner) run(ctx context.Context) {
	defer func() {
		if p.db != nil {
			_ = p.db.close()
		}
	}()
	for ctx.Err() == nil {
		p.j.mu.Lock()
		drop := p.drop
		p.j.mu.Unlock()
		if drop && p.j.stillPaired(ctx, nil) != nil {
			return
		}
		work, cancel := context.WithCancel(ctx)
		p.j.mu.Lock()
		order, drop, db := p.order, p.drop, p.db
		p.order, p.drop, p.cancel = nil, false, cancel
		if drop {
			p.db = nil
		}
		p.j.mu.Unlock()
		if drop {
			p.own, p.onDisk = nil, nil
			p.remove(db)
		}
		if order != nil {
			order(work)
		} else {
			if p.j.stillPaired(work, nil) == nil {
				p.tidy(work)
			}
			select {
			case <-p.wake:
			case <-ctx.Done():
			}
		}
		cancel()
	}
}

// remove closes db, nil for none, and removes the database.
func (p *planner) remove(db *planStore) {
	if db != nil {
		_ = db.close()
	}
	if err := removePlans(p.j.dir); err != nil {
		logger.Warn("cloud copy: the plan of an earlier sign-in is still on the disk", "file", PlanFileName, "cause", fsutil.ErrorWithoutPath(err))
	}
}

// tidy removes what plans that are over have left in the database, in parts.
func (p *planner) tidy(ctx context.Context) {
	p.j.mu.Lock()
	db, last, ready, shown, kept := p.db, int64(0), int64(0), int64(0), int64(0)
	if p.last != nil {
		last = p.last.id
	}
	if p.ready != nil {
		ready = p.ready.id
	}
	if p.copy != nil {
		shown = p.copy.plan.id
	}
	p.j.mu.Unlock()
	if p.onDisk != nil {
		kept = p.onDisk.plan.id
	}
	for more := db != nil; more; {
		var err error
		if more, err = db.tidy(ctx, last, ready, shown, kept); err != nil && ctx.Err() == nil {
			logger.Warn("cloud copy: an earlier plan is still in the database", "file", PlanFileName, "cause", err)
		}
	}
}

// settle makes change, unless a press came after the one it belongs to.
func (p *planner) settle(press uint64, change func()) {
	p.j.mu.Lock()
	defer p.j.mu.Unlock()
	if press == p.press {
		change()
	}
}

// pressed ends what the goroutine is at and wakes it, for a caller that holds mu. A
// copy's last word to the library is let finish: nothing makes it a second time.
func (p *planner) pressed() {
	p.press++
	p.resumes = false
	if !p.leaving {
		p.cancel()
	}
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// tell answers whoever pressed on the copy, for a caller that holds mu.
func (p *planner) tell() {
	close(p.written)
	p.written = make(chan struct{})
}

// forget drops every plan and the copy, whose sign-in is over, for a caller that holds
// mu.
func (p *planner) forget() {
	p.last, p.ready, p.copy, p.order, p.drop, p.leaving = nil, nil, nil, nil, true, false
	p.pressed()
	p.tell()
}

// MayPlan is nil where Plan would begin a plan for by now.
func (j *Job) MayPlan(by Caller) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.mayPlan(by)
}

func (j *Job) mayPlan(by Caller) error {
	if err := j.may(by); err != nil {
		return err
	}
	if _, ok := j.library(); !ok {
		return ErrNotSignedIn
	}
	if last := j.plans.last; last != nil && last.State == PlanMaking {
		return ErrPlanning
	}
	if h := j.plans.copy; h != nil && !h.over() && j.shows(by, h.plan.Grant) { // whose list the plan is
		return ErrCopying
	}
	return nil
}

// Plan begins a plan of choice. The one before it stays until this one is ready.
func (j *Job) Plan(by Caller, here Here, choice Choice) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.mayPlan(by); err != nil {
		return err
	}
	lib, _ := j.library()
	p, now := j.plans, j.clock.now().UTC()
	p.pressed()
	p.copy = p.copy.stops(reasonOtherSignIn, now) // one that mayPlan has passed over, which an earlier sign-in left
	p.last = &planHead{ID: rand.Text(), State: PlanMaking, Made: now, Kind: choice.Kind, IDs: choice.IDs, Names: choice.Names,
		Library: lib.URL, Grant: lib.Grant}
	p.files, p.asked = 0, 0
	m := &making{task: p.task(here, *p.last), choice: choice, copied: p.copy}
	m.again, p.order = m.fewTimes, m.make
	j.doubt()
	return nil
}

// CancelPlan ends the making of the plan called id, and refuses where another is the newest:
// whoever pressed can have last looked before somebody else began that one. One that is not
// being made stays as it is.
func (j *Job) CancelPlan(by Caller, id string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.may(by); err != nil {
		return err
	}
	p := j.plans
	if p.last == nil || p.last.ID != id || !j.shows(by, p.last.Grant) {
		return ErrNoPlan
	}
	if p.last.State == PlanMaking {
		over := *p.last
		over.State = PlanCancelled
		p.last, p.order = &over, nil
		p.pressed()
	}
	return nil
}

// refused takes the word that the permission l is over, the library's or the account
// service's (stands): the sign-in ends as after a sign-out, the account service
// confirms it, and the plan and the copy, where there are any, have stopped for that
// reason.
func (j *Job) refused(l Library) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if now, ok := j.library(); !ok || now.Grant != l.Grant {
		return // a sign-out, or another sign-in, came first
	}
	last, copied := j.plans.last, j.plans.copy.stops(reasonOver, j.clock.now().UTC())
	if last != nil {
		over := *last
		over.State, over.Reason = PlanStopped, reasonOver
		last = &over
	}
	j.pressed(j.rec.ending(reasonOver), false)
	j.plans.last, j.plans.copy = last, copied
}

// stopped is why a plan cannot be made, or a copy does not go on: a reason of
// stopWords or copyReasons, and the folder it is about, as the library names it.
type stopped struct {
	reason, folder string
	kind           Kind  // of the library's answer behind it, whose code is the cause; "" for none
	short          int64 // the bytes that the library lacks room for
	cause          error
}

func (s *stopped) Error() string {
	if s.cause == nil {
		return s.reason
	}
	return fsutil.ErrorWithoutPath(s.cause)
}

func stop(reason string) error { return &stopped{reason: reason} }

// because is why err ended a task: this bridge's own files, where it says nothing else.
func because(err error) *stopped {
	why := &stopped{reason: reasonOwnFiles, cause: err}
	errors.As(err, &why)
	return why
}

// task is what the goroutine is at for one press, with what every such thing needs
// of this bridge and of the library: a look at a library folder, a question to the
// library, a wait.
type task struct {
	*planner
	seams  seams
	press  uint64
	here   Here
	head   planHead            // the plan
	before map[int]fs.FileInfo // what each library folder was at the first look
	halves int                 // the requests made to find what the library cannot read
	// hold comes before each request to the library and before music is opened: it waits
	// until the phone whose sign-in this is for is known to be paired (Job.stillPaired), or
	// answers that ctx has ended. A copy's answers too that its plan stopped holding while it
	// waited (copying.held).
	hold func(ctx context.Context) error
	// again comes after the tried-th request in a row that a is no answer to, for
	// the reason why. It waits, d where the task has nothing better to do, or
	// answers what ends the task.
	again func(ctx context.Context, a answer, why string, tried int, d time.Duration) error
}

// task is for a press just made, about the plan h, for a caller that holds mu.
func (p *planner) task(here Here, h planHead) task {
	return task{planner: p, seams: p.seams, press: p.press, here: here, head: h, before: map[int]fs.FileInfo{},
		hold: func(ctx context.Context) error { return p.j.stillPaired(ctx, nil) }}
}

// making is one plan while it is made.
type making struct {
	task
	choice Choice
	max    int64     // the largest file that the library takes
	copied *copyHead // the last copy, which has ended with the press at the latest; nil for none
}

// make makes the plan. It is on the disk before it is shown as ready, and takes
// the place of the one before only then. One that was cancelled, or that the
// bridge's stop ended, writes no more: its head on the disk says that it was
// being made.
func (m *making) make(ctx context.Context) {
	err := m.run(ctx)
	h, files := m.head, int64(0)
	h.State = PlanReady
	if err != nil {
		why := because(err)
		h.State, h.Reason, h.Folder = PlanStopped, why.reason, why.folder
	}
	if h.id != 0 && ctx.Err() == nil {
		if failed := m.finish(ctx, &h); failed != nil && err == nil {
			h.State, h.Reason, err = PlanStopped, reasonOwnFiles, failed
		}
	}
	if ctx.Err() != nil {
		return
	}
	m.settle(m.press, func() {
		m.last, files = &h, m.files
		if h.State == PlanReady {
			m.ready = &h
		}
	})
	if err != nil {
		logger.Warn("cloud copy: the plan has stopped: "+h.words().is, "reason", h.Reason, "cause", fsutil.ErrorWithoutPath(err))
		return
	}
	logger.Info("cloud copy: the plan is ready", "files", files, "toSend", h.Groups[GroupToSend].Count, "bytes", h.Groups[GroupToSend].Bytes)
}

// finish writes down what became of the plan h. With one that is ready goes the end of a copy
// that the disk has as paused or under way, in the same step: an earlier sign-in left it, a
// press for a plan has stopped it (Plan), and the next start would find it as it was. The
// record of its last batch is left out, since nobody here can end another sign-in's session.
func (m *making) finish(ctx context.Context, h *planHead) error {
	if h.State != PlanReady || m.copied == nil || m.onDisk == nil || m.onDisk.over() {
		return m.db.finish(ctx, h, nil)
	}
	bare := *m.copied
	bare.batch, bare.record = nil, nil
	err := m.db.finish(ctx, h, &bare)
	if err == nil {
		m.own, m.onDisk = &bare, &bare
	}
	return err
}

func (m *making) run(ctx context.Context) (err error) {
	if m.head.Epoch, err = m.here.Store.BackupEpoch(ctx); err != nil {
		return err
	}
	for _, root := range m.choice.From.Roots() {
		m.head.Roots = append(m.head.Roots, planRoot{Name: filepath.Base(root), Path: filepath.Clean(root)})
	}
	if m.db == nil {
		db, err := openPlans(ctx, m.j.dir, true)
		if err != nil {
			return err
		}
		m.j.mu.Lock()
		m.db = db
		m.j.mu.Unlock()
	}
	if err := m.db.begin(ctx, &m.head); err != nil {
		return err
	}
	room, err := m.capacity(ctx)
	if err != nil {
		return err
	}
	m.max = room.MaxFileBytes
	if err := m.list(ctx); err != nil {
		return err
	}
	return m.compare(ctx)
}
