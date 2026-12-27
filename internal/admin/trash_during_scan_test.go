package admin

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/dsn"
	"github.com/acoseac/1-bit-bridge/internal/dupes"
	"github.com/acoseac/1-bit-bridge/internal/formatgate"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// A track moved to the trash while a scan runs stays deleted (backlog B1801).
// Each test holds a real scan at the step before one of its writes, deletes
// through the console's own route meanwhile, lets the scan go, and looks at
// the library before the rescan the delete queued has run: that rescan would
// mend some of what it finds.
const (
	heldAlbum   = "Band/Album"
	heldTarget  = heldAlbum + "/01 Target.flac"
	heldSibling = heldAlbum + "/02 Sibling.flac"
	heldNew     = heldAlbum + "/03 New.flac"    // added since the last scan
	heldRespelt = heldAlbum + "/01 TARGET.flac" // the target's name in another case, which no file has
	dupeTwin    = "CopyC/Album/02 Other.flac"   // a smaller copy of dupeSolo, added since the last scan
)

// heldStep holds what comes to it: hold says that it has come, and waits for
// letGo.
type heldStep struct {
	came, gone         chan struct{}
	comeOnce, goneOnce sync.Once
}

func newHeldStep() *heldStep {
	return &heldStep{came: make(chan struct{}), gone: make(chan struct{})}
}

func (h *heldStep) hold() {
	h.comeOnce.Do(func() { close(h.came) })
	<-h.gone
}

func (h *heldStep) letGo() { h.goneOnce.Do(func() { close(h.gone) }) }

// scanUnderway is a scan held at one of its steps, and what a delete made
// meanwhile leaves to check.
type scanUnderway struct {
	srv       *Server
	at        *heldStep     // where the scan is held
	rescan    *heldStep     // where the rescan a delete queues is held, before the scanner's lock
	done      chan struct{} // closed once the scan has returned count and err
	count     int
	err       error
	events    atomic.Int64 // the library changes the store has announced
	announced int64        // events once the delete was made
	cursor    time.Time    // a phone that synced just before the delete
}

// holdScan starts scan and returns once it is held at.
func holdScan(t *testing.T, srv *Server, at *heldStep, scan func(context.Context) (int, error)) *scanUnderway {
	t.Helper()
	u := &scanUnderway{srv: srv, at: at, rescan: newHeldStep(), done: make(chan struct{})}
	srv.deps.Manifest.SetSyncHooks(manifest.SyncHooks{Library: func(int64) { u.events.Add(1) }})
	go func() {
		defer close(u.done)
		u.count, u.err = scan(context.Background())
	}()
	t.Cleanup(func() {
		u.at.letGo()
		u.rescan.letGo()
		waitClosed(t, u.done, "the end of the held scan")
	})
	select {
	case <-at.came:
	case <-u.done:
		t.Fatalf("the scan ended (%d, %v) and never came to the step it was to be held at", u.count, u.err)
	case <-time.After(bgScansWaitBound):
		t.Fatalf("the scan did not come to the step it was to be held at within %v", bgScansWaitBound)
	}
	return u
}

// trash deletes rel through the console while the scan is held, and returns
// once the rescan the delete queued is held too.
func (u *scanUnderway) trash(t *testing.T, rel string) {
	t.Helper()
	u.srv.deps.Scanner.SetBeforeScanLockForTests(u.rescan.hold)
	u.cursor = libraryCursor(t, u.srv)
	var res trashResultDTO
	if code := doJSON(t, u.srv.Handler(), "POST", "/api/library/trash",
		map[string]any{"paths": []string{rel}}, &res); code != http.StatusOK || res.OK != 1 {
		t.Fatalf("trash of %s = %d, %+v", rel, code, res)
	}
	waitClosed(t, u.rescan.came, "the rescan the delete queued")
	abs := filepath.Join(u.srv.deps.CfgHolder.Load().LibraryRoots[0], filepath.FromSlash(rel))
	if _, err := os.Stat(abs); !os.IsNotExist(err) {
		t.Fatalf("%s is still in its folder: %v", rel, err)
	}
	u.requireDeleted(t, "with the scan still held", rel)
	u.announced = u.events.Load()
}

