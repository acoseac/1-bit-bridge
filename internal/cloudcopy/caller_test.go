package cloudcopy_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/admin"
	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
	"github.com/acoseac/1-bit-bridge/internal/config"
	bridgefs "github.com/acoseac/1-bit-bridge/internal/fs"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/sqlitetest"
)

// another is all that a phone reads of a sign-in that is not its own, whatever its step.
const another = `{"signedIn":true,"yours":false}`

// The answers are compared as they go out, since what a caller hears is the whole of one.
func wire(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// emptyHere is a library with nothing in it, for presses that must not get as far.
func emptyHere(t *testing.T) cloudcopy.Here {
	t.Helper()
	dir := t.TempDir()
	store := cloudcopy.OpenIndex(t, dir)
	return cloudcopy.Here{Store: store, Scanner: manifest.NewScanner([]string{dir}, store, ""),
		Resolver: bridgefs.New([]string{dir}), Playing: func() int64 { return 0 }}
}

// refused requires that a, a phone whose sign-in it is not, hears one and the same thing of
// whatever it asks or presses: for the plans and copies in of, for one that nobody has, and
// for none.
func refused(t *testing.T, when string, a cloudcopy.Asker, here cloudcopy.Here, of ...cloudcopy.CopyName) {
	t.Helper()
	ctx := t.Context()
	if got := wire(t, a.Status()); got != another {
		t.Fatalf("%s: another phone reads %s, want %s", when, got, another)
	}
	no := func(what string, err error) {
		t.Helper()
		if err != cloudcopy.ErrNotYours { // the very one, with nothing around it that says more
			t.Errorf("%s: another phone's %s is answered %v, want %v", when, what, err, cloudcopy.ErrNotYours)
		}
	}
	for what, press := range map[string]func() (cloudcopy.Status, error){
		"sign-in":                    func() (cloudcopy.Status, error) { return a.SignIn("a phone") },
		"sign-out":                   func() (cloudcopy.Status, error) { return a.SignOut(ctx, false) },
		"forgetting":                 func() (cloudcopy.Status, error) { return a.SignOut(ctx, true) },
		"question whether it stands": func() (cloudcopy.Status, error) { return a.Stands(ctx) },
	} {
		st, err := press()
		no(what, err)
		if got := wire(t, st); got != another {
			t.Errorf("%s: another phone's %s is answered with %s, want %s", when, what, got, another)
		}
	}
	no("question for a plan", a.MayPlan())
	no("plan", a.Plan(here, cloudcopy.Choice{Kind: cloudcopy.ChoiceSources, IDs: []string{"Music"}, Names: []string{"Music"}, From: here.Resolver.Snapshot()}))
	no("plan of nothing", a.Plan(here, cloudcopy.Choice{}))
	plan, err := a.PlanStatus(ctx, here)
	no("look at the plan", err)
	copied, err := a.CopyStatus()
	no("look at the copy", err)
	if got, want := wire(t, []any{plan, copied}), wire(t, []any{cloudcopy.PlanStatus{}, cloudcopy.CopyStatus{}}); got != want {
		t.Errorf("%s: another phone reads of the plan and the copy %s, want %s", when, got, want)
	}
	for _, n := range append(slices.Clone(of), cloudcopy.CopyName{}, cloudcopy.CopyName{Plan: "no such"}) {
		name := fmt.Sprintf(" of %q", n.Plan)
		no("cancel of a plan"+name, a.CancelPlan(n.Plan))
		no("start of a copy"+name, a.StartCopy(ctx, here, n.Plan))
		no("pause"+name, a.PauseCopy(ctx, n))
		no("resume"+name, a.ResumeCopy(ctx, here, n))
		no("cancel of a copy"+name, a.CancelCopy(ctx, n))
		page, err := a.PlanFiles(ctx, here, n.Plan, cloudcopy.GroupToSend, "")
		no("list of a plan"+name, err)
		files, err := a.CopyFiles(ctx, n.Plan, cloudcopy.OutcomeCopied, "")
		no("list of a copy"+name, err)
		if len(page.Files)+len(files.Files) > 0 || page.Next+files.Next != "" {
			t.Errorf("%s: another phone's lists%s hold %s", when, name, wire(t, []any{page, files}))
		}
	}
}

// harmless is what a hears of presses that change nothing while the place is taken.
func harmless(t *testing.T, a cloudcopy.Asker, here cloudcopy.Here) string {
	t.Helper()
	ctx, none := t.Context(), cloudcopy.CopyName{Plan: "no such"}
	_, in := a.SignIn("again")
	plan, look := a.PlanStatus(ctx, here)
	copied, looked := a.CopyStatus()
	_, page := a.PlanFiles(ctx, here, none.Plan, cloudcopy.GroupToSend, "")
	_, files := a.CopyFiles(ctx, none.Plan, cloudcopy.OutcomeCopied, "")
	return fmt.Sprint("sign-in: ", in, "; a plan: ", a.MayPlan(), "; its cancel: ", a.CancelPlan(none.Plan), "; a start: ", a.StartCopy(ctx, here, none.Plan),
		"; a pause: ", a.PauseCopy(ctx, none), "; a resume: ", a.ResumeCopy(ctx, here, none), "; a cancel: ", a.CancelCopy(ctx, none),
		"; lists: ", page, ", ", files, "; the plan: ", wire(t, plan), look, "; the copy: ", wire(t, copied), looked)
}

// vacant requires that the one place is free: every phone reads what the console does, with
// the words why the last sign-in ended, and that none is its own.
func vacant(t *testing.T, r *cloudcopy.Rig, here cloudcopy.Here, reason string, phones ...cloudcopy.Caller) {
	t.Helper()
	var console map[string]any
	if err := json.Unmarshal([]byte(wire(t, r.As(cloudcopy.Console()).Status())), &console); err != nil {
		t.Fatal(err)
	}
	if got, _ := console["reason"].(string); console["state"] != cloudcopy.StateSignedOut || got != reason {
		t.Fatalf("the console reads %v, want %q for %q", console, cloudcopy.StateSignedOut, reason)
	}
	console["signedIn"], console["yours"] = false, false
	for _, by := range phones {
		if got, want := wire(t, r.As(by).Status()), wire(t, console); !sameJSON(t, got, want) {
			t.Errorf("a phone reads of a free place %s, want %s", got, want)
		}
		if err := r.As(by).MayPlan(); !errors.Is(err, cloudcopy.ErrNotSignedIn) {
			t.Errorf("its question for a plan is answered %v", err)
		}
		nothing(t, r.As(by), here, cloudcopy.CopyName{Plan: "no such"}, cloudcopy.ErrNotSignedIn)
	}
}

func sameJSON(t *testing.T, a, b string) bool {
	t.Helper()
	var x, y any
	if err := errors.Join(json.Unmarshal([]byte(a), &x), json.Unmarshal([]byte(b), &y)); err != nil {
		t.Fatal(err)
	}
	return wire(t, x) == wire(t, y)
}

// nothing requires that a, which may press, finds no plan and no copy, that of is unknown to
// it by its name too, and that a start of it is refused with start.
func nothing(t *testing.T, a cloudcopy.Asker, here cloudcopy.Here, of cloudcopy.CopyName, start error) {
	t.Helper()
	ctx := t.Context()
	plan, err := a.PlanStatus(ctx, here)
	if want := (cloudcopy.PlanStatus{State: cloudcopy.PlanNone, Message: plan.Message, Next: plan.Next}); err != nil || wire(t, plan) != wire(t, want) {
		t.Errorf("a phone reads of a plan %s, %v", wire(t, plan), err)
	}
	copied, err := a.CopyStatus()
	if want := (cloudcopy.CopyStatus{State: cloudcopy.CopyNone, Message: copied.Message, Next: copied.Next}); err != nil || wire(t, copied) != wire(t, want) {
		t.Errorf("a phone reads of a copy %s, %v", wire(t, copied), err)
	}
	page, list := a.PlanFiles(ctx, here, of.Plan, cloudcopy.GroupToSend, "")
	files, sent := a.CopyFiles(ctx, of.Plan, cloudcopy.OutcomeCopied, "")
	if len(page.Files)+len(files.Files) > 0 {
		t.Errorf("its lists hold %s", wire(t, []any{page, files}))
	}
	for _, c := range []struct {
		what      string
		got, want error
	}{
		{"list of the plan", list, cloudcopy.ErrNoPlan}, {"list of the copy", sent, cloudcopy.ErrNoCopy},
		{"cancel of the plan", a.CancelPlan(of.Plan), cloudcopy.ErrNoPlan}, {"start", a.StartCopy(ctx, here, of.Plan), start},
		{"pause", a.PauseCopy(ctx, of), cloudcopy.ErrNoCopy}, {"resume", a.ResumeCopy(ctx, here, of), cloudcopy.ErrNoCopy},
		{"cancel of the copy", a.CancelCopy(ctx, of), cloudcopy.ErrNoCopy},
	} {
		if !errors.Is(c.got, c.want) {
			t.Errorf("its %s is answered %v, want %v", c.what, c.got, c.want)
		}
	}
}

// signsOut is a sign-out by a, which the account service confirms.
func signsOut(t *testing.T, r *cloudcopy.Rig, a cloudcopy.Asker) {
	t.Helper()
	r.Script.Answer("revoke")
	if _, err := a.SignOut(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	r.Rests()
}

// The ids of other permissions than the recorded one.
var grantB = "ug_" + strings.Repeat("b0", 16)

// The phones of these tests, by the names of their pairings.
const (
	phoneA = "Ada's phone"
	phoneB = "a visitor's phone"
	phoneC = "a third phone"
)

// TestWhoMayPress: a sign-in is whose press began it, the console's or a phone's, for as long
// as the place is taken. That one and the console may press and read everything, and another
// phone nothing: it hears that the place is taken, and the same of every press.
func TestWhoMayPress(t *testing.T) {
	t.Run("a last deletion that fails", aLastDeletionThatFails)
	for _, before := range []bool{true, false} {
		t.Run(map[bool]string{true: "a forgotten file that is not there", false: "a forgotten file that may not last"}[before], func(t *testing.T) {
			aForgottenFileThatFails(t, before)
		})
	}
	for _, mine := range []string{"", phoneA, phoneB} {
		name := strings.ReplaceAll(map[bool]string{true: "the console", false: mine}[mine == ""], " ", "-")
		t.Run(name+" at each step", func(t *testing.T) { eachStep(t, mine) })
		t.Run(name+" with a plan and a copy", func(t *testing.T) { t.Parallel(); aPlanAndACopy(t, mine) })
	}
	t.Run("two phones at once", twoPhonesAtOnce)
	t.Run("while the index is read", whileTheIndexIsRead)
	t.Run("changed hands", changedHands)
	t.Run("left by another", leftByAnother)
	t.Run("left by one that is over", leftByOneThatIsOver)
}

// five is the shortest wait of a sign-in.
const five = 5 * time.Second

// holds does what has to lead to a request to path, which is then held.
func holds(t *testing.T, r *cloudcopy.Rig, path string, then func()) {
	t.Helper()
	held := r.Script.Hold(path, cloudcopy.Lost)
	then()
	cloudcopy.Within(t, held.Here, "a request to "+path)
}

// signInSteps are the steps of a sign-in, each with what leads there from nothing, and from
// a stop of the bridge at that step.
var signInSteps = []struct {
	name, state string
	comes       func(t *testing.T, r *cloudcopy.Rig)
	again       func(t *testing.T, r *cloudcopy.Rig) // the bridge's next start; none where nothing is left of it then
}{
	{"asking", cloudcopy.StateAsking, func(t *testing.T, r *cloudcopy.Rig) {
		r.Start()
		r.Rests()
		holds(t, r, cloudcopy.PathAsk, r.SignIn)
	}, nil},
	{"waiting", cloudcopy.StateWaiting, func(_ *testing.T, r *cloudcopy.Rig) { r.ToWaiting() },
		func(_ *testing.T, r *cloudcopy.Rig) { r.Start(); r.Waits(five) }},
	{"issued", cloudcopy.StateFetching, func(t *testing.T, r *cloudcopy.Rig) {
		r.ToWaiting()
		r.Script.Answer("redeem, approved")
		holds(t, r, cloudcopy.PathAck, func() { r.Pass(five) })
	}, func(t *testing.T, r *cloudcopy.Rig) { holds(t, r, cloudcopy.PathAck, func() { r.Start() }) }},
	{"active", cloudcopy.StateSignedIn, func(_ *testing.T, r *cloudcopy.Rig) { r.ToActive() },
		func(_ *testing.T, r *cloudcopy.Rig) { r.Start(); r.Rests() }},
	{"ending", cloudcopy.StateEnding, func(t *testing.T, r *cloudcopy.Rig) {
		r.ToActive()
		holds(t, r, cloudcopy.PathRevoke, func() {
			if _, err := r.As(r.By).SignOut(t.Context(), false); err != nil {
				t.Fatal(err)
			}
		})
	}, func(t *testing.T, r *cloudcopy.Rig) { holds(t, r, cloudcopy.PathRevoke, func() { r.Start() }) }},
}

// eachStep has the sign-in of mine, a phone's or the console's, stand at each of its steps,
// and the bridge restarted there.
func eachStep(t *testing.T, mine string) {
	for _, c := range signInSteps {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, here := cloudcopy.NewRig(t), emptyHere(t)
			phones := map[string]cloudcopy.Caller{}
			for _, name := range []string{phoneA, phoneB, phoneC} {
				phones[name], _ = r.Pair(name)
			}
			var others []cloudcopy.Caller
			for name, by := range phones {
				if name == mine {
					r.By = by
				} else {
					others = append(others, by)
				}
			}
			look := func(when string) {
				t.Helper()
				file, asked := wire(t, r.File()), len(r.Script.Paths())
				for _, by := range others {
					refused(t, when, r.As(by), here)
				}
				if got := harmless(t, r.As(r.By), here); got != harmless(t, r.As(cloudcopy.Console()), here) || !strings.Contains(got, "sign-in: "+cloudcopy.ErrTaken.Error()) {
					t.Errorf("%s: whose it is hears %s, and the console %s", when, got, harmless(t, r.As(cloudcopy.Console()), here))
				}
				if c.state != cloudcopy.StateEnding { // there a forgetting is taken
					for _, by := range []cloudcopy.Caller{r.By, cloudcopy.Console()} {
						if _, err := r.As(by).SignOut(t.Context(), true); !errors.Is(err, cloudcopy.ErrNotEnding) {
							t.Errorf("%s: a forgetting is answered %v", when, err)
						}
					}
				}
				if got := wire(t, r.As(r.By).Status()); mine != "" && !strings.HasSuffix(got, `"signedIn":true,"yours":true}`) {
					t.Errorf("%s: whose it is reads %s", when, got)
				}
				if r.As(r.By).Status().State != c.state || r.As(cloudcopy.Console()).Status().State != c.state {
					t.Errorf("%s: whose it is reads %+v, and the console %+v", when, r.As(r.By).Status(), r.As(cloudcopy.Console()).Status())
				}
				if now := wire(t, r.File()); now != file || len(r.Script.Paths()) != asked {
					t.Errorf("%s: these presses made the file %s of %s, and %d requests", when, now, file, len(r.Script.Paths())-asked)
				}
			}
			c.comes(t, r)
			look(c.name)
			if c.again == nil {
				r.Start()
				r.Rests()
				vacant(t, r, here, "", phones[phoneA], phones[phoneB], phones[phoneC])
				return
			}
			c.again(t, r)
			look(c.name + ", after a restart")
			if c.state != cloudcopy.StateSignedIn {
				return
			}
			was := r.By
			signsOut(t, r, r.As(was))
			vacant(t, r, here, "signed-out", phones[phoneA], phones[phoneB], phones[phoneC])
			r.By = others[0]
			r.Script.Answer("ask")
			r.SignIn()
			r.Waits(five)
			others = []cloudcopy.Caller{phones[phoneC]}
			if was != cloudcopy.Console() {
				others = append(others, was)
			}
			others = slices.DeleteFunc(others, func(by cloudcopy.Caller) bool { return by == r.By })
			for _, by := range others {
				refused(t, "once another phone is signed in", r.As(by), here)
			}
		})
	}
}

