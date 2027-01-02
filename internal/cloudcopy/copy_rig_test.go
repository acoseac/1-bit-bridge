package cloudcopy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// What the tests of a copy have beside a Home. The library is the real one of
// cloud_test.go; its requests go through the wire there, and through the hooks here.

// The steps of a copy at which a test can have something happen, or the bridge die:
// before and after each write of the copy, and before and after each request.
const (
	StepWrite   = "write"
	StepWritten = "written"
	StepAsk     = "ask"
	StepAsked   = "asked"
)

// Steps are all the kinds of them.
var Steps = []string{StepWrite, StepWritten, StepAsk, StepAsked}

// copies is what a Home's planner has otherwise than production's: it finds the
// library as Reach says, and tells of its steps.
func (h *Home) copies(s *seams) {
	by := h.Script.Trusting()
	if h.Reach != nil {
		h.Reach(by)
	}
	s.limits = limits{trust: by.TLSClientConfig, dial: by.DialContext,
		within: func(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
			h.step(StepAsk)
			ctx, cancel := context.WithTimeout(ctx, d)
			return ctx, func() { cancel(); h.step(StepAsked) }
		}}
	s.touch = func(root string) {
		if each := h.disks.Load(); each != nil {
			(*each)(root)
		}
	}
	s.handle = func(name string, open Handle) Handle {
		if each := h.opens.Load(); each != nil {
			return (*each)(name, open)
		}
		return open
	}
	s.keep = func(write func() error) error {
		h.step(StepWrite)
		if why := h.fails.Load(); why != nil {
			if err := (*why)(); err != nil {
				return err
			}
		}
		if err := write(); err != nil {
			return err
		}
		h.step(StepWritten)
		return nil
	}
}

// told tells of the requests that a task makes itself; the engine's are told of by
// its limits.
type told struct {
	by http.RoundTripper
	h  *Home
}

func (r told) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host != recordedHost {
		return r.by.RoundTrip(req)
	}
	r.h.step(StepAsk)
	res, err := r.by.RoundTrip(req)
	r.h.step(StepAsked)
	return res, err
}

func (h *Home) step(what string) {
	if each := h.steps.Load(); each != nil {
		(*each)(what)
	}
}

// On has each told of every step from now on, on the goroutine that copies; nil for
// nobody.
func (h *Home) On(each func(step string)) {
	if each == nil {
		h.steps.Store(nil)
		return
	}
	h.steps.Store(&each)
}

// Touches has each told of every call to the disk of a library folder from now on, before
// it is made and on the goroutine that makes it; nil for nobody.
func (h *Home) Touches(each func(root string)) {
	if each == nil {
		h.disks.Store(nil)
		return
	}
	h.disks.Store(&each)
}

// Opens has each answer, from now on, what the copy reads in place of each file of the music
// that it opens, by the file's name in the library and on the goroutine that copies; nil for
// the file itself.
func (h *Home) Opens(each func(name string, open Handle) Handle) {
	if each == nil {
		h.opens.Store(nil)
		return
	}
	h.opens.Store(&each)
}

// DiesAt has the bridge die at the n-th step from now on: the goroutine that copies
// ends where it stands, and nothing more of it is asked or written. died is closed
// then, and whoever waits for the answer to a press has none.
func (h *Home) DiesAt(n int) (died <-chan struct{}) {
	return h.DiesOnce(func(string) bool { n--; return n == 0 })
}

// DiesOnce is DiesAt for the first step that here answers true for. It is told each step
// until then, on the goroutine that copies.
func (h *Home) DiesOnce(here func(step string) bool) (died <-chan struct{}) {
	gone := make(chan struct{})
	h.came.Store(nil)
	h.On(func(step string) {
		if !here(step) {
			return
		}
		h.came.Store(&step)
		h.Job.mu.Lock()
		h.Job.plans.tell()
		h.Job.mu.Unlock()
		close(gone)
		runtime.Goexit()
	})
	return gone
}

// PressAt has do done at the n-th step from now on, on a goroutine of its own, and holds
// the one that copies at that step until in is true: the press is in then. The answer is
// closed once do has returned.
func (h *Home) PressAt(n int, do func(), in func() bool) (done <-chan struct{}) {
	over := make(chan struct{})
	h.came.Store(nil)
	h.On(func(step string) {
		if n--; n != 0 {
			return
		}
		h.came.Store(&step)
		go func() { defer close(over); do() }()
		for by := time.Now().Add(giveUp); !in(); time.Sleep(time.Millisecond) {
			if time.Now().After(by) {
				h.t.Error("the press does not come in")
				return
			}
		}
	})
	return over
}

