package cloudcopy

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// TestTheWordsOfACopy: for whatever a copy waits, is paused or has stopped, it says so of
// itself, and what to do is something that somebody can do about a copy. A reason that a
// plan has too is not told in the plan's words where these would be wrong.
func TestTheWordsOfACopy(t *testing.T) {
	ends := []string{reasonOver, reasonOtherSignIn, reasonOtherFolders, reasonRestored}
	plans := []string{reasonRestarted, reasonIncomplete, reasonBusy, reasonFailing} // no copy has these
	names := map[string]bool{}
	for reason := range stopWords {
		names[reason] = true
	}
	for reason := range copyReasons {
		names[reason] = true
	}
	for _, reason := range slices.Sorted(maps.Keys(names)) {
		if slices.Contains(plans, reason) {
			continue
		}
		states := []string{CopyPaused}
		if slices.Contains(ends, reason) {
			states = []string{CopyStopped}
		} else if slices.Contains(passing, reason) {
			states = append(states, CopyWaiting)
		}
		for _, state := range states {
			h := &copyHead{State: state, Reason: reason, Folder: "Attic"}
			w := h.words()
			all := w.is + " " + w.next
			if w.is == copyWords[state].is || w.next == "" || strings.Contains(all, "%s") || strings.Contains(all, "  ") {
				t.Errorf("a copy that is %s for %s says %q, and then %q", state, reason, w.is, w.next)
			}
			for _, no := range []string{"make the plan again", "Make the plan again", "a plan without it", "for the plan:", "the plan with it"} {
				if strings.Contains(all, no) {
					t.Errorf("a copy that is %s for %s says %q", state, reason, all)
				}
			}
			does := map[string]string{CopyPaused: "esume the copy", CopyWaiting: "goes on by itself", CopyStopped: "new plan"}[state]
			if !strings.Contains(w.next, does) {
				t.Errorf("a copy that is %s for %s has the next step %q", state, reason, w.next)
			}
			if day := strings.Contains(w.is, "24 hours"); day != (state == CopyPaused && slices.Contains(passing, reason)) {
				t.Errorf("a copy that is %s for %s says %q", state, reason, w.is)
			}
			if strings.HasPrefix(reason, "source-") && !strings.Contains(w.is, `"Attic"`) {
				t.Errorf("a copy that is %s for %s names no folder: %q", state, reason, w.is)
			}
		}
	}
	for state, w := range copyWords {
		if got := (&copyHead{State: state}).words(); got != w || w.is == "" || w.next == "" && state != CopyStopped {
			t.Errorf("a copy that is %s says %+v", state, got)
		}
	}
	for _, o := range copyOutcomes {
		if copied := strings.HasPrefix(o.is, "Copied"); copied != (o.name == OutcomeCopied) || o.is == "" {
			t.Errorf("of a file that is %s the copy says %q", o.name, o.is)
		}
	}
	// Every word of a check has an outcome, and every outcome its words.
	for word, o := range outcomeOf {
		if !slices.ContainsFunc(copyOutcomes, func(c struct {
			name Outcome
			is   string
		}) bool {
			return c.name == o
		}) {
			t.Errorf("the library's word %q comes to %q, which has no words", word, o)
		}
	}
}
