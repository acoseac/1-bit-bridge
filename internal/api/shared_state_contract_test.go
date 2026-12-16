package api

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/api/statewire"
)

// sharedStateHeading heads PROTOCOL.md's section on shared listening state
// v1 (B1041), the contract internal/api/statewire declares.
const sharedStateHeading = "### Shared listening state v1 (reserved, not served)"

// readProtocolSpec is PROTOCOL.md with its line ends made "\n".
func readProtocolSpec(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("../../PROTOCOL.md")
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(raw), "\r\n", "\n")
}

// headingLevel is the level of a Markdown heading line, 0 for another line.
func headingLevel(line string) int {
	n := len(line) - len(strings.TrimLeft(line, "#"))
	if n == 0 || !strings.HasPrefix(line[n:], " ") {
		return 0
	}
	return n
}

// specPart is the lines of spec from the line heading to the next heading
// of its level or above outside a fenced block, failing the test where spec
// has no such line.
func specPart(t *testing.T, spec, heading string) []string {
	t.Helper()
	lines := strings.Split(spec, "\n")
	start := slices.Index(lines, heading)
	if start < 0 {
		t.Fatalf("PROTOCOL.md has no %q", heading)
	}
	end, fenced := start+1, false
	for ; end < len(lines); end++ {
		if strings.HasPrefix(lines[end], "```") {
			fenced = !fenced
		}
		if l := headingLevel(lines[end]); !fenced && l > 0 && l <= headingLevel(heading) {
			break
		}
	}
	return lines[start:end]
}

// sharedStateSpec is PROTOCOL.md and its shared listening state section,
// which must come before the error table.
func sharedStateSpec(t *testing.T) (string, []string) {
	t.Helper()
	spec := readProtocolSpec(t)
	if s, e := strings.Index(spec, "\n"+sharedStateHeading+"\n"), strings.Index(spec, "\n## Error responses\n"); s < 0 || e < s {
		t.Fatalf("PROTOCOL.md has no %q before its error table", sharedStateHeading)
	}
	return spec, specPart(t, spec, sharedStateHeading)
}

// specTables reads the tables of lines by their header row, its cells
// trimmed and joined with " | ", failing where a row's cells are not its
// header's or two tables share a header.
func specTables(t *testing.T, lines []string) map[string][][]string {
	t.Helper()
	tables := map[string][][]string{}
	for i := 0; i+1 < len(lines); i++ {
		if !strings.HasPrefix(lines[i], "|") || !strings.HasPrefix(lines[i+1], "|---") {
			continue
		}
		header := specCells(lines[i])
		key := strings.Join(header, " | ")
		if _, dup := tables[key]; dup {
			t.Errorf("two tables are headed %q", key)
		}
		rows := [][]string{}
		for i += 2; i < len(lines) && strings.HasPrefix(lines[i], "|"); i++ {
			row := specCells(lines[i])
			if len(row) != len(header) {
				t.Errorf("a row of the table headed %q has %d cells: %q", key, len(row), lines[i])
				continue
			}
			rows = append(rows, row)
		}
		tables[key] = rows
	}
	return tables
}

func specCells(line string) []string {
	cells := strings.Split(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(line), "|"), "|"), "|")
	for i, c := range cells {
		cells[i] = strings.TrimSpace(c)
	}
	return cells
}

func specTable(t *testing.T, tables map[string][][]string, header string) [][]string {
	t.Helper()
	rows, ok := tables[header]
	if !ok {
		t.Fatalf("the section has no table headed | %s |", header)
	}
	return rows
}

var (
	backtickedRe  = regexp.MustCompile("`([^`]+)`")
	routeCellRe   = regexp.MustCompile("^`(GET|POST|PUT|DELETE|PATCH) (/[^`?\\s]+)(?:\\?([a-z]+)=)?`$")
	answerPairRe  = regexp.MustCompile("`([0-9]{3})` `([a-z][a-z_]*)`")
	answerShapeRe = regexp.MustCompile("`([A-Z][A-Za-z]*)`")
)

// backticked is every backticked span of s, in order.
func backticked(s string) []string {
	var out []string
	for _, m := range backtickedRe.FindAllStringSubmatch(s, -1) {
		out = append(out, m[1])
	}
	return out
}