// HoldsAt holds the goroutine that copies at the n-th step from now on, here closed once it is
// there, until goOn or the test's end.
func (h *Home) HoldsAt(n int) (here <-chan struct{}, goOn func()) {
	there, free := make(chan struct{}), make(chan struct{})
	goOn = sync.OnceFunc(func() { close(free) })
	h.t.Cleanup(goOn)
	h.came.Store(nil)
	h.On(func(step string) {
		if n--; n == 0 {
			h.came.Store(&step)
			close(there)
			<-free
		}
	})
	return there, goOn
}

// Came is the kind of step at which the copy came to what the last of DiesAt, DiesOnce,
// PressAt and HoldsAt had in store for it, "" where it has not.
func (h *Home) Came() string {
	if step := h.came.Load(); step != nil {
		return *step
	}
	return ""
}

// Again is a bridge's next start, after a stop or a death: it hands over what a copy
// that was under way needs, as serve does.
func (h *Home) Again() {
	h.t.Helper()
	h.Reopens()
	h.Job.Ready(h.Here())
}

// Reopens is Again without the last of it: a copy that was under way goes on with Job.Ready.
func (h *Home) Reopens() {
	h.t.Helper()
	h.On(nil)
	h.Start()
	h.Rests()
}

// Disk is what the disk has of a copy.
type Disk struct {
	State   string               // "" for no copy
	Session string               // the one under way that it knows by its id, "" for none
	Copied  map[string]time.Time // when each file that it calls copied was said to be, by the name in the library
	Twice   []string             // the files whose outcome is in the record of the batch under way and in their row
}

// Kept is what the disk has of the copy now, for any goroutine: between two steps of the
// one that copies, or while no bridge runs.
func (h *Home) Kept() (d Disk, err error) {
	ctx := context.Background()
	db, err := openPlans(ctx, h.Dir, false)
	if db == nil || err != nil {
		return d, err
	}
	defer db.close()
	heads, err := db.heads(ctx)
	if err != nil {
		return d, err
	}
	c, err := db.kept(ctx, heads)
	if c == nil || err != nil {
		return d, err
	}
	files, err := db.became(ctx, c.plan.id, OutcomeCopied, "", 0, 1<<20)
	d.State, d.Copied = c.State, map[string]time.Time{}
	for _, f := range files {
		d.Copied[f.name] = time.Unix(0, f.said).UTC()
	}
	if c.record != nil && err == nil {
		d.Session = c.record.Session
		files, err = db.these(ctx, c.plan.id, c.batch)
		for i, f := range c.record.Files {
			if f.Outcome == OutcomeCopied {
				d.Copied[f.Name] = f.At
			}
			if err == nil && f.Outcome != "" && files[i].outcome == f.Outcome && files[i].said == f.At.UnixNano() {
				d.Twice = append(d.Twice, f.Name)
			}
		}
	}
	return d, err
}

// OnDisk is the state that the disk has of the copy, "" for none; for any goroutine.
func (h *Home) OnDisk() (state string, err error) {
	ctx := context.Background()
	db, err := openPlans(ctx, h.Dir, false)
	if db == nil || err != nil {
		return "", err
	}
	defer db.close()
	heads, err := db.heads(ctx)
	if err != nil {
		return "", err
	}
	c, err := db.kept(ctx, heads)
	if c == nil || err != nil {
		return "", err
	}
	return c.State, nil
}

// Counts is how many files the database has of each plan, by what the plan is called, and
// under "" of plans that it has no more; for any goroutine.
func (h *Home) Counts() (map[string]int64, error) {
	ctx := context.Background()
	db, err := openPlans(ctx, h.Dir, false)
	if db == nil || err != nil {
		return nil, err
	}
	defer db.close()
	heads, err := db.heads(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]int64{}
	_, err = read(ctx, db, func(rows *sql.Rows) (_ struct{}, err error) {
		var plan, files int64
		err = rows.Scan(&plan, &files)
		name := ""
		for _, p := range heads {
			if p.id == plan {
				name = p.ID
			}
		}
		out[name] += files
		return struct{}{}, err
	}, `SELECT plan, COUNT(*) FROM files GROUP BY plan`)
	return out, err
}

