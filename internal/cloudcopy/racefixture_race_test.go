//go:build race

package cloudcopy_test

// largeLibrary is how many files TestALargeLibrary makes a plan of. There are
// fewer under the race detector, where a row of a database costs some fifty
// times as much: the parts are as large as in the other build, and the same
// goroutines are at work at once.
const largeLibrary = 4_000
