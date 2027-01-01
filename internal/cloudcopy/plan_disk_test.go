package cloudcopy_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
)

// What a plan makes of a disk that is away, or that answers otherwise than it
// did. Every one of these would leave music out if it were taken for what it
// looks like.

func sources(names ...string) cloudcopy.Choice {
	return cloudcopy.Choice{Kind: cloudcopy.ChoiceSources, IDs: names, Names: names}
}

// aList is a playlist of songs, as the console looks one up.
func aList(songs ...string) cloudcopy.Choice {
	return cloudcopy.Choice{Kind: cloudcopy.ChoicePlaylists, IDs: []string{"p"}, Names: []string{"A list"}, Songs: songs}
}

// away takes the library folder at music from its place, as a disk that is
// unplugged goes.
func away(music string) error { return os.Rename(music, music+" (away)") }

// swapped has another folder in its place that holds songs alone: a bare mount
// point, or the next disk.
func swapped(songs ...string) func(string) error {
	return func(music string) error {
		err := errors.Join(away(music), os.Mkdir(music, 0o755))
		for _, song := range songs {
			at := filepath.Join(music, filepath.FromSlash(song))
			err = errors.Join(err, os.MkdirAll(filepath.Dir(at), 0o755), os.WriteFile(at, []byte("the song Music/"+song), 0o644))
		}
		return err
	}
}

// fileFor has a file in the place of the folder at name below the library
// folder, "" for that folder itself.
func fileFor(name string) func(string) error {
	return func(music string) error {
		at := filepath.Join(music, name)
		return errors.Join(os.RemoveAll(at), os.WriteFile(at, []byte("a file"), 0o644))
	}
}

// locked lets nobody read the folder at name.
func locked(name string) func(string) error {
	return func(music string) error { return os.Chmod(filepath.Join(music, name), 0) }
}

// needsModes skips a test where a file's mode keeps nobody out.
func needsModes(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("nothing is unreadable here by its mode")
	}
}

// stays requires that the plan before st is still there, with its files.
func stays(t *testing.T, h *cloudcopy.Home, st cloudcopy.PlanStatus, files int) {
	t.Helper()
	if st.Before == nil || st.Before.State != cloudcopy.PlanReady {
		t.Fatalf("the plan before is %+v", st.Before)
	}
	if page, err := h.Page(st.Before.ID, cloudcopy.GroupToSend, ""); err != nil || len(page.Files) != files {
		t.Errorf("the plan before lists %d files (%v), want %d", len(page.Files), err, files)
	}
}

// TestASourceThatIsNotAsItWasStopsThePlan: a library folder that is away, empty,
// another one or not to be read stops the plan with that reason, whether that
// comes before the plan or between two of its folders, whether the index has
// anything in it or not, and for a list of songs as for the whole folder. The
// plan before is still there.
func TestASourceThatIsNotAsItWasStopsThePlan(t *testing.T) {
	songs := []string{"A/1.flac", "B/2.flac", "C/3.flac"}
	for _, c := range []struct {
		name           string
		change         func(music string) error
		before, during string // why the plan stops; "" for a change that no plan can see
		folder         string
		modes          bool
	}{
		{name: "it is unplugged", change: away, before: "source-away", during: "source-away", folder: "Music"},
		{name: "its mount point is bare", change: swapped(), before: "source-empty", during: "source-changed", folder: "Music"},
		{name: "a stray file is in its mount point", change: swapped(".DS_Store"), before: "source-empty", during: "source-changed", folder: "Music"},
		{name: "another disk has the same songs", change: swapped(songs...), during: "source-changed", folder: "Music"},
		{name: "a file is in its place", change: fileFor(""), before: "source-away", during: "source-away", folder: "Music"},
		{name: "it cannot be read", change: locked(""), before: "folder-unreadable", during: "folder-unreadable", folder: "Music", modes: true},
		{name: "a folder in it cannot be read", change: locked("B"), before: "folder-unreadable", during: "folder-unreadable", folder: "Music/B", modes: true},
	} {
		for _, of := range []struct {
			name    string
			choice  cloudcopy.Choice
			indexed bool
			step    int // the plan's step that comes to the folder B
		}{
			{"whole", sources("Music"), true, 4}, // the request for the room, the folder itself, C, B
			{"whole, with nothing in the index", sources("Music"), false, 4},
			{"a list", aList(songs...), true, 3}, // the request for the room, A, B
		} {
			for when, reason := range map[string]string{"before": c.before, "during": c.during} {
				if reason == "" {
					continue
				}
				t.Run(c.name+"/"+of.name+"/"+when, func(t *testing.T) {
					if c.modes {
						needsModes(t)
					}
					h := newCloud(t).home()
					for _, song := range songs {
						h.Put("Music/"+song, "the song Music/"+song)
						if of.indexed {
							h.Index("Music/" + song)
						}
					}
					h.Choose(of.choice)
					h.Holds(cloudcopy.Files{cloudcopy.GroupToSend: {"Music/A/1.flac", "Music/B/2.flac", "Music/C/3.flac"}})
					t.Cleanup(func() {
						_, _ = os.Chmod(h.At("Music"), 0o755), os.Chmod(h.At("Music/B"), 0o755)
					})
					here, step := h.Here(), 0
					if when == "before" {
						if err := c.change(h.At("Music")); err != nil {
							t.Fatal(err)
						}
					} else {
						here.Playing = func() int64 { // which the plan asks before each of its steps
							if step++; step == of.step {
								if err := c.change(h.At("Music")); err != nil {
									t.Error(err)
								}
							}
							return 0
						}
					}
					choice := of.choice
					choice.From = h.Resolver.Snapshot()
					if err := h.Job.Plan(cloudcopy.Console(), here, choice); err != nil {
						t.Fatal(err)
					}
					stays(t, h, h.Stopped(reason, c.folder), 3)
				})
			}
		}
	}
}

