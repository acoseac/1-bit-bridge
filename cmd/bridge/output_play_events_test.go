package main

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/acoseac/1-bit-bridge/internal/player/engine"
	"github.com/acoseac/1-bit-bridge/internal/player/playback"
)

// bridge output play's event wrapper (playEvents, output_play_print.go)
// stands between the player's backend and the harness's engine. The backend
// asserts each optional capability of the engine's Events on the wrapper, so
// a capability the wrapper does not take never reaches the harness's engine,
// which then decides otherwise than serve's, whose backend reports to the
// engine itself (B1245: the installation, CurrentOccurrence, was one). These
// tests hold the wrapper to every capability the engine's own Events takes,
// read from the engine's source, and drive the harness's engine through its
// tee.

// enginePackagePath is the engine package's import path.
const enginePackagePath = "github.com/acoseac/1-bit-bridge/internal/player/engine"

// playEventsExempt lists the capabilities of the engine's Events the wrapper
// leaves out on purpose, each with its reason. None since B1245: the wrapper
// takes all seven (B1041's HistoryEvents the seventh), and an entry here is
// held to a capability the engine still has and the wrapper does not
// implement.
var playEventsExempt = map[string]string{}

// engineEventsCensus is what the engine package's non-test files declare that
// the wrapper is held to: each interface by name with its methods, an
// interface one embeds expanded and a type alias, or a type defined over an
// interface, taken as the interface it names, in the engine or in a package it
// imports (interfaceResolver); why an interface's methods could not all be
// read; and the methods the engine's own Events, *events, declares. A
// constraint, an interface holding a type set, is none: nothing implements or
// asserts one.
type engineEventsCensus struct {
	ifaces map[string][]string
	unread map[string]string
	events map[string]bool
}

// The kinds of type the census tells apart.
const (
	notInterface = iota
	anInterface
	aConstraint
)

// typeDecl is a type a package declares at its top level, and the file that
// declares it, whose imports its names are resolved by.
type typeDecl struct {
	spec *ast.TypeSpec
	file *ast.File
}

// interfaceResolver reads interfaces across packages for the census: the
// engine's own from its files, and each package one of them names, found by
// go/build from the engine's directory and parsed once, by its import path.
type interfaceResolver struct {
	fset  *token.FileSet
	dir   string
	decls map[string]map[string]typeDecl
	names map[string]string
	errs  map[string]error
}

func newInterfaceResolver(fset *token.FileSet, dir string) *interfaceResolver {
	return &interfaceResolver{fset: fset, dir: dir, decls: map[string]map[string]typeDecl{}, names: map[string]string{}, errs: map[string]error{}}
}

// add keeps files as the package at path, named name.
func (r *interfaceResolver) add(path, name string, files []*ast.File) {
	d := map[string]typeDecl{}
	for _, f := range files {
		for _, gd := range f.Decls {
			if gd, ok := gd.(*ast.GenDecl); ok && gd.Tok == token.TYPE {
				for _, sp := range gd.Specs {
					ts := sp.(*ast.TypeSpec)
					d[ts.Name.Name] = typeDecl{spec: ts, file: f}
				}
			}
		}
	}
	r.decls[path], r.names[path] = d, name
}

// load reads the package at path, once: the files go/build selects for this
// platform, each read with its CRLF made LF.
func (r *interfaceResolver) load(path string) error {
	if _, ok := r.decls[path]; ok {
		return nil
	}
	if err, ok := r.errs[path]; ok {
		return err
	}
	p, err := build.Default.Import(path, r.dir, 0)
	var files []*ast.File
	for _, name := range p.GoFiles {
		if err != nil {
			break
		}
		var raw []byte
		if raw, err = os.ReadFile(filepath.Join(p.Dir, name)); err == nil {
			var f *ast.File
			if f, err = parser.ParseFile(r.fset, filepath.Join(p.Dir, name), strings.ReplaceAll(string(raw), "\r\n", "\n"), parser.SkipObjectResolution); err == nil {
				files = append(files, f)
			}
		}
	}
	if err != nil {
		r.errs[path] = err
		return err
	}
	r.add(path, p.Name, files)
	return nil
}

// typeBase is e with its parentheses and its type arguments taken off: the
// type a parenthesized type names, or an instantiation instantiates.
func typeBase(e ast.Expr) ast.Expr {
	for {
		switch x := e.(type) {
		case *ast.ParenExpr:
			e = x.X
		case *ast.IndexExpr:
			e = x.X
		case *ast.IndexListExpr:
			e = x.X
		default:
			return e
		}
	}
}

// ref is the type e names in f, a file of the package at path: that type's
// package's import path ("" for a predeclared name) and its name; false for
// an expression that names no type by name (a pointer, a function type), a
// name neither the package nor the universe declares (a type parameter, a dot
// import) or a package f does not import.
func (r *interfaceResolver) ref(path string, f *ast.File, e ast.Expr) (string, string, bool) {
	switch e := e.(type) {
	case *ast.Ident:
		if _, ok := r.decls[path][e.Name]; ok {
			return path, e.Name, true
		}
		if types.Universe.Lookup(e.Name) != nil {
			return "", e.Name, true
		}
	case *ast.SelectorExpr:
		x, ok := e.X.(*ast.Ident)
		if !ok {
			return "", "", false
		}
		// An import's local name is its own, or else its package's name, read
		// first where the path's last element is that name.
		for _, last := range []bool{true, false} {
			for _, imp := range f.Imports {
				p, _ := strconv.Unquote(imp.Path.Value)
				if imp.Name != nil {
					if last && imp.Name.Name == x.Name {
						return p, e.Sel.Name, true
					}
					continue
				}
				if (p[strings.LastIndex(p, "/")+1:] == x.Name) != last {
					continue
				}
				if r.load(p) == nil && r.names[p] == x.Name {
					return p, e.Sel.Name, true
				}
			}
		}
	}
	return "", "", false
}

