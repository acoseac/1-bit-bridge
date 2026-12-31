package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/transcode"
)

// folderQueries stands between a server's folder browser and the library's
// index. It counts the queries, and a test's hook may hold one or fail it.
type folderQueries struct {
	folderLibrary
	asked   atomic.Int64
	hook    atomic.Pointer[func(query string, done bool) error]
	readers sync.WaitGroup // what aside started
}

// countFolderQueries puts a folderQueries into srv. The test's cleanup joins the
// readers that aside starts; what holdQuery holds is let go before that, since
// it is registered later.
func countFolderQueries(t *testing.T, srv *Server) *folderQueries {
	t.Helper()
	q := &folderQueries{folderLibrary: srv.deps.Manifest}
	srv.folders.library = q
	t.Cleanup(func() {
		gone := make(chan struct{})
		go func() { q.readers.Wait(); close(gone) }()
		await(t, gone, "every reader was answered")
	})
	return q
}

// onQuery has hook called around every query from here on: as it begins (done
// false) and once the index has answered (done true). An error of the hook's
// stands in for the query's.
func (q *folderQueries) onQuery(hook func(query string, done bool) error) { q.hook.Store(&hook) }

// failQuery fails every query of that name until the hook is taken out.
func (q *folderQueries) failQuery(name string) {
	q.onQuery(func(query string, _ bool) error {
		if query == name {
			return errors.New("disk I/O error")
		}
		return nil
	})
}

// holdQuery parks the first query of that name, as it begins or once it has been
// answered, until release.
func (q *folderQueries) holdQuery(t *testing.T, name string, done bool) (reached <-chan struct{}, release func()) {
	t.Helper()
	at, let := make(chan struct{}), make(chan struct{})
	var taken atomic.Bool
	q.onQuery(func(query string, answered bool) error {
		if query == name && answered == done && taken.CompareAndSwap(false, true) {
			close(at)
			<-let
		}
		return nil
	})
	release = sync.OnceFunc(func() { close(let) })
	t.Cleanup(release)
	return at, release
}

// askIndex puts one query to the index, counted and between the hook's two calls.
func askIndex[T any](q *folderQueries, query string, ask func() (T, error)) (T, error) {
	q.asked.Add(1)
	hook := func(string, bool) error { return nil }
	if set := q.hook.Load(); set != nil {
		hook = *set
	}
	if err := hook(query, false); err != nil {
		return *new(T), err
	}
	v, err := ask()
	if err == nil {
		err = hook(query, true)
	}
	return v, err
}

func (q *folderQueries) ListChildFoldersPage(ctx context.Context, parent, after string, limit int) ([]manifest.ChildFolderRollup, error) {
	return askIndex(q, "browse-folders", func() ([]manifest.ChildFolderRollup, error) {
		return q.folderLibrary.ListChildFoldersPage(ctx, parent, after, limit)
	})
}

func (q *folderQueries) ListChildTracksPage(ctx context.Context, parent, after string, limit int) ([]manifest.ChildTrack, error) {
	return askIndex(q, "browse-tracks", func() ([]manifest.ChildTrack, error) {
		return q.folderLibrary.ListChildTracksPage(ctx, parent, after, limit)
	})
}

func (q *folderQueries) CountChildFolders(ctx context.Context, parent string) (int, error) {
	return askIndex(q, "count-folders", func() (int, error) { return q.folderLibrary.CountChildFolders(ctx, parent) })
}

func (q *folderQueries) CountChildTracks(ctx context.Context, parent string) (int, error) {
	return askIndex(q, "count-tracks", func() (int, error) { return q.folderLibrary.CountChildTracks(ctx, parent) })
}

func (q *folderQueries) RollupByPrefix(ctx context.Context, prefix string) (manifest.FolderRollup, error) {
	return askIndex(q, "browse-rollup", func() (manifest.FolderRollup, error) { return q.folderLibrary.RollupByPrefix(ctx, prefix) })
}

func (q *folderQueries) EligibleCountsForFolders(ctx context.Context, paths []string, rate, bits int, opts manifest.EligibilityOpts) (map[string]manifest.EligibleCounts, error) {
	return askIndex(q, "eligible", func() (map[string]manifest.EligibleCounts, error) {
		return q.folderLibrary.EligibleCountsForFolders(ctx, paths, rate, bits, opts)
	})
}

func (q *folderQueries) EligibleRollupByPrefix(ctx context.Context, prefix string, rate, bits int, opts manifest.EligibilityOpts) (manifest.EligibleCounts, error) {
	return askIndex(q, "eligible-rollup", func() (manifest.EligibleCounts, error) {
		return q.folderLibrary.EligibleRollupByPrefix(ctx, prefix, rate, bits, opts)
	})
}