// finish lets the scan go and returns its count once it has ended. The rescan
// stays held.
func (u *scanUnderway) finish(t *testing.T) int {
	t.Helper()
	u.at.letGo()
	waitClosed(t, u.done, "the end of the held scan")
	if u.err != nil {
		t.Fatalf("the held scan: %v", u.err)
	}
	return u.count
}

// runTheRescan lets the rescan the delete queued go and waits for its end.
func (u *scanUnderway) runTheRescan(t *testing.T) {
	t.Helper()
	u.rescan.letGo()
	srvBgScansWait(t, u.srv)
}

// requireDeleted fails unless rel has no row and no lyrics, and the phone that
// synced just before the delete is sent its deletion, once, and beside it the
// tracks changed (sorted) and no other.
func (u *scanUnderway) requireDeleted(t *testing.T, when, rel string, changed ...string) {
	t.Helper()
	ctx := context.Background()
	row, err := u.srv.deps.Manifest.GetTrack(ctx, rel)
	if err != nil {
		t.Fatal(err)
	}
	if row != nil {
		t.Errorf("%s: the deleted track has a row again, titled %q", when, row.Title)
	}
	ly, err := u.srv.deps.Manifest.GetLyrics(ctx, rel)
	if err != nil {
		t.Fatal(err)
	}
	if ly != nil {
		t.Errorf("%s: the deleted track has lyrics again, from %q", when, ly.SidecarName)
	}
	requireDelta(t, u.srv, when, u.cursor, []string{rel}, changed)
}

// requireNothingAnnounced fails if the store has announced a library change
// since the delete. The event at a full scan's end is another callback's, and
// is not counted.
func (u *scanUnderway) requireNothingAnnounced(t *testing.T) {
	t.Helper()
	if n := u.events.Load() - u.announced; n != 0 {
		t.Errorf("the scan announced %d library changes after the delete, and it wrote nothing", n)
	}
}

// libraryCursor is the cursor of a phone that has synced all there is now.
func libraryCursor(t *testing.T, srv *Server) time.Time {
	t.Helper()
	ns, ok, err := srv.deps.Manifest.LibraryWatermark(context.Background())
	if err != nil || !ok {
		t.Fatalf("the library's watermark: %v, %v", ok, err)
	}
	return time.Unix(0, ns)
}

// deltaSince is the delta a phone holding cursor is sent, as it reads it.
func deltaSince(t *testing.T, srv *Server, cursor time.Time) manifest.Manifest {
	t.Helper()
	var body bytes.Buffer
	provider := manifest.NewProvider(srv.deps.Manifest, srv.deps.Scanner)
	if err := provider.WriteManifest(context.Background(), &body, cursor, formatgate.All()); err != nil {
		t.Fatal(err)
	}
	var m manifest.Manifest
	if err := json.Unmarshal(body.Bytes(), &m); err != nil {
		t.Fatalf("the delta does not decode: %v\n%s", err, body.Bytes())
	}
	return m
}

// requireDelta fails unless the delta a phone holding cursor is sent covers
// all there was since, and holds exactly the deletions and the tracks given,
// both sorted.
func requireDelta(t *testing.T, srv *Server, when string, cursor time.Time, deleted, tracks []string) {
	t.Helper()
	m := deltaSince(t, srv, cursor)
	if m.DeltaIncomplete {
		t.Errorf("%s: the delta sends the phone to a full sync", when)
	}
	if !slices.Equal(m.Deleted, deleted) {
		t.Errorf("%s: the delta's deletions are %+q, want %+q", when, m.Deleted, deleted)
	}
	var paths []string
	for _, tr := range m.Tracks {
		paths = append(paths, tr.Path)
	}
	slices.Sort(paths)
	if !slices.Equal(paths, tracks) {
		t.Errorf("%s: the delta's tracks are %+q, want %+q", when, paths, tracks)
	}
}