// specRoute reads a cell of one backticked METHOD /path, ?name= after it
// where the route reads a query, with its authority's and headers' cells.
func specRoute(t *testing.T, cell, authority, headers string) statewire.Route {
	t.Helper()
	m := routeCellRe.FindStringSubmatch(cell)
	if m == nil {
		t.Errorf("%q is not one backticked METHOD /path", cell)
		return statewire.Route{}
	}
	r := statewire.Route{Method: m[1], Path: m[2], Query: m[3], Authority: strings.Trim(authority, "`")}
	if headers != "" {
		r.Headers = backticked(headers)
	}
	return r
}

// surfacePair is an error pair as surface.json writes one.
type surfacePair struct {
	Status int    `json:"status"`
	Code   string `json:"code"`
}

// statewireSurface is surface.json: the error pairs the contract adds, the
// existing pairs it refers to, and every constant of statewire by name,
// which statewire's own tests hold to the package's source.
type statewireSurface struct {
	Errors     []surfacePair              `json:"errors"`
	References []surfacePair              `json:"references"`
	Constants  map[string]json.RawMessage `json:"constants"`
}

func readStatewireSurface(t *testing.T) statewireSurface {
	t.Helper()
	var s statewireSurface
	if err := json.Unmarshal(readStatewireGolden(t, "surface.json"), &s); err != nil {
		t.Fatal(err)
	}
	if len(s.Errors) == 0 || len(s.References) == 0 || len(s.Constants) < 50 {
		t.Fatalf("surface.json reads as %d errors, %d references and %d constants", len(s.Errors), len(s.References), len(s.Constants))
	}
	return s
}

// wordsOf is the sorted values of the string constants whose names begin
// with prefix.
func (s statewireSurface) wordsOf(prefix string) []string {
	var out []string
	for name, raw := range s.Constants {
		var v string
		if strings.HasPrefix(name, prefix) && json.Unmarshal(raw, &v) == nil {
			out = append(out, v)
		}
	}
	slices.Sort(out)
	return out
}

func sortedBackticked(cells ...string) []string {
	var out []string
	for _, c := range cells {
		out = append(out, backticked(c)...)
	}
	slices.Sort(out)
	return out
}

// TestTheSharedStateSectionListsTheReservedRoutes: the section's route
// tables are statewire's Routes in order, each with its authority and its
// headers, the first table's three columns its three prefixes, and its
// protected writes table ProtectedWrites; every shape a route takes or
// answers has a row of the shapes table, and every refusal it names is a
// pair of PROTOCOL.md's error table.
func TestTheSharedStateSectionListsTheReservedRoutes(t *testing.T) {
	_, lines := sharedStateSpec(t)
	tables := specTables(t, lines)
	shapes := map[string]bool{}
	for _, row := range specTable(t, tables, "Shape | Always present | Optional") {
		shapes[strings.Trim(row[0], "`")] = true
	}
	pairs := map[errorPair]bool{}
	for _, row := range protocolErrorRows(t) {
		pairs[row.pair] = true
	}
	named := func(cells ...string) {
		for _, cell := range cells {
			for _, m := range answerShapeRe.FindAllStringSubmatch(cell, -1) {
				if !shapes[m[1]] {
					t.Errorf("%q names %s, which the shapes table has no row for", cell, m[1])
				}
			}
			for _, m := range answerPairRe.FindAllStringSubmatch(cell, -1) {
				if status, _ := strconv.Atoi(m[1]); !pairs[errorPair{status, m[2]}] {
					t.Errorf("%q names %s %s, which the error table has no row for", cell, m[1], m[2])
				}
			}
		}
	}

	var got []statewire.Route
	prefixed := specTable(t, tables, "Resource | `state` | `linked` | `console` | Body | Answers")
	for col, authority := range []string{statewire.AuthorityState, statewire.AuthorityLinked, statewire.AuthorityConsole} {
		for _, row := range prefixed {
			got = append(got, specRoute(t, row[col+1], authority, ""))
		}
	}
	for _, row := range prefixed {
		named(row[4:]...)
	}
	for _, row := range specTable(t, tables, "Route | Authority | Headers | Body | Answers") {
		got = append(got, specRoute(t, row[0], row[1], row[2]))
		named(row[3:]...)
	}
	if want := statewire.Routes(); !reflect.DeepEqual(got, want) {
		t.Errorf("the section's routes:\n got %+v\nwant %+v", got, want)
	}

	var protected []statewire.Route
	for _, row := range specTable(t, tables, "Protected write | Authority | Headers") {
		protected = append(protected, specRoute(t, row[0], row[1], row[2]))
	}
	if want := statewire.ProtectedWrites(); !reflect.DeepEqual(protected, want) {
		t.Errorf("the section's protected writes:\n got %+v\nwant %+v", protected, want)
	}
}

