//go:build unix

package cloudcopy_test

import (
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
	"github.com/acoseac/1-bit-bridge/internal/fsutil/fsutiltest"
)

// TestWhatIsNoFileIsNamed: a named pipe or a socket that is called like a song or
// like a cover is no kind of file a library takes, a link to one is a link, and
// the plan waits for nobody to write to a pipe.
func TestWhatIsNoFileIsNamed(t *testing.T) {
	h := newCloud(t).home()
	h.Songs("Music/A/1.flac")
	cover := h.At("Music/A/cover.jpg")
	fsutiltest.MakeFIFO(t, cover)
	_, pipe := fsutiltest.PlantNotAFiles(t, h.At("Music/A"))
	h.Index("Music/A/Pipe.flac")
	for _, choice := range []struct {
		of   cloudcopy.Choice
		want cloudcopy.Files
	}{
		{sources("Music"), cloudcopy.Files{
			cloudcopy.GroupToSend: {"Music/A/1.flac"},
			cloudcopy.GroupKind:   {"Music/A/Pipe.flac", "Music/A/Socket.flac", "Music/A/cover.jpg"},
			cloudcopy.GroupLink:   {"Music/A/Linked-Pipe.flac", "Music/A/Null.flac"},
		}},
		{aList("A/1.flac", "A/Pipe.flac"), cloudcopy.Files{
			cloudcopy.GroupToSend: {"Music/A/1.flac"},
			cloudcopy.GroupKind:   {"Music/A/Pipe.flac"},
		}},
	} {
		h.Choose(choice.of)
		made := make(chan struct{})
		go func() {
			defer close(made)
			for by := time.Now().Add(time.Minute); h.Status().State == cloudcopy.PlanMaking && time.Now().Before(by); {
				time.Sleep(2 * time.Millisecond)
			}
		}()
		if !fsutiltest.AwaitPastFIFOs(t, "the plan of "+choice.of.Kind, 20*time.Second, made, pipe, cover) {
			return
		}
		h.Holds(choice.want)
	}
}
