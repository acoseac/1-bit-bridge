package statewire_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/api/statewire"
)

func op(id, origin string, scope statewire.Scope, intent string, bases statewire.Bases, candidates ...statewire.Slot) statewire.Operation {
	o := statewire.Operation{OperationID: id, Origin: origin, LinkGeneration: 7, Epoch: epoch, Scope: scope, Intent: intent, Bases: bases}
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
	i1 := intentOf(t, trackIntent(statewire.ActionFavorite, keyA, evidence(big1, t1)))
	o1 := op(op1, hostedID, statewire.ScopeFavorites, i1, baseRevision(big1))
	i6 := intentOf(t, trackIntent(statewire.ActionFavorite, keyB, evidence(big1, t5)))
	pending := statewire.Receipt{OperationID: op1, State: statewire.ReceiptPending}
	checkGolden(t, "operations.json", map[string]any{
		"a favorite made against its base":                   o1,
		"the favorite is pending":                            pending,
		"a resend while pending":                             o1,
		"the resend while pending is still pending":          pending,
		"the favorite is committed":                          committed(op1, big2, 501),
		"a resend after the answer was lost":                 o1,
		"the lost answer's resend gets the original receipt": committed(op1, big2, 501),
		"a playlist created": op(op2, hostedID, statewire.ScopePlaylists, intentOf(t, playlistIntent(statewire.ActionCreatePlaylist,
			plP, "Night drive", evidence(26, t2), slot(s1, keyA), slot(s2, keyX))), statewire.Bases{}),
		"an edit that depends on the creation": op(op3, hostedID, statewire.ScopePlaylists, intentOf(t, playlistIntent(statewire.ActionEditPlaylist,
			plP, "", evidence(26, t3, op2), slot(s1, keyA), slot(s2, keyX), slot(s3, keyB), slot(s4, keyX))),
			playlistBases(1, 1), slot(s1, keyA), slot(s2, keyX), slot(s3, keyB), slot(s4, keyX)),
		"a track removed": op(op4, hostedID, statewire.ScopeFavorites,
			intentOf(t, trackIntent(statewire.ActionUnfavorite, keyA, evidence(big2, t3))), baseRevision(big2)),
		"an album removed": op(op5, hostedID, statewire.ScopeFavorites,
			intentOf(t, albumIntent(statewire.ActionUnfavorite, spaces, evidence(big2, t4))), baseRevision(big2)),
		"the track's removal is committed":                      committed(op4, big3, 502),
		"the album's removal is committed in the same revision": committed(op5, big3, 503),
		"a favorite made against a base that moved":             op(op6, hostedID, statewire.ScopeFavorites, i6, baseRevision(big1)),
		"the moved base is stale": statewire.Stale[statewire.Favorites]{Error: "stale",
			Message: "baseRevision is not the favorites' current revision; merge server and resend",
			Server: statewire.Favorites{Revision: big3, Tracks: []statewire.FavoriteTrack{}, Albums: []statewire.FavoriteAlbum{},
				Tombstones:      []statewire.TrackRemoval{{RecordingKey: keyA, Removal: statewire.Removal{RemovedAt: t3, RemovalRevision: i64(big3), Operation: op4}}},
				AlbumTombstones: []statewire.AlbumRemoval{{AlbumKey: spaces, Removal: statewire.Removal{RemovedAt: t4, RemovalRevision: i64(big3), Operation: op5}}}}},
		"the resend after the merge": op(op6, hostedID, statewire.ScopeFavorites, i6, baseRevision(big3)),
		"the resend is accepted":     committed(op6, big4, 504),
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
	if len(ops) != 17 {
		t.Fatalf("%d operations, want the goldens' 17", len(ops))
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
// byte for byte, on every resend; a resend after a stale answer carries
// the returned document's revision as its base; an operation depends only
// on operations sent before it; a receipt never goes back from committed
// and, once committed, is the original on every resend; and the
// committed sequences rise, two removals coalesced into one revision
// keeping a sequence each.
func TestAnOperationKeepsItsIntentBytesAndItsReceipt(t *testing.T) {
	intents := map[string]string{}
	receipts := map[string]statewire.Receipt{}
	var staleRevision *int64
	var lastSequence int64
	for _, c := range loadCases(t, "operations.json") {
		switch c.Type {
		case "Operation":
			var o statewire.Operation
			if err := json.Unmarshal(c.JSON, &o); err != nil {
				t.Fatal(err)
			}
			if prior, ok := intents[o.OperationID]; ok && prior != o.Intent {
				t.Errorf("%s: resent with other intent bytes", c.Name)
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
	if len(intents) != 6 || lastSequence != 504 {
		t.Errorf("%d operations and a last sequence of %d, want the golden's 6 and 504", len(intents), lastSequence)
	}
}
