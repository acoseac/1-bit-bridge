package upload

import (
	"os"
	"path/filepath"
	"testing"
)

// A look leaves the root by no path. ValidateRelPath refuses such a path before it
// gets there; the look does not rest on that.
func TestALookNeverLeavesTheRoot(t *testing.T) {
	top := t.TempDir()
	root := filepath.Join(top, "library")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(top, "outside.flac"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if info, what, err := look(root, "../outside.flac", map[string]bool{}); err == nil || info != nil || what != nothing {
		t.Errorf("look at a file outside the root = %v, %q, %v; want an error and nothing of the file", info, what, err)
	}
	// A root that is gone reads as nothing there: stands says why.
	if _, what, err := look(filepath.Join(top, "gone"), "a/b.flac", map[string]bool{}); err != nil || what != nothing {
		t.Errorf("look in a root that is gone = %q, %v; want nothing and no error", what, err)
	}
}