// aPlanAndACopy has the sign-in of mine make a plan, copy it, and pause and cancel.
func aPlanAndACopy(t *testing.T, mine string) {
	s := pairOf(t, mine)
	h, ctx := s.home, t.Context()
	var others []cloudcopy.Caller
	for _, name := range []string{phoneA, phoneB, phoneC} {
		if name != mine {
			by, _ := h.Pair(name)
			others = append(others, by)
		}
	}
	look := func(when string, of ...cloudcopy.CopyName) {
		t.Helper()
		file, asked := wire(t, h.File()), s.count()
		for _, by := range others {
			refused(t, when, h.As(by), h.Here(), of...)
		}
		reads := func(a cloudcopy.Asker) string {
			plan, err := a.PlanStatus(ctx, h.Here())
			copied, failed := a.CopyStatus()
			said := []any{plan, fmt.Sprint(err), copied, fmt.Sprint(failed)}
			for _, n := range of {
				page, err := a.PlanFiles(ctx, h.Here(), n.Plan, cloudcopy.GroupToSend, "")
				files, failed := a.CopyFiles(ctx, n.Plan, cloudcopy.OutcomeCopied, "")
				said = append(said, page, fmt.Sprint(err), files, fmt.Sprint(failed))
			}
			return wire(t, said)
		}
		if got, want := reads(h.As(h.By)), reads(h.As(cloudcopy.Console())); got != want || !strings.Contains(got, of[0].Plan) {
			t.Errorf("%s: whose it is reads %s, and the console %s", when, got, want)
		}
		if now := wire(t, h.File()); now != file || s.count() != asked {
			t.Errorf("%s: these presses made the file %s of %s, and %d requests", when, now, file, s.count()-asked)
		}
	}
	look("with a plan that is ready", cloudcopy.CopyName{Plan: h.Status().ID})
	held := s.holds("chunk")
	h.Begin()
	cloudcopy.Within(t, held.Here, "the first part of a song")
	s.on(nil)
	of := h.Name()
	look("while it is copied", of)
	if err := h.As(cloudcopy.Console()).PauseCopy(ctx, of); err != nil {
		t.Fatal(err)
	}
	h.Comes(cloudcopy.CopyPaused)
	look("while the copy is paused", of)
	if err := h.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	h.Finishes(s.want)
	look("once it is copied", of)
	held = s.holds("check")
	h.Plan("Music")
	cloudcopy.Within(t, held.Here, "the next plan's question")
	s.on(nil)
	next := cloudcopy.CopyName{Plan: h.Status().ID}
	look("while the next plan is made", next, of)
	if err := h.As(h.By).CancelPlan(next.Plan); err != nil {
		t.Fatal(err)
	}
	h.Ended()
	look("once that is cancelled", next, of)
	signsOut(t, h.Rig, h.As(h.By))
	vacant(t, h.Rig, h.Here(), "signed-out", others...)
	for _, by := range others {
		nothing(t, h.As(by), h.Here(), of, cloudcopy.ErrNotSignedIn)
	}
}

