package fsutil

import "testing"

// TestHiddenDirLetsTwoShapesOfAlbumNameThrough: of the names that start with a
// dot, a directory is shown only where three or more dots are followed by
// something else, or where one dot is followed by an ASCII digit. Every other
// such name stays hidden: what operating systems, NAS firmware, sync tools and
// the bridge itself leave in a library, and the album names the rule is known
// to miss. A name with no leading dot is never hidden here.
func TestHiddenDirLetsTwoShapesOfAlbumNameThrough(t *testing.T) {
	for _, name := range []string{
		"...And Justice for All", "... And Justice for All", "...Baby One More Time", "....Baby",
		".38 Special", ".5 The Gray Chapter",
		// No leading dot: other rules may skip such a folder, this one never.
		"", "Metallica", "And Justice for All...", "38 Special",
		"lost+found", "@eaDir", "#recycle", "$RECYCLE.BIN",
	} {
		if HiddenDir(name) {
			t.Errorf("HiddenDir(%q) = true, want false", name)
		}
	}
	for _, name := range []string{
		// Dots alone, and two dots before a name: what a Kubernetes volume is
		// made of.
		".", "..", "...", "....", "..data", "..2026_12_22",
		// Albums and artists the rule misses.
		".moneen.", ".Feast", ".hack SIGN OST",
		// Only an ASCII digit right after the one dot counts.
		". 38", ".٣ arabic", "..38 Special",
		".bridge-upload", ".bridge-trash",
		".Trashes", ".Spotlight-V100", ".fseventsd", ".HFS+ Private Directory Data\r",
		".recycle", ".snapshots", ".zfs", ".dropbox.cache", ".stversions",
	} {
		if !HiddenDir(name) {
			t.Errorf("HiddenDir(%q) = false, want true", name)
		}
	}
}
