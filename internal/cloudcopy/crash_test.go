package cloudcopy

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
)

// TestACrashAtEveryBoundary stops the bridge between every two steps and
// starts another one on the file that is left: what it says, what it asks
// first and with what, and that no token is given out without a 204 for it.
func TestACrashAtEveryBoundary(t *testing.T) {
	lost := func(path string) func(*Rig) {
		return func(r *Rig) {
			held := r.Script.Hold(path, Lost)
			r.Pass(5 * time.Second)
			Within(t, held.Here, "the request to "+path)
		}
	}
	signOut := func(r *Rig) {
		if _, err := r.Job.SignOut(t.Context(), Console(), false); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name  string
		until func(*Rig)
		step  string        // what the file holds
		says  string        // the state the next bridge starts in
		after time.Duration // when it asks first
		asks  string        // what it asks first, "" for nothing
		body  map[string]any
	}{
		{name: "the asking is under way", says: StateSignedOut, until: func(r *Rig) {
			r.Start()
			r.Rests()
			held := r.Script.Hold(PathAsk, Lost)
			r.SignIn()
			Within(t, held.Here, "the asking")
		}},
		{name: "the code is saved", step: stepWaiting, says: StateWaiting, after: 5 * time.Second, asks: PathRedeem, until: (*Rig).ToWaiting},
		{name: "the redeem is under way", step: stepWaiting, says: StateWaiting, after: 5 * time.Second, asks: PathRedeem, until: func(r *Rig) {
			r.ToWaiting()
			lost(PathRedeem)(r)
		}},
		{name: "the ack is under way", step: stepIssued, says: StateFetching, asks: PathAck, body: map[string]any{"issue": 4.0}, until: func(r *Rig) {
			r.ToWaiting()
			r.Script.Answer("redeem, approved")
			lost(PathAck)(r)
		}},
		{name: "signed in", step: stepActive, says: StateSignedIn, until: (*Rig).ToActive},
		{name: "the revoke of a sign-out is under way", step: stepEnding, says: StateEnding, asks: PathRevoke, until: func(r *Rig) {
			r.ToActive()
			held := r.Script.Hold(PathRevoke, Lost)
			signOut(r)
			Within(t, held.Here, "the revoke")
		}},
		{name: "the revoke after the redeem's 410 is under way", step: stepEnding, says: StateEnding, asks: PathRevoke, until: func(r *Rig) {
			r.ToWaiting()
			r.Script.Answer("redeem, active")
			lost(PathRevoke)(r)
		}},
		{name: "the revoke after the ack's 410 is under way", step: stepEnding, says: StateEnding, asks: PathRevoke, until: func(r *Rig) {
			r.ToWaiting()
			r.Script.Answer("redeem, approved", "ack, over")
			lost(PathRevoke)(r)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := NewRig(t)
			c.until(r)
			r.Stop()
			if r.Step() != c.step {
				t.Fatalf("the file's step is %q, want %q", r.Step(), c.step)
			}
			r.Script.Forget()
			if c.asks == "" {
				r.Start()
				r.Rests()
				r.Is(c.says, "")
				r.Asks()
				if _, ok := r.Job.Library(); ok != (c.says == StateSignedIn) {
					t.Errorf("a library is given out: %v", ok)
				}
				return
			}
			held := r.Script.Hold(c.asks, Lost)
			r.Start()
			if c.after > 0 {
				r.Waits(c.after)
				if st := r.Is(c.says, ""); st.Code != RecordedCode {
					t.Errorf("the code after the restart is %q, want the same again", st.Code)
				}
				r.Pass(c.after)
			}
			Within(t, held.Here, "the first request after the restart")
			if st := r.Job.Status(Console()); st.State != c.says || st.NotSaved {
				t.Errorf("after the restart: %+v", st)
			}
			if _, ok := r.Job.Library(); ok {
				t.Error("a token is given out without a 204 for it")
			}
			want := map[string]any{"grantId": RecordedGrant, "deviceSecret": RecordedSecret}
			for k, v := range c.body {
				want[k] = v
			}
			asked := r.Script.Asked()
			if len(asked) != 1 || asked[0].Path != c.asks || len(asked[0].Body) != len(want) {
				t.Fatalf("it asks %+v, want %s with %v", asked, c.asks, want)
			}
			for k, v := range want {
				if asked[0].Body[k] != v {
					t.Errorf("%s of the request is %v, want %v", k, asked[0].Body[k], v)
				}
			}
			r.Script.Answer("redeem, approved", "ack", "revoke")
			close(held.Go)
			r.Waits(max(minWait, c.after))
			r.Pass(minWait)
			r.Rests()
			end := StateSignedIn
			if c.asks == PathRevoke {
				end = StateSignedOut
			}
			if st := r.Job.Status(Console()); st.State != end {
				t.Errorf("it ends in %+v, want %q", st, end)
			}
		})
	}
}

