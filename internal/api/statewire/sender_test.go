package statewire_test

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/api/statewire"
)

var allChoices = []statewire.Choice{statewire.ChoiceFavorites, statewire.ChoicePlaylists, statewire.ChoiceHistory}

func senderChoices(favorites, playlists, history bool) statewire.SenderChoices {
	return statewire.SenderChoices{Favorites: yes(favorites), Playlists: yes(playlists), History: yes(history)}
}

// TestTheSenderGoldenIsItsTypes: sender.json's cases, both ways.
func TestTheSenderGoldenIsItsTypes(t *testing.T) {
	off := senderChoices(false, false, false)
	mixed := senderChoices(true, false, true)
	checkGolden(t, "sender.json", map[string]any{
		"a pending sender reads its status":           statewire.SenderStatus{Status: statewire.SenderPending, Supported: allChoices, RoutingGeneration: big1},
		"every choice disabled":                       statewire.SenderChoice{RoutingGeneration: big1, Choices: off},
		"every choice disabled qualifies":             statewire.SenderChoice{RoutingGeneration: big2, Choices: off},
		"the qualified sender reads its status":       statewire.SenderStatus{Status: statewire.SenderQualified, Supported: allChoices, RoutingGeneration: big2},
		"mixed explicit choices":                      statewire.SenderChoice{RoutingGeneration: big2, Choices: mixed},
		"a change of choices advances the generation": statewire.SenderChoice{RoutingGeneration: big3, Choices: mixed},
		"a delayed resend of the older submission":    statewire.SenderChoice{RoutingGeneration: big2, Choices: off},
		"the older submission is refused": envelope{statewire.CodeBackupRoutingStale,
			"routingGeneration is not this bridge's current routing generation; read /v1/backup/sender and resend"},
		"an identical resend at the current generation":     statewire.SenderChoice{RoutingGeneration: big3, Choices: mixed},
		"the identical resend returns the accepted choices": statewire.SenderChoice{RoutingGeneration: big3, Choices: mixed},
		"a bridge without history reads its status":         statewire.SenderStatus{Status: statewire.SenderPending, Supported: allChoices[:2], RoutingGeneration: 12},
		"every refused choice set is a bad request": envelope{"bad_request",
			"choices must hold true or false for every choice this bridge supports, and nothing else"},
	})
}

// senderRefusal is the rule PROTOCOL.md states for a sender's choices: an
// explicit true or false for every choice the bridge supports and no other
// key, so an omitted choice is told from a false one. It answers the
// golden's word for the first rule a choice set breaks, or "" for none.
func senderRefusal(raw []byte, supported []statewire.Choice) string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var c statewire.SenderChoice
	if dec.Decode(&c) != nil {
		return "unknown"
	}
	given := []struct {
		choice statewire.Choice
		value  *bool
	}{
		{statewire.ChoiceFavorites, c.Choices.Favorites},
		{statewire.ChoicePlaylists, c.Choices.Playlists},
		{statewire.ChoiceHistory, c.Choices.History},
	}
	for _, g := range given {
		if g.value != nil && !slices.Contains(supported, g.choice) {
			return "unsupported"
		}
	}
	for _, g := range given {
		if g.value == nil && slices.Contains(supported, g.choice) {
			return "omitted"
		}
	}
	return ""
}

// TestEachRefusedChoiceSetBreaksTheRuleItIsRefusedFor: every request of
// sender.json is refused exactly when the rule refuses it, for the reason
// its case names, against the choices its bridge supports.
func TestEachRefusedChoiceSetBreaksTheRuleItIsRefusedFor(t *testing.T) {
	for _, c := range loadCases(t, "sender.json") {
		if c.Type != "SenderChoice" || c.Status != 0 {
			continue
		}
		supported := allChoices
		if c.Supported != nil {
			supported = nil
			for _, s := range c.Supported {
				supported = append(supported, statewire.Choice(s))
			}
		}
		if got := senderRefusal(c.JSON, supported); got != c.Refused {
			t.Errorf("%s: the rule says %q, the golden %q", c.Name, got, c.Refused)
		}
	}
}

// TestTheSenderGoldenAdvancesOnlyOnAChange runs sender.json's accepted
// requests through the rule PROTOCOL.md states: a generation that is not
// the current one is refused, backup_routing_stale, with no effect; a
// pending bearer's first accepted choices, and any change of choices,
// advance the generation; the same choices at the current generation
// answer them as they stand. Each answer must be the case after it.
func TestTheSenderGoldenAdvancesOnlyOnAChange(t *testing.T) {
	cases := loadCases(t, "sender.json")
	var status statewire.SenderStatus
	if err := json.Unmarshal(cases[0].JSON, &status); err != nil {
		t.Fatal(err)
	}
	gen, pending := status.RoutingGeneration, status.Status == statewire.SenderPending
	var held statewire.SenderChoices
	checked := 0
	for i, c := range cases[:len(cases)-1] {
		if c.Type != "SenderChoice" || c.Status != 0 || c.Refused != "" {
			continue
		}
		var req statewire.SenderChoice
		if err := json.Unmarshal(c.JSON, &req); err != nil {
			t.Fatal(err)
		}
		next := cases[i+1]
		var want any
		switch {
		case req.RoutingGeneration != gen:
			want = envelope{Error: statewire.CodeBackupRoutingStale}
		default:
			if pending || !reflect.DeepEqual(req.Choices, held) {
				gen, pending, held = gen+1, false, req.Choices
			}
			want = statewire.SenderChoice{RoutingGeneration: gen, Choices: held}
		}
		switch w := want.(type) {
		case envelope:
			var got envelope
			if err := json.Unmarshal(next.JSON, &got); err != nil || next.Status != 403 || got.Error != w.Error {
				t.Errorf("%s: answered %d %s, the rule refuses it %s", c.Name, next.Status, next.JSON, w.Error)
			}
		case statewire.SenderChoice:
			var got statewire.SenderChoice
			if err := json.Unmarshal(next.JSON, &got); err != nil || next.Status != 200 || !reflect.DeepEqual(got, w) {
				t.Errorf("%s: answered %d %s, the rule answers %+v", c.Name, next.Status, next.JSON, w)
			}
		}
		checked++
	}
	if checked != 4 {
		t.Fatalf("checked %d accepted requests, want sender.json's 4", checked)
	}
}
