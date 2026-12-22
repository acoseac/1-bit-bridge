package statewire_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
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
	entry := func(sequence int64, id, disposition, reason string) statewire.DispositionChange {
		return statewire.DispositionChange{Sequence: sequence, Kind: statewire.KindDisposition, HistoryEventID: id,
			Disposition: disposition, Reason: reason}
	}
	page := func(highWater int64, cursor string, changes ...statewire.DispositionChange) *statewire.DispositionPage {
		return &statewire.DispositionPage{Changes: append([]statewire.DispositionChange{}, changes...), HighWater: highWater,
			NextCursor: cursor, Exhausted: true}
	}
	first, second := senderChoices(false, false, true), senderChoices(true, false, true)
	status := func(choices *statewire.SenderChoices, p *statewire.DispositionPage) statewire.SenderStatus {
		return statewire.SenderStatus{Status: statewire.SenderQualified, Supported: allChoices, RoutingGeneration: big3,
			Choices: choices, Dispositions: p}
	}
	pendingA := status(&first, page(big1, curA1, entry(big1, evt8, statewire.DispositionPending, "")))
	reset := statewire.DispositionChange{Sequence: big3, Kind: statewire.KindReset}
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
		"a sender's upload is queued for sharing":  queued(evt8),
		"the sender's first page shows it pending": pendingA,
		"its enrolled linked sync shows nothing past the agreed head": statewire.ChangesPage{
			Changes: []statewire.Change{}, HighWater: 40, NextCursor: "Yy00MA", Exhausted: true},
		"a second sender's upload is queued for sharing": queued(evt9),
		"the second sender's first page holds its own event alone": status(&second,
			page(1, curB1, entry(1, evt9, statewire.DispositionPending, ""))),
		"its delivery":                          stateBatch(shared(0, evt8, keyB, 1765800400000000001, 42.5)),
		"the delivery is held, which clears it": queued(evt8),
		"a first page once the delivery cleared still shows it pending": pendingA,
		"a confirmation made under the favorites' old generation": statewire.PublicationRequest{TenantIncarnation: tenantID,
			Grant: grantID, Generations: generations, CategoryGenerations: statewire.CategoryGenerations{Favorites: big1, Playlists: 4,
				History: 6}, PublishedHead: 40, Head: 41},
		"its sharing is refused on a generation mismatch": statewire.PublicationRefusal{
			Error: statewire.RefusalGenerationChanged, PublishedHead: 40},
		"the refusal alone leaves the event pending":                               status(&first, page(big1, curA1)),
		"the second sender's next read holds nothing new, its event still pending": status(&second, page(1, curB1)),
		"the next authorized sync past the prior cursor": status(&first, page(big2, curA2,
			entry(big2, evt8, statewire.DispositionOrdinaryOnly, statewire.ReasonSharingGenerationMismatch))),
		"its cursor reads an empty sync":                       status(&first, page(big2, curA2)),
		"an erasure is a reset entry alone":                    status(&first, page(big3, curA3, reset)),
		"a cursor past the reset reads no erased entry":        status(&first, page(big3, curA3)),
		"a first page after the erasure holds the reset alone": status(&first, page(big3, curA3, reset)),
		"a plain read carries no page":                         status(&first, nil),
		"a replacement bearer on the sender's device reads a page of its own": statewire.SenderStatus{
			Status: statewire.SenderPending, Supported: allChoices, RoutingGeneration: big3, Dispositions: page(0, curR1)},
		"another sender's cursor is refused": envelope{"forbidden", "this cursor was not issued to this sender"},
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

// The cursors history-state.json's sender pages hand out.
const (
	curA1 = "pX0Jq3nV8sTz2LmWc4RkBg"
	curA2 = "hT7yQe1VbN5uKx9oZr3MfA"
	curA3 = "wL2cR8dJ0tYs6PqXnE4vHk"
	curB1 = "mF5gK9aU3iOz7WjDy1SbLq"
	curR1 = "zD3sM7fB1uLq5XiAo9KcTe"
)

