package cloudcopy_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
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

// stood is what a call of Stands answers.
type stood struct {
	st  cloudcopy.Status
	err error
}

// opens has by ask whether the permission stands, as the page does once somebody opens it, and
// comes back when that call waits for its answer: for wait at the longest, which the test alone
// ends.
func opens(t *testing.T, r *cloudcopy.Rig, by cloudcopy.Caller) (answers <-chan stood, wait cloudcopy.Patience) {
	t.Helper()
	waits, heard := r.Hands.Patient(), make(chan stood, 1)
	go func() {
		st, err := r.As(by).Stands(t.Context())
		heard <- stood{st, err}
	}()
	return heard, cloudcopy.Within(t, waits, "the wait for the answer")
}

// inVain has r's caller ask whether the permission stands, which question answers later than
// anybody waits for it, or which nobody asks yet where that is nil: what the bridge says after
// those ten seconds.
func inVain(t *testing.T, r *cloudcopy.Rig, question *cloudcopy.Held) cloudcopy.Status {
	t.Helper()
	answers, wait := opens(t, r, r.By)
	if question != nil {
		cloudcopy.Within(t, question.Here, "the question")
	}
	r.Sure()
	if wait.Most != 10*time.Second || len(answers) != 0 {
		t.Errorf("the answer is waited for %v at the longest, and there are %d before that", wait.Most, len(answers))
	}
	r.Hands.Move(wait.Most)
	wait.Over <- r.Hands.Now()
	got := cloudcopy.Within(t, answers, "what the bridge says after ten seconds")
	if got.err != nil {
		t.Error(got.err)
	}
	return got.st
}

// isOut is whether st says to a page that the question whether the permission stands is out.
func isOut(t *testing.T, st cloudcopy.Status) bool {
	t.Helper()
	var read struct{ Checking bool }
	if err := json.Unmarshal([]byte(wire(t, st)), &read); err != nil {
		t.Fatal(err)
	}
	return read.Checking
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
		// The answer comes once nobody waits for it any more. Until then the bridge says that the
		// question is out, to whoever may read of the sign-in, and no reading asks a second one.
		for _, c := range []struct {
			name   string
			answer func(*cloudcopy.Rig) http.HandlerFunc
			ends   bool
		}{
			{"410, over", said("ack, over"), true},
			{"204", said("ack, again"), false},
			{"none", func(*cloudcopy.Rig) http.HandlerFunc { return cloudcopy.Lost }, false},
		} {
			t.Run(who+"/after fifteen seconds/"+c.name, func(t *testing.T) {
				r, a := signedIn(t)
				b, _ := r.Pair(phoneB)
				question := r.Script.Hold(cloudcopy.PathAck, c.answer(r))
				told := r.Script.Hold(cloudcopy.PathRevoke, r.Script.Recorded("revoke"))
				says := func(when string, st cloudcopy.Status, state, reason string, out bool) {
					t.Helper()
					if st.State != state || st.Reason != reason || isOut(t, st) != out {
						t.Errorf("%s the bridge says %s, want %q for %q, and that the question is out: %t", when, wire(t, st), state, reason, out)
					}
				}
				says("after ten seconds", inVain(t, r, question), cloudcopy.StateSignedIn, "", true)
				r.Hands.Move(5 * time.Second)
				for _, by := range []cloudcopy.Caller{r.By, cloudcopy.Console()} {
					says("after fifteen", r.As(by).Status(), cloudcopy.StateSignedIn, "", true)
				}
				if got := wire(t, r.As(b).Status()); got != another {
					t.Errorf("another phone reads %s", got)
				}
				close(question.Go)
				if !c.ends {
					r.Rests()
					says("once it is answered", r.As(r.By).Status(), cloudcopy.StateSignedIn, "", false)
					r.Asks("ack")
					return
				}
				cloudcopy.Within(t, told.Here, "the sign-out")
				says("once it is answered", r.As(r.By).Status(), cloudcopy.StateEnding, "over", false)
				close(told.Go)
				r.Rests()
				says("at the end", r.As(r.By).Status(), cloudcopy.StateSignedOut, "over", false)
				r.Asks("ack", "revoke")
				vacant(t, r, emptyHere(t), "over", a, b)
			})
		}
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
	for _, who := range []string{"the console", phoneA} {
		t.Run(who+"/a pairing that is gone", func(t *testing.T) { aPairingThatIsGone(t, who) })
	}
	t.Run("pairings that nobody can read", aQuestionWaitsForThePairings)
	t.Run("the console's own, whose pairing nobody looks for", nobodyLooksForTheConsole)
}

