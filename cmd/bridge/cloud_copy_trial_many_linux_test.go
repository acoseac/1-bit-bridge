package main

// The many files of the trial: a library of 50,000 songs, how long Home is at it,
// how large its database gets, and how its console answers meanwhile.

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// trialSlowest is the longest that the console may take for one answer.
const trialSlowest = 5 * time.Second

// trialOnlooker asks Home's console again and again, as an open page does and more
// often, and keeps how long each answer took.
type trialOnlooker struct {
	r    *trialRig
	stop chan struct{}
	once sync.Once
	all  sync.WaitGroup

	mu   sync.Mutex
	plan string // the plan whose files are asked for too, "" for none
	took map[string][]time.Duration
}

func (r *trialRig) onlooker() *trialOnlooker {
	w := &trialOnlooker{r: r, stop: make(chan struct{}), took: map[string][]time.Duration{}}
	w.all.Go(w.run)
	r.t.Cleanup(w.ends)
	return w
}

func (w *trialOnlooker) ends() {
	w.once.Do(func() { close(w.stop) })
	w.all.Wait()
}

func (w *trialOnlooker) run() {
	for {
		w.mu.Lock()
		routes := map[string]string{"status": "/api/cloud-copy/status", "plan": "/api/cloud-copy/plan", "copy": "/api/cloud-copy/copy", "stats": "/api/stats"}
		if w.plan != "" {
			routes["plan/files"] = "/api/cloud-copy/plan/files?" + url.Values{"plan": {w.plan}, "group": {"to-send"}}.Encode()
		}
		w.mu.Unlock()
		for name, route := range routes {
			began := time.Now()
			status, _, err := w.r.home.fetch(http.MethodGet, route, nil)
			if took := time.Since(began); err == nil && status == http.StatusOK { // it is down for a while where the trial kills it
				w.mu.Lock()
				w.took[name] = append(w.took[name], took)
				w.mu.Unlock()
			}
		}
		select {
		case <-w.stop:
			return
		case <-time.After(5 * trialLook):
		}
	}
}

// lists has the files of a plan asked for as well.
func (w *trialOnlooker) lists(plan string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.plan = plan
}

// until says how long the answers took since the last time, and fails the trial
// for one that took too long.
func (w *trialOnlooker) until(what string) {
	w.r.t.Helper()
	w.mu.Lock()
	took := w.took
	w.took = map[string][]time.Duration{}
	w.mu.Unlock()
	var said []string
	for _, name := range slices.Sorted(maps.Keys(took)) {
		all := slices.Sorted(slices.Values(took[name]))
		half, most := all[len(all)/2], all[len(all)-1]
		said = append(said, fmt.Sprintf("%s %d times, half of them within %v, all within %v", name, len(all), half.Round(100*time.Microsecond), most.Round(time.Millisecond)))
		if most > trialSlowest {
			w.r.t.Errorf("while %s the console took %v for an answer to %s", what, most, name)
		}
	}
	w.r.t.Logf("while %s the console answered: %s", what, strings.Join(said, "; "))
}

// database is how many bytes Home's database of plans and copies has on the disk.
func (r *trialRig) database() (n int64) {
	r.t.Helper()
	files, err := filepath.Glob(filepath.Join(r.home.data, "cloud-copy.db*"))
	if err != nil {
		r.t.Fatal(err)
	}
	for _, p := range files {
		if info, err := os.Stat(p); err == nil {
			n += info.Size()
		}
	}
	return n
}

