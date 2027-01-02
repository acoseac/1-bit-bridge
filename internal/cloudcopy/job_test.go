package cloudcopy

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// TestTheWholeWay goes from the button to a good token and back, over every
// answer the service gives on the way that only means "ask again".
func TestTheWholeWay(t *testing.T) {
	r := NewRig(t)
	r.Start()
	r.Rests()
	r.Is(StateSignedOut, "")
	r.Asks() // nothing, before somebody pressed

	r.Script.Answer("ask")
	r.SignIn()
	r.Waits(5 * time.Second)
	st := r.Is(StateWaiting, "")
	if st.Code != RecordedCode || st.CodeExpiresAt == nil || !st.CodeExpiresAt.Equal(time.Date(2000, 1, 1, 0, 10, 0, 0, time.UTC)) {
		t.Errorf("the code and until when it is good: %+v", st)
	}
	if asked := r.Script.Asked(); len(asked) != 1 || asked[0].Body["name"] != RecordedName {
		t.Errorf("the asking was %+v, want one under this bridge's name", asked)
	}
	r.Asks("upload-grants")

	r.Script.Answer("redeem, nobody has decided", "redeem, the library does not run", "redeem, the library is busy",
		"redeem, the host has failed", "redeem, at once again", "redeem, approved", "ack")
	r.Pass(5 * time.Second)
	r.Waits(5 * time.Second)
	r.Is(StateWaiting, "")
	r.Pass(5 * time.Second)
	r.Waits(5 * time.Second)
	r.Is(StateFetching, reasonLibraryOff) // it says so of an owner who has approved
	r.Pass(5 * time.Second)
	r.Waits(5 * time.Second)
	r.Is(StateFetching, reasonBusy)
	r.Pass(5 * time.Second)
	r.Waits(7500 * time.Millisecond)
	r.Is(StateFetching, reasonFailing)
	r.Pass(7500 * time.Millisecond)
	r.Waits(tooOften)
	r.Is(StateFetching, reasonBusy)
	if _, ok := r.Job.Library(); ok {
		t.Error("the library is given out with no token in it")
	}
	r.Pass(tooOften)
	r.Rests()
	st = r.Is(StateSignedIn, "")
	if st.LibraryName != RecordedLibrary || st.LibraryURL != RecordedURL || st.Code != "" || st.NotSaved {
		t.Errorf("signed in: %+v", st)
	}
	lib, ok := r.Job.Library()
	if !ok || lib.URL != RecordedURL || lib.Token.Reveal() != RecordedToken {
		t.Errorf("the library is %+v, %v", lib, ok)
	}
	asked := r.Script.Asked()
	for _, a := range asked {
		if a.Body["grantId"] != RecordedGrant || a.Body["deviceSecret"] != RecordedSecret {
			t.Errorf("%s was asked with %v, want the grant and its secret", a.Path, a.Body)
		}
	}
	if last := asked[len(asked)-1]; last.Body["issue"] != 4.0 {
		t.Errorf("the ack names the issue %v, want 4 as it came", last.Body["issue"])
	}
	r.Asks("redeem", "redeem", "redeem", "redeem", "redeem", "redeem", "ack")
	if r.Step() != stepActive {
		t.Errorf("the file's step is %q", r.Step())
	}

	r.Script.Answer("revoke")
	if _, err := r.Job.SignOut(t.Context(), Console(), false); err != nil {
		t.Fatal(err)
	}
	r.Rests()
	r.Is(StateSignedOut, reasonSignedOut)
	r.Asks("revoke")
	if r.File() != nil {
		t.Errorf("the file is there after a sign-out: %v", r.File())
	}
}

// TestNothingIsAskedByAStart: a start asks nothing of its own, whether the
// bridge is signed in or not.
func TestNothingIsAskedByAStart(t *testing.T) {
	r := NewRig(t)
	r.Start()
	r.Rests()
	r.Asks()
	r.ToActive()
	r.Start()
	r.Rests()
	r.Asks()
	r.Is(StateSignedIn, "")
	if lib, ok := r.Job.Library(); !ok || lib.Token.Reveal() != RecordedToken {
		t.Error("a signed-in bridge has no library after its restart")
	}
}

