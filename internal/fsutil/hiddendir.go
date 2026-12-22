package fsutil

import "strings"

// HiddenDir reports whether a directory of that name in a library is hidden by
// its leading dot: not walked, not indexed, not listed. A name with no leading
// dot never is, whatever other rules say of it.
//
// Nearly every dot-named directory in a library belongs to something else:
// macOS's .Trashes, .Spotlight-V100 and .fseventsd, a Samba share's .recycle,
// .zfs and .snapshots, .dropbox.cache and .stversions, the bridge's own
// .bridge-upload and .bridge-trash. That list has no end, so the dot is the
// rule, and no list of names replaces it. Two shapes are let through, because
// a folder of such a name is an album's or an artist's:
//
//   - three or more dots, then something else: "...And Justice for All",
//     "....Baby";
//   - one dot, then an ASCII digit: ".38 Special", ".5 The Gray Chapter".
//
// Every other one stays hidden. Dots alone name nothing. Two dots and a name
// are the links a Kubernetes volume is made of (..data, ..2026_12_22). One dot
// and a letter is how systems and tools name their own folders, so an artist
// of such a name (.moneen., .hack SIGN OST) is missed: the folder has to be
// renamed.
//
// It answers for DIRECTORIES alone. A file whose name starts with a dot is
// never library content, whatever follows the dot (macOS's "._01
// Blackened.flac", the ".01.flac.bridge-root" beside a trashed track), so a
// caller asks a file for its leading dot and never asks this.
func HiddenDir(name string) bool {
	rest := strings.TrimLeft(name, ".")
	switch len(name) - len(rest) {
	case 0:
		return false
	case 1:
		return rest == "" || rest[0] < '0' || rest[0] > '9'
	case 2:
		return true
	default:
		return rest == ""
	}
}
