package cloudcopy

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	bridgefs "github.com/acoseac/1-bit-bridge/internal/fs"
)

// planWord is the word that the code, the routes and the log have for a choice and what it
// comes to. It says nothing to somebody who copies music.
var planWord = regexp.MustCompile(`(?i)\bplans?\b`)

// sentences is every sentence of what the console answers with v: each string with a space in it,
// as no state, reason, id or time has one.
func sentences(t *testing.T, v any) (all []string) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var tree any
	if err := json.Unmarshal(raw, &tree); err != nil {
		t.Fatal(err)
	}
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case string:
			if strings.Contains(v, " ") {
				all = append(all, v)
			}
		case []any:
			for _, one := range v {
				walk(one)
			}
		case map[string]any:
			for _, one := range v {
				walk(one)
			}
		}
	}
	walk(tree)
	return all
}

// TestWhatTheConsoleSaysHasNoPlanInIt: no sentence that this package has for the page says
// "plan". They are walked as they stand, and as the three statuses put them together.
func TestWhatTheConsoleSaysHasNoPlanInIt(t *testing.T) {
	all := []string{notOnDisk, signOutNotOnDisk, checkTheDisk, mayNotFit, copyLeft, copyNotPartOf, saidStuck, saidNoName}
	for _, words := range []map[string]said{stateWords, reasonWords, planWords, stopWords, copyWords, copyReasons} {
		for _, w := range words {
			all = append(all, w.is, w.next)
		}
	}
	for _, is := range choiceWords {
		all = append(all, is)
	}
	for _, g := range planGroups {
		all = append(all, g.is)
	}
	for _, o := range copyOutcomes {
		all = append(all, o.is)
	}

	// A plan in each state, and for each reason.
	one, five, here := int64(1), int64(5), Here{Store: OpenIndex(t, t.TempDir()), Resolver: bridgefs.New([]string{t.TempDir()})}
	signedIn := record{step: stepActive}
	for _, room := range []*int64{nil, &one, &five} {
		h := &planHead{State: PlanReady, Kind: ChoiceMixes, Passed: 2, Copies: 3, Room: room,
			Groups: map[string]tally{GroupToSend: {1, 5}, GroupUnknown: {1, 0}, GroupMayNotFit: {2, 5}}}
		all = append(all, sentences(t, h.status())...)
	}
	for _, state := range []string{PlanMaking, PlanCancelled} {
		h := &planHead{State: state, Kind: ChoiceAlbums}
		all = append(all, sentences(t, (&Job{rec: signedIn, saved: true, plans: &planner{last: h, files: 7, asked: 3}}).PlanStatus(t.Context(), here))...)
	}
	for reason := range stopWords {
		all = append(all, sentences(t, (&planHead{State: PlanStopped, Reason: reason, Folder: "Attic"}).status())...)
	}

	// A copy in each state, and for each reason where it has one.
	copied := func(state, reason string) {
		h := &copyHead{plan: &planHead{Kind: ChoicePlaylists}, State: state, Reason: reason, Folder: "Attic", Short: 5}
		all = append(all, sentences(t, (&Job{plans: &planner{copy: h}}).CopyStatus())...)
	}
	for state := range copyWords {
		copied(state, "")
	}
	for _, state := range []string{CopyWaiting, CopyPausing, CopyPaused, CopyStopped} {
		for _, reasons := range []map[string]said{stopWords, copyReasons} {
			for reason := range reasons {
				copied(state, reason)
			}
		}
	}

	// Neither of them, signed in and not.
	for _, rec := range []record{{}, signedIn} {
		j := &Job{rec: rec, saved: true, plans: &planner{}}
		all = append(all, sentences(t, j.PlanStatus(t.Context(), here))...)
		all = append(all, sentences(t, j.CopyStatus())...)
		all = append(all, sentences(t, j.Status())...)
	}

	had := map[string]bool{}
	for _, s := range all {
		if planWord.MatchString(s) && !had[s] {
			t.Errorf("the page can say %q", s)
		}
		had[s] = s != ""
	}
	if len(had) < 200 {
		t.Errorf("%d sentences were read, and there are more", len(had))
	}
}

// TestARoomThatIsTooSmallIsNoNumberInASentence: by how much is a member of its own beside the
// sentence, in bytes, which the page writes as people read a size.
func TestARoomThatIsTooSmallIsNoNumberInASentence(t *testing.T) {
	const short = 2_000_000_000
	number := func(s string) bool { return strings.ContainsAny(strings.ReplaceAll(s, "1-bit", ""), "0123456789") }
	has := int64(7)
	plan := &planHead{State: PlanReady, Kind: ChoiceSources, Room: &has, Groups: map[string]tally{GroupToSend: {3, short + has}}}
	if r := plan.room(); r.ShortBytes == nil || *r.ShortBytes != short || r.Message == "" || number(r.Message) {
		t.Errorf("of a shortage of %d bytes the plan says %+v", short, r)
	}
	for _, state := range []string{CopyPaused, CopyPausing} {
		h := &copyHead{plan: plan, State: state, Reason: reasonFull, Kind: KindFull, Short: short, Began: time.Unix(1, 0)}
		st := (&Job{plans: &planner{copy: h}}).CopyStatus()
		if w := h.words(); st.ShortBytes != short || st.Message != w.is || w.is == copyWords[state].is || number(w.is) || number(w.next) {
			t.Errorf("of a shortage of %d bytes a copy that is %s says %q and %q, and beside it %d", short, state, w.is, w.next, st.ShortBytes)
		}
	}
}