// events is one list of what the disk and the service were asked, in order.
type events struct {
	mu   sync.Mutex
	list []string
}

func (e *events) add(what string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.list = append(e.list, what)
}

func (e *events) take() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := e.list
	e.list = nil
	return out
}

// watch lists each sync of the rig's folder, with the step the file holds by
// then, and each request, and has a sync fail where fail says so. It is called
// before the rig's first start, so that its seam outlives the job.
func watch(t *testing.T, r *Rig, fail func(step string) bool) *events {
	t.Helper()
	e := &events{}
	t.Cleanup(atomicwrite.SetSyncDirForTest(func(string) error {
		step := stepIn(r.Dir)
		e.add("sync " + step)
		if fail != nil && fail(step) {
			return errors.New("the test's disk fails")
		}
		return nil
	}))
	r.Script.Hears(e.add)
	return e
}

func (e *events) is(t *testing.T, want ...string) {
	t.Helper()
	if got := e.take(); !slices.Equal(got, want) {
		t.Fatalf("in order: %q, want %q", got, want)
	}
}

// TestNoAckBeforeItsTokenIsOnTheDisk: a token whose sync failed is not
// acknowledged, though the file with it is there already; and since the file
// does not say that, the next start writes it once more before the ack.
func TestNoAckBeforeItsTokenIsOnTheDisk(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(map[bool]string{false: "the disk comes back", true: "a restart"}[restart], func(t *testing.T) {
			r := NewRig(t)
			var broken atomic.Bool
			broken.Store(true)
			e := watch(t, r, func(step string) bool { return broken.Load() && step == stepIssued })
			r.ToWaiting()
			e.is(t, "upload-grants", "sync waiting")
			r.Script.Answer("redeem, approved")
			r.Pass(5 * time.Second)
			r.Waits(minWait)
			e.is(t, "redeem", "sync issued")
			st := r.Is(StateFetching, reasonNotSaved)
			if !st.NotSaved || !strings.Contains(st.Next, "disk") {
				t.Errorf("a token that is not saved: %+v", st)
			}
			if r.Step() != stepIssued {
				t.Fatalf("the file's step is %q: this case is of a write that landed", r.Step())
			}
			if _, ok := r.Job.Library(); ok {
				t.Error("a token that is not saved is given out")
			}
			broken.Store(false)
			r.Script.Answer("ack")
			if restart {
				r.Start()
			} else {
				r.Pass(minWait)
			}
			r.Rests()
			e.is(t, "sync issued", "ack", "sync active")
			r.Is(StateSignedIn, "")
		})
	}
}

// TestACodeIsShownOnceItIsSaved: before, a crash would leave a code on the
// owner's screen for a grant this bridge no longer knows.
func TestACodeIsShownOnceItIsSaved(t *testing.T) {
	r := NewRig(t)
	var broken atomic.Bool
	broken.Store(true)
	e := watch(t, r, func(string) bool { return broken.Load() })
	r.Start()
	r.Rests()
	r.Script.Answer("ask")
	r.SignIn()
	r.Waits(minWait)
	if st := r.Is(StateAsking, reasonNotSaved); st.Code != "" || !st.NotSaved {
		t.Errorf("a grant that is not saved: %+v", st)
	}
	broken.Store(false)
	r.Pass(minWait)
	r.Waits(5 * time.Second)
	if st := r.Is(StateWaiting, ""); st.Code != RecordedCode {
		t.Errorf("a grant that is saved: %+v", st)
	}
	e.is(t, "upload-grants", "sync waiting", "sync waiting")
}

