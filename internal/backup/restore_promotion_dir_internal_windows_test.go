package backup

import "testing"

// TestADatabaseInAVolumesRootIsDirectlyInIt: a database right below a share's root
// or a drive's lies directly in it. filepath.Dir ends such a root in a separator
// and filepath.Clean leaves a share's as it is spelled, so the two were compared as
// two directories where the config named the share with no separator, and the
// restore went by path there (backlog B1178).
func TestADatabaseInAVolumesRootIsDirectlyInIt(t *testing.T) {
	for _, tc := range []struct {
		db, dataDir string
		want        bool
	}{
		{`\\host\share\bridge.db`, `\\host\share`, true},
		{`\\host\share\bridge.db`, `\\host\share\`, true},
		{`C:\bridge.db`, `C:\`, true},
		{`\\host\share\data\bridge.db`, `\\host\share\data`, true},
		{`\\host\share\data\bridge.db`, `\\host\share`, false},
		{`\\host\share\bridge.db`, `\\host\other`, false},
		{`C:\data\bridge.db`, `C:\`, false},
	} {
		requireDirectlyIn(t, tc.db, tc.dataDir, tc.want)
	}
}