// firstPageQueries is what one computation of a first page with folders in it
// asks the index: each of the queries above once, eligible-rollup last.
const firstPageQueries = 7

// askFolders asks srv's folder browser on the calling goroutine.
func askFolders(ctx context.Context, srv *Server, query string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	srv.apiLibraryBrowse(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/library/browse"+query, nil))
	return rec
}

// folderBody is the body of the 200 srv answers query with.
func folderBody(t *testing.T, srv *Server, query string) string {
	t.Helper()
	rec := askFolders(t.Context(), srv, query)
	if rec.Code != http.StatusOK {
		t.Fatalf("browse%s: %d: %s", query, rec.Code, rec.Body)
	}
	return rec.Body.String()
}

// aside asks on a goroutine of its own, as another reader would.
func (q *folderQueries) aside(ctx context.Context, srv *Server, query string) <-chan *httptest.ResponseRecorder {
	answer := make(chan *httptest.ResponseRecorder, 1)
	q.readers.Go(func() { answer <- askFolders(ctx, srv, query) })
	return answer
}

// asideBody is folderBody for a reader that aside started.
func asideBody(t *testing.T, answer <-chan *httptest.ResponseRecorder, who string) string {
	t.Helper()
	select {
	case rec := <-answer:
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d: %s", who, rec.Code, rec.Body)
		}
		return rec.Body.String()
	case <-time.After(endpointsWaitBound):
		t.Fatalf("%s had no answer within %v", who, endpointsWaitBound)
		return ""
	}
}

// apart is a console over srv's library and settings that has kept nothing, so
// what it answers is computed now.
func apart(srv *Server) *Server { return &Server{deps: srv.deps} }

func keptFolders(srv *Server) int {
	srv.folders.mu.Lock()
	defer srv.folders.mu.Unlock()
	return len(srv.folders.kept)
}

// ageFolderAnswers makes every kept answer older than folderKeepFor.
func ageFolderAnswers(srv *Server) {
	srv.folders.mu.Lock()
	defer srv.folders.mu.Unlock()
	for _, k := range srv.folders.kept {
		k.at = k.at.Add(-folderKeepFor - time.Second)
	}
}

// forgetACopySilently takes a copy's row out as another process would, on a
// connection of its own: nothing this process can see has changed.
func forgetACopySilently(t *testing.T, srv *Server) {
	t.Helper()
	res, err := libraryDB(t, srv).ExecContext(t.Context(), `DELETE FROM track_variants WHERE source_path = 'MusicA/Album1/01.flac'`)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := res.RowsAffected(); n != 1 || err != nil {
		t.Fatalf("the copy's row: %d gone, %v", n, err)
	}
}

// TestAKeptFolderAnswerIsTheComputedOneByteForByte: a second visit asks the index
// nothing and gets what the first one got, status, headers and body, over a real
// connection. And what the first one got is what writeJSON sends for it, as
// before answers were kept.
func TestAKeptFolderAnswerIsTheComputedOneByteForByte(t *testing.T) {
	srv, _, _ := newTestServer(t)
	q := countFolderQueries(t, srv)
	web := httptest.NewServer(srv.Handler())
	t.Cleanup(web.Close)

	type reply struct {
		Status   string
		Header   http.Header
		Length   int64
		Transfer []string
		Body     string
	}
	visit := func(t *testing.T, query string) (reply, int64) {
		t.Helper()
		asked := q.asked.Load()
		resp, err := web.Client().Get(web.URL + "/api/library/browse" + query)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		resp.Header.Del("Date")
		return reply{resp.Status, resp.Header, resp.ContentLength, resp.TransferEncoding, string(body)}, q.asked.Load() - asked
	}
	twice := func(name, query string, inParts bool) {
		t.Run(name, func(t *testing.T) {
			first, cost := visit(t, query)
			if first.Status != "200 OK" || cost == 0 || (first.Length < 0) != inParts {
				t.Fatalf("premise: the first visit cost %d queries and got %+v", cost, first)
			}
			second, cost := visit(t, query)
			if cost != 0 {
				t.Errorf("the second visit cost %d queries, want none", cost)
			}
			if !reflect.DeepEqual(second, first) {
				t.Errorf("the second visit got\n%+v\nand the first\n%+v", second, first)
			}
			var said browseResponse
			if err := json.Unmarshal([]byte(first.Body), &said); err != nil {
				t.Fatal(err)
			}
			want := httptest.NewRecorder()
			writeJSON(want, http.StatusOK, said)
			if first.Body != want.Body.String() {
				t.Errorf("the body is\n%s\nand writeJSON's\n%s", first.Body, want.Body)
			}
			for name := range want.Header() {
				if got := first.Header.Values(name); !reflect.DeepEqual(got, want.Header().Values(name)) {
					t.Errorf("%s: %q, and writeJSON's %q", name, got, want.Header().Values(name))
				}
			}
		})
	}

	twice("an empty library", "?path=", false)
	browseTestSeed(t, srv)
	songs := []*manifest.Track{fixtureTrack("MusicA/00.flac", "Loose", "Album", 44100, 16)}
	for n := range 40 {
		songs = append(songs, fixtureTrack(fmt.Sprintf("MusicC/%02d.flac", n), "Song", "Album", 44100, 16))
	}
	if err := srv.deps.Manifest.UpsertTrackBatch(t.Context(), songs); err != nil {
		t.Fatal(err)
	}
	twice("the root", "?path=", false)
	twice("a folder with folders and songs", "?path=MusicA", false)
	twice("its next page of folders", "?path=MusicA&limit=1&afterFolder=MusicA%2FAlbum1", false)
	twice("a folder nobody has", "?path=Nowhere", false)
	twice("forty songs, which net/http sends in parts", "?path=MusicC", true)
}

