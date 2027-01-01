package cloudcopy_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// The copies that this package makes of a plan, before the owner's library as the
// receiver of another bridge is it, and without the console (copy_console_test.go).

// passing has every wait of h pass at once, and answers what they came to.
func passing(h *cloudcopy.Home) (waited func() time.Duration) {
	start := h.Hands.Now()
	h.Hands.Free(func(time.Duration) {})
	return func() time.Duration { return h.Hands.Now().Sub(start) }
}

// TestACopyOfAPlan: the first whole way, from the press on the plan that was looked at
// to the word for every file of it. The library then has exactly what was to be sent
// beside what it had, byte for byte, a file larger than a batch and a correction file
// with its song among it, and nothing at home has changed.
func TestACopyOfAPlan(t *testing.T) {
	c := newCloud(t)
	c.got("Other/One/same.flac", "sent by a bridge")
	c.got("Other/One/differs.flac", "sent by a bridge")
	c.has("Other/One/size.flac", "of the same size")
	c.has("Other/One/another.flac", "another file altogether")
	h := c.home("Music", "More")
	h.Put("More/Other/One/same.flac", "sent by a bridge")
	h.Put("More/Other/One/differs.flac", "of an equal size")
	h.Put("More/Other/One/size.flac", "of an equal size")
	h.Put("More/Other/One/another.flac", "shorter")
	send := map[string]string{
		"Band/Album/01.flac":   music("01", aChunk+1),
		"Band/Album/02.flac":   music("02", aChunk),
		"Band/Album/03.flac":   "a short song",
		"Band/Album/cover.jpg": "a picture",
		"Band/Long/long.flac":  music("long", 4*aChunk+5),
		"Band/Pack/song.wv":    "a song",
		"Band/Pack/song.wvc":   "what makes it lossless",
	}
	var copied []string
	for _, name := range slices.Sorted(maps.Keys(send)) {
		h.Put("Music/"+name, send[name])
		copied = append(copied, "Music/"+name)
	}
	copied = append(copied, "More/Other/One/same.flac")
	h.Index("Music/Band/Album/01.flac", "Music/Band/Album/02.flac", "Music/Band/Album/03.flac", "Music/Band/Long/long.flac")
	song := h.Row("Music/Band/Pack/song.wv")
	song.Codec, song.Correction = "WAVPACK", &manifest.CorrectionFile{Path: song.Path + "c", Size: 22, ModTime: song.ModTime}
	h.Add(song)
	before, had := under(t, h.Music), c.files()

	h.Plan("Music", "More")
	plan := h.Holds(cloudcopy.Files{
		cloudcopy.GroupToSend: {"Music/Band/Album/01.flac", "Music/Band/Album/02.flac", "Music/Band/Album/03.flac", "Music/Band/Album/cover.jpg",
			"Music/Band/Long/long.flac", "Music/Band/Pack/song.wv", "Music/Band/Pack/song.wvc of Band/Pack/song.wv"},
		cloudcopy.GroupThere:    {"More/Other/One/differs.flac", "More/Other/One/same.flac"},
		cloudcopy.GroupSameSize: {"More/Other/One/size.flac"},
		cloudcopy.GroupOther:    {"More/Other/One/another.flac"},
	})
	if st := h.Copy(); st.State != cloudcopy.CopyNone || st.Message == "" || st.Next == "" || st.Outcomes != nil {
		t.Errorf("without a copy, the status is %+v", st)
	}
	c.was()
	h.Batches(3, 200<<10)
	passing(h)
	begun := h.Hands.Now()
	h.Begin()
	st, files := h.Finishes(cloudcopy.Fates{cloudcopy.OutcomeCopied: copied, cloudcopy.OutcomeOther: {"More/Other/One/differs.flac"}})

	if st.PlanID != plan.ID || !st.MadeAt.Equal(*plan.MadeAt) || !reflect.DeepEqual(st.Choice, plan.Choice) || st.NotPartOfIt.Count != 2 || st.NotPartOfIt.Bytes != 23 {
		t.Errorf("the copy says %+v of the plan %+v", st, plan)
	}
	if st.StartedAt.Before(begun) || st.EndedAt.Before(*st.MovedAt) || st.MovedAt.Before(*st.StartedAt) {
		t.Errorf("the copy began at %v, moved on at %v and ended at %v", st.StartedAt, st.MovedAt, st.EndedAt)
	}
	for name, f := range files {
		if f.At.Before(*st.StartedAt) || f.At.After(*st.EndedAt) || f.Reason != "" || f.LibraryReason != "" {
			t.Errorf("%s: %+v", name, f)
		}
	}
	maps.Copy(had, send)
	if got := c.files(); !maps.Equal(got, had) {
		t.Errorf("the library holds %v, want %v", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(had)))
	}
	if after := under(t, h.Music); !slices.Equal(before, after) {
		t.Errorf("the music is %v, and was %v", after, before)
	}
	if got, want := c.creates(), [][]string{
		{"Band/Album/01.flac", "Band/Album/02.flac", "Band/Album/03.flac"}, {"Band/Album/cover.jpg"},
		{"Band/Long/long.flac"}, {"Band/Pack/song.wv", "Band/Pack/song.wvc"},
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("the sessions are %q, want %q", got, want)
	}
	sent := map[string]int64{}
	for name, body := range send {
		sent[name] = int64(len(body))
	}
	if got := c.sent(); !maps.Equal(got, sent) {
		t.Errorf("the bytes sent are %v, want %v", got, sent)
	}
	if left := c.sessions(); len(left) != 0 {
		t.Errorf("%d sessions are left at the library", len(left))
	}
}