// aPairingThatIsGone by the time who opens the page: another process ended it, and the clock's
// next look is still to come. The bridge looks before it asks. So the account service hears of
// the end alone, and whoever waits for the answer reads of that.
func aPairingThatIsGone(t *testing.T, who string) {
	t.Parallel()
	r, here := cloudcopy.NewRig(t), emptyHere(t)
	r.By, _ = r.Pair(phoneA)
	r.ToActive()
	removed(t, r)
	told, by := r.Script.Hold(cloudcopy.PathRevoke, r.Script.Recorded("revoke")), cloudcopy.Console()
	if who == phoneA {
		by = r.By
	}
	answers, _ := opens(t, r, by)
	got := cloudcopy.Within(t, answers, "what the page reads")
	if got.err != nil || got.st.State != cloudcopy.StateEnding || got.st.Reason != unpaired || isOut(t, got.st) {
		t.Errorf("the page reads %s, %v, want %q for %q", wire(t, got.st), got.err, cloudcopy.StateEnding, unpaired)
	}
	if asked := r.Script.Paths(); slices.Contains(asked, "ack") {
		t.Fatalf("for a phone that is paired no more the account service was asked %q", asked)
	}
	cloudcopy.Within(t, told.Here, "the word to the account service")
	close(told.Go)
	frees(t, r)
	r.Asks("revoke")
	over(t, r, here, r.By)
}

// aQuestionWaitsForThePairings that nobody can read since the last look at them: it is out for
// that long, and is asked once they can be read.
func aQuestionWaitsForThePairings(t *testing.T) {
	t.Parallel()
	r := cloudcopy.NewRig(t)
	r.By, _ = r.Pair(phoneA)
	r.ToActive()
	r.Sure()
	mend := damaged(t, r, damages[0].does)
	if st := inVain(t, r, nil); st.State != cloudcopy.StateSignedIn || st.Reason != unreadable || !isOut(t, st) {
		t.Errorf("after ten seconds the bridge says %s, want %q for %q, and that the question is out", wire(t, st), cloudcopy.StateSignedIn, unreadable)
	}
	r.Asks()
	r.Script.Answer("ack, again")
	mend()
	r.Look()
	r.Rests()
	r.Asks("ack")
	if isOut(t, r.Is(cloudcopy.StateSignedIn, "")) {
		t.Error("the question is out once it is answered")
	}
}

// nobodyLooksForTheConsole, whose sign-in has no pairing behind it: its question waits for no
// list of the paired devices, and nobody reads one for it.
func nobodyLooksForTheConsole(t *testing.T) {
	t.Parallel()
	r := cloudcopy.NewRig(t)
	r.Pair(phoneA)
	r.ToActive()
	r.Missing(func(context.Context) error { t.Error("somebody looked for a pairing"); return nil }) // as any look would find now
	if err := os.Remove(r.Paired); err != nil {
		t.Fatal(err)
	}
	r.Script.Answer("ack, again")
	answers, _ := opens(t, r, r.By)
	got := cloudcopy.Within(t, answers, "the answer to the question")
	if got.err != nil || got.st.State != cloudcopy.StateSignedIn || got.st.Reason != "" || isOut(t, got.st) {
		t.Errorf("the question is answered %s, %v", wire(t, got.st), got.err)
	}
	r.Rests()
	r.Asks("ack")
	r.LooksNever()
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
	first := make(chan stood, 1)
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
		first <- stood{st, err}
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

// anAnswerThatIsLate: a page that waits for one is told after 10 seconds what is known then, and
// not once the question itself is given up, which takes three times as long. Here the real clock
// runs; that the wait is of 10 seconds exactly is inVain's.
func anAnswerThatIsLate(t *testing.T) {
	t.Parallel()
	r := cloudcopy.NewRig(t)
	r.By, _ = r.Pair(phoneA)
	r.ToActive()
	question := r.Script.Hold(cloudcopy.PathAck, r.Script.Recorded("ack, again"))
	start := time.Now()
	st, err := r.As(r.By).Stands(t.Context())
	if took := time.Since(start); err != nil || st.State != cloudcopy.StateSignedIn || st.Reason != "" || !isOut(t, st) || took < 10*time.Second || took > 25*time.Second {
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
	r.Script.Answer("ack, over")
	told := r.Script.Hold(cloudcopy.PathRevoke, r.Script.Recorded("revoke"))
	c.says("stands", "{}", http.StatusOK, cloudcopy.StateEnding)
	cloudcopy.Within(t, told.Here, "the word to the account service")
	close(told.Go)
	r.Rests()
	r.Asks("ack", "revoke")
	if st := c.says("status", "", http.StatusOK, cloudcopy.StateSignedOut); st["reason"] != "over" {
		t.Errorf("the page reads %v", st)
	}
	c.says("stands", "{}", http.StatusOK, cloudcopy.StateSignedOut)
	r.Asks()
}
