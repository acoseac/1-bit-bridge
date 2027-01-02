package main

// The slow store of the trial: a library that has received the songs and is not
// sure yet that its storage has them for good.

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// trialSlowStore has Library wait for the word of its storage, which here the
// trial gives. Until then Home calls nothing copied, and it does not after both
// bridges were killed either. Songs that the word leaves out, or has with another
// size, go on waiting.
func trialSlowStore(t *testing.T, program string) {
	r := newTrialRig(t, program, trialOptions{upload: "  stagingDir: '{dir}/staging'\n  receiverProofFile: '{dir}/proof.json'\n"})
	if err := os.Mkdir(filepath.Join(r.library.dir, "staging"), 0o755); err != nil {
		t.Fatal(err)
	}
	songs := r.album(r.home.roots[0], "Ada/First", 10, 50<<10, 1)
	usual := r.usual("libraryName: Home\n")
	r.start()
	r.signIn()
	before := r.before()
	began := time.Now()
	r.startCopy(r.makePlan())

	// counts is what the copy came to so far. Nothing in it is ever copied before
	// it may be.
	counts := func(mayBe int64) map[string]int64 {
		t.Helper()
		c := r.copy()
		got := trialCounts(c.Outcomes)
		if got["copied"] > mayBe || c.State == "finished" && got["received"] > 0 {
			t.Fatalf("the copy is %s with %v, and the storage has %d of the songs for good", c.State, got, mayBe)
		}
		return got
	}
	// asks waits until Home has asked n times more what became of the songs.
	asks := func(n int, mayBe int64) {
		t.Helper()
		from := len(r.line.asked("check"))
		r.untilWithin(20*time.Minute, "Home asks again what became of the songs", func() bool {
			counts(mayBe)
			return len(r.line.asked("check")) >= from+n
		})
	}
	r.until("Library has received everything", func() bool { return counts(0)["received"] == 10 })
	asks(2, 0)
	r.judged(r.result(before))
	c := r.copy()
	t.Logf("after %v: %s %s %v: %s %s", time.Since(began).Round(time.Second), c.State, c.Reason, trialCounts(c.Outcomes), c.Message, c.Next)
	if c.State != "waiting" || c.Reason != "library-storing" || c.Message == "" || c.Next == "" {
		t.Errorf("while the storage is slow, the copy is %s %s: %s %s", c.State, c.Reason, c.Message, c.Next)
	}

	r.home.kill()
	r.library.kill()
	r.start()
	started := time.Now()
	r.until("the copy goes on after both were killed", func() bool { return counts(0)["received"] == 10 && r.copy().State == "waiting" })
	asks(1, 0)
	r.judged(r.result(before))

	// The storage's word counts from two minutes after Library's start on.
	type stored struct {
		Path     string    `json:"path"`
		Size     int64     `json:"size"`
		StoredAt time.Time `json:"storedAt"`
	}
	word := func(but func(i int, f *stored) bool) {
		t.Helper()
		var files []stored
		for rel, f := range trialReadAll(t, r.library.roots)[0] {
			if one := (stored{rel, f.size, time.Now()}); f.kind == 0 && but(len(files), &one) {
				files = append(files, one)
			}
		}
		raw, err := json.Marshal(map[string]any{"schemaVersion": 1, "listedAt": time.Now(), "files": files})
		to := filepath.Join(r.library.dir, "proof.json")
		if err := errors.Join(err, os.WriteFile(to+".new", raw, 0o644), os.Rename(to+".new", to)); err != nil {
			t.Fatal(err)
		}
	}
	r.untilWithin(10*time.Minute, "a word of the storage counts", func() bool { counts(0); return time.Since(started) > 2*time.Minute+5*time.Second })
	word(func(i int, f *stored) bool {
		if i == 0 {
			f.Size++
		}
		return i < 9 // one of them with another size, and one song not at all
	})
	r.untilWithin(20*time.Minute, "Home compares what the storage has", func() bool { return counts(8)["copied"] == 8 })
	t.Logf("after %v: %v", time.Since(began).Round(time.Second), trialCounts(r.copy().Outcomes))
	r.judged(r.result(before))
	asks(1, 8)
	word(func(int, *stored) bool { return true })
	r.untilWithin(20*time.Minute, "the rest too", func() bool { return counts(10)["copied"] == 10 })
	if got := trialCounts(r.ends(trialWait, "finished").Outcomes); got["copied"] != 10 || len(got) != 1 {
		t.Errorf("the copy came to %v", got)
	}
	r.judged(r.result(before))
	r.lists(songs)
	t.Logf("after %v: all is copied, and Home asked %d times in all", time.Since(began).Round(time.Second), len(r.line.asked("check")))
	for _, a := range r.line.asked("") {
		if a.status >= http.StatusInternalServerError {
			t.Errorf("Library answered %d to a %s", a.status, a.Class)
		}
	}
	r.words(usual)
	r.over()
}
