package integrity

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/config"
)

// seedTree writes each relative path under root with one byte of content.
func seedTree(t *testing.T, root string, rels ...string) []string {
	t.Helper()
	out := make([]string, len(rels))
	for i, rel := range rels {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		out[i] = p
	}
	return out
}

func knownOf(paths ...string) map[string]struct{} {
	k := make(map[string]struct{}, len(paths))
	for _, p := range paths {
		k[KnownSidecarKey(p)] = struct{}{}
	}
	return k
}

// TestTakeSidecarInventoryPartitionsTheTree — the base contract: Known +
// Orphans == Files, the orphan PATHS are the ones a sweep would unlink,
// and a dot-directory is never ours to look inside (a `.Trashes/` full of
// sidecars is files an operator put in the Trash to get back).
func TestTakeSidecarInventoryPartitionsTheTree(t *testing.T) {
	root := t.TempDir()
	paths := seedTree(t, root,
		"Artist/Album/01.flac.upscaled-v2-176400-24.flac",
		"Artist/Album/02.flac.upscaled-v2-176400-24.flac",
		"Artist/Album/03.flac.upscaled-v2-176400-24.flac",
		".Trashes/501/deleted.flac.upscaled-v2-176400-24.flac",
	)
	inv, err := TakeSidecarInventory(context.Background(), root, knownOf(paths[0]), SidecarInventoryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if inv.Files != 3 || inv.Known != 1 || inv.Orphans != 2 {
		t.Fatalf("files=%d known=%d orphans=%d, want 3/1/2 (the dot-directory's file is not classified at all)",
			inv.Files, inv.Known, inv.Orphans)
	}
	if inv.Known+inv.Orphans != inv.Files {
		t.Errorf("Known+Orphans=%d does not partition Files=%d", inv.Known+inv.Orphans, inv.Files)
	}
	got := map[string]bool{}
	for _, p := range inv.OrphanPaths {
		got[p] = true
	}
	if !got[paths[1]] || !got[paths[2]] || len(got) != 2 {
		t.Errorf("OrphanPaths = %v, want exactly the two unreferenced sidecars", inv.OrphanPaths)
	}
	if got[paths[3]] {
		t.Error("a file under a dot-directory is in the deletion list")
	}
	if inv.Truncated || inv.Unreadable != 0 {
		t.Errorf("truncated=%v unreadable=%d on a clean tree", inv.Truncated, inv.Unreadable)
	}
}

// TestTakeSidecarInventoryKeepsScratchOutOfTheRatio — a half-written
// `.tmp` is the sweep's own litter, never the operator's data. Counting it
// as an orphan would let a crashed run trip the mass-orphan guard on the
// next one, which is the sweep refusing to clean up after itself.
func TestTakeSidecarInventoryKeepsScratchOutOfTheRatio(t *testing.T) {
	root := t.TempDir()
	seedTree(t, root, "a.waveform.bin", "b.waveform.bin.tmp", "c.waveform.bin.tmp")
	// Consider is nil — accept every file — so Scratch is the ONLY thing
	// keeping the two .tmp files out of the ratio. With a Consider that
	// excludes them anyway (what `analyze --gc` passes, and what the
	// variants sweeps pass as ConsiderVariantSidecar since backlog B132)
	// this assertion would hold with Scratch deleted, and prove nothing.
	inv, err := TakeSidecarInventory(context.Background(), root, nil, SidecarInventoryOptions{
		Scratch: func(n string) bool { return strings.HasSuffix(n, ".waveform.bin.tmp") },
	})
	if err != nil {
		t.Fatal(err)
	}
	if inv.Files != 1 || inv.Orphans != 1 {
		t.Errorf("files=%d orphans=%d, want 1/1 — the two .tmp files are not candidates", inv.Files, inv.Orphans)
	}
	if len(inv.ScratchPaths) != 2 {
		t.Errorf("ScratchPaths=%v, want both .tmp files (their caller removes them unconditionally)", inv.ScratchPaths)
	}
	for _, p := range inv.OrphanPaths {
		if strings.HasSuffix(p, ".tmp") {
			t.Errorf("a scratch file is in the deletion RATIO as an orphan: %s", p)
		}
	}
}

// TestTakeSidecarInventoryBudgetScopesTheAnswer — a reporting caller may
// cap the walk; the cap must be visible in the result, because an answer
// from part of a tree presented as an answer about the tree is the
// confident-wrong-answer shape.
//
// The budget counts TRAVERSED entries, so Files lands BELOW it by however
// many directories the walk crossed. That is the point: the cap is a
// wall-clock bound and a directory costs the same as a file.
func TestTakeSidecarInventoryBudgetScopesTheAnswer(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 30; i++ {
		seedTree(t, root, fmt.Sprintf("d/%02d.flac", i))
	}
	inv, err := TakeSidecarInventory(context.Background(), root, nil, SidecarInventoryOptions{
		MaxEntries: 10, MaxOrphanPaths: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !inv.Truncated {
		t.Error("a walk stopped at its budget must say so")
	}
	// Ten entries: the root, the `d` directory, and eight files.
	if inv.Files != 8 {
		t.Errorf("files=%d, want 8 — the budget of 10 also paid for the root and `d`", inv.Files)
	}
	if len(inv.OrphanPaths) != 3 {
		t.Errorf("OrphanPaths=%d, want the MaxOrphanPaths cap of 3 while Orphans counts %d", len(inv.OrphanPaths), inv.Orphans)
	}
	if inv.Orphans != inv.Files {
		t.Errorf("orphans=%d files=%d: every classified file here is unreferenced", inv.Orphans, inv.Files)
	}
}

// TestTakeSidecarInventoryBudgetCountsWhatItDidNotClassify is the finding
// itself. Gated on inv.Files, the cap bounded only the files Consider
// accepted — so a tree of directories, of ignored files, or of scratch
// files walked without limit under a probe documented as bounded, and the
// guarantee held only because both of today's callers happen to pass a nil
// Consider. `/api/doctor` runs on a settings-page render; an unbounded
// walk there is the cost the budget exists to cap. (CodeRabbit on #940.)
func TestTakeSidecarInventoryBudgetCountsWhatItDidNotClassify(t *testing.T) {
	for _, c := range []struct {
		name string
		seed func(root string)
		opts SidecarInventoryOptions
	}{
		{
			name: "files Consider rejects",
			seed: func(root string) {
				for i := 0; i < 200; i++ {
					seedTree(t, root, fmt.Sprintf("notes/%03d.txt", i))
				}
			},
			opts: SidecarInventoryOptions{
				Consider:   func(n string) bool { return strings.HasSuffix(n, ".flac") },
				MaxEntries: 20,
			},
		},
		{
			name: "scratch files",
			seed: func(root string) {
				for i := 0; i < 200; i++ {
					seedTree(t, root, fmt.Sprintf("tmp/%03d.waveform.bin.tmp", i))
				}
			},
			opts: SidecarInventoryOptions{
				Consider:   func(n string) bool { return strings.HasSuffix(n, ".waveform.bin") },
				Scratch:    func(n string) bool { return strings.HasSuffix(n, ".tmp") },
				MaxEntries: 20,
			},
		},
		{
			name: "directories",
			seed: func(root string) {
				for i := 0; i < 200; i++ {
					if err := os.MkdirAll(filepath.Join(root, fmt.Sprintf("a%03d", i)), 0o755); err != nil {
						t.Fatal(err)
					}
				}
			},
			opts: SidecarInventoryOptions{MaxEntries: 20},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			c.seed(root)
			inv, err := TakeSidecarInventory(context.Background(), root, nil, c.opts)
			if err != nil {
				t.Fatal(err)
			}
			if !inv.Truncated {
				t.Fatalf("the walk crossed 200 entries under a budget of %d without truncating: %+v",
					c.opts.MaxEntries, inv)
			}
			// ...and the budget must not have been spent on classification
			// it never did: Files stays the count of classified files.
			if inv.Files > c.opts.MaxEntries {
				t.Errorf("files=%d exceeds the budget", inv.Files)
			}
			if len(inv.ScratchPaths) > c.opts.MaxEntries {
				t.Errorf("scratch=%d exceeds the budget", len(inv.ScratchPaths))
			}
		})
	}
}

// TestTakeSidecarInventoryRefusesAnEmptyRoot — the refusal comes before
// resolveSidecarRoot, and filepath.EvalSymlinks("") is ".", the process
// working directory, so without it an inventory of "" would be an
// inventory of the cwd, handed to something that unlinks. The reason this
// gave before, that WalkDir("") walks the working directory, is false:
// WalkDir("") reports ENOENT.
func TestTakeSidecarInventoryRefusesAnEmptyRoot(t *testing.T) {
	if _, err := TakeSidecarInventory(context.Background(), "", nil, SidecarInventoryOptions{}); err == nil {
		t.Fatal("an empty root was accepted")
	}
}

// TestTakeSidecarInventoryTreatsAMissingRootAsNothingToDo — a bridge that
// never transcoded anything has no directory, and both sweeps have always
// read that as a clean no-op rather than an error.
func TestTakeSidecarInventoryTreatsAMissingRootAsNothingToDo(t *testing.T) {
	inv, err := TakeSidecarInventory(context.Background(), filepath.Join(t.TempDir(), "never-made"), nil, SidecarInventoryOptions{})
	if err != nil {
		t.Fatalf("a missing root is an error: %v", err)
	}
	if inv.Files != 0 || inv.Orphans != 0 {
		t.Errorf("a missing root produced %+v", inv)
	}
}

// TestTakeSidecarInventoryCountsADirectoryItCannotRead — an unreadable
// subtree is absent from every count and from the deletion list, and the
// inventory reports it rather than failing the walk. Whether a sweep may
// go on over part of a tree is the sweep's decision: the background one
// refuses (TestOrphanSidecarSweeperRefusesAWalkThatCouldNotReadPartOfTheTree),
// since a count taken over part of the tree can pass a mass-orphan check
// the whole would fail. A report built from part of a tree has to say so.
func TestTakeSidecarInventoryCountsADirectoryItCannotRead(t *testing.T) {
	skipWhereModesDenyNothing(t)
	root := t.TempDir()
	seedTree(t, root, "ok/a.flac", "locked/b.flac")
	locked := filepath.Join(root, "locked")
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	inv, err := TakeSidecarInventory(context.Background(), root, nil, SidecarInventoryOptions{})
	if err != nil {
		t.Fatalf("an unreadable subdirectory aborted the walk: %v", err)
	}
	if inv.Unreadable != 1 || inv.UnlistedDirs != 1 {
		t.Errorf("unreadable=%d unlistedDirs=%d, want 1 and 1: a directory it could not list is the unbounded kind",
			inv.Unreadable, inv.UnlistedDirs)
	}
	if inv.Files != 1 {
		t.Errorf("files=%d, want only the readable one — the locked subtree is absent from every count", inv.Files)
	}
	for _, p := range inv.OrphanPaths {
		if strings.Contains(p, "locked") {
			t.Errorf("a file the walk could not see is in the deletion list: %s", p)
		}
	}
}

// TestTakeSidecarInventoryHonoursCancellation — the `--gc` walks map a
// cancelled context onto "interrupted", not onto a failed sweep.
func TestTakeSidecarInventoryHonoursCancellation(t *testing.T) {
	root := t.TempDir()
	seedTree(t, root, "a.flac", "b.flac")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := TakeSidecarInventory(ctx, root, nil, SidecarInventoryOptions{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v, want context.Canceled", err)
	}
}

// TestMassOrphanRefusalDecidesOnTheTreeNotTheCatalog is the guard's truth
// table. Each row names the shape it stands for; the field-report row is
// the one the whole thing exists for.
func TestMassOrphanRefusalDecidesOnTheTreeNotTheCatalog(t *testing.T) {
	cases := []struct {
		name                         string
		orphans, files, rows, maxPct int
		refuse                       bool
	}{
		{"the 2026-09-20 aftermath: 200 fresh rows over a stranded tree", 10048, 10248, 200, 20, true},
		{"the field report at its worst: nothing left of the catalog", 10248, 10248, 0, 20, true},
		{"a naming-scheme change leaves one old file per current row", 5000, 10000, 5000, 20, false},
		{"an interrupted bulk delete, half the library gone", 4000, 9000, 5000, 20, false},
		{"one more orphan than rows, but under the floor", 9, 12, 3, 20, false},
		{"at the floor, and more orphans than rows", 10, 12, 3, 20, true},
		{"more orphans than rows but a small share of the tree", 11, 1000, 10, 20, false},
		{"maxPct 100 disables the guard, as it does the reverse one", 10048, 10248, 200, 100, false},
		{"maxPct 0 refuses any mass orphan removal", 10, 10000, 3, 0, true},
		{"an empty tree decides nothing", 0, 0, 0, 20, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			reason := MassOrphanRefusal(c.orphans, c.files, c.rows, c.maxPct)
			if (reason != "") != c.refuse {
				t.Fatalf("MassOrphanRefusal(%d,%d,%d,%d) = %q, want refuse=%v",
					c.orphans, c.files, c.rows, c.maxPct, reason, c.refuse)
			}
			if !c.refuse {
				return
			}
			// The reason is what the caller's refusal is built from, so it
			// has to carry the numbers rather than just say no.
			for _, want := range []string{"referenced by no row", "row(s) the catalog holds"} {
				if !strings.Contains(reason, want) {
					t.Errorf("reason %q does not say %q", reason, want)
				}
			}
		})
	}
}

// TestMassOrphanRefusalAsksADifferentQuestionFromItsReverseTwin — the two
// guards must not be collapsed. On the incident's numbers the reverse
// guard is silent (nothing is missing; the catalog's few rows all have
// their files) and the forward one is the only thing between `--gc` and
// 254 GiB.
func TestMassOrphanRefusalAsksADifferentQuestionFromItsReverseTwin(t *testing.T) {
	dir := t.TempDir()
	seedTree(t, dir, "Artist/Album/01.flac.upscaled-v2-176400-24.flac")
	// 200 rows, none missing — MassDeleteRefusal is asked about zero.
	if reason := MassDeleteRefusal(dir, 0, 200, 20); reason != "" {
		t.Fatalf("the reverse guard fired on a healthy catalog: %q", reason)
	}
	if reason := MassOrphanRefusal(10048, 10248, 200, 20); reason == "" {
		t.Fatal("the forward guard is silent on the exact shape it exists for")
	}
}

// TestMassOrphanRefusalIsNotGatedOnTheTreeProbe records a deliberate
// asymmetry: the reverse guard consults TreeHoldsVariantSidecars to tell a
// relocation from a real deletion, and the forward one must not, because
// here the files ARE the evidence — counted, in hand, about to be
// unlinked. A tree of files that do not look like sidecars still refuses.
func TestMassOrphanRefusalIsNotGatedOnTheTreeProbe(t *testing.T) {
	if reason := MassOrphanRefusal(500, 500, 3, 20); reason == "" {
		t.Fatal("the guard consulted something other than its own counts")
	}
	// And the shared floor really is shared, so the two guards cannot
	// drift on what the smallest "mass" is.
	if massOrphanFloor != massDeleteFloor {
		t.Errorf("massOrphanFloor=%d massDeleteFloor=%d: one number, two guards", massOrphanFloor, massDeleteFloor)
	}
}

// TestSidecarInventoryUsesTheSameKnownSetAsTheSweeps — the inventory is
// only safe because a relocated catalog's canonical spellings are in the
// set it is handed. Built with KnownSidecarSet (what `--gc` and the
// background sweeper both use), a moved tree reads as fully referenced.
func TestSidecarInventoryUsesTheSameKnownSetAsTheSweeps(t *testing.T) {
	newDir := t.TempDir()
	oldDir := filepath.Join(t.TempDir(), "mnt", "bridge-variants")
	rows := make([]VariantSnapshot, 0, 4)
	for _, src := range []string{"A/Al/01.flac", "A/Al/02.flac", "B/Bl/01.flac", "B/Bl/02.flac"} {
		const id = "upscaled-v2-176400-24"
		canonical := CanonicalSidecarPath(newDir, VariantSnapshot{SourcePath: src, VariantID: id})
		seedTree(t, newDir, mustRel(t, newDir, canonical))
		rows = append(rows, VariantSnapshot{
			SourcePath:  src,
			VariantID:   id,
			SidecarPath: CanonicalSidecarPath(oldDir, VariantSnapshot{SourcePath: src, VariantID: id}),
		})
	}
	inv, err := TakeSidecarInventory(context.Background(), newDir, KnownSidecarSet(newDir, rows), SidecarInventoryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if inv.Orphans != 0 {
		t.Fatalf("a relocated catalog read as %d orphan(s): %v", inv.Orphans, inv.OrphanPaths)
	}
	// Control on the control: with the RECORDED spellings only, every
	// file of the moved tree is an orphan — the 2026-09-20 shape.
	recordedOnly := make(map[string]struct{}, len(rows))
	for _, r := range rows {
		recordedOnly[KnownSidecarKey(r.SidecarPath)] = struct{}{}
	}
	inv, err = TakeSidecarInventory(context.Background(), newDir, recordedOnly, SidecarInventoryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if inv.Orphans != 4 {
		t.Fatalf("recorded-only known set found %d orphans, want all 4 — the fixture does not reproduce the hazard", inv.Orphans)
	}
}

// TestSidecarInventoryKnowsAFileByThePathItWalked: the variants directory was
// a folder of a volume, and is now a link to the volume itself. Each row still
// records its file in that folder, where the walk finds it, and neither the
// name it is reported by nor the row's canonical path is that one. A sweep
// deletes what is not known, so the walked path has to be looked up as well.
func TestSidecarInventoryKnowsAFileByThePathItWalked(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	volume := filepath.Join(base, "volume")
	const id = "upscaled-v2-176400-24"
	var rows []VariantSnapshot
	for _, src := range []string{"A/Al/01.flac", "A/Al/02.flac", "B/Bl/01.flac"} {
		row := VariantSnapshot{SourcePath: src, VariantID: id}
		row.SidecarPath = CanonicalSidecarPath(filepath.Join(volume, "old"), row)
		seedTree(t, volume, mustRel(t, volume, row.SidecarPath))
		rows = append(rows, row)
	}
	orphan := seedTree(t, volume, "old/B/Bl/02.flac."+id+".flac")[0]
	link := filepath.Join(base, "variants")
	if err := os.Symlink(volume, link); err != nil {
		t.Skipf("symlink: %v", err)
	}

	inv, err := TakeSidecarInventory(context.Background(), link, KnownSidecarSet(link, rows),
		SidecarInventoryOptions{Consider: ConsiderVariantSidecar})
	if err != nil {
		t.Fatal(err)
	}
	if inv.Files != 4 || inv.Known != 3 || inv.Orphans != 1 {
		t.Errorf("Files/Known/Orphans = %d/%d/%d, want 4/3/1", inv.Files, inv.Known, inv.Orphans)
	}
	if len(inv.OrphanWalkedPaths) != 1 || inv.OrphanWalkedPaths[0] != orphan {
		t.Errorf("OrphanWalkedPaths = %v, want [%s]: a sweep unlinks these, and a row records every other file", inv.OrphanWalkedPaths, orphan)
	}
}

func mustRel(t *testing.T, base, p string) string {
	t.Helper()
	rel, err := filepath.Rel(base, p)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.ToSlash(rel)
}

// TestMassOrphanLowerBoundIsMonotoneAndTheRatioIsNot is the property
// behind the doctor's bounded probe: which parts of MassOrphanRefusal a
// caller may assert from a PREFIX of the tree.
//
// The lower bound is monotone — orphans only grow as the walk sees more,
// and rows is the whole catalog either way — so a prefix that satisfies
// it proves the completed walk does. The full verdict is not, and the
// second half constructs the disagreement AT THE DEFAULT THRESHOLD,
// which is what says the separation is load-bearing rather than tidy.
//
// The referenced-file count is deliberately unbounded here. An earlier
// draft restricted it to 2*rows, reasoning that a row contributes at
// most two spellings — and concluded the two terms could only disagree
// above 34%. KnownSidecarSet folds its keys while the walk counts files,
// so a case-sensitive tree can collapse any number of case-variant
// sidecars onto one row's key; the restriction was an assumption about
// the subject, written down as a measurement of it. (CodeRabbit on #940.)
func TestMassOrphanLowerBoundIsMonotoneAndTheRatioIsNot(t *testing.T) {
	// Monotone: growing the orphan count can only turn the bound ON.
	for rows := 0; rows < 40; rows++ {
		on := false
		for orphans := 0; orphans < 120; orphans++ {
			got := MassOrphanLowerBound(orphans, rows)
			if on && !got {
				t.Fatalf("MassOrphanLowerBound(%d,%d) went false after being true — not monotone", orphans, rows)
			}
			on = on || got
		}
	}

	// And the whole verdict is not, at the threshold bridges actually run —
	// taken from config rather than retyped, so that if the shipped default
	// ever moves this property is re-asked at the new one rather than
	// quietly continuing to answer about 20 (CodeRabbit on #940).
	const defaultPct = config.DefaultVariantSweepMaxDeletePercent
	type shape struct{ rows, orphans, knownTotal, knownPrefix int }
	var found *shape
	for rows := 0; rows < 20 && found == nil; rows++ {
		for orphans := massOrphanFloor; orphans < 60 && found == nil; orphans++ {
			for knownTotal := 0; knownTotal < 400 && found == nil; knownTotal++ {
				if MassOrphanRefusal(orphans, orphans+knownTotal, rows, defaultPct) != "" {
					continue // the completed walk refuses too: no divergence
				}
				for knownPrefix := 0; knownPrefix <= knownTotal; knownPrefix++ {
					if MassOrphanRefusal(orphans, orphans+knownPrefix, rows, defaultPct) != "" {
						found = &shape{rows, orphans, knownTotal, knownPrefix}
						break
					}
				}
			}
		}
	}
	if found == nil {
		t.Fatal("no prefix/completed disagreement at the default threshold — if that is now a THEOREM " +
			"rather than an accident, the doctor could claim a verdict from a truncated walk again; " +
			"prove it before relaxing anything")
	}
	// The lower bound holds on that same shape, which is why the check can
	// keep warning about a lost index while withholding the verdict.
	if !MassOrphanLowerBound(found.orphans, found.rows) {
		t.Errorf("the divergent shape %+v does not satisfy the monotone half", *found)
	}
	t.Logf("prefix says refuse, completed says proceed, at pct=%d: %+v", defaultPct, *found)
}

// TestSidecarInventoryResolvesASymlinkedRoot.
//
// filepath.WalkDir Lstats its root and follows no link, so a variants
// directory that is itself a symlink — `/srv/variants -> /mnt/vol/…`,
// the ordinary mountpoint alias — arrives at the callback as ONE
// non-directory entry and the walk ends there. A nil Consider counts
// that entry: it is missed by the known set and appended to OrphanPaths,
// and a forward sweep unlinks the variants directory itself. `upscale
// --gc` passed nil until backlog B132; it now passes
// ConsiderVariantSidecar, and the resolve stays because an unresolved
// root hides the renditions under it. One orphan is below the
// mass-orphan floor of ten, so no guard can see it, and `bridge doctor`
// reports it as reclaimable and names `bridge upscale --gc` in the hint.
//
// TreeHoldsVariantSidecars resolved its root for exactly this reason in
// #937; #940's shared walker — the one that DELETES — did not get it.
//
// The assertion that matters is the one on OrphanPaths: a count alone
// would be satisfied by "1 orphan", which is what the bug produces.
func TestSidecarInventoryResolvesASymlinkedRoot(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	paths := seedTree(t, real,
		"Artist/Album/01.flac.upscaled-v2-176400-24.flac",
		"Artist/Album/02.flac.upscaled-v2-176400-24.flac",
	)
	link := filepath.Join(base, "variants")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlink: %v", err)
	}

	// The known set is in the CONFIGURED spelling, the way
	// KnownSidecarSet builds it — recorded sidecar_path plus
	// CanonicalSidecarPath(variantsDir, …), neither symlink-resolved.
	known := knownOf(filepath.Join(link, "Artist", "Album", filepath.Base(paths[0])))

	inv, err := TakeSidecarInventory(context.Background(), link, known, SidecarInventoryOptions{})
	if err != nil {
		t.Fatalf("TakeSidecarInventory through a symlinked root: %v", err)
	}
	for _, p := range inv.OrphanPaths {
		if filepath.Clean(p) == filepath.Clean(link) {
			t.Fatalf("the variants directory itself is listed as an orphan (%s) — "+
				"the forward sweep would os.Remove the mountpoint alias", p)
		}
	}
	if inv.Files != 2 || inv.Known != 1 || inv.Orphans != 1 {
		t.Fatalf("Files/Known/Orphans = %d/%d/%d, want 2/1/1 — the walk did not descend through the link",
			inv.Files, inv.Known, inv.Orphans)
	}
	// Reported under the CONFIGURED root: the known set keys that way, so
	// emitting resolved paths would miss every entry in it and classify a
	// healthy tree as orphans.
	want := filepath.Join(link, "Artist", "Album", filepath.Base(paths[1]))
	if len(inv.OrphanPaths) != 1 || inv.OrphanPaths[0] != want {
		t.Fatalf("OrphanPaths = %v, want [%s] in the configured spelling", inv.OrphanPaths, want)
	}
}

// TestSidecarInventoryPairsEveryListedPathWithTheOneItWalked pins the
// pairing every sweep unlinks by: OrphanWalkedPaths[i] and
// ScratchWalkedPaths[i] are the files OrphanPaths[i] and ScratchPaths[i]
// name, as the walk visited them under the RESOLVED root. Through a
// symlinked root the two spellings differ, and that is the case the
// pairing exists for: a sweep that unlinks the configured spelling after
// the link was repointed reaches a tree the walk never counted
// (CodeRabbit on #1063).
func TestSidecarInventoryPairsEveryListedPathWithTheOneItWalked(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "real")
	seedTree(t, target, "Artist/Album/one.flac", "Artist/Album/two.flac", "Artist/Album/three.flac.tmp")
	link := filepath.Join(base, "variants")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink: %v", err)
	}
	resolved, err := filepath.EvalSymlinks(link)
	if err != nil {
		t.Fatal(err)
	}

	inv, err := TakeSidecarInventory(context.Background(), link, knownOf(), SidecarInventoryOptions{
		Consider: func(name string) bool { return strings.HasSuffix(name, ".flac") },
		Scratch:  func(name string) bool { return strings.HasSuffix(name, ".tmp") },
	})
	if err != nil {
		t.Fatalf("TakeSidecarInventory through a symlinked root: %v", err)
	}
	for _, c := range []struct {
		name           string
		listed, walked []string
		want           int
	}{
		{"orphans", inv.OrphanPaths, inv.OrphanWalkedPaths, 2},
		{"scratch", inv.ScratchPaths, inv.ScratchWalkedPaths, 1},
	} {
		if len(c.listed) != c.want || len(c.walked) != c.want {
			t.Fatalf("%s: %d listed and %d walked, want %d of each", c.name, len(c.listed), len(c.walked), c.want)
		}
		for i, p := range c.listed {
			rel, ok := strings.CutPrefix(p, link+string(filepath.Separator))
			if !ok {
				t.Fatalf("%s: listed %s is not under the configured root %s", c.name, p, link)
			}
			if want := filepath.Join(resolved, rel); c.walked[i] != want {
				t.Errorf("%s: walked[%d] = %s, want %s, the file listed as %s under the resolved root",
					c.name, i, c.walked[i], want, p)
			}
		}
	}
}

// TestSidecarInventoryTreatsADanglingRootAsNothingToDo — the error path
// of the fix above, pinned rather than assumed.
//
// EvalSymlinks fails with ENOENT on a dangling link exactly as it does
// on a missing directory, and both mean the same thing here: there is no
// tree to classify. What must NOT happen is a fall back to walking the
// unresolved path, which reproduces the defect precisely — one
// non-directory entry, classified as an orphan, unlinked.
func TestSidecarInventoryTreatsADanglingRootAsNothingToDo(t *testing.T) {
	base := t.TempDir()
	link := filepath.Join(base, "variants")
	if err := os.Symlink(filepath.Join(base, "never-mounted"), link); err != nil {
		t.Skipf("symlink: %v", err)
	}
	inv, err := TakeSidecarInventory(context.Background(), link, nil, SidecarInventoryOptions{})
	if err != nil {
		t.Fatalf("a dangling root is nothing to do, not an error: %v", err)
	}
	if inv.Files != 0 || inv.Orphans != 0 || len(inv.OrphanPaths) != 0 {
		t.Fatalf("inventory = %+v, want empty — the dangling link must not be classified as a file", inv)
	}
}

// TestSidecarInventorySkipsASymlinkedDirectory — the same hazard one
// level down, and the reason the fix is not only about the root.
//
// WalkDir does not descend into a symlinked subdirectory either, so an
// album an operator parked on another volume arrives as a single
// non-directory entry. A nil Consider counts that as an orphan, and
// unlinking it takes the whole subtree's only reference. The variants
// sweep's ConsiderVariantSidecar rejects a name that is not a rendition;
// the walk skips the link either way.
// Skipped rather than followed: descending raises the cycle question,
// and the files under it are not this tree's to reclaim.
func TestSidecarInventorySkipsASymlinkedDirectory(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "variants")
	seedTree(t, root, "Artist/Album/01.flac.upscaled-v2-176400-24.flac")
	elsewhere := filepath.Join(base, "other-volume", "Album")
	seedTree(t, elsewhere, "09.flac.upscaled-v2-176400-24.flac")
	if err := os.Symlink(elsewhere, filepath.Join(root, "Artist", "Parked")); err != nil {
		t.Skipf("symlink: %v", err)
	}

	inv, err := TakeSidecarInventory(context.Background(), root, nil, SidecarInventoryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range inv.OrphanPaths {
		if strings.HasSuffix(filepath.Clean(p), filepath.Join("Artist", "Parked")) {
			t.Fatalf("a symlinked album directory is listed as an orphan (%s) — "+
				"the forward sweep would unlink the only reference to its subtree", p)
		}
	}
	if inv.Files != 1 {
		t.Fatalf("Files = %d, want 1 — only the real sidecar is a candidate", inv.Files)
	}
}

// TestSidecarInventoryCountsASymlinkItCannotStat.
//
// The symlink-skip added in round 1 asked os.Stat and treated ANY
// failure as "not a directory", so a link whose target sits behind a
// permission wall fell through to orphan classification and the forward
// sweep would os.Remove the only reference to that subtree.
//
// A DANGLING link still falls through on purpose — it is junk in this
// tree and reclaiming it is the sweep's job. The distinction is between
// "the target is not there" and "I could not find out", and only the
// second is a reason to leave it alone. (CodeRabbit Major on #959.)
func TestSidecarInventoryCountsASymlinkItCannotStat(t *testing.T) {
	skipWhereModesDenyNothing(t)
	base := t.TempDir()
	root := filepath.Join(base, "variants")
	seedTree(t, root, "Artist/Album/01.flac.upscaled-v2-176400-24.flac")

	blocked := filepath.Join(base, "blocked")
	if err := os.MkdirAll(filepath.Join(blocked, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "Artist", "Parked")
	if err := os.Symlink(filepath.Join(blocked, "sub"), link); err != nil {
		t.Skipf("symlink: %v", err)
	}
	if err := os.Chmod(blocked, 0o000); err != nil {
		t.Skipf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(blocked, 0o755) })
	if _, err := os.Stat(link); err == nil {
		t.Skip("this user can stat through a 0000 directory — the fixture cannot reproduce the state")
	}

	inv, err := TakeSidecarInventory(context.Background(), root, nil, SidecarInventoryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range inv.OrphanPaths {
		if filepath.Clean(p) == filepath.Clean(link) {
			t.Fatalf("a symlink the walk could not stat is listed as an orphan (%s) — "+
				"the forward sweep would remove the only reference to its subtree", p)
		}
	}
	if inv.Unreadable != 1 {
		t.Errorf("Unreadable = %d, want 1 — an entry that could not be resolved is reported, not classified", inv.Unreadable)
	}
	if inv.UnlistedDirs != 0 {
		t.Errorf("UnlistedDirs = %d, want 0 — a link the walk could not stat is at most one file, never an unlisted directory",
			inv.UnlistedDirs)
	}
	if inv.Files != 1 {
		t.Errorf("Files = %d, want 1 — only the real sidecar is a candidate", inv.Files)
	}
}

// fakeFileInfo is the minimum fs.FileInfo classifyWalkEntry reads: it
// asks IsDir() and nothing else.
type fakeFileInfo struct {
	fs.FileInfo
	dir bool
}

func (f fakeFileInfo) IsDir() bool { return f.dir }

// TestClassifyWalkEntryHandlesAWindowsJunction.
//
// The symlink skip added in #959 tested the ModeSymlink BIT, and the
// shape that matters most on Windows does not carry it. Since Go 1.23's
// winsymlink change, os.Lstat gives a name-surrogate reparse point
// ModeIrregular and withholds ModeDir, so a directory JUNCTION
// (`mklink /J`, IO_REPARSE_TAG_MOUNT_POINT) reports IsDir() false with
// no ModeSymlink bit — it fell through every arm and a nil Consider
// (what `upscale --gc` passed until backlog B132) made it an orphan
// FILE. A junction is the ORDINARY way
// to park an album on another volume there: a real symlink needs a
// privilege a service account usually does not have. One junction is
// below the mass-orphan floor of ten, so no guard could see it, and
// os.Remove takes the junction while the target's files stay behind
// with nothing pointing at them.
//
// Driven as (mode, stat) because the Windows shape cannot be built on
// any other platform, and a test that skips everywhere but one CI leg
// looks exactly like one that passed.
func TestClassifyWalkEntryHandlesAWindowsJunction(t *testing.T) {
	dir := func() (fs.FileInfo, error) { return fakeFileInfo{dir: true}, nil }
	file := func() (fs.FileInfo, error) { return fakeFileInfo{}, nil }
	dangling := func() (fs.FileInfo, error) { return nil, fs.ErrNotExist }
	walled := func() (fs.FileInfo, error) { return nil, fs.ErrPermission }

	for _, tc := range []struct {
		name string
		mode fs.FileMode
		stat func() (fs.FileInfo, error)
		want walkEntryVerdict
	}{
		// The live defect: a Windows junction to a directory.
		{"junction to a directory", fs.ModeIrregular, dir, walkEntrySkip},
		{"junction to a file", fs.ModeIrregular, file, walkEntryClassify},
		{"junction that cannot be stat'd", fs.ModeIrregular, walled, walkEntryUnreadable},
		// The cases #959 already covered, unchanged.
		{"symlink to a directory", fs.ModeSymlink, dir, walkEntrySkip},
		{"symlink to a file", fs.ModeSymlink, file, walkEntryClassify},
		{"dangling symlink", fs.ModeSymlink, dangling, walkEntryClassify},
		{"symlink behind a permission wall", fs.ModeSymlink, walled, walkEntryUnreadable},
		// The other non-regular POSIX kinds stat to themselves, so the
		// wider test must not change what they were.
		{"a named pipe", fs.ModeNamedPipe, file, walkEntryClassify},
		{"a socket", fs.ModeSocket, file, walkEntryClassify},
		{"a device node", fs.ModeDevice, file, walkEntryClassify},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyWalkEntry(tc.mode, tc.stat); got != tc.want {
				t.Errorf("classifyWalkEntry(%v) = %d, want %d", tc.mode, got, tc.want)
			}
		})
	}

	// A plain file never pays for a stat: this runs once per entry on a
	// tree that can hold 100k of them, and WalkDir's Lstat has already
	// said what it is.
	statted := false
	if got := classifyWalkEntry(0, func() (fs.FileInfo, error) {
		statted = true
		return fakeFileInfo{}, nil
	}); got != walkEntryClassify || statted {
		t.Errorf("a regular file: verdict %d, statted %v — want classify with no stat", got, statted)
	}
}

