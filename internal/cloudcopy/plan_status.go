package cloudcopy

import (
	"cmp"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The states of a plan, beside StateUnavailable for a feature that is off.
const (
	PlanNone      = "none"
	PlanMaking    = "making"
	PlanReady     = "ready"
	PlanStopped   = "stopped" // for a reason, and nothing of it holds
	PlanCancelled = "cancelled"
)

// The groups of a plan: every file of the choice is in one of them.
const (
	GroupToSend     = "to-send"
	GroupThere      = "there-not-compared" // the library has one by a receipt, and nothing compared the two yet
	GroupSameSize   = "there-same-size"
	GroupOther      = "other-file-there"
	GroupNotLooked  = "library-could-not-look"
	GroupTwoHere    = "two-files-one-name"
	GroupKind       = "kind"
	GroupName       = "name"
	GroupTooLarge   = "too-large"
	GroupUnreadable = "unreadable"
	GroupEmpty      = "empty"
	GroupLink       = "link"
	GroupNotOnDisk  = "not-on-disk"
	GroupElsewhere  = "from-elsewhere"
	GroupUnknown    = "not-in-library"

	// GroupMayNotFit is no group beside the others: the files to send whose
	// names differ from another's in case alone.
	GroupMayNotFit = "may-not-both-fit"
)

var planGroups = []struct{ name, is string }{
	{GroupToSend, "To send: your library has no file by that name."},
	{GroupThere, "There, not compared yet: your library has a file by that name that a bridge sent."},
	{GroupSameSize, "There under the same name and with the same size, which is all that is known of it."},
	{GroupOther, "Not to send: your library has another file by that name."},
	{GroupNotLooked, "Not known: your library could not say whether it has a file by that name."},
	{GroupTwoHere, "Not to send: two files here claim one name, or one's name is a folder of the other's."},
	{GroupKind, "Not taken: your library takes no files of this kind."},
	{GroupName, "Not taken: your library does not take this name, or a file in this place."},
	{GroupTooLarge, "Not taken: larger than your library takes a file."},
	{GroupUnreadable, "Not taken: this bridge cannot open the file."},
	{GroupEmpty, "Not taken: the file is empty."},
	{GroupLink, "Not taken: a link to somewhere else, which a copy does not follow."},
	{GroupNotOnDisk, "Not taken: known here, not found on the disk."},
	{GroupElsewhere, "Not taken: it plays from another device, not from this bridge's own disks."},
	{GroupUnknown, "Not taken: this bridge's library does not list it. It is gone, or hidden as a duplicate."},
}

const mayNotFit = "May not both fit: the names differ in upper and lower case alone, and your library's disk may take them for one."

// choiceWords says what a choice takes, by its kind.
var choiceWords = map[string]string{
	ChoiceSources: "Whole library folders.",
	ChoiceAlbums: "The songs of albums, with the pictures and PDFs in a folder that holds one album alone, and of any other folder its cover. " +
		"Files with lyrics are not among them.",
	ChoicePlaylists: "The songs of playlists, each with its folder's cover. Files with lyrics and the playlists themselves are not among them.",
	ChoiceMixes: "The songs of mixes, as they were when you chose them, each with its folder's cover. " +
		"Files with lyrics and the mixes themselves are not among them.",
}

// Why a plan has stopped, beside the reasons of a sign-in that apply to one.
const (
	reasonRestarted         = "restarted"
	reasonSourceAway        = "source-away"
	reasonSourceChanged     = "source-changed"
	reasonSourceEmpty       = "source-empty"
	reasonFolder            = "folder-unreadable"
	reasonIncomplete        = "listing-incomplete"
	reasonNoAnswer          = "disk-not-answering"
	reasonTakesNone         = "library-takes-none"
	reasonLibraryAway       = "library-away"
	reasonLibraryUnreadable = "library-unreadable"
	reasonBadAnswer         = "library-bad-answer"
	reasonOtherSignIn       = "other-sign-in"
	reasonOtherFolders      = "other-folders"
	reasonRestored          = "restored"
	reasonOwnFiles          = "own-files"
)

const again = " Then try again."

var planWords = map[string]said{
	PlanNone: {"Nothing is chosen yet.", "Choose what to copy. You see what it comes to before any music is sent."},
	PlanMaking: {"This bridge is looking through your music and asking your library in 1-bit Cloud what it has already. No music is sent yet.",
		"Wait, or cancel it."},
	PlanReady:     {"Nothing is copied yet.", ""},
	PlanCancelled: {"Cancelled. No music was sent.", "Choose again when you want to."},
}

// stopWords says why a plan has stopped. %s is the folder, as the library names
// it.
var stopWords = map[string]said{
	reasonRestarted:     {"This bridge stopped before it knew what would be copied.", "Choose again."},
	reasonSourceAway:    {"The library folder %s is not there. Its disk or share may not be connected.", "Connect it." + again},
	reasonSourceChanged: {"The library folder %s became another one while this bridge was reading it.", "Check that its disk or share is connected." + again},
	reasonSourceEmpty:   {"The library folder %s holds no music. Its disk or share may not be connected.", "Check it." + again},
	reasonFolder: {"This bridge could not read everything in %s, so a copy would leave some of your music out.",
		"Check the disk, and whether this bridge may read the folder." + again},
	reasonIncomplete: {"The disk left out music when it listed %s, though it is there.", "Check the disk or the share." + again},
	reasonNoAnswer:   {"The disk with %s does not answer.", "Check the disk or the share." + again},
	reasonTakesNone:  {"Your library in 1-bit Cloud takes no copies from a bridge yet.", "Try again later."},
	reasonLibraryAway: {"The disk of your library in 1-bit Cloud is not there at the moment.",
		"Try again later."},
	reasonLibraryUnreadable: {"Your library in 1-bit Cloud could not read its own files, so it cannot say what it has.", "Try again later."},
	reasonUnreachable:       {"Your library in 1-bit Cloud cannot be reached.", "Check this bridge's internet connection." + again},
	reasonCertificate: {"The certificate that your library in 1-bit Cloud showed did not pass the check.",
		"Check this bridge's clock, and whether something on your network opens secure connections." + again},
	reasonBusy:         {"Your library in 1-bit Cloud is busy.", "Try again later."},
	reasonFailing:      {"Your library in 1-bit Cloud answered with an error.", "Try again later."},
	reasonBadAnswer:    {"Your library in 1-bit Cloud gave an answer that this bridge does not understand.", "Update this bridge." + again},
	reasonOver:         {"The sign-in is over, and what you chose went with it.", "Sign in again, then choose again."},
	reasonOtherSignIn:  {"What you chose was for another sign-in.", "Choose again."},
	reasonOtherFolders: {"The library folders in this bridge's settings have changed since you chose.", "Choose again."},
	reasonRestored:     {"This bridge's library was restored from a backup after you chose.", "Choose again."},
	reasonOwnFiles: {"This bridge could not read or write its own files for this: its library's index, or " + PlanFileName + " in its data directory.",
		"Check that the disk with the data directory is neither full nor read-only." + again + " If that does not help, sign out and sign in again."},
}

func (h *planHead) words() said {
	w := planWords[h.State]
	if h.State == PlanStopped {
		w = stopWords[h.Reason]
	}
	w.is = strings.ReplaceAll(w.is, "%s", strconv.Quote(h.Folder))
	return w
}

// PlanStatus is what a caller is told of the plan: this bridge's own state, with
// no path of its disks, no secret and not the grant's id.
type PlanStatus struct {
	State   string `json:"state"`
	Reason  string `json:"reason,omitempty"`
	Folder  string `json:"folder,omitempty"` // the one that the reason is about, as the library names it
	Message string `json:"message"`
	Next    string `json:"next,omitempty"`

	ID       string        `json:"id,omitempty"`     // random, and no other plan's: what a page of its files goes by
	MadeAt   *time.Time    `json:"madeAt,omitempty"` // when it was begun
	Choice   *PlanChoice   `json:"choice,omitempty"`
	Progress *PlanProgress `json:"progress,omitempty"` // while it is made

	// Of a plan that is ready. Complete is false where something that this
	// bridge knows of the choice was not found.
	Complete      *bool       `json:"complete,omitempty"`
	Groups        []PlanGroup `json:"groups,omitempty"`
	MayNotBothFit *PlanGroup  `json:"mayNotBothFit,omitempty"`
	Room          *PlanRoom   `json:"room,omitempty"`
	Notes         []string    `json:"notes,omitempty"`

	// Before is the last plan that became ready, beside a newer one that is not.
	Before *PlanStatus `json:"before,omitempty"`
}

// PlanChoice is what a plan was made of.
type PlanChoice struct {
	Kind    string   `json:"kind"`
	Names   []string `json:"names"`
	Message string   `json:"message"`
}

// PlanProgress is how far a plan is: the files found so far, and how many of
// them the library has answered for.
type PlanProgress struct {
	Files   int64  `json:"files"`
	Asked   int64  `json:"asked"`
	Message string `json:"message"`
}

// PlanGroup is one group of a plan, whose files PlanFiles lists.
type PlanGroup struct {
	Group   string `json:"group"`
	Count   int64  `json:"count"`
	Bytes   int64  `json:"bytes"`
	Message string `json:"message"`
}

// PlanRoom is the files to send against the library's room. AvailableBytes is
// absent where the library does not say, and ShortBytes where they fit.
type PlanRoom struct {
	AvailableBytes *int64 `json:"availableBytes,omitempty"`
	NeededBytes    int64  `json:"neededBytes"`
	ShortBytes     *int64 `json:"shortBytes,omitempty"`
	Message        string `json:"message"`
}

// stale is why h does not hold for a bridge with this library, these library
// folders and this epoch of its index, "" where it does.
func (h *planHead) stale(lib Library, roots []string, epoch string) string {
	was := func(root string) bool {
		return slices.ContainsFunc(h.Roots, func(r planRoot) bool { return r.Path == filepath.Clean(root) })
	}
	switch {
	case lib.URL != h.Library || lib.Grant != h.Grant:
		return reasonOtherSignIn
	case len(roots) != len(h.Roots) || slices.ContainsFunc(roots, func(root string) bool { return !was(root) }):
		return reasonOtherFolders
	case epoch != h.Epoch:
		return reasonRestored
	}
	return ""
}

// PlanStatus answers from this bridge's own state, and asks neither the library
// nor a disk of the music. A plan that was ready and does not hold any more has
// stopped, for that reason, and says nothing else. A phone hears of no plan that an
// earlier sign-in left, and one whose sign-in it is not is refused before anything is read.
func (j *Job) PlanStatus(ctx context.Context, by Caller, here Here) (PlanStatus, error) {
	if j.broken != "" {
		st := j.Status(by)
		return PlanStatus{State: st.State, Reason: st.Reason, Message: st.Message, Next: st.Next}, nil
	}
	if err := j.allows(by); err != nil {
		return PlanStatus{}, err
	}
	epoch, unread := here.Store.BackupEpoch(ctx)
	roots := here.Resolver.Roots()
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.may(by); err != nil {
		return PlanStatus{}, err
	}
	lib, ok := j.library()
	now := func(h *planHead) PlanStatus {
		if h.State != PlanReady {
			return h.status()
		}
		why := h.stale(lib, roots, epoch)
		if unread != nil {
			why = reasonOwnFiles
		}
		if why != "" {
			return (&planHead{ID: h.ID, State: PlanStopped, Reason: why, Made: h.Made, Kind: h.Kind, Names: h.Names}).status()
		}
		return h.status()
	}
	p := j.plans
	if p.last == nil || !j.shows(by, p.last.Grant) {
		w := planWords[PlanNone]
		if !ok {
			w.next = "Sign in to 1-bit Cloud first."
		}
		return PlanStatus{State: PlanNone, Message: w.is, Next: w.next}, nil
	}
	st := now(p.last)
	if st.State == PlanMaking {
		st.Progress = &PlanProgress{Files: p.files, Asked: p.asked, Message: fmt.Sprintf("Files found: %d. Your library has answered for %d.", p.files, p.asked)}
		if j.blind { // it waits (task.hold)
			st.Reason, st.Message, st.Next = reasonPairings, st.Message+" "+unreadablePairings.is, unreadablePairings.next
		}
	}
	if p.ready != nil && p.ready != p.last && j.shows(by, p.ready.Grant) {
		before := now(p.ready)
		st.Before = &before
	}
	return st, nil
}

// status is h in words.
func (h *planHead) status() PlanStatus {
	w := h.words()
	st := PlanStatus{State: h.State, Reason: h.Reason, Folder: h.Folder, Message: w.is, Next: w.next}
	if h.Kind != "" {
		st.ID, st.MadeAt = h.ID, &h.Made
		st.Choice = &PlanChoice{Kind: h.Kind, Names: h.Names, Message: choiceWords[h.Kind]}
	}
	if h.State != PlanReady {
		return st
	}
	complete := h.Groups[GroupNotOnDisk].Count+h.Groups[GroupUnknown].Count == 0
	st.Complete = &complete
	if h.Groups[GroupToSend].Count == 0 {
		st.Message = "" // which speaks of files that are still to be sent
	}
	if !complete {
		st.Message = strings.TrimSpace(st.Message + " Some of what you chose was not found here, so this is not all of it.")
	}
	for _, g := range planGroups {
		st.Groups = append(st.Groups, PlanGroup{Group: g.name, Count: h.Groups[g.name].Count, Bytes: h.Groups[g.name].Bytes, Message: g.is})
	}
	if t := h.Groups[GroupMayNotFit]; t.Count > 0 {
		st.MayNotBothFit = &PlanGroup{Group: GroupMayNotFit, Count: t.Count, Bytes: t.Bytes, Message: mayNotFit}
	}
	st.Room = h.room()
	if h.Passed > 0 {
		st.Notes = append(st.Notes, fmt.Sprintf("Folders that this bridge's library passes over are no part of this: hidden folders, recycle bins, snapshots and the bridge's own. Their number: %d.", h.Passed))
	}
	if h.Copies > 0 {
		st.Notes = append(st.Notes, fmt.Sprintf("Copies that this bridge converted itself are no part of this. Their number: %d.", h.Copies))
	}
	return st
}

// room holds the bytes to send, added once, against the room in the library.
func (h *planHead) room() *PlanRoom {
	r := &PlanRoom{AvailableBytes: h.Room, NeededBytes: h.Groups[GroupToSend].Bytes}
	switch {
	case r.AvailableBytes == nil:
		r.Message = "Your library does not say how much room it has."
	case r.NeededBytes <= *r.AvailableBytes:
		r.Message = "It fits."
	default:
		short := r.NeededBytes - *r.AvailableBytes
		r.ShortBytes = &short
		r.Message = "There is not enough room in your library. Make room there, or choose less."
	}
	return r
}

// pageOf is how many files PlanFiles lists at a time.
const pageOf = 200

// PlanFile is one file of a plan. No name of it is a path on the bridge's disks.
type PlanFile struct {
	Path   string `json:"path"`             // under its library folder, as a copy would name it
	Source string `json:"source,omitempty"` // the library folder's name; none for an entry with no file here
	Bytes  int64  `json:"bytes"`
	Song   string `json:"song,omitempty"` // of a correction file, the song it belongs to
}

// PlanPage is a part of a group.
type PlanPage struct {
	Plan  string     `json:"plan"` // the id of the plan whose files these are
	Group string     `json:"group"`
	Files []PlanFile `json:"files"`
	Next  string     `json:"next,omitempty"` // the after of the next part; none after the last
}

// placeBehind is the Next of a page whose last file is row of the plan called
// plan: with that name in it, it is no place in any other plan.
func placeBehind(plan string, row int64) string { return plan + "-" + strconv.FormatInt(row, 10) }

// placed takes a Next apart, "" being the place before the first file. ok is false
// for what no page has given out.
func placed(after string) (plan string, row int64, ok bool) {
	if after == "" {
		return "", 0, true
	}
	plan, number, _ := strings.Cut(after, "-")
	row, err := strconv.ParseInt(number, 10, 64)
	return plan, row, err == nil && plan != "" && after == placeBehind(plan, row)
}

// PlanFiles is the next files of a group of the plan called plan, by name, after
// the Next of the part before, "" for the first. That plan has to be the one that
// is ready: a list of another is none for whoever looks at this one's figures. It is none
// either once the sign-in has changed hands, also while the list was read.
func (j *Job) PlanFiles(ctx context.Context, by Caller, here Here, plan, group, after string) (PlanPage, error) {
	page := PlanPage{Plan: plan, Group: group, Files: []PlanFile{}}
	if err := j.allows(by); err != nil {
		return page, err
	}
	known := group == GroupMayNotFit
	for _, g := range planGroups {
		known = known || g.name == group
	}
	of, id, ok := placed(after)
	if !known || !ok || plan == "" {
		return page, ErrNoGroup
	}
	epoch, unread := here.Store.BackupEpoch(ctx)
	roots := here.Resolver.Roots()
	now := func() (*planHead, *planStore, error) {
		j.mu.Lock()
		defer j.mu.Unlock()
		if err := cmp.Or(j.may(by), unread); err != nil {
			return nil, nil, err
		}
		lib, _ := j.library()
		h, db := j.plans.ready, j.plans.db
		if h == nil || db == nil || h.stale(lib, roots, epoch) != "" || plan != h.ID || after != "" && of != h.ID {
			return nil, nil, ErrNoPlan
		}
		return h, db, nil
	}
	h, db, err := now()
	if err != nil {
		return page, err
	}
	files, found, err := db.after(ctx, h.id, group, id, pageOf+1)
	j.back()
	same, _, none := now()
	switch {
	case none != nil: // it was replaced, or went with its sign-in, while it was read
		return page, none
	case same != h:
		return page, ErrNoPlan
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
		page.Files = append(page.Files, f.row(h))
	}
	return page, nil
}

// row is f, a file of the plan h, as a page has it.
func (f file) row(h *planHead) PlanFile {
	row := PlanFile{Path: f.name, Bytes: f.size, Song: f.song}
	if f.root >= 0 {
		row.Source = h.Roots[f.root].Name
	}
	return row
}
