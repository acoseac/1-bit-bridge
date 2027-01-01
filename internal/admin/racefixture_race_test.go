//go:build race

package admin

// raceBuild says that this build carries the race detector, for a fixture that
// is too dear under it (fullSizeOnly). internal/manifest has a pair of its own,
// whose comment gives the measurements.
const raceBuild = true