// TestEveryWriteShowsInTheVeryNextFolderAnswer goes through the kinds of write
// that change an answer, and what beside the library changes one: the answer
// right after each is the one computed apart.
func TestEveryWriteShowsInTheVeryNextFolderAnswer(t *testing.T) {
	srv, _, _ := newTestServer(t)
	var dsdCopies, alacDecoder atomic.Bool
	alacDecoder.Store(true)
	srv.deps.DSDRenderCaps = func() (bool, bool) { return dsdCopies.Load(), false }
	srv.deps.SoxCanDecode = func() func(string) bool {
		return func(p string) bool { return path.Ext(p) != ".m4a" || alacDecoder.Load() }
	}
	browseTestSeed(t, srv)
	ctx, st := t.Context(), srv.deps.Manifest
	song := func(p string, rate float64) *manifest.Track { return fixtureTrack(p, "Song", "Album", rate, 24) }
	alac, dsd := song("MusicD/01.m4a", 96000), song("MusicD/02.dsf", 2822400)
	yes, one := true, 1
	alac.Codec = "ALAC"
	dsd.Codec, dsd.IsDSD, dsd.BitsPerSample = "DSF", &yes, &one
	// The upstream song is in without its route, as an ingest leaves it between
	// its two commits.
	seedTracks(t, st, alac, dsd, song("Upstream/01.flac", 96000))
	if err := st.SetUpscaleTarget(ctx, 192000, 24); err != nil {
		t.Fatal(err)
	}
	q := countFolderQueries(t, srv)
	heart := func(p string, on bool) func() error {
		return func() error {
			_, err := st.SetFavorite(ctx, manifest.ConsoleDeviceToken, manifest.FavoriteChange{Track: &manifest.FavoriteTrackRow{Path: p}, Favorite: on})
			return err
		}
	}

	const copied, copyID = "MusicB/Album3/01.flac", "upscaled-v2-192000-24"
	for _, step := range []struct {
		name, query string
		write       func() error
	}{
		{"a new song", "?path=MusicA%2FAlbum1", func() error {
			return st.UpsertTrack(ctx, song("MusicA/Album1/03.flac", 48000))
		}},
		{"a song whose sample rate changed", "?path=MusicA%2FAlbum1", func() error {
			return st.UpsertTrack(ctx, song("MusicA/Album1/03.flac", 96000))
		}},
		{"a song gone", "?path=MusicA%2FAlbum1", func() error {
			return st.DeleteTracksBatch(ctx, []string{"MusicA/Album1/03.flac"})
		}},
		{"a new folder with nothing in it", "?path=MusicA", func() error {
			return st.UpsertFolder(ctx, &manifest.Folder{Path: "MusicA/Empty"})
		}},
		{"an empty folder gone", "?path=MusicA", func() error {
			return st.DeleteFolder(ctx, "MusicA/Empty")
		}},
		{"an upstream song's route", "?path=", func() error {
			return st.UpsertUPnPRoutingBatch(ctx, []*manifest.UPnPRouting{{
				SourcePath: "Upstream/01.flac", ServerUDN: "uuid:server", ObjectID: "1", ParentObjectID: "0",
				ResURL: "http://192.0.2.1/1.flac", ProtocolInfo: "http-get:*:audio/flac:*", LastSeenAt: time.Unix(1, 0),
			}})
		}},
		{"a finished copy", "?path=MusicB", func() error {
			return st.UpsertVariant(ctx, manifest.VariantRow{
				SourcePath: copied, VariantID: copyID, SidecarPath: "/tmp/c.flac", Format: "flac",
				SampleRate: 192000, BitsPerSample: 24, SizeBytes: 2000, SourceMTimeNS: 1, SourceSize: 700, SoxSettings: "{}", CreatedAt: 1,
			})
		}},
		{"a copy its song has left behind", "?path=MusicB", func() error {
			changed := song(copied, 48000)
			changed.ModTime, changed.Size = time.Unix(0, 2), 701
			return st.UpsertTrack(ctx, changed)
		}},
		{"a deleted copy", "?path=MusicB", func() error { return st.DeleteVariant(ctx, copied, copyID) }},
		{"another upscale target", "?path=MusicD", func() error { return st.SetUpscaleTarget(ctx, 96000, 24) }},
		{"copies of DSD switched on", "?path=MusicD", func() error { dsdCopies.Store(true); return nil }},
		{"the ALAC decoder gone", "?path=MusicD", func() error { alacDecoder.Store(false); return nil }},
		{"the ALAC decoder back", "?path=MusicD", func() error { alacDecoder.Store(true); return nil }},
		{"a song made a favorite", "?path=MusicA%2FAlbum1", heart("MusicA/Album1/01.flac", true)},
		{"a favorite no more", "?path=MusicA%2FAlbum1", heart("MusicA/Album1/01.flac", false)},
	} {
		t.Run(step.name, func(t *testing.T) {
			// Nothing is left of the step before, whose failure would else be this one's.
			srv.folders.kept = nil
			before := folderBody(t, srv, step.query)
			asked := q.asked.Load()
			if again := folderBody(t, srv, step.query); again != before || q.asked.Load() != asked {
				t.Fatalf("premise: the answer before the write is kept: a second one cost %d queries", q.asked.Load()-asked)
			}
			if err := step.write(); err != nil {
				t.Fatal(err)
			}
			want := folderBody(t, apart(srv), step.query)
			if want == before {
				t.Fatalf("premise: the write changes the answer: still\n%s", want)
			}
			if got := folderBody(t, srv, step.query); got != want {
				t.Errorf("the answer after the write is\n%s\nand computed apart\n%s", got, want)
			}
		})
	}
}

