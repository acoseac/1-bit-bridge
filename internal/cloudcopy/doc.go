// Package cloudcopy signs a bridge at home in to its owner's library in 1-bit
// Cloud (backlog B2023) and copies music there. It asks the account service for a
// permission, shows the owner a code that they approve in the signed-in app,
// fetches the token that can add music there, keeps it, and gives it back at
// sign-out. For that library it plans a copy (plan.go): which files a choice of
// music comes to, which of them the library has, and whether the others fit. And
// once somebody has seen a plan and pressed for it, it copies what that plan says
// (copy.go), one batch of files after the other (Send), and says what became of
// each. Nothing is asked and nothing sent before somebody pressed a button, and no
// file at home is changed or removed. Once the bridge is signed in, opening the page
// has it put one question to the account service: whether the permission still stands
// (Job.Stands).
//
// A sign-in belongs to whoever began it, this bridge's console or one paired phone
// (Caller), until its one place is free again. The console reads and presses
// everything, but never sees the code that a phone asked for. Another phone hears
// that the place is taken, and nothing else. And a phone's sign-in ends with its
// pairing (pairing.go). While this bridge cannot tell whether the phone is still
// paired, nothing ends and nothing goes on: every request but the one that ends the
// permission waits.
//
// Three things hold everywhere in the sign-in. Every step is on the disk,
// synced, before the next one acts, so a crash between two steps leaves a state
// the next start can go on from. The sign-in is over only once the service has
// said so, and until then its one place stays taken, since the file is the
// only copy of the secret that can end the permission. And neither secret is
// in a log, an error or an answer (Secret), nor sent to another host (service,
// Library, uploadRequest).
//
// Three hold in the plan. Whatever of the choice is not to be sent is counted
// and named with its reason, and what cannot be looked at stops the plan: a copy
// that left music out without a word would be taken for the whole library. A
// disk of the music is touched only by a goroutine that nobody has to wait for
// (touch). And a plan holds for one library, one sign-in, one set of library
// folders and one state of the index, asked again whenever it is shown (stale).
//
// Four hold in the copy. It sends what the one plan that the press named calls to
// send, for as long as that plan holds, and nothing else: a file that the library had
// by a receipt is compared, and never sent. "Copied" is said of a file only once the
// library has stored its bytes and a last look at home has found it unchanged, and it
// keeps the time at which it was said. What the next step goes by is on the disk
// before that step, so that after a crash no file is sent again that has arrived, and
// no copy goes on that was called paused or cancelled. And no press and no sign-out
// waits for a request, for a disk of the music or for somebody who listens.
package cloudcopy
