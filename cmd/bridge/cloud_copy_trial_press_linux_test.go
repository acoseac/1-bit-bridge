package main

// The presses of the trial: what holds or ends a plan or a copy, pressed while a
// request of it is under way, or while the line is down. Each time the trial
// looks at what is left of it on both sides, and has the bridge start afresh.

import (
	"bytes"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// trialPlace is where a press falls: while the line holds the nth request of a
// class, or the answer to it, or, with no class, while the line is down.
type trialPlace struct {
	name   string
	inPlan bool // in the making of a plan, and not in its copy
	class  string
	nth    int
	answer bool
}

var trialPlaces = []trialPlace{
	{"a plan that asks for the room", true, "capacity", 1, false},
	{"a plan that asks for the files", true, "check", 1, false},
	{"a plan whose answer is on its way", true, "check", 1, true},
	{"a plan while the line is down", true, "", 0, false},
	{"a copy that asks for its session", false, "create", 1, false},
	{"a copy whose session is made", false, "create", 1, true},
	{"a piece on its way", false, "chunk", 3, false},
	{"a piece that has arrived", false, "chunk", 3, true},
	{"a copy while the line is down", false, "", 0, false},
	{"a commit on its way", false, "commit", 1, false},
	{"a commit that is done", false, "commit", 1, true},
}

// comesTo has the next plan, or the next copy, come to a place and no further.
// reached says that it is there, and lets has it go on.
func (r *trialRig) comesTo(at trialPlace) (reached func() bool, lets func()) {
	if at.class == "" {
		if at.inPlan {
			r.line.breaks()
			n := r.line.tried(trialLibrary)
			return func() bool { return r.line.tried(trialLibrary) > n }, r.line.mend
		}
		r.line.fault(trialFault{on: r.line.trialOn("chunk", 3), ask: func(*trialAsk) { r.line.breaks() }})
		return func() bool { return r.copy().State == "waiting" }, r.line.mend
	}
	gate := newTrialGate()
	f := trialFault{on: r.line.trialOn(at.class, at.nth)}
	if at.answer {
		f.answer = gate.hold
	} else {
		f.ask = gate.hold
	}
	r.line.fault(f)
	return gate.reached, gate.letGo
}

// trialPress is one of the presses, and what Home is to say after it.
type trialPress struct {
	name string
	// press does it. Where Home cannot hear of it otherwise, it lets the held
	// request go first.
	press func(r *trialRig, g *trialGrant, at trialPlace, lets func())
	plan  string // the states that the plan and the copy come to
	copy  string
	over  string // why the bridge is signed out then, "" where it is signed in
}

var trialPresses = []trialPress{
	{"pause", func(r *trialRig, _ *trialGrant, _ trialPlace, _ func()) {
		r.onCopy("pause", http.StatusOK, http.StatusAccepted)
	}, "", "paused", ""},
	{"cancel", func(r *trialRig, _ *trialGrant, at trialPlace, _ func()) {
		if at.inPlan {
			r.press("plan/cancel", map[string]string{"plan": r.plan().ID}, http.StatusOK)
			return
		}
		r.onCopy("cancel", http.StatusOK, http.StatusAccepted)
	}, "cancelled", "cancelled", ""},
	{"sign out", func(r *trialRig, _ *trialGrant, _ trialPlace, _ func()) {
		r.press("sign-out", struct{}{}, http.StatusOK, http.StatusAccepted)
	}, "none", "none", "signed-out"},
	// The owner ends the permission in their account, and Home hears of it from
	// the service, which it asks only after a press.
	{"the service ends it", func(r *trialRig, g *trialGrant, at trialPlace, lets func()) {
		if at.class == "" {
			lets()
		}
		r.account.ends(g, false)
		n, last := r.account.asked("/ack"), time.Time{}
		r.until("Home asks whether its permission stands", func() bool {
			if time.Since(last) > time.Second { // Home takes one such press in ten seconds
				last = time.Now()
				r.press("stands", struct{}{}, http.StatusOK)
			}
			return r.account.asked("/ack") > n
		})
	}, "stopped", "stopped", "over"},
	// The library takes the token no more, and Home hears of it with its next
	// request.
	{"the library ends it", func(r *trialRig, g *trialGrant, _ trialPlace, lets func()) {
		r.account.takesBack(g)
		lets()
	}, "stopped", "stopped", "over"},
}

// trialPressed has one press fall at each place, one after the other on one pair
// of bridges.
func trialPressed(k trialPress) func(*testing.T, string) {
	return func(t *testing.T, program string) {
		r := newTrialRig(t, program, trialOptions{upload: "  chunkBytes: 65536\n"})
		music := r.home.roots[0]
		songs := r.album(music, "Ada/Album 0", 5, 200<<10, 0)
		usual := r.usual("libraryName: Home\n")
		r.start()
		g := r.signIn()
		for i, at := range trialPlaces {
			if at.inPlan && k.plan == "" {
				continue
			}
			began, held := time.Now(), len(r.open())
			maps.Copy(songs, r.album(music, fmt.Sprintf("Ada/Album %d", i+1), 5, 200<<10, uint64(i+1)))
			before := r.before()
			var p trialPlan
			if !at.inPlan {
				p = r.makePlan()
			}
			was := r.result(before)
			reached, lets := r.comesTo(at)
			want := k.plan
			if at.inPlan {
				r.press("plan", map[string]bool{"everything": true}, http.StatusAccepted)
			} else {
				want = k.copy
				r.startCopy(p)
			}
			r.until(at.name, reached)
			asked := len(r.line.asked(""))
			k.press(r, g, at, lets)
			var state, why, said string
			r.until(k.name+" at "+at.name, func() bool {
				if at.inPlan {
					now := r.plan()
					state, why, said = now.State, now.Reason, now.Message
				} else {
					now := r.copy()
					state, why, said = now.State, now.Reason, now.Message
				}
				// What had its last answer on the way comes to its end with it.
				return state == want || k.name == "the library ends it" && at.answer && (state == "ready" || state == "finished")
			})
			lets()
			if said == "" {
				t.Errorf("%s at %s: nothing is said of it", k.name, at.name)
			}
			if k.over != "" && state == want {
				r.until("the sign-in is over", func() bool { return r.status().State == "signed-out" })
				if s := r.status(); s.Reason != k.over || s.Message == "" || s.Next == "" {
					t.Errorf("%s at %s: the sign-in is over for %q: %s %s", k.name, at.name, s.Reason, s.Message, s.Next)
				}
			}
			x := r.result(before)
			x.plan, x.groups = was.plan, was.groups // the plan as it was ready; what ended it took it away
			if at.inPlan {
				// No plan speaks of the files yet, and what there is of a copy is an earlier one's.
				x.plan, x.groups, x.copy, x.outcomes, x.unplanned = trialPlan{}, nil, trialCopy{State: "none"}, nil, map[string]bool{}
				for rel := range before.home[0] {
					x.unplanned["Music/"+rel] = true
				}
				if len(x.sent) > 0 {
					t.Errorf("%s at %s: a plan sent %v", k.name, at.name, x.sent)
				}
			}
			r.judged(x)
			t.Logf("%s at %s: %s %s %v, %d requests after it, %d sessions open at Library, Home keeps %s", k.name, at.name, state, why,
				trialCounts(x.copy.Outcomes), len(r.line.asked(""))-asked, len(r.open())-held, r.keeps(g))

			if k.copy == "paused" {
				r.staysPaused()
				r.onCopy("resume", http.StatusAccepted)
			} else {
				if k.over != "" {
					if r.status().State == "signed-in" { // the last answer was in time, and the next request is not
						r.press("plan", map[string]bool{"everything": true}, http.StatusAccepted)
						r.until("the sign-in is over", func() bool { return r.status().State == "signed-out" })
					}
					g = r.signIn()
					if p, c := r.plan(), r.copy(); p.State != "none" || c.State != "none" {
						t.Errorf("%s at %s: another sign-in starts with a plan that is %s and a copy that is %s", k.name, at.name, p.State, c.State)
					}
				}
				before = r.before()
				r.startCopy(r.makePlan())
			}
			c := r.ends(trialWait, "finished", "paused", "stopped")
			if got := trialCounts(c.Outcomes); c.State != "finished" || got["copied"] != int64(len(songs)) || len(got) != 1 {
				t.Errorf("%s at %s, and then the copy is %s %s with %v, want %d songs copied\n%s", k.name, at.name, c.State, c.Reason, got, len(songs), r.story())
			}
			r.judged(r.result(before))
			r.line.heal()
			t.Logf("%s at %s, and everything was copied then: %v", k.name, at.name, time.Since(began).Round(time.Millisecond))
		}
		r.lists(songs)
		r.words(usual)
		r.over()
	}
}

// staysPaused kills Home and starts it again. A copy that was paused is paused
// then too, and asks for nothing.
func (r *trialRig) staysPaused() {
	r.t.Helper()
	r.home.kill()
	asked := len(r.line.asked(""))
	r.home.start()
	r.home.scanned()
	if c := r.copy(); c.State != "paused" {
		r.t.Errorf("a paused copy is %s after a restart", c.State)
	}
	if n := len(r.line.asked("")); n != asked {
		r.t.Errorf("a paused copy asked the library %d times", n-asked)
	}
}

// keeps names the files of the feature in Home's data directory, and fails the
// trial where one of them has a secret of a sign-in that is over.
func (r *trialRig) keeps(g *trialGrant) string {
	r.t.Helper()
	files, err := filepath.Glob(filepath.Join(r.home.data, "cloud-copy*"))
	if err != nil {
		r.t.Fatal(err)
	}
	over := r.status().State == "signed-out"
	var said []string
	for _, p := range files {
		raw, err := os.ReadFile(p)
		if err != nil {
			r.t.Fatal(err)
		}
		var with []string
		for name, secret := range map[string]string{"the grant": g.id, "its secret": g.secret, "the token": g.token} {
			if !bytes.Contains(raw, []byte(secret)) {
				continue
			}
			with = append(with, name)
			if over && name != "the grant" {
				r.t.Errorf("%s of a sign-in that is over is still in %s", name, filepath.Base(p))
			}
		}
		slices.Sort(with)
		said = append(said, fmt.Sprintf("%s (%d bytes, %s)", filepath.Base(p), len(raw), strings.Join(with, ", ")))
	}
	return strings.Join(said, " ")
}
