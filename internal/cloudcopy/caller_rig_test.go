package cloudcopy

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
)

// What the tests of callers and pairings have beside a Rig and a Home.

// Asker is a job as one caller has it.
type Asker struct {
	*Job
	By Caller
}

// ID is the id of by's pairing, "" for the console.
func (by Caller) ID() string { return string(by.phone) }

// As is the job of r as by has it.
func (r *Rig) As(by Caller) Asker { return Asker{r.Job, by} }

func (a Asker) Status() Status                             { return a.Job.Status(a.By) }
func (a Asker) SignIn(name string) (Status, error)         { return a.Job.SignIn(a.By, name) }
func (a Asker) Stands(ctx context.Context) (Status, error) { return a.Job.Stands(ctx, a.By) }
func (a Asker) MayPlan() error                             { return a.Job.MayPlan(a.By) }
func (a Asker) Plan(here Here, c Choice) error             { return a.Job.Plan(a.By, here, c) }
func (a Asker) CancelPlan(id string) error                 { return a.Job.CancelPlan(a.By, id) }
func (a Asker) CopyStatus() (CopyStatus, error)            { return a.Job.CopyStatus(a.By) }
func (a Asker) SignOut(ctx context.Context, forget bool) (Status, error) {
	return a.Job.SignOut(ctx, a.By, forget)
}
func (a Asker) PlanStatus(ctx context.Context, here Here) (PlanStatus, error) {
	return a.Job.PlanStatus(ctx, a.By, here)
}
func (a Asker) PlanFiles(ctx context.Context, here Here, plan, group, after string) (PlanPage, error) {
	return a.Job.PlanFiles(ctx, a.By, here, plan, group, after)
}
func (a Asker) StartCopy(ctx context.Context, here Here, plan string) error {
	return a.Job.StartCopy(ctx, a.By, here, plan)
}
func (a Asker) PauseCopy(ctx context.Context, of CopyName) error {
	return a.Job.PauseCopy(ctx, a.By, of)
}
func (a Asker) ResumeCopy(ctx context.Context, here Here, of CopyName) error {
	return a.Job.ResumeCopy(ctx, a.By, here, of)
}
func (a Asker) CancelCopy(ctx context.Context, of CopyName) error {
	return a.Job.CancelCopy(ctx, a.By, of)
}
func (a Asker) CopyFiles(ctx context.Context, plan string, o Outcome, after string) (CopyPage, error) {
	return a.Job.CopyFiles(ctx, a.By, plan, o, after)
}

// Heard is an answer that came without an error.
func Heard[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// begin starts the job that r is for.
func (r *Rig) begin(ctx context.Context, ended func(), c *client) *Job {
	if r.missing != nil {
		r.Phones.SetMissingWaitForTest(r.missing)
	}
	return start(ctx, r.Dir, r.Phones, ended, c, clock{now: r.Hands.Now, after: r.Hands.after, tick: r.Hands.tick, most: r.Hands.most})
}

// Pair pairs a phone called name with the bridge, and answers it as a caller and by its
// pairing's id.
func (r *Rig) Pair(name string) (Caller, string) {
	r.t.Helper()
	_, tok, err := r.Phones.Mint(name)
	by, unlike := Phone(tok.ID)
	if err = errors.Join(err, unlike); err != nil {
		r.t.Fatal(err)
	}
	return by, tok.ID
}

// Hand has the file of the bridge, which is stopped, say that its sign-in is by's and under
// the permission called grant: what an earlier sign-in left is then beside another's.
func (r *Rig) Hand(by Caller, grant string) {
	r.t.Helper()
	file := r.File()
	if file["grantId"], file["byToken"] = grant, by.ID(); by.ID() == "" {
		delete(file, "byToken")
	}
	data, err := json.Marshal(file)
	if err = errors.Join(err, os.WriteFile(filepath.Join(r.Dir, FileName), data, 0o600)); err != nil {
		r.t.Fatal(err)
	}
}

// Look has the time come for the next look at the pairings, and returns once a look that began
// after that is over.
func (r *Rig) Look() {
	r.t.Helper()
	for taken := false; !taken; {
		taken = r.Looks()()
	}
}

// Looks has the time come for the next look at the pairings, and does not wait for it. over
// returns once the bridge waits for the one after that, and answers whether the time was taken:
// or else a press came before it, whose look can have begun earlier.
func (r *Rig) Looks() (over func() (taken bool)) {
	r.t.Helper()
	due, every := r.armed(nil)
	if every != pairedEvery {
		r.t.Fatalf("the next look at the pairings comes after %v, want %v", every, pairedEvery)
	}
	r.Hands.Move(every)
	due <- r.Hands.Now()
	return func() bool {
		r.t.Helper()
		r.armed(due)
		return len(due) == 0
	}
}

// LooksNever requires that the clock has nobody look at the pairings.
func (r *Rig) LooksNever() {
	r.t.Helper()
	if _, every := r.armed(nil); every != idle {
		r.t.Errorf("the next look at the pairings comes after %v, want none", every)
	}
}

// armed is the wait before the next look, once that is another one than last.
func (r *Rig) armed(last chan time.Time) (due chan time.Time, every time.Duration) {
	r.t.Helper()
	r.until("the wait before the next look at the pairings", func() bool {
		r.Hands.mu.Lock()
		defer r.Hands.mu.Unlock()
		due, every = r.Hands.look, r.Hands.every
		return due != nil && due != last
	})
	return due, every
}

// until waits for what to be so.
func (r *Rig) until(what string, so func() bool) {
	r.t.Helper()
	for by := time.Now().Add(giveUp); !so(); time.Sleep(time.Millisecond) {
		if time.Now().After(by) {
			r.t.Fatalf("%s did not come; the bridge has asked %v and says %+v", what, r.Script.Paths(), r.As(r.By).Status())
		}
	}
}

// Sure waits until every look that was asked for so far is over, whatever it found.
func (r *Rig) Sure() {
	r.t.Helper()
	r.until("the look at the pairings", func() bool {
		r.Job.mu.Lock()
		defer r.Job.mu.Unlock()
		return !r.Job.rec.owned() || r.Job.looked == r.Job.doubts
	})
}

// StillPaired is the wait of whatever is asked or sent for a phone, until its pairing is known.
func (r *Rig) StillPaired(ctx context.Context) error { return r.Job.stillPaired(ctx, nil) }

// Awaits returns once somebody is in that wait. Whoever it is looks once more at what is known,
// and waits on.
func (r *Rig) Awaits() {
	r.t.Helper()
	r.until("a wait for the pairings", func() bool {
		r.Job.mu.Lock()
		defer r.Job.mu.Unlock()
		select {
		case r.Job.known <- struct{}{}: // which takes somebody who listens there
			return true
		default:
			return false
		}
	})
}

// Missing has wait stand between the two looks for a file of the paired devices that is not
// there, in place of a few seconds, in this run of the bridge and in those after it.
func (r *Rig) Missing(wait func(ctx context.Context) error) {
	r.missing = wait
	r.Phones.SetMissingWaitForTest(wait)
}

// Back has do done where a call that has let go of the job's lock takes it again, the next time
// that one does.
func (r *Rig) Back(do func()) {
	var done atomic.Bool
	r.Job.mu.Lock()
	defer r.Job.mu.Unlock()
	r.Job.plans.seams.back = func() {
		if !done.Swap(true) { // what do calls comes here too
			do()
		}
	}
}