// TestALostConfirmationIsAskedForUntilItComes: the service may have taken the
// ack and only its answer was lost. From then on a redeem hears that the grant
// is over although the permission stands, so none is sent, however long the
// service is away.
func TestALostConfirmationIsAskedForUntilItComes(t *testing.T) {
	r := NewRig(t)
	r.ToWaiting()
	r.Script.Answer("redeem, approved")
	r.Script.On(PathAck, Lost, Raw(http.StatusBadGateway, nil, "<html>"), Raw(http.StatusServiceUnavailable, map[string]string{"Retry-After": "120"}, ""),
		Raw(http.StatusNotFound, nil, "404 page not found\n"), Raw(http.StatusConflict, nil, `{"error":"something-new"}`), Lost)
	r.Pass(5 * time.Second)
	asked := []string{"redeem"}
	for start := r.Hands.Now(); r.Hands.Now().Sub(start) < 5*time.Hour; {
		wait := Within(t, r.Hands.waits, "the next wait")
		asked = append(asked, "ack")
		if got := r.Script.Paths(); !slices.Equal(got, asked) {
			t.Fatalf("while the service is away the bridge asked %v, want %v", got, asked)
		}
		if st := r.Job.Status(Console()); st.State != StateFetching || st.Reason == "" {
			t.Errorf("while the service is away: %+v", st)
		}
		if _, ok := r.Job.Library(); ok {
			t.Fatal("a token is given out without a 204 for it")
		}
		if len(asked) == 20 { // and a restart in the middle of it, which asks at once
			r.Start()
			continue
		}
		r.Pass(wait)
	}
	Within(t, r.Hands.waits, "the last wait of the outage")
	r.Script.Answer("ack, again")
	r.Pass(maxWait)
	r.Rests()
	r.Is(StateSignedIn, "")
	r.Asks(append(asked, "ack", "ack")...)
}

// TestTheServiceSaysThatItIsOver: after a 410 the sign-in has to be started
// again, and its place is free only once a revoke was answered too, so that no
// permission is left that nobody knows.
func TestTheServiceSaysThatItIsOver(t *testing.T) {
	for name, answers := range map[string][]string{
		"to the redeem": {"redeem, active"},
		"to the ack":    {"redeem, approved", "ack, over"},
	} {
		t.Run(name, func(t *testing.T) {
			r := NewRig(t)
			r.ToWaiting()
			r.Script.Answer(answers...)
			r.Script.On(PathRevoke, Lost, r.Script.Recorded("a grant that nobody knows"))
			r.Pass(5 * time.Second)
			r.Waits(minWait)
			r.Is(StateEnding, reasonUnreachable)
			if _, err := r.Job.SignIn(Console(), "again"); !errors.Is(err, ErrTaken) {
				t.Fatalf("a sign-in before the revoke's answer: %v", err)
			}
			r.Pass(minWait)
			r.Rests()
			r.Is(StateSignedOut, reasonOver)
			if r.File() != nil {
				t.Errorf("the file is still there: %v", r.File())
			}
			want := []string{"redeem", "ack", "revoke", "revoke"}
			if len(answers) == 1 {
				want = slices.Delete(want, 1, 2)
			}
			r.Asks(want...)
		})
	}
}

// TestAnAckThatWantsAnotherToken: not-ready and newer-issue are the two
// answers after which the token is fetched again, no sooner than pollSeconds
// and with the old one off the disk.
func TestAnAckThatWantsAnotherToken(t *testing.T) {
	for _, name := range []string{"ack, no token yet", "ack, an older issue"} {
		t.Run(name, func(t *testing.T) {
			r := NewRig(t)
			r.ToWaiting()
			r.Script.Answer("redeem, approved", name)
			r.Pass(5 * time.Second)
			r.Waits(5 * time.Second)
			r.Asks("redeem", "ack")
			r.Is(StateFetching, "")
			if f := r.File(); f["step"] != stepWaiting || f["uploadToken"] != nil {
				t.Fatalf("the file holds %v, want the grant alone", f)
			}
			r.Script.On(PathRedeem, Raw(http.StatusOK, nil, `{"libraryURL":"`+RecordedURL+`","libraryName":"","uploadToken":"another-token","issue":9007199254740993}`))
			r.Script.Answer("ack")
			r.Pass(5 * time.Second)
			r.Rests()
			if lib, ok := r.Job.Library(); !ok || lib.Token.Reveal() != "another-token" {
				t.Errorf("the library is %+v, %v, want the second token", lib, ok)
			}
			r.Asks("redeem", "ack")
		})
	}
}

