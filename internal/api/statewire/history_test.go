package statewire_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/api/statewire"
)

func identified(id, path string, startedAt int64, duration float64) statewire.IdentifiedEvent {
	return statewire.IdentifiedEvent{HistoryEventID: id, SourceIncarnation: srcI, ProducerBinding: prod,
		Path: path, StartedAt: startedAt, DurationUsed: duration}
}

func shared(sequence int64, id, key string, startedAt int64, duration float64) statewire.SharedEvent {
	e := statewire.SharedEvent{HistoryEventID: id, RecordingKey: key, StartedAt: startedAt, DurationUsed: duration}
	if sequence != 0 {
		e.Sequence = i64(sequence)
	}
	return e
}

func stateBatch(events ...statewire.SharedEvent) statewire.StateHistoryBatch {
	return statewire.StateHistoryBatch{Epoch: epoch, LinkGeneration: 7, CategoryGeneration: 6, HistoryGeneration: 3, Events: events}
}

func outcome(index int, id, outcome string) statewire.EventResult {
	return statewire.EventResult{Index: index, HistoryEventID: id, Outcome: outcome}
}

// TestTheIdentifiedHistoryGoldenIsItsTypes: history-identified.json's
// cases, both ways; the batch with every outcome decodes only, since its
// rounded-zero duration encodes as 0.
func TestTheIdentifiedHistoryGoldenIsItsTypes(t *testing.T) {
	desk := &statewire.OutputTarget{InterfaceType: "USB-DAC", DeviceName: "Desk DAC", OutputRate: 176400, IsDoP: true}
	first := identified(evt1, "  /Artist\\Album/01 Track.flac  ", t1, 31.25)
	first.Codec, first.VariantID, first.OutputTarget = "FLAC", "v24", desk
	last := identified(evt3, "Other/05.flac", t6, 12.5)
	last.Codec = "ALAC"
	resent := identified(evt1, "Artist/Album/01 Track.flac", t1, 31.25)
	resent.Codec, resent.VariantID, resent.OutputTarget = "FLAC", "v24", desk
	checkGolden(t, "history-identified.json", map[string]any{
		"a batch with every outcome": statewire.IdentifiedBatch{Events: []statewire.IdentifiedEvent{
			first,
			identified(evt2, "Artist/Album/02 Track.dsf", t2, 0.5),
			identified("4BF2A3B4-C5D6-4E7F-A608-A2B3C4D5E6F7", "Artist/Album/03.flac", t3, 1),
			identified(evt4, "Artist/Album/04.flac", t4, 0),
			identified(evt5, "Artist/Album/05.flac", t5, 0),
			identified(evt6, " \\ ", 1765800250000000001, 2),
			identified(evt7, "Artist/Album/06.flac", 0, 2),
			last,
		}},
		"its results, indexed from zero": statewire.BatchAnswer{Accepted: 3, Dropped: 5, Results: []statewire.EventResult{
			outcome(0, evt1, statewire.OutcomeQueued),
			{Index: 1, HistoryEventID: evt2, Outcome: statewire.OutcomeOrdinaryOnly, Reason: statewire.ReasonNotShared},
			outcome(2, "", statewire.OutcomeInvalidID),
			outcome(3, evt4, statewire.OutcomeInvalidDuration),
			outcome(4, evt5, statewire.OutcomeInvalidDuration),
			outcome(5, evt6, statewire.OutcomeInvalidPath),
			outcome(6, evt7, statewire.OutcomeInvalidStart),
			outcome(7, evt3, statewire.OutcomeQueued),
		}},
		"a resend, identical once normalised, and a changed one": statewire.IdentifiedBatch{Events: []statewire.IdentifiedEvent{
			resent, identified(evt2, "Artist/Album/02 Track.dsf", t2, 0.75),
		}},
		"the resend keeps its outcome and the change conflicts": statewire.BatchAnswer{Accepted: 1, Dropped: 1, Results: []statewire.EventResult{
			outcome(0, evt1, statewire.OutcomeQueued), outcome(1, evt2, statewire.OutcomeIDConflict),
		}},
		"a batch past its limits":                       envelope{statewire.CodeRequestTooLarge, "an identified batch holds at most 200 events and 4 MiB"},
		"a batch that is not one JSON object of events": envelope{"bad_request", "request body must be {events:[...]}"},
	})
}