// TestCheckPairedRefusesListsThatDoNotPairUp pins the check each deleting
// sweep makes before it unlinks anything (Gemini on #1063): every listed
// path has its walked path beside it, orphans and scratch alike, or the
// inventory is refused with ErrUnpairedInventory. An inventory
// TakeSidecarInventory returned always passes, capped or not, which the
// real walks at the end check.
func TestCheckPairedRefusesListsThatDoNotPairUp(t *testing.T) {
	for _, tc := range []struct {
		name string
		inv  SidecarInventory
		ok   bool
	}{
		{"nothing listed", SidecarInventory{}, true},
		{"orphans paired", SidecarInventory{OrphanPaths: []string{"a", "b"}, OrphanWalkedPaths: []string{"A", "B"}}, true},
		{"scratch paired", SidecarInventory{ScratchPaths: []string{"t"}, ScratchWalkedPaths: []string{"T"}}, true},
		{"an orphan with no walked path", SidecarInventory{OrphanPaths: []string{"a", "b"}, OrphanWalkedPaths: []string{"A"}}, false},
		{"a walked path with no orphan", SidecarInventory{OrphanPaths: []string{"a"}, OrphanWalkedPaths: []string{"A", "B"}}, false},
		{"orphans listed and none walked", SidecarInventory{OrphanPaths: []string{"a"}}, false},
		{"scratch listed and none walked", SidecarInventory{ScratchPaths: []string{"t"}}, false},
		{"scratch walked and none listed", SidecarInventory{ScratchWalkedPaths: []string{"T"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.inv.CheckPaired()
			switch {
			case tc.ok && err != nil:
				t.Errorf("a paired inventory was refused: %v", err)
			case !tc.ok && !errors.Is(err, ErrUnpairedInventory):
				t.Errorf("CheckPaired() = %v, want ErrUnpairedInventory", err)
			}
		})
	}

	root := t.TempDir()
	seedTree(t, root, "a/x.flac", "a/y.flac", "b/z.flac", "b/half.flac.tmp")
	isScratch := func(name string) bool { return strings.HasSuffix(name, ".tmp") }
	for _, limit := range []int{0, 1} {
		inv, err := TakeSidecarInventory(context.Background(), root, nil, SidecarInventoryOptions{
			Scratch:        isScratch,
			MaxOrphanPaths: limit,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(inv.OrphanPaths) == 0 || len(inv.ScratchPaths) == 0 {
			t.Fatalf("MaxOrphanPaths=%d: the fixture listed %d orphan(s) and %d scratch file(s), want some of each",
				limit, len(inv.OrphanPaths), len(inv.ScratchPaths))
		}
		if err := inv.CheckPaired(); err != nil {
			t.Errorf("MaxOrphanPaths=%d: an inventory TakeSidecarInventory returned was refused: %v", limit, err)
		}
	}
}

// TestEmptyCatalogOrphansCountsOnlyWhatAnEmptyCatalogPutsAtRisk — the one
// rule the three empty-catalog refusals decide by (the background sweep's,
// `upscale --gc`'s and `analyze --gc`'s). With an empty known set, every
// file the walk classified is an orphan and each entry it could not stat is
// weighed as one more; a directory it could not list, a scratch file and a
// file its Consider rejects are not. A known set with anything in it is
// never this rule's business.
func TestEmptyCatalogOrphansCountsOnlyWhatAnEmptyCatalogPutsAtRisk(t *testing.T) {
	for _, c := range []struct {
		name                     string
		inv                      SidecarInventory
		known                    int
		wantOrphans, wantUnstatd int
	}{
		{"files it would remove", SidecarInventory{Files: 12, Orphans: 12}, 0, 12, 0},
		{"one file, below the mass-orphan floor", SidecarInventory{Files: 1, Orphans: 1}, 0, 1, 0},
		{"an entry the walk could not stat", SidecarInventory{Unreadable: 1}, 0, 1, 1},
		{"a directory the walk could not list", SidecarInventory{Unreadable: 1, UnlistedDirs: 1}, 0, 0, 0},
		{"both, with a file in view", SidecarInventory{Files: 2, Orphans: 2, Unreadable: 3, UnlistedDirs: 1}, 0, 4, 2},
		{"scratch only", SidecarInventory{ScratchPaths: []string{"a.tmp"}, ScratchWalkedPaths: []string{"a.tmp"}}, 0, 0, 0},
		{"nothing", SidecarInventory{}, 0, 0, 0},
		{"a hand-built inventory with more unlisted directories than unreadable entries", SidecarInventory{Files: 1, Orphans: 1, UnlistedDirs: 2}, 0, 1, 0},
		{"a known set with anything in it", SidecarInventory{Files: 12, Orphans: 12, Unreadable: 1}, 1, 0, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			orphans, unstatted := EmptyCatalogOrphans(c.inv, c.known)
			if orphans != c.wantOrphans || unstatted != c.wantUnstatd {
				t.Errorf("EmptyCatalogOrphans = (%d, %d), want (%d, %d)", orphans, unstatted, c.wantOrphans, c.wantUnstatd)
			}
		})
	}

	// Over a real walk: empty folders, a file the Consider rejects, a
	// scratch file and a pruned dot-directory's sidecar put nothing at risk;
	// one sidecar does.
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "Artist", "Album"), 0o755); err != nil {
		t.Fatal(err)
	}
	seedTree(t, root, ".DS_Store", "Artist/cover.jpg", "Artist/Album/half.flac.upscaled-v2-176400-24.flac.tmp",
		".Trashes/501/Album/01.flac.upscaled-v2-176400-24.flac")
	opts := SidecarInventoryOptions{
		Consider: ConsiderVariantSidecar,
		Scratch:  func(name string) bool { return strings.HasSuffix(name, ".tmp") },
	}
	inv, err := TakeSidecarInventory(context.Background(), root, map[string]struct{}{}, opts)
	if err != nil {
		t.Fatal(err)
	}
	if orphans, _ := EmptyCatalogOrphans(inv, 0); orphans != 0 {
		t.Errorf("a tree holding nothing the sweep removes: %d orphan(s), want 0 (inventory %+v)", orphans, inv)
	}
	seedTree(t, root, "Artist/Album/01.flac.upscaled-v2-176400-24.flac")
	if inv, err = TakeSidecarInventory(context.Background(), root, map[string]struct{}{}, opts); err != nil {
		t.Fatal(err)
	}
	if orphans, _ := EmptyCatalogOrphans(inv, 0); orphans != 1 {
		t.Errorf("one sidecar beside them: %d orphan(s), want 1", orphans)
	}
}
