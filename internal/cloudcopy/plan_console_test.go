package cloudcopy_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// The plan the whole way: the console over HTTP, the bridge at home behind it, and
// the real receiver of the owner's library over TLS, in one process. What a disk,
// a file or an answer of the library makes of a plan is in the files beside this
// one; here it is what the console makes of a press, and of a choice.

// picture starts as one does, which the scan asks of a cover.
const picture = "\xff\xd8\xff\xe0 a picture"

// plans presses for a plan of what ids name.
func (c *console) plans(kind string, ids ...string) cloudcopy.PlanStatus {
	c.t.Helper()
	body, err := json.Marshal(map[string][]string{kind: ids})
	if err != nil {
		c.t.Fatal(err)
	}
	return c.begins(string(body), kind)
}

// everything is the press for a plan of all that a bridge has.
const everything = `{"everything": true}`

// begins presses for a plan with body, and requires that one of a choice of kind is
// begun. One this small may be ready before the answer is written.
func (c *console) begins(body, kind string) cloudcopy.PlanStatus {
	c.t.Helper()
	code, header, data := c.send(http.MethodPost, "/api/cloud-copy/plan", "application/json", body)
	var got cloudcopy.PlanStatus
	if err := json.Unmarshal([]byte(data), &got); err != nil || code != http.StatusAccepted || got.Choice == nil || got.Choice.Kind != kind ||
		got.State != cloudcopy.PlanMaking && got.State != cloudcopy.PlanReady || header.Get("Cache-Control") != "no-store" {
		c.t.Fatalf("%s is answered %d %v %s (%v)", body, code, header, data, err)
	}
	return got
}

// idOf is the id by which the player lists what is called name, among its albums,
// playlists or mixes.
func (c *console) idOf(kind, name string) string {
	c.t.Helper()
	_, _, body := c.send(http.MethodGet, "/api/player/"+kind, "", "")
	var list struct {
		Albums      []struct{ ID, Title string }
		Collections []struct{ ID, Name string }
	}
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		c.t.Fatalf("%v: %s", err, body)
	}
	for _, a := range list.Albums {
		if a.Title == name {
			return a.ID
		}
	}
	for _, l := range list.Collections {
		if l.Name == name {
			return l.ID
		}
	}
	c.t.Fatalf("none of the %s is called %q: %s", kind, name, body)
	return ""
}

