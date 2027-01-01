package cloudcopy_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
)

// waiter is a context that tells of each call that waits by it.
type waiter struct {
	context.Context
	waits chan<- struct{}
}

func (w waiter) Done() <-chan struct{} {
	select {
	case w.waits <- struct{}{}:
	default:
	}
	return w.Context.Done()
}

// TestStopThenOpen: somebody ends the bridge's permission in their account, and then opens the
// page: the bridge asks the account service whether the permission still stands, by the one
// question that is answered so however long ago the token came. Only the answer that it is over
// changes anything.
func TestStopThenOpen(t *testing.T) {
	// The question is asked by the console and by the phone whose sign-in it is.
	for _, mine := range []string{"", phoneA} {
		who := map[bool]string{true: "the console", false: mine}[mine == ""]
		signedIn := func(t *testing.T) (r *cloudcopy.Rig, a cloudcopy.Caller) { // and a phone, whose it is or not
			t.Helper()
			t.Parallel()
			r = cloudcopy.NewRig(t)
			if a, _ = r.Pair(phoneA); mine != "" {
				r.By = a
			}
			r.ToActive()
			return r, a
		}
		said := func(name string, swaps ...string) func(*cloudcopy.Rig) http.HandlerFunc {
			return func(r *cloudcopy.Rig) http.HandlerFunc { return r.Script.Said(name, swaps...) }
		}
		for _, c := range []struct {
			name   string
			answer func(*cloudcopy.Rig) http.HandlerFunc
		}{
			{"204", said("ack, again")},
			{"410 for another reason", said("ack, over", `"over"`, `"elsewhere"`)},
			{"404", said("ask, the service has it off")},
			{"409, not ready", said("ack, no token yet")},
			{"409, a newer issue", said("ack, an older issue")},
			{"429", said("ask, too often")},
			{"500", func(*cloudcopy.Rig) http.HandlerFunc { return cloudcopy.Raw(http.StatusInternalServerError, nil, "") }},
			{"none", func(*cloudcopy.Rig) http.HandlerFunc { return cloudcopy.Lost }},
		} {
			t.Run(who+"/"+c.name, func(t *testing.T) {
				r, _ := signedIn(t)
				file, before := wire(t, r.File()), wire(t, r.As(r.By).Status())
				r.Script.On(cloudcopy.PathAck, c.answer(r))
				st, err := r.As(r.By).Stands(t.Context())
				if err != nil || wire(t, st) != before {
					t.Errorf("the question is answered %s, %v, want %s", wire(t, st), err, before)
				}
				r.Rests()
				if asked := r.Script.Asked(); len(asked) != 1 || asked[0].Path != cloudcopy.PathAck || !sameJSON(t, wire(t, asked[0].Body), `{"grantId":"`+cloudcopy.RecordedGrant+`","deviceSecret":"`+cloudcopy.RecordedSecret+`","issue":4}`) {
					t.Errorf("the account service was asked %+v", asked)
				}
				r.Is(cloudcopy.StateSignedIn, "")
				if _, there := r.Job.Library(); !there || wire(t, r.File()) != file {
					t.Errorf("the bridge has a library: %t, and the file %v", there, r.File())
				}
			})
		}
		t.Run(who+"/410, over", func(t *testing.T) { // and no plan was ever made
			r, a := signedIn(t)
			r.Script.Answer("ack, over")
			told := r.Script.Hold(cloudcopy.PathRevoke, r.Script.Recorded("revoke"))
			if st, err := r.As(r.By).Stands(t.Context()); err != nil || st.State != cloudcopy.StateEnding || st.Reason != "over" {
				t.Errorf("the question is answered %+v, %v", st, err)
			}
			if _, there := r.Job.Library(); there {
				t.Error("the bridge has a library still")
			}
			cloudcopy.Within(t, told.Here, "the sign-out")
			close(told.Go)
			r.Rests()
			r.Asks("ack", "revoke")
			vacant(t, r, emptyHere(t), "over", a)
		})
		t.Run(who+"/ten at once", func(t *testing.T) {
			r, _ := signedIn(t)
			question := r.Script.Hold(cloudcopy.PathAck, r.Script.Recorded("ack, again"))
			waits, answers := make(chan struct{}, 10), make(chan error, 10)
			for i := range 10 {
				by := []cloudcopy.Caller{r.By, cloudcopy.Console()}[i%2]
				go func() {
					_, err := r.As(by).Stands(waiter{t.Context(), waits})
					answers <- err
				}()
			}
			for range 10 {
				cloudcopy.Within(t, waits, "a call that waits for the answer")
			}
			cloudcopy.Within(t, question.Here, "the question")
			close(question.Go)
			for range 10 {
				if err := cloudcopy.Within(t, answers, "the answer to a call"); err != nil {
					t.Error(err)
				}
			}
			r.Rests()
			r.Asks("ack")
			// The next question is asked no earlier than 10 seconds after this one.
			again := func(want ...string) {
				t.Helper()
				if _, err := r.As(r.By).Stands(t.Context()); err != nil {
					t.Error(err)
				}
				r.Asks(want...)
			}
			again()
			r.Hands.Move(10*time.Second - 1)
			again()
			r.Hands.Move(1)
			again("ack")
		})
		t.Run(who+"/after a restart", func(t *testing.T) {
			r, _ := signedIn(t)
			r.Start()
			r.Rests()
			if got := r.File()["issue"]; got != 4.0 {
				t.Errorf("the file has the issue %v, want 4", got)
			}
			r.Script.Answer("ack, again")
			if _, err := r.As(r.By).Stands(t.Context()); err != nil {
				t.Error(err)
			}
			if asked := r.Script.Asked(); len(asked) != 1 || asked[0].Body["issue"] != 4.0 {
				t.Errorf("the account service was asked %+v", asked)
			}
		})
		t.Run(who+"/a file without an issue", func(t *testing.T) {
			r, _ := signedIn(t)
			r.Stop()
			file := r.File()
			delete(file, "issue")
			data, err := json.Marshal(file)
			if err = errors.Join(err, os.WriteFile(filepath.Join(r.Dir, cloudcopy.FileName), data, 0o600)); err != nil {
				t.Fatal(err)
			}
			r.Start()
			r.Rests()
			if st, err := r.As(r.By).Stands(t.Context()); err != nil || st.State != cloudcopy.StateSignedIn || st.Reason != "" {
				t.Errorf("the question is answered %+v, %v", st, err)
			}
			r.Asks()
		})
		t.Run(who+"/after a sign-out", func(t *testing.T) { // whose press came before the answer was read
			t.Parallel()
			r := cloudcopy.NewRig(t)
			b, _ := r.Pair(phoneB)
			a, _ := r.Pair(phoneA)
			if mine != "" {
				r.By = a
			}
			by, late, out := r.By, r.Late(), make(chan error, 1)
			r.ToActive()
			r.Script.Answer("ack, over", "revoke")
			late(cloudcopy.PathAck, func() {
				gone, leave := context.WithCancel(t.Context())
				leave() // whoever presses waits for no write
				_, err := r.As(by).SignOut(gone, false)
				out <- err
			})
			_, err := r.As(by).Stands(t.Context())
			if err = errors.Join(err, cloudcopy.Within(t, out, "the answer to the sign-out")); err != nil {
				t.Error(err)
			}
			frees(t, r)
			r.Asks("ack", "revoke")
			isFree(t, r, emptyHere(t), "signed-out", a, b) // and not for what the late answer said
			r.Asks("upload-grants")
		})
	}
	t.Run("after another sign-in", anAnswerAfterAnotherSignIn)
	t.Run("no later than 10 seconds", anAnswerThatIsLate)
	t.Run("nobody to ask about", nobodyToAskAbout)
	t.Run("the page's reads", thePagesReads)
}