// TestAHeartCostsNoPageOfFoldersItsAnswer: a page with no song of its own says
// nothing of favorites, so a heart leaves its kept answer be. On a large library
// that is the page people wait for.
func TestAHeartCostsNoPageOfFoldersItsAnswer(t *testing.T) {
	srv, _, _ := newTestServer(t)
	browseTestSeed(t, srv)
	q := countFolderQueries(t, srv)
	before := folderBody(t, srv, "?path=MusicA")
	if _, err := srv.deps.Manifest.SetFavorite(t.Context(), manifest.ConsoleDeviceToken,
		manifest.FavoriteChange{Track: &manifest.FavoriteTrackRow{Path: "MusicA/Album1/01.flac"}, Favorite: true}); err != nil {
		t.Fatal(err)
	}
	asked := q.asked.Load()
	if got := folderBody(t, srv, "?path=MusicA"); got != before || q.asked.Load() != asked {
		t.Errorf("after a heart the page of folders cost %d queries and is\n%s\nbefore it was\n%s", q.asked.Load()-asked, got, before)
	}
}

// TestAFolderAnswerOvertakenByAWriteIsNotKept: a write that lands once the index
// has been read, before the answer is kept, leaves an answer out of date from its
// first moment. Its reader gets it, as every reader of a changing library does,
// and nothing of it stays behind.
func TestAFolderAnswerOvertakenByAWriteIsNotKept(t *testing.T) {
	srv, _, _ := newTestServer(t)
	browseTestSeed(t, srv)
	q := countFolderQueries(t, srv)
	write := sync.OnceValue(func() error {
		return srv.deps.Manifest.UpsertTrack(context.Background(), fixtureTrack("MusicA/Album1/09.flac", "New", "Album", 44100, 16))
	})
	q.onQuery(func(query string, done bool) error {
		if query == "eligible-rollup" && done {
			return write()
		}
		return nil
	})
	before := folderBody(t, apart(srv), "?path=MusicA")
	if got := folderBody(t, srv, "?path=MusicA"); got != before {
		t.Fatalf("premise: the write lands behind the computation: it answered\n%s\nand before the write\n%s", got, before)
	}
	if n := keptFolders(srv); n != 0 {
		t.Errorf("%d answers kept, want none: a write has overtaken the only one", n)
	}
	want := folderBody(t, apart(srv), "?path=MusicA")
	if want == before {
		t.Fatal("premise: the write changes the answer")
	}
	if got := folderBody(t, srv, "?path=MusicA"); got != want {
		t.Errorf("the next answer is\n%s\nand computed apart\n%s", got, want)
	}
}

