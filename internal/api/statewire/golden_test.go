package statewire_test

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The goldens' shared values, written once so a case's expected value and
// its bytes in the file are two independent statements of one message.
const (
	linkID   = "3f2a6c1e-9b7d-4e58-a1c3-5d7e9f0b2c4a"
	homeID   = "6a8c0e2f-4b6d-48f1-93a5-c7e9f1b3d5a7"
	hostedID = "9d1f3b5a-7c9e-4b2d-86f8-0a2c4e6a8b9d"
	tenantID = "c4e6a8b0-d2f4-4a6c-b8e0-f2a4c6e8a0b2"
	grantID  = "e7a9c1e3-f5b7-4d9f-8a1c-3e5a7c9e1b3d"
	epoch    = "5c0d8e2a91f34b6a8d7e0c1f2a3b4c5d"

	keyA = "1b3d5f7a-9c1e-4a3b-8d5f-7a9c1e3b5d7f"
	keyB = "2c4e6a8b-0d2f-4b4c-9e6a-8b0d2f4c6e8a"
	keyX = "3d5f7b9c-1e3a-4c5d-af7b-9c1e3a5d7f9b"
	keyM = "4e6a8c0d-2f4b-4d6e-b08c-0d2f4b6e8a0c"
	keyL = "5f7b9d1e-3a5c-4e7f-81d9-1e3a5c7f9b1d"

	evt1 = "4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e6f7"
	evt2 = "5ca3b4c5-d6e7-4f80-b719-b3c4d5e6f708"
	evt3 = "6db4c5d6-e7f8-4091-882a-c4d5e6f70819"
	evt4 = "7ec5d6e7-f809-41a2-993b-d5e6f708192a"
	evt5 = "8fd6e7f8-091a-42b3-aa4c-e6f708192a3b"
	evt6 = "c35b7d9f-1e2a-4b3c-8d4e-5f6a7b8c9d0e"
	evt7 = "d46c8e0a-2f3b-4c4d-9e5f-6a7b8c9d0e1f"
	evt8 = "e57d9f1b-3a4c-4d5e-af60-7b8c9d0e1f2a"
	srcI = "90e7f809-1a2b-43c4-bb5d-f708192a3b4c"
	prod = "a1f8091a-2b3c-44d5-8c6e-08192a3b4c5d"

	plP = "0f8fad5b-d9cb-469f-a165-70867728950e"
	plD = "b2091a2b-3c4d-45e6-9d7f-192a3b4c5d6e"
	s1  = "a1b2c3d4-e5f6-4a7b-8c9d-0e1f2a3b4c5d"
	s2  = "b2c3d4e5-f6a7-4b8c-9d0e-1f2a3b4c5d6e"
	s3  = "c3d4e5f6-a7b8-4c9d-ae0f-2a3b4c5d6e7f"
	s4  = "d4e5f6a7-b8c9-4d0e-bf1a-3b4c5d6e7f80"
	s5  = "5e6f7a8b-9c0d-4e1f-b2a3-c4d5e6f7a8b9"

	op1  = "e5f6a7b8-c9d0-4e1f-80a2-4c5d6e7f8091"
	op2  = "f6a7b8c9-d0e1-4f2a-91b3-5d6e7f8091a2"
	op3  = "07b8c9d0-e1f2-4a3b-a2c4-6e7f8091a2b3"
	op4  = "18c9d0e1-f2a3-4b4c-b3d5-7f8091a2b3c4"
	op5  = "29d0e1f2-a3b4-4c5d-84e6-8091a2b3c4d5"
	op6  = "3ae1f2a3-b4c5-4d6e-95f7-91a2b3c4d5e6"
	op7  = "7f4a5b6c-8d9e-4fa0-b12c-3d4e5f607182"
	op8  = "8a5b6c7d-9eaf-40b1-823d-4e5f60718293"
	op9  = "9b6c7d8e-afb0-41c2-934e-5f60718293a4"
	op10 = "4c1d2e3f-5a6b-4c7d-8e9f-0a1b2c3d4e5f"
	op11 = "5d2e3f4a-6b7c-4d8e-9f0a-1b2c3d4e5f60"
	op12 = "6e3f4a5b-7c8d-4e9f-a01b-2c3d4e5f6071"
	op13 = "bd8e9fa0-c1d2-4e3f-9041-5263748596a7"
	op14 = "ac7d8e9f-b0c1-4d2e-8f30-415263748596"
	op15 = "ce9fa0b1-d2e3-4f40-a152-63748596a7b8"
	op16 = "d0a1b2c3-e4f5-4a6b-9c7d-8e9fa0b1c2d3"
	op17 = "e1b2c3d4-f5a6-4b7c-ad8e-9fa0b1c2d3e4"
	op18 = "f2c3d4e5-a6b7-4c8d-be9f-a0b1c2d3e4f5"
	op19 = "a3b4c5d6-e7f8-4a9b-8c0d-1e2f3a4b5c6d"
	evt9 = "f68e0a2c-4b5d-4e6f-b071-8c9d0e1f2a3b"

	big1 int64 = 9007199254740993 // 2^53 + 1, which a float64 cannot hold
	big2 int64 = 9007199254740994 // 2^53 + 2, its neighbour, which one can
	big3 int64 = 9007199254740995
	big4 int64 = 9007199254740996
	big5 int64 = 9007199254740997
	big6 int64 = 9007199254740998
	big7 int64 = 9007199254740999

	t1 int64 = 1765800000123456001
	t2 int64 = 1765800060000000001
	t3 int64 = 1765800120000000001
	t4 int64 = 1765800180000000001
	t5 int64 = 1765800240000000001
	t6 int64 = 1765800300000000001
	t7 int64 = 1765800360000000001
)