// TestTheOnePlaceStaysTaken: a second sign-in is refused from the moment the
// first one asks until its end is confirmed, after a restart too.
func TestTheOnePlaceStaysTaken(t *testing.T) {
	r := NewRig(t)
	refused := func(when string) {
		t.Helper()
		press := r.Job.press
		if _, err := r.Job.SignIn(Console(), "another"); !errors.Is(err, ErrTaken) {
			t.Fatalf("%s: a second sign-in answers %v, want %v", when, err, ErrTaken)
		}
		if r.Job.press != press {
			t.Fatalf("%s: the refused sign-in was a press", when)
		}
	}
	r.Start()
	r.Rests()
	held := r.Script.Hold(PathAsk, r.Script.Recorded("ask"))
	r.SignIn()
	Within(t, held.Here, "the asking")
	refused("while the first one is asked for")
	close(held.Go)
	r.Waits(5 * time.Second)
	refused("while the code waits")
	r.Start()
	r.Waits(5 * time.Second)
	refused("while the code waits, after a restart")
	r.Script.Answer("redeem, approved")
	r.Script.On(PathAck, Lost)
	r.Pass(5 * time.Second)
	r.Waits(minWait)
	refused("while the token waits for its ack")
	r.Script.Answer("ack")
	r.Pass(minWait)
	r.Rests()
	refused("while the bridge is signed in")
	r.Start()
	r.Rests()
	refused("while the bridge is signed in, after a restart")
	r.Script.On(PathRevoke, Lost)
	if _, err := r.Job.SignOut(t.Context(), Console(), false); err != nil {
		t.Fatal(err)
	}
	r.Waits(minWait)
	refused("while nobody has confirmed the sign-out")
	r.Start()
	r.Waits(minWait)
	refused("while nobody has confirmed the sign-out, after a restart")
	r.Script.Answer("revoke")
	r.Pass(minWait)
	r.Rests()
	r.Script.Answer("ask")
	r.SignIn()
}

// TestARevokeThatFailsForgetsNothing: whatever keeps the service from saying
// that a permission is over, the bridge keeps what can end it, says that the
// permission is still there, and tries again.
func TestARevokeThatFailsForgetsNothing(t *testing.T) {
	r := NewRig(t)
	r.ToActive()
	gone := func(body string) http.HandlerFunc {
		return Raw(http.StatusGone, map[string]string{"Content-Type": "text/html"}, body)
	}
	r.Script.On(PathRevoke, Lost, Raw(http.StatusInternalServerError, nil, ""), Raw(http.StatusNotFound, nil, "404 page not found\n"),
		Raw(http.StatusOK, nil, "{}"), gone("<h1>Gone</h1>"), gone(`{"error":"expired"}`), Raw(http.StatusServiceUnavailable, nil, ""))
	st, err := r.Job.SignOut(t.Context(), Console(), false)
	if err != nil || st.State != StateEnding {
		t.Fatalf("the sign-out: %v, %+v", err, st)
	}
	if _, ok := r.Job.Library(); ok {
		t.Error("the token is given out after a sign-out was asked")
	}
	wait := minWait
	for i, reason := range []string{reasonUnreachable, reasonFailing, reasonFailing, reasonFailing, reasonFailing, reasonFailing, reasonBusy} {
		r.Waits(wait)
		st := r.Is(StateEnding, reason)
		if !strings.Contains(st.Message, "may still exist in your account") || !strings.Contains(st.Next, "tries again") || st.NotSaved || !st.MayForget {
			t.Errorf("answer %d: %+v", i, st)
		}
		if f := r.File(); f["step"] != stepEnding || f["deviceSecret"] != RecordedSecret || f["uploadToken"] != nil {
			t.Fatalf("answer %d: the file holds %v, want what ends the permission and no token", i, f)
		}
		if i == 6 {
			r.Script.Answer("revoke")
		}
		r.Pass(wait)
		wait = wait * 3 / 2
	}
	r.Rests()
	r.Is(StateSignedOut, reasonSignedOut)
	r.Asks("revoke", "revoke", "revoke", "revoke", "revoke", "revoke", "revoke", "revoke")
}

