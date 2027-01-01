package cloudcopy

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The states of a copy, beside StateUnavailable for a feature that is off.
const (
	CopyNone       = "none"
	CopyRunning    = "running"
	CopyWaiting    = "waiting" // and goes on by itself
	CopyPausing    = "pausing" // and the disk does not have that
	CopyPaused     = "paused"  // until somebody resumes it
	CopyCancelling = "cancelling"
	CopyCancelled  = "cancelled"
	CopyFinished   = "finished"
	CopyStopped    = "stopped" // the plan does not hold any more
)

// What becomes of a file in a copy beside what Send says of one: by the library's word
// alone, before anything of it was sent.
const (
	OutcomeSameSize Outcome = "there-same-size"
	OutcomeGone     Outcome = "gone-there" // the library had it when the plan was made
)

var copyOutcomes = []struct {
	name Outcome
	is   string
}{
	{OutcomeCopied, "Copied and compared at the time shown."},
	{OutcomeReceived, "On its way: your library has received the file, and has not stored it for good yet."},
	{OutcomeSameSize, "Not copied and not compared: your library has a file by that name with the same size, which no bridge sent."},
	{OutcomeOther, "Not copied: your library has another file by that name."},
	{OutcomeChanged, "Not copied as it is now: the file here has changed since the plan was made. A new plan takes it as it is."},
	{OutcomeGone, "Not copied: your library had this file when the plan was made, and does not have it now. A new plan sends it."},
	{OutcomeDamaged, "Not copied: it arrived with other bytes, twice."},
	{OutcomeRefused, "Not copied: your library does not take it."},
	{OutcomeFailed, "Not copied: your library could not take it in, and trying once more did not help."},
	{OutcomeUnreadable, "Not copied: this bridge could not read the file."},
	{OutcomeUnknown, "Not known: your library could not say whether it has the file."},
}

const (
	copyLeft      = "Files of this copy that nothing became of yet."
	copyNotPartOf = "Files that the plan does not send, for the reasons that it gives. The copy leaves them alone."
)

// Why a copy waits or is paused, beside the reasons of a plan that apply to one.
const (
	reasonFull    = "library-full"
	reasonNotNow  = "library-cannot-now"
	reasonStoring = "library-storing"
)

// resume is what again is for a copy.
const resume = " Then resume the copy."

var copyWords = map[string]said{
	CopyNone: {"Nothing is being copied.", "Make a plan, look at what it takes, and start the copy of it."},
	CopyRunning: {"This bridge is copying what the plan says to your library in 1-bit Cloud. It changes and removes nothing at home.",
		"You can pause it or cancel it. After a restart it goes on by itself."},
	CopyWaiting: {"The copy is waiting.", "This bridge goes on by itself as soon as it can."},
	CopyPausing: {"This bridge is pausing the copy. That is not on its disk yet: until it is, a restart can have the copy go on.",
		"Wait a moment." + checkTheDisk},
	CopyPaused: {"The copy is paused.", "Resume it, or cancel it."},
	CopyCancelling: {"This bridge is cancelling the copy. That is not on its disk yet: until it is, a restart can bring the copy back.",
		"Wait a moment." + checkTheDisk},
	CopyCancelled: {"The copy was cancelled. What was copied stays in your library, and files that were on their way may still arrive there.",
		"Make another plan when you want one."},
	CopyFinished: {"The copy has come to its end. What became of each file is said below.", "Read it before you remove anything at home."},
	CopyStopped:  {"The copy has stopped before its end.", ""},
}

// copyReasons are the reasons whose words in stopWords are about a plan, and those
// that only a copy has.
var copyReasons = map[string]said{
	reasonFull:    {"Your library in 1-bit Cloud has no room for the next files.", "Make room there." + resume},
	reasonNotNow:  {"Your library in 1-bit Cloud cannot take files at the moment.", "Resume the copy later."},
	reasonStoring: {"Your library has received the last files, and has not stored them for good yet.", "Resume the copy later."},
	reasonFolder:  {"This bridge could not read the library folder %s.", "Check the disk, and whether this bridge may read the folder." + resume},
	reasonOver:    {"The sign-in is over, and the copy with it.", "Sign in again, then make a new plan."},
	reasonOwnFiles: {"This bridge could not read or write its own files for the copy: its library's index, or " + PlanFileName + " in its data directory.",
		"Check that the disk with the data directory is neither full nor read-only." + resume},
}