// methods answers the type the package at path ("" for a predeclared type)
// declares as name: its kind, its methods, those of an interface it embeds and
// of the type an alias or a definition names followed wherever they are
// declared, a parenthesized type or an instantiation read as the type it
// names (typeBase), and why they could not all be read ("" when they could).
// An embedded ~T term, union or type literal other than an interface makes it
// a constraint, and a reason met through an instantiation names it
// (instantiation).
func (r *interfaceResolver) methods(path, name string, seen map[string]bool) ([]string, int, string) {
	if path == "" {
		switch name {
		case "error":
			return []string{"Error"}, anInterface, ""
		case "any":
			return nil, anInterface, ""
		case "comparable":
			return nil, aConstraint, ""
		}
		return nil, notInterface, ""
	}
	key := path + "." + name
	if seen[key] {
		return nil, anInterface, key + " names itself"
	}
	seen[key] = true
	defer delete(seen, key)
	if err := r.load(path); err != nil {
		return nil, anInterface, fmt.Sprintf("%s does not load: %v", path, err)
	}
	d, ok := r.decls[path][name]
	if !ok {
		return nil, anInterface, fmt.Sprintf("%s declares no %s", path, name)
	}
	switch ty := typeBase(d.spec.Type).(type) {
	case *ast.InterfaceType:
		var ms []string
		kind, unread := anInterface, ""
		for _, m := range ty.Methods.List {
			if len(m.Names) > 0 {
				for _, n := range m.Names {
					ms = append(ms, n.Name)
				}
				continue
			}
			switch e := typeBase(m.Type).(type) {
			case *ast.UnaryExpr, *ast.BinaryExpr, *ast.StarExpr, *ast.ArrayType, *ast.MapType, *ast.ChanType, *ast.StructType, *ast.FuncType:
				kind = aConstraint
				continue
			default:
				ePath, eName, ok := r.ref(path, d.file, e)
				if !ok {
					if unread == "" {
						unread = fmt.Sprintf("%s embeds %s", key, types.ExprString(m.Type))
					}
					continue
				}
				sub, subKind, subUnread := r.methods(ePath, eName, seen)
				if subKind != anInterface {
					kind = aConstraint
				}
				ms = append(ms, sub...)
				if unread == "" {
					unread = instantiation(key+" embeds", m.Type, subUnread)
				}
			}
		}
		return ms, kind, unread
	case *ast.Ident, *ast.SelectorExpr:
		tPath, tName, ok := r.ref(path, d.file, ty)
		if !ok {
			return nil, anInterface, fmt.Sprintf("%s names %s", key, types.ExprString(d.spec.Type))
		}
		ms, kind, unread := r.methods(tPath, tName, seen)
		return ms, kind, instantiation(key+" names", d.spec.Type, unread)
	}
	return nil, notInterface, ""
}

// instantiation is why, the reason the type an instantiation names could not
// be read, after what (a declaration's key and the word that joins it) and e
// as types.ExprString prints it, field tags dropped, when e, its parentheses
// taken off, is an instantiation; why alone otherwise, or when why is "".
func instantiation(what string, e ast.Expr, why string) string {
	switch ast.Unparen(e).(type) {
	case *ast.IndexExpr, *ast.IndexListExpr:
		if why != "" {
			return fmt.Sprintf("%s %s: %s", what, types.ExprString(e), why)
		}
	}
	return why
}

// parseGoDir parses dir's non-test Go files, each chosen by its name before
// it is opened (goToolIgnores) and read with its CRLF made LF.
func parseGoDir(t *testing.T, fset *token.FileSet, dir string) []*ast.File {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var files []*ast.File
	for _, e := range entries {
		name := e.Name()
		if goToolIgnores(name) || e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), strings.ReplaceAll(string(raw), "\r\n", "\n"), parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	if len(files) == 0 {
		t.Fatalf("%s holds no Go file the census reads: it would pass vacuously", dir)
	}
	return files
}

// receiverName is a method's receiver type's name, a pointer's element's.
func receiverName(e ast.Expr) string {
	if s, ok := e.(*ast.StarExpr); ok {
		e = s.X
	}
	if id, ok := e.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// What the census does not read, as LOWS31's probes showed it ("silent": it
// stays green while a capability goes unforwarded or an assertion unread):
// - methods matched by name alone, under an instantiation too: an alias of
//   G[string], G[T any] interface{ Released(T) }, is a capability whose
//   runtime case is missing (loud, falsely);
// - a method promoted onto *events (silent) or onto playEvents (loud,
//   falsely), and one whose receiver is parenthesized (receiverName), alike;
// - a generic interface, uninstantiated or under a generic alias, read by its
//   methods' names (loud, falsely); type Id[T any] = T does not compile;
// - a dot-imported interface, and one declared in a cgo file of an imported
//   package, which load leaves out (GoFiles), unread (loud); the engine's own
//   files, cgo or not, are parseGoDir's;
// - build-constrained files read together, a later file's declaration of a
//   name standing (silent);
// - an assertion parenthesized, composite, through an alias type or a generic
//   helper: readEngineAssertions reads a direct selector alone (silent);
// - playTee taking no engine.NativeLifecycle: the census reads that
//   interface, and nothing checks that playTee implements it (silent).

// readEngineEventsCensus is the census of the engine package in dir: its
// files read as parseGoDir reads them, a package they import as go/build
// finds it from dir.
func readEngineEventsCensus(t *testing.T, fset *token.FileSet, dir string) engineEventsCensus {
	t.Helper()
	abs, err := filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	files := parseGoDir(t, fset, dir)
	r := newInterfaceResolver(fset, abs)
	r.add(enginePackagePath, "engine", files)
	c := engineEventsCensus{ifaces: map[string][]string{}, unread: map[string]string{}, events: map[string]bool{}}
	for _, f := range files {
		for _, d := range f.Decls {
			if d, ok := d.(*ast.FuncDecl); ok && d.Recv != nil && len(d.Recv.List) == 1 && receiverName(d.Recv.List[0].Type) == "events" {
				c.events[d.Name.Name] = true
			}
		}
	}
	for name := range r.decls[enginePackagePath] {
		ms, kind, unread := r.methods(enginePackagePath, name, map[string]bool{})
		if kind != anInterface {
			continue
		}
		c.ifaces[name] = ms
		if unread != "" {
			c.unread[name] = unread
		}
	}
	if len(c.events) == 0 {
		t.Fatalf("%s declares no method on *events: the census would pass vacuously", dir)
	}
	return c
}

// takenByEvents reports whether *events declares every method of the
// interface named, which has one at least.
func (c engineEventsCensus) takenByEvents(name string) bool {
	ms := c.ifaces[name]
	for _, m := range ms {
		if !c.events[m] {
			return false
		}
	}
	return len(ms) > 0
}

// capabilities is every interface but Events that the census reads whole and
// *events takes, with its methods.
func (c engineEventsCensus) capabilities() map[string][]string {
	caps := map[string][]string{}
	for name, ms := range c.ifaces {
		if name != "Events" && c.unread[name] == "" && c.takenByEvents(name) {
			caps[name] = ms
		}
	}
	return caps
}

// engineAssertion is a type assertion, or a type switch's case, in a non-test
// file on one of the engine package's types: where it is, and the type's name.
type engineAssertion struct{ at, name string }

// readEngineAssertions lists dir's assertions on the engine's types, by the
// name each file imports the engine under.
func readEngineAssertions(t *testing.T, fset *token.FileSet, dir string) []engineAssertion {
	t.Helper()
	var out []engineAssertion
	for _, f := range parseGoDir(t, fset, dir) {
		local := ""
		for _, imp := range f.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); p == enginePackagePath {
				local = "engine"
				if imp.Name != nil {
					local = imp.Name.Name
				}
			}
		}
		if local == "" || local == "_" {
			continue
		}
		if local == "." {
			t.Errorf("%s dot-imports the engine, whose assertions this census cannot tell apart", fset.Position(f.Pos()).Filename)
			continue
		}
		note := func(e ast.Expr) {
			if sel, ok := e.(*ast.SelectorExpr); ok {
				if x, ok := sel.X.(*ast.Ident); ok && x.Name == local {
					out = append(out, engineAssertion{at: fset.Position(sel.Pos()).String(), name: sel.Sel.Name})
				}
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.TypeAssertExpr:
				if n.Type != nil {
					note(n.Type)
				}
			case *ast.TypeSwitchStmt:
				for _, s := range n.Body.List {
					for _, e := range s.(*ast.CaseClause).List {
						note(e)
					}
				}
			}
			return true
		})
	}
	return out
}

