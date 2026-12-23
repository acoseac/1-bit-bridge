package doctor

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func variantsIndexCheck(t *testing.T, d Deps) Check {
	t.Helper()
	c := checkVariantsIndex(t.Context(), d)
	if c.Name != checkNameVariantsIndex {
		t.Fatalf("check name = %q, want %q", c.Name, checkNameVariantsIndex)
	}
	return c
}

// TestVariantsIndexAgreeingCountsAreOK — the ordinary bridge. The summary
// still carries both numbers, because "they agree" is only meaningful
// beside what they are.
func TestVariantsIndexAgreeingCountsAreOK(t *testing.T) {
	c := variantsIndexCheck(t, Deps{VariantsIndex: func(context.Context) (VariantsIndex, error) {
		return VariantsIndex{Rows: 1024, Files: 1024, Known: 1024}, nil
	}})
	if c.Status != OK {
		t.Fatalf("status=%v summary=%q", c.Status, c.Summary)
	}
	for _, want := range []string{"1024 variant row(s)", "1024 sidecar file(s)"} {
		if !strings.Contains(c.Summary, want) {
			t.Errorf("summary %q does not carry %q", c.Summary, want)
		}
	}
}

// TestVariantsIndexWarnsOnOrphansAndNamesExamples — an ordinary orphan
// crop. `--gc` would reclaim them, and the hint says so rather than
// alarming about a state the sweep handles.
func TestVariantsIndexWarnsOnOrphansAndNamesExamples(t *testing.T) {
	c := variantsIndexCheck(t, Deps{VariantsIndex: func(context.Context) (VariantsIndex, error) {
		return VariantsIndex{
			Rows: 900, Files: 1000, Known: 900, Orphans: 100,
			OrphanSample: []string{"A/Al/01.flac.upscaled-v1-192000-24.flac", "A/Al/02.flac.upscaled-v1-192000-24.flac"},
			VariantsDir:  "/srv/bridge-variants",
		}, nil
	}})
	if c.Status != Warn {
		t.Fatalf("status=%v, want warn: %q", c.Status, c.Summary)
	}
	if !strings.Contains(c.Summary, "100 of 1000 sidecar file(s)") || !strings.Contains(c.Summary, "900 row(s)") {
		t.Errorf("summary does not carry both counts: %q", c.Summary)
	}
	if !strings.Contains(c.Hint, "bridge upscale --gc` reclaims them") {
		t.Errorf("an ordinary crop should point at the sweep: %q", c.Hint)
	}
	if !strings.Contains(c.Hint, "A/Al/01.flac") {
		t.Errorf("hint names no example: %q", c.Hint)
	}
	if !strings.Contains(c.Hint, "+98 more") {
		t.Errorf("hint does not account for the orphans it did not name: %q", c.Hint)
	}
}

// TestVariantsIndexSaysWhenTheSweepWouldRefuse — the 2026-09-20 shape.
// The operator must not be sent to `--gc` here, and specifically must not
// be sent to --allow-mass-orphans, because the files are the only copy.
func TestVariantsIndexSaysWhenTheSweepWouldRefuse(t *testing.T) {
	c := variantsIndexCheck(t, Deps{VariantsIndex: func(context.Context) (VariantsIndex, error) {
		return VariantsIndex{
			Rows: 200, Files: 10248, Known: 200, Orphans: 10048,
			OrphanSample:      []string{"A/Al/01.flac.upscaled-v2-176400-24.flac"},
			WouldRefuseGC:     true,
			OrphansExceedRows: true,
			VariantsDir:       "/srv/bridge-variants",
		}, nil
	}})
	if c.Status != Warn {
		t.Fatalf("status=%v, want warn", c.Status)
	}
	if !strings.Contains(c.Hint, "LOST INDEX") || !strings.Contains(c.Hint, "REFUSES") {
		t.Errorf("hint does not say what this shape is: %q", c.Hint)
	}
	if strings.Contains(c.Hint, "reclaims them") {
		t.Errorf("the hint sends the operator to a sweep that would destroy the only copy: %q", c.Hint)
	}
}

