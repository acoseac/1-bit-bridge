package manifest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// What the console's adds do to playlists that phones wrote, and that every
// phone takes the bridge's copy of (backlog B2040).

// lateNight is a playlist as phones can leave one: positions with gaps, a song
// that stands in it twice, one this library does not know, and two entries of
// other sources, the last of which has the path of a song of this library.
func lateNight() []PlaylistItemRow {
	return []PlaylistItemRow{
		{Position: 2, Path: "Miles/Kind of Blue/01 So What.flac", Title: "So What", Artist: "Miles Davis"},
		{Position: 5, OriginFingerprint: "AB:CD", OriginPath: "Krall/Live/Romance.flac", Title: "Romance", Artist: "Diana Krall"},
		{Position: 6, Path: "Gone/Not in this library.flac", Title: "Unknown"},
		{Position: 9, Path: "Miles/Kind of Blue/01 So What.flac", Title: "So What", Artist: "Miles Davis"},
		{Position: 40, OriginFingerprint: "smb", OriginPath: "Bill/Portrait/02 Autumn Leaves.flac"},
	}
}

const (
	lateNightID    = "5e1f1c1e-0000-4000-8000-000000000001"
	lateNightStamp = int64(1_000)
)

// openWithLateNight is a store holding that playlist, as a phone wrote it,
// whose clock reads now. The notes it recorded are dropped.
func openWithLateNight(t *testing.T, now int64) (*Store, *syncNotes) {
	t.Helper()
	s, _, notes := openNotifyingStore(t)
	setClock(s, 500)
	if err := s.UpsertPlaylist(context.Background(), "0a1b2c", PlaylistRow{
		ID: lateNightID, Name: "Late Night", LastModifiedAt: lateNightStamp,
	}, lateNight()); err != nil {
		t.Fatal(err)
	}
	setClock(s, now)
	notes.pl = nil
	return s, notes
}

func playlistOf(t *testing.T, s *Store, id string) (PlaylistRow, []PlaylistItemRow) {
	t.Helper()
	p, items, err := s.GetPlaylist(context.Background(), id)
	if err != nil || p == nil {
		t.Fatalf("playlist %s: %v, %v", id, p, err)
	}
	return *p, items
}