// TestTheStateHistoryGoldenIsItsTypes: history-state.json's cases, both
// ways, the late disposition of a sender's event among them.
func TestTheStateHistoryGoldenIsItsTypes(t *testing.T) {
	queued := func(id string) statewire.BatchAnswer {
		return statewire.BatchAnswer{Accepted: 1, Results: []statewire.EventResult{outcome(0, id, statewire.OutcomeQueued)}}
	}
	disposition := func(sequence int64, id, disposition, reason string) statewire.Change {
		return statewire.Change{Sequence: sequence, Kind: statewire.KindDisposition, HistoryEventID: id, Disposition: disposition, Reason: reason}
	}
	checkGolden(t, "history-state.json", map[string]any{
		"a path-free state batch": stateBatch(shared(0, evt1, keyA, t1, 31.25), shared(0, evt3, keyB, t6, 12.5),
			shared(0, evt2, keyX, t2, 0.75), shared(0, evt4, keyA, t4, 0)),
		"its individual outcomes": statewire.BatchAnswer{Accepted: 2, Dropped: 2, Results: []statewire.EventResult{
			outcome(0, evt1, statewire.OutcomeQueued), outcome(1, evt3, statewire.OutcomeQueued),
			outcome(2, evt2, statewire.OutcomeIDConflict), outcome(3, evt4, statewire.OutcomeInvalidDuration),
		}},
		"a page of linked history, newest sequence first": statewire.HistoryPage{
			Events:    []statewire.SharedEvent{shared(big2, evt3, keyB, t6, 12.5), shared(big1, evt1, keyA, t1, 31.25)},
			HighWater: big2, NextCursor: "aC05MDA3MTk5MjU0NzQwOTkz"},
		"the last page holds an unresolved recording": statewire.HistoryPage{
			Events:    []statewire.SharedEvent{shared(17, evt6, keyX, 1765700000000000001, 3.5)},
			HighWater: big2, Exhausted: true},
		"a sender's upload is queued for sharing": queued(evt8),
		"its next sync shows it pending": statewire.ChangesPage{
			Changes:   []statewire.Change{disposition(41, evt8, statewire.DispositionPending, "")},
			HighWater: 41, NextCursor: "Yy00MQ", Exhausted: true},
		"its delivery":                          stateBatch(shared(0, evt8, keyB, 1765800400000000001, 42.5)),
		"the delivery is held, which clears it": queued(evt8),
		"its sharing is refused on a generation mismatch": statewire.PublicationRefusal{
			Error: statewire.RefusalGenerationChanged, PublishedHead: 40},
		"the next authorized sync past the prior cursor": statewire.ChangesPage{
			Changes: []statewire.Change{
				disposition(55, evt1, statewire.DispositionPublished, ""),
				disposition(57, evt8, statewire.DispositionOrdinaryOnly, statewire.ReasonSharingGenerationMismatch),
			},
			HighWater: 57, NextCursor: "Yy01Nw", Exhausted: true},
		"an erasure is a reset entry alone": statewire.ChangesPage{
			Changes:   []statewire.Change{{Sequence: 58, Kind: statewire.KindReset}},
			HighWater: 58, NextCursor: "Yy01OA", Exhausted: true},
	})
}

