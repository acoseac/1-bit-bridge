package cloudcopy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
)

// planDB is the database of plans in a directory of its own.
func planDB(t *testing.T) *planStore {
	t.Helper()
	s, err := openPlans(t.Context(), t.TempDir(), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.close() })
	return s
}

// puts adds files to plan, and requires that this changes want of them.
func puts(t *testing.T, s *planStore, plan, want int64, files ...file) {
	t.Helper()
	if n, err := s.add(t.Context(), plan, files); err != nil || n != want {
		t.Fatalf("%d of %d files are new to the plan (%v), want %d", n, len(files), err, want)
	}
}

// count is the one number that query answers.
func count(t *testing.T, s *planStore, query string, args ...any) (n int64) {
	t.Helper()
	if err := s.db.QueryRowContext(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func sum(all []int64) (n int64) {
	for _, one := range all {
		n += one
	}
	return n
}

// TestSizesNearTheLimitAddUp to the largest number there is, and no further: past
// it SQLite's own sum fails, and one of this language comes out negative, which
// would fit any library.
func TestSizesNearTheLimitAddUp(t *testing.T) {
	const most = int64(math.MaxInt64)
	s := planDB(t)
	for plan, c := range []struct {
		sizes []int64
		want  int64
	}{
		{nil, 0},
		{[]int64{999_999_999, 1, 1_000_000_000}, 2_000_000_000},
		{[]int64{most}, most},
		{[]int64{most / 2, most / 2}, most - 1},
		{[]int64{most - 1, 1}, most},
		{[]int64{most, 1}, most},
		{[]int64{most, most, most}, most},
	} {
		var all []file
		for n, size := range c.sizes {
			all = append(all, file{disk: fmt.Sprint(n), name: fmt.Sprint(n), size: size, group: GroupToSend})
		}
		puts(t, s, int64(plan), int64(len(all)), all...)
		got, err := s.tallies(t.Context(), int64(plan))
		if err != nil || got[GroupToSend] != (tally{int64(len(c.sizes)), c.want}) {
			t.Errorf("%v add up to %+v (%v), want %d", c.sizes, got[GroupToSend], err, c.want)
		}
	}
	for _, c := range []struct{ need, free, short int64 }{
		{most, most, 0}, {most, most - 1, 1}, {most, 0, most}, {0, 0, 0}, {1, 0, 1},
	} {
		r := (&planHead{Room: &c.free, Groups: map[string]tally{GroupToSend: {Bytes: c.need}}}).room()
		if (r.ShortBytes == nil) != (c.short == 0) || c.short != 0 && *r.ShortBytes != c.short {
			t.Errorf("%d bytes into %d: %+v, want %d too few", c.need, c.free, r, c.short)
		}
	}
}

// TestAFileIsInAPlanOnce, by where it lies: what is found first stays, but for a
// song that was no more than expected, and a correction file gets its song
// whichever of the two is found first.
func TestAFileIsInAPlanOnce(t *testing.T) {
	s := planDB(t)
	song := file{disk: "/a", name: "a.wv", size: 5, group: GroupToSend}
	expected := song
	expected.group, expected.size = groupExpected, 3
	puts(t, s, 1, 1, expected)
	puts(t, s, 1, 1, song)
	puts(t, s, 1, 0, song, expected, file{disk: "/a", name: "a.wv", group: GroupEmpty})
	puts(t, s, 2, 1, song) // another plan's own

	with := file{disk: "/a.wvc", name: "a.wvc", size: 7, group: GroupToSend, song: "a.wv"}
	alone := with
	alone.song = ""
	puts(t, s, 1, 1, alone)
	puts(t, s, 1, 0, with)
	puts(t, s, 1, 0, alone)
	got, err := s.page(t.Context(), 1, GroupToSend, "", 0, 10)
	if err != nil || len(got) != 2 || got[0].size != 5 || got[0].song != "" || got[1].size != 7 || got[1].song != "a.wv" {
		t.Errorf("the plan holds %+v (%v)", got, err)
	}
}

// TestWhatCannotBeMadeAgainIsOnTheDisk when its write returns: the copy, whose record says
// what was sent, and the plan that is ready. Both are written by a connection that syncs
// each commit, and by no other; the parts of a plan go by one that does not.
func TestWhatCannotBeMadeAgainIsOnTheDisk(t *testing.T) {
	s := planDB(t)
	plan := &planHead{State: PlanMaking}
	if err := s.begin(t.Context(), plan); err != nil {
		t.Fatal(err)
	}
	only, err := s.sure.Conn(t.Context()) // the one that it has
	if err != nil {
		t.Fatal(err)
	}
	const normal, full = 1, 2 // SQLite's numbers for them
	var sure, fullfsync, parts int
	if err := errors.Join(only.QueryRowContext(t.Context(), `PRAGMA synchronous`).Scan(&sure),
		only.QueryRowContext(t.Context(), `PRAGMA fullfsync`).Scan(&fullfsync),
		s.db.QueryRowContext(t.Context(), `PRAGMA synchronous`).Scan(&parts)); err != nil || sure != full || fullfsync != 1 || parts != normal {
		t.Errorf("the connections sync at %d, with fullfsync at %d, and at %d (%v), want %d, 1 and %d", sure, fullfsync, parts, err, full, normal)
	}
	writes := map[string]func(context.Context) error{
		"the copy": func(ctx context.Context) error { return s.keep(ctx, &copyHead{plan: plan, State: CopyRunning}, nil) },
		"the plan": func(ctx context.Context) error { return s.finish(ctx, plan, nil) },
		"the plan beside a copy": func(ctx context.Context) error {
			return s.finish(ctx, plan, &copyHead{plan: plan, State: CopyStopped})
		},
	}
	for what, write := range writes {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		if err := write(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s is written by another connection (%v)", what, err)
		}
		cancel()
	}
	if err := only.Close(); err != nil {
		t.Fatal(err)
	}
	for what, write := range writes {
		if err := write(t.Context()); err != nil {
			t.Errorf("%s is not written: %v", what, err)
		}
	}
}

// explain is how SQLite goes about query, a step a line.
func explain(t *testing.T, s *planStore, query string, args ...any) string {
	t.Helper()
	steps, err := read(t.Context(), s, func(rows *sql.Rows) (step string, err error) {
		var id, parent, unused int
		err = rows.Scan(&id, &parent, &unused, &step)
		return step, err
	}, "EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(steps, "\n")
}

// TestNoPageReadsTheWholePlan: what is asked for a page, for a file, or for each
// folder of one finds its files by an index and in their order.
func TestNoPageReadsTheWholePlan(t *testing.T) {
	s := planDB(t)
	for name, c := range map[string]struct {
		query string
		args  []any
		want  string
		times int
	}{
		"a page of a group":      {filesOfGroup, []any{1, "", "", 0, 10}, "files_by_group (plan=? AND grp=? AND name>?)", 1},
		"a page of the twins":    {filesOfTwins, []any{1, "", 0, 10}, "files_twins (plan=? AND name>?)", 1},
		"a page of an outcome":   {filesOfOutcome, []any{1, "", "", 0, 10}, "files_by_outcome (plan=? AND outcome=? AND name>?)", 1},
		"a name in any case":     {filesAlike, []any{1, "a", groupExpected}, "files_by_fold (plan=? AND fold=?)", 1},
		"what a file's name has": {clashesSQL, []any{1, "", "", "", ""}, "files_by_group (plan=? AND grp=? AND name>? AND name<?)", 2},
		"the next to copy":       {turns[0].first, []any{1, 10}, "files_to_copy (plan=?)", 1},
		"their songs":            {turns[0].songs, []any{1, "[]"}, "files_by_group (plan=? AND grp=? AND name=?)", 1},
		"their corrections":      {turns[0].corrections, []any{1, "[]"}, "files_of_songs (plan=? AND song=?)", 1},
		"the next to try again":  {turns[1].first, []any{1, 10}, "files_to_try (plan=?)", 1},
		"the songs of these":     {turns[1].songs, []any{1, "[]"}, "files_to_try (plan=? AND name=?)", 1},
		"and their corrections":  {turns[1].corrections, []any{1, "[]"}, "files_of_songs (plan=? AND song=?)", 1},
		"a batch under way":      {filesByID, []any{1, "[]"}, "SEARCH files USING INTEGER PRIMARY KEY (rowid=?)", 1},
	} {
		plan := explain(t, s, c.query, c.args...)
		plan = strings.ReplaceAll(plan, "SCAN json_each", "") // the few names or ids that are asked for
		if strings.Count(plan, c.want) != c.times || strings.Contains(plan, "SCAN") || strings.Contains(plan, "TEMP B-TREE") {
			t.Errorf("%s is looked up by\n%s", name, plan)
		}
	}

	// The control: these are SQLite's words for what must not be.
	if plan := explain(t, s, `SELECT id FROM files WHERE size = 1 ORDER BY mtime`); !strings.Contains(plan, "SCAN") || !strings.Contains(plan, "TEMP B-TREE") {
		t.Errorf("a query with no index for it is looked up by\n%s", plan)
	}
}

// TestAPlanThatIsOverIsTidiedAwayInParts, with the last attempt's head kept, and whole the
// plan that is ready, the one whose copy is shown and the one whose copy the disk has, in
// whichever order they were made, and also where some of them are one.
func TestAPlanThatIsOverIsTidiedAwayInParts(t *testing.T) {
	s := planDB(t)
	var ids []int64
	for _, n := range []int{3, tidyPart + 1, 2, 4, 6} {
		h := planHead{State: PlanMaking}
		if err := s.begin(t.Context(), &h); err != nil {
			t.Fatal(err)
		}
		var all []file
		for i := range n {
			all = append(all, file{disk: fmt.Sprint(i), name: fmt.Sprint(i)})
		}
		puts(t, s, h.id, int64(n), all...)
		ids = append(ids, h.id)
	}
	kept, shown, ready, last := ids[0], ids[2], ids[3], ids[4]
	of := func(plan int64) int64 {
		t.Helper()
		return count(t, s, `SELECT COUNT(*) FROM files WHERE plan = ?`, plan)
	}
	times := 0
	for more := true; more; times++ {
		var err error
		if more, err = s.tidy(t.Context(), last, ready, shown, kept); err != nil {
			t.Fatal(err)
		}
	}
	if times != 3 { // a part, the rest, and nothing
		t.Errorf("the files of the plans that are over go in %d steps", times)
	}
	left := func(when string, want ...int64) {
		t.Helper()
		if got := []int64{of(kept), of(shown), of(ready), of(last)}; !slices.Equal(got, want) || count(t, s, `SELECT COUNT(*) FROM files`) != sum(want) {
			t.Errorf("%s, %v files are left of the copy on the disk, the one shown, the plan that is ready and the last, want %v", when, got, want)
		}
	}
	left("once it is tidied up", 3, 2, 4, 0)
	heads, err := s.heads(t.Context())
	if err != nil || len(heads) != 4 || heads[0].id != kept || heads[1].id != shown || heads[2].id != ready || heads[3].id != last {
		t.Errorf("the heads that are left are %+v (%v)", heads, err)
	}
	for _, c := range []struct {
		when               string
		ready, shown, kept int64
		want               []int64
	}{
		{"the other way round", kept, shown, ready, []int64{3, 2, 4, 0}},
		{"in another order", shown, ready, kept, []int64{3, 2, 4, 0}},
		{"where the disk has the copy that is shown", ready, shown, shown, []int64{0, 2, 4, 0}},
		{"without a copy", ready, 0, 0, []int64{0, 0, 4, 0}},
	} {
		if _, err := s.tidy(t.Context(), 0, c.ready, c.shown, c.kept); err != nil {
			t.Fatal(err)
		}
		left(c.when, c.want...)
	}
	// A plan's number is never given to another: its files go by it, and those of
	// the one before may still be there.
	h := planHead{}
	if _, err := s.tidy(t.Context(), 0, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.begin(t.Context(), &h); err != nil || h.id <= last {
		t.Errorf("the next plan is number %d after %d (%v)", h.id, last, err)
	}
}

// TestAStepOfTheCopyIsWrittenWhole or not at all: where the outcomes cannot be written the
// copy's own row stays as it was, and where that cannot, no outcome is.
func TestAStepOfTheCopyIsWrittenWhole(t *testing.T) {
	s := planDB(t)
	plan := &planHead{State: PlanReady}
	if err := s.begin(t.Context(), plan); err != nil {
		t.Fatal(err)
	}
	puts(t, s, plan.id, 2, file{disk: "1", name: "1", group: GroupToSend}, file{disk: "2", name: "2", group: GroupToSend})
	files, err := s.next(t.Context(), plan.id, 2)
	if err != nil || len(files) != 2 {
		t.Fatalf("%d files (%v)", len(files), err)
	}
	for i := range files {
		files[i].outcome, files[i].tries = OutcomeCopied, 1
	}
	is := func(state string, copied int64) {
		t.Helper()
		c, err := s.kept(t.Context(), []*planHead{plan})
		if n := count(t, s, `SELECT COUNT(*) FROM files WHERE outcome <> ''`); err != nil || c == nil || c.State != state || n != copied {
			t.Errorf("the copy is %+v with %d outcomes (%v), want %s with %d", c, n, err, state, copied)
		}
	}
	if err := s.keep(t.Context(), &copyHead{plan: plan, State: CopyRunning}, nil); err != nil {
		t.Fatal(err)
	}
	is(CopyRunning, 0)
	for _, no := range []string{
		`CREATE TRIGGER no BEFORE UPDATE ON files WHEN old.name = '2' BEGIN SELECT RAISE(ABORT, 'no'); END`,
		`CREATE TRIGGER no BEFORE INSERT ON copy BEGIN SELECT RAISE(ABORT, 'no'); END`,
	} {
		if _, err := s.db.ExecContext(t.Context(), no); err != nil {
			t.Fatal(err)
		}
		if err := s.keep(t.Context(), &copyHead{plan: plan, State: CopyFinished}, files); err == nil {
			t.Errorf("with %s the step is written", no)
		}
		is(CopyRunning, 0)
		if _, err := s.db.ExecContext(t.Context(), `DROP TRIGGER no`); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.keep(t.Context(), &copyHead{plan: plan, State: CopyWaiting}, files); err != nil {
		t.Fatal(err)
	}
	is(CopyRunning, 2) // a wait is a run's own
}
