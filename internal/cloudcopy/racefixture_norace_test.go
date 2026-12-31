//go:build !race

package cloudcopy_test

// largeLibrary is how many files TestALargeLibrary makes a plan of; the race
// build's copy says why there are two.
const largeLibrary = 20_000