// readPlayEventsMethods reads output_play_print.go with go/ast and answers
// the methods it declares on playEvents.
func readPlayEventsMethods(t *testing.T, fset *token.FileSet) map[string]bool {
	t.Helper()
	const name = "output_play_print.go"
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	f, err := parser.ParseFile(fset, name, strings.ReplaceAll(string(raw), "\r\n", "\n"), parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	methods := map[string]bool{}
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv != nil && len(fd.Recv.List) == 1 && receiverName(fd.Recv.List[0].Type) == "playEvents" {
			methods[fd.Name.Name] = true
		}
	}
	if len(methods) == 0 {
		t.Fatalf("%s declares no method on playEvents: the census would pass vacuously", name)
	}
	return methods
}

// playEventsGaps is what the source half reports of caps, the capabilities:
// one the wrapper (its methods) neither implements whole nor exempts, an
// exemption that names no capability or one the wrapper implements anyway,
// and a capability the runtime half has no case for, or a case no capability
// has.
func playEventsGaps(caps map[string][]string, methods map[string]bool, exempt map[string]string, cases map[string]bool) []string {
	sorted := func(m map[string]bool) []string {
		var out []string
		for k := range m {
			out = append(out, k)
		}
		sort.Strings(out)
		return out
	}
	names := map[string]bool{}
	for name := range caps {
		names[name] = true
	}
	var gaps []string
	for _, name := range sorted(names) {
		whole := true
		for _, m := range caps[name] {
			whole = whole && methods[m]
		}
		why, exempted := exempt[name]
		switch {
		case whole && exempted:
			gaps = append(gaps, fmt.Sprintf("playEvents implements engine.%s, which playEventsExempt exempts (%s)", name, why))
		case !whole && !exempted:
			gaps = append(gaps, fmt.Sprintf("playEvents neither forwards engine.%s (%s) nor exempts it: the backend asserts it on the wrapper, so bridge output play's engine never hears it", name, strings.Join(caps[name], ", ")))
		}
		if !cases[name] {
			gaps = append(gaps, fmt.Sprintf("the runtime half has no case for engine.%s", name))
		}
	}
	exempted := map[string]bool{}
	for name := range exempt {
		exempted[name] = true
	}
	for _, name := range sorted(exempted) {
		if !names[name] {
			gaps = append(gaps, fmt.Sprintf("playEventsExempt names engine.%s, which is no capability of the engine's Events", name))
		}
	}
	for _, name := range sorted(cases) {
		if !names[name] {
			gaps = append(gaps, fmt.Sprintf("the runtime half has a case for engine.%s, which is no capability of the engine's Events", name))
		}
	}
	return gaps
}

// bareRecorder is an engine.Events and nothing more: it records each call
// with its arguments.
type bareRecorder struct {
	mu    sync.Mutex
	calls []string
}

// recordedCall is a call as a recorder records it: the method and each
// argument printed alone, a pointer to a struct as its fields.
func recordedCall(method string, args ...any) string {
	var b strings.Builder
	b.WriteString(method)
	for _, a := range args {
		fmt.Fprintf(&b, " %+v", a)
	}
	return b.String()
}

func (r *bareRecorder) add(method string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, recordedCall(method, args...))
}

// took is what r recorded, and forgets it.
func (r *bareRecorder) took() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.calls
	r.calls = nil
	return c
}

func (r *bareRecorder) Prepared(s engine.SessionID, o engine.OccurrenceID, j engine.Join) {
	r.add("Prepared", s, o, j)
}
func (r *bareRecorder) Refused(s engine.SessionID, o engine.OccurrenceID, why engine.Unplayable) {
	r.add("Refused", s, o, why)
}
func (r *bareRecorder) Submitted(s engine.SessionID, o engine.OccurrenceID) {
	r.add("Submitted", s, o)
}
func (r *bareRecorder) Audible(s engine.SessionID, o engine.OccurrenceID) { r.add("Audible", s, o) }
func (r *bareRecorder) Position(s engine.SessionID, p engine.Position)    { r.add("Position", s, p) }
func (r *bareRecorder) Fault(s engine.SessionID, f engine.Fault)          { r.add("Fault", s, f) }
func (r *bareRecorder) Finished(s engine.SessionID)                       { r.add("Finished", s) }
func (r *bareRecorder) DeviceReleased(s engine.SessionID)                 { r.add("DeviceReleased", s) }
func (r *bareRecorder) Released(s engine.SessionID)                       { r.add("Released", s) }

// capRecorder is a bareRecorder that also takes every capability the
// engine's own Events takes.
type capRecorder struct{ *bareRecorder }

func (r capRecorder) Details(s engine.SessionID, o engine.OccurrenceID, d engine.Details) {
	r.add("Details", s, o, d)
}
func (r capRecorder) Replan(s engine.SessionID, o engine.OccurrenceID, why string) {
	r.add("Replan", s, o, why)
}
func (r capRecorder) DeviceReleasedFrom(s engine.SessionID, origin uint64, source engine.OccurrenceID) {
	r.add("DeviceReleasedFrom", s, origin, source)
}
func (r capRecorder) NativePlan(s engine.SessionID, o engine.OccurrenceID, p engine.NativePlan) {
	r.add("NativePlan", s, o, p)
}
func (r capRecorder) CurrentOccurrence(s engine.SessionID, o engine.OccurrenceID, p *engine.NativePlan) {
	r.add("CurrentOccurrence", s, o, p)
}
func (r capRecorder) Retiring(t engine.ReleaseToken, n engine.NativeEvent) {
	r.add("Retiring", t, n)
}
func (r capRecorder) Heard(s engine.SessionID, h engine.Heard) { r.add("Heard", s, h) }

// The recorder takes each capability the runtime half has a case for.
var (
	_ engine.DetailsEvents           = capRecorder{}
	_ engine.ReplanEvents            = capRecorder{}
	_ engine.ReleaseOriginEvents     = capRecorder{}
	_ engine.NativePlanEvents        = capRecorder{}
	_ engine.CurrentOccurrenceEvents = capRecorder{}
	_ engine.NativeReleaseEvents     = capRecorder{}
	_ engine.HistoryEvents           = capRecorder{}
)

