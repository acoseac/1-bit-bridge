package listenlock

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
)

// shipped is the package's own source, file by file, whatever system it is
// for. What it says of a thread no run can show for certain: a goroutine that
// isn't locked to its thread mostly stays on it all the same.
func shipped(t *testing.T) map[string]*ast.File {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]*ast.File{}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		files[name] = file
	}
	if files["listenlock_linux.go"] == nil {
		t.Fatalf("the Linux file isn't among %d files", len(files))
	}
	return files
}

// called is the name of what a call calls, with what stands before the dot:
// runtime.LockOSThread, k.exec, hold.
func called(n ast.Node) string {
	call, ok := n.(*ast.CallExpr)
	if !ok {
		return ""
	}
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return fun.Name
	case *ast.SelectorExpr:
		if before, ok := fun.X.(*ast.Ident); ok {
			return before.Name + "." + fun.Sel.Name
		}
		return "." + fun.Sel.Name
	}
	return ""
}

// function finds a function or a method by its name.
func function(t *testing.T, files map[string]*ast.File, name string) *ast.FuncDecl {
	t.Helper()
	var found []*ast.FuncDecl
	for _, file := range files {
		for _, decl := range file.Decls {
			if f, ok := decl.(*ast.FuncDecl); ok && f.Name.Name == name {
				found = append(found, f)
			}
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d functions are called %s, want one", len(found), name)
	}
	return found[0]
}

// TestTheThreadIsLockedUntilTheExecution: no-new-privileges and the ruleset
// hold for the thread that asks for them, and the second execution has to come
// from that one. So lock begins by locking its goroutine to the thread, asks
// and executes in its own statements alone, in that order, and nothing in the
// package ever lets go of a thread.
func TestTheThreadIsLockedUntilTheExecution(t *testing.T) {
	files := shipped(t)
	lock := function(t, files, "lock")
	first, ok := lock.Body.List[0].(*ast.ExprStmt)
	if !ok || called(first.X) != "runtime.LockOSThread" {
		t.Error("lock doesn't begin with runtime.LockOSThread")
	}

	var order []string
	ast.Inspect(lock.Body, func(n ast.Node) bool {
		switch n.(type) {
		case *ast.FuncLit, *ast.GoStmt, *ast.DeferStmt:
			t.Errorf("lock has a %T, which may run elsewhere or later", n)
		}
		switch name := called(n); name {
		case "k.noNewPrivs", "k.restrict", "k.exec":
			order = append(order, name)
		}
		return true
	})
	if got, want := strings.Join(order, " "), "k.noNewPrivs k.restrict k.exec"; got != want {
		t.Errorf("lock calls %q, want %q", got, want)
	}

	everywhere := 0
	for name, file := range files {
		ast.Inspect(file, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "UnlockOSThread" {
				t.Errorf("%s lets go of a thread", name)
			}
			switch what := called(n); {
			case strings.HasSuffix(what, ".noNewPrivs"), strings.HasSuffix(what, ".restrict"), strings.HasSuffix(what, ".exec"):
				everywhere++
			}
			return true
		})
	}
	if everywhere != len(order) {
		t.Errorf("the package makes %d of these calls, want the %d of lock", everywhere, len(order))
	}
}

// TestTheShippedProgramAsksTheSystemAlone: the tests hand hold a kernel of
// their own. The bridge can't be told to take one: Hold is hold(system) and
// nothing else, nobody else calls hold, and system is written once, where it
// is declared.
func TestTheShippedProgramAsksTheSystemAlone(t *testing.T) {
	files := shipped(t)
	body := function(t, files, "Hold").Body.List
	if len(body) != 1 {
		t.Fatalf("Hold has %d statements, want one", len(body))
	}
	only, ok := body[0].(*ast.ExprStmt)
	if !ok || called(only.X) != "hold" {
		t.Fatal("Hold isn't a call of hold")
	}
	if arg, ok := only.X.(*ast.CallExpr).Args[0].(*ast.Ident); !ok || arg.Name != "system" {
		t.Error("Hold doesn't hand hold the system")
	}
	for name, file := range files {
		ast.Inspect(file, func(n ast.Node) bool {
			if called(n) == "hold" && n != only.X {
				t.Errorf("%s calls hold beside Hold", name)
			}
			if assign, ok := n.(*ast.AssignStmt); ok {
				for _, to := range assign.Lhs {
					ast.Inspect(to, func(n ast.Node) bool {
						if id, ok := n.(*ast.Ident); ok && id.Name == "system" {
							t.Errorf("%s writes to system", name)
						}
						return true
					})
				}
			}
			return true
		})
	}
}