// TestARequestAfterAWriteDoesNotJoinTheComputationBeforeIt holds a computation
// just before its end and writes: whoever asks now gets the library as it is, at
// once, while the first reader still waits.
func TestARequestAfterAWriteDoesNotJoinTheComputationBeforeIt(t *testing.T) {
	srv, _, _ := newTestServer(t)
	browseTestSeed(t, srv)
	q := countFolderQueries(t, srv)
	reached, release := q.holdQuery(t, "eligible-rollup", true)
	before := folderBody(t, apart(srv), "?path=MusicA")
	first := q.aside(t.Context(), srv, "?path=MusicA")
	await(t, reached, "the first computation came to its last query")

	seedTracks(t, srv.deps.Manifest, fixtureTrack("MusicA/Album1/09.flac", "New", "Album", 44100, 16))
	want := folderBody(t, apart(srv), "?path=MusicA")
	if want == before {
		t.Fatal("premise: the write changes the answer")
	}
	if got := asideBody(t, q.aside(t.Context(), srv, "?path=MusicA"), "the reader who asked after the write"); got != want {
		t.Errorf("the reader who asked after the write got\n%s\nand computed apart it is\n%s", got, want)
	}
	release()
	asideBody(t, first, "the reader who asked before the write")
	if got := folderBody(t, srv, "?path=MusicA"); got != want {
		t.Errorf("once the first computation had ended the answer was\n%s\nand computed apart\n%s", got, want)
	}
}

// TestAFolderAnswerWithAFailedPartIsNotKept: an answer that had to do without a
// count, or one whose facts could not be read, goes to who asked for it, as it
// always did, and to nobody else.
func TestAFolderAnswerWithAFailedPartIsNotKept(t *testing.T) {
	for _, c := range []struct {
		name string
		// query fails, or broken is done to the library and undone by mended.
		query, broken, mended string
		args                  []any
		lacks                 func(browseResponse) bool
	}{
		{name: "the counts of its folders", query: "eligible", lacks: func(r browseResponse) bool {
			return r.Folders[0].UpscaleEligibleCount == nil && r.Folders[0].OptimizeEligibleCount == nil && r.SubtreeUpscaleEligible != nil
		}},
		{name: "the counts of all below it", query: "eligible-rollup", lacks: func(r browseResponse) bool {
			return r.SubtreeUpscaleEligible == nil && r.SubtreeOptimizeEligible == nil && r.Folders[0].UpscaleEligibleCount != nil
		}},
		{
			name:   "the upscale target",
			broken: `UPDATE scan_state SET v = 'x' || v WHERE k = ?`,
			mended: `UPDATE scan_state SET v = substr(v, 2) WHERE k = ?`,
			args:   []any{manifest.UpscaleTargetRateKey},
			// Album1's second song has no copy: nothing says it could have one.
			lacks: func(r browseResponse) bool { return *r.Folders[0].UpscaleEligibleCount == 1 },
		},
		{
			name:   "the library's watermark",
			broken: `ALTER TABLE manifest_deletions RENAME TO elsewhere`,
			mended: `ALTER TABLE elsewhere RENAME TO manifest_deletions`,
			lacks:  func(r browseResponse) bool { return *r.Folders[0].UpscaleEligibleCount == 2 },
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, _, _ := newTestServer(t)
			browseTestSeed(t, srv)
			if err := srv.deps.Manifest.SetUpscaleTarget(t.Context(), 192000, 24); err != nil {
				t.Fatal(err)
			}
			q := countFolderQueries(t, srv)
			db := libraryDB(t, srv)
			change := func(statement string) {
				t.Helper()
				if statement == "" {
					return
				}
				if _, err := db.ExecContext(t.Context(), statement, c.args...); err != nil {
					t.Fatal(err)
				}
			}

			q.failQuery(c.query)
			change(c.broken)
			for visit := range 2 {
				asked := q.asked.Load()
				var said browseResponse
				if err := json.Unmarshal([]byte(folderBody(t, srv, "?path=MusicA")), &said); err != nil {
					t.Fatal(err)
				}
				if !c.lacks(said) {
					t.Errorf("visit %d without %s got %+v", visit+1, c.name, said)
				}
				if q.asked.Load() == asked {
					t.Errorf("visit %d got the answer kept from the one before it", visit+1)
				}
			}
			if n := keptFolders(srv); n != 0 {
				t.Errorf("%d answers kept, want none: the only one lacks %s", n, c.name)
			}

			q.hook.Store(nil)
			change(c.mended)
			want := folderBody(t, apart(srv), "?path=MusicA")
			if got := folderBody(t, srv, "?path=MusicA"); got != want {
				t.Errorf("once mended the answer is\n%s\nand computed apart\n%s", got, want)
			}
			asked := q.asked.Load()
			if folderBody(t, srv, "?path=MusicA"); q.asked.Load() != asked {
				t.Error("a whole answer is not kept")
			}
		})
	}
}