// TestTheIssueGoesBackAsItCame: an int64 past what a float64 holds, through the
// file too.
func TestTheIssueGoesBackAsItCame(t *testing.T) {
	const issue int64 = 9007199254740993
	r := NewRig(t)
	r.ToWaiting()
	r.Script.On(PathRedeem, Raw(http.StatusOK, nil, `{"libraryURL":"`+RecordedURL+`","libraryName":"Ada","uploadToken":"t","issue":9007199254740993}`))
	r.Script.On(PathAck, Lost)
	r.Pass(5 * time.Second)
	r.Waits(minWait)
	r.Stop()
	rec, err := load(t.Context(), r.Dir)
	if err != nil || rec.issue == nil || *rec.issue != issue || rec.step != stepIssued {
		t.Fatalf("the file gives the issue %v back at step %q (%v), want %d", r.File()["issue"], rec.step, err, issue)
	}
}

// TestASignOutWhoseWriteFails: the service is asked to end the permission all
// the same, the answer says that the disk does not have the sign-out, and the
// write is tried again. A restart before then finds what the disk has: the
// sign-in where the new file never came to stand there, the sign-out where only
// its sync failed.
func TestASignOutWhoseWriteFails(t *testing.T) {
	// breakBefore fails a write before its rename, and breakAfter once the new
	// file stands there.
	breakBefore := func(t *testing.T, r *Rig, broken *atomic.Bool) *events {
		e := watch(t, r, nil)
		t.Cleanup(atomicwrite.SetSyncFileForTest(func(f *os.File) error {
			if broken.Load() {
				return errors.New("the test's disk is full")
			}
			return f.Sync()
		}))
		return e
	}
	breakAfter := func(t *testing.T, r *Rig, broken *atomic.Bool) *events {
		return watch(t, r, func(string) bool { return broken.Load() })
	}
	for _, c := range []struct {
		name     string
		breaks   func(*testing.T, *Rig, *atomic.Bool) *events
		left     string   // the file's step after the failed write
		tried    []string // what that write leaves in the list of events
		restarts string   // the state a restart finds
	}{
		{"before the rename", breakBefore, stepActive, nil, StateSignedIn},
		{"after the rename", breakAfter, stepEnding, []string{"sync ending"}, StateSignedOut},
	} {
		// The press, with the disk broken and the service away or there.
		press := func(t *testing.T, r *Rig, broken *atomic.Bool, revoke ...http.HandlerFunc) *events {
			e := c.breaks(t, r, broken)
			r.ToActive()
			e.take()
			r.Script.On(PathRevoke, revoke...)
			broken.Store(true)
			st, err := r.Job.SignOut(t.Context(), Console(), false)
			if err != nil || !st.NotSaved || st.State != StateEnding ||
				!strings.Contains(st.Message, "The sign-out may not be on this bridge's disk yet") {
				t.Fatalf("the sign-out: %v, %+v", err, st)
			}
			if _, ok := r.Job.Library(); ok {
				t.Error("the token is given out after the sign-out was asked")
			}
			return e
		}
		t.Run(c.name, func(t *testing.T) {
			r := NewRig(t)
			var broken atomic.Bool
			e := press(t, r, &broken, Lost)
			r.Waits(minWait)
			e.is(t, append(slices.Clone(c.tried), "revoke")...)
			if st := r.Is(StateEnding, reasonUnreachable); !st.NotSaved || !strings.Contains(st.Next, "neither full nor read-only") {
				t.Errorf("neither the disk nor the service has it: %+v", st)
			}
			if r.Step() != c.left {
				t.Fatalf("the file's step is %q, want %q", r.Step(), c.left)
			}
			broken.Store(false)
			r.Pass(minWait)
			r.Waits(minWait * 3 / 2)
			e.is(t, "sync ending", "revoke")
			if st := r.Is(StateEnding, reasonUnreachable); st.NotSaved {
				t.Errorf("the disk has it now: %+v", st)
			}
			r.Script.Answer("revoke")
			r.Pass(minWait * 3 / 2)
			r.Rests()
			e.is(t, "revoke", "sync ")
			r.Is(StateSignedOut, reasonSignedOut)
		})
		t.Run(c.name+", and a restart", func(t *testing.T) {
			r := NewRig(t)
			var broken atomic.Bool
			e := press(t, r, &broken, Lost)
			r.Waits(minWait)
			r.Stop()
			broken.Store(false)
			e.take()
			r.Script.Answer("revoke")
			r.Start()
			r.Rests()
			r.Is(c.restarts, map[string]string{StateSignedOut: reasonSignedOut}[c.restarts])
			if c.restarts == StateSignedOut {
				e.is(t, "sync ending", "revoke", "sync ")
			}
		})
		t.Run(c.name+", and the service confirms", func(t *testing.T) {
			r := NewRig(t)
			var broken atomic.Bool
			press(t, r, &broken, r.Script.Recorded("revoke"))
			if c.left == stepEnding { // the file's removal is synced too, and fails so
				r.Waits(minWait)
				r.Is(StateEnding, reasonNotSaved)
				broken.Store(false)
				r.Pass(minWait)
			}
			r.Rests()
			r.Is(StateSignedOut, reasonSignedOut)
			if r.File() != nil {
				t.Errorf("the file is still there: %v", r.File())
			}
		})
	}
}

