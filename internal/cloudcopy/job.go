package cloudcopy

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/auth"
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
	tooOften    = time.Minute      // after a 429, which names no time
	pressWait   = 10 * time.Second // how long a sign-out waits for its first write, and a Stands for its answer
	standsEvery = 10 * time.Second // between two questions whether the permission still stands
	idle        = time.Duration(-1)
)

// clock is what the goroutines wait by; after idle nothing is ever due. tick is after
// for the looks at a pairing alone, and most for the longest wait of whoever pressed
// or asked.
type clock struct {
	now               func() time.Time
	after, tick, most func(time.Duration) (due <-chan time.Time, stop func() bool)
}

func wallClock() clock {
	after := func(d time.Duration) (<-chan time.Time, func() bool) {
		if d == idle {
			return nil, func() bool { return false }
		}
		t := time.NewTimer(d)
		return t.C, t.Stop
	}
	return clock{now: time.Now, after: after, tick: after, most: after}
}

// Job is the bridge's one sign-in and the goroutine that moves it on, with one
// beside it that makes plans (planner) and one that looks whether the phone it
// belongs to is still paired (watch). The first alone writes the file and asks
// the service, one after the other and with no lock held; a press (SignIn,
// SignOut) changes the state in memory, ends the request under way and wakes it.
type Job struct {
	dir    string
	client *client
	clock  clock
	paired func(ctx context.Context, id string) (name string, there bool, err error) // auth.Store.Paired
	done   chan struct{}
	broken string   // why the feature is off, "" where it runs
	plans  *planner // nil where the feature is off

	// The goroutine's own.
	backoff   time.Duration // the last wait after a failure, 0 after none
	backoffOf uint64        // the press it belongs to
	notBefore time.Time     // the service wants no new asking until then
	logged    outline       // the state the log has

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

	// Of the phone whose sign-in rec is (pairing.go), under mu as well.
	phone   string        // what its pairing was called at the last look
	doubts  uint64        // counts what asked for a look
	looked  uint64        // and the doubts that the last look came after
	blind   bool          // the last look could not read the pairings
	known   chan struct{} // closed, and replaced, at each look's answer and with each state
	doubted chan struct{} // wakes the goroutine that looks

	// Whether the permission still stands (Stands), under mu as well.
	standing chan struct{} // closed once that is answered; nil while nobody has asked
	stood    time.Time     // when the service was asked last
}

// Start reads the sign-in that the data directory dir holds and goes on with
// what an earlier press began, until ctx ends; ended is called once nothing of
// the job runs any more. The caller holds the directory's lock until then: two
// processes would undo each other's sign-out. A file that cannot be read is
// left as it is, and turns this feature alone off. phones are the paired devices,
// one of which a sign-in can belong to: it ends with that one's pairing.
func Start(ctx context.Context, dir string, phones *auth.Store, ended func()) *Job {
	return start(ctx, dir, phones, ended, newClient(service, transport()), wallClock())
}

