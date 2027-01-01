package cloudcopy_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// What a plan makes of the library's answers. Whoever reads that a file is there
// may think it safe, so no doubt about an answer puts one there.

// unreadable has the wire answer a check as a library does that cannot read the
// folder of one of its files, which bad tells: for all of them, naming none.
func (c *cloud) unreadable(bad func(path string) bool, headers ...string) {
	c.on(func(w http.ResponseWriter, r *http.Request, library http.Handler) {
		if path.Base(r.URL.Path) == "check" {
			data, _ := io.ReadAll(r.Body)
			var body struct{ Files []asked }
			_ = json.Unmarshal(data, &body)
			if slices.ContainsFunc(body.Files, func(f asked) bool { return bad(f.Path) }) {
				refusal(http.StatusServiceUnavailable, "library_unreadable", headers...)(w, r)
				return
			}
			r.Body = io.NopCloser(strings.NewReader(string(data)))
		}
		library.ServeHTTP(w, r)
	})
}

// moreThanOneAsking puts a folder of so many songs into the library folder that
// the library is asked about them in two parts.
func moreThanOneAsking(h *cloudcopy.Home) {
	for n := range 1001 {
		h.Put(fmt.Sprintf("Music/A/%04d.flac", n), "a song")
	}
}

// TestEachWordOfTheLibraryHasItsGroup: what a receipt says is that a file is
// there, and that nothing compared the two, never that it is copied; and a word
// that this release does not know says nothing.
func TestEachWordOfTheLibraryHasItsGroup(t *testing.T) {
	c := newCloud(t)
	h := c.home()
	words := map[string]string{"1": "absent", "2": "stored", "3": "received", "4": "present", "5": "conflict", "6": "refused", "7": "copied", "8": ""}
	for name := range words {
		h.Put("Music/"+name+".flac", "a song")
	}
	c.says(func(path string) string { return words[strings.TrimSuffix(path, ".flac")] })
	h.Plan("Music")
	st := h.Holds(cloudcopy.Files{
		cloudcopy.GroupToSend:    {"Music/1.flac"},
		cloudcopy.GroupThere:     {"Music/2.flac", "Music/3.flac"},
		cloudcopy.GroupSameSize:  {"Music/4.flac"},
		cloudcopy.GroupOther:     {"Music/5.flac"},
		cloudcopy.GroupName:      {"Music/6.flac"},
		cloudcopy.GroupNotLooked: {"Music/7.flac", "Music/8.flac"},
	})
	for _, g := range st.Groups {
		if strings.Contains(g.Message, "copied") || g.Group == cloudcopy.GroupThere && !strings.Contains(g.Message, "not compared yet") {
			t.Errorf("%s is called %q", g.Group, g.Message)
		}
	}
}

// TestAnAnswerForOtherFilesIsNone: an answer whose files are not the ones that
// were asked about, each in its place, stops the plan. A guess would call a file
// there that is not.
func TestAnAnswerForOtherFilesIsNone(t *testing.T) {
	c := newCloud(t)
	h := c.home()
	h.Songs("Music/1.flac", "Music/2.flac", "Music/3.flac")
	h.Plan("Music")
	h.Ready()
	for name, change := range map[string]func([]answered) []answered{
		"the last is missing":       func(f []answered) []answered { return f[:2] },
		"the first is missing":      func(f []answered) []answered { return f[1:] },
		"none is there":             func([]answered) []answered { return nil },
		"one more is there":         func(f []answered) []answered { return append(f, answered{Path: "4.flac", State: "stored"}) },
		"one is there twice":        func(f []answered) []answered { return append(f, f[2]) },
		"two are exchanged":         func(f []answered) []answered { return []answered{f[1], f[0], f[2]} },
		"one is of another path":    func(f []answered) []answered { f[1].Path = "./2.flac"; return f },
		"one has no path":           func(f []answered) []answered { f[1].Path = ""; return f },
		"one is in another's place": func(f []answered) []answered { f[1] = f[0]; return f },
	} {
		c.changes(change)
		c.was()
		h.Plan("Music")
		st := h.Stopped("library-bad-answer", "")
		stays(t, h, st, 3)
		if was := c.was(); !slices.Equal(was, []string{"capacity", "check"}) {
			t.Errorf("%s: the library is asked %v", name, was)
		}
	}
	for what, bodies := range map[string][]string{
		"check": {``, `[]`, `{"files":{}}`, `{"files":[`, `{"files":[]}` + strings.Repeat(" ", 8<<20)},
		"capacity": {``, `null`, `{}`, `{"availableBytes":5}`, `{"availableBytes":-1,"maxFileBytes":5}`, `{"availableBytes":"5","maxFileBytes":5}`,
			`{"availableBytes":9223372036854775808,"maxFileBytes":5}`, `{"availableBytes":5,"maxFileBytes":-5}`},
	} {
		for _, body := range bodies {
			c.answers(what, wrote(http.StatusOK, body))
			h.Plan("Music")
			st := h.Stopped("library-bad-answer", "")
			stays(t, h, st, 3)
		}
	}
}

