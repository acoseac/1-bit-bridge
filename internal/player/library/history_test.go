package library

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/player/engine"
)

// TestHistoryOpen pins what an open hands the player's local history
// (B1041): the track's path as the index stores it, its case kept, and the
// stat of the file that opened, kept past the content's close; a later open
// of the reference is the same file only where the file's identity, size and
// mtime are all as they were, never by its path alone; a binding whose file
// is unknown is the same as none; and a path the history cannot trust (blank,
// empty once normalized, or not its own normalized form) binds nothing while
// the content opens and reads as before.
func TestHistoryOpen(t *testing.T) {
	f := newLibraryFixture(t)
	const rel = "Artist/Album/01 Mixed Case.flac"
	data := []byte("the track's bytes")
	ref := f.add(rel, data)
	abs := filepath.Join(f.root, filepath.FromSlash(rel))
	// stat reads a file's identity through an open handle: on Windows a stat
	// by path reads the file ID through the path when compared, so one taken
	// before a replacement would compare as the file that replaced it.
	stat := func(p string) os.FileInfo {
		t.Helper()
		h, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		defer h.Close()
		st, err := h.Stat()
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	on := stat(abs)

	c, err := f.open(ref)
	if err != nil {
		t.Fatal(err)
	}
	b := c.Binding
	if b.Path != rel {
		t.Fatalf("lost open path: the open bound %q, want the index's %q", b.Path, rel)
	}
	if b.File == nil || !os.SameFile(b.File, on) || b.File.Size() != on.Size() || !b.File.ModTime().Equal(on.ModTime()) {
		t.Fatalf("the open bound %v, not the file that opened", b.File)
	}
	if got := read(t, c); !bytes.Equal(got, data) {
		t.Fatalf("read %q, want %q", got, data)
	}

	// reopen opens ref again, reads it whole and closes it, and answers the
	// binding that open handed over.
	reopen := func(what string) engine.Binding {
		t.Helper()
		c, err := f.open(ref)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		read(t, c)
		return c.Binding
	}
	if !b.Same(reopen("the file as it was")) {
		t.Fatal("a binding kept past its content's close is not the same as the next open of the same file")
	}
	f.index(rel)
	if !b.Same(reopen("the track indexed again")) {
		t.Fatal("indexing the track again changed what its open binds")
	}

	// Another file at the same path, of the same size and mtime.
	tmp := abs + ".new"
	if err := os.WriteFile(tmp, bytes.ToUpper(data), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(tmp, on.ModTime(), on.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, abs); err != nil {
		t.Fatal(err)
	}
	replaced := reopen("the file replaced")
	if replaced.File == nil || replaced.File.Size() != on.Size() || !replaced.File.ModTime().Equal(on.ModTime()) {
		t.Fatalf("premise: the replacement is not of the size and mtime it replaced: %v", replaced.File)
	}
	if b.Same(replaced) || replaced.Same(b) {
		t.Fatal("a file replaced at its path by one of the same size and mtime is the same file")
	}
	if !os.SameFile(b.File, on) {
		t.Fatal("the binding kept past its file's replacement no longer names the file that opened")
	}

	// The same file grown in place, its mtime put back.
	b = replaced
	h, err := os.OpenFile(abs, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Write([]byte("!")); err != nil {
		t.Fatal(err)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(abs, b.File.ModTime(), b.File.ModTime()); err != nil {
		t.Fatal(err)
	}
	grown := reopen("the file grown")
	if !os.SameFile(b.File, grown.File) || !grown.File.ModTime().Equal(b.File.ModTime()) || grown.File.Size() == b.File.Size() {
		t.Fatalf("premise: the file grown is not the same file at the same mtime and another size: %v", grown.File)
	}
	if b.Same(grown) {
		t.Fatal("a file of another size is the same file")
	}

	// The same file, its mtime moved.
	b = grown
	later := b.File.ModTime().Add(time.Hour)
	if err := os.Chtimes(abs, later, later); err != nil {
		t.Fatal(err)
	}
	touched := reopen("the file touched")
	if !os.SameFile(b.File, touched.File) || touched.File.Size() != b.File.Size() || touched.File.ModTime().Equal(b.File.ModTime()) {
		t.Fatalf("premise: the file touched is not the same file of the same size at another mtime: %v", touched.File)
	}
	if b.Same(touched) {
		t.Fatal("a file of another mtime is the same file")
	}
	if !touched.Same(touched) || (engine.Binding{Path: "Other/" + rel, File: touched.File}).Same(touched) {
		t.Fatal("a binding is not the same as itself, or is the same as its file under another path")
	}

	unknown := engine.Binding{Path: rel}
	if unknown.Same(unknown) || unknown.Same(touched) || touched.Same(unknown) || (engine.Binding{}).Same(engine.Binding{}) {
		t.Fatal("a binding whose file is unknown is the same as one")
	}

	untrusted := []string{`Artist\Song.flac`, " lead.flac", "/slash.flac"}
	if runtime.GOOS != "windows" {
		// Windows takes no file named by blanks or a backslash alone.
		untrusted = append(untrusted, " ", `\`, " \\ ")
	}
	for _, p := range untrusted {
		want := []byte("the bytes at " + p)
		c, err := f.open(f.add(p, want))
		if err != nil {
			t.Fatalf("%q: %v: a path the history cannot trust refused the open", p, err)
		}
		if c.Binding != (engine.Binding{}) {
			t.Errorf("%q: the open bound %q (%v), want nothing for a path the history cannot trust", p, c.Binding.Path, c.Binding.File)
		}
		if got := read(t, c); !bytes.Equal(got, want) {
			t.Errorf("%q: read %q, want %q", p, got, want)
		}
	}
}
