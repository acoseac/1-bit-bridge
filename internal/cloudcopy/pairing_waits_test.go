package cloudcopy_test

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
)

// What waits until the pairing of a sign-in's phone is known: each step of a plan and of a
// copy, what a press begins, and what is dropped or tidied away.

// calm lets what waits for nothing get on its way: whatever a bridge does in spite of a wait is
// done by then. On a host too slow for that a case shows less, and fails for nothing.
func calm() { time.Sleep(100 * time.Millisecond) }

// TestACopyWaitsForThePairingsAtAnyMoment: from the step on at which the file of the paired
// devices can be read no more, the library is asked for nothing but what is on its way, and no
// song is opened to be read. One that was sent is looked at once more all the same, of which
// nothing goes out, and its outcome written down. The copy says what it waits for, and once the
// file is whole it comes to the same end by itself, with no byte sent twice.
func TestACopyWaitsForThePairingsAtAnyMoment(t *testing.T) {
	waits, all := reaches(t, "a wait"), steps(t)
	for _, n := range someOf(all) {
		waits.run(t, fmt.Sprintf("at step %d", n+1), func(t *testing.T) {
			s := scenesOf(t, phoneA)
			h, plan, pressed := s.home, s.home.Status().ID, make(chan error, 1)
			here, goOn := h.HoldsAt(n + 1)
			go func() { pressed <- h.As(h.By).StartCopy(context.Background(), h.Here(), plan) }()
			cloudcopy.Within(t, here, "the step of the copy")
			waits.came(h)
			mend := damaged(t, h.Rig, damages[n%len(damages)].does)
			h.Rig.Look()
			asked := s.count()
			if h.Came() == cloudcopy.StepAsk {
				asked++
			}
			sends := h.Came() == cloudcopy.StepAsked && s.last() == "capacity" // next it looks at each song of a batch
			var reads, touched atomic.Int64
			h.Opens(func(_ string, open cloudcopy.Handle) cloudcopy.Handle {
				return watched{Handle: open, read: func() { reads.Add(1) }}
			})
			h.Touches(func(string) { touched.Add(1) })
			goOn()
			comes(t, "the copy's wait for the pairings", func() bool {
				st := h.Copy()
				ends := st.State == cloudcopy.CopyFinished && n >= len(all)-4 // with two writes, and nothing to ask between them
				return st.State == cloudcopy.CopyWaiting && st.Reason == unreadable || ends
			})
			if got := s.count(); got != asked || reads.Load() != 0 || sends && touched.Load() != 0 {
				t.Errorf("while nobody can read the pairings the library was asked %d times, want %d, and the copy read %d parts of songs and came to the music %d times",
					got, asked, reads.Load(), touched.Load())
			}
			mend()
			h.Rig.Look()
			s.ends(nil)
			if err := cloudcopy.Within(t, pressed, "the answer to the press"); err != nil {
				t.Errorf("the press is answered %v", err)
			}
		})
	}
}

// aPlanWaits before it looks at the songs of a folder, and before it asks the library once more,
// and comes to its end by itself.
func aPlanWaits(t *testing.T) {
	for _, c := range []struct {
		name  string
		holds func(s *scene) *cloudcopy.Held
		found int64
	}{
		{"before it looks at songs", func(s *scene) *cloudcopy.Held {
			held := cloudcopy.NewHeld(nil)
			list := sync.OnceFunc(func() { close(held.Here) })
			s.home.Walk(func(real func(string, fs.WalkDirFunc) error, dir string, fn fs.WalkDirFunc) error {
				if filepath.Base(dir) == "A" {
					list()
					<-held.Go
				}
				return real(dir, fn)
			})
			return held
		}, 0},
		{"before it asks once more", func(s *scene) *cloudcopy.Held {
			held := cloudcopy.NewHeld(refusal(http.StatusServiceUnavailable, "storage_unavailable"))
			s.answers("check", held.ServeHTTP, nil)
			return held
		}, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := pairOf(t, phoneA)
			h, held := s.home, c.holds(s)
			goOn := sync.OnceFunc(func() { close(held.Go) })
			t.Cleanup(goOn)
			h.Plan("Music")
			cloudcopy.Within(t, held.Here, "the plan's step")
			mend := damaged(t, h.Rig, damages[1].does)
			h.Rig.Look()
			s.was()
			goOn()
			calm()
			if st, asked := h.Status(), s.was(); st.State != cloudcopy.PlanMaking || st.Reason != unreadable || st.Progress == nil || st.Progress.Files != c.found || len(asked) > 0 {
				t.Errorf("while nobody can read the pairings the plan is %s for %q with %+v, and the library was asked %q", st.State, st.Reason, st.Progress, asked)
			}
			mend()
			h.Rig.Look()
			h.Holds(cloudcopy.Files{cloudcopy.GroupToSend: {"Music/A/1.flac", "Music/A/2.flac"}})
		})
	}
}

