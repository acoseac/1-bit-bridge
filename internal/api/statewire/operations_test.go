package statewire_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"maps"
	"reflect"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/api/statewire"
)

// op is an operation made at link generation 7 and, in its scope's
// category, at generation category.
func op(id, origin string, scope statewire.Scope, category int64, intent string, bases statewire.Bases,
	candidates ...statewire.Slot) statewire.Operation {
	o := statewire.Operation{OperationID: id, Origin: origin, LinkGeneration: 7, CategoryGeneration: category, Epoch: epoch,
		Scope: scope, Intent: intent, Bases: bases}
	if candidates != nil {
		o.Candidates = &statewire.Candidates{Slots: candidates}
	}
	return o
}

func baseRevision(r int64) statewire.Bases { return statewire.Bases{BaseRevision: i64(r)} }

func playlistBases(content, lifecycle int64) statewire.Bases {
	return statewire.Bases{BaseContentRevision: i64(content), BaseLifecycleRevision: i64(lifecycle)}
}

func committed(id string, revision, sequence int64) statewire.Receipt {
	return statewire.Receipt{OperationID: id, State: statewire.ReceiptCommitted, Revision: i64(revision), Sequence: i64(sequence)}
}

func slot(id, key string) statewire.Slot { return statewire.Slot{SlotID: id, RecordingKey: key} }

var (
	spaces = statewire.AlbumKey{AlbumArtist: "Nils Frahm", Album: "Spaces", Year: 2013}
	esja   = statewire.AlbumKey{AlbumArtist: "Hania Rani", Album: "Esja", Year: 2019}
	field  = statewire.AlbumKey{Album: "Field Recordings"}
)

func evidence(revision, actedAt int64, dependsOn ...string) statewire.Evidence {
	return statewire.Evidence{Revision: revision, ActedAt: actedAt, DependsOn: dependsOn}
}

func trackIntent(action, key string, ev statewire.Evidence) statewire.Intent {
	return statewire.Intent{Action: action, Keys: statewire.IntentKeys{RecordingKey: key}, Evidence: ev}
}

func albumIntent(action string, album statewire.AlbumKey, ev statewire.Evidence) statewire.Intent {
	return statewire.Intent{Action: action, Keys: statewire.IntentKeys{Album: &album}, Evidence: ev}
}

func playlistIntent(action, id, name string, ev statewire.Evidence, slots ...statewire.Slot) statewire.Intent {
	return statewire.Intent{Action: action, Keys: statewire.IntentKeys{PlaylistID: id, Name: name, Slots: slots}, Evidence: ev}
}

