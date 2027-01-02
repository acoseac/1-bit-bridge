package cloudcopy_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"slices"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// The plan of a copy can stop holding while the copy waits for the pairings. It waits between two
// requests of one batch then, where nothing else asks for the plan before the batch is over.

// pairingWaits are the ways in which a copy comes to wait for the pairings with whatever it does
// next. other is the id of another phone's pairing, and over lets the wait end.
var pairingWaits = []struct {
	name   string
	says   string // why the copy waits by its own words, "" where it does not say that it does
	begins func(t *testing.T, r *cloudcopy.Rig, other string) (over func())
}{
	{"nobody can read the pairings", unreadable, func(t *testing.T, r *cloudcopy.Rig, _ string) func() {
		mend := damaged(t, r, damages[0].does)
		r.Look()
		return func() { mend(); r.Look() }
	}},
	{"a look at them is under way", "", aLookIsUnderWay},
}

// aLookIsUnderWay that reads the pairings well once over lets it, and since it began this bridge
// has unpaired another phone: that wants one more look before anything goes out for r's phone. At
// no time is there a file that cannot be read.
func aLookIsUnderWay(t *testing.T, r *cloudcopy.Rig, other string) (over func()) {
	t.Helper()
	was, err := os.ReadFile(r.Paired)
	if err != nil {
		t.Fatal(err)
	}
	began, goOn := gap(r)
	if err := os.Remove(r.Paired); err != nil {
		t.Fatal(err)
	}
	r.Looks()
	cloudcopy.Within(t, began, "a look at the pairings")
	puts(t, r.Paired, was)
	if err := r.Phones.Revoke(other); err != nil {
		t.Fatal(err)
	}
	return func() { close(goOn); r.Sure() }
}

// TestAPlanHasToHoldAfterAWaitForThePairings that came in the middle of a batch: one that does not
// any more ends the copy there, as it does between two batches. The library gets no commit then, is
// not asked for its room, and ends the session. Where the plan holds, the same batch goes on.
func TestAPlanHasToHoldAfterAWaitForThePairings(t *testing.T) {
	const first, second = "Music/A/1.flac", "Music/A/2.flac"
	settled := cloudcopy.Fates{cloudcopy.OutcomeCopied: {first}, cloudcopy.OutcomeChanged: {second}}
	moments := []struct {
		name  string
		comes func(t *testing.T, s *scene) *cloudcopy.Held // holds the answer that comes before the wait
		fates cloudcopy.Fates                              // what is settled by then
		left  int64
		goes  func(t *testing.T, s *scene) // what the copy comes to where its plan holds
		asks  []string                     // and what the library is asked for that
		open  int                          // and how many sessions there are then
	}{
		{"before a commit", func(_ *testing.T, s *scene) *cloudcopy.Held {
			last := cloudcopy.NewHeld(s.real)
			s.answers("chunk", nil, nil, nil, last.ServeHTTP, nil)
			return last
		}, cloudcopy.Fates{}, 2, goesOn, []string{"commit"}, 0},
		{"before a full library is asked for its room", func(_ *testing.T, s *scene) *cloudcopy.Held {
			full := cloudcopy.NewHeld(refusal(http.StatusInsufficientStorage, "insufficient_storage"))
			s.answers("chunk", full.ServeHTTP, nil)
			return full
		}, cloudcopy.Fates{}, 2, func(_ *testing.T, s *scene) { s.home.Pauses("library-full", "") }, []string{"capacity"}, 1},
		// A song that changes once its session is there is in no commit, so the session outlives that
		// one. Its end sends nothing, and what the library said is not lost for it.
		{"before the end of a session whose files are settled", func(t *testing.T, s *scene) *cloudcopy.Held {
			s.home.On(func(step string) {
				if step == cloudcopy.StepAsked && s.last() == "create" {
					should(t, os.WriteFile(s.home.At(second), []byte("another song altogether"), 0o644))
				}
			})
			return s.does("commit")
		}, settled, 0, func(_ *testing.T, s *scene) { s.home.Finishes(settled) }, []string{"delete"}, 0},
	}
	changes := []struct {
		name, reason string
		do           func(t *testing.T, s *scene)
	}{
		{"a library folder is taken out", "other-folders", func(_ *testing.T, s *scene) { s.turn("More") }},
		{"the library's index is another", "restored", func(t *testing.T, s *scene) {
			if err := manifest.ResetBackupEpoch(manifest.DefaultDBPath(s.home.Dir)); err != nil {
				t.Fatal(err)
			}
		}},
		{"nothing happens", "", func(*testing.T, *scene) {}},
	}
	for _, at := range moments {
		for _, wait := range pairingWaits {
			for _, change := range changes {
				t.Run(at.name+"/"+wait.name+"/"+change.name, func(t *testing.T) {
					t.Parallel()
					s := pairOf(t, phoneA)
					h := s.home
					_, other := h.Pair(phoneB)
					h.Put("More/9.flac", "a song of another folder")
					answer := at.comes(t, s)
					h.Begin()
					cloudcopy.Within(t, answer.Here, "the answer before the wait")
					over, asked := wait.begins(t, h.Rig, other), s.count()
					close(answer.Go)
					h.Awaits()
					if st := h.Copy(); s.count() != asked || (st.State == cloudcopy.CopyWaiting) != (wait.says != "") || st.Reason != wait.says {
						t.Errorf("in its wait the copy is %s, and the library was asked %d times", brief(st), s.count()-asked)
					}
					change.do(t, s)
					over()
					want, open := []string{"delete"}, 0
					if change.reason == "" {
						at.goes(t, s)
						want, open = at.asks, at.open
					} else {
						st := h.Stops(change.reason)
						if fates, _ := h.Fates(st); !reflect.DeepEqual(fates, at.fates) || st.Left.Count != at.left {
							t.Errorf("the copy came to %v, with %d files left", fates, st.Left.Count)
						}
						h.Leaves()
					}
					if got := s.was()[asked:]; !slices.Equal(got, want) {
						t.Errorf("after the wait the library was asked %q, want %q", got, want)
					}
					s.open(open)
				})
			}
		}
	}
}

// TestAFolderGoesWhileACopyWaitsForThePairings, from each of its steps on: what is on its way then
// comes to its end, and nothing follows it but the end of the session. No song is opened to be read
// any more (scene.turn), and the copy stops.
func TestAFolderGoesWhileACopyWaitsForThePairings(t *testing.T) {
	waits, all := reaches(t, "a wait"), steps(t)
	for _, n := range someOf(all[:len(all)-4]) { // with the last ones it has nothing more to ask, and does not wait
		waits.run(t, fmt.Sprintf("at step %d", n+1), func(t *testing.T) {
			s := scenesOf(t, phoneA)
			h, plan, pressed := s.home, s.home.Status().ID, make(chan error, 1)
			h.Put("More/9.flac", "a song of another folder")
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
			goOn()
			waiting(t, h)
			s.turn("More")
			mend()
			h.Rig.Look()
			h.Fates(h.Stops("other-folders"))
			h.Leaves()
			if got := s.was()[asked:]; len(got) > 1 || len(got) == 1 && got[0] != "delete" {
				t.Errorf("after the wait the library was asked %q, want the end of its session at most", got)
			}
			s.open(0)
			if err := cloudcopy.Within(t, pressed, "the answer to the press"); err != nil {
				t.Errorf("the press is answered %v", err)
			}
		})
	}
}
