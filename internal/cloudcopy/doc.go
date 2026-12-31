// Package cloudcopy signs a bridge at home in to its owner's library in 1-bit
// Cloud (backlog B2023): it asks the account service for a permission, shows
// the owner a code that they approve in the signed-in app, fetches the token
// that can add music there, keeps it, and gives it back at sign-out. Send
// brings one batch of files into that library and says what became of each;
// nothing calls it yet, so nothing is copied, and nothing is asked before
// somebody pressed a button.
//
// Three things hold everywhere in it. Every step is on the disk, synced,
// before the next one acts, so a crash between two steps leaves a state the
// next start can go on from. The sign-in is over only once the service has
// said so, and until then its one place stays taken, since the file is the
// only copy of the secret that can end the permission. And neither secret is
// in a log, an error or an answer (Secret), nor sent to another host (service,
// Library, uploadRequest).
package cloudcopy
