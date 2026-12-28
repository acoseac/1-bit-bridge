package upnpingest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/dupes"
	"github.com/acoseac/1-bit-bridge/internal/formatgate"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// variousArtists is a compilation's album credit as a server writes it.
const variousArtists = `<upnp:artist role="AlbumArtist">Various Artists</upnp:artist>`

// addCreditRoutes queues one full walk's exchange as addWalkRoutes does, its
// one album holding a track for each of artists, the artist elements of that
// track's item as they are given, and the server's update ID is updateID.
func addCreditRoutes(stub *stubSOAP, updateID string, artists []string) {
	const head = `<DIDL-Lite xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:upnp="urn:schemas-upnp-org:metadata-1-0/upnp/">`
	stub.addRoute("GetSystemUpdateID", wrapSystemUpdateID(updateID))
	for _, c := range []struct{ id, parent, title string }{
		{"64$0", "64", "Music"}, {"64$0$0", "64$0", "Folder"}, {"64$0$0$0", "64$0$0", "Album"},
	} {
		stub.addRoute("Browse", wrapBrowse(head+
			`<container id="`+c.id+`" parentID="`+c.parent+`"><dc:title>`+c.title+`</dc:title>`+
			`<upnp:class>object.container.storageFolder</upnp:class></container></DIDL-Lite>`, 1, 1))
	}
	var items strings.Builder
	for i, elements := range artists {
		fmt.Fprintf(&items, `<item id="64$0$0$0$%[1]d" parentID="64$0$0$0"><dc:title>Track</dc:title>`+
			`<upnp:class>object.item.audioItem.musicTrack</upnp:class>%[2]s<upnp:album>Album</upnp:album>`+
			`<upnp:originalTrackNumber>%[1]d</upnp:originalTrackNumber>`+
			`<res protocolInfo="http-get:*:audio/x-flac:*" size="999">http://h:8200/MediaItems/%[1]d.flac</res></item>`,
			i+1, elements)
	}
	stub.addRoute("Browse", wrapBrowse(head+items.String()+`</DIDL-Lite>`, len(artists), len(artists)))
}

// creditPath is the path a walk gives the n-th track of addCreditRoutes.
func creditPath(n int) string {
	return fmt.Sprintf("Chord 2Go/Music/Folder/Album/%02d - Track.flac", n)
}