// TidiesBeside has the bridge tidy up as it would with one more plan that is ready, of n
// files, and answers what that one is called. It is for a step of a copy, on the goroutine
// that copies.
func (h *Home) TidiesBeside(n int) (id string, err error) {
	p, ctx := h.Job.plans, context.Background()
	p.j.mu.Lock()
	next := *p.ready
	p.j.mu.Unlock()
	next.ID = "one more plan"
	var files []file
	for i := range n {
		files = append(files, file{disk: strconv.Itoa(i), name: strconv.Itoa(i), group: GroupToSend})
	}
	if err := p.db.begin(ctx, &next); err != nil {
		return "", err
	}
	if _, err := p.db.add(ctx, next.id, files); err != nil {
		return "", err
	}
	p.j.mu.Lock()
	p.last, p.ready = &next, &next
	p.j.mu.Unlock()
	p.tidy(ctx)
	return next.ID, nil
}

// Leaves waits until a copy that has ended has said its last word to the library.
func (h *Home) Leaves() {
	h.t.Helper()
	for by := time.Now().Add(giveUp); ; time.Sleep(time.Millisecond) {
		h.Job.mu.Lock()
		leaving := h.Job.plans.leaving
		h.Job.mu.Unlock()
		if !leaving {
			return
		}
		if time.Now().After(by) {
			h.t.Fatal("the last word to the library does not end")
		}
	}
}

// Idles waits until the goroutine that copies has done what it was last pressed for, and
// has tidied up after that: it waits for a press then.
func (h *Home) Idles() {
	h.t.Helper()
	for range 2 { // it tidies up after one thing to do and before the next
		done := make(chan struct{})
		for by, in := time.Now().Add(giveUp), false; !in; time.Sleep(time.Millisecond) {
			h.Job.mu.Lock()
			if p := h.Job.plans; p.order == nil {
				p.order, in = func(context.Context) { close(done) }, true
				select {
				case p.wake <- struct{}{}:
				default:
				}
			}
			h.Job.mu.Unlock()
			if time.Now().After(by) {
				h.t.Fatal("the bridge does not come to what it was pressed for")
			}
		}
		Within(h.t, done, "the end of what the bridge was pressed for")
	}
}

// Presses is how many presses on the plan and the copy there have been.
func (h *Home) Presses() uint64 {
	h.Job.mu.Lock()
	defer h.Job.mu.Unlock()
	return h.Job.plans.press
}

// TakenUp is whether the goroutine that copies is at what was pressed for last, or has done
// that, and not at what was pressed for before; for any goroutine.
func (h *Home) TakenUp() bool {
	h.Job.mu.Lock()
	defer h.Job.mu.Unlock()
	return h.Job.plans.order == nil
}

// Answered says from now on whether whoever presses on the copy next has been answered
// by what the disk has.
func (h *Home) Answered() (is func() bool) {
	h.Job.mu.Lock()
	defer h.Job.mu.Unlock()
	written := h.Job.plans.written
	return func() bool {
		select {
		case <-written:
			return true
		default:
			return false
		}
	}
}

// GoesOn is whether the next start of the bridge goes on with a copy that the disk has in
// state, with files under way or with none.
func (h *Home) GoesOn(state string, batch bool) bool {
	h.t.Helper()
	h.Stop()
	h.rewrites(func(ctx context.Context, db *planStore, plan *planHead) error {
		c := &copyHead{plan: plan, State: state, Began: h.Hands.Now(), Moved: h.Hands.Now(), Ended: h.Hands.Now(),
			Left: map[string]tally{GroupToSend: plan.Groups[GroupToSend]}, Outcomes: map[Outcome]tally{}}
		if batch {
			c.batch = []int64{1}
		}
		return db.keep(ctx, c, nil)
	})
	h.Start()
	h.Rests()
	before := h.Presses()
	h.Job.Ready(h.Here())
	defer h.Idles()
	return h.Presses() != before
}

// rewrites has do change the database of h, which has stopped, and tells it the last plan
// there.
func (h *Home) rewrites(do func(ctx context.Context, db *planStore, plan *planHead) error) {
	h.t.Helper()
	ctx := context.Background()
	db, err := openPlans(ctx, h.Dir, false)
	if err != nil || db == nil {
		h.t.Fatalf("the plan's database is not there: %v", err)
	}
	heads, err := db.heads(ctx)
	if err == nil && len(heads) > 0 {
		err = do(ctx, db, heads[len(heads)-1])
	}
	if err = errors.Join(err, db.close()); err != nil || len(heads) == 0 {
		h.t.Fatalf("the database with %d plans is not rewritten: %v", len(heads), err)
	}
}

