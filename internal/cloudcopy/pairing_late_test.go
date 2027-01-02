package cloudcopy_test

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
)

// A look at the pairings whose word comes late: an answer of the account service has made
// another sign-in of the one that it was for, or none, and that is no press.

// gap holds each look of r's that finds no file of the paired devices before it looks for one
// once more, until goOn is closed. began hears of one that has come there.
func gap(r *cloudcopy.Rig) (began <-chan struct{}, goOn chan<- struct{}) {
	here, goes := make(chan struct{}, 1), make(chan struct{})
	r.Missing(func(ctx context.Context) error {
		select {
		case here <- struct{}{}:
		default:
		}
		select {
		case <-goes:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	return here, goes
}

// aLateLook begins a look that is to find the pairing of r's phone gone, by the clock and not by
// a press, and holds it. settles lets it come to that, and returns once it is over.
func aLateLook(t *testing.T, r *cloudcopy.Rig) (settles func()) {
	t.Helper()
	r.Sure()
	began, goOn := gap(r)
	if err := os.Remove(r.Paired); err != nil {
		t.Fatal(err)
	}
	over := r.Looks()
	cloudcopy.Within(t, began, "a look at the pairings")
	return func() {
		t.Helper()
		close(goOn)
		if !over() {
			t.Error("the look was another's, and this case shows nothing")
		}
	}
}

// changesNothing requires that the late look makes nothing else of r's sign-in, for whoever
// reads it, and nothing of its file.
func changesNothing(t *testing.T, r *cloudcopy.Rig, settles func()) {
	t.Helper()
	look := func() [3]string {
		return [3]string{"the file is " + wire(t, r.File()), "whose it is reads " + wire(t, r.As(r.By).Status()), "the console reads " + wire(t, r.As(cloudcopy.Console()).Status())}
	}
	was := look()
	settles()
	for i, now := range look() {
		if now != was[i] {
			t.Errorf("after a late look %s\nand before it %s", now, was[i])
		}
	}
}

// TestALateLookGoesByTheSignInAsItIs: between a look at the pairings and its word the account
// service can answer. A place that is free by then stays free for the reason that it has, and a
// sign-in that ends already is ended by nothing else. One that has come to a grant meanwhile has
// that taken back.
func TestALateLookGoesByTheSignInAsItIs(t *testing.T) {
	t.Run("an ending whose file is not gone", anEndingWhoseFileIsNotGone) // first: its disk is every test's
	for _, c := range []struct{ name, answer, reason string }{
		{"refused", "a body that is none", "refused"},
		{"the service has it off", "ask, the service has it off", "service-off"},
	} {
		t.Run(c.name, func(t *testing.T) { aPlaceThatIsFree(t, c.answer, c.reason, false) })
		t.Run(c.name+", and one before it was forgotten", func(t *testing.T) { aPlaceThatIsFree(t, c.answer, c.reason, true) })
	}
	t.Run("an ending that is under way", anEndingThatIsUnderWay)
	t.Run("a code", func(t *testing.T) { aGrantThatCameMeanwhile(t, false) })
	t.Run("a token", func(t *testing.T) { aGrantThatCameMeanwhile(t, true) })
	t.Run("whoever waits", whoeverWaitsGoesOn)
}

// aPlaceThatIsFree: the service refuses what was asked while the look is under way, so there is
// no grant that could be taken back, and nobody is told anything. Where a sign-in before this
// one was forgotten, its file stays, and so do the words about it.
func aPlaceThatIsFree(t *testing.T, answer, reason string, forgotten bool) {
	t.Parallel()
	r, here := cloudcopy.NewRig(t), emptyHere(t)
	a, _ := r.Pair(phoneA)
	r.By = a
	left := ""
	if forgotten {
		left = "forgotten"
		r.ToActive()
		r.Script.On(cloudcopy.PathRevoke, cloudcopy.Raw(http.StatusInternalServerError, nil, ""))
		for _, forget := range []bool{false, true} {
			if _, err := r.As(a).SignOut(t.Context(), forget); err != nil {
				t.Fatal(err)
			}
			if !forget {
				r.Waits(five)
			}
		}
	} else {
		r.Start()
	}
	r.Rests()
	r.Is(cloudcopy.StateSignedOut, left)
	r.Script.Forget()

	question := r.Script.Hold(cloudcopy.PathAsk, r.Script.Said(answer))
	r.SignIn()
	cloudcopy.Within(t, question.Here, "the question for a code")
	settles := aLateLook(t, r)
	close(question.Go)
	r.Rests()
	st := r.Is(cloudcopy.StateSignedOut, reason)
	if warns := strings.Contains(st.Message, "has forgotten a sign-in"); warns != forgotten || (r.File() == nil) == forgotten {
		t.Errorf("before the look the status says %q, and the file is %v", st.Message, r.File())
	}
	changesNothing(t, r, settles)
	r.Start()
	if st := r.As(a).Status(); st.State == cloudcopy.StateUnavailable {
		t.Fatalf("after a restart the bridge says %q of the file %v", st.Message, r.File())
	}
	r.Rests()
	r.Asks("upload-grants")
	if st := r.Is(cloudcopy.StateSignedOut, left); strings.Contains(st.Message, "has forgotten a sign-in") != forgotten {
		t.Errorf("after a restart the status says %q", st.Message)
	}
	next, _ := r.Pair("the next phone")
	isFree(t, r, here, left, a, next)
}

// anEndingWhoseFileIsNotGone: the service has said that the permission is over, and the disk does
// not let go of the file yet. So the place is not free, and there is no grant any more.
func anEndingWhoseFileIsNotGone(t *testing.T) {
	r, here := cloudcopy.NewRig(t), emptyHere(t)
	a, _ := r.Pair(phoneA)
	var broken atomic.Bool
	t.Cleanup(atomicwrite.SetSyncDirForTest(func(string) error {
		if broken.Load() && r.Step() == "" {
			return errors.New("the test's disk fails")
		}
		return nil
	}))
	r.By = a
	r.ToWaiting()
	settles := aLateLook(t, r)
	broken.Store(true)
	r.Script.Answer("redeem, active", "revoke") // the first is the word that the grant is over
	r.Pass(five)
	r.Waits(five)
	r.Is(cloudcopy.StateEnding, "not-saved")
	changesNothing(t, r, settles)
	broken.Store(false)
	r.Pass(five)
	r.Rests()
	r.Asks("redeem", "revoke")
	next, _ := r.Pair("the next phone")
	isFree(t, r, here, "over", a, next)
}

// anEndingThatIsUnderWay goes on with the one request that it has made.
func anEndingThatIsUnderWay(t *testing.T) {
	t.Parallel()
	r, here := cloudcopy.NewRig(t), emptyHere(t)
	a, _ := r.Pair(phoneA)
	r.By = a
	r.ToWaiting()
	settles := aLateLook(t, r)
	r.Script.Answer("redeem, active")
	told := r.Script.Hold(cloudcopy.PathRevoke, r.Script.Recorded("revoke"))
	r.Pass(five)
	cloudcopy.Within(t, told.Here, "the word to the account service")
	r.Is(cloudcopy.StateEnding, "over")
	changesNothing(t, r, settles)
	close(told.Go)
	r.Rests()
	r.Asks("redeem", "revoke")
	next, _ := r.Pair("the next phone")
	isFree(t, r, here, "over", a, next)
}

// aGrantThatCameMeanwhile, with its token where token says so, is the sign-in of a phone that is
// not paired any more: the service is told once, of that grant.
func aGrantThatCameMeanwhile(t *testing.T, token bool) {
	t.Parallel()
	r, here := cloudcopy.NewRig(t), emptyHere(t)
	a, _ := r.Pair(phoneA)
	b, _ := r.Pair(phoneB)
	r.By = a
	r.Start()
	r.Rests()
	question := r.Script.Hold(cloudcopy.PathAsk, r.Script.Recorded("ask"))
	r.SignIn()
	cloudcopy.Within(t, question.Here, "the question for a code")
	settles := aLateLook(t, r)
	close(question.Go)
	r.Waits(five)
	r.Is(cloudcopy.StateWaiting, "")
	if token {
		r.Script.Answer("redeem, approved", "ack")
		r.Pass(five)
		r.Rests()
		r.Is(cloudcopy.StateSignedIn, "")
	}
	r.Script.Forget()
	told := r.Script.Hold(cloudcopy.PathRevoke, r.Script.Recorded("revoke"))
	settles()
	cloudcopy.Within(t, told.Here, "the word to the account service")
	if asked := r.Script.Asked(); len(asked) != 1 || asked[0].Body["grantId"] != cloudcopy.RecordedGrant || asked[0].Body["deviceSecret"] != cloudcopy.RecordedSecret {
		t.Errorf("the account service is told %+v", asked)
	}
	ends(t, r, here, told, a, b)
}

// whoeverWaitsGoesOn: what waits until the pairings can be read goes on once the service's word
// has ended the sign-in that it waits for. No look follows that would let it.
func whoeverWaitsGoesOn(t *testing.T) {
	t.Parallel()
	r := cloudcopy.NewRig(t)
	r.By, _ = r.Pair(phoneA)
	r.ToWaiting()
	question := r.Script.Hold(cloudcopy.PathRedeem, r.Script.Recorded("redeem, active"))
	r.Script.Answer("revoke")
	r.Pass(five)
	cloudcopy.Within(t, question.Here, "the question for the token")
	damaged(t, r, damages[0].does)
	r.Look()
	r.Is(cloudcopy.StateWaiting, unreadable)
	waits, goes := make(chan struct{}, 1), make(chan error, 1)
	go func() { goes <- r.StillPaired(waiter{t.Context(), waits}) }()
	cloudcopy.Within(t, waits, "a wait for the pairings")
	close(question.Go)
	if err := cloudcopy.Within(t, goes, "the end of the wait for the pairings"); err != nil {
		t.Errorf("the wait ends with %v", err)
	}
	r.Rests()
	r.Asks("redeem", "revoke")
}
