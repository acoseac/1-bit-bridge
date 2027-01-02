package cloudcopy_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/upload"
)

// Presses on a copy, at whatever it is at.

// disk is what h's disk has of its copy.
func disk(t *testing.T, h *cloudcopy.Home) cloudcopy.Disk {
	t.Helper()
	d, err := h.Kept()
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// wholly requires that the library has nothing but what it had and files that were to be
// sent, every one of them whole, and among these each that h's copy calls copied.
func (s *scene) wholly(st cloudcopy.CopyStatus) {
	s.t.Helper()
	fates, _ := s.home.Fates(st)
	got := s.files()
	for name, body := range got {
		if body != s.had[name] && body != s.sent[name] {
			s.t.Errorf("the library holds %d bytes under the name %s", len(body), name)
		}
	}
	for name, body := range s.had {
		if got[name] != body {
			s.t.Errorf("%s of the library has gone, or is another file", name)
		}
	}
	for _, name := range fates[cloudcopy.OutcomeCopied] {
		if name = name[len("Music/"):]; got[name] == "" {
			s.t.Errorf("%s is called copied, and the library does not have it", name)
		}
	}
}

// TestAPauseAtAnyMoment holds the copy there: the disk has it, nothing more is asked, also
// after a restart, and once it is resumed the copy comes to the same end, with no byte
// sent twice.
func TestAPauseAtAnyMoment(t *testing.T) {
	pauses := reaches(t, "a pause")
	for _, n := range someOf(steps(t)) {
		pauses.run(t, fmt.Sprintf("at step %d", n+1), func(t *testing.T) {
			s := scenes(t)
			h, asked := s.home, 0
			paused := h.PressAt(n+1, func() {
				if err := h.Pause(t.Context()); err != nil {
					t.Errorf("the pause is answered %v", err)
				}
			}, func() bool {
				asked = s.count()
				return cloudcopy.Heard(h.Job.CopyStatus(cloudcopy.Console())).State == cloudcopy.CopyPausing
			})
			s.begins()
			cloudcopy.Within(t, paused, "the answer to the pause")
			pauses.came(h)
			h.On(nil)
			h.Pauses("", "")
			if n%2 == 0 {
				h.Stop()
				if d := disk(t, h); d.State != cloudcopy.CopyPaused {
					t.Fatalf("the disk says that the copy is %q", d.State)
				}
				h.Again()
				h.Pauses("", "")
			}
			if now := s.count(); now != asked {
				t.Errorf("the library was asked %d times before the pause, and %d times after it", asked, now)
			}
			if err := h.Resume(t.Context()); err != nil {
				t.Fatalf("the copy cannot be resumed: %v", err)
			}
			s.ends(nil)
		})
	}
}

// TestACancelAtAnyMoment is on the disk once it is answered. After it the library is asked
// for one thing alone, the end of the session that the disk names then, and for nothing where
// it names none; none is left there, and no restart goes on with the copy. What was copied
// stays. The same plan can be begun again for the files that are left.
func TestACancelAtAnyMoment(t *testing.T) {
	cancels := reaches(t, "a cancel")
	for _, n := range someOf(steps(t)) {
		cancels.run(t, fmt.Sprintf("at step %d", n+1), func(t *testing.T) {
			s := scenes(t)
			h, named := s.home, 0
			cancelled := h.PressAt(n+1, func() {
				if err := h.Cancel(t.Context()); err != nil {
					t.Errorf("the cancel is answered %v", err)
				}
			}, func() bool {
				if cloudcopy.Heard(h.Job.CopyStatus(cloudcopy.Console())).State != cloudcopy.CopyCancelling {
					return false
				}
				s.was()
				h.On(func(step string) {
					if step != cloudcopy.StepWritten {
						return
					}
					if d, err := h.Kept(); err != nil || d.State == cloudcopy.CopyCancelled && d.Session != "" {
						should(t, err)
						named = 1
					}
				})
				return true
			})
			s.begins()
			cloudcopy.Within(t, cancelled, "the answer to the cancel")
			cancels.came(h)
			st := h.Copy()
			if st.State != cloudcopy.CopyCancelled || st.Reason != "" || st.EndedAt == nil {
				t.Fatalf("once the cancel is answered the copy is %+v", st)
			}
			h.Leaves()
			h.On(nil)
			s.wholly(h.Copy())
			if was, want := s.was(), []string{"delete"}[:named]; !slices.Equal(was, want) {
				t.Errorf("after the cancel the library was asked %q, want %q", was, want)
			}
			if left := s.sessions(); len(left) != 0 {
				t.Errorf("%d sessions are left at the library", len(left))
			}
			h.Stop()
			if d := disk(t, h); d.State != cloudcopy.CopyCancelled || d.Session != "" {
				t.Fatalf("the disk says that the copy is %q, and its session %q", d.State, d.Session)
			}
			h.Again()
			if st := h.Copy(); st.State != cloudcopy.CopyCancelled {
				t.Errorf("after a restart the copy is %+v", st)
			}
			if was := s.was(); len(was) != 0 {
				t.Errorf("after a restart the library is asked %q", was)
			}
			if err := h.Job.StartCopy(t.Context(), cloudcopy.Console(), h.Here(), st.PlanID); err != nil {
				t.Fatalf("with %d files left, the same copy is answered %v", st.Left.Count, err)
			}
			h.Finishes(s.want)
			maps.Copy(s.had, s.sent)
			if got := s.files(); !maps.Equal(got, s.had) {
				t.Errorf("the library holds %q", slices.Sorted(maps.Keys(got)))
			}
		})
	}
}

// TestACancelInTheLaterTry, when nothing is left but that: the copy can be begun again all
// the same, and the file gets its later try then, once. A copy that has come to its end
// cannot.
func TestACancelInTheLaterTry(t *testing.T) {
	s := pair2(t)
	h, one := s.home, "Music/A/1.flac"
	h.Move(one, "aside.flac")
	h.Begin()
	h.Finishes(cloudcopy.Fates{cloudcopy.OutcomeCopied: {"Music/A/2.flac"}, cloudcopy.OutcomeUnreadable: {one}})
	if err := h.Job.StartCopy(t.Context(), cloudcopy.Console(), h.Here(), h.Copy().PlanID); !errors.Is(err, cloudcopy.ErrNothingToCopy) {
		t.Errorf("a copy that has come to its end is answered %v", err)
	}

	s = pair2(t)
	h = s.home
	h.Move(one, "aside.flac")
	s.on(func(w http.ResponseWriter, r *http.Request, library http.Handler) {
		if asking(r) == "check" && s.about("A/1.flac") == 2 {
			should(t, os.Rename(h.At("aside.flac"), h.At(one)))
		}
		library.ServeHTTP(w, r)
	})
	in, held := make(chan struct{}), atomic.Bool{}
	h.On(func(step string) {
		if step == cloudcopy.StepAsked && s.last() == "chunk" && s.about("A/1.flac") == 2 && !held.Swap(true) {
			close(in)
			for cloudcopy.Heard(h.Job.CopyStatus(cloudcopy.Console())).State == cloudcopy.CopyRunning {
				time.Sleep(time.Millisecond)
			}
		}
	})
	h.Begin()
	cloudcopy.Within(t, in, "the later try")
	press(t, func() error { return h.Cancel(t.Context()) })
	if st := h.Comes(cloudcopy.CopyCancelled); st.Left.Count != 0 || len(h.Files(cloudcopy.OutcomeUnreadable)) != 1 {
		t.Fatalf("cancelled in the later try, the copy is %s with %d files left", brief(st), st.Left.Count)
	}
	h.Leaves()
	press(t, func() error { return h.Job.StartCopy(t.Context(), cloudcopy.Console(), h.Here(), h.Copy().PlanID) })
	h.Finishes(s.want)
}

// TestTheBridgeCanDieInACancel, before and after its write, before and after its record is
// dropped, and before and after the DELETE. From the write on no start goes on with the
// copy. The session is ended while the record is there, and never asked for twice.
func TestTheBridgeCanDieInACancel(t *testing.T) {
	midway := stepOf(t, "chunk")
	for after := range 8 {
		t.Run(fmt.Sprintf("%d steps after it", after), func(t *testing.T) {
			t.Parallel()
			s := scenes(t)
			h := s.home
			dies := make(chan (<-chan struct{}), 1)
			h.PressAt(midway, func() { _ = h.Cancel(t.Context()) }, func() bool {
				if cloudcopy.Heard(h.Job.CopyStatus(cloudcopy.Console())).State != cloudcopy.CopyCancelling {
					return false
				}
				if d, err := h.Kept(); err != nil || d.State != cloudcopy.CopyRunning || d.Session == "" {
					t.Errorf("before the cancel the disk has %+v (%v)", d, err)
				}
				if after > 0 {
					s.was()
				}
				dies <- h.DiesAt(after + 1)
				return true
			})
			s.begins()
			if died := cloudcopy.Within(t, dies, "the press"); after < 6 { // write, written, write, written, ask, asked: then nothing is left to die at
				cloudcopy.Within(t, died, "the end of the bridge")
			} else {
				h.Comes(cloudcopy.CopyCancelled)
				h.Leaves()
			}
			h.Stop()
			d := disk(t, h)
			want := []cloudcopy.Disk{0: {State: cloudcopy.CopyRunning, Session: d.Session}, 1: {State: cloudcopy.CopyCancelled, Session: d.Session},
				2: {State: cloudcopy.CopyCancelled, Session: d.Session}, 3: {State: cloudcopy.CopyCancelled}, 4: {State: cloudcopy.CopyCancelled}, 5: {State: cloudcopy.CopyCancelled},
				6: {State: cloudcopy.CopyCancelled}, 7: {State: cloudcopy.CopyCancelled}}[after]
			if d.State != want.State || d.Session != want.Session || after < 3 && d.Session == "" {
				t.Fatalf("the disk has %+v, want %+v", d, want)
			}
			h.Again()
			if after == 0 { // nobody was told that it is cancelled
				s.ends(nil)
				return
			}
			var asked []string
			if after != 3 && after != 4 { // the record had gone, and the library was not asked yet
				asked = []string{"delete"}
				s.ended()
			}
			h.Comes(cloudcopy.CopyCancelled)
			if was := s.was(); !slices.Equal(was, asked) {
				t.Errorf("the library was asked %q, want %q", was, asked)
			}
			if left := s.sessions(); len(left) != 1-len(asked) {
				t.Errorf("%d sessions are left at the library", len(left))
			}
			s.wholly(h.Copy())
		})
	}
}

// TestASignOutAtAnyMoment takes the copy with it, and waits for nothing of it. Nothing of
// it goes to the library under the sign-in that comes straight after, or that one's token
// to a session of the old one, and a new plan copies what is left.
func TestASignOutAtAnyMoment(t *testing.T) {
	signOuts := reaches(t, "a sign-out")
	for _, n := range someOf(steps(t)) {
		signOuts.run(t, fmt.Sprintf("at step %d", n+1), func(t *testing.T) {
			s := scenes(t)
			h, asked := s.home, 0
			h.Script.Answer("revoke")
			out := h.PressAt(n+1, func() {
				if _, err := h.Job.SignOut(t.Context(), cloudcopy.Console(), false); err != nil {
					t.Errorf("the sign-out is answered %v", err)
				}
			}, func() bool {
				asked = s.count()
				_, in := h.Job.Library()
				return !in
			})
			s.begins()
			cloudcopy.Within(t, out, "the answer to the sign-out")
			signOuts.came(h)
			h.On(nil)
			h.Rests()
			if st := h.Copy(); st.State != cloudcopy.CopyNone || st.Outcomes != nil {
				t.Errorf("after the sign-out the copy is %+v", st)
			}
			comes(t, "the end of the database", func() bool { return len(places(t, h)) == 0 })
			if now := s.count(); now != asked {
				t.Errorf("the library was asked %d times before the sign-out, and %d times after it", asked, now)
			}
			s.renew("library-b")
			h.Hands.Free(nil)
			h.Enter(s.token)
			passing(h)
			s.back()
			h.Plan("Music")
			h.Ready()
			h.Begin()
			h.Finishes(cloudcopy.Fates{
				cloudcopy.OutcomeCopied: {"Music/A/1 long.flac", "Music/A/2.flac", "Music/A/3 late.flac", "Music/B/changed.flac", "Music/B/same.flac",
					"Music/C/4.flac", "Music/C/gone.flac", "Music/D/5.flac", "Music/" + comesBack},
				cloudcopy.OutcomeOther: {"Music/B/other.flac"},
			})
		})
	}
}

// press makes a press and requires that it is taken, however long what the copy is at may
// take: it is given no time at all.
func press(t *testing.T, do func() error) {
	t.Helper()
	over := make(chan error, 1)
	go func() { over <- do() }()
	if err := cloudcopy.Within(t, over, "the answer to the press"); err != nil {
		t.Fatalf("the press is answered %v", err)
	}
}

// TestAPressWhileTheLibraryIsAsked is answered at once, whatever the library is asked for,
// and whether it has not begun with that, has done it and not said so yet, or wants to be
// asked later. After it nothing goes out but, for a cancel, the end of the session, where
// this bridge has heard of one.
func TestAPressWhileTheLibraryIsAsked(t *testing.T) {
	const before, after, later = "before it begins", "once it has done that", "while it wants to be asked later"
	cases, n := some(9*len(copyAsks)), 0
	run := func(name string, one func(t *testing.T)) {
		if n++; slices.Contains(cases, n-1) {
			t.Run(name, one)
		}
	}
	for _, what := range copyAsks {
		for _, when := range []string{before, after, later} {
			// begins is a copy that has come there.
			begins := func(t *testing.T) (*scene, *cloudcopy.Home) {
				t.Helper()
				t.Parallel()
				s := pair2(t)
				h := s.home
				h.Pressed(time.Hour) // no press is answered but once it is done
				if when == later {
					s.answers(what, refusal(http.StatusServiceUnavailable, "storage_unavailable", "Retry-After", "60"))
					h.Hands.Free(nil)
					h.Begin()
					h.Waits(time.Minute)
					s.was()
					return s, h
				}
				held := s.holds(what)
				if when == after {
					held = s.does(what)
				}
				h.Begin()
				cloudcopy.Within(t, held.Here, "the question for the "+what)
				s.was()
				return s, h
			}
			goes := func(s *scene) { s.on(nil); passing(s.home) }
			run(fmt.Sprintf("%s, %s: a pause", what, when), func(t *testing.T) {
				s, h := begins(t)
				press(t, func() error { return h.Pause(t.Context()) })
				h.Pauses("", "")
				h.Stop()
				if d := disk(t, h); d.State != cloudcopy.CopyPaused {
					t.Errorf("the disk says that the copy is %q", d.State)
				}
				goes(s)
				h.Again()
				h.Pauses("", "")
				if was := s.was(); len(was) != 0 {
					t.Errorf("after the pause the library is asked %q", was)
				}
				press(t, func() error { return h.Resume(t.Context()) })
				s.arrives(nil)
				if made := s.creates(); (len(made) == 0) != (what == "chunk" || what == "commit" || what == "create" && when == after) {
					t.Errorf("the resumed copy asks for the sessions %q", made)
				}
			})
			run(fmt.Sprintf("%s, %s: a cancel", what, when), func(t *testing.T) {
				s, h := begins(t)
				press(t, func() error { return h.Cancel(t.Context()) })
				st := h.Copy()
				if st.State != cloudcopy.CopyCancelled || st.Left.Count != 2 || !strings.Contains(st.Message, "may still arrive") {
					t.Errorf("once the cancel is answered the copy is %s, with %d files left", brief(st), st.Left.Count)
				}
				h.Leaves()
				var asked []string
				if what == "chunk" || what == "commit" {
					asked = []string{"delete"}
				}
				if was := s.was(); !slices.Equal(was, asked) {
					t.Errorf("after the cancel the library is asked %q, want %q", was, asked)
				}
				unheard := 0 // of a session whose create was not answered this bridge has its mark alone
				if what == "create" && when == after {
					unheard = 1
				}
				if left := s.sessions(); len(left) != unheard {
					t.Errorf("%d sessions are left at the library, want %d", len(left), unheard)
				}
				h.Stop()
				goes(s)
				h.Again()
				if was := s.was(); h.Copy().State != cloudcopy.CopyCancelled || len(was) != 0 {
					t.Errorf("after a restart the copy is %s, and the library is asked %q", brief(h.Copy()), was)
				}
				press(t, func() error { return h.Job.StartCopy(t.Context(), cloudcopy.Console(), h.Here(), st.PlanID) })
				h.Finishes(s.want)
				if got := s.cloud.sent(); (len(got) == 0) != (what == "commit" && when == after) {
					t.Errorf("begun again, the copy sends %v", got)
				}
				if left := s.sessions(); len(left) != unheard {
					t.Errorf("begun again, the copy leaves %d sessions, want %d", len(left), unheard)
				}
			})
			run(fmt.Sprintf("%s, %s: a sign-out", what, when), func(t *testing.T) {
				s, h := begins(t)
				h.Script.Answer("revoke")
				press(t, func() error { _, err := h.Job.SignOut(t.Context(), cloudcopy.Console(), false); return err })
				if st := h.Copy(); st.State != cloudcopy.CopyNone {
					t.Errorf("after the sign-out the copy is %s", brief(st))
				}
				h.Rests()
				comes(t, "the end of the database", func() bool { return len(places(t, h)) == 0 })
				if was := s.was(); len(was) != 0 {
					t.Errorf("after the sign-out the library is asked %q", was)
				}
			})
		}
	}
}

// TestACancelWhileTheLibraryCommits asks for the end of the session once, which the library
// refuses then, and the files may arrive all the same: the copy says so, and a new start of
// it finds them there and compares them, sending nothing.
func TestACancelWhileTheLibraryCommits(t *testing.T) {
	s := pair2(t)
	h, in, out := s.home, make(chan struct{}), make(chan struct{})
	once, release := sync.OnceFunc(func() { close(in) }), sync.OnceFunc(func() { close(out) })
	t.Cleanup(release)
	looks := func(paths []string) error {
		if len(paths) == 1 && filepath.Base(paths[0]) == "2.flac" {
			once()
			<-out
		}
		return nil
	}
	s.looks.Store(&looks)
	committed := make(chan struct{})
	s.on(func(w http.ResponseWriter, r *http.Request, library http.Handler) {
		if asking(r) == "commit" {
			defer close(committed)
		}
		library.ServeHTTP(w, r)
	})
	h.Begin()
	cloudcopy.Within(t, in, "the library's look before it places the second file")
	s.was()
	press(t, func() error { return h.Cancel(t.Context()) })
	h.Leaves()
	if was := s.was(); !slices.Equal(was, []string{"delete"}) {
		t.Errorf("after the cancel the library is asked %q", was)
	}
	release()
	cloudcopy.Within(t, committed, "the end of the library's commit") // no look at the session before it (ended)
	s.open(0)
	maps.Copy(s.had, s.sent)
	if got := s.files(); !maps.Equal(got, s.had) {
		t.Errorf("the library holds %q", slices.Sorted(maps.Keys(got)))
	}
	st := h.Copy()
	if st.State != cloudcopy.CopyCancelled || st.Left.Count != 2 || !strings.Contains(st.Message, "may still arrive") {
		t.Errorf("the copy is %s, with %d files left", brief(st), st.Left.Count)
	}
	h.Stop()
	h.Again()
	press(t, func() error { return h.Job.StartCopy(t.Context(), cloudcopy.Console(), h.Here(), st.PlanID) })
	h.Finishes(s.want)
	if was := s.was(); !slices.Equal(was, []string{"check"}) {
		t.Errorf("begun again, the copy asks the library %q", was)
	}
}

// TestPressesAtOnce: whatever several pages press at the same time, one copy is made, and
// it is never in two states.
func TestPressesAtOnce(t *testing.T) {
	for seed := range 12 {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			s := scenes(t)
			h, id := s.home, s.home.Status().ID
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			presses := []func() error{
				func() error { return h.Job.StartCopy(ctx, cloudcopy.Console(), h.Here(), id) },
				func() error { return h.Pause(ctx) },
				func() error { return h.Resume(ctx) },
				func() error { return h.Cancel(ctx) },
			}
			ended := make(chan struct{})
			for page := range 4 {
				go func() {
					defer func() { ended <- struct{}{} }()
					for n := range 12 {
						_ = presses[(seed+page+n*(page+seed+1))%len(presses)]()
					}
				}()
			}
			for range 4 {
				cloudcopy.Within(t, ended, "the end of a page's presses")
			}
			switch st := h.Copy(); st.State {
			case cloudcopy.CopyPaused:
				if err := presses[2](); err != nil {
					t.Fatal(err)
				}
			case cloudcopy.CopyNone, cloudcopy.CopyCancelled:
				h.Begin()
			}
			h.Finishes(s.want)
			maps.Copy(s.had, s.sent)
			if got := s.files(); !maps.Equal(got, s.had) {
				t.Errorf("the library holds %q", slices.Sorted(maps.Keys(got)))
			}
		})
	}
}