// passing are the reasons that a copy waits for, and that pause it only after a day.
var passing = []string{reasonUnreachable, reasonCertificate, reasonLibraryAway, reasonLibraryUnreadable, reasonNotNow, reasonStoring}

var forCopy = strings.NewReplacer(again, resume, "Try again later.", "Resume the copy later.")

// words is h in words: its state, and why it is so.
func (h *copyHead) words() said {
	w := copyWords[h.State]
	if h.Reason == "" {
		return w
	}
	why, own := copyReasons[h.Reason]
	if !own {
		why = stopWords[h.Reason]
		why.next = forCopy.Replace(why.next)
	}
	if h.State == CopyPaused && slices.Contains(passing, h.Reason) {
		w.is = "The copy is paused, since it has not moved on for 24 hours."
	}
	w.is += " " + strings.ReplaceAll(why.is, "%s", strconv.Quote(h.Folder))
	if h.Short > 0 {
		w.is += fmt.Sprintf(" The bytes that it lacks room for: %d.", h.Short)
	}
	if h.State != CopyWaiting && h.State != CopyPausing {
		w.next = why.next
	}
	return w
}

// CopyStatus is what the console says of the copy: this bridge's own state, with no
// path of its disks, no secret and not the grant's id.
type CopyStatus struct {
	State   string `json:"state"`
	Reason  string `json:"reason,omitempty"`
	Folder  string `json:"folder,omitempty"` // the one that the reason is about, as the library names it
	Message string `json:"message"`
	Next    string `json:"next,omitempty"`

	// What the library answered, where the reason is its: a kind and a code of the
	// protocol, never its text.
	Kind       Kind   `json:"kind,omitempty"`
	Cause      string `json:"cause,omitempty"`
	ShortBytes int64  `json:"shortBytes,omitempty"` // what the library lacks room for, where it says

	PlanID    string      `json:"planId,omitempty"` // of the plan that is copied, with its time and its choice
	MadeAt    *time.Time  `json:"madeAt,omitempty"`
	Choice    *PlanChoice `json:"choice,omitempty"`
	StartedAt *time.Time  `json:"startedAt,omitempty"`
	MovedAt   *time.Time  `json:"movedAt,omitempty"` // the last step forward
	EndedAt   *time.Time  `json:"endedAt,omitempty"`

	Outcomes    []CopyOutcome `json:"outcomes,omitempty"`
	Left        *CopyCount    `json:"left,omitempty"`
	NotPartOfIt *CopyCount    `json:"notPartOfIt,omitempty"`
}

// CopyOutcome is what became of some files of a copy, which CopyFiles lists.
type CopyOutcome struct {
	Outcome Outcome `json:"outcome"`
	CopyCount
}

// CopyCount is how many files, how many bytes, and what they are.
type CopyCount struct {
	Count   int64  `json:"count"`
	Bytes   int64  `json:"bytes"`
	Message string `json:"message"`
}