// sharedStateShapes are the contract's wire shapes, in the shapes table's
// order: the generic stale answer once for each document it carries.
var sharedStateShapes = []reflect.Type{
	reflect.TypeFor[statewire.SenderStatus](), reflect.TypeFor[statewire.SenderChoices](),
	reflect.TypeFor[statewire.SenderChoice](), reflect.TypeFor[statewire.DispositionChange](),
	reflect.TypeFor[statewire.DispositionPage](), reflect.TypeFor[statewire.OutputTarget](),
	reflect.TypeFor[statewire.IdentifiedEvent](), reflect.TypeFor[statewire.IdentifiedBatch](),
	reflect.TypeFor[statewire.EventResult](), reflect.TypeFor[statewire.BatchAnswer](),
	reflect.TypeFor[statewire.SharedEvent](), reflect.TypeFor[statewire.StateHistoryBatch](),
	reflect.TypeFor[statewire.HistoryPage](), reflect.TypeFor[statewire.Generations](),
	reflect.TypeFor[statewire.Enrollment](), reflect.TypeFor[statewire.Membership](),
	reflect.TypeFor[statewire.Range](), reflect.TypeFor[statewire.CategoryCount](),
	reflect.TypeFor[statewire.Inventory](), reflect.TypeFor[statewire.Metadata](),
	reflect.TypeFor[statewire.Mapping](), reflect.TypeFor[statewire.Mappings](),
	reflect.TypeFor[statewire.AlbumKey](), reflect.TypeFor[statewire.FavoriteTrack](),
	reflect.TypeFor[statewire.FavoriteAlbum](), reflect.TypeFor[statewire.Removal](),
	reflect.TypeFor[statewire.TrackRemoval](), reflect.TypeFor[statewire.AlbumRemoval](),
	reflect.TypeFor[statewire.Favorites](), reflect.TypeFor[statewire.PlaylistSummary](),
	reflect.TypeFor[statewire.Slot](), reflect.TypeFor[statewire.Playlist](),
	reflect.TypeFor[statewire.Playlists](), reflect.TypeFor[statewire.Bases](),
	reflect.TypeFor[statewire.Candidates](), reflect.TypeFor[statewire.Operation](),
	reflect.TypeFor[statewire.IntentKeys](), reflect.TypeFor[statewire.Evidence](),
	reflect.TypeFor[statewire.Intent](), reflect.TypeFor[statewire.Receipt](),
	reflect.TypeFor[statewire.Stale[statewire.Favorites]](), reflect.TypeFor[statewire.Stale[statewire.Playlist]](),
	reflect.TypeFor[statewire.Change](), reflect.TypeFor[statewire.ChangesPage](),
}

// statewireInternal are the exported types of statewire that are no wire
// shape of a route: the internal confirmation's, and Route itself.
var statewireInternal = []string{"CategoryGenerations", "PublicationAck", "PublicationRefusal", "PublicationRequest",
	"PublicationResend", "Route"}

// sharedStateIDKeys are the keys whose strings, or whose lists' strings,
// are lowercase UUIDs, as the goldens hold them (statewire's checkRaw), the
// internal confirmation's grant aside.
var sharedStateIDKeys = map[string]bool{
	"linkId": true, "memberId": true, "tenantIncarnation": true, "origin": true, "operationId": true,
	"operation": true, "recordingKey": true, "aliasOf": true, "slotId": true, "id": true, "conflictOf": true,
	"playlistId": true, "historyEventId": true, "key": true, "sourceIncarnation": true, "producerBinding": true,
	"deletedIds": true, "dependsOn": true,
}

func shapeName(t reflect.Type) string {
	name, _, _ := strings.Cut(t.Name(), "[")
	return name
}

// typeWord is how the shapes table writes the type of key, a field of type
// t: integer, number, boolean, a string's form, a shape's name or [a list's
// element]; a pointer is what it points to, its presence the table's column.
func typeWord(key string, t reflect.Type) string {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Slice:
		return "[" + typeWord(key, t.Elem()) + "]"
	case reflect.Struct:
		return shapeName(t)
	case reflect.Bool:
		return "boolean"
	case reflect.Int, reflect.Int64:
		return "integer"
	case reflect.Float64:
		return "number"
	case reflect.String:
		switch {
		case sharedStateIDKeys[key]:
			return "uuid"
		case key == "epoch":
			return "epoch"
		case key == "nextCursor":
			return "cursor"
		case key == "intent":
			return "base64url"
		}
		return "string"
	}
	return t.Kind().String()
}