// sending is a copy of the two files of pair2 that is sending the first part of the first,
// which the library has not taken. No press on it is answered but once it is done, and its
// last word to the library may take as long.
func sending(t *testing.T) (*scene, *cloudcopy.Home) {
	t.Helper()
	s := pair2(t)
	s.home.Pressed(time.Hour)
	s.home.Last(time.Hour)
	held := s.holds("chunk")
	s.home.Begin()
	cloudcopy.Within(t, held.Here, "the first part of the first file")
	s.on(nil)
	s.was()
	return s, s.home
}

// plans presses for the next plan of h, on any goroutine.
func plans(h *cloudcopy.Home) error {
	return h.Job.Plan(cloudcopy.Console(), h.Here(), cloudcopy.Choice{Kind: cloudcopy.ChoiceSources, IDs: []string{"Music"}, Names: []string{"Music"}, From: h.Resolver.Snapshot()})
}

// ended waits until the bridge has asked the library to end a session, which it asks once, and
// has its answer. It does not look at the library's sessions until then: a look reads their
// files, and on Windows the library cannot remove a file that is being read.
func (s *scene) ended() {
	s.t.Helper()
	comes(s.t, "the question that ends the session", func() bool { return s.heard("delete") })
	s.home.Leaves()
}

// open requires that the library has n sessions of this bridge that have not ended.
func (s *scene) open(n int) {
	s.t.Helper()
	if left := s.sessions(); len(left) != n {
		s.t.Errorf("%d sessions are left at the library, want %d", len(left), n)
	}
}

