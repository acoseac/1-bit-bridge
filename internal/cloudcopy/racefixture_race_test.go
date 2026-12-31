//go:build race

package cloudcopy_test

// largeLibrary is how many files TestALargeLibrary makes a plan of. There are
// fewer under the race detector, where a row of a database costs some fifty
// times as much: the parts are as large as in the other build, and the same
// goroutines are at work at once.
const largeLibrary = 4_000

// largeCopy is how many files TestALargeCopy copies, fewer here for the same reason.
const largeCopy = 20_000

// everyNth is which of a copy's steps some takes: here, where a case costs ten times as
// much and has the same goroutines at work at every step, not each of them.
const everyNth = 3
