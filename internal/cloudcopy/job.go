package cloudcopy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/logging"
)

var logger = logging.Component("cloudcopy")

// What a press is refused with; the Status beside it says the rest.
var (
	// ErrTaken: the one place for a sign-in is taken, by one that is under way
	// or good, or by one whose end nothing has confirmed.
	ErrTaken = errors.New("cloudcopy: a sign-in is here already")
	// ErrNotEnding: only a sign-out that is under way can be forgotten.
	ErrNotEnding = errors.New("cloudcopy: no sign-out is under way")
	// ErrUnavailable: the whole feature is off until the bridge's next start.
	ErrUnavailable = errors.New("cloudcopy: unavailable")
)

const (
	tooOften  = time.Minute      // after a 429, which names no time
	pressWait = 10 * time.Second // how long a sign-out waits for its first write
	idle      = time.Duration(-1)
)

// clock is what the goroutine waits by; after idle nothing is ever due.
type clock struct {
	now   func() time.Time
	after func(time.Duration) (due <-chan time.Time, stop func() bool)
}

func wallClock() clock {
	return clock{now: time.Now, after: func(d time.Duration) (<-chan time.Time, func() bool) {
		if d == idle {
			return nil, func() bool { return false }
		}
		t := time.NewTimer(d)
		return t.C, t.Stop
	}}
}

// Job is the bridge's one sign-in and the goroutine that moves it on, with the
// one beside it that makes plans (planner). The first alone writes the file and
// asks the service, one after the other and with no lock held; a press (SignIn,
// SignOut) changes the state in memory, ends the request under way and wakes it.
type Job struct {
	dir    string
	client *client
	clock  clock
	done   chan struct{}
	broken string   // why the feature is off, "" where it runs
	plans  *planner // nil where the feature is off

	// The goroutine's own.
	backoff   time.Duration // the last wait after a failure, 0 after none
	backoffOf uint64        // the press it belongs to
	notBefore time.Time     // the service wants no new asking until then
	logged    Status        // the state the log has

	mu      sync.Mutex
	rec     record
	saved   bool   // rec is on the disk, synced; for no sign-in, the file is gone or says forgotten
	disk    string // why rec's last write failed, "" where none did
	trouble string // the reason of the last request's failure, "" after none
	cause   string // and what kind of failure it was, for the log
	press   uint64 // counts the presses: an answer to an earlier one changes nothing
	wake    chan struct{}
	cancel  context.CancelFunc // ends the request under way
	tried   chan struct{}      // closed, and replaced, once a write was tried
}

// Start reads the sign-in that the data directory dir holds and goes on with
// what an earlier press began, until ctx ends; ended is called once nothing of
// the job runs any more. The caller holds the directory's lock until then: two
// processes would undo each other's sign-out. A file that cannot be read is
// left as it is, and turns this feature alone off.
func Start(ctx context.Context, dir string, ended func()) *Job {
	return start(ctx, dir, ended, newClient(service, transport()), wallClock())
}

func start(ctx context.Context, dir string, ended func(), c *client, by clock) *Job {
	j := &Job{dir: dir, client: c, clock: by, done: make(chan struct{}),
		wake: make(chan struct{}, 1), cancel: func() {}, tried: make(chan struct{})}
	sweep(dir) // whatever the file holds: what a crash left holds the same secrets
	rec, err := load(ctx, dir)
	if err != nil {
		reason := reasonFileUnreadable
		if errors.Is(err, errDamaged) {
			reason = reasonFileDamaged
		}
		ended()
		return j.off(reason, fsutil.ErrorWithoutPath(err))
	}
	// What waits for the service, or was forgotten, is written once more before
	// it is acted on: a file that is there may be one whose sync failed.
	j.rec, j.saved = rec, rec.step == stepNone && !rec.forgotten || rec.step == stepActive
	j.plans = newPlanner(ctx, j)
	go func() {
		defer close(j.done)
		defer ended()
		var both sync.WaitGroup
		both.Go(func() { j.run(ctx) })
		both.Go(func() { j.plans.run(ctx) })
		both.Wait()
	}()
	return j
}

