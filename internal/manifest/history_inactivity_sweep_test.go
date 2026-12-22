package manifest

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/sweeptest"
)

// durableHistorySite identifies one file, enclosing top-level declaration,
// watched symbol, and occurrence kind.
type durableHistorySite struct {
	file, decl, symbol, kind string
}

func (s durableHistorySite) String() string {
	return fmt.Sprintf("%s [%s] %s (%s)", s.file, s.decl, s.symbol, s.kind)
}

// watchedDurableHistorySymbols covers the pinned identified history writer,
// its helpers and hooks, and its unserved HTTP handler and narrow interface.
var watchedDurableHistorySymbols = map[string]bool{
	"InsertIdentifiedHistoryBatch": true,
	"runIdentifiedTx":              true,
	"raiseIdentifiedSafety":        true,
	"restoreIdentifiedSafety":      true,
	"checkIdentifiedReady":         true,
	"idHooks":                      true,
	"identifiedHistoryHooks":       true,
	"identifiedHooks":              true,
	"handleIdentifiedHistoryBatch": true,
	"identifiedHistoryStore":       true,
}

var permittedDurableHistorySites = map[durableHistorySite]int{
	// Dormant writer declarations and internal chain in internal/manifest/history_identified.go.
	{"internal/manifest/history_identified.go", "type identifiedHistoryHooks", "identifiedHistoryHooks", "decl"}:             1,
	{"internal/manifest/history_identified.go", "func idHooks", "idHooks", "decl"}:                                           1,
	{"internal/manifest/history_identified.go", "func idHooks", "identifiedHistoryHooks", "ref"}:                             2,
	{"internal/manifest/history_identified.go", "func idHooks", "identifiedHooks", "ref"}:                                    2,
	{"internal/manifest/history_identified.go", "func checkIdentifiedReady", "checkIdentifiedReady", "decl"}:                 1,
	{"internal/manifest/history_identified.go", "func checkIdentifiedReady", "identifiedHistoryHooks", "ref"}:                1,
	{"internal/manifest/history_identified.go", "func raiseIdentifiedSafety", "raiseIdentifiedSafety", "decl"}:               1,
	{"internal/manifest/history_identified.go", "func raiseIdentifiedSafety", "identifiedHistoryHooks", "ref"}:               1,
	{"internal/manifest/history_identified.go", "func restoreIdentifiedSafety", "restoreIdentifiedSafety", "decl"}:           1,
	{"internal/manifest/history_identified.go", "func restoreIdentifiedSafety", "identifiedHistoryHooks", "ref"}:             1,
	{"internal/manifest/history_identified.go", "func runIdentifiedTx", "runIdentifiedTx", "decl"}:                           1,
	{"internal/manifest/history_identified.go", "func runIdentifiedTx", "identifiedHistoryHooks", "ref"}:                     1,
	{"internal/manifest/history_identified.go", "func InsertIdentifiedHistoryBatch", "InsertIdentifiedHistoryBatch", "decl"}: 1,
	{"internal/manifest/history_identified.go", "func InsertIdentifiedHistoryBatch", "idHooks", "ref"}:                       1,
	{"internal/manifest/history_identified.go", "func InsertIdentifiedHistoryBatch", "checkIdentifiedReady", "ref"}:          1,
	{"internal/manifest/history_identified.go", "func InsertIdentifiedHistoryBatch", "raiseIdentifiedSafety", "ref"}:         1,
	{"internal/manifest/history_identified.go", "func InsertIdentifiedHistoryBatch", "restoreIdentifiedSafety", "ref"}:       1,
	{"internal/manifest/history_identified.go", "func InsertIdentifiedHistoryBatch", "runIdentifiedTx", "ref"}:               1,

	// Store struct field declaration alone (production never sets or reads it outside idHooks).
	{"internal/manifest/store.go", "type Store", "identifiedHooks", "field_decl"}: 1,
	{"internal/manifest/store.go", "type Store", "identifiedHistoryHooks", "ref"}: 1,

	// Dormant HTTP handler and narrow interface in internal/api/history_identified.go.
	{"internal/api/history_identified.go", "type identifiedHistoryStore", "identifiedHistoryStore", "decl"}:                 1,
	{"internal/api/history_identified.go", "type identifiedHistoryStore", "InsertIdentifiedHistoryBatch", "interface_decl"}: 1,
	{"internal/api/history_identified.go", "func handleIdentifiedHistoryBatch", "handleIdentifiedHistoryBatch", "decl"}:     1,
	{"internal/api/history_identified.go", "func handleIdentifiedHistoryBatch", "identifiedHistoryStore", "ref"}:            1,
	{"internal/api/history_identified.go", "func handleIdentifiedHistoryBatch", "InsertIdentifiedHistoryBatch", "ref"}:      1,
}

