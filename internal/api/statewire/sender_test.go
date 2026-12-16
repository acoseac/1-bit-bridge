package statewire_test

import (
	"bytes"
	"encoding/json"
	"maps"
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
	favorites, playlists := senderChoices(true, false, false), senderChoices(false, true, false)
	both := senderChoices(true, true, false)
	subset := statewire.SenderChoices{Favorites: yes(true), Playlists: yes(false)}
	status := func(state string, supported []statewire.Choice, at int64, choices *statewire.SenderChoices) statewire.SenderStatus {
		return statewire.SenderStatus{Status: state, Supported: supported, RoutingGeneration: at, Choices: choices}
	}
	choice := func(at int64, choices statewire.SenderChoices) statewire.SenderChoice {
		return statewire.SenderChoice{RoutingGeneration: at, Choices: choices}
	}
	stale := envelope{statewire.CodeBackupRoutingStale, discardTheChoices}
	checkGolden(t, "sender.json", map[string]any{
		"a pending sender reads its status":                               status(statewire.SenderPending, allChoices, big1, nil),
		"every choice disabled":                                           choice(big1, off),
		"every choice disabled qualifies":                                 choice(big2, off),
		"the qualified sender reads its status":                           status(statewire.SenderQualified, allChoices, big2, &off),
		"mixed explicit choices":                                          choice(big2, mixed),
		"a change of choices advances the generation":                     choice(big3, mixed),
		"a later choice disables history":                                 choice(big3, favorites),
		"the later choice advances the generation":                        choice(big4, favorites),
		"a delayed resend of the earlier enable":                          choice(big2, mixed),
		"the older submission is refused":                                 stale,
		"the sender reads the choices accepted after the refusal":         status(statewire.SenderQualified, allChoices, big4, &favorites),
		"an identical resend at the current generation":                   choice(big4, favorites),
		"the identical resend returns the accepted choices":               choice(big4, favorites),
		"a second sender reads its status":                                status(statewire.SenderPending, allChoices, big4, nil),
		"the second sender chooses playlists alone":                       choice(big4, playlists),
		"its first choices advance the generation":                        choice(big5, playlists),
		"the first sender's choices are not bound at the new generation":  status(statewire.SenderQualified, allChoices, big5, nil),
		"the first sender sends its choices again unchanged":              choice(big5, favorites),
		"unchanged choices bind without advancing the generation":         choice(big5, favorites),
		"the first sender adds playlists":                                 choice(big5, both),
		"the added choice advances the generation":                        choice(big6, both),
		"the second sender's choices are not bound at the new generation": status(statewire.SenderQualified, allChoices, big6, nil),
		"the second sender sends its choices again unchanged":             choice(big6, playlists),
		"its unchanged choices bind without advancing the generation":     choice(big6, playlists),
		"the second sender's earlier submission arrives late":             choice(big5, playlists),
		"the late submission is refused":                                  stale,
		"the first sender reads its accepted choices":                     status(statewire.SenderQualified, allChoices, big6, &both),
		"the second sender reads its accepted choices":                    status(statewire.SenderQualified, allChoices, big6, &playlists),
		"a bridge without history reads its status":                       status(statewire.SenderPending, allChoices[:2], 12, nil),
		"the choices this bridge supports":                                choice(12, subset),
		"they qualify the sender":                                         choice(13, subset),
		"the sender reads the subset it chose":                            status(statewire.SenderQualified, allChoices[:2], 13, &subset),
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

// binding is a sender's accepted choices and the routing generation they
// are bound at.
type binding struct {
	at      int64
	choices statewire.SenderChoices
}

// senderBridge is the sender rule PROTOCOL.md states, test-local: one
// bridge's routing generation, the choices it supports and each sender's
// binding, a sender being a bearer on its device.
type senderBridge struct {
	gen       int64
	supported []statewire.Choice
	bound     map[string]binding
}

func (b *senderBridge) clone() *senderBridge {
	return &senderBridge{gen: b.gen, supported: b.supported, bound: maps.Clone(b.bound)}
}

// choose answers a sender's choices: a submission at any generation but
// the current one is refused (false) and changes nothing; a sender's first
// choices, and a change of its choices, advance the generation; the same
// choices at the current generation advance nothing; and the choices are
// bound to the sender at the generation answered.
func (b *senderBridge) choose(sender string, req statewire.SenderChoice) (statewire.SenderChoice, bool) {
	if req.RoutingGeneration != b.gen {
		return statewire.SenderChoice{}, false
	}
	if prior, ok := b.bound[sender]; !ok || !reflect.DeepEqual(prior.choices, req.Choices) {
		b.gen++
	}
	b.bound[sender] = binding{at: b.gen, choices: req.Choices}
	return statewire.SenderChoice{RoutingGeneration: b.gen, Choices: req.Choices}, true
}

// status is what a sender reads of itself: pending until its first choices
// are accepted, qualified after, and its choices only while they are bound
// at the current generation.
func (b *senderBridge) status(sender string) (string, *statewire.SenderChoices) {
	bd, ok := b.bound[sender]
	switch {
	case !ok:
		return statewire.SenderPending, nil
	case bd.at != b.gen:
		return statewire.SenderQualified, nil
	}
	c := bd.choices
	return statewire.SenderQualified, &c
}

// enabled says whether choices hold true for one choice.
func enabled(choices statewire.SenderChoices, choice statewire.Choice) bool {
	v := map[statewire.Choice]*bool{statewire.ChoiceFavorites: choices.Favorites,
		statewire.ChoicePlaylists: choices.Playlists, statewire.ChoiceHistory: choices.History}[choice]
	return v != nil && *v
}

// admits says whether a sender's protected write of one choice, its header
// naming generation header, is admitted: only at the current generation,
// for a sender whose choices are bound at it and enable that choice.
func (b *senderBridge) admits(sender string, header int64, choice statewire.Choice) bool {
	bd, ok := b.bound[sender]
	return ok && header == b.gen && bd.at == b.gen && enabled(bd.choices, choice)
}

// homeSenders share one bridge in sender.json; any other sender has its own.
var homeSenders = map[string]bool{"A": true, "B": true}

// replaySenders runs sender.json's cases of a sender, in order, through a
// model bridge per bridge, which the first status read on it starts at its
// generation: each request answered by the case after it, the answer the
// model's, and each status read the model's, its choices those bound at the
// current generation. after, where given, is called after each case with the
// case and the home bridge, and stops the replay when it answers false.
func replaySenders(t *testing.T, after func(c goldenCase, home *senderBridge) bool) (statuses, requests int) {
	t.Helper()
	cases := loadCases(t, "sender.json")
	bridges := map[string]*senderBridge{}
	for i, c := range cases {
		if c.Sender == "" || c.Refused != "" || (c.Type != "SenderStatus" && (c.Type != "SenderChoice" || c.Status != 0)) {
			continue
		}
		name := c.Sender
		if homeSenders[name] {
			name = "home"
		}
		b := bridges[name]
		if c.Type == "SenderStatus" {
			var got statewire.SenderStatus
			if err := json.Unmarshal(c.JSON, &got); err != nil {
				t.Fatal(err)
			}
			if b == nil {
				b = &senderBridge{gen: got.RoutingGeneration, supported: got.Supported, bound: map[string]binding{}}
				bridges[name] = b
			}
			status, choices := b.status(c.Sender)
			if got.Status != status || got.RoutingGeneration != b.gen || !slices.Equal(got.Supported, b.supported) ||
				!reflect.DeepEqual(got.Choices, choices) {
				t.Errorf("%s: read %s at %d, supported %v, choices %+v; the rule says %s at %d, supported %v, choices %+v",
					c.Name, got.Status, got.RoutingGeneration, got.Supported, got.Choices, status, b.gen, b.supported, choices)
			}
			statuses++
		} else {
			var req statewire.SenderChoice
			if err := json.Unmarshal(c.JSON, &req); err != nil {
				t.Fatal(err)
			}
			if b == nil {
				t.Fatalf("%s: a request before its bridge's first status read", c.Name)
			}
			next := cases[i+1]
			if answer, ok := b.choose(c.Sender, req); ok {
				var got statewire.SenderChoice
				if err := json.Unmarshal(next.JSON, &got); err != nil || next.Status != 200 || !reflect.DeepEqual(got, answer) {
					t.Errorf("%s: answered %d %s, the rule answers %+v", c.Name, next.Status, next.JSON, answer)
				}
			} else {
				var got envelope
				if err := json.Unmarshal(next.JSON, &got); err != nil || next.Status != 403 || got.Error != statewire.CodeBackupRoutingStale {
					t.Errorf("%s: answered %d %s, the rule refuses it %s", c.Name, next.Status, next.JSON, statewire.CodeBackupRoutingStale)
				}
			}
			requests++
		}
		if after != nil && !after(c, bridges["home"]) {
			break
		}
	}
	return statuses, requests
}

// TestEachSendersChoicesAreBoundAtTheGenerationTheyStandAt runs sender.json,
// two senders of one bridge and a third of a bridge without history,
// through the rule PROTOCOL.md states: a first qualification or a change of
// choices advances the generation; another sender's choices then stand at
// a generation that is not current, so its status omits them and none of
// its protected writes is admitted, the new header included, until it sends
// them again unchanged at the generation it read, which binds them without
// advancing it; both bindings are then current, each admitting the writes
// its choices enable and no other; an identical resend answers the choices
// as they stand; and a submission at any other generation is refused and
// changes nothing.
func TestEachSendersChoicesAreBoundAtTheGenerationTheyStandAt(t *testing.T) {
	type write struct {
		sender string
		header int64
		choice statewire.Choice
		admit  bool
	}
	fav, pl, hist := statewire.ChoiceFavorites, statewire.ChoicePlaylists, statewire.ChoiceHistory
	writes := map[string][]write{
		"the first sender's choices are not bound at the new generation": {{"A", big5, fav, false}, {"A", big4, fav, false}},
		"the second sender's choices are not bound at the new generation": {{"B", big6, pl, false}, {"B", big5, pl, false},
			{"A", big6, fav, true}},
		"the second sender sends its choices again unchanged": {{"B", big6, pl, true}, {"B", big6, fav, false}},
		"the second sender reads its accepted choices": {{"A", big6, fav, true}, {"A", big6, pl, true}, {"A", big6, hist, false},
			{"B", big6, pl, true}, {"B", big6, fav, false}, {"B", big6, hist, false}, {"A", big5, fav, false}, {"B", big5, pl, false}},
	}
	checked := 0
	statuses, requests := replaySenders(t, func(c goldenCase, home *senderBridge) bool {
		for _, w := range writes[c.Name] {
			if got := home.admits(w.sender, w.header, w.choice); got != w.admit {
				t.Errorf("after %s: %s's %s write at %d admitted %v, want %v", c.Name, w.sender, w.choice, w.header, got, w.admit)
			}
			checked++
		}
		return true
	})
	if statuses != 10 || requests != 11 || checked != 15 {
		t.Fatalf("checked %d status reads, %d requests and %d writes, want sender.json's 10 and 11, and 15", statuses, requests, checked)
	}
}

// The instructions a refused submission of choices has carried, the two this
// contract replaces and its correction: the first has a client read the
// status and send the refused choices again, at the generation it read; the
// second has it discard the submission and send a change only with the
// user's fresh consent; the third has it discard the submission and change
// or reconfirm its choices only with the user's fresh consent.
const (
	resendTheChoices       = "routingGeneration is not this bridge's current routing generation; read /v1/backup/sender and resend"
	sendAChangeWithConsent = "routingGeneration is not this bridge's current routing generation; discard this submission, " +
		"read /v1/backup/sender and send a change only with the user's fresh consent"
	discardTheChoices = "routingGeneration is not this bridge's current routing generation; discard this submission, " +
		"read /v1/backup/sender and change or reconfirm choices only with the user's fresh consent"
)

// resendsTheChoices says whether a client that follows instruction, a
// refused submission's, sends the refused choices again without the user's
// fresh consent: the first instruction this contract replaces alone does.
func resendsTheChoices(t *testing.T, instruction string) bool {
	t.Helper()
	switch instruction {
	case resendTheChoices:
		return true
	case sendAChangeWithConsent, discardTheChoices:
		return false
	}
	t.Fatalf("the refusal's instruction is none this contract states or replaces: %q", instruction)
	return false
}

// TestARefusedChoiceIsNotSentAgainWithoutFreshConsent: a sender enables
// history, a later choice disables it, and the earlier enable arrives late
// and is refused; the status read after the refusal answers the choices the
// bridge accepted last, history false at the disable's generation; and a
// client that follows the refusal's instruction leaves history disabled.
// The first instruction this contract replaces does not: it has the client
// send the refused choices again at the generation it read, which the bridge
// takes as a change. Correct recovery sends nothing until the user consents
// afresh, and then the bridge accepts the same request bytes.
func TestARefusedChoiceIsNotSentAgainWithoutFreshConsent(t *testing.T) {
	// The first sender's refused submission, the instruction its refusal
	// carries, the last choices accepted before it and the status read after.
	cases := loadCases(t, "sender.json")
	var refused, accepted statewire.SenderChoice
	var instruction string
	var recovery *goldenCase
	for i, c := range cases {
		switch {
		case c.Sender != "A" || recovery != nil:
		case c.Type == "SenderChoice" && c.Status == 200 && instruction == "":
			if err := json.Unmarshal(c.JSON, &accepted); err != nil {
				t.Fatal(err)
			}
		case c.Type == "SenderChoice" && c.Status == 0 && instruction == "" && i+1 < len(cases) && cases[i+1].Status == 403:
			var env envelope
			if json.Unmarshal(c.JSON, &refused) != nil || json.Unmarshal(cases[i+1].JSON, &env) != nil {
				t.Fatalf("%s: does not decode", c.Name)
			}
			instruction = env.Message
		case c.Type == "SenderStatus" && instruction != "":
			recovery = &cases[i]
		}
	}
	if recovery == nil {
		t.Fatal("sender.json holds no refused submission followed by a status read")
	}
	var home *senderBridge
	replaySenders(t, func(c goldenCase, b *senderBridge) bool {
		if c.Name == recovery.Name {
			home = b.clone()
		}
		return home == nil
	})

	// The status read after the refusal answers what the bridge accepted
	// last: the disable, at its generation, history false.
	var read statewire.SenderStatus
	if err := json.Unmarshal(recovery.JSON, &read); err != nil {
		t.Fatal(err)
	}
	if choices := read.Choices; choices == nil || !reflect.DeepEqual(*choices, accepted.Choices) ||
		read.RoutingGeneration != accepted.RoutingGeneration || enabled(*choices, statewire.ChoiceHistory) {
		t.Errorf("the status read after the refusal: %+v at %d; the bridge accepted %+v at %d, history false",
			choices, read.RoutingGeneration, accepted.Choices, accepted.RoutingGeneration)
	}

	// What a client sends, following an instruction, with or without the
	// user's fresh consent to the change the refused submission made.
	replacement, err := json.Marshal(statewire.SenderChoice{RoutingGeneration: home.gen, Choices: refused.Choices})
	if err != nil {
		t.Fatal(err)
	}
	follow := func(b *senderBridge, instruction string, consent bool) (posts [][]byte) {
		if resendsTheChoices(t, instruction) || consent {
			posts = append(posts, replacement)
		}
		for _, p := range posts {
			var req statewire.SenderChoice
			if err := json.Unmarshal(p, &req); err != nil {
				t.Fatal(err)
			}
			if _, ok := b.choose("A", req); !ok {
				t.Errorf("%s was refused", p)
			}
		}
		return posts
	}
	historyOff := func(b *senderBridge) bool { return !enabled(b.bound["A"].choices, statewire.ChoiceHistory) }

	if b := home.clone(); follow(b, instruction, false) != nil || !historyOff(b) {
		t.Errorf("following the refusal's instruction %q, the client enabled history again at %d", instruction, b.gen)
	}
	t.Run("the instruction this contract replaces enables history again", func(t *testing.T) {
		if b := home.clone(); len(follow(b, resendTheChoices, false)) != 1 || historyOff(b) {
			t.Error("the replaced instruction left history disabled, so it shows nothing")
		}
	})
	t.Run("its correction sends nothing without the user's fresh consent", func(t *testing.T) {
		if b := home.clone(); follow(b, discardTheChoices, false) != nil || !historyOff(b) || b.gen != home.gen {
			t.Error("the correction sent a change without consent")
		}
	})
	t.Run("with the user's fresh consent the bridge accepts the same bytes", func(t *testing.T) {
		b := home.clone()
		if posts := follow(b, discardTheChoices, true); len(posts) != 1 || !bytes.Equal(posts[0], replacement) || historyOff(b) {
			t.Errorf("the consented change %q did not enable history", posts)
		}
	})
}
