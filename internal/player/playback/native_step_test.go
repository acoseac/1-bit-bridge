package playback_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// TestEveryNativeStreamLiteralSetsItsStep pins nativeStream's step (B1333):
// its activate and resume call it unguarded, so every nativeStream composite
// literal in the package's non-test files names step by key. An empty, a
// positional or a keyed literal without step fails, and so does a package
// with none.
func TestEveryNativeStreamLiteralSetsItsStep(t *testing.T) {
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset, found := token.NewFileSet(), 0
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			if id, ok := lit.Type.(*ast.Ident); !ok || id.Name != "nativeStream" {
				return true
			}
			found++
			step := false
			for _, e := range lit.Elts {
				kv, ok := e.(*ast.KeyValueExpr)
				if !ok {
					step = false
					break
				}
				if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "step" {
					step = true
				}
			}
			if !step {
				t.Errorf("%s: a nativeStream literal without step by key; its activate and resume call step unguarded", fset.Position(lit.Pos()))
			}
			return true
		})
	}
	if found == 0 {
		t.Fatal("no nativeStream literal in the package's non-test files")
	}
}