func start(ctx context.Context, dir string, phones *auth.Store, ended func(), c *client, by clock) *Job {
	j := &Job{dir: dir, client: c, clock: by, paired: phones.Paired, done: make(chan struct{}),
		wake: make(chan struct{}, 1), cancel: func() {}, tried: make(chan struct{}),
		known: make(chan struct{}), doubted: make(chan struct{}, 1)}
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
	j.doubt()
	phones.OnPairingEnd(func() {
		j.mu.Lock()
		defer j.mu.Unlock()
		j.doubt()
	})
	go func() {
		defer close(j.done)
		defer ended()
		var all sync.WaitGroup
		all.Go(func() { j.run(ctx) })
		all.Go(func() { j.plans.run(ctx) })
		all.Go(func() { j.watch(ctx) })
		all.Wait()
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
	logger.Warn("cloud copy: "+reasonWords[reason].is, "reason", reason, "cause", cause)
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
// bridge, where the one place for it is free. It belongs to by from then on.
func (j *Job) SignIn(by Caller, name string) (Status, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.may(by); err != nil {
		return j.status(by), err
	}
	if !j.free() {
		return j.status(by), ErrTaken
	}
	j.phone, j.blind = "", false
	j.pressed(record{step: stepAsking, byToken: by.phone, name: name, forgotten: j.rec.forgotten}, true)
	j.doubt()
	return j.status(by), nil
}

// SignOut ends the sign-in, whatever its step: from here on the token is given
// out no more. The goroutine writes that down, has the service end the
// permission and then forgets the sign-in. SignOut waits for the first of these
// alone, so what it answers says whether the disk has the sign-out. With
// forget, which only a sign-out that is under way takes, the bridge stops
// asking the service: the permission may stay in the owner's account.
func (j *Job) SignOut(ctx context.Context, by Caller, forget bool) (Status, error) {
	tried, err := j.signOut(by, forget)
	if tried != nil {
		j.await(ctx, tried, pressWait)
		j.back()
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.status(by), cmp.Or(err, j.may(by))
}

// signOut makes the press, and answers what is closed once it was written, nil
// where there is nothing to write.
func (j *Job) signOut(by Caller, forget bool) (<-chan struct{}, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.may(by); err != nil {
		return nil, err
	}
	switch step := j.rec.step; {
	case step == stepNone:
		return nil, nil
	case step == stepEnding && forget:
		j.pressed(record{byToken: j.rec.byToken, reason: reasonForgotten, forgotten: true}, false)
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

// await waits for c to be closed: for most at the longest, and no longer than ctx
// or the job lasts.
func (j *Job) await(ctx context.Context, c <-chan struct{}, most time.Duration) {
	late, stop := j.clock.most(most)
	defer stop()
	select {
	case <-c:
	case <-late:
	case <-ctx.Done():
	case <-j.done:
	}
}

// Stands has the service say whether the permission still stands, which its owner
// can have ended in their account, and answers the status once it has, or after
// pressWait, with Checking in it then. Only its word that the permission is over
// changes anything. About a phone's sign-in it is asked once a look from now on has
// found that phone's pairing: one that is gone ends the sign-in, with no question.
// Calls that come together share one question, one that comes moments after the last
// is answered without any, and without a sign-in nobody is asked.
func (j *Job) Stands(ctx context.Context, by Caller) (Status, error) {
	if answered := j.wonder(by); answered != nil {
		j.await(ctx, answered, pressWait)
		j.back()
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.status(by), j.may(by)
}

// wonder has the goroutine ask whether the permission stands (stands), and answers
// what is closed once that is known, nil where there is nothing to wait for. The file
// of a sign-in can lack the issue that the question names: that one is not asked about.
func (j *Job) wonder(by Caller) <-chan struct{} {
	j.mu.Lock()
	defer j.mu.Unlock()
	if _, ok := j.library(); !ok || j.may(by) != nil || j.rec.issue == nil {
		return nil
	}
	if j.standing == nil {
		if since := j.clock.now().Sub(j.stood); !j.stood.IsZero() && since >= 0 && since < standsEvery {
			return nil
		}
		j.standing = make(chan struct{})
		j.doubt() // the last look can be as old as pairedEvery
		j.rouse()
	}
	return j.standing
}

// answered lets whoever waits in Stands go, for a caller that holds mu.
func (j *Job) answered() {
	if j.standing != nil {
		close(j.standing)
		j.standing = nil
	}
}

// pressed makes rec the state, for a caller that holds mu. A sign-in begins or
// ends by it, so no plan outlives it, and no question about the one before.
func (j *Job) pressed(rec record, saved bool) {
	j.set(rec, saved)
	j.plans.forget()
	j.press++
	j.cancel()
	j.answered()
	j.rouse()
}

// rouse has the goroutine take its next turn, for a caller that holds mu.
func (j *Job) rouse() {
	select {
	case j.wake <- struct{}{}:
	default:
	}
}

// set makes rec the state, for a caller that holds mu. What waits for the pairing of the one
// before asks again whether it has to: an answer of the service can have ended that one.
func (j *Job) set(rec record, saved bool) {
	j.rec, j.saved, j.disk, j.trouble, j.cause = rec, saved, "", "", ""
	j.heard()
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
// disk, and answers how long until the next: 0 for at once, idle for a press. A
// request for a phone's sign-in waits until its pairing is known to be there, but
// for the one that ends the permission.
func (j *Job) turn(ctx context.Context) time.Duration {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	j.mu.Lock()
	select {
	case <-j.wake: // this turn sees what it was for
	default:
	}
	rec, press, saved, asked := j.rec, j.press, j.saved, j.standing != nil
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
	switch step := rec.step; {
	case step == stepNone, step == stepActive && !asked, j.stillPaired(ctx, nil) != nil:
	case step == stepAsking:
		wait = j.ask(ctx, press, rec)
	case step == stepWaiting:
		wait = j.redeem(ctx, press, rec)
	case step == stepIssued:
		wait = j.ack(ctx, press, rec)
	case step == stepActive:
		j.stands(ctx, press, rec)
	case step == stepEnding:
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
		return j.become(press, record{step: stepWaiting, byToken: rec.byToken, grantID: g.GrantID, secret: g.DeviceSecret,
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
		rec.step, rec.issue = stepIssued, t.Issue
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
	a := j.confirm(ctx, rec)
	switch {
	case a.status == http.StatusNoContent:
		return j.become(press, record{step: stepActive, byToken: rec.byToken, grantID: rec.grantID, secret: rec.secret,
			library: rec.library, libraryName: rec.libraryName, issue: rec.issue})
	case a.over():
		return j.become(press, rec.ending(reasonOver))
	case a.status == http.StatusConflict && (a.code == codeNotReady || a.code == codeNewerIssue):
		return j.become(press, record{step: stepWaiting, byToken: rec.byToken, grantID: rec.grantID, secret: rec.secret,
			code: rec.code, expires: rec.expires, poll: rec.poll, approved: true, forgotten: rec.forgotten})
	}
	return j.later(press, a)
}

// confirm names rec's token by its issue. The service answers that with a 204 the
// first time and for as long as the permission stands, where a redeem is told that it
// is over either way.
func (j *Job) confirm(ctx context.Context, rec record) answer {
	body := rec.proof()
	body["issue"] = rec.issue
	return j.client.post(ctx, "/v1/upload-grants/ack", body, nil)
}

// stands asks the service whether the permission of rec still stands, for Stands. Its word
// that it is over ends the sign-in as the library's own refusal does. Any other answer, and
// none, says nothing about the permission.
func (j *Job) stands(ctx context.Context, press uint64, rec record) {
	j.settle(press, func() { j.stood = j.clock.now() })
	if j.confirm(ctx, rec).over() {
		j.refused(Library{Grant: rec.grantID})
	}
	j.settle(press, j.answered)
}

func (j *Job) revoke(ctx context.Context, press uint64, rec record) time.Duration {
	a := j.client.post(ctx, "/v1/upload-grants/revoke", rec.proof(), nil)
	if a.status == http.StatusNoContent || a.over() {
		return j.become(press, rec.none(rec.reason))
	}
	return j.later(press, a)
}

// report logs the state once it is another, in this package's own words (outline):
// neither the code, nor the library's address or name, nor a phone's, nor a secret is
// in them.
func (j *Job) report() {
	j.mu.Lock()
	st, cause, disk := j.outline(j.rec.byToken == ""), j.cause, j.disk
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
