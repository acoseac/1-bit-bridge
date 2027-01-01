package cloudcopy_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// The copy the whole way: the console over HTTP, the bridge at home behind it, and the
// real receiver of the owner's library over TLS. What a file, a disk, an answer of the
// library or a press at any moment makes of a copy is in the files beside this one; here
// it is what the console makes of a press, and of a look.

// planned makes a plan of the library folder Music by the console, and answers what a
// press for the copy of it says.
func (c *console) planned(h *cloudcopy.Home) (start string) {
	c.t.Helper()
	c.plans(cloudcopy.ChoiceSources, "Music")
	h.Ready()
	return fmt.Sprintf(`{"plan": %q}`, c.asks(http.MethodGet, "plan", "", http.StatusOK, cloudcopy.PlanReady)["id"])
}

// TestTheConsoleCopiesAPlan the whole way, by the console's routes alone: a copy starts by
// the plan's own id, one at a time and with no plan beside it, and is paused, resumed and
// read. The library then has what the plan had to send and nothing else, nothing here has
// changed, and no answer and no line of the log names a secret, the grant's id or a place
// on the disk.
func TestTheConsoleCopiesAPlan(t *testing.T) {
	log := loggingtest.Record(t)
	there := newCloud(t)
	there.got("A/2.flac", "sent by a bridge")
	there.has("A/3.flac", "of the same size")
	h := there.home()
	h.Songs("Music/A/1.flac", "Music/B/5.flac")
	h.Put("Music/A/2.flac", "sent by a bridge")
	h.Put("Music/A/3.flac", "of an equal size")
	passing(h)
	c := consoleOf(t, h)
	mine, had := under(t, h.Music), there.files()

	c.asks(http.MethodGet, "copy", "", http.StatusOK, cloudcopy.CopyNone)
	c.asks(http.MethodGet, "copy/files?plan=any&outcome=copied", "", http.StatusConflict, "cloud_copy_no_copy")
	c.says("copy/pause", "", http.StatusOK, cloudcopy.CopyNone)
	c.says("copy/cancel", "{}", http.StatusOK, cloudcopy.CopyNone)
	c.says("copy/resume", "", http.StatusConflict, "cloud_copy_not_paused")
	c.says("copy", `{"plan": "any"}`, http.StatusConflict, "cloud_copy_no_plan")
	held := there.holds("capacity")
	c.plans(cloudcopy.ChoiceSources, "Music")
	cloudcopy.Within(t, held.Here, "the question for the room")
	c.says("copy", `{"plan": "any"}`, http.StatusConflict, "cloud_copy_planning")
	c.asks(http.MethodGet, "plan/files?plan=any&group=to-send", "", http.StatusConflict, "cloud_copy_no_plan")
	c.asks(http.MethodGet, "copy/files?plan=any&outcome=copied", "", http.StatusConflict, "cloud_copy_no_copy")
	close(held.Go)
	h.Ready()
	start := c.planned(h)
	for _, none := range []string{"", "{}", `{"plan": ""}`} {
		c.says("copy", none, http.StatusBadRequest, "bad_request")
	}
	c.says("copy", `{"plan": "any"}`, http.StatusConflict, "cloud_copy_no_plan")
	if got := there.creates(); len(got) != 0 {
		t.Errorf("before a press that names the plan, the library was asked for the sessions %q", got)
	}

	plan := c.asks(http.MethodGet, "plan", "", http.StatusOK, cloudcopy.PlanReady)
	held = there.holds("chunk")
	c.says("copy", start, http.StatusAccepted, cloudcopy.CopyRunning)
	cloudcopy.Within(t, held.Here, "the first chunk")
	got := c.asks(http.MethodGet, "copy", "", http.StatusOK, cloudcopy.CopyRunning)
	if got["planId"] != plan["id"] || got["madeAt"] != plan["madeAt"] || !reflect.DeepEqual(got["choice"], plan["choice"]) || got["left"] == nil {
		t.Errorf("the copy of the plan %v says %v", plan, got)
	}
	c.says("copy", start, http.StatusConflict, "cloud_copy_copying")
	c.says("copy/resume", "", http.StatusConflict, "cloud_copy_not_paused")
	c.says("plan", `{"sources": ["Music"]}`, http.StatusConflict, "cloud_copy_copying")
	c.says("copy/pause", "{}", http.StatusOK, cloudcopy.CopyPaused)
	close(held.Go)
	c.says("copy", start, http.StatusConflict, "cloud_copy_copying")
	c.says("plan", `{"sources": ["Music"]}`, http.StatusConflict, "cloud_copy_copying")
	c.says("copy/resume", "{}", http.StatusAccepted, cloudcopy.CopyRunning)
	h.Finishes(cloudcopy.Fates{cloudcopy.OutcomeCopied: {"Music/A/1.flac", "Music/A/2.flac", "Music/B/5.flac"}})
	c.says("copy/pause", "", http.StatusOK, cloudcopy.CopyFinished)
	c.says("copy/cancel", "", http.StatusOK, cloudcopy.CopyFinished)
	c.says("copy/resume", "", http.StatusConflict, "cloud_copy_not_paused")
	c.says("copy", start, http.StatusConflict, "cloud_copy_nothing_to_copy")
	mineToRead := "copy/files?plan=" + plan["id"].(string)
	for _, query := range []string{"copy/files", "copy/files?outcome=copied", "copy/files?plan=&outcome=copied",
		mineToRead, mineToRead + "&outcome=", mineToRead + "&outcome=to-send", mineToRead + "&outcome=copied&after=x"} {
		c.asks(http.MethodGet, query, "", http.StatusBadRequest, "bad_request")
	}
	for _, query := range []string{"copy/files?plan=any&outcome=copied", mineToRead + "&outcome=copied&after=another-1"} {
		c.asks(http.MethodGet, query, "", http.StatusConflict, "cloud_copy_no_copy")
	}

	maps.Copy(had, map[string]string{"A/1.flac": "the song Music/A/1.flac", "B/5.flac": "the song Music/B/5.flac"})
	if now := there.files(); !maps.Equal(now, had) {
		t.Errorf("the library holds %v, want %v", now, had)
	}
	if now := under(t, h.Music); !slices.Equal(now, mine) {
		t.Errorf("the music here is %v, and was %v", now, mine)
	}
	h.Songs("Music/B/6.flac")
	there.free.Store(1)
	c.says("copy", c.planned(h), http.StatusConflict, "cloud_copy_no_room")
	c.tellsNothing(log, h, there)
}

