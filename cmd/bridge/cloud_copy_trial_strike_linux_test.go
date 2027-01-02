package main

// The interruptions of the trial: a bridge that dies, or a line that is cut, at
// a moment that a seed picks, and a run that has to come to its end all the
// same.

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"testing"
	"time"
)

// trialStrike is one interruption.
type trialStrike struct {
	seed    uint64
	hits    string        // "home", "library" or "line"
	request int           // the request of the run that it falls on, from 1
	at      string        // where in that request: "its start", "its middle" or "its answer"
	held    bool          // the request waits there until the strike has fallen
	late    time.Duration // where it does not, how much later the strike falls, most often between two requests
	down    time.Duration // how long what was hit stays away
}

// trialStrikeOf is the strike of a seed on a run of so many requests. Six seeds
// in a row have each of the three hit both ways.
func trialStrikeOf(seed uint64, requests int) trialStrike {
	pick := rand.New(rand.NewPCG(seed, 2087))
	s := trialStrike{seed: seed, hits: []string{"home", "library", "line"}[seed%3], held: seed%2 == 0, request: 1 + pick.IntN(requests),
		at: []string{"its start", "its middle", "its answer"}[pick.IntN(3)]}
	if late := time.Duration(pick.IntN(40)) * time.Millisecond; !s.held {
		s.late = late
	}
	if pick.IntN(4) == 0 {
		s.down = time.Duration(pick.IntN(7000)) * time.Millisecond
	}
	return s
}

func (s trialStrike) String() string {
	when := "at " + s.at
	if !s.held {
		when = fmt.Sprintf("%v after %s", s.late, s.at)
	}
	return fmt.Sprintf("seed %d: %s, %s of request %d, away for %v", s.seed, s.hits, when, s.request, s.down)
}

// strikes has the strike fall on the run that begins now, and returns what is
// closed once it has.
func (r *trialRig) strikes(s trialStrike) <-chan struct{} {
	n, come, fallen := 0, make(chan struct{}), make(chan struct{})
	f := trialFault{on: func(*trialAsk) bool { n++; return n == s.request }}
	falls := func(a *trialAsk) {
		close(come)
		if s.held {
			select {
			case <-fallen:
			case <-a.gone:
			}
		}
	}
	switch s.at {
	case "its start":
		f.ask = falls
	case "its answer":
		f.answer = falls
	default: // the middle of its body, where it has one
		over := false
		f.ask = func(a *trialAsk) {
			if a.Length == 0 {
				over = true
				falls(a)
			}
		}
		f.passes = func(a *trialAsk, passed int64) {
			if !over && passed >= a.Length/2 {
				over = true
				falls(a)
			}
		}
	}
	r.line.fault(f)
	go r.falls(s, come, fallen)
	return fallen
}

func (r *trialRig) falls(s trialStrike, come <-chan struct{}, fallen chan<- struct{}) {
	defer close(fallen)
	select {
	case <-come:
	case <-r.t.Context().Done():
		return
	}
	time.Sleep(s.late)
	switch s.hits {
	case "home":
		r.home.kill()
	case "library":
		r.library.kill()
	case "line":
		r.line.breaks()
	}
}

// rises brings back what the strike hit.
func (r *trialRig) rises(s trialStrike) {
	r.t.Helper()
	time.Sleep(s.down)
	switch s.hits {
	case "home":
		r.home.start()
	case "library":
		r.library.start()
	case "line":
		r.line.mend()
	}
}