// TestAFileThatCannotBeRemovedKeepsThePlace: the permission is over, and the
// bridge says that its disk does not have that yet, tries again, and takes no
// new sign-in before. Nothing is left to forget, so it offers no such press,
// and one all the same changes nothing.
func TestAFileThatCannotBeRemovedKeepsThePlace(t *testing.T) {
	r := NewRig(t)
	var broken atomic.Bool
	watch(t, r, func(step string) bool { return broken.Load() && step == "" })
	r.ToActive()
	broken.Store(true)
	r.Script.Answer("revoke")
	if _, err := r.Job.SignOut(t.Context(), Console(), false); err != nil {
		t.Fatal(err)
	}
	r.Waits(minWait)
	st := r.Is(StateEnding, reasonNotSaved)
	if !st.NotSaved || !strings.Contains(st.Message, "its permission is over") || !strings.Contains(st.Message, "may not be on this bridge's disk yet") ||
		st.MayForget {
		t.Errorf("a removal that failed: %+v", st)
	}
	if got, err := r.Job.SignOut(t.Context(), Console(), true); err != nil || got != st {
		t.Errorf("a forget where nothing is left to forget: %v, %+v, want %+v", err, got, st)
	}
	if _, err := r.Job.SignIn(Console(), "again"); !errors.Is(err, ErrTaken) {
		t.Errorf("a sign-in before the file is gone for good: %v", err)
	}
	broken.Store(false)
	r.Pass(minWait)
	r.Rests()
	r.Is(StateSignedOut, reasonSignedOut)
	r.Asks("revoke")
}

// TestASignOutDuringAWrite: the write that is under way belongs to an older
// state, and the sign-out's own follows it.
func TestASignOutDuringAWrite(t *testing.T) {
	r := NewRig(t)
	var once sync.Once
	e := watch(t, r, func(step string) bool {
		if step == stepIssued {
			once.Do(func() {
				if _, err := r.Job.signOut(Console(), false); err != nil {
					t.Error(err)
				}
			})
		}
		return false
	})
	r.ToWaiting()
	r.Script.Answer("redeem, approved", "revoke")
	r.Pass(5 * time.Second)
	r.Rests()
	e.is(t, "upload-grants", "sync waiting", "redeem", "sync issued", "sync ending", "revoke", "sync ")
	r.Is(StateSignedOut, reasonSignedOut)
}

