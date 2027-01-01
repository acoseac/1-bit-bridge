package cloudcopy_test

import (
	"context"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
)

// TestABatchArrivesWhole: several files in one session and over one connection,
// in HTTP/2 as the two sides agree on it and in HTTP/1.1, each compared with
// what stands in the library afterwards (home.holds).
func TestABatchArrivesWhole(t *testing.T) {
	for name, proto := range map[string]int{"HTTP 1.1": 1, "HTTP 2": 2} {
		t.Run(name, func(t *testing.T) {
			a, l, h := pairOver(t, proto == 2)
			for name, size := range map[string]int{
				"Artist/Album/01 long.flac":  3*aChunk + 5,
				"Artist/Album/02 even.flac":  aChunk,
				"Artist/Album/03 more.flac":  aChunk + 1,
				"Artist/Album/04 less.flac":  aChunk - 1,
				"Artist/Album/05 empty.txt":  0,
				"Ärger & Söhne/06 one.dsf":   1,
				"Artist/Album/07 double.wav": 2 * aChunk,
			} {
				h.write(name, music(name, size))
			}
			batch := h.batch("Artist/Album/01 long.flac", "Artist/Album/02 even.flac", "Artist/Album/03 more.flac",
				"Artist/Album/04 less.flac", "Artist/Album/05 empty.txt", "Ärger & Söhne/06 one.dsf", "Artist/Album/07 double.wav")
			results := h.becomes("copied copied copied copied copied copied copied", batch)
			for i, r := range results {
				if r.Reason != "" || r.Err != nil {
					t.Errorf("%s is copied and has a reason: %+v", batch[i].Name, r)
				}
			}
			l.mu.Lock()
			for _, r := range l.asked {
				if r.proto != proto {
					t.Errorf("a %s went over HTTP/%d, want %d", r.what, r.proto, proto)
				}
			}
			if l.dialed != 1 {
				t.Errorf("the session took %d connections, want one", l.dialed)
			}
			l.mu.Unlock()
			// Each byte once, and nothing after the commit in which no file
			// failed: it ended the session.
			l.asks("create 01 long@0 01 long@1 01 long@2 01 long@3 02 even@0 03 more@0 03 more@1 04 less@0 06 one@0 07 double@0 07 double@1 commit")
			if left := a.sessions(); len(left) != 0 {
				t.Errorf("%d sessions are left", len(left))
			}
			if len(h.saves) != 4 {
				t.Errorf("the record was saved %d times, want 4", len(h.saves))
			}
		})
	}
}

// TestEveryOutcome has one file come to each of the outcomes in one session,
// and the others with it to theirs.
func TestEveryOutcome(t *testing.T) {
	a, l, h := pair(t)
	names := []string{
		"copied.flac", "received.flac", "there before.flac", "other bytes.flac", "changed.flac", "damaged.flac",
		"refused.exe", "failed.flac", "gone at home.flac", "unknown.flac", "a new word.flac", "empty.txt",
	}
	for _, name := range names {
		h.write(name, music(name, aChunk+9))
	}
	h.write("empty.txt", "")
	a.put("there before.flac", "another program's")
	batch := h.batch(names...)
	must(t, os.Remove(h.path("gone at home.flac")))

	// Every file has two chunks, sent in the batch's order.
	l.on("chunk", pass, pass, pass, pass, pass, pass, pass, pass, // copied, received, there before, other bytes
		pass, meanwhile(func() { should(t, rewrite(h.path("changed.flac"), time.Second)) }), // changed
		pass, spoiled, spoiled, // damaged, at its second chunk
		pass, pass, // failed
		pass, before(func() { // unknown
			if err := os.Remove(a.parts()["unknown.flac"]); err != nil {
				t.Error(err)
			}
		}))
	word := func(in map[string]any) {
		for _, f := range files(in) {
			switch f["path"] {
			case "received.flac":
				f["state"], f["reason"] = "received", "its folder is not on the disk yet"
			case "other bytes.flac":
				f["sha256"] = strings.Repeat("0", 64)
			case "failed.flac":
				f["state"], f["reason"] = "failed", "the disk is \x1b[31m\u202ered\n"
				delete(f, "sha256")
			case "a new word.flac":
				f["state"], f["reason"] = "stored-elsewhere", strings.Repeat("ü", 201)
			}
		}
	}
	l.on("commit", altered(word), altered(word), altered(word))
	results := h.becomes("copied received other other changed damaged refused failed unreadable unknown unknown copied", batch)
	for i, want := range map[int]string{
		1:  "its folder is not on the disk yet",
		2:  "is there already",
		6:  `".exe" is not an accepted file type`,
		7:  "the disk is [31mred",
		8:  syscall.ENOENT.Error(),
		10: strings.Repeat("ü", 200) + "…",
	} {
		if !strings.Contains(results[i].Reason, want) {
			t.Errorf("%s has the reason %q, want %q in it", names[i], results[i].Reason, want)
		}
	}
	if !os.IsNotExist(results[8].Err) {
		t.Errorf("the error of the opening is %v, want it as it was", results[8].Err)
	}
	if got := a.holds("there before.flac"); got != "another program's" {
		t.Errorf("what was in the library is %q now", got)
	}
}

