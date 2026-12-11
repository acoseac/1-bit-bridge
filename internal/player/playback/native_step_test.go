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
// with none, or a literal whose step is nil, its parentheses unwrapped. A
// literal counts wherever it stands, its type written or elided one level down
// in a slice, array or map literal of nativeStream or *nativeStream (an
// element, a keyed element's value or a key); new(nativeStream) and a var of
// nativeStream or [N]nativeStream with no value always fail. Unseen: elision
// deeper than one level, a struct that holds or embeds nativeStream by value,
// a make of a slice of nativeStream, a conversion, reflection, and other zero
// values (a named result, an array literal's elements left out).
func TestEveryNativeStreamLiteralSetsItsStep(t *testing.T) {
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset, found, elided := token.NewFileSet(), 0, map[*ast.CompositeLit]bool{}
	named := func(e ast.Expr, star bool) bool { // nativeStream, or *nativeStream where star
		if s, ok := ast.Unparen(e).(*ast.StarExpr); ok && star {
			e = s.X
		}
		id, ok := ast.Unparen(e).(*ast.Ident)
		return ok && id.Name == "nativeStream"
	}
	mark := func(ty, e ast.Expr) { // e, a literal of type ty, its type elided
		if lit, ok := e.(*ast.CompositeLit); ok && lit.Type == nil && named(ty, true) {
			elided[lit] = true
		}
	}
	never := func(pos token.Pos, what string) {
		found++
		t.Errorf("%s: %s makes a nativeStream without step; its activate and resume call step unguarded", fset.Position(pos), what)
	}
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				if id, ok := n.Fun.(*ast.Ident); ok && id.Name == "new" && len(n.Args) == 1 && named(n.Args[0], false) {
					never(n.Pos(), "new(nativeStream)")
				}
			case *ast.ValueSpec:
				ty := ast.Unparen(n.Type)
				if a, ok := ty.(*ast.ArrayType); ok && a.Len != nil {
					ty = a.Elt
				}
				for _, id := range n.Names {
					if len(n.Values) == 0 && named(ty, false) {
						never(id.Pos(), "var "+id.Name)
					}
				}
			case *ast.CompositeLit:
				var key, val ast.Expr
				switch ty := n.Type.(type) {
				case *ast.ArrayType:
					val = ty.Elt
				case *ast.MapType:
					key, val = ty.Key, ty.Value
				}
				for _, e := range n.Elts {
					if kv, ok := e.(*ast.KeyValueExpr); ok {
						mark(key, kv.Key)
						e = kv.Value
					}
					mark(val, e)
				}
			}
			lit, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			if id, ok := lit.Type.(*ast.Ident); !elided[lit] && (!ok || id.Name != "nativeStream") {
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
					v, ok := ast.Unparen(kv.Value).(*ast.Ident)
					step = !ok || v.Name != "nil"
				}
			}
			if !step {
				t.Errorf("%s: a nativeStream literal without step by key, or with step nil; its activate and resume call step unguarded", fset.Position(lit.Pos()))
			}
			return true
		})
	}
	if found == 0 {
		t.Fatal("no nativeStream literal in the package's non-test files")
	}
}