// TestASignOutThatCannotWaitForTheDisk answers, and says that the disk does not
// have it.
func TestASignOutThatCannotWaitForTheDisk(t *testing.T) {
	r := NewRig(t)
	hold, here := make(chan struct{}), make(chan struct{})
	watch(t, r, func(step string) bool {
		if step == stepEnding {
			close(here)
			<-hold
		}
		return false
	})
	r.ToActive()
	var letGo sync.Once
	t.Cleanup(func() { letGo.Do(func() { close(hold) }) }) // before the job's stop, which waits for it
	r.Script.Answer("revoke")
	done := make(chan Status, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		st, _ := r.Job.SignOut(ctx, Console(), false)
		done <- st
	}()
	Within(t, here, "the write")
	cancel()
	if st := Within(t, done, "the sign-out's answer"); st.State != StateEnding || !st.NotSaved {
		t.Errorf("an answer before the write has ended: %+v", st)
	}
	letGo.Do(func() { close(hold) })
	r.Rests()
	r.Is(StateSignedOut, reasonSignedOut)
}

// TestAFileThisReleaseCannotRead: it is said, the file is kept as it is, and
// nothing is asked.
func TestAFileThisReleaseCannotRead(t *testing.T) {
	whole := `{"version":1,"step":"active","grantId":"g","deviceSecret":"s","libraryURL":"https://l.example","uploadToken":"t"}`
	by := func(phone string) string { return strings.Replace(whole, `{`, `{"byToken":`+phone+`,`, 1) }
	for name, data := range map[string]string{
		"an upload token's id for the phone's":     by(`"up_0123456789ab"`),
		"a phone's id that is too short":           by(`"0123456789a"`),
		"a phone's id in upper case":               by(`"0123456789AB"`),
		"a phone's id with something after it":     by(`"0123456789ab\n"`),
		"a number for the phone's id":              by(`12`),
		"null for the phone's id":                  by(`null`),
		"forgotten, by a phone without a right id": `{"version":1,"step":"","forgotten":true,"byToken":"up_0123456789ab"}`,
		"forgotten, by null":                       `{"version":1,"step":"","forgotten":true,"byToken":null}`,

		"empty":                    "",
		"no JSON":                  "\x00\x00\x00",
		"cut short":                whole[:40],
		"null":                     "null",
		"a list":                   "[]",
		"nothing in it":            "{}",
		"something after it":       whole + "{}",
		"a brace after it":         whole + "}",
		"a newer version":          strings.Replace(whole, `"version":1`, `"version":2`, 1),
		"a key of a newer release": strings.Replace(whole, `{`, `{"later":1,`, 1),
		"forgotten, but newer":     `{"version":2,"step":"","forgotten":true}`,
		"forgotten, with a secret": `{"version":1,"step":"","forgotten":true,"deviceSecret":"s"}`,
		"an unknown step":          strings.Replace(whole, "active", "elsewhere", 1),
		"no step":                  strings.Replace(whole, "active", "", 1),
		"no secret":                strings.Replace(whole, `"deviceSecret":"s"`, `"deviceSecret":""`, 1),
		"no grant":                 strings.Replace(whole, `"grantId":"g"`, `"grantId":""`, 1),
		"a token with no address":  strings.Replace(whole, "https://l.example", "", 1),
		"an address with no token": strings.Replace(whole, `"uploadToken":"t"`, `"uploadToken":""`, 1),
		"an address over http":     strings.Replace(whole, "https:", "http:", 1),
		"a token with no issue":    strings.Replace(whole, `"step":"active"`, `"step":"issued","userCode":"A","expiresAt":"2000-01-01T00:10:00Z"`, 1),
		"a code that is none":      `{"version":1,"step":"waiting","grantId":"g","deviceSecret":"s","userCode":"<b>","expiresAt":"2000-01-01T00:10:00Z"}`,
	} {
		t.Run(name, func(t *testing.T) {
			r := NewRig(t)
			file := filepath.Join(r.Dir, FileName)
			left := filepath.Join(r.Dir, ".cloud-copy-1234.tmp")
			for f, data := range map[string]string{file: data, left: RecordedSecret} {
				if err := os.WriteFile(f, []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			r.Start()
			r.off(t, reasonFileDamaged)
			if _, err := os.Stat(left); !os.IsNotExist(err) {
				t.Errorf("what a crash left is still there: %v", err)
			}
			if got, err := os.ReadFile(file); err != nil || string(got) != data {
				t.Errorf("the file is %q now (%v), want it as it was", got, err)
			}
		})
	}
	t.Run("the control: the whole one", func(t *testing.T) {
		r := NewRig(t)
		if err := os.WriteFile(filepath.Join(r.Dir, FileName), []byte(whole), 0o600); err != nil {
			t.Fatal(err)
		}
		r.Start()
		r.Rests()
		r.Is(StateSignedIn, "")
	})
	t.Run("one the bridge may not read", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("a mode keeps nobody out here")
		}
		r := NewRig(t)
		file := filepath.Join(r.Dir, FileName)
		if err := os.WriteFile(file, []byte(whole), 0); err != nil {
			t.Fatal(err)
		}
		r.Start()
		r.off(t, reasonFileUnreadable)
		if fi, err := os.Stat(file); err != nil || fi.Size() != int64(len(whole)) {
			t.Errorf("the file is %v now (%v), want it as it was", fi, err)
		}
	})
	t.Run("a folder in its place", func(t *testing.T) {
		r := NewRig(t)
		if err := os.Mkdir(filepath.Join(r.Dir, FileName), 0o700); err != nil {
			t.Fatal(err)
		}
		r.Start()
		r.off(t, reasonFileUnreadable)
	})
}

