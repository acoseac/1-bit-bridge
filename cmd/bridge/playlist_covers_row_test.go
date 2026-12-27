package main

import (
	"go/ast"
	"slices"
	"testing"
)

// TestACoversRowChangesOnlyBesideItsFile: production changes the row of a
// playlist's or a smart mix's cover only in playlist_covers_files.go, where the
// row and the cover's file change under one lock and a change that fails puts the
// file back. A call of either method anywhere else is a cover that can lose its
// picture again (backlog B1795): go through PutPlaylistCover, CopyPlaylistCover
// or RemovePlaylistCover.
func TestACoversRowChangesOnlyBesideItsFile(t *testing.T) {
	var calls []string
	productionCalls(t, func(call *ast.CallExpr, rel string) {
		if fun, ok := call.Fun.(*ast.SelectorExpr); ok && (fun.Sel.Name == "SetPlaylistCover" || fun.Sel.Name == "DeletePlaylistCover") {
			calls = append(calls, rel+": "+fun.Sel.Name)
		}
	})
	slices.Sort(calls)
	want := []string{
		"internal/manifest/playlist_covers_files.go: DeletePlaylistCover",
		"internal/manifest/playlist_covers_files.go: SetPlaylistCover",
	}
	if !slices.Equal(calls, want) {
		t.Errorf("a cover's row is changed at %q, want %q", calls, want)
	}
}