// TestAHintThatRecommendsGCSaysWhenItRefusesOverALibraryFolder — the files it
// recommends the command over may be original recordings. A hint that sends
// nobody to `--gc` says nothing of it.
func TestAHintThatRecommendsGCSaysWhenItRefusesOverALibraryFolder(t *testing.T) {
	for _, tc := range []struct {
		name string
		idx  VariantsIndex
		err  error
		want int
	}{
		{name: "an empty tree", idx: VariantsIndex{Rows: 4096}, want: 1},
		{name: "a lost index", want: 1,
			idx: VariantsIndex{Rows: 200, Files: 10248, Known: 200, Orphans: 10048, WouldRefuseGC: true, OrphansExceedRows: true}},
		{name: "a lost index in part of a large tree", want: 1,
			idx: VariantsIndex{Rows: 200, Files: 20000, Known: 200, Orphans: 19800, Truncated: true, OrphansExceedRows: true}},
		{name: "orphans beside a directory not listed", want: 1,
			idx: VariantsIndex{Rows: 900, Files: 1000, Known: 900, Orphans: 100, Unreadable: 1, UnlistedDirs: 1, GCRefusesPartialWalk: true}},
		{name: "a few orphans", idx: VariantsIndex{Rows: 900, Files: 1000, Known: 900, Orphans: 100}, want: 1},
		{name: "a directory not listed", idx: VariantsIndex{Rows: 5, Files: 5, Known: 5, Unreadable: 1, UnlistedDirs: 1, GCRefusesPartialWalk: true}},
		{name: "a link not resolved", idx: VariantsIndex{Rows: 5, Files: 5, Known: 5, Unreadable: 1}},
		{name: "a failed probe", err: errors.New("permission denied")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := variantsIndexCheck(t, Deps{VariantsIndex: func(context.Context) (VariantsIndex, error) { return tc.idx, tc.err }})
			said, _, _ := strings.Cut(c.Hint, gcRefusesOverLibrary)
			if got := strings.Count(c.Hint, gcRefusesOverLibrary); c.Status != Warn || got != tc.want {
				t.Errorf("status %v, and the hint says it %d time(s), want a warn and %d: %q", c.Status, got, tc.want, c.Hint)
			}
			if tc.want == 1 && !strings.Contains(said, "`bridge upscale --gc") {
				t.Errorf("the hint names the command only after it says when it refuses: %q", c.Hint)
			}
		})
	}
}

// TestVariantsIndexScopesATruncatedWalk — a report built from part of a
// tree must say so. An all-clear that silently covered 20,000 of 200,000
// files is the confident-wrong-answer shape.
func TestVariantsIndexScopesATruncatedWalk(t *testing.T) {
	c := variantsIndexCheck(t, Deps{VariantsIndex: func(context.Context) (VariantsIndex, error) {
		return VariantsIndex{Rows: 90000, Files: 20000, Known: 20000, Truncated: true}, nil
	}})
	if c.Status != OK {
		t.Fatalf("status=%v", c.Status)
	}
	if !strings.Contains(c.Summary, "the first 20000 sidecar file(s)") || !strings.Contains(c.Summary, "the tree is larger") {
		t.Errorf("a truncated walk answered for the whole tree: %q", c.Summary)
	}
	// ...and specifically must NOT claim, flatly, that everything is
	// referenced — the phrasing CodeRabbit read as a global all-clear.
	if strings.Contains(c.Summary, "sidecar file(s), all referenced") {
		t.Errorf("a partial walk used the complete-walk phrasing: %q", c.Summary)
	}
	// It stays OK, though: any bridge over the budget truncates on every
	// run, so warning here is a permanent unactionable line in every large
	// healthy report — the Managed-checks shape this tree already records.
	if c.Status != OK {
		t.Errorf("a large healthy library was warned about: %v / %q", c.Status, c.Summary)
	}
}

// TestVariantsIndexReportsAnUnreadableDirectory — its contents are absent
// from every count, so the counts are about part of the tree.
func TestVariantsIndexReportsAnUnreadableDirectory(t *testing.T) {
	c := variantsIndexCheck(t, Deps{VariantsIndex: func(context.Context) (VariantsIndex, error) {
		return VariantsIndex{Rows: 10, Files: 10, Known: 10, Unreadable: 3, UnlistedDirs: 3}, nil
	}})
	if !strings.Contains(c.Summary, "3 director(y/ies) could not be read") {
		t.Errorf("summary hides that the walk could not see part of the tree: %q", c.Summary)
	}
}