// shapeKeys are t's JSON keys in field order, an embedded struct's in its
// place, each as the shapes table writes it ("`key` type"), split into the
// keys always present and the optional ones.
func shapeKeys(t reflect.Type) (always, optional []string) {
	for i := range t.NumField() {
		f := t.Field(i)
		if f.Anonymous && f.Type.Kind() == reflect.Struct {
			a, o := shapeKeys(f.Type)
			always, optional = append(always, a...), append(optional, o...)
			continue
		}
		name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
		item := "`" + name + "` " + typeWord(name, f.Type)
		if opts == "omitempty" {
			optional = append(optional, item)
		} else {
			always = append(always, item)
		}
	}
	return always, optional
}

// orKeys joins the items of two instances of one generic shape, a key
// whose type differs written with both: "`server` Favorites or Playlist".
func orKeys(a, b []string) []string {
	out := slices.Clone(a)
	for i := range min(len(a), len(b)) {
		if _, word, _ := strings.Cut(b[i], " "); a[i] != b[i] {
			out[i] += " or " + word
		}
	}
	return out
}

// statewireStructs are the exported types statewire's own source declares
// as structs, or as aliases of one, sorted by name.
func statewireStructs(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir("statewire")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var names []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join("statewire", e.Name()), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.TYPE {
				for _, s := range g.Specs {
					ts := s.(*ast.TypeSpec)
					if _, isStruct := ts.Type.(*ast.StructType); ts.Name.IsExported() && (isStruct || ts.Assign.IsValid()) {
						names = append(names, ts.Name.Name)
					}
				}
			}
		}
	}
	slices.Sort(names)
	return names
}

// TestTheSharedStateSectionGivesEveryShapesKeys: the shapes table has a row
// for every wire shape statewire declares, in order, and each row's keys
// are its type's, field by field, with their types and presence; every
// struct statewire declares is such a shape or one of its internal types.
func TestTheSharedStateSectionGivesEveryShapesKeys(t *testing.T) {
	type keys struct{ always, optional []string }
	var order []string
	want := map[string]keys{}
	for _, typ := range sharedStateShapes {
		name := shapeName(typ)
		a, o := shapeKeys(typ)
		if k, seen := want[name]; seen {
			a, o = orKeys(k.always, a), orKeys(k.optional, o)
		} else {
			order = append(order, name)
		}
		want[name] = keys{a, o}
	}
	declared := append(slices.Clone(order), statewireInternal...)
	slices.Sort(declared)
	if got := statewireStructs(t); !slices.Equal(got, declared) {
		t.Errorf("statewire declares the structs %v; this test knows %v", got, declared)
	}

	_, lines := sharedStateSpec(t)
	rows := specTable(t, specTables(t, lines), "Shape | Always present | Optional")
	var names []string
	for _, row := range rows {
		name := strings.Trim(row[0], "`")
		names = append(names, name)
		items := func(cell string) []string {
			if cell == "" {
				return nil
			}
			return strings.Split(cell, ", ")
		}
		if w, ok := want[name]; ok {
			if got := items(row[1]); !slices.Equal(got, w.always) {
				t.Errorf("%s's keys always present:\n got %q\nwant %q", name, got, w.always)
			}
			if got := items(row[2]); !slices.Equal(got, w.optional) {
				t.Errorf("%s's optional keys:\n got %q\nwant %q", name, got, w.optional)
			}
		}
	}
	if !slices.Equal(names, order) {
		t.Errorf("the shapes table's rows are %v, want %v", names, order)
	}
}

// presenceInOrder is the presence of t's keys in the order the encoder
// writes them, an embedded struct's in its place: true for an optional key.
func presenceInOrder(t reflect.Type) []bool {
	var out []bool
	for i := range t.NumField() {
		f := t.Field(i)
		if f.Anonymous && f.Type.Kind() == reflect.Struct {
			out = append(out, presenceInOrder(f.Type)...)
			continue
		}
		_, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
		out = append(out, opts == "omitempty")
	}
	return out
}

