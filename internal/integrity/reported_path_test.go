package integrity

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestAWalkedPathIsReportedUnderTheConfiguredFolder: a sidecar walk starts
// where the configured directory leads, and reports what it visits under the
// configured one, the spelling the rows are recorded in. Where that directory
// links to a whole drive, the walk's root ends in a separator (`D:\`). The name
// was made by cutting that root off the path as text, so the separator went
// with it: `D:\Artist\…` under `C:\bridge\variants` was reported as
// `C:\bridge\variantsArtist\…`, no row named that, and a sweep deleted every
// healthy rendition of the drive (backlog B1793).
//
// Off Windows the one root that ends in a separator is "/", which no test may
// walk, so the naming is asked by itself.
func TestAWalkedPathIsReportedUnderTheConfiguredFolder(t *testing.T) {
	const rendition = "/Artist/Album/01.flac.upscaled-v2-176400-24.flac"
	for _, c := range []struct {
		name, root, walkRoot, path string
		// recorded is the path as a row names it.
		recorded string
	}{
		{"the walked root ends in a separator", "/srv/variants", "/", rendition, "/srv/variants" + rendition},
		{"the walked root ends in none", "/srv/variants", "/mnt/vol/variants", "/mnt/vol/variants" + rendition, "/srv/variants" + rendition},
		{"the walked root itself", "/srv/variants", "/mnt/vol/variants", "/mnt/vol/variants", "/srv/variants"},
		{"the configured folder ends in a separator", "/srv/variants/", "/mnt/vol/variants", "/mnt/vol/variants" + rendition, "/srv/variants" + rendition},
	} {
		t.Run(c.name, func(t *testing.T) {
			root, recorded := filepath.FromSlash(c.root), filepath.FromSlash(c.recorded)
			got, err := reportedSidecarPath(root, filepath.FromSlash(c.walkRoot), filepath.FromSlash(c.path))
			if err != nil {
				t.Fatalf("no name for %s, walked from %s: %v", c.path, c.walkRoot, err)
			}
			known := KnownSidecarSet(root, []VariantSnapshot{{SidecarPath: recorded}})
			if _, ok := known[KnownSidecarKey(got)]; !ok {
				t.Errorf("reported as %q, which its row does not name: it records %q", got, recorded)
			}
			// A configured folder that ends in a separator is compared by the
			// key alone: how its text joins is no verdict's business.
			if root == filepath.Clean(root) && got != recorded {
				t.Errorf("reported as %q, want %q", got, recorded)
			}
		})
	}
}

// TestAPathOutsideTheWalkedRootIsNotNamed: a path that does not lie below the
// walk's root has no name under the configured directory, and the answer is an
// error, which ends the walk with no list (TakeSidecarInventory returns it as it
// returns any other walk error). Never the walked path, and never a guess: no
// row records either, so a healthy rendition would read as an orphan.
//
// filepath.WalkDir joins every path onto its root, so the walk itself cannot
// be brought there, and the naming is asked by itself.
func TestAPathOutsideTheWalkedRootIsNotNamed(t *testing.T) {
	const root, walkRoot = "/srv/variants", "/mnt/vol/variants"
	for _, c := range []struct{ name, path string }{
		{"beside the walked root", "/mnt/vol/music/01.flac.upscaled-v2-176400-24.flac"},
		{"in a folder whose name begins with the walked root's", "/mnt/vol/variants-old/01.flac.upscaled-v2-176400-24.flac"},
		{"the folder above the walked root", "/mnt/vol"},
		{"relative, where the walked root is not", "Artist/Album/01.flac.upscaled-v2-176400-24.flac"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := reportedSidecarPath(filepath.FromSlash(root), filepath.FromSlash(walkRoot), filepath.FromSlash(c.path))
			if err == nil || got != "" {
				t.Errorf("%s, walked from %s, is reported as %q, %v; want an error and no name", c.path, walkRoot, got, err)
			}
		})
	}
}

// TestTheInventoryNamesAWalkOfTheWorkingDirectory is the naming through a whole
// walk. No test can walk a drive's root, so "." stands in for it: the walk
// reports `Artist/…` there, with no "." in front, and cutting the root off as
// text answered `.Artist/…`, which made an orphan of the rendition a row names
// here too.
func TestTheInventoryNamesAWalkOfTheWorkingDirectory(t *testing.T) {
	t.Chdir(t.TempDir())
	if resolved, err := resolveSidecarRoot("."); err != nil || resolved != "." {
		t.Fatalf("\".\" resolves to %q, %v: this case needs a walk that starts at \".\"", resolved, err)
	}
	row := VariantSnapshot{SourcePath: "Artist/Album/01.flac", VariantID: "upscaled-v2-176400-24"}
	row.SidecarPath = CanonicalSidecarPath(".", row)
	known := filepath.FromSlash("Artist/Album/01.flac.upscaled-v2-176400-24.flac")
	orphan := filepath.FromSlash("Artist/Album/02.flac.upscaled-v2-176400-24.flac")
	scratch := filepath.FromSlash("Artist/Album/03.flac.upscaled-v2-176400-24.flac.tmp")
	seedTree(t, ".", known, orphan, scratch)

	inv, err := TakeSidecarInventory(context.Background(), ".", KnownSidecarSet(".", []VariantSnapshot{row}), SidecarInventoryOptions{
		Consider: ConsiderVariantSidecar,
		Scratch:  func(name string) bool { return strings.HasSuffix(name, ".tmp") },
	})
	if err != nil {
		t.Fatal(err)
	}
	if inv.Files != 2 || inv.Known != 1 || inv.Orphans != 1 {
		t.Errorf("Files/Known/Orphans = %d/%d/%d, want 2/1/1: a row records %s", inv.Files, inv.Known, inv.Orphans, row.SidecarPath)
	}
	for _, c := range []struct {
		list string
		got  []string
		want string
	}{
		{"OrphanPaths", inv.OrphanPaths, orphan},
		{"OrphanWalkedPaths", inv.OrphanWalkedPaths, orphan},
		{"ScratchPaths", inv.ScratchPaths, scratch},
		{"ScratchWalkedPaths", inv.ScratchWalkedPaths, scratch},
	} {
		if !slices.Equal(c.got, []string{c.want}) {
			t.Errorf("%s = %q, want [%q]", c.list, c.got, c.want)
		}
	}
}