// WithoutLock is the job of a bridge that does not hold its data directory's
// lock: off, with nothing read.
func WithoutLock() *Job {
	return (&Job{done: make(chan struct{})}).off(reasonNoLock, "")
}

func (j *Job) off(reason, cause string) *Job {
	j.broken = reason
	close(j.done)
	logger.Warn("cloud copy: "+j.Status().Message, "reason", reason, "cause", cause)
	return j
}

// Done is closed once the job's goroutines have ended.
func (j *Job) Done() <-chan struct{} { return j.done }

// Library is where this bridge may add music, and what lets it: ok only while
// the service has confirmed the sign-in, the disk has it, and no sign-out was
// asked.
func (j *Job) Library() (Library, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.library()
}

// library is Library for a caller that holds mu.
func (j *Job) library() (Library, bool) {
	if j.rec.step != stepActive || !j.saved {
		return Library{}, false
	}
	l := j.rec.library
	l.Grant = j.rec.grantID
	return l, true
}

// SignIn starts a sign-in under name, what the owner's account will call this
// bridge, where the one place for it is free.
func (j *Job) SignIn(name string) (Status, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	switch {
	case j.broken != "":
		return j.status(), ErrUnavailable
	case j.rec.step != stepNone || !j.saved:
		return j.status(), ErrTaken
	}
	j.pressed(record{step: stepAsking, name: name, forgotten: j.rec.forgotten}, true)
	return j.status(), nil
}

// SignOut ends the sign-in, whatever its step: from here on the token is given
// out no more. The goroutine writes that down, has the service end the
// permission and then forgets the sign-in. SignOut waits for the first of these
// alone, so what it answers says whether the disk has the sign-out. With
// forget, which only a sign-out that is under way takes, the bridge stops
// asking the service: the permission may stay in the owner's account.
func (j *Job) SignOut(ctx context.Context, forget bool) (Status, error) {
	tried, err := j.signOut(forget)
	if tried != nil {
		ctx, cancel := context.WithTimeout(ctx, pressWait)
		defer cancel()
		select {
		case <-tried:
		case <-ctx.Done():
		case <-j.done:
		}
	}
	return j.Status(), err
}

// signOut makes the press, and answers what is closed once it was written, nil
// where there is nothing to write.
func (j *Job) signOut(forget bool) (<-chan struct{}, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	switch step := j.rec.step; {
	case j.broken != "":
		return nil, ErrUnavailable
	case step == stepNone:
		return nil, nil
	case step == stepEnding && forget:
		j.pressed(record{reason: reasonForgotten, forgotten: true}, false)
	case forget:
		return nil, ErrNotEnding
	case step == stepEnding:
		return nil, nil
	case step == stepAsking: // no code was shown, and nothing of it is on the disk
		j.pressed(j.rec.none(""), true)
		return nil, nil
	default:
		j.pressed(j.rec.ending(reasonSignedOut), false)
	}
	return j.tried, nil
}

// pressed makes rec the state, for a caller that holds mu. A sign-in begins or
// ends by it, so no plan outlives it.
func (j *Job) pressed(rec record, saved bool) {
	j.set(rec, saved)
	j.plans.forget()
	j.press++
	j.cancel()
	select {
	case j.wake <- struct{}{}:
	default:
	}
}

func (j *Job) set(rec record, saved bool) {
	j.rec, j.saved, j.disk, j.trouble, j.cause = rec, saved, "", "", ""
}

func (j *Job) run(ctx context.Context) {
	for ctx.Err() == nil {
		wait := j.turn(ctx)
		if wait == 0 {
			continue
		}
		j.report()
		due, stop := j.clock.after(wait)
		select {
		case <-ctx.Done():
		case <-j.wake:
		case <-due:
		}
		stop()
	}
}

