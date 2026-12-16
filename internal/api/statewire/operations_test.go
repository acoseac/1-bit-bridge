package statewire_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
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
	const acted19 int64 = 1765800330000000001
	i19 := intentOf(t, trackIntent(statewire.ActionFavorite, keyL, evidence(big3, acted19)))
	reset := envelope{statewire.CodeStateReset, "the link's state was reset: read membership and start again"}
	conflict := envelope{statewire.CodeOperationIDConflict, "this operationId was sent before with other intent bytes"}
	pending := statewire.Receipt{OperationID: op1, State: statewire.ReceiptPending}
	pending18 := statewire.Receipt{OperationID: op18, State: statewire.ReceiptPending}
	gone := []statewire.TrackRemoval{removal(keyA, t3, big3, op4)}
	albumsGone := []statewire.AlbumRemoval{albumRemoval(spaces, t4, big3, op5)}
	atBig4 := statewire.Favorites{Revision: big4, Tracks: []statewire.FavoriteTrack{{RecordingKey: keyB, FavoritedAt: t5}},
		Albums: []statewire.FavoriteAlbum{}, Tombstones: gone, AlbumTombstones: albumsGone}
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
		"the resend after the merge":                                 op(op6, hostedID, fav, big1, i6, baseRevision(big3)),
		"the resend is accepted":                                     committed(op6, big4, 504),
		"a favorite sent before the pause":                           o18,
		"it is pending":                                              pending18,
		"a favorite made against a base that moved before the pause": op(op19, hostedID, fav, big1, i19, baseRevision(big3)),
		"its base is stale": statewire.Stale[statewire.Favorites]{Error: "stale",
			Message: "baseRevision is not the favorites' current revision; merge server and resend", Server: atBig4},
		"the favorites are paused":  home(enrollment(fav, statewire.EnrollmentPaused, big2, t1, false)),
		"the favorites are resumed": home(enrollment(fav, statewire.EnrollmentActive, big3, t1, true)),
		"a favorite made offline before the pause": op(op16, hostedID, fav, big1,
			intentOf(t, trackIntent(statewire.ActionFavorite, keyX, evidence(big4, t7))), baseRevision(big4)),
		"its category generation is gone":                                        reset,
		"the favorites are as the last commit left them":                         atBig4,
		"the pending favorite resent as it was":                                  o18,
		"work never committed at a generation that is gone is reset":             reset,
		"the pending favorite resent with its category generation alone changed": op(op18, hostedID, fav, big3, i18, baseRevision(big4)),
		"the changed generation does not make it current":                        reset,
		"the stale favorite resent with its base refreshed":                      op(op19, hostedID, fav, big1, i19, baseRevision(big4)),
		"a stale ID whose category generation is gone is reset":                  reset,
		"the stale favorite resent with its category generation alone changed":   op(op19, hostedID, fav, big3, i19, baseRevision(big4)),
		"the changed generation does not make the stale ID new":                  reset,
		"the stale favorite's ID with other intent bytes": op(op19, hostedID, fav, big3,
			intentOf(t, trackIntent(statewire.ActionFavorite, keyX, evidence(big3, acted19))), baseRevision(big4)),
		"other intent bytes under the stale ID conflict first":                     conflict,
		"the committed favorite resent as it was":                                  o1,
		"the resend answers its original receipt":                                  committed(op1, big2, 501),
		"the committed favorite resent with its category generation alone changed": op(op1, hostedID, fav, big3, i1, baseRevision(big1)),
		"the changed generation answers the original receipt":                      committed(op1, big2, 501),
		"the committed favorite's ID with other intent bytes": op(op1, hostedID, fav, big1,
			intentOf(t, trackIntent(statewire.ActionFavorite, keyB, evidence(big1, t1))), baseRevision(big1)),
		"other intent bytes conflict before the category is compared": conflict,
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
	if len(ops) != 29 {
		t.Fatalf("%d operations, want the goldens' 29", len(ops))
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

// opRecord is what an operation ID is bound to: its intent bytes and the
// category generation the request that bound it carried.
type opRecord struct {
	intent     string
	generation int64
}

// intentProblems runs a golden's cases through the rules PROTOCOL.md states
// for an operation's ID, its bytes, its bases and its receipts, and answers
// what breaks them, with the IDs seen in requests, the IDs bound and the
// last committed sequence. A request the bridge answers 410 state_reset
// binds nothing and replaces no binding; other bytes under a bound ID are
// refused, operation_id_conflict; every resend after a stale answer carries
// as its base the revision that answer's document holds, the answer keyed by
// the ID whose request drew it, so no other operation between them takes
// its place; an operation depends only on operations sent before it; and a
// receipt never goes back from committed, is the original on every answer
// after its commit, and the committed sequences rise.
func intentProblems(t *testing.T, cases []goldenCase) (problems []string, seen map[string]bool, bound map[string]opRecord, lastSequence int64) {
	t.Helper()
	seen, bound = map[string]bool{}, map[string]opRecord{}
	receipts := map[string]statewire.Receipt{}
	staleRevision := map[string]int64{}
	var lastOperation string
	for i, c := range cases {
		var next goldenCase
		if i+1 < len(cases) {
			next = cases[i+1]
		}
		var answer envelope
		_ = json.Unmarshal(next.JSON, &answer)
		switch c.Type {
		case "Operation":
			var o statewire.Operation
			if err := json.Unmarshal(c.JSON, &o); err != nil {
				t.Fatal(err)
			}
			lastOperation = o.OperationID
			prior, ok := bound[o.OperationID]
			if ok && prior.intent != o.Intent {
				if next.Status != 409 || answer.Error != statewire.CodeOperationIDConflict {
					problems = append(problems, fmt.Sprintf("%s: resent with other intent bytes and not refused as a conflict", c.Name))
				}
				seen[o.OperationID] = true
				continue
			}
			raw, _ := base64.RawURLEncoding.DecodeString(o.Intent)
			var in statewire.Intent
			if err := json.Unmarshal(raw, &in); err != nil {
				t.Fatal(err)
			}
			for _, d := range in.Evidence.DependsOn {
				if !seen[d] {
					problems = append(problems, fmt.Sprintf("%s: depends on %s, which was not sent before it", c.Name, d))
				}
			}
			if rev, stale := staleRevision[o.OperationID]; stale && (o.Bases.BaseRevision == nil || *o.Bases.BaseRevision != rev) {
				problems = append(problems, fmt.Sprintf("%s: the resend after its stale answer is not based on that answer's document, revision %d", c.Name, rev))
			}
			seen[o.OperationID] = true
			if !ok && !(next.Status == 410 && answer.Error == statewire.CodeStateReset) {
				bound[o.OperationID] = opRecord{intent: o.Intent, generation: o.CategoryGeneration}
			}
		case "Stale[Favorites]":
			var s statewire.Stale[statewire.Favorites]
			if err := json.Unmarshal(c.JSON, &s); err != nil {
				t.Fatal(err)
			}
			if i == 0 || cases[i-1].Type != "Operation" {
				problems = append(problems, fmt.Sprintf("%s: a stale answer that answers no request", c.Name))
				continue
			}
			staleRevision[lastOperation] = s.Server.Revision
		case "Receipt":
			var r statewire.Receipt
			if err := json.Unmarshal(c.JSON, &r); err != nil {
				t.Fatal(err)
			}
			prior, ok := receipts[r.OperationID]
			switch {
			case ok && prior.State == statewire.ReceiptCommitted:
				if !reflect.DeepEqual(prior, r) {
					problems = append(problems, fmt.Sprintf("%s: a committed receipt became %+v", c.Name, r))
				}
			case r.State == statewire.ReceiptCommitted:
				if r.Revision == nil || r.Sequence == nil || *r.Sequence <= lastSequence {
					problems = append(problems, fmt.Sprintf("%s: a commit without its revision or a rising sequence", c.Name))
				} else {
					lastSequence = *r.Sequence
				}
			case r.State != statewire.ReceiptPending || r.Revision != nil || r.Sequence != nil:
				problems = append(problems, fmt.Sprintf("%s: a pending receipt is the operation's ID and state alone: %+v", c.Name, r))
			}
			receipts[r.OperationID] = r
		}
	}
	return problems, seen, bound, lastSequence
}

// TestAnOperationKeepsItsIntentBytesAndItsReceipt runs operations.json
// through intentProblems: it breaks none of the rules, binds nine IDs of the
// ten its requests send (the one refused 410 state_reset is seen, never
// bound), each to the intent bytes and the category generation it was bound
// at, which no resend replaces, and its last commit is sequence 505. A copy
// in which a resend after a stale answer carries a base other than that
// answer's revision breaks them, for the resend next to its answer and for
// each of the two that come after other operations.
func TestAnOperationKeepsItsIntentBytesAndItsReceipt(t *testing.T) {
	cases := loadCases(t, "operations.json")
	problems, seen, bound, lastSequence := intentProblems(t, cases)
	for _, p := range problems {
		t.Error(p)
	}
	if len(seen) != 10 || len(bound) != 9 || lastSequence != 505 {
		t.Errorf("%d IDs seen, %d bound and a last sequence of %d, want the golden's 10, 9 and 505", len(seen), len(bound), lastSequence)
	}
	if _, ok := bound[op16]; ok || !seen[op16] {
		t.Errorf("%s, refused 410 state_reset: seen %v, bound %v; want seen and never bound", op16, seen[op16], ok)
	}
	for _, id := range []string{op1, op18, op19} {
		if bound[id].generation != big1 {
			t.Errorf("%s is bound at category generation %d, want the %d its first request carried", id, bound[id].generation, big1)
		}
	}
	for _, name := range []string{"the resend after the merge", "the stale favorite resent with its base refreshed",
		"the stale favorite resent with its category generation alone changed"} {
		t.Run("a wrong base on "+name, func(t *testing.T) {
			wrong := slices.Clone(cases)
			i := slices.IndexFunc(wrong, func(c goldenCase) bool { return c.Name == name })
			if i < 0 {
				t.Fatalf("operations.json holds no case %q", name)
			}
			var o statewire.Operation
			if err := json.Unmarshal(wrong[i].JSON, &o); err != nil {
				t.Fatal(err)
			}
			o.Bases = baseRevision(*o.Bases.BaseRevision - 1)
			raw, err := json.Marshal(o)
			if err != nil {
				t.Fatal(err)
			}
			wrong[i].JSON = raw
			problems, _, _, _ := intentProblems(t, wrong)
			if !slices.ContainsFunc(problems, func(p string) bool {
				return strings.HasPrefix(p, name+": the resend after its stale answer is not based")
			}) {
				t.Errorf("with its base %d, %q breaks nothing: %v", *o.Bases.BaseRevision, name, problems)
			}
		})
	}
}

// opBinding is what the bridge holds for an operation ID: the intent bytes,
// the scope and the category generation the request that bound it carried;
// the category generation that admitted it, zero for an ID a stale answer
// bound; its committed receipt, nil while it keeps none; ended once
// reconciling it showed it never committed, its pending path over; and
// expired once its committed receipt is past the days it is answered again.
type opBinding struct {
	intent   string
	scope    statewire.Scope
	bound    int64
	admitted int64
	receipt  *statewire.Receipt
	ended    bool
	expired  bool
}

// opBridge is the operation rules PROTOCOL.md states, test-local, one
// member's records beside the authority's: the scopes' category generations,
// the IDs the member's requests named and those it bound, the authority's
// commits by ID, the favorites document once known and its revision, the
// changes feed's last sequence and its entries, the outbox of admitted work
// not yet committed, the head the two bridges agree is published, and
// whether the authority can be asked.
type opBridge struct {
	scopes           map[statewire.Scope]int64
	seen             map[string]bool
	bound            map[string]*opBinding
	authority        map[string]statewire.Receipt
	authorityExpired map[string]bool
	doc              *statewire.Favorites
	revision         int64
	sequence         int64
	feed             []string
	outbox           []string
	published        int64
	reachable        bool
}

func newOpBridge() *opBridge {
	return &opBridge{scopes: map[statewire.Scope]int64{}, seen: map[string]bool{}, bound: map[string]*opBinding{},
		authority: map[string]statewire.Receipt{}, authorityExpired: map[string]bool{}, reachable: true}
}

func (b *opBridge) clone() *opBridge {
	c := *b
	c.scopes, c.seen, c.authority, c.authorityExpired = maps.Clone(b.scopes), maps.Clone(b.seen), maps.Clone(b.authority), maps.Clone(b.authorityExpired)
	c.bound = map[string]*opBinding{}
	for id, bd := range b.bound {
		copied := *bd
		c.bound[id] = &copied
	}
	if b.doc != nil {
		doc := *b.doc
		c.doc = &doc
	}
	c.feed, c.outbox = slices.Clone(b.feed), slices.Clone(b.outbox)
	return &c
}

// sameState says whether two models hold the same state, the IDs their
// requests named aside.
func sameState(a, b *opBridge) bool {
	x, y := *a, *b
	x.seen, y.seen = nil, nil
	return reflect.DeepEqual(x, y)
}

// opAnswer is what the bridge answers a request: the step of the order that
// decided it, a status and a receipt or an error code; held (no status) while
// what it would answer is not established, and expired (no status) for an ID
// whose committed receipt is past the days it is answered again.
type opAnswer struct {
	rule    string
	status  int
	receipt *statewire.Receipt
	code    string
}

func pendingAnswer(rule, id string) opAnswer {
	return opAnswer{rule: rule, status: 202, receipt: &statewire.Receipt{OperationID: id, State: statewire.ReceiptPending}}
}

// request is the order PROTOCOL.md states once the caller is authorized:
// the ID first, then the generations, then the ordinary rules.
func (b *opBridge) request(o statewire.Operation) opAnswer {
	b.seen[o.OperationID] = true
	bd := b.bound[o.OperationID]
	scope := o.Scope
	if bd != nil {
		scope = bd.scope
	}
	now := b.scopes[scope]
	switch {
	case bd != nil && bd.intent != o.Intent:
		return opAnswer{rule: "conflict", status: 409, code: statewire.CodeOperationIDConflict}
	case bd != nil && bd.scope != o.Scope:
		return opAnswer{rule: "scope-mismatch", status: 400, code: "bad_request"}
	case bd != nil && bd.expired:
		return opAnswer{rule: "expired"}
	case bd != nil && bd.receipt != nil:
		if *bd.receipt.Sequence > b.published {
			return opAnswer{rule: "held"}
		}
		r := *bd.receipt
		return opAnswer{rule: "receipt", status: 200, receipt: &r}
	case bd != nil && bd.ended:
		return opAnswer{rule: "reconciled-reset", status: 410, code: statewire.CodeStateReset}
	case bd != nil && bd.admitted != 0 && bd.admitted == now:
		return pendingAnswer("pending", o.OperationID)
	case bd != nil && bd.admitted != 0:
		return b.reconcile(o.OperationID)
	case bd != nil && (bd.bound != now || o.CategoryGeneration != now):
		return opAnswer{rule: "stale-reset", status: 410, code: statewire.CodeStateReset}
	case bd == nil && o.CategoryGeneration != now:
		return opAnswer{rule: "unseen-reset", status: 410, code: statewire.CodeStateReset}
	}
	return b.ordinary(o, bd)
}

// reconcile settles work pending since a category generation that is gone
// with the authority, by its ID: a commit there stands and is answered, its
// original receipt, once its publication is verified, the member's record
// then committed; nothing is answered, reset or committed while the
// authority cannot be asked or the commit's publication is not verified; and
// only work the authority shows never committed is reset, its pending path
// ended and its outbox entry dropped.
func (b *opBridge) reconcile(id string) opAnswer {
	if !b.reachable {
		return opAnswer{rule: "held"}
	}
	r, committed := b.authority[id]
	if !committed {
		b.bound[id].ended = true
		b.outbox = slices.DeleteFunc(b.outbox, func(x string) bool { return x == id })
		return opAnswer{rule: "reconciled-reset", status: 410, code: statewire.CodeStateReset}
	}
	if b.authorityExpired[id] {
		b.bound[id].receipt, b.bound[id].admitted, b.bound[id].expired = nil, 0, true
		b.outbox = slices.DeleteFunc(b.outbox, func(x string) bool { return x == id })
		return opAnswer{rule: "expired"}
	}
	if *r.Sequence > b.published {
		return opAnswer{rule: "held"}
	}
	b.bound[id].receipt = &r
	b.outbox = slices.DeleteFunc(b.outbox, func(x string) bool { return x == id })
	return opAnswer{rule: "reconciled", status: 200, receipt: &r}
}

// ordinary is the alias, revision and operation rules once the ID's checks
// pass: a favorites base that is not the document's revision is 409 stale,
// which binds the ID with no receipt; otherwise the operation is admitted at
// its category's generation now, its ID bound and its work in the outbox,
// 202 pending.
func (b *opBridge) ordinary(o statewire.Operation, bd *opBinding) opAnswer {
	if bd == nil {
		bd = &opBinding{intent: o.Intent, scope: o.Scope, bound: o.CategoryGeneration}
		b.bound[o.OperationID] = bd
	}
	if o.Scope == statewire.ScopeFavorites && b.revision != 0 && (o.Bases.BaseRevision == nil || *o.Bases.BaseRevision != b.revision) {
		return opAnswer{rule: "ordinary", status: 409, code: "stale"}
	}
	bd.admitted = b.scopes[o.Scope]
	b.outbox = append(b.outbox, o.OperationID)
	return pendingAnswer("ordinary", o.OperationID)
}

// commit is the authority's commit of an admitted operation at receipt r,
// which it refuses, answering why, where the operation was never admitted,
// the category generation that admitted it is not its scope's now, it was
// committed before, or r is not the next revision and sequence; ack says
// whether the member that admitted it hears of it, its record then
// committed and its outbox entry gone, which a lost acknowledgement leaves
// pending until reconciling it. Work whose pending path a reset ended was
// admitted at a generation that is gone, so the second refusal covers it.
func (b *opBridge) commit(t *testing.T, r statewire.Receipt, ack bool) string {
	t.Helper()
	bd := b.bound[r.OperationID]
	_, before := b.authority[r.OperationID]
	nextRevision := b.revision == 0 || *r.Revision == b.revision+1 || (b.doc == nil && *r.Revision == b.revision)
	switch {
	case bd == nil || bd.admitted == 0:
		return "it was never admitted"
	case bd.admitted != b.scopes[bd.scope]:
		return "the category generation that admitted it is gone"
	case before || bd.receipt != nil:
		return "it was committed before"
	case r.State != statewire.ReceiptCommitted || !nextRevision || (b.sequence != 0 && *r.Sequence != b.sequence+1):
		return "it is not the next revision and sequence"
	}
	if bd.scope == statewire.ScopeFavorites && b.doc != nil {
		next := applyFavorite(t, *b.doc, statewire.Operation{OperationID: r.OperationID, Scope: bd.scope, Intent: bd.intent}, r)
		b.doc = &next
	}
	b.authority[r.OperationID] = r
	b.revision, b.sequence = *r.Revision, *r.Sequence
	b.feed = append(b.feed, r.OperationID)
	if ack {
		b.bound[r.OperationID].receipt = &r
		b.outbox = slices.DeleteFunc(b.outbox, func(x string) bool { return x == r.OperationID })
	}
	return ""
}

// expire is the end of the days a committed receipt is answered again: the
// bridge keeps neither the receipt nor the admission, and keeps that it
// expired.
func (b *opBridge) expire(id string) {
	b.authorityExpired[id] = true
	if bd := b.bound[id]; bd != nil && bd.receipt != nil {
		bd.receipt, bd.admitted, bd.expired = nil, 0, true
	}
}

// runOperations runs operations.json through the model in order: each
// answer the golden gives a request is held to the model's, its status and
// its receipt or code; a request the golden shows no answer to is one the
// model admitted; a commit the golden records, as an answer or apart, is
// the model's commit of it, published as the golden discloses it; a stale
// answer's document and each favorites read are the document the model's
// commits made, the first stale answer telling the model the document its
// revision names. after, where given, is called once each case and its
// answer are run, with the last of them and the model, and stops the run
// when it answers false. It answers the step of the order that decided each
// request, counted.
func runOperations(t *testing.T, after func(c goldenCase, b *opBridge) bool) map[string]int {
	t.Helper()
	cases := loadCases(t, "operations.json")
	b := newOpBridge()
	ruled := map[string]int{}
	for i := 0; i < len(cases); i++ {
		c := cases[i]
		switch c.Type {
		case "Membership":
			var m statewire.Membership
			if err := json.Unmarshal(c.JSON, &m); err != nil {
				t.Fatal(err)
			}
			for _, e := range m.Categories {
				b.scopes[e.Scope] = e.Generation
			}
		case "Favorites":
			var got statewire.Favorites
			if err := json.Unmarshal(c.JSON, &got); err != nil {
				t.Fatal(err)
			}
			if b.doc == nil || !reflect.DeepEqual(sortedFavorites(got), sortedFavorites(*b.doc)) {
				t.Errorf("%s: read %+v, the commits made %+v", c.Name, got, b.doc)
			}
		case "Receipt":
			var r statewire.Receipt
			if err := json.Unmarshal(c.JSON, &r); err != nil {
				t.Fatal(err)
			}
			if why := b.commit(t, r, true); why != "" {
				t.Errorf("%s: the golden records a commit the model refuses: %s", c.Name, why)
			}
			b.published = b.sequence
		case "Operation":
			var o statewire.Operation
			if err := json.Unmarshal(c.JSON, &o); err != nil {
				t.Fatal(err)
			}
			ans := b.request(o)
			ruled[ans.rule]++
			if i+1 == len(cases) || !answers(cases[i+1], o.OperationID) {
				if ans.status != 202 {
					t.Errorf("%s: the golden shows no answer, and the model answers %+v rather than admitting it", c.Name, ans)
				}
				break
			}
			i++
			next := cases[i]
			var receipt statewire.Receipt
			if next.Type == "Receipt" && json.Unmarshal(next.JSON, &receipt) == nil && ans.status == 202 &&
				receipt.State == statewire.ReceiptCommitted {
				if why := b.commit(t, receipt, true); why != "" {
					t.Errorf("%s: the golden commits it at once, the model refuses: %s", next.Name, why)
				}
				b.published = b.sequence
				ans = opAnswer{rule: ans.rule, status: 200, receipt: b.bound[o.OperationID].receipt}
			}
			checkOpAnswer(t, c.Name, next, ans, b)
		}
		if after != nil && !after(cases[i], b) {
			break
		}
	}
	return ruled
}

// answers says whether a golden case answers the request for an operation
// ID: an error, a stale answer or a receipt that names it.
func answers(c goldenCase, id string) bool {
	switch c.Type {
	case "envelope", "Stale[Favorites]":
		return true
	case "Receipt":
		var r statewire.Receipt
		return json.Unmarshal(c.JSON, &r) == nil && r.OperationID == id
	}
	return false
}

// checkOpAnswer holds the golden's answer to request name to the model's: its
// status and its receipt or its code; a stale answer's document is the
// model's, or tells the model the document where it does not hold one yet.
func checkOpAnswer(t *testing.T, name string, next goldenCase, ans opAnswer, b *opBridge) {
	t.Helper()
	switch next.Type {
	case "Receipt":
		var got statewire.Receipt
		if err := json.Unmarshal(next.JSON, &got); err != nil {
			t.Fatal(err)
		}
		if ans.receipt == nil || next.Status != ans.status || !reflect.DeepEqual(got, *ans.receipt) {
			t.Errorf("%s: answered %d %s, the model answers %+v (%s)", name, next.Status, next.JSON, ans, ans.rule)
		}
	case "Stale[Favorites]":
		var s statewire.Stale[statewire.Favorites]
		if err := json.Unmarshal(next.JSON, &s); err != nil {
			t.Fatal(err)
		}
		switch {
		case next.Status != 409 || ans.status != 409 || ans.code != s.Error:
			t.Errorf("%s: answered %d %s, the model answers %+v (%s)", name, next.Status, s.Error, ans, ans.rule)
		case b.doc == nil && s.Server.Revision == b.revision:
			doc := s.Server
			b.doc = &doc
		case b.doc == nil || !reflect.DeepEqual(sortedFavorites(s.Server), sortedFavorites(*b.doc)):
			t.Errorf("%s: its stale answer carries %+v, the commits made %+v", name, s.Server, b.doc)
		}
	default:
		var env envelope
		if err := json.Unmarshal(next.JSON, &env); err != nil {
			t.Fatal(err)
		}
		if next.Status != ans.status || env.Error != ans.code {
			t.Errorf("%s: answered %d %s, the model answers %+v (%s)", name, next.Status, env.Error, ans, ans.rule)
		}
	}
}

// operationsByName is operations.json's requests by case name.
func operationsByName(t *testing.T) map[string]statewire.Operation {
	t.Helper()
	out := map[string]statewire.Operation{}
	for _, c := range loadCases(t, "operations.json") {
		if c.Type == "Operation" {
			var o statewire.Operation
			if err := json.Unmarshal(c.JSON, &o); err != nil {
				t.Fatal(err)
			}
			out[c.Name] = o
		}
	}
	return out
}

// runUntil is the model once runOperations has run the case named name
// and its answer.
func runUntil(t *testing.T, name string) *opBridge {
	t.Helper()
	var at *opBridge
	runOperations(t, func(c goldenCase, b *opBridge) bool {
		if c.Name == name {
			at = b.clone()
		}
		return at == nil
	})
	if at == nil {
		t.Fatalf("operations.json holds no case %q", name)
	}
	return at
}

// TestAnOperationIsCheckedByItsIDBeforeItsCategory runs operations.json
// through the model of the order PROTOCOL.md states once the caller is
// authorized, the operationId first within the link's generation: other
// intent bytes under a bound ID conflict; the same bytes under a committed
// receipt kept answer it, published; under work pending at the generation
// that admitted it, pending; under work pending since a generation that is
// gone, what reconciling it with the authority shows, a reset for work
// never committed (no receipt names it after its admission, the favorites
// read holds nothing of it, and the next commit is the one after the last
// commit before it); under an ID a stale answer bound with no receipt, a
// reset where the generation it was bound at or the one it carries is not
// current; an ID not seen before, a reset where the one it carries is not;
// and only then the ordinary rules. A commit of the pending work, otherwise
// the next revision and sequence, is refused when the category moves, once
// it is resumed and after each resend, and changes nothing; at the
// generation that admitted it, it commits. Requests that differ in their
// category generation alone decode, as the declared type reads them, to two
// values.
func TestAnOperationIsCheckedByItsIDBeforeItsCategory(t *testing.T) {
	byName := operationsByName(t)
	for _, pair := range [][2]string{
		{"the pending favorite resent as it was", "the pending favorite resent with its category generation alone changed"},
		{"the stale favorite resent with its base refreshed", "the stale favorite resent with its category generation alone changed"},
		{"a favorite made offline before the pause", "a favorite made after the resume"},
	} {
		a, b := byName[pair[0]], byName[pair[1]]
		a.OperationID, a.Intent, b.OperationID, b.Intent = "", "", "", ""
		if reflect.DeepEqual(a, b) {
			t.Errorf("%q and %q decode alike but for their ID and intent: the declared operation cannot tell their category generations apart",
				pair[0], pair[1])
		}
	}

	attempt := committed(op18, big5, 505)
	attempts := 0
	ruled := runOperations(t, func(c goldenCase, b *opBridge) bool {
		switch c.Name {
		case "it is pending":
			if why := b.clone().commit(t, attempt, true); why != "" {
				t.Errorf("at the generation that admitted it, its commit is refused: %s", why)
			}
		case "the favorites are paused", "the favorites are resumed", "work never committed at a generation that is gone is reset",
			"the changed generation does not make it current":
			before := b.clone()
			if why := b.commit(t, attempt, true); why != "the category generation that admitted it is gone" || !sameState(b, before) {
				t.Errorf("after %s: a commit of the pending favorite is %q, and the model changed: %v", c.Name, why, !sameState(b, before))
			}
			attempts++
		case "the favorites are as the last commit left them":
			if _, ok := b.authority[op18]; ok || b.bound[op18].receipt != nil || b.revision != big4 || b.sequence != 504 {
				t.Errorf("the authority holds %v for the pending favorite, at %d and %d", b.authority[op18], b.revision, b.sequence)
			}
		}
		return true
	})
	if attempts != 4 {
		t.Errorf("%d commits attempted, want 4", attempts)
	}
	if want := map[string]int{"conflict": 2, "receipt": 3, "pending": 1, "reconciled-reset": 2, "stale-reset": 2,
		"unseen-reset": 1, "ordinary": 10}; !maps.Equal(ruled, want) {
		t.Errorf("the order decided %v, want operations.json's %v", ruled, want)
	}
	paused := false
	for _, c := range loadCases(t, "operations.json") {
		var r statewire.Receipt
		paused = paused || c.Name == "the favorites are paused"
		if c.Type == "Receipt" && json.Unmarshal(c.JSON, &r) == nil &&
			(r.OperationID == op16 || r.OperationID == op19 || (r.OperationID == op18 && paused)) {
			t.Errorf("%s: a receipt names %s", c.Name, r.OperationID)
		}
	}
}

// TestAStaleBoundIDIsResetWhereEitherGenerationIsNotCurrent: a favorite
// whose base moved is answered 409 stale before the favorites are paused,
// which binds its ID, its bytes and the generation it carried with no
// receipt; once they are resumed, its resend with the base refreshed is 410
// state_reset with the generation it carried and with that generation
// alone changed to the resumed one, each from the same state, and leaves its
// binding, the document, the changes feed and the outbox as they were;
// other bytes under its ID conflict first; and at the generation it was
// bound at, before the pause, the same resend reaches the ordinary rules
// and is admitted, while its resend carrying the resumed generation there,
// the bound generation current and the carried one not, is 410
// state_reset and changes nothing.
func TestAStaleBoundIDIsResetWhereEitherGenerationIsNotCurrent(t *testing.T) {
	byName := operationsByName(t)
	resumed := runUntil(t, "the favorites are as the last commit left them")
	want := opBinding{intent: byName["a favorite made against a base that moved before the pause"].Intent,
		scope: statewire.ScopeFavorites, bound: big1}
	if bd := resumed.bound[op19]; bd == nil || *bd != want || resumed.scopes[statewire.ScopeFavorites] != big3 {
		t.Fatalf("the stale favorite's binding once resumed is %+v, want %+v", bd, want)
	}
	for _, name := range []string{"the stale favorite resent with its base refreshed",
		"the stale favorite resent with its category generation alone changed"} {
		t.Run(name, func(t *testing.T) {
			b := resumed.clone()
			ans := b.request(byName[name])
			if ans.status != 410 || ans.code != statewire.CodeStateReset || ans.receipt != nil || !sameState(b, resumed) {
				t.Errorf("answered %+v (%s); the model changed: %v", ans, ans.rule, !sameState(b, resumed))
			}
		})
	}
	t.Run("other intent bytes under its ID conflict first", func(t *testing.T) {
		b := resumed.clone()
		ans := b.request(byName["the stale favorite's ID with other intent bytes"])
		if ans.status != 409 || ans.code != statewire.CodeOperationIDConflict || !sameState(b, resumed) {
			t.Errorf("answered %+v (%s)", ans, ans.rule)
		}
	})
	t.Run("at the generation it was bound at, the ordinary rules admit it", func(t *testing.T) {
		b := runUntil(t, "its base is stale")
		ans := b.request(byName["the stale favorite resent with its base refreshed"])
		if ans.rule != "ordinary" || ans.status != 202 || b.bound[op19].admitted != big1 || !slices.Contains(b.outbox, op19) {
			t.Errorf("answered %+v (%s), its binding %+v", ans, ans.rule, b.bound[op19])
		}
	})
	t.Run("at the generation it was bound at, a resend carrying another generation is reset", func(t *testing.T) {
		b := runUntil(t, "its base is stale")
		before := b.clone()
		ans := b.request(byName["the stale favorite resent with its category generation alone changed"])
		if ans.status != 410 || ans.code != statewire.CodeStateReset || ans.receipt != nil || !sameState(b, before) {
			t.Errorf("answered %+v (%s); the model changed: %v", ans, ans.rule, !sameState(b, before))
		}
	})
}

// TestPendingWorkWhoseGenerationIsGoneIsReconciledBeforeItIsReset: work
// admitted and pending before the favorites are paused is reconciled by its
// ID with the authority once they are resumed. Where the authority never
// committed it, its resend as it was and its resend with the resumed
// generation are each 410 state_reset from the same state, no receipt, no
// document, feed or binding change, its admission kept, its pending path
// ended and its outbox entry dropped, so a resend after it is 410 again,
// from the same state, even while the authority cannot be asked; and other
// bytes under its ID conflict first. Where the authority committed it before
// the pause and the acknowledgement was lost, the member that heard it and
// the one that did not both answer the original 200 receipt once its
// publication is verified, the second's record then committed and its
// outbox entry dropped, nothing applied twice; while its publication is not
// verified, or the authority cannot be asked, neither answers, resets nor
// commits it again.
func TestPendingWorkWhoseGenerationIsGoneIsReconciledBeforeItIsReset(t *testing.T) {
	byName := operationsByName(t)
	resends := []string{"the pending favorite resent as it was", "the pending favorite resent with its category generation alone changed"}
	resumed := runUntil(t, "the favorites are as the last commit left them")
	for _, name := range resends {
		t.Run("never committed: "+name, func(t *testing.T) {
			b := resumed.clone()
			ans := b.request(byName[name])
			want := resumed.clone()
			want.bound[op18].ended = true
			want.outbox = slices.DeleteFunc(want.outbox, func(x string) bool { return x == op18 })
			if ans.status != 410 || ans.code != statewire.CodeStateReset || ans.receipt != nil || !sameState(b, want) ||
				b.bound[op18].admitted != big1 {
				t.Errorf("answered %+v (%s), its binding %+v", ans, ans.rule, b.bound[op18])
			}
			b.reachable = false
			settled := b.clone()
			if again := b.request(byName[name]); again.status != 410 || again.code != statewire.CodeStateReset || !sameState(b, settled) {
				t.Errorf("answered again while the authority cannot be asked %+v (%s)", again, again.rule)
			}
		})
	}
	t.Run("other intent bytes under its ID conflict first", func(t *testing.T) {
		b := resumed.clone()
		o := byName[resends[1]]
		o.Intent = intentOf(t, trackIntent(statewire.ActionFavorite, keyX, evidence(big4, t6)))
		if ans := b.request(o); ans.status != 409 || ans.code != statewire.CodeOperationIDConflict || !sameState(b, resumed) {
			t.Errorf("answered %+v (%s)", ans, ans.rule)
		}
	})

	r18 := committed(op18, big5, 505)
	pending := runUntil(t, "it is pending")
	lost, heard := pending.clone(), pending.clone()
	if why, also := lost.commit(t, r18, false), heard.commit(t, r18, true); why != "" || also != "" {
		t.Fatalf("the authority's commit before the pause is refused: %s %s", why, also)
	}
	for _, m := range []*opBridge{lost, heard} {
		m.scopes[statewire.ScopeFavorites] = big3 // paused, then resumed
	}
	for _, member := range []struct {
		name string
		b    *opBridge
	}{{"the member that did not hear the commit", lost}, {"the member that heard it", heard}} {
		for _, name := range resends {
			t.Run(member.name+", published: "+name, func(t *testing.T) {
				b := member.b.clone()
				b.published = 505
				before := b.clone()
				ans := b.request(byName[name])
				if ans.status != 200 || ans.receipt == nil || !reflect.DeepEqual(*ans.receipt, r18) ||
					!reflect.DeepEqual(b.bound[op18].receipt, &r18) || slices.Contains(b.outbox, op18) || !reflect.DeepEqual(b.doc, before.doc) ||
					b.sequence != before.sequence || !slices.Equal(b.feed, before.feed) || !reflect.DeepEqual(b.authority, before.authority) {
					t.Errorf("answered %+v (%s), its record %+v, the outbox %v", ans, ans.rule, b.bound[op18], b.outbox)
				}
				if again := b.request(byName[name]); again.rule != "receipt" || !reflect.DeepEqual(again.receipt, &r18) {
					t.Errorf("answered again %+v (%s)", again, again.rule)
				}
			})
			t.Run(member.name+", publication not verified: "+name, func(t *testing.T) {
				b := member.b.clone()
				before := b.clone()
				if ans := b.request(byName[name]); ans.rule != "held" || ans.status != 0 || !sameState(b, before) {
					t.Errorf("answered %+v (%s)", ans, ans.rule)
				}
				if why := b.commit(t, r18, true); why == "" || !sameState(b, before) {
					t.Errorf("committed again while its publication is not verified")
				}
			})
		}
	}
	t.Run("the authority cannot be asked", func(t *testing.T) {
		b := lost.clone()
		b.published, b.reachable = 505, false
		before := b.clone()
		for _, name := range resends {
			if ans := b.request(byName[name]); ans.rule != "held" || ans.status != 0 || !sameState(b, before) {
				t.Errorf("%s: answered %+v (%s)", name, ans, ans.rule)
			}
		}
	})
}

// TestAnExpiredReceiptIsNeverAReceiptlessResend: once the committed
// receipts of a favorite committed before the pause and of one committed
// after the resume are past the days they are answered again, their resends,
// as they were, with the resumed generation, or with the base refreshed to
// the document's revision, are neither an ID not seen before nor one a stale
// answer bound: none reaches the ordinary rules or a reset, and none changes
// the bridge.
func TestAnExpiredReceiptIsNeverAReceiptlessResend(t *testing.T) {
	byName := operationsByName(t)
	end := runUntil(t, "it is committed after the last commit")
	end.expire(op1)
	end.expire(op17)
	refreshed := byName["a favorite made after the resume"]
	refreshed.Bases = baseRevision(end.revision)
	for name, o := range map[string]statewire.Operation{
		"the committed favorite resent as it was":                                  byName["the committed favorite resent as it was"],
		"the committed favorite resent with its category generation alone changed": byName["the committed favorite resent with its category generation alone changed"],
		"a favorite made after the resume":                                         byName["a favorite made after the resume"],
		"a favorite made after the resume, its base refreshed":                     refreshed,
	} {
		t.Run(name, func(t *testing.T) {
			b := end.clone()
			if ans := b.request(o); ans.rule != "expired" || ans.status != 0 || !sameState(b, end) {
				t.Errorf("answered %+v (%s)", ans, ans.rule)
			}
		})
	}

	// Changed intent bytes after expiry still conflict first (409 operation_id_conflict, no state change).
	t.Run("changed_bytes_after_expiry_conflict_first", func(t *testing.T) {
		b := end.clone()
		changed := byName["a favorite made after the resume"]
		changed.Intent = intentOf(t, trackIntent(statewire.ActionFavorite, keyX, evidence(big4, t6)))
		if ans := b.request(changed); ans.status != 409 || ans.code != statewire.CodeOperationIDConflict || !sameState(b, end) {
			t.Errorf("changed bytes after expiry = %+v, want 409 operation_id_conflict", ans)
		}
		changedScope := changed
		changedScope.Scope = statewire.ScopePlaylists
		if ans := b.request(changedScope); ans.status != 409 || ans.code != statewire.CodeOperationIDConflict || !sameState(b, end) {
			t.Errorf("changed bytes + changed scope after expiry = %+v, want 409 conflict first", ans)
		}
	})

	// Lost acknowledgement (commit(..., false)) across category movement and the 90-day boundary:
	// authority still holds complete receipt, never discloses it after expiry, retained commit evidence
	// prevents reset or reapplication, changed bytes conflict first, distinct from never-committed (410).
	t.Run("lost_ack_across_category_movement_and_90d_expiry", func(t *testing.T) {
		r18 := committed(op18, big5, 505)
		op := byName["the pending favorite resent as it was"]
		for _, expireFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("expireFirst=%v", expireFirst), func(t *testing.T) {
				b := runUntil(t, "it is pending")
				if why := b.commit(t, r18, false); why != "" {
					t.Fatalf("commit(..., false) refused: %s", why)
				}
				b.published = 505
				// Admitted sibling never committed on authority (to contrast with 410 state_reset).
				uncommitted := op
				uncommitted.OperationID = "aaaaaaaa-1111-4111-8111-111111111111"
				uncommitted.Bases = baseRevision(b.revision)
				if ans := b.request(uncommitted); ans.status != 202 {
					t.Fatalf("admit uncommitted sibling = %+v", ans)
				}
				if expireFirst {
					b.expire(op18)
					b.scopes[statewire.ScopeFavorites] = big3
				} else {
					b.scopes[statewire.ScopeFavorites] = big3
					b.expire(op18)
				}
				if _, ok := b.authority[op18]; !ok {
					t.Fatal("authority lost committed receipt")
				}
				// Unreachable authority holds without guessing expired or reset.
				bUnreach := b.clone()
				bUnreach.reachable = false
				if ans := bUnreach.request(op); ans.rule != "held" || ans.status != 0 {
					t.Fatalf("unreachable lost-ack expired = %+v, want held", ans)
				}
				// Changed intent bytes still conflict first.
				badBytes := op
				badBytes.Intent = intentOf(t, trackIntent(statewire.ActionFavorite, keyX, evidence(big4, t6)))
				before := b.clone()
				if ans := b.request(badBytes); ans.status != 409 || ans.code != statewire.CodeOperationIDConflict || !sameState(b, before) {
					t.Fatalf("changed bytes on lost-ack expired = %+v, want 409", ans)
				}
				// Reconcile never discloses receipt (status!=200, receipt==nil) and never resets (status!=410).
				ans := b.request(op)
				if ans.rule != "expired" || ans.status != 0 || ans.receipt != nil || b.bound[op18].ended {
					t.Fatalf("lost-ack expired reconcile = %+v ended=%v, want expired without disclosure or reset", ans, b.bound[op18].ended)
				}
				// Refreshed resend at new generation cannot reapply or reset; re-commit refused.
				reapply := op
				reapply.CategoryGeneration = big3
				reapply.Bases = baseRevision(b.revision)
				afterExp := b.clone()
				if ans2 := b.request(reapply); ans2.rule != "expired" || ans2.status != 0 || !sameState(b, afterExp) {
					t.Fatalf("reapply after expired = %+v, want expired no-op", ans2)
				}
				if why := b.commit(t, r18, true); why == "" {
					t.Fatal("re-commit after expired succeeded")
				}
				// Uncommitted sibling proven never committed answers 410 state_reset and ends.
				if ansU := b.request(uncommitted); ansU.status != 410 || ansU.code != statewire.CodeStateReset || !b.bound[uncommitted.OperationID].ended {
					t.Fatalf("uncommitted sibling = %+v ended=%v, want 410 state_reset", ansU, b.bound[uncommitted.OperationID].ended)
				}
			})
		}
	})
}