// TestForgettingIsAPressOfItsOwn: a bridge that cannot reach the service
// forgets a sign-in only when it is told to in so many words, once a sign-out
// is under way, and says that the permission may still be in the account: after
// a restart too, from a file that holds neither the grant nor a secret.
func TestForgettingIsAPressOfItsOwn(t *testing.T) {
	r := NewRig(t)
	r.ToActive()
	if st, err := r.Job.SignOut(t.Context(), Console(), true); !errors.Is(err, ErrNotEnding) || st.State != StateSignedIn || st.MayForget {
		t.Fatalf("forgetting with no sign-out before it: %v, %+v", err, st)
	}
	r.Script.On(PathRevoke, Lost)
	if _, err := r.Job.SignOut(t.Context(), Console(), false); err != nil {
		t.Fatal(err)
	}
	r.Waits(minWait)
	r.Asks("revoke")
	st, err := r.Job.SignOut(t.Context(), Console(), true)
	if err != nil || st.State != StateSignedOut || st.Reason != reasonForgotten || st.MayForget {
		t.Fatalf("forgetting: %v, %+v", err, st)
	}
	saysSo(t, st)
	r.Rests()
	r.Asks()
	r.Stop()
	r.onlyForgotten()
	r.Start()
	r.Rests()
	r.Asks()
	saysSo(t, r.Is(StateSignedOut, reasonForgotten))
}

// saysSo requires the words for a sign-in that was forgotten.
func saysSo(t *testing.T, st Status) {
	t.Helper()
	if !strings.Contains(st.Message, "may still exist in your account") || !strings.Contains(st.Next, "Remove this bridge in your 1-bit Cloud account") {
		t.Errorf("what is said of the permission: %+v", st)
	}
}

// onlyForgotten requires that the file says that a sign-in was forgotten, and
// holds nothing of it or of another.
func (r *Rig) onlyForgotten() {
	r.t.Helper()
	f := r.File()
	delete(f, "reason")
	if want := map[string]any{"version": 1.0, "step": "", "forgotten": true}; !maps.Equal(f, want) {
		r.t.Errorf("the file holds %v, want %v", f, want)
	}
}