// interrupted makes a plan of everything and its copy with the strike falling on
// them, and returns what came of it and how many bytes were sent more than once.
// A press that Home has answered must not be lost: Home goes on with it, or says
// that it ended and why.
func (r *trialRig) interrupted(s trialStrike) (x *trialResult, twice int64) {
	r.t.Helper()
	before := r.before()
	var p trialPlan
	var c trialCopy
	was := r.plan().ID
	fallen, up := r.strikes(s), false

	// sees has Home's answer in into. Where the strike has fallen, what it hit
	// comes back first.
	sees := func(name string, into any) bool {
		select {
		case <-fallen:
			if !up {
				up = true
				r.rises(s)
			}
		default:
		}
		status, raw, err := r.home.fetch(http.MethodGet, "/api/cloud-copy/"+name, nil)
		return err == nil && status == http.StatusOK && json.Unmarshal(raw, into) == nil
	}
	// press says whether Home has answered that it does it. It may have died.
	press := func(route string, body any) bool {
		status, raw, err := r.home.fetch(http.MethodPost, "/api/cloud-copy/"+route, body)
		if err == nil && status != http.StatusAccepted {
			r.t.Fatalf("%v: the press %s: %d %s", s, route, status, raw)
		}
		return err == nil
	}

	taken := press("plan", map[string]bool{"everything": true})
	r.untilWithin(5*time.Minute, s.String()+": a plan", func() bool {
		if p = (trialPlan{}); !sees("plan", &p) || p.State == "making" {
			return false
		}
		switch known := p.ID != was && p.State != "none"; {
		case known && p.State == "ready":
			return true
		case !known && taken:
			r.t.Fatalf("%v: the press for a plan is lost, and nothing says so: %+v", s, p)
		case known && (p.Message == "" || p.Reason == ""):
			r.t.Fatalf("%v: the plan is %s, and nothing says why: %+v", s, p.State, p)
		}
		was, taken = p.ID, press("plan", map[string]bool{"everything": true})
		return false
	})

	taken = press("copy", map[string]string{"plan": p.ID})
	r.untilWithin(5*time.Minute, s.String()+": a copy", func() bool {
		if c = (trialCopy{}); !sees("copy", &c) {
			return false
		}
		if c.State == "none" || c.PlanID != p.ID {
			if taken {
				r.t.Fatalf("%v: the press for a copy is lost, and nothing says so: %+v", s, c)
			}
			taken = press("copy", map[string]string{"plan": p.ID})
			return false
		}
		switch c.State {
		case "running", "waiting":
			return false
		case "finished":
			return up // a strike on the last of it finds a copy that stays finished
		}
		r.t.Fatalf("%v: the copy is %s and does not go on: %s %s\n%s", s, c.State, c.Reason, c.Message, r.story())
		return false
	})
	x = r.result(before)
	for _, f := range x.outcomes["copied"] { // those from before among them, compared once more and not sent
		if n := x.sent[f.Path]; n > 0 {
			twice += n - f.Bytes
		}
	}
	return x, twice
}

// trialInterrupted makes a run without trouble, which shows how many requests
// one has, and then one for each seed, each over an album of its own.
func trialInterrupted(seeds ...uint64) func(*testing.T, string) {
	return func(t *testing.T, program string) {
		r := newTrialRig(t, program, trialOptions{upload: "  chunkBytes: 65536\n"})
		songs := r.album(r.home.roots[0], "Ada/Album 0", 5, 200<<10, 0)
		usual := r.usual("libraryName: Home\n")
		r.start()
		r.signIn()
		before, n := r.before(), len(r.line.asked(""))
		r.startCopy(r.makePlan())
		r.ends(trialWait, "finished")
		r.judged(r.result(before))
		n = len(r.line.asked("")) - n
		var all int64
		for _, seed := range seeds {
			s := trialStrikeOf(seed, n)
			began := time.Now()
			for p, tags := range r.album(r.home.roots[0], fmt.Sprintf("Ada/Album %d", seed), 5, 200<<10, seed) {
				songs[p] = tags
			}
			x, twice := r.interrupted(s)
			r.judged(x)
			if got := trialCounts(x.copy.Outcomes); got["copied"] != int64(len(songs)) || len(got) != 1 {
				t.Errorf("%v: the copy came to %v, want %d songs copied", s, got, len(songs))
			}
			all += twice
			t.Logf("%v: %d bytes sent twice, %v", s, twice, time.Since(began).Round(time.Millisecond))
			if t.Failed() {
				t.Fatalf("%v\n%s", s, r.story())
			}
		}
		t.Logf("%d runs of %d requests each, %d bytes sent twice", len(seeds), n, all)
		r.lists(songs)
		r.words(usual)
		r.over()
	}
}
