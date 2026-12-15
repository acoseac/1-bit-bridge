package statewire_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/sweeptest"
)

// statewirePath is the package's import path, which no production file
// imports.
const statewirePath = "github.com/acoseac/1-bit-bridge/internal/api/statewire"

// TestStatewireIsALeafOnlyTestsImport: statewire is a leaf that only tests
// import (B1041). No production file of this checkout imports it, walked as
// the sender sentinel's sweep walks (auth's senderSentinelUses); and its own
// files import nothing, declare no init, and type no value as a map, an
// interface or any, a type parameter's constraint aside, so it holds no
// domain row and adds no dependency.
func TestStatewireIsALeafOnlyTestsImport(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	visited := 0
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if path == root {
				return nil
			}
			switch {
			case name == ".git", name == "dist", name == "bin", name == "node_modules", name == "testdata",
				strings.HasPrefix(name, "_"), sweeptest.IsMakeTestTmpDir(root, path), sweeptest.IsOtherCheckout(root, path):
				return filepath.SkipDir
			}
			return nil
		}
		// Decided by the name before anything is opened: a file the go
		// tool ignores is never compiled.
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") ||
			strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
			return nil
		}
		visited++
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			t.Errorf("%s does not parse, so it shows nothing: %v", path, err)
			return nil
		}
		for _, imp := range f.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); p == statewirePath {
				t.Errorf("%s imports statewire, which only tests import", path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// A floor, so a walk that reads nothing fails instead of passing.
	if visited < 100 {
		t.Fatalf("walked %s and read %d non-test Go files, want >=100", root, visited)
	}

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	own := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		own++
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range f.Imports {
			t.Errorf("%s imports %s; statewire imports nothing", name, imp.Path.Value)
		}
		var untyped func(n ast.Node) bool
		untyped = func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncDecl:
				if n.Recv == nil && n.Name.Name == "init" {
					t.Errorf("%s declares an init", name)
				}
			case *ast.TypeSpec:
				// A type parameter's constraint types no value.
				ast.Inspect(n.Type, untyped)
				return false
			case *ast.MapType, *ast.InterfaceType:
				t.Errorf("%s:%d types a value as a map or an interface", name, fset.Position(n.Pos()).Line)
			case *ast.Ident:
				if n.Name == "any" {
					t.Errorf("%s:%d types a value as any", name, fset.Position(n.Pos()).Line)
				}
			}
			return true
		}
		ast.Inspect(f, untyped)
	}
	if own == 0 {
		t.Fatal("read none of statewire's own files")
	}
}
