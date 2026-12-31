package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/player/dacprofile"
)

// golden is the export the iOS app bundles, beside the package.
const golden = "DACCatalog.ios.json"

// baselineSHA256 is the SHA-256 of the iOS registry's baseline the dispatch
// gave (testdata/ios-registry-3145606a.json), a dump of the live registry's
// objects at iOS 3145606a: an input, never derived from the catalog.
const baselineSHA256 = "a91415f917dcf6f18da58e6d265ad9af46b65b9c2a0e6e0f7852d92105749167"

// fresh is the embedded catalog's export.
func fresh(t *testing.T) []byte {
	t.Helper()
	db, err := dacprofile.Default()
	if err != nil {
		t.Fatal(err)
	}
	b, err := build(db)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestTheExportIsItsGolden: a fresh export of the embedded catalog is
// DACCatalog.ios.json byte for byte; the file decodes strictly into the
// shape iOS PR 2 reads, every key present and in its order (its decoding
// encodes to the same bytes); -check passes on it, writing nothing, and
// refuses a copy a byte of which differs, which a run without -check
// rewrites. It logs the SHA-256 the iOS app pins.
func TestTheExportIsItsGolden(t *testing.T) {
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s: sha256 %x", golden, sha256.Sum256(want))
	if got := fresh(t); !bytes.Equal(got, want) {
		t.Errorf("%s is not a fresh export of the catalog: write it with ios-export", golden)
	}
	type src struct {
		Kind string  `json:"kind"`
		Date *string `json:"date"`
	}
	var shape struct {
		ExportVersion int      `json:"exportVersion"`
		GenericNames  []string `json:"genericNames"`
		Rows          []struct {
			ID             string   `json:"id"`
			Name           string   `json:"name"`
			Maker          string   `json:"maker"`
			LegacyPatterns []string `json:"legacyPatterns"`
			LegacyCeiling  string   `json:"legacyCeiling"`
			PCM            struct {
				MaxRateHz int `json:"maxRateHz"`
				BitDepth  int `json:"bitDepth"`
			} `json:"pcm"`
			VolumeTopology string `json:"volumeTopology"`
			Timing         struct {
				IOBufferMs          *int `json:"ioBufferMs"`
				DSDResyncMs         *int `json:"dsdResyncMs"`
				PCMEntryResyncMs    *int `json:"pcmEntryResyncMs"`
				ColdStartExtraMs    *int `json:"coldStartExtraMs"`
				TransitionCushionMs *int `json:"transitionCushionMs"`
			} `json:"timing"`
			HiddenMode bool `json:"hiddenMode"`
			NameKeys   struct {
				PortNames      []string `json:"portNames"`
				Tokens         []string `json:"tokens"`
				ExcludedTokens []string `json:"excludedTokens"`
				Scope          string   `json:"scope"`
			} `json:"nameKeys"`
			Evidence struct {
				Heard []struct {
					Rate   string `json:"rate"`
					Source src    `json:"source"`
				} `json:"heard"`
				Failed []struct {
					Rate    string `json:"rate"`
					Failure string `json:"failure"`
					Source  src    `json:"source"`
				} `json:"failed"`
				Statement struct {
					Case   string  `json:"case"`
					UpTo   *string `json:"upTo"`
					Source *src    `json:"source"`
				} `json:"statement"`
				SiblingNote *string `json:"siblingNote"`
			} `json:"evidence"`
		} `json:"rows"`
	}
	dec := json.NewDecoder(bytes.NewReader(want))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&shape); err != nil {
		t.Fatalf("%s does not decode into the export's shape: %v", golden, err)
	}
	var again bytes.Buffer
	enc := json.NewEncoder(&again)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(shape); err != nil || !bytes.Equal(again.Bytes(), want) {
		t.Errorf("%s holds a key out of the shape's order or misses one (%v)", golden, err)
	}
	if shape.ExportVersion != exportVersion || len(shape.Rows) == 0 {
		t.Errorf("%s: export version %d, %d rows", golden, shape.ExportVersion, len(shape.Rows))
	}

	var out bytes.Buffer
	if err := run(golden, true, &out); err != nil || !strings.Contains(out.String(), fmt.Sprintf("sha256 %x", sha256.Sum256(want))) {
		t.Errorf("-check on %s: %v, %q", golden, err, out.String())
	}
	copied := filepath.Join(t.TempDir(), golden)
	flipped := slices.Clone(want)
	flipped[len(flipped)/2] ^= 0x01
	if err := os.WriteFile(copied, flipped, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run(copied, true, &out); !errors.Is(err, errDiffers) {
		t.Errorf("-check on a copy with a byte flipped: %v, want errDiffers", err)
	}
	if b, err := os.ReadFile(copied); err != nil || !bytes.Equal(b, flipped) {
		t.Errorf("-check wrote the file (%v)", err)
	}
	if err := run(copied, false, &out); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(copied); err != nil || !bytes.Equal(b, want) {
		t.Errorf("a run without -check did not write the fresh export (%v)", err)
	}
}

// TestTheExportIsDeterministic: two exports of the catalog are the same
// bytes, and so are exports of its profiles in another order, reversed and
// rotated: rows go by ios.order, never by the database's order.
func TestTheExportIsDeterministic(t *testing.T) {
	first := fresh(t)
	if second := fresh(t); !bytes.Equal(first, second) {
		t.Error("two exports of the catalog differ")
	}
	for name, order := range map[string]func(ps []dacprofile.Profile){
		"reversed": slices.Reverse[[]dacprofile.Profile],
		"rotated":  func(ps []dacprofile.Profile) { copy(ps, append(slices.Clone(ps[7:]), ps[:7]...)) },
	} {
		db, err := dacprofile.Default()
		if err != nil {
			t.Fatal(err)
		}
		order(db.Profiles)
		if got, err := build(db); err != nil || !bytes.Equal(got, first) {
			t.Errorf("the catalog's profiles %s export otherwise (%v)", name, err)
		}
	}
}

// TestAnUnrecordedRowExportsNoEvidence: an iOS row with no rate heard or
// failed and no statement holds no DoP claim (dop null, and no dop line,
// which the lint takes), and exports no heard or failed entry and the
// statement unrecorded, with no rate and no source.
func TestAnUnrecordedRowExportsNoEvidence(t *testing.T) {
	db := &dacprofile.Database{SchemaVersion: dacprofile.SchemaVersion, IOSGenericNames: []dacprofile.GenericName{},
		Profiles: []dacprofile.Profile{{
			ID: "fixture.unrecorded", Name: "Fixture Unrecorded", Match: []dacprofile.Match{}, Caveats: []dacprofile.Caveat{},
			IOS: &dacprofile.IOS{Order: 1, Maker: "Fixture", LegacyPatterns: []string{"Unrecorded"}, LegacyCeilingBitRate: 11289600,
				PortNames: []string{}, NameTokens: []string{"Unrecorded"}, ExcludedTokens: []string{}, NameScope: "model",
				PCM: dacprofile.IOSPCM{MaxRateHz: 384000, BitDepth: 32}, VolumeTopology: "unknown"},
			Provenance: []string{"ios: DACProfile.swift fixture.unrecorded at iOS 6a1241eb"},
		}}}
	if problems := db.Lint(); len(problems) > 0 {
		t.Fatalf("an iOS row with no DoP evidence lints as %v", problems)
	}
	b, err := build(db)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Rows []struct {
			Evidence map[string]json.RawMessage `json:"evidence"`
		} `json:"rows"`
	}
	if err := json.Unmarshal(b, &got); err != nil || len(got.Rows) != 1 {
		t.Fatalf("the export: %v, %s", err, b)
	}
	ev := got.Rows[0].Evidence
	for key, want := range map[string]string{"heard": `[]`, "failed": `[]`, "siblingNote": `null`} {
		if string(ev[key]) != want {
			t.Errorf("evidence.%s is %s, want %s", key, ev[key], want)
		}
	}
	var s map[string]json.RawMessage
	if err := json.Unmarshal(ev["statement"], &s); err != nil || len(s) != 3 || string(s["case"]) != `"unrecorded"` ||
		string(s["upTo"]) != "null" || string(s["source"]) != "null" {
		t.Errorf("the statement is %s, want unrecorded with no rate and no source (%v)", ev["statement"], err)
	}
}

// corpusName is a name of the baseline's parity corpus or its known
// siblings, with the live matcher's answer at iOS 3145606a (null for none),
// the strict matcher's, and whether iOS PR 1 declares the two apart; or a
// name declared past the baseline (declared), with the answers each matcher
// must give it.
type corpusName struct {
	Name      string
	Live      *string
	Strict    json.RawMessage
	Exception bool
}

// live is c's live answer, "" for none.
func (c corpusName) live() string {
	if c.Live == nil {
		return ""
	}
	return *c.Live
}

// fold is s with A to Z in lower case: Swift's lowercased() on the printable
// ASCII every catalog name and corpus name is.
func fold(s string) string {
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			r += 'a' - 'A'
		}
		return r
	}, s)
}

// firstHit is the live matcher's answer for name: the first row, in order,
// one of whose patterns the folded name holds, or "" for none.
func firstHit(name string, ids []string, patterns [][]string) string {
	for i, ps := range patterns {
		if slices.ContainsFunc(ps, func(p string) bool { return strings.Contains(fold(name), fold(p)) }) {
			return ids[i]
		}
	}
	return ""
}

// strictMatch is iOS PR 1's strict matcher on a USB port, over the export's
// name keys, in the baseline's form of its answer: a generic name is
// unknown, then a port name, trimmed with its case kept, then a token one row
// alone holds and none of its excluded tokens rules out.
func strictMatch(name string, x export) string {
	if slices.ContainsFunc(x.GenericNames, func(g string) bool { return fold(strings.TrimSpace(g)) == fold(strings.TrimSpace(name)) }) {
		return `{"unknown":"generic"}`
	}
	holds := func(ts []string) bool {
		return slices.ContainsFunc(ts, func(tk string) bool { return strings.Contains(fold(name), fold(tk)) })
	}
	tiers := []func(r row) bool{
		func(r row) bool {
			return slices.ContainsFunc(r.NameKeys.PortNames, func(p string) bool { return strings.TrimSpace(p) == strings.TrimSpace(name) })
		},
		func(r row) bool { return holds(r.NameKeys.Tokens) && !holds(r.NameKeys.ExcludedTokens) },
	}
	for i, in := range tiers {
		var hits []row
		for _, r := range x.Rows {
			if in(r) {
				hits = append(hits, r)
			}
		}
		switch {
		case len(hits) == 1:
			return fmt.Sprintf(`{"known":{"id":%q,"scope":%q,"tier":%q}}`, hits[0].ID, hits[0].NameKeys.Scope, []string{"exact", "token"}[i])
		case len(hits) > 1:
			return `{"unknown":"ambiguous"}`
		}
	}
	return `{"unknown":"noMatch"}`
}

// strictKnown is the row a strict answer knows, "" for none.
func strictKnown(answer string) string {
	var a struct{ Known *struct{ ID string } }
	if json.Unmarshal([]byte(answer), &a) != nil || a.Known == nil {
		return ""
	}
	return a.Known.ID
}

// foldAll is a decoded JSON list of strings, folded.
func foldAll(v any) any {
	out := []any{}
	for _, s := range v.([]any) {
		out = append(out, fold(s.(string)))
	}
	return out
}

// baseline is the iOS registry's baseline as the parity reads it: its generic
// names, iOS PR 1's parity corpus and known siblings with each matcher's
// answer at iOS 3145606a, and its rows in the registry's shape.
type baseline struct {
	GenericNames                []string
	ParityCorpus, KnownSiblings []corpusName
	Rows                        []map[string]any
}

// readBaseline is testdata/ios-registry-3145606a.json, refused unless its
// SHA-256 is the dispatch's.
func readBaseline(t *testing.T) baseline {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "ios-registry-3145606a.json"))
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(b)); got != baselineSHA256 {
		t.Fatalf("the baseline's SHA-256 is %s, not the dispatch's %s", got, baselineSHA256)
	}
	var base baseline
	if err := json.Unmarshal(b, &base); err != nil {
		t.Fatal(err)
	}
	return base
}

// declared is what the catalog holds past the baseline (B944): its rows in
// the export's own shape, in order after the baseline's; the names their
// units reported; the known siblings after the baseline's, those an added
// row brings (B944) and those of the baseline's own rows (B1272), each
// name with the answers both matchers must give it; and the rows among them
// that match by their exact port name alone (B976).
type declared struct {
	rows            []row
	names, siblings []corpusName
	strictOnly      []strictOnly
}

// strictOnly declares a row past the baseline that has no legacy pattern, so
// the live matcher answers its names with no row and the strict matcher alone
// matches it, by its exact port name, and says why it has none (B976). It
// exempts the row from two checks and no other: namesApart's ask that the
// live matcher answer its names with it, and the parity's refusal of a
// declared name the two matchers answer apart, for its exact port names alone.
type strictOnly struct {
	id, why string
}

