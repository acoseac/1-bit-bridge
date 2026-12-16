package manifest

import (
	"io/fs"
	"sync/atomic"
)

// SettleHooks are the points a test stands in at in the settle of the
// database a full restore replaces (SettleForPromotion), each nil in
// production and set only through SetSettleHooksForTest.
type SettleHooks struct {
	// Lstat answers the sweep's look at each sidecar, by its path.
	Lstat func(path string) (fs.FileInfo, error)
	// Remove stands in for the sweep's removal of a sidecar that is no regular file.
	Remove func(path string) error
	// Inspect answers the settle's second look at each of the store's paths,
	// by its path, once its sweep is done.
	Inspect func(path string) (fs.FileInfo, error)
	// LinkCount answers the count of the links to the database and to each of
	// its sidecars, by its path, in place of LinkCountForTest.
	LinkCount func(path string) (uint64, error)
	// BeforeOpen runs just before the settle's open, failing it with its error.
	BeforeOpen func(path string) error
	// Skip, answering true, skips the SQLite settle; the check after it still runs.
	Skip func() bool
	// Checkpoint answers for the settle's checkpoint once SQLite has run it,
	// and its recovery of the database before it.
	Checkpoint func() (busy, log, checkpointed int, err error)
	// Stat answers the check after the settle's look at a sidecar, by its path.
	Stat func(path string) (fs.FileInfo, error)
	// BeforeCheck runs once the settle's connection has closed, just before the check after it.
	BeforeCheck func(path string)
}

// settleHooks holds the hooks a test installed, which a settle reads once.
var settleHooks atomic.Pointer[SettleHooks]

// SetSettleHooksForTest installs h for every settle until the function it
// returns puts back the hooks h replaced. Production code never calls it.
func SetSettleHooksForTest(h SettleHooks) (restore func()) {
	prev := settleHooks.Swap(&h)
	return func() { settleHooks.Store(prev) }
}

// LinkCountForTest is the settle's own count of the links to the regular file
// at path, 0 for any other entry, which a LinkCount hook may answer through.
func LinkCountForTest(path string) (uint64, error) { return linkCount(path) }