// TestNothingToSendAsksNothing: a batch in which no file can be sent makes no
// session, and an empty one does not either.
func TestNothingToSendAsksNothing(t *testing.T) {
	_, l, h := pair(t)
	h.write("a.flac", "a")
	batch := append(h.batch("missing.flac", "a.flac", "a.flac"), cloudcopy.BatchFile{Name: "not \xff text.flac", Open: h.file("a.flac").Open})
	must(t, os.Remove(h.path("a.flac")))
	results := h.becomes("unreadable unreadable refused refused", batch)
	if results[2].Reason == "" || results[3].Reason == "" {
		t.Errorf("a refusal of this bridge's own has no reason: %+v", results)
	}
	h.becomes("", nil)
	l.asks("")
	if len(h.saves) != 0 {
		t.Errorf("there is a record of nothing: %+v", h.saves)
	}
}

// TestALibraryThatTakesNoneOfThem: a create in which every file is refused is
// answered with an error, which says nothing of the single files.
func TestALibraryThatTakesNoneOfThem(t *testing.T) {
	_, l, h := pair(t)
	h.write("a.exe", "a")
	h.write("b/../b.exe", "b")
	results := h.becomes("refused refused", h.batch("a.exe", "b.exe"))
	if results[0].Reason != "" {
		t.Errorf("the reason %q is nobody's", results[0].Reason)
	}
	l.asks("create")
	// The outcomes are on the disk, since no later answer repeats them; and
	// the next start has them from there.
	h.becomes("refused refused", h.batch("a.exe", "b.exe"))
	l.asks("")
}

// TestAStopIsTheCallers: a run whose context ends answers that, whatever it was
// doing, and the next one goes on.
func TestAStopIsTheCallers(t *testing.T) {
	_, l, h := pair(t)
	h.write("a.flac", music("a", 3*aChunk))
	batch := h.batch("a.flac")
	ctx, stop := context.WithCancel(context.Background())
	l.on("chunk", pass, meanwhile(stop))
	results, err := h.send(ctx, batch)
	if err != context.Canceled || outcomes(results) != "unknown" {
		t.Fatalf("a stopped run answers %v and %+v", err, results)
	}
	h.becomes("copied", batch)
	if got := strings.Join(sorted(l.sent()), " "); got != "a@0 a@1 a@2" || l.sent()["a@1"] != 1 {
		t.Errorf("the two runs sent %s, want each chunk once", l.requests())
	}

	// One that comes when all is done changes nothing.
	h.write("b.flac", "b")
	ctx, stop = context.WithCancel(context.Background())
	h.record, h.at = nil, nth("saved", 4, stop)
	if results, err := h.send(ctx, h.batch("b.flac")); ctx.Err() == nil || err != nil || outcomes(results) != "copied" {
		t.Errorf("a run that was done answers %v and %+v", err, results)
	}
}
