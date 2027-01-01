package cloudcopy

import (
	"errors"
	"maps"
	"reflect"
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
		states := []string{CopyPaused, CopyPausing}
		switch {
		case slices.Contains(ends, reason):
			states = []string{CopyStopped}
		case slices.Contains(passing, reason):
			states = append(states, CopyWaiting)
		case reason == reasonPairings: // it is waited for however long it takes, and never paused for
			states = []string{CopyWaiting}
		}
		for _, state := range states {
			h := &copyHead{State: state, Reason: reason, Folder: "Attic"}
			w := h.words()
			all := w.is + " " + w.next
			if w.is == copyWords[state].is || w.next == "" || strings.Contains(all, "%s") || strings.Contains(all, "  ") {
				t.Errorf("a copy that is %s for %s says %q, and then %q", state, reason, w.is, w.next)
			}
			for _, no := range []string{"hen try again", "a copy would leave", "for this:", "what you chose went with it"} {
				if strings.Contains(all, no) {
					t.Errorf("a copy that is %s for %s says %q", state, reason, all)
				}
			}
			does := map[string]string{CopyPaused: "esume the copy", CopyPausing: "neither full nor read-only", CopyWaiting: "goes on by itself", CopyStopped: "hoose again"}[state]
			if !strings.Contains(w.next, does) {
				t.Errorf("a copy that is %s for %s has the next step %q", state, reason, w.next)
			}
			if day := strings.Contains(w.is, "24 hours"); day != (state == CopyPaused && slices.Contains(passing, reason)) {
				t.Errorf("a copy that is %s for %s says %q", state, reason, w.is)
			}
			if yet := strings.Contains(w.is, "a restart can let the copy go on"); yet != (state == CopyPausing) {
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
	if next := copyWords[CopyFinished].next; next != "Read it before you remove anything at home." {
		t.Errorf("at the end of a copy comes %q", next)
	}
	for _, o := range copyOutcomes {
		if copied := strings.HasPrefix(o.is, "Copied"); copied != (o.name == OutcomeCopied) || o.is == "" {
			t.Errorf("of a file that is %s the copy says %q", o.name, o.is)
		}
		// The library can have taken a file before it changed here, and replaces none: so one
		// that changed is not said to be missing there, nor that another choice copies it.
		if says := strings.ToLower(o.is); o.name == OutcomeChanged && (strings.Contains(says, "not copied") || strings.Contains(says, "to copy")) {
			t.Errorf("of a file that changed here the copy says %q", o.is)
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

// TestAStateHasItsOwnReasonAlone: nothing is left of the state before it, neither the folder
// that one was about nor what the library had answered, nor how much room it lacked. What the
// system says of an error is for the log alone.
func TestAStateHasItsOwnReasonAlone(t *testing.T) {
	began := copyHead{Outcomes: map[Outcome]tally{OutcomeCopied: {1, 7}}}
	full := began.as(CopyPaused, &stopped{reason: reasonFull, folder: "Attic", kind: KindFull, short: 7, cause: errors.New(wireFull)})
	away := full.as(CopyPaused, &stopped{reason: reasonSourceAway, folder: "Cellar", cause: errors.New("the system's words")})
	on := away.as(CopyRunning, nil)
	for state, c := range map[string]struct{ got, want *copyHead }{
		"without room":     {full, &copyHead{State: CopyPaused, Reason: reasonFull, Folder: "Attic", Kind: KindFull, Cause: wireFull, Short: 7, trouble: wireFull}},
		"without a folder": {away, &copyHead{State: CopyPaused, Reason: reasonSourceAway, Folder: "Cellar", trouble: "the system's words"}},
		"under way":        {on, &copyHead{State: CopyRunning}},
	} {
		if c.want.Outcomes = began.Outcomes; !reflect.DeepEqual(c.got, c.want) {
			t.Errorf("a copy %s is %+v, want %+v", state, c.got, c.want)
		}
	}
}

// TestWhyACopyWaits is what the library answered, or that there was no answer of its. Each is
// something that passes by itself.
func TestWhyACopyWaits(t *testing.T) {
	for _, c := range []struct {
		kind        Kind
		cause, want string
	}{
		{KindNotReached, "timeout", reasonUnreachable},
		{KindNotReached, causeNotTheirs, reasonUnreachable},
		{KindNotReached, causeCertificate, reasonCertificate},
		{KindNotAvailable, wireNoRoot, reasonLibraryAway},
		{KindNotAvailable, wireUnreadable, reasonLibraryUnreadable},
		{KindNotAvailable, wireNoStorage, reasonNotNow},
		{KindNotAvailable, "an unknown code", reasonNotNow},
	} {
		h := (copyHead{}).as(CopyWaiting, waiting(SessionError{Kind: c.kind, Cause: c.cause}))
		if h.Reason != c.want || h.Kind != c.kind || h.Cause != c.cause || !slices.Contains(passing, h.Reason) {
			t.Errorf("after %s (%s) a copy waits for %q (%s: %s), want %q", c.kind, c.cause, h.Reason, h.Kind, h.Cause, c.want)
		}
	}
}
