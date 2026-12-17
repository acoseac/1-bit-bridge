package manifest

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/sweeptest"
)

// durableHistorySite identifies one file, enclosing top-level declaration,
// watched symbol, and occurrence kind ("decl", "interface_decl", "ref",
// "durable_field_decl", or "durable_selector").
type durableHistorySite struct {
	file, decl, symbol, kind string
}

func (s durableHistorySite) String() string {
	return fmt.Sprintf("%s [%s] %s (%s)", s.file, s.decl, s.symbol, s.kind)
}

// watchedDurableHistorySymbols is the complete symbol set covering the
// dedicated durable history writer, its checkout/sync helpers, its state and
// hook types, and its unserved HTTP handler and narrow store interface.
var watchedDurableHistorySymbols = map[string]bool{
	"openDurableHistoryDB":         true,
	"ensureDurableDB":              true,
	"checkoutDurableConn":          true,
	"ensureDurableParentSynced":    true,
	"checkDurableReady":            true,
	"dHooks":                       true,
	"InsertIdentifiedHistoryBatch": true,
	"CheckpointDurableHistory":     true,
	"durableHistoryState":          true,
	"durableHistoryHooks":          true,
	"handleIdentifiedHistoryBatch": true,
	"identifiedHistoryStore":       true,
}

// permittedDurableHistorySites pins every allowed occurrence of the watched
// durable history symbols and every direct Store.durable access in
// internal/manifest outside history_identified.go, with exact counts so an
// empty walk, stale allowlist, or newly added production caller, method value,
// method expression, interface reference, or registration fails immediately.
var permittedDurableHistorySites = map[durableHistorySite]int{
	// Dormant writer declarations and internal chain in internal/manifest/history_identified.go.
	{"internal/manifest/history_identified.go", "type durableHistoryState", "durableHistoryState", "decl"}:                   1,
	{"internal/manifest/history_identified.go", "type durableHistoryState", "durableHistoryHooks", "ref"}:                    1,
	{"internal/manifest/history_identified.go", "type durableHistoryHooks", "durableHistoryHooks", "decl"}:                   1,
	{"internal/manifest/history_identified.go", "func dHooks", "dHooks", "decl"}:                                             1,
	{"internal/manifest/history_identified.go", "func dHooks", "durableHistoryHooks", "ref"}:                                 2,
	{"internal/manifest/history_identified.go", "func checkDurableReady", "checkDurableReady", "decl"}:                       1,
	{"internal/manifest/history_identified.go", "func checkDurableReady", "dHooks", "ref"}:                                   1,
	{"internal/manifest/history_identified.go", "func openDurableHistoryDB", "openDurableHistoryDB", "decl"}:                 1,
	{"internal/manifest/history_identified.go", "func ensureDurableDB", "ensureDurableDB", "decl"}:                           1,
	{"internal/manifest/history_identified.go", "func ensureDurableDB", "dHooks", "ref"}:                                     1,
	{"internal/manifest/history_identified.go", "func ensureDurableDB", "openDurableHistoryDB", "ref"}:                       1,
	{"internal/manifest/history_identified.go", "func checkoutDurableConn", "checkoutDurableConn", "decl"}:                   1,
	{"internal/manifest/history_identified.go", "func checkoutDurableConn", "ensureDurableDB", "ref"}:                        1,
	{"internal/manifest/history_identified.go", "func checkoutDurableConn", "dHooks", "ref"}:                                 1,
	{"internal/manifest/history_identified.go", "func ensureDurableParentSynced", "ensureDurableParentSynced", "decl"}:       1,
	{"internal/manifest/history_identified.go", "func ensureDurableParentSynced", "dHooks", "ref"}:                           1,
	{"internal/manifest/history_identified.go", "func InsertIdentifiedHistoryBatch", "InsertIdentifiedHistoryBatch", "decl"}: 1,
	{"internal/manifest/history_identified.go", "func InsertIdentifiedHistoryBatch", "checkDurableReady", "ref"}:             1,
	{"internal/manifest/history_identified.go", "func InsertIdentifiedHistoryBatch", "checkoutDurableConn", "ref"}:           1,
	{"internal/manifest/history_identified.go", "func InsertIdentifiedHistoryBatch", "dHooks", "ref"}:                        1,
	{"internal/manifest/history_identified.go", "func InsertIdentifiedHistoryBatch", "ensureDurableParentSynced", "ref"}:     1,
	{"internal/manifest/history_identified.go", "func CheckpointDurableHistory", "CheckpointDurableHistory", "decl"}:         1,
	{"internal/manifest/history_identified.go", "func CheckpointDurableHistory", "checkDurableReady", "ref"}:                 1,
	{"internal/manifest/history_identified.go", "func CheckpointDurableHistory", "checkoutDurableConn", "ref"}:               1,
	{"internal/manifest/history_identified.go", "func CheckpointDurableHistory", "ensureDurableParentSynced", "ref"}:         1,

	// Store field, Close fence, and openConnections accounting (never acquisition).
	{"internal/manifest/store.go", "type Store", "durableHistoryState", "ref"}:                      1,
	{"internal/manifest/store.go", "type Store", "durable", "durable_field_decl"}:                   1,
	{"internal/manifest/store.go", "func Close", "durable", "durable_selector"}:                     4,
	{"internal/manifest/store_open_lock.go", "func openConnections", "durable", "durable_selector"}: 4,

	// Dormant HTTP handler and narrow local interface in internal/api/history_identified.go.
	// handleIdentifiedHistoryBatch itself has zero production references or registrations.
	{"internal/api/history_identified.go", "type identifiedHistoryStore", "identifiedHistoryStore", "decl"}:                 1,
	{"internal/api/history_identified.go", "type identifiedHistoryStore", "InsertIdentifiedHistoryBatch", "interface_decl"}: 1,
	{"internal/api/history_identified.go", "func handleIdentifiedHistoryBatch", "handleIdentifiedHistoryBatch", "decl"}:     1,
	{"internal/api/history_identified.go", "func handleIdentifiedHistoryBatch", "identifiedHistoryStore", "ref"}:            1,
	{"internal/api/history_identified.go", "func handleIdentifiedHistoryBatch", "InsertIdentifiedHistoryBatch", "ref"}:      1,
}

