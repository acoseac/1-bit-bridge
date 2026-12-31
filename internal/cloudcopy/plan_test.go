package cloudcopy_test

import (
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// The plans that this package makes, before the owner's library as the receiver
// of another bridge is it, and without the console: what is taken, under which
// name, and in which group it is.

// TestAPlanOfASourceSaysWhereEveryFileOfItGoes: the first whole way, from the
// folders on the disk to the library's word for each file.
func TestAPlanOfASourceSaysWhereEveryFileOfItGoes(t *testing.T) {
	c := newCloud(t)
	c.got("Artist/Album/02.flac", "sent by a bridge")
	c.has("Artist/Album/03.flac", "of the same size")
	c.has("Artist/Album/04.flac", "another file altogether")
	h := c.home()
	h.Songs("Music/Artist/Album/01.flac")
	h.Put("Music/Artist/Album/02.flac", "sent by a bridge")
	h.Put("Music/Artist/Album/03.flac", "of an equal size")
	h.Put("Music/Artist/Album/04.flac", "shorter")
	h.Put("Music/Artist/Album/cover.jpg", "a picture")
	h.Put("Music/Artist/Album/cover.png", "a picture of a kind that no library takes")
	h.Put("Music/Artist/Album/empty.flac", "")
	h.Put("Music/Artist/Album/large.flac", strings.Repeat("x", 1<<20+1))
	h.Put("Music/Artist/"+strings.Repeat("n", 201)+".flac", "a name past the library's bound")
	h.Put("Music/bridge-data/song.flac", "in the place of the library's own files")
	before := under(t, h.Music)

	h.Plan("Music")
	st := h.Holds(cloudcopy.Files{
		cloudcopy.GroupToSend:   {"Music/Artist/Album/01.flac", "Music/Artist/Album/cover.jpg"},
		cloudcopy.GroupThere:    {"Music/Artist/Album/02.flac"},
		cloudcopy.GroupSameSize: {"Music/Artist/Album/03.flac"},
		cloudcopy.GroupOther:    {"Music/Artist/Album/04.flac"},
		cloudcopy.GroupKind:     {"Music/Artist/Album/cover.png"},
		cloudcopy.GroupEmpty:    {"Music/Artist/Album/empty.flac"},
		cloudcopy.GroupTooLarge: {"Music/Artist/Album/large.flac"},
		cloudcopy.GroupName:     {"Music/Artist/" + strings.Repeat("n", 201) + ".flac", "Music/bridge-data/song.flac"},
	})
	need := int64(len("the song Music/Artist/Album/01.flac") + len("a picture"))
	if st.Room == nil || st.Room.NeededBytes != need || st.Room.AvailableBytes == nil || *st.Room.AvailableBytes != 1<<40 || st.Room.ShortBytes != nil {
		t.Errorf("the room is %+v, want %d bytes of %d", st.Room, need, int64(1<<40))
	}
	if st.Complete == nil || !*st.Complete || st.Before != nil || st.Progress != nil || len(st.Notes) != 0 {
		t.Errorf("the plan says %+v", st)
	}
	if was := c.was(); !slices.Equal(was, []string{"capacity", "check", "capacity"}) {
		t.Errorf("the library was asked %v", was)
	}
	if after := under(t, h.Music); !slices.Equal(before, after) {
		t.Errorf("the music is %v, and was %v", after, before)
	}
}

// TestTwoFilesOfOneName: neither is sent, whatever their sizes and whichever the
// walk came to first, and each is named with its library folder. One that is
// empty claims its name all the same; a kind of file that no library takes
// claims none.
func TestTwoFilesOfOneName(t *testing.T) {
	h := newCloud(t).home("Attic", "Cellar")
	h.Songs("Attic/A/1.flac", "Cellar/A/1.flac", "Attic/A/5.flac")
	h.Put("Attic/A/2.flac", "one")
	h.Put("Cellar/A/2.flac", "two")
	h.Put("Attic/A/3.flac", "")
	h.Put("Cellar/A/3.flac", "a song")
	h.Put("Attic/A/cover.png", "a picture")
	h.Put("Cellar/A/cover.png", "another")
	h.Plan("Cellar", "Attic")
	st := h.Holds(cloudcopy.Files{
		cloudcopy.GroupToSend: {"Attic/A/5.flac"},
		cloudcopy.GroupTwoHere: {"Attic/A/1.flac", "Cellar/A/1.flac", "Attic/A/2.flac", "Cellar/A/2.flac",
			"Attic/A/3.flac", "Cellar/A/3.flac"},
		cloudcopy.GroupKind: {"Attic/A/cover.png", "Cellar/A/cover.png"},
	})
	if want := int64(len("the song Attic/A/5.flac")); st.Room.NeededBytes != want {
		t.Errorf("%d bytes are to be sent, want the %d of the one song", st.Room.NeededBytes, want)
	}
}

// TestAFileChosenTwiceIsThereOnce, with a library folder inside another, both
// chosen.
func TestAFileChosenTwiceIsThereOnce(t *testing.T) {
	h := newCloud(t).home("Attic", "Attic/Deep")
	h.Songs("Attic/1.flac", "Attic/Deep/2.flac")
	again := h.Row("Attic/Deep/2.flac") // as the scan of the inner folder has it
	again.Path = "Deep/2.flac"
	h.Add(again)
	all := cloudcopy.Files{cloudcopy.GroupToSend: {"Attic/1.flac", "Attic/Deep/2.flac"}}
	h.Plan("Deep", "Attic")
	h.Holds(all)
	h.Plan("Attic")
	h.Holds(all)
	h.Plan("Deep")
	h.Holds(cloudcopy.Files{cloudcopy.GroupToSend: {"Deep/2.flac"}})
}

// TestAFileWhereAnotherNeedsAFolder: a name that is a file's in one library
// folder and a folder's in another cannot be both in one library. It is found
// over the whole plan, though more files sort between the two than the library
// is asked about at a time.
func TestAFileWhereAnotherNeedsAFolder(t *testing.T) {
	c := newCloud(t)
	h := c.home("Attic", "Cellar")
	h.Songs("Attic/Set.flac", "Cellar/Set.flac/01.flac", "Cellar/Set.flac/Disc 2/02.flac")
	var send []string
	for n := range 1100 {
		name := fmt.Sprintf("Cellar/Set.flac (live)/%04d.flac", n)
		h.Put(name, "a song")
		send = append(send, name)
	}
	for _, name := range []string{"Cellar/Set.flac-bonus.flac", "Cellar/Set.flac0.flac"} {
		h.Put(name, "a neighbour in the order of names")
		send = append(send, name)
	}
	h.Plan("Attic", "Cellar")
	h.Holds(cloudcopy.Files{
		cloudcopy.GroupToSend:  send,
		cloudcopy.GroupTwoHere: {"Attic/Set.flac", "Cellar/Set.flac/01.flac", "Cellar/Set.flac/Disc 2/02.flac"},
	})
	if parts := c.checks(); len(parts) != 2 || len(parts[0]) != 1000 || len(parts[1]) != 102 {
		t.Errorf("the library is asked in %d parts", len(parts))
	}
}

// TestNamesThatDifferInCaseAlone are both sent, and named as two that may not
// both fit: this bridge does not know the disk of the library.
func TestNamesThatDifferInCaseAlone(t *testing.T) {
	h := newCloud(t).home("Attic", "Cellar")
	h.Songs("Attic/Die Ärzte/Song.flac", "Attic/Die Ärzte/Other.flac", "Cellar/die ärzte/song.flac")
	h.Plan("Attic", "Cellar")
	st := h.Holds(cloudcopy.Files{
		cloudcopy.GroupToSend:    {"Attic/Die Ärzte/Other.flac", "Attic/Die Ärzte/Song.flac", "Cellar/die ärzte/song.flac"},
		cloudcopy.GroupMayNotFit: {"Attic/Die Ärzte/Song.flac", "Cellar/die ärzte/song.flac"},
	})
	if len(st.Groups) == 0 || st.Room.NeededBytes != st.Groups[0].Bytes || st.MayNotBothFit.Bytes >= st.Room.NeededBytes {
		t.Errorf("the plan says %+v", st)
	}
}

// TestALibraryFolderIsWalkedWhateverItIs: its own name may start with a dot, and
// it may be a link. Below it, what the library's scan passes over is no part of
// the choice, which is said once, also where the index still has some of it.
func TestALibraryFolderIsWalkedWhateverItIs(t *testing.T) {
	for _, link := range []bool{false, true} {
		t.Run(fmt.Sprintf("a link %v", link), func(t *testing.T) {
			h := newCloud(t).home(".music")
			const converted = ".music/A/01.flac.upscaled-v2-176400-24.flac"
			h.Songs(".music/A/01.flac", ".music/.hidden/02.flac", ".music/A/#recycle/03.flac", converted)
			if link {
				h.Move(".music", "disk")
				h.Link("disk", ".music")
			}
			h.Plan(".music")
			st := h.Holds(cloudcopy.Files{cloudcopy.GroupToSend: {".music/A/01.flac"}})
			if len(st.Notes) != 2 || !strings.HasSuffix(st.Notes[0], ": 2.") || !strings.HasSuffix(st.Notes[1], ": 1.") || !*st.Complete {
				t.Errorf("the plan says %q, complete %v", st.Notes, *st.Complete)
			}
		})
	}
}

// TestTheDataDirectoryIsNoMusic, also where the index has songs of it from
// before the scan left it out.
func TestTheDataDirectoryIsNoMusic(t *testing.T) {
	c := newCloud(t)
	h := cloudcopy.NewHome(t, cloudcopy.Setup{Token: c.token, Reach: c.reach, DataDir: "Music/bridge"})
	h.Songs("Music/A/01.flac", "Music/bridge/kept/02.flac")
	h.Plan("Music")
	st := h.Holds(cloudcopy.Files{cloudcopy.GroupToSend: {"Music/A/01.flac"}})
	if len(st.Notes) != 1 || !strings.HasSuffix(st.Notes[0], ": 1.") || !*st.Complete {
		t.Errorf("the plan says %q, complete %v", st.Notes, *st.Complete)
	}
}

// TestLinksAreNotFollowed, neither to a file nor to a folder: each is counted
// and named, and nothing that lies behind one is, whatever the index has.
func TestLinksAreNotFollowed(t *testing.T) {
	h := newCloud(t).home()
	h.Songs("Music/A/1.flac")
	h.Put("elsewhere/2.flac", "a song on another disk")
	h.Put("elsewhere/album/3.flac", "another")
	h.Link("elsewhere/2.flac", "Music/A/2.flac")
	h.Link("nowhere", "Music/A/broken.flac")
	h.Link("Music", "Music/A/round")
	h.Link("elsewhere/album", "Music/B")
	h.Index("Music/A/2.flac", "Music/B/3.flac")
	h.Plan("Music")
	st := h.Holds(cloudcopy.Files{
		cloudcopy.GroupToSend: {"Music/A/1.flac"},
		cloudcopy.GroupLink:   {"Music/A/2.flac", "Music/A/broken.flac", "Music/A/round", "Music/B"},
	})
	if !*st.Complete {
		t.Error("the plan is not complete, though nothing that the index has is lost")
	}
	h.Choose(cloudcopy.Choice{Kind: cloudcopy.ChoicePlaylists, IDs: []string{"p"}, Names: []string{"A list"}, Songs: []string{"A/1.flac", "A/2.flac", "B/3.flac"}})
	h.Holds(cloudcopy.Files{
		cloudcopy.GroupToSend: {"Music/A/1.flac"},
		cloudcopy.GroupLink:   {"Music/A/2.flac", "Music/B/3.flac"},
	})
}

// TestNamesAreSentComposed, which is the one spelling that the library takes; two
// files whose names are one then claim it both.
func TestNamesAreSentComposed(t *testing.T) {
	c := newCloud(t)
	h := c.home("Attic", "Cellar")
	const one, other = "Caf\u00e9", "Cafe\u0301"
	h.Songs("Attic/"+one+"/1.flac", "Cellar/"+other+"/1.flac", "Cellar/"+other+"/2.flac")
	h.Plan("Attic", "Cellar")
	st := h.Holds(cloudcopy.Files{
		cloudcopy.GroupToSend:  {"Cellar/" + one + "/2.flac"},
		cloudcopy.GroupTwoHere: {"Attic/" + one + "/1.flac", "Cellar/" + one + "/1.flac"},
	})
	if got, want := c.checks(), [][]asked{{{one + "/2.flac", st.Room.NeededBytes}}}; !reflect.DeepEqual(got, want) || !*st.Complete {
		t.Errorf("the library is asked about %+v, want %+v", got, want)
	}
}

// TestASongUnderAnotherSpelling: a disk that takes two spellings for one name
// lists a song under the one, and the index has it under the other. It is one
// file, and nothing is lost.
func TestASongUnderAnotherSpelling(t *testing.T) {
	h := newCloud(t).home()
	h.Put("Music/A/SONG.flac", "a song")
	h.Index("Music/A/song.flac")
	if os.Link(h.At("Music/A/SONG.flac"), h.At("Music/A/song.flac")) == nil {
		h.Hide("Music/A/song.flac") // this disk tells the two apart: a second name of the file, in no listing, stands in for one that does not
	}
	h.Plan("Music")
	if st := h.Holds(cloudcopy.Files{cloudcopy.GroupToSend: {"Music/A/SONG.flac"}}); !*st.Complete {
		t.Error("the plan is not complete")
	}
}

// TestASongInADiscImageStandsForTheImage, once for all of its songs, and so does
// one whose image is gone.
func TestASongInADiscImageStandsForTheImage(t *testing.T) {
	h := newCloud(t).home()
	h.Songs("Music/A/1.flac")
	h.Put("Music/B/Disc.iso", "an image")
	var songs []string
	for n := 1; n <= 10; n++ {
		song := h.Row("Music/B/Disc.iso")
		song.Path, song.Codec = fmt.Sprintf("%s/st/%02d.dff", song.Path, n), "DFF"
		h.Add(song)
		songs = append(songs, song.Path)
	}
	list := cloudcopy.Choice{Kind: cloudcopy.ChoicePlaylists, IDs: []string{"p"}, Names: []string{"A list"}, Songs: append(songs, "A/1.flac")}
	all := cloudcopy.Files{cloudcopy.GroupToSend: {"Music/A/1.flac", "Music/B/Disc.iso"}}
	lost := cloudcopy.Files{cloudcopy.GroupToSend: {"Music/A/1.flac"}, cloudcopy.GroupNotOnDisk: {"Music/B/Disc.iso"}}
	h.Plan("Music")
	h.Holds(all)
	h.Choose(list)
	h.Holds(all)
	h.Remove("Music/B/Disc.iso")
	h.Plan("Music")
	if st := h.Holds(lost); *st.Complete {
		t.Error("the plan is complete without the image")
	}
	h.Choose(list)
	if st := h.Holds(lost); *st.Complete {
		t.Error("the plan of the list is complete without the image")
	}
}

// TestAWavPackSongGoesWithItsCorrectionFile, without which it would arrive
// lossy: one that is lost, or that the library does not take, is named with its
// song, also where the song alone was chosen.
func TestAWavPackSongGoesWithItsCorrectionFile(t *testing.T) {
	h := newCloud(t).home()
	for n, correction := range []string{"what makes it lossless", "", strings.Repeat("x", 1<<20+1)} {
		song := fmt.Sprintf("Music/A/%d.wv", n+1)
		h.Put(song, "a song")
		row := h.Row(song)
		row.Codec, row.Correction = "WAVPACK", &manifest.CorrectionFile{Path: row.Path + "c", Size: 7, ModTime: row.ModTime}
		h.Add(row)
		if correction != "" {
			h.Put(song+"c", correction)
		}
	}
	want := cloudcopy.Files{
		cloudcopy.GroupToSend:    {"Music/A/1.wv", "Music/A/1.wvc of A/1.wv", "Music/A/2.wv", "Music/A/3.wv"},
		cloudcopy.GroupNotOnDisk: {"Music/A/2.wvc of A/2.wv"},
		cloudcopy.GroupTooLarge:  {"Music/A/3.wvc of A/3.wv"},
	}
	whole := func() {
		t.Helper()
		if st := h.Holds(want); *st.Complete || bytesOf(st, cloudcopy.GroupNotOnDisk) != 7 {
			t.Errorf("the plan says %+v", st)
		}
	}
	h.Plan("Music")
	whole()
	h.Choose(cloudcopy.Choice{Kind: cloudcopy.ChoicePlaylists, IDs: []string{"p"}, Names: []string{"A list"}, Songs: []string{"A/1.wv", "A/2.wv", "A/3.wv"}})
	whole()
}

// bytesOf is the sum that st gives for group.
func bytesOf(st cloudcopy.PlanStatus, group string) int64 {
	for _, g := range st.Groups {
		if g.Group == group {
			return g.Bytes
		}
	}
	return -1
}