// senderQuery reads a sender's status read's query by the forms PROTOCOL.md
// gives GET /v1/backup/sender: absent, which reads no page, or exactly one
// cursor parameter, empty for a first page or one continuation, which reads
// a page. Any other query is malformed, read neither as absent nor as a
// page: a bare cursor, another key, the key twice, another parameter beside
// it. A continuation stays opaque: whether it is one the bridge issued is
// the read's to look up, once the query's form is known.
func senderQuery(query string) (page bool, cursor string, ok bool) {
	if query == "" {
		return false, "", true
	}
	cursor, page = strings.CutPrefix(query, "cursor=")
	if !page || strings.Contains(cursor, "&") {
		return false, "", false
	}
	return true, cursor, true
}

// TestASendersQueryIsAbsentOrOneCursor holds senderQuery to those forms, a
// malformed query never read as absent or as a page.
func TestASendersQueryIsAbsentOrOneCursor(t *testing.T) {
	for _, c := range []struct {
		query      string
		page       bool
		cursor     string
		wellFormed bool
	}{
		{"", false, "", true},
		{"cursor=", true, "", true},
		{"cursor=" + curA1, true, curA1, true},
		{"cursor", false, "", false},
		{"Cursor=", false, "", false},
		{"cursors=", false, "", false},
		{"after=" + curA1, false, "", false},
		{"cursor=&cursor=", false, "", false},
		{"cursor=" + curA1 + "&cursor=" + curA2, false, "", false},
		{"extra=1&cursor=", false, "", false},
		{"cursor=&extra=1", false, "", false},
		{"cursor=" + curA1 + "&extra=1", false, "", false},
	} {
		if page, cursor, ok := senderQuery(c.query); page != c.page || cursor != c.cursor || ok != c.wellFormed {
			t.Errorf("%q reads as page %v, cursor %q, well-formed %v; want %v, %q, %v",
				c.query, page, cursor, ok, c.page, c.cursor, c.wellFormed)
		}
	}
}

// TestASendersPageKeepsItsOrderAndItsEntriesTheirKind holds every status
// read of the goldens to the rules of a sender's own page: a read with no
// query carries no page, one with exactly one cursor parameter carries one,
// its cursor empty or not, and no status answers a query of another form
// (senderQuery); the entries rise in sequence up to the page's high-water, a
// reset entry alone on its page with nothing but its sequence and kind, a
// disposition entry naming its event and its disposition, a reason exactly
// where that is ordinary_only, and no entry of another kind; and the page
// is exhausted once it reaches its high-water, an empty page included, and
// names the cursor that reads on past it either way.
func TestASendersPageKeepsItsOrderAndItsEntriesTheirKind(t *testing.T) {
	pages := 0
	for _, file := range []string{"sender.json", "history-state.json"} {
		for _, c := range loadCases(t, file) {
			if c.Type != "SenderStatus" {
				continue
			}
			var s statewire.SenderStatus
			if err := json.Unmarshal(c.JSON, &s); err != nil {
				t.Fatal(err)
			}
			p := s.Dispositions
			if page, _, ok := senderQuery(c.Query); !ok || (p != nil) != page {
				t.Errorf("%s: %s: query %q beside page %+v", file, c.Name, c.Query, p)
			}
			if p == nil {
				continue
			}
			pages++
			reached := len(p.Changes) == 0 || p.Changes[len(p.Changes)-1].Sequence == p.HighWater
			if p.NextCursor == "" || p.Exhausted != reached {
				t.Errorf("%s: %s: cursor %q and exhausted %v, at its high-water %v", file, c.Name, p.NextCursor, p.Exhausted, reached)
			}
			for i, e := range p.Changes {
				at := fmt.Sprintf("%s: %s: entry %d", file, c.Name, i)
				event := e.HistoryEventID != "" || e.Disposition != "" || e.Reason != ""
				switch {
				case e.Sequence > p.HighWater || (i > 0 && e.Sequence <= p.Changes[i-1].Sequence):
					t.Errorf("%s: sequence %d out of order or past %d", at, e.Sequence, p.HighWater)
				case e.Kind == statewire.KindReset && (len(p.Changes) != 1 || event):
					t.Errorf("%s: a reset entry not alone or not bare: %+v", at, e)
				case e.Kind == statewire.KindDisposition && (e.HistoryEventID == "" || e.Disposition == "" ||
					(e.Reason != "") != (e.Disposition == statewire.DispositionOrdinaryOnly)):
					t.Errorf("%s: a disposition entry %+v", at, e)
				case e.Kind != statewire.KindReset && e.Kind != statewire.KindDisposition:
					t.Errorf("%s: a %s entry on a sender's page", at, e.Kind)
				}
			}
		}
	}
	if pages != 11 {
		t.Fatalf("checked %d pages, want history-state.json's 11", pages)
	}
}

