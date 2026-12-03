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
// fault, not the client's, so ResolveChecked keeps the child's stat's refusal
// an error the routes answer 500, never ErrBadPath or ErrNotFound. Its
// premises come first: the root's filepath.Abs succeeds, the resolver joins
// the child below it, and Windows refuses the root's stat and the child's
// alike, so the case reaches the guard's stat of the root; the error it
// keeps is the child's stat's, by its path, never the root's.
func TestARootWhoseNameWindowsRefusesStaysAnError(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Mu?ic")
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		t.Fatalf("premise: filepath.Abs(%q): %v", root, err)
	}
	r, child := New([]string{root}), filepath.Join(rootAbs, "Album", "track.flac")
	if got, err := r.Resolve("Album/track.flac"); err != nil || got != child {
		t.Fatalf("premise: Resolve(Album/track.flac) = %q, %v; want %q", got, err, child)
	}
	for _, p := range []string{root, child} {
		if _, err := os.Stat(p); !errors.Is(err, windows.ERROR_INVALID_NAME) {
			t.Fatalf("premise: the stat of %q: %v (%#v), want ERROR_INVALID_NAME", p, err, err)
		}
	}
	_, _, err = r.ResolveChecked("Album/track.flac")
	if errors.Is(err, ErrBadPath) || errors.Is(err, ErrNotFound) || !errors.Is(err, windows.ERROR_INVALID_NAME) {
		t.Errorf("ResolveChecked below that root: %v (%#v), want ERROR_INVALID_NAME, neither ErrBadPath nor ErrNotFound", err, err)
	}
	if pe := (*os.PathError)(nil); !errors.As(err, &pe) || pe.Path != child {
		t.Errorf("ResolveChecked's error %v is not the stat of %q", err, child)
	}
}
