package manifest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestEveryWriterOfTheFolderBrowsersTablesIsKnown holds the functions that
// write the three tables a folder's answer is computed from beside `tracks`,
// each with what lets a reader see it. A new writer fails here until it moves
// LibraryWatermark in its own transaction or UnmarkedWrites after its commit,
// and is listed.
func TestEveryWriterOfTheFolderBrowsersTablesIsKnown(t *testing.T) {
	want := map[string]string{
		"UpsertFolder": "the counter",
		"DeleteFolder": "the counter",
		"IncrementMissingFoldersAndDeleteAtThreshold": "the counter",
		"ClearMissingCounts":                          "the counter",
		"WipeAllTracks":                               "the watermark: the journal's coverage starts again",
		"deleteFilesystemRowsTx":                      "the watermark: the journal's coverage starts again",
		"UpsertUPnPRoutingBatch":                      "the counter",
		"UpsertVariant":                               "the watermark: the song's row is bumped",
		"DeleteVariant":                               "the watermark: the song's row is bumped",
		"DeleteVariantIfUnchanged":                    "the watermark: the song's row is bumped",
		"UpdateVariantSidecarPath":                    "nothing: no folder's answer reads sidecar_path",
	}
	writes := regexp.MustCompile(`(?i)\b(INSERT\s+(OR\s+\w+\s+)?INTO|REPLACE\s+INTO|DELETE\s+FROM|UPDATE(\s+OR\s+\w+)?)\s+(folders|upnp_track_routing|track_variants)\b`)
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") ||
			strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			writer := "a declaration of " + name
			if fn, ok := decl.(*ast.FuncDecl); ok {
				writer = fn.Name.Name
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					if sql, err := strconv.Unquote(lit.Value); err == nil && writes.MatchString(sql) {
						found[writer] = true
					}
				}
				return true
			})
		}
	}
	for _, writer := range slices.Sorted(maps.Keys(found)) {
		if want[writer] == "" {
			t.Errorf("%s writes a table the folder browser reads: move LibraryWatermark in its transaction or UnmarkedWrites after its commit (unmarked_writes.go), and list it here", writer)
		}
	}
	for _, writer := range slices.Sorted(maps.Keys(want)) {
		if !found[writer] {
			t.Errorf("%s is listed and writes none of the tables: take it off the list", writer)
		}
	}
}

// TestUnmarkedWritesMovesWithWhatTheWatermarkDoesNotSee walks the writers of
// the folder browser's tables that leave LibraryWatermark alone. Each moves the
// counter when it adds or removes a row, and leaves it when it only says that a
// row is still there, as every scan and every walk of an upstream does.
func TestUnmarkedWritesMovesWithWhatTheWatermarkDoesNotSee(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	seen := time.Unix(1_700_000_000, 0)
	folder := func(path string) func() error {
		return func() error { return s.UpsertFolder(ctx, &Folder{Path: path, ModTime: seen}) }
	}
	missing := func(path string, threshold int) func() error {
		return func() error {
			_, err := s.IncrementMissingFoldersAndDeleteAtThreshold(ctx, []string{path}, threshold)
			return err
		}
	}
	clearMissing := func() error {
		_, err := s.ClearMissingCounts(ctx)
		return err
	}
	route := func(path string) *UPnPRouting {
		seen = seen.Add(time.Minute)
		return &UPnPRouting{SourcePath: path, ServerUDN: "uuid:up", ObjectID: path, ResURL: "http://192.0.2.1/" + path, LastSeenAt: seen}
	}
	routes := func(paths ...string) func() error {
		return func() error {
			var rs []*UPnPRouting
			for _, p := range paths {
				rs = append(rs, route(p))
			}
			return s.UpsertUPnPRoutingBatch(ctx, rs)
		}
	}
	oneRoute := func(path string) func() error {
		return func() error { return s.UpsertUPnPRouting(ctx, route(path)) }
	}
	var songs []*Track
	for _, p := range []string{"Up/a.flac", "Up/b.flac", "Up/c.flac"} {
		songs = append(songs, &Track{Path: p, Size: 1, ModTime: seen})
	}
	if err := s.UpsertTrackBatch(ctx, songs); err != nil {
		t.Fatal(err)
	}

	watermark := func() int64 {
		t.Helper()
		mark, _, err := s.LibraryWatermark(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return mark
	}
	for _, step := range []struct {
		what  string
		write func() error
		moves bool
	}{
		{"a new folder", folder("A"), true},
		{"the same folder at the next scan", folder("A"), false},
		{"a folder deleted", func() error { return s.DeleteFolder(ctx, "A") }, true},
		{"a folder deleted that is not there", func() error { return s.DeleteFolder(ctx, "A") }, false},
		{"a second folder", folder("B"), true},
		{"that folder missing once", missing("B", 2), false},
		{"that folder missing for the last time", missing("B", 2), true},
		{"a folder whose name is no UTF-8", folder("B\xff"), true},
		{"that folder missing for the last time", missing("B\xff", 1), true},
		{"a third folder", folder("C"), true},
		{"that folder missing once", missing("C", 9), false},
		{"what is missing cleared", clearMissing, true},
		{"nothing left to clear", clearMissing, false},
		{"a song's route", routes("Up/a.flac"), true},
		{"the same route at the next walk", routes("Up/a.flac"), false},
		{"a walk that finds one song more", routes("Up/a.flac", "Up/b.flac"), true},
		{"the same two at the next walk", routes("Up/a.flac", "Up/b.flac"), false},
		{"a route written alone", oneRoute("Up/c.flac"), true},
		{"that route written alone again", oneRoute("Up/c.flac"), false},
	} {
		count, mark := s.UnmarkedWrites(), watermark()
		if err := step.write(); err != nil {
			t.Fatalf("%s: %v", step.what, err)
		}
		if moved := s.UnmarkedWrites() != count; moved != step.moves {
			t.Errorf("%s: the counter moved: %t, want %t", step.what, moved, step.moves)
		}
		if watermark() != mark {
			t.Errorf("%s moved the watermark, so it is no case for the counter", step.what)
		}
	}
}

// TestDeleteTrackMovesTheCounterToo: its journal entry, which moves the
// watermark, commits before the row goes, so an answer read in between would
// hold the row under the new watermark.
func TestDeleteTrackMovesTheCounterToo(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	if err := s.UpsertTrackBatch(ctx, []*Track{{Path: "A/a.flac", Size: 1, ModTime: time.Unix(1, 0)}}); err != nil {
		t.Fatal(err)
	}
	count := s.UnmarkedWrites()
	if err := s.DeleteTrack(ctx, "A/a.flac"); err != nil {
		t.Fatal(err)
	}
	if s.UnmarkedWrites() == count {
		t.Error("the row went and the counter stayed")
	}
}