// TestASendersLateOutcomeReachesItsOwnReadAlone runs history-state.json's
// story through the rules PROTOCOL.md states for a sender's own page of
// dispositions, in a test-local model of one bridge: two senders, each a
// bearer on its device, and a bearer that replaced the first on its device.
// A sender's identified upload queues an event, which its page shows
// pending before anything is published, and a second sender's events
// interleave on a page of its own. The linked read of the first sender's
// device, enrolled, shows nothing past the head the two bridges agree is
// durable, 40. The hosted bridge's confirmation proposes 40 to 41, and its
// refusal, the favorites' generation having moved while its history stamps
// are those the event was captured at, leaves the head at 40 and changes
// nothing of the event: the page after it holds nothing new, nor does the
// second sender's next read, its event never delivered. No event is
// published: only an acknowledged publication covering it would publish it,
// and none is acknowledged. The first
// sender's device then loses its enrollment, so no linked read is its
// own; the history category is paused and resumed, and the next refresh,
// comparing the event's capture with what the authority holds, finds the
// mismatch definitive. The sender's next read, from the cursor it holds,
// carries the event's late outcome at a sequence past that page's
// high-water: on an ordinary route that takes a cursor, which a sender
// holds whatever its enrollment, the one such route the contract reserves.
// An empty read answers its high-water and the cursor it came with; an
// erasure is one reset entry, the erased entries gone from every later
// read; a read with no query carries no page, and a query of any other form
// than one cursor parameter is refused 400 before a cursor is looked up; a
// replacement bearer on the same device, pending, reads a page of its own
// and no other's; and a
// cursor reads on only for the bearer and device it was issued to, another
// sender's refused 403 forbidden. A step the model takes before a case
// names a case the golden holds, or the test fails.
func TestASendersLateOutcomeReachesItsOwnReadAlone(t *testing.T) {
	var reads []statewire.Route
	for _, r := range statewire.Routes() {
		if r.Authority == statewire.AuthorityOrdinary && r.Query == "cursor" {
			reads = append(reads, r)
		}
	}
	if len(reads) != 1 || reads[0].Method != "GET" || reads[0].Path != "/v1/backup/sender" {
		t.Errorf("the ordinary routes that take a cursor are %+v: once its device's enrollment is lost, "+
			"a sender has no read of its late outcome it is authorized for", reads)
	}

	type sender struct{ bearer, device string }
	who := map[string]sender{"A": {"a", "d1"}, "B": {"b", "d2"}, "R": {"a2", "d1"}}
	logs := map[sender][]statewire.DispositionChange{}
	next := map[sender]int64{who["A"]: big1, who["B"]: 1, who["R"]: 1}
	// The head the two bridges agree is durable, test-local: no linked read
	// shows a change past it, and only an acknowledgement moves it. An event is
	// published only once an acknowledged publication covers it, the head a
	// confirmation proposed for it at or under the agreed one.
	agreed, proposed := int64(40), map[string]int64{}
	record := func(s sender, e statewire.DispositionChange) {
		if h, ok := proposed[e.HistoryEventID]; e.Disposition == statewire.DispositionPublished && (!ok || h > agreed) {
			t.Errorf("%s is recorded published for %+v, and no acknowledged publication covers it", e.HistoryEventID, s)
		}
		e.Sequence = next[s]
		next[s]++
		logs[s] = append(logs[s], e)
	}
	type position struct {
		owner sender
		after int64
	}
	issued, lookups := map[string]position{}, 0
	read := func(s sender, query string) (*statewire.DispositionPage, int) {
		paged, cursor, ok := senderQuery(query)
		switch {
		case !ok:
			return nil, 400
		case !paged:
			return nil, 200
		}
		var after int64
		if cursor != "" {
			lookups++
			p, ok := issued[cursor]
			switch {
			case !ok:
				return nil, 400
			case p.owner != s:
				return nil, 403
			}
			after = p.after
		}
		page := &statewire.DispositionPage{Changes: []statewire.DispositionChange{}, HighWater: next[s] - 1, Exhausted: true}
		for _, e := range logs[s] {
			if e.Sequence > after && e.Sequence <= page.HighWater {
				page.Changes = append(page.Changes, e)
			}
		}
		return page, 200
	}

	// What the authority holds, test-local: the favorites were paused and
	// resumed before the hosted bridge's confirmation, and the history
	// category is paused and resumed before the next refresh.
	type capture struct {
		tenant                                string
		link, historyCategory, historyCleared int64
	}
	authority, favorites := capture{tenantID, 7, 6, 3}, big3
	type event struct {
		owner sender
		at    capture
	}
	owners, captured := map[string]sender{}, map[string]event{}
	enrolled := map[sender]bool{who["A"]: true, who["B"]: true}
	before := map[string]func(){
		"the next authorized sync past the prior cursor": func() {
			enrolled[who["A"]] = false
			authority.historyCategory += 2
			for _, id := range slices.Sorted(maps.Keys(captured)) {
				if e := captured[id]; e.at != authority {
					record(e.owner, statewire.DispositionChange{Kind: statewire.KindDisposition, HistoryEventID: id,
						Disposition: statewire.DispositionOrdinaryOnly, Reason: statewire.ReasonSharingGenerationMismatch})
				}
			}
		},
		"an erasure is a reset entry alone": func() {
			for s := range logs {
				logs[s] = nil
				record(s, statewire.DispositionChange{Kind: statewire.KindReset})
			}
		},
	}

	checked, unrun := map[string]int{}, maps.Clone(before)
	for _, c := range loadCases(t, "history-state.json") {
		if f := before[c.Name]; f != nil {
			f()
			delete(unrun, c.Name)
		}
		s, ok := who[c.Sender]
		if c.Sender != "" && !ok {
			t.Fatalf("%s: a sender the model does not know, %q", c.Name, c.Sender)
		}
		switch c.Type {
		case "BatchAnswer":
			if c.Sender == "" {
				continue
			}
			var a statewire.BatchAnswer
			if err := json.Unmarshal(c.JSON, &a); err != nil {
				t.Fatal(err)
			}
			for _, r := range a.Results {
				if r.Outcome == statewire.OutcomeQueued {
					owners[r.HistoryEventID] = s
					record(s, statewire.DispositionChange{Kind: statewire.KindDisposition, HistoryEventID: r.HistoryEventID,
						Disposition: statewire.DispositionPending})
				}
			}
		case "StateHistoryBatch":
			var b statewire.StateHistoryBatch
			if err := json.Unmarshal(c.JSON, &b); err != nil {
				t.Fatal(err)
			}
			for _, e := range b.Events {
				if owner, ok := owners[e.HistoryEventID]; ok {
					captured[e.HistoryEventID] = event{owner, capture{tenantID, b.LinkGeneration, b.CategoryGeneration, b.HistoryGeneration}}
				}
			}
		case "ChangesPage":
			if c.Sender != "" && !enrolled[s] {
				t.Errorf("%s: a linked read by a device that is not enrolled", c.Name)
			}
			var p statewire.ChangesPage
			if err := json.Unmarshal(c.JSON, &p); err != nil {
				t.Fatal(err)
			}
			if p.HighWater != agreed {
				t.Errorf("%s: its high-water is %d, the head the two bridges agree on %d", c.Name, p.HighWater, agreed)
			}
			for i, e := range p.Changes {
				if e.Sequence > agreed {
					t.Errorf("%s: entry %d, at %d, is past the agreed head %d", c.Name, i, e.Sequence, agreed)
				}
			}
			checked["linked"]++
		case "PublicationRequest":
			var r statewire.PublicationRequest
			if err := json.Unmarshal(c.JSON, &r); err != nil {
				t.Fatal(err)
			}
			categories := r.CategoryGenerations
			for id, e := range captured {
				if stamps := (capture{r.TenantIncarnation, r.Generations.Link, categories.History, r.Generations.History}); stamps != e.at {
					t.Errorf("%s: it names %+v for history, and %s was captured at %+v", c.Name, stamps, id, e.at)
				}
				proposed[id] = r.Head
			}
			if categories.Favorites == favorites {
				t.Errorf("%s: it names the favorites' current generation, so nothing there explains its refusal", c.Name)
			}
			if r.PublishedHead != agreed || r.Head != agreed+1 {
				t.Errorf("%s: it proposes %d to %d, the agreed head being %d", c.Name, r.PublishedHead, r.Head, agreed)
			}
			checked["proposal"]++
		case "PublicationRefusal":
			var r statewire.PublicationRefusal
			if err := json.Unmarshal(c.JSON, &r); err != nil || r.Error != statewire.RefusalGenerationChanged {
				t.Errorf("%s: %s", c.Name, c.JSON)
			}
			if r.PublishedHead != agreed {
				t.Errorf("%s: it names the head %d, and a refusal leaves the agreed head at %d", c.Name, r.PublishedHead, agreed)
			}
			checked["head kept"]++
		case "SenderStatus":
			var got statewire.SenderStatus
			if err := json.Unmarshal(c.JSON, &got); err != nil {
				t.Fatal(err)
			}
			page := got.Dispositions
			want, status := read(s, c.Query)
			switch {
			case status != 200:
				t.Errorf("%s: the model answers %d", c.Name, status)
			case (want == nil) != (page == nil):
				t.Errorf("%s: carries %+v, the model %+v", c.Name, page, want)
			case want != nil:
				w := *want
				w.NextCursor = page.NextCursor
				if !reflect.DeepEqual(*page, w) {
					t.Errorf("%s:\n got %+v\nwant %+v", c.Name, *page, w)
				}
				at := position{s, page.HighWater}
				if prior, ok := issued[page.NextCursor]; ok && prior != at {
					t.Errorf("%s: the cursor %s, issued for %+v, now names %+v", c.Name, page.NextCursor, prior, at)
				}
				issued[page.NextCursor] = at
				checked["page"]++
			default:
				checked["plain"]++
			}
			if (got.Status == statewire.SenderPending) != (c.Sender == "R") {
				t.Errorf("%s: %s's status is %s", c.Name, c.Sender, got.Status)
			}
		case "envelope":
			var env envelope
			if err := json.Unmarshal(c.JSON, &env); err != nil {
				t.Fatal(err)
			}
			if _, status := read(s, c.Query); status != c.Status || c.Status != 403 || env.Error != "forbidden" {
				t.Errorf("%s: answered %d %s, the model %d", c.Name, c.Status, env.Error, status)
			}
			checked["refused"]++
		}
	}
	for _, name := range slices.Sorted(maps.Keys(unrun)) {
		t.Errorf("the step before %q never ran: history-state.json has no case of that name", name)
	}
	want := map[string]int{"page": 11, "plain": 1, "refused": 1, "linked": 1, "proposal": 1, "head kept": 1}
	if !maps.Equal(checked, want) {
		t.Errorf("checked %v, want history-state.json's %v", checked, want)
	}

	// Beyond the golden: a cursor reads on for the bearer and device it was
	// issued to alone, a replacement bearer and the same bearer on another
	// device included, and the first sender's bearer on another device reads
	// a page of its own; and the first sender, no longer enrolled, has no
	// linked read.
	for _, s := range []sender{who["R"], {"a", "d2"}, who["B"]} {
		if _, status := read(s, "cursor="+curA1); status != 403 {
			t.Errorf("%+v reads on from the first sender's cursor: %d", s, status)
		}
	}
	if page, _ := read(sender{"a", "d2"}, "cursor="); page == nil || len(page.Changes) != 0 {
		t.Errorf("the first sender's bearer on another device reads %+v", page)
	}
	if enrolled[who["A"]] {
		t.Error("the first sender is still enrolled, so nothing denies its linked read")
	}

	// A query of another form is refused 400 before any cursor is looked
	// up, never read as absent, an issued continuation followed by another
	// parameter included; that continuation alone reads on, looked up once.
	t.Run("a malformed query is refused before its cursor is looked up", func(t *testing.T) {
		for _, q := range []string{"cursor", "Cursor=", "after=" + curA3, "cursor=&cursor=",
			"cursor=" + curA3 + "&cursor=" + curA3, "extra=1&cursor=", "cursor=&extra=1", "cursor=" + curA3 + "&extra=1"} {
			before := lookups
			if page, status := read(who["A"], q); page != nil || status != 400 || lookups != before {
				t.Errorf("%q: answered %d with %+v after %d lookups, want 400 before any", q, status, page, lookups-before)
			}
		}
		before := lookups
		if page, status := read(who["A"], "cursor="+curA3); page == nil || status != 200 || lookups != before+1 {
			t.Errorf("the issued continuation alone: answered %d with %+v after %d lookups, want a page after one",
				status, page, lookups-before)
		}
	})
}
