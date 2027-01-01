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
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
)

// TestThePageOnARunningBridge presses the console's own page the whole way, where every
// answer is that of a running bridge: signed out and in again by a code that somebody
// approves, a plan, its copy, and the end. What the page makes of each single answer is in
// the tests beside it (internal/admin); here it is that the page and the bridge mean the
// same by each of them, and that the music is there at the end.
func TestThePageOnARunningBridge(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("node is not installed under CI, where this test never skips")
		}
		t.Skip("node is not installed: this test runs the console's own page")
	}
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
	owner := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { close(code.Go) }))
	t.Cleanup(owner.Close)

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, node, "testdata/cloud_page_live.mjs", c.url, owner.URL).Output()
	var said *exec.ExitError
	if errors.As(err, &said) {
		t.Fatalf("the page: %v\n%s", err, said.Stderr)
	}
	var page struct {
		Showed map[string]string
		Faults []string
	}
	if err != nil || json.Unmarshal(out, &page) != nil || len(page.Faults) > 0 {
		t.Fatalf("the page: %v, %q\n%s", err, page.Faults, out)
	}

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