// CopyStatus answers from this bridge's own state, and asks nobody and no disk. What
// became of the files stays readable once the copy has ended, also where its plan does
// not hold any more.
func (j *Job) CopyStatus() CopyStatus {
	if j.broken != "" {
		st := j.Status()
		return CopyStatus{State: st.State, Reason: st.Reason, Message: st.Message, Next: st.Next}
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	h := j.plans.copy
	if h == nil {
		w := copyWords[CopyNone]
		if _, ok := j.library(); !ok {
			w.next = "Sign in to 1-bit Cloud first."
		}
		return CopyStatus{State: CopyNone, Message: w.is, Next: w.next}
	}
	w, plan := h.words(), h.plan
	st := CopyStatus{State: h.State, Reason: h.Reason, Folder: h.Folder, Message: w.is, Next: w.next,
		Kind: h.Kind, Cause: h.Cause, ShortBytes: h.Short, PlanID: plan.ID, MadeAt: &plan.Made,
		Choice:    &PlanChoice{Kind: plan.Kind, Names: plan.Names, Message: choiceWords[plan.Kind]},
		StartedAt: &h.Began, MovedAt: &h.Moved}
	if h.over() {
		st.EndedAt = &h.Ended
	}
	for _, o := range copyOutcomes {
		st.Outcomes = append(st.Outcomes, CopyOutcome{o.name, h.Outcomes[o.name].say(o.is)})
	}
	others := tally{}
	for group, t := range plan.Groups {
		if group != GroupToSend && group != GroupThere && group != GroupMayNotFit {
			others = others.and(t)
		}
	}
	left, notPart := h.left().say(copyLeft), others.say(copyNotPartOf)
	st.Left, st.NotPartOfIt = &left, &notPart
	return st
}

func (t tally) say(is string) CopyCount { return CopyCount{t.Count, t.Bytes, is} }

// CopyFile is one file of a copy. No name of it is a path on the bridge's disks.
type CopyFile struct {
	PlanFile
	SHA256 string    `json:"sha256,omitempty"` // of the bytes here that were sent or compared
	At     time.Time `json:"at"`               // when the outcome was found, the library's word when it was said
	Reason string    `json:"reason,omitempty"` // in this bridge's words, or its system's
	// LibraryReason is the library's own text, shortened: data to show as such.
	LibraryReason string `json:"libraryReason,omitempty"`
}

// CopyPage is a part of the files with one outcome.
type CopyPage struct {
	Plan    string     `json:"plan"` // the id of the plan whose copy this is of
	Outcome Outcome    `json:"outcome"`
	Files   []CopyFile `json:"files"`
	Next    string     `json:"next,omitempty"` // the after of the next part; none after the last
}

// CopyFiles is the next files with this outcome of the copy of the plan called plan, by
// name, after the Next of the part before, "" for the first. That copy has to be the last
// one.
func (j *Job) CopyFiles(ctx context.Context, plan string, outcome Outcome, after string) (CopyPage, error) {
	page := CopyPage{Plan: plan, Outcome: outcome, Files: []CopyFile{}}
	if j.broken != "" {
		return page, ErrUnavailable
	}
	known := false
	for _, o := range copyOutcomes {
		known = known || o.name == outcome
	}
	of, id, ok := placed(after)
	if !known || !ok || plan == "" {
		return page, ErrNoGroup
	}
	now := func() (*planHead, *planStore) {
		j.mu.Lock()
		defer j.mu.Unlock()
		if j.plans.copy == nil || j.plans.db == nil {
			return nil, nil
		}
		return j.plans.copy.plan, j.plans.db
	}
	h, db := now()
	if h == nil || plan != h.ID || after != "" && of != h.ID {
		return page, ErrNoCopy
	}
	files, found, err := db.becameAfter(ctx, h.id, outcome, id, pageOf+1)
	same, _ := now()
	switch {
	case same != h: // it was replaced, or went with its sign-in, while it was read
		return page, ErrNoCopy
	case err != nil:
		return page, err
	case !found:
		return page, ErrNoGroup
	}
	if len(files) > pageOf {
		files = files[:pageOf]
		page.Next = placeBehind(h.ID, files[pageOf-1].id)
	}
	for _, f := range files {
		row := CopyFile{PlanFile: f.row(h), SHA256: f.digest, At: time.Unix(0, f.said).UTC()}
		if lost(f.outcome) || f.reason == saidStuck || f.reason == saidNoName {
			row.Reason = f.reason
		} else {
			row.LibraryReason = f.reason
		}
		page.Files = append(page.Files, row)
	}
	return page, nil
}