// TestAFailedFolderQueryKeepsItsStatusCodeAndText: a query the answer cannot do
// without answers as it did before answers were kept, and so does the next
// visit's until it goes through.
func TestAFailedFolderQueryKeepsItsStatusCodeAndText(t *testing.T) {
	srv, _, _ := newTestServer(t)
	browseTestSeed(t, srv)
	q := countFolderQueries(t, srv)
	for _, code := range []string{"browse-folders", "browse-tracks", "count-folders", "count-tracks", "browse-rollup"} {
		q.failQuery(code)
		want := httptest.NewRecorder()
		writeError(want, http.StatusInternalServerError, code, "disk I/O error")
		for visit := range 2 {
			got := askFolders(t.Context(), srv, "?path=MusicA")
			if got.Code != want.Code || got.Body.String() != want.Body.String() || !reflect.DeepEqual(got.Header(), want.Header()) {
				t.Errorf("%s, visit %d: %d %v %s\nwant %d %v %s", code, visit+1,
					got.Code, got.Header(), got.Body, want.Code, want.Header(), want.Body)
			}
		}
	}
	q.hook.Store(nil)
	folderBody(t, srv, "?path=MusicA")
}

// TestTheSeventeenthFolderQuestionDropsTheOneAskedLongestAgo: sixteen answers are
// kept, and it is the asking that counts, not the computing.
func TestTheSeventeenthFolderQuestionDropsTheOneAskedLongestAgo(t *testing.T) {
	srv, _, _ := newTestServer(t)
	browseTestSeed(t, srv)
	q := countFolderQueries(t, srv)
	costs := func(question int) int64 {
		t.Helper()
		asked := q.asked.Load()
		folderBody(t, srv, fmt.Sprintf("?path=MusicA&limit=%d", question))
		return q.asked.Load() - asked
	}
	for n := 1; n <= 16; n++ {
		if costs(n) == 0 {
			t.Fatalf("premise: question %d is a new one", n)
		}
	}
	if n := costs(1); n != 0 {
		t.Fatalf("the first of sixteen questions cost %d queries when asked again, want none", n)
	}
	// So the second is now the one asked longest ago.
	if costs(17) == 0 {
		t.Fatal("premise: the seventeenth question is a new one")
	}
	if n := keptFolders(srv); n != 16 {
		t.Errorf("%d answers kept, want 16", n)
	}
	for _, n := range []int{1, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17} {
		if cost := costs(n); cost != 0 {
			t.Errorf("question %d was dropped: it cost %d queries", n, cost)
		}
	}
	if costs(2) == 0 {
		t.Error("the question asked longest ago is still kept")
	}
}

// oneLongSong answers every page of songs with one whose name has length bytes.
type oneLongSong struct {
	folderLibrary
	length int
}

func (l oneLongSong) ListChildTracksPage(context.Context, string, string, int) ([]manifest.ChildTrack, error) {
	return []manifest.ChildTrack{{Path: "Long/" + strings.Repeat("a", l.length)}}, nil
}

// TestAFolderAnswerOverTheSizeBoundIsNotKept asks for an answer that just fits
// into a megabyte and for one that just does not.
func TestAFolderAnswerOverTheSizeBoundIsNotKept(t *testing.T) {
	srv, _, _ := newTestServer(t)
	// limit tells the questions apart, in as many digits each time.
	size := func(length, limit int) int {
		t.Helper()
		srv.folders.library = oneLongSong{srv.deps.Manifest, length}
		return len(folderBody(t, srv, fmt.Sprintf("?path=Long&limit=%d", limit)))
	}
	const bound = 1 << 20
	// A byte of the name is two of the answer, which has the path as well.
	fits := 1 + (bound-size(1, 501))/2
	if n := size(fits, 502); n > bound || n < bound-1 || keptFolders(srv) != 2 {
		t.Errorf("an answer of %d bytes: %d kept, want 2", n, keptFolders(srv))
	}
	if n := size(fits+1, 503); n <= bound || n > bound+2 || keptFolders(srv) != 2 {
		t.Errorf("an answer of %d bytes: %d kept, want the 2 before it", n, keptFolders(srv))
	}
}

// TestEqualFolderQuestionsShareOneComputation: nine readers of one folder cost the
// index one computation, and the one it began for may leave without taking the
// others' answer along.
func TestEqualFolderQuestionsShareOneComputation(t *testing.T) {
	srv, _, _ := newTestServer(t)
	// Every request reads the settings as it reads the facts, and that is how the
	// test hears it come.
	var came atomic.Int64
	srv.deps.DSDRenderCaps = func() (bool, bool) { came.Add(1); return false, false }
	browseTestSeed(t, srv)
	want := folderBody(t, apart(srv), "?path=MusicA")
	q := countFolderQueries(t, srv)
	reached, release := q.holdQuery(t, "browse-folders", false)
	ctx, leave := context.WithCancel(t.Context())
	first := q.aside(ctx, srv, "?path=MusicA")
	await(t, reached, "the first reader's computation began")

	before := came.Load()
	var others []<-chan *httptest.ResponseRecorder
	for range 8 {
		others = append(others, q.aside(t.Context(), srv, "?path=MusicA"))
	}
	waitFor(t, func() bool { return came.Load() == before+8 })
	leave()
	release()
	for n, answer := range others {
		if got := asideBody(t, answer, fmt.Sprintf("reader %d", n+2)); got != want {
			t.Errorf("reader %d got\n%s\nand computed apart it is\n%s", n+2, got, want)
		}
	}
	<-first
	if n := q.asked.Load(); n != firstPageQueries {
		t.Errorf("nine readers cost %d queries, want one computation's %d", n, firstPageQueries)
	}
}