// twoPhonesAtOnce: the first press has the place, and the other phone hears the one refusal.
func twoPhonesAtOnce(t *testing.T) {
	t.Parallel()
	r, here := cloudcopy.NewRig(t), emptyHere(t)
	a, _ := r.Pair(phoneA)
	b, _ := r.Pair(phoneB)
	r.Start()
	r.Rests()
	r.Script.Answer("ask")
	type answer struct {
		by  cloudcopy.Caller
		st  cloudcopy.Status
		err error
	}
	first, second := make(chan answer, 2), cloudcopy.Caller{}
	begin := make(chan struct{})
	for _, by := range []cloudcopy.Caller{a, b} {
		go func() {
			<-begin
			st, err := r.As(by).SignIn(cloudcopy.RecordedName)
			first <- answer{by, st, err}
		}()
	}
	close(begin)
	for range 2 {
		switch got := cloudcopy.Within(t, first, "the answer to a press"); {
		case got.err == nil && got.st.State == cloudcopy.StateAsking:
			r.By = got.by
		case got.err == cloudcopy.ErrNotYours && wire(t, got.st) == another:
			second = got.by
		default:
			t.Fatalf("a press of two is answered %v, %s", got.err, wire(t, got.st))
		}
	}
	if r.By == cloudcopy.Console() || second == (cloudcopy.Caller{}) {
		t.Fatal("not one of the two has the place")
	}
	r.Waits(five)
	r.Asks("upload-grants")
	if got := r.File()["byToken"]; got != r.By.ID() {
		t.Errorf("the file says that the sign-in is %v's, want %s", got, r.By.ID())
	}
	refused(t, "the slower of two", r.As(second), here)
}

