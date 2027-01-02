package cloudcopy_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
	"github.com/acoseac/1-bit-bridge/internal/dsn"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// How a plan is made: beside somebody who listens, over a disk that hangs,
// through a stop, and of a large library.

// TestAPlanGivesWayToWhoeverListens before each request and each folder, and
// after its longest wait goes one step all the same.
func TestAPlanGivesWayToWhoeverListens(t *testing.T) {
	c := newCloud(t)
	h := c.home()
	h.Songs("Music/1.flac")
	c.was()
	h.Playing.Store(1)
	h.Plan("Music")
	for range 15 {
		h.Waits(2 * time.Second)
		if was := c.was(); len(was) != 0 {
			t.Fatalf("the library is asked %v while somebody listens", was)
		}
		h.Pass(2 * time.Second)
	}
	h.Waits(2 * time.Second)
	if was := c.was(); !slices.Equal(was, []string{"capacity"}) {
		t.Errorf("after half a minute the library is asked %v, want one step", was)
	}
	h.Playing.Store(0)
	h.Pass(2 * time.Second)
	h.Holds(cloudcopy.Files{cloudcopy.GroupToSend: {"Music/1.flac"}})
}

// hang is a disk that takes a call for the folder at and does not answer it until
// it is let go, and then lists a song that nobody had seen.
type hang struct {
	in, out, over chan struct{}
	calls         atomic.Int32
}

func hangs(h *cloudcopy.Home, at string) *hang {
	x := &hang{in: make(chan struct{}, 16), out: make(chan struct{}), over: make(chan struct{}, 16)}
	h.Walk(func(real func(string, fs.WalkDirFunc) error, dir string, fn fs.WalkDirFunc) error {
		if dir != h.At(at) {
			return real(dir, fn)
		}
		x.calls.Add(1)
		x.in <- struct{}{}
		<-x.out
		err := real(dir, func(name string, e fs.DirEntry, err error) error {
			if !e.IsDir() {
				name = filepath.Join(filepath.Dir(name), "late.flac")
			}
			return fn(name, e, err)
		})
		x.over <- struct{}{}
		return err
	})
	return x
}

func (x *hang) release() { close(x.out) }

// TestAPlanEndsWhereverItIs: a cancel, and the bridge's stop, come back at once
// from every place that a plan can wait in, a call to a disk that never answers
// included. The plan before is still there, nothing that comes late changes
// anything, and after a stop the plan that was being made is called stopped.
func TestAPlanEndsWhereverItIs(t *testing.T) {
	for _, at := range []struct {
		name string
		wait func(t *testing.T, c *cloud, h *cloudcopy.Home) (release func())
	}{
		{"while somebody listens", func(_ *testing.T, _ *cloud, h *cloudcopy.Home) func() {
			h.Playing.Store(1)
			h.Plan("Music")
			h.Waits(2 * time.Second)
			return func() { h.Playing.Store(0) }
		}},
		{"before the library's answer", func(t *testing.T, c *cloud, h *cloudcopy.Home) func() {
			held := cloudcopy.NewHeld(refusal(http.StatusNotFound, "not_found"))
			c.answers("check", held.ServeHTTP)
			h.Plan("Music")
			cloudcopy.Within(t, held.Here, "the check")
			return func() { close(held.Go) }
		}},
		{"until the library may be asked again", func(_ *testing.T, c *cloud, h *cloudcopy.Home) func() {
			c.answers("check", refusal(http.StatusServiceUnavailable, "shutting_down", "Retry-After", "60"))
			h.Plan("Music")
			h.Waits(time.Minute)
			return func() {}
		}},
		{"in a call to a disk that hangs", func(t *testing.T, _ *cloud, h *cloudcopy.Home) func() {
			x := hangs(h, "Music/B")
			h.Plan("Music")
			cloudcopy.Within(t, x.in, "the call to the disk")
			return func() {
				x.release()
				cloudcopy.Within(t, x.over, "the end of the call to the disk")
			}
		}},
	} {
		for _, stop := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, a stop %v", at.name, stop), func(t *testing.T) {
				c := newCloud(t)
				h := c.home()
				h.Songs("Music/A/1.flac", "Music/B/2.flac")
				all := cloudcopy.Files{cloudcopy.GroupToSend: {"Music/A/1.flac", "Music/B/2.flac"}}
				h.Plan("Music")
				h.Holds(all)
				release := at.wait(t, c, h)
				if err := h.Job.MayPlan(cloudcopy.Console()); !errors.Is(err, cloudcopy.ErrPlanning) {
					t.Errorf("another plan is answered %v while one is being made", err)
				}
				state, reason := cloudcopy.PlanCancelled, ""
				if stop {
					h.Stop()
					release()
					h.Start()
					h.Rests()
					state, reason = cloudcopy.PlanStopped, "restarted"
				} else {
					if err := h.Job.CancelPlan(cloudcopy.Console(), h.Status().ID); err != nil {
						t.Fatal(err)
					}
				}
				is := func() {
					t.Helper()
					st := h.Status()
					if st.State != state || st.Reason != reason || st.Progress != nil || st.Groups != nil {
						t.Fatalf("the plan is %+v", st)
					}
					stays(t, h, st, 2)
				}
				is()
				if !stop {
					release()
					is()
				}
				c.on(nil)
				h.Walk(func(real func(string, fs.WalkDirFunc) error, dir string, fn fs.WalkDirFunc) error {
					return real(dir, fn)
				})
				h.Plan("Music")
				h.Holds(all)
			})
		}
	}
}