// TestACancelThatTheDiskDoesNotTakeAtOnce is tried again after growing waits, and at once by
// another press. Until the disk has it nobody is told that it is done, and the log says so
// once.
func TestACancelThatTheDiskDoesNotTakeAtOnce(t *testing.T) {
	log := loggingtest.Record(t)
	full := errors.New("the disk is full")
	_, h := sending(t)
	waited, answered, tried := passing(h), h.Answered(), 0
	h.Fails(func() error {
		if tried++; tried <= 4 && answered() {
			t.Errorf("the cancel is answered before its write %d", tried)
		}
		if tried <= 3 {
			return full
		}
		return nil
	})
	press(t, func() error { return h.Cancel(t.Context()) })
	if st := h.Copy(); st.State != cloudcopy.CopyCancelled || st.Reason != "" || waited() != 23*time.Second+750*time.Millisecond {
		t.Errorf("after %v the copy is %s", waited(), brief(st))
	}
	if lines := log.Lines("cloud copy: a cancel is not on the disk yet"); len(lines) != 1 || !strings.Contains(lines[0], full.Error()) {
		t.Errorf("the log says of it %q", lines)
	}

	_, h = sending(t)
	h.Hands.Free(nil)
	h.Fails(func() error { return full })
	first := make(chan error, 1)
	go func() { first <- h.Cancel(t.Context()) }()
	h.Waits(5 * time.Second)
	if st := h.Copy(); st.State != cloudcopy.CopyCancelling || st.Next == "" {
		t.Errorf("while the disk does not take the cancel the copy is %s", brief(st))
	}
	h.Fails(nil)
	press(t, func() error { return h.Cancel(t.Context()) })
	if err := cloudcopy.Within(t, first, "the answer to the first press"); err != nil || h.Copy().State != cloudcopy.CopyCancelled {
		t.Errorf("after another press the first is answered %v, and the copy is %s", err, brief(h.Copy()))
	}
}