// TestTheConsoleCancelsACopy: a cancel is answered once it is on the disk, or after a
// moment as one that is not there yet. The library's session ends with it, what was
// copied stays there, and the same plan can be copied again for the rest.
func TestTheConsoleCancelsACopy(t *testing.T) {
	there := newCloud(t)
	h := there.home()
	h.Songs("Music/1.flac", "Music/2.flac", "Music/3.flac")
	h.Batches(1, 1<<20)
	passing(h)
	c := consoleOf(t, h)
	start := c.planned(h)
	chunks := 0
	second := cloudcopy.NewHeld(there.real)
	there.on(func(w http.ResponseWriter, r *http.Request, library http.Handler) {
		if asking(r) == "chunk" {
			if chunks++; chunks == 2 {
				second.ServeHTTP(w, r)
				return
			}
		}
		library.ServeHTTP(w, r)
	})
	c.says("copy", start, http.StatusAccepted, cloudcopy.CopyRunning)
	cloudcopy.Within(t, second.Here, "the second file")
	h.Pressed(20 * time.Millisecond)
	h.Fails(func() error { return errors.New("this test's disk is full") })
	c.says("copy/cancel", "", http.StatusAccepted, cloudcopy.CopyCancelling)
	c.says("copy/pause", "", http.StatusAccepted, cloudcopy.CopyCancelling)
	c.says("copy", start, http.StatusConflict, "cloud_copy_copying")
	h.Fails(nil)
	h.Pressed(time.Hour)
	close(second.Go)
	h.Comes(cloudcopy.CopyCancelled)
	h.Leaves()
	c.says("copy/cancel", "", http.StatusOK, cloudcopy.CopyCancelled)
	if left := there.sessions(); len(left) != 0 {
		t.Errorf("%d sessions are left at the library", len(left))
	}
	if now := there.files(); !maps.Equal(now, map[string]string{"1.flac": "the song Music/1.flac"}) {
		t.Errorf("after the cancel the library holds %v", now)
	}

	there.on(nil)
	held := there.holds("chunk")
	c.says("copy", start, http.StatusAccepted, cloudcopy.CopyRunning)
	cloudcopy.Within(t, held.Here, "the second file")
	c.says("copy/cancel", "{}", http.StatusOK, cloudcopy.CopyCancelled)
	close(held.Go)
	c.says("copy", start, http.StatusAccepted, cloudcopy.CopyRunning)
	h.Finishes(cloudcopy.Fates{cloudcopy.OutcomeCopied: {"Music/1.flac", "Music/2.flac", "Music/3.flac"}})
}

