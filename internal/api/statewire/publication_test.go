package statewire_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/api/statewire"
)

// confirmation is a confirmation made with the favorites at generation
// favorites, the playlists at big5 and the history at big7.
func confirmation(favorites, publishedHead, head int64) statewire.PublicationRequest {
	return statewire.PublicationRequest{TenantIncarnation: tenantID, Grant: grantID, Generations: generations,
		CategoryGenerations: statewire.CategoryGenerations{Favorites: favorites, Playlists: big5, History: big7},
		PublishedHead:       publishedHead, Head: head}
}

// TestThePublicationGoldenIsItsTypes: publication.json's cases, both ways.
func TestThePublicationGoldenIsItsTypes(t *testing.T) {
	ack := statewire.PublicationAck{Grant: grantID, PublishedHead: big2}
	moved := statewire.PublicationRefusal{Error: statewire.RefusalGenerationChanged, PublishedHead: big2}
	checkGolden(t, "publication.json", map[string]any{
		"ordered changes up to the published high-water": statewire.ChangesPage{Changes: []statewire.Change{
			{Sequence: big1 - 2, Kind: statewire.KindFavorites, Operation: op1, Origin: hostedID, Revision: i64(big2)},
			{Sequence: big1 - 1, Kind: statewire.KindPlaylist, Key: plP, Operation: op13, Origin: homeID, Revision: i64(16)},
			{Sequence: big1, Kind: statewire.KindMapping, Key: keyX, Revision: i64(3)},
			{Sequence: big2, Kind: statewire.KindDisposition, HistoryEventID: evt1, Disposition: statewire.DispositionPublished}},
			HighWater: big2, NextCursor: "Yy05MDA3MTk5MjU0NzQwOTk0", Exhausted: true},
		"a reset entry alone": statewire.ChangesPage{Changes: []statewire.Change{{Sequence: big3, Kind: statewire.KindReset}},
			HighWater: big3, NextCursor: "Yy05MDA3MTk5MjU0NzQwOTk1", Exhausted: true},
		"a confirmation from P to N":        confirmation(big1, big1, big2),
		"its acknowledgement, once durable": ack,
		"an identical resend at N":          statewire.PublicationResend(confirmation(big1, big1, big2)),
		"the resend is acknowledged at N":   ack,
		"an unexpected head":                confirmation(big1, big1-1, big3),
		"the unexpected head is refused":    statewire.PublicationRefusal{Error: statewire.RefusalUnexpectedHead, PublishedHead: big2},
		"a regressing head":                 confirmation(big1, big2, big1),
		"the regressing head is refused":    statewire.PublicationRefusal{Error: statewire.RefusalRegressingHead, PublishedHead: big2},
		"the home member once the favorites are paused and resumed": statewire.Membership{LinkID: linkID, MemberID: homeID,
			Role: statewire.RoleHome, Authority: statewire.AuthorityLinked, Epoch: epoch, TenantIncarnation: tenantID,
			Generations: generations, Categories: []statewire.Enrollment{
				enrollment(statewire.ScopeFavorites, statewire.EnrollmentActive, big3, t1, true),
				enrollment(statewire.ScopePlaylists, statewire.EnrollmentActive, big5, t2, true),
				enrollment(statewire.ScopeHistory, statewire.EnrollmentPaused, big7, t3, false)}},
		"the acknowledged confirmation resent once the favorites moved": statewire.PublicationResend(confirmation(big1, big1, big2)),
		"the resend is refused for the favorites' generation":           moved,
		"a confirmation past N under the favorites' old generation":     confirmation(big1, big2, big3),
		"it is refused and the head stays":                              moved,
		"the same confirmation under the current generations":           confirmation(big3, big2, big3),
		"it is acknowledged at its head":                                statewire.PublicationAck{Grant: grantID, PublishedHead: big3},
	})
}

// categoriesIn are the category generations a membership names.
func categoriesIn(m statewire.Membership) statewire.CategoryGenerations {
	var c statewire.CategoryGenerations
	for _, e := range m.Categories {
		switch e.Scope {
		case statewire.ScopeFavorites:
			c.Favorites = e.Generation
		case statewire.ScopePlaylists:
			c.Playlists = e.Generation
		case statewire.ScopeHistory:
			c.History = e.Generation
		}
	}
	return c
}