// walkCredits runs one walk of ing over addCreditRoutes' answers, its clock
// standing at now, and fails the test unless the walk ran whole and reaped
// nothing.
func walkCredits(t *testing.T, ing *Ingester, stub *stubSOAP, now time.Time, updateID string, artists []string) ServerIngestResult {
	t.Helper()
	addCreditRoutes(stub, updateID, artists)
	res, err := ing.Run(context.Background(), Options{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	pr := res.PerServer[0]
	if pr.Err != nil || pr.Skipped || pr.Walked != len(artists) || pr.Reaped != 0 {
		t.Fatalf("walk: err=%v skipped=%v walked=%d reaped=%d; want no error, not skipped, %d walked, none reaped",
			pr.Err, pr.Skipped, pr.Walked, pr.Reaped, len(artists))
	}
	return pr
}

// creditRows is every stored row by its path, read by ListTracks: GetTrack
// leaves a cover's version and the enriched mark out.
func creditRows(t *testing.T, store *manifest.Store) map[string]manifest.Track {
	t.Helper()
	tracks, err := store.ListTracks(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTracks: %v", err)
	}
	rows := make(map[string]manifest.Track, len(tracks))
	for _, tr := range tracks {
		rows[tr.Path] = tr
	}
	return rows
}

// TestIngester_Run_ACompilationKeepsItsPerformersAndItsAlbum: a server names
// each track's performer and, by a role, the album's artist, in either order.
// Every row keeps its performer, and the rows are one album.
func TestIngester_Run_ACompilationKeepsItsPerformersAndItsAlbum(t *testing.T) {
	const ana, bo = `<upnp:artist>Ana</upnp:artist>`, `<upnp:artist>Bo</upnp:artist>`
	for name, artists := range map[string][]string{
		"the performer first":      {ana + variousArtists, bo + variousArtists},
		"the album's artist first": {variousArtists + ana, variousArtists + bo},
	} {
		t.Run(name, func(t *testing.T) {
			store, stub := openIngestTestStore(t), newStubSOAP()
			walkCredits(t, newSkipTestIngester(t, stub, store), stub, time.Unix(1000, 0), "7", artists)

			rows := creditRows(t, store)
			var albums []string
			for i, performer := range []string{"Ana", "Bo"} {
				row := rows[creditPath(i+1)]
				if row.Artist != performer || row.AlbumArtist != "Various Artists" {
					t.Errorf("track %d: artist %q, album artist %q; want %q, %q",
						i+1, row.Artist, row.AlbumArtist, performer, "Various Artists")
				}
				albums = append(albums, dupes.AlbumIDOf(dupes.Resolve(dupes.Row{
					Path: row.Path, Title: row.Title, Artist: row.Artist, AlbumArtist: row.AlbumArtist, Album: row.Album,
				})))
			}
			if albums[0] != albums[1] {
				t.Errorf("the two tracks are of the albums %q and %q; want one album", albums[0], albums[1])
			}
		})
	}
}

// TestIngester_Run_TheNextWalkRepairsARowWithOneCreditInBothFields: a library
// imported while one name went into both fields. The next walk writes the
// damaged rows again and no other, a delta carries those two, and the walk
// after it writes nothing.
func TestIngester_Run_TheNextWalkRepairsARowWithOneCreditInBothFields(t *testing.T) {
	ctx := context.Background()
	performers := []string{"Ana", "Bo", "Cy"}
	var artists []string
	for _, p := range performers {
		artists = append(artists, `<upnp:artist>`+p+`</upnp:artist>`+variousArtists)
	}
	store, stub := openIngestTestStore(t), newStubSOAP()
	start := time.Unix(1_000_000, 0)
	walkCredits(t, newSkipTestIngester(t, stub, store), stub, start, "7", artists)

	// The album's artist in both fields of the first row, the performer in
	// both of the second, the third as the walk wrote it. Then all three are
	// enriched, each with a cover of its own.
	for i, name := range []string{"Various Artists", "Bo", ""} {
		tr, err := store.GetTrack(ctx, creditPath(i+1))
		if err != nil || tr == nil {
			t.Fatalf("GetTrack(%d): %v / %v", i+1, tr, err)
		}
		if name != "" {
			tr.Artist, tr.AlbumArtist = name, name
			if err := store.UpsertTrack(ctx, tr); err != nil {
				t.Fatalf("UpsertTrack(%d): %v", i+1, err)
			}
		}
		tr.ArtworkMBID = fmt.Sprintf("cover-%d", i+1)
		if err := store.MarkEnriched(ctx, tr); err != nil {
			t.Fatalf("MarkEnriched(%d): %v", i+1, err)
		}
		if n, err := store.SetArtworkVersionAndBumpIndex(ctx, tr.ArtworkMBID, "v1"); err != nil || n != 1 {
			t.Fatalf("SetArtworkVersionAndBumpIndex(%d): %d rows, %v; want 1", i+1, n, err)
		}
	}
	before := creditRows(t, store)
	noted, ok, err := store.LibraryWatermark(ctx)
	if err != nil || !ok {
		t.Fatalf("LibraryWatermark: %v, %v", ok, err)
	}

	// The bridge after its update: a new ingester, which holds no update ID,
	// so a server that says nothing has changed since is walked all the same.
	stub = newStubSOAP()
	ing := newSkipTestIngester(t, stub, store)
	if pr := walkCredits(t, ing, stub, start.Add(time.Hour), "7", artists); pr.Unchanged != 1 {
		t.Errorf("the repairing walk found %d rows unchanged; want 1", pr.Unchanged)
	}
	repaired := []string{creditPath(1), creditPath(2)}
	after := creditRows(t, store)
	for i, performer := range performers {
		row := after[creditPath(i+1)]
		if row.Artist != performer || row.AlbumArtist != "Various Artists" {
			t.Errorf("track %d: artist %q, album artist %q; want %q, %q",
				i+1, row.Artist, row.AlbumArtist, performer, "Various Artists")
		}
	}
	for _, p := range repaired {
		if row := after[p]; row.ArtworkMBID != "" || row.ArtworkVersion != "" {
			t.Errorf("%s keeps the cover %q, version %q; want none until it is enriched again", p, row.ArtworkMBID, row.ArtworkVersion)
		}
	}
	third := after[creditPath(3)]
	if !reflect.DeepEqual(third, before[third.Path]) {
		t.Errorf("the right row was written again: %+v; want %+v", third, before[third.Path])
	}
	if third.ArtworkMBID != "cover-3" || third.ArtworkVersion != "v1" {
		t.Errorf("the right row's cover is %q, version %q; want its own", third.ArtworkMBID, third.ArtworkVersion)
	}
	queued, err := store.UnenrichedTracks(ctx, 10)
	if err != nil {
		t.Fatalf("UnenrichedTracks: %v", err)
	}
	var paths []string
	for _, tr := range queued {
		paths = append(paths, tr.Path)
	}
	slices.Sort(paths)
	if !slices.Equal(paths, repaired) {
		t.Errorf("queued for enrichment: %q; want %q", paths, repaired)
	}

	var body bytes.Buffer
	if err := manifest.WriteManifest(ctx, &body, store, nil, time.Unix(0, noted), formatgate.All()); err != nil {
		t.Fatalf("WriteManifest: %v", err)
	}
	var delta manifest.Manifest
	var keys map[string]json.RawMessage
	for _, into := range []any{&delta, &keys} {
		if err := json.Unmarshal(body.Bytes(), into); err != nil {
			t.Fatalf("the delta is no JSON: %v\n%s", err, body.Bytes())
		}
	}
	var sent []string
	for _, tr := range delta.Tracks {
		sent = append(sent, fmt.Sprintf("%s: %s / %s", tr.Path, tr.Artist, tr.AlbumArtist))
	}
	want := []string{repaired[0] + ": Ana / Various Artists", repaired[1] + ": Bo / Various Artists"}
	if !slices.Equal(sent, want) {
		t.Errorf("the delta carries %q; want %q", sent, want)
	}
	for _, key := range []string{"deleted", "deltaIncomplete"} {
		if raw, there := keys[key]; there {
			t.Errorf("the delta carries %s: %s; want no such key", key, raw)
		}
	}

	settled, _, err := store.LibraryWatermark(ctx)
	if err != nil {
		t.Fatalf("LibraryWatermark after the repair: %v", err)
	}
	// This ingester holds the update ID by now: only a new one gets it to walk.
	last := start.Add(2 * time.Hour)
	if pr := walkCredits(t, ing, stub, last, "8", artists); pr.Unchanged != len(artists) {
		t.Errorf("the walk after the repair found %d rows unchanged; want all %d", pr.Unchanged, len(artists))
	}
	if mark, _, err := store.LibraryWatermark(ctx); err != nil || mark != settled {
		t.Errorf("the walk after the repair moved the watermark from %d to %d (%v)", settled, mark, err)
	}
	if rows := creditRows(t, store); !reflect.DeepEqual(rows, after) {
		t.Errorf("the walk after the repair changed the rows: %+v; want %+v", rows, after)
	}
	for i := range artists {
		rt, err := store.GetUPnPRouting(ctx, creditPath(i+1))
		if err != nil || rt == nil || !rt.LastSeenAt.Equal(last) {
			t.Errorf("track %d's routing: %+v, %v; want it seen at %v", i+1, rt, err, last)
		}
	}
}

// TestIngester_Run_OneArtistIsTheAlbumsToo: where the server names no artist
// of the album, the track's stands in for it, not the folder's name.
func TestIngester_Run_OneArtistIsTheAlbumsToo(t *testing.T) {
	store, stub := openIngestTestStore(t), newStubSOAP()
	walkCredits(t, newSkipTestIngester(t, stub, store), stub, time.Unix(1000, 0), "7",
		[]string{`<upnp:artist>Ana</upnp:artist>`})
	if row := creditRows(t, store)[creditPath(1)]; row.Artist != "Ana" || row.AlbumArtist != "Ana" || row.Album != "Album" {
		t.Errorf("artist %q, album artist %q, album %q; want %q, %q, %q",
			row.Artist, row.AlbumArtist, row.Album, "Ana", "Ana", "Album")
	}
}
