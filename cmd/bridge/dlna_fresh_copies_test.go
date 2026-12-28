package main

// A DLNA player is offered a converted copy of a track only while the copy was
// made from the track's file as the index records it (backlog B1862).

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/dlna"
	"github.com/acoseac/1-bit-bridge/internal/formatgate"
	bridgefs "github.com/acoseac/1-bit-bridge/internal/fs"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

const (
	copiedAlbum = "Glasswing/Harbour"
	// copiedTrack is the track whose file a case replaces; copiedNeighbour, the
	// track beside it, keeps its file and the copy made from it.
	copiedTrack     = copiedAlbum + "/01 Harbour Light.flac"
	copiedNeighbour = copiedAlbum + "/02 Harbour Wall.flac"

	upscaledCopy  = "upscaled-v2-192000-24"
	optimizedCopy = "optimized-v2-48000-16"

	// The bytes of the copies, none of them a track's own.
	firstCopy     = "the copy of the first recording"
	secondCopy    = "the copy of the second recording"
	neighbourCopy = "the copy of Harbour Wall"

	copiesServer = "http://bridge.test:7790"
)

// copiesLibrary is an album of two tracks, a converted copy of each, and what a
// DLNA player reads them through: the ContentDirectory and the file route, over
// one adapter, a real store and the real scanner.
type copiesLibrary struct {
	root, copies string // the library, and the folder of the copies, outside it
	store        *manifest.Store
	scanner      *manifest.Scanner
	adapter      *manifestLibraryAdapter
	cds, files   http.HandlerFunc
}