// TestAnOldFolderAnswerIsGivenOnceAndRefreshedOnce: another process has changed
// the library where no fact shows it. The first reader past the bound still gets
// the old answer, at once; those after it wait for the new one, which is computed
// once for them all.
func TestAnOldFolderAnswerIsGivenOnceAndRefreshedOnce(t *testing.T) {
	srv, _, _ := newTestServer(t)
	var came atomic.Int64
	srv.deps.DSDRenderCaps = func() (bool, bool) { came.Add(1); return false, false }
	browseTestSeed(t, srv)
	q := countFolderQueries(t, srv)
	old := folderBody(t, srv, "?path=MusicA")
	forgetACopySilently(t, srv)
	want := folderBody(t, apart(srv), "?path=MusicA")
	if want == old {
		t.Fatal("premise: the other process's write changes the answer")
	}
	if got := folderBody(t, srv, "?path=MusicA"); got != old {
		t.Fatalf("premise: no fact shows the other process's write: the answer is\n%s", got)
	}

	ageFolderAnswers(srv)
	asked := q.asked.Load()
	reached, release := q.holdQuery(t, "browse-folders", false)
	if got := asideBody(t, q.aside(t.Context(), srv, "?path=MusicA"), "the first reader past the bound"); got != old {
		t.Errorf("the first reader past the bound got\n%s\nwant the old answer\n%s", got, old)
	}
	await(t, reached, "a computation began behind the first reader")
	before := came.Load()
	var later []<-chan *httptest.ResponseRecorder
	for range 4 {
		later = append(later, q.aside(t.Context(), srv, "?path=MusicA"))
	}
	waitFor(t, func() bool { return came.Load() == before+4 })
	release()
	for n, answer := range later {
		if got := asideBody(t, answer, fmt.Sprintf("reader %d", n+2)); got != want {
			t.Errorf("reader %d got\n%s\nand computed apart it is\n%s", n+2, got, want)
		}
	}
	if got := folderBody(t, srv, "?path=MusicA"); got != want {
		t.Errorf("the answer after the refresh is\n%s\nand computed apart\n%s", got, want)
	}
	if n := q.asked.Load() - asked; n != firstPageQueries {
		t.Errorf("six readers past the bound cost %d queries, want one computation's %d", n, firstPageQueries)
	}
}

// TestAFailedRefreshDropsTheOldFolderAnswer: the reader after it waits for a new
// answer, so nobody gets the old one a second time.
func TestAFailedRefreshDropsTheOldFolderAnswer(t *testing.T) {
	srv, _, _ := newTestServer(t)
	browseTestSeed(t, srv)
	q := countFolderQueries(t, srv)
	old := folderBody(t, srv, "?path=MusicA")
	forgetACopySilently(t, srv)
	ageFolderAnswers(srv)

	lines := loggingtest.Record(t)
	q.failQuery("browse-tracks")
	if got := folderBody(t, srv, "?path=MusicA"); got != old {
		t.Errorf("the first reader past the bound got\n%s\nwant the old answer\n%s", got, old)
	}
	srv.folders.running.Wait()
	if n := len(lines.Lines("browse: an old answer was not computed again; the next reader waits for a new one")); n != 1 {
		t.Errorf("the failed refresh left %d lines, want one", n)
	}
	if n := keptFolders(srv); n != 0 {
		t.Errorf("%d answers kept after a refresh that failed, want none", n)
	}
	q.hook.Store(nil)
	if got, want := folderBody(t, srv, "?path=MusicA"), folderBody(t, apart(srv), "?path=MusicA"); got != want {
		t.Errorf("the next reader got\n%s\nand computed apart it is\n%s", got, want)
	}
}

