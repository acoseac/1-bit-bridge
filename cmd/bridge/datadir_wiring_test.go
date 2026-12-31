package main

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestEveryProductionReaderOfALibraryIsGivenTheDataDirectory: the bridge's own
// data directory is never served as library content, which a Resolver, a
// Scanner and an upload Manager each decide from the data directory they are
// given. Every one built outside a test is here, with the call that gives it.
// serve identifies the data directory once and gives it to the Resolver
// api.New builds, which every reader of serve's shares, to its Scanner and to
// its upload Manager, and bridge scan to its own Scanner; the commands that
// only read the index name it. The sweeps' question whether the library and
// the variants directory overlap reads no library, and identifies the data
// directory to ask it what the scan passes over. A new one joins the list with
// its own call.
func TestEveryProductionReaderOfALibraryIsGivenTheDataDirectory(t *testing.T) {
	builds := map[string]string{
		"New":        "github.com/acoseac/1-bit-bridge/internal/fs",
		"NewScanner": "github.com/acoseac/1-bit-bridge/internal/manifest",
		"NewManager": "github.com/acoseac/1-bit-bridge/internal/upload",
	}
	gives := []string{"IdentifyDataDir", "SetDataDir", "WithDataDir"}
	var got []string
	eachProductionFile(t, func(fset *token.FileSet, rel string, f *ast.File) {
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			switch name := sel.Sel.Name; {
			case slices.Contains(gives, name):
				got = append(got, rel+": "+sourceOf(t, fset, call))
			case builds[name] != "" && isCallTo(call, importedAs(f, builds[name]), name):
				got = append(got, rel+": "+sourceOf(t, fset, call.Fun))
			}
			return true
		})
	})
	slices.Sort(got)
	want := []string{
		"cmd/bridge/analyze.go: bridgefs.New",
		"cmd/bridge/analyze.go: bridgefs.New(cfg.LibraryRoots).WithDataDir(fsutil.DataDir{Dir: cfg.DataDir})",
		"cmd/bridge/main.go: apiSrv.Resolver().WithDataDir(dataDir)",
		"cmd/bridge/main.go: fsutil.IdentifyDataDir(cfg.DataDir)",
		"cmd/bridge/main.go: fsutil.IdentifyDataDir(cfg.DataDir)",
		"cmd/bridge/main.go: manifest.NewScanner",
		"cmd/bridge/main.go: manifest.NewScanner",
		"cmd/bridge/main.go: scanner.SetDataDir(dataDir)",
		"cmd/bridge/main.go: scanner.SetDataDir(dataDir)",
		"cmd/bridge/main.go: upload.NewManager",
		"cmd/bridge/main.go: upload.WithDataDir(dataDir)",
		"cmd/bridge/upscale.go: bridgefs.New",
		"cmd/bridge/upscale.go: bridgefs.New(cfg.LibraryRoots).WithDataDir(fsutil.DataDir{Dir: cfg.DataDir})",
		"internal/api/api.go: bridgefs.New",
		"internal/fs/fs.go: New(r.Roots()).WithDataDir(r.dataDir)",
		"internal/integrity/library_layout.go: fsutil.IdentifyDataDir(l.DataDir)",
	}
	if !slices.Equal(got, want) {
		t.Errorf("the production readers of a library and the data directory each is given are\n\t%s\nwant\n\t%s",
			strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
	}
}

// sourceOf is n as Go source, on one line.
func sourceOf(t *testing.T, fset *token.FileSet, n ast.Node) string {
	t.Helper()
	var b bytes.Buffer
	if err := printer.Fprint(&b, fset, n); err != nil {
		t.Fatal(err)
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// eachProductionFile parses every Go file of this repository but a test and
// hands each to fn, with its path relative to the repository's root.
func eachProductionFile(t *testing.T, fn func(fset *token.FileSet, rel string, f *ast.File)) {
	t.Helper()
	root := repoRootForCitations(t)
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skipsForCitations(root, path, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || goToolIgnores(name) {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		fn(fset, filepath.ToSlash(rel), f)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// importedAs is the name f refers to the package at path by, "" when f does
// not import it.
func importedAs(f *ast.File, path string) string {
	for _, spec := range f.Imports {
		if p, err := strconv.Unquote(spec.Path.Value); err != nil || p != path {
			continue
		}
		if spec.Name != nil {
			return spec.Name.Name
		}
		return filepath.Base(path)
	}
	return ""
}

// isCallTo reports whether call calls pkg.name, pkg being a package's name in
// the file ("" never matches).
func isCallTo(call *ast.CallExpr, pkg, name string) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || pkg == "" || sel.Sel.Name != name {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == pkg
}