// intentOf is an intent as an operation carries it: the unpadded base64url
// of its JSON, encoded once by the operation's origin and resent as bytes.
func intentOf(t *testing.T, in statewire.Intent) string {
	t.Helper()
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// TestTheOperationsGoldenIsItsTypes: operations.json's cases, both ways.
func TestTheOperationsGoldenIsItsTypes(t *testing.T) {
	fav := statewire.ScopeFavorites
	i1 := intentOf(t, trackIntent(statewire.ActionFavorite, keyA, evidence(big1, t1)))
	o1 := op(op1, hostedID, fav, big1, i1, baseRevision(big1))
	i6 := intentOf(t, trackIntent(statewire.ActionFavorite, keyB, evidence(big1, t5)))
	i18 := intentOf(t, trackIntent(statewire.ActionFavorite, keyM, evidence(big4, t6)))
	o18 := op(op18, hostedID, fav, big1, i18, baseRevision(big4))
	pending := statewire.Receipt{OperationID: op1, State: statewire.ReceiptPending}
	pending18 := statewire.Receipt{OperationID: op18, State: statewire.ReceiptPending}
	gone := []statewire.TrackRemoval{removal(keyA, t3, big3, op4)}
	albumsGone := []statewire.AlbumRemoval{albumRemoval(spaces, t4, big3, op5)}
	home := func(favorites statewire.Enrollment) statewire.Membership {
		return statewire.Membership{LinkID: linkID, MemberID: homeID, Role: statewire.RoleHome, Authority: statewire.AuthorityLinked,
			Epoch: epoch, TenantIncarnation: tenantID, Generations: generations, Categories: []statewire.Enrollment{favorites,
				enrollment(statewire.ScopePlaylists, statewire.EnrollmentActive, 4, t2, true),
				enrollment(statewire.ScopeHistory, statewire.EnrollmentPaused, 6, t3, false)}}
	}
	checkGolden(t, "operations.json", map[string]any{
		"the link's categories before the favorites are paused": home(enrollment(fav, statewire.EnrollmentActive, big1, t1, true)),
		"a favorite made against its base":                      o1,
		"the favorite is pending":                               pending,
		"a resend while pending":                                o1,
		"the resend while pending is still pending":             pending,
		"the favorite is committed":                             committed(op1, big2, 501),
		"a resend after the answer was lost":                    o1,
		"the lost answer's resend gets the original receipt":    committed(op1, big2, 501),
		"a playlist created": op(op2, hostedID, statewire.ScopePlaylists, 4, intentOf(t, playlistIntent(statewire.ActionCreatePlaylist,
			plP, "Night drive", evidence(26, t2), slot(s1, keyA), slot(s2, keyX))), statewire.Bases{}),
		"an edit that depends on the creation": op(op3, hostedID, statewire.ScopePlaylists, 4, intentOf(t, playlistIntent(statewire.ActionEditPlaylist,
			plP, "", evidence(26, t3, op2), slot(s1, keyA), slot(s2, keyX), slot(s3, keyB), slot(s4, keyX))),
			playlistBases(1, 1), slot(s1, keyA), slot(s2, keyX), slot(s3, keyB), slot(s4, keyX)),
		"a track removed": op(op4, hostedID, fav, big1,
			intentOf(t, trackIntent(statewire.ActionUnfavorite, keyA, evidence(big2, t3))), baseRevision(big2)),
		"an album removed": op(op5, hostedID, fav, big1,
			intentOf(t, albumIntent(statewire.ActionUnfavorite, spaces, evidence(big2, t4))), baseRevision(big2)),
		"the track's removal is committed":                      committed(op4, big3, 502),
		"the album's removal is committed in the same revision": committed(op5, big3, 503),
		"a favorite made against a base that moved":             op(op6, hostedID, fav, big1, i6, baseRevision(big1)),
		"the moved base is stale": statewire.Stale[statewire.Favorites]{Error: "stale",
			Message: "baseRevision is not the favorites' current revision; merge server and resend",
			Server: statewire.Favorites{Revision: big3, Tracks: []statewire.FavoriteTrack{}, Albums: []statewire.FavoriteAlbum{},
				Tombstones: gone, AlbumTombstones: albumsGone}},
		"the resend after the merge":       op(op6, hostedID, fav, big1, i6, baseRevision(big3)),
		"the resend is accepted":           committed(op6, big4, 504),
		"a favorite sent before the pause": o18,
		"it is pending":                    pending18,
		"the favorites are paused":         home(enrollment(fav, statewire.EnrollmentPaused, big2, t1, false)),
		"the favorites are resumed":        home(enrollment(fav, statewire.EnrollmentActive, big3, t1, true)),
		"a favorite made offline before the pause": op(op16, hostedID, fav, big1,
			intentOf(t, trackIntent(statewire.ActionFavorite, keyX, evidence(big4, t7))), baseRevision(big4)),
		"its category generation is gone": envelope{statewire.CodeStateReset, "the link's state was reset: read membership and start again"},
		"the favorites are as the last commit left them": statewire.Favorites{Revision: big4,
			Tracks: []statewire.FavoriteTrack{{RecordingKey: keyB, FavoritedAt: t5}}, Albums: []statewire.FavoriteAlbum{},
			Tombstones: gone, AlbumTombstones: albumsGone},
		"the pending favorite resent as it was":                                    o18,
		"the resend answers its pending receipt":                                   pending18,
		"the pending favorite resent with its category generation alone changed":   op(op18, hostedID, fav, big3, i18, baseRevision(big4)),
		"the changed generation does not make it current":                          pending18,
		"the committed favorite resent as it was":                                  o1,
		"the resend answers its original receipt":                                  committed(op1, big2, 501),
		"the committed favorite resent with its category generation alone changed": op(op1, hostedID, fav, big3, i1, baseRevision(big1)),
		"the changed generation answers the original receipt":                      committed(op1, big2, 501),
		"the committed favorite's ID with other intent bytes": op(op1, hostedID, fav, big1,
			intentOf(t, trackIntent(statewire.ActionFavorite, keyB, evidence(big1, t1))), baseRevision(big1)),
		"other intent bytes conflict before the category is compared": envelope{statewire.CodeOperationIDConflict,
			"this operationId was sent before with other intent bytes"},
		"a favorite made after the resume": op(op17, hostedID, fav, big3,
			intentOf(t, trackIntent(statewire.ActionFavorite, keyX, evidence(big4, 1765800420000000001))), baseRevision(big4)),
		"it is committed after the last commit": committed(op17, big5, 505),
	})
}

// operationCases is every operation of the goldens but the one refused,
// by golden and case name.
func operationCases(t *testing.T) map[string]statewire.Operation {
	t.Helper()
	out := map[string]statewire.Operation{}
	for _, file := range []string{"operations.json", "favorites.json", "playlists.json", "errors.json"} {
		for _, c := range loadCases(t, file) {
			if c.Type != "Operation" || c.Refused != "" {
				continue
			}
			var o statewire.Operation
			if err := json.Unmarshal(c.JSON, &o); err != nil {
				t.Fatal(err)
			}
			out[file+": "+c.Name] = o
		}
	}
	return out
}

// TestEveryIntentIsOneJSONObjectItsOriginEncoded: every operation's intent
// is the unpadded base64url of one intent object, which decodes strictly
// and encodes back to the same bytes, but where the golden resends an ID
// with equivalent other bytes, whose value is the original's and whose
// bytes are not; and the refused intent is not base64url at all.
func TestEveryIntentIsOneJSONObjectItsOriginEncoded(t *testing.T) {
	const alt = "errors.json: its ID resent with equivalent but other intent bytes"
	ops := operationCases(t)
	if len(ops) != 25 {
		t.Fatalf("%d operations, want the goldens' 25", len(ops))
	}
	decoded := map[string]statewire.Intent{}
	for name, o := range ops {
		raw, err := base64.RawURLEncoding.Strict().DecodeString(o.Intent)
		if err != nil {
			t.Errorf("%s: intent is not unpadded base64url: %v", name, err)
			continue
		}
		var in statewire.Intent
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil || dec.More() {
			t.Errorf("%s: intent is not one intent object: %v", name, err)
			continue
		}
		decoded[name] = in
		enc, err := json.Marshal(in)
		switch {
		case err != nil:
			t.Errorf("%s: %v", name, err)
		case name == alt && bytes.Equal(enc, raw):
			t.Errorf("%s: its bytes are the canonical ones, so they pin no conflict", name)
		case name != alt && !bytes.Equal(enc, raw):
			t.Errorf("%s: intent bytes %s, its value encodes as %s", name, raw, enc)
		}
	}
	if !reflect.DeepEqual(decoded[alt], decoded["errors.json: an operation"]) {
		t.Errorf("the resent intent's value is not the original's: %+v", decoded[alt])
	}
	for _, c := range loadCases(t, "errors.json") {
		if c.Refused != "intent" {
			continue
		}
		var o statewire.Operation
		if err := json.Unmarshal(c.JSON, &o); err != nil {
			t.Fatal(err)
		}
		if _, err := base64.RawURLEncoding.Strict().DecodeString(o.Intent); err == nil {
			t.Errorf("%s: the refused intent decodes", c.Name)
		}
	}
}

// TestAnOperationKeepsItsIntentBytesAndItsReceipt runs operations.json
// through the rules PROTOCOL.md states: an operation ID names one intent,
// byte for byte, on every resend, and other bytes under it are refused,
// operation_id_conflict, changing nothing; a resend after a stale answer
// carries the returned document's revision as its base; an operation
// depends only on operations sent before it; a receipt never goes back
// from committed and, once committed, is the original on every resend; and
// the committed sequences rise, two removals coalesced into one revision
// keeping a sequence each.
func TestAnOperationKeepsItsIntentBytesAndItsReceipt(t *testing.T) {
	intents := map[string]string{}
	receipts := map[string]statewire.Receipt{}
	var staleRevision *int64
	var lastSequence int64
	cases := loadCases(t, "operations.json")
	for i, c := range cases {
		switch c.Type {
		case "Operation":
			var o statewire.Operation
			if err := json.Unmarshal(c.JSON, &o); err != nil {
				t.Fatal(err)
			}
			if prior, ok := intents[o.OperationID]; ok && prior != o.Intent {
				var env envelope
				if i+1 == len(cases) || json.Unmarshal(cases[i+1].JSON, &env) != nil || cases[i+1].Status != 409 ||
					env.Error != statewire.CodeOperationIDConflict {
					t.Errorf("%s: resent with other intent bytes and not refused as a conflict", c.Name)
				}
				continue
			}
			raw, _ := base64.RawURLEncoding.DecodeString(o.Intent)
			var in statewire.Intent
			if err := json.Unmarshal(raw, &in); err != nil {
				t.Fatal(err)
			}
			for _, d := range in.Evidence.DependsOn {
				if _, ok := intents[d]; !ok {
					t.Errorf("%s: depends on %s, which was not sent before it", c.Name, d)
				}
			}
			if staleRevision != nil && (o.Bases.BaseRevision == nil || *o.Bases.BaseRevision != *staleRevision) {
				t.Errorf("%s: the resend after a stale answer is not based on its document", c.Name)
			}
			intents[o.OperationID], staleRevision = o.Intent, nil
		case "Stale[Favorites]":
			var s statewire.Stale[statewire.Favorites]
			if err := json.Unmarshal(c.JSON, &s); err != nil {
				t.Fatal(err)
			}
			staleRevision = &s.Server.Revision
		case "Receipt":
			var r statewire.Receipt
			if err := json.Unmarshal(c.JSON, &r); err != nil {
				t.Fatal(err)
			}
			prior, ok := receipts[r.OperationID]
			switch {
			case ok && prior.State == statewire.ReceiptCommitted:
				if !reflect.DeepEqual(prior, r) {
					t.Errorf("%s: a committed receipt became %+v", c.Name, r)
				}
			case r.State == statewire.ReceiptCommitted:
				if r.Revision == nil || r.Sequence == nil || *r.Sequence <= lastSequence {
					t.Errorf("%s: a commit without its revision or a rising sequence", c.Name)
				} else {
					lastSequence = *r.Sequence
				}
			case r.State != statewire.ReceiptPending || r.Revision != nil || r.Sequence != nil:
				t.Errorf("%s: a pending receipt is the operation's ID and state alone: %+v", c.Name, r)
			}
			receipts[r.OperationID] = r
		}
	}
	if len(intents) != 9 || lastSequence != 505 {
		t.Errorf("%d operations and a last sequence of %d, want the golden's 9 and 505", len(intents), lastSequence)
	}
}

// TestAnOperationIsCheckedByItsIDBeforeItsCategory runs operations.json
// through the order PROTOCOL.md states once the caller is authorized. The
// operationId comes first, within the link's generation: other intent bytes
// under an ID already sent are 409 operation_id_conflict, and the same
// bytes under an ID whose receipt is kept answer that receipt alone,
// pending or committed, whatever category generation the resend names,
// which neither binds it again nor makes it current. Then an operation
// whose category generation is not its scope's current one is 410
// state_reset before anything changes: no receipt names it, the document
// is as the last commit left it, and the next commit is the one after that
// commit. Only then the ordinary rules. A membership read moves the scopes'
// generations; and two operations that differ in their category generation
// alone, their ID and intent aside, decode, as the declared type reads
// them, to two values.
func TestAnOperationIsCheckedByItsIDBeforeItsCategory(t *testing.T) {
	cases := loadCases(t, "operations.json")
	byName := map[string]statewire.Operation{}
	for _, c := range cases {
		if c.Type == "Operation" {
			var o statewire.Operation
			if err := json.Unmarshal(c.JSON, &o); err != nil {
				t.Fatal(err)
			}
			byName[c.Name] = o
		}
	}
	for _, pair := range [][2]string{
		{"the pending favorite resent as it was", "the pending favorite resent with its category generation alone changed"},
		{"a favorite made offline before the pause", "a favorite made after the resume"},
	} {
		a, b := byName[pair[0]], byName[pair[1]]
		a.OperationID, a.Intent, b.OperationID, b.Intent = "", "", "", ""
		if reflect.DeepEqual(a, b) {
			t.Errorf("%q and %q decode alike but for their ID and intent: the declared operation cannot tell their category generations apart",
				pair[0], pair[1])
		}
	}

	scopes := map[statewire.Scope]int64{}
	intents := map[string]string{}
	ops := map[string]statewire.Operation{}
	receipts := map[string]statewire.Receipt{}
	var doc *statewire.Favorites
	var lastSequence int64
	afterReset := false
	ruled := map[string]int{}
	for i, c := range cases {
		switch c.Type {
		case "Membership":
			var m statewire.Membership
			if err := json.Unmarshal(c.JSON, &m); err != nil {
				t.Fatal(err)
			}
			for _, e := range m.Categories {
				scopes[e.Scope] = e.Generation
			}
		case "Stale[Favorites]":
			var s statewire.Stale[statewire.Favorites]
			if err := json.Unmarshal(c.JSON, &s); err != nil {
				t.Fatal(err)
			}
			doc = &s.Server
		case "Favorites":
			var got statewire.Favorites
			if err := json.Unmarshal(c.JSON, &got); err != nil {
				t.Fatal(err)
			}
			if doc == nil || !reflect.DeepEqual(sortedFavorites(got), sortedFavorites(*doc)) {
				t.Errorf("%s: read %+v, the commits made %+v", c.Name, got, doc)
			}
		case "Receipt":
			var r statewire.Receipt
			if err := json.Unmarshal(c.JSON, &r); err != nil {
				t.Fatal(err)
			}
			if prior, kept := receipts[r.OperationID]; r.State == statewire.ReceiptCommitted && (!kept || prior.State != r.State) {
				if afterReset && doc != nil && (*r.Revision != doc.Revision+1 || *r.Sequence != lastSequence+1) {
					t.Errorf("%s: the first commit after the reset is at %d, %d; the last commit left %d, %d",
						c.Name, *r.Revision, *r.Sequence, doc.Revision, lastSequence)
				}
				if o := ops[r.OperationID]; doc != nil && o.Scope == statewire.ScopeFavorites {
					next := applyFavorite(t, *doc, o, r)
					doc = &next
				}
				lastSequence, afterReset = *r.Sequence, false
			}
			receipts[r.OperationID] = r
		case "Operation":
			var o statewire.Operation
			if err := json.Unmarshal(c.JSON, &o); err != nil {
				t.Fatal(err)
			}
			prior, sent := intents[o.OperationID]
			receipt, kept := receipts[o.OperationID]
			var next goldenCase
			if i+1 < len(cases) {
				next = cases[i+1]
			}
			var answer envelope
			_ = json.Unmarshal(next.JSON, &answer)
			var rule string
			switch {
			case sent && prior != o.Intent:
				rule = "conflict"
				if next.Status != 409 || answer.Error != statewire.CodeOperationIDConflict {
					t.Errorf("%s: answered %d %s, the rule refuses it %s", c.Name, next.Status, next.JSON, statewire.CodeOperationIDConflict)
				}
			case sent && kept:
				rule = "receipt"
				var got statewire.Receipt
				if json.Unmarshal(next.JSON, &got) != nil || next.Type != "Receipt" || !reflect.DeepEqual(got, receipt) {
					t.Errorf("%s: answered %s %s, the rule answers its kept receipt %+v", c.Name, next.Type, next.JSON, receipt)
				}
			case o.CategoryGeneration != scopes[o.Scope]:
				rule = "reset"
				afterReset = true
				if next.Status != 410 || answer.Error != statewire.CodeStateReset {
					t.Errorf("%s: answered %d %s, the rule refuses it %s", c.Name, next.Status, next.JSON, statewire.CodeStateReset)
				}
			default:
				rule = "ordinary"
				if next.Type == "envelope" {
					current := doc != nil && o.Bases.BaseRevision != nil && *o.Bases.BaseRevision == doc.Revision
					t.Errorf("%s: the rule takes it by the ordinary rules (its base the document's revision: %v), the golden answers %d %s",
						c.Name, current, next.Status, answer.Error)
				}
				intents[o.OperationID], ops[o.OperationID] = o.Intent, o
			}
			ruled[rule]++
		}
	}
	for _, c := range cases {
		var r statewire.Receipt
		if c.Type == "Receipt" && json.Unmarshal(c.JSON, &r) == nil && r.OperationID == op16 {
			t.Errorf("%s: a receipt names the operation the reset refused", c.Name)
		}
	}
	if want := map[string]int{"conflict": 1, "receipt": 6, "reset": 1, "ordinary": 9}; !maps.Equal(ruled, want) {
		t.Errorf("the rule decided %v, want operations.json's %v", ruled, want)
	}
}
