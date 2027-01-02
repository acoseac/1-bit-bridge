package cloudcopy

import (
	"cmp"
	"time"
)

// The states a Status names.
const (
	StateUnavailable = "unavailable" // off until the bridge's next start
	StateSignedOut   = "signed-out"
	StateAsking      = "asking"    // no code to show yet
	StateWaiting     = "waiting"   // the owner approves the code
	StateFetching    = "fetching"  // approved, and the permission is on its way
	StateSignedIn    = "signed-in" // the one state in which music may be added
	StateEnding      = "ending"    // nothing has confirmed yet that it is over
)

// The reasons a Status gives beside its state.
const (
	reasonNoLock         = "no-lock"
	reasonFileUnreadable = "file-unreadable"
	reasonFileDamaged    = "file-damaged"
	reasonSignedOut      = "signed-out"
	reasonForgotten      = "forgotten"
	reasonOver           = "over"
	reasonRefused        = "refused"
	reasonServiceOff     = "service-off"
	reasonBadAddress     = "bad-library-address"
	reasonCodeExpired    = "code-expired"
	reasonLibraryOff     = "library-not-available"
	reasonUnreachable    = "unreachable"
	reasonCertificate    = "certificate"
	reasonBusy           = "busy"
	reasonFailing        = "failing"
	reasonNotSaved       = "not-saved"
	reasonUnpaired       = "unpaired"
	reasonPairings       = "pairings-unreadable"
)

// said is what the owner reads: what is the case, and what to do next.
type said struct{ is, next string }

var stateWords = map[string]said{
	StateSignedOut: {"This bridge is not signed in to 1-bit Cloud.", "Sign in to connect it with your library there."},
	StateAsking:    {"This bridge is asking 1-bit Cloud for a code.", "Wait a moment."},
	StateWaiting: {"This bridge is waiting for you to approve its code.",
		"Open the 1-bit app, signed in to your account, and approve the code there."},
	StateFetching: {"You approved this bridge, and it is fetching its permission.", "Wait a moment."},
	StateSignedIn: {"This bridge is signed in to 1-bit Cloud. It copies only what you choose and start here.", ""},
	StateEnding: {"The permission may still exist in your account: 1-bit Cloud has not confirmed yet that it is over.",
		"This bridge tries again by itself. If you cannot wait, have it forget the sign-in, and remove this bridge in your account."},
}

// phoneWords are the words for a phone's sign-in where those above are another's to read: the
// console's while the phone approves, and, once it is signed in, the phone's own as well.
var phoneWords = map[string]said{
	StateWaiting:  {"This bridge is waiting for the approval on the phone that set this up.", "Open the 1-bit app there and approve it, or cancel it here."},
	StateFetching: {"This bridge was approved, and it is fetching its permission.", "Wait a moment."},
	StateSignedIn: {"This bridge is signed in to 1-bit Cloud. It copies only what is chosen and started on the phone that set this up, or on the bridge's own console.", ""},
}

// unreadablePairings is why nothing goes on for a phone, in a sign-in and in a copy.
var unreadablePairings = said{"This bridge cannot read its list of paired devices (tokens.json in its data directory), so it cannot tell whether the phone that set this up is still one of them.",
	"It goes on by itself once it can. Check who owns the file and who may read it."}