func newCopiesLibrary(t *testing.T) *copiesLibrary {
	t.Helper()
	l := &copiesLibrary{root: filepath.Join(t.TempDir(), "Music"), copies: t.TempDir()}
	store, err := manifest.OpenStore(filepath.Join(t.TempDir(), "bridge.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	l.store, l.scanner = store, manifest.NewScanner([]string{l.root}, store, "")
	l.adapter = newManifestLibraryAdapter(store, bridgefs.New([]string{l.root}), []string{l.root}, formatgate.Set{}, testLogger())
	l.cds = dlna.ContentDirectoryHandler(l.adapter, func(*http.Request) string { return copiesServer })
	l.files = dlna.FileHandler(l.adapter, nil, nil, nil)

	at := time.Date(2026, 3, 14, 9, 26, 53, 0, time.UTC)
	l.writeTrack(t, copiedTrack, "Harbour Light", at)
	l.writeTrack(t, copiedNeighbour, "Harbour Wall", at.Add(time.Minute))
	l.scan(t)
	l.render(t, copiedTrack, upscaledCopy, firstCopy)
	l.render(t, copiedNeighbour, upscaledCopy, neighbourCopy)
	return l
}

// writeTrack writes a recording titled title as rel's file, over the one there,
// and gives it the time at.
func (l *copiesLibrary) writeTrack(t *testing.T, rel, title string, at time.Time) {
	t.Helper()
	p := filepath.Join(l.root, filepath.FromSlash(rel))
	writeFLACFixture(t, p, "ARTIST=Glasswing", "ALBUM=Harbour", "TITLE="+title)
	if err := os.Chtimes(p, at, at); err != nil {
		t.Fatal(err)
	}
}

func (l *copiesLibrary) stat(t *testing.T, rel string) os.FileInfo {
	t.Helper()
	info, err := os.Stat(filepath.Join(l.root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return info
}

// replaceTrack writes another recording over copiedTrack's file, titled title and
// later than the old one by later, and fails unless its size is the old one's
// exactly where sizeKept says so.
func (l *copiesLibrary) replaceTrack(t *testing.T, title string, later time.Duration, sizeKept bool) {
	t.Helper()
	was := l.stat(t, copiedTrack)
	l.writeTrack(t, copiedTrack, title, was.ModTime().Add(later))
	is := l.stat(t, copiedTrack)
	if got := is.ModTime().Sub(was.ModTime()); got != later || (is.Size() == was.Size()) != sizeKept {
		t.Fatalf("premise: the new file is %v later than the old one, %d bytes long where that was %d", got, is.Size(), was.Size())
	}
}

func (l *copiesLibrary) scan(t *testing.T) {
	t.Helper()
	if _, err := l.scanner.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// render makes the copy id of rel's file as it is now, holding content, and
// records it with that file's size and time, as every render does.
func (l *copiesLibrary) render(t *testing.T, rel, id, content string) {
	t.Helper()
	made := filepath.Join(l.copies, filepath.FromSlash(rel)+"."+id+".flac")
	writeSpelled(t, made, content)
	source := l.stat(t, rel)
	if err := l.store.UpsertVariant(context.Background(), manifest.VariantRow{
		SourcePath: rel, VariantID: id, SidecarPath: made, Format: "flac", SizeBytes: int64(len(content)),
		SourceMTimeNS: source.ModTime().UnixNano(), SourceSize: source.Size(),
	}); err != nil {
		t.Fatal(err)
	}
}

// rebuild has the adapter read the store again, as it does once its cache has
// expired.
func (l *copiesLibrary) rebuild(t *testing.T) {
	t.Helper()
	before := l.adapter.Generation()
	l.adapter.mu.Lock()
	l.adapter.cachedAt = time.Time{}
	l.adapter.mu.Unlock()
	if after := l.adapter.Generation(); after != before+1 {
		t.Fatalf("premise: the adapter's index went from generation %d to %d, want one rebuild", before, after)
	}
}

// requireListed requires rel under title with the original's URL and then one for
// each of copies, wherever a player finds it, and answers those URLs.
func (l *copiesLibrary) requireListed(t *testing.T, rel, title string, copies ...string) []string {
	t.Helper()
	id := dlna.TrackID("", rel)
	want := cdsItem{ID: id, Title: title, Res: []string{copiesServer + dlna.FilePathPrefix + id}}
	for _, c := range copies {
		want.Res = append(want.Res, want.Res[0]+"/variant-"+c+".flac")
	}
	for _, view := range []struct {
		name  string
		items []cdsItem
	}{
		{"All Tracks", cdsBrowse(t, l.cds, "1", "BrowseDirectChildren").items},
		{"the folder", cdsBrowse(t, l.cds, dlna.FolderObjectID(copiedAlbum), "BrowseDirectChildren").items},
		{"BrowseMetadata", cdsBrowse(t, l.cds, id, "BrowseMetadata").items},
		{"Search", cdsSearch(t, l.cds, "Glasswing").items},
	} {
		got := slices.DeleteFunc(view.items, func(it cdsItem) bool { return it.ID != id })
		if !reflect.DeepEqual(got, []cdsItem{want}) {
			t.Errorf("%s lists %s as %+v, want %+v", view.name, rel, got, want)
		}
	}
	return want.Res
}

func (l *copiesLibrary) get(url, byteRange string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, url, nil)
	if byteRange != "" {
		req.Header.Set("Range", byteRange)
	}
	rec := httptest.NewRecorder()
	l.files(rec, req)
	return rec
}

// requireServed requires a listed URL to answer content, whole and by a range.
func (l *copiesLibrary) requireServed(t *testing.T, url string, content []byte) {
	t.Helper()
	if rec := l.get(url, ""); rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), content) {
		t.Errorf("GET %s answers %d %q, want 200 %q", url, rec.Code, rec.Body, content)
	}
	if rec := l.get(url, "bytes=4-11"); rec.Code != http.StatusPartialContent || !bytes.Equal(rec.Body.Bytes(), content[4:12]) {
		t.Errorf("GET %s, bytes 4 to 11, answers %d %q, want 206 %q", url, rec.Code, rec.Body, content[4:12])
	}
}

// requireOriginalServed is requireServed for rel's own file as it is now.
func (l *copiesLibrary) requireOriginalServed(t *testing.T, url, rel string) {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(l.root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	l.requireServed(t, url, content)
}

// requireUnknown requires a URL listed earlier to answer as an unknown copy's.
func (l *copiesLibrary) requireUnknown(t *testing.T, url string) {
	t.Helper()
	if rec := l.get(url, ""); rec.Code != http.StatusNotFound {
		t.Errorf("GET %s answers %d %q, want 404", url, rec.Code, rec.Body)
	}
}

// requireKept requires the copy id of rel to be recorded still, and its file to
// hold content: a stale copy is no longer offered, and nothing else happens to it.
func (l *copiesLibrary) requireKept(t *testing.T, rel, id, content string) {
	t.Helper()
	row, err := l.store.GetVariant(context.Background(), rel, id)
	if err != nil || row == nil {
		t.Fatalf("the copy %s of %s is recorded no longer: %v, %v", id, rel, row, err)
	}
	if got, err := os.ReadFile(row.SidecarPath); err != nil || string(got) != content {
		t.Errorf("the file of the copy %s of %s holds %q (%v), want %q", id, rel, got, err, content)
	}
}

// requireWhole requires every container a player can open to hold what it held
// from the start: the two tracks in All Tracks and in their folder, and the two
// folders.
func (l *copiesLibrary) requireWhole(t *testing.T) {
	t.Helper()
	tracks := dlnaIDsOf([]string{copiedTrack, copiedNeighbour})
	folders, artist, album := dlna.FolderObjectID(""), dlna.FolderObjectID("Glasswing"), dlna.FolderObjectID(copiedAlbum)
	for _, c := range []struct {
		id                 string
		containers, tracks []string
	}{
		{"0", []string{"1", folders}, nil},
		{"1", nil, tracks},
		{folders, []string{artist}, nil},
		{artist, []string{album}, nil},
		{album, nil, tracks},
	} {
		kids := cdsBrowse(t, l.cds, c.id, "BrowseDirectChildren")
		var containers []string
		for _, k := range kids.containers {
			containers = append(containers, k.ID)
		}
		if got := cdsItemIDs(kids.items); !slices.Equal(containers, c.containers) || !slices.Equal(got, c.tracks) {
			t.Errorf("container %s holds containers %v and tracks %v, want %v and %v", c.id, containers, got, c.containers, c.tracks)
		}
	}
}

// TestAFreshCopyIsOfferedAfterItsOriginal: a copy made from the file as the index
// records it is listed after the original, by Browse and by Search, and its URL
// answers the copy's bytes, whole or a range of them.
func TestAFreshCopyIsOfferedAfterItsOriginal(t *testing.T) {
	l := newCopiesLibrary(t)
	urls := l.requireListed(t, copiedTrack, "Harbour Light", upscaledCopy)
	l.requireOriginalServed(t, urls[0], copiedTrack)
	l.requireServed(t, urls[1], []byte(firstCopy))
	l.requireWhole(t)
}

// TestACopyOfAReplacedFileIsNotOffered: once a scan has seen another recording at
// a track's path, a copy of the old one is neither listed nor served, whichever
// of the file's size and time has changed, however little. Until that scan the
// index still names the old recording, and its copy is offered with it: the
// index's stamp decides, never the file on the disk, so that a player in the
// middle of a queue is not stopped by a retag no scan has seen.
func TestACopyOfAReplacedFileIsNotOffered(t *testing.T) {
	const longer, asLong = "Harbour Light, Another Recording", "Harbour Night"
	for _, tc := range []struct {
		change   string
		title    string
		later    time.Duration
		sizeKept bool
	}{
		{"another size and another time", longer, time.Hour, false},
		{"an earlier time with the size kept", asLong, -time.Hour, true},
		{"a time one second later with the size kept", asLong, time.Second, true},
		{"another size with the old time put back", longer, 0, false},
	} {
		t.Run(tc.change, func(t *testing.T) {
			l := newCopiesLibrary(t)
			urls := l.requireListed(t, copiedTrack, "Harbour Light", upscaledCopy)
			l.replaceTrack(t, tc.title, tc.later, tc.sizeKept)

			l.rebuild(t)
			l.requireListed(t, copiedTrack, "Harbour Light", upscaledCopy)
			l.requireServed(t, urls[1], []byte(firstCopy))
			l.requireWhole(t)

			l.scan(t)
			l.rebuild(t)
			l.requireListed(t, copiedTrack, tc.title)
			l.requireOriginalServed(t, urls[0], copiedTrack)
			l.requireUnknown(t, urls[1])
			l.requireKept(t, copiedTrack, upscaledCopy, firstCopy)
			beside := l.requireListed(t, copiedNeighbour, "Harbour Wall", upscaledCopy)
			l.requireServed(t, beside[1], []byte(neighbourCopy))
			l.requireWhole(t)
		})
	}
}

// TestOfTwoCopiesOnlyTheFreshOneIsOffered: of two copies of a replaced file, the
// one made again from the new file is listed and served, and the other is not,
// though its bytes are still there.
func TestOfTwoCopiesOnlyTheFreshOneIsOffered(t *testing.T) {
	l := newCopiesLibrary(t)
	l.render(t, copiedTrack, optimizedCopy, firstCopy)
	urls := l.requireListed(t, copiedTrack, "Harbour Light", optimizedCopy, upscaledCopy)

	l.replaceTrack(t, "Harbour Light, Another Recording", time.Hour, false)
	l.scan(t)
	l.render(t, copiedTrack, upscaledCopy, secondCopy)
	l.rebuild(t)
	l.requireListed(t, copiedTrack, "Harbour Light, Another Recording", upscaledCopy)
	l.requireUnknown(t, urls[1])
	l.requireServed(t, urls[2], []byte(secondCopy))
	l.requireWhole(t)
}

// TestACopyRenderedAgainIsOfferedAgain: a copy the replaced file had left stale is
// listed and served once it is made from the new file. What the index built while
// it was stale offers is TestACopyOfAReplacedFileIsNotOffered's: nothing is
// asserted of it here.
func TestACopyRenderedAgainIsOfferedAgain(t *testing.T) {
	l := newCopiesLibrary(t)
	l.replaceTrack(t, "Harbour Light, Another Recording", time.Hour, false)
	l.scan(t)
	l.rebuild(t)
	l.render(t, copiedTrack, upscaledCopy, secondCopy)
	l.rebuild(t)

	urls := l.requireListed(t, copiedTrack, "Harbour Light, Another Recording", upscaledCopy)
	l.requireOriginalServed(t, urls[0], copiedTrack)
	l.requireServed(t, urls[1], []byte(secondCopy))
	l.requireWhole(t)
}