// TestLibraryFoldersChangedInACopy, on the settings page, which waits for no answer of the
// library: the copy stops, since its plan is of other folders. Once they are the same
// again it can be copied for what is left.
func TestLibraryFoldersChangedInACopy(t *testing.T) {
	there := newCloud(t)
	h := there.home()
	h.Songs("Music/1.flac", "Music/2.flac")
	h.Put("Barn/3.flac", "a song")
	h.Batches(1, 1<<20)
	passing(h)
	c := consoleOf(t, h)
	start := c.planned(h)
	barn, err := json.Marshal(map[string]string{"path": h.At("Barn")})
	if err != nil {
		t.Fatal(err)
	}
	held := there.holds("commit")
	c.says("copy", start, http.StatusAccepted, cloudcopy.CopyRunning)
	cloudcopy.Within(t, held.Here, "the first commit")
	if code, _, body := c.send(http.MethodPost, "/api/roots", "application/json", string(barn)); code != http.StatusCreated {
		t.Fatalf("the library folder is not added: %d %s", code, body)
	}
	close(held.Go)
	if st := h.Stops("other-folders"); st.Left.Count != 1 {
		t.Errorf("the copy says %+v", st)
	}
	c.says("copy", start, http.StatusConflict, "cloud_copy_no_plan")
	if code, _, body := c.send(http.MethodDelete, "/api/roots", "application/json", string(barn)); code != http.StatusNoContent {
		t.Fatalf("the library folder is not removed: %d %s", code, body)
	}
	c.says("copy", start, http.StatusAccepted, cloudcopy.CopyRunning)
	h.Finishes(cloudcopy.Fates{cloudcopy.OutcomeCopied: {"Music/1.flac", "Music/2.flac"}})
}

// TestTheConsolePausesACopy: a pause is answered once it is on the disk, or after a moment as one
// that is not there yet, since its write fails or hangs. In between it can be pressed for
// again, and no other copy and no plan is begun. A resume that the disk does not take leaves
// the copy paused.
func TestTheConsolePausesACopy(t *testing.T) {
	for _, hangs := range []bool{false, true} {
		t.Run(fmt.Sprintf("its write hangs: %v", hangs), func(t *testing.T) {
			there := newCloud(t)
			h := there.home()
			h.Songs("Music/1.flac", "Music/2.flac")
			passing(h)
			c := consoleOf(t, h)
			start := c.planned(h)
			held := there.holds("chunk")
			c.says("copy", start, http.StatusAccepted, cloudcopy.CopyRunning)
			cloudcopy.Within(t, held.Here, "the first file")
			h.Hands.Free(nil)
			h.Pressed(0)
			out := make(chan struct{})
			back := sync.OnceFunc(func() { close(out) })
			t.Cleanup(back)
			h.Fails(func() error {
				if hangs {
					<-out
					return nil
				}
				return errFull
			})
			for range 2 {
				c.says("copy/pause", "", http.StatusAccepted, cloudcopy.CopyPausing)
				c.asks(http.MethodGet, "copy", "", http.StatusOK, cloudcopy.CopyPausing)
			}
			c.says("copy", start, http.StatusConflict, "cloud_copy_copying")
			c.says("plan", `{"sources": ["Music"]}`, http.StatusConflict, "cloud_copy_copying")
			back()
			h.Fails(nil)
			h.Pressed(time.Hour)
			for range 2 {
				c.says("copy/pause", "{}", http.StatusOK, cloudcopy.CopyPaused)
				c.asks(http.MethodGet, "copy", "", http.StatusOK, cloudcopy.CopyPaused)
			}
			h.Fails(func() error { return errFull })
			c.says("copy/resume", "", http.StatusAccepted, cloudcopy.CopyPaused)
			h.Fails(nil)
			passing(h)
			c.says("copy/resume", "", http.StatusAccepted, cloudcopy.CopyRunning)
			h.Finishes(cloudcopy.Fates{cloudcopy.OutcomeCopied: {"Music/1.flac", "Music/2.flac"}})
		})
	}
}