// TestVariantsIndexNamesEachKindOfEntryItCouldNotResolve — Unreadable is a
// count of ENTRIES: a directory the walk could not list and a link it
// could not stat. The summary called them all directories until
// 2026-09-28, the wording #969 had already corrected in both CLI sweeps;
// a link the walk could not follow is not a directory to go and chmod.
func TestVariantsIndexNamesEachKindOfEntryItCouldNotResolve(t *testing.T) {
	c := variantsIndexCheck(t, Deps{VariantsIndex: func(context.Context) (VariantsIndex, error) {
		return VariantsIndex{Rows: 10, Files: 10, Known: 10, Unreadable: 3, UnlistedDirs: 1, GCRefusesPartialWalk: true}, nil
	}})
	for _, want := range []string{"1 director(y/ies) could not be read", "2 link(s) could not be resolved"} {
		if !strings.Contains(c.Summary, want) {
			t.Errorf("summary does not say %q: %q", want, c.Summary)
		}
	}
	links := variantsIndexCheck(t, Deps{VariantsIndex: func(context.Context) (VariantsIndex, error) {
		return VariantsIndex{Rows: 10, Files: 10, Known: 10, Unreadable: 2}, nil
	}})
	if links.Status != Warn || strings.Contains(links.Summary, "director") {
		t.Errorf("two links the walk could not stat: status %v, summary %q, want a warn naming no directory", links.Status, links.Summary)
	}
	if !strings.Contains(links.Hint, "A link under the variants directory could not be resolved") {
		t.Errorf("the hint sends the operator to a directory for a link: %q", links.Hint)
	}
}

// TestVariantsIndexProbeFailureIsNotAnAllClear — "don't know" is not
// "fine", the same reading checkSidecarPaths takes.
func TestVariantsIndexProbeFailureIsNotAnAllClear(t *testing.T) {
	c := variantsIndexCheck(t, Deps{VariantsIndex: func(context.Context) (VariantsIndex, error) {
		return VariantsIndex{}, errors.New("permission denied")
	}})
	if c.Status != Warn {
		t.Fatalf("status=%v, want warn — a failed probe answered as ok", c.Status)
	}
	if !strings.Contains(c.Hint, "permission denied") {
		t.Errorf("hint drops the cause: %q", c.Hint)
	}
}

// TestVariantsIndexSkipsWithoutAProbeOrOnAManagedBridge — a fresh install
// has no manifest to compare, and a tenant has no shell for the commands
// the hint names (the log-file-size reason).
func TestVariantsIndexSkipsWithoutAProbeOrOnAManagedBridge(t *testing.T) {
	c := variantsIndexCheck(t, Deps{})
	if c.Status != OK || !strings.Contains(c.Summary, "run after the first scan") {
		t.Errorf("no probe: status=%v summary=%q", c.Status, c.Summary)
	}
	called := false
	c = variantsIndexCheck(t, Deps{Managed: true, VariantsIndex: func(context.Context) (VariantsIndex, error) {
		called = true
		return VariantsIndex{Rows: 1, Files: 9999, Orphans: 9998, WouldRefuseGC: true}, nil
	}})
	if c.Status != OK {
		t.Errorf("a managed bridge got a warning it cannot act on: %q", c.Summary)
	}
	if called {
		t.Error("a managed bridge still paid for the walk")
	}
}