// clone is add with each of its lists copied, so a case's change to one
// reaches no other.
func (add declared) clone() declared {
	return declared{rows: slices.Clone(add.rows), names: slices.Clone(add.names), siblings: slices.Clone(add.siblings),
		strictOnly: slices.Clone(add.strictOnly)}
}

// strict reports whether add declares the row id strict-only.
func (add declared) strict(id string) bool {
	return slices.ContainsFunc(add.strictOnly, func(s strictOnly) bool { return s.id == id })
}

// unpermitted is why add does not let the two matchers answer c, a name it
// declares, apart, or "" where it does: only a strict-only row's exact port
// name may be answered so (B976), its live answer no row, its strict answer
// that row's exact match, and the name, trimmed with its case kept, a port
// name the row is declared with.
func (add declared) unpermitted(c corpusName) string {
	var a struct{ Known *struct{ ID, Tier string } }
	switch {
	case c.Live != nil:
		return fmt.Sprintf("its live answer is %q, not no row", *c.Live)
	case json.Unmarshal(c.Strict, &a) != nil || a.Known == nil || a.Known.Tier != "exact":
		return fmt.Sprintf("its strict answer %s is no row's exact match", c.Strict)
	case !add.strict(a.Known.ID):
		return fmt.Sprintf("%s is not declared strict-only", a.Known.ID)
	}
	i := slices.IndexFunc(add.rows, func(r row) bool { return r.ID == a.Known.ID })
	if i < 0 || !slices.ContainsFunc(add.rows[i].NameKeys.PortNames, func(p string) bool { return strings.TrimSpace(p) == strings.TrimSpace(c.Name) }) {
		return fmt.Sprintf("it is no port name %s is declared with", a.Known.ID)
	}
	return ""
}

