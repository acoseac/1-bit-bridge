package cloudcopy_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
)

// What a press on a plan that is being made, and on a copy, names. A page can be open in
// several windows, and since one of them last looked somebody can have cancelled in another
// what it shows, and begun something else: a press is for what its own page has drawn.

// planNamed is the body of a press on the plan called id.
func planNamed(id string) string { return fmt.Sprintf(`{"plan": %q}`, id) }

// copyNamed is the body of a press on the copy called by plan and startedAt.
func copyNamed(plan, startedAt string) string {
	return fmt.Sprintf(`{"plan": %q, "startedAt": %q}`, plan, startedAt)
}

// copyNow is that body for the copy that is there now, as the console gives its name.
func (c *console) copyNow() string {
	c.t.Helper()
	_, _, body := c.send(http.MethodGet, "/api/cloud-copy/copy", "", "")
	var st struct{ PlanID, StartedAt string }
	if err := json.Unmarshal([]byte(body), &st); err != nil || st.PlanID == "" || st.StartedAt == "" {
		c.t.Fatalf("there is no copy to press for (%v): %s", err, body)
	}
	return copyNamed(st.PlanID, st.StartedAt)
}

// onCopy presses for the copy that is there now, and requires the answer.
func (c *console) onCopy(route string, status int, word string) map[string]any {
	c.t.Helper()
	return c.says("copy/"+route, c.copyNow(), status, word)
}

// withholds has the library leave every request for one of these (asking) without an answer
// from now on, for as long as somebody waits for it.
func (c *cloud) withholds(what ...string) {
	c.on(func(w http.ResponseWriter, r *http.Request, library http.Handler) {
		if slices.Contains(what, asking(r)) {
			<-r.Context().Done()
			panic(http.ErrAbortHandler)
		}
		library.ServeHTTP(w, r)
	})
}

// TestAPressNamesWhatItIsFor: one that names nothing, or a copy by half of its name, is
// refused, and one that names another plan or another copy is answered that there is none by
// that name. Nothing comes of either, in memory, on the disk or at the library. The press
// that names what is there is taken, and a second one is as harmless as ever.
func TestAPressNamesWhatItIsFor(t *testing.T) {
	there := newCloud(t)
	h := there.home()
	h.Songs("Music/1.flac")
	c := consoleOf(t, h)
	c.planned(h)
	ready := h.Status().ID

	// stands is everything that a press could change: what the console says, and what this
	// bridge has written.
	stands := func() (all []string) {
		t.Helper()
		for _, route := range []string{"plan", "copy"} {
			_, _, body := c.send(http.MethodGet, "/api/cloud-copy/"+route, "", "")
			all = append(all, body)
		}
		for _, end := range []string{"", "-wal"} {
			data, err := os.ReadFile(filepath.Join(h.Dir, cloudcopy.PlanFileName+end))
			if err != nil {
				t.Fatal(err)
			}
			all = append(all, string(data))
		}
		return all
	}
	refused := func(route string, status int, word string, bodies ...string) {
		t.Helper()
		was, asked := stands(), there.count()
		for _, body := range bodies {
			c.says(route, body, status, word)
		}
		if now := stands(); !slices.Equal(now, was) || there.count() != asked {
			t.Errorf("%s with %q changes something: the plan and the copy were\n%s\nand are\n%s", route, bodies, was[:2], now[:2])
		}
	}

	held := there.holds("capacity")
	c.plans(cloudcopy.ChoiceSources, "Music")
	cloudcopy.Within(t, held.Here, "the question for the room")
	making := h.Status().ID
	refused("plan/cancel", http.StatusBadRequest, "bad_request", "", "{}", planNamed(""), `{"plan": null}`)
	refused("plan/cancel", http.StatusConflict, "cloud_copy_no_plan", planNamed("any"), planNamed(ready), planNamed(strings.ToLower(making)), planNamed(making+" "))
	for range 2 {
		c.says("plan/cancel", planNamed(making), http.StatusOK, cloudcopy.PlanCancelled)
	}
	refused("plan/cancel", http.StatusConflict, "cloud_copy_no_plan", planNamed(ready))

	start := c.planned(h)
	there.withholds("chunk")
	// runs presses, and comes back once the copy waits for the library's answer to a file.
	runs := func(press, body string) {
		t.Helper()
		asked := there.count()
		c.says(press, body, http.StatusAccepted, cloudcopy.CopyRunning)
		comes(t, "the first file", func() bool { return there.count() > asked && there.last() == "chunk" })
	}
	runs("copy", start)
	id, at := h.Copy().PlanID, *h.Copy().StartedAt
	began := at.Format(time.RFC3339Nano)
	others := []string{copyNamed("any", began), copyNamed(ready, began), copyNamed(id+" ", began),
		copyNamed(id, at.Add(time.Nanosecond).Format(time.RFC3339Nano)), copyNamed(id, at.Add(-time.Second).Format(time.RFC3339Nano))}
	strangers := func() {
		t.Helper()
		for _, route := range []string{"copy/pause", "copy/resume", "copy/cancel"} {
			refused(route, http.StatusBadRequest, "bad_request", "", "{}", planNamed(id), `{"startedAt": "`+began+`"}`, copyNamed("", began),
				`{"plan": "`+id+`", "startedAt": null}`)
			refused(route, http.StatusConflict, "cloud_copy_no_copy", others...)
		}
	}
	mine := copyNamed(id, began)
	if now := c.copyNow(); now != mine {
		t.Fatalf("the copy is called %s, want %s", now, mine)
	}
	strangers()
	for range 2 {
		c.says("copy/pause", mine, http.StatusOK, cloudcopy.CopyPaused)
	}
	strangers()
	runs("copy/resume", mine)
	strangers()
	for range 2 {
		c.says("copy/cancel", copyNamed(id, at.In(time.FixedZone("", 7200)).Format(time.RFC3339Nano)), http.StatusOK, cloudcopy.CopyCancelled)
	}
	h.Idles()
	strangers()
	c.says("copy/pause", mine, http.StatusOK, cloudcopy.CopyCancelled)
	c.says("copy/resume", mine, http.StatusConflict, "cloud_copy_not_paused")
}

