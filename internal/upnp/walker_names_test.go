package upnp

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Backlog B1823: a media server names its songs and folders, not its files, so
// two songs of one made-up folder could get one path, and with it one row. A
// walk gives each a path of its own, whatever order the server lists them in.

var startingIndexArg = regexp.MustCompile(`<StartingIndex>([^<]*)</StartingIndex>`)

// namedTree is a server that answers each Browse by its ObjectID with the rows
// the test lists there, a page at a time, and refuses an ObjectID it does not
// know. browsed holds each container asked for, once a visit.
type namedTree struct {
	pages   map[string][][]string
	browsed []string
}

func (d *namedTree) Do(_ context.Context, req *http.Request) (*http.Response, error) {
	body := readAll(req)
	id, start := objectIDArg.FindStringSubmatch(body), startingIndexArg.FindStringSubmatch(body)
	if id == nil || start == nil {
		return nil, errors.New("namedTree: the request is no Browse")
	}
	pages, ok := d.pages[id[1]]
	if !ok {
		return nil, fmt.Errorf("namedTree: Browse of %q, which the test lists nowhere", id[1])
	}
	if start[1] == "0" {
		d.browsed = append(d.browsed, id[1])
	}
	var page []string
	total := 0
	for _, rows := range pages {
		if strconv.Itoa(total) == start[1] {
			page = rows
		}
		total += len(rows)
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Body: io.NopCloser(strings.NewReader(browsePage(
			xmlnsHeader+strings.Join(page, "")+`</DIDL-Lite>`, len(page), total))),
		Header: make(http.Header),
	}, nil
}

// onePage is a listing that fits one page.
func onePage(rows ...string) [][]string { return [][]string{rows} }

// folderRow is a <container> a server lists.
func folderRow(id, title string) string { return ct(id, "", xmlText(title)) }

// listedSong is an <item> a server lists. Its address is its file's: from file
// where the case names one, else from its object ID.
type listedSong struct {
	id, title, file, ext, duration string
	number                         int
	size                           int64
}

func (s listedSong) row() string {
	file := s.file
	if file == "" {
		file = s.id
	}
	ext := s.ext
	if ext == "" {
		ext = "flac"
	}
	number := ""
	if s.number > 0 {
		number = `<upnp:originalTrackNumber>` + strconv.Itoa(s.number) + `</upnp:originalTrackNumber>`
	}
	return fmt.Sprintf(`<item id="%s" parentID="p"><dc:title>%s</dc:title>`+
		`<upnp:class>object.item.audioItem.musicTrack</upnp:class>%s`+
		`<res protocolInfo="http-get:*:audio/x-%s:*" size="%d" duration="%s">http://h:8200/MediaItems/%s.%s</res></item>`,
		s.id, xmlText(s.title), number, ext, s.size, s.duration, file, ext)
}