// additions are the catalog's rows, names and known siblings past the
// baseline, and which of those rows are strict-only, declared in this file by
// hand from each row's submission and its maker's figures, never from the
// catalog or the export, so the export is held to them as it is to the
// baseline.
var additions = declared{
	rows: []row{{
		// The Fosi Audio ZH3 (B944), from its wizard submission of 2026-11-19
		// (app 2.2 (17), iOS 27.3) by the iOS procedure's rules, and its
		// maker's page read that day: DSD64 heard after a click; DSD128 and
		// DSD256 held the lock proxy with the listening not sure, neither
		// heard nor failed; DSD512, never attempted, its 1411.2 kHz carrier
		// asked in the PCM sweep and 768 kHz negotiated, refused; every PCM
		// rate to 768 kHz negotiated exactly, the submitter's 32 bits the
		// maker's USB figure too; its own volume control, which the iOS slider
		// does not move, and DoP held below iOS maximum with the tone heard,
		// so the volume unknown; no time a rung measured clean; and the
		// maker's DSD512, which names no transport.
		ID: "fosiaudio.zh3", Name: "Fosi Audio ZH3", Maker: "Fosi Audio", LegacyPatterns: []string{"Fosi Audio ZH3"},
		LegacyCeiling: "dsd64", PCM: dacprofile.IOSPCM{MaxRateHz: 768000, BitDepth: 32}, VolumeTopology: "unknown",
		NameKeys: nameKeys{PortNames: []string{"Fosi Audio ZH3"}, Tokens: []string{"Fosi Audio ZH3"}, ExcludedTokens: []string{}, Scope: "model"},
		Evidence: evidence{
			Heard:     []heard{{Rate: "dsd64", Source: source{Kind: "submission", Date: ptr("2026-11-19")}}},
			Failed:    []failed{{Rate: "dsd512", Failure: "carrierRefused", Source: source{Kind: "submission", Date: ptr("2026-11-19")}}},
			Statement: statement{Case: "dsdWithoutDoPStatement", UpTo: ptr("dsd512"), Source: &source{Kind: "maker", Date: ptr("2026-11-19")}},
		},
	}, {
		// The iKKO LOT Magic-ARC (B958), from its wizard submission of
		// 2026-11-19 (app 2.2 (17), iOS 27.2.1, its port classed as
		// Headphones) by the iOS procedure's rules, and iKKO's store page for
		// it as archived: DSD64, DSD128 and DSD256 refused on every attempt,
		// their carriers not negotiated, and DSD512, never attempted, its
		// 1411.2 kHz carrier asked in the PCM sweep and 48 kHz negotiated,
		// refused; no rate heard, so no legacy ceiling, and no DSD stated by
		// its PCM ceiling, which carries no DoP carrier, since iKKO states no
		// DSD figure; every PCM rate from 44.1 to 1411.2 kHz negotiated as
		// 48 kHz, so 48 kHz, at 24 bits, the submitter's figure and iKKO's
		// last (24bit/96kHz, after 16bits/48kHz); no volume control of its
		// own and the iOS volume changing its level, which does not say how,
		// so the volume unknown; and no time a step measured, the 40 ms IO
		// buffer it granted left unset, as on every PCM-only row.
		ID: "ikko.magicarc", Name: "iKKO LOT Magic-ARC", Maker: "iKKO", LegacyPatterns: []string{"Ikko Magic-Arc"},
		LegacyCeiling: "none", PCM: dacprofile.IOSPCM{MaxRateHz: 48000, BitDepth: 24}, VolumeTopology: "unknown",
		NameKeys: nameKeys{PortNames: []string{"Ikko Magic-Arc"}, Tokens: []string{"Ikko Magic-Arc"}, ExcludedTokens: []string{}, Scope: "model"},
		Evidence: evidence{
			Heard: []heard{},
			Failed: []failed{
				{Rate: "dsd64", Failure: "carrierRefused", Source: source{Kind: "submission", Date: ptr("2026-11-19")}},
				{Rate: "dsd128", Failure: "carrierRefused", Source: source{Kind: "submission", Date: ptr("2026-11-19")}},
				{Rate: "dsd256", Failure: "carrierRefused", Source: source{Kind: "submission", Date: ptr("2026-11-19")}},
				{Rate: "dsd512", Failure: "carrierRefused", Source: source{Kind: "submission", Date: ptr("2026-11-19")}},
			},
			Statement: statement{Case: "noDSD", Source: &source{Kind: "pcmCeiling", Date: ptr("2026-11-19")}},
		},
	}, {
		// The Kiwi Ears AD1 (B976), from its wizard submission of 2026-11-21
		// (app 2.2 (17), iOS 27.2.1, its port classed as Headphones) by the
		// iOS procedure's rules, and Kiwi Ears' pages read that day: DSD64 and
		// DSD128 heard, every attempt at the lock proxy, at iOS volume 0.3;
		// DSD256 refused on every attempt, its 705.6 kHz carrier not
		// negotiated; DSD512, never attempted, its 1411.2 kHz carrier asked in
		// the PCM sweep and 384 kHz negotiated, refused; so DSD128 its legacy
		// ceiling; every PCM rate from 44.1 to 384 kHz negotiated exactly, so
		// 384 kHz, the submitter's 32 bits Kiwi Ears' USB figure too
		// (32Bit/384kHz); no volume control of its own and the iOS volume
		// changing its level, with DoP heard below iOS maximum, so the volume
		// host-synced; every time null, each clean at or within its iOS
		// default; no DSD figure from Kiwi Ears, so no statement; and its port
		// name, AD1, which lies inside its sibling's, AD1 Pro, and is too short
		// for a token, so no legacy pattern and no token: strict-only.
		ID: "kiwiears.ad1", Name: "Kiwi Ears AD1", Maker: "Kiwi Ears", LegacyPatterns: []string{},
		LegacyCeiling: "dsd128", PCM: dacprofile.IOSPCM{MaxRateHz: 384000, BitDepth: 32}, VolumeTopology: "hostSyncedDACGain",
		NameKeys: nameKeys{PortNames: []string{"AD1"}, Tokens: []string{}, ExcludedTokens: []string{}, Scope: "model"},
		Evidence: evidence{
			Heard: []heard{
				{Rate: "dsd64", Source: source{Kind: "submission", Date: ptr("2026-11-21")}},
				{Rate: "dsd128", Source: source{Kind: "submission", Date: ptr("2026-11-21")}},
			},
			Failed: []failed{
				{Rate: "dsd256", Failure: "carrierRefused", Source: source{Kind: "submission", Date: ptr("2026-11-21")}},
				{Rate: "dsd512", Failure: "carrierRefused", Source: source{Kind: "submission", Date: ptr("2026-11-21")}},
			},
			Statement: statement{Case: "unrecorded"},
		},
	}, {
		// The FiiO BTR17 (B1116), from its wizard submission of 2026-12-03
		// (app 2.3 (18), iOS 27.2.1, its port USBAudio, not classed as
		// Headphones) by the iOS procedure's rules, and FiiO's BTR17 parameters
		// page read that day: DSD64, DSD128 and DSD256 heard, 3 of 3 attempts
		// at each at the lock proxy at iOS volume 1.0, each carrier negotiated
		// exactly and none refused; DSD512, never attempted, its 1411.2 kHz
		// carrier asked in the PCM sweep and 768 kHz negotiated, refused, a
		// failure from the submission held apart from FiiO's statement, which
		// would refuse DSD512 by itself; so DSD256 its legacy ceiling; every PCM
		// rate from 44.1 to 768 kHz negotiated exactly, so 768 kHz, the
		// submitter's 32 bits FiiO's USB figure too (PCM: Up to 768kHz/32bit);
		// a volume control of its own that the iOS slider does not move, and
		// no DSD attempt below iOS maximum to show whether iOS scales the
		// samples; every time null: the IO buffer not granted at 768 kHz, the
		// settle, the PCM entry and the cold start each clean within its iOS
		// default, and the transition cushion unset, its soft clicks on a DAC
		// that is no Chord's; and FiiO's statement of DoP to DSD256 (DSD: Up to
		// DSD512 (Native), DOP256), dated the day it was read. A second
		// submission (B1316), of 2026-12-09 (app 2.3 (18), iOS 27.2.1, the same
		// 11-byte port name on a port classed as Headphones), gave the same
		// volume answers, and DSD64, DSD128 and DSD256 each reached the lock
		// proxy on 3 of 3 attempts at iOS volume 0.5, below maximum, with a
		// clean tone heard: so iOS did not scale the samples there, which
		// dacOwnsGain says it does, while the slider does not move the level,
		// which hostSyncedDACGain needs, and the volume is unknown. It showed no
		// other value wrong: no DSD512 attempt, PCM to 768 kHz, the IO buffer,
		// the settle and the PCM entry, no clicks, its cold start untested.
		ID: "fiio.btr17", Name: "FiiO BTR17", Maker: "FiiO", LegacyPatterns: []string{"FIIO BTR17"},
		LegacyCeiling: "dsd256", PCM: dacprofile.IOSPCM{MaxRateHz: 768000, BitDepth: 32}, VolumeTopology: "unknown",
		NameKeys: nameKeys{PortNames: []string{"FIIO BTR17 "}, Tokens: []string{"FIIO BTR17"}, ExcludedTokens: []string{}, Scope: "model"},
		Evidence: evidence{
			Heard: []heard{
				{Rate: "dsd64", Source: source{Kind: "submission", Date: ptr("2026-12-03")}},
				{Rate: "dsd128", Source: source{Kind: "submission", Date: ptr("2026-12-03")}},
				{Rate: "dsd256", Source: source{Kind: "submission", Date: ptr("2026-12-03")}},
			},
			Failed:    []failed{{Rate: "dsd512", Failure: "carrierRefused", Source: source{Kind: "submission", Date: ptr("2026-12-03")}}},
			Statement: statement{Case: "dop", UpTo: ptr("dsd256"), Source: &source{Kind: "maker", Date: ptr("2026-12-03")}},
		},
	}, {
		// The FiiO BTR15 (B1143), from its wizard submission of 2026-12-04
		// (app 2.3 (18), iOS 27.2.1, its port USBAudio, not classed as
		// Headphones) by the iOS procedure's rules, and FiiO's BTR15 parameters
		// page read that day: DSD64 and DSD128 heard, 3 of 3 attempts at each
		// at the lock proxy at iOS volume 0.3; DSD256 refused on every attempt,
		// its 705.6 kHz carrier not negotiated; DSD512, never attempted, its
		// 1411.2 kHz carrier asked in the PCM sweep and 384 kHz negotiated,
		// refused, a failure from the submission held apart from FiiO's
		// statement, which would refuse DSD512 by itself; so DSD128 its legacy
		// ceiling; every PCM rate from 44.1 to 384 kHz negotiated exactly, so
		// 384 kHz, the submitter's 32 bits FiiO's USB figure too (PCM: support
		// up to 384KHz/32bit); a volume control of its own that the iOS slider
		// does not move, and DoP held below iOS maximum with the tone heard, so
		// the volume unknown; every time null: the IO buffer not granted at
		// 384 kHz, the settle, the PCM entry and the cold start each clean
		// within its iOS default, and the transition cushion unset, no clicks
		// heard; and FiiO's DSD256 (DSD: Support up to DSD256), a figure that
		// names no transport, dated the day it was read.
		ID: "fiio.btr15", Name: "FiiO BTR15", Maker: "FiiO", LegacyPatterns: []string{"FIIO BTR15"},
		LegacyCeiling: "dsd128", PCM: dacprofile.IOSPCM{MaxRateHz: 384000, BitDepth: 32}, VolumeTopology: "unknown",
		NameKeys: nameKeys{PortNames: []string{"FIIO BTR15 "}, Tokens: []string{"FIIO BTR15"}, ExcludedTokens: []string{}, Scope: "model"},
		Evidence: evidence{
			Heard: []heard{
				{Rate: "dsd64", Source: source{Kind: "submission", Date: ptr("2026-12-04")}},
				{Rate: "dsd128", Source: source{Kind: "submission", Date: ptr("2026-12-04")}},
			},
			Failed: []failed{
				{Rate: "dsd256", Failure: "carrierRefused", Source: source{Kind: "submission", Date: ptr("2026-12-04")}},
				{Rate: "dsd512", Failure: "carrierRefused", Source: source{Kind: "submission", Date: ptr("2026-12-04")}},
			},
			Statement: statement{Case: "dsdWithoutDoPStatement", UpTo: ptr("dsd256"), Source: &source{Kind: "maker", Date: ptr("2026-12-04")}},
		},
	}, {
		// The Fosi Audio MD3 (B1179), from its wizard submission of 2026-12-05
		// (app 2.3 (18), iOS 27.2.1, its port USBAudio, not classed as
		// Headphones) by the iOS procedure's rules, and Fosi Audio's MD3
		// product page read that day: DSD64 and DSD128 heard, a click then the
		// tone, each carrier negotiated exactly and at the lock proxy on 3 of 3
		// attempts at iOS volume 1.0; DSD256 refused on every attempt, its
		// 705.6 kHz carrier not negotiated; DSD512, never attempted, its
		// 1411.2 kHz carrier asked in the PCM sweep and 384 kHz negotiated,
		// refused, a failure from the submission held apart from the maker's
		// statement; so DSD128 its legacy ceiling; every PCM rate from 44.1 to
		// 384 kHz negotiated exactly, so 384 kHz, the submitter's 32 bits the
		// maker's UAC 2.0 figure too (UAC 2.0: PCM 32bit/384kHz); a volume
		// control of its own that the iOS slider does not move, and no DSD
		// attempt below iOS maximum, so the DAC owns its gain; every time null,
		// no hidden mode; and the maker's DSD256 (Native), a figure that names
		// no DoP, dated the day it was read.
		ID: "fosiaudio.md3", Name: "Fosi Audio MD3", Maker: "Fosi Audio", LegacyPatterns: []string{"Fosi Audio MD3"},
		LegacyCeiling: "dsd128", PCM: dacprofile.IOSPCM{MaxRateHz: 384000, BitDepth: 32}, VolumeTopology: "dacOwnsGain",
		NameKeys: nameKeys{PortNames: []string{"Fosi Audio MD3"}, Tokens: []string{"Fosi Audio MD3"}, ExcludedTokens: []string{}, Scope: "model"},
		Evidence: evidence{
			Heard: []heard{
				{Rate: "dsd64", Source: source{Kind: "submission", Date: ptr("2026-12-05")}},
				{Rate: "dsd128", Source: source{Kind: "submission", Date: ptr("2026-12-05")}},
			},
			Failed: []failed{
				{Rate: "dsd256", Failure: "carrierRefused", Source: source{Kind: "submission", Date: ptr("2026-12-05")}},
				{Rate: "dsd512", Failure: "carrierRefused", Source: source{Kind: "submission", Date: ptr("2026-12-05")}},
			},
			Statement: statement{Case: "dsdWithoutDoPStatement", UpTo: ptr("dsd256"), Source: &source{Kind: "maker", Date: ptr("2026-12-05")}},
		},
	}, {
		// The iBasso Jr. Macaron (B1197), from its wizard submission of
		// 2026-12-06 (app 2.3 (18), iOS 27.2.1, its port USBAudio, not classed
		// as Headphones) by the iOS procedure's rules, and Headphone Zone's
		// page for it read that day, iBasso's own page not read: DSD64 and
		// DSD128 heard, a click then the tone, each carrier negotiated exactly
		// and at the lock proxy on 3 of 3 attempts at iOS volume 0.3; DSD256
		// refused on every attempt, its 705.6 kHz carrier not negotiated;
		// DSD512, never attempted, its 1411.2 kHz carrier asked in the PCM
		// sweep and 384 kHz negotiated, refused, a failure from the submission
		// held apart from the retailer's statement; so DSD128 its legacy
		// ceiling; every PCM rate from 44.1 to 384 kHz negotiated exactly, so
		// 384 kHz, the submitter's 32 bits the retailer's figure too (PCM
		// 32bit/384kHz); a volume control of its own that the iOS slider does
		// not move, and DoP held below iOS maximum with the tone heard, so the
		// volume unknown; PCM after DoP not sure at 150 ms and clean at 250 ms,
		// so 250 ms, every other time null; no hidden mode; and the retailer's
		// native DSD256, a figure that names no DoP, dated the day it was read.
		ID: "ibasso.jrmacaron", Name: "iBasso Jr. Macaron", Maker: "iBasso", LegacyPatterns: []string{"Macaron"},
		LegacyCeiling: "dsd128", PCM: dacprofile.IOSPCM{MaxRateHz: 384000, BitDepth: 32}, VolumeTopology: "unknown",
		Timing:   dacprofile.IOSTiming{PCMEntryResyncMs: ptr(250)},
		NameKeys: nameKeys{PortNames: []string{"Macaron"}, Tokens: []string{"Macaron"}, ExcludedTokens: []string{}, Scope: "model"},
		Evidence: evidence{
			Heard: []heard{
				{Rate: "dsd64", Source: source{Kind: "submission", Date: ptr("2026-12-06")}},
				{Rate: "dsd128", Source: source{Kind: "submission", Date: ptr("2026-12-06")}},
			},
			Failed: []failed{
				{Rate: "dsd256", Failure: "carrierRefused", Source: source{Kind: "submission", Date: ptr("2026-12-06")}},
				{Rate: "dsd512", Failure: "carrierRefused", Source: source{Kind: "submission", Date: ptr("2026-12-06")}},
			},
			Statement: statement{Case: "dsdWithoutDoPStatement", UpTo: ptr("dsd256"), Source: &source{Kind: "retailer", Date: ptr("2026-12-06")}},
		},
	}, {
		// The Questyle M12i (B1301), from its wizard submission of 2026-12-08
		// (app 2.3 (18), iOS 27.2.1, its port classed as Headphones) by the
		// iOS procedure's rules, and Questyle's M12i product page read
		// 2026-12-09: DSD64, DSD128 and DSD256 heard, the lock proxy on 3 of 3
		// attempts at each at iOS volume 0.55, so DSD256 its legacy ceiling;
		// DSD512, never attempted, its carrier refused in the PCM sweep, 768 kHz
		// negotiated; 768 kHz at 32 bits, the maker's figures too; no volume
		// control of its own, the iOS slider changing its level, so host-synced;
		// in that first run every time null; and the maker's DSD512, which
		// names no transport. A second submission (B1460), of 2026-12-17 (app
		// 2.3 (18), iOS 27.3, another unit, the same 31-byte port name on
		// Headphones), heard DSD64, DSD128 and DSD256 again and made no DSD512
		// attempt; it clicked entering PCM 44.1 kHz from DSD64 at 150 ms and
		// was clean at 250 ms, and was clean from PCM 44.1 to 96 kHz at 150 ms:
		// the two share one wait, so PCM entry takes the longer, 250 ms, above
		// its 150 ms fallback. Its DSD settle was clean at 400 ms, its default,
		// and clicked at 150, 250, 700 and 1000 ms, so it stays null. Its DSD
		// attempts ran at iOS volume 0.95 and 0.90000004, none below 0.9, so
		// its volume draft was unknown and the first run's host-synced stands.
		ID: "questyle.m12i", Name: "Questyle M12i", Maker: "Questyle", LegacyPatterns: []string{"M12i"},
		LegacyCeiling: "dsd256", PCM: dacprofile.IOSPCM{MaxRateHz: 768000, BitDepth: 32}, VolumeTopology: "hostSyncedDACGain",
		Timing:   dacprofile.IOSTiming{PCMEntryResyncMs: ptr(250)},
		NameKeys: nameKeys{PortNames: []string{"M12i Mobile Headphone Amplifier"}, Tokens: []string{"M12i"}, ExcludedTokens: []string{}, Scope: "model"},
		Evidence: evidence{
			Heard: []heard{
				{Rate: "dsd64", Source: source{Kind: "submission", Date: ptr("2026-12-08")}},
				{Rate: "dsd128", Source: source{Kind: "submission", Date: ptr("2026-12-08")}},
				{Rate: "dsd256", Source: source{Kind: "submission", Date: ptr("2026-12-08")}},
			},
			Failed: []failed{
				{Rate: "dsd512", Failure: "carrierRefused", Source: source{Kind: "submission", Date: ptr("2026-12-08")}},
			},
			Statement: statement{Case: "dsdWithoutDoPStatement", UpTo: ptr("dsd512"), Source: &source{Kind: "maker", Date: ptr("2026-12-09")}},
		},
	}, {
		// The FiiO Q1 Mark II (B1340), from its wizard submission of 2026-12-10
		// (app 2.3 (18), iOS 27.2.1, its port classed as Headphones) by the iOS
		// procedure's rules, and FiiO's Q1 Mark II page read 2026-12-11: DSD64
		// and DSD128 heard, 3 of 3 attempts at each at the lock proxy at iOS
		// volume 0.5, each carrier negotiated exactly; DSD256 refused on every
		// attempt, its 705.6 kHz carrier not negotiated; DSD512, never attempted,
		// its 1411.2 kHz carrier asked in the PCM sweep and 384 kHz negotiated,
		// refused; so DSD128 its legacy ceiling; every PCM rate from 44.1 to
		// 384 kHz negotiated exactly, so 384 kHz, at 32 bits, the submitter's
		// figure and FiiO's for USB (its Q1 Mark II page, read 2026-12-11:
		// decoding audio formats up to 384kHz/32 bit PCM); a volume control of
		// its own that the iOS slider does not move, and DoP held below iOS
		// maximum with the tone heard, so the volume unknown; every time null,
		// each clean at or within its iOS default; FiiO's DSD256 (DSD Support:
		// DSD64/128/256), a figure that names no transport; and its port name,
		// FiiO Q1 with one trailing space, whose legacy pattern or token, each
		// taken from it trimmed, a longer name opening with FiiO Q1 would hold,
		// so neither: strict-only.
		ID: "fiio.q1markii", Name: "FiiO Q1 Mark II", Maker: "FiiO", LegacyPatterns: []string{},
		LegacyCeiling: "dsd128", PCM: dacprofile.IOSPCM{MaxRateHz: 384000, BitDepth: 32}, VolumeTopology: "unknown",
		NameKeys: nameKeys{PortNames: []string{"FiiO Q1 "}, Tokens: []string{}, ExcludedTokens: []string{}, Scope: "model"},
		Evidence: evidence{
			Heard: []heard{
				{Rate: "dsd64", Source: source{Kind: "submission", Date: ptr("2026-12-10")}},
				{Rate: "dsd128", Source: source{Kind: "submission", Date: ptr("2026-12-10")}},
			},
			Failed: []failed{
				{Rate: "dsd256", Failure: "carrierRefused", Source: source{Kind: "submission", Date: ptr("2026-12-10")}},
				{Rate: "dsd512", Failure: "carrierRefused", Source: source{Kind: "submission", Date: ptr("2026-12-10")}},
			},
			Statement: statement{Case: "dsdWithoutDoPStatement", UpTo: ptr("dsd256"), Source: &source{Kind: "maker", Date: ptr("2026-12-11")}},
		},
	}, {
		// The Questyle M15i (B1420), from its wizard submission of 2026-12-13
		// (app 2.3 (18), iOS 27.2.1, its port classed as USBAudio) by the iOS
		// procedure's rules, and Questyle's M15i product page read 2026-12-14:
		// DSD64, DSD128 and DSD256 heard, the lock proxy on 3 of 3 attempts at
		// each at iOS volume 0.55, so DSD256 its legacy ceiling; DSD512, never
		// attempted, its carrier refused in the PCM sweep, 768 kHz negotiated;
		// 768 kHz at 32 bits, the maker's figures too; no volume control of its
		// own, the iOS slider changing its level; every time null; and the
		// maker's DSD512, which names no transport. Its volume is unknown
		// (B1420V): one unit's run cannot settle that iOS gain behaves the same
		// on every unit and route, and the M15C, whose volume behaviour is
		// unknown, may report its certification title, M15i Mobile Headphone
		// Amplifier with DAC, which the token M15i reaches.
		ID: "questyle.m15i", Name: "Questyle M15i", Maker: "Questyle", LegacyPatterns: []string{"M15i"},
		LegacyCeiling: "dsd256", PCM: dacprofile.IOSPCM{MaxRateHz: 768000, BitDepth: 32}, VolumeTopology: "unknown",
		NameKeys: nameKeys{PortNames: []string{"M15i Mobile Headphone Amplifier"}, Tokens: []string{"M15i"}, ExcludedTokens: []string{}, Scope: "model"},
		Evidence: evidence{
			Heard: []heard{
				{Rate: "dsd64", Source: source{Kind: "submission", Date: ptr("2026-12-13")}},
				{Rate: "dsd128", Source: source{Kind: "submission", Date: ptr("2026-12-13")}},
				{Rate: "dsd256", Source: source{Kind: "submission", Date: ptr("2026-12-13")}},
			},
			Failed: []failed{
				{Rate: "dsd512", Failure: "carrierRefused", Source: source{Kind: "submission", Date: ptr("2026-12-13")}},
			},
			Statement: statement{Case: "dsdWithoutDoPStatement", UpTo: ptr("dsd512"), Source: &source{Kind: "maker", Date: ptr("2026-12-14")}},
		},
	}, {
		// The iBasso DC07 Ultra (B1777), from its wizard submission of
		// 2026-12-25 (app 2.3 (18), iOS 27.3, its port classed as USBAudio) by
		// the iOS procedure's rules, and iBasso's product page read 2026-12-26:
		// DSD64, DSD128 and DSD256 heard, each carrier exact and at the lock
		// proxy on 3 of 3 attempts at iOS volume 1.0, so DSD256 its legacy
		// ceiling; DSD512, never attempted, its carrier refused in the PCM
		// sweep, 768 kHz negotiated; 768 kHz at 32 bits, the maker's figures
		// too; a volume control of its own that the iOS slider does not move,
		// and no attempt below iOS maximum, so the DAC owns its gain; every
		// time null; and the maker's native DSD512, which names no DoP.
		ID: "ibasso.dc07ultra", Name: "iBasso DC07 Ultra", Maker: "iBasso", LegacyPatterns: []string{"iBasso DC07 Ultra"},
		LegacyCeiling: "dsd256", PCM: dacprofile.IOSPCM{MaxRateHz: 768000, BitDepth: 32}, VolumeTopology: "dacOwnsGain",
		NameKeys: nameKeys{PortNames: []string{"iBasso DC07 Ultra"}, Tokens: []string{"iBasso DC07 Ultra"}, ExcludedTokens: []string{}, Scope: "model"},
		Evidence: evidence{
			Heard: []heard{
				{Rate: "dsd64", Source: source{Kind: "submission", Date: ptr("2026-12-25")}},
				{Rate: "dsd128", Source: source{Kind: "submission", Date: ptr("2026-12-25")}},
				{Rate: "dsd256", Source: source{Kind: "submission", Date: ptr("2026-12-25")}},
			},
			Failed: []failed{
				{Rate: "dsd512", Failure: "carrierRefused", Source: source{Kind: "submission", Date: ptr("2026-12-25")}},
			},
			Statement: statement{Case: "dsdWithoutDoPStatement", UpTo: ptr("dsd512"), Source: &source{Kind: "maker", Date: ptr("2026-12-26")}},
		},
	}, {
		// The Snowsky Melody (B1786), from its wizard submission of 2026-12-26
		// (app 2.3 (18), iOS 26.6.2, its port classed as Headphones) by the iOS
		// procedure's rules, and FiiO's Melody parameters page read that day:
		// DSD64 heard, 3 of 3 attempts at the lock proxy at iOS volume 0.5, so
		// its legacy ceiling; DSD128 heard as silence, the proxy on all three
		// attempts at that volume; DSD256 refused on every attempt; DSD512,
		// never attempted, its 1411.2 kHz carrier asked in the PCM sweep and
		// 384 kHz negotiated, refused; so 384 kHz, at 32 bits by the page; a
		// volume control of its own that the iOS slider moves, DoP held below
		// iOS maximum with the tone heard, so host-synced; a cold DSD64 start
		// that clicked at +0 ms and was clean at +300 ms, so 300 ms, and every
		// other time null, the DSD settle, PCM entry and rate-change ladders
		// after DSD128 all silent until a replug, which settles none of them;
		// and the page's DSD64/128/256, a figure that names no transport.
		ID: "snowsky.melody", Name: "Snowsky Melody", Maker: "Snowsky", LegacyPatterns: []string{"SNOWSKY Melody"},
		LegacyCeiling: "dsd64", PCM: dacprofile.IOSPCM{MaxRateHz: 384000, BitDepth: 32}, VolumeTopology: "hostSyncedDACGain",
		Timing:   dacprofile.IOSTiming{ColdStartExtraMs: ptr(300)},
		NameKeys: nameKeys{PortNames: []string{"SNOWSKY Melody"}, Tokens: []string{"SNOWSKY Melody"}, ExcludedTokens: []string{}, Scope: "model"},
		Evidence: evidence{
			Heard: []heard{
				{Rate: "dsd64", Source: source{Kind: "submission", Date: ptr("2026-12-26")}},
			},
			Failed: []failed{
				{Rate: "dsd128", Failure: "heardSilence", Source: source{Kind: "submission", Date: ptr("2026-12-26")}},
				{Rate: "dsd256", Failure: "carrierRefused", Source: source{Kind: "submission", Date: ptr("2026-12-26")}},
				{Rate: "dsd512", Failure: "carrierRefused", Source: source{Kind: "submission", Date: ptr("2026-12-26")}},
			},
			Statement: statement{Case: "dsdWithoutDoPStatement", UpTo: ptr("dsd256"), Source: &source{Kind: "maker", Date: ptr("2026-12-26")}},
		},
	}, {
		// The FiiO K13 R2R (B2035), from its wizard submission of 2026-12-31
		// (app 2.3 (18), iOS 27.3.1, its port classed as Headphones) by the iOS
		// procedure's rules, and FiiO's K13 R2R pages read that day: DSD64,
		// DSD128 and DSD256 heard, 3 of 3 attempts at each at the lock proxy at
		// iOS volume 0.5, so DSD256 its legacy ceiling; DSD512, never attempted,
		// its 1411.2 kHz carrier asked in the PCM sweep and 768 kHz negotiated,
		// refused; so 768 kHz, measured, where the parameters page gives USB
		// 384 kHz, at 32 bits by that page, the submitter's 24 giving way to it;
		// a volume control of its own, no answer on the iOS slider and FiiO's
		// word that it moves nothing, against DoP held below iOS maximum, so the
		// volume unknown; every time null, each ladder clean at its shortest
		// wait; and FiiO's DoP to DSD256, given for a Mac.
		ID: "fiio.k13r2r", Name: "FiiO K13 R2R", Maker: "FiiO", LegacyPatterns: []string{"FIIO K13 R2R"},
		LegacyCeiling: "dsd256", PCM: dacprofile.IOSPCM{MaxRateHz: 768000, BitDepth: 32}, VolumeTopology: "unknown",
		NameKeys: nameKeys{PortNames: []string{"FIIO K13 R2R "}, Tokens: []string{"FIIO K13 R2R"}, ExcludedTokens: []string{}, Scope: "model"},
		Evidence: evidence{
			Heard: []heard{
				{Rate: "dsd64", Source: source{Kind: "submission", Date: ptr("2026-12-31")}},
				{Rate: "dsd128", Source: source{Kind: "submission", Date: ptr("2026-12-31")}},
				{Rate: "dsd256", Source: source{Kind: "submission", Date: ptr("2026-12-31")}},
			},
			Failed: []failed{
				{Rate: "dsd512", Failure: "carrierRefused", Source: source{Kind: "submission", Date: ptr("2026-12-31")}},
			},
			Statement: statement{Case: "dop", UpTo: ptr("dsd256"), Source: &source{Kind: "maker", Date: ptr("2026-12-31")}},
		},
	}},
	// The name iOS reported for each added row's port, verbatim, with a
	// trailing space and in two other cases: the ZH3's, and the Magic-ARC's;
	// then the AD1's, verbatim and with a trailing space, which the strict
	// matcher, trimming a name and keeping its case, answers with its row
	// and the live matcher, which the row gives no pattern, with none, the
	// disagreement its strict-only declaration permits; in three other cases;
	// and its siblings' names, which neither matcher answers with a row; then
	// the BTR17's, verbatim with its one trailing space and trimmed, each its
	// row's exact match, and in two other cases, each its row's by the token;
	// the BTR15's the same way; the MD3's as the ZH3's are, verbatim, its one
	// name observed, and with a trailing space, each its row's exact match,
	// and in two other cases, each its row's by the token; and the Macaron's
	// as the MD3's are, then its row's name, which holds its token, and the
	// M12i's as the Macaron's are; then the name the HiBy FC4's port reported,
	// its row withheld until its iOS consent design lands (B1321SB), verbatim,
	// with a trailing space and in three other cases, each no row's to either
	// matcher, so neither gives that DAC another row; and the Q1 Mark II's as
	// the AD1's are: verbatim, with its one trailing space, and trimmed, each
	// its row's exact match to the strict matcher and no row's to the live
	// matcher, the disagreement its strict-only declaration permits; then in
	// three other cases and as its row's name, which holds it and goes on,
	// each no row's to either matcher; the M15i's as the M12i's are; and the
	// DC07 Ultra's and the Melody's as the MD3's are; and the K13 R2R's as the
	// BTR17's are, verbatim with its one trailing space and trimmed, then in
	// lower case and as its row's name.
	names: slices.Concat([]corpusName{
		{Name: "Fosi Audio ZH3", Live: ptr("fosiaudio.zh3"), Strict: known("fosiaudio.zh3", "exact")},
		{Name: "Fosi Audio ZH3 ", Live: ptr("fosiaudio.zh3"), Strict: known("fosiaudio.zh3", "exact")},
		{Name: "fosi audio zh3", Live: ptr("fosiaudio.zh3"), Strict: known("fosiaudio.zh3", "token")},
		{Name: "FOSI AUDIO ZH3", Live: ptr("fosiaudio.zh3"), Strict: known("fosiaudio.zh3", "token")},
		{Name: "Ikko Magic-Arc", Live: ptr("ikko.magicarc"), Strict: known("ikko.magicarc", "exact")},
		{Name: "Ikko Magic-Arc ", Live: ptr("ikko.magicarc"), Strict: known("ikko.magicarc", "exact")},
		{Name: "ikko magic-arc", Live: ptr("ikko.magicarc"), Strict: known("ikko.magicarc", "token")},
		{Name: "IKKO MAGIC-ARC", Live: ptr("ikko.magicarc"), Strict: known("ikko.magicarc", "token")},
		{Name: "AD1", Strict: known("kiwiears.ad1", "exact"), Exception: true},
		{Name: "AD1 ", Strict: known("kiwiears.ad1", "exact"), Exception: true},
	}, noMatch("ad1", "Ad1", "aD1"), kiwiEarsSiblings, []corpusName{
		{Name: "FIIO BTR17 ", Live: ptr("fiio.btr17"), Strict: known("fiio.btr17", "exact")},
		{Name: "FIIO BTR17", Live: ptr("fiio.btr17"), Strict: known("fiio.btr17", "exact")},
		{Name: "fiio btr17", Live: ptr("fiio.btr17"), Strict: known("fiio.btr17", "token")},
		{Name: "FiiO BTR17", Live: ptr("fiio.btr17"), Strict: known("fiio.btr17", "token")},
		{Name: "FIIO BTR15 ", Live: ptr("fiio.btr15"), Strict: known("fiio.btr15", "exact")},
		{Name: "FIIO BTR15", Live: ptr("fiio.btr15"), Strict: known("fiio.btr15", "exact")},
		{Name: "fiio btr15", Live: ptr("fiio.btr15"), Strict: known("fiio.btr15", "token")},
		{Name: "FiiO BTR15", Live: ptr("fiio.btr15"), Strict: known("fiio.btr15", "token")},
		{Name: "Fosi Audio MD3", Live: ptr("fosiaudio.md3"), Strict: known("fosiaudio.md3", "exact")},
		{Name: "Fosi Audio MD3 ", Live: ptr("fosiaudio.md3"), Strict: known("fosiaudio.md3", "exact")},
		{Name: "fosi audio md3", Live: ptr("fosiaudio.md3"), Strict: known("fosiaudio.md3", "token")},
		{Name: "FOSI AUDIO MD3", Live: ptr("fosiaudio.md3"), Strict: known("fosiaudio.md3", "token")},
		{Name: "Macaron", Live: ptr("ibasso.jrmacaron"), Strict: known("ibasso.jrmacaron", "exact")},
		{Name: "Macaron ", Live: ptr("ibasso.jrmacaron"), Strict: known("ibasso.jrmacaron", "exact")},
		{Name: "macaron", Live: ptr("ibasso.jrmacaron"), Strict: known("ibasso.jrmacaron", "token")},
		{Name: "MACARON", Live: ptr("ibasso.jrmacaron"), Strict: known("ibasso.jrmacaron", "token")},
		{Name: "iBasso Jr. Macaron", Live: ptr("ibasso.jrmacaron"), Strict: known("ibasso.jrmacaron", "token")},
		{Name: "M12i Mobile Headphone Amplifier", Live: ptr("questyle.m12i"), Strict: known("questyle.m12i", "exact")},
		{Name: "M12i Mobile Headphone Amplifier ", Live: ptr("questyle.m12i"), Strict: known("questyle.m12i", "exact")},
		{Name: "m12i mobile headphone amplifier", Live: ptr("questyle.m12i"), Strict: known("questyle.m12i", "token")},
		{Name: "M12I MOBILE HEADPHONE AMPLIFIER", Live: ptr("questyle.m12i"), Strict: known("questyle.m12i", "token")},
		{Name: "Questyle M12i", Live: ptr("questyle.m12i"), Strict: known("questyle.m12i", "token")},
	}, noMatch("HiBy FC4", "HiBy FC4 ", "hiby fc4", "HIBY FC4", "Hiby FC4"), []corpusName{
		{Name: "FiiO Q1 ", Strict: known("fiio.q1markii", "exact"), Exception: true},
		{Name: "FiiO Q1", Strict: known("fiio.q1markii", "exact"), Exception: true},
	}, noMatch("fiio q1", "FIIO Q1", "Fiio Q1", "FiiO Q1 Mark II"), []corpusName{
		{Name: "M15i Mobile Headphone Amplifier", Live: ptr("questyle.m15i"), Strict: known("questyle.m15i", "exact")},
		{Name: "M15i Mobile Headphone Amplifier ", Live: ptr("questyle.m15i"), Strict: known("questyle.m15i", "exact")},
		{Name: "m15i mobile headphone amplifier", Live: ptr("questyle.m15i"), Strict: known("questyle.m15i", "token")},
		{Name: "M15I MOBILE HEADPHONE AMPLIFIER", Live: ptr("questyle.m15i"), Strict: known("questyle.m15i", "token")},
		{Name: "Questyle M15i", Live: ptr("questyle.m15i"), Strict: known("questyle.m15i", "token")},
		{Name: "iBasso DC07 Ultra", Live: ptr("ibasso.dc07ultra"), Strict: known("ibasso.dc07ultra", "exact")},
		{Name: "iBasso DC07 Ultra ", Live: ptr("ibasso.dc07ultra"), Strict: known("ibasso.dc07ultra", "exact")},
		{Name: "ibasso dc07 ultra", Live: ptr("ibasso.dc07ultra"), Strict: known("ibasso.dc07ultra", "token")},
		{Name: "IBASSO DC07 ULTRA", Live: ptr("ibasso.dc07ultra"), Strict: known("ibasso.dc07ultra", "token")},
		{Name: "SNOWSKY Melody", Live: ptr("snowsky.melody"), Strict: known("snowsky.melody", "exact")},
		{Name: "SNOWSKY Melody ", Live: ptr("snowsky.melody"), Strict: known("snowsky.melody", "exact")},
		{Name: "snowsky melody", Live: ptr("snowsky.melody"), Strict: known("snowsky.melody", "token")},
		{Name: "SNOWSKY MELODY", Live: ptr("snowsky.melody"), Strict: known("snowsky.melody", "token")},
		{Name: "FIIO K13 R2R ", Live: ptr("fiio.k13r2r"), Strict: known("fiio.k13r2r", "exact")},
		{Name: "FIIO K13 R2R", Live: ptr("fiio.k13r2r"), Strict: known("fiio.k13r2r", "exact")},
		{Name: "fiio k13 r2r", Live: ptr("fiio.k13r2r"), Strict: known("fiio.k13r2r", "token")},
		{Name: "FiiO K13 R2R", Live: ptr("fiio.k13r2r"), Strict: known("fiio.k13r2r", "token")},
	}),
	// Fosi Audio's products that take USB audio from a host, as its store
	// listed them on 2026-11-19, each named as the ZH3 names itself, but the
	// MD3, which left them when its row came (B1179); then iKKO's, as its
	// store listed them on 2026-11-20 and, for the ITM line's earlier two, as
	// it listed them before, each named as the Magic-ARC names itself; then
	// Kiwi Ears' (kiwiEarsSiblings); then FiiO's (fiioBTRSiblings); then the
	// iBasso Jr. Macchiato's (B1197), inferred and unobserved: the product
	// string its firmware carries beside iBasso, as the Macaron's port
	// reported its own, no unit of it seen; then Chord's and Mytek's earlier
	// models (chordEarlierSiblings, mytekEarlierSiblings, B1272); then
	// Questyle's M12, the model the M12i followed (B1301); then HiBy's FC1,
	// the FC4's earlier model, as a public Linux hardware listing named it,
	// read on 2026-12-10 (B1321), and HiBy's FC4 with Display, a separate
	// product, named as HiBy names the product, its iOS name not seen
	// (B1448), both kept while the FC4's row is withheld (B1321SB); then
	// Questyle's M15 and M15C, as a published review and the M15C's manual
	// name them for selecting each on a computer, neither name seen reported
	// on iOS (B1420); then iBasso's older dongles' series name in the two
	// spellings public hardware probes show, and its DC07 Pro, as a comment in
	// the Linux kernel names it, its iOS name unverified (B1777); then
	// Snowsky's Tiny B, as a public USB product table names it, read on
	// 2026-12-26, its iOS name not seen (B1786); then FiiO's K13, K11 R2R and
	// K17 R2R, each named as the K13 R2R names itself, no iOS name seen (B2035).
	// No row may reach one, by either matcher.
	siblings: slices.Concat(
		noMatch("Fosi Audio ZD3", "Fosi Audio K7", "Fosi Audio DS1", "Fosi Audio DS2", "Fosi Audio SK02",
			"Fosi Audio GR40", "Fosi Audio ZH1", "Fosi Audio Q6", "Fosi Audio DS3", "Fosi Audio K5 Pro",
			"Fosi Audio Q4", "Fosi Audio C1", "Fosi Audio C3", "Fosi Audio MC331", "Fosi Audio MC351"),
		noMatch("Ikko Zerda ITM01", "Ikko Zerda ITM02", "Ikko Milestone ITM07", "Ikko Heimdallr ITB03", "Ikko ITX05",
			"Ikko Zerda ITM03", "Ikko Music Patch ITM05"),
		kiwiEarsSiblings,
		fiioBTRSiblings,
		noMatch("Macchiato"),
		chordEarlierSiblings,
		mytekEarlierSiblings,
		noMatch("M12"),
		noMatch("HiBy FC1"),
		noMatch("HiBy FC4 with Display"),
		noMatch("M15"),
		noMatch("Questyle M15C"),
		noMatch("iBasso-DC-Series"),
		noMatch("IBASSO-DC-Series"),
		noMatch("iBasso DC07 Pro"),
		noMatch("SNOWSKY TINY B"),
		noMatch("FIIO K13", "FIIO K11 R2R", "FIIO K17 R2R"),
	),
	strictOnly: []strictOnly{
		{"kiwiears.ad1", "a port name too short for a legacy pattern that leaves its sibling out"},
		{"fiio.q1markii", "a port name too short for a legacy pattern or a token that leaves out a longer name opening with it"},
	},
}