// TestVariantsIndexWarnsWhenTheTreeIsEmptyButTheCatalogIsNot — the other
// direction, which nothing else reports: checkSidecarPaths sees only rows
// recorded OUTSIDE the current directory, and these point inside one that
// is empty or gone. "all referenced" would be a strange thing to say
// about no files at all.
func TestVariantsIndexWarnsWhenTheTreeIsEmptyButTheCatalogIsNot(t *testing.T) {
	c := variantsIndexCheck(t, Deps{VariantsIndex: func(context.Context) (VariantsIndex, error) {
		return VariantsIndex{Rows: 4096, Files: 0, VariantsDir: "/mnt/bridge-variants"}, nil
	}})
	if c.Status != Warn {
		t.Fatalf("status=%v, want warn: %q", c.Status, c.Summary)
	}
	if !strings.Contains(c.Summary, "4096 variant row(s)") || !strings.Contains(c.Summary, "no sidecar files") {
		t.Errorf("summary: %q", c.Summary)
	}
	if strings.Contains(c.Summary, "all referenced") {
		t.Errorf("an empty tree was reported as fully referenced: %q", c.Summary)
	}
	// It must not read as an emergency: both sweeps refuse to reap while
	// the directory looks unmounted, so nothing is being deleted.
	if !strings.Contains(c.Hint, "unmounted") || !strings.Contains(c.Hint, "nothing is being deleted") {
		t.Errorf("hint does not say the sweeps are already standing down: %q", c.Hint)
	}
	// An empty catalog over an empty tree is a bridge that never
	// transcoded anything — the one state this must stay quiet about.
	c = variantsIndexCheck(t, Deps{VariantsIndex: func(context.Context) (VariantsIndex, error) {
		return VariantsIndex{}, nil
	}})
	if c.Status != OK {
		t.Errorf("a bridge that never transcoded anything warns: %q", c.Summary)
	}
}

// TestVariantsIndexWillNotGuessTheSweepsVerdictFromAPartialWalk — the
// sweep's ratio is over the WHOLE tree, and this probe walks under a
// budget. A truncated prefix that is 90% orphans can be followed by a
// tree of referenced files, so a verdict derived from it could tell an
// operator that `--gc` refuses when it would proceed — the
// confident-wrong-answer shape the check itself exists to catch, one
// level up. (CodeRabbit on #940.)
//
// What must SURVIVE the hedge is the lost-index warning: the terms behind
// it are monotone in the walk, and truncation is certain on exactly the
// large trees where the warning matters most. Downgrading those to
// "`--gc` reclaims them" would be the opposite advice about the one shape
// where the files are the only copy.
func TestVariantsIndexWillNotGuessTheSweepsVerdictFromAPartialWalk(t *testing.T) {
	c := variantsIndexCheck(t, Deps{VariantsIndex: func(context.Context) (VariantsIndex, error) {
		return VariantsIndex{
			Rows: 200, Files: 20000, Known: 200, Orphans: 19800,
			Truncated: true, Budget: 20000,
			// The probe leaves WouldRefuseGC false on a truncated walk;
			// the monotone lower bound it may still assert.
			OrphansExceedRows: true,
			OrphanSample:      []string{"A/Al/01.flac.upscaled-v2-176400-24.flac"},
			VariantsDir:       "/srv/bridge-variants",
		}, nil
	}})
	if c.Status != Warn {
		t.Fatalf("status=%v, want warn", c.Status)
	}
	if !strings.Contains(c.Hint, "LOST INDEX") {
		t.Errorf("the monotone warning was lost with the verdict: %q", c.Hint)
	}
	if strings.Contains(c.Hint, "REFUSES") {
		t.Errorf("a definite refusal was claimed from a partial walk: %q", c.Hint)
	}
	if strings.Contains(c.Hint, "reclaims them") {
		t.Errorf("a partial walk was reported as an ordinary orphan crop: %q", c.Hint)
	}
	if !strings.Contains(c.Hint, "cannot be told from a partial walk") {
		t.Errorf("hint does not say the verdict is out of reach: %q", c.Hint)
	}
	// The instruction it gives must be safe to follow: --gc refuses by
	// default, so "run it" cannot destroy anything.
	if !strings.Contains(c.Hint, "unlinks nothing when it refuses") {
		t.Errorf("hint does not say the suggested command is safe to run: %q", c.Hint)
	}
}

