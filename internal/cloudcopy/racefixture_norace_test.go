//go:build !race

package cloudcopy_test

// largeLibrary is how many files TestALargeLibrary makes a plan of; the race
// build's copy says why there are two.
const largeLibrary = 20_000

// largeCopy is how many files TestALargeCopy copies.
const largeCopy = 200_000

// everyNth is which of a test's cases some takes.
const everyNth = 1