// TestTheRoom: the bytes to send against what the library has now, once every
// file is counted. It lacks as many bytes as it lacks, and one that does not say
// how much room it has is not called full, nor empty.
func TestTheRoom(t *testing.T) {
	c := newCloud(t)
	h := c.home()
	h.Put("Music/1.flac", "0123456789")
	h.Put("Music/2.flac", "01234")
	h.Put("Music/there.flac", "is no part of the sum")
	c.has("there.flac", "is no part of the sum")
	h.Put("Music/large.flac", strings.Repeat("x", 1<<20+1))
	for _, r := range []struct {
		free, short int64 // -1 for a library that does not say
		says        string
	}{
		{15, 0, "It fits."},
		{16, 0, "It fits."},
		{14, 1, "not enough room"},
		{0, 15, "not enough room"},
		{-1, 0, "does not say"},
	} {
		c.free.Store(r.free)
		h.Plan("Music")
		st, _ := h.Ready()
		if st.Room.NeededBytes != 15 || !strings.Contains(st.Room.Message, r.says) ||
			(st.Room.ShortBytes == nil) != (r.short == 0) || r.short != 0 && *st.Room.ShortBytes != r.short ||
			(st.Room.AvailableBytes == nil) != (r.free < 0) || r.free >= 0 && *st.Room.AvailableBytes != r.free {
			t.Errorf("with %d bytes free the plan says %+v", r.free, st.Room)
		}
	}
	c.answers("capacity", nil, wrote(http.StatusOK, `{"availableBytes":3,"maxFileBytes":1048576}`))
	h.Plan("Music")
	if st, _ := h.Ready(); *st.Room.AvailableBytes != 3 || *st.Room.ShortBytes != 12 {
		t.Errorf("the library's last word is 3 bytes, and the plan says %+v", st.Room)
	}
}

// TestARefusalInTheMiddleOfAPlan stops it with its reason, once and not asked
// again, with the plan before still there and the sign-in as it was.
func TestARefusalInTheMiddleOfAPlan(t *testing.T) {
	c := newCloud(t)
	h := c.home()
	moreThanOneAsking(h)
	h.Plan("Music")
	h.Ready()
	c.was()
	for _, r := range []struct {
		answer http.HandlerFunc
		reason string
	}{
		{refusal(http.StatusNotFound, "not_found"), "library-takes-none"},
		{refusal(http.StatusConflict, "root_not_mounted"), "library-away"},
		{refusal(http.StatusConflict, "another"), "library-bad-answer"},
		{refusal(http.StatusBadRequest, "bad_request"), "library-bad-answer"},
		{refusal(http.StatusRequestEntityTooLarge, "too_large"), "library-bad-answer"},
		{refusal(http.StatusUnauthorized, "cert_required"), "library-bad-answer"}, // no word on the permission
		{wrote(http.StatusUnauthorized, "no JSON"), "library-bad-answer"},
		{wrote(http.StatusCreated, `{"files":[]}`), "library-bad-answer"},
		{wrote(http.StatusNoContent, ""), "library-bad-answer"},
	} {
		c.answers("check", nil, r.answer)
		h.Plan("Music")
		stays(t, h, h.Stopped(r.reason, ""), 200)
		if was := c.was(); !slices.Equal(was, []string{"capacity", "check", "check"}) {
			t.Errorf("for %s the library is asked %v", r.reason, was)
		}
	}
	h.Is(cloudcopy.StateSignedIn, "")

	away, checks := func([]string) error { return manifest.ErrRootNotMounted }, atomic.Int32{}
	c.on(func(w http.ResponseWriter, r *http.Request, library http.Handler) {
		if path.Base(r.URL.Path) == "check" && checks.Add(1) == 2 {
			c.looks.Store(&away)
		}
		library.ServeHTTP(w, r)
	})
	h.Plan("Music")
	stays(t, h, h.Stopped("library-away", ""), 200)
}