// whileTheIndexIsRead: another phone is refused before this bridge looks for anything that an
// answer would need. A read of its index can wait for the disk, as the look of the phone whose
// sign-in it is does here.
func whileTheIndexIsRead(t *testing.T) {
	h := pairOf(t, phoneA).home
	b, _ := h.Pair(phoneB)
	ctx, here, plan := t.Context(), h.Here(), h.Status().ID
	// Whoever reads the epoch of the index compares it first, and the park holds that.
	should(t, alters(manifest.DefaultDBPath(h.Dir), `ALTER TABLE backup_epoch RENAME TO epochs;
		CREATE VIEW backup_epoch AS SELECT id, epoch FROM epochs WHERE epoch > '' COLLATE `+sqlitetest.Collation))
	park := sqlitetest.Arm(t)
	type answer struct {
		st  cloudcopy.PlanStatus
		err error
	}
	own := make(chan answer, 1)
	go func() {
		st, err := h.As(h.By).PlanStatus(ctx, here)
		own <- answer{st, err}
	}()
	park.Wait(t)
	for _, c := range []struct {
		what  string
		press func(a cloudcopy.Asker) error
	}{
		{"look at the plan", func(a cloudcopy.Asker) error { _, err := a.PlanStatus(ctx, here); return err }},
		{"list of the plan", func(a cloudcopy.Asker) error {
			_, err := a.PlanFiles(ctx, here, plan, cloudcopy.GroupToSend, "")
			return err
		}},
		{"start of a copy", func(a cloudcopy.Asker) error { return a.StartCopy(ctx, here, plan) }},
	} {
		var err error
		answered := make(chan struct{})
		go func() { defer close(answered); err = c.press(h.As(b)) }()
		if park.WaitUnless(t, answered) {
			t.Fatalf("another phone's %s waits for the index", c.what)
		}
		if err != cloudcopy.ErrNotYours {
			t.Errorf("another phone's %s is answered %v, want %v", c.what, err, cloudcopy.ErrNotYours)
		}
	}
	if len(own) > 0 {
		t.Error("the look of the phone whose sign-in it is did not wait for the index")
	}
	park.Disarm()
	if got := cloudcopy.Within(t, own, "the answer to that look"); got.err != nil || got.st.State != cloudcopy.PlanReady {
		t.Errorf("that look is answered %s, %v", wire(t, got.st), got.err)
	}
}