// eventVerdict is the rule PROTOCOL.md states for one event of a batch,
// the first that applies: an ID that is not a lowercase UUID, a path that
// is empty once read as the ordinary upload reads one, trimmed, a
// backslash read as a slash and a leading slash dropped (an identified
// upload's alone: a state batch's event names a recording and no path, so
// path is nil), a start that is not after the epoch, a duration that is
// not above zero once decoded (a rounded-zero one included). "" is an
// event the rule takes, whose outcome the bridge's state decides.
func eventVerdict(id string, path *string, startedAt int64, duration float64) string {
	switch {
	case !uuidRe.MatchString(id):
		return statewire.OutcomeInvalidID
	case path != nil && strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(*path), `\`, "/"), "/") == "":
		return statewire.OutcomeInvalidPath
	case startedAt <= 0:
		return statewire.OutcomeInvalidStart
	case !(duration > 0):
		return statewire.OutcomeInvalidDuration
	}
	return ""
}

// checkAnswer holds an answer to the verdicts of its batch's events: one
// result for each event, indexed from zero in the batch's order, naming
// the event's ID unless the ID is the one refused; an event the rule
// refuses has the rule's outcome; an event it takes is queued,
// ordinary_only with its reason, or an ID's conflict; and accepted counts
// what was queued or kept as ordinary, dropped the rest.
func checkAnswer(t *testing.T, at string, ids []string, verdicts []string, answer statewire.BatchAnswer) {
	t.Helper()
	if len(answer.Results) != len(verdicts) {
		t.Fatalf("%s: %d results for %d events", at, len(answer.Results), len(verdicts))
	}
	accepted := 0
	for i, r := range answer.Results {
		v, id := verdicts[i], ids[i]
		if v == statewire.OutcomeInvalidID {
			id = ""
		}
		switch {
		case r.Index != i:
			t.Errorf("%s: result %d has index %d", at, i, r.Index)
		case r.HistoryEventID != id:
			t.Errorf("%s: result %d names %q, want %q", at, i, r.HistoryEventID, id)
		case v != "" && r.Outcome != v:
			t.Errorf("%s: result %d is %s, the rule says %s", at, i, r.Outcome, v)
		case v == "" && r.Outcome == statewire.OutcomeOrdinaryOnly:
			if !slices.Contains([]string{statewire.ReasonNotShared, statewire.ReasonSharingGenerationMismatch}, r.Reason) {
				t.Errorf("%s: result %d is ordinary_only with reason %q", at, i, r.Reason)
			}
		case v == "" && r.Outcome != statewire.OutcomeQueued && r.Outcome != statewire.OutcomeIDConflict:
			t.Errorf("%s: result %d is %q for an event the rule takes", at, i, r.Outcome)
		}
		if r.Outcome != statewire.OutcomeOrdinaryOnly && r.Reason != "" {
			t.Errorf("%s: result %d carries a reason, %q, beside %s", at, i, r.Reason, r.Outcome)
		}
		if r.Outcome == statewire.OutcomeQueued || r.Outcome == statewire.OutcomeOrdinaryOnly {
			accepted++
		}
	}
	if answer.Accepted != accepted || answer.Dropped != len(verdicts)-accepted {
		t.Errorf("%s: accepted %d, dropped %d; the results say %d and %d", at, answer.Accepted, answer.Dropped, accepted, len(verdicts)-accepted)
	}
}

// TestEachResultIsTheRuleForItsEvent holds every answer of the two history
// goldens that follows its batch to that batch's events; the answer to a
// sender's upload follows a page, its upload being the identified route's.
func TestEachResultIsTheRuleForItsEvent(t *testing.T) {
	checked := 0
	for _, file := range []string{"history-identified.json", "history-state.json"} {
		cases := loadCases(t, file)
		for i, c := range cases[:len(cases)-1] {
			next := cases[i+1]
			if next.Type != "BatchAnswer" {
				continue
			}
			var ids, verdicts []string
			switch c.Type {
			case "IdentifiedBatch":
				var b statewire.IdentifiedBatch
				if err := json.Unmarshal(c.JSON, &b); err != nil {
					t.Fatal(err)
				}
				for _, e := range b.Events {
					ids = append(ids, e.HistoryEventID)
					verdicts = append(verdicts, eventVerdict(e.HistoryEventID, &e.Path, e.StartedAt, e.DurationUsed))
				}
			case "StateHistoryBatch":
				var b statewire.StateHistoryBatch
				if err := json.Unmarshal(c.JSON, &b); err != nil {
					t.Fatal(err)
				}
				for _, e := range b.Events {
					ids = append(ids, e.HistoryEventID)
					verdicts = append(verdicts, eventVerdict(e.HistoryEventID, nil, e.StartedAt, e.DurationUsed))
				}
			default:
				continue
			}
			var answer statewire.BatchAnswer
			if err := json.Unmarshal(next.JSON, &answer); err != nil {
				t.Fatal(err)
			}
			checkAnswer(t, file+": "+next.Name, ids, verdicts, answer)
			checked++
		}
	}
	if checked != 4 {
		t.Fatalf("checked %d answers, want the goldens' 4 that follow their batch", checked)
	}
}

// TestAHistoryPageNamesItsNextCursorUntilItIsExhausted: a page of linked
// history is newest sequence first, every event below or at its
// high-water mark and carrying its sequence, and names a next cursor
// exactly while it is not exhausted; a state batch's events carry none.
func TestAHistoryPageNamesItsNextCursorUntilItIsExhausted(t *testing.T) {
	for _, c := range loadCases(t, "history-state.json") {
		switch c.Type {
		case "HistoryPage":
			var p statewire.HistoryPage
			if err := json.Unmarshal(c.JSON, &p); err != nil {
				t.Fatal(err)
			}
			if (p.NextCursor == "") != p.Exhausted {
				t.Errorf("%s: nextCursor %q beside exhausted %v", c.Name, p.NextCursor, p.Exhausted)
			}
			var prior *int64
			for i, e := range p.Events {
				if e.Sequence == nil || *e.Sequence > p.HighWater || (prior != nil && *e.Sequence >= *prior) {
					t.Errorf("%s: event %d is out of its page's order or past its high-water", c.Name, i)
				}
				prior = e.Sequence
			}
		case "StateHistoryBatch":
			var b statewire.StateHistoryBatch
			if err := json.Unmarshal(c.JSON, &b); err != nil {
				t.Fatal(err)
			}
			for i, e := range b.Events {
				if e.Sequence != nil {
					t.Errorf("%s: event %d of a batch carries a sequence", c.Name, i)
				}
			}
		}
	}
}

// TestALateDispositionComesPastThePriorCursor: the sender's event shows
// pending on one sync, and once its sharing is refused, ordinary_only with
// its reason on the next authorized sync, at a sequence past the first
// page's high-water, so a client reading on from its cursor sees the
// change to an old event; an erasure then answers its reset entry alone.
func TestALateDispositionComesPastThePriorCursor(t *testing.T) {
	pages := map[string]statewire.ChangesPage{}
	for _, c := range loadCases(t, "history-state.json") {
		if c.Type == "ChangesPage" {
			var p statewire.ChangesPage
			if err := json.Unmarshal(c.JSON, &p); err != nil {
				t.Fatal(err)
			}
			pages[c.Name] = p
		}
	}
	first, next := pages["its next sync shows it pending"], pages["the next authorized sync past the prior cursor"]
	late := statewire.Change{Kind: statewire.KindDisposition, HistoryEventID: evt8,
		Disposition: statewire.DispositionOrdinaryOnly, Reason: statewire.ReasonSharingGenerationMismatch}
	var pending, refused []int64
	for _, e := range first.Changes {
		if e.HistoryEventID == evt8 && e.Disposition == statewire.DispositionPending {
			pending = append(pending, e.Sequence)
		}
	}
	for _, e := range next.Changes {
		if s := e.Sequence; e.HistoryEventID == evt8 {
			e.Sequence = 0
			if e == late && s > first.HighWater {
				refused = append(refused, s)
			}
		}
	}
	if len(pending) != 1 || len(refused) != 1 {
		t.Errorf("pending at %v and ordinary_only past %d at %v", pending, first.HighWater, refused)
	}
	if reset := pages["an erasure is a reset entry alone"]; len(reset.Changes) != 1 || reset.Changes[0].Kind != statewire.KindReset ||
		reset.Changes[0].Sequence <= next.HighWater {
		t.Errorf("the erasure's page is %+v", reset)
	}
}