// TestWhatPassesByItselfIsWaitedOut, for as long as the library asks for within
// the sign-in's bounds, and the plan goes on where it was. An answer without the
// header of every bridge's passes too, whatever it says: it is somebody else's.
func TestWhatPassesByItselfIsWaitedOut(t *testing.T) {
	c := newCloud(t)
	h := c.home()
	moreThanOneAsking(h)
	theirs := func(status int, body string) http.HandlerFunc {
		return cloudcopy.Raw(status, map[string]string{"Content-Type": "application/json"}, body)
	}
	for _, r := range []struct {
		answer http.HandlerFunc
		wait   time.Duration
	}{
		{refusal(http.StatusTooManyRequests, "rate_limited", "Retry-After", "7"), 7 * time.Second},
		{refusal(http.StatusTooManyRequests, "rate_limited"), time.Minute},
		{refusal(http.StatusTooManyRequests, "rate_limited", "Retry-After", "1"), 5 * time.Second},
		{refusal(http.StatusServiceUnavailable, "storage_unavailable", "Retry-After", "86400"), 5 * time.Minute},
		{refusal(http.StatusServiceUnavailable, "shutting_down"), 5 * time.Second},
		{refusal(http.StatusInternalServerError, "internal"), 5 * time.Second},
		{cloudcopy.Raw(http.StatusBadGateway, nil, "<html>"), 5 * time.Second},
		{cloudcopy.Lost, 5 * time.Second},
		{theirs(http.StatusUnauthorized, `{"error":"unauthorized"}`), 5 * time.Second},
		{theirs(http.StatusNotFound, `{"error":"not_found"}`), 5 * time.Second},
		{theirs(http.StatusConflict, `{"error":"root_not_mounted"}`), 5 * time.Second},
		{theirs(http.StatusOK, `{"availableBytes":0,"maxFileBytes":1}`), 5 * time.Second},
		{theirs(http.StatusOK, `{"files":[]}`), 5 * time.Second},
		{theirs(http.StatusFound, ""), 5 * time.Second},
	} {
		c.answers("check", nil, r.answer, nil)
		h.Plan("Music")
		h.Waits(r.wait)
		if st := h.Status(); st.State != cloudcopy.PlanMaking || st.Progress.Files != 1001 || st.Progress.Asked != 1000 || !strings.Contains(st.Progress.Message, "1001") {
			t.Errorf("while it waits the plan says %+v", st.Progress)
		}
		h.Pass(r.wait)
		if _, files := h.Ready(); len(files[cloudcopy.GroupToSend]) != 1001 {
			t.Errorf("%d files are to be sent after a wait of %v, want all", len(files[cloudcopy.GroupToSend]), r.wait)
		}
		c.answers("capacity", r.answer, nil)
		h.Plan("Music")
		h.Waits(r.wait)
		h.Pass(r.wait)
		if _, files := h.Ready(); len(files[cloudcopy.GroupToSend]) != 1001 {
			t.Errorf("%d files are to be sent after the room was asked for again, want all", len(files[cloudcopy.GroupToSend]))
		}
	}
	h.Is(cloudcopy.StateSignedIn, "")
}