// TestTheShapesTablePromisesTheOrderWithinEachColumnAlone: the shapes table
// puts a shape's keys in two columns by presence, so it cannot say how a
// shape whose optional key the bridge writes between two keys always
// present interleaves them: EventResult, whose answer in
// history-identified.json writes historyEventId between index and outcome,
// and every other such shape. The section promises the order within each
// column alone, and says so.
func TestTheShapesTablePromisesTheOrderWithinEachColumnAlone(t *testing.T) {
	var golden struct {
		Cases []struct {
			Name string          `json:"name"`
			JSON json.RawMessage `json:"json"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(readStatewireGolden(t, "history-identified.json"), &golden); err != nil {
		t.Fatal(err)
	}
	var written []string
	for _, c := range golden.Cases {
		var answer struct {
			Results []json.RawMessage `json:"results"`
		}
		if c.Name != "its results, indexed from zero" || json.Unmarshal(c.JSON, &answer) != nil || len(answer.Results) == 0 {
			continue
		}
		dec := json.NewDecoder(strings.NewReader(string(answer.Results[0])))
		if _, err := dec.Token(); err != nil {
			t.Fatal(err)
		}
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				t.Fatal(err)
			}
			written = append(written, fmt.Sprint(key))
			var value json.RawMessage
			if err := dec.Decode(&value); err != nil {
				t.Fatal(err)
			}
		}
	}
	if want := []string{"index", "historyEventId", "outcome"}; !slices.Equal(written, want) {
		t.Errorf("the golden's first result writes %v, want %v: its optional key between two always present", written, want)
	}
	var interleaved []string
	for _, typ := range sharedStateShapes {
		optionalSeen := false
		for _, optional := range presenceInOrder(typ) {
			if !optional && optionalSeen {
				interleaved = append(interleaved, shapeName(typ))
				break
			}
			optionalSeen = optionalSeen || optional
		}
	}
	if !slices.Contains(interleaved, "EventResult") {
		t.Errorf("the shapes that write an optional key before one always present are %v, without EventResult", interleaved)
	}

	const lead = "**Shapes.** Each shape's keys with their types, in two columns by presence: the keys always present " +
		"and the optional ones, each column in the order the bridge writes its keys. The table does not say how the " +
		"two columns interleave: `EventResult` writes its optional `historyEventId` between `index` and `outcome`. "
	_, lines := sharedStateSpec(t)
	found := false
	for _, l := range lines {
		if strings.HasPrefix(l, "**Shapes.**") {
			found = true
			if !strings.HasPrefix(l, lead) {
				t.Errorf("the shapes table's promise:\n got %.300q\nwant it to begin %q", l, lead)
			}
		}
	}
	if !found {
		t.Error("the section has no line opening **Shapes.**")
	}
}

// specSize writes n bytes as the limits table does.
func specSize(n int) string {
	switch {
	case n%(1<<20) == 0:
		return strconv.Itoa(n>>20) + " MiB"
	case n%(1<<10) == 0:
		return strconv.Itoa(n>>10) + " KiB"
	}
	return strconv.Itoa(n) + " bytes"
}

// TestTheSharedStateSectionStatesItsWordsAndLimits: the section's tables of
// capability keys, authorities, outcomes, words and limits are statewire's
// constants; it names every string constant of statewire in backticks, the
// internal confirmation's refusals aside, which PROTOCOL.md never names, nor
// the confirmation's types, its publishedHead or its category generations;
// and one sentence of the section says where the confirmation's contract is.
func TestTheSharedStateSectionStatesItsWordsAndLimits(t *testing.T) {
	surface := readStatewireSurface(t)
	spec, lines := sharedStateSpec(t)
	tables := specTables(t, lines)
	firstColumn := func(header string) []string {
		var cells []string
		for _, row := range specTable(t, tables, header) {
			cells = append(cells, row[0])
		}
		return sortedBackticked(cells...)
	}
	for header, prefix := range map[string]string{
		"Key | Advertised only while": "Feature",
		"Authority | Who holds it":    "Authority",
		"Outcome | When":              "Outcome",
	} {
		if got, want := firstColumn(header), surface.wordsOf(prefix); !slices.Equal(got, want) {
			t.Errorf("the table headed | %s | names %v, statewire's %s constants %v", header, got, prefix, want)
		}
	}

	words := map[string][]string{}
	for _, row := range specTable(t, tables, "Key | Words") {
		words[row[0]] = sortedBackticked(row[1])
	}
	want := map[string][]string{
		"`SenderStatus.status`": surface.wordsOf("Sender"),
		"`SenderStatus.supported` and the keys of `SenderChoices`": surface.wordsOf("Choice"),
		"`scope`":                surface.wordsOf("Scope"),
		"`Membership.role`":      surface.wordsOf("Role"),
		"`Membership.authority`": slices.DeleteFunc(surface.wordsOf("Authority"), func(w string) bool { return w == statewire.AuthorityOrdinary }),
		"`Enrollment.state`":     surface.wordsOf("Enrollment"),
		"`Mapping.state`":        surface.wordsOf("Mapping"),
		"`EventResult.reason`, `Change.reason` and `DispositionChange.reason`": surface.wordsOf("Reason"),
		"`Intent.action`":          surface.wordsOf("Action"),
		"`Receipt.state`":          surface.wordsOf("Receipt"),
		"`Change.kind`":            surface.wordsOf("Kind"),
		"`DispositionChange.kind`": {statewire.KindDisposition, statewire.KindReset},
		"`Change.disposition` and `DispositionChange.disposition`": surface.wordsOf("Disposition"),
	}
	if !maps.EqualFunc(words, want, slices.Equal[[]string]) {
		t.Errorf("the words table:\n got %q\nwant %q", words, want)
	}

	limits := map[string]string{}
	for _, row := range specTable(t, tables, "Limit | Value") {
		limits[row[0]] = row[1]
	}
	if want := map[string]string{
		"Events in an identified batch":                                strconv.Itoa(statewire.IdentifiedBatchMaxEvents),
		"Bytes of an identified batch":                                 specSize(statewire.IdentifiedBatchMaxBytes),
		"Events in a state history batch or page":                      strconv.Itoa(statewire.HistoryMaxEvents),
		"Entries in a changes page":                                    strconv.Itoa(statewire.ChangesMaxEntries),
		"Bytes of a state history batch or page, or of a changes page": specSize(statewire.PageMaxBytes),
		"Bytes of a document":                                          specSize(statewire.DocumentMaxBytes),
		"Days a committed receipt is answered again":                   strconv.Itoa(statewire.ReceiptRetentionDays),
	}; !maps.Equal(limits, want) {
		t.Errorf("the limits table:\n got %q\nwant %q", limits, want)
	}

	text := strings.Join(lines, "\n")
	for _, name := range slices.Sorted(maps.Keys(surface.Constants)) {
		var v string
		if json.Unmarshal(surface.Constants[name], &v) != nil || v == "" || strings.HasPrefix(name, "Refusal") {
			continue
		}
		if !strings.Contains(text, "`"+v+"`") {
			t.Errorf("the section never names %s, `%s`", name, v)
		}
	}
	for _, w := range append(surface.wordsOf("Refusal"), "publishedHead", "PublicationRequest", "PublicationResend",
		"PublicationAck", "PublicationRefusal", "categoryGenerations", "CategoryGenerations") {
		if strings.Contains(spec, w) {
			t.Errorf("PROTOCOL.md names %s, which is the internal confirmation's alone", w)
		}
	}
	if n := strings.Count(text, "confirmation"); n != 1 {
		t.Errorf("the section says confirmation %d times, want once, in the sentence naming its contract", n)
	}
	for _, l := range lines {
		if strings.Contains(l, "confirmation") && !strings.Contains(l, "`internal/api/statewire`") {
			t.Errorf("the confirmation's sentence does not say its contract is in internal/api/statewire: %q", l)
		}
	}
}

// TestTheSharedStateSectionStatesThePlaylistsETags: the section states the
// ETag of a read of the playlists and of one playlist as two quoted
// templates, each name in them the golden's categoryGeneration or a key of
// the shape read, and every ETag playlists.json pins is the one template
// its case fills, each number written as the golden's decimal.
func TestTheSharedStateSectionStatesThePlaylistsETags(t *testing.T) {
	_, lines := sharedStateSpec(t)
	var templates []string
	for _, m := range regexp.MustCompile("`(\"<[^`]*>\")`").FindAllStringSubmatch(strings.Join(lines, "\n"), -1) {
		templates = append(templates, m[1])
	}
	if len(templates) != 2 {
		t.Fatalf("the section states %d ETag templates, want the two reads': %q", len(templates), templates)
	}
	raw, err := os.ReadFile(filepath.Join("statewire", "testdata", "playlists.json"))
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		CategoryGeneration json.RawMessage `json:"categoryGeneration"`
		Cases              []struct {
			Name    string                     `json:"name"`
			Headers map[string]string          `json:"headers"`
			JSON    map[string]json.RawMessage `json:"json"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatal(err)
	}
	decimal, name := regexp.MustCompile(`^(0|[1-9][0-9]*)$`), regexp.MustCompile(`<([^<>]*)>`)
	filled, checked := map[string]int{}, 0
	for _, c := range golden.Cases {
		etag, ok := c.Headers["ETag"]
		if !ok {
			continue
		}
		checked++
		var got []string
		for _, tpl := range templates {
			value, whole := tpl, true
			for _, m := range name.FindAllStringSubmatch(tpl, -1) {
				v, ok := golden.CategoryGeneration, m[1] == "categoryGeneration"
				if !ok {
					v, ok = c.JSON[m[1]]
				}
				if !ok || !decimal.Match(v) {
					whole = false
					break
				}
				value = strings.Replace(value, m[0], string(v), 1)
			}
			if whole {
				got, filled[tpl] = append(got, value), filled[tpl]+1
			}
		}
		if len(got) != 1 || got[0] != etag {
			t.Errorf("%s: the section's templates fill %q, the golden's ETag is %s", c.Name, got, etag)
		}
	}
	if checked != 4 {
		t.Errorf("playlists.json pins %d ETags, want 4", checked)
	}
	for _, tpl := range templates {
		if filled[tpl] == 0 {
			t.Errorf("the template %s fills no case of playlists.json", tpl)
		}
	}
}

// TestTheSharedStateErrorsAreReservedRows: each error pair the contract adds
// is a row of PROTOCOL.md's error table marked reserved, since no route
// sends it, each existing pair it refers to is a row, and the section names
// every one of them, its status beside its code.
func TestTheSharedStateErrorsAreReservedRows(t *testing.T) {
	surface := readStatewireSurface(t)
	rows := map[errorPair]bool{}
	for _, r := range protocolErrorRows(t) {
		rows[r.pair] = r.reserved
	}
	for _, p := range surface.Errors {
		if reserved, ok := rows[errorPair{p.Status, p.Code}]; !ok || !reserved {
			t.Errorf("PROTOCOL.md's error table has no row %d %s marked %q", p.Status, p.Code, reservedRowMarker)
		}
	}
	for _, p := range surface.References {
		if _, ok := rows[errorPair{p.Status, p.Code}]; !ok {
			t.Errorf("the contract refers to %d %s, which PROTOCOL.md's error table has no row for", p.Status, p.Code)
		}
	}
	_, lines := sharedStateSpec(t)
	text := strings.Join(lines, "\n")
	for _, p := range append(surface.Errors, surface.References...) {
		if !strings.Contains(text, fmt.Sprintf("`%d` `%s`", p.Status, p.Code)) {
			t.Errorf("the section never names `%d` `%s`", p.Status, p.Code)
		}
	}
}

// TestNoReservedRouteIsALiveContract: no heading of PROTOCOL.md, at any
// level, and no bold lead-in's bold words, the forms the routed-endpoint
// guards read as a live contract, name a route the contract reserves or a
// tenant route it depends on; the literal routes the inactivity test drives
// are the contract's /v1 routes, the sender's read, the one ordinary route
// that takes a query, with it and without it, since its query is optional;
// each protected write is registered exactly where the contract does not
// reserve it; and neither view of /v1/health advertises a key the contract
// reserves.
func TestNoReservedRouteIsALiveContract(t *testing.T) {
	reserved := []string{"`POST /v1/me/tenant/state-links"}
	isReserved := map[string]bool{}
	var contract []string
	optional := 0
	for _, r := range statewire.Routes() {
		reserved = append(reserved, "`"+r.Method+" "+r.Path)
		isReserved[r.Method+" "+r.Path] = true
		if p := r.Path; strings.HasPrefix(p, "/v1/") {
			if r.Query != "" {
				p += "?" + r.Query
			}
			contract = append(contract, r.Method+" "+p)
		}
		if r.Authority == statewire.AuthorityOrdinary && r.Query != "" {
			contract = append(contract, r.Method+" "+r.Path)
			optional++
		}
	}
	if optional != 1 {
		t.Errorf("%d ordinary routes take a query, want the sender's read alone", optional)
	}
	for i, line := range strings.Split(readProtocolSpec(t), "\n") {
		lead := ""
		switch {
		case headingLevel(line) > 0:
			lead = line
		case strings.HasPrefix(line, "**"):
			lead = line
			if end := strings.Index(line[2:], "**"); end >= 0 {
				lead = line[:end+4]
			}
		}
		for _, r := range reserved {
			if strings.Contains(lead, r) {
				t.Errorf("PROTOCOL.md:%d names %s` in a heading or a bold lead-in: %q", i+1, r, line)
			}
		}
	}

	var literal []string
	for _, r := range sharedStateReservedRoutes {
		path, query, _ := strings.Cut(r.path, "?")
		if strings.HasPrefix(path, "/v1/me/") {
			continue
		}
		path = strings.Replace(path, "0f8fad5b-d9cb-469f-a165-70867728950e", "{id}", 1)
		if name, _, ok := strings.Cut(query, "="); ok {
			path += "?" + name
		}
		literal = append(literal, r.method+" "+path)
	}
	slices.Sort(literal)
	slices.Sort(contract)
	if !slices.Equal(literal, contract) {
		t.Errorf("the inactivity test drives\n %q\nthe contract reserves\n %q", literal, contract)
	}

	token, _, srv, _ := newHistoryTestServer(t)
	registered := map[string]bool{}
	for _, rt := range srv.routeRegistry() {
		registered[normalizeEndpoint(rt.pattern)] = true
	}
	for _, w := range statewire.ProtectedWrites() {
		if pattern := w.Method + " " + w.Path; registered[normalizeEndpoint(pattern)] == isReserved[pattern] {
			t.Errorf("%s: registered %v, reserved %v; a protected write is served today unless the contract reserves it",
				pattern, registered[normalizeEndpoint(pattern)], isReserved[pattern])
		}
	}
	for _, view := range []string{"", token} {
		resp := doReq(t, srv, http.MethodGet, "/v1/health", view, "", "")
		var health struct {
			Features []string `json:"features"`
		}
		if err := json.Unmarshal([]byte(readBodyString(t, resp)), &health); err != nil || len(health.Features) == 0 {
			t.Fatalf("health (token %v) = %d, %d features, %v", view != "", resp.StatusCode, len(health.Features), err)
		}
		for _, key := range []string{statewire.FeatureHistoryEventIDs, statewire.FeatureRendererHistory, statewire.FeatureStateLinkV1} {
			if slices.Contains(health.Features, key) {
				t.Errorf("health (token %v) advertises %s, which nothing serves", view != "", key)
			}
		}
	}
}

// stringLiterals is every string literal of the Go file at path, unquoted,
// read by its syntax, so a word its comments name is not counted.
func stringLiterals(t *testing.T, path string) map[string]bool {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
			if s, err := strconv.Unquote(lit.Value); err == nil {
				out[s] = true
			}
		}
		return true
	})
	return out
}