// changedHands: a call that waits, for the disk, for a list or for the account service, looks
// once more whose the sign-in is before it answers. By then it is another phone's.
func changedHands(t *testing.T) {
	for _, c := range []struct {
		name   string
		out    bool // whether what is pressed is the sign-out itself
		copies bool // whether the copy is under way, and not finished
		rests  int  // the times that the bridge rests before that
		do     func(t *testing.T, a cloudcopy.Asker, h *cloudcopy.Home, of cloudcopy.CopyName) (error, string)
	}{
		{name: "a list of the plan", do: func(t *testing.T, a cloudcopy.Asker, h *cloudcopy.Home, of cloudcopy.CopyName) (error, string) {
			page, err := a.PlanFiles(t.Context(), h.Here(), of.Plan, cloudcopy.GroupToSend, "")
			return err, wire(t, page.Files)
		}},
		{name: "a list of the copy", do: func(t *testing.T, a cloudcopy.Asker, _ *cloudcopy.Home, of cloudcopy.CopyName) (error, string) {
			page, err := a.CopyFiles(t.Context(), of.Plan, cloudcopy.OutcomeCopied, "")
			return err, wire(t, page.Files)
		}},
		{name: "a press on the copy", copies: true, do: func(t *testing.T, a cloudcopy.Asker, _ *cloudcopy.Home, of cloudcopy.CopyName) (error, string) {
			return a.CancelCopy(t.Context(), of), "[]"
		}},
		{name: "a sign-out", out: true, do: func(t *testing.T, a cloudcopy.Asker, h *cloudcopy.Home, _ cloudcopy.CopyName) (error, string) {
			h.Script.Answer("revoke")
			st, err := a.SignOut(t.Context(), false)
			return err, wire(t, st)
		}},
		{name: "a question whether it stands", rests: 1, do: func(t *testing.T, a cloudcopy.Asker, h *cloudcopy.Home, _ cloudcopy.CopyName) (error, string) {
			h.Script.Answer("ack, again")
			st, err := a.Stands(t.Context())
			return err, wire(t, st)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := pairOf(t, phoneA)
			h := s.home
			b, _ := h.Pair(phoneB)
			if c.copies {
				held := s.holds("chunk")
				h.Begin()
				cloudcopy.Within(t, held.Here, "the first part of a song")
				s.on(nil)
			} else {
				s.begins()
				h.Finishes(s.want)
			}
			of := h.Name()
			h.Hands.Free(nil)
			a, came := h.As(h.By), false
			h.Back(func() {
				came = true
				for range c.rests {
					h.Rests()
				}
				if c.out {
					h.Rests()
				} else {
					signsOut(t, h.Rig, h.As(cloudcopy.Console()))
				}
				s.renew(grantB)
				h.By = b
				h.Enter(s.token, grantB)
			})
			if err, got := c.do(t, a, h, of); err != cloudcopy.ErrNotYours || got != "[]" && got != another {
				t.Errorf("it is answered %v with %s", err, got)
			}
			if !came {
				t.Error("the sign-in did not change hands in the middle of it")
			}
			refused(t, "once it is another's", a, h.Here(), of)
			nothing(t, h.As(b), h.Here(), of, cloudcopy.ErrNoPlan)
		})
	}
}

