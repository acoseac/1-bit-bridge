package backup

import "testing"

// requireDirectlyIn holds directlyIn to want for the database at db and the data
// directory dataDir.
func requireDirectlyIn(t *testing.T, db, dataDir string, want bool) {
	t.Helper()
	if got := directlyIn(db, dataDir); got != want {
		t.Errorf("directlyIn(%q, %q) = %v, want %v", db, dataDir, got, want)
	}
}

// TestADatabaseIsDirectlyInItsDataDirectoryHoweverItIsSpelled: a database right
// below the data directory lies directly in it, whatever spelling its caller gives
// the directory, a filesystem's root included; one below a folder of it, or in
// another directory, does not. The roots Windows alone has are a table of their
// own (TestADatabaseInAVolumesRootIsDirectlyInIt).
func TestADatabaseIsDirectlyInItsDataDirectoryHoweverItIsSpelled(t *testing.T) {
	for _, tc := range []struct {
		db, dataDir string
		want        bool
	}{
		{"/data/bridge.db", "/data", true},
		{"/data/bridge.db", "/data/", true},
		{"/data/bridge.db", "/data/state/..", true},
		{"/bridge.db", "/", true},
		{"data/bridge.db", "data", true},
		{"data/bridge.db", "./data", true},
		{"bridge.db", ".", true},
		{"/data/state/bridge.db", "/data", false},
		{"/data/bridge.db", "/data/state", false},
		{"/data2/bridge.db", "/data", false},
		{"/data/bridge.db", "/", false},
		{"/data/bridge.db", "data", false},
	} {
		requireDirectlyIn(t, tc.db, tc.dataDir, tc.want)
	}
}