// kiwiEarsSiblings are Kiwi Ears' other products that take USB audio from a
// host (B976), read on 2026-11-21, each named as the AD1 names itself: as
// Kiwi Ears' equalizer app names the units it programs (the AD1 there is
// "KT-0211L AD1", the name its port reported after the chip's), and by its
// model alone where the app lists none, the original Allegro by its model as
// archived. No row may reach one, by either matcher.
var kiwiEarsSiblings = noMatch("AD1 Pro", "Allegro", "Allegro Mini", "Allegro Nano", "Allegro Pro", "Allegro BAL",
	"Kiwi Ears Coda", "Kiwi Ears Stardust", "B-Media Chorus", "Belle", "S-link", "S-Link-Typec-0.78-Mic")

// fiioBTRSiblings are FiiO's other BTR models that take USB audio from a host
// and have no row of their own (B1116): the BTR25, BTR13, BTR7 and BTR3K, as
// fiio.com listed its BTR line on 2026-12-03 (the BTR11's USB port charges it
// alone), and the BTR5, a model FiiO no longer lists, each named as the BTR17
// and the BTR15 name themselves, FiiO's name and the model's. None of these
// names has been seen reported: each is inferred from that naming. The BTR15,
// the one whose name a public Linux hardware probe had shown, left them when
// its row came (B1143). No row may reach one, by either matcher.
var fiioBTRSiblings = noMatch("FIIO BTR25", "FIIO BTR13", "FIIO BTR7", "FIIO BTR5", "FIIO BTR3K")

