package auth

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/sweeptest"
)

// TestTheSenderSentinelIsItsOwnError: ErrSenderQualificationRequired and
// ErrNotFound match neither each other nor each other's wrapping, and a
// wrapped sentinel still matches, which is how the console and the CLI ask
// for it.
func TestTheSenderSentinelIsItsOwnError(t *testing.T) {
	wrapped := fmt.Errorf("set expiry of tok-1: %w", ErrSenderQualificationRequired)
	if !errors.Is(wrapped, ErrSenderQualificationRequired) {
		t.Error("a wrapped ErrSenderQualificationRequired does not match it")
	}
	if errors.Is(ErrSenderQualificationRequired, ErrNotFound) || errors.Is(ErrNotFound, ErrSenderQualificationRequired) ||
		errors.Is(wrapped, ErrNotFound) {
		t.Error("ErrSenderQualificationRequired and ErrNotFound match each other")
	}
}

// TestNoProductionCodeReturnsTheSenderSentinel: production code names
// ErrSenderQualificationRequired at its declaration in internal/auth and as
// the error errors.Is asks for in internal/admin and cmd/bridge, once each,
// and nowhere else. No production path returns, wraps or hands on the
// sentinel until sender qualification ships (B1041), so only a test makes
// the console or the CLI answer it. The walk is the hash-cost guard's, which
// parses: the commentary that names the sentinel is not a use.
func TestNoProductionCodeReturnsTheSenderSentinel(t *testing.T) {
	root := filepath.Join("..", "..")
	got, err := senderSentinelUses(root)
	if err != nil {
		t.Fatalf("walking the tree: %v", err)
	}
	// A floor, so a walk that reads nothing (a wrong root, a skip rule that
	// swallowed the tree) fails instead of passing: the hash-cost guard's.
	if got.visited < 100 {
		t.Fatalf("walked %s and read %d non-test Go files, want >=100", root, got.visited)
	}
	if want := map[string]int{"internal/auth": 1}; !maps.Equal(got.declared, want) {
		t.Errorf("the sentinel is declared %v, want %v", got.declared, want)
	}
	if want := map[string]int{"internal/admin": 1, "cmd/bridge": 1}; !maps.Equal(got.compared, want) {
		t.Errorf("errors.Is asks for the sentinel %v, want %v", got.compared, want)
	}
	if len(got.offenders) > 0 {
		t.Errorf("production code uses ErrSenderQualificationRequired other than to compare with it: %v", got.offenders)
	}
}

// TestTheSenderSentinelSweepTellsAComparisonFromAUse runs the sweep over a
// tree of its own: a declaration and a return in internal/auth, a
// comparison and a wrap in internal/admin, a comparison through a renamed
// import in cmd/bridge, and elsewhere a value taken, an Is of another
// package and a file that does not parse, beside what the walk does not
// read (a test file, testdata, a directory whose name begins with "_" and
// another checkout).
func TestTheSenderSentinelSweepTellsAComparisonFromAUse(t *testing.T) {
	root := filepath.Join(t.TempDir(), "checkout")
	const use = "\n\nimport (\n\t\"errors\"\n\n\t\"example/internal/auth\"\n)\n\nfunc f() error { return auth.ErrSenderQualificationRequired }\n"
	files := map[string]string{
		".git/HEAD": "ref: refs/heads/main\n",
		"internal/auth/sentinel.go": "package auth\n\nimport \"errors\"\n\n" +
			"var ErrSenderQualificationRequired = errors.New(\"sender qualification required\")\n\n" +
			"func set() error { return ErrSenderQualificationRequired }\n",
		"internal/admin/h.go": "package admin\n\nimport (\n\t\"errors\"\n\t\"fmt\"\n\n\t\"example/internal/auth\"\n)\n\n" +
			"func is(err error) bool { return errors.Is(err, auth.ErrSenderQualificationRequired) }\n\n" +
			"func wrap() error { return fmt.Errorf(\"x: %w\", auth.ErrSenderQualificationRequired) }\n",
		"cmd/bridge/t.go": "package main\n\nimport (\n\tstd \"errors\"\n\n\t\"example/internal/auth\"\n)\n\n" +
			"func is(err error) bool { return std.Is(err, auth.ErrSenderQualificationRequired) }\n",
		"other/value.go": "package other\n\nimport \"example/internal/auth\"\n\nvar x = auth.ErrSenderQualificationRequired\n",
		"other/is.go": "package other\n\nimport \"example/xerrors\"\n\n" +
			"func is(err error) bool { return xerrors.Is(err, auth.ErrSenderQualificationRequired) }\n",
		"other/half.go":                    "package other\n\nfunc half(\n",
		"other/value_test.go":              "package other" + use,
		"other/testdata/t.go":              "package t" + use,
		"_scratch/s.go":                    "package s" + use,
		"worktrees/old/.git":               "gitdir: /elsewhere/.git/worktrees/old\n",
		"worktrees/old/internal/auth/a.go": "package auth" + use,
	}
	for rel, body := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := senderSentinelUses(root)
	if err != nil {
		t.Fatal(err)
	}
	at := func(rel string, line int) string {
		return filepath.Join(root, filepath.FromSlash(rel)) + ":" + strconv.Itoa(line)
	}
	wantOffenders := []string{at("internal/admin/h.go", 12), at("internal/auth/sentinel.go", 7),
		at("other/half.go", 0), at("other/is.go", 5), at("other/value.go", 5)}
	slices.Sort(got.offenders)
	if !maps.Equal(got.declared, map[string]int{"internal/auth": 1}) ||
		!maps.Equal(got.compared, map[string]int{"internal/admin": 1, "cmd/bridge": 1}) ||
		!slices.Equal(got.offenders, wantOffenders) || got.visited != 6 {
		t.Errorf("declared %v, compared %v, offenders %q after reading %d files;\nwant internal/auth once, "+
			"internal/admin and cmd/bridge once each, %q after reading 6", got.declared, got.compared,
			got.offenders, got.visited, wantOffenders)
	}
}