// TestTheConsoleShowsWhatACopyWouldTake the whole way, by the console's routes
// alone. A look asks nobody anything, a press waits for nobody's answer, one plan
// is made at a time, and once it is ready its groups, their files and the room are
// there. No file here changes, nothing arrives in the library, and no answer and
// no line of the log names a secret, the grant's id or a place on the disk.
func TestTheConsoleShowsWhatACopyWouldTake(t *testing.T) {
	log := loggingtest.Record(t)
	there := newCloud(t)
	there.got("A/2.flac", "sent by a bridge")
	there.has("A/3.flac", "of the same size")
	there.has("A/4.flac", "another file altogether")
	h := there.home()
	h.Songs("Music/A/1.flac", "Music/B/5.flac")
	h.Put("Music/A/2.flac", "sent by a bridge")
	h.Put("Music/A/3.flac", "of an equal size")
	h.Put("Music/A/4.flac", "shorter")
	h.Put("Music/A/cover.png", "a picture of a kind that no library takes")
	c := consoleOf(t, h)
	mine, theirs := under(t, h.Music), under(t, filepath.Join(there.root, "A"))
	want := cloudcopy.Files{
		cloudcopy.GroupToSend:   {"Music/A/1.flac", "Music/B/5.flac"},
		cloudcopy.GroupThere:    {"Music/A/2.flac"},
		cloudcopy.GroupSameSize: {"Music/A/3.flac"},
		cloudcopy.GroupOther:    {"Music/A/4.flac"},
		cloudcopy.GroupKind:     {"Music/A/cover.png"},
	}

	c.asks(http.MethodGet, "plan", "", http.StatusOK, cloudcopy.PlanNone)
	c.asks(http.MethodGet, "plan/files?plan=any&group=to-send", "", http.StatusConflict, "cloud_copy_no_plan")
	c.says("plan/cancel", planNamed("any"), http.StatusConflict, "cloud_copy_no_plan")
	if was := there.was(); len(was) != 0 {
		t.Errorf("looks at the plan ask the library %v", was)
	}

	held := there.holds("capacity")
	if st := c.plans(cloudcopy.ChoiceSources, "Music", "Music"); st.State != cloudcopy.PlanMaking || !slices.Equal(st.Choice.Names, []string{"Music"}) {
		t.Errorf("the press is answered %+v of %+v", st, st.Choice)
	}
	cloudcopy.Within(t, held.Here, "the question for the room")
	c.says("plan", `{"sources": ["Music"]}`, http.StatusConflict, "cloud_copy_planning")
	got := c.asks(http.MethodGet, "plan", "", http.StatusOK, cloudcopy.PlanMaking)
	for _, no := range []string{"groups", "complete", "room", "before"} {
		if _, there := got[no]; there || got["progress"] == nil {
			t.Errorf("a plan that is being made says %v", got)
		}
	}
	close(held.Go)
	st := h.Holds(want)
	if !*st.Complete || st.Progress != nil || st.Before != nil {
		t.Errorf("the plan says %+v", st)
	}

	need := st.Room.NeededBytes
	for _, room := range []struct {
		free int64
		want map[string]any
	}{
		{need, map[string]any{"availableBytes": float64(need), "neededBytes": float64(need), "message": "It fits."}},
		{need - 1, map[string]any{"availableBytes": float64(need - 1), "neededBytes": float64(need), "shortBytes": 1.0,
			"message": "There is not enough room in your library. Make room there, or choose less."}},
		{-1, map[string]any{"neededBytes": float64(need), "message": "Your library does not say how much room it has."}},
	} {
		there.free.Store(room.free)
		c.plans(cloudcopy.ChoiceSources, "Music")
		h.Holds(want)
		if got := c.asks(http.MethodGet, "plan", "", http.StatusOK, cloudcopy.PlanReady); !reflect.DeepEqual(got["room"], room.want) {
			t.Errorf("with %d bytes free the room is %v, want %v", room.free, got["room"], room.want)
		}
	}

	c.says("plan/cancel", planNamed(h.Status().ID), http.StatusOK, cloudcopy.PlanReady) // there is nothing to cancel
	held = there.holds("check")
	c.plans(cloudcopy.ChoiceSources, "Music")
	cloudcopy.Within(t, held.Here, "the check")
	c.says("plan/cancel", planNamed(h.Status().ID), http.StatusOK, cloudcopy.PlanCancelled)
	stays(t, h, h.Status(), 2)
	close(held.Go)
	c.plans(cloudcopy.ChoiceSources, "Music")
	h.Holds(want)

	for _, was := range there.was() {
		if was != "capacity" && was != "check" {
			t.Errorf("the library is asked for %q", was)
		}
	}
	h.Asks()
	if now := under(t, h.Music); !slices.Equal(now, mine) {
		t.Errorf("the music here is %v, and was %v", now, mine)
	}
	if now := under(t, filepath.Join(there.root, "A")); !slices.Equal(now, theirs) {
		t.Errorf("the library holds %v, and held %v", now, theirs)
	}
	if lines := log.Lines("cloud copy: the plan is ready"); len(lines) != 5 || !strings.Contains(lines[0], "toSend=2") {
		t.Errorf("of five plans that became ready the log says %q", lines)
	}
	c.tellsNothing(log, h, there)
}