// TestTheFixtureNoteAndTheTokenRowsNameTheContract: PROTOCOL.md's note on
// golden fixtures names statewire's goldens, and the token lifecycle's
// Expire and PATCH rows say what each answers once sender qualification
// ships: the CLI's exit 1 and its words, and the console's 403
// sender_qualification_required, the /v1 code as it is beside the
// kebab-case codes that route's handler answers otherwise. The console
// answers snake_case codes elsewhere (cross_origin), so the row speaks of
// that route alone, never of the console's codes as a whole.
func TestTheFixtureNoteAndTheTokenRowsNameTheContract(t *testing.T) {
	spec := readProtocolSpec(t)
	if note := strings.Join(specPart(t, spec, "## Golden fixtures"), "\n"); !strings.Contains(note, "`internal/api/statewire/testdata`") {
		t.Errorf("the golden fixtures' note does not name internal/api/statewire/testdata:\n%s", note)
	}
	rows := map[string]string{}
	for _, l := range specPart(t, spec, "## Operator: Token lifecycle") {
		for _, lead := range []string{"- **Expire**", "- `PATCH /api/tokens/{id}`"} {
			if strings.HasPrefix(l, lead) {
				rows[lead] = l
			}
		}
	}
	for lead, wants := range map[string][]string{
		"- **Expire**": {"once sender qualification ships", "exits 1",
			"`expire: token <id>: current bearer requires sender qualification`"},
		"- `PATCH /api/tokens/{id}`": {"once sender qualification ships", "`403` `sender_qualification_required`",
			"the `/v1` code as it is, beside the kebab-case codes the route's handler answers otherwise (`unknown-token`, `set-expiry`)"},
	} {
		for _, w := range wants {
			if !strings.Contains(rows[lead], w) {
				t.Errorf("the token lifecycle's %s row does not say %q: %q", lead, w, rows[lead])
			}
		}
	}
	if patch := rows["- `PATCH /api/tokens/{id}`"]; strings.Contains(patch, "the console's kebab-case codes") {
		t.Errorf("the PATCH row speaks of the console's codes as a whole, which are not all kebab-case: %q", patch)
	}
	for file, codes := range map[string][]string{
		"handlers_token_lifecycle.go": {"unknown-token", "set-expiry", "sender_qualification_required"},
		"admin.go":                    {"cross_origin"},
	} {
		literals := stringLiterals(t, filepath.Join("..", "admin", file))
		for _, code := range codes {
			if !literals[code] {
				t.Errorf("internal/admin/%s holds no literal %q", file, code)
			}
		}
	}
}
