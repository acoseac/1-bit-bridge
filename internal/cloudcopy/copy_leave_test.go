package cloudcopy_test

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
	"github.com/acoseac/1-bit-bridge/internal/upload"
)

// The session that a cancelled copy leaves at the library. Its record goes off the disk first,
// and its end is asked for after that, once. Each step is noted where it happens, so that one
// that does not come is known by its name. The library's sessions are looked at only while none
// of these steps is under way: such a look reads their files, and on Windows the library cannot
// remove a file that somebody reads.

// lastWord notes the steps of a copy from a cancel on: each of the bridge's, with what the disk
// has then, and what the library is asked and answers.
type lastWord struct {
	s     *scene
	id    string // the session that the copy had
	mu    sync.Mutex
	notes []string
}

// theSteps are all of them, in the order in which they come.
var theSteps = []string{
	"asked: running, that session", // the chunk that the cancel cut off
	"write: running, that session",
	"written: cancelled, that session",
	"write: cancelled, that session",
	"written: cancelled, no session",
	"ask: cancelled, no session",
	"the library is asked to end that session",
	"the library answers 204",
	"asked: cancelled, no session",
}

// lastWordOf begins to note, for a copy that is sending. The wire does with the question for the
// session's end what carries says.
func lastWordOf(s *scene, carries http.HandlerFunc) *lastWord {
	s.t.Helper()
	open := s.sessions()
	if len(open) != 1 {
		s.t.Fatalf("the copy has %d sessions", len(open))
	}
	w := &lastWord{s: s, id: open[0].ID}
	s.home.On(w.step)
	s.on(func(out http.ResponseWriter, r *http.Request, library http.Handler) {
		if asking(r) != "delete" {
			w.note("the library is asked for " + asking(r))
			library.ServeHTTP(out, r)
			return
		}
		w.note("the library is asked to end " + w.name(path.Base(r.URL.Path)))
		seen, by := httptest.NewRecorder(), http.HandlerFunc(library.ServeHTTP)
		if carries != nil {
			by = carries
		}
		by(seen, r)
		w.note(fmt.Sprintf("the library answers %d", seen.Code))
		maps.Copy(out.Header(), seen.Header())
		out.WriteHeader(seen.Code)
		_, _ = out.Write(seen.Body.Bytes())
	})
	return w
}

func (w *lastWord) note(what string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.notes = append(w.notes, what)
}

// name is what the notes call the session with this id.
func (w *lastWord) name(id string) string {
	switch id {
	case "":
		return "no session"
	case w.id:
		return "that session"
	}
	return "the session " + id
}

// step notes a step of the bridge's, on the goroutine that copies.
func (w *lastWord) step(step string) {
	d, err := w.s.home.Kept()
	should(w.s.t, err)
	w.note(fmt.Sprintf("%s: %s, %s", step, d.State, w.name(d.Session)))
}

// are requires that these are the steps so far.
func (w *lastWord) are(want ...string) {
	w.s.t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	if !slices.Equal(w.notes, want) {
		w.s.t.Errorf("the steps are\n%q\nwant\n%q", w.notes, want)
	}
}

// holds has the bridge wait before the write that takes the record off the disk: here is closed
// once it has come there, and goOn lets it write.
func (w *lastWord) holds() (here <-chan struct{}, goOn func()) {
	there, free, writes := make(chan struct{}), make(chan struct{}), 0
	goOn = sync.OnceFunc(func() { close(free) })
	w.s.t.Cleanup(goOn)
	w.s.home.On(func(step string) {
		w.step(step)
		if step != cloudcopy.StepWrite {
			return
		}
		if writes++; writes == 2 { // the first is the cancel
			close(there)
			<-free
		}
	})
	return there, goOn
}

// cancels presses, and waits until the disk has the cancel.
func cancels(t *testing.T, h *cloudcopy.Home) {
	t.Helper()
	press(t, func() error { return h.Cancel(t.Context()) })
}

// stuck has the library fail to remove its session called id until it is freed: on Windows one
// of its files is open, as a program that reads it has it, and elsewhere its folder takes no
// change.
func (s *scene) stuck(id string) (free func()) {
	s.t.Helper()
	dir := filepath.Join(s.root, upload.StagingDirName, id)
	if runtime.GOOS == "windows" {
		open, err := os.Open(filepath.Join(dir, "manifest.json"))
		must(s.t, err)
		free = sync.OnceFunc(func() { should(s.t, open.Close()) })
	} else {
		if os.Geteuid() == 0 {
			s.t.Skip("root may change every folder")
		}
		must(s.t, os.Chmod(dir, 0o500))
		free = sync.OnceFunc(func() { should(s.t, os.Chmod(dir, 0o700)) })
	}
	s.t.Cleanup(free)
	return free
}