// The arguments the runtime half's calls make: a session, an occurrence, its
// details and native plan, a native release's token and final report, and a
// history sample.
var (
	capSession = engine.SessionID(4)
	capOcc     = engine.OccurrenceID(9)
	capDetails = engine.Details{Frames: 96000, RateHz: 48000, Bits: 24, Channels: 2, Codec: "FLAC", Lossless: true}
	capPlan    = engine.NativePlan{Tuple: engine.NativeTuple{Format: "DSD_U32_BE", BitRate: 2822400}, PolicyID: "native/DSD_U32_BE/2822400", Pause: "kernel",
		Tail: time.Second, Prefill: 2 * time.Second, Edges: []engine.TransitionEdge{{From: "pcm", To: "native"}}}
	capHeard = engine.Heard{Occurrence: capOcc, Frames: 48000, RateHz: 48000, Measured: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC),
		Binding: engine.Binding{Path: "Artist/Album/01 Track.flac"}}
	capToken  = engine.ReleaseToken{Session: capSession, Generation: 1, Cutoff: 4096}
	capReport = []engine.NativeEvent{
		{Kind: "cutoff", Prefixes: []engine.NativePrefix{{Occurrence: capOcc, Start: 0, End: 4096}}},
		{Kind: "details", Occurrence: capOcc, Details: capDetails},
		{Kind: "audible", Occurrence: capOcc},
		{Kind: "position", Position: engine.Position{Occurrence: capOcc, Frames: 512, RateHz: 2822400}},
		{Kind: "fault", Fault: engine.Fault{Reason: "device_error", Detail: "a write failed", Occurrence: capOcc, Frames: 512}},
	}
)

// playEventsCases are the runtime half's calls, one case per capability of
// the engine's Events: each asserts the capability on the wrapper as
// any(pe).(engine.<I>), so a method the wrapper lacks still compiles, makes
// its calls and says whether it could; want is what a recorder that takes
// every capability then records, and bare what a bare engine.Events records.
var playEventsCases = []struct {
	iface      string
	call       func(pe any) bool
	want, bare []string
}{
	{"DetailsEvents", func(pe any) bool {
		v, ok := pe.(engine.DetailsEvents)
		if ok {
			v.Details(capSession, capOcc, capDetails)
		}
		return ok
	}, []string{recordedCall("Details", capSession, capOcc, capDetails)}, nil},
	{"ReplanEvents", func(pe any) bool {
		v, ok := pe.(engine.ReplanEvents)
		if ok {
			v.Replan(capSession, capOcc, "its plan left the effective set")
		}
		return ok
	}, []string{recordedCall("Replan", capSession, capOcc, "its plan left the effective set")}, nil},
	{"ReleaseOriginEvents", func(pe any) bool {
		v, ok := pe.(engine.ReleaseOriginEvents)
		if ok {
			v.DeviceReleasedFrom(capSession, 7, capOcc)
		}
		return ok
	}, []string{recordedCall("DeviceReleasedFrom", capSession, uint64(7), capOcc)}, []string{recordedCall("DeviceReleased", capSession)}},
	{"NativePlanEvents", func(pe any) bool {
		v, ok := pe.(engine.NativePlanEvents)
		if ok {
			v.NativePlan(capSession, capOcc, capPlan)
		}
		return ok
	}, []string{recordedCall("NativePlan", capSession, capOcc, capPlan)}, nil},
	{"CurrentOccurrenceEvents", func(pe any) bool {
		v, ok := pe.(engine.CurrentOccurrenceEvents)
		if ok {
			v.CurrentOccurrence(capSession, capOcc, &capPlan)
			v.CurrentOccurrence(capSession, capOcc+1, nil)
		}
		return ok
	}, []string{recordedCall("CurrentOccurrence", capSession, capOcc, &capPlan), recordedCall("CurrentOccurrence", capSession, capOcc+1, (*engine.NativePlan)(nil))}, nil},
	{"NativeReleaseEvents", func(pe any) bool {
		v, ok := pe.(engine.NativeReleaseEvents)
		if ok {
			for _, n := range capReport {
				v.Retiring(capToken, n)
			}
		}
		return ok
	}, func() []string {
		var want []string
		for _, n := range capReport {
			want = append(want, recordedCall("Retiring", capToken, n))
		}
		return want
	}(), []string{
		// To an Events that takes no Retiring, the report is the events it
		// stands for, as the backend sends them to one: no cutoff, and no
		// Details without DetailsEvents.
		recordedCall("Audible", capSession, capOcc),
		recordedCall("Position", capSession, capReport[3].Position),
		recordedCall("Fault", capSession, capReport[4].Fault),
	}},
	{"HistoryEvents", func(pe any) bool {
		v, ok := pe.(engine.HistoryEvents)
		if ok {
			v.Heard(capSession, capHeard)
		}
		return ok
	}, []string{recordedCall("Heard", capSession, capHeard)}, nil},
}

