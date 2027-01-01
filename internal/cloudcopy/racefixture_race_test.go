//go:build race

package cloudcopy_test

// largeLibrary is how many files TestALargeLibrary makes a plan of. There are
// fewer under the race detector, where a row of a database costs some fifty
// times as much: the parts are as large as in the other build, and the same
// goroutines are at work at once.
const largeLibrary = 4_000

// largeCopy is how many files TestALargeCopy copies, fewer here for the same reason.
const largeCopy = 20_000

// everyNth is which of a test's cases some takes: here few of them, since a case costs four
// times as much and has the same goroutines at work as the next. It is a prime number, so
// that a list of steps and of what can happen at each comes to everything that can.
const everyNth = 17