// TestThePagesOfACopy are of one copy: the place behind one is none in the next, nor in the
// first of a new sign-in, whose database numbers its plans and files from the start. One that
// is full and the last has no place behind it.
func TestThePagesOfACopy(t *testing.T) {
	c := newCloud(t)
	h := c.home()
	var names []string
	for n := range 601 {
		name := fmt.Sprintf("%03d.flac", n)
		h.Put("Music/"+name, "a song")
		names = append(names, "Music/"+name)
	}
	h.Plan("Music")
	plan, _ := h.Ready()
	if _, err := h.CopyPage(plan.ID, cloudcopy.OutcomeSameSize, ""); !errors.Is(err, cloudcopy.ErrNoCopy) {
		t.Errorf("beside a plan alone, the files of a copy are answered %v", err)
	}
	const same = 401
	for n := range 601 { // somebody else's, since the plan
		c.has(fmt.Sprintf("%03d.flac", n), map[bool]string{true: "a song", false: "another song"}[n < same])
	}
	passing(h)
	h.Begin()
	st, _ := h.Finishes(cloudcopy.Fates{cloudcopy.OutcomeSameSize: names[:same], cloudcopy.OutcomeOther: names[same:]})
	page, err := h.CopyPage(st.PlanID, cloudcopy.OutcomeSameSize, "")
	if err != nil || len(page.Files) != 200 || page.Next == "" {
		t.Fatalf("the first page has %d files, next %q (%v)", len(page.Files), page.Next, err)
	}
	if last, err := h.CopyPage(st.PlanID, cloudcopy.OutcomeOther, ""); err != nil || len(last.Files) != 200 || last.Next != "" {
		t.Errorf("a full page that is the last has %d files, next %q (%v)", len(last.Files), last.Next, err)
	}
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	if got, err := h.Job.CopyFiles(gone, st.PlanID, cloudcopy.OutcomeSameSize, ""); !errors.Is(err, context.Canceled) || len(got.Files) != 0 {
		t.Errorf("a page that cannot be read is answered %v and %d files", err, len(got.Files))
	}
	for _, c := range []struct {
		outcome cloudcopy.Outcome
		after   string
		want    error
	}{
		{"", "", cloudcopy.ErrNoGroup},
		{"nothing", "", cloudcopy.ErrNoGroup},
		{"to-send", "", cloudcopy.ErrNoGroup},
		{cloudcopy.OutcomeSameSize, "x", cloudcopy.ErrNoGroup},
		{cloudcopy.OutcomeSameSize, "-1", cloudcopy.ErrNoGroup},
		{cloudcopy.OutcomeSameSize, st.PlanID + "-01", cloudcopy.ErrNoGroup},
		{cloudcopy.OutcomeSameSize, page.Next + "x", cloudcopy.ErrNoGroup},
		{cloudcopy.OutcomeSameSize, st.PlanID + "-1000000", cloudcopy.ErrNoGroup},
		{cloudcopy.OutcomeSameSize, "another-1", cloudcopy.ErrNoCopy},
		{cloudcopy.OutcomeCopied, page.Next, nil}, // whatever that file has become since the page
	} {
		if got, err := h.CopyPage(st.PlanID, c.outcome, c.after); !errors.Is(err, c.want) || len(got.Files) != 0 {
			t.Errorf("the files that are %q after %q are answered %v and %d files, want %v", c.outcome, c.after, err, len(got.Files), c.want)
		}
	}
	for name, want := range map[string]error{"": cloudcopy.ErrNoGroup, "another": cloudcopy.ErrNoCopy} {
		for _, after := range []string{"", page.Next} {
			if got, err := h.CopyPage(name, cloudcopy.OutcomeSameSize, after); !errors.Is(err, want) || len(got.Files) != 0 {
				t.Errorf("the files of the copy %q after %q are answered %v and %d files, want %v", name, after, err, len(got.Files), want)
			}
		}
	}
	var copied []string
	another := func(name string) {
		t.Helper()
		h.Put("Music/"+name, "a new song")
		h.Plan("Music")
		h.Ready()
		if h.Begin(); h.Copy().PlanID == st.PlanID {
			t.Error("two copies are of one plan")
		}
		copied = append(copied, "Music/"+name) // and what was copied before is compared
		h.Finishes(cloudcopy.Fates{cloudcopy.OutcomeCopied: copied})
	}
	before := func(when string) {
		t.Helper()
		for _, after := range []string{"", page.Next} { // the first page as well as the next
			if got, err := h.CopyPage(st.PlanID, cloudcopy.OutcomeSameSize, after); !errors.Is(err, cloudcopy.ErrNoCopy) || len(got.Files) != 0 {
				t.Errorf("%s a page of the copy before, after %q, is answered %v and %d files", when, after, err, len(got.Files))
			}
		}
		if now := h.Copy().PlanID; now != "" { // and the place behind one of its files is none in this one
			if got, err := h.CopyPage(now, cloudcopy.OutcomeSameSize, page.Next); !errors.Is(err, cloudcopy.ErrNoCopy) || len(got.Files) != 0 {
				t.Errorf("%s the place of the copy before is answered %v and %d files", when, err, len(got.Files))
			}
		}
	}
	another("601.flac")
	before("beside the next copy")
	h.Hands.Free(nil)
	signOut(t, h)
	before("after a sign-out")
	h.Enter(c.token)
	before("under a new sign-in")
	passing(h)
	another("602.flac")
	before("beside the copy of a new sign-in")
}