// TestAPressBeforeTheBridgeIsReady, on a copy that was under way when the bridge stopped,
// holds: what serve hands over after it has nothing go on.
func TestAPressBeforeTheBridgeIsReady(t *testing.T) {
	for what, c := range map[string]struct {
		do    func(*cloudcopy.Home, context.Context) error
		state string
		asked []string
	}{
		"a pause":  {(*cloudcopy.Home).Pause, cloudcopy.CopyPaused, nil},
		"a cancel": {(*cloudcopy.Home).Cancel, cloudcopy.CopyCancelled, []string{"delete"}},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			s, h := sending(t)
			h.Stop()
			h.Start()
			h.Rests()
			h.Idles()
			if st, was := h.Copy(), s.was(); st.State != cloudcopy.CopyRunning || len(was) != 0 {
				t.Errorf("before the bridge is ready the copy is %s, and the library is asked %q", brief(st), was)
			}
			press(t, func() error { return c.do(h, t.Context()) })
			before := h.Presses()
			h.Job.Ready(h.Here())
			if h.Presses() != before {
				t.Error("once the bridge is ready it goes on with the copy all the same")
			}
			h.Idles()
			if st, was := h.Copy(), s.was(); st.State != c.state || !slices.Equal(was, c.asked) {
				t.Errorf("after it the copy is %s, and the library is asked %q", brief(st), was)
			}
			s.open(1 - len(c.asked))
			if c.state == cloudcopy.CopyPaused {
				press(t, func() error { return h.Resume(t.Context()) })
				s.ends(nil)
			}
		})
	}
}

