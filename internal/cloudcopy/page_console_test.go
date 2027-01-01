package cloudcopy_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
)

// onThePage has node press the console's own page as the scenario of
// testdata/cloud_page_live.mjs does, and answers what it printed. What somebody else has to do
// meanwhile comes with a request to next.
func (c *console) onThePage(scenario string, next func()) (page struct {
	Showed map[string]string
	Rows   []struct{ Press, Before, After, Says, Then string }
	Faults []string
}) {
	c.t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		if os.Getenv("CI") != "" {
			c.t.Fatal("node is not installed under CI, where this test never skips")
		}
		c.t.Skip("node is not installed: this test runs the console's own page")
	}
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { next() }))
	c.t.Cleanup(other.Close)
	ctx, cancel := context.WithTimeout(c.t.Context(), time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, node, "testdata/cloud_page_live.mjs", c.url, scenario, other.URL).Output()
	var said *exec.ExitError
	if errors.As(err, &said) {
		c.t.Fatalf("the page: %v\n%s", err, said.Stderr)
	}
	if err != nil || json.Unmarshal(out, &page) != nil || len(page.Faults) > 0 {
		c.t.Fatalf("the page: %v, %q\n%s", err, page.Faults, out)
	}
	return page
}

// TestThePageOnARunningBridge presses the console's own page the whole way, where every
// answer is that of a running bridge: signed out and in again by a code that somebody
// approves, a plan, its copy, and the end. What the page makes of each single answer is in
// the tests beside it (internal/admin); here it is that the page and the bridge mean the
// same by each of them, and that the music is there at the end.
func TestThePageOnARunningBridge(t *testing.T) {
	there := newCloud(t)
	there.got("A/2.flac", "sent by a bridge")
	h := there.home()
	h.Songs("Music/A/1.flac", "Music/B/5.flac")
	h.Put("Music/A/2.flac", "sent by a bridge")
	passing(h)
	c := consoleOf(t, h)
	want := there.files()
	maps.Copy(want, map[string]string{"A/1.flac": "the song Music/A/1.flac", "B/5.flac": "the song Music/B/5.flac"})

	there.renew("library-b")
	h.Script.Answer("revoke", "ask", "ack")
	approved := h.Script.Recorded("redeem, approved")
	code := h.Script.Hold(cloudcopy.PathRedeem, func(w http.ResponseWriter, r *http.Request) {
		answer := httptest.NewRecorder()
		approved(answer, r)
		cloudcopy.Raw(answer.Code, nil, strings.Replace(answer.Body.String(), cloudcopy.RecordedToken, there.token, 1))(w, r)
	})
	page := c.onThePage("way", func() { close(code.Go) }) // the owner approves it

	if now := there.files(); !maps.Equal(now, want) {
		t.Errorf("the library holds %v, want %v", now, want)
	}
	signIn := c.says("status", "", http.StatusOK, cloudcopy.StateSignedIn)
	plan := c.asks(http.MethodGet, "plan", "", http.StatusOK, cloudcopy.PlanReady)
	copied := c.asks(http.MethodGet, "copy", "", http.StatusOK, cloudcopy.CopyFinished)
	for step, words := range map[string][]string{
		"code": {cloudcopy.RecordedCode},
		"plan": {signIn["message"].(string), cloudcopy.RecordedLibrary, plan["message"].(string), "2 files, 46 B. Your library has room for them."},
		"end":  {copied["message"].(string), "Copied and compared at the time shown. 3 files, 62 B"},
	} {
		for _, word := range words {
			if !strings.Contains(page.Showed[step], word) {
				t.Errorf("at the step %q the page does not show %q but\n%s", step, word, page.Showed[step])
			}
		}
	}
}

// TestEverythingOnAPageFromBeforeALibraryFolder: the page was drawn while the bridge had one
// library folder, and it lists none. "Everything" is what the bridge has at the press, the
// folder that was added since too, and the page then shows both by name.
func TestEverythingOnAPageFromBeforeALibraryFolder(t *testing.T) {
	h := newCloud(t).home()
	c := consoleOf(t, h)
	h.Roots = append(h.Roots, h.At("Barn"))
	h.Songs("Music/1.flac", "Barn/2.flac") // the index as a scan leaves it with both of them
	page := c.onThePage("folder", func() {
		h.Scanner.SetRoots(h.Roots)
		h.Resolver.SetRoots(h.Roots)
	})
	folders := []string{"Music", "Barn"}
	if st := h.Holds(cloudcopy.Files{cloudcopy.GroupToSend: {"Music/1.flac", "Barn/2.flac"}}); st.Choice.Kind != cloudcopy.ChoiceSources || !slices.Equal(st.Choice.Names, folders) {
		t.Errorf("the plan is one of the %s %v, want the library folders %v", st.Choice.Kind, st.Choice.Names, folders)
	}
	if lists := strings.Contains(page.Showed["choice"], "Library folders"); lists || !strings.Contains(page.Showed["choice"], "Everything") {
		t.Errorf("before the press the page shows\n%s", page.Showed["choice"])
	}
	if !strings.Contains(page.Showed["plan"], "\nWhat was chosen:\nMusic\nBarn\n") {
		t.Errorf("after the press the page shows\n%s", page.Showed["plan"])
	}
}

// TestTwoWindowsOnOneBridge: what a window shows can have been cancelled in another since, and
// one begun there that stands just so. What is pressed in the first was meant for the one
// before: nothing comes of it, and the window says so and shows the other one. The next press
// is for that one.
func TestTwoWindowsOnOneBridge(t *testing.T) {
	there := newCloud(t)
	h := there.home()
	h.Songs("Music/1.flac")
	c := consoleOf(t, h)
	there.withholds("capacity", "chunk") // a plan stays in the making, and a copy at its first file
	rows := c.onThePage("windows", func() { there.withholds("chunk") }).Rows
	then := []string{cloudcopy.PlanCancelled, cloudcopy.CopyPaused, cloudcopy.CopyRunning, cloudcopy.CopyCancelled}
	if len(rows) != len(then) {
		t.Fatalf("%d presses, want %d: %+v", len(rows), len(then), rows)
	}
	for i, row := range rows {
		if row.After != row.Before {
			t.Errorf("%s: meant for the one before, and it makes %q of %q", row.Press, row.After, row.Before)
		}
		if !strings.Contains(row.Says, "Not done. The bridge says: ") {
			t.Errorf("%s: the page does not say that nothing was done:\n%s", row.Press, row.Says)
		}
		if _, name, _ := strings.Cut(row.Before, " "); row.Then != then[i]+" "+name {
			t.Errorf("%s: the next press makes %q of %q, want it %s", row.Press, row.Then, row.Before, then[i])
		}
	}
}