// TestACopyStaysReadableBesideNewerPlans, whatever is tidied away between them, and after a
// restart. The next copy takes its place.
func TestACopyStaysReadableBesideNewerPlans(t *testing.T) {
	s := pair2(t)
	h := s.home
	h.Begin()
	st, files := h.Finishes(s.want)
	for range 3 {
		h.Plan("Music")
		h.Ready()
		h.Idles()
	}
	still := func() {
		t.Helper()
		now, same := h.Finishes(s.want)
		if now.PlanID != st.PlanID || !reflect.DeepEqual(same, files) {
			t.Errorf("the copy is of the plan %q with %v, and was of %q with %v", now.PlanID, same, st.PlanID, files)
		}
	}
	still()
	h.Stop()
	h.Again()
	h.Idles()
	still()
	h.Songs("Music/A/3.flac")
	h.Plan("Music")
	h.Ready()
	still()
	h.Begin()
	h.Finishes(cloudcopy.Fates{cloudcopy.OutcomeCopied: {"Music/A/1.flac", "Music/A/2.flac", "Music/A/3.flac"}})
}

// TestACopyOfNamesThatDifferInCaseAlone has both of them in it, whatever the library's disk
// makes of the two: they are none of those that are no part of it.
func TestACopyOfNamesThatDifferInCaseAlone(t *testing.T) {
	h := newCloud(t).home("Music", "More")
	h.Songs("Music/A/Song.flac", "More/a/song.flac")
	h.Plan("Music", "More")
	if st, _ := h.Ready(); st.MayNotBothFit == nil || st.MayNotBothFit.Count != 2 {
		t.Fatalf("the plan says %+v", st)
	}
	passing(h)
	h.Begin()
	if st := h.Comes(cloudcopy.CopyFinished); st.NotPartOfIt.Count != 0 || st.NotPartOfIt.Bytes != 0 {
		t.Errorf("no part of the copy are %+v", *st.NotPartOfIt)
	}
}