// TestAPlanRightAfterACancel is made after the copy's last word to the library, which ends the
// session: it does not end that word, whether this has gone out or was about to.
func TestAPlanRightAfterACancel(t *testing.T) {
	t.Run("before it", func(t *testing.T) {
		s, h := sending(t)
		park := loggingtest.ParkOn(t, "cloud copy: The copy was cancelled. What was copied stays in your library, and files that were on their way may still arrive there.")
		defer park.Release()
		over := make(chan error, 1)
		go func() { over <- h.Cancel(t.Context()) }()
		park.Wait(t)
		if err := cloudcopy.Within(t, over, "the answer to the cancel"); err != nil {
			t.Fatal(err)
		}
		h.Plan("Music")
		park.Release()
		h.Ready()
		s.open(0)
	})
	t.Run("in it", func(t *testing.T) {
		t.Parallel()
		s, h := sending(t)
		written := 0
		h.On(func(step string) {
			switch {
			case step == cloudcopy.StepWritten:
				written++
			case step == cloudcopy.StepAsk && written == 2: // the cancel, and the end of the record
				written++
				should(t, plans(h))
			}
		})
		press(t, func() error { return h.Cancel(t.Context()) })
		h.Leaves()
		h.Ready()
		s.open(0)
	})
}

// TestTheLastWordAboutACopy is not waited for by a sign-out, nor for ever by anybody.
func TestTheLastWordAboutACopy(t *testing.T) {
	t.Run("a sign-out", func(t *testing.T) {
		t.Parallel()
		s, h := sending(t)
		held := s.holds("delete")
		press(t, func() error { return h.Cancel(t.Context()) })
		cloudcopy.Within(t, held.Here, "the last word")
		signOut(t, h)
	})
	t.Run("no answer", func(t *testing.T) {
		t.Parallel()
		s, h := sending(t)
		h.Last(time.Millisecond)
		s.holds("delete")
		press(t, func() error { return h.Cancel(t.Context()) })
		h.Plan("Music")
		h.Ready()
		s.open(1) // which the library ends itself, after a day
	})
}