// requireTitle fails unless rel's row carries the title its file holds now.
func requireTitle(t *testing.T, srv *Server, rel, want string) {
	t.Helper()
	row, err := srv.deps.Manifest.GetTrack(context.Background(), rel)
	if err != nil {
		t.Fatal(err)
	}
	if row == nil {
		t.Errorf("%s has no row, want one titled %q", rel, want)
	} else if row.Title != want {
		t.Errorf("%s is titled %q, want %q", rel, row.Title, want)
	}
}

// scanLibrary runs a full scan to its end.
func scanLibrary(t *testing.T, srv *Server) {
	t.Helper()
	if _, err := srv.deps.Scanner.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// libraryDB is a connection of the test's own to the bridge's database, for
// what no reader of the store tells.
func libraryDB(t *testing.T, srv *Server) *sql.DB {
	t.Helper()
	file := manifest.DefaultDBPath(srv.deps.CfgHolder.Load().DataDir)
	db, err := sql.Open("sqlite", dsn.File(file, "_pragma=busy_timeout(5000)"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// readInt reads the one number query answers for rel.
func readInt(t *testing.T, srv *Server, query, rel string) int64 {
	t.Helper()
	var n int64
	if err := libraryDB(t, srv).QueryRow(query, rel).Scan(&n); err != nil {
		t.Fatalf("%s (%s): %v", query, rel, err)
	}
	return n
}

// journalled counts rel's entries in the deletion journal, whatever a delta
// makes of them.
func journalled(t *testing.T, srv *Server, rel string) int64 {
	t.Helper()
	return readInt(t, srv, `SELECT COUNT(*) FROM manifest_deletions WHERE path = ?`, rel)
}

// holdTheReadOf holds a scan once a worker has read rel, before the row it
// read reaches the writer. What the other workers read waits in the writer's
// batch, which is written when the last of them has ended: three files are
// under scanBatchSize.
func holdTheReadOf(srv *Server, rel string) *heldStep {
	at := newHeldStep()
	name := path.Base(rel)
	srv.deps.Scanner.SetAfterExtractHookForTests(func(abs string) {
		if filepath.Base(abs) == name {
			at.hold()
		}
	})
	return at
}

// holdTheStamping holds a scan between its duplicate election and the write of
// the election's stamps, where one of them is a stamp want takes.
func holdTheStamping(srv *Server, want func(manifest.DupeStamp) bool) *heldStep {
	at := newHeldStep()
	srv.deps.Scanner.SetBeforeDupeStampsForTests(func(stamps []manifest.DupeStamp) {
		if slices.ContainsFunc(stamps, want) {
			at.hold()
		}
	})
	return at
}

// songTags are the tags of one track of the album "Album" by the artist
// "Band".
func songTags(title, albumArtist, track string) map[string]string {
	return map[string]string{
		"TITLE": title, "ARTIST": "Band", "ALBUMARTIST": albumArtist,
		"ALBUM": "Album", "DATE": "2001", "TRACKNUMBER": track,
	}
}

// writeTaggedFLAC writes a FLAC at rel that the extractor reads whole: five
// seconds of 16-bit stereo at 44.1 kHz by its header, the tags given, and no
// audio frame.
func writeTaggedFLAC(t *testing.T, root, rel string, tags map[string]string) {
	t.Helper()
	const rate = 44100
	var info [34]byte
	binary.BigEndian.PutUint16(info[0:2], 4096)
	binary.BigEndian.PutUint16(info[2:4], 4096)
	// The rate in 20 bits, the channels less one in 3, the bits less one in
	// 5, and the samples in 36.
	binary.BigEndian.PutUint64(info[10:18], rate<<44|1<<41|15<<36|rate*5)
	comments := []string{"1-bit-bridge test fixture"}
	for _, key := range slices.Sorted(maps.Keys(tags)) {
		comments = append(comments, key+"="+tags[key])
	}
	var vorbis []byte
	for i, c := range comments {
		vorbis = binary.LittleEndian.AppendUint32(vorbis, uint32(len(c)))
		vorbis = append(vorbis, c...)
		if i == 0 { // the vendor, and then how many comments follow
			vorbis = binary.LittleEndian.AppendUint32(vorbis, uint32(len(tags)))
		}
	}
	file := append([]byte("fLaC"), 0, 0, 0, byte(len(info)))
	file = append(file, info[:]...)
	n := len(vorbis)
	file = append(file, 0x80|4, byte(n>>16), byte(n>>8), byte(n)) // the last block, a comment block
	file = append(file, vorbis...)
	seedLibraryFile(t, root, rel, string(file))
}

// newScannedAlbum is a bridge whose library is one album of two tracks,
// scanned: the target, whose lyrics lie beside it, and a sibling. A file is
// missed three times before its row goes, so that no scan here retires one.
func newScannedAlbum(t *testing.T) (*Server, string) {
	t.Helper()
	srv, root := newSpellingServer(t)
	srv.deps.Scanner.SetDeleteThreshold(3)
	writeTaggedFLAC(t, root, heldTarget, songTags("Target", "Band", "1"))
	writeTaggedFLAC(t, root, heldSibling, songTags("Sibling", "Band", "2"))
	seedLibraryFile(t, root, strings.TrimSuffix(heldTarget, ".flac")+".lrc",
		"[00:01.00]The first line\n[00:03.00]The second line\n")
	scanLibrary(t, srv)
	requireTitle(t, srv, heldTarget, "Target")
	requireTitle(t, srv, heldSibling, "Sibling")
	ly, err := srv.deps.Manifest.GetLyrics(context.Background(), heldTarget)
	if err != nil || ly == nil {
		t.Fatalf("the target's lyrics after the first scan: %+v, %v", ly, err)
	}
	return srv, root
}

// changeTheAlbum retags both tracks, so that their sizes differ from their
// rows', and adds a third.
func changeTheAlbum(t *testing.T, root string) {
	t.Helper()
	writeTaggedFLAC(t, root, heldTarget, songTags("Target, retagged", "Band", "1"))
	writeTaggedFLAC(t, root, heldSibling, songTags("Sibling, retagged", "Band", "2"))
	writeTaggedFLAC(t, root, heldNew, songTags("New", "Band", "3"))
}

// TestATrackTrashedDuringAFullScanStaysDeleted: a scan has read the target's
// changed file when the owner deletes it. The scan stored the row it had read,
// so the track came back to every device and stayed until later scans had
// missed its file often enough. The two files read beside it are stored.
func TestATrackTrashedDuringAFullScanStaysDeleted(t *testing.T) {
	srv, root := newScannedAlbum(t)
	changeTheAlbum(t, root)
	u := holdScan(t, srv, holdTheReadOf(srv, heldTarget), srv.deps.Scanner.Scan)
	if n := srv.deps.Scanner.ScanProgress(); n != 0 {
		t.Fatalf("the held scan has written %d tracks: the three are not one batch", n)
	}
	u.trash(t, heldTarget)
	if n := u.finish(t); n != 2 {
		t.Errorf("the scan counts %d tracks written, want 2", n)
	}
	if n := srv.deps.Scanner.ScanProgress(); n != 2 {
		t.Errorf("the scan's progress is %d, want 2", n)
	}
	requireTitle(t, srv, heldSibling, "Sibling, retagged")
	requireTitle(t, srv, heldNew, "New")
	u.requireDeleted(t, "once the scan ended", heldTarget, heldSibling, heldNew)
	u.runTheRescan(t)
	u.requireDeleted(t, "after the rescan", heldTarget, heldSibling, heldNew)
}

// TestAScanWhoseEveryRowWasTrashedAnnouncesNothing: the one changed file is
// the one deleted, so the scan's batch writes nothing, and no device is told
// that the library changed.
func TestAScanWhoseEveryRowWasTrashedAnnouncesNothing(t *testing.T) {
	srv, root := newScannedAlbum(t)
	writeTaggedFLAC(t, root, heldTarget, songTags("Target, retagged", "Band", "1"))
	u := holdScan(t, srv, holdTheReadOf(srv, heldTarget), srv.deps.Scanner.Scan)
	u.trash(t, heldTarget)
	if n := u.finish(t); n != 0 {
		t.Errorf("the scan counts %d tracks written, want 0", n)
	}
	u.requireNothingAnnounced(t)
	u.requireDeleted(t, "once the scan ended", heldTarget)
}

// TestATrackTrashedDuringAScanIsNoEvidenceOfARename: a scan takes a row whose
// path differs only in case from one it wrote for the old name of a renamed
// file, and deletes it at once. A row it could not write is no such evidence:
// the other spelling's row is counted missing, as any row without a file is.
func TestATrackTrashedDuringAScanIsNoEvidenceOfARename(t *testing.T) {
	srv, root := newScannedAlbum(t)
	// After the first scan, which would have taken it for the old name.
	if err := srv.deps.Manifest.UpsertTrack(context.Background(), &manifest.Track{
		Path: heldRespelt, Size: 1, ModTime: time.Unix(1, 0), Title: "Respelt",
	}); err != nil {
		t.Fatal(err)
	}
	writeTaggedFLAC(t, root, heldTarget, songTags("Target, retagged", "Band", "1"))
	u := holdScan(t, srv, holdTheReadOf(srv, heldTarget), srv.deps.Scanner.Scan)
	u.trash(t, heldTarget)
	u.finish(t)
	requireTitle(t, srv, heldRespelt, "Respelt")
	if n := readInt(t, srv, `SELECT COUNT(*) FROM tracks WHERE path = ? AND missing_count = 1`, heldRespelt); n != 1 {
		t.Error("the other spelling's row is not there with one miss counted")
	}
}

// TestATrackTrashedDuringASubtreeScanStaysDeleted is the full scan's test for
// a scan of the album's folder, and for one of the audio file itself, whose
// row is the scope's own and lies under no folder of it.
func TestATrackTrashedDuringASubtreeScanStaysDeleted(t *testing.T) {
	for _, tc := range []struct {
		name, scope string
		changed     []string // what the scan writes, sorted
	}{
		{"the album's folder", heldAlbum, []string{heldSibling, heldNew}},
		{"the audio file", heldTarget, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, root := newScannedAlbum(t)
			changeTheAlbum(t, root)
			scope := filepath.Join(root, filepath.FromSlash(tc.scope))
			u := holdScan(t, srv, holdTheReadOf(srv, heldTarget), func(ctx context.Context) (int, error) {
				return srv.deps.Scanner.ScanSubtree(ctx, scope)
			})
			u.trash(t, heldTarget)
			if n := u.finish(t); n != len(tc.changed) {
				t.Errorf("the scan counts %d tracks written, want %d", n, len(tc.changed))
			}
			if len(tc.changed) > 0 {
				requireTitle(t, srv, heldSibling, "Sibling, retagged")
				requireTitle(t, srv, heldNew, "New")
			} else {
				u.requireNothingAnnounced(t)
			}
			u.requireDeleted(t, "once the scan ended", heldTarget, tc.changed...)
			u.runTheRescan(t)
			// The rescan is of the album's folder, and reads what is new there.
			requireTitle(t, srv, heldSibling, "Sibling, retagged")
			requireTitle(t, srv, heldNew, "New")
			u.requireDeleted(t, "after the rescan", heldTarget, heldSibling, heldNew)
		})
	}
}

// TestATrackTrashedBeforeItsHeldRewriteStaysDeleted: after an update of the
// extractor a scan reads every file again, holds a reading that differs from
// its row until the walk is over, and then writes the row whole. The delete
// comes between that scan's look at the stored rows and its write.
func TestATrackTrashedBeforeItsHeldRewriteStaysDeleted(t *testing.T) {
	srv, root := newSpellingServer(t)
	srv.deps.Scanner.SetDeleteThreshold(3)
	album := []string{heldTarget, heldSibling, heldNew}
	for i, title := range []string{"Target", "Sibling", "New"} {
		writeTaggedFLAC(t, root, album[i], songTags(title, "New Reading", strconv.Itoa(i+1)))
	}
	scanLibrary(t, srv)
	// What an older extractor read of the same files.
	if _, err := libraryDB(t, srv).Exec(`UPDATE tracks
		SET tags_json = json_set(tags_json, '$.albumArtist', 'Old Reading'), extractor_version = ?, enriched_at = 1`,
		manifest.ExtractorVersion-1); err != nil {
		t.Fatal(err)
	}
	at := newHeldStep()
	srv.deps.Scanner.SetBeforeHeldWriteForTests(at.hold)
	u := holdScan(t, srv, at, srv.deps.Scanner.Scan)
	u.trash(t, heldTarget)
	if n := u.finish(t); n != 2 {
		t.Errorf("the scan counts %d tracks written, want 2", n)
	}
	for _, rel := range []string{heldSibling, heldNew} {
		row, err := srv.deps.Manifest.GetTrack(context.Background(), rel)
		if err != nil {
			t.Fatal(err)
		}
		if row == nil {
			t.Errorf("%s has no row after the scan", rel)
		} else if row.AlbumArtist != "New Reading" {
			t.Errorf("%s: album artist %q after the scan, want %q", rel, row.AlbumArtist, "New Reading")
		}
	}
	u.requireDeleted(t, "once the scan ended", heldTarget, heldSibling, heldNew)
	u.runTheRescan(t)
	u.requireDeleted(t, "after the rescan", heldTarget, heldSibling, heldNew)
}

// setDupeFilter gives the scanner the duplicates filter mode.
func setDupeFilter(srv *Server, mode dupes.FilterMode) {
	srv.deps.Scanner.SetDupePolicy(func() dupes.Policy { return dupes.Policy{Mode: mode} })
}

// newScannedPair is a bridge whose library holds two copies of one track, of
// which the larger is served, and a track with no copy.
func newScannedPair(t *testing.T) (*Server, string) {
	t.Helper()
	srv, root := newSpellingServer(t)
	srv.deps.Scanner.SetDeleteThreshold(3)
	setDupeFilter(srv, dupes.FilterHighestQuality)
	writeTaggedFLAC(t, root, dupeLoser, songTags("Song", "Band", "1"))
	larger := songTags("Song", "Band", "1")
	larger["COMMENT"] = strings.Repeat("a longer comment ", 24)
	writeTaggedFLAC(t, root, dupeWinner, larger)
	other := songTags("Other", "Band", "2")
	other["COMMENT"] = larger["COMMENT"]
	writeTaggedFLAC(t, root, dupeSolo, other)
	scanLibrary(t, srv)
	wantServed(t, srv, "after the first scan", dupeWinner, dupeSolo)
	return srv, root
}

// TestACopyTrashedBeforeItsStampIsClearedStaysDeleted: the smaller copy is
// retagged and is no copy any more, so a scan's election clears the stamp of
// the one served. The owner deletes that one before the clear is written. The
// clear changed no row and still took the path's entry out of the deletion
// journal, so a phone that had not synced meanwhile never heard of the
// deletion.
func TestACopyTrashedBeforeItsStampIsClearedStaysDeleted(t *testing.T) {
	srv, root := newScannedPair(t)
	writeTaggedFLAC(t, root, dupeLoser, songTags("Another Song", "Band", "1"))
	// A stamp that clears, and neither serves a hidden row nor hides one.
	pending := manifest.DupeStamp{Path: dupeWinner}
	at := holdTheStamping(srv, func(st manifest.DupeStamp) bool { return st == pending })
	u := holdScan(t, srv, at, srv.deps.Scanner.Scan)
	u.trash(t, dupeWinner)
	u.finish(t)
	u.requireDeleted(t, "once the stamps were written", dupeWinner, dupeLoser)
	if n := journalled(t, srv, dupeWinner); n != 1 {
		t.Errorf("the deletion journal holds %d entries for the deleted copy, want 1", n)
	}
	u.runTheRescan(t)
	scanLibrary(t, srv) // the next election
	u.requireDeleted(t, "after the next election", dupeWinner, dupeLoser)
	wantServed(t, srv, "after the next election", dupeLoser, dupeSolo)
}

// TestASuppressionOfATrashedCopyAnnouncesNothing: the election hides a new
// copy that the owner deletes before its stamp is written. The stamp changes
// no row and journals nothing, so no device is told that the library changed.
func TestASuppressionOfATrashedCopyAnnouncesNothing(t *testing.T) {
	srv, root := newScannedPair(t)
	writeTaggedFLAC(t, root, dupeTwin, songTags("Other", "Band", "2"))
	at := holdTheStamping(srv, func(st manifest.DupeStamp) bool {
		return st.Path == dupeTwin && st.Suppressed && st.JournalDelete
	})
	u := holdScan(t, srv, at, srv.deps.Scanner.Scan)
	u.trash(t, dupeTwin)
	u.finish(t)
	u.requireNothingAnnounced(t)
	u.requireDeleted(t, "once the stamps were written", dupeTwin)
}

// TestARestoredTrackIsServedAndItsDeletionForgotten: a track deleted and put
// back has no row when the restore's scan starts, so it is new to that scan,
// which writes it as it writes any new file. Its entry leaves the deletion
// journal, and a phone that has dropped the track is sent it again.
func TestARestoredTrackIsServedAndItsDeletionForgotten(t *testing.T) {
	srv, _ := newScannedAlbum(t)
	trashPaths(t, srv, heldTarget)
	wantRows(t, srv, "after the delete", heldSibling)
	if n := journalled(t, srv, heldTarget); n != 1 {
		t.Fatalf("the deletion journal holds %d entries for the deleted track, want 1", n)
	}
	cursor := libraryCursor(t, srv)

	restoreTheOneEntry(t, srv)

	requireTitle(t, srv, heldTarget, "Target")
	requireDelta(t, srv, "after the restore", cursor, nil, []string{heldTarget})
	if n := journalled(t, srv, heldTarget); n != 0 {
		t.Errorf("the deletion journal still holds %d entries for the restored track", n)
	}
}

// TestACopyServedAgainIsSentAndItsDeletionForgotten: the duplicates filter
// hides a copy from every device, and later shows it again. Hidden, the copy
// keeps its row and a phone is sent its deletion. Shown again, its row is newer
// than anything that phone has seen, so it is sent the copy, and the deletion
// has left the journal.
func TestACopyServedAgainIsSentAndItsDeletionForgotten(t *testing.T) {
	srv, _ := newScannedPair(t)
	filter := func(mode dupes.FilterMode) {
		t.Helper()
		setDupeFilter(srv, mode)
		if _, err := srv.deps.Scanner.RestampDuplicates(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	filter(dupes.FilterOff)
	wantServed(t, srv, "with the filter off", dupeLoser, dupeWinner, dupeSolo)

	cursor := libraryCursor(t, srv)
	filter(dupes.FilterHighestQuality)
	requireDelta(t, srv, "with the copy hidden", cursor, []string{dupeLoser}, nil)
	wantRows(t, srv, "with the copy hidden", dupeLoser, dupeWinner, dupeSolo)
	if n := readInt(t, srv, `SELECT dupe_suppressed FROM tracks WHERE path = ?`, dupeLoser); n != 1 {
		t.Errorf("the hidden copy's row is marked %d, want 1", n)
	}

	cursor = libraryCursor(t, srv)
	filter(dupes.FilterOff)
	requireDelta(t, srv, "with the copy served again", cursor, nil, []string{dupeLoser})
	if at := readInt(t, srv, `SELECT indexed_at FROM tracks WHERE path = ?`, dupeLoser); at <= cursor.UnixNano() {
		t.Errorf("the copy's row is stamped %d, which is not past the phone's %d", at, cursor.UnixNano())
	}
	if n := journalled(t, srv, dupeLoser); n != 0 {
		t.Errorf("the deletion journal still holds %d entries for the copy served again", n)
	}
}