// CopyOfNoPlan has the database of h, which has stopped, hold a copy whose plan it does not.
func (h *Home) CopyOfNoPlan() {
	h.t.Helper()
	h.rewrites(func(ctx context.Context, db *planStore, plan *planHead) error {
		return db.keep(ctx, &copyHead{plan: &planHead{id: plan.id + 7}, State: CopyPaused}, nil)
	})
}

// Fails has a write of the copy fail where why answers an error, nil for none from now
// on.
func (h *Home) Fails(why func() error) {
	if why == nil {
		h.fails.Store(nil)
		return
	}
	h.fails.Store(&why)
}

// Batches bounds each batch, from the next press on.
func (h *Home) Batches(files int, bytes int64) {
	h.seam(func(s *seams) { s.batch, s.bytes = files, bytes })
}

// Pressed bounds how long a press waits for the disk.
func (h *Home) Pressed(d time.Duration) { h.seam(func(s *seams) { s.press = d }) }

// Last bounds the last word about a session, from the next press on.
func (h *Home) Last(d time.Duration) { h.seam(func(s *seams) { s.leave = d }) }

// Begin presses for the copy of the plan that is ready.
func (h *Home) Begin() {
	h.t.Helper()
	if err := h.As(h.By).StartCopy(context.Background(), h.Here(), h.Status().ID); err != nil {
		h.t.Fatalf("the copy is refused: %v", err)
	}
}

// Name is what a press on the copy that is here calls it, and the name of none where none is.
func (h *Home) Name() (of CopyName) {
	if st := Heard(h.As(h.By).CopyStatus()); st.StartedAt != nil {
		of = CopyName{st.PlanID, *st.StartedAt}
	}
	return of
}

// Pause, Resume and Cancel press on the copy that is here.
func (h *Home) Pause(ctx context.Context) error { return h.As(h.By).PauseCopy(ctx, h.Name()) }
func (h *Home) Resume(ctx context.Context) error {
	return h.As(h.By).ResumeCopy(ctx, h.Here(), h.Name())
}
func (h *Home) Cancel(ctx context.Context) error { return h.As(h.By).CancelCopy(ctx, h.Name()) }

// Copy is what the console says of the copy now, or would.
func (h *Home) Copy() (st CopyStatus) {
	if h.Over != nil {
		h.Over("copy", &st)
		return st
	}
	return Heard(h.As(h.By).CopyStatus())
}

// CopyPage is a part of the files with one outcome in the copy of the plan called plan,
// as Copy is the state.
func (h *Home) CopyPage(plan string, outcome Outcome, after string) (p CopyPage, err error) {
	if h.Over != nil {
		h.Over("copy/files?plan="+url.QueryEscape(plan)+"&outcome="+url.QueryEscape(string(outcome))+"&after="+url.QueryEscape(after), &p)
		return p, nil
	}
	return h.As(h.By).CopyFiles(context.Background(), plan, outcome, after)
}

// Comes waits until the copy is in one of states, and answers what it says then. As long
// as the clock of the test moves on, so does the copy: a day of waits takes its time. One
// that has been at it for a month of that clock comes to none of them.
func (h *Home) Comes(states ...string) CopyStatus {
	h.t.Helper()
	began := h.Hands.Now()
	for by, last := time.Now().Add(giveUp), began; ; time.Sleep(time.Millisecond) {
		st := h.Copy()
		if slices.Contains(states, st.State) {
			return st
		}
		now := h.Hands.Now()
		if now.After(last) {
			by, last = time.Now().Add(giveUp), now
		}
		if time.Now().After(by) || now.Sub(began) > 30*24*time.Hour {
			h.t.Fatalf("the copy does not come to %v: %+v", states, st)
		}
	}
}

// Dies waits until the bridge has died, and ends what is left of it, or answers that the
// copy came to its end first.
func (h *Home) Dies(died <-chan struct{}) bool {
	h.t.Helper()
	for by := time.Now().Add(giveUp); ; {
		select {
		case <-died:
			h.Stop()
			return true
		case <-time.After(time.Millisecond):
		}
		if st := h.Copy(); st.EndedAt != nil {
			return false
		}
		if time.Now().After(by) {
			h.t.Fatalf("the bridge neither dies nor ends the copy: %+v", h.Copy())
		}
	}
}

// Fates are the files of a copy by what became of them, each by the name of its
// library folder and its path in it.
type Fates = map[Outcome][]string