var reasonWords = map[string]said{
	reasonNoLock: {"This bridge does not sign in to 1-bit Cloud: it does not hold the lock of its data directory, so another bridge may be using the same files.",
		"Stop the other bridge, then restart this one."},
	reasonFileUnreadable: {"This bridge could not read its sign-in to 1-bit Cloud (" + FileName + " in its data directory).",
		"Check who owns the file and who may read it, then restart this bridge."},
	reasonFileDamaged: {"This bridge does not understand its sign-in to 1-bit Cloud (" + FileName + " in its data directory), and has left the file as it is.",
		"If a newer release wrote it, go back to that release. Otherwise remove this bridge in your account, delete the file and restart this bridge."},
	reasonSignedOut: {"This bridge is signed out, and its permission is over.", "Sign in to connect it again."},
	reasonForgotten: {"This bridge has forgotten a sign-in, whose permission may still exist in your account.",
		"Remove this bridge in your 1-bit Cloud account if it is still there."},
	reasonOver:       {"The sign-in is over: it was declined, it took too long, or it was ended in your account.", "Sign in again."},
	reasonRefused:    {"1-bit Cloud did not accept this bridge's request.", "Check the library's name in this bridge's settings, then sign in again."},
	reasonServiceOff: {"1-bit Cloud does not offer this at the moment.", "Try again later."},
	reasonBadAddress: {"1-bit Cloud named an address for your library that this bridge does not trust, so it ended the sign-in.",
		"Update this bridge, then sign in again."},
	reasonCodeExpired: {"By this bridge's clock the code has run out.",
		"If you have just approved it, wait a moment. Otherwise sign out and sign in again, and check the bridge's clock."},
	reasonLibraryOff:  {"Your library is not running at the moment.", "This bridge asks again by itself."},
	reasonUnreachable: {"1-bit Cloud cannot be reached.", "This bridge tries again by itself. Check its internet connection."},
	reasonCertificate: {"The certificate that 1-bit Cloud showed did not pass the check.",
		"This bridge tries again by itself. Check its clock, and whether something on your network opens secure connections."},
	reasonBusy:     {"1-bit Cloud is busy.", "This bridge tries again by itself."},
	reasonFailing:  {"1-bit Cloud answered with an error.", "This bridge tries again by itself."},
	reasonUnpaired: {"The phone that set this up is no longer paired with this bridge.", "Sign in to connect it again."},
	reasonPairings: unreadablePairings,
}

// What the owner reads while the disk does not have a state yet, and what to
// do once a write of it has failed.
const (
	notOnDisk        = " This is not on this bridge's disk yet."
	signOutNotOnDisk = " The sign-out may not be on this bridge's disk yet: until it is, a restart can bring the sign-in back."
	checkTheDisk     = " Check that this bridge's disk is neither full nor read-only."
)

// Status is what one caller reads of the sign-in: local state alone, and never a
// secret or the grant's id. The code is there for whoever began the sign-in alone,
// while it can be approved, and the library while the bridge is signed in. A phone
// reads of a sign-in that is another's SignedIn and Yours, and nothing else.
type Status struct {
	State         string     `json:"state,omitempty"`
	Code          string     `json:"code,omitempty"`
	CodeExpiresAt *time.Time `json:"codeExpiresAt,omitempty"`
	LibraryName   string     `json:"libraryName,omitempty"`
	LibraryURL    string     `json:"libraryURL,omitempty"`
	Reason        string     `json:"reason,omitempty"`
	Message       string     `json:"message,omitempty"`
	Next          string     `json:"next,omitempty"`
	// NotSaved: a write of this state has failed, or, for a sign-out, the disk
	// does not have it yet.
	NotSaved bool `json:"notSaved,omitempty"`
	// MayForget: SignOut takes a forget now. StateEnding alone does not say so,
	// since it stands on until the disk has the end that the service confirmed.
	MayForget bool `json:"mayForget,omitempty"`
	// Checking: whether the permission still stands was asked (Stands) and is not
	// answered yet, so what State says may be over in the owner's account.
	Checking bool `json:"checking,omitempty"`
	// Phone is for the console: what the phone is called that the sign-in belongs
	// to, by its pairing. The name is the phone's own text, whatever it holds.
	Phone string `json:"phone,omitempty"`
	// SignedIn and Yours are for a phone: whether the one place for a sign-in is
	// taken, at whatever step, and whether by a sign-in of this phone's.
	SignedIn *bool `json:"signedIn,omitempty"`
	Yours    *bool `json:"yours,omitempty"`
}

// Status answers at once: it asks neither the service nor the disk.
func (j *Job) Status(by Caller) Status {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.status(by)
}