// turn does what is due, a write and then the request that needs it on the
// disk, and answers how long until the next: 0 for at once, idle for a press.
func (j *Job) turn(ctx context.Context) time.Duration {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	j.mu.Lock()
	select {
	case <-j.wake: // this turn sees what it was for
	default:
	}
	rec, press, saved := j.rec, j.press, j.saved
	j.cancel = cancel
	j.mu.Unlock()
	if press != j.backoffOf {
		j.backoffOf, j.backoff = press, 0
	}
	if !saved {
		ok, current := j.write(press, rec)
		switch {
		case !current:
			return 0
		case ok && rec.step == stepWaiting:
			return rec.poll
		case !ok && rec.step != stepEnding: // a sign-out goes on to the service all the same
			j.backoff = longer(j.backoff)
			return j.backoff
		}
	}
	wait := idle
	switch rec.step {
	case stepAsking:
		wait = j.ask(ctx, press, rec)
	case stepWaiting:
		wait = j.redeem(ctx, press, rec)
	case stepIssued:
		wait = j.ack(ctx, press, rec)
	case stepEnding:
		wait = j.revoke(ctx, press, rec)
	}
	if ctx.Err() != nil {
		return 0 // a press or the bridge's stop ended the request, which is no failure
	}
	return wait
}

// write puts rec on the disk; current is false where a press came meanwhile,
// whose own state is the one to write now.
func (j *Job) write(press uint64, rec record) (ok, current bool) {
	disk := ""
	if err := save(j.dir, rec); err != nil {
		disk = fsutil.ErrorWithoutPath(err)
	}
	current = j.settle(press, func() {
		j.saved, j.disk = disk == "", disk
		close(j.tried)
		j.tried = make(chan struct{})
	})
	return disk == "", current
}

// settle makes change, unless a press came after the one it belongs to.
func (j *Job) settle(press uint64, change func()) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if press != j.press {
		return false
	}
	change()
	return true
}

// become makes rec the state, to be written before anything else.
func (j *Job) become(press uint64, rec record) time.Duration {
	j.backoff = 0
	j.settle(press, func() { j.set(rec, false) })
	return 0
}

// longer is the wait after one more failure: half as long again as last, the one
// before. So a service that comes back within the ten minutes it gives an
// approval, or a token without its ack, is mostly asked again within them.
func longer(last time.Duration) time.Duration { return min(max(last*3/2, minWait), maxWait) }

// later is the wait after an answer that moved nothing on, and keeps why.
func (j *Job) later(press uint64, a answer) time.Duration {
	j.backoff = longer(j.backoff)
	wait, trouble := a.trouble(j.backoff)
	j.settle(press, func() { j.trouble, j.cause = trouble, a.forLog() })
	return wait
}

// trouble is why a moved nothing on, as a reason of a Status, and how long to
// wait before the next request, where a failure costs wait.
func (a answer) trouble(wait time.Duration) (time.Duration, string) {
	why := reasonFailing
	switch {
	case a.status == http.StatusTooManyRequests:
		wait, why = max(wait, tooOften), reasonBusy
	case a.status == http.StatusServiceUnavailable:
		why = reasonBusy
	case a.cause == causeCertificate:
		why = reasonCertificate
	case a.status == 0 && a.cause != causeForm:
		why = reasonUnreachable
	}
	if why == reasonBusy && a.retry > 0 {
		wait = a.retry
	}
	return wait, why
}

// forLog is a in this package's own words: the status with a code it knows, or
// why there was no answer.
func (a answer) forLog() string {
	if a.status == 0 {
		return a.cause
	}
	return strings.TrimSpace(fmt.Sprintf("%d %s", a.status, a.code))
}

func (j *Job) ask(ctx context.Context, press uint64, rec record) time.Duration {
	if wait := j.notBefore.Sub(j.clock.now()); wait > 0 {
		j.settle(press, func() { j.trouble = reasonBusy })
		return wait
	}
	var g grantAnswer
	a := j.client.post(ctx, "/v1/upload-grants", map[string]string{"name": rec.name}, &g)
	refused := ""
	switch {
	case a.status == http.StatusCreated && g.whole():
		return j.become(press, record{step: stepWaiting, grantID: g.GrantID, secret: g.DeviceSecret,
			code: g.UserCode, expires: g.ExpiresAt, poll: bounded(g.PollSeconds), forgotten: rec.forgotten})
	case a.status == http.StatusBadRequest:
		refused = reasonRefused
	case a.status == http.StatusNotFound:
		refused = reasonServiceOff
	}
	if refused != "" { // there is no grant to end, and nothing of this request is on the disk
		j.settle(press, func() { j.set(rec.none(refused), true) })
		return 0
	}
	wait := j.later(press, a)
	if a.status == http.StatusTooManyRequests || a.status == http.StatusServiceUnavailable {
		j.notBefore = j.clock.now().Add(wait)
	}
	return wait
}