// TestTheLogOfACopy has one line for each time that it becomes something else, however often
// it waits, in this bridge's words, and names no file, no place on a disk, no secret and
// neither the library nor the sign-in. What it was before a restart is not told again.
func TestTheLogOfACopy(t *testing.T) {
	log := loggingtest.Record(t)
	s := pair2(t)
	h := s.home
	own := func() (lines []string) {
		for _, line := range log.All() {
			if strings.Contains(line, "component=cloudcopy") && strings.Contains(line, " kind=") { // which no line of the sign-in has
				lines = append(lines, line)
			}
		}
		return lines
	}
	h.Start() // which has nothing to say of a copy
	h.Rests()
	if lines := own(); len(lines) != 0 {
		t.Errorf("before a copy the log has %q", lines)
	}
	var creates, commits atomic.Int32 // a create that is lost is made three times before the copy waits
	s.on(func(w http.ResponseWriter, r *http.Request, library http.Handler) {
		switch what := asking(r); {
		case what == "create" && creates.Add(1) <= 7:
			cloudcopy.Lost(w, r)
		case what == "commit" && commits.Add(1) <= 5:
			refusal(http.StatusServiceUnavailable, "storage_unavailable", "Retry-After", "40")(w, r)
		case what == "commit":
			refusal(http.StatusInsufficientStorage, "insufficient_storage")(w, r)
		default:
			library.ServeHTTP(w, r)
		}
	})
	h.Begin()
	h.Pauses("library-full", "")
	s.on(nil)
	held := s.holds("commit")
	press(t, func() error { return h.Job.ResumeCopy(t.Context(), h.Here()) })
	cloudcopy.Within(t, held.Here, "the commit")
	press(t, func() error { return h.Job.PauseCopy(t.Context()) })
	press(t, func() error { return h.Job.PauseCopy(t.Context()) })
	h.Stop()
	h.Again()
	h.Idles()
	held = s.holds("commit")
	press(t, func() error { return h.Job.ResumeCopy(t.Context(), h.Here()) })
	cloudcopy.Within(t, held.Here, "the commit")
	h.Stop()
	h.Again()
	h.Finishes(s.want)
	h.Stop()
	h.Again()
	h.Plan("Music")
	h.Ready()
	h.Idles()
	held = s.holds("check")
	h.Begin()
	cloudcopy.Within(t, held.Here, "the check")
	h.Resolver.SetRoots([]string{h.At("Music"), h.At("More")})
	close(held.Go)
	h.Stops("other-folders")
	h.Idles()
	lines := own()
	want := []string{
		"INFO cloud copy: This bridge is copying what the plan says to your library in 1-bit Cloud. It changes and removes nothing at home. component=cloudcopy state=running reason=",
		"INFO cloud copy: The copy is waiting. Your library in 1-bit Cloud cannot be reached. component=cloudcopy state=waiting reason=unreachable kind=not-reached cause=connection",
		"INFO cloud copy: This bridge is copying what the plan says",
		"INFO cloud copy: The copy is waiting. Your library in 1-bit Cloud cannot take files at the moment. component=cloudcopy state=waiting reason=library-cannot-now kind=not-available cause=storage_unavailable",
		"WARN cloud copy: The copy is paused. Your library in 1-bit Cloud has no room for the next files.",
		"INFO cloud copy: This bridge is copying what the plan says",
		"INFO cloud copy: The copy is paused. component=cloudcopy state=paused reason=",
		"INFO cloud copy: This bridge is copying what the plan says",
		"INFO cloud copy: This bridge is copying what the plan says", // after its restart
		"INFO cloud copy: The copy has come to its end. What became of each file is said below. component=cloudcopy state=finished reason=",
		"INFO cloud copy: This bridge is copying what the plan says", // of the next plan
		"WARN cloud copy: The copy has stopped before its end. ",
	}
	if !slices.EqualFunc(lines, want, func(line, want string) bool { return strings.Contains(line, want) }) {
		t.Errorf("the log has\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	for _, line := range log.All() {
		if strings.Contains(line, "component=cloudcopy") && !strings.Contains(line, "INFO") && !slices.Contains(lines, line) {
			t.Errorf("the log also has %s", line)
		}
	}
	if told := log.Carrying(s.token, cloudcopy.RecordedSecret, cloudcopy.RecordedGrant, "t2e351ff6a2"); len(told) != 0 {
		t.Errorf("the log tells what it must not:\n%s", strings.Join(told, "\n"))
	}
	for _, line := range lines {
		for _, no := range []string{"flac", "Music", h.Music, h.Dir} {
			if strings.Contains(line, no) {
				t.Errorf("the log says %q: %s", no, line)
			}
		}
	}
}