// leftByAnother: the plans and the copy that an earlier sign-in left in the database, beside
// the file of another phone's, are the console's to see, and no phone's. That holds for a copy
// that could still have gone on: that phone may choose music all the same, since a refusal would
// tell of it.
func leftByAnother(t *testing.T) {
	for name, paused := range map[string]bool{"a copy that is over": false, "a copy that is paused": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := pairOf(t, phoneA)
			h := s.home
			a := h.By
			b, _ := h.Pair(phoneB)
			c, _ := h.Pair(phoneC)
			stands, later, finds := cloudcopy.CopyFinished, cloudcopy.CopyFinished, cloudcopy.Files{cloudcopy.GroupThere: {"Music/A/1.flac", "Music/A/2.flac"}}
			if paused {
				stands, later, finds = cloudcopy.CopyPaused, cloudcopy.CopyStopped, cloudcopy.Files{cloudcopy.GroupToSend: {"Music/A/1.flac", "Music/A/2.flac"}}
				part := s.holds("chunk")
				h.Begin()
				cloudcopy.Within(t, part.Here, "the first part of a song")
				if err := h.Pause(t.Context()); err != nil {
					t.Fatal(err)
				}
				close(part.Go)
			} else {
				h.Begin()
				h.Finishes(s.want)
			}
			of := h.Name()
			h.Stop()
			h.Hand(b, grantB)
			h.Start()
			h.Rests()
			h.By = b
			nothing(t, h.As(b), h.Here(), of, cloudcopy.ErrNoPlan)
			for _, by := range []cloudcopy.Caller{a, c} {
				refused(t, "beside what an earlier sign-in left", h.As(by), h.Here(), of)
			}
			h.By = cloudcopy.Console()
			h.Stopped("other-sign-in", "")
			if st := h.Copy(); st.State != stands || st.PlanID != of.Plan {
				t.Errorf("the console reads of the copy %s", brief(st))
			}
			if page, err := h.CopyPage(of.Plan, cloudcopy.OutcomeCopied, ""); err != nil || len(page.Files) != len(finds[cloudcopy.GroupThere]) {
				t.Errorf("the console's list of it holds %v, %v", page.Files, err)
			}
			h.By = b
			nothing(t, h.As(b), h.Here(), of, cloudcopy.ErrNoPlan)
			if err := h.As(b).MayPlan(); err != nil {
				t.Errorf("its question for a plan is answered %v", err)
			}
			h.Plan("Music")
			h.Holds(finds)
			if st := cloudcopy.Heard(h.As(cloudcopy.Console()).CopyStatus()); st.State != later || paused && st.Reason != "other-sign-in" {
				t.Errorf("once that phone has chosen, the console reads of the copy %s", brief(st))
			}
		})
	}
}