// TestAStateWithoutTheBridgesHeader: an answer that fits what was asked, and calls
// the file there, is not the library's all the same.
func TestAStateWithoutTheBridgesHeader(t *testing.T) {
	c := newCloud(t)
	h := c.home()
	h.Songs("Music/1.flac")
	c.answers("check", cloudcopy.Raw(http.StatusOK, nil, `{"files":[{"path":"1.flac","size":19,"state":"stored"}]}`), nil)
	h.Plan("Music")
	h.Waits(5 * time.Second)
	h.Pass(5 * time.Second)
	h.Holds(cloudcopy.Files{cloudcopy.GroupToSend: {"Music/1.flac"}})
}

// TestALibraryThatDoesNotComeBack stops the plan after some tries, with waits
// that grow, and the reason of the last.
func TestALibraryThatDoesNotComeBack(t *testing.T) {
	c := newCloud(t)
	untrusted := func(by *http.Transport) {
		roots := by.TLSClientConfig.RootCAs
		c.reach(by)
		by.TLSClientConfig.RootCAs = roots
	}
	for reason, r := range map[string]struct {
		answer http.HandlerFunc
		reach  func(*http.Transport)
	}{
		"busy":               {refusal(http.StatusServiceUnavailable, "upload_tokens_unreadable"), c.reach},
		"failing":            {refusal(http.StatusInternalServerError, "internal"), c.reach},
		"library-unreadable": {refusal(http.StatusServiceUnavailable, "library_unreadable"), c.reach},
		"unreachable":        {cloudcopy.Lost, c.reach},
		"certificate":        {nil, untrusted},
	} {
		t.Run(reason, func(t *testing.T) {
			h := cloudcopy.NewHome(t, cloudcopy.Setup{Token: c.token, Reach: r.reach})
			h.Songs("Music/1.flac")
			c.was()
			c.answers("capacity", r.answer)
			h.Plan("Music")
			for wait, n := 5*time.Second, 1; n < 8; wait, n = wait*3/2, n+1 {
				h.Waits(wait)
				h.Pass(wait)
			}
			h.Stopped(reason, "")
			if was := len(c.was()); was != 8 && reason != "certificate" || was != 0 && reason == "certificate" {
				t.Errorf("the library is asked %d times", was)
			}
		})
	}
}

// TestA401EndsTheSignIn: the library's word that the permission is over, in the
// middle of a plan. The token is used no more, the account service confirms the
// end, and the plan before goes with the sign-in it was made for.
func TestA401EndsTheSignIn(t *testing.T) {
	c := newCloud(t)
	h := c.home()
	moreThanOneAsking(h)
	h.Plan("Music")
	h.Ready()
	c.was()
	ends := h.Script.Hold(cloudcopy.PathRevoke, h.Script.Recorded("revoke"))
	c.answers("check", nil, refusal(http.StatusUnauthorized, "unauthorized"))
	h.Plan("Music")
	cloudcopy.Within(t, ends.Here, "the revoke")
	if st := h.Stopped("over", ""); st.Before != nil {
		t.Errorf("the plan of a sign-in that is over is still shown: %+v", st.Before)
	}
	h.Is(cloudcopy.StateEnding, "over")
	if _, ok := h.Job.Library(); ok {
		t.Error("the token is still given out")
	}
	if err := h.Job.MayPlan(cloudcopy.Console()); !errors.Is(err, cloudcopy.ErrNotSignedIn) {
		t.Errorf("another plan is answered %v", err)
	}
	close(ends.Go)
	h.Rests()
	h.Asks("revoke")
	h.Is(cloudcopy.StateSignedOut, "over")
	if was := c.was(); !slices.Equal(was, []string{"capacity", "check", "check"}) {
		t.Errorf("the library is asked %v", was)
	}
	for by := time.Now().Add(30 * time.Second); ; time.Sleep(time.Millisecond) {
		if _, err := os.Lstat(filepath.Join(h.Dir, cloudcopy.PlanFileName)); errors.Is(err, os.ErrNotExist) {
			break
		} else if time.Now().After(by) {
			t.Fatalf("the plan is still on the disk (%v)", err)
		}
	}
	h.Stopped("over", "")
}

