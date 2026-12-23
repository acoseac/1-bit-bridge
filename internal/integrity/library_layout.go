package integrity

// LibraryLayout is where the library lies: its configured roots, and the
// bridge's data directory, which a root may hold.
type LibraryLayout struct {
	Roots   []string
	DataDir string
}
