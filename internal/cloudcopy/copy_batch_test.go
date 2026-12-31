package cloudcopy

import (
	"fmt"
	"strings"
	"testing"
)

// TestWhatOneBatchTakes: the next files in their order, as many as go into it. A folder
// that does not go in whole is left for the next batch, unless it begins this one. A
// correction file goes with its song, whatever lies between the two, and what is larger
// than a batch goes alone.
func TestWhatOneBatchTakes(t *testing.T) {
	const most, bytes = 3, 100
	// Each file is its name, its size and, for a correction file, its song.
	for _, c := range []struct{ name, files, want string }{
		{"nothing", "", ""},
		{"all that there is", "A/1 40; A/2 60", "A/1 A/2"},
		{"a byte too many", "A/1 40; B/1 61", "A/1"},
		{"a file too many", "A/1 1; B/1 1; C/1 1; D/1 1", "A/1 B/1 C/1"},
		{"a folder with a file too many", "A/1 1; B/1 1; B/2 1; B/3 1", "A/1"},
		{"a folder with a byte too many", "A/1 41; B/1 30; B/2 30", "A/1"},
		{"a folder larger than a batch", "A/1 1; A/2 1; A/3 1; A/4 1", "A/1 A/2 A/3"},
		{"a whole folder before another", "A/1 1; B/1 1; B/2 1; C/1 1", "A/1 B/1 B/2"},
		{"a folder around another", "A/1 1; A/B/1 1; A/C 1; A/D 1", "A/1 A/B/1"},
		{"a file larger than a batch", "A/1 500; A/2 1", "A/1"},
		{"a file larger than a batch, after another", "A/1 1; B/1 500", "A/1"},
		{"sizes that no number holds together", "A/1 9223372036854775807; A/2 9223372036854775807", "A/1"},
		{"a song far from its correction file", "A/1 1; A/2 1; A/3 1; A/1c 1 A/1", "A/1 A/1c A/2"},
		{"a correction file before its song", "A/1c 1 A/2; A/1d 1; A/2 1; A/3 1", "A/1c A/2 A/1d"},
		{"a song that goes in without its correction file", "A/1 1; A/2 1; B/1 1; B/1c 1 B/1", "A/1 A/2"},
		{"a song of more files than a batch", "A/1 1; A/1a 1 A/1; A/1b 1 A/1; A/1c 1 A/1", "A/1 A/1a A/1b"},
	} {
		var files []file
		for _, one := range strings.Split(c.files, "; ") {
			var f file
			if n, _ := fmt.Sscan(one, &f.name, &f.size, &f.song); n >= 2 {
				files = append(files, f)
			}
		}
		var names []string
		for _, f := range pick(files, most, bytes) {
			names = append(names, f.name)
		}
		if got := strings.Join(names, " "); got != c.want {
			t.Errorf("%s: of %q a batch takes %q, want %q", c.name, c.files, got, c.want)
		}
	}
}