func xmlText(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// walkNames walks d from "r" and returns each yielded song as "path = file",
// in the order it was yielded.
func walkNames(d *namedTree, opts WalkOptions) ([]string, WalkStats, error) {
	opts.RootObjectID = "r"
	var got []string
	stats, err := BrowseFoldersWalk(context.Background(), NewContentDirectoryClient(d), testControlURL, opts,
		func(w Walked) error {
			got = append(got, w.Path+" = "+path.Base(w.Res))
			return nil
		})
	return got, stats, err
}

// wantNames walks d and fails unless it yields exactly want, in any order, and
// ends without an error.
func wantNames(t *testing.T, d *namedTree, want ...string) WalkStats {
	t.Helper()
	got, stats, err := walkNames(d, WalkOptions{})
	if err != nil {
		t.Fatalf("walk: %v after %v", err, d.browsed)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("the walk yielded\n\t%s\nwant\n\t%s", strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
	}
	if stats.Items != len(want) {
		t.Errorf("stats.Items = %d, want %d", stats.Items, len(want))
	}
	return stats
}

// inFolder is a root that lists one folder, "Mix", of rows.
func inFolder(rows ...string) *namedTree {
	return &namedTree{pages: map[string][][]string{"r": onePage(folderRow("m", "Mix")), "m": onePage(rows...)}}
}

func TestBrowseFoldersWalk_AnOrdinaryTreeKeepsItsPathsAndOrder(t *testing.T) {
	d := &namedTree{pages: map[string][][]string{
		"r": onePage(
			folderRow("svi", "System Volume Information"), folderRow("m", "Music"), folderRow("n", "New"),
			listedSong{id: "loose", title: "Loose"}.row()),
		"m": onePage(folderRow("b", "Beta"), folderRow("a", "Alpha/Omega")),
		"b": onePage(folderRow("b1", "Best Of"), folderRow("b2", "Live")),
		"b1": onePage(
			listedSong{id: "b1-2", title: "Second", number: 2, size: 1}.row(),
			listedSong{id: "b1-1", title: "First", number: 1, size: 2}.row(),
			folderRow("cd2", "CD2"), folderRow("cd1", "CD1")),
		"cd1": onePage(listedSong{id: "cd1-1", title: "First", number: 1}.row()),
		"cd2": onePage(listedSong{id: "cd2-1", title: "First", number: 1}.row()),
		"b2": onePage(
			listedSong{id: "b2-1", title: "First", number: 1}.row(),
			`<item id="cover" parentID="b2"><dc:title>Cover</dc:title><upnp:class>object.item.imageItem</upnp:class>`+
				`<res protocolInfo="http-get:*:image/jpeg:*">http://h/cover.jpg</res></item>`,
			listedSong{id: "b2-x", title: "Encore (2)", ext: "dsf"}.row()),
		"a":  onePage(folderRow("a1", "Best Of"), folderRow("a2", "")),
		"a1": onePage(listedSong{id: "a1-1", title: "First", number: 1, size: 2}.row()),
		"a2": onePage(listedSong{id: "a2-1", title: "", number: 3}.row()),
		"n":  onePage(),
	}}
	got, stats, err := walkNames(d, WalkOptions{PathPrefix: "/2Go/", SkipContainerTitles: []string{"system volume information"}})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
	// Recorded from the walk as it was before two songs of one name were told
	// apart: these are rows, hearts and playlists in every library imported so far.
	want := []string{
		"2Go/Loose.flac = loose.flac",
		"2Go/Music/Beta/Best Of/02 - Second.flac = b1-2.flac",
		"2Go/Music/Beta/Best Of/01 - First.flac = b1-1.flac",
		"2Go/Music/Beta/Best Of/CD2/01 - First.flac = cd2-1.flac",
		"2Go/Music/Beta/Best Of/CD1/01 - First.flac = cd1-1.flac",
		"2Go/Music/Beta/Live/01 - First.flac = b2-1.flac",
		"2Go/Music/Beta/Live/Encore (2).dsf = b2-x.dsf",
		"2Go/Music/Alpha-Omega/Best Of/01 - First.flac = a1-1.flac",
		"2Go/Music/Alpha-Omega/_a2/03 - a2-1.flac = a2-1.flac",
	}
	if !slices.Equal(got, want) {
		t.Errorf("the walk yielded\n\t%s\nwant\n\t%s", strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
	}
	if stats != (WalkStats{Containers: 11, Items: len(want)}) {
		t.Errorf("stats = %+v, want 11 containers and %d items", stats, len(want))
	}
	if browsed := []string{"r", "m", "b", "b1", "cd2", "cd1", "b2", "a", "a1", "a2", "n"}; !slices.Equal(d.browsed, browsed) {
		t.Errorf("Browsed %v, want %v", d.browsed, browsed)
	}
}

func TestBrowseFoldersWalk_ASongListedTwiceIsOneSong(t *testing.T) {
	one := listedSong{id: "1", title: "Intro", number: 1}.row()
	two := listedSong{id: "2", title: "Verse", number: 2}.row()
	three := listedSong{id: "3", title: "Coda", number: 3}.row()
	names := []string{"Mix/01 - Intro.flac = 1.flac", "Mix/02 - Verse.flac = 2.flac", "Mix/03 - Coda.flac = 3.flac"}

	t.Run("on two pages", func(t *testing.T) {
		// The server counts its rows wrong, so the second page begins with the
		// last row of the first.
		d := inFolder()
		d.pages["m"] = [][]string{{one, two}, {two, three}}
		wantNames(t, d, names...)
	})
	t.Run("by a container its parent lists twice", func(t *testing.T) {
		d := inFolder(one, two, three)
		d.pages["r"] = [][]string{{folderRow("m", "Mix")}, {folderRow("m", "Mix")}}
		stats := wantNames(t, d, names...)
		if want := []string{"r", "m"}; !slices.Equal(d.browsed, want) || stats.Containers != 2 {
			t.Errorf("Browsed %v (%d containers), want %v", d.browsed, stats.Containers, want)
		}
	})
	t.Run("under two object IDs", func(t *testing.T) {
		again := listedSong{id: "1-again", title: "Intro", number: 1, file: "1"}.row()
		wantNames(t, inFolder(one, again, two, three), names...)
	})
}

// A server that sends no object IDs lists different songs that way, so an
// empty one makes no two songs the same.
func TestBrowseFoldersWalk_SongsWithoutAnObjectIDStayApart(t *testing.T) {
	t.Run("two names", func(t *testing.T) {
		wantNames(t, inFolder(
			listedSong{title: "Intro", file: "a"}.row(), listedSong{title: "Coda", file: "b"}.row()),
			"Mix/Intro.flac = a.flac", "Mix/Coda.flac = b.flac")
	})
	a, b := listedSong{title: "Intro", file: "a"}.row(), listedSong{title: "Intro", file: "b"}.row()
	for name, rows := range map[string][]string{"one name": {a, b}, "one name, listed the other way round": {b, a}} {
		t.Run(name, func(t *testing.T) {
			// Nothing but their addresses tells them apart.
			wantNames(t, inFolder(rows...), "Mix/Intro.flac = a.flac", "Mix/Intro (2).flac = b.flac")
		})
	}
}

// Object IDs are a server's own, and one that gives two songs or two albums the
// same one still names them apart.
func TestBrowseFoldersWalk_OneObjectIDUnderTwoNamesIsNoRepeat(t *testing.T) {
	t.Run("songs", func(t *testing.T) {
		wantNames(t, inFolder(
			listedSong{id: "1", title: "Intro", file: "a"}.row(), listedSong{id: "1", title: "Coda", file: "b"}.row()),
			"Mix/Intro.flac = a.flac", "Mix/Coda.flac = b.flac")
	})
	t.Run("containers", func(t *testing.T) {
		d := inFolder(listedSong{id: "1", title: "Intro"}.row())
		d.pages["r"] = onePage(folderRow("m", "Mix"), folderRow("m", "Live"))
		wantNames(t, d, "Mix/Intro.flac = 1.flac", "Live/Intro.flac = 1.flac")
	})
}

func TestBrowseFoldersWalk_SongsOfOneNameAreNumbered(t *testing.T) {
	for _, tc := range []struct {
		name  string
		songs []listedSong
		want  []string
	}{
		{"before the extension, behind the track number", []listedSong{
			{id: "a", title: "Intro", number: 1, size: 1}, {id: "b", title: "Intro", number: 1, size: 2},
			{id: "c", title: "Intro", number: 1, size: 3},
		}, []string{"Mix/01 - Intro.flac = a.flac", "Mix/01 - Intro (2).flac = b.flac", "Mix/01 - Intro (3).flac = c.flac"}},
		{"without a track number", []listedSong{
			{id: "a", title: "Vol. 1", size: 1}, {id: "b", title: "Vol. 1", size: 2},
		}, []string{"Mix/Vol. 1.flac = a.flac", "Mix/Vol. 1 (2).flac = b.flac"}},
		{"never by the name of another song", []listedSong{
			{id: "a", title: "Intro", size: 1}, {id: "b", title: "Intro", size: 2}, {id: "real", title: "Intro (2)", size: 3},
		}, []string{"Mix/Intro.flac = a.flac", "Mix/Intro (3).flac = b.flac", "Mix/Intro (2).flac = real.flac"}},
		{"by the name as it is written", []listedSong{
			{id: "a", title: "Black/White", size: 1}, {id: "b", title: "Black-White", size: 2},
		}, []string{"Mix/Black-White.flac = a.flac", "Mix/Black-White (2).flac = b.flac"}},
		{"without a title, by the object ID", []listedSong{
			{id: "7", size: 1}, {id: "8", size: 1}, {id: "seven", title: "7", size: 2},
		}, []string{"Mix/7.flac = 7.flac", "Mix/8.flac = 8.flac", "Mix/7 (2).flac = seven.flac"}},
		{"not where the extensions differ", []listedSong{
			{id: "a", title: "Intro", size: 1}, {id: "b", title: "Intro", size: 2, ext: "mp3"},
		}, []string{"Mix/Intro.flac = a.flac", "Mix/Intro.mp3 = b.mp3"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var rows []string
			for _, s := range tc.songs {
				rows = append(rows, s.row())
			}
			wantNames(t, inFolder(rows...), tc.want...)
			slices.Reverse(rows)
			wantNames(t, inFolder(rows...), tc.want...)
		})
	}
}

func TestBrowseFoldersWalk_TheListingNeverDecidesWhichSongIsFirst(t *testing.T) {
	for _, tc := range []struct {
		name          string
		first, second listedSong
	}{
		{"the smaller one", listedSong{id: "z", size: 999, duration: "0:09:00"}, listedSong{id: "a", size: 1000, duration: "0:01:00"}},
		{"then the shorter one", listedSong{id: "z", size: 7, duration: "0:01:00"}, listedSong{id: "a", size: 7, duration: "0:02:00"}},
		{"then the object ID", listedSong{id: "a", size: 7, duration: "0:01:00"}, listedSong{id: "z", size: 7, duration: "0:01:00"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.first.title, tc.second.title = "Intro", "Intro"
			want := []string{"Mix/Intro.flac = " + tc.first.id + ".flac", "Mix/Intro (2).flac = " + tc.second.id + ".flac"}
			wantNames(t, inFolder(tc.first.row(), tc.second.row()), want...)
			wantNames(t, inFolder(tc.second.row(), tc.first.row()), want...)
		})
	}
}

// A walk that stops in the middle of a folder gives its songs the names a
// whole walk would.
func TestBrowseFoldersWalk_ATruncatedFolderHasTheNamesOfAWholeOne(t *testing.T) {
	d := inFolder(listedSong{id: "b", title: "Intro", size: 2}.row(), listedSong{id: "a", title: "Intro", size: 1}.row())
	got, stats, err := walkNames(d, WalkOptions{MaxItems: 1})
	if !errors.Is(err, ErrWalkTruncated) || !stats.Truncated {
		t.Fatalf("err = %v, truncated %v, want ErrWalkTruncated", err, stats.Truncated)
	}
	if want := []string{"Mix/Intro (2).flac = b.flac"}; !slices.Equal(got, want) {
		t.Errorf("yielded %q, want %q", got, want)
	}
}

// The containers of one name are one folder, and each still has ancestors of
// its own: the others of its folder are none.
func TestBrowseFoldersWalk_ContainersOfOneNameSideBySideAreNoCycle(t *testing.T) {
	song := func(id string) string { return listedSong{id: id, title: id}.row() }

	t.Run("one lists the other", func(t *testing.T) {
		d := &namedTree{pages: map[string][][]string{
			"r": onePage(folderRow("a", "Album"), folderRow("b", "Album")),
			"a": onePage(song("one"), folderRow("b", "Album")),
			"b": onePage(song("two")),
		}}
		stats := wantNames(t, d, "Album/one.flac = one.flac", "Album/two.flac = two.flac", "Album/Album/two.flac = two.flac")
		if stats.Containers != 4 || stats.CyclesSkipped != 0 {
			t.Errorf("stats = %+v, want 4 containers and no cycle", stats)
		}
	})
	t.Run("each lists the other", func(t *testing.T) {
		d := &namedTree{pages: map[string][][]string{
			"r": onePage(folderRow("a", "Album"), folderRow("b", "Album")),
			"a": onePage(song("one"), folderRow("b", "Album")),
			"b": onePage(song("two"), folderRow("a", "Album")),
		}}
		stats := wantNames(t, d, "Album/one.flac = one.flac", "Album/two.flac = two.flac",
			"Album/Album/one.flac = one.flac", "Album/Album/two.flac = two.flac")
		if stats.Containers != 5 || stats.CyclesSkipped != 2 {
			t.Errorf("stats = %+v, want 5 containers and 2 cycles", stats)
		}
	})
	for name, siblings := range map[string][]string{"both list one that lists the first": {"a", "b"}, "the other way round": {"b", "a"}} {
		t.Run(name, func(t *testing.T) {
			d := &namedTree{pages: map[string][][]string{
				"r": onePage(folderRow(siblings[0], "Album"), folderRow(siblings[1], "Album")),
				"a": onePage(song("one"), folderRow("c", "Extras")),
				"b": onePage(song("two"), folderRow("c", "Extras")),
				"c": onePage(song("three"), folderRow("a", "Album")),
			}}
			// a is an ancestor of the c it lists, and none of the c that b lists.
			stats := wantNames(t, d, "Album/one.flac = one.flac", "Album/two.flac = two.flac",
				"Album/Extras/three.flac = three.flac", "Album/Extras/Album/one.flac = one.flac")
			if stats.Containers != 6 || stats.CyclesSkipped != 2 {
				t.Errorf("stats = %+v, want 6 containers and 2 cycles", stats)
			}
		})
	}
}

func TestBrowseFoldersWalk_AFolderOfSeveralContainersKeepsTheBudgets(t *testing.T) {
	song := func(id string) string { return listedSong{id: id, title: id}.row() }
	// Three containers called "Album", the last listed behind another folder: the
	// first holds three songs and three folders, the others a song each.
	album := func() *namedTree {
		return &namedTree{pages: map[string][][]string{
			"r": onePage(folderRow("a", "Album"), folderRow("b", "Album"), folderRow("o", "Other"), folderRow("c", "Album")),
			"a": onePage(song("a1"), song("a2"), song("a3"), folderRow("x", "X"), folderRow("y", "Y"), folderRow("z", "Z")),
			"b": onePage(song("b1")), "c": onePage(song("c1")), "x": onePage(), "y": onePage(), "z": onePage(), "o": onePage(),
		}}
	}
	for _, tc := range []struct {
		name    string
		opts    WalkOptions
		err     error
		yielded int
		browsed []string
	}{
		{"enough for all", WalkOptions{MaxItems: 5, MaxContainers: 8}, nil, 5, []string{"r", "a", "b", "c", "x", "y", "z", "o"}},
		{"each container counts", WalkOptions{MaxContainers: 6}, ErrWalkContainerBudget, 5, []string{"r", "a", "b", "c", "x", "y"}},
		{"more songs than are left", WalkOptions{MaxItems: 2}, ErrWalkTruncated, 0, []string{"r", "a"}},
		{"more songs after the second", WalkOptions{MaxItems: 3}, ErrWalkTruncated, 0, []string{"r", "a", "b"}},
		{"more folders than are left", WalkOptions{MaxContainers: 4}, ErrWalkContainerBudget, 0, []string{"r", "a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := album()
			got, stats, err := walkNames(d, tc.opts)
			if !errors.Is(err, tc.err) || stats.Truncated != (tc.err != nil) {
				t.Errorf("err = %v, truncated %v, want %v", err, stats.Truncated, tc.err)
			}
			if tc.err == ErrWalkTruncated && errors.Is(err, ErrWalkContainerBudget) {
				t.Errorf("err = %v, want the budget of songs", err)
			}
			if len(got) != tc.yielded || stats.Items != tc.yielded {
				t.Errorf("yielded %q (%d items), want %d", got, stats.Items, tc.yielded)
			}
			if !slices.Equal(d.browsed, tc.browsed) || stats.Containers != len(tc.browsed) {
				t.Errorf("Browsed %v (%d containers), want %v", d.browsed, stats.Containers, tc.browsed)
			}
		})
	}
}

// The import finds the rows of a plain path by reading each stored path back,
// so only what numberedPath writes may read as a number.
func TestPlainPathReadsANumberedPathBack(t *testing.T) {
	for _, plain := range []string{"Mix/01 - Intro.flac", "Mix/Intro (2).flac", "Mix/Intro", "Mix/Vol. 1", "a.b (2)/Intro"} {
		for _, number := range []int{2, 9, 10, 1234} {
			numbered := numberedPath(plain, number)
			if got := PlainPath(numbered); got != plain {
				t.Errorf("PlainPath(%q) = %q, want %q", numbered, got, plain)
			}
		}
	}
	for _, p := range []string{
		"", "Mix/Intro.flac", "Mix/7.flac", "Mix/Intro 2.flac", "Mix/Intro(2).flac", "Mix/Intro (live).flac", "Mix (2)/Intro.flac",
		// Numbers no song is given, or none written so.
		"Mix/Intro ().flac", "Mix/Intro (0).flac", "Mix/Intro (1).flac", "Mix/Intro (-2).flac", "Mix/Intro (02).flac",
		"Mix/Intro (+2).flac", "Mix/Intro ( 2).flac", "Mix/Intro (2) .flac", "Mix/Intro (99999999999999999999).flac",
	} {
		if got := PlainPath(p); got != "" {
			t.Errorf("PlainPath(%q) = %q, want none", p, got)
		}
	}
}

// storedRows are the rows of an earlier import: by path, the object ID of the
// song each shows.
type storedRows map[string]string

func (s storedRows) Names(plain string) (names []StoredName, known bool) {
	for _, p := range slices.Sorted(maps.Keys(s)) {
		if p == plain || PlainPath(p) == plain {
			names = append(names, StoredName{Path: p, Details: s[p]})
		}
	}
	return names, true
}

func (s storedRows) Details(w Walked) any { return w.ObjectID }

// A song that is really called "Intro (2)" and has another path leaves that one
// free. It is no number for another song all the same.
func TestBrowseFoldersWalk_ANumberIsNeverTheNameOfAnotherSong(t *testing.T) {
	d := inFolder(listedSong{id: "a", title: "Intro", size: 1}.row(), listedSong{id: "b", title: "Intro", size: 2}.row(),
		listedSong{id: "real", title: "Intro (2)", size: 3}.row())
	got, _, err := walkNames(d, WalkOptions{Stored: storedRows{"Mix/Intro (2) (2).flac": "real"}})
	want := []string{"Mix/Intro.flac = a.flac", "Mix/Intro (3).flac = b.flac", "Mix/Intro (2) (2).flac = real.flac"}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("the walk yielded %q (%v), want %q", got, err, want)
	}
}