// status is Status for a caller that holds mu. Nothing else makes one, so whatever
// an answer is about, nobody reads in it what is not theirs.
func (j *Job) status(by Caller) Status {
	if j.may(by) == ErrNotYours {
		return Status{SignedIn: new(true), Yours: new(false)}
	}
	own := by.phone == j.rec.byToken // a console's sign-in has none, as the console has
	o := j.outline(own)
	st := Status{State: o.State, Reason: o.Reason, Message: o.Message, Next: o.Next, NotSaved: o.NotSaved, MayForget: o.MayForget, Checking: j.standing != nil}
	switch taken := !j.free(); {
	case j.broken != "":
	case !by.console:
		st.SignedIn, st.Yours = new(taken), new(taken)
	case taken && !own:
		st.Phone = cmp.Or(j.phone, "a paired phone")
	}
	if o.State == StateSignedIn {
		st.LibraryName, st.LibraryURL = j.rec.libraryName, j.rec.library.URL
	}
	if o.good {
		st.Code, st.CodeExpiresAt = j.rec.code, new(j.rec.expires)
	}
	return st
}

// outline is all that the log is told of a state, and what a Status is made of:
// it holds neither the code, nor the library's address or name, nor a phone's.
type outline struct {
	State, Reason, Message, Next string
	NotSaved, MayForget          bool
	good                         bool // whoever began the sign-in can still approve its code
}

// outline says how things stand, for a caller that holds mu: to whoever began the
// sign-in, or with own false to the console about a phone's.
func (j *Job) outline(own bool) outline {
	if j.broken != "" {
		w := reasonWords[j.broken]
		return outline{State: StateUnavailable, Reason: j.broken, Message: w.is, Next: w.next}
	}
	rec, o := j.rec, outline{State: StateEnding, Reason: j.trouble, NotSaved: j.disk != ""}
	if j.blind && rec.owned() {
		o.Reason = reasonPairings
	}
	switch {
	case rec.step == stepNone || rec.step == stepEnding:
		o.NotSaved, o.MayForget = !j.saved, rec.step == stepEnding
		if j.free() {
			o.State = StateSignedOut
		}
	case rec.step == stepActive && j.saved:
		o.State = StateSignedIn
	case rec.step == stepIssued || rec.step == stepActive || rec.approved:
		o.State = StateFetching
	case rec.step == stepAsking || !j.saved:
		o.State = StateAsking
	default:
		o.State = StateWaiting
		if o.good = own && j.clock.now().Before(rec.expires); own && !o.good && o.Reason == "" {
			o.Reason = reasonCodeExpired
		}
	}
	j.say(&o, own)
	return o
}

// say puts o in words: the state, what is in its way, and the disk.
func (j *Job) say(o *outline, own bool) {
	w, over := stateWords[o.State], j.rec.step == stepNone || j.rec.step == stepEnding
	if theirs, ok := phoneWords[o.State]; ok && (!own || o.State == StateSignedIn && j.rec.owned()) {
		w = theirs
	}
	switch why := reasonWords[o.Reason]; {
	case j.rec.step == stepNone && j.rec.reason != "":
		w = reasonWords[j.rec.reason]
	case o.Reason != "" && over:
		w.is += " " + why.is
	case o.Reason != "":
		w = said{w.is + " " + why.is, why.next}
	}
	if also := reasonWords[reasonForgotten]; j.rec.forgotten && w != also {
		w = said{w.is + " " + also.is, w.next + " " + also.next}
	}
	switch {
	case o.NotSaved && over:
		w.is += signOutNotOnDisk
	case o.NotSaved:
		w.is += notOnDisk
	}
	if j.disk != "" {
		w.next += checkTheDisk
	}
	o.Message, o.Next = w.is, w.next
	switch {
	case o.Reason != "":
	case j.disk != "":
		o.Reason = reasonNotSaved
	default:
		o.Reason = j.rec.reason
	}
}