// chordEarlierSiblings are Chord's earlier models that take USB audio from a
// host and have no row of their own (B1272): the Hugo, Hugo TT, Mojo, 2Qute,
// QuteEX and QuteHD, as chordelectronics.co.uk listed its Legacy range on
// 2026-12-09, and the DAVE, which it still lists, each named in the shape of
// the baseline's Mytek siblings, the maker's name and the model's. The QuteEX
// and the QuteHD are named again as their pages' titles spell them, Chord
// Qute EX and Chord Qute HD (B1293: B1272's reading of 2026-12-09, its record).
// None of these names has been seen reported: each spelling is inferred from
// that naming. No row may reach one, by either matcher.
var chordEarlierSiblings = noMatch("Chord Hugo", "Chord Hugo TT", "Chord Mojo", "Chord 2Qute", "Chord QuteEX", "Chord QuteHD", "Chord DAVE", "Chord Qute EX", "Chord Qute HD")

// mytekEarlierSiblings are Mytek's earlier DACs that take USB audio from a
// host and have no row of their own (B1272): the Liberty DAC, the Manhattan
// DAC and the Stereo192-DSD DAC, as archived pages of mytekdigital.com named
// them, read on 2026-12-09, each named in the shape of the baseline's four
// Mytek siblings, Mytek's name and the model's. The Stereo192-DSD DAC is named
// again as the maker's live legacy page writes it, Mytek STEREO192 DSD DAC
// (B1293: B1272's reading of 2026-12-09, its record). None of these names has
// been seen reported: each spelling is inferred from that naming. No row may
// reach one, by either matcher.
var mytekEarlierSiblings = noMatch("Mytek Liberty DAC", "Mytek Manhattan DAC", "Mytek Stereo192-DSD DAC", "Mytek STEREO192 DSD DAC")

// ptr is a pointer to v.
func ptr[T any](v T) *T { return &v }