// manifestSQLOpenSites pins the exact production sql.Open / sql.OpenDB /
// openStoreDB call sites in internal/manifest matching main (no second pool).
var manifestSQLOpenSites = map[sqlOpenSite][]string{
	{"internal/manifest/migration_pending.go", "PendingMigrations"}:      {"sql.Open"},
	{"internal/manifest/settle.go", "settleConnection"}:                  {"sql.Open"},
	{"internal/manifest/store.go", "openStore"}:                          {"openStoreDB"},
	{"internal/manifest/store_open_busy.go", "openStoreDB"}:              {"sql.Open"},
	{"internal/manifest/test_seams.go", "WriteDatabaseAtVersionForTest"}: {"sql.Open"},
}

// TestDurableHistoryWriterIsUnreachableInProduction is the single inactivity
// sweep over every non-test .go file in the module:
//   - the writer and handler are reachable only through the permitted unrouted chain;
//   - no route literal serves /v1/history/identified-batch outside statewire/surface.go;
//   - internal/manifest calls sql.Open, sql.OpenDB, and openStoreDB only where main does;
//   - production never sets or assigns identifiedHooks.
func TestDurableHistoryWriterIsUnreachableInProduction(t *testing.T) {
	root := moduleRoot(t)
	fset := token.NewFileSet()
	found := map[durableHistorySite]int{}
	manifestOpens := map[sqlOpenSite][]string{}
	routeLiterals := map[string]int{}
	seenFiles := map[string]bool{}
	var parsedCount int

	record := func(file, decl, symbol, kind string) {
		found[durableHistorySite{file, decl, symbol, kind}]++
	}

	inspectNode := func(rel, decl string, rootNode ast.Node, skipIdent *ast.Ident) {
		if rootNode == nil {
			return
		}
		inManifest := strings.HasPrefix(rel, "internal/manifest/")
		ast.Inspect(rootNode, func(n ast.Node) bool {
			if n == nil {
				return false
			}
			switch x := n.(type) {
			case *ast.BasicLit:
				if x.Kind == token.STRING {
					if v, err := strconv.Unquote(x.Value); err == nil && strings.Contains(v, "/v1/history/identified-batch") {
						routeLiterals[rel]++
					}
				}
				return false
			case *ast.AssignStmt:
				for _, lhs := range x.Lhs {
					if sel, ok := lhs.(*ast.SelectorExpr); ok && sel.Sel.Name == "identifiedHooks" {
						t.Errorf("%s [%s]: production assigns identifiedHooks", rel, decl)
					}
				}
				return true
			case *ast.KeyValueExpr:
				if id, ok := x.Key.(*ast.Ident); ok && id.Name == "identifiedHooks" {
					t.Errorf("%s [%s]: production initializes identifiedHooks in composite literal", rel, decl)
				}
				return true
			case *ast.InterfaceType:
				if x.Methods != nil {
					for _, field := range x.Methods.List {
						for _, name := range field.Names {
							if watchedDurableHistorySymbols[name.Name] {
								record(rel, decl, name.Name, "interface_decl")
							}
						}
						if field.Type != nil {
							ast.Inspect(field.Type, func(inner ast.Node) bool {
								if id, ok := inner.(*ast.Ident); ok && watchedDurableHistorySymbols[id.Name] {
									record(rel, decl, id.Name, "ref")
								}
								return true
							})
						}
					}
				}
				return false
			case *ast.StructType:
				if x.Fields != nil {
					for _, field := range x.Fields.List {
						for _, name := range field.Names {
							if watchedDurableHistorySymbols[name.Name] {
								record(rel, decl, name.Name, "field_decl")
							}
						}
						if field.Type != nil {
							ast.Inspect(field.Type, func(inner ast.Node) bool {
								if id, ok := inner.(*ast.Ident); ok && watchedDurableHistorySymbols[id.Name] {
									record(rel, decl, id.Name, "ref")
								}
								return true
							})
						}
					}
				}
				return false
			case *ast.CallExpr:
				if inManifest {
					site := sqlOpenSite{rel, strings.TrimPrefix(decl, "func ")}
					if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
						if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "sql" && (sel.Sel.Name == "Open" || sel.Sel.Name == "OpenDB") {
							manifestOpens[site] = append(manifestOpens[site], "sql."+sel.Sel.Name)
						}
					}
					if calleeName(x) == "openStoreDB" {
						manifestOpens[site] = append(manifestOpens[site], "openStoreDB")
					}
				}
				return true
			case *ast.Ident:
				if x == skipIdent {
					return false
				}
				if watchedDurableHistorySymbols[x.Name] {
					record(rel, decl, x.Name, "ref")
				}
				return false
			}
			return true
		})
	}

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if path != root && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "testdata" ||
				name == "vendor" || sweeptest.IsOtherCheckout(root, path) || sweeptest.IsMakeTestTmpDir(root, path)) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return fmt.Errorf("parse %s: %w", rel, err)
		}
		parsedCount++
		seenFiles[rel] = true

		for _, imp := range f.Imports {
			if imp.Path == nil {
				continue
			}
			impPath, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				return fmt.Errorf("%s: bad import %s: %w", rel, imp.Path.Value, err)
			}
			if impPath == "github.com/acoseac/1-bit-bridge/internal/backup/backuptest" {
				t.Errorf("%s imports test-only package %s in non-test source", rel, impPath)
			}
			if imp.Name != nil && watchedDurableHistorySymbols[imp.Name.Name] {
				record(rel, "import", imp.Name.Name, "ref")
			}
		}

		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				enclosing := "func " + d.Name.Name
				if watchedDurableHistorySymbols[d.Name.Name] {
					record(rel, enclosing, d.Name.Name, "decl")
				}
				inspectNode(rel, enclosing, d, d.Name)
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						enclosing := "type " + s.Name.Name
						if watchedDurableHistorySymbols[s.Name.Name] {
							record(rel, enclosing, s.Name.Name, "decl")
						}
						inspectNode(rel, enclosing, s, s.Name)
					case *ast.ValueSpec:
						names := make([]string, 0, len(s.Names))
						for _, id := range s.Names {
							names = append(names, id.Name)
						}
						enclosing := d.Tok.String() + " " + strings.Join(names, ",")
						inspectNode(rel, enclosing, s, nil)
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if parsedCount < 100 {
		t.Fatalf("parsed only %d non-test .go files, want >= 100", parsedCount)
	}
	for _, mustSee := range []string{
		"internal/manifest/history_identified.go",
		"internal/manifest/store.go",
		"internal/manifest/store_open_lock.go",
		"internal/manifest/test_seams.go",
		"internal/api/history_identified.go",
		"internal/api/route_classification.go",
		"internal/api/statewire/surface.go",
		"internal/backup/backuptest/backuptest.go",
		"cmd/bridge/main.go",
	} {
		if !seenFiles[mustSee] {
			t.Fatalf("sweep did not parse required file %s", mustSee)
		}
	}

	// 1. Exact reachability match for the dormant writer and handler symbols.
	var sites []durableHistorySite
	seenSites := map[durableHistorySite]bool{}
	for s := range found {
		sites = append(sites, s)
		seenSites[s] = true
	}
	for s := range permittedDurableHistorySites {
		if !seenSites[s] {
			sites = append(sites, s)
		}
	}
	sort.Slice(sites, func(i, j int) bool { return sites[i].String() < sites[j].String() })
	totalFound, totalWant := 0, 0
	for _, s := range sites {
		got := found[s]
		want := permittedDurableHistorySites[s]
		totalFound += got
		totalWant += want
		if got != want {
			if want == 0 {
				t.Errorf("unexpected production reference to dormant history symbol: %s (count=%d)", s, got)
			} else {
				t.Errorf("history symbol count mismatch for %s: got %d, want %d", s, got, want)
			}
		}
	}
	if totalFound != totalWant || totalWant == 0 {
		t.Errorf("total history symbol count = %d, want %d", totalFound, totalWant)
	}

	// 2. No production file outside statewire/surface.go mentions the reserved route literal.
	for file, n := range routeLiterals {
		if file != "internal/api/statewire/surface.go" {
			t.Errorf("%s carries /v1/history/identified-batch literal %d time(s) in production source", file, n)
		}
	}
	if routeLiterals["internal/api/statewire/surface.go"] == 0 {
		t.Errorf("expected reserved route constant in internal/api/statewire/surface.go")
	}

	// 3. internal/manifest calls sql.Open, sql.OpenDB, and openStoreDB only where main does.
	for site, got := range manifestOpens {
		sort.Strings(got)
		want, ok := manifestSQLOpenSites[site]
		if !ok {
			t.Errorf("unexpected DB open call in %s [%s]: %v", site.file, site.fn, got)
			continue
		}
		if !slices.Equal(got, want) {
			t.Errorf("DB open calls in %s [%s] = %v, want %v", site.file, site.fn, got, want)
		}
	}
	for site, want := range manifestSQLOpenSites {
		got := manifestOpens[site]
		sort.Strings(got)
		if !slices.Equal(got, want) {
			t.Errorf("missing/mismatched expected DB open calls in %s [%s]: got %v, want %v", site.file, site.fn, got, want)
		}
	}
}