// trialManyFiles makes plans of 50,000 songs in 5,000 folders and copies them. In
// the middle of the walk the library folder goes away, and comes back empty; Home
// is killed in the middle of a plan, and again in the middle of the copy.
func trialManyFiles(t *testing.T, program string) {
	const folders, each, files = 5000, 10, 50_000
	r := newTrialRig(t, program, trialOptions{})
	music := r.home.roots[0]
	songs := map[string]trialTags{}
	for i := range folders {
		maps.Copy(songs, r.album(music, fmt.Sprintf("Artist %03d/Album %04d", i/20, i), each, 16, uint64(i)))
	}
	began := time.Now()
	lasted := func() time.Duration {
		d := time.Since(began)
		began = time.Now()
		return d.Round(100 * time.Millisecond)
	}
	usual := r.usual("libraryName: Home\n")
	t.Logf("Home's first scan: %v", lasted())
	r.start()
	r.signIn()
	before := r.before()
	everything := func() { r.press("plan", map[string]bool{"everything": true}, http.StatusAccepted) }
	// comesTo waits until the plan has found so many files and asked about so many.
	comesTo := func(found, asked int64) {
		t.Helper()
		r.untilWithin(10*time.Minute, fmt.Sprintf("a plan with %d files, %d of them asked about", found, asked), func() bool {
			p := r.plan()
			if p.State != "making" {
				t.Fatalf("the plan is %s %s before it came so far: %s", p.State, p.Reason, p.Message)
			}
			return p.Progress != nil && p.Progress.Files >= found && p.Progress.Asked >= asked
		})
	}
	w := r.onlooker()

	empty := trialFolderChanges[slices.IndexFunc(trialFolderChanges, func(k trialFolderChange) bool { return k.plan == "source-empty" })]
	for _, c := range []struct {
		goes, comes func(t *testing.T, music, album string)
		why         string
	}{{trialGoesAway, trialComesBack, "source-away"}, {empty.goes, empty.comes, "source-changed"}} {
		everything()
		comesTo(files/5, 0)
		c.goes(t, music, "")
		r.untilWithin(10*time.Minute, "the plan is over", func() bool { return r.plan().State != "making" })
		if p := r.plan(); p.State != "stopped" || p.Reason != c.why || p.Folder != "Music" {
			t.Errorf("the plan whose folder went is %s %s %q, want it stopped for %s", p.State, p.Reason, p.Folder, c.why)
		}
		c.comes(t, music, "")
	}
	w.until("the library folder went away")

	lasted()
	everything()
	comesTo(files, files/2)
	r.home.kill()
	r.home.start()
	if p := r.plan(); p.State != "stopped" || p.Reason != "restarted" || p.Message == "" || p.Next == "" {
		t.Errorf("a plan that a kill broke off is %s %s: %s %s", p.State, p.Reason, p.Message, p.Next)
	}
	t.Logf("a plan until a kill, and the start after it: %v", lasted())
	p := r.makePlan()
	t.Logf("a plan of %d files: %v, and the database has %d KB", p.Groups[0].Count, lasted(), r.database()>>10)
	w.until("it made that plan")

	w.lists(p.ID)
	r.startCopy(p)
	copied := func() (n int64) { return trialCounts(r.copy().Outcomes)["copied"] }
	r.untilWithin(2*time.Hour, "half of the files are copied", func() bool { return copied() >= files/2 })
	t.Logf("half of the copy: %v, and the database has %d KB", lasted(), r.database()>>10)
	w.until("it copied the first half")
	r.home.kill()
	r.home.start()
	n := copied()
	if c := r.copy(); n < files/2 || c.State == "stopped" || c.State == "paused" {
		t.Errorf("after a kill the copy is %s %s with %d files copied, want it to go on from half of %d", c.State, c.Reason, n, files)
	}
	r.untilWithin(10*time.Minute, "the copy goes on after a kill", func() bool { return copied() > n })
	t.Logf("a kill, a start, and the copy goes on: %v", lasted())
	c := r.ends(2*time.Hour, "finished", "paused", "stopped")
	if got := trialCounts(c.Outcomes); c.State != "finished" || got["copied"] != files || len(got) != 1 {
		t.Errorf("the copy is %s %s with %v, want %d files copied\n%s", c.State, c.Reason, got, files, r.story())
	}
	t.Logf("the other half: %v, and the database has %d KB", lasted(), r.database()>>10)
	w.until("it copied the other half")
	x := r.result(before)
	r.judged(x)
	twice := int64(0)
	for name, n := range x.sent {
		twice += n - x.library[name].size
	}
	t.Logf("%d bytes were sent twice", twice)

	lasted()
	p = r.makePlan()
	if got := trialCounts(p.Groups); got["there-not-compared"] != files || len(got) != 1 {
		t.Errorf("another plan has %v, want nothing to send", got)
	}
	t.Logf("another plan, with nothing left to send: %v, and the database has %d KB", lasted(), r.database()>>10)
	w.until("it made another plan")
	w.ends()
	t.Logf("Home had %d MB at most, and Library %d MB", r.home.peak()>>20, r.library.peak()>>20)
	r.untilWithin(time.Hour, "Library has scanned what arrived", func() bool {
		s := r.library.stats()
		return !s.IsScanning && s.TracksIndexed >= files
	})
	r.lists(songs)
	t.Logf("Library lists them all: %v", lasted())
	r.words(usual)
	r.over()
}