// aDayStandsStill: a library that cannot take anything has a day before the copy pauses, and the
// time in which nobody can read the pairings is no part of that day, however long it is.
func aDayStandsStill(t *testing.T) {
	t.Parallel()
	s := pairOf(t, phoneA)
	h, cannot := s.home, refusal(http.StatusServiceUnavailable, "storage_unavailable", "Retry-After", "300")
	first := cloudcopy.NewHeld(cannot)
	s.answers("create", first.ServeHTTP, cannot)
	h.Begin()
	cloudcopy.Within(t, first.Here, "the question for a session")
	mend := damaged(t, h.Rig, damages[0].does)
	h.Rig.Look()
	began, blind := h.Hands.Now(), 25*time.Hour
	close(first.Go)
	waiting(t, h)
	h.Hands.Move(blind)
	mend()
	h.Rig.Look()
	h.Pauses("library-cannot-now", "")
	if day := h.Hands.Now().Sub(began) - blind; day < 24*time.Hour || day > 24*time.Hour+5*time.Minute {
		t.Errorf("without the time in which nobody can read the pairings the library had %v, want a day", day)
	}
}

// aFolderGoesMeanwhile: a copy that has waited asks anew whether its plan holds, before it asks
// the library for anything. A library folder that somebody took out of the bridge meanwhile is
// no more of its business. Where it was out before the wait, the copy waits all the same: it is
// not called stopped either while nobody can read the pairings.
func aFolderGoesMeanwhile(t *testing.T) {
	for _, when := range []string{"during the wait", "before it"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			s, _, _ := copying(t)
			h := s.home
			h.Put("More/9.flac", "a song of another folder")
			h.Stop()
			mend := damaged(t, h.Rig, damages[0].does)
			if when == "before it" {
				s.turn("More")
			}
			h.Again()
			waiting(t, h)
			s.was()
			s.turn("More")
			mend()
			h.Rig.Look()
			h.Stops("other-folders")
			h.Leaves()
			if asked := s.was(); !slices.Equal(asked, []string{"delete"}) {
				t.Errorf("after the wait the library was asked %q, want the end of its session alone", asked)
			}
		})
	}
}

// aLastWordWaits: a copy that is cancelled meanwhile is so at once, and on the disk. Its session
// at the library is ended once the file can be read, after a restart too, and until then the
// disk keeps what names that session.
func aLastWordWaits(t *testing.T) {
	t.Parallel()
	s, part, _ := copying(t)
	h := s.home
	mend := damaged(t, h.Rig, damages[0].does)
	h.Rig.Look()
	close(part.Go)
	waiting(t, h)
	s.was()
	if err := h.Cancel(t.Context()); err != nil {
		t.Fatalf("the cancel is answered %v", err)
	}
	for _, when := range []string{"after the cancel", "after a restart"} {
		calm()
		if d, asked := disk(t, h), s.was(); h.Copy().State != cloudcopy.CopyCancelled || d.State != cloudcopy.CopyCancelled || d.Session == "" || len(asked) > 0 {
			t.Errorf("%s the copy is %s, on the disk %s with the session %q, and the library was asked %q", when, h.Copy().State, d.State, d.Session, asked)
		}
		h.Stop()
		h.Again()
	}
	mend()
	h.Rig.Look()
	// The bridge asks once. Whether the library gets its files away at that moment is the
	// library's own matter: Windows refuses it while anything has one of them open.
	comes(t, "the question that ends the session", func() bool { return s.count() > 0 })
	h.Leaves()
	if d, asked := disk(t, h), s.was(); d.Session != "" || !slices.Equal(asked, []string{"delete"}) {
		t.Errorf("once the file can be read the disk has the session %q, and the library was asked %q", d.Session, asked)
	}
}