// TestThePagesOfAGroup are of the one plan that the request names, the first page as
// well as the next ones, and each says whose files it holds. Neither that plan's name nor
// the place behind a page is one in the next plan, and a place is none at all in words of
// somebody's own. That holds for the first plan of a new sign-in too, whose database
// numbers its plans and files from the start.
func TestThePagesOfAGroup(t *testing.T) {
	there := newCloud(t)
	h := there.home()
	for n := range 401 {
		h.Put(fmt.Sprintf("Music/%03d.flac", n), "a song")
	}
	c := consoleOf(t, h)
	c.plans(cloudcopy.ChoiceSources, "Music")
	first, _ := h.Ready()
	page, err := h.Page(first.ID, cloudcopy.GroupToSend, "")
	if err != nil || len(page.Files) != 200 || page.Next == "" {
		t.Fatalf("the first page has %d files, next %q (%v)", len(page.Files), page.Next, err)
	}
	mine := "?plan=" + first.ID
	for _, query := range []string{"", "?group=to-send", "?plan=&group=to-send", "?group=to-send&after=" + page.Next,
		mine, mine + "&group=", mine + "&group=nothing", mine + "&group=to-send&after=x", mine + "&group=to-send&after=" + page.Next + "x",
		mine + "&group=empty&after=" + page.Next} {
		c.asks(http.MethodGet, "plan/files"+query, "", http.StatusBadRequest, "bad_request")
	}
	// none requires that of the plans before this one nothing is left to read.
	none := func(now cloudcopy.PlanStatus) {
		t.Helper()
		if now.ID == first.ID || now.Groups[0].Count != first.Groups[0].Count {
			t.Fatalf("the next plan is %q with %+v, and the first was %q with %+v", now.ID, now.Groups[0], first.ID, first.Groups[0])
		}
		for _, query := range []string{mine + "&group=to-send", mine + "&group=to-send&after=" + page.Next,
			"?plan=" + now.ID + "&group=to-send&after=" + page.Next} {
			c.asks(http.MethodGet, "plan/files"+query, "", http.StatusConflict, "cloud_copy_no_plan")
		}
	}
	c.plans(cloudcopy.ChoiceSources, "Music")
	next, _ := h.Ready()
	none(next)

	signOut(t, h)
	c.asks(http.MethodGet, "plan/files"+mine+"&group=to-send", "", http.StatusConflict, "cloud_copy_no_plan")
	h.Enter(there.token)
	c.plans(cloudcopy.ChoiceSources, "Music")
	next, _ = h.Ready()
	none(next)
}

// TestEachPlanHasANameOfItsOwn, which the console tells: two of the same choice,
// made at one reading of the clock, are two all the same.
func TestEachPlanHasANameOfItsOwn(t *testing.T) {
	h := newCloud(t).home()
	h.Songs("Music/1.flac")
	c := consoleOf(t, h)
	c.plans(cloudcopy.ChoiceSources, "Music")
	h.Ready()
	one := c.asks(http.MethodGet, "plan", "", http.StatusOK, cloudcopy.PlanReady)
	c.plans(cloudcopy.ChoiceSources, "Music")
	h.Ready()
	two := c.asks(http.MethodGet, "plan", "", http.StatusOK, cloudcopy.PlanReady)
	if one["madeAt"] == nil || one["madeAt"] != two["madeAt"] {
		t.Fatalf("the clock went on between %v and %v", one["madeAt"], two["madeAt"])
	}
	name, _ := one["id"].(string)
	if another, _ := two["id"].(string); len(name) < 20 || len(another) < 20 || name == another {
		t.Errorf("the plans are called %q and %q", name, another)
	}
}

// TestAPlanOfAnAlbum takes the album's songs and, of a folder that is theirs
// alone, the pictures and PDFs. Of one that they share it is the cover, and
// nothing else in a folder is anybody's to send: a file with lyrics, or a song
// that the library here does not know.
func TestAPlanOfAnAlbum(t *testing.T) {
	h := newCloud(t).home()
	h.Songs("Music/Own/01.flac", "Music/Own/02.flac")
	for _, beside := range []string{"Own/back.jpg", "Own/booklet.pdf", "Own/cover.jpg", "Own/01.lrc", "Own/new.flac",
		"Shared/cover.jpg", "Shared/other.jpg", "Shared/notes.pdf",
		"Set/cover.jpg", "Set/booklet.pdf", "Set/CD1/disc.jpg"} {
		h.Put("Music/"+beside, picture)
	}
	for song, album := range map[string]string{"Shared/a.flac": "Half", "Shared/b.flac": "The other half",
		"Set/CD1/01.flac": "Set", "Set/CD2/01.flac": "Set"} {
		h.Put("Music/"+song, "a song")
		row := h.Row("Music/" + song)
		row.Album = album
		h.Add(row)
	}
	c := consoleOf(t, h)
	own, half, set := c.idOf("albums", "Own"), c.idOf("albums", "Half"), c.idOf("albums", "Set")
	ofOwn := []string{"Music/Own/01.flac", "Music/Own/02.flac", "Music/Own/back.jpg", "Music/Own/booklet.pdf", "Music/Own/cover.jpg"}
	ofHalf := []string{"Music/Shared/a.flac", "Music/Shared/cover.jpg"}
	ofSet := []string{"Music/Set/CD1/01.flac", "Music/Set/CD1/disc.jpg", "Music/Set/CD2/01.flac", "Music/Set/booklet.pdf", "Music/Set/cover.jpg"}
	for _, choice := range []struct{ ids, names, send []string }{
		{[]string{own}, []string{"The Band – Own"}, ofOwn},
		{[]string{half}, []string{"The Band – Half"}, ofHalf},
		{[]string{set}, []string{"The Band – Set"}, ofSet},
		{[]string{set, own, half}, []string{"The Band – Set", "The Band – Own", "The Band – Half"}, slices.Concat(ofOwn, ofSet, ofHalf)},
	} {
		c.plans(cloudcopy.ChoiceAlbums, choice.ids...)
		if st := h.Holds(cloudcopy.Files{cloudcopy.GroupToSend: choice.send}); !*st.Complete || !slices.Equal(st.Choice.Names, choice.names) {
			t.Errorf("the plan of %v is complete %v, of %v", choice.names, *st.Complete, st.Choice.Names)
		}
	}
}