// TestResendScope pins resend scope handling after authorization: changed
// intent bytes conflict first (409), then changed scope is rejected with 400
// bad_request and zero effects for both equal and unequal category counters,
// bound scope governs generation checks (neither resetting live work nor
// bypassing reconciliation), and a correct-scope resend recovers and commits.
func TestResendScope(t *testing.T) {
	byName := operationsByName(t)
	op := byName["the pending favorite resent as it was"]
	r18 := committed(op18, big5, 505)

	// 1. Live pending work: swap scope with equal and unequal counters; never resets live work; correct scope commits.
	for _, equal := range []bool{true, false} {
		t.Run(fmt.Sprintf("live_pending_equal=%v", equal), func(t *testing.T) {
			b := runUntil(t, "it is pending")
			if equal {
				b.scopes[statewire.ScopePlaylists] = b.scopes[statewire.ScopeFavorites]
			} else {
				b.scopes[statewire.ScopePlaylists] = b.scopes[statewire.ScopeFavorites] + 5
			}
			before := b.clone()
			badBoth := op
			badBoth.Scope, badBoth.Intent = statewire.ScopePlaylists, intentOf(t, trackIntent(statewire.ActionFavorite, keyX, evidence(big4, t6)))
			if ans := b.request(badBoth); ans.status != 409 || ans.code != statewire.CodeOperationIDConflict || !sameState(b, before) {
				t.Fatalf("changed bytes+scope = %+v, want 409 conflict first", ans)
			}
			swapped := op
			swapped.Scope = statewire.ScopePlaylists
			if ans := b.request(swapped); ans.status != 400 || ans.code != "bad_request" || !sameState(b, before) {
				t.Fatalf("changed scope on live work = %+v, want 400 bad_request with no effects", ans)
			}
			if ans := b.request(op); ans.status != 202 || ans.receipt == nil || ans.receipt.State != statewire.ReceiptPending {
				t.Fatalf("correct-scope resend = %+v, want 202 pending", ans)
			}
			if why := b.commit(t, r18, true); why != "" {
				t.Fatalf("commit after scope refusal failed: %s", why)
			}
		})
	}

	// 2. Old-generation pending work: swapping scope to one matching admitted must NOT bypass reconciliation.
	for _, equal := range []bool{true, false} {
		t.Run(fmt.Sprintf("reconcile_pending_equal=%v", equal), func(t *testing.T) {
			b := runUntil(t, "it is pending")
			admittedGen := b.scopes[statewire.ScopeFavorites]
			if why := b.commit(t, r18, false); why != "" {
				t.Fatalf("commit: %s", why)
			}
			b.scopes[statewire.ScopeFavorites] = big3
			if equal {
				b.scopes[statewire.ScopePlaylists] = admittedGen
			} else {
				b.scopes[statewire.ScopePlaylists] = big3 + 9
			}
			b.published = 505
			before := b.clone()
			swapped := op
			swapped.Scope = statewire.ScopePlaylists
			if ans := b.request(swapped); ans.status != 400 || ans.code != "bad_request" || !sameState(b, before) {
				t.Fatalf("swapped scope on stale-gen pending = %+v, want 400 bad_request no-op", ans)
			}
			if ans := b.request(op); ans.status != 200 || ans.receipt == nil || *ans.receipt.Revision != *r18.Revision {
				t.Fatalf("correct-scope reconcile = %+v, want 200 committed receipt", ans)
			}
		})
	}
}