// proof is what every request about r's grant carries.
func (r record) proof() map[string]any {
	return map[string]any{"grantId": r.grantID, "deviceSecret": r.secret.Reveal()}
}

func (j *Job) redeem(ctx context.Context, press uint64, rec record) time.Duration {
	var t tokenAnswer
	a := j.client.post(ctx, "/v1/upload-grants/redeem", rec.proof(), &t)
	switch {
	case a.status == http.StatusOK && t.whole():
		if !libraryAddress(t.LibraryURL) {
			return j.become(press, rec.ending(reasonBadAddress))
		}
		rec.step, rec.issue = stepIssued, *t.Issue
		rec.library = Library{URL: t.LibraryURL, Token: t.UploadToken}
		rec.libraryName = config.RepairLibraryName(t.LibraryName)
		return j.become(press, rec)
	case a.over():
		return j.become(press, rec.ending(reasonOver))
	case a.status == http.StatusAccepted:
		return j.again(press, rec, "", false)
	case a.status == http.StatusConflict && a.code == codeLibraryOff:
		return j.again(press, rec, reasonLibraryOff, true)
	}
	wait := j.later(press, a)
	if a.code == codeBusy || a.code == codeProvisioning { // the library's, so the owner has approved
		j.settle(press, func() { j.rec.approved = true })
	}
	return max(wait, rec.poll)
}

// again is the wait until the next redeem, after an answer that wants one.
func (j *Job) again(press uint64, rec record, why string, approved bool) time.Duration {
	j.backoff = 0
	j.settle(press, func() { j.trouble, j.cause, j.rec.approved = why, "", approved })
	return rec.poll
}

// ack has the service confirm the token that is on the disk, for as long as it
// takes: it may have done so before, with only its answer lost, and from then
// on a redeem hears that the grant is over although the permission stands.
func (j *Job) ack(ctx context.Context, press uint64, rec record) time.Duration {
	body := rec.proof()
	body["issue"] = rec.issue
	a := j.client.post(ctx, "/v1/upload-grants/ack", body, nil)
	switch {
	case a.status == http.StatusNoContent:
		return j.become(press, record{step: stepActive, grantID: rec.grantID, secret: rec.secret,
			library: rec.library, libraryName: rec.libraryName})
	case a.over():
		return j.become(press, rec.ending(reasonOver))
	case a.status == http.StatusConflict && (a.code == codeNotReady || a.code == codeNewerIssue):
		return j.become(press, record{step: stepWaiting, grantID: rec.grantID, secret: rec.secret,
			code: rec.code, expires: rec.expires, poll: rec.poll, approved: true, forgotten: rec.forgotten})
	}
	return j.later(press, a)
}

func (j *Job) revoke(ctx context.Context, press uint64, rec record) time.Duration {
	a := j.client.post(ctx, "/v1/upload-grants/revoke", rec.proof(), nil)
	if a.status == http.StatusNoContent || a.over() {
		return j.become(press, rec.none(rec.reason))
	}
	return j.later(press, a)
}

// report logs the state once it is another, in this package's own words:
// neither the code, nor the library's address, nor a secret is in them.
func (j *Job) report() {
	j.mu.Lock()
	st, cause, disk := j.status(), j.cause, j.disk
	j.mu.Unlock()
	if st.State == j.logged.State && st.Reason == j.logged.Reason && st.NotSaved == j.logged.NotSaved {
		return
	}
	j.logged = st
	log := logger.Info
	if disk != "" {
		log = logger.Warn
	}
	log("cloud copy: "+st.Message, "state", st.State, "reason", st.Reason, "cause", cause, "disk", disk)
}