// TestAPlanOfAnAlbumFromElsewhere names the album's songs, and nothing here: no
// folder is the album's own though it has the same path, neither that of a disc
// nor the one above it. A folder is the album's own by the songs that lie in it
// on this bridge's own disks, each asked for itself: a song of another device
// makes none its own, and takes none away from an album that has songs there.
func TestAPlanOfAnAlbumFromElsewhere(t *testing.T) {
	beside := []string{"Music/Set/CD1/disc.jpg", "Music/Set/CD1/notes.pdf", "Music/Set/booklet.pdf", "Music/Set/cover.jpg"}
	for _, album := range []struct {
		name        string
		here, there []string // its songs
		holds       cloudcopy.Files
		asked       []string
	}{
		{"every song", nil, []string{"Set/CD1/01", "Set/CD1/02"},
			cloudcopy.Files{cloudcopy.GroupElsewhere: {"The Band – 01", "The Band – 02"}}, []string{"capacity", "capacity"}},
		{"one of two songs", []string{"Set/CD1/01"}, []string{"Set/CD1/02"},
			cloudcopy.Files{cloudcopy.GroupElsewhere: {"The Band – 02"}, cloudcopy.GroupToSend: append([]string{"Music/Set/CD1/01.flac"}, beside...)},
			[]string{"capacity", "check", "capacity"}},
		{"one song, the others in folders that hold none of it here", []string{"Set/CD1/01"}, []string{"Set/CD2/02", "Scans/03", "Box/CD1/04"},
			cloudcopy.Files{cloudcopy.GroupElsewhere: {"The Band – 02", "The Band – 03", "The Band – 04"},
				cloudcopy.GroupToSend: append([]string{"Music/Set/CD1/01.flac"}, beside...)},
			[]string{"capacity", "check", "capacity"}},
	} {
		t.Run(album.name, func(t *testing.T) {
			library := newCloud(t)
			h := library.home()
			for _, name := range append([]string{"Music/Set/CD2/disc.jpg", "Music/Scans/passport.jpg", "Music/Box/letter.pdf", "Music/Box/CD1/disc.jpg"}, beside...) {
				h.Put(name, picture)
			}
			from := func(row *manifest.Track, id string) {
				h.Add(row)
				if err := h.Store.UpsertUPnPRouting(t.Context(), &manifest.UPnPRouting{SourcePath: row.Path, ServerUDN: "uuid:tv", ObjectID: id,
					ResURL: "http://192.0.2.1/" + id}); err != nil {
					t.Fatal(err)
				}
			}
			from(h.Row("Music/Set/CD1/09.flac"), "another album's")
			for _, song := range slices.Concat(album.here, album.there) {
				row := h.Row("Music/" + song + ".flac")
				row.Album = "Set"
				if slices.Contains(album.here, song) {
					h.Put("Music/"+song+".flac", "a song")
					h.Add(row)
				} else {
					from(row, song)
				}
			}
			c := consoleOf(t, h)
			c.plans(cloudcopy.ChoiceAlbums, c.idOf("albums", "Set"))
			h.Holds(album.holds)
			if was := library.was(); !slices.Equal(was, album.asked) {
				t.Errorf("the library is asked %v, want %v", was, album.asked)
			}
		})
	}
}