// TestAFolderTheLibraryCannotRead fails the asking for every file with it. They
// are asked about in halves then, so that the plan names the files of that
// folder alone, whatever else was asked with them.
func TestAFolderTheLibraryCannotRead(t *testing.T) {
	c := newCloud(t)
	h := c.home()
	moreThanOneAsking(h)
	h.Put("Music/A/0500 x/1.flac", "a song")
	h.Put("Music/A/0500 x/2.flac", "a song")
	h.Put("Music/A/0500 x/3.flac", "a song")
	bad := []string{"Music/A/0500 x/1.flac", "Music/A/0500 x/2.flac", "Music/A/0500 x/3.flac"}
	c.unreadable(func(path string) bool { return strings.HasPrefix(path, "A/0500 x/") })
	h.Plan("Music")
	_, files := h.Ready()
	if !slices.Equal(files[cloudcopy.GroupNotLooked], bad) || len(files[cloudcopy.GroupToSend]) != 1001 {
		t.Errorf("the library could not look at %v, and %d files are to be sent", files[cloudcopy.GroupNotLooked], len(files[cloudcopy.GroupToSend]))
	}
	if extra := len(c.checks()) - 2; extra <= 0 || extra > 100 {
		t.Errorf("that took %d requests more", extra)
	}

	h.Remove("Music/A")
	h.Put("Music/B/1.flac", "a song")
	c.unreadable(func(string) bool { return true }, "Retry-After", "9")
	h.Plan("Music")
	h.Waits(9 * time.Second)
	h.Pass(9 * time.Second)
	h.Holds(cloudcopy.Files{cloudcopy.GroupNotLooked: {"Music/B/1.flac"}})
}

// TestAFolderTheReceiverCannotRead is the same with the receiver's own answer.
func TestAFolderTheReceiverCannotRead(t *testing.T) {
	needsModes(t)
	c := newCloud(t)
	c.has("B/x.flac", "a song")
	bad := filepath.Join(c.root, "B")
	if err := os.Chmod(bad, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(bad, 0o755) })
	h := c.home()
	h.Songs("Music/A/1.flac", "Music/B/2.flac", "Music/B/x.flac", "Music/C/3.flac")
	h.Plan("Music")
	h.Holds(cloudcopy.Files{
		cloudcopy.GroupToSend:    {"Music/A/1.flac", "Music/C/3.flac"},
		cloudcopy.GroupNotLooked: {"Music/B/2.flac", "Music/B/x.flac"},
	})
}

// TestALibraryThatCannotReadItself is found out within a hundred requests more.
func TestALibraryThatCannotReadItself(t *testing.T) {
	c := newCloud(t)
	h := c.home()
	moreThanOneAsking(h)
	h.Plan("Music")
	h.Ready()
	c.was()
	c.unreadable(func(string) bool { return true })
	h.Plan("Music")
	stays(t, h, h.Stopped("library-unreadable", ""), 200)
	if n := len(c.checks()); n > 101 || n < 50 {
		t.Errorf("the library is asked %d times", n)
	}
}

// TestNoRedirectTakesTheToken anywhere, to another host or to another place on
// the library's own.
func TestNoRedirectTakesTheToken(t *testing.T) {
	c := newCloud(t)
	other := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("another host is asked for %s, with %q", r.URL, r.Header.Get("Authorization"))
	}))
	defer other.Close()
	h := cloudcopy.NewHome(t, cloudcopy.Setup{Token: c.token, Reach: func(by *http.Transport) {
		c.reach(by)
		by.TLSClientConfig.RootCAs.AddCert(other.Certificate())
	}})
	h.Songs("Music/1.flac")
	for _, to := range []string{other.URL + "/v1/uploads/capacity", cloudcopy.RecordedURL + "/v1/uploads/elsewhere"} {
		for _, status := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect} {
			c.answers("capacity", cloudcopy.Raw(status, map[string]string{"Location": to}, ""), wrote(status, "", "Location", to))
			h.Plan("Music")
			h.Waits(5 * time.Second) // after a proxy's, and the bridge's own is an answer it never gives
			h.Pass(5 * time.Second)
			h.Stopped("library-bad-answer", "")
			if was := c.was(); !slices.Equal(was, []string{"capacity", "capacity"}) {
				t.Errorf("after a %d to %s the library is asked %v", status, to, was)
			}
		}
	}
}