// leftBehind is a copy that was cancelled, and whose session the library has still: its record
// could not be taken off the disk.
func leftBehind(t *testing.T) (*scene, *cloudcopy.Home) {
	t.Helper()
	t.Parallel()
	s, h := sending(t)
	writes := 0
	h.Fails(func() error {
		if writes++; writes == 2 { // the first is the cancel
			return errors.New("the disk is full")
		}
		return nil
	})
	press(t, func() error { return h.Cancel(t.Context()) })
	h.Idles()
	if st, was := h.Copy(), s.was(); st.State != cloudcopy.CopyCancelled || len(was) != 0 {
		t.Fatalf("where the record stays the copy is %s, and the library is asked %q", brief(st), was)
	}
	s.open(1)
	return s, h
}

// TestASessionThatACancelLeavesBehind, since its record could not be taken off the disk, is
// ended by the next start of the bridge, which no press ends, or before the next copy. Where
// that start cannot take the record off either, it leaves both for the one after it. A copy
// under another sign-in asks for nothing of it, and the library ends it itself.
func TestASessionThatACancelLeavesBehind(t *testing.T) {
	t.Run("the next start", func(t *testing.T) {
		s, h := leftBehind(t)
		h.Stop()
		h.Start()
		h.Rests()
		h.On(func(step string) {
			if step == cloudcopy.StepWrite { // the first is the end of the record
				h.On(nil)
				should(t, plans(h))
			}
		})
		h.Job.Ready(h.Here())
		s.ended()
		s.open(0)
		h.Ready()
	})
	t.Run("the next start, and the one after it", func(t *testing.T) {
		s, h := leftBehind(t)
		h.Stop()
		h.Fails(func() error { return errFull })
		h.Again()
		h.Idles()
		if st, was := h.Copy(), s.was(); st.State != cloudcopy.CopyCancelled || len(was) != 0 {
			t.Errorf("where the record stays once more the copy is %s, and the library is asked %q", brief(st), was)
		}
		s.open(1)
		h.Stop()
		h.Fails(nil)
		h.Again()
		s.ended()
		s.open(0)
	})
	t.Run("the next copy, under another sign-in", func(t *testing.T) {
		s, h := leftBehind(t)
		signOut(t, h)
		s.renew("library-b")
		h.Hands.Free(nil)
		h.Enter(s.token)
		passing(h)
		h.Plan("Music")
		h.Ready()
		s.was()
		h.Begin()
		h.Finishes(s.want)
		if was := s.was(); slices.Contains(was, "delete") {
			t.Errorf("the copy of the next sign-in asks the library %q", was)
		}
	})
	t.Run("the next copy", func(t *testing.T) {
		s, h := leftBehind(t)
		h.Plan("Music")
		h.Ready()
		s.was()
		h.Begin()
		h.Finishes(s.want)
		if was := s.was(); len(was) == 0 || was[0] != "delete" {
			t.Errorf("the next copy asks the library %q", was)
		}
		s.open(0)
	})
}