// TestAPlanOfAnAlbumWithNoFolderOfItsOwn, whose songs lie in a library folder
// itself, here one that is a link: what lies beside them goes along all the same,
// each file once and under its name below that library folder.
func TestAPlanOfAnAlbumWithNoFolderOfItsOwn(t *testing.T) {
	for _, folders := range [][]string{{"Music"}, {"Music", "Attic"}} {
		t.Run(strings.Join(folders, " and "), func(t *testing.T) {
			h := newCloud(t).home(folders...)
			h.Songs("Music/1.flac")
			for _, beside := range []string{"back.jpg", "booklet.pdf", "cover.jpg"} {
				h.Put("Music/"+beside, picture)
			}
			h.Move("Music", "disk")
			h.Link("disk", "Music")
			c := consoleOf(t, h)
			c.plans(cloudcopy.ChoiceAlbums, c.idOf("albums", "Music"))
			h.Holds(cloudcopy.Files{cloudcopy.GroupToSend: {"Music/1.flac", "Music/back.jpg", "Music/booklet.pdf", "Music/cover.jpg"}})
		})
	}
}

// TestAPlanOfAPlaylist takes each song once, with its folder's cover. What it
// cannot take is named, each entry of it: one that plays from another device, one
// that the library here hides as a duplicate, and one that is gone.
func TestAPlanOfAPlaylist(t *testing.T) {
	ctx := context.Background()
	h := newCloud(t).home()
	h.Songs("Music/A/1.flac", "Music/A/2.flac", "Music/B/3.flac")
	h.Put("Music/A/cover.jpg", picture)
	h.Put("Music/A/other.jpg", picture)
	far := h.Row("Music/A/1.flac")
	far.Path, far.Title = "The TV/4.flac", "Through this bridge"
	h.Add(far)
	_, hidden := h.Store.ApplyDupeStamps(ctx, []manifest.DupeStamp{{Path: "A/2.flac", GroupID: "g", Tier: "same-format", Suppressed: true}})
	for _, err := range []error{
		hidden,
		h.Store.UpsertUPnPRouting(ctx, &manifest.UPnPRouting{SourcePath: far.Path, ServerUDN: "uuid:tv", ObjectID: "4", ResURL: "http://192.0.2.1/4"}),
		h.Store.UpsertPlaylist(ctx, "a phone", manifest.PlaylistRow{ID: "evening", Name: "Evening", LastModifiedAt: 1}, []manifest.PlaylistItemRow{
			{Position: 0, Path: "A/1.flac", Title: "One"},
			{Position: 1, OriginFingerprint: "another bridge", OriginPath: "X/9.flac", Title: "Elsewhere", Artist: "Them"},
			{Position: 2, Path: "A/2.flac", Title: "Hidden"},
			{Position: 3, Path: "A/gone.flac", Title: "Gone"},
			{Position: 4, Path: far.Path, Title: "Far"},
			{Position: 5, Path: "A/1.flac", Title: "One, again"},
		}),
		h.Store.UpsertPlaylist(ctx, "a phone", manifest.PlaylistRow{ID: "morning", Name: "Morning", LastModifiedAt: 1}, []manifest.PlaylistItemRow{
			{Position: 0, Path: "B/3.flac"}, {Position: 1, Path: "A/1.flac"},
		}),
		h.Store.UpsertPlaylist(ctx, "a phone", manifest.PlaylistRow{ID: "none", Name: "None", LastModifiedAt: 1}, nil),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	c := consoleOf(t, h)
	evening := cloudcopy.Files{
		cloudcopy.GroupToSend:    {"Music/A/1.flac", "Music/A/cover.jpg"},
		cloudcopy.GroupElsewhere: {"The Band – Through this bridge", "Them – Elsewhere"},
		cloudcopy.GroupUnknown:   {"A/2.flac", "A/gone.flac"},
	}
	c.plans(cloudcopy.ChoicePlaylists, c.idOf("playlists", "Evening"))
	if st := h.Holds(evening); *st.Complete || !slices.Equal(st.Choice.Names, []string{"Evening"}) {
		t.Errorf("a plan that lacks two entries is complete %v, of %v", *st.Complete, st.Choice.Names)
	}
	c.plans(cloudcopy.ChoicePlaylists, "evening", "morning")
	evening[cloudcopy.GroupToSend] = append(evening[cloudcopy.GroupToSend], "Music/B/3.flac")
	h.Holds(evening)
	c.plans(cloudcopy.ChoicePlaylists, "none")
	if st := h.Holds(cloudcopy.Files{}); !*st.Complete || st.Room.NeededBytes != 0 {
		t.Errorf("the plan of a playlist with nothing in it says %+v", st)
	}
}

// TestAPlanOfAMix takes its songs as they were at the press, whatever the mix
// becomes, and a playlist that was saved of it keeps its own. A mix that cannot be
// read is refused: it must not pass for one with nothing in it.
func TestAPlanOfAMix(t *testing.T) {
	there := newCloud(t)
	h := there.home()
	h.Songs("Music/A/1.flac", "Music/A/2.flac", "Music/B/3.flac")
	h.Put("Music/A/cover.jpg", picture)
	mixes := func(drive string) {
		t.Helper()
		if err := h.Store.ReplaceSmartPlaylists(context.Background(), []manifest.StoredSmartPlaylist{
			{Slug: "drive", Kind: "listening", Title: "Drive", RefreshedAt: 1, ItemsJSON: []byte(drive)},
			{Slug: "hour", Kind: "timeOfDay", Title: "This hour", Position: 1, RefreshedAt: 1,
				ItemsJSON: []byte(`{"hourly": {"7": [{"position": 0, "path": "A/2.flac"}], "23": [{"position": 0, "path": "B/3.flac"}, {"position": 1, "path": "A/2.flac"}]}}`)},
			{Slug: "broken", Kind: "listening", Title: "Broken", Position: 2, RefreshedAt: 1, ItemsJSON: []byte(`[{"position": 0, "path": "A/1.fl`)},
			{Slug: "broken-hour", Kind: "timeOfDay", Title: "Broken hour", Position: 3, RefreshedAt: 1, ItemsJSON: []byte(`[]`)},
		}); err != nil {
			t.Fatal(err)
		}
	}
	mixes(`[{"position": 0, "path": "A/1.flac"}, {"position": 1, "path": "B/3.flac"}]`)
	c := consoleOf(t, h)
	first := cloudcopy.Files{cloudcopy.GroupToSend: {"Music/A/1.flac", "Music/A/cover.jpg", "Music/B/3.flac"}}
	hour := cloudcopy.Files{cloudcopy.GroupToSend: {"Music/A/2.flac", "Music/A/cover.jpg", "Music/B/3.flac"}}
	c.plans(cloudcopy.ChoiceMixes, c.idOf("mixes", "This hour"))
	h.Holds(hour)

	for _, broken := range []string{`["broken"]`, `["broken-hour"]`, `["drive", "broken"]`} {
		c.says("plan", `{"mixes": `+broken+`}`, http.StatusInternalServerError, "internal")
	}
	h.Holds(hour)

	code, _, body := c.send(http.MethodPost, "/api/smart-playlists/drive/save-as-playlist", "application/json", "{}")
	var saved struct{ ID string }
	if err := json.Unmarshal([]byte(body), &saved); err != nil || code != http.StatusOK {
		t.Fatalf("the mix is not saved: %d %s", code, body)
	}
	held := there.holds("check")
	c.plans(cloudcopy.ChoiceMixes, "drive")
	cloudcopy.Within(t, held.Here, "the check")
	mixes(`[{"position": 0, "path": "A/2.flac"}]`)
	close(held.Go)
	h.Holds(first)
	c.plans(cloudcopy.ChoicePlaylists, saved.ID)
	h.Holds(first)
	c.plans(cloudcopy.ChoiceMixes, "drive")
	h.Holds(cloudcopy.Files{cloudcopy.GroupToSend: {"Music/A/2.flac", "Music/A/cover.jpg"}})
}

// TestAChoiceThatNamesNothingIsRefused, and so is one of which this bridge does
// not have every part: a choice of nothing must not read as one of everything, nor
// a plan of some of it as one of all. The library is asked nothing, and the plan
// that is there stays.
func TestAChoiceThatNamesNothingIsRefused(t *testing.T) {
	there := newCloud(t)
	h := there.home()
	h.Songs("Music/A/1.flac")
	c := consoleOf(t, h)
	c.plans(cloudcopy.ChoiceSources, "Music")
	h.Ready()
	there.was()
	onDisk, err := json.Marshal(h.At("Music"))
	if err != nil {
		t.Fatal(err)
	}
	for status, bodies := range map[int]map[string][]string{
		http.StatusBadRequest: {
			"bad_request": {``, `{}`, `{"sources": null}`, `{"sources": []}`, `{"albums": []}`, `{"sources": ["Music"], "albums": ["x"]}`, `{"sources": [], "playlists": ["x"]}`,
				`{"everything": false}`, `{"everything": null}`, `{"everything": false, "sources": ["Music"]}`, `{"everything": true, "sources": ["Music"]}`, `{"everything": true, "albums": []}`},
			"bad-json": {`[]`, `"Music"`, `{"paths": ["Music"]}`, `{"sources": "Music"}`, `{"sources": [1]}`, `{"sources": ["Music"]}{}`, `{"sources": ["Music"]`,
				`{"everything": "true"}`, `{"everything": 1}`, `{"everything": ["Music"]}`},
		},
		http.StatusNotFound: {
			"not_found": {`{"sources": ["Nowhere"]}`, `{"sources": ["Music", "Nowhere"]}`, `{"sources": ["A"]}`, `{"sources": ["Music/A"]}`, `{"sources": [""]}`,
				`{"sources": [` + string(onDisk) + `]}`, `{"albums": ["x"]}`, `{"playlists": ["x"]}`, `{"mixes": ["x"]}`, `{"mixes": [""]}`},
		},
	} {
		for word, list := range bodies {
			for _, body := range list {
				// The word for a library folder on the wire is none that the page shows.
				if got, _ := c.says("plan", body, status, word)["message"].(string); word == "not_found" && strings.Contains(got, "sources") {
					t.Errorf("%s is refused with %q", body, got)
				}
			}
		}
	}
	c.says("plan/cancel", `{"plan": 1}`, http.StatusBadRequest, "bad-json")
	h.Resolver.SetRoots(nil)
	c.says("plan", everything, http.StatusNotFound, "not_found") // there is no library folder
	h.Resolver.SetRoots(h.Roots)
	h.Holds(cloudcopy.Files{cloudcopy.GroupToSend: {"Music/A/1.flac"}})
	if was := there.was(); len(was) != 0 {
		t.Errorf("the library is asked %v", was)
	}
}

// TestLibraryFoldersChangedOnTheSettingsPage end the plan that is being made, and
// the settings page waits for no answer of the library. The plan before does not
// hold either while the folders are others, and does again once they are the same.
func TestLibraryFoldersChangedOnTheSettingsPage(t *testing.T) {
	there := newCloud(t)
	h := there.home("Attic", "Cellar")
	h.Songs("Attic/1.flac", "Cellar/2.flac")
	h.Put("Barn/3.flac", "a song")
	c := consoleOf(t, h)
	all := cloudcopy.Files{cloudcopy.GroupToSend: {"Attic/1.flac", "Cellar/2.flac"}}
	c.plans(cloudcopy.ChoiceSources, "Attic", "Cellar")
	was := h.Holds(all)
	barn, err := json.Marshal(map[string]string{"path": h.At("Barn")})
	if err != nil {
		t.Fatal(err)
	}

	held := there.holds("check")
	c.plans(cloudcopy.ChoiceSources, "Attic", "Cellar")
	cloudcopy.Within(t, held.Here, "the check")
	if code, _, body := c.send(http.MethodPost, "/api/roots", "application/json", string(barn)); code != http.StatusCreated {
		t.Fatalf("the library folder is not added: %d %s", code, body)
	}
	close(held.Go)
	if st := h.Stopped("other-folders", ""); st.Before == nil || st.Before.State != cloudcopy.PlanStopped || st.Before.Reason != "other-folders" {
		t.Errorf("the plan before says %+v", st.Before)
	}
	c.asks(http.MethodGet, "plan/files?plan="+was.ID+"&group=to-send", "", http.StatusConflict, "cloud_copy_no_plan")

	if code, _, body := c.send(http.MethodDelete, "/api/roots", "application/json", string(barn)); code != http.StatusNoContent {
		t.Fatalf("the library folder is not removed: %d %s", code, body)
	}
	stays(t, h, h.Status(), 2)
	c.plans(cloudcopy.ChoiceSources, "Attic", "Cellar")
	h.Holds(all)
}

// TestEverythingIsTheLibraryFoldersOfThePress: a press for everything names no folder, and
// the plan is one of those that the bridge has at that moment, which it keeps and shows by
// their names. One that is added after that is not in it, and the plan stops as any other
// does: it never passes for one of everything.
func TestEverythingIsTheLibraryFoldersOfThePress(t *testing.T) {
	there := newCloud(t)
	h := there.home()
	h.Songs("Music/1.flac")
	c := consoleOf(t, h)
	songs := []string{"Music/1.flac"}
	// adds adds a library folder on the settings page, with a song that a scan then finds.
	adds := func(folder, song string) {
		t.Helper()
		h.Put(folder+"/"+song, "a song")
		body, err := json.Marshal(map[string]string{"path": h.At(folder)})
		if err != nil {
			t.Fatal(err)
		}
		if code, _, said := c.send(http.MethodPost, "/api/roots", "application/json", string(body)); code != http.StatusCreated {
			t.Fatalf("the library folder is not added: %d %s", code, said)
		}
		h.Roots, songs = append(h.Roots, h.At(folder)), append(songs, folder+"/"+song)
		h.Index(songs...) // each of them, since a second folder changes every path in the index
	}
	holds := func(folders ...string) {
		t.Helper()
		if st := c.begins(everything, cloudcopy.ChoiceSources); !slices.Equal(st.Choice.Names, folders) {
			t.Errorf("the press is answered with the folders %v, want %v", st.Choice.Names, folders)
		}
		if st := h.Holds(cloudcopy.Files{cloudcopy.GroupToSend: songs}); !slices.Equal(st.Choice.Names, folders) {
			t.Errorf("the plan is one of %v, want %v", st.Choice.Names, folders)
		}
	}

	holds("Music")
	adds("Barn", "2.flac")
	h.Stopped("other-folders", "") // the one before
	holds("Music", "Barn")

	held := there.holds("capacity") // the first thing that the making of a plan asks for
	c.begins(everything, cloudcopy.ChoiceSources)
	cloudcopy.Within(t, held.Here, "the question for the room")
	adds("Cellar", "3.flac")
	close(held.Go)
	if st := h.Stopped("other-folders", ""); !slices.Equal(st.Choice.Names, []string{"Music", "Barn"}) {
		t.Errorf("the plan that stopped is one of %v", st.Choice.Names)
	}
	holds("Music", "Barn", "Cellar")
}

// TestTheConsoleAfterARestart, after a restore in place with the same sign-in, and
// after the sign-out.
func TestTheConsoleAfterARestart(t *testing.T) {
	there := newCloud(t)
	h := there.home()
	h.Songs("Music/1.flac")
	all := cloudcopy.Files{cloudcopy.GroupToSend: {"Music/1.flac"}}
	c := consoleOf(t, h)
	c.plans(cloudcopy.ChoiceSources, "Music")
	h.Holds(all)

	held := there.holds("check")
	c.plans(cloudcopy.ChoiceSources, "Music")
	cloudcopy.Within(t, held.Here, "the check")
	h.Start()
	h.Rests()
	c = consoleOf(t, h)
	stays(t, h, h.Stopped("restarted", ""), 1)
	c.plans(cloudcopy.ChoiceSources, "Music")
	h.Holds(all)
	h.Start()
	h.Rests()
	c = consoleOf(t, h)
	was := h.Holds(all)

	h.Restored()
	c = consoleOf(t, h)
	h.Stopped("restored", "")
	c.asks(http.MethodGet, "plan/files?plan="+was.ID+"&group=to-send", "", http.StatusConflict, "cloud_copy_no_plan")
	c.plans(cloudcopy.ChoiceSources, "Music")
	was = h.Holds(all)

	h.Script.Answer("revoke")
	if code, _, body := c.send(http.MethodPost, "/api/cloud-copy/sign-out", "", ""); code != http.StatusOK && code != http.StatusAccepted {
		t.Fatalf("the sign-out: %d %s", code, body)
	}
	if got := c.asks(http.MethodGet, "plan", "", http.StatusOK, cloudcopy.PlanNone); got["next"] != "Sign in to 1-bit Cloud first." || got["before"] != nil {
		t.Errorf("after the sign-out the plan says %v", got)
	}
	c.says("plan", `{"sources": ["Music"]}`, http.StatusConflict, "cloud_copy_not_signed_in")
	c.says("plan/cancel", planNamed(was.ID), http.StatusConflict, "cloud_copy_no_plan")
	c.asks(http.MethodGet, "plan/files?plan="+was.ID+"&group=to-send", "", http.StatusConflict, "cloud_copy_no_plan")
}