// TestAFolderThatCannotBeListedStopsThePlan, whatever is in its place once the
// walk comes to it: none of these is a folder with nothing in it.
func TestAFolderThatCannotBeListedStopsThePlan(t *testing.T) {
	for name, change := range map[string]func(music string) error{
		"the disk fails": nil,
		"it is gone":     func(music string) error { return os.RemoveAll(filepath.Join(music, "B")) },
		"it is a file":   fileFor("B"),
		"it is a link": func(music string) error {
			return errors.Join(os.RemoveAll(filepath.Join(music, "B")), os.Symlink(filepath.Join(music, "A"), filepath.Join(music, "B")))
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newCloud(t).home()
			h.Songs("Music/A/1.flac", "Music/B/2.flac", "Music/B/3.flac")
			h.Plan("Music")
			h.Ready()
			h.Walk(func(real func(string, fs.WalkDirFunc) error, dir string, fn fs.WalkDirFunc) error {
				if dir != h.At("Music/B") {
					return real(dir, fn)
				}
				if change != nil {
					if err := change(h.At("Music")); err != nil {
						t.Error(err)
					}
					return real(dir, fn)
				}
				return real(dir, func(at string, e fs.DirEntry, err error) error {
					if filepath.Base(at) == "3.flac" { // the listing has given one song, and breaks off
						at, err = dir, &fs.PathError{Op: "readdirent", Path: dir, Err: syscall.EIO}
					}
					return fn(at, e, err)
				})
			})
			h.Plan("Music")
			stays(t, h, h.Stopped("folder-unreadable", "Music/B"), 3)
		})
	}
}

// TestAListingThatLeavesMusicOutStopsThePlan: the listing ends well and lacks a
// folder, or a song, that can still be opened. Only what the index has shows it.
func TestAListingThatLeavesMusicOutStopsThePlan(t *testing.T) {
	for _, hidden := range []string{"Music/B", "Music/B/2.flac", "Music/B/SONG.flac"} {
		t.Run(hidden, func(t *testing.T) {
			h := newCloud(t).home()
			h.Songs("Music/A/1.flac", "Music/B/2.flac", "Music/B/Deep/3.flac", "Music/B/song.flac", "Music/B/SONG.flac")
			one, err := os.Stat(h.At("Music/B/song.flac"))
			if err != nil {
				t.Fatal(err)
			}
			if other, err := os.Stat(h.At(hidden)); err != nil {
				t.Fatal(err)
			} else if hidden == "Music/B/SONG.flac" && os.SameFile(one, other) {
				t.Skip("this disk takes the two names for one file")
			}
			h.Choose(aList("A/1.flac"))
			h.Ready()
			h.Hide(hidden)
			h.Plan("Music")
			stays(t, h, h.Stopped("listing-incomplete", "Music/B"), 1)
		})
	}
	t.Run("and it cannot be asked", func(t *testing.T) {
		needsModes(t)
		h := newCloud(t).home()
		h.Songs("Music/A/1.flac", "Music/B/2.flac")
		h.Hide("Music/B")
		if err := locked("B")(h.At("Music")); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(h.At("Music/B"), 0o755) })
		h.Plan("Music")
		h.Stopped("folder-unreadable", "Music")
	})
}

// TestAFolderThatIsGoneIsNamedSongBySong: a share can lose a folder with no
// error anywhere, so the plan goes on without its songs and says that it is not
// all.
func TestAFolderThatIsGoneIsNamedSongBySong(t *testing.T) {
	h := newCloud(t).home()
	h.Songs("Music/A/1.flac")
	var gone []string
	for n := range 450 { // more than a look at the disk, or a page, takes
		gone = append(gone, fmt.Sprintf("Music/B/%03d.flac", n))
	}
	h.Index(gone...)
	h.Plan("Music")
	st := h.Holds(cloudcopy.Files{cloudcopy.GroupToSend: {"Music/A/1.flac"}, cloudcopy.GroupNotOnDisk: gone})
	if *st.Complete || !strings.Contains(st.Message, "this is not all of it") {
		t.Errorf("complete is %v, and the plan says %q", *st.Complete, st.Message)
	}

	h.Choose(aList("A/1.flac", "B/000.flac"))
	st = h.Holds(cloudcopy.Files{cloudcopy.GroupToSend: {"Music/A/1.flac"}, cloudcopy.GroupNotOnDisk: {"Music/B/000.flac"}})
	if *st.Complete {
		t.Error("the plan of a list that lacks a song is complete")
	}
}

// TestASongThatCannotBeOpened is one for the count, and stops nothing.
func TestASongThatCannotBeOpened(t *testing.T) {
	needsModes(t)
	h := newCloud(t).home()
	h.Songs("Music/A/1.flac", "Music/A/2.flac")
	if err := os.Chmod(h.At("Music/A/2.flac"), 0); err != nil {
		t.Fatal(err)
	}
	want := cloudcopy.Files{cloudcopy.GroupToSend: {"Music/A/1.flac"}, cloudcopy.GroupUnreadable: {"Music/A/2.flac"}}
	h.Plan("Music")
	h.Holds(want)
	h.Choose(aList("A/1.flac", "A/2.flac"))
	h.Holds(want)
}
