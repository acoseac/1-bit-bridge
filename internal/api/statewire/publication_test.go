package statewire_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/api/statewire"
)

func confirmation(publishedHead, head int64) statewire.PublicationRequest {
	return statewire.PublicationRequest{TenantIncarnation: tenantID, Grant: grantID, Generations: generations,
		PublishedHead: publishedHead, Head: head}
}

// TestThePublicationGoldenIsItsTypes: publication.json's cases, both ways.
func TestThePublicationGoldenIsItsTypes(t *testing.T) {
	ack := statewire.PublicationAck{Grant: grantID, PublishedHead: big2}
	checkGolden(t, "publication.json", map[string]any{
		"ordered changes up to the published high-water": statewire.ChangesPage{Changes: []statewire.Change{
			{Sequence: big1 - 2, Kind: statewire.KindFavorites, Operation: op1, Origin: hostedID, Revision: i64(big2)},
			{Sequence: big1 - 1, Kind: statewire.KindPlaylist, Key: plP, Operation: op13, Origin: homeID, Revision: i64(16)},
			{Sequence: big1, Kind: statewire.KindMapping, Key: keyX, Revision: i64(3)},
			{Sequence: big2, Kind: statewire.KindDisposition, HistoryEventID: evt1, Disposition: statewire.DispositionPublished}},
			HighWater: big2, NextCursor: "Yy05MDA3MTk5MjU0NzQwOTk0", Exhausted: true},
		"a reset entry alone": statewire.ChangesPage{Changes: []statewire.Change{{Sequence: big3, Kind: statewire.KindReset}},
			HighWater: big3, NextCursor: "Yy05MDA3MTk5MjU0NzQwOTk1", Exhausted: true},
		"a confirmation from P to N":        confirmation(big1, big2),
		"its acknowledgement, once durable": ack,
		"an identical resend at N":          statewire.PublicationResend(confirmation(big1, big2)),
		"the resend is acknowledged at N":   ack,
		"an unexpected head":                confirmation(big1-1, big3),
		"the unexpected head is refused":    statewire.PublicationRefusal{Error: statewire.RefusalUnexpectedHead, PublishedHead: big2},
		"a regressing head":                 confirmation(big2, big1),
		"the regressing head is refused":    statewire.PublicationRefusal{Error: statewire.RefusalRegressingHead, PublishedHead: big2},
	})
}

// TestEachConfirmationIsAnsweredByTheHeadRule runs publication.json's
// requests through the rule the internal contract states, the first that
// applies: an identical resend of the last confirmation is acknowledged at
// the head it confirmed; a head behind the grant's published head is
// regressing_head; a publishedHead that is not the grant's is
// unexpected_head; any other moves the grant's published head to its head
// and is acknowledged once that is durable. The grant's published head
// before the first is the first request's own. Every answer is the case
// after its request.
func TestEachConfirmationIsAnsweredByTheHeadRule(t *testing.T) {
	cases := loadCases(t, "publication.json")
	var published int64
	var last *statewire.PublicationRequest
	checked := 0
	for i, c := range cases[:len(cases)-1] {
		if c.Type != "PublicationRequest" && c.Type != "PublicationResend" {
			continue
		}
		var req statewire.PublicationRequest
		if err := json.Unmarshal(c.JSON, &req); err != nil {
			t.Fatal(err)
		}
		if checked == 0 {
			published = req.PublishedHead
		}
		var want any
		switch {
		case last != nil && reflect.DeepEqual(req, *last):
			want = statewire.PublicationAck{Grant: req.Grant, PublishedHead: published}
		case req.Head < published:
			want = statewire.PublicationRefusal{Error: statewire.RefusalRegressingHead, PublishedHead: published}
		case req.PublishedHead != published:
			want = statewire.PublicationRefusal{Error: statewire.RefusalUnexpectedHead, PublishedHead: published}
		default:
			published, last = req.Head, &req
			want = statewire.PublicationAck{Grant: req.Grant, PublishedHead: published}
		}
		next := cases[i+1]
		got := reflect.New(reflect.TypeOf(want))
		if err := json.Unmarshal(next.JSON, got.Interface()); err != nil || next.Type != typeName(want) || !reflect.DeepEqual(got.Elem().Interface(), want) {
			t.Errorf("%s: answered %s %s, the rule answers %+v", c.Name, next.Type, next.JSON, want)
		}
		checked++
	}
	if checked != 4 {
		t.Fatalf("checked %d requests, want the golden's 4", checked)
	}
}

// TestAChangesPageKeepsItsOrderAndItsEntriesTheirKind holds every changes
// page of the goldens to the feed's rules: sequences rise, none past the
// page's high-water; the page names the cursor that reads on past it,
// exhausted or not; a reset entry is alone on its page with nothing but
// its sequence and kind; a disposition entry names its event and its
// disposition, a reason exactly where that is ordinary_only, and nothing
// of a document's change; and a document's change carries no event,
// disposition or reason.
func TestAChangesPageKeepsItsOrderAndItsEntriesTheirKind(t *testing.T) {
	checked := 0
	for _, file := range []string{"publication.json", "history-state.json"} {
		for _, c := range loadCases(t, file) {
			if c.Type != "ChangesPage" {
				continue
			}
			var p statewire.ChangesPage
			if err := json.Unmarshal(c.JSON, &p); err != nil {
				t.Fatal(err)
			}
			if p.NextCursor == "" {
				t.Errorf("%s: %s names no cursor", file, c.Name)
			}
			for i, e := range p.Changes {
				at := fmt.Sprintf("%s: %s: entry %d", file, c.Name, i)
				event := e.HistoryEventID != "" || e.Disposition != "" || e.Reason != ""
				document := e.Key != "" || e.Operation != "" || e.Origin != "" || e.Revision != nil
				switch {
				case e.Sequence > p.HighWater || (i > 0 && e.Sequence <= p.Changes[i-1].Sequence):
					t.Errorf("%s: sequence %d out of order or past %d", at, e.Sequence, p.HighWater)
				case e.Kind == statewire.KindReset && (len(p.Changes) != 1 || event || document):
					t.Errorf("%s: a reset entry not alone or not bare: %+v", at, e)
				case e.Kind == statewire.KindDisposition && (document || e.HistoryEventID == "" || e.Disposition == "" ||
					(e.Reason != "") != (e.Disposition == statewire.DispositionOrdinaryOnly)):
					t.Errorf("%s: a disposition entry %+v", at, e)
				case e.Kind != statewire.KindReset && e.Kind != statewire.KindDisposition && event:
					t.Errorf("%s: a %s change carries an event: %+v", at, e.Kind, e)
				}
			}
			checked++
		}
	}
	if checked != 5 {
		t.Fatalf("checked %d pages, want the goldens' 5", checked)
	}
}