// permittedDirectDurableSubfields pins the exact sub-fields of Store.durable
// that Close (shutdown fence) and openConnections (drain accounting) may touch
// outside history_identified.go, distinguishing them from pool acquisition.
var permittedDirectDurableSubfields = map[string]map[string]int{
	"internal/manifest/store.go|func Close":                     {"mu": 2, "closed": 1, "db": 1},
	"internal/manifest/store_open_lock.go|func openConnections": {"mu": 2, "db": 1, "pending": 1},
}

// TestDurableHistoryWriterIsUnreachableInProduction walks every non-test .go
// file on disk across the entire module (regardless of OS suffix or build
// tags) and inspects every identifier and selector across all top-level
// FuncDecl and GenDecl nodes. It proves that the dedicated durable history
// writer chain and its unserved HTTP handler have no production caller,
// registration, method value, method expression, callback, or alias, that
// direct Store.durable access outside history_identified.go is limited to
// Close and openConnections, and that test-only support files carry no
// production reachability to the writer.
func TestDurableHistoryWriterIsUnreachableInProduction(t *testing.T) {
	root := moduleRoot(t)
	fset := token.NewFileSet()
	found := map[durableHistorySite]int{}
	subfields := map[string]map[string]int{}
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
		outsideWriter := inManifest && rel != "internal/manifest/history_identified.go"
		// Pre-scan selector chains `x.durable.<subField>` outside history_identified.go
		// to verify Close and openConnections touch only fence/accounting fields.
		if outsideWriter {
			ast.Inspect(rootNode, func(n ast.Node) bool {
				outer, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				inner, ok := outer.X.(*ast.SelectorExpr)
				if !ok || inner.Sel.Name != "durable" {
					return true
				}
				key := rel + "|" + decl
				if subfields[key] == nil {
					subfields[key] = map[string]int{}
				}
				subfields[key][outer.Sel.Name]++
				return true
			})
		}

		ast.Inspect(rootNode, func(n ast.Node) bool {
			if n == nil {
				return false
			}
			switch x := n.(type) {
			case *ast.InterfaceType:
				if x.Methods != nil {
					for _, field := range x.Methods.List {
						for _, name := range field.Names {
							if watchedDurableHistorySymbols[name.Name] {
								record(rel, decl, name.Name, "interface_decl")
							}
						}
						// Walk method signature types for any watched type references.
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
				if outsideWriter && x.Fields != nil {
					for _, field := range x.Fields.List {
						for _, name := range field.Names {
							if name.Name == "durable" {
								record(rel, decl, "durable", "durable_field_decl")
							}
						}
					}
				}
				return true
			case *ast.SelectorExpr:
				if outsideWriter && x.Sel.Name == "durable" {
					record(rel, decl, "durable", "durable_selector")
				}
				return true
			case *ast.KeyValueExpr:
				if outsideWriter {
					if id, ok := x.Key.(*ast.Ident); ok && id.Name == "durable" {
						record(rel, decl, "durable", "durable_selector")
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
		// Decided from the name before anything is opened.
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

	// Vacuous-pass guards: ensure the walk actually parsed production sources
	// across the module, including the dormant files and test-support files.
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
		"internal/backup/backuptest/backuptest.go",
		"cmd/bridge/main.go",
	} {
		if !seenFiles[mustSee] {
			t.Fatalf("sweep did not parse required file %s", mustSee)
		}
	}

	// Verify exact match against permittedDurableHistorySites (both unexpected
	// sites and missing/count-mismatched expected sites fail).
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
				t.Errorf("unexpected production reference to dormant durable history symbol: %s (count=%d)", s, got)
			} else {
				t.Errorf("durable history site count mismatch for %s: got %d, want %d", s, got, want)
			}
		}
	}
	if totalFound != totalWant || totalWant == 0 {
		t.Errorf("total durable history site count = %d, want %d", totalFound, totalWant)
	}

	// Verify Store.durable direct accesses outside history_identified.go touch
	// only Close fence and openConnections accounting sub-fields.
	for key, gotFields := range subfields {
		wantFields, ok := permittedDirectDurableSubfields[key]
		if !ok {
			t.Errorf("unexpected direct Store.durable sub-field access in %s: %v", key, gotFields)
			continue
		}
		for field, gotN := range gotFields {
			if wantN := wantFields[field]; gotN != wantN {
				t.Errorf("%s touches Store.durable.%s %d time(s), want %d", key, field, gotN, wantN)
			}
		}
	}
	for key, wantFields := range permittedDirectDurableSubfields {
		gotFields := subfields[key]
		for field, wantN := range wantFields {
			if gotFields[field] != wantN {
				t.Errorf("%s touched Store.durable.%s %d time(s), want %d", key, field, gotFields[field], wantN)
			}
		}
	}
}
