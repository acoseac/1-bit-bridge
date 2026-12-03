//go:build windows

package fs

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// TestANameWindowsRefusesIsABadPath: a path Resolve keeps below the root whose
// name Windows refuses to look up, a drive inside the path or a `?` or `*` in
// a name, is a bad path (backlog B766), which the routes answer 400 where
// they answered 500. Each case shows its premise first, the stat of what
// Resolve returns failing with ERROR_INVALID_NAME, under an Artist folder
// that is there, so the stat reaches the refused name.
func TestANameWindowsRefusesIsABadPath(t *testing.T) {
	r, root := newSingleRootResolver(t)
	if err := os.MkdirAll(filepath.Join(root, "Artist"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{`C:\x\y.wvc`, "Artist/C:/track.wvc", "Artist/what?.flac", "Artist/a*b.flac"} {
		abs, err := r.Resolve(rel)
		if err != nil {
			t.Errorf("Resolve(%q): %v, want a path below the root", rel, err)
			continue
		}
		if _, err := os.Stat(abs); !errors.Is(err, windows.ERROR_INVALID_NAME) {
			t.Errorf("premise: the stat of %q: %v (%#v), want ERROR_INVALID_NAME", abs, err, err)
			continue
		}
		if _, _, err := r.ResolveChecked(rel); !errors.Is(err, ErrBadPath) {
			t.Errorf("ResolveChecked(%q): %v, want ErrBadPath", rel, err)
		}
	}
}

// TestARootWhoseNameWindowsRefusesStaysAnError: a configured root whose own
// name Windows refuses fails every path below it alike, which is the server's
// fault, not the client's, so ResolveChecked keeps the refusal an error the
// routes answer 500, never ErrBadPath, whichever step refuses it: the root's
// filepath.Abs, which the resolver keeps, or the stat. Nor is it not found,
// which would mean the name was looked up after all.
func TestARootWhoseNameWindowsRefusesStaysAnError(t *testing.T) {
	r := New([]string{filepath.Join(t.TempDir(), "Mu?ic")})
	_, _, err := r.ResolveChecked("Album/track.flac")
	if err == nil || errors.Is(err, ErrBadPath) || errors.Is(err, ErrNotFound) {
		t.Fatalf("ResolveChecked below a root whose name Windows refuses: %v (%#v), want that refusal, neither ErrBadPath nor ErrNotFound", err, err)
	}
}