// TestOutputPlaysEventWrapperForwardsEveryEngineCapability holds bridge
// output play's event wrapper to the capabilities of the engine's Events,
// read from the engine's source (B1245). Its source half takes them to be
// every interface the engine declares, Events aside, whose every method the
// engine's own Events (*events) declares, an interface it embeds, an alias and
// a definition followed into the package that declares them, the engine or one
// it imports, and fails on an interface it cannot read whole; requires every
// assertion on one of the engine's types in playback's non-test files to name
// one of them or an interface, read whole, *events does not take; and requires
// the wrapper to declare each
// one's methods (output_play_print.go, read with go/ast) or to exempt it with
// a reason (playEventsExempt), an exemption of no capability failing. Its
// runtime half makes each capability's calls through the wrapper: to a
// recorder that takes them all, each reaches it with its arguments exactly
// once; to a bare engine.Events, nothing panics and DeviceReleasedFrom
// reaches it as DeviceReleased, once. The halves report apart.
func TestOutputPlaysEventWrapperForwardsEveryEngineCapability(t *testing.T) {
	t.Run("source", func(t *testing.T) {
		fset := token.NewFileSet()
		census := readEngineEventsCensus(t, fset, filepath.Join("..", "..", "internal", "player", "engine"))
		caps := census.capabilities()
		if len(caps) == 0 {
			t.Fatal("the census found no capability of the engine's Events: it would pass vacuously")
		}
		for name, why := range census.unread {
			t.Errorf("engine.%s cannot be read whole (%s): judge by hand whether it is a capability of the engine's Events", name, why)
		}
		assertions := readEngineAssertions(t, fset, filepath.Join("..", "..", "internal", "player", "playback"))
		onCaps := 0
		for _, a := range assertions {
			_, isCap := caps[a.name]
			_, isIface := census.ifaces[a.name]
			switch {
			case isCap:
				onCaps++
			case isIface && census.unread[a.name] == "" && !census.takenByEvents(a.name):
			default:
				t.Errorf("%s asserts engine.%s, which is neither a capability of the engine's Events this census found nor an interface *events does not take", a.at, a.name)
			}
		}
		if onCaps == 0 {
			t.Error("playback asserts no capability of the engine's Events: the census would pass vacuously")
		}
		cases := map[string]bool{}
		for _, c := range playEventsCases {
			cases[c.iface] = true
		}
		for _, g := range playEventsGaps(caps, readPlayEventsMethods(t, fset), playEventsExempt, cases) {
			t.Error(g)
		}
		// The rule for an exemption, on a census of one capability: an
		// exemption of an interface the engine no longer has fails.
		gaps := playEventsGaps(map[string][]string{"DetailsEvents": {"Details"}}, map[string]bool{"Details": true}, map[string]string{"GoneEvents": "a reason"}, map[string]bool{"DetailsEvents": true})
		if len(gaps) != 1 || !strings.Contains(gaps[0], "engine.GoneEvents") {
			t.Errorf("an exemption of no capability gave %q, want it named", gaps)
		}
	})
	t.Run("runtime", func(t *testing.T) {
		r := &playRun{out: &playOut{w: &bytes.Buffer{}, now: time.Now}, occs: map[engine.OccurrenceID]occName{}}
		for _, c := range playEventsCases {
			rec := capRecorder{&bareRecorder{}}
			present := c.call(&playEvents{next: rec, r: r})
			_, exempt := playEventsExempt[c.iface]
			switch {
			case exempt && present:
				t.Errorf("playEvents implements engine.%s, which it exempts", c.iface)
			case exempt:
			case !present:
				t.Errorf("playEvents takes no engine.%s: what the backend reports through it never reaches bridge output play's engine", c.iface)
			default:
				if got := rec.took(); !slices.Equal(got, c.want) {
					t.Errorf("engine.%s through playEvents reached the engine as\n%q\nwant, exactly once each,\n%q", c.iface, got, c.want)
				}
			}
		}
		bare := &bareRecorder{}
		pe := &playEvents{next: bare, r: r}
		var want []string
		for _, c := range playEventsCases {
			func() {
				defer func() {
					if p := recover(); p != nil {
						t.Errorf("engine.%s through playEvents to a bare engine.Events panicked: %v", c.iface, p)
					}
				}()
				if c.call(pe) {
					want = append(want, c.bare...)
				}
			}()
		}
		got := bare.took()
		if !slices.Equal(got, want) {
			t.Errorf("the capabilities through playEvents reached a bare engine.Events as\n%q\nwant\n%q", got, want)
		}
		if n := slices.Index(got, recordedCall("DeviceReleased", capSession)); n < 0 || slices.Index(got[n+1:], got[n]) >= 0 {
			t.Errorf("DeviceReleasedFrom reached a bare engine.Events as %q, want DeviceReleased once", got)
		}
	})
}

// TestTheCensusResolverReadsEachShapeAndNamesWhatItCannot pins what
// interfaceResolver.methods answers for each shape typeBase and the embed
// switch take, each row's declarations a probe package of its own, kept by add
// and never loaded: a parenthesized type and an instantiation of one argument
// or two read as the type they name, embedded or declared; an embedded type
// term makes a constraint, as a ~T term or a union does; an embedded interface
// literal stays unread; and a reason met through an instantiation names the
// outer declaration and the instantiation, as types.ExprString prints it,
// field tags dropped, before the reason whole.
func TestTheCensusResolverReadsEachShapeAndNamesWhatItCannot(t *testing.T) {
	const readable = "type G[T any] interface{ M() }\n"
	const unreadable = "type G[T any] interface{ interface{ M() } }\n"
	const inner = "probe.G embeds interface{M()}"
	for _, c := range []struct {
		name, src, decl string
		ms              []string
		kind            int
		unread          string
	}{
		{"a parenthesized interface", "type P (interface{ M() })", "P", []string{"M"}, anInterface, ""},
		{"an alias of a one-argument instantiation", readable + "type A = G[int]", "A", []string{"M"}, anInterface, ""},
		{"an alias of a two-argument instantiation", "type G2[T, U any] interface{ M() }\ntype A = G2[int, string]", "A", []string{"M"}, anInterface, ""},
		{"an embedded instantiation", readable + "type E interface{ G[int] }", "E", []string{"M"}, anInterface, ""},
		{"an embedded instantiated constraint", "type C[T any] interface{ ~int | ~string }\ntype E interface{ C[int] }", "E", nil, aConstraint, ""},
		{"a pointer term", "type X interface{ *int }", "X", nil, aConstraint, ""},
		{"a slice term", "type X interface{ []byte }", "X", nil, aConstraint, ""},
		{"a map term", "type X interface{ map[string]int }", "X", nil, aConstraint, ""},
		{"a channel term", "type X interface{ chan int }", "X", nil, aConstraint, ""},
		{"a struct term", "type X interface{ struct{} }", "X", nil, aConstraint, ""},
		{"a function term", "type X interface{ func() }", "X", nil, aConstraint, ""},
		{"an embedded interface literal", unreadable, "G", nil, anInterface, inner},
		{"an alias of an unreadable instantiation", unreadable + "type A = G[int]", "A", nil, anInterface, "probe.A names G[int]: " + inner},
		{"an embedded unreadable instantiation", unreadable + "type E interface{ G[int] }", "E", nil, anInterface, "probe.E embeds G[int]: " + inner},
		{"a parenthesized alias of an unreadable instantiation", unreadable + "type A = (G[int])", "A", nil, anInterface, "probe.A names (G[int]): " + inner},
	} {
		t.Run(c.name, func(t *testing.T) {
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, "probe.go", "package probe\n"+c.src+"\n", parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			r := newInterfaceResolver(fset, ".")
			r.add("probe", "probe", []*ast.File{f})
			ms, kind, unread := r.methods("probe", c.decl, map[string]bool{})
			if !slices.Equal(ms, c.ms) || kind != c.kind || unread != c.unread {
				t.Errorf("%s reads as %q, kind %d, unread %q; want %q, kind %d, unread %q", c.decl, ms, kind, unread, c.ms, c.kind, c.unread)
			}
		})
	}
}

