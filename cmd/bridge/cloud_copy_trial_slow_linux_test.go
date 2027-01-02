package main

// The lines of the trial that take their time: one of 1 Mbit/s each way, 300 ms
// there and back and a cut every 20 seconds, and one that stands still.

import (
	"fmt"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"
)

// trialSlowLine copies so many files of 40 MB over that line, which takes five and
// a half minutes for each without a cut. Library has them in pieces of this size.
func trialSlowLine(piece, files int) func(*testing.T, string) {
	return func(t *testing.T, program string) {
		const size = 40_000_000
		r := newTrialRig(t, program, trialOptions{pace: trialPace{perSecond: 125_000, delay: 150 * time.Millisecond}, upload: fmt.Sprintf("  chunkBytes: %d\n", piece)})
		songs := map[string]trialTags{}
		for i := range files {
			rel, tags := fmt.Sprintf("Ada/Slow/%02d.wav", i+1), trialTags{fmt.Sprintf("Song %d", i+1), "Slow"}
			songs[rel] = tags
			r.put(r.home.roots[0], rel, trialSized(tags, size, uint64(i)))
		}
		usual := r.usual("libraryName: Home\n")
		r.start()
		r.signIn()
		before := r.before()
		p := r.makePlan()
		began := time.Now()
		r.startCopy(p)
		cuts := r.cutsEvery(20 * time.Second)
		c := r.ends(2*time.Hour, "finished", "paused", "stopped")
		took, n := time.Since(began), cuts()
		broken, most := 0, 0
		at := map[string]int{}
		for _, a := range r.line.asked("chunk") {
			if a.status == 0 || !a.heard {
				key := fmt.Sprintf("%s at %d", a.Name, a.Offset)
				at[key]++
				broken, most = broken+1, max(most, at[key])
			}
		}
		x := r.result(before)
		sent := int64(0)
		for _, n := range x.sent {
			sent += n
		}
		t.Logf("%d files of %d bytes in pieces of %d, and %d cuts in %v: %d pieces broke off, %d at most at one place, and %d bytes went out", files, size, piece,
			n, took.Round(time.Second), broken, most, sent)
		if got, want := trialCounts(c.Outcomes), map[string]int64{"copied": int64(files)}; c.State != "finished" || !maps.Equal(got, want) {
			t.Errorf("the copy is %s %s with %v, want %v\n%s", c.State, c.Reason, got, want, r.story())
			for outcome, list := range x.outcomes {
				for _, f := range list {
					t.Logf("%s is %s: %s%s", f.Path, outcome, f.Reason, f.LibraryReason)
				}
			}
		}
		r.judged(x)
		for rel := range songs {
			if _, in := x.library[rel]; !in {
				delete(songs, rel)
			}
		}
		r.lists(songs)
		r.words(usual)
		r.over()
	}
}

// cutsEvery cuts the line again and again, until the function that it returns is
// called, which says how often that was.
func (r *trialRig) cutsEvery(d time.Duration) (ends func() int) {
	var all sync.WaitGroup
	stop, n := make(chan struct{}), 0
	all.Go(func() {
		every := time.NewTicker(d)
		defer every.Stop()
		for {
			select {
			case <-stop:
				return
			case <-every.C:
				r.line.cutAll()
				n++
			}
		}
	})
	ends = sync.OnceValue(func() int {
		close(stop)
		all.Wait()
		return n
	})
	r.t.Cleanup(func() { ends() })
	return ends
}

// trialStandsStill has the connection to the library pass nothing more, either
// way, with no end that Home could hear of, as where a router has forgotten it.
// Home has to notice by itself and go on by another one.
func trialStandsStill(t *testing.T, program string) {
	for _, at := range []trialPlace{
		{"half a piece on its way", false, "chunk", 1, false},
		{"a piece that has arrived", false, "chunk", 1, true},
		{"a commit that is done", false, "commit", 1, true},
	} {
		t.Run(strings.ReplaceAll(at.name, " ", "_"), func(t *testing.T) {
			t.Parallel()
			const piece = 4 << 20 // what a library asks for where nothing is set
			r := newTrialRig(t, program, trialOptions{})
			songs := r.album(r.home.roots[0], "Ada/Still", 3, 5<<20, 1)
			usual := r.usual("libraryName: Home\n")
			r.start()
			r.signIn()
			var once sync.Once
			var from time.Time
			stood := make(chan struct{})
			still := func(a *trialAsk) {
				once.Do(func() {
					a.conn.stall()
					from = time.Now()
					close(stood)
				})
			}
			f := trialFault{on: r.line.trialOn(at.class, at.nth), answer: still}
			if !at.answer {
				f.answer = nil
				f.passes = func(a *trialAsk, n int64) {
					if n >= a.Length/2 {
						still(a)
					}
				}
			}
			r.line.fault(f)
			before := r.before()
			r.startCopy(r.makePlan())
			c := r.ends(10*time.Minute, "finished", "paused", "stopped")
			select {
			case <-stood:
			default:
				t.Fatalf("the line never stood still\n%s", r.story())
			}
			took := time.Since(from)
			if got := trialCounts(c.Outcomes); c.State != "finished" || got["copied"] != int64(len(songs)) || len(got) != 1 {
				t.Errorf("the copy is %s %s with %v, want %d songs copied\n%s", c.State, c.Reason, got, len(songs), r.story())
			}
			var silent time.Duration
			for _, a := range r.line.asked("") {
				if a.At.After(from) {
					silent = a.At.Sub(from)
					break
				}
			}
			if silent > 3*time.Minute { // it takes Home 45 seconds to notice, and some more to ask
				t.Errorf("Home waited for %v on a line that stood still", silent.Round(time.Second))
			}
			x, twice := r.result(before), int64(0)
			for _, one := range x.outcomes["copied"] {
				twice += x.sent[one.Path] - one.Bytes
			}
			if twice > 0 && at.answer || twice > piece {
				t.Errorf("%d bytes were sent twice", twice)
			}
			t.Logf("%s, and the line stands still: Home asks again after %v, everything is copied after %v, and %d bytes were sent twice", at.name,
				silent.Round(time.Second), took.Round(time.Second), twice)
			r.judged(x)
			r.lists(songs)
			r.words(usual)
			r.over()
		})
	}
}