// anAnswerAfterAnotherSignIn: the answer to the question about one sign-in comes once another
// one is there, and does nothing to it.
func anAnswerAfterAnotherSignIn(t *testing.T) {
	t.Parallel()
	r, here := cloudcopy.NewRig(t), emptyHere(t)
	a, _ := r.Pair(phoneA)
	b, _ := r.Pair(phoneB)
	r.By = a
	r.ToActive()
	question := r.Script.Hold(cloudcopy.PathAck, r.Script.Recorded("ack, over"))
	type answer struct {
		st  cloudcopy.Status
		err error
	}
	first := make(chan answer, 1)
	r.Back(func() { // the call itself answers only once the other sign-in is there
		signsOut(t, r, r.As(cloudcopy.Console()))
		r.By = b
		r.Script.On(cloudcopy.PathAsk, r.Script.Recorded("ask", cloudcopy.RecordedGrant, grantB))
		r.Script.Answer("redeem, approved", "ack")
		r.SignIn()
		r.Waits(five)
		r.Pass(five)
		r.Rests()
	})
	waits, end := make(chan struct{}, 1), make(chan struct{})
	go func() {
		ctx, cancel := context.WithCancel(t.Context())
		go func() { <-end; cancel() }() // somebody closes the page
		st, err := r.As(a).Stands(waiter{ctx, waits})
		first <- answer{st, err}
	}()
	cloudcopy.Within(t, waits, "a call that waits for the answer")
	cloudcopy.Within(t, question.Here, "the question")
	close(end)
	if got := cloudcopy.Within(t, first, "the answer to the call"); got.err != cloudcopy.ErrNotYours || wire(t, got.st) != another {
		t.Errorf("the question about the sign-in before is answered %s, %v", wire(t, got.st), got.err)
	}
	close(question.Go)
	r.Is(cloudcopy.StateSignedIn, "")
	r.Asks("ack", "revoke", "upload-grants", "redeem", "ack")
	refused(t, "once another is signed in", r.As(a), here)
	if r.File()["grantId"] != grantB {
		t.Errorf("the file is %v", r.File())
	}
}