// TestOutputPlayPrintsARetiringReportAsItsOrdinaryEvents pins what bridge
// output play prints of a native release's final report, which the backend
// sends through Retiring to an Events that takes it (playback's
// retiringEvents), and before B1245 sent the wrapper as its ordinary events:
// for each kind, the line that event prints, a position held to one a second
// with Position's, and nothing for the cutoff, so the report prints what it
// printed before.
func TestOutputPlayPrintsARetiringReportAsItsOrdinaryEvents(t *testing.T) {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	wrapper := func() (*playEvents, *bytes.Buffer) {
		var b bytes.Buffer
		r := &playRun{out: &playOut{w: &b, now: func() time.Time { return at }}, files: []string{"/music/b.dsf"},
			occs: map[engine.OccurrenceID]occName{capOcc: {entry: 2, ref: fileRef(0)}}}
		return &playEvents{next: capRecorder{&bareRecorder{}}, r: r}, &b
	}
	retiring := func(pe *playEvents) engine.NativeReleaseEvents {
		v, ok := any(pe).(engine.NativeReleaseEvents)
		if !ok {
			t.Fatal("playEvents takes no engine.NativeReleaseEvents: a native release's final report reaches bridge output play's engine as ordinary events")
		}
		return v
	}
	pos := capReport[3].Position
	pos.Measured = at
	for _, c := range []struct {
		n        engine.NativeEvent
		ordinary func(*playEvents)
	}{
		{capReport[1], func(pe *playEvents) { pe.Details(capSession, capOcc, capDetails) }},
		{capReport[2], func(pe *playEvents) { pe.Audible(capSession, capOcc) }},
		{engine.NativeEvent{Kind: "position", Position: pos}, func(pe *playEvents) { pe.Position(capSession, pos) }},
		{capReport[4], func(pe *playEvents) { pe.Fault(capSession, capReport[4].Fault) }},
	} {
		pe, want := wrapper()
		c.ordinary(pe)
		if want.Len() == 0 {
			t.Fatalf("the ordinary %s printed nothing: the premise of this comparison", c.n.Kind)
		}
		pe, got := wrapper()
		retiring(pe).Retiring(capToken, c.n)
		if got.String() != want.String() {
			t.Errorf("a final report's %s printed %q, want what its ordinary event prints, %q", c.n.Kind, got, want)
		}
	}
	pe, got := wrapper()
	retiring(pe).Retiring(capToken, capReport[0])
	if got.Len() != 0 {
		t.Errorf("a final report's cutoff printed %q, want nothing", got)
	}
	pe, got = wrapper()
	pe.Position(capSession, pos)
	later := pos
	later.Measured = at.Add(500 * time.Millisecond)
	retiring(pe).Retiring(capToken, engine.NativeEvent{Kind: "position", Position: later})
	if n := strings.Count(got.String(), "\n"); n != 1 {
		t.Errorf("a position and a final report's half a second later printed %d lines, want one: %q", n, got)
	}
}

// installingPlayBackend is playStandIn whose Start reports the first
// occurrence's installation, as the player's backend does once it installs
// that occurrence's sink (playback's session.installed): it asserts
// engine.CurrentOccurrenceEvents on the events the engine handed it through
// bridge output play's tee, and notes what it found.
type installingPlayBackend struct {
	*playStandIn
	seen chan installSeen
}

// installSeen is what installingPlayBackend's Start found on its events:
// bridge output play's wrapper, and whether they take the installation.
type installSeen struct{ wrapper, took bool }

func (b *installingPlayBackend) Start(ctx context.Context, r engine.StartRequest) error {
	_, wrapper := r.Events.(*playEvents)
	ce, took := r.Events.(engine.CurrentOccurrenceEvents)
	if took {
		ce.CurrentOccurrence(r.Session, r.First.ID, nil)
	}
	select {
	case b.seen <- installSeen{wrapper: wrapper, took: took}:
	default:
	}
	return b.playStandIn.Start(ctx, r)
}