// TestAForgottenSignInOutlivesTheNextThatFails: what was forgotten is said, on
// the disk and by the status, until a new sign-in is confirmed.
func TestAForgottenSignInOutlivesTheNextThatFails(t *testing.T) {
	forgotten := func(t *testing.T) *Rig {
		r := NewRig(t)
		r.ToActive()
		r.Script.On(PathRevoke, Lost)
		if _, err := r.Job.SignOut(t.Context(), Console(), false); err != nil {
			t.Fatal(err)
		}
		r.Waits(minWait)
		if _, err := r.Job.SignOut(t.Context(), Console(), true); err != nil {
			t.Fatal(err)
		}
		r.Rests()
		r.Script.Forget()
		return r
	}
	t.Run("the service turns the asking down", func(t *testing.T) {
		r := forgotten(t)
		r.Script.Answer("ask, the service has it off")
		r.SignIn()
		r.Rests()
		saysSo(t, r.Is(StateSignedOut, reasonServiceOff))
		r.onlyForgotten()
	})
	t.Run("given up while asking", func(t *testing.T) {
		r := forgotten(t)
		r.Script.Answer("ask, too often")
		r.SignIn()
		r.Waits(tooOften)
		saysSo(t, r.Is(StateAsking, reasonBusy))
		if _, err := r.Job.SignOut(t.Context(), Console(), false); err != nil {
			t.Fatal(err)
		}
		r.Rests()
		saysSo(t, r.Is(StateSignedOut, reasonForgotten))
		r.onlyForgotten()
	})
	t.Run("a restart, with a disk that takes nothing more", func(t *testing.T) {
		if !atomicwrite.HasDirectoryBarrier() {
			t.Skip("this system cannot sync a folder")
		}
		r := forgotten(t)
		r.Stop()
		t.Cleanup(atomicwrite.SetSyncDirForTest(func(string) error { return errors.New("no room") }))
		r.Start()
		r.Waits(minWait)
		if st := r.Job.Status(Console()); !st.NotSaved {
			t.Errorf("a file whose sync may have failed is taken for saved: %+v", st)
		}
		if _, err := r.Job.SignIn(Console(), RecordedName); !errors.Is(err, ErrTaken) {
			t.Errorf("a sign-in before the disk has it: %v", err)
		}
	})
	waiting := func(t *testing.T) *Rig {
		r := forgotten(t)
		r.Script.Answer("ask")
		r.SignIn()
		r.Waits(5 * time.Second)
		r.Start() // from the file
		r.Waits(5 * time.Second)
		if f := r.File(); f["step"] != stepWaiting || f["forgotten"] != true {
			t.Fatalf("the file of the new sign-in: %v", f)
		}
		saysSo(t, r.Is(StateWaiting, ""))
		return r
	}
	t.Run("signed out before it is approved", func(t *testing.T) {
		r := waiting(t)
		r.Script.Answer("revoke")
		if _, err := r.Job.SignOut(t.Context(), Console(), false); err != nil {
			t.Fatal(err)
		}
		r.Rests()
		saysSo(t, r.Is(StateSignedOut, reasonSignedOut))
		r.onlyForgotten()
	})
	t.Run("confirmed", func(t *testing.T) {
		r := waiting(t)
		r.Script.Answer("redeem, approved", "ack")
		r.Pass(5 * time.Second)
		r.Rests()
		if f := r.File(); f["step"] != stepActive || f["forgotten"] != nil {
			t.Errorf("the file of the confirmed one: %v", f)
		}
	})
}

// TestTheServiceTurnsTheAskingDown: a 400 and a 404 to the asking end the
// sign-in at once, and leave its place free, since there is no grant.
func TestTheServiceTurnsTheAskingDown(t *testing.T) {
	for name, reason := range map[string]string{"a body that is none": reasonRefused, "ask, the service has it off": reasonServiceOff} {
		t.Run(name, func(t *testing.T) {
			r := NewRig(t)
			r.Start()
			r.Rests()
			r.Script.Answer(name)
			r.SignIn()
			r.Rests()
			if st := r.Is(StateSignedOut, reason); st.Message == "" || st.Next == "" {
				t.Errorf("no words for it: %+v", st)
			}
			r.Asks("upload-grants")
			if r.File() != nil {
				t.Errorf("a file for no grant: %v", r.File())
			}
			r.Script.Answer("ask")
			r.SignIn()
			r.Waits(5 * time.Second)
		})
	}
}

// TestAskingKeepsToTheWaitItWasGiven: a sign-in the service puts off waits as
// long as it was told to, and pressing sign-out and sign-in again asks no
// sooner.
func TestAskingKeepsToTheWaitItWasGiven(t *testing.T) {
	for name, wait := range map[string]time.Duration{"ask, too often": tooOften, "ask, too many wait": time.Minute} {
		t.Run(name, func(t *testing.T) {
			r := NewRig(t)
			r.Start()
			r.Rests()
			r.Script.Answer(name)
			r.SignIn()
			r.Waits(wait)
			r.Is(StateAsking, reasonBusy)
			r.Asks("upload-grants")
			if st, err := r.Job.SignOut(t.Context(), Console(), false); err != nil || st.State != StateSignedOut || st.NotSaved {
				t.Fatalf("a sign-out while asking: %v, %+v", err, st)
			}
			r.Rests()
			r.Hands.Move(wait - 10*time.Second)
			r.SignIn()
			r.Waits(10 * time.Second)
			r.Is(StateAsking, reasonBusy)
			r.Asks()
			r.Script.Answer("ask")
			r.Pass(10 * time.Second)
			r.Waits(5 * time.Second)
			r.Asks("upload-grants")
		})
	}
}