// TestEachConfirmationIsAnsweredByTheHeadRule runs publication.json's
// requests through the rule the internal contract states, the first that
// applies: a tenant incarnation, a grant, generations or category
// generations that are not the live ones are refused for what changed,
// before anything else and with the published head as it stands, an
// identical resend of an acknowledged confirmation included; an identical
// resend of the last confirmation is acknowledged at the head it confirmed;
// a head behind the grant's published head is regressing_head; a
// publishedHead that is not the grant's is unexpected_head; any other moves
// the grant's published head to its head and is acknowledged once that is
// durable. The live values and the published head before the first request
// are its own, and a membership read moves the live values. Every answer is
// the case after its request; and two confirmations that differ in a
// category generation alone decode, as the declared type reads them, to two
// values.
func TestEachConfirmationIsAnsweredByTheHeadRule(t *testing.T) {
	cases := loadCases(t, "publication.json")
	alike := map[string]statewire.PublicationRequest{}
	for _, c := range cases {
		if c.Name == "a confirmation past N under the favorites' old generation" || c.Name == "the same confirmation under the current generations" {
			var r statewire.PublicationRequest
			if err := json.Unmarshal(c.JSON, &r); err != nil {
				t.Fatal(err)
			}
			alike[c.Name] = r
		}
	}
	if len(alike) != 2 || reflect.DeepEqual(alike["a confirmation past N under the favorites' old generation"],
		alike["the same confirmation under the current generations"]) {
		t.Errorf("the declared confirmation reads the favorites' old category generation and the current one alike: %+v", alike)
	}

	var live statewire.PublicationRequest
	var liveCategories statewire.CategoryGenerations
	var published int64
	var last *statewire.PublicationRequest
	checked := 0
	for i, c := range cases[:len(cases)-1] {
		if c.Type == "Membership" {
			var m statewire.Membership
			if err := json.Unmarshal(c.JSON, &m); err != nil {
				t.Fatal(err)
			}
			live.TenantIncarnation, live.Generations, liveCategories = m.TenantIncarnation, m.Generations, categoriesIn(m)
			continue
		}
		if c.Type != "PublicationRequest" && c.Type != "PublicationResend" {
			continue
		}
		var req statewire.PublicationRequest
		if err := json.Unmarshal(c.JSON, &req); err != nil {
			t.Fatal(err)
		}
		if checked == 0 {
			live, liveCategories, published = req, req.CategoryGenerations, req.PublishedHead
		}
		refused := func(code string) statewire.PublicationRefusal {
			return statewire.PublicationRefusal{Error: code, PublishedHead: published}
		}
		var want any
		switch {
		case req.TenantIncarnation != live.TenantIncarnation:
			want = refused(statewire.RefusalIncarnationChanged)
		case req.Grant != live.Grant:
			want = refused(statewire.RefusalGrantNotLive)
		case req.Generations != live.Generations || req.CategoryGenerations != liveCategories:
			want = refused(statewire.RefusalGenerationChanged)
		case last != nil && reflect.DeepEqual(req, *last):
			want = statewire.PublicationAck{Grant: req.Grant, PublishedHead: published}
		case req.Head < published:
			want = refused(statewire.RefusalRegressingHead)
		case req.PublishedHead != published:
			want = refused(statewire.RefusalUnexpectedHead)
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
	if checked != 7 {
		t.Fatalf("checked %d requests, want the golden's 7", checked)
	}
}

// TestAChangesPageKeepsItsOrderAndItsEntriesTheirKind holds every changes
// page of the goldens to the feed's rules: sequences rise, none past the
// page's high-water; the page names the cursor that reads on past it,
// exhausted or not; a reset entry is alone on its page with nothing but
// its sequence and kind; a disposition entry names its event and its
// disposition, a reason exactly where that is ordinary_only, and nothing
// of a document's change; and a document's change carries no event,
// disposition or reason. Of the goldens' five changes pages before a sender
// read its own, publication.json's two and history-state.json's linked sync
// are changes pages still; history-state.json's late outcome and erasure
// are the sender's own pages now, which
// TestASendersPageKeepsItsOrderAndItsEntriesTheirKind holds to these rules.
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
	if checked != 3 {
		t.Fatalf("checked %d pages, want the goldens' 3", checked)
	}
}