// Fates reads what became of the files, page by page as the console gives them out,
// and holds that to the status st: every count and every sum, a stable order, a time
// and a digest where one belongs, and nothing said that is this bridge's alone.
func (h *Home) Fates(st CopyStatus) (Fates, map[string]CopyFile) {
	h.t.Helper()
	if len(st.Outcomes) != len(copyOutcomes) || st.Left == nil || st.NotPartOfIt == nil || st.Message == "" || st.Choice == nil {
		h.t.Fatalf("the status of a copy is %+v", st)
	}
	h.dated(st)
	var all tally
	out, files, said := Fates{}, map[string]CopyFile{}, []any{st}
	for _, o := range st.Outcomes {
		var sum tally
		for after, last := "", ""; ; {
			page, err := h.CopyPage(st.PlanID, o.Outcome, after)
			if err != nil || page.Plan != st.PlanID || page.Outcome != o.Outcome || len(page.Files) > pageOf || page.Next != "" && len(page.Files) != pageOf {
				h.t.Fatalf("a page of %s: %v, %d files, next %q", o.Outcome, err, len(page.Files), page.Next)
			}
			said = append(said, page)
			for _, f := range page.Files {
				sum = sum.and(tally{1, f.Bytes})
				if f.Path < last {
					h.t.Errorf("%s: %q comes after %q", o.Outcome, f.Path, last)
				}
				last = f.Path
				name := f.Source + "/" + f.Path
				if _, twice := files[name]; twice {
					h.t.Errorf("%s has two outcomes", name)
				}
				if f.At.IsZero() || f.At.After(*st.MovedAt) || (f.SHA256 != "") != (o.Outcome == OutcomeCopied || o.Outcome == OutcomeReceived) {
					h.t.Errorf("%s is %s at %v with the digest %q, and the copy last moved on at %v", name, o.Outcome, f.At, f.SHA256, st.MovedAt)
				}
				files[name], out[o.Outcome] = f, append(out[o.Outcome], name)
			}
			if after = page.Next; after == "" {
				break
			}
		}
		if sum != (tally{o.Count, o.Bytes}) || o.Message == "" {
			h.t.Errorf("%s are %+v, and the status says %+v", o.Outcome, sum, o)
		}
		all = all.and(sum)
	}
	h.Job.mu.Lock()
	groups := map[string]tally{}
	if c := h.Job.plans.copy; c != nil {
		groups = c.plan.Groups
	}
	h.Job.mu.Unlock()
	if want := groups[GroupToSend].and(groups[GroupThere]); all.and(tally{st.Left.Count, st.Left.Bytes}) != want {
		h.t.Errorf("%+v have an outcome and %+v are left, and the plan has %+v", all, *st.Left, want)
	}
	data, err := json.Marshal(said)
	if err != nil {
		h.t.Fatal(err)
	}
	for _, own := range []string{h.Music, h.Dir, RecordedGrant, RecordedURL, RecordedSecret, h.token()} {
		if strings.Contains(string(data), own) {
			h.t.Errorf("a copy says %q: %s", own, data)
		}
	}
	return out, files
}

// dated requires that the copy moved on after it began, and ended after that.
func (h *Home) dated(st CopyStatus) {
	h.t.Helper()
	if st.StartedAt == nil || st.MovedAt == nil || st.MovedAt.Before(*st.StartedAt) || st.EndedAt != nil && st.EndedAt.Before(*st.MovedAt) ||
		st.MovedAt.After(h.Hands.Now()) {
		h.t.Errorf("the copy began at %v, moved on at %v and ended at %v", st.StartedAt, st.MovedAt, st.EndedAt)
	}
}

// Files are the names of the first files with this outcome, for a test that wants no more
// than whether there are some.
func (h *Home) Files(outcome Outcome) (names []string) {
	h.t.Helper()
	page, err := h.CopyPage(h.Copy().PlanID, outcome, "")
	if err != nil {
		h.t.Fatal(err)
	}
	for _, f := range page.Files {
		names = append(names, f.Path)
	}
	return names
}

// token is what lets this bridge add music to its library now, which nothing says.
func (h *Home) token() string {
	if lib, ok := h.Job.Library(); ok {
		return lib.Token.Reveal()
	}
	return "no token"
}