// TestOutputPlayForwardsTheInstallationToItsEngine drives the harness's entry
// point, as TestOutputPlayForwardsReservations does: the engine's session
// events reach the backend through playTee as the wrapper, which takes
// engine.CurrentOccurrenceEvents (B1245), so the installation the backend
// reports reaches the harness's engine, and the run prints it.
func TestOutputPlayForwardsTheInstallationToItsEngine(t *testing.T) {
	c := newPlayCase(t, goBarPlayer)
	env := c.env("linux")
	b := &installingPlayBackend{playStandIn: c.standIn, seen: make(chan installSeen, 1)}
	env.backend = func(cfg playback.Config) (playBackend, error) { b.notify = cfg.Notify; return b, nil }
	stdout, stderr := newPlayBuf(), newPlayBuf()
	if code := runOutputPlay(context.Background(), append([]string{"--config", c.configPath}, c.files...), env, stdout, stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	select {
	case s := <-b.seen:
		if !s.wrapper {
			t.Error("the backend's Start was handed the engine's events without bridge output play's wrapper (playEvents)")
		}
		if !s.took {
			t.Error("the events bridge output play hands its backend take no engine.CurrentOccurrenceEvents: the installation never reaches its engine")
		}
	default:
		t.Fatal("the backend never started")
	}
	if want := "installed: its PCM sink"; !strings.Contains(stdout.String(), want) || strings.Contains(stdout.String(), "holds the DAC") {
		t.Errorf("the run printed no %q, or said a sink holds the DAC:\n%s", want, stdout)
	}
}

// TestOutputPlaysInstallationLineSaysOnlyWhatWasInstalled pins the line the
// wrapper prints for an installation (CurrentOccurrence): the session, the
// occurrence and its sink's class, PCM, native DSD or DoP, and nothing of the
// DAC. Playback can report a paused sink's own release before that sink's
// installation, which the engine keeps (B1234; playback's
// release_before_current_occurrence case holds the installation until the node
// has closed on that release), so the case sends a pause's release naming the
// occurrence, then its installation, for each class.
func TestOutputPlaysInstallationLineSaysOnlyWhatWasInstalled(t *testing.T) {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	dop := engine.NativePlan{Tuple: engine.NativeTuple{Transport: playback.TransportDoP, Format: "S32_LE", BitRate: 2822400}, PolicyID: "dop/S32_LE/2822400"}
	for _, c := range []struct {
		name string
		plan *engine.NativePlan
		sink string
	}{{"pcm", nil, "PCM"}, {"native_dsd", &capPlan, "native DSD"}, {"dop", &dop, "DoP"}} {
		t.Run(c.name, func(t *testing.T) {
			var b bytes.Buffer
			r := &playRun{out: &playOut{w: &b, now: func() time.Time { return at }}, files: []string{"/music/b.dsf"},
				occs: map[engine.OccurrenceID]occName{capOcc: {entry: 2, ref: fileRef(0)}}}
			rec := capRecorder{&bareRecorder{}}
			pe := &playEvents{next: rec, r: r}
			pe.DeviceReleasedFrom(capSession, 7, capOcc)
			ce, ok := any(pe).(engine.CurrentOccurrenceEvents)
			if !ok {
				t.Fatal("playEvents takes no engine.CurrentOccurrenceEvents")
			}
			ce.CurrentOccurrence(capSession, capOcc, c.plan)
			var installed []string
			for _, l := range strings.Split(strings.TrimRight(b.String(), "\n"), "\n") {
				if strings.Contains(l, " installed") {
					installed = append(installed, l)
				}
			}
			want := fmt.Sprintf("12:00:00.000 session %d: occurrence %d (entry 2, b.dsf) installed: its %s sink", capSession, capOcc, c.sink)
			if len(installed) != 1 || installed[0] != want {
				t.Errorf("the installation printed %q, want the one line %q", installed, want)
			}
			if strings.Contains(b.String(), "holds the DAC") {
				t.Errorf("after a release its sink made, the installation claims the sink holds the DAC:\n%s", &b)
			}
			if got, want := rec.took(), []string{recordedCall("DeviceReleasedFrom", capSession, uint64(7), capOcc), recordedCall("CurrentOccurrence", capSession, capOcc, c.plan)}; !slices.Equal(got, want) {
				t.Errorf("the engine got %q, want %q", got, want)
			}
		})
	}
}

// teeClock is an engine's time that does not move (engine.Seams.Clock), as the
// OpenHome surface's tests hold theirs: Now is the instant it holds, a timer
// armed for a later instant never fires, so no deadline of the engine's comes
// while a test runs, and one armed for that instant or before fires at once,
// on a goroutine of its own that the clock counts.
type teeClock struct {
	at time.Time
	wg sync.WaitGroup
}

// newTeeClock is a teeClock whose timers' goroutines t's cleanup waits for:
// made before the engine starts, its cleanup runs after the engine's stop.
func newTeeClock(t *testing.T) *teeClock {
	c := &teeClock{at: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	t.Cleanup(c.wg.Wait)
	return c
}

func (c *teeClock) Now() time.Time { return c.at }

func (c *teeClock) AfterFunc(d time.Duration, f func()) engine.Timer { return c.At(c.at.Add(d), f) }

func (c *teeClock) At(at time.Time, f func()) engine.Timer {
	if at.After(c.at) {
		return teeTimer{}
	}
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		f()
	}()
	return teeTimer{fired: true}
}

// teeTimer is a teeClock's timer, stopped by Stop unless it has fired.
type teeTimer struct{ fired bool }

func (t teeTimer) Stop() bool { return !t.fired }

// teeBackend is the backend the tests of the harness's engine through its
// tee play on. Each Start is counted and kept, then onStart answers it, or by
// default it reports its first occurrence's installation, a PCM sink, where
// the events take it, as the player's backend does, then makes the
// occurrence audible and answers; each successor a Prepare hands it is named
// on next; a Pause's origin is kept; and a Resume says it has come and waits
// until resume is closed.
type teeBackend struct {
	onStart  func(engine.StartRequest) error
	next     chan engine.OccurrenceID
	resuming chan struct{}
	resume   chan struct{}
	answered sync.Once
	origin   atomic.Uint64

	mu     sync.Mutex
	starts int
	req    engine.StartRequest
}

func newTeeBackend() *teeBackend {
	return &teeBackend{next: make(chan engine.OccurrenceID, 8), resuming: make(chan struct{}, 8), resume: make(chan struct{})}
}

func (b *teeBackend) Start(_ context.Context, r engine.StartRequest) error {
	b.mu.Lock()
	b.starts++
	b.req = r
	b.mu.Unlock()
	if b.onStart != nil {
		return b.onStart(r)
	}
	if ce, ok := r.Events.(engine.CurrentOccurrenceEvents); ok {
		ce.CurrentOccurrence(r.Session, r.First.ID, nil)
	}
	r.Events.Audible(r.Session, r.First.ID)
	return nil
}

func (b *teeBackend) Prepare(_ context.Context, _ engine.SessionID, _ engine.OccurrenceID, next *engine.Occurrence) error {
	if next != nil {
		select {
		case b.next <- next.ID:
		default:
		}
	}
	return nil
}

func (b *teeBackend) Cut(context.Context, engine.SessionID, engine.OccurrenceID) (bool, error) {
	return true, nil
}

func (b *teeBackend) Pause(ctx context.Context, _ engine.SessionID) error {
	b.origin.Store(engine.PauseOrigin(ctx))
	return nil
}

func (b *teeBackend) Resume(ctx context.Context, _ engine.SessionID) (engine.ResumeResult, error) {
	select {
	case b.resuming <- struct{}{}:
	default:
	}
	select {
	case <-b.resume:
		return engine.ResumeContinued, nil
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

func (b *teeBackend) Release(context.Context, engine.SessionID) error { return nil }
func (b *teeBackend) Discard(context.Context) error                   { return nil }
func (b *teeBackend) Wait(context.Context) error                      { return nil }
func (b *teeBackend) ReleaseAll(context.Context) error                { return nil }

// answerResumes lets every Resume, held or to come, answer.
func (b *teeBackend) answerResumes() { b.answered.Do(func() { close(b.resume) }) }

// started is how many Starts came, and the last one's request.
func (b *teeBackend) started() (int, engine.StartRequest) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.starts, b.req
}

// awaitTee waits under playWatch for what ch says, named what.
func awaitTee[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	timer := time.NewTimer(playWatch)
	defer timer.Stop()
	select {
	case v := <-ch:
		return v
	case <-timer.C:
		t.Fatalf("waited %v for %s", playWatch, what)
		panic("unreachable")
	}
}

// startTeeEngine runs an engine over be on a teeClock with the output
// available: through bridge output play's tee (playTee, whose wrapper prints to
// the run's output) when tee is true, and taking be as it is, as serve's engine
// takes its backend, otherwise.
func startTeeEngine(t *testing.T, be *teeBackend, tee bool) (*engine.Engine, *playRun, *playBuf) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the player's engine keeps its IDs durable with a directory fsync, which Windows has not")
	}
	clk := newTeeClock(t)
	out := newPlayBuf()
	r := &playRun{out: &playOut{w: out, now: clk.Now}, occs: map[engine.OccurrenceID]occName{}}
	var backend engine.Backend = be
	if tee {
		backend = playTee{playBackend: be, r: r}
	}
	dir := t.TempDir()
	eng, err := engine.New(engine.Config{Backend: backend, QueuePath: filepath.Join(dir, "queue.json"), PlayerUUID: uuid.NewString(),
		DataDir: dir, PauseRelease: time.Second, Seams: &engine.Seams{Clock: clk}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = eng.Run(ctx)
	}()
	drainLoopOnCleanup(t, cancel, done, "the harness's engine")
	if err := eng.ReportOutput(context.Background(), engine.OutputReport{Generation: 1, Available: true}); err != nil {
		t.Fatal(err)
	}
	return eng, r, out
}

// teeQueue queues n entries, each a reference of its own, and returns their
// IDs.
func teeQueue(t *testing.T, eng *engine.Engine, n int) []uint32 {
	t.Helper()
	var ids []uint32
	after := uint32(0)
	for i := 0; i < n; i++ {
		ref, err := engine.NewReference(fileRef(i))
		if err != nil {
			t.Fatal(err)
		}
		if after, err = eng.InsertAfter(context.Background(), after, ref, nil); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, after)
	}
	return ids
}

// waitTeeSnap waits on the engine's change signal, under playWatch, for a
// snapshot ok takes, and returns it.
func waitTeeSnap(t *testing.T, eng *engine.Engine, what string, ok func(*engine.Snapshot) bool) *engine.Snapshot {
	t.Helper()
	timer := time.NewTimer(playWatch)
	defer timer.Stop()
	for {
		ch := eng.Changed()
		if s := eng.Snapshot(); ok(s) {
			return s
		}
		select {
		case <-ch:
		case <-timer.C:
			t.Fatalf("waited %v for %s", playWatch, what)
		}
	}
}