// TestAPressWhileTheSessionBeforeIsEnded, with which the next copy begins, takes the place of the
// press for that copy. The end of the session is let finish, and then nothing is written, asked or
// waited for by the order that was replaced: nothing goes out of a copy that is paused or cancelled.
func TestAPressWhileTheSessionBeforeIsEnded(t *testing.T) {
	// ready has the next copy's plan ready. From then on no press waits for the disk, which hears
	// of it only after the end of the session.
	ready := func(t *testing.T) (*scene, *cloudcopy.Home) {
		t.Helper()
		s, h := leftBehind(t)
		h.Plan("Music")
		h.Ready()
		h.Pressed(0)
		s.was()
		return s, h
	}
	// ends is that copy once it has asked for the end of the session. The library does that, and
	// answers, once goes is called.
	ends := func(t *testing.T) (s *scene, h *cloudcopy.Home, goes func()) {
		t.Helper()
		s, h = ready(t)
		held := s.holds("delete")
		h.Begin()
		cloudcopy.Within(t, held.Here, "the end of the session before")
		return s, h, func() { close(held.Go) }
	}
	// quiet requires that the session has ended, and that the library was asked for that alone,
	// once.
	quiet := func(s *scene) {
		s.t.Helper()
		if was := s.was(); !slices.Equal(was, []string{"delete"}) {
			s.t.Errorf("the library is asked %q", was)
		}
		s.open(0)
	}
	pause := func(h *cloudcopy.Home) error { return h.Pause(context.Background()) }
	resume := func(h *cloudcopy.Home) error { return h.Resume(context.Background()) }
	cancel := func(h *cloudcopy.Home) error { return h.Cancel(context.Background()) }

	for name, c := range map[string]struct {
		do    func(*cloudcopy.Home) error
		state string
	}{"a pause": {pause, cloudcopy.CopyPaused}, "a cancel": {cancel, cloudcopy.CopyCancelled}} {
		t.Run(name, func(t *testing.T) {
			s, h, goes := ends(t)
			press(t, func() error { return c.do(h) })
			var states []string // that the disk has after the end of the session
			h.On(func(step string) {
				if step == cloudcopy.StepWritten {
					state, err := h.OnDisk()
					should(t, err)
					states = append(states, state)
				}
			})
			goes()
			st := h.Comes(c.state)
			h.Idles()
			if !slices.Equal(states, []string{c.state}) || st.Reason != "" || st.Left.Count != 2 {
				t.Errorf("the copy is %s with %d files left, and the disk had it as %q", brief(st), st.Left.Count, states)
			}
			quiet(s)
			if c.state == cloudcopy.CopyPaused {
				h.Pauses("", "")
				press(t, func() error { return resume(h) })
				s.ends(nil)
			}
		})
	}
	t.Run("a pause and then a resume", func(t *testing.T) {
		s, h, goes := ends(t)
		press(t, func() error { return pause(h) })
		answered, asks := h.Answered(), 0
		press(t, func() error { return resume(h) })
		h.On(func(step string) {
			if step != cloudcopy.StepAsk {
				return
			}
			if asks++; asks == 1 && !answered() {
				t.Error("the library is asked for more before the disk has the resume")
			}
		})
		goes()
		s.ends(nil)
		if made := s.creates(); len(made) != 1 {
			t.Errorf("the library is asked for the sessions %q", made)
		}
	})
	for name, c := range map[string]struct {
		do     func(*cloudcopy.Home) error
		tried  int64 // the writes before the first wait
		state  string
		reason string
	}{
		"a pause and then a resume, and the disk is full": {resume, 2, cloudcopy.CopyPausing, "own-files"},
		"a pause and then a cancel, and the disk is full": {cancel, 1, cloudcopy.CopyCancelling, ""},
	} {
		t.Run(name, func(t *testing.T) {
			s, h, goes := ends(t) // the record has gone from the disk by then
			h.Hands.Free(nil)
			var tried atomic.Int64
			h.Fails(func() error { tried.Add(1); return errFull })
			press(t, func() error { return pause(h) })
			press(t, func() error { return c.do(h) })
			goes()
			h.Waits(5 * time.Second)
			if st := h.Copy(); tried.Load() != c.tried || st.State != c.state || st.Reason != c.reason {
				t.Fatalf("the disk was tried %d times, and then the copy is %s", tried.Load(), brief(st))
			}
			h.Fails(nil)
			h.Pass(5 * time.Second)
			if c.state == cloudcopy.CopyCancelling {
				h.Comes(cloudcopy.CopyCancelled)
				h.Idles()
				quiet(s)
				return
			}
			h.Pauses(c.reason, "")
			quiet(s)
			passing(h)
			press(t, func() error { return resume(h) })
			s.ends(nil)
		})
	}
	for name, every := range map[string]bool{
		"a pause before that, in the write that takes the record off the disk, which fails": false,
		"the same, and so does every write after it":                                        true,
	} {
		t.Run(name, func(t *testing.T) {
			s, h := ready(t)
			h.Hands.Free(nil)
			in, out, tried := make(chan struct{}), make(chan struct{}), atomic.Int64{}
			t.Cleanup(sync.OnceFunc(func() { close(out) }))
			h.Fails(func() error {
				n := tried.Add(1)
				if n == 1 {
					close(in)
					<-out
				}
				if n == 1 || every {
					return errFull
				}
				return nil
			})
			h.Begin()
			cloudcopy.Within(t, in, "the write that takes the record off the disk")
			press(t, func() error { return pause(h) })
			h.On(func(step string) {
				if !h.TakenUp() && (step == cloudcopy.StepWrite || step == cloudcopy.StepAsk) {
					t.Errorf("a step %q of the order that was replaced", step)
				}
			})
			out <- struct{}{}
			if !every {
				h.Pauses("", "")
				quiet(s)
				return
			}
			h.Waits(5 * time.Second)
			if !h.TakenUp() || tried.Load() != 3 {
				t.Errorf("the copy waits after %d writes, and that is the wait of the pause: %v", tried.Load(), h.TakenUp())
			}
			h.Fails(nil)
			h.Pass(5 * time.Second)
			h.Pauses("", "")
		})
	}
	for name, presses := range map[string][]func(*cloudcopy.Home) error{"a pause": {pause}, "a cancel": {cancel}, "a pause and a resume": {pause, resume}} {
		t.Run(name+" as its end is asked for, which is not cut off", func(t *testing.T) {
			s, h := ready(t)
			before, pressed := s.sessions()[0].ID, make(chan struct{})
			h.On(func(step string) {
				if step == cloudcopy.StepAsk {
					h.On(nil)
					for _, do := range presses {
						should(t, do(h))
					}
					close(pressed)
				}
			})
			h.Begin()
			cloudcopy.Within(t, pressed, "the question for the end of the session before")
			h.Idles()
			if slices.ContainsFunc(s.sessions(), func(left *upload.Session) bool { return left.ID == before }) {
				t.Error("the session before is still at the library")
			}
			if asked := strings.Count(strings.Join(s.was(), " "), "delete"); asked != 1 {
				t.Errorf("its end is asked for %d times", asked)
			}
		})
	}
}