// TestEachStepOfTheLastWord: once the disk has the cancel, the write that takes the session's
// record off it, the question for the session's end and the library's answer come one after the
// other, each once. Held before that write, the disk still names the session, the library has it
// and is asked nothing, and whoever pressed has the answer already.
func TestEachStepOfTheLastWord(t *testing.T) {
	t.Parallel()
	s, h := sending(t)
	w := lastWordOf(s, nil)
	here, goOn := w.holds()
	cancels(t, h)
	cloudcopy.Within(t, here, "the write that takes the record off the disk")
	w.are(theSteps[:4]...)
	if d := disk(t, h); d.State != cloudcopy.CopyCancelled || d.Session != w.id {
		t.Errorf("before the record goes the disk has the copy as %q with the session %q, want the session %q", d.State, d.Session, w.id)
	}
	s.unasked()
	s.open(1)

	goOn()
	h.Leaves()
	w.are(theSteps...)
	s.open(0)
	h.Stop()
	s.was()
	h.Again()
	h.Idles()
	s.unasked()
}

// TestWhatKeepsACancelledSession at the library: a disk that does not let the record go, a
// sign-out before it is gone, a bridge that dies between that and the question, a question that is
// lost, and a library that cannot remove the session. Where the record is still there, the next
// start asks for the end. Everywhere else nobody asks a second time, also once the library could
// do it, and the library ends the session itself, at its age.
func TestWhatKeepsACancelledSession(t *testing.T) {
	for name, c := range map[string]struct {
		cancels func(t *testing.T, s *scene, h *cloudcopy.Home) *lastWord
		steps   []string // what has come then
		again   bool     // the next start asks for the end
	}{
		"the disk does not let the record go": {func(t *testing.T, s *scene, h *cloudcopy.Home) *lastWord {
			w, writes := lastWordOf(s, nil), 0
			h.Fails(func() error {
				if writes++; writes == 2 {
					return errFull
				}
				return nil
			})
			cancels(t, h)
			h.Idles()
			return w
		}, theSteps[:4], true},
		"a sign-out before that": {func(t *testing.T, s *scene, h *cloudcopy.Home) *lastWord {
			w := lastWordOf(s, nil)
			here, goOn := w.holds()
			cancels(t, h)
			cloudcopy.Within(t, here, "the write that takes the record off the disk")
			h.Script.Answer("revoke")
			press(t, func() error { _, err := h.Job.SignOut(t.Context(), cloudcopy.Console(), false); return err })
			goOn()
			h.Rests()
			h.Idles()
			return w
		}, theSteps[:4], false},
		"the bridge dies before it asks": {func(t *testing.T, s *scene, h *cloudcopy.Home) *lastWord {
			w, writes := lastWordOf(s, nil), 0
			died := h.DiesOnce(func(step string) bool {
				w.step(step)
				if step == cloudcopy.StepWrite {
					writes++
				}
				return writes == 2 && step == cloudcopy.StepAsk
			})
			cancels(t, h)
			cloudcopy.Within(t, died, "the end of the bridge")
			return w
		}, theSteps[:6], false},
		"the question is lost": {func(t *testing.T, s *scene, h *cloudcopy.Home) *lastWord {
			w := lastWordOf(s, cloudcopy.Lost)
			cancels(t, h)
			h.Leaves()
			return w
		}, slices.Concat(theSteps[:7], theSteps[8:]), false},
		"the library cannot remove it": {func(t *testing.T, s *scene, h *cloudcopy.Home) *lastWord {
			w := lastWordOf(s, nil)
			free := s.stuck(w.id)
			cancels(t, h)
			h.Leaves()
			free()
			return w
		}, slices.Concat(theSteps[:7], []string{"the library answers 500"}, theSteps[8:]), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, h := sending(t)
			w := c.cancels(t, s, h)
			w.are(c.steps...)
			s.open(1)
			h.Stop()
			h.Fails(nil)
			s.was()
			if _, err := os.Stat(filepath.Join(h.Dir, cloudcopy.PlanFileName)); errors.Is(err, os.ErrNotExist) {
				return // the sign-out has taken the copy along
			}
			h.Again()
			if c.again {
				s.ended()
				s.open(0)
				return
			}
			h.Idles()
			s.unasked()
			s.open(1)
		})
	}
}