// off requires that the whole feature is off for reason, and that no press does
// anything.
func (r *Rig) off(t *testing.T, reason string) {
	t.Helper()
	Within(t, r.Job.Done(), "the job's end")
	if st := r.Is(StateUnavailable, reason); st.Message == "" || st.Next == "" || !strings.Contains(st.Next, "restart") {
		t.Errorf("what the owner is told: %+v", st)
	}
	if st, err := r.Job.SignIn(Console(), "again"); !errors.Is(err, ErrUnavailable) || st.State != StateUnavailable {
		t.Errorf("a sign-in: %v, %+v", err, st)
	}
	for _, forget := range []bool{false, true} {
		if st, err := r.Job.SignOut(t.Context(), Console(), forget); !errors.Is(err, ErrUnavailable) || st.State != StateUnavailable {
			t.Errorf("a sign-out: %v, %+v", err, st)
		}
	}
	if _, ok := r.Job.Library(); ok {
		t.Error("a library is given out")
	}
	r.Asks()
}

// TestWithoutTheLock: a bridge that does not hold its data directory's lock
// reads nothing of the sign-in and presses nothing.
func TestWithoutTheLock(t *testing.T) {
	r := NewRig(t)
	r.Job = WithoutLock()
	r.off(t, reasonNoLock)
}

// TestTheFileIsTheOwnersAlone, whatever the mode of the one before it, and what
// a crash left of a write is gone at the next start.
func TestTheFileIsTheOwnersAlone(t *testing.T) {
	r := NewRig(t)
	left := filepath.Join(r.Dir, ".cloud-copy-1234.tmp")
	other := filepath.Join(r.Dir, ".upload-tokens-1234.json")
	for _, f := range []string{left, other} {
		if err := os.WriteFile(f, []byte(RecordedSecret), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r.ToActive()
	if _, err := os.Stat(left); !os.IsNotExist(err) {
		t.Errorf("what a crash left is still there: %v", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("another file went with it: %v", err)
	}
	if err := os.Remove(other); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(r.Dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != FileName {
		t.Fatalf("the directory holds %v (%v), want the one file", entries, err)
	}
	if fi, err := entries[0].Info(); runtime.GOOS != "windows" && (err != nil || fi.Mode().Perm() != 0o600) {
		t.Errorf("the file's mode is %v (%v), want 0600", fi.Mode(), err)
	}
}

// TestWhereAFolderCannotBeSynced the sign-in works all the same, with the file
// alone synced, as the upload tokens' is there: Windows.
func TestWhereAFolderCannotBeSynced(t *testing.T) {
	t.Cleanup(atomicwrite.SetSyncDirForTest(nil))
	r := NewRig(t)
	r.ToActive()
	r.Script.Answer("revoke")
	if st, err := r.Job.SignOut(t.Context(), Console(), false); err != nil || st.NotSaved {
		t.Fatalf("the sign-out: %v, %+v", err, st)
	}
	r.Rests()
	r.Is(StateSignedOut, reasonSignedOut)
	if r.File() != nil {
		t.Errorf("the file is still there: %v", r.File())
	}
}