// TestShutdownWaitsForTheFolderRefreshAndLetsNoneStart: the store closes once
// serve has returned, so by then no refresh may read it, and none may begin.
func TestShutdownWaitsForTheFolderRefreshAndLetsNoneStart(t *testing.T) {
	srv, returned, stop := startShutdownTestServer(t)
	browseTestSeed(t, srv)
	q := countFolderQueries(t, srv)
	folderBody(t, srv, "?path=MusicA")
	ageFolderAnswers(srv)
	reached, release := q.holdQuery(t, "browse-folders", false)
	asideBody(t, q.aside(t.Context(), srv, "?path=MusicA"), "the reader past the bound")
	await(t, reached, "a refresh began behind that reader")

	stop()
	waitFor(t, func() bool {
		srv.folders.mu.Lock()
		defer srv.folders.mu.Unlock()
		return srv.folders.closing
	})
	select {
	case <-returned:
		t.Error("serve returned while a refresh was reading the library")
	case <-time.After(100 * time.Millisecond):
	}
	release()
	await(t, returned, "serve returned once the refresh had ended")

	if keptFolders(srv) != 1 {
		t.Fatal("premise: the refresh kept its answer")
	}
	ageFolderAnswers(srv)
	asked := q.asked.Load()
	folderBody(t, srv, "?path=MusicA")
	srv.folders.running.Wait()
	if n := q.asked.Load() - asked; n != 0 {
		t.Errorf("a refresh began after shutdown had waited for them: %d queries", n)
	}
}

// TestTheFoldersPageAsksThePreparedQuestion: what PrepareFolderRoot computes is
// the answer to the page's own first request, or nobody would ever be given it.
func TestTheFoldersPageAsksThePreparedQuestion(t *testing.T) {
	srv, _, _ := newTestServer(t)
	browseTestSeed(t, srv)
	q := countFolderQueries(t, srv)
	srv.PrepareFolderRoot(t.Context())
	if q.asked.Load() != firstPageQueries {
		t.Fatalf("preparing the root cost %d queries, want %d", q.asked.Load(), firstPageQueries)
	}
	if got, want := folderBody(t, srv, "?path="), folderBody(t, apart(srv), "?path="); got != want {
		t.Errorf("the prepared answer is\n%s\nand computed apart\n%s", got, want)
	}
	if n := q.asked.Load() - firstPageQueries; n != 0 {
		t.Errorf("the page's first request cost %d queries after the root was prepared, want none", n)
	}
	// The other half: that the page asks for the path and nothing else.
	script, err := staticFS.ReadFile("static/player/api.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{
		`browse: (path, more) => browsePage("path", path, more),`,
		"const url = `/api/library/browse?${by}=${encodeURIComponent(value)}`;",
		`if (!more) return getJSON(url, { key: "browse" });`,
	} {
		if !strings.Contains(string(script), line) {
			t.Errorf("api.js no longer says %s: has the page's first request changed, and folderRoot with it?", line)
		}
	}
}

// TestAFolderRootThatCannotBePreparedIsOneLine: its first reader finds out
// anyway, and one that a shutdown cut short is no failure.
func TestAFolderRootThatCannotBePreparedIsOneLine(t *testing.T) {
	srv, _, _ := newTestServer(t)
	browseTestSeed(t, srv)
	index := countFolderQueries(t, srv)
	lines := loggingtest.Record(t)
	const line = "browse: the first page of Folders was not prepared; its first reader waits for it"
	prepare := func(ctx context.Context, want int, what string) {
		t.Helper()
		before, all := len(lines.Lines(line)), len(lines.All())
		srv.PrepareFolderRoot(ctx)
		if n, others := len(lines.Lines(line))-before, len(lines.All())-all; n != want || others != want {
			t.Errorf("%s left %d such lines among %d, want %d: %q", what, n, others, want, lines.All()[all:])
		}
	}
	stopped, stop := context.WithCancel(t.Context())
	stop()
	prepare(stopped, 0, "a preparation that a shutdown cut short")
	index.failQuery("browse-folders")
	prepare(t.Context(), 1, "a root that could not be prepared")
	prepare(stopped, 1, "one that failed for a reason of its own as a shutdown began")
}

// TestTheDecoderCheckReadsTheExtensionAlone: a kept answer asks the check about a
// kind of file by its extension, so the check may read no more of a path.
func TestTheDecoderCheckReadsTheExtensionAlone(t *testing.T) {
	check := transcode.DecodeCheck(transcode.SoxInfo{FormatsKnown: true, HasFLAC: true, Formats: []string{"flac", "wav"}})
	verdicts := map[bool]int{}
	for _, ext := range []string{".flac", ".m4a", ".wav", ".aiff", ".ape", ".wv", ".dsf", ".mp3", ".txt", ""} {
		want := check("x" + ext)
		verdicts[want]++
		for _, p := range []string{"Artist/Album/01 - Song" + ext, "Artist.flac/Album.m4a/01" + ext, "Artist/01" + strings.ToUpper(ext)} {
			if check(p) != want {
				t.Errorf("%s: %v, and by its extension alone %v", p, !want, want)
			}
		}
	}
	if verdicts[true] == 0 || verdicts[false] == 0 {
		t.Fatalf("premise: the check says yes to some kinds and no to others: %v", verdicts)
	}
}
