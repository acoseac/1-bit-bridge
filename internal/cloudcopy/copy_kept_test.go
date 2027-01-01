package cloudcopy_test

import (
	"errors"
	"maps"
	"reflect"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
)

// What the database keeps of the last copy, while the next one begins.

// counts is how many files the database has of each plan, by what the plan is called.
func counts(t *testing.T, h *cloudcopy.Home) map[string]int64 {
	t.Helper()
	got, err := h.Counts()
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// again is a scene whose copy has come to its end, and a second plan that is ready, of the
// same files: these are to be compared. It answers what the two plans are called.
func again(t *testing.T) (s *scene, first, second string) {
	t.Helper()
	s = pair2(t)
	s.begins()
	s.home.Finishes(s.want)
	first = s.home.Status().ID
	s.home.Plan("Music")
	s.home.Holds(cloudcopy.Files{cloudcopy.GroupThere: {"Music/A/1.flac", "Music/A/2.flac"}})
	return s, first, s.home.Status().ID
}

// TestACopyWhoseFirstWriteFailsLeavesTheLastOne: as long as the disk has nothing of the new
// copy, it has the old one, with its plan and its files, and a restart finds that as it was.
func TestACopyWhoseFirstWriteFailsLeavesTheLastOne(t *testing.T) {
	s, first, second := again(t)
	h := s.home
	was := h.Copy()
	h.Fails(func() error { return errors.New("no space left on device") })
	h.Begin()
	if st := h.Pauses("own-files", ""); st.PlanID != second {
		t.Errorf("the copy is of the plan %q, want %q", st.PlanID, second)
	}
	h.Idles() // and has tidied up
	if got, want := counts(t, h), (map[string]int64{first: 2, second: 2}); !maps.Equal(got, want) {
		t.Errorf("the database has of the plans %v files, want %v", got, want)
	}
	h.Stop()
	h.Fails(nil)
	h.Again()
	if now := h.Copy(); !reflect.DeepEqual(now, was) {
		t.Errorf("after the restart the copy is\n%+v\nand was\n%+v", now, was)
	}
	h.Finishes(s.want)
	if st := h.Status(); st.State != cloudcopy.PlanReady || st.ID != second {
		t.Errorf("after the restart the plan is %+v", st)
	}

	// The new copy can be begun still, and once the disk has it the old one goes.
	h.Begin()
	h.Finishes(s.want)
	h.Idles()
	if got, want := counts(t, h), (map[string]int64{second: 2}); !maps.Equal(got, want) {
		t.Errorf("the database has of the plans %v files, want %v", got, want)
	}
}

// TestTheCopyOnTheDiskKeepsItsFiles: before the first write of a new copy is through, the
// plan that is on the disk as copied, the one whose copy is shown, and one that is ready keep
// their files, whatever has the bridge tidy up then.
func TestTheCopyOnTheDiskKeepsItsFiles(t *testing.T) {
	s, first, second := again(t)
	h := s.home
	want := map[string]int64{first: 2, second: 2}
	tidied := false
	h.On(func(step string) {
		if step != cloudcopy.StepWrite || tidied {
			return
		}
		tidied = true
		third, err := h.TidiesBeside(3)
		should(t, err)
		want[third] = 3
		got, err := h.Counts()
		should(t, err)
		if !maps.Equal(got, want) {
			t.Errorf("the database has of the plans %v files, want %v", got, want)
		}
	})
	h.Begin()
	h.Finishes(s.want)
	h.On(nil)
	if h.Idles(); !tidied {
		t.Fatal("the new copy was not written")
	}
	delete(want, first)
	if got := counts(t, h); !maps.Equal(got, want) {
		t.Errorf("once the disk has the new copy, the database has of the plans %v files, want %v", got, want)
	}
}