// TestADiskThatDoesNotAnswer stops the plan after a while, and no second call is
// made to it while the first is out. A plan of another library folder is made
// meanwhile, and what the disk says in the end changes nothing.
func TestADiskThatDoesNotAnswer(t *testing.T) {
	h := newCloud(t).home("Attic", "Cellar")
	h.Songs("Attic/A/1.flac", "Attic/B/2.flac", "Cellar/3.flac")
	h.Plan("Attic")
	h.Ready()
	x := hangs(h, "Attic/B")
	h.Look(50 * time.Millisecond)
	h.Plan("Attic")
	comes(t, "the call to the disk that hangs", func() bool {
		if st := h.Status(); st.State == cloudcopy.PlanStopped && st.Folder != "Attic/B" {
			h.Plan("Attic") // a busy machine has answered an ordinary call before it too late
		}
		return len(x.in) > 0
	})
	stays(t, h, h.Stopped("disk-not-answering", "Attic/B"), 2)
	h.Plan("Attic")
	stays(t, h, h.Stopped("disk-not-answering", "Attic"), 2)
	h.Look(time.Minute)
	h.Plan("Cellar")
	h.Holds(cloudcopy.Files{cloudcopy.GroupToSend: {"Cellar/3.flac"}})
	x.release()
	cloudcopy.Within(t, x.over, "the end of the call to the disk")
	h.Holds(cloudcopy.Files{cloudcopy.GroupToSend: {"Cellar/3.flac"}})
	if n := x.calls.Load(); n != 1 {
		t.Errorf("the folder was asked %d times, want once", n)
	}
}

// TestALookThatOutlivesItsPlan reads what it was given after the plan has gone,
// and the plan must not have written to that on its way out. The race detector
// alone sees such a write, and only where nothing puts it and the read in an order.
// So the look goes on by the clock, and by no word of this test's, which looks at
// the clock too: where the plan was not gone by then, the run has shown nothing,
// and there is another with more time.
func TestALookThatOutlivesItsPlan(t *testing.T) {
	c := newCloud(t)
	h := c.home()
	h.Songs("Music/A/1.flac")
	h.Index("Music/A/2.flac") // which no listing holds, so the plan looks for it
	for held, gone := 200*time.Millisecond, false; !gone; held *= 5 {
		if held > 10*time.Second {
			t.Fatal("no plan was gone before its look went on")
		}
		until := make(chan time.Time, 1)
		h.Search(func() {
			end := time.Now().Add(held)
			until <- end
			time.Sleep(time.Until(end))
		})
		h.Plan("Music")
		end := cloudcopy.Within(t, until, "the look for the song that is lost")
		if err := h.Job.CancelPlan(cloudcopy.Console(), h.Status().ID); err != nil {
			t.Fatal(err)
		}
		h.Search(func() {})
		next := c.holds("capacity")
		h.Plan("Music") // by the goroutine that made the first
		cloudcopy.Within(t, next.Here, "the first request of the next plan")
		gone = time.Now().Before(end)
		close(next.Go)
		h.Holds(cloudcopy.Files{cloudcopy.GroupToSend: {"Music/A/1.flac"}, cloudcopy.GroupNotOnDisk: {"Music/A/2.flac"}})
	}
}