func i64(v int64) *int64 { return &v }
func yes(v bool) *bool   { return &v }

// goldenCase is one message of a golden: a request (no status), an answer
// to one (an HTTP status) or an answer of the internal contract (answer).
// In a story of several devices, sender names the device a case is from or
// to, and query is the query its request was sent with, where it had one.
type goldenCase struct {
	Name       string            `json:"name"`
	Type       string            `json:"type"`
	Status     int               `json:"status"`
	Answer     bool              `json:"answer"`
	Headers    map[string]string `json:"headers"`
	DecodeOnly bool              `json:"decodeOnly"`
	Refused    string            `json:"refused"`
	Supported  []string          `json:"supported"`
	InvalidIDs []string          `json:"invalidIds"`
	Sender     string            `json:"sender"`
	Query      string            `json:"query"`
	JSON       json.RawMessage   `json:"json"`
}

// envelope is the existing error body these routes answer a refusal with,
// but 409 stale, whose body adds the current document.
type envelope struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

func readGolden(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func loadCases(t *testing.T, name string) []goldenCase {
	t.Helper()
	var f struct {
		Cases []goldenCase `json:"cases"`
	}
	if err := json.Unmarshal(readGolden(t, name), &f); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if len(f.Cases) == 0 {
		t.Fatalf("%s holds no cases", name)
	}
	return f.Cases
}

func compact(t *testing.T, raw []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// typeName is a value's type as a golden names it, without package paths,
// so an instance of the generic stale answer reads Stale[Favorites].
func typeName(v any) string {
	return strings.ReplaceAll(reflect.TypeOf(v).Name(), "github.com/acoseac/1-bit-bridge/internal/api/statewire.", "")
}

// aliases are the goldens' names for a type that is another by declaration.
var aliases = map[string]string{"PublicationResend": "PublicationRequest"}

// checkGolden checks each case of a golden against want, its expected value
// by case name, built in Go apart from the file, in both directions: every
// case has a value and every value a case; the bytes decode, strictly, to
// the value, and the value encodes to the bytes, key for key (but where a
// case is decodeOnly). A refused case is its own test's and has no value.
func checkGolden(t *testing.T, file string, want map[string]any) []goldenCase {
	t.Helper()
	cases := loadCases(t, file)
	seen := map[string]bool{}
	for _, c := range cases {
		if seen[c.Name] {
			t.Errorf("%s: case %q twice", file, c.Name)
		}
		seen[c.Name] = true
		w, ok := want[c.Name]
		switch {
		case c.Refused != "" && ok:
			t.Errorf("%s: refused case %q has an expected value", file, c.Name)
		case c.Refused != "":
		case !ok:
			t.Errorf("%s: case %q has no expected value", file, c.Name)
		default:
			checkCase(t, file+": "+c.Name, c, w)
		}
		checkRaw(t, file+": "+c.Name, c)
	}
	for name := range want {
		if !seen[name] {
			t.Errorf("%s: expected value %q has no case", file, name)
		}
	}
	return cases
}

func checkCase(t *testing.T, at string, c goldenCase, w any) {
	t.Helper()
	if got := typeName(w); got != c.Type && aliases[c.Type] != got {
		t.Errorf("%s: the value is a %s, the golden says %s", at, got, c.Type)
	}
	p := reflect.New(reflect.TypeOf(w))
	dec := json.NewDecoder(bytes.NewReader(c.JSON))
	dec.DisallowUnknownFields()
	if err := dec.Decode(p.Interface()); err != nil {
		t.Errorf("%s: decode: %v", at, err)
	} else if got := p.Elem().Interface(); !reflect.DeepEqual(got, w) {
		t.Errorf("%s: decoded\n got %#v\nwant %#v", at, got, w)
	}
	want := compact(t, c.JSON)
	if !c.DecodeOnly {
		if enc, err := json.Marshal(w); err != nil {
			t.Errorf("%s: encode: %v", at, err)
		} else if !bytes.Equal(enc, want) {
			t.Errorf("%s: encoded\n got %s\nwant %s", at, enc, want)
		}
	}
	if c.Status == 0 && !c.Answer {
		return
	}
	// An answer keeps what it knows past members it does not: unknown keys
	// in every object, the outermost and each nested one, decode to the same
	// value and are not written back, so they carry nothing onward.
	q := reflect.New(reflect.TypeOf(w))
	if err := json.Unmarshal(injectUnknown(t, c.JSON), q.Interface()); err != nil {
		t.Errorf("%s: with unknown members: %v", at, err)
	} else if got := q.Elem().Interface(); !reflect.DeepEqual(got, w) {
		t.Errorf("%s: unknown members changed what decoded:\n got %#v\nwant %#v", at, got, w)
	} else if enc, _ := json.Marshal(got); !c.DecodeOnly && !bytes.Equal(enc, want) {
		t.Errorf("%s: unknown members reached the encoding: %s", at, enc)
	}
}

func generic(t *testing.T, raw []byte) any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func injectUnknown(t *testing.T, raw []byte) []byte {
	t.Helper()
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for _, e := range x {
				walk(e)
			}
			x["zzUnknown"] = map[string]any{"authority": "state", "grant": "all", "enrolled": true}
		case []any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	v := generic(t, raw)
	walk(v)
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

var (
	uuidRe  = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	epochRe = regexp.MustCompile(`^[0-9a-f]{32}$`)
	// idKeys hold a lowercase UUID, or a list of them.
	idKeys = map[string]bool{
		"linkId": true, "memberId": true, "tenantIncarnation": true, "grant": true, "origin": true,
		"operationId": true, "operation": true, "recordingKey": true, "aliasOf": true, "slotId": true,
		"id": true, "conflictOf": true, "playlistId": true, "historyEventId": true, "key": true,
		"sourceIncarnation": true, "producerBinding": true, "deletedIds": true, "dependsOn": true,
	}
)

// checkRaw holds a case's bytes to the presence and type rules: no null
// anywhere, every ID a lowercase UUID (but those it declares invalid), and
// every epoch 32 lowercase hexadecimal characters.
func checkRaw(t *testing.T, at string, c goldenCase) {
	t.Helper()
	var walk func(path, key string, v any)
	walk = func(path, key string, v any) {
		switch x := v.(type) {
		case nil:
			t.Errorf("%s: null at %s: an absent value has no key", at, path)
		case map[string]any:
			for k, e := range x {
				walk(path+"."+k, k, e)
			}
		case []any:
			for i, e := range x {
				walk(path+"["+strconv.Itoa(i)+"]", key, e)
			}
		case string:
			switch {
			case key == "epoch" && !epochRe.MatchString(x):
				t.Errorf("%s: epoch %q at %s is not 32 lowercase hex", at, x, path)
			case idKeys[key] && !uuidRe.MatchString(x) && !slices.Contains(c.InvalidIDs, x):
				t.Errorf("%s: %q at %s is not a lowercase UUID", at, x, path)
			}
		}
	}
	walk("$", "", generic(t, c.JSON))
}

// survivesFloat says whether v comes back from a float64 unchanged.
func survivesFloat(v int64) bool { return int64(float64(v)) == v }

// TestTheGoldensHoldIntegersAFloatCannot: the goldens hold 2^53+1, which a
// float64 rounds to its neighbour 2^53, beside 2^53+2, which it keeps, and
// UnixNano times ending in 001, so a decoder that reads a number through a
// float64 changes them, and the typed round trips, which compare every
// value, fail; and a fractional duration, which an integer reader refuses.
func TestTheGoldensHoldIntegersAFloatCannot(t *testing.T) {
	if survivesFloat(big1) || survivesFloat(t1) || !survivesFloat(big2) {
		t.Fatalf("a float64 keeps %d or %d, or loses %d: the values pin nothing", big1, t1, big2)
	}
	found := map[string]bool{}
	entries, err := os.ReadDir("testdata")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		var walk func(v any)
		walk = func(v any) {
			switch x := v.(type) {
			case map[string]any:
				for _, e := range x {
					walk(e)
				}
			case []any:
				for _, e := range x {
					walk(e)
				}
			case json.Number:
				s := x.String()
				switch {
				case s == strconv.FormatInt(big1, 10), s == strconv.FormatInt(big2, 10):
					found[s] = true
				case len(s) == 19 && strings.HasSuffix(s, "001"):
					found["001"] = true
				case strings.Contains(s, "."):
					if f, err := x.Float64(); err == nil && f != math.Trunc(f) {
						found["fraction"] = true
					}
				}
			}
		}
		walk(generic(t, readGolden(t, e.Name())))
	}
	for _, k := range []string{strconv.FormatInt(big1, 10), strconv.FormatInt(big2, 10), "001", "fraction"} {
		if !found[k] {
			t.Errorf("no golden carries %s", k)
		}
	}
}

// TestEachNewCounterCarriesAnIntegerAFloatCannot: each counter an
// operation's category, a sender's page of dispositions and the internal
// confirmation's category generations carry holds, in some golden, a value
// past 2^53 that a float64 changes, so a decoder that reads any one of those
// keys through a float64 fails that case's typed round trip, key by key.
func TestEachNewCounterCarriesAnIntegerAFloatCannot(t *testing.T) {
	entries, err := os.ReadDir("testdata")
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, e := range entries {
		var f struct {
			Cases []goldenCase `json:"cases"`
		}
		if err := json.Unmarshal(readGolden(t, e.Name()), &f); err != nil {
			t.Fatal(err)
		}
		for _, c := range f.Cases {
			typ := c.Type
			if alias, ok := aliases[typ]; ok {
				typ = alias
			}
			var walk func(path string, v any)
			walk = func(path string, v any) {
				switch x := v.(type) {
				case map[string]any:
					for k, e := range x {
						walk(path+"."+k, e)
					}
				case []any:
					for _, e := range x {
						walk(path, e)
					}
				case json.Number:
					if n, err := x.Int64(); err == nil && !survivesFloat(n) {
						found[typ+path] = true
					}
				}
			}
			walk("", generic(t, c.JSON))
		}
	}
	for _, k := range []string{
		"Operation.categoryGeneration",
		"PublicationRequest.categoryGenerations.favorites",
		"PublicationRequest.categoryGenerations.playlists",
		"PublicationRequest.categoryGenerations.history",
		"SenderStatus.dispositions.changes.sequence",
		"SenderStatus.dispositions.highWater",
	} {
		if !found[k] {
			t.Errorf("no golden carries %s past what a float64 holds", k)
		}
	}
}

// TestThereAreThirteenGoldens: the contract's goldens, by name, no more.
func TestThereAreThirteenGoldens(t *testing.T) {
	entries, err := os.ReadDir("testdata")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	want := []string{"errors.json", "favorites.json", "history-identified.json", "history-legacy.json",
		"history-state.json", "inventory.json", "mappings.json", "membership.json", "operations.json",
		"playlists.json", "publication.json", "sender.json", "surface.json"}
	if !slices.Equal(got, want) {
		t.Fatalf("testdata holds %v, want %v", got, want)
	}
}
