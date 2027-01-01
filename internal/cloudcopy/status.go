package cloudcopy

import "time"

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
)

// said is what the owner reads: what is the case, and what to do next.
type said struct{ is, next string }

var stateWords = map[string]said{
	StateSignedOut: {"This bridge is not signed in to 1-bit Cloud.", "Sign in to connect it with your library there."},
	StateAsking:    {"This bridge is asking 1-bit Cloud for a code.", "Wait a moment."},
	StateWaiting: {"This bridge is waiting for you to approve its code.",
		"Open the 1-bit app, signed in to your account, and approve the code there."},
	StateFetching: {"You approved this bridge, and it is fetching its permission.", "Wait a moment."},
	StateSignedIn: {"This bridge is signed in to 1-bit Cloud. It copies the music of a plan that you start, and nothing else.", ""},
	StateEnding: {"The permission may still exist in your account: 1-bit Cloud has not confirmed yet that it is over.",
		"This bridge tries again by itself. If you cannot wait, have it forget the sign-in, and remove this bridge in your account."},
}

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
	reasonBusy:    {"1-bit Cloud is busy.", "This bridge tries again by itself."},
	reasonFailing: {"1-bit Cloud answered with an error.", "This bridge tries again by itself."},
}

// What the owner reads while the disk does not have a state yet, and what to
// do once a write of it has failed.
const (
	notOnDisk        = " This is not on this bridge's disk yet."
	signOutNotOnDisk = " The sign-out may not be on this bridge's disk yet: until it is, a restart can bring the sign-in back."
	checkTheDisk     = " Check that this bridge's disk is neither full nor read-only."
)

// Status is what the console says of the sign-in: local state alone, and never
// a secret or the grant's id. The code is there while it can be approved, the
// library while the bridge is signed in.
type Status struct {
	State         string     `json:"state"`
	Code          string     `json:"code,omitempty"`
	CodeExpiresAt *time.Time `json:"codeExpiresAt,omitempty"`
	LibraryName   string     `json:"libraryName,omitempty"`
	LibraryURL    string     `json:"libraryURL,omitempty"`
	Reason        string     `json:"reason,omitempty"`
	Message       string     `json:"message"`
	Next          string     `json:"next,omitempty"`
	// NotSaved: a write of this state has failed, or, for a sign-out, the disk
	// does not have it yet.
	NotSaved bool `json:"notSaved,omitempty"`
	// MayForget: SignOut takes a forget now. StateEnding alone does not say so,
	// since it stands on until the disk has the end that the service confirmed.
	MayForget bool `json:"mayForget,omitempty"`
}

// Status answers at once: it asks neither the service nor the disk.
func (j *Job) Status() Status {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.status()
}

// status is Status for a caller that holds mu.
func (j *Job) status() Status {
	if j.broken != "" {
		w := reasonWords[j.broken]
		return Status{State: StateUnavailable, Reason: j.broken, Message: w.is, Next: w.next}
	}
	rec, st := j.rec, Status{State: StateEnding, Reason: j.trouble, NotSaved: j.disk != ""}
	switch {
	case rec.step == stepNone || rec.step == stepEnding:
		st.NotSaved, st.MayForget = !j.saved, rec.step == stepEnding
		if rec.step == stepNone && j.saved {
			st.State = StateSignedOut
		}
	case rec.step == stepActive && j.saved:
		st.State, st.LibraryName, st.LibraryURL = StateSignedIn, rec.libraryName, rec.library.URL
	case rec.step == stepIssued || rec.step == stepActive || rec.approved:
		st.State = StateFetching
	case rec.step == stepAsking || !j.saved:
		st.State = StateAsking
	default:
		st.State = StateWaiting
		if j.clock.now().Before(rec.expires) {
			st.Code, st.CodeExpiresAt = rec.code, &rec.expires
		} else if st.Reason == "" {
			st.Reason = reasonCodeExpired
		}
	}
	j.say(&st)
	return st
}

// say puts st in words: the state, what is in its way, and the disk.
func (j *Job) say(st *Status) {
	w, over := stateWords[st.State], j.rec.step == stepNone || j.rec.step == stepEnding
	switch why := reasonWords[st.Reason]; {
	case j.rec.step == stepNone && j.rec.reason != "":
		w = reasonWords[j.rec.reason]
	case st.Reason != "" && over:
		w.is += " " + why.is
	case st.Reason != "":
		w = said{w.is + " " + why.is, why.next}
	}
	if also := reasonWords[reasonForgotten]; j.rec.forgotten && w != also {
		w = said{w.is + " " + also.is, w.next + " " + also.next}
	}
	switch {
	case st.NotSaved && over:
		w.is += signOutNotOnDisk
	case st.NotSaved:
		w.is += notOnDisk
	}
	if j.disk != "" {
		w.next += checkTheDisk
	}
	st.Message, st.Next = w.is, w.next
	switch {
	case st.Reason != "":
	case j.disk != "":
		st.Reason = reasonNotSaved
	default:
		st.Reason = j.rec.reason
	}
}