// known is the strict matcher's answer naming the model row id, by tier.
func known(id, tier string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"known":{"id":%q,"scope":"model","tier":%q}}`, id, tier))
}

// noMatch are names neither matcher gives a row.
func noMatch(names ...string) []corpusName {
	var cs []corpusName
	for _, n := range names {
		cs = append(cs, corpusName{Name: n, Strict: json.RawMessage(`{"unknown":"noMatch"}`)})
	}
	return cs
}

// asMap is v encoded and decoded again, as a row of the export decodes.
func asMap(v any) map[string]any {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		panic(err)
	}
	return m
}

// parity is every way an export and the catalog's known siblings differ from
// the baseline and the declarations past it (add), a sentence each: the
// generic names; the known siblings, the baseline's in its order and then
// the declared ones; the rows, the baseline's at their places and field by
// field, the legacy patterns, the tokens and the excluded tokens compared
// after iOS's fold and the times in whole milliseconds, then each declared
// row field by field as declared, and no row past them; for every name of the
// baseline's corpus and known siblings and of the declarations, the live
// matcher's first hit over the export's legacy patterns and the strict
// matcher's answer over its keys, both over the whole export, the rows added
// past the baseline included, so a regression they bring is seen; for names
// two rows' patterns hold, the first hit the baseline's rows give; and the
// names the two matchers answer apart, exactly the four corpus names iOS PR 1
// declares and the exact port names of the rows declared strict-only: an
// added row's names answer the same through both matchers (namesApart asks
// both to name its row), but for a strict-only row's, which the live matcher
// gives no row (B976), so a declared name the two answer apart is refused
// unless it is one of those port names, declared with its Exception set, its
// live answer no row and its strict answer that row's exact match, and a
// declared name whose Exception is set is refused unless the declarations
// permit it and the two do answer it apart.
func parity(base baseline, add declared, exported []byte, siblings []string) []string {
	var problems []string
	say := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	var x export
	var rows struct{ Rows []map[string]any }
	if err := errors.Join(json.Unmarshal(exported, &x), json.Unmarshal(exported, &rows)); err != nil {
		return []string{err.Error()}
	}
	if !slices.Equal(x.GenericNames, base.GenericNames) {
		say("the generic names are %q, the baseline's %q", x.GenericNames, base.GenericNames)
	}
	var want []string
	for _, c := range append(slices.Clone(base.KnownSiblings), add.siblings...) {
		want = append(want, c.Name)
	}
	if !slices.Equal(siblings, want) {
		say("the catalog's known siblings are %q, the baseline's and then the declared ones %q", siblings, want)
	}
	if len(rows.Rows) != len(base.Rows)+len(add.rows) {
		say("the export has %d rows, the baseline %d and the declarations %d", len(rows.Rows), len(base.Rows), len(add.rows))
		return problems
	}
	var ids, baseIDs []string
	var patterns, basePatterns [][]string
	for _, r := range x.Rows {
		ids, patterns = append(ids, r.ID), append(patterns, r.LegacyPatterns)
	}
	for i, w := range base.Rows {
		g := rows.Rows[i]
		baseIDs = append(baseIDs, w["id"].(string))
		var ps []string
		for _, p := range w["legacyPatterns"].([]any) {
			ps = append(ps, p.(string))
		}
		basePatterns = append(basePatterns, ps)
		g["order"] = float64(i + 1)
		g["legacyPatterns"] = foldAll(g["legacyPatterns"])
		keys := g["nameKeys"].(map[string]any)
		keys["tokens"], keys["excludedTokens"] = foldAll(keys["tokens"]), foldAll(keys["excludedTokens"])
		g["evidence"].(map[string]any)["hiddenMode"] = g["hiddenMode"]
		for _, f := range slices.Sorted(maps.Keys(w)) {
			if !reflect.DeepEqual(g[f], w[f]) {
				say("row %d (%v), %s: the export's %v, the baseline's %v", i+1, w["id"], f, g[f], w[f])
			}
		}
		if len(g) != len(w) {
			say("row %d (%v): the export holds %d fields, the baseline %d", i+1, w["id"], len(g), len(w))
		}
	}
	for j, d := range add.rows {
		i := len(base.Rows) + j
		g, w := rows.Rows[i], asMap(d)
		for _, f := range slices.Sorted(maps.Keys(w)) {
			if !reflect.DeepEqual(g[f], w[f]) {
				say("row %d (%s), %s: the export's %v, the declaration's %v", i+1, d.ID, f, g[f], w[f])
			}
		}
		if len(g) != len(w) {
			say("row %d (%s): the export holds %d fields, the declaration %d", i+1, d.ID, len(g), len(w))
		}
	}
	replay := func(whose string, cs []corpusName) {
		for _, c := range cs {
			if got := firstHit(c.Name, ids, patterns); got != c.live() {
				say("%q: the export's first hit is %q, %s live answer %q", c.Name, got, whose, c.live())
			}
			if got := strictMatch(c.Name, x); !jsonEqual(got, c.Strict) {
				say("%q: the strict matcher over the export's keys answers %s, %s strict answer %s", c.Name, got, whose, c.Strict)
			}
		}
	}
	replay("the baseline's", append(slices.Clone(base.ParityCorpus), base.KnownSiblings...))
	replay("its declared", append(slices.Clone(add.names), add.siblings...))
	for _, name := range []string{"iFi (by AMR) iFi USB Audio SE", "Hugo 2 Mojo 2 Qutest"} {
		if got, want := firstHit(name, ids, patterns), firstHit(name, baseIDs, basePatterns); got != want {
			say("%q, a name two rows' patterns hold: the export's first hit is %q, the baseline's rows' %q", name, got, want)
		}
	}
	var apart []string
	for _, c := range append(slices.Clone(base.ParityCorpus), add.names...) {
		differ := strictKnown(strictMatch(c.Name, x)) != c.live()
		if differ != c.Exception {
			say("%q: the strict and live answers differ %v, and its declaration says they differ %v", c.Name, differ, c.Exception)
		}
		if differ && !slices.Contains(apart, fold(c.Name)) {
			apart = append(apart, fold(c.Name))
		}
	}
	permitted := []string{"brooklyn", "brooklyn dac", "ka3", "topping e30"}
	for _, c := range add.names {
		if !c.Exception {
			continue
		}
		if why := add.unpermitted(c); why != "" {
			say("%q: its declaration says the strict and live answers differ, which only a strict-only row's exact port name may, and %s", c.Name, why)
		} else if !slices.Contains(permitted, fold(c.Name)) {
			permitted = append(permitted, fold(c.Name))
		}
	}
	slices.Sort(apart)
	slices.Sort(permitted)
	if !slices.Equal(apart, permitted) {
		say("the names the strict and live matchers answer apart are %q, the four corpus names iOS PR 1 declares and the strict-only rows' exact port names %q", apart, permitted)
	}
	return problems
}

// iosLineProblems is every ios line of ps that names its source otherwise than
// the baseline says, a sentence each: a row the baseline holds names its own
// registry row ("ios: DACProfile.swift <id> at iOS <commit>"), and a row added
// past it the dated wizard submission it came from ("ios: wizard submission
// <date>"), never an iOS commit, which holds no such row. The lint takes
// either form on any row, having no baseline, so this boundary is held here
// alone (B944).
func iosLineProblems(base baseline, ps []dacprofile.Profile) []string {
	inBase := map[string]bool{}
	for _, w := range base.Rows {
		inBase[w["id"].(string)] = true
	}
	var problems []string
	for _, p := range ps {
		for _, line := range p.Provenance {
			text, ok := strings.CutPrefix(line, "ios: ")
			if !ok {
				continue
			}
			if cites := strings.HasPrefix(text, "DACProfile.swift "); cites != inBase[p.ID] {
				problems = append(problems, fmt.Sprintf("%s: its ios line is %q, and the baseline holds the row %v: a row of the baseline names its own registry row, a row added past it its submission", p.ID, line, inBase[p.ID]))
			}
		}
	}
	return problems
}

// TestTheExportMatchesTheIOSBaseline: the baseline is the dispatch's, by its
// SHA-256; the export and the catalog's known siblings are the baseline's and
// then the declared additions', every check parity makes; and every ios line
// of the catalog names the source the baseline says (iosLineProblems).
func TestTheExportMatchesTheIOSBaseline(t *testing.T) {
	base := readBaseline(t)
	db, err := dacprofile.Default()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range parity(base, additions, fresh(t), db.IOSKnownSiblings) {
		t.Error(p)
	}
	for _, p := range iosLineProblems(base, db.Profiles) {
		t.Error(p)
	}
}

// TestTheBaselineDecidesWhichIOSLineARowNames: iosLineProblems holds the
// boundary the lint cannot, with no baseline, on catalogs the lint takes: a
// row of the baseline (the FiiO KA17) whose ios line is rewritten as a wizard
// submission, its DoP claim moved to the listening, and the row added past it
// (the ZH3) whose ios line cites its registry row at iOS 3145606a are each
// refused, naming the row; each has a counterpart that differs in the form
// alone and passes, the KA17 citing its own row at that commit and the ZH3
// naming a submission on another day.
func TestTheBaselineDecidesWhichIOSLineARowNames(t *testing.T) {
	base := readBaseline(t)
	ios := func(line string) func(p *dacprofile.Profile) {
		return func(p *dacprofile.Profile) {
			for j, l := range p.Provenance {
				if strings.HasPrefix(l, "ios: ") {
					p.Provenance[j] = line
				}
			}
		}
	}
	for _, tc := range []struct {
		name, id string
		edit     func(p *dacprofile.Profile)
		want     string // the problem's words, or "" for none
	}{
		{"a baseline row naming a submission", "fiio.ka17", func(p *dacprofile.Profile) {
			ios("ios: wizard submission 2026-11-02")(p)
			p.DoP.Source = dacprofile.Source{Kind: dacprofile.SourceListening, Ref: "wizard submission 2026-11-02"}
		}, `fiio.ka17: its ios line is "ios: wizard submission 2026-11-02", and the baseline holds the row true`},
		{"a baseline row citing its own row", "fiio.ka17", ios("ios: DACProfile.swift fiio.ka17 at iOS 3145606a"), ""},
		{"an added row citing the registry", "fosiaudio.zh3", ios("ios: DACProfile.swift fosiaudio.zh3 at iOS 3145606a"),
			`fosiaudio.zh3: its ios line is "ios: DACProfile.swift fosiaudio.zh3 at iOS 3145606a", and the baseline holds the row false`},
		{"an added row naming a submission", "fosiaudio.zh3", ios("ios: wizard submission 2026-11-20"), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := dacprofile.Default()
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(db.Profiles, func(p dacprofile.Profile) bool { return p.ID == tc.id })
			if i < 0 {
				t.Fatalf("the catalog holds no %s row", tc.id)
			}
			tc.edit(&db.Profiles[i])
			if problems := db.Lint(); len(problems) > 0 {
				t.Fatalf("the edited catalog lints as %v, and each case is one the lint takes", problems)
			}
			problems := iosLineProblems(base, db.Profiles)
			switch {
			case tc.want == "" && len(problems) > 0:
				t.Errorf("iosLineProblems says %q, want nothing", problems)
			case tc.want != "" && !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, tc.want) }):
				t.Errorf("iosLineProblems says %q, want a problem saying %q", problems, tc.want)
			}
		})
	}
}

// TestAnAdditionIsHeldToItsDeclaration: past the baseline the parity takes a
// row and a known sibling only as declared, and replays the baseline's corpus
// over the whole export: a fixture row added to the catalog at the next
// order and declared passes, and each of these is refused: the row exported
// and not declared, declared and not exported, exported otherwise than
// declared, or put before the baseline's rows; a legacy pattern of it that
// takes a corpus name the baseline's live matcher gives no row, which a
// replay over the baseline's rows alone would not see; a known sibling the
// catalog lists and no declaration names, and one declared that it does not
// list; and a declared sibling a row reaches.
func TestAnAdditionIsHeldToItsDeclaration(t *testing.T) {
	base := readBaseline(t)
	order := len(base.Rows) + len(additions.rows) + 1
	added := func() dacprofile.Profile {
		return dacprofile.Profile{ID: "fixture.added", Name: "Fixture Added", Match: []dacprofile.Match{}, Caveats: []dacprofile.Caveat{},
			IOS: &dacprofile.IOS{Order: order, Maker: "Fixture", LegacyPatterns: []string{"Fixture Added"}, PortNames: []string{"FIXTURE ADDED"},
				NameTokens: []string{"Fixture Added"}, ExcludedTokens: []string{}, NameScope: "model",
				PCM: dacprofile.IOSPCM{MaxRateHz: 384000, BitDepth: 32}, VolumeTopology: "unknown"},
			Provenance: []string{"ios: wizard submission 2026-11-19"}}
	}
	addedRow := func() row {
		return row{ID: "fixture.added", Name: "Fixture Added", Maker: "Fixture", LegacyPatterns: []string{"Fixture Added"}, LegacyCeiling: "none",
			PCM: dacprofile.IOSPCM{MaxRateHz: 384000, BitDepth: 32}, VolumeTopology: "unknown",
			NameKeys: nameKeys{PortNames: []string{"FIXTURE ADDED"}, Tokens: []string{"Fixture Added"}, ExcludedTokens: []string{}, Scope: "model"},
			Evidence: evidence{Heard: []heard{}, Failed: []failed{}, Statement: statement{Case: "unrecorded"}}}
	}
	lite := corpusName{Name: "Fixture Added Lite", Strict: json.RawMessage(`{"unknown":"noMatch"}`)}
	check := func(mutate func(db *dacprofile.Database, add *declared)) []string {
		t.Helper()
		db, err := dacprofile.Default()
		if err != nil {
			t.Fatal(err)
		}
		db.Profiles = append(db.Profiles, added())
		add := additions.clone()
		add.rows = append(add.rows, addedRow())
		if mutate != nil {
			mutate(db, &add)
		}
		exported, err := build(db)
		if err != nil {
			t.Fatal(err)
		}
		return parity(base, add, exported, db.IOSKnownSiblings)
	}
	if problems := check(nil); len(problems) > 0 {
		t.Fatalf("a fixture row declared past the baseline is refused: %q", problems)
	}
	last := func(db *dacprofile.Database) *dacprofile.Profile { return &db.Profiles[len(db.Profiles)-1] }
	for _, tc := range []struct {
		name   string
		mutate func(db *dacprofile.Database, add *declared)
		words  string
	}{
		{"exported and not declared", func(_ *dacprofile.Database, add *declared) { add.rows = add.rows[:len(add.rows)-1] },
			"the export has"},
		{"declared and not exported", func(db *dacprofile.Database, _ *declared) { db.Profiles = db.Profiles[:len(db.Profiles)-1] },
			"the export has"},
		{"exported otherwise than declared", func(db *dacprofile.Database, _ *declared) { last(db).IOS.PCM.MaxRateHz = 768000 },
			"(fixture.added), pcm: the export's"},
		{"put before the baseline's rows", func(db *dacprofile.Database, _ *declared) {
			for _, p := range db.Profiles {
				if p.IOS != nil {
					p.IOS.Order++
				}
			}
			last(db).IOS.Order = 1
		}, "row 1 (chord.hugo2), id: the export's fixture.added"},
		{"a legacy pattern that takes a corpus name", func(db *dacprofile.Database, add *declared) {
			last(db).IOS.LegacyPatterns = []string{"FIIO KA1"}
			add.rows[len(add.rows)-1].LegacyPatterns = []string{"FIIO KA1"}
		}, `"FIIO KA1": the export's first hit is "fixture.added", the baseline's live answer ""`},
		{"a known sibling no declaration names", func(db *dacprofile.Database, _ *declared) {
			db.IOSKnownSiblings = append(db.IOSKnownSiblings, lite.Name)
		}, "the catalog's known siblings are"},
		{"a declared sibling the catalog does not list", func(_ *dacprofile.Database, add *declared) {
			add.siblings = append(add.siblings, lite)
		}, "the catalog's known siblings are"},
		{"a declared sibling a row reaches", func(db *dacprofile.Database, add *declared) {
			db.IOSKnownSiblings = append(db.IOSKnownSiblings, lite.Name)
			add.siblings = append(add.siblings, lite)
		}, `"Fixture Added Lite": the export's first hit is "fixture.added", its declared live answer ""`},
	} {
		if problems := check(tc.mutate); !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, tc.words) }) {
			t.Errorf("%s: the parity says %q, want a problem saying %q", tc.name, problems, tc.words)
		}
	}
}