// leftByOneThatIsOver: a third phone that reads after the library's 401, or after the account
// service's 410, sees nothing of what the sign-in before made.
func leftByOneThatIsOver(t *testing.T) {
	for _, c := range []struct {
		name string
		ends func(t *testing.T, s *scene, a cloudcopy.Asker)
	}{
		{"after a 401", func(t *testing.T, s *scene, _ cloudcopy.Asker) {
			s.answers("check", refusal(http.StatusUnauthorized, "unauthorized"))
			s.home.Begin()
		}},
		{"after a 410", func(t *testing.T, s *scene, a cloudcopy.Asker) {
			s.home.Script.Answer("ack, over")
			if _, err := a.Stands(t.Context()); err != nil {
				t.Errorf("the question is answered %v", err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := pairOf(t, phoneA)
			h := s.home
			b, _ := h.Pair(phoneB)
			of := cloudcopy.CopyName{Plan: h.Status().ID}
			held := h.Script.Hold(cloudcopy.PathRevoke, h.Script.Recorded("revoke"))
			c.ends(t, s, h.As(h.By))
			cloudcopy.Within(t, held.Here, "the end of the permission")
			refused(t, "while it ends", h.As(b), h.Here(), of)
			close(held.Go)
			h.Rests()
			vacant(t, h.Rig, h.Here(), "over", h.By, b)
			nothing(t, h.As(b), h.Here(), of, cloudcopy.ErrNotSignedIn)
		})
	}
}

// taken requires that the place is still a's: it reads that its sign-in ends, its next one is
// refused, and b hears that the place is taken.
func taken(t *testing.T, when string, r *cloudcopy.Rig, here cloudcopy.Here, a, b cloudcopy.Caller) {
	t.Helper()
	if got := wire(t, r.As(a).Status()); !strings.Contains(got, `"state":"ending"`) || !strings.HasSuffix(got, `"signedIn":true,"yours":true}`) {
		t.Fatalf("%s: whose it was reads %s", when, got)
	}
	if _, err := r.As(a).SignIn("again"); !errors.Is(err, cloudcopy.ErrTaken) {
		t.Errorf("%s: its next sign-in is answered %v", when, err)
	}
	refused(t, when, r.As(b), here)
}

// aLastDeletionThatFails: the permission is over, and the file that says so cannot be taken
// off the disk for good. A bridge that stops then can find it again.
func aLastDeletionThatFails(t *testing.T) {
	r, here := cloudcopy.NewRig(t), emptyHere(t)
	a, _ := r.Pair(phoneA)
	b, _ := r.Pair(phoneB)
	var broken atomic.Bool
	t.Cleanup(atomicwrite.SetSyncDirForTest(func(string) error {
		if broken.Load() && r.Step() == "" {
			return errors.New("the test's disk fails")
		}
		return nil
	}))
	r.By = a
	r.ToActive()
	broken.Store(true)
	held := r.Script.Hold(cloudcopy.PathRevoke, r.Script.Recorded("revoke"))
	if _, err := r.As(a).SignOut(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	cloudcopy.Within(t, held.Here, "the end of the permission")
	file := filepath.Join(r.Dir, cloudcopy.FileName)
	was, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	close(held.Go)
	r.Waits(five)
	taken(t, "before the deletion is on the disk", r, here, a, b)
	r.Stop()
	if err := os.WriteFile(file, was, 0o600); err != nil { // as the crash leaves it
		t.Fatal(err)
	}
	r.Script.Answer("revoke, again")
	r.Start()
	r.Waits(five)
	taken(t, "after a restart", r, here, a, b)
	broken.Store(false)
	r.Pass(five)
	r.Rests()
	isFree(t, r, here, "signed-out", a, b)
}

// aForgottenFileThatFails: a phone has its sign-in forgotten, and the disk does not take that,
// before the new file stands in its place or once it does.
func aForgottenFileThatFails(t *testing.T, before bool) {
	r, here := cloudcopy.NewRig(t), emptyHere(t)
	a, _ := r.Pair(phoneA)
	b, _ := r.Pair(phoneB)
	var broken atomic.Bool
	fails := func(here bool) error {
		if broken.Load() && here {
			return errors.New("the test's disk fails")
		}
		return nil
	}
	t.Cleanup(atomicwrite.SetSyncFileForTest(func(*os.File) error { return fails(before) }))
	t.Cleanup(atomicwrite.SetSyncDirForTest(func(string) error { return fails(!before) }))
	r.By = a
	r.ToActive()
	r.Script.On(cloudcopy.PathRevoke, cloudcopy.Raw(http.StatusInternalServerError, nil, ""))
	if _, err := r.As(a).SignOut(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	r.Waits(five)
	broken.Store(true)
	if _, err := r.As(a).SignOut(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	r.Waits(five)
	taken(t, "before the disk has the forgetting", r, here, a, b)
	r.Stop()
	if got := r.File(); got["forgotten"] == true == before || got["byToken"] != a.ID() {
		t.Fatalf("the file is %v", got)
	}
	r.Start()
	r.Waits(five)
	taken(t, "after a restart", r, here, a, b)
	broken.Store(false)
	reason := "forgotten"
	if before { // the forgetting was lost, and the sign-out goes on
		reason = "signed-out"
		r.Script.Answer("revoke")
	}
	r.Pass(five)
	r.Rests()
	isFree(t, r, here, reason, a, b)
}

// isFree requires that the place is free by now, that b can have it, and that a then hears
// what every other phone does.
func isFree(t *testing.T, r *cloudcopy.Rig, here cloudcopy.Here, reason string, a, b cloudcopy.Caller) {
	t.Helper()
	vacant(t, r, here, reason, a, b)
	r.By = b
	r.Script.Answer("ask")
	r.SignIn()
	r.Next(five)
	refused(t, "once it is another's", r.As(a), here)
}

// TestWhoSeesTheCode: a phone's code is in the status of that phone alone. Somebody at the
// console could approve it first, with an account of their own, and so could whoever has
// another phone: no answer to either holds it, or when it runs out, and none that comes with
// an error. What no answer and no line of the log may hold is searched for in all of them.
func TestWhoSeesTheCode(t *testing.T) {
	const markup = `<b onclick="x()">Ada</b> & "co"`
	log := loggingtest.Record(t)
	r, here := cloudcopy.NewRig(t), emptyHere(t)
	a, _ := r.Pair(markup)
	b, _ := r.Pair(phoneB)
	nameless, _ := r.Pair("  ")
	r.By = a
	r.Start()
	r.Rests()
	page := newConsole(t, r.Job, func(_ *config.Config, deps *admin.Deps) { deps.Auth = r.Phones })
	var said []string // every answer and every error of the calls, to the console and to b
	hears := func(what ...any) { said = append(said, wire(t, what)) }
	var codes []string // and those with a status, which alone can hold a code
	status := func(st cloudcopy.Status, err error) {
		hears(st, fmt.Sprint(err))
		codes = append(codes, wire(t, st))
	}
	sweep := func() {
		t.Helper()
		ctx, none := t.Context(), cloudcopy.CopyName{Plan: "no such"}
		for _, by := range []cloudcopy.Caller{cloudcopy.Console(), b} {
			k := r.As(by)
			status(k.Status(), nil)
			status(k.SignIn("again"))
			status(k.SignOut(ctx, true))
			hears(fmt.Sprint(k.MayPlan(), k.CancelPlan(none.Plan), k.StartCopy(ctx, here, none.Plan), k.PauseCopy(ctx, none), k.ResumeCopy(ctx, here, none), k.CancelCopy(ctx, none)))
			plan, err := k.PlanStatus(ctx, here)
			hears(plan, fmt.Sprint(err))
			copied, err := k.CopyStatus()
			hears(copied, fmt.Sprint(err))
			files, err := k.PlanFiles(ctx, here, none.Plan, cloudcopy.GroupToSend, "")
			hears(files, fmt.Sprint(err))
			sent, err := k.CopyFiles(ctx, none.Plan, cloudcopy.OutcomeCopied, "")
			hears(sent, fmt.Sprint(err))
		}
		for _, route := range routes {
			if route.route == "sign-out" || route.route == "stands" {
				continue // once each at the end, since these do something
			}
			kind := ""
			if route.method == http.MethodPost {
				kind = "application/json"
			}
			page.send(route.method, "/api/cloud-copy/"+route.route, kind, route.body)
		}
	}
	unseen := func(when string) {
		t.Helper()
		for _, answer := range append(slices.Clone(codes), page.said...) {
			if strings.Contains(answer, cloudcopy.RecordedCode) || strings.Contains(answer, "codeExpiresAt") || strings.Contains(answer, "00:10:00") {
				t.Errorf("%s: an answer holds a phone's code: %s", when, answer)
			}
		}
	}

	r.Script.Answer("ask")
	r.SignIn()
	r.Waits(five)
	sweep()
	unseen("while it waits")
	if got := wire(t, r.As(a).Status()); !strings.Contains(got, `"code":"`+cloudcopy.RecordedCode+`"`) || !strings.Contains(got, `"codeExpiresAt":"2000-01-01T00:10:00Z"`) {
		t.Errorf("the phone whose code it is reads %s", got)
	}
	named := func(state, want string) {
		t.Helper()
		if st := page.says("status", "", http.StatusOK, state); st["phone"] != want {
			t.Errorf("the console reads %v, want the phone %q", st, want)
		}
	}
	named(cloudcopy.StateWaiting, markup)
	if got := wire(t, r.As(b).Status()); got != another {
		t.Errorf("another phone reads %s", got)
	}

	held := r.Script.Hold(cloudcopy.PathAck, r.Script.Recorded("ack"))
	r.Script.Answer("redeem, approved")
	r.Pass(five)
	cloudcopy.Within(t, held.Here, "the word that the token is here")
	sweep()
	close(held.Go)
	r.Rests()
	sweep()
	named(cloudcopy.StateSignedIn, markup)
	r.Script.Answer("ack, again")
	page.says("stands", "{}", http.StatusOK, cloudcopy.StateSignedIn)
	r.Rests()
	held = r.Script.Hold(cloudcopy.PathRevoke, r.Script.Recorded("revoke"))
	page.says("sign-out", "{}", http.StatusAccepted, cloudcopy.StateEnding)
	cloudcopy.Within(t, held.Here, "the end of the permission")
	status(r.As(cloudcopy.Console()).SignOut(t.Context(), false))
	status(r.As(b).SignOut(t.Context(), false))
	status(r.As(b).Stands(t.Context()))
	named(cloudcopy.StateEnding, markup)
	close(held.Go)
	r.Rests()
	unseen("once it is over")
	page.saidNothingOf(log, cloudcopy.RecordedCode, cloudcopy.RecordedSecret, cloudcopy.RecordedToken, cloudcopy.RecordedGrant)
	for _, secret := range []string{cloudcopy.RecordedCode, cloudcopy.RecordedSecret, cloudcopy.RecordedToken, cloudcopy.RecordedGrant} {
		if all := strings.Join(said, "\n"); strings.Contains(all, secret) || !strings.Contains(all, "1-bit Cloud") {
			t.Errorf("an answer of the calls holds %q, or the search finds nothing", secret)
		}
	}
	for _, part := range []string{"onclick", "Ada</b>", phoneB} {
		if lines := log.Carrying(part); len(lines) > 0 {
			t.Errorf("the log names a phone: %q", lines)
		}
	}

	// A phone without a name.
	r.By = nameless
	r.Script.Answer("ask")
	r.SignIn()
	r.Waits(five)
	named(cloudcopy.StateWaiting, "a paired phone")
	signsOut(t, r, r.As(nameless))

	// The console's own code is there as before, and no phone's to read.
	r.By = cloudcopy.Console()
	r.Script.Answer("ask")
	page.says("sign-in", "{}", http.StatusAccepted, cloudcopy.StateAsking)
	r.Waits(five)
	st := page.says("status", "", http.StatusOK, cloudcopy.StateWaiting)
	if at, _ := st["codeExpiresAt"].(string); st["code"] != cloudcopy.RecordedCode || at == "" || st["phone"] != nil {
		t.Errorf("the console reads of its own sign-in %v", st)
	}
	for _, by := range []cloudcopy.Caller{a, b} {
		refused(t, "beside the console's own sign-in", r.As(by), here)
	}
}
