package statewire_test

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/api/statewire"
)

// errorPair is a status and an error code, as PROTOCOL.md's table pairs them.
type errorPair struct {
	Status int    `json:"status"`
	Code   string `json:"code"`
}

// surfaceGolden is surface.json: the routes, the protected writes, the new
// error pairs, the existing pairs the contract refers to, and every
// exported constant by name.
type surfaceGolden struct {
	Routes          []statewire.Route          `json:"routes"`
	ProtectedWrites []statewire.Route          `json:"protectedWrites"`
	Errors          []errorPair                `json:"errors"`
	References      []errorPair                `json:"references"`
	Constants       map[string]json.RawMessage `json:"constants"`
}

func loadSurface(t *testing.T) (surfaceGolden, map[string]json.RawMessage) {
	t.Helper()
	raw := readGolden(t, "surface.json")
	var g surfaceGolden
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&g); err != nil {
		t.Fatal(err)
	}
	var parts map[string]json.RawMessage
	if err := json.Unmarshal(raw, &parts); err != nil {
		t.Fatal(err)
	}
	return g, parts
}

// TestTheRoutesAreTheSurfaceGolden: Routes and ProtectedWrites are the
// golden's lists, decoded and encoded, in order, and each call hands out
// a list of its own, so no caller can change what the next one reads.
func TestTheRoutesAreTheSurfaceGolden(t *testing.T) {
	g, parts := loadSurface(t)
	for _, tc := range []struct {
		name string
		got  func() []statewire.Route
		want []statewire.Route
	}{
		{"routes", statewire.Routes, g.Routes},
		{"protectedWrites", statewire.ProtectedWrites, g.ProtectedWrites},
	} {
		got := tc.got()
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", tc.name, got, tc.want)
		}
		if enc, err := json.Marshal(got); err != nil || !bytes.Equal(enc, compact(t, parts[tc.name])) {
			t.Errorf("%s encodes as %s (%v), want the golden's bytes", tc.name, enc, err)
		}
		got[0].Path = "/changed"
		for i := range got {
			if len(got[i].Headers) > 0 {
				got[i].Headers[0] = "X-Changed"
			}
		}
		if !reflect.DeepEqual(tc.got(), tc.want) {
			t.Errorf("%s: a change to one call's list reached the next call's", tc.name)
		}
	}
}

// exportedConstants reads the package's own source, its test files left
// out, and returns every exported constant's exact value by name: a
// string quoted, an integer in decimal.
func exportedConstants(t *testing.T) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	conf := types.Config{Importer: importer.ForCompiler(fset, "source", nil)}
	pkg, err := conf.Check("statewire", fset, files, nil)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, name := range pkg.Scope().Names() {
		if c, ok := pkg.Scope().Lookup(name).(*types.Const); ok && c.Exported() {
			out[name] = c.Val().ExactString()
		}
	}
	return out
}

// TestEveryExportedConstantIsInTheSurfaceGolden: the package's exported
// constants are exactly surface.json's, name for name and value for value,
// so a constant cannot be added, renamed or changed without its golden,
// which the app's mirror copies.
func TestEveryExportedConstantIsInTheSurfaceGolden(t *testing.T) {
	g, _ := loadSurface(t)
	want := map[string]string{}
	for name, raw := range g.Constants {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			want[name] = strconv.Quote(s)
			continue
		}
		want[name] = string(raw)
	}
	got := exportedConstants(t)
	if !maps.Equal(got, want) {
		for _, name := range slices.Sorted(maps.Keys(got)) {
			if want[name] != got[name] {
				t.Errorf("constant %s = %s, the golden says %q", name, got[name], want[name])
			}
		}
		for _, name := range slices.Sorted(maps.Keys(want)) {
			if _, ok := got[name]; !ok {
				t.Errorf("the golden names %s = %s, which the package does not declare", name, want[name])
			}
		}
	}
}

// TestTheReservedErrorsAreTheCodeConstants: the golden's new pairs are one
// pair for each Code constant, none twice, and none an existing pair the
// contract refers to.
func TestTheReservedErrorsAreTheCodeConstants(t *testing.T) {
	g, _ := loadSurface(t)
	var codes []string
	for name, v := range exportedConstants(t) {
		if strings.HasPrefix(name, "Code") {
			codes = append(codes, v)
		}
	}
	var inGolden []string
	for _, p := range g.Errors {
		inGolden = append(inGolden, strconv.Quote(p.Code))
		if slices.ContainsFunc(g.References, func(r errorPair) bool { return r.Code == p.Code }) {
			t.Errorf("%d %s is both new and an existing pair", p.Status, p.Code)
		}
	}
	slices.Sort(codes)
	slices.Sort(inGolden)
	if !slices.Equal(codes, inGolden) || len(slices.Compact(slices.Clone(inGolden))) != len(inGolden) {
		t.Errorf("the golden's new codes %v, the Code constants %v", inGolden, codes)
	}
}

// TestEveryRefusalIsAPairTheSurfaceNames: every refusal the goldens hold,
// by its status and code, is a pair surface.json reserves or one it names
// from PROTOCOL.md's table, and every reserved pair is answered by at
// least one golden.
func TestEveryRefusalIsAPairTheSurfaceNames(t *testing.T) {
	g, _ := loadSurface(t)
	known := append(slices.Clone(g.Errors), g.References...)
	seen := map[errorPair]bool{}
	entries, err := os.ReadDir("testdata")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		var f struct {
			Cases []goldenCase `json:"cases"`
		}
		if err := json.Unmarshal(readGolden(t, e.Name()), &f); err != nil {
			t.Fatal(err)
		}
		for _, c := range f.Cases {
			if c.Status < 400 {
				continue
			}
			var env envelope
			if err := json.Unmarshal(c.JSON, &env); err != nil {
				t.Fatal(err)
			}
			p := errorPair{c.Status, env.Error}
			if !slices.Contains(known, p) {
				t.Errorf("%s: %s answers %d %s, which the surface does not name", e.Name(), c.Name, p.Status, p.Code)
			}
			seen[p] = true
		}
	}
	for _, p := range g.Errors {
		if !seen[p] {
			t.Errorf("no golden answers %d %s", p.Status, p.Code)
		}
	}
}