// TestACodeThatRanOutIsAskedAboutAllTheSame: an approval in the last second
// gives ten more minutes for the fetching, and this bridge's clock may be
// wrong: only the service ends the wait.
func TestACodeThatRanOutIsAskedAboutAllTheSame(t *testing.T) {
	r := NewRig(t)
	r.ToWaiting()
	r.Script.Answer("redeem, nobody has decided")
	r.Pass(11 * time.Minute)
	r.Waits(5 * time.Second)
	st := r.Is(StateWaiting, reasonCodeExpired)
	if st.Code != "" || st.CodeExpiresAt != nil || !strings.Contains(st.Next, "clock") {
		t.Errorf("a code that ran out: %+v", st)
	}
	r.Script.Answer("redeem, approved", "ack")
	r.Pass(5 * time.Second)
	r.Rests()
	r.Is(StateSignedIn, "")
}

// TestALibraryAddressThatIsNotTrustedEndsTheSignIn, and its permission with it.
func TestALibraryAddressThatIsNotTrustedEndsTheSignIn(t *testing.T) {
	r := NewRig(t)
	r.ToWaiting()
	r.Script.On(PathRedeem, Raw(http.StatusOK, nil,
		`{"libraryURL":"http://t2e351ff6a2.cloud.example","libraryName":"Ada","uploadToken":"raw-upload-token-1","issue":4}`))
	r.Script.Answer("revoke")
	r.Pass(5 * time.Second)
	r.Rests()
	r.Is(StateSignedOut, reasonBadAddress)
	r.Asks("redeem", "revoke")
}

// TestAnAnswerThatIsNoneIsAskedForAgain: a 201 or a 200 that lacks what it has
// to hold, or is no JSON, moves nothing on, and each wait is longer.
func TestAnAnswerThatIsNoneIsAskedForAgain(t *testing.T) {
	r := NewRig(t)
	r.Start()
	r.Rests()
	grant := r.Script.need("ask").Response
	broken := []string{"", "<html>", "null", "[]", "{}", grant + grant,
		strings.Replace(grant, RecordedSecret, "", 1), strings.Replace(grant, RecordedGrant, "a b", 1),
		strings.Replace(grant, RecordedCode, "<b>N4KB</b>", 1), strings.Replace(grant, "2000-01-01T00:10:00Z", "soon", 1),
		strings.Replace(grant, `"pollSeconds":5`, `"pollSeconds":"5"`, 1)}
	answers := make([]http.HandlerFunc, len(broken))
	for i, body := range broken {
		answers[i] = Raw(http.StatusCreated, nil, body)
	}
	r.Script.On(PathAsk, answers...)
	r.SignIn()
	wait := minWait
	for i := range broken {
		r.Waits(wait)
		r.Is(StateAsking, reasonFailing)
		if r.File() != nil {
			t.Fatalf("%q was saved as a grant: %v", broken[i], r.File())
		}
		if i == len(broken)-1 {
			r.Script.Answer("ask")
		}
		r.Pass(wait)
		wait = min(wait*3/2, maxWait)
	}
	r.Waits(5 * time.Second)

	token := r.Script.need("redeem, approved").Response
	r.Script.On(PathRedeem, Raw(http.StatusOK, nil, ""), Raw(http.StatusOK, nil, "{}"),
		Raw(http.StatusOK, nil, strings.Replace(token, RecordedToken, "", 1)),
		Raw(http.StatusOK, nil, strings.Replace(token, `,"issue":4`, "", 1)),
		Raw(http.StatusOK, nil, strings.Replace(token, `"issue":4`, `"issue":4.5`, 1)),
		r.Script.Recorded("redeem, approved"))
	r.Script.Answer("ack")
	r.Pass(5 * time.Second)
	wait = minWait
	for range 5 {
		r.Waits(wait)
		r.Is(StateWaiting, reasonFailing)
		if r.Step() != stepWaiting {
			t.Fatalf("a broken answer was saved: %v", r.File())
		}
		r.Pass(wait)
		wait = wait * 3 / 2
	}
	r.Rests()
	r.Is(StateSignedIn, "")
}