// aDropWaits: what an earlier sign-in left goes at the start of a bridge whose next one waits for
// its phone's approval, and no earlier than somebody can read whether that phone is paired.
func aDropWaits(t *testing.T) {
	t.Parallel()
	h := pairOf(t, phoneA).home
	h.Stop()
	h.Hands.Free(nil)
	next := cloudcopy.NewRig(t)
	next.ToWaiting()
	next.Stop()
	file := next.File()
	puts(t, filepath.Join(h.Dir, cloudcopy.FileName), []byte(wire(t, file)))
	h.Hand(h.By, fmt.Sprint(file["grantId"]))
	mend := damaged(t, h.Rig, damages[0].does)
	h.Start()
	comes(t, "the sign-in's wait for the pairings", func() bool { return h.As(h.By).Status().Reason == unreadable })
	calm()
	if len(places(t, h)) == 0 {
		t.Error("while nobody can read the pairings the database went")
	}
	h.Asks()
	h.Script.Answer("redeem, nobody has decided")
	mend()
	h.Rig.Look()
	comes(t, "the end of the database", func() bool { return len(places(t, h)) == 0 })
}

// tidyingWaits: the files of a plan that the bridge's stop interrupted stay in the database at the
// next start until the file can be read.
func tidyingWaits(t *testing.T) {
	t.Parallel()
	s := pairOf(t, phoneA)
	h := s.home
	first, question := h.Status().ID, s.holds("check")
	h.Plan("Music")
	cloudcopy.Within(t, question.Here, "the plan's question")
	want := map[string]int64{first: 2, h.Status().ID: 2}
	h.Stop()
	mend := damaged(t, h.Rig, damages[0].does)
	h.Start()
	comes(t, "the wait for the pairings", func() bool { return h.As(h.By).Status().Reason == unreadable })
	calm()
	if got := counts(t, h); !maps.Equal(got, want) {
		t.Errorf("while nobody can read the pairings the database has of the plans %v files, want %v", got, want)
	}
	mend()
	h.Rig.Look()
	comes(t, "the end of the files of the plan that is over", func() bool { return maps.Equal(counts(t, h), map[string]int64{first: 2}) })
}

// removed has another process end the pairing of r's caller once every look that was asked for
// is over. The clock stands still, and finds nothing out.
func removed(t *testing.T, r *cloudcopy.Rig) {
	t.Helper()
	r.Sure()
	if err := elsewhere(t, r).Revoke(r.By.ID()); err != nil {
		t.Fatal(err)
	}
}

// nobodyHasLookedSince another process ended the pairing when a press comes, or when a start
// hands over what a copy needs. That has the pairing looked at before anything goes out for the
// phone.
func nobodyHasLookedSince(t *testing.T) {
	t.Run("a sign-in", func(t *testing.T) {
		t.Parallel()
		r, here := cloudcopy.NewRig(t), emptyHere(t)
		r.By, _ = r.Pair(phoneA)
		r.Start()
		r.Rests()
		removed(t, r)
		r.SignIn()
		frees(t, r)
		r.Asks()
		over(t, r, here, r.By)
	})
	for _, c := range []struct {
		name  string
		comes func(t *testing.T) *scene
		press func(t *testing.T, h *cloudcopy.Home)
	}{
		{"a plan", func(t *testing.T) *scene { return pairOf(t, phoneA) }, func(_ *testing.T, h *cloudcopy.Home) { h.Plan("Music") }},
		{"a start", func(t *testing.T) *scene { return pairOf(t, phoneA) }, func(_ *testing.T, h *cloudcopy.Home) { h.Begin() }},
		{"a resume", func(t *testing.T) *scene {
			s, _, _ := copying(t)
			if err := s.home.Pause(t.Context()); err != nil {
				t.Fatal(err)
			}
			s.home.Pauses("", "")
			return s
		}, func(t *testing.T, h *cloudcopy.Home) {
			if err := h.Resume(t.Context()); err != nil {
				t.Fatal(err)
			}
		}},
		{"a copy that goes on", func(t *testing.T) *scene {
			s, _, _ := copying(t)
			s.home.Stop()
			s.home.Reopens()
			return s
		}, func(_ *testing.T, h *cloudcopy.Home) { h.Job.Ready(h.Here()) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := c.comes(t)
			h, of := s.home, s.home.Name()
			of.Plan = h.Status().ID // also where there is no copy yet
			removed(t, h.Rig)
			h.Hands.Free(nil)
			h.Script.Forget()
			h.Script.Answer("revoke")
			s.was()
			c.press(t, h)
			frees(t, h.Rig)
			h.Asks("revoke")
			gone(t, s, of)
			over(t, h.Rig, h.Here(), h.By)
		})
	}
}
