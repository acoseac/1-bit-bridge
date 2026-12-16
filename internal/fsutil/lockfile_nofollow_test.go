package fsutil

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"
	"testing"
)

// TestTheWindowsHandleQueryFailureIsAnFstat: on Windows, OpenLockFileNoFollow
// refuses a handle whose information cannot be read with an *os.PathError
// whose Op is fstat, as the unix open refuses an Fstat that fails. It reads
// the Windows source, so it runs on every platform.
func TestTheWindowsHandleQueryFailureIsAnFstat(t *testing.T) {
	const name = "lockfile_nofollow_windows.go"
	src, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	file, err := parser.ParseFile(token.NewFileSet(), name, strings.ReplaceAll(string(src), "\r\n", "\n"), 0)
	if err != nil {
		t.Fatal(err)
	}
	var ops []string
	ast.Inspect(file, func(n ast.Node) bool {
		stmt, ok := n.(*ast.IfStmt)
		if !ok || !queriesTheHandle(stmt.Init) {
			return true
		}
		ast.Inspect(stmt.Body, func(n ast.Node) bool {
			if ret, ok := n.(*ast.ReturnStmt); ok {
				for _, r := range ret.Results {
					if op, ok := pathErrorOp(r); ok {
						ops = append(ops, op)
					}
				}
			}
			return true
		})
		return false
	})
	if len(ops) != 1 || ops[0] != "fstat" {
		t.Errorf("the failed handle query returns path errors whose Op is %q; want one, fstat", ops)
	}
}

// queriesTheHandle says whether init assigns what one call of
// windows.GetFileInformationByHandle answers.
func queriesTheHandle(init ast.Stmt) bool {
	assign, ok := init.(*ast.AssignStmt)
	if !ok || len(assign.Rhs) != 1 {
		return false
	}
	call, ok := assign.Rhs[0].(*ast.CallExpr)
	return ok && selects(call.Fun, "windows", "GetFileInformationByHandle")
}

// pathErrorOp is the Op of e where e is &os.PathError{…} or &fs.PathError{…},
// "" where its Op is no string literal, and whether e is one.
func pathErrorOp(e ast.Expr) (string, bool) {
	addr, ok := e.(*ast.UnaryExpr)
	if !ok || addr.Op != token.AND {
		return "", false
	}
	lit, ok := addr.X.(*ast.CompositeLit)
	if !ok || !selects(lit.Type, "os", "PathError") && !selects(lit.Type, "fs", "PathError") {
		return "", false
	}
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "Op" {
			if v, ok := kv.Value.(*ast.BasicLit); ok && v.Kind == token.STRING {
				op, _ := strconv.Unquote(v.Value)
				return op, true
			}
		}
	}
	return "", true
}

// selects says whether e is pkg.name.
func selects(e ast.Expr, pkg, name string) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != name {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	return ok && x.Name == pkg
}