// TestTheWaitsAfterFailuresGrowToALimit: a service that is away is asked less
// and less often, and never less than every five minutes.
func TestTheWaitsAfterFailuresGrowToALimit(t *testing.T) {
	r := NewRig(t)
	r.ToWaiting()
	r.Script.On(PathRedeem, Lost)
	r.Pass(5 * time.Second)
	last, asked := time.Duration(0), 0
	for elapsed := time.Duration(0); elapsed < 3*time.Hour; elapsed += last {
		wait := Within(t, r.Hands.waits, "the next wait")
		if wait < last || wait < minWait || wait > maxWait || (wait == last && wait != maxWait) {
			t.Fatalf("a wait of %v after one of %v", wait, last)
		}
		last = wait
		asked++
		r.Is(StateWaiting, reasonUnreachable)
		r.Pass(wait)
	}
	if last != maxWait || asked > 50 {
		t.Errorf("after three hours the wait is %v, with %d requests made", last, asked)
	}
	r.Waits(maxWait)
	r.Script.Answer("redeem, nobody has decided")
	r.Pass(maxWait)
	r.Waits(5 * time.Second)
	r.Script.On(PathRedeem, Lost)
	r.Pass(5 * time.Second)
	r.Waits(minWait) // an answer starts them afresh
}

// TestALateAnswerChangesNothing: an answer that was on its way when the
// sign-out was pressed belongs to what is over. The transport here hands the
// answer over all the same, after the press, as a race would.
func TestALateAnswerChangesNothing(t *testing.T) {
	r := NewRig(t)
	late := &pressingTransport{base: r.Script.Trusting()}
	r.Start()
	r.Rests()
	r.Job.client.http.Transport = late
	r.Script.Answer("ask", "redeem, approved", "ack", "revoke")
	signOut := func() {
		if _, err := r.Job.signOut(Console(), false); err != nil {
			t.Error(err)
		}
	}

	late.on(PathAsk, signOut)
	r.SignIn()
	r.Rests()
	r.Is(StateSignedOut, "")
	r.Asks("upload-grants")
	if r.File() != nil {
		t.Errorf("a grant whose sign-in was given up is kept: %v", r.File())
	}

	// The first sign-in's answer comes once a second one is under way.
	late.on(PathAsk, func() {
		signOut()
		if _, err := r.Job.SignIn(Console(), "another name"); err != nil {
			t.Error(err)
		}
		r.Script.On(PathAsk, Raw(http.StatusNotFound, nil, ""))
	})
	r.SignIn()
	r.Rests()
	r.Is(StateSignedOut, reasonServiceOff)
	r.Asks("upload-grants", "upload-grants")

	for _, at := range []string{PathRedeem, PathAck} {
		r.Script.Answer("ask", "redeem, approved", "ack", "revoke")
		late.on(at, signOut)
		r.SignIn()
		r.Waits(5 * time.Second)
		r.Pass(5 * time.Second)
		r.Rests()
		r.Is(StateSignedOut, reasonSignedOut)
		if _, ok := r.Job.Library(); ok {
			t.Errorf("a token that came after the sign-out is given out (%s)", at)
		}
		want := []string{"upload-grants", "redeem", "revoke"}
		if at == PathAck {
			want = []string{"upload-grants", "redeem", "ack", "revoke"}
		}
		r.Asks(want...)
	}
}

// pressingTransport makes one press between a request's answer and the moment
// the job has it, and hands the answer over although the press ended the
// request.
type pressingTransport struct {
	base  http.RoundTripper
	path  string
	press func()
}

func (p *pressingTransport) on(path string, press func()) { p.path, p.press = path, press }