// Finishes requires that the copy comes to its end, and that this became of its files.
func (h *Home) Finishes(want Fates) (CopyStatus, map[string]CopyFile) {
	h.t.Helper()
	st := h.Comes(CopyFinished, CopyPaused, CopyStopped, CopyCancelled, CopyNone)
	if st.State != CopyFinished || st.Reason != "" || st.EndedAt == nil || st.Left == nil || st.Left.Count != 0 {
		h.t.Fatalf("the copy is %s for %q, want finished: %+v", st.State, st.Reason, st)
	}
	got, files := h.Fates(st)
	if !reflect.DeepEqual(got, want) {
		h.t.Fatalf("the copy came to\n%v\nwant\n%v", got, want)
	}
	return st, files
}

// Pauses requires that the copy is paused for reason, about folder, in words that say
// so and name no place on this bridge's disks, and that the disk has it as paused.
func (h *Home) Pauses(reason, folder string) CopyStatus {
	h.t.Helper()
	st := h.ends(CopyPaused, reason, folder)
	if disk, err := h.OnDisk(); err != nil || disk != CopyPaused {
		h.t.Errorf("the copy is called paused, and the disk has it as %q (%v)", disk, err)
	}
	return st
}

// Pausing is Pauses for a copy that is being paused: the disk does not have that.
func (h *Home) Pausing(reason, folder string) CopyStatus {
	h.t.Helper()
	st := h.ends(CopyPausing, reason, folder)
	if disk, err := h.OnDisk(); err != nil || disk == CopyPaused || disk == CopyPausing {
		h.t.Errorf("the copy is called being paused, and the disk has it as %q (%v)", disk, err)
	}
	return st
}

func (h *Home) ends(state, reason, folder string) CopyStatus {
	h.t.Helper()
	st := h.Comes(state, CopyFinished, CopyPaused, CopyStopped, CopyCancelled, CopyNone)
	if st.State != state || st.Reason != reason || st.Folder != folder {
		h.t.Fatalf("the copy is %s for %q about %q, want %s for %q about %q: %+v", st.State, st.Reason, st.Folder, state, reason, folder, st)
	}
	if st.Next == "" || strings.Contains(st.Message, "%s") || !strings.Contains(st.Message, folder) || (st.EndedAt == nil) != (state == CopyPaused || state == CopyPausing) {
		h.t.Errorf("a copy that is %s says %+v", state, st)
	}
	h.dated(st)
	return st
}

// Stops is Pauses for a copy whose plan does not hold any more.
func (h *Home) Stops(reason string) CopyStatus { h.t.Helper(); return h.ends(CopyStopped, reason, "") }

// Grows makes the plan that is ready, whose files are all to be sent, one of n more, and has
// it be in the middle of its copy, paused: of the new files the first received were received
// and not stored yet, nothing became of the next left, and the rest were found there with the
// same size. They are numbered in their order, in folders of twelve, and lie on no disk.
func (h *Home) Grows(n, received, left int) {
	h.t.Helper()
	h.Stop()
	h.rewrites(func(ctx context.Context, db *planStore, plan *planHead) error {
		if _, err := db.db.ExecContext(ctx, `
			WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM n WHERE i+1 < ?1)
			INSERT INTO files (plan, root, disk, name, fold, size, mtime, grp, song, outcome, digest, said, tries)
			SELECT ?2, 0, ?3 || i, name, lower(name), 7, 0, ?4, '', outcome,
				CASE outcome WHEN ?5 THEN hex(zeroblob(32)) ELSE '' END, CASE outcome WHEN '' THEN 0 ELSE ?7 END, outcome <> '' FROM (
					SELECT i, printf('An Artist %05d/%06d - A song with a name.flac', i / 12, i) AS name,
						CASE WHEN i < ?8 THEN ?5 WHEN i < ?8 + ?9 THEN '' ELSE ?6 END AS outcome FROM n)`,
			n, plan.id, h.Roots[0]+"/none/", GroupToSend, OutcomeReceived, OutcomeSameSize, h.Hands.Now().UnixNano(), received, left); err != nil {
			return err
		}
		of := func(count int) tally { return tally{int64(count), 7 * int64(count)} }
		before := plan.Groups[GroupToSend]
		plan.Groups[GroupToSend] = before.and(of(n))
		return errors.Join(db.finish(ctx, plan, nil), db.keep(ctx, &copyHead{plan: plan, State: CopyPaused, Began: h.Hands.Now(), Moved: h.Hands.Now(),
			Left:     map[string]tally{GroupToSend: before.and(of(left))},
			Outcomes: map[Outcome]tally{OutcomeReceived: of(received), OutcomeSameSize: of(n - received - left)}}, nil))
	})
	h.Again()
}