// anAnswerThatIsLate: a page that waits for one is told after 10 seconds what is known then.
func anAnswerThatIsLate(t *testing.T) {
	t.Parallel()
	r := cloudcopy.NewRig(t)
	r.By, _ = r.Pair(phoneA)
	r.ToActive()
	question := r.Script.Hold(cloudcopy.PathAck, r.Script.Recorded("ack, again"))
	start := time.Now()
	st, err := r.As(r.By).Stands(t.Context())
	if took := time.Since(start); err != nil || st.State != cloudcopy.StateSignedIn || st.Reason != "" || took < 10*time.Second {
		t.Errorf("after %v the question is answered %+v, %v", took, st, err)
	}
	close(question.Go)
	r.Rests()
	r.Asks("ack")
}

// nobodyToAskAbout: without a sign-in that is good nobody is asked, and nothing is asked for a
// phone about another's.
func nobodyToAskAbout(t *testing.T) {
	t.Parallel()
	r := cloudcopy.NewRig(t)
	a, _ := r.Pair(phoneA)
	b, _ := r.Pair(phoneB)
	r.By = a
	r.Start()
	r.Rests()
	asks := func(by cloudcopy.Caller, want error, state string) {
		t.Helper()
		st, err := r.As(by).Stands(t.Context())
		if !errors.Is(err, want) || st.State != state {
			t.Errorf("the question is answered %+v, %v, want %q, %v", st, err, state, want)
		}
		r.Asks()
	}
	for _, by := range []cloudcopy.Caller{a, b, cloudcopy.Console()} {
		asks(by, nil, cloudcopy.StateSignedOut)
	}
	r.ToWaiting()
	asks(a, nil, cloudcopy.StateWaiting)
	asks(cloudcopy.Console(), nil, cloudcopy.StateWaiting)
	asks(b, cloudcopy.ErrNotYours, "")
	r.Script.Answer("redeem, approved", "ack")
	r.Pass(five)
	r.Rests()
	r.Asks("redeem", "ack")
	asks(b, cloudcopy.ErrNotYours, "")
	told := r.Script.Hold(cloudcopy.PathRevoke, r.Script.Recorded("revoke"))
	if _, err := r.As(a).SignOut(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	cloudcopy.Within(t, told.Here, "the end of the permission")
	r.Script.Forget()
	asks(a, nil, cloudcopy.StateEnding)
	close(told.Go)
}

// thePagesReads ask nobody: only the page's one question does.
func thePagesReads(t *testing.T) {
	t.Parallel()
	r := cloudcopy.NewRig(t)
	r.ToActive()
	c := newConsole(t, r.Job, nil)
	for range 2 {
		for _, route := range routes {
			if route.method == http.MethodGet {
				c.send(route.method, "/api/cloud-copy/"+route.route, "", "")
			}
		}
	}
	r.Asks()
	r.Script.Answer("ack, over", "revoke")
	c.says("stands", "{}", http.StatusOK, cloudcopy.StateEnding)
	r.Rests()
	r.Asks("ack", "revoke")
	if st := c.says("status", "", http.StatusOK, cloudcopy.StateSignedOut); st["reason"] != "over" {
		t.Errorf("the page reads %v", st)
	}
	c.says("stands", "{}", http.StatusOK, cloudcopy.StateSignedOut)
	r.Asks()
}
