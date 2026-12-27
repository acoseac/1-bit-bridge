//go:build !windows
// +build !windows

package manifest

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// TestScannerSparesTracksUnderWalkErrorSubtree pins the contract added
// by PR #N: a transient WalkDir error during a scan must NOT result in
// `DeleteTrack` for paths under the affected subtree. Pre-fix, a
// single permission flap or NAS drop wiped every track in the
// affected directory from the manifest — files on disk were untouched
// but the bridge served an empty/partial library until the next clean
// rescan.
//
// We simulate the failure by `chmod 0` on a subtree mid-scan. WalkDir
// surfaces an EACCES via the err callback, the walker records the
// affected subtree, and the deletion pass spares its tracks. The
// healthy sibling subtree still gets its missing tracks deleted to
// prove the spare doesn't over-suppress legitimate deletions.
//
// `//go:build !windows` because chmod 0 doesn't reliably block dir
// reads on Windows; the equivalent Windows test would need an ACL
// API we don't import.
func TestScannerSparesTracksUnderWalkErrorSubtree(t *testing.T) {
	root := t.TempDir()
	// Two sibling subtrees, each with one track.
	healthy := filepath.Join(root, "healthy")
	flaky := filepath.Join(root, "flaky")
	for _, sub := range []string{healthy, flaky} {
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	healthyTrack := filepath.Join(healthy, "h.flac")
	flakyTrack := filepath.Join(flaky, "f.flac")
	for _, p := range []string{healthyTrack, flakyTrack} {
		if err := os.WriteFile(p, []byte("not-a-real-flac"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	s, err := OpenStore(filepath.Join(t.TempDir(), "bridge.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	sc := NewScanner([]string{root}, s, "")

	// First scan: both tracks land in the manifest.
	if _, err := sc.Scan(context.Background()); err != nil {
		t.Fatalf("first scan: %v", err)
	}
	for _, p := range []string{"healthy/h.flac", "flaky/f.flac"} {
		got, _ := s.GetTrack(context.Background(), p)
		if got == nil {
			t.Fatalf("first scan didn't index %q", p)
		}
	}

	// Now simulate a transient I/O error on the `flaky` subtree by
	// removing read permission. The track on disk is unchanged, but
	// WalkDir's err callback fires when the walker tries to descend.
	if err := os.Chmod(flaky, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(flaky, 0o755) })

	// Second scan: the flaky subtree is unreadable, the healthy one
	// is fine. Pre-fix this would DeleteTrack the flaky entry.
	if _, err := sc.Scan(context.Background()); err != nil {
		t.Fatalf("second scan: %v", err)
	}
	if got, _ := s.GetTrack(context.Background(), "flaky/f.flac"); got == nil {
		t.Errorf("flaky/f.flac was wiped from manifest after a transient walk error — regression of PR #N's deletion-pass guard")
	}
	if got, _ := s.GetTrack(context.Background(), "healthy/h.flac"); got == nil {
		t.Errorf("healthy/h.flac was wiped (it should still be present — sibling subtree wasn't affected)")
	}
}

// TestScannerSparesFoldersUnderWalkErrorSubtree mirrors the track-
// sparing contract for folders: a directory whose walk hit a
// transient I/O error must not have its folder row reaped this
// pass. Without this, a single permission flap on a NAS subtree
// would empty the folders table for that subtree and trigger a full
// re-walk on the next clean scan to repopulate.
func TestScannerSparesFoldersUnderWalkErrorSubtree(t *testing.T) {
	root := t.TempDir()
	healthy := filepath.Join(root, "healthy")
	flaky := filepath.Join(root, "flaky")
	for _, sub := range []string{healthy, flaky} {
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sub, "song.flac"), []byte("not-a-real-flac"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	s, err := OpenStore(filepath.Join(t.TempDir(), "bridge.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sc := NewScanner([]string{root}, s, "")

	if _, err := sc.Scan(context.Background()); err != nil {
		t.Fatalf("first scan: %v", err)
	}
	folders, _ := s.FolderPaths(context.Background())
	for _, want := range []string{"flaky", "healthy"} {
		found := false
		for _, p := range folders {
			if p == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("first scan didn't index %q (got %v)", want, folders)
		}
	}

	// chmod 0 on flaky — WalkDir's err callback fires when descending.
	if err := os.Chmod(flaky, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(flaky, 0o755) })

	if _, err := sc.Scan(context.Background()); err != nil {
		t.Fatalf("second scan: %v", err)
	}
	folders, _ = s.FolderPaths(context.Background())
	flakyStillThere := false
	for _, p := range folders {
		if p == "flaky" {
			flakyStillThere = true
			break
		}
	}
	if !flakyStillThere {
		t.Errorf("flaky folder row was wiped after a transient walk error — folder-sparing guard regressed (got %v)", folders)
	}
}

// TestScannerStillDeletesTracksUnderHealthySubtree pins the OTHER
// half of the contract: the spare must NOT over-suppress. A track
// genuinely removed from a healthy subtree (no walk error in scope)
// is still cleared from the manifest on the next scan.
func TestScannerStillDeletesTracksUnderHealthySubtree(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "albums"), 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "albums", "song.flac")
	if err := os.WriteFile(target, []byte("not-a-real-flac"), 0o644); err != nil {
		t.Fatal(err)
	}

	s, err := OpenStore(filepath.Join(t.TempDir(), "bridge.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	sc := NewScanner([]string{root}, s, "")

	if _, err := sc.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetTrack(context.Background(), "albums/song.flac"); got == nil {
		t.Fatal("first scan didn't index albums/song.flac")
	}

	// Genuinely remove the file. No walk error this pass — the
	// deletion pass should clean the row.
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}

	if _, err := sc.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetTrack(context.Background(), "albums/song.flac"); got != nil {
		t.Error("legitimately-removed track still in manifest — the spare-on-walk-error guard is over-suppressing")
	}
}

// TestIsUnderErroredSubtree pins the prefix-matching contract for the
// helper: the trailing-slash guard preventing "foo-other" from
// matching "foo", AND the root-level normalization where relPath
// returns "." for the root itself (qodo + gemini bot review on
// PR #N).
func TestIsUnderErroredSubtree(t *testing.T) {
	cases := []struct {
		name string
		path string
		subs []string
		want bool
	}{
		{"empty subtree set", "albums/song.flac", nil, false},
		{"exact match", "albums", []string{"albums"}, true},
		{"under match", "albums/song.flac", []string{"albums"}, true},
		{"deep under match", "albums/2024/song.flac", []string{"albums"}, true},
		{"sibling false match", "albums-other/song.flac", []string{"albums"}, false},
		{"unrelated", "music/song.flac", []string{"albums"}, false},
		{"multi-subtree, hit", "flaky/song.flac", []string{"healthy", "flaky"}, true},
		{"multi-subtree, miss", "other/song.flac", []string{"healthy", "flaky"}, false},

		// Root-level error normalization. `relPath(root, root, false)`
		// returns "." which without normalization wouldn't prefix-
		// match any track path. A whole-library outage (root
		// unreachable) MUST spare every track.
		{"root-level dot spares single-segment path", "song.flac", []string{"."}, true},
		{"root-level dot spares deep path", "albums/2024/song.flac", []string{"."}, true},
		{"empty-string subtree spares everything", "song.flac", []string{""}, true},
		// Coexistence: a root-level dot plus a specific subtree
		// still spares paths outside the specific subtree (the
		// dot's blanket clause wins). Sentinel for "if any root
		// errored, no deletions this pass."
		{"dot plus specific spares unrelated path", "elsewhere/song.flac", []string{".", "albums"}, true},

		// Multi-root whole-root sentinel. `relPath(root, root, true)`
		// produces "<rootBase>/." which the helper must treat as
		// "spare everything under <rootBase>/". coderabbit CRITICAL
		// bug catch on PR #74 follow-up — without this, multi-root
		// configs with a downed root still wiped the manifest for
		// that root.
		{"multi-root sentinel spares path under same root", "music-nas/song.flac", []string{"music-nas/."}, true},
		{"multi-root sentinel spares deep path under same root", "music-nas/Artist/Album/song.flac", []string{"music-nas/."}, true},
		// And does NOT spare paths under a sibling root that didn't
		// error — the dotted-suffix prefix is scoped to the right
		// rootBase.
		{"multi-root sentinel does not spare sibling root", "other-nas/song.flac", []string{"music-nas/."}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			set := make(map[string]struct{}, len(tc.subs))
			for _, s := range tc.subs {
				set[s] = struct{}{}
			}
			if got := isUnderErroredSubtree(tc.path, set); got != tc.want {
				t.Errorf("isUnderErroredSubtree(%q, %v) = %v, want %v",
					tc.path, tc.subs, got, tc.want)
			}
		})
	}
}

// breakWalk simulates a transient I/O error on dir (NAS drop, permission
// flap, antivirus lock) by removing its permissions for the pass, and
// restores them on cleanup so t.TempDir can tear the tree down.
//
// This is the one fixture helper that genuinely can't leave this file:
// `chmod 0000` doesn't block directory traversal on Windows, so the
// simulated error simply wouldn't happen there — which is why this file
// carries `//go:build !windows` in the first place. The portable
// helpers it used to host (seedTrackDirs / newScanFixture / scanOnce /
// mustIndexed / caseSensitiveFS) now live in the untagged
// scanner_fixture_test.go; see that file's header for why.
func breakWalk(t *testing.T, dir string) {
	t.Helper()
	if err := os.Chmod(dir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
}

// TestAnUnreadableSubfolderKeepsItsDatesThroughAFolderChange is the errored
// subtree's half of the saved dates' rule, in scanner_first_indexed_test.go:
// the first full scan after a change of folders spends the date of the album
// it read and keeps the date of the one it could not list.
func TestAnUnreadableSubfolderKeepsItsDatesThroughAFolderChange(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root: chmod 0000 doesn't block the walk, so the transient error can't be simulated")
	}
	const folder = "Artist/Unreadable"
	inBothDirections(t, func(t *testing.T, toTwo bool) {
		c := stageFolderChange(t, toTwo, folder)
		breakWalk(t, c.abs(folder))
		c.change(t)
		c.scanAt(t, reproT2, "with one folder unreadable")
		c.requireOriginalDates(t, "with one folder unreadable", seededSong)
		requireSaved(t, c.store, "with one folder unreadable", c.key(folder+"/song.flac"))
		if err := os.Chmod(c.abs(folder), 0o755); err != nil {
			t.Fatal(err)
		}
		c.requireBack(t, seededSong, folder+"/song.flac")
	})
}

// TestScannerSparesCaseTwinUnderWalkErrorSubtree pins the ORDER of the
// two guards in the deletion pass: walk-error sparing must be evaluated
// BEFORE the case-only-rename reap added by PR #549.
//
// On a case-sensitive filesystem `Twin/` and `twin/` are two distinct
// real directories. When one of them hits a transient walk error its
// tracks are absent from `seen`, while the surviving twin's tracks
// case-fold-match them — so `caseOnlyRenames` classifies the errored
// rows as "the old case of a rename" and the pass deleted them
// IMMEDIATELY, bypassing both `isUnderErroredSubtree` and the
// `missing_count >= threshold` debounce. The files were still on disk;
// the rows were gone until a clean rescan.
//
// That is the PR #74 invariant ("a transient WalkDir error must never
// delete a row") re-broken through a new branch, in the code path
// CLAUDE.md flags as the most likely cause of a "bridge lost my
// library" report. This test fails against the pre-fix ordering.
func TestScannerSparesCaseTwinUnderWalkErrorSubtree(t *testing.T) {
	root := t.TempDir()
	if !caseSensitiveFS(t, root) {
		t.Skip("case-insensitive filesystem: case-twin directories can't be staged (the bug is unreachable here)")
	}
	// root bypasses DAC checks, so chmod 0000 wouldn't stop the walk: both
	// twins would land in `seen`, the deletion pass would never consider
	// either, and the test would PASS without exercising the guard at all.
	// A vacuous pass on a regression test is worse than a skip — and
	// root-in-container is a normal CI shape. Matches the same guard on
	// backup's TestReapOrphansSparesUnreadableManifest.
	if os.Geteuid() == 0 {
		t.Skip("running as root: chmod 0000 doesn't block the walk, so the transient error can't be simulated")
	}

	// Two directories differing ONLY in case, each with a same-named
	// track — so the two relative paths case-fold to the same key.
	upper := filepath.Join(root, "Twin")
	lower := filepath.Join(root, "twin")
	seedTrackDirs(t, upper, lower)

	s, sc := newScanFixture(t, root)
	scanOnce(t, sc, "first scan")
	mustIndexed(t, s, "Twin/song.flac", "twin/song.flac")

	// Transient I/O error on ONE twin. Its track drops out of `seen`
	// while the other twin's track — which folds to the same key —
	// stays in it.
	breakWalk(t, upper)

	scanOnce(t, sc, "second scan")
	if got, _ := s.GetTrack(context.Background(), "Twin/song.flac"); got == nil {
		t.Error("Twin/song.flac was reaped as a case-only rename despite its subtree hitting a walk error — " +
			"the rename branch must not run ahead of isUnderErroredSubtree")
	}
	if got, _ := s.GetTrack(context.Background(), "twin/song.flac"); got == nil {
		t.Error("twin/song.flac was wiped (it walked cleanly and must survive)")
	}
}

// TestScannerSparesCompositionTwinUnderWalkErrorSubtree is the
// composition twin of the case-twin guard. Two directories whose
// names differ only by composition fold to one key, so an errored
// walk of one looks like a rename of the other. The errored subtree
// is spared. A volume that stores one spelling of the name cannot
// stage the fixture.
func TestScannerSparesCompositionTwinUnderWalkErrorSubtree(t *testing.T) {
	root := t.TempDir()
	if os.Geteuid() == 0 {
		t.Skip("running as root: chmod 0000 doesn't block the walk, so the transient error can't be simulated")
	}
	const nfd, nfc = "Cafe\u0301", "Caf\u00e9"
	if !stageBothNames(t, root, nfd, nfc) {
		t.Skip("volume stores one spelling of this name")
	}
	seedTrackDirs(t, filepath.Join(root, nfd), filepath.Join(root, nfc))

	s, sc := newScanFixture(t, root)
	scanOnce(t, sc, "first scan")
	mustIndexed(t, s, nfd+"/song.flac", nfc+"/song.flac")

	breakWalk(t, filepath.Join(root, nfd))
	scanOnce(t, sc, "second scan")
	if got, _ := s.GetTrack(context.Background(), nfd+"/song.flac"); got == nil {
		t.Error(nfd + "/song.flac was reaped as a rename despite its subtree hitting a walk error")
	}
	if got, _ := s.GetTrack(context.Background(), nfc+"/song.flac"); got == nil {
		t.Error(nfc + "/song.flac was wiped (it walked cleanly and must survive)")
	}
}