// namesApart is every way the rows declared past the baseline (add) and the
// other rows of an export (x) fail to keep their names apart, a sentence each,
// the corpus (the baseline's parity corpus) and add's declared names giving
// the names either matcher answers with a row, as the iOS procedure's step 6
// asks, both ways: no legacy pattern or token of another row, and no generic
// name, lies inside the added row's names (its port names, patterns and
// tokens, and the names its unit reported), and none of its patterns or tokens
// lies inside another row's names (its port names, patterns and tokens, and
// the corpus names either matcher gives it) or a generic name, all folded,
// each said as the kind of key it is; the live matcher's first hit and the
// strict matcher's answer for each of the added row's names is that row, but
// for a row add declares strict-only (B976), whose names the live matcher
// gives no row, and for each of another row's names never is; and every known
// sibling declared with it is reached by no row: by no legacy pattern, which
// the live matcher takes it by and no excluded token rules out, and by
// neither matcher.
func namesApart(corpus []corpusName, add declared, x export) []string {
	var problems []string
	say := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	var ids []string
	var patterns [][]string
	for _, r := range x.Rows {
		ids, patterns = append(ids, r.ID), append(patterns, r.LegacyPatterns)
	}
	namesOf := func(r row) []string {
		names := slices.Concat(r.NameKeys.PortNames, r.LegacyPatterns, r.NameKeys.Tokens)
		for _, c := range slices.Concat(corpus, add.names) {
			if c.live() == r.ID || strictKnown(string(c.Strict)) == r.ID {
				names = append(names, c.Name)
			}
		}
		return names
	}
	inside := func(name, key string) bool { return strings.Contains(fold(strings.TrimSpace(name)), fold(key)) }
	for _, d := range add.rows {
		i := slices.IndexFunc(x.Rows, func(r row) bool { return r.ID == d.ID })
		if i < 0 {
			say("%s is declared past the baseline and not in the export", d.ID)
			continue
		}
		a := x.Rows[i]
		own := namesOf(a)
		for _, n := range own {
			switch got := firstHit(n, ids, patterns); {
			case add.strict(a.ID) && got != "":
				say("%s: its name %q is the live matcher's %q, and the live matcher gives a row declared strict-only none of its names", a.ID, n, got)
			case !add.strict(a.ID) && got != a.ID:
				say("%s: its name %q is the live matcher's %q", a.ID, n, got)
			}
			if got := strictKnown(strictMatch(n, x)); got != a.ID {
				say("%s: its name %q is the strict matcher's %q", a.ID, n, got)
			}
		}
		for _, g := range x.GenericNames {
			for _, n := range own {
				if inside(n, g) {
					say("%s: the generic name %q lies inside its name %q", a.ID, g, n)
				}
			}
			for _, k := range slices.Concat(a.LegacyPatterns, a.NameKeys.Tokens) {
				if inside(g, k) {
					say("%s: its key %q lies inside the generic name %q", a.ID, k, g)
				}
			}
		}
		for _, r := range x.Rows {
			if r.ID == a.ID {
				continue
			}
			for _, way := range [][2]row{{r, a}, {a, r}} {
				from, to := way[0], way[1]
				for _, n := range namesOf(to) {
					for _, k := range from.LegacyPatterns {
						if inside(n, k) {
							say("%s's legacy pattern %q lies inside %s's name %q", from.ID, k, to.ID, n)
						}
					}
					for _, k := range from.NameKeys.Tokens {
						if inside(n, k) {
							say("%s's token %q lies inside %s's name %q", from.ID, k, to.ID, n)
						}
					}
				}
			}
			for _, n := range namesOf(r) {
				if firstHit(n, ids, patterns) == a.ID {
					say("%s's name %q is %s's to the live matcher", r.ID, n, a.ID)
				}
				if strictKnown(strictMatch(n, x)) == a.ID {
					say("%s's name %q is %s's to the strict matcher", r.ID, n, a.ID)
				}
			}
		}
	}
	for _, s := range add.siblings {
		for i, ps := range patterns {
			for _, p := range ps {
				if inside(s.Name, p) {
					say("the sibling %q holds %s's legacy pattern %q, which the live matcher takes it by", s.Name, ids[i], p)
				}
			}
		}
		if got := firstHit(s.Name, ids, patterns); got != "" {
			say("the sibling %q is the live matcher's %q", s.Name, got)
		}
		if got := strictMatch(s.Name, x); !jsonEqual(got, json.RawMessage(`{"unknown":"noMatch"}`)) {
			say("the sibling %q is the strict matcher's %s", s.Name, got)
		}
	}
	return problems
}

// strictOnlyProblems is every way add's strict-only declarations fail to
// hold (B976), a sentence each: a declaration naming no row declared past the
// baseline, naming one twice or giving no reason; a row so declared that its
// declaration or the export gives a legacy pattern, which the live matcher
// would take its names and its siblings' by, that the export does not hold,
// that is declared with no port name, or one of whose declared port names the
// strict matcher over the export does not answer with that row's exact
// match; and a row declared past the baseline that the export gives no legacy
// pattern and no declaration says is strict-only.
func strictOnlyProblems(add declared, x export) []string {
	var problems []string
	say := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	seen := map[string]bool{}
	for _, s := range add.strictOnly {
		if seen[s.id] {
			say("%s is declared strict-only twice", s.id)
		}
		seen[s.id] = true
		if strings.TrimSpace(s.why) == "" {
			say("%s is declared strict-only with no reason", s.id)
		}
		i := slices.IndexFunc(add.rows, func(r row) bool { return r.ID == s.id })
		if i < 0 {
			say("the strict-only declaration %q names no row declared past the baseline", s.id)
			continue
		}
		d := add.rows[i]
		if len(d.LegacyPatterns) > 0 {
			say("%s is declared strict-only, and its declaration gives it the legacy patterns %q", s.id, d.LegacyPatterns)
		}
		if len(d.NameKeys.PortNames) == 0 {
			say("%s is declared strict-only, and its declaration gives it no port name to match exactly", s.id)
		}
		j := slices.IndexFunc(x.Rows, func(r row) bool { return r.ID == s.id })
		if j < 0 {
			say("%s is declared strict-only and not in the export", s.id)
			continue
		}
		if ps := x.Rows[j].LegacyPatterns; len(ps) > 0 {
			say("%s is declared strict-only, and the export gives it the legacy patterns %q", s.id, ps)
		}
		exact := json.RawMessage(fmt.Sprintf(`{"known":{"id":%q,"scope":%q,"tier":"exact"}}`, s.id, d.NameKeys.Scope))
		for _, p := range d.NameKeys.PortNames {
			if got := strictMatch(p, x); !jsonEqual(got, exact) {
				say("%s is declared strict-only, and the strict matcher over the export answers its declared port name %q with %s, not its exact match", s.id, p, got)
			}
		}
	}
	for _, d := range add.rows {
		j := slices.IndexFunc(x.Rows, func(r row) bool { return r.ID == d.ID })
		if j >= 0 && len(x.Rows[j].LegacyPatterns) == 0 && !add.strict(d.ID) {
			say("%s has no legacy pattern, and no declaration says it is strict-only", d.ID)
		}
	}
	return problems
}

// TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames: each row declared past the
// baseline and every other row of the export keep their names apart, both
// ways, every check namesApart makes over the baseline's corpus; and every
// known sibling declared with them is among the catalog's, which its lint
// keeps off every model row.
func TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames(t *testing.T) {
	base := readBaseline(t)
	db, err := dacprofile.Default()
	if err != nil {
		t.Fatal(err)
	}
	var x export
	if err := json.Unmarshal(fresh(t), &x); err != nil {
		t.Fatal(err)
	}
	if len(additions.rows) == 0 {
		t.Fatal("no row is declared past the baseline, so nothing was checked")
	}
	for _, p := range namesApart(base.ParityCorpus, additions, x) {
		t.Error(p)
	}
	for _, s := range additions.siblings {
		if !slices.Contains(db.IOSKnownSiblings, s.Name) {
			t.Errorf("the sibling %q is declared and not among the catalog's known siblings, which its lint keeps off every model row", s.Name)
		}
	}
}

// TestALegacyPatternSharedWithAnAddedRowIsACollision: a row that collides
// with the ZH3 through a legacy pattern alone, which the lint does not compare
// across rows, is refused by namesApart, each case by one diagnostic: a
// fixture row (fixture.shared, its token Fixture Shared and port name FIXTURE
// SHARED, which nothing else holds) added to the export's rows only, never
// declared, after the ZH3 with the pattern "Audio ZH3", which lies inside the
// ZH3's names, or "Fosi Audio ZH3 Pro", inside which the ZH3's pattern lies,
// and before the ZH3 with "Audio ZH3", whose first hit then takes the ZH3's
// port; each beside a counterpart whose pattern misses by a character (ZH4)
// and which namesApart passes.
func TestALegacyPatternSharedWithAnAddedRowIsACollision(t *testing.T) {
	base := readBaseline(t)
	var x export
	if err := json.Unmarshal(fresh(t), &x); err != nil {
		t.Fatal(err)
	}
	zh3 := slices.IndexFunc(x.Rows, func(r row) bool { return r.ID == "fosiaudio.zh3" })
	if zh3 < 0 {
		t.Fatal("the export holds no fosiaudio.zh3 row")
	}
	shared := func(pattern string, before bool) export {
		s := row{ID: "fixture.shared", Name: "Fixture Shared", Maker: "Fixture", LegacyPatterns: []string{pattern}, LegacyCeiling: "none",
			NameKeys: nameKeys{PortNames: []string{"FIXTURE SHARED"}, Tokens: []string{"Fixture Shared"}, ExcludedTokens: []string{}, Scope: "model"}}
		at := len(x.Rows)
		if before {
			at = zh3
		}
		y := x
		y.Rows = slices.Insert(slices.Clone(x.Rows), at, s)
		return y
	}
	for _, tc := range []struct {
		name    string
		pattern string
		before  bool
		want    string // the one diagnostic the case asserts, or "" for none at all
	}{
		{"its pattern inside the ZH3's names", "Audio ZH3", false,
			`fixture.shared's legacy pattern "Audio ZH3" lies inside fosiaudio.zh3's name "Fosi Audio ZH3"`},
		{"its pattern a character off the ZH3's names", "Audio ZH4", false, ""},
		{"the ZH3's pattern inside its names", "Fosi Audio ZH3 Pro", false,
			`fosiaudio.zh3's legacy pattern "Fosi Audio ZH3" lies inside fixture.shared's name "Fosi Audio ZH3 Pro"`},
		{"the ZH3's pattern a character off its names", "Fosi Audio ZH4 Pro", false, ""},
		{"an earlier row's pattern taking the ZH3's port", "Audio ZH3", true,
			`fosiaudio.zh3: its name "Fosi Audio ZH3" is the live matcher's "fixture.shared"`},
		{"an earlier row's pattern a character off the ZH3's port", "Audio ZH4", true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			problems := namesApart(base.ParityCorpus, additions, shared(tc.pattern, tc.before))
			switch {
			case tc.want == "" && len(problems) > 0:
				t.Errorf("namesApart says %q, want nothing", problems)
			case tc.want != "" && !slices.Contains(problems, tc.want):
				t.Errorf("namesApart says %q, want %q among them", problems, tc.want)
			}
		})
	}
}

