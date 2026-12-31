// Package cloudcopy signs a bridge at home in to its owner's library in 1-bit
// Cloud (backlog B2023): it asks the account service for a permission, shows
// the owner a code that they approve in the signed-in app, fetches the token
// that can add music there, keeps it, and gives it back at sign-out. For that
// library it plans a copy (plan.go): which files a choice of music comes to,
// which of them the library has, and whether the others fit. Send brings one
// batch of files into it and says what became of each. Nothing calls Send yet,
// so nothing is copied, and nothing is asked before somebody pressed a button.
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
package cloudcopy