// TestVariantsIndexWillNotGuessTheSweepsVerdictPastAnUnreadableDirectory
// — a directory the walk could not descend into is the same fact as a
// truncated budget arriving by a different route: the ratio was taken
// over part of the tree. The lower bound survives it (hiding entries can
// only lower `orphans`, and `rows` is the whole catalog either way); the
// verdict does not. (CodeRabbit on #940.)
//
// What `--gc` does with such a walk IS known, though, and the hint says
// so: since 2026-09-28 it refuses a walk that could not list part of the
// tree, where this hint had told the operator that `--gc` "measures the
// whole tree", which the same directory made false.
func TestVariantsIndexWillNotGuessTheSweepsVerdictPastAnUnreadableDirectory(t *testing.T) {
	c := variantsIndexCheck(t, Deps{VariantsIndex: func(context.Context) (VariantsIndex, error) {
		return VariantsIndex{
			Rows: 200, Files: 9000, Known: 200, Orphans: 8800,
			Unreadable: 2, UnlistedDirs: 2, // the probe withholds WouldRefuseGC for this
			// ...while the monotone half stays assertable, and so does the
			// partial-walk refusal.
			OrphansExceedRows:    true,
			GCRefusesPartialWalk: true,
			OrphanSample:         []string{"A/Al/01.flac.upscaled-v2-176400-24.flac"},
			VariantsDir:          "/srv/bridge-variants",
		}, nil
	}})
	if c.Status != Warn {
		t.Fatalf("status=%v, want warn", c.Status)
	}
	if !strings.Contains(c.Summary, "2 director(y/ies) could not be read") {
		t.Errorf("summary hides that the counts are partial: %q", c.Summary)
	}
	if !strings.Contains(c.Hint, "LOST INDEX") {
		t.Errorf("the monotone warning was dropped with the verdict: %q", c.Hint)
	}
	for _, forbidden := range []string{"REFUSES", "reclaims them", "whole tree and unlinks"} {
		if strings.Contains(c.Hint, forbidden) {
			t.Errorf("a definite %q was claimed over a tree the walk could not fully read: %q", forbidden, c.Hint)
		}
	}
	for _, want := range []string{"refuses to act on a walk that could not list part of the tree", "--allow-partial-walk"} {
		if !strings.Contains(c.Hint, want) {
			t.Errorf("hint does not say what `--gc` does with such a walk (%q): %q", want, c.Hint)
		}
	}
}

// TestVariantsIndexWarnsWhenItCouldNotReadPartOfTheTree — the other
// partial-clean case, split from truncation because it is a different
// kind of thing. A directory the walk could not read is a fault on the
// HOST: actionable, reported nowhere else, and it means `--gc` and the
// serving path may not see those sidecars either. Truncation is a
// property of this check and of a large library, and is not a problem.
// (CodeRabbit on #940 proposed warning for both; the mechanism it gave —
// that a warn would stop `bridge doctor` printing "all clear." — does not
// hold, since only a FAIL does that.)
func TestVariantsIndexWarnsWhenItCouldNotReadPartOfTheTree(t *testing.T) {
	c := variantsIndexCheck(t, Deps{VariantsIndex: func(context.Context) (VariantsIndex, error) {
		return VariantsIndex{Rows: 500, Files: 500, Known: 500, Unreadable: 1, UnlistedDirs: 1,
			GCRefusesPartialWalk: true, VariantsDir: "/srv/bridge-variants"}, nil
	}})
	if c.Status != Warn {
		t.Fatalf("status=%v, want warn — a clean result was claimed over a tree part of which could not be read", c.Status)
	}
	if strings.Contains(c.Summary, "sidecar file(s), all referenced") {
		t.Errorf("the complete-walk phrasing was used over an unreadable tree: %q", c.Summary)
	}
	if !strings.Contains(c.Summary, "could not be read") {
		t.Errorf("summary does not say part of the tree was unreachable: %q", c.Summary)
	}
	if !strings.Contains(c.Hint, "ownership and mode") {
		t.Errorf("hint gives the operator nothing to do: %q", c.Hint)
	}
	// ...and says what the sweeps do meanwhile, which is nothing: both
	// refuse a walk that could not list part of the tree.
	if !strings.Contains(c.Hint, "refuse to act on a walk that could not list part of the tree") {
		t.Errorf("hint does not say the sweeps refuse such a walk: %q", c.Hint)
	}
}