// TestNothingWaitsForTheLibraryOrADisk: while the one or the other keeps the
// plan waiting, another program writes to the plan's database, the console reads
// the state and the plan before, and the index takes a song. A write shows it: a
// reader never waits for a writer in this kind of database.
func TestNothingWaitsForTheLibraryOrADisk(t *testing.T) {
	c := newCloud(t)
	h := c.home()
	moreThanOneAsking(h)
	h.Songs("Music/B/1.flac")
	h.Plan("Music")
	h.Ready()
	free := func(what string) {
		t.Helper()
		db, err := sql.Open("sqlite", dsn.File(filepath.Join(h.Dir, cloudcopy.PlanFileName), "_pragma=busy_timeout(0)"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		for _, write := range []string{`INSERT INTO plans (id, head) VALUES (1000000, '{}')`, `DELETE FROM plans WHERE id = 1000000`} {
			if _, err := db.Exec(write); err != nil {
				t.Errorf("%s: another program cannot write to the database: %v", what, err)
			}
		}
		over := make(chan cloudcopy.PlanStatus, 1)
		go func() {
			h.Add(h.Row("Music/B/1.flac"))
			over <- h.Status()
		}()
		if st := cloudcopy.Within(t, over, "the state "+what); st.State != cloudcopy.PlanMaking || st.Progress == nil {
			t.Errorf("%s the plan says %+v", what, st)
		} else {
			stays(t, h, st, 200)
		}
	}

	held := cloudcopy.NewHeld(refusal(http.StatusServiceUnavailable, "shutting_down"))
	c.answers("check", nil, held.ServeHTTP, nil)
	h.Plan("Music")
	cloudcopy.Within(t, held.Here, "the second check")
	free("while the library is asked")
	close(held.Go)
	h.Waits(5 * time.Second)
	free("while the library wants to be asked later")
	h.Pass(5 * time.Second)
	h.Ready()

	x := hangs(h, "Music/B")
	h.Plan("Music")
	cloudcopy.Within(t, x.in, "the call to the disk")
	free("while the disk is asked")
	if err := h.Job.CancelPlan(cloudcopy.Console(), h.Status().ID); err != nil {
		t.Fatal(err)
	}
	x.release()
	cloudcopy.Within(t, x.over, "the end of the call to the disk")
}

// TestAPlanOutlivesARestart, and holds for the library, the sign-in, the library
// folders and the index that it was made of alone: it is compared at every look,
// and what comes back is taken again.
func TestAPlanOutlivesARestart(t *testing.T) {
	h := newCloud(t).home("Attic", "Cellar")
	h.Songs("Attic/1.flac", "Cellar/2.flac")
	h.Plan("Attic")
	want := cloudcopy.Files{cloudcopy.GroupToSend: {"Attic/1.flac"}}
	made := h.Holds(want)
	h.Start()
	h.Rests()
	if st := h.Holds(want); st.ID != made.ID || !st.MadeAt.Equal(*made.MadeAt) || st.Choice.Names[0] != "Attic" || st.Choice.Kind != cloudcopy.ChoiceSources {
		t.Errorf("after a restart the plan says %+v of %+v", st, st.Choice)
	}

	gone := func(reason string) {
		t.Helper()
		st := h.Stopped(reason, "")
		if st.Choice == nil || st.MadeAt == nil || st.ID != made.ID {
			t.Errorf("a plan that holds no more does not say which it was: %+v", st)
		}
		if _, err := h.Job.PlanFiles(context.Background(), cloudcopy.Console(), h.Here(), made.ID, cloudcopy.GroupToSend, ""); !errors.Is(err, cloudcopy.ErrNoPlan) {
			t.Errorf("its files are answered %v", err)
		}
	}
	h.Resolver.SetRoots(h.Roots[:1])
	gone("other-folders")
	h.Resolver.SetRoots([]string{h.Roots[0], h.At("Another")})
	gone("other-folders")
	h.Resolver.SetRoots([]string{h.Roots[1], h.Roots[0]}) // the same ones
	h.Holds(want)
	h.Resolver.SetRoots(h.Roots)
	h.Restored()
	gone("restored")
	h.Plan("Attic")
	h.Holds(want)
}

// TestWhatChangesWhileAPlanIsMade ends it, with the plan before no longer valid
// either: other library folders, or another index.
func TestWhatChangesWhileAPlanIsMade(t *testing.T) {
	for reason, change := range map[string]func(t *testing.T, h *cloudcopy.Home){
		"other-folders": func(_ *testing.T, h *cloudcopy.Home) { h.Resolver.SetRoots(h.Roots[:1]) },
		"restored": func(t *testing.T, h *cloudcopy.Home) {
			if err := manifest.ResetBackupEpoch(manifest.DefaultDBPath(h.Dir)); err != nil {
				t.Error(err)
			}
		},
	} {
		t.Run(reason, func(t *testing.T) {
			c := newCloud(t)
			h := c.home("Attic", "Cellar")
			h.Songs("Attic/1.flac", "Cellar/2.flac")
			h.Plan("Attic", "Cellar")
			h.Ready()
			c.on(func(w http.ResponseWriter, r *http.Request, library http.Handler) {
				if filepath.Base(r.URL.Path) == "check" {
					change(t, h)
				}
				library.ServeHTTP(w, r)
			})
			h.Plan("Attic", "Cellar")
			if st := h.Stopped(reason, ""); st.Before == nil || st.Before.State != cloudcopy.PlanStopped || st.Before.Reason != reason {
				t.Errorf("the plan before says %+v", st.Before)
			}
		})
	}
}

// TestALargeLibrary is asked about in parts of a thousand and read in pages, and
// the memory holds a part of it at a time. The bound of the memory says so at
// the full size alone, whose files would take more than that all together.
func TestALargeLibrary(t *testing.T) {
	files, bound := largeLibrary, int64(3<<20)
	if runtime.GOOS == "windows" {
		files = 3_000 // which take as long to be made there
	}
	c := newCloud(t)
	h := c.home()
	var rows []*manifest.Track
	for n := range files {
		name := fmt.Sprintf("Music/An Artist %02d/An album of theirs/%05d - A song with a name.flac", n/200, n)
		h.Put(name, "a song")
		rows = append(rows, h.Row(name))
	}
	h.Add(rows...)
	rows = nil
	c.was()
	live := func() int64 {
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	var (
		mu    sync.Mutex
		parts int
		seen  = make([]byte, files) // how often the library was asked about each
	)
	before, most := live(), int64(0)
	c.on(func(w http.ResponseWriter, r *http.Request, library http.Handler) {
		mu.Lock()
		most = max(most, live())
		for _, part := range c.checks() {
			if parts++; len(part) > 1000 {
				t.Errorf("the library is asked about %d files at once", len(part))
			}
			for _, f := range part {
				var n int
				_, _ = fmt.Sscanf(filepath.Base(f.Path), "%d", &n)
				seen[n]++
			}
		}
		c.was() // forgotten, since it would fill the memory itself
		mu.Unlock()
		library.ServeHTTP(w, r)
	})
	h.Plan("Music")
	looks, longest, began := 0, time.Duration(0), time.Now()
	for ; ; looks++ {
		asked := time.Now()
		st := h.Status()
		longest = max(longest, time.Since(asked))
		if st.State != cloudcopy.PlanMaking {
			break
		}
		time.Sleep(time.Millisecond)
	}
	took := time.Since(began)
	st, got := h.Ready()
	if len(got[cloudcopy.GroupToSend]) != files || len(got) != 1 || !*st.Complete {
		t.Errorf("the plan holds %d files to send of %d", len(got[cloudcopy.GroupToSend]), files)
	}
	if parts != files/1000 || slices.ContainsFunc(seen, func(times byte) bool { return times != 1 }) {
		t.Errorf("the library is asked %d times, and not about each file once", parts)
	}
	if files == 20_000 && most-before > bound {
		t.Errorf("%d bytes more are in the memory while the plan is made, want no more than %d", most-before, bound)
	}
	t.Logf("%d files in %v: %d KiB in the memory at the most, past what was there; %d looks at the state, the longest %v",
		files, took, (most-before)>>10, looks, longest)
}