// TestEveryStrictOnlyDeclarationHoldsItsRow: each row the declarations past
// the baseline say is strict-only is a declared row, declared once, with its
// reason, given no legacy pattern by its declaration or the export, and
// answered with its exact match by the strict matcher over the export for
// each port name it is declared with; and every declared row the export gives
// no legacy pattern is declared strict-only (strictOnlyProblems, B976).
func TestEveryStrictOnlyDeclarationHoldsItsRow(t *testing.T) {
	var x export
	if err := json.Unmarshal(fresh(t), &x); err != nil {
		t.Fatal(err)
	}
	for _, p := range strictOnlyProblems(additions, x) {
		t.Error(p)
	}
}

// TestAStrictOnlyRowIsExemptFromTheLiveMatcherAlone: a row declared past the
// baseline with no legacy pattern and no token, matched by its exact port
// name alone and declared strict-only (B976), is held as every added row is
// but for the two exemptions its declaration gives: the live matcher answers
// its names with no row, and its exact port names alone are names the two
// matchers may answer apart. A fixture row, fixture.strict, its one port name
// FX1, which its sibling FX1 Pro holds, added to the catalog at the next
// order and declared so, lints and passes the parity, namesApart and
// strictOnlyProblems, FX1 and FX1 with a trailing space answered with it and
// FX1 in three other cases with no row, by either matcher; and each of these
// is refused: the row exported and not declared strict-only; declared so with
// a legacy pattern, in the catalog and its declaration or in the catalog
// alone; a declaration naming no row, which nothing else refuses, or the
// row's ID misspelt; its strict exact match broken, its port name in the
// catalog not the one its unit reported; a declaration with no reason, or
// given twice; and a lower-case name, or a name the row's token matches,
// declared as a disagreement the declaration permits.
func TestAStrictOnlyRowIsExemptFromTheLiveMatcherAlone(t *testing.T) {
	base := readBaseline(t)
	exact := known("fixture.strict", "exact")
	setup := func() (*dacprofile.Database, declared) {
		t.Helper()
		db, err := dacprofile.Default()
		if err != nil {
			t.Fatal(err)
		}
		db.Profiles = append(db.Profiles, dacprofile.Profile{ID: "fixture.strict", Name: "Fixture Strict", Match: []dacprofile.Match{},
			Caveats: []dacprofile.Caveat{}, IOS: &dacprofile.IOS{Order: len(base.Rows) + len(additions.rows) + 1, Maker: "Fixture",
				LegacyPatterns: []string{}, LegacyCeilingBitRate: 5644800, PortNames: []string{"FX1"}, NameTokens: []string{},
				ExcludedTokens: []string{}, NameScope: "model", PCM: dacprofile.IOSPCM{MaxRateHz: 384000, BitDepth: 32},
				VolumeTopology: "unknown"},
			Provenance: []string{"ios: wizard submission 2026-11-21"}})
		db.IOSKnownSiblings = append(db.IOSKnownSiblings, "FX1 Pro")
		add := additions.clone()
		add.rows = append(add.rows, row{ID: "fixture.strict", Name: "Fixture Strict", Maker: "Fixture", LegacyPatterns: []string{},
			LegacyCeiling: "dsd128", PCM: dacprofile.IOSPCM{MaxRateHz: 384000, BitDepth: 32}, VolumeTopology: "unknown",
			NameKeys: nameKeys{PortNames: []string{"FX1"}, Tokens: []string{}, ExcludedTokens: []string{}, Scope: "model"},
			Evidence: evidence{Heard: []heard{}, Failed: []failed{}, Statement: statement{Case: "unrecorded"}}})
		add.names = slices.Concat(add.names, []corpusName{{Name: "FX1", Strict: exact, Exception: true},
			{Name: "FX1 ", Strict: exact, Exception: true}}, noMatch("fx1", "Fx1", "fX1"))
		add.siblings = slices.Concat(add.siblings, noMatch("FX1 Pro"))
		add.strictOnly = append(add.strictOnly, strictOnly{"fixture.strict", "a port name too short for a legacy pattern that leaves its sibling out"})
		return db, add
	}
	run := func(db *dacprofile.Database, add declared) (fromParity, fromNamesApart, fromDeclaration []string) {
		t.Helper()
		exported, err := build(db)
		if err != nil {
			t.Fatal(err)
		}
		var x export
		if err := json.Unmarshal(exported, &x); err != nil {
			t.Fatal(err)
		}
		return parity(base, add, exported, db.IOSKnownSiblings), namesApart(base.ParityCorpus, add, x), strictOnlyProblems(add, x)
	}
	db, add := setup()
	if problems := db.Lint(); len(problems) > 0 {
		t.Fatalf("the catalog with a row of no legacy pattern and no token lints as %v", problems)
	}
	if p, n, d := run(db, add); len(p)+len(n)+len(d) > 0 {
		t.Fatalf("a strict-only fixture row declared past the baseline is refused: %q, %q, %q", p, n, d)
	}
	strictRow := func(db *dacprofile.Database) *dacprofile.IOS { return db.Profiles[len(db.Profiles)-1].IOS }
	declaredRow := func(add *declared) *row { return &add.rows[len(add.rows)-1] }
	declaration := func(add *declared) *strictOnly { return &add.strictOnly[len(add.strictOnly)-1] }
	name := func(add *declared, n string) *corpusName {
		return &add.names[slices.IndexFunc(add.names, func(c corpusName) bool { return c.Name == n })]
	}
	const apart = "its declaration says the strict and live answers differ, which only a strict-only row's exact port name may, and "
	for _, tc := range []struct {
		name                            string
		mutate                          func(db *dacprofile.Database, add *declared)
		parity, namesApart, declaration []string // the words a problem of each check says
		alone                           bool     // and no check with no words says anything
	}{
		{name: "exported and not declared strict-only",
			mutate:      func(_ *dacprofile.Database, add *declared) { add.strictOnly = add.strictOnly[:len(add.strictOnly)-1] },
			parity:      []string{`"FX1": ` + apart + "fixture.strict is not declared strict-only"},
			namesApart:  []string{`fixture.strict: its name "FX1" is the live matcher's ""`},
			declaration: []string{"fixture.strict has no legacy pattern, and no declaration says it is strict-only"}},
		{name: "declared strict-only with a legacy pattern in the catalog and its declaration",
			mutate: func(db *dacprofile.Database, add *declared) {
				strictRow(db).LegacyPatterns, declaredRow(add).LegacyPatterns = []string{"FX1"}, []string{"FX1"}
			},
			parity: []string{`"FX1": the export's first hit is "fixture.strict", its declared live answer ""`},
			namesApart: []string{`fixture.strict: its name "FX1" is the live matcher's "fixture.strict", and the live matcher gives a row declared strict-only none of its names`,
				`the sibling "FX1 Pro" holds fixture.strict's legacy pattern "FX1", which the live matcher takes it by`},
			declaration: []string{`fixture.strict is declared strict-only, and its declaration gives it the legacy patterns ["FX1"]`,
				`fixture.strict is declared strict-only, and the export gives it the legacy patterns ["FX1"]`}},
		{name: "declared strict-only with a legacy pattern in the catalog alone",
			mutate:      func(db *dacprofile.Database, _ *declared) { strictRow(db).LegacyPatterns = []string{"FX1"} },
			parity:      []string{"(fixture.strict), legacyPatterns: the export's [FX1], the declaration's []"},
			namesApart:  []string{`the sibling "FX1 Pro" holds fixture.strict's legacy pattern "FX1", which the live matcher takes it by`},
			declaration: []string{`fixture.strict is declared strict-only, and the export gives it the legacy patterns ["FX1"]`}},
		{name: "a declaration naming no row, which nothing else refuses",
			mutate: func(_ *dacprofile.Database, add *declared) {
				add.strictOnly = append(add.strictOnly, strictOnly{"fixture.none", "a port name too short for a legacy pattern that leaves its sibling out"})
			},
			declaration: []string{`the strict-only declaration "fixture.none" names no row declared past the baseline`}, alone: true},
		{name: "the row's ID misspelt in its declaration",
			mutate:     func(_ *dacprofile.Database, add *declared) { declaration(add).id = "fixture.strikt" },
			parity:     []string{`"FX1": ` + apart + "fixture.strict is not declared strict-only"},
			namesApart: []string{`fixture.strict: its name "FX1" is the live matcher's ""`},
			declaration: []string{`the strict-only declaration "fixture.strikt" names no row declared past the baseline`,
				"fixture.strict has no legacy pattern, and no declaration says it is strict-only"}},
		{name: "its strict exact match broken, its port name in the catalog not the one its unit reported",
			mutate:      func(db *dacprofile.Database, _ *declared) { strictRow(db).PortNames = []string{"FX 1"} },
			parity:      []string{`"FX1": the strict matcher over the export's keys answers {"unknown":"noMatch"}, its declared strict answer`},
			namesApart:  []string{`fixture.strict: its name "FX1" is the strict matcher's ""`},
			declaration: []string{`fixture.strict is declared strict-only, and the strict matcher over the export answers its declared port name "FX1" with {"unknown":"noMatch"}, not its exact match`}},
		{name: "a declaration with no reason",
			mutate:      func(_ *dacprofile.Database, add *declared) { declaration(add).why = " " },
			declaration: []string{"fixture.strict is declared strict-only with no reason"}, alone: true},
		{name: "a row declared strict-only twice",
			mutate: func(_ *dacprofile.Database, add *declared) {
				add.strictOnly = append(add.strictOnly, *declaration(add))
			},
			declaration: []string{"fixture.strict is declared strict-only twice"}, alone: true},
		{name: "a lower-case name declared a match the declaration permits",
			mutate: func(_ *dacprofile.Database, add *declared) {
				*name(add, "fx1") = corpusName{Name: "fx1", Strict: exact, Exception: true}
			},
			parity: []string{`"fx1": the strict matcher over the export's keys answers {"unknown":"noMatch"}, its declared strict answer`,
				`"fx1": ` + apart + "it is no port name fixture.strict is declared with"},
			namesApart: []string{`fixture.strict: its name "fx1" is the strict matcher's ""`}},
		{name: "a lower-case name declared answered apart",
			mutate: func(_ *dacprofile.Database, add *declared) { name(add, "Fx1").Exception = true },
			parity: []string{`"Fx1": the strict and live answers differ false, and its declaration says they differ true`,
				`"Fx1": ` + apart + `its strict answer {"unknown":"noMatch"} is no row's exact match`}, alone: true},
		{name: "a name the row's token matches declared a disagreement the declaration permits",
			mutate: func(db *dacprofile.Database, add *declared) {
				strictRow(db).NameTokens, declaredRow(add).NameKeys.Tokens = []string{"FX1"}, []string{"FX1"}
				*name(add, "fx1") = corpusName{Name: "fx1", Strict: known("fixture.strict", "token"), Exception: true}
			},
			parity: []string{`"fx1": ` + apart + `its strict answer {"known":{"id":"fixture.strict","scope":"model","tier":"token"}} is no row's exact match`}},
	} {
		db, add := setup()
		tc.mutate(db, &add)
		p, n, d := run(db, add)
		for _, c := range []struct {
			check     string
			got, want []string
		}{{"the parity", p, tc.parity}, {"namesApart", n, tc.namesApart}, {"strictOnlyProblems", d, tc.declaration}} {
			for _, words := range c.want {
				if !slices.ContainsFunc(c.got, func(s string) bool { return strings.Contains(s, words) }) {
					t.Errorf("%s: %s says %q, want a problem saying %q", tc.name, c.check, c.got, words)
				}
			}
			if tc.alone && len(c.want) == 0 && len(c.got) > 0 {
				t.Errorf("%s: %s says %q, want nothing", tc.name, c.check, c.got)
			}
		}
	}
}

func jsonEqual(a string, b json.RawMessage) bool {
	var x, y any
	return json.Unmarshal([]byte(a), &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}