// TestAPressOnACopyThatWasReplaced since the page last looked, by the copy of another plan or
// by another one of the same plan, also at one reading of this bridge's clock: a resume and a
// cancel of the copy before are none of the one that is there, which stays paused, on the disk
// too.
func TestAPressOnACopyThatWasReplaced(t *testing.T) {
	for _, by := range []struct {
		name  string
		plan  bool          // another one
		later time.Duration // on this bridge's clock
	}{
		{"by the copy of another plan", true, 0},
		{"by another copy of the same plan", false, time.Second},
		{"by another copy of the same plan at one reading of the clock", false, 0},
	} {
		t.Run(by.name, func(t *testing.T) {
			there := newCloud(t)
			h := there.home()
			h.Songs("Music/1.flac")
			c := consoleOf(t, h)
			start := c.planned(h)
			there.withholds("chunk")
			pauses := func() (name string) {
				t.Helper()
				c.says("copy", start, http.StatusAccepted, cloudcopy.CopyRunning)
				c.onCopy("pause", http.StatusOK, cloudcopy.CopyPaused)
				return c.copyNow()
			}
			drawn, at := pauses(), h.Hands.Now()
			names := map[string]bool{drawn: true}
			for _, press := range []string{"copy/resume", "copy/cancel", "copy/pause"} {
				c.onCopy("cancel", http.StatusOK, cloudcopy.CopyCancelled)
				if by.plan {
					start = c.planned(h)
				}
				h.Hands.Move(by.later)
				now := pauses()
				if names[now] {
					t.Errorf("two copies are called %s", now)
				}
				names[now] = true
				c.says(press, drawn, http.StatusConflict, "cloud_copy_no_copy")
				c.asks(http.MethodGet, "copy", "", http.StatusOK, cloudcopy.CopyPaused)
				if disk, err := h.OnDisk(); err != nil || disk != cloudcopy.CopyPaused || c.copyNow() != now {
					t.Errorf("after %s by the name of the copy before, the one that is there is %q on the disk (%v), and is called %s", press, disk, err, c.copyNow())
				}
				drawn = now
			}
			if gone := h.Hands.Now().Sub(at); gone != 3*by.later {
				t.Fatalf("this bridge's clock went on by %v, want %v", gone, 3*by.later)
			}
			there.on(nil)
			passing(h)
			c.says("copy/resume", drawn, http.StatusAccepted, cloudcopy.CopyRunning)
			h.Finishes(cloudcopy.Fates{cloudcopy.OutcomeCopied: {"Music/1.flac"}})
		})
	}
}

// TestACopyKeepsItsName through a pause, a resume and a restart of the bridge: a page that was
// left open meanwhile can press for it still.
func TestACopyKeepsItsName(t *testing.T) {
	there := newCloud(t)
	h := there.home()
	h.Songs("Music/1.flac")
	c := consoleOf(t, h)
	start := c.planned(h)
	there.withholds("chunk")
	c.says("copy", start, http.StatusAccepted, cloudcopy.CopyRunning)
	name := c.copyNow()
	presses := func(route string, status int, state string) {
		t.Helper()
		h.Hands.Move(time.Second)
		c.says("copy/"+route, name, status, state)
		if now := c.copyNow(); now != name {
			t.Errorf("after %s the copy is called %s, and was %s", route, now, name)
		}
	}
	restarts := func(state string) {
		t.Helper()
		h.Hands.Move(time.Hour)
		h.Again()
		c = consoleOf(t, h)
		c.asks(http.MethodGet, "copy", "", http.StatusOK, state)
	}
	presses("pause", http.StatusOK, cloudcopy.CopyPaused)
	presses("resume", http.StatusAccepted, cloudcopy.CopyRunning)
	presses("pause", http.StatusOK, cloudcopy.CopyPaused)
	restarts(cloudcopy.CopyPaused)
	presses("resume", http.StatusAccepted, cloudcopy.CopyRunning)
	restarts(cloudcopy.CopyRunning)
	presses("pause", http.StatusOK, cloudcopy.CopyPaused)
	presses("cancel", http.StatusOK, cloudcopy.CopyCancelled)
	restarts(cloudcopy.CopyCancelled)
	presses("cancel", http.StatusOK, cloudcopy.CopyCancelled)
}