// TestOutputPlayDropsANoSinkReleaseAfterAResumesInstallation is the engine's
// TestANoSinkReleaseAfterAResumesInstallation through bridge output play's tee
// (B1245): a's PCM sink installed and heard, b handed off, the session paused
// and a Resume of that pause held; b's installation, native or PCM, reported
// through the wrapper, then a release no sink made naming the Pause. It pins
// the engine's state: read behind a's position, reported after both, and
// before the Resume answers, the snapshot is paused with the device held, so a
// diff of it, made here while Play waits on a goroutine of its own, prints no
// "engine: paused, the device released"; a plain DeviceReleased after the same
// installation is taken. The Resume then plays on. Of the two lines, "session
// N: the pause let the device go" is the wrapper's, printed before it passes
// any release on, one the engine then drops included, and "engine: paused,
// the device released" a diff's of a snapshot alone. --keys shows the first
// here and never the second: its loop reads keys and prints snapshots on one
// goroutine, which a space key's Play holds until the Resume answers, and a
// Resume that succeeds clears the release before it answers.
func TestOutputPlayDropsANoSinkReleaseAfterAResumesInstallation(t *testing.T) {
	native := &engine.NativePlan{Tuple: engine.NativeTuple{Format: "DSD_U32_BE", BitRate: 2822400}, PolicyID: "native/DSD_U32_BE/2822400", Pause: "kernel"}
	for _, c := range []struct {
		name  string
		plan  *engine.NativePlan
		plain bool
	}{{"native", native, false}, {"pcm", nil, false}, {"plain_release", native, true}} {
		t.Run(c.name, func(t *testing.T) {
			be := newTeeBackend()
			eng, r, out := startTeeEngine(t, be, true)
			t.Cleanup(be.answerResumes)
			teeQueue(t, eng, 2)
			if err := eng.Play(context.Background()); err != nil {
				t.Fatal(err)
			}
			b := awaitTee(t, be.next, "the Prepare that hands b off")
			_, req := be.started()
			s, a, ev := req.Session, req.First.ID, req.Events
			if err := eng.Pause(context.Background()); err != nil {
				t.Fatal(err)
			}
			origin := be.origin.Load()
			if origin == 0 {
				t.Fatal("the Pause's context carried no origin")
			}
			played := make(chan error, 1)
			go func() { played <- eng.Play(context.Background()) }()
			awaitTee(t, be.resuming, "the Resume")
			if ce, ok := ev.(engine.CurrentOccurrenceEvents); ok {
				ce.CurrentOccurrence(s, b, c.plan)
			} else {
				t.Error("the events bridge output play hands its backend take no engine.CurrentOccurrenceEvents: b's installation never reaches its engine")
			}
			if c.plain {
				ev.DeviceReleased(s)
			} else if re, ok := ev.(engine.ReleaseOriginEvents); ok {
				re.DeviceReleasedFrom(s, origin, 0)
			} else {
				t.Fatal("the events bridge output play hands its backend take no engine.ReleaseOriginEvents")
			}
			ev.Position(s, engine.Position{Occurrence: a, Frames: 4242, RateHz: 48000})
			sn := waitTeeSnap(t, eng, "a's position, reported after the release", func(sn *engine.Snapshot) bool { return sn.Position().Frames == 4242 })
			r.diff(sn)
			const said = "engine: paused, the device released"
			if sn.State() != engine.Paused || sn.DeviceReleased() != c.plain || strings.Contains(out.String(), said) != c.plain {
				t.Errorf("after b's installation and the release, the Resume unanswered: %s, device released %v, %q printed %v; want paused, all three %v:\n%s",
					sn.State(), sn.DeviceReleased(), said, strings.Contains(out.String(), said), c.plain, out)
			}
			be.answerResumes()
			if err := awaitTee(t, played, "the Resume's answer"); err != nil {
				t.Fatal(err)
			}
			if sn := waitTeeSnap(t, eng, "playing on", func(sn *engine.Snapshot) bool { return sn.State() == engine.Playing }); sn.DeviceReleased() {
				t.Error("resumed, the device reads released")
			}
		})
	}
}

// TestOutputPlayFaultsANativeStartThatFailsAsServeDoes is the engine's
// TestNativeStartFailureDoesNotSkip as bridge output play's engine meets it,
// through its tee, beside serve's, which takes the backend as it is: a
// two-entry queue whose first Start reports its native plan, and its Details
// after the plan as the player's backend does since B1275 or none, then fails
// before any installation, the native open refusing the transport. Both
// engines record the fault, skip nothing and start once: the wrapper forwards
// NativePlan (B1245). Before, the harness's engine heard no plan, and with no
// Details skipped the entry and started the next.
func TestOutputPlayFaultsANativeStartThatFailsAsServeDoes(t *testing.T) {
	plan := engine.NativePlan{Tuple: engine.NativeTuple{Format: "DSD_U32_BE", BitRate: 2822400}, PolicyID: "native/DSD_U32_BE/2822400", Pause: "kernel"}
	for _, details := range []bool{false, true} {
		for _, tee := range []bool{true, false} {
			name := map[bool]string{true: "output_play", false: "serve"}[tee] + map[bool]string{true: "/plan_then_details", false: "/plan"}[details]
			t.Run(name, func(t *testing.T) {
				be := newTeeBackend()
				be.onStart = func(r engine.StartRequest) error {
					if r.First.Ref.String() != fileRef(0) {
						r.Events.Audible(r.Session, r.First.ID)
						return nil
					}
					if pe, ok := r.Events.(engine.NativePlanEvents); ok {
						pe.NativePlan(r.Session, r.First.ID, plan)
					}
					if de, ok := r.Events.(engine.DetailsEvents); ok && details {
						de.Details(r.Session, r.First.ID, engine.Details{Frames: 2822400, RateHz: 2822400, Bits: 1, Channels: 2, Codec: "DSD", Lossless: true})
					}
					return &engine.Unplayable{Reason: playback.ReasonTransport, Detail: "the DAC refused the native transport at its open"}
				}
				eng, _, out := startTeeEngine(t, be, tee)
				ids := teeQueue(t, eng, 2)
				_ = eng.Play(context.Background())
				sn := waitTeeSnap(t, eng, "the start's outcome", func(sn *engine.Snapshot) bool {
					return sn.State() == engine.Stopped && len(sn.Faults()) > 0 || sn.State() == engine.Playing && !sn.Starting() && len(sn.Skips()) > 0
				})
				starts, _ := be.started()
				f := sn.Faults()
				if starts != 1 || len(f) != 1 || f[0].Reason != engine.ReasonBackend || f[0].Entry != ids[0] || len(sn.Skips()) != 0 || sn.State() != engine.Stopped {
					t.Errorf("a native start that failed: %d starts, faults %+v, skips %+v, %s; want one start, the backend's fault in entry %d, no skip, stopped:\n%s",
						starts, f, sn.Skips(), sn.State(), ids[0], out)
				}
			})
		}
	}
}