func (p *pressingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := p.base.RoundTrip(req.WithContext(context.WithoutCancel(req.Context())))
	if press := p.press; press != nil && req.URL.Path == p.path {
		p.press = nil
		press()
	}
	return resp, err
}

// TestAPressEndsTheRequestUnderWay: a sign-out waits for no answer.
func TestAPressEndsTheRequestUnderWay(t *testing.T) {
	r := NewRig(t)
	r.ToWaiting()
	held := r.Script.Hold(PathRedeem, r.Script.Recorded("redeem, approved"))
	r.Script.Answer("revoke")
	r.Pass(5 * time.Second)
	Within(t, held.Here, "the redeem")
	st, err := r.Job.SignOut(t.Context(), Console(), false)
	if err != nil || st.NotSaved {
		t.Fatalf("the sign-out: %v, %+v", err, st)
	}
	r.Rests()
	r.Is(StateSignedOut, reasonSignedOut)
	r.Asks("redeem", "revoke")
}

// TestAStopEndsTheRequestUnderWay, says so once, and reports no failure.
func TestAStopEndsTheRequestUnderWay(t *testing.T) {
	r := NewRig(t)
	r.ToWaiting()
	logs := loggingtest.Record(t)
	held := r.Script.Hold(PathRedeem, r.Script.Recorded("redeem, approved"))
	r.Pass(5 * time.Second)
	Within(t, held.Here, "the redeem")
	r.Stop()
	if lines := logs.All(); len(lines) != 0 {
		t.Errorf("a stop is logged as a failure: %q", lines)
	}
	if r.Step() != stepWaiting {
		t.Errorf("the file's step is %q after the stop", r.Step())
	}
}

// TestTheLogNamesNoSecret: one line for each change, in the package's own
// words, with neither a secret in them nor the code, the address or the grant.
func TestTheLogNamesNoSecret(t *testing.T) {
	logs := loggingtest.Record(t)
	r := NewRig(t)
	r.ToWaiting()
	r.Script.On(PathRedeem, Lost, r.Script.Recorded("redeem, the host has failed"), r.Script.Recorded("redeem, the library does not run"),
		Raw(http.StatusTeapot, nil, `{"error":"`+RecordedSecret+`","message":"`+RecordedToken+`"}`), r.Script.Recorded("redeem, approved"))
	r.Script.On(PathAck, Raw(http.StatusTooManyRequests, nil, ""), r.Script.Recorded("ack"))
	for _, wait := range []time.Duration{5 * time.Second, minWait, 7500 * time.Millisecond, 5 * time.Second, minWait, tooOften} {
		r.Pass(wait)
		if wait != tooOften {
			<-r.Hands.waits
		}
	}
	r.Rests()
	r.Is(StateSignedIn, "")
	r.Script.On(PathRevoke, Lost, r.Script.Recorded("revoke"))
	if _, err := r.Job.SignOut(t.Context(), Console(), false); err != nil {
		t.Fatal(err)
	}
	r.Waits(minWait)
	r.Pass(minWait)
	r.Rests()
	for _, want := range []string{
		"cloud copy: This bridge is waiting for you to approve its code. component=cloudcopy state=waiting reason= cause= disk=",
		"1-bit Cloud cannot be reached. component=cloudcopy state=waiting reason=unreachable cause=connection",
		"state=fetching reason=failing cause=500 provisioning",
		"state=fetching reason=failing cause=418 ",
		"state=signed-in reason=",
		"state=ending reason=unreachable",
		"state=signed-out reason=signed-out",
	} {
		if !strings.Contains(strings.Join(logs.All(), "\n"), want) {
			t.Errorf("no line says %q in:\n%s", want, strings.Join(logs.All(), "\n"))
		}
	}
	if told := logs.Carrying(RecordedSecret, RecordedToken, RecordedCode, RecordedGrant, "t2e351ff6a2", RecordedLibrary+" "); len(told) != 0 {
		t.Errorf("the log tells what it must not:\n%s", strings.Join(told, "\n"))
	}
}