// TestASignOutRightAfterAPress that the bridge has not come to leaves nothing of it to do.
func TestASignOutRightAfterAPress(t *testing.T) {
	t.Parallel()
	s := pair2(t)
	h, in, out := s.home, make(chan struct{}), make(chan struct{})
	once, release := sync.OnceFunc(func() { close(in); <-out }), sync.OnceFunc(func() { close(out) })
	t.Cleanup(release)
	h.On(func(step string) {
		if step == cloudcopy.StepWritten {
			once()
		}
	})
	h.Pressed(0)
	h.Begin()
	cloudcopy.Within(t, in, "the first write of the copy")
	press(t, func() error { return h.Pause(t.Context()) })
	h.Script.Answer("revoke")
	press(t, func() error { _, err := h.Job.SignOut(t.Context(), cloudcopy.Console(), false); return err })
	release()
	h.Idles()
	h.Rests() // the account service has heard of it: the end of the test would cut that off
	comes(t, "the end of the database", func() bool { return len(places(t, h)) == 0 })
	if st, was := h.Copy(), s.was(); st.State != cloudcopy.CopyNone || len(was) != 0 {
		t.Errorf("after the sign-out the copy is %s, and the library is asked %q", brief(st), was)
	}
}

// TestARefusedTokenInTheLastWord ends the sign-in as anywhere else, and the copy stays what it
// was: cancelled, for no other reason.
func TestARefusedTokenInTheLastWord(t *testing.T) {
	t.Parallel()
	s, h := sending(t)
	s.answers("delete", refusal(http.StatusUnauthorized, "unauthorized"))
	h.Script.Answer("revoke")
	press(t, func() error { return h.Cancel(t.Context()) })
	comes(t, "the end of the sign-in", func() bool { _, in := h.Job.Library(); return !in })
	h.Rests()
	h.Is(cloudcopy.StateSignedOut, "over")
	comes(t, "the end of the database", func() bool { return len(places(t, h)) == 0 })
	if st := h.Copy(); st.State != cloudcopy.CopyCancelled || st.Reason != "" || st.EndedAt == nil || st.EndedAt.Before(*st.MovedAt) {
		t.Errorf("after it the copy is %s", brief(st))
	}
}
