package cloudcopy_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
)

// What the data directory keeps of a plan, and what else may lie in its place.

// comes waits until something is so that comes at once in a healthy run.
func comes(t *testing.T, what string, is func() bool) {
	t.Helper()
	for by := time.Now().Add(30 * time.Second); !is(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(by) {
			t.Fatalf("%s did not come", what)
		}
	}
}

// places is where the plan's files are. A wait for their end asks this and reads
// none of them: one that goes in between is no failure.
func places(t *testing.T, h *cloudcopy.Home) []string {
	t.Helper()
	at, err := filepath.Glob(filepath.Join(h.Dir, cloudcopy.PlanFileName+"*"))
	if err != nil {
		t.Fatal(err)
	}
	return at
}

// kept is what lies in h's data directory under the name of the plan's
// database: its bytes, and those of what SQLite keeps beside it.
func kept(t *testing.T, h *cloudcopy.Home) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, name := range places(t, h) {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		out[filepath.Base(name)] = string(data)
	}
	return out
}

// keeps writes files, by their names, into h's data directory.
func keeps(t *testing.T, h *cloudcopy.Home, files map[string]string) {
	t.Helper()
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(h.Dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// signOut ends h's sign-in, which the service confirms, and waits until nothing
// lies in its data directory under the name of the plan's database.
func signOut(t *testing.T, h *cloudcopy.Home) {
	t.Helper()
	h.Script.Answer("revoke")
	if _, err := h.Job.SignOut(t.Context(), cloudcopy.Console(), false); err != nil {
		t.Fatal(err)
	}
	h.Rests()
	comes(t, "the end of the plan's database", func() bool {
		left, err := filepath.Glob(filepath.Join(h.Dir, cloudcopy.PlanFileName+"*"))
		return err == nil && len(left) == 0
	})
	closed(t, filepath.Join(h.Dir, cloudcopy.PlanFileName))
}

// noPlan requires that h, which is not signed in, says nothing of a plan, nor of the
// files of the one called was, and makes none.
func noPlan(t *testing.T, h *cloudcopy.Home, was string) {
	t.Helper()
	if st := h.Status(); st.State != cloudcopy.PlanNone || st.Before != nil || st.Next != "Sign in to 1-bit Cloud first." {
		t.Errorf("after the sign-out the plan says %+v", st)
	}
	if _, err := h.Job.PlanFiles(t.Context(), cloudcopy.Console(), h.Here(), was, cloudcopy.GroupToSend, ""); !errors.Is(err, cloudcopy.ErrNoPlan) {
		t.Errorf("its files are answered %v", err)
	}
	if err := h.Job.Plan(cloudcopy.Console(), h.Here(), cloudcopy.Choice{}); !errors.Is(err, cloudcopy.ErrNotSignedIn) {
		t.Errorf("another plan is answered %v", err)
	}
}

// TestASignInTakesItsPlanWithIt when it ends, whatever the plan is at. A bridge
// that stopped before the removal, or whose data directory was put back from a
// copy of the whole disk, removes it at its next start.
func TestASignInTakesItsPlanWithIt(t *testing.T) {
	h := newCloud(t).home()
	h.Songs("Music/1.flac")
	h.Plan("Music")
	was, _ := h.Ready()
	left := kept(t, h)
	x := hangs(h, "Music")
	h.Plan("Music")
	cloudcopy.Within(t, x.in, "the call to the disk")
	signOut(t, h)
	noPlan(t, h, was.ID)
	x.release()
	cloudcopy.Within(t, x.over, "the end of the call to the disk")
	noPlan(t, h, was.ID)

	h.Stop()
	if left[cloudcopy.PlanFileName] == "" {
		t.Fatal("the plan had no database")
	}
	keeps(t, h, left)
	h.Start()
	h.Rests()
	noPlan(t, h, was.ID)
	comes(t, "the end of the plan that came back", func() bool { return len(places(t, h)) == 0 })
}

// TestAPlanOfAnotherSignInIsNone: a plan that was made for another permission, or
// for another library, does not hold, though nothing has removed it. With the
// sign-in that it was made for it does.
func TestAPlanOfAnotherSignInIsNone(t *testing.T) {
	h := newCloud(t).home()
	h.Songs("Music/1.flac")
	h.Plan("Music")
	want := cloudcopy.Files{cloudcopy.GroupToSend: {"Music/1.flac"}}
	made := h.Holds(want)
	restart := func(change map[string]any) {
		t.Helper()
		h.Stop()
		f := h.File()
		maps.Copy(f, change)
		data, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}
		keeps(t, h, map[string]string{cloudcopy.FileName: string(data)})
		h.Start()
		h.Rests()
		h.Is(cloudcopy.StateSignedIn, "")
	}
	mine := h.File()
	for _, change := range []map[string]any{
		{"grantId": "ug_0123456789abcdef0123456789abcdef"},
		{"libraryURL": "https://another.cloud.example"},
	} {
		restart(change)
		h.Stopped("other-sign-in", "")
		if _, err := h.Job.PlanFiles(t.Context(), cloudcopy.Console(), h.Here(), made.ID, cloudcopy.GroupToSend, ""); !errors.Is(err, cloudcopy.ErrNoPlan) {
			t.Errorf("%v: its files are answered %v", change, err)
		}
		restart(mine)
		h.Holds(want)
	}
}

// ofVersion stops h, and has its database, with whatever plan is in it, say that it is of
// this version.
func ofVersion(t *testing.T, h *cloudcopy.Home, version int) {
	t.Helper()
	h.Stop()
	if err := rewrites(h, fmt.Sprintf(`PRAGMA user_version = %d`, version)); err != nil {
		t.Fatal(err)
	}
}

// TestAnotherFileInThePlansPlace is neither read as a plan nor written over: the
// feature says that it cannot use its own file, at the start and at a press, and
// a sign-out takes it away. What a link there leads to stays as it is. Nothing but its
// version keeps the database of another release from being read.
func TestAnotherFileInThePlansPlace(t *testing.T) {
	for what, place := range map[string]struct {
		plant   func(t *testing.T, at string) // nil for a whole database with a plan
		version int                           // and the one that it says it is of
	}{
		"a link": {plant: func(t *testing.T, at string) {
			to := filepath.Join(filepath.Dir(at), "elsewhere")
			if err := os.WriteFile(to, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(to, at); err != nil {
				t.Skipf("no links here: %v", err)
			}
		}},
		"a folder": {plant: func(t *testing.T, at string) {
			if err := os.Mkdir(at, 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		"no database": {plant: func(t *testing.T, at string) {
			if err := os.WriteFile(at, []byte(strings.Repeat("no database ", 100)), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		"a later release's":               {version: cloudcopy.PlanVersion + 1},
		"version 1, which no release had": {version: 1},
	} {
		t.Run(what, func(t *testing.T) {
			h := newCloud(t).home()
			h.Songs("Music/1.flac")
			if place.plant != nil {
				h.Stop()
				place.plant(t, filepath.Join(h.Dir, cloudcopy.PlanFileName))
			} else {
				h.Plan("Music")
				h.Ready()
				ofVersion(t, h, place.version)
			}
			own := func() []string { // the plan's place, and what a link there leads to
				return slices.DeleteFunc(under(t, h.Dir), func(f string) bool {
					return !strings.HasPrefix(f, "/"+cloudcopy.PlanFileName) && !strings.HasPrefix(f, "/elsewhere")
				})
			}
			was := own()
			h.Start()
			h.Rests()
			h.Stopped("own-files", "")
			closed(t, filepath.Join(h.Dir, cloudcopy.PlanFileName))
			h.Plan("Music")
			h.Stopped("own-files", "")
			if is := own(); !slices.Equal(is, was) || len(is) == 0 {
				t.Errorf("what lies in the plan's place became %q, was %q", is, was)
			}
			if place.plant == nil {
				ofVersion(t, h, cloudcopy.PlanVersion)
				h.Start()
				h.Rests()
				h.Holds(cloudcopy.Files{cloudcopy.GroupToSend: {"Music/1.flac"}})
			}
			signOut(t, h)
			noPlan(t, h, "any")
			if is := own(); what == "a link" && len(is) != 1 || what != "a link" && len(is) != 0 {
				t.Errorf("after the sign-out %q is left", is)
			}
		})
	}
}

// TestThePlansDatabaseIsItsOwners, and holds no secret of the sign-in. The
// search finds the permission's name, which is none and has to be there.
func TestThePlansDatabaseIsItsOwners(t *testing.T) {
	c := newCloud(t)
	h := c.home()
	h.Songs("Music/1.flac")
	h.Plan("Music")
	h.Ready()
	files := kept(t, h) // with the log beside the database, which has what is not in that yet
	all := strings.Join(slices.Collect(maps.Values(files)), "")
	for _, secret := range []string{c.token, cloudcopy.RecordedSecret} {
		if strings.Contains(all, secret) {
			t.Errorf("the plan's database holds %q", secret)
		}
	}
	if !strings.Contains(all, cloudcopy.RecordedGrant) || !strings.Contains(all, cloudcopy.RecordedURL) {
		t.Error("the control: the plan's database does not say what it was made for")
	}
	for name := range files {
		info, err := os.Stat(filepath.Join(h.Dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if mode := info.Mode().Perm(); mode != 0o600 && runtime.GOOS != "windows" {
			t.Errorf("%s has the mode %o, want 600", name, mode)
		}
	}
	h.Stop() // which closes it, and SQLite puts what it keeps beside it away
	if left := places(t, h); len(left) != 1 {
		t.Errorf("after a stop %q are left", left)
	}
}

// TestAPlanThatCannotBeWritten stops for that, whichever part of it the database does not take,
// and the next one is made once it does.
func TestAPlanThatCannotBeWritten(t *testing.T) {
	h := newCloud(t).home()
	h.Songs("Music/1.flac")
	h.Plan("Music")
	h.Ready()
	for _, refuse := range []string{
		`CREATE TRIGGER no BEFORE INSERT ON plans BEGIN SELECT RAISE(ABORT, 'no'); END`,
		`CREATE TRIGGER no BEFORE INSERT ON files BEGIN SELECT RAISE(ABORT, 'no'); END`,
		`CREATE TRIGGER no BEFORE UPDATE ON files BEGIN SELECT RAISE(ABORT, 'no'); END`,
		`CREATE TRIGGER no BEFORE UPDATE ON plans BEGIN SELECT RAISE(ABORT, 'no'); END`,
	} {
		if err := rewrites(h, refuse); err != nil {
			t.Fatal(err)
		}
		h.Plan("Music")
		h.Stopped("own-files", "")
		if err := rewrites(h, `DROP TRIGGER no`); err != nil {
			t.Fatal(err)
		}
	}
	h.Plan("Music")
	h.Ready()
}

// TestACopyOfAnEarlierSignInStaysStopped once a plan of the next sign-in is ready. The disk has
// both or neither: the next start would find that copy paused again, and in the way of whatever
// the console chooses. Where the disk refuses one of the two, the plan that was being made is
// ready nowhere, and one that it takes stops that copy for good.
func TestACopyOfAnEarlierSignInStaysStopped(t *testing.T) {
	const (
		noCopy = `CREATE TRIGGER no BEFORE INSERT ON copy BEGIN SELECT RAISE(ABORT, 'no'); END`
		noPlan = `CREATE TRIGGER no BEFORE UPDATE ON plans BEGIN SELECT RAISE(ABORT, 'no'); END`
	)
	finds := cloudcopy.Files{cloudcopy.GroupToSend: {"Music/A/1.flac", "Music/A/2.flac"}}
	for name, c := range map[string]struct {
		refuse string // has the disk refuse the last write of a plan before, "" for no such plan
		starts bool   // the bridge starts again after that one
	}{
		"the disk takes both":                       {},
		"the disk refused the copy before a start":  {noCopy, true},
		"the disk refused the copy without a start": {noCopy, false},
		"the disk refused the plan before a start":  {noPlan, true},
		"the disk refused the plan without a start": {noPlan, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := pairOf(t, phoneA)
			h := s.home
			b, _ := h.Pair(phoneB)
			part := s.holds("chunk")
			h.Begin()
			cloudcopy.Within(t, part.Here, "the first part of a song")
			if err := h.Pause(t.Context()); err != nil {
				t.Fatal(err)
			}
			close(part.Go)
			of := h.Name()
			reads := func(when, state, reason string) {
				t.Helper()
				if st := cloudcopy.Heard(h.As(cloudcopy.Console()).CopyStatus()); st.State != state || st.Reason != reason || st.PlanID != of.Plan {
					t.Errorf("%s the console reads of the copy %s, want %s for %q", when, brief(st), state, reason)
				}
			}
			h.Stop()
			h.Hand(b, grantB)
			h.Again()
			h.By = b
			reads("beside the next sign-in", cloudcopy.CopyPaused, "")
			if c.refuse != "" {
				if err := rewrites(h, c.refuse); err != nil {
					t.Fatal(err)
				}
				h.Plan("Music")
				h.Stopped("own-files", "")
				if c.starts {
					h.Stop()
					h.Again()
					h.Stopped("restarted", "")
					reads("after a plan that the disk did not take", cloudcopy.CopyPaused, "")
				}
				if err := rewrites(h, `DROP TRIGGER no`); err != nil {
					t.Fatal(err)
				}
			}
			h.Plan("Music")
			made := h.Holds(finds)
			reads("with the next plan", cloudcopy.CopyStopped, "other-sign-in")
			h.Stop()
			if disk, err := h.Kept(); err != nil || disk.State != cloudcopy.CopyStopped || disk.Session != "" {
				t.Errorf("the disk has the copy as %q with the session %q, %v, want it stopped with none", disk.State, disk.Session, err)
			}
			h.Again()
			h.By = cloudcopy.Console()
			reads("after the next start", cloudcopy.CopyStopped, "other-sign-in")
			if st := h.Holds(finds); st.ID != made.ID {
				t.Errorf("after the next start the plan is %q, want %q", st.ID, made.ID)
			}
			h.Plan("Music") // which is refused beside a copy that is not over
			h.Holds(finds)
		})
	}
}