// senderSentinel is the name TestNoProductionCodeReturnsTheSenderSentinel
// keeps out of production code but for its declaration and errors.Is.
const senderSentinel = "ErrSenderQualificationRequired"

// senderSentinelCensus is what senderSentinelUses found below its root:
// the sentinel's declarations and its errors.Is comparisons, counted by the
// slash directory of their file; every other use, as its file and line, and
// every file that does not parse, as its file and line 0; and how many files
// it read.
type senderSentinelCensus struct {
	declared, compared map[string]int
	offenders          []string
	visited            int
}

// senderSentinelUses walks root as the hash-cost guard does (adminauth's
// hashCostSetterCallers) and reads every non-test Go file the go tool
// compiles.
func senderSentinelUses(root string) (senderSentinelCensus, error) {
	c := senderSentinelCensus{declared: map[string]int{}, compared: map[string]int{}}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			// The hash-cost guard's rule for a directory, for its reasons
			// (adminauth's hashCostDirRule): none of these holds this
			// checkout's production code.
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
		// Decided by the name before anything is opened (adminauth's
		// hashCostReads): a file the go tool ignores is never compiled.
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") ||
			strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
			return nil
		}
		c.visited++
		rel, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		c.read(path, filepath.ToSlash(rel))
		return nil
	})
	return c, err
}

// read counts the uses of the sentinel in the file at path, in the slash
// directory dir: a name a value spec declares is a declaration, the second
// argument of a call of the errors package's Is a comparison, and every
// other identifier or selector of the sentinel's name an offender.
func (c *senderSentinelCensus) read(path, dir string) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		// A file the sweep cannot parse is not evidence of compliance.
		c.offenders = append(c.offenders, path+":0")
		return
	}
	errorsPkg := ""
	for _, imp := range file.Imports {
		if p, _ := strconv.Unquote(imp.Path.Value); p == "errors" {
			errorsPkg = "errors"
			if imp.Name != nil {
				errorsPkg = imp.Name.Name
			}
		}
	}
	isSentinel := func(e ast.Expr) bool {
		switch e := e.(type) {
		case *ast.Ident:
			return e.Name == senderSentinel
		case *ast.SelectorExpr:
			return e.Sel.Name == senderSentinel
		}
		return false
	}
	allowed := map[ast.Node]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.ValueSpec:
			for _, id := range n.Names {
				if id.Name == senderSentinel {
					allowed[id] = true
					c.declared[dir]++
				}
			}
		case *ast.CallExpr:
			fn, ok := n.Fun.(*ast.SelectorExpr)
			if !ok || fn.Sel.Name != "Is" || len(n.Args) != 2 || !isSentinel(n.Args[1]) {
				break
			}
			if pkg, ok := fn.X.(*ast.Ident); ok && errorsPkg != "" && pkg.Name == errorsPkg {
				allowed[n.Args[1]] = true
				c.compared[dir]++
			}
		}
		return true
	})
	ast.Inspect(file, func(n ast.Node) bool {
		if e, ok := n.(ast.Expr); ok && isSentinel(e) {
			if !allowed[n] {
				c.offenders = append(c.offenders, path+":"+strconv.Itoa(fset.Position(n.Pos()).Line))
			}
			// A selector's name is not a use of its own.
			return false
		}
		return true
	})
}