// TestAnAddKeepsEveryStoredEntry: what stands in the playlist is as it was and
// where it was, and the new songs come after the highest position. A song is
// known by its path whatever its capitals and its leading slash, once among
// those given, and never by an entry of another source.
func TestAnAddKeepsEveryStoredEntry(t *testing.T) {
	s, notes := openWithLateNight(t, 9_000)
	ctx := context.Background()
	cover := PlaylistCover{Scope: CoverScopePlaylist, Key: lateNightID, ImageHash: "feed", Ext: "jpg"}
	if err := s.SetPlaylistCover(ctx, cover); err != nil {
		t.Fatal(err)
	}
	notes.pl = nil

	done, err := s.AddToPlaylist(ctx, ConsoleDeviceToken, lateNightID, []PlaylistSong{
		{Path: "Bill/Portrait/02 Autumn Leaves.flac", Title: "Autumn Leaves", Artist: "Bill Evans"},
		{Path: "/miles/KIND OF BLUE/01 so what.flac", Title: "So What", Artist: "Miles Davis"},
		{Path: "Miles/Kind of Blue/02 Freddie Freeloader.flac", Title: "Freddie Freeloader", Artist: "Miles Davis"},
		{Path: "bill/portrait/02 AUTUMN LEAVES.flac", Title: "again"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := (PlaylistAdded{Name: "Late Night", Added: 2, Already: 1}); done != want {
		t.Errorf("the add answered %+v, want %+v", done, want)
	}
	p, items := playlistOf(t, s, lateNightID)
	want := append(lateNight(),
		PlaylistItemRow{Position: 41, Path: "Bill/Portrait/02 Autumn Leaves.flac", Title: "Autumn Leaves", Artist: "Bill Evans"},
		PlaylistItemRow{Position: 42, Path: "Miles/Kind of Blue/02 Freddie Freeloader.flac", Title: "Freddie Freeloader", Artist: "Miles Davis"})
	if !slices.Equal(items, want) {
		t.Errorf("the playlist holds\n%+v\nwant\n%+v", items, want)
	}
	if want := (PlaylistRow{
		ID: lateNightID, DeviceToken: ConsoleDeviceToken, Name: "Late Night", LastModifiedAt: 9_000, UpdatedAt: 9_000,
	}); p != want {
		t.Errorf("the playlist is %+v, want %+v", p, want)
	}
	if got, ok, err := s.GetPlaylistCover(ctx, CoverScopePlaylist, lateNightID); err != nil || !ok || got.ImageHash != "feed" {
		t.Errorf("its cover is %+v, %v, %v", got, ok, err)
	}
	if len(notes.pl) != 1 {
		t.Errorf("the add was published %d times, want once", len(notes.pl))
	}
}

// TestAnAddOfNothingNewWritesNothing: not the stamp, not the last writer, and
// nothing is published.
func TestAnAddOfNothingNewWritesNothing(t *testing.T) {
	s, notes := openWithLateNight(t, 9_000)
	before := storedPlaylistOf(t, s.db, lateNightID)
	done, err := s.AddToPlaylist(context.Background(), ConsoleDeviceToken, lateNightID, []PlaylistSong{
		{Path: "Miles/Kind of Blue/01 So What.flac"}, {Path: "GONE/not in this library.flac"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := (PlaylistAdded{Name: "Late Night", Already: 2}); done != want {
		t.Errorf("the add answered %+v, want %+v", done, want)
	}
	if after := storedPlaylistOf(t, s.db, lateNightID); after != before {
		t.Errorf("an add of nothing new left %+v, was %+v", after, before)
	}
	if len(notes.pl) != 0 {
		t.Errorf("an add of nothing new was published %d times", len(notes.pl))
	}
}

// TestAnAddsStampIsAlwaysLaterThanTheStoredOne, or a phone would take the
// playlist for one it has.
func TestAnAddsStampIsAlwaysLaterThanTheStoredOne(t *testing.T) {
	for _, tc := range []struct {
		name      string
		now, want int64
	}{
		{"a clock ahead", lateNightStamp + 7, lateNightStamp + 7},
		{"the stamp's own instant", lateNightStamp, lateNightStamp + 1},
		{"a clock that went back", lateNightStamp - 400, lateNightStamp + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := openWithLateNight(t, tc.now)
			if _, err := s.AddToPlaylist(context.Background(), ConsoleDeviceToken, lateNightID,
				[]PlaylistSong{{Path: "New/One.flac"}}); err != nil {
				t.Fatal(err)
			}
			p, _ := playlistOf(t, s, lateNightID)
			if p.LastModifiedAt != tc.want || p.UpdatedAt != tc.now {
				t.Errorf("stamps %d and %d, want %d and %d", p.LastModifiedAt, p.UpdatedAt, tc.want, tc.now)
			}
		})
	}
}

// TestAnAddBetweenAPhonesReadAndItsPutIsNotLost: the phone's save starts from
// the copy before the add, and is answered with the one after it.
func TestAnAddBetweenAPhonesReadAndItsPutIsNotLost(t *testing.T) {
	s, _ := openWithLateNight(t, 9_000)
	ctx := context.Background()
	read, items := playlistOf(t, s, lateNightID)
	if _, err := s.AddToPlaylist(ctx, ConsoleDeviceToken, lateNightID, []PlaylistSong{{Path: "New/One.flac"}}); err != nil {
		t.Fatal(err)
	}
	_, stored := playlistOf(t, s, lateNightID)

	_, err := s.PutPlaylist(ctx, "0a1b2c", PlaylistRow{ID: lateNightID, Name: "Late Night", LastModifiedAt: 20_000},
		append(items, PlaylistItemRow{Position: 41, Path: "Phone/Its own.flac"}), &read.LastModifiedAt)
	var mismatch *PlaylistBaseMismatch
	if !errors.As(err, &mismatch) {
		t.Fatalf("the phone's save from the copy before the add answered %v, want a base mismatch", err)
	}
	if !slices.Equal(mismatch.Items, stored) {
		t.Errorf("it was answered with\n%+v\nwant what is stored\n%+v", mismatch.Items, stored)
	}
	if _, after := playlistOf(t, s, lateNightID); !slices.Equal(after, stored) {
		t.Errorf("the refused save left\n%+v\nwant\n%+v", after, stored)
	}
}

// TestTwoAddsAtOnceLoseNothing: each adds its own songs and, every time, one
// both have.
func TestTwoAddsAtOnceLoseNothing(t *testing.T) {
	s, _ := openWithLateNight(t, 9_000)
	const each = 25
	var added [2]int
	var wg sync.WaitGroup
	for g := range added {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range each {
				done, err := s.AddToPlaylist(context.Background(), ConsoleDeviceToken, lateNightID, []PlaylistSong{
					{Path: fmt.Sprintf("Page %d/%02d.flac", g, i)}, {Path: "Both/Shared.flac"},
				})
				if err != nil {
					t.Errorf("page %d, add %d: %v", g, i, err)
					return
				}
				added[g] += done.Added
			}
		}()
	}
	wg.Wait()
	_, items := playlistOf(t, s, lateNightID)
	if want := len(lateNight()) + 2*each + 1; len(items) != want || added[0]+added[1] != 2*each+1 {
		t.Fatalf("%d entries after %d+%d added, want %d", len(items), added[0], added[1], want)
	}
	if !slices.Equal(items[:len(lateNight())], lateNight()) {
		t.Errorf("the stored entries became %+v", items[:len(lateNight())])
	}
	seen := map[string]bool{}
	for i, it := range items[len(lateNight()):] {
		if it.Position != 41+i || seen[it.Path] {
			t.Errorf("entry %d is %+v, want position %d and its song once", i, it, 41+i)
		}
		seen[it.Path] = true
	}
}

// TestAnAddNeverBringsADeletedPlaylistBack: deleted a moment ago, erased, or
// never there, it is not there.
func TestAnAddNeverBringsADeletedPlaylistBack(t *testing.T) {
	s, notes := openWithLateNight(t, 9_000)
	ctx := context.Background()
	refused := func(state, id string) {
		t.Helper()
		if _, err := s.AddToPlaylist(ctx, ConsoleDeviceToken, id, []PlaylistSong{{Path: "New/One.flac"}}); !errors.Is(err, ErrPlaylistNotThere) {
			t.Errorf("an add to a playlist %s answered %v, want ErrPlaylistNotThere", state, err)
		}
	}
	refused("nobody made", "5e1f1c1e-0000-4000-8000-00000000ffff")

	if ok, err := s.TombstonePlaylist(ctx, lateNightID, "0a1b2c"); err != nil || !ok {
		t.Fatalf("delete: %v, %v", ok, err)
	}
	notes.pl = nil
	deleted := storedPlaylistOf(t, s.db, lateNightID)
	refused("deleted", lateNightID)
	if after := storedPlaylistOf(t, s.db, lateNightID); after != deleted {
		t.Errorf("the refused add left %+v, was %+v", after, deleted)
	}

	later := time.Unix(0, 9_000).Add(DeletedPlaylistRetention + time.Hour)
	s.now = func() time.Time { return later }
	if n, err := s.EraseDeletedPlaylists(ctx, later.Add(-time.Minute).UnixNano()); err != nil || n != 1 {
		t.Fatalf("erase: %d, %v", n, err)
	}
	erased := storedPlaylistOf(t, s.db, lateNightID)
	refused("erased", lateNightID)
	if after := storedPlaylistOf(t, s.db, lateNightID); after != erased {
		t.Errorf("the refused add left %+v, was %+v", after, erased)
	}
	if len(notes.pl) != 0 {
		t.Errorf("refused adds were published %d times", len(notes.pl))
	}
}

// TestAnAddRefusesWhatItCannotStore, and a call without a writer.
func TestAnAddRefusesWhatItCannotStore(t *testing.T) {
	s, notes := openWithLateNight(t, 9_000)
	before := storedPlaylistOf(t, s.db, lateNightID)
	ctx := context.Background()
	if _, err := s.AddToPlaylist(ctx, "", lateNightID, []PlaylistSong{{Path: "New/One.flac"}}); err == nil {
		t.Error("an add with no writer was taken")
	}
	if _, err := s.AddToPlaylist(ctx, ConsoleDeviceToken, lateNightID, []PlaylistSong{{Path: "New/One.flac"}, {Title: "no path"}}); err == nil {
		t.Error("a song without a path was taken")
	}
	if after := storedPlaylistOf(t, s.db, lateNightID); after != before || len(notes.pl) != 0 {
		t.Errorf("the refused adds left %+v, was %+v, published %d times", after, before, len(notes.pl))
	}
}

// phonesPlaylist and phonesEntry are a phone's PUT of a playlist, PROTOCOL.md's
// names and all.
type phonesPlaylist struct {
	ID                 string        `json:"id"`
	Name               string        `json:"name"`
	LastModifiedAt     int64         `json:"lastModifiedAt"`
	Items              []phonesEntry `json:"items"`
	ImageHash          string        `json:"imageHash"`
	BaseLastModifiedAt int64         `json:"baseLastModifiedAt"`
}

type phonesEntry struct {
	Position          int    `json:"position"`
	Path              string `json:"path,omitempty"`
	OriginFingerprint string `json:"originFingerprint,omitempty"`
	OriginPath        string `json:"originPath,omitempty"`
	Title             string `json:"title,omitempty"`
	Artist            string `json:"artist,omitempty"`
}

// phonesBytes is the length of a phone's body in the longest form it can send
// it: the app's encoder writes a slash as \/ unless it is told not to.
func phonesBytes(t *testing.T, body any) int {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return len(raw) + bytes.Count(raw, []byte("/"))
}

func phonesPlaylistBytes(t *testing.T, name string, lists ...[]PlaylistItemRow) int {
	t.Helper()
	body := phonesPlaylist{
		ID: strings.Repeat("i", 128), Name: name, LastModifiedAt: math.MaxInt64,
		ImageHash: strings.Repeat("f", 64), BaseLastModifiedAt: math.MaxInt64,
	}
	for _, items := range lists {
		for _, it := range items {
			body.Items = append(body.Items, phonesEntry(it))
		}
	}
	return phonesBytes(t, body)
}

// fullSizeOnly leaves a case of 50,000 rows to the builds without the race
// detector, which finds nothing in a test on one goroutine: the favorites' case
// takes 37 s with it and 0.9 s without. The smaller bounds beside each such case
// run the same code there. See compactFixtureRows.
func fullSizeOnly(t *testing.T) {
	t.Helper()
	if raceBuild {
		t.Skip("50,000 rows are for a build without the race detector")
	}
}

// TestAPlaylistStaysWhatAPhoneCanSendBack: at each bound of a phone's PUT the
// last song that fits is taken, and the next is refused with nothing written.
func TestAPlaylistStaysWhatAPhoneCanSendBack(t *testing.T) {
	ctx := context.Background()
	put := func(t *testing.T, items []PlaylistItemRow) (*Store, storedPlaylist) {
		t.Helper()
		s := newDeviceTestStore(t)
		if err := s.UpsertPlaylist(ctx, "0a1b2c", PlaylistRow{ID: lateNightID, Name: "Late Night", LastModifiedAt: 1}, items); err != nil {
			t.Fatal(err)
		}
		return s, storedPlaylistOf(t, s.db, lateNightID)
	}
	refuses := func(t *testing.T, s *Store, songs ...PlaylistSong) {
		t.Helper()
		before := storedPlaylistOf(t, s.db, lateNightID)
		if _, err := s.AddToPlaylist(ctx, ConsoleDeviceToken, lateNightID, songs); !errors.Is(err, ErrPlaylistTooLarge) {
			t.Errorf("an add past the bound answered %v, want ErrPlaylistTooLarge", err)
		}
		if after := storedPlaylistOf(t, s.db, lateNightID); after != before {
			t.Errorf("the refused add left %+v, was %+v", after, before)
		}
	}

	t.Run("entries", func(t *testing.T) {
		fullSizeOnly(t)
		items := make([]PlaylistItemRow, MaxPlaylistItems-1)
		for i := range items {
			items[i] = PlaylistItemRow{Position: i, Path: fmt.Sprintf("a/%05d.flac", i)}
		}
		s, _ := put(t, items)
		refuses(t, s, PlaylistSong{Path: "one.flac"}, PlaylistSong{Path: "two.flac"})
		if done, err := s.AddToPlaylist(ctx, ConsoleDeviceToken, lateNightID, []PlaylistSong{{Path: "one.flac"}}); err != nil || done.Added != 1 {
			t.Fatalf("the last song that fits: %+v, %v", done, err)
		}
		refuses(t, s, PlaylistSong{Path: "two.flac"})
		if done, err := s.AddToPlaylist(ctx, ConsoleDeviceToken, lateNightID, []PlaylistSong{{Path: "One.flac"}}); err != nil || done.Already != 1 {
			t.Errorf("a song that is in the full playlist: %+v, %v", done, err)
		}
	})

	t.Run("positions", func(t *testing.T) {
		s, _ := put(t, []PlaylistItemRow{{Position: math.MaxInt - 1, Path: "a.flac"}})
		refuses(t, s, PlaylistSong{Path: "one.flac"}, PlaylistSong{Path: "two.flac"})
		if _, err := s.AddToPlaylist(ctx, ConsoleDeviceToken, lateNightID, []PlaylistSong{{Path: "one.flac"}}); err != nil {
			t.Fatalf("the last position there is: %v", err)
		}
		if _, items := playlistOf(t, s, lateNightID); items[1].Position != math.MaxInt {
			t.Errorf("it stands at %d, want %d", items[1].Position, math.MaxInt)
		}
		refuses(t, s, PlaylistSong{Path: "two.flac"})
	})

	t.Run("bytes", func(t *testing.T) {
		// Slashes, quotes, control characters and an ampersand, which take more
		// in a body than they do here, and every member an entry can have.
		text := "a/b \"c\"\\\t\x01&" + string(rune(0xe9)) + strings.Repeat("d", 80)
		stored := []PlaylistItemRow{{Position: 0, OriginFingerprint: "AB:CD", OriginPath: "x/y.flac", Title: text}}
		for i := range 50 {
			stored = append(stored, PlaylistItemRow{Position: 1 + 3*i, Path: fmt.Sprintf("%d/%s", i, text), Title: text, Artist: text})
		}
		stored = append(stored, PlaylistItemRow{Position: 200, Path: "long.flac", Title: strings.Repeat("t", MaxPlaylistBodyBytes-64<<10)})
		songOf := func(n int) PlaylistSong { return PlaylistSong{Path: "new/one.flac", Title: strings.Repeat("u", n)} }
		s, _ := put(t, stored)
		rowOf := func(n int) []PlaylistItemRow {
			return []PlaylistItemRow{{Position: 201, Path: "new/one.flac", Title: songOf(n).Title}}
		}
		refused := sort.Search(64<<10, func(n int) bool { return !phoneCanSend("Late Night", stored, rowOf(n)) })
		if at := phonesPlaylistBytes(t, "Late Night", stored, rowOf(refused-1)); at > MaxPlaylistBodyBytes {
			t.Errorf("a playlist a phone sends in %d bytes is taken, more than the %d its PUT may have", at, MaxPlaylistBodyBytes)
		}
		if at := phonesPlaylistBytes(t, "Late Night", stored, rowOf(refused)); at < MaxPlaylistBodyBytes-4*phoneFrameBytes {
			t.Errorf("a playlist a phone sends in %d bytes is refused, far under the %d its PUT may have", at, MaxPlaylistBodyBytes)
		}
		refuses(t, s, songOf(refused))
		if done, err := s.AddToPlaylist(ctx, ConsoleDeviceToken, lateNightID, []PlaylistSong{songOf(refused - 1)}); err != nil || done.Added != 1 {
			t.Errorf("the last song that fits: %+v, %v", done, err)
		}
	})
}

// TestANewPlaylistIsOneAPhoneTakes: its name without the spaces around it, its
// songs from position 0, each once, the console's token, and one note.
func TestANewPlaylistIsOneAPhoneTakes(t *testing.T) {
	s, _, notes := openNotifyingStore(t)
	setClock(s, 7_000)
	ctx := context.Background()
	done, err := s.CreatePlaylist(ctx, ConsoleDeviceToken, lateNightID, "  Late Night ", []PlaylistSong{
		{Path: "a/1.flac", Title: "One", Artist: "A"}, {Path: "/A/1.FLAC"}, {Path: "a/2.flac"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := (PlaylistAdded{Name: "Late Night", Added: 2}); done != want {
		t.Errorf("the new playlist answered %+v, want %+v", done, want)
	}
	p, items := playlistOf(t, s, lateNightID)
	if want := (PlaylistRow{
		ID: lateNightID, DeviceToken: ConsoleDeviceToken, Name: "Late Night", LastModifiedAt: 7_000, UpdatedAt: 7_000,
	}); p != want {
		t.Errorf("the playlist is %+v, want %+v", p, want)
	}
	if want := []PlaylistItemRow{
		{Position: 0, Path: "a/1.flac", Title: "One", Artist: "A"}, {Position: 1, Path: "a/2.flac"},
	}; !slices.Equal(items, want) {
		t.Errorf("it holds %+v, want %+v", items, want)
	}
	if len(notes.pl) != 1 {
		t.Errorf("it was published %d times, want once", len(notes.pl))
	}
}

// TestNoSecondPlaylistOfOneNameIsMade, since a phone that receives one can
// delete its own. A deleted playlist's name is free.
func TestNoSecondPlaylistOfOneNameIsMade(t *testing.T) {
	composed, decomposed := string(rune(0xe9))+"tude", "e"+string(rune(0x301))+"tude"
	const other = "5e1f1c1e-0000-4000-8000-000000000002"
	for _, tc := range []struct {
		stored, asked string
		taken         bool
	}{
		{"Late Night", "Late Night", true},
		{"Late Night", " late NIGHT  ", true},
		{" Late Night", "Late Night", true},
		{composed, strings.ToUpper(composed), true},
		{composed, decomposed, true},
		{decomposed, strings.ToUpper(composed), true},
		{"Late Night", "Late  Night", false},
		{"Late Night", "Late Nights", false},
	} {
		t.Run(tc.stored+" and "+tc.asked, func(t *testing.T) {
			s, _, notes := openNotifyingStore(t)
			ctx := context.Background()
			if err := s.UpsertPlaylist(ctx, "0a1b2c", PlaylistRow{ID: lateNightID, Name: tc.stored, LastModifiedAt: 1}, lateNight()); err != nil {
				t.Fatal(err)
			}
			notes.pl = nil
			_, err := s.CreatePlaylist(ctx, ConsoleDeviceToken, other, tc.asked, []PlaylistSong{{Path: "a.flac"}})
			if !tc.taken {
				if err != nil || len(notes.pl) != 1 {
					t.Fatalf("another name answered %v and was published %d times", err, len(notes.pl))
				}
				return
			}
			var taken *PlaylistNameTaken
			if !errors.As(err, &taken) || taken.ID != lateNightID || taken.Name != tc.stored {
				t.Fatalf("a taken name answered %v (%+v), want the playlist that has it", err, taken)
			}
			if p, _, err := s.GetPlaylist(ctx, other); err != nil || p != nil || len(notes.pl) != 0 {
				t.Errorf("the refused playlist: %+v, %v, published %d times", p, err, len(notes.pl))
			}
			if ok, err := s.TombstonePlaylist(ctx, lateNightID, "0a1b2c"); err != nil || !ok {
				t.Fatalf("delete: %v, %v", ok, err)
			}
			if _, err := s.CreatePlaylist(ctx, ConsoleDeviceToken, other, tc.asked, []PlaylistSong{{Path: "a.flac"}}); err != nil {
				t.Errorf("a deleted playlist's name answered %v, want it free", err)
			}
		})
	}
}

// TestATakenNameIsAnsweredWithTheOneChangedLast, where two have it already.
func TestATakenNameIsAnsweredWithTheOneChangedLast(t *testing.T) {
	s := newDeviceTestStore(t)
	ctx := context.Background()
	for id, stamp := range map[string]int64{"older": 1, "newest": 9, "between": 5} {
		if err := s.UpsertPlaylist(ctx, "0a1b2c", PlaylistRow{ID: id, Name: "Late Night", LastModifiedAt: stamp}, nil); err != nil {
			t.Fatal(err)
		}
	}
	var taken *PlaylistNameTaken
	if _, err := s.CreatePlaylist(ctx, ConsoleDeviceToken, lateNightID, "late night", nil); !errors.As(err, &taken) || taken.ID != "newest" {
		t.Errorf("answered %v (%+v), want the one changed last", err, taken)
	}
}

// TestANewPlaylistNeedsANameAndAnIDOfItsOwn, and the bounds of a phone's PUT.
func TestANewPlaylistNeedsANameAndAnIDOfItsOwn(t *testing.T) {
	s, _, notes := openNotifyingStore(t)
	ctx := context.Background()
	song := []PlaylistSong{{Path: "a.flac"}}
	for _, name := range []string{"", " \t ", strings.Repeat("n", MaxPlaylistNameLen+1)} {
		if _, err := s.CreatePlaylist(ctx, ConsoleDeviceToken, lateNightID, name, song); !errors.Is(err, ErrPlaylistName) {
			t.Errorf("a name of %d bytes answered %v, want ErrPlaylistName", len(name), err)
		}
	}
	if _, err := s.CreatePlaylist(ctx, "", lateNightID, "Late Night", song); err == nil {
		t.Error("a playlist with no writer was made")
	}
	if _, err := s.CreatePlaylist(ctx, ConsoleDeviceToken, "", "Late Night", song); err == nil {
		t.Error("a playlist with no id was made")
	}
	many := make([]PlaylistSong, MaxPlaylistItems+1)
	for i := range many {
		many[i].Path = fmt.Sprintf("%d.flac", i)
	}
	if _, err := s.CreatePlaylist(ctx, ConsoleDeviceToken, lateNightID, "Late Night", many); !errors.Is(err, ErrPlaylistTooLarge) {
		t.Errorf("a playlist of %d songs answered %v, want ErrPlaylistTooLarge", len(many), err)
	}
	if lists, err := s.ListPlaylists(ctx); err != nil || len(lists) != 0 || len(notes.pl) != 0 {
		t.Fatalf("the refused playlists left %+v, %v, published %d times", lists, err, len(notes.pl))
	}

	longest := strings.Repeat("n", MaxPlaylistNameLen)
	if _, err := s.CreatePlaylist(ctx, ConsoleDeviceToken, lateNightID, longest, song); err != nil {
		t.Fatalf("the longest name there is: %v", err)
	}
	if ok, err := s.TombstonePlaylist(ctx, lateNightID, "0a1b2c"); err != nil || !ok {
		t.Fatalf("delete: %v, %v", ok, err)
	}
	if _, err := s.CreatePlaylist(ctx, ConsoleDeviceToken, lateNightID, "Another", song); err == nil {
		t.Error("a deleted playlist's id was given to a new one")
	}
}

// TestSongKeyIsWhatAPhoneKnowsASongBy, each key written by hand.
func TestSongKeyIsWhatAPhoneKnowsASongBy(t *testing.T) {
	r := func(runes ...rune) string { return string(runes) }
	for _, tc := range []struct{ name, path, want string }{
		{"as it is", "miles/so what.flac", "miles/so what.flac"},
		{"capitals", "Miles/So WHAT.FLAC", "miles/so what.flac"},
		{"a leading slash", "/Miles/So What.flac", "miles/so what.flac"},
		{"one slash alone", "//Miles.flac", "/miles.flac"},
		{"letters outside ASCII", r('B', 'J', 0xd6, 'R', 'K', '/', 0x416, 0x423, 0x41a), r('b', 'j', 0xf6, 'r', 'k', '/', 0x436, 0x443, 0x43a)},
		{"an accent after its letter", r('E', 0x301, 't'), r(0xe9, 't')},
		{"an accent in its letter", r(0xc9, 't'), r(0xe9, 't')},
		{"a capital I with a dot", r(0x130, 'z'), r('i', 0x307, 'z')},
		{"a sigma at a word's end", r(0x391, 0x3a3, '/', 'x'), r(0x3b1, 0x3c3, '/', 'x')},
		{"a capital sharp s", r(0x1e9e), r(0xdf)},
	} {
		if got := SongKey(tc.path); got != tc.want {
			t.Errorf("%s: %+q is known as %+q, want %+q", tc.name, tc.path, got, tc.want)
		}
	}
}
